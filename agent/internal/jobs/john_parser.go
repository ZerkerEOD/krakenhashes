package jobs

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// This file holds the PURE parsing + command-building helpers for the John the
// Ripper executor. They take and return plain values (no process state, no I/O)
// so they can be unit-tested against the exact strings captured from a real
// jumbo build (see agent Phase 0 findings). Keeping them here, separate from the
// executor's process plumbing, is deliberate: the risky, hardware-free logic is
// the line parsing, and it is exercised directly by john_parser_test.go.

// johnAttack is the subset of attack shapes this phase of the John executor
// builds a command for. John has many more modes; Phase 3 covers the two the
// task scopes — wordlist (optionally with a rules section) and mask.
type johnAttack int

const (
	johnAttackWordlist johnAttack = iota // --wordlist[=...] [--rules=...]
	johnAttackMask                       // --mask=...
)

// johnCmdSpec is the fully-resolved input to buildJohnArgs. Every field is an
// already-resolved value (absolute paths, a concrete --format string, etc.) so
// the builder itself makes no decisions about the filesystem or the backend —
// it only lays the flags out in the order a real john accepts them.
//
// NodeSpec, Fork and RulesSection are Phase-4 seams: the backend will compute
// the node range, fork count and John rules SECTION name and ship them on the
// assignment later. buildJohnArgs emits each flag only when its field is set, so
// a unit test can prove the flag shape today while the live executor passes the
// zero value until Phase 4 fills them.
type johnCmdSpec struct {
	Format       string     // John --format=<FMT> (required; never guessed)
	Attack       johnAttack // selects the wordlist vs mask flag layout
	WordlistPath string     // absolute wordlist path (wordlist attack)
	RulesSection string     // John rules SECTION name, NOT a rule-file path ("" => omit)
	Mask         string     // John mask string (mask attack)
	NodeSpec     string     // --node=MIN[-MAX]/TOTAL ("" => omit)
	Fork         int        // --fork=N (<=1 => omit)
	MaxRunTime   int        // --max-run-time=S (<=0 => omit)
	PotPath      string     // per-task --pot path (required)
	InputFile    string     // the hash input file john reads (required)
}

// buildJohnArgs lays out the john argument vector for one task. It mirrors the
// command shapes captured from a real jumbo build:
//
//	wordlist: --format=<FMT> --wordlist=<WL> [--rules=<SECTION>] --pot=<POT> [--node=A-B/TOTAL] [--fork=N] <INPUT>
//	mask:     --format=<FMT> --mask=<MASK> [--max-run-time=S] --pot=<POT> [--node=A-B/TOTAL] [--fork=N] <INPUT>
//
// It validates only what would make john fail immediately (missing format, the
// mode-specific selector, the pot, or the input file); everything else is the
// caller's responsibility. The returned slice is the args AFTER the binary path.
func buildJohnArgs(s johnCmdSpec) ([]string, error) {
	// The --format string comes from the assignment (hash_types.john_format);
	// we never synthesize it, so an empty one is a hard error rather than a
	// john run against the wrong algorithm.
	if strings.TrimSpace(s.Format) == "" {
		return nil, fmt.Errorf("john command: empty --format (must come from the assignment)")
	}
	if strings.TrimSpace(s.PotPath) == "" {
		return nil, fmt.Errorf("john command: empty --pot path")
	}
	if strings.TrimSpace(s.InputFile) == "" {
		return nil, fmt.Errorf("john command: empty input file")
	}

	args := []string{"--format=" + s.Format}

	switch s.Attack {
	case johnAttackWordlist:
		if strings.TrimSpace(s.WordlistPath) == "" {
			return nil, fmt.Errorf("john wordlist command: empty --wordlist path")
		}
		args = append(args, "--wordlist="+s.WordlistPath)
		if s.RulesSection != "" {
			// NOTE(phase 4): John's --rules takes a config SECTION name (e.g.
			// "Jumbo", "Single"), NOT a rule-FILE path like hashcat's -r. The
			// assignment's RulePaths are hashcat rule files and must never be
			// passed here; the backend will resolve and ship the John section in
			// a later assignment field, which the executor plumbs into
			// RulesSection. buildJohnArgs only renders whatever section it is
			// given.
			args = append(args, "--rules="+s.RulesSection)
		}
	case johnAttackMask:
		if strings.TrimSpace(s.Mask) == "" {
			return nil, fmt.Errorf("john mask command: empty --mask")
		}
		args = append(args, "--mask="+s.Mask)
		if s.MaxRunTime > 0 {
			args = append(args, fmt.Sprintf("--max-run-time=%d", s.MaxRunTime))
		}
	default:
		return nil, fmt.Errorf("john command: unsupported attack %d", int(s.Attack))
	}

	args = append(args, "--pot="+s.PotPath)

	if s.NodeSpec != "" {
		// NOTE(phase 4): the MIN-MAX/TOTAL node split is the backend's to compute
		// from keyspace coordinates; Phase 3 passes "" so no --node is emitted on
		// the live path. The builder renders whatever node spec it is handed.
		args = append(args, "--node="+s.NodeSpec)
	}
	if s.Fork > 1 {
		// NOTE(phase 4): --fork=N (CPU parallelism) is a backend/scheduler
		// decision; Phase 3 passes 0. Rendered here for completeness + tests.
		args = append(args, fmt.Sprintf("--fork=%d", s.Fork))
	}

	args = append(args, s.InputFile)
	return args, nil
}

