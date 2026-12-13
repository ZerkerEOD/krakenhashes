package jobs

import (
	"reflect"
	"testing"
)

// The status lines below are copied VERBATIM from the Phase 0 capture of a real
// 1.9.0-jumbo build (scratchpad/john-spike-capture/*). The parser must agree
// with these byte-for-byte, so this is the contract test for SIGUSR1 status
// parsing.

func TestParseJohnStatusLine_Captured(t *testing.T) {
	tests := []struct {
		name string
		line string
		want johnStatus
	}{
		{
			// mask-crack.txt (running, percent + ETA present)
			name: "running_with_percent_and_eta",
			line: "0g 0:00:00:05 0.01% (ETA: 05:40:39) 0g/s 4222Kp/s 4222Kc/s 4222KC/s whngveaa..mgrgveaa",
			want: johnStatus{
				GuessCount: 0, Elapsed: "0:00:00:05",
				HasPercent: true, Percent: 0.01, ETA: "ETA: 05:40:39",
				GuessRate: 0, CandRate: 4222000, CryptRate: 4222000, ComboRate: 4222000,
				Candidate: "whngveaa..mgrgveaa",
			},
		},
		{
			// wl-crack.txt (DONE, one crack)
			name: "done_cracked",
			line: "1g 0:00:00:00 DONE (2026-11-27 16:04) 25.00g/s 75.00p/s 75.00c/s 75.00C/s password..hunter2",
			want: johnStatus{
				GuessCount: 1, Elapsed: "0:00:00:00", Done: true, ETA: "2026-11-27 16:04",
				GuessRate: 25, CandRate: 75, CryptRate: 75, ComboRate: 75,
				Candidate: "password..hunter2",
			},
		},
		{
			// exhausted.txt (DONE, zero cracks)
			name: "done_exhausted_no_crack",
			line: "0g 0:00:00:00 DONE (2026-11-27 16:04) 0g/s 75.00p/s 75.00c/s 75.00C/s password..hunter2",
			want: johnStatus{
				GuessCount: 0, Elapsed: "0:00:00:00", Done: true, ETA: "2026-11-27 16:04",
				GuessRate: 0, CandRate: 75, CryptRate: 75, ComboRate: 75,
				Candidate: "password..hunter2",
			},
		},
		{
			// fork-crack.txt node 1 line (node prefix + DONE)
			name: "fork_node1_done",
			line: "1 1g 0:00:00:00 DONE (2026-11-27 16:04) 25.00g/s 50.00p/s 50.00c/s 50.00C/s password..hunter2",
			want: johnStatus{
				HasNode: true, Node: 1,
				GuessCount: 1, Elapsed: "0:00:00:00", Done: true, ETA: "2026-11-27 16:04",
				GuessRate: 25, CandRate: 50, CryptRate: 50, ComboRate: 50,
				Candidate: "password..hunter2",
			},
		},
		{
			// fork-crack.txt node 2 line (node prefix + single candidate, no "..")
			name: "fork_node2_single_candidate",
			line: "2 0g 0:00:00:00 DONE (2026-11-27 16:04) 0g/s 25.00p/s 25.00c/s 25.00C/s letmein",
			want: johnStatus{
				HasNode: true, Node: 2,
				GuessCount: 0, Elapsed: "0:00:00:00", Done: true, ETA: "2026-11-27 16:04",
				GuessRate: 0, CandRate: 25, CryptRate: 25, ComboRate: 25,
				Candidate: "letmein",
			},
		},
		{
			// A redraw-prefixed line as it arrives on one scanned line
			// ("Wait...\r<status>"): the CR segment after the redraw must win.
			name: "redraw_prefix_cr",
			line: "Wait...\r0g 0:00:00:05 0.01% (ETA: 05:40:39) 0g/s 4222Kp/s 4222Kc/s 4222KC/s whngveaa..mgrgveaa",
			want: johnStatus{
				GuessCount: 0, Elapsed: "0:00:00:05",
				HasPercent: true, Percent: 0.01, ETA: "ETA: 05:40:39",
				GuessRate: 0, CandRate: 4222000, CryptRate: 4222000, ComboRate: 4222000,
				Candidate: "whngveaa..mgrgveaa",
			},
		},
		{
			// Pure wordlist with no knowable keyspace: phase 0 says PCT/ETA are
			// absent (no "%", no "(...)"). Synthetic but grammar-faithful.
			name: "running_no_percent_wordlist",
			line: "0g 0:00:00:05 0g/s 4222Kp/s 4222Kc/s 4222KC/s abc..xyz",
			want: johnStatus{
				GuessCount: 0, Elapsed: "0:00:00:05",
				HasPercent: false, Done: false,
				GuessRate: 0, CandRate: 4222000, CryptRate: 4222000, ComboRate: 4222000,
				Candidate: "abc..xyz",
			},
		},
		{
			// Larger rate suffixes.
			name: "giga_rates",
			line: "3g 0:00:01:00 50.00% (ETA: 12:00:00) 3g/s 1.5Gp/s 2Gc/s 2GC/s aaaa..zzzz",
			want: johnStatus{
				GuessCount: 3, Elapsed: "0:00:01:00",
				HasPercent: true, Percent: 50.0, ETA: "ETA: 12:00:00",
				GuessRate: 3, CandRate: 1500000000, CryptRate: 2000000000, ComboRate: 2000000000,
				Candidate: "aaaa..zzzz",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseJohnStatusLine(tc.line)
			if !ok {
				t.Fatalf("parseJohnStatusLine(%q) = ok false; want a parse", tc.line)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("parseJohnStatusLine(%q)\n got  %+v\n want %+v", tc.line, got, tc.want)
			}
		})
	}
}

