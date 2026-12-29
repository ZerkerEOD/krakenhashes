package models

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// AttackMode represents the Hashcat attack mode.
// Valid values: 0, 1, 3, 6, 7, 9.
type AttackMode int

const (
	AttackModeStraight           AttackMode = 0 // Straight
	AttackModeCombination        AttackMode = 1 // Combination
	AttackModeBruteForce         AttackMode = 3 // Brute-force
	AttackModeHybridWordlistMask AttackMode = 6 // Hybrid Wordlist + Mask
	AttackModeHybridMaskWordlist AttackMode = 7 // Hybrid Mask + Wordlist
	AttackModeAssociation        AttackMode = 9 // Association
)

// IDArray is a custom type for handling arrays of IDs stored as JSONB in PostgreSQL
type IDArray []string

// Value implements the driver.Valuer interface
func (a IDArray) Value() (driver.Value, error) {
	return json.Marshal(a)
}

// Scan implements the sql.Scanner interface
func (a *IDArray) Scan(value interface{}) error {
	if value == nil {
		*a = IDArray{}
		return nil
	}

	var bytes []byte
	switch v := value.(type) {
	case string:
		bytes = []byte(v)
	case []byte:
		bytes = v
	default:
		return fmt.Errorf("unsupported type for IDArray: %T", value)
	}

	return json.Unmarshal(bytes, a)
}

// CustomCharsets maps charset slot ("1"-"4") to its definition string (e.g., "?u?d").
// Used on PresetJob and JobExecution to store hashcat custom charset definitions.
// Stored as JSONB in PostgreSQL. Example: {"1": "?u?d", "3": "?s?l"}
type CustomCharsets map[string]string

// Value implements the driver.Valuer interface for JSONB serialization
func (c CustomCharsets) Value() (driver.Value, error) {
	if c == nil {
		return nil, nil
	}
	return json.Marshal(c)
}

// Scan implements the sql.Scanner interface for JSONB deserialization
func (c *CustomCharsets) Scan(value interface{}) error {
	if value == nil {
		*c = nil
		return nil
	}

	var bytes []byte
	switch v := value.(type) {
	case string:
		bytes = []byte(v)
	case []byte:
		bytes = v
	default:
		return fmt.Errorf("unsupported type for CustomCharsets: %T", value)
	}

	return json.Unmarshal(bytes, c)
}

// CharsetFileRef stores metadata about a file-based charset assigned to a job slot.
type CharsetFileRef struct {
	ID        string `json:"id"`         // Charset UUID
	FilePath  string `json:"file_path"`  // Relative path from data_dir (e.g., charsets/{uuid}.hcchr)
	MD5       string `json:"md5"`        // MD5 hash for agent sync verification
	ByteCount int    `json:"byte_count"` // Number of unique bytes (for keyspace calculation)
}

// CustomCharsetFiles maps charset slot ("1"-"4") to file charset references.
// Used alongside CustomCharsets to support binary .hcchr charset files.
// A slot appears in either CustomCharsets (inline) or CustomCharsetFiles (file), never both.
// Stored as JSONB in PostgreSQL.
type CustomCharsetFiles map[string]CharsetFileRef

// Value implements the driver.Valuer interface for JSONB serialization
func (f CustomCharsetFiles) Value() (driver.Value, error) {
	if f == nil {
		return nil, nil
	}
	return json.Marshal(f)
}

// Scan implements the sql.Scanner interface for JSONB deserialization
func (f *CustomCharsetFiles) Scan(value interface{}) error {
	if value == nil {
		*f = nil
		return nil
	}

	var bytes []byte
	switch v := value.(type) {
	case string:
		bytes = []byte(v)
	case []byte:
		bytes = v
	default:
		return fmt.Errorf("unsupported type for CustomCharsetFiles: %T", value)
	}

	return json.Unmarshal(bytes, f)
}

