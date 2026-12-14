package binary

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/binary"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/binary/version"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func hashcatOnlyFake() *testutil.FakeBinaryManager {
	return &testutil.FakeBinaryManager{Versions: []*binary.BinaryVersion{
		testutil.NewFakeBinaryVersion(11, binary.BinaryTypeHashcat, "7.1.2", true),
		testutil.NewFakeBinaryVersion(10, binary.BinaryTypeHashcat, "6.2.6", false),
	}}
}

func withJohnFake() *testutil.FakeBinaryManager {
	m := hashcatOnlyFake()
	m.Versions = append([]*binary.BinaryVersion{
		testutil.NewFakeBinaryVersion(20, binary.BinaryTypeJohn, "1.9.0", true),
	}, m.Versions...)
	return m
}

func getPatterns(t *testing.T, m binary.Manager, query string) (*httptest.ResponseRecorder, version.PatternsResponse) {
	t.Helper()
	rr := httptest.NewRecorder()
	ServePatterns(m, rr, httptest.NewRequest(http.MethodGet, "/api/binary/patterns"+query, nil))
	var resp version.PatternsResponse
	if rr.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &resp))
	}
	return rr, resp
}

// TestServePatterns_TypeScoped: without ?type the response is the hashcat
// response, byte-for-byte unchanged by a registered John binary.
func TestServePatterns_TypeScoped(t *testing.T) {
	base, _ := getPatterns(t, hashcatOnlyFake(), "")
	require.Equal(t, http.StatusOK, base.Code)

	for _, leaky := range []bool{false, true} {
		m := withJohnFake()
		m.IgnoreTypeFilter = leaky
		for _, q := range []string{"", "?type=", "?type=hashcat"} {
			rr, resp := getPatterns(t, m, q)
			require.Equal(t, http.StatusOK, rr.Code, q)
			require.Equal(t, base.Body.String(), rr.Body.String(), "query %q (leaky=%v)", q, leaky)
			require.NotContains(t, resp.ActiveBinaryIds, int64(20), q)
		}

		rr, resp := getPatterns(t, m, "?type=john")
		require.Equal(t, http.StatusOK, rr.Code)
		require.Equal(t, []int64{20}, resp.ActiveBinaryIds)
		require.NotNil(t, resp.DefaultBinaryId)
		require.Equal(t, int64(20), *resp.DefaultBinaryId)
		for _, p := range resp.Patterns {
			require.NotContains(t, p.Display, "Hashcat")
		}
	}

	for _, q := range []string{"?type=bogus", "?type=HASHCAT", "?type=jtr"} {
		rr, _ := getPatterns(t, withJohnFake(), q)
		require.Equal(t, http.StatusBadRequest, rr.Code, q)
	}
}

func TestHandleAddVersion_RejectsInvalidBinaryType(t *testing.T) {
	h := NewHandler(withJohnFake())
	for _, bt := range []string{"", "bogus", "HASHCAT"} {
		body := `{"binary_type":"` + bt + `","compression_type":"7z","source_url":"http://example.invalid/x.7z","file_name":"x.7z","version":"1.0.0"}`
		req := httptest.NewRequest(http.MethodPost, "/api/admin/binary", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), "user_id", uuid.NewString()))
		rr := httptest.NewRecorder()
		h.HandleAddVersion(rr, req)
		require.Equal(t, http.StatusBadRequest, rr.Code, "binary_type %q", bt)
	}
}

func TestHandleUploadVersion_RejectsInvalidBinaryType(t *testing.T) {
	h := NewHandler(withJohnFake())
	for _, bt := range []string{"bogus", "HASHCAT"} {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		require.NoError(t, w.WriteField("binary_type", bt))
		require.NoError(t, w.WriteField("compression_type", "7z"))
		require.NoError(t, w.WriteField("file_name", "x.7z"))
		require.NoError(t, w.WriteField("version", "1.0.0"))
		fw, err := w.CreateFormFile("file", "x.7z")
		require.NoError(t, err)
		_, _ = fw.Write([]byte("data"))
		require.NoError(t, w.Close())

		req := httptest.NewRequest(http.MethodPost, "/api/admin/binary/upload", &buf)
		req.Header.Set("Content-Type", w.FormDataContentType())
		req = req.WithContext(context.WithValue(req.Context(), "user_id", uuid.NewString()))
		rr := httptest.NewRecorder()
		h.HandleUploadVersion(rr, req)
		require.Equal(t, http.StatusBadRequest, rr.Code, "binary_type %q", bt)
	}
}

// recordingBinaryManager wraps the read-only FakeBinaryManager and records a
// successful add as an active, verified version so a valid John add is visible
// to CountActiveBinaries. The embedded fake's AddVersion/AddVersionFromUpload
// are stubs that return an error, so a handler-level positive test needs these
// overrides to observe success; everything else (reads, counts) is inherited.
type recordingBinaryManager struct {
	*testutil.FakeBinaryManager
	nextID int64
}

func newRecordingManager() *recordingBinaryManager {
	return &recordingBinaryManager{FakeBinaryManager: hashcatOnlyFake(), nextID: 1000}
}

func (m *recordingBinaryManager) record(v *binary.BinaryVersion) {
	m.nextID++
	v.ID = m.nextID
	v.IsActive = true
	v.VerificationStatus = binary.VerificationStatusVerified
	m.Versions = append([]*binary.BinaryVersion{v}, m.Versions...)
}

