package repository

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// PresetJobRepository defines the interface for interacting with preset_jobs.
type PresetJobRepository interface {
	Create(ctx context.Context, params models.PresetJob) (*models.PresetJob, error)
	GetByID(ctx context.Context, id uuid.UUID) (*models.PresetJob, error)
	GetByName(ctx context.Context, name string) (*models.PresetJob, error)
	List(ctx context.Context) ([]models.PresetJob, error)
	Update(ctx context.Context, id uuid.UUID, params models.PresetJob) (*models.PresetJob, error)
	Delete(ctx context.Context, id uuid.UUID) error
	ListFormData(ctx context.Context) (*PresetJobFormData, error)
	// Deletion impact methods
	GetByWordlistID(ctx context.Context, wordlistID string) ([]models.PresetJob, error)
	GetByRuleID(ctx context.Context, ruleID string) ([]models.PresetJob, error)
	DeleteByIDs(ctx context.Context, ids []uuid.UUID) error
}

// PresetJobFormData holds lists needed for preset job forms.
type PresetJobFormData struct {
	Wordlists      []models.WordlistBasic      `json:"wordlists"`
	Rules          []models.RuleBasic          `json:"rules"`
	BinaryVersions []models.BinaryVersionBasic `json:"binary_versions"`
}

// presetJobRepository implements PresetJobRepository.
type presetJobRepository struct {
	db *sql.DB
}

// NewPresetJobRepository creates a new repository for preset jobs.
func NewPresetJobRepository(db *sql.DB) PresetJobRepository {
	return &presetJobRepository{db: db}
}

// Create inserts a new preset job into the database.
func (r *presetJobRepository) Create(ctx context.Context, params models.PresetJob) (*models.PresetJob, error) {
	query := `
		INSERT INTO preset_jobs (
			name, wordlist_ids, rule_ids, attack_mode, priority,
			chunk_size_seconds, status_updates_enabled,
			allow_high_priority_override, binary_version, mask, custom_charsets, custom_charset_files, hex_charset, keyspace,
			effective_keyspace, is_accurate_keyspace, multiplication_factor,
			max_agents, increment_mode, increment_min, increment_max,
			cloud_burst_enabled, cloud_max_instances, cloud_allow_community_hosts,
			engine, engine_options
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26)
		RETURNING id, name, wordlist_ids, rule_ids, attack_mode, priority, chunk_size_seconds,
				  status_updates_enabled, allow_high_priority_override,
				  binary_version, mask, custom_charsets, custom_charset_files, hex_charset, keyspace, effective_keyspace, is_accurate_keyspace, multiplication_factor,
				  max_agents, increment_mode, increment_min, increment_max, cloud_burst_enabled, cloud_max_instances, cloud_allow_community_hosts, engine, engine_options, created_at, updated_at`

	row := r.db.QueryRowContext(ctx, query,
		params.Name, params.WordlistIDs, params.RuleIDs, params.AttackMode, params.Priority,
		params.ChunkSizeSeconds, params.StatusUpdatesEnabled,
		params.AllowHighPriorityOverride, params.BinaryVersion, params.Mask, params.CustomCharsets, params.CustomCharsetFiles, params.HexCharset, params.Keyspace,
		params.EffectiveKeyspace, params.IsAccurateKeyspace, params.MultiplicationFactor,
		params.MaxAgents, params.IncrementMode, params.IncrementMin, params.IncrementMax,
		params.CloudBurstEnabled, params.CloudMaxInstances, params.CloudAllowCommunityHosts,
		models.NormalizeEngine(params.Engine), params.EngineOptions,
	)

	var created models.PresetJob
	err := row.Scan(
		&created.ID, &created.Name, &created.WordlistIDs, &created.RuleIDs, &created.AttackMode, &created.Priority,
		&created.ChunkSizeSeconds, &created.StatusUpdatesEnabled,
		&created.AllowHighPriorityOverride, &created.BinaryVersion, &created.Mask, &created.CustomCharsets, &created.CustomCharsetFiles, &created.HexCharset, &created.Keyspace,
		&created.EffectiveKeyspace, &created.IsAccurateKeyspace, &created.MultiplicationFactor,
		&created.MaxAgents, &created.IncrementMode, &created.IncrementMin, &created.IncrementMax,
		&created.CloudBurstEnabled, &created.CloudMaxInstances, &created.CloudAllowCommunityHosts,
		&created.Engine, &created.EngineOptions,
		&created.CreatedAt, &created.UpdatedAt,
	)
	if err != nil {
		debug.Error("Error creating preset job: %v", err)
		return nil, fmt.Errorf("error creating preset job: %w", err)
	}
	return &created, nil
}

