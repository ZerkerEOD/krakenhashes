package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/binary"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/rule"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/services"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/services/cloud"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/services/scheduler"
	wsservice "github.com/ZerkerEOD/krakenhashes/backend/internal/services/websocket"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/wordlist"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/hashutils"
	"github.com/google/uuid"
	"os"
	"strconv"

	"strings"
)

// convertCharsetFiles converts model CustomCharsetFiles to websocket CharsetFileInfo map.
func convertCharsetFiles(files models.CustomCharsetFiles) map[string]wsservice.CharsetFileInfo {
	if len(files) == 0 {
		return nil
	}
	result := make(map[string]wsservice.CharsetFileInfo, len(files))
	for slot, ref := range files {
		result[slot] = wsservice.CharsetFileInfo{
			Name:      filepath.Base(ref.FilePath),
			MD5Hash:   ref.MD5,
			Size:      0, // Size not stored in CharsetFileRef; agent uses MD5 for verification
			ByteCount: ref.ByteCount,
		}
	}
	return result
}

// retransmitCollectionState collects all retransmit batches before processing
// This allows us to:
// 1. Load existing hashes from DB ONCE (after all batches received)
// 2. Dedupe all collected hashes in memory
// 3. Save non-duplicates in batched transactions
type retransmitCollectionState struct {
	agentID           int
	collectedHashes   []models.CrackedHash // All hashes from all batches
	batchesReceived   int
	expected          int // task.ExpectedCrackCount, cached once so per-batch checks need no DB hit
	lastBatchTime     time.Time
	processingStarted bool
	completeTriggered bool // completion already kicked off once collected >= expected (Fix B)
	mu                sync.Mutex
}

var retransmitCollection = make(map[uuid.UUID]*retransmitCollectionState)
var retransmitCollectionMu sync.Mutex

// JobWebSocketIntegration handles the integration between job scheduling and WebSocket communication
type JobWebSocketIntegration struct {
	wsHandler interface {
		SendMessage(agentID int, msg *wsservice.Message) error
		RegisterInventoryCallback(agentID int) <-chan *wsservice.FileSyncResponsePayload
		UnregisterInventoryCallback(agentID int)
		MarkRejected(agentID int)
	}
	jobSchedulingService      *services.JobSchedulingService
	jobExecutionService       *services.JobExecutionService
	hashlistSyncService       *services.HashlistSyncService
	benchmarkRepo             *repository.BenchmarkRepository
	presetJobRepo             repository.PresetJobRepository
	hashlistRepo              *repository.HashListRepository
	hashRepo                  *repository.HashRepository
	lmHashRepo                *repository.LMHashRepository
	jobTaskRepo               *repository.JobTaskRepository
	jobIncrementLayerRepo     *repository.JobIncrementLayerRepository
	agentRepo                 *repository.AgentRepository
	deviceRepo                *repository.AgentDeviceRepository
	clientRepo                *repository.ClientRepository
	systemSettingsRepo        *repository.SystemSettingsRepository
	assocWordlistRepo         *repository.AssociationWordlistRepository
	potfileService            *services.PotfileService
	clientPotfileService      *services.ClientPotfileService
	clientWordlistRepo        *repository.ClientWordlistRepository
	clientPotfileRepo         *repository.ClientPotfileRepository
	hashlistCompletionService *services.HashlistCompletionService
	db                        *sql.DB
	wordlistManager           wordlist.Manager
	ruleManager               rule.Manager
	binaryManager             binary.Manager

	// cloudBenchmarkRepo feeds observed cloud-agent speeds into the
	// model-keyed table the cost/ETA estimator reads. Derived from db rather
	// than passed in, so no caller has to be changed to enable it; nil only
	// when db is nil, which is a test that has no database at all.
	cloudBenchmarkRepo *repository.CloudGPUBenchmarkRepository

	// Progress tracking
	progressMutex   sync.RWMutex
	taskProgressMap map[string]*models.JobProgress // TaskID -> Progress

	// Completion cache for idempotent ACK handling (GH Issue #12)
	completionCacheMu sync.RWMutex
	completionCache   map[string]time.Time // TaskID -> completion timestamp (1-hour TTL)
}

// NewJobWebSocketIntegration creates a new job WebSocket integration service
func NewJobWebSocketIntegration(
	wsHandler interface {
		SendMessage(agentID int, msg *wsservice.Message) error
		RegisterInventoryCallback(agentID int) <-chan *wsservice.FileSyncResponsePayload
		UnregisterInventoryCallback(agentID int)
		MarkRejected(agentID int)
	},
	jobSchedulingService *services.JobSchedulingService,
	jobExecutionService *services.JobExecutionService,
	hashlistSyncService *services.HashlistSyncService,
	benchmarkRepo *repository.BenchmarkRepository,
	presetJobRepo repository.PresetJobRepository,
	hashlistRepo *repository.HashListRepository,
	hashRepo *repository.HashRepository,
	lmHashRepo *repository.LMHashRepository,
	jobTaskRepo *repository.JobTaskRepository,
	jobIncrementLayerRepo *repository.JobIncrementLayerRepository,
	agentRepo *repository.AgentRepository,
	deviceRepo *repository.AgentDeviceRepository,
	clientRepo *repository.ClientRepository,
	systemSettingsRepo *repository.SystemSettingsRepository,
	assocWordlistRepo *repository.AssociationWordlistRepository,
	potfileService *services.PotfileService,
	clientPotfileService *services.ClientPotfileService,
	clientWordlistRepo *repository.ClientWordlistRepository,
	clientPotfileRepo *repository.ClientPotfileRepository,
	hashlistCompletionService *services.HashlistCompletionService,
	db *sql.DB,
	wordlistManager wordlist.Manager,
	ruleManager rule.Manager,
	binaryManager binary.Manager,
) *JobWebSocketIntegration {
	integration := &JobWebSocketIntegration{
		wsHandler:                 wsHandler,
		jobSchedulingService:      jobSchedulingService,
		jobExecutionService:       jobExecutionService,
		hashlistSyncService:       hashlistSyncService,
		benchmarkRepo:             benchmarkRepo,
		presetJobRepo:             presetJobRepo,
		hashlistRepo:              hashlistRepo,
		hashRepo:                  hashRepo,
		lmHashRepo:                lmHashRepo,
		jobTaskRepo:               jobTaskRepo,
		jobIncrementLayerRepo:     jobIncrementLayerRepo,
		agentRepo:                 agentRepo,
		deviceRepo:                deviceRepo,
		clientRepo:                clientRepo,
		systemSettingsRepo:        systemSettingsRepo,
		assocWordlistRepo:         assocWordlistRepo,
		potfileService:            potfileService,
		clientPotfileService:      clientPotfileService,
		clientWordlistRepo:        clientWordlistRepo,
		clientPotfileRepo:         clientPotfileRepo,
		hashlistCompletionService: hashlistCompletionService,
		db:                        db,
		wordlistManager:           wordlistManager,
		ruleManager:               ruleManager,
		binaryManager:             binaryManager,
		cloudBenchmarkRepo:        newCloudBenchmarkRepo(db),
		taskProgressMap:           make(map[string]*models.JobProgress),
		completionCache:           make(map[string]time.Time),
	}

	// Start completion cache cleanup goroutine (GH Issue #12)
	go integration.cleanupCompletionCache()

	return integration
}

// cleanupCompletionCache periodically removes old entries from the completion cache (GH Issue #12)
func (s *JobWebSocketIntegration) cleanupCompletionCache() {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		s.completionCacheMu.Lock()
		now := time.Now()
		for taskID, completedAt := range s.completionCache {
			// Remove entries older than 1 hour
			if now.Sub(completedAt) > time.Hour {
				delete(s.completionCache, taskID)
			}
		}
		s.completionCacheMu.Unlock()
	}
}

// isCompletionCached checks if a task completion is already cached (GH Issue #12)
func (s *JobWebSocketIntegration) isCompletionCached(taskID string) bool {
	s.completionCacheMu.RLock()
	defer s.completionCacheMu.RUnlock()
	_, exists := s.completionCache[taskID]
	return exists
}

// cacheCompletion adds a task completion to the cache (GH Issue #12)
func (s *JobWebSocketIntegration) cacheCompletion(taskID string) {
	s.completionCacheMu.Lock()
	defer s.completionCacheMu.Unlock()
	s.completionCache[taskID] = time.Now()
}

// sendTaskCompleteAck sends a completion ACK to the agent (GH Issue #12)
func (s *JobWebSocketIntegration) sendTaskCompleteAck(agentID int, taskID string, success bool, message string) {
	ackPayload := wsservice.TaskCompleteAckPayload{
		TaskID:    taskID,
		Success:   success,
		Timestamp: time.Now().Unix(),
		Message:   message,
	}

	payloadBytes, err := json.Marshal(ackPayload)
	if err != nil {
		debug.Error("Failed to marshal task complete ACK: %v", err)
		return
	}

	msg := &wsservice.Message{
		Type:    wsservice.TypeTaskCompleteAck,
		Payload: payloadBytes,
	}

	if err := s.wsHandler.SendMessage(agentID, msg); err != nil {
		debug.Warning("Failed to send task complete ACK to agent %d: %v", agentID, err)
	} else {
		debug.Log("Sent task complete ACK to agent", map[string]interface{}{
			"agent_id": agentID,
			"task_id":  taskID,
			"success":  success,
		})
	}
}

// SyncAgentFiles triggers a file sync and waits for completion
func (s *JobWebSocketIntegration) SyncAgentFiles(ctx context.Context, agentID int, timeout time.Duration) error {
	// Reset agent sync status to pending before sending sync request
	// This ensures we wait for a NEW sync completion, not an old one
	agent, err := s.agentRepo.GetByID(ctx, agentID)
	if err != nil {
		return fmt.Errorf("failed to get agent: %w", err)
	}

	agent.SyncStatus = models.AgentSyncStatusPending
	if err := s.agentRepo.Update(ctx, agent); err != nil {
		return fmt.Errorf("failed to reset agent sync status: %w", err)
	}

	debug.Log("Reset agent sync status to pending", map[string]interface{}{
		"agent_id": agentID,
	})

	// Create file sync request payload
	payload := map[string]interface{}{
		"request_id": fmt.Sprintf("sync-%d-%d", agentID, time.Now().UnixNano()),
		"file_types": []string{"wordlist", "rule", "binary", "charset"},
	}

	payloadBytes, _ := json.Marshal(payload)
	msg := &wsservice.Message{
		Type:    wsservice.TypeSyncRequest,
		Payload: payloadBytes,
	}

	// Send sync request to agent
	if err := s.wsHandler.SendMessage(agentID, msg); err != nil {
		return fmt.Errorf("failed to send sync request: %w", err)
	}

	debug.Log("Sent file sync request to agent, waiting for completion", map[string]interface{}{
		"agent_id": agentID,
		"timeout":  timeout,
	})

	// Poll agent.SyncStatus until completed or timeout
	deadline := time.Now().Add(timeout)
	pollInterval := 1 * time.Second

	for time.Now().Before(deadline) {
		agent, err := s.agentRepo.GetByID(ctx, agentID)
		if err != nil {
			return fmt.Errorf("failed to get agent status: %w", err)
		}

		if agent.SyncStatus == models.AgentSyncStatusCompleted {
			debug.Log("Agent file sync completed successfully", map[string]interface{}{
				"agent_id": agentID,
			})
			return nil
		}

		if agent.SyncStatus == models.AgentSyncStatusFailed {
			errMsg := "unknown error"
			if agent.SyncError.Valid {
				errMsg = agent.SyncError.String
			}
			return fmt.Errorf("agent sync failed: %s", errMsg)
		}

		time.Sleep(pollInterval)
	}

	return fmt.Errorf("sync timed out after %v", timeout)
}

// FileRequirement represents a file needed for a benchmark or job
type FileRequirement struct {
	Name     string // Filename
	FileType string // "wordlist", "rule", "binary"
	Category string // Category/subdirectory
}

// CheckAndSyncAgentFiles checks if agent has required files and triggers download if missing.
// This is a non-blocking check used before benchmarks to ensure agents have necessary files.
// Returns true if agent has all files (ready for benchmark), false if agent needs to download.
// Unlike SyncAgentFiles, this doesn't wait for downloads to complete.
func (s *JobWebSocketIntegration) CheckAndSyncAgentFiles(ctx context.Context, agentID int,
	requiredFiles []FileRequirement, inventoryTimeout time.Duration) (bool, error) {

	// Skip if agent is already syncing
	agent, err := s.agentRepo.GetByID(ctx, agentID)
	if err != nil {
		return false, fmt.Errorf("failed to get agent: %w", err)
	}
	if agent.SyncStatus == models.AgentSyncStatusPending ||
		agent.SyncStatus == models.AgentSyncStatusInProgress {
		debug.Info("Agent %d already syncing, skipping file check", agentID)
		return false, nil // Not ready, but don't error
	}

	// If no required files, agent is ready
	if len(requiredFiles) == 0 {
		debug.Info("No required files specified for agent %d, marking as ready", agentID)
		return true, nil
	}

	// Step 1: Register callback and send inventory request
	// Callback is keyed by agentID - only one pending request per agent at a time
	inventoryChan := s.wsHandler.RegisterInventoryCallback(agentID)
	defer s.wsHandler.UnregisterInventoryCallback(agentID)

	payload := wsservice.FileSyncRequestPayload{
		FileTypes: []string{"wordlist", "rule", "binary", "charset"},
	}
	payloadBytes, _ := json.Marshal(payload)
	msg := &wsservice.Message{
		Type:    wsservice.TypeSyncRequest,
		Payload: payloadBytes,
	}

	if err := s.wsHandler.SendMessage(agentID, msg); err != nil {
		return false, fmt.Errorf("failed to send inventory request: %w", err)
	}

	debug.Info("Sent inventory request to agent %d, waiting for response (timeout: %v)", agentID, inventoryTimeout)

	// Step 2: Wait for inventory response (brief timeout)
	var inventory *wsservice.FileSyncResponsePayload
	select {
	case inventory = <-inventoryChan:
		// Got response
		debug.Info("Received inventory from agent %d: %d files", agentID, len(inventory.Files))
	case <-time.After(inventoryTimeout):
		debug.Warning("Agent %d inventory timeout after %v, treating as needs sync", agentID, inventoryTimeout)
		return false, nil // Treat timeout as needs sync - don't error
	case <-ctx.Done():
		return false, ctx.Err()
	}

	// Step 3: Compare with required files
	// Build map of agent's files: key = "fileType:category/name" or "fileType:name"
	agentFiles := make(map[string]wsservice.FileInfo)
	for _, f := range inventory.Files {
		var key string
		if f.Category != "" {
			key = fmt.Sprintf("%s:%s/%s", f.FileType, f.Category, f.Name)
		} else {
			key = fmt.Sprintf("%s:%s", f.FileType, f.Name)
		}
		agentFiles[key] = f
	}

	var missingFiles []wsservice.FileInfo
	for _, req := range requiredFiles {
		var key string
		if req.Category != "" {
			key = fmt.Sprintf("%s:%s/%s", req.FileType, req.Category, req.Name)
		} else {
			key = fmt.Sprintf("%s:%s", req.FileType, req.Name)
		}

		if _, exists := agentFiles[key]; !exists {
			debug.Info("Agent %d missing file: %s (%s/%s)", agentID, req.Name, req.FileType, req.Category)
			missingFiles = append(missingFiles, wsservice.FileInfo{
				Name:     req.Name,
				FileType: req.FileType,
				Category: req.Category,
			})
		}
	}

	// Step 4: If all files present, agent is ready
	if len(missingFiles) == 0 {
		debug.Info("Agent %d has all %d required files, ready for benchmark", agentID, len(requiredFiles))
		return true, nil
	}

	// Step 5: Agent missing files - trigger async download
	debug.Info("Agent %d missing %d/%d files, triggering download", agentID, len(missingFiles), len(requiredFiles))

	// Update agent status to in_progress (makes agent unavailable for scheduling)
	agent.SyncStatus = models.AgentSyncStatusInProgress
	agent.SyncStartedAt = sql.NullTime{Time: time.Now(), Valid: true}
	agent.FilesToSync = len(missingFiles)
	agent.FilesSynced = 0
	if err := s.agentRepo.Update(ctx, agent); err != nil {
		return false, fmt.Errorf("failed to update agent sync status: %w", err)
	}

	// Send download command (don't wait for completion - it's async)
	downloadPayload := wsservice.FileSyncCommandPayload{
		RequestID: fmt.Sprintf("benchmark-sync-%d-%d", agentID, time.Now().UnixNano()),
		Action:    "download",
		Files:     missingFiles,
	}
	downloadBytes, _ := json.Marshal(downloadPayload)
	downloadMsg := &wsservice.Message{
		Type:    wsservice.TypeSyncCommand,
		Payload: downloadBytes,
	}

	if err := s.wsHandler.SendMessage(agentID, downloadMsg); err != nil {
		debug.Warning("Failed to send download command to agent %d: %v", agentID, err)
		// Don't return error - agent is already marked as syncing
	} else {
		debug.Info("Sent download command to agent %d for %d files", agentID, len(missingFiles))
	}

	return false, nil // Not ready - needs download (will become available after sync completes)
}

// CheckAgentFilesForJob checks if an agent has all files required for a job execution.
// This is a higher-level function that builds the required files list from job execution data
// and calls CheckAndSyncAgentFiles. Returns true if agent is ready, false if files need download.
func (s *JobWebSocketIntegration) CheckAgentFilesForJob(ctx context.Context, agentID int,
	jobExecution *models.JobExecution, timeout time.Duration) (bool, error) {

	// Build required files list from job execution
	var requiredFiles []FileRequirement

	// Add wordlists
	for _, wlIDStr := range jobExecution.WordlistIDs {
		// Skip client-specific wordlists - they're downloaded by agent during task execution
		// via ensureClientWordlists(), not during pre-benchmark sync
		if strings.HasPrefix(wlIDStr, "client:") {
			debug.Debug("Skipping client wordlist %s from file check - handled by agent during task execution", wlIDStr)
			continue
		}

		// Skip client potfiles - they're downloaded by agent during task execution
		// via ensureClientPotfile(), not during pre-benchmark sync
		if strings.HasPrefix(wlIDStr, "potfile:") {
			debug.Debug("Skipping client potfile %s from file check - handled by agent during task execution", wlIDStr)
			continue
		}

		// Global wordlist - numeric ID
		wlID, err := strconv.Atoi(wlIDStr)
		if err != nil {
			debug.Warning("Invalid wordlist ID %s for file check: %v", wlIDStr, err)
			continue
		}
		wl, err := s.wordlistManager.GetWordlist(ctx, wlID)
		if err != nil {
			debug.Warning("Failed to get wordlist %d for file check: %v", wlID, err)
			continue
		}
		if wl != nil {
			// Check if filename already includes category prefix (e.g., "custom/potfile.txt")
			// If so, don't add Category to avoid double prefix in key comparison
			req := FileRequirement{
				Name:     wl.FileName,
				FileType: "wordlist",
			}
			if !strings.Contains(wl.FileName, "/") {
				req.Category = wl.WordlistType // Only add category if not already in filename
			}
			requiredFiles = append(requiredFiles, req)
		}
	}

	// Add rules
	for _, ruleIDStr := range jobExecution.RuleIDs {
		ruleID, err := strconv.Atoi(ruleIDStr)
		if err != nil {
			debug.Warning("Invalid rule ID %s for file check: %v", ruleIDStr, err)
			continue
		}
		rule, err := s.ruleManager.GetRule(ctx, ruleID)
		if err != nil {
			debug.Warning("Failed to get rule %d for file check: %v", ruleID, err)
			continue
		}
		if rule != nil {
			// Check if filename already includes category prefix (e.g., "hashcat/00-primary-merged.rule")
			// If so, don't add Category to avoid double prefix in key comparison
			req := FileRequirement{
				Name:     rule.FileName,
				FileType: "rule",
			}
			if !strings.Contains(rule.FileName, "/") {
				req.Category = rule.RuleType // Only add category if not already in filename
			}
			requiredFiles = append(requiredFiles, req)
		}
	}

	// Add association wordlist (for mode 9)
	if jobExecution.AttackMode == 9 && jobExecution.AssociationWordlistID != nil {
		assocWL, err := s.assocWordlistRepo.GetByID(ctx, *jobExecution.AssociationWordlistID)
		if err != nil {
			debug.Warning("Failed to get association wordlist %s for file check: %v",
				jobExecution.AssociationWordlistID.String(), err)
		} else if assocWL != nil {
			requiredFiles = append(requiredFiles, FileRequirement{
				Name:     filepath.Base(assocWL.FilePath),
				FileType: "wordlist",
				Category: "association", // Association wordlists are stored in "association" category
			})
		}
	}

	// Add charset files (file-based charsets used in mask attacks)
	for _, charsetRef := range jobExecution.CustomCharsetFiles {
		if charsetRef.FilePath != "" {
			requiredFiles = append(requiredFiles, FileRequirement{
				Name:     filepath.Base(charsetRef.FilePath),
				FileType: "charset",
			})
		}
	}

	debug.Info("Checking %d required files for agent %d (job %s, mode %d)",
		len(requiredFiles), agentID, jobExecution.ID.String(), jobExecution.AttackMode)

	// Call the lower-level check function
	return s.CheckAndSyncAgentFiles(ctx, agentID, requiredFiles, timeout)
}

// SendJobAssignment sends a job task assignment to an agent via WebSocket
func (s *JobWebSocketIntegration) SendJobAssignment(ctx context.Context, task *models.JobTask, jobExecution *models.JobExecution) error {
	debug.Log("Sending job assignment to agent", map[string]interface{}{
		"task_id":  task.ID,
		"agent_id": task.AgentID,
		"job_id":   jobExecution.ID,
	})

	// Get agent details to find agent int ID
	if task.AgentID == nil {
		return fmt.Errorf("task has no agent assigned")
	}
	agent, err := s.agentRepo.GetByID(ctx, *task.AgentID)
	if err != nil {
		return fmt.Errorf("failed to get agent: %w", err)
	}

	// Get hashlist details
	hashlist, err := s.hashlistRepo.GetByID(ctx, jobExecution.HashlistID)
	if err != nil {
		return fmt.Errorf("failed to get hashlist: %w", err)
	}

	// Check if this task belongs to an increment layer
	var maskToUse string
	var taskBaseKeyspace int64 // Server's base keyspace for agent-side coordinate conversion
	if task.IncrementLayerID != nil {
		// This task belongs to a layer - fetch the layer to get its mask
		layer, err := s.jobIncrementLayerRepo.GetByID(ctx, *task.IncrementLayerID)
		if err != nil {
			return fmt.Errorf("failed to get increment layer: %w", err)
		}

		maskToUse = layer.Mask
		if layer.BaseKeyspace != nil {
			taskBaseKeyspace = *layer.BaseKeyspace
		}

		debug.Log("Using layer-specific mask for task", map[string]interface{}{
			"task_id":    task.ID,
			"layer_id":   layer.ID,
			"layer_mask": layer.Mask,
			"layer_idx":  layer.LayerIndex,
		})
	} else {
		// Regular job - use job's mask
		maskToUse = jobExecution.Mask
		if jobExecution.BaseKeyspace != nil {
			taskBaseKeyspace = *jobExecution.BaseKeyspace
		}
	}

	// Hashlist path is always the same - agent's download function picks the right endpoint
	// based on attack mode (DB streaming vs original file)
	hashlistPath := fmt.Sprintf("hashlists/%d.hash", jobExecution.HashlistID)

	// Build wordlist paths based on attack mode
	var wordlistPaths []string
	var clientWordlistPaths []string
	var clientWordlistIDs []string
	var clientPotfilePath string

	if jobExecution.AttackMode == models.AttackModeAssociation {
		// Mode 9: use association wordlist as the wordlist
		if jobExecution.AssociationWordlistID != nil {
			assocWordlist, err := s.assocWordlistRepo.GetByID(ctx, *jobExecution.AssociationWordlistID)
			if err != nil {
				return fmt.Errorf("failed to get association wordlist: %w", err)
			}
			if assocWordlist == nil {
				return fmt.Errorf("association wordlist not found")
			}
			wordlistPath := fmt.Sprintf("wordlists/association/%d_%s", hashlist.ID, assocWordlist.FileName)
			wordlistPaths = append(wordlistPaths, wordlistPath)
		} else {
			return fmt.Errorf("association attack requires association wordlist")
		}
	} else {
		// Regular wordlist processing for other attack modes
		for _, wordlistIDStr := range jobExecution.WordlistIDs {
			// Check for client-specific wordlist prefix "client:UUID"
			if strings.HasPrefix(wordlistIDStr, "client:") {
				uuidStr := strings.TrimPrefix(wordlistIDStr, "client:")
				clientWordlistUUID, err := uuid.Parse(uuidStr)
				if err != nil {
					return fmt.Errorf("invalid client wordlist ID %s: %w", wordlistIDStr, err)
				}

				if s.clientWordlistRepo == nil {
					return fmt.Errorf("client wordlist repository not configured")
				}

				clientWordlist, err := s.clientWordlistRepo.GetByID(ctx, clientWordlistUUID)
				if err != nil {
					return fmt.Errorf("client wordlist %s not found: %w", uuidStr, err)
				}

				// Build path relative to agent's data directory
				clientPath := fmt.Sprintf("wordlists/clients/%s/%s",
					clientWordlist.ClientID.String(), clientWordlist.FileName)
				clientWordlistPaths = append(clientWordlistPaths, clientPath)
				clientWordlistIDs = append(clientWordlistIDs, clientWordlistUUID.String())

				debug.Log("Added client wordlist to task assignment", map[string]interface{}{
					"wordlist_id": clientWordlistUUID,
					"client_id":   clientWordlist.ClientID,
					"path":        clientPath,
				})
				continue
			}

			// Check for client potfile prefix "potfile:ID"
			if strings.HasPrefix(wordlistIDStr, "potfile:") {
				potfileIDStr := strings.TrimPrefix(wordlistIDStr, "potfile:")
				potfileID, err := strconv.Atoi(potfileIDStr)
				if err != nil {
					return fmt.Errorf("invalid potfile ID %s: %w", wordlistIDStr, err)
				}

				if s.clientPotfileRepo == nil {
					return fmt.Errorf("client potfile repository not configured")
				}

				potfile, err := s.clientPotfileRepo.GetByID(ctx, potfileID)
				if err != nil {
					return fmt.Errorf("client potfile %d not found: %w", potfileID, err)
				}

				// Set the client potfile path
				clientPotfilePath = fmt.Sprintf("wordlists/clients/%s/potfile.txt",
					potfile.ClientID.String())

				debug.Log("Added client potfile to task assignment", map[string]interface{}{
					"potfile_id": potfileID,
					"client_id":  potfile.ClientID,
					"path":       clientPotfilePath,
				})
				continue
			}

			// Global wordlist - convert string ID to int
			wordlistID, err := strconv.Atoi(wordlistIDStr)
			if err != nil {
				return fmt.Errorf("invalid wordlist ID %s: %w", wordlistIDStr, err)
			}

			// Look up the actual wordlist file path
			wordlist, err := s.wordlistManager.GetWordlist(ctx, wordlistID)
			if err != nil {
				return fmt.Errorf("failed to get wordlist %d: %w", wordlistID, err)
			}
			if wordlist == nil {
				return fmt.Errorf("wordlist %d not found", wordlistID)
			}

			// Use the actual file path from the database
			wordlistPath := fmt.Sprintf("wordlists/%s", wordlist.FileName)
			wordlistPaths = append(wordlistPaths, wordlistPath)
		}
	}

	var rulePaths []string
	for _, ruleIDStr := range jobExecution.RuleIDs {
		// Convert string ID to int
		ruleID, err := strconv.Atoi(ruleIDStr)
		if err != nil {
			return fmt.Errorf("invalid rule ID %s: %w", ruleIDStr, err)
		}

		// Look up the actual rule file path
		rule, err := s.ruleManager.GetRule(ctx, ruleID)
		if err != nil {
			return fmt.Errorf("failed to get rule %d: %w", ruleID, err)
		}
		if rule == nil {
			return fmt.Errorf("rule %d not found", ruleID)
		}

		// Use the actual file path from the database
		rulePath := fmt.Sprintf("rules/%s", rule.FileName)
		rulePaths = append(rulePaths, rulePath)
	}

	// Determine which binary to use: Agent → Job → Default, for the job's
	// engine (empty means hashcat; DetermineBinaryForTask cross-checks it
	// against the stored job row).
	effectiveBinaryID, err := s.jobExecutionService.DetermineBinaryForTask(ctx, agent.ID, jobExecution.ID, jobExecution.Engine)
	if err != nil {
		return fmt.Errorf("failed to determine binary for task: %w", err)
	}

	// Get binary version details
	binaryVersion, err := s.binaryManager.GetVersion(ctx, effectiveBinaryID)
	if err != nil {
		return fmt.Errorf("failed to get binary version %d: %w", effectiveBinaryID, err)
	}
	if binaryVersion == nil {
		return fmt.Errorf("binary version %d not found", effectiveBinaryID)
	}

	// Use the actual binary path - the ID is used as the directory name
	binaryPath := fmt.Sprintf("binaries/%d", binaryVersion.ID)

	// Get report interval from settings or use default
	reportInterval := 5 // Default 5 seconds
	if val, err := s.jobExecutionService.GetSystemSetting(ctx, "progress_reporting_interval"); err == nil {
		reportInterval = val
	}

	// Get enabled devices for the agent
	var enabledDeviceIDs []int
	if task.AgentID != nil {
		devices, err := s.deviceRepo.GetByAgentID(*task.AgentID)
		if err != nil {
			debug.Error("Failed to get agent devices: %v", err)
			// Continue without device specification
		} else {
			// Only include device IDs if some devices are disabled
			hasDisabledDevice := false
			for _, device := range devices {
				if !device.Enabled {
					hasDisabledDevice = true
				} else {
					enabledDeviceIDs = append(enabledDeviceIDs, device.GetHashcatDeviceID())
				}
			}
			// If all devices are enabled, don't include the device list
			if !hasDisabledDevice {
				enabledDeviceIDs = nil
			}
		}
	}

	// Create task assignment payload
	assignment := wsservice.TaskAssignmentPayload{
		TaskID:          task.ID.String(),
		JobExecutionID:  jobExecution.ID.String(),
		HashlistID:      jobExecution.HashlistID,
		HashlistPath:    hashlistPath, // Original hashlist for mode 9, processed for others
		AttackMode:      int(jobExecution.AttackMode),
		HashType:        hashlist.HashTypeID,
		KeyspaceStart:   task.KeyspaceStart,
		KeyspaceEnd:     task.KeyspaceEnd,
		WordlistPaths:   wordlistPaths,
		RulePaths:       rulePaths,
		Mask:            maskToUse, // Layer mask or job mask
		CustomCharsets:  map[string]string(jobExecution.CustomCharsets),
		CharsetFiles:    convertCharsetFiles(jobExecution.CustomCharsetFiles),
		HexCharset:      jobExecution.HexCharset,
		BinaryPath:      binaryPath,
		ChunkDuration:   task.ChunkDuration,
		ReportInterval:  reportInterval,
		OutputFormat:    "3",                   // hash:plain format
		ExtraParameters: agent.ExtraParameters, // Agent-specific hashcat parameters
		JobAdditionalArgs: func() string {
			if jobExecution.AdditionalArgs != nil {
				return *jobExecution.AdditionalArgs
			}
			return ""
		}(),
		EnabledDevices:      enabledDeviceIDs, // Only populated if some devices are disabled
		IsKeyspaceSplit:     task.IsKeyspaceSplit,
		ClientWordlistPaths: clientWordlistPaths,
		ClientWordlistIDs:   clientWordlistIDs,
		ClientPotfilePath:   clientPotfilePath,
		BaseKeyspace:        taskBaseKeyspace,
		// Engine stamped from the job; JohnFormat left for a later phase.
		Engine: string(models.NormalizeEngine(jobExecution.Engine)),
	}

	// Log mode 9 task assignment for debugging
	if jobExecution.AttackMode == models.AttackModeAssociation {
		debug.Log("Association attack task assignment", map[string]interface{}{
			"task_id":       task.ID,
			"hashlist_path": hashlistPath,
			"wordlist_path": wordlistPaths,
		})
	}

	// Set ClientID for tracking purposes (client wordlists/potfiles are set above from explicit selection)
	if hashlist.ClientID != uuid.Nil {
		assignment.ClientID = hashlist.ClientID.String()
	}

	// Only add increment fields for regular jobs (NOT for layer tasks)
	if task.IncrementLayerID == nil {
		assignment.IncrementMode = jobExecution.IncrementMode
		assignment.IncrementMin = jobExecution.IncrementMin
		assignment.IncrementMax = jobExecution.IncrementMax
	}
	// For layer tasks: increment fields remain empty/unset

	// DEBUG: Log increment mode values before marshaling
	debug.Info("Task assignment increment values - Mode: %s, Min: %v, Max: %v",
		assignment.IncrementMode, assignment.IncrementMin, assignment.IncrementMax)

	// Marshal payload
	payloadBytes, err := json.Marshal(assignment)
	if err != nil {
		return fmt.Errorf("failed to marshal task assignment: %w", err)
	}

	// DEBUG: Log the marshaled JSON
	debug.Info("Marshaled task assignment JSON: %s", string(payloadBytes))

	// Create WebSocket message
	msg := &wsservice.Message{
		Type:    wsservice.TypeTaskAssignment,
		Payload: payloadBytes,
	}

	// Update task status to assigned BEFORE sending via WebSocket
	// This ensures the task is marked as assigned even if WebSocket fails
	err = s.jobTaskRepo.UpdateStatus(ctx, task.ID, models.JobTaskStatusAssigned)
	if err != nil {
		return fmt.Errorf("failed to update task status to assigned: %w", err)
	}

	// Send via WebSocket
	err = s.wsHandler.SendMessage(agent.ID, msg)
	if err != nil {
		// Revert task status back to pending since we couldn't send it
		revertErr := s.jobTaskRepo.UpdateStatus(ctx, task.ID, models.JobTaskStatusPending)
		if revertErr != nil {
			debug.Error("Failed to revert task status after WebSocket error: %v", revertErr)
		}
		return fmt.Errorf("failed to send task assignment via WebSocket: %w", err)
	}

	// Update agent metadata to mark as busy AFTER successful send
	// This prevents agents from getting stuck in busy state if the assignment fails
	if agent.Metadata == nil {
		agent.Metadata = make(map[string]string)
	}
	agent.Metadata["busy_status"] = "true"
	agent.Metadata["current_task_id"] = task.ID.String()
	agent.Metadata["current_job_id"] = jobExecution.ID.String()
	if err := s.agentRepo.UpdateMetadata(ctx, agent.ID, agent.Metadata); err != nil {
		debug.Error("Failed to update agent metadata after task assignment: %v", err)
		// Don't fail the assignment, the agent is still running the task
	}

	debug.Log("Job assignment sent successfully", map[string]interface{}{
		"task_id":  task.ID,
		"agent_id": agent.ID,
	})

	return nil
}

