package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/binary"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/middleware"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/rule"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/services"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/wordlist"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

// UserJobsHandler handles job-related requests from users
type UserJobsHandler struct {
	jobExecRepo           *repository.JobExecutionRepository
	jobTaskRepo           *repository.JobTaskRepository
	jobIncrementLayerRepo *repository.JobIncrementLayerRepository
	presetJobRepo         repository.PresetJobRepository
	hashlistRepo          *repository.HashListRepository
	clientRepo            *repository.ClientRepository
	workflowRepo          repository.JobWorkflowRepository
	hashTypeRepo          *repository.HashTypeRepository
	wordlistStore         *wordlist.Store
	wordlistManager       wordlist.Manager
	ruleStore             *rule.Store
	binaryStore           binary.Store
	jobExecutionService   *services.JobExecutionService
	systemSettingsRepo    *repository.SystemSettingsRepository
	assocWordlistRepo     *repository.AssociationWordlistRepository
	clientPotfileRepo     *repository.ClientPotfileRepository
	clientWordlistManager *services.ClientWordlistManager
	teamService           *services.TeamService
	charsetRepo           repository.CustomCharsetRepository
	benchmarkRepo         *repository.BenchmarkRepository
	loopbackService       *services.LoopbackService
	wsHandler             WSHandler
	// diagnostics surfaces scheduling/provisioning reasons on the job detail
	// page. Optional: nil simply omits them.
	diagnostics *services.DiagnosticsService
}

// SetDiagnostics wires the buffered diagnostics store so the job detail page
// can explain why a job is not being provisioned for. Without it a cloud-only
// operator has no in-product signal at all — the per-agent diagnostics path
// cannot help, because it iterates agents and there are none.
func (h *UserJobsHandler) SetDiagnostics(d *services.DiagnosticsService) {
	h.diagnostics = d
}

// WSHandler interface for WebSocket operations
type WSHandler interface {
	SendMessage(agentID int, msg interface{}) error
}

/*
 * jobDiagnostics reads the active "why is nothing happening" reasons for a job.
 *
 * Read through the service rather than the repository so pending in-memory
 * records are force-flushed first: the autoscaler runs once a minute and
 * buffers, so a straight database read would routinely miss the very refusal
 * the operator has just opened the page to understand.
 *
 * Never fails the request. A job detail page that 500s because a diagnostic
 * could not be read is strictly worse than one without the explanation.
 */
func (h *UserJobsHandler) jobDiagnostics(ctx context.Context, jobID uuid.UUID) []models.SchedulingDiagnostic {
	if h.diagnostics == nil {
		return nil
	}
	diags, err := h.diagnostics.ListActiveByScope(ctx, models.DiagScopeJob, jobID.String())
	if err != nil {
		debug.Warning("job detail: could not read diagnostics for job %s: %v", jobID, err)
		return nil
	}
	return diags
}

// SetWSHandler sets the WebSocket handler after creation
func (h *UserJobsHandler) SetWSHandler(wsHandler WSHandler) {
	h.wsHandler = wsHandler
}

// NewUserJobsHandler creates a new user jobs handler
func NewUserJobsHandler(
	jobExecRepo *repository.JobExecutionRepository,
	jobTaskRepo *repository.JobTaskRepository,
	jobIncrementLayerRepo *repository.JobIncrementLayerRepository,
	presetJobRepo repository.PresetJobRepository,
	hashlistRepo *repository.HashListRepository,
	clientRepo *repository.ClientRepository,
	workflowRepo repository.JobWorkflowRepository,
	hashTypeRepo *repository.HashTypeRepository,
	wordlistStore *wordlist.Store,
	wordlistManager wordlist.Manager,
	ruleStore *rule.Store,
	binaryStore binary.Store,
	jobExecutionService *services.JobExecutionService,
	systemSettingsRepo *repository.SystemSettingsRepository,
	assocWordlistRepo *repository.AssociationWordlistRepository,
	clientPotfileRepo *repository.ClientPotfileRepository,
	clientWordlistManager *services.ClientWordlistManager,
	teamService *services.TeamService,
	charsetRepo repository.CustomCharsetRepository,
	benchmarkRepo *repository.BenchmarkRepository,
	loopbackService *services.LoopbackService,
) *UserJobsHandler {
	return &UserJobsHandler{
		jobExecRepo:           jobExecRepo,
		jobTaskRepo:           jobTaskRepo,
		jobIncrementLayerRepo: jobIncrementLayerRepo,
		presetJobRepo:         presetJobRepo,
		hashlistRepo:          hashlistRepo,
		clientRepo:            clientRepo,
		workflowRepo:          workflowRepo,
		hashTypeRepo:          hashTypeRepo,
		wordlistStore:         wordlistStore,
		wordlistManager:       wordlistManager,
		ruleStore:             ruleStore,
		binaryStore:           binaryStore,
		jobExecutionService:   jobExecutionService,
		systemSettingsRepo:    systemSettingsRepo,
		assocWordlistRepo:     assocWordlistRepo,
		clientPotfileRepo:     clientPotfileRepo,
		clientWordlistManager: clientWordlistManager,
		teamService:           teamService,
		charsetRepo:           charsetRepo,
		benchmarkRepo:         benchmarkRepo,
		loopbackService:       loopbackService,
		wsHandler:             nil, // Will be set later via SetWSHandler
	}
}

// JobExecutionService exposes the embedded service. Used by adjacent route
// wiring (e.g. hashlist routes) that need access to dispatchers attached to
// the service without re-constructing it.
func (h *UserJobsHandler) JobExecutionService() *services.JobExecutionService {
	return h.jobExecutionService
}

// EntityRef is a minimal {id, name} reference the UI can link to.
type EntityRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// UserRef is a minimal {id, username} reference the UI can link to.
type UserRef struct {
	ID       string `json:"id"`
	Username string `json:"username"`
}

// applyJobRefs fills the linkable references on a summary from the enriched row.
func applyJobRefs(summary *JobSummary, jw *repository.JobExecutionWithUser) {
	if jw.ClientID != nil {
		name := ""
		if jw.ClientName != nil {
			name = *jw.ClientName
		}
		summary.Client = &EntityRef{ID: jw.ClientID.String(), Name: name}
	}
	if jw.PresetJobID != nil {
		name := ""
		if jw.PresetJobName != nil {
			name = *jw.PresetJobName
		}
		summary.PresetJob = &EntityRef{ID: jw.PresetJobID.String(), Name: name}
	}
	if jw.WorkflowID != nil {
		name := ""
		if jw.WorkflowName != nil {
			name = *jw.WorkflowName
		}
		summary.Workflow = &EntityRef{ID: jw.WorkflowID.String(), Name: name}
	}
	if jw.CreatedBy != nil {
		username := ""
		if jw.CreatedByUsername != nil {
			username = *jw.CreatedByUsername
		}
		summary.CreatedBy = &UserRef{ID: jw.CreatedBy.String(), Username: username}
	}
}

// JobSummary represents a job summary for the UI
type JobSummary struct {
	ID                     string         `json:"id"`
	Name                   string         `json:"name"`
	HashlistID             int64          `json:"hashlist_id"`
	HashlistName           string         `json:"hashlist_name"`
	PresetJobName          *string        `json:"preset_job_name,omitempty"`
	Status                 string         `json:"status"`
	Priority               int            `json:"priority"`
	MaxAgents              int            `json:"max_agents"`
	DispatchedPercent      float64        `json:"dispatched_percent"`
	SearchedPercent        float64        `json:"searched_percent"`
	CrackedCount           int            `json:"cracked_count"`
	AgentCount             int            `json:"agent_count"`
	TotalSpeed             int64          `json:"total_speed"`
	CreatedAt              string         `json:"created_at"`
	UpdatedAt              string         `json:"updated_at"`
	CompletedAt            *string        `json:"completed_at,omitempty"`
	CreatedByUsername      *string        `json:"created_by_username,omitempty"`
	Client                 *EntityRef     `json:"client,omitempty"`
	PresetJob              *EntityRef     `json:"preset_job,omitempty"`
	Workflow               *EntityRef     `json:"workflow,omitempty"`
	CreatedBy              *UserRef       `json:"created_by,omitempty"`
	ErrorMessage           *string        `json:"error_message,omitempty"`
	EffectiveKeyspace      *models.BigInt `json:"effective_keyspace,omitempty"`
	MultiplicationFactor   int64          `json:"multiplication_factor,omitempty"`
	ProcessedKeyspace      *models.BigInt `json:"processed_keyspace,omitempty"`
	DispatchedKeyspace     *models.BigInt `json:"dispatched_keyspace,omitempty"`
	OverallProgressPercent float64        `json:"overall_progress_percent"`
	// Engine is the cracking engine (hashcat or john); always normalized, an
	// empty DB value reads as hashcat.
	Engine string `json:"engine"`
}

