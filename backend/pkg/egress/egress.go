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
	"fmt"
	"net"
	"net/http"
	"net/url"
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

// SecureClient returns a client whose redirects are re-validated against the
// egress policy, so a permitted initial URL cannot bounce a request into
// loopback or link-local space. The returned client shares the timeout and
// transport of the one passed in.
func SecureClient(client *http.Client) *http.Client {
	if client == nil {
		client = &http.Client{}
	}
	clone := *client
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
