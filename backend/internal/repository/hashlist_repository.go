package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// HashListRepository handles database operations for hashlists.
type HashListRepository struct {
	db *db.DB
}

// NewHashListRepository creates a new instance of HashListRepository.
func NewHashListRepository(database *db.DB) *HashListRepository {
	return &HashListRepository{db: database}
}

// Create inserts a new hashlist record into the database.
// It updates the hashlist.ID field with the newly generated serial ID.
func (r *HashListRepository) Create(ctx context.Context, hashlist *models.HashList) error {
	query := `
		INSERT INTO hashlists (name, user_id, client_id, hash_type_id, status, exclude_from_potfile, exclude_from_client_potfile, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id
	`
	var clientIDArg interface{} // Handle NULL client_id
	if hashlist.ClientID != uuid.Nil {
		clientIDArg = hashlist.ClientID
	} else {
		clientIDArg = nil
	}

	row := r.db.QueryRowContext(ctx, query,
		hashlist.Name,
		hashlist.UserID,
		clientIDArg,
		hashlist.HashTypeID,
		hashlist.Status,
		hashlist.ExcludeFromPotfile,
		hashlist.ExcludeFromClientPotfile,
		hashlist.CreatedAt,
		hashlist.UpdatedAt,
	)

	err := row.Scan(&hashlist.ID) // Scan the returned ID into the struct
	if err != nil {
		return fmt.Errorf("failed to create hashlist and scan ID: %w", err)
	}
	return nil
}

