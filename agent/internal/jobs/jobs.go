package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ZerkerEOD/krakenhashes/agent/internal/config"
	filesync "github.com/ZerkerEOD/krakenhashes/agent/internal/sync"
	"github.com/ZerkerEOD/krakenhashes/agent/pkg/console"
	"github.com/ZerkerEOD/krakenhashes/agent/pkg/debug"
)

// JobManager manages job execution on the agent
type JobManager struct {
	// executor is the default/primary executor (real hashcat, or the mock in
	// test mode). It is also the one registered under the "hashcat" engine and
	// is used for all task-lifecycle operations that are NOT keyed by engine
	// (StopTask, ForceCleanup, outfile protocol, benchmark speed tests). Keeping
	// it means the hashcat path is byte-for-byte unchanged.
	executor ExecutorInterface
	// executors maps a NORMALIZED engine string (see normalizeEngine) to the
	// executor that runs that engine's tasks. ExecuteTask selects from here so a
	// task runs on the executor for assignment.Engine. In the real path this is
	// {"hashcat": hashcatExec, "john": johnPlaceholder}; in test mode every
	// engine maps to the single mock so engine routing can be exercised without
	// real hashcat or a real John binary.
	executors                    map[string]ExecutorInterface
	config                       *config.Config
	statusCallback               func(*JobStatus)                                 // Callback for status updates (synchronous)
	crackCallback                func(*CrackBatch)                                // Callback for crack batches (asynchronous)
	crackBatchesCompleteCallback func(*CrackBatchesComplete)                      // Callback to signal all crack batches sent
	progressCallback             func(*JobProgress)                               // Legacy callback (deprecated, use statusCallback/crackCallback)
	outputCallback               func(taskID string, output string, isError bool) // Callback for sending output via websocket
	// taskLoadingCallback reports pre-first-progress liveness ("task_loading")
	// while ProcessJobAssignment prepares a task (downloading wordlists/rules/
	// binary, verifying, decompressing, benchmarking). It bumps the task's
	// last_activity_at on the backend so the sweeper's startup-grace window
	// isn't tripped during a long (15-40GB) pull, and carries a phase string
	// for the admin UI. Nil until wired; always emit via emitTaskLoading.
	taskLoadingCallback func(taskID, phase, fileName string, bytesDone, bytesTotal int64)
	fileSync            *filesync.FileSync
	hwMonitor           HardwareMonitor // Interface for hardware monitor

	// ACK waiting callback for completion acknowledgment (GH Issue #12)
	// Parameters: taskID, resend function
	// Returns: true if ACK received, false if timeout/retries exhausted
	ackWaitCallback func(taskID string, resendFunc func() error) bool

	// Job state
	mutex             sync.RWMutex
	activeJobs        map[string]*JobExecution
	benchmarkCache    map[string]*BenchmarkResult
	lastCompletedTask *CompletedTaskInfo // Cache last completed task for reconnection

	// Explicit state machine for reliable state tracking
	// This prevents race conditions from deferred cleanup
	stateManager *TaskStateManager

	// shuttingDown is set to true the instant graceful shutdown
	// begins, so any new task_assignment messages arriving on the WS
	// after this point are refused. Without this gate, the backend's
	// scheduler-v2 cycle (3s tick) can race the shutdown sequence and
	// push a new task into the window between "we told the backend we're
	// going down" and "our WS actually closed." The agent would happily
	// start hashcat on the new task and then leave it orphaned.
	shuttingDown atomic.Bool

	// mapReady flips true once the startup MD5 file map (PopulateHashCache)
	// has finished. ProcessJobAssignment refuses work until then so a job's
	// per-file MD5 pre-flight (ensureRules/ensureWordlists) is a warm-cache
	// check instead of a cold multi-GB re-hash on the critical path. The
	// refusal is reported as a rejection (not a failure) so the backend
	// re-dispatches the chunk once the map is ready (GH #61).
	mapReady atomic.Bool

	// Storage tier config, pushed by the backend via config_update (network-share
	// feature). storageTier is full_cache | on_demand | network_direct;
	// networkShareMountPath is the agent-side read-only mount for network_direct.
	// Guarded by mutex; read on the task ensure* path.
	storageTier           string
	networkShareMountPath string
}

// HardwareMonitor interface for device management
type HardwareMonitor interface {
	GetEnabledDeviceFlags() string
	HasEnabledDevices() bool
}

// JobExecution represents an active job execution
type JobExecution struct {
	Assignment   *JobTaskAssignment
	Process      *HashcatProcess
	StartTime    time.Time
	LastProgress *JobProgress
	Status       string
}

// BenchmarkResult stores benchmark results
type BenchmarkResult struct {
	HashType   int
	AttackMode int
	Speed      int64
	Timestamp  time.Time
}

// CompletedTaskInfo stores all progress data needed for reconnection
// Used to report completion status if agent reconnects after task finished
type CompletedTaskInfo struct {
	TaskID string
	JobID  string
	// Progress fields - copy from LastProgress
	KeyspaceProcessed      int64
	EffectiveProgress      int64
	ProgressPercent        float64
	TotalEffectiveKeyspace *int64
	HashRate               int64
	CrackedCount           int
	AllHashesCracked       bool
	// Status fields
	Status       string // "completed", "failed", or "running"
	ErrorMessage string
	CompletedAt  time.Time
}

// Cracking engines the agent can route a task to. These mirror the backend's
// engine values on the wire. The agent module cannot import the backend's
// models package, so the canonical strings live here as local constants.
const (
	engineHashcat = "hashcat"
	engineJohn    = "john"
)

// normalizeEngine maps a task/benchmark engine string to its canonical form.
//
// An EMPTY engine means hashcat. The backend omits the engine field for hashcat
// jobs (json `omitempty`), and every pre-John assignment carries no engine at
// all, so empty MUST resolve to hashcat or existing hashcat work would break.
// The value is also trimmed and lower-cased so minor wire variations still land
// on a known engine; an unrecognized non-empty value is returned as-is so the
// caller (executorForEngine) can fail safe rather than mis-route it.
func normalizeEngine(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return engineHashcat
	}
	return s
}

// ExecutorInterface defines the methods needed by JobManager
type ExecutorInterface interface {
	SetOutputCallback(callback func(taskID string, output string, isError bool))
	SetOrphanCallback(callback func(pid int, attemptedTaskID string, fromOurAgent bool))
	SetDeviceFlagsCallback(callback func() string)
	SetAgentExtraParams(params string)
	ExecuteTask(ctx context.Context, assignment *JobTaskAssignment) (*HashcatProcess, error)
	StopTask(taskID string) error
	GetTaskProgress(taskID string) (*JobProgress, error)
	GetActiveTaskIDs() []string
	ForceCleanup() error
	RunSpeedTest(ctx context.Context, assignment *JobTaskAssignment, testDuration int, minStatusUpdates int) (int64, []DeviceSpeed, int64, int64, error)
	// Outfile acknowledgment protocol methods
	RetransmitOutfile(taskID string) ([]CrackedHash, error)
	DeleteOutfile(taskID string) error
	GetPendingOutfiles() (taskIDs []string, currentTaskID string, err error)
	GetOutfileLineCount(taskID string) (int64, error)
}

// NewJobManager creates a new job manager
func NewJobManager(cfg *config.Config, progressCallback func(*JobProgress), hwMonitor HardwareMonitor) *JobManager {
	return NewJobManagerWithExecutor(cfg, progressCallback, hwMonitor, false)
}

// NewJobManagerWithExecutor creates a new job manager with a specific executor type
func NewJobManagerWithExecutor(cfg *config.Config, progressCallback func(*JobProgress), hwMonitor HardwareMonitor, testMode bool) *JobManager {
	dataDir := cfg.DataDirectory

	var executor ExecutorInterface
	executors := make(map[string]ExecutorInterface)

	if testMode {
		// Create mock executor for testing
		mockExec := NewMockHashcatExecutor(dataDir)
		mockExec.SetAgentExtraParams(cfg.HashcatExtraParams)
		if hwMonitor != nil {
			mockExec.SetDeviceFlagsCallback(func() string {
				return hwMonitor.GetEnabledDeviceFlags()
			})
		}
		executor = mockExec
		// In test mode EVERY engine routes to the mock, so engine selection can
		// be exercised end-to-end without real hashcat or a real John binary. A
		// "john" task in test mode is SIMULATED by the mock — it must never hit
		// the inert John placeholder (which only exists on the real path).
		executors[engineHashcat] = mockExec
		executors[engineJohn] = mockExec
	} else {
		// Create real hashcat executor
		hashcatExec := NewHashcatExecutor(dataDir)
		hashcatExec.SetAgentExtraParams(cfg.HashcatExtraParams)
		// John executor (real, Phase 3). The backend now accepts John jobs once
		// a verified John binary is registered, and this executor runs them when
		// an engine=john task is dispatched to an agent that advertises the
		// "john" capability. Engine routing targets it by engine id.
		johnExec := NewJohnExecutor(dataDir)
		// NOTE: SetAgentExtraParams is deliberately NOT called on johnExec — the
		// agent's extra params are hashcat flags (cfg.HashcatExtraParams) and are
		// John-inappropriate.
		if hwMonitor != nil {
			hashcatExec.SetDeviceFlagsCallback(func() string {
				return hwMonitor.GetEnabledDeviceFlags()
			})
			// Close the 3b device-flags gap for John: wire the same callback so
			// John is ready for device flags when OpenCL compute lands (Package F
			// OpenCL). On the CPU path John's callback returns "" (no device
			// flags), so this is a no-op for today's CPU-only John benchmark and
			// execution.
			johnExec.SetDeviceFlagsCallback(func() string {
				return hwMonitor.GetEnabledDeviceFlags()
			})
		}
		executor = hashcatExec
		executors[engineHashcat] = hashcatExec
		executors[engineJohn] = johnExec
	}

	return &JobManager{
		executor:         executor,
		executors:        executors,
		config:           cfg,
		progressCallback: progressCallback,
		hwMonitor:        hwMonitor,
		activeJobs:       make(map[string]*JobExecution),
		benchmarkCache:   make(map[string]*BenchmarkResult),
		stateManager:     NewTaskStateManager(),
	}
}

// executorForEngine returns the executor that should run a task for the given
// engine string (empty => hashcat, see normalizeEngine). If no executor is
// registered for the normalized engine — which should not happen, since the
// constructor registers both hashcat and john — it FAILS SAFE to the default
// executor rather than returning a nil that would panic the dispatch path. The
// default executor's ExecuteTask then surfaces a clear error for a genuinely
// unknown engine instead of crashing the agent.
func (jm *JobManager) executorForEngine(engine string) ExecutorInterface {
	if ex, ok := jm.executors[normalizeEngine(engine)]; ok && ex != nil {
		return ex
	}
	return jm.executor
}

// executorForTask resolves the executor that owns an ACTIVE task by looking up
// its engine in activeJobs. It is used by the per-task lifecycle ops that are
// handed only a taskID (the outfile acknowledgment protocol: retransmit, delete,
// line-count) so a John task's operation reaches the John executor.
//
// If the task is no longer in activeJobs — e.g. a retransmit/delete arriving
// after the job already left activeJobs — it FALLS BACK to the default executor.
// That fallback is safe for the outfile protocol: every engine shares the one
// outfile directory and the identical hash:plain outfile format, so the default
// (hashcat) executor reads, counts, and deletes a John task's outfile correctly.
//
// The activeJobs read is taken under the mutex and released before the caller
// touches the returned executor, so the lock is never held across the executor
// call (executorForEngine itself reads only constructor-set maps and takes no
// lock).
func (jm *JobManager) executorForTask(taskID string) ExecutorInterface {
	jm.mutex.RLock()
	je, exists := jm.activeJobs[taskID]
	var engine string
	if exists && je != nil && je.Assignment != nil {
		engine = je.Assignment.Engine
	}
	jm.mutex.RUnlock()

	if !exists {
		return jm.executor
	}
	return jm.executorForEngine(engine)
}

