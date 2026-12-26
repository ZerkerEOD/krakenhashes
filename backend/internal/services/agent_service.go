package services

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

// ErrInvalidAgentSettings wraps validation failures in UpdateAgent (an invalid
// storage tier, or network_direct without a mount path) so handlers can return
// a 400 with the message instead of an opaque 500.
var ErrInvalidAgentSettings = errors.New("invalid agent settings")

// AgentService handles agent-related operations
type AgentService struct {
	agentRepo        *repository.AgentRepository
	voucherRepo      *repository.ClaimVoucherRepository
	fileRepo         *repository.FileRepository
	deviceRepo       *repository.AgentDeviceRepository
	jobTaskRepo      *repository.JobTaskRepository
	jobExecutionRepo *repository.JobExecutionRepository
	diagnosticsRepo  *repository.DiagnosticsRepository
	// compatInvalidator, when set, forces the scheduler's binary-version
	// compatibility cache to re-evaluate one agent immediately (instead of
	// waiting for the next periodic re-warm). Wired to the job integration
	// manager so an admin binary_version change takes effect in scheduling
	// at once rather than after a stale window.
	compatInvalidator func(ctx context.Context, agentID int)
	tokens            map[string]downloadToken
	tokenMutex        sync.RWMutex

	// Revocation cache: consulted by the mTLS verify callback (per-handshake), so
	// it must not hit the DB. Seeded at startup by ReloadRevocations and updated
	// on RevokeAgent.
	revocationMu    sync.RWMutex
	revokedAgentIDs map[int]bool
	revokedSerials  map[string]bool

	// disconnectFn severs a live agent WebSocket (wired to the WS handler at
	// startup). Called on revoke so a misbehaving agent is cut off immediately.
	disconnectFn func(agentID int)
}

type downloadToken struct {
	AgentID   int
	ExpiresAt time.Time
}

// NewAgentService creates a new instance of AgentService
func NewAgentService(agentRepo *repository.AgentRepository, voucherRepo *repository.ClaimVoucherRepository, fileRepo *repository.FileRepository, deviceRepo *repository.AgentDeviceRepository, jobTaskRepo *repository.JobTaskRepository, jobExecutionRepo *repository.JobExecutionRepository) *AgentService {
	return &AgentService{
		agentRepo:        agentRepo,
		voucherRepo:      voucherRepo,
		fileRepo:         fileRepo,
		deviceRepo:       deviceRepo,
		jobTaskRepo:      jobTaskRepo,
		jobExecutionRepo: jobExecutionRepo,
		tokens:           make(map[string]downloadToken),
	}
}

// SetDiagnosticsRepo wires the diagnostics repository so GetAgentRuntime can
// report why an agent is idle. Optional — when unset, diagnostics are omitted.
func (s *AgentService) SetDiagnosticsRepo(repo *repository.DiagnosticsRepository) {
	s.diagnosticsRepo = repo
}

// SetCompatInvalidator wires the scheduler compatibility-cache invalidator so a
// binary_version change made through UpdateAgent re-evaluates that agent's
// compatibility at once. Optional — when unset, changes still take effect on
// the next periodic re-warm (≤30s).
func (s *AgentService) SetCompatInvalidator(fn func(ctx context.Context, agentID int)) {
	s.compatInvalidator = fn
}

// GetAgentRuntime returns the agent's current task + parent job (if it's
// running one) and the active scheduler diagnostics explaining idleness. This
// powers the "Current work" and "Why isn't this agent working" cards on the
// agent detail page. Diagnostics are filtered to those refreshed recently, so a
// reason the scheduler stopped recording ages out on its own.
func (s *AgentService) GetAgentRuntime(ctx context.Context, agentID int) (*models.AgentRuntimeInfo, error) {
	info := &models.AgentRuntimeInfo{
		Diagnostics:    []models.SchedulingDiagnostic{},
		RecentFailures: []models.JobTask{},
	}

	activeTasks, err := s.jobTaskRepo.GetActiveTasksByAgent(ctx, agentID)
	if err != nil {
		debug.Warning("GetAgentRuntime: active tasks for agent %d: %v", agentID, err)
	} else if len(activeTasks) > 0 {
		task := activeTasks[0]
		info.CurrentTask = &task
		if je, jErr := s.jobExecutionRepo.GetByID(ctx, task.JobExecutionID); jErr == nil {
			info.JobExecution = je
		} else {
			debug.Warning("GetAgentRuntime: job %s for task %s: %v", task.JobExecutionID, task.ID, jErr)
		}
	}

	// Recent failed tasks surface the "agent is looping through failing tasks"
	// state. Without this the page shows "idle" between rapid failures: there's
	// no active task, and the scheduler clears idle diagnostics because the
	// agent keeps getting allocations (it just fails them). 5-minute window
	// matches the diagnostics recency window below.
	if failed, fErr := s.jobTaskRepo.GetRecentFailedTasksByAgent(ctx, agentID, time.Now().Add(-5*time.Minute), 10); fErr != nil {
		debug.Warning("GetAgentRuntime: recent failed tasks for agent %d: %v", agentID, fErr)
	} else if failed != nil {
		info.RecentFailures = failed
	}

	if s.diagnosticsRepo != nil {
		diags, dErr := s.diagnosticsRepo.ListActiveByScope(ctx, models.DiagScopeAgent,
			strconv.Itoa(agentID), time.Now().Add(-5*time.Minute))
		if dErr != nil {
			debug.Warning("GetAgentRuntime: diagnostics for agent %d: %v", agentID, dErr)
		} else if diags != nil {
			info.Diagnostics = diags
		}
	}

	return info, nil
}

// ValidateClaimCode validates a claim code
func (s *AgentService) ValidateClaimCode(ctx context.Context, claimCode string) error {
	// Normalize claim code by removing hyphens and converting to uppercase
	normalizedCode := strings.ToUpper(strings.ReplaceAll(claimCode, "-", ""))

	voucher, err := s.voucherRepo.GetByCode(ctx, normalizedCode)
	if err != nil {
		return fmt.Errorf("invalid claim code")
	}

	if !voucher.IsValid() {
		return fmt.Errorf("claim code expired")
	}

	return nil
}