// UpdateStatus updates the status and optionally the error message of a hashlist.
func (r *HashListRepository) UpdateStatus(ctx context.Context, id int64, status string, errorMessage string) error {
	query := `
		UPDATE hashlists
		SET status = $1, error_message = $2, updated_at = $3
		WHERE id = $4
	`
	result, err := r.db.ExecContext(ctx, query, status, errorMessage, time.Now(), id)
	if err != nil {
		return fmt.Errorf("failed to update hashlist status for %d: %w", id, err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		// Log warning
	} else if rowsAffected == 0 {
		return fmt.Errorf("hashlist %d not found for status update: %w", id, ErrNotFound)
	}
	return nil
}

// UpdateHashType changes the declared hashcat mode for a hashlist. Used by
// the revalidate flow (GitHub issue #38) when the user realises they picked
// the wrong type and wants to re-run validation against the same file.
func (r *HashListRepository) UpdateHashType(ctx context.Context, id int64, hashTypeID int) error {
	query := `UPDATE hashlists SET hash_type_id = $1, updated_at = $2 WHERE id = $3`
	result, err := r.db.ExecContext(ctx, query, hashTypeID, time.Now(), id)
	if err != nil {
		return fmt.Errorf("failed to update hash type for hashlist %d: %w", id, err)
	}
	rowsAffected, _ := result.RowsAffected()
	if rowsAffected == 0 {
		return fmt.Errorf("hashlist %d not found for hash type update: %w", id, ErrNotFound)
	}
	return nil
}

// UpdateValidationFields records the outcome of upload-time hash validation
// (GitHub issue #38): the line counts, the number of invalid lines, and an
// optional notice when the hash type had no validator coverage. Caller is
// responsible for any accompanying status transition (use UpdateStatus).
func (r *HashListRepository) UpdateValidationFields(ctx context.Context, id int64, invalidCount, totalInputLines int, validationNotice *string) error {
	query := `
		UPDATE hashlists
		SET invalid_count = $1, total_input_lines = $2, validation_notice = $3, updated_at = $4
		WHERE id = $5
	`
	var noticeArg interface{}
	if validationNotice != nil {
		noticeArg = *validationNotice
	}
	result, err := r.db.ExecContext(ctx, query, invalidCount, totalInputLines, noticeArg, time.Now(), id)
	if err != nil {
		return fmt.Errorf("failed to update validation fields for hashlist %d: %w", id, err)
	}
	rowsAffected, _ := result.RowsAffected()
	if rowsAffected == 0 {
		return fmt.Errorf("hashlist %d not found for validation update: %w", id, ErrNotFound)
	}
	return nil
}

// UpdateStatsAndStatus updates the hash counts, status, and error message of a hashlist after processing.
func (r *HashListRepository) UpdateStatsAndStatus(ctx context.Context, id int64, totalHashes, crackedHashes int, status, errorMessage string) error {
	query := `
		UPDATE hashlists
		SET total_hashes = $1, cracked_hashes = $2, status = $3, error_message = $4, updated_at = $5
		WHERE id = $6
	`
	result, err := r.db.ExecContext(ctx, query, totalHashes, crackedHashes, status, errorMessage, time.Now(), id)
	if err != nil {
		return fmt.Errorf("failed to update hashlist stats and status for %d: %w", id, err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		// Log warning
	} else if rowsAffected == 0 {
		return fmt.Errorf("hashlist %d not found for stats/status update: %w", id, ErrNotFound)
	}
	return nil
}

// UpdateStatsStatusAndAssociationFields updates hash counts, status, error message, original file path, and work factor flag.
// Used after hashlist processing to store all final state including association attack support fields.
func (r *HashListRepository) UpdateStatsStatusAndAssociationFields(ctx context.Context, id int64, totalHashes, crackedHashes int, status, errorMessage, originalFilePath string, hasMixedWorkFactors bool) error {
	query := `
		UPDATE hashlists
		SET total_hashes = $1, cracked_hashes = $2, status = $3, error_message = $4,
		    original_file_path = $5, has_mixed_work_factors = $6, updated_at = $7
		WHERE id = $8
	`
	result, err := r.db.ExecContext(ctx, query, totalHashes, crackedHashes, status, errorMessage, originalFilePath, hasMixedWorkFactors, time.Now(), id)
	if err != nil {
		return fmt.Errorf("failed to update hashlist stats, status and association fields for %d: %w", id, err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		debug.Warning("Could not get rows affected after updating hashlist %d: %v", id, err)
	} else if rowsAffected == 0 {
		return fmt.Errorf("hashlist %d not found for stats/status/association update: %w", id, ErrNotFound)
	}
	return nil
}

// UpdateClientID updates the client_id for a hashlist.
func (r *HashListRepository) UpdateClientID(ctx context.Context, id int64, clientID uuid.UUID) error {
	query := `
		UPDATE hashlists
		SET client_id = $1, updated_at = $2
		WHERE id = $3
	`
	var clientIDArg interface{} // Handle NULL client_id
	if clientID != uuid.Nil {
		clientIDArg = clientID
	} else {
		clientIDArg = nil
	}

	result, err := r.db.ExecContext(ctx, query, clientIDArg, time.Now(), id)
	if err != nil {
		return fmt.Errorf("failed to update hashlist client for %d: %w", id, err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		// Log warning
		debug.Warning("Could not get rows affected after updating hashlist %d client: %v", id, err)
	} else if rowsAffected == 0 {
		return fmt.Errorf("hashlist %d not found for client update: %w", id, ErrNotFound)
	}
	return nil
}

// GetByID retrieves a hashlist by its ID.
func (r *HashListRepository) GetByID(ctx context.Context, id int64) (*models.HashList, error) {
	query := `
		SELECT
			h.id, h.name, h.user_id, h.client_id, h.hash_type_id,
			h.total_hashes, h.cracked_hashes, h.status, h.error_message,
			h.exclude_from_potfile, h.exclude_from_client_potfile, h.original_file_path, h.has_mixed_work_factors,
			h.invalid_count, h.total_input_lines, h.validation_notice,
			h.created_at, h.updated_at, h.archived_at,
			c.name AS client_name,
			c.exclude_from_potfile AS client_exclude_from_global,
			c.exclude_from_client_potfile AS client_exclude_from_client,
			c.remove_from_global_potfile_on_hashlist_delete,
			c.remove_from_client_potfile_on_hashlist_delete
		FROM hashlists h
		LEFT JOIN clients c ON h.client_id = c.id
		WHERE h.id = $1
	`
	var hashlist models.HashList
	var clientID sql.Null[uuid.UUID]    // Handle nullable client_id
	var clientName sql.NullString       // Handle nullable client_name
	var originalFilePath sql.NullString // Handle nullable original_file_path
	var archivedAt sql.NullTime         // Handle nullable archived_at
	var clientExcludeFromGlobal sql.NullBool
	var clientExcludeFromClient sql.NullBool
	var clientRemoveFromGlobalOnDelete sql.NullBool
	var clientRemoveFromClientOnDelete sql.NullBool
	var validationNoticeNS sql.NullString
	err := r.db.QueryRowContext(ctx, query, id).Scan(
		&hashlist.ID,
		&hashlist.Name,
		&hashlist.UserID,
		&clientID,
		&hashlist.HashTypeID,
		&hashlist.TotalHashes,
		&hashlist.CrackedHashes,
		&hashlist.Status,
		&hashlist.ErrorMessage,
		&hashlist.ExcludeFromPotfile,
		&hashlist.ExcludeFromClientPotfile,
		&originalFilePath,
		&hashlist.HasMixedWorkFactors,
		&hashlist.InvalidCount,
		&hashlist.TotalInputLines,
		&validationNoticeNS,
		&hashlist.CreatedAt,
		&hashlist.UpdatedAt,
		&archivedAt,
		&clientName,
		&clientExcludeFromGlobal,
		&clientExcludeFromClient,
		&clientRemoveFromGlobalOnDelete,
		&clientRemoveFromClientOnDelete,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("hashlist with ID %d not found: %w", id, ErrNotFound)
		}
		return nil, fmt.Errorf("failed to get hashlist by ID %d: %w", id, err)
	}
	if clientID.Valid {
		hashlist.ClientID = clientID.V
	}
	if clientName.Valid {
		hashlist.ClientName = &clientName.String
	}
	if originalFilePath.Valid {
		hashlist.OriginalFilePath = &originalFilePath.String
	}
	if archivedAt.Valid {
		hashlist.ArchivedAt = &archivedAt.Time
	}
	if clientExcludeFromGlobal.Valid {
		hashlist.ClientExcludeFromGlobalPotfile = &clientExcludeFromGlobal.Bool
	}
	if clientExcludeFromClient.Valid {
		hashlist.ClientExcludeFromClientPotfile = &clientExcludeFromClient.Bool
	}
	if clientRemoveFromGlobalOnDelete.Valid {
		hashlist.ClientRemoveFromGlobalOnDelete = &clientRemoveFromGlobalOnDelete.Bool
	}
	if clientRemoveFromClientOnDelete.Valid {
		hashlist.ClientRemoveFromClientOnDelete = &clientRemoveFromClientOnDelete.Bool
	}
	if validationNoticeNS.Valid {
		hashlist.ValidationNotice = &validationNoticeNS.String
	}
	return &hashlist, nil
}

// GetByIDs returns the given hashlists keyed by ID in a single query, to avoid an N+1 when
// listing jobs. Missing IDs are simply absent from the returned map. Mirrors GetByID's columns.
func (r *HashListRepository) GetByIDs(ctx context.Context, ids []int64) (map[int64]*models.HashList, error) {
	result := make(map[int64]*models.HashList, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	query := `
		SELECT
			h.id, h.name, h.user_id, h.client_id, h.hash_type_id,
			h.total_hashes, h.cracked_hashes, h.status, h.error_message,
			h.exclude_from_potfile, h.exclude_from_client_potfile, h.original_file_path, h.has_mixed_work_factors,
			h.invalid_count, h.total_input_lines, h.validation_notice,
			h.created_at, h.updated_at, h.archived_at,
			c.name AS client_name,
			c.exclude_from_potfile AS client_exclude_from_global,
			c.exclude_from_client_potfile AS client_exclude_from_client,
			c.remove_from_global_potfile_on_hashlist_delete,
			c.remove_from_client_potfile_on_hashlist_delete
		FROM hashlists h
		LEFT JOIN clients c ON h.client_id = c.id
		WHERE h.id = ANY($1)`

	rows, err := r.db.QueryContext(ctx, query, pq.Array(ids))
	if err != nil {
		return nil, fmt.Errorf("failed to get hashlists by IDs: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var hashlist models.HashList
		var clientID sql.Null[uuid.UUID]
		var clientName sql.NullString
		var originalFilePath sql.NullString
		var archivedAt sql.NullTime
		var clientExcludeFromGlobal sql.NullBool
		var clientExcludeFromClient sql.NullBool
		var clientRemoveFromGlobalOnDelete sql.NullBool
		var clientRemoveFromClientOnDelete sql.NullBool
		var validationNoticeNS sql.NullString
		if err := rows.Scan(
			&hashlist.ID,
			&hashlist.Name,
			&hashlist.UserID,
			&clientID,
			&hashlist.HashTypeID,
			&hashlist.TotalHashes,
			&hashlist.CrackedHashes,
			&hashlist.Status,
			&hashlist.ErrorMessage,
			&hashlist.ExcludeFromPotfile,
			&hashlist.ExcludeFromClientPotfile,
			&originalFilePath,
			&hashlist.HasMixedWorkFactors,
			&hashlist.InvalidCount,
			&hashlist.TotalInputLines,
			&validationNoticeNS,
			&hashlist.CreatedAt,
			&hashlist.UpdatedAt,
			&archivedAt,
			&clientName,
			&clientExcludeFromGlobal,
			&clientExcludeFromClient,
			&clientRemoveFromGlobalOnDelete,
			&clientRemoveFromClientOnDelete,
		); err != nil {
			return nil, fmt.Errorf("failed to scan hashlist: %w", err)
		}
		if clientID.Valid {
			hashlist.ClientID = clientID.V
		}
		if clientName.Valid {
			hashlist.ClientName = &clientName.String
		}
		if originalFilePath.Valid {
			hashlist.OriginalFilePath = &originalFilePath.String
		}
		if archivedAt.Valid {
			hashlist.ArchivedAt = &archivedAt.Time
		}
		if clientExcludeFromGlobal.Valid {
			hashlist.ClientExcludeFromGlobalPotfile = &clientExcludeFromGlobal.Bool
		}
		if clientExcludeFromClient.Valid {
			hashlist.ClientExcludeFromClientPotfile = &clientExcludeFromClient.Bool
		}
		if clientRemoveFromGlobalOnDelete.Valid {
			hashlist.ClientRemoveFromGlobalOnDelete = &clientRemoveFromGlobalOnDelete.Bool
		}
		if clientRemoveFromClientOnDelete.Valid {
			hashlist.ClientRemoveFromClientOnDelete = &clientRemoveFromClientOnDelete.Bool
		}
		if validationNoticeNS.Valid {
			hashlist.ValidationNotice = &validationNoticeNS.String
		}
		hl := hashlist
		result[hashlist.ID] = &hl
	}
	return result, rows.Err()
}

// List retrieves hashlists, optionally filtered and paginated.
type ListHashlistsParams struct {
	UserID   *uuid.UUID
	ClientID *uuid.UUID
	Status   *string
	NameLike *string // For searching by name pattern
	Limit    int
	Offset   int

	// Sorting. SortBy is a client-facing field name validated against an
	// allowlist (see hashlistOrderByClause); Order is "asc" or "desc". An empty
	// or unknown SortBy falls back to created_at DESC.
	SortBy string
	Order  string

	// New fields for team filtering
	TeamIDs      []uuid.UUID // Filter by these teams (via client)
	TeamsEnabled bool        // Whether team filtering is active
	IncludeOwned bool        // Include hashlists owned by user (for legacy)

	// Archive filtering
	IncludeArchived bool // If false (default), exclude archived hashlists
}

// hashlistSortColumns is the allowlist of client-facing sort fields mapped to
// their SQL expressions. A sort_by value not in this map can never reach the
// ORDER BY clause, so arbitrary input cannot be injected there.
var hashlistSortColumns = map[string]string{
	"name":       "LOWER(h.name)",
	"clientName": "LOWER(c.name)",
	"status":     "h.status",
	"createdAt":  "h.created_at",
}

// hashlistOrderByClause builds a safe " ORDER BY ..." clause from a requested
// sort field and direction, with h.id as a stable tiebreak. Unknown fields fall
// back to created_at DESC (the historical default).
func hashlistOrderByClause(sortBy, order string) string {
	col, ok := hashlistSortColumns[sortBy]
	if !ok {
		return " ORDER BY h.created_at DESC, h.id DESC"
	}
	dir := "ASC"
	if strings.EqualFold(order, "desc") {
		dir = "DESC"
	}
	return fmt.Sprintf(" ORDER BY %s %s, h.id %s", col, dir, dir)
}

func (r *HashListRepository) List(ctx context.Context, params ListHashlistsParams) ([]models.HashList, int, error) {
	debug.Info("[HashlistRepo.List] Called with params: %+v", params)
	// Select hashlist columns prefixed with 'h.' and client name/settings prefixed with 'c.'
	baseQuery := `
		SELECT
			h.id, h.name, h.user_id, h.client_id, h.hash_type_id,
			h.total_hashes, h.cracked_hashes, h.status,
			h.error_message, h.exclude_from_potfile, h.exclude_from_client_potfile,
			h.original_file_path, h.has_mixed_work_factors,
			h.invalid_count, h.total_input_lines, h.validation_notice,
			h.created_at, h.updated_at, h.archived_at,
			c.name AS client_name,
			c.exclude_from_potfile AS client_exclude_from_global,
			c.exclude_from_client_potfile AS client_exclude_from_client,
			c.remove_from_global_potfile_on_hashlist_delete,
			c.remove_from_client_potfile_on_hashlist_delete
		FROM hashlists h
		LEFT JOIN clients c ON h.client_id = c.id
	`
	// Count needs to consider the same join and filters
	countQuery := `SELECT COUNT(h.id) FROM hashlists h LEFT JOIN clients c ON h.client_id = c.id`

	conditions := []string{}
	args := []interface{}{}
	argID := 1

	if params.UserID != nil {
		// Use h.user_id
		conditions = append(conditions, fmt.Sprintf("h.user_id = $%d", argID))
		args = append(args, *params.UserID)
		argID++
	}
	if params.ClientID != nil {
		// Use h.client_id
		conditions = append(conditions, fmt.Sprintf("h.client_id = $%d", argID))
		args = append(args, *params.ClientID)
		argID++
	}
	if params.Status != nil {
		// Use h.status
		conditions = append(conditions, fmt.Sprintf("h.status = $%d", argID))
		args = append(args, *params.Status)
		argID++
	}
	if params.NameLike != nil {
		// Use h.name
		conditions = append(conditions, fmt.Sprintf("h.name ILIKE $%d", argID))
		args = append(args, "%"+*params.NameLike+"%") // Add wildcards for ILIKE
		argID++
	}
	if !params.IncludeArchived {
		conditions = append(conditions, "h.archived_at IS NULL")
	}

	whereClause := ""
	if len(conditions) > 0 {
		whereClause = " WHERE " + joinConditions(conditions, " AND ")
	}

	// Log the count query and args
	debug.Info("[HashlistRepo.List] Executing Count Query: %s | Args: %v", countQuery+whereClause, args)

	// Get total count matching filters
	var totalCount int
	err := r.db.QueryRowContext(ctx, countQuery+whereClause, args...).Scan(&totalCount)
	if err != nil {
		debug.Error("[HashlistRepo.List] Error executing count query: %v", err)
		return nil, 0, fmt.Errorf("failed to count hashlists: %w", err)
	}
	debug.Info("[HashlistRepo.List] Total Count Found: %d", totalCount)

	if totalCount == 0 {
		// No need to run the main query if count is 0
		return []models.HashList{}, 0, nil
	}

	// Construct final query with ordering and pagination
	finalQuery := baseQuery + whereClause
	// Order by h.created_at
	finalQuery += hashlistOrderByClause(params.SortBy, params.Order)

	if params.Limit > 0 {
		finalQuery += fmt.Sprintf(" LIMIT $%d", argID)
		args = append(args, params.Limit)
		argID++
	}
	if params.Offset >= 0 { // Allow offset 0
		finalQuery += fmt.Sprintf(" OFFSET $%d", argID)
		args = append(args, params.Offset)
		argID++
	}

	// Log the final query and args
	debug.Info("[HashlistRepo.List] Executing List Query: %s | Args: %v", finalQuery, args)

	rows, err := r.db.QueryContext(ctx, finalQuery, args...)
	if err != nil {
		debug.Error("[HashlistRepo.List] Error executing list query: %v", err)
		return nil, 0, fmt.Errorf("failed to list hashlists with pagination/filters: %w", err)
	}
	defer rows.Close()

	hashlists := []models.HashList{} // non-nil so an empty result marshals to [] not null (issue #114)
	for rows.Next() {
		var hashlist models.HashList
		var clientID sql.Null[uuid.UUID]                // Use sql.Null for nullable UUID
		var clientName sql.NullString                   // Use sql.NullString for nullable client name from LEFT JOIN
		var originalFilePath sql.NullString             // Handle nullable original_file_path
		var archivedAt sql.NullTime                     // Handle nullable archived_at
		var clientExcludeFromGlobalPotfile sql.NullBool // Client's exclude_from_potfile setting (for global)
		var clientExcludeFromClientPotfile sql.NullBool // Client's exclude_from_client_potfile setting
		var clientRemoveFromGlobalOnDelete sql.NullBool // Client's remove_from_global_potfile_on_hashlist_delete setting
		var clientRemoveFromClientOnDelete sql.NullBool // Client's remove_from_client_potfile_on_hashlist_delete setting
		var validationNoticeNS sql.NullString

		if err := rows.Scan(
			&hashlist.ID,
			&hashlist.Name,
			&hashlist.UserID,
			&clientID, // Scan into nullable UUID
			&hashlist.HashTypeID,
			&hashlist.TotalHashes,
			&hashlist.CrackedHashes,
			&hashlist.Status,
			&hashlist.ErrorMessage,
			&hashlist.ExcludeFromPotfile,
			&hashlist.ExcludeFromClientPotfile,
			&originalFilePath,
			&hashlist.HasMixedWorkFactors,
			&hashlist.InvalidCount,
			&hashlist.TotalInputLines,
			&validationNoticeNS,
			&hashlist.CreatedAt,
			&hashlist.UpdatedAt,
			&archivedAt,
			&clientName, // Scan into nullable string
			&clientExcludeFromGlobalPotfile,
			&clientExcludeFromClientPotfile,
			&clientRemoveFromGlobalOnDelete,
			&clientRemoveFromClientOnDelete,
		); err != nil {
			debug.Error("[HashlistRepo.List] Error scanning row: %v", err)
			return nil, 0, fmt.Errorf("failed to scan hashlist row: %w", err)
		}

		// Assign ClientID only if it's valid (not NULL in DB)
		if clientID.Valid {
			hashlist.ClientID = clientID.V
		}

		// Assign ClientName only if it's valid (client existed and name is not NULL)
		if clientName.Valid {
			hashlist.ClientName = &clientName.String
		}

		// Assign OriginalFilePath only if it's valid
		if originalFilePath.Valid {
			hashlist.OriginalFilePath = &originalFilePath.String
		}

		// Assign client potfile settings if valid
		if clientExcludeFromGlobalPotfile.Valid {
			hashlist.ClientExcludeFromGlobalPotfile = &clientExcludeFromGlobalPotfile.Bool
		}
		if clientExcludeFromClientPotfile.Valid {
			hashlist.ClientExcludeFromClientPotfile = &clientExcludeFromClientPotfile.Bool
		}
		if clientRemoveFromGlobalOnDelete.Valid {
			hashlist.ClientRemoveFromGlobalOnDelete = &clientRemoveFromGlobalOnDelete.Bool
		}
		if clientRemoveFromClientOnDelete.Valid {
			hashlist.ClientRemoveFromClientOnDelete = &clientRemoveFromClientOnDelete.Bool
		}
		if archivedAt.Valid {
			hashlist.ArchivedAt = &archivedAt.Time
		}
		if validationNoticeNS.Valid {
			hashlist.ValidationNotice = &validationNoticeNS.String
		}

		hashlists = append(hashlists, hashlist)
	}
	if err = rows.Err(); err != nil {
		debug.Error("[HashlistRepo.List] Error iterating rows: %v", err)
		return nil, 0, fmt.Errorf("error iterating hashlist rows: %w", err)
	}

	debug.Info("[HashlistRepo.List] Successfully retrieved %d hashlists", len(hashlists))
	if len(hashlists) > 0 {
		debug.Debug("[HashlistRepo.List] First hashlist: %+v", hashlists[0])
	}

	return hashlists, totalCount, nil
}

// GetByClientID retrieves all hashlists associated with a specific client ID.
func (r *HashListRepository) GetByClientID(ctx context.Context, clientID uuid.UUID) ([]models.HashList, error) {
	query := `
		SELECT id, name, user_id, client_id, hash_type_id, total_hashes, cracked_hashes, status, error_message,
		       exclude_from_potfile, exclude_from_client_potfile, created_at, updated_at
		FROM hashlists
		WHERE client_id = $1
		ORDER BY created_at DESC
	`

	rows, err := r.db.QueryContext(ctx, query, clientID)
	if err != nil {
		return nil, fmt.Errorf("failed to query hashlists by client ID %s: %w", clientID, err)
	}
	defer rows.Close()

	var hashlists []models.HashList
	for rows.Next() {
		var hashlist models.HashList
		var dbClientID sql.Null[uuid.UUID] // Scan into nullable type first
		if err := rows.Scan(
			&hashlist.ID,
			&hashlist.Name,
			&hashlist.UserID,
			&dbClientID, // Scan into nullable
			&hashlist.HashTypeID,
			&hashlist.TotalHashes,
			&hashlist.CrackedHashes,
			&hashlist.Status,
			&hashlist.ErrorMessage,
			&hashlist.ExcludeFromPotfile,
			&hashlist.ExcludeFromClientPotfile,
			&hashlist.CreatedAt,
			&hashlist.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("failed to scan hashlist row for client ID %s: %w", clientID, err)
		}
		if dbClientID.Valid { // Assign only if valid
			hashlist.ClientID = dbClientID.V
		}
		hashlists = append(hashlists, hashlist)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating hashlist rows for client ID %s: %w", clientID, err)
	}

	return hashlists, nil
}

// Delete removes a hashlist record and performs cleanup of orphaned hashes.
// It finds associated hashes, deletes the hashlist (cascading to hashlist_hashes),
// and then deletes any hashes that are no longer referenced by any hashlist.
func (r *HashListRepository) Delete(ctx context.Context, id int64) error {
	// Start transaction
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction for hashlist deletion %d: %w", id, err)
	}
	defer tx.Rollback() // Rollback on error or panic

	// 1. Find all hash IDs associated with this hashlist *before* deleting it.
	findHashesQuery := `SELECT hash_id FROM hashlist_hashes WHERE hashlist_id = $1`
	rows, err := tx.QueryContext(ctx, findHashesQuery, id)
	if err != nil {
		debug.Error("[Delete:%d] Failed to query associated hash IDs: %v", id, err)
		return fmt.Errorf("failed to query associated hash IDs for hashlist %d: %w", id, err)
	}
	var associatedHashIDs []uuid.UUID
	for rows.Next() {
		var hashID uuid.UUID
		if err := rows.Scan(&hashID); err != nil {
			rows.Close() // Close rows before returning
			debug.Error("[Delete:%d] Failed to scan associated hash ID: %v", id, err)
			return fmt.Errorf("failed to scan associated hash ID for hashlist %d: %w", id, err)
		}
		associatedHashIDs = append(associatedHashIDs, hashID)
	}
	if err = rows.Err(); err != nil {
		debug.Error("[Delete:%d] Error iterating associated hash IDs: %v", id, err)
		return fmt.Errorf("error iterating associated hash IDs for hashlist %d: %w", id, err)
	}
	rows.Close()
	debug.Info("[Delete:%d] Found %d associated hash IDs initially.", id, len(associatedHashIDs))

	// 1b. Snapshot the DISTINCT cracked plaintexts this list contributes to the
	// precheck caches (client data governance): once orphaned hashes are
	// physically deleted below, their passwords can no longer be re-derived.
	// Captured BEFORE the junction/hashes go, pruned in step 4 (same tx, so a
	// crash cannot leave plaintext behind). Passwords shared with surviving
	// lists are kept by the EXISTENCE rule in step 4's probe.
	snapshotQuery := `
		CREATE TEMP TABLE deleted_cracked_pwds_sync ON COMMIT DROP AS
		SELECT DISTINCT h.password
		FROM hashlist_hashes hh
		JOIN hashes h ON h.id = hh.hash_id
		WHERE hh.hashlist_id = $1
		  AND h.is_cracked = TRUE
		  AND h.password IS NOT NULL
		  AND h.password <> ''
	`
	if _, err := tx.ExecContext(ctx, snapshotQuery, id); err != nil {
		debug.Error("[Delete:%d] Failed to snapshot cracked passwords for precheck prune: %v", id, err)
		return fmt.Errorf("failed to snapshot precheck passwords for hashlist %d: %w", id, err)
	}

	// 2. Delete junction rows WITH the ref_count decrement (one atomic CTE),
	// then delete the hashlist row. The junction table is emptied explicitly so
	// the hashlist CASCADE deletes no junction rows unseen -- otherwise
	// hashes.ref_count would drift from the junction (counts must stay equal).
	decrementQuery := `
		WITH del AS (
			DELETE FROM hashlist_hashes
			WHERE hashlist_id = $1
			RETURNING hash_id
		)
		UPDATE hashes h
		SET ref_count = GREATEST(h.ref_count - 1, 0)
		FROM del
		WHERE h.id = del.hash_id
	`
	if _, err := tx.ExecContext(ctx, decrementQuery, id); err != nil {
		debug.Error("[Delete:%d] Failed to delete associations with ref_count decrement: %v", id, err)
		return fmt.Errorf("failed to delete hashlist associations for hashlist %d: %w", id, err)
	}

	deleteHashlistQuery := `DELETE FROM hashlists WHERE id = $1`
	result, err := tx.ExecContext(ctx, deleteHashlistQuery, id)
	if err != nil {
		debug.Error("[Delete:%d] Failed to delete hashlist record: %v", id, err)
		return fmt.Errorf("failed to delete hashlist %d: %w", id, err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		// Log warning but continue, primary deletion might have worked.
		debug.Warning("[Delete:%d] Could not get rows affected after deleting hashlist: %v", id, err)
	} else if rowsAffected == 0 {
		// Hashlist didn't exist, nothing to delete. Commit the (empty) transaction.
		_ = tx.Commit()
		return fmt.Errorf("hashlist %d not found for deletion: %w", id, ErrNotFound)
	}
	debug.Info("[Delete:%d] Deleted hashlist record.", id)

	// 3. Check and delete orphaned hashes in batches
	if len(associatedHashIDs) > 0 {
		debug.Info("[Delete:%d] Checking for orphaned hashes among %d candidates...", id, len(associatedHashIDs))

		// Process in batches to avoid shared memory issues with large arrays
		checkBatchSize := 50000  // Check 50k hashes at a time for orphan status
		deleteBatchSize := 10000 // Delete in smaller batches
		totalOrphansDeleted := 0

		for batchStart := 0; batchStart < len(associatedHashIDs); batchStart += checkBatchSize {
			batchEnd := batchStart + checkBatchSize
			if batchEnd > len(associatedHashIDs) {
				batchEnd = len(associatedHashIDs)
			}

			checkBatch := associatedHashIDs[batchStart:batchEnd]

			// Find orphaned hashes in this batch
			// An orphan is a hash that was in this hashlist but is NOT in any other hashlist
			// After the CASCADE delete, orphaned hashes will have NO entries in hashlist_hashes
			orphanQuery := `
				SELECT id FROM hashes
				WHERE id = ANY($1)
				AND NOT EXISTS (
					SELECT 1 FROM hashlist_hashes WHERE hash_id = hashes.id
				)
			`

			rows, err := tx.QueryContext(ctx, orphanQuery, pq.Array(checkBatch))
			if err != nil {
				debug.Error("[Delete:%d] Failed to query orphaned hashes in batch %d-%d: %v", id, batchStart, batchEnd, err)
				return fmt.Errorf("failed to query orphaned hashes for hashlist %d: %w", id, err)
			}

			var orphanedHashIDs []uuid.UUID
			for rows.Next() {
				var hashID uuid.UUID
				if err := rows.Scan(&hashID); err != nil {
					rows.Close()
					debug.Error("[Delete:%d] Failed to scan orphaned hash ID: %v", id, err)
					return fmt.Errorf("failed to scan orphaned hash ID: %w", err)
				}
				orphanedHashIDs = append(orphanedHashIDs, hashID)
			}
			rows.Close()

			if len(orphanedHashIDs) > 0 {
				debug.Info("[Delete:%d] Found %d orphaned hashes in batch %d-%d", id, len(orphanedHashIDs), batchStart, batchEnd)

				// Delete orphaned hashes in smaller batches
				for i := 0; i < len(orphanedHashIDs); i += deleteBatchSize {
					end := i + deleteBatchSize
					if end > len(orphanedHashIDs) {
						end = len(orphanedHashIDs)
					}

					deleteBatch := orphanedHashIDs[i:end]
					deleteOrphanQuery := `DELETE FROM hashes WHERE id = ANY($1)`

					result, err := tx.ExecContext(ctx, deleteOrphanQuery, pq.Array(deleteBatch))
					if err != nil {
						debug.Error("[Delete:%d] Failed to delete orphaned hash batch: %v", id, err)
						return fmt.Errorf("failed to delete orphaned hash batch: %w", err)
					}

					deleted, _ := result.RowsAffected()
					totalOrphansDeleted += int(deleted)
				}
			}

			// Progress logging every 100k candidates checked
			if batchStart > 0 && batchStart%100000 == 0 {
				debug.Info("[Delete:%d] Progress: checked %d/%d candidates, deleted %d orphans so far...",
					id, batchEnd, len(associatedHashIDs), totalOrphansDeleted)
			}
		}

		debug.Info("[Delete:%d] Deleted %d orphaned hashes total.", id, totalOrphansDeleted)
	}

	// 4. PRECHECK RETENTION PRUNE (same tx as the deletions above - a crash
	// can never leave plaintext in the precheck caches). A password survives
	// iff ANY surviving live cracked hash still holds it (EXISTENCE rule:
	// "cracked earlier by another list" still counts as live). Passwords the
	// deleted list shared with surviving lists are kept; last-source passwords
	// are removed from both caches.
	pruneCorpus := `
		DELETE FROM precheck_corpus c
		USING deleted_cracked_pwds_sync dp
		WHERE c.password = dp.password
		  AND NOT EXISTS (
			SELECT 1 FROM hashes h
			WHERE h.is_cracked = TRUE AND h.password = c.password
		  )
	`
	pruneDigests := `
		DELETE FROM cracked_digests cd
		USING deleted_cracked_pwds_sync dp
		WHERE cd.password = dp.password
		  AND NOT EXISTS (
			SELECT 1 FROM hashes h
			WHERE h.is_cracked = TRUE AND h.password = cd.password
		  )
	`
	for _, stmt := range []struct{ name, q string }{
		{"precheck_corpus", pruneCorpus},
		{"cracked_digests", pruneDigests},
	} {
		// NOTE: no bind parameters in either statement (the temp snapshot is
		// joined in-SQL), so no args are passed (RS P0: a stray arg against a
		// zero-placeholder statement fails lib/pq arity validation and would
		// have crashed every sync delete).
		result, err := tx.ExecContext(ctx, stmt.q)
		if err != nil {
			debug.Error("[Delete:%d] Failed to prune %s (retention): %v", id, stmt.name, err)
			return fmt.Errorf("failed to prune %s for hashlist %d deletion: %w", stmt.name, id, err)
		}
		if pruned, _ := result.RowsAffected(); pruned > 0 {
			debug.Info("[Delete:%d] Retention prune removed %d %s entries", id, pruned, stmt.name)
		}
	}

	// 5. Commit the transaction
	if err = tx.Commit(); err != nil {
		debug.Error("[Delete:%d] Failed to commit transaction: %v", id, err)
		return fmt.Errorf("failed to commit hashlist deletion transaction for %d: %w", id, err)
	}

	debug.Info("[Delete:%d] Hashlist deletion and orphan cleanup completed successfully.", id)
	return nil
}

// DeletionProgressCallback is called during deletion to report progress with phase information.
// Parameters:
//   - status: current phase status ("deleting_hashes", "clearing_references", "cleaning_orphans", "finalizing")
//   - phase: human-readable phase description
//   - checked: hashes checked/deleted so far in current phase
//   - total: total candidates for current phase
//   - deleted: orphans deleted so far
//   - refsCleared: cracked_by_task_id references cleared so far
//   - refsTotal: total references to clear
type DeletionProgressCallback func(status, phase string, checked, total, deleted, refsCleared, refsTotal int64)

// NOTE: the legacy in-memory, single-transaction DeleteWithProgress was removed
// (superseded by DeleteWithProgressStreaming below; it had no production callers
// and its NOT EXISTS orphan scan bypassed ref_count).

// DeleteWithProgressStreaming removes a hashlist using batch deletion for progress reporting.
// This method deletes hashlist_hashes in batches FIRST (with progress updates), then deletes
// the hashlist record (CASCADE handles jobs), and finally cleans up orphan hashes.
// For large hashlists (24M+ records), this provides real-time progress without blocking.
//
// Phase-4 (largelist-optimization) shape:
//   - EACH BATCH runs in its OWN transaction, so committed batches survive a late
//     failure and no single transaction spans millions of rows (deadlock-rollback
//     resilience). Deadlock aborts (40P01) are retried with bounded backoff per batch.
//   - Candidates are captured into a SESSION temp table on a dedicated connection
//     (surviving the per-batch commits) and are EXPLICITLY dropped when the operation
//     ends - success or failure - honoring the secure-delete rule (no hash data
//     outlives the operation in any table).
//   - Orphan detection uses hashes.ref_count (maintained by the ingestion/delete
//     paths; backfill reconciles) instead of a 24M-row NOT EXISTS scan. A hash is
//     deleted only if ref_count = 0 at delete time, re-verified in the same
//     statement, so a hash still referenced by ANOTHER hashlist is never removed
//     (global dedup + cross-hashlist crack reuse preserved). Deletion stays PHYSICAL.
func (r *HashListRepository) DeleteWithProgressStreaming(ctx context.Context, id int64, onProgress DeletionProgressCallback) error {
	// Dedicated connection: the session temp table must stay visible across the
	// per-batch transactions below.
	conn, err := r.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("failed to reserve connection for hashlist %d deletion: %w", id, err)
	}
	defer conn.Close()

	// Explicit cleanup of the session temp table (success OR failure). Session
	// temps intentionally survive commits (unlike ON COMMIT DROP, which would
	// wipe candidates after the first batch); they must therefore be dropped
	// explicitly so no hash IDs outlive the operation.
	defer func() {
		dropCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, tbl := range []string{"deletion_candidates", "deleted_cracked_pwds"} {
			if _, derr := conn.ExecContext(dropCtx, `DROP TABLE IF EXISTS `+tbl); derr != nil {
				debug.Warning("[DeleteWithProgressStreaming:%d] Failed to drop temp table %s: %v", id, tbl, derr)
			}
		}
	}()

	// Step 1: Get count FIRST (very fast with index) - report progress immediately
	var totalCandidates int64
	err = conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM hashlist_hashes WHERE hashlist_id = $1`, id).Scan(&totalCandidates)
	if err != nil {
		debug.Error("[DeleteWithProgressStreaming:%d] Failed to count hashes: %v", id, err)
		return fmt.Errorf("failed to count hashes for hashlist %d deletion: %w", id, err)
	}
	debug.Info("[DeleteWithProgressStreaming:%d] Total hash candidates: %d", id, totalCandidates)

	// Report initial progress IMMEDIATELY
	if onProgress != nil {
		onProgress("deleting_hashes", "Removing hashes", 0, totalCandidates, 0, 0, 0)
	}

	// Step 2: Create the SESSION temp table and capture hash_ids for orphan
	// detection later. IDs are captured BEFORE deleting hashlist_hashes.
	_, err = conn.ExecContext(ctx, `
		CREATE TEMP TABLE IF NOT EXISTS deletion_candidates (
			hash_id UUID PRIMARY KEY
		) ON COMMIT PRESERVE ROWS
	`)
	if err != nil {
		debug.Error("[DeleteWithProgressStreaming:%d] Failed to create temp table: %v", id, err)
		return fmt.Errorf("failed to create temp table for hashlist %d deletion: %w", id, err)
	}

	// Truncate in case of reuse within same session
	_, err = conn.ExecContext(ctx, `TRUNCATE deletion_candidates`)
	if err != nil {
		debug.Error("[DeleteWithProgressStreaming:%d] Failed to truncate temp table: %v", id, err)
		return fmt.Errorf("failed to truncate temp table for hashlist %d deletion: %w", id, err)
	}

	// Populate temp table (server-side, no Go memory used)
	_, err = conn.ExecContext(ctx, `
		INSERT INTO deletion_candidates (hash_id)
		SELECT hash_id FROM hashlist_hashes WHERE hashlist_id = $1
	`, id)
	if err != nil {
		debug.Error("[DeleteWithProgressStreaming:%d] Failed to populate temp table: %v", id, err)
		return fmt.Errorf("failed to populate temp table for hashlist %d deletion: %w", id, err)
	}
	debug.Info("[DeleteWithProgressStreaming:%d] Temp table populated with hash_ids for orphan detection", id)

	// Step 2b: snapshot the DISTINCT cracked plaintexts this list contributes
	// to the precheck caches (client data governance). Captured BEFORE any
	// deletion (the join still sees the candidates' hash rows); pruned in the
	// final phase below. SESSION temp: must survive the per-batch commits; it
	// is explicitly dropped in the defer above, honouring the secure-delete
	// rule (no hash data outlives the operation).
	_, err = conn.ExecContext(ctx, `
		CREATE TEMP TABLE IF NOT EXISTS deleted_cracked_pwds (
			password TEXT PRIMARY KEY
		) ON COMMIT PRESERVE ROWS
	`)
	if err != nil {
		debug.Error("[DeleteWithProgressStreaming:%d] Failed to create precheck snapshot table: %v", id, err)
		return fmt.Errorf("failed to create precheck snapshot table for hashlist %d deletion: %w", id, err)
	}
	_, err = conn.ExecContext(ctx, `TRUNCATE deleted_cracked_pwds`)
	if err != nil {
		debug.Error("[DeleteWithProgressStreaming:%d] Failed to truncate precheck snapshot table: %v", id, err)
		return fmt.Errorf("failed to truncate precheck snapshot table for hashlist %d deletion: %w", id, err)
	}
	_, err = conn.ExecContext(ctx, `
		INSERT INTO deleted_cracked_pwds (password)
		SELECT DISTINCT h.password
		FROM deletion_candidates c
		JOIN hashes h ON h.id = c.hash_id
		WHERE h.is_cracked = TRUE
		  AND h.password IS NOT NULL
		  AND h.password <> ''
		ON CONFLICT (password) DO NOTHING
	`)
	if err != nil {
		debug.Error("[DeleteWithProgressStreaming:%d] Failed to snapshot cracked passwords: %v", id, err)
		return fmt.Errorf("failed to snapshot precheck passwords for hashlist %d deletion: %w", id, err)
	}

	// Handle empty hashlist case
	if totalCandidates == 0 {
		err = withDeadlockRetry(ctx, fmt.Sprintf("delete-hashlist-%d", id), func() error {
			tx, terr := conn.BeginTx(ctx, nil)
			if terr != nil {
				return terr
			}
			defer tx.Rollback()
			if _, terr = tx.ExecContext(ctx, `DELETE FROM hashlists WHERE id = $1`, id); terr != nil {
				return terr
			}
			return tx.Commit()
		})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("hashlist %d not found for deletion: %w", id, ErrNotFound)
			}
			debug.Error("[DeleteWithProgressStreaming:%d] Failed to delete empty hashlist record: %v", id, err)
			return fmt.Errorf("failed to delete hashlist %d: %w", id, err)
		}
		debug.Info("[DeleteWithProgressStreaming:%d] Hashlist deletion completed (no hashes to cleanup).", id)
		if onProgress != nil {
			onProgress("completed", "Deletion complete", 0, 0, 0, 0, 0)
		}
		return nil
	}

	// Step 3: SINGLE-PASS delete over the candidate set. Per batch:
	//   A: DELETE the hashes exclusive to this hashlist (ref_count <= 1) DIRECTLY -
	//      CASCADE removes their junction/linked/lm_hash_metadata rows. No ref_count
	//      UPDATE and no idx_hashes_ref_count_zero churn for the exclusive majority,
	//      and NO separate orphan-cleanup pass afterwards (ref_count=0 candidates,
	//      if any pre-existing drift, are swept here too).
	//   B: for the SHARED remainder (ref_count > 1, which statement A left in place)
	//      delete only THIS hashlist's junction row and decrement ref_count, keeping
	//      ref_count == junction exact.
	// The ref_count<=1 / ref_count-1 tests run at delete time, so a hash that is
	// concurrently shared or un-shared between batches is always handled correctly
	// (same guarantee the old orphan re-verify gave). This replaces the prior THREE
	// passes over ~24M hashes (decrement-all, clear-cracked_by_task_id-on-doomed
	// rows, separate orphan delete) with one - the source of the speed-up.
	const batchSize = 50000
	var cursor uuid.UUID = uuid.Nil
	var processed, hashesDeleted, sharedPreserved int64

	debug.Info("[DeleteWithProgressStreaming:%d] Starting single-pass deletion (batch size: %d)", id, batchSize)

	for {
		// Check context for cancellation
		select {
		case <-ctx.Done():
			debug.Warning("[DeleteWithProgressStreaming:%d] Context cancelled during deletion", id)
			return ctx.Err()
		default:
		}

		var batchCount, exclDeleted int64
		var nextCursor *uuid.UUID
		err = withDeadlockRetry(ctx, fmt.Sprintf("delete-batch-%d", id), func() error {
			tx, terr := conn.BeginTx(ctx, nil)
			if terr != nil {
				return terr
			}
			defer tx.Rollback()

			// A: delete exclusive/orphan candidates (ref_count <= 1). Report the
			// batch size, how many were deleted, and the next keyset cursor.
			// max(uuid) is unsupported, so the cursor is ORDER BY ... DESC LIMIT 1.
			row := tx.QueryRowContext(ctx, `
				WITH b AS (
					SELECT hash_id FROM deletion_candidates
					WHERE hash_id > $1
					ORDER BY hash_id
					LIMIT $2
				),
				del AS (
					DELETE FROM hashes h USING b
					WHERE h.id = b.hash_id AND h.ref_count <= 1
					RETURNING h.id
				)
				SELECT
					(SELECT COUNT(*) FROM b),
					(SELECT COUNT(*) FROM del),
					(SELECT hash_id FROM b ORDER BY hash_id DESC LIMIT 1)
			`, cursor, batchSize)
			if terr = row.Scan(&batchCount, &exclDeleted, &nextCursor); terr != nil {
				return terr
			}
			if batchCount == 0 {
				return tx.Commit()
			}

			// B: shared remainder - the exclusive hashes' junction rows are already
			// CASCADE-gone, so this deletes only THIS hashlist's junction rows for
			// the shared hashes and decrements their ref_count.
			if _, terr = tx.ExecContext(ctx, `
				WITH b AS (
					SELECT hash_id FROM deletion_candidates
					WHERE hash_id > $1
					ORDER BY hash_id
					LIMIT $2
				),
				del AS (
					DELETE FROM hashlist_hashes hh USING b
					WHERE hh.hashlist_id = $3 AND hh.hash_id = b.hash_id
					RETURNING hh.hash_id
				)
				UPDATE hashes h SET ref_count = GREATEST(h.ref_count - 1, 0)
				FROM del
				WHERE h.id = del.hash_id
			`, cursor, batchSize, id); terr != nil {
				return terr
			}

			return tx.Commit()
		})
		if err != nil {
			debug.Error("[DeleteWithProgressStreaming:%d] Failed deletion batch at cursor %s: %v", id, cursor, err)
			return fmt.Errorf("failed deletion batch for hashlist %d: %w", id, err)
		}

		if batchCount == 0 {
			break // Candidate set exhausted
		}
		cursor = *nextCursor
		processed += batchCount
		hashesDeleted += exclDeleted
		sharedPreserved += batchCount - exclDeleted

		if onProgress != nil {
			onProgress("deleting_hashes", "Removing hashes", processed, totalCandidates, hashesDeleted, 0, sharedPreserved)
		}

		// Progress logging every 500k candidates
		if processed > 0 && processed%500000 < int64(batchSize) {
			debug.Info("[DeleteWithProgressStreaming:%d] Deleting: processed %d/%d (%.1f%%), %d hashes deleted, %d shared preserved",
				id, processed, totalCandidates, float64(processed)/float64(totalCandidates)*100, hashesDeleted, sharedPreserved)
		}
	}

	debug.Info("[DeleteWithProgressStreaming:%d] Single-pass complete: %d candidates processed, %d hashes deleted, %d shared preserved",
		id, processed, hashesDeleted, sharedPreserved)

	// Step 3.5: Pre-emptively SET NULL on cracked_by_task_id to avoid CASCADE bottleneck
	// Get all task_ids from jobs on this hashlist
	taskIDsQuery := `
		SELECT jt.id FROM job_tasks jt
		JOIN job_executions je ON jt.job_execution_id = je.id
		WHERE je.hashlist_id = $1
	`
	taskRows, err := conn.QueryContext(ctx, taskIDsQuery, id)
	if err != nil {
		debug.Error("[DeleteWithProgressStreaming:%d] Failed to get task IDs: %v", id, err)
		return fmt.Errorf("failed to get task IDs for hashlist %d: %w", id, err)
	}
	var taskIDs []uuid.UUID
	for taskRows.Next() {
		var taskID uuid.UUID
		if err := taskRows.Scan(&taskID); err != nil {
			taskRows.Close()
			debug.Error("[DeleteWithProgressStreaming:%d] Failed to scan task ID: %v", id, err)
			return fmt.Errorf("failed to scan task ID for hashlist %d: %w", id, err)
		}
		taskIDs = append(taskIDs, taskID)
	}
	if err = taskRows.Err(); err != nil {
		taskRows.Close()
		debug.Error("[DeleteWithProgressStreaming:%d] Error iterating task rows: %v", id, err)
		return fmt.Errorf("error iterating task rows: %w", err)
	}
	taskRows.Close()

	// Batch SET NULL on cracked_by_task_id (if there are any tasks), one
	// transaction per chunk
	if len(taskIDs) > 0 {
		debug.Info("[DeleteWithProgressStreaming:%d] Pre-emptively clearing cracked_by_task_id for %d tasks", id, len(taskIDs))

		// Count affected hashes first for progress
		var refsTotal int64
		err = conn.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM hashes WHERE cracked_by_task_id = ANY($1)
		`, pq.Array(taskIDs)).Scan(&refsTotal)
		if err != nil {
			debug.Warning("[DeleteWithProgressStreaming:%d] Could not count cracked hashes: %v", id, err)
			refsTotal = 0
		}

		if refsTotal > 0 {
			debug.Info("[DeleteWithProgressStreaming:%d] Clearing cracked_by_task_id for %d hashes", id, refsTotal)

			// Report phase change
			if onProgress != nil {
				onProgress("clearing_references", "Clearing task references", 0, refsTotal, 0, 0, refsTotal)
			}

			// Batch update in chunks to avoid long locks
			const refsBatchSize = 50000
			var refsCleared int64
			for {
				// Check context for cancellation
				select {
				case <-ctx.Done():
					debug.Warning("[DeleteWithProgressStreaming:%d] Context cancelled during refs clearing", id)
					return ctx.Err()
				default:
				}

				var rowsUpdated int64
				err = withDeadlockRetry(ctx, fmt.Sprintf("clear-refs-%d", id), func() error {
					tx, terr := conn.BeginTx(ctx, nil)
					if terr != nil {
						return terr
					}
					defer tx.Rollback()

					result, terr := tx.ExecContext(ctx, `
						UPDATE hashes SET cracked_by_task_id = NULL
						WHERE id IN (
							SELECT id FROM hashes
							WHERE cracked_by_task_id = ANY($1)
							LIMIT $2
						)
					`, pq.Array(taskIDs), refsBatchSize)
					if terr != nil {
						return terr
					}
					rowsUpdated, _ = result.RowsAffected()

					return tx.Commit()
				})
				if err != nil {
					debug.Error("[DeleteWithProgressStreaming:%d] Failed to clear cracked_by_task_id batch: %v", id, err)
					return fmt.Errorf("failed to clear cracked_by_task_id for hashlist %d: %w", id, err)
				}

				if rowsUpdated == 0 {
					break
				}
				refsCleared += rowsUpdated

				// Progress callback every batch
				if onProgress != nil {
					onProgress("clearing_references", "Clearing task references", refsCleared, refsTotal, 0, refsCleared, refsTotal)
				}

				// Progress logging every 500k rows
				if refsCleared > 0 && refsCleared%500000 < int64(refsBatchSize) {
					debug.Info("[DeleteWithProgressStreaming:%d] Cleared cracked_by_task_id: %d/%d (%.1f%%)",
						id, refsCleared, refsTotal, float64(refsCleared)/float64(refsTotal)*100)
				}
			}
			debug.Info("[DeleteWithProgressStreaming:%d] Cleared cracked_by_task_id for %d hashes", id, refsCleared)
		}
	}

	// Report finalizing phase
	if onProgress != nil {
		onProgress("finalizing", "Finalizing deletion", 0, 0, 0, 0, 0)
	}

	// Step 4: Delete hashlist record (CASCADE handles job_executions, agent_hashlists, linked_hashlists)
	// hashlist_hashes is already empty (and ref_counts decremented) and
	// cracked_by_task_id refs cleared, so CASCADE is instant!
	// NOTE on ref_count: junction rows for THIS hashlist are already gone, so no
	// decrement is owed here; the CASCADE removes no junction rows (all were
	// deleted in step 3).
	var hashlistRowsAffected int64
	err = withDeadlockRetry(ctx, fmt.Sprintf("delete-hashlist-row-%d", id), func() error {
		tx, terr := conn.BeginTx(ctx, nil)
		if terr != nil {
			return terr
		}
		defer tx.Rollback()

		result, terr := tx.ExecContext(ctx, `DELETE FROM hashlists WHERE id = $1`, id)
		if terr != nil {
			return terr
		}
		hashlistRowsAffected, _ = result.RowsAffected()

		return tx.Commit()
	})
	if err != nil {
		debug.Error("[DeleteWithProgressStreaming:%d] Failed to delete hashlist record: %v", id, err)
		return fmt.Errorf("failed to delete hashlist %d: %w", id, err)
	}
	if hashlistRowsAffected == 0 {
		return fmt.Errorf("hashlist %d not found for deletion: %w", id, ErrNotFound)
	}
	debug.Info("[DeleteWithProgressStreaming:%d] Deleted hashlist record (CASCADE handled jobs, agents, linked)", id)

	// Final phase: PRECHECK RETENTION PRUNE. Physically removes this list's
	// contributed plaintexts from the precheck caches where NO surviving live
	// cracked hash still holds them (EXISTENCE rule - same as the sync path).
	// Batched with deadlock retry, consistent with this function's per-batch
	// tx architecture: a crash mid-prune leaves at most a bounded window of
	// plaintext, which precheck.Service.PruneOrphans (reconciler-tick backstop)
	// converges to zero. Victim password set = the step-2b session snapshot.
	const pruneBatch = 50000
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var batchPruned int64
		err = withDeadlockRetry(ctx, fmt.Sprintf("precheck-prune-%d", id), func() error {
			tx, terr := conn.BeginTx(ctx, nil)
			if terr != nil {
				return terr
			}
			defer tx.Rollback()

			var corpusPruned, digestPruned int64
			if terr = tx.QueryRowContext(ctx, `
				WITH victims AS (
					SELECT dp.password
					FROM deleted_cracked_pwds dp
					WHERE NOT EXISTS (
						SELECT 1 FROM hashes h
						WHERE h.is_cracked = TRUE AND h.password = dp.password
					)
					ORDER BY dp.password
					LIMIT $1
				),
				clear AS (
					DELETE FROM deleted_cracked_pwds dp
					USING victims v WHERE dp.password = v.password
					RETURNING 1
				),
				dcorp AS (
					DELETE FROM precheck_corpus c
					USING victims v WHERE c.password = v.password
					RETURNING 1
				),
				ddig AS (
					DELETE FROM cracked_digests cd
					USING victims v WHERE cd.password = v.password
					RETURNING 1
				)
				SELECT COALESCE((SELECT COUNT(*) FROM dcorp), 0),
				       COALESCE((SELECT COUNT(*) FROM ddig), 0),
				       COALESCE((SELECT COUNT(*) FROM clear), 0)
			`, pruneBatch).Scan(&corpusPruned, &digestPruned, &batchPruned); terr != nil {
				return terr
			}
			if corpusPruned+digestPruned > 0 {
				debug.Info("[DeleteWithProgressStreaming:%d] Retention prune batch removed %d corpus + %d digest entries", id, corpusPruned, digestPruned)
			}

			return tx.Commit()
		})
		if err != nil {
			debug.Error("[DeleteWithProgressStreaming:%d] Failed precheck retention prune batch: %v", id, err)
			// Non-fatal for the delete itself (the data is gone; the backstop
			// sweeps any residue). Continue to completion.
			debug.Warning("[DeleteWithProgressStreaming:%d] retention prune incomplete; reconciler backstop will finish it", id)
			break
		}
		if batchPruned < pruneBatch {
			break // snapshot exhausted
		}
	}

	// Deletion is complete. The single-pass in Step 3 already removed every
	// exclusive hash (and swept any pre-existing ref_count<=1 drift among the
	// candidates), so there is no separate orphan-cleanup pass to run and no hash
	// is left at ref_count = 0. ref_count == junction still holds for every shared
	// hash that was kept.
	if onProgress != nil {
		onProgress("completed", "Deletion complete", totalCandidates, totalCandidates, hashesDeleted, 0, sharedPreserved)
	}

	debug.Info("[DeleteWithProgressStreaming:%d] Hashlist deletion completed successfully (%d hashes deleted, %d shared preserved).",
		id, hashesDeleted, sharedPreserved)
	return nil
}

// withDeadlockRetry runs fn with bounded retries on PostgreSQL deadlock aborts
// (SQLSTATE 40P01). Callers must ensure fn's side effects are transaction-scoped
// and idempotent-from-scratch (begin -> work -> commit), so a retry after a
// deadlock rolls forward without duplicating already-committed work.
func withDeadlockRetry(ctx context.Context, name string, fn func() error) error {
	const maxAttempts = 3
	delays := []time.Duration{100 * time.Millisecond, 400 * time.Millisecond, 1 * time.Second}

	for attempt := 1; ; attempt++ {
		err := fn()
		if err == nil {
			return nil
		}
		if attempt > maxAttempts {
			return fmt.Errorf("%s: failed after %d attempts: %w", name, attempt-1, err)
		}
		pqErr, isPQ := err.(*pq.Error)
		if !isPQ || string(pqErr.Code) != "40P01" {
			return err // Non-deadlock errors surface immediately
		}
		delay := delays[attempt-1]
		debug.Warning("[%s] Deadlock (40P01) on attempt %d/%d; retrying in %s", name, attempt, maxAttempts, delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

// Helper function to join conditions (replace with strings.Join if no args involved)
func joinConditions(conditions []string, separator string) string {
	if len(conditions) == 0 {
		return ""
	}
	result := conditions[0]
	for i := 1; i < len(conditions); i++ {
		result += separator + conditions[i]
	}
	return result
}

// UpdateStatsAndStatusWithPath updates the hash counts, status, error message, and file path of a hashlist after processing.
func (r *HashListRepository) UpdateStatsAndStatusWithPath(ctx context.Context, id int64, totalHashes, crackedHashes int, status, errorMessage, filePath string) error {
	query := `
		UPDATE hashlists
		SET total_hashes = $1, cracked_hashes = $2, status = $3, error_message = $4, file_path = $5, updated_at = $6
		WHERE id = $7
	`
	result, err := r.db.ExecContext(ctx, query, totalHashes, crackedHashes, status, errorMessage, filePath, time.Now(), id)
	if err != nil {
		return fmt.Errorf("failed to update hashlist stats, status and path for %d: %w", id, err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		// Log warning
	} else if rowsAffected == 0 {
		return fmt.Errorf("hashlist %d not found for stats/status/path update: %w", id, ErrNotFound)
	}
	return nil
}

// IncrementCrackedCount atomically increases the cracked_hashes count for a specific hashlist.
func (r *HashListRepository) IncrementCrackedCount(ctx context.Context, id int64, count int) error {
	if count <= 0 {
		return nil // Nothing to increment
	}
	query := `
		UPDATE hashlists
		SET cracked_hashes = cracked_hashes + $1, updated_at = $2
		WHERE id = $3
	`
	result, err := r.db.ExecContext(ctx, query, count, time.Now(), id)
	if err != nil {
		return fmt.Errorf("failed to increment cracked count for hashlist %d: %w", id, err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		// Log warning
		debug.Warning("Error checking rows affected after incrementing cracked count for hashlist %d: %v", id, err)
	} else if rowsAffected == 0 {
		// This might happen if the hashlist was deleted between processing steps, log as warning.
		debug.Warning("Hashlist %d not found when trying to increment cracked count.", id)
	}
	return nil
}

// IncrementCrackedCountTx atomically increments the cracked hashes count for a hashlist within a transaction.
func (r *HashListRepository) IncrementCrackedCountTx(tx *sql.Tx, id int64, count int) error {
	query := `UPDATE hashlists SET cracked_hashes = cracked_hashes + $1, updated_at = $2 WHERE id = $3`
	_, err := tx.Exec(query, count, time.Now(), id) // Use tx.Exec instead of r.db.ExecContext
	if err != nil {
		return fmt.Errorf("failed to increment cracked count for hashlist %d within transaction: %w", id, err)
	}
	return nil
}

// SyncCrackedCount updates the cracked_hashes count for a hashlist to match the actual count of cracked hashes.
// This ensures the cached count reflects reality, including pre-cracked hashes from previous uploads.
func (r *HashListRepository) SyncCrackedCount(ctx context.Context, hashlistID int64) error {
	query := `
		UPDATE hashlists 
		SET cracked_hashes = (
			SELECT COUNT(*) 
			FROM hashlist_hashes hh 
			JOIN hashes h ON hh.hash_id = h.id 
			WHERE hh.hashlist_id = $1 AND h.is_cracked = true
		),
		updated_at = $2
		WHERE id = $1
	`
	result, err := r.db.ExecContext(ctx, query, hashlistID, time.Now())
	if err != nil {
		return fmt.Errorf("failed to sync cracked count for hashlist %d: %w", hashlistID, err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		debug.Warning("Could not get rows affected after syncing cracked count for hashlist %d: %v", hashlistID, err)
	} else if rowsAffected == 0 {
		return fmt.Errorf("hashlist %d not found for cracked count sync: %w", hashlistID, ErrNotFound)
	}

	return nil
}

// IsExcludedFromPotfile checks if a hashlist is excluded from potfile
func (r *HashListRepository) IsExcludedFromPotfile(ctx context.Context, hashlistID int64) (bool, error) {
	query := `SELECT exclude_from_potfile FROM hashlists WHERE id = $1`
	var excluded bool
	err := r.db.QueryRowContext(ctx, query, hashlistID).Scan(&excluded)
	if err != nil {
		if err == sql.ErrNoRows {
			return false, fmt.Errorf("hashlist with ID %d not found: %w", hashlistID, ErrNotFound)
		}
		return false, fmt.Errorf("failed to check potfile exclusion for hashlist %d: %w", hashlistID, err)
	}
	return excluded, nil
}

// GetHashlistsContainingHashes returns all hashlists that contain any of the specified hash values
// This is used to find all hashlists affected by newly cracked hashes for cross-hashlist updates
func (r *HashListRepository) GetHashlistsContainingHashes(ctx context.Context, hashValues []string) ([]models.HashList, error) {
	if len(hashValues) == 0 {
		return []models.HashList{}, nil
	}

	query := `
		SELECT DISTINCT hl.id, hl.name, hl.hash_type_id, hl.total_hashes,
		       hl.cracked_hashes, hl.user_id, hl.client_id, hl.created_at, hl.updated_at,
		       hl.status, hl.exclude_from_potfile, hl.exclude_from_client_potfile
		FROM hashlists hl
		JOIN hashlist_hashes hh ON hl.id = hh.hashlist_id
		JOIN hashes h ON hh.hash_id = h.id
		WHERE md5(h.hash_value) IN (SELECT md5(v) FROM unnest($1::text[]) AS v)
		  AND h.hash_value = ANY($1)
		ORDER BY hl.id`

	rows, err := r.db.QueryContext(ctx, query, pq.Array(hashValues))
	if err != nil {
		return nil, fmt.Errorf("failed to query hashlists containing hashes: %w", err)
	}
	defer rows.Close()

	var hashlists []models.HashList
	for rows.Next() {
		var hl models.HashList
		var clientID sql.NullString
		err := rows.Scan(&hl.ID, &hl.Name, &hl.HashTypeID, &hl.TotalHashes,
			&hl.CrackedHashes, &hl.UserID, &clientID, &hl.CreatedAt, &hl.UpdatedAt,
			&hl.Status, &hl.ExcludeFromPotfile, &hl.ExcludeFromClientPotfile)
		if err != nil {
			return nil, fmt.Errorf("failed to scan hashlist: %w", err)
		}

		if clientID.Valid {
			if parsedUUID, parseErr := uuid.Parse(clientID.String); parseErr == nil {
				hl.ClientID = parsedUUID
			}
		}

		hashlists = append(hashlists, hl)
	}

	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating hashlists: %w", err)
	}

	return hashlists, nil
}

// GetUncrackedHashCount returns the number of uncracked hashes for a given hashlist
// Used for progressive effective keyspace refinement when hashlist changes
func (r *HashListRepository) GetUncrackedHashCount(ctx context.Context, hashlistID int64) (int, error) {
	query := `
		SELECT COUNT(DISTINCT h.id)
		FROM hashes h
		JOIN hashlist_hashes hh ON h.id = hh.hash_id
		WHERE hh.hashlist_id = $1 AND h.is_cracked = false`

	var count int
	err := r.db.QueryRowContext(ctx, query, hashlistID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to get uncracked hash count: %w", err)
	}

	return count, nil
}

// LinkHashlists creates a bidirectional link between two hashlists
func (r *HashListRepository) LinkHashlists(ctx context.Context, hashlistID1, hashlistID2 int64, linkType string) error {
	query := `
		INSERT INTO linked_hashlists (hashlist_id_1, hashlist_id_2, link_type, created_at)
		VALUES ($1, $2, $3, $4)
	`
	_, err := r.db.ExecContext(ctx, query, hashlistID1, hashlistID2, linkType, time.Now())
	if err != nil {
		return fmt.Errorf("failed to link hashlists %d and %d: %w", hashlistID1, hashlistID2, err)
	}
	return nil
}

// CountJobExecutions returns the number of job_executions for a given hashlist.
// Used to report stats during hashlist deletion.
func (r *HashListRepository) CountJobExecutions(ctx context.Context, hashlistID int64) (int64, error) {
	var count int64
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM job_executions WHERE hashlist_id = $1`, hashlistID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to count job_executions for hashlist %d: %w", hashlistID, err)
	}
	return count, nil
}

// GetLinkedHashlist returns the linked hashlist for a given hashlist ID
func (r *HashListRepository) GetLinkedHashlist(ctx context.Context, hashlistID int64, linkType string) (*models.HashList, error) {
	// Check both directions: either hashlist_id_1 or hashlist_id_2 could be our ID
	query := `
		SELECT hl.id, hl.name, hl.user_id, hl.client_id, hl.hash_type_id,
		       hl.total_hashes, hl.cracked_hashes, hl.status, hl.error_message,
		       hl.exclude_from_potfile, hl.exclude_from_client_potfile, hl.created_at, hl.updated_at
		FROM hashlists hl
		INNER JOIN linked_hashlists lhl ON (
			(lhl.hashlist_id_1 = $1 AND lhl.hashlist_id_2 = hl.id) OR
			(lhl.hashlist_id_2 = $1 AND lhl.hashlist_id_1 = hl.id)
		)
		WHERE lhl.link_type = $2
		LIMIT 1
	`

	var hl models.HashList
	var clientID sql.NullString
	var errorMessage sql.NullString

	err := r.db.QueryRowContext(ctx, query, hashlistID, linkType).Scan(
		&hl.ID,
		&hl.Name,
		&hl.UserID,
		&clientID,
		&hl.HashTypeID,
		&hl.TotalHashes,
		&hl.CrackedHashes,
		&hl.Status,
		&errorMessage,
		&hl.ExcludeFromPotfile,
		&hl.ExcludeFromClientPotfile,
		&hl.CreatedAt,
		&hl.UpdatedAt,
	)

	if err == sql.ErrNoRows {
		return nil, nil // No linked hashlist found
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get linked hashlist for %d: %w", hashlistID, err)
	}

	// Handle nullable fields
	if clientID.Valid {
		if parsedUUID, err := uuid.Parse(clientID.String); err == nil {
			hl.ClientID = parsedUUID
		}
	}
	hl.ErrorMessage = errorMessage

	return &hl, nil
}

// ListWithTeamFilter returns hashlists filtered by team access
func (r *HashListRepository) ListWithTeamFilter(ctx context.Context, params ListHashlistsParams) ([]models.HashList, int64, error) {
	var baseQuery, countQuery string
	var args []interface{}
	argIndex := 1

	if !params.TeamsEnabled {
		// Teams not enabled — use normal unfiltered list
		hashlists, count, err := r.List(ctx, params)
		return hashlists, int64(count), err
	}
	if len(params.TeamIDs) == 0 {
		// Teams enabled but user has no teams — return empty (fail-closed)
		return []models.HashList{}, 0, nil
	}

	// Build team-filtered query
	teamPlaceholders := make([]string, len(params.TeamIDs))
	for i, id := range params.TeamIDs {
		teamPlaceholders[i] = fmt.Sprintf("$%d", argIndex)
		args = append(args, id)
		argIndex++
	}

	// Filter via client_teams join
	// NOTE: joins clients (c) so the team-scoped path returns the client name and the
	// client potfile-policy flags at parity with List(); without this, non-admin team
	// members see "-" for the client and the potfile-removal actions are disabled (#48).
	baseQuery = fmt.Sprintf(`
		SELECT DISTINCT h.id, h.name, h.hash_type_id, h.total_hashes, h.cracked_hashes,
		       h.user_id, h.client_id, h.status, h.created_at, h.updated_at, h.archived_at,
		       h.invalid_count, h.total_input_lines, h.validation_notice,
		       c.name AS client_name,
		       c.exclude_from_potfile AS client_exclude_from_global,
		       c.exclude_from_client_potfile AS client_exclude_from_client,
		       c.remove_from_global_potfile_on_hashlist_delete,
		       c.remove_from_client_potfile_on_hashlist_delete
		FROM hashlists h
		LEFT JOIN client_teams ct ON h.client_id = ct.client_id
		LEFT JOIN clients c ON h.client_id = c.id
		WHERE (
			ct.team_id IN (%s)`, strings.Join(teamPlaceholders, ", "))

	// Optionally include hashlists owned by user (for legacy hashlists without clients)
	if params.IncludeOwned && params.UserID != nil {
		baseQuery += fmt.Sprintf(` OR (h.client_id IS NULL AND h.user_id = $%d)`, argIndex)
		args = append(args, *params.UserID)
		argIndex++
	}

	baseQuery += `)`

	// Apply additional filters
	if params.ClientID != nil {
		baseQuery += fmt.Sprintf(` AND h.client_id = $%d`, argIndex)
		args = append(args, *params.ClientID)
		argIndex++
	}

	if params.Status != nil {
		baseQuery += fmt.Sprintf(` AND h.status = $%d`, argIndex)
		args = append(args, *params.Status)
		argIndex++
	}

	if params.NameLike != nil && *params.NameLike != "" {
		baseQuery += fmt.Sprintf(` AND LOWER(h.name) LIKE LOWER($%d)`, argIndex)
		args = append(args, "%"+*params.NameLike+"%")
		argIndex++
	}

	if !params.IncludeArchived {
		baseQuery += ` AND h.archived_at IS NULL`
	}

	// Count query
	countQuery = `SELECT COUNT(*) FROM (` + baseQuery + `) AS filtered`

	var total int64
	err := r.db.QueryRowContext(ctx, countQuery, args...).Scan(&total)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to count hashlists: %w", err)
	}

	// Add ordering and pagination
	baseQuery += hashlistOrderByClause(params.SortBy, params.Order)

	if params.Limit > 0 {
		baseQuery += fmt.Sprintf(` LIMIT $%d`, argIndex)
		args = append(args, params.Limit)
		argIndex++

		if params.Offset > 0 {
			baseQuery += fmt.Sprintf(` OFFSET $%d`, argIndex)
			args = append(args, params.Offset)
		}
	}

	rows, err := r.db.QueryContext(ctx, baseQuery, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to query hashlists: %w", err)
	}
	defer rows.Close()

	hashlists := []models.HashList{} // non-nil so an empty result marshals to [] not null (issue #114)
	for rows.Next() {
		var h models.HashList
		var clientID sql.Null[uuid.UUID]
		var archivedAt sql.NullTime
		var validationNoticeNS sql.NullString
		var clientName sql.NullString
		var clientExcludeFromGlobalPotfile sql.NullBool
		var clientExcludeFromClientPotfile sql.NullBool
		var clientRemoveFromGlobalOnDelete sql.NullBool
		var clientRemoveFromClientOnDelete sql.NullBool
		err := rows.Scan(
			&h.ID, &h.Name, &h.HashTypeID, &h.TotalHashes, &h.CrackedHashes,
			&h.UserID, &clientID, &h.Status, &h.CreatedAt, &h.UpdatedAt, &archivedAt,
			&h.InvalidCount, &h.TotalInputLines, &validationNoticeNS,
			&clientName,
			&clientExcludeFromGlobalPotfile, &clientExcludeFromClientPotfile,
			&clientRemoveFromGlobalOnDelete, &clientRemoveFromClientOnDelete,
		)
		if err != nil {
			return nil, 0, fmt.Errorf("failed to scan hashlist: %w", err)
		}

		if clientID.Valid {
			h.ClientID = clientID.V
		}
		if archivedAt.Valid {
			h.ArchivedAt = &archivedAt.Time
		}
		if validationNoticeNS.Valid {
			h.ValidationNotice = &validationNoticeNS.String
		}
		if clientName.Valid {
			h.ClientName = &clientName.String
		}
		if clientExcludeFromGlobalPotfile.Valid {
			h.ClientExcludeFromGlobalPotfile = &clientExcludeFromGlobalPotfile.Bool
		}
		if clientExcludeFromClientPotfile.Valid {
			h.ClientExcludeFromClientPotfile = &clientExcludeFromClientPotfile.Bool
		}
		if clientRemoveFromGlobalOnDelete.Valid {
			h.ClientRemoveFromGlobalOnDelete = &clientRemoveFromGlobalOnDelete.Bool
		}
		if clientRemoveFromClientOnDelete.Valid {
			h.ClientRemoveFromClientOnDelete = &clientRemoveFromClientOnDelete.Bool
		}

		hashlists = append(hashlists, h)
	}

	return hashlists, total, rows.Err()
}

// Archive sets the archived_at timestamp on a hashlist, hiding it from default views.
func (r *HashListRepository) Archive(ctx context.Context, id int64) error {
	query := `UPDATE hashlists SET archived_at = NOW(), updated_at = NOW() WHERE id = $1 AND archived_at IS NULL`
	result, err := r.db.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("failed to archive hashlist %d: %w", id, err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		debug.Warning("Could not get rows affected after archiving hashlist %d: %v", id, err)
	} else if rowsAffected == 0 {
		return fmt.Errorf("hashlist %d not found or already archived: %w", id, ErrNotFound)
	}
	return nil
}

// Unarchive clears the archived_at timestamp on a hashlist, making it visible in default views.
func (r *HashListRepository) Unarchive(ctx context.Context, id int64) error {
	query := `UPDATE hashlists SET archived_at = NULL, updated_at = NOW() WHERE id = $1 AND archived_at IS NOT NULL`
	result, err := r.db.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("failed to unarchive hashlist %d: %w", id, err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		debug.Warning("Could not get rows affected after unarchiving hashlist %d: %v", id, err)
	} else if rowsAffected == 0 {
		return fmt.Errorf("hashlist %d not found or not archived: %w", id, ErrNotFound)
	}
	return nil
}

// HasActiveJobs checks if a hashlist has any pending or running job executions.
func (r *HashListRepository) HasActiveJobs(ctx context.Context, hashlistID int64) (bool, error) {
	query := `SELECT EXISTS(SELECT 1 FROM job_executions WHERE hashlist_id = $1 AND status IN ('pending', 'running'))`
	var exists bool
	err := r.db.QueryRowContext(ctx, query, hashlistID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("failed to check active jobs for hashlist %d: %w", hashlistID, err)
	}
	return exists, nil
}
