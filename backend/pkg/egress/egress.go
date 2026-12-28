// Package egress enforces the outbound-fetch policy for server-initiated
// requests to admin-configured URLs (notification webhooks, agent binary
// sources).
//
// Policy:
//   - Scheme must be http or https.
//   - The resolved target may not be loopback, link-local (which includes the
//     cloud-metadata endpoint 169.254.169.254), the unspecified address, or
//     multicast -- the classic SSRF hop into services that trust localhost.
//   - Private (RFC 1918 / ULA) ranges are intentionally ALLOWED: KrakenHashes
//     is commonly self-hosted and legitimately targets internal receivers
//     (self-hosted GitLab, LAN webhook consumers). Revisit if these URLs ever
//     become settable by non-admin users.
//
// Hostnames are resolved and every returned address is checked, which also
// blunts trivial DNS-rebinding (a name that answers with a public IP and a
// loopback IP).
package egress

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"
)

// ValidateOutboundURL checks rawURL against the egress policy. The hostname is
// resolved and every resulting address must be permitted.
func ValidateOutboundURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("parse URL: %w", err)
	}
	switch u.Scheme {
	case "http", "https":
		// allowed
	case "":
		return fmt.Errorf("URL has no scheme: %q", rawURL)
	default:
		return fmt.Errorf("scheme %q not allowed (use http or https)", u.Scheme)
	}

	host := u.Hostname() // no port, IPv6 brackets stripped
	if host == "" {
		return fmt.Errorf("URL has no host: %q", rawURL)
	}

	addresses, err := resolveHost(host)
	if err != nil {
		return fmt.Errorf("resolve %q: %w", host, err)
	}
	for _, ip := range addresses {
		if !allowedIP(ip) {
			return fmt.Errorf("host %q resolves to disallowed address %s", host, ip)
		}
	}
	return nil
}

// resolveHost returns every address host resolves to. IP literals are returned
// directly; names go through the resolver.
func resolveHost(host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no addresses found for %q", host)
	}
	return ips, nil
}

// allowedIP reports whether ip may be contacted by server-initiated fetches.
func allowedIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() {
		return false
	}
	return true
}

// SecureClient returns a client that enforces the egress policy on every
// connection it makes:
//   - Redirects are re-validated, so a permitted initial URL cannot bounce a
//     request into loopback or link-local space.
//   - The dialer resolves, validates, and pins the destination address, so a
//     DNS answer that changes between policy validation and the actual
//     connection cannot slip the request onto a disallowed address
//     (DNS-rebinding SSRF, CWE-918).
//
// The returned client keeps the timeout of the one passed in and a pinned clone
// of its transport. Build one SecureClient and reuse it to keep the underlying
// connection pool.
func SecureClient(client *http.Client) *http.Client {
	if client == nil {
		client = &http.Client{}
	}
	clone := *client
	clone.Transport = pinnedTransport(clone.Transport)
	clone.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("stopped after 10 redirects")
		}
		if err := ValidateOutboundURL(req.URL.String()); err != nil {
			return fmt.Errorf("redirect target rejected by egress policy: %w", err)
		}
		return nil
	}
	return &clone
}

// pinnedTransport returns a transport whose DialContext resolves the host,
// rejects the connection if any resolved address is disallowed, and then dials a
// validated address directly. Pinning the dial to an already-checked address
// closes the window between ValidateOutboundURL and the transport's own name
// resolution that a DNS-rebinding attacker could otherwise exploit.
//
// Proxy mode: when an HTTP(S) proxy is configured, the transport hands
// DialContext the PROXY address, not the destination -- pinning there would
// validate the wrong host and would reject a loopback proxy. In that case the
// transport is returned unpinned: the destination is still host-validated by
// ValidateOutboundURL before the request, and the proxy's own routing is
// trusted. Direct (no-proxy) connections get full validated-address pinning.
//
// A nil transport is treated as http.DefaultTransport. A non-*http.Transport
// round tripper is returned unchanged (a custom RoundTripper owns its own
// dialing; we cannot safely rewrite it).
func pinnedTransport(base http.RoundTripper) http.RoundTripper {
	var tr *http.Transport
	switch b := base.(type) {
	case *http.Transport:
		tr = b.Clone()
	case nil:
		tr = http.DefaultTransport.(*http.Transport).Clone()
	default:
		return base
	}

	if proxyConfigured() {
		return tr
	}

	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		addresses, err := resolveHost(host)
		if err != nil {
			return nil, fmt.Errorf("resolve %q: %w", host, err)
		}
		// Reject if ANY resolved address is disallowed (matches
		// ValidateOutboundURL), then connect to a validated address directly.
		for _, ip := range addresses {
			if !allowedIP(ip) {
				return nil, fmt.Errorf("host %q resolves to disallowed address %s", host, ip)
			}
		}

		// Bound each attempt so a single stalled address cannot consume the
		// whole dial budget: this keeps fast fallback between the already
		// validated addresses (e.g. IPv6 then IPv4) without a second,
		// unvalidated hostname lookup.
		perAttempt := dialer.Timeout
		if n := len(addresses); n > 1 {
			if perAttempt /= time.Duration(n); perAttempt < 5*time.Second {
				perAttempt = 5 * time.Second
			}
		}
		var lastErr error
		for _, ip := range addresses {
			attemptCtx, cancel := context.WithTimeout(ctx, perAttempt)
			conn, derr := dialer.DialContext(attemptCtx, network, net.JoinHostPort(ip.String(), port))
			cancel()
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("no address to dial for %q", host)
	}
	return tr
}

// proxyConfigured reports whether an HTTP(S) proxy is selected via the
// environment. When one is, dial pinning is skipped (see pinnedTransport).
func proxyConfigured() bool {
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		if os.Getenv(k) != "" {
			return true
		}
	}
	return false
}