// RegisterAgent registers a new agent using a claim code.
// This is a single-step process that:
// 1. Validates the claim code
// 2. Generates a unique agent name
// 3. Generates a secure API key
// 4. Creates the agent record
//
// Parameters:
//   - ctx: Context for the operation
//   - claimCode: The voucher code for agent registration
//   - hostname: The agent's hostname for identification
//
// Returns:
//   - *models.Agent: The newly registered agent
//   - error: Any errors encountered during registration
func (s *AgentService) RegisterAgent(ctx context.Context, claimCode, hostname string) (*models.Agent, error) {
	debug.Info("Starting agent registration with claim code: %s, hostname: %s", claimCode, hostname)

	// Normalize claim code by removing hyphens and converting to uppercase
	normalizedCode := strings.ToUpper(strings.ReplaceAll(claimCode, "-", ""))
	debug.Debug("Normalized claim code: %s", normalizedCode)

	// Validate claim code
	voucher, err := s.voucherRepo.GetByCode(ctx, normalizedCode)
	if err != nil {
		debug.Error("Invalid claim code: %v", err)
		return nil, fmt.Errorf("invalid claim code")
	}

	if !voucher.IsValid() {
		debug.Error("Claim code is not active")
		return nil, fmt.Errorf("claim code is not active")
	}
	debug.Info("Claim code validated successfully")

	// Check for existing agent with same name and modify if needed
	name := hostname
	for i := 2; ; i++ {
		exists, err := s.agentRepo.ExistsByName(ctx, name)
		if err != nil {
			debug.Error("Failed to check agent name: %v", err)
			return nil, fmt.Errorf("failed to check agent name: %w", err)
		}
		if !exists {
			break
		}
		debug.Debug("Agent name %s already exists, trying %s%d", name, hostname, i)
		name = fmt.Sprintf("%s%d", hostname, i)
	}
	debug.Info("Using agent name: %s", name)

	// Generate API key (64-character hex string)
	apiKeyBytes := make([]byte, 32) // 32 bytes = 64 hex characters
	if _, err := rand.Read(apiKeyBytes); err != nil {
		debug.Error("Failed to generate API key: %v", err)
		return nil, fmt.Errorf("failed to generate API key: %w", err)
	}
	apiKey := hex.EncodeToString(apiKeyBytes)
	debug.Debug("Generated API key for agent")

	now := time.Now()

	// Create new agent
	agent := &models.Agent{
		Name:          name,
		Status:        models.AgentStatusPending,
		CreatedByID:   voucher.CreatedByID,
		OwnerID:       &voucher.CreatedByID, // Set owner to creator initially
		CreatedAt:     now,
		UpdatedAt:     now,
		LastHeartbeat: now,     // Initialize heartbeat timestamp
		Version:       "1.0.0", // Set initial version
		APIKey: sql.NullString{
			String: apiKey,
			Valid:  true,
		},
		APIKeyCreatedAt: sql.NullTime{
			Time:  now,
			Valid: true,
		},
	}

	// Cloud identity is read off the VOUCHER, never off anything the agent
	// reports about itself. Non-nil pins the agent to one job, exempts it from
	// max_agents and exempts it from the offline monitor — three privileges an
	// agent that could name its own instance would be granting itself. Nil for
	// every ordinary registration, which leaves the on-prem path unchanged.
	agent.CloudInstanceID = voucher.CloudInstanceID

	// Create agent record
	if err := s.agentRepo.Create(ctx, agent); err != nil {
		debug.Error("Failed to create agent: %v", err)
		return nil, fmt.Errorf("failed to create agent: %w", err)
	}
	debug.Info("Successfully created agent with ID: %d", agent.ID)

	// Mark claim code as used if it's a single-use code
	if !voucher.IsContinuous {
		if err := s.MarkClaimCodeUsed(ctx, claimCode, agent.ID); err != nil {
			debug.Warning("Failed to mark claim code as used: %v", err)
			// Continue anyway as the agent is already created
		}
	}

	return agent, nil
}

// normalizeAgentStorageTier validates a seed-only storage tier + mount path
// supplied by an agent at registration. An unknown tier, or network_direct
// without a mount path, clamps to full_cache so registration never fails over a
// misconfigured agent. The mount path is kept only for network_direct.
func normalizeAgentStorageTier(tier, mountPath string) (string, string) {
	switch tier {
	case models.StorageTierOnDemand:
		return models.StorageTierOnDemand, ""
	case models.StorageTierNetworkDirect:
		mp := strings.TrimSpace(mountPath)
		if mp == "" {
			return models.StorageTierFullCache, ""
		}
		return models.StorageTierNetworkDirect, mp
	default:
		return models.StorageTierFullCache, ""
	}
}