// GetByID retrieves a preset job by its UUID.
func (r *presetJobRepository) GetByID(ctx context.Context, id uuid.UUID) (*models.PresetJob, error) {
	query := `
		SELECT
			id, name, wordlist_ids, rule_ids, attack_mode, priority, chunk_size_seconds,
			status_updates_enabled, allow_high_priority_override,
			binary_version, mask, custom_charsets, custom_charset_files, hex_charset, keyspace, effective_keyspace, is_accurate_keyspace, multiplication_factor,
			max_agents, increment_mode, increment_min, increment_max, cloud_burst_enabled, cloud_max_instances, cloud_allow_community_hosts, engine, engine_options, created_at, updated_at
		FROM preset_jobs WHERE id = $1 LIMIT 1`

	row := r.db.QueryRowContext(ctx, query, id)
	var job models.PresetJob
	err := row.Scan(
		&job.ID, &job.Name, &job.WordlistIDs, &job.RuleIDs, &job.AttackMode, &job.Priority,
		&job.ChunkSizeSeconds, &job.StatusUpdatesEnabled,
		&job.AllowHighPriorityOverride, &job.BinaryVersion, &job.Mask, &job.CustomCharsets, &job.CustomCharsetFiles, &job.HexCharset, &job.Keyspace,
		&job.EffectiveKeyspace, &job.IsAccurateKeyspace, &job.MultiplicationFactor,
		&job.MaxAgents, &job.IncrementMode, &job.IncrementMin, &job.IncrementMax,
		&job.CloudBurstEnabled, &job.CloudMaxInstances, &job.CloudAllowCommunityHosts,
		&job.Engine, &job.EngineOptions,
		&job.CreatedAt, &job.UpdatedAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("preset job not found: %w", ErrNotFound)
		}
		debug.Error("Error getting preset job by ID %s: %v", id, err)
		return nil, fmt.Errorf("error getting preset job by ID: %w", err)
	}
	return &job, nil
}

// GetByName retrieves a preset job by its name.
func (r *presetJobRepository) GetByName(ctx context.Context, name string) (*models.PresetJob, error) {
	query := `
		SELECT
			id, name, wordlist_ids, rule_ids, attack_mode, priority, chunk_size_seconds,
			status_updates_enabled, allow_high_priority_override,
			binary_version, mask, custom_charsets, custom_charset_files, hex_charset, keyspace, effective_keyspace, is_accurate_keyspace, multiplication_factor,
			max_agents, increment_mode, increment_min, increment_max, cloud_burst_enabled, cloud_max_instances, cloud_allow_community_hosts, engine, engine_options, created_at, updated_at
		FROM preset_jobs WHERE name = $1 LIMIT 1`

	row := r.db.QueryRowContext(ctx, query, name)
	var job models.PresetJob
	err := row.Scan(
		&job.ID, &job.Name, &job.WordlistIDs, &job.RuleIDs, &job.AttackMode, &job.Priority,
		&job.ChunkSizeSeconds, &job.StatusUpdatesEnabled,
		&job.AllowHighPriorityOverride, &job.BinaryVersion, &job.Mask, &job.CustomCharsets, &job.CustomCharsetFiles, &job.HexCharset, &job.Keyspace,
		&job.EffectiveKeyspace, &job.IsAccurateKeyspace, &job.MultiplicationFactor,
		&job.MaxAgents, &job.IncrementMode, &job.IncrementMin, &job.IncrementMax,
		&job.CloudBurstEnabled, &job.CloudMaxInstances, &job.CloudAllowCommunityHosts,
		&job.Engine, &job.EngineOptions,
		&job.CreatedAt, &job.UpdatedAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("preset job not found: %w", ErrNotFound)
		}
		debug.Error("Error getting preset job by name %s: %v", name, err)
		return nil, fmt.Errorf("error getting preset job by name: %w", err)
	}
	return &job, nil
}

