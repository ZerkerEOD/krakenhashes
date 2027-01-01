package precheck

import "testing"

// Vector provenance:
//
//   - The "hashcat" expectations are the hash_type example values seeded by
//     migrations 000016/000060 (hashcat wiki example hashes) — an oracle
//     INDEPENDENT of this code. Mode 3000's example stores only the first
//     16-char half; the full-form expectation is the classic
//     <LM("hashcat")><blank half> rendering, and mode 32800's example comes
//     from 000060.
//   - The "password" expectations were generated once by the registry itself
//     during development and FROZEN here; several (NTLM/LM of "password") are
//     also well-known published digests.
//
// If a constructor and an oracle ever disagree, fix the constructor — never
// the oracle rows.

// seedVectors: hash_type_id -> digest of the password "hashcat" per the DB seeds.
var seedVectors = map[int]string{
	0:     "8743b52063cd84097a65d1633f5c74f5",
	70:    "2303b15bfa48c74a74758135a0df1201",
	100:   "b89eaac7e61417341b710b727768294d0e6a277b",
	101:   "{SHA}uJ6qx+YUFzQbcQtyd2gpTQ5qJ3s=",
	200:   "7196759210defdc0",
	300:   "fcf7c1b8749cf99d88e5f34271d636178fb5d130",
	900:   "afe04867ec7a3845145579a95f72eca7",
	1000:  "b4b9b02e6f09a9bd760f388b67351e2b",
	1300:  "e4fa1555ad877bf0ec455483371867200eee89550a93eff2f95a6198",
	1400:  "127e6fbfe24a750e72930c220a8e138275656b8e5d8f48a98c3c92df2caba935",
	10800: "07371af1ca1fca7c6941d2399f3610f1e392c56c6d73fddffe38f18c430a2817028dae1ef09ac683b62148a2c8757f42",
	170:   "b9798556b741befdbddcbf640d1dd59d19b1e193",
	1470:  "9e9283e633f4a7a42d3abc93701155be8afe5660da24c8758e7d3533e2f2dc82",
	1770:  "79bba09eb9354412d0f2c037c22a777b8bf549ab12d49b77d5b25faa839e4378d8f6fa11aceb6d9413977ae5ad5d011568bad2de4f998d75fd4ce916eda83697",
	10870: "48e61d68e93027fae35d405ed16cd01b6f1ae66267833b4a7aa1759e45bab9bba652da2e4c07c155a3d8cf1d81f3a7e8",
	1700:  "82a9dda829eb7f8ffe9fbe49e45d47d2dad9664fbb7adf72492e3c81ebd3e29134d9bc12212bf83c6840f10e8246b9db54a4859b7ccd0123d86e5872c1e5082f",
	17300: "412ef78534ba6ab0e9b1607d3e9767a25c1ea9d5e83176b4c2817a6c",
	17400: "d60fcf6585da4e17224f58858970f0ed5ab042c3916b76b0b828e62eaf636cbd",
	17500: "983ba28532cc6320d04f20fa485bcedb38bddb666eca5f1e5aa279ff1c6244fe5f83cf4bbf05b95ff378dd2353617221",
	17600: "7c2dc1d743735d4e069f3bda85b1b7e9172033dfdd8cd599ca094ef8570f3930c3f2c0b7afc8d6152ce4eaad6057a2ff22e71934b3a3dd0fb55a7fc84a53144e",
	17700: "e1dfad9bafeae6ef15f5bbb16cf4c26f09f5f1e7870581962fc84636",
	17800: "203f88777f18bb4ee1226627b547808f38d90d3e106262b5de9ca943b57137b6",
	17900: "5804b7ada5806ba79540100e9a7ef493654ff2a21d94d4f2ce4bf69abda5d94bf03701fe9525a15dfdc625bfbd769701",
	18000: "2fbf5c9080f0a704de2e915ba8fdae6ab00bbc026b2c1c8fa07da1239381c6b7f4dfd399bf9652500da723694a4c719587dd0219cb30eabe61210a8ae4dc0b03",
	600:   "$BLAKE2$296c269e70ac5f0095e6fb47693480f0f7b97ccd0307f5c3bfa4df8f5ca5c9308a0e7108e80a0a9c0ebb715e8b7109b072046c6cd5e155b4cfd2f27216283b1e",
	31000: "$BLAKE2$2c719b484789ad5f6fc1739012182169b25484af156adc91d4f64f72400e574a",
	6000:  "012cb9b334ec1aeb71a9c8ce85586082467f7eb6",
	5100:  "8743b52063cd8409",
	2600:  "a936af92b0ae20b1ff6c3347a72e5fbe",
	3500:  "9882d0778518b095917eb589f6998441",
	4300:  "b8c385461bb9f9d733d3af832cf60b27",
	4400:  "288496df99b33f8f75a7ce4837d1b480",
	4500:  "3db9184f5da4e463832b086211af8d2314919951",
	4700:  "92d85978d884eb1d99a51652b1139c8279fa8663",
	18500: "888a2ffcb3854fba0321110c5d0d434ad1aa2880",
	20800: "74ee1fae245edd6f27bf36efc3604942479fceefbadab5dc5c0b538c196eb0f1",
	20900: "100b3a4fc1dc8d60d9bf40688d8b740a",
	21000: "caec04bdf7c17f763a9ec7439f7c9abda112f1bfc9b1bb684fef9b6142636979b9896cfc236896d821a69a961a143dd19c96d59777258201f1bbe5ecc2a2ecf5",
	21400: "0cc1b58a543f372327aa0281e97ab56e345267ee46feabf7709515debb7ec43c",
	32800: "7b4f60b54472980e922280e225150dfa",
	99999: "hashcat",
}