// ListJobs handles GET /api/jobs with pagination and filtering
func (h *UserJobsHandler) ListJobs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Parse query parameters
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}

	pageSize, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	if pageSize < 1 || pageSize > 100 {
		pageSize = 25
	}

	// Parse filters
	status := r.URL.Query().Get("status")
	priorityStr := r.URL.Query().Get("priority")
	search := r.URL.Query().Get("search")

	var priority *int
	if priorityStr != "" {
		p, err := strconv.Atoi(priorityStr)
		if err == nil && p >= 1 && p <= 10 {
			priority = &p
		}
	}

	// Parse archive filter
	includeArchived := r.URL.Query().Get("include_archived") == "true"

	// Create filter
	filter := repository.JobFilter{
		Status:          &status,
		Priority:        priority,
		Search:          &search,
		IncludeArchived: includeArchived,
	}
	// A comma-separated status list ("running,pending") selects several at once.
	if strings.Contains(status, ",") {
		for _, s := range strings.Split(status, ",") {
			if s = strings.TrimSpace(s); s != "" {
				filter.Statuses = append(filter.Statuses, s)
			}
		}
	}
	if v := r.URL.Query().Get("hashlist_id"); v != "" {
		if id, err := strconv.ParseInt(v, 10, 64); err == nil {
			filter.HashlistID = &id
		}
	}
	if v := r.URL.Query().Get("client_id"); v != "" {
		if id, err := uuid.Parse(v); err == nil {
			filter.ClientID = &id
		}
	}

	// Apply team filter when teams are enabled
	filter.TeamsEnabled, filter.TeamIDs = jobListTeamFilter(ctx, r)

	// Get jobs with filters and user information
	jobsWithUser, err := h.jobExecRepo.ListWithFiltersAndUser(ctx, pageSize, (page-1)*pageSize, filter)
	if err != nil {
		debug.Error("Failed to list jobs: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	// Get total count with filters
	total, err := h.jobExecRepo.GetFilteredCount(ctx, filter)
	if err != nil {
		debug.Error("Failed to get job count: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	// Get status counts (team-scoped whenever teams are enabled, so a non-admin with no
	// teams gets scoped/empty counts rather than the global tally).
	var statusCounts map[string]int
	if filter.TeamsEnabled {
		statusCounts, err = h.jobExecRepo.GetStatusCountsFiltered(ctx, filter)
	} else {
		statusCounts, err = h.jobExecRepo.GetStatusCounts(ctx)
	}
	if err != nil {
		debug.Error("Failed to get status counts: %v", err)
		// Don't fail the request, just log the error
		statusCounts = make(map[string]int)
	}

	// Convert to job summaries
	// Batch-load the page's hashlists and tasks in one query each to avoid an N+1
	// (previously two queries per job, which is why the UI poll was throttled to 5s).
	hashlistIDs := make([]int64, 0, len(jobsWithUser))
	jobIDs := make([]uuid.UUID, 0, len(jobsWithUser))
	for _, jw := range jobsWithUser {
		hashlistIDs = append(hashlistIDs, jw.JobExecution.HashlistID)
		jobIDs = append(jobIDs, jw.JobExecution.ID)
	}
	hashlistsByID, err := h.hashlistRepo.GetByIDs(ctx, hashlistIDs)
	if err != nil {
		debug.Error("Failed to batch-load hashlists: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	tasksByJob, err := h.jobTaskRepo.GetTasksByJobExecutions(ctx, jobIDs)
	if err != nil {
		debug.Error("Failed to batch-load tasks: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	summaries := make([]JobSummary, 0, len(jobsWithUser))
	for _, jobWithUser := range jobsWithUser {
		job := jobWithUser.JobExecution
		// Hashlist + tasks from the batch loads above (nil-safe: absent = skip / no tasks).
		hashlist, ok := hashlistsByID[job.HashlistID]
		if !ok {
			debug.Error("Hashlist %d not found for job %s", job.HashlistID, job.ID)
			continue
		}
		tasks := tasksByJob[job.ID]

		// Calculate metrics
		var agentCount int
		var totalSpeed int64
		var crackedCount int
		var keyspaceSearched int64
		// Note: keyspaceDispatched removed - use job.DispatchedKeyspace instead (calculated by job_progress_calculation_service)

		for _, task := range tasks {
			if task.Status == models.JobTaskStatusRunning {
				agentCount++
				if task.BenchmarkSpeed != nil {
					totalSpeed += *task.BenchmarkSpeed
				}
			}
			crackedCount += task.CrackCount
			keyspaceSearched += task.KeyspaceProcessed
		}

		// Calculate percentages using effective keyspace when available
		dispatchedPercent := 0.0
		searchedPercent := 0.0
		overallProgressPercent := 0.0

		// Use effective keyspace if available, otherwise fall back to total keyspace.
		// keyspaceForProgress is used only as a float divisor below, so reduce to int64.
		var keyspaceForProgress int64
		if job.EffectiveKeyspace != nil && job.EffectiveKeyspace.IsPositive() {
			keyspaceForProgress = job.EffectiveKeyspace.Int64()
		} else {
			keyspaceForProgress = 0
		}

		if keyspaceForProgress > 0 {
			// Use the pre-calculated dispatched_keyspace from job_progress_calculation_service
			// which correctly handles effective keyspace for keyspace-split jobs.
			searchedPercent = float64(job.ProcessedKeyspace.Int64()) / float64(keyspaceForProgress) * 100
			dispatchedPercent = float64(job.DispatchedKeyspace.Int64()) / float64(keyspaceForProgress) * 100

			// Cap percentages at 100%
			if dispatchedPercent > 100 {
				dispatchedPercent = 100
			}
			if searchedPercent > 100 {
				searchedPercent = 100
			}

			// Overall progress is the searched percentage
			overallProgressPercent = searchedPercent
		}

		// Use the backend-calculated overall progress if available and more accurate
		if job.OverallProgressPercent > 0 {
			overallProgressPercent = job.OverallProgressPercent
			// For consistency, use this for searched percentage too
			searchedPercent = overallProgressPercent
		}

		processedKeyspace := job.ProcessedKeyspace
		dispatchedKeyspace := job.DispatchedKeyspace
		summary := JobSummary{
			ID:                     job.ID.String(),
			Name:                   getJobName(job, hashlist),
			HashlistID:             job.HashlistID,
			HashlistName:           hashlist.Name,
			PresetJobName:          jobWithUser.PresetJobName,
			Status:                 string(job.Status),
			Priority:               job.Priority,
			MaxAgents:              job.MaxAgents,
			DispatchedPercent:      dispatchedPercent,
			SearchedPercent:        searchedPercent,
			CrackedCount:           crackedCount,
			AgentCount:             agentCount,
			TotalSpeed:             totalSpeed,
			CreatedAt:              job.CreatedAt.Format(time.RFC3339),
			UpdatedAt:              job.UpdatedAt.Format(time.RFC3339),
			CreatedByUsername:      jobWithUser.CreatedByUsername,
			EffectiveKeyspace:      job.EffectiveKeyspace,
			MultiplicationFactor:   job.MultiplicationFactor,
			ProcessedKeyspace:      &processedKeyspace,
			DispatchedKeyspace:     &dispatchedKeyspace,
			OverallProgressPercent: overallProgressPercent,
			Engine:                 string(models.NormalizeEngine(job.Engine)),
		}

		applyJobRefs(&summary, &jobWithUser)

		// Add completed time if present
		if job.CompletedAt != nil {
			completedAtStr := job.CompletedAt.Format(time.RFC3339)
			summary.CompletedAt = &completedAtStr
		}

		// Add error message if present
		if job.ErrorMessage != nil && *job.ErrorMessage != "" {
			summary.ErrorMessage = job.ErrorMessage
		}

		summaries = append(summaries, summary)
	}

	// Prepare response
	response := map[string]interface{}{
		"jobs": summaries,
		"pagination": map[string]interface{}{
			"page":        page,
			"page_size":   pageSize,
			"total":       total,
			"total_pages": (total + pageSize - 1) / pageSize,
		},
		"status_counts": statusCounts,
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(response); err != nil {
		debug.Error("Failed to encode response: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
	}
}

// getJobName generates a display name for a job
func getJobName(job models.JobExecution, hashlist *models.HashList) string {
	// Job name should always be set during creation now
	if job.Name != "" {
		return job.Name
	}
	// This is a fallback for legacy jobs without names
	return hashlist.Name
}

// JobNameConfig holds all data needed to generate a job name
type JobNameConfig struct {
	Client                  *models.Client
	AttackMode              models.AttackMode
	WordlistNames           []string
	RuleNames               []string
	Mask                    string
	IncrementMode           string // "off", "increment", "increment_inverse"
	HashTypeID              int
	CustomName              string
	HashlistName            string // Hashlist name, used for preset/workflow job names (#49)
	PresetJobName           string // Preset name; when set, the job is named Client-Hashlist-Preset (#49)
	AssociationWordlistName string // For association attack (mode 9)
}

// resolveWordlistName resolves a single wordlist ID — a global integer ID, a
// "client:UUID" client wordlist, or a "potfile:ID" client potfile — to its
// display name. Returns ok=false when the ID can't be resolved (bad format,
// missing row, or an unconfigured repo) so callers can choose whether to skip
// it or substitute a placeholder.
func (h *UserJobsHandler) resolveWordlistName(ctx context.Context, idStr string) (string, bool) {
	// Client-specific wordlist: "client:UUID"
	if strings.HasPrefix(idStr, "client:") {
		if h.clientWordlistManager == nil {
			return "", false
		}
		clientWordlistID, err := uuid.Parse(strings.TrimPrefix(idStr, "client:"))
		if err != nil {
			return "", false
		}
		wl, err := h.clientWordlistManager.Get(ctx, clientWordlistID)
		if err != nil || wl == nil {
			return "", false
		}
		return wl.FileName, true
	}

	// Client potfile: "potfile:ID"
	if strings.HasPrefix(idStr, "potfile:") {
		if h.clientPotfileRepo == nil {
			return "", false
		}
		potfileID, err := strconv.Atoi(strings.TrimPrefix(idStr, "potfile:"))
		if err != nil {
			return "", false
		}
		pf, err := h.clientPotfileRepo.GetByID(ctx, potfileID)
		if err != nil || pf == nil {
			return "", false
		}
		return "Client Potfile", true
	}

	// Global wordlist: numeric ID
	id, err := strconv.Atoi(idStr)
	if err != nil {
		return "", false
	}
	wl, err := h.wordlistStore.GetWordlist(ctx, id)
	if err != nil || wl == nil {
		return "", false
	}
	return wl.Name, true
}

// resolveWordlistNames converts wordlist IDs to their names, skipping any that
// can't be resolved (used for building job names, where an "Unknown" placeholder
// would be noise).
func (h *UserJobsHandler) resolveWordlistNames(ctx context.Context, wordlistIDs []string) []string {
	names := make([]string, 0, len(wordlistIDs))
	for _, idStr := range wordlistIDs {
		if name, ok := h.resolveWordlistName(ctx, idStr); ok {
			names = append(names, name)
		}
	}
	return names
}

// resolveRuleNames converts rule IDs to their names
func (h *UserJobsHandler) resolveRuleNames(ctx context.Context, ruleIDs []string) []string {
	names := make([]string, 0, len(ruleIDs))
	for _, idStr := range ruleIDs {
		id, err := strconv.Atoi(idStr)
		if err != nil {
			continue
		}
		rl, err := h.ruleStore.GetRule(ctx, id)
		if err != nil || rl == nil {
			continue
		}
		names = append(names, rl.Name)
	}
	return names
}

// generateJobName creates a job name based on the attack configuration
func generateJobName(config JobNameConfig) string {
	// User-provided custom name takes priority
	if config.CustomName != "" {
		return config.CustomName
	}

	// Preset and workflow jobs are named "Client (if present) - Hashlist - Preset" (#49),
	// keeping the previous attack-config style only for custom jobs (below).
	if config.PresetJobName != "" {
		var presetParts []string
		if config.Client != nil && config.Client.Name != "" {
			presetParts = append(presetParts, config.Client.Name)
		}
		if config.HashlistName != "" {
			presetParts = append(presetParts, config.HashlistName)
		}
		presetParts = append(presetParts, config.PresetJobName)
		name := strings.Join(presetParts, "-")
		if len(name) > 255 {
			name = truncateJobName(name, config.PresetJobName, 255)
		}
		return name
	}

	var parts []string

	// Add client name (skip if empty - don't use "Unknown")
	if config.Client != nil && config.Client.Name != "" {
		parts = append(parts, config.Client.Name)
	}

	// Build attack-specific portion
	attackPart := buildAttackPart(config)
	if attackPart != "" {
		parts = append(parts, attackPart)
	}

	// Add increment indicator for mask-based attacks
	if config.IncrementMode == "increment" {
		parts = append(parts, "inc-L-R")
	} else if config.IncrementMode == "increment_inverse" {
		parts = append(parts, "inc-R-L")
	}

	// Always add hash mode at the end
	hashModeStr := strconv.Itoa(config.HashTypeID)
	parts = append(parts, hashModeStr)

	// Join with dashes
	name := strings.Join(parts, "-")

	// Truncate if exceeds 255 characters
	if len(name) > 255 {
		name = truncateJobName(name, hashModeStr, 255)
	}

	return name
}

// buildAttackPart generates the attack-specific portion of the job name
func buildAttackPart(config JobNameConfig) string {
	switch config.AttackMode {
	case models.AttackModeStraight: // Mode 0: Dictionary
		var attackParts []string
		if len(config.WordlistNames) > 0 {
			attackParts = append(attackParts, config.WordlistNames[0])
		}
		if len(config.RuleNames) > 0 {
			attackParts = append(attackParts, strings.Join(config.RuleNames, ","))
		}
		return strings.Join(attackParts, "-")

	case models.AttackModeCombination: // Mode 1: Combination (2 wordlists)
		if len(config.WordlistNames) >= 2 {
			if config.WordlistNames[0] == config.WordlistNames[1] {
				return fmt.Sprintf("%s(x2)", config.WordlistNames[0])
			}
			return fmt.Sprintf("%s,%s", config.WordlistNames[0], config.WordlistNames[1])
		}
		return ""

	case models.AttackModeBruteForce: // Mode 3: Mask
		return config.Mask

	case models.AttackModeHybridWordlistMask: // Mode 6: Wordlist + Mask
		var attackParts []string
		if len(config.WordlistNames) > 0 {
			attackParts = append(attackParts, config.WordlistNames[0])
		}
		if config.Mask != "" {
			attackParts = append(attackParts, config.Mask)
		}
		return strings.Join(attackParts, "-")

	case models.AttackModeHybridMaskWordlist: // Mode 7: Mask + Wordlist
		var attackParts []string
		if config.Mask != "" {
			attackParts = append(attackParts, config.Mask)
		}
		if len(config.WordlistNames) > 0 {
			attackParts = append(attackParts, config.WordlistNames[0])
		}
		return strings.Join(attackParts, "-")

	case models.AttackModeAssociation: // Mode 9: Association
		if config.AssociationWordlistName != "" {
			return fmt.Sprintf("assoc-%s", config.AssociationWordlistName)
		}
		return "assoc"

	default:
		return ""
	}
}

// truncateJobName truncates the job name while preserving the hash mode
func truncateJobName(name string, hashMode string, maxLen int) string {
	suffix := "-" + hashMode
	availableLen := maxLen - len(suffix)

	if availableLen <= 0 {
		return hashMode
	}

	prefixEnd := len(name) - len(suffix)
	if prefixEnd <= 0 {
		return name
	}
	prefix := name[:prefixEnd]

	if len(prefix) > availableLen {
		prefix = prefix[:availableLen-3] + "..."
	}

	return prefix + suffix
}

// startLoopbackSession registers a loopback session for a batch of just-created jobs
// (GH #64). It is a no-op unless at least one origin is a mutatable attack, so callers
// can invoke it unconditionally. Failures are logged, never fatal — the jobs themselves
// were already created.
func (h *UserJobsHandler) startLoopbackSession(ctx context.Context, hashlistID int64, sourceType models.LoopbackSourceType, workflowID *uuid.UUID, name string, createdBy *uuid.UUID, origins []services.LoopbackOrigin) {
	if h.loopbackService == nil || len(origins) == 0 {
		return
	}
	hasMutatable := false
	for _, o := range origins {
		if o.IsMutatable {
			hasMutatable = true
			break
		}
	}
	if !hasMutatable {
		debug.Info("Loopback requested for hashlist %d but no mutatable jobs in the submission; skipping session", hashlistID)
		return
	}
	if name == "" {
		name = string(sourceType) + " loopback"
	}
	if _, err := h.loopbackService.CreateSession(ctx, hashlistID, sourceType, workflowID, name, createdBy, origins); err != nil {
		debug.Error("Failed to create loopback session for hashlist %d: %v", hashlistID, err)
	}
}

// ListLoopbackSessions handles GET /loopback-sessions — the live "Loopback" panel
// (GH #64). It returns only sessions that are still in flight (waiting/active): the panel
// is a live view of what the next round is waiting on, not a history, so a finished
// session drops out of it (GH #79). Finished re-runs remain in the normal Jobs list.
//
// Scoping mirrors ListJobs: non-admins are restricted to the teams they belong to (via
// hashlist → client → client_teams), failing closed when they have none. `?scope=mine`
// (the default) additionally restricts to sessions the caller created; `?scope=visible`
// drops the creator restriction, which can never widen past the team filter.
func (h *UserJobsHandler) ListLoopbackSessions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Content-Type", "application/json")
	if h.loopbackService == nil {
		json.NewEncoder(w).Encode([]interface{}{})
		return
	}

	filter := repository.LoopbackSessionFilter{
		InFlightOnly: true,
		Limit:        100,
	}

	isAdmin := middleware.IsAdminFromContext(ctx)

	// Team scoping for non-admins (admins see every team's sessions, as in ListJobs).
	if !isAdmin && middleware.IsTeamsEnabledFromContext(ctx) {
		filter.TeamsEnabled = true
		teamIDs := middleware.GetUserTeamIDsFromContext(ctx)
		if teamIDs == nil {
			teamIDs = []uuid.UUID{} // fail-closed: empty = no access
		}
		filter.TeamIDs = teamIDs
	}

	// scope=mine (default) restricts to the caller's own sessions; scope=visible shows
	// every session the caller is allowed to see.
	if r.URL.Query().Get("scope") != "visible" {
		userID, ok := middleware.GetUserIDFromContext(ctx)
		if !ok {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		filter.CreatedBy = &userID
	}

	sessions, err := h.loopbackService.ListSessions(ctx, filter)
	if err != nil {
		debug.Error("Failed to list loopback sessions: %v", err)
		http.Error(w, "Failed to list loopback sessions", http.StatusInternalServerError)
		return
	}
	if sessions == nil {
		sessions = []*models.LoopbackSession{}
	}
	json.NewEncoder(w).Encode(sessions)
}

// jobCreationFailure records one preset or workflow step that could not be
// turned into a job, so the caller learns which item failed and why instead of
// receiving a bare "No jobs were created".
type jobCreationFailure struct {
	// PresetJobID is empty for a custom job (there is only ever one).
	PresetJobID string `json:"preset_job_id,omitempty"`
	// Name is the preset/step name when known — more use to a human than a UUID.
	Name  string `json:"name,omitempty"`
	Error string `json:"error"`

	// ClientError marks a failure caused by what the caller sent (a malformed ID,
	// a reference to something that does not exist) rather than by the server
	// failing to do its job. When every failure is one of these the response is a
	// 400, so a bad request is not reported as a server fault. Not serialised —
	// it only steers the status code.
	ClientError bool `json:"-"`
}

// isKeyspaceError reports whether a job-creation error is about keyspace, and
// should therefore be a 400 (the caller can act on it — usually by raising the
// keyspace timeout or picking a smaller wordlist) rather than a 500.
//
// Shared by all three creation branches so a keyspace failure reads the same
// whether the job came from a custom config, a preset, or a workflow step.
func isKeyspaceError(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{"keyspace", "overflow", "exceeds", "too large"} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// allClientErrors reports whether every recorded failure was caused by the
// request itself. Used to answer 400 rather than 500 when the caller sent
// something we could never have acted on.
func allClientErrors(failures []jobCreationFailure) bool {
	if len(failures) == 0 {
		return false
	}
	for _, f := range failures {
		if !f.ClientError {
			return false
		}
	}
	return true
}

// writeJobCreationFailure sends the response for a request where nothing could
// be created. It reports the first real error instead of a generic message, and
// maps keyspace problems and bad input to 400 so the UI can show them as
// actionable rather than as a server fault.
func writeJobCreationFailure(w http.ResponseWriter, failures []jobCreationFailure, firstErr error) {
	if firstErr == nil {
		http.Error(w, "No jobs were created", http.StatusInternalServerError)
		return
	}

	status := http.StatusInternalServerError
	prefix := "Failed to create job"
	switch {
	case isKeyspaceError(firstErr):
		status = http.StatusBadRequest
		prefix = "Keyspace error"
	case allClientErrors(failures):
		status = http.StatusBadRequest
		prefix = "Invalid request"
	}

	msg := fmt.Sprintf("%s: %s", prefix, firstErr.Error())
	if len(failures) > 1 {
		msg = fmt.Sprintf("%s (and %d more; first error shown)", msg, len(failures)-1)
	}
	http.Error(w, msg, status)
}

// CreateJobFromHashlist handles POST /api/hashlists/{id}/create-job
func (h *UserJobsHandler) CreateJobFromHashlist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)

	// Get user ID from context
	userIDStr, ok := ctx.Value("user_id").(string)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	// Parse user ID to UUID
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		http.Error(w, "Invalid user ID", http.StatusInternalServerError)
		return
	}

	hashlistID, err := strconv.ParseInt(vars["id"], 10, 64)
	if err != nil {
		http.Error(w, "Invalid hashlist ID", http.StatusBadRequest)
		return
	}

	// Parse the request body to determine job type
	var rawReq json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&rawReq); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	// Determine the job type
	var jobType struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(rawReq, &jobType); err != nil {
		http.Error(w, "Invalid request format", http.StatusBadRequest)
		return
	}

	// Verify the hashlist exists and get its details
	hashlist, err := h.hashlistRepo.GetByID(ctx, hashlistID)
	if err != nil {
		debug.Error("Failed to get hashlist %d: %v", hashlistID, err)
		http.Error(w, "Hashlist not found", http.StatusNotFound)
		return
	}

	// Get client info if available
	var client *models.Client
	if hashlist.ClientID != uuid.Nil {
		client, err = h.clientRepo.GetByID(ctx, hashlist.ClientID)
		if err != nil {
			debug.Warning("Failed to get client %s: %v", hashlist.ClientID, err)
			// Don't fail, just continue without client info
			client = nil
		}
	}

	var createdJobs []string
	// Per-item failures, collected rather than discarded. A request can ask for
	// several presets or a multi-step workflow; previously any that failed were
	// logged and skipped, so the caller got either a bare "No jobs were created"
	// with no reason, or — worse — a 201 that silently dropped the steps that
	// failed. Both hid real problems (a keyspace timeout looked identical to a
	// deleted preset), and with DEBUG off the log line did not exist either.
	var failures []jobCreationFailure

	switch jobType.Type {
	case "preset":
		// Handle preset jobs
		var req struct {
			Type          string   `json:"type"`
			PresetJobIDs  []string `json:"preset_job_ids"`
			CustomJobName string   `json:"custom_job_name"`
			// Loopback, when true, runs the selected preset job(s) then re-runs the
			// mutatable ones against only the newly-cracked plaintexts until dry (GH #64).
			Loopback bool `json:"loopback"`
		}
		if err := json.Unmarshal(rawReq, &req); err != nil {
			http.Error(w, "Invalid preset job request", http.StatusBadRequest)
			return
		}

		var loopbackOrigins []services.LoopbackOrigin

		// Create a job execution for each selected preset job
		for _, presetJobIDStr := range req.PresetJobIDs {
			presetJobID, err := uuid.Parse(presetJobIDStr)
			if err != nil {
				debug.Error("Invalid preset job ID: %s", presetJobIDStr)
				failures = append(failures, jobCreationFailure{
					PresetJobID: presetJobIDStr,
					Error:       fmt.Sprintf("not a valid preset job ID: %q", presetJobIDStr),
					ClientError: true,
				})
				continue
			}

			// Get the preset job to verify it exists and get its configuration
			presetJob, err := h.presetJobRepo.GetByID(ctx, presetJobID)
			if err != nil {
				debug.Error("Failed to get preset job %s: %v", presetJobID, err)
				failures = append(failures, jobCreationFailure{
					PresetJobID: presetJobID.String(),
					Error:       fmt.Sprintf("preset job could not be loaded: %v", err),
					ClientError: true,
				})
				continue
			}

			// Resolve wordlist and rule names from preset
			wordlistNames := h.resolveWordlistNames(ctx, presetJob.WordlistIDs)
			ruleNames := h.resolveRuleNames(ctx, presetJob.RuleIDs)

			// Generate job name based on attack configuration (preset job: Client-Hashlist-Preset, #49)
			jobName := generateJobName(JobNameConfig{
				Client:        client,
				HashlistName:  hashlist.Name,
				PresetJobName: presetJob.Name,
				AttackMode:    presetJob.AttackMode,
				WordlistNames: wordlistNames,
				RuleNames:     ruleNames,
				Mask:          presetJob.Mask,
				IncrementMode: presetJob.IncrementMode,
				HashTypeID:    hashlist.HashTypeID,
				CustomName:    req.CustomJobName,
			})

			// Use CreateJobExecution to create job with keyspace calculation
			jobExecution, err := h.jobExecutionService.CreateJobExecution(ctx, presetJobID, hashlistID, &userID, jobName)
			if err != nil {
				debug.Error("Failed to create job execution for preset %s: %v", presetJobID, err)
				failures = append(failures, jobCreationFailure{
					PresetJobID: presetJobID.String(),
					Name:        presetJob.Name,
					Error:       err.Error(),
					// An engine the hash type does not support is a bad request.
					ClientError: errors.Is(err, models.ErrInvalidInput),
				})
				continue
			}

			createdJobs = append(createdJobs, jobExecution.ID.String())
			if req.Loopback {
				loopbackOrigins = append(loopbackOrigins, services.LoopbackOrigin{
					JobExecutionID: jobExecution.ID,
					IsMutatable:    models.IsMutatableAttack(presetJob.AttackMode, presetJob.RuleIDs),
				})
			}
		}

		if req.Loopback {
			h.startLoopbackSession(ctx, hashlistID, models.LoopbackSourcePreset, nil, req.CustomJobName, &userID, loopbackOrigins)
		}

	case "workflow":
		// Handle workflows
		var req struct {
			Type          string   `json:"type"`
			WorkflowIDs   []string `json:"workflow_ids"`
			CustomJobName string   `json:"custom_job_name"`
		}
		if err := json.Unmarshal(rawReq, &req); err != nil {
			http.Error(w, "Invalid workflow request", http.StatusBadRequest)
			return
		}

		// For each workflow, create jobs for all its steps
		for _, workflowIDStr := range req.WorkflowIDs {
			workflowID, err := uuid.Parse(workflowIDStr)
			if err != nil {
				debug.Error("Invalid workflow ID: %s", workflowIDStr)
				failures = append(failures, jobCreationFailure{
					Name:        workflowIDStr,
					Error:       fmt.Sprintf("invalid workflow ID %q", workflowIDStr),
					ClientError: true,
				})
				continue
			}

			// Get the workflow (loopback config) and its steps.
			workflow, err := h.workflowRepo.GetWorkflowByID(ctx, workflowID)
			if err != nil {
				debug.Error("Failed to get workflow %s: %v", workflowID, err)
				failures = append(failures, jobCreationFailure{
					Name:        workflowIDStr,
					Error:       fmt.Sprintf("workflow could not be loaded: %v", err),
					ClientError: true,
				})
				continue
			}
			steps := workflow.Steps

			// Loopback origins: every step's job is a member (so its cracks feed the
			// delta pool), but only loopback-configured eligible steps are re-run (GH #64).
			var loopbackOrigins []services.LoopbackOrigin

			// Create a job for each step in order
			for _, step := range steps {
				// Verify the preset job exists and get its configuration
				presetJob, err := h.presetJobRepo.GetByID(ctx, step.PresetJobID)
				if err != nil {
					debug.Error("Failed to get preset job %s for workflow step: %v", step.PresetJobID, err)
					failures = append(failures, jobCreationFailure{
						PresetJobID: step.PresetJobID.String(),
						Error:       fmt.Sprintf("workflow step preset could not be loaded: %v", err),
					})
					continue
				}

				// Resolve wordlist and rule names from preset
				wordlistNames := h.resolveWordlistNames(ctx, presetJob.WordlistIDs)
				ruleNames := h.resolveRuleNames(ctx, presetJob.RuleIDs)

				// Generate job name for workflow step based on attack configuration (preset job: Client-Hashlist-Preset, #49)
				jobName := generateJobName(JobNameConfig{
					Client:        client,
					HashlistName:  hashlist.Name,
					PresetJobName: presetJob.Name,
					AttackMode:    presetJob.AttackMode,
					WordlistNames: wordlistNames,
					RuleNames:     ruleNames,
					Mask:          presetJob.Mask,
					IncrementMode: presetJob.IncrementMode,
					HashTypeID:    hashlist.HashTypeID,
					CustomName:    req.CustomJobName,
				})

				// Use CreateJobExecution to create job with keyspace calculation
				jobExecution, err := h.jobExecutionService.CreateJobExecution(ctx, step.PresetJobID, hashlistID, &userID, jobName)
				if err != nil {
					debug.Error("Failed to create job execution for workflow step: %v", err)
					failures = append(failures, jobCreationFailure{
						PresetJobID: step.PresetJobID.String(),
						Name:        presetJob.Name,
						Error:       err.Error(),
						// An engine the hash type does not support is a bad request.
						ClientError: errors.Is(err, models.ErrInvalidInput),
					})
					continue
				}

				// A workflow-level cloud opt-in applies to every step, overriding
				// the individual presets. Set only when the workflow asks for it,
				// so a workflow that does not burst leaves each preset's own
				// (already-copied) setting alone.
				if workflow.CloudBurstEnabled {
					if err := h.jobExecRepo.SetCloudBurst(ctx, jobExecution.ID, true, presetJob.CloudMaxInstances); err != nil {
						debug.Error("Failed to apply workflow cloud burst to job %s: %v", jobExecution.ID, err)
					}
				}

				createdJobs = append(createdJobs, jobExecution.ID.String())

				// Record the originating workflow so the job can link back to it.
				if err := h.jobExecRepo.SetWorkflowID(ctx, jobExecution.ID, workflowID); err != nil {
					debug.Warning("Failed to record workflow %s on job %s: %v", workflowID, jobExecution.ID, err)
				}

				stepLoopback := workflow.LoopbackAllEligible || step.LoopbackEnabled
				loopbackOrigins = append(loopbackOrigins, services.LoopbackOrigin{
					JobExecutionID: jobExecution.ID,
					IsMutatable:    stepLoopback && models.IsMutatableAttack(presetJob.AttackMode, presetJob.RuleIDs),
				})
			}

			// startLoopbackSession is a no-op unless at least one step is a mutatable
			// loopback participant, so non-loopback workflows create no session.
			wfID := workflowID
			h.startLoopbackSession(ctx, hashlistID, models.LoopbackSourceWorkflow, &wfID, workflow.Name, &userID, loopbackOrigins)
		}

	case "custom":
		// Handle custom job
		var req struct {
			Type          string `json:"type"`
			CustomJobName string `json:"custom_job_name"`
			CustomJob     struct {
				Name                      string            `json:"name"`
				AttackMode                int               `json:"attack_mode"`
				WordlistIDs               []string          `json:"wordlist_ids"`
				RuleIDs                   []string          `json:"rule_ids"`
				Mask                      string            `json:"mask"`
				CustomCharsets            map[string]string `json:"custom_charsets"`
				CustomCharsetFileIDs      map[string]string `json:"custom_charset_file_ids"`
				Priority                  int               `json:"priority"`
				MaxAgents                 int               `json:"max_agents"`
				BinaryVersion             string            `json:"binary_version"`
				AllowHighPriorityOverride bool              `json:"allow_high_priority_override"`
				ChunkSizeSeconds          int               `json:"chunk_size_seconds"`
				IncrementMode             string            `json:"increment_mode"`
				IncrementMin              *int              `json:"increment_min"`
				IncrementMax              *int              `json:"increment_max"`
				AssociationWordlistID     *string           `json:"association_wordlist_id"`
				HexCharset                bool              `json:"hex_charset"`
				AdditionalArgs            *string           `json:"additional_args"`
				// Filter, when present, generates an ephemeral filtered wordlist
				// from the selected wordlist(s) for this job only (GH #40).
				Filter *models.WordlistFilter `json:"filter"`
				// Loopback, when true, re-runs this attack's mutation against only the
				// newly-cracked plaintexts until dry (GH #64). Not combined with Filter.
				Loopback bool `json:"loopback"`
				// CloudBurstEnabled opts this job into renting paid GPU capacity.
				// CloudMaxInstances caps that separately from MaxAgents, which
				// governs only the shared on-prem pool.
				CloudBurstEnabled bool `json:"cloud_burst_enabled"`
				CloudMaxInstances *int `json:"cloud_max_instances"`
				// CloudAllowCommunityHosts opts this job onto peer-operated
				// hardware, where the machine's owner has root over the
				// container. Independent of the burst flag: a job may burst to
				// SOC 2 capacity while never touching someone else's machine.
				CloudAllowCommunityHosts bool `json:"cloud_allow_community_hosts"`
				// Engine selects the cracking engine (hashcat or john); omitted
				// means hashcat. EngineOptions must be empty for hashcat.
				Engine        models.BinaryType    `json:"engine"`
				EngineOptions models.EngineOptions `json:"engine_options"`
			} `json:"custom_job"`
		}
		if err := json.Unmarshal(rawReq, &req); err != nil {
			http.Error(w, "Invalid custom job request", http.StatusBadRequest)
			return
		}

		// Validate association attack mode (mode 9)
		if models.AttackMode(req.CustomJob.AttackMode) == models.AttackModeAssociation {
			// Block if hashlist has mixed work factors
			if hashlist.HasMixedWorkFactors {
				http.Error(w, "Association attacks cannot be run on hashlists with mixed work factors (e.g., bcrypt with varying costs). All hashes must have the same work factor.", http.StatusBadRequest)
				return
			}

			// Require association wordlist ID for mode 9
			if req.CustomJob.AssociationWordlistID == nil || *req.CustomJob.AssociationWordlistID == "" {
				http.Error(w, "Association attacks require an association wordlist. Please upload one for this hashlist first.", http.StatusBadRequest)
				return
			}

			// Parse and validate the association wordlist
			assocWordlistUUID, err := uuid.Parse(*req.CustomJob.AssociationWordlistID)
			if err != nil {
				http.Error(w, "Invalid association wordlist ID format", http.StatusBadRequest)
				return
			}

			// Get the association wordlist to validate it exists and belongs to this hashlist
			assocWordlist, err := h.assocWordlistRepo.GetByID(ctx, assocWordlistUUID)
			if err != nil {
				debug.Error("Failed to get association wordlist %s: %v", assocWordlistUUID, err)
				http.Error(w, "Association wordlist not found", http.StatusNotFound)
				return
			}

			// Verify the wordlist belongs to this hashlist
			if assocWordlist.HashlistID != hashlistID {
				http.Error(w, "Association wordlist does not belong to this hashlist", http.StatusBadRequest)
				return
			}

			// Validate line count matches
			if assocWordlist.LineCount != int64(hashlist.TotalHashes) {
				http.Error(w, fmt.Sprintf("Association wordlist line count (%d) does not match hashlist hash count (%d). Association attacks require exact 1:1 mapping.", assocWordlist.LineCount, hashlist.TotalHashes), http.StatusBadRequest)
				return
			}
		}

		// Validate additional args if provided, against the job's engine so a
		// John job's args are checked with the John blocklist (hashcat is the
		// default and its validation is unchanged).
		if req.CustomJob.AdditionalArgs != nil && *req.CustomJob.AdditionalArgs != "" {
			if err := services.ValidateAdditionalArgsForEngine(*req.CustomJob.AdditionalArgs, req.CustomJob.Engine); err != nil {
				http.Error(w, fmt.Sprintf("Invalid additional arguments: %v", err), http.StatusBadRequest)
				return
			}
		}

		// Reject attack modes the selected engine can't run. The John executor
		// handles only wordlist (0) and mask (3); combinator/hybrid/association
		// are hashcat-only. No-op for hashcat, so this path is unchanged for it.
		if err := services.ValidateEngineAttackMode(req.CustomJob.Engine, models.AttackMode(req.CustomJob.AttackMode)); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		// Reject John + mask increment. John mask increment is unsupported this
		// release; no-op for hashcat, so this path is unchanged for it.
		if err := services.ValidateEngineIncrement(req.CustomJob.Engine, req.CustomJob.IncrementMode); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		// Debug logging for increment mode
		debug.Info("Received custom job request with increment settings: %v", map[string]interface{}{
			"increment_mode": req.CustomJob.IncrementMode,
			"increment_min":  req.CustomJob.IncrementMin,
			"increment_max":  req.CustomJob.IncrementMax,
			"mask":           req.CustomJob.Mask,
			"attack_mode":    req.CustomJob.AttackMode,
		})

		// Resolve file charset references (slot → charset UUID → CharsetFileRef)
		var charsetFiles models.CustomCharsetFiles
		if len(req.CustomJob.CustomCharsetFileIDs) > 0 {
			charsetFiles = make(models.CustomCharsetFiles)
			for slot, charsetIDStr := range req.CustomJob.CustomCharsetFileIDs {
				// Validate slot is 1-4
				if slot != "1" && slot != "2" && slot != "3" && slot != "4" {
					http.Error(w, fmt.Sprintf("Invalid charset file slot: %s (must be 1-4)", slot), http.StatusBadRequest)
					return
				}
				// Check no overlap with inline charsets
				if _, exists := req.CustomJob.CustomCharsets[slot]; exists {
					http.Error(w, fmt.Sprintf("Slot %s has both an inline charset and a file charset — only one allowed per slot", slot), http.StatusBadRequest)
					return
				}
				charsetID, err := uuid.Parse(charsetIDStr)
				if err != nil {
					http.Error(w, fmt.Sprintf("Invalid charset file ID for slot %s: %s", slot, charsetIDStr), http.StatusBadRequest)
					return
				}
				charset, err := h.charsetRepo.GetByID(ctx, charsetID)
				if err != nil {
					http.Error(w, fmt.Sprintf("Charset file not found for slot %s: %s", slot, charsetIDStr), http.StatusNotFound)
					return
				}
				if charset.CharsetType != models.CustomCharsetTypeFile {
					http.Error(w, fmt.Sprintf("Charset %s is not a file charset", charsetIDStr), http.StatusBadRequest)
					return
				}
				charsetFiles[slot] = models.CharsetFileRef{
					ID:        charset.ID.String(),
					FilePath:  *charset.FilePath,
					MD5:       *charset.FileMD5,
					ByteCount: *charset.ByteCount,
				}
			}
		}

		// Validate hex charset consistency
		if req.CustomJob.HexCharset && len(req.CustomJob.CustomCharsets) > 0 {
			for slot, def := range req.CustomJob.CustomCharsets {
				if def == "" {
					continue
				}
				if len(def)%2 != 0 {
					http.Error(w, fmt.Sprintf("Hex charset mode is enabled but charset in slot %s has odd length (%d chars) — hex charsets must be even-length byte pairs", slot, len(def)), http.StatusBadRequest)
					return
				}
				for i, c := range def {
					if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
						http.Error(w, fmt.Sprintf("Hex charset mode is enabled but charset in slot %s contains non-hex character %q at position %d", slot, string(c), i), http.StatusBadRequest)
						return
					}
				}
			}
		}

		// Enforce the admin max_agents ceiling before building the job (GH #126).
		resolvedMaxAgents, err := h.systemSettingsRepo.ResolveMaxAgents(ctx, req.CustomJob.MaxAgents)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		req.CustomJob.MaxAgents = resolvedMaxAgents

		// Create custom job configuration (NO preset job creation)
		config := services.CustomJobConfig{
			Name:                      req.CustomJob.Name,
			AttackMode:                models.AttackMode(req.CustomJob.AttackMode),
			WordlistIDs:               models.IDArray(req.CustomJob.WordlistIDs),
			RuleIDs:                   models.IDArray(req.CustomJob.RuleIDs),
			Mask:                      req.CustomJob.Mask,
			CustomCharsets:            models.CustomCharsets(req.CustomJob.CustomCharsets),
			CustomCharsetFiles:        charsetFiles,
			HexCharset:                req.CustomJob.HexCharset,
			Priority:                  req.CustomJob.Priority,
			MaxAgents:                 req.CustomJob.MaxAgents,
			BinaryVersion:             req.CustomJob.BinaryVersion,
			AllowHighPriorityOverride: req.CustomJob.AllowHighPriorityOverride,
			ChunkSizeSeconds:          req.CustomJob.ChunkSizeSeconds,
			IncrementMode:             req.CustomJob.IncrementMode,
			IncrementMin:              req.CustomJob.IncrementMin,
			IncrementMax:              req.CustomJob.IncrementMax,
			AdditionalArgs:            req.CustomJob.AdditionalArgs,
			CloudBurstEnabled:         req.CustomJob.CloudBurstEnabled,
			CloudMaxInstances:         req.CustomJob.CloudMaxInstances,
			CloudAllowCommunityHosts:  req.CustomJob.CloudAllowCommunityHosts,
			Engine:                    models.NormalizeEngine(req.CustomJob.Engine),
			EngineOptions:             req.CustomJob.EngineOptions,
		}

		// Add association wordlist ID for mode 9
		if req.CustomJob.AssociationWordlistID != nil && *req.CustomJob.AssociationWordlistID != "" {
			assocUUID, _ := uuid.Parse(*req.CustomJob.AssociationWordlistID)
			config.AssociationWordlistID = &assocUUID
		}

		// Resolve wordlist and rule names for custom job
		wordlistNames := h.resolveWordlistNames(ctx, req.CustomJob.WordlistIDs)
		ruleNames := h.resolveRuleNames(ctx, req.CustomJob.RuleIDs)

		// Get association wordlist name if present
		var assocWordlistName string
		if req.CustomJob.AssociationWordlistID != nil && *req.CustomJob.AssociationWordlistID != "" {
			assocUUID, err := uuid.Parse(*req.CustomJob.AssociationWordlistID)
			if err == nil {
				if assocWL, err := h.assocWordlistRepo.GetByID(ctx, assocUUID); err == nil {
					assocWordlistName = assocWL.FileName
				}
			}
		}

		// Generate job name for custom job based on attack configuration
		jobName := generateJobName(JobNameConfig{
			Client:                  client,
			AttackMode:              models.AttackMode(req.CustomJob.AttackMode),
			WordlistNames:           wordlistNames,
			RuleNames:               ruleNames,
			Mask:                    req.CustomJob.Mask,
			IncrementMode:           req.CustomJob.IncrementMode,
			HashTypeID:              hashlist.HashTypeID,
			CustomName:              req.CustomJobName,
			AssociationWordlistName: assocWordlistName,
		})

		// Custom jobs are always prepared asynchronously.
		//
		// Both of the slow steps here are unbounded in the size of the user's
		// inputs: generating an ephemeral filtered wordlist (GH #40), and the
		// hashcat --keyspace/--total-candidates pre-flight, each of which reads
		// the whole wordlist. On a 30 GB list the pre-flight alone can outlast
		// any sensible request. Doing that inside the POST left the browser
		// spinning for minutes and then, if the keyspace timeout fired, threw the
		// work away entirely.
		//
		// So: create the row in "preparing" (visible in the jobs table, ignored
		// by the scheduler), return 202 immediately, and let the background
		// finalizer flip it to "pending" — or to "failed" with a real reason.
		// The filtered-wordlist path already worked this way; the plain path now
		// matches it instead of being the one case that blocks.
		var filter *models.WordlistFilter
		if req.CustomJob.Filter != nil && !req.CustomJob.Filter.IsEmpty() {
			if err := req.CustomJob.Filter.Validate(); err != nil {
				http.Error(w, fmt.Sprintf("Invalid wordlist filter: %v", err), http.StatusBadRequest)
				return
			}
			switch config.AttackMode {
			case models.AttackModeStraight, models.AttackModeCombination,
				models.AttackModeHybridWordlistMask, models.AttackModeHybridMaskWordlist:
				// supported
			default:
				http.Error(w, "Wordlist filtering is only supported for wordlist-based attack modes", http.StatusBadRequest)
				return
			}
			if len(config.WordlistIDs) == 0 {
				http.Error(w, "Wordlist filtering requires at least one wordlist", http.StatusBadRequest)
				return
			}
			filter = req.CustomJob.Filter
		}

		preparingJob, err := h.jobExecutionService.CreatePreparingJob(ctx, config, hashlistID, &userID, jobName)
		if err != nil {
			debug.Error("Failed to create preparing job: %v", err)
			// An invalid engine selection is a bad request (400), not a server fault.
			writeJobCreationFailure(w, []jobCreationFailure{{Error: err.Error(), ClientError: errors.Is(err, models.ErrInvalidInput)}}, err)
			return
		}

		go h.prepareAndFinalizeCustomJob(preparingJob.ID, config, filter, userID, hashlistID,
			req.CustomJob.Loopback, req.CustomJobName)

		message := "Preparing — calculating keyspace; the job will start automatically once it's ready."
		if filter != nil {
			message = "Preparing — generating the filtered wordlist and calculating keyspace; the job will start automatically once it's ready."
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "preparing",
			"job_id":  preparingJob.ID.String(),
			"ids":     []string{preparingJob.ID.String()},
			"message": message,
		})
		return

	default:
		http.Error(w, "Invalid job type", http.StatusBadRequest)
		return
	}

	if len(createdJobs) == 0 {
		var firstErr error
		if len(failures) > 0 {
			firstErr = errors.New(failures[0].Error)
		}
		writeJobCreationFailure(w, failures, firstErr)
		return
	}

	// Return the created jobs
	response := map[string]interface{}{
		"ids":     createdJobs,
		"message": fmt.Sprintf("%d job(s) created successfully", len(createdJobs)),
	}

	// Partial success: some presets/steps were created and some were not. This
	// used to return a plain 201, so a workflow could silently lose steps and
	// the user would never know. Still 201 (jobs were created), but the caller
	// now gets the list of what did not make it.
	if len(failures) > 0 {
		response["failures"] = failures
		response["message"] = fmt.Sprintf("%d job(s) created, %d failed", len(createdJobs), len(failures))
		debug.Warning("Job creation partially succeeded for hashlist %d: %d created, %d failed (first: %s)",
			hashlistID, len(createdJobs), len(failures), failures[0].Error)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(response)
}

// prepareAndFinalizeCustomJob runs in the background for a job already created
// in the "preparing" state. It optionally generates the ephemeral filtered
// wordlist(s) from the user's selected wordlists (GH #40), then finalizes the
// job (computes keyspace, creates scheduling units, flips to "pending") so the
// scheduler picks it up. Any failure (0-match filter, full disk, unresolvable
// wordlist, etc.) marks the job failed with the reason and removes the partial
// filtered wordlists.
//
// filter may be nil, in which case no wordlists are generated and this is purely
// the asynchronous keyspace pre-flight — the common case, and the reason every
// custom job now goes through here rather than only filtered ones.
//
// Runs on context.Background() deliberately: the HTTP request that started it
// has already returned 202, so tying this work to the request context would
// cancel the keyspace calculation the moment the client disconnected.
func (h *UserJobsHandler) prepareAndFinalizeCustomJob(
	jobID uuid.UUID,
	config services.CustomJobConfig,
	filter *models.WordlistFilter,
	userID uuid.UUID,
	hashlistID int64,
	loopback bool,
	customJobName string,
) {
	ctx := context.Background()

	var filteredIDs models.IDArray
	var createdWordlistIDs []int

	cleanup := func() {
		for _, id := range createdWordlistIDs {
			if err := h.wordlistManager.DeleteWordlist(ctx, id, nil); err != nil {
				debug.Error("Failed to clean up ephemeral filtered wordlist %d: %v", id, err)
			}
		}
	}

	// failJob surfaces a preparation failure (0-match filter, disk full, etc.) to
	// the user: it removes any partial ephemeral wordlists and marks the existing
	// preparing job failed (with the reason) so it shows in the table (GH #40).
	failJob := func(reason string) {
		cleanup()
		if err := h.jobExecutionService.FailJob(ctx, jobID, reason); err != nil {
			debug.Error("Failed to fail preparing job %s: %v", jobID, err)
		}
	}

	if filter == nil {
		// No pre-filtering: finalize against the user's original wordlists.
		h.finalizeCustomJob(ctx, jobID, config, hashlistID, userID, loopback, customJobName, failJob)
		return
	}

	for _, wlIDStr := range config.WordlistIDs {
		// Only filter global numeric wordlists. Client/potfile special IDs
		// (e.g. "client:1", "potfile:2") are passed through unfiltered.
		parentID, err := strconv.Atoi(wlIDStr)
		if err != nil {
			filteredIDs = append(filteredIDs, wlIDStr)
			continue
		}

		// Own the ephemeral wordlist by the job from creation so the sweep can find it.
		wl, err := h.wordlistManager.CreateFilteredWordlistRecord(ctx, parentID, "", "", *filter, true, &jobID, userID)
		if err != nil {
			debug.Error("Failed to create ephemeral filtered wordlist from %d: %v", parentID, err)
			failJob(fmt.Sprintf("could not create filtered wordlist: %v", err))
			return
		}
		createdWordlistIDs = append(createdWordlistIDs, wl.ID)

		if err := h.wordlistManager.GenerateFilteredWordlist(ctx, wl.ID); err != nil {
			debug.Error("Failed to generate ephemeral filtered wordlist %d (job %s): %v", wl.ID, jobID, err)
			failJob(err.Error())
			return
		}

		filteredIDs = append(filteredIDs, strconv.Itoa(wl.ID))
	}

	config.WordlistIDs = filteredIDs

	debug.Info("Generated %d ephemeral wordlist(s) for job %s; finalizing", len(createdWordlistIDs), jobID)
	h.finalizeCustomJob(ctx, jobID, config, hashlistID, userID, loopback, customJobName, failJob)
}

// finalizeCustomJob computes the job's keyspace, creates its scheduling units and
// flips it from "preparing" to "pending", then starts the loopback session if the
// user asked for one.
//
// Shared by the filtered and unfiltered paths so both surface a failure the same
// way — as a failed job carrying the reason, which is the only channel the user
// has left once the request has returned 202.
//
// The loopback session is started here rather than at request time because until
// the job reaches "pending" there is nothing for a session to attach to; a job
// that fails during preparation should not leave an orphaned session behind.
func (h *UserJobsHandler) finalizeCustomJob(
	ctx context.Context,
	jobID uuid.UUID,
	config services.CustomJobConfig,
	hashlistID int64,
	userID uuid.UUID,
	loopback bool,
	customJobName string,
	failJob func(reason string),
) {
	if err := h.jobExecutionService.FinalizeJob(ctx, jobID, config); err != nil {
		debug.Error("Failed to finalize custom job %s: %v", jobID, err)
		failJob(fmt.Sprintf("could not finalize job: %v", err))
		return
	}

	debug.Info("Finalized custom job %s (preparing -> pending)", jobID)

	if loopback {
		h.startLoopbackSession(ctx, hashlistID, models.LoopbackSourceCustom, nil, customJobName, &userID, []services.LoopbackOrigin{{
			JobExecutionID: jobID,
			IsMutatable:    models.IsMutatableAttack(config.AttackMode, config.RuleIDs),
		}})
	}
}

// GetJobDetail handles GET /api/jobs/{id}
func (h *UserJobsHandler) GetJobDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)

	jobID, err := uuid.Parse(vars["id"])
	if err != nil {
		http.Error(w, "Invalid job ID", http.StatusBadRequest)
		return
	}

	// Get job execution
	job, err := h.jobExecRepo.GetByID(ctx, jobID)
	if err != nil {
		debug.Error("Failed to get job %s: %v", jobID, err)
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}

	// Team access check
	if !h.checkJobTeamAccess(w, ctx, jobID) {
		return
	}

	// Get hashlist
	hashlist, err := h.hashlistRepo.GetByID(ctx, job.HashlistID)
	if err != nil {
		debug.Error("Failed to get hashlist %d: %v", job.HashlistID, err)
		http.Error(w, "Hashlist not found", http.StatusNotFound)
		return
	}

	// Get hash type name and format as "HashName (Mode)"
	var formattedHashType string
	if job.HashType > 0 {
		hashType, err := h.hashTypeRepo.GetByID(ctx, job.HashType)
		if err != nil {
			debug.Warning("Failed to get hash type %d for job %s: %v", job.HashType, jobID, err)
			formattedHashType = fmt.Sprintf("Unknown (%d)", job.HashType)
		} else {
			formattedHashType = fmt.Sprintf("%s (%d)", hashType.Name, job.HashType)
		}
	}

	// Resolve wordlist IDs to names. Handles global integer IDs as well as
	// "client:UUID" and "potfile:ID" IDs. Keeps one entry per ID (with an
	// "Unknown" placeholder for genuinely-unresolvable IDs) so the frontend's
	// positional combinator display (wordlist_names[0]/[1]) stays aligned.
	wordlistNames := make([]string, 0, len(job.WordlistIDs))
	for _, idStr := range job.WordlistIDs {
		if name, ok := h.resolveWordlistName(ctx, idStr); ok {
			wordlistNames = append(wordlistNames, name)
		} else {
			wordlistNames = append(wordlistNames, fmt.Sprintf("Unknown (ID: %s)", idStr))
		}
	}

	// Resolve rule IDs to names
	ruleNames := make([]string, 0, len(job.RuleIDs))
	for _, idStr := range job.RuleIDs {
		id, err := strconv.Atoi(idStr)
		if err != nil {
			debug.Warning("Invalid rule ID %s for job %s: %v", idStr, jobID, err)
			ruleNames = append(ruleNames, fmt.Sprintf("Unknown (ID: %s)", idStr))
			continue
		}
		rl, err := h.ruleStore.GetRule(ctx, id)
		if err != nil || rl == nil {
			debug.Warning("Failed to get rule %d for job %s: %v", id, jobID, err)
			ruleNames = append(ruleNames, fmt.Sprintf("Unknown (ID: %d)", id))
			continue
		}
		ruleNames = append(ruleNames, rl.Name)
	}

	// Get ALL tasks for this job execution (no pagination)
	// Frontend will handle filtering and client-side pagination
	tasks, err := h.jobTaskRepo.GetAllTasksByJobExecution(ctx, jobID)
	if err != nil {
		debug.Error("Failed to get tasks for job %s: %v", jobID, err)
		tasks = []models.JobTask{}
	}

	// Total task count is simply the length of all tasks
	totalTasks := len(tasks)

	// Calculate metrics
	var agentCount int
	var totalSpeed int64
	var crackedCount int
	var keyspaceSearched int64
	activeAgents := make(map[int]bool)

	for _, task := range tasks {
		if task.Status == models.JobTaskStatusRunning {
			if task.AgentID != nil {
				activeAgents[*task.AgentID] = true
			}
			if task.BenchmarkSpeed != nil {
				totalSpeed += *task.BenchmarkSpeed
			}
		}
		crackedCount += task.CrackCount
		keyspaceSearched += task.KeyspaceProcessed
	}
	agentCount = len(activeAgents)

	// Calculate percentages
	dispatchedPercent := 0.0
	searchedPercent := 0.0

	// Use effective keyspace as the denominator for progress calculations
	if job.EffectiveKeyspace != nil && job.EffectiveKeyspace.IsPositive() {
		effectiveKeyspaceF := float64(job.EffectiveKeyspace.Int64())
		// Dispatched: Use the tracked dispatched_keyspace field
		dispatchedPercent = float64(job.DispatchedKeyspace.Int64()) / effectiveKeyspaceF * 100
		// Searched: Use the processed_keyspace from the job execution
		searchedPercent = float64(job.ProcessedKeyspace.Int64()) / effectiveKeyspaceF * 100

		// Validation: Log if searched exceeds dispatched
		if searchedPercent > dispatchedPercent {
			debug.Warning("Searched percentage (%.3f%%) exceeds dispatched percentage (%.3f%%) for job %s",
				searchedPercent, dispatchedPercent, job.ID)
		}

		// Cap percentages at 100%
		if dispatchedPercent > 100 {
			debug.Warning("Dispatched percentage exceeds 100%% (%.3f%%) for job %s, capping at 100%%",
				dispatchedPercent, job.ID)
			dispatchedPercent = 100
		}
		if searchedPercent > 100 {
			debug.Warning("Searched percentage exceeds 100%% (%.3f%%) for job %s, capping at 100%%",
				searchedPercent, job.ID)
			searchedPercent = 100
		}
	}

	// Prepare task summaries
	taskSummaries := make([]map[string]interface{}, 0, len(tasks))
	for _, task := range tasks {
		// Calculate task progress percentage based on effective or regular keyspace
		taskProgressPercent := task.ProgressPercent
		if taskProgressPercent == 0 {
			// Fallback calculation if not set in database
			if task.EffectiveKeyspaceStart != nil && task.EffectiveKeyspaceEnd != nil && task.EffectiveKeyspaceProcessed != nil {
				effectiveSize := task.EffectiveKeyspaceEnd.Sub(*task.EffectiveKeyspaceStart)
				if effectiveSize.IsPositive() {
					taskProgressPercent = float64(task.EffectiveKeyspaceProcessed.Int64()) / float64(effectiveSize.Int64()) * 100
				}
			} else {
				taskKeyspaceSize := task.KeyspaceEnd - task.KeyspaceStart
				if taskKeyspaceSize > 0 {
					taskProgressPercent = float64(task.KeyspaceProcessed) / float64(taskKeyspaceSize) * 100
				}
			}
			if taskProgressPercent > 100 {
				taskProgressPercent = 100
			}
		}

		taskSummary := map[string]interface{}{
			"id":                           task.ID.String(),
			"agent_id":                     task.AgentID,
			"agent_name":                   task.AgentName,
			"status":                       string(task.Status),
			"keyspace_start":               task.KeyspaceStart,
			"keyspace_end":                 task.KeyspaceEnd,
			"keyspace_processed":           task.KeyspaceProcessed,
			"effective_keyspace_start":     task.EffectiveKeyspaceStart,
			"effective_keyspace_end":       task.EffectiveKeyspaceEnd,
			"effective_keyspace_processed": task.EffectiveKeyspaceProcessed,
			"progress_percent":             taskProgressPercent,
			"crack_count":                  task.CrackCount,
			"retry_count":                  task.RetryCount,
			"detailed_status":              task.DetailedStatus,
			"error_message":                task.ErrorMessage,
			"failure_reason":               task.FailureReason,
			"created_at":                   task.CreatedAt.Format(time.RFC3339),
		}

		if task.StartedAt != nil {
			taskSummary["started_at"] = task.StartedAt.Format(time.RFC3339)
		}
		if task.CompletedAt != nil {
			taskSummary["completed_at"] = task.CompletedAt.Format(time.RFC3339)
		}
		if task.BenchmarkSpeed != nil {
			taskSummary["benchmark_speed"] = *task.BenchmarkSpeed
		}
		if task.AverageSpeed != nil {
			taskSummary["average_speed"] = *task.AverageSpeed
		}
		if task.CrackingCompletedAt != nil {
			taskSummary["cracking_completed_at"] = task.CrackingCompletedAt.Format(time.RFC3339)
		}
		taskSummary["expected_crack_count"] = task.ExpectedCrackCount
		taskSummary["received_crack_count"] = task.ReceivedCrackCount

		taskSummaries = append(taskSummaries, taskSummary)
	}

	// No need for separate active tasks - frontend will filter from all tasks

	// Calculate overall progress percentage
	overallProgressPercent := 0.0
	if job.EffectiveKeyspace != nil && job.EffectiveKeyspace.IsPositive() {
		overallProgressPercent = float64(job.ProcessedKeyspace.Int64()) / float64(job.EffectiveKeyspace.Int64()) * 100
		if overallProgressPercent > 100 {
			overallProgressPercent = 100
		}
	}

	// Prepare response
	response := map[string]interface{}{
		"id":                          jobID.String(),
		"name":                        getJobName(*job, hashlist),
		"hashlist_id":                 job.HashlistID,
		"hashlist_name":               hashlist.Name,
		"status":                      string(job.Status),
		"priority":                    job.Priority,
		"max_agents":                  job.MaxAgents,
		"cloud_burst_enabled":         job.CloudBurstEnabled,
		"cloud_allow_community_hosts": job.CloudAllowCommunityHosts,
		"cloud_max_instances":         job.CloudMaxInstances,
		"chunk_size_seconds":          job.ChunkSizeSeconds,
		"attack_mode":                 job.AttackMode,
		"engine":                      string(models.NormalizeEngine(job.Engine)),
		"hash_type":                   formattedHashType,
		"effective_keyspace":          job.EffectiveKeyspace,
		"base_keyspace":               job.BaseKeyspace,
		"processed_keyspace":          job.ProcessedKeyspace,
		"dispatched_keyspace":         job.DispatchedKeyspace,
		"dispatched_percent":          dispatchedPercent,
		"searched_percent":            searchedPercent,
		"overall_progress_percent":    overallProgressPercent,
		"multiplication_factor":       job.MultiplicationFactor,
		"increment_mode":              job.IncrementMode,
		"increment_min":               job.IncrementMin,
		"increment_max":               job.IncrementMax,
		"cracked_count":               crackedCount,
		"agent_count":                 agentCount,
		"total_speed":                 totalSpeed,
		"created_at":                  job.CreatedAt.Format(time.RFC3339),
		"updated_at":                  job.UpdatedAt.Format(time.RFC3339),
		"accumulated_run_seconds":     job.AccumulatedRunSeconds,
		"diagnostics":                 h.jobDiagnostics(r.Context(), jobID),
		"tasks":                       taskSummaries,
		"total_tasks":                 totalTasks,
		"wordlist_ids":                job.WordlistIDs,
		"wordlist_names":              wordlistNames,
		"rule_ids":                    job.RuleIDs,
		"rule_names":                  ruleNames,
		"mask":                        job.Mask,
	}

	if job.StartedAt != nil {
		response["started_at"] = job.StartedAt.Format(time.RFC3339)
	}
	if job.RunningSince != nil {
		response["running_since"] = job.RunningSince.Format(time.RFC3339)
	}
	if job.CompletedAt != nil {
		response["completed_at"] = job.CompletedAt.Format(time.RFC3339)
	}
	if job.CrackingCompletedAt != nil {
		response["cracking_completed_at"] = job.CrackingCompletedAt.Format(time.RFC3339)
	}
	if job.ErrorMessage != nil {
		response["error_message"] = *job.ErrorMessage
	}

	// Add preset job details if available
	if job.PresetJobID != nil {
		presetJob, err := h.presetJobRepo.GetByID(ctx, *job.PresetJobID)
		if err == nil {
			response["preset_job"] = map[string]interface{}{
				"id":   presetJob.ID.String(),
				"name": presetJob.Name,
			}
		}
	}

	// Linkable references: client, workflow, creator (one query).
	if enriched, err := h.jobExecRepo.GetByIDWithUser(ctx, jobID); err == nil && enriched != nil {
		var refs JobSummary
		applyJobRefs(&refs, enriched)
		if refs.Client != nil {
			response["client"] = refs.Client
		}
		if refs.Workflow != nil {
			response["workflow"] = refs.Workflow
		}
		if refs.CreatedBy != nil {
			response["created_by"] = refs.CreatedBy
		}
	} else if err != nil {
		debug.Warning("Failed to resolve job references for %s: %v", jobID, err)
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(response); err != nil {
		debug.Error("Failed to encode response: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
	}
}

// checkJobTeamAccess verifies the user has team access to the specified job.
// Returns true if access is granted. Writes an HTTP error and returns false if denied.
func (h *UserJobsHandler) checkJobTeamAccess(w http.ResponseWriter, ctx context.Context, jobID uuid.UUID) bool {
	if middleware.IsTeamsEnabledFromContext(ctx) && !middleware.IsAdminFromContext(ctx) {
		userID, ok := middleware.GetUserIDFromContext(ctx)
		if !ok {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return false
		}
		canAccess, err := h.teamService.CanUserAccessJob(ctx, userID, jobID, false)
		if err != nil || !canAccess {
			http.Error(w, "Job not found", http.StatusNotFound)
			return false
		}
	}
	return true
}

// UpdateJob handles PATCH /api/jobs/{id}
func (h *UserJobsHandler) UpdateJob(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)

	jobID, err := uuid.Parse(vars["id"])
	if err != nil {
		http.Error(w, "Invalid job ID", http.StatusBadRequest)
		return
	}

	// Team access check
	if !h.checkJobTeamAccess(w, ctx, jobID) {
		return
	}

	var update struct {
		Priority         *int `json:"priority"`
		MaxAgents        *int `json:"max_agents"`
		ChunkSizeSeconds *int `json:"chunk_size_seconds"`
	}

	if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	// Track what was updated for the response message
	var updatedFields []string

	// Update job execution
	if update.Priority != nil {
		// Validate priority against system settings
		maxPriority, err := h.systemSettingsRepo.GetMaxJobPriority(ctx)
		if err != nil {
			debug.Error("Failed to get max priority setting: %v", err)
			http.Error(w, "Failed to validate priority", http.StatusInternalServerError)
			return
		}

		if *update.Priority < 0 || *update.Priority > maxPriority {
			http.Error(w, fmt.Sprintf("Priority must be between 0 and %d", maxPriority), http.StatusBadRequest)
			return
		}

		if err := h.jobExecRepo.UpdatePriority(ctx, jobID, *update.Priority); err != nil {
			debug.Error("Failed to update job priority: %v", err)
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
		updatedFields = append(updatedFields, "priority")
	}

	if update.MaxAgents != nil {
		resolvedMaxAgents, err := h.systemSettingsRepo.ResolveMaxAgents(ctx, *update.MaxAgents)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := h.jobExecRepo.UpdateMaxAgents(ctx, jobID, resolvedMaxAgents); err != nil {
			debug.Error("Failed to update job max agents: %v", err)
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
		updatedFields = append(updatedFields, "max agents")
	}

	if update.ChunkSizeSeconds != nil {
		// Validate chunk size
		if *update.ChunkSizeSeconds < 5 {
			http.Error(w, "Chunk size must be at least 5 seconds", http.StatusBadRequest)
			return
		}
		if *update.ChunkSizeSeconds > 86400 {
			http.Error(w, "Chunk size cannot exceed 24 hours (86400 seconds)", http.StatusBadRequest)
			return
		}

		if err := h.jobExecRepo.UpdateChunkSizeSeconds(ctx, jobID, *update.ChunkSizeSeconds); err != nil {
			debug.Error("Failed to update job chunk size: %v", err)
			http.Error(w, "Failed to update chunk size", http.StatusInternalServerError)
			return
		}
		updatedFields = append(updatedFields, "chunk size")
	}

	responseMessage := "Job updated successfully"
	if len(updatedFields) > 0 && update.ChunkSizeSeconds != nil {
		responseMessage = "Job updated successfully. Chunk size changes will take effect on next task creation."
	}

	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]string{
		"message": responseMessage,
	})
}

// RetryJob handles POST /api/jobs/{id}/retry
func (h *UserJobsHandler) RetryJob(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)

	jobID, err := uuid.Parse(vars["id"])
	if err != nil {
		http.Error(w, "Invalid job ID", http.StatusBadRequest)
		return
	}

	// Team access check
	if !h.checkJobTeamAccess(w, ctx, jobID) {
		return
	}

	// Get the job
	job, err := h.jobExecRepo.GetByID(ctx, jobID)
	if err != nil {
		debug.Error("Failed to get job %s: %v", jobID, err)
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}

	// Check if job can be retried
	if job.Status != models.JobExecutionStatusFailed &&
		job.Status != models.JobExecutionStatusCancelled {
		http.Error(w, "Job can only be retried if it's failed or cancelled", http.StatusBadRequest)
		return
	}

	// Reopen the job. This MUST go through ResetToPendingForRetry:
	// UpdateStatus enforces "terminal is terminal" and silently refuses a
	// failed -> pending flip, which is why retry did nothing but still
	// answered 200 for months. Errors here fail the request — a retry that
	// did not reopen the job is not a successful retry.
	if err := h.jobExecRepo.ResetToPendingForRetry(ctx, jobID); err != nil {
		if errors.Is(err, repository.ErrJobNotRetryable) {
			// Lost a race with a status change between the read above and now.
			debug.Warning("RetryJob: job %s no longer retryable: %v", jobID, err)
			http.Error(w, "Job can only be retried if it's failed or cancelled", http.StatusBadRequest)
			return
		}
		debug.Error("Failed to reset job %s for retry: %v", jobID, err)
		http.Error(w, "Failed to retry job", http.StatusInternalServerError)
		return
	}

	// Mark failed/cancelled tasks as pending so they can be retried
	tasks, err := h.jobTaskRepo.GetTasksByJobExecution(ctx, jobID)
	if err == nil {
		for _, task := range tasks {
			if task.Status == models.JobTaskStatusFailed || task.Status == models.JobTaskStatusCancelled {
				if err := h.jobTaskRepo.UpdateStatus(ctx, task.ID, models.JobTaskStatusPending); err != nil {
					debug.Error("Failed to reset task %s status: %v", task.ID, err)
				}
			}
		}
	}

	// Clear this job's benchmark blocklist + failure counters so agents that
	// were sidelined (e.g. by a transient speed-test timeout) are re-benchmarked
	// immediately on retry instead of waiting out the 24h cooldown. This is the
	// "one click to unblock the agents" path. Global blocklist entries are left
	// intact. Best-effort: don't fail the retry if this errors.
	if userID, ok := middleware.GetUserIDFromContext(ctx); ok {
		if cleared, clErr := h.benchmarkRepo.ClearBlocklistForJob(ctx, jobID, userID); clErr != nil {
			debug.Warning("RetryJob: failed to clear benchmark blocklist for job %s: %v", jobID, clErr)
		} else if cleared > 0 {
			debug.Info("RetryJob: cleared %d benchmark blocklist entr(ies) for job %s on retry", cleared, jobID)
		}
	}

	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]string{
		"message": "Job retry initiated successfully",
	})
}

// RetryTask handles POST /api/jobs/{id}/tasks/{taskId}/retry
func (h *UserJobsHandler) RetryTask(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)

	jobID, err := uuid.Parse(vars["id"])
	if err != nil {
		http.Error(w, "Invalid job ID", http.StatusBadRequest)
		return
	}

	// Team access check
	if !h.checkJobTeamAccess(w, ctx, jobID) {
		return
	}

	taskID, err := uuid.Parse(vars["taskId"])
	if err != nil {
		http.Error(w, "Invalid task ID", http.StatusBadRequest)
		return
	}

	// Verify the task belongs to this job
	task, err := h.jobTaskRepo.GetByID(ctx, taskID)
	if err != nil {
		debug.Error("Failed to get task %s: %v", taskID, err)
		http.Error(w, "Task not found", http.StatusNotFound)
		return
	}

	if task.JobExecutionID != jobID {
		http.Error(w, "Task does not belong to this job", http.StatusBadRequest)
		return
	}

	// Check if task is in a state that can be retried
	if task.Status != models.JobTaskStatusFailed {
		http.Error(w, "Only failed tasks can be retried", http.StatusBadRequest)
		return
	}

	// Use the proper ResetTaskForRetry method which handles everything correctly:
	// - Sets status to 'pending' and clears agent assignment
	// - Clears error_message
	// - Increments retry_count
	// - Resets progress fields
	// - Adjusts keyspace in transaction
	if err := h.jobTaskRepo.ResetTaskForRetry(ctx, taskID); err != nil {
		debug.Error("Failed to reset task for retry: %v", err)
		http.Error(w, "Failed to retry task", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]string{
		"message": "Task retry initiated successfully",
		"task_id": taskID.String(),
	})
}