// PresetJob mirrors the preset_jobs table structure.
// It defines a pre-configured set of parameters for a cracking job.
type PresetJob struct {
	ID                        uuid.UUID          `json:"id" db:"id"`
	Name                      string             `json:"name" db:"name"`
	WordlistIDs               IDArray            `json:"wordlist_ids" db:"wordlist_ids"` // Stores numeric IDs as strings in JSONB
	RuleIDs                   IDArray            `json:"rule_ids" db:"rule_ids"`         // Stores numeric IDs as strings in JSONB
	AttackMode                AttackMode         `json:"attack_mode" db:"attack_mode"`
	HashType                  int                `json:"hash_type" db:"hash_type"` // Hashcat hash type number
	Priority                  int                `json:"priority" db:"priority"`
	ChunkSizeSeconds          int                `json:"chunk_size_seconds" db:"chunk_size_seconds"`
	StatusUpdatesEnabled      bool               `json:"status_updates_enabled" db:"status_updates_enabled"`
	AllowHighPriorityOverride bool               `json:"allow_high_priority_override" db:"allow_high_priority_override"`
	BinaryVersion             string             `json:"binary_version" db:"binary_version"`                       // Version pattern (e.g., "default", "7.x", "7.1.2")
	Mask                      string             `json:"mask,omitempty" db:"mask"`                                 // For mask-based attack modes
	CustomCharsets            CustomCharsets     `json:"custom_charsets,omitempty" db:"custom_charsets"`           // Inline charset definitions {"1": "?u?d", ...}
	CustomCharsetFiles        CustomCharsetFiles `json:"custom_charset_files,omitempty" db:"custom_charset_files"` // File-based charset references {"2": {id, file_path, ...}}
	HexCharset                bool               `json:"hex_charset" db:"hex_charset"`                             // True if inline charsets use hex encoding (auto-injects --hex-charset)
	AdditionalArgs            *string            `json:"additional_args,omitempty" db:"additional_args"`           // Additional hashcat arguments
	Keyspace                  *int64             `json:"keyspace,omitempty" db:"keyspace"`                         // Pre-calculated base keyspace from --keyspace
	EffectiveKeyspace         *BigInt            `json:"effective_keyspace,omitempty" db:"effective_keyspace"`     // Actual effective keyspace from --total-candidates (NUMERIC: base × rules × salts can exceed int64)
	IsAccurateKeyspace        bool               `json:"is_accurate_keyspace" db:"is_accurate_keyspace"`           // TRUE if effective_keyspace from --total-candidates
	MultiplicationFactor      int64              `json:"multiplication_factor" db:"multiplication_factor"`         // Rule multiplier (effective/base)
	MaxAgents                 int                `json:"max_agents" db:"max_agents"`                               // Max agents allowed (0 = unlimited)
	IncrementMode             string             `json:"increment_mode,omitempty" db:"increment_mode"`             // Mask increment mode: off, increment, increment_inverse
	IncrementMin              *int               `json:"increment_min,omitempty" db:"increment_min"`               // Starting mask length for increment mode
	IncrementMax              *int               `json:"increment_max,omitempty" db:"increment_max"`               // Maximum mask length for increment mode

	// CloudBurstEnabled opts jobs created from this preset into renting paid
	// GPU capacity. Off by default: nothing bursts to paid capacity by accident.
	CloudBurstEnabled bool `json:"cloud_burst_enabled" db:"cloud_burst_enabled"`
	// CloudAllowCommunityHosts opts them onto peer-operated hardware. Off by
	// default and independent of the above: a preset may legitimately burst to
	// SOC 2 capacity while never touching someone else's machine.
	CloudAllowCommunityHosts bool `json:"cloud_allow_community_hosts" db:"cloud_allow_community_hosts"`
	// CloudMaxInstances caps rented instances, SEPARATE from MaxAgents.
	// MaxAgents governs the shared on-prem pool (fleet fairness); a rented
	// instance is dedicated to this job and paid for by its client, so it must
	// not consume that budget. NULL derives the cap from remaining budget.
	CloudMaxInstances *int `json:"cloud_max_instances,omitempty" db:"cloud_max_instances"`

	// Engine is the cracking engine for jobs created from this preset (hashcat
	// or john). Empty in a request means hashcat.
	Engine BinaryType `json:"engine" db:"engine"`
	// EngineOptions holds engine-specific settings; always empty for hashcat.
	EngineOptions EngineOptions `json:"engine_options" db:"engine_options"`

	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`

	// Fields potentially populated by JOINs in specific queries
	BinaryVersionName string `json:"binary_version_name,omitempty" db:"binary_version_name"` // Example: Populated when listing

	// Transient field for custom job keyspace calculation (not persisted - association attacks are custom jobs only)
	AssociationWordlistID *string `json:"association_wordlist_id,omitempty"` // UUID string of association wordlist
}

// JobWorkflow mirrors the job_workflows table structure.
// It represents a named sequence of preset jobs.
type JobWorkflow struct {
	ID        uuid.UUID `json:"id" db:"id"`
	Name      string    `json:"name" db:"name"`
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`

	// LoopbackAllEligible is the workflow-level master loopback toggle (GH #64). When
	// true, every eligible step is looped back against the delta and the per-step
	// LoopbackEnabled flags are ignored.
	LoopbackAllEligible bool `json:"loopback_all_eligible" db:"loopback_all_eligible"`

	// CloudBurstEnabled opts every job created from this workflow into renting
	// paid GPU capacity, regardless of the individual presets' own flags.
	// Workflow-level only: a per-step cloud toggle would mean an instance is
	// rented, torn down, and rented again between steps, paying the boot and
	// file-sync cost each time.
	CloudBurstEnabled bool `json:"cloud_burst_enabled" db:"cloud_burst_enabled"`

	// Populated field holding the ordered steps. Only list endpoints that actually JOIN
	// the steps populate this; ListWorkflows leaves it nil and reports StepCount instead.
	Steps []JobWorkflowStep `json:"steps,omitempty"`

	// StepCount is the number of steps in the workflow, populated by ListWorkflows so
	// callers can show "N steps" without the steps themselves being fetched (GH #78).
	StepCount int `json:"step_count"`

	// StepEngines is the distinct set of cracking engines across the workflow's steps
	// (e.g. ["hashcat", "john"]), populated by ListWorkflows via a cheap aggregate so
	// the list UI can badge a workflow's engines WITHOUT loading its steps. Empty for a
	// stepless workflow; "hashcat"/absent for every pre-John workflow.
	StepEngines []string `json:"step_engines,omitempty"`
}

// JobWorkflowStep mirrors the job_workflow_steps table structure.
// It links a JobWorkflow to a PresetJob at a specific order.
type JobWorkflowStep struct {
	ID            int64     `json:"id" db:"id"` // Using int64 for BIGSERIAL
	JobWorkflowID uuid.UUID `json:"job_workflow_id" db:"job_workflow_id"`
	PresetJobID   uuid.UUID `json:"preset_job_id" db:"preset_job_id"`
	StepOrder     int       `json:"step_order" db:"step_order"`

	// LoopbackEnabled is the per-step loopback toggle (GH #64). Used only when the
	// workflow's LoopbackAllEligible master toggle is off. A step is only actually
	// looped back if its preset's attack is eligible (see IsMutatableAttack).
	LoopbackEnabled bool `json:"loopback_enabled" db:"loopback_enabled"`

	// Fields potentially populated by JOINs with preset_jobs.
	//
	// PresetJobAttackMode and PresetJobPriority deliberately carry no `omitempty`: 0 is a
	// meaningful value for both (AttackModeStraight, and the lowest priority), and
	// encoding/json drops zero ints, so omitempty erased the field from every
	// straight-mode step. The workflow editor keys per-step loopback eligibility off
	// preset_job_attack_mode, and straight+rules is the primary loopback-eligible attack,
	// so the per-step Loopback checkbox rendered permanently disabled once a saved
	// workflow was reloaded (GH #78).
	//
	// The string and IDArray fields below keep omitempty on purpose: for those, absent
	// and empty are semantically identical to every consumer, and emitting empty ID
	// arrays would newly render "0 rule(s)" chips in the workflow editor.
	PresetJobName          string     `json:"preset_job_name,omitempty" db:"preset_job_name"`
	PresetJobAttackMode    AttackMode `json:"preset_job_attack_mode" db:"preset_job_attack_mode"`
	PresetJobPriority      int        `json:"preset_job_priority" db:"preset_job_priority"`
	PresetJobBinaryVersion string     `json:"preset_job_binary_version,omitempty" db:"preset_job_binary_version"`
	PresetJobBinaryName    string     `json:"preset_job_binary_name,omitempty" db:"preset_job_binary_name"`
	PresetJobWordlistIDs   IDArray    `json:"preset_job_wordlist_ids,omitempty" db:"preset_job_wordlist_ids"`
	PresetJobRuleIDs       IDArray    `json:"preset_job_rule_ids,omitempty" db:"preset_job_rule_ids"`
	// PresetJobEngine is the step's preset's cracking engine ("hashcat" or
	// "john"), joined from preset_jobs, so the workflow UI can badge each step by
	// engine. Empty/"hashcat" for every existing step.
	PresetJobEngine string `json:"preset_job_engine,omitempty" db:"preset_job_engine"`
}