// lmFullVector pins the FULL 32-char LM form (the seed example for type 3000
// carries only the first half).
const lmHashcatFull = "299bd128c1101fd6aad3b435b51404ee"

// passwordVectors: the second frozen vector per type ("password").
var passwordVectors = map[int]string{
	0:     "5f4dcc3b5aa765d61d8327deb882cf99",
	70:    "b081dbe85e1ec3ffc3d4e7d0227400cd",
	100:   "5baa61e4c9b93f3f0682250b6cf8331b7ee68fd8",
	101:   "{SHA}W6ph5Mm5Pz8GgiULbPgzG37mj9g=",
	200:   "5d2e19393cc5ef67",
	300:   "2470c0c06dee42fd1618bb99005adca2ec9d1e19",
	900:   "8a9d093f14f8701df17732b2bb182c74",
	1000:  "8846f7eaee8fb117ad06bdd830b7586c",
	1300:  "d63dc919e201d7bc4c825630d2cf25fdc93d4b2f0d46706d29038d01",
	1400:  "5e884898da28047151d0e56f8dc6292773603d0d6aabbdd62a11ef721d1542d8",
	10800: "a8b64babd0aca91a59bdbb7761b421d4f2bb38280d3a75ba0f21f2bebc45583d446c598660c94ce680c47d19c30783a7",
	170:   "e8f97fba9104d1ea5047948e6dfb67facd9f5b73",
	1470:  "e201065d0554652615c320c00a1d5bc8edca469d72c2790e24152d0c1e2b6189",
	1770:  "a7c6bf7982f92ed197af475f194d3b750d0b26c0d555f3aad6e00849320062ce4b0628038360725174962662e7bae8e484adf2ad20b20d2d3ca67ee3f7b9f856",
	10870: "fdf8b6fc6eb5ab2d60962ce75c98b2d7111f82c7bcb09dad268f89db4014cc37a67ba97261adc1ccfe0afe6c856c266a",
	1700:  "b109f3bbbc244eb82441917ed06d618b9008dd09b3befd1b5e07394c706a8bb980b1d7785e5976ec049b46df5f1326af5a2ea6d103fd07c95385ffab0cacbc86",
	17300: "c3f847612c3780385a859a1993dfd9fe7c4e6d7f477148e527e9374c",
	17400: "c0067d4af4e87f00dbac63b6156828237059172d1bbeac67427345d6a9fda484",
	17500: "9c1565e99afa2ce7800e96a73c125363c06697c5674d59f227b3368fd00b85ead506eefa90702673d873cb2c9357eafc",
	17600: "e9a75486736a550af4fea861e2378305c4a555a05094dee1dca2f68afea49cc3a50e8de6ea131ea521311f4d6fb054a146e8282f8e35ff2e6368c1a62e909716",
	17700: "12cfa398e1a905fe361713aa798b5a77655980cee83b4dd57ec8c595",
	17800: "b68fe43f0d1a0d7aef123722670be50268e15365401c442f8806ef83b612976b",
	17900: "e0779e9bb200a589bc70e499a9f7db1006e181519394990ef41800bebe452c23b4a8372fd89df8d5e0d951af240be7bc",
	18000: "a6818b8188b36c44d17784c5551f63accc5deaf8786f9d0ad1ae3cd8d887cbab4f777286dbb315fb14854c8774dc0d10b5567e4a705536cc2a1d61ec0a16a7a6",
	600:   "$BLAKE2$7c863950ac93c93692995e4732ce1e1466ad74a775352ffbaaf2a4a4ce9b549d0b414a1f3150452be6c7c72c694a7cb46f76452917298d33e67611f0a42addb8",
	31000: "$BLAKE2$4c81099df884bd6e14a639d648bccd808512e48af211ae4f44d545ea6d5e5f2b",
	6000:  "2c08e8f5884750a7b99f6f2f342fc638db25ff31",
	3000:  "e52cac67419a9a224a3b108f3fa6cb6d",
	5100:  "5f4dcc3b5aa765d6",
	2600:  "696d29e0940a4957748fe3fc9efd22a3",
	3500:  "5a22e6c339c96c9c0513a46e44c39683",
	4300:  "3b73cca8b7d9d93a834631fb22769334",
	4400:  "1619d7adc23f4f633f11014d2f22b7d8",
	4500:  "353e8061f2befecb6818ba0c034c632fb0bcae1b",
	4700:  "55c3b5386c486feb662a0785f340938f518d547f",
	18500: "7bc80988e500f314085d079318768216ded77b7f",
	20800: "3f2cd8e57b096fe7e4a78a5627e34ca3f885ad65a56e61c287cf4211bbc5949f",
	20900: "c756b56aed8d6748ee63e1e270c71a3f",
	21000: "e90d1ce72fb4ea0f12d8b0ecfce428c943562e43dab37aa8e4d525737c69761589805fdce21a89a3439d44819bc1cc45e4c20dd8d3adf64ef56472cb89502589",
	21400: "73641c99f7719f57d8f4beb11a303afcd190243a51ced8782ca6d3dbe014d146",
	32800: "d721003a44dc2b0b3eb89dae817813b9",
	99999: "password",
}

