package jobs

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

// CloneSourceHashlist carries the hashlist context the create-job dialog needs
// (CreateJobDialog receives hashTypeId / hasMixedWorkFactors / totalHashes as
// props, none of which appear on a JobSummary).
type CloneSourceHashlist struct {
	ID                  int64  `json:"id"`
	Name                string `json:"name"`
	HashTypeID          int    `json:"hash_type_id"`
	HasMixedWorkFactors bool   `json:"has_mixed_work_factors"`
	TotalHashes         int    `json:"total_hashes"`
}

// CloneCustomJob mirrors the custom_job field set of the
// POST /api/hashlists/{id}/create-job payload, so the frontend can prefill the
// custom-job form with a source job's configuration and submit it through the
// unmodified create path.
//
// Wordlist and rule IDs are re-expressed in the create-form convention:
// global wordlists as numeric ID strings, client wordlists as "client:<uuid>"
// and client potfiles as "potfile:<id>". job_executions stores them in exactly
// that convention, so the mapping is a verbatim round-trip (GH #156).
type CloneCustomJob struct {
	Name                      string                `json:"name"`
	AttackMode                int                   `json:"attack_mode"`
	WordlistIDs               []string              `json:"wordlist_ids"`
	RuleIDs                   []string              `json:"rule_ids"`
	Mask                      string                `json:"mask"`
	CustomCharsets            models.CustomCharsets `json:"custom_charsets,omitempty"`
	CustomCharsetFileIDs      map[string]string     `json:"custom_charset_file_ids,omitempty"`
	Priority                  int                   `json:"priority"`
	MaxAgents                 int                   `json:"max_agents"`
	BinaryVersion             string                `json:"binary_version"`
	AllowHighPriorityOverride bool                  `json:"allow_high_priority_override"`
	ChunkSizeSeconds          int                   `json:"chunk_size_seconds"`
	// IncrementMode is required by the create path (DB CHECK constraint). Rows
	// predating GH mask-increment support store an empty value, which reads as off.
	IncrementMode         string  `json:"increment_mode"`
	IncrementMin          *int    `json:"increment_min,omitempty"`
	IncrementMax          *int    `json:"increment_max,omitempty"`
	AssociationWordlistID *string `json:"association_wordlist_id,omitempty"`
	HexCharset            bool    `json:"hex_charset"`
	AdditionalArgs        *string `json:"additional_args,omitempty"`

	CloudBurstEnabled        bool `json:"cloud_burst_enabled"`
	CloudMaxInstances        *int `json:"cloud_max_instances,omitempty"`
	CloudAllowCommunityHosts bool `json:"cloud_allow_community_hosts"`

	// Engine is normalized (an empty DB value reads as hashcat) so the dialog's
	// engine selector matches. EngineOptions round-trips verbatim, preserving
	// john_compute for John jobs.
	Engine        string               `json:"engine"`
	EngineOptions models.EngineOptions `json:"engine_options"`
}

// CloneSourceResponse is the GET /api/jobs/{id}/clone-source payload.
type CloneSourceResponse struct {
	JobID      string              `json:"job_id"`
	JobName    string              `json:"job_name"`
	SourceKind string              `json:"source_kind"` // custom | preset | workflow
	Hashlist   CloneSourceHashlist `json:"hashlist"`
	CustomJob  CloneCustomJob      `json:"custom_job"`
}