// buildJohnShowArgs builds the argument vector for `john --show`, used to read
// cracked <LOGIN>:<PLAINTEXT> pairs out of a task's pot after/while the run
// proceeds. Shape (captured): --show --format=<FMT> --pot=<POT> <INPUT>.
func buildJohnShowArgs(format, potPath, inputFile string) []string {
	return []string{
		"--show",
		"--format=" + format,
		"--pot=" + potPath,
		inputFile,
	}
}

// johnStatus is one parsed John status line. John has no hashcat-style
// --status-json: it prints exactly one of these lines to stderr when it receives
// SIGUSR1 (or on Ctrl-C / exit). Fields that were absent on the line are left at
// their zero value and flagged (HasPercent / Done) so the caller can tell
// "0%" from "no percent reported".
type johnStatus struct {
	Node       int     // fork child's node number (0 when the line had no node prefix)
	HasNode    bool    // whether a --fork node prefix was present
	GuessCount int64   // <N>g — hashes cracked so far this session
	Elapsed    string  // elapsed time field, D:HH:MM:SS
	Done       bool    // the line said DONE in place of the percent (run finished)
	HasPercent bool    // whether a <PCT>% field was present
	Percent    float64 // progress percent (only meaningful when HasPercent)
	ETA        string  // text inside the (...) after percent/DONE (ETA or finish timestamp)
	GuessRate  int64   // g/s
	CandRate   int64   // p/s (candidate passwords per second)
	CryptRate  int64   // c/s (crypts per second — closest analog to hashcat H/s)
	ComboRate  int64   // C/s (combinations per second)
	Candidate  string  // the current candidate (range "a..b" or a single word)
}

// johnStatusRE matches a John status line. Optional leading node number (fork),
// then "<N>g", the elapsed time, an optional DONE or "<pct>%", an optional
// "(...)" (ETA while running / finish timestamp when DONE), the four rate
// fields, and the trailing candidate. Rates carry an optional K/M/G/T/P suffix.
var johnStatusRE = regexp.MustCompile(
	`^\s*(?:(\d+)\s+)?(\d+)g\s+(\d+:\d{2}:\d{2}:\d{2})` +
		`(?:\s+(DONE)|\s+(\d+(?:\.\d+)?)%)?` +
		`(?:\s+\(([^)]*)\))?` +
		`\s+([\d.]+[KMGTP]?)g/s\s+([\d.]+[KMGTP]?)p/s\s+([\d.]+[KMGTP]?)c/s\s+([\d.]+[KMGTP]?)C/s` +
		`\s+(\S.*?)\s*$`,
)

