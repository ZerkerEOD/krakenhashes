package websocket

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/services"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/google/uuid"
)

// JobHandler interface for handling job-related WebSocket messages
type JobHandler interface {
	ProcessJobProgress(ctx context.Context, agentID int, payload json.RawMessage) error
	ProcessCrackBatch(ctx context.Context, agentID int, payload json.RawMessage) error
	ProcessCrackBatchesComplete(ctx context.Context, agentID int, payload json.RawMessage) error
	ProcessBenchmarkResult(ctx context.Context, agentID int, payload json.RawMessage) error
	ProcessPendingOutfiles(ctx context.Context, agentID int, payload json.RawMessage) error
	ProcessOutfileDeleteRejected(ctx context.Context, agentID int, payload json.RawMessage) error
	RecoverTask(ctx context.Context, taskID string, agentID int, keyspaceProcessed int64) error
	HandleAgentReconnectionWithNoTask(ctx context.Context, agentID int) (int, error)
	GetTask(ctx context.Context, taskID string) (*models.JobTask, error)
	ClearStoppedTaskAgent(ctx context.Context, taskID uuid.UUID, agentID int) error
}

// MessageType represents the type of WebSocket message
type MessageType string

const (
	// Agent -> Server messages
	TypeHeartbeat               MessageType = "heartbeat"
	TypeTaskStatus              MessageType = "task_status"
	TypeJobProgress             MessageType = "job_progress"
	TypeJobStatus               MessageType = "job_status"             // Status-only (synchronous)
	TypeCrackBatch              MessageType = "crack_batch"            // Cracks-only (asynchronous)
	TypeCrackBatchesComplete    MessageType = "crack_batches_complete" // Signal that all crack batches sent
	TypeBenchmarkResult         MessageType = "benchmark_result"
	TypeAgentStatus             MessageType = "agent_status"
	TypeErrorReport             MessageType = "error_report"
	TypeHardwareInfo            MessageType = "hardware_info"
	TypeSyncResponse            MessageType = "file_sync_response"
	TypeSyncStatus              MessageType = "file_sync_status"
	TypeHashcatOutput           MessageType = "hashcat_output"
	TypeDeviceDetection         MessageType = "device_detection"
	TypePhysicalDeviceDetection MessageType = "physical_device_detection"
	TypeDeviceUpdate            MessageType = "device_update"
	TypeBufferedMessages        MessageType = "buffered_messages"
	TypeCurrentTaskStatus       MessageType = "current_task_status"
	TypeAgentShutdown           MessageType = "agent_shutdown"
	TypePendingOutfiles         MessageType = "pending_outfiles"         // Agent reports tasks with unacknowledged outfiles
	TypeOutfileDeleteRejected   MessageType = "outfile_delete_rejected"  // Agent rejects outfile deletion (line count mismatch)
	TypeTaskStopAck             MessageType = "task_stop_ack"            // Agent acknowledges stop command (GH Issue #12)
	TypeStateSyncResponse       MessageType = "state_sync_response"      // Agent responds with state sync (GH Issue #12)
	TypeAgentOrphanReport       MessageType = "agent_orphan_report"      // Agent audits an "Already an instance" hashcat collision (Slice C)
	TypeTaskAssignmentRejected  MessageType = "task_assignment_rejected" // Agent refused an inbound task_assignment (e.g., shutdown in progress)
	TypeTaskLoading             MessageType = "task_loading"             // Agent is preparing a task (downloading/verifying files, benchmarking) before first progress — bumps last_activity_at

	// Server -> Agent messages
	TypeTaskAssignment         MessageType = "task_assignment"
	TypeJobStop                MessageType = "job_stop"
	TypeBenchmarkRequest       MessageType = "benchmark_request"
	TypeAgentCommand           MessageType = "agent_command"
	TypeConfigUpdate           MessageType = "config_update"
	TypeSyncRequest            MessageType = "file_sync_request"
	TypeSyncCommand            MessageType = "file_sync_command"
	TypeForceCleanup           MessageType = "force_cleanup"
	TypeBufferAck              MessageType = "buffer_ack"
	TypeRequestCrackRetransmit MessageType = "request_crack_retransmit" // Backend requests full outfile retransmission
	TypeOutfileDeleteApproved  MessageType = "outfile_delete_approved"  // Backend confirms safe to delete outfile
	TypeTaskCompleteAck        MessageType = "task_complete_ack"        // Backend acknowledges task completion (GH Issue #12)
	TypeStateSyncRequest       MessageType = "state_sync_request"       // Backend requests agent state sync (GH Issue #12)
	TypeAgentUpdateCommand     MessageType = "agent_update_command"     // Backend instructs an agent (via its launcher) to self-update

	// Download progress messages
	TypeDownloadProgress MessageType = "download_progress"
	TypeDownloadComplete MessageType = "download_complete"
	TypeDownloadFailed   MessageType = "download_failed"

	// Sync status messages
	TypeSyncStarted   MessageType = "sync_started"
	TypeSyncCompleted MessageType = "sync_completed"
	TypeSyncFailed    MessageType = "sync_failed"
	TypeSyncProgress  MessageType = "sync_progress"

	// Diagnostics message types (GH Issue #23)
	TypeDebugStatusReport MessageType = "debug_status_report" // Agent reports debug status
	TypeDebugToggle       MessageType = "debug_toggle"        // Server requests debug toggle
	TypeDebugToggleAck    MessageType = "debug_toggle_ack"    // Agent acknowledges debug toggle
	TypeLogRequest        MessageType = "log_request"         // Server requests agent logs
	TypeLogData           MessageType = "log_data"            // Agent sends log data
	TypeLogStatusRequest  MessageType = "log_status_request"  // Server requests log status
	TypeLogStatusResponse MessageType = "log_status_response" // Agent responds with log status
	TypeLogPurge          MessageType = "log_purge"           // Server requests log purge
	TypeLogPurgeAck       MessageType = "log_purge_ack"       // Agent acknowledges log purge

	// Certificate refresh.
	//
	// Sent after a CA rotation so connected agents re-pull ca.crt and their
	// client certificate immediately, instead of discovering the change the next
	// time a handshake fails.
	//
	// Deliberately NOT used for a server-leaf reissue: an agent affected by a
	// missing address has no WebSocket by definition, so this channel cannot
	// reach it. Those agents recover through their normal reconnect loop, which
	// picks up the hot-swapped certificate on the next dial.
	TypeCertRefresh    MessageType = "cert_refresh"     // Server asks the agent to refresh its certificates
	TypeCertRefreshAck MessageType = "cert_refresh_ack" // Agent acknowledges the refresh
)

// Client represents a connected agent
type Client struct {
	LastSeen time.Time
}

// Message represents a WebSocket message
type Message struct {
	Type         MessageType      `json:"type"`
	Payload      json.RawMessage  `json:"payload"`
	HardwareInfo *models.Hardware `json:"hardware_info,omitempty"`
	OSInfo       json.RawMessage  `json:"os_info,omitempty"`
}

// HeartbeatPayload represents a heartbeat message from agent
type HeartbeatPayload struct {
	AgentID     int     `json:"agent_id"`
	LoadAverage float64 `json:"load_average"`
	MemoryUsage float64 `json:"memory_usage"`
	DiskUsage   float64 `json:"disk_usage"`
}

// TaskStatusPayload represents task status update from agent
type TaskStatusPayload struct {
	AgentID   int       `json:"agent_id"`
	TaskID    string    `json:"task_id"`
	Status    string    `json:"status"`
	Progress  float64   `json:"progress"`
	StartedAt time.Time `json:"started_at"`
	Error     string    `json:"error,omitempty"`
}

