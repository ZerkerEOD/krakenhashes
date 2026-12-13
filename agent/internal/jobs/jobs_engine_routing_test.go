package jobs

import (
	"context"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/agent/internal/config"
)

// fakeExecutor is a minimal ExecutorInterface implementation that records which
// per-task lifecycle calls it received. It lets the engine-routing tests prove
// that JobManager dispatches an op to the executor for the task's engine rather
// than always to the default/hashcat executor.
type fakeExecutor struct {
	name            string
	stopCalls       []string
	retransmitCalls []string
	deleteCalls     []string
	lineCountCalls  []string
	forceCleanups   int
	outputCallbacks int
	orphanCallbacks int
}

func (f *fakeExecutor) SetOutputCallback(func(taskID string, output string, isError bool)) {
	f.outputCallbacks++
}
func (f *fakeExecutor) SetOrphanCallback(func(pid int, attemptedTaskID string, fromOurAgent bool)) {
	f.orphanCallbacks++
}
func (f *fakeExecutor) SetDeviceFlagsCallback(func() string) {}
func (f *fakeExecutor) SetAgentExtraParams(string)           {}
func (f *fakeExecutor) ExecuteTask(context.Context, *JobTaskAssignment) (*HashcatProcess, error) {
	return nil, nil
}
func (f *fakeExecutor) StopTask(taskID string) error {
	f.stopCalls = append(f.stopCalls, taskID)
	return nil
}
func (f *fakeExecutor) GetTaskProgress(string) (*JobProgress, error) { return nil, nil }
func (f *fakeExecutor) GetActiveTaskIDs() []string                   { return nil }
func (f *fakeExecutor) ForceCleanup() error {
	f.forceCleanups++
	return nil
}
func (f *fakeExecutor) RunSpeedTest(context.Context, *JobTaskAssignment, int, int) (int64, []DeviceSpeed, int64, int64, error) {
	return 0, nil, 0, 0, nil
}
func (f *fakeExecutor) RetransmitOutfile(taskID string) ([]CrackedHash, error) {
	f.retransmitCalls = append(f.retransmitCalls, taskID)
	return nil, nil
}
func (f *fakeExecutor) DeleteOutfile(taskID string) error {
	f.deleteCalls = append(f.deleteCalls, taskID)
	return nil
}
func (f *fakeExecutor) GetPendingOutfiles() ([]string, string, error) { return nil, "", nil }
func (f *fakeExecutor) GetOutfileLineCount(taskID string) (int64, error) {
	f.lineCountCalls = append(f.lineCountCalls, taskID)
	return 0, nil
}

// newRoutingTestJobManager builds a JobManager wired with a hashcat (default)
// fake and a john fake so engine routing can be asserted without a real
// hashcat/John binary.
func newRoutingTestJobManager(t *testing.T) (*JobManager, *fakeExecutor, *fakeExecutor) {
	t.Helper()
	cfg := &config.Config{DataDirectory: t.TempDir()}
	jm := NewJobManager(cfg, nil, nil)

	defaultExec := &fakeExecutor{name: "hashcat"}
	johnExec := &fakeExecutor{name: "john"}
	jm.executor = defaultExec
	jm.executors = map[string]ExecutorInterface{
		engineHashcat: defaultExec,
		engineJohn:    johnExec,
	}
	return jm, defaultExec, johnExec
}

func TestStopJob_RoutesJohnTaskToJohnExecutor(t *testing.T) {
	jm, defaultExec, johnExec := newRoutingTestJobManager(t)

	taskID := "11111111-1111-1111-1111-111111111111"
	jm.activeJobs[taskID] = &JobExecution{
		Assignment: &JobTaskAssignment{TaskID: taskID, Engine: engineJohn},
		Status:     "running",
	}

	if err := jm.StopJob(taskID); err != nil {
		t.Fatalf("StopJob returned error: %v", err)
	}

	if len(johnExec.stopCalls) != 1 || johnExec.stopCalls[0] != taskID {
		t.Errorf("expected john executor StopTask(%q), got %v", taskID, johnExec.stopCalls)
	}
	if len(defaultExec.stopCalls) != 0 {
		t.Errorf("default executor StopTask should not be called for a john task, got %v", defaultExec.stopCalls)
	}
}