// List retrieves all preset jobs, potentially joining with binary_versions.
func (r *presetJobRepository) List(ctx context.Context) ([]models.PresetJob, error) {
	query := `
		SELECT
			pj.id, pj.name, pj.wordlist_ids, pj.rule_ids, pj.attack_mode, pj.priority,
			pj.chunk_size_seconds, pj.status_updates_enabled,
			pj.allow_high_priority_override, pj.binary_version, pj.mask, pj.custom_charsets, pj.custom_charset_files, pj.hex_charset, pj.keyspace,
			pj.effective_keyspace, pj.is_accurate_keyspace, pj.multiplication_factor,
			pj.max_agents, pj.increment_mode, pj.increment_min, pj.increment_max,
			pj.cloud_burst_enabled, pj.cloud_max_instances, pj.cloud_allow_community_hosts,
			pj.engine, pj.engine_options,
			pj.created_at, pj.updated_at,
			pj.binary_version as binary_version_name
		FROM preset_jobs pj
		ORDER BY pj.name` // TODO: Add pagination/sorting

	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		debug.Error("Error listing preset jobs: %v", err)
		return nil, fmt.Errorf("error listing preset jobs: %w", err)
	}
	defer rows.Close()

	jobs := []models.PresetJob{}
	for rows.Next() {
		var job models.PresetJob
		var binaryVersionName sql.NullString
		if err := rows.Scan(
			&job.ID, &job.Name, &job.WordlistIDs, &job.RuleIDs, &job.AttackMode, &job.Priority,
			&job.ChunkSizeSeconds, &job.StatusUpdatesEnabled,
			&job.AllowHighPriorityOverride, &job.BinaryVersion, &job.Mask, &job.CustomCharsets, &job.CustomCharsetFiles, &job.HexCharset, &job.Keyspace,
			&job.EffectiveKeyspace, &job.IsAccurateKeyspace, &job.MultiplicationFactor,
			&job.MaxAgents, &job.IncrementMode, &job.IncrementMin, &job.IncrementMax,
			&job.CloudBurstEnabled, &job.CloudMaxInstances, &job.CloudAllowCommunityHosts,
			&job.Engine, &job.EngineOptions,
			&job.CreatedAt, &job.UpdatedAt,
			&binaryVersionName,
		); err != nil {
			debug.Error("Error scanning preset job row: %v", err)
			return nil, fmt.Errorf("error scanning preset job row: %w", err)
		}
		if binaryVersionName.Valid {
			job.BinaryVersionName = binaryVersionName.String
		}
		jobs = append(jobs, job)
	}

	if err = rows.Err(); err != nil {
		debug.Error("Error iterating preset job rows: %v", err)
		return nil, fmt.Errorf("error iterating preset job rows: %w", err)
	}

	return jobs, nil
}