// AgentStatusPayload represents agent status update
type AgentStatusPayload struct {
	AgentID     int                    `json:"agent_id"`
	Status      string                 `json:"status"`
	Version     string                 `json:"version"`
	LastError   string                 `json:"last_error,omitempty"`
	UpdatedAt   time.Time              `json:"updated_at"`
	Environment map[string]string      `json:"environment"`
	OSInfo      map[string]interface{} `json:"os_info,omitempty"`
	// FileMapReady is the agent's startup MD5-map readiness (GH #61). It is a
	// pointer on purpose: nil means the agent never reported it (an older agent,
	// or a status emitted before the field existed) and MUST stay dispatch
	// eligible; only an explicit false gates the agent out of scheduler-v2
	// dispatch. The readiness is tracked in the handler layer and read by the
	// scheduler via Handler.IsFileMapReady.
	FileMapReady *bool `json:"file_map_ready,omitempty"`
	// ShareReady is the agent's network-share readiness (network-share feature).
	// Same pointer/fail-open semantics as FileMapReady: nil = never reported =
	// eligible; only an explicit false (a network_direct agent whose mount is
	// offline) gates it out, read by the scheduler via Handler.IsShareReady.
	ShareReady *bool `json:"share_ready,omitempty"`
	// Capabilities is the set of cracking engines the agent advertises (e.g.
	// ["hashcat"], ["hashcat","john"]). nil means the key was absent (an older
	// agent, or a status emitted before the field existed): the backend must
	// NOT write in that case and leaves agents.capabilities at its default '[]'
	// (hashcat-only, fail-closed). A present (even empty) slice is persisted.
	Capabilities []string `json:"capabilities,omitempty"`
	// JohnVersion / JohnFormats carry the agent's probed John build version +
	// supported formats (display only; nothing gates scheduling on them). Both
	// use absent-vs-present semantics so an OLDER agent (which omits the keys)
	// never clobbers stored values: JohnVersion is a *string (nil = key absent),
	// JohnFormats is a nil-vs-non-nil slice exactly like Capabilities. A current
	// agent always sends BOTH (version "" + formats [] when it has no John
	// binary), which is a legitimate value and is persisted.
	JohnVersion *string  `json:"john_version,omitempty"`
	JohnFormats []string `json:"john_formats,omitempty"`
}

// AgentUpdateCommandPayload instructs an agent (via its launcher) to
// self-update to TargetVersion. The agent only acts on this while idle; its
// launcher downloads DownloadURL, verifies it against Checksum (hex SHA-256),
// then swaps + restarts the agent binary.
type AgentUpdateCommandPayload struct {
	TargetVersion           string `json:"target_version"`
	DownloadURL             string `json:"download_url"` // e.g. /api/public/agent/download/{os}/{arch}
	Checksum                string `json:"checksum"`     // hex SHA-256, matches X-Checksum-SHA256
	LauncherProtocolVersion int    `json:"launcher_protocol_version"`
}

// ErrorReportPayload represents detailed error report from agent
type ErrorReportPayload struct {
	AgentID    int       `json:"agent_id"`
	Error      string    `json:"error"`
	Stack      string    `json:"stack"`
	Context    any       `json:"context"`
	ReportedAt time.Time `json:"reported_at"`
}

// FileSyncRequestPayload represents a request for the agent to report its current files
type FileSyncRequestPayload struct {
	RequestID string   `json:"request_id"`
	FileTypes []string `json:"file_types"`         // "wordlist", "rule", "binary", "hashlist"
	Category  string   `json:"category,omitempty"` // Filter by category if needed
}

// FileInfo represents information about a file for synchronization
type FileInfo struct {
	Name      string `json:"name"`
	MD5Hash   string `json:"md5_hash"` // MD5 hash used for synchronization
	Size      int64  `json:"size"`
	FileType  string `json:"file_type"` // "wordlist", "rule", "binary", "hashlist"
	Category  string `json:"category,omitempty"`
	ID        int    `json:"id,omitempty"`
	Timestamp int64  `json:"timestamp,omitempty"`
}

// FileSyncResponsePayload represents the agent's response with its current files
type FileSyncResponsePayload struct {
	RequestID string     `json:"request_id"`
	AgentID   int        `json:"agent_id"`
	Files     []FileInfo `json:"files"`
}

// FileSyncCommandPayload represents a command to download specific files
type FileSyncCommandPayload struct {
	RequestID string     `json:"request_id"`
	Action    string     `json:"action"` // "download", "verify", etc.
	Files     []FileInfo `json:"files"`
}

// FileSyncStatusPayload represents a status update for file synchronization
type FileSyncStatusPayload struct {
	RequestID string `json:"request_id"`
	AgentID   int    `json:"agent_id"`
	Status    string `json:"status"`   // "in_progress", "completed", "failed"
	Progress  int    `json:"progress"` // 0-100 percentage
	// Message is the agent's human-readable summary, e.g. "File sync completed
	// with 2 failures out of 17 files". The agent has always sent it; it was
	// simply not decoded, so the reason a sync failed was dropped on the floor.
	Message string           `json:"message,omitempty"`
	Results []FileSyncResult `json:"results,omitempty"`
}

// FileSyncResult represents the result of a file sync operation
type FileSyncResult struct {
	Name    string `json:"name"`
	Success bool   `json:"success"`
	Error   string `json:"error,omitempty"`
	MD5Hash string `json:"md5_hash,omitempty"`
}

// SyncStartedPayload represents sync start notification from agent
type SyncStartedPayload struct {
	AgentID     int `json:"agent_id"`
	FilesToSync int `json:"files_to_sync"`
}

// SyncCompletedPayload represents sync completion notification from agent
type SyncCompletedPayload struct {
	AgentID     int `json:"agent_id"`
	FilesSynced int `json:"files_synced"`
}

// SyncFailedPayload represents sync failure notification from agent
type SyncFailedPayload struct {
	AgentID int    `json:"agent_id"`
	Error   string `json:"error"`
}

// SyncProgressPayload represents sync progress update from agent
type SyncProgressPayload struct {
	AgentID     int `json:"agent_id"`
	FilesToSync int `json:"files_to_sync"`
	FilesSynced int `json:"files_synced"`
	Percentage  int `json:"percentage"`
}

// CharsetFileInfo contains metadata about a .hcchr charset file to be synced to an agent.
type CharsetFileInfo struct {
	Name      string `json:"name"`       // Filename on disk (e.g., "uuid.hcchr")
	MD5Hash   string `json:"md5_hash"`   // MD5 for integrity verification
	Size      int64  `json:"size"`       // File size in bytes
	ByteCount int    `json:"byte_count"` // Number of unique bytes (for keyspace display)
}