// distinctExecutors returns every unique executor the manager owns: the default
// executor first, then every value in the engine map, deduplicated by identity
// (each implementation is pointer-backed, so equal interface values are the same
// executor). Operations that must reach ALL engines — ForceCleanup, the
// callback/param fan-out, and the GetPendingOutfiles running-task union —
// iterate this so a John task's executor is not skipped. On the hashcat-only
// real path, and in test mode where every engine maps to the single mock, this
// returns exactly one executor, so those operations behave exactly as before.
//
// No lock is taken: jm.executor and jm.executors are set once in the constructor
// and never mutated.
func (jm *JobManager) distinctExecutors() []ExecutorInterface {
	seen := make(map[ExecutorInterface]struct{}, len(jm.executors)+1)
	out := make([]ExecutorInterface, 0, len(jm.executors)+1)
	add := func(ex ExecutorInterface) {
		if ex == nil {
			return
		}
		if _, ok := seen[ex]; ok {
			return
		}
		seen[ex] = struct{}{}
		out = append(out, ex)
	}
	add(jm.executor)
	for _, ex := range jm.executors {
		add(ex)
	}
	return out
}

// SetFileSync sets the file sync handler for downloading hashlists
func (jm *JobManager) SetFileSync(fileSync *filesync.FileSync) {
	jm.mutex.Lock()
	defer jm.mutex.Unlock()
	jm.fileSync = fileSync
}

// SetOutputCallback sets the callback for sending output via websocket
func (jm *JobManager) SetOutputCallback(callback func(taskID string, output string, isError bool)) {
	jm.outputCallback = callback
	// Pass it through to EVERY distinct executor so a John task's output reaches
	// the John executor too. For the hashcat/default executor this is identical
	// to the previous single call.
	for _, ex := range jm.distinctExecutors() {
		ex.SetOutputCallback(callback)
	}
}

// SetOrphanCallback sets the callback fired when an orphaned hashcat PID is
// detected and reconciled by the executor. The callback is expected to send
// an audit notification to the backend.
func (jm *JobManager) SetOrphanCallback(callback func(pid int, attemptedTaskID string, fromOurAgent bool)) {
	// Fan out to EVERY distinct executor so orphan reconciliation works for the
	// John executor too; identical behavior for the default/hashcat executor.
	for _, ex := range jm.distinctExecutors() {
		ex.SetOrphanCallback(callback)
	}
}

// GetCurrentTaskStatus returns information about the currently running or completed task
// Returns nil if there is no active task and no cached completion
// Uses explicit state machine for reliable state tracking
func (jm *JobManager) GetCurrentTaskStatus() *CompletedTaskInfo {
	// Check state machine first - this is the source of truth
	state, taskID := jm.stateManager.GetState()

	// If state is idle, check for cached completion or pending completion
	if state == TaskStateIdle {
		// Check for pending completion that needs to be resolved
		if pending, pendingID := jm.stateManager.GetCompletionPending(); pending {
			debug.Info("GetCurrentTaskStatus: returning pending completion for task %s", pendingID)
			jm.mutex.RLock()
			defer jm.mutex.RUnlock()
			if jm.lastCompletedTask != nil && jm.lastCompletedTask.TaskID == pendingID {
				return jm.lastCompletedTask
			}
			// Return minimal pending completion info
			return &CompletedTaskInfo{
				TaskID: pendingID,
				Status: "completed",
			}
		}

		// Return cached completion if exists (no timeout - cache indefinitely until cleared)
		jm.mutex.RLock()
		defer jm.mutex.RUnlock()
		return jm.lastCompletedTask // nil if no cached task
	}

	// State is not idle - we have an active task
	jm.mutex.RLock()
	defer jm.mutex.RUnlock()

	// Get execution from activeJobs using the task ID from state manager
	if execution, exists := jm.activeJobs[taskID]; exists {
		info := &CompletedTaskInfo{
			TaskID: taskID,
			Status: state.String(),
		}
		if execution.Assignment != nil {
			info.JobID = execution.Assignment.JobExecutionID
		}
		if execution.LastProgress != nil {
			info.KeyspaceProcessed = execution.LastProgress.KeyspaceProcessed
			info.EffectiveProgress = execution.LastProgress.EffectiveProgress
			info.ProgressPercent = execution.LastProgress.ProgressPercent
			info.TotalEffectiveKeyspace = execution.LastProgress.TotalEffectiveKeyspace
			info.HashRate = execution.LastProgress.HashRate
			info.CrackedCount = execution.LastProgress.CrackedCount
			info.AllHashesCracked = execution.LastProgress.AllHashesCracked
		}
		return info
	}

	// State says we have a task but it's not in activeJobs - inconsistent state
	// This shouldn't happen with proper state management, log warning
	debug.Warning("GetCurrentTaskStatus: state=%s taskID=%s but not in activeJobs", state, taskID)
	return nil
}

// ClearLastCompletedTask clears the last completed task info
// Called after backend acknowledges receipt of completion status
func (jm *JobManager) ClearLastCompletedTask() {
	jm.mutex.Lock()
	defer jm.mutex.Unlock()
	jm.lastCompletedTask = nil
	// Also clear any pending completion flag
	jm.stateManager.ClearCompletionPending()
}

// GetState returns the current task state and task ID
func (jm *JobManager) GetState() (TaskState, string) {
	return jm.stateManager.GetState()
}

// GetStateInfo returns full state information including timing
func (jm *JobManager) GetStateInfo() (TaskState, string, time.Time) {
	return jm.stateManager.GetStateInfo()
}

// SetCompletionPending marks a task completion as pending ACK resolution
func (jm *JobManager) SetCompletionPending(taskID string) {
	jm.stateManager.SetCompletionPending(taskID)
}

// GetCompletionPending returns the pending completion status
func (jm *JobManager) GetCompletionPending() (bool, string) {
	return jm.stateManager.GetCompletionPending()
}

// TransitionToIdle forces transition to idle state (for recovery scenarios)
func (jm *JobManager) TransitionToIdle() {
	jm.stateManager.TransitionTo(TaskStateIdle, "")
}

// SetProgressCallback sets the progress callback function (deprecated)
func (jm *JobManager) SetProgressCallback(callback func(*JobProgress)) {
	jm.mutex.Lock()
	defer jm.mutex.Unlock()
	jm.progressCallback = callback
}

// SetStatusCallback sets the status callback function
func (jm *JobManager) SetStatusCallback(callback func(*JobStatus)) {
	jm.mutex.Lock()
	defer jm.mutex.Unlock()
	jm.statusCallback = callback
}

// SetCrackCallback sets the crack callback function
func (jm *JobManager) SetCrackCallback(callback func(*CrackBatch)) {
	jm.mutex.Lock()
	defer jm.mutex.Unlock()
	jm.crackCallback = callback
}

// SetCrackBatchesCompleteCallback sets the callback for crack batches complete signal
func (jm *JobManager) SetCrackBatchesCompleteCallback(callback func(*CrackBatchesComplete)) {
	jm.mutex.Lock()
	defer jm.mutex.Unlock()
	jm.crackBatchesCompleteCallback = callback
}

// SetAckWaitCallback sets the callback for waiting for completion ACK (GH Issue #12)
func (jm *JobManager) SetAckWaitCallback(callback func(taskID string, resendFunc func() error) bool) {
	jm.mutex.Lock()
	defer jm.mutex.Unlock()
	jm.ackWaitCallback = callback
}

// SetTaskLoadingCallback sets the callback that reports pre-first-progress
// task liveness ("task_loading") to the backend during ProcessJobAssignment.
func (jm *JobManager) SetTaskLoadingCallback(callback func(taskID, phase, fileName string, bytesDone, bytesTotal int64)) {
	jm.mutex.Lock()
	defer jm.mutex.Unlock()
	jm.taskLoadingCallback = callback
}

// SetStorageConfig records the agent's storage tier + network-share mount path
// (pushed by the backend via config_update). Empty tier means full_cache.
func (jm *JobManager) SetStorageConfig(tier, mountPath string) {
	jm.mutex.Lock()
	defer jm.mutex.Unlock()
	jm.storageTier = tier
	jm.networkShareMountPath = mountPath
}

// StorageTier returns the active tier, defaulting to full_cache.
func (jm *JobManager) StorageTier() string {
	jm.mutex.RLock()
	defer jm.mutex.RUnlock()
	if jm.storageTier == "" {
		return "full_cache"
	}
	return jm.storageTier
}

// NetworkShareMountPath returns the configured network_direct mount path.
func (jm *JobManager) NetworkShareMountPath() string {
	jm.mutex.RLock()
	defer jm.mutex.RUnlock()
	return jm.networkShareMountPath
}

// immutableFileBase returns the base directory for reading immutable
// wordlist/rule files. For network_direct it is the configured read-only share
// mount; for all other tiers it is the local data directory (files arrive over
// HTTP). Falls back to the data dir if network_direct is set without a mount
// path (misconfiguration — the task will then fail its verify and be rejected).
func (jm *JobManager) immutableFileBase() string {
	if jm.StorageTier() == "network_direct" {
		if mp := jm.NetworkShareMountPath(); mp != "" {
			return mp
		}
	}
	return jm.config.DataDirectory
}

// ImmutableFileBase is the exported accessor for immutableFileBase, so callers
// outside this package (the benchmark pre-flight in the agent connection layer)
// can stamp JobTaskAssignment.ImmutableFileBase the same way ExecuteTask does —
// otherwise a network_direct benchmark falls back to the local data dir and
// fails on a clean agent that has no local wordlist/rule copies.
func (jm *JobManager) ImmutableFileBase() string {
	return jm.immutableFileBase()
}

// shareStatTimeout bounds a single os.Stat against the network_direct mount so a
// hung/high-latency share rejects the task fast (→ re-dispatch) instead of
// hanging the ensure* prep chain.
const shareStatTimeout = 5 * time.Second

// statWithTimeout runs os.Stat on a goroutine and gives up after d, so a hung
// mount cannot block the caller. On a truly hung hard mount the inner goroutine
// stays blocked on the syscall (one per timed-out call) — acceptable versus
// freezing task prep; soft mounts (the documented default) return on their own
// timeo. The buffered channel lets a late result be discarded without leaking.
func statWithTimeout(path string, d time.Duration) (os.FileInfo, error) {
	type statResult struct {
		info os.FileInfo
		err  error
	}
	ch := make(chan statResult, 1)
	go func() {
		info, err := os.Stat(path)
		ch <- statResult{info, err}
	}()
	select {
	case r := <-ch:
		return r.info, r.err
	case <-time.After(d):
		return nil, fmt.Errorf("stat %q timed out after %s (mount slow or unreachable)", path, d)
	}
}

// verifyImmutableFiles checks that each referenced wordlist/rule file exists on
// the network_direct mount, without downloading (the share is server-written,
// read-only to the agent). A missing file returns an error so the connection
// layer rejects the task and the scheduler re-dispatches it elsewhere — never a
// crash. Client wordlists (wordlists/clients/...) are skipped: they always come
// over HTTP, even on network_direct. Each stat is bounded so a hung/slow mount
// rejects fast rather than hanging prep.
func (jm *JobManager) verifyImmutableFiles(paths []string, kind string) error {
	base := jm.immutableFileBase()
	for _, p := range paths {
		if strings.HasPrefix(p, "wordlists/clients/") {
			continue
		}
		full, err := resolveDataPath(base, p)
		if err != nil {
			return fmt.Errorf("rejecting %s path %q: %w", kind, p, err)
		}
		if info, statErr := statWithTimeout(full, shareStatTimeout); statErr != nil || info.Size() == 0 {
			return fmt.Errorf("%s: %s %q not readable on the mount (base %q): %v", ShareNotReadyMarker, kind, p, base, statErr)
		}
	}
	return nil
}

// onDemandTargetFreeBytes is the free-space target the on_demand tier evicts
// toward, configurable via KH_AGENT_ONDEMAND_TARGET_FREE_GB (default 20 GiB).
func onDemandTargetFreeBytes() uint64 {
	gb := 20
	if v := os.Getenv("KH_AGENT_ONDEMAND_TARGET_FREE_GB"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			gb = n
		}
	}
	return uint64(gb) << 30
}

