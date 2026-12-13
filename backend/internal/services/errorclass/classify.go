// Package errorclass classifies hashcat/agent failure messages into handling
// categories so the scheduler can react correctly: fail the job vs. fail over
// to another agent vs. retry. It is the single source of truth shared by the
// benchmark-failure and task-failure attribution paths.
//
// Classification is driven by (a) typed error codes the agent emits (preferred,
// unambiguous) and (b) substring matching on the raw hashcat/agent message
// (fallback for agents that don't yet emit a code, and for surfacing detail).
// Keep the typed-code constants in sync with the agent
// (agent/internal/jobs/hashcat_executor.go) and the websocket service.
package errorclass

import "strings"

// Category is the handling bucket a failure falls into.
type Category string

const (
	// CategoryHashlistFatal: hashcat rejected the hashlist for the configured
	// hash type (every line is wrong). No agent can run it — fail the job and
	// every sibling job on the same hashlist; recovery is to change the type.
	CategoryHashlistFatal Category = "hashlist_fatal"

	// CategoryJobConfig: the job's own configuration is invalid (bad mask,
	// charset, rule syntax, increment range). No agent can run it as configured
	// — fail this job with an actionable reason, but DON'T blame the agent.
	CategoryJobConfig Category = "job_config"

	// CategoryAgentPersistent: an agent-local fault that won't fix itself by
	// retrying here — missing/incompatible GPU driver or runtime, no device,
	// self-test/autotune failure. Fail over to other agents; surface on the
	// agent and (with corroboration) quarantine it. Other agents likely succeed.
	CategoryAgentPersistent Category = "agent_persistent"

	// CategoryAgentTransient: a transient/recoverable agent-local condition —
	// out of memory, GPU watchdog/thermal, disk full, network drop, cold-cache
	// benchmark timeout. Retry (same or other agent) before any cooldown; never
	// quarantine a healthy agent on a blip.
	CategoryAgentTransient Category = "agent_transient"

	// CategoryUnknown: unrecognized. Treated conservatively like a transient
	// fault (capped retries) so a novel error neither disables a good agent nor
	// loops forever (the per-tuple hard cap still applies).
	CategoryUnknown Category = "unknown"

	/*
	 * CategoryAgentNotReady: the agent does not yet have what it needs to run —
	 * most often the hashcat binary, which arrives by file sync after the agent
	 * registers.
	 *
	 * This is NOT evidence about the agent, and unlike a transient fault it is
	 * not even a failed attempt: nothing was tried. It must therefore not count
	 * toward the failure threshold at all. Before this existed, a freshly
	 * provisioned agent reported "hashcat binary not found", which matched no
	 * marker, fell through to Unknown, counted as transient, and hit the
	 * threshold three times inside eleven seconds -- earning a 24-hour
	 * blocklist for a condition that resolved itself thirty seconds later.
	 */
	CategoryAgentNotReady Category = "agent_not_ready"
)

// IsTransient reports whether the category should be retried rather than
// treated as agent-specific evidence (transient + unknown).
//
// CategoryAgentNotReady is deliberately excluded. It is retryable, but callers
// must not treat it as a failed ATTEMPT -- see IsNotReady, which they should
// check first and return on.
func (c Category) IsTransient() bool {
	return c == CategoryAgentTransient || c == CategoryUnknown
}

// IsNotReady reports that nothing was actually attempted because the agent was
// not provisioned yet. Callers should return before recording a failure.
func (c Category) IsNotReady() bool {
	return c == CategoryAgentNotReady
}

// benchmarkTimeoutMarkers identify a benchmark/speed-test that ran OUT OF TIME
// rather than producing a definite failure (dead GPU, bad hashlist). This is a
// narrower question than the transient-category markers: it must match ONLY
// the timeout shape, because the sole caller (AttributeBenchmarkFailure, for a
// network_direct agent) uses it to exempt the attempt from the blocklist and
// job-fail counters — a privilege that must not extend to OOM/watchdog/driver
// faults, which still need the per-tuple hard cap as a safety valve.
//
//   - "benchmark_timeout": the agent's own typed code for a cold-cache benchmark
//     that didn't finish in the speed-test window.
//   - the server-side wait message from MarkTimedOutBenchmarksAsFailed
//     ("Benchmark timed out waiting for agent response").
//   - the Go context/deadline strings a slow share read surfaces.
var benchmarkTimeoutMarkers = []string{
	"benchmark_timeout",
	"benchmark timed out",
	"timed out waiting for agent",
	"context deadline exceeded",
	"i/o timeout",
}

// IsBenchmarkTimeout reports whether message describes a benchmark/speed-test
// that exceeded its window (as opposed to failing outright). Case-insensitive
// substring. Used to treat a network_direct agent's cold-read-off-a-high-
// latency-share benchmark timeout as a non-counting transient (WS10 C2.4): the
// share, not the agent, is slow, so it must never march the job toward a fail.
func IsBenchmarkTimeout(message string) bool {
	return containsAny(strings.ToLower(message), benchmarkTimeoutMarkers)
}

/*
 * agentNotReadyMarkers indicate the agent had not finished provisioning for this
 * job. The typed code is emitted by the agent's benchmark pre-flight; the bare
 * strings catch an older agent that predates it, and the executor's own
 * resolveHashcatBinary message, which is what we actually saw in production.
 */