// TestSeedVectors proves every constructor reproduces the hash_type seed
// examples byte-for-byte (the independent oracle).
func TestSeedVectors(t *testing.T) {
	for id, want := range seedVectors {
		spec := SpecFor(id)
		if spec == nil {
			t.Errorf("type %d listed in seedVectors is not precheckable", id)
			continue
		}
		if got := spec.Compute([]byte("hashcat")); got != want {
			t.Errorf("type %d (%s): got %q want %q", id, spec.Name, got, want)
		}
	}
}

// TestLMFullForm pins the full 32-char LM rendering (uppercase truncation +
// 7-char split + blank-half constant).
func TestLMFullForm(t *testing.T) {
	if got := SpecFor(3000).Compute([]byte("hashcat")); got != lmHashcatFull {
		t.Errorf("LM(hashcat) = %q want %q", got, lmHashcatFull)
	}
	// Blank second half constant for any password of 7 chars or fewer.
	got := SpecFor(3000).Compute([]byte("abc"))
	if got[16:] != "aad3b435b51404ee" {
		t.Errorf("LM blank half = %q want aad3b435b51404ee", got[16:])
	}
	// Longer than 14 chars truncates to the first 14 bytes.
	long := SpecFor(3000).Compute([]byte("averylongpasswordindeed"))
	trunc := SpecFor(3000).Compute([]byte("averylongpassw"))
	if long != trunc {
		t.Errorf("LM does not truncate to 14 chars: %q vs %q", long, trunc)
	}
}