// parseJohnStatusLine parses a single candidate line into a johnStatus. It
// returns ok=false for any line that is not a John status line (banners,
// warnings, the live "<plain> (<login>)" crack echo, blank lines, etc.), so the
// caller can feed it every stderr/stdout line without pre-filtering.
//
// It is tolerant of two real-world quirks seen in the captures: a leading
// carriage-return redraw prefix (e.g. "Wait...\r0g 0:...") — the caller is
// expected to have split on '\r', but we also take the last CR segment
// defensively — and surrounding ANSI colour codes.
func parseJohnStatusLine(line string) (johnStatus, bool) {
	// Defensive: a redraw ("Wait...\r<status>") collapses to the last CR segment.
	if i := strings.LastIndexByte(line, '\r'); i >= 0 {
		line = line[i+1:]
	}
	line = stripANSI(line)

	m := johnStatusRE.FindStringSubmatch(line)
	if m == nil {
		return johnStatus{}, false
	}

	var st johnStatus
	if m[1] != "" {
		if n, err := strconv.Atoi(m[1]); err == nil {
			st.Node = n
			st.HasNode = true
		}
	}
	st.GuessCount, _ = strconv.ParseInt(m[2], 10, 64)
	st.Elapsed = m[3]
	if m[4] == "DONE" {
		st.Done = true
	}
	if m[5] != "" {
		if p, err := strconv.ParseFloat(m[5], 64); err == nil {
			st.Percent = p
			st.HasPercent = true
		}
	}
	st.ETA = strings.TrimSpace(m[6])
	st.GuessRate = parseJohnRate(m[7])
	st.CandRate = parseJohnRate(m[8])
	st.CryptRate = parseJohnRate(m[9])
	st.ComboRate = parseJohnRate(m[10])
	st.Candidate = m[11]
	return st, true
}

// ansiRE strips SGR colour escapes such as the "\x1b[0m" John wraps its live
// crack echo in. Status lines carry none, but stripping keeps the parser robust.
var ansiRE = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func stripANSI(s string) string { return ansiRE.ReplaceAllString(s, "") }

// parseJohnRate converts a John rate token ("0", "25.00", "4222K", "1.5G") into
// an absolute per-second integer. John uses decimal SI suffixes (K=1e3, M=1e6,
// …). A malformed token yields 0 rather than an error — a rate is informational
// and must never fail status parsing.
func parseJohnRate(tok string) int64 {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return 0
	}
	mult := 1.0
	switch tok[len(tok)-1] {
	case 'K':
		mult, tok = 1e3, tok[:len(tok)-1]
	case 'M':
		mult, tok = 1e6, tok[:len(tok)-1]
	case 'G':
		mult, tok = 1e9, tok[:len(tok)-1]
	case 'T':
		mult, tok = 1e12, tok[:len(tok)-1]
	case 'P':
		mult, tok = 1e15, tok[:len(tok)-1]
	}
	v, err := strconv.ParseFloat(tok, 64)
	if err != nil {
		return 0
	}
	return int64(v * mult)
}

// johnTestRateRE matches one benchmark rate line from `john --test` output and
// captures the label ("Raw" / "Many salts" / "Only one salt") and the **real**
// crypts-per-second token (optional K/M/G/T/P SI suffix). The "virtual" rate on
// the same line is deliberately NOT captured. Examples it matches (after a
// leading-whitespace trim):
//
//	Raw:	15377K c/s real, 16836K c/s virtual
//	Raw:	2520 c/s real, 555 c/s virtual
//	Many salts:	48000 c/s real, 50000 c/s virtual
//	Only one salt:	1200 c/s real, 1300 c/s virtual
var johnTestRateRE = regexp.MustCompile(
	`^(Raw|Many salts|Only one salt):\s+([\d.]+[KMGTP]?)\s+c/s\s+real`,
)