// PresetJobBasic represents minimal information about a preset job
// Used for dropdowns and selection interfaces
type PresetJobBasic struct {
	ID                        uuid.UUID  `json:"id" db:"id"`
	Name                      string     `json:"name" db:"name"`
	AllowHighPriorityOverride bool       `json:"allow_high_priority_override" db:"allow_high_priority_override"`
	AttackMode                AttackMode `json:"attack_mode" db:"attack_mode"` // For loopback eligibility (GH #64)
	RuleIDs                   IDArray    `json:"rule_ids" db:"rule_ids"`       // For loopback eligibility (GH #64)
}

// JobExecutionStatus represents the status of a job execution
type JobExecutionStatus string

const (
	// JobExecutionStatusPreparing is a pre-pending state for jobs whose inputs are
	// still being prepared (e.g. an ephemeral filtered wordlist is generating, GH #40).
	// The scheduler never dispatches a preparing job; it transitions to pending once
	// ready, or failed on error.
	JobExecutionStatusPreparing  JobExecutionStatus = "preparing"
	JobExecutionStatusPending    JobExecutionStatus = "pending"
	JobExecutionStatusRunning    JobExecutionStatus = "running"
	JobExecutionStatusPaused     JobExecutionStatus = "paused"
	JobExecutionStatusProcessing JobExecutionStatus = "processing" // Waiting for crack batches to be processed
	JobExecutionStatusCompleted  JobExecutionStatus = "completed"
	JobExecutionStatusFailed     JobExecutionStatus = "failed"
	JobExecutionStatusCancelled  JobExecutionStatus = "cancelled"
)