// Lines that are NOT status lines must be rejected so the reader can feed every
// stderr/stdout line through the parser without pre-filtering. These include the
// live crack echo (with ANSI codes), banners, and session-end messages.
func TestParseJohnStatusLine_NonStatusRejected(t *testing.T) {
	nonStatus := []string{
		"",
		"Using default input encoding: UTF-8",
		"Loaded 1 password hash (Raw-MD5 [MD5 512/512 AVX-512 16x3])",
		"Warning: no OpenMP support for this hash type, consider --fork=16",
		"Press Ctrl-C to abort, or send SIGUSR1 to john process for status",
		"Node numbers 1-2 of 4",
		"Session completed",
		"Session stopped (max run-time reached)",
		"No password hashes left to crack (see FAQ)",
		"Use the \"--show --format=Raw-MD5\" options to display all of the cracked passwords reliably",
		// live crack echo with ANSI resets (stdout)
		"password\x1b[0m         (?\x1b[0m)     ",
		"1: Warning: Only 2 candidates buffered, minimum 48 needed for performance.",
	}
	for _, line := range nonStatus {
		if st, ok := parseJohnStatusLine(line); ok {
			t.Errorf("parseJohnStatusLine(%q) parsed as status %+v; want rejection", line, st)
		}
	}
}

func TestParseJohnRate(t *testing.T) {
	cases := map[string]int64{
		"":        0,
		"0":       0,
		"25.00":   25,
		"75.00":   75,
		"4222K":   4222000,
		"2M":      2000000,
		"1.5G":    1500000000,
		"2G":      2000000000,
		"1T":      1000000000000,
		"garbage": 0,
	}
	for tok, want := range cases {
		if got := parseJohnRate(tok); got != want {
			t.Errorf("parseJohnRate(%q) = %d; want %d", tok, got, want)
		}
	}
}

func TestParseJohnShowOutput(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []johnShowCrack
	}{
		{
			// wl-show.txt verbatim (login is "?" when the input has no login field)
			name: "single_crack",
			in:   "?:password\n\n1 password hash cracked, 0 left\n",
			want: []johnShowCrack{{Login: "?", Plain: "password"}},
		},
		{
			// Backend tags + a plaintext that itself contains a colon: split on
			// the FIRST colon only, so "p:w2" survives intact.
			name: "multi_crack_colon_in_plain_plural_summary",
			in:   "tag1:pw1\ntag2:p:w2\n\n2 password hashes cracked, 1 left\n",
			want: []johnShowCrack{{Login: "tag1", Plain: "pw1"}, {Login: "tag2", Plain: "p:w2"}},
		},
		{
			name: "no_cracks",
			in:   "\n0 password hashes cracked, 1 left\n",
			want: nil,
		},
		{
			// Summary reached without the preceding blank line (defensive).
			name: "summary_terminates_without_blank",
			in:   "tag:secret\n1 password hash cracked, 0 left\n",
			want: []johnShowCrack{{Login: "tag", Plain: "secret"}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parseJohnShowOutput(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("parseJohnShowOutput(%q)\n got  %+v\n want %+v", tc.in, got, tc.want)
			}
		})
	}
}