// SendJobStop sends a stop command for a job to an agent
func (s *JobWebSocketIntegration) SendJobStop(ctx context.Context, taskID uuid.UUID, reason string) error {
	// Get task details
	task, err := s.jobTaskRepo.GetByID(ctx, taskID)
	if err != nil {
		return fmt.Errorf("failed to get task: %w", err)
	}

	// Get agent details
	if task.AgentID == nil {
		return fmt.Errorf("task has no agent assigned")
	}
	agent, err := s.agentRepo.GetByID(ctx, *task.AgentID)
	if err != nil {
		return fmt.Errorf("failed to get agent: %w", err)
	}

	debug.Log("Sending job stop command to agent", map[string]interface{}{
		"task_id":  taskID,
		"agent_id": agent.ID,
		"reason":   reason,
	})

	// Create stop payload with unique StopID for tracking (GH Issue #12)
	stopID := uuid.New().String()
	stopPayload := wsservice.JobStopPayload{
		TaskID: taskID.String(),
		Reason: reason,
		StopID: stopID,
	}

	// Marshal payload
	payloadBytes, err := json.Marshal(stopPayload)
	if err != nil {
		return fmt.Errorf("failed to marshal job stop: %w", err)
	}

	// Create WebSocket message
	msg := &wsservice.Message{
		Type:    wsservice.TypeJobStop,
		Payload: payloadBytes,
	}

	// Send via WebSocket
	err = s.wsHandler.SendMessage(agent.ID, msg)
	if err != nil {
		return fmt.Errorf("failed to send job stop via WebSocket: %w", err)
	}

	// Persist WHY we stopped so the recovery that follows can record it.
	// Both racing recovery paths (the agent's final stopped-progress and
	// its task_stop_ack) read this back and hand it to RecoverTaskByID,
	// which writes it to job_tasks.failure_reason — so diagnostics show
	// "chunk time limit exceeded: ..." instead of a generic string.
	// detailed_status='stopping' mirrors SetTaskStopping so the UI and the
	// progress handler agree the task is winding down — but only for a task
	// that is still in flight. The operator-stop path (JobSchedulingService
	// .StopJob) CANCELS the task before sending, so gating the whole write on
	// 'assigned'/'running' would silently drop the reason for exactly the
	// stop a human initiated; the CASE records the reason without mislabelling
	// an already-cancelled row as "stopping".
	// Best-effort: the stop is already on the wire, a failed write only costs
	// us the specific reason.
	if _, uErr := s.db.ExecContext(ctx, `
		UPDATE job_tasks
		SET failure_reason = $2,
		    detailed_status = CASE WHEN status IN ('assigned', 'running')
		        THEN 'stopping' ELSE detailed_status END,
		    updated_at = NOW()
		WHERE id = $1 AND status NOT IN ('completed', 'failed')
	`, taskID, reason); uErr != nil {
		debug.Warning("Failed to record stop reason for task %s: %v", taskID, uErr)
	}

	debug.Log("Job stop command sent successfully", map[string]interface{}{
		"task_id":  taskID,
		"agent_id": agent.ID,
	})

	return nil
}

// stopReasonForTask reads back the reason a stop was issued for (persisted by
// SendJobStop / FindAndPreempt into job_tasks.failure_reason). Returns def when
// nothing was recorded — a stop the server never initiated (agent Ctrl+C) or a
// row that vanished.
func (s *JobWebSocketIntegration) stopReasonForTask(ctx context.Context, taskID uuid.UUID, def string) string {
	var reason string
	if err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(failure_reason, '') FROM job_tasks WHERE id = $1
	`, taskID).Scan(&reason); err != nil {
		return def
	}
	if strings.TrimSpace(reason) == "" {
		return def
	}
	return reason
}

// jobEngine returns a job's cracking engine, read from job_executions.engine.
// On ANY lookup error it returns hashcat — the engine every job used before
// John existed — so a transient read failure can never divert a real hashcat
// stop onto the John whole-range recovery path. A job carries engine=john only
// when it was created on the John engine (available once a verified John binary
// is registered), so this returns john only for those.
func (s *JobWebSocketIntegration) jobEngine(ctx context.Context, jobExecutionID uuid.UUID) models.BinaryType {
	var engine models.BinaryType
	if err := s.db.QueryRowContext(ctx, `SELECT engine FROM job_executions WHERE id = $1`, jobExecutionID).Scan(&engine); err != nil {
		debug.Warning("jobEngine: engine lookup for job %s failed, defaulting to hashcat: %v", jobExecutionID, err)
		return models.BinaryTypeHashcat
	}
	return engine
}

// ClearStoppedTaskAgent finalises a task once the agent acknowledges a stop.
//
// Scheduler-v2 tasks go through RecoverStoppedTaskByID (the canonical §8.2
// split-and-gap primitive, benign-stop flavour): progress made → truncate the
// interval at restore_point and complete the task; no progress → DELETE both so
// the whole range re-opens without leaving a 'failed' row behind. A stop that
// beat hashcat to its first restore point is not a failure, and HasFailedTasks
// is a COUNT(*) > 0 — one such row would fail the job permanently. The legacy
// ClearTaskAgentAndSetPending path runs ONLY for legacy tasks (NULL
// scheduling_unit_id), signalled by Handled == false.
//
// GH #77: the fallback is gated on Handled, NOT on the error being nil.
// Handled is true even when recovery errored part-way through, and running
// ClearTaskAgentAndSetPending on a v2 task is exactly what stranded chunks:
// it NULLs agent_id and parks the task 'pending' while its
// job_keyspace_intervals row stays 'assigned', so firstGap counts the range as
// covered forever and the job can never complete.
//
// This races the agent's final job_progress{status:"stopped"}, which recovers
// the same task. Whichever lands first wins; the second call is a no-op
// thanks to RecoverTaskByID's terminal-status guards.
func (s *JobWebSocketIntegration) ClearStoppedTaskAgent(ctx context.Context, taskID uuid.UUID, agentID int) error {
	debug.Log("Clearing task agent after stop ack", map[string]interface{}{
		"task_id":  taskID,
		"agent_id": agentID,
	})

	res, rerr := scheduler.RecoverStoppedTaskByID(ctx, &db.DB{DB: s.db}, taskID,
		s.stopReasonForTask(ctx, taskID, "stopped by server"))
	if rerr != nil {
		if errors.Is(rerr, scheduler.ErrTaskGone) {
			// The stopped-progress message won the race and already
			// discarded the row. Expected, not a fault.
			debug.Info("stop ack for task %s (agent %d): already recovered and discarded", taskID, agentID)
		} else {
			// Logged, not returned: the agent has already stopped, and the
			// heartbeat sweeper re-runs the same recovery if this one only
			// partially applied.
			debug.Warning("scheduler-v2 recovery on stop ack for task %s (agent %d): %v", taskID, agentID, rerr)
		}
	}

	if rerr == nil && !res.Handled {
		// Legacy task — clear the agent assignment and set it back to
		// pending so the legacy re-dispatch picks it up.
		//
		// `rerr == nil` matters: RecoverTaskByID reports Handled == false
		// both for a genuine legacy task (err nil) AND when its lookup
		// failed — a missing row, or a transient DB error. Falling through
		// on the error cases would park a scheduler-v2 task in 'pending'
		// with a live interval, re-creating the exact stranding this change
		// exists to remove. On an error we do nothing; the sweeper's
		// RecoverStrandedPendingTasks pass is the backstop.
		if err := s.jobTaskRepo.ClearTaskAgentAndSetPending(ctx, taskID, agentID); err != nil {
			return fmt.Errorf("failed to clear task agent: %w", err)
		}
	}

	// Also clear the agent's busy status (both branches — the agent is
	// idle either way once it has ack'd the stop).
	agent, err := s.agentRepo.GetByID(ctx, agentID)
	if err == nil && agent.Metadata != nil {
		agent.Metadata["busy_status"] = "false"
		delete(agent.Metadata, "current_task_id")
		delete(agent.Metadata, "current_job_id")
		if err := s.agentRepo.Update(ctx, agent); err != nil {
			debug.Error("Failed to clear agent busy status after stop ack: %v", err)
		} else {
			debug.Log("Cleared agent busy status after stop ack", map[string]interface{}{
				"agent_id": agentID,
				"task_id":  taskID,
			})
		}
	}

	return nil
}

// SendBenchmarkRequest sends a benchmark request to an agent
// SendForceCleanup sends a force cleanup command to an agent
func (s *JobWebSocketIntegration) SendForceCleanup(ctx context.Context, agentID int) error {
	debug.Log("Sending force cleanup command to agent", map[string]interface{}{
		"agent_id": agentID,
	})

	// Create the force cleanup message
	msg := &wsservice.Message{
		Type: wsservice.TypeForceCleanup,
		// No payload needed for force cleanup
		Payload: json.RawMessage("{}"),
	}

	// Send the message to the agent
	if err := s.wsHandler.SendMessage(agentID, msg); err != nil {
		return fmt.Errorf("failed to send force cleanup: %w", err)
	}

	debug.Log("Force cleanup command sent successfully", map[string]interface{}{
		"agent_id": agentID,
	})

	return nil
}

func (s *JobWebSocketIntegration) SendBenchmarkRequest(ctx context.Context, agentID int, hashType int, attackMode models.AttackMode, binaryVersionID int) error {
	// Get agent details
	agent, err := s.agentRepo.GetByID(ctx, agentID)
	if err != nil {
		return fmt.Errorf("failed to get agent: %w", err)
	}

	requestID := fmt.Sprintf("benchmark-%d-%d-%d-%d", agentID, hashType, attackMode, time.Now().Unix())
	binaryPath := fmt.Sprintf("binaries/hashcat_%d", binaryVersionID)

	debug.Log("Sending benchmark request to agent", map[string]interface{}{
		"agent_id":    agentID,
		"hash_type":   hashType,
		"attack_mode": attackMode,
		"request_id":  requestID,
	})

	// Create benchmark request payload
	benchmarkReq := wsservice.BenchmarkRequestPayload{
		RequestID:  requestID,
		HashType:   hashType,
		AttackMode: int(attackMode),
		BinaryPath: binaryPath,
	}

	// Marshal payload
	payloadBytes, err := json.Marshal(benchmarkReq)
	if err != nil {
		return fmt.Errorf("failed to marshal benchmark request: %w", err)
	}

	// Create WebSocket message
	msg := &wsservice.Message{
		Type:    wsservice.TypeBenchmarkRequest,
		Payload: payloadBytes,
	}

	// Send via WebSocket
	err = s.wsHandler.SendMessage(agent.ID, msg)
	if err != nil {
		return fmt.Errorf("failed to send benchmark request via WebSocket: %w", err)
	}

	debug.Log("Benchmark request sent successfully", map[string]interface{}{
		"agent_id":   agentID,
		"request_id": requestID,
	})

	return nil
}

// RequestAgentBenchmark implements the JobWebSocketIntegration interface for requesting benchmarks
func (s *JobWebSocketIntegration) RequestAgentBenchmark(ctx context.Context, agentID int, jobExecution *models.JobExecution, layerID *uuid.UUID, layerMask string) error {
	// Get hashlist to get hash type
	hashlist, err := s.hashlistRepo.GetByID(ctx, jobExecution.HashlistID)
	if err != nil {
		return fmt.Errorf("failed to get hashlist: %w", err)
	}

	// Get agent details
	agent, err := s.agentRepo.GetByID(ctx, agentID)
	if err != nil {
		return fmt.Errorf("failed to get agent: %w", err)
	}

	// Hashlist path is always the same - agent's download function picks the right endpoint
	// based on attack mode (DB streaming vs original file)
	hashlistPath := fmt.Sprintf("hashlists/%d.hash", jobExecution.HashlistID)

	// Build wordlist paths based on attack mode
	var wordlistPaths []string
	if jobExecution.AttackMode == models.AttackModeAssociation {
		// Mode 9: use association wordlist as the wordlist
		if jobExecution.AssociationWordlistID != nil {
			assocWordlist, err := s.assocWordlistRepo.GetByID(ctx, *jobExecution.AssociationWordlistID)
			if err != nil {
				return fmt.Errorf("failed to get association wordlist: %w", err)
			}
			if assocWordlist == nil {
				return fmt.Errorf("association wordlist not found")
			}
			wordlistPath := fmt.Sprintf("wordlists/association/%d_%s", hashlist.ID, assocWordlist.FileName)
			wordlistPaths = append(wordlistPaths, wordlistPath)
		} else {
			return fmt.Errorf("association attack requires association wordlist")
		}
	} else {
		// Regular wordlist processing for other attack modes
		for _, wordlistIDStr := range jobExecution.WordlistIDs {
			// Convert string ID to int
			wordlistID, err := strconv.Atoi(wordlistIDStr)
			if err != nil {
				continue // Skip invalid IDs
			}

			// Look up the actual wordlist file path
			wordlist, err := s.wordlistManager.GetWordlist(ctx, wordlistID)
			if err != nil || wordlist == nil {
				continue // Skip missing wordlists
			}

			// Use the actual file path from the database
			wordlistPath := fmt.Sprintf("wordlists/%s", wordlist.FileName)
			wordlistPaths = append(wordlistPaths, wordlistPath)
		}
	}

	var rulePaths []string
	for _, ruleIDStr := range jobExecution.RuleIDs {
		// Convert string ID to int
		ruleID, err := strconv.Atoi(ruleIDStr)
		if err != nil {
			continue // Skip invalid IDs
		}

		// Look up the actual rule file path
		rule, err := s.ruleManager.GetRule(ctx, ruleID)
		if err != nil || rule == nil {
			continue // Skip missing rules
		}

		// Use the actual file path from the database
		rulePath := fmt.Sprintf("rules/%s", rule.FileName)
		rulePaths = append(rulePaths, rulePath)
	}

	// Determine which binary to use: Agent → Job → Default, for the job's
	// engine (empty means hashcat; DetermineBinaryForTask cross-checks it
	// against the stored job row).
	effectiveBinaryID, err := s.jobExecutionService.DetermineBinaryForTask(ctx, agent.ID, jobExecution.ID, jobExecution.Engine)
	if err != nil {
		return fmt.Errorf("failed to determine binary for benchmark: %w", err)
	}

	// Get binary path from binary version
	binaryVersion, err := s.binaryManager.GetVersion(ctx, effectiveBinaryID)
	if err != nil {
		return fmt.Errorf("failed to get binary version %d: %w", effectiveBinaryID, err)
	}
	if binaryVersion == nil {
		return fmt.Errorf("binary version %d not found", effectiveBinaryID)
	}

	// Use the actual binary path - the ID is used as the directory name
	binaryPath := fmt.Sprintf("binaries/%d", binaryVersion.ID)

	// Get enabled devices for the agent
	var enabledDeviceIDs []int
	devices, err := s.deviceRepo.GetByAgentID(agentID)
	if err != nil {
		debug.Error("Failed to get agent devices for benchmark: %v", err)
		// Continue without device specification
	} else {
		// Only include device IDs if some devices are disabled
		hasDisabledDevice := false
		for _, device := range devices {
			if !device.Enabled {
				hasDisabledDevice = true
			} else {
				enabledDeviceIDs = append(enabledDeviceIDs, device.GetHashcatDeviceID())
			}
		}
		// If all devices are enabled, don't include the device list
		if !hasDisabledDevice {
			enabledDeviceIDs = nil
		}
	}

	// Determine which ID and mask to use for the benchmark
	benchmarkEntityID := jobExecution.ID.String()
	maskToUse := jobExecution.Mask

	if layerID != nil && layerMask != "" {
		// This is a layer benchmark - use layer ID and mask
		benchmarkEntityID = layerID.String()
		maskToUse = layerMask

		debug.Log("Requesting layer-specific benchmark", map[string]interface{}{
			"job_id":     jobExecution.ID,
			"layer_id":   layerID,
			"layer_mask": layerMask,
		})
	}

	requestID := fmt.Sprintf("benchmark-%d-%d-%d-%d", agentID, hashlist.HashTypeID, jobExecution.AttackMode, time.Now().Unix())

	debug.Log("Sending enhanced benchmark request to agent", map[string]interface{}{
		"agent_id":        agentID,
		"hash_type":       hashlist.HashTypeID,
		"attack_mode":     jobExecution.AttackMode,
		"request_id":      requestID,
		"wordlist_count":  len(wordlistPaths),
		"rule_count":      len(rulePaths),
		"has_mask":        maskToUse != "",
		"mask":            maskToUse,
		"entity_id":       benchmarkEntityID,
		"is_layer":        layerID != nil,
		"enabled_devices": enabledDeviceIDs,
	})

	// Pick the speed-test parameters from system_settings. These are read live
	// (no restart needed). The TestDuration is split by wordlist compression
	// because compressed wordlists need significantly longer to dictstat-
	// preprocess before hashcat starts producing valid status updates.
	testDuration, speedtestTimeout, minStatusUpdates := s.resolveSpeedTestParameters(ctx, wordlistPaths)

	// Create enhanced benchmark request payload with job-specific configuration
	benchmarkReq := wsservice.BenchmarkRequestPayload{
		RequestID:        requestID,
		JobExecutionID:   benchmarkEntityID,                                                    // LAYER ID for layer benchmarks, JOB ID for regular
		TaskID:           fmt.Sprintf("benchmark-%s-%d", benchmarkEntityID, time.Now().Unix()), // Generate a task ID for the benchmark
		HashType:         hashlist.HashTypeID,
		AttackMode:       int(jobExecution.AttackMode),
		BinaryPath:       binaryPath,
		HashlistID:       jobExecution.HashlistID,
		HashlistPath:     hashlistPath, // Original hashlist for mode 9, processed for others
		WordlistPaths:    wordlistPaths,
		RulePaths:        rulePaths,
		Mask:             maskToUse, // LAYER MASK for layer benchmarks, JOB MASK for regular
		CustomCharsets:   map[string]string(jobExecution.CustomCharsets),
		CharsetFiles:     convertCharsetFiles(jobExecution.CustomCharsetFiles),
		HexCharset:       jobExecution.HexCharset,
		TestDuration:     testDuration,
		TimeoutDuration:  speedtestTimeout,
		MinStatusUpdates: minStatusUpdates,
		ExtraParameters:  agent.ExtraParameters,
		JobAdditionalArgs: func() string {
			if jobExecution.AdditionalArgs != nil {
				return *jobExecution.AdditionalArgs
			}
			return ""
		}(),
		EnabledDevices: enabledDeviceIDs,
		// Engine stamped from the job; JohnFormat left for a later phase.
		Engine: string(models.NormalizeEngine(jobExecution.Engine)),
	}

	// Marshal payload
	payloadBytes, err := json.Marshal(benchmarkReq)
	if err != nil {
		return fmt.Errorf("failed to marshal benchmark request: %w", err)
	}

	// Create WebSocket message
	msg := &wsservice.Message{
		Type:    wsservice.TypeBenchmarkRequest,
		Payload: payloadBytes,
	}

	// Send via WebSocket
	err = s.wsHandler.SendMessage(agent.ID, msg)
	if err != nil {
		return fmt.Errorf("failed to send benchmark request via WebSocket: %w", err)
	}

	debug.Log("Enhanced benchmark request sent successfully", map[string]interface{}{
		"agent_id":   agentID,
		"request_id": requestID,
	})

	return nil
}

// resolveSpeedTestParameters reads the speed-test admin settings live and
// returns the (testDuration, timeoutDuration, minStatusUpdates) triple to put
// in the BenchmarkRequestPayload. The actual logic lives in the shared
// scheduler.ResolveSpeedTestParameters so this legacy path and the scheduler-v2
// benchmark dispatch stay in lockstep (single source of truth).
func (s *JobWebSocketIntegration) resolveSpeedTestParameters(ctx context.Context, wordlistPaths []string) (testDuration, timeoutDuration, minStatusUpdates int) {
	getInt := func(key string) (int, bool) {
		if s.systemSettingsRepo == nil {
			return 0, false
		}
		return s.readIntSetting(ctx, key)
	}
	// Legacy path predates per-agent storage tiers; no tier-aware widening here
	// (scheduler-v2 buildBenchmarkRequest passes the real tier).
	return scheduler.ResolveSpeedTestParameters(getInt, wordlistPaths, "")
}

// readIntSetting fetches a system setting and parses it as int. Returns
// (value, true) on success, (0, false) on any error or non-integer value.
func (s *JobWebSocketIntegration) readIntSetting(ctx context.Context, key string) (int, bool) {
	setting, err := s.systemSettingsRepo.GetSetting(ctx, key)
	if err != nil || setting == nil || setting.Value == nil {
		return 0, false
	}
	v, err := strconv.Atoi(*setting.Value)
	if err != nil {
		return 0, false
	}
	return v, true
}

// formatBenchmarkErrorMessage turns the agent's typed ErrorCode + raw Error
// into an admin-friendly message that surfaces on the job. Falls back to the
// raw error for unknown codes so older agents still produce useful output.
func formatBenchmarkErrorMessage(errorCode, rawError string) string {
	switch errorCode {
	case wsservice.BenchmarkErrorTimeout:
		if rawError != "" {
			return fmt.Sprintf("Speed test timed out before producing a usable result (%s). An admin should increase the speed-test timeout in admin settings (compressed / uncompressed).", rawError)
		}
		return "Speed test timed out before producing a usable result. An admin should increase the speed-test timeout in admin settings (compressed / uncompressed)."
	case wsservice.BenchmarkErrorZeroSpeed:
		if rawError != "" {
			return fmt.Sprintf("Speed test ran but every device reported 0 H/s (%s). The hashcat process likely never finished initialisation; check the agent logs.", rawError)
		}
		return "Speed test ran but every device reported 0 H/s. The hashcat process likely never finished initialisation; check the agent logs."
	default:
		if rawError != "" {
			return rawError
		}
		return "benchmark failed: unknown error"
	}
}

// handleEstimatedKeyspaceOverrun closes out a task that failed with
// AGENT_NO_WORK because it addressed base-keyspace units past the end of the
// wordlist hashcat actually indexes.
//
// This can only happen on a unit flagged base_keyspace_estimated — i.e. the
// hashcat --keyspace pre-flight timed out and base_keyspace was taken from
// wordlists.word_count instead. That count is an upper bound: hashcat skips
// blank and over-length lines, so its keyspace is at or below the raw line
// count (on rockyou, 14,344,384 vs 14,344,391). Unlike effective_keyspace,
// nothing downstream ever corrects base_keyspace, so the tail gap
// [MAX(range_end), base_keyspace) stays open forever and the job hangs just
// short of complete.
//
// The scope is deliberately narrow. AGENT_NO_WORK on a unit with an exact base
// keyspace still means what it always meant (a device that never ran — see
// reportNoWorkIfIdle), and must keep failing loudly; masking it here would hide
// the autotune-skip class this project has already been bitten by. So all three
// conditions must hold: the error is AGENT_NO_WORK, the unit's base is an
// estimate, and the task's range reaches the current tail.
//
// Returns true if it handled the task (caller should stop processing).
func (s *JobWebSocketIntegration) handleEstimatedKeyspaceOverrun(ctx context.Context, agentID int, progress *models.JobProgress) (bool, error) {
	handled, err := resolveEstimatedKeyspaceOverrun(ctx, s.db, progress.TaskID, progress.ErrorMessage)
	if err != nil || !handled {
		return false, err
	}

	taskIDStr := progress.TaskID.String()
	s.cacheCompletion(taskIDStr)
	s.sendTaskCompleteAck(agentID, taskIDStr, true, "keyspace ended earlier than the estimate; range retired")
	return true, nil
}

// resolveEstimatedKeyspaceOverrun is the database half of
// handleEstimatedKeyspaceOverrun: it decides whether this failure is an
// estimated-keyspace overrun and, if so, records the corrected keyspace and
// retires the impossible range.
//
// Split out from the method so the decision can be tested against a real schema
// without standing up the websocket handler and agent plumbing that the
// acknowledgement half needs. All of the behaviour worth testing lives here.
func resolveEstimatedKeyspaceOverrun(ctx context.Context, database *sql.DB, taskID uuid.UUID, errorMessage string) (bool, error) {
	if !strings.Contains(strings.ToLower(errorMessage), "agent_no_work") {
		return false, nil
	}

	var (
		unitID     uuid.UUID
		rangeStart sql.NullInt64
		rangeEnd   sql.NullInt64
		base       sql.NullInt64
		estimated  bool
	)
	err := database.QueryRowContext(ctx, `
		SELECT su.id, jt.range_start, jt.range_end, su.base_keyspace, su.base_keyspace_estimated
		FROM job_tasks jt
		JOIN scheduling_units su ON su.id = jt.scheduling_unit_id
		WHERE jt.id = $1
	`, taskID).Scan(&unitID, &rangeStart, &rangeEnd, &base, &estimated)
	if err == sql.ErrNoRows {
		// Legacy task with no scheduling unit — not our case.
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load task/unit for overrun check: %w", err)
	}

	if !estimated || !rangeStart.Valid || !rangeEnd.Valid || !base.Valid {
		return false, nil
	}
	// Only the tail. A no-work failure in the middle of the keyspace is a real
	// failure — the words are there, so something else went wrong.
	if rangeEnd.Int64 < base.Int64 {
		return false, nil
	}
	// Guard against shrinking to zero on a unit that has never run: that would
	// complete a job that did no work at all.
	if rangeStart.Int64 <= 0 {
		debug.Warning("Task %s reported no work over the whole estimated keyspace of unit %s; treating as a real failure, not an overrun",
			taskID, unitID)
		return false, nil
	}

	debug.Warning("Estimated base keyspace for unit %s overran the real wordlist size: task %s (range %d-%d) tested nothing. "+
		"Shrinking base_keyspace %d → %d and closing the tail. Raise Admin Settings > Job Execution > Keyspace Calculation Timeout "+
		"so hashcat --keyspace can complete and this estimate is not needed.",
		unitID, taskID, rangeStart.Int64, rangeEnd.Int64, base.Int64, rangeStart.Int64)

	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin overrun tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// The real keyspace ends where this task started. Recording it clears the
	// tail gap for good rather than papering over one dispatch of it.
	if _, err := tx.ExecContext(ctx, `
		UPDATE scheduling_units
		SET base_keyspace = $1, base_keyspace_estimated = FALSE, updated_at = NOW()
		WHERE id = $2
	`, rangeStart.Int64, unitID); err != nil {
		return false, fmt.Errorf("shrink unit base_keyspace: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE job_executions je
		SET base_keyspace = $1, base_keyspace_estimated = FALSE, updated_at = NOW()
		FROM scheduling_units su
		WHERE su.id = $2 AND je.id = su.parent_job_id
	`, rangeStart.Int64, unitID); err != nil {
		return false, fmt.Errorf("shrink job base_keyspace: %w", err)
	}
	// Drop the impossible interval and task rather than leaving a failed row:
	// the range no longer exists, so there is nothing to retry or report.
	if _, err := tx.ExecContext(ctx, `DELETE FROM job_keyspace_intervals WHERE task_id = $1`, taskID); err != nil {
		return false, fmt.Errorf("delete overrun interval: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM job_tasks WHERE id = $1`, taskID); err != nil {
		return false, fmt.Errorf("delete overrun task: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit overrun fix: %w", err)
	}
	return true, nil
}