// JobExecution represents an actual running instance of a preset job
type JobExecution struct {
	ID                    uuid.UUID          `json:"id" db:"id"`
	PresetJobID           *uuid.UUID         `json:"preset_job_id" db:"preset_job_id"` // Nullable for custom jobs
	HashlistID            int64              `json:"hashlist_id" db:"hashlist_id"`
	AssociationWordlistID *uuid.UUID         `json:"association_wordlist_id,omitempty" db:"association_wordlist_id"` // For association attacks (-a 9)
	Status                JobExecutionStatus `json:"status" db:"status"`
	Priority              int                `json:"priority" db:"priority"`
	MaxAgents             int                `json:"max_agents" db:"max_agents"`
	// CloudBurstEnabled opts this job into renting paid GPU capacity.
	// CloudMaxInstances caps that separately from MaxAgents, which governs only
	// the shared on-prem pool — see the PresetJob fields for why they must not
	// share one budget.
	CloudBurstEnabled bool `json:"cloud_burst_enabled" db:"cloud_burst_enabled"`
	CloudMaxInstances *int `json:"cloud_max_instances,omitempty" db:"cloud_max_instances"`
	// CloudAllowCommunityHosts opts this job into PEER-OPERATED hardware
	// (Vast.ai, RunPod Community), where the machine's owner has root over the
	// container. Structurally the same decision as CloudBurstEnabled — nothing
	// bursts to paid capacity by accident — extended one step to "nothing lands
	// on someone else's machine by accident either".
	//
	// Without it the job simply does not see peer offers; it may still rent
	// secure capacity (AWS, RunPod Secure) from the client's allowlist.
	CloudAllowCommunityHosts bool       `json:"cloud_allow_community_hosts" db:"cloud_allow_community_hosts"`
	ProcessedKeyspace        BigInt     `json:"processed_keyspace" db:"processed_keyspace"`
	AttackMode               AttackMode `json:"attack_mode" db:"attack_mode"`
	CreatedBy                *uuid.UUID `json:"created_by" db:"created_by"`
	CreatedAt                time.Time  `json:"created_at" db:"created_at"`
	StartedAt                *time.Time `json:"started_at" db:"started_at"`
	CrackingCompletedAt      *time.Time `json:"cracking_completed_at" db:"cracking_completed_at"` // When all tasks finished hashcat work (job enters processing)
	CompletedAt              *time.Time `json:"completed_at" db:"completed_at"`
	UpdatedAt                time.Time  `json:"updated_at" db:"updated_at"`
	ErrorMessage             *string    `json:"error_message" db:"error_message"`
	InterruptedBy            *uuid.UUID `json:"interrupted_by" db:"interrupted_by"`
	ConsecutiveFailures      int        `json:"consecutive_failures" db:"consecutive_failures"` // Track consecutive task failures
	// AccumulatedRunSeconds is the cumulative time this job has spent in the
	// 'running' state across all segments. A DB trigger folds each segment in
	// when the job leaves running, so this survives running->pending->running
	// interrupt/resume cycles. Excludes paused/pending gaps and the processing
	// phase. The UI adds the live current segment on top while status=running.
	AccumulatedRunSeconds int64 `json:"accumulated_run_seconds" db:"accumulated_run_seconds"`
	// RunningSince marks the start of the CURRENT running segment (set on entry
	// to running, cleared on exit, NULL when not running). The UI adds
	// now-RunningSince to AccumulatedRunSeconds while running. StartedAt, by
	// contrast, is the immutable first start.
	RunningSince *time.Time `json:"running_since,omitempty" db:"running_since"`
	ArchivedAt   *time.Time `json:"archived_at,omitempty" db:"archived_at"`

	// Self-contained configuration fields (no need to look up preset)
	Name                      string             `json:"name" db:"name"`
	WordlistIDs               IDArray            `json:"wordlist_ids" db:"wordlist_ids"`
	RuleIDs                   IDArray            `json:"rule_ids" db:"rule_ids"`
	HashType                  int                `json:"hash_type" db:"hash_type"`
	ChunkSizeSeconds          int                `json:"chunk_size_seconds" db:"chunk_size_seconds"`
	StatusUpdatesEnabled      bool               `json:"status_updates_enabled" db:"status_updates_enabled"`
	AllowHighPriorityOverride bool               `json:"allow_high_priority_override" db:"allow_high_priority_override"`
	BinaryVersion             string             `json:"binary_version" db:"binary_version"` // Version pattern (e.g., "default", "7.x", "7.1.2")
	Mask                      string             `json:"mask,omitempty" db:"mask"`
	CustomCharsets            CustomCharsets     `json:"custom_charsets,omitempty" db:"custom_charsets"`           // Inline charset definitions {"1": "?u?d", ...}
	CustomCharsetFiles        CustomCharsetFiles `json:"custom_charset_files,omitempty" db:"custom_charset_files"` // File-based charset references {"2": {id, file_path, ...}}
	HexCharset                bool               `json:"hex_charset" db:"hex_charset"`                             // True if inline charsets use hex encoding (auto-injects --hex-charset)
	AdditionalArgs            *string            `json:"additional_args,omitempty" db:"additional_args"`
	IncrementMode             string             `json:"increment_mode,omitempty" db:"increment_mode"` // Mask increment mode: off, increment, increment_inverse
	IncrementMin              *int               `json:"increment_min,omitempty" db:"increment_min"`   // Starting mask length for increment mode
	IncrementMax              *int               `json:"increment_max,omitempty" db:"increment_max"`   // Maximum mask length for increment mode

	// Engine is the cracking engine for this job (hashcat or john), copied from
	// the preset for preset and workflow jobs. Only the full-row queries
	// (GetByID and the scheduler/self-contained config queries) populate it;
	// partial list queries leave it empty, which callers must treat as hashcat.
	Engine BinaryType `json:"engine" db:"engine"`
	// EngineOptions holds engine-specific settings; always empty for hashcat.
	EngineOptions EngineOptions `json:"engine_options" db:"engine_options"`

	// Enhanced chunking fields
	BaseKeyspace         *int64  `json:"base_keyspace" db:"base_keyspace"`                 // Wordlist-only keyspace
	EffectiveKeyspace    *BigInt `json:"effective_keyspace" db:"effective_keyspace"`       // Base × rules × salts (NUMERIC; can exceed int64). Single source of truth for keyspace math.
	MultiplicationFactor int64   `json:"multiplication_factor" db:"multiplication_factor"` // Display-only rounded multiplier = round(effective/base). Never read by correctness paths; derive real ratios from effective/base in big.Int.
	IsAccurateKeyspace   bool    `json:"is_accurate_keyspace" db:"is_accurate_keyspace"`   // TRUE if effective_keyspace from hashcat progress[1]

	// Progress tracking
	OverallProgressPercent float64    `json:"overall_progress_percent" db:"overall_progress_percent"` // Overall job progress (0-100)
	LastProgressUpdate     *time.Time `json:"last_progress_update" db:"last_progress_update"`         // Last time progress was updated
	DispatchedKeyspace     BigInt     `json:"dispatched_keyspace" db:"dispatched_keyspace"`           // Total keyspace dispatched to tasks (NUMERIC; effective units)

	// Email notification tracking
	CompletionEmailSent   bool       `json:"completion_email_sent" db:"completion_email_sent"`
	CompletionEmailSentAt *time.Time `json:"completion_email_sent_at" db:"completion_email_sent_at"`
	CompletionEmailError  *string    `json:"completion_email_error" db:"completion_email_error"`
}

// JobTaskStatus represents the status of a job task
type JobTaskStatus string

const (
	JobTaskStatusPending          JobTaskStatus = "pending"
	JobTaskStatusAssigned         JobTaskStatus = "assigned"
	JobTaskStatusReconnectPending JobTaskStatus = "reconnect_pending"
	JobTaskStatusRunning          JobTaskStatus = "running"
	JobTaskStatusProcessing       JobTaskStatus = "processing"       // Waiting for crack batches to be processed
	JobTaskStatusProcessingError  JobTaskStatus = "processing_error" // Crack count mismatch after retries exhausted
	JobTaskStatusCompleted        JobTaskStatus = "completed"
	JobTaskStatusFailed           JobTaskStatus = "failed"
	JobTaskStatusCancelled        JobTaskStatus = "cancelled"
)

