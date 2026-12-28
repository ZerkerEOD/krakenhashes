package wordlist

import (
	"context"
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

// prepareWordlistMeta derives the metadata defaults shared by multipart
// upload (GH-era) and URL import (GH #157): wordlist type falls back to
// "general", format is decided purely by file extension (any client-supplied
// format is overwritten, matching upload behavior), and an absent name falls
// back to the lowercase base name of the source file.
func prepareWordlistMeta(fileName, name, wordlistType string) (finalName, wlType, format string) {
	if wordlistType == "" {
		wordlistType = "general"
	}

	// Map file extension to database format enum.
	format = "plaintext"
	ext := strings.ToLower(filepath.Ext(fileName))
	switch ext {
	case ".gz", ".zip":
		format = "compressed"
	case ".txt", ".lst", ".dict", "":
		format = "plaintext"
	}

	if name == "" {
		// Lowercase to match what the monitor does.
		name = strings.ToLower(fsutil.ExtractBaseNameWithoutExt(fileName))
	}
	return name, wordlistType, format
}

// wordlistStoreParams carries everything the shared store pipeline needs to
// turn an already-written temp file into a stored wordlist.
type wordlistStoreParams struct {
	TempPath     string // temp file holding the content; consumed (moved/deleted)
	SourceName   string // original upload filename or URL basename
	Name         string // may be empty; defaulted from SourceName
	Description  string
	WordlistType string // may be empty; defaulted
	Format       string // recomputed from SourceName extension
	Tags         []string
	MD5Hash      string
	FileSize     int64
}

// wordlistStoreResult describes a completed store operation.
type wordlistStoreResult struct {
	Wordlist   *models.Wordlist // created or updated wordlist (nil when duplicate)
	Existing   *models.Wordlist // the pre-existing wordlist on the duplicate path
	FinalPath  string           // absolute path the file now lives at
	Duplicate  bool             // true when an identical resource already existed
	DupMessage string           // human explanation accompanying Duplicate
}

// finalizeWordlist is the shared post-stream pipeline for multipart upload
// and URL import: dedupe by MD5 hash, reconcile filename collisions, move the
// temp file into the wordlist tree, and create/update the database row.
//
// On any failure the temp file is cleaned up and an *httputil.HTTPError is
// returned with the same statuses/messages the original upload handler used.
func (h *Handler) finalizeWordlist(ctx context.Context, userID uuid.UUID, p wordlistStoreParams) (*wordlistStoreResult, *httputil.HTTPError) {
	name, wordlistType, format := prepareWordlistMeta(p.SourceName, p.Name, p.WordlistType)

	// Relative storage path: type subdirectory + sanitized file name.
	fileNamePath := filepath.Join(wordlistType, fsutil.SanitizeFilename(p.SourceName))
	debug.Info("finalizeWordlist: using sanitized filename with subdirectory: %s", fileNamePath)

	destPath, err := h.manager.GetWordlistPath(fileNamePath, wordlistType)
	if err != nil {
		os.Remove(p.TempPath)
		debug.Error("finalizeWordlist: rejected wordlist path %q: %v", fileNamePath, err)
		return nil, httputil.Errorf(http.StatusBadRequest, "invalid wordlist filename: %v", err)
	}

	// Dedupe by content hash first (same as upload).
	existing, err := h.manager.GetWordlistByMD5Hash(ctx, p.MD5Hash)
	if err != nil {
		os.Remove(p.TempPath)
		debug.Error("finalizeWordlist: failed to check for duplicate wordlist: %v", err)
		return nil, httputil.Errorf(http.StatusInternalServerError, "Failed to check for duplicate wordlist")
	}
	if existing != nil {
		debug.Info("finalizeWordlist: duplicate wordlist detected with MD5 hash: %s", p.MD5Hash)
		os.Remove(p.TempPath)
		return &wordlistStoreResult{
			Existing:   existing,
			Duplicate:  true,
			DupMessage: "Wordlist already exists",
		}, nil
	}

	// Filename collision handling.
	existingByName, err := h.manager.GetWordlistByFilename(ctx, fileNamePath)
	if err != nil {
		os.Remove(p.TempPath)
		debug.Error("finalizeWordlist: failed to check for wordlist with same filename: %v", err)
		return nil, httputil.Errorf(http.StatusInternalServerError, "Failed to check for existing wordlist")
	}

	// Decide whether this is a content replacement of an existing same-named
	// wordlist, and short-circuit the identical-content duplicate before
	// touching the filesystem.
	isUpdate := false
	if existingByName != nil {
		if existingByName.MD5Hash == p.MD5Hash {
			debug.Info("finalizeWordlist: existing wordlist has same MD5 hash, returning existing wordlist")
			os.Remove(p.TempPath)
			return &wordlistStoreResult{
				Existing:   existingByName,
				Duplicate:  true,
				DupMessage: "Wordlist already exists with same content",
			}, nil
		}
		isUpdate = true
	}

	// Place the file BEFORE creating/updating the database row. If placement
	// failed after a row was written, the row's checksum would make a later
	// retry look like a duplicate while no file exists. Moving first keeps row
	// creation and file placement failure-atomic. MoveFileIntoPlace consumes
	// the temp file on every path.
	destDir := filepath.Dir(destPath)
	if err := os.MkdirAll(destDir, 0755); err != nil {
		os.Remove(p.TempPath)
		debug.Error("finalizeWordlist: failed to create destination directory: %v", err)
		return nil, httputil.Errorf(http.StatusInternalServerError, "Failed to create directory")
	}
	// Back up any existing destination file — even one with no DB row (present
	// from a manual copy or a monitor that has not indexed it yet) — so a failed
	// DB write can restore it. BackupForReplace returns "" when nothing exists,
	// so a brand-new placement still cleans up correctly on failure.
	restoreBackup, err := fsutil.BackupForReplace(destPath)
	if err != nil {
		os.Remove(p.TempPath)
		debug.Error("finalizeWordlist: failed to back up existing wordlist file: %v", err)
		return nil, httputil.Errorf(http.StatusInternalServerError, "Failed to save file")
	}
	if err := fsutil.MoveFileIntoPlace(p.TempPath, destPath); err != nil {
		fsutil.DiscardBackup(restoreBackup) // move failure leaves the old file intact
		debug.Error("finalizeWordlist: %v", err)
		return nil, httputil.Errorf(http.StatusInternalServerError, "Failed to save file")
	}
	debug.Info("finalizeWordlist: file moved to final location: %s", destPath)

	var wordlistObj *models.Wordlist
	if isUpdate {
		// Different content under an existing filename: update the row to match
		// the file just placed.
		debug.Info("finalizeWordlist: existing wordlist has different MD5 hash, updating")
		updateReq := &models.WordlistUpdateRequest{
			Name:         name,
			Description:  p.Description,
			WordlistType: wordlistType,
			Format:       format,
			Tags:         append(p.Tags, "updated"),
		}
		if _, err := h.manager.UpdateWordlist(ctx, existingByName.ID, updateReq, userID); err != nil {
			fsutil.RestoreBackup(restoreBackup, destPath) // put the prior content back
			debug.Error("finalizeWordlist: failed to update existing wordlist: %v", err)
			return nil, httputil.Errorf(http.StatusInternalServerError, "Failed to update existing wordlist")
		}
		// UpdateWordlist only touches descriptive fields; persist the new
		// content metadata so the stored checksum/size describe the replaced
		// file. Word count is recalculated by the async verification pass
		// (new uploads also start at 0 here).
		if err := h.manager.UpdateWordlistFileInfo(ctx, existingByName.ID, p.MD5Hash, p.FileSize); err != nil {
			fsutil.RestoreBackup(restoreBackup, destPath)
			debug.Error("finalizeWordlist: failed to update wordlist file info: %v", err)
			return nil, httputil.Errorf(http.StatusInternalServerError, "Failed to update wordlist file info")
		}
		fsutil.DiscardBackup(restoreBackup)
		wordlistObj = existingByName
		wordlistObj.MD5Hash = p.MD5Hash
		wordlistObj.FileSize = p.FileSize
	} else {
		req := &models.WordlistAddRequest{
			Name:         name,
			Description:  p.Description,
			WordlistType: wordlistType,
			Format:       format,
			FileName:     fileNamePath,
			MD5Hash:      p.MD5Hash,
			FileSize:     p.FileSize,
			WordCount:    0, // Updated during verification
			Tags:         p.Tags,
		}
		wordlistObj, err = h.manager.AddWordlist(ctx, req, userID)
		if err != nil {
			// Restore the prior destination (or remove the newly placed file if
			// there was none) so a failed import leaves the tree as it was.
			fsutil.RestoreBackup(restoreBackup, destPath)
			debug.Error("finalizeWordlist: failed to add wordlist: %v", err)
			return nil, httputil.Errorf(http.StatusInternalServerError, "Failed to add wordlist")
		}
		fsutil.DiscardBackup(restoreBackup)
	}

	return &wordlistStoreResult{
		Wordlist:  wordlistObj,
		FinalPath: destPath,
	}, nil
}