// HandleJobProgress processes job progress updates from agents
func (s *JobWebSocketIntegration) HandleJobProgress(ctx context.Context, agentID int, progress *models.JobProgress) error {
	debug.Log("Processing job progress from agent", map[string]interface{}{
		"agent_id":           agentID,
		"task_id":            progress.TaskID,
		"keyspace_processed": progress.KeyspaceProcessed,
		"effective_progress": progress.EffectiveProgress,
		"progress_percent":   progress.ProgressPercent,
		"hash_rate":          progress.HashRate,
	})

	// Validate task exists before processing
	task, err := s.jobTaskRepo.GetByID(ctx, progress.TaskID)
	if err != nil {
		// Log and ignore progress updates for non-existent tasks (could be orphaned)
		debug.Warning("Received progress for non-existent task %d (ignoring): agent=%d, error=%v", progress.TaskID, agentID, err)
		// Don't return error - just ignore the update
		return nil
	}

	// Scheduler-v2 progress ingestion. No-op for legacy tasks (no
	// scheduling_unit_id). Updates restore_point, last_activity_at,
	// and on first-progress, scheduling_units.effective_keyspace +
	// is_accurate_keyspace. Errors are logged and ignored — the
	// legacy update path below handles all user-visible state.
	if v2Err := scheduler.IngestProgressV2(ctx, &db.DB{DB: s.db}, progress.TaskID, progress.KeyspaceProcessed, progress.TotalEffectiveKeyspace); v2Err != nil {
		debug.Warning("scheduler-v2 progress ingestion for task %s failed (legacy path continues): %v", progress.TaskID, v2Err)
	}

	// Refresh agent_benchmarks.speed from the observed hash rate.
	// Without this the dispatcher keeps using the stale benchmark for
	// chunk sizing (1.07 GH/s in the live bug report) even when the
	// agent is actually running at 3.71 GH/s, so chunks under-shoot
	// the configured target. Best-effort; failure does not break
	// progress handling.
	if benchErr := s.refreshBenchmarkFromObserved(ctx, agentID, task.JobExecutionID, progress.TaskID, progress); benchErr != nil {
		debug.Warning("benchmark refresh from observed speed (agent=%d, task=%s): %v", agentID, progress.TaskID, benchErr)
	}

	// Operator-initiated stop (agent Ctrl+C / agent shutdown / explicit
	// StopJob / preemption / chunk-overrun guard). The agent sends
	// status="stopped" with the last-known KeyspaceProcessed (Step 10c-1)
	// instead of empty zeros. Treat this as truncate-and-preserve: ingest
	// the final restore_point, then RecoverTaskByID truncates the interval
	// at that point and marks task+interval 'completed'. The unprocessed
	// portion of the original range automatically becomes a gap,
	// re-dispatchable to a different agent. NO progress overwrite to 0%.
	//
	// This MUST run before the ownership check below (GH #77). Any
	// server-initiated stop makes the agent send BOTH this stopped-progress
	// AND a task_stop_ack, and whichever lands first wins. When the ack
	// wins, ClearStoppedTaskAgent has already NULLed agent_id, so the
	// ownership check would reject this message and the recovery would
	// never run — leaving the task 'pending' with its keyspace interval
	// still 'assigned', i.e. a range that firstGap treats as covered
	// forever. Hence the guard is "owned by this agent OR the link was
	// already cleared". Running twice is harmless: RecoverTaskByID's
	// terminal-status guards make the second call a no-op, and
	// IngestProgressV2 clamps restore_point to range_end so the
	// new_restore_within_range CHECK can't fire.
	if progress.Status == "stopped" && (task.AgentID == nil || *task.AgentID == agentID) {
		// No IngestProgressV2 call here: the unconditional one above already
		// ran with these exact arguments, so the final restore_point is
		// persisted before we recover against it.
		database := &db.DB{DB: s.db}
		// A stop is benign, so when hashcat left no resumable restore
		// point the task and interval rows are DELETED instead of marked
		// 'failed' — HasFailedTasks is a COUNT(*) > 0, so one such row
		// would permanently fail a job that stopped exactly as designed.
		//
		// The CrackedCount gate closes the one window the DB-side delete
		// guard can't see: a crack batch still in flight behind this
		// status message has not yet bumped the task's crack counters, so
		// the guard would let the delete through and
		// hashes.cracked_by_task_id (ON DELETE SET NULL) would lose the
		// attribution the loopback delta INNER JOINs on. When this
		// message itself carries cracks, keep the row as 'cancelled'
		// instead — NOT 'failed', which would re-introduce exactly the
		// job-poisoning this whole change exists to remove.
		recoverFn := scheduler.RecoverStoppedTaskByID
		if progress.CrackedCount != 0 {
			recoverFn = scheduler.RecoverStoppedTaskWithCracksByID
		}
		// A John node chunk is ATOMIC: the interleaved split (line_number %
		// node_count) means a stopped chunk covers no contiguous prefix, so it
		// must re-open its WHOLE [range_start, range_end) node range rather than
		// truncate-and-preserve at a restore_point (which John never records —
		// see IngestProgressV2). Select the whole-range recovery variant for
		// John; hashcat keeps the byte-identical truncate path above.
		if models.NormalizeEngine(s.jobEngine(ctx, task.JobExecutionID)) == models.BinaryTypeJohn {
			recoverFn = scheduler.RecoverStoppedJohnTaskByID
			if progress.CrackedCount != 0 {
				recoverFn = scheduler.RecoverStoppedJohnTaskWithCracksByID
			}
		}
		if _, rerr := recoverFn(ctx, database, progress.TaskID, s.stopReasonForTask(ctx, progress.TaskID, "agent stopped by operator")); rerr != nil {
			if errors.Is(rerr, scheduler.ErrTaskGone) {
				// The stop-ack won the race and already discarded the row.
				debug.Info("stopped-progress for task %s: already recovered and discarded", progress.TaskID)
			} else {
				debug.Warning("recovery on stopped task %s: %v", progress.TaskID, rerr)
			}
		}
		// ACK so the agent doesn't retry.
		taskIDStr := progress.TaskID.String()
		s.cacheCompletion(taskIDStr)
		s.sendTaskCompleteAck(agentID, taskIDStr, true, "task stopped by operator")
		return nil
	}

	// Verify the task is assigned to this agent
	if task.AgentID == nil || *task.AgentID != agentID {
		// Check if this task is stopping (agent was told to stop but hasn't ack'd yet)
		// In this case, we should silently ignore the progress since the task is being stopped
		// Note: With the proper fix, agent_id won't be cleared until stop ack, so this is mostly
		// for backwards compatibility with any in-flight transitions
		if task.DetailedStatus == "stopping" {
			debug.Log("Ignoring progress from stopping task", map[string]interface{}{
				"task_id":  progress.TaskID,
				"agent_id": agentID,
			})
			// Silently ignore - don't return error
			return nil
		}

		expectedAgent := 0
		if task.AgentID != nil {
			expectedAgent = *task.AgentID
		}
		debug.Error("Progress from wrong agent: task=%d, expected=%d, actual=%d", progress.TaskID, expectedAgent, agentID)
		return fmt.Errorf("task not assigned to this agent")
	}

	// Update task status to running if it's still assigned
	if task.Status == models.JobTaskStatusAssigned {
		// Use StartTask to update both status and started_at timestamp
		err = s.jobTaskRepo.StartTask(ctx, progress.TaskID)
		if err != nil {
			debug.Log("Failed to start task", map[string]interface{}{
				"task_id": progress.TaskID,
				"error":   err.Error(),
			})
			// Fallback to just updating status
			err = s.jobTaskRepo.UpdateStatus(ctx, progress.TaskID, models.JobTaskStatusRunning)
			if err != nil {
				debug.Log("Failed to update task status to running", map[string]interface{}{
					"task_id": progress.TaskID,
					"error":   err.Error(),
				})
			}
		} else {
			debug.Log("Started task", map[string]interface{}{
				"task_id": progress.TaskID,
			})
		}

		// If this is an increment layer task starting for the first time, update layer status to running
		if task.IncrementLayerID != nil {
			layer, err := s.jobIncrementLayerRepo.GetByID(ctx, *task.IncrementLayerID)
			if err != nil {
				debug.Error("Failed to get layer for status update: %v", err)
			} else if layer.Status == models.JobIncrementLayerStatusPending {
				debug.Log("Updating layer status from pending to running", map[string]interface{}{
					"layer_id": task.IncrementLayerID,
					"task_id":  progress.TaskID,
				})

				err = s.jobIncrementLayerRepo.UpdateStatus(ctx, *task.IncrementLayerID, models.JobIncrementLayerStatusRunning)
				if err != nil {
					debug.Error("Failed to update layer status to running: %v", err)
				} else {
					debug.Log("Layer status updated to running", map[string]interface{}{
						"layer_id": task.IncrementLayerID,
					})
				}
			}
		}
	}

	// Update task effective keyspace from hashcat progress[1] if we haven't already
	// IMPORTANT: For keyspace-split tasks (mask attacks with --skip/--limit), progress[1] reports the
	// ENTIRE job's effective keyspace, not the chunk's. We should NOT update effective keyspace for
	// keyspace-split tasks because we already calculated proportional values during task creation.
	// Only update for rule-split tasks where progress[1] correctly reflects the chunk's rule range.
	if progress.TotalEffectiveKeyspace != nil && progress.TotalEffectiveKeyspace.IsPositive() && !task.IsActualKeyspace && !task.IsKeyspaceSplit {
		// IMPORTANT: progress.TotalEffectiveKeyspace is the CHUNK's actual keyspace size (not cumulative!)
		// It represents the total keyspace for this specific chunk's rules (only valid for rule-split tasks)
		chunkActualKeyspace := *progress.TotalEffectiveKeyspace

		// Get the current start position (where this chunk begins in the cumulative keyspace)
		effectiveStart := models.NewBigInt(0)
		if task.EffectiveKeyspaceStart != nil {
			effectiveStart = *task.EffectiveKeyspaceStart
		}

		// Calculate new end = start + chunk's actual size
		actualEffectiveEnd := effectiveStart.Add(chunkActualKeyspace)

		// Update task with actual values AND store chunk size for cascade calculations
		err = s.jobTaskRepo.UpdateTaskEffectiveKeyspaceWithChunkSize(ctx, progress.TaskID,
			effectiveStart, actualEffectiveEnd, chunkActualKeyspace)
		if err != nil {
			debug.Error("Failed to update task effective keyspace from progress[1]: %v", err)
		} else {
			debug.Info("Updated task %s: start=%s, end=%s, chunk_size=%s (is_actual_keyspace=true)",
				progress.TaskID, effectiveStart.String(), actualEffectiveEnd.String(), chunkActualKeyspace.String())

			// Get job execution repository for effective keyspace updates
			database := &db.DB{DB: s.db}
			jobExecRepo := repository.NewJobExecutionRepository(database)

			// Get job details for keyspace update logic
			job, err := jobExecRepo.GetByID(ctx, task.JobExecutionID)
			if err != nil {
				debug.Error("Failed to get job for keyspace update: %v", err)
			} else {
				// Handle increment mode jobs differently - update layer, then recalc job total.
				// Skip the cascade if the layer already has an accurate effective_keyspace
				// (set by --total-candidates at layer init), since the chunk's progress[1] only
				// represents one chunk's keyspace and would clobber the layer total for
				// multi-chunk layers.
				if job.IncrementMode != "" && job.IncrementMode != "off" && task.IncrementLayerID != nil {
					existingLayer, layerErr := s.jobIncrementLayerRepo.GetByID(ctx, *task.IncrementLayerID)
					if layerErr != nil {
						debug.Warning("Failed to fetch layer for accuracy check, proceeding with overwrite: %v", layerErr)
					}
					if existingLayer != nil && existingLayer.IsAccurateKeyspace {
						debug.Info("Skipping layer %s effective_keyspace overwrite: already accurate from --total-candidates",
							*task.IncrementLayerID)
					} else {
						// Layer is still using an estimate — replace it with the chunk's actual value.
						// Note: this is correct for single-chunk layers; for multi-chunk layers it remains a
						// pre-existing limitation that Step 3 (--total-candidates at init) sidesteps.
						err = s.jobIncrementLayerRepo.UpdateEffectiveKeyspace(ctx, *task.IncrementLayerID, chunkActualKeyspace)
						if err != nil {
							debug.Error("Failed to update layer effective keyspace: %v", err)
						} else {
							debug.Info("Updated layer %s effective_keyspace to %s (actual from hashcat)",
								*task.IncrementLayerID, chunkActualKeyspace.String())

							// Recalculate job's total effective keyspace as sum of all layers
							totalKeyspace, err := s.jobIncrementLayerRepo.GetTotalEffectiveKeyspace(ctx, task.JobExecutionID)
							if err != nil {
								debug.Error("Failed to get total effective keyspace from layers: %v", err)
							} else {
								err = jobExecRepo.UpdateEffectiveKeyspace(ctx, task.JobExecutionID, totalKeyspace)
								if err != nil {
									debug.Error("Failed to update job effective keyspace from layer sum: %v", err)
								} else {
									oldEffective := models.NewBigInt(0)
									if job.EffectiveKeyspace != nil {
										oldEffective = *job.EffectiveKeyspace
									}
									debug.Info("Updated increment job %s effective_keyspace from %s to %s (sum of all layers)",
										task.JobExecutionID, oldEffective.String(), totalKeyspace.String())
								}
							}
						}
					}
				} else if task.ChunkNumber != nil && *task.ChunkNumber == 1 {
					// Regular (non-increment) single-task jobs - update effective_keyspace to match actual
					// This ensures progress calculations use actual keyspace, not estimates
					// Check if this is the only task for this job
					allTasks, err := s.jobTaskRepo.GetTasksByJobExecution(ctx, task.JobExecutionID)
					if err == nil && len(allTasks) == 1 {
						// Single task job - update effective_keyspace to match actual total
						if job.EffectiveKeyspace != nil {
							newEffectiveKeyspace := chunkActualKeyspace
							if job.EffectiveKeyspace.Cmp(newEffectiveKeyspace) != 0 {
								err = jobExecRepo.UpdateEffectiveKeyspace(ctx, task.JobExecutionID, newEffectiveKeyspace)
								if err != nil {
									debug.Error("Failed to update job effective keyspace to actual: %v", err)
								} else {
									debug.Info("Updated job %s effective_keyspace from %s (estimated) to %s (actual from hashcat)",
										task.JobExecutionID, job.EffectiveKeyspace.String(), newEffectiveKeyspace.String())
								}
							}
						}
					}
				}
			}

			// CASCADE: Recalculate all subsequent chunks' positions
			// IMPORTANT: Only do this for rule-split tasks where chunk_actual_keyspace accurately represents
			// the chunk's portion of work. For keyspace-split tasks, hashcat's progress[1] reports the
			// ENTIRE job's effective keyspace (not just the chunk's), so cascade recalculation would corrupt
			// the effective keyspace chain with incorrect values.
			// task.ChunkNumber may be nil for scheduler-v2 tasks (which are
			// interval-based, not sequence-numbered). Skip the cascade
			// recalculation in that case — v2 tracks coverage via
			// job_keyspace_intervals, not chunk_number ordering.
			if task.ChunkNumber != nil && *task.ChunkNumber > 0 && !task.IsKeyspaceSplit {
				err = s.recalculateSubsequentChunks(ctx, task.JobExecutionID, *task.ChunkNumber)
				if err != nil {
					debug.Error("Failed to cascade update subsequent chunks: %v", err)
				} else {
					debug.Info("Cascaded effective keyspace updates to chunks after chunk %d", *task.ChunkNumber)
				}
			}
		}
	}

	// Store progress in memory
	s.progressMutex.Lock()
	s.taskProgressMap[progress.TaskID.String()] = progress
	s.progressMutex.Unlock()

	// Check if this is a failure update
	if progress.Status == "failed" && progress.ErrorMessage != "" {
		// Check if this is an agent-side rejection (not an execution failure)
		// Agent rejections happen when the agent is already running a task
		isAgentRejection := strings.Contains(progress.ErrorMessage, "cannot accept task") ||
			strings.Contains(progress.ErrorMessage, "already running task")

		if isAgentRejection {
			// Agent rejected because it's still mid-cleanup of its prior
			// task — scheduler-side race against the agent's local
			// activeJobs map. NOT an agent fault.
			//
			// Per user-stated principle: "A rejected task isn't a failed
			// task — it gets redone." Marking the row 'failed' (the
			// previous approach) polluted the task list and triggered
			// per-tuple failure attribution against a healthy agent.
			// Better: DELETE the just-inserted task+interval rows. The
			// dispatcher's gap query naturally reopens the range; the
			// next cycle (after the 5s MarkRejected cooldown) re-issues.
			//
			// Recovery steps:
			//  1. MarkRejected so the next scheduler-v2 cycles skip this
			//     agent for `rejectionCooldown` (5s) and the race quiets
			//     down instead of looping a rejection storm.
			//  2. DELETE the rejected task and its interval row. Safe
			//     because the rows were just inserted milliseconds ago;
			//     no downstream references (no progress updates, no
			//     completion handlers, no benchmark writes).
			//  3. ACK the agent so it doesn't retry.
			debug.Warning("Agent rejected task assignment (race — deleting and re-dispatching after cooldown): task=%s, agent=%d, reason=%s",
				progress.TaskID, agentID, progress.ErrorMessage)

			s.wsHandler.MarkRejected(agentID)

			// Delete interval first (it has FK to task_id), then task.
			// Best-effort: log on error, continue. If the rows are
			// somehow already gone, the DELETEs are safe no-ops.
			if _, delErr := s.db.ExecContext(ctx, `
				DELETE FROM job_keyspace_intervals WHERE task_id = $1
			`, progress.TaskID); delErr != nil {
				debug.Warning("delete interval for rejected task %s: %v", progress.TaskID, delErr)
			}
			if _, delErr := s.db.ExecContext(ctx, `
				DELETE FROM job_tasks WHERE id = $1
			`, progress.TaskID); delErr != nil {
				debug.Warning("delete rejected task %s: %v", progress.TaskID, delErr)
			}

			taskIDStr := progress.TaskID.String()
			s.cacheCompletion(taskIDStr)
			s.sendTaskCompleteAck(agentID, taskIDStr, true, "task rejected (race): "+progress.ErrorMessage)

			return nil
		}

		// Estimated-keyspace overrun: the unit's base_keyspace came from stored
		// word counts (the --keyspace pre-flight timed out), which is an UPPER
		// bound, so the final chunk can address words past the end of what
		// hashcat actually indexes. hashcat then exits 0 having tested nothing
		// and the agent reports AGENT_NO_WORK. Treating that as a transient
		// failure re-dispatches the same impossible range forever and strands
		// the job just short of 100%. Instead, take it as the measurement it is
		// — the real keyspace ends here — and shrink the unit to match.
		if handled, hErr := s.handleEstimatedKeyspaceOverrun(ctx, agentID, progress); hErr != nil {
			debug.Warning("estimated-keyspace overrun check for task %s: %v", progress.TaskID, hErr)
		} else if handled {
			return nil
		}

		debug.Log("Task failed with error", map[string]interface{}{
			"task_id": progress.TaskID,
			"error":   progress.ErrorMessage,
		})

		// Mark the task row as failed (clears agent_id atomically when known
		// so the agent is freed for new work). This is local-to-the-task
		// bookkeeping; the JOB-level decision is delegated to the
		// attribution machinery below.
		if task.AgentID != nil {
			if err := s.jobTaskRepo.MarkTaskFailedPermanentlyAndClearAgentStatus(ctx, progress.TaskID, *task.AgentID, progress.ErrorMessage); err != nil {
				debug.Error("Failed to atomically fail task and clear agent status: %v", err)
			}
		} else {
			if err := s.jobTaskRepo.MarkTaskFailedPermanently(ctx, progress.TaskID, progress.ErrorMessage); err != nil {
				debug.Error("Failed to mark task as permanently failed: %v", err)
			}
		}

		// Scheduler-v2 recovery: mark the interval failed so its keyspace
		// range becomes a gap again. The next cycle will re-issue it to
		// the same agent (if other_agents_failed=0) or, post-attribution,
		// to a different agent if this agent has been blocklisted for
		// this job. RecoverTaskByID is a no-op for legacy tasks
		// (Handled=false), so this is safe to call unconditionally.
		database := &db.DB{DB: s.db}
		if _, recErr := scheduler.RecoverTaskByID(ctx, database, progress.TaskID, "agent-reported failure: "+progress.ErrorMessage); recErr != nil {
			debug.Warning("scheduler-v2 recovery for failed task %s: %v", progress.TaskID, recErr)
		}

		// Delegate the JOB-level decision (blocklist, fail job after N,
		// multi-agent failover, etc.) to the existing attribution
		// machinery — the same code path that runs on benchmark failures.
		// AttributeBenchmarkFailure is misnamed (it handles task failures
		// too) but its body is generic agent/job/mode/hash_type policy.
		// Without this delegation we'd hit the runaway-dispatch
		// pathology of 2026-05-17: every task failure blindly flipped the
		// job to 'failed', no per-tuple thresholds, no cross-agent
		// failover, no all-agents-blocklisted protection.
		//
		// Look up the attack_mode + hash_type from the parent job since
		// they aren't carried on the progress message.
		jobExec, jeErr := s.jobExecutionService.GetJobExecutionByID(ctx, task.JobExecutionID)
		if jeErr != nil {
			debug.Warning("Failed to load job %s for task-failure attribution: %v", task.JobExecutionID, jeErr)
		} else {
			hashlist, hlErr := s.hashlistRepo.GetByID(ctx, jobExec.HashlistID)
			if hlErr != nil {
				debug.Warning("Failed to load hashlist %d for task-failure attribution: %v", jobExec.HashlistID, hlErr)
			} else {
				entityID := task.JobExecutionID.String()
				if task.IncrementLayerID != nil {
					entityID = task.IncrementLayerID.String()
				}
				scope := taskBenchmarkScope(ctx, s.benchmarkRepo, progress.TaskID, agentID, jobExec.Engine)
				if attrErr := s.jobSchedulingService.AttributeBenchmarkFailure(
					ctx, agentID, scope, jobExec.AttackMode, hashlist.HashTypeID, entityID, progress.ErrorMessage,
				); attrErr != nil {
					debug.Warning("Task-failure attribution for task %s (agent=%d, job=%s): %v",
						progress.TaskID, agentID, task.JobExecutionID, attrErr)
				}
			}
		}

		// Bookkeeping cleanup (release reservations, etc.) — separate from
		// the policy decision above.
		if err = s.jobExecutionService.HandleTaskCompletion(ctx, progress.TaskID); err != nil {
			debug.Log("Failed to handle failed task cleanup", map[string]interface{}{
				"task_id": progress.TaskID,
				"error":   err.Error(),
			})
		}

		// ACK so the agent stops retrying.
		taskIDStr := progress.TaskID.String()
		s.cacheCompletion(taskIDStr)
		s.sendTaskCompleteAck(agentID, taskIDStr, true, "task failed: "+progress.ErrorMessage)

		return nil
	}

	// Check if all hashes cracked flag is set (status code 6 from hashcat)
	// This check must happen BEFORE status-specific processing because the agent sends this
	// flag with status="running" when hashcat reports status code 6 in JSON output
	if progress.AllHashesCracked {
		debug.Info("Task %s reported all hashes cracked (hashcat status code 6) - triggering hashlist completion handler", progress.TaskID)

		// Part 18a: When all hashes are cracked, the task has fully processed its keyspace
		// Set keyspace_processed to the full chunk size (even if restore_point is 0 due to instant completion)
		fullKeyspaceProcessed := task.KeyspaceEnd - task.KeyspaceStart
		effectiveProcessed := models.NewBigInt(fullKeyspaceProcessed)
		if task.EffectiveKeyspaceEnd != nil && task.EffectiveKeyspaceStart != nil {
			effectiveProcessed = task.EffectiveKeyspaceEnd.Sub(*task.EffectiveKeyspaceStart)
		}

		// Update task progress to 100% so the task shows correct completion status
		var hashRatePtr *int64
		if progress.HashRate > 0 {
			hashRatePtr = &progress.HashRate
		}
		if err := s.jobTaskRepo.UpdateProgress(ctx, progress.TaskID, fullKeyspaceProcessed, effectiveProcessed, hashRatePtr, 100.0); err != nil {
			debug.Error("Failed to update task progress for all-hashes-cracked: %v", err)
		} else {
			debug.Info("Updated task %s progress to 100%% for all-hashes-cracked (keyspace_processed=%d, effective=%s)",
				progress.TaskID, fullKeyspaceProcessed, effectiveProcessed.String())
		}

		// Store device-level performance metrics so CalculateAndStoreAverageSpeed() has data
		// For fast-completing jobs (status 6), this is the only progress update we get
		if err := s.jobSchedulingService.ProcessTaskProgress(ctx, progress.TaskID, progress); err != nil {
			debug.Warning("Failed to store task metrics for all-hashes-cracked: %v", err)
		}

		// Determine expected crack count for processing status
		// Agent should send this in progress.CrackedCount, but if it's 0, get from hashlist
		expectedCracks := progress.CrackedCount

		// Get job to find hashlist ID
		job, err := s.jobExecutionService.GetJobExecutionByID(ctx, task.JobExecutionID)
		if err != nil {
			debug.Error("Failed to get job for hashlist completion check: %v", err)
		} else {
			database := &db.DB{DB: s.db}

			// If agent didn't report crack count, get it from hashlist as fallback
			if expectedCracks == 0 {
				hashlistRepo := repository.NewHashListRepository(database)
				hashlist, hashlistErr := hashlistRepo.GetByID(ctx, job.HashlistID)
				if hashlistErr != nil {
					debug.Error("Failed to get hashlist for crack count fallback: %v", hashlistErr)
				} else if hashlist.CrackedHashes > 0 {
					expectedCracks = hashlist.CrackedHashes
					debug.Warning("Agent sent CrackedCount=0 for AllHashesCracked, using hashlist cracked count as fallback: %d", expectedCracks)
				}
			}

			// Part 18h: Set THIS job's progress to 100% IMMEDIATELY when AllHashesCracked is received.
			// This prevents race conditions where ProcessJobCompletion (layer-based completion)
			// might complete the job before HandleHashlistFullyCracked can set 100% progress.
			// The polling service skips completed jobs, so we must set 100% BEFORE completion.
			jobExecRepo := repository.NewJobExecutionRepository(database)
			if err := jobExecRepo.UpdateProgressPercent(ctx, task.JobExecutionID, 100.0); err != nil {
				debug.Warning("Failed to set job %s progress to 100%% on AllHashesCracked: %v", task.JobExecutionID, err)
			} else {
				debug.Info("Set job %s progress to 100%% on AllHashesCracked (status code 6)", task.JobExecutionID)
			}

			// Part 18j: Sync effective_keyspace to match processed_keyspace for 100% display
			// When all hashes are cracked early, the job didn't process the full keyspace.
			// To ensure progress shows 100%, set effective_keyspace = processed_keyspace.
			currentJob, jobErr := jobExecRepo.GetByID(ctx, task.JobExecutionID)
			if jobErr == nil && currentJob.ProcessedKeyspace.IsPositive() {
				if err := jobExecRepo.UpdateEffectiveKeyspace(ctx, task.JobExecutionID, currentJob.ProcessedKeyspace); err != nil {
					debug.Warning("Failed to sync effective_keyspace on AllHashesCracked: %v", err)
				} else {
					debug.Info("Synced effective_keyspace to processed_keyspace (%s) for 100%% display on AllHashesCracked",
						currentJob.ProcessedKeyspace.String())
				}
				// Also sync dispatched_keyspace
				if err := jobExecRepo.UpdateDispatchedKeyspace(ctx, task.JobExecutionID, currentJob.ProcessedKeyspace); err != nil {
					debug.Warning("Failed to sync dispatched_keyspace on AllHashesCracked: %v", err)
				}
			}

			// Part 18f, contract preserved and ordering fixed: the
			// hashlist-fully-cracked handler must fire on EVERY path out of this
			// branch — that is the contract the old "ALWAYS trigger BEFORE the
			// early return" comment was protecting, and several arms below do
			// return early. What it must NOT do is fire FIRST.
			//
			// It used to be spawned right here, above the SetTaskProcessing call
			// below. That goroutine reaches
			// HashlistCompletionService.completeJob, whose reconcile terminalises
			// this job's non-terminal tasks, while this function still had ~1.1s
			// of processCrackedHashes work to do before recording the triggering
			// task as 'processing'. Whether the reconcile observed this task as
			// 'processing' (with its expected_crack_count set) or still as
			// 'running' was therefore a coin flip — and losing that flip is how a
			// task that had finished its whole range and cracked the last hash
			// got cancelled out from under its own crack handshake, resurrected
			// to 'processing' by the then-unguarded SetTaskProcessing, and left
			// sitting there until the agent disconnected and it was mislabelled
			// as failed.
			//
			// A deferred call fixes both halves at once, which is why this is a
			// defer and not a call duplicated at each exit: registering it here
			// means no `return` below can skip it (the "always" the old comment
			// wanted), and running it at function exit means it is strictly AFTER
			// the SetTaskProcessing handling on every arm, including the arms
			// that return early (the ordering we need). One registration is
			// exactly one invocation, so there is no double-fire to guard
			// against — and a second invocation would mean two concurrent
			// completion passes over the same hashlist, each stopping the
			// other's tasks.
			//
			// This stays inside the branch where the job lookup succeeded:
			// without the job we have no HashlistID to hand the handler, exactly
			// as before.
			defer s.triggerHashlistFullyCracked(job.HashlistID, progress.TaskID)

			// Set task to processing if we have expected cracks
			if expectedCracks > 0 {
				debug.Info("Task %s expects %d cracks from all-hashes-cracked - setting to processing status to wait for batches",
					progress.TaskID, expectedCracks)

				// Part 18i: Process any cracked hashes in this message BEFORE returning.
				// This ensures the final crack that triggered AllHashesCracked is added to potfile.
				// Without this, the early return would skip processCrackedHashes at the end of the function.
				if progress.CrackedCount > 0 && len(progress.CrackedHashes) > 0 {
					if _, err := s.processCrackedHashes(ctx, progress.TaskID, progress.CrackedHashes); err != nil {
						debug.Error("Failed to process cracked hashes on AllHashesCracked: %v", err)
					} else {
						debug.Info("Processed %d cracked hashes from AllHashesCracked message for task %s",
							len(progress.CrackedHashes), progress.TaskID)
					}
				}

				// Set task to processing with expected crack count
				err = s.jobTaskRepo.SetTaskProcessing(ctx, progress.TaskID, expectedCracks)
				switch {
				case errors.Is(err, repository.ErrTaskTerminal):
					// The task was already finalised by someone else: an
					// operator stop, a recovery, or another agent's
					// all-hashes-cracked pass over the same hashlist reaching
					// HashlistCompletionService.completeJob, whose reconcile
					// terminalises this job's other non-terminal tasks. (Its
					// OWN trigger can no longer land here — the spawn is
					// deferred to after this switch precisely so the reconcile
					// observes this task as 'processing', and it skips the
					// triggering task anyway.)
					//
					// Before the repository guard existed, this call silently
					// resurrected such a 'cancelled' row into 'processing',
					// where nothing was left to move it out; the task sat
					// there until the agent disconnected and it was
					// mislabelled as failed. Do NOT resurrect and do NOT fall
					// through to the completion block below — just ACK so the
					// agent stops retrying.
					debug.Info("Task %s already terminal on all-hashes-cracked, not resurrecting to processing: %v",
						progress.TaskID, err)
					allCrackedTaskIDStr := progress.TaskID.String()
					s.cacheCompletion(allCrackedTaskIDStr)
					s.sendTaskCompleteAck(agentID, allCrackedTaskIDStr, true, "task already terminal")
					return nil
				case err != nil:
					debug.Error("Failed to set task processing for all-hashes-cracked: %v", err)
					// Continue anyway - hashlist completion will still proceed
				default:
					debug.Info("Task set to processing for all-hashes-cracked, waiting for crack batches [task_id=%s, expected_cracks=%d]",
						progress.TaskID, expectedCracks)

					// The crack batches for this task may already have landed
					// and been counted while we were doing the ~1s of DB work
					// above (they arrive on their own goroutines with no
					// ordering against this message). In that case the
					// handshake is already satisfied and nobody else will look
					// again, so re-evaluate from the DB right now.
					if finalized, ferr := s.TryFinalizeTask(ctx, progress.TaskID); ferr != nil {
						debug.Warning("Finalization re-check after all-hashes-cracked failed for task %s: %v", progress.TaskID, ferr)
					} else if finalized {
						debug.Info("Task %s finalized immediately after all-hashes-cracked (batches had already arrived)", progress.TaskID)
						// The task is no longer 'processing', so the
						// job-processing check below would be reasoning about
						// state that no longer exists.
						return nil
					}

					// Check if this was the last task with pending work for the job
					// If so, set job to processing status as well
					s.checkJobProcessingStatus(ctx, task.JobExecutionID)

					// Return early to prevent Status=="completed" block from completing the task
					// HandleHashlistFullyCracked was already triggered above
					return nil
				}
			}
		}
	}

	// Check if this is a completion update
	if progress.Status == "completed" {
		// Post-completion cooldown: the agent told us "completed" but its
		// local activeJobs map stays populated for ~1-2s while crack
		// batches drain and hashcat process cleanup finishes. During that
		// window any new dispatch gets rejected with "already running
		// task X". MarkRejected (semantically "agent is in a state-change
		// cleanup window") makes the next ~5s of scheduler-v2 cycles
		// skip this agent, preventing the doomed dispatch.
		s.wsHandler.MarkRejected(agentID)

		taskIDStr := progress.TaskID.String()

		// Idempotent handling: check if this completion was already processed (GH Issue #12)
		if s.isCompletionCached(taskIDStr) {
			debug.Log("Completion already processed (idempotent), sending ACK", map[string]interface{}{
				"task_id":  progress.TaskID,
				"agent_id": agentID,
			})
			// Send ACK for duplicate completion without reprocessing
			s.sendTaskCompleteAck(agentID, taskIDStr, true, "completion already processed")
			return nil
		}

		// CRITICAL: Check database task status to prevent race condition
		// A task that was set to "processing" (waiting for crack_batches_complete) should not
		// be completed by a duplicate completion message with cracked_count=0
		dbTask, err := s.jobTaskRepo.GetByID(ctx, progress.TaskID)
		if err != nil {
			debug.Error("Failed to get task status for completion check: %v", err)
			return fmt.Errorf("failed to get task: %w", err)
		}

		// If task is already in "processing" state, it's waiting for crack_batches_complete
		// Ignore this completion message to prevent premature completion with wrong crack count
		if dbTask.Status == models.JobTaskStatusProcessing {
			debug.Log("Task is in processing state, ignoring duplicate completion message", map[string]interface{}{
				"task_id":         progress.TaskID,
				"expected_cracks": dbTask.ExpectedCrackCount,
				"received_cracks": dbTask.ReceivedCrackCount,
				"progress_cracks": progress.CrackedCount,
			})
			// Send ACK so agent doesn't retry, but don't complete the task
			s.sendTaskCompleteAck(agentID, taskIDStr, true, "task processing, awaiting crack batches")
			return nil
		}

		// If task is already completed, skip reprocessing
		if dbTask.Status == models.JobTaskStatusCompleted {
			debug.Log("Task already completed in database, caching and sending ACK", map[string]interface{}{
				"task_id": progress.TaskID,
			})
			s.cacheCompletion(taskIDStr)
			s.sendTaskCompleteAck(agentID, taskIDStr, true, "already completed")
			return nil
		}

		// Any OTHER terminal status is equally final and must short-circuit
		// here. 'cancelled' in particular is a deliberate decision made
		// elsewhere (all-hashes-cracked sibling reconciliation, operator stop),
		// and this message frequently arrives after it. Without this arm such
		// a task falls straight through to CompleteTaskAndClearAgentStatus:
		// the repository's terminal-status guard makes that UPDATE a harmless
		// no-op, but HandleTaskSuccess, HandleTaskCompletion (which folds an
		// EMA into the agent's benchmark) and ProcessJobCompletion would all
		// still run against a row that was finished minutes ago.
		if dbTask.Status == models.JobTaskStatusCancelled ||
			dbTask.Status == models.JobTaskStatusFailed ||
			dbTask.Status == models.JobTaskStatusProcessingError {
			debug.Info("Task %s is terminal (%s), ignoring completion message and sending ACK", progress.TaskID, dbTask.Status)
			s.cacheCompletion(taskIDStr)
			s.sendTaskCompleteAck(agentID, taskIDStr, true, "task already terminal")
			return nil
		}

		debug.Log("Task completed", map[string]interface{}{
			"task_id":          progress.TaskID,
			"progress_percent": progress.ProgressPercent,
			"cracked_count":    progress.CrackedCount,
		})

		// Update the final progress first
		err = s.jobSchedulingService.ProcessTaskProgress(ctx, progress.TaskID, progress)
		if err != nil {
			debug.Error("Failed to process final task progress: %v", err)
		}

		// Check if we need to wait for crack batches
		// If agent reports cracks in progress message, set task to processing status
		// and wait for crack batches + completion signal
		if progress.CrackedCount > 0 {
			debug.Info("Task %s expects %d cracks - setting to processing status to wait for batches",
				progress.TaskID, progress.CrackedCount)

			// Set task to processing with expected crack count
			err = s.jobTaskRepo.SetTaskProcessing(ctx, progress.TaskID, progress.CrackedCount)
			switch {
			case errors.Is(err, repository.ErrTaskTerminal):
				// Another path already finalised this task (sibling
				// reconciliation to 'cancelled', operator stop, an earlier
				// completion). The old code's "// Fall through to complete
				// anyway on error" comment treated every failure here as a
				// reason to complete the task — which, now that the guard
				// makes this call fail on terminal rows, would mean running
				// the whole completion block against a task that was
				// deliberately cancelled. This arm is exactly what prevents
				// that: ACK the agent and stop.
				debug.Info("Task %s already terminal, not resurrecting to processing: %v", progress.TaskID, err)
				s.cacheCompletion(taskIDStr)
				s.sendTaskCompleteAck(agentID, taskIDStr, true, "task already terminal")
				return nil
			case err != nil:
				debug.Error("Failed to set task processing: %v", err)
				// Fall through to complete anyway on error
			default:
				// Don't clear agent busy status yet - agent will send crack_batches_complete signal
				// Agent is free to take new work after sending completion signal
				debug.Log("Task set to processing, waiting for crack batches", map[string]interface{}{
					"task_id":         progress.TaskID,
					"expected_cracks": progress.CrackedCount,
				})

				// The crack batches and the crack_batches_complete signal for
				// this task may already have arrived and satisfied the
				// handshake while this message was doing DB work — they run on
				// unordered goroutines, and the complete-signal path is
				// synchronous on the readPump so it routinely overtakes us.
				// Whoever runs last must finish the task; right now that is us.
				if finalized, ferr := s.TryFinalizeTask(ctx, progress.TaskID); ferr != nil {
					debug.Warning("Finalization re-check after set-processing failed for task %s: %v", progress.TaskID, ferr)
				} else if finalized {
					debug.Info("Task %s finalized immediately after being set to processing (handshake already satisfied)", progress.TaskID)
					// No longer 'processing' — skip the job-processing check,
					// which exists to describe tasks still awaiting batches.
					return nil
				}

				// Check if this was the last task with pending work for the job
				// If so, set job to processing status as well
				s.checkJobProcessingStatus(ctx, task.JobExecutionID)

				return nil
			}
		}

		// No cracks expected, complete task immediately
		debug.Log("Task has no cracks, completing immediately", map[string]interface{}{
			"task_id": progress.TaskID,
		})

		// Mark task as complete AND clear agent busy status atomically
		if task.AgentID != nil {
			err = s.jobTaskRepo.CompleteTaskAndClearAgentStatus(ctx, progress.TaskID, *task.AgentID)
		} else {
			// No agent ID - just complete the task
			err = s.jobTaskRepo.CompleteTask(ctx, progress.TaskID)
		}
		// The dbTask status pre-check above already short-circuits on a task
		// that was terminal when we looked, but it is a snapshot: a
		// cancellation or a concurrent handshake completion can land in the
		// window between that read and this UPDATE. The repository guard
		// turns that into ErrTaskTerminal instead of silently overwriting the
		// row — and if it fires we must NOT continue into the once-only side
		// effects below (HandleTaskCompletion folds an EMA into the agent's
		// benchmark; the completion notification would fire a second time).
		// ACK the agent so it stops retrying and stop here.
		if errors.Is(err, repository.ErrTaskTerminal) {
			debug.Info("Task %s became terminal before the zero-crack completion landed, skipping duplicate side effects: %v",
				progress.TaskID, err)
			s.cacheCompletion(taskIDStr)
			s.sendTaskCompleteAck(agentID, taskIDStr, true, "task already terminal")
			return nil
		}
		if err != nil {
			debug.Error("Failed to complete task %s: %v", progress.TaskID, err)
		}

		// Reset consecutive failure counters on success
		err = s.jobSchedulingService.HandleTaskSuccess(ctx, progress.TaskID)
		if err != nil {
			debug.Log("Failed to handle task success", map[string]interface{}{
				"task_id": progress.TaskID,
				"error":   err.Error(),
			})
		}

		// Handle task completion cleanup
		err = s.jobExecutionService.HandleTaskCompletion(ctx, progress.TaskID)
		if err != nil {
			debug.Log("Failed to handle task completion", map[string]interface{}{
				"task_id": progress.TaskID,
				"error":   err.Error(),
			})
		}

		// Check if job is complete
		err = s.jobSchedulingService.ProcessJobCompletion(ctx, task.JobExecutionID)
		if err != nil {
			debug.Log("Failed to process job completion", map[string]interface{}{
				"job_execution_id": task.JobExecutionID,
				"error":            err.Error(),
			})
		}

		// Cache completion and send ACK to agent (GH Issue #12)
		s.cacheCompletion(taskIDStr)
		s.sendTaskCompleteAck(agentID, taskIDStr, true, "")

		return nil
	}

	// Forward to job scheduling service for normal progress updates
	err = s.jobSchedulingService.ProcessTaskProgress(ctx, progress.TaskID, progress)
	if err != nil {
		return fmt.Errorf("failed to process task progress: %w", err)
	}

	// Note: Hash rate metric recording removed here to prevent duplicate entries.
	// The metric is already recorded in job_scheduling_service.go with full device information.

	// Process cracked hashes if any
	if progress.CrackedCount > 0 && len(progress.CrackedHashes) > 0 {
		_, err = s.processCrackedHashes(ctx, progress.TaskID, progress.CrackedHashes)
		if err != nil {
			debug.Log("Failed to process cracked hashes", map[string]interface{}{
				"task_id": progress.TaskID,
				"error":   err.Error(),
			})
		}
	}

	// GH #62: The former "task complete based on keyspace" auto-completion
	// block was removed here. In distributed (keyspace-split) jobs with slow
	// salted/rule modes, the reported/estimated keyspace could cross the
	// chunk's estimated boundary while hashcat was still running, causing the
	// task (and job) to complete prematurely and freezing the displayed
	// percent at 100. Completion now flows ONLY through the explicit
	// progress.Status == "completed" handler (hashcat exit) earlier in this
	// function and the all-cracked (code-6) path.

	return nil
}