// evictOnDemandCache frees disk for the on_demand tier by deleting
// least-recently-used (by mtime) wordlist/rule files that are neither needed by
// the incoming task nor referenced by a running task. No-op for other tiers or
// when free space is already above the target. Never evicts client wordlists,
// the global potfile, or ephemeral filtered lists. Best effort — logged, not
// fatal; a genuinely too-small disk still surfaces via the download disk guard.
func (jm *JobManager) evictOnDemandCache(taskPaths []string) {
	if jm.StorageTier() != "on_demand" {
		return
	}
	target := onDemandTargetFreeBytes()
	if free, ok := availableDiskBytes(jm.config.DataDirectory); !ok || free >= target {
		return
	}

	// Protected set: the incoming task's files + every active task's files.
	protected := make(map[string]bool)
	for _, p := range taskPaths {
		protected[filepath.ToSlash(p)] = true
	}
	jm.mutex.RLock()
	for _, je := range jm.activeJobs {
		if je == nil || je.Assignment == nil {
			continue
		}
		for _, p := range je.Assignment.WordlistPaths {
			protected[filepath.ToSlash(p)] = true
		}
		for _, p := range je.Assignment.RulePaths {
			protected[filepath.ToSlash(p)] = true
		}
	}
	jm.mutex.RUnlock()

	type cand struct {
		path  string
		rel   string
		size  int64
		mtime time.Time
	}
	var cands []cand
	for _, sub := range []string{"wordlists", "rules"} {
		base := filepath.Join(jm.config.DataDirectory, sub)
		_ = filepath.Walk(base, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return nil
			}
			rel, rErr := filepath.Rel(jm.config.DataDirectory, path)
			if rErr != nil {
				return nil
			}
			rel = filepath.ToSlash(rel)
			if protected[rel] {
				return nil
			}
			if strings.Contains(rel, "/clients/") || strings.HasSuffix(rel, "custom/potfile.txt") {
				return nil
			}
			if strings.HasPrefix(filepath.Base(rel), ephemeralWordlistPrefix) {
				return nil
			}
			cands = append(cands, cand{path: path, rel: rel, size: info.Size(), mtime: info.ModTime()})
			return nil
		})
	}
	// Oldest mtime first (LRU by mtime — atime is unreliable/disabled on most mounts).
	sort.Slice(cands, func(i, j int) bool { return cands[i].mtime.Before(cands[j].mtime) })

	for _, c := range cands {
		if free, ok := availableDiskBytes(jm.config.DataDirectory); ok && free >= target {
			break
		}
		if err := os.Remove(c.path); err != nil {
			debug.Warning("on_demand evict: could not remove %s: %v", c.rel, err)
			continue
		}
		debug.Info("on_demand evict: removed LRU %s (%d bytes) to free space for new lists", c.rel, c.size)
	}
}

// emitTaskLoading fires the task_loading callback if one is wired. Safe to
// call when no callback is set (older wiring / tests) — it no-ops. The
// backend bumps last_activity_at on receipt so a long prep isn't evicted.
func (jm *JobManager) emitTaskLoading(taskID, phase, fileName string, bytesDone, bytesTotal int64) {
	jm.mutex.RLock()
	cb := jm.taskLoadingCallback
	jm.mutex.RUnlock()
	if cb != nil {
		cb(taskID, phase, fileName, bytesDone, bytesTotal)
	}
}

// BeginShutdown flips the shutting-down flag so any subsequent
// ProcessJobAssignment calls refuse the assignment. Idempotent.
// Called from main.go's shutdown sequence BEFORE the WS notification
// fires, so we don't accept work we have no intention of running.
func (jm *JobManager) BeginShutdown() {
	jm.shuttingDown.Store(true)
}

// mapNotReadyMarker is embedded in the ProcessJobAssignment error when a task
// arrives before the startup MD5 map is built. connection.readPump matches on
// it to send a task_assignment_rejected (re-dispatch) frame rather than failing
// the task. Keep in sync with the check in connection.go.
const mapNotReadyMarker = "file map not ready"

// ShareNotReadyMarker is embedded in the ProcessJobAssignment error when a
// network_direct agent can't read a required wordlist/rule off its share mount
// (the mount is down, or the file isn't there yet). connection.readPump matches
// on it to send a task_assignment_rejected (re-dispatch elsewhere) frame rather
// than failing the job — a down mount is transient, not a task failure. Keep in
// sync with the check in connection.go.
const ShareNotReadyMarker = "network share not ready"

// MarkFileMapReady lets ProcessJobAssignment start accepting work. Called once
// the startup MD5 map has been built (or its build has been abandoned, so the
// agent still fails open to the per-task sync rather than locking up).
func (jm *JobManager) MarkFileMapReady() {
	jm.mapReady.Store(true)
}

// FileMapReady reports whether the startup MD5 map has been built.
func (jm *JobManager) FileMapReady() bool {
	return jm.mapReady.Load()
}

// minTaskFreeDiskBytes is the headroom the agent requires on its data volume
// before accepting a task. Hashcat streams cracks to stdout (potfile disabled),
// but session/restore/temp files and any just-in-time file sync still need
// room; refusing below this avoids a mid-run "no space left on device".
const minTaskFreeDiskBytes = 512 * 1024 * 1024 // 512 MiB

// ProcessJobAssignment processes a job assignment from the backend
func (jm *JobManager) ProcessJobAssignment(ctx context.Context, assignmentData []byte) error {
	// Refuse new work once shutdown has begun. The caller in
	// connection.readPump translates this error into a
	// task_assignment_rejected WS frame so the backend can re-dispatch
	// the chunk to a different agent instead of waiting for the heartbeat
	// timeout to kick in.
	if jm.shuttingDown.Load() {
		return fmt.Errorf("agent is shutting down — refusing task assignment")
	}

	// Refuse work until the startup MD5 map is built. This is a short window
	// right after connect; refusing (rather than running the pre-flight against
	// a cold cache) keeps the first job's file verification off the multi-GB
	// hashing path. The connection layer turns this specific error into a
	// task_assignment_rejected so the backend re-dispatches (GH #61).
	if !jm.mapReady.Load() {
		return fmt.Errorf("agent %s — refusing task assignment until the startup file sync completes", mapNotReadyMarker)
	}

	// DEBUG: Log raw JSON received
	debug.Info("Received task assignment JSON: %s", string(assignmentData))

	var assignment JobTaskAssignment
	err := json.Unmarshal(assignmentData, &assignment)
	if err != nil {
		return fmt.Errorf("failed to unmarshal job assignment: %w", err)
	}

	// DEBUG: Log increment values after unmarshaling
	debug.Info("Unmarshaled increment values - Mode: %s, Min: %v, Max: %v",
		assignment.IncrementMode, assignment.IncrementMin, assignment.IncrementMax)

	// Processing is already shown by "Task received" message
	debug.Info("Hashlist ID: %d, Hashlist Path: %s", assignment.HashlistID, assignment.HashlistPath)
	debug.Info("Wordlist paths: %v", assignment.WordlistPaths)
	debug.Info("Rule paths: %v", assignment.RulePaths)
	debug.Info("Attack mode: %d, Hash type: %d", assignment.AttackMode, assignment.HashType)

	// Check if any task is already running (agent runs one task at a time)
	// This is defense in depth - prevents concurrent task execution even if server has a bug
	jm.mutex.RLock()
	if len(jm.activeJobs) > 0 {
		// Get info about existing task for logging
		var existingTaskID string
		for taskID := range jm.activeJobs {
			existingTaskID = taskID
			break
		}
		jm.mutex.RUnlock()
		return fmt.Errorf("cannot accept task %s: already running task %s", assignment.TaskID, existingTaskID)
	}
	jm.mutex.RUnlock()

	// Pre-first-progress liveness. The ensure* chain below downloads and
	// verifies wordlists/rules/binary (a 15-40GB pull can take many minutes)
	// and runs the benchmark — all before hashcat starts, so no job_progress
	// is emitted and the task's last_activity_at would otherwise go stale and
	// be evicted mid-prep. Emit task_loading immediately and on a ticker so
	// the backend refreshes last_activity_at (keeping the task inside its
	// startup-grace window) and can surface the current phase. The ticker
	// stops the instant this function returns (execution started); from there
	// hashcat's autotune/first-progress are covered by the startup grace.
	var prepPhase atomic.Value
	prepPhase.Store("downloading")
	jm.emitTaskLoading(assignment.TaskID, "downloading", "", 0, 0)
	loadingDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-loadingDone:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				phase, _ := prepPhase.Load().(string)
				jm.emitTaskLoading(assignment.TaskID, phase, "", 0, 0)
			}
		}
	}()
	defer close(loadingDone)

	// on_demand tier: evict least-recently-used cached wordlists/rules (not
	// needed by this or any running task) to make room before downloading this
	// task's files. No-op for full_cache/network_direct.
	jm.evictOnDemandCache(append(append([]string{}, assignment.WordlistPaths...), assignment.RulePaths...))

	// Ensure hashlist is available before proceeding
	err = jm.ensureHashlist(ctx, &assignment)
	if err != nil {
		return fmt.Errorf("failed to ensure hashlist: %w", err)
	}

	// Ensure rule files are available. Rules are stacked (multiple -r flags)
	// but never split. They used to be assumed present via the connect-time
	// inventory sync, but that only fires on (re)connect — so a rule uploaded
	// or edited while the agent is running was invisible until restart and the
	// job failed (GH #61). Verify each against the server's expected MD5 and
	// download anything missing or stale, here at dispatch time.
	err = jm.ensureRules(ctx, &assignment)
	if err != nil {
		return fmt.Errorf("failed to ensure rules: %w", err)
	}

	// Ensure association files are available if this is an association attack (mode 9)
	err = jm.ensureAssociationFiles(ctx, &assignment)
	if err != nil {
		return fmt.Errorf("failed to ensure association files: %w", err)
	}

	// Ensure regular wordlists are available locally. Wordlists normally arrive
	// via the periodic inventory sync, but freshly-created lists (e.g. ephemeral
	// filtered wordlists generated moments before dispatch) race that sync, so we
	// download any missing ones on demand here (GH #40).
	err = jm.ensureWordlists(ctx, &assignment)
	if err != nil {
		return fmt.Errorf("failed to ensure wordlists: %w", err)
	}

	// Ensure client potfile is available if specified
	err = jm.ensureClientPotfile(ctx, &assignment)
	if err != nil {
		return fmt.Errorf("failed to ensure client potfile: %w", err)
	}

	// Ensure client wordlists are available if specified
	err = jm.ensureClientWordlists(ctx, &assignment)
	if err != nil {
		return fmt.Errorf("failed to ensure client wordlists: %w", err)
	}

	// Ensure charset files are available if job uses file-based charsets
	err = jm.ensureCharsetFiles(ctx, &assignment)
	if err != nil {
		return fmt.Errorf("failed to ensure charset files: %w", err)
	}

	// Ensure the assigned hashcat build is present and extracted. Last in the
	// chain because it is the most expensive step (~467 MB across ~3k files)
	// and there is no point paying it for a task that fails an earlier check.
	err = jm.ensureBinary(ctx, &assignment)
	if err != nil {
		return fmt.Errorf("failed to ensure hashcat binary: %w", err)
	}

	// Run benchmark if needed
	prepPhase.Store("benchmarking")
	err = jm.ensureBenchmark(ctx, &assignment)
	if err != nil {
		console.Warning("Benchmark failed for task %s: %v", assignment.TaskID, err)
		// Continue without benchmark - use estimated values
	}

	// Disk pre-flight: refuse the task if the data volume is critically low,
	// failing fast with a typed AGENT_DISK_FULL (the backend treats it as
	// transient → retry/cooldown, and the connection layer reports it as the
	// task failure) instead of letting hashcat crash mid-run and strand a
	// partial chunk. Skipped on platforms where free space can't be read.
	if free, ok := availableDiskBytes(jm.config.DataDirectory); ok && free < minTaskFreeDiskBytes {
		return fmt.Errorf("AGENT_DISK_FULL: only %d MB free on the agent data volume %q (need >= %d MB) — refusing task to avoid a mid-run failure",
			free/(1<<20), jm.config.DataDirectory, minTaskFreeDiskBytes/(1<<20))
	}

	// Tell the executor where to read immutable wordlist/rule files from: the
	// share mount for network_direct, else the local data dir. Set agent-side
	// (never from the backend payload).
	assignment.ImmutableFileBase = jm.immutableFileBase()

	// Start job execution on the executor for this task's engine. An empty
	// engine normalizes to hashcat, so this resolves to the SAME executor the
	// single-field path used before (zero hashcat behavior change); a "john"
	// task routes to the John executor (the inert placeholder on the real path,
	// the mock in test mode).
	process, err := jm.executorForEngine(assignment.Engine).ExecuteTask(ctx, &assignment)
	if err != nil {
		return fmt.Errorf("failed to start task execution: %w", err)
	}

	// Create job execution record
	jobExecution := &JobExecution{
		Assignment: &assignment,
		Process:    process,
		StartTime:  time.Now(),
		Status:     "running",
	}

	jm.mutex.Lock()
	jm.activeJobs[assignment.TaskID] = jobExecution
	jm.mutex.Unlock()

	// Transition state machine to running
	jm.stateManager.TransitionTo(TaskStateRunning, assignment.TaskID)
	debug.Info("State transition: idle -> running (task: %s)", assignment.TaskID)

	// Start progress monitoring
	go jm.monitorJobProgress(ctx, jobExecution)

	// Job start is already shown by "Starting hashcat execution" message
	return nil
}

