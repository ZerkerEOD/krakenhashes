package services

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/binary"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/binary/version"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/john"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/storagepaths"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/google/uuid"
)

// JobExecutionService handles job execution orchestration
type JobExecutionService struct {
	db                       *db.DB // Store db connection for notification service
	jobExecRepo              *repository.JobExecutionRepository
	jobTaskRepo              *repository.JobTaskRepository
	jobIncrementLayerRepo    *repository.JobIncrementLayerRepository
	presetIncrementLayerRepo *repository.PresetIncrementLayerRepository
	benchmarkRepo            *repository.BenchmarkRepository
	agentHashlistRepo        *repository.AgentHashlistRepository
	agentRepo                *repository.AgentRepository
	deviceRepo               *repository.AgentDeviceRepository
	presetJobRepo            repository.PresetJobRepository
	hashlistRepo             *repository.HashListRepository
	hashTypeRepo             *repository.HashTypeRepository
	systemSettingsRepo       *repository.SystemSettingsRepository
	fileRepo                 *repository.FileRepository
	scheduleRepo             *repository.AgentScheduleRepository
	binaryManager            binary.Manager
	assocWordlistRepo        *repository.AssociationWordlistRepository
	clientWordlistRepo       *repository.ClientWordlistRepository
	clientPotfileRepo        *repository.ClientPotfileRepository

	// Configuration paths
	hashcatBinaryPath string
	dataDirectory     string
}

// NewJobExecutionService creates a new job execution service
func NewJobExecutionService(
	database *db.DB,
	jobExecRepo *repository.JobExecutionRepository,
	jobTaskRepo *repository.JobTaskRepository,
	jobIncrementLayerRepo *repository.JobIncrementLayerRepository,
	presetIncrementLayerRepo *repository.PresetIncrementLayerRepository,
	benchmarkRepo *repository.BenchmarkRepository,
	agentHashlistRepo *repository.AgentHashlistRepository,
	agentRepo *repository.AgentRepository,
	deviceRepo *repository.AgentDeviceRepository,
	presetJobRepo repository.PresetJobRepository,
	hashlistRepo *repository.HashListRepository,
	hashTypeRepo *repository.HashTypeRepository,
	systemSettingsRepo *repository.SystemSettingsRepository,
	fileRepo *repository.FileRepository,
	scheduleRepo *repository.AgentScheduleRepository,
	binaryManager binary.Manager,
	assocWordlistRepo *repository.AssociationWordlistRepository,
	clientWordlistRepo *repository.ClientWordlistRepository,
	clientPotfileRepo *repository.ClientPotfileRepository,
	hashcatBinaryPath string,
	dataDirectory string,
) *JobExecutionService {
	debug.Log("Creating JobExecutionService", map[string]interface{}{
		"data_directory": dataDirectory,
		"is_absolute":    filepath.IsAbs(dataDirectory),
	})

	return &JobExecutionService{
		db:                       database,
		jobExecRepo:              jobExecRepo,
		jobTaskRepo:              jobTaskRepo,
		jobIncrementLayerRepo:    jobIncrementLayerRepo,
		presetIncrementLayerRepo: presetIncrementLayerRepo,
		benchmarkRepo:            benchmarkRepo,
		agentHashlistRepo:        agentHashlistRepo,
		agentRepo:                agentRepo,
		deviceRepo:               deviceRepo,
		presetJobRepo:            presetJobRepo,
		hashlistRepo:             hashlistRepo,
		hashTypeRepo:             hashTypeRepo,
		systemSettingsRepo:       systemSettingsRepo,
		fileRepo:                 fileRepo,
		scheduleRepo:             scheduleRepo,
		binaryManager:            binaryManager,
		assocWordlistRepo:        assocWordlistRepo,
		clientWordlistRepo:       clientWordlistRepo,
		clientPotfileRepo:        clientPotfileRepo,
		hashcatBinaryPath:        hashcatBinaryPath,
		dataDirectory:            dataDirectory,
	}
}

// GetFreshEffectiveKeyspace fetches the current effective_keyspace from the database.
// This is needed because in-memory JobExecution objects may be stale after benchmark updates.
func (s *JobExecutionService) GetFreshEffectiveKeyspace(ctx context.Context, jobID uuid.UUID, layerID *uuid.UUID) (models.BigInt, error) {
	if layerID != nil {
		// For increment layers, fetch from job_increment_layers table
		layer, err := s.jobIncrementLayerRepo.GetByID(ctx, *layerID)
		if err != nil {
			return models.BigInt{}, fmt.Errorf("failed to fetch increment layer: %w", err)
		}
		if layer != nil && layer.EffectiveKeyspace != nil {
			return *layer.EffectiveKeyspace, nil
		}
		return models.BigInt{}, nil
	}

	// For regular jobs, fetch from job_executions table
	job, err := s.jobExecRepo.GetByID(ctx, jobID)
	if err != nil {
		return models.BigInt{}, fmt.Errorf("failed to fetch job execution: %w", err)
	}
	if job != nil && job.EffectiveKeyspace != nil {
		return *job.EffectiveKeyspace, nil
	}
	return models.BigInt{}, nil
}

// GetHashTypeByID retrieves a hash type by its ID.
// Used for salt-aware chunk calculations.
func (s *JobExecutionService) GetHashTypeByID(ctx context.Context, hashTypeID int) (*models.HashType, error) {
	if s.hashTypeRepo == nil {
		return nil, fmt.Errorf("hash type repository not initialized")
	}
	return s.hashTypeRepo.GetByID(ctx, hashTypeID)
}

// resolveBinaryVersionPattern resolves a version pattern string to an actual
// hashcat binary ID for server-side execution (keyspace calculation and other
// operations that run hashcat on the backend). engine is the engine of the
// job/preset being probed; a non-hashcat engine returns
// ErrServerBinaryHashcatOnly (see resolveServerBinaryPattern).
func (s *JobExecutionService) resolveBinaryVersionPattern(ctx context.Context, engine models.BinaryType, pattern string) (int64, error) {
	return resolveServerBinaryPattern(ctx, s.binaryManager, engine, pattern)
}

// CustomJobConfig contains the configuration for a custom job
type CustomJobConfig struct {
	Name                      string
	WordlistIDs               models.IDArray
	RuleIDs                   models.IDArray
	AttackMode                models.AttackMode
	Mask                      string
	CustomCharsets            models.CustomCharsets
	CustomCharsetFiles        models.CustomCharsetFiles
	HexCharset                bool
	Priority                  int
	MaxAgents                 int
	BinaryVersion             string // Version pattern (e.g., "default", "7.x", "7.1.2")
	AllowHighPriorityOverride bool
	ChunkSizeSeconds          int
	IncrementMode             string
	IncrementMin              *int
	IncrementMax              *int
	AssociationWordlistID     *uuid.UUID // For association attacks (-a 9)
	AdditionalArgs            *string    // Additional hashcat arguments

	// CloudBurstEnabled opts this job into renting paid GPU capacity, and
	// CloudMaxInstances caps that concurrency separately from MaxAgents (which
	// governs only the shared on-prem pool). Off by default.
	CloudBurstEnabled bool
	CloudMaxInstances *int
	// CloudAllowCommunityHosts opts this job onto peer-operated hardware
	// (Vast.ai, RunPod Community), where the host's owner has root over the
	// container. Independent of CloudBurstEnabled: a job may legitimately burst
	// to SOC 2 capacity while never touching someone else's machine.
	CloudAllowCommunityHosts bool

	// Engine is the cracking engine (hashcat or john); empty means hashcat.
	// EngineOptions holds engine-specific settings and must be empty for
	// hashcat. Both are checked by ValidateJobEngine in CreatePreparingJob.
	Engine        models.BinaryType
	EngineOptions models.EngineOptions
}

// validateJobEngineForHashType loads the hash type a job will crack and runs
// ValidateJobEngine against it. A failure to load the hash type is returned as
// an internal error, not as invalid input.
func (s *JobExecutionService) validateJobEngineForHashType(ctx context.Context, engine models.BinaryType, opts models.EngineOptions, hashTypeID int) error {
	hashType, err := s.GetHashTypeByID(ctx, hashTypeID)
	if err != nil {
		return fmt.Errorf("failed to get hash type %d for engine check: %w", hashTypeID, err)
	}
	return ValidateJobEngine(ctx, engine, opts, hashType, NewJohnAvailabilityCheck(s.binaryManager))
}

// CreateJobExecution creates a new job execution from a preset job and hashlist
func (s *JobExecutionService) CreateJobExecution(ctx context.Context, presetJobID uuid.UUID, hashlistID int64, createdBy *uuid.UUID, customJobName string) (*models.JobExecution, error) {
	debug.Log("Creating job execution", map[string]interface{}{
		"preset_job_id": presetJobID,
		"hashlist_id":   hashlistID,
	})

	// Get the preset job
	presetJob, err := s.presetJobRepo.GetByID(ctx, presetJobID)
	if err != nil {
		return nil, fmt.Errorf("failed to get preset job: %w", err)
	}

	// Get the hashlist. Loaded before the keyspace refresh below so the engine
	// check can reject an unsupported engine/hash type pairing before any
	// keyspace work runs.
	hashlist, err := s.hashlistRepo.GetByID(ctx, hashlistID)
	if err != nil {
		return nil, fmt.Errorf("failed to get hashlist: %w", err)
	}

	// The job inherits the preset's engine; check it against the hashlist's
	// hash type. Errors wrap models.ErrInvalidInput (a 400 for the caller).
	engine := models.NormalizeEngine(presetJob.Engine)
	if err := s.validateJobEngineForHashType(ctx, engine, presetJob.EngineOptions, hashlist.HashTypeID); err != nil {
		return nil, err
	}

	// Refresh the preset's keyspace if stale BEFORE reading its pre-calculated
	// values below. This runs hashcat --keyspace/--total-candidates only when
	// the cached values are missing/inaccurate or a referenced wordlist/rule
	// changed since the preset was last computed, so the created job inherits an
	// accurate keyspace and the scheduler-v2 dispatch gate opens immediately —
	// no agent benchmark needed just for keyspace. Best-effort: on failure we
	// proceed with whatever the preset already had (the scheduler's benchmark
	// phase remains the accuracy backstop). Skipped for increment-mode presets
	// inside EnsurePresetKeyspaceFresh.
	presetSvc := NewAdminPresetJobService(s.presetJobRepo, s.presetIncrementLayerRepo, s.systemSettingsRepo, s.binaryManager, s.fileRepo, s.dataDirectory)
	if fresh, ferr := presetSvc.EnsurePresetKeyspaceFresh(ctx, presetJob); ferr != nil {
		debug.Warning("CreateJobExecution: preset keyspace refresh failed for %s: %v", presetJobID, ferr)
	} else if fresh != nil {
		presetJob = fresh
	}

	// Use pre-calculated keyspace from preset job if available
	var totalKeyspace *int64
	var effectiveKeyspace *models.BigInt
	var isAccurateKeyspace bool
	var multiplicationFactor int64 = 1
	// Set only when we fall through to a live calculation AND that calculation
	// had to fall back to an estimate; carried down to the post-create block so
	// the job is flagged and the operator told. A preset with a usable cached
	// keyspace never reaches the pre-flight, so these stay zero.
	var baseEstimated bool
	var preflightTimeout time.Duration

	if presetJob.Keyspace != nil && *presetJob.Keyspace > 0 {
		totalKeyspace = presetJob.Keyspace
		effectiveKeyspace = presetJob.EffectiveKeyspace
		isAccurateKeyspace = presetJob.IsAccurateKeyspace
		multiplicationFactor = presetJob.MultiplicationFactor
		debug.Log("Using pre-calculated keyspace from preset job", map[string]interface{}{
			"preset_job_id":         presetJobID,
			"keyspace":              *totalKeyspace,
			"effective_keyspace":    effectiveKeyspace,
			"is_accurate_keyspace":  isAccurateKeyspace,
			"multiplication_factor": multiplicationFactor,
		})
	} else {
		// Fallback to calculating keyspace if not pre-calculated
		debug.Warning("Preset job has no pre-calculated keyspace, calculating now")
		ks, ksErr := s.calculateKeyspaceDetailed(ctx, presetJob, hashlist)
		if ksErr != nil {
			debug.Error("Failed to calculate keyspace: %v", ksErr)
			return nil, fmt.Errorf("keyspace calculation is required for job execution: %w", ksErr)
		}
		totalKeyspace, effectiveKeyspace, isAccurateKeyspace = ks.base, ks.effective, ks.isAccurate
		baseEstimated, preflightTimeout = ks.baseEstimated, ks.preflightTimeout
		// Calculate multiplication factor from returned values.
		// Rounded (not truncated) so 70923768/23641330 = 2.9999… → 3, not 2.
		// This is a display-only value; correctness paths derive the ratio from
		// effective/base directly in big.Int (see dispatcher / progress calc).
		if isAccurateKeyspace && totalKeyspace != nil && *totalKeyspace > 0 && effectiveKeyspace != nil && effectiveKeyspace.IsPositive() {
			multiplicationFactor = effectiveKeyspace.DivRoundInt64(*totalKeyspace).Int64()
			if multiplicationFactor < 1 {
				multiplicationFactor = 1
			}
		}
	}

	// For salted hash types, adjust effective_keyspace by salt count
	// Preset's --total-candidates = base × rules (no hashlist, no salts)
	// Job's effective_keyspace = base × rules × salts (to match progress[1])
	if effectiveKeyspace != nil && effectiveKeyspace.IsPositive() {
		hashType, htErr := s.hashTypeRepo.GetByID(ctx, hashlist.HashTypeID)
		if htErr == nil && hashType != nil && hashType.IsSalted {
			saltCount := int64(hashlist.TotalHashes)
			if saltCount > 0 {
				originalEffective := *effectiveKeyspace
				adjustedEffective := originalEffective.MulInt64(saltCount)
				effectiveKeyspace = &adjustedEffective
				// Also adjust multiplication factor (rounded, display-only).
				if totalKeyspace != nil && *totalKeyspace > 0 {
					multiplicationFactor = adjustedEffective.DivRoundInt64(*totalKeyspace).Int64()
				}
				debug.Log("Applied salt adjustment to effective keyspace at job creation", map[string]interface{}{
					"preset_job_id":      presetJobID,
					"hash_type_id":       hashlist.HashTypeID,
					"is_salted":          true,
					"salt_count":         saltCount,
					"original_effective": originalEffective.String(),
					"adjusted_effective": adjustedEffective.String(),
				})
			}
		}
	}

	// Enforce the admin max_agents ceiling on the instantiated job (GH #126), so
	// preset- and workflow-derived jobs respect the same cap as custom jobs even
	// when the preset itself is unlimited or predates the current limit.
	resolvedMaxAgents, err := s.systemSettingsRepo.ResolveMaxAgents(ctx, presetJob.MaxAgents)
	if err != nil {
		return nil, fmt.Errorf("max agents: %w", err)
	}

	// Create job execution with all configuration copied from preset
	jobExecution := &models.JobExecution{
		PresetJobID:       &presetJobID, // Keep reference for audit trail
		HashlistID:        hashlistID,
		Status:            models.JobExecutionStatusPending,
		Priority:          presetJob.Priority,
		ProcessedKeyspace: models.NewBigInt(0),
		AttackMode:        presetJob.AttackMode,
		MaxAgents:         resolvedMaxAgents,
		// Carried from the preset so the opt-in survives into the job the
		// scheduler actually reads.
		CloudBurstEnabled: presetJob.CloudBurstEnabled,
		CloudMaxInstances: presetJob.CloudMaxInstances,
		// Peer-host consent travels with the preset for the same reason: it is
		// the job row the provisioning gate reads, so a flag left behind here
		// silently denies capacity the operator did allow.
		CloudAllowCommunityHosts: presetJob.CloudAllowCommunityHosts,
		CreatedBy:                createdBy,

		// Copy all configuration from preset to make job self-contained
		Name:                      customJobName, // Will be set after getting client info
		WordlistIDs:               presetJob.WordlistIDs,
		RuleIDs:                   presetJob.RuleIDs,
		HashType:                  hashlist.HashTypeID,
		ChunkSizeSeconds:          presetJob.ChunkSizeSeconds,
		StatusUpdatesEnabled:      presetJob.StatusUpdatesEnabled,
		AllowHighPriorityOverride: presetJob.AllowHighPriorityOverride,
		BinaryVersion:             presetJob.BinaryVersion,
		Mask:                      presetJob.Mask,
		CustomCharsets:            presetJob.CustomCharsets,
		CustomCharsetFiles:        presetJob.CustomCharsetFiles,
		HexCharset:                presetJob.HexCharset,
		AdditionalArgs:            presetJob.AdditionalArgs,
		IncrementMode:             presetJob.IncrementMode,
		IncrementMin:              presetJob.IncrementMin,
		IncrementMax:              presetJob.IncrementMax,
		Engine:                    engine,
		EngineOptions:             presetJob.EngineOptions,

		// Keyspace values from preset or calculated
		BaseKeyspace:         totalKeyspace,
		EffectiveKeyspace:    effectiveKeyspace,
		MultiplicationFactor: multiplicationFactor,
		IsAccurateKeyspace:   isAccurateKeyspace,
	}

	err = s.jobExecRepo.Create(ctx, jobExecution)
	if err != nil {
		return nil, fmt.Errorf("failed to create job execution: %w", err)
	}

	// Record that base_keyspace is an upper-bound estimate and tell the operator.
	// Mirrors FinalizeJob's handling, and must run BEFORE
	// populateSchedulingUnitsIfEnabled below — that is what copies the flag onto
	// the units, and without it on the unit the dispatcher's estimated-tail guard
	// (resolveEstimatedKeyspaceOverrun) can never fire for this job.
	if baseEstimated {
		if err := s.jobExecRepo.SetBaseKeyspaceEstimated(ctx, jobExecution.ID, true); err != nil {
			debug.Warning("Failed to flag job %s as base_keyspace_estimated: %v", jobExecution.ID, err)
		}
		s.dispatchKeyspaceEstimateNotification(ctx, jobExecution, preflightTimeout)
	}

	// Initialize increment layers if increment mode is enabled
	// This must happen BEFORE calculateEffectiveKeyspace
	// First, try to copy layers from preset_increment_layers (pre-calculated)
	layersCopied, err := s.copyPresetIncrementLayers(ctx, jobExecution, presetJobID)
	if err != nil {
		debug.Warning("Failed to copy preset increment layers, will calculate from scratch: %v", err)
	}

	// If no layers were copied (preset didn't have them), calculate from scratch
	if !layersCopied {
		err = s.initializeIncrementLayers(ctx, jobExecution, presetJob)
		if err != nil {
			debug.Error("Failed to initialize increment layers: job_execution_id=%s, error=%v",
				jobExecution.ID, err)
			return nil, fmt.Errorf("failed to initialize increment layers: %w", err)
		}
	}

	// Calculate effective keyspace after creating the job
	// Skip for increment mode jobs - initializeIncrementLayers already sets both base_keyspace and effective_keyspace
	// Skip if we already have accurate keyspace from preset (--total-candidates succeeded)
	// calculateEffectiveKeyspace would incorrectly overwrite base_keyspace with effective_keyspace value
	if (jobExecution.IncrementMode == "" || jobExecution.IncrementMode == "off") && !jobExecution.IsAccurateKeyspace {
		err = s.calculateEffectiveKeyspace(ctx, jobExecution, presetJob)
		if err != nil {
			debug.Error("Failed to calculate effective keyspace: job_execution_id=%s, error=%v",
				jobExecution.ID, err)
			// Log the error but continue - we'll handle this in the scheduling logic
		}
	}

	// NOTE: Rule splitting determination is DEFERRED until after forced benchmark
	// The benchmark provides accurate effective keyspace from hashcat's progress[1]
	// See HandleBenchmarkResult() in job_websocket_integration.go for the actual decision
	debug.Log("Job execution created - rule split decision deferred to benchmark", map[string]interface{}{
		"job_execution_id":      jobExecution.ID,
		"base_keyspace":         totalKeyspace,
		"effective_keyspace":    jobExecution.EffectiveKeyspace,
		"multiplication_factor": jobExecution.MultiplicationFactor,
	})

	s.populateSchedulingUnitsIfEnabled(ctx, jobExecution)

	return jobExecution, nil
}

// keyspaceStrategy holds the keyspace + dispatch-strategy values computed for a
// custom job, computed by FinalizeJob for a preparing row (GH #40).
type keyspaceStrategy struct {
	base                 *int64
	effective            *models.BigInt
	isAccurate           bool
	multiplicationFactor int64

	// baseEstimated is true when the hashcat --keyspace pre-flight timed out and
	// base_keyspace came from stored word counts instead. The job is still
	// perfectly runnable, but the operator should be told (their timeout is too
	// low for this wordlist) and the dispatcher must not trust the tail.
	baseEstimated    bool
	preflightTimeout time.Duration
}

// computeKeyspaceStrategy runs hashcat keyspace calculation and derives the
// salt-adjusted effective keyspace and (display-only) multiplication factor.
// Extracted from the original inline block in the synchronous custom-job creator
// so both the synchronous and preparing/finalize paths stay consistent.
func (s *JobExecutionService) computeKeyspaceStrategy(ctx context.Context, tempPreset *models.PresetJob, hashlist *models.HashList) (keyspaceStrategy, error) {
	ks, err := s.calculateKeyspaceDetailed(ctx, tempPreset, hashlist)
	if err != nil {
		debug.Error("Failed to calculate keyspace for custom job: %v", err)
		return keyspaceStrategy{}, fmt.Errorf("keyspace calculation is required for job execution: %w", err)
	}
	totalKeyspace, effectiveKeyspace, isAccurateKeyspace := ks.base, ks.effective, ks.isAccurate

	// Calculate multiplication factor from keyspace values (rounded, display-only).
	var multiplicationFactor int64 = 1
	if isAccurateKeyspace && totalKeyspace != nil && *totalKeyspace > 0 && effectiveKeyspace != nil && effectiveKeyspace.IsPositive() {
		multiplicationFactor = effectiveKeyspace.DivRoundInt64(*totalKeyspace).Int64()
		if multiplicationFactor < 1 {
			multiplicationFactor = 1
		}
	}

	// For salted hash types, adjust effective_keyspace by salt count
	// calculateKeyspaceDetailed's --total-candidates = base × rules (no hashlist when run)
	// Job's effective_keyspace = base × rules × salts (to match progress[1])
	if effectiveKeyspace != nil && effectiveKeyspace.IsPositive() {
		hashType, htErr := s.hashTypeRepo.GetByID(ctx, hashlist.HashTypeID)
		if htErr == nil && hashType != nil && hashType.IsSalted {
			saltCount := int64(hashlist.TotalHashes)
			if saltCount > 0 {
				originalEffective := *effectiveKeyspace
				adjustedEffective := originalEffective.MulInt64(saltCount)
				effectiveKeyspace = &adjustedEffective
				// Also adjust multiplication factor (rounded, display-only).
				if totalKeyspace != nil && *totalKeyspace > 0 {
					multiplicationFactor = adjustedEffective.DivRoundInt64(*totalKeyspace).Int64()
				}
				debug.Log("Applied salt adjustment to effective keyspace at custom job creation", map[string]interface{}{
					"custom_job_name":    tempPreset.Name,
					"hash_type_id":       hashlist.HashTypeID,
					"is_salted":          true,
					"salt_count":         saltCount,
					"original_effective": originalEffective.String(),
					"adjusted_effective": adjustedEffective.String(),
				})
			}
		}
	}

	return keyspaceStrategy{
		base:                 totalKeyspace,
		effective:            effectiveKeyspace,
		isAccurate:           isAccurateKeyspace,
		multiplicationFactor: multiplicationFactor,
		baseEstimated:        ks.baseEstimated,
		preflightTimeout:     ks.preflightTimeout,
	}, nil
}

