package jobs

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	filesync "github.com/ZerkerEOD/krakenhashes/agent/internal/sync"
	"github.com/ZerkerEOD/krakenhashes/agent/pkg/console"
	"github.com/ZerkerEOD/krakenhashes/agent/pkg/debug"
)

// JohnExecutor runs John the Ripper (jumbo) tasks on the real (non-test) agent
// path for the "john" engine. It is a sibling of HashcatExecutor and implements
// the same ExecutorInterface, reusing the shared *HashcatProcess handle (with
// hashcat-specific fields left zero) and the same per-task outfile protocol, so
// JobManager and the crack ack/retransmit machinery treat a John task exactly
// like a hashcat one.
//
// John differs from hashcat in three ways this executor bridges:
//   - No --status-json. John prints one status line only when it receives
//     SIGUSR1 (or on Ctrl-C/exit). A per-task ticker signals john on the
//     hashcat status-timer cadence; the output readers parse those lines.
//   - Cracks live in John's --pot as normalized ciphertext, not as hash:plain.
//     We recover them with `john --show` (NOT by reading the pot) and write
//     <LOGIN>:<PLAINTEXT> into the shared outfile so the hashcat outfile
//     protocol works unchanged.
//   - Exit 2 (e.g. --max-run-time) is a clean stop, not a failure.
//
// Phase 3 wires the wordlist (optionally with a rules section) and mask attack
// shapes. The node range, fork count, John rules section and tag-embedded input
// file are produced by the BACKEND in a later phase; each such seam is marked
// NOTE(phase 4) where it is left unset here.
type JohnExecutor struct {
	dataDirectory string

	// Process management
	mutex           sync.RWMutex
	activeProcesses map[string]*HashcatProcess

	// Callbacks (parity with HashcatExecutor's setters). orphanCallback is
	// stored for interface parity but unused: John has no shared session lock /
	// PID-file orphan concept the way hashcat does.
	outputCallback      func(taskID string, output string, isError bool)
	orphanCallback      func(pid int, attemptedTaskID string, fromOurAgent bool)
	deviceFlagsCallback func() string
	agentExtraParams    string
}

// Compile-time guarantee that the real executor satisfies the executor contract.
var _ ExecutorInterface = (*JohnExecutor)(nil)

// defaultJohnStatusInterval is the SIGUSR1 cadence when the assignment carries
// no report interval.
const defaultJohnStatusInterval = 5 * time.Second

// defaultJohnTestDuration is the per-salt-cost measurement window (seconds)
// handed to `john --test` when the caller supplies a non-positive duration.
// `--test=0` would run only John's self-test (no timing), so we never pass it.
const defaultJohnTestDuration = 120

// NewJohnExecutor creates a real John executor rooted at dataDirectory.
func NewJohnExecutor(dataDirectory string) *JohnExecutor {
	return &JohnExecutor{
		dataDirectory:   dataDirectory,
		activeProcesses: make(map[string]*HashcatProcess),
	}
}

// SetOutputCallback sets the callback for forwarding raw john output over the websocket.
func (e *JohnExecutor) SetOutputCallback(callback func(taskID string, output string, isError bool)) {
	e.outputCallback = callback
}

// SetOrphanCallback stores the orphan callback for interface parity (unused by John).
func (e *JohnExecutor) SetOrphanCallback(callback func(pid int, attemptedTaskID string, fromOurAgent bool)) {
	e.orphanCallback = callback
}

// SetDeviceFlagsCallback stores the device-flags callback.
//
// NOTE(phase 4): John's device/compute selection (OpenCL --devices) is resolved
// differently from hashcat's -d and is wired in a later phase; Phase 3 is the
// CPU executor and does not consume these flags.
func (e *JohnExecutor) SetDeviceFlagsCallback(callback func() string) {
	e.deviceFlagsCallback = callback
}

// SetAgentExtraParams stores the agent's default extra parameters.
func (e *JohnExecutor) SetAgentExtraParams(params string) {
	e.agentExtraParams = params
}

// ExecuteTask builds and launches a John process for the assignment, returning
// the shared process handle whose ProgressChannel JobManager consumes.
func (e *JohnExecutor) ExecuteTask(ctx context.Context, assignment *JobTaskAssignment) (*HashcatProcess, error) {
	e.mutex.Lock()
	if _, exists := e.activeProcesses[assignment.TaskID]; exists {
		e.mutex.Unlock()
		return nil, fmt.Errorf("task %s is already running", assignment.TaskID)
	}
	e.mutex.Unlock()

	processCtx, cancel := context.WithCancel(ctx)

	cmd, potPath, outputFile, _, err := e.buildJohnCommand(assignment)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("failed to build john command: %w", err)
	}
	cmd.Env = os.Environ()
	// Own process group so a single SIGUSR1/SIGTERM reaches john and any
	// --fork children (Unix); no-op on Windows.
	configureJohnSysProcAttr(cmd)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("failed to create stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("failed to create stderr pipe: %w", err)
	}

	process := &HashcatProcess{
		TaskID:            assignment.TaskID,
		Assignment:        assignment,
		Cmd:               cmd,
		Cancel:            cancel,
		ProgressChannel:   make(chan *JobProgress, 100),
		Finished:          make(chan struct{}),
		PotFile:           potPath,
		OutputFile:        outputFile,
		OutfilePath:       outputFile,
		OutfileSentHashes: make(map[string]bool),
		IsRunning:         false,
		StartTime:         time.Now(),
	}

	e.mutex.Lock()
	e.activeProcesses[assignment.TaskID] = process
	e.mutex.Unlock()

	console.Status("Starting john execution for task %s", assignment.TaskID)
	debug.Info("Starting john execution for task %s", assignment.TaskID)

	go e.runJohnProcess(processCtx, process, stdoutPipe, stderrPipe)

	return process, nil
}