func TestStopJob_RoutesHashcatTaskToDefaultExecutor(t *testing.T) {
	jm, defaultExec, johnExec := newRoutingTestJobManager(t)

	// Empty engine must resolve to hashcat (the default executor), unchanged.
	taskID := "22222222-2222-2222-2222-222222222222"
	jm.activeJobs[taskID] = &JobExecution{
		Assignment: &JobTaskAssignment{TaskID: taskID, Engine: ""},
		Status:     "running",
	}

	if err := jm.StopJob(taskID); err != nil {
		t.Fatalf("StopJob returned error: %v", err)
	}

	if len(defaultExec.stopCalls) != 1 || defaultExec.stopCalls[0] != taskID {
		t.Errorf("expected default executor StopTask(%q), got %v", taskID, defaultExec.stopCalls)
	}
	if len(johnExec.stopCalls) != 0 {
		t.Errorf("john executor StopTask should not be called for a hashcat task, got %v", johnExec.stopCalls)
	}
}

func TestOutfileOps_RouteByEngineWithFallback(t *testing.T) {
	jm, defaultExec, johnExec := newRoutingTestJobManager(t)

	johnTask := "33333333-3333-3333-3333-333333333333"
	jm.activeJobs[johnTask] = &JobExecution{
		Assignment: &JobTaskAssignment{TaskID: johnTask, Engine: engineJohn},
		Status:     "running",
	}

	// Active john task -> john executor.
	if _, err := jm.RetransmitOutfile(johnTask); err != nil {
		t.Fatalf("RetransmitOutfile error: %v", err)
	}
	if err := jm.DeleteOutfile(johnTask); err != nil {
		t.Fatalf("DeleteOutfile error: %v", err)
	}
	if _, err := jm.GetOutfileLineCount(johnTask); err != nil {
		t.Fatalf("GetOutfileLineCount error: %v", err)
	}
	if len(johnExec.retransmitCalls) != 1 || len(johnExec.deleteCalls) != 1 || len(johnExec.lineCountCalls) != 1 {
		t.Errorf("expected john executor to receive all three outfile ops, got retransmit=%v delete=%v lineCount=%v",
			johnExec.retransmitCalls, johnExec.deleteCalls, johnExec.lineCountCalls)
	}

	// Unknown (not-active) task -> fall back to the default executor, since all
	// engines share the one outfile dir + identical hash:plain format.
	gone := "44444444-4444-4444-4444-444444444444"
	if _, err := jm.RetransmitOutfile(gone); err != nil {
		t.Fatalf("RetransmitOutfile (fallback) error: %v", err)
	}
	if len(defaultExec.retransmitCalls) != 1 || defaultExec.retransmitCalls[0] != gone {
		t.Errorf("expected fallback to default executor for inactive task, got %v", defaultExec.retransmitCalls)
	}
}

func TestForceCleanupAndCallbacks_FanOutToAllDistinctExecutors(t *testing.T) {
	jm, defaultExec, johnExec := newRoutingTestJobManager(t)

	if err := jm.ForceCleanup(); err != nil {
		t.Fatalf("ForceCleanup error: %v", err)
	}
	if defaultExec.forceCleanups != 1 || johnExec.forceCleanups != 1 {
		t.Errorf("expected ForceCleanup on both executors exactly once, got default=%d john=%d",
			defaultExec.forceCleanups, johnExec.forceCleanups)
	}

	jm.SetOutputCallback(func(string, string, bool) {})
	jm.SetOrphanCallback(func(int, string, bool) {})
	if defaultExec.outputCallbacks != 1 || johnExec.outputCallbacks != 1 {
		t.Errorf("expected SetOutputCallback on both executors once, got default=%d john=%d",
			defaultExec.outputCallbacks, johnExec.outputCallbacks)
	}
	if defaultExec.orphanCallbacks != 1 || johnExec.orphanCallbacks != 1 {
		t.Errorf("expected SetOrphanCallback on both executors once, got default=%d john=%d",
			defaultExec.orphanCallbacks, johnExec.orphanCallbacks)
	}
}
