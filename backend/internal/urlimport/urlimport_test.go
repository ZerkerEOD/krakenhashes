package urlimport

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// privateListener starts an HTTP test server on a private (RFC1918) address
// so egress policy permits the fetch — loopback is deliberately blocked, and
// httptest.NewServer binds to 127.0.0.1. Skips the test when the host has no
// usable private address (e.g. a locked-down CI runner).
func privateListener(t *testing.T, handler http.Handler) (*httptest.Server, string) {
	t.Helper()
	conn, err := net.Dial("udp", "8.8.8.8:53")
	if err == nil {
		defer conn.Close()
	}
	var candidate string
	addrs, ifaceErr := net.InterfaceAddrs()
	if ifaceErr == nil {
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || !ipNet.IP.IsPrivate() || ipNet.IP.IsLoopback() || ipNet.IP.To4() == nil {
				continue
			}
			candidate = ipNet.IP.String()
			break
		}
	}
	if candidate == "" {
		t.Skip("no private IPv4 address available; cannot serve an egress-permittable test endpoint")
	}
	l, err := net.Listen("tcp", net.JoinHostPort(candidate, "0"))
	if err != nil {
		t.Skipf("cannot listen on private address %s: %v", candidate, err)
	}
	srv := &httptest.Server{
		Listener: l,
		Config:   &http.Server{Handler: handler},
	}
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, candidate
}

func TestCopyWithLimit(t *testing.T) {
	// Under the cap: succeeds and copies everything.
	var out bytes.Buffer
	n, err := copyWithLimit(&out, strings.NewReader("hello"), 10)
	if err != nil || n != 5 || out.String() != "hello" {
		t.Fatalf("under-limit copy: n=%d err=%v out=%q", n, err, out.String())
	}

	// Unlimited (maxBytes <= 0): copies everything regardless of size.
	out.Reset()
	n, err = copyWithLimit(&out, strings.NewReader("hello world"), 0)
	if err != nil || n != 11 || out.String() != "hello world" {
		t.Fatalf("unlimited copy: n=%d err=%v out=%q", n, err, out.String())
	}

	// Exactly at the cap: succeeds.
	out.Reset()
	n, err = copyWithLimit(&out, strings.NewReader("hello"), 5)
	if err != nil || n != 5 {
		t.Fatalf("at-limit copy: n=%d err=%v", n, err)
	}

	// Over the cap: aborts with ErrTooLarge. A chunk that would cross the cap
	// is rejected whole, so nothing is written once the cap is crossed.
	out.Reset()
	n, err = copyWithLimit(&out, strings.NewReader("hello world"), 5)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
	if n != 0 {
		t.Fatalf("cap overflow wrote %d bytes, want 0", n)
	}
}

func TestRegistryOwnershipAndLifecycle(t *testing.T) {
	reg := NewRegistry()

	alice := "11111111-1111-1111-1111-111111111111"
	bob := "22222222-2222-2222-2222-222222222222"

	id := reg.Create(alice)

	// Owner sees a downloading import.
	st, ok := reg.Get(id, alice)
	if !ok || st.State != StateDownloading {
		t.Fatalf("fresh import: ok=%v state=%v", ok, st.State)
	}

	// Another user cannot see it (ownership scoping).
	if _, ok := reg.Get(id, bob); ok {
		t.Fatal("import leaked across users")
	}

	// Unknown id is not found.
	if _, ok := reg.Get("nope", alice); ok {
		t.Fatal("unknown import id returned")
	}

	// Progress + completion.
	reg.Update(id, func(s *Status) {
		s.TotalBytes = 200
		s.DownloadedBytes = 50
	})
	st, _ = reg.Get(id, alice)
	if st.Percent != 25 || st.TotalBytes != 200 {
		t.Fatalf("progress: %+v", st)
	}

	reg.Update(id, func(s *Status) {
		s.State = StateCompleted
		s.ResourceID = 42
	})
	st, _ = reg.Get(id, alice)
	if st.State != StateCompleted || st.ResourceID != 42 || st.Duplicate {
		t.Fatalf("completion: %+v", st)
	}
}

func TestRegistryDuplicateFlagSurvivesSnapshot(t *testing.T) {
	reg := NewRegistry()
	id := reg.Create("user")
	reg.Update(id, func(s *Status) {
		s.State = StateCompleted
		s.Duplicate = true
		s.Error = ""
	})
	st, ok := reg.Get(id, "user")
	if !ok || !st.Duplicate || st.State != StateCompleted {
		t.Fatalf("duplicate snapshot: ok=%v %+v", ok, st)
	}
}

func TestFetchChecksumMismatchFailsClosed(t *testing.T) {
	// Isolate temp files to this test's directory so the kh_import_*.part
	// cleanup assertion cannot be tripped by an unrelated/concurrent import.
	t.Setenv("TMPDIR", t.TempDir())
	body := []byte("alpha\nbeta\ngamma\n")
	srv, _ := privateListener(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(body)
	}))

	sum := md5.Sum(body)
	wrong := hex.EncodeToString(sum[:])
	// Corrupt one nibble to force a mismatch while staying valid hex.
	if wrong[0] == '0' {
		wrong = "1" + wrong[1:]
	} else {
		wrong = "0" + wrong[1:]
	}

	res, err := FetchToTempFile(t.Context(), srv.URL+"/wordlists/a.txt", FetchOptions{
		ExpectedMD5: wrong,
	})
	if !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("want ErrChecksumMismatch, got %v", err)
	}
	if res != nil {
		t.Fatalf("result returned alongside mismatch error: %+v", res)
	}
	// Fail closed: no partial temp file survives.
	matches, _ := filepath.Glob(os.TempDir() + "/kh_import_*.part")
	if len(matches) != 0 {
		t.Fatalf("temp files survived checksum failure: %v", matches)
	}
}