// ForceCompleteJob handles POST /api/jobs/{id}/force-complete
// This is a temporary endpoint to force complete jobs that are stuck
func (h *UserJobsHandler) ForceCompleteJob(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)

	jobID, err := uuid.Parse(vars["id"])
	if err != nil {
		http.Error(w, "Invalid job ID", http.StatusBadRequest)
		return
	}

	// Team access check
	if !h.checkJobTeamAccess(w, ctx, jobID) {
		return
	}

	// Get the job to verify it exists
	_, err = h.jobExecRepo.GetByID(ctx, jobID)
	if err != nil {
		debug.Error("Failed to get job %s: %v", jobID, err)
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}

	// Get all tasks for this job
	tasks, err := h.jobTaskRepo.GetTasksByJobExecution(ctx, jobID)
	if err != nil {
		debug.Error("Failed to get tasks for job %s: %v", jobID, err)
		http.Error(w, "Failed to get tasks", http.StatusInternalServerError)
		return
	}

	// Mark all non-completed/non-failed tasks as completed
	completedCount := 0
	for _, task := range tasks {
		if task.Status != models.JobTaskStatusCompleted && task.Status != models.JobTaskStatusFailed {
			if err := h.jobTaskRepo.UpdateStatus(ctx, task.ID, models.JobTaskStatusCompleted); err != nil {
				debug.Error("Failed to update task %s status: %v", task.ID, err)
				continue
			}
			completedCount++
		}
	}

	// Update job status to completed
	if err := h.jobExecRepo.UpdateStatus(ctx, jobID, models.JobExecutionStatusCompleted); err != nil {
		debug.Error("Failed to update job status: %v", err)
		http.Error(w, "Failed to complete job", http.StatusInternalServerError)
		return
	}

	debug.Info("Force completed job %s: %d tasks marked as completed", jobID, completedCount)

	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"message":         fmt.Sprintf("Job force completed successfully. %d tasks marked as completed.", completedCount),
		"tasks_completed": completedCount,
	})
}