// johnInputFile returns the hash input file john reads for this task.
//
// The backend ships the agent-relative path on assignment.JohnInputPath
// (Package B); prefer it when set. Today the backend points it at the synced
// hashlist ("hashlists/<id>.hash"), so this is equivalent to the HashlistPath
// fallback — but NOTE(phase 4E) the backend will swap it to a TAG-embedded
// <id>.john file (<TAG>:<ciphertext> per line) so `john --show` yields
// <TAG>:<plaintext> and the backend can map TAG->hash_value. Keeping the
// resolution in this one helper means buildJohnCommand and syncCracks read the
// same input file. The fallback preserves behavior for an older backend that
// doesn't send the field.
func (e *JohnExecutor) johnInputFile(assignment *JobTaskAssignment) string {
	rel := assignment.JohnInputPath
	if rel == "" {
		rel = assignment.HashlistPath
	}
	return filepath.Join(e.dataDirectory, rel)
}

// johnWordlistPath resolves the single wordlist for a John wordlist attack,
// honoring ImmutableFileBase (the read-only share mount for the network_direct
// tier) for non-client paths, exactly as the hashcat executor does.
//
// Falls back to the client-specific wordlist and then the client potfile when
// the generic WordlistPaths list is empty (GH #135): the backend routes client
// refs out of WordlistPaths into the dedicated fields on BOTH the task and
// benchmark paths, so without this fallback a John -a 0 job on a client
// wordlist downloaded the file fine (ensureClientWordlists runs in the shared
// pre-flight) and then failed with "john wordlist attack requires a wordlist"
// because nothing handed the path to the executor. Mirrors the hashcat
// executor's selectHybridWordlist: client paths are validated with
// resolveDataPath (rejects absolute paths and "../" traversal) and
// existence-guarded.
func (e *JohnExecutor) johnWordlistPath(assignment *JobTaskAssignment) string {
	if len(assignment.WordlistPaths) > 0 {
		base := assignment.ImmutableFileBase
		if base == "" {
			base = e.dataDirectory
		}
		return filepath.Join(base, assignment.WordlistPaths[0])
	}

	if len(assignment.ClientWordlistPaths) > 0 {
		if fullPath, err := resolveDataPath(e.dataDirectory, assignment.ClientWordlistPaths[0]); err != nil {
			debug.Warning("Refusing non-local client wordlist path %q: %v", assignment.ClientWordlistPaths[0], err)
		} else if _, statErr := os.Stat(fullPath); statErr == nil {
			debug.Info("Using client wordlist for john wordlist attack: %s", fullPath)
			return fullPath
		} else {
			debug.Warning("Client wordlist not found, skipping: %s", fullPath)
		}
	}

	if assignment.ClientPotfilePath != "" {
		if fullPath, err := resolveDataPath(e.dataDirectory, assignment.ClientPotfilePath); err != nil {
			debug.Warning("Refusing non-local client potfile path %q: %v", assignment.ClientPotfilePath, err)
		} else if _, statErr := os.Stat(fullPath); statErr == nil {
			debug.Info("Using client potfile as wordlist for john wordlist attack: %s", fullPath)
			return fullPath
		} else {
			debug.Warning("Client potfile not found, skipping: %s", fullPath)
		}
	}

	return ""
}

func (e *JohnExecutor) johnOutfilePath(taskID string) string {
	return filepath.Join(e.dataDirectory, "outfile", taskID+".txt")
}

func (e *JohnExecutor) johnPotPath(taskID string) string {
	return filepath.Join(e.dataDirectory, "john-pot", taskID+".pot")
}