// resolveChunkSize resolves the chunk duration from the request or system settings.
func (s *JobExecutionService) resolveChunkSize(ctx context.Context, requested int) int {
	chunkSize := requested
	if chunkSize <= 0 {
		if setting, err := s.systemSettingsRepo.GetSetting(ctx, "default_chunk_duration"); err == nil && setting != nil && setting.Value != nil {
			if parsed, parseErr := parseIntValueFromString(*setting.Value); parseErr == nil {
				chunkSize = parsed
			}
		}
		if chunkSize <= 0 {
			chunkSize = 900
		}
	}
	return chunkSize
}

// buildTempPresetFromConfig builds the preset-shaped struct used for keyspace
// calculation from a custom-job config.
func buildTempPresetFromConfig(config CustomJobConfig, hashTypeID, chunkSize int) *models.PresetJob {
	tempPreset := &models.PresetJob{
		Name:                      config.Name,
		WordlistIDs:               config.WordlistIDs,
		RuleIDs:                   config.RuleIDs,
		AttackMode:                config.AttackMode,
		HashType:                  hashTypeID,
		BinaryVersion:             config.BinaryVersion,
		Mask:                      config.Mask,
		CustomCharsets:            config.CustomCharsets,
		CustomCharsetFiles:        config.CustomCharsetFiles,
		HexCharset:                config.HexCharset,
		Priority:                  config.Priority,
		MaxAgents:                 config.MaxAgents,
		AllowHighPriorityOverride: config.AllowHighPriorityOverride,
		ChunkSizeSeconds:          chunkSize,
		StatusUpdatesEnabled:      true,
		IncrementMode:             config.IncrementMode,
		IncrementMin:              config.IncrementMin,
		IncrementMax:              config.IncrementMax,
		// Carried so the hashcat-only keyspace pre-flight can refuse a
		// non-hashcat job (resolveServerBinaryPattern).
		Engine: models.NormalizeEngine(config.Engine),
	}
	if config.AssociationWordlistID != nil {
		assocIDStr := config.AssociationWordlistID.String()
		tempPreset.AssociationWordlistID = &assocIDStr
	}
	return tempPreset
}

// CreatePreparingJob creates a job_executions row in the "preparing" state for a
// custom job whose inputs are not ready yet — either an ephemeral filtered
// wordlist is still generating (GH #40) or the hashcat keyspace pre-flight has
// not run. It carries the user's chosen config (so the jobs table shows real
// details) but no keyspace and no scheduling_units, so the scheduler ignores it.
// Call FinalizeJob once the inputs exist, or FailJob on error.
func (s *JobExecutionService) CreatePreparingJob(ctx context.Context, config CustomJobConfig, hashlistID int64, createdBy *uuid.UUID, name string) (*models.JobExecution, error) {
	hashlist, err := s.hashlistRepo.GetByID(ctx, hashlistID)
	if err != nil {
		return nil, fmt.Errorf("failed to get hashlist: %w", err)
	}

	// Engine check against the hashlist's hash type. Errors wrap
	// models.ErrInvalidInput (a 400 for the caller).
	engine := models.NormalizeEngine(config.Engine)
	if err := s.validateJobEngineForHashType(ctx, engine, config.EngineOptions, hashlist.HashTypeID); err != nil {
		return nil, err
	}

	chunkSize := s.resolveChunkSize(ctx, config.ChunkSizeSeconds)

	jobExecution := &models.JobExecution{
		PresetJobID:               nil,
		HashlistID:                hashlistID,
		AssociationWordlistID:     config.AssociationWordlistID,
		Status:                    models.JobExecutionStatusPreparing,
		Priority:                  config.Priority,
		AttackMode:                config.AttackMode,
		MaxAgents:                 config.MaxAgents,
		CloudBurstEnabled:         config.CloudBurstEnabled,
		CloudMaxInstances:         config.CloudMaxInstances,
		CloudAllowCommunityHosts:  config.CloudAllowCommunityHosts,
		CreatedBy:                 createdBy,
		Name:                      name,
		WordlistIDs:               config.WordlistIDs, // user's selection (display only until finalize)
		RuleIDs:                   config.RuleIDs,
		HashType:                  hashlist.HashTypeID,
		ChunkSizeSeconds:          chunkSize,
		StatusUpdatesEnabled:      true,
		AllowHighPriorityOverride: config.AllowHighPriorityOverride,
		BinaryVersion:             config.BinaryVersion,
		Mask:                      config.Mask,
		CustomCharsets:            config.CustomCharsets,
		CustomCharsetFiles:        config.CustomCharsetFiles,
		HexCharset:                config.HexCharset,
		AdditionalArgs:            config.AdditionalArgs,
		IncrementMode:             config.IncrementMode,
		IncrementMin:              config.IncrementMin,
		IncrementMax:              config.IncrementMax,
		Engine:                    engine,
		EngineOptions:             config.EngineOptions,
		MultiplicationFactor:      1,
	}
	if err := s.jobExecRepo.Create(ctx, jobExecution); err != nil {
		return nil, fmt.Errorf("failed to create preparing job: %w", err)
	}
	return jobExecution, nil
}

// FinalizeJob completes a preparing job: it computes the keyspace, persists it
// along with config.WordlistIDs, creates scheduling units, and flips the job to
// pending so the scheduler can dispatch it.
//
// Two callers, both in the background:
//   - the filtered path passes the generated (ephemeral) wordlist IDs, which
//     replace the user's originals on the row;
//   - the unfiltered path passes the user's own IDs, so the write is a no-op and
//     this is purely the deferred keyspace pre-flight.
//
// This is where the expensive hashcat --keyspace/--total-candidates run happens
// for a custom job. It is deliberately not on the request path: on a large
// wordlist it can take minutes, and holding a POST open for that was what made a
// slow keyspace look like a broken job creation.
func (s *JobExecutionService) FinalizeJob(ctx context.Context, jobID uuid.UUID, config CustomJobConfig) error {
	job, err := s.jobExecRepo.GetByID(ctx, jobID)
	if err != nil {
		return fmt.Errorf("failed to load preparing job: %w", err)
	}
	hashlist, err := s.hashlistRepo.GetByID(ctx, job.HashlistID)
	if err != nil {
		return fmt.Errorf("failed to get hashlist: %w", err)
	}

	tempPreset := buildTempPresetFromConfig(config, hashlist.HashTypeID, job.ChunkSizeSeconds)
	// The stored row is authoritative for the engine (GetByID populates it);
	// the keyspace pre-flight refuses a non-hashcat engine.
	tempPreset.Engine = models.NormalizeEngine(job.Engine)

	ks, err := s.computeKeyspaceStrategy(ctx, tempPreset, hashlist)
	if err != nil {
		return err
	}

	// Persist the swapped (filtered) wordlist IDs and keyspace onto the existing row.
	job.WordlistIDs = config.WordlistIDs
	job.BaseKeyspace = ks.base
	job.EffectiveKeyspace = ks.effective
	job.MultiplicationFactor = ks.multiplicationFactor
	job.IsAccurateKeyspace = ks.isAccurate

	if err := s.jobExecRepo.UpdateWordlistIDs(ctx, jobID, config.WordlistIDs); err != nil {
		return fmt.Errorf("failed to update wordlist ids: %w", err)
	}
	if err := s.jobExecRepo.UpdateKeyspaceInfo(ctx, job); err != nil {
		return fmt.Errorf("failed to update keyspace info: %w", err)
	}
	// Record an estimated base keyspace — must land before
	// populateSchedulingUnitsIfEnabled below, which copies the flag onto the units.
	if ks.baseEstimated {
		if err := s.jobExecRepo.SetBaseKeyspaceEstimated(ctx, jobID, true); err != nil {
			debug.Warning("Failed to flag job %s as base_keyspace_estimated: %v", jobID, err)
		}
		s.dispatchKeyspaceEstimateNotification(ctx, job, ks.preflightTimeout)
	}

	// Post-keyspace steps: increment layers, effective keyspace, scheduling units.
	if err := s.initializeIncrementLayers(ctx, job, tempPreset); err != nil {
		return fmt.Errorf("failed to initialize increment layers: %w", err)
	}
	if (job.IncrementMode == "" || job.IncrementMode == "off") && !job.IsAccurateKeyspace {
		if err := s.calculateEffectiveKeyspace(ctx, job, tempPreset); err != nil {
			debug.Error("Failed to calculate effective keyspace for finalized job %s: %v", jobID, err)
		}
	}
	s.populateSchedulingUnitsIfEnabled(ctx, job)

	// Open the dispatch gate.
	if err := s.jobExecRepo.UpdateStatus(ctx, jobID, models.JobExecutionStatusPending); err != nil {
		return fmt.Errorf("failed to set job pending: %w", err)
	}
	debug.Info("Finalized filtered custom job %s (preparing -> pending)", jobID)
	return nil
}

// FailJob marks a job failed with a reason and dispatches the job-failed
// notification. Used to surface preparation failures (e.g. a 0-match filter or a
// full disk) to the user as a failed job in the table (GH #40).
func (s *JobExecutionService) FailJob(ctx context.Context, jobID uuid.UUID, reason string) error {
	if err := s.jobExecRepo.FailExecution(ctx, jobID, reason); err != nil {
		return fmt.Errorf("failed to mark job %s failed: %w", jobID, err)
	}
	if jobExec, err := s.jobExecRepo.GetByID(ctx, jobID); err == nil && jobExec.CreatedBy != nil {
		s.dispatchJobFailedNotification(ctx, jobExec, reason)
	}
	return nil
}

// calculateKeyspaceDetailed calculates the total keyspace for a job using hashcat --keyspace
// Returns: baseKeyspace, effectiveKeyspace, isAccurateKeyspace, error
// If --total-candidates succeeds, effectiveKeyspace will be accurate and isAccurateKeyspace=true
// Otherwise, effectiveKeyspace will be an estimate and isAccurateKeyspace=false
// keyspaceResult is the outcome of the hashcat keyspace pre-flight.
//
// isAccurate and baseEstimated are not the same thing and must not be conflated:
//   - isAccurate=false means effective_keyspace is a placeholder, which is normal
//     and self-correcting — the scheduler forces an agent benchmark and takes the
//     real value from hashcat's progress[1].
//   - baseEstimated=true means base_keyspace itself is an upper-bound guess from
//     stored word counts. Nothing downstream corrects that, and base_keyspace is
//     the coordinate space chunk ranges are expressed in, so it needs its own
//     handling (see clampRangeToAcknowledged and the operator notification).
type keyspaceResult struct {
	base                   *int64
	effective              *models.BigInt
	isAccurate             bool
	baseEstimated          bool
	preflightTimeout       time.Duration
	estimatedFromWordlists []string
}

// calculateKeyspaceDetailed is the only entry point for the keyspace pre-flight.
//
// There was briefly a tuple-shaped convenience wrapper around this that returned
// (base, effective, isAccurate, error) and dropped baseEstimated/preflightTimeout.
// It silently disabled the whole estimated-keyspace mechanism for preset jobs:
// the fallback base was persisted without its flag, no operator notification was
// sent, and — because the flag propagates to scheduling_units — the dispatcher's
// tail guard could never fire. Callers take the struct so those fields cannot be
// dropped by accident again.
func (s *JobExecutionService) calculateKeyspaceDetailed(ctx context.Context, presetJob *models.PresetJob, hashlist *models.HashList) (keyspaceResult, error) {
	debug.Log("Starting keyspace calculation for job execution", map[string]interface{}{
		"preset_job_id":  presetJob.ID,
		"binary_version": presetJob.BinaryVersion,
		"attack_mode":    presetJob.AttackMode,
		"hashlist_id":    hashlist.ID,
		"data_directory": s.dataDirectory,
	})

	// John engine: size the keyspace WITHOUT running any john/hashcat process.
	// A John unit is distributed as VIRTUAL NODES — base_keyspace is a node-count
	// TOTAL and each chunk is later dispatched (Package B) as `--node=a-b/TOTAL`.
	// We derive that TOTAL from a pure-Go candidate count and a static reference
	// speed (there is no server-side --keyspace probe for John), and mark the
	// result accurate so the scheduler's forced-benchmark gate opens immediately
	// — the same "accurate at creation" contract attack-mode 9 relies on below.
	// Strictly gated on engine==john: the hashcat path that follows is
	// byte-identical for every other engine.
	if models.NormalizeEngine(presetJob.Engine) == models.BinaryTypeJohn {
		return s.calculateJohnKeyspace(ctx, presetJob)
	}

	// Resolve binary version pattern to actual binary ID. The keyspace
	// pre-flight runs hashcat on the server, so it is hashcat-only: passing the
	// job's engine (carried on the preset or temp preset) makes a John job
	// fail here (ErrServerBinaryHashcatOnly) instead of being probed with a
	// hashcat binary.
	binaryVersionID, err := s.resolveBinaryVersionPattern(ctx, presetJob.Engine, presetJob.BinaryVersion)
	if err != nil {
		debug.Error("Failed to resolve binary version pattern: pattern=%s, error=%v",
			presetJob.BinaryVersion, err)
		return keyspaceResult{}, fmt.Errorf("failed to resolve binary version pattern %q: %w", presetJob.BinaryVersion, err)
	}

	// Get the hashcat binary path from binary manager
	hashcatPath, err := s.binaryManager.GetLocalBinaryPath(ctx, binaryVersionID)
	if err != nil {
		debug.Error("Failed to get hashcat binary path: binary_version_id=%d, error=%v",
			binaryVersionID, err)
		return keyspaceResult{}, fmt.Errorf("failed to get hashcat binary path for version %d: %w", binaryVersionID, err)
	}

	// Verify the binary exists and is executable
	if fileInfo, err := os.Stat(hashcatPath); err != nil {
		debug.Error("Hashcat binary not found: path=%s, error=%v",
			hashcatPath, err)
		return keyspaceResult{}, fmt.Errorf("hashcat binary not found at %s: %w", hashcatPath, err)
	} else {
		debug.Log("Found hashcat binary", map[string]interface{}{
			"path": hashcatPath,
			"size": fileInfo.Size(),
			"mode": fileInfo.Mode().String(),
		})
	}

	// Build hashcat command for keyspace calculation
	// For keyspace calculation, we don't need -m (hash type) or the hash file
	// We only need the attack-specific inputs
	var args []string

	// Add attack mode flag - REQUIRED for hashcat to interpret arguments correctly
	args = append(args, "-a", strconv.Itoa(int(presetJob.AttackMode)))

	// Add attack-specific arguments
	switch presetJob.AttackMode {
	case models.AttackModeStraight: // Dictionary attack (-a 0)
		// For straight attack, only need wordlist(s) and optionally rules
		// The keyspace is the number of words in the wordlist (or with rules applied)
		for _, wordlistIDStr := range presetJob.WordlistIDs {
			wordlistPath, err := s.resolveWordlistPath(ctx, wordlistIDStr)
			if err != nil {
				return keyspaceResult{}, fmt.Errorf("failed to resolve wordlist path: %w", err)
			}
			args = append(args, wordlistPath)
		}
		// Add rules if any (rules don't change the keyspace command, but hashcat will calculate accordingly)
		for _, ruleIDStr := range presetJob.RuleIDs {
			rulePath, err := s.resolveRulePath(ctx, ruleIDStr)
			if err != nil {
				return keyspaceResult{}, fmt.Errorf("failed to resolve rule path: %w", err)
			}
			args = append(args, "-r", rulePath)
		}

	case models.AttackModeCombination: // Combinator attack
		if len(presetJob.WordlistIDs) >= 2 {
			wordlist1Path, err := s.resolveWordlistPath(ctx, presetJob.WordlistIDs[0])
			if err != nil {
				return keyspaceResult{}, fmt.Errorf("failed to resolve wordlist1 path: %w", err)
			}
			wordlist2Path, err := s.resolveWordlistPath(ctx, presetJob.WordlistIDs[1])
			if err != nil {
				return keyspaceResult{}, fmt.Errorf("failed to resolve wordlist2 path: %w", err)
			}
			args = append(args, wordlist1Path, wordlist2Path)
		}

	case models.AttackModeBruteForce: // Mask attack
		if presetJob.Mask != "" {
			args = append(args, presetJob.Mask)
		}

	case models.AttackModeHybridWordlistMask: // Hybrid Wordlist + Mask
		if len(presetJob.WordlistIDs) > 0 && presetJob.Mask != "" {
			wordlistPath, err := s.resolveWordlistPath(ctx, presetJob.WordlistIDs[0])
			if err != nil {
				return keyspaceResult{}, fmt.Errorf("failed to resolve wordlist path: %w", err)
			}
			args = append(args, wordlistPath, presetJob.Mask)
		}

	case models.AttackModeHybridMaskWordlist: // Hybrid Mask + Wordlist
		if presetJob.Mask != "" && len(presetJob.WordlistIDs) > 0 {
			wordlistPath, err := s.resolveWordlistPath(ctx, presetJob.WordlistIDs[0])
			if err != nil {
				return keyspaceResult{}, fmt.Errorf("failed to resolve wordlist path: %w", err)
			}
			args = append(args, presetJob.Mask, wordlistPath)
		}

	case models.AttackModeAssociation: // Association attack (-a 9)
		// Mode 9 does NOT support --keyspace or --total-candidates flags
		// Use estimation based on wordlist line count and rule count instead

		if presetJob.AssociationWordlistID == nil || *presetJob.AssociationWordlistID == "" {
			return keyspaceResult{}, fmt.Errorf("association wordlist ID is required for attack mode 9")
		}

		// Get wordlist line count from database
		lineCount, err := s.getAssociationWordlistLineCount(ctx, *presetJob.AssociationWordlistID)
		if err != nil {
			return keyspaceResult{}, fmt.Errorf("failed to get association wordlist line count: %w", err)
		}

		// Get rule count for effective keyspace calculation
		ruleCount, err := s.GetTotalRuleCount(ctx, presetJob.RuleIDs)
		if err != nil {
			debug.Warning("Failed to get rule count for mode 9: %v", err)
			ruleCount = 1
		}

		baseKeyspace := lineCount
		// Effective keyspace (base × rules) can exceed int64 for large wordlists,
		// so compute it in big.Int.
		effectiveKeyspace := models.NewBigInt(lineCount).MulInt64(ruleCount)

		debug.Log("Mode 9 keyspace estimation", map[string]interface{}{
			"wordlist_line_count": lineCount,
			"rule_count":          ruleCount,
			"base_keyspace":       baseKeyspace,
			"effective_keyspace":  effectiveKeyspace.String(),
		})

		// Return early - don't run hashcat --keyspace (not supported for mode 9).
		// base_keyspace here is the association wordlist's stored line count, which
		// is what mode 9 dispatches against, so it is not a fallback estimate.
		return keyspaceResult{base: &baseKeyspace, effective: &effectiveKeyspace, isAccurate: false}, nil

	default:
		return keyspaceResult{}, fmt.Errorf("unsupported attack mode for keyspace calculation: %d", presetJob.AttackMode)
	}

	// Add --hex-charset ONLY if job uses hex mode AND has inline charset definitions
	// (file charsets are unaffected by --hex-charset, and without any -1/-2/-3/-4 inline defs
	// hashcat will reject --hex-charset as it tries to interpret the mask as hex)
	if presetJob.HexCharset {
		hasInlineCharset := false
		for _, slot := range []string{"1", "2", "3", "4"} {
			if _, isFile := presetJob.CustomCharsetFiles[slot]; isFile {
				continue
			}
			if def, ok := presetJob.CustomCharsets[slot]; ok && def != "" {
				hasInlineCharset = true
				break
			}
		}
		if hasInlineCharset {
			args = append(args, "--hex-charset")
		}
	}

	// Add custom charset flags (-1 through -4) before keyspace calculation
	// File charsets take priority over inline definitions (same slot can't have both)
	for _, slot := range []string{"1", "2", "3", "4"} {
		if cf, ok := presetJob.CustomCharsetFiles[slot]; ok && cf.FilePath != "" {
			// File charset — use the actual backend file path so hashcat can read it for keyspace
			charsetPath := filepath.Join(s.dataDirectory, cf.FilePath)
			args = append(args, "-"+slot, charsetPath)
		} else if def, ok := presetJob.CustomCharsets[slot]; ok && def != "" {
			args = append(args, "-"+slot, def)
		}
	}

	// Save base args for reuse with --total-candidates
	baseArgs := make([]string, len(args))
	copy(baseArgs, args)

	// Add keyspace flag
	args = append(args, "--keyspace")

	// Add session management to prevent conflicts (like preset version)
	args = append(args, "--restore-disable")

	// Add a unique session ID to allow concurrent executions
	sessionID := fmt.Sprintf("job_keyspace_%d_%d", hashlist.ID, time.Now().UnixNano())
	args = append(args, "--session", sessionID)

	// Add --quiet flag to suppress unnecessary output
	args = append(args, "--quiet")

	debug.Log("Calculating keyspace", map[string]interface{}{
		"command":     hashcatPath,
		"args":        args,
		"attack_mode": presetJob.AttackMode,
		"session_id":  sessionID,
	})

	// Execute hashcat command with configurable timeout.
	//
	// Deliberately scoped to its own variable rather than shadowing ctx: the
	// --total-candidates run below must get the full configured budget, not
	// whatever is left of this one. Shadowing meant a --keyspace call that used
	// almost all of its deadline left --total-candidates a few seconds, so it
	// timed out for reasons that had nothing to do with its own cost.
	keyspaceTimeout := s.getKeyspaceTimeout(ctx)
	keyspaceCtx, cancel := context.WithTimeout(ctx, keyspaceTimeout)
	defer cancel()

	startTime := time.Now()
	cmd := exec.CommandContext(keyspaceCtx, hashcatPath, args...)

	// Set working directory to data directory to ensure session files are created there
	cmd.Dir = s.dataDirectory

	debug.Log("Executing hashcat command", map[string]interface{}{
		"working_dir": s.dataDirectory,
		"command":     hashcatPath,
		"args":        args,
	})

	// Capture stdout and stderr separately
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err = cmd.Run()

	// Clean up session files regardless of success/failure
	sessionFiles := []string{
		filepath.Join(s.dataDirectory, sessionID+".log"),
		filepath.Join(s.dataDirectory, sessionID+".potfile"),
	}
	for _, file := range sessionFiles {
		_ = os.Remove(file)
	}

	if err != nil {
		// A timeout is not a reason to refuse the job. --keyspace is a pre-flight
		// optimisation, and for a straight attack we already know the exact word
		// count from upload-time verification, so fall back to it and let the
		// forced agent benchmark refine the effective keyspace as it does for any
		// other inaccurate job. Everything else here is a genuine failure and
		// stays fatal — a job dispatched against a wrong base keyspace is worse
		// than a job that refuses to start.
		if keyspaceCtx.Err() == context.DeadlineExceeded {
			estimated, ok := s.estimateBaseKeyspace(ctx, presetJob)
			if !ok {
				debug.Error("Hashcat keyspace calculation timed out after %v and no base-keyspace estimate is available for attack mode %d",
					keyspaceTimeout, presetJob.AttackMode)
				return keyspaceResult{}, fmt.Errorf(
					"keyspace calculation timed out after %v and attack mode %d has no fallback estimate — an administrator can increase the limit in Admin Settings > Job Execution > Keyspace Calculation Timeout",
					keyspaceTimeout, presetJob.AttackMode)
			}

			debug.Warning("Hashcat --keyspace timed out after %v; falling back to the stored word count (%d) as an ESTIMATED base keyspace. "+
				"The job will run with is_accurate_keyspace=false and be refined by a forced agent benchmark. "+
				"Increase Admin Settings > Job Execution > Keyspace Calculation Timeout to avoid this.",
				keyspaceTimeout, estimated)

			return keyspaceResult{
				base:                   &estimated,
				effective:              s.estimateEffectiveKeyspace(ctx, estimated, presetJob),
				isAccurate:             false,
				baseEstimated:          true,
				preflightTimeout:       keyspaceTimeout,
				estimatedFromWordlists: presetJob.WordlistIDs,
			}, nil
		}
		// Log the full output for debugging
		debug.Error("Hashcat keyspace calculation failed: error=%v, stdout=%s, stderr=%s, working_dir=%s, command=%s, args=%v",
			err, stdout.String(), stderr.String(), s.dataDirectory, hashcatPath, args)
		return keyspaceResult{}, fmt.Errorf("hashcat keyspace calculation failed: %w%s", err, describeHashcatOutput(stdout.String(), stderr.String()))
	}

	// Parse keyspace from output
	// The keyspace should be the last line of stdout (ignoring stderr warnings about invalid rules)
	outputLines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(outputLines) == 0 {
		return keyspaceResult{}, fmt.Errorf("no output from hashcat keyspace calculation")
	}

	// Get the last non-empty line
	var keyspaceStr string
	for i := len(outputLines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(outputLines[i])
		if line != "" {
			keyspaceStr = line
			break
		}
	}

	keyspace, err := strconv.ParseInt(keyspaceStr, 10, 64)
	if err != nil {
		return keyspaceResult{}, fmt.Errorf("failed to parse keyspace '%s': %w", keyspaceStr, err)
	}

	if keyspace <= 0 {
		return keyspaceResult{}, fmt.Errorf("invalid keyspace: %d", keyspace)
	}

	duration := time.Since(startTime)
	debug.Log("Base keyspace calculated successfully", map[string]interface{}{
		"keyspace":        keyspace,
		"duration":        duration.String(),
		"stderr_warnings": stderr.String(),
	})

	// Step 2: Calculate effective keyspace using --total-candidates
	// This accounts for rule effectiveness and gives the true candidate count
	effectiveKeyspace, isAccurate, err := s.calculateTotalCandidates(ctx, hashcatPath, baseArgs, strconv.FormatInt(hashlist.ID, 10))
	if err != nil {
		// Error is unexpected - log and fall back to estimation
		debug.Warning("Error calculating total candidates: %v, falling back to estimation", err)
		isAccurate = false
	}

	var effectiveKeyspacePtr *models.BigInt
	if isAccurate && effectiveKeyspace > 0 {
		// Use accurate value from --total-candidates
		effectiveKeyspacePtr = models.NewBigIntPtr(effectiveKeyspace)

		debug.Log("Using accurate effective keyspace from --total-candidates", map[string]interface{}{
			"hashlist_id":        hashlist.ID,
			"base_keyspace":      keyspace,
			"effective_keyspace": effectiveKeyspace,
		})
	} else {
		// Fall back to estimation: base * rule_count.
		// base × rules can exceed int64 for large wordlists, so use big.Int.
		estimatedEffective := models.NewBigInt(keyspace)
		if len(presetJob.RuleIDs) > 0 {
			// For estimation, assume each rule file has approximately 1 rule on average
			// This is conservative - actual count may vary significantly
			ruleCount := int64(len(presetJob.RuleIDs))
			if ruleCount > 0 {
				estimatedEffective = models.NewBigInt(keyspace).MulInt64(ruleCount)
			}
		}
		effectiveKeyspacePtr = &estimatedEffective

		debug.Log("Using estimated effective keyspace (--total-candidates failed or unavailable)", map[string]interface{}{
			"hashlist_id":         hashlist.ID,
			"base_keyspace":       keyspace,
			"estimated_effective": estimatedEffective.String(),
			"rule_count":          len(presetJob.RuleIDs),
		})
	}

	debug.Log("Keyspace calculation complete", map[string]interface{}{
		"hashlist_id":          hashlist.ID,
		"base_keyspace":        keyspace,
		"effective_keyspace":   effectiveKeyspacePtr,
		"is_accurate_keyspace": isAccurate,
	})

	return keyspaceResult{base: &keyspace, effective: effectiveKeyspacePtr, isAccurate: isAccurate}, nil
}

