package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
)

// SystemSettingsRepository handles database operations for system settings.
type SystemSettingsRepository struct {
	db *db.DB
}

// NewSystemSettingsRepository creates a new instance of SystemSettingsRepository.
func NewSystemSettingsRepository(database *db.DB) *SystemSettingsRepository {
	return &SystemSettingsRepository{db: database}
}

// GetSetting retrieves a specific setting by its key.
func (r *SystemSettingsRepository) GetSetting(ctx context.Context, key string) (*models.SystemSetting, error) {
	query := `
		SELECT key, value, description, data_type, updated_at
		FROM system_settings
		WHERE key = $1`

	row := r.db.QueryRowContext(ctx, query, key)
	var setting models.SystemSetting
	err := row.Scan(
		&setting.Key,
		&setting.Value,
		&setting.Description,
		&setting.DataType,
		&setting.UpdatedAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("system setting with key '%s' not found: %w", key, ErrNotFound)
		}
		return nil, fmt.Errorf("failed to get system setting by key '%s': %w", key, err)
	}
	return &setting, nil
}

// SetSetting updates a specific setting's value by its key.
func (r *SystemSettingsRepository) SetSetting(ctx context.Context, key string, value *string) error {
	now := time.Now()
	query := `
		UPDATE system_settings
		SET value = $1, updated_at = $2
		WHERE key = $3`

	result, err := r.db.ExecContext(ctx, query, value, now, key)
	if err != nil {
		return fmt.Errorf("failed to set system setting '%s': %w", key, err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		debug.Warning("Could not get rows affected after updating system setting %s: %v", key, err)
	} else if rowsAffected == 0 {
		return fmt.Errorf("system setting with key '%s' not found for update: %w", key, ErrNotFound)
	}

	return nil
}

// GetAllSettings retrieves all system settings.
func (r *SystemSettingsRepository) GetAllSettings(ctx context.Context) ([]models.SystemSetting, error) {
	query := `
		SELECT key, value, description, data_type, updated_at
		FROM system_settings
		ORDER BY key ASC`

	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list system settings: %w", err)
	}
	defer rows.Close()

	var settings []models.SystemSetting
	for rows.Next() {
		var setting models.SystemSetting
		if err := rows.Scan(
			&setting.Key,
			&setting.Value,
			&setting.Description,
			&setting.DataType,
			&setting.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("failed to scan system setting row: %w", err)
		}
		settings = append(settings, setting)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating system setting rows: %w", err)
	}

	return settings, nil
}

// GetMaxJobPriority retrieves the maximum job priority setting as an integer.
func (r *SystemSettingsRepository) GetMaxJobPriority(ctx context.Context) (int, error) {
	setting, err := r.GetSetting(ctx, "max_job_priority")
	if err != nil {
		// Return default value if setting not found
		if err == ErrNotFound {
			return 1000, nil // Default max priority
		}
		return 0, err
	}

	if setting.Value == nil {
		return 1000, nil // Default if value is null
	}

	maxPriority, err := strconv.Atoi(*setting.Value)
	if err != nil {
		debug.Error("Invalid max_job_priority value in database: %s", *setting.Value)
		return 1000, nil // Return default on invalid value
	}

	return maxPriority, nil
}

// SetMaxJobPriority updates the maximum job priority setting.
func (r *SystemSettingsRepository) SetMaxJobPriority(ctx context.Context, maxPriority int) error {
	value := strconv.Itoa(maxPriority)
	return r.SetSetting(ctx, "max_job_priority", &value)
}

// GetMaxAgentsLimit retrieves the max_agents ceiling a user may request for a
// job (GH #126). 0 means "no limit" and is the default, so behaviour is
// unchanged until an admin raises it above zero.
func (r *SystemSettingsRepository) GetMaxAgentsLimit(ctx context.Context) (int, error) {
	setting, err := r.GetSetting(ctx, "max_agents_limit")
	if err != nil {
		if err == ErrNotFound {
			return 0, nil // Default: no limit
		}
		return 0, err
	}
	if setting.Value == nil {
		return 0, nil
	}
	limit, err := strconv.Atoi(*setting.Value)
	if err != nil {
		debug.Error("Invalid max_agents_limit value in database: %s", *setting.Value)
		return 0, nil // Fail open to the previous (no-limit) behaviour on a bad value
	}
	return limit, nil
}