// buildJohnCommand resolves the binary, input file, per-task pot and outfile,
// selects the attack layout from the assignment, and returns the ready *exec.Cmd.
func (e *JohnExecutor) buildJohnCommand(assignment *JobTaskAssignment) (cmd *exec.Cmd, potPath, outputFile, inputFile string, err error) {
	johnBinary, err := resolveJohnBinary(e.dataDirectory, assignment.BinaryPath)
	if err != nil {
		return nil, "", "", "", fmt.Errorf("failed to resolve john binary: %w", err)
	}

	inputFile = e.johnInputFile(assignment)
	if _, statErr := os.Stat(inputFile); os.IsNotExist(statErr) {
		return nil, "", "", "", fmt.Errorf("john input (hashlist) file not found: %s", inputFile)
	}

	potDir := filepath.Join(e.dataDirectory, "john-pot")
	if mkErr := os.MkdirAll(potDir, 0o700); mkErr != nil {
		return nil, "", "", "", fmt.Errorf("failed to create john pot directory: %w", mkErr)
	}
	potPath = e.johnPotPath(assignment.TaskID)

	// Outfile lives in the SAME directory as hashcat's so RetransmitOutfile /
	// GetPendingOutfiles / DeleteOutfile / GetOutfileLineCount share one layout.
	outfileDir := filepath.Join(e.dataDirectory, "outfile")
	if mkErr := os.MkdirAll(outfileDir, 0o700); mkErr != nil {
		return nil, "", "", "", fmt.Errorf("failed to create outfile directory: %w", mkErr)
	}
	outputFile = e.johnOutfilePath(assignment.TaskID)

	spec := johnCmdSpec{
		Format:    assignment.JohnFormat,
		PotPath:   potPath,
		InputFile: inputFile,
		// Backend-computed per-chunk dispatch values (Package B). NodeSpec is the
		// 1-indexed inclusive --node range for this chunk; RulesSection is a John
		// config SECTION name (NOT a hashcat rule-file path); MaxRunTime
		// time-boxes the chunk. buildJohnArgs emits each flag only when its field
		// is set, so an unset field (e.g. an older backend, or hashcat-origin
		// data that never reaches here) emits no flag.
		NodeSpec:     assignment.NodeSpec,
		Fork:         0, // NOTE(phase 4F): --fork (CPU parallelism) is a later compute-resolution decision
		RulesSection: assignment.JohnRulesSection,
		MaxRunTime:   assignment.MaxRunTime,
	}

	switch assignment.AttackMode {
	case int(AttackModeStraight): // hashcat -a 0 => John wordlist
		spec.Attack = johnAttackWordlist
		spec.WordlistPath = e.johnWordlistPath(assignment)
		if spec.WordlistPath == "" {
			return nil, "", "", "", fmt.Errorf("john wordlist attack requires a wordlist")
		}
	case int(AttackModeBruteForce): // hashcat -a 3 (mask) => John mask
		spec.Attack = johnAttackMask
		spec.Mask = assignment.Mask
		// MaxRunTime (John's --max-run-time, the hashcat chunk-duration analog) is
		// taken from the assignment above; the backend currently sends 0 so a mask
		// run exhausts its node range.
	default:
		return nil, "", "", "", fmt.Errorf("john executor (phase 3) supports wordlist (-a 0) and mask (-a 3); got attack mode %d", assignment.AttackMode)
	}

	args, err := buildJohnArgs(spec)
	if err != nil {
		return nil, "", "", "", err
	}

	cmd = exec.Command(johnBinary, args...)
	// Run from the binary's directory so john finds its run/ relatives (conf, etc.).
	cmd.Dir = filepath.Dir(johnBinary)
	debug.Info("Built john command for task %s: %s %s", assignment.TaskID, johnBinary, strings.Join(args, " "))
	return cmd, potPath, outputFile, inputFile, nil
}

// runJohnProcess is the lifecycle goroutine: it spawns john, drives the SIGUSR1
// status loop, parses status lines into progress, syncs cracks via --show, and
// maps the exit code to a terminal status — mirroring runHashcatProcess.
func (e *JohnExecutor) runJohnProcess(ctx context.Context, process *HashcatProcess, stdoutPipe, stderrPipe io.ReadCloser) {
	defer func() {
		e.mutex.Lock()
		delete(e.activeProcesses, process.TaskID)
		e.mutex.Unlock()
		process.closeProgressChannel()
		// The per-task pot is transient scratch; the outfile persists for the
		// crack ack/retransmit protocol and is removed by DeleteOutfile.
		if process.PotFile != "" {
			os.Remove(process.PotFile)
		}
		// Teardown backstop: ensure no john/fork child survives this goroutine.
		killJohnProcess(process.Cmd)
		if process.Finished != nil {
			close(process.Finished)
		}
	}()

	// Output readers. John prints status lines to stderr, but we parse both
	// streams so nothing is missed, and forward every raw line via outputCallback.
	outputDone := make(chan struct{}, 2)
	readStream := func(r io.ReadCloser, isErr bool) {
		defer func() { outputDone <- struct{}{} }()
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			raw := scanner.Text()
			if e.outputCallback != nil {
				e.outputCallback(process.TaskID, raw, isErr)
			}
			// A redraw line can carry several CR-separated segments
			// ("Wait...\r0g 0:..."); the last segment that parses as a status
			// line wins.
			var last johnStatus
			var ok bool
			for _, seg := range strings.Split(raw, "\r") {
				if st, good := parseJohnStatusLine(seg); good {
					last, ok = st, true
				}
			}
			if ok {
				e.emitStatus(process, last)
			}
		}
	}
	go readStream(stdoutPipe, false)
	go readStream(stderrPipe, true)

	if err := process.Cmd.Start(); err != nil {
		debug.Error("Failed to start john process: %v", err)
		e.sendErrorProgress(process, fmt.Sprintf("Failed to start john: %v", err))
		return
	}
	process.IsRunning = true
	debug.Info("John process started with PID %d for task %s", process.Cmd.Process.Pid, process.TaskID)

	interval := time.Duration(process.Assignment.ReportInterval) * time.Second
	if interval <= 0 {
		interval = defaultJohnStatusInterval
	}
	signalCtx, signalCancel := context.WithCancel(ctx)
	go e.statusSignalLoop(signalCtx, process, interval)

	done := make(chan error, 1)
	go func() { done <- process.Cmd.Wait() }()

	select {
	case <-ctx.Done():
		debug.Info("Context cancelled for john task %s, terminating process group", process.TaskID)
		signalCancel()
		terminateJohnProcess(process.Cmd)
		time.Sleep(200 * time.Millisecond)
		killJohnProcess(process.Cmd)
		<-done // reap Wait so the pipes close and readers can finish
		process.IsRunning = false
		drainReaders(outputDone)
		e.syncCracks(process) // capture anything cracked before the stop
		e.sendStopped(process)

	case waitErr := <-done:
		signalCancel()
		process.IsRunning = false
		// Wait for the readers to drain so the final DONE status line is parsed
		// before we read LastProgress.
		drainReaders(outputDone)
		// Pull every crack out of the pot via --show before deciding completion.
		e.syncCracks(process)
		e.handleJohnExit(process, waitErr)
	}
}

