package routes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/services"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/wordlist"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/httputil"
)

// This file implements GH #169: saving a cloned job's attack configuration as
// a reusable preset, from the clone dialog's Preset tab (#156 built the clone
// flow; this adds the save-as-preset path).
//
// A preset is shareable across every hashlist, so anything tied to one job or
// one client cannot translate: association attacks (-a 9) bind a 1:1 wordlist
// to a specific hashlist, client wordlists/potfiles are client-scoped, and
// ephemeral filtered wordlists (GH #40) are job-owned and may already be
// cleaned up. The mapper below prunes those refs explicitly and reports every
// pruning decision back to the caller, instead of silently producing a preset
// that cannot run.

// clonePresetRequest is the from-clone payload. Field-for-field the preset
// shape (mirroring presetJobRequest), so the clone dialog's state maps onto it
// directly; the frontend adds hash_type from the hashlist context.
type clonePresetRequest struct {
	models.PresetJob
	CustomCharsetFileIDs map[string]string `json:"custom_charset_file_ids,omitempty"`
}

// presetRef identifies a duplicate match so the UI can name it.
type presetRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// clonePresetConflict is the 409 body when the config matches an existing preset.
type clonePresetConflict struct {
	Error          string    `json:"error"`
	MatchingPreset presetRef `json:"matching_preset"`
}

// clonePresetResponse is the 201 body. DroppedWordlists lists the refs that
// could not translate to the preset (client-specific, potfile, ephemeral or
// vanished wordlists) so the UI can warn the user about the delta between the
// job and the saved preset.
type clonePresetResponse struct {
	Preset           *models.PresetJob `json:"preset"`
	DroppedWordlists []string          `json:"dropped_wordlists"`
}

// sanitizeCloneWordlists prunes the cloned wordlist refs down to what a preset
// can store. Client wordlists ("client:<uuid>"), client potfiles
// ("potfile:<id>"), ephemeral/filtered wordlists (GH #40) and refs whose
// wordlist no longer resolves are dropped and reported; global wordlists pass
// through in order, deduplicated. It never returns nil IDs.
func sanitizeCloneWordlists(ctx context.Context, ids models.IDArray, store wordlist.WordlistStore) (models.IDArray, []string) {
	kept := make(models.IDArray, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	var dropped []string

	drop := func(ref, reason string) {
		dropped = append(dropped, fmt.Sprintf("%s (%s)", ref, reason))
	}

	for _, ref := range ids {
		switch {
		case strings.HasPrefix(ref, "client:"):
			drop(ref, "client-specific wordlists cannot be saved in a preset")
			continue
		case strings.HasPrefix(ref, "potfile:"):
			drop(ref, "client potfiles cannot be saved in a preset")
			continue
		}

		id, err := strconv.Atoi(strings.TrimSpace(ref))
		if err != nil {
			drop(ref, "not a global wordlist ID")
			continue
		}
		wl, err := store.GetWordlist(ctx, id)
		if err != nil || wl == nil {
			drop(ref, "wordlist no longer exists")
			continue
		}
		// Filtered/ephemeral wordlists are job-scoped derivatives (GH #40):
		// the filter itself is not a preset field, and ephemeral records are
		// owned by the source job and swept when it goes away. Always drop,
		// even when the record still exists, so the preset never references a
		// wordlist that is guaranteed to disappear.
		if wl.IsEphemeral || wl.FilterSpec != nil || wl.ParentWordlistID != nil {
			drop(ref, "ephemeral filtered wordlists cannot be saved in a preset")
			continue
		}
		if seen[ref] {
			continue
		}
		seen[ref] = true
		kept = append(kept, ref)
	}
	return kept, dropped
}

// clonePresetWordlistError checks the attack-mode wordlist requirement against
// the pruned list, so a preset is never created with an attack it cannot run.
// It returns an empty string when the config is satisfiable.
func clonePresetWordlistError(attackMode models.AttackMode, kept models.IDArray, dropped []string) string {
	requiresWordlists := map[models.AttackMode]int{
		models.AttackModeStraight:           1,
		models.AttackModeCombination:        2,
		models.AttackModeHybridWordlistMask: 1,
		models.AttackModeHybridMaskWordlist: 1,
	}
	need, ok := requiresWordlists[attackMode]
	if !ok || len(kept) >= need {
		return ""
	}
	reason := "not enough reusable global wordlists remain"
	if len(dropped) > 0 {
		reason = "the client-specific and ephemeral wordlists were dropped: " + strings.Join(dropped, "; ")
	}
	return fmt.Sprintf("This attack needs %d global wordlist(s) but the job config has %d after pruning for preset storage: %s", need, len(kept), reason)
}

// normalizeCloneSide normalizes the loose fields the duplicate match compares,
// so semantically identical configs match regardless of how they were stored.
func normalizeCloneSide(mode string, binaryVersion string) (string, string) {
	if mode == "" {
		mode = "off"
	}
	if binaryVersion == "" {
		binaryVersion = "default"
	}
	return mode, binaryVersion
}

// idArrayEqual compares two ID arrays as sets: equal membership in any order.
func idArrayEqual(a, b models.IDArray) bool {
	if len(a) != len(b) {
		return false
	}
	x := append([]string(nil), a...)
	y := append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

// customCharsetsEqual compares inline charset maps, treating nil and empty as
// the same "no inline charsets" state.
func customCharsetsEqual(a, b models.CustomCharsets) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		bv, ok := b[k]
		if !ok || v != bv {
			return false
		}
	}
	return true
}

