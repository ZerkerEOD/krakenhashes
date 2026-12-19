package egress

import "testing"

func TestValidateOutboundURL_Accepts(t *testing.T) {
	// example.com resolves publicly in any networked environment; the IP
	// literals below are policy decisions and need no DNS.
	cases := []string{
		"https://example.com/webhook",
		"http://example.com:8080/path",
		"https://93.184.216.34/hook", // public IPv4 literal
		"https://[2606:2800:220:1:248:1893:25c8:1946]/", // public IPv6 literal
	}
	for _, raw := range cases {
		if err := ValidateOutboundURL(raw); err != nil {
			t.Errorf("ValidateOutboundURL(%q) = %v, want nil", raw, err)
		}
	}
}

func TestValidateOutboundURL_Rejects(t *testing.T) {
	cases := []string{
		"ftp://example.com/file",                               // scheme
		"file:///etc/passwd",                                   // scheme
		"/relative/only",                                       // no scheme/host
		"http://127.0.0.1:8080/admin",                          // loopback
		"http://[::1]/admin",                                   // IPv6 loopback
		"http://169.254.169.254/latest/meta-data/",             // cloud metadata
		"http://0.0.0.0/admin",                                 // unspecified
		"http://224.0.0.1/mcast",                               // multicast
		"https://localhost/admin",                              // resolves to loopback
		"http://[::ffff:127.0.0.1]/admin",                      // IPv4-mapped loopback
		"http://256.256.256.256/",                              // unresolvable garbage
	}
	for _, raw := range cases {
		if err := ValidateOutboundURL(raw); err == nil {
			t.Errorf("ValidateOutboundURL(%q) = nil, want rejection", raw)
		}
	}
}
