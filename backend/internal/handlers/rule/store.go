package rule

import (
	"context"
	"crypto/md5"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/fsutil"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/httputil"
	"github.com/google/uuid"
)

// ruleStoreParams carries everything the shared store pipeline needs to turn
// an already-written temp file into a stored rule.
type ruleStoreParams struct {
	TempPath    string // temp file holding the content; consumed (moved/deleted)
	SourceName  string // original upload filename or URL basename
	Name        string // may be empty; defaulted from SourceName
	Description string
	RuleType    string // required (mirrors upload validation)
	Tags        []string
	MD5Hash     string
	FileSize    int64
	RuleCount   int64
}

// ruleStoreResult describes a completed store operation.
type ruleStoreResult struct {
	Rule      *models.Rule // created or updated rule (nil when duplicate)
	Existing  *models.Rule // the pre-existing rule on the duplicate path
	FinalPath string       // absolute path the file now lives at
	Duplicate bool         // true when an identical resource already existed
	DupMsg    string       // human explanation accompanying Duplicate
	RuleCount int64        // effective count after normalization / John estimate
}

// finalizeRule is the shared post-stream pipeline for multipart upload and
// URL import (GH #157): normalize, engine-aware validation ([section] header
// rejection for John), dedupe by MD5, filename reconciliation, move the temp
// file into the rule tree, and create/update the database row.
//
// On any failure the temp file is cleaned up and an *httputil.HTTPError is
// returned with the same statuses/messages the original upload handler used.
func (h *Handler) finalizeRule(ctx context.Context, userID uuid.UUID, p ruleStoreParams) (*ruleStoreResult, *httputil.HTTPError) {
	md5Hash := p.MD5Hash
	fileSize := p.FileSize
	ruleCount := p.RuleCount

	// Normalize rule file — strip duplicate empty lines.
	// hashcat treats empty lines as passthrough rules (:); multiples are
	// redundant.
	if p.TempPath != "" {
		normalized, normErr := fsutil.NormalizeRuleFile(p.TempPath)
		if normErr != nil {
			debug.Warning("finalizeRule: failed to normalize rule file: %v", normErr)
		} else if normalized {
			debug.Info("finalizeRule: normalized rule file, recalculating metadata")
			// Recalculate MD5 hash from normalized file
			f, openErr := os.Open(p.TempPath)
			if openErr == nil {
				hasher := md5.New()
				bytesWritten, copyErr := io.Copy(hasher, f)
				f.Close()
				if copyErr == nil {
					md5Hash = fmt.Sprintf("%x", hasher.Sum(nil))
					fileSize = bytesWritten
				}
			}
			// Recount rules from normalized file
			newCount, countErr := fsutil.CountHashcatRules(p.TempPath)
			if countErr == nil {
				ruleCount = newCount
			}
			debug.Info("finalizeRule: post-normalization: %d bytes, MD5: %s, Rules: %d", fileSize, md5Hash, ruleCount)
		}
	}

	// Check if rule_type was provided
	if p.RuleType == "" {
		os.Remove(p.TempPath)
		debug.Error("finalizeRule: rule type is required")
		return nil, httputil.Errorf(http.StatusBadRequest, "Rule type is required")
	}

	// Validate rule_type against the known set before it is used as a path
	// segment. Unlike the filename, RuleType is not run through
	// SanitizeFilename, so without this check an authenticated caller could
	// supply rule_type="../outside" and cause directory creation outside the
	// rules tree.
	switch models.RuleType(p.RuleType) {
	case models.RuleTypeHashcat, models.RuleTypeJohn, models.RuleTypeCustom:
		// supported
	default:
		os.Remove(p.TempPath)
		debug.Warning("finalizeRule: rejected unsupported rule type: %q", p.RuleType)
		return nil, httputil.Errorf(http.StatusBadRequest, "Unsupported rule type: %s", p.RuleType)
	}

	// Engine-aware rule handling.
	// A John rule file is the BODY of a SINGLE john.conf rule section: it must
	// NOT contain [section] headers (the agent wraps the body in a section
	// header at run time), and John counts rules differently from hashcat.
	// These checks run ONLY for rule_type=john; hashcat uploads (and counting)
	// are unaffected.
	if p.RuleType == string(models.RuleTypeJohn) {
		hasSection, secErr := fsutil.RuleFileHasSectionHeader(p.TempPath)
		if secErr != nil {
			os.Remove(p.TempPath)
			debug.Error("finalizeRule: failed to scan John rule file for section headers: %v", secErr)
			return nil, httputil.Errorf(http.StatusInternalServerError, "Failed to validate rule file")
		}
		if hasSection {
			os.Remove(p.TempPath)
			debug.Warning("finalizeRule: rejected John rule upload containing a [section] header")
			return nil, httputil.Errorf(http.StatusBadRequest,
				"John rule files must not contain a [section] header. Upload only the rule body (the lines that go inside a single john.conf rule section); the agent adds the section header at run time.")
		}

		// John-aware (estimate) rule count. Only override on success; on error
		// keep whatever count the streaming/normalization pass produced.
		johnCount, countErr := fsutil.CountJohnRules(p.TempPath)
		if countErr != nil {
			debug.Warning("finalizeRule: failed to count John rules: %v", countErr)
		} else {
			ruleCount = johnCount
			debug.Info("finalizeRule: John rule count (estimate): %d", ruleCount)
		}
	}

	// If name is not provided, use the base filename without extension
	name := p.Name
	if name == "" {
		// Lowercase to match what the monitor does
		name = strings.ToLower(fsutil.ExtractBaseNameWithoutExt(p.SourceName))
	}

	// Use the original filename but sanitize it
	baseFileName := fsutil.SanitizeFilename(p.SourceName)

	// Create the relative path with subdirectory (matching what the monitor
	// would create)
	fileNamePath := filepath.Join(p.RuleType, baseFileName)
	debug.Info("finalizeRule: using sanitized filename with subdirectory: %s", fileNamePath)

	// Get the final destination path for the rule file
	finalPath := h.manager.GetRulePath(fileNamePath, p.RuleType)

	// Create the destination directory if it doesn't exist
	destDir := filepath.Dir(finalPath)
	if err := os.MkdirAll(destDir, 0755); err != nil {
		os.Remove(p.TempPath)
		debug.Error("finalizeRule: failed to create destination directory: %v", err)
		return nil, httputil.Errorf(http.StatusInternalServerError, "Failed to create directory")
	}

	// Dedupe by content hash (same as upload).
	existingByHash, err := h.manager.GetRuleByMD5Hash(ctx, md5Hash)
	if err != nil {
		os.Remove(p.TempPath)
		debug.Error("finalizeRule: failed to check for duplicate rule: %v", err)
		return nil, httputil.Errorf(http.StatusInternalServerError, "Failed to check for duplicate rule")
	}
	if existingByHash != nil {
		debug.Info("finalizeRule: duplicate rule detected with MD5 hash: %s", md5Hash)
		os.Remove(p.TempPath)
		return &ruleStoreResult{
			Existing:  existingByHash,
			Duplicate: true,
			DupMsg:    "Rule already exists",
		}, nil
	}

	// Filename collision handling.
	existingByName, err := h.manager.GetRuleByFilename(ctx, fileNamePath)
	if err != nil {
		os.Remove(p.TempPath)
		debug.Error("finalizeRule: failed to check for rule with same filename: %v", err)
		return nil, httputil.Errorf(http.StatusInternalServerError, "Failed to check for existing rule")
	}

	// Decide whether this is a content replacement of an existing same-named
	// rule, and short-circuit the identical-content duplicate before touching
	// the filesystem.
	isUpdate := false
	if existingByName != nil {
		if existingByName.MD5Hash == md5Hash {
			debug.Info("finalizeRule: existing rule has same MD5 hash, returning existing rule")
			os.Remove(p.TempPath)
			return &ruleStoreResult{
				Existing:  existingByName,
				Duplicate: true,
				DupMsg:    "Rule already exists with same content",
			}, nil
		}
		isUpdate = true
	}

	// Place the file BEFORE creating/updating the database row. If placement
	// failed after a row was written, the row's checksum would make a later
	// retry look like a duplicate while no file exists. Moving first keeps row
	// creation and file placement failure-atomic. For a replacement, keep a
	// rollback copy of the existing file so a failed DB update can restore the
	// prior content. MoveFileIntoPlace consumes the temp file on every path.
	// Back up any existing destination file — even one with no DB row (present
	// from a manual copy or a monitor that has not indexed it yet) — so a failed
	// DB write can restore it. BackupForReplace returns "" when nothing exists,
	// so a brand-new placement still cleans up correctly on failure.
	restoreBackup, err := fsutil.BackupForReplace(finalPath)
	if err != nil {
		os.Remove(p.TempPath)
		debug.Error("finalizeRule: failed to back up existing rule file: %v", err)
		return nil, httputil.Errorf(http.StatusInternalServerError, "Failed to save file")
	}
	if err := fsutil.MoveFileIntoPlace(p.TempPath, finalPath); err != nil {
		fsutil.DiscardBackup(restoreBackup) // move failure leaves the old file intact
		debug.Error("finalizeRule: %v", err)
		return nil, httputil.Errorf(http.StatusInternalServerError, "Failed to save file")
	}
	debug.Info("finalizeRule: file moved to final location: %s", finalPath)

	var ruleObj *models.Rule
	if isUpdate {
		// Different content under an existing filename: update the row to match
		// the file just placed.
		debug.Info("finalizeRule: existing rule has different MD5 hash, updating")
		updateReq := &models.RuleUpdateRequest{
			Name:        name,
			Description: p.Description,
			RuleType:    p.RuleType,
			Tags:        append(p.Tags, "updated"),
		}
		if _, err := h.manager.UpdateRule(ctx, existingByName.ID, updateReq, userID); err != nil {
			fsutil.RestoreBackup(restoreBackup, finalPath) // put the prior content back
			debug.Error("finalizeRule: failed to update existing rule: %v", err)
			return nil, httputil.Errorf(http.StatusInternalServerError, "Failed to update existing rule")
		}
		// UpdateRule only touches descriptive fields; persist the new content
		// metadata so the stored checksum/size describe the replaced file
		// instead of the previous content.
		if err := h.manager.UpdateRuleFileInfo(ctx, existingByName.ID, md5Hash, fileSize); err != nil {
			fsutil.RestoreBackup(restoreBackup, finalPath)
			debug.Error("finalizeRule: failed to update rule file info: %v", err)
			return nil, httputil.Errorf(http.StatusInternalServerError, "Failed to update rule file info")
		}
		fsutil.DiscardBackup(restoreBackup)
		ruleObj = existingByName
		ruleObj.MD5Hash = md5Hash
		ruleObj.FileSize = fileSize
	} else {
		req := &models.RuleAddRequest{
			Name:        name,
			Description: p.Description,
			RuleType:    p.RuleType,
			FileName:    fileNamePath,
			MD5Hash:     md5Hash,
			FileSize:    fileSize,
			RuleCount:   ruleCount,
			Tags:        p.Tags,
		}
		ruleObj, err = h.manager.AddRule(ctx, req, userID)
		if err != nil {
			// Restore the prior destination (or remove the newly placed file if
			// there was none) so a failed import leaves the tree as it was.
			fsutil.RestoreBackup(restoreBackup, finalPath)
			debug.Error("finalizeRule: failed to add rule to database: %v", err)
			return nil, httputil.Errorf(http.StatusInternalServerError, "Failed to add rule")
		}
		fsutil.DiscardBackup(restoreBackup)
	}

	return &ruleStoreResult{
		Rule:      ruleObj,
		FinalPath: finalPath,
		RuleCount: ruleCount,
	}, nil
}
