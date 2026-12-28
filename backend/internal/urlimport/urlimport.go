// Package urlimport implements the server-side fetch half of "Import from
// URL" (GH #157): download a resource over http(s) into a temp file with
// egress-policy enforcement, streaming size accounting, and optional
// checksum verification. The downloaded temp file is handed to the caller,
// which runs the same dedupe/store pipeline used for multipart uploads.
package urlimport

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/egress"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/env"
)

const (
	// ImportTimeout bounds a whole download (connect + body). Generous by
	// design: multi-GB fetches over slow links must survive. Matches the
	// agent-side DownloadTimeoutMinutes=60 precedent.
	ImportTimeout = 60 * time.Minute

	// maxRedirectHops caps redirect chains on top of egress.SecureClient's
	// own per-client limit (kept in sync with it).
	maxRedirectHops = 10
)

// MaxImportBytes is the default per-import size limit in bytes, configured
// via KH_MAX_IMPORT_SIZE_MB (naming consistent with KH_MAX_UPLOAD_SIZE_MB).
// The default of 0 means UNLIMITED, matching multipart upload, which imposes
// no size cap at all — wordlist dumps can legitimately run tens of gigabytes,
// and import should not be more restrictive than upload. Operators who share
// the data volume with untrusted importers can set a ceiling; per-call
// overrides remain available through FetchOptions.MaxBytes. Streaming still
// counts every byte either way, so progress reporting is unaffected.
var MaxImportBytes = func() int64 {
	str := env.GetOrDefault("KH_MAX_IMPORT_SIZE_MB", "0")
	mb, err := strconv.ParseInt(strings.TrimSpace(str), 10, 64)
	if err != nil || mb < 0 {
		debug.Warning("Invalid KH_MAX_IMPORT_SIZE_MB value '%s', using default: unlimited", str)
		return 0
	}
	return mb << 20
}()

// Sentinel errors callers can match on.
var (
	// ErrTooLarge means the response exceeded MaxImportBytes (either declared
	// up front via Content-Length or observed while streaming).
	ErrTooLarge = errors.New("download exceeds the maximum import size")

	// ErrChecksumMismatch means an expected digest was supplied and the
	// downloaded content did not match it. The temp file is deleted before
	// this is returned (fail closed).
	ErrChecksumMismatch = errors.New("downloaded file checksum does not match the expected value")

	// ErrEmptyBody means the server returned a successful status with no
	// content; storing a zero-byte resource would only confuse downstream
	// verification.
	ErrEmptyBody = errors.New("URL returned an empty body")
)

// FetchOptions tunes a single FetchToTempFile call. Zero values fall back to
// the package defaults.
type FetchOptions struct {
	// MaxBytes overrides MaxImportBytes for this fetch.
	MaxBytes int64

	// Timeout overrides ImportTimeout for this fetch.
	Timeout time.Duration

	// ExpectedMD5 / ExpectedSHA256, when non-empty (lowercase hex), are
	// verified against the downloaded bytes after the transfer completes.
	// On mismatch the temp file is removed and ErrChecksumMismatch returned.
	ExpectedMD5    string
	ExpectedSHA256 string

	// OnProgress, when non-nil, is invoked after each chunk with the running
	// byte count and the Content-Length-derived total (0 = unknown).
	OnProgress func(downloaded, total int64)
}

// FetchResult describes a completed, checksum-verified download. TempPath is
// owned by the caller: it must be consumed or removed.
type FetchResult struct {
	TempPath      string
	Size          int64
	MD5           string // lowercase hex of the downloaded bytes
	SHA256        string // lowercase hex of the downloaded bytes
	FinalURL      string // post-redirect URL the body came from
	ContentType   string
	SuggestedName string // filename from Content-Disposition, if the server set one
}

// RedactURL returns a log-safe rendering of a URL: scheme://host/path with any
// embedded credentials and query string removed (query strings and userinfo can
// carry secrets/signed tokens — CWE-532). Falls back to "<redacted-url>" if the
// input does not parse.
func RedactURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "<redacted-url>"
	}
	safe := url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}
	return safe.String()
}

// redactedTransportError renders an http.Client transport error without the
// full URL it embeds (a *url.Error carries the request URL with its query
// tokens / credentials — CWE-532), keeping the underlying cause for diagnostics.
func redactedTransportError(rawURL string, err error) error {
	var uerr *url.Error
	if errors.As(err, &uerr) {
		return fmt.Errorf("download failed for %s: %v", RedactURL(rawURL), uerr.Err)
	}
	return fmt.Errorf("download failed for %s: %v", RedactURL(rawURL), err)
}

