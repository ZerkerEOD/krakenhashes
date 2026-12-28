package wordlist

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/urlimport"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/fsutil"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/httputil"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

// ImportURLRequest is the JSON body for POST /wordlists/import-url.
// Only URL is required; everything else mirrors the multipart upload fields
// and is defaulted exactly the same way (see prepareWordlistMeta).
type ImportURLRequest struct {
	URL            string   `json:"url"`
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	WordlistType   string   `json:"wordlist_type"`
	Tags           []string `json:"tags"`
	ExpectedMD5    string   `json:"expected_md5"`
	ExpectedSHA256 string   `json:"expected_sha256"`
}

// importsResponse is returned by the import kickoff endpoint.
type importsResponse struct {
	ImportID string `json:"import_id"`
}

// getUserID extracts the authenticated user's UUID from the request context
// (populated by middleware.RequireAuth).
func getUserID(r *http.Request) (uuid.UUID, *httputil.HTTPError) {
	userIDStr, ok := r.Context().Value("user_id").(string)
	if !ok {
		return uuid.Nil, httputil.Errorf(http.StatusUnauthorized, "User not authenticated")
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		debug.Error("Failed to parse user ID as UUID: %v", err)
		return uuid.Nil, httputil.Errorf(http.StatusInternalServerError, "Invalid user ID")
	}
	return userID, nil
}

// HandleImportWordlistFromURL kicks off a background download of a wordlist
// from a user-supplied http(s) URL and returns an import id to poll.
func (h *Handler) HandleImportWordlistFromURL(w http.ResponseWriter, r *http.Request) {
	userID, herr := getUserID(r)
	if herr != nil {
		httputil.RespondHTTPError(w, herr)
		return
	}

	var req ImportURLRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondWithError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if req.URL == "" {
		httputil.RespondWithError(w, http.StatusBadRequest, "URL is required")
		return
	}

	importID := h.imports.Create(userID.String())

	// Background ownership: the import outlives this request, so it runs on a
	// detached context with the registry tracking its lifecycle.
	go h.runWordlistImport(importID, userID, req)

	debug.Info("HandleImportWordlistFromURL: started import %s for user %s: %s", importID, userID, urlimport.RedactURL(req.URL))
	httputil.RespondWithJSON(w, http.StatusAccepted, importsResponse{ImportID: importID})
}

// HandleWordlistImportStatus reports the state of an owned import.
func (h *Handler) HandleWordlistImportStatus(w http.ResponseWriter, r *http.Request) {
	userID, herr := getUserID(r)
	if herr != nil {
		httputil.RespondHTTPError(w, herr)
		return
	}

	importID := mux.Vars(r)["import_id"]
	if importID == "" {
		httputil.RespondWithError(w, http.StatusBadRequest, "Import ID is required")
		return
	}

	status, ok := h.imports.Get(importID, userID.String())
	if !ok {
		httputil.RespondWithError(w, http.StatusNotFound, "Import not found")
		return
	}

	httputil.RespondWithJSON(w, http.StatusOK, status)
}

