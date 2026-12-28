package rule

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/urlimport"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/fsutil"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/httputil"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

// ImportURLRequest is the JSON body for POST /rules/import-url.
// URL and rule_type are required; the rest mirrors the multipart upload
// fields.
type ImportURLRequest struct {
	URL            string   `json:"url"`
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	RuleType       string   `json:"rule_type"`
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

// HandleImportRuleFromURL kicks off a background download of a rule file from
// a user-supplied http(s) URL and returns an import id to poll.
func (h *Handler) HandleImportRuleFromURL(w http.ResponseWriter, r *http.Request) {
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
	if req.RuleType == "" {
		// The upload endpoint enforces this after streaming (form field order
		// is unpredictable in multipart); with a JSON body we can reject up
		// front with the same message.
		httputil.RespondWithError(w, http.StatusBadRequest, "Rule type is required")
		return
	}

	importID := h.imports.Create(userID.String())

	// Background ownership: the import outlives this request, so it runs on a
	// detached context with the registry tracking its lifecycle.
	go h.runRuleImport(importID, userID, req)

	debug.Info("HandleImportRuleFromURL: started import %s for user %s: %s", importID, userID, urlimport.RedactURL(req.URL))
	httputil.RespondWithJSON(w, http.StatusAccepted, importsResponse{ImportID: importID})
}

// HandleRuleImportStatus reports the state of an owned import.
func (h *Handler) HandleRuleImportStatus(w http.ResponseWriter, r *http.Request) {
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

// runRuleImport executes the download + store pipeline in the background,
// mirroring progress through the registry.
func (h *Handler) runRuleImport(importID string, userID uuid.UUID, req ImportURLRequest) {
	ctx := context.Background()
	reg := h.imports

	fail := func(err error) {
		debug.Error("rule import %s failed: %v", importID, err)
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
	debug.Info("rule import %s: downloaded %d bytes (md5 %s)", importID, res.Size, res.MD5)

	// Derive the source file name for storage. Mirrors multipart upload: only
	// the sanitized basename of the source enters the storage path.
	// Prefer the server-provided Content-Disposition filename (it carries the
	// real extension for extensionless endpoints), else the URL basename.
	rawName := res.SuggestedName
	if rawName == "" {
		rawName = basenameOf(res.FinalURL)
	}
	sourceName := fsutil.SanitizeFilename(rawName)
	if sourceName == "" {
		sourceName = "imported_rules.rule"
	}

	// Count rules up front — equivalent to the upload path's streaming
	// ruleCounter (both count every non-comment line); the finalize pipeline
	// may recount after normalization or apply the John estimate.
	streamCount, err := fsutil.CountHashcatRules(res.TempPath)
	if err != nil {
		// Do not store a "verified" count of 0 for a file we could not count
		// (e.g. a comment longer than the scanner's line limit). Fail instead
		// so the recorded metadata is never silently wrong.
		os.Remove(res.TempPath)
		fail(fmt.Errorf("failed to count rules: %w", err))
		return
	}

	res2, herr := h.finalizeRule(ctx, userID, ruleStoreParams{
		TempPath:    res.TempPath,
		SourceName:  sourceName,
		Name:        req.Name,
		Description: req.Description,
		RuleType:    req.RuleType,
		Tags:        req.Tags,
		MD5Hash:     res.MD5,
		FileSize:    res.Size,
		RuleCount:   streamCount,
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
		})
		debug.Info("rule import %s: duplicate (%s)", importID, res2.DupMsg)
		return
	}

	// Match upload behavior: verify before declaring completion. Verification
	// failure only warns — it does not fail the import.
	ruleObj := res2.Rule
	verifyReq := &models.RuleVerifyRequest{
		Status:    "verified",
		RuleCount: &res2.RuleCount,
	}
	if err := h.manager.VerifyRule(ctx, ruleObj.ID, verifyReq); err != nil {
		debug.Warning("rule import %s: failed to verify rule %d: %v", importID, ruleObj.ID, err)
	} else {
		debug.Info("rule import %s: verified rule %d with %d rules", importID, ruleObj.ID, res2.RuleCount)
	}

	reg.Update(importID, func(s *urlimport.Status) {
		s.State = urlimport.StateCompleted
		s.ResourceID = int64(ruleObj.ID)
	})
	debug.Info("rule import %s: completed, rule ID %d", importID, ruleObj.ID)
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