// drainReaders waits (bounded) for both output-reader goroutines to finish.
func drainReaders(outputDone chan struct{}) {
	for i := 0; i < 2; i++ {
		select {
		case <-outputDone:
		case <-time.After(30 * time.Second):
		}
	}
}

// statusSignalLoop pokes john with SIGUSR1 so it emits a status line, and syncs
// cracks incrementally so a crack is not lost if the instance is torn down
// mid-run (cf. GH #92). It fires once ~2s after start (fast first update) and
// then on the interval.
func (e *JohnExecutor) statusSignalLoop(ctx context.Context, process *HashcatProcess, interval time.Duration) {
	first := time.NewTimer(2 * time.Second)
	defer first.Stop()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-first.C:
			if err := signalJohnStatus(process.Cmd); err != nil {
				debug.Debug("John status signal (first) for task %s: %v", process.TaskID, err)
			}
		case <-ticker.C:
			if err := signalJohnStatus(process.Cmd); err != nil {
				debug.Debug("John status signal for task %s: %v", process.TaskID, err)
			}
			// Incremental crack capture between status pokes.
			e.syncCracks(process)
		}
	}
}

// emitStatus maps a parsed John status line onto JobProgress and sends it as a
// "running" update. Percent-bearing lines are converted to effective/base
// progress against the assignment's keyspace range (same source the mock uses);
// a line with no percent (pure wordlist, unknown keyspace) reports liveness
// only — hash rate and session crack count — with zero progress.
func (e *JohnExecutor) emitStatus(process *HashcatProcess, st johnStatus) {
	firstUpdate := process.LastProgress == nil

	totalKeyspace := process.Assignment.KeyspaceEnd - process.Assignment.KeyspaceStart
	effectiveKeyspace := process.Assignment.EffectiveKeyspaceEnd - process.Assignment.EffectiveKeyspaceStart
	if effectiveKeyspace <= 0 {
		effectiveKeyspace = totalKeyspace
	}

	// GuessCount is parsed as int64; CrackedCount is int. Clamp before the
	// narrowing conversion so a bogus count from a corrupted status line cannot
	// wrap on 32-bit builds. A session realistically cracks far fewer than MaxInt32.
	var cracked int
	if st.GuessCount > math.MaxInt32 {
		cracked = math.MaxInt32
	} else if st.GuessCount < 0 {
		cracked = 0
	} else {
		cracked = int(st.GuessCount)
	}

	progress := &JobProgress{
		TaskID:        process.TaskID,
		HashRate:      st.CryptRate, // c/s is John's closest analog to hashcat H/s
		CrackedCount:  cracked,
		IsFirstUpdate: firstUpdate,
	}

	switch {
	case st.Done:
		progress.ProgressPercent = 100
		progress.EffectiveProgress = effectiveKeyspace
		progress.KeyspaceProcessed = totalKeyspace
	case st.HasPercent:
		progress.ProgressPercent = st.Percent
		if effectiveKeyspace > 0 {
			progress.EffectiveProgress = int64(st.Percent / 100.0 * float64(effectiveKeyspace))
		}
		if totalKeyspace > 0 {
			progress.KeyspaceProcessed = int64(st.Percent / 100.0 * float64(totalKeyspace))
		}
	default:
		// No knowable keyspace: liveness only (percent stays 0).
	}

	if firstUpdate && effectiveKeyspace > 0 {
		ek := effectiveKeyspace
		progress.TotalEffectiveKeyspace = &ek
	}

	e.sendProgress(process, progress, "running")
	process.LastProgress = progress
	process.LastCheckpoint = time.Now()
}