// TestPasswordVectors exercises the second frozen vector per type.
func TestPasswordVectors(t *testing.T) {
	for id, want := range passwordVectors {
		spec := SpecFor(id)
		if spec == nil {
			t.Errorf("type %d listed in passwordVectors is not precheckable", id)
			continue
		}
		if got := spec.Compute([]byte("password")); got != want {
			t.Errorf("type %d (%s): got %q want %q", id, spec.Name, got, want)
		}
	}
}

// TestUnicodeUTF16 guards the utf16le encoding transform against multibyte
// runes (NTLM of a non-ASCII password).
func TestUnicodeUTF16(t *testing.T) {
	spec := SpecFor(1000)
	if spec == nil {
		t.Fatal("NTLM not precheckable")
	}
	// Independent reference: NTLM of "ü" (U+00FC) via utf16le = 0xFC 0x00.
	if got := spec.Compute([]byte("ü")); got != md4Hex([]byte{0xFC, 0x00}) {
		t.Errorf("NTLM(utf16le ü) mismatch: %q", got)
	}
}

// TestNonBMPSurrogates guards utf16le against surrogate-pair truncation
// (review R2): a non-BMP rune must encode as two proper UTF-16 units.
func TestNonBMPSurrogates(t *testing.T) {
	// "𝕏" is U+1D54F -> UTF-16LE units D835 DD4F.
	want := md4Hex([]byte{0x35, 0xD8, 0x4F, 0xDD})
	if got := SpecFor(1000).Compute([]byte("𝕏")); got != want {
		t.Errorf("NTLM(non-BMP) = %q want %q (surrogate pair mishandled)", got, want)
	}
	// Invalid UTF-8 byte must pass through as an opaque byte (Latin-1-style
	// unit), not become U+FFFD (0xFD 0x00).
	wantOpaque := md4Hex([]byte{0xFF, 0x00})
	if got := SpecFor(1000).Compute([]byte{0xFF}); got != wantOpaque {
		t.Errorf("NTLM(invalid-utf8) = %q want %q", got, wantOpaque)
	}
}

// TestLMAsciiUppercaseOnly pins hashcat's byte-oriented LM uppercasing
// (review R2): non-ASCII bytes pass through untouched — 'ß' (either its UTF-8
// encoding or a raw Latin-1 byte) is never Unicode-folded to 'SS'.
func TestLMAsciiUppercaseOnly(t *testing.T) {
	// UTF-8 'ß' must survive as c3 9f: asciiUpper only rewrites a-z.
	lower := asciiUpper("stra\xc3\x9fe") // -> "STRA\xc3\x9fE" (ß untouched)
	expect := "STRA\xc3\x9fE"
	if lower != expect {
		t.Fatalf("asciiUpper folded non-ASCII: %q", lower)
	}
	// And the LM digest of the unfolded form differs from a Unicode-folded SS
	// spelling, pinning that folding never happens:
	noFold := SpecFor(3000).Compute([]byte(lower))
	folded := SpecFor(3000).Compute([]byte("STRASSE"))
	if noFold == folded {
		t.Errorf("LM digests equal between unfolded ß and folded SS — folding leaked in")
	}
}

// TestAllSeededHaveTwoVectors ensures every registered type carries both a
// seed oracle vector and a frozen second vector (the >= 2 vectors rule).
func TestAllRegisteredHaveTwoVectors(t *testing.T) {
	for _, spec := range Precheckable() {
		_, hasSeed := seedVectors[spec.ID]
		_, hasPW := passwordVectors[spec.ID]
		if spec.ID == 3000 {
			// LM's seed check is the full-form test above.
			hasSeed = true
		}
		if !hasSeed || !hasPW {
			t.Errorf("type %d (%s): seed=%t password=%t — every type needs both vectors", spec.ID, spec.Name, hasSeed, hasPW)
		}
	}
}
