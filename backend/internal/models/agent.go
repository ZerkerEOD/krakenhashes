package models

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Agent status constants
const (
	AgentStatusPending  = "pending"
	AgentStatusActive   = "active"
	AgentStatusInactive = "inactive"
	AgentStatusError    = "error"
	AgentStatusDisabled = "disabled"
	// AgentStatusUpdating means the agent is applying a binary auto-update.
	// The scheduler excludes agents in this state so no work is dispatched
	// while the agent is being swapped + restarted by its launcher.
	AgentStatusUpdating = "updating"
)

// Agent sync status constants
const (
	AgentSyncStatusPending    = "pending"
	AgentSyncStatusInProgress = "in_progress"
	AgentSyncStatusCompleted  = "completed"
	AgentSyncStatusFailed     = "failed"
)

// AgentWithTask represents an agent with its current task information
type AgentWithTask struct {
	Agent
	CurrentTask  *JobTask      `json:"currentTask,omitempty"`
	JobExecution *JobExecution `json:"jobExecution,omitempty"`
}

// AgentRuntimeInfo is the live "what is this agent doing / why isn't it doing
// anything" view for the agent detail page: its current task + parent job (if
// running) and the active scheduler diagnostics explaining idleness.
type AgentRuntimeInfo struct {
	CurrentTask  *JobTask               `json:"currentTask,omitempty"`
	JobExecution *JobExecution          `json:"jobExecution,omitempty"`
	Diagnostics  []SchedulingDiagnostic `json:"diagnostics"`
	// RecentFailures holds the agent's recently failed tasks (with their error
	// messages) so the detail page can show that an agent is looping through
	// failing tasks — a state that otherwise reads as "idle" because the agent
	// has no active task between rapid failures and gets no idle diagnostic.
	RecentFailures []JobTask `json:"recentFailures"`
}

// MarshalJSON implements custom JSON marshalling for AgentWithTask.
// This is necessary because Agent has a custom MarshalJSON that would otherwise
// shadow the AgentWithTask's additional fields (CurrentTask, JobExecution).
func (a AgentWithTask) MarshalJSON() ([]byte, error) {
	// First, marshal the embedded Agent to get its JSON representation
	agentJSON, err := a.Agent.MarshalJSON()
	if err != nil {
		return nil, err
	}

	// If no task info, just return the agent JSON
	if a.CurrentTask == nil && a.JobExecution == nil {
		return agentJSON, nil
	}

	// Unmarshal agent JSON into a map so we can add additional fields
	var result map[string]interface{}
	if err := json.Unmarshal(agentJSON, &result); err != nil {
		return nil, err
	}

	// Add CurrentTask if present
	if a.CurrentTask != nil {
		result["currentTask"] = a.CurrentTask
	}

	// Add JobExecution if present
	if a.JobExecution != nil {
		result["jobExecution"] = a.JobExecution
	}

	return json.Marshal(result)
}