// syncCracks runs `john --show`, parses <LOGIN>:<PLAINTEXT> pairs out of the
// pot, and records any new ones to the outfile + a crack batch. Safe to call
// repeatedly (dedup in recordCracks) and when the pot does not exist yet.
func (e *JohnExecutor) syncCracks(process *HashcatProcess) {
	format := process.Assignment.JohnFormat
	potPath := process.PotFile
	if format == "" || potPath == "" {
		return
	}
	if _, err := os.Stat(potPath); os.IsNotExist(err) {
		return // nothing cracked yet
	}
	johnBinary, err := resolveJohnBinary(e.dataDirectory, process.Assignment.BinaryPath)
	if err != nil {
		debug.Warning("John crack-sync: cannot resolve binary for task %s: %v", process.TaskID, err)
		return
	}
	inputFile := e.johnInputFile(process.Assignment)
	cmd := exec.Command(johnBinary, buildJohnShowArgs(format, potPath, inputFile)...)
	cmd.Dir = filepath.Dir(johnBinary)
	out, err := cmd.Output() // --show writes cracks to stdout; exits 0 normally
	if err != nil {
		debug.Warning("John --show for task %s returned error (parsing stdout anyway): %v", process.TaskID, err)
	}
	cracks := parseJohnShowOutput(string(out))
	if len(cracks) == 0 {
		return
	}
	e.recordCracks(process, cracks)
}

