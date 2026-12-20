package routes

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/wordlist"
	"github.com/google/uuid"
)

// fakeWordlistStore embeds the interface so only GetWordlist needs stubbing:
// the sanitize path must not depend on anything else.
type fakeWordlistStore struct {
	wordlist.WordlistStore
	lists map[int]*models.Wordlist
}

func (f *fakeWordlistStore) GetWordlist(ctx context.Context, id int) (*models.Wordlist, error) {
	wl, ok := f.lists[id]
	if !ok {
		return nil, context.DeadlineExceeded // any error: treated as unresolvable
	}
	return wl, nil
}

func TestSanitizeCloneWordlistsKeepsGlobalsAndDropsNonTranslatable(t *testing.T) {
	clientWL := uuid.MustParse("3f8a9c1e-7b2d-4e5f-9a0b-1c2d3e4f5a6b")
	ephemeralID := 77
	filteredID := 78
	store := &fakeWordlistStore{lists: map[int]*models.Wordlist{
		42:          {ID: 42, Name: "rockyou"},
		ephemeralID: {ID: ephemeralID, Name: "__eph__filtered", IsEphemeral: true, OwnerJobID: &uuid.UUID{}},
		filteredID:  {ID: filteredID, Name: "derived", FilterSpec: &models.WordlistFilter{}},
	}}

	kept, dropped := sanitizeCloneWordlists(context.Background(), models.IDArray{
		"42",                          // global: kept
		"client:" + clientWL.String(), // client wordlist: dropped
		"potfile:7",                   // client potfile: dropped
		"77",                          // ephemeral filtered: dropped even though it resolves
		"78",                          // materialized filtered derivative: dropped
		"999",                         // no longer exists: dropped
		"42",                          // duplicate global: deduplicated
	}, store)

	if got, want := len(kept), 1; got != want {
		t.Fatalf("kept = %v, want exactly [%v]", kept, "42")
	}
	if kept[0] != "42" {
		t.Errorf("kept[0] = %q, want %q", kept[0], "42")
	}

	if got, want := len(dropped), 5; got != want {
		t.Fatalf("dropped %d entries (%v), want %d", len(dropped), dropped, want)
	}
	joined := ""
	for _, d := range dropped {
		joined += d + "|"
	}
	for _, want := range []string{
		"client:" + clientWL.String(),
		"potfile:7",
		"77",
		"78",
		"999",
	} {
		if !contains(joined, want) {
			t.Errorf("dropped list %v missing %q", dropped, want)
		}
	}
}

// A filtered wordlist that is NOT ephemeral (a materialized derivative) must
// still be dropped: the filter that produced it is not a preset field.
func TestSanitizeCloneWordlistsDropsFilteredEvenIfPersisted(t *testing.T) {
	filtered := 78
	store := &fakeWordlistStore{lists: map[int]*models.Wordlist{
		filtered: {ID: filtered, Name: "derived", ParentWordlistID: ptrInt(42)},
	}}

	kept, dropped := sanitizeCloneWordlists(context.Background(), models.IDArray{"78"}, store)
	if len(kept) != 0 {
		t.Errorf("kept = %v, want empty", kept)
	}
	if len(dropped) != 1 {
		t.Fatalf("dropped = %v, want exactly one entry", dropped)
	}
}

func TestClonePresetWordlistError(t *testing.T) {
	dropped := []string{"client:abc (client-specific wordlists cannot be saved in a preset)"}

	// Straight mode with everything dropped: unsatisfiable, error names the drops.
	if msg := clonePresetWordlistError(models.AttackModeStraight, nil, dropped); msg == "" {
		t.Error("mode 0 with no kept wordlists should error")
	} else if !contains(msg, "client:abc") {
		t.Errorf("error should name the dropped refs, got %q", msg)
	}

	// Combination needs exactly two.
	if msg := clonePresetWordlistError(models.AttackModeCombination, models.IDArray{"42"}, nil); msg == "" {
		t.Error("mode 1 with one kept wordlist should error")
	}

	// Satisfied configs pass.
	if msg := clonePresetWordlistError(models.AttackModeStraight, models.IDArray{"42"}, dropped); msg != "" {
		t.Errorf("mode 0 with one kept wordlist should pass, got %q", msg)
	}
	if msg := clonePresetWordlistError(models.AttackModeBruteForce, nil, nil); msg != "" {
		t.Errorf("mode 3 (mask) needs no wordlists, got %q", msg)
	}
}

