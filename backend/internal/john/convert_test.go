package john

import (
	"strings"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
)

func TestCiphertextVerbatim(t *testing.T) {
	cases := []struct {
		name string
		kind string
		row  HashRow
		want string
	}{
		{
			name: "explicit verbatim returns hash_value unchanged",
			kind: models.JohnInputKindVerbatim,
			row:  HashRow{HashValue: "5f4dcc3b5aa765d61d8327deb882cf99"},
			want: "5f4dcc3b5aa765d61d8327deb882cf99",
		},
		{
			name: "empty kind defaults to verbatim",
			kind: "",
			row:  HashRow{HashValue: "8846f7eaee8fb117ad06bdd830b7586c"},
			want: "8846f7eaee8fb117ad06bdd830b7586c",
		},
		{
			name: "verbatim ignores the multi-field columns",
			kind: models.JohnInputKindVerbatim,
			row: HashRow{
				HashValue:    "$6$salt$hash",
				OriginalHash: "DOMAIN\\user:$6$salt$hash",
				Username:     "user",
				Domain:       "DOMAIN",
			},
			want: "$6$salt$hash",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Ciphertext(c.kind, c.row)
			if err != nil {
				t.Fatalf("Ciphertext(%q) unexpected error: %v", c.kind, err)
			}
			if got != c.want {
				t.Fatalf("Ciphertext(%q)=%q want %q", c.kind, got, c.want)
			}
		})
	}
}

func TestCiphertextNotImplementedKinds(t *testing.T) {
	// netntlm is implemented now (see convert_netntlm_test.go); the salted and
	// pwdump kinds remain recognized-but-unimplemented and must fail loudly.
	for _, kind := range []string{InputKindHashSalt, InputKindPwdump} {
		t.Run(kind, func(t *testing.T) {
			_, err := Ciphertext(kind, HashRow{HashValue: "whatever"})
			if err == nil {
				t.Fatalf("Ciphertext(%q) expected a not-implemented error, got nil", kind)
			}
			// The message names the kind and the follow-up phase so a mis-seeded
			// hash type fails loudly and traceably rather than emitting a wrong line.
			if !strings.Contains(err.Error(), kind) || !strings.Contains(err.Error(), "not implemented") {
				t.Fatalf("Ciphertext(%q) error = %q, want it to mention the kind and \"not implemented\"", kind, err)
			}
		})
	}
}

func TestCiphertextUnknownKind(t *testing.T) {
	_, err := Ciphertext("totally-made-up", HashRow{HashValue: "x"})
	if err == nil {
		t.Fatalf("Ciphertext with an unknown kind expected an error, got nil")
	}
	if !strings.Contains(err.Error(), "unknown john input kind") {
		t.Fatalf("unexpected error for unknown kind: %v", err)
	}
}

func TestInputKindImplemented(t *testing.T) {
	cases := []struct {
		kind string
		want bool
	}{
		{models.JohnInputKindVerbatim, true},
		{"", true}, // empty defaults to verbatim
		{InputKindNetNTLM, true},
		{InputKindHashSalt, false},
		{InputKindPwdump, false},
		{"unknown", false},
	}
	for _, c := range cases {
		t.Run(c.kind, func(t *testing.T) {
			if got := InputKindImplemented(c.kind); got != c.want {
				t.Fatalf("InputKindImplemented(%q)=%v want %v", c.kind, got, c.want)
			}
		})
	}
}