// recordCracks dedups the --show cracks against what has already been written,
// appends the fresh ones to the shared outfile in hash:plain form, and sends a
// crack batch. Dedup + append run under OutfileMutex so concurrent syncs (the
// incremental tick vs. the final sync on exit) cannot double-write a line.
func (e *JohnExecutor) recordCracks(process *HashcatProcess, cracks []johnShowCrack) {
	var fresh []CrackedHash

	process.OutfileMutex.Lock()
	if process.OutfileSentHashes == nil {
		process.OutfileSentHashes = make(map[string]bool)
	}
	var f *os.File
	for _, c := range cracks {
		line := c.Login + ":" + c.Plain
		if process.OutfileSentHashes[line] {
			continue
		}
		process.OutfileSentHashes[line] = true
		// NOTE(phase 4): Login is the backend TAG embedded in the input file;
		// the backend maps TAG->hash_value. The agent only forwards tag:plain in
		// the hashcat outfile protocol and does NOT build the tag->hash map here.
		ch := CrackedHash{Hash: c.Login, Plain: c.Plain}
		fresh = append(fresh, ch)
		if process.OutfilePath != "" {
			if f == nil {
				var oerr error
				f, oerr = os.OpenFile(process.OutfilePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
				if oerr != nil {
					debug.Warning("John crack-sync: cannot open outfile %s: %v", process.OutfilePath, oerr)
				}
			}
			if f != nil {
				fmt.Fprintf(f, "%s:%s\n", ch.Hash, ch.Plain)
			}
		}
	}
	if f != nil {
		f.Close()
	}
	process.OutfileMutex.Unlock()

	if len(fresh) == 0 {
		return
	}
	e.sendProgress(process, &JobProgress{
		TaskID:        process.TaskID,
		CrackedCount:  len(fresh),
		CrackedHashes: fresh,
	}, "cracked")
	debug.Info("John task %s: captured %d new crack(s) via --show", process.TaskID, len(fresh))
}

// handleJohnExit maps the john exit to a terminal status, mirroring how the
// hashcat executor reports completion/failure/stop upward.
func (e *JohnExecutor) handleJohnExit(process *HashcatProcess, waitErr error) {
	if waitErr == nil {
		// Exit 0 = "Session completed" (whether it cracked or exhausted). Unlike
		// hashcat, a fast exit-0 with no captured status line is a legitimate
		// completion for John, so we complete it rather than fail a no-op.
		debug.Info("John task %s completed (exit 0)", process.TaskID)
		e.sendCompleted(process)
		return
	}

	errStr := waitErr.Error()
	// A signal kill (StopTask / context cancel / agent shutdown) is a clean stop,
	// not a failure — preserve progress so the remainder re-dispatches.
	if strings.Contains(errStr, "signal: interrupt") ||
		strings.Contains(errStr, "signal: terminated") ||
		strings.Contains(errStr, "signal: killed") {
		debug.Info("John task %s killed by signal (%s) — treating as stopped, preserving progress", process.TaskID, errStr)
		e.sendStopped(process)
		return
	}

	exitErr, ok := waitErr.(*exec.ExitError)
	if !ok {
		e.sendErrorProgress(process, fmt.Sprintf("John process failed: %v", waitErr))
		return
	}
	exitCode := exitErr.ExitCode()
	switch johnExitStatus(exitCode) {
	case "completed":
		debug.Info("John task %s completed (exit %d)", process.TaskID, exitCode)
		e.sendCompleted(process)
	case "stopped":
		debug.Info("John task %s stopped cleanly (exit %d, e.g. --max-run-time) — preserving progress", process.TaskID, exitCode)
		e.sendStopped(process)
	default:
		debug.Warning("John task %s failed with exit code %d", process.TaskID, exitCode)
		e.sendErrorProgress(process, fmt.Sprintf("John failed with exit code %d", exitCode))
	}
}

// sendCompleted sends the terminal "completed" progress (100%) with the keyspace
// accounting the backend expects, mirroring the hashcat exhausted/OK path.
func (e *JohnExecutor) sendCompleted(process *HashcatProcess) {
	totalKeyspace := process.Assignment.KeyspaceEnd - process.Assignment.KeyspaceStart
	effectiveKeyspace := process.Assignment.EffectiveKeyspaceEnd - process.Assignment.EffectiveKeyspaceStart
	if effectiveKeyspace <= 0 {
		effectiveKeyspace = totalKeyspace
	}
	var crackedCount int
	var totalEff *int64
	if process.LastProgress != nil {
		crackedCount = process.LastProgress.CrackedCount
		totalEff = process.LastProgress.TotalEffectiveKeyspace
	}
	if totalEff == nil && effectiveKeyspace > 0 {
		ek := effectiveKeyspace
		totalEff = &ek
	}
	e.sendProgress(process, &JobProgress{
		TaskID:                 process.TaskID,
		KeyspaceProcessed:      totalKeyspace,
		EffectiveProgress:      effectiveKeyspace,
		ProgressPercent:        100.0,
		TotalEffectiveKeyspace: totalEff,
		CrackedCount:           crackedCount,
	}, "completed")
}

// sendStopped sends a terminal "stopped" progress that PRESERVES the last known
// progress, so the backend truncates the interval there and re-dispatches the
// remainder with no lost work (same contract as the hashcat stop path).
func (e *JohnExecutor) sendStopped(process *HashcatProcess) {
	p := &JobProgress{TaskID: process.TaskID}
	if process.LastProgress != nil {
		p.KeyspaceProcessed = process.LastProgress.KeyspaceProcessed
		p.EffectiveProgress = process.LastProgress.EffectiveProgress
		p.ProgressPercent = process.LastProgress.ProgressPercent
		p.HashRate = process.LastProgress.HashRate
		p.TotalEffectiveKeyspace = process.LastProgress.TotalEffectiveKeyspace
		p.CrackedCount = process.LastProgress.CrackedCount
	}
	e.sendProgress(process, p, "stopped")
}

// sendProgress sets the status and non-blockingly enqueues the update, matching
// HashcatExecutor.sendProgressUpdate's drop-if-full behavior. Uses the shared
// panic-safe send so a teardown racing a late status line drops cleanly rather
// than panicking on a closed channel.
func (e *JohnExecutor) sendProgress(process *HashcatProcess, progress *JobProgress, status string) {
	progress.Status = status
	process.trySendProgress(process.TaskID, progress)
}

// sendErrorProgress sends a terminal "failed" progress.
func (e *JohnExecutor) sendErrorProgress(process *HashcatProcess, errorMsg string) {
	e.sendProgress(process, &JobProgress{
		TaskID:       process.TaskID,
		ErrorMessage: errorMsg,
	}, "failed")
}

// StopTask cancels a running task and waits (bounded) for its cracks to flush
// and the process to tear down, so a stop-ack means the cracks are on the wire
// (GH #92). stopDrainTimeout is shared with the hashcat executor.
func (e *JohnExecutor) StopTask(taskID string) error {
	e.mutex.Lock()
	process, exists := e.activeProcesses[taskID]
	e.mutex.Unlock()
	if !exists {
		return fmt.Errorf("task %s not found", taskID)
	}

	process.Cancel()

	if process.Finished != nil {
		select {
		case <-process.Finished:
		case <-time.After(stopDrainTimeout):
			debug.Warning("John StopTask: task %s did not finish draining within %s; acking anyway", taskID, stopDrainTimeout)
		}
	}
	return nil
}

// GetTaskProgress returns the last known progress for a task.
func (e *JohnExecutor) GetTaskProgress(taskID string) (*JobProgress, error) {
	e.mutex.RLock()
	defer e.mutex.RUnlock()
	process, exists := e.activeProcesses[taskID]
	if !exists {
		return nil, fmt.Errorf("task %s not found", taskID)
	}
	return process.LastProgress, nil
}

// GetActiveTaskIDs returns the IDs of currently running John tasks.
func (e *JohnExecutor) GetActiveTaskIDs() []string {
	e.mutex.RLock()
	defer e.mutex.RUnlock()
	var taskIDs []string
	for taskID := range e.activeProcesses {
		taskIDs = append(taskIDs, taskID)
	}
	return taskIDs
}

// ForceCleanup cancels all active John tasks and clears the tracking map. Each
// run goroutine's defer SIGKILLs its own process group as it unwinds.
func (e *JohnExecutor) ForceCleanup() error {
	debug.Info("Forcing cleanup of all john processes")
	e.mutex.Lock()
	for taskID, process := range e.activeProcesses {
		debug.Info("Cancelling john task %s", taskID)
		process.Cancel()
	}
	e.activeProcesses = make(map[string]*HashcatProcess)
	e.mutex.Unlock()
	return nil
}

// RunSpeedTest benchmarks a John format with `john --test=<N> --format=<FMT>`
// and returns the realistic crypts-per-second speed in the SAME shape and units
// the hashcat executor's RunSpeedTest uses:
//
//	totalSpeed             — c/s real parsed from `--test` (John's analog of H/s)
//	deviceSpeeds           — a single logical CPU "device" (John CPU has no
//	                         per-GPU breakdown; mirrors hashcat's 1-device shape)
//	totalEffectiveKeyspace — 0: John keyspace is sized by the BACKEND as virtual
//	                         nodes (Package A), NOT derived from this benchmark,
//	                         just as hashcat's agentBaseKeyspace is now always 0.
//	agentBaseKeyspace      — 0 (unused; kept for wire/shape parity)
//
// minStatusUpdates is accepted for interface parity but unused: `john --test`
// self-times a fixed measurement window per salt cost and emits its result in
// one shot, so there is no status-tick cadence to collect like hashcat.
//
// It REFUSES (returns an error, never a fabricated speed) when JohnFormat is
// empty or `--test` yields no parseable 'c/s real' value — a wrong speed would
// corrupt the scheduler's sizeChunk / virtual-node estimates.
func (e *JohnExecutor) RunSpeedTest(ctx context.Context, assignment *JobTaskAssignment, testDuration int, minStatusUpdates int) (int64, []DeviceSpeed, int64, int64, error) {
	_ = minStatusUpdates // see doc comment: no status-tick cadence for `john --test`

	format := strings.TrimSpace(assignment.JohnFormat)
	if format == "" {
		return 0, nil, 0, 0, fmt.Errorf("john speed test requires a non-empty --format (none on assignment)")
	}

	johnBinary, err := resolveJohnBinary(e.dataDirectory, assignment.BinaryPath)
	if err != nil {
		return 0, nil, 0, 0, fmt.Errorf("failed to resolve john binary: %w", err)
	}

	dur := testDuration
	if dur < 1 {
		dur = defaultJohnTestDuration
	}

	args := []string{fmt.Sprintf("--test=%d", dur), "--format=" + format}
	cmd := exec.CommandContext(ctx, johnBinary, args...)
	// Run from the binary's directory so john finds its run/ relatives (conf, etc.),
	// exactly as buildJohnCommand does for a real task.
	cmd.Dir = filepath.Dir(johnBinary)
	debug.Info("Running john speed test for format %s (duration %ds): %s %s",
		format, dur, johnBinary, strings.Join(args, " "))

	// `john --test` prints its benchmark to stdout and warnings to stderr;
	// combine so a rate line is parsed regardless of stream, and so the error
	// path can surface john's own diagnostic (e.g. "Unknown ciphertext format").
	out, runErr := cmd.CombinedOutput()

	speed, parseErr := parseJohnTestSpeed(string(out))
	if parseErr != nil {
		if runErr != nil {
			return 0, nil, 0, 0, fmt.Errorf("john --test (format %q) failed: %v: %s",
				format, runErr, strings.TrimSpace(string(out)))
		}
		return 0, nil, 0, 0, fmt.Errorf("john --test (format %q): %w", format, parseErr)
	}

	debug.Info("John speed test for format %s: %d c/s real", format, speed)

	// One logical CPU "device" mirrors hashcat's 1-device DeviceSpeed shape; the
	// backend keys off total speed and treats device speeds as informational.
	deviceSpeeds := []DeviceSpeed{{DeviceID: 1, DeviceName: "CPU", Speed: speed}}
	return speed, deviceSpeeds, 0, 0, nil
}

// RetransmitOutfile reads a task's entire outfile and returns all cracks. John
// outfile lines are TAG:PLAINTEXT (plaintext may contain colons, the tag does
// not), so each line splits on its FIRST colon.
func (e *JohnExecutor) RetransmitOutfile(taskID string) ([]CrackedHash, error) {
	outfilePath := e.johnOutfilePath(taskID)
	if _, err := os.Stat(outfilePath); os.IsNotExist(err) {
		return nil, nil // no cracks to retransmit
	}
	file, err := os.Open(outfilePath)
	if err != nil {
		return nil, fmt.Errorf("failed to open outfile for retransmit: %w", err)
	}
	defer file.Close()

	var cracks []CrackedHash
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 10*1024*1024)
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			continue
		}
		idx := strings.IndexByte(line, ':')
		if idx < 0 {
			debug.Warning("Invalid john outfile line format in task %s outfile", taskID)
			continue
		}
		cracks = append(cracks, CrackedHash{Hash: line[:idx], Plain: line[idx+1:]})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error reading outfile: %w", err)
	}
	debug.Info("Read %d cracks from john outfile for task %s retransmission", len(cracks), taskID)
	return cracks, nil
}

