package version

import (
	"context"
	"reflect"
	"testing"
)

// Fixture shared by the engine-isolation tests: two hashcat binaries (7.1.2 is
// the hashcat default) and one John binary that is the John default. Before
// resolution became type-aware, the John row was a candidate for every hashcat
// resolution, and because it is also is_default=true it could win the
// "prefer the server default" step outright.
const (
	idHashcat626 int64 = 10
	idHashcat712 int64 = 11
	idJohn190    int64 = 20
)

func hashcatOnlyBinaries() []BinaryInfo {
	return []BinaryInfo{
		{ID: idHashcat626, Type: BinaryTypeHashcat, Version: "6.2.6", IsDefault: false, IsActive: true},
		{ID: idHashcat712, Type: BinaryTypeHashcat, Version: "7.1.2", IsDefault: true, IsActive: true},
	}
}

// mixedBinaries puts the John row FIRST so a resolver that iterated an
// unfiltered list would hit it before the hashcat default.
func mixedBinaries() []BinaryInfo {
	return append([]BinaryInfo{
		{ID: idJohn190, Type: BinaryTypeJohn, Version: "1.9.0", IsDefault: true, IsActive: true},
	}, hashcatOnlyBinaries()...)
}

// leakyStore ignores the requested type and returns every row, as a buggy or
// legacy adapter would. The resolver must still never pick a row of another
// type.
type leakyStore struct{ binaries []BinaryInfo }

func (s *leakyStore) ListActive(ctx context.Context, _ BinaryType) ([]BinaryInfo, error) {
	return s.binaries, nil
}

func (s *leakyStore) GetDefault(ctx context.Context, _ BinaryType) (*BinaryInfo, error) {
	for _, b := range s.binaries {
		if b.IsDefault {
			b := b
			return &b, nil
		}
	}
	return nil, nil
}

var hashcatPatternCases = []struct {
	name         string
	agentPattern string
	jobPattern   string
}{
	{"both default", "default", "default"},
	{"agent default, job 7.x", "default", "7.x"},
	{"agent default, job 6.x", "default", "6.x"},
	{"agent default, job exact 7.1.2", "default", "7.1.2"},
	{"agent default, job exact 6.2.6", "default", "6.2.6"},
	{"agent 7.x, job default", "7.x", "default"},
	{"agent 6.x, job default", "6.x", "default"},
	{"agent 7.1.x, job 7.1.2", "7.1.x", "7.1.2"},
	{"agent 6.2.6, job 6.x", "6.2.6", "6.x"},
	{"agent 6.x, job 7.x (incompatible)", "6.x", "7.x"},
	{"agent 1.x, job default (only john matches)", "1.x", "default"},
	{"agent default, job 1.9.0 (only john matches)", "default", "1.9.0"},
}

// TestResolveForTask_HashcatIgnoresJohn: with a John binary registered, every
// hashcat resolution returns exactly what it returned with hashcat binaries
// alone (same id, or the same error/no-error outcome), and never the John id.
func TestResolveForTask_HashcatIgnoresJohn(t *testing.T) {
	ctx := context.Background()
	baseline := NewResolver(&mockBinaryStore{binaries: hashcatOnlyBinaries()})
	stores := map[string]BinaryStore{
		"filtering store": &mockBinaryStore{binaries: mixedBinaries()},
		"leaky store":     &leakyStore{binaries: mixedBinaries()},
	}

	for storeName, store := range stores {
		withJohn := NewResolver(store)
		for _, tc := range hashcatPatternCases {
			t.Run(storeName+"/"+tc.name, func(t *testing.T) {
				wantID, wantErr := baseline.ResolveForTaskStr(ctx, BinaryTypeHashcat, tc.agentPattern, tc.jobPattern)
				gotID, gotErr := withJohn.ResolveForTaskStr(ctx, BinaryTypeHashcat, tc.agentPattern, tc.jobPattern)
				if (wantErr != nil) != (gotErr != nil) {
					t.Fatalf("error mismatch: hashcat-only err=%v, with john err=%v", wantErr, gotErr)
				}
				if gotID != wantID {
					t.Fatalf("got id %d, want %d (hashcat-only result)", gotID, wantID)
				}
				if gotID == idJohn190 {
					t.Fatalf("hashcat resolution returned the John binary")
				}
			})
		}
	}

	// Pin the absolute expectations for the common cases too, so the
	// baseline itself is checked rather than merely matched.
	r := NewResolver(&mockBinaryStore{binaries: mixedBinaries()})
	pinned := []struct {
		agent, job string
		want       int64
	}{
		{"default", "default", idHashcat712},
		{"default", "7.x", idHashcat712},
		{"default", "6.x", idHashcat626},
		{"6.x", "default", idHashcat626},
		{"default", "7.1.2", idHashcat712},
	}
	for _, p := range pinned {
		got, err := r.ResolveForTaskStr(ctx, BinaryTypeHashcat, p.agent, p.job)
		if err != nil || got != p.want {
			t.Errorf("hashcat agent=%q job=%q: got (%d, %v), want %d", p.agent, p.job, got, err, p.want)
		}
	}
}