var agentNotReadyMarkers = []string{
	"agent_not_provisioned",
	"agent not provisioned",
	"hashcat binary not found",
	"failed to resolve hashcat binary",
	"but not extracted",
	"failed to ensure hashcat binary",
	// John engine: the John executor emits these when its binary has not synced
	// yet (john_executor.go resolveJohnBinary / RunSpeedTest). Both are
	// John-specific substrings that cannot match a hashcat message. The other
	// John binary-resolution shapes it emits -- the shared "but not extracted"
	// (john archive present, not unpacked) and the "TASK_NO_BINARY" typed code
	// (empty binary path) -- are already handled above and by the early
	// task_no_binary check in Classify, so they are not duplicated here.
	"failed to resolve john binary",
	"john binary not found",
}

// hashlistFatalMarkers indicate the hashlist content is wrong for the chosen
// hash mode — hashcat rejects every line. Mirrors the agent's detection and the
// hashcat tokenizer error strings.
var hashlistFatalMarkers = []string{
	"benchmark_no_hashes_loaded",
	"hashlist_rejected",
	"no hashes loaded",
	"token length exception",
	"separator unmatched",
	"salt-value exception",
	"salt-length exception",
	"signature unmatched",
	"hash-encoding exception",
	// John engine: "No password hashes loaded (see FAQ)" -- the hashlist yielded
	// nothing loadable for the chosen John format. This is the John analog of
	// hashcat's "no hashes loaded" above and belongs in the same hashlist-fatal
	// bucket. The substring contains "password", so it never matches hashcat's
	// "No hashes loaded." message -- hashcat classification is unchanged.
	"no password hashes loaded",
}

// jobConfigMarkers indicate the job's attack configuration is invalid.
var jobConfigMarkers = []string{
	"invalid mask",
	"invalid charset",
	"invalid rule",
	"syntax error in rule",
	"skipping invalid or unsupported rule",
	"mask length is too",
	"increment is not allowed",
	// John engine: a misspelled/unknown format ("Error: No format matched
	// requested name '<x>'") or a bad flag left in additional args ("Unknown
	// option: \"--x\""). The job or its args are wrong, so retrying cannot help
	// -- the same job-config bucket hashcat's bad-mask/bad-rule markers use. Both
	// substrings are John-specific and cannot match a hashcat message.
	"no format matched requested name",
	"unknown option:",
}

// agentPersistentMarkers indicate an agent-local hardware/driver fault that
// retrying on the same agent won't fix.
var agentPersistentMarkers = []string{
	"benchmark_zero_speed",
	"agent_no_device",
	"agent_driver",
	"no devices found",
	"no devices left",
	"cl_device_not_found",
	"clgetdeviceids",
	"clgetplatformids",
	"cuinit",
	"no cuda-capable device",
	"no opencl",
	"compatible platform found",
	"self-test failed",
	"selftest failed",
	// Bare "autotune" wording from agents that don't emit the typed code stays
	// persistent. The typed AGENT_AUTOTUNE code is intercepted earlier in
	// Classify and treated as transient (the agent already retried with --force).
	"autotune",
}

// agentTransientMarkers indicate a recoverable, often momentary condition.
var agentTransientMarkers = []string{
	"benchmark_timeout",
	"agent_oom",
	"agent_disk_full",
	"gpu_watchdog",
	"out of memory",
	"cl_out_of_resources",
	"cl_mem_object_allocation_failure",
	"cudaerrormemoryallocation",
	"no space left on device",
	"enospc",
	"watchdog",
	"temperature limit",
	"file already closed",
	"connection reset",
	"broken pipe",
	"context deadline exceeded",
	"i/o timeout",
}

// Classify maps a raw agent/hashcat error message to a handling category.
// Matching is case-insensitive substring; most-severe/most-specific buckets are
// checked first (hashlist > job-config > agent-persistent > agent-transient) so
// an unambiguous "no hashes loaded" is never mistaken for a transient blip.
// An empty message classifies as Unknown.
func Classify(message string) Category {
	if strings.TrimSpace(message) == "" {
		return CategoryUnknown
	}
	m := strings.ToLower(message)
	// Typed-code precedence: AGENT_AUTOTUNE reaches the backend only after the
	// agent already retried the task locally with --force (which bypasses
	// autotune) and it still failed. That's a per-job/per-agent quirk on this
	// hardware, not a broken agent, so classify it transient (retry / fail over,
	// never quarantine) — overriding the generic "autotune" persistent marker
	// below. AGENT_NO_WORK (clean exit that processed nothing) is likewise a
	// re-dispatch, not an agent fault.
	if strings.Contains(m, "agent_autotune") || strings.Contains(m, "agent_no_work") {
		return CategoryAgentTransient
	}
	// TASK_NO_BINARY: the agent received work with no hashcat binary path
	// (GH #91). The dispatchers no longer send such work, so this means a
	// server-side fault, not an agent one. Checked before the not-ready
	// markers, which the agent's wrapping text ("failed to ensure/resolve
	// hashcat binary") would otherwise match and retry forever as "still
	// syncing". Not transient either: transient failures count toward the
	// agent's blocklist threshold. Fail the job with this reason instead.
	if strings.Contains(m, "task_no_binary") {
		return CategoryJobConfig
	}
	// Checked before every marker list: the agent aborts its pre-flight without
	// invoking hashcat, so none of the downstream lists can legitimately match,
	// and misclassifying this as a real failure is what produced the 24h
	// blocklist this category exists to prevent.
	if containsAny(m, agentNotReadyMarkers) {
		return CategoryAgentNotReady
	}
	if containsAny(m, hashlistFatalMarkers) {
		return CategoryHashlistFatal
	}
	if containsAny(m, jobConfigMarkers) {
		return CategoryJobConfig
	}
	if containsAny(m, agentPersistentMarkers) {
		return CategoryAgentPersistent
	}
	if containsAny(m, agentTransientMarkers) {
		return CategoryAgentTransient
	}
	return CategoryUnknown
}

func containsAny(haystack string, needles []string) bool {
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}
