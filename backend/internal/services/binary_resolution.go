package services

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/binary"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/binary/version"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
)

// ErrServerBinaryHashcatOnly is returned when server-side binary resolution
// (resolveServerBinaryPattern) is asked for an engine other than hashcat. The
// backend only ever executes hashcat itself (the --keyspace /
// --total-candidates pre-flight, increment layer sizing, device detection);
// John keyspace is computed without running John, and the backend never
// extracts or executes a John archive. A John job reaching one of those paths
// is a bug, so it fails loudly here instead of silently probing with a hashcat
// binary.
var ErrServerBinaryHashcatOnly = errors.New("server-side binary resolution is hashcat-only")

// binaryStoreAdapter adapts binary.Manager to the version.BinaryStore
// interface. Every call is scoped to one binary type: the list is filtered
// in SQL (binary_type = $n) and again here, so a John binary can never be a
// candidate for a hashcat resolution or vice versa.
//
// It replaces two identical adapters (binaryStoreAdapter in
// job_execution_service.go and presetJobBinaryStoreAdapter in
// admin_preset_job_service.go) so the type filter lives in one place.
type binaryStoreAdapter struct {
	manager binary.Manager
}

func (a *binaryStoreAdapter) ListActive(ctx context.Context, binaryType version.BinaryType) ([]version.BinaryInfo, error) {
	versions, err := a.manager.ListVersions(ctx, map[string]interface{}{
		"is_active":   true,
		"binary_type": binary.BinaryType(binaryType),
	})
	if err != nil {
		return nil, err
	}

	result := make([]version.BinaryInfo, 0, len(versions))
	for _, v := range versions {
		if version.BinaryType(v.BinaryType) != binaryType {
			continue
		}
		versionStr := ""
		if v.Version != nil {
			versionStr = *v.Version
		} else {
			// A row with no version string predates the version column.
			// Only hashcat archives have a known file-name convention, so
			// only hashcat gets the filename fallback; a John row with no
			// version is simply skipped (John binaries are always added with
			// a version, which AddVersion/AddVersionFromUpload require).
			if binaryType != version.BinaryTypeHashcat {
				debug.Warning("Binary ID %d (%s) has no version info, skipping", v.ID, binaryType)
				continue
			}
			// Fallback: extract version from filename (e.g., "hashcat-7.1.2.7z" -> "7.1.2")
			versionStr = extractVersionFromFilename(v.FileName)
			if versionStr == "" {
				debug.Warning("Binary ID %d has no version info and version cannot be extracted from filename %q, skipping", v.ID, v.FileName)
				continue
			}
			debug.Warning("Binary ID %d has NULL version, extracted %q from filename", v.ID, versionStr)
		}
		result = append(result, version.BinaryInfo{
			ID:        v.ID,
			Type:      binaryType,
			Version:   versionStr,
			IsDefault: v.IsDefault,
			IsActive:  v.IsActive,
		})
	}
	return result, nil
}

// extractVersionFromFilename extracts a hashcat version from a hashcat
// archive filename. Hashcat-only by design.
// Examples: "hashcat-7.1.2.7z" -> "7.1.2", "hashcat-7.1.2+154-clang.7z" -> "7.1.2"
func extractVersionFromFilename(filename string) string {
	re := regexp.MustCompile(`hashcat-(\d+\.\d+\.\d+)`)
	matches := re.FindStringSubmatch(filename)
	if len(matches) >= 2 {
		return matches[1]
	}
	return ""
}

func (a *binaryStoreAdapter) GetDefault(ctx context.Context, binaryType version.BinaryType) (*version.BinaryInfo, error) {
	bv, err := a.manager.GetDefault(ctx, binary.BinaryType(binaryType))
	if err != nil {
		return nil, err
	}
	if bv == nil || bv.Version == nil || version.BinaryType(bv.BinaryType) != binaryType {
		return nil, nil
	}
	return &version.BinaryInfo{
		ID:        bv.ID,
		Type:      binaryType,
		Version:   *bv.Version,
		IsDefault: bv.IsDefault,
		IsActive:  bv.IsActive,
	}, nil
}

// resolveServerBinaryPattern resolves a version pattern to a binary ID for
// SERVER-SIDE hashcat execution (keyspace pre-flight, increment layer sizing,
// device detection). engine is the engine of the job/preset being probed
// (empty means hashcat); anything but hashcat returns
// ErrServerBinaryHashcatOnly, so a John job can never be handed a hashcat
// binary for a probe. Only hashcat binaries are considered.
//
// Shared by JobExecutionService.resolveBinaryVersionPattern and
// adminPresetJobService.resolveBinaryVersionPattern (previously two identical
// copies).
func resolveServerBinaryPattern(ctx context.Context, manager binary.Manager, engine models.BinaryType, pattern string) (int64, error) {
	if e := models.NormalizeEngine(engine); e != models.BinaryTypeHashcat {
		return 0, fmt.Errorf("%w: cannot resolve a binary for engine %q", ErrServerBinaryHashcatOnly, e)
	}

	if pattern == "" {
		pattern = "default"
	}

	// If pattern is "default", just get the system default
	if pattern == "default" {
		defaultBinary, err := manager.GetDefault(ctx, binary.BinaryTypeHashcat)
		if err != nil {
			return 0, fmt.Errorf("failed to get default binary: %w", err)
		}
		if defaultBinary == nil {
			return 0, fmt.Errorf("no default binary configured")
		}
		return defaultBinary.ID, nil
	}

	// For specific patterns, use the resolver
	adapter := &binaryStoreAdapter{manager: manager}
	resolver := version.NewResolver(adapter)

	// Parse the pattern
	parsedPattern, err := version.Parse(pattern)
	if err != nil {
		return 0, fmt.Errorf("invalid version pattern %q: %w", pattern, err)
	}

	// Get matching binaries
	matching, err := resolver.GetMatchingBinaries(ctx, version.BinaryTypeHashcat, parsedPattern)
	if err != nil {
		return 0, fmt.Errorf("failed to find matching binaries: %w", err)
	}

	if len(matching) == 0 {
		return 0, fmt.Errorf("no binary matches pattern %q", pattern)
	}

	// Return the default if it is in the list
	for _, b := range matching {
		if b.IsDefault {
			return b.ID, nil
		}
	}

	// Otherwise the first match. NOTE: despite the long-standing comment that
	// used to sit here, GetMatchingBinaries does NOT sort by version; the
	// order is ListVersions' (created_at DESC), i.e. the newest-registered
	// match. Kept as-is: changing it would change which hashcat binary
	// existing jobs probe with.
	return matching[0].ID, nil
}