// TaskAssignmentPayload represents a job task assignment sent to an agent
type TaskAssignmentPayload struct {
	TaskID            string                     `json:"task_id"`
	JobExecutionID    string                     `json:"job_execution_id"`
	HashlistID        int64                      `json:"hashlist_id"`
	HashlistPath      string                     `json:"hashlist_path"`
	AttackMode        int                        `json:"attack_mode"`
	HashType          int                        `json:"hash_type"`
	KeyspaceStart     int64                      `json:"keyspace_start"`
	KeyspaceEnd       int64                      `json:"keyspace_end"`
	WordlistPaths     []string                   `json:"wordlist_paths"`
	RulePaths         []string                   `json:"rule_paths"`
	Mask              string                     `json:"mask,omitempty"`
	CustomCharsets    map[string]string          `json:"custom_charsets,omitempty"`
	CharsetFiles      map[string]CharsetFileInfo `json:"charset_files,omitempty"`
	HexCharset        bool                       `json:"hex_charset,omitempty"`
	IncrementMode     string                     `json:"increment_mode,omitempty"`
	IncrementMin      *int                       `json:"increment_min,omitempty"`
	IncrementMax      *int                       `json:"increment_max,omitempty"`
	BinaryPath        string                     `json:"binary_path"`
	ChunkDuration     int                        `json:"chunk_duration"`
	ReportInterval    int                        `json:"report_interval"`
	OutputFormat      string                     `json:"output_format"`
	ExtraParameters   string                     `json:"extra_parameters,omitempty"`
	JobAdditionalArgs string                     `json:"job_additional_args,omitempty"` // Job-level hashcat parameters (merged with agent params on agent side)
	EnabledDevices    []int                      `json:"enabled_devices,omitempty"`
	IsKeyspaceSplit   bool                       `json:"is_keyspace_split"`
	// Slow marks a computationally-expensive (iterated) hash type. The agent adds
	// hashcat -S (--slow-candidates) for wordlist attacks so host-side candidate
	// generation keeps the GPU saturated when a keyspace-split --limit makes the
	// per-chunk base wordlist small.
	Slow bool `json:"slow,omitempty"`
	// Association attack fields (mode 9)
	AssociationWordlistPath string `json:"association_wordlist_path,omitempty"` // Path to the association wordlist
	OriginalHashlistPath    string `json:"original_hashlist_path,omitempty"`    // Path to the original hashlist file (preserves order)

	// Client-specific wordlists (potfile and uploaded wordlists)
	ClientID            string   `json:"client_id,omitempty"`             // Client UUID for this hashlist
	ClientPotfilePath   string   `json:"client_potfile_path,omitempty"`   // Path to client potfile (treated as wordlist)
	ClientWordlistPaths []string `json:"client_wordlist_paths,omitempty"` // Paths to client-specific wordlists
	ClientWordlistIDs   []string `json:"client_wordlist_ids,omitempty"`   // IDs for downloading client wordlists

	// Expected MD5s for the files this task references, keyed by the exact wire
	// path sent above (e.g. "rules/hashcat/best64.rule", "wordlists/general/x.txt").
	// The agent verifies each referenced file against these at dispatch time and
	// re-downloads any that are missing or stale — this is how a running agent
	// picks up rules/wordlists/potfiles changed on the server after it connected
	// (GH #61). Looked up fresh in sendAssignment so the hash reflects the current
	// on-server file (upload handler / directory monitor / potfile writes all keep
	// the DB md5 current).
	WordlistMD5s map[string]string `json:"wordlist_md5s,omitempty"` // wire path -> md5
	RuleMD5s     map[string]string `json:"rule_md5s,omitempty"`     // wire path -> md5
	BinaryMD5    string            `json:"binary_md5,omitempty"`    // md5 for BinaryPath
	/*
	 * BinaryName is the archive filename for BinaryPath, e.g.
	 * "hashcat-7.1.2+338.7z".
	 *
	 * Required for the agent to fetch a binary it does not have. BinaryPath
	 * ("binaries/5") names a DIRECTORY, and the agent's download path keys a
	 * binary on (id, archive filename) — so with the path and md5 alone there
	 * was no way to construct the request, and nothing anywhere in the agent
	 * fetched a missing binary on demand. It only ever appeared because a
	 * backend-pushed file sync happened to deliver it first.
	 *
	 * Omitted when unknown, and the agent falls back to its previous
	 * present-or-absent behaviour, so an older agent is unaffected.
	 */
	BinaryName string `json:"binary_name,omitempty"`

	// Server's base keyspace for agent-side coordinate conversion
	// Agents with -O may have a different outer-loop keyspace; this lets them convert --skip/--limit
	BaseKeyspace int64 `json:"base_keyspace,omitempty"`

	// Effective keyspace range for this task (base × rule/salt multipliers).
	// Real hashcat agents derive effective progress from hashcat's progress[0]/[1]
	// and don't need these. They exist so the mock executor (and any future
	// non-hashcat executor) can compute EffectiveProgress / TotalEffectiveKeyspace
	// without re-doing the multiplier math the scheduler already did.
	EffectiveKeyspaceStart int64 `json:"effective_keyspace_start,omitempty"`
	EffectiveKeyspaceEnd   int64 `json:"effective_keyspace_end,omitempty"`

	// Engine is the cracking engine this task runs under ("hashcat" or "john"),
	// normalized from the job's engine. Empty is treated as hashcat. JohnFormat
	// carries the resolved John --format token for a John task; it stays empty
	// for hashcat.
	Engine     string `json:"engine,omitempty"`
	JohnFormat string `json:"john_format,omitempty"`

	// John per-chunk dispatch values. Every one is written ONLY for a John task
	// (engine=="john") and stays empty/zero for hashcat, so a hashcat assignment
	// is byte-identical to before these fields existed.
	//
	// NodeSpec is John's 1-indexed INCLUSIVE --node range for this chunk
	// ("MIN-MAX/TOTAL"), formatted from the scheduler's 0-indexed half-open base
	// interval [RangeStart,RangeEnd) and the unit's virtual-node TOTAL. See
	// scheduler.formatJohnNodeSpec — the interval math stays half-open; this is
	// the only place it becomes John's convention.
	NodeSpec string `json:"node_spec,omitempty"`
	// JohnRulesSection is a John config SECTION name (e.g. "Jumbo"), NOT a
	// hashcat rule-FILE path. Hashcat rule files (payload.RulePaths) must never
	// be routed here.
	JohnRulesSection string `json:"john_rules_section,omitempty"`
	// MaxRunTime time-boxes a chunk via John's --max-run-time=S (seconds). 0
	// means no limit (the chunk exhausts its node range).
	MaxRunTime int `json:"max_run_time,omitempty"`
	// JohnInputPath is the agent-relative path to the hash input file John reads
	// for this task.
	JohnInputPath string `json:"john_input_path,omitempty"`
}

// AgentOrphanReportPayload is the agent's audit notification when its
// executor's stderr handler detected an "Already an instance running on
// pid X" hashcat collision and reconciled it. Killed=true means the PID
// was foreign and the executor SIGKILLed it; FromOurAgent=true means the
// PID was one of the agent's own running tasks (legitimate self-collision,
// not killed). AttemptedTaskID is the task whose start was blocked.
type AgentOrphanReportPayload struct {
	PID             int    `json:"pid"`
	AttemptedTaskID string `json:"attempted_task_id,omitempty"`
	FromOurAgent    bool   `json:"from_our_agent"`
	Killed          bool   `json:"killed"`
	Timestamp       int64  `json:"timestamp"`
}

// BenchmarkResultPayload represents benchmark results from an agent
type BenchmarkResultPayload struct {
	JobExecutionID         string        `json:"job_execution_id"` // Job execution ID to match with request
	AttackMode             int           `json:"attack_mode"`
	HashType               int           `json:"hash_type"`
	Speed                  int64         `json:"speed"`                    // Total hashes per second
	DeviceSpeeds           []DeviceSpeed `json:"device_speeds,omitempty"`  // Per-device speeds
	TotalEffectiveKeyspace int64         `json:"total_effective_keyspace"` // Hashcat progress[1] from full job run
	AgentBaseKeyspace      int64         `json:"agent_base_keyspace"`      // Agent's hashcat --keyspace with its flags
	Success                bool          `json:"success"`
	Error                  string        `json:"error,omitempty"`
	ErrorCode              string        `json:"error_code,omitempty"` // Typed failure mode (BENCHMARK_TIMEOUT, BENCHMARK_ZERO_SPEED) for actionable admin errors
}

// Benchmark error codes the agent can report back. Keep in sync with the
// agent (agent/internal/jobs/hashcat_executor.go).
const (
	BenchmarkErrorTimeout        = "BENCHMARK_TIMEOUT"          // Speed test ran for the full configured duration without producing any usable status update
	BenchmarkErrorZeroSpeed      = "BENCHMARK_ZERO_SPEED"       // Status updates were collected but every device reported 0 H/s
	BenchmarkErrorNoHashesLoaded = "BENCHMARK_NO_HASHES_LOADED" // Hashcat rejected every line in the hashlist for the chosen hash mode — job is doomed, fail-fast instead of cycling through the per-tuple retry cap
)

// DeviceSpeed represents speed for a single device
type DeviceSpeed struct {
	DeviceID   int    `json:"device_id"`
	DeviceName string `json:"device_name"`
	Speed      int64  `json:"speed"` // H/s for this device
}

// JobStopPayload represents a job stop command
type JobStopPayload struct {
	TaskID         string `json:"task_id"`
	JobExecutionID string `json:"job_execution_id"`
	Reason         string `json:"reason"`
	StopID         string `json:"stop_id,omitempty"` // Unique ID for tracking ACK (GH Issue #12)
}