// calculateJohnKeyspace sizes a John unit's keyspace at job creation with NO
// john/hashcat process execution. It returns:
//
//   - base = the virtual-node TOTAL (the node count a chunk's `--node=a-b/TOTAL`
//     is expressed against), derived from the candidate count and a static
//     reference speed in the pure-Go john package; and
//   - effective = the pure-Go candidate count (wordlist lines × John rules, or
//     mask cardinality).
//
// The result is flagged accurate because John has no server-side --keyspace
// probe to refine later: without the flag the forced-benchmark gate would stall
// the job forever waiting for an accuracy upgrade that never comes. The salt
// adjustment and multiplication-factor derivation applied by the callers
// (CreateJobExecution / computeKeyspaceStrategy) run on this result exactly as
// they do for hashcat; base (a node count) is salt-independent and stays put,
// while effective picks up the salt factor, which keeps effective > base.
//
// Phase 4 covers wordlist (-a 0) and mask (-a 3) only; every other John attack
// mode is rejected via john.CandidateCount (bounded-incremental is Phase 6).
func (s *JobExecutionService) calculateJohnKeyspace(ctx context.Context, presetJob *models.PresetJob) (keyspaceResult, error) {
	// Resolve the pure-Go candidate inputs for wordlist mode from the same
	// line-count / rule-count helpers the hashcat estimator uses. Mask mode needs
	// neither (CandidateCount reads the mask), so they stay zero there.
	var wordlistLines, ruleCount int64 = 0, 1
	if presetJob.AttackMode == models.AttackModeStraight {
		for _, wordlistIDStr := range presetJob.WordlistIDs {
			wordlistLines += s.getWordlistWordCount(ctx, wordlistIDStr)
		}
		rc, rcErr := s.GetTotalRuleCount(ctx, presetJob.RuleIDs)
		if rcErr != nil {
			debug.Warning("John keyspace: rule count lookup failed for %q: %v — assuming 1", presetJob.Name, rcErr)
			rc = 1
		}
		ruleCount = rc
	}

	effective, err := john.CandidateCount(presetJob.AttackMode, wordlistLines, ruleCount, presetJob.Mask)
	if err != nil {
		return keyspaceResult{}, err
	}
	if !effective.IsPositive() {
		// A wordlist attack whose only source is an uncountable list
		// (client:/potfile: lists report 0 words) or an empty mask lands here.
		// Refuse rather than fabricate a base so the operator sees why.
		return keyspaceResult{}, fmt.Errorf(
			"john keyspace: computed a non-positive candidate count for job %q (attack mode %d); check the wordlist/rule/mask inputs",
			presetJob.Name, presetJob.AttackMode)
	}

	chunkDuration := s.resolveChunkSize(ctx, presetJob.ChunkSizeSeconds)
	total := john.VirtualNodeTotal(effective, chunkDuration)

	debug.Log("John keyspace sized without execution", map[string]interface{}{
		"attack_mode":            presetJob.AttackMode,
		"wordlist_lines":         wordlistLines,
		"rule_count":             ruleCount,
		"mask":                   presetJob.Mask,
		"effective_candidates":   effective.String(),
		"virtual_node_total":     total,
		"chunk_duration_sec":     chunkDuration,
		"reference_candidates_s": john.ReferenceCandidatesPerSecond,
	})

	effCopy := effective
	return keyspaceResult{base: &total, effective: &effCopy, isAccurate: true}, nil
}

// describeHashcatOutput renders hashcat's captured streams for an error message.
// Both are routinely empty because keyspace runs pass --quiet, and appending
// "stdout: \nstderr: " to an error just buries the useful part (the exit status)
// under two empty labels. Say so explicitly instead.
func describeHashcatOutput(stdout, stderr string) string {
	stdout = strings.TrimSpace(stdout)
	stderr = strings.TrimSpace(stderr)
	if stdout == "" && stderr == "" {
		return " (hashcat produced no output; it runs with --quiet, so check the binary and the wordlist/rule paths)"
	}
	var b strings.Builder
	if stdout != "" {
		fmt.Fprintf(&b, "\nstdout: %s", stdout)
	}
	if stderr != "" {
		fmt.Fprintf(&b, "\nstderr: %s", stderr)
	}
	return b.String()
}

// estimateBaseKeyspace returns a fallback base keyspace for jobs whose hashcat
// --keyspace pre-flight timed out, and whether one could be produced.
//
// Only straight attacks (-a 0) qualify. There the base keyspace is the number of
// words in the wordlist(s), which upload-time verification already counted and
// stored (wordlists.word_count). Every other mode derives its base from hashcat's
// own interpretation of masks/combinators, and guessing it would corrupt the
// dispatch coordinate space — chunk ranges are expressed in base units — so those
// modes keep failing loudly rather than running against a fabricated number.
//
// The result is an UPPER bound: hashcat skips words that exceed its maximum
// password length, so its keyspace can be slightly below the raw line count.
// Callers must therefore mark the job is_accurate_keyspace=false AND
// base_keyspace_estimated=true, which is what arms resolveEstimatedKeyspaceOverrun
// (internal/integration/job_websocket_integration.go) to retire the short final
// gap instead of stranding the job below 100%.
func (s *JobExecutionService) estimateBaseKeyspace(ctx context.Context, presetJob *models.PresetJob) (int64, bool) {
	if presetJob.AttackMode != models.AttackModeStraight {
		return 0, false
	}
	if len(presetJob.WordlistIDs) == 0 {
		return 0, false
	}

	var total int64
	for _, wordlistIDStr := range presetJob.WordlistIDs {
		// Returns 0 for client:/potfile: refs and for anything it cannot resolve.
		// A zero here means we do not actually know the size, so refuse rather
		// than silently under-count the keyspace.
		count := s.getWordlistWordCount(ctx, wordlistIDStr)
		if count <= 0 {
			debug.Warning("No stored word count for wordlist %q; cannot estimate base keyspace", wordlistIDStr)
			return 0, false
		}
		// Refuse rather than wrap. base_keyspace is the dispatch coordinate space,
		// so a negative value here would not fail loudly — it would quietly produce
		// nonsense chunk ranges. Not reachable with real wordlists (int64 max is
		// ~9.2 quintillion words), but the check is one comparison.
		if count > math.MaxInt64-total {
			debug.Warning("Summed word count for the selected wordlists exceeds int64; cannot estimate base keyspace")
			return 0, false
		}
		total += count
	}
	return total, true
}

// estimateEffectiveKeyspace derives an effective keyspace from an estimated base
// and the job's rule files. This is a placeholder value: the forced agent
// benchmark replaces it with hashcat's own progress[1] before any chunk is sized,
// which is exactly the path an is_accurate_keyspace=false job already takes.
func (s *JobExecutionService) estimateEffectiveKeyspace(ctx context.Context, base int64, presetJob *models.PresetJob) *models.BigInt {
	ruleCount := int64(1)
	if len(presetJob.RuleIDs) > 0 {
		if counted, err := s.GetTotalRuleCount(ctx, presetJob.RuleIDs); err == nil && counted > 0 {
			ruleCount = counted
		} else {
			// Fall back to one rule per file — wrong, but the benchmark corrects it.
			ruleCount = int64(len(presetJob.RuleIDs))
		}
	}
	effective := models.NewBigInt(base).MulInt64(ruleCount)
	return &effective
}

// calculateTotalCandidates runs hashcat --total-candidates with retry logic to get actual effective keyspace.
// This accounts for rule effectiveness and gives the true candidate count.
// Returns (effectiveKeyspace, isAccurate, error)
// On failure after retries, returns (0, false, nil) to allow fallback to estimation.
func (s *JobExecutionService) calculateTotalCandidates(
	ctx context.Context,
	hashcatPath string,
	baseArgs []string,
	jobID string,
) (int64, bool, error) {
	const maxRetries = 3
	const retryDelay = 5 * time.Second

	// Build args for --total-candidates (same as --keyspace but different flag)
	args := make([]string, len(baseArgs))
	copy(args, baseArgs)
	args = append(args, "--total-candidates")

	// Add session management
	args = append(args, "--restore-disable")
	sessionID := fmt.Sprintf("job_total_candidates_%s_%d", jobID, time.Now().UnixNano())
	args = append(args, "--session", sessionID)
	args = append(args, "--quiet")

	// Skip the exec entirely once this binary has already rejected the flag.
	// Without this the pre-flight re-runs a doomed process on every cycle for a
	// condition that cannot change until a different hashcat binary is uploaded.
	if !hashcatSupportsTotalCandidates(hashcatPath) {
		return 0, false, nil
	}

	keyspaceTimeout := s.getKeyspaceTimeout(ctx)

	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if attempt > 0 {
			debug.Warning("Retrying --total-candidates (attempt %d/%d) after %v delay: %v",
				attempt, maxRetries, retryDelay, lastErr)
			time.Sleep(retryDelay)
		}

		execCtx, cancel := context.WithTimeout(ctx, keyspaceTimeout)
		cmd := exec.CommandContext(execCtx, hashcatPath, args...)
		cmd.Dir = s.dataDirectory

		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr

		err := cmd.Run()
		cancel()

		// Clean up session files
		sessionFiles := []string{
			filepath.Join(s.dataDirectory, sessionID+".log"),
			filepath.Join(s.dataDirectory, sessionID+".potfile"),
		}
		for _, file := range sessionFiles {
			_ = os.Remove(file)
		}

		if err != nil {
			stderrStr := stderr.String()
			// Check if timed out
			if execCtx.Err() == context.DeadlineExceeded {
				debug.Warning("--total-candidates timed out after %v for job %s — consider increasing keyspace_calculation_timeout_minutes in Admin Settings", keyspaceTimeout, jobID)
				return 0, false, nil // Allow fallback to estimation
			}
			// Check if hashcat is busy (already running)
			if strings.Contains(stderrStr, "Already an instance") ||
				strings.Contains(stderrStr, "already running") {
				lastErr = fmt.Errorf("hashcat busy: %s", stderrStr)
				continue // Retry
			}
			// The binary predates the flag. Record it so later runs skip the exec
			// entirely, and do not log the same permanent condition every cycle.
			if noteTotalCandidatesFailure(hashcatPath, stderrStr) {
				return 0, false, nil
			}
			// Other error - log and allow fallback
			debug.Warning("--total-candidates failed: %v, stderr: %s", err, stderrStr)
			return 0, false, nil // Allow fallback to estimation
		}

		// Parse result - get last non-empty line
		outputLines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
		var keyspaceStr string
		for i := len(outputLines) - 1; i >= 0; i-- {
			line := strings.TrimSpace(outputLines[i])
			if line != "" {
				keyspaceStr = line
				break
			}
		}

		effectiveKeyspace, parseErr := strconv.ParseInt(keyspaceStr, 10, 64)
		if parseErr != nil {
			debug.Warning("Failed to parse --total-candidates output '%s': %v", keyspaceStr, parseErr)
			return 0, false, nil // Allow fallback
		}

		debug.Log("Calculated total candidates successfully", map[string]interface{}{
			"job_id":             jobID,
			"effective_keyspace": effectiveKeyspace,
			"method":             "--total-candidates",
		})

		return effectiveKeyspace, true, nil
	}

	debug.Warning("--total-candidates exhausted retries for job %s: %v", jobID, lastErr)
	return 0, false, nil // Allow fallback to estimation
}

// fileExists checks if a file exists
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// parseAttackMode extracts the attack mode from a preset job
func (s *JobExecutionService) parseAttackMode(presetJob *models.PresetJob) int {
	return int(presetJob.AttackMode)
}

// extractWordlists returns the wordlist file paths from a preset job
func (s *JobExecutionService) extractWordlists(ctx context.Context, presetJob *models.PresetJob) ([]string, error) {
	var wordlistPaths []string
	for _, wordlistIDStr := range presetJob.WordlistIDs {
		wordlistPath, err := s.resolveWordlistPath(ctx, wordlistIDStr)
		if err != nil {
			debug.Log("Failed to resolve wordlist path", map[string]interface{}{
				"wordlist_id": wordlistIDStr,
				"error":       err.Error(),
			})
			continue // Skip invalid wordlists
		}
		wordlistPaths = append(wordlistPaths, wordlistPath)
	}
	return wordlistPaths, nil
}

// calculateWordlistKeyspace calculates the keyspace for a single wordlist
func (s *JobExecutionService) calculateWordlistKeyspace(ctx context.Context, wordlistPath string) (int64, error) {
	// For a simple wordlist, the keyspace is the number of lines
	file, err := os.Open(wordlistPath)
	if err != nil {
		return 0, fmt.Errorf("failed to open wordlist file: %w", err)
	}
	defer file.Close()

	var count int64
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		count++
	}

	if err := scanner.Err(); err != nil {
		return 0, fmt.Errorf("failed to read wordlist file: %w", err)
	}

	return count, nil
}

// calculateEffectiveKeyspace computes the true workload accounting for rules/combinations
func (s *JobExecutionService) calculateEffectiveKeyspace(ctx context.Context, job *models.JobExecution, presetJob *models.PresetJob) error {
	// Use existing base_keyspace (from hashcat --keyspace) as starting point
	if job.BaseKeyspace == nil {
		return fmt.Errorf("job has no base keyspace calculated")
	}

	baseKeyspace := *job.BaseKeyspace
	attackMode := s.parseAttackMode(presetJob)

	debug.Log("Calculating effective keyspace", map[string]interface{}{
		"job_id":         job.ID,
		"base_keyspace":  baseKeyspace,
		"attack_mode":    attackMode,
		"rule_ids":       presetJob.RuleIDs,
		"data_directory": s.dataDirectory,
	})

	switch models.AttackMode(attackMode) {
	case models.AttackModeStraight: // Straight attack
		if len(presetJob.RuleIDs) > 0 {
			// Get all rules from database to get rule counts
			allRules, err := s.fileRepo.GetRules(ctx, "")
			if err != nil {
				return fmt.Errorf("failed to get rules from database: %w", err)
			}

			// Build a map of rule ID to rule info for quick lookup
			ruleMap := make(map[int]repository.FileInfo)
			for _, rule := range allRules {
				ruleMap[rule.ID] = rule
			}

			// Calculate total rule count (simple sum, no learned multipliers)
			// NOTE: We do NOT use estimated_keyspace_multiplier for initial estimates.
			// The benchmark will provide accurate effective keyspace from hashcat's progress[1].
			var totalRuleCount int64

			for _, ruleIDStr := range presetJob.RuleIDs {
				ruleID, err := strconv.Atoi(ruleIDStr)
				if err != nil {
					debug.Error("Invalid rule ID format: rule_id=%s, error=%v", ruleIDStr, err)
					continue
				}

				rule, ok := ruleMap[ruleID]
				if !ok {
					debug.Error("Rule not found in database: rule_id=%d", ruleID)
					continue
				}

				totalRuleCount += rule.RuleCount

				debug.Log("Processing rule for keyspace calculation", map[string]interface{}{
					"rule_id":    ruleID,
					"rule_count": rule.RuleCount,
				})
			}

			job.BaseKeyspace = &baseKeyspace
			job.MultiplicationFactor = totalRuleCount
			job.IsAccurateKeyspace = false // Will be set by first agent benchmark or --total-candidates

			// Estimate effective keyspace using simple formula
			// Formula: base_keyspace × rule_count
			// NOTE: hash_count is NOT part of keyspace - keyspace is about candidates to try,
			// not targets. This is an estimate; --total-candidates or benchmark provides accurate values.
			// base × rules can exceed int64 for large wordlists, so use big.Int.
			estimatedEffective := models.NewBigInt(baseKeyspace).MulInt64(totalRuleCount)
			job.EffectiveKeyspace = &estimatedEffective

			debug.Log("Straight attack with rules - estimated effective keyspace", map[string]interface{}{
				"rule_count":          totalRuleCount,
				"base_keyspace":       baseKeyspace,
				"estimated_effective": estimatedEffective.String(),
			})
		} else {
			// No rules, effective = base
			job.BaseKeyspace = &baseKeyspace
			job.MultiplicationFactor = 1
			job.EffectiveKeyspace = models.NewBigIntPtr(baseKeyspace)
		}

	case models.AttackModeCombination: // Combination attack
		wordlists, err := s.extractWordlists(ctx, presetJob)
		if err != nil {
			return fmt.Errorf("failed to extract wordlists: %w", err)
		}

		if len(wordlists) >= 2 {
			keyspace1, err := s.calculateWordlistKeyspace(ctx, wordlists[0])
			if err != nil {
				return fmt.Errorf("failed to calculate keyspace for wordlist 1: %w", err)
			}

			keyspace2, err := s.calculateWordlistKeyspace(ctx, wordlists[1])
			if err != nil {
				return fmt.Errorf("failed to calculate keyspace for wordlist 2: %w", err)
			}

			// The base keyspace from hashcat is the larger wordlist
			job.BaseKeyspace = &baseKeyspace

			// Multiplication factor is the smaller wordlist
			if keyspace1 > keyspace2 {
				job.MultiplicationFactor = keyspace2
			} else {
				job.MultiplicationFactor = keyspace1
			}

			job.IsAccurateKeyspace = false // Will be set by first agent benchmark

			// Estimate effective keyspace (will be updated to actual from hashcat benchmark).
			// keyspace1 × keyspace2 can exceed int64, so use big.Int.
			estimatedEffective := models.NewBigInt(keyspace1).MulInt64(keyspace2)
			job.EffectiveKeyspace = &estimatedEffective

			debug.Log("Combination attack - using estimated effective keyspace", map[string]interface{}{
				"wordlist1_keyspace":  keyspace1,
				"wordlist2_keyspace":  keyspace2,
				"estimated_effective": estimatedEffective.String(),
			})
		} else {
			// Not enough wordlists for combination
			job.BaseKeyspace = &baseKeyspace
			job.MultiplicationFactor = 1
			job.EffectiveKeyspace = models.NewBigIntPtr(baseKeyspace)
		}

	case models.AttackModeAssociation: // Association attack
		// For association attack, use the wordlist line count from database
		// The association wordlist ID is stored in presetJob.AssociationWordlistID
		if presetJob.AssociationWordlistID != nil && *presetJob.AssociationWordlistID != "" {
			lineCount, err := s.getAssociationWordlistLineCount(ctx, *presetJob.AssociationWordlistID)
			if err != nil {
				debug.Warning("Failed to get association wordlist line count: %v", err)
				// Fall back to using baseKeyspace
				job.BaseKeyspace = &baseKeyspace
				job.MultiplicationFactor = 1
				job.EffectiveKeyspace = models.NewBigIntPtr(baseKeyspace)
			} else {
				ruleCount, err := s.GetTotalRuleCount(ctx, presetJob.RuleIDs)
				if err != nil {
					ruleCount = 1
				}

				job.BaseKeyspace = &lineCount
				job.MultiplicationFactor = ruleCount
				// Mode 9 keyspace is estimated from wordlist line count × rule count
				// IsAccurateKeyspace = false triggers forced benchmark for speed measurement
				job.IsAccurateKeyspace = false

				// lineCount × ruleCount can exceed int64, so use big.Int.
				effectiveKeyspace := models.NewBigInt(lineCount).MulInt64(ruleCount)
				job.EffectiveKeyspace = &effectiveKeyspace

				debug.Log("Association attack keyspace calculated", map[string]interface{}{
					"wordlist_line_count": lineCount,
					"rule_count":          ruleCount,
					"effective_keyspace":  effectiveKeyspace.String(),
					"is_accurate":         false,
				})
			}
		} else {
			// No association wordlist - shouldn't happen but handle gracefully
			job.BaseKeyspace = &baseKeyspace
			job.MultiplicationFactor = 1
			job.EffectiveKeyspace = models.NewBigIntPtr(baseKeyspace)
		}

	default: // Attacks 3, 6, 7 - hashcat calculates correctly
		job.BaseKeyspace = &baseKeyspace
		job.MultiplicationFactor = 1
		job.EffectiveKeyspace = models.NewBigIntPtr(baseKeyspace)

		debug.Log("Standard attack mode", map[string]interface{}{
			"attack_mode": attackMode,
			"keyspace":    baseKeyspace,
		})
	}

	// Apply salt adjustment for salted hash types (same pattern as computeKeyspaceStrategy)
	// calculateEffectiveKeyspace calculates base × rules, but for salted hashes we need base × rules × salts
	if job.EffectiveKeyspace != nil && job.EffectiveKeyspace.IsPositive() {
		hashlist, hlErr := s.hashlistRepo.GetByID(ctx, job.HashlistID)
		if hlErr == nil && hashlist != nil {
			hashType, htErr := s.hashTypeRepo.GetByID(ctx, hashlist.HashTypeID)
			if htErr == nil && hashType != nil && hashType.IsSalted {
				saltCount := int64(hashlist.TotalHashes)
				if saltCount > 0 {
					originalEffective := *job.EffectiveKeyspace
					adjustedEffective := originalEffective.MulInt64(saltCount)
					job.EffectiveKeyspace = &adjustedEffective
					// Also adjust multiplication factor to reflect salts (rounded, display-only).
					if job.BaseKeyspace != nil && *job.BaseKeyspace > 0 {
						job.MultiplicationFactor = adjustedEffective.DivRoundInt64(*job.BaseKeyspace).Int64()
					}
					debug.Log("Applied salt adjustment in calculateEffectiveKeyspace", map[string]interface{}{
						"job_id":             job.ID,
						"hash_type_id":       hashlist.HashTypeID,
						"is_salted":          true,
						"salt_count":         saltCount,
						"original_effective": originalEffective.String(),
						"adjusted_effective": adjustedEffective.String(),
					})
				}
			}
		}
	}

	// Update job in database
	return s.jobExecRepo.UpdateKeyspaceInfo(ctx, job)
}