// Agent represents a registered agent in the system
type Agent struct {
	ID                  int               `json:"id"`
	Name                string            `json:"name"`
	Status              string            `json:"status"`
	LastError           sql.NullString    `json:"lastError"`
	LastSeen            time.Time         `json:"lastSeen"`
	LastHeartbeat       time.Time         `json:"lastHeartbeat"`
	Version             string            `json:"version"`
	Hardware            Hardware          `json:"hardware"`
	OSInfo              json.RawMessage   `json:"os_info"`
	CreatedByID         uuid.UUID         `json:"createdById"`
	CreatedBy           *User             `json:"createdBy,omitempty"`
	Teams               []Team            `json:"teams,omitempty"`
	CreatedAt           time.Time         `json:"createdAt"`
	UpdatedAt           time.Time         `json:"updatedAt"`
	APIKey              sql.NullString    `json:"-"`
	APIKeyCreatedAt     sql.NullTime      `json:"-"`
	APIKeyLastUsed      sql.NullTime      `json:"-"`
	Metadata            map[string]string `json:"metadata,omitempty"`
	OwnerID             *uuid.UUID        `json:"ownerId,omitempty"`
	OwnerUsername       *string           `json:"ownerUsername,omitempty"` // Populated from a JOIN on owner_id; nil for system/ownerless agents
	ExtraParameters     string            `json:"extraParameters"`
	IsEnabled           bool              `json:"isEnabled"`
	ConsecutiveFailures int               `json:"consecutiveFailures"` // Track consecutive task failures
	// Per-agent benchmark health — distinct from ConsecutiveFailures (which is
	// task-execution-scoped). Used by AttributeBenchmarkFailure → quarantine.
	BenchmarkFailureStreak        int            `json:"benchmarkFailureStreak"`
	BenchmarkDistinctCombosFailed int            `json:"benchmarkDistinctCombosFailed"`
	BenchmarkLastFailureAt        sql.NullTime   `json:"benchmarkLastFailureAt"`
	SchedulingEnabled             bool           `json:"schedulingEnabled"`
	ScheduleTimezone              string         `json:"scheduleTimezone"`
	SyncStatus                    string         `json:"syncStatus"`
	SyncCompletedAt               sql.NullTime   `json:"syncCompletedAt"`
	SyncStartedAt                 sql.NullTime   `json:"syncStartedAt"`
	SyncError                     sql.NullString `json:"syncError"`
	FilesToSync                   int            `json:"filesToSync"`
	FilesSynced                   int            `json:"filesSynced"`
	BinaryVersion                 string         `json:"binaryVersion"`       // Version pattern specifying compatible binaries (e.g., "default", "7.x", "7.1.2")
	JohnBinaryVersion             string         `json:"john_binary_version"` // John the Ripper version pattern (same syntax); BinaryVersion is the hashcat pattern
	// Capabilities is the set of cracking engines this agent has advertised
	// (e.g. ["hashcat"], ["hashcat","john"]). It is the authoritative capability
	// gate: a non-hashcat engine runs on the agent only if listed here. Empty =
	// hashcat-only (fail-closed). Persisted as JSONB in agents.capabilities.
	Capabilities []string `json:"capabilities"`
	// JohnVersion is the version string of the John the Ripper build on this
	// agent (e.g. "1.9.0-jumbo-1"), as probed and reported by the agent. Empty
	// when the agent has no John binary / never reported it. Persisted as
	// agents.john_version (nullable TEXT; SELECTs COALESCE NULL → ""). Display
	// only in this pass — nothing gates scheduling on it.
	JohnVersion string `json:"john_version"`
	// JohnFormats is the set of format names the agent's John build supports
	// (e.g. ["nt","raw-md5"]), scanned from the agents.john_formats JSONB array
	// exactly like Capabilities. Empty = none known. Display only.
	JohnFormats        []string `json:"john_formats"`
	AdminOverrideTeams bool     `json:"adminOverrideTeams"` // When TRUE, uses explicit agent_teams; when FALSE, inherits from owner teams
	// CloudInstanceID marks this agent as an ephemeral cloud worker. Set
	// INSIDE the registration INSERT so no observable agents row ever lacks
	// it. Non-nil changes several behaviors: the agent is locked to one job,
	// skips the full-corpus file sync, is exempt from the offline monitor, and
	// is excluded from the max_agents fairness budget.
	CloudInstanceID *uuid.UUID `json:"cloudInstanceId,omitempty"`
	// Ephemeral marks an agent that enrolled in ephemeral mode (KH_EPHEMERAL),
	// e.g. a disposable Kubernetes burst pod. Set from the registration request.
	// The stale-agent reaper DELETEs such agents once their heartbeat lapses, so
	// dead ephemeral rows don't accumulate. Stable agents (DaemonSet on tagged
	// nodes) leave this false even when sharing a continuous voucher, so they are
	// never reaped. Distinct from CloudInstanceID (cloud agents are soft-retired).
	Ephemeral bool `json:"ephemeral"`
	// RetiredAt soft-retires a finished cloud agent. Preferred over deletion,
	// which NULLs job_tasks.agent_id and destroys cost attribution, and over
	// is_enabled=false, which the compat cache and offline monitor mishandle.
	RetiredAt sql.NullTime `json:"retiredAt,omitempty"`
	// Auto-update lifecycle (see migration 000162). UpdatePending marks a
	// version-stale but busy agent; Status flips to AgentStatusUpdating once
	// it goes idle. TargetVersion/UpdateStartedAt bound the in-flight update;
	// UpdateAttempts/UpdateError/UpdateLastAttemptAt drive retry + give-up.
	UpdatePending       bool           `json:"updatePending"`
	TargetVersion       sql.NullString `json:"targetVersion"`
	UpdateStartedAt     sql.NullTime   `json:"updateStartedAt"`
	UpdateAttempts      int            `json:"updateAttempts"`
	UpdateError         sql.NullString `json:"updateError"`
	UpdateLastAttemptAt sql.NullTime   `json:"updateLastAttemptAt"`
	// Network-share storage tier (feature/network-share-storage, WS5):
	//   full_cache     — download & keep all lists (default; today's behavior)
	//   on_demand      — download per task, LRU-evict under disk pressure
	//   network_direct — read immutable wordlists/rules directly off a mounted share
	// NetworkShareMountPath is the agent-side read-only mount path for
	// network_direct; NetworkShareID optionally links the share config row.
	StorageTier           string     `json:"storageTier"`
	NetworkShareID        *uuid.UUID `json:"networkShareId,omitempty"`
	NetworkShareMountPath string     `json:"networkShareMountPath"`
}