// ensureHashlist ensures the hashlist file is available locally
func (jm *JobManager) ensureHashlist(ctx context.Context, assignment *JobTaskAssignment) error {
	if jm.fileSync == nil {
		debug.Error("File sync is not initialized in job manager")
		return fmt.Errorf("file sync not initialized")
	}

	// Backend sends same path for all modes: hashlists/{id}.hash
	// The download function picks the correct endpoint based on attack mode.
	//
	// John engine: the task carries a DISTINCT tag-embedded input file
	// (JohnInputPath = "hashlists/<id>.john") that the backend materializes as
	// "<id>:<ciphertext>" lines. Download THAT (a separate local name so it never
	// clobbers the plain "<id>.hash" list), tagging the request engine=john so the
	// URL builder hits the John download variant. The John executor's johnInputFile
	// resolves JohnInputPath, so the two agree. A hashcat task (or a John task from
	// an older backend with no JohnInputPath) takes the unchanged plain path.
	hashlistRelPath := assignment.HashlistPath
	downloadEngine := ""
	if assignment.Engine == engineJohn && assignment.JohnInputPath != "" {
		hashlistRelPath = assignment.JohnInputPath
		downloadEngine = engineJohn
	}

	localPath := filepath.Join(jm.config.DataDirectory, hashlistRelPath)
	hashlistFileName := filepath.Base(hashlistRelPath)

	debug.Info("Ensuring hashlist is available: %s (attack_mode: %d, engine: %q)", hashlistRelPath, assignment.AttackMode, downloadEngine)
	debug.Info("Expected local path: %s", localPath)

	// Create directory if needed
	if err := os.MkdirAll(filepath.Dir(localPath), 0700); err != nil {
		return fmt.Errorf("failed to create hashlist directory: %w", err)
	}

	// Phase 6: cache-aware fetch. Previously the file was unconditionally
	// deleted and re-downloaded for EVERY task (~770 MB per chunk on a 24M
	// hashlist). Now the download revalidates the backend's freshness ETag
	// (uncracked_count + updated_at): unchanged → 304 → zero-byte-transfer
	// reuse of the cached copy; changed → fresh download that refreshes the
	// cache. Integrity guarantees are unchanged — the checks below still
	// gate the materialized file, and a 0-byte cache entry is never trusted.
	debug.Info("Fetching hashlist (cache-aware): %s", hashlistFileName)

	// Create FileInfo for download
	// AttackMode is passed through - download function picks right endpoint (mode 9 = original file)
	fileInfo := &filesync.FileInfo{
		Name:       hashlistFileName,
		FileType:   "hashlist",
		ID:         int(assignment.HashlistID),
		MD5Hash:    "", // Empty hash means skip verification
		AttackMode: assignment.AttackMode,
		Engine:     downloadEngine, // "" for hashcat; "john" selects the tag-embedded variant
	}

	// Fetch (cache-reuse or fresh download), materialized at localPath.
	if err := jm.fileSync.DownloadHashlistCached(ctx, fileInfo, localPath); err != nil {
		debug.Error("Failed to fetch hashlist: %v", err)
		return fmt.Errorf("failed to download hashlist: %w", err)
	}

	// Verify the file was created AND is non-empty. A hashlist that lands at
	// 0 bytes (an interrupted/raced download that still reported "success",
	// or a corrupted cache entry) must never reach hashcat: it exits 255
	// ("No hashes loaded"), the task fails spuriously, and
	// cleanupSensitiveFiles then deletes the file — which the backend answers
	// by re-dispatching, so the agent re-streams the whole list again and
	// again (an observed retry storm on a large hashlist). Fail here instead,
	// so the task reports a clean error and retries from scratch.
	info, err := os.Stat(localPath)
	if err != nil {
		debug.Error("Hashlist file not found after download: %s", localPath)
		return fmt.Errorf("hashlist file not found after download")
	}
	if info.Size() == 0 {
		debug.Error("Downloaded hashlist is empty (0 bytes): %s", localPath)
		// Poisoned cache entry would reproduce this forever: drop cache copies
		// so the next attempt downloads fresh.
		if dataDirs, derr := config.GetDataDirs(); derr == nil {
			cacheFile, etagFile := filesync.HashlistCachePaths(dataDirs, fileInfo)
			os.Remove(cacheFile)
			os.Remove(etagFile)
			debug.Info("Dropped possibly-poisoned hashlist cache entry for %s", hashlistFileName)
		}
		return fmt.Errorf("downloaded hashlist %s is empty (0 bytes)", hashlistFileName)
	}
	debug.Info("Successfully downloaded hashlist: %s (size: %d bytes)", hashlistFileName, info.Size())

	return nil
}

// ephemeralWordlistPrefix marks job-scoped (ephemeral) filtered wordlists so the
// agent can delete them once its task for the job finishes (GH #40).
const ephemeralWordlistPrefix = "__eph__"

// isEphemeralWordlistPath reports whether a wordlist path is an ephemeral
// (job-scoped) filtered wordlist that should be removed after the task.
func isEphemeralWordlistPath(wordlistPath string) bool {
	return strings.HasPrefix(filepath.Base(wordlistPath), ephemeralWordlistPrefix)
}

// resolveDataPath joins a backend-provided relative path onto the agent data
// directory and rejects anything that would escape it. Wordlist/rule paths
// arrive in the task assignment from the server, so a crafted or compromised
// assignment could otherwise use ".." or an absolute path to read/write outside
// the data dir (path traversal). filepath.IsLocal is the guard: it rejects
// absolute paths and any path that climbs out of the current directory.
func resolveDataPath(dataDir, relPath string) (string, error) {
	if !filepath.IsLocal(relPath) {
		return "", fmt.Errorf("refusing non-local path %q from task assignment", relPath)
	}
	return filepath.Join(dataDir, relPath), nil
}

// ensureWordlists downloads any regular wordlists referenced by the task that are
// not already present locally. Big shared wordlists synced via the inventory are
// left untouched; only missing files (e.g. just-created ephemeral filtered lists)
// are fetched. Association wordlists (mode 9) are handled by ensureAssociationFiles.
/*
 * EnsureBenchmarkFiles gives a benchmark the same pre-flight a task gets.
 *
 * The benchmark path used to fetch only the hashlist and charset files and then
 * invoke hashcat directly, while task dispatch ran eight download-if-missing
 * checks. That asymmetry is why a benchmark was the one operation that could
 * hard-fail on a file the agent would happily have downloaded: an agent whose
 * sync was still in flight failed within seconds of connecting, three times,
 * and earned a 24-hour blocklist for a condition that cleared itself half a
 * minute later.
 *
 * Hashlist and charsets are deliberately NOT repeated here — the caller already
 * handles them, and its hashlist step force-refreshes rather than
 * fetch-if-missing, which is behaviour a benchmark wants and a task does not.
 */
func (jm *JobManager) EnsureBenchmarkFiles(ctx context.Context, assignment *JobTaskAssignment) error {
	if err := jm.ensureRules(ctx, assignment); err != nil {
		return fmt.Errorf("failed to ensure rules: %w", err)
	}
	if err := jm.ensureAssociationFiles(ctx, assignment); err != nil {
		return fmt.Errorf("failed to ensure association files: %w", err)
	}
	if err := jm.ensureWordlists(ctx, assignment); err != nil {
		return fmt.Errorf("failed to ensure wordlists: %w", err)
	}
	if err := jm.ensureClientPotfile(ctx, assignment); err != nil {
		return fmt.Errorf("failed to ensure client potfile: %w", err)
	}
	if err := jm.ensureClientWordlists(ctx, assignment); err != nil {
		return fmt.Errorf("failed to ensure client wordlists: %w", err)
	}
	if err := jm.ensureBinary(ctx, assignment); err != nil {
		return fmt.Errorf("failed to ensure hashcat binary: %w", err)
	}
	return nil
}

/*
 * ensureBinary downloads and extracts the hashcat build this task was assigned,
 * if the agent does not already have it.
 *
 * THIS DID NOT EXIST. Not here, and not in the benchmark path either — the only
 * thing that ever consulted the binary was resolveHashcatBinary, which os.Stats
 * the directory and returns an error. A binary therefore only ever arrived
 * because a backend-pushed file sync happened to deliver it first, and any agent
 * asked to work before that landed failed outright rather than fetching what it
 * lacked. On-prem agents survive this by being long-lived and already holding
 * the file; a freshly provisioned cloud instance starts with an empty disk and
 * loses the race every time.
 *
 * Presence is tested by looking for an extracted EXECUTABLE, not for the
 * archive: a half-finished extraction leaves the .7z in place, and treating that
 * as "present" reproduces the original failure with extra steps.
 *
 * Delegates to DownloadFileFromInfo, which already handles the three states —
 * archive absent, archive present but unextracted, and archive present and
 * extracted — and skips the ~467 MB download when the local copy's md5 matches.
 */
func (jm *JobManager) ensureBinary(ctx context.Context, assignment *JobTaskAssignment) error {
	// Nothing to fetch without a path. An empty path is not rejected here —
	// benchmarks/older payloads may legitimately reach this step without one —
	// it is rejected at exec time by resolveHashcatBinary, which names the real
	// problem instead of the old "fork/exec <data dir>: permission denied"
	// (GH #91).
	if assignment.BinaryPath == "" {
		return nil
	}
	/*
	 * No name means an older backend that sends only the path. Fall back to the
	 * previous present-or-absent behaviour rather than guessing a filename:
	 * being unable to self-heal is the status quo, whereas a wrong guess would
	 * download something and still not resolve.
	 */
	if assignment.BinaryName == "" {
		debug.Debug("Binary %s carries no archive name; skipping on-demand fetch", assignment.BinaryPath)
		return nil
	}
	idStr := strings.TrimPrefix(strings.TrimPrefix(assignment.BinaryPath, "binaries/"), "hashcat_")
	binaryID, err := strconv.Atoi(idStr)
	if err != nil {
		debug.Debug("Binary path %q is not an id-form path; skipping on-demand fetch", assignment.BinaryPath)
		return nil
	}

	// Presence is checked BEFORE anything else, including whether file sync is
	// wired up. The overwhelmingly common case is "already there", and it must
	// not depend on a downloader it will never use.
	binaryDir := filepath.Join(jm.config.DataDirectory, "binaries", idStr)
	if hasExtractedHashcat(binaryDir) {
		return nil
	}

	if jm.fileSync == nil {
		return fmt.Errorf("hashcat binary %s is missing and file sync is not initialized", assignment.BinaryPath)
	}

	console.Status("Hashcat binary %s not present locally, fetching before running work...", assignment.BinaryPath)
	debug.Info("Binary %s missing locally, downloading %s on demand", assignment.BinaryPath, assignment.BinaryName)

	fileInfo := &filesync.FileInfo{
		Name:     assignment.BinaryName,
		FileType: "binary",
		MD5Hash:  assignment.BinaryMD5,
		ID:       binaryID,
	}
	if err := jm.fileSync.DownloadFileFromInfo(ctx, fileInfo); err != nil {
		return fmt.Errorf("failed to download hashcat binary %s: %w", assignment.BinaryName, err)
	}

	// Verify rather than trust: extraction is where this most plausibly fails
	// half-way, and a benchmark that proceeds anyway earns a 24h blocklist.
	if !hasExtractedHashcat(binaryDir) {
		return fmt.Errorf("hashcat binary %s downloaded but no executable found in %s", assignment.BinaryName, binaryDir)
	}
	debug.Info("Hashcat binary ready: %s", binaryDir)
	return nil
}

