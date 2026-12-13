package binary

import (
	"bytes"
	"context"
	"encoding/json"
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