// Update modifies an existing preset job.
func (r *presetJobRepository) Update(ctx context.Context, id uuid.UUID, params models.PresetJob) (*models.PresetJob, error) {
	query := `
		UPDATE preset_jobs
		SET
			name = $2,
			wordlist_ids = $3,
			rule_ids = $4,
			attack_mode = $5,
			priority = $6,
			chunk_size_seconds = $7,
			status_updates_enabled = $8,
			allow_high_priority_override = $9,
			binary_version = $10,
			mask = $11,
			custom_charsets = $12,
			custom_charset_files = $13,
			hex_charset = $14,
			keyspace = $15,
			effective_keyspace = $16,
			is_accurate_keyspace = $17,
			multiplication_factor = $18,
			max_agents = $19,
			increment_mode = $20,
			increment_min = $21,
			increment_max = $22,
			cloud_burst_enabled = $23,
			cloud_max_instances = $24,
			cloud_allow_community_hosts = $25,
			engine = $26,
			engine_options = $27,
			updated_at = NOW()
		WHERE id = $1
		RETURNING id, name, wordlist_ids, rule_ids, attack_mode, priority, chunk_size_seconds,
				  status_updates_enabled, allow_high_priority_override,
				  binary_version, mask, custom_charsets, custom_charset_files, hex_charset, keyspace, effective_keyspace, is_accurate_keyspace, multiplication_factor,
				  max_agents, increment_mode, increment_min, increment_max, cloud_burst_enabled, cloud_max_instances, cloud_allow_community_hosts, engine, engine_options, created_at, updated_at`

	row := r.db.QueryRowContext(ctx, query,
		id, params.Name, params.WordlistIDs, params.RuleIDs, params.AttackMode, params.Priority,
		params.ChunkSizeSeconds, params.StatusUpdatesEnabled,
		params.AllowHighPriorityOverride, params.BinaryVersion, params.Mask, params.CustomCharsets, params.CustomCharsetFiles, params.HexCharset, params.Keyspace,
		params.EffectiveKeyspace, params.IsAccurateKeyspace, params.MultiplicationFactor,
		params.MaxAgents, params.IncrementMode, params.IncrementMin, params.IncrementMax,
		params.CloudBurstEnabled, params.CloudMaxInstances, params.CloudAllowCommunityHosts,
		models.NormalizeEngine(params.Engine), params.EngineOptions,
	)

	var updated models.PresetJob
	err := row.Scan(
		&updated.ID, &updated.Name, &updated.WordlistIDs, &updated.RuleIDs, &updated.AttackMode, &updated.Priority,
		&updated.ChunkSizeSeconds, &updated.StatusUpdatesEnabled,
		&updated.AllowHighPriorityOverride, &updated.BinaryVersion, &updated.Mask, &updated.CustomCharsets, &updated.CustomCharsetFiles, &updated.HexCharset, &updated.Keyspace,
		&updated.EffectiveKeyspace, &updated.IsAccurateKeyspace, &updated.MultiplicationFactor,
		&updated.MaxAgents, &updated.IncrementMode, &updated.IncrementMin, &updated.IncrementMax,
		&updated.CloudBurstEnabled, &updated.CloudMaxInstances, &updated.CloudAllowCommunityHosts,
		&updated.Engine, &updated.EngineOptions,
		&updated.CreatedAt, &updated.UpdatedAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("preset job not found for update: %w", ErrNotFound)
		}
		debug.Error("Error updating preset job %s: %v", id, err)
		return nil, fmt.Errorf("error updating preset job: %w", err)
	}
	return &updated, nil
}