// ResolveMaxAgents applies the max_agents_limit policy (GH #126) to a requested
// value and returns the value to persist, or an error to surface as HTTP 400.
//
// Policy (limit = max_agents_limit):
//   - requested < 0           -> error (invalid)
//   - limit <= 0              -> requested unchanged (enforcement disabled)
//   - requested == 0          -> clamped to limit (0 = "unlimited" is not allowed
//     once a ceiling exists; the job gets the ceiling)
//   - requested > limit       -> error (rejected so the caller learns the cap)
//   - 0 < requested <= limit  -> requested unchanged
func (r *SystemSettingsRepository) ResolveMaxAgents(ctx context.Context, requested int) (int, error) {
	if requested < 0 {
		return 0, fmt.Errorf("max_agents cannot be negative")
	}
	limit, err := r.GetMaxAgentsLimit(ctx)
	if err != nil {
		return 0, err
	}
	return ApplyMaxAgentsLimit(requested, limit)
}

// ApplyMaxAgentsLimit is the pure max_agents policy (GH #126), split out from
// ResolveMaxAgents so it can be unit-tested without a database. See
// ResolveMaxAgents for the policy description.
func ApplyMaxAgentsLimit(requested, limit int) (int, error) {
	if requested < 0 {
		return 0, fmt.Errorf("max_agents cannot be negative")
	}
	if limit <= 0 {
		return requested, nil
	}
	if requested == 0 {
		return limit, nil
	}
	if requested > limit {
		return 0, fmt.Errorf("max_agents %d exceeds the configured limit of %d", requested, limit)
	}
	return requested, nil
}

// UpdateSetting updates a specific setting's value by its key (alias for SetSetting with string value).
func (r *SystemSettingsRepository) UpdateSetting(ctx context.Context, key string, value string) error {
	return r.SetSetting(ctx, key, &value)
}

// GetSettingBool returns the setting's value parsed as a bool. Missing
// row, NULL value, or unparseable value all fall back to defaultValue.
// Only a non-nil DB error (other than ErrNotFound) is returned to the
// caller; everything else is handled silently with the default so that
// boot-time setting reads never break the calling code path.
//
// Accepts "true"/"false"/"1"/"0" (case-insensitive). Anything else
// falls through to defaultValue.
func (r *SystemSettingsRepository) GetSettingBool(ctx context.Context, key string, defaultValue bool) (bool, error) {
	setting, err := r.GetSetting(ctx, key)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return defaultValue, nil
		}
		return defaultValue, err
	}
	if setting.Value == nil {
		return defaultValue, nil
	}
	switch strings.ToLower(strings.TrimSpace(*setting.Value)) {
	case "true", "1":
		return true, nil
	case "false", "0":
		return false, nil
	default:
		debug.Warning("system setting %q has unparseable bool value %q; using default %v", key, *setting.Value, defaultValue)
		return defaultValue, nil
	}
}

// GetAgentDownloadSettings retrieves all agent download settings
func (r *SystemSettingsRepository) GetAgentDownloadSettings(ctx context.Context) (*models.AgentDownloadSettings, error) {
	query := `
		SELECT key, value
		FROM system_settings
		WHERE key LIKE 'agent_%'`

	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to get agent download settings: %w", err)
	}
	defer rows.Close()

	settings := models.GetDefaultAgentDownloadSettings()
	for rows.Next() {
		var key string
		var value *string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, fmt.Errorf("failed to scan agent setting row: %w", err)
		}

		if value == nil {
			continue
		}

		switch key {
		case "agent_max_concurrent_downloads":
			if val, err := strconv.Atoi(*value); err == nil {
				settings.MaxConcurrentDownloads = val
			}
		case "agent_download_timeout_minutes":
			if val, err := strconv.Atoi(*value); err == nil {
				settings.DownloadTimeoutMinutes = val
			}
		case "agent_download_retry_attempts":
			if val, err := strconv.Atoi(*value); err == nil {
				settings.DownloadRetryAttempts = val
			}
		case "agent_download_progress_interval_seconds":
			if val, err := strconv.Atoi(*value); err == nil {
				settings.ProgressIntervalSeconds = val
			}
		case "agent_download_chunk_size_mb":
			if val, err := strconv.Atoi(*value); err == nil {
				settings.ChunkSizeMB = val
			}
		}
	}

	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating agent setting rows: %w", err)
	}

	return &settings, nil
}