// contentDispositionFilename extracts the filename parameter from a
// Content-Disposition header, or "" when absent/unparseable.
func contentDispositionFilename(header string) string {
	if header == "" {
		return ""
	}
	_, params, err := mime.ParseMediaType(header)
	if err != nil {
		return ""
	}
	return params["filename"]
}

// statusError converts a non-2xx response into an error carrying the status.
type statusError struct {
	Code int
	Body string
}

func (e *statusError) Error() string {
	snippet := e.Body
	if len(snippet) > 200 {
		snippet = snippet[:200]
	}
	return fmt.Sprintf("unexpected HTTP status %d: %s", e.Code, strings.TrimSpace(snippet))
}

// httpClient returns a client with the egress-validated redirect policy.
//
// NOTE (deliberate policy, owner decision 2026-12-26 for GH #157): the egress
// policy intentionally ALLOWS private/RFC1918/ULA destinations for
// user-supplied import URLs — self-hosted KrakenHashes instances routinely
// pull wordlists/rules from internal mirrors (LAN Nexus/file servers,
// self-hosted Git). Only loopback, link-local (including the cloud metadata
// endpoint 169.254.169.254), unspecified, and multicast addresses are
// blocked, via egress.ValidateOutboundURL and egress.SecureClient on every
// redirect hop. Do not "harden" this by rejecting private ranges; that would
// break the intended self-hosted use case.
// importClient is the one egress-protected HTTP client shared by every import.
// Building it once keeps a single connection pool; SecureClient installs the
// egress redirect policy and a validated-address-pinning dialer (DNS-rebinding
// defense). Its transport disables transparent response decompression so
// imports store the exact bytes the origin served (a .gz URL stays gzip on
// disk, a user-supplied checksum matches the served file, and the size cap
// counts real transferred bytes). The per-request time limit is enforced via
// the request context, so the client timeout is a generous backstop only.
var importClient = egress.SecureClient(&http.Client{
	Timeout: ImportTimeout,
	Transport: func() *http.Transport {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.DisableCompression = true
		return tr
	}(),
})

// FetchToTempFile downloads rawURL into a temp file and returns its details.
// Every hop (initial URL and each redirect) is validated by the egress
// policy. Size is enforced while streaming — Content-Length is only trusted
// for an early-out, never as the authority. A non-nil checksum expectation
// in opts is verified after the transfer and fails closed.
func FetchToTempFile(ctx context.Context, rawURL string, opts FetchOptions) (*FetchResult, error) {
	maxBytes := opts.MaxBytes
	if maxBytes == 0 {
		maxBytes = MaxImportBytes // 0 = unlimited (default, matches upload)
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = ImportTimeout
	}

	if err := egress.ValidateOutboundURL(rawURL); err != nil {
		return nil, fmt.Errorf("URL rejected by egress policy: %w", err)
	}

	// Reject URLs with embedded credentials (user:pass@host): on plain http they
	// would be transmitted in cleartext (CWE-319) and they end up in logs. The
	// egress policy validates the destination host, not userinfo.
	if parsed, perr := url.Parse(rawURL); perr == nil && parsed.User != nil {
		return nil, fmt.Errorf("import URL must not contain embedded credentials")
	}

	dlCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		// The construction error embeds the raw URL; report only the redacted form.
		return nil, fmt.Errorf("invalid import URL %s", RedactURL(rawURL))
	}
	// Identify ourselves; some hosts 403 default Go user agents.
	req.Header.Set("User-Agent", "KrakenHashes-Importer/1.0")

	resp, err := importClient.Do(req)
	if err != nil {
		// A transport error is a *url.Error carrying the full URL (query tokens /
		// credentials); report only the redacted URL plus the underlying cause.
		// Redirect-policy rejections keep their "... rejected by egress policy"
		// message, which is host-only.
		return nil, redactedTransportError(rawURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, &statusError{Code: resp.StatusCode, Body: string(body)}
	}

	// Early-out when the server declares an oversized transfer up front and a
	// cap is configured. Content-Length remains untrusted for correctness:
	// the authoritative cap is enforced per-chunk below.
	if maxBytes > 0 && resp.ContentLength > maxBytes {
		return nil, fmt.Errorf("%w (Content-Length %d > limit %d)", ErrTooLarge, resp.ContentLength, maxBytes)
	}

	tmp, err := os.CreateTemp("", "kh_import_*.part")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpPath)
	}

	md5Hasher := md5.New()
	shaHasher := sha256.New()
	// A response without Content-Length reports -1; the status API contract
	// uses 0 for "unknown total", and the import runners only substitute the
	// downloaded size when the total is 0. Normalize here so unknown-length
	// downloads still reach 100% instead of stalling at a negative total.
	totalBytes := resp.ContentLength
	if totalBytes < 0 {
		totalBytes = 0
	}
	counting := &progressWriter{
		total:      totalBytes,
		onProgress: opts.OnProgress,
	}

	// Single pass: temp file + digests + byte accounting. Abort as soon as
	// the running size passes the cap so a lying/absent Content-Length cannot
	// exhaust disk.
	var copied int64
	if copied, err = copyWithLimit(io.MultiWriter(tmp, md5Hasher, shaHasher, counting), resp.Body, maxBytes); err != nil {
		cleanup()
		return nil, err
	}
	if copied == 0 {
		cleanup()
		return nil, ErrEmptyBody
	}

	result := &FetchResult{
		TempPath:      tmpPath,
		Size:          copied,
		MD5:           hex.EncodeToString(md5Hasher.Sum(nil)),
		SHA256:        hex.EncodeToString(shaHasher.Sum(nil)),
		FinalURL:      resp.Request.URL.String(),
		ContentType:   resp.Header.Get("Content-Type"),
		SuggestedName: contentDispositionFilename(resp.Header.Get("Content-Disposition")),
	}

	// Fail closed on checksum mismatch: remove the download before returning.
	if err := verifyChecksum(result, opts); err != nil {
		cleanup()
		return nil, err
	}

	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return nil, fmt.Errorf("failed to finalize temp file: %w", err)
	}

	return result, nil
}