// RegisterAgentWithVersion registers a new agent with a claim code and includes the agent version
//
// This function validates the claim code, generates API credentials, and creates the agent record
// with the specified version. If no version is provided, it defaults to "unknown".
//
// Parameters:
//   - ctx: The context for the operation
//   - claimCode: The voucher code for registering the agent
//   - hostname: The hostname of the agent
//   - version: The version of the agent software
//
// Returns:
//   - *models.Agent: The newly registered agent
//   - error: Any errors encountered during registration
func (s *AgentService) RegisterAgentWithVersion(ctx context.Context, claimCode, hostname, version, storageTier, networkShareMountPath string, ephemeral bool) (*models.Agent, error) {
	debug.Info("Starting agent registration with claim code: %s, hostname: %s, version: %s", claimCode, hostname, version)

	// Normalize claim code by removing hyphens and converting to uppercase
	normalizedCode := strings.ToUpper(strings.ReplaceAll(claimCode, "-", ""))
	debug.Debug("Normalized claim code: %s", normalizedCode)

	// Validate claim code
	voucher, err := s.voucherRepo.GetByCode(ctx, normalizedCode)
	if err != nil {
		debug.Error("Invalid claim code: %v", err)
		return nil, fmt.Errorf("invalid claim code")
	}

	if !voucher.IsValid() {
		debug.Error("Claim code is not active")
		return nil, fmt.Errorf("claim code is not active")
	}
	debug.Info("Claim code validated successfully")

	// Check for existing agent with same name and modify if needed
	name := hostname
	for i := 2; ; i++ {
		exists, err := s.agentRepo.ExistsByName(ctx, name)
		if err != nil {
			debug.Error("Failed to check agent name: %v", err)
			return nil, fmt.Errorf("failed to check agent name: %w", err)
		}
		if !exists {
			break
		}
		debug.Debug("Agent name %s already exists, trying %s%d", name, hostname, i)
		name = fmt.Sprintf("%s%d", hostname, i)
	}
	debug.Info("Using agent name: %s", name)

	// Generate API key (64-character hex string)
	apiKeyBytes := make([]byte, 32) // 32 bytes = 64 hex characters
	if _, err := rand.Read(apiKeyBytes); err != nil {
		debug.Error("Failed to generate API key: %v", err)
		return nil, fmt.Errorf("failed to generate API key: %w", err)
	}
	apiKey := hex.EncodeToString(apiKeyBytes)
	debug.Debug("Generated API key for agent")

	now := time.Now()

	// Use provided version or default to "unknown"
	if version == "" {
		version = "unknown"
		debug.Debug("No version provided, defaulting to 'unknown'")
	}

	// Seed-only storage config (WS9): the agent may declare an initial storage
	// tier + mount path at registration. Clamp it here so a bad combination
	// never blocks registration or violates the storage_tier CHECK constraint;
	// the admin UI is authoritative afterwards.
	tier, mountPath := normalizeAgentStorageTier(storageTier, networkShareMountPath)
	if tier != models.StorageTierFullCache {
		debug.Info("Agent registering with seeded storage tier: %s (mount=%s)", tier, mountPath)
	}

	// Create new agent
	agent := &models.Agent{
		Name:          name,
		Status:        models.AgentStatusPending,
		CreatedByID:   voucher.CreatedByID,
		OwnerID:       &voucher.CreatedByID, // Set owner to creator initially
		CreatedAt:     now,
		UpdatedAt:     now,
		LastHeartbeat: now,     // Initialize heartbeat timestamp
		Version:       version, // Use provided version
		APIKey: sql.NullString{
			String: apiKey,
			Valid:  true,
		},
		APIKeyCreatedAt: sql.NullTime{
			Time:  now,
			Valid: true,
		},
		StorageTier:           tier,
		NetworkShareMountPath: mountPath,
		// Ephemeral provenance comes from the agent's own run mode (KH_EPHEMERAL),
		// NOT the voucher: stable DaemonSet agents share a continuous voucher but
		// must never be reaped. Only a self-declared ephemeral agent is reapable.
		Ephemeral: ephemeral,
	}

	// Cloud identity is read off the VOUCHER, never off anything the agent
	// reports about itself. Non-nil pins the agent to one job, exempts it from
	// max_agents and exempts it from the offline monitor — three privileges an
	// agent that could name its own instance would be granting itself. Nil for
	// every ordinary registration, which leaves the on-prem path unchanged.
	agent.CloudInstanceID = voucher.CloudInstanceID

	// Create agent record
	if err := s.agentRepo.Create(ctx, agent); err != nil {
		debug.Error("Failed to create agent: %v", err)
		return nil, fmt.Errorf("failed to create agent: %w", err)
	}
	debug.Info("Successfully created agent with ID: %d and version: %s", agent.ID, agent.Version)

	// Mark claim code as used if it's a single-use code
	if !voucher.IsContinuous {
		if err := s.MarkClaimCodeUsed(ctx, claimCode, agent.ID); err != nil {
			debug.Warning("Failed to mark claim code as used: %v", err)
			// Continue anyway as the agent is already created
		}
	}

	return agent, nil
}

// MarkClaimCodeUsed marks a claim code as used by an agent after successful connection
func (s *AgentService) MarkClaimCodeUsed(ctx context.Context, claimCode string, agentID int) error {
	// Normalize claim code
	normalizedCode := strings.ToUpper(strings.ReplaceAll(claimCode, "-", ""))

	// Get voucher
	voucher, err := s.voucherRepo.GetByCode(ctx, normalizedCode)
	if err != nil {
		return fmt.Errorf("invalid claim code")
	}

	// Only mark as used if it's a single-use code
	if !voucher.IsContinuous {
		if err := s.voucherRepo.UseByAgent(ctx, normalizedCode, agentID); err != nil {
			debug.Error("failed to mark voucher as used: %v", err)
			return fmt.Errorf("failed to mark voucher as used: %v", err)
		}
		// Deactivate single-use vouchers after use
		if err := s.voucherRepo.Deactivate(ctx, normalizedCode); err != nil {
			debug.Error("failed to deactivate voucher: %v", err)
			return fmt.Errorf("failed to deactivate voucher: %v", err)
		}
		debug.Info("Successfully marked single-use claim code as used for agent %d", agentID)
	}

	return nil
}

// CreateDownloadToken generates a temporary token for certificate download
func (s *AgentService) CreateDownloadToken(ctx context.Context, agentID int) (string, error) {
	s.tokenMutex.Lock()
	defer s.tokenMutex.Unlock()

	// Generate token
	token := uuid.New().String()

	// Store token with expiration
	s.tokens[token] = downloadToken{
		AgentID:   agentID,
		ExpiresAt: time.Now().Add(5 * time.Minute),
	}

	return token, nil
}

// ValidateDownloadToken validates a download token and returns the associated agent ID
func (s *AgentService) ValidateDownloadToken(ctx context.Context, token string) (int, error) {
	s.tokenMutex.RLock()
	defer s.tokenMutex.RUnlock()

	dt, exists := s.tokens[token]
	if !exists {
		return 0, fmt.Errorf("invalid download token")
	}

	if time.Now().After(dt.ExpiresAt) {
		delete(s.tokens, token)
		return 0, fmt.Errorf("download token expired")
	}

	return dt.AgentID, nil
}

// InvalidateDownloadToken invalidates a download token
func (s *AgentService) InvalidateDownloadToken(ctx context.Context, token string) error {
	s.tokenMutex.Lock()
	defer s.tokenMutex.Unlock()

	delete(s.tokens, token)
	return nil
}