/*
 * hasExtractedHashcat reports whether a COMPLETE, usable hashcat installation
 * exists under binaryDir.
 *
 * Deliberately not the .7z archive: a download that completed but whose
 * extraction died half-way leaves the archive in place, and treating that as
 * "present" reproduces the original production failure with extra steps.
 *
 * Deliberately not the executable's NAME either, which is what this used to
 * check. The extractor creates hashcat.bin before copying 200+ MB into it, so
 * an in-flight extraction satisfies a name probe and the agent would go on to
 * exec a truncated binary. filesync.IsBinaryExtracted requires the completion
 * marker the extractor writes last, so every probe in the agent -- here, the
 * executor, the hardware detector and the sync scanner -- now shares one
 * definition and cannot drift apart.
 */
func hasExtractedHashcat(binaryDir string) bool {
	return filesync.IsBinaryExtracted(binaryDir)
}

func (jm *JobManager) ensureWordlists(ctx context.Context, assignment *JobTaskAssignment) error {
	if assignment.AttackMode == int(AttackModeAssociation) {
		return nil
	}
	if len(assignment.WordlistPaths) == 0 {
		return nil
	}

	// network_direct: read wordlists straight off the mounted share — verify
	// presence only, never download.
	if jm.StorageTier() == "network_direct" {
		return jm.verifyImmutableFiles(assignment.WordlistPaths, "wordlist")
	}

	if jm.fileSync == nil {
		debug.Error("File sync is not initialized in job manager")
		return fmt.Errorf("file sync not initialized")
	}

	for _, wordlistPath := range assignment.WordlistPaths {
		// Client wordlists/potfiles (wordlists/clients/{clientID}/...) are delivered by
		// ensureClientWordlists / ensureClientPotfile via the dedicated authenticated
		// endpoints (+ post-task cleanup). They appear in WordlistPaths only for
		// combinator (-a 1), where they must stay positional for ordering. Skip them
		// here so we don't hit the generic file endpoint, which 404s on the
		// clients/{uuid}/ subpath.
		if strings.HasPrefix(wordlistPath, "wordlists/clients/") {
			continue
		}

		localPath, err := resolveDataPath(jm.config.DataDirectory, wordlistPath)
		if err != nil {
			debug.Error("Rejecting wordlist path: %v", err)
			return err
		}
		expectedMD5 := assignment.WordlistMD5s[wordlistPath]

		// Skip if present and, when we know the server's expected hash, still
		// up to date. When no expected hash is supplied we keep the old
		// "present == good" behavior so big shared wordlists aren't re-hashed
		// or re-downloaded every job. The MD5 check re-pulls a wordlist (or a
		// potfile, which rides this same path) that changed on the server after
		// the agent connected (GH #61). CalculateFileHash is a cache hit for
		// files already in the startup MD5 map, so this stays cheap.
		if info, err := os.Stat(localPath); err == nil && info.Size() > 0 {
			if expectedMD5 == "" {
				continue
			}
			if hash, hErr := jm.fileSync.CalculateFileHash(localPath); hErr == nil && hash == expectedMD5 {
				continue
			}
			debug.Info("Wordlist %s stale locally (expected md5 %s), re-downloading", wordlistPath, expectedMD5)
		} else {
			debug.Info("Wordlist missing locally, downloading on demand: %s", wordlistPath)
		}

		// FileInfo.Name is the path relative to the wordlists directory (it keeps
		// the category subdir, e.g. "custom/foo.txt"), which the download path and
		// URL builder both handle for names containing a slash.
		name := strings.TrimPrefix(wordlistPath, "wordlists/")

		fileInfo := &filesync.FileInfo{
			Name:     name,
			FileType: "wordlist",
			MD5Hash:  expectedMD5,
		}
		if err := jm.fileSync.DownloadFileFromInfo(ctx, fileInfo); err != nil {
			debug.Error("Failed to download wordlist %s: %v", wordlistPath, err)
			return fmt.Errorf("failed to download wordlist %s: %w", wordlistPath, err)
		}

		if info, err := os.Stat(localPath); err == nil {
			debug.Info("Successfully downloaded wordlist: %s (size: %d bytes)", wordlistPath, info.Size())
		} else {
			debug.Error("Wordlist not found after download: %s", localPath)
			return fmt.Errorf("wordlist not found after download: %s", localPath)
		}
	}

	return nil
}

// ensureRules downloads any rule files referenced by the task that are missing
// locally or whose on-disk content no longer matches the server's expected MD5.
// Rules are never split — whole files arrive via the -r stack — so before this
// existed a running agent that missed a rule uploaded/edited after it connected
// would fail the job until it was restarted (GH #61). Mirrors ensureWordlists /
// ensureCharsetFiles: when no expected hash is supplied we fall back to a plain
// existence check.
func (jm *JobManager) ensureRules(ctx context.Context, assignment *JobTaskAssignment) error {
	if len(assignment.RulePaths) == 0 {
		return nil
	}

	// network_direct: read rules straight off the mounted share — verify only.
	if jm.StorageTier() == "network_direct" {
		return jm.verifyImmutableFiles(assignment.RulePaths, "rule")
	}

	if jm.fileSync == nil {
		debug.Error("File sync is not initialized in job manager")
		return fmt.Errorf("file sync not initialized")
	}

	for _, rulePath := range assignment.RulePaths {
		localPath, err := resolveDataPath(jm.config.DataDirectory, rulePath)
		if err != nil {
			debug.Error("Rejecting rule path: %v", err)
			return err
		}
		expectedMD5 := assignment.RuleMD5s[rulePath]

		// Skip if present and (when the hash is known) up to date.
		if info, err := os.Stat(localPath); err == nil && info.Size() > 0 {
			if expectedMD5 == "" {
				continue
			}
			if hash, hErr := jm.fileSync.CalculateFileHash(localPath); hErr == nil && hash == expectedMD5 {
				continue
			}
			debug.Info("Rule %s stale locally (expected md5 %s), re-downloading", rulePath, expectedMD5)
		} else {
			debug.Info("Rule missing locally, downloading on demand: %s", rulePath)
		}

		// Name is the path relative to the rules directory (keeps the category
		// subdir, e.g. "hashcat/best64.rule"); the URL builder and local-path
		// logic both handle names containing a slash.
		name := strings.TrimPrefix(rulePath, "rules/")

		fileInfo := &filesync.FileInfo{
			Name:     name,
			FileType: "rule",
			MD5Hash:  expectedMD5,
		}
		if err := jm.fileSync.DownloadFileFromInfo(ctx, fileInfo); err != nil {
			debug.Error("Failed to download rule %s: %v", rulePath, err)
			return fmt.Errorf("failed to download rule %s: %w", rulePath, err)
		}

		if info, err := os.Stat(localPath); err == nil {
			debug.Info("Successfully downloaded rule: %s (size: %d bytes)", rulePath, info.Size())
		} else {
			debug.Error("Rule not found after download: %s", localPath)
			return fmt.Errorf("rule not found after download: %s", localPath)
		}
	}

	return nil
}

// cleanupEphemeralWordlists removes job-scoped (ephemeral) filtered wordlists
// after the agent's task completes so they don't linger locally (GH #40). The
// backend deletes the server-side copy when the whole job finishes; if another
// chunk of the same job arrives, ensureWordlists re-downloads it.
func (jm *JobManager) cleanupEphemeralWordlists(assignment *JobTaskAssignment) {
	for _, wordlistPath := range assignment.WordlistPaths {
		if !isEphemeralWordlistPath(wordlistPath) {
			continue
		}
		localPath := filepath.Join(jm.config.DataDirectory, wordlistPath)
		if err := os.Remove(localPath); err != nil && !os.IsNotExist(err) {
			debug.Warning("Failed to remove ephemeral wordlist %s: %v", localPath, err)
		} else if err == nil {
			debug.Info("Removed ephemeral wordlist: %s", localPath)
		}
	}
}

// ensureAssociationFiles downloads the association wordlist for mode 9 attacks
// Note: The original hashlist is handled by ensureHashlist - backend sends correct path
func (jm *JobManager) ensureAssociationFiles(ctx context.Context, assignment *JobTaskAssignment) error {
	// Only needed for association attacks (mode 9)
	if assignment.AttackMode != 9 {
		return nil
	}

	if jm.fileSync == nil {
		debug.Error("File sync is not initialized in job manager")
		return fmt.Errorf("file sync not initialized")
	}

	// For mode 9, the association wordlist is in WordlistPaths[0]
	// Path format: wordlists/association/{hashlistID}_{filename}
	if len(assignment.WordlistPaths) == 0 {
		debug.Error("No wordlist path provided for association attack")
		return fmt.Errorf("association attack requires wordlist in WordlistPaths[0]")
	}

	assocWordlistPath := assignment.WordlistPaths[0]
	localPath := filepath.Join(jm.config.DataDirectory, assocWordlistPath)

	debug.Info("Ensuring association wordlist is available: %s", assocWordlistPath)

	// Create directory if needed
	if err := os.MkdirAll(filepath.Dir(localPath), 0700); err != nil {
		return fmt.Errorf("failed to create directory for association wordlist: %w", err)
	}

	// Check if already exists
	if _, err := os.Stat(localPath); err == nil {
		debug.Info("Association wordlist already exists: %s", localPath)
		return nil
	}

	// Extract category and filename from path
	// Path format: wordlists/association/{hashlistID}_{filename}
	parts := strings.Split(assocWordlistPath, "/")
	if len(parts) < 3 {
		debug.Error("Invalid association wordlist path format: %s", assocWordlistPath)
		return fmt.Errorf("invalid association wordlist path format")
	}

	category := parts[1] // "association"
	filename := parts[2] // "{hashlistID}_{filename}"

	debug.Info("Downloading association wordlist: %s (category: %s)", filename, category)

	fileInfo := &filesync.FileInfo{
		Name:     filename,
		FileType: "wordlist",
		Category: category,
	}

	if err := jm.fileSync.DownloadFileFromInfo(ctx, fileInfo); err != nil {
		debug.Error("Failed to download association wordlist: %v", err)
		return fmt.Errorf("failed to download association wordlist: %w", err)
	}

	// Verify the file was created
	if info, err := os.Stat(localPath); err == nil {
		debug.Info("Successfully downloaded association wordlist: %s (size: %d bytes)", filename, info.Size())
	} else {
		debug.Error("Association wordlist file not found after download: %s", localPath)
		return fmt.Errorf("association wordlist file not found after download")
	}

	return nil
}

// cleanupAssociationFiles removes association wordlist after task completion
// Note: Hashlist is NOT cleaned up - it may be reused by other tasks
func (jm *JobManager) cleanupAssociationFiles(assignment *JobTaskAssignment) {
	// Only clean up for association attacks (mode 9)
	if assignment.AttackMode != 9 {
		return
	}

	// Clean up association wordlist from WordlistPaths[0]
	if len(assignment.WordlistPaths) > 0 {
		assocPath := filepath.Join(jm.config.DataDirectory, assignment.WordlistPaths[0])
		if err := os.Remove(assocPath); err != nil && !os.IsNotExist(err) {
			debug.Warning("Failed to remove association wordlist file %s: %v", assocPath, err)
		} else if err == nil {
			debug.Info("Removed association wordlist file: %s", assocPath)
		}
	}
}

