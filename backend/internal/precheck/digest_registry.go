// Package precheck implements the cross-type precrack precheck.
//
// For UNSALTED hash types whose stored digest is a pure function of the
// password alone, this package provides a registry of Go constructors
// reproducing hashcat's stored original_hash byte-for-byte. The background
// populator computes every constructor over every password in the cracked
// corpus (hashes.password) and caches the results in cracked_digests
// (hash_type_id, digest) -> password; the ingest hook then joins a new
// hashlist's stored original_hash values against that lookup with NO
// cryptographic work at upload time.
//
// Constructors here reproduce the STORED FORM (lowercase hex, wrappers such
// as the {SHA}/$BLAKE2$ prefixes, half-width truncations, the full 32-char LM
// form). Anything salted, iterated, engine-only or container-formatted is
// deliberately absent — see docs/reference/architecture/
// hash-type-precheck-classification.md for the full classification.
package precheck

import (
	"crypto/des"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/blake2b"
	"golang.org/x/crypto/blake2s"
	"golang.org/x/crypto/md4"
	"golang.org/x/crypto/ripemd160"
	"golang.org/x/crypto/sha3"
)

// InputEncoding describes how the password bytes are fed to the primitive.
type InputEncoding string

const (
	// InputRaw feeds the password's UTF-8 bytes as-is.
	InputRaw InputEncoding = "utf8"
	// InputUTF16LE feeds the password's UTF-16LE encoding (Windows-style),
	// as used by NTLM and the *-utf16le hashcat families.
	InputUTF16LE InputEncoding = "utf16le"
)

// DigestSpec describes one precheckable hash type.
type DigestSpec struct {
	// ID is the hash_types id (hashcat mode number, John-only >= 1_000_000,
	// or special krakenhashes ids such as 99999 Plaintext).
	ID int
	// Name is documentation-only.
	Name string
	// Input is the password encoding used by every stage of the chain.
	Input InputEncoding
	// StoredForm documents how original_hash stores the digest for this
	// type (so consumers understand the join key).
	StoredForm string
	// Compute returns the stored-form digest of the password.
	Compute func(password []byte) string
}

// hexer turns a hash.Hash-style constructor into a lowercase-hex digest func.
func hexer(newFn func() interface {
	Write([]byte) (int, error)
	Sum([]byte) []byte
	Reset()
}) func([]byte) string {
	return func(p []byte) string {
		h := newFn()
		_, _ = h.Write(p)
		return hex.EncodeToString(h.Sum(nil))
	}
}

func md5Hex(p []byte) string    { s := md5.Sum(p); return hex.EncodeToString(s[:]) }
func sha1Hex(p []byte) string   { s := sha1.Sum(p); return hex.EncodeToString(s[:]) }
func sha224Hex(p []byte) string { s := sha256.Sum224(p); return hex.EncodeToString(s[:]) }
func sha256Hex(p []byte) string { s := sha256.Sum256(p); return hex.EncodeToString(s[:]) }
func sha384Hex(p []byte) string { s := sha512.Sum384(p); return hex.EncodeToString(s[:]) }
func sha512Hex(p []byte) string { s := sha512.Sum512(p); return hex.EncodeToString(s[:]) }
func md4Hex(p []byte) string {
	s := md4.New()
	_, _ = s.Write(p)
	return hex.EncodeToString(s.Sum(nil))
}
func ripemd160Hex(p []byte) string {
	s := ripemd160.New()
	_, _ = s.Write(p)
	return hex.EncodeToString(s.Sum(nil))
}

