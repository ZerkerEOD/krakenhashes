package john

import (
	"fmt"
	"strings"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
)

// This file turns a stored hash row into the ciphertext John reads on the RIGHT
// of a "<tag>:<ciphertext>" input line. It is keyed on hash_types.john_input_kind
// so a hash type declares, per row, how its stored value maps onto John input.
//
// The default kind is "verbatim" (models.JohnInputKindVerbatim): John's
// ciphertext IS the stored hash_value, unchanged. That covers raw-md5, NT,
// sha512crypt, and the large majority of single-field John-only types whose
// stored value is already a valid John ciphertext.
//
// The John input stream (StreamUncrackedHashesForJohn) always writes
// "<tag>:<ciphertext>" where tag = hashes.id (a UUID). John's loader treats the
// first colon-field as the LOGIN, so every converter MUST emit a ciphertext that
// still loads once that tag login is prepended. For single-token (colon-free)
// John ciphertexts that is automatic. For the multi-field network-auth formats
// the layout matters and is handled explicitly below (see netntlmConverter).
//
// Implemented kinds:
//
//   - verbatim  — ciphertext is hash_value unchanged.
//   - netntlm   — NetNTLMv1 (John "netntlm") and NetNTLMv2 (John "netntlmv2"),
//     reshaped from the stored hashcat-format line. See netntlmConverter.
//
// Recognized-but-UNIMPLEMENTED kinds (fail loudly; see the stubs below):
//
//   - hash_salt — no John-only hash type is mapped to it yet, and the hashes
//     table stores no separate salt column, so there is no verifiable source
//     representation to reassemble a hash/salt John ciphertext from.
//   - pwdump    — no John-only hash type is mapped to it yet, and the hashes
//     table stores no separate RID/LM fields, so a user:rid:LM:NT::: dump line
//     cannot be faithfully reconstructed.
//
// A hash type that declares an unimplemented kind fails LOUDLY at John
// input-build time (Ciphertext returns an error, which aborts the input stream)
// rather than silently emit a wrong line that John would reject or — worse —
// load against the wrong account.
const (
	// InputKindNetNTLM assembles NetNTLMv1/v2 John ciphertext from the stored
	// hashcat-format line.
	InputKindNetNTLM = "netntlm"
	// InputKindHashSalt would assemble a hash$salt John ciphertext (NOT YET
	// IMPLEMENTED — no mapped type and no separate salt storage).
	InputKindHashSalt = "hash_salt"
	// InputKindPwdump would assemble a pwdump-style John line (NOT YET
	// IMPLEMENTED — no mapped type and no separate RID/LM storage).
	InputKindPwdump = "pwdump"
)

// John single-token format tags for the NetNTLM family. Both are colon-free, so
// a "<tag>:<token>" input line loads with the tag as the (ignored) login.
const (
	netntlmV2Tag = "$NETNTLMv2$"
	netntlmV1Tag = "$NETNTLM$"
)

// HashRow carries the stored fields a converter may need to build John input.
// HashValue is always set; OriginalHash/Username/Domain are populated by the
// John input stream from the hashes table and may be empty for a given row or
// kind (the verbatim converter uses only HashValue).
type HashRow struct {
	HashValue    string
	OriginalHash string
	Username     string
	Domain       string
}

// Converter turns a stored hash row into the John ciphertext (everything AFTER
// the "<tag>:" in a John input line). It returns an error — never a
// best-effort or wrong line — when it cannot build valid John input, so a
// mis-seeded or not-yet-supported hash type fails at build time.
type Converter func(HashRow) (string, error)

// verbatimConverter is the default converter: the John ciphertext is the stored
// hash_value, unchanged.
func verbatimConverter(row HashRow) (string, error) {
	return row.HashValue, nil
}