// customCharsetFilesEqual compares file charset references by slot and charset
// file ID: the ID identifies the .hcchr content a preset would ship to agents.
func customCharsetFilesEqual(a, b models.CustomCharsetFiles) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || va.ID != vb.ID {
			return false
		}
	}
	return true
}

// presetConfigsMatch reports whether two presets are configurationally the
// same for duplicate detection (GH #169): the meaningful attack fields only.
// Name, priority, max_agents, chunk size, hash type and the cloud/scheduling
// knobs are deliberately excluded: two presets that run the same attack are
// duplicates even when they differ in how they are scheduled or labeled.
func presetConfigsMatch(a, b models.PresetJob) bool {
	if a.AttackMode != b.AttackMode {
		return false
	}
	if a.Mask != b.Mask {
		return false
	}
	if !idArrayEqual(a.WordlistIDs, b.WordlistIDs) {
		return false
	}
	if !idArrayEqual(a.RuleIDs, b.RuleIDs) {
		return false
	}
	aMode, aBinary := normalizeCloneSide(a.IncrementMode, a.BinaryVersion)
	bMode, bBinary := normalizeCloneSide(b.IncrementMode, b.BinaryVersion)
	if aMode != bMode {
		return false
	}
	if aMode != "off" {
		incPtr := func(p *int) int {
			if p == nil {
				return -1
			}
			return *p
		}
		if incPtr(a.IncrementMin) != incPtr(b.IncrementMin) || incPtr(a.IncrementMax) != incPtr(b.IncrementMax) {
			return false
		}
	}
	if !customCharsetsEqual(a.CustomCharsets, b.CustomCharsets) {
		return false
	}
	if !customCharsetFilesEqual(a.CustomCharsetFiles, b.CustomCharsetFiles) {
		return false
	}
	if a.HexCharset != b.HexCharset {
		return false
	}
	if string(models.NormalizeEngine(a.Engine)) != string(models.NormalizeEngine(b.Engine)) {
		return false
	}
	if a.EngineOptions.JohnCompute != b.EngineOptions.JohnCompute {
		return false
	}
	if aBinary != bBinary {
		return false
	}
	return true
}

// findMatchingPreset returns the first existing preset whose attack config
// matches params, or nil. Existing presets are scanned in list order (name
// order), so the match reported to the user is deterministic.
func findMatchingPreset(params models.PresetJob, existing []models.PresetJob) *models.PresetJob {
	for i := range existing {
		if presetConfigsMatch(params, existing[i]) {
			return &existing[i]
		}
	}
	return nil
}