func TestPresetConfigsMatch(t *testing.T) {
	base := models.PresetJob{
		Name:             "job clone",
		AttackMode:       models.AttackModeStraight,
		WordlistIDs:      models.IDArray{"42"},
		RuleIDs:          models.IDArray{"3", "11"},
		HashType:         1000,
		Priority:         7,
		MaxAgents:        3,
		ChunkSizeSeconds: 900,
		BinaryVersion:    "default",
	}

	// Identical configs match.
	if !presetConfigsMatch(base, base) {
		t.Fatal("identical configs should match")
	}

	// Ignored fields: scheduling, labeling and hash type differences do not
	// break the match.
	renamed := base
	renamed.Name = "another name"
	renamed.Priority = 1
	renamed.MaxAgents = 0
	renamed.ChunkSizeSeconds = 300
	renamed.HashType = 0
	renamed.CloudBurstEnabled = true
	if !presetConfigsMatch(base, renamed) {
		t.Error("configs differing only in name/priority/max_agents/chunk/hash_type/cloud should match")
	}

	// Wordlist and rule order is irrelevant (set comparison).
	swapped := base
	swapped.RuleIDs = models.IDArray{"11", "3"}
	if !presetConfigsMatch(base, swapped) {
		t.Error("rule list order should not affect the match")
	}

	// Meaningful differences do not match.
	differentWL := base
	differentWL.WordlistIDs = models.IDArray{"43"}
	if presetConfigsMatch(base, differentWL) {
		t.Error("different wordlists must not match")
	}
	differentRules := base
	differentRules.RuleIDs = models.IDArray{"3"}
	if presetConfigsMatch(base, differentRules) {
		t.Error("different rule sets must not match")
	}
	differentMask := base
	differentMask.Mask = "?u?u?u"
	if presetConfigsMatch(base, differentMask) {
		t.Error("different masks must not match")
	}
	differentMode := base
	differentMode.AttackMode = models.AttackModeBruteForce
	if presetConfigsMatch(base, differentMode) {
		t.Error("different attack modes must not match")
	}
}

func TestPresetConfigsMatchIncrement(t *testing.T) {
	base := models.PresetJob{AttackMode: models.AttackModeBruteForce, Mask: "?u?u", IncrementMode: "off"}

	// Empty stored mode is equivalent to "off" (legacy rows).
	legacy := base
	legacy.IncrementMode = ""
	if !presetConfigsMatch(base, legacy) {
		t.Error("empty increment_mode should read as off for the match")
	}

	// With increment on, bounds participate in the match.
	on := models.PresetJob{AttackMode: models.AttackModeBruteForce, Mask: "?u?u", IncrementMode: "increment", IncrementMin: ptrInt(1), IncrementMax: ptrInt(8)}
	if presetConfigsMatch(base, on) {
		t.Error("off vs increment must not match")
	}
	bounds := on
	bounds.IncrementMin = ptrInt(2)
	if presetConfigsMatch(on, bounds) {
		t.Error("different increment bounds must not match")
	}
	// ...but not when increment is off.
	boundsOff := base
	boundsOff.IncrementMin = ptrInt(2)
	if !presetConfigsMatch(base, boundsOff) {
		t.Error("increment bounds must be ignored while increment is off")
	}
}

func TestPresetConfigsMatchEngineAndCharsets(t *testing.T) {
	base := models.PresetJob{AttackMode: models.AttackModeBruteForce, Mask: "?u?u"}

	hashcat := base
	hashcat.Engine = "" // legacy rows read as hashcat
	if !presetConfigsMatch(base, hashcat) {
		t.Error("empty engine should read as hashcat for the match")
	}

	john := base
	john.Engine = models.BinaryTypeJohn
	john.EngineOptions = models.EngineOptions{JohnCompute: "cpu"}
	if presetConfigsMatch(base, john) {
		t.Error("hashcat vs john must not match")
	}
	compute := john
	compute.EngineOptions = models.EngineOptions{JohnCompute: "auto"}
	if presetConfigsMatch(john, compute) {
		t.Error("different john_compute must not match")
	}

	charsets := base
	charsets.CustomCharsets = models.CustomCharsets{"1": "?u?d"}
	if presetConfigsMatch(base, charsets) {
		t.Error("inline charsets must participate in the match")
	}
	nilVsEmpty := base
	nilVsEmpty.CustomCharsets = models.CustomCharsets{}
	empty := base
	empty.CustomCharsets = nil
	if !presetConfigsMatch(nilVsEmpty, empty) {
		t.Error("nil and empty inline charset maps should match")
	}

	filesA := models.PresetJob{AttackMode: models.AttackModeBruteForce, Mask: "?u?u",
		CustomCharsetFiles: models.CustomCharsetFiles{"2": {ID: "aa-1", FilePath: "charsets/aa-1.hcchr"}}}
	filesB := models.PresetJob{AttackMode: models.AttackModeBruteForce, Mask: "?u?u",
		CustomCharsetFiles: models.CustomCharsetFiles{"2": {ID: "bb-2", FilePath: "charsets/bb-2.hcchr"}}}
	if presetConfigsMatch(filesA, filesB) {
		t.Error("different charset file IDs must not match")
	}
	sameFiles := filesB
	sameFiles.CustomCharsetFiles = models.CustomCharsetFiles{"2": {ID: "aa-1", FilePath: "charsets/aa-1.hcchr", ByteCount: 99}}
	if !presetConfigsMatch(filesA, sameFiles) {
		t.Error("same charset file IDs should match regardless of metadata")
	}

	binary := models.PresetJob{AttackMode: models.AttackModeBruteForce, Mask: "?u?u", BinaryVersion: ""}
	pinned := binary
	pinned.BinaryVersion = "default"
	if !presetConfigsMatch(binary, pinned) {
		t.Error("empty binary_version should read as default for the match")
	}
	pinned.BinaryVersion = "7.x"
	if presetConfigsMatch(binary, pinned) {
		t.Error("different binary versions must not match")
	}
}

