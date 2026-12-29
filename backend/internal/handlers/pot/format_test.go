package pot

import (
	"bufio"
	"bytes"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
)

// strptr is a tiny helper for the optional string fields on models.Hash.
func strptr(s string) *string { return &s }

// renderFormat runs a per-row formatter over a slice of hashes through a buffered
// writer (exactly as streamDownload does) and returns the resulting bytes.
func renderFormat(t *testing.T, format func(*bufio.Writer, *models.Hash), hashes []*models.Hash) string {
	t.Helper()
	var buf bytes.Buffer
	bw := bufio.NewWriterSize(&buf, 256*1024)
	for _, h := range hashes {
		format(bw, h)
	}
	if err := bw.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	return buf.String()
}

// TestFormatters_ByteForByte locks the download formatters to the exact output the
// pre-streaming write*Format helpers produced for every format, including the
// documented edge cases (original-hash fallback, hash_type 1000, username/domain
// skips, and potfile $HEX[] encoding). Any drift here changes download bytes.
func TestFormatters_ByteForByte(t *testing.T) {
	// A representative row set reused across formats.
	rows := []*models.Hash{
		// Plain hash, no original_hash, no username/domain.
		{HashValue: "hashA", OriginalHash: "", HashTypeID: 0, Password: strptr("pwA")},
		// original_hash present -> display uses original_hash.
		{HashValue: "hashB", OriginalHash: "origB", HashTypeID: 0, Username: strptr("alice"), Password: strptr("pwB")},
		// hash_type 1000 with original_hash.
		{HashValue: "hashC", OriginalHash: "origC", HashTypeID: 1000, Username: strptr("bob"), Domain: strptr("CORP"), Password: strptr("pwC")},
		// username present but empty string -> skipped by user/domain formats.
		{HashValue: "hashD", OriginalHash: "", HashTypeID: 0, Username: strptr(""), Password: strptr("pwD")},
		// username nil -> skipped by user/domain formats.
		{HashValue: "hashE", OriginalHash: "", HashTypeID: 0, Password: strptr("pwE")},
		// username set, domain empty -> bare user in domain formats.
		{HashValue: "hashF", OriginalHash: "", HashTypeID: 0, Username: strptr("carol"), Domain: strptr(""), Password: strptr("pwF")},
	}

	t.Run("hash-pass", func(t *testing.T) {
		want := "hashA:pwA\norigB:pwB\norigC:pwC\nhashD:pwD\nhashE:pwE\nhashF:pwF\n"
		if got := renderFormat(t, formatHashPass, rows); got != want {
			t.Fatalf("hash-pass mismatch:\n got=%q\nwant=%q", got, want)
		}
	})

	t.Run("user-pass", func(t *testing.T) {
		want := "alice:pwB\nbob:pwC\ncarol:pwF\n"
		if got := renderFormat(t, formatUserPass, rows); got != want {
			t.Fatalf("user-pass mismatch:\n got=%q\nwant=%q", got, want)
		}
	})

	t.Run("user", func(t *testing.T) {
		want := "alice\nbob\ncarol\n"
		if got := renderFormat(t, formatUser, rows); got != want {
			t.Fatalf("user mismatch:\n got=%q\nwant=%q", got, want)
		}
	})

	t.Run("pass", func(t *testing.T) {
		want := "pwA\npwB\npwC\npwD\npwE\npwF\n"
		if got := renderFormat(t, formatPass, rows); got != want {
			t.Fatalf("pass mismatch:\n got=%q\nwant=%q", got, want)
		}
	})

	t.Run("domain-user", func(t *testing.T) {
		// hashB alice (no domain) -> "alice"; hashC bob\CORP -> "CORP\bob"; carol empty domain -> "carol".
		want := "alice\nCORP\\bob\ncarol\n"
		if got := renderFormat(t, formatDomainUser, rows); got != want {
			t.Fatalf("domain-user mismatch:\n got=%q\nwant=%q", got, want)
		}
	})

	t.Run("domain-user-pass", func(t *testing.T) {
		want := "alice:pwB\nCORP\\bob:pwC\ncarol:pwF\n"
		if got := renderFormat(t, formatDomainUserPass, rows); got != want {
			t.Fatalf("domain-user-pass mismatch:\n got=%q\nwant=%q", got, want)
		}
	})

	t.Run("potfile plain and hex", func(t *testing.T) {
		potRows := []*models.Hash{
			{HashValue: "hashA", Password: strptr("plain")},
			{HashValue: "hashB", Password: strptr("has:colon")},   // colon -> hex
			{HashValue: "hashC", Password: nil},                   // nil -> empty
			{HashValue: "hashD", Password: strptr("line\nbreak")}, // newline -> hex
		}
		// "has:colon" = 6861733a636f6c6f6e ; "line\nbreak" = 6c696e650a627265616b
		want := "hashA:plain\n" +
			"hashB:$HEX[6861733a636f6c6f6e]\n" +
			"hashC:\n" +
			"hashD:$HEX[6c696e650a627265616b]\n"
		if got := renderFormat(t, formatPotfile, potRows); got != want {
			t.Fatalf("potfile mismatch:\n got=%q\nwant=%q", got, want)
		}
	})
}