// cleanupSensitiveFiles removes sensitive team data immediately after task completion.
// This minimizes the exposure window of hashlists, client potfiles, and client wordlists
// on agents that may serve multiple teams.
func (jm *JobManager) cleanupSensitiveFiles(assignment *JobTaskAssignment) {
	deleted := 0

	// Remove hashlist file
	if assignment.HashlistPath != "" {
		localPath := filepath.Join(jm.config.DataDirectory, assignment.HashlistPath)
		if err := os.Remove(localPath); err != nil && !os.IsNotExist(err) {
			debug.Warning("Failed to remove hashlist file %s: %v", localPath, err)
		} else if err == nil {
			debug.Debug("Removed sensitive hashlist: %s", localPath)
			deleted++
		}
	}

	// Remove original hashlist (mode 9 association attacks)
	if assignment.OriginalHashlistPath != "" {
		localPath := filepath.Join(jm.config.DataDirectory, assignment.OriginalHashlistPath)
		if err := os.Remove(localPath); err != nil && !os.IsNotExist(err) {
			debug.Warning("Failed to remove original hashlist file %s: %v", localPath, err)
		} else if err == nil {
			debug.Debug("Removed sensitive original hashlist: %s", localPath)
			deleted++
		}
	}

	// Remove client potfile
	if assignment.ClientPotfilePath != "" {
		localPath := filepath.Join(jm.config.DataDirectory, assignment.ClientPotfilePath)
		if err := os.Remove(localPath); err != nil && !os.IsNotExist(err) {
			debug.Warning("Failed to remove client potfile %s: %v", localPath, err)
		} else if err == nil {
			debug.Debug("Removed sensitive client potfile: %s", localPath)
			deleted++
		}
		// Try to remove empty client directory
		clientDir := filepath.Dir(localPath)
		os.Remove(clientDir) // Ignore error — only succeeds if empty
	}

	// Remove client wordlists
	for _, wordlistPath := range assignment.ClientWordlistPaths {
		localPath := filepath.Join(jm.config.DataDirectory, wordlistPath)
		if err := os.Remove(localPath); err != nil && !os.IsNotExist(err) {
			debug.Warning("Failed to remove client wordlist %s: %v", localPath, err)
		} else if err == nil {
			debug.Debug("Removed sensitive client wordlist: %s", localPath)
			deleted++
		}
		// Try to remove empty client directory
		clientDir := filepath.Dir(localPath)
		os.Remove(clientDir) // Ignore error — only succeeds if empty
	}

	if deleted > 0 {
		debug.Info("Post-task cleanup: removed %d sensitive files", deleted)
	}
}

// ensureClientPotfile downloads the client potfile if specified
// Client potfiles are wordlists of previously cracked passwords for dictionary attacks
func (jm *JobManager) ensureClientPotfile(ctx context.Context, assignment *JobTaskAssignment) error {
	// Skip if no client potfile path specified
	if assignment.ClientPotfilePath == "" {
		return nil
	}

	if jm.fileSync == nil {
		debug.Error("File sync is not initialized in job manager")
		return fmt.Errorf("file sync not initialized")
	}

	// Client potfile path format: wordlists/clients/{clientID}/potfile.txt
	localPath := filepath.Join(jm.config.DataDirectory, assignment.ClientPotfilePath)

	debug.Info("Ensuring client potfile is available: %s (client: %s)", assignment.ClientPotfilePath, assignment.ClientID)

	// Create directory if needed
	if err := os.MkdirAll(filepath.Dir(localPath), 0700); err != nil {
		return fmt.Errorf("failed to create directory for client potfile: %w", err)
	}

	// Always re-download client potfile to ensure fresh copy
	// Client potfiles can be updated between tasks
	if _, err := os.Stat(localPath); err == nil {
		debug.Info("Removing existing client potfile to download fresh copy: %s", localPath)
		if err := os.Remove(localPath); err != nil {
			debug.Warning("Failed to remove existing client potfile (will overwrite): %v", err)
		}
	}

	debug.Info("Downloading client potfile for client: %s", assignment.ClientID)

	// Create FileInfo for download
	// Category contains the client UUID for URL routing
	fileInfo := &filesync.FileInfo{
		Name:     "potfile.txt",
		FileType: "client_potfile",
		Category: assignment.ClientID,
	}

	if err := jm.fileSync.DownloadFileFromInfo(ctx, fileInfo); err != nil {
		debug.Error("Failed to download client potfile: %v", err)
		return fmt.Errorf("failed to download client potfile: %w", err)
	}

	// Verify the file was created
	if info, err := os.Stat(localPath); err == nil {
		debug.Info("Successfully downloaded client potfile: %s (size: %d bytes)", localPath, info.Size())
	} else {
		debug.Error("Client potfile not found after download: %s", localPath)
		return fmt.Errorf("client potfile not found after download")
	}

	return nil
}

// ensureClientWordlists downloads client-specific wordlists if specified
// These are general-purpose wordlists uploaded for a specific client
func (jm *JobManager) ensureClientWordlists(ctx context.Context, assignment *JobTaskAssignment) error {
	// Skip if no client wordlists specified
	if len(assignment.ClientWordlistPaths) == 0 {
		return nil
	}

	if jm.fileSync == nil {
		debug.Error("File sync is not initialized in job manager")
		return fmt.Errorf("file sync not initialized")
	}

	debug.Info("Ensuring %d client wordlists are available", len(assignment.ClientWordlistPaths))

	for i, wordlistPath := range assignment.ClientWordlistPaths {
		localPath := filepath.Join(jm.config.DataDirectory, wordlistPath)

		// Create directory if needed
		if err := os.MkdirAll(filepath.Dir(localPath), 0700); err != nil {
			return fmt.Errorf("failed to create directory for client wordlist: %w", err)
		}

		// Always re-download to ensure fresh copy (matching hashlist/potfile pattern)
		if _, err := os.Stat(localPath); err == nil {
			debug.Info("Removing existing client wordlist to download fresh copy: %s", localPath)
			if err := os.Remove(localPath); err != nil {
				debug.Warning("Failed to remove existing client wordlist (will overwrite): %v", err)
			}
		}

		// Get the wordlist ID for this path
		var wordlistID string
		if i < len(assignment.ClientWordlistIDs) {
			wordlistID = assignment.ClientWordlistIDs[i]
		} else {
			debug.Error("Missing wordlist ID for client wordlist path: %s", wordlistPath)
			return fmt.Errorf("missing wordlist ID for client wordlist")
		}

		debug.Info("Downloading client wordlist: %s (ID: %s)", wordlistPath, wordlistID)

		// Create FileInfo for download
		// Category contains the wordlist UUID for URL routing
		fileInfo := &filesync.FileInfo{
			Name:     filepath.Base(wordlistPath),
			FileType: "client_wordlist",
			Category: wordlistID,
		}

		if err := jm.fileSync.DownloadFileFromInfo(ctx, fileInfo); err != nil {
			debug.Error("Failed to download client wordlist: %v", err)
			return fmt.Errorf("failed to download client wordlist: %w", err)
		}

		// The download function saves to wordlists/clients/{wordlistID}/{filename}
		// but we need it at wordlists/clients/{clientID}/{filename} (from wordlistPath)
		// Move the file to the correct location if paths differ
		downloadedPath := filepath.Join(jm.config.DataDirectory, "wordlists", "clients", wordlistID, filepath.Base(wordlistPath))
		if downloadedPath != localPath {
			debug.Info("Moving client wordlist from %s to %s", downloadedPath, localPath)
			if err := os.Rename(downloadedPath, localPath); err != nil {
				debug.Error("Failed to move client wordlist: %v", err)
				return fmt.Errorf("failed to move client wordlist to correct path: %w", err)
			}
		}

		// Verify the file was created at the correct location
		if info, err := os.Stat(localPath); err == nil {
			debug.Info("Successfully downloaded client wordlist: %s (size: %d bytes)", wordlistPath, info.Size())
		} else {
			debug.Error("Client wordlist not found after download: %s", localPath)
			return fmt.Errorf("client wordlist not found after download")
		}
	}

	return nil
}

// ensureCharsetFiles ensures file-based charset files are available locally
func (jm *JobManager) ensureCharsetFiles(ctx context.Context, assignment *JobTaskAssignment) error {
	if len(assignment.CharsetFiles) == 0 {
		return nil
	}

	if jm.fileSync == nil {
		return fmt.Errorf("file sync not initialized")
	}

	dataDirs, err := config.GetDataDirs()
	if err != nil {
		return fmt.Errorf("failed to get data dirs: %w", err)
	}

	// Ensure charsets directory exists
	if err := os.MkdirAll(dataDirs.Charsets, 0700); err != nil {
		return fmt.Errorf("failed to create charsets directory: %w", err)
	}

	for slot, charsetFile := range assignment.CharsetFiles {
		if charsetFile.Name == "" {
			continue
		}

		localPath := filepath.Join(dataDirs.Charsets, charsetFile.Name)

		// Check if file already exists with correct MD5
		if info, statErr := os.Stat(localPath); statErr == nil && info.Size() > 0 {
			if charsetFile.MD5Hash != "" {
				if hash, hashErr := jm.fileSync.CalculateFileHash(localPath); hashErr == nil && hash == charsetFile.MD5Hash {
					debug.Info("Charset file %s for slot %s already exists with correct MD5", charsetFile.Name, slot)
					continue
				}
			} else {
				debug.Info("Charset file %s for slot %s already exists", charsetFile.Name, slot)
				continue
			}
		}

		debug.Info("Downloading charset file %s for slot %s...", charsetFile.Name, slot)
		fileInfo := &filesync.FileInfo{
			Name:     charsetFile.Name,
			FileType: "charset",
			MD5Hash:  charsetFile.MD5Hash,
		}

		if err := jm.fileSync.DownloadFileFromInfo(ctx, fileInfo); err != nil {
			return fmt.Errorf("failed to download charset file %s for slot %s: %w", charsetFile.Name, slot, err)
		}

		debug.Info("Successfully downloaded charset file %s for slot %s", charsetFile.Name, slot)
	}

	return nil
}

// ensureBenchmark runs a benchmark if needed for the job
func (jm *JobManager) ensureBenchmark(ctx context.Context, assignment *JobTaskAssignment) error {
	// We no longer run benchmarks here - the backend will request speed tests
	// through the WebSocket benchmark request message when needed
	debug.Info("Skipping local benchmark - speed tests are now requested by backend")
	return nil
}

// cleanupCompletedTask performs synchronous cleanup of a completed task
// This MUST be called BEFORE logging completion to prevent race conditions
// where GetCurrentTaskStatus() sees stale data in activeJobs
func (jm *JobManager) cleanupCompletedTask(jobExecution *JobExecution, finalStatus string) {
	jm.mutex.Lock()
	defer jm.mutex.Unlock()

	taskID := jobExecution.Assignment.TaskID

	// Cache completion info before deleting from activeJobs
	if exec, exists := jm.activeJobs[taskID]; exists {
		info := &CompletedTaskInfo{
			TaskID:      taskID,
			JobID:       jobExecution.Assignment.JobExecutionID,
			Status:      finalStatus,
			CompletedAt: time.Now(),
		}

		if exec.LastProgress != nil {
			info.KeyspaceProcessed = exec.LastProgress.KeyspaceProcessed
			info.EffectiveProgress = exec.LastProgress.EffectiveProgress
			info.ProgressPercent = exec.LastProgress.ProgressPercent
			info.TotalEffectiveKeyspace = exec.LastProgress.TotalEffectiveKeyspace
			info.HashRate = exec.LastProgress.HashRate
			info.CrackedCount = exec.LastProgress.CrackedCount
			info.AllHashesCracked = exec.LastProgress.AllHashesCracked
			info.ErrorMessage = exec.LastProgress.ErrorMessage
		}

		jm.lastCompletedTask = info
		debug.Info("Cached completion for task %s with status %s, progress %.2f%%, keyspace %d",
			info.TaskID, info.Status, info.ProgressPercent, info.KeyspaceProcessed)

		// Clean up association attack files after task completion
		jm.cleanupAssociationFiles(exec.Assignment)

		// Clean up sensitive files immediately after task completion
		jm.cleanupSensitiveFiles(exec.Assignment)

		// Clean up ephemeral (job-scoped) filtered wordlists after task completion
		jm.cleanupEphemeralWordlists(exec.Assignment)
	}

	// Remove from activeJobs - this MUST happen synchronously before logging
	delete(jm.activeJobs, taskID)
	debug.Info("Removed task %s from activeJobs (synchronous cleanup)", taskID)
}