// BenchmarkRequestPayload represents a benchmark request sent to an agent
type BenchmarkRequestPayload struct {
	RequestID      string `json:"request_id"`
	JobExecutionID string `json:"job_execution_id"` // Job execution ID for tracking benchmark results
	AttackMode     int    `json:"attack_mode"`
	HashType       int    `json:"hash_type"`
	BinaryPath     string `json:"binary_path"`
	/*
	 * BinaryName / BinaryMD5 let the agent FETCH the binary it was told to use.
	 *
	 * The benchmark path is where their absence hurt most: unlike task
	 * dispatch, it had no pre-flight at all, so a rented instance whose file
	 * sync was still running failed the benchmark within seconds of
	 * registering, three times, and earned a 24h blocklist for a condition that
	 * resolved itself half a minute later.
	 */
	BinaryName string `json:"binary_name,omitempty"`
	BinaryMD5  string `json:"binary_md5,omitempty"`
	// Additional fields for real-world speed test
	TaskID                  string                     `json:"task_id,omitempty"`
	HashlistID              int64                      `json:"hashlist_id,omitempty"`
	HashlistPath            string                     `json:"hashlist_path,omitempty"`
	WordlistPaths           []string                   `json:"wordlist_paths,omitempty"`
	RulePaths               []string                   `json:"rule_paths,omitempty"`
	Mask                    string                     `json:"mask,omitempty"`
	CustomCharsets          map[string]string          `json:"custom_charsets,omitempty"`
	CharsetFiles            map[string]CharsetFileInfo `json:"charset_files,omitempty"`
	HexCharset              bool                       `json:"hex_charset,omitempty"`
	TestDuration            int                        `json:"test_duration,omitempty"`             // Maximum seconds the agent should spend collecting status updates before giving up
	TimeoutDuration         int                        `json:"timeout_duration,omitempty"`          // Hard wall-clock cap on the entire speed-test (context deadline); should be >= TestDuration
	MinStatusUpdates        int                        `json:"min_status_updates,omitempty"`        // Minimum hashcat --status-json ticks the agent must collect before returning a result. <=0 means use the agent's default.
	ExtraParameters         string                     `json:"extra_parameters,omitempty"`          // Agent-specific hashcat parameters
	JobAdditionalArgs       string                     `json:"job_additional_args,omitempty"`       // Job-level hashcat parameters
	EnabledDevices          []int                      `json:"enabled_devices,omitempty"`           // List of enabled device IDs
	AssociationWordlistPath string                     `json:"association_wordlist_path,omitempty"` // For mode 9 association attacks
	// Client-specific files, routed out of WordlistPaths by routeClientLists
	// exactly as on the task-dispatch path (GH #135). Without them the
	// benchmark payload still carries the raw "wordlists/clients/{clientID}/…"
	// ref, which the agent's ensure chain deliberately skips (the generic
	// wordlist endpoint can't serve it) — so the file was never downloaded and
	// the benchmark's hashcat run failed with "file not found".
	ClientWordlistPaths []string `json:"client_wordlist_paths,omitempty"` // Paths to client-specific wordlists
	ClientWordlistIDs   []string `json:"client_wordlist_ids,omitempty"`   // client_wordlists row UUIDs, index-aligned with ClientWordlistPaths
	ClientPotfilePath   string   `json:"client_potfile_path,omitempty"`   // Path to the client potfile (treated as a wordlist)
	ClientID            string   `json:"client_id,omitempty"`             // Owning client UUID; the agent downloads the client potfile by this value (empty => backend rejects the download, benchmark fails preflight)
	// Engine is the cracking engine for this benchmark ("hashcat" or "john"),
	// normalized from the unit's engine; empty is treated as hashcat. JohnFormat
	// carries the resolved John --format for a John benchmark; a later phase
	// populates it and it stays empty for hashcat. Unmarshal targets only today.
	Engine     string `json:"engine,omitempty"`
	JohnFormat string `json:"john_format,omitempty"`
}

// TaskCompleteAckPayload is sent by the backend to acknowledge task completion (GH Issue #12)
type TaskCompleteAckPayload struct {
	TaskID    string `json:"task_id"`
	Success   bool   `json:"success"`
	Timestamp int64  `json:"timestamp"`
	Message   string `json:"message,omitempty"` // Optional message (e.g., "task already completed")
}

// TaskStopAckPayload is sent by the agent to acknowledge a stop command (GH Issue #12)
type TaskStopAckPayload struct {
	TaskID    string `json:"task_id"`
	StopID    string `json:"stop_id"` // Unique ID from the stop command for tracking
	Stopped   bool   `json:"stopped"` // Whether the task was actually stopped
	Timestamp int64  `json:"timestamp"`
	Message   string `json:"message,omitempty"` // Optional reason (e.g., "task already completed")
}

// StateSyncRequestPayload is sent by the backend to request agent state (GH Issue #12)
type StateSyncRequestPayload struct {
	RequestID string `json:"request_id"`
	AgentID   int    `json:"agent_id"`
}

// StateSyncResponsePayload is sent by the agent in response to state sync request (GH Issue #12)
type StateSyncResponsePayload struct {
	RequestID          string   `json:"request_id"`
	HasRunningTask     bool     `json:"has_running_task"`
	TaskID             string   `json:"task_id,omitempty"`
	JobID              string   `json:"job_id,omitempty"`
	Status             string   `json:"status"`                        // idle, running, completing
	PendingCompletions []string `json:"pending_completions,omitempty"` // Task IDs with pending completion ACKs
}

// ============================================================================
// Diagnostics Payload Types (GH Issue #23)
// ============================================================================

// DebugStatusReportPayload is sent by the agent to report debug status
type DebugStatusReportPayload struct {
	Enabled            bool   `json:"enabled"`
	Level              string `json:"level"`
	FileLoggingEnabled bool   `json:"file_logging_enabled"`
	LogFilePath        string `json:"log_file_path,omitempty"`
	LogFileExists      bool   `json:"log_file_exists"`
	LogFileSize        int64  `json:"log_file_size"`
	LogFileModified    int64  `json:"log_file_modified"`
	BufferCount        int    `json:"buffer_count"`
	BufferCapacity     int    `json:"buffer_capacity"`
}

// DebugTogglePayload is sent by the server to toggle debug mode
type DebugTogglePayload struct {
	Enable bool `json:"enable"`
}

// DebugToggleAckPayload is sent by the agent to acknowledge debug toggle
type DebugToggleAckPayload struct {
	Success         bool   `json:"success"`
	Enabled         bool   `json:"enabled"`
	RestartRequired bool   `json:"restart_required"`
	Message         string `json:"message,omitempty"`
}

// LogRequestPayload is sent by the server to request logs
type LogRequestPayload struct {
	RequestID  string `json:"request_id"`
	HoursBack  int    `json:"hours_back,omitempty"`
	IncludeAll bool   `json:"include_all,omitempty"`
}

// LogEntryPayload represents a single log entry
type LogEntryPayload struct {
	Timestamp int64  `json:"timestamp"` // Unix milliseconds
	Level     string `json:"level"`
	Message   string `json:"message"`
	File      string `json:"file,omitempty"`
	Line      int    `json:"line,omitempty"`
	Function  string `json:"function,omitempty"`
}

// LogDataPayload is sent by the agent with log data
type LogDataPayload struct {
	RequestID   string            `json:"request_id"`
	AgentID     int               `json:"agent_id"`
	Entries     []LogEntryPayload `json:"entries"`
	FileContent string            `json:"file_content,omitempty"`
	TotalCount  int               `json:"total_count"`
	Truncated   bool              `json:"truncated"`
	Error       string            `json:"error,omitempty"`
}

// LogStatusRequestPayload is sent by the server to request log status
type LogStatusRequestPayload struct {
	RequestID string `json:"request_id"`
}

// LogStatusResponsePayload is sent by the agent with log status
type LogStatusResponsePayload struct {
	RequestID       string `json:"request_id"`
	LogFileExists   bool   `json:"log_file_exists"`
	LogFilePath     string `json:"log_file_path,omitempty"`
	LogFileSize     int64  `json:"log_file_size"`
	LogFileModified int64  `json:"log_file_modified"`
	DebugEnabled    bool   `json:"debug_enabled"`
	BufferCount     int    `json:"buffer_count"`
}

// LogPurgePayload is sent by the server to request log purge
type LogPurgePayload struct {
	RequestID string `json:"request_id"`
}

// LogPurgeAckPayload is sent by the agent to acknowledge log purge
type LogPurgeAckPayload struct {
	RequestID string `json:"request_id"`
	Success   bool   `json:"success"`
	Message   string `json:"message,omitempty"`
}

// CertRefreshPayload asks an agent to re-pull its trust material.
type CertRefreshPayload struct {
	RequestID string `json:"request_id"`
	// Reason is "ca_rotated" or "leaf_reissued".
	Reason string `json:"reason"`
	// CAFingerprint is the SHA-256 of the new CA's DER. The agent compares it
	// against the CA already on disk and does nothing when they match, so a
	// broadcast to a large fleet does not trigger a download per agent.
	CAFingerprint string `json:"ca_fingerprint"`
}

// CertRefreshAckPayload reports what the agent ended up holding.
type CertRefreshAckPayload struct {
	RequestID string `json:"request_id"`
	Success   bool   `json:"success"`
	Message   string `json:"message,omitempty"`
	// CAFingerprint is what the agent now has, so the server can tell a
	// successful refresh from a no-op.
	CAFingerprint string `json:"ca_fingerprint,omitempty"`
}