// stopAgentTasks sends stop signals to all agents working on tasks for a job
func (h *UserJobsHandler) stopAgentTasks(ctx context.Context, jobID uuid.UUID) error {
	// Get all tasks for this job
	tasks, err := h.jobTaskRepo.GetTasksByJobExecution(ctx, jobID)
	if err != nil {
		debug.Error("Failed to get tasks for job %s: %v", jobID, err)
		return err
	}

	// Send stop signals to agents working on active tasks
	stoppedCount := 0
	for _, task := range tasks {
		// Only send stop signals for running or assigned tasks
		if task.AgentID != nil && (task.Status == models.JobTaskStatusRunning || task.Status == models.JobTaskStatusAssigned) {
			// Create stop message payload
			stopPayload := map[string]string{
				"task_id": task.ID.String(),
			}
			payloadJSON, err := json.Marshal(stopPayload)
			if err != nil {
				debug.Error("Failed to marshal stop payload for task %s: %v", task.ID, err)
				continue
			}

			// Create the WebSocket message
			stopMsg := map[string]interface{}{
				"type":    "job_stop",
				"payload": json.RawMessage(payloadJSON),
			}

			// Send stop signal to the agent
			if h.wsHandler != nil {
				if err := h.wsHandler.SendMessage(*task.AgentID, stopMsg); err != nil {
					debug.Error("Failed to send stop signal to agent %d for task %s: %v", *task.AgentID, task.ID, err)
				} else {
					debug.Info("Sent stop signal to agent %d for task %s", *task.AgentID, task.ID)
					stoppedCount++
				}
			} else {
				debug.Warning("WebSocket handler not available, cannot send stop signal to agent %d", *task.AgentID)
			}

			// Update task status to cancelled
			if err := h.jobTaskRepo.UpdateStatus(ctx, task.ID, models.JobTaskStatusCancelled); err != nil {
				debug.Error("Failed to update task %s status to cancelled: %v", task.ID, err)
			}
		}
	}

	debug.Info("Sent stop signals for %d tasks of job %s", stoppedCount, jobID)
	return nil
}