// buildCloneCustomJob maps a job_executions row back into the create-form
// custom_job shape. It is a pure function of the row so the ID round-trip can
// be unit tested without a database.
func buildCloneCustomJob(job *models.JobExecution) CloneCustomJob {
	wordlistIDs := make([]string, 0, len(job.WordlistIDs))
	for _, id := range job.WordlistIDs {
		wordlistIDs = append(wordlistIDs, id)
	}
	ruleIDs := make([]string, 0, len(job.RuleIDs))
	for _, id := range job.RuleIDs {
		ruleIDs = append(ruleIDs, id)
	}

	// Inverse of the create path's charset-file resolution: the row stores full
	// file references per slot; the form wants just the charset file IDs.
	var charsetFileIDs map[string]string
	for slot, ref := range job.CustomCharsetFiles {
		if charsetFileIDs == nil {
			charsetFileIDs = make(map[string]string, len(job.CustomCharsetFiles))
		}
		charsetFileIDs[slot] = ref.ID
	}

	var assocID *string
	if job.AssociationWordlistID != nil {
		id := job.AssociationWordlistID.String()
		assocID = &id
	}

	incrementMode := job.IncrementMode
	if incrementMode == "" {
		incrementMode = "off"
	}

	return CloneCustomJob{
		Name:                      job.Name,
		AttackMode:                int(job.AttackMode),
		WordlistIDs:               wordlistIDs,
		RuleIDs:                   ruleIDs,
		Mask:                      job.Mask,
		CustomCharsets:            job.CustomCharsets,
		CustomCharsetFileIDs:      charsetFileIDs,
		Priority:                  job.Priority,
		MaxAgents:                 job.MaxAgents,
		BinaryVersion:             job.BinaryVersion,
		AllowHighPriorityOverride: job.AllowHighPriorityOverride,
		ChunkSizeSeconds:          job.ChunkSizeSeconds,
		IncrementMode:             incrementMode,
		IncrementMin:              job.IncrementMin,
		IncrementMax:              job.IncrementMax,
		AssociationWordlistID:     assocID,
		HexCharset:                job.HexCharset,
		AdditionalArgs:            job.AdditionalArgs,

		CloudBurstEnabled:        job.CloudBurstEnabled,
		CloudMaxInstances:        job.CloudMaxInstances,
		CloudAllowCommunityHosts: job.CloudAllowCommunityHosts,

		Engine:        string(models.NormalizeEngine(job.Engine)),
		EngineOptions: job.EngineOptions,
	}
}

// cloneSourceKind classifies where the job's configuration came from. Custom
// jobs have no preset; preset jobs created from a workflow step report their
// workflow via the enriched row.
func (h *UserJobsHandler) cloneSourceKind(ctx context.Context, job *models.JobExecution, jobID uuid.UUID) string {
	if job.PresetJobID == nil {
		return "custom"
	}
	if enriched, err := h.jobExecRepo.GetByIDWithUser(ctx, jobID); err == nil && enriched != nil && enriched.WorkflowID != nil {
		return "workflow"
	} else if err != nil {
		debug.Warning("Failed to resolve job references for %s: %v", jobID, err)
	}
	return "preset"
}

// GetJobCloneSource handles GET /api/jobs/{id}/clone-source (GH #156).
//
// It returns the source job's attack configuration in the create-job custom_job
// shape so the frontend can prefill the create dialog and let the user review,
// edit, and submit through the normal POST /api/hashlists/{id}/create-job path.
// No job is created here. Team access uses the same job-level check as
// GetJobDetail; the create path additionally enforces hashlist access via
// requireHashlistAccess at submission time.
func (h *UserJobsHandler) GetJobCloneSource(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vars := mux.Vars(r)

	jobID, err := uuid.Parse(vars["id"])
	if err != nil {
		http.Error(w, "Invalid job ID", http.StatusBadRequest)
		return
	}

	job, err := h.jobExecRepo.GetByID(ctx, jobID)
	if err != nil {
		debug.Error("Failed to get job %s: %v", jobID, err)
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}

	if !h.checkJobTeamAccess(w, ctx, jobID) {
		return
	}

	hashlist, err := h.hashlistRepo.GetByID(ctx, job.HashlistID)
	if err != nil {
		debug.Error("Failed to get hashlist %d for job %s: %v", job.HashlistID, jobID, err)
		http.Error(w, "Hashlist not found", http.StatusNotFound)
		return
	}

	response := CloneSourceResponse{
		JobID:      jobID.String(),
		JobName:    job.Name,
		SourceKind: h.cloneSourceKind(ctx, job, jobID),
		Hashlist: CloneSourceHashlist{
			ID:                  hashlist.ID,
			Name:                hashlist.Name,
			HashTypeID:          hashlist.HashTypeID,
			HasMixedWorkFactors: hashlist.HasMixedWorkFactors,
			TotalHashes:         hashlist.TotalHashes,
		},
		CustomJob: buildCloneCustomJob(job),
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(response); err != nil {
		debug.Error("Failed to encode clone-source response for job %s: %v", jobID, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
	}
}
