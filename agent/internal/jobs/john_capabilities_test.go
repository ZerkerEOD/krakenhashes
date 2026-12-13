package jobs

import (
	"reflect"
	"testing"
)

func TestParseJohnVersion(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "build-info version line (primary source)",
			raw:  "Version: 1.9.0-jumbo-1+bleeding-ea6b98c095 2026-11-16 05:20:23 +0100\nBuild: linux-gnu 64-bit x86_64 AVX-512 AC OMP\nSIMD: AVX-512, interleaving: MD4:3 MD5:3\n",
			want: "1.9.0-jumbo-1+bleeding-ea6b98c095",
		},
		{
			name: "jumbo banner",
			raw:  "John the Ripper 1.9.0-jumbo-1 OMP [linux-gnu 64-bit x86_64 AVX2 AC]\nCopyright (c) ...",
			want: "1.9.0-jumbo-1",
		},
		{
			name: "banner with leading blank lines",
			raw:  "\n\nJohn the Ripper 1.9.0-jumbo-1+bleeding\n",
			want: "1.9.0-jumbo-1+bleeding",
		},
		{
			name: "bare version line fallback",
			raw:  "1.9.0-jumbo-1\n",
			want: "1.9.0-jumbo-1",
		},
		{
			name: "no version-like output",
			raw:  "usage: john [OPTIONS]\n",
			want: "",
		},
		{
			name: "empty",
			raw:  "",
			want: "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := parseJohnVersion(c.raw); got != c.want {
				t.Fatalf("parseJohnVersion(%q) = %q, want %q", c.raw, got, c.want)
			}
		})
	}
}

func TestParseJohnFormats(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want []string
	}{
		{
			name: "comma separated",
			raw:  "descrypt, bsdicrypt, md5crypt, bcrypt",
			want: []string{"descrypt", "bsdicrypt", "md5crypt", "bcrypt"},
		},
		{
			name: "line wrapped with mixed separators",
			raw:  "NT, raw-MD5,\nraw-sha1   nt",
			want: []string{"nt", "raw-md5", "raw-sha1"},
		},
		{
			name: "whitespace only",
			raw:  "   \n\t  ",
			want: []string{},
		},
		{
			name: "empty",
			raw:  "",
			want: []string{},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := parseJohnFormats(c.raw)
			if got == nil {
				t.Fatalf("parseJohnFormats returned nil; want non-nil slice")
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("parseJohnFormats(%q) = %v, want %v", c.raw, got, c.want)
			}
		})
	}
}