// CreatePresetJobFromClone handles POST /api/admin/preset-jobs/from-clone
// (GH #169). It saves the attack config of a cloned job (possibly edited by
// the user in the clone dialog) as a named preset.
//
// Compared to the plain preset create endpoint this path additionally:
//   - rejects association attacks (-a 9), which cannot be a preset;
//   - prunes client-specific and ephemeral wordlist refs, reporting the drops;
//   - rejects configs whose attack becomes unsatisfiable after pruning;
//   - rejects a config that duplicates an existing preset (409, naming it).
func (h *AdminJobsHandler) CreatePresetJobFromClone(w http.ResponseWriter, r *http.Request) {
	var req clonePresetRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondWithError(w, http.StatusBadRequest, "Invalid request payload")
		return
	}

	job := req.PresetJob

	// Association attacks map 1:1 to a hashlist via their association
	// wordlist; preset_jobs has no such column, so they cannot translate.
	if job.AttackMode == models.AttackModeAssociation {
		httputil.RespondWithError(w, http.StatusBadRequest,
			"Association attacks cannot be saved as a preset: the association wordlist is specific to a single hashlist")
		return
	}

	// Prune everything a preset cannot reference, before any validation.
	kept, dropped := sanitizeCloneWordlists(r.Context(), job.WordlistIDs, h.wordlistStore)
	job.WordlistIDs = kept

	if msg := clonePresetWordlistError(job.AttackMode, kept, dropped); msg != "" {
		httputil.RespondWithError(w, http.StatusBadRequest, msg)
		return
	}

	// Validate additional args if provided (same rule as the plain create path).
	if job.AdditionalArgs != nil && *job.AdditionalArgs != "" {
		if err := services.ValidateAdditionalArgs(*job.AdditionalArgs); err != nil {
			httputil.RespondWithError(w, http.StatusBadRequest, fmt.Sprintf("Invalid additional arguments: %v", err))
			return
		}
	}

	// Resolve file charset IDs to full references (same as the plain create path).
	if len(req.CustomCharsetFileIDs) > 0 {
		charsetFiles, err := h.resolveCharsetFileIDs(r.Context(), req.CustomCharsetFileIDs)
		if err != nil {
			httputil.RespondWithError(w, http.StatusBadRequest, err.Error())
			return
		}
		job.CustomCharsetFiles = charsetFiles
	}

	if msg := h.hexCharsetError(job); msg != "" {
		httputil.RespondWithError(w, http.StatusBadRequest, msg)
		return
	}

	// Duplicate detection: a config that already exists as a preset is refused
	// with 409 so the UI can name the match instead of silently stacking an
	// identical preset under a different name.
	existing, err := h.presetJobService.ListPresetJobs(r.Context())
	if err != nil {
		debug.Error("Error listing preset jobs for duplicate check: %v", err)
		httputil.RespondWithError(w, http.StatusInternalServerError, "Failed to check existing presets")
		return
	}
	if match := findMatchingPreset(job, existing); match != nil {
		httputil.RespondWithJSON(w, http.StatusConflict, clonePresetConflict{
			Error:          fmt.Sprintf("This configuration already matches preset %q", match.Name),
			MatchingPreset: presetRef{ID: match.ID.String(), Name: match.Name},
		})
		return
	}

	createdJob, err := h.presetJobService.CreatePresetJob(r.Context(), job)
	if err != nil {
		if errors.Is(err, services.ErrPresetValidation) {
			httputil.RespondWithError(w, http.StatusBadRequest, err.Error())
			return
		}
		debug.Error("Error creating preset job from clone: %v", err)
		httputil.RespondWithError(w, http.StatusInternalServerError, fmt.Sprintf("Failed to create preset job: %v", err))
		return
	}

	if dropped == nil {
		dropped = []string{}
	}
	httputil.RespondWithJSON(w, http.StatusCreated, clonePresetResponse{
		Preset:           createdJob,
		DroppedWordlists: dropped,
	})
}