// parseJohnTestSpeed extracts the realistic crypts-per-second speed from the
// output of `john --test=<N> --format=<FMT>`. John prints one benchmark block
// per format:
//
//	Benchmarking: Raw-MD5 [MD5 512/512 AVX-512 16x3]... DONE
//	Raw:	15377K c/s real, 16836K c/s virtual
//
// Salted/iterated formats print a cost preamble and, when the format defines
// multiple test salts, "Many salts:" and "Only one salt:" lines in place of
// "Raw:":
//
//	Benchmarking: sha512crypt, crypt(3) $6$ (rounds=5000) [SHA512 512/512 AVX-512 8x]... (16xOMP) DONE
//	Speed for cost 1 (iteration count) of 5000
//	Many salts:	48000 c/s real, 50000 c/s virtual
//	Only one salt:	1200 c/s real, 1300 c/s virtual
//
// We want the "c/s real" rate (the "virtual" figure is per-thread and ignored).
// When a "Many salts:" line is present we prefer its real rate — that is the
// realistic multi-salt throughput the scheduler sizes chunks/nodes against;
// otherwise we use the "Raw:" real rate. A missing or zero speed is an ERROR:
// we never fabricate a speed, because a wrong value corrupts the scheduler's
// sizeChunk / virtual-node estimates.
func parseJohnTestSpeed(output string) (int64, error) {
	var rawRate, manyRate int64
	var haveRaw, haveMany bool
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimSpace(strings.TrimRight(raw, "\r"))
		m := johnTestRateRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		rate := parseJohnRate(m[2])
		switch m[1] {
		case "Raw":
			rawRate, haveRaw = rate, true
		case "Many salts":
			manyRate, haveMany = rate, true
		}
	}
	switch {
	case haveMany && manyRate > 0:
		return manyRate, nil
	case haveRaw && rawRate > 0:
		return rawRate, nil
	case haveMany || haveRaw:
		// A rate line was present but parsed to zero — refuse rather than return
		// a 0 speed that would degenerate the node/chunk sizing (or divide-by-zero).
		return 0, fmt.Errorf("john --test reported a zero 'c/s real' speed")
	default:
		return 0, fmt.Errorf("john --test output contained no parseable 'c/s real' speed")
	}
}

// johnShowCrack is one cracked entry from `john --show`: the input file's first
// field (LOGIN) and the recovered plaintext.
//
// NOTE(phase 4): LOGIN is the per-hash TAG the backend embeds in the input file;
// the backend maps tag->hash_value. The agent does NOT build that map — it only
// forwards LOGIN:PLAINTEXT. See the executor's crack-sync path.
type johnShowCrack struct {
	Login string
	Plain string
}

// johnShowSummaryRE matches the trailing summary line of `john --show`, e.g.
// "1 password hash cracked, 0 left" / "3 password hashes cracked, 2 left".
var johnShowSummaryRE = regexp.MustCompile(`^\d+ password hash(?:es)? cracked, \d+ left`)

// parseJohnShowOutput parses `john --show` output into its cracked pairs. The
// format (captured) is one "LOGIN:PLAINTEXT" per line, then a blank line, then a
// summary line. Parsing stops at the blank line or the summary line. Plaintext
// may contain colons, so each line is split on its FIRST colon only; LOGIN (a
// backend tag) does not contain colons.
func parseJohnShowOutput(output string) []johnShowCrack {
	var cracks []johnShowCrack
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimRight(raw, "\r")
		if line == "" {
			// Blank line terminates the crack block (the summary follows it).
			break
		}
		if johnShowSummaryRE.MatchString(line) {
			break
		}
		idx := strings.IndexByte(line, ':')
		if idx < 0 {
			// Not a crack line (stray banner/warning) — skip it.
			continue
		}
		cracks = append(cracks, johnShowCrack{
			Login: line[:idx],
			Plain: line[idx+1:],
		})
	}
	return cracks
}

// johnExitStatus is the terminal task status the executor reports upward for a
// given john exit code. It mirrors the hashcat executor's vocabulary:
//   - "completed": john ran the session to the end (exit 0).
//   - "stopped":   a clean, intentional stop with partial work (exit 2, e.g.
//     --max-run-time); the backend truncates at the last progress and
//     re-dispatches the remainder — no work is lost and nothing is failed.
//   - "failed":    any other non-zero exit is a real error.
//
// Kept as a pure function so the mapping is unit-tested without spawning john.
func johnExitStatus(exitCode int) string {
	switch exitCode {
	case 0:
		return "completed"
	case 2:
		return "stopped"
	default:
		return "failed"
	}
}