// JobTask represents a chunk of work assigned to an agent
type JobTask struct {
	ID                         uuid.UUID     `json:"id" db:"id"`
	JobExecutionID             uuid.UUID     `json:"job_execution_id" db:"job_execution_id"`
	IncrementLayerID           *uuid.UUID    `json:"increment_layer_id" db:"increment_layer_id"` // References job_increment_layers if task belongs to a layer
	AgentID                    *int          `json:"agent_id" db:"agent_id"`
	BinaryVersionID            *int64        `json:"binary_version_id,omitempty" db:"binary_version_id"` // Resolved binary version ID at task creation
	Status                     JobTaskStatus `json:"status" db:"status"`
	Priority                   int           `json:"priority" db:"priority"`               // Task priority (inherited from job)
	AttackCmd                  *string       `json:"attack_cmd,omitempty" db:"attack_cmd"` // Full hashcat command for this task. Nullable: scheduler-v2 tasks don't carry one (the agent builds the command from the task_assignment payload). Legacy scheduler always populated this. Treat nil as "not set" — do NOT default to empty string at write time.
	KeyspaceStart              int64         `json:"keyspace_start" db:"keyspace_start"`
	KeyspaceEnd                int64         `json:"keyspace_end" db:"keyspace_end"`
	KeyspaceProcessed          int64         `json:"keyspace_processed" db:"keyspace_processed"`
	EffectiveKeyspaceStart     *BigInt       `json:"effective_keyspace_start" db:"effective_keyspace_start"`         // Effective-unit start of this task's range (base × multiplier; NUMERIC, can exceed int64)
	EffectiveKeyspaceEnd       *BigInt       `json:"effective_keyspace_end" db:"effective_keyspace_end"`             // Effective-unit end of this task's range (base × multiplier; NUMERIC, can exceed int64)
	EffectiveKeyspaceProcessed *BigInt       `json:"effective_keyspace_processed" db:"effective_keyspace_processed"` // Actual effective progress (NUMERIC)
	IsActualKeyspace           bool          `json:"is_actual_keyspace" db:"is_actual_keyspace"`                     // TRUE if effective ranges from hashcat progress[1]
	ChunkActualKeyspace        *BigInt       `json:"chunk_actual_keyspace" db:"chunk_actual_keyspace"`               // Actual keyspace SIZE for this chunk from hashcat progress[1] (NUMERIC)
	ProgressPercent            float64       `json:"progress_percent" db:"progress_percent"`                         // Task progress percentage (0-100)
	BenchmarkSpeed             *int64        `json:"benchmark_speed" db:"benchmark_speed"`                           // hashes per second (current/last reported)
	AverageSpeed               *int64        `json:"average_speed" db:"average_speed"`                               // time-weighted average hashes per second
	ChunkDuration              int           `json:"chunk_duration" db:"chunk_duration"`                             // seconds
	CreatedAt                  time.Time     `json:"created_at" db:"created_at"`
	AssignedAt                 *time.Time    `json:"assigned_at" db:"assigned_at"`
	StartedAt                  *time.Time    `json:"started_at" db:"started_at"`
	CrackingCompletedAt        *time.Time    `json:"cracking_completed_at" db:"cracking_completed_at"` // When hashcat finished for this task (enters processing)
	CompletedAt                *time.Time    `json:"completed_at" db:"completed_at"`
	UpdatedAt                  time.Time     `json:"updated_at" db:"updated_at"`
	LastCheckpoint             *time.Time    `json:"last_checkpoint" db:"last_checkpoint"`
	ErrorMessage               *string       `json:"error_message" db:"error_message"`
	FailureReason              *string       `json:"failure_reason,omitempty" db:"failure_reason"` // Populated by scheduler recovery/sweeper when a task is marked terminal; surfaced to the UI

	// Enhanced fields for detailed chunk tracking
	CrackCount              int    `json:"crack_count" db:"crack_count"`
	ExpectedCrackCount      int    `json:"expected_crack_count" db:"expected_crack_count"`           // Expected cracks from progress message
	ReceivedCrackCount      int    `json:"received_crack_count" db:"received_crack_count"`           // Cracks received via batches
	BatchesCompleteSignaled bool   `json:"batches_complete_signaled" db:"batches_complete_signaled"` // Agent signaled batches done
	DetailedStatus          string `json:"detailed_status" db:"detailed_status"`
	RetryCount              int    `json:"retry_count" db:"retry_count"`

	// Retransmit tracking for crack transmission resilience
	RetransmitCount  *int       `json:"retransmit_count" db:"retransmit_count"`
	LastRetransmitAt *time.Time `json:"last_retransmit_at" db:"last_retransmit_at"`

	IsKeyspaceSplit bool `json:"is_keyspace_split" db:"is_keyspace_split"` // Whether this task uses keyspace splitting (--skip/--limit)

	// Chunk tracking
	ChunkNumber *int `json:"chunk_number,omitempty" db:"chunk_number"` // Sequential chunk number within this job (1, 2, 3...). Nullable: scheduler-v2 tasks are interval-based, not sequence-numbered. Legacy scheduler set this for display/cascade. Treat nil as "not set" — most v2 callsites should check `if t.ChunkNumber != nil`.

	// Populated fields from JOINs
	AgentName *string `json:"agent_name,omitempty" db:"agent_name"`
}

// AgentBenchmark stores benchmark results for an agent
type AgentBenchmark struct {
	ID         uuid.UUID  `json:"id" db:"id"`
	AgentID    int        `json:"agent_id" db:"agent_id"`
	AttackMode AttackMode `json:"attack_mode" db:"attack_mode"`
	HashType   int        `json:"hash_type" db:"hash_type"`
	SaltCount  *int       `json:"salt_count" db:"salt_count"` // NULL for non-salted hash types
	Speed      int64      `json:"speed" db:"speed"`           // hashes per second
	CreatedAt  time.Time  `json:"created_at" db:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at" db:"updated_at"`
	// BenchmarkScope (engine, compute) is part of the cache key.
	BenchmarkScope
}

// MetricType represents the type of metric being tracked
type MetricType string

const (
	MetricTypeHashRate    MetricType = "hash_rate"
	MetricTypeUtilization MetricType = "utilization"
	MetricTypeTemperature MetricType = "temperature"
	MetricTypePowerUsage  MetricType = "power_usage"
)

// JobMetricType represents job-specific metric types
type JobMetricType string

const (
	JobMetricTypeHashRate        JobMetricType = "hash_rate"
	JobMetricTypeProgressPercent JobMetricType = "progress_percentage"
	JobMetricTypeCracksFound     JobMetricType = "cracks_found"
)

// AggregationLevel represents the level of metric aggregation
type AggregationLevel string

const (
	AggregationLevelRealtime AggregationLevel = "realtime"
	AggregationLevelDaily    AggregationLevel = "daily"
	AggregationLevelWeekly   AggregationLevel = "weekly"
)