// GetHashlistBulkBatchSize retrieves the bulk batch size setting for hashlist uploads.
func (r *SystemSettingsRepository) GetHashlistBulkBatchSize(ctx context.Context) (int, error) {
	setting, err := r.GetSetting(ctx, "hashlist_bulk_batch_size")
	if err != nil {
		// Return default value if setting not found
		if err == ErrNotFound {
			return 100000, nil
		}
		return 0, err
	}

	if setting.Value == nil {
		return 100000, nil // Default if value is null
	}

	batchSize, err := strconv.Atoi(*setting.Value)
	if err != nil {
		debug.Error("Invalid hashlist_bulk_batch_size value in database: %s", *setting.Value)
		return 100000, nil // Return default on invalid value
	}

	return batchSize, nil
}

// GetHashlistIngestWorkers returns how many parallel workers bulk-import a hashlist
// during upload processing. Parsed hashes are hash-partitioned across the workers so
// each original_hash is owned by exactly one worker, which keeps the ON CONFLICT dedup
// and ref_count accounting correct and avoids cross-worker unique-index deadlocks.
// Tunable via the hashlist_ingest_workers setting; default 4, clamped to [1, 16] so it
// never exceeds the DB pool or oversaturates a small box.
func (r *SystemSettingsRepository) GetHashlistIngestWorkers(ctx context.Context) (int, error) {
	const def = 4
	setting, err := r.GetSetting(ctx, "hashlist_ingest_workers")
	if err != nil {
		if err == ErrNotFound {
			return def, nil
		}
		return def, err
	}
	if setting.Value == nil {
		return def, nil
	}
	n, err := strconv.Atoi(*setting.Value)
	if err != nil {
		debug.Error("Invalid hashlist_ingest_workers value in database: %s", *setting.Value)
		return def, nil
	}
	if n < 1 {
		n = 1
	}
	if n > 16 {
		n = 16
	}
	return n, nil
}

// UpdateAgentDownloadSettings updates all agent download settings
func (r *SystemSettingsRepository) UpdateAgentDownloadSettings(ctx context.Context, settings *models.AgentDownloadSettings) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback()

	// Update each setting
	settingMap := map[string]string{
		"agent_max_concurrent_downloads":           strconv.Itoa(settings.MaxConcurrentDownloads),
		"agent_download_timeout_minutes":           strconv.Itoa(settings.DownloadTimeoutMinutes),
		"agent_download_retry_attempts":            strconv.Itoa(settings.DownloadRetryAttempts),
		"agent_download_progress_interval_seconds": strconv.Itoa(settings.ProgressIntervalSeconds),
		"agent_download_chunk_size_mb":             strconv.Itoa(settings.ChunkSizeMB),
	}

	now := time.Now()
	query := `
		UPDATE system_settings
		SET value = $1, updated_at = $2
		WHERE key = $3`

	for key, value := range settingMap {
		if _, err := tx.ExecContext(ctx, query, value, now, key); err != nil {
			return fmt.Errorf("failed to update setting %s: %w", key, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}

// GetAgentUpdateSettings reads the agent auto-update settings, falling back to
// defaults for any missing/NULL/unparseable value.
func (r *SystemSettingsRepository) GetAgentUpdateSettings(ctx context.Context) (*models.AgentUpdateSettings, error) {
	query := `
		SELECT key, value
		FROM system_settings
		WHERE key IN (
			'agent_auto_update_enabled',
			'agent_update_max_concurrent',
			'agent_update_health_timeout_seconds',
			'agent_update_max_attempts'
		)`

	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to get agent update settings: %w", err)
	}
	defer rows.Close()

	settings := models.GetDefaultAgentUpdateSettings()
	for rows.Next() {
		var key string
		var value *string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, fmt.Errorf("failed to scan agent update setting row: %w", err)
		}
		if value == nil {
			continue
		}
		switch key {
		case "agent_auto_update_enabled":
			settings.AutoUpdateEnabled = strings.EqualFold(strings.TrimSpace(*value), "true") || strings.TrimSpace(*value) == "1"
		case "agent_update_max_concurrent":
			if val, err := strconv.Atoi(strings.TrimSpace(*value)); err == nil {
				settings.MaxConcurrent = val
			}
		case "agent_update_health_timeout_seconds":
			if val, err := strconv.Atoi(strings.TrimSpace(*value)); err == nil {
				settings.HealthTimeoutSeconds = val
			}
		case "agent_update_max_attempts":
			if val, err := strconv.Atoi(strings.TrimSpace(*value)); err == nil {
				settings.MaxAttempts = val
			}
		}
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating agent update setting rows: %w", err)
	}
	return &settings, nil
}

