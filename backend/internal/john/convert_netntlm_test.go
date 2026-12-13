package john

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- Pure field-assembly unit tests (no John binary required) ---

func TestNetNTLMConverter_Assembly(t *testing.T) {
	const (
		v2Line = "USER1::Domain:1122334455667788:5E4AB1BF243DCA304A00ADEF78DC38DF:" +
			"0101000000000000BB50305495AACA01338BC7B090A62856000000000200120057004F0052004B00470052004F00550050000000000000000000"
		v2Want = "$NETNTLMv2$USER1Domain$1122334455667788$5E4AB1BF243DCA304A00ADEF78DC38DF$" +
			"0101000000000000BB50305495AACA01338BC7B090A62856000000000200120057004F0052004B00470052004F00550050000000000000000000"
	)

	cases := []struct {
		name    string
		row     HashRow
		want    string
		wantErr bool
	}{
		{
			name: "v2 standard user::domain",
			row:  HashRow{HashValue: v2Line},
			want: v2Want,
		},
		{
			name: "v2 lowercases nothing but uppercases username, domain case preserved",
			row: HashRow{HashValue: "user1::MixedDom:1122334455667788:5E4AB1BF243DCA304A00ADEF78DC38DF:" +
				"0101000000000000BB50305495AACA01338BC7B090A62856000000000200120057004F0052004B00470052004F00550050000000000000000000"},
			want: "$NETNTLMv2$USER1MixedDom$1122334455667788$5E4AB1BF243DCA304A00ADEF78DC38DF$" +
				"0101000000000000BB50305495AACA01338BC7B090A62856000000000200120057004F0052004B00470052004F00550050000000000000000000",
		},
		{
			name: "v2 DOMAIN\\user username form: upper(user)+domain-before-backslash",
			row: HashRow{HashValue: "CORP\\admin::IGNORED:1122334455667788:5E4AB1BF243DCA304A00ADEF78DC38DF:" +
				"0101000000000000BB50305495AACA01338BC7B090A62856000000000200120057004F0052004B00470052004F00550050000000000000000000"},
			want: "$NETNTLMv2$ADMINCORP$1122334455667788$5E4AB1BF243DCA304A00ADEF78DC38DF$" +
				"0101000000000000BB50305495AACA01338BC7B090A62856000000000200120057004F0052004B00470052004F00550050000000000000000000",
		},
		{
			name:    "v2 machine account ($ in identity) fails loud",
			row:     HashRow{HashValue: "WKS01$::Domain:1122334455667788:5E4AB1BF243DCA304A00ADEF78DC38DF:0101000000000000BB50305495AACA01338BC7B090A62856000000000200120057004F0052004B00470052004F00550050000000000000000000"},
			wantErr: true,
		},
		{
			name: "v1 ESS: ::lm:nt:challenge tail",
			row:  HashRow{HashValue: "u4-netntlm::kNS:338d08f8e26de93300000000000000000000000000000000:9526fb8c23a90751cdd619b6cea564742e1e4bf33006ba41:cb8086049ec4736c"},
			want: "::338d08f8e26de93300000000000000000000000000000000:9526fb8c23a90751cdd619b6cea564742e1e4bf33006ba41:cb8086049ec4736c",
		},
		{
			name: "v1 non-ESS: ::lm:nt:challenge tail",
			row:  HashRow{HashValue: "USERX::DOMX:ffffffffffffffffffffffffffffffffffffffffffffffff:BFCCAF26128EC95F9999C9792F49434267A1D9B0EF89BFFB:1122334455667788"},
			want: "::ffffffffffffffffffffffffffffffffffffffffffffffff:BFCCAF26128EC95F9999C9792F49434267A1D9B0EF89BFFB:1122334455667788",
		},
		{
			name: "already-tagged v2 passes through",
			row:  HashRow{HashValue: v2Want},
			want: v2Want,
		},
		{
			name: "already-tagged v1 passes through",
			row:  HashRow{HashValue: "$NETNTLM$1122334455667788$BFCCAF26128EC95F9999C9792F49434267A1D9B0EF89BFFB"},
			want: "$NETNTLM$1122334455667788$BFCCAF26128EC95F9999C9792F49434267A1D9B0EF89BFFB",
		},
		{
			name:    "empty hash_value fails",
			row:     HashRow{HashValue: ""},
			wantErr: true,
		},
		{
			name:    "wrong field count fails",
			row:     HashRow{HashValue: "user::domain:deadbeef"},
			wantErr: true,
		},
		{
			name:    "missing :: marker fails",
			row:     HashRow{HashValue: "user:x:domain:1122334455667788:5E4AB1BF243DCA304A00ADEF78DC38DF:0101000000000000BB50305495AACA01338BC7B090A62856000000000200120057004F0052004B00470052004F00550050000000000000000000"},
			wantErr: true,
		},
		{
			name:    "non-hex field lengths match neither v1 nor v2",
			row:     HashRow{HashValue: "user::domain:zz22334455667788:5E4AB1BF243DCA304A00ADEF78DC38DF:0101zz"},
			wantErr: true,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Ciphertext(InputKindNetNTLM, c.row)
			if c.wantErr {
				if err == nil {
					t.Fatalf("expected error, got ciphertext %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != c.want {
				t.Fatalf("ciphertext mismatch:\n got %q\nwant %q", got, c.want)
			}
		})
	}
}

// --- Exec-gated end-to-end tests against a real John binary ---
//
// These prove each converter's output, once streamed as "<tag>:<ciphertext>",
// LOADS in real John and CRACKS the known plaintext, with "john --show"
// yielding "<tag>:<plaintext>" (the shape the backend reverse-maps). Set
// KH_JOHN_TEST_BINARY to a built john (e.g. .../john-repo/run/john) to run them.
func TestNetNTLMConverter_LoadsInRealJohn(t *testing.T) {
	bin := os.Getenv("KH_JOHN_TEST_BINARY")
	if bin == "" {
		t.Skip("set KH_JOHN_TEST_BINARY to a built john binary to run the real-John load/crack tests")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("KH_JOHN_TEST_BINARY %q not usable: %v", bin, err)
	}

	cases := []struct {
		name      string
		format    string
		hashValue string
		plaintext string
	}{
		{
			name:   "netntlmv2",
			format: "netntlmv2",
			hashValue: "USER1::Domain:1122334455667788:5E4AB1BF243DCA304A00ADEF78DC38DF:" +
				"0101000000000000BB50305495AACA01338BC7B090A62856000000000200120057004F0052004B00470052004F00550050000000000000000000",
			plaintext: "password",
		},
		{
			name:      "netntlmv1 ESS",
			format:    "netntlm",
			hashValue: "u4-netntlm::kNS:338d08f8e26de93300000000000000000000000000000000:9526fb8c23a90751cdd619b6cea564742e1e4bf33006ba41:cb8086049ec4736c",
			plaintext: "hashcat",
		},
		{
			name:      "netntlmv1 non-ESS",
			format:    "netntlm",
			hashValue: "USERX::DOMX:ffffffffffffffffffffffffffffffffffffffffffffffff:BFCCAF26128EC95F9999C9792F49434267A1D9B0EF89BFFB:1122334455667788",
			plaintext: "g3rg3g3rg3g3rg3",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// A UUID-shaped, colon-free tag, exactly as the stream emits (hashes.id).
			const tag = "11111111-2222-3333-4444-555555555555"

			ciphertext, err := Ciphertext(InputKindNetNTLM, HashRow{HashValue: c.hashValue})
			if err != nil {
				t.Fatalf("converter error: %v", err)
			}

			dir := t.TempDir()
			inputPath := filepath.Join(dir, "in.john")
			potPath := filepath.Join(dir, "test.pot")
			wlPath := filepath.Join(dir, "wl.txt")

			if err := os.WriteFile(inputPath, []byte(tag+":"+ciphertext+"\n"), 0o600); err != nil {
				t.Fatalf("write input: %v", err)
			}
			if err := os.WriteFile(wlPath, []byte(c.plaintext+"\nwrongword\n"), 0o600); err != nil {
				t.Fatalf("write wordlist: %v", err)
			}

			// 1+2) Crack from a tiny wordlist. The same run reports
			// "Loaded 1 password hash", which guards against the silent
			// "No password hashes loaded" trap. A bounded wordlist run exits on
			// its own (no endless default-mode fallthrough).
			crackOut := runJohn(t, dir, bin, "--format="+c.format, "--wordlist="+wlPath, "--pot="+potPath, inputPath)
			if !strings.Contains(crackOut, "Loaded 1 password hash") {
				t.Fatalf("expected the converted line to load exactly one hash under %s, got:\n%s", c.format, crackOut)
			}

			// 3) --show yields "<tag>:<plaintext>" (the reverse-mappable shape).
			showOut := runJohn(t, dir, bin, "--show", "--format="+c.format, "--pot="+potPath, inputPath)
			want := tag + ":" + c.plaintext
			if !strings.Contains(showOut, want) {
				t.Fatalf("expected --show to contain %q, got:\n%s", want, showOut)
			}
		})
	}
}

// runJohn runs the john binary with a hard timeout and returns combined output.
// A non-zero exit is not fatal on its own: john exits non-zero for benign
// reasons (e.g. max-run-time), and the caller asserts on the output text.
func runJohn(t *testing.T, dir, bin string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	out, _ := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		t.Fatalf("john timed out: args=%v\noutput so far:\n%s", args, out)
	}
	return string(out)
}