// DeleteOutfile removes a task's outfile after backend confirmation and best-effort
// removes any leftover per-task pot (normally cleared when the run goroutine exits).
func (e *JohnExecutor) DeleteOutfile(taskID string) error {
	outfilePath := e.johnOutfilePath(taskID)
	if _, err := os.Stat(outfilePath); err == nil {
		if rmErr := os.Remove(outfilePath); rmErr != nil {
			return fmt.Errorf("failed to delete outfile: %w", rmErr)
		}
	}
	os.Remove(e.johnPotPath(taskID))
	debug.Info("Deleted john outfile (and any pot) for task %s", taskID)
	return nil
}

// GetPendingOutfiles returns all task IDs with unacknowledged outfiles and the
// currently running task (shared outfile layout with the hashcat executor).
func (e *JohnExecutor) GetPendingOutfiles() (taskIDs []string, currentTaskID string, err error) {
	outfileDir := filepath.Join(e.dataDirectory, "outfile")
	if _, statErr := os.Stat(outfileDir); os.IsNotExist(statErr) {
		return nil, "", nil
	}
	entries, err := os.ReadDir(outfileDir)
	if err != nil {
		return nil, "", fmt.Errorf("failed to read outfile directory: %w", err)
	}

	e.mutex.RLock()
	for _, process := range e.activeProcesses {
		if process.IsRunning {
			currentTaskID = process.TaskID
			break
		}
	}
	e.mutex.RUnlock()

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasSuffix(name, ".txt") {
			id := strings.TrimSuffix(name, ".txt")
			if len(id) == 36 && strings.Count(id, "-") == 4 {
				taskIDs = append(taskIDs, id)
			}
		}
	}
	debug.Info("Found %d pending john outfiles (current task: %s)", len(taskIDs), currentTaskID)
	return taskIDs, currentTaskID, nil
}