// GetNextPendingJob returns the next job to be executed based on priority and FIFO
// DEPRECATED: Use GetNextJobWithWork instead
func (s *JobExecutionService) GetNextPendingJob(ctx context.Context) (*models.JobExecution, error) {
	debug.Log("Getting next pending job", nil)

	pendingJobs, err := s.jobExecRepo.GetPendingJobs(ctx)
	if err != nil {
		debug.Log("Failed to get pending jobs from repository", map[string]interface{}{
			"error": err.Error(),
		})
		return nil, fmt.Errorf("failed to get pending jobs: %w", err)
	}

	debug.Log("Retrieved pending jobs", map[string]interface{}{
		"count": len(pendingJobs),
	})

	if len(pendingJobs) == 0 {
		return nil, nil // No pending jobs
	}

	// Jobs are already ordered by priority DESC, created_at ASC in the repository
	nextJob := &pendingJobs[0]
	debug.Log("Selected next job", map[string]interface{}{
		"job_id":      nextJob.ID,
		"priority":    nextJob.Priority,
		"job_name":    nextJob.Name,
		"hashlist_id": nextJob.HashlistID,
	})

	return nextJob, nil
}

// GetAllJobsWithPendingWork returns all jobs that have pending work
// Used by the priority-based scheduling algorithm
// Jobs are ordered by priority DESC, created_at ASC (FIFO for same priority)
func (s *JobExecutionService) GetAllJobsWithPendingWork(ctx context.Context) ([]models.JobExecutionWithWork, error) {
	return s.jobExecRepo.GetJobsWithPendingWork(ctx)
}

// GetNextJobWithWork returns the next job that has work available and isn't at max agent capacity
// Jobs are ordered by priority DESC, created_at ASC (FIFO for same priority)
func (s *JobExecutionService) GetNextJobWithWork(ctx context.Context) (*models.JobExecutionWithWork, error) {
	debug.Log("Getting next job with available work", nil)

	jobsWithWork, err := s.jobExecRepo.GetJobsWithPendingWork(ctx)
	if err != nil {
		debug.Log("Failed to get jobs with pending work", map[string]interface{}{
			"error": err.Error(),
		})
		return nil, fmt.Errorf("failed to get jobs with pending work: %w", err)
	}

	debug.Log("Retrieved jobs with pending work", map[string]interface{}{
		"count": len(jobsWithWork),
	})

	if len(jobsWithWork) == 0 {
		return nil, nil // No jobs with available work
	}

	// Jobs are already filtered and ordered correctly by the repository
	nextJob := &jobsWithWork[0]
	debug.Log("Selected next job with work", map[string]interface{}{
		"job_id":        nextJob.ID,
		"priority":      nextJob.Priority,
		"job_name":      nextJob.Name,
		"hashlist_id":   nextJob.HashlistID,
		"active_agents": nextJob.ActiveAgents,
		"max_agents":    nextJob.MaxAgents,
		"pending_work":  nextJob.PendingWork,
		"status":        nextJob.Status,
	})

	return nextJob, nil
}

// GetAvailableAgents returns agents that are available to take on new work
func (s *JobExecutionService) GetAvailableAgents(ctx context.Context) ([]models.Agent, error) {
	// Get max concurrent jobs per agent setting
	maxConcurrentSetting, err := s.systemSettingsRepo.GetSetting(ctx, "max_concurrent_jobs_per_agent")
	if err != nil {
		return nil, fmt.Errorf("failed to get max concurrent jobs setting: %w", err)
	}

	maxConcurrent := 1 // Default: one task per agent
	if maxConcurrentSetting.Value != nil {
		if parsed, parseErr := strconv.Atoi(*maxConcurrentSetting.Value); parseErr == nil {
			maxConcurrent = parsed
		}
	}

	// Get all active agents
	agents, err := s.agentRepo.List(ctx, map[string]interface{}{"status": models.AgentStatusActive})
	if err != nil {
		return nil, fmt.Errorf("failed to get active agents: %w", err)
	}

	debug.Log("Found active agents", map[string]interface{}{
		"agent_count": len(agents),
	})

	var availableAgents []models.Agent
	for _, agent := range agents {
		debug.Log("Checking agent availability", map[string]interface{}{
			"agent_id":   agent.ID,
			"status":     agent.Status,
			"is_enabled": agent.IsEnabled,
		})

		// Clean up stale busy states before checking availability
		if agent.Metadata != nil && agent.Metadata["busy_status"] == "true" {
			if taskIDStr, exists := agent.Metadata["current_task_id"]; exists && taskIDStr != "" {
				// Try to parse and verify the task
				taskUUID, err := uuid.Parse(taskIDStr)
				if err != nil {
					// Invalid task ID, clear stale busy status
					debug.Log("Clearing stale busy status with invalid task ID in GetAvailableAgents", map[string]interface{}{
						"agent_id":     agent.ID,
						"invalid_task": taskIDStr,
					})
					agent.Metadata["busy_status"] = "false"
					delete(agent.Metadata, "current_task_id")
					delete(agent.Metadata, "current_job_id")
					s.agentRepo.UpdateMetadata(ctx, agent.ID, agent.Metadata)
				} else {
					// Valid UUID, check if task exists and is actually assigned to this agent
					task, err := s.jobTaskRepo.GetByID(ctx, taskUUID)
					if err != nil || task == nil {
						// Task doesn't exist
						debug.Log("Clearing stale busy status - task not found", map[string]interface{}{
							"agent_id":      agent.ID,
							"stale_task_id": taskIDStr,
						})
						agent.Metadata["busy_status"] = "false"
						delete(agent.Metadata, "current_task_id")
						delete(agent.Metadata, "current_job_id")
						s.agentRepo.UpdateMetadata(ctx, agent.ID, agent.Metadata)
					} else if task.AgentID == nil || *task.AgentID != agent.ID {
						// Task not assigned to this agent
						debug.Log("Clearing stale busy status - task assigned to different agent", map[string]interface{}{
							"agent_id":      agent.ID,
							"stale_task_id": taskIDStr,
							"task_agent_id": task.AgentID,
						})
						agent.Metadata["busy_status"] = "false"
						delete(agent.Metadata, "current_task_id")
						delete(agent.Metadata, "current_job_id")
						s.agentRepo.UpdateMetadata(ctx, agent.ID, agent.Metadata)
					} else if task.Status == models.JobTaskStatusCompleted ||
						task.Status == models.JobTaskStatusFailed ||
						task.Status == models.JobTaskStatusCancelled ||
						task.Status == models.JobTaskStatusProcessing {
						// Task is in terminal state for AGENT availability (agent is free to accept new work)
						// Note: Processing = hashcat done, backend still ingesting cracks - agent should be free
						// Agent should be free but busy_status wasn't cleared - this is the race condition fix
						debug.Warning("Clearing stale busy status - task in terminal state %s (GH Issue #12 recovery)",
							task.Status)
						debug.Log("Agent busy status recovery", map[string]interface{}{
							"agent_id":    agent.ID,
							"task_id":     taskIDStr,
							"task_status": task.Status,
							"reason":      "task_in_terminal_state",
						})
						agent.Metadata["busy_status"] = "false"
						delete(agent.Metadata, "current_task_id")
						delete(agent.Metadata, "current_job_id")
						s.agentRepo.UpdateMetadata(ctx, agent.ID, agent.Metadata)
					} else if task.Status != models.JobTaskStatusRunning && task.Status != models.JobTaskStatusAssigned {
						// Task in unexpected state
						debug.Log("Clearing stale busy status - task in unexpected state", map[string]interface{}{
							"agent_id":      agent.ID,
							"stale_task_id": taskIDStr,
							"task_status":   task.Status,
						})
						agent.Metadata["busy_status"] = "false"
						delete(agent.Metadata, "current_task_id")
						delete(agent.Metadata, "current_job_id")
						s.agentRepo.UpdateMetadata(ctx, agent.ID, agent.Metadata)
					}
				}
			} else {
				// No task ID but marked as busy, clear it
				debug.Log("Clearing busy status with no task ID in GetAvailableAgents", map[string]interface{}{
					"agent_id": agent.ID,
				})
				agent.Metadata["busy_status"] = "false"
				delete(agent.Metadata, "current_task_id")
				delete(agent.Metadata, "current_job_id")
				s.agentRepo.UpdateMetadata(ctx, agent.ID, agent.Metadata)
			}
		}

		// Skip disabled agents (maintenance mode)
		if !agent.IsEnabled {
			debug.Log("Agent is disabled (maintenance mode), skipping", map[string]interface{}{
				"agent_id": agent.ID,
			})
			continue
		}

		// Skip agents that haven't completed file sync
		if agent.SyncStatus != models.AgentSyncStatusCompleted {
			debug.Log("Agent has not completed file sync, skipping", map[string]interface{}{
				"agent_id":    agent.ID,
				"sync_status": agent.SyncStatus,
			})
			continue
		}

		// Count active tasks for this agent
		activeTasks, err := s.jobTaskRepo.GetActiveTasksByAgent(ctx, agent.ID)
		if err != nil {
			debug.Log("Failed to get active tasks for agent", map[string]interface{}{
				"agent_id": agent.ID,
				"error":    err.Error(),
			})
			continue
		}

		debug.Log("Agent task status", map[string]interface{}{
			"agent_id":       agent.ID,
			"active_tasks":   len(activeTasks),
			"max_concurrent": maxConcurrent,
			"is_available":   len(activeTasks) < maxConcurrent,
		})

		if len(activeTasks) < maxConcurrent {
			// Check if agent has enabled devices
			hasEnabledDevices, err := s.deviceRepo.HasEnabledDevices(agent.ID)
			if err != nil {
				debug.Log("Failed to check enabled devices for agent", map[string]interface{}{
					"agent_id": agent.ID,
					"error":    err.Error(),
				})
				continue
			}

			if hasEnabledDevices {
				// Check if scheduling is enabled for this agent
				if agent.SchedulingEnabled {
					// Check if scheduling system is enabled globally
					schedulingSetting, err := s.systemSettingsRepo.GetSetting(ctx, "agent_scheduling_enabled")
					if err == nil && schedulingSetting.Value != nil && *schedulingSetting.Value == "true" {
						// Check if agent is scheduled for current UTC time
						isScheduled, err := s.scheduleRepo.IsAgentScheduledNow(ctx, agent.ID)
						if err != nil {
							debug.Log("Failed to check agent schedule", map[string]interface{}{
								"agent_id": agent.ID,
								"error":    err.Error(),
							})
							continue
						}
						if !isScheduled {
							debug.Log("Agent is not scheduled for current time, skipping", map[string]interface{}{
								"agent_id": agent.ID,
							})
							continue
						}
					}
				}

				availableAgents = append(availableAgents, agent)
			} else {
				debug.Log("Agent has no enabled devices, skipping", map[string]interface{}{
					"agent_id": agent.ID,
				})
			}
		}
	}

	return availableAgents, nil
}

// CreateJobTask creates a task chunk for an agent
func (s *JobExecutionService) CreateJobTask(ctx context.Context, jobExecution *models.JobExecution, agent *models.Agent, keyspaceStart, keyspaceEnd int64, benchmarkSpeed *int64, chunkDuration int) (*models.JobTask, error) {

	// Estimate effective keyspace for this task (will be updated to actual from hashcat progress[1])
	var effectiveStart, effectiveEnd models.BigInt

	if jobExecution.MultiplicationFactor > 1 && jobExecution.BaseKeyspace != nil && *jobExecution.BaseKeyspace > 0 {
		// Task with rules: estimate total effective keyspace.
		// base × rules can exceed int64, so use big.Int.
		effectiveStart = models.NewBigInt(0)
		effectiveEnd = models.NewBigInt(*jobExecution.BaseKeyspace).MulInt64(jobExecution.MultiplicationFactor)

		debug.Log("Non-split task with rules - estimated effective keyspace", map[string]interface{}{
			"job_id":                jobExecution.ID,
			"base_keyspace":         *jobExecution.BaseKeyspace,
			"multiplication_factor": jobExecution.MultiplicationFactor,
			"estimated_effective":   effectiveEnd.String(),
		})
	} else {
		// No rules: effective = base keyspace range
		effectiveStart = models.NewBigInt(keyspaceStart)
		effectiveEnd = models.NewBigInt(keyspaceEnd)

		debug.Log("No rules - effective equals base keyspace", map[string]interface{}{
			"job_id":         jobExecution.ID,
			"keyspace_start": keyspaceStart,
			"keyspace_end":   keyspaceEnd,
		})
	}

	// Data integrity check: validate that task's effective keyspace doesn't exceed job total (with 10% tolerance for estimates)
	if jobExecution.EffectiveKeyspace != nil {
		tolerance := jobExecution.EffectiveKeyspace.Add(jobExecution.EffectiveKeyspace.DivInt64(10))
		if effectiveEnd.Cmp(tolerance) > 0 {
			debug.Warning("Task effective_keyspace_end exceeds job total (with tolerance): job_id=%s, task_effective_end=%s, job_effective_total=%s",
				jobExecution.ID, effectiveEnd.String(), jobExecution.EffectiveKeyspace.String())
		}
	}

	effectiveProcessed := models.NewBigInt(0)
	jobTask := &models.JobTask{
		JobExecutionID:             jobExecution.ID,
		AgentID:                    &agent.ID,
		Status:                     models.JobTaskStatusPending,
		KeyspaceStart:              keyspaceStart,
		KeyspaceEnd:                keyspaceEnd,
		KeyspaceProcessed:          0,
		EffectiveKeyspaceStart:     &effectiveStart,
		EffectiveKeyspaceEnd:       &effectiveEnd,
		EffectiveKeyspaceProcessed: &effectiveProcessed,
		BenchmarkSpeed:             benchmarkSpeed,
		ChunkDuration:              chunkDuration,
		IsActualKeyspace:           false, // Will be updated from hashcat progress[1]
	}

	err := s.jobTaskRepo.Create(ctx, jobTask)
	if err != nil {
		return nil, fmt.Errorf("failed to create job task: %w", err)
	}

	// Update dispatched keyspace for the job execution
	// Use the EFFECTIVE keyspace estimate that we calculated and stored in the task
	// This ensures the adjustment logic has the correct baseline to work from
	effectiveChunkSize := effectiveEnd.Sub(effectiveStart)
	baseChunkSize := keyspaceEnd - keyspaceStart

	debug.Log("Incrementing dispatched keyspace", map[string]interface{}{
		"job_id":               jobExecution.ID,
		"effective_chunk_size": effectiveChunkSize.String(),
		"base_chunk_size":      baseChunkSize,
	})

	debug.Log("Job task created", map[string]interface{}{
		"task_id":              jobTask.ID,
		"agent_id":             agent.ID,
		"keyspace_start":       keyspaceStart,
		"keyspace_end":         keyspaceEnd,
		"chunk_duration":       chunkDuration,
		"base_chunk_size":      baseChunkSize,
		"effective_chunk_size": effectiveChunkSize.String(),
	})

	return jobTask, nil
}

// StartJobExecution marks a job execution as started
func (s *JobExecutionService) StartJobExecution(ctx context.Context, jobExecutionID uuid.UUID) error {
	err := s.jobExecRepo.StartExecution(ctx, jobExecutionID)
	if err != nil {
		return fmt.Errorf("failed to start job execution: %w", err)
	}

	debug.Log("Job execution started", map[string]interface{}{
		"job_execution_id": jobExecutionID,
	})

	// Dispatch job started notification
	jobExec, err := s.jobExecRepo.GetByID(ctx, jobExecutionID)
	if err != nil {
		debug.Error("Failed to get job execution for notification: %v", err)
	} else if jobExec.CreatedBy != nil {
		s.dispatchJobStartedNotification(ctx, jobExec)
	}

	return nil
}