// UpdateAgentUpdateSettings writes the agent auto-update settings transactionally.
func (r *SystemSettingsRepository) UpdateAgentUpdateSettings(ctx context.Context, settings *models.AgentUpdateSettings) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback()

	settingMap := map[string]string{
		"agent_auto_update_enabled":           strconv.FormatBool(settings.AutoUpdateEnabled),
		"agent_update_max_concurrent":         strconv.Itoa(settings.MaxConcurrent),
		"agent_update_health_timeout_seconds": strconv.Itoa(settings.HealthTimeoutSeconds),
		"agent_update_max_attempts":           strconv.Itoa(settings.MaxAttempts),
	}

	now := time.Now()
	query := `
		UPDATE system_settings
		SET value = $1, updated_at = $2
		WHERE key = $3`

	for key, value := range settingMap {
		if _, err := tx.ExecContext(ctx, query, value, now, key); err != nil {
			return fmt.Errorf("failed to update agent update setting %s: %w", key, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}

// GetBrandingSettings returns the raw branding_* rows keyed by setting name
// (a nil value means "not configured") together with the most recent
// updated_at across them, which the branding service exposes as a
// cache-busting version for the public logo/favicon URLs.
func (r *SystemSettingsRepository) GetBrandingSettings(ctx context.Context) (map[string]*string, time.Time, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT key, value, updated_at
		FROM system_settings
		WHERE key LIKE 'branding\_%' ESCAPE '\'`)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("failed to get branding settings: %w", err)
	}
	defer rows.Close()

	values := make(map[string]*string)
	var latest time.Time
	for rows.Next() {
		var key string
		var value *string
		var updatedAt time.Time
		if err := rows.Scan(&key, &value, &updatedAt); err != nil {
			return nil, time.Time{}, fmt.Errorf("failed to scan branding setting row: %w", err)
		}
		values[key] = value
		if updatedAt.After(latest) {
			latest = updatedAt
		}
	}
	if err := rows.Err(); err != nil {
		return nil, time.Time{}, fmt.Errorf("error iterating branding setting rows: %w", err)
	}
	return values, latest, nil
}

// UpdateBrandingSettings writes the given branding_* values in one
// transaction. A nil value stores SQL NULL ("not configured"). Keys are
// UPDATE-only like SetSetting: a key that was never seeded returns ErrNotFound.
func (r *SystemSettingsRepository) UpdateBrandingSettings(ctx context.Context, values map[string]*string) error {
	if len(values) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer tx.Rollback()

	now := time.Now()
	for key, value := range values {
		if !strings.HasPrefix(key, "branding_") {
			return fmt.Errorf("refusing to write non-branding key %q", key)
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE system_settings
			SET value = $1, updated_at = $2
			WHERE key = $3`, value, now, key)
		if err != nil {
			return fmt.Errorf("failed to update setting %s: %w", key, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("setting %s: %w", key, ErrNotFound)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}
	return nil
}