// netntlmConverter reshapes the stored hashcat-format NetNTLM line into the John
// ciphertext for the NetNTLMv1 ("netntlm") or NetNTLMv2 ("netntlmv2") format.
//
// KrakenHashes stores NetNTLM hashes verbatim (no needs_processing rule), so
// hash_value holds the full hashcat line:
//
//	5600/27100 (v2): user::domain:serverChallenge:NTProofStr:blob
//	5500/27000 (v1): user::domain:LMresponse:NTresponse:serverChallenge
//
// The username/domain columns are NOT used: the domain column is lowercased by
// hashutils.NormalizeDomain at import, but NetNTLMv2's identity needs the domain
// in its ORIGINAL case (it is part of the HMAC), so both are parsed back out of
// hash_value here.
//
// Output shapes (both verified to load AND crack in real John jumbo, with
// "john --show" yielding "<tag>:<plaintext>"):
//
//	v2 -> "$NETNTLMv2$<IDENTITY>$<serverChallenge>$<NTProofStr>$<blob>"
//	      where IDENTITY = upper(username) + domain, exactly matching John's own
//	      prepare() (NETNTLMv2_fmt_plug.c). This single token is colon-free, so
//	      "<tag>:$NETNTLMv2$..." loads with the tag as login.
//	v1 -> "::<LMresponse>:<NTresponse>:<serverChallenge>"
//	      i.e. the L0phtCrack ":::lm:nt:challenge" tail, so the streamed line
//	      "<tag>:::<lm>:<nt>:<challenge>" is a native John netntlm line whose
//	      login is the tag. John derives ESS vs non-ESS from the LM field, so one
//	      shape covers both. NetNTLMv1 does not bind username/domain into the
//	      hash, so dropping them is correct.
func netntlmConverter(row HashRow) (string, error) {
	hv := strings.TrimSpace(row.HashValue)
	if hv == "" {
		return "", fmt.Errorf("netntlm: empty hash_value")
	}

	// Already a John single-token form (e.g. re-imported from John output)?
	// These are colon-free and load as-is under a tag login — pass through.
	if strings.HasPrefix(hv, netntlmV2Tag) || strings.HasPrefix(hv, netntlmV1Tag) {
		return hv, nil
	}

	// Canonical hashcat NetNTLM lines have exactly six colon-fields with an empty
	// field 1 (the "::" after the username): user : "" : domain : f3 : f4 : f5.
	parts := strings.Split(hv, ":")
	if len(parts) != 6 || parts[1] != "" {
		return "", fmt.Errorf("netntlm: unrecognized NetNTLM line %q: expected the hashcat "+
			"six-field \"user::domain:...\" form", hv)
	}
	user, domain := parts[0], parts[2]
	f3, f4, f5 := parts[3], parts[4], parts[5]

	switch {
	// NetNTLMv2 (hashcat 5600/27100): serverChallenge(16) : NTProofStr(32) : blob(hex, >=28).
	case isHexLen(f3, 16) && isHexLen(f4, 32) && isHexBlob(f5, 28):
		identity, err := netntlmV2Identity(user, domain)
		if err != nil {
			return "", err
		}
		return netntlmV2Tag + identity + "$" + f3 + "$" + f4 + "$" + f5, nil

	// NetNTLMv1 (hashcat 5500/27000): LMresponse(48) : NTresponse(48) : serverChallenge(16).
	case isHexLen(f3, 48) && isHexLen(f4, 48) && isHexLen(f5, 16):
		return "::" + f3 + ":" + f4 + ":" + f5, nil

	default:
		return "", fmt.Errorf("netntlm: unrecognized NetNTLM field layout in %q: neither v2 "+
			"(16/32/hex) nor v1 (48/48/16) hex field lengths matched", hv)
	}
}