// GetOutfileLineCount returns the number of lines in a task's outfile.
func (e *JohnExecutor) GetOutfileLineCount(taskID string) (int64, error) {
	file, err := os.Open(e.johnOutfilePath(taskID))
	if err != nil {
		return 0, err
	}
	defer file.Close()

	var count int64
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		count++
	}
	if err := scanner.Err(); err != nil {
		return 0, fmt.Errorf("error scanning outfile: %w", err)
	}
	return count, nil
}

// errNoJohnBinaryAssigned mirrors errNoBinaryAssigned for the John engine. The
// TASK_NO_BINARY prefix is the typed code the backend classifier checks before
// its "binary not synced yet" markers, so an empty path is not mistaken for a
// transient file-sync delay (GH #91).
var errNoJohnBinaryAssigned = errors.New("TASK_NO_BINARY: no john binary is assigned to this task (empty binary path)")

/*
 * resolveJohnBinary resolves the John the Ripper executable path from an
 * assignment's binary path. It mirrors HashcatExecutor.resolveHashcatBinary
 * (binaries/<id> directory resolution, incomplete-extraction refusal with the
 * "but not extracted" substring errorclass keys on, direct-path fallback) with
 * one engine difference: a jumbo build keeps its executable under a run/
 * subdirectory, which hashcat does not use -- so the candidate list is rooted
 * at run/ with a flattened fallback, and the archive glob is .zip not .7z.
 */
func resolveJohnBinary(dataDirectory, binaryPath string) (string, error) {
	debug.Info("Resolving john binary from path: %s", binaryPath)

	if strings.TrimSpace(binaryPath) == "" {
		return "", errNoJohnBinaryAssigned
	}

	var binaryDir string
	switch {
	case strings.HasPrefix(binaryPath, "binaries/john_"):
		// Old format: binaries/john_<id>
		binaryDir = filepath.Join(dataDirectory, "binaries", strings.TrimPrefix(binaryPath, "binaries/john_"))
	case strings.HasPrefix(binaryPath, "binaries/"):
		// New format: just the binary ID
		binaryDir = filepath.Join(dataDirectory, "binaries", strings.TrimPrefix(binaryPath, "binaries/"))
	default:
		// Direct path or other format.
		if isUsableBinary(binaryPath) {
			return binaryPath, nil
		}
		fullPath := filepath.Join(dataDirectory, binaryPath)
		if isUsableBinary(fullPath) {
			return fullPath, nil
		}
		return "", fmt.Errorf("invalid binary path format: %s", binaryPath)
	}

	// John (jumbo) keeps its executable under run/; prefer that, fall back to a
	// flattened layout.
	var possiblePaths []string
	switch runtime.GOOS {
	case "windows":
		possiblePaths = []string{
			filepath.Join(binaryDir, "run", "john.exe"),
			filepath.Join(binaryDir, "run", "john"),
			filepath.Join(binaryDir, "john.exe"),
			filepath.Join(binaryDir, "john"),
		}
	default:
		possiblePaths = []string{
			filepath.Join(binaryDir, "run", "john"),
			filepath.Join(binaryDir, "john"),
		}
	}

	// Refuse an incomplete extraction before probing for a name -- same reasoning
	// as resolveHashcatBinary. The "but not extracted" substring is what
	// errorclass matches to classify this as CategoryAgentNotReady.
	if !filesync.IsBinaryExtracted(binaryDir) {
		if archives, _ := filepath.Glob(filepath.Join(binaryDir, "*.zip")); len(archives) > 0 {
			return "", fmt.Errorf("john archive found at %s but not extracted completely yet",
				filepath.Base(archives[0]))
		}
		return "", fmt.Errorf("john binary not found in directory %s (nothing extracted there)", binaryDir)
	}

	for _, path := range possiblePaths {
		if isUsableBinary(path) {
			debug.Info("Found john binary for %s at: %s", runtime.GOOS, path)
			return path, nil
		}
	}

	if archives, _ := filepath.Glob(filepath.Join(binaryDir, "*.zip")); len(archives) > 0 {
		return "", fmt.Errorf("john archive found at %s but not extracted. Please ensure file sync extracts binaries", archives[0])
	}

	return "", fmt.Errorf("john binary not found in directory %s. Checked paths: %v", binaryDir, possiblePaths)
}