// CompleteJobExecution marks a job execution as completed
func (s *JobExecutionService) CompleteJobExecution(ctx context.Context, jobExecutionID uuid.UUID) error {
	// CRITICAL: Check for failed tasks - job should be marked failed, not completed
	hasFailed, err := s.jobTaskRepo.HasFailedTasks(ctx, jobExecutionID)
	if err != nil {
		debug.Error("Failed to check for failed tasks: %v", err)
		// Continue with completion check, but log the error
	} else if hasFailed {
		debug.Warning("Job %s has failed tasks - marking as failed, not completed", jobExecutionID)
		if failErr := s.jobExecRepo.FailExecution(ctx, jobExecutionID, "One or more tasks failed"); failErr != nil {
			return fmt.Errorf("failed to mark job as failed: %w", failErr)
		}
		// Dispatch job failed notification
		jobExec, getErr := s.jobExecRepo.GetByID(ctx, jobExecutionID)
		if getErr == nil && jobExec.CreatedBy != nil {
			s.dispatchJobFailedNotification(ctx, jobExec, "One or more tasks failed")
		}
		// This branch returns before the completion path's CleanupJobResources, so
		// sweep ephemeral filtered wordlists here too — otherwise a failed ephemeral
		// job's __eph__ wordlist lingers until the next completed job (GH #40).
		if err := s.sweepEphemeralWordlists(ctx); err != nil {
			debug.Error("Failed to sweep ephemeral filtered wordlists on job failure: %v", err)
		}
		return nil
	}

	// KEYSPACE SYNC: Ensure effective_keyspace and dispatched_keyspace match actual work performed.
	// This prevents stuck job issues where effective_keyspace drifted due to wordlist/potfile updates.
	// We use the sum of chunk_actual_keyspace from completed tasks as the source of truth.
	actualKeyspace, err := s.jobTaskRepo.GetSumChunkActualKeyspace(ctx, jobExecutionID)
	if err != nil {
		debug.Warning("Failed to get sum of chunk actual keyspace: %v", err)
		// Continue with completion even if we can't get actual keyspace
	} else if actualKeyspace.IsPositive() {
		job, err := s.jobExecRepo.GetByID(ctx, jobExecutionID)
		if err == nil {
			needsUpdate := false
			oldEffective := models.NewBigInt(0)
			if job.EffectiveKeyspace != nil {
				oldEffective = *job.EffectiveKeyspace
			}

			// Update if effective_keyspace differs from actual
			if job.EffectiveKeyspace == nil || job.EffectiveKeyspace.Cmp(actualKeyspace) != 0 {
				needsUpdate = true
			}

			if needsUpdate {
				// Update effective_keyspace to match actual work
				if updateErr := s.jobExecRepo.UpdateEffectiveKeyspace(ctx, jobExecutionID, actualKeyspace); updateErr != nil {
					debug.Error("Failed to update effective keyspace at completion: %v", updateErr)
				} else {
					debug.Info("Synced effective_keyspace at completion: %s -> %s (actual from tasks)", oldEffective.String(), actualKeyspace.String())
				}

				// Also sync dispatched_keyspace to match (ensures 100% progress display)
				if updateErr := s.jobExecRepo.UpdateDispatchedKeyspace(ctx, jobExecutionID, actualKeyspace); updateErr != nil {
					debug.Error("Failed to update dispatched keyspace at completion: %v", updateErr)
				}
			}
		}
	}

	// Legacy check: If no chunk_actual_keyspace data, fall back to old method
	if actualKeyspace.IsZero() {
		tasks, err := s.jobTaskRepo.GetTasksByJobExecution(ctx, jobExecutionID)
		if err == nil {
			// Check if all tasks have actual keyspace values from hashcat
			allTasksHaveActualKeyspace := len(tasks) > 0
			for _, task := range tasks {
				if !task.IsActualKeyspace {
					allTasksHaveActualKeyspace = false
					break
				}
			}

			// If all tasks reported actual keyspace, update job's effective_keyspace to match processed
			if allTasksHaveActualKeyspace {
				job, err := s.jobExecRepo.GetByID(ctx, jobExecutionID)
				if err == nil && job.ProcessedKeyspace.IsPositive() {
					if job.EffectiveKeyspace != nil && job.EffectiveKeyspace.Cmp(job.ProcessedKeyspace) != 0 {
						oldEffective := *job.EffectiveKeyspace
						if updateErr := s.jobExecRepo.UpdateEffectiveKeyspace(ctx, jobExecutionID, job.ProcessedKeyspace); updateErr != nil {
							debug.Error("Failed to update effective keyspace (legacy): %v", updateErr)
						} else {
							debug.Info("Updated effective_keyspace from %s to %s (legacy method)", oldEffective.String(), job.ProcessedKeyspace.String())
						}
					}
				}
			}
		}
	}

	// COMPLETION SYNC: Ensure effective_keyspace matches processed_keyspace for accurate 100% display.
	// Two cases:
	// 1. Early completion (processed < effective): hashcat code 6 when all hashes cracked early
	// 2. Over-completion (processed > effective): benchmark estimate was lower than actual keyspace
	// This runs AFTER the above task sync to ensure we capture the final state.
	{
		job, err := s.jobExecRepo.GetByID(ctx, jobExecutionID)
		if err == nil && job.ProcessedKeyspace.IsPositive() {
			if job.EffectiveKeyspace != nil && job.ProcessedKeyspace.Cmp(*job.EffectiveKeyspace) < 0 {
				// Case 1: Early completion - sync effective DOWN to processed
				oldEffective := *job.EffectiveKeyspace
				if updateErr := s.jobExecRepo.UpdateEffectiveKeyspace(ctx, jobExecutionID, job.ProcessedKeyspace); updateErr != nil {
					debug.Error("Failed to sync effective_keyspace for early completion: %v", updateErr)
				} else {
					debug.Info("Synced effective_keyspace for early completion: %s -> %s", oldEffective.String(), job.ProcessedKeyspace.String())
				}
				// Also sync dispatched_keyspace to match
				if updateErr := s.jobExecRepo.UpdateDispatchedKeyspace(ctx, jobExecutionID, job.ProcessedKeyspace); updateErr != nil {
					debug.Error("Failed to sync dispatched_keyspace for early completion: %v", updateErr)
				}
			} else if job.EffectiveKeyspace == nil || job.EffectiveKeyspace.Cmp(job.ProcessedKeyspace) < 0 {
				// Case 2: Over-completion - benchmark gave lower estimate than actual work
				// Sync effective UP to processed to prevent >100% progress display
				oldEffective := models.NewBigInt(0)
				if job.EffectiveKeyspace != nil {
					oldEffective = *job.EffectiveKeyspace
				}
				if updateErr := s.jobExecRepo.UpdateEffectiveKeyspace(ctx, jobExecutionID, job.ProcessedKeyspace); updateErr != nil {
					debug.Error("Failed to sync effective_keyspace for over-completion: %v", updateErr)
				} else {
					debug.Info("Synced effective_keyspace for over-completion: %s -> %s", oldEffective.String(), job.ProcessedKeyspace.String())
				}
			}
		}
	}

	// GH #62 defense-in-depth: reconcile any still-non-terminal task for this
	// job to 'cancelled' before completing. This covers the code-6 bypass in
	// ProcessJobCompletion (job_scheduling_service.go), which races the async
	// HandleHashlistFullyCracked goroutine and can reach here while a sibling
	// task is still running/assigned/processing/pending. Invariant: the DB is
	// NEVER job=completed with a non-terminal task. 'cancelled' (NOT 'failed')
	// keeps HasFailedTasks from flipping the job to 'failed'. Best-effort:
	// log on error, don't abort completion.
	if res, reconErr := s.db.ExecContext(ctx, `
		UPDATE job_tasks
		SET status = 'cancelled', completed_at = NOW()
		WHERE job_execution_id = $1
		  AND status IN ('assigned', 'running', 'processing', 'pending')
	`, jobExecutionID); reconErr != nil {
		debug.Error("Failed to reconcile non-terminal tasks to cancelled for job %s: %v", jobExecutionID, reconErr)
	} else if affected, _ := res.RowsAffected(); affected > 0 {
		debug.Warning("Reconciled %d non-terminal task(s) to 'cancelled' for job %s before completion — a WS stop signal was likely lost", affected, jobExecutionID)
	}

	// Mark the job as completed
	err = s.jobExecRepo.CompleteExecution(ctx, jobExecutionID)
	if err != nil {
		return fmt.Errorf("failed to complete job execution: %w", err)
	}

	// Get the job execution to find the user who created it
	jobExec, err := s.jobExecRepo.GetByID(ctx, jobExecutionID)
	if err != nil {
		debug.Error("Failed to get job execution for notification: %v", err)
		// Don't fail the completion due to notification errors
	} else if jobExec.CreatedBy != nil {
		// Dispatch job completion notification via new dispatcher
		s.dispatchJobCompletedNotification(ctx, jobExec)
	}

	// Clean up resources for completed job
	if cleanupErr := s.CleanupJobResources(ctx, jobExecutionID); cleanupErr != nil {
		debug.Error("Failed to cleanup job resources: %v", cleanupErr)
		// Don't fail the completion due to cleanup errors
	}

	debug.Log("Job execution completed", map[string]interface{}{
		"job_execution_id": jobExecutionID,
	})

	return nil
}

// dispatchJobCompletedNotification sends a job completion notification via the dispatcher
func (s *JobExecutionService) dispatchJobCompletedNotification(ctx context.Context, jobExec *models.JobExecution) {
	dispatcher := GetGlobalDispatcher()
	if dispatcher == nil {
		debug.Warning("Notification dispatcher not available, skipping job completion notification")
		return
	}

	// Get hashlist info for the notification
	var hashlistName string
	var crackedCount, totalHashes int
	if jobExec.HashlistID > 0 {
		hashlist, err := s.hashlistRepo.GetByID(ctx, jobExec.HashlistID)
		if err == nil && hashlist != nil {
			hashlistName = hashlist.Name
			crackedCount = hashlist.CrackedHashes
			totalHashes = hashlist.TotalHashes
		}
	}

	// Calculate success rate
	var successRate float64
	if totalHashes > 0 {
		successRate = float64(crackedCount) / float64(totalHashes) * 100
	}

	// Calculate duration
	var duration string
	if jobExec.StartedAt != nil && jobExec.CompletedAt != nil {
		d := jobExec.CompletedAt.Sub(*jobExec.StartedAt)
		duration = d.Round(time.Second).String()
	}

	params := models.NotificationDispatchParams{
		UserID:  *jobExec.CreatedBy,
		Type:    models.NotificationTypeJobCompleted,
		Title:   "Job Completed",
		Message: fmt.Sprintf("Job '%s' completed with %d hashes cracked (%.1f%%)", jobExec.Name, crackedCount, successRate),
		Data: map[string]interface{}{
			"job_id":           jobExec.ID.String(),
			"job_name":         jobExec.Name,
			"hashlist_name":    hashlistName,
			"duration":         duration,
			"cracked_count":    crackedCount,
			"total_hashes":     totalHashes,
			"hashes_processed": totalHashes,                      // Template uses {{ .HashesProcessed }}
			"success_rate":     fmt.Sprintf("%.1f", successRate), // No % - template adds it
		},
		SourceType: "job",
		SourceID:   jobExec.ID.String(),
	}

	if err := dispatcher.Dispatch(ctx, params); err != nil {
		debug.Error("Failed to dispatch job completion notification: %v", err)
	} else {
		debug.Log("Job completion notification dispatched", map[string]interface{}{
			"job_id":   jobExec.ID,
			"user_id":  jobExec.CreatedBy,
			"job_name": jobExec.Name,
		})
	}
}

// dispatchJobStartedNotification sends a job started notification via the dispatcher
func (s *JobExecutionService) dispatchJobStartedNotification(ctx context.Context, jobExec *models.JobExecution) {
	dispatcher := GetGlobalDispatcher()
	if dispatcher == nil {
		debug.Warning("Notification dispatcher not available, skipping job started notification")
		return
	}

	// Get hashlist info for the notification
	var hashlistName string
	var totalHashes int
	if jobExec.HashlistID > 0 {
		hashlist, err := s.hashlistRepo.GetByID(ctx, jobExec.HashlistID)
		if err == nil && hashlist != nil {
			hashlistName = hashlist.Name
			totalHashes = hashlist.TotalHashes
		}
	}

	params := models.NotificationDispatchParams{
		UserID:  *jobExec.CreatedBy,
		Type:    models.NotificationTypeJobStarted,
		Title:   "Job Started",
		Message: fmt.Sprintf("Job '%s' has started processing", jobExec.Name),
		Data: map[string]interface{}{
			"job_id":        jobExec.ID.String(),
			"job_name":      jobExec.Name,
			"hashlist_name": hashlistName,
			"total_hashes":  totalHashes,
			"priority":      jobExec.Priority,
		},
		SourceType: "job",
		SourceID:   jobExec.ID.String(),
	}

	if err := dispatcher.Dispatch(ctx, params); err != nil {
		debug.Error("Failed to dispatch job started notification: %v", err)
	} else {
		debug.Log("Job started notification dispatched", map[string]interface{}{
			"job_id":   jobExec.ID,
			"user_id":  jobExec.CreatedBy,
			"job_name": jobExec.Name,
		})
	}
}

// dispatchJobFailedNotification sends a job failed notification via the dispatcher
func (s *JobExecutionService) dispatchJobFailedNotification(ctx context.Context, jobExec *models.JobExecution, errorMessage string) {
	dispatcher := GetGlobalDispatcher()
	if dispatcher == nil {
		debug.Warning("Notification dispatcher not available, skipping job failed notification")
		return
	}

	// Get hashlist info for the notification
	var hashlistName string
	if jobExec.HashlistID > 0 {
		hashlist, err := s.hashlistRepo.GetByID(ctx, jobExec.HashlistID)
		if err == nil && hashlist != nil {
			hashlistName = hashlist.Name
		}
	}

	params := models.NotificationDispatchParams{
		UserID:  *jobExec.CreatedBy,
		Type:    models.NotificationTypeJobFailed,
		Title:   "Job Failed",
		Message: fmt.Sprintf("Job '%s' failed: %s", jobExec.Name, errorMessage),
		Data: map[string]interface{}{
			"job_id":        jobExec.ID.String(),
			"job_name":      jobExec.Name,
			"hashlist_name": hashlistName,
			"error_message": errorMessage,
			"failed_at":     time.Now().Format(time.RFC3339),
		},
		SourceType: "job",
		SourceID:   jobExec.ID.String(),
	}

	if err := dispatcher.Dispatch(ctx, params); err != nil {
		debug.Error("Failed to dispatch job failed notification: %v", err)
	} else {
		debug.Log("Job failed notification dispatched", map[string]interface{}{
			"job_id":        jobExec.ID,
			"user_id":       jobExec.CreatedBy,
			"job_name":      jobExec.Name,
			"error_message": errorMessage,
		})
	}
}

// dispatchKeyspaceEstimateNotification tells the operator that a job is running
// on an estimated base keyspace because the hashcat --keyspace pre-flight timed
// out, and names the setting to raise.
//
// This is informational, not a failure: the job runs normally and the forced
// agent benchmark still supplies an accurate effective keyspace. It exists
// because the alternative — silently running on an estimate — is how a wordlist
// that outgrew the timeout stays invisible until someone reads the logs, and
// with DEBUG off there are no logs to read.
//
// Deliberately does NOT write job_executions.error_message: that column drives
// the failed-job UI, and this job has not failed.
func (s *JobExecutionService) dispatchKeyspaceEstimateNotification(ctx context.Context, jobExec *models.JobExecution, timeout time.Duration) {
	if jobExec.CreatedBy == nil {
		return
	}
	dispatcher := GetGlobalDispatcher()
	if dispatcher == nil {
		debug.Warning("Notification dispatcher not available, skipping keyspace estimate notification")
		return
	}

	message := fmt.Sprintf(
		"Job '%s' is running on an estimated keyspace: hashcat --keyspace did not finish within %s, so the wordlist's stored word count was used instead. "+
			"The job will run normally and its effective keyspace is refined by the first agent benchmark. "+
			"To avoid this, raise Admin Settings > Job Execution > Keyspace Calculation Timeout (currently %s) — this wordlist needs longer.",
		jobExec.Name, timeout, timeout,
	)

	params := models.NotificationDispatchParams{
		UserID:  *jobExec.CreatedBy,
		Type:    models.NotificationTypeKeyspaceEstimateUsed,
		Title:   "Keyspace estimated",
		Message: message,
		Data: map[string]interface{}{
			"job_id":                  jobExec.ID.String(),
			"job_name":                jobExec.Name,
			"keyspace_timeout":        timeout.String(),
			"setting_key":             "keyspace_calculation_timeout_minutes",
			"estimated_at":            time.Now().Format(time.RFC3339),
			"estimated_base_keyspace": jobExec.BaseKeyspace,
		},
		SourceType: "job",
		SourceID:   jobExec.ID.String(),
	}

	if err := dispatcher.Dispatch(ctx, params); err != nil {
		debug.Error("Failed to dispatch keyspace estimate notification: %v", err)
	}
}