// netntlmV2Identity builds the NetNTLMv2 identity exactly as John's
// NETNTLMv2_fmt_plug.c prepare() does: the username is upper-cased and the
// domain is appended in its original case (it participates in the HMAC). A
// DOMAIN\USER username is split so only the user part is upper-cased.
//
// The resulting identity becomes the first "$"-separated token of the
// $NETNTLMv2$ ciphertext, so it must not itself contain a '$' (John's valid()
// scans the identity up to the first '$'). Machine-account usernames end in
// '$', which cannot be represented in this single-token form, so that case
// fails loudly rather than emit a line John silently refuses to load.
//
// Upper-casing uses Go's Unicode upper, which matches John's default-encoding
// enc_strupper for ASCII identities (the normal case for AD usernames/domains).
func netntlmV2Identity(user, domain string) (string, error) {
	var identity string
	if i := strings.IndexByte(user, '\\'); i >= 0 {
		// DOMAIN\USER in the username field: upper(USER) + DOMAIN(before '\').
		identity = strings.ToUpper(user[i+1:]) + user[:i]
	} else {
		identity = strings.ToUpper(user) + domain
	}
	if strings.ContainsRune(identity, '$') {
		return "", fmt.Errorf("netntlm: NetNTLMv2 username/domain %q contains '$' (machine "+
			"account); John's $NETNTLMv2$ single-token form cannot represent it", identity)
	}
	return identity, nil
}

// hashSaltNotImplemented is the loud stub for the hash_salt input kind. It is
// recognized but deliberately unimplemented: there is no verifiable source
// representation to build from today (see the package note above).
func hashSaltNotImplemented(HashRow) (string, error) {
	return "", fmt.Errorf("john input kind %q not implemented: no John-only hash type is mapped "+
		"to it, and the hashes table stores no separate salt column (salted types keep their whole "+
		"hashcat representation in hash_value), so the hash/salt split, ordering, separator and target "+
		"John format cannot be determined from a HashRow alone", InputKindHashSalt)
}

// pwdumpNotImplemented is the loud stub for the pwdump input kind. It is
// recognized but deliberately unimplemented: there is no verifiable source
// representation to build from today (see the package note above).
func pwdumpNotImplemented(HashRow) (string, error) {
	return "", fmt.Errorf("john input kind %q not implemented: no John-only hash type is mapped "+
		"to it, and the hashes table stores no separate RID/LM fields needed to rebuild a "+
		"\"user:rid:LM:NT:::\" dump line (a bare NT hash is already served correctly by the verbatim "+
		"kind)", InputKindPwdump)
}

// converters maps a john_input_kind to its converter. An empty kind is treated
// as verbatim (the hash_types.john_input_kind column default); unknown kinds are
// rejected by Ciphertext.
var converters = map[string]Converter{
	models.JohnInputKindVerbatim: verbatimConverter,
	InputKindNetNTLM:             netntlmConverter,
	InputKindHashSalt:            hashSaltNotImplemented,
	InputKindPwdump:              pwdumpNotImplemented,
}

// normalizeKind maps an empty kind to the verbatim default.
func normalizeKind(kind string) string {
	if kind == "" {
		return models.JohnInputKindVerbatim
	}
	return kind
}

// Ciphertext returns the John ciphertext for a hash row under the given
// john_input_kind. An empty kind means verbatim. A recognized-but-unimplemented
// kind returns a clear error; an unknown kind is rejected outright.
func Ciphertext(kind string, row HashRow) (string, error) {
	conv, ok := converters[normalizeKind(kind)]
	if !ok {
		return "", fmt.Errorf("unknown john input kind %q", kind)
	}
	return conv(row)
}

// InputKindImplemented reports whether kind has a working converter today
// (verbatim and netntlm; an empty kind means verbatim). Recognized-but-
// unimplemented kinds (hash_salt, pwdump) and unknown kinds return false,
// letting a caller refuse to materialize a John input file before any bytes are
// streamed.
func InputKindImplemented(kind string) bool {
	switch normalizeKind(kind) {
	case models.JohnInputKindVerbatim, InputKindNetNTLM:
		return true
	default:
		return false
	}
}

// isHex reports whether s is non-empty and consists only of hex digits.
func isHex(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// isHexLen reports whether s is exactly n hex digits.
func isHexLen(s string, n int) bool {
	return len(s) == n && isHex(s)
}

// isHexBlob reports whether s is hex, has an even length (whole bytes) and is at
// least minLen digits long — the shape of a NetNTLMv2 client-challenge blob.
func isHexBlob(s string, minLen int) bool {
	return len(s) >= minLen && len(s)%2 == 0 && isHex(s)
}