func TestFindMatchingPreset(t *testing.T) {
	target := models.PresetJob{AttackMode: models.AttackModeStraight, WordlistIDs: models.IDArray{"42"}}
	existing := []models.PresetJob{
		{ID: uuid.MustParse("11111111-1111-1111-1111-111111111111"), Name: "Other", AttackMode: models.AttackModeBruteForce, Mask: "?a"},
		{ID: uuid.MustParse("22222222-2222-2222-2222-222222222222"), Name: "Match", AttackMode: models.AttackModeStraight, WordlistIDs: models.IDArray{"42"}},
	}

	match := findMatchingPreset(target, existing)
	if match == nil {
		t.Fatal("expected a match")
	}
	if match.Name != "Match" {
		t.Errorf("matched %q, want %q", match.Name, "Match")
	}
	if match.ID.String() != "22222222-2222-2222-2222-222222222222" {
		t.Errorf("matched id %s, want the Match preset", match.ID)
	}

	if findMatchingPreset(models.PresetJob{AttackMode: models.AttackModeBruteForce, Mask: "?d"}, existing) != nil {
		t.Error("non-matching config should find no preset")
	}
}

// The from-clone wire shape must decode into the preset model field-for-field,
// exactly like the plain preset create payload (plus custom_charset_file_ids).
func TestClonePresetRequestMapping(t *testing.T) {
	body := `{
		"name": "rockyou + best64",
		"hash_type": 1000,
		"attack_mode": 0,
		"wordlist_ids": ["42", "client:3f8a9c1e-7b2d-4e5f-9a0b-1c2d3e4f5a6b"],
		"rule_ids": ["3"],
		"mask": "",
		"priority": 7,
		"max_agents": 3,
		"chunk_size_seconds": 900,
		"binary_version": "default",
		"allow_high_priority_override": true,
		"increment_mode": "increment",
		"increment_min": 1,
		"increment_max": 8,
		"hex_charset": true,
		"custom_charsets": {"1": "?u?d"},
		"custom_charset_file_ids": {"2": "aa-1"},
		"additional_args": "--optimized-enable",
		"cloud_burst_enabled": true,
		"cloud_allow_community_hosts": false,
		"cloud_max_instances": 4,
		"engine": "john",
		"engine_options": {"john_compute": "cpu"}
	}`

	var req clonePresetRequest
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	job := req.PresetJob

	if job.Name != "rockyou + best64" {
		t.Errorf("name = %q", job.Name)
	}
	if job.HashType != 1000 {
		t.Errorf("hash_type = %d, want 1000", job.HashType)
	}
	if job.AttackMode != models.AttackModeStraight {
		t.Errorf("attack_mode = %d", job.AttackMode)
	}
	if got, want := len(job.WordlistIDs), 2; got != want {
		t.Fatalf("wordlist_ids length = %d, want %d (client refs arrive pre-sanitize)", got, want)
	}
	if job.WordlistIDs[1] != "client:3f8a9c1e-7b2d-4e5f-9a0b-1c2d3e4f5a6b" {
		t.Errorf("client ref not mapped verbatim: %q", job.WordlistIDs[1])
	}
	if len(job.RuleIDs) != 1 || job.RuleIDs[0] != "3" {
		t.Errorf("rule_ids = %v", job.RuleIDs)
	}
	if job.IncrementMode != "increment" || job.IncrementMin == nil || *job.IncrementMin != 1 || job.IncrementMax == nil || *job.IncrementMax != 8 {
		t.Errorf("increment fields = %s/%v/%v", job.IncrementMode, job.IncrementMin, job.IncrementMax)
	}
	if !job.HexCharset || !job.AllowHighPriorityOverride {
		t.Error("boolean flags lost in mapping")
	}
	if job.CustomCharsets["1"] != "?u?d" {
		t.Errorf("custom_charsets = %v", job.CustomCharsets)
	}
	if req.CustomCharsetFileIDs["2"] != "aa-1" {
		t.Errorf("custom_charset_file_ids = %v", req.CustomCharsetFileIDs)
	}
	if job.AdditionalArgs == nil || *job.AdditionalArgs != "--optimized-enable" {
		t.Errorf("additional_args = %v", job.AdditionalArgs)
	}
	if !job.CloudBurstEnabled || job.CloudMaxInstances == nil || *job.CloudMaxInstances != 4 {
		t.Error("cloud fields lost in mapping")
	}
	if job.Engine != models.BinaryTypeJohn || job.EngineOptions.JohnCompute != "cpu" {
		t.Errorf("engine mapping = %q/%q", job.Engine, job.EngineOptions.JohnCompute)
	}
}

func contains(s, substr string) bool {
	return len(substr) > 0 && len(s) >= len(substr) && (func() bool {
		for i := 0; i+len(substr) <= len(s); i++ {
			if s[i:i+len(substr)] == substr {
				return true
			}
		}
		return false
	})()
}

func ptrInt(v int) *int {
	return &v
}