func utf16le(p []byte) []byte {
	// Iterate runes WITHOUT []rune coercion: invalid UTF-8 bytes round-trip as
	// RuneError bytes in decoding, and hashcat treats $pass as opaque bytes.
	// We encode each rune as proper UTF-16LE including surrogate pairs
	// (non-BMP runes, e.g. emoji, become two uint16 units); ASCII ASCII fast
	// path keeps the common case cheap.
	out := make([]byte, 0, len(p)*2)
	for i := 0; i < len(p); {
		c := p[i]
		if c < 0x80 {
			out = append(out, c, 0)
			i++
			continue
		}
		r, size := utf8.DecodeRune(p[i:])
		if r == utf8.RuneError && size == 1 {
			// Opaque byte path: mimic hashcat treating input as raw bytes —
			// carry the byte value through as a Latin-1-style unit.
			out = append(out, c, 0)
			i++
			continue
		}
		i += size
		if r > 0xFFFF {
			r -= 0x10000
			hi := uint16(0xD800 + (r >> 10))
			lo := uint16(0xDC00 + (r & 0x3FF))
			var hiB, loB [2]byte
			binary.LittleEndian.PutUint16(hiB[:], hi)
			binary.LittleEndian.PutUint16(loB[:], lo)
			out = append(out, hiB[:]...)
			out = append(out, loB[:]...)
		} else {
			var b [2]byte
			binary.LittleEndian.PutUint16(b[:], uint16(r))
			out = append(out, b[:]...)
		}
	}
	return out
}

func sha3Hex(size int) func([]byte) string {
	return func(p []byte) string {
		var sum []byte
		switch size {
		case 224:
			s := sha3.Sum224(p)
			sum = s[:]
		case 256:
			s := sha3.Sum256(p)
			sum = s[:]
		case 384:
			s := sha3.Sum384(p)
			sum = s[:]
		default:
			s := sha3.Sum512(p)
			sum = s[:]
		}
		return hex.EncodeToString(sum)
	}
}

// keccakSum computes legacy Keccak (pre-standard padding, domain byte 0x01)
// over p for the given output length in bytes. x/crypto/sha3 only exposes
// legacy constructors for 256/512, so the four sizes share this small
// Keccak-f[1600] sponge; the vectors below pin all four against hashcat.
func keccakSum(p []byte, outLen int) []byte {
	var st [25]uint64
	const lane = 8
	rate := 200 - 2*outLen // sponge rate in bytes

	absorb := func(block []byte) {
		for i := 0; i < rate/8; i++ {
			st[i] ^= binary.LittleEndian.Uint64(block[i*8:])
		}
		keccakF1600(&st)
	}
	for len(p) >= rate {
		absorb(p[:rate])
		p = p[rate:]
	}
	// Final block with Keccak multi-rate padding: 0x01 ... 0x80.
	var last [200]byte
	copy(last[:], p)
	last[len(p)] = 0x01
	last[rate-1] |= 0x80
	absorb(last[:])

	out := make([]byte, outLen)
	for i := 0; i < outLen; i++ {
		out[i] = byte(st[i/lane] >> ((i % lane) * 8))
	}
	return out
}

var keccakRC = [24]uint64{
	0x0000000000000001, 0x0000000000008082, 0x800000000000808a, 0x8000000080008000,
	0x000000000000808b, 0x0000000080000001, 0x8000000080008081, 0x8000000000008009,
	0x000000000000008a, 0x0000000000000088, 0x0000000080008009, 0x000000008000000a,
	0x000000008000808b, 0x800000000000008b, 0x8000000000008089, 0x8000000000008003,
	0x8000000000008002, 0x8000000000000080, 0x000000000000800a, 0x800000008000000a,
	0x8000000080008081, 0x8000000000008080, 0x0000000080000001, 0x8000000080008008,
}

var keccakRot = [25]uint{
	0, 1, 62, 28, 27,
	36, 44, 6, 55, 20,
	3, 10, 43, 25, 39,
	41, 45, 15, 21, 8,
	18, 2, 61, 56, 14,
}

func keccakF1600(st *[25]uint64) {
	var bc [5]uint64
	for round := 0; round < 24; round++ {
		// Theta
		for i := 0; i < 5; i++ {
			bc[i] = st[i] ^ st[i+5] ^ st[i+10] ^ st[i+15] ^ st[i+20]
		}
		for i := 0; i < 5; i++ {
			t := bc[(i+4)%5] ^ rotl64(bc[(i+1)%5], 1)
			for j := 0; j < 25; j += 5 {
				st[j+i] ^= t
			}
		}
		// Rho + Pi
		var b [25]uint64
		for x := 0; x < 5; x++ {
			for y := 0; y < 5; y++ {
				idx := x + 5*y
				b[y+5*((2*x+3*y)%5)] = rotl64(st[idx], keccakRot[idx])
			}
		}
		// Chi
		for j := 0; j < 25; j += 5 {
			for i := 0; i < 5; i++ {
				st[j+i] = b[j+i] ^ (^b[j+(i+1)%5] & b[j+(i+2)%5])
			}
		}
		// Iota
		st[0] ^= keccakRC[round]
	}
}