// AgentPerformanceMetric stores performance metrics for agents
type AgentPerformanceMetric struct {
	ID               uuid.UUID        `json:"id" db:"id"`
	AgentID          int              `json:"agent_id" db:"agent_id"`
	MetricType       MetricType       `json:"metric_type" db:"metric_type"`
	Value            float64          `json:"value" db:"value"`
	Timestamp        time.Time        `json:"timestamp" db:"timestamp"`
	AggregationLevel AggregationLevel `json:"aggregation_level" db:"aggregation_level"`
	PeriodStart      *time.Time       `json:"period_start" db:"period_start"`
	PeriodEnd        *time.Time       `json:"period_end" db:"period_end"`

	// Device tracking fields
	DeviceID   *int       `json:"device_id" db:"device_id"`     // Device ID from hashcat
	DeviceName *string    `json:"device_name" db:"device_name"` // Human-readable device name
	TaskID     *uuid.UUID `json:"task_id" db:"task_id"`         // Link to job task
	AttackMode *int       `json:"attack_mode" db:"attack_mode"` // Hashcat attack mode
}

// JobPerformanceMetric stores performance metrics for job executions
type JobPerformanceMetric struct {
	ID               uuid.UUID        `json:"id" db:"id"`
	JobExecutionID   uuid.UUID        `json:"job_execution_id" db:"job_execution_id"`
	MetricType       JobMetricType    `json:"metric_type" db:"metric_type"`
	Value            float64          `json:"value" db:"value"`
	Timestamp        time.Time        `json:"timestamp" db:"timestamp"`
	AggregationLevel AggregationLevel `json:"aggregation_level" db:"aggregation_level"`
	PeriodStart      *time.Time       `json:"period_start" db:"period_start"`
	PeriodEnd        *time.Time       `json:"period_end" db:"period_end"`
}

// AgentBenchmarkHistory stores historical benchmark records (append-only)
type AgentBenchmarkHistory struct {
	ID           uuid.UUID  `json:"id" db:"id"`
	AgentID      int        `json:"agent_id" db:"agent_id"`
	AttackMode   AttackMode `json:"attack_mode" db:"attack_mode"`
	HashType     int        `json:"hash_type" db:"hash_type"`
	SaltCount    *int       `json:"salt_count" db:"salt_count"`
	Speed        int64      `json:"speed" db:"speed"`
	Success      bool       `json:"success" db:"success"`
	ErrorMessage *string    `json:"error_message" db:"error_message"`
	RecordedAt   time.Time  `json:"recorded_at" db:"recorded_at"`
	Source       string     `json:"source" db:"source"` // "speedtest" or "observed_task"
	// BenchmarkScope (engine, compute) the sample was recorded under.
	BenchmarkScope
}

// BenchmarkHistorySource values for AgentBenchmarkHistory.Source.
const (
	BenchmarkHistorySourceSpeedtest    = "speedtest"
	BenchmarkHistorySourceObservedTask = "observed_task"
)

// BenchmarkFailureAttempt tracks repeated benchmark failures for a
// (agent, job_execution, attack_mode, hash_type) combination. Used by the
// scheduler to decide when to blocklist an agent for a job.
type BenchmarkFailureAttempt struct {
	ID             uuid.UUID  `json:"id" db:"id"`
	AgentID        int        `json:"agent_id" db:"agent_id"`
	JobExecutionID uuid.UUID  `json:"job_execution_id" db:"job_execution_id"`
	AttackMode     AttackMode `json:"attack_mode" db:"attack_mode"`
	HashType       int        `json:"hash_type" db:"hash_type"`
	FailureCount   int        `json:"failure_count" db:"failure_count"`
	FirstFailureAt time.Time  `json:"first_failure_at" db:"first_failure_at"`
	LastFailureAt  time.Time  `json:"last_failure_at" db:"last_failure_at"`
	LastError      *string    `json:"last_error" db:"last_error"`
}

// AgentBenchmarkBlocklist prevents the scheduler from selecting an agent for
// a (hash_type, attack_mode) combination until `expires_at` elapses or an
// operator clears the entry via the /jobs/{id} UI. If JobExecutionID is nil
// the entry applies to every job with the same (hash_type, attack_mode).
type AgentBenchmarkBlocklist struct {
	ID             uuid.UUID  `json:"id" db:"id"`
	AgentID        int        `json:"agent_id" db:"agent_id"`
	JobExecutionID *uuid.UUID `json:"job_execution_id" db:"job_execution_id"`
	AttackMode     AttackMode `json:"attack_mode" db:"attack_mode"`
	HashType       int        `json:"hash_type" db:"hash_type"`
	Reason         string     `json:"reason" db:"reason"`
	ExpiresAt      time.Time  `json:"expires_at" db:"expires_at"`
	CreatedAt      time.Time  `json:"created_at" db:"created_at"`
	ClearedAt      *time.Time `json:"cleared_at" db:"cleared_at"`
	ClearedBy      *uuid.UUID `json:"cleared_by" db:"cleared_by"`
	// BenchmarkScope (engine, compute) the entry blocks.
	BenchmarkScope

	// Populated by JOINs for the /jobs/{id} panel.
	AgentName    *string `json:"agent_name,omitempty" db:"agent_name"`
	FailureCount *int    `json:"failure_count,omitempty" db:"failure_count"`
	LastError    *string `json:"last_error,omitempty" db:"last_error"`
}

// AgentHashlist tracks hashlist distribution to agents
type AgentHashlist struct {
	ID           uuid.UUID `json:"id" db:"id"`
	AgentID      int       `json:"agent_id" db:"agent_id"`
	HashlistID   int64     `json:"hashlist_id" db:"hashlist_id"`
	FilePath     string    `json:"file_path" db:"file_path"`
	DownloadedAt time.Time `json:"downloaded_at" db:"downloaded_at"`
	LastUsedAt   time.Time `json:"last_used_at" db:"last_used_at"`
	FileHash     *string   `json:"file_hash" db:"file_hash"` // MD5 hash for verification
}