// GetAgent retrieves a single agent by ID
func (s *AgentService) GetAgent(ctx context.Context, id int) (*models.Agent, error) {
	debug.Info("Getting agent: %d", id)
	return s.agentRepo.GetByID(ctx, id)
}

// ListAgents retrieves all agents with optional filters
func (s *AgentService) ListAgents(ctx context.Context, filters map[string]interface{}) ([]models.Agent, error) {
	debug.Info("Listing agents with filters: %v", filters)
	return s.agentRepo.List(ctx, filters)
}

// GetAgentsByOwner retrieves agents owned by a specific user
func (s *AgentService) GetAgentsByOwner(ctx context.Context, ownerID uuid.UUID) ([]models.Agent, error) {
	debug.Info("Listing agents for owner: %s", ownerID)
	return s.agentRepo.GetByOwnerID(ctx, ownerID)
}

// DeleteAgent deletes an agent by ID
func (s *AgentService) DeleteAgent(ctx context.Context, id int) error {
	debug.Info("Deleting agent: %d", id)
	return s.agentRepo.Delete(ctx, id)
}

// HandleAgentConnection handles the WebSocket connection for an agent
func (s *AgentService) HandleAgentConnection(ctx context.Context, conn *websocket.Conn, agent *models.Agent) error {
	debug.Info("Agent %d connected via WebSocket", agent.ID)

	// Update agent status to connected
	now := time.Now()
	agent.Status = models.AgentStatusActive
	agent.LastSeen = now
	agent.APIKeyLastUsed = sql.NullTime{
		Time:  now,
		Valid: true,
	}
	if err := s.agentRepo.Update(ctx, agent); err != nil {
		debug.Error("failed to update agent status: %v", err)
		return fmt.Errorf("failed to update agent status: %v", err)
	}

	// Set up connection handling
	done := make(chan struct{})
	errChan := make(chan error)

	// Start heartbeat handler
	go s.handleHeartbeat(ctx, agent.ID, done, errChan)

	// Start metrics handler
	go s.handleMetrics(ctx, conn, agent.ID, done, errChan)

	// Wait for error or context cancellation
	select {
	case <-ctx.Done():
		close(done)
		return ctx.Err()
	case err := <-errChan:
		close(done)
		return err
	}
}

// handleHeartbeat processes agent heartbeat
func (s *AgentService) handleHeartbeat(ctx context.Context, agentID int, done chan struct{}, errChan chan error) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			if err := s.agentRepo.UpdateHeartbeat(ctx, agentID); err != nil {
				debug.Error("failed to update heartbeat: %v", err)
				errChan <- err
				return
			}
		}
	}
}

// handleMetrics processes agent metrics
func (s *AgentService) handleMetrics(ctx context.Context, conn *websocket.Conn, agentID int, done chan struct{}, errChan chan error) {
	for {
		select {
		case <-done:
			return
		default:
			var metrics models.AgentMetrics
			if err := conn.ReadJSON(&metrics); err != nil {
				if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) {
					debug.Error("websocket error: %v", err)
					errChan <- err
				}
				return
			}

			metrics.AgentID = agentID
			metrics.Timestamp = time.Now()

			if err := s.agentRepo.SaveMetrics(ctx, &metrics); err != nil {
				debug.Error("failed to save metrics: %v", err)
				errChan <- err
				return
			}
		}
	}
}

// UpdateAgentStatus updates an agent's status and last error
func (s *AgentService) UpdateAgentStatus(ctx context.Context, id int, status string, lastError *string) error {
	return s.agentRepo.UpdateStatus(ctx, id, status, lastError)
}

// UpdateAgentStatusUnlessUpdating updates status only when the agent is not
// mid auto-update, so a stale "active" report can't clobber the 'updating'
// marker. Used by the heartbeat / periodic agent_status handlers.
func (s *AgentService) UpdateAgentStatusUnlessUpdating(ctx context.Context, id int, status string, lastError *string) error {
	return s.agentRepo.UpdateStatusUnlessUpdating(ctx, id, status, lastError)
}

// ResetAgentUpdateState clears an agent's auto-update error/attempt counters and
// re-queues it for update (admin manual recovery after the give-up threshold).
func (s *AgentService) ResetAgentUpdateState(ctx context.Context, id int) error {
	return s.agentRepo.ResetUpdateState(ctx, id, true)
}

// UpdateAgentVersion updates an agent's version
func (s *AgentService) UpdateAgentVersion(ctx context.Context, id int, version string) error {
	// Don't update if version is empty
	if version == "" {
		debug.Debug("Skipping version update for agent %d - empty version", id)
		return nil
	}

	debug.Debug("Updating agent %d version to %s", id, version)
	return s.agentRepo.UpdateVersion(ctx, id, version)
}

// UpdateAgentMetadata updates an agent's metadata
func (s *AgentService) UpdateAgentMetadata(ctx context.Context, id int, metadata map[string]string) error {
	return s.agentRepo.UpdateMetadata(ctx, id, metadata)
}

// SetDisconnectGrace sets or clears the disconnect_grace_expires_at
// timestamp on an agent. The scheduler-v2 sweeper reads this column to
// decide when a hard-disconnected agent's tasks should be evicted.
//
// Pass a non-nil expiresAt (typically NOW() + network_grace_seconds) when
// the agent's WebSocket disconnects. Pass nil to clear on reconnect.
// Additive to the existing legacy disconnect handling.
func (s *AgentService) SetDisconnectGrace(ctx context.Context, id int, expiresAt *time.Time) error {
	return s.agentRepo.SetDisconnectGrace(ctx, id, expiresAt)
}