// Service handles WebSocket business logic
type Service struct {
	agentService  *services.AgentService
	updateService *services.AgentUpdateService // auto-update readiness/version hooks (may be nil)
	clients       map[int]*Client
	mu            sync.RWMutex
	jobHandler    JobHandler // Interface for handling job-related messages

	// Semaphore for limiting concurrent crack batch processing
	crackBatchSem chan struct{}
	crackBatchWg  sync.WaitGroup

	// crackInFlight counts, per agent ID, the crack_batch worker goroutines that
	// have been spawned but have not yet finished. It exists so that the
	// crack_batches_complete signal for a task can wait for that agent's already-read
	// batches to land before the completion handshake is verified. See
	// handleCrackBatch (increment site) and handleCrackBatchesComplete (waiter) for
	// the full ordering argument; the short version is that the increment happens
	// synchronously on the readPump, so a batch the readPump has already read is
	// always counted by the time the readPump reads the complete-signal behind it.
	//
	// Keys are deleted when an agent's count reaches zero so the map cannot grow
	// without bound across agent lifetimes (agents reconnect frequently, and a
	// long-lived server would otherwise accumulate one dead entry per agent that
	// ever sent a crack).
	crackInFlightMu sync.Mutex
	crackInFlight   map[int]int
}

const (
	// crackDrainWaitCap bounds how long a crack_batches_complete waiter will wait for
	// an agent's in-flight crack batches to drain. Blowing through the cap is not a
	// failure: it degrades to exactly the pre-fix behaviour (the handshake may see
	// received < expected and request a retransmit), which is wasteful but correct.
	// A cap is mandatory so that a wedged or extremely slow batch can never turn into
	// an unbounded goroutine leak.
	//
	// 30s is chosen to be comfortably longer than a realistic batch insert (a 10k-crack
	// batch measured in the low seconds, plus queueing behind the 10-slot crackBatchSem)
	// while leaving the bulk of the spawned goroutine's 5-minute context budget for
	// ProcessCrackBatchesComplete itself, which is the work that actually matters.
	crackDrainWaitCap = 30 * time.Second

	// crackDrainPollInterval is the poll granularity of the drain wait. A poll loop was
	// chosen over a sync.Cond deliberately: a Cond would need a Broadcast on every
	// decrement plus a separate timer goroutine to implement the bound above, and the
	// resulting wake-up/timeout interleaving is materially harder to audit than a loop
	// whose entire termination argument is "either the count is zero or the deadline
	// passed". The cost is bounded and trivial: at most 30s/25ms = 1200 mutex-protected
	// map reads per complete-signal, and the common case (nothing in flight) returns on
	// the first check without ever sleeping.
	crackDrainPollInterval = 25 * time.Millisecond
)

// NewService creates a new WebSocket service
func NewService(agentService *services.AgentService) *Service {
	// Limit concurrent crack batch processing to 10 goroutines
	// With 100-connection pool: 10 batches * ~5 connections/batch = ~50 connections peak
	// This doubles crack processing throughput while staying under 50% pool capacity
	maxConcurrentCrackBatches := 10

	return &Service{
		agentService:  agentService,
		clients:       make(map[int]*Client),
		crackBatchSem: make(chan struct{}, maxConcurrentCrackBatches),
		crackInFlight: make(map[int]int),
	}
}

// SetJobHandler sets the job handler for processing job-related messages
func (s *Service) SetJobHandler(handler JobHandler) {
	s.jobHandler = handler
}

// SetUpdateService wires the agent auto-update service so heartbeat/agent_status
// handlers can preserve the 'updating' state and complete updates on version
// re-report. Safe to leave unset (auto-update simply does nothing).
func (s *Service) SetUpdateService(updateService *services.AgentUpdateService) {
	s.updateService = updateService
}

// GetJobHandler returns the job handler for processing job-related messages
func (s *Service) GetJobHandler() JobHandler {
	return s.jobHandler
}

// HandleMessage processes incoming WebSocket messages
func (s *Service) HandleMessage(ctx context.Context, agent *models.Agent, msg *Message) error {
	// Update heartbeat on ANY message received from the agent
	// This ensures the agent is considered alive as long as it's communicating
	if err := s.agentService.UpdateHeartbeat(ctx, agent.ID); err != nil {
		// Log but don't fail the message processing
		fmt.Printf("Warning: failed to update heartbeat for agent %d: %v\n", agent.ID, err)
	}

	switch msg.Type {
	case TypeHeartbeat:
		return s.handleHeartbeat(ctx, agent, msg)
	case TypeTaskStatus:
		return s.handleTaskStatus(ctx, agent, msg)
	case TypeJobProgress:
		return s.handleJobProgress(ctx, agent, msg)
	case TypeJobStatus:
		return s.handleJobStatus(ctx, agent, msg)
	case TypeCrackBatch:
		return s.handleCrackBatch(ctx, agent, msg)
	case TypeCrackBatchesComplete:
		return s.handleCrackBatchesComplete(ctx, agent, msg)
	case TypeBenchmarkResult:
		return s.handleBenchmarkResult(ctx, agent, msg)
	case TypeAgentStatus:
		return s.handleAgentStatus(ctx, agent, msg)
	case TypeErrorReport:
		return s.handleErrorReport(ctx, agent, msg)
	case TypeHardwareInfo:
		return s.handleHardwareInfo(ctx, agent, msg)
	case TypeSyncResponse:
		// File sync response is handled in the handler layer
		// Just update heartbeat here
		return nil
	case TypeSyncRequest:
		return s.handleSyncRequest(ctx, agent, msg)
	case TypeSyncCommand:
		return s.handleSyncCommand(ctx, agent, msg)
	case TypeHashcatOutput:
		return s.handleHashcatOutput(ctx, agent, msg)
	case TypeCurrentTaskStatus:
		// Current task status is handled in the handler layer
		// Just update heartbeat here
		return nil
	case TypeAgentShutdown:
		// Agent shutdown is handled in the handler layer
		// Just update heartbeat here
		return nil
	case TypeTaskAssignmentRejected:
		// task_assignment_rejected is routed by the handler layer
		// (handler.go switch) into JobIntegrationManager. Nothing to do
		// at the service level beyond heartbeat refresh.
		return nil
	case TypeSyncStarted:
		return s.handleSyncStarted(ctx, agent, msg)
	case TypeSyncCompleted:
		return s.handleSyncCompleted(ctx, agent, msg)
	case TypeSyncFailed:
		return s.handleSyncFailed(ctx, agent, msg)
	case TypeSyncProgress:
		return s.handleSyncProgress(ctx, agent, msg)
	case TypeSyncStatus:
		// File sync status (file_sync_status) is handled in the handler layer (handleSyncStatus)
		// Just update heartbeat here - return nil to avoid "unknown message type" error
		return nil
	case TypeDebugStatusReport:
		// Debug status report is handled in the handler layer
		// Just update heartbeat here
		return nil
	case TypeDebugToggleAck:
		// Debug toggle ack is handled in the handler layer
		// Just update heartbeat here
		return nil
	case TypeLogData:
		// Log data is handled in the handler layer
		// Just update heartbeat here
		return nil
	case TypeLogStatusResponse:
		// Log status response is handled in the handler layer
		// Just update heartbeat here
		return nil
	case TypeLogPurgeAck:
		// Log purge ack is handled in the handler layer
		// Just update heartbeat here
		return nil
	case TypeCertRefreshAck:
		// Certificate refresh ack is handled in the handler layer
		// Just update heartbeat here
		return nil
	case TypeStateSyncResponse:
		// State sync response is handled in the handler layer
		// Just update heartbeat here
		return nil
	case TypePhysicalDeviceDetection:
		// Physical device detection is handled in the handler layer
		// Just update heartbeat here
		return nil
	default:
		return fmt.Errorf("unknown message type: %s", msg.Type)
	}
}

// updateLastSeen updates the last seen timestamp for an agent
func (s *Service) updateLastSeen(agentID int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if client, ok := s.clients[agentID]; ok {
		client.LastSeen = time.Now()
	}
}

// GetLastSeen returns when an agent was last seen
func (s *Service) GetLastSeen(agentID int) time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if client, ok := s.clients[agentID]; ok {
		return client.LastSeen
	}
	return time.Time{}
}

// handleHeartbeat processes heartbeat messages
func (s *Service) handleHeartbeat(ctx context.Context, agent *models.Agent, msg *Message) error {
	var payload HeartbeatPayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		return fmt.Errorf("failed to unmarshal heartbeat: %w", err)
	}

	// Update agent status in database. Guarded so a heartbeat arriving in the
	// brief window before an agent exits to update cannot clobber 'updating'.
	if err := s.agentService.UpdateAgentStatusUnlessUpdating(ctx, agent.ID, models.AgentStatusActive, nil); err != nil {
		return fmt.Errorf("failed to update agent status: %w", err)
	}

	s.updateLastSeen(agent.ID)
	return nil
}