// Storage tiers for the network-share feature.
const (
	StorageTierFullCache     = "full_cache"
	StorageTierOnDemand      = "on_demand"
	StorageTierNetworkDirect = "network_direct"
)

// IsSystemAgent returns true if the agent is owned by the system user (universal agent)
func (a *Agent) IsSystemAgent() bool {
	return IsSystemOwned(a.OwnerID)
}

// Hardware represents the hardware configuration of an agent
type Hardware struct {
	CPUs              []CPU              `json:"cpus"`
	GPUs              []GPU              `json:"gpus"`
	NetworkInterfaces []NetworkInterface `json:"network_interfaces"`
}

// CPU represents a CPU in the agent's hardware
type CPU struct {
	Model       string  `json:"model"`
	Cores       int     `json:"cores"`
	Threads     int     `json:"threads"`
	Frequency   float64 `json:"frequency"`
	Temperature float64 `json:"temperature"`
}

// GPU represents a GPU in the agent's hardware
type GPU struct {
	Vendor      string  `json:"vendor"`
	Model       string  `json:"model"`
	Memory      int64   `json:"memory"`
	Driver      string  `json:"driver"`
	Temperature float64 `json:"temperature"`
	PowerUsage  float64 `json:"powerUsage"`
	Utilization float64 `json:"utilization"`
}

// NetworkInterface represents a network interface in the agent's hardware
type NetworkInterface struct {
	Name      string `json:"name"`
	IPAddress string `json:"ip_address"`
}

// AgentMetrics represents metrics collected from an agent
type AgentMetrics struct {
	ID             int             `json:"id"`
	AgentID        int             `json:"agent_id"`
	CPUUsage       float64         `json:"cpu_usage"`
	MemoryUsage    float64         `json:"memory_usage"`
	GPUUtilization float64         `json:"gpu_utilization"`
	GPUTemp        float64         `json:"gpu_temp"`
	GPUMetrics     json.RawMessage `json:"gpu_metrics"`
	Timestamp      time.Time       `json:"timestamp"`
}

// ScanHardware scans a JSON-encoded hardware string into the Hardware struct
func (a *Agent) ScanHardware(value interface{}) error {
	if value == nil {
		a.Hardware = Hardware{}
		return nil
	}

	switch v := value.(type) {
	case []byte:
		return json.Unmarshal(v, &a.Hardware)
	case string:
		return json.Unmarshal([]byte(v), &a.Hardware)
	default:
		return fmt.Errorf("unsupported type for hardware: %T", value)
	}
}

