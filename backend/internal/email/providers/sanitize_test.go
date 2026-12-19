package providers

import (
	"strings"
	"testing"
)

func TestStripHeaderCRLF(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"plain subject", "plain subject"},
		{"", ""},
		{"line one\r\nBcc: victim@example.com", "line oneBcc: victim@example.com"},
		{"line one\nX-Injected: yes", "line oneX-Injected: yes"},
		{"trailing cr\r", "trailing cr"},
	}
	for _, tc := range cases {
		if got := stripHeaderCRLF(tc.in); got != tc.want {
			t.Errorf("stripHeaderCRLF(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// A subject carrying CRLF must not be able to add headers to the rendered
// RFC 5322 message.
func TestSMTPBuildMessage_SubjectCannotInjectHeaders(t *testing.T) {
	p := &smtpProvider{
		config: SMTPConfig{
			Host:       "smtp.example.com",
			Port:       587,
			FromEmail:  "noreply@example.com",
			FromName:   "KrakenHashes",
			Encryption: "starttls",
		},
	}

	msg := p.buildMessage(
		"KrakenHashes <noreply@example.com>",
		[]string{"user@example.com"},
		"Password reset\r\nBcc: victim@example.com",
		"body",
		"<p>body</p>",
	)

	s := string(msg)
	if idx := strings.Index(s, "Subject: "); idx >= 0 {
		line := s[idx:]
		if end := strings.Index(line, "\r\n"); end >= 0 {
			line = line[:end]
		}
		// The property under test: the Subject value occupies exactly one
		// header line -- no CR/LF survived, so no header could be injected.
		if strings.ContainsAny(line, "\r\n") {
			t.Errorf("subject line contains a raw newline: %q", line)
		}
		if !strings.HasPrefix(line, "Subject: Password resetBcc: victim@example.com") {
			t.Errorf("subject was not flattened as expected: %q", line)
		}
	} else {
		t.Fatalf("no Subject header in message:\n%s", s)
	}
	if strings.Contains(s, "\r\nBcc: victim@example.com\r\n") {
		t.Errorf("Bcc header was injected into the message:\n%s", s)
	}
}