// adminUserIDs returns the IDs of every enabled, non-deleted admin user.
// Used as the fan-out target for system-level notifications
// (agent_error, benchmark_storm, hashlist_malformed). Best-effort: returns
// nil on failure so the caller can keep going.
func (s *JobExecutionService) adminUserIDs(ctx context.Context) []uuid.UUID {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM users
		WHERE role = 'admin' AND account_enabled = true AND deleted_at IS NULL`)
	if err != nil {
		debug.Warning("adminUserIDs query: %v", err)
		return nil
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			debug.Warning("adminUserIDs scan: %v", err)
			continue
		}
		ids = append(ids, id)
	}
	return ids
}

// fanout dispatches the same notification template to a deduplicated set of
// recipients. The dispatcher honors each user's per-channel preferences, so
// callers don't need to think about email/webhook/in-app selection here.
func (s *JobExecutionService) fanout(
	ctx context.Context,
	recipients []uuid.UUID,
	template models.NotificationDispatchParams,
) {
	dispatcher := GetGlobalDispatcher()
	if dispatcher == nil {
		debug.Warning("Notification dispatcher not available, skipping %s fan-out", template.Type)
		return
	}
	seen := make(map[uuid.UUID]struct{}, len(recipients))
	for _, uid := range recipients {
		if uid == uuid.Nil {
			continue
		}
		if _, dup := seen[uid]; dup {
			continue
		}
		seen[uid] = struct{}{}
		params := template
		params.UserID = uid
		if err := dispatcher.Dispatch(ctx, params); err != nil {
			debug.Warning("Dispatch %s to %s: %v", template.Type, uid, err)
		}
	}
}

// DispatchAgentErrorNotification informs the agent owner and admins that an
// agent has been auto-quarantined or otherwise entered an unhealthy state.
// Exported because it's also fired from the scheduling layer (after the
// per-agent benchmark health thresholds trip).
func (s *JobExecutionService) DispatchAgentErrorNotification(
	ctx context.Context,
	agent *models.Agent,
	reason string,
	details map[string]interface{},
) {
	if agent == nil {
		return
	}
	recipients := s.adminUserIDs(ctx)
	if agent.OwnerID != nil {
		recipients = append(recipients, *agent.OwnerID)
	}
	if len(recipients) == 0 {
		debug.Warning("No recipients for agent_error notification (agent %d)", agent.ID)
		return
	}
	data := map[string]interface{}{
		"agent_id":   agent.ID,
		"agent_name": agent.Name,
		"reason":     reason,
		"fired_at":   time.Now().Format(time.RFC3339),
	}
	for k, v := range details {
		if _, dup := data[k]; !dup {
			data[k] = v
		}
	}
	s.fanout(ctx, recipients, models.NotificationDispatchParams{
		Type:       models.NotificationTypeAgentError,
		Title:      "Agent Quarantined",
		Message:    fmt.Sprintf("Agent %q (id=%d) auto-quarantined: %s", agent.Name, agent.ID, reason),
		Data:       data,
		SourceType: "agent",
		SourceID:   fmt.Sprintf("%d", agent.ID),
	})
}

// DispatchHashlistMalformedNotification informs the hashlist owner and admins
// that a hashlist could not be parsed. The reason is operator-facing and
// should include enough context to fix the file (line number, hash mode, etc).
func (s *JobExecutionService) DispatchHashlistMalformedNotification(
	ctx context.Context,
	hashlistID int64,
	hashlistName string,
	ownerID uuid.UUID,
	reason string,
	details map[string]interface{},
) {
	recipients := s.adminUserIDs(ctx)
	if ownerID != uuid.Nil {
		recipients = append(recipients, ownerID)
	}
	if len(recipients) == 0 {
		return
	}
	data := map[string]interface{}{
		"hashlist_id":   hashlistID,
		"hashlist_name": hashlistName,
		"reason":        reason,
		"fired_at":      time.Now().Format(time.RFC3339),
	}
	for k, v := range details {
		if _, dup := data[k]; !dup {
			data[k] = v
		}
	}
	s.fanout(ctx, recipients, models.NotificationDispatchParams{
		Type:       models.NotificationTypeHashlistMalformed,
		Title:      "Hashlist Malformed",
		Message:    fmt.Sprintf("Hashlist %q (id=%d) could not be parsed: %s", hashlistName, hashlistID, reason),
		Data:       data,
		SourceType: "hashlist",
		SourceID:   fmt.Sprintf("%d", hashlistID),
	})
}

// DispatchBenchmarkStormNotification fires an admin-only soft alert when a
// single job has accumulated an unusual number of benchmark failures within
// the storm window — before the per-tuple hard cap auto-fails the job. Lets
// an operator step in early.
func (s *JobExecutionService) DispatchBenchmarkStormNotification(
	ctx context.Context,
	jobExec *models.JobExecution,
	failureCount int,
	windowMinutes int,
) {
	if jobExec == nil {
		return
	}
	recipients := s.adminUserIDs(ctx)
	if len(recipients) == 0 {
		return
	}
	s.fanout(ctx, recipients, models.NotificationDispatchParams{
		Type:    models.NotificationTypeBenchmarkStorm,
		Title:   "Benchmark Storm Detected",
		Message: fmt.Sprintf("Job %q saw %d benchmark failures in the last %d minutes — investigate before it auto-fails.", jobExec.Name, failureCount, windowMinutes),
		Data: map[string]interface{}{
			"job_id":         jobExec.ID.String(),
			"job_name":       jobExec.Name,
			"failure_count":  failureCount,
			"window_minutes": windowMinutes,
			"fired_at":       time.Now().Format(time.RFC3339),
		},
		SourceType: "job",
		SourceID:   jobExec.ID.String(),
	})
}

// chunkLocalProgressPercent computes a task's chunk-local progress percentage
// in BASE (wordlist) units, which is immune to salt/rule drift and never
// overflows int64 -- the same basis the job/layer calc uses in
// job_progress_calculation_service.go.
//
// keyspaceProcessed is the base restore point (stored ABSOLUTELY while a
// keyspace-split task runs, RELATIVELY once complete); keyspaceStart/keyspaceEnd
// are the task's base chunk bounds. agentPercent is the agent's already
// chunk-local ratio, used only as a fallback when the task has no usable base
// chunk span. The returned percent is capped at 99.99 (100.0 is reserved for
// terminal completion writes). baseProc is the chunk-relative base progress,
// returned so the caller can scale it into effective units.
func chunkLocalProgressPercent(keyspaceProcessed, keyspaceStart, keyspaceEnd int64, agentPercent float64) (percent float64, baseProc int64) {
	chunkSize := keyspaceEnd - keyspaceStart // base words
	if keyspaceStart > 0 && keyspaceProcessed >= keyspaceStart {
		baseProc = keyspaceProcessed - keyspaceStart // absolute -> chunk-relative
	} else {
		baseProc = keyspaceProcessed // already relative, or keyspaceStart == 0
	}
	if baseProc < 0 {
		baseProc = 0
	}
	if chunkSize > 0 && baseProc > chunkSize {
		baseProc = chunkSize
	}

	if chunkSize > 0 {
		percent = float64(baseProc) / float64(chunkSize) * 100.0
	} else {
		// Degenerate/legacy task without a base chunk span: fall back to the
		// agent's already chunk-local ratio.
		percent = agentPercent
	}
	if percent >= 100.0 {
		percent = 99.99 // reserve 100.0 for terminal completion writes (CompleteTask / code-6 path)
	}
	if percent < 0 {
		percent = 0
	}
	return percent, baseProc
}

// derivedFractionScale is the fixed-point denominator used by the Step 11s
// derived-position path to turn a big.Int ratio into a float percent without
// ever dividing in float. The ratio is clamped to [0,1] first, so the scaled
// numerator is at most derivedFractionScale and always fits an int64.
const derivedFractionScale = 1_000_000_000

// UpdateTaskProgress updates the progress of a task accounting for rule splitting and keysplit tasks.
//
// keyspaceProcessed is hashcat's restore_point (base words), effectiveProgress
// its progress[0] and totalEffectiveKeyspace its progress[1] — the latter two
// are the absolute (skip-inclusive) candidate counters used by the Step 11s
// fallback below.
func (s *JobExecutionService) UpdateTaskProgress(ctx context.Context, taskID uuid.UUID, keyspaceProcessed int64, effectiveProgress int64, totalEffectiveKeyspace *models.BigInt, hashRate *int64, progressPercent float64) error {
	// Get the task to check for keysplit
	task, err := s.jobTaskRepo.GetByID(ctx, taskID)
	if err != nil {
		return fmt.Errorf("failed to get task for progress update: %w", err)
	}

	// Engine branch. John's node split is INTERLEAVED (line_number % node_count),
	// so a John chunk covers no contiguous keyspace prefix and every piece of the
	// hashcat base-unit / Step-11s derived-restore / keyspace-crossing math below
	// (all of which assume a contiguous restore coordinate) is meaningless for it.
	// Drive John's display progress straight from the status-line percent the
	// agent already computed. Hashcat never enters this branch, so its progress
	// path stays byte-identical.
	if models.NormalizeEngine(s.taskEngine(ctx, task.JobExecutionID)) == models.BinaryTypeJohn {
		return s.updateJohnTaskProgress(ctx, taskID, effectiveProgress, hashRate, progressPercent)
	}

	// Step 11r: recalculate progress_percent as a CHUNK-local fraction in
	// BASE (wordlist) units. A single chunk should read 0% -> 100% over its
	// own lifetime.
	//
	// Why BASE and not effective units: the agent's hashcat progress[0]
	// (effectiveProgress) is in base x rules units -- it does NOT include the
	// salt count. But the task's effective_keyspace_* fields are salt-adjusted
	// (base x rules x salts, set at job creation "to match progress[1]"). On a
	// salted hash type those two operands live in different unit systems, so
	// dividing the salt-free numerator by the salt-inflated chunk span pushed
	// the ratio past 100% for every running chunk and pinned the display at the
	// reserved 99.99. Base units are immune to salt/rule drift and never
	// overflow int64, which is exactly why the job/layer calc in
	// job_progress_calculation_service.go was moved to base units too.
	chunkSize := task.KeyspaceEnd - task.KeyspaceStart
	progressPercent, baseProc := chunkLocalProgressPercent(keyspaceProcessed, task.KeyspaceStart, task.KeyspaceEnd, progressPercent)

	// The task's salt-adjusted effective chunk span, when one was recorded
	// (dispatch pre-computes it for scheduler-v2 tasks; legacy tasks may have
	// NULL coords).
	var chunkEff models.BigInt
	hasChunkEff := false
	if task.EffectiveKeyspaceStart != nil && task.EffectiveKeyspaceEnd != nil {
		chunkEff = task.EffectiveKeyspaceEnd.Sub(*task.EffectiveKeyspaceStart)
		hasChunkEff = chunkEff.IsPositive()
	}

	// Store effective_keyspace_processed consistent with the task's
	// salt-adjusted effective chunk span: scale the chunk-relative base
	// progress by (effective_chunk / base_chunk). big.Int multiply-then-divide
	// keeps this overflow-safe with no int64 truncation (the old code stored
	// the salt-free absolute progress[0] here, which the job-level calc then
	// preferred, understating effective processed on salted jobs).
	effProc := models.NewBigInt(baseProc)
	if hasChunkEff && chunkSize > 0 {
		effProc = models.NewBigInt(baseProc).Mul(chunkEff).DivInt64(chunkSize)
	}

	// Step 11s: derived-position fallback for a frozen restore_point.
	//
	// hashcat can leave restore_point pinned at 0 for an entire run while
	// progress[0] climbs (observed on a 263,950-rule -a 0 job: progress[0]
	// 2.38e9 -> 18.78e9 of progress[1] 245,684,534,996 at 98% GPU util, with
	// restore_point 0 at every sample). The base-unit path above then reads
	// nothing and the task displays 0.000% while genuinely working.
	//
	// Both hashcat counters are absolute and skip-inclusive, and the task was
	// dispatched with --skip = keyspace_start / --limit = chunk size, so
	// progress[1] is the candidate count at keyspace_end. That makes the
	// chunk-local fraction
	//
	//   f = (p0 × keyspace_end − p1 × keyspace_start) / (p1 × chunk size)
	//
	// exact: both operands come from hashcat, so salt/rule bookkeeping and the
	// -S kernel's keyspace ratio cancel out of the ratio.
	//
	// Taken ONLY when the base path yielded nothing, so the base-unit
	// computation stays primary. f is DISPLAY ONLY — it is never written back
	// into restore_point, which stays hashcat's authoritative resume
	// coordinate: rule chunks are iterated outermost, so base words are NOT
	// consumed in order and a derived base offset would resume at the wrong
	// place.
	if baseProc == 0 && chunkSize > 0 && totalEffectiveKeyspace != nil && totalEffectiveKeyspace.IsPositive() {
		p1 := *totalEffectiveKeyspace
		num := models.NewBigInt(effectiveProgress).MulInt64(task.KeyspaceEnd).Sub(p1.MulInt64(task.KeyspaceStart))
		den := p1.MulInt64(chunkSize)
		if den.IsPositive() {
			// Clamp f into [0,1]: progress[1] moves mid-run when salts drop
			// out as hashes crack, which can push the raw ratio out of range.
			if !num.IsPositive() {
				num = models.NewBigInt(0)
			} else if num.Cmp(den) > 0 {
				num = den
			}
			// Scale f into the same unit basis the base path writes: the
			// effective chunk span when known, base units otherwise.
			span := models.NewBigInt(chunkSize)
			if hasChunkEff {
				span = chunkEff
			}
			effProc = num.Mul(span).Div(den)
			progressPercent = float64(num.MulInt64(derivedFractionScale).Div(den).Int64()) / float64(derivedFractionScale) * 100.0
			if progressPercent >= 100.0 {
				progressPercent = 99.99 // reserve 100.0 for terminal completion writes
			}
		}
	}

	// Update the task progress
	// Note: Job-level progress is now calculated by the polling service (JobProgressCalculationService)
	// which runs every 2 seconds and recalculates from task data
	err = s.jobTaskRepo.UpdateProgress(ctx, taskID, keyspaceProcessed, effProc, hashRate, progressPercent)
	if err != nil {
		return fmt.Errorf("failed to update task progress: %w", err)
	}

	return nil
}

// taskEngine returns the cracking engine of a task's parent job, read from
// job_executions.engine. On ANY lookup error it returns hashcat — the engine
// every job used before John existed — so a transient read failure can never
// divert a real hashcat task onto the John progress path. A job carries
// engine=john only when it was created on the John engine (available once a
// verified John binary is registered), so this returns john only for those.
func (s *JobExecutionService) taskEngine(ctx context.Context, jobExecutionID uuid.UUID) models.BinaryType {
	var engine models.BinaryType
	if err := s.db.QueryRowContext(ctx, `SELECT engine FROM job_executions WHERE id = $1`, jobExecutionID).Scan(&engine); err != nil {
		debug.Warning("taskEngine: engine lookup for job %s failed, defaulting to hashcat: %v", jobExecutionID, err)
		return models.BinaryTypeHashcat
	}
	return engine
}

// updateJohnTaskProgress writes an atomic John node chunk's progress. There is
// no contiguous base coordinate to derive anything from, so this bypasses the
// hashcat chunkLocalProgressPercent / Step-11s derived-restore path entirely:
//
//   - progress_percent: John's status-line percent, verbatim (clamped to
//     [0, 99.99]; 100.0 stays reserved for terminal completion writes, same as
//     the hashcat path).
//   - effective_keyspace_processed: the agent's effective candidate count, so
//     the chunk-overrun guard's MadeProgress check (restore_point advance OR
//     effective_keyspace_processed > 0 OR cracks) still sees John is alive —
//     John never advances restore_point, so this is its only non-crack liveness
//     signal.
//   - keyspace_processed: pinned at 0. John has no resumable mid-chunk
//     coordinate; a stopped chunk re-opens its whole node range (see
//     RecoverStoppedJohnTaskByID), so there is no "position" to record.
//
// UpdateProgress keeps both display columns forward-only via GREATEST and
// admits the keyspace_processed=0 write (COALESCE(keyspace_processed,0) <= 0).
func (s *JobExecutionService) updateJohnTaskProgress(ctx context.Context, taskID uuid.UUID, effectiveProgress int64, hashRate *int64, progressPercent float64) error {
	percent := progressPercent
	if percent < 0 {
		percent = 0
	}
	if percent >= 100.0 {
		percent = 99.99
	}
	if effectiveProgress < 0 {
		effectiveProgress = 0
	}
	if err := s.jobTaskRepo.UpdateProgress(ctx, taskID, 0, models.NewBigInt(effectiveProgress), hashRate, percent); err != nil {
		return fmt.Errorf("failed to update john task progress: %w", err)
	}
	return nil
}

// UpdateKeyspaceInfo updates the keyspace information for a job execution
func (s *JobExecutionService) UpdateKeyspaceInfo(ctx context.Context, job *models.JobExecution) error {
	return s.jobExecRepo.UpdateKeyspaceInfo(ctx, job)
}

// RepairPendingJobKeyspaces is a boot-time safety net. It finds pending jobs
// that never started (no processed/dispatched keyspace) and whose keyspace is
// not accurate, then recomputes an accurate keyspace via hashcat
// --keyspace/--total-candidates from the job's OWN attack params and persists it
// (both the job_executions row and its scheduler-v2 scheduling_units). This
// self-heals jobs left inaccurate by an older build — e.g. the scheduler-v2
// bootstrap deadlock that stranded pending jobs — without waiting on an agent
// benchmark, for the common non-optimized case.
//
// Skipped (left to the scheduler's agent-benchmark path):
//   - association (-a 9): hashcat rejects --keyspace/--total-candidates
//   - increment-mode jobs: keyspace is tracked per layer, not job-wide
//   - jobs whose --total-candidates can't produce an accurate value (e.g. it
//     timed out): the agent benchmark remains the backstop
//
// Best-effort: per-job errors are logged and skipped. Returns how many were
// repaired. Intended to run once at server start; safe to run repeatedly (a
// job already accurate or started is skipped, so it's a cheap no-op afterward).
func (s *JobExecutionService) RepairPendingJobKeyspaces(ctx context.Context) (int, error) {
	jobs, err := s.jobExecRepo.GetPendingJobs(ctx)
	if err != nil {
		return 0, fmt.Errorf("list pending jobs: %w", err)
	}
	unitRepo := repository.NewSchedulingUnitRepository(s.db)
	repaired := 0
	for i := range jobs {
		job := jobs[i]
		if job.IsAccurateKeyspace {
			continue
		}
		if job.ProcessedKeyspace.IsPositive() || job.DispatchedKeyspace.IsPositive() {
			continue // already started — don't disturb in-flight accounting
		}
		if job.AttackMode == models.AttackModeAssociation {
			continue
		}
		// John jobs are sized accurately at creation (base = a virtual-node
		// count, effective = a pure-Go candidate count), so they are already
		// caught by the is_accurate_keyspace skip above. Guard explicitly anyway:
		// this repair path is hashcat-only — it would run calculateKeyspaceDetailed
		// and then salt-multiply a node count as if it were a wordlist keyspace.
		if models.NormalizeEngine(job.Engine) == models.BinaryTypeJohn {
			continue
		}
		if job.IncrementMode != "" && job.IncrementMode != "off" {
			continue
		}

		hashlist, hlErr := s.hashlistRepo.GetByID(ctx, job.HashlistID)
		if hlErr != nil || hashlist == nil {
			debug.Warning("RepairPendingJobKeyspaces: job %s hashlist %d: %v", job.ID, job.HashlistID, hlErr)
			continue
		}

		// Rebuild a preset-shaped struct from the job's own params so we reuse
		// the exact same calculation path as creation (calculateKeyspaceDetailed).
		tempPreset := &models.PresetJob{
			Name:               job.Name,
			WordlistIDs:        job.WordlistIDs,
			RuleIDs:            job.RuleIDs,
			AttackMode:         job.AttackMode,
			HashType:           hashlist.HashTypeID,
			BinaryVersion:      job.BinaryVersion,
			Mask:               job.Mask,
			CustomCharsets:     job.CustomCharsets,
			CustomCharsetFiles: job.CustomCharsetFiles,
			HexCharset:         job.HexCharset,
			Engine:             job.Engine,
		}

		ks, kErr := s.calculateKeyspaceDetailed(ctx, tempPreset, hashlist)
		if kErr != nil {
			debug.Warning("RepairPendingJobKeyspaces: job %s keyspace calc failed: %v", job.ID, kErr)
			continue
		}
		base, effective, accurate := ks.base, ks.effective, ks.isAccurate
		// Repair only accepts an exact measurement. An estimated base is skipped
		// rather than written, so this path never needs the baseEstimated flag —
		// leaving the job as it is lets the agent benchmark resolve it instead.
		if !accurate || base == nil || effective == nil || *base <= 0 || !effective.IsPositive() {
			continue // couldn't measure accurately; leave for the agent benchmark
		}

		// Salt adjustment: effective = base × rules × salts (matches hashcat's
		// progress[1] and the creation-time logic). --total-candidates is
		// hashlist-independent, so salts are applied here.
		eff := *effective
		if ht, htErr := s.hashTypeRepo.GetByID(ctx, hashlist.HashTypeID); htErr == nil && ht != nil && ht.IsSalted {
			if salt := int64(hashlist.TotalHashes); salt > 0 {
				eff = eff.MulInt64(salt)
			}
		}
		mf := eff.DivRoundInt64(*base).Int64() // rounded, display-only
		if mf < 1 {
			mf = 1
		}

		job.BaseKeyspace = base
		job.EffectiveKeyspace = &eff
		job.IsAccurateKeyspace = true
		job.MultiplicationFactor = mf
		if err := s.jobExecRepo.UpdateKeyspaceInfo(ctx, &job); err != nil {
			debug.Warning("RepairPendingJobKeyspaces: persist job %s: %v", job.ID, err)
			continue
		}

		// Propagate to scheduler-v2 units so the dispatch gate opens without an
		// agent benchmark. Non-increment jobs have exactly one unit.
		if units, uErr := unitRepo.GetByParentJobID(ctx, job.ID); uErr == nil {
			for _, u := range units {
				if err := unitRepo.UpdateEffectiveKeyspace(ctx, u.ID, eff, true); err != nil {
					debug.Warning("RepairPendingJobKeyspaces: unit %s: %v", u.ID, err)
				}
			}
		} else {
			debug.Warning("RepairPendingJobKeyspaces: get units for job %s: %v", job.ID, uErr)
		}

		repaired++
		debug.Info("RepairPendingJobKeyspaces: job %s now accurate (base=%d effective=%s)", job.ID, *base, eff.String())
	}
	if repaired > 0 {
		debug.Info("RepairPendingJobKeyspaces: repaired %d pending job(s)", repaired)
	}
	return repaired, nil
}

// UpdateCrackedCount updates the total number of cracked hashes for a job execution
// DEPRECATED: This method is deprecated as cracked counts are now tracked at the hashlist level
func (s *JobExecutionService) UpdateCrackedCount(ctx context.Context, jobExecutionID uuid.UUID, additionalCracks int) error {
	// This method is deprecated and should not be used
	// Cracked counts are now tracked on the hashlists table, not job_executions
	debug.Log("WARNING: UpdateCrackedCount called on job execution service (deprecated)", map[string]interface{}{
		"job_id":            jobExecutionID,
		"additional_cracks": additionalCracks,
	})
	return nil
}

// CanInterruptJob checks if a job can be interrupted by a higher priority job
func (s *JobExecutionService) CanInterruptJob(ctx context.Context, newJobPriority int) ([]models.JobExecution, error) {
	// Check if job interruption is enabled
	interruptionSetting, err := s.systemSettingsRepo.GetSetting(ctx, "job_interruption_enabled")
	if err != nil {
		return nil, fmt.Errorf("failed to get interruption setting: %w", err)
	}

	if interruptionSetting.Value == nil || *interruptionSetting.Value != "true" {
		return []models.JobExecution{}, nil // Interruption disabled
	}

	// Get interruptible jobs with lower priority
	interruptibleJobs, err := s.jobExecRepo.GetInterruptibleJobs(ctx, newJobPriority)
	if err != nil {
		return nil, fmt.Errorf("failed to get interruptible jobs: %w", err)
	}

	return interruptibleJobs, nil
}

// InterruptJob interrupts a running job for a higher priority job
// If taskIDsToInterrupt is provided (non-empty), only those specific tasks will be interrupted.
// If taskIDsToInterrupt is nil or empty, ALL running tasks for the job will be interrupted.
// This uses SetTaskStopping to preserve agent_id until the agent acknowledges the stop.
func (s *JobExecutionService) InterruptJob(ctx context.Context, jobExecutionID, interruptingJobID uuid.UUID, taskIDsToInterrupt []uuid.UUID) error {
	err := s.jobExecRepo.InterruptExecution(ctx, jobExecutionID, interruptingJobID)
	if err != nil {
		return fmt.Errorf("failed to interrupt job: %w", err)
	}

	// Get tasks for this job
	tasks, err := s.jobTaskRepo.GetTasksByJobExecution(ctx, jobExecutionID)
	if err != nil {
		return fmt.Errorf("failed to get tasks for interrupted job: %w", err)
	}

	// Build a set of task IDs to interrupt for quick lookup
	interruptSet := make(map[uuid.UUID]bool)
	selectiveInterrupt := len(taskIDsToInterrupt) > 0
	for _, tid := range taskIDsToInterrupt {
		interruptSet[tid] = true
	}

	for _, task := range tasks {
		if task.Status == models.JobTaskStatusRunning || task.Status == models.JobTaskStatusAssigned {
			// If selective interrupt, only interrupt tasks in the list
			if selectiveInterrupt && !interruptSet[task.ID] {
				debug.Log("Skipping task not in interrupt list", map[string]interface{}{
					"task_id": task.ID,
					"job_id":  jobExecutionID,
				})
				continue
			}

			// Set task to stopping (keeps agent_id until stop ack is received)
			err = s.jobTaskRepo.SetTaskStopping(ctx, task.ID)
			if err != nil {
				debug.Log("Failed to set task to stopping", map[string]interface{}{
					"task_id": task.ID,
					"error":   err.Error(),
				})
			} else {
				debug.Log("Set task to stopping", map[string]interface{}{
					"task_id":  task.ID,
					"agent_id": task.AgentID,
				})
			}

			// Note: We do NOT clear agent busy status here anymore.
			// Agent busy status will be cleared in ClearStoppedTaskAgent after the agent
			// acknowledges the stop via task_stop_ack message.
		}
	}

	debug.Log("Job interrupted", map[string]interface{}{
		"job_execution_id":    jobExecutionID,
		"interrupting_job_id": interruptingJobID,
		"selective_interrupt": selectiveInterrupt,
		"tasks_to_interrupt":  len(taskIDsToInterrupt),
	})

	return nil
}

// GetSystemSetting retrieves a system setting by key (public method for integration)
func (s *JobExecutionService) GetSystemSetting(ctx context.Context, key string) (int, error) {
	setting, err := s.systemSettingsRepo.GetSetting(ctx, key)
	if err != nil {
		return 0, err
	}

	if setting.Value == nil {
		return 0, fmt.Errorf("setting value is null")
	}

	value, err := strconv.Atoi(*setting.Value)
	if err != nil {
		return 0, fmt.Errorf("invalid setting value: %w", err)
	}

	return value, nil
}

// getKeyspaceTimeout returns the configured timeout for keyspace/total-candidates calculations.
func (s *JobExecutionService) getKeyspaceTimeout(ctx context.Context) time.Duration {
	setting, err := s.systemSettingsRepo.GetSetting(ctx, "keyspace_calculation_timeout_minutes")
	if err == nil && setting.Value != nil {
		if val, err := strconv.Atoi(*setting.Value); err == nil && val > 0 {
			return time.Duration(val) * time.Minute
		}
	}
	return 4 * time.Minute // default
}

// GetJobExecutionByID retrieves a job execution by ID (public method for integration)
func (s *JobExecutionService) GetJobExecutionByID(ctx context.Context, id uuid.UUID) (*models.JobExecution, error) {
	return s.jobExecRepo.GetByID(ctx, id)
}

// RetryFailedChunk attempts to retry a failed job task chunk
func (s *JobExecutionService) RetryFailedChunk(ctx context.Context, taskID uuid.UUID) error {
	debug.Log("Attempting to retry failed chunk", map[string]interface{}{
		"task_id": taskID,
	})

	// Get the current task
	task, err := s.jobTaskRepo.GetByID(ctx, taskID)
	if err != nil {
		return fmt.Errorf("failed to get task: %w", err)
	}

	// Get max retry attempts from system settings
	maxRetryAttempts, err := s.GetSystemSetting(ctx, "max_chunk_retry_attempts")
	if err != nil {
		debug.Log("Failed to get max retry attempts, using default", map[string]interface{}{
			"error": err.Error(),
		})
		maxRetryAttempts = 3 // Default fallback
	}

	// Check if we can retry
	if task.RetryCount >= maxRetryAttempts {
		debug.Log("Maximum retry attempts reached", map[string]interface{}{
			"task_id":     taskID,
			"retry_count": task.RetryCount,
			"max_retries": maxRetryAttempts,
		})

		// Mark as permanently failed
		err = s.jobTaskRepo.UpdateTaskStatus(ctx, taskID, "failed", "failed")
		if err != nil {
			return fmt.Errorf("failed to mark task as permanently failed: %w", err)
		}

		return fmt.Errorf("maximum retry attempts (%d) exceeded for task %s", maxRetryAttempts, taskID)
	}

	// Reset task for retry
	err = s.jobTaskRepo.ResetTaskForRetry(ctx, taskID)
	if err != nil {
		return fmt.Errorf("failed to reset task for retry: %w", err)
	}

	debug.Log("Chunk reset for retry", map[string]interface{}{
		"task_id":     taskID,
		"retry_count": task.RetryCount + 1,
	})

	return nil
}

// ProcessFailedChunks automatically retries failed chunks based on system settings
func (s *JobExecutionService) ProcessFailedChunks(ctx context.Context, jobExecutionID uuid.UUID) error {
	debug.Log("Processing failed chunks for job", map[string]interface{}{
		"job_execution_id": jobExecutionID,
	})

	// Get all failed tasks for this job execution
	failedTasks, err := s.jobTaskRepo.GetFailedTasksByJobExecution(ctx, jobExecutionID)
	if err != nil {
		return fmt.Errorf("failed to get failed tasks: %w", err)
	}

	retriedCount := 0
	permanentFailureCount := 0

	for _, task := range failedTasks {
		err := s.RetryFailedChunk(ctx, task.ID)
		if err != nil {
			debug.Log("Failed to retry chunk", map[string]interface{}{
				"task_id": task.ID,
				"error":   err.Error(),
			})
			permanentFailureCount++
		} else {
			retriedCount++
		}
	}

	debug.Log("Completed failed chunk processing", map[string]interface{}{
		"job_execution_id":        jobExecutionID,
		"retried_count":           retriedCount,
		"permanent_failure_count": permanentFailureCount,
		"total_failed_tasks":      len(failedTasks),
	})

	return nil
}

// UpdateChunkStatusWithCracks updates a chunk's status and crack count
func (s *JobExecutionService) UpdateChunkStatusWithCracks(ctx context.Context, taskID uuid.UUID, crackCount int, detailedStatus string) error {
	debug.Log("Updating chunk status with crack information", map[string]interface{}{
		"task_id":         taskID,
		"crack_count":     crackCount,
		"detailed_status": detailedStatus,
	})

	err := s.jobTaskRepo.UpdateTaskWithCracks(ctx, taskID, crackCount, detailedStatus)
	if err != nil {
		return fmt.Errorf("failed to update task with cracks: %w", err)
	}

	return nil
}

// GetDynamicChunkSize calculates optimal chunk size based on agent benchmark data
func (s *JobExecutionService) GetDynamicChunkSize(ctx context.Context, agentID int, attackMode int, hashType int, defaultDurationSeconds int) (int64, error) {
	debug.Log("Calculating dynamic chunk size", map[string]interface{}{
		"agent_id":         agentID,
		"attack_mode":      attackMode,
		"hash_type":        hashType,
		"default_duration": defaultDurationSeconds,
	})

	// Get agent benchmark for this specific attack mode and hash type
	// Note: saltCount is nil here as this function doesn't have job context
	// For salt-aware lookups, use the chunk planning service which has full context
	// Legacy helper (no callers in scheduler-v2): hashcat scope only.
	benchmark, err := s.benchmarkRepo.GetAgentBenchmark(ctx, agentID, models.HashcatScope(), models.AttackMode(attackMode), hashType, nil)
	if err != nil {
		debug.Log("No benchmark found, using default chunk size", map[string]interface{}{
			"agent_id":    agentID,
			"attack_mode": attackMode,
			"hash_type":   hashType,
			"error":       err.Error(),
		})
		// Return a default chunk size (e.g., 1M keyspace)
		return 1000000, nil
	}

	// Calculate keyspace size for the default duration
	// keyspace = benchmark_speed * duration_seconds
	keyspaceSize := benchmark.Speed * int64(defaultDurationSeconds)

	debug.Log("Dynamic chunk size calculated", map[string]interface{}{
		"agent_id":        agentID,
		"benchmark_speed": benchmark.Speed,
		"duration":        defaultDurationSeconds,
		"keyspace_size":   keyspaceSize,
	})

	return keyspaceSize, nil
}

// getWordlistWordCount returns the recorded word_count for a wordlist ID, or 0 on any error.
// Used to supply a wordlist multiplier to utils.CalculateEffectiveKeyspace for hybrid modes.
// Returning 0 is safe — the estimator treats values < 2 as "no multiplier".
// Skips client-specific wordlist prefixes ("client:" / "potfile:") since those line counts
// live in different repositories; hybrid jobs use regular wordlists via numeric IDs.
func (s *JobExecutionService) getWordlistWordCount(ctx context.Context, wordlistIDStr string) int64 {
	if strings.HasPrefix(wordlistIDStr, "client:") || strings.HasPrefix(wordlistIDStr, "potfile:") {
		return 0
	}
	wordlistID, err := strconv.ParseInt(wordlistIDStr, 10, 64)
	if err != nil {
		return 0
	}
	wordlists, err := s.fileRepo.GetWordlists(ctx, "")
	if err != nil {
		return 0
	}
	for _, wl := range wordlists {
		if int64(wl.ID) == wordlistID {
			return wl.WordCount
		}
	}
	return 0
}

// resolveWordlistPath gets the actual file path for a wordlist ID
func (s *JobExecutionService) resolveWordlistPath(ctx context.Context, wordlistIDStr string) (string, error) {
	// Check for client-specific wordlist prefix "client:UUID"
	if strings.HasPrefix(wordlistIDStr, "client:") {
		uuidStr := strings.TrimPrefix(wordlistIDStr, "client:")
		clientWordlistID, err := uuid.Parse(uuidStr)
		if err != nil {
			return "", fmt.Errorf("invalid client wordlist ID format: %w", err)
		}
		if s.clientWordlistRepo == nil {
			return "", fmt.Errorf("client wordlist repository not configured")
		}
		wordlist, err := s.clientWordlistRepo.GetByID(ctx, clientWordlistID)
		if err != nil {
			return "", fmt.Errorf("client wordlist not found: %w", err)
		}
		debug.Log("Resolved client wordlist path", map[string]interface{}{
			"client_wordlist_id": clientWordlistID,
			"file_path":          wordlist.FilePath,
		})
		return wordlist.FilePath, nil
	}

	// Check for client potfile prefix "potfile:ID"
	if strings.HasPrefix(wordlistIDStr, "potfile:") {
		idStr := strings.TrimPrefix(wordlistIDStr, "potfile:")
		potfileID, err := strconv.Atoi(idStr)
		if err != nil {
			return "", fmt.Errorf("invalid potfile ID format: %w", err)
		}
		if s.clientPotfileRepo == nil {
			return "", fmt.Errorf("client potfile repository not configured")
		}
		potfile, err := s.clientPotfileRepo.GetByID(ctx, potfileID)
		if err != nil {
			return "", fmt.Errorf("client potfile not found: %w", err)
		}
		debug.Log("Resolved client potfile path", map[string]interface{}{
			"potfile_id": potfileID,
			"file_path":  potfile.FilePath,
		})
		return potfile.FilePath, nil
	}

	// Try to parse as integer ID first (global wordlist)
	if wordlistID, err := strconv.Atoi(wordlistIDStr); err == nil {
		// Look up wordlist in database
		wordlists, err := s.fileRepo.GetWordlists(ctx, "")
		if err != nil {
			return "", fmt.Errorf("failed to get wordlists: %w", err)
		}

		for _, wl := range wordlists {
			if wl.ID == wordlistID {
				// The Name field already contains the relative path from wordlists directory
				// e.g., "general/crackstation.txt"
				path := filepath.Join(storagepaths.WordlistsRoot(), wl.Name)

				debug.Log("Resolved wordlist path", map[string]interface{}{
					"wordlist_id": wordlistID,
					"category":    wl.Category,
					"name_field":  wl.Name,
					"path":        path,
				})
				return path, nil
			}
		}
		return "", fmt.Errorf("wordlist with ID %d not found", wordlistID)
	}

	// If not a numeric ID, treat as a filename
	path := filepath.Join(storagepaths.WordlistsRoot(), wordlistIDStr)
	debug.Log("Resolved wordlist path from string", map[string]interface{}{
		"wordlist_str": wordlistIDStr,
		"path":         path,
	})
	return path, nil
}

// resolveRulePath gets the actual file path for a rule ID
func (s *JobExecutionService) resolveRulePath(ctx context.Context, ruleIDStr string) (string, error) {
	debug.Log("Resolving rule path", map[string]interface{}{
		"rule_id_str":    ruleIDStr,
		"data_directory": s.dataDirectory,
	})

	// Try to parse as integer ID first
	if ruleID, err := strconv.Atoi(ruleIDStr); err == nil {
		// Look up rule in database
		rules, err := s.fileRepo.GetRules(ctx, "")
		if err != nil {
			return "", fmt.Errorf("failed to get rules: %w", err)
		}

		debug.Log("Looking for rule in database", map[string]interface{}{
			"rule_id":     ruleID,
			"total_rules": len(rules),
		})

		for _, rule := range rules {
			if rule.ID == ruleID {
				// The Name field already contains the relative path from rules directory
				// e.g., "hashcat/_nsakey.v2.dive.rule"
				path := filepath.Join(storagepaths.RulesRoot(), rule.Name)

				debug.Log("Resolved rule path", map[string]interface{}{
					"rule_id":     ruleID,
					"category":    rule.Category,
					"name_field":  rule.Name,
					"path":        path,
					"file_exists": fileExists(path),
				})
				return path, nil
			}
		}
		return "", fmt.Errorf("rule with ID %d not found", ruleID)
	}

	// If not a numeric ID, treat as a filename
	path := filepath.Join(storagepaths.RulesRoot(), ruleIDStr)
	debug.Log("Resolved rule path from string", map[string]interface{}{
		"rule_str": ruleIDStr,
		"path":     path,
	})
	return path, nil
}

// resolveAssociationWordlistPath resolves an association wordlist ID string to its file path
func (s *JobExecutionService) resolveAssociationWordlistPath(ctx context.Context, assocWordlistIDStr string) (string, error) {
	assocWordlistID, err := uuid.Parse(assocWordlistIDStr)
	if err != nil {
		return "", fmt.Errorf("invalid association wordlist ID: %w", err)
	}
	filePath, err := s.assocWordlistRepo.GetFilePath(ctx, assocWordlistID)
	if err != nil {
		return "", fmt.Errorf("failed to get association wordlist path: %w", err)
	}
	return filePath, nil
}

// getAssociationWordlistLineCount retrieves the line count for an association wordlist
func (s *JobExecutionService) getAssociationWordlistLineCount(ctx context.Context, assocWordlistIDStr string) (int64, error) {
	assocWordlistID, err := uuid.Parse(assocWordlistIDStr)
	if err != nil {
		return 0, fmt.Errorf("invalid association wordlist ID: %w", err)
	}
	wordlist, err := s.assocWordlistRepo.GetByID(ctx, assocWordlistID)
	if err != nil {
		return 0, fmt.Errorf("failed to get association wordlist: %w", err)
	}
	return wordlist.LineCount, nil
}

// GetTotalRuleCount retrieves the sum of rule counts for a list of rule IDs
func (s *JobExecutionService) GetTotalRuleCount(ctx context.Context, ruleIDs []string) (int64, error) {
	if len(ruleIDs) == 0 {
		return 1, nil // No rules = multiplier of 1
	}

	var totalCount int64 = 0
	for _, ruleIDStr := range ruleIDs {
		ruleID, err := strconv.Atoi(ruleIDStr)
		if err != nil {
			continue
		}
		var ruleCount int64
		err = s.db.QueryRowContext(ctx,
			"SELECT rule_count FROM rules WHERE id = $1", ruleID).Scan(&ruleCount)
		if err != nil {
			continue
		}
		totalCount += ruleCount
	}
	if totalCount == 0 {
		return 1, nil
	}
	return totalCount, nil
}

// buildAttackCommand builds the hashcat attack command from a job execution
// Job executions are self-contained and no longer require preset lookups
// The presetJob parameter is deprecated and should always be nil
// layerMask can be provided for increment layer tasks - if set, it overrides job.Mask and skips increment flags
func (s *JobExecutionService) buildAttackCommand(ctx context.Context, presetJob *models.PresetJob, job *models.JobExecution, layerMask string) (string, error) {
	// Resolve binary version pattern to actual binary ID
	if job.BinaryVersion == "" {
		return "", fmt.Errorf("no binary version pattern available in job execution")
	}

	// Legacy scheduler path that builds a hashcat command line: hashcat-only.
	binaryVersionID, err := s.resolveBinaryVersionPattern(ctx, job.Engine, job.BinaryVersion)
	if err != nil {
		return "", fmt.Errorf("failed to resolve binary version pattern %q: %w", job.BinaryVersion, err)
	}

	// Get the hashcat binary path
	hashcatPath, err := s.binaryManager.GetLocalBinaryPath(ctx, binaryVersionID)
	if err != nil {
		return "", fmt.Errorf("failed to get hashcat binary path: %w", err)
	}

	// Construct the hashlist path where agent will store it locally
	// Agents download hashlists and store them as: data/hashlists/<hashlist_id>.hash
	hashlistPath := filepath.Join("hashlists", fmt.Sprintf("%d.hash", job.HashlistID))

	// Build the command
	var args []string

	// Use attack mode directly from job (0 is valid for AttackModeStraight)
	attackMode := job.AttackMode

	// Use hash type directly from job (job_executions are self-contained)
	hashType := job.HashType

	// Attack mode
	args = append(args, "-a", strconv.Itoa(int(attackMode)))

	// Hash type
	args = append(args, "-m", strconv.Itoa(hashType))

	// Hashlist
	args = append(args, hashlistPath)

	// Use wordlist and rule IDs directly from job (job_executions are self-contained)
	wordlistIDs := job.WordlistIDs
	ruleIDs := job.RuleIDs

	// Attack-specific arguments
	switch attackMode {
	case models.AttackModeStraight, models.AttackModeAssociation:
		// Add wordlists
		for _, wordlistIDStr := range wordlistIDs {
			wordlistPath, err := s.resolveWordlistPath(ctx, wordlistIDStr)
			if err != nil {
				return "", fmt.Errorf("failed to resolve wordlist path: %w", err)
			}
			args = append(args, wordlistPath)
		}
		// Add rules
		for _, ruleIDStr := range ruleIDs {
			rulePath, err := s.resolveRulePath(ctx, ruleIDStr)
			if err != nil {
				return "", fmt.Errorf("failed to resolve rule path: %w", err)
			}
			args = append(args, "-r", rulePath)
		}

	case models.AttackModeCombination:
		// Add two wordlists
		if len(wordlistIDs) >= 2 {
			wordlist1Path, err := s.resolveWordlistPath(ctx, wordlistIDs[0])
			if err != nil {
				return "", fmt.Errorf("failed to resolve wordlist1 path: %w", err)
			}
			wordlist2Path, err := s.resolveWordlistPath(ctx, wordlistIDs[1])
			if err != nil {
				return "", fmt.Errorf("failed to resolve wordlist2 path: %w", err)
			}
			args = append(args, wordlist1Path, wordlist2Path)
		}

	case models.AttackModeBruteForce:
		// Add mask - use layerMask if provided (for increment layers), otherwise use job.Mask
		mask := job.Mask
		if layerMask != "" {
			mask = layerMask
		}
		if mask != "" {
			args = append(args, mask)
		}

	case models.AttackModeHybridWordlistMask:
		// Add wordlist and mask - use layerMask if provided (for increment layers), otherwise use job.Mask
		mask := job.Mask
		if layerMask != "" {
			mask = layerMask
		}
		if len(wordlistIDs) > 0 && mask != "" {
			wordlistPath, err := s.resolveWordlistPath(ctx, wordlistIDs[0])
			if err != nil {
				return "", fmt.Errorf("failed to resolve wordlist path: %w", err)
			}
			args = append(args, wordlistPath, mask)
		}

	case models.AttackModeHybridMaskWordlist:
		// Add mask and wordlist - use layerMask if provided (for increment layers), otherwise use job.Mask
		mask := job.Mask
		if layerMask != "" {
			mask = layerMask
		}
		if mask != "" && len(wordlistIDs) > 0 {
			wordlistPath, err := s.resolveWordlistPath(ctx, wordlistIDs[0])
			if err != nil {
				return "", fmt.Errorf("failed to resolve wordlist path: %w", err)
			}
			args = append(args, mask, wordlistPath)
		}
	}

	// Add any additional arguments from job (job_executions are self-contained)
	if job.AdditionalArgs != nil && *job.AdditionalArgs != "" {
		additionalArgs := strings.Fields(*job.AdditionalArgs)
		args = append(args, additionalArgs...)
	}

	// Add increment flags for mask-based attacks
	// SKIP increment flags when layerMask is provided - the backend handles layer distribution
	if layerMask == "" && (job.IncrementMode == "increment" || job.IncrementMode == "increment_inverse") {
		if job.IncrementMode == "increment" {
			args = append(args, "--increment")
		} else if job.IncrementMode == "increment_inverse" {
			args = append(args, "--increment-inverse")
		}

		if job.IncrementMin != nil {
			args = append(args, "--increment-min", strconv.Itoa(*job.IncrementMin))
		}

		if job.IncrementMax != nil {
			args = append(args, "--increment-max", strconv.Itoa(*job.IncrementMax))
		}
	}

	// Join command
	fullCmd := hashcatPath + " " + strings.Join(args, " ")
	return fullCmd, nil
}

// CleanupJobResources cleans up all resources for a completed/failed/cancelled job
func (s *JobExecutionService) CleanupJobResources(ctx context.Context, jobID uuid.UUID) error {
	debug.Log("Cleaning up job resources", map[string]interface{}{
		"job_id": jobID,
	})

	// Self-healing sweep of ephemeral filtered wordlists (GH #40) owned by any
	// terminal job. Running it here means every completed job also clears
	// stragglers left by failed/cancelled jobs that didn't reach this path.
	if err := s.sweepEphemeralWordlists(ctx); err != nil {
		debug.Error("Failed to sweep ephemeral filtered wordlists: %v", err)
	}

	return nil
}

// sweepEphemeralWordlists deletes ephemeral (job-scoped) filtered wordlists whose
// owning job has reached a terminal state, removing both the file and the row
// (GH #40). It is best-effort and safe to run repeatedly.
func (s *JobExecutionService) sweepEphemeralWordlists(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT w.id, w.file_name
		FROM wordlists w
		JOIN job_executions j ON j.id = w.owner_job_id
		WHERE w.is_ephemeral = true
		  AND j.status IN ('completed', 'failed', 'cancelled')`)
	if err != nil {
		return fmt.Errorf("query ephemeral wordlists: %w", err)
	}
	defer rows.Close()

	type ephemeral struct {
		id       int
		fileName string
	}
	var toDelete []ephemeral
	for rows.Next() {
		var e ephemeral
		if err := rows.Scan(&e.id, &e.fileName); err != nil {
			debug.Error("Failed to scan ephemeral wordlist row: %v", err)
			continue
		}
		toDelete = append(toDelete, e)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	for _, e := range toDelete {
		filePath := filepath.Join(storagepaths.WordlistsRoot(), e.fileName)
		if rmErr := os.Remove(filePath); rmErr != nil && !os.IsNotExist(rmErr) {
			debug.Error("Failed to remove ephemeral wordlist file %s: %v", filePath, rmErr)
		}
		if _, delErr := s.db.ExecContext(ctx, "DELETE FROM wordlist_tags WHERE wordlist_id = $1", e.id); delErr != nil {
			debug.Error("Failed to delete tags for ephemeral wordlist %d: %v", e.id, delErr)
		}
		if _, delErr := s.db.ExecContext(ctx, "DELETE FROM wordlists WHERE id = $1", e.id); delErr != nil {
			debug.Error("Failed to delete ephemeral wordlist row %d: %v", e.id, delErr)
			continue
		}
		debug.Info("Swept ephemeral filtered wordlist %d (%s)", e.id, e.fileName)
	}
	return nil
}