// DeleteJob handles DELETE /api/jobs/{id}
func (h *UserJobsHandler) DeleteJob(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)

	jobID, err := uuid.Parse(vars["id"])
	if err != nil {
		http.Error(w, "Invalid job ID", http.StatusBadRequest)
		return
	}

	// Team access check
	if !h.checkJobTeamAccess(w, ctx, jobID) {
		return
	}

	// Stop all agents working on this job's tasks. Each agent's StopJob runs
	// cleanupEphemeralWordlists, so agent-local __eph__ copies are removed here (GH #40).
	if err := h.stopAgentTasks(ctx, jobID); err != nil {
		debug.Error("Failed to stop agent tasks for job %s: %v", jobID, err)
		// Continue with deletion even if we couldn't stop all tasks
	}

	// Remove any ephemeral (__eph__) filtered wordlists owned by this job BEFORE deleting
	// the job row. The wordlists.owner_job_id FK is ON DELETE CASCADE, so deleting the job
	// first would drop the wordlist row and orphan its file on disk (GH #40).
	if err := h.jobExecutionService.CleanupEphemeralWordlistsForJob(ctx, jobID); err != nil {
		debug.Error("Failed to clean up ephemeral wordlists for job %s: %v", jobID, err)
		// Continue with deletion; this is best-effort cleanup
	}

	// Delete job execution record (cascade deletes tasks)
	if err := h.jobExecRepo.Delete(ctx, jobID); err != nil {
		debug.Error("Failed to delete job %s: %v", jobID, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	debug.Info("Successfully deleted job %s", jobID)
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]string{
		"message": "Job deleted successfully",
	})
}