// TestResolveForTask_JohnOnlyReturnsJohn: John resolution only ever sees the
// John row; hashcat-only patterns find nothing.
func TestResolveForTask_JohnOnlyReturnsJohn(t *testing.T) {
	ctx := context.Background()
	for storeName, store := range map[string]BinaryStore{
		"filtering store": &mockBinaryStore{binaries: mixedBinaries()},
		"leaky store":     &leakyStore{binaries: mixedBinaries()},
	} {
		r := NewResolver(store)
		for _, ok := range []struct{ agent, job string }{
			{"default", "default"},
			{"1.x", "default"},
			{"default", "1.9.x"},
			{"1.9.0", "1.x"},
		} {
			got, err := r.ResolveForTaskStr(ctx, BinaryTypeJohn, ok.agent, ok.job)
			if err != nil || got != idJohn190 {
				t.Errorf("%s john agent=%q job=%q: got (%d, %v), want %d", storeName, ok.agent, ok.job, got, err, idJohn190)
			}
		}
		for _, bad := range []struct{ agent, job string }{
			{"default", "7.x"},
			{"7.x", "default"},
			{"default", "7.1.2"},
		} {
			if got, err := r.ResolveForTaskStr(ctx, BinaryTypeJohn, bad.agent, bad.job); err == nil {
				t.Errorf("%s john agent=%q job=%q: got id %d, want error (no john binary matches)", storeName, bad.agent, bad.job, got)
			}
		}
	}
}

// TestResolveForTask_NoBinariesOfType: only a John binary registered → a
// hashcat resolution errors instead of returning the John binary.
func TestResolveForTask_NoBinariesOfType(t *testing.T) {
	r := NewResolver(&leakyStore{binaries: []BinaryInfo{
		{ID: idJohn190, Type: BinaryTypeJohn, Version: "1.9.0", IsDefault: true, IsActive: true},
	}})
	if got, err := r.ResolveForTaskStr(context.Background(), BinaryTypeHashcat, "default", "default"); err == nil {
		t.Fatalf("got id %d, want error", got)
	}
}

func TestResolveForTask_InvalidType(t *testing.T) {
	r := NewResolver(&mockBinaryStore{binaries: mixedBinaries()})
	for _, bt := range []BinaryType{"", "HASHCAT", "jtr"} {
		if got, err := r.ResolveForTaskStr(context.Background(), bt, "default", "default"); err == nil {
			t.Errorf("type %q: got id %d, want error", bt, got)
		}
		if _, err := r.GetMatchingBinaries(context.Background(), bt, &Pattern{Raw: "default", Type: PatternTypeDefault}); err == nil {
			t.Errorf("GetMatchingBinaries type %q: want error", bt)
		}
	}
}

func TestGetMatchingBinaries_TypeScoped(t *testing.T) {
	ctx := context.Background()
	r := NewResolver(&leakyStore{binaries: mixedBinaries()})

	def, _ := Parse("default")
	got, err := r.GetMatchingBinaries(ctx, BinaryTypeHashcat, def)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, hashcatOnlyBinaries()) {
		t.Errorf("hashcat default: got %+v, want %+v", got, hashcatOnlyBinaries())
	}

	got, err = r.GetMatchingBinaries(ctx, BinaryTypeJohn, def)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != idJohn190 {
		t.Errorf("john default: got %+v, want only id %d", got, idJohn190)
	}

	oneX, _ := Parse("1.x")
	got, err = r.GetMatchingBinaries(ctx, BinaryTypeHashcat, oneX)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("hashcat 1.x: got %+v, want none", got)
	}
}

// TestGenerateAvailablePatterns_TypeScoped: the hashcat response with a John
// binary in the input is byte-for-byte the hashcat-only response; the John
// response lists only the John binary with John labels.
func TestGenerateAvailablePatterns_TypeScoped(t *testing.T) {
	want := GenerateAvailablePatterns(BinaryTypeHashcat, hashcatOnlyBinaries())
	got := GenerateAvailablePatterns(BinaryTypeHashcat, mixedBinaries())
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hashcat patterns changed by a john binary:\n got  %+v\n want %+v", got, want)
	}
	for _, id := range got.ActiveBinaryIds {
		if id == idJohn190 {
			t.Fatalf("hashcat ActiveBinaryIds contains the john binary")
		}
	}
	if got.DefaultBinaryId == nil || *got.DefaultBinaryId != idHashcat712 {
		t.Fatalf("hashcat DefaultBinaryId = %v, want %d", got.DefaultBinaryId, idHashcat712)
	}
	for _, p := range got.Patterns {
		if p.Pattern == "1.x" || p.Pattern == "1.9.0" {
			t.Fatalf("hashcat patterns contain john pattern %q", p.Pattern)
		}
	}

	john := GenerateAvailablePatterns(BinaryTypeJohn, mixedBinaries())
	if !reflect.DeepEqual(john.ActiveBinaryIds, []int64{idJohn190}) {
		t.Fatalf("john ActiveBinaryIds = %v, want [%d]", john.ActiveBinaryIds, idJohn190)
	}
	if john.DefaultBinaryId == nil || *john.DefaultBinaryId != idJohn190 {
		t.Fatalf("john DefaultBinaryId = %v, want %d", john.DefaultBinaryId, idJohn190)
	}
	wantJohn := []PatternInfo{
		{Pattern: "default", Display: "System Default", Type: "default", IsDefault: true},
		{Pattern: "1.x", Display: "John 1.x (latest)", Type: "major_wildcard"},
		{Pattern: "1.9.0", Display: "John 1.9.0", Type: "exact", IsDefault: true},
	}
	if !reflect.DeepEqual(john.Patterns, wantJohn) {
		t.Fatalf("john patterns:\n got  %+v\n want %+v", john.Patterns, wantJohn)
	}

	// No binaries of the type → the default-only response, as before.
	empty := GenerateAvailablePatterns(BinaryTypeJohn, hashcatOnlyBinaries())
	if len(empty.Patterns) != 1 || empty.Patterns[0].Pattern != "default" || empty.ActiveBinaryIds != nil || empty.DefaultBinaryId != nil {
		t.Fatalf("john with no john binaries: got %+v", empty)
	}
}
