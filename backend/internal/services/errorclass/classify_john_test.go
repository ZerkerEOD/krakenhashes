package errorclass

import "testing"

// TestClassifyJohn covers the John-engine failure strings captured from the
// built john binary and the John executor. Each must land in the same handling
// bucket as hashcat's analogous case, and none may change how a hashcat message
// classifies.
func TestClassifyJohn(t *testing.T) {
	cases := []struct {
		name string
		msg  string
		want Category
	}{
		// Unknown / misspelled --format and a bad flag in additional args are the
		// job's own fault; retrying won't help -> job_config, same as hashcat's
		// bad-mask/bad-rule markers.
		{"john unknown format", "Error: No format matched requested name 'raw-md6'", CategoryJobConfig},
		{"john unknown option", `Unknown option: "--nope"`, CategoryJobConfig},

		// Hashlist yields nothing loadable for the chosen format -> hashlist_fatal,
		// the John analog of hashcat's "No hashes loaded.".
		{"john no hashes", "No password hashes loaded (see FAQ)", CategoryHashlistFatal},

		// John binary not synced yet -> agent_not_ready (must NOT count as a failed
		// attempt). John-specific strings, plus the shared not-ready shapes.
		{"john resolve binary", "failed to resolve john binary: open /data/.../john: no such file or directory", CategoryAgentNotReady},
		{"john binary missing", "john binary not found in directory /data/krakenhashes/binaries/42 (nothing extracted there)", CategoryAgentNotReady},
		{"john archive not extracted", "john archive found at /data/x.7z but not extracted completely yet", CategoryAgentNotReady},

		// Shared typed code: an empty binary path is a server-side fault -> job_config
		// (handled by the early task_no_binary check, same as hashcat).
		{"john task no binary", "TASK_NO_BINARY: no john binary is assigned to this task (empty binary path)", CategoryJobConfig},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Classify(tc.msg); got != tc.want {
				t.Fatalf("Classify(%q) = %q, want %q", tc.msg, got, tc.want)
			}
		})
	}
}

// TestClassifyHashcatUnchangedByJohnMarkers re-asserts representative hashcat
// messages after the John markers were added. The John substrings all contain
// "john" or "password"/"requested name" wording that cannot appear in these
// hashcat messages, so none of these must shift bucket.
func TestClassifyHashcatUnchangedByJohnMarkers(t *testing.T) {
	cases := []struct {
		name string
		msg  string
		want Category
	}{
		{"hashcat no hashes", "No hashes loaded.", CategoryHashlistFatal},
		{"hashcat binary not found", "hashcat binary not found", CategoryAgentNotReady},
		{"hashcat resolve binary", "failed to resolve hashcat binary: ...", CategoryAgentNotReady},
		{"hashcat invalid mask", "Invalid mask '?z' in mask-file", CategoryJobConfig},
		{"hashcat zero speed", "BENCHMARK_ZERO_SPEED: every device reported 0 H/s", CategoryAgentPersistent},
		{"hashcat oom", "clEnqueueNDRangeKernel(): CL_OUT_OF_RESOURCES", CategoryAgentTransient},
		{"hashcat unknown", "something totally unexpected happened", CategoryUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Classify(tc.msg); got != tc.want {
				t.Fatalf("Classify(%q) = %q, want %q", tc.msg, got, tc.want)
			}
		})
	}
}