// JobTaskAssignment contains the information sent to an agent to execute a task
type JobTaskAssignment struct {
	TaskID         uuid.UUID  `json:"task_id"`
	JobExecutionID uuid.UUID  `json:"job_execution_id"`
	HashlistID     int64      `json:"hashlist_id"`
	HashlistPath   string     `json:"hashlist_path"` // Path where agent should download hashlist
	AttackMode     AttackMode `json:"attack_mode"`
	HashType       int        `json:"hash_type"`
	KeyspaceStart  int64      `json:"keyspace_start"`
	KeyspaceEnd    int64      `json:"keyspace_end"`
	WordlistPaths  []string   `json:"wordlist_paths"`           // Local paths on agent
	RulePaths      []string   `json:"rule_paths"`               // Local paths on agent
	Mask           string     `json:"mask,omitempty"`           // For mask-based attacks
	BinaryPath     string     `json:"binary_path"`              // Hashcat binary to use
	ChunkDuration  int        `json:"chunk_duration"`           // Expected duration in seconds
	ReportInterval int        `json:"report_interval"`          // Progress reporting interval
	OutputFormat   string     `json:"output_format"`            // Hashcat output format
	IncrementMode  string     `json:"increment_mode,omitempty"` // Mask increment mode: off, increment, increment_inverse
	IncrementMin   *int       `json:"increment_min,omitempty"`  // Starting mask length for increment mode
	IncrementMax   *int       `json:"increment_max,omitempty"`  // Maximum mask length for increment mode

	// Association attack fields (-a 9)
	AssociationWordlistID   *uuid.UUID `json:"association_wordlist_id,omitempty"`   // UUID of association wordlist
	AssociationWordlistPath string     `json:"association_wordlist_path,omitempty"` // Path to association wordlist on agent
	OriginalHashlistPath    string     `json:"original_hashlist_path,omitempty"`    // Path to original hashlist file (for -a 9)
}

// DeviceMetric represents metrics for a single device
type DeviceMetric struct {
	DeviceID   int     `json:"device_id"`   // Device ID from hashcat
	DeviceName string  `json:"device_name"` // Human-readable device name
	Speed      int64   `json:"speed"`       // Hash rate for this device (H/s)
	Temp       float64 `json:"temp"`        // Temperature in Celsius
	Util       float64 `json:"util"`        // Utilization percentage (0-100)
	FanSpeed   float64 `json:"fan_speed"`   // Fan speed percentage (0-100)
}

// JobProgress represents a progress update from an agent
type JobProgress struct {
	TaskID                 uuid.UUID      `json:"task_id"`
	KeyspaceProcessed      int64          `json:"keyspace_processed"`                 // Restore point (position in wordlist)
	EffectiveProgress      int64          `json:"effective_progress"`                 // Actual effective progress (words × rules processed)
	ProgressPercent        float64        `json:"progress_percent"`                   // Actual progress percentage (0-100)
	TotalEffectiveKeyspace *BigInt        `json:"total_effective_keyspace,omitempty"` // hashcat progress[1] for this chunk, sent on EVERY update where it is > 0 (NUMERIC; UnmarshalJSON accepts agent's number)
	IsFirstUpdate          bool           `json:"is_first_update"`                    // Flag indicating this is the first progress update
	HashRate               int64          `json:"hash_rate"`                          // Current hashes per second
	Temperature            *float64       `json:"temperature"`                        // GPU temperature (deprecated, use DeviceMetrics)
	Utilization            *float64       `json:"utilization"`                        // GPU utilization percentage (deprecated, use DeviceMetrics)
	TimeRemaining          *int           `json:"time_remaining"`                     // Estimated seconds remaining
	CrackedCount           int            `json:"cracked_count"`                      // Number of hashes cracked in this update
	CrackedHashes          []CrackedHash  `json:"cracked_hashes"`                     // Detailed crack information
	Status                 string         `json:"status,omitempty"`                   // Task status (running, completed, failed)
	ErrorMessage           string         `json:"error_message,omitempty"`            // Error message if status is failed
	DeviceMetrics          []DeviceMetric `json:"device_metrics,omitempty"`           // Per-device metrics
	AllHashesCracked       bool           `json:"all_hashes_cracked,omitempty"`       // Flag indicating all hashes in hashlist were cracked (exit code 6)
}

// CrackBatch represents crack-only message from agent (asynchronous, dual-channel)
type CrackBatch struct {
	TaskID        uuid.UUID     `json:"task_id"`
	CrackedHashes []CrackedHash `json:"cracked_hashes"`
	IsRetransmit  bool          `json:"is_retransmit,omitempty"` // Marks this as a retransmission for deduplication
}

// CrackBatchesComplete signals that agent has finished sending all crack batches for a task
type CrackBatchesComplete struct {
	TaskID       uuid.UUID `json:"task_id"`
	IsRetransmit bool      `json:"is_retransmit,omitempty"` // True if this is from a retransmission
	// TotalCracks is the agent's authoritative count of cracks it drained and sent
	// for this task. The backend records it as expected_crack_count so the
	// completion gate (received >= expected) holds the task in 'processing' until
	// every batch is ingested. Older agents omit it (0) and fall back to the
	// progress-message path.
	TotalCracks int `json:"total_cracks,omitempty"`
}

// CrackedHash represents a cracked hash with all available information
type CrackedHash struct {
	Hash     string `json:"hash"`      // The original hash
	Salt     string `json:"salt"`      // Salt (if applicable)
	Plain    string `json:"plain"`     // Plain text password
	HexPlain string `json:"hex_plain"` // Hex representation of plain
	CrackPos string `json:"crack_pos"` // Position in keyspace where found
	FullLine string `json:"full_line"` // Full output line for reference
}

// BenchmarkRequest represents a request to test speed for a specific job configuration
// Now enhanced to include full job configuration for real-world speed testing
type BenchmarkRequest struct {
	RequestID       string     `json:"request_id"`
	TaskID          uuid.UUID  `json:"task_id"`
	HashlistID      int64      `json:"hashlist_id"`
	HashlistPath    string     `json:"hashlist_path"`
	AttackMode      AttackMode `json:"attack_mode"`
	HashType        int        `json:"hash_type"`
	WordlistPaths   []string   `json:"wordlist_paths"`
	RulePaths       []string   `json:"rule_paths"`
	Mask            string     `json:"mask,omitempty"`
	BinaryPath      string     `json:"binary_path"`
	TestDuration    int        `json:"test_duration"`    // How long to run test (seconds)
	TimeoutDuration int        `json:"timeout_duration"` // Maximum time to wait for speedtest (seconds)
}

