package services

import (
	"fmt"
	"strings"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
)

// maxAdditionalArgsLength is the maximum allowed length for additional_args
const maxAdditionalArgsLength = 500

// blockedFlags contains hashcat flags that must not be user-specified.
// Organized by category for maintainability.
var blockedFlags = map[string]string{
	// System-controlled: set by job config
	"-m":                  "hash type is set by job configuration",
	"--hash-type":         "hash type is set by job configuration",
	"-a":                  "attack mode is set by job configuration",
	"--attack-mode":       "attack mode is set by job configuration",
	"-r":                  "rules are set by job configuration",
	"--rules-file":        "rules are set by job configuration",
	"-1":                  "custom charsets are set by job configuration",
	"--custom-charset1":   "custom charsets are set by job configuration",
	"-2":                  "custom charsets are set by job configuration",
	"--custom-charset2":   "custom charsets are set by job configuration",
	"-3":                  "custom charsets are set by job configuration",
	"--custom-charset3":   "custom charsets are set by job configuration",
	"-4":                  "custom charsets are set by job configuration",
	"--custom-charset4":   "custom charsets are set by job configuration",
	"-5":                  "custom charsets are set by job configuration",
	"--custom-charset5":   "custom charsets are set by job configuration",
	"-6":                  "custom charsets are set by job configuration",
	"--custom-charset6":   "custom charsets are set by job configuration",
	"-7":                  "custom charsets are set by job configuration",
	"--custom-charset7":   "custom charsets are set by job configuration",
	"-8":                  "custom charsets are set by job configuration",
	"--custom-charset8":   "custom charsets are set by job configuration",
	"-i":                  "increment mode is set by job configuration",
	"--increment":         "increment mode is set by job configuration",
	"-ii":                 "increment mode is set by job configuration",
	"--increment-inverse": "increment mode is set by job configuration",
	"--increment-min":     "increment settings are set by job configuration",
	"--increment-max":     "increment settings are set by job configuration",

	// System-controlled: set by chunking system
	"-s":                 "skip is controlled by the chunking system",
	"--skip":             "skip is controlled by the chunking system",
	"-l":                 "limit is controlled by the chunking system",
	"--limit":            "limit is controlled by the chunking system",
	"--keyspace":         "keyspace is used internally",
	"--total-candidates": "total-candidates is used internally",

	// System-controlled: set by agent device management
	"-d":                    "backend devices are managed by agent configuration",
	"--backend-devices":     "backend devices are managed by agent configuration",
	"-D":                    "device types are managed by agent configuration",
	"--opencl-device-types": "device types are managed by agent configuration",

	// System-controlled: set by agent output/session management
	"-o":                  "outfile is controlled by the agent",
	"--outfile":           "outfile is controlled by the agent",
	"--outfile-format":    "outfile format is controlled by the agent",
	"--outfile-json":      "outfile format is controlled by the agent",
	"--potfile-disable":   "potfile is controlled by the agent",
	"--potfile-path":      "potfile path is controlled by the agent",
	"--restore-disable":   "restore is controlled by the agent",
	"--restore-file-path": "restore file path is controlled by the agent",
	"--restore":           "restore is controlled by the agent",
	"--session":           "session is controlled by the agent",
	"--status":            "status output is controlled by the agent",
	"--status-json":       "status JSON output is controlled by the agent",
	"--status-timer":      "status timer is controlled by the agent",
	"--quiet":             "quiet mode is controlled by the agent",

	// File path injection risk
	"--debug-file":              "debug file path is not allowed for security reasons",
	"--induction-dir":           "induction directory is not allowed for security reasons",
	"--outfile-check-dir":       "outfile check directory is not allowed for security reasons",
	"--markov-hcstat2":          "custom hcstat2 files are not allowed for security reasons",
	"--keyboard-layout-mapping": "keyboard layout files are not allowed for security reasons",
	"--truecrypt-keyfiles":      "keyfile paths are not allowed for security reasons",
	"--veracrypt-keyfiles":      "keyfile paths are not allowed for security reasons",

	// Would break agent behavior (changes hashcat mode)
	"-V":               "version flag would prevent cracking",
	"--version":        "version flag would prevent cracking",
	"-h":               "help flag would prevent cracking",
	"--help":           "help flag would prevent cracking",
	"-b":               "benchmark mode would prevent cracking",
	"--benchmark":      "benchmark mode would prevent cracking",
	"--benchmark-all":  "benchmark mode would prevent cracking",
	"--benchmark-min":  "benchmark mode would prevent cracking",
	"--benchmark-max":  "benchmark mode would prevent cracking",
	"--speed-only":     "speed-only mode would prevent cracking",
	"--progress-only":  "progress-only mode would prevent cracking",
	"--show":           "show mode would prevent cracking",
	"--left":           "left mode would prevent cracking",
	"-H":               "hash-info mode would prevent cracking",
	"--hash-info":      "hash-info mode would prevent cracking",
	"--example-hashes": "example-hashes mode would prevent cracking",
	"--identify":       "identify mode would prevent cracking",
	"--stdout":         "stdout mode would prevent cracking",
	"--brain-server":   "brain server mode would break agent communication",

	// System-controlled: managed by hex_charset job flag
	"--hex-charset": "hex charset mode is managed automatically via the job's hex_charset setting",
}

