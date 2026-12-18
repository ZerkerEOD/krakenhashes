package jobs

import (
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/google/uuid"
)

// TestBuildCloneCustomJobWordlistIDRoundTrip verifies that stored wordlist and
// rule references come back in exactly the create-form convention: global
// wordlists as numeric ID strings, client wordlists as "client:<uuid>" and
// client potfiles as "potfile:<id>" (GH #156).
func TestBuildCloneCustomJobWordlistIDRoundTrip(t *testing.T) {
	clientWL := uuid.MustParse("3f8a9c1e-7b2d-4e5f-9a0b-1c2d3e4f5a6b")
	job := &models.JobExecution{
		WordlistIDs: models.IDArray{
			"42",                          // global wordlist
			"client:" + clientWL.String(), // client wordlist
			"potfile:7",                   // client potfile
		},
		RuleIDs: models.IDArray{"3", "11"},
	}

	clone := buildCloneCustomJob(job)

	if got, want := len(clone.WordlistIDs), 3; got != want {
		t.Fatalf("wordlist_ids length = %d, want %d", got, want)
	}
	if got, want := clone.WordlistIDs[0], "42"; got != want {
		t.Errorf("global wordlist ID = %q, want %q", got, want)
	}
	if got, want := clone.WordlistIDs[1], "client:"+clientWL.String(); got != want {
		t.Errorf("client wordlist ID = %q, want %q", got, want)
	}
	if got, want := clone.WordlistIDs[2], "potfile:7"; got != want {
		t.Errorf("potfile ID = %q, want %q", got, want)
	}
	if got, want := len(clone.RuleIDs), 2; got != want {
		t.Fatalf("rule_ids length = %d, want %d", got, want)
	}
	if got, want := clone.RuleIDs[0], "3"; got != want {
		t.Errorf("rule ID = %q, want %q", got, want)
	}
	if got, want := clone.RuleIDs[1], "11"; got != want {
		t.Errorf("rule ID = %q, want %q", got, want)
	}
}

// TestBuildCloneCustomJobIncrementMapping verifies increment fields round-trip
// and that the empty DB value (rows predating increment support, or non-mask
// attacks) reads as "off" — the create path's DB CHECK constraint requires a
// valid increment_mode.
func TestBuildCloneCustomJobIncrementMapping(t *testing.T) {
	min, max := 1, 8

	increment := buildCloneCustomJob(&models.JobExecution{
		IncrementMode: "increment",
		IncrementMin:  &min,
		IncrementMax:  &max,
	})
	if got, want := increment.IncrementMode, "increment"; got != want {
		t.Errorf("increment_mode = %q, want %q", got, want)
	}
	if increment.IncrementMin == nil || *increment.IncrementMin != min {
		t.Errorf("increment_min = %v, want %d", increment.IncrementMin, min)
	}
	if increment.IncrementMax == nil || *increment.IncrementMax != max {
		t.Errorf("increment_max = %v, want %d", increment.IncrementMax, max)
	}

	inverse := buildCloneCustomJob(&models.JobExecution{IncrementMode: "increment_inverse"})
	if got, want := inverse.IncrementMode, "increment_inverse"; got != want {
		t.Errorf("increment_mode = %q, want %q", got, want)
	}

	empty := buildCloneCustomJob(&models.JobExecution{})
	if got, want := empty.IncrementMode, "off"; got != want {
		t.Errorf("empty increment_mode = %q, want %q", got, want)
	}
	if empty.IncrementMin != nil || empty.IncrementMax != nil {
		t.Errorf("empty increment bounds = %v/%v, want nil/nil", empty.IncrementMin, empty.IncrementMax)
	}
}

// TestBuildCloneCustomJobEngineOptions verifies the engine normalizes (empty DB
// value reads as hashcat) and that John's engine_options — john_compute in
// particular — round-trip verbatim.
func TestBuildCloneCustomJobEngineOptions(t *testing.T) {
	hashcat := buildCloneCustomJob(&models.JobExecution{})
	if got, want := hashcat.Engine, "hashcat"; got != want {
		t.Errorf("empty engine = %q, want %q", got, want)
	}

	john := buildCloneCustomJob(&models.JobExecution{
		Engine:        models.BinaryTypeJohn,
		EngineOptions: models.EngineOptions{JohnCompute: "cpu"},
	})
	if got, want := john.Engine, "john"; got != want {
		t.Errorf("engine = %q, want %q", got, want)
	}
	if got, want := john.EngineOptions.JohnCompute, "cpu"; got != want {
		t.Errorf("john_compute = %q, want %q", got, want)
	}
}

// TestBuildCloneCustomJobAssociationWordlist verifies the -a 9 association
// wordlist UUID round-trips as a string, and is omitted (nil) for other attacks.
func TestBuildCloneCustomJobAssociationWordlist(t *testing.T) {
	assoc := uuid.MustParse("b7c9d1e3-2f4a-4b6c-8d0e-1a2b3c4d5e6f")
	withAssoc := buildCloneCustomJob(&models.JobExecution{
		AttackMode:            models.AttackModeAssociation,
		AssociationWordlistID: &assoc,
	})
	if withAssoc.AssociationWordlistID == nil {
		t.Fatal("association_wordlist_id is nil, want the source UUID string")
	}
	if got, want := *withAssoc.AssociationWordlistID, assoc.String(); got != want {
		t.Errorf("association_wordlist_id = %q, want %q", got, want)
	}

	without := buildCloneCustomJob(&models.JobExecution{AttackMode: models.AttackModeStraight})
	if without.AssociationWordlistID != nil {
		t.Errorf("association_wordlist_id = %v, want nil", *without.AssociationWordlistID)
	}
}