// monitorJobProgress monitors job progress and sends updates
func (jm *JobManager) monitorJobProgress(ctx context.Context, jobExecution *JobExecution) {
	// NOTE: We no longer use deferred cleanup - cleanup is done synchronously
	// before logging completion to prevent race conditions

	// Track retry attempts for "already running" errors
	retryCount := 0

	// Total cracks sent to the backend for this task across its whole run
	// (incremental sends during cracking + the end-of-run drain). Reported in the
	// crack_batches_complete signal so the backend records it as
	// expected_crack_count and holds the task/job in 'processing' until every
	// crack is ingested. hashcat's recovered count in the final status message is
	// unreliable for a fast, large crack (observed 0), so we count sends directly.
	totalCracksSent := 0

	for {
		select {
		case <-ctx.Done():
			// Context cancelled - cleanup and transition to stopped state
			debug.Info("Context cancelled for task %s, performing cleanup", jobExecution.Assignment.TaskID)
			jm.cleanupCompletedTask(jobExecution, "stopped")
			jm.stateManager.TransitionTo(TaskStateStopped, "")
			debug.Info("State transition: running -> stopped (task: %s, context cancelled)", jobExecution.Assignment.TaskID)
			return
		case progress, ok := <-jobExecution.Process.ProgressChannel:
			if !ok {
				// Channel closed, job finished - cleanup with last known status
				debug.Info("Job progress monitoring ended for task %s (channel closed)", jobExecution.Assignment.TaskID)
				finalStatus := "completed"
				if jobExecution.LastProgress != nil && jobExecution.LastProgress.Status == "failed" {
					finalStatus = "failed"
				}
				jm.cleanupCompletedTask(jobExecution, finalStatus)
				if finalStatus == "completed" {
					jm.stateManager.TransitionTo(TaskStateIdle, "")
				} else {
					jm.stateManager.TransitionTo(TaskStateFailed, "")
				}
				debug.Info("State transition: running -> %s (task: %s, channel closed)", finalStatus, jobExecution.Assignment.TaskID)
				return
			}

			if progress != nil {
				jobExecution.LastProgress = progress

				// Show console progress for running tasks
				if progress.Status == "" || progress.Status == "running" {
					// Use EFFECTIVE progress values for consistent display
					// EffectiveProgress and TotalEffectiveKeyspace account for rules and salts
					effectiveProgress := progress.EffectiveProgress
					totalEffective := jobExecution.Assignment.KeyspaceEnd - jobExecution.Assignment.KeyspaceStart // fallback to base keyspace
					if progress.TotalEffectiveKeyspace != nil && *progress.TotalEffectiveKeyspace > 0 {
						totalEffective = *progress.TotalEffectiveKeyspace
					}

					// Format and display task progress
					taskProgress := console.TaskProgress{
						TaskID:            progress.TaskID,
						ProgressPercent:   progress.ProgressPercent,
						HashRate:          progress.HashRate,
						TimeRemaining:     0,
						Status:            "running",
						KeyspaceProcessed: effectiveProgress,
						TotalKeyspace:     totalEffective,
						CrackedCount:      progress.CrackedCount,
					}
					if progress.TimeRemaining != nil {
						taskProgress.TimeRemaining = *progress.TimeRemaining
					}
					// The formatted line can contain a literal % (e.g. "99.00%"),
					// so pass it as an argument rather than as the format string.
					console.Progress("%s", console.FormatTaskProgress(taskProgress))
				} else if progress.Status == "completed" {
					// NOTE: Success message is now logged AFTER cleanup to prevent race condition
					// See the cleanup section below where console.Success is called
				} else if progress.Status == "failed" {
					console.Error("Task %s failed: %s", progress.TaskID, progress.ErrorMessage)
				}

				// Check if this is a failure due to "already running" error
				if progress.Status == "failed" && jobExecution.Process.AlreadyRunningError && retryCount < MaxHashcatRetries {
					retryCount++
					debug.Info("Task %s failed with 'already running' error, attempting retry %d/%d",
						progress.TaskID, retryCount, MaxHashcatRetries)

					// Remove from active jobs
					jm.mutex.Lock()
					delete(jm.activeJobs, jobExecution.Assignment.TaskID)
					jm.mutex.Unlock()

					// Wait before retry
					select {
					case <-ctx.Done():
						// Context cancelled during retry wait - task already removed from activeJobs above
						jm.stateManager.TransitionTo(TaskStateStopped, "")
						debug.Info("State transition: running -> stopped (task: %s, context cancelled during retry)", jobExecution.Assignment.TaskID)
						return
					case <-time.After(HashcatRetryDelay):
						// Continue with retry
					}

					// Attempt to restart the job on the same engine's executor
					// (empty => hashcat), matching how it was first dispatched.
					newProcess, err := jm.executorForEngine(jobExecution.Assignment.Engine).ExecuteTask(ctx, jobExecution.Assignment)
					if err != nil {
						console.Error("Failed to restart task %s on retry %d: %v",
							jobExecution.Assignment.TaskID, retryCount, err)
						// Send final error to backend
						if jm.progressCallback != nil {
							errorProgress := &JobProgress{
								TaskID:       jobExecution.Assignment.TaskID,
								Status:       "failed",
								ErrorMessage: fmt.Sprintf("Failed to restart after %d retries: %v", retryCount, err),
							}
							jm.progressCallback(errorProgress)
						}
						// Task was already removed from activeJobs above, just transition state
						jm.stateManager.TransitionTo(TaskStateFailed, "")
						debug.Info("State transition: running -> failed (task: %s, retry failed)", jobExecution.Assignment.TaskID)
						return
					}

					// Update the job execution with new process
					jobExecution.Process = newProcess

					// Re-add to active jobs
					jm.mutex.Lock()
					jm.activeJobs[jobExecution.Assignment.TaskID] = jobExecution
					jm.mutex.Unlock()

					// Continue monitoring the new process
					continue
				}

				// A kernel-autotune skip surfaces here as a normal "failed" progress
				// tagged AGENT_AUTOTUNE (see hashcat_executor.reportNoWorkIfIdle). We
				// do NOT retry it in-agent: the executor already set its sticky
				// forceKernel flag on detection, so we let the failure flow to the
				// backend (via statusCallback below), which classifies AGENT_AUTOTUNE
				// as transient and re-dispatches a fresh task — that re-run builds
				// with --force and runs. (An in-agent retry reusing the same TaskID
				// races ExecuteTask's "already running" guard and would be silently
				// dropped, since the legacy progressCallback is nil in production.)

				// Send to backend via dual callbacks (new approach)
				jm.mutex.RLock()
				hasStatusCallback := jm.statusCallback != nil
				hasCrackCallback := jm.crackCallback != nil
				hasLegacyCallback := jm.progressCallback != nil
				jm.mutex.RUnlock()

				// New dual-channel approach: separate status from cracks
				if hasStatusCallback || hasCrackCallback {
					// Send status update (JobStatus without crack data)
					// IMPORTANT: Skip status updates for crack-only messages (status=="cracked")
					// This prevents zero values from overwriting real progress in the database
					if hasStatusCallback && progress.Status != "cracked" {
						status := &JobStatus{
							TaskID:                 progress.TaskID,
							KeyspaceProcessed:      progress.KeyspaceProcessed,
							EffectiveProgress:      progress.EffectiveProgress,
							ProgressPercent:        progress.ProgressPercent,
							TotalEffectiveKeyspace: progress.TotalEffectiveKeyspace,
							IsFirstUpdate:          progress.IsFirstUpdate,
							HashRate:               progress.HashRate,
							TimeRemaining:          progress.TimeRemaining,
							CrackedCount:           progress.CrackedCount,
							Status:                 progress.Status,
							ErrorMessage:           progress.ErrorMessage,
							DeviceMetrics:          progress.DeviceMetrics,
							AllHashesCracked:       progress.AllHashesCracked,
						}
						jm.statusCallback(status)
					}

					// Send crack batch if there are cracks (CrackBatch with only cracks)
					if hasCrackCallback && len(progress.CrackedHashes) > 0 {
						batch := &CrackBatch{
							TaskID:        progress.TaskID,
							CrackedHashes: progress.CrackedHashes,
						}
						totalCracksSent += len(progress.CrackedHashes)
						jm.crackCallback(batch)
					}
				} else if hasLegacyCallback {
					// Fallback to legacy callback
					jm.progressCallback(progress)
				}

				// If this was a final status (completed or failed), drain remaining messages then exit
				if progress.Status == "completed" || progress.Status == "failed" {
					// Drain any remaining crack batches from the channel before exiting
					debug.Info("Job %s finished with status %s, draining remaining crack batches", progress.TaskID, progress.Status)

					// Track batches processed during drain to ensure we don't exit prematurely
					drainedBatches := 0
					drainedCracks := 0

				drainLoop:
					for {
						select {
						case remaining, ok := <-jobExecution.Process.ProgressChannel:
							if !ok {
								break drainLoop // Channel closed
							}

							// Process any remaining crack batches
							if remaining != nil && len(remaining.CrackedHashes) > 0 {
								drainedBatches++
								drainedCracks += len(remaining.CrackedHashes)

								debug.Info("Processing %d remaining cracks after job completion (batch %d, total drained: %d)",
									len(remaining.CrackedHashes), drainedBatches, drainedCracks)

								if hasCrackCallback {
									batch := &CrackBatch{
										TaskID:        remaining.TaskID,
										CrackedHashes: remaining.CrackedHashes,
									}
									totalCracksSent += len(remaining.CrackedHashes)
									jm.crackCallback(batch)
								}
							}
						case <-time.After(30 * time.Second):
							// No more messages after 30s, safe to exit
							// Increased from 500ms to 30s to handle large crack bursts at job completion
							debug.Info("No more messages in channel after 30s, exiting monitoring for task %s (drained %d batches, %d cracks)",
								progress.TaskID, drainedBatches, drainedCracks)
							break drainLoop
						}
					}

					debug.Info("Drain complete for task %s: processed %d batches with %d total cracks",
						progress.TaskID, drainedBatches, drainedCracks)

					// Send crack_batches_complete signal to backend. Report the
					// AUTHORITATIVE crack total from the outfile line count (the same
					// source the retransmit path uses), not totalCracksSent: a fast
					// crack can finish the drain before every crack has been read and
					// sent, so totalCracksSent can undercount. Setting
					// expected_crack_count from an undercount lets the task complete
					// before all cracks are ingested (the job briefly shows
					// 'completed' and a retransmit then has to recover the rest).
					// The outfile is the complete record; fall back to the sent count
					// only if it can't be read.
					if jm.crackBatchesCompleteCallback != nil {
						totalCracks := totalCracksSent
						if n, err := jm.GetOutfileLineCount(progress.TaskID); err != nil {
							debug.Warning("GetOutfileLineCount failed for task %s: %v; using sent-count %d", progress.TaskID, err, totalCracksSent)
						} else if int(n) > totalCracks {
							totalCracks = int(n)
						}
						completionSignal := &CrackBatchesComplete{
							TaskID:      progress.TaskID,
							TotalCracks: totalCracks,
						}
						debug.Info("Sending crack_batches_complete signal for task %s (total_cracks=%d from outfile; sent=%d)", progress.TaskID, totalCracks, totalCracksSent)
						jm.crackBatchesCompleteCallback(completionSignal)
					} else {
						debug.Warning("No crack_batches_complete callback set for task %s", progress.TaskID)
					}

					// CRITICAL: Synchronous cleanup BEFORE logging success
					// This prevents race condition where GetCurrentTaskStatus() sees stale data
					finalStatus := progress.Status
					jm.cleanupCompletedTask(jobExecution, finalStatus)

					// Transition to completing state while waiting for ACK (GH Issue #12)
					jm.stateManager.TransitionTo(TaskStateCompleting, progress.TaskID)
					debug.Info("State transition: running -> completing (task: %s)", progress.TaskID)

					// Wait for completion ACK from backend (GH Issue #12)
					// This ensures backend has processed the completion before agent moves on
					jm.mutex.RLock()
					hasAckWaitCallback := jm.ackWaitCallback != nil
					hasStatusCallback := jm.statusCallback != nil
					jm.mutex.RUnlock()

					ackReceived := true // Default to true if no ACK waiting
					if hasAckWaitCallback && finalStatus == "completed" {
						// Create resend function for retries
						resendFunc := func() error {
							if hasStatusCallback {
								status := &JobStatus{
									TaskID:                 progress.TaskID,
									KeyspaceProcessed:      progress.KeyspaceProcessed,
									EffectiveProgress:      progress.EffectiveProgress,
									ProgressPercent:        progress.ProgressPercent,
									TotalEffectiveKeyspace: progress.TotalEffectiveKeyspace,
									HashRate:               progress.HashRate,
									CrackedCount:           progress.CrackedCount,
									Status:                 progress.Status,
									AllHashesCracked:       progress.AllHashesCracked,
								}
								jm.statusCallback(status)
							}
							return nil
						}
						ackReceived = jm.ackWaitCallback(progress.TaskID, resendFunc)
					}

					// Transition state machine to idle (or failed)
					if finalStatus == "completed" {
						if !ackReceived {
							// ACK not received after retries - set completion_pending flag
							jm.stateManager.SetCompletionPending(progress.TaskID)
							debug.Warning("Completion ACK not received for task %s, setting completion_pending flag", progress.TaskID)
						}
						jm.stateManager.TransitionTo(TaskStateIdle, "")
						debug.Info("State transition: completing -> idle (task: %s completed, ack_received=%v)", progress.TaskID, ackReceived)
						// NOW log success - after cleanup is complete
						console.Success("Task %s completed successfully", progress.TaskID)
						if progress.CrackedCount > 0 {
							console.Success("Found %d cracked hashes", progress.CrackedCount)
						}
					} else {
						jm.stateManager.TransitionTo(TaskStateFailed, "")
						debug.Info("State transition: completing -> failed (task: %s)", progress.TaskID)
					}

					return
				}
			}
		}
	}
}

