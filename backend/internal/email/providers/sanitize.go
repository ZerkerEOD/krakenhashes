package providers

import "strings"

// stripHeaderCRLF removes CR and LF characters from a value that will be
// interpolated into an RFC 5322 header line. A value containing a newline
// would otherwise smuggle in additional headers (email header injection:
// Bcc, extra recipients, or a spoofed body boundary). Values rendered into
// the message BODY are unaffected by this helper -- only header lines use it.
func stripHeaderCRLF(s string) string {
	if !strings.ContainsAny(s, "\r\n") {
		return s
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", "")
}