func (m *recordingBinaryManager) AddVersion(ctx context.Context, v *binary.BinaryVersion) error {
	m.record(v)
	return nil
}

func (m *recordingBinaryManager) AddVersionFromUpload(ctx context.Context, v *binary.BinaryVersion, file io.Reader, fileSize int64) error {
	m.record(v)
	return nil
}

// TestHandleAddVersion_AcceptsJohnWithValidCompression is the positive sibling
// of TestHandleAddVersion_RejectsInvalidBinaryType: a John add with a valid
// .zip/.7z compression and a version succeeds and leaves an active, verified
// John binary behind. This guards the bootstrap path, where the first John
// binary must be addable before John is reported as available.
func TestHandleAddVersion_AcceptsJohnWithValidCompression(t *testing.T) {
	ctx := context.Background()
	for _, ct := range []string{"7z", "zip"} {
		m := newRecordingManager()
		before, err := m.CountActiveBinaries(ctx, binary.BinaryTypeJohn)
		require.NoError(t, err)
		require.Equal(t, 0, before, "no John binary should exist before the add")

		h := NewHandler(m)
		body := `{"binary_type":"john","compression_type":"` + ct + `","source_url":"http://example.invalid/john.` + ct + `","file_name":"john-1.9.0-jumbo-1.` + ct + `","version":"1.9.0-jumbo-1"}`
		req := httptest.NewRequest(http.MethodPost, "/api/admin/binary", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), "user_id", uuid.NewString()))
		rr := httptest.NewRecorder()
		h.HandleAddVersion(rr, req)

		require.Equal(t, http.StatusCreated, rr.Code, "compression %q", ct)
		after, err := m.CountActiveBinaries(ctx, binary.BinaryTypeJohn)
		require.NoError(t, err)
		require.Greater(t, after, 0, "compression %q should leave an active verified John binary", ct)
	}
}

// TestHandleUploadVersion_AcceptsJohnWithValidCompression is the upload-path
// positive sibling.
func TestHandleUploadVersion_AcceptsJohnWithValidCompression(t *testing.T) {
	ctx := context.Background()
	for _, ct := range []string{"7z", "zip"} {
		m := newRecordingManager()
		h := NewHandler(m)

		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		require.NoError(t, w.WriteField("binary_type", "john"))
		require.NoError(t, w.WriteField("compression_type", ct))
		require.NoError(t, w.WriteField("file_name", "john-1.9.0-jumbo-1."+ct))
		require.NoError(t, w.WriteField("version", "1.9.0-jumbo-1"))
		fw, err := w.CreateFormFile("file", "john-1.9.0-jumbo-1."+ct)
		require.NoError(t, err)
		_, _ = fw.Write([]byte("data"))
		require.NoError(t, w.Close())

		req := httptest.NewRequest(http.MethodPost, "/api/admin/binary/upload", &buf)
		req.Header.Set("Content-Type", w.FormDataContentType())
		req = req.WithContext(context.WithValue(req.Context(), "user_id", uuid.NewString()))
		rr := httptest.NewRecorder()
		h.HandleUploadVersion(rr, req)

		require.Equal(t, http.StatusCreated, rr.Code, "compression %q", ct)
		after, err := m.CountActiveBinaries(ctx, binary.BinaryTypeJohn)
		require.NoError(t, err)
		require.Greater(t, after, 0, "compression %q should leave an active verified John binary", ct)
	}
}

// TestHandleAddVersion_RejectsJohnTarCompression asserts a John binary cannot
// be registered as a tar archive, since agents only extract .zip/.7z and a tar
// package would register as available and then never run a John job.
func TestHandleAddVersion_RejectsJohnTarCompression(t *testing.T) {
	h := NewHandler(withJohnFake())
	for _, ct := range []string{"tar.gz", "tar.xz"} {
		body := `{"binary_type":"john","compression_type":"` + ct + `","source_url":"http://example.invalid/john.tar","file_name":"john-1.9.0.` + ct + `","version":"1.9.0"}`
		req := httptest.NewRequest(http.MethodPost, "/api/admin/binary", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), "user_id", uuid.NewString()))
		rr := httptest.NewRecorder()
		h.HandleAddVersion(rr, req)
		require.Equal(t, http.StatusBadRequest, rr.Code, "compression %q", ct)
	}
}

// TestHandleUploadVersion_RejectsJohnTarCompression is the upload-path sibling.
func TestHandleUploadVersion_RejectsJohnTarCompression(t *testing.T) {
	h := NewHandler(withJohnFake())
	for _, ct := range []string{"tar.gz", "tar.xz"} {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		require.NoError(t, w.WriteField("binary_type", "john"))
		require.NoError(t, w.WriteField("compression_type", ct))
		require.NoError(t, w.WriteField("file_name", "john-1.9.0."+ct))
		require.NoError(t, w.WriteField("version", "1.9.0"))
		fw, err := w.CreateFormFile("file", "john-1.9.0."+ct)
		require.NoError(t, err)
		_, _ = fw.Write([]byte("data"))
		require.NoError(t, w.Close())

		req := httptest.NewRequest(http.MethodPost, "/api/admin/binary/upload", &buf)
		req.Header.Set("Content-Type", w.FormDataContentType())
		req = req.WithContext(context.WithValue(req.Context(), "user_id", uuid.NewString()))
		rr := httptest.NewRecorder()
		h.HandleUploadVersion(rr, req)
		require.Equal(t, http.StatusBadRequest, rr.Code, "compression %q", ct)
	}
}