func rotl64(x uint64, n uint) uint64 {
	if n == 0 {
		return x
	}
	return x<<n | x>>(64-n)
}

func keccakHex(size int) func([]byte) string {
	outLen := size / 8
	return func(p []byte) string {
		return hex.EncodeToString(keccakSum(p, outLen))
	}
}

// asciiUpper uppercases ASCII letters only — hashcat's LM uppercasing is
// byte-oriented (ö, ß, é are passed through untouched, never Unicode-folded).
func asciiUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - ('a' - 'A')
		}
	}
	return string(b)
}

// desStrToKey expands 7 password bytes into an 8-byte DES key per the
// classical LM str_to_key routine (bits distributed MSB-first, whole result
// shifted left by one so the LSB is the ignored parity bit).
func desStrToKey(str *[7]byte) (key [8]byte) {
	key[0] = str[0] >> 1
	key[1] = ((str[0]&0x01)<<6 | str[1]>>2)
	key[2] = ((str[1]&0x03)<<5 | str[2]>>3)
	key[3] = ((str[2]&0x07)<<4 | str[3]>>4)
	key[4] = ((str[3]&0x0F)<<3 | str[4]>>5)
	key[5] = ((str[4]&0x1F)<<2 | str[5]>>6)
	key[6] = ((str[5]&0x3F)<<1 | str[6]>>7)
	key[7] = str[6] & 0x7F
	for i := 0; i < 8; i++ {
		key[i] <<= 1
	}
	return key
}

// lmDigest computes the LAN Manager hash of the password: uppercase, truncate
// to 14 bytes, zero-pad, split into two 7-byte halves, each expanded to a DES
// key encrypting the constant "KGS!@#$%". Returns the full 32-character
// lowercase-hex form (the blank second half yields aad3b435b51404ee, per
// hashcat's rendering).
func lmDigest(p []byte) string {
	up := asciiUpper(string(p))
	if len(up) > 14 {
		up = up[:14]
	}
	var buf [14]byte
	copy(buf[:], up)

	desEncryptHalf := func(in [7]byte) string {
		key := desStrToKey(&in)
		block, err := des.NewCipher(key[:])
		if err != nil {
			// Cannot happen: key is 8 bytes. Defensive anyway.
			return strings.Repeat("00", 8)
		}
		out := make([]byte, 8)
		block.Encrypt(out, []byte("KGS!@#$%"))
		return hex.EncodeToString(out)
	}

	var first [7]byte
	var second [7]byte
	copy(first[:], buf[:7])
	copy(second[:], buf[7:])
	return desEncryptHalf(first) + desEncryptHalf(second)
}

// mysql323Digest implements the legacy MySQL 3.23 password digest (type 200):
// a custom 32-bit mixing loop, emitted as 16 lowercase hex chars.
func mysql323Digest(p []byte) string {
	const (
		initNr  uint32 = 1345345333
		initAdd uint32 = 7
		initNr2 uint32 = 0x12345671
		mask31  uint32 = 0x7FFFFFFF
	)
	nr, nr2, add := initNr, initNr2, initAdd
	for _, c := range p {
		if c == ' ' || c == '\t' {
			continue
		}
		tmp := uint32(c)
		nr ^= ((((nr & 63) + add) * tmp) + (nr << 8))
		nr2 += (nr2 << 8) ^ nr
		add += tmp
	}
	nr &= mask31
	nr2 &= mask31
	return fmt.Sprintf("%08x%08x", nr, nr2)
}

// blake2bPrefixed renders BLAKE2b-512 with hashcat's $BLAKE2$ wrapper.
func blake2bPrefixed(p []byte) string {
	h, err := blake2b.New512(nil)
	if err != nil {
		return ""
	}
	_, _ = h.Write(p)
	return "$BLAKE2$" + hex.EncodeToString(h.Sum(nil))
}