// runWordlistImport executes the download + store pipeline in the background,
// mirroring progress through the registry.
func (h *Handler) runWordlistImport(importID string, userID uuid.UUID, req ImportURLRequest) {
	ctx := context.Background()
	reg := h.imports

	fail := func(err error) {
		debug.Error("wordlist import %s failed: %v", importID, err)
		reg.Update(importID, func(s *urlimport.Status) {
			s.State = urlimport.StateFailed
			s.Error = err.Error()
		})
	}

	// Download with streaming progress + size cap + optional checksum verify.
	res, err := urlimport.FetchToTempFile(ctx, req.URL, urlimport.FetchOptions{
		ExpectedMD5:    req.ExpectedMD5,
		ExpectedSHA256: req.ExpectedSHA256,
		OnProgress: func(downloaded, total int64) {
			reg.Update(importID, func(s *urlimport.Status) {
				s.DownloadedBytes = downloaded
				s.TotalBytes = total
			})
		},
	})
	if err != nil {
		fail(err)
		return
	}

	// Transfer complete: percentage pins at 100 while the store pipeline runs.
	reg.Update(importID, func(s *urlimport.Status) {
		s.State = urlimport.StateProcessing
		s.DownloadedBytes = res.Size
		if s.TotalBytes == 0 {
			s.TotalBytes = res.Size
		}
	})
	debug.Info("wordlist import %s: downloaded %d bytes (md5 %s)", importID, res.Size, res.MD5)

	// Derive the source file name for storage. Mirrors multipart upload: only
	// the sanitized basename of the source enters the storage path. Prefer the
	// server-provided Content-Disposition filename (it carries the real
	// extension for extensionless endpoints), else the URL basename.
	rawName := res.SuggestedName
	if rawName == "" {
		rawName = basenameOf(res.FinalURL)
	}
	sourceName := fsutil.SanitizeFilename(rawName)
	if sourceName == "" {
		sourceName = "imported_wordlist.txt"
	}

	res2, herr := h.finalizeWordlist(ctx, userID, wordlistStoreParams{
		TempPath:     res.TempPath,
		SourceName:   sourceName,
		Name:         req.Name,
		Description:  req.Description,
		WordlistType: req.WordlistType,
		Tags:         req.Tags,
		MD5Hash:      res.MD5,
		FileSize:     res.Size,
	})
	if herr != nil {
		fail(herr)
		return
	}

	if res2.Duplicate {
		reg.Update(importID, func(s *urlimport.Status) {
			s.State = urlimport.StateCompleted
			s.Duplicate = true
			if res2.Existing != nil {
				s.ResourceID = int64(res2.Existing.ID)
			}
			s.Error = ""
		})
		debug.Info("wordlist import %s: duplicate (%s)", importID, res2.DupMessage)
		return
	}

	// Match upload behavior: verify (word count) before declaring completion.
	// Large files verify asynchronously, exactly like the upload path.
	wl := res2.Wordlist
	if res.Size > 100*1024*1024 {
		h.verifyLargeAsync(ctx, wl, res2.FinalPath)
	} else {
		wordCount, err := h.manager.CountWordsInFile(res2.FinalPath)
		if err != nil {
			debug.Warning("wordlist import %s: failed to count words: %v", importID, err)
			// Invalidate any stale verification (mirrors verifyLargeAsync). For a
			// replacement the file/checksum/size already changed, so leaving the
			// previous "verified N words" would misdescribe the new content.
			if verr := h.manager.VerifyWordlist(ctx, wl.ID, &models.WordlistVerifyRequest{Status: "failed"}); verr != nil {
				debug.Warning("wordlist import %s: failed to invalidate verification for wordlist %d: %v", importID, wl.ID, verr)
			}
		} else {
			verifyReq := &models.WordlistVerifyRequest{Status: "verified", WordCount: &wordCount}
			if err := h.manager.VerifyWordlist(ctx, wl.ID, verifyReq); err != nil {
				debug.Warning("wordlist import %s: failed to verify wordlist %d: %v", importID, wl.ID, err)
			} else {
				debug.Info("wordlist import %s: verified wordlist %d with %d words", importID, wl.ID, wordCount)
			}
		}
	}

	reg.Update(importID, func(s *urlimport.Status) {
		s.State = urlimport.StateCompleted
		s.ResourceID = int64(wl.ID)
	})
	debug.Info("wordlist import %s: completed, wordlist ID %d", importID, wl.ID)
}

// verifyLargeAsync reproduces the upload path's asynchronous verification for
// files over 100 MB: word count + verify run in a detached goroutine so a
// huge import does not hold the importing user's status at "processing"
// indefinitely.
func (h *Handler) verifyLargeAsync(ctx context.Context, wl *models.Wordlist, path string) {
	go func() {
		wordCount, err := h.manager.CountWordsInFile(path)
		if err != nil {
			debug.Error("wordlist import: async word count failed for wordlist ID %d: %v", wl.ID, err)
			failStatus := "failed"
			if verifyErr := h.manager.VerifyWordlist(context.Background(), wl.ID, &models.WordlistVerifyRequest{Status: failStatus}); verifyErr != nil {
				debug.Error("wordlist import: failed to mark wordlist %d failed: %v", wl.ID, verifyErr)
			}
			return
		}
		if err := h.manager.VerifyWordlist(context.Background(), wl.ID, &models.WordlistVerifyRequest{Status: "verified", WordCount: &wordCount}); err != nil {
			debug.Error("wordlist import: async verification failed for wordlist ID %d: %v", wl.ID, err)
		} else {
			debug.Info("wordlist import: verified wordlist %d with %d words", wl.ID, wordCount)
		}
	}()
}

// basenameOf extracts the unescaped path basename of a URL, minus query and
// fragment. Empty when the URL has no usable final segment.
func basenameOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	p := path.Base(u.EscapedPath())
	if p == "/" || p == "." {
		return ""
	}
	if unesc, err := url.PathUnescape(p); err == nil {
		p = unesc
	}
	return p
}