// DeleteFinishedJobs handles DELETE /api/jobs/finished
func (h *UserJobsHandler) DeleteFinishedJobs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Sweep ephemeral (__eph__) filtered wordlists owned by terminal jobs first, so the
	// bulk cascade delete below doesn't orphan their files on disk (GH #40).
	// This sweep is intentionally global: it only removes job-owned temporary wordlists that
	// are already slated for deletion and exposes no data.
	if h.jobExecutionService != nil {
		if err := h.jobExecutionService.SweepEphemeralWordlists(ctx); err != nil {
			debug.Error("Failed to sweep ephemeral wordlists before deleting finished jobs: %v", err)
			// Continue; best-effort cleanup
		}
	}

	// Delete finished jobs. With Multi-Team Mode on, non-admins only clear jobs on hashlists
	// their teams can access; an empty team list deletes nothing (GH #100).
	var (
		deletedCount int
		err          error
	)
	if middleware.IsTeamsEnabledFromContext(ctx) && !middleware.IsAdminFromContext(ctx) {
		deletedCount, err = h.jobExecRepo.DeleteFinishedForTeams(ctx, middleware.GetUserTeamIDsFromContext(ctx))
	} else {
		deletedCount, err = h.jobExecRepo.DeleteFinished(ctx)
	}
	if err != nil {
		debug.Error("Failed to delete finished jobs: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"message":       "Finished jobs deleted successfully",
		"deleted_count": deletedCount,
	})
}