// UpdateAgentSyncStatus updates the sync status for an agent
func (s *AgentService) UpdateAgentSyncStatus(ctx context.Context, id int, status string, errorMsg string) error {
	debug.Debug("Updating agent %d sync status to %s", id, status)

	agent, err := s.agentRepo.GetByID(ctx, id)
	if err != nil {
		return fmt.Errorf("failed to get agent: %w", err)
	}

	agent.SyncStatus = status
	if errorMsg != "" {
		agent.SyncError = sql.NullString{String: errorMsg, Valid: true}
	} else {
		agent.SyncError = sql.NullString{Valid: false}
	}

	// Update timestamps based on status
	now := time.Now()
	if status == models.AgentSyncStatusInProgress {
		agent.SyncStartedAt = sql.NullTime{Time: now, Valid: true}
		agent.SyncCompletedAt = sql.NullTime{Valid: false}
	} else if status == models.AgentSyncStatusCompleted {
		agent.SyncCompletedAt = sql.NullTime{Time: now, Valid: true}
	}

	return s.agentRepo.Update(ctx, agent)
}

// UpdateLastSeen updates the last seen timestamp for an agent
func (s *AgentService) UpdateLastSeen(agentID int) error {
	now := time.Now()
	agent, err := s.agentRepo.GetByID(context.Background(), agentID)
	if err != nil {
		return fmt.Errorf("failed to get agent: %w", err)
	}

	agent.LastSeen = now
	agent.APIKeyLastUsed = sql.NullTime{
		Time:  now,
		Valid: true,
	}

	if err := s.agentRepo.Update(context.Background(), agent); err != nil {
		return fmt.Errorf("failed to update agent: %w", err)
	}

	return nil
}

// UpdateHardwareInfo updates the hardware info for an agent
func (s *AgentService) UpdateHardwareInfo(agentID int, hardwareInfo *models.Hardware, osInfo json.RawMessage) error {
	debug.Info("Updating hardware info for agent: %d", agentID)
	agent, err := s.agentRepo.GetByID(context.Background(), agentID)
	if err != nil {
		return fmt.Errorf("failed to get agent: %w", err)
	}

	// Update hardware info
	agent.Hardware = *hardwareInfo
	agent.OSInfo = osInfo
	agent.UpdatedAt = time.Now()

	// Update the agent in the database
	if err := s.agentRepo.Update(context.Background(), agent); err != nil {
		return fmt.Errorf("failed to update agent hardware: %w", err)
	}

	debug.Info("Successfully updated hardware info for agent: %d", agentID)
	return nil
}

// GetByID retrieves an agent by ID
func (s *AgentService) GetByID(ctx context.Context, id int) (*models.Agent, error) {
	return s.agentRepo.GetByID(ctx, id)
}

// Delete deletes an agent
func (s *AgentService) Delete(ctx context.Context, id int) error {
	return s.agentRepo.Delete(ctx, id)
}

// ProcessHeartbeat processes a heartbeat update for an agent
func (s *AgentService) ProcessHeartbeat(ctx context.Context, agentID int) error {
	return s.agentRepo.UpdateHeartbeat(ctx, agentID)
}

// ProcessMetrics processes metrics for an agent
func (s *AgentService) ProcessMetrics(ctx context.Context, agentID int, metrics *models.AgentMetrics) error {
	now := time.Now()
	metrics.Timestamp = now

	// Update agent's last seen time
	agent, err := s.agentRepo.GetByID(ctx, agentID)
	if err != nil {
		return fmt.Errorf("failed to get agent: %w", err)
	}

	agent.LastSeen = now
	agent.APIKeyLastUsed = sql.NullTime{
		Time:  now,
		Valid: true,
	}

	if err := s.agentRepo.Update(ctx, agent); err != nil {
		return fmt.Errorf("failed to update agent: %w", err)
	}

	// Save metrics
	if err := s.agentRepo.SaveMetrics(ctx, metrics); err != nil {
		return fmt.Errorf("failed to save metrics: %w", err)
	}

	return nil
}

// Update updates an agent's information
func (s *AgentService) Update(ctx context.Context, agent *models.Agent) error {
	agent.UpdatedAt = time.Now()
	return s.agentRepo.Update(ctx, agent)
}

// ValidateAgentAPIKey validates an agent's API key and returns the agent ID if valid
func (s *AgentService) ValidateAgentAPIKey(ctx context.Context, apiKey string) (int, error) {
	agent, err := s.agentRepo.GetByAPIKey(ctx, apiKey)
	if err != nil {
		return 0, fmt.Errorf("invalid API key")
	}

	// Update last used timestamp (use specialized method to avoid sync_status errors)
	now := time.Now()
	if err := s.agentRepo.UpdateAPIKeyLastUsedByID(ctx, agent.ID, now); err != nil {
		debug.Error("failed to update API key last used: %v", err)
		// Continue anyway as this is not critical
	}

	return agent.ID, nil
}

// GetByAPIKey retrieves an agent by their API key
func (s *AgentService) GetByAPIKey(ctx context.Context, apiKey string) (*models.Agent, error) {
	agent, err := s.agentRepo.GetByAPIKey(ctx, apiKey)
	if err != nil {
		return nil, fmt.Errorf("failed to get agent by API key: %w", err)
	}

	// Update last used timestamp (use specialized method to avoid sync_status errors)
	now := time.Now()
	if err := s.agentRepo.UpdateAPIKeyLastUsedByID(ctx, agent.ID, now); err != nil {
		debug.Error("failed to update API key last used: %v", err)
		// Continue anyway as this is not critical
	}

	// Update the agent object for the caller
	agent.APIKeyLastUsed = sql.NullTime{
		Time:  now,
		Valid: true,
	}

	return agent, nil
}

// UpdateHeartbeat updates the last heartbeat timestamp for an agent
func (s *AgentService) UpdateHeartbeat(ctx context.Context, agentID int) error {
	debug.Info("Updating heartbeat for agent: %d", agentID)

	// First check if the agent has a zero timestamp and fix it
	agent, err := s.agentRepo.GetByID(ctx, agentID)
	if err != nil {
		return fmt.Errorf("failed to get agent: %w", err)
	}

	// Check for zero timestamp (0001-01-01)
	if agent.LastHeartbeat.Year() < 2000 {
		debug.Info("Agent %d has zero/invalid heartbeat timestamp, fixing it", agentID)
		// Use the repository's UpdateHeartbeat which sets CURRENT_TIMESTAMP
	}

	if err := s.agentRepo.UpdateHeartbeat(ctx, agentID); err != nil {
		return fmt.Errorf("failed to update agent heartbeat: %w", err)
	}

	debug.Info("Successfully updated heartbeat for agent: %d", agentID)
	return nil
}