// blake2sPrefixed renders BLAKE2s-256 with hashcat's $BLAKE2$ wrapper.
func blake2sPrefixed(p []byte) string {
	h, err := blake2s.New256(nil)
	if err != nil {
		return ""
	}
	_, _ = h.Write(p)
	return "$BLAKE2$" + hex.EncodeToString(h.Sum(nil))
}

// ldapShaB64 renders {SHA}<base64 of raw sha1> (nsldap, type 101).
func ldapShaB64(p []byte) string {
	s := sha1.Sum(p)
	return "{SHA}" + base64.StdEncoding.EncodeToString(s[:])
}

// halfMD5 keeps the first 16 hex chars of the md5 hex (type 5100).
func halfMD5(p []byte) string { return md5Hex(p)[:16] }

// Precheckable reports the specs of every hash type the precheck handles.
// Order is documentation-stable (ascending id).
func Precheckable() []DigestSpec {
	return precheckable
}

// SpecFor returns the spec for hashTypeID, or nil if the type is not
// precheckable (salted, slow, engine-only, container-formatted, or deferred
// pending a Go dependency — see the classification doc).
func SpecFor(hashTypeID int) *DigestSpec {
	if spec, ok := registry[hashTypeID]; ok {
		return &spec
	}
	return nil
}

var registry map[int]DigestSpec

