package jobs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ZerkerEOD/krakenhashes/agent/pkg/debug"
)

/*
john_capabilities.go probes the agent's John the Ripper build for the two
descriptive facts the backend stores and the UI shows: the build's version
string and the list of formats it supports. It is PURELY a data probe — nothing
here gates scheduling; the status builder reports whatever this returns (or ""/[]
when there is no John binary).

Memoized per resolved John executable PATH, mirroring the backend's
hashcat_capabilities.go sync.Map pattern: a John build is immutable at its path
(binaries live at <data>/binaries/<id>/run/john and a new upload is a new id →
new path), so the two execs that read version + formats run ONCE per path and
every later status tick is a cache hit. Fail-closed and non-fatal: a missing
binary, a failed exec, or an unparseable output yields "" + an empty (non-nil)
slice and a debug log, never an error that could block the status message.
*/

// johnCapabilities is the cached probe result for one John executable path.
type johnCapabilities struct {
	version string
	formats []string
}

// johnCapabilitiesCache maps a resolved John executable path → johnCapabilities.
// Keyed by path (not by binaries root) so it is computed exactly once per build.
var johnCapabilitiesCache sync.Map

// johnProbeTimeout bounds each helper exec so a wedged John build can never
// stall the agent status loop.
const johnProbeTimeout = 15 * time.Second

/*
ProbeJohnCapabilities reports the John build's version string and supported
formats for the John executable found under binariesRoot (which is
<dataDir>/binaries, the same value createAgentStatusMessage passes to
ReadyEngines). It reuses resolveJohnBinary to locate the first extracted John
executable, then runs `john --list=build-info` and `john --list=formats` once per path.

Returns ("", []string{}) — a non-nil empty slice so it marshals to [] — when no
John binary is present or anything fails. Safe to call on every status tick:
after the first successful probe of a given build it is a cache hit.
*/
func ProbeJohnCapabilities(binariesRoot string) (string, []string) {
	johnPath, err := findAnyJohnBinary(binariesRoot)
	if err != nil || johnPath == "" {
		// No usable John binary (fresh agent, hashcat-only, or still extracting).
		// Nothing to cache — a later tick re-checks once a build lands.
		debug.Debug("john capability probe: no usable john binary under %s: %v", binariesRoot, err)
		return "", []string{}
	}

	if cached, ok := johnCapabilitiesCache.Load(johnPath); ok {
		c := cached.(johnCapabilities)
		return c.version, c.formats
	}

	// John has no `--version` flag; its version lives in `--list=build-info`
	// (a "Version: <v> <date> ..." line). parseJohnVersion also understands the
	// banner form as a fallback.
	version := runJohnProbe(johnPath, "--list=build-info")
	formats := runJohnProbe(johnPath, "--list=formats")

	caps := johnCapabilities{
		version: parseJohnVersion(version),
		formats: parseJohnFormats(formats),
	}
	// Cache even a partial/empty result: the build is immutable at this path, so
	// re-exec'ing on every tick would never produce anything different.
	johnCapabilitiesCache.Store(johnPath, caps)

	debug.Info("Probed john capabilities at %s: version=%q, %d formats", johnPath, caps.version, len(caps.formats))
	return caps.version, caps.formats
}

// findAnyJohnBinary scans each binary-version subdirectory under binariesRoot
// and returns the first John executable it can resolve, reusing
// resolveJohnBinary so the discovery cannot drift from how a real John task
// locates its executable. Returns "" with an error when none resolves.
func findAnyJohnBinary(binariesRoot string) (string, error) {
	entries, err := os.ReadDir(binariesRoot)
	if err != nil {
		return "", err
	}

	// resolveJohnBinary wants the DATA directory (the parent of binariesRoot)
	// plus a "binaries/<id>" relative path; binariesRoot is <dataDir>/binaries.
	dataDirectory := filepath.Dir(binariesRoot)

	var lastErr error
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		path, resolveErr := resolveJohnBinary(dataDirectory, filepath.Join("binaries", e.Name()))
		if resolveErr == nil && path != "" {
			return path, nil
		}
		lastErr = resolveErr
	}
	return "", lastErr
}

// runJohnProbe runs the John executable with a single read-only argument and
// returns its combined stdout+stderr. John prints its banner/version to stderr,
// so combining is deliberate. Errors are swallowed to "" — the probe is
// non-fatal and the caller treats missing output as "nothing known".
func runJohnProbe(johnPath, arg string) string {
	ctx, cancel := context.WithTimeout(context.Background(), johnProbeTimeout)
	defer cancel()

	out, err := exec.CommandContext(ctx, johnPath, arg).CombinedOutput()
	if err != nil {
		// Some builds exit non-zero while still printing usable banner/list
		// output, so we keep whatever was captured and only log.
		debug.Debug("john capability probe %q exited with error: %v", arg, err)
	}
	return string(out)
}

// parseJohnVersion extracts the version token from John's build-info / banner
// output. The primary source is `john --list=build-info`, whose first line is
// "Version: 1.9.0-jumbo-1+bleeding-ea6b98c095 2026-11-16 ..." → the token after
// "Version:" ("1.9.0-jumbo-1+bleeding-ea6b98c095"). It also understands the
// banner form "John the Ripper 1.9.0-jumbo-1 OMP [...]" as a fallback, then any
// first digit-bearing token, and returns "" when nothing version-like is found.
// The backend compares only the leading numeric prefix, so a "-jumbo"/"+bleeding"
// suffix is harmless.
func parseJohnVersion(raw string) string {
	// Primary: the "Version:" line from `--list=build-info`.
	const verMarker = "Version:"
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, verMarker) {
			rest := strings.TrimSpace(strings.TrimPrefix(line, verMarker))
			if fields := strings.Fields(rest); len(fields) > 0 {
				return fields[0]
			}
		}
	}
	// Fallback: the startup banner "John the Ripper <version> ...".
	const banner = "John the Ripper"
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if idx := strings.Index(line, banner); idx >= 0 {
			rest := strings.TrimSpace(line[idx+len(banner):])
			if fields := strings.Fields(rest); len(fields) > 0 {
				return fields[0]
			}
		}
	}
	// Last resort: the first digit-bearing token on any non-empty line.
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if fields := strings.Fields(line); len(fields) > 0 && strings.ContainsAny(fields[0], "0123456789") {
			return fields[0]
		}
	}
	return ""
}

// parseJohnFormats turns `john --list=formats` output into a de-duplicated,
// trimmed, lowercased slice. The list is comma- and/or whitespace-separated and
// may be line-wrapped, so commas are flattened to spaces and the whole thing is
// split on whitespace. Always returns a non-nil slice.
func parseJohnFormats(raw string) []string {
	replaced := strings.ReplaceAll(raw, ",", " ")
	seen := make(map[string]struct{})
	formats := make([]string, 0)
	for _, tok := range strings.Fields(replaced) {
		t := strings.ToLower(strings.TrimSpace(tok))
		if t == "" {
			continue
		}
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		formats = append(formats, t)
	}
	return formats
}