// handleTaskStatus processes task status messages
func (s *Service) handleTaskStatus(ctx context.Context, agent *models.Agent, msg *Message) error {
	var payload TaskStatusPayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		return fmt.Errorf("failed to unmarshal task status: %w", err)
	}

	// TODO: Update task status in task service
	return nil
}

// handleAgentStatus processes agent status messages
func (s *Service) handleAgentStatus(ctx context.Context, agent *models.Agent, msg *Message) error {
	var payload AgentStatusPayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		return fmt.Errorf("failed to unmarshal agent status: %w", err)
	}

	// Update agent status in database
	var lastError *string
	if payload.LastError != "" {
		lastError = &payload.LastError
	}

	// Guarded so the agent's periodic "active" report can't clobber an
	// in-flight auto-update; completion happens via OnVersionReported below.
	if err := s.agentService.UpdateAgentStatusUnlessUpdating(ctx, agent.ID, payload.Status, lastError); err != nil {
		return fmt.Errorf("failed to update agent status: %w", err)
	}

	// Update agent version if provided
	if payload.Version != "" {
		if err := s.agentService.UpdateAgentVersion(ctx, agent.ID, payload.Version); err != nil {
			// Log error but don't fail the status update
			debug.Error("Failed to update agent version: %v", err)
		} else {
			debug.Info("Updated agent %d version to %s", agent.ID, payload.Version)
		}
		// A relaunched agent reporting the target version completes its update.
		if s.updateService != nil {
			s.updateService.OnVersionReported(ctx, agent.ID, payload.Version)
		}
	}

	// Update OS info if provided
	if payload.OSInfo != nil && len(payload.OSInfo) > 0 {
		if err := s.agentService.UpdateAgentOSInfo(ctx, agent.ID, payload.OSInfo); err != nil {
			// Log error but don't fail the status update
			debug.Error("Failed to update agent OS info: %v", err)
		}
	}

	// Persist advertised engine capabilities. A nil slice means the agent never
	// sent the key (older agent, or a status emitted before the field existed):
	// leave agents.capabilities at its fail-closed default ('[]', hashcat-only)
	// rather than clobbering it. A present (even empty) slice is persisted.
	if payload.Capabilities != nil {
		if err := s.agentService.UpdateAgentCapabilities(ctx, agent.ID, payload.Capabilities); err != nil {
			// Log error but don't fail the status update
			debug.Error("Failed to update agent capabilities: %v", err)
		}
	}

	// Persist the agent's probed John build version + supported formats (display
	// only — no scheduling consumes these). No-clobber: an OLDER agent omits both
	// keys (JohnVersion nil AND JohnFormats nil) and we leave the stored values
	// alone. A current agent always sends BOTH — version "" + formats [] when it
	// has no John binary, which is a legitimate value — so the presence of EITHER
	// key means "the agent reported" and we persist. nil version → "" and nil
	// formats → [] on write (the repository normalizes), matching the agent's
	// own "no John" report.
	if payload.JohnVersion != nil || payload.JohnFormats != nil {
		version := ""
		if payload.JohnVersion != nil {
			version = *payload.JohnVersion
		}
		if err := s.agentService.UpdateAgentJohnCapabilities(ctx, agent.ID, version, payload.JohnFormats); err != nil {
			// Log error but don't fail the status update
			debug.Error("Failed to update agent john capabilities: %v", err)
		}
	}

	return nil
}

// handleErrorReport processes error report messages
func (s *Service) handleErrorReport(ctx context.Context, agent *models.Agent, msg *Message) error {
	var payload ErrorReportPayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		return fmt.Errorf("failed to unmarshal error report: %w", err)
	}

	// Update agent status with error
	if err := s.agentService.UpdateAgentStatus(ctx, agent.ID, "error", &payload.Error); err != nil {
		return fmt.Errorf("failed to update agent status: %w", err)
	}

	// Dispatch agent error notification to agent owner
	go s.dispatchAgentErrorNotification(ctx, agent, &payload)

	return nil
}

// dispatchAgentErrorNotification sends an agent error notification to the agent owner
func (s *Service) dispatchAgentErrorNotification(ctx context.Context, agent *models.Agent, payload *ErrorReportPayload) {
	dispatcher := services.GetGlobalDispatcher()
	if dispatcher == nil {
		debug.Warning("Notification dispatcher not available, skipping agent error notification")
		return
	}

	// Check if agent has an owner
	if agent.OwnerID == nil {
		debug.Warning("Agent %d has no owner, skipping error notification", agent.ID)
		return
	}

	params := models.NotificationDispatchParams{
		UserID:  *agent.OwnerID,
		Type:    models.NotificationTypeAgentError,
		Title:   fmt.Sprintf("Agent '%s' Error", agent.Name),
		Message: fmt.Sprintf("Agent reported an error: %s", payload.Error),
		Data: map[string]interface{}{
			"AgentID":    agent.ID,
			"AgentName":  agent.Name,
			"Error":      payload.Error,
			"StackTrace": payload.Stack,
			"Context":    payload.Context,
			"ReportedAt": payload.ReportedAt.Format(time.RFC3339),
		},
		SourceType: "agent",
		SourceID:   uuid.New().String(), // Unique per error event - each error is distinct
	}

	if err := dispatcher.Dispatch(ctx, params); err != nil {
		debug.Error("Failed to dispatch agent error notification: %v", err)
	} else {
		debug.Log("Agent error notification dispatched", map[string]interface{}{
			"agent_id":   agent.ID,
			"agent_name": agent.Name,
		})
	}
}

// handleHardwareInfo processes hardware information messages
func (s *Service) handleHardwareInfo(ctx context.Context, agent *models.Agent, msg *Message) error {
	// If HardwareInfo is not directly populated, try to unmarshal from Payload
	var hardware models.Hardware
	if err := json.Unmarshal(msg.Payload, &hardware); err != nil {
		return fmt.Errorf("failed to unmarshal hardware info: %w", err)
	}

	// Update agent's hardware information in the database
	agent.Hardware = hardware
	if err := s.agentService.Update(ctx, agent); err != nil {
		return fmt.Errorf("failed to update agent hardware info: %w", err)
	}

	return nil
}

// handleSyncRequest processes file sync request messages
func (s *Service) handleSyncRequest(ctx context.Context, agent *models.Agent, msg *Message) error {
	var payload FileSyncRequestPayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		return fmt.Errorf("failed to unmarshal file sync request: %w", err)
	}

	// Log the request
	debug.Debug("Received file sync request from agent %d: %+v", agent.ID, payload)

	// This function should just acknowledge receipt of the request
	// The actual file comparison happens in the WebSocket handler

	// Update agent metadata to indicate sync is in progress
	if agent.Metadata == nil {
		agent.Metadata = make(map[string]string)
	}
	agent.Metadata["sync_request_id"] = payload.RequestID
	agent.Metadata["sync_status"] = "requested"
	agent.Metadata["sync_timestamp"] = fmt.Sprintf("%d", time.Now().Unix())

	if err := s.agentService.Update(ctx, agent); err != nil {
		return fmt.Errorf("failed to update agent metadata for sync request: %w", err)
	}

	return nil
}

// handleSyncCommand processes file sync command messages
func (s *Service) handleSyncCommand(ctx context.Context, agent *models.Agent, msg *Message) error {
	var payload FileSyncCommandPayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		return fmt.Errorf("failed to unmarshal file sync command: %w", err)
	}

	// Log the command
	fmt.Printf("Received file sync command for agent %d: action=%s, files=%d\n",
		agent.ID, payload.Action, len(payload.Files))

	// Update agent metadata to indicate sync command sent
	if agent.Metadata == nil {
		agent.Metadata = make(map[string]string)
	}
	agent.Metadata["sync_request_id"] = payload.RequestID
	agent.Metadata["sync_status"] = "command_received"
	agent.Metadata["sync_action"] = payload.Action
	agent.Metadata["sync_files_count"] = fmt.Sprintf("%d", len(payload.Files))
	agent.Metadata["sync_timestamp"] = fmt.Sprintf("%d", time.Now().Unix())

	if err := s.agentService.Update(ctx, agent); err != nil {
		return fmt.Errorf("failed to update agent metadata for sync command: %w", err)
	}

	return nil
}