// johnBlockedFlags lists the John the Ripper options the scheduler/executor own
// and set themselves (john_parser.go buildJohnArgs, the --test speed test and
// the --show crack read); a user or preset must not override them through
// additional args. Keys are the canonical long-option name with leading dashes
// stripped and lowercased: john accepts both single- and double-dash long
// options (e.g. "-format" and "--format"), so matching on the bare name closes
// that bypass. This set is used ONLY for the john engine; the hashcat path is
// unaffected.
var johnBlockedFlags = map[string]string{
	// Set by job configuration
	"format":      "hash format is set by job configuration",
	"wordlist":    "wordlist is set by job configuration",
	"mask":        "mask is set by job configuration",
	"rules":       "rules are set by job configuration",
	"incremental": "incremental mode is set by job configuration",

	// Set by the chunking system
	"node":         "node range is controlled by the chunking system",
	"fork":         "fork count is controlled by the agent",
	"max-run-time": "max run time is controlled by the chunking system",

	// Set by the agent output/session management
	"pot":     "pot file is controlled by the agent",
	"session": "session is controlled by the agent",
	"restore": "restore is controlled by the agent",

	// Would break agent behavior (changes john's mode away from cracking)
	"show":   "show mode would prevent cracking",
	"stdout": "stdout mode would prevent cracking",
	"test":   "test/benchmark mode would prevent cracking",

	// Config file injection risk
	"config": "config file is controlled by the agent",
	"conf":   "config file is controlled by the agent",
}

// shellMetacharacters contains characters that could be used for shell injection
var shellMetacharacters = []string{";", "|", "&", "`", "$", "(", ")", "{", "}", "<", ">", "\\", "\n", "\r"}

// ValidateAdditionalArgs validates user-provided additional hashcat arguments.
// It is the hashcat-engine entry point, kept so existing hashcat-only callers
// need no change; it delegates to ValidateAdditionalArgsForEngine with the
// hashcat engine, so its behavior is byte-identical to before.
// Returns an error if the args contain blocked flags, shell metacharacters, or exceed length limits.
func ValidateAdditionalArgs(args string) error {
	return ValidateAdditionalArgsForEngine(args, models.BinaryTypeHashcat)
}

// ValidateAdditionalArgsForEngine validates user-provided additional args for a
// specific engine. An empty engine means hashcat (the column/request default),
// so the hashcat path is identical to ValidateAdditionalArgs. The length limit
// and the shell-metacharacter guard are identical for every engine; only the
// blocked-flag set differs -- hashcat's flags vs the system-owned John flags.
func ValidateAdditionalArgsForEngine(args string, engine models.BinaryType) error {
	if args == "" {
		return nil
	}

	// Check length
	if len(args) > maxAdditionalArgsLength {
		return fmt.Errorf("additional arguments exceed maximum length of %d characters", maxAdditionalArgsLength)
	}

	// Check for shell metacharacters (shared guard, identical for every engine)
	if err := checkShellMetacharacters(args); err != nil {
		return err
	}

	if models.NormalizeEngine(engine) == models.BinaryTypeJohn {
		return validateJohnFlags(args)
	}
	return validateHashcatFlags(args)
}

// checkShellMetacharacters rejects args containing any shell metacharacter. It
// is the single guard shared by every engine's validation path.
func checkShellMetacharacters(args string) error {
	for _, char := range shellMetacharacters {
		if strings.Contains(args, char) {
			return fmt.Errorf("additional arguments contain disallowed character: %q", char)
		}
	}
	return nil
}

// validateHashcatFlags rejects any token whose flag name is in the hashcat
// blocklist. The flag-name extraction (handling --flag=value) and the error
// wording are unchanged from the original ValidateAdditionalArgs.
func validateHashcatFlags(args string) error {
	// Parse and check each flag
	tokens := strings.Fields(args)
	for _, token := range tokens {
		// Extract the flag name (handle --flag=value syntax)
		flagName := token
		if idx := strings.Index(token, "="); idx > 0 && strings.HasPrefix(token, "-") {
			flagName = token[:idx]
		}

		// Check against blocklist
		if reason, blocked := blockedFlags[flagName]; blocked {
			return fmt.Errorf("flag %q is not allowed: %s", flagName, reason)
		}
	}

	return nil
}

// validateJohnFlags rejects any token naming a system-owned John option. Each
// token is reduced to its canonical option name -- the part before any '=',
// with leading dashes stripped and lowercased -- so "--format=x", "-format=x"
// and "--Format" are all caught. Non-flag tokens (no leading dash) are ignored.
func validateJohnFlags(args string) error {
	tokens := strings.Fields(args)
	for _, token := range tokens {
		if !strings.HasPrefix(token, "-") {
			continue
		}
		// Extract the flag name (handle --flag=value syntax).
		flagName := token
		if idx := strings.Index(token, "="); idx > 0 {
			flagName = token[:idx]
		}
		canonical := strings.ToLower(strings.TrimLeft(flagName, "-"))
		if reason, blocked := johnBlockedFlags[canonical]; blocked {
			return fmt.Errorf("flag %q is not allowed: %s", flagName, reason)
		}
	}

	return nil
}