// triggerHashlistFullyCracked kicks off the hashlist-completion pass (stop
// sibling tasks, complete or delete every job on the hashlist) on its own
// goroutine.
//
// Split out of HandleJobProgress's all-hashes-cracked branch purely so that
// branch can `defer` it: the handler must run on every path out of that branch,
// but it must not run before the triggering task has been recorded as
// 'processing'. See the call site for the race that ordering closes.
//
// taskID is passed through as the triggering task so the completion service
// leaves it alone — no stop signal, and no reconcile to 'cancelled' — while its
// crack handshake finishes.
//
// The goroutine deliberately uses a fresh background context with its own
// timeout rather than the caller's: the caller is a WebSocket message handler
// whose context is cancelled the moment it returns, while this pass touches
// every job on the hashlist and can outlive it.
func (s *JobWebSocketIntegration) triggerHashlistFullyCracked(hashlistID int64, taskID uuid.UUID) {
	if s.hashlistCompletionService == nil {
		return
	}

	go func() {
		// Use a background context with timeout to avoid hanging
		bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()

		// Pass the triggering task ID to prevent sending stop signal to it
		if err := s.hashlistCompletionService.HandleHashlistFullyCracked(bgCtx, hashlistID, &taskID); err != nil {
			debug.Error("Failed to handle hashlist fully cracked: %v", err)
		}
	}()
}

// absInt64 returns the absolute value of an int64
func absInt64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

// HandleCrackBatch processes crack batch messages from agents
func (s *JobWebSocketIntegration) HandleCrackBatch(ctx context.Context, agentID int, crackBatch *models.CrackBatch) error {
	debug.Log("Processing crack batch from agent", map[string]interface{}{
		"agent_id":      agentID,
		"task_id":       crackBatch.TaskID,
		"crack_count":   len(crackBatch.CrackedHashes),
		"is_retransmit": crackBatch.IsRetransmit,
	})

	// Validate task exists
	task, err := s.jobTaskRepo.GetByID(ctx, crackBatch.TaskID)
	if err != nil {
		debug.Warning("Received crack batch for non-existent task %s (ignoring): agent=%d, error=%v",
			crackBatch.TaskID, agentID, err)
		return nil
	}

	// Handle retransmit batches with deduplication
	// NOTE: For retransmissions, skip the agent ownership check since the task's agent_id
	// may have been reset to NULL when the agent went offline. The agent is retransmitting
	// cracks from an outfile that it still has, regardless of current task assignment.
	if crackBatch.IsRetransmit {
		debug.Info("Processing retransmit batch for task %s with %d cracks",
			crackBatch.TaskID, len(crackBatch.CrackedHashes))
		return s.handleRetransmitBatch(ctx, agentID, crackBatch)
	}

	// Verify the task is assigned to this agent (only for non-retransmit batches)
	if task.AgentID == nil || *task.AgentID != agentID {
		expectedAgent := 0
		if task.AgentID != nil {
			expectedAgent = *task.AgentID
		}
		debug.Error("Crack batch from wrong agent: task=%s, expected=%d, actual=%d",
			crackBatch.TaskID, expectedAgent, agentID)
		return fmt.Errorf("task not assigned to this agent")
	}

	// Process cracked hashes with retry logic (normal flow)
	if len(crackBatch.CrackedHashes) > 0 {
		_, err = s.retryProcessCrackedHashes(ctx, agentID, crackBatch.TaskID, crackBatch.CrackedHashes)
		if err != nil {
			debug.Error("CRITICAL: Crack batch permanently failed after retries [agent_id=%d, task_id=%s, batch_size=%d, error=%v]",
				agentID, crackBatch.TaskID, len(crackBatch.CrackedHashes), err)

			/*
			 * Record the loss, then fall through to the re-check below rather
			 * than returning here.
			 *
			 * Returning was the bug. received_crack_count never moved, so
			 * `signaled && received >= expected` could never be satisfied — but
			 * nothing said so, and a permanently-rejected batch was
			 * indistinguishable from one still in flight. The task therefore
			 * waited out the full stale-processing timeout, extended further
			 * while its agent stayed connected (the reachable-agent deferral
			 * assumes a connected agent might still retransmit something
			 * useful), and on a RENTED instance holdForUnsentWork kept the GPU
			 * billing for the whole crack-drain grace before teardown gave up.
			 * All of it spent on an outcome already decided: a batch rejected
			 * for a deterministic reason is rejected identically on every
			 * retransmit.
			 *
			 * Counting it separately from received_crack_count is what makes
			 * the handshake's failure provable instead of merely slow. The
			 * error is still returned to the caller afterwards, so the failure
			 * is not swallowed.
			 */
			if ierr := s.jobTaskRepo.IncrementUnrecoverableCrackCount(
				ctx, crackBatch.TaskID, len(crackBatch.CrackedHashes)); ierr != nil {
				debug.Error("Failed to record %d unrecoverable cracks for task %s: %v; "+
					"the handshake will fall back to the stale-processing backstop",
					len(crackBatch.CrackedHashes), crackBatch.TaskID, ierr)
			}

			if abandoned, aerr := s.TryAbandonUnsatisfiableTask(ctx, crackBatch.TaskID); aerr != nil {
				debug.Warning("Unsatisfiable-handshake check failed for task %s: %v", crackBatch.TaskID, aerr)
			} else if abandoned {
				debug.Warning("Task %s abandoned immediately: its crack handshake can no longer be satisfied",
					crackBatch.TaskID)
			}
			return err
		}

		// Increment received crack count for processing status tracking
		err = s.jobTaskRepo.IncrementReceivedCrackCount(ctx, crackBatch.TaskID, len(crackBatch.CrackedHashes))
		if err != nil {
			debug.Error("Failed to increment received crack count: %v", err)
			// Don't fail the whole operation - cracks are already processed
		} else {
			debug.Log("Incremented received crack count", map[string]interface{}{
				"task_id":    crackBatch.TaskID,
				"batch_size": len(crackBatch.CrackedHashes),
			})
		}
	}

	// Re-evaluate completion from the DATABASE, unconditionally.
	//
	// This is the call that would have saved the incident task. The old code
	// gated this on the in-memory `task.Status == processing` snapshot taken by
	// the GetByID at the top of this function — before roughly a second of hash
	// persistence work. In the incident the crack_batches_complete signal
	// (handled synchronously on the readPump) overtook this batch (handled on a
	// goroutine behind a semaphore), so the task only became 'processing'
	// AFTER our snapshot said 'running'. The batch that finally satisfied
	// expected==received therefore never triggered a completion check, and the
	// task stayed in 'processing' until the agent disconnected.
	//
	// It is also deliberately OUTSIDE the len(CrackedHashes) > 0 block and
	// outside the increment-succeeded branch: an empty batch, or a batch whose
	// counter increment failed, can still be the last message that arrives
	// after the handshake became satisfied by other means, and it must still
	// force a re-evaluation. TryFinalizeTask is idempotent and cheap when the
	// task is not ready.
	if finalized, ferr := s.TryFinalizeTask(ctx, crackBatch.TaskID); ferr != nil {
		debug.Warning("Finalization re-check after crack batch failed for task %s: %v", crackBatch.TaskID, ferr)
	} else if finalized {
		debug.Info("Task %s completed by crack batch arrival (handshake satisfied)", crackBatch.TaskID)
	}

	return nil
}

// retryProcessCrackedHashes wraps processCrackedHashes with retry logic for transient database errors
func (s *JobWebSocketIntegration) retryProcessCrackedHashes(ctx context.Context, agentID int, taskID uuid.UUID, crackedHashes []models.CrackedHash) (int, error) {
	const maxRetries = 3
	backoffDelays := []time.Duration{0, 1 * time.Second, 2 * time.Second} // Exponential backoff

	var lastErr error
	var lastStored int
	for attempt := 1; attempt <= maxRetries; attempt++ {
		// Wait before retry (skip on first attempt)
		if attempt > 1 {
			delay := backoffDelays[attempt-1]
			debug.Info("Retrying crack batch processing (attempt %d/%d, delay=%v) [agent_id=%d, task_id=%s, batch_size=%d]",
				attempt, maxRetries, delay, agentID, taskID, len(crackedHashes))
			time.Sleep(delay)
		}

		// Attempt to process cracks
		stored, err := s.processCrackedHashes(ctx, taskID, crackedHashes)
		lastStored = stored
		if err == nil {
			// Success!
			if attempt > 1 {
				debug.Info("Crack batch processed successfully after %d retries [agent_id=%d, task_id=%s, batch_size=%d]",
					attempt, agentID, taskID, len(crackedHashes))
			}
			return stored, nil
		}

		// Check if error is transient and retryable
		if !isTransientDatabaseError(err) {
			// Non-transient error, fail immediately
			debug.Error("Non-retryable error processing crack batch [agent_id=%d, task_id=%s, batch_size=%d, error=%v]",
				agentID, taskID, len(crackedHashes), err)
			return stored, err
		}

		// Transient error, log and retry
		lastErr = err
		debug.Warning("Transient database error processing crack batch (attempt %d/%d) [agent_id=%d, task_id=%s, batch_size=%d, error=%v]",
			attempt, maxRetries, agentID, taskID, len(crackedHashes), err)
	}

	// All retries exhausted
	return lastStored, fmt.Errorf("max retries exhausted: %w", lastErr)
}

// isTransientDatabaseError determines if an error is transient and should be retried
func isTransientDatabaseError(err error) bool {
	if err == nil {
		return false
	}

	errStr := strings.ToLower(err.Error())

	// PostgreSQL shared memory exhaustion
	if strings.Contains(errStr, "could not resize shared memory") ||
		strings.Contains(errStr, "no space left on device") {
		return true
	}

	// PostgreSQL deadlocks
	if strings.Contains(errStr, "deadlock detected") {
		return true
	}

	// Connection failures
	if strings.Contains(errStr, "connection refused") ||
		strings.Contains(errStr, "connection reset") ||
		strings.Contains(errStr, "broken pipe") ||
		strings.Contains(errStr, "connection closed") {
		return true
	}

	// Timeouts
	if strings.Contains(errStr, "context deadline exceeded") ||
		strings.Contains(errStr, "timeout") {
		return true
	}

	// Temporary network errors
	if strings.Contains(errStr, "temporary failure") ||
		strings.Contains(errStr, "too many connections") {
		return true
	}

	return false
}

// HandleCrackBatchesComplete processes crack_batches_complete signal from agents
// This signals that the agent has finished sending all crack batches for a task
func (s *JobWebSocketIntegration) HandleCrackBatchesComplete(ctx context.Context, agentID int, message *models.CrackBatchesComplete) error {
	debug.Log("Processing crack_batches_complete signal from agent", map[string]interface{}{
		"agent_id": agentID,
		"task_id":  message.TaskID,
	})

	// Validate task exists
	task, err := s.jobTaskRepo.GetByID(ctx, message.TaskID)
	if err != nil {
		debug.Warning("Received crack_batches_complete for non-existent task %s (ignoring): agent=%d, error=%v",
			message.TaskID, agentID, err)
		return nil
	}

	// For retransmissions, process async - DON'T BLOCK the message loop
	// This allows new task assignments to continue while processing large retransmits
	if message.IsRetransmit {
		debug.Info("Processing retransmission for task %s async (skipping agent ownership check)", message.TaskID)
		go s.processRetransmitCompletionAsync(agentID, message.TaskID, task)
		return nil // Return immediately, allow message loop to continue
	}

	// Verify the task is assigned to this agent (only for non-retransmit)
	if task.AgentID == nil || *task.AgentID != agentID {
		expectedAgent := 0
		if task.AgentID != nil {
			expectedAgent = *task.AgentID
		}
		debug.Error("crack_batches_complete from wrong agent: task=%s, expected=%d, actual=%d",
			message.TaskID, expectedAgent, agentID)
		return fmt.Errorf("task not assigned to this agent")
	}

	// Record the agent's authoritative crack total as expected_crack_count BEFORE
	// marking batches complete, so the verification gate below (received >=
	// expected) engages and holds the task in 'processing' until every batch is
	// ingested. The progress-message path (SetTaskProcessing from
	// progress.CrackedCount, with a hashlist-cracked fallback) can report 0 for a
	// large, fast crack whose results are still ingesting; a 0 there skips
	// verification entirely and completes the task early, so the job shows
	// "completed" while cracks keep landing. The agent's drained-sends count
	// arrives with this signal and is the reliable source.
	if message.TotalCracks > 0 {
		if err := s.jobTaskRepo.UpdateExpectedCrackCount(ctx, message.TaskID, message.TotalCracks); err != nil {
			debug.Warning("Failed to set expected_crack_count=%d from crack_batches_complete for task %s: %v",
				message.TotalCracks, message.TaskID, err)
		}
	}

	// Mark batches complete
	err = s.jobTaskRepo.MarkBatchesComplete(ctx, message.TaskID)
	if err != nil {
		debug.Error("Failed to mark batches complete: %v", err)
		return err
	}

	// Re-fetch task to get updated received_crack_count after MarkBatchesComplete
	task, err = s.jobTaskRepo.GetByID(ctx, message.TaskID)
	if err != nil {
		debug.Error("Failed to re-fetch task after marking batches complete: %v", err)
		return err
	}

	// ============================================================================
	// Outfile Acknowledgment Protocol - Check crack counts and send approval/retransmit
	// ============================================================================
	if task.ExpectedCrackCount > 0 { // Only check if we expect cracks
		// Get actual database count for notification decisions (only counts NEW cracks from this task)
		actualDBCount, err := s.hashRepo.CountCrackedByTaskID(ctx, message.TaskID)
		if err != nil {
			debug.Error("Failed to count cracks in DB for task %s: %v", message.TaskID, err)
			actualDBCount = 0
		}

		// For VERIFICATION, use received_crack_count - this is how many the backend processed
		// (includes duplicates that were skipped during save because already cracked by prior tasks)
		// If received >= expected, the agent sent everything and backend processed it all
		debug.Info("Crack verification for task %s: expected=%d, received=%d, new_cracks_in_db=%d",
			message.TaskID, task.ExpectedCrackCount, task.ReceivedCrackCount, actualDBCount)

		if task.ReceivedCrackCount < task.ExpectedCrackCount {
			/*
			 * Before asking for a retransmit, check whether one could possibly
			 * help.
			 *
			 * This is the earliest moment the answer is knowable, and the most
			 * valuable place to act on it: the shortfall is real, but if every
			 * missing crack is one we already received and REJECTED, the agent
			 * resending it changes nothing — a batch that failed for a
			 * deterministic reason fails identically every time. The old code
			 * asked anyway, the retransmit failed the same way, and the task sat
			 * in 'processing' until the stale backstop abandoned it half an hour
			 * later. On a rented instance the GPU billed through the crack-drain
			 * grace before teardown gave up on it.
			 */
			if abandoned, aerr := s.TryAbandonUnsatisfiableTask(ctx, message.TaskID); aerr != nil {
				debug.Warning("Unsatisfiable-handshake check failed for task %s: %v; "+
					"falling through to the retransmit request", message.TaskID, aerr)
			} else if abandoned {
				/*
				 * Keyspace released for re-dispatch, so there is nothing left to
				 * ask the agent for. Two deliberate omissions on the way out:
				 *
				 * NO DELETE APPROVAL. sendOutfileDeleteApproval tells the agent
				 * its cracks are safely stored and the outfile can go. They are
				 * not stored — that is the whole reason we are here — so
				 * approving the delete would destroy the only remaining copy.
				 * Leaving the outfile costs disk and nothing else.
				 *
				 * BUT DO FREE THE AGENT. The retransmit path below returns
				 * without clearing busy_status on purpose, because it expects
				 * the agent to send more. Nothing more is coming here, so
				 * skipping the clear would strand a perfectly healthy agent as
				 * occupied by a task that no longer exists.
				 */
				s.clearAgentBusyStatus(ctx, agentID, message.TaskID)
				return nil
			}

			// Backend didn't receive all expected cracks - request retransmission
			debug.Warning("Crack count mismatch for task %s: expected %d, received %d - requesting retransmit",
				message.TaskID, task.ExpectedCrackCount, task.ReceivedCrackCount)

			return s.handleCrackCountMismatch(ctx, agentID, message.TaskID,
				task.ExpectedCrackCount, task.ReceivedCrackCount)
		}

		// All cracks received (some may be duplicates from prior tasks - that's OK)
		duplicateCount := task.ReceivedCrackCount - actualDBCount
		if duplicateCount > 0 {
			debug.Info("Task %s: %d of %d cracks were duplicates from prior tasks",
				message.TaskID, duplicateCount, task.ReceivedCrackCount)
		}

		// Send delete approval - cracks verified
		debug.Info("All cracks received for task %s (expected=%d, received=%d, new=%d, duplicates=%d) - sending delete approval",
			message.TaskID, task.ExpectedCrackCount, task.ReceivedCrackCount, actualDBCount, duplicateCount)
		if err := s.sendOutfileDeleteApproval(ctx, agentID, message.TaskID, actualDBCount, true); err != nil {
			debug.Warning("Failed to send outfile delete approval: %v", err)
			// Don't fail the whole operation - cracks are already processed
		}
	} else {
		// No cracks expected - still send delete approval to clean up empty outfile
		if err := s.sendOutfileDeleteApproval(ctx, agentID, message.TaskID, 0, true); err != nil {
			debug.Warning("Failed to send outfile delete approval for zero-crack task: %v", err)
		}
	}

	// Clear agent busy status - agent is now free for new work
	s.clearAgentBusyStatus(ctx, agentID, message.TaskID)

	// Re-evaluate completion from the DATABASE.
	//
	// The removed version gated on the in-memory task.Status snapshot and, when
	// that snapshot was anything other than 'processing', logged a warning and
	// did nothing — even though this signal is frequently the one that
	// completes the handshake. It races the job_progress message that sets the
	// task to 'processing' (separate goroutine) as well as the crack batches
	// themselves (goroutine + semaphore), so the snapshot is routinely wrong.
	// TryFinalizeTask re-reads the authoritative state instead.
	if finalized, ferr := s.TryFinalizeTask(ctx, message.TaskID); ferr != nil {
		debug.Warning("Finalization re-check after crack_batches_complete failed for task %s: %v", message.TaskID, ferr)
	} else {
		debug.Debug("Finalization re-check after crack_batches_complete for task %s: finalized=%v", message.TaskID, finalized)
	}

	return nil
}