// ArchiveJob handles POST /api/jobs/{id}/archive
func (h *UserJobsHandler) ArchiveJob(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)

	jobID, err := uuid.Parse(vars["id"])
	if err != nil {
		http.Error(w, "Invalid job ID", http.StatusBadRequest)
		return
	}

	// Team access check (404 on deny, mirrors DeleteJob)
	if !h.checkJobTeamAccess(w, ctx, jobID) {
		return
	}

	// Check if job has active tasks
	hasActive, err := h.jobExecRepo.HasActiveTasks(ctx, jobID)
	if err != nil {
		debug.Error("Failed to check active tasks for job %s: %v", jobID, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	if hasActive {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]string{
			"error": "Cannot archive job with active tasks",
		})
		return
	}

	err = h.jobExecRepo.ArchiveJob(ctx, jobID)
	if err != nil {
		debug.Error("Failed to archive job %s: %v", jobID, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"message": "Job archived successfully",
	})
}

// UnarchiveJob handles POST /api/jobs/{id}/unarchive
func (h *UserJobsHandler) UnarchiveJob(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)

	jobID, err := uuid.Parse(vars["id"])
	if err != nil {
		http.Error(w, "Invalid job ID", http.StatusBadRequest)
		return
	}

	// Team access check (404 on deny, mirrors DeleteJob)
	if !h.checkJobTeamAccess(w, ctx, jobID) {
		return
	}

	err = h.jobExecRepo.UnarchiveJob(ctx, jobID)
	if err != nil {
		debug.Error("Failed to unarchive job %s: %v", jobID, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"message": "Job unarchived successfully",
	})
}