// Delete removes a preset job from the database.
func (r *presetJobRepository) Delete(ctx context.Context, id uuid.UUID) error {
	query := `DELETE FROM preset_jobs WHERE id = $1`
	result, err := r.db.ExecContext(ctx, query, id)
	if err != nil {
		debug.Error("Error deleting preset job %s: %v", id, err)
		return fmt.Errorf("error deleting preset job: %w", err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		debug.Warning("Could not get rows affected after deleting preset job %s: %v", id, err)
	} else if rowsAffected == 0 {
		return fmt.Errorf("preset job not found for deletion: %w", ErrNotFound)
	}
	return nil
}

// ListFormData retrieves necessary lists for creating/editing preset jobs.
func (r *presetJobRepository) ListFormData(ctx context.Context) (*PresetJobFormData, error) {
	formData := &PresetJobFormData{}
	var err error
	var rows *sql.Rows

	// Fetch Wordlists (exclude ephemeral __eph__ job-scoped filtered wordlists, GH #40)
	wordlistQuery := `SELECT id, name FROM wordlists WHERE is_ephemeral = false ORDER BY name`
	rows, err = r.db.QueryContext(ctx, wordlistQuery)
	if err != nil {
		debug.Error("Error fetching wordlists for form data: %v", err)
		return nil, fmt.Errorf("error fetching wordlists: %w", err)
	}
	for rows.Next() {
		var w models.WordlistBasic
		if scanErr := rows.Scan(&w.ID, &w.Name); scanErr != nil {
			rows.Close()
			debug.Error("Error scanning wordlist row: %v", scanErr)
			return nil, fmt.Errorf("error scanning wordlist: %w", scanErr)
		}
		formData.Wordlists = append(formData.Wordlists, w)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		debug.Error("Error iterating wordlist rows: %v", err)
		return nil, fmt.Errorf("error iterating wordlists: %w", err)
	}
	rows.Close()

	// Fetch Rules. rule_type lets the form filter the rule list by the selected
	// engine (hashcat vs john).
	ruleQuery := `SELECT id, name, rule_type FROM rules ORDER BY name`
	rows, err = r.db.QueryContext(ctx, ruleQuery)
	if err != nil {
		debug.Error("Error fetching rules for form data: %v", err)
		return nil, fmt.Errorf("error fetching rules: %w", err)
	}
	for rows.Next() {
		var rule models.RuleBasic
		if scanErr := rows.Scan(&rule.ID, &rule.Name, &rule.RuleType); scanErr != nil {
			rows.Close()
			debug.Error("Error scanning rule row: %v", scanErr)
			return nil, fmt.Errorf("error scanning rule: %w", scanErr)
		}
		formData.Rules = append(formData.Rules, rule)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		debug.Error("Error iterating rule rows: %v", err)
		return nil, fmt.Errorf("error iterating rules: %w", err)
	}
	rows.Close()

	// Fetch Binary Versions (ordered by is_default DESC to put default first).
	// Every type is returned (this list only feeds UI dropdowns, never
	// pattern resolution); binary_type lets the UI filter by engine. Note
	// is_default is per type, so with John binaries registered there can be
	// one default per type.
	binaryQuery := `SELECT id, file_name as name, is_default, binary_type FROM binary_versions WHERE is_active = true AND verification_status = 'verified' ORDER BY is_default DESC, file_name`
	rows, err = r.db.QueryContext(ctx, binaryQuery)
	if err != nil {
		debug.Error("Error fetching binary versions for form data: %v", err)
		return nil, fmt.Errorf("error fetching binary versions: %w", err)
	}
	for rows.Next() {
		var bv models.BinaryVersionBasic
		if scanErr := rows.Scan(&bv.ID, &bv.Name, &bv.IsDefault, &bv.BinaryType); scanErr != nil {
			rows.Close()
			debug.Error("Error scanning binary version row: %v", scanErr)
			return nil, fmt.Errorf("error scanning binary version: %w", scanErr)
		}
		formData.BinaryVersions = append(formData.BinaryVersions, bv)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		debug.Error("Error iterating binary version rows: %v", err)
		return nil, fmt.Errorf("error iterating binary versions: %w", err)
	}
	rows.Close()

	return formData, nil
}

// GetByWordlistID retrieves all preset jobs that use a specific wordlist ID.
func (r *presetJobRepository) GetByWordlistID(ctx context.Context, wordlistID string) ([]models.PresetJob, error) {
	query := `
		SELECT
			id, name, wordlist_ids, rule_ids, attack_mode, priority, chunk_size_seconds,
			status_updates_enabled, allow_high_priority_override,
			binary_version, mask, custom_charsets, custom_charset_files, hex_charset, keyspace, effective_keyspace, is_accurate_keyspace, multiplication_factor,
			max_agents, increment_mode, increment_min, increment_max, cloud_burst_enabled, cloud_max_instances, cloud_allow_community_hosts, engine, engine_options, created_at, updated_at
		FROM preset_jobs
		WHERE wordlist_ids ? $1`

	rows, err := r.db.QueryContext(ctx, query, wordlistID)
	if err != nil {
		debug.Error("Error getting preset jobs by wordlist ID %s: %v", wordlistID, err)
		return nil, fmt.Errorf("error getting preset jobs by wordlist ID: %w", err)
	}
	defer rows.Close()

	jobs := []models.PresetJob{}
	for rows.Next() {
		var job models.PresetJob
		if err := rows.Scan(
			&job.ID, &job.Name, &job.WordlistIDs, &job.RuleIDs, &job.AttackMode, &job.Priority,
			&job.ChunkSizeSeconds, &job.StatusUpdatesEnabled,
			&job.AllowHighPriorityOverride, &job.BinaryVersion, &job.Mask, &job.CustomCharsets, &job.CustomCharsetFiles, &job.HexCharset, &job.Keyspace,
			&job.EffectiveKeyspace, &job.IsAccurateKeyspace, &job.MultiplicationFactor,
			&job.MaxAgents, &job.IncrementMode, &job.IncrementMin, &job.IncrementMax,
			&job.CloudBurstEnabled, &job.CloudMaxInstances, &job.CloudAllowCommunityHosts,
			&job.Engine, &job.EngineOptions,
			&job.CreatedAt, &job.UpdatedAt,
		); err != nil {
			debug.Error("Error scanning preset job row: %v", err)
			return nil, fmt.Errorf("error scanning preset job row: %w", err)
		}
		jobs = append(jobs, job)
	}

	if err = rows.Err(); err != nil {
		debug.Error("Error iterating preset job rows: %v", err)
		return nil, fmt.Errorf("error iterating preset job rows: %w", err)
	}

	return jobs, nil
}

// GetByRuleID retrieves all preset jobs that use a specific rule ID.
func (r *presetJobRepository) GetByRuleID(ctx context.Context, ruleID string) ([]models.PresetJob, error) {
	query := `
		SELECT
			id, name, wordlist_ids, rule_ids, attack_mode, priority, chunk_size_seconds,
			status_updates_enabled, allow_high_priority_override,
			binary_version, mask, custom_charsets, custom_charset_files, hex_charset, keyspace, effective_keyspace, is_accurate_keyspace, multiplication_factor,
			max_agents, increment_mode, increment_min, increment_max, cloud_burst_enabled, cloud_max_instances, cloud_allow_community_hosts, engine, engine_options, created_at, updated_at
		FROM preset_jobs
		WHERE rule_ids ? $1`

	rows, err := r.db.QueryContext(ctx, query, ruleID)
	if err != nil {
		debug.Error("Error getting preset jobs by rule ID %s: %v", ruleID, err)
		return nil, fmt.Errorf("error getting preset jobs by rule ID: %w", err)
	}
	defer rows.Close()

	jobs := []models.PresetJob{}
	for rows.Next() {
		var job models.PresetJob
		if err := rows.Scan(
			&job.ID, &job.Name, &job.WordlistIDs, &job.RuleIDs, &job.AttackMode, &job.Priority,
			&job.ChunkSizeSeconds, &job.StatusUpdatesEnabled,
			&job.AllowHighPriorityOverride, &job.BinaryVersion, &job.Mask, &job.CustomCharsets, &job.CustomCharsetFiles, &job.HexCharset, &job.Keyspace,
			&job.EffectiveKeyspace, &job.IsAccurateKeyspace, &job.MultiplicationFactor,
			&job.MaxAgents, &job.IncrementMode, &job.IncrementMin, &job.IncrementMax,
			&job.CloudBurstEnabled, &job.CloudMaxInstances, &job.CloudAllowCommunityHosts,
			&job.Engine, &job.EngineOptions,
			&job.CreatedAt, &job.UpdatedAt,
		); err != nil {
			debug.Error("Error scanning preset job row: %v", err)
			return nil, fmt.Errorf("error scanning preset job row: %w", err)
		}
		jobs = append(jobs, job)
	}

	if err = rows.Err(); err != nil {
		debug.Error("Error iterating preset job rows: %v", err)
		return nil, fmt.Errorf("error iterating preset job rows: %w", err)
	}

	return jobs, nil
}

// DeleteByIDs deletes multiple preset jobs by their IDs.
func (r *presetJobRepository) DeleteByIDs(ctx context.Context, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}

	query := `DELETE FROM preset_jobs WHERE id = ANY($1::uuid[])`
	result, err := r.db.ExecContext(ctx, query, pq.Array(ids))
	if err != nil {
		debug.Error("Error deleting preset jobs by IDs: %v", err)
		return fmt.Errorf("error deleting preset jobs: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		debug.Warning("Could not get rows affected after deleting preset jobs: %v", err)
	} else {
		debug.Info("Deleted %d preset jobs", rowsAffected)
	}

	return nil
}