// BenchmarkResult represents the result of a speed test
type BenchmarkResult struct {
	RequestID    string        `json:"request_id"`
	TaskID       uuid.UUID     `json:"task_id"`
	TotalSpeed   int64         `json:"total_speed"` // Total H/s across all devices
	DeviceSpeeds []DeviceSpeed `json:"device_speeds"`
	Success      bool          `json:"success"`
	ErrorMessage string        `json:"error_message,omitempty"`
}

// DeviceSpeed represents speed for a single device
type DeviceSpeed struct {
	DeviceID   int    `json:"device_id"`
	DeviceName string `json:"device_name"`
	Speed      int64  `json:"speed"` // H/s for this device
}

// JobExecutionWithWork extends JobExecution with work status information
type JobExecutionWithWork struct {
	JobExecution
	ActiveAgents int `db:"active_agents" json:"active_agents"`
	PendingWork  int `db:"pending_work" json:"pending_work"`
}

// JobIncrementLayerStatus represents the status of an increment layer
// Uses same statuses as JobExecutionStatus since layers are jobs in their own right
type JobIncrementLayerStatus string

const (
	JobIncrementLayerStatusPending   JobIncrementLayerStatus = "pending"
	JobIncrementLayerStatusRunning   JobIncrementLayerStatus = "running"
	JobIncrementLayerStatusPaused    JobIncrementLayerStatus = "paused"
	JobIncrementLayerStatusCompleted JobIncrementLayerStatus = "completed"
	JobIncrementLayerStatusFailed    JobIncrementLayerStatus = "failed"
	JobIncrementLayerStatusCancelled JobIncrementLayerStatus = "cancelled"
)

// JobIncrementLayer represents a sub-layer for increment mode jobs
// Each layer corresponds to one mask length (e.g., ?l?l for length 2)
type JobIncrementLayer struct {
	ID             uuid.UUID               `json:"id" db:"id"`
	JobExecutionID uuid.UUID               `json:"job_execution_id" db:"job_execution_id"`
	LayerIndex     int                     `json:"layer_index" db:"layer_index"` // Ordering based on increment mode
	Mask           string                  `json:"mask" db:"mask"`               // Specific mask for this layer
	Status         JobIncrementLayerStatus `json:"status" db:"status"`

	// Keyspace tracking
	BaseKeyspace       *int64  `json:"base_keyspace" db:"base_keyspace"`               // From --keyspace command
	EffectiveKeyspace  *BigInt `json:"effective_keyspace" db:"effective_keyspace"`     // From benchmark progress[1] (NUMERIC; can exceed int64)
	ProcessedKeyspace  BigInt  `json:"processed_keyspace" db:"processed_keyspace"`     // Sum from tasks (NUMERIC)
	DispatchedKeyspace BigInt  `json:"dispatched_keyspace" db:"dispatched_keyspace"`   // Total keyspace dispatched (NUMERIC)
	IsAccurateKeyspace bool    `json:"is_accurate_keyspace" db:"is_accurate_keyspace"` // TRUE after benchmark

	// ProcessedBaseKeyspace is an in-memory, per-calculation aggregate of BASE-unit
	// keyspace processed across this layer's tasks. It is NOT persisted (db:"-") — it
	// exists so calculateIncrementJobProgress can compute a base-driven, structurally
	// <=100% progress percentage that matches the regular (non-increment) job path.
	ProcessedBaseKeyspace int64 `json:"-" db:"-"`

	// Progress tracking
	OverallProgressPercent float64    `json:"overall_progress_percent" db:"overall_progress_percent"`
	LastProgressUpdate     *time.Time `json:"last_progress_update" db:"last_progress_update"`

	// Timing
	CreatedAt   time.Time  `json:"created_at" db:"created_at"`
	StartedAt   *time.Time `json:"started_at" db:"started_at"`
	CompletedAt *time.Time `json:"completed_at" db:"completed_at"`
	UpdatedAt   time.Time  `json:"updated_at" db:"updated_at"`

	// Error handling
	ErrorMessage *string `json:"error_message" db:"error_message"`
}

// JobIncrementLayerWithStats extends JobIncrementLayer with aggregated statistics
type JobIncrementLayerWithStats struct {
	JobIncrementLayer
	TotalTasks     int `db:"total_tasks" json:"total_tasks"`         // Total tasks created for this layer
	RunningTasks   int `db:"running_tasks" json:"running_tasks"`     // Tasks currently running/assigned/processing
	CompletedTasks int `db:"completed_tasks" json:"completed_tasks"` // Tasks that completed successfully
	FailedTasks    int `db:"failed_tasks" json:"failed_tasks"`       // Tasks that failed
	CrackCount     int `db:"crack_count" json:"crack_count"`         // Total cracks from this layer's tasks
}

// PresetIncrementLayer represents a pre-calculated increment layer for a preset job.
// These layers are calculated when a preset job with increment mode is created,
// and copied to job_increment_layers when a job is created from the preset.
type PresetIncrementLayer struct {
	ID          uuid.UUID `json:"id" db:"id"`
	PresetJobID uuid.UUID `json:"preset_job_id" db:"preset_job_id"`
	LayerIndex  int       `json:"layer_index" db:"layer_index"` // Ordering based on increment mode
	Mask        string    `json:"mask" db:"mask"`               // Specific mask for this layer

	// Keyspace tracking (pre-calculated at preset creation time)
	BaseKeyspace       *int64  `json:"base_keyspace,omitempty" db:"base_keyspace"`           // From --keyspace command
	EffectiveKeyspace  *BigInt `json:"effective_keyspace,omitempty" db:"effective_keyspace"` // Total candidate count (NUMERIC; can exceed int64)
	IsAccurateKeyspace bool    `json:"is_accurate_keyspace" db:"is_accurate_keyspace"`       // TRUE if effective_keyspace was set from hashcat --total-candidates, FALSE if from the mask-math fallback estimator

	// Timing
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}