// GetFiles retrieves files of specified types and category from the database
func (s *AgentService) GetFiles(ctx context.Context, fileTypes []string, category string) ([]repository.FileInfo, error) {
	debug.Info("Getting files of types %v, category %s", fileTypes, category)
	return s.fileRepo.GetFiles(ctx, fileTypes, category)
}

// GetDB returns the database connection from the repository
func (s *AgentService) GetDB() *sql.DB {
	return s.agentRepo.GetDB()
}

// UpdateAgentDevices updates the devices for an agent (DEPRECATED - use UpdateAgentPhysicalDevices)
func (s *AgentService) UpdateAgentDevices(agentID int, devices []models.Device) error {
	debug.Info("Updating devices for agent %d with %d devices", agentID, len(devices))
	return s.deviceRepo.UpsertDevices(agentID, devices)
}

// UpdateAgentPhysicalDevices updates the physical devices for an agent
func (s *AgentService) UpdateAgentPhysicalDevices(agentID int, devices []models.PhysicalDevice) error {
	debug.Info("Updating physical devices for agent %d with %d devices", agentID, len(devices))
	return s.deviceRepo.UpsertPhysicalDevices(agentID, devices)
}

// GetAgentDevices retrieves all devices for an agent
func (s *AgentService) GetAgentDevices(agentID int) ([]models.AgentDevice, error) {
	return s.deviceRepo.GetByAgentID(agentID)
}

// UpdateDeviceStatus updates the enabled status of a device
func (s *AgentService) UpdateDeviceStatus(agentID int, deviceID int, enabled bool) error {
	debug.Info("Updating device %d for agent %d to enabled=%v", deviceID, agentID, enabled)
	return s.deviceRepo.UpdateDeviceStatus(agentID, deviceID, enabled)
}

// UpdateDeviceRuntime updates the selected runtime for a device
func (s *AgentService) UpdateDeviceRuntime(agentID int, deviceID int, runtime string) error {
	debug.Info("Updating device %d for agent %d to runtime=%s", deviceID, agentID, runtime)
	return s.deviceRepo.UpdateDeviceRuntime(agentID, deviceID, runtime)
}

// UpdateDeviceDetectionStatus updates the device detection status for an agent
func (s *AgentService) UpdateDeviceDetectionStatus(agentID int, status string, errorMsg *string) error {
	debug.Info("Updating device detection status for agent %d to %s", agentID, status)
	return s.deviceRepo.UpdateAgentDeviceDetectionStatus(agentID, status, errorMsg)
}

// GetEnabledDevices retrieves only enabled devices for an agent
func (s *AgentService) GetEnabledDevices(agentID int) ([]models.AgentDevice, error) {
	return s.deviceRepo.GetEnabledDevicesByAgentID(agentID)
}

// GetAgentDeviceMetrics retrieves device metrics for an agent
func (s *AgentService) GetAgentDeviceMetrics(ctx context.Context, agentID int, timeRange string, metricsParam string) (map[string]interface{}, error) {
	// Parse time range
	var duration time.Duration
	switch timeRange {
	case "10m":
		duration = 10 * time.Minute
	case "20m":
		duration = 20 * time.Minute
	case "1h":
		duration = 1 * time.Hour
	case "5h":
		duration = 5 * time.Hour
	case "24h":
		duration = 24 * time.Hour
	default:
		duration = 10 * time.Minute
	}

	endTime := time.Now()
	startTime := endTime.Add(-duration)

	// Parse metrics types
	metricTypeMap := map[string]models.MetricType{
		"temperature": models.MetricTypeTemperature,
		"utilization": models.MetricTypeUtilization,
		"fanspeed":    models.MetricTypePowerUsage, // Using power_usage as placeholder for fan speed
		"hashrate":    models.MetricTypeHashRate,
	}

	var requestedMetrics []models.MetricType
	for _, metric := range strings.Split(metricsParam, ",") {
		metric = strings.TrimSpace(metric)
		if metricType, ok := metricTypeMap[metric]; ok {
			requestedMetrics = append(requestedMetrics, metricType)
		}
	}

	// Get benchmark repository for metrics
	// Create a db.DB wrapper from the agent repository's database
	dbWrapper := &db.DB{DB: s.agentRepo.GetDB()}
	benchmarkRepo := repository.NewBenchmarkRepository(dbWrapper)

	// Fetch metrics from database
	metrics, err := benchmarkRepo.GetAgentDeviceMetrics(ctx, agentID, requestedMetrics, startTime, endTime)
	if err != nil {
		return nil, fmt.Errorf("failed to get device metrics: %w", err)
	}

	// Transform metrics for frontend consumption
	// Group by device and metric type
	deviceMetrics := make(map[int]map[string][]map[string]interface{})
	deviceNames := make(map[int]string)

	for _, metric := range metrics {
		if metric.DeviceID == nil {
			continue
		}

		deviceID := *metric.DeviceID
		if metric.DeviceName != nil {
			deviceNames[deviceID] = *metric.DeviceName
		}

		if _, ok := deviceMetrics[deviceID]; !ok {
			deviceMetrics[deviceID] = make(map[string][]map[string]interface{})
		}

		// Map metric type to frontend name
		var metricName string
		switch metric.MetricType {
		case models.MetricTypeTemperature:
			metricName = "temperature"
		case models.MetricTypeUtilization:
			metricName = "utilization"
		case models.MetricTypePowerUsage:
			metricName = "fanspeed"
		case models.MetricTypeHashRate:
			metricName = "hashrate"
		}

		dataPoint := map[string]interface{}{
			"timestamp": metric.Timestamp.Unix() * 1000, // Convert to milliseconds for JavaScript
			"value":     metric.Value,
		}

		deviceMetrics[deviceID][metricName] = append(deviceMetrics[deviceID][metricName], dataPoint)
	}

	// Build response structure
	response := map[string]interface{}{
		"timeRange": timeRange,
		"startTime": startTime.Unix() * 1000,
		"endTime":   endTime.Unix() * 1000,
		"devices":   []map[string]interface{}{},
	}

	// Convert to array format for frontend
	for deviceID, metrics := range deviceMetrics {
		deviceData := map[string]interface{}{
			"deviceId":   deviceID,
			"deviceName": deviceNames[deviceID],
			"metrics":    metrics,
		}
		response["devices"] = append(response["devices"].([]map[string]interface{}), deviceData)
	}

	return response, nil
}