// copyWithLimit copies r into w, aborting with ErrTooLarge once more than
// maxBytes bytes have flowed. maxBytes <= 0 means unlimited.
func copyWithLimit(w io.Writer, r io.Reader, maxBytes int64) (int64, error) {
	if maxBytes <= 0 {
		return io.Copy(w, r)
	}
	var copied int64
	buf := make([]byte, 32*1024)
	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			if copied+int64(n) > maxBytes {
				return copied, fmt.Errorf("%w (limit %d)", ErrTooLarge, maxBytes)
			}
			if _, werr := w.Write(buf[:n]); werr != nil {
				return copied, werr
			}
			copied += int64(n)
		}
		if rerr == io.EOF {
			return copied, nil
		}
		if rerr != nil {
			return copied, rerr
		}
	}
}

// progressWriter forwards running byte totals to the optional callback.
type progressWriter struct {
	written    int64
	total      int64 // Content-Length, 0 = unknown
	onProgress func(downloaded, total int64)
}

func (p *progressWriter) Write(b []byte) (int, error) {
	n := len(b)
	p.written += int64(n)
	if p.onProgress != nil {
		p.onProgress(p.written, p.total)
	}
	return n, nil
}

// verifyChecksum validates user-supplied expectations against the finished
// download. Expectations are normalized to lowercase hex before comparison;
// malformed values are rejected rather than silently passing.
func verifyChecksum(res *FetchResult, opts FetchOptions) error {
	wantMD5 := strings.ToLower(strings.TrimSpace(opts.ExpectedMD5))
	if wantMD5 != "" {
		if !isHexHash(wantMD5, md5.Size) {
			return fmt.Errorf("expected_md5 is not a valid MD5 hash")
		}
		if wantMD5 != res.MD5 {
			return fmt.Errorf("%w: expected md5 %s, got %s", ErrChecksumMismatch, wantMD5, res.MD5)
		}
	}

	wantSHA := strings.ToLower(strings.TrimSpace(opts.ExpectedSHA256))
	if wantSHA != "" {
		if !isHexHash(wantSHA, sha256.Size) {
			return fmt.Errorf("expected_sha256 is not a valid SHA-256 hash")
		}
		if wantSHA != res.SHA256 {
			return fmt.Errorf("%w: expected sha256 %s, got %s", ErrChecksumMismatch, wantSHA, res.SHA256)
		}
	}
	return nil
}

// isHexHash reports whether s is exactly hexLen lowercase hex characters.
func isHexHash(s string, byteLen int) bool {
	if len(s) != byteLen*2 {
		return false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
