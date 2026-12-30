// Package readiness holds the process-wide startup readiness + migration progress
// snapshot. The HTTP server binds EARLY (so liveness/startup probes pass while the
// slow startup work runs), and the slow work (the ref_count populate migration and
// the potfile bloom-filter load) runs asynchronously and reports here. Until every
// tracked component is done, the app is "not ready": the readiness probe returns
// 503 and non-health routes are refused, so no traffic hits an inconsistent
// ref_count or an unloaded bloom filter.
package readiness

import (
	"sync"
	"time"
)

// Phase is a coarse startup stage, surfaced to the migration page so an operator
// can see what is happening and is discouraged from restarting mid-migration.
type Phase string

const (
	PhaseStarting          Phase = "starting"
	PhasePreparing         Phase = "preparing"
	PhaseDroppingIndexes   Phase = "dropping_indexes"
	PhaseBackfilling       Phase = "backfilling"
	PhaseRecreatingIndexes Phase = "recreating_indexes"
	PhaseFinalizing        Phase = "finalizing"
	PhaseReady             Phase = "ready"
)

// Status is the JSON payload served at /api/health/ready. elapsed/eta are computed
// in Snapshot so they are always fresh.
type Status struct {
	Ready          bool    `json:"ready"`
	Phase          Phase   `json:"phase"`
	PhaseLabel     string  `json:"phase_label"`
	Percent        float64 `json:"percent"`
	ElapsedSeconds int64   `json:"elapsed_seconds"`
	ETASeconds     *int64  `json:"eta_seconds,omitempty"`
	Detail         string  `json:"detail,omitempty"`
	Error          string  `json:"error,omitempty"`
}

var (
	mu         sync.RWMutex
	started    time.Time
	ready      bool
	phase      = PhaseStarting
	phaseLabel = "Starting"
	percent    float64
	detail     string
	errMsg     string

	// pending tracks the named async components that must all finish before the
	// app is ready (e.g. "migration", "bloom"). MarkComponentDone clears one;
	// readiness flips to ready only when the set is empty.
	pending = map[string]struct{}{}
)

// Begin records the startup start time and the set of components that gate
// readiness. Call once, before kicking off the async startup work.
func Begin(components ...string) {
	mu.Lock()
	defer mu.Unlock()
	started = time.Now()
	ready = false
	phase = PhaseStarting
	phaseLabel = "Starting"
	percent = 0
	detail = ""
	errMsg = ""
	pending = make(map[string]struct{}, len(components))
	for _, c := range components {
		pending[c] = struct{}{}
	}
}

// Report updates the current phase/progress shown on the migration page. percent
// is the OVERALL 0-100 estimate across all phases (the caller weights phases).
func Report(p Phase, label string, pct float64, det string) {
	mu.Lock()
	defer mu.Unlock()
	phase = p
	phaseLabel = label
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	percent = pct
	detail = det
}

// Fail records a startup error (surfaced on the migration page). It does not flip
// readiness; the caller decides whether to exit or retry.
func Fail(err error) {
	mu.Lock()
	defer mu.Unlock()
	if err != nil {
		errMsg = err.Error()
	}
}

// MarkComponentDone clears one gating component. When none remain, the app is
// marked ready.
func MarkComponentDone(name string) {
	mu.Lock()
	defer mu.Unlock()
	delete(pending, name)
	if len(pending) == 0 {
		ready = true
		phase = PhaseReady
		phaseLabel = "Ready"
		percent = 100
		detail = ""
	}
}

// IsReady reports whether every gating component has finished.
func IsReady() bool {
	mu.RLock()
	defer mu.RUnlock()
	return ready
}

// Snapshot returns the current status with freshly computed elapsed + ETA.
func Snapshot() Status {
	mu.RLock()
	defer mu.RUnlock()

	s := Status{
		Ready:      ready,
		Phase:      phase,
		PhaseLabel: phaseLabel,
		Percent:    percent,
		Detail:     detail,
		Error:      errMsg,
	}
	if !started.IsZero() {
		elapsed := time.Since(started).Seconds()
		s.ElapsedSeconds = int64(elapsed)
		// Linear ETA from overall percent. Omitted when we cannot estimate
		// (not started, already done, or no measurable progress yet).
		if !ready && percent > 1 && percent < 100 && elapsed > 0 {
			remaining := elapsed * (100 - percent) / percent
			eta := int64(remaining)
			s.ETASeconds = &eta
		}
	}
	return s
}