// HasEnabledDevices checks if an agent has at least one enabled device
func (s *AgentService) HasEnabledDevices(agentID int) (bool, error) {
	return s.deviceRepo.HasEnabledDevices(agentID)
}

// UpdateAgent updates agent settings including owner and extra parameters
// storageTier and networkShareMountPath are pointers so a partial settings PUT
// (e.g. an enable toggle that omits them) PRESERVES the current values instead
// of resetting the tier to full_cache. nil = keep existing.
// johnBinaryVersion follows the same rule: nil keeps the stored John pattern
// (a request that omits it never touches it); an explicit empty string means
// "default", exactly like binaryVersion.
func (s *AgentService) UpdateAgent(ctx context.Context, agentID int, isEnabled bool, ownerID *string, extraParameters string, binaryVersion string, johnBinaryVersion *string, storageTier *string, networkShareMountPath *string) error {
	// First check if agent exists; capture prior IsEnabled so a false→true
	// transition can reset the benchmark health counters. Without this
	// reset, manually re-enabling an auto-quarantined agent leaves its
	// streak/distinct counters in place, so the very next failure re-trips
	// the quarantine threshold instantly.
	existing, err := s.agentRepo.GetByID(ctx, agentID)
	if err != nil {
		return err
	}
	wasDisabled := !existing.IsEnabled

	// Default to "default" if empty
	if binaryVersion == "" {
		binaryVersion = "default"
	}

	// John pattern: preserve the stored value when omitted; same "empty means
	// default" validation as the hashcat pattern when given.
	johnVersion := existing.JohnBinaryVersion
	if johnBinaryVersion != nil {
		johnVersion = *johnBinaryVersion
	}
	if johnVersion == "" {
		johnVersion = "default"
	}

	// Resolve tier + mount path, preserving the current values when the caller
	// omitted them (nil). An empty explicit tier normalizes to full_cache.
	tier := existing.StorageTier
	if storageTier != nil {
		tier = *storageTier
	}
	if tier == "" {
		tier = models.StorageTierFullCache
	}
	switch tier {
	case models.StorageTierFullCache, models.StorageTierOnDemand, models.StorageTierNetworkDirect:
	default:
		return fmt.Errorf("%w: invalid storage_tier %q", ErrInvalidAgentSettings, tier)
	}
	mountPath := existing.NetworkShareMountPath
	if networkShareMountPath != nil {
		mountPath = *networkShareMountPath
	}
	// A network_direct agent must have a mount path to read the share from.
	if tier == models.StorageTierNetworkDirect && mountPath == "" {
		return fmt.Errorf("%w: network_direct tier requires a network share mount path", ErrInvalidAgentSettings)
	}

	// Update agent in database
	if err := s.agentRepo.UpdateAgentSettings(ctx, agentID, isEnabled, ownerID, extraParameters, binaryVersion, johnVersion, tier, mountPath); err != nil {
		return err
	}

	// Reset benchmark health on manual re-enable. Best-effort: the update
	// itself already succeeded — failure to reset is a courtesy log only.
	// Inline-create the benchmark repo (matches the pattern at line 765).
	if wasDisabled && isEnabled {
		dbWrapper := &db.DB{DB: s.agentRepo.GetDB()}
		benchmarkRepo := repository.NewBenchmarkRepository(dbWrapper)
		if rErr := benchmarkRepo.ResetAgentBenchmarkHealth(ctx, agentID); rErr != nil {
			debug.Warning("ResetAgentBenchmarkHealth after manual re-enable (agent=%d): %v", agentID, rErr)
		}
	}

	// Force the scheduler compat cache to re-evaluate this agent now. The
	// binary_version may have changed, and without this the change wouldn't
	// affect scheduling until the next periodic re-warm (≤30s), during which
	// the agent could be dispatched to (or wrongly withheld from) a job under
	// the stale version. Best-effort: a nil invalidator just defers to the
	// periodic re-warm.
	if s.compatInvalidator != nil {
		s.compatInvalidator(ctx, agentID)
	}

	return nil
}

// UpdateAgentOSInfo updates an agent's OS information
func (s *AgentService) UpdateAgentOSInfo(ctx context.Context, agentID int, osInfo map[string]interface{}) error {
	return s.agentRepo.UpdateOSInfo(ctx, agentID, osInfo)
}

// UpdateAgentCapabilities persists the engine capability set an agent
// advertised in its status payload. Thin pass-through, same shape as
// UpdateAgentOSInfo.
func (s *AgentService) UpdateAgentCapabilities(ctx context.Context, agentID int, caps []string) error {
	return s.agentRepo.UpdateAgentCapabilities(ctx, agentID, caps)
}

// UpdateAgentJohnCapabilities persists the John build version + supported
// formats an agent probed and reported in its status payload. Thin pass-through,
// same shape as UpdateAgentCapabilities. Display only — nothing gates scheduling
// on these. An empty version is stored as SQL NULL and a nil/empty formats slice
// as an empty JSON array by the repository.
func (s *AgentService) UpdateAgentJohnCapabilities(ctx context.Context, agentID int, version string, formats []string) error {
	return s.agentRepo.UpdateAgentJohnCapabilities(ctx, agentID, version, formats)
}