func TestBuildJohnArgs(t *testing.T) {
	tests := []struct {
		name    string
		spec    johnCmdSpec
		want    []string
		wantErr bool
	}{
		{
			name: "wordlist_minimal",
			spec: johnCmdSpec{
				Format: "raw-md5", Attack: johnAttackWordlist,
				WordlistPath: "/data/wl.txt", PotPath: "/data/t.pot", InputFile: "/data/in.txt",
			},
			want: []string{"--format=raw-md5", "--wordlist=/data/wl.txt", "--pot=/data/t.pot", "/data/in.txt"},
		},
		{
			name: "wordlist_with_rules_node_fork",
			spec: johnCmdSpec{
				Format: "nt", Attack: johnAttackWordlist,
				WordlistPath: "/data/wl.txt", RulesSection: "Jumbo",
				NodeSpec: "1-2/4", Fork: 2,
				PotPath: "/data/t.pot", InputFile: "/data/in.txt",
			},
			want: []string{
				"--format=nt", "--wordlist=/data/wl.txt", "--rules=Jumbo",
				"--pot=/data/t.pot", "--node=1-2/4", "--fork=2", "/data/in.txt",
			},
		},
		{
			name: "mask_with_maxruntime_and_node",
			spec: johnCmdSpec{
				Format: "raw-md5", Attack: johnAttackMask,
				Mask: "?l?l?l?l?l?l?l?l", MaxRunTime: 5,
				NodeSpec: "1-2/4",
				PotPath:  "/data/t.pot", InputFile: "/data/in.txt",
			},
			want: []string{
				"--format=raw-md5", "--mask=?l?l?l?l?l?l?l?l", "--max-run-time=5",
				"--pot=/data/t.pot", "--node=1-2/4", "/data/in.txt",
			},
		},
		{
			name:    "err_empty_format",
			spec:    johnCmdSpec{Attack: johnAttackWordlist, WordlistPath: "/w", PotPath: "/p", InputFile: "/i"},
			wantErr: true,
		},
		{
			name:    "err_wordlist_missing_wordlist",
			spec:    johnCmdSpec{Format: "raw-md5", Attack: johnAttackWordlist, PotPath: "/p", InputFile: "/i"},
			wantErr: true,
		},
		{
			name:    "err_mask_missing_mask",
			spec:    johnCmdSpec{Format: "raw-md5", Attack: johnAttackMask, PotPath: "/p", InputFile: "/i"},
			wantErr: true,
		},
		{
			name:    "err_missing_input",
			spec:    johnCmdSpec{Format: "raw-md5", Attack: johnAttackWordlist, WordlistPath: "/w", PotPath: "/p"},
			wantErr: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := buildJohnArgs(tc.spec)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("buildJohnArgs(%+v) = %v, nil err; want error", tc.spec, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("buildJohnArgs(%+v) unexpected err: %v", tc.spec, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("buildJohnArgs\n got  %v\n want %v", got, tc.want)
			}
		})
	}
}

func TestBuildJohnShowArgs(t *testing.T) {
	got := buildJohnShowArgs("raw-md5", "/data/t.pot", "/data/in.txt")
	want := []string{"--show", "--format=raw-md5", "--pot=/data/t.pot", "/data/in.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("buildJohnShowArgs\n got  %v\n want %v", got, want)
	}
}

func TestJohnExitStatus(t *testing.T) {
	cases := map[int]string{
		0:  "completed", // Session completed
		2:  "stopped",   // Session stopped (max run-time reached) — clean, not a failure
		1:  "failed",
		3:  "failed",
		-1: "failed",
	}
	for code, want := range cases {
		if got := johnExitStatus(code); got != want {
			t.Errorf("johnExitStatus(%d) = %q; want %q", code, got, want)
		}
	}
}

// TestParseJohnTestSpeed_Captured covers the EXACT `john --test` benchmark
// strings captured from the built binary, plus the salt-cost preamble and the
// synthetic multi-salt case. The real rate (c/s real) is the contract; the
// virtual rate must be ignored, and "Many salts:" must win over any "Raw:".
func TestParseJohnTestSpeed_Captured(t *testing.T) {
	tests := []struct {
		name    string
		output  string
		want    int64
		wantErr bool
	}{
		{
			// Raw-MD5 capture: K-suffixed; real=15377K, virtual=16836K (ignored).
			name: "raw_md5_k_suffixed",
			output: "Benchmarking: Raw-MD5 [MD5 512/512 AVX-512 16x3]... DONE\n" +
				"Raw:\t15377K c/s real, 16836K c/s virtual\n",
			want: 15377000,
		},
		{
			// sha512crypt capture: un-suffixed with the "Speed for cost ..."
			// preamble line; real=2520, virtual=555 (ignored).
			name: "sha512crypt_unsuffixed_with_preamble",
			output: "Benchmarking: sha512crypt, crypt(3) $6$ (rounds=5000) [SHA512 512/512 AVX-512 8x]... (16xOMP) DONE\n" +
				"Speed for cost 1 (iteration count) of 5000\n" +
				"Raw:\t2520 c/s real, 555 c/s virtual\n",
			want: 2520,
		},
		{
			// Synthetic multi-salt format: prefer "Many salts:" real rate over
			// "Only one salt:" (and there is no "Raw:" line).
			name: "many_salts_preferred",
			output: "Benchmarking: Some-Salted-Format [SHA256]... DONE\n" +
				"Many salts:\t4096K c/s real, 5000K c/s virtual\n" +
				"Only one salt:\t512 c/s real, 600 c/s virtual\n",
			want: 4096000,
		},
		{
			// Defensive: if both a Raw and a Many salts line appear, Many salts wins.
			name: "many_salts_beats_raw",
			output: "Raw:\t100 c/s real, 100 c/s virtual\n" +
				"Many salts:\t900 c/s real, 900 c/s virtual\n",
			want: 900,
		},
		{
			name:    "no_rate_line_errors",
			output:  "Unknown ciphertext format name requested\n",
			wantErr: true,
		},
		{
			name:    "zero_speed_errors",
			output:  "Raw:\t0 c/s real, 0 c/s virtual\n",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseJohnTestSpeed(tt.output)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("parseJohnTestSpeed(%q) = %d, nil; want error", tt.output, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseJohnTestSpeed(%q) unexpected error: %v", tt.output, err)
			}
			if got != tt.want {
				t.Errorf("parseJohnTestSpeed(%q) = %d; want %d", tt.output, got, tt.want)
			}
		})
	}
}