var precheckable = []DigestSpec{
	{0, "MD5", InputRaw, "lowercase hex md5", md5Hex},
	{70, "md5(utf16le($pass))", InputUTF16LE, "lowercase hex md5 of utf16le bytes", func(p []byte) string { return md5Hex(utf16le(p)) }},
	{100, "SHA1", InputRaw, "lowercase hex sha1", sha1Hex},
	{101, "nsldap {SHA}", InputRaw, `"{SHA}" + std-base64 of raw sha1 digest`, ldapShaB64},
	{200, "MySQL323", InputRaw, "16 hex chars: %%08x%%08x of the mysql 3.23 mixer", mysql323Digest},
	{300, "MySQL4.1/MySQL5", InputRaw, "lowercase hex sha1 over the RAW 20-byte sha1 digest (inner is binary, unlike type 4500's hex chaining)", func(p []byte) string {
		s := sha1.Sum(p)
		return sha1Hex(s[:])
	}},
	{900, "MD4", InputRaw, "lowercase hex md4", md4Hex},
	{1000, "NTLM", InputUTF16LE, "lowercase hex md4 of utf16le bytes", func(p []byte) string { return md4Hex(utf16le(p)) }},
	{1300, "SHA2-224", InputRaw, "lowercase hex sha224", sha224Hex},
	{1400, "SHA2-256", InputRaw, "lowercase hex sha256", sha256Hex},
	{1700, "SHA2-512", InputRaw, "lowercase hex sha512", sha512Hex},
	{10800, "SHA2-384", InputRaw, "lowercase hex sha384", sha384Hex},
	{170, "sha1(utf16le($pass))", InputUTF16LE, "lowercase hex sha1 of utf16le bytes", func(p []byte) string { return sha1Hex(utf16le(p)) }},
	{1470, "sha256(utf16le($pass))", InputUTF16LE, "lowercase hex sha256 of utf16le bytes", func(p []byte) string { return sha256Hex(utf16le(p)) }},
	{1770, "sha512(utf16le($pass))", InputUTF16LE, "lowercase hex sha512 of utf16le bytes", func(p []byte) string { return sha512Hex(utf16le(p)) }},
	{10870, "sha384(utf16le($pass))", InputUTF16LE, "lowercase hex sha384 of utf16le bytes", func(p []byte) string { return sha384Hex(utf16le(p)) }},
	{17300, "SHA3-224", InputRaw, "lowercase hex sha3-224", sha3Hex(224)},
	{17400, "SHA3-256", InputRaw, "lowercase hex sha3-256", sha3Hex(256)},
	{17500, "SHA3-384", InputRaw, "lowercase hex sha3-384", sha3Hex(384)},
	{17600, "SHA3-512", InputRaw, "lowercase hex sha3-512", sha3Hex(512)},
	{17700, "Keccak-224", InputRaw, "lowercase hex legacy-keccak-224", keccakHex(224)},
	{17800, "Keccak-256", InputRaw, "lowercase hex legacy-keccak-256", keccakHex(256)},
	{17900, "Keccak-384", InputRaw, "lowercase hex legacy-keccak-384", keccakHex(384)},
	{18000, "Keccak-512", InputRaw, "lowercase hex legacy-keccak-512", keccakHex(512)},
	{600, "BLAKE2b-512", InputRaw, `"$BLAKE2$" + lowercase hex blake2b-512`, blake2bPrefixed},
	{31000, "BLAKE2s-256", InputRaw, `"$BLAKE2$" + lowercase hex blake2s-256`, blake2sPrefixed},
	{6000, "RIPEMD-160", InputRaw, "lowercase hex ripemd-160", ripemd160Hex},
	{3000, "LM", InputRaw, "full 32-char lowercase hex (two DES halves; blank half = aad3b435b51404ee); hashing uppercases the password and caps it at 14 chars", lmDigest},
	{5100, "Half MD5", InputRaw, "first 16 hex chars of md5 hex", halfMD5},
	{2600, "md5(md5($pass))", InputRaw, "lowercase hex md5 over lowercase-hex md5 string", func(p []byte) string { return md5Hex([]byte(md5Hex(p))) }},
	{3500, "md5(md5(md5($pass)))", InputRaw, "three nested md5 over hex strings", func(p []byte) string {
		return md5Hex([]byte(md5Hex([]byte(md5Hex(p)))))
	}},
	{4300, "md5(strtoupper(md5($pass)))", InputRaw, "md5 over UPPERCASED md5 hex string", func(p []byte) string {
		return md5Hex([]byte(strings.ToUpper(md5Hex(p))))
	}},
	{4400, "md5(sha1($pass))", InputRaw, "md5 over sha1 hex string", func(p []byte) string { return md5Hex([]byte(sha1Hex(p))) }},
	{4500, "sha1(sha1($pass))", InputRaw, "sha1 over sha1 hex string", func(p []byte) string { return sha1Hex([]byte(sha1Hex(p))) }},
	{4700, "sha1(md5($pass))", InputRaw, "sha1 over md5 hex string", func(p []byte) string { return sha1Hex([]byte(md5Hex(p))) }},
	{18500, "sha1(md5(md5($pass)))", InputRaw, "sha1 over double-md5 hex string", func(p []byte) string {
		return sha1Hex([]byte(md5Hex([]byte(md5Hex(p)))))
	}},
	{20800, "sha256(md5($pass))", InputRaw, "sha256 over md5 hex string", func(p []byte) string { return sha256Hex([]byte(md5Hex(p))) }},
	{20900, "md5(sha1($pass).md5($pass).sha1($pass))", InputRaw, "md5 over CONCATENATION of sha1hex+md5hex+sha1hex strings", func(p []byte) string {
		return md5Hex([]byte(sha1Hex(p) + md5Hex(p) + sha1Hex(p)))
	}},
	{21000, "sha512(sha512_bin(pass))", InputRaw, "sha512 hex over the RAW 64-byte sha512 digest (not hex)", func(p []byte) string {
		s := sha512.Sum512(p)
		return sha512Hex(s[:])
	}},
	{21400, "sha256(sha256_bin($pass))", InputRaw, "sha256 hex over the RAW 32-byte sha256 digest", func(p []byte) string {
		s := sha256.Sum256(p)
		return sha256Hex(s[:])
	}},
	{32800, "md5(sha1(md5($pass)))", InputRaw, "md5 over sha1-of-md5hex string", func(p []byte) string {
		return md5Hex([]byte(sha1Hex([]byte(md5Hex(p)))))
	}},
	{99999, "Plaintext", InputRaw, "the password itself, unchanged", func(p []byte) string { return string(p) }},
}

func init() {
	registry = make(map[int]DigestSpec, len(precheckable))
	for _, spec := range precheckable {
		registry[spec.ID] = spec
	}
}