// Value returns the JSON encoding of Hardware for database storage
func (h Hardware) Value() (driver.Value, error) {
	return json.Marshal(h)
}

// nullStr flattens a sql.NullString to *string (nil when not Valid) so it
// nullStr returns a pointer to ns.String when ns.Valid is true, otherwise nil.
func nullStr(ns sql.NullString) *string {
	if !ns.Valid {
		return nil
	}
	s := ns.String
	return &s
}

// nullTime flattens a sql.NullTime to *time.Time (nil when not Valid) so it
// nullTime converts an sql.NullTime to a *time.Time, returning nil when nt.Valid is false.
// This ensures nullable times are emitted as JSON timestamps or null instead of Go's {Time, Valid} object.
func nullTime(nt sql.NullTime) *time.Time {
	if !nt.Valid {
		return nil
	}
	t := nt.Time
	return &t
}

// MarshalJSON implements custom JSON marshalling for Agent, flattening its
// nullable (sql.NullString/sql.NullTime) fields to string/null or timestamp/null
// so the API never leaks Go's raw {String,Valid}/{Time,Valid} shapes.
func (a Agent) MarshalJSON() ([]byte, error) {
	// Create a struct with explicit fields to avoid embedding issues
	type AgentJSON struct {
		ID                            int               `json:"id"`
		Name                          string            `json:"name"`
		Status                        string            `json:"status"`
		LastError                     *string           `json:"lastError"`
		LastSeen                      time.Time         `json:"lastSeen"`
		LastHeartbeat                 time.Time         `json:"lastHeartbeat"`
		Version                       string            `json:"version"`
		Hardware                      Hardware          `json:"hardware"`
		OSInfo                        json.RawMessage   `json:"os_info"`
		CreatedByID                   uuid.UUID         `json:"createdById"`
		CreatedBy                     *User             `json:"createdBy,omitempty"`
		Teams                         []Team            `json:"teams,omitempty"`
		CreatedAt                     time.Time         `json:"createdAt"`
		UpdatedAt                     time.Time         `json:"updatedAt"`
		Metadata                      map[string]string `json:"metadata,omitempty"`
		OwnerID                       *uuid.UUID        `json:"ownerId,omitempty"`
		OwnerUsername                 *string           `json:"ownerUsername,omitempty"`
		ExtraParameters               string            `json:"extraParameters"`
		IsEnabled                     bool              `json:"isEnabled"`
		IsSystemAgent                 bool              `json:"isSystemAgent"`
		ConsecutiveFailures           int               `json:"consecutiveFailures"`
		BenchmarkFailureStreak        int               `json:"benchmarkFailureStreak"`
		BenchmarkDistinctCombosFailed int               `json:"benchmarkDistinctCombosFailed"`
		BenchmarkLastFailureAt        *time.Time        `json:"benchmarkLastFailureAt"`
		SchedulingEnabled             bool              `json:"schedulingEnabled"`
		ScheduleTimezone              string            `json:"scheduleTimezone"`
		SyncStatus                    string            `json:"syncStatus"`
		SyncCompletedAt               *time.Time        `json:"syncCompletedAt"`
		SyncStartedAt                 *time.Time        `json:"syncStartedAt"`
		SyncError                     *string           `json:"syncError"`
		FilesToSync                   int               `json:"filesToSync"`
		FilesSynced                   int               `json:"filesSynced"`
		BinaryVersion                 string            `json:"binaryVersion"`
		JohnBinaryVersion             string            `json:"john_binary_version"`
		Capabilities                  []string          `json:"capabilities"`
		JohnVersion                   string            `json:"john_version"`
		JohnFormats                   []string          `json:"john_formats"`
		AdminOverrideTeams            bool              `json:"adminOverrideTeams"`
		UpdatePending                 bool              `json:"updatePending"`
		TargetVersion                 *string           `json:"targetVersion"`
		UpdateStartedAt               *time.Time        `json:"updateStartedAt"`
		UpdateAttempts                int               `json:"updateAttempts"`
		UpdateError                   *string           `json:"updateError"`
		UpdateLastAttemptAt           *time.Time        `json:"updateLastAttemptAt"`
		StorageTier                   string            `json:"storageTier"`
		NetworkShareID                *uuid.UUID        `json:"networkShareId,omitempty"`
		NetworkShareMountPath         string            `json:"networkShareMountPath"`
		Ephemeral                     bool              `json:"ephemeral"`
	}

	temp := AgentJSON{
		ID:                            a.ID,
		Name:                          a.Name,
		Status:                        a.Status,
		LastError:                     nullStr(a.LastError),
		LastSeen:                      a.LastSeen,
		LastHeartbeat:                 a.LastHeartbeat,
		Version:                       a.Version,
		Hardware:                      a.Hardware,
		OSInfo:                        a.OSInfo,
		CreatedByID:                   a.CreatedByID,
		CreatedBy:                     a.CreatedBy,
		Teams:                         a.Teams,
		CreatedAt:                     a.CreatedAt,
		UpdatedAt:                     a.UpdatedAt,
		Metadata:                      a.Metadata,
		OwnerID:                       a.OwnerID,
		OwnerUsername:                 a.OwnerUsername,
		ExtraParameters:               a.ExtraParameters,
		IsEnabled:                     a.IsEnabled,
		IsSystemAgent:                 a.IsSystemAgent(),
		ConsecutiveFailures:           a.ConsecutiveFailures,
		BenchmarkFailureStreak:        a.BenchmarkFailureStreak,
		BenchmarkDistinctCombosFailed: a.BenchmarkDistinctCombosFailed,
		BenchmarkLastFailureAt:        nullTime(a.BenchmarkLastFailureAt),
		SchedulingEnabled:             a.SchedulingEnabled,
		ScheduleTimezone:              a.ScheduleTimezone,
		SyncStatus:                    a.SyncStatus,
		SyncCompletedAt:               nullTime(a.SyncCompletedAt),
		SyncStartedAt:                 nullTime(a.SyncStartedAt),
		SyncError:                     nullStr(a.SyncError),
		FilesToSync:                   a.FilesToSync,
		FilesSynced:                   a.FilesSynced,
		BinaryVersion:                 a.BinaryVersion,
		JohnBinaryVersion:             a.JohnBinaryVersion,
		Capabilities:                  a.Capabilities,
		JohnVersion:                   a.JohnVersion,
		JohnFormats:                   a.JohnFormats,
		AdminOverrideTeams:            a.AdminOverrideTeams,
		UpdatePending:                 a.UpdatePending,
		TargetVersion:                 nullStr(a.TargetVersion),
		UpdateStartedAt:               nullTime(a.UpdateStartedAt),
		UpdateAttempts:                a.UpdateAttempts,
		UpdateError:                   nullStr(a.UpdateError),
		UpdateLastAttemptAt:           nullTime(a.UpdateLastAttemptAt),
		StorageTier:                   a.StorageTier,
		NetworkShareID:                a.NetworkShareID,
		NetworkShareMountPath:         a.NetworkShareMountPath,
		Ephemeral:                     a.Ephemeral,
	}

	return json.Marshal(temp)
}

// RevokedAgent is the read model for the Revoked tab of agent management.
type RevokedAgent struct {
	ID                int            `json:"id"`
	Name              string         `json:"name"`
	Status            string         `json:"status"`
	Version           string         `json:"version"`
	LastHeartbeat     time.Time      `json:"lastHeartbeat"`
	CreatedAt         time.Time      `json:"createdAt"`
	RevokedAt         sql.NullTime   `json:"revokedAt"`
	ClientCertSerial  sql.NullString `json:"clientCertSerial"`
	RevokedByUsername sql.NullString `json:"revokedByUsername"`
}