// StopJob stops a running job
func (jm *JobManager) StopJob(taskID string) error {
	jm.mutex.RLock()
	jobExecution, exists := jm.activeJobs[taskID]
	jm.mutex.RUnlock()

	if !exists {
		// Check if we're in a state where we think we should have this task
		state, stateTaskID := jm.stateManager.GetState()
		if stateTaskID == taskID {
			debug.Warning("StopJob: task %s not in activeJobs but state says %s", taskID, state)
		}
		return fmt.Errorf("job %s not found", taskID)
	}

	// Stopping message is already shown by main.go shutdown

	// Route to the executor that owns this task's engine (jobExecution was just
	// read from activeJobs above, lock already released). A John task is tracked
	// in the John executor's own activeProcesses, so stopping it must target the
	// John executor; an empty/hashcat engine resolves to the same default
	// executor as before.
	err := jm.executorForEngine(jobExecution.Assignment.Engine).StopTask(taskID)
	if err != nil {
		return fmt.Errorf("failed to stop task: %w", err)
	}

	// Update job status
	jobExecution.Status = "stopped"

	// Perform synchronous cleanup
	jm.cleanupCompletedTask(jobExecution, "stopped")

	// Transition state to stopped
	jm.stateManager.TransitionTo(TaskStateStopped, "")
	debug.Info("State transition: running -> stopped (task: %s manually stopped)", taskID)

	debug.Info("Job stopped: Task ID %s", taskID)
	return nil
}

// GetJobStatus returns the status of a specific job
func (jm *JobManager) GetJobStatus(taskID string) (*JobExecution, error) {
	jm.mutex.RLock()
	defer jm.mutex.RUnlock()

	jobExecution, exists := jm.activeJobs[taskID]
	if !exists {
		return nil, fmt.Errorf("job %s not found", taskID)
	}

	return jobExecution, nil
}

// GetActiveJobs returns a list of currently active jobs
func (jm *JobManager) GetActiveJobs() map[string]*JobExecution {
	jm.mutex.RLock()
	defer jm.mutex.RUnlock()

	// Return a copy to avoid concurrent access issues
	activeJobs := make(map[string]*JobExecution)
	for taskID, job := range jm.activeJobs {
		activeJobs[taskID] = job
	}

	return activeJobs
}

// ForceCleanup forces cleanup of all active jobs and hashcat processes
func (jm *JobManager) ForceCleanup() error {
	console.Status("Forcing cleanup of all active jobs")

	// Stop all active jobs
	jm.mutex.Lock()
	for taskID := range jm.activeJobs {
		debug.Info("Stopping active job: %s", taskID)
	}
	// Clear the active jobs map
	jm.activeJobs = make(map[string]*JobExecution)
	jm.mutex.Unlock()

	// Force cleanup in EVERY distinct executor so a John task's processes are
	// torn down too, not only hashcat's. The first error is returned; any
	// additional errors are logged. On the single-executor (hashcat-only / test)
	// path this returns exactly what jm.executor.ForceCleanup() did before.
	var firstErr error
	for _, ex := range jm.distinctExecutors() {
		if err := ex.ForceCleanup(); err != nil {
			if firstErr == nil {
				firstErr = err
			} else {
				debug.Error("ForceCleanup error on additional executor: %v", err)
			}
		}
	}
	return firstErr
}

// GetBenchmarkResults returns cached benchmark results
func (jm *JobManager) GetBenchmarkResults() map[string]*BenchmarkResult {
	jm.mutex.RLock()
	defer jm.mutex.RUnlock()

	// Return a copy to avoid concurrent access issues
	benchmarks := make(map[string]*BenchmarkResult)
	for key, result := range jm.benchmarkCache {
		benchmarks[key] = result
	}

	return benchmarks
}

// RunManualBenchmark runs a benchmark manually for testing purposes
func (jm *JobManager) RunManualBenchmark(ctx context.Context, binaryPath string, hashType int, attackMode int) (*BenchmarkResult, error) {
	// Manual benchmarks are no longer supported - use speed tests through WebSocket
	// The backend should send a benchmark request with full job configuration
	return nil, fmt.Errorf("manual benchmarks are deprecated - use speed tests through WebSocket benchmark requests")
}

// GetExecutor returns the executor for direct access
// Note: Returns ExecutorInterface which could be real or mock
func (jm *JobManager) GetExecutor() ExecutorInterface {
	return jm.executor
}

// GetExecutorForEngine returns the executor that runs tasks and benchmarks for
// the given engine string (empty => hashcat; see normalizeEngine), so a John
// benchmark reaches the John executor. It mirrors the executorForEngine routing
// used by the task lifecycle. For an empty/hashcat engine it resolves to the
// SAME executor as GetExecutor() (constructor registers jm.executor under
// engineHashcat, and in test mode every engine maps to the one mock), so the
// hashcat/empty-engine benchmark path is byte-identical.
func (jm *JobManager) GetExecutorForEngine(engine string) ExecutorInterface {
	return jm.executorForEngine(engine)
}

// Shutdown gracefully shuts down the job manager
func (jm *JobManager) Shutdown(ctx context.Context) error {
	// Shutdown message is already shown by main.go

	jm.mutex.RLock()
	activeTaskIDs := make([]string, 0, len(jm.activeJobs))
	for taskID := range jm.activeJobs {
		activeTaskIDs = append(activeTaskIDs, taskID)
	}
	jm.mutex.RUnlock()

	// Stop all active jobs
	for _, taskID := range activeTaskIDs {
		err := jm.StopJob(taskID)
		if err != nil {
			debug.Error("Error stopping job %s during shutdown: %v", taskID, err)
		}
	}

	// Wait for jobs to stop (with timeout)
	shutdownCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-shutdownCtx.Done():
			log.Println("Job manager shutdown timeout reached")
			return shutdownCtx.Err()
		case <-ticker.C:
			jm.mutex.RLock()
			activeCount := len(jm.activeJobs)
			jm.mutex.RUnlock()

			if activeCount == 0 {
				// Shutdown completion is shown by main.go
				return nil
			}

			debug.Info("Waiting for %d jobs to stop...", activeCount)
		}
	}
}

// Legacy function for compatibility
func ProcessJobs() {
	log.Println("ProcessJobs called - this is now handled by JobManager")
}

// RetransmitOutfile reads an outfile and returns all cracks for retransmission
func (jm *JobManager) RetransmitOutfile(taskID string) ([]CrackedHash, error) {
	return jm.executorForTask(taskID).RetransmitOutfile(taskID)
}

// DeleteOutfile removes the outfile for a task after backend confirmation
func (jm *JobManager) DeleteOutfile(taskID string) error {
	return jm.executorForTask(taskID).DeleteOutfile(taskID)
}

// GetPendingOutfiles returns all task IDs with unacknowledged outfiles and the
// currently running task ID.
//
// Every engine shares ONE outfile directory and the identical hash:plain outfile
// format, so every executor's scan returns the SAME set of task IDs. We take the
// task-ID list from the first (default) executor and only UNION the "currently
// running" task ID across engines: when a John task is the live one, the hashcat
// executor's scan reports an empty currentTaskID, so without this union the
// backend could acknowledge/delete a John outfile that is still being written.
// At most one task runs agent-wide, so the first non-empty currentTaskID wins.
//
// On the single-executor (hashcat-only / test) path this loops once and returns
// exactly what jm.executor.GetPendingOutfiles() did before.
func (jm *JobManager) GetPendingOutfiles() (taskIDs []string, currentTaskID string, err error) {
	haveList := false
	for _, ex := range jm.distinctExecutors() {
		ids, cur, e := ex.GetPendingOutfiles()
		if e != nil {
			if err == nil {
				err = e
			}
			continue
		}
		if !haveList {
			taskIDs = ids
			haveList = true
		}
		if currentTaskID == "" && cur != "" {
			currentTaskID = cur
		}
	}
	return taskIDs, currentTaskID, err
}

// GetOutfileLineCount returns the number of lines in the outfile for a task
func (jm *JobManager) GetOutfileLineCount(taskID string) (int64, error) {
	return jm.executorForTask(taskID).GetOutfileLineCount(taskID)
}

// StuckDetectionTimeout is the maximum time to stay in Completing state before force recovery
const StuckDetectionTimeout = 2 * time.Minute

// StuckCheckInterval is how often to check for stuck states
const StuckCheckInterval = 30 * time.Second

// StartStuckDetection starts a background goroutine that monitors for stuck states (GH Issue #12)
// This is a safety net - if agent gets stuck in Completing state for too long, force recovery
func (jm *JobManager) StartStuckDetection(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(StuckCheckInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				debug.Debug("Stuck detection loop stopping (context cancelled)")
				return
			case <-ticker.C:
				jm.checkForStuckState()
			}
		}
	}()
	debug.Info("Started stuck state detection (check interval: %v, timeout: %v)", StuckCheckInterval, StuckDetectionTimeout)
}

// checkForStuckState checks if the agent is stuck in a non-terminal state
func (jm *JobManager) checkForStuckState() {
	state, taskID, stateChangedAt := jm.stateManager.GetStateInfo()
	stuckDuration := time.Since(stateChangedAt)

	// Only check Completing state for now - Running state is handled by hashcat timeout
	if state == TaskStateCompleting && stuckDuration > StuckDetectionTimeout {
		debug.Warning("Force recovering from stuck Completing state: task %s stuck for %v (GH Issue #12)",
			taskID, stuckDuration)
		jm.forceRecovery(taskID)
	}
}

// forceRecovery forces the agent back to idle state when stuck
func (jm *JobManager) forceRecovery(taskID string) {
	jm.mutex.Lock()
	// Remove from activeJobs if still present
	if _, exists := jm.activeJobs[taskID]; exists {
		delete(jm.activeJobs, taskID)
		debug.Info("Force removed stuck task %s from activeJobs", taskID)
	}
	jm.mutex.Unlock()

	// Set completion pending so it can be resolved on next state sync
	jm.stateManager.SetCompletionPending(taskID)

	// Transition to idle
	jm.stateManager.TransitionTo(TaskStateIdle, "")
	debug.Info("Force recovered from stuck state: task %s, now idle with completion_pending flag", taskID)
}
