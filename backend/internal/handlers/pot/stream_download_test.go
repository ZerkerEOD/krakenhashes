package pot

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
)

// TestStreamDownload_ErrorHandling verifies streamDownload never presents a
// failed or truncated stream as a successful download: a failure before any
// bytes are sent returns 500 with no attachment header, an empty result still
// returns a 200 attachment with an empty body, and a failure after bytes are
// already committed aborts the response.
func TestStreamDownload_ErrorHandling(t *testing.T) {
	h := &Handler{}
	rowFmt := func(bw *bufio.Writer, _ *models.Hash) { fmt.Fprint(bw, "row\n") }

	t.Run("query fails before any output -> 500, no attachment", func(t *testing.T) {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		h.streamDownload(rr, req, "x.lst",
			func(_ context.Context, _ func(*models.Hash) error) error { return errors.New("db down") },
			rowFmt,
		)
		if rr.Code != http.StatusInternalServerError {
			t.Fatalf("want 500, got %d", rr.Code)
		}
		if cd := rr.Header().Get("Content-Disposition"); cd != "" {
			t.Fatalf("attachment header must be removed on pre-commit error, got %q", cd)
		}
	})

	t.Run("empty result -> 200 + attachment + empty body", func(t *testing.T) {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		h.streamDownload(rr, req, "empty.lst",
			func(_ context.Context, _ func(*models.Hash) error) error { return nil },
			rowFmt,
		)
		if rr.Code != http.StatusOK {
			t.Fatalf("want 200, got %d", rr.Code)
		}
		if !strings.Contains(rr.Header().Get("Content-Disposition"), "empty.lst") {
			t.Fatalf("missing attachment header: %q", rr.Header().Get("Content-Disposition"))
		}
		if rr.Body.Len() != 0 {
			t.Fatalf("want empty body, got %q", rr.Body.String())
		}
	})

	t.Run("rows -> 200 + body", func(t *testing.T) {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		h.streamDownload(rr, req, "x.lst",
			func(_ context.Context, e func(*models.Hash) error) error {
				_ = e(&models.Hash{})
				_ = e(&models.Hash{})
				return nil
			},
			rowFmt,
		)
		if rr.Code != http.StatusOK {
			t.Fatalf("want 200, got %d", rr.Code)
		}
		if rr.Body.String() != "row\nrow\n" {
			t.Fatalf("body=%q", rr.Body.String())
		}
	})

	t.Run("failure after bytes committed -> abort", func(t *testing.T) {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		big := strings.Repeat("A", 300*1024) // exceeds the 256 KiB buffer -> forces a flush (commit)
		defer func() {
			if r := recover(); r != http.ErrAbortHandler {
				t.Fatalf("want panic(http.ErrAbortHandler), got %v", r)
			}
		}()
		h.streamDownload(rr, req, "x.lst",
			func(_ context.Context, e func(*models.Hash) error) error {
				_ = e(&models.Hash{}) // writes `big`, auto-flushes to the client (commits)
				return errors.New("mid-stream failure")
			},
			func(bw *bufio.Writer, _ *models.Hash) { fmt.Fprint(bw, big) },
		)
		t.Fatal("expected streamDownload to panic(http.ErrAbortHandler)")
	})
}