// SweepEphemeralWordlists is the exported wrapper around sweepEphemeralWordlists so
// other callers (e.g. bulk job deletion) can clear stragglers owned by terminal jobs.
func (s *JobExecutionService) SweepEphemeralWordlists(ctx context.Context) error {
	return s.sweepEphemeralWordlists(ctx)
}

// CleanupEphemeralWordlistsForJob removes the file and DB row for every ephemeral
// (job-scoped) filtered wordlist owned by jobID, regardless of the job's status
// (GH #40). This must run on explicit job DELETE *before* the job row is removed:
// the wordlists.owner_job_id FK is ON DELETE CASCADE, so deleting the job first drops
// the wordlist row and leaves its file orphaned on disk with nothing pointing at it
// (sweepEphemeralWordlists keys off owner_job_id and could never find it again).
// Best-effort and safe to call for jobs that own no ephemeral wordlists.
func (s *JobExecutionService) CleanupEphemeralWordlistsForJob(ctx context.Context, jobID uuid.UUID) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, file_name
		FROM wordlists
		WHERE is_ephemeral = true AND owner_job_id = $1`, jobID)
	if err != nil {
		return fmt.Errorf("query ephemeral wordlists for job %s: %w", jobID, err)
	}
	defer rows.Close()

	type ephemeral struct {
		id       int
		fileName string
	}
	var toDelete []ephemeral
	for rows.Next() {
		var e ephemeral
		if err := rows.Scan(&e.id, &e.fileName); err != nil {
			debug.Error("Failed to scan ephemeral wordlist row for job %s: %v", jobID, err)
			continue
		}
		toDelete = append(toDelete, e)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	for _, e := range toDelete {
		filePath := filepath.Join(storagepaths.WordlistsRoot(), e.fileName)
		if rmErr := os.Remove(filePath); rmErr != nil && !os.IsNotExist(rmErr) {
			debug.Error("Failed to remove ephemeral wordlist file %s: %v", filePath, rmErr)
		}
		if _, delErr := s.db.ExecContext(ctx, "DELETE FROM wordlist_tags WHERE wordlist_id = $1", e.id); delErr != nil {
			debug.Error("Failed to delete tags for ephemeral wordlist %d: %v", e.id, delErr)
		}
		if _, delErr := s.db.ExecContext(ctx, "DELETE FROM wordlists WHERE id = $1", e.id); delErr != nil {
			debug.Error("Failed to delete ephemeral wordlist row %d: %v", e.id, delErr)
			continue
		}
		debug.Info("Deleted ephemeral filtered wordlist %d (%s) on job %s deletion", e.id, e.fileName, jobID)
	}
	return nil
}

// HandleTaskCompletion handles cleanup when a task completes (success or failure)
func (s *JobExecutionService) HandleTaskCompletion(ctx context.Context, taskID uuid.UUID) error {
	debug.Log("HandleTaskCompletion called", map[string]interface{}{
		"task_id": taskID,
	})

	// Get task
	task, err := s.jobTaskRepo.GetByID(ctx, taskID)
	if err != nil {
		debug.Error("Failed to get task in HandleTaskCompletion: %v", err)
		return fmt.Errorf("failed to get task: %w", err)
	}

	debug.Log("Retrieved task for completion handling", map[string]interface{}{
		"task_id":            taskID,
		"increment_layer_id": task.IncrementLayerID,
		"status":             task.Status,
		"job_execution_id":   task.JobExecutionID,
	})

	// Scheduler-v2 cascade: when a v2 task completes normally, mark its
	// keyspace interval 'completed' too. Without this, intervals stay
	// 'assigned' forever for normally-completed tasks (only RecoverTaskByID's
	// truncate path was updating intervals previously). Legacy tasks have
	// no row in job_keyspace_intervals, so the UPDATE is a safe no-op for
	// them. Status guard makes repeat calls safe. Best-effort: log on
	// error rather than failing task completion.
	if _, err := s.db.ExecContext(ctx, `
		UPDATE job_keyspace_intervals
		SET status = 'completed'
		WHERE task_id = $1 AND status IN ('assigned', 'running')
	`, taskID); err != nil {
		debug.Warning("Failed to cascade interval->completed for task %s: %v", taskID, err)
	}

	// Step 11b: cascade scheduling_units.status -> completed when the
	// unit's non-failed/non-cancelled intervals fully cover its
	// base_keyspace. Each layer is its own "job" — once its keyspace is
	// fully covered, the unit transitions to 'completed' and drops out
	// of the scheduler's candidate set. Intervals don't overlap (no_overlap_per_unit
	// constraint), so SUM(range_end - range_start) >= base_keyspace
	// exactly when coverage is complete.
	if _, err := s.db.ExecContext(ctx, `
		UPDATE scheduling_units su
		SET status = 'completed', updated_at = NOW()
		WHERE su.id = (SELECT scheduling_unit_id FROM job_tasks WHERE id = $1)
		  AND su.status IN ('pending', 'running')
		  AND su.base_keyspace IS NOT NULL
		  AND (
			SELECT COALESCE(SUM(range_end - range_start), 0)
			FROM job_keyspace_intervals jki
			WHERE jki.scheduling_unit_id = su.id
			  AND jki.status NOT IN ('failed', 'cancelled')
		  ) >= su.base_keyspace
	`, taskID); err != nil {
		debug.Warning("Failed to cascade unit->completed for task %s: %v", taskID, err)
	}

	// Step 11n: cascade scheduling_units.status -> pending when the
	// unit has REMAINING work (incomplete coverage) AND no other tasks
	// are currently in flight for it. The dispatcher's idempotent
	// pending->running transition (Step 11e) flips it back to running
	// on the next successful dispatch. Without this, the unit would
	// stay 'running' forever after the last task fails/completes if no
	// agent picks it up — misleading UI status.
	//
	// Gated by:
	//   - unit currently 'running' (don't downgrade other states)
	//   - has gaps (coverage < base_keyspace)
	//   - no active tasks (assigned/running/processing) for this unit
	if _, err := s.db.ExecContext(ctx, `
		UPDATE scheduling_units su
		SET status = 'pending', updated_at = NOW()
		WHERE su.id = (SELECT scheduling_unit_id FROM job_tasks WHERE id = $1)
		  AND su.status = 'running'
		  AND su.base_keyspace IS NOT NULL
		  AND (
			SELECT COALESCE(SUM(range_end - range_start), 0)
			FROM job_keyspace_intervals jki
			WHERE jki.scheduling_unit_id = su.id
			  AND jki.status NOT IN ('failed', 'cancelled')
		  ) < su.base_keyspace
		  AND NOT EXISTS (
			SELECT 1 FROM job_tasks t
			WHERE t.scheduling_unit_id = su.id
			  AND t.status IN ('assigned', 'running', 'processing')
		  )
	`, taskID); err != nil {
		debug.Warning("Failed to cascade unit->pending for task %s: %v", taskID, err)
	}

	// Step 11n (cont.): mirror cascade for the increment layer.
	// If its corresponding unit just transitioned to 'pending', the
	// layer should follow. The increment_layer_id is on the task row.
	if _, err := s.db.ExecContext(ctx, `
		UPDATE job_increment_layers l
		SET status = 'pending', updated_at = NOW()
		FROM job_tasks t, scheduling_units su
		WHERE t.id = $1
		  AND t.increment_layer_id = l.id
		  AND su.id = t.scheduling_unit_id
		  AND l.status = 'running'
		  AND su.status = 'pending'
	`, taskID); err != nil {
		debug.Warning("Failed to cascade layer->pending for task %s: %v", taskID, err)
	}

	// Step 11n (cont.): mirror cascade for the parent job. Goes
	// pending only if NO tasks anywhere on this job are active AND
	// not every unit is already completed (which is the completion
	// path handled by JobProgressCalculationService.checkJobsForCompletion).
	//
	// Also accepts 'processing' as a starting state — checkJobProcessingStatus
	// can prematurely flip a v2 job to 'processing' if its v2-aware check
	// somehow fails. Without recovering from 'processing' here, the job
	// would stay stuck even after every task drained.
	if _, err := s.db.ExecContext(ctx, `
		UPDATE job_executions je
		SET status = 'pending', updated_at = NOW()
		WHERE je.id = (SELECT job_execution_id FROM job_tasks WHERE id = $1)
		  AND je.status IN ('running', 'processing')
		  AND NOT EXISTS (
			SELECT 1 FROM job_tasks t
			WHERE t.job_execution_id = je.id
			  AND t.status IN ('assigned', 'running', 'processing')
		  )
		  AND EXISTS (
			-- At least one unit is still incomplete; otherwise the
			-- completion check should mark the JOB completed, not pending.
			SELECT 1 FROM scheduling_units su
			WHERE su.parent_job_id = je.id AND su.status <> 'completed'
		  )
	`, taskID); err != nil {
		debug.Warning("Failed to cascade job->pending for task %s: %v", taskID, err)
	}

	// Self-heal the cached benchmark from this task's observed speed so a
	// pessimistic cold-start benchmark stops permanently under-sizing future
	// tasks for this (agent, hash_type, attack_mode). Non-fatal on error.
	if err := s.updateBenchmarkFromTaskCompletion(ctx, task); err != nil {
		debug.Warning("Benchmark EMA update from task %s failed: %v", taskID, err)
	}

	// If this task belongs to an increment layer, check if layer is complete
	if task.IncrementLayerID != nil {
		debug.Log("Task belongs to increment layer, checking completion status", map[string]interface{}{
			"task_id":  taskID,
			"layer_id": task.IncrementLayerID,
		})

		allLayerTasksComplete, err := s.jobTaskRepo.AreAllLayerTasksComplete(ctx, *task.IncrementLayerID)
		if err != nil {
			debug.Error("Failed to check if all layer tasks complete: %v", err)
		} else {
			debug.Log("Layer tasks completion check result", map[string]interface{}{
				"layer_id":     task.IncrementLayerID,
				"all_complete": allLayerTasksComplete,
			})

			if allLayerTasksComplete {
				// V2 layer-cascade (Step 11j): use coverage check, not
				// task-failure presence. A v2 task that fails has its
				// interval reverted to a gap by RecoverTaskByID; the gap
				// gets re-issued and a later task fills it. So a single
				// failed task does NOT mean the layer is unrecoverable —
				// what matters is whether the layer's intervals (non-failed,
				// non-cancelled) fully cover its base_keyspace.
				//
				// The OLD `HasFailedLayerTasks → mark layer failed` cascade
				// was v1-era logic (where a failed task was terminal). In v2
				// it incorrectly poisoned layers whose coverage was actually
				// complete via re-attempted tasks. A layer goes 'failed'
				// only via external policy (e.g., AttributeBenchmarkFailure
				// exhausting all eligible agents) — not from transient
				// per-task failures.
				layer, layerErr := s.jobIncrementLayerRepo.GetByID(ctx, *task.IncrementLayerID)
				if layerErr != nil {
					debug.Error("Failed to get layer for completion check: %v", layerErr)
				} else if layer.BaseKeyspace != nil && *layer.BaseKeyspace > 0 {
					var covered int64
					if cErr := s.db.QueryRowContext(ctx, `
						SELECT COALESCE(SUM(jki.range_end - jki.range_start), 0)
						FROM job_keyspace_intervals jki
						JOIN scheduling_units su ON su.id = jki.scheduling_unit_id
						WHERE su.parent_job_id = $1
						  AND su.layer_index = $2
						  AND jki.status NOT IN ('failed', 'cancelled')
					`, task.JobExecutionID, layer.LayerIndex).Scan(&covered); cErr != nil {
						debug.Error("Failed to compute layer coverage: %v", cErr)
					} else if covered < *layer.BaseKeyspace {
						// Gaps remain — leave layer 'running' so the scheduler
						// continues filling. The dispatcher's gap query
						// already excludes failed/cancelled intervals.
						debug.Log("Layer has uncovered range — staying running", map[string]interface{}{
							"layer_id":      *task.IncrementLayerID,
							"base_keyspace": *layer.BaseKeyspace,
							"covered":       covered,
							"remaining":     *layer.BaseKeyspace - covered,
						})
						return nil
					}
				}

				debug.Log("All layer tasks complete and keyspace covered, marking layer as completed", map[string]interface{}{
					"layer_id": task.IncrementLayerID,
				})

				// Mark layer as completed
				err = s.jobIncrementLayerRepo.UpdateStatus(ctx, *task.IncrementLayerID, models.JobIncrementLayerStatusCompleted)
				if err != nil {
					debug.Error("Failed to mark layer as completed: %v", err)
				} else {
					debug.Log("Layer marked as completed", map[string]interface{}{
						"layer_id": task.IncrementLayerID,
						"job_id":   task.JobExecutionID,
					})
				}
			}
		}
	} else {
		debug.Log("Task does not belong to increment layer", map[string]interface{}{
			"task_id": taskID,
		})
	}

	// Check if all tasks for this job are complete
	allTasksComplete, err := s.jobTaskRepo.AreAllTasksComplete(ctx, task.JobExecutionID)
	if err != nil {
		debug.Error("Failed to check if all tasks complete: %v", err)
		return nil
	}

	if allTasksComplete {
		// Get job to check current status
		job, err := s.jobExecRepo.GetByID(ctx, task.JobExecutionID)
		if err != nil {
			debug.Error("Failed to get job for completion check: %v", err)
			return nil
		}

		// Don't overwrite an already-terminal status.
		//
		// 'failed'/'cancelled' were always here, to preserve the status set
		// when a task fails. 'completed' is new, and it is load-bearing:
		// HashlistCompletionService.completeJob marks a fully-cracked job
		// 'completed' directly (via jobExecRepo.CompleteExecution) while its
		// triggering task is still draining crack batches. That task now
		// finishes its handshake normally instead of being reconciled away,
		// so it reaches this block with the job ALREADY completed — reliably,
		// not as a race.
		//
		// Falling through from there would call CompleteJobExecution, which
		// begins with HasFailedTasks (a COUNT(*) > 0 over 'failed' /
		// 'processing_error'). One older failed task on the job would
		// therefore flip a legitimately completed, fully-cracked job to
		// 'failed' and dispatch a "Job Failed" notification — a different
		// notification_type, so the dispatcher's source dedup does not
		// suppress it. Returning here also stops CompleteExecution (which has
		// no status guard of its own) from re-stamping completed_at and
		// inflating the reported job duration.
		if job.Status == models.JobExecutionStatusFailed ||
			job.Status == models.JobExecutionStatusCancelled ||
			job.Status == models.JobExecutionStatusCompleted {
			debug.Log("Job already in terminal state - skipping completion", map[string]interface{}{
				"job_id": task.JobExecutionID,
				"status": job.Status,
			})

			// Returning early must not swallow the job-completed notification.
			// dispatchJobCompletedNotification has exactly one caller —
			// CompleteJobExecution — and on the all-hashes-cracked path that call
			// is now unreachable: HashlistCompletionService.completeJob marks the
			// job completed directly and deliberately does not notify (it defers
			// to this service), and JobSchedulingService.ProcessJobCompletion
			// returns early once the job is 'completed'. So without this, a job
			// whose hashlist was fully cracked — the most important completion
			// event there is — would silently notify nobody.
			//
			// Safe to call here: NotificationDispatcher.Dispatch dedups on
			// (source_type='job', source_id, notification_type), so a job that
			// did reach CompleteJobExecution by some other route is not notified
			// twice.
			if job.Status == models.JobExecutionStatusCompleted {
				s.dispatchJobCompletedNotification(ctx, job)
			}

			// Still run cleanup for resources
			if err := s.CleanupJobResources(ctx, task.JobExecutionID); err != nil {
				debug.Error("Failed to cleanup job resources: %v", err)
			}
			return nil
		}

		// For increment jobs, check if more layers need processing before marking complete
		if job.IncrementMode != "" && job.IncrementMode != "off" {
			// Check if there are pending increment layers
			hasPendingLayers, err := s.jobIncrementLayerRepo.HasPendingLayers(ctx, task.JobExecutionID)
			if err != nil {
				debug.Error("Failed to check for pending increment layers: %v", err)
			} else if hasPendingLayers {
				debug.Log("Not completing job - pending increment layers exist", map[string]interface{}{
					"job_id": task.JobExecutionID,
				})
				return nil // Don't mark complete yet, more layers to process
			}
		}

		// Mark job as completed (only if not failed/cancelled and no pending layers)
		// Use CompleteJobExecution which checks for failed tasks and marks job as failed if any
		if err := s.CompleteJobExecution(ctx, task.JobExecutionID); err != nil {
			debug.Error("Failed to complete job execution: %v", err)
			// Don't fail the task completion, but log the error
		} else {
			debug.Log("Job completion processed", map[string]interface{}{
				"job_id": task.JobExecutionID,
			})
		}

		// Cleanup job-level resources
		if err := s.CleanupJobResources(ctx, task.JobExecutionID); err != nil {
			debug.Error("Failed to cleanup job resources: %v", err)
		}
	}

	return nil
}

// parseIntValueFromString safely parses an integer value with error handling
func parseIntValueFromString(value string) (int, error) {
	if value == "" {
		return 0, fmt.Errorf("empty value")
	}

	result := 0
	for _, char := range value {
		if char < '0' || char > '9' {
			return 0, fmt.Errorf("invalid integer: %s", value)
		}
		result = result*10 + int(char-'0')
	}
	return result, nil
}

// GetPreviousChunksActualKeyspace returns the cumulative actual keyspace size from all previous chunks
// This is used when creating new chunks to ensure correct starting positions
func (s *JobExecutionService) GetPreviousChunksActualKeyspace(ctx context.Context, jobExecutionID uuid.UUID, currentChunkNumber int) (models.BigInt, error) {
	return s.jobTaskRepo.GetPreviousChunksActualKeyspace(ctx, jobExecutionID, currentChunkNumber)
}

// GetAgentPreferredBinary returns the preferred binary version for an agent
// This is used for device detection and other agent-level operations that don't have a specific job context
func (s *JobExecutionService) GetAgentPreferredBinary(ctx context.Context, agentID int) (int64, error) {
	// Check agent-level override first
	agent, err := s.agentRepo.GetByID(ctx, agentID)
	if err != nil {
		return 0, fmt.Errorf("failed to get agent: %w", err)
	}

	// Resolve agent's binary version pattern to actual binary ID. Device
	// detection runs hashcat on the agent (there is no job here), so this is
	// the agent's HASHCAT pattern resolved against hashcat binaries only.
	binaryVersionID, err := s.resolveBinaryVersionPattern(ctx, models.BinaryTypeHashcat, agent.BinaryVersion)
	if err != nil {
		return 0, fmt.Errorf("failed to resolve agent binary version pattern %q: %w", agent.BinaryVersion, err)
	}

	debug.Log("Resolved agent binary version for device detection", map[string]interface{}{
		"agent_id":          agentID,
		"binary_pattern":    agent.BinaryVersion,
		"binary_version_id": binaryVersionID,
	})
	return binaryVersionID, nil
}

// DetermineBinaryForTask implements the binary selection logic using version patterns.
// It uses the version resolver to find a binary compatible with both agent and job patterns.
// Returns the binary version ID to use for a given agent and job execution.
//
// Resolution is scoped to the JOB'S engine: engine is the engine the caller
// already holds for the job (scheduler UnitInfo.Engine, or the loaded job
// execution); empty means hashcat. The binary type resolved is that engine,
// and the agent-side pattern is the agent's pattern FOR that engine
// (agents.binary_version for hashcat, agents.john_binary_version for John).
// The caller's engine is cross-checked against the job row so a stale or
// mismatched engine can never resolve a binary of the wrong type.
func (s *JobExecutionService) DetermineBinaryForTask(ctx context.Context, agentID int, jobExecutionID uuid.UUID, engine models.BinaryType) (int64, error) {
	engine = models.NormalizeEngine(engine)

	// Get agent info
	agent, err := s.agentRepo.GetByID(ctx, agentID)
	if err != nil {
		return 0, fmt.Errorf("failed to get agent: %w", err)
	}

	// Get job execution info
	jobExecution, err := s.jobExecRepo.GetByID(ctx, jobExecutionID)
	if err != nil {
		return 0, fmt.Errorf("failed to get job execution: %w", err)
	}

	if jobEngine := models.NormalizeEngine(jobExecution.Engine); jobEngine != engine {
		return 0, fmt.Errorf("engine mismatch for job %s: caller resolved %q but job engine is %q", jobExecutionID, engine, jobEngine)
	}

	var binaryType version.BinaryType
	var agentPattern string
	switch engine {
	case models.BinaryTypeHashcat:
		binaryType = version.BinaryTypeHashcat
		agentPattern = agent.BinaryVersion
	case models.BinaryTypeJohn:
		binaryType = version.BinaryTypeJohn
		agentPattern = agent.JohnBinaryVersion
	default:
		return 0, fmt.Errorf("invalid engine %q for job %s", engine, jobExecutionID)
	}

	// Parse agent and job patterns
	if agentPattern == "" {
		agentPattern = "default"
	}

	jobPattern := jobExecution.BinaryVersion
	if jobPattern == "" {
		jobPattern = "default"
	}

	// Create adapter and resolver
	adapter := &binaryStoreAdapter{manager: s.binaryManager}
	resolver := version.NewResolver(adapter)

	// Use the resolver to find a compatible binary of the job's engine
	binaryID, err := resolver.ResolveForTaskStr(ctx, binaryType, agentPattern, jobPattern)
	if err != nil {
		return 0, fmt.Errorf("no compatible %s binary for agent pattern %q and job pattern %q: %w", engine, agentPattern, jobPattern, err)
	}

	debug.Log("Resolved binary for task", map[string]interface{}{
		"agent_id":         agentID,
		"job_execution_id": jobExecutionID,
		"engine":           engine,
		"agent_pattern":    agentPattern,
		"job_pattern":      jobPattern,
		"binary_id":        binaryID,
	})

	return binaryID, nil
}

// updateBenchmarkFromTaskCompletion applies an exponential moving average to
// the cached agent benchmark speed using this task's observed hashrate. The
// purpose is self-healing: a cold-start benchmark that ran subpar should not
// permanently under-size future tasks for the same (agent, hash_type,
// attack_mode). Non-fatal on any error — this path must never block task
// completion.
//
// Guardrails:
//   - Task must have an assigned agent and a wall time >= 30s.
//   - We derive the observation from task.AverageSpeed when hashcat reported it;
//     otherwise compute base_span (effective_span × base/effective) / wall_time.
//   - Salted hash types are keyed on salt_count = hashlist.total_hashes (the
//     same key the dispatcher's lookupHashTypeAndSalt/readAgentSpeeds uses), so
//     the EMA updates the exact cache row a future dispatch will read. A salted
//     task without a hashcat-reported average speed is skipped (the derived
//     base-span fallback is wrong-unit for salts).
//   - Skip if observed speed is >10x or <0.1x of the cached speed — that
//     indicates a bug or a very short sample, not drift; the huge delta would
//     poison the cache.
func (s *JobExecutionService) updateBenchmarkFromTaskCompletion(
	ctx context.Context,
	task *models.JobTask,
) error {
	if task == nil || task.AgentID == nil {
		return nil
	}
	if task.StartedAt == nil || task.CompletedAt == nil {
		return nil
	}
	wallTime := task.CompletedAt.Sub(*task.StartedAt).Seconds()
	if wallTime < 30 {
		return nil
	}

	jobExec, err := s.GetJobExecutionByID(ctx, task.JobExecutionID)
	if err != nil || jobExec == nil {
		return fmt.Errorf("load job execution: %w", err)
	}

	// Skip salted hash types (see comment above).
	hashlist, err := s.hashlistRepo.GetByID(ctx, jobExec.HashlistID)
	if err != nil || hashlist == nil {
		return fmt.Errorf("load hashlist: %w", err)
	}
	hashType, err := s.hashTypeRepo.GetByID(ctx, hashlist.HashTypeID)
	if err != nil || hashType == nil {
		return fmt.Errorf("load hash_type: %w", err)
	}
	// agent_benchmarks is salt-aware: salted hash types are keyed on
	// salt_count = hashlist.total_hashes (the same key the dispatcher's
	// lookupHashTypeAndSalt/readAgentSpeeds uses), non-salted on NULL. Use that
	// key so the EMA lands on exactly the row a future dispatch will read.
	var saltCount *int
	if hashType.IsSalted && hashlist.TotalHashes > 0 {
		sc := hashlist.TotalHashes
		saltCount = &sc
	}

	// Prefer the task's hashcat-reported average speed (same effective-h/s unit
	// as agent_benchmarks.speed). The derived fallback converts the effective
	// span back to a base candidate rate (effective→base via the keyspace ratio),
	// which matches the cache semantics for rules but NOT for salts, so use it
	// only for non-salted types; a salted task with no reported average is
	// skipped rather than risk a wrong-unit write.
	var observedSpeed int64
	if task.AverageSpeed != nil && *task.AverageSpeed > 0 {
		observedSpeed = *task.AverageSpeed
	} else if !hashType.IsSalted {
		// Derive the agent's base candidate rate from this task's effective span.
		// base_span = effective_span × base_keyspace / effective_keyspace divides
		// out the rule multiplier, computed in big.Int (overflow/precision-safe)
		// rather than via a stored float ratio.
		effSpan := models.NewBigInt(task.KeyspaceEnd - task.KeyspaceStart)
		if task.EffectiveKeyspaceEnd != nil && task.EffectiveKeyspaceStart != nil {
			effSpan = task.EffectiveKeyspaceEnd.Sub(*task.EffectiveKeyspaceStart)
		}
		if !effSpan.IsPositive() {
			return nil
		}
		baseSpan := effSpan
		if jobExec.EffectiveKeyspace != nil && jobExec.EffectiveKeyspace.IsPositive() &&
			jobExec.BaseKeyspace != nil && *jobExec.BaseKeyspace > 0 {
			baseSpan = effSpan.MulInt64(*jobExec.BaseKeyspace).Div(*jobExec.EffectiveKeyspace)
		}
		observedSpeed = int64(float64(baseSpan.Int64()) / wallTime)
	} else {
		return nil
	}
	if observedSpeed <= 0 {
		return nil
	}

	scope, err := s.benchmarkRepo.GetTaskBenchmarkScope(ctx, task.ID)
	if err != nil {
		return fmt.Errorf("load task benchmark scope: %w", err)
	}
	return s.recordObservedSpeed(ctx, *task.AgentID, scope, jobExec.AttackMode, hashType.ID, saltCount, observedSpeed, "task_completion", task.ID)
}

// recordObservedSpeed applies a sanity-checked EMA of observedSpeed into the
// (agent, scope, attack_mode, hash_type, salt_count) benchmark row. Shared by
// the task-completion feedback and the chunk-overrun guard so a
// stale/optimistic benchmark self-heals toward the agent's real sustained
// speed. scope is the task's (GetTaskBenchmarkScope). Non-fatal.
func (s *JobExecutionService) recordObservedSpeed(
	ctx context.Context,
	agentID int,
	scope models.BenchmarkScope,
	attackMode models.AttackMode,
	hashTypeID int,
	saltCount *int,
	observedSpeed int64,
	source string,
	taskID uuid.UUID,
) error {
	if observedSpeed <= 0 {
		return nil
	}

	// Sanity-check against any current cached value to avoid EMA poisoning
	// from outlier observations.
	cached, err := s.benchmarkRepo.GetAgentBenchmark(ctx, agentID, scope, attackMode, hashTypeID, saltCount)
	if err != nil && err != repository.ErrNotFound {
		return fmt.Errorf("load existing benchmark: %w", err)
	}
	if cached != nil && cached.Speed > 0 {
		ratio := float64(observedSpeed) / float64(cached.Speed)
		if ratio > 10 || ratio < 0.1 {
			debug.Warning(
				"EMA skipped: observed speed %d is %.2fx cached %d (task %s, agent %d, hash_type %d, source %s) — outside sanity window",
				observedSpeed, ratio, cached.Speed, taskID, agentID, hashTypeID, source,
			)
			return nil
		}
	}

	alpha := s.benchmarkObservationAlpha(ctx)
	oldSpeed, newSpeed, err := s.benchmarkRepo.UpdateSpeedEMA(
		ctx, agentID, scope, attackMode, hashTypeID, saltCount, observedSpeed, alpha,
	)
	if err != nil {
		return fmt.Errorf("apply EMA: %w", err)
	}
	debug.Log("Benchmark EMA update", map[string]interface{}{
		"source":         source,
		"task_id":        taskID,
		"agent_id":       agentID,
		"hash_type":      hashTypeID,
		"attack_mode":    int(attackMode),
		"observed_speed": observedSpeed,
		"old_speed":      oldSpeed,
		"new_speed":      newSpeed,
		"alpha":          alpha,
	})
	return nil
}

// RecordRunningTaskObservedSpeed feeds a still-running task's measured speed
// back into the benchmark cache. Used by the chunk-overrun guard: when a task
// is stopped for exceeding its chunk-time budget, recording the agent's real
// (slower) speed means the re-dispatched remainder is sized to fit and does not
// immediately overrun again. Non-fatal — must never block the guard.
func (s *JobExecutionService) RecordRunningTaskObservedSpeed(ctx context.Context, task *models.JobTask) error {
	if task == nil || task.AgentID == nil {
		return nil
	}
	// The progress handler maintains job_tasks.benchmark_speed as a live EWMA of
	// the agent's reported hashrate; prefer it, then any computed average.
	var observed int64
	if task.BenchmarkSpeed != nil && *task.BenchmarkSpeed > 0 {
		observed = *task.BenchmarkSpeed
	} else if task.AverageSpeed != nil && *task.AverageSpeed > 0 {
		observed = *task.AverageSpeed
	}
	if observed <= 0 {
		return nil
	}

	jobExec, err := s.GetJobExecutionByID(ctx, task.JobExecutionID)
	if err != nil || jobExec == nil {
		return fmt.Errorf("load job execution: %w", err)
	}
	hashlist, err := s.hashlistRepo.GetByID(ctx, jobExec.HashlistID)
	if err != nil || hashlist == nil {
		return fmt.Errorf("load hashlist: %w", err)
	}
	hashType, err := s.hashTypeRepo.GetByID(ctx, hashlist.HashTypeID)
	if err != nil || hashType == nil {
		return fmt.Errorf("load hash_type: %w", err)
	}
	var saltCount *int
	if hashType.IsSalted && hashlist.TotalHashes > 0 {
		sc := hashlist.TotalHashes
		saltCount = &sc
	}
	scope, err := s.benchmarkRepo.GetTaskBenchmarkScope(ctx, task.ID)
	if err != nil {
		return fmt.Errorf("load task benchmark scope: %w", err)
	}
	return s.recordObservedSpeed(ctx, *task.AgentID, scope, jobExec.AttackMode, hashType.ID, saltCount, observed, "chunk_overrun", task.ID)
}

// benchmarkObservationAlpha returns the EMA weight for a single observation.
// Default 0.3 biases toward the existing cached value while allowing drift.
func (s *JobExecutionService) benchmarkObservationAlpha(ctx context.Context) float64 {
	const defaultAlpha = 0.3
	setting, err := s.systemSettingsRepo.GetSetting(ctx, "benchmark_observation_ema_alpha")
	if err != nil || setting == nil || setting.Value == nil {
		return defaultAlpha
	}
	if f, err := strconv.ParseFloat(*setting.Value, 64); err == nil && f > 0 && f <= 1 {
		return f
	}
	return defaultAlpha
}