// handleJobProgress processes job progress messages from agents
func (s *Service) handleJobProgress(ctx context.Context, agent *models.Agent, msg *Message) error {
	// If no job handler is set, just log and ignore
	if s.jobHandler == nil {
		fmt.Printf("Received job progress from agent %d but no job handler set\n", agent.ID)
		return nil
	}

	// Process job progress asynchronously to avoid blocking the read loop
	go func() {
		// Create a new context with timeout for the async operation
		asyncCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		if err := s.jobHandler.ProcessJobProgress(asyncCtx, agent.ID, msg.Payload); err != nil {
			debug.Error("Failed to process job progress from agent %d: %v", agent.ID, err)
		}
	}()

	return nil
}

// handleJobStatus processes job status messages from agents (status-only, synchronous)
func (s *Service) handleJobStatus(ctx context.Context, agent *models.Agent, msg *Message) error {
	// If no job handler is set, just log and ignore
	if s.jobHandler == nil {
		debug.Debug("Received job status from agent %d but no job handler set", agent.ID)
		return nil
	}

	// Process job status synchronously (small, frequent messages)
	// This is the same as job progress handler since they both update the same data
	if err := s.jobHandler.ProcessJobProgress(ctx, agent.ID, msg.Payload); err != nil {
		debug.Error("Failed to process job status from agent %d: %v", agent.ID, err)
		return err
	}

	return nil
}

// crackBatchStarted records that one more crack_batch worker is in flight for the
// given agent. It MUST be called synchronously from HandleMessage (i.e. on the
// readPump), never from inside the worker goroutine — see handleCrackBatch for why
// that is the whole ordering guarantee.
//
// The nil-map check is defensive: every production Service comes from NewService,
// which allocates the map, but a zero-value Service built by a future test would
// otherwise panic here on the first write (reads and deletes on a nil map are
// already safe in Go; only writes panic).
func (s *Service) crackBatchStarted(agentID int) {
	s.crackInFlightMu.Lock()
	defer s.crackInFlightMu.Unlock()
	if s.crackInFlight == nil {
		s.crackInFlight = make(map[int]int)
	}
	s.crackInFlight[agentID]++
}

// crackBatchFinished records that one crack_batch worker for the given agent has
// finished. The key is deleted at zero rather than left sitting at 0 so the map
// tracks live work only and cannot accumulate one entry per agent that has ever
// connected. Deleting from a nil map is a no-op, so this is safe even if the map
// was never allocated.
func (s *Service) crackBatchFinished(agentID int) {
	s.crackInFlightMu.Lock()
	defer s.crackInFlightMu.Unlock()
	if remaining := s.crackInFlight[agentID] - 1; remaining > 0 {
		s.crackInFlight[agentID] = remaining
	} else {
		delete(s.crackInFlight, agentID)
	}
}

// crackBatchesInFlight reports how many crack_batch workers are still running for
// the agent. Reading a missing key (or a nil map) yields 0, which is the correct
// "nothing in flight" answer.
func (s *Service) crackBatchesInFlight(agentID int) int {
	s.crackInFlightMu.Lock()
	defer s.crackInFlightMu.Unlock()
	return s.crackInFlight[agentID]
}

// waitForCrackBatchDrain blocks until the agent has no crack_batch workers in flight
// or until the cap expires, and reports whether it actually drained.
//
// Why this cannot deadlock, in full, because this is the one part of the change that
// could plausibly hang a server:
//
//  1. The dependency is strictly one-way. A crack_batches_complete waiter waits on
//     crack_batch workers; no crack_batch worker ever waits on a complete-signal.
//     There is therefore no cycle to close.
//
//  2. The waiter deliberately does NOT acquire a crackBatchSem slot, and must never
//     be changed to. That is the one real deadlock in this design: crackBatchSem has
//     10 slots, so if 10 complete-signal waiters each held a slot while waiting, the
//     very crack_batch workers they are waiting for could never acquire a slot to run,
//     and every one of the waiters would spin until its cap expired (or forever, if
//     someone also "improved" the cap away). Waiting is not database work and must not
//     be charged against the database-concurrency budget.
//
//  3. The cap makes the worst case a degradation, never a hang: on expiry we simply
//     proceed and the completion handshake behaves exactly as it did before this fix
//     (possibly a spurious mismatch + retransmit request).
//
//  4. An agent disconnecting mid-drain does not strand the waiter. The in-flight
//     goroutines are not tied to the connection — they run to completion against
//     their own context and decrement in a defer — so the count reaches zero on its
//     own regardless of what the socket does.
func (s *Service) waitForCrackBatchDrain(agentID int, waitCap time.Duration) bool {
	deadline := time.Now().Add(waitCap)
	for {
		if s.crackBatchesInFlight(agentID) == 0 {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(crackDrainPollInterval)
	}
}

// handleCrackBatch processes crack batch messages from agents (cracks-only, asynchronous)
func (s *Service) handleCrackBatch(ctx context.Context, agent *models.Agent, msg *Message) error {
	// If no job handler is set, just log and ignore
	if s.jobHandler == nil {
		debug.Debug("Received crack batch from agent %d but no job handler set", agent.ID)
		return nil
	}

	// Count this batch as in flight BEFORE spawning the worker, synchronously on the
	// readPump. This placement is the entire ordering guarantee and must not move into
	// the goroutine.
	//
	// HandleMessage is called from the readPump loop in
	// internal/handlers/websocket/handler.go, which reads and dispatches one message at
	// a time per connection. crack_batch and crack_batches_complete for a given task
	// arrive in order on that single connection, so by the time the readPump reads a
	// crack_batches_complete, every crack_batch ahead of it on the same connection has
	// already been counted here. The waiter in handleCrackBatchesComplete can therefore
	// observe a truthful count instead of racing the workers.
	//
	// If HandleMessage ever stops running on the readPump — e.g. someone dispatches
	// messages to a worker pool — this guarantee evaporates silently and the fix
	// becomes a no-op. Reconsider this code if that changes.
	s.crackBatchStarted(agent.ID)

	// Increment wait group before spawning goroutine
	s.crackBatchWg.Add(1)

	// Process crack batch asynchronously to avoid blocking the read loop
	// Use semaphore to limit concurrent processing and prevent database overload
	go func() {
		defer s.crackBatchWg.Done()
		// Decrement in a defer so the count is released on every exit path, including
		// a panic in the handler. Note this fires AFTER the semaphore release below
		// (defers run LIFO), which is fine: the waiter cares about the work being done,
		// not about the slot.
		defer s.crackBatchFinished(agent.ID)

		// Acquire semaphore (blocks if at capacity)
		s.crackBatchSem <- struct{}{}
		defer func() { <-s.crackBatchSem }() // Release semaphore when done

		// Create a new context with timeout for the async operation
		// Extended timeout for large batches (10k cracks can take time to insert)
		asyncCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()

		debug.Debug("Processing crack batch from agent %d (semaphore acquired)", agent.ID)
		if err := s.jobHandler.ProcessCrackBatch(asyncCtx, agent.ID, msg.Payload); err != nil {
			debug.Error("Failed to process crack batch from agent %d: %v", agent.ID, err)
		} else {
			debug.Debug("Successfully processed crack batch from agent %d", agent.ID)
		}
	}()

	return nil
}

// handleCrackBatchesComplete processes crack_batches_complete signal from agents.
//
// The signal means "I have sent you every crack for this task", and the handler on the
// other side verifies received_crack_count >= expected_crack_count when it arrives.
// That verification is only meaningful if the batches it is counting have actually been
// processed. Previously this ran synchronously on the readPump while handleCrackBatch
// handed its work to a goroutine behind a 10-slot semaphore, so the complete-signal
// routinely overtook the very batch it was signalling completion for: in one production
// trace the signal was processed at t+27.782 and its own batch at t+27.789, the check saw
// expected=1 received=0, declared a mismatch, and requested a full retransmit of the
// entire outfile — pure wasted transfer plus a retransmit_count bump.
//
// Scope, honestly: this is NOT a correctness fix any more. HandleCrackBatch now calls the
// idempotent TryFinalizeTask unconditionally at the end of every batch (see
// internal/integration/job_websocket_integration.go), so a late batch finalizes the task
// regardless of ordering. What draining first removes is the wasted retransmit and the
// misleading "count mismatch" warning it logs. Nothing more.
//
// Two design points:
//
// Async: the completion work is moved off the readPump rather than draining inline. The
// readPump also carries heartbeats and every other message from this agent, so blocking it
// behind a drain — or behind a large retransmit's processing — is exactly what we must not
// do. There is precedent for going async from this exact signal: HandleCrackBatchesComplete
// in internal/integration/job_websocket_integration.go already short-circuits IsRetransmit
// into processRetransmitCompletionAsync for the same "don't block the message loop" reason.
//
// Safe to return nil early: verified at the call site rather than assumed. The readPump
// (internal/handlers/websocket/handler.go, the ReadMessage loop) uses HandleMessage's return
// value for a single debug log line — error vs. success — and then falls through to its own
// type switch, which has no case for crack_batches_complete at all. No control flow, no ack,
// no connection teardown depends on it.
func (s *Service) handleCrackBatchesComplete(ctx context.Context, agent *models.Agent, msg *Message) error {
	// If no job handler is set, just log and ignore
	if s.jobHandler == nil {
		debug.Debug("Received crack_batches_complete from agent %d but no job handler set", agent.ID)
		return nil
	}

	// Capture what the goroutine needs; msg is owned by the readPump loop and ctx is tied
	// to the connection, neither of which we may rely on once we return.
	agentID := agent.ID
	payload := msg.Payload

	// Tracked on crackBatchWg alongside the batch workers. That WaitGroup is currently
	// only Add'ed and Done'd — nothing in the tree Waits on it, so it does not
	// participate in graceful shutdown today — but registering here costs nothing and
	// keeps a future shutdown Wait correct. It also cannot make such a Wait hang: this
	// goroutine's drain is capped and its processing context has a timeout.
	s.crackBatchWg.Add(1)

	go func() {
		defer s.crackBatchWg.Done()

		// Let the batches this signal is vouching for land first. Bounded; see
		// waitForCrackBatchDrain for the deadlock analysis (notably: this waiter must
		// never take a crackBatchSem slot).
		if !s.waitForCrackBatchDrain(agentID, crackDrainWaitCap) {
			debug.Warning("crack_batches_complete for agent %d proceeding with %d crack batch(es) still in flight after %s; the completion check may see a stale received count and request an unnecessary retransmit",
				agentID, s.crackBatchesInFlight(agentID), crackDrainWaitCap)
		}

		// Fresh context: the readPump's ctx dies with the connection, and this work must
		// survive an agent that disconnects right after signalling completion. The
		// 5-minute budget matches handleCrackBatch's async context above — the two handle
		// the same task's data and there is no reason for the completion side to have a
		// tighter deadline than the batches it follows.
		asyncCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()

		if err := s.jobHandler.ProcessCrackBatchesComplete(asyncCtx, agentID, payload); err != nil {
			debug.Error("Failed to process crack_batches_complete from agent %d: %v", agentID, err)
		} else {
			debug.Debug("Successfully processed crack_batches_complete from agent %d", agentID)
		}
	}()

	return nil
}

// handleBenchmarkResult processes benchmark result messages from agents
func (s *Service) handleBenchmarkResult(ctx context.Context, agent *models.Agent, msg *Message) error {
	// If no job handler is set, just log and ignore
	if s.jobHandler == nil {
		fmt.Printf("Received benchmark result from agent %d but no job handler set\n", agent.ID)
		return nil
	}

	// Forward to job handler
	return s.jobHandler.ProcessBenchmarkResult(ctx, agent.ID, msg.Payload)
}

// handleHashcatOutput processes hashcat output messages from agents
func (s *Service) handleHashcatOutput(ctx context.Context, agent *models.Agent, msg *Message) error {
	// Process hashcat output asynchronously to avoid blocking the read loop
	go func() {
		var payload struct {
			TaskID    string    `json:"task_id"`
			Output    string    `json:"output"`
			IsError   bool      `json:"is_error"`
			Timestamp time.Time `json:"timestamp"`
		}
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			debug.Error("Failed to unmarshal hashcat output from agent %d: %v", agent.ID, err)
			return
		}

		// Relayed hashcat output, routed through the logger rather than printed
		// directly to stdout.
		//
		// These were fmt.Printf, which bypassed the level gate entirely: one line
		// per status update per running task, unconditionally. On a busy server
		// that is the only thing in the log — it filled the 10 MB stdout.log (and
		// so the 1-hour diagnostic capture window) with routine status JSON while
		// real failures were being dropped by the DEBUG gate. Status goes to
		// Debug; agent-reported errors stay visible at Warning.
		if payload.IsError {
			debug.Warning("[Agent %d][Task %s] hashcat error: %s", agent.ID, payload.TaskID, payload.Output)
		} else {
			debug.Debug("[Agent %d][Task %s] %s", agent.ID, payload.TaskID, payload.Output)
		}

		// TODO: Store output in database or forward to interested parties via SSE
	}()

	return nil
}