// GetAvailablePresetJobs handles GET /api/hashlists/{id}/available-jobs
func (h *UserJobsHandler) GetAvailablePresetJobs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)

	hashlistID, err := strconv.ParseInt(vars["id"], 10, 64)
	if err != nil {
		http.Error(w, "Invalid hashlist ID", http.StatusBadRequest)
		return
	}

	// Verify the hashlist exists
	_, err = h.hashlistRepo.GetByID(ctx, hashlistID)
	if err != nil {
		debug.Error("Failed to get hashlist %d: %v", hashlistID, err)
		http.Error(w, "Hashlist not found", http.StatusNotFound)
		return
	}

	// Get all preset jobs
	presetJobs, err := h.presetJobRepo.List(ctx)
	if err != nil {
		debug.Error("Failed to list preset jobs: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	// Get all workflows
	workflows, err := h.workflowRepo.ListWorkflows(ctx)
	if err != nil {
		debug.Error("Failed to list workflows: %v", err)
		// Don't fail, just log and continue with empty workflows
		workflows = []models.JobWorkflow{}
	}

	// Get wordlists, rules, and binary versions for form data
	wordlists, err := h.wordlistStore.ListWordlists(ctx, map[string]interface{}{})
	if err != nil {
		debug.Error("Failed to list wordlists: %v", err)
		wordlists = []*models.Wordlist{}
	}

	rules, err := h.ruleStore.ListRules(ctx, nil)
	if err != nil {
		debug.Error("Failed to list rules: %v", err)
		rules = []*models.Rule{}
	}

	binaries, err := h.binaryStore.ListVersions(ctx, map[string]interface{}{"is_active": true})
	if err != nil {
		debug.Error("Failed to list binaries: %v", err)
		binaries = []*binary.BinaryVersion{}
	}

	// Format preset jobs
	availableJobs := make([]map[string]interface{}, 0)
	for _, job := range presetJobs {
		availableJobs = append(availableJobs, map[string]interface{}{
			"id":                           job.ID.String(),
			"name":                         job.Name,
			"priority":                     job.Priority,
			"attack_mode":                  job.AttackMode,
			"wordlist_ids":                 job.WordlistIDs,
			"rule_ids":                     job.RuleIDs,
			"mask":                         job.Mask,
			"allow_high_priority_override": job.AllowHighPriorityOverride,
			// Keyspace so the create-job UI can show how big a preset is.
			// effective_keyspace (base × rules × salts) is the meaningful number;
			// keyspace is the base, and is_accurate_keyspace says whether the
			// effective value came from hashcat --total-candidates or an estimate.
			"keyspace":             job.Keyspace,
			"effective_keyspace":   job.EffectiveKeyspace,
			"is_accurate_keyspace": job.IsAccurateKeyspace,
			// Engine so the create-job UI can badge a John preset distinctly from a
			// hashcat one (the preset-list looked identical before). Empty/"hashcat"
			// for every pre-John preset.
			"engine":         job.Engine,
			"engine_options": job.EngineOptions,
		})
	}

	// Format workflows with their steps
	formattedWorkflows := make([]map[string]interface{}, 0)
	for _, workflow := range workflows {
		// Get workflow steps
		steps, err := h.workflowRepo.GetWorkflowSteps(ctx, workflow.ID)
		if err != nil {
			debug.Error("Failed to get workflow steps for %s: %v", workflow.ID, err)
			steps = []models.JobWorkflowStep{}
		}

		// Format steps with preset job names and check for high priority override
		formattedSteps := make([]map[string]interface{}, 0)
		hasHighPriorityOverride := false
		loopbackStepCount := 0
		for _, step := range steps {
			// Get preset job for this step
			presetJob, err := h.presetJobRepo.GetByID(ctx, step.PresetJobID)
			stepData := map[string]interface{}{
				"id":               step.ID,
				"preset_job_id":    step.PresetJobID.String(),
				"step_order":       step.StepOrder,
				"loopback_enabled": step.LoopbackEnabled,
			}
			if err == nil && presetJob != nil {
				stepData["preset_job_name"] = presetJob.Name
				stepData["allow_high_priority_override"] = presetJob.AllowHighPriorityOverride
				// Engine so the workflows tab can badge a John step (mirrors the
				// per-step engine badge in the workflow editor). Empty/"hashcat"
				// for every pre-John step.
				stepData["preset_job_engine"] = presetJob.Engine
				// Check if this preset job has high priority override
				if presetJob.AllowHighPriorityOverride {
					hasHighPriorityOverride = true
				}

				// Resolve loopback eligibility server-side (GH #78) rather than shipping raw
				// attack_mode/rule_ids for the dialog to re-derive: IsMutatableAttack stays
				// the single source of truth for the rule.
				loopbackEffective := (workflow.LoopbackAllEligible || step.LoopbackEnabled) &&
					models.IsMutatableAttack(presetJob.AttackMode, presetJob.RuleIDs)
				stepData["loopback_effective"] = loopbackEffective
				if loopbackEffective {
					loopbackStepCount++
				}
			}
			formattedSteps = append(formattedSteps, stepData)
		}

		formattedWorkflows = append(formattedWorkflows, map[string]interface{}{
			"id":                         workflow.ID.String(),
			"name":                       workflow.Name,
			"steps":                      formattedSteps,
			"has_high_priority_override": hasHighPriorityOverride,
			"loopback_all_eligible":      workflow.LoopbackAllEligible,
			"loopback_step_count":        loopbackStepCount,
		})
	}

	// Format form data
	formData := map[string]interface{}{
		"wordlists":       formatWordlists(wordlists),
		"rules":           formatRules(rules),
		"binary_versions": formatBinaries(binaries),
	}

	// Get hashlist to check for client
	hashlist, err := h.hashlistRepo.GetByID(ctx, hashlistID)
	if err != nil {
		debug.Warning("Failed to get hashlist for client resources: %v", err)
	}

	// Add client resources if hashlist has a client
	if hashlist != nil && hashlist.ClientID != uuid.Nil {
		// Get client potfile if enabled
		if h.clientPotfileRepo != nil {
			potfile, err := h.clientPotfileRepo.GetByClientID(ctx, hashlist.ClientID)
			if err == nil && potfile != nil && potfile.LineCount > 0 {
				formData["client_potfile"] = map[string]interface{}{
					"id":         potfile.ID,
					"client_id":  potfile.ClientID.String(),
					"file_size":  potfile.FileSize,
					"line_count": potfile.LineCount,
				}
			}
		}

		// Get client wordlists
		if h.clientWordlistManager != nil {
			clientWordlists, err := h.clientWordlistManager.List(ctx, hashlist.ClientID)
			if err == nil && len(clientWordlists) > 0 {
				formattedClientWordlists := make([]map[string]interface{}, 0, len(clientWordlists))
				for _, wl := range clientWordlists {
					formattedClientWordlists = append(formattedClientWordlists, map[string]interface{}{
						"id":         wl.ID.String(),
						"client_id":  wl.ClientID.String(),
						"file_name":  wl.FileName,
						"file_size":  wl.FileSize,
						"line_count": wl.LineCount,
					})
				}
				formData["client_wordlists"] = formattedClientWordlists
			}
		}
	}

	// Return the expected structure
	response := map[string]interface{}{
		"preset_jobs": availableJobs,
		"workflows":   formattedWorkflows,
		"form_data":   formData,
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// Helper functions to format data
func formatWordlists(wordlists []*models.Wordlist) []map[string]interface{} {
	result := make([]map[string]interface{}, 0, len(wordlists))
	for _, w := range wordlists {
		result = append(result, map[string]interface{}{
			"id":        w.ID,
			"name":      w.Name,
			"file_size": w.FileSize,
		})
	}
	return result
}

func formatRules(rules []*models.Rule) []map[string]interface{} {
	result := make([]map[string]interface{}, 0, len(rules))
	for _, r := range rules {
		result = append(result, map[string]interface{}{
			"id":         r.ID,
			"name":       r.Name,
			"rule_count": r.RuleCount,
			// rule_type lets the create form filter rules by the selected engine
			// (mirrors formatBinaries' "type"). Populated by ruleStore.ListRules.
			"rule_type": r.RuleType,
		})
	}
	return result
}

func formatBinaries(binaries []*binary.BinaryVersion) []map[string]interface{} {
	result := make([]map[string]interface{}, 0, len(binaries))
	for _, b := range binaries {
		result = append(result, map[string]interface{}{
			"id":      b.ID,
			"version": b.FileName,
			"type":    string(b.BinaryType),
		})
	}
	return result
}

// ListUserJobs handles GET /api/user/jobs with pagination and filtering (filtered by authenticated user)
func (h *UserJobsHandler) ListUserJobs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Get user ID from context
	userID, ok := ctx.Value("user_id").(string)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	// Parse query parameters
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}

	pageSize, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	if pageSize < 1 || pageSize > 200 {
		pageSize = 25
	}

	// Parse filters
	status := r.URL.Query().Get("status")
	priorityStr := r.URL.Query().Get("priority")
	search := r.URL.Query().Get("search")

	var priority *int
	if priorityStr != "" {
		p, err := strconv.Atoi(priorityStr)
		if err == nil && p >= 1 && p <= 10 {
			priority = &p
		}
	}

	// Create filter with user ID
	filter := repository.JobFilter{
		Status:   &status,
		Priority: priority,
		Search:   &search,
		UserID:   &userID,
	}

	// Apply team filter when teams are enabled
	filter.TeamsEnabled, filter.TeamIDs = jobListTeamFilter(ctx, r)

	// Get jobs with filters and user information
	jobsWithUser, err := h.jobExecRepo.ListWithFiltersAndUser(ctx, pageSize, (page-1)*pageSize, filter)
	if err != nil {
		debug.Error("Failed to list user jobs: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	// Get total count with filters
	total, err := h.jobExecRepo.GetFilteredCount(ctx, filter)
	if err != nil {
		debug.Error("Failed to get user job count: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	// Get status counts for this user (filtered by team when applicable)
	var statusCounts map[string]int
	if len(filter.TeamIDs) > 0 {
		statusCounts, err = h.jobExecRepo.GetStatusCountsFiltered(ctx, filter)
	} else {
		statusCounts, err = h.jobExecRepo.GetStatusCountsForUser(ctx, userID)
	}
	if err != nil {
		debug.Error("Failed to get user status counts: %v", err)
		// Don't fail the request, just log the error
		statusCounts = make(map[string]int)
	}

	// Convert to job summaries (reuse the same logic as ListJobs)
	// Batch-load the page's hashlists and tasks in one query each to avoid an N+1
	// (previously two queries per job, which is why the UI poll was throttled to 5s).
	hashlistIDs := make([]int64, 0, len(jobsWithUser))
	jobIDs := make([]uuid.UUID, 0, len(jobsWithUser))
	for _, jw := range jobsWithUser {
		hashlistIDs = append(hashlistIDs, jw.JobExecution.HashlistID)
		jobIDs = append(jobIDs, jw.JobExecution.ID)
	}
	hashlistsByID, err := h.hashlistRepo.GetByIDs(ctx, hashlistIDs)
	if err != nil {
		debug.Error("Failed to batch-load hashlists: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	tasksByJob, err := h.jobTaskRepo.GetTasksByJobExecutions(ctx, jobIDs)
	if err != nil {
		debug.Error("Failed to batch-load tasks: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	summaries := make([]JobSummary, 0, len(jobsWithUser))
	for _, jobWithUser := range jobsWithUser {
		job := jobWithUser.JobExecution
		// Hashlist + tasks from the batch loads above (nil-safe: absent = skip / no tasks).
		hashlist, ok := hashlistsByID[job.HashlistID]
		if !ok {
			debug.Error("Hashlist %d not found for job %s", job.HashlistID, job.ID)
			continue
		}
		tasks := tasksByJob[job.ID]

		// Calculate metrics
		var agentCount int
		var totalSpeed int64
		var crackedCount int
		var keyspaceSearched int64
		// Note: keyspaceDispatched removed - use job.DispatchedKeyspace instead (calculated by job_progress_calculation_service)

		for _, task := range tasks {
			if task.Status == models.JobTaskStatusRunning {
				agentCount++
				if task.BenchmarkSpeed != nil {
					totalSpeed += *task.BenchmarkSpeed
				}
			}
			crackedCount += task.CrackCount
			keyspaceSearched += task.KeyspaceProcessed
		}

		// Calculate percentages using effective keyspace when available
		dispatchedPercent := 0.0
		searchedPercent := 0.0
		overallProgressPercent := 0.0

		// Use effective keyspace if available, otherwise fall back to total keyspace.
		// keyspaceForProgress is used only as a float divisor below, so reduce to int64.
		var keyspaceForProgress int64
		if job.EffectiveKeyspace != nil && job.EffectiveKeyspace.IsPositive() {
			keyspaceForProgress = job.EffectiveKeyspace.Int64()
		} else {
			keyspaceForProgress = 0
		}

		if keyspaceForProgress > 0 {
			// Use the pre-calculated dispatched_keyspace from job_progress_calculation_service
			// which correctly handles effective keyspace for keyspace-split jobs.
			searchedPercent = float64(job.ProcessedKeyspace.Int64()) / float64(keyspaceForProgress) * 100
			dispatchedPercent = float64(job.DispatchedKeyspace.Int64()) / float64(keyspaceForProgress) * 100

			// Cap percentages at 100%
			if dispatchedPercent > 100 {
				dispatchedPercent = 100
			}
			if searchedPercent > 100 {
				searchedPercent = 100
			}

			// Overall progress is the searched percentage
			overallProgressPercent = searchedPercent
		}

		// Use the backend-calculated overall progress if available and more accurate
		if job.OverallProgressPercent > 0 {
			overallProgressPercent = job.OverallProgressPercent
			// For consistency, use this for searched percentage too
			searchedPercent = overallProgressPercent
		}

		processedKeyspace := job.ProcessedKeyspace
		dispatchedKeyspace := job.DispatchedKeyspace
		summary := JobSummary{
			ID:                     job.ID.String(),
			Name:                   getJobName(job, hashlist),
			HashlistID:             job.HashlistID,
			HashlistName:           hashlist.Name,
			PresetJobName:          jobWithUser.PresetJobName,
			Status:                 string(job.Status),
			Priority:               job.Priority,
			MaxAgents:              job.MaxAgents,
			DispatchedPercent:      dispatchedPercent,
			SearchedPercent:        searchedPercent,
			CrackedCount:           crackedCount,
			AgentCount:             agentCount,
			TotalSpeed:             totalSpeed,
			CreatedAt:              job.CreatedAt.Format(time.RFC3339),
			UpdatedAt:              job.UpdatedAt.Format(time.RFC3339),
			ErrorMessage:           job.ErrorMessage,
			CreatedByUsername:      jobWithUser.CreatedByUsername,
			EffectiveKeyspace:      job.EffectiveKeyspace,
			MultiplicationFactor:   job.MultiplicationFactor,
			ProcessedKeyspace:      &processedKeyspace,
			DispatchedKeyspace:     &dispatchedKeyspace,
			OverallProgressPercent: overallProgressPercent,
			Engine:                 string(models.NormalizeEngine(job.Engine)),
		}

		applyJobRefs(&summary, &jobWithUser)

		// Add completed time if present
		if job.CompletedAt != nil {
			completedAtStr := job.CompletedAt.Format(time.RFC3339)
			summary.CompletedAt = &completedAtStr
		}

		summaries = append(summaries, summary)
	}

	// Create response
	response := map[string]interface{}{
		"jobs":          summaries,
		"total":         total,
		"page":          page,
		"page_size":     pageSize,
		"total_pages":   (total + pageSize - 1) / pageSize,
		"status_counts": statusCounts,
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(response); err != nil {
		debug.Error("Failed to encode response: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
	}
}

// GetJobLayers returns all increment layers for a job with statistics
func (h *UserJobsHandler) GetJobLayers(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	jobIDStr := vars["id"]

	jobID, err := uuid.Parse(jobIDStr)
	if err != nil {
		http.Error(w, "Invalid job ID", http.StatusBadRequest)
		return
	}

	// Team access check
	if !h.checkJobTeamAccess(w, r.Context(), jobID) {
		return
	}

	// Get the job to verify it exists and user has access
	job, err := h.jobExecRepo.GetByID(r.Context(), jobID)
	if err != nil {
		debug.Error("Failed to get job: %v", err)
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}

	// Check if this is an increment mode job
	if job.IncrementMode == "" || job.IncrementMode == "off" {
		http.Error(w, "Job is not an increment mode job", http.StatusBadRequest)
		return
	}

	// Get layers with stats
	layers, err := h.jobIncrementLayerRepo.GetLayersWithStats(r.Context(), jobID)
	if err != nil {
		debug.Error("Failed to get job layers: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(layers); err != nil {
		debug.Error("Failed to encode response: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
	}
}

// GetJobLayerTasks returns all tasks for a specific increment layer
func (h *UserJobsHandler) GetJobLayerTasks(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	jobIDStr := vars["id"]
	layerIDStr := vars["layer_id"]

	jobID, err := uuid.Parse(jobIDStr)
	if err != nil {
		http.Error(w, "Invalid job ID", http.StatusBadRequest)
		return
	}

	// Team access check
	if !h.checkJobTeamAccess(w, r.Context(), jobID) {
		return
	}

	layerID, err := uuid.Parse(layerIDStr)
	if err != nil {
		http.Error(w, "Invalid layer ID", http.StatusBadRequest)
		return
	}

	// Verify the layer belongs to this job
	layer, err := h.jobIncrementLayerRepo.GetByID(r.Context(), layerID)
	if err != nil {
		debug.Error("Failed to get layer: %v", err)
		http.Error(w, "Layer not found", http.StatusNotFound)
		return
	}

	if layer.JobExecutionID != jobID {
		http.Error(w, "Layer does not belong to this job", http.StatusBadRequest)
		return
	}

	// Get all tasks for the job
	tasks, err := h.jobTaskRepo.GetTasksByJobExecution(r.Context(), jobID)
	if err != nil {
		debug.Error("Failed to get tasks: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	// Filter tasks for this layer
	var layerTasks []models.JobTask
	for _, task := range tasks {
		if task.IncrementLayerID != nil && *task.IncrementLayerID == layerID {
			layerTasks = append(layerTasks, task)
		}
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(layerTasks); err != nil {
		debug.Error("Failed to encode response: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
	}
}

// blocklistEntryDTO is the shape returned to the /jobs/{id} UI panel. Includes
// joined agent name and failure-attempt details for at-a-glance triage.
type blocklistEntryDTO struct {
	ID             string     `json:"id"`
	AgentID        int        `json:"agent_id"`
	AgentName      *string    `json:"agent_name,omitempty"`
	JobExecutionID *string    `json:"job_execution_id,omitempty"`
	AttackMode     int        `json:"attack_mode"`
	HashType       int        `json:"hash_type"`
	Reason         string     `json:"reason"`
	ExpiresAt      time.Time  `json:"expires_at"`
	CreatedAt      time.Time  `json:"created_at"`
	FailureCount   *int       `json:"failure_count,omitempty"`
	LastError      *string    `json:"last_error,omitempty"`
	ClearedAt      *time.Time `json:"cleared_at,omitempty"`
}

// GetBenchmarkBlocklist handles GET /api/jobs/{id}/benchmark-blocklist.
// Returns every active blocklist entry whose scope covers this job — either
// job-scoped entries for this job OR global entries matching the same
// (hash_type, attack_mode). The panel lists these so the operator can see why
// a job is stalled and which agents are in cooldown.
func (h *UserJobsHandler) GetBenchmarkBlocklist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	jobID, err := uuid.Parse(mux.Vars(r)["id"])
	if err != nil {
		http.Error(w, "Invalid job ID", http.StatusBadRequest)
		return
	}
	if !h.checkJobTeamAccess(w, ctx, jobID) {
		return
	}

	entries, err := h.benchmarkRepo.ListBlocklistForJob(ctx, jobID)
	if err != nil {
		debug.Error("ListBlocklistForJob(%s): %v", jobID, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	out := make([]blocklistEntryDTO, 0, len(entries))
	for _, e := range entries {
		var jobIDStr *string
		if e.JobExecutionID != nil {
			s := e.JobExecutionID.String()
			jobIDStr = &s
		}
		out = append(out, blocklistEntryDTO{
			ID:             e.ID.String(),
			AgentID:        e.AgentID,
			AgentName:      e.AgentName,
			JobExecutionID: jobIDStr,
			AttackMode:     int(e.AttackMode),
			HashType:       e.HashType,
			Reason:         e.Reason,
			ExpiresAt:      e.ExpiresAt,
			CreatedAt:      e.CreatedAt,
			FailureCount:   e.FailureCount,
			LastError:      e.LastError,
			ClearedAt:      e.ClearedAt,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(out); err != nil {
		debug.Error("encode blocklist response: %v", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
	}
}

// ClearBenchmarkBlocklistEntry handles
// POST /api/jobs/{id}/benchmark-blocklist/{entryID}/clear.
// Marks the entry as cleared by the calling user so the scheduler can retry
// the (agent, hash_type, attack_mode) combination on the next cycle.
func (h *UserJobsHandler) ClearBenchmarkBlocklistEntry(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)
	jobID, err := uuid.Parse(vars["id"])
	if err != nil {
		http.Error(w, "Invalid job ID", http.StatusBadRequest)
		return
	}
	if !h.checkJobTeamAccess(w, ctx, jobID) {
		return
	}
	entryID, err := uuid.Parse(vars["entryID"])
	if err != nil {
		http.Error(w, "Invalid entry ID", http.StatusBadRequest)
		return
	}

	userID, ok := middleware.GetUserIDFromContext(ctx)
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	// Entries are cleared only within the job the caller was authorised for; global entries
	// (no job) require admin. Anything else is reported as not found (GH #100).
	allowGlobal := middleware.IsAdminFromContext(ctx)
	if err := h.benchmarkRepo.ClearBlocklistEntry(ctx, entryID, jobID, userID, allowGlobal); err != nil {
		// ClearBlocklistEntry returns sql.ErrNoRows when the entry is already
		// cleared, doesn't exist, or is not scoped to this job — treat all as
		// 404 so the UI can refresh the list.
		debug.Warning("ClearBlocklistEntry(%s): %v", entryID, err)
		http.Error(w, "Entry not found or already cleared", http.StatusNotFound)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// jobListTeamFilter returns the team restriction for a job list request.
//
// With teams disabled there is none. Otherwise ?team_id= narrows to that team
// when the caller is an admin or a member. A missing, malformed or foreign
// team_id falls back to the caller's own teams (empty = nothing), so a
// non-admin can never widen their view. Admins are unrestricted unless they
// pass ?scope=teams, which limits them to their own memberships as well.
func jobListTeamFilter(ctx context.Context, r *http.Request) (bool, []uuid.UUID) {
	// Delegates to the shared authorization chokepoint; kept as a thin wrapper so the
	// existing job_list_team_filter_test exercises the chokepoint through it.
	return middleware.ResolveRequestTeamScope(ctx, r)
}