// checkJobProcessingStatus checks if a job should transition to processing status
// This happens when the last task with no remaining work enters processing status.
//
// CRITICAL: For scheduler-v2 jobs (those with scheduling_units rows), the legacy
// GetJobsWithPendingWork query DELIBERATELY excludes them via its NOT EXISTS
// clause — that's how the two schedulers self-partition in transition mode.
// Without the v2-aware check below, every v2 job appears to have "no remaining
// work" the moment any task hits processing status, and the job gets prematurely
// flipped to 'processing' even though its scheduling_units still have gaps to
// dispatch. Once flipped, the Step 11n cascade in HandleTaskCompletion (which
// only handles running→pending) cannot recover it.
func (s *JobWebSocketIntegration) checkJobProcessingStatus(ctx context.Context, jobExecutionID uuid.UUID) {
	// Wrap sql.DB in custom DB type
	database := &db.DB{DB: s.db}
	jobExecRepo := repository.NewJobExecutionRepository(database)

	// Get job
	job, err := jobExecRepo.GetByID(ctx, jobExecutionID)
	if err != nil {
		debug.Error("Failed to get job for processing status check: %v", err)
		return
	}

	// Only transition if job is currently running
	if job.Status != models.JobExecutionStatusRunning {
		return
	}

	// v2-aware remaining-work check: a job has remaining work if ANY of its
	// scheduling_units is non-terminal AND has gaps left. The legacy
	// GetJobsWithPendingWork can't answer this because it filters v2 jobs
	// out by design. Check this BEFORE falling through to the legacy query
	// so v2 jobs short-circuit correctly.
	var v2RemainingUnits int
	v2Err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM scheduling_units su
		WHERE su.parent_job_id = $1
		  AND su.status NOT IN ('completed', 'cancelled', 'failed')
		  AND (
		      su.base_keyspace IS NULL
		      OR (
		          SELECT COALESCE(SUM(jki.range_end - jki.range_start), 0)
		          FROM job_keyspace_intervals jki
		          WHERE jki.scheduling_unit_id = su.id
		            AND jki.status NOT IN ('failed', 'cancelled')
		      ) < su.base_keyspace
		  )
	`, jobExecutionID).Scan(&v2RemainingUnits)
	if v2Err != nil {
		debug.Warning("checkJobProcessingStatus: v2 remaining-work check failed for job %s: %v", jobExecutionID, v2Err)
		// Fall through to legacy logic; safer to risk a false processing
		// flip than to silently swallow the error.
	} else if v2RemainingUnits > 0 {
		// v2 job still has units with gaps — do NOT flip to processing.
		// The unit's next chunk gets dispatched on the next scheduler-v2
		// cycle and the job stays running.
		debug.Debug("checkJobProcessingStatus: job %s has %d v2 units with remaining work; not flipping to processing",
			jobExecutionID, v2RemainingUnits)
		return
	}

	// Legacy path: check GetJobsWithPendingWork. For v2 jobs that reach
	// here it means scheduling_units exist but none have gaps left — the
	// job is genuinely done with its keyspace and any processing tasks are
	// just waiting for crack batches to drain. Same behavior as the
	// non-v2 path.
	jobsWithWork, err := jobExecRepo.GetJobsWithPendingWork(ctx)
	if err != nil {
		debug.Error("Failed to check jobs with pending work: %v", err)
		return
	}

	hasRemainingWork := false
	for _, j := range jobsWithWork {
		if j.ID == jobExecutionID {
			hasRemainingWork = true
			break
		}
	}

	// If no remaining work, check if there are processing tasks
	if !hasRemainingWork {
		processingTasks, err := s.jobTaskRepo.GetProcessingTasksForJob(ctx, jobExecutionID)
		if err != nil {
			debug.Error("Failed to get processing tasks: %v", err)
			return
		}

		if len(processingTasks) > 0 {
			// Job has no remaining work and has processing tasks - set job to processing
			err = jobExecRepo.SetJobProcessing(ctx, jobExecutionID)
			if err != nil {
				debug.Error("Failed to set job to processing status: %v", err)
			} else {
				debug.Info("Set job %s to processing status (no remaining work, %d tasks processing)",
					jobExecutionID, len(processingTasks))
			}
		}
	}
}

// checkTaskCompletion completes a task that has received all crack batches.
//
// Returns true ONLY when THIS call performed the terminal transition, i.e. when
// its guarded UPDATE actually moved the row. Every other outcome — task gone,
// DB error, or another path having already finalised the task
// (repository.ErrTaskTerminal) — returns false BEFORE any side effect runs.
//
// The return value is load-bearing, not cosmetic. Everything below the
// completion UPDATE must run exactly once per task:
//   - jobExecutionService.HandleTaskCompletion folds this task's observed speed
//     into the agent's benchmark with an EMA. Applying it twice silently skews
//     the cached benchmark, which then mis-sizes every future chunk for that
//     agent — a corruption with no error and no log to trace it back to.
//   - dispatchTaskCompletedNotification would fire a second "task complete"
//     notification to the user.
//   - ProcessJobCompletion / HandleTaskSuccess would re-run job-level cascades
//     against an already-finished job.
//
// Since multiple crack-handshake paths can now legitimately call this
// concurrently (see TryFinalizeTask), the ErrTaskTerminal arm is the thing that
// keeps "whoever runs last wins" from becoming "everyone runs".
func (s *JobWebSocketIntegration) checkTaskCompletion(ctx context.Context, taskID uuid.UUID) bool {
	// Get task
	task, err := s.jobTaskRepo.GetByID(ctx, taskID)
	if err != nil {
		debug.Error("Failed to get task for completion: %v", err)
		return false
	}

	// Mark task as complete AND ensure agent busy status is cleared atomically
	// Note: Agent status may already be cleared by HandleCrackBatchesComplete, but this
	// atomic operation is idempotent and ensures consistency
	if task.AgentID != nil {
		err = s.jobTaskRepo.CompleteTaskAndClearAgentStatus(ctx, taskID, *task.AgentID)
		if errors.Is(err, repository.ErrTaskTerminal) {
			// Lost the race: another handshake path (or a deliberate
			// cancellation) already terminalised this task. Not an error —
			// bail out before the once-only side effects below.
			debug.Info("Task %s already terminal, skipping duplicate completion side effects: %v", taskID, err)
			return false
		}
		if err != nil {
			debug.Error("Failed to atomically complete task and clear agent status: %v", err)
			return false
		}
	} else {
		err = s.jobTaskRepo.CompleteTask(ctx, taskID)
		if errors.Is(err, repository.ErrTaskTerminal) {
			debug.Info("Task %s already terminal, skipping duplicate completion side effects: %v", taskID, err)
			return false
		}
		if err != nil {
			debug.Error("Failed to mark task as complete: %v", err)
			return false
		}
	}

	debug.Log("Task completed after receiving all crack batches", map[string]interface{}{
		"task_id":         taskID,
		"expected_cracks": task.ExpectedCrackCount,
		"received_cracks": task.ReceivedCrackCount,
	})

	// Reset consecutive failure counters on success
	err = s.jobSchedulingService.HandleTaskSuccess(ctx, taskID)
	if err != nil {
		debug.Error("Failed to handle task success: %v", err)
	}

	// Handle task completion cleanup
	err = s.jobExecutionService.HandleTaskCompletion(ctx, taskID)
	if err != nil {
		debug.Error("Failed to handle task completion: %v", err)
	}

	// Check if job is complete
	err = s.jobSchedulingService.ProcessJobCompletion(ctx, task.JobExecutionID)
	if err != nil {
		debug.Error("Failed to process job completion: %v", err)
	}

	// Re-fetch task to get updated ReceivedCrackCount after all batches processed
	// The original task was fetched at the start of this function, but crack batches
	// may have updated ReceivedCrackCount since then
	freshTask, err := s.jobTaskRepo.GetByID(ctx, taskID)
	if err != nil {
		debug.Error("Failed to re-fetch task for notification: %v", err)
		// Fall back to original task
		freshTask = task
	}

	// Dispatch task completed notification (if cracks were found or user wants all reports)
	go s.dispatchTaskCompletedNotification(ctx, freshTask)

	// Cache completion and send ACK to agent (GH Issue #12)
	taskIDStr := taskID.String()
	s.cacheCompletion(taskIDStr)
	if task.AgentID != nil {
		s.sendTaskCompleteAck(*task.AgentID, taskIDStr, true, "")
	}

	return true
}

// TryFinalizeTask re-evaluates, from the DATABASE, whether a task has
// satisfied its crack handshake, and completes it if so.
//
// The three signals that satisfy a task's crack handshake arrive on three
// independently-scheduled paths — job_progress (bare goroutine), crack_batch
// (goroutine + semaphore), crack_batches_complete (synchronous on the
// readPump). Nothing orders them. Every gate that used to guard completion
// read an in-memory task.Status snapshot taken before ~1s of DB work and lost
// that race: the "complete" signal could beat its own final batch, the batch
// could then arrive and satisfy the counters, and no one would be left to
// notice. Replace ordering assumptions with an idempotent, DB-driven
// re-evaluation called from every point where the handshake might have just
// become satisfied. Whoever runs last wins.
//
// The two pre-checks below (status == processing, CheckTaskReadyToComplete)
// are ADVISORY ONLY. They exist to avoid the expensive completion path on the
// overwhelmingly common not-yet-ready call; both read possibly-stale state and
// both may be wrong under concurrency. Correctness does not depend on them —
// it rests entirely on the terminal-status guard in the repository's
// completion UPDATE, which lets exactly one racing caller move the row.
//
// Returns true only when this call performed the completion.
//
// Exported because JobCleanupService calls it across a package boundary when
// sweeping tasks that have been stuck in 'processing'.
func (s *JobWebSocketIntegration) TryFinalizeTask(ctx context.Context, taskID uuid.UUID) (bool, error) {
	task, err := s.jobTaskRepo.GetByID(ctx, taskID)
	if err != nil {
		return false, fmt.Errorf("failed to get task %s for finalization: %w", taskID, err)
	}

	// Advisory: only a task awaiting crack batches can be finalized by the
	// handshake. Anything else (still running, already terminal) is not ours
	// to complete.
	if task.Status != models.JobTaskStatusProcessing {
		return false, nil
	}

	// Advisory: signaled && received >= expected.
	ready, err := s.jobTaskRepo.CheckTaskReadyToComplete(ctx, taskID)
	if err != nil {
		return false, fmt.Errorf("failed to check task %s ready to complete: %w", taskID, err)
	}
	if !ready {
		return false, nil
	}

	return s.checkTaskCompletion(ctx, taskID), nil
}

/*
 * clearAgentBusyStatus releases an agent from the task it was working on.
 *
 * Extracted so the ordinary end of HandleCrackBatchesComplete and the
 * abandon-early path can share it. They must not drift: an agent left marked
 * busy is invisible to getIdleAgents and simply stops receiving work, with no
 * error anywhere to say why.
 *
 * Best-effort by design, matching the behaviour it replaced. A failure here
 * costs one agent one scheduling cycle's worth of idleness, which is not worth
 * failing the caller's whole operation over.
 */
func (s *JobWebSocketIntegration) clearAgentBusyStatus(ctx context.Context, agentID int, taskID uuid.UUID) {
	agent, err := s.agentRepo.GetByID(ctx, agentID)
	if err != nil || agent.Metadata == nil {
		return
	}

	agent.Metadata["busy_status"] = "false"
	delete(agent.Metadata, "current_task_id")
	delete(agent.Metadata, "current_job_id")

	if err := s.agentRepo.UpdateMetadata(ctx, agent.ID, agent.Metadata); err != nil {
		debug.Error("Failed to clear agent busy status after batches complete: %v", err)
		return
	}
	debug.Log("Cleared agent busy status - agent free for new work", map[string]interface{}{
		"agent_id": agentID,
		"task_id":  taskID,
	})
}

/*
 * TryAbandonUnsatisfiableTask terminalises a task whose crack handshake is
 * PROVABLY over, instead of waiting for it to time out.
 *
 * The sibling of TryFinalizeTask, and called from the same two places for the
 * same reason: the deciding fact can land either on the crack-batch path or
 * between sweeps, so whichever notices first must be able to act. Both are
 * idempotent and cheap when they do not apply.
 *
 * WHERE THE TWO DIFFER. TryFinalizeTask asks "has everything arrived?" and
 * completes. This asks "can everything still arrive?" and, when the answer is
 * no, gives up on the missing cracks and re-opens the keyspace so the work is
 * done again. The distinction matters because the old code had no way to
 * express the second question: a batch that was received and REJECTED looked
 * exactly like one still in flight, so the only available response was to wait
 * — for the staleness timeout, for the reachable-agent deferral on top of it,
 * and on rented hardware for the crack-drain grace while the GPU billed.
 *
 * Abandonment is the same terminal action the stale backstop takes, with the
 * same properties: it truncates to the restore point so completed work is kept,
 * releases the remainder for re-dispatch, and NEVER writes 'failed' — a lost
 * handshake is a bookkeeping give-up, not a failed job, and HasFailedTasks is a
 * COUNT(*) > 0 that would fail the whole execution over one row.
 *
 * Returns true only when it actually abandoned.
 */
func (s *JobWebSocketIntegration) TryAbandonUnsatisfiableTask(ctx context.Context, taskID uuid.UUID) (bool, error) {
	task, err := s.jobTaskRepo.GetByID(ctx, taskID)
	if err != nil {
		return false, fmt.Errorf("failed to get task %s for handshake check: %w", taskID, err)
	}

	// Only a task awaiting crack batches has a handshake to give up on. A task
	// still running has not finished producing cracks, and a terminal one is
	// not ours to touch.
	if task.Status != models.JobTaskStatusProcessing {
		return false, nil
	}

	unsatisfiable, lost, err := s.jobTaskRepo.CheckTaskHandshakeUnsatisfiable(ctx, taskID)
	if err != nil {
		return false, fmt.Errorf("failed to check task %s handshake: %w", taskID, err)
	}
	if !unsatisfiable {
		return false, nil
	}

	reason := fmt.Sprintf(
		"crack handshake cannot be satisfied: %d crack(s) were delivered but could not be stored, "+
			"and the agent has signalled it has nothing left to send (expected %d, stored %d). "+
			"Retransmitting cannot help, so the keyspace is being released for re-dispatch",
		lost, task.ExpectedCrackCount, task.ReceivedCrackCount)

	if aerr := s.AbandonProcessingTask(ctx, taskID, reason); aerr != nil {
		return false, fmt.Errorf("failed to abandon unsatisfiable task %s: %w", taskID, aerr)
	}

	// Loud on purpose: passwords the agent genuinely found are gone, and the
	// only reason the job will still look right is that the range is being run
	// again. If that re-run hits the same deterministic fault, this repeats —
	// so the message has to name the count, not just the outcome.
	debug.Error("Task %s abandoned with %d crack(s) permanently lost (job %s): %s",
		taskID, lost, task.JobExecutionID, reason)

	return true, nil
}

// dispatchTaskCompletedNotification sends a task completion notification if applicable
func (s *JobWebSocketIntegration) dispatchTaskCompletedNotification(ctx context.Context, task *models.JobTask) {
	dispatcher := services.GetGlobalDispatcher()
	if dispatcher == nil {
		debug.Warning("Notification dispatcher not available, skipping task completed notification")
		return
	}

	// Get job execution to find the user
	jobExec, err := s.jobExecutionService.GetJobExecutionByID(ctx, task.JobExecutionID)
	if err != nil {
		debug.Error("Failed to get job execution for task notification: %v", err)
		return
	}

	if jobExec.CreatedBy == nil {
		debug.Warning("Job has no creator, skipping task notification")
		return
	}

	// Get actual NEW cracks from database (only counts hashes cracked by THIS task)
	// This differs from ReceivedCrackCount which includes duplicates already cracked by prior tasks
	actualNewCracks, err := s.hashRepo.CountCrackedByTaskID(ctx, task.ID)
	if err != nil {
		debug.Error("Failed to count actual new cracks for task notification: %v", err)
		actualNewCracks = 0
	}

	// For "only_if_cracks" mode, use actual NEW cracks, not received count
	// This ensures we don't send notifications for tasks that only found duplicates
	crackCount := int64(actualNewCracks)

	debug.Log("Task notification crack counts", map[string]interface{}{
		"task_id":           task.ID,
		"received_cracks":   task.ReceivedCrackCount,
		"actual_new_cracks": actualNewCracks,
	})

	// Check user preference for task report mode ("only_if_cracks" or "always")
	// This allows users to either get notifications only when cracks are found,
	// or always get notified on task completion regardless of cracks
	if !dispatcher.ShouldSendTaskReport(ctx, *jobExec.CreatedBy, crackCount) {
		debug.Debug("Task %s completed, skipping notification per user preference (newCracks=%d, received=%d)",
			task.ID, actualNewCracks, task.ReceivedCrackCount)
		return
	}

	// Get agent name if available
	agentName := "Unknown"
	if task.AgentID != nil {
		agent, err := s.agentRepo.GetByID(ctx, *task.AgentID)
		if err == nil && agent != nil {
			agentName = agent.Name
		}
	}

	params := models.NotificationDispatchParams{
		UserID:  *jobExec.CreatedBy,
		Type:    models.NotificationTypeTaskCompletedWithCracks,
		Title:   "Task Completed",
		Message: fmt.Sprintf("Task completed with %d crack(s) found", crackCount),
		Data: map[string]interface{}{
			"TaskID":     task.ID.String(),
			"JobID":      task.JobExecutionID.String(),
			"JobName":    jobExec.Name,
			"CrackCount": crackCount,
			"AgentName":  agentName,
		},
		SourceType: "task",
		SourceID:   task.ID.String(),
	}

	if err := dispatcher.Dispatch(ctx, params); err != nil {
		debug.Error("Failed to dispatch task completed notification: %v", err)
	} else {
		debug.Log("Task completed notification dispatched", map[string]interface{}{
			"task_id":     task.ID,
			"crack_count": crackCount,
		})
	}
}

// newCloudBenchmarkRepo wraps the raw handle this type is constructed with.
// Written as a free function because the constructor's parameter is itself
// named db, which shadows the package inside that function body.
func newCloudBenchmarkRepo(sqlDB *sql.DB) *repository.CloudGPUBenchmarkRepository {
	if sqlDB == nil {
		return nil
	}
	return repository.NewCloudGPUBenchmarkRepository(&db.DB{DB: sqlDB})
}

/*
 * recordCloudGPUBenchmark files a rented agent's measured speed under its GPU
 * MODEL, so the next provisioning decision about that model can be priced.
 *
 * WHY THIS IS NOT A SECOND WRITE TO agent_benchmarks
 *
 * The migration that created cloud_gpu_benchmarks says it plainly: a synthetic
 * row in agent_benchmarks "would make CountAgentsWithRecentBenchmark treat an
 * invented number as corroborating evidence and could quarantine real on-prem
 * hardware." The real benchmark this speed came from has ALREADY been written
 * to agent_benchmarks by the normal path above, for this specific agent. This
 * is an additional, differently-keyed copy for a different consumer, and the
 * two tables must not be conflated.
 *
 * ON-PREM AGENTS RECORD NOTHING. An agent with a NULL cloud_instance_id has no
 * provider and no offer behind it, so there is no offer for the estimator to
 * find the row from later.
 *
 * NORMALISATION IS LOAD-BEARING. The read path keys on
 * cloud.NormalizeGPUModel's output, so the write must use the same function on
 * the provider's raw string. A write that normalises differently — or not at
 * all — produces a table that never matches a lookup, and the only symptom is
 * that cost-per-work ranking silently degrades to the static GPU-class prior
 * forever, with nothing in the logs.
 *
 * Every failure in here is logged and swallowed. This is an optimisation
 * signal, not correctness: losing a sample makes the next rental estimate
 * slightly worse, whereas returning an error would fail a benchmark the
 * scheduler is waiting on and stall the job that paid for it.
 */
func (s *JobWebSocketIntegration) recordCloudGPUBenchmark(
	ctx context.Context,
	agentID, attackMode, hashType int,
	saltCount *int,
	speed int64,
) {
	if s.cloudBenchmarkRepo == nil {
		return
	}

	identity, err := s.cloudBenchmarkRepo.ResolveCloudAgent(ctx, agentID)
	if err != nil {
		debug.Warning("Failed to resolve cloud instance for agent %d while recording GPU benchmark: %v", agentID, err)
		return
	}
	if identity == nil {
		// On-prem agent (or an instance row that no longer exists). Nothing to
		// attribute this speed to.
		return
	}

	model := cloud.NormalizeGPUModel(identity.GPUModel)
	if model == "" {
		debug.Warning("Cloud agent %d reports GPU model %q which normalises to empty; skipping GPU benchmark record",
			agentID, identity.GPUModel)
		return
	}

	if err := s.cloudBenchmarkRepo.Record(ctx, identity.Provider, model, identity.GPUCount,
		attackMode, hashType, saltCount, speed); err != nil {
		debug.Warning("Failed to record cloud GPU benchmark (agent %d, %s/%s x%d, mode %d, type %d): %v",
			agentID, identity.Provider, model, identity.GPUCount, attackMode, hashType, err)
		return
	}

	debug.Log("Recorded cloud GPU benchmark", map[string]interface{}{
		"agent_id":    agentID,
		"provider":    identity.Provider,
		"gpu_model":   model,
		"gpu_count":   identity.GPUCount,
		"attack_mode": attackMode,
		"hash_type":   hashType,
		"salt_count":  saltCount,
		"speed":       speed,
	})
}

// HandleBenchmarkResult processes benchmark results from agents
func (s *JobWebSocketIntegration) HandleBenchmarkResult(ctx context.Context, agentID int, result *wsservice.BenchmarkResultPayload) error {
	debug.Log("Processing benchmark result from agent", map[string]interface{}{
		"agent_id":    agentID,
		"hash_type":   result.HashType,
		"attack_mode": result.AttackMode,
		"speed":       result.Speed,
		"success":     result.Success,
	})

	// A reported speed of 0 H/s with success=true is never useful: the chunk
	// math would either fall back to a default estimate or produce a degenerate
	// 1-candidate task. Treat it as a failure so the scheduler attributes the
	// failure and the admin gets an actionable error on the job. This also
	// catches older agents that don't yet emit ErrorCode.
	if result.Success && result.Speed <= 0 {
		debug.Warning("Benchmark reported success=true with speed<=0; treating as a zero-speed failure (agent %d, hash_type %d, attack_mode %d)",
			agentID, result.HashType, result.AttackMode)
		result.Success = false
		if result.ErrorCode == "" {
			result.ErrorCode = wsservice.BenchmarkErrorZeroSpeed
		}
		if result.Error == "" {
			result.Error = "speed test reported 0 H/s"
		}
	}

	// The scope (engine, compute) this result is filed under comes from the
	// benchmark_requests row stored at dispatch, never from the agent's
	// message. See benchmarkResultScope.
	scope := s.benchmarkResultScope(ctx, agentID, result)

	if !result.Success {
		errorMessage := formatBenchmarkErrorMessage(result.ErrorCode, result.Error)
		debug.Log("Benchmark failed", map[string]interface{}{
			"agent_id":   agentID,
			"error":      result.Error,
			"error_code": result.ErrorCode,
			"engine":     scope.Engine,
			"compute":    scope.Compute,
		})
		if err := s.jobSchedulingService.AttributeBenchmarkFailure(
			ctx, agentID, scope,
			models.AttackMode(result.AttackMode), result.HashType,
			result.JobExecutionID, errorMessage,
		); err != nil {
			// Attribution failure should not mask the original error; log and continue.
			debug.Warning("Failed to record benchmark failure attribution for agent %d: %v", agentID, err)
		}
		return fmt.Errorf("benchmark failed: %s", errorMessage)
	}

	// Get agent
	agent, err := s.agentRepo.GetByID(ctx, agentID)
	if err != nil {
		return fmt.Errorf("failed to get agent: %w", err)
	}

	// Determine salt count for salted hash types.
	//
	// IMPORTANT: salt_count is the benchmark CACHE KEY. It must match exactly what
	// the scheduler looks the benchmark up with, otherwise the benchmark is treated
	// as missing every cycle and re-dispatched forever (endless benchmark loop).
	// The lookup side keys on hashlist.total_hashes (scheduler/benchmark.go
	// agentHasBenchmarkFor + scheduler/cycle.go lookupHashTypeAndSalt, and the legacy
	// readAgentSpeed helper below). Job creation's salt adjustment also uses
	// total_hashes. So store total_hashes here too — NOT the uncracked count, which
	// shrinks as hashes crack and would never match the lookup.
	// (Effective-keyspace ETA accuracy is handled separately by IngestProgressV2,
	// which shrinks effective_keyspace as salts are removed; that is a different
	// concern from this stable cache key.)
	var saltCount *int
	if result.JobExecutionID != "" {
		entityID, parseErr := uuid.Parse(result.JobExecutionID)
		if parseErr == nil {
			// Try to get job execution (handles both direct job and layer->parent job)
			var hashlistID int64
			layer, layerErr := s.jobIncrementLayerRepo.GetByID(ctx, entityID)
			if layerErr == nil && layer != nil {
				// This is a layer - get parent job's hashlist
				if job, jobErr := s.jobExecutionService.GetJobExecutionByID(ctx, layer.JobExecutionID); jobErr == nil && job != nil {
					hashlistID = job.HashlistID
				}
			} else {
				// This is a direct job
				if job, jobErr := s.jobExecutionService.GetJobExecutionByID(ctx, entityID); jobErr == nil && job != nil {
					hashlistID = job.HashlistID
				}
			}

			if hashlistID > 0 {
				// Get hashlist and check if hash type is salted
				if hashlist, hlErr := s.hashlistRepo.GetByID(ctx, hashlistID); hlErr == nil && hashlist != nil {
					hashType, htErr := s.jobExecutionService.GetHashTypeByID(ctx, hashlist.HashTypeID)
					if htErr == nil && hashType != nil && hashType.IsSalted {
						// Salt count = hashlist.total_hashes (stable cache key that
						// matches the scheduler's benchmark lookup). Do NOT use the
						// uncracked count here.
						if hashlist.TotalHashes > 0 {
							tc := hashlist.TotalHashes
							saltCount = &tc
							debug.Log("Benchmark for salted hash type", map[string]interface{}{
								"hash_type":  result.HashType,
								"salt_count": tc,
							})
						}
					}
				}
			}
		}
	}

	// Store benchmark result (with salt count for salted hash types)
	benchmark := &models.AgentBenchmark{
		AgentID:    agent.ID,
		AttackMode: models.AttackMode(result.AttackMode),
		HashType:   result.HashType,
		SaltCount:  saltCount,
		Speed:      result.Speed,
	}

	err = s.benchmarkRepo.CreateOrUpdateAgentBenchmark(ctx, scope, benchmark)
	if err != nil {
		return fmt.Errorf("failed to store benchmark result: %w", err)
	}

	debug.Log("Benchmark result stored successfully", map[string]interface{}{
		"agent_id":    agentID,
		"hash_type":   result.HashType,
		"attack_mode": result.AttackMode,
		"speed":       result.Speed,
		"salt_count":  saltCount,
		"engine":      scope.Engine,
		"compute":     scope.Compute,
	})

	// Mirror the same measurement into the model-keyed cloud table, if this
	// agent is rented. Deliberately placed after the guards above so only a
	// real, positive speed is ever folded in, and it reuses saltCount so the
	// cloud row is keyed by the same stable value the scheduler looks
	// agent_benchmarks up with.
	s.recordCloudGPUBenchmark(ctx, agentID, result.AttackMode, result.HashType, saltCount, result.Speed)

	// Update benchmark_requests table to mark this benchmark as complete. The
	// unique key includes the scope, so this completes exactly the request
	// benchmarkResultScope matched (and never another engine's request).
	err = s.benchmarkRepo.CompleteBenchmarkRequests(ctx, agentID, scope,
		result.AttackMode, result.HashType, result.Success, result.Error)

	if err != nil {
		debug.Warning("Failed to update benchmark_requests table: %v", err)
	} else {
		debug.Log("Updated benchmark_requests table for completion", map[string]interface{}{
			"agent_id":    agentID,
			"hash_type":   result.HashType,
			"attack_mode": result.AttackMode,
			"success":     result.Success,
		})
	}

	// A successful benchmark is the canonical signal that this (agent, combo)
	// is healthy. Reset both the per-tuple failure counter and the per-agent
	// benchmark health counters so prior failures don't keep influencing
	// scheduling. Both helpers are idempotent.
	if result.JobExecutionID != "" {
		if entityID, parseErr := uuid.Parse(result.JobExecutionID); parseErr == nil {
			jobExecutionID := entityID
			if layer, lErr := s.jobIncrementLayerRepo.GetByID(ctx, entityID); lErr == nil && layer != nil {
				jobExecutionID = layer.JobExecutionID
			}
			if err := s.benchmarkRepo.ResetFailureAttempts(
				ctx, agentID, jobExecutionID, models.AttackMode(result.AttackMode), result.HashType,
			); err != nil {
				debug.Warning("ResetFailureAttempts on benchmark success (agent=%d, job=%s): %v", agentID, jobExecutionID, err)
			}
		}
	}
	if err := s.benchmarkRepo.ResetAgentBenchmarkHealth(ctx, agentID); err != nil {
		debug.Warning("ResetAgentBenchmarkHealth on benchmark success (agent=%d): %v", agentID, err)
	}

	// Log agent's base keyspace for debugging coordinate conversion
	if result.AgentBaseKeyspace > 0 {
		debug.Info("Agent %d reported base_keyspace=%d for benchmark (job/layer %s, hash_type %d, attack_mode %d)",
			agentID, result.AgentBaseKeyspace, result.JobExecutionID, result.HashType, result.AttackMode)
	}

	// Handle total effective keyspace from hashcat progress[1]
	if result.TotalEffectiveKeyspace > 0 {
		// Parse the ID from the result - could be a layer or a job
		if result.JobExecutionID == "" {
			debug.Error("Benchmark result from agent %d missing job_execution_id", agentID)
			return fmt.Errorf("benchmark result missing job_execution_id")
		}

		entityID, err := uuid.Parse(result.JobExecutionID)
		if err != nil {
			debug.Error("Failed to parse job_execution_id from benchmark result: %v", err)
			return fmt.Errorf("invalid job_execution_id in benchmark result: %w", err)
		}

		// First, try to interpret this as a LAYER ID
		layer, err := s.jobIncrementLayerRepo.GetByID(ctx, entityID)
		if err == nil && layer != nil {
			// This is a LAYER benchmark
			debug.Info("Benchmark result is for increment layer %s (mask: %s)", entityID, layer.Mask)

			// Update LAYER's effective keyspace using the specialized method
			err = s.jobIncrementLayerRepo.UpdateKeyspace(ctx, layer.ID, models.NewBigInt(result.TotalEffectiveKeyspace), true)
			if err != nil {
				debug.Error("Failed to update layer keyspace: %v", err)
				return fmt.Errorf("failed to update layer keyspace: %w", err)
			}

			debug.Info("Layer %s (mask %s): Set accurate effective keyspace from hashcat: %d",
				layer.ID, layer.Mask, result.TotalEffectiveKeyspace)

			// Also set parent job's is_accurate_keyspace to true
			// This allows frontend to show "accurate" instead of "estimated" for increment mode jobs
			database := &db.DB{DB: s.db}
			jobExecRepo := repository.NewJobExecutionRepository(database)
			if err := jobExecRepo.SetIsAccurateKeyspace(ctx, layer.JobExecutionID, true); err != nil {
				debug.Warning("Failed to set job is_accurate_keyspace: %v", err)
			} else {
				debug.Info("Set job %s is_accurate_keyspace=true after layer benchmark", layer.JobExecutionID)
			}

			// Propagate accuracy to the scheduler-v2 unit for THIS layer so the
			// dispatch gate (unit.is_accurate_keyspace=true) opens for it.
			s.propagateUnitKeyspaceAccuracy(ctx, layer.JobExecutionID, layer.LayerIndex, result.TotalEffectiveKeyspace)

			// Update metadata for forced benchmark completion
			if agent.Metadata != nil {
				if pendingJob, exists := agent.Metadata["pending_benchmark_job"]; exists && pendingJob == entityID.String() {
					agent.Metadata["forced_benchmark_completed_for_job"] = layer.JobExecutionID.String() // Use parent job ID
					delete(agent.Metadata, "pending_benchmark_job")
					delete(agent.Metadata, "benchmark_requested_at")

					err := s.agentRepo.Update(ctx, agent)
					if err != nil {
						debug.Warning("Failed to update agent metadata after layer benchmark: %v", err)
					} else {
						debug.Info("Agent %d completed forced benchmark for layer %s", agent.ID, layer.ID)
					}
				}
			}

			return nil // Layer benchmark handled, done
		}

		// Not a layer, treat as a regular JOB ID
		jobExec, err := s.jobExecutionService.GetJobExecutionByID(ctx, entityID)
		if err != nil || jobExec == nil {
			debug.Error("ID %s is neither a layer nor a job: %v", entityID, err)
			return fmt.Errorf("entity %s not found: %w", entityID, err)
		}

		debug.Info("Benchmark result is for job %s", entityID)

		// First benchmark for this job?
		if jobExec.EffectiveKeyspace == nil || !jobExec.IsAccurateKeyspace {
			// Set job-level effective keyspace from hashcat progress[1]
			jobExec.EffectiveKeyspace = models.NewBigIntPtr(result.TotalEffectiveKeyspace)
			jobExec.IsAccurateKeyspace = true

			// The refined effective keyspace supersedes the pre-benchmark estimate.
			// Recompute the display-only multiplication_factor = round(effective/base)
			// so the ×N chip stays consistent with the new effective value (no float,
			// no truncation). Correctness paths derive ratios from effective/base
			// directly, so this value is cosmetic.
			if jobExec.BaseKeyspace != nil && *jobExec.BaseKeyspace > 0 {
				jobExec.MultiplicationFactor = jobExec.EffectiveKeyspace.DivRoundInt64(*jobExec.BaseKeyspace).Int64()
				if jobExec.MultiplicationFactor < 1 {
					jobExec.MultiplicationFactor = 1
				}
			}
			debug.Info("Job %s: Set accurate effective keyspace from hashcat: %d (multiplication_factor: %d)",
				jobExec.ID, result.TotalEffectiveKeyspace, jobExec.MultiplicationFactor)

			// Update job in database
			if err := s.jobExecutionService.UpdateKeyspaceInfo(ctx, jobExec); err != nil {
				debug.Error("Failed to update job keyspace info: %v", err)
				return fmt.Errorf("failed to update job keyspace info: %w", err)
			}

			// Propagate accuracy to the scheduler-v2 unit(s) for this job so the
			// dispatch gate (unit.is_accurate_keyspace=true) opens. A
			// non-increment job has exactly one unit (layer_index 0); passing
			// layerIndex=-1 updates all of the job's units.
			s.propagateUnitKeyspaceAccuracy(ctx, jobExec.ID, -1, result.TotalEffectiveKeyspace)
		} else {
			// Subsequent benchmark - validate consistency (should match job total).
			// observed comes from the agent's int64 progress[1]; expected is the
			// job's NUMERIC effective keyspace. Compare with BigInt arithmetic.
			observed := models.NewBigInt(result.TotalEffectiveKeyspace)
			expected := *jobExec.EffectiveKeyspace
			diff := observed.Sub(expected)
			if diff.Sign() < 0 {
				diff = expected.Sub(observed) // abs value
			}
			threshold := expected.DivInt64(1000) // 0.1%

			if diff.Cmp(threshold) > 0 {
				debug.Warning("Agent %d benchmark differs from job total: observed=%s, expected=%s, diff=%s",
					agentID, observed.String(), expected.String(), diff.String())
			} else {
				debug.Info("Agent %d benchmark validates job effective keyspace (diff=%s)", agentID, diff.String())
			}
		}

		// Update metadata for forced benchmark completion
		// This allows the scheduler to prioritize this agent for the job's first task
		if agent.Metadata != nil {
			if pendingJob, exists := agent.Metadata["pending_benchmark_job"]; exists && pendingJob == jobExec.ID.String() {
				// This was a forced benchmark - set completion flag for prioritization
				agent.Metadata["forced_benchmark_completed_for_job"] = jobExec.ID.String()
				delete(agent.Metadata, "pending_benchmark_job")
				delete(agent.Metadata, "benchmark_requested_at")

				err := s.agentRepo.Update(ctx, agent)
				if err != nil {
					debug.Warning("Failed to update agent metadata after forced benchmark: %v", err)
				} else {
					debug.Info("Agent %d completed forced benchmark for job %s, set priority flag", agent.ID, jobExec.ID)
				}
			}
		}

		// Also clear pending benchmark metadata from any other agents waiting for this job
		agents, err := s.agentRepo.List(ctx, nil)
		if err == nil {
			for i := range agents {
				otherAgent := &agents[i]
				if otherAgent.ID != agentID && otherAgent.Metadata != nil {
					if pendingJob, exists := otherAgent.Metadata["pending_benchmark_job"]; exists && pendingJob == jobExec.ID.String() {
						delete(otherAgent.Metadata, "pending_benchmark_job")
						delete(otherAgent.Metadata, "benchmark_requested_at")
						err := s.agentRepo.Update(ctx, otherAgent)
						if err != nil {
							debug.Warning("Failed to clear benchmark metadata for agent %d: %v", otherAgent.ID, err)
						} else {
							debug.Info("Cleared pending benchmark metadata for agent %d after job %s benchmark completed", otherAgent.ID, jobExec.ID)
						}
					}
				}
			}
		}
	}

	return nil
}

// propagateUnitKeyspaceAccuracy upgrades scheduler-v2 scheduling_units for a
// parent job to an accurate effective keyspace after a benchmark reports the
// real value from hashcat's progress[1]. The v2 dispatch gate requires a
// unit's is_accurate_keyspace=true; without this propagation a job that
// bootstraps its keyspace via an agent benchmark would have its job/layer rows
// flipped accurate but its scheduling_unit left inaccurate forever, so it would
// never dispatch. If layerIndex >= 0 only the unit for that increment layer is
// updated; layerIndex < 0 updates every unit of the job (a non-increment job
// has exactly one, layer_index 0). Best-effort: failures are logged, not fatal.
func (s *JobWebSocketIntegration) propagateUnitKeyspaceAccuracy(ctx context.Context, parentJobID uuid.UUID, layerIndex int, effective int64) {
	if effective <= 0 {
		return
	}
	database := &db.DB{DB: s.db}
	unitRepo := repository.NewSchedulingUnitRepository(database)
	units, err := unitRepo.GetByParentJobID(ctx, parentJobID)
	if err != nil {
		debug.Warning("scheduler-v2: get units for job %s to set accurate keyspace: %v", parentJobID, err)
		return
	}
	for _, u := range units {
		if layerIndex >= 0 && u.LayerIndex != layerIndex {
			continue
		}
		if err := unitRepo.UpdateEffectiveKeyspace(ctx, u.ID, models.NewBigInt(effective), true); err != nil {
			debug.Warning("scheduler-v2: set unit %s accurate keyspace: %v", u.ID, err)
		} else {
			debug.Info("scheduler-v2: unit %s effective_keyspace=%d is_accurate=true (from benchmark)", u.ID, effective)
		}
	}
}

// HandleBenchmarkFailure is retained as a thin delegator for external callers
// (tests, future integrations). All attribution logic lives in
// JobSchedulingService.AttributeBenchmarkFailure so the agent-reported path
// and the server-timeout path stay identical.
func (s *JobWebSocketIntegration) HandleBenchmarkFailure(
	ctx context.Context,
	agentID int,
	scope models.BenchmarkScope,
	attackMode models.AttackMode,
	hashType int,
	entityID string,
	errMsg string,
) error {
	return s.jobSchedulingService.AttributeBenchmarkFailure(ctx, agentID, scope, attackMode, hashType, entityID, errMsg)
}

/*
 * benchmarkResultScope returns the benchmark scope (engine, compute) a
 * benchmark_result is filed under: speed write, request completion and failure
 * attribution all use it.
 *
 * The scope comes from the benchmark_requests row DispatchBenchmarks stored
 * before sending the request, never from the agent's message. The agent echoes
 * only (job_execution_id, attack_mode, hash_type), so the row is found by
 * (agent, attack_mode, hash_type, completed_at IS NULL) and, when a hashcat and
 * a John request are both outstanding for that triple, by the echoed job id
 * (see BenchmarkRepository.FindPendingBenchmarkRequest).
 *
 * Fallback, when no single pending row identifies the scope (none left, e.g.
 * the dispatcher's tracking INSERT failed or the row was cleared, or rows of
 * several scopes and no job match): the scope scheduler.BenchmarkScopeFor
 * gives the job's engine, read from job_executions.engine. For a hashcat job,
 * or a job id that is missing or unknown, that is the hashcat scope, which is
 * exactly what every result was filed under before benchmarks became
 * engine-aware.
 */
func (s *JobWebSocketIntegration) benchmarkResultScope(ctx context.Context, agentID int, result *wsservice.BenchmarkResultPayload) models.BenchmarkScope {
	var entityID, parentID uuid.UUID
	if id, err := uuid.Parse(result.JobExecutionID); err == nil {
		entityID, parentID = id, id
		if layer, lErr := s.jobIncrementLayerRepo.GetByID(ctx, id); lErr == nil && layer != nil {
			parentID = layer.JobExecutionID
		}
	}

	req, err := s.benchmarkRepo.FindPendingBenchmarkRequest(ctx, agentID, result.AttackMode, result.HashType, entityID, parentID)
	if err != nil {
		debug.Warning("benchmark result (agent %d, mode %d, type %d): pending request lookup failed: %v",
			agentID, result.AttackMode, result.HashType, err)
	}
	if req != nil {
		return req.Scope
	}

	// Only the engine column is read: the full-row GetByID scan is not needed
	// and would turn an unrelated scan problem into a wrong engine.
	engine := models.BinaryTypeHashcat
	if parentID != uuid.Nil {
		var jobEngine models.BinaryType
		if jErr := s.db.QueryRowContext(ctx,
			`SELECT engine FROM job_executions WHERE id = $1`, parentID).Scan(&jobEngine); jErr == nil {
			engine = models.NormalizeEngine(jobEngine)
		} else if jErr != sql.ErrNoRows {
			debug.Warning("benchmark result (agent %d): load engine of job %s: %v", agentID, parentID, jErr)
		}
	}
	scope := scheduler.BenchmarkScopeFor(scheduler.AgentInfo{ID: agentID}, scheduler.UnitInfo{ParentJobID: parentID, Engine: engine})
	if !scope.IsHashcat() {
		debug.Warning("benchmark result (agent %d, job %s, mode %d, type %d): no single pending request identifies the scope; using %s/%s from the job's engine",
			agentID, result.JobExecutionID, result.AttackMode, result.HashType, scope.Engine, scope.Compute)
	}
	return scope
}

/*
 * taskBenchmarkScope returns the benchmark scope a task ran under: its job's
 * engine and the compute it was dispatched with (job_tasks.compute). Used by
 * task-failure attribution so a failed John task never blocklists the agent's
 * hashcat scope or vice versa.
 *
 * If the lookup fails, falls back to scheduler.BenchmarkScopeFor for the
 * job's engine, which for a hashcat job is the hashcat scope (the only scope
 * that existed before).
 */
func taskBenchmarkScope(ctx context.Context, repo *repository.BenchmarkRepository, taskID uuid.UUID, agentID int, jobEngine models.BinaryType) models.BenchmarkScope {
	scope, err := repo.GetTaskBenchmarkScope(ctx, taskID)
	if err == nil {
		return scope
	}
	fallback := scheduler.BenchmarkScopeFor(scheduler.AgentInfo{ID: agentID}, scheduler.UnitInfo{Engine: models.NormalizeEngine(jobEngine)})
	debug.Warning("task %s: benchmark scope lookup failed (%v); using %s/%s from the job's engine",
		taskID, err, fallback.Engine, fallback.Compute)
	return fallback
}

// translateJohnCrackTags rewrites each John crack entry's Hash field from the
// TAG (hashes.id, a UUID, embedded as the login field of the John input file)
// to the matching hash_value, returning a new slice. After this, a John crack
// batch is indistinguishable from a hashcat one to the rest of
// processCrackedHashes, so the exact-match lookup and update path are shared.
//
// Entries whose tag is not a valid UUID, or whose id has no matching hash row,
// are dropped (and logged) rather than mis-matched — a tag that doesn't resolve
// must never silently mark the wrong hash cracked.
func (s *JobWebSocketIntegration) translateJohnCrackTags(ctx context.Context, cracks []models.CrackedHash) ([]models.CrackedHash, error) {
	if len(cracks) == 0 {
		return cracks, nil
	}

	// Collect the unique, parseable tag ids for one bulk reverse lookup.
	ids := make([]uuid.UUID, 0, len(cracks))
	seen := make(map[uuid.UUID]struct{}, len(cracks))
	for _, c := range cracks {
		id, perr := uuid.Parse(strings.TrimSpace(c.Hash))
		if perr != nil {
			debug.Warning("John crack tag %q is not a valid hash id; skipping", c.Hash)
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, nil
	}

	idToValue, err := s.hashRepo.GetHashValuesByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}

	out := make([]models.CrackedHash, 0, len(cracks))
	for _, c := range cracks {
		id, perr := uuid.Parse(strings.TrimSpace(c.Hash))
		if perr != nil {
			continue
		}
		value, ok := idToValue[id]
		if !ok {
			debug.Warning("John crack tag %s has no matching hash row; skipping", id)
			continue
		}
		c.Hash = value // keep Plain/CrackPos; only the hash field was a tag
		out = append(out, c)
	}
	return out, nil
}

// getCrackIngestBatchSize returns the crack-ingestion write batch size:
// hashes per staging temp table + set-based UPDATE, executed inside one tx.
// Tunable via KH_CRACK_INGEST_BATCH so operators can trade per-tx memory/lock
// pressure against transaction count. Default 20000, floor 1000.
func getCrackIngestBatchSize() int {
	const def = 20000
	raw := os.Getenv("KH_CRACK_INGEST_BATCH")
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		debug.Warning("Invalid KH_CRACK_INGEST_BATCH %q, using default %d", raw, def)
		return def
	}
	if n < 1000 {
		debug.Warning("KH_CRACK_INGEST_BATCH %d below minimum, clamping to 1000", n)
		n = 1000
	}
	return n
}

// processCrackedHashes processes cracked hashes from a job progress update
//
// Returns the number of hashes actually stored (newly marked cracked) by this
// call. The retransmit-recovery path uses this to reconcile STORED coverage
// against the agent's expected count: a crack the agent sent but that we could
// not store (its hash is not in the DB) must never be counted as received, or
// the task would complete while that password is missing.
func (s *JobWebSocketIntegration) processCrackedHashes(ctx context.Context, taskID uuid.UUID, crackedHashes []models.CrackedHash) (int, error) {
	// Get task details
	task, err := s.jobTaskRepo.GetByID(ctx, taskID)
	if err != nil {
		return 0, fmt.Errorf("failed to get task: %w", err)
	}

	// Get job execution details
	jobExecution, err := s.jobExecutionService.GetJobExecutionByID(ctx, task.JobExecutionID)
	if err != nil {
		return 0, fmt.Errorf("failed to get job execution: %w", err)
	}

	// John-engine crack attribution. For a John task the incoming crack "hash"
	// field is the TAG embedded in the John input file (hashes.id), NOT a
	// hash_value — John's --show echoes the input file's first (login) field.
	// Reverse-map TAG->hash_value here, BEFORE the exact-match bulk lookup below,
	// so every downstream path (GetByHashValues, the hashMap keyed on hash_value,
	// the per-entry loop) is identical for John and hashcat. Gated strictly on
	// the job's engine: a hashcat task's entries are already hash_values and pass
	// through untouched (byte-identical). The LM special-case (HashType == 3000)
	// is left alone and stays hashcat-only: John-only hash types are >= 1,000,000
	// and are never LM.
	if models.NormalizeEngine(jobExecution.Engine) == models.BinaryTypeJohn {
		crackedHashes, err = s.translateJohnCrackTags(ctx, crackedHashes)
		if err != nil {
			return 0, fmt.Errorf("failed to map john crack tags to hash values: %w", err)
		}
	}

	var crackedCount int
	crackedAt := time.Now()

	// OPTIMIZATION: Do ONE bulk lookup for all hash values instead of individual queries
	hashValues := make([]string, len(crackedHashes))
	for i, crackedEntry := range crackedHashes {
		hashValues[i] = crackedEntry.Hash
	}

	// Check if this is an LM hash job (hash_type = 3000)
	// LM hashes are split into two 16-char halves by hashcat, so we need special handling
	isLMHash := jobExecution.HashType == 3000

	// Bulk lookup all hashes in one query
	var allHashes []*models.Hash
	var lmHashMatches map[string][]*repository.LMHashMatch

	if isLMHash {
		// For LM hashes, use partial matching (16-char halves)
		lmHashMatches, err = s.hashRepo.GetByHashValuesLMPartial(ctx, hashValues)
		if err != nil {
			return crackedCount, fmt.Errorf("failed to bulk lookup LM hashes: %w", err)
		}
		debug.Info("LM hash lookup found %d matches for %d half-hashes", len(lmHashMatches), len(hashValues))
	} else {
		// For other hash types, use exact matching
		allHashes, err = s.hashRepo.GetByHashValues(ctx, hashValues)
		if err != nil {
			return crackedCount, fmt.Errorf("failed to bulk lookup hashes: %w", err)
		}
	}

	// Create a map for quick lookup: hash_value -> []*models.Hash
	hashMap := make(map[string][]*models.Hash)
	if !isLMHash {
		for _, hash := range allHashes {
			hashMap[hash.HashValue] = append(hashMap[hash.HashValue], hash)
		}
	}

	// --- Batch-start prefetches (N+1 elimination) -----------------------------
	// The ingest loop previously issued, PER CRACKED HASH:
	//   - GetHashlistIDsForHash (twice for NTLM->LM propagation)
	//   - GetLinkedHash (NTLM only)
	// Both are hoisted here into ONE query per batch against arrays of ids.
	// Snapshot-safety: crack ingestion does not mutate hashlist_hashes or
	// linked_hashes mid-batch, so batch-start reads match what the per-row
	// queries observed.
	isNTLM := !isLMHash && jobExecution.HashType == 1000

	// Resolve every id the loop will ask about.
	resolvedIDs := make([]uuid.UUID, 0, len(allHashes))
	for _, hash := range allHashes {
		resolvedIDs = append(resolvedIDs, hash.ID)
	}

	// NTLM only: bulk-resolve linked LM twins up front (mirrors GetLinkedHash's
	// both-directions + link_type predicate, one per requested id).
	var linkedLMMap map[uuid.UUID]*models.Hash
	if isNTLM {
		linkedLMMap, err = s.hashRepo.GetLinkedHashesBatch(ctx, resolvedIDs, "lm_ntlm")
		if err != nil {
			return crackedCount, fmt.Errorf("failed to bulk lookup linked LM hashes: %w", err)
		}
		// Linked LM ids also need membership counts for hashlist counters.
		for _, lmHash := range linkedLMMap {
			resolvedIDs = append(resolvedIDs, lmHash.ID)
		}
	}

	// LM path: finalized LM hashes need hashlist-counter membership too.
	if isLMHash {
		for _, matches := range lmHashMatches {
			for _, match := range matches {
				resolvedIDs = append(resolvedIDs, match.Hash.ID)
			}
		}
	}

	membershipIdx, err := s.hashRepo.GetHashlistMemberships(ctx, resolvedIDs)
	if err != nil {
		return crackedCount, fmt.Errorf("failed to prefetch hashlist memberships: %w", err)
	}
	// --- end prefetches -------------------------------------------------------

	// Process hashes in mini-batches with separate transactions to avoid connection leaks
	// Larger batch size (20000) reduces transaction count and lock contention
	// For 1.75M cracks: 20000/batch = 88 transactions vs 5000/batch = 350 transactions
	batchSize := getCrackIngestBatchSize()
	var tx *sql.Tx
	var txHashCount int
	var hashUpdateBatch []repository.HashUpdate

	// Batch potfile staging inserts to reduce database overhead
	// For 1.75M cracks, this reduces 1.75M inserts to ~175 batch inserts (10k each)
	const potfileBatchSize = 10000
	var potfileBatch []services.PotfileStagingEntry

	// Pre-load potfile settings ONCE instead of querying for every crack
	// This eliminates millions of redundant database queries (N+1 problem)
	// UNIFIED APPROACH: Stage to potfile_staging with exclusion flags, let PotfileService handle cascade
	var shouldStagePotfile bool
	var clientIDForPotfile *uuid.UUID // nil = no client, non-nil = include client_id in staging
	var excludeFromGlobalPotfile bool // Hashlist-level exclusion from global potfile
	var excludeFromClientPotfile bool // Hashlist-level exclusion from client potfile

	if s.potfileService != nil && s.systemSettingsRepo != nil && s.hashlistRepo != nil {
		// Check if potfile is globally enabled
		potfileSetting, err := s.systemSettingsRepo.GetSetting(ctx, "potfile_enabled")
		globalPotfileEnabled := err == nil && potfileSetting != nil && potfileSetting.Value != nil && *potfileSetting.Value == "true"

		// Check if client potfiles are enabled system-wide
		clientPotfileSetting, err := s.systemSettingsRepo.GetSetting(ctx, "client_potfiles_enabled")
		clientPotfilesEnabled := err == nil && clientPotfileSetting != nil && clientPotfileSetting.Value != nil && *clientPotfileSetting.Value == "true"

		if globalPotfileEnabled || clientPotfilesEnabled {
			// Get hashlist ONCE to check exclusions
			hashlist, err := s.hashlistRepo.GetByID(ctx, jobExecution.HashlistID)
			if err != nil {
				debug.Warning("Failed to get hashlist for potfile check: %v", err)
				shouldStagePotfile = false
			} else {
				// Get hashlist-level exclusion flags
				excludeFromGlobalPotfile = hashlist.ExcludeFromPotfile
				excludeFromClientPotfile = hashlist.ExcludeFromClientPotfile

				// Stage if EITHER potfile could receive entries
				// PotfileService will handle the cascade logic (System → Client → Hashlist)
				canWriteGlobal := globalPotfileEnabled && !excludeFromGlobalPotfile
				canWriteClient := clientPotfilesEnabled && hashlist.ClientID != uuid.Nil && !excludeFromClientPotfile

				shouldStagePotfile = canWriteGlobal || canWriteClient

				if shouldStagePotfile {
					debug.Info("Potfile staging enabled for hashlist %d (global=%v, client=%v)",
						jobExecution.HashlistID, canWriteGlobal, canWriteClient)

					// Include client_id if hashlist has a client
					// The PotfileService will look up client settings during processing
					// and decide whether to write to global, client, or both potfiles
					if hashlist.ClientID != uuid.Nil {
						clientIDForPotfile = &hashlist.ClientID
						debug.Info("Staging with client_id %s for routing decisions", hashlist.ClientID)
					}
				} else {
					debug.Info("Potfile staging disabled for hashlist %d (excluded from both global and client)", jobExecution.HashlistID)
				}
			}
		}
	}

	// Helper to commit current transaction
	commitTx := func() error {
		if tx != nil {
			if err := tx.Commit(); err != nil {
				tx.Rollback()
				return fmt.Errorf("failed to commit transaction: %w", err)
			}
			tx = nil
			txHashCount = 0
		}
		return nil
	}

	// Ensure final commit/rollback
	defer func() {
		if tx != nil {
			tx.Rollback()
		}
	}()

	// Track which hashlists are affected by these cracks and by how many
	// Key: hashlist ID, Value: count of newly cracked hashes
	affectedHashlists := make(map[int64]int)

	// Batch-level counters - only added to global counters AFTER successful batch update
	// This prevents over-counting when UpdateCrackStatusBatch skips already-cracked hashes
	var batchCrackedCount int
	batchAffectedHashlists := make(map[int64]int)

	// Helper to apply batch counters to global counters based on actual rows affected
	applyBatchCounters := func(rowsAffected int64, batchSize int) {
		if batchSize == 0 {
			return
		}

		// If all updates succeeded, apply full batch counts
		if rowsAffected == int64(batchSize) {
			crackedCount += batchCrackedCount
			for hlID, count := range batchAffectedHashlists {
				affectedHashlists[hlID] += count
			}
		} else {
			// Some updates were skipped (already-cracked hashes)
			// Apply proportional counts based on success ratio
			successRatio := float64(rowsAffected) / float64(batchSize)
			adjustedCracked := int(float64(batchCrackedCount) * successRatio)
			crackedCount += adjustedCracked

			for hlID, count := range batchAffectedHashlists {
				adjustedCount := int(float64(count) * successRatio)
				affectedHashlists[hlID] += adjustedCount
			}

			skipped := batchSize - int(rowsAffected)
			debug.Warning("Batch update: %d/%d succeeded (skipped %d already-cracked), adjusted counters by ratio %.2f",
				rowsAffected, batchSize, skipped, successRatio)
		}

		// Reset batch counters
		batchCrackedCount = 0
		batchAffectedHashlists = make(map[int64]int)
	}

	// Process LM hashes differently (partial crack tracking)
	if isLMHash {
		// Pre-load LM metadata for all matched hashes
		var hashIDs []uuid.UUID
		for _, matches := range lmHashMatches {
			for _, match := range matches {
				hashIDs = append(hashIDs, match.Hash.ID)
			}
		}

		lmMetadataMap, err := s.lmHashRepo.GetLMMetadataByHashes(ctx, hashIDs)
		if err != nil {
			return crackedCount, fmt.Errorf("failed to get LM metadata: %w", err)
		}

		// Process each LM half-hash crack
		for _, crackedEntry := range crackedHashes {
			halfHash := crackedEntry.Hash // This is a 16-char half
			password := hashutils.DecodeHexPlain(crackedEntry.Plain)

			matches, found := lmHashMatches[halfHash]
			if !found || len(matches) == 0 {
				debug.Warning("LM half-hash not found: %s", halfHash)
				continue
			}

			for _, match := range matches {
				hash := match.Hash
				halfPosition := match.MatchedHalf // "first" or "second"

				// Get or create LM metadata
				metadata := lmMetadataMap[hash.ID]
				if metadata == nil {
					// Create metadata entry
					if err := s.lmHashRepo.CreateLMMetadata(ctx, hash.ID); err != nil {
						debug.Error("Failed to create LM metadata for hash %s: %v", hash.ID, err)
						continue
					}
					metadata = &models.LMHashMetadata{HashID: hash.ID}
					lmMetadataMap[hash.ID] = metadata
				}

				// Check if this half already cracked
				if (halfPosition == "first" && metadata.FirstHalfCracked) ||
					(halfPosition == "second" && metadata.SecondHalfCracked) {
					debug.Info("LM %s half already cracked, skipping [hash_id=%s]", halfPosition, hash.ID)
					continue
				}

				// Start transaction if needed
				if tx == nil {
					tx, err = s.db.Begin()
					if err != nil {
						return crackedCount, fmt.Errorf("failed to start transaction: %w", err)
					}
					txHashCount = 0
				}

				// Update this half as cracked
				err = s.lmHashRepo.UpdateLMHalfCrack(ctx, tx, hash.ID, halfPosition, password)
				if err != nil {
					debug.Error("Failed to update LM half crack: %v", err)
					continue
				}

				debug.Info("LM %s half cracked [hash_id=%s, password='%s']", halfPosition, hash.ID, password)

				// Update metadata in our map
				if halfPosition == "first" {
					metadata.FirstHalfCracked = true
					metadata.FirstHalfPassword = sql.NullString{String: password, Valid: true}

					// Auto-complete blank second half (the constant aad3b435b51404ee is not an encrypted value)
					secondHalf := strings.ToLower(hash.HashValue[16:32])
					if secondHalf == "aad3b435b51404ee" {
						debug.Info("Auto-completing blank LM second half [hash_id=%s]", hash.ID)
						err = s.lmHashRepo.UpdateLMHalfCrack(ctx, tx, hash.ID, "second", "")
						if err != nil {
							debug.Error("Failed to auto-complete blank second half: %v", err)
						} else {
							metadata.SecondHalfCracked = true
							metadata.SecondHalfPassword = sql.NullString{String: "", Valid: true}
						}
					}
				} else {
					metadata.SecondHalfCracked = true
					metadata.SecondHalfPassword = sql.NullString{String: password, Valid: true}

					// Auto-complete blank first half if applicable
					firstHalf := strings.ToLower(hash.HashValue[0:16])
					if firstHalf == "aad3b435b51404ee" && !metadata.FirstHalfCracked {
						debug.Info("Auto-completing blank LM first half [hash_id=%s]", hash.ID)
						err = s.lmHashRepo.UpdateLMHalfCrack(ctx, tx, hash.ID, "first", "")
						if err != nil {
							debug.Error("Failed to auto-complete blank first half: %v", err)
						} else {
							metadata.FirstHalfCracked = true
							metadata.FirstHalfPassword = sql.NullString{String: "", Valid: true}
						}
					}
				}

				// Check if both halves are now cracked
				wasFinalized, fullPassword, err := s.lmHashRepo.CheckAndFinalizeLMCrack(ctx, tx, hash.ID)
				if err != nil {
					debug.Error("Failed to check LM finalization: %v", err)
					continue
				}

				if wasFinalized {
					// Both halves cracked - mark main hash as cracked
					hashUpdateBatch = append(hashUpdateBatch, repository.HashUpdate{
						HashID:    hash.ID,
						Password:  fullPassword,
						Username:  nil,
						CrackedAt: crackedAt,
						TaskID:    &taskID,
					})

					// Increment BATCH counters (not global) - will be applied after batch update
					batchCrackedCount++
					txHashCount++

					debug.Info("LM FULLY CRACKED [hash_id=%s, full_password='%s']", hash.ID, fullPassword)

					// Prefetched membership (was a per-hash GetHashlistIDsForHash query)
					for _, hashlistID := range membershipIdx[hash.ID] {
						batchAffectedHashlists[hashlistID]++
					}

					// Stage for potfile if enabled
					if shouldStagePotfile {
						potfileBatch = append(potfileBatch, services.PotfileStagingEntry{
							Password:          fullPassword,
							HashValue:         hash.HashValue,
							ClientID:          clientIDForPotfile,
							ExcludeFromGlobal: excludeFromGlobalPotfile,
							ExcludeFromClient: excludeFromClientPotfile,
						})
					}
				}

				// Execute batched updates and commit when batch is full
				if txHashCount >= batchSize {
					// Execute the batched updates in one query
					if len(hashUpdateBatch) > 0 {
						batchLen := len(hashUpdateBatch)
						rowsAffected, err := s.hashRepo.UpdateCrackStatusBatch(tx, hashUpdateBatch)
						if err != nil {
							return crackedCount, fmt.Errorf("failed to batch update hashes: %w", err)
						}
						debug.Info("Batch updated %d LM hashes out of %d queued", rowsAffected, batchLen)

						// Apply batch counters to global counters based on actual rows affected
						applyBatchCounters(rowsAffected, batchLen)

						hashUpdateBatch = nil
					}

					if err := commitTx(); err != nil {
						return crackedCount, err
					}
				}
			}
		}
	} else {
		// NON-LM HASH PROCESSING (original logic)
		// Process each cracked hash
		for _, crackedEntry := range crackedHashes {
			hashValue := crackedEntry.Hash
			// hashcat writes plains containing ':' or unprintable bytes as
			// $HEX[...]; store the real password when it is safe to (GH #90).
			password := hashutils.DecodeHexPlain(crackedEntry.Plain)
			crackPos := crackedEntry.CrackPos

			// Lookup from our pre-loaded map instead of querying database
			hashes, found := hashMap[hashValue]
			if !found || len(hashes) == 0 {
				debug.Log("Hash not found in hashlist", map[string]interface{}{
					"hash_value":  hashValue,
					"hashlist_id": jobExecution.HashlistID,
				})
				continue
			}

			// Update ALL hashes with this hash_value (e.g., multiple users with same password)
			// This ensures that Administrator, Administrator1, Administrator2 all get marked as cracked
			for _, hash := range hashes {
				// Check if hash is already cracked to prevent double counting
				if hash.IsCracked {
					// hash.Password is a *string; %v renders a nil as "<nil>"
					// rather than the pointer address %s would print. This line
					// failed `go vet`, which go test runs by default — so it was
					// blocking the entire package's tests from building.
					debug.Warning("Skipping already-cracked hash in crack batch [hash_id=%s, hash_value=%s, current_password=%v, new_password=%s, last_updated=%v, hashlist_id=%d]",
						hash.ID, hashValue, hash.Password, password, hash.LastUpdated, jobExecution.HashlistID)
					continue
				}

				// Start new transaction if needed
				if tx == nil {
					tx, err = s.db.Begin()
					if err != nil {
						return crackedCount, fmt.Errorf("failed to start transaction: %w", err)
					}
					txHashCount = 0
				}

				// Collect hash update for batch processing
				hashUpdateBatch = append(hashUpdateBatch, repository.HashUpdate{
					HashID:    hash.ID,
					Password:  password,
					Username:  nil,
					CrackedAt: crackedAt,
					TaskID:    &taskID,
				})

				// Increment BATCH counters (not global) - will be applied after batch update
				batchCrackedCount++
				txHashCount++

				// Prefetched membership (was a per-hash GetHashlistIDsForHash query)
				for _, hashlistID := range membershipIdx[hash.ID] {
					batchAffectedHashlists[hashlistID]++
				}

				debug.Log("Queued hash for batch update", map[string]interface{}{
					"hash_id":     hash.ID,
					"hash_value":  hashValue,
					"username":    hash.Username,
					"hashlist_id": jobExecution.HashlistID,
					"crack_pos":   crackPos,
					"password":    password,
				})

				// Check if this NTLM hash has a linked LM hash and propagate crack
				// (prefetched at batch start; semantics identical to per-row GetLinkedHash)
				if jobExecution.HashType == 1000 { // NTLM
					linkedLMHash := linkedLMMap[hash.ID]
					if linkedLMHash != nil && linkedLMHash.HashTypeID == 3000 {
						// Check if LM hash is already cracked
						if !linkedLMHash.IsCracked {
							// Uppercase the NTLM password for LM
							lmPassword := strings.ToUpper(password)

							debug.Info("Propagating crack from NTLM hash %s to linked LM hash %s (password: %s -> %s)",
								hash.ID, linkedLMHash.ID, password, lmPassword)

							// Add LM hash to update batch
							hashUpdateBatch = append(hashUpdateBatch, repository.HashUpdate{
								HashID:    linkedLMHash.ID,
								Password:  lmPassword,
								Username:  nil,
								CrackedAt: crackedAt,
								TaskID:    &taskID,
							})
							txHashCount++

							// Track affected hashlists for the linked LM hash (use BATCH counters)
							// (prefetched membership)
							for _, hashlistID := range membershipIdx[linkedLMHash.ID] {
								batchAffectedHashlists[hashlistID]++
							}
						} else {
							debug.Debug("Linked LM hash %s is already cracked, skipping propagation", linkedLMHash.ID)
						}
					}
				}

				// Execute batched updates and commit when batch is full
				if txHashCount >= batchSize {
					// Execute the batched updates in one query
					batchLen := len(hashUpdateBatch)
					rowsAffected, err := s.hashRepo.UpdateCrackStatusBatch(tx, hashUpdateBatch)
					if err != nil {
						return crackedCount, fmt.Errorf("failed to batch update hashes: %w", err)
					}
					debug.Info("Batch updated %d hashes out of %d queued", rowsAffected, batchLen)

					// Apply batch counters to global counters based on actual rows affected
					// This prevents over-counting when some hashes were already cracked
					applyBatchCounters(rowsAffected, batchLen)

					hashUpdateBatch = nil // Reset batch

					if err := commitTx(); err != nil {
						return crackedCount, err
					}
				}
			}

			// Stage password for pot-file (batched, done once per unique hash value)
			// UNIFIED APPROACH: Stage with client_id and exclusion flags, PotfileService handles cascade
			// All checks pre-loaded before loop to avoid millions of redundant queries
			if shouldStagePotfile {
				potfileBatch = append(potfileBatch, services.PotfileStagingEntry{
					Password:          password,
					HashValue:         hashValue,
					ClientID:          clientIDForPotfile,       // nil or pointer to client UUID
					ExcludeFromGlobal: excludeFromGlobalPotfile, // Hashlist-level exclusion from global
					ExcludeFromClient: excludeFromClientPotfile, // Hashlist-level exclusion from client
				})

				// Flush batch when it reaches size limit
				if len(potfileBatch) >= potfileBatchSize {
					if err := s.potfileService.StageBatch(ctx, potfileBatch); err != nil {
						debug.Warning("Failed to stage password batch for pot-file: %v", err)
					} else {
						debug.Info("Successfully staged %d passwords for pot-file", len(potfileBatch))
					}
					potfileBatch = nil // Reset batch
				}
			}
		}
	} // End of else block for non-LM processing

	// Flush any remaining hash updates before committing
	if len(hashUpdateBatch) > 0 && tx != nil {
		batchLen := len(hashUpdateBatch)
		rowsAffected, err := s.hashRepo.UpdateCrackStatusBatch(tx, hashUpdateBatch)
		if err != nil {
			return crackedCount, fmt.Errorf("failed to batch update final hashes: %w", err)
		}
		debug.Info("Final batch updated %d hashes out of %d queued", rowsAffected, batchLen)

		// Apply batch counters to global counters based on actual rows affected
		// This prevents over-counting when some hashes were already cracked
		applyBatchCounters(rowsAffected, batchLen)

		hashUpdateBatch = nil
	}

	// Flush any remaining potfile staging entries
	// UNIFIED APPROACH: Single batch with client_id, PotfileService handles routing
	if len(potfileBatch) > 0 {
		if err := s.potfileService.StageBatch(ctx, potfileBatch); err != nil {
			debug.Warning("Failed to stage final password batch for pot-file: %v", err)
		} else {
			debug.Info("Successfully staged final batch of %d passwords for pot-file", len(potfileBatch))
		}
	}

	// Commit any remaining updates
	if err := commitTx(); err != nil {
		return crackedCount, err
	}

	// Update cracked count for ALL affected hashlists AFTER all hashes are processed
	// This ensures that if a hash appears in multiple hashlists, all of them get updated
	// For example, if 2 cracked hashes belong to hashlists [98, 98, 99, 100]:
	//   - Hashlist 98 increments by 2
	//   - Hashlist 99 increments by 1
	//   - Hashlist 100 increments by 1
	if len(affectedHashlists) > 0 {
		debug.Info("Updating cracked counts for %d affected hashlists", len(affectedHashlists))
		for hashlistID, count := range affectedHashlists {
			// Check if this is the first crack for this hashlist (for notification)
			hashlist, hlErr := s.hashlistRepo.GetByID(ctx, hashlistID)
			isFirstCrack := hlErr == nil && hashlist != nil && hashlist.CrackedHashes == 0

			debug.Info("Incrementing hashlist %d cracked count by %d", hashlistID, count)
			err = s.hashlistRepo.IncrementCrackedCount(ctx, hashlistID, count)
			if err != nil {
				debug.Error("Failed to update hashlist cracked count for hashlist %d: %v",
					hashlistID, err)
				// Don't fail the entire batch if counter update fails
			} else if isFirstCrack {
				// Dispatch first crack notification
				s.dispatchFirstCrackNotification(ctx, hashlist, jobExecution)
			}
		}
	} else if crackedCount > 0 {
		// This should not happen - if we cracked hashes, they should belong to at least one hashlist
		debug.Warning("Cracked %d hashes but no affected hashlists found - this indicates a data integrity issue", crackedCount)
	}

	// Update job task crack count (still use total crackedCount for the task)
	if crackedCount > 0 {
		err = s.jobTaskRepo.UpdateCrackCount(ctx, taskID, crackedCount)
		if err != nil {
			debug.Error("Failed to update job task crack count for task %s: %v",
				taskID, err)
			// Don't fail the entire batch if counter update fails
		}
	} else {
		debug.Debug("No new cracks to update counters for task %s", taskID)
	}

	return crackedCount, nil
}

// dispatchFirstCrackNotification sends a notification when the first hash is cracked in a hashlist
func (s *JobWebSocketIntegration) dispatchFirstCrackNotification(ctx context.Context, hashlist *models.HashList, jobExec *models.JobExecution) {
	dispatcher := services.GetGlobalDispatcher()
	if dispatcher == nil {
		debug.Warning("Notification dispatcher not available, skipping first crack notification")
		return
	}

	if jobExec.CreatedBy == nil {
		debug.Warning("Job execution has no creator, skipping first crack notification")
		return
	}

	params := models.NotificationDispatchParams{
		UserID:  *jobExec.CreatedBy,
		Type:    models.NotificationTypeFirstCrack,
		Title:   "First Crack!",
		Message: fmt.Sprintf("First hash cracked in '%s'!", hashlist.Name),
		Data: map[string]interface{}{
			"hashlist_id":   hashlist.ID,
			"hashlist_name": hashlist.Name,
			"job_id":        jobExec.ID.String(),
			"job_name":      jobExec.Name,
		},
		SourceType: "hashlist",
		SourceID:   strconv.FormatInt(hashlist.ID, 10),
	}

	if err := dispatcher.Dispatch(ctx, params); err != nil {
		debug.Error("Failed to dispatch first crack notification: %v", err)
	} else {
		debug.Log("First crack notification dispatched", map[string]interface{}{
			"hashlist_id":   hashlist.ID,
			"hashlist_name": hashlist.Name,
			"job_id":        jobExec.ID,
			"user_id":       jobExec.CreatedBy,
		})
	}
}

// GetTaskProgress returns the current progress for a task
func (s *JobWebSocketIntegration) GetTaskProgress(taskID string) *models.JobProgress {
	s.progressMutex.RLock()
	defer s.progressMutex.RUnlock()

	return s.taskProgressMap[taskID]
}

// StartScheduledJobAssignment starts the process of assigning scheduled jobs to agents
func (s *JobWebSocketIntegration) StartScheduledJobAssignment(ctx context.Context) {
	// This would be called when the scheduling service assigns a task to an agent
	// The scheduling service would call SendJobAssignment for each assigned task
	debug.Log("Job assignment integration service started", nil)
}

// RecoverTask attempts to recover a task that was in reconnect_pending state
func (s *JobWebSocketIntegration) RecoverTask(ctx context.Context, taskID string, agentID int, keyspaceProcessed int64) error {
	debug.Log("Attempting to recover task", map[string]interface{}{
		"task_id":            taskID,
		"agent_id":           agentID,
		"keyspace_processed": keyspaceProcessed,
	})

	// Parse task ID as UUID
	taskUUID, err := uuid.Parse(taskID)
	if err != nil {
		return fmt.Errorf("invalid task ID format: %w", err)
	}

	// Get the task from database
	task, err := s.jobTaskRepo.GetByID(ctx, taskUUID)
	if err != nil {
		return fmt.Errorf("failed to get task: %w", err)
	}

	if task == nil {
		return fmt.Errorf("task not found: %s", taskID)
	}

	// Check task status and handle recovery appropriately
	switch task.Status {
	case models.JobTaskStatusRunning:
		// Task is already running, no recovery needed
		debug.Log("Task already running, no recovery needed", map[string]interface{}{
			"task_id": taskID,
			"status":  task.Status,
		})
		return nil

	case models.JobTaskStatusCompleted:
		// Task is already completed, agent shouldn't be running it
		debug.Log("Task already completed, agent should stop", map[string]interface{}{
			"task_id": taskID,
			"status":  task.Status,
		})
		// Return an error to trigger job_stop on the agent
		return fmt.Errorf("task %s is already completed", taskID)

	case models.JobTaskStatusAssigned, models.JobTaskStatusReconnectPending, models.JobTaskStatusPending:
		// These states can be recovered
		// "assigned" = task dispatched but agent may still be downloading files
		debug.Log("Task can be recovered", map[string]interface{}{
			"task_id": taskID,
			"status":  task.Status,
		})
		// Continue with recovery below

	case models.JobTaskStatusFailed:
		// Check if task can be retried
		maxRetries := 3 // Get from settings
		if task.RetryCount < maxRetries {
			debug.Log("Failed task can be retried", map[string]interface{}{
				"task_id":     taskID,
				"status":      task.Status,
				"retry_count": task.RetryCount,
				"max_retries": maxRetries,
			})
			// Continue with recovery below
		} else {
			return fmt.Errorf("task %s has exceeded maximum retries (%d)", taskID, maxRetries)
		}

	default:
		// Other states (cancelled, etc.) cannot be recovered
		return fmt.Errorf("task %s cannot be recovered from state: %s", taskID, task.Status)
	}

	// Update task status back to running and reassign to the agent
	err = s.jobTaskRepo.UpdateStatus(ctx, taskUUID, models.JobTaskStatusRunning)
	if err != nil {
		return fmt.Errorf("failed to update task status: %w", err)
	}

	// Update task assignment to the reconnected agent
	task.AgentID = &agentID
	task.Status = models.JobTaskStatusRunning
	task.DetailedStatus = "running" // Ensure detailed_status matches the status for constraint
	if keyspaceProcessed > 0 {
		task.KeyspaceProcessed = keyspaceProcessed
	}

	err = s.jobTaskRepo.Update(ctx, task)
	if err != nil {
		return fmt.Errorf("failed to update task assignment: %w", err)
	}

	debug.Log("Successfully recovered task", map[string]interface{}{
		"task_id":  taskID,
		"agent_id": agentID,
		"job_id":   task.JobExecutionID,
	})

	// Ensure the job remains in running state
	// Wrap sql.DB in custom DB type
	database := &db.DB{DB: s.db}
	jobExecRepo := repository.NewJobExecutionRepository(database)
	err = jobExecRepo.UpdateStatus(ctx, task.JobExecutionID, models.JobExecutionStatusRunning)
	if err != nil {
		// Log but don't fail - task recovery is more important
		debug.Log("Failed to update job status during task recovery", map[string]interface{}{
			"job_id": task.JobExecutionID,
			"error":  err.Error(),
		})
	}

	return nil
}

// HandleAgentDisconnection routes each affected task through the proper
// recovery path the instant the WebSocket closes.
//
// For SCHEDULER-V2 tasks (scheduling_unit_id IS NOT NULL): we call
// scheduler.RecoverStoppedTaskByID directly. That truncates the interval
// at restore_point (preserving any progress reported pre-disconnect) and
// completes the task; with no restore point it DELETES the task and
// interval rows instead of failing them — a disconnect is not an agent
// fault, and one 'failed' row permanently fails the job. Either way it
// cascades unit/layer/job back to 'pending' so the next scheduler tick
// (≤3s) can redispatch the freed range. The 120s heartbeat-timeout
// sweeper remains, but only as last resort for crashes that miss this
// hook — and it now uses the same discard policy, so the job's terminal
// state doesn't depend on which of the two wins the race.
//
// For LEGACY tasks (no scheduling_unit_id): we keep the historical
// reconnect_pending + 2-minute grace flow. Legacy has no equivalent
// of applyRecovery's interval truncation, so the slower path is
// correct there.
//
// Uses context.Background() because the caller's ctx is the WS request
// context, canceled the moment the agent's WebSocket closes.
func (s *JobWebSocketIntegration) HandleAgentDisconnection(ctx context.Context, agentID int) error {
	_ = ctx // intentionally unused — see context.Background() rationale above
	recoverCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	debug.Log("Handling agent disconnection", map[string]interface{}{
		"agent_id": agentID,
	})

	database := &db.DB{DB: s.db}
	taskRepo := repository.NewJobTaskRepository(database)

	// Get task IDs that are currently running or assigned to this agent.
	taskIDs, err := taskRepo.GetTasksByAgentAndStatus(recoverCtx, agentID, models.JobTaskStatusRunning)
	if err != nil {
		debug.Log("Failed to get running tasks for disconnected agent", map[string]interface{}{
			"agent_id": agentID,
			"error":    err.Error(),
		})
	}

	assignedTaskIDs, err := taskRepo.GetTasksByAgentAndStatus(recoverCtx, agentID, models.JobTaskStatusAssigned)
	if err != nil {
		debug.Log("Failed to get assigned tasks for disconnected agent", map[string]interface{}{
			"agent_id": agentID,
			"error":    err.Error(),
		})
	}

	if assignedTaskIDs != nil {
		taskIDs = append(taskIDs, assignedTaskIDs...)
	}

	// Partition into v2 and legacy as we go. Legacy tasks queue up for
	// the grace-period goroutine; v2 tasks are recovered inline.
	var legacyTasks []models.JobTask
	v2Recovered := 0
	v2Failed := 0
	for _, taskID := range taskIDs {
		task, err := taskRepo.GetByID(recoverCtx, taskID)
		if err != nil || task == nil {
			debug.Log("Failed to get task details on disconnect", map[string]interface{}{
				"task_id": taskID,
				"error":   err,
			})
			continue
		}

		// v2 probe: scheduling_unit_id is on the DB row but not on the
		// JobTask model. RecoverStoppedTaskByID returns Handled=false for
		// legacy (no scheduling_unit_id), so we use its return as the
		// partition signal AND the recovery primitive in one call.
		res, rerr := scheduler.RecoverStoppedTaskByID(recoverCtx, database, taskID, "agent disconnect")
		if rerr != nil {
			if errors.Is(rerr, scheduler.ErrTaskGone) {
				// Another benign-stop handler already discarded the row —
				// the range is free, which is all we wanted.
				debug.Log("v2 task already recovered before disconnect handling", map[string]interface{}{
					"task_id":  taskID,
					"agent_id": agentID,
				})
				v2Recovered++
				continue
			}
			debug.Log("v2 recovery failed on agent disconnect; will retry via sweeper", map[string]interface{}{
				"task_id":  taskID,
				"agent_id": agentID,
				"error":    rerr.Error(),
			})
			v2Failed++
			continue
		}
		if res.Handled {
			v2Recovered++
			debug.Log("Recovered v2 task on agent disconnect", map[string]interface{}{
				"task_id":   taskID,
				"agent_id":  agentID,
				"job_id":    task.JobExecutionID,
				"truncated": res.Truncated,
				"completed": res.Completed,
				"discarded": res.Discarded,
			})
			continue
		}

		// Legacy: existing reconnect_pending + grace flow.
		debug.Log("Marking legacy task as reconnect_pending on disconnect", map[string]interface{}{
			"task_id":  taskID,
			"agent_id": agentID,
			"job_id":   task.JobExecutionID,
		})
		if err := taskRepo.UpdateStatus(recoverCtx, taskID, models.JobTaskStatusReconnectPending); err != nil {
			debug.Log("Failed to mark legacy task as reconnect_pending", map[string]interface{}{
				"task_id": taskID,
				"error":   err.Error(),
			})
			continue
		}
		task.AgentID = nil
		task.Status = models.JobTaskStatusReconnectPending
		if err := taskRepo.Update(recoverCtx, task); err != nil {
			debug.Log("Failed to clear agent_id from legacy task", map[string]interface{}{
				"task_id": taskID,
				"error":   err.Error(),
			})
		}
		legacyTasks = append(legacyTasks, *task)
	}

	if v2Recovered > 0 || v2Failed > 0 {
		debug.Log("v2 task recovery on disconnect", map[string]interface{}{
			"agent_id":  agentID,
			"recovered": v2Recovered,
			"failed":    v2Failed,
		})
	}

	if len(legacyTasks) > 0 {
		debug.Log("Scheduling grace timer for legacy tasks", map[string]interface{}{
			"agent_id":   agentID,
			"task_count": len(legacyTasks),
		})
		// context.Background() (not recoverCtx) because the goroutine
		// outlives this function's 30s timeout.
		go s.handleReconnectGracePeriod(context.Background(), legacyTasks, agentID)
	}

	return nil
}

// HandleAgentReconnectionWithNoTask handles when an agent reconnects but reports no running task
// It finds all reconnect_pending tasks assigned to this agent and resets them for retry
func (s *JobWebSocketIntegration) HandleAgentReconnectionWithNoTask(ctx context.Context, agentID int) (int, error) {
	debug.Log("Handling agent reconnection with no running task", map[string]interface{}{
		"agent_id": agentID,
	})

	// Get all reconnect_pending tasks for this agent
	reconnectTasks, err := s.jobTaskRepo.GetReconnectPendingTasksByAgent(ctx, agentID)
	if err != nil {
		debug.Log("Failed to get reconnect_pending tasks for agent", map[string]interface{}{
			"agent_id": agentID,
			"error":    err.Error(),
		})
		return 0, fmt.Errorf("failed to get reconnect_pending tasks: %w", err)
	}

	if len(reconnectTasks) == 0 {
		debug.Log("No reconnect_pending tasks found for agent", map[string]interface{}{
			"agent_id": agentID,
		})
		return 0, nil
	}

	debug.Log("Found reconnect_pending tasks to reset", map[string]interface{}{
		"agent_id":   agentID,
		"task_count": len(reconnectTasks),
	})

	// Get max retry attempts from settings
	maxRetries := 3
	retrySetting, err := s.systemSettingsRepo.GetSetting(ctx, "max_chunk_retry_attempts")
	if err == nil && retrySetting.Value != nil {
		if retries, err := strconv.Atoi(*retrySetting.Value); err == nil {
			maxRetries = retries
		}
	}

	resetCount := 0
	failedCount := 0

	for _, task := range reconnectTasks {
		// Check if task can be retried
		if task.RetryCount < maxRetries {
			// Reset task for retry
			err := s.jobTaskRepo.ResetTaskForRetry(ctx, task.ID)
			if err != nil {
				debug.Log("Failed to reset task for retry", map[string]interface{}{
					"task_id":  task.ID,
					"agent_id": agentID,
					"error":    err.Error(),
				})
				continue
			}

			debug.Log("Task reset for retry after agent reconnection", map[string]interface{}{
				"task_id":     task.ID,
				"agent_id":    agentID,
				"retry_count": task.RetryCount + 1,
				"max_retries": maxRetries,
			})
			resetCount++
		} else {
			// Mark as permanently failed after all retries exhausted
			errorMsg := fmt.Sprintf("Agent %d reconnected without task after %d retry attempts", agentID, task.RetryCount)
			err := s.jobTaskRepo.MarkTaskFailedPermanently(ctx, task.ID, errorMsg)
			if err != nil {
				debug.Log("Failed to mark task as permanently failed", map[string]interface{}{
					"task_id":  task.ID,
					"agent_id": agentID,
					"error":    err.Error(),
				})
				continue
			}

			debug.Log("Task permanently failed after max retries", map[string]interface{}{
				"task_id":     task.ID,
				"agent_id":    agentID,
				"retry_count": task.RetryCount,
			})
			failedCount++
		}
	}

	debug.Log("Completed processing reconnect_pending tasks for agent", map[string]interface{}{
		"agent_id":     agentID,
		"total_tasks":  len(reconnectTasks),
		"reset_count":  resetCount,
		"failed_count": failedCount,
	})

	// Check if affected jobs need status update
	jobIDs := make(map[uuid.UUID]bool)
	for _, task := range reconnectTasks {
		jobIDs[task.JobExecutionID] = true
	}

	for jobID := range jobIDs {
		// Check if any tasks are still active for this job
		allTasks, err := s.jobTaskRepo.GetTasksByJobExecution(ctx, jobID)
		if err != nil {
			debug.Log("Failed to check job tasks", map[string]interface{}{
				"job_id": jobID,
				"error":  err.Error(),
			})
			continue
		}

		hasActiveTasks := false
		for _, task := range allTasks {
			if task.Status == models.JobTaskStatusRunning ||
				task.Status == models.JobTaskStatusReconnectPending ||
				task.Status == models.JobTaskStatusAssigned {
				hasActiveTasks = true
				break
			}
		}

		// If no active tasks remain and we have pending tasks, ensure job is in pending state
		if !hasActiveTasks {
			hasPendingTasks := false
			for _, task := range allTasks {
				if task.Status == models.JobTaskStatusPending {
					hasPendingTasks = true
					break
				}
			}

			if hasPendingTasks {
				// Ensure job is in pending state for rescheduling
				// Use jobExecutionRepo from the service
				database := &db.DB{DB: s.db}
				jobExecutionRepo := repository.NewJobExecutionRepository(database)
				err := jobExecutionRepo.UpdateStatus(ctx, jobID, models.JobExecutionStatusPending)
				if err != nil {
					debug.Log("Failed to update job status to pending", map[string]interface{}{
						"job_id": jobID,
						"error":  err.Error(),
					})
				} else {
					debug.Log("Job marked as pending for rescheduling", map[string]interface{}{
						"job_id": jobID,
					})
				}
			}
		}
	}

	return resetCount, nil
}

// handleReconnectGracePeriod waits for the grace period and then marks tasks as failed if not recovered
func (s *JobWebSocketIntegration) handleReconnectGracePeriod(ctx context.Context, tasks []models.JobTask, agentID int) {
	gracePeriod := 2 * time.Minute
	debug.Log("Starting reconnect grace period timer", map[string]interface{}{
		"agent_id":     agentID,
		"task_count":   len(tasks),
		"grace_period": gracePeriod.String(),
	})

	time.Sleep(gracePeriod)

	debug.Log("Grace period expired, checking tasks", map[string]interface{}{
		"agent_id": agentID,
	})

	// Wrap sql.DB in custom DB type
	database := &db.DB{DB: s.db}
	taskRepo := repository.NewJobTaskRepository(database)

	for _, task := range tasks {
		// Check if task is still in reconnect_pending state
		currentTask, err := taskRepo.GetByID(ctx, task.ID)
		if err != nil {
			debug.Log("Failed to get task status after grace period", map[string]interface{}{
				"task_id": task.ID,
				"error":   err.Error(),
			})
			continue
		}

		if currentTask != nil && currentTask.Status == models.JobTaskStatusReconnectPending {
			// Skip scheduler-v2 tasks. For v2, this legacy handler would
			// flip status → 'pending' WITHOUT touching the interval row,
			// leaving the interval stuck in 'assigned'/'running'. The v2
			// gap query excludes only 'failed' intervals, so an orphan
			// interval here makes the dispatcher think the range is
			// already covered and the work is never redispatched. The v2
			// sweeper (sweeper.go) now handles reconnect_pending tasks
			// with the canonical applyRecovery path, which correctly
			// truncates or fails the interval AND cascades the job back
			// to 'pending'. The JobTask model doesn't expose
			// scheduling_unit_id, so we probe directly.
			var isV2 bool
			if err := s.db.QueryRowContext(ctx,
				`SELECT scheduling_unit_id IS NOT NULL FROM job_tasks WHERE id = $1`,
				task.ID,
			).Scan(&isV2); err != nil {
				debug.Log("Failed to probe v2 ownership for grace task", map[string]interface{}{
					"task_id": task.ID,
					"error":   err.Error(),
				})
				continue
			}
			if isV2 {
				debug.Log("Skipping v2 task in legacy grace handler — v2 sweeper owns this path", map[string]interface{}{
					"task_id": task.ID,
				})
				continue
			}

			debug.Log("Task still in reconnect_pending after grace period, marking as pending for reassignment", map[string]interface{}{
				"task_id": task.ID,
			})

			// Mark task as pending so it can be reassigned to another agent
			err = taskRepo.UpdateStatus(ctx, task.ID, models.JobTaskStatusPending)
			if err != nil {
				debug.Log("Failed to mark task as pending after grace period", map[string]interface{}{
					"task_id": task.ID,
					"error":   err.Error(),
				})
			}
		}
	}
}

// recalculateSubsequentChunks updates start/end positions for all chunks after completedChunkNumber
// This ensures the chain is self-correcting when actual keyspace sizes are received
func (s *JobWebSocketIntegration) recalculateSubsequentChunks(ctx context.Context, jobExecutionID uuid.UUID, completedChunkNumber int) error {
	// Get all tasks for this job ordered by chunk number
	query := `
		SELECT id, chunk_number, chunk_actual_keyspace,
		       effective_keyspace_start, effective_keyspace_end
		FROM job_tasks
		WHERE job_execution_id = $1
		ORDER BY chunk_number ASC`

	rows, err := s.db.QueryContext(ctx, query, jobExecutionID)
	if err != nil {
		return fmt.Errorf("failed to get tasks: %w", err)
	}
	defer rows.Close()

	type taskInfo struct {
		id                     uuid.UUID
		chunkNumber            int
		chunkActualKeyspace    *models.BigInt
		effectiveKeyspaceStart *models.BigInt
		effectiveKeyspaceEnd   *models.BigInt
	}

	var tasks []taskInfo
	for rows.Next() {
		var t taskInfo
		if err := rows.Scan(&t.id, &t.chunkNumber, &t.chunkActualKeyspace,
			&t.effectiveKeyspaceStart, &t.effectiveKeyspaceEnd); err != nil {
			return fmt.Errorf("failed to scan task: %w", err)
		}
		tasks = append(tasks, t)
	}

	// Calculate cumulative positions
	cumulativeEnd := models.NewBigInt(0)
	needsUpdate := false

	for _, t := range tasks {
		expectedStart := cumulativeEnd

		// Calculate expected end based on actual or estimated chunk size
		var expectedEnd models.BigInt
		if t.chunkActualKeyspace != nil {
			// Use actual chunk size
			expectedEnd = expectedStart.Add(*t.chunkActualKeyspace)
			cumulativeEnd = expectedEnd
		} else {
			// Use estimated chunk size
			if t.effectiveKeyspaceStart != nil && t.effectiveKeyspaceEnd != nil {
				chunkSize := t.effectiveKeyspaceEnd.Sub(*t.effectiveKeyspaceStart)
				expectedEnd = expectedStart.Add(chunkSize)
				cumulativeEnd = expectedEnd
			} else {
				// Can't calculate without start/end
				continue
			}
		}

		// Check if this task needs correction
		currentStart := models.NewBigInt(0)
		if t.effectiveKeyspaceStart != nil {
			currentStart = *t.effectiveKeyspaceStart
		}
		currentEnd := models.NewBigInt(0)
		if t.effectiveKeyspaceEnd != nil {
			currentEnd = *t.effectiveKeyspaceEnd
		}

		if currentStart.Cmp(expectedStart) != 0 || currentEnd.Cmp(expectedEnd) != 0 {
			// Task needs update
			debug.Info("Recalculating chunk %d: old[%s-%s] -> new[%s-%s]",
				t.chunkNumber, currentStart.String(), currentEnd.String(), expectedStart.String(), expectedEnd.String())

			updateQuery := `
				UPDATE job_tasks
				SET effective_keyspace_start = $2,
				    effective_keyspace_end = $3,
				    updated_at = CURRENT_TIMESTAMP
				WHERE id = $1`

			_, err = s.db.ExecContext(ctx, updateQuery, t.id, expectedStart, expectedEnd)
			if err != nil {
				debug.Error("Failed to update chunk %d: %v", t.chunkNumber, err)
				continue
			}
			needsUpdate = true
		}
	}

	if needsUpdate {
		debug.Info("Recalculated effective keyspace positions for job %s after chunk %d completed",
			jobExecutionID, completedChunkNumber)
	}

	return nil
}

// ============================================================================
// Outfile Acknowledgment Protocol - Crack Transmission Resilience
// ============================================================================

// requestCrackRetransmit sends a request to agent to retransmit all cracks from outfile
func (s *JobWebSocketIntegration) requestCrackRetransmit(ctx context.Context, agentID int, taskID uuid.UUID, expectedCount int) error {
	// Update expected crack count in database BEFORE sending retransmit request
	// This ensures ProcessCrackBatchesComplete will see the correct count after retransmit
	// Without this, the task would have ExpectedCrackCount=0 and skip verification, causing infinite loop
	if err := s.jobTaskRepo.UpdateExpectedCrackCount(ctx, taskID, expectedCount); err != nil {
		debug.Warning("Failed to update expected crack count for task %s: %v", taskID, err)
		// Continue anyway - the retransmit is still important
	}

	// Fix A: a fresh retransmit cycle must start from a clean buffer. Dropping any
	// prior collection prevents batches from an earlier (delayed) cycle stacking
	// with this one, and re-reads a fresh expected count on the first new batch.
	retransmitCollectionMu.Lock()
	delete(retransmitCollection, taskID)
	retransmitCollectionMu.Unlock()

	payload := map[string]interface{}{
		"task_id":        taskID.String(),
		"expected_count": expectedCount,
	}

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to marshal retransmit request: %w", err)
	}

	msg := &wsservice.Message{
		Type:    wsservice.TypeRequestCrackRetransmit,
		Payload: payloadBytes,
	}

	debug.Info("Requesting crack retransmit from agent %d for task %s (expected %d cracks)",
		agentID, taskID, expectedCount)

	// Increment retransmit count in database
	if err := s.jobTaskRepo.IncrementRetransmitCount(ctx, taskID); err != nil {
		debug.Warning("Failed to increment retransmit count for task %s: %v", taskID, err)
	}

	return s.wsHandler.SendMessage(agentID, msg)
}

// sendOutfileDeleteApproval tells agent it's safe to delete the outfile for a task
// expectedLineCount is the number of lines the backend expects in the outfile - agent will verify before deleting
// taskExists indicates if the task still exists in the database - if false, agent should delete unconditionally
func (s *JobWebSocketIntegration) sendOutfileDeleteApproval(ctx context.Context, agentID int, taskID uuid.UUID, expectedLineCount int, taskExists bool) error {
	payload := map[string]interface{}{
		"task_id":             taskID.String(),
		"expected_line_count": expectedLineCount,
		"task_exists":         taskExists,
	}

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to marshal delete approval: %w", err)
	}

	msg := &wsservice.Message{
		Type:    wsservice.TypeOutfileDeleteApproved,
		Payload: payloadBytes,
	}

	debug.Info("Sending outfile delete approval to agent %d for task %s (expected_line_count=%d, task_exists=%v)", agentID, taskID, expectedLineCount, taskExists)
	return s.wsHandler.SendMessage(agentID, msg)
}

// Retransmit retry constants
const (
	retransmitMaxRetries = 6 // 6 retries total = ~3 minutes with 30 second intervals
)

// handleCrackCountMismatch handles when received crack count doesn't match expected.
// It implements retry logic with exponential backoff; once the retries are
// exhausted it writes no status at all and hands the task to the
// stale-processing backstop in services/job_cleanup_service.go (see the
// retransmitMaxRetries branch below for why).
func (s *JobWebSocketIntegration) handleCrackCountMismatch(ctx context.Context, agentID int, taskID uuid.UUID, expected, received int) error {
	// Get current retransmit count from task
	task, err := s.jobTaskRepo.GetByID(ctx, taskID)
	if err != nil {
		return fmt.Errorf("failed to get task for mismatch handling: %w", err)
	}

	// Check if we have a retransmit count field - use the one from the migration
	retransmitCount := 0
	if task.RetransmitCount != nil {
		retransmitCount = *task.RetransmitCount
	}

	if retransmitCount >= retransmitMaxRetries {
		// Exhausted retries - recovery via retransmit is not completing. We write
		// NO status here. The previous code called SetTaskProcessingError, which
		// was broken twice over:
		//  1. 'processing_error' is not in the valid_task_status CHECK
		//     constraint on job_tasks, so the UPDATE always failed with a
		//     constraint violation and the task never moved at all; and
		//  2. had it worked, HasFailedTasks counts processing_error, so
		//     FailExecution would have permanently failed the whole job over a
		//     keyspace range that is perfectly recoverable.
		//
		// The task is owned by the stale-processing backstop in
		// services/job_cleanup_service.go, which terminalises tasks stuck in
		// 'processing' without poisoning their job.
		//
		// NO-LOSS: we must NOT approve outfile deletion while still short. The
		// agent's outfile is the only place the un-stored cracks still exist, so
		// deleting it would lose cracked passwords. The backstop re-dispatches the
		// keyspace for a re-crack (recovery by recomputation) rather than dropping
		// anything, so the outfile must survive until recovery completes or the
		// range is re-run. (The previous code sent sendOutfileDeleteApproval here,
		// which is exactly the data-losing step we now forbid.)
		debug.Error("Task %s: exhausted %d retransmit retries (expected %d, stored %d) - recovery stalled. Outfile PRESERVED (deletion NOT approved) so no crack is lost; leaving task for the stale-processing backstop to re-dispatch for re-crack.",
			taskID, retransmitMaxRetries, expected, received)

		return nil
	}

	debug.Warning("Task %s: retry %d/%d for crack retransmission (expected %d, stored %d)",
		taskID, retransmitCount+1, retransmitMaxRetries, expected, received)

	return s.requestCrackRetransmit(ctx, agentID, taskID, expected)
}

// handleRetransmitBatch collects retransmitted crack batches in memory
// Processing is deferred until crack_batches_complete is received
// This allows us to:
// 1. Collect all batches first (don't process each one immediately)
// 2. Load existing hashes from DB ONCE (after all batches received)
// 3. Dedupe all collected hashes in memory
// 4. Save non-duplicates in batched transactions
func (s *JobWebSocketIntegration) handleRetransmitBatch(ctx context.Context, agentID int, crackBatch *models.CrackBatch) error {
	// Get or create collection state for this task
	retransmitCollectionMu.Lock()
	state, exists := retransmitCollection[crackBatch.TaskID]
	if !exists {
		state = &retransmitCollectionState{
			agentID:         agentID,
			collectedHashes: make([]models.CrackedHash, 0, 100000), // Pre-allocate for performance
		}
		// Cache the authoritative expected count once so the per-batch readiness
		// and memory-cap checks below need no DB hit. The agent only retransmits
		// AFTER the original crack_batches_complete, so expected is already set.
		if task, terr := s.jobTaskRepo.GetByID(ctx, crackBatch.TaskID); terr == nil {
			state.expected = task.ExpectedCrackCount
		}
		retransmitCollection[crackBatch.TaskID] = state
	}
	retransmitCollectionMu.Unlock()

	state.mu.Lock()

	// Fix A memory guard: the agent retransmits its FULL outfile (= expected) per
	// cycle. If completion is delayed and the agent retransmits again, batches can
	// stack without bound (observed at ~2x expected in the incident). Once we hold
	// a full outfile we already have everything; drop the excess rather than grow.
	if state.expected > 0 && len(state.collectedHashes) >= state.expected+state.expected/4 {
		batches := state.batchesReceived
		collected := len(state.collectedHashes)
		state.mu.Unlock()
		debug.Warning("Retransmit collection for task %s already holds %d hashes (>= 1.25x expected %d, %d batches) - dropping excess batch to bound memory",
			crackBatch.TaskID, collected, state.expected, batches)
		return nil
	}

	// Collect hashes from this batch
	state.collectedHashes = append(state.collectedHashes, crackBatch.CrackedHashes...)
	state.batchesReceived++
	state.lastBatchTime = time.Now()
	collected := len(state.collectedHashes)
	expected := state.expected
	batchNum := state.batchesReceived
	// Fix B: drive completion as soon as we hold the full outfile, so recovery
	// never depends on the losable crack_batches_complete signal.
	shouldTrigger := expected > 0 && collected >= expected && !state.processingStarted && !state.completeTriggered
	if shouldTrigger {
		state.completeTriggered = true
	}
	state.mu.Unlock()

	debug.Info("Collected retransmit batch %d with %d hashes (total collected: %d) [task=%s]",
		batchNum, len(crackBatch.CrackedHashes), collected, crackBatch.TaskID)

	// Fix B: the crack_batches_complete signal that normally drives completion can
	// be lost on reconnect/backlog (the incident's root cause). Once the full
	// outfile is collected we have everything we need, so drive recovery directly.
	// The signal path still exists as a second trigger; both are made idempotent
	// by processingStarted inside processRetransmitCompletion.
	if shouldTrigger {
		task, terr := s.jobTaskRepo.GetByID(ctx, crackBatch.TaskID)
		if terr != nil {
			debug.Warning("Collected full retransmit for task %s but failed to load task to finalize: %v", crackBatch.TaskID, terr)
			return nil
		}
		debug.Info("Collected full retransmit for task %s (%d >= expected %d) - driving recovery without waiting for the complete signal",
			crackBatch.TaskID, collected, expected)
		go s.processRetransmitCompletionAsync(agentID, crackBatch.TaskID, task)
	}

	return nil
}

// processRetransmitCompletionAsync is the async wrapper for processRetransmitCompletion
// It creates a new context since the original may be cancelled and handles any errors
func (s *JobWebSocketIntegration) processRetransmitCompletionAsync(agentID int, taskID uuid.UUID, task *models.JobTask) {
	// Create new context (original context may be cancelled when message loop continues)
	ctx := context.Background()

	if err := s.processRetransmitCompletion(ctx, agentID, taskID, task); err != nil {
		debug.Error("Async retransmit processing failed for task %s: %v", taskID, err)
	}
}

// processRetransmitCompletion processes all collected retransmit batches when crack_batches_complete arrives
// This is the main processing logic for retransmissions:
// 1. Load existing hashes from DB ONCE
// 2. Dedupe all collected hashes in memory
// 3. Save non-duplicates in 10K batches (PostgreSQL parameter limit)
// 4. Verify total matches expected
// 5. Send delete approval or request another retransmit
func (s *JobWebSocketIntegration) processRetransmitCompletion(ctx context.Context, agentID int, taskID uuid.UUID, task *models.JobTask) error {
	// Get collection state for this task
	retransmitCollectionMu.Lock()
	state := retransmitCollection[taskID]
	retransmitCollectionMu.Unlock()

	if state == nil {
		debug.Error("No collection state for retransmit completion [task=%s]", taskID)
		return fmt.Errorf("missing retransmit collection state")
	}

	state.mu.Lock()
	if state.processingStarted {
		state.mu.Unlock()
		debug.Warning("Retransmit already being processed for task %s", taskID)
		return nil
	}
	state.processingStarted = true
	collectedHashes := state.collectedHashes
	totalCollected := len(collectedHashes)
	batchesReceived := state.batchesReceived
	state.mu.Unlock()

	// Skip only a redundant late cycle: a task that is already terminal AND whose
	// cracks are already fully stored (received >= expected). Free the buffer and
	// return before the expensive existing-hash reload.
	//
	// A terminal-but-SHORT task is NOT skipped: ProcessPendingOutfiles deliberately
	// re-requests a retransmit for a terminal task whose DB is short of its cracks
	// (see its received-count guard), so a reconnecting agent can recover the
	// missing plaintexts even after the stale backstop terminalised the task. That
	// is a load-bearing no-loss path - recovery ingests the cracks and approves
	// outfile deletion; TryFinalizeTask simply no-ops because the row is terminal.
	if fresh, ferr := s.jobTaskRepo.GetByID(ctx, taskID); ferr == nil &&
		fresh.Status != models.JobTaskStatusProcessing &&
		fresh.ReceivedCrackCount >= fresh.ExpectedCrackCount {
		retransmitCollectionMu.Lock()
		delete(retransmitCollection, taskID)
		retransmitCollectionMu.Unlock()
		debug.Info("Skipping retransmit completion for task %s: status=%s and cracks already stored (received %d >= expected %d)",
			taskID, fresh.Status, fresh.ReceivedCrackCount, fresh.ExpectedCrackCount)
		return nil
	}

	debug.Info("Processing retransmit: %d batches, %d total hashes collected [task=%s]",
		batchesReceived, totalCollected, taskID)

	// Step 1: Load existing hashes from DB ONCE
	existingHashes, err := s.hashRepo.GetCrackedHashesByTaskID(ctx, taskID)
	if err != nil {
		// Reset state for retry
		state.mu.Lock()
		state.processingStarted = false
		state.mu.Unlock()
		return fmt.Errorf("failed to load existing hashes: %w", err)
	}

	existingSet := make(map[string]bool, len(existingHashes))
	for _, hash := range existingHashes {
		existingSet[hash] = true
	}
	debug.Info("Loaded %d existing hashes for deduplication [task=%s]", len(existingHashes), taskID)

	// Step 2: Dedupe all collected hashes
	var newCracks []models.CrackedHash
	duplicateCount := 0
	for _, crack := range collectedHashes {
		if existingSet[crack.Hash] {
			duplicateCount++
		} else {
			newCracks = append(newCracks, crack)
			existingSet[crack.Hash] = true // Avoid counting same hash twice
		}
	}

	debug.Info("Deduplication complete: %d duplicates, %d new cracks [task=%s]",
		duplicateCount, len(newCracks), taskID)

	// Step 3: Save non-duplicates in 10K batches (PostgreSQL 65K parameter limit).
	// Track how many actually STORED (matched a dispatched hash and were marked
	// cracked). A crack we cannot store - its hash is not in the DB - must never
	// count toward coverage, or the task would complete while that password is
	// still missing.
	storedNew := 0
	if len(newCracks) > 0 {
		const batchSize = 10000

		for start := 0; start < len(newCracks); start += batchSize {
			end := start + batchSize
			if end > len(newCracks) {
				end = len(newCracks)
			}

			batch := newCracks[start:end]
			stored, serr := s.retryProcessCrackedHashes(ctx, agentID, taskID, batch)
			storedNew += stored
			if serr != nil {
				debug.Error("Failed to save batch %d-%d of %d new cracks: %v",
					start, end, len(newCracks), serr)
				// Reset state for retry
				state.mu.Lock()
				state.processingStarted = false
				state.mu.Unlock()
				return fmt.Errorf("failed to save new cracks batch: %w", serr)
			}
			debug.Info("Saved batch %d-%d of %d new cracks (stored %d) [task=%s]",
				start, end, len(newCracks), stored, taskID)
		}

		debug.Info("All %d new cracks processed, %d newly stored [task=%s]", len(newCracks), storedNew, taskID)
	}

	// Step 4: Reconcile on STORED coverage, never on transmitted count. coverage
	// is how many of this task's expected cracks are now provably in the DB.
	coverage := duplicateCount + storedNew
	unmatched := len(newCracks) - storedNew

	if coverage < task.ExpectedCrackCount {
		// Short of the agent's authoritative outfile total. In every case we must
		// NOT approve outfile deletion and must NOT complete: the agent's outfile
		// stays the durable backup until every crack is stored. Free the in-memory
		// buffer; the outfile on the agent remains.
		retransmitCollectionMu.Lock()
		delete(retransmitCollection, taskID)
		retransmitCollectionMu.Unlock()

		if unmatched > 0 {
			// DETERMINISTIC DEFECT: cracks the agent sent whose hash we cannot find.
			// Every crack is for a hash we dispatched, so this should be impossible;
			// it signals a hash-matching/normalization bug. Re-requesting the SAME
			// outfile would reproduce the SAME miss, so we must NOT loop on it.
			// Surface loud, preserve the outfile, and leave the task for the
			// backstop/operator. Fixing the round-trip is the real remedy.
			sample := make([]string, 0, 5)
			seen := make(map[string]bool)
			for _, c := range newCracks {
				if len(sample) >= 5 {
					break
				}
				if !seen[c.Hash] {
					seen[c.Hash] = true
					sample = append(sample, c.Hash)
				}
			}
			debug.Error("NO-LOSS ALERT: retransmit for task %s stored %d of %d collected cracks; %d could NOT be matched to a dispatched hash (coverage %d < expected %d). This is a hash-matching DEFECT, not acceptable loss - the outfile is PRESERVED (deletion NOT approved) and the task will NOT complete. NOT re-requesting (the same outfile would miss identically). Fix the hash round-trip (hex-case / $HEX[] / John TAG map / LM halves). Representative collected hashes: %v",
				taskID, storedNew, len(newCracks), unmatched, coverage, task.ExpectedCrackCount, sample)
			return nil
		}

		// TRANSPORT SHORT: the full outfile has not fully arrived (batches lost in
		// transit). Another retransmit is the right response, and it self-terminates
		// once the whole outfile lands (Fix B completes at collected >= expected).
		// handleCrackCountMismatch must NOT approve outfile deletion while short.
		debug.Warning("Retransmit incomplete for task %s: stored coverage %d < expected %d - keeping outfile, re-requesting",
			taskID, coverage, task.ExpectedCrackCount)
		return s.handleCrackCountMismatch(ctx, agentID, taskID,
			task.ExpectedCrackCount, coverage)
	}

	// Step 5: Every expected crack is stored - clean up, reconcile, approve delete, finalize.
	retransmitCollectionMu.Lock()
	delete(retransmitCollection, taskID)
	retransmitCollectionMu.Unlock()

	debug.Info("Retransmit recovery COMPLETE for task %s: %d duplicates + %d newly stored = %d coverage (expected %d)",
		taskID, duplicateCount, storedNew, coverage, task.ExpectedCrackCount)

	// Reconcile received to STORED coverage. handleRetransmitBatch collects
	// batches rather than processing them per message, so it never called
	// IncrementReceivedCrackCount, and the crack_batches_complete that drove us
	// here short-circuited on IsRetransmit before MarkBatchesComplete. Without
	// this reconciliation the task can never leave 'processing'.
	// SetReceivedCrackCount is monotonic (GREATEST); because coverage counts only
	// STORED cracks, received == expected always means every crack is persisted.
	if err := s.jobTaskRepo.SetReceivedCrackCount(ctx, taskID, coverage); err != nil {
		// Log, don't return: the cracks are safely persisted, and the
		// stale-processing backstop can still terminalise the task. Returning
		// here would also skip the delete approval and strand the agent's outfile.
		debug.Error("Failed to reconcile received crack count to %d after recovered retransmit [task=%s]: %v",
			coverage, taskID, err)
	}
	if err := s.jobTaskRepo.MarkBatchesComplete(ctx, taskID); err != nil {
		debug.Error("Failed to mark batches complete after recovered retransmit [task=%s]: %v", taskID, err)
	}

	// Safe to delete the outfile now: every crack is stored.
	if err := s.sendOutfileDeleteApproval(ctx, agentID, taskID, task.ExpectedCrackCount, true); err != nil {
		debug.Warning("Failed to send outfile delete approval: %v", err)
		// Don't fail - cracks are already stored
	}

	// The post-retransmit crack_batches_complete carries IsRetransmit=true so
	// HandleCrackBatchesComplete short-circuits before its own completion logic
	// and is never re-entered for this task. This call is therefore the ONLY
	// thing that can finish a task recovered by retransmit.
	if finalized, ferr := s.TryFinalizeTask(ctx, taskID); ferr != nil {
		debug.Warning("Finalization re-check after recovered retransmit failed for task %s: %v", taskID, ferr)
	} else if finalized {
		debug.Info("Task %s completed after retransmit recovery", taskID)
	} else {
		debug.Debug("Task %s not finalized after recovered retransmit (not in processing or handshake still unsatisfied)", taskID)
	}

	return nil
}

// cleanupStaleRetransmitCollection removes stale collection states to prevent memory leaks
func (s *JobWebSocketIntegration) cleanupStaleRetransmitCollection() {
	retransmitCollectionMu.Lock()
	defer retransmitCollectionMu.Unlock()

	cutoff := time.Now().Add(-30 * time.Minute)
	for taskID, state := range retransmitCollection {
		state.mu.Lock()
		if state.lastBatchTime.Before(cutoff) && !state.processingStarted {
			delete(retransmitCollection, taskID)
			debug.Info("Cleaned up stale retransmit collection for task %s", taskID)
		}
		state.mu.Unlock()
	}
}

// refreshBenchmarkFromObserved updates agent_benchmarks.speed using the
// hash rate the agent is actually reporting from a live task. The
// dispatcher reads agent_benchmarks.speed for chunk sizing; if that
// value is stale (last benchmark ran on a colder GPU, on a smaller
// hashlist, etc.), chunks will under- or over-shoot the configured
// target. Continuous refresh from observed reality converges the
// estimate toward what the agent actually does on THIS job.
//
// Skip rules:
//   - HashRate == 0 (no signal yet, warm-up)
//   - ProgressPercent < 5% (early-task volatility; hashcat reports
//     spiky speeds before the kernel settles)
//
// Update rule:
//   - EWMA: new = α * observed + (1-α) * old, α = 0.3
//   - Cap: new ≤ 3 × old (anti-spike runaway)
//   - If no existing row, use observed verbatim (no smoothing yet)
//
// salt_count semantics match the dispatcher / readAgentSpeeds:
//   - salted hash type: salt_count = hashlist.total_hashes
//   - non-salted: salt_count = NULL
//
// Scope: only the benchmark row of the task's own scope is read and written —
// the job's engine (job_executions.engine) and the compute the task was
// dispatched with (job_tasks.compute) — so a John task's hash rate never
// drifts a hashcat speed or vice versa.
func (s *JobWebSocketIntegration) refreshBenchmarkFromObserved(
	ctx context.Context,
	agentID int,
	jobExecutionID uuid.UUID,
	taskID uuid.UUID,
	progress *models.JobProgress,
) error {
	if progress.HashRate <= 0 {
		return nil
	}
	if progress.ProgressPercent < 5.0 {
		// Warm-up period — let hashcat settle before sampling.
		return nil
	}

	// One query for everything the EWMA needs: attack_mode, hash_type,
	// is_salted, total_hashes, and the task's benchmark scope.
	var attackMode int
	var hashType int
	var isSalted bool
	var totalHashes int
	var scope models.BenchmarkScope
	err := s.db.QueryRowContext(ctx, `
		SELECT je.attack_mode, h.hash_type_id, ht.is_salted, h.total_hashes,
		       je.engine, jt.compute
		FROM job_executions je
		JOIN hashlists h ON h.id = je.hashlist_id
		JOIN hash_types ht ON ht.id = h.hash_type_id
		JOIN job_tasks jt ON jt.job_execution_id = je.id
		WHERE je.id = $1 AND jt.id = $2
	`, jobExecutionID, taskID).Scan(&attackMode, &hashType, &isSalted, &totalHashes, &scope.Engine, &scope.Compute)
	if err != nil {
		return fmt.Errorf("lookup job for benchmark refresh: %w", err)
	}
	scope = scope.Normalize()

	var saltCount sql.NullInt32
	if isSalted && totalHashes > 0 {
		saltCount = sql.NullInt32{Int32: int32(totalHashes), Valid: true}
	}

	// Read the freshest existing benchmark for this (agent, mode, hash,
	// salt) so we can smooth. IS NOT DISTINCT FROM is NULL-safe.
	var oldSpeed sql.NullInt64
	err = s.db.QueryRowContext(ctx, `
		SELECT speed FROM agent_benchmarks
		WHERE agent_id = $1 AND attack_mode = $2 AND hash_type = $3
		  AND salt_count IS NOT DISTINCT FROM $4
		  AND engine = $5 AND compute = $6
		ORDER BY updated_at DESC
		LIMIT 1
	`, agentID, attackMode, hashType, saltCount, scope.Engine, scope.Compute).Scan(&oldSpeed)
	if err != nil && err != sql.ErrNoRows {
		return fmt.Errorf("lookup existing benchmark: %w", err)
	}

	// Compute the smoothed/capped new speed.
	var newSpeed int64
	if !oldSpeed.Valid || oldSpeed.Int64 <= 0 {
		// No existing benchmark — use observed verbatim.
		newSpeed = progress.HashRate
	} else {
		// EWMA: 30% new, 70% old. Cap at 3× old to absorb spikes.
		const alphaNum, alphaDen = 3, 10
		smoothed := (progress.HashRate*alphaNum + oldSpeed.Int64*(alphaDen-alphaNum)) / alphaDen
		maxAllowed := oldSpeed.Int64 * 3
		if smoothed > maxAllowed {
			smoothed = maxAllowed
		}
		newSpeed = smoothed
	}

	if newSpeed <= 0 {
		return nil
	}

	// Skip the write if the change is trivially small (< 5%); avoids
	// hammering the DB with no-op updates every 5s.
	if oldSpeed.Valid && oldSpeed.Int64 > 0 {
		delta := newSpeed - oldSpeed.Int64
		if delta < 0 {
			delta = -delta
		}
		if delta*20 < oldSpeed.Int64 { // < 5%
			return nil
		}
	}

	benchmark := &models.AgentBenchmark{
		AgentID:    agentID,
		AttackMode: models.AttackMode(attackMode),
		HashType:   hashType,
		Speed:      newSpeed,
	}
	if saltCount.Valid {
		sc := int(saltCount.Int32)
		benchmark.SaltCount = &sc
	}
	if err := s.benchmarkRepo.CreateOrUpdateAgentBenchmark(ctx, scope, benchmark); err != nil {
		return fmt.Errorf("upsert benchmark: %w", err)
	}
	debug.Debug("benchmark refresh: agent=%d mode=%d hash=%d salt=%v scope=%s/%s old=%d observed=%d new=%d",
		agentID, attackMode, hashType, saltCount, scope.Engine, scope.Compute, oldSpeed.Int64, progress.HashRate, newSpeed)
	return nil
}

// ProcessPendingOutfiles handles the pending_outfiles message from agents on reconnect
// This message informs the backend about tasks with unacknowledged outfiles
func (s *JobWebSocketIntegration) ProcessPendingOutfiles(ctx context.Context, agentID int, payload json.RawMessage) error {
	var msg struct {
		TaskIDs       []string `json:"task_ids"`
		CurrentTaskID string   `json:"current_task_id,omitempty"` // Currently running task (prioritized)
	}

	if err := json.Unmarshal(payload, &msg); err != nil {
		return fmt.Errorf("failed to unmarshal pending_outfiles payload: %w", err)
	}

	debug.Info("Agent %d: received pending_outfiles with %d tasks (current: %s)",
		agentID, len(msg.TaskIDs), msg.CurrentTaskID)

	if len(msg.TaskIDs) == 0 {
		debug.Info("Agent %d: no pending outfiles to process", agentID)
		return nil
	}

	// Reorder to prioritize current task if specified
	taskIDs := make([]string, 0, len(msg.TaskIDs))
	if msg.CurrentTaskID != "" {
		// Add current task first
		taskIDs = append(taskIDs, msg.CurrentTaskID)
		// Add remaining tasks
		for _, id := range msg.TaskIDs {
			if id != msg.CurrentTaskID {
				taskIDs = append(taskIDs, id)
			}
		}
	} else {
		taskIDs = msg.TaskIDs
	}

	// Process each pending outfile
	for _, taskIDStr := range taskIDs {
		taskID, err := uuid.Parse(taskIDStr)
		if err != nil {
			debug.Error("Agent %d: invalid task ID %s: %v", agentID, taskIDStr, err)
			continue
		}

		// Get the task to check its status
		task, err := s.jobTaskRepo.GetByID(ctx, taskID)
		if err != nil {
			debug.Error("Agent %d: failed to get task %s: %v", agentID, taskID, err)
			// If we can't find the task, send delete approval to clean up orphaned outfiles
			// Use 0 as expected count and task_exists=false - agent should delete unconditionally
			s.sendOutfileDeleteApproval(ctx, agentID, taskID, 0, false)
			continue
		}

		// Terminal task. The outfile is only safe to delete once the DATABASE
		// actually holds the cracks it contains — terminal status alone is not
		// enough, and conflating the two loses plaintexts permanently.
		//
		// Why the received-count guard is load-bearing: expected_crack_count is
		// hashcat's own count for the chunk, i.e. exactly the outfile's line
		// count. The agent's only safety check is
		// `actualCount != approval.ExpectedLineCount` (agent connection.go), so
		// approving with expected_crack_count ALWAYS matches and the agent
		// always deletes. If received_crack_count is lower — the handshake was
		// abandoned mid-transfer and the stale-processing backstop terminalised
		// the task, or recovery completed it at a restore point — the cracks the
		// DB never got are destroyed with the file. Worse, if recovery booked the
		// range as covered, they are never re-found either.
		//
		// So: counts satisfied → approve. Counts short → ask for the outfile
		// again. The retransmit path works fine against a terminal task
		// (HandleCrackBatch and HandleCrackBatchesComplete both skip the
		// agent-ownership check for retransmits, processCrackedHashes does not
		// gate on task status, and processRetransmitCompletion sends its own
		// delete approval once it has verified), so this terminates rather than
		// looping.
		if task.Status == models.JobTaskStatusCompleted ||
			task.Status == models.JobTaskStatusCancelled ||
			task.Status == models.JobTaskStatusFailed ||
			task.Status == models.JobTaskStatusProcessingError {
			expectedCount := task.ExpectedCrackCount
			if task.ReceivedCrackCount < expectedCount {
				debug.Warning("Agent %d: task %s is terminal (%s) but the database is short of its cracks (expected %d, received %d) - requesting retransmit before approving outfile deletion",
					agentID, taskID, task.Status, expectedCount, task.ReceivedCrackCount)
				s.requestCrackRetransmit(ctx, agentID, taskID, expectedCount)
				continue
			}
			debug.Info("Agent %d: task %s is terminal (%s) and its cracks are persisted, sending delete approval (expected_line_count=%d)",
				agentID, taskID, task.Status, expectedCount)
			s.sendOutfileDeleteApproval(ctx, agentID, taskID, expectedCount, true)
		} else {
			// Task is not complete - request retransmit
			// Get expected crack count from task's expected_crack_count field
			expectedCount := task.ExpectedCrackCount

			debug.Info("Agent %d: task %s status is %s, requesting retransmit (expected %d cracks)",
				agentID, taskID, task.Status, expectedCount)
			s.requestCrackRetransmit(ctx, agentID, taskID, expectedCount)
		}
	}

	return nil
}

// ProcessOutfileDeleteRejected handles when an agent rejects outfile deletion due to line count mismatch
// This happens when the outfile grew while retransmit was being processed (race condition)
// We re-request retransmit to capture the additional cracks
func (s *JobWebSocketIntegration) ProcessOutfileDeleteRejected(ctx context.Context, agentID int, payload json.RawMessage) error {
	var rejection struct {
		TaskID            string `json:"task_id"`
		ExpectedLineCount int64  `json:"expected_line_count"`
		ActualLineCount   int64  `json:"actual_line_count"`
		Reason            string `json:"reason"`
	}

	if err := json.Unmarshal(payload, &rejection); err != nil {
		return fmt.Errorf("failed to unmarshal outfile_delete_rejected payload: %w", err)
	}

	debug.Warning("Agent %d rejected outfile deletion for task %s: expected %d lines, actual %d lines (reason: %s)",
		agentID, rejection.TaskID, rejection.ExpectedLineCount, rejection.ActualLineCount, rejection.Reason)

	taskID, err := uuid.Parse(rejection.TaskID)
	if err != nil {
		return fmt.Errorf("invalid task ID: %w", err)
	}

	// Check if the task still exists in the database
	task, err := s.jobTaskRepo.GetByID(ctx, taskID)
	if err != nil || task == nil {
		// Task no longer exists - approve deletion unconditionally
		debug.Info("Task %s no longer exists in database, approving unconditional deletion", rejection.TaskID)
		return s.sendOutfileDeleteApproval(ctx, agentID, taskID, 0, false)
	}

	// Re-request retransmit to capture the additional cracks
	additionalCracks := rejection.ActualLineCount - rejection.ExpectedLineCount
	debug.Info("Re-requesting retransmit for task %s to sync %d additional cracks",
		rejection.TaskID, additionalCracks)

	// Use the actual count as the expected count for the new retransmit
	s.requestCrackRetransmit(ctx, agentID, taskID, int(rejection.ActualLineCount))

	return nil
}

// AbandonProcessingTask gives up on a task's crack handshake and releases its
// keyspace. Routed through scheduler.RecoverStoppedTaskWithCracksByID
// (PolicyCancelOnNoProgress) deliberately:
//
//   - With a usable restore point — including a restore point that reaches the
//     end of the dispatched range, and including an interval another path
//     already promoted to 'completed' — the policy TRUNCATES the interval and
//     COMPLETES the task, preserving every unit of work the agent actually did.
//     Only the unprocessed remainder re-opens as a gap.
//
//   - With no usable restore point it CANCELS the task rather than deleting it.
//     A task in 'processing' had, by definition, cracks in flight: that is the
//     only way it left 'running'. Deleting the row would NULL
//     hashes.cracked_by_task_id (ON DELETE SET NULL, migration 000098), and
//     LoopbackRepository.GetNewDeltaPlaintexts INNER JOINs job_tasks on that
//     column — so the plaintext would silently vanish from the loopback delta
//     even though the hash stays cracked. PolicyCancelOnNoProgress skips the
//     delete for exactly this reason (see its doc comment in
//     services/scheduler/recovery.go); the interval is discarded either way, so
//     the range re-opens regardless.
//
//   - It NEVER writes 'failed', on any branch. HasFailedTasks is a COUNT(*) > 0,
//     not a threshold, so a single 'failed' row makes CompleteJobExecution call
//     FailExecution and permanently fails a job whose keyspace is entirely
//     recoverable. Abandoning a crack handshake is a bookkeeping give-up, not a
//     job failure — that conflation is exactly what the deleted
//     SetTaskProcessingError would have caused had its status value been legal.
//
// Called by JobCleanupService's stale-processing backstop across a package
// boundary (services cannot import services/scheduler without an import cycle),
// via the StuckProcessingHandler interface.
func (s *JobWebSocketIntegration) AbandonProcessingTask(ctx context.Context, taskID uuid.UUID, reason string) error {
	debug.Warning("Abandoning crack handshake for task %s: %s", taskID, reason)

	// Same handle construction as every other scheduler.Recover*ByID call site
	// in this file (see ClearStoppedTaskAgent and HandleAgentDisconnection):
	// s.db is a *sql.DB, the scheduler wants the project's *db.DB wrapper.
	database := &db.DB{DB: s.db}

	res, rerr := scheduler.RecoverStoppedTaskWithCracksByID(ctx, database, taskID, reason)
	if rerr != nil {
		if errors.Is(rerr, scheduler.ErrTaskGone) {
			// Some other benign-stop path discarded the row between the
			// sweep's read and this call. The range is free, which is all we
			// wanted — not a fault.
			debug.Info("Abandon of processing task %s: task already recovered and discarded", taskID)
			return nil
		}
		return fmt.Errorf("failed to abandon processing task %s: %w", taskID, rerr)
	}

	if !res.Handled {
		// LEGACY task (no scheduling_unit_id): there is no keyspace interval to
		// release and the scheduler wrote nothing at all. Left alone, the task
		// would stay 'processing' and the backstop would rediscover it every
		// tick forever — the same non-termination in a different costume. Mark
		// it 'cancelled' directly, matching the status the v2 no-progress
		// branch would have chosen, and clear the agent's busy flag so the
		// agent isn't stranded as occupied by a task nobody is waiting on.
		// (ClearStoppedTaskAgent takes the same Handled == false fallback
		// shape for legacy rows.)
		//
		// CancelTask is NOT usable here: its WHERE clause is
		// `status IN ('pending','assigned','running')`, which excludes the very
		// status we are trying to leave.
		task, terr := s.jobTaskRepo.GetByID(ctx, taskID)
		if terr != nil || task == nil {
			return fmt.Errorf("failed to re-read legacy processing task %s before cancelling: %w", taskID, terr)
		}
		// Re-checked here because CancelTaskAndClearAgentStatus has no
		// terminal-status guard of its own: if a crack batch landed and
		// completed this task between the sweep's listing and this call,
		// cancelling would overwrite a legitimate 'completed'.
		if task.Status != models.JobTaskStatusProcessing {
			debug.Info("Abandon of legacy processing task %s: already terminal (%s), nothing to do", taskID, task.Status)
			return nil
		}
		agentID := 0
		if task.AgentID != nil {
			agentID = *task.AgentID
		}
		// agentID 0 when the link was already cleared: the agent-side UPDATE
		// then matches no row, which is the correct outcome — the task-side
		// UPDATE is the part that has to land.
		if cerr := s.jobTaskRepo.CancelTaskAndClearAgentStatus(ctx, taskID, agentID); cerr != nil {
			return fmt.Errorf("failed to cancel legacy processing task %s: %w", taskID, cerr)
		}
		debug.Warning("Abandoned LEGACY processing task %s (no scheduling_unit_id) by cancelling it: %s", taskID, reason)
		return nil
	}

	debug.Info("Abandoned processing task %s (truncated=%v, completed=%v, discarded=%v): %s",
		taskID, res.Truncated, res.Completed, res.Discarded, reason)
	return nil
}