// HandleAgentDisconnection handles when an agent disconnects unexpectedly
func (s *Service) HandleAgentDisconnection(ctx context.Context, agentID int) error {
	// Check if we have a job handler
	if s.jobHandler == nil {
		debug.Warning("Agent %d disconnected but no job handler available to mark tasks", agentID)
		return nil
	}

	// Call the job handler to mark tasks as reconnect_pending
	// We use a type assertion to check if the handler supports disconnection handling
	type disconnectionHandler interface {
		HandleAgentDisconnection(ctx context.Context, agentID int) error
	}

	if handler, ok := s.jobHandler.(disconnectionHandler); ok {
		return handler.HandleAgentDisconnection(ctx, agentID)
	}

	debug.Warning("Job handler does not support disconnection handling")
	return nil
}

// handleSyncStarted processes sync started messages from agents
func (s *Service) handleSyncStarted(ctx context.Context, agent *models.Agent, msg *Message) error {
	var payload SyncStartedPayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		return fmt.Errorf("failed to unmarshal sync started: %w", err)
	}

	// Update agent sync status
	agent.SyncStatus = models.AgentSyncStatusInProgress
	agent.SyncStartedAt = sql.NullTime{Time: time.Now(), Valid: true}
	agent.FilesToSync = payload.FilesToSync
	agent.FilesSynced = 0
	agent.SyncError = sql.NullString{Valid: false}

	if err := s.agentService.Update(ctx, agent); err != nil {
		return fmt.Errorf("failed to update agent sync status: %w", err)
	}

	debug.Info("Agent %d started file sync with %d files", agent.ID, payload.FilesToSync)
	return nil
}

// handleSyncCompleted processes sync completed messages from agents
func (s *Service) handleSyncCompleted(ctx context.Context, agent *models.Agent, msg *Message) error {
	var payload SyncCompletedPayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		return fmt.Errorf("failed to unmarshal sync completed: %w", err)
	}

	// Update agent sync status
	agent.SyncStatus = models.AgentSyncStatusCompleted
	agent.SyncCompletedAt = sql.NullTime{Time: time.Now(), Valid: true}
	agent.FilesSynced = payload.FilesSynced
	agent.SyncError = sql.NullString{Valid: false}

	if err := s.agentService.Update(ctx, agent); err != nil {
		return fmt.Errorf("failed to update agent sync status: %w", err)
	}

	debug.Info("Agent %d completed file sync with %d files", agent.ID, payload.FilesSynced)
	return nil
}

// handleSyncFailed processes sync failed messages from agents
func (s *Service) handleSyncFailed(ctx context.Context, agent *models.Agent, msg *Message) error {
	var payload SyncFailedPayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		return fmt.Errorf("failed to unmarshal sync failed: %w", err)
	}

	// Update agent sync status
	agent.SyncStatus = models.AgentSyncStatusFailed
	agent.SyncError = sql.NullString{String: payload.Error, Valid: true}

	if err := s.agentService.Update(ctx, agent); err != nil {
		return fmt.Errorf("failed to update agent sync status: %w", err)
	}

	debug.Error("Agent %d failed file sync: %s", agent.ID, payload.Error)
	return nil
}

// handleSyncProgress processes sync progress messages from agents
func (s *Service) handleSyncProgress(ctx context.Context, agent *models.Agent, msg *Message) error {
	var payload SyncProgressPayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		return fmt.Errorf("failed to unmarshal sync progress: %w", err)
	}

	// Update agent sync progress
	agent.FilesToSync = payload.FilesToSync
	agent.FilesSynced = payload.FilesSynced

	if err := s.agentService.Update(ctx, agent); err != nil {
		return fmt.Errorf("failed to update agent sync progress: %w", err)
	}

	debug.Info("Agent %d sync progress: %d/%d files (%d%%)",
		agent.ID, payload.FilesSynced, payload.FilesToSync, payload.Percentage)
	return nil
}