// TestBuildCloneCustomJobCharsetFileIDs verifies the inverse of the create
// path's charset-file resolution: stored CharsetFileRef entries per slot come
// back as slot → charset-file-ID, which is what the create form submits as
// custom_charset_file_ids.
func TestBuildCloneCustomJobCharsetFileIDs(t *testing.T) {
	refA := models.CharsetFileRef{ID: "aa-1", FilePath: "charsets/aa-1.hcchr", MD5: "x", ByteCount: 12}
	refB := models.CharsetFileRef{ID: "bb-2", FilePath: "charsets/bb-2.hcchr", MD5: "y", ByteCount: 30}

	clone := buildCloneCustomJob(&models.JobExecution{
		CustomCharsets:     models.CustomCharsets{"1": "?u?d"},
		CustomCharsetFiles: models.CustomCharsetFiles{"2": refA, "3": refB},
		HexCharset:         true,
	})

	if got, want := clone.CustomCharsets["1"], "?u?d"; got != want {
		t.Errorf("custom_charsets[1] = %q, want %q", got, want)
	}
	if !clone.HexCharset {
		t.Error("hex_charset = false, want true")
	}
	if got, want := clone.CustomCharsetFileIDs["2"], "aa-1"; got != want {
		t.Errorf("custom_charset_file_ids[2] = %q, want %q", got, want)
	}
	if got, want := clone.CustomCharsetFileIDs["3"], "bb-2"; got != want {
		t.Errorf("custom_charset_file_ids[3] = %q, want %q", got, want)
	}
	if len(clone.CustomCharsetFileIDs) != 2 {
		t.Errorf("custom_charset_file_ids length = %d, want 2", len(clone.CustomCharsetFileIDs))
	}
}

// TestBuildCloneCustomJobNilSafety verifies rows with no wordlists, rules, or
// charsets produce empty (JSON-encodable) arrays rather than nulls.
func TestBuildCloneCustomJobNilSafety(t *testing.T) {
	clone := buildCloneCustomJob(&models.JobExecution{})

	if clone.WordlistIDs == nil {
		t.Error("wordlist_ids is nil, want an empty slice")
	}
	if clone.RuleIDs == nil {
		t.Error("rule_ids is nil, want an empty slice")
	}
	if clone.CustomCharsetFileIDs != nil {
		t.Errorf("custom_charset_file_ids = %v, want nil", clone.CustomCharsetFileIDs)
	}
}

// TestBuildCloneCustomJobScalarFields verifies the remaining create-form fields
// are copied verbatim from the row.
func TestBuildCloneCustomJobScalarFields(t *testing.T) {
	maxInstances := 4
	additionalArgs := "--optimized-enable"
	job := &models.JobExecution{
		Name:                      "rockyou + best64",
		AttackMode:                models.AttackModeCombination,
		Priority:                  7,
		MaxAgents:                 3,
		BinaryVersion:             "7.x",
		ChunkSizeSeconds:          900,
		AllowHighPriorityOverride: true,
		CloudBurstEnabled:         true,
		CloudAllowCommunityHosts:  true,
		CloudMaxInstances:         &maxInstances,
		AdditionalArgs:            &additionalArgs,
	}

	clone := buildCloneCustomJob(job)

	if got, want := clone.Name, "rockyou + best64"; got != want {
		t.Errorf("name = %q, want %q", got, want)
	}
	if got, want := clone.AttackMode, 1; got != want {
		t.Errorf("attack_mode = %d, want %d", got, want)
	}
	if got, want := clone.Priority, 7; got != want {
		t.Errorf("priority = %d, want %d", got, want)
	}
	if got, want := clone.MaxAgents, 3; got != want {
		t.Errorf("max_agents = %d, want %d", got, want)
	}
	if got, want := clone.BinaryVersion, "7.x"; got != want {
		t.Errorf("binary_version = %q, want %q", got, want)
	}
	if got, want := clone.ChunkSizeSeconds, 900; got != want {
		t.Errorf("chunk_size_seconds = %d, want %d", got, want)
	}
	if !clone.AllowHighPriorityOverride {
		t.Error("allow_high_priority_override = false, want true")
	}
	if !clone.CloudBurstEnabled || !clone.CloudAllowCommunityHosts {
		t.Error("cloud flags lost in mapping")
	}
	if clone.CloudMaxInstances == nil || *clone.CloudMaxInstances != maxInstances {
		t.Errorf("cloud_max_instances = %v, want %d", clone.CloudMaxInstances, maxInstances)
	}
	if clone.AdditionalArgs == nil || *clone.AdditionalArgs != additionalArgs {
		t.Errorf("additional_args = %v, want %q", clone.AdditionalArgs, additionalArgs)
	}
}