// GetUserAgentsWithTasks retrieves agents owned by a user along with their current task information
func (s *AgentService) GetUserAgentsWithTasks(ctx context.Context, userID string) ([]models.AgentWithTask, error) {
	debug.Info("Getting agents with tasks for user: %s", userID)

	// Parse user ID
	userUUID, err := uuid.Parse(userID)
	if err != nil {
		return nil, fmt.Errorf("invalid user ID: %w", err)
	}

	// Get agents owned by the user
	agents, err := s.agentRepo.GetByOwnerID(ctx, userUUID)
	if err != nil {
		return nil, fmt.Errorf("failed to get user agents: %w", err)
	}

	// Create result slice
	result := make([]models.AgentWithTask, 0, len(agents))

	// For each agent, get their current active task
	for _, agent := range agents {
		agentWithTask := models.AgentWithTask{
			Agent: agent,
		}

		// Get active tasks for this agent
		activeTasks, err := s.jobTaskRepo.GetActiveTasksByAgent(ctx, agent.ID)
		if err != nil {
			debug.Warning("Failed to get active tasks for agent %d: %v", agent.ID, err)
			// Continue with nil task
		} else if len(activeTasks) > 0 {
			// Take the first active task (should typically be only one)
			task := activeTasks[0]
			agentWithTask.CurrentTask = &task

			// Get job execution details for the task
			jobExecution, err := s.jobExecutionRepo.GetByID(ctx, task.JobExecutionID)
			if err != nil {
				debug.Warning("Failed to get job execution for task %s: %v", task.ID, err)
			} else {
				agentWithTask.JobExecution = jobExecution
			}
		}

		result = append(result, agentWithTask)
	}

	return result, nil
}

// ClearAgentBusyStatus manually clears the busy_status metadata for an agent
// This validates that the agent isn't actually running a task before clearing
func (s *AgentService) ClearAgentBusyStatus(ctx context.Context, agentID int) error {
	// Get the agent
	agent, err := s.agentRepo.GetByID(ctx, agentID)
	if err != nil {
		return fmt.Errorf("failed to get agent: %w", err)
	}

	// Check if agent has metadata
	if agent.Metadata == nil {
		return fmt.Errorf("agent has no metadata")
	}

	// Check if agent is marked as busy
	if agent.Metadata["busy_status"] != "true" {
		return fmt.Errorf("agent is not marked as busy")
	}

	// Validate that the agent doesn't have an active task
	activeTasks, err := s.jobTaskRepo.GetActiveTasksByAgent(ctx, agentID)
	if err != nil {
		return fmt.Errorf("failed to check active tasks: %w", err)
	}

	if len(activeTasks) > 0 {
		return fmt.Errorf("agent has %d active tasks, cannot clear busy status", len(activeTasks))
	}

	// Clear the busy status
	agent.Metadata["busy_status"] = "false"
	delete(agent.Metadata, "current_task_id")
	delete(agent.Metadata, "current_job_id")

	// Update metadata using specialized method to avoid sync_status errors
	if err := s.agentRepo.UpdateMetadata(ctx, agentID, agent.Metadata); err != nil {
		return fmt.Errorf("failed to update agent metadata: %w", err)
	}

	debug.Info("Manually cleared busy status for agent %d", agentID)
	return nil
}

// SetDisconnectFunc wires the WS-sever callback used on revoke. Safe to leave
// unset (revoke still invalidates credentials; the agent just isn't force-closed).
func (s *AgentService) SetDisconnectFunc(fn func(agentID int)) {
	s.disconnectFn = fn
}

// ReloadRevocations seeds the in-memory revocation cache from the database.
// Call once at startup, before the mTLS listener accepts connections.
func (s *AgentService) ReloadRevocations(ctx context.Context) error {
	ids, err := s.agentRepo.LoadRevokedAgentIDs(ctx)
	if err != nil {
		return err
	}
	serials, err := s.agentRepo.LoadRevokedCertSerials(ctx)
	if err != nil {
		return err
	}
	s.revocationMu.Lock()
	defer s.revocationMu.Unlock()
	s.revokedAgentIDs = make(map[int]bool, len(ids))
	for _, id := range ids {
		s.revokedAgentIDs[id] = true
	}
	s.revokedSerials = make(map[string]bool, len(serials))
	for _, sn := range serials {
		s.revokedSerials[sn] = true
	}
	return nil
}

// IsAgentRevoked reports whether an agent ID is revoked (cache-backed).
func (s *AgentService) IsAgentRevoked(agentID int) bool {
	s.revocationMu.RLock()
	defer s.revocationMu.RUnlock()
	return s.revokedAgentIDs[agentID]
}

// IsSerialRevoked reports whether a certificate serial is revoked (cache-backed).
func (s *AgentService) IsSerialRevoked(serial string) bool {
	s.revocationMu.RLock()
	defer s.revocationMu.RUnlock()
	return s.revokedSerials[serial]
}

// SetClientCertSerial records the serial of the per-agent mTLS cert issued to an agent.
func (s *AgentService) SetClientCertSerial(ctx context.Context, id int, serial string) error {
	return s.agentRepo.SetClientCertSerial(ctx, id, serial)
}

// RevokeAgent hard-kills an agent: invalidates its credentials (API key via the
// is_revoked gate, cert via the revocation list), updates the revocation cache,
// severs any live WebSocket, and drops it from scheduler compatibility. History
// is retained. Disable is a separate, softer state and is not affected.
func (s *AgentService) RevokeAgent(ctx context.Context, id int, revokedBy uuid.UUID) error {
	serial, revoked, err := s.agentRepo.RevokeAgent(ctx, id, revokedBy)
	if err != nil {
		return err
	}
	if !revoked {
		return nil // already revoked
	}

	s.revocationMu.Lock()
	if s.revokedAgentIDs == nil {
		s.revokedAgentIDs = make(map[int]bool)
	}
	s.revokedAgentIDs[id] = true
	if serial != "" {
		if s.revokedSerials == nil {
			s.revokedSerials = make(map[string]bool)
		}
		s.revokedSerials[serial] = true
	}
	s.revocationMu.Unlock()

	if s.disconnectFn != nil {
		s.disconnectFn(id)
	}
	if s.compatInvalidator != nil {
		s.compatInvalidator(ctx, id)
	}
	return nil
}

// ListRevokedAgents returns revoked agents for the Revoked tab.
func (s *AgentService) ListRevokedAgents(ctx context.Context) ([]models.RevokedAgent, error) {
	return s.agentRepo.ListRevoked(ctx)
}