func TestFetchAcceptsMatchingChecksum(t *testing.T) {
	body := []byte("one\ntwo\nthree\n")
	srv, _ := privateListener(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(body)
	}))

	sum := md5.Sum(body)
	sha := sha256.Sum256(body)

	res, err := FetchToTempFile(t.Context(), srv.URL+"/wordlists/small.txt", FetchOptions{
		ExpectedMD5:    hex.EncodeToString(sum[:]),
		ExpectedSHA256: hex.EncodeToString(sha[:]),
	})
	if err != nil {
		t.Fatalf("happy-path fetch failed: %v", err)
	}
	t.Cleanup(func() { os.Remove(res.TempPath) })

	if res.Size != int64(len(body)) {
		t.Fatalf("size %d, want %d", res.Size, len(body))
	}
	if res.MD5 != hex.EncodeToString(sum[:]) || res.SHA256 != hex.EncodeToString(sha[:]) {
		t.Fatalf("digest mismatch: md5=%s sha256=%s", res.MD5, res.SHA256)
	}
	got, err := os.ReadFile(res.TempPath)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("temp file content mismatch: err=%v got=%q", err, got)
	}
}

func TestFetchAbortsPastCapWhileStreaming(t *testing.T) {
	// Isolate temp files to this test's directory so the kh_import_*.part
	// cleanup assertion cannot be tripped by an unrelated/concurrent import.
	t.Setenv("TMPDIR", t.TempDir())
	// A large body with no Content-Length (chunked); the cap must still
	// terminate the transfer.
	srv, _ := privateListener(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Transfer-Encoding", "chunked")
		chunk := bytes.Repeat([]byte("0123456789abcdef\n"), 64) // ~1 KiB
		for i := 0; i < 32; i++ {
			w.Write(chunk)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
	}))

	_, err := FetchToTempFile(t.Context(), srv.URL+"/big.txt", FetchOptions{
		MaxBytes: 4096,
	})
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}
	matches, _ := filepath.Glob(os.TempDir() + "/kh_import_*.part")
	if len(matches) != 0 {
		t.Fatalf("temp files survived cap abort: %v", matches)
	}
}

func TestFetchUnlimitedByDefaultCompletes(t *testing.T) {
	// Default (unlimited) configuration must happily swallow a chunked body
	// that no per-call cap is applied to.
	body := bytes.Repeat([]byte("0123456789abcdef\n"), 64)
	srv, _ := privateListener(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Transfer-Encoding", "chunked")
		for i := 0; i < 32; i++ {
			w.Write(body)
		}
	}))

	res, err := FetchToTempFile(t.Context(), srv.URL+"/huge.bin", FetchOptions{})
	if err != nil {
		t.Fatalf("unlimited fetch failed: %v", err)
	}
	t.Cleanup(func() { os.Remove(res.TempPath) })

	if want := int64(32 * len(body)); res.Size != want {
		t.Fatalf("size %d, want %d", res.Size, want)
	}
}

func TestFetchEmptyBodyRejected(t *testing.T) {
	srv, _ := privateListener(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	_, err := FetchToTempFile(t.Context(), srv.URL+"/empty.txt", FetchOptions{})
	if !errors.Is(err, ErrEmptyBody) {
		t.Fatalf("want ErrEmptyBody, got %v", err)
	}
}

func TestFetchRejectsLoopback(t *testing.T) {
	// Plain httptest binds 127.0.0.1 — exactly the SSRF-blocked class, which
	// doubles as the loopback-rejection test.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler must not be reached; loopback fetch must be rejected up front")
	}))
	defer srv.Close()

	_, err := FetchToTempFile(t.Context(), srv.URL+"/secret", FetchOptions{})
	if err == nil {
		t.Fatal("loopback fetch unexpectedly succeeded")
	}
}

func TestFetchRejectsNonHTTPTypes(t *testing.T) {
	if _, err := FetchToTempFile(t.Context(), "ftp://example.invalid/x", FetchOptions{}); err == nil {
		t.Fatal("ftp scheme unexpectedly accepted")
	}
	if _, err := FetchToTempFile(t.Context(), "file:///etc/passwd", FetchOptions{}); err == nil {
		t.Fatal("file scheme unexpectedly accepted")
	}
}

func TestIsHexHash(t *testing.T) {
	valid := strings.Repeat("a", 32)
	if !isHexHash(valid, md5.Size) {
		t.Fatal("valid md5 rejected")
	}
	if isHexHash(strings.ToUpper(valid), md5.Size) {
		t.Fatal("uppercase accepted although normalization is caller's job")
	}
	if isHexHash(strings.Repeat("a", 31)+"z", md5.Size) {
		t.Fatal("invalid char accepted")
	}
	if isHexHash(valid, sha256.Size) {
		t.Fatal("wrong length accepted")
	}
}
