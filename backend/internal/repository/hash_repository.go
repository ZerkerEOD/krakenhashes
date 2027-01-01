package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/john"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/precheck"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// HashRepository handles database operations for individual hashes and their associations.
type HashRepository struct {
	db *db.DB
}

// NewHashRepository creates a new instance of HashRepository.
func NewHashRepository(database *db.DB) *HashRepository {
	return &HashRepository{db: database}
}

// GetByHashValues retrieves existing hashes based on a list of hash values.
func (r *HashRepository) GetByHashValues(ctx context.Context, hashValues []string) ([]*models.Hash, error) {
	if len(hashValues) == 0 {
		return []*models.Hash{}, nil
	}

	query := `
		SELECT id, hash_value, original_hash, hash_type_id, is_cracked, password, last_updated, username, domain
		FROM hashes
		WHERE md5(hash_value) IN (SELECT md5(v) FROM unnest($1::text[]) AS v)
		  AND hash_value = ANY($1)
	`
	rows, err := r.db.QueryContext(ctx, query, pq.Array(hashValues))
	if err != nil {
		return nil, fmt.Errorf("failed to get hashes by values: %w", err)
	}
	defer rows.Close()

	var hashes []*models.Hash
	for rows.Next() {
		var hash models.Hash
		if err := rows.Scan(
			&hash.ID,
			&hash.HashValue,
			&hash.OriginalHash,
			&hash.HashTypeID,
			&hash.IsCracked,
			&hash.Password,
			&hash.LastUpdated,
			&hash.Username,
			&hash.Domain,
		); err != nil {
			return nil, fmt.Errorf("failed to scan hash row: %w", err)
		}
		hashes = append(hashes, &hash)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating hash rows: %w", err)
	}

	return hashes, nil
}

// LMHashMatch contains a hash and which half (first or second) matched the search
type LMHashMatch struct {
	Hash        *models.Hash
	MatchedHalf string // "first" or "second"
}

// GetByHashValuesLMPartial finds LM hashes by matching 16-char half hashes
// against the first or second 16 characters of full 32-char LM hashes.
// Returns a map of: 16-char search half -> list of matching hashes with position indicator
func (r *HashRepository) GetByHashValuesLMPartial(ctx context.Context, hashHalves []string) (map[string][]*LMHashMatch, error) {
	if len(hashHalves) == 0 {
		return make(map[string][]*LMHashMatch), nil
	}

	// Query that matches each 16-char half against LEFT or RIGHT of full hash
	// and returns which position matched
	query := `
		SELECT
			h.id, h.hash_value, h.original_hash, h.hash_type_id, h.is_cracked,
			h.password, h.last_updated, h.username, h.domain,
			search_half,
			CASE
				WHEN LEFT(h.hash_value, 16) = search_half THEN 'first'
				WHEN RIGHT(h.hash_value, 16) = search_half THEN 'second'
			END AS matched_half
		FROM hashes h
		CROSS JOIN LATERAL unnest($1::text[]) AS search_half
		WHERE (LEFT(h.hash_value, 16) = search_half OR RIGHT(h.hash_value, 16) = search_half)
		  AND h.hash_type_id = 3000
	`

	rows, err := r.db.QueryContext(ctx, query, pq.Array(hashHalves))
	if err != nil {
		return nil, fmt.Errorf("failed to get LM hashes by partial values: %w", err)
	}
	defer rows.Close()

	// Build map: 16-char half -> list of matches
	result := make(map[string][]*LMHashMatch)
	for rows.Next() {
		var hash models.Hash
		var searchHalf string
		var matchedHalf string

		if err := rows.Scan(
			&hash.ID,
			&hash.HashValue,
			&hash.OriginalHash,
			&hash.HashTypeID,
			&hash.IsCracked,
			&hash.Password,
			&hash.LastUpdated,
			&hash.Username,
			&hash.Domain,
			&searchHalf,
			&matchedHalf,
		); err != nil {
			return nil, fmt.Errorf("failed to scan LM hash row: %w", err)
		}

		match := &LMHashMatch{
			Hash:        &hash,
			MatchedHalf: matchedHalf,
		}

		result[searchHalf] = append(result[searchHalf], match)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating LM hash rows: %w", err)
	}

	return result, nil
}

// CreateBatch inserts multiple new hash records into the database.
// It returns the newly created hashes (potentially with updated IDs from the DB, though UUIDs are generated client-side here).
func (r *HashRepository) CreateBatch(ctx context.Context, hashes []*models.Hash) ([]*models.Hash, error) {
	debug.Debug("[DB:CreateBatch] Received %d hashes to create", len(hashes))
	if len(hashes) == 0 {
		return []*models.Hash{}, nil
	}

	txn, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to begin transaction for batch hash create: %w", err)
	}
	defer txn.Rollback() // Rollback if commit isn't reached

	// Build multi-row INSERT query for better performance
	query := `INSERT INTO hashes (id, hash_value, original_hash, username, domain, hash_type_id, is_cracked, password, last_updated) VALUES `
	args := make([]interface{}, 0, len(hashes)*9)

	for i, hash := range hashes {
		// Generate UUID if not already set (though handler usually does this)
		if hash.ID == uuid.Nil {
			hash.ID = uuid.New()
		}
		if hash.LastUpdated.IsZero() {
			hash.LastUpdated = time.Now()
		}

		if i > 0 {
			query += ", "
		}

		// Add placeholders for this hash's 9 parameters
		baseParam := i * 9
		query += fmt.Sprintf("($%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d)",
			baseParam+1, baseParam+2, baseParam+3, baseParam+4, baseParam+5,
			baseParam+6, baseParam+7, baseParam+8, baseParam+9)

		// Add parameters in the correct order
		args = append(args,
			hash.ID,
			hash.HashValue,
			hash.OriginalHash,
			hash.Username,
			hash.Domain,
			hash.HashTypeID,
			hash.IsCracked,
			hash.Password,
			hash.LastUpdated,
		)
	}

	debug.Debug("[DB:CreateBatch] Executing multi-row INSERT for %d hashes", len(hashes))
	_, err = txn.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to execute batch hash insert: %w", err)
	}

	if err = txn.Commit(); err != nil {
		return nil, fmt.Errorf("failed to commit transaction for batch hash create: %w", err)
	}
	debug.Info("[DB:CreateBatch] Transaction committed successfully for %d hashes", len(hashes))

	// Since ON CONFLICT DO NOTHING doesn't return IDs, and we generate UUIDs client-side,
	// we return the original input slice. The caller needs GetByHashValues to get actual DB state if needed.
	return hashes, nil
}

// UpdateBatch updates multiple existing hash records, typically for cracking status.
func (r *HashRepository) UpdateBatch(ctx context.Context, hashes []*models.Hash) error {
	if len(hashes) == 0 {
		return nil
	}

	txn, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction for batch hash update: %w", err)
	}
	defer txn.Rollback()

	// Build UPDATE FROM VALUES query for better performance
	query := `UPDATE hashes h SET
		is_cracked = v.is_cracked,
		password = v.password,
		username = COALESCE(h.username, v.username),
		domain = COALESCE(h.domain, v.domain),
		last_updated = v.last_updated
	FROM (VALUES `

	args := make([]interface{}, 0, len(hashes)*6)
	validHashes := 0

	for _, hash := range hashes {
		if hash.ID == uuid.Nil {
			debug.Warning("Skipping hash update for hash value %s due to missing ID", hash.HashValue)
			continue
		}

		if validHashes > 0 {
			query += ", "
		}

		// Add placeholders for this hash's 6 parameters
		baseParam := validHashes * 6
		query += fmt.Sprintf("($%d::uuid, $%d::boolean, $%d::text, $%d::text, $%d::text, $%d::timestamp)",
			baseParam+1, baseParam+2, baseParam+3, baseParam+4, baseParam+5, baseParam+6)

		// Add parameters in the correct order
		args = append(args,
			hash.ID,
			hash.IsCracked,
			hash.Password,
			hash.Username,
			hash.Domain,
			time.Now(),
		)
		validHashes++
	}

	if validHashes == 0 {
		return nil // Nothing to update
	}

	query += `) AS v(id, is_cracked, password, username, domain, last_updated) WHERE h.id = v.id`

	debug.Debug("[DB:UpdateBatch] Executing multi-row UPDATE for %d hashes", validHashes)
	result, err := txn.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("failed to execute batch hash update: %w", err)
	}

	rowsAffected, _ := result.RowsAffected()
	debug.Info("[DB:UpdateBatch] Updated %d hash records", rowsAffected)

	if err = txn.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction for batch hash update: %w", err)
	}

	return nil
}

// AddBatchToHashList creates association records between a hashlist and multiple hashes.
// ref_count is bumped for exactly the rows actually inserted (RETURNING from the
// CTE), keeping hashes.ref_count == junction count for the affected hashes.
func (r *HashRepository) AddBatchToHashList(ctx context.Context, associations []*models.HashListHash) error {
	if len(associations) == 0 {
		return nil
	}

	txn, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction for batch hashlist association: %w", err)
	}
	defer txn.Rollback()

	// Build multi-row INSERT query for better performance
	query := `WITH ins AS (
		INSERT INTO hashlist_hashes (hashlist_id, hash_id) VALUES `
	args := make([]interface{}, 0, len(associations)*2)
	validAssociations := 0

	for _, assoc := range associations {
		if assoc.HashID == uuid.Nil {
			debug.Warning("Skipping hashlist association due to missing HashID (List: %d, Hash: %s)", assoc.HashlistID, assoc.HashID)
			continue
		}

		if validAssociations > 0 {
			query += ", "
		}

		// Add placeholders for this association's 2 parameters
		baseParam := validAssociations * 2
		query += fmt.Sprintf("($%d, $%d)", baseParam+1, baseParam+2)

		// Add parameters
		args = append(args, assoc.HashlistID, assoc.HashID)
		validAssociations++
	}

	if validAssociations == 0 {
		return nil // Nothing to insert
	}

	query += `) ON CONFLICT (hashlist_id, hash_id) DO NOTHING RETURNING hash_id)
		UPDATE hashes h
		SET ref_count = h.ref_count + 1
		WHERE h.id IN (SELECT hash_id FROM ins)`

	debug.Debug("[DB:AddBatchToHashList] Executing multi-row INSERT for %d associations", validAssociations)
	_, err = txn.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("failed to execute batch hashlist association: %w", err)
	}

	if err = txn.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction for batch hashlist association: %w", err)
	}
	debug.Info("[DB:AddBatchToHashList] Transaction committed successfully for %d associations", validAssociations)

	return nil
}

// BulkImportResult contains statistics from a bulk import operation
type BulkImportResult struct {
	TotalRows      int64
	NewHashes      int64
	UpdatedHashes  int64
	Associations   int64
	CrackedInBatch int64
}

// BulkImportHashes uses PostgreSQL COPY for high-speed bulk import of hashes.
// This method is 10-20x faster than batched INSERT for large datasets (100K+ rows).
// It handles deduplication, updating existing hashes with new crack info, and creating associations.
func (r *HashRepository) BulkImportHashes(ctx context.Context, hashes []*models.Hash, hashlistID int64) (*BulkImportResult, error) {
	if len(hashes) == 0 {
		return &BulkImportResult{}, nil
	}

	debug.Info("[BulkImport:%d] Starting bulk import of %d hashes using COPY", hashlistID, len(hashes))
	startTime := time.Now()

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to begin transaction for bulk import: %w", err)
	}
	defer tx.Rollback()

	// 1. Create temp table for staging data
	_, err = tx.ExecContext(ctx, `
		CREATE TEMP TABLE temp_hash_import (
			hash_value TEXT NOT NULL,
			original_hash TEXT NOT NULL,
			username TEXT,
			domain TEXT,
			hash_type_id INT NOT NULL,
			is_cracked BOOLEAN NOT NULL DEFAULT FALSE,
			password TEXT
		) ON COMMIT DROP
	`)
	if err != nil {
		return nil, fmt.Errorf("failed to create temp table: %w", err)
	}
	debug.Debug("[BulkImport:%d] Created temp table", hashlistID)

	// 2. COPY data into temp table using pq.CopyIn
	stmt, err := tx.PrepareContext(ctx, pq.CopyIn("temp_hash_import",
		"hash_value", "original_hash", "username", "domain", "hash_type_id", "is_cracked", "password"))
	if err != nil {
		return nil, fmt.Errorf("failed to prepare COPY statement: %w", err)
	}

	// Stream all hashes into the temp table
	for _, h := range hashes {
		var username, domain, password interface{}
		if h.Username != nil {
			username = *h.Username
		}
		if h.Domain != nil {
			domain = *h.Domain
		}
		if h.Password != nil {
			password = *h.Password
		}

		_, err = stmt.ExecContext(ctx, h.HashValue, h.OriginalHash, username, domain, h.HashTypeID, h.IsCracked, password)
		if err != nil {
			stmt.Close()
			return nil, fmt.Errorf("failed to exec COPY for hash: %w", err)
		}
	}

	// Close the COPY statement to flush all data
	if err = stmt.Close(); err != nil {
		return nil, fmt.Errorf("failed to close COPY statement: %w", err)
	}
	debug.Debug("[BulkImport:%d] COPY completed in %v", hashlistID, time.Since(startTime))

	// 3. Deduplicate within the temp table (keep first occurrence)
	_, err = tx.ExecContext(ctx, `
		DELETE FROM temp_hash_import t1
		USING (
			SELECT MIN(ctid) as min_ctid, original_hash
			FROM temp_hash_import
			GROUP BY original_hash
			HAVING COUNT(*) > 1
		) t2
		WHERE t1.original_hash = t2.original_hash
		AND t1.ctid != t2.min_ctid
	`)
	if err != nil {
		return nil, fmt.Errorf("failed to deduplicate temp table: %w", err)
	}

	// 4. Insert NEW hashes using ON CONFLICT DO NOTHING (requires the unique index on
	// md5(original_hash); a raw-text index cannot hold hashes over ~2.7 KB, GH #88)
	// This is MUCH faster than NOT EXISTS subquery which did full table scans.
	// New hashes are inserted at ref_count = 1 (each gets exactly one junction row
	// in step 6) and their ids are captured, so step 6 bumps ref_count ONLY for
	// pre-existing hashes. This avoids a second, non-HOT ref_count UPDATE over
	// every freshly inserted row - that update re-maintained all ~10 indexes and
	// roughly doubled the time to add a new large hashlist.
	if _, err = tx.ExecContext(ctx, `CREATE TEMP TABLE temp_new_hash_ids (id uuid PRIMARY KEY) ON COMMIT DROP`); err != nil {
		return nil, fmt.Errorf("failed to create new-id temp table: %w", err)
	}
	insertResult, err := tx.ExecContext(ctx, `
		WITH ins AS (
			INSERT INTO hashes (id, hash_value, original_hash, username, domain, hash_type_id, is_cracked, password, last_updated, cracked_at, ref_count)
			SELECT gen_random_uuid(), t.hash_value, t.original_hash, t.username, t.domain, t.hash_type_id, t.is_cracked, t.password, NOW(), CASE WHEN t.is_cracked THEN NOW() ELSE NULL END, 1
			FROM temp_hash_import t
			ON CONFLICT (md5(original_hash)) DO NOTHING
			RETURNING id
		)
		INSERT INTO temp_new_hash_ids (id) SELECT id FROM ins
	`)
	if err != nil {
		return nil, fmt.Errorf("failed to insert new hashes: %w", err)
	}
	newHashes, _ := insertResult.RowsAffected()
	debug.Debug("[BulkImport:%d] Inserted %d new hashes", hashlistID, newHashes)

	// 5. Update existing hashes that now have passwords (were cracked in this import)
	updateResult, err := tx.ExecContext(ctx, `
		UPDATE hashes h
		SET is_cracked = TRUE,
		    password = t.password,
		    username = COALESCE(h.username, t.username),
		    domain = COALESCE(h.domain, t.domain),
		    last_updated = NOW(),
		    cracked_at = NOW()
		FROM temp_hash_import t
		WHERE md5(h.original_hash) = md5(t.original_hash)
		  AND h.original_hash = t.original_hash
		  AND t.is_cracked = TRUE
		  AND h.is_cracked = FALSE
	`)
	if err != nil {
		return nil, fmt.Errorf("failed to update existing hashes with cracks: %w", err)
	}
	updatedHashes, _ := updateResult.RowsAffected()
	debug.Debug("[BulkImport:%d] Updated %d existing hashes with new crack info", hashlistID, updatedHashes)

	// 6. Create associations for ALL hashes in this import, and bump ref_count for
	// exactly the junction rows actually inserted (ON CONFLICT DO NOTHING skips
	// re-links) EXCEPT the hashes just created in step 4, which were already
	// inserted at ref_count = 1. This keeps hashes.ref_count == junction-row count
	// while touching only pre-existing rows. The data-modifying `bumped` CTE runs
	// to completion even though the outer query only reads `ins`.
	var associations int64
	err = tx.QueryRowContext(ctx, `
		WITH ins AS (
			-- No DISTINCT: temp_hash_import is already deduped by original_hash
			-- (step 3) and original_hash is unique in hashes, so the join is 1:1
			-- and emits no duplicate (hashlist_id, hash_id) pairs. DISTINCT only
			-- forced an unnecessary sort/hash-agg of the whole batch.
			INSERT INTO hashlist_hashes (hashlist_id, hash_id)
			SELECT $1::bigint, h.id
			FROM hashes h
			INNER JOIN temp_hash_import t
			        ON md5(h.original_hash) = md5(t.original_hash)
			       AND h.original_hash = t.original_hash
			ON CONFLICT (hashlist_id, hash_id) DO NOTHING
			RETURNING hash_id
		),
		bumped AS (
			UPDATE hashes h
			SET ref_count = h.ref_count + 1
			WHERE h.id IN (SELECT hash_id FROM ins)
			  AND h.id NOT IN (SELECT id FROM temp_new_hash_ids)
			RETURNING h.id
		)
		SELECT count(*) FROM ins
	`, hashlistID).Scan(&associations)
	if err != nil {
		return nil, fmt.Errorf("failed to create hashlist associations: %w", err)
	}
	debug.Debug("[BulkImport:%d] Created %d hashlist associations", hashlistID, associations)

	// 6b. CROSS-TYPE PRECHECK (backend/internal/precheck): if this hashlist's
	// type has a Go digest constructor, inherit cracks for stored original_hash
	// values that appear in cracked_digests for the same type — the same
	// password crackable as a DIFFERENT type in another list. Byte-identical
	// inheritance (steps 3-5) only catches identical stored forms; this
	// catches e.g. an NTLM crack landing in a SHA1 list. The list's stored
	// original_hash values ARE digests in stored form, so the join needs no
	// on-the-fly crypto. Runs inside the import transaction so counts and
	// crack state commit atomically.
	var precheckInherited int64
	{
		var hashTypeID int
		err = tx.QueryRowContext(ctx, `SELECT hash_type_id FROM hashlists WHERE id = $1`, hashlistID).Scan(&hashTypeID)
		if err != nil {
			return nil, fmt.Errorf("failed to read hash type for precheck (hashlist %d): %w", hashlistID, err)
		}
		if precheck.SpecFor(hashTypeID) != nil {
			precheckResult, err := tx.ExecContext(ctx, `
				UPDATE hashes h
				SET is_cracked = TRUE,
				    password    = cd.password,
				    last_updated = NOW(),
				    cracked_at  = COALESCE(h.cracked_at, NOW())
				FROM cracked_digests cd
				WHERE cd.hash_type_id = $2
				  AND cd.digest = h.original_hash
				  AND h.is_cracked = FALSE
				  AND EXISTS (
				      SELECT 1 FROM hashlist_hashes hh
				      WHERE hh.hash_id = h.id AND hh.hashlist_id = $1
				  )
			`, hashlistID, hashTypeID)
			if err != nil {
				return nil, fmt.Errorf("cross-type precheck inherit failed (hashlist %d, type %d): %w", hashlistID, hashTypeID, err)
			}
			precheckInherited, _ = precheckResult.RowsAffected()
			if precheckInherited > 0 {
				debug.Info("[BulkImport:%d] Cross-type precheck inherited %d cracks for type %d", hashlistID, precheckInherited, hashTypeID)
			}
		}
	}

	// 7. Count cracked hashes in this batch for updating hashlist stats
	var crackedCount int64
	err = tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM temp_hash_import WHERE is_cracked = TRUE
	`).Scan(&crackedCount)
	if err != nil {
		debug.Warning("[BulkImport:%d] Failed to count cracked hashes: %v", hashlistID, err)
		crackedCount = 0
	}
	// Cross-type precheck inherits count toward this list's cracked total.
	crackedCount += precheckInherited

	// Commit the transaction
	if err = tx.Commit(); err != nil {
		return nil, fmt.Errorf("failed to commit bulk import transaction: %w", err)
	}

	duration := time.Since(startTime)
	debug.Info("[BulkImport:%d] Bulk import completed in %v - New: %d, Updated: %d, Associations: %d, Cracked: %d",
		hashlistID, duration, newHashes, updatedHashes, associations, crackedCount)

	return &BulkImportResult{
		TotalRows:      int64(len(hashes)),
		NewHashes:      newHashes,
		UpdatedHashes:  updatedHashes,
		Associations:   associations,
		CrackedInBatch: crackedCount,
	}, nil
}

// SearchHashes finds hashes by value and retrieves associated hashlist info for a specific user.
func (r *HashRepository) SearchHashes(ctx context.Context, hashValues []string, userID uuid.UUID) ([]models.HashSearchResult, error) {
	if len(hashValues) == 0 {
		return []models.HashSearchResult{}, nil
	}

	// Query to find hashes and their associated hashlists owned by the user
	query := `
		SELECT
		    h.id, h.hash_value, h.original_hash, h.hash_type_id, h.is_cracked, h.password, h.last_updated, h.username,
		    hl.id AS hashlist_id, hl.name AS hashlist_name
		FROM hashes h
		JOIN hashlist_hashes hlh ON h.id = hlh.hash_id
		JOIN hashlists hl ON hlh.hashlist_id = hl.id
		WHERE md5(h.hash_value) IN (SELECT md5(v) FROM unnest($1::text[]) AS v)
		  AND h.hash_value = ANY($1)
		  AND hl.user_id = $2
		ORDER BY h.hash_value, hl.name; -- Group results by hash value
	`

	rows, err := r.db.QueryContext(ctx, query, pq.Array(hashValues), userID)
	if err != nil {
		return nil, fmt.Errorf("failed to search hashes for user %s: %w", userID, err)
	}
	defer rows.Close()

	results := make(map[uuid.UUID]*models.HashSearchResult) // Map hash ID to result

	for rows.Next() {
		var hash models.Hash
		var hashlistID int64
		var hashlistName string

		if err := rows.Scan(
			&hash.ID,
			&hash.HashValue,
			&hash.OriginalHash,
			&hash.HashTypeID,
			&hash.IsCracked,
			&hash.Password,
			&hash.LastUpdated,
			&hash.Username,
			&hashlistID,
			&hashlistName,
		); err != nil {
			return nil, fmt.Errorf("failed to scan hash search result row: %w", err)
		}

		// Check if we've seen this hash ID before
		if _, exists := results[hash.ID]; !exists {
			// First time seeing this hash, create the result entry
			results[hash.ID] = &models.HashSearchResult{
				Hash:      hash,
				Hashlists: []models.HashlistInfo{},
			}
		}

		// Add the hashlist info to the existing hash entry
		results[hash.ID].Hashlists = append(results[hash.ID].Hashlists, models.HashlistInfo{
			ID:   hashlistID,
			Name: hashlistName,
		})
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating hash search results: %w", err)
	}

	// Convert map to slice
	finalResults := make([]models.HashSearchResult, 0, len(results))
	for _, result := range results {
		finalResults = append(finalResults, *result)
	}

	return finalResults, nil
}

// GetHashesByHashlistID retrieves hashes associated with a specific hashlist, with pagination and optional search.
func (r *HashRepository) GetHashesByHashlistID(ctx context.Context, hashlistID int64, search string, limit, offset int) ([]models.Hash, int, error) {
	// Build count and list queries with optional search
	var countQuery, query string
	var countArgs, queryArgs []interface{}

	if search != "" {
		// Escape ILIKE special characters and wrap with wildcards
		searchPattern := "%" + escapeILIKE(search) + "%"

		countQuery = `
			SELECT COUNT(*)
			FROM hashes h
			JOIN hashlist_hashes hlh ON h.id = hlh.hash_id
			WHERE hlh.hashlist_id = $1 AND (
				h.original_hash ILIKE $2 OR
				h.password ILIKE $2 OR
				h.username ILIKE $2 OR
				h.domain ILIKE $2
			)
		`
		countArgs = []interface{}{hashlistID, searchPattern}

		// Sort by is_cracked DESC to show cracked hashes first, then by id for consistency
		// Include LM metadata for partial crack status
		query = `
			SELECT
				h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated,
				COALESCE(
					(lm.first_half_cracked OR lm.second_half_cracked) AND NOT (lm.first_half_cracked AND lm.second_half_cracked),
					FALSE
				) AS is_partially_lm_cracked,
				lm.first_half_password,
				lm.second_half_password
			FROM hashes h
			JOIN hashlist_hashes hlh ON h.id = hlh.hash_id
			LEFT JOIN lm_hash_metadata lm ON h.id = lm.hash_id
			WHERE hlh.hashlist_id = $1 AND (
				h.original_hash ILIKE $2 OR
				h.password ILIKE $2 OR
				h.username ILIKE $2 OR
				h.domain ILIKE $2
			)
			ORDER BY h.is_cracked DESC, h.id
			LIMIT $3 OFFSET $4
		`
		queryArgs = []interface{}{hashlistID, searchPattern, limit, offset}
	} else {
		// Query to count total hashes for the hashlist
		// Optimized: Query directly from hashlist_hashes instead of expensive JOIN
		countQuery = `SELECT COUNT(*)
					  FROM hashlist_hashes
					  WHERE hashlist_id = $1`
		countArgs = []interface{}{hashlistID}

		// Query to retrieve the paginated hashes
		// Sort by is_cracked DESC to show cracked hashes first, then by id for consistency
		// Include LM metadata for partial crack status
		query = `
			SELECT
				h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated,
				COALESCE(
					(lm.first_half_cracked OR lm.second_half_cracked) AND NOT (lm.first_half_cracked AND lm.second_half_cracked),
					FALSE
				) AS is_partially_lm_cracked,
				lm.first_half_password,
				lm.second_half_password
			FROM hashes h
			JOIN hashlist_hashes hlh ON h.id = hlh.hash_id
			LEFT JOIN lm_hash_metadata lm ON h.id = lm.hash_id
			WHERE hlh.hashlist_id = $1
			ORDER BY h.is_cracked DESC, h.id
			LIMIT $2 OFFSET $3
		`
		queryArgs = []interface{}{hashlistID, limit, offset}
	}

	var totalCount int
	err := r.db.QueryRowContext(ctx, countQuery, countArgs...).Scan(&totalCount)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to count hashes for hashlist %d: %w", hashlistID, err)
	}

	if totalCount == 0 {
		return []models.Hash{}, 0, nil
	}

	rows, err := r.db.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to get hashes for hashlist %d: %w", hashlistID, err)
	}
	defer rows.Close()

	var hashes []models.Hash
	for rows.Next() {
		var hash models.Hash
		var lmFirstHalfPassword, lmSecondHalfPassword sql.NullString

		if err := rows.Scan(
			&hash.ID,
			&hash.HashValue,
			&hash.OriginalHash,
			&hash.Username,
			&hash.Domain,
			&hash.HashTypeID,
			&hash.IsCracked,
			&hash.Password,
			&hash.LastUpdated,
			&hash.IsPartiallyLMCracked,
			&lmFirstHalfPassword,
			&lmSecondHalfPassword,
		); err != nil {
			return nil, 0, fmt.Errorf("failed to scan hash row for hashlist %d: %w", hashlistID, err)
		}

		// Convert sql.NullString to *string for LM passwords
		if lmFirstHalfPassword.Valid {
			hash.LMFirstHalfPassword = &lmFirstHalfPassword.String
		}
		if lmSecondHalfPassword.Valid {
			hash.LMSecondHalfPassword = &lmSecondHalfPassword.String
		}

		hashes = append(hashes, hash)
	}
	if err = rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("error iterating hash rows for hashlist %d: %w", hashlistID, err)
	}

	return hashes, totalCount, nil
}

// GetAllHashesByHashlistID retrieves ALL hashes for a hashlist (no pagination)
// Used for creating hash links between hashlists
func (r *HashRepository) GetAllHashesByHashlistID(ctx context.Context, hashlistID int64) ([]*models.Hash, error) {
	query := `
		SELECT h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated
		FROM hashes h
		JOIN hashlist_hashes hlh ON h.id = hlh.hash_id
		WHERE hlh.hashlist_id = $1
		ORDER BY h.id
	`

	rows, err := r.db.QueryContext(ctx, query, hashlistID)
	if err != nil {
		return nil, fmt.Errorf("failed to get all hashes for hashlist %d: %w", hashlistID, err)
	}
	defer rows.Close()

	var hashes []*models.Hash
	for rows.Next() {
		hash := &models.Hash{}
		if err := rows.Scan(
			&hash.ID,
			&hash.HashValue,
			&hash.OriginalHash,
			&hash.Username,
			&hash.Domain,
			&hash.HashTypeID,
			&hash.IsCracked,
			&hash.Password,
			&hash.LastUpdated,
		); err != nil {
			return nil, fmt.Errorf("failed to scan hash row: %w", err)
		}
		hashes = append(hashes, hash)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating hash rows for hashlist %d: %w", hashlistID, err)
	}

	return hashes, nil
}

// GetUncrackedHashValuesByHashlistID retrieves only the hash_value strings for uncracked hashes
// associated with a specific hashlist. Uses DISTINCT to ensure unique hash values only
// (e.g., when multiple users have the same password, only send the hash once to hashcat).
func (r *HashRepository) GetUncrackedHashValuesByHashlistID(ctx context.Context, hashlistID int64) ([]string, error) {
	query := `
		SELECT DISTINCT h.hash_value
		FROM hashes h
		JOIN hashlist_hashes hlh ON h.id = hlh.hash_id
		WHERE hlh.hashlist_id = $1 AND h.is_cracked = FALSE
		ORDER BY h.hash_value
	`

	rows, err := r.db.QueryContext(ctx, query, hashlistID)
	if err != nil {
		return nil, fmt.Errorf("failed to query uncracked hash values for hashlist %d: %w", hashlistID, err)
	}
	defer rows.Close()

	var hashValues []string
	for rows.Next() {
		var hashValue string
		if err := rows.Scan(&hashValue); err != nil {
			return nil, fmt.Errorf("failed to scan uncracked hash value for hashlist %d: %w", hashlistID, err)
		}
		hashValues = append(hashValues, hashValue)
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating uncracked hash values for hashlist %d: %w", hashlistID, err)
	}

	return hashValues, nil
}

// GetByHashValueForUpdate retrieves a hash by its value within a transaction, locking the row.
func (r *HashRepository) GetByHashValueForUpdate(tx *sql.Tx, hashValue string) (*models.Hash, error) {
	query := `
		SELECT id, hash_value, original_hash, hash_type_id, is_cracked, password, last_updated, username, domain
		FROM hashes
		WHERE md5(hash_value) = md5($1)
		  AND hash_value = $1
		FOR UPDATE -- Lock the row
	`
	row := tx.QueryRow(query, hashValue)

	hash := &models.Hash{}
	err := row.Scan(
		&hash.ID,
		&hash.HashValue,
		&hash.OriginalHash,
		&hash.HashTypeID,
		&hash.IsCracked,
		&hash.Password,
		&hash.LastUpdated,
		&hash.Username,
		&hash.Domain,
	)

	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("error scanning hash row: %w", err)
	}

	return hash, nil
}

// UpdateCrackStatus updates the cracked status and password for a hash within a transaction.
// HashUpdate represents a single hash update for batch processing
type HashUpdate struct {
	HashID    uuid.UUID
	Password  string
	Username  *string
	CrackedAt time.Time
	TaskID    *uuid.UUID // Optional: task that cracked this hash (for retransmit tracking)
}

// UpdateCrackStatusBatch updates multiple hashes at once using a temp table
// staged via COPY plus one set-based UPDATE. Semantics are identical to the
// historical multi-row VALUES form:
//   - match predicate: h.id = u.hash_id AND h.is_cracked = FALSE (already-cracked
//     rows are never rewritten; duplicate updates for one hash are deduped in Go,
//     keeping the FIRST occurrence, so RowsAffected counts distinct hashes).
//   - fields set: is_cracked=TRUE, password, username COALESCE (existing wins),
//     last_updated/cracked_at = u.cracked_at, cracked_by_task_id COALESCE
//     (incoming task wins, prior task preserved when absent).
//
// The temp table (plaintext passwords, transient) is ON COMMIT DROP: it dies with
// the caller's transaction commit or rollback, so no sensitive data persists.
//
// A leftover temp table from a prior aborted use of this session is defensively
// dropped before creation; ON COMMIT DROP already guarantees cleanup on the
// happy path and on rollback.
//
// Batch sizing is tuned via KH_CRACK_INGEST_BATCH at the call site; this
// function stages whatever it is given.
func (r *HashRepository) UpdateCrackStatusBatch(tx *sql.Tx, updates []HashUpdate) (int64, error) {
	if len(updates) == 0 {
		return 0, nil
	}

	// Dedupe by hash id (keep first). Duplicate entries arise when several
	// cracked values share a hash_value (multiple usernames) or via LM
	// propagation; the UPDATE...WHERE is_cracked=FALSE guard already collapsed
	// them, and explicit dedupe keeps that RowsAffected contract exact.
	seen := make(map[uuid.UUID]struct{}, len(updates))
	staged := make([]HashUpdate, 0, len(updates))
	for _, u := range updates {
		if _, dup := seen[u.HashID]; dup {
			continue
		}
		seen[u.HashID] = struct{}{}
		staged = append(staged, u)
	}

	startTime := time.Now()

	// 1. Defensive cleanup + create the staging temp table (plaintext dies at commit).
	if _, err := tx.Exec(`DROP TABLE IF EXISTS tmp_cracks`); err != nil {
		return 0, fmt.Errorf("failed to drop stale tmp_cracks temp table: %w", err)
	}
	if _, err := tx.Exec(`
		CREATE TEMP TABLE tmp_cracks (
			hash_id UUID NOT NULL,
			password TEXT NOT NULL,
			username TEXT,
			cracked_at TIMESTAMP NOT NULL,
			task_id UUID
		) ON COMMIT DROP
	`); err != nil {
		return 0, fmt.Errorf("failed to create tmp_cracks temp table: %w", err)
	}

	// 2. COPY the batch in (binary-friendly bulk path).
	copyStmt, err := tx.Prepare(pq.CopyIn("tmp_cracks",
		"hash_id", "password", "username", "cracked_at", "task_id"))
	if err != nil {
		return 0, fmt.Errorf("failed to prepare COPY into tmp_cracks: %w", err)
	}
	for _, u := range staged {
		var username interface{}
		if u.Username != nil {
			username = *u.Username
		}
		var taskID interface{}
		if u.TaskID != nil {
			taskID = *u.TaskID
		}
		if _, err := copyStmt.Exec(u.HashID, u.Password, username, u.CrackedAt, taskID); err != nil {
			_ = copyStmt.Close()
			return 0, fmt.Errorf("failed to COPY crack update into tmp_cracks: %w", err)
		}
	}
	if err := copyStmt.Close(); err != nil {
		return 0, fmt.Errorf("failed to finalize COPY into tmp_cracks: %w", err)
	}

	// 3. One set-based UPDATE from the staged rows. Guarded by is_cracked=FALSE
	// exactly as before, so RowsAffected = hashes newly cracked by this batch.
	result, err := tx.Exec(`
		UPDATE hashes h
		SET
			is_cracked = TRUE,
			password = t.password,
			username = COALESCE(h.username, t.username),
			last_updated = t.cracked_at,
			cracked_at = t.cracked_at,
			cracked_by_task_id = COALESCE(t.task_id, h.cracked_by_task_id)
		FROM tmp_cracks t
		WHERE h.id = t.hash_id AND h.is_cracked = FALSE
	`)
	if err != nil {
		return 0, fmt.Errorf("failed to batch update crack status: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("error getting rows affected: %w", err)
	}

	if elapsed := time.Since(startTime); elapsed > 2*time.Second {
		debug.Info("[UpdateCrackStatusBatch] Staged %d updates (%d rows cracked) in %v",
			len(staged), rowsAffected, elapsed.Round(time.Millisecond))
	}

	return rowsAffected, nil
}

func (r *HashRepository) UpdateCrackStatus(tx *sql.Tx, hashID uuid.UUID, password string, crackedAt time.Time, username *string) error {
	query := `
		UPDATE hashes
		SET is_cracked = TRUE, password = $1, username = COALESCE(username, $2), last_updated = $3, cracked_at = $3
		WHERE id = $4 AND is_cracked = FALSE -- Only update if not already cracked
	`
	result, err := tx.Exec(query, password, username, crackedAt, hashID)
	if err != nil {
		return fmt.Errorf("failed to update crack status for hash %s: %w", hashID, err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("error getting rows affected after update crack status: %w", err)
	}

	if rowsAffected == 0 {
		// This could happen if the hash was already cracked between the SELECT FOR UPDATE and this UPDATE.
		// Or if the ID doesn't exist (which shouldn't happen if GetBy... succeeded).
		// Check if it's already cracked.
		var isCracked bool
		checkQuery := `SELECT is_cracked FROM hashes WHERE id = $1`
		err := tx.QueryRow(checkQuery, hashID).Scan(&isCracked)
		if err != nil {
			return fmt.Errorf("error checking hash status after update attempt: %w", err)
		}
		if isCracked {
			debug.Info("Hash %s was already marked as cracked when attempting update.", hashID)
			return nil // Race condition, but effectively already done.
		}
		return fmt.Errorf("hash %s not found or already cracked during update (rows affected 0)", hashID)
	}

	return nil
}

// ---- Transactional methods for RetentionService ----

// Querier defines methods implemented by both *sql.DB and *sql.Tx
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row
}

// CrackedHashParams defines parameters for querying cracked hashes
type CrackedHashParams struct {
	Limit  int
	Offset int
	Search string // Optional search term for ILIKE filtering across hash, password, username, domain
}

// GetCrackedHashes retrieves all cracked hashes with pagination and optional search
func (r *HashRepository) GetCrackedHashes(ctx context.Context, params CrackedHashParams) ([]*models.Hash, int64, error) {
	// Build query with optional search
	var countQuery, query string
	var countArgs, queryArgs []interface{}

	if params.Search != "" {
		// Escape ILIKE special characters and wrap with wildcards
		searchPattern := "%" + escapeILIKE(params.Search) + "%"

		countQuery = `SELECT COUNT(*) FROM hashes WHERE is_cracked = true AND (
			original_hash ILIKE $1 OR
			password ILIKE $1 OR
			username ILIKE $1 OR
			domain ILIKE $1
		)`
		countArgs = []interface{}{searchPattern}

		query = `
			SELECT id, hash_value, original_hash, username, domain, hash_type_id, is_cracked, password, last_updated, cracked_at
			FROM hashes
			WHERE is_cracked = true AND (
				original_hash ILIKE $1 OR
				password ILIKE $1 OR
				username ILIKE $1 OR
				domain ILIKE $1
			)
			ORDER BY COALESCE(cracked_at, last_updated) DESC, id DESC
		`
		queryArgs = []interface{}{searchPattern}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	} else {
		countQuery = `SELECT COUNT(*) FROM hashes WHERE is_cracked = true`
		countArgs = nil

		query = `
			SELECT id, hash_value, original_hash, username, domain, hash_type_id, is_cracked, password, last_updated, cracked_at
			FROM hashes
			WHERE is_cracked = true
			ORDER BY COALESCE(cracked_at, last_updated) DESC, id DESC
		`
		queryArgs = []interface{}{}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	}

	// First, get the total count
	var totalCount int64
	err := r.db.QueryRowContext(ctx, countQuery, countArgs...).Scan(&totalCount)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to count cracked hashes: %w", err)
	}

	// Then get the paginated results
	rows, err := r.db.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to query cracked hashes: %w", err)
	}
	defer rows.Close()

	var hashes []*models.Hash
	for rows.Next() {
		var hash models.Hash
		if err := rows.Scan(
			&hash.ID,
			&hash.HashValue,
			&hash.OriginalHash,
			&hash.Username,
			&hash.Domain,
			&hash.HashTypeID,
			&hash.IsCracked,
			&hash.Password,
			&hash.LastUpdated,
			&hash.CrackedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("failed to scan cracked hash row: %w", err)
		}
		hashes = append(hashes, &hash)
	}

	if err = rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("error iterating cracked hash rows: %w", err)
	}

	return hashes, totalCount, nil
}

// escapeILIKE escapes special characters for PostgreSQL ILIKE queries
func escapeILIKE(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "%", "\\%")
	s = strings.ReplaceAll(s, "_", "\\_")
	return s
}

// GetCrackedHashesByHashlist retrieves cracked hashes for a specific hashlist with optional search
func (r *HashRepository) GetCrackedHashesByHashlist(ctx context.Context, hashlistID int64, params CrackedHashParams) ([]*models.Hash, int64, error) {
	// Build query with optional search
	var countQuery, query string
	var countArgs, queryArgs []interface{}

	if params.Search != "" {
		// Escape ILIKE special characters and wrap with wildcards
		searchPattern := "%" + escapeILIKE(params.Search) + "%"

		countQuery = `
			SELECT COUNT(*)
			FROM hashes h
			JOIN hashlist_hashes hh ON h.id = hh.hash_id
			WHERE hh.hashlist_id = $1 AND h.is_cracked = true AND (
				h.original_hash ILIKE $2 OR
				h.password ILIKE $2 OR
				h.username ILIKE $2 OR
				h.domain ILIKE $2
			)
		`
		countArgs = []interface{}{hashlistID, searchPattern}

		query = `
			SELECT h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated, h.cracked_at
			FROM hashes h
			JOIN hashlist_hashes hh ON h.id = hh.hash_id
			WHERE hh.hashlist_id = $1 AND h.is_cracked = true AND (
				h.original_hash ILIKE $2 OR
				h.password ILIKE $2 OR
				h.username ILIKE $2 OR
				h.domain ILIKE $2
			)
			ORDER BY COALESCE(h.cracked_at, h.last_updated) DESC, h.id DESC
		`
		queryArgs = []interface{}{hashlistID, searchPattern}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	} else {
		countQuery = `
			SELECT COUNT(*)
			FROM hashes h
			JOIN hashlist_hashes hh ON h.id = hh.hash_id
			WHERE hh.hashlist_id = $1 AND h.is_cracked = true
		`
		countArgs = []interface{}{hashlistID}

		query = `
			SELECT h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated, h.cracked_at
			FROM hashes h
			JOIN hashlist_hashes hh ON h.id = hh.hash_id
			WHERE hh.hashlist_id = $1 AND h.is_cracked = true
			ORDER BY COALESCE(h.cracked_at, h.last_updated) DESC, h.id DESC
		`
		queryArgs = []interface{}{hashlistID}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	}

	// First, get the total count
	var totalCount int64
	err := r.db.QueryRowContext(ctx, countQuery, countArgs...).Scan(&totalCount)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to count cracked hashes for hashlist %d: %w", hashlistID, err)
	}

	// Then get the paginated results
	rows, err := r.db.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to query cracked hashes for hashlist %d: %w", hashlistID, err)
	}
	defer rows.Close()

	var hashes []*models.Hash
	for rows.Next() {
		var hash models.Hash
		if err := rows.Scan(
			&hash.ID,
			&hash.HashValue,
			&hash.OriginalHash,
			&hash.Username,
			&hash.Domain,
			&hash.HashTypeID,
			&hash.IsCracked,
			&hash.Password,
			&hash.LastUpdated,
			&hash.CrackedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("failed to scan cracked hash row for hashlist %d: %w", hashlistID, err)
		}
		hashes = append(hashes, &hash)
	}

	if err = rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("error iterating cracked hash rows for hashlist %d: %w", hashlistID, err)
	}

	return hashes, totalCount, nil
}

// GetCrackedHashesByClient retrieves cracked hashes for a specific client with optional search
func (r *HashRepository) GetCrackedHashesByClient(ctx context.Context, clientID uuid.UUID, params CrackedHashParams) ([]*models.Hash, int64, error) {
	// Build query with optional search
	var countQuery, query string
	var countArgs, queryArgs []interface{}

	if params.Search != "" {
		// Escape ILIKE special characters and wrap with wildcards
		searchPattern := "%" + escapeILIKE(params.Search) + "%"

		countQuery = `
			SELECT COUNT(*)
			FROM hashes h
			JOIN hashlist_hashes hh ON h.id = hh.hash_id
			JOIN hashlists hl ON hh.hashlist_id = hl.id
			WHERE hl.client_id = $1 AND h.is_cracked = true AND (
				h.original_hash ILIKE $2 OR
				h.password ILIKE $2 OR
				h.username ILIKE $2 OR
				h.domain ILIKE $2
			)
		`
		countArgs = []interface{}{clientID, searchPattern}

		query = `
			SELECT h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated, h.cracked_at
			FROM hashes h
			JOIN hashlist_hashes hh ON h.id = hh.hash_id
			JOIN hashlists hl ON hh.hashlist_id = hl.id
			WHERE hl.client_id = $1 AND h.is_cracked = true AND (
				h.original_hash ILIKE $2 OR
				h.password ILIKE $2 OR
				h.username ILIKE $2 OR
				h.domain ILIKE $2
			)
			ORDER BY COALESCE(h.cracked_at, h.last_updated) DESC, h.id DESC
		`
		queryArgs = []interface{}{clientID, searchPattern}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	} else {
		countQuery = `
			SELECT COUNT(*)
			FROM hashes h
			JOIN hashlist_hashes hh ON h.id = hh.hash_id
			JOIN hashlists hl ON hh.hashlist_id = hl.id
			WHERE hl.client_id = $1 AND h.is_cracked = true
		`
		countArgs = []interface{}{clientID}

		query = `
			SELECT h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated, h.cracked_at
			FROM hashes h
			JOIN hashlist_hashes hh ON h.id = hh.hash_id
			JOIN hashlists hl ON hh.hashlist_id = hl.id
			WHERE hl.client_id = $1 AND h.is_cracked = true
			ORDER BY COALESCE(h.cracked_at, h.last_updated) DESC, h.id DESC
		`
		queryArgs = []interface{}{clientID}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	}

	// First, get the total count
	var totalCount int64
	err := r.db.QueryRowContext(ctx, countQuery, countArgs...).Scan(&totalCount)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to count cracked hashes for client %s: %w", clientID, err)
	}

	// Then get the paginated results
	rows, err := r.db.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to query cracked hashes for client %s: %w", clientID, err)
	}
	defer rows.Close()

	var hashes []*models.Hash
	for rows.Next() {
		var hash models.Hash
		if err := rows.Scan(
			&hash.ID,
			&hash.HashValue,
			&hash.OriginalHash,
			&hash.Username,
			&hash.Domain,
			&hash.HashTypeID,
			&hash.IsCracked,
			&hash.Password,
			&hash.LastUpdated,
			&hash.CrackedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("failed to scan cracked hash row for client %s: %w", clientID, err)
		}
		hashes = append(hashes, &hash)
	}

	if err = rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("error iterating cracked hash rows for client %s: %w", clientID, err)
	}

	return hashes, totalCount, nil
}

// GetCrackedHashesByClientIDs retrieves cracked hashes filtered to multiple client IDs with pagination and optional search.
// Used to scope the master pot view to clients accessible by a team member.
func (r *HashRepository) GetCrackedHashesByClientIDs(ctx context.Context, clientIDs []uuid.UUID, params CrackedHashParams) ([]*models.Hash, int64, error) {
	if len(clientIDs) == 0 {
		return []*models.Hash{}, 0, nil
	}

	// Convert UUIDs to strings for pq.Array
	idStrs := make([]string, len(clientIDs))
	for i, id := range clientIDs {
		idStrs[i] = id.String()
	}

	var countQuery, query string
	var countArgs, queryArgs []interface{}

	if params.Search != "" {
		searchPattern := "%" + escapeILIKE(params.Search) + "%"

		countQuery = `
			SELECT COUNT(DISTINCT h.id)
			FROM hashes h
			JOIN hashlist_hashes hh ON h.id = hh.hash_id
			JOIN hashlists hl ON hh.hashlist_id = hl.id
			WHERE hl.client_id = ANY($1) AND h.is_cracked = true AND (
				h.original_hash ILIKE $2 OR
				h.password ILIKE $2 OR
				h.username ILIKE $2 OR
				h.domain ILIKE $2
			)
		`
		countArgs = []interface{}{pq.Array(idStrs), searchPattern}

		query = `
			SELECT sub.id, sub.hash_value, sub.original_hash, sub.username, sub.domain, sub.hash_type_id, sub.is_cracked, sub.password, sub.last_updated, sub.cracked_at
			FROM (
				SELECT DISTINCT ON (h.id) h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated, h.cracked_at
				FROM hashes h
				JOIN hashlist_hashes hh ON h.id = hh.hash_id
				JOIN hashlists hl ON hh.hashlist_id = hl.id
				WHERE hl.client_id = ANY($1) AND h.is_cracked = true AND (
					h.original_hash ILIKE $2 OR
					h.password ILIKE $2 OR
					h.username ILIKE $2 OR
					h.domain ILIKE $2
				)
				ORDER BY h.id, COALESCE(h.cracked_at, h.last_updated) DESC
			) sub
			ORDER BY COALESCE(sub.cracked_at, sub.last_updated) DESC, sub.id DESC
		`
		queryArgs = []interface{}{pq.Array(idStrs), searchPattern}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	} else {
		countQuery = `
			SELECT COUNT(DISTINCT h.id)
			FROM hashes h
			JOIN hashlist_hashes hh ON h.id = hh.hash_id
			JOIN hashlists hl ON hh.hashlist_id = hl.id
			WHERE hl.client_id = ANY($1) AND h.is_cracked = true
		`
		countArgs = []interface{}{pq.Array(idStrs)}

		query = `
			SELECT sub.id, sub.hash_value, sub.original_hash, sub.username, sub.domain, sub.hash_type_id, sub.is_cracked, sub.password, sub.last_updated, sub.cracked_at
			FROM (
				SELECT DISTINCT ON (h.id) h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated, h.cracked_at
				FROM hashes h
				JOIN hashlist_hashes hh ON h.id = hh.hash_id
				JOIN hashlists hl ON hh.hashlist_id = hl.id
				WHERE hl.client_id = ANY($1) AND h.is_cracked = true
				ORDER BY h.id, COALESCE(h.cracked_at, h.last_updated) DESC
			) sub
			ORDER BY COALESCE(sub.cracked_at, sub.last_updated) DESC, sub.id DESC
		`
		queryArgs = []interface{}{pq.Array(idStrs)}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	}

	var totalCount int64
	err := r.db.QueryRowContext(ctx, countQuery, countArgs...).Scan(&totalCount)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to count cracked hashes for client IDs: %w", err)
	}

	rows, err := r.db.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to query cracked hashes for client IDs: %w", err)
	}
	defer rows.Close()

	var hashes []*models.Hash
	for rows.Next() {
		var hash models.Hash
		if err := rows.Scan(
			&hash.ID,
			&hash.HashValue,
			&hash.OriginalHash,
			&hash.Username,
			&hash.Domain,
			&hash.HashTypeID,
			&hash.IsCracked,
			&hash.Password,
			&hash.LastUpdated,
			&hash.CrackedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("failed to scan cracked hash row for client IDs: %w", err)
		}
		hashes = append(hashes, &hash)
	}

	if err = rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("error iterating cracked hash rows for client IDs: %w", err)
	}

	return hashes, totalCount, nil
}

// GetCrackedHashesByJob retrieves cracked hashes for a specific job execution with optional search.
// Only hashes cracked by this job's tasks are returned (via hashes.cracked_by_task_id attribution).
// Hashes cracked before attribution tracking was introduced, or via potfile import, are excluded.
func (r *HashRepository) GetCrackedHashesByJob(ctx context.Context, jobID uuid.UUID, params CrackedHashParams) ([]*models.Hash, int64, error) {
	// Build query with optional search
	var countQuery, query string
	var countArgs, queryArgs []interface{}

	if params.Search != "" {
		// Escape ILIKE special characters and wrap with wildcards
		searchPattern := "%" + escapeILIKE(params.Search) + "%"

		countQuery = `
			SELECT COUNT(*)
			FROM hashes h
			JOIN job_tasks jt ON jt.id = h.cracked_by_task_id
			WHERE jt.job_execution_id = $1 AND h.is_cracked = true AND (
				h.original_hash ILIKE $2 OR
				h.password ILIKE $2 OR
				h.username ILIKE $2 OR
				h.domain ILIKE $2
			)
		`
		countArgs = []interface{}{jobID, searchPattern}

		query = `
			SELECT h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated, h.cracked_at
			FROM hashes h
			JOIN job_tasks jt ON jt.id = h.cracked_by_task_id
			WHERE jt.job_execution_id = $1 AND h.is_cracked = true AND (
				h.original_hash ILIKE $2 OR
				h.password ILIKE $2 OR
				h.username ILIKE $2 OR
				h.domain ILIKE $2
			)
			ORDER BY COALESCE(h.cracked_at, h.last_updated) DESC, h.id DESC
		`
		queryArgs = []interface{}{jobID, searchPattern}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	} else {
		countQuery = `
			SELECT COUNT(*)
			FROM hashes h
			JOIN job_tasks jt ON jt.id = h.cracked_by_task_id
			WHERE jt.job_execution_id = $1 AND h.is_cracked = true
		`
		countArgs = []interface{}{jobID}

		query = `
			SELECT h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated, h.cracked_at
			FROM hashes h
			JOIN job_tasks jt ON jt.id = h.cracked_by_task_id
			WHERE jt.job_execution_id = $1 AND h.is_cracked = true
			ORDER BY COALESCE(h.cracked_at, h.last_updated) DESC, h.id DESC
		`
		queryArgs = []interface{}{jobID}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	}

	// First, get the total count
	var totalCount int64
	err := r.db.QueryRowContext(ctx, countQuery, countArgs...).Scan(&totalCount)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to count cracked hashes for job %s: %w", jobID, err)
	}

	// Then get the paginated results
	rows, err := r.db.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to query cracked hashes for job %s: %w", jobID, err)
	}
	defer rows.Close()

	var hashes []*models.Hash
	for rows.Next() {
		var hash models.Hash
		if err := rows.Scan(
			&hash.ID,
			&hash.HashValue,
			&hash.OriginalHash,
			&hash.Username,
			&hash.Domain,
			&hash.HashTypeID,
			&hash.IsCracked,
			&hash.Password,
			&hash.LastUpdated,
			&hash.CrackedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("failed to scan cracked hash row for job %s: %w", jobID, err)
		}
		hashes = append(hashes, &hash)
	}

	if err = rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("error iterating cracked hash rows for job %s: %w", jobID, err)
	}

	return hashes, totalCount, nil
}

// scanCrackedHash scans a single cracked-hash row using the exact 10-column
// projection shared by the GetCrackedHashes* / StreamCrackedHashes* queries.
func scanCrackedHash(rows *sql.Rows) (*models.Hash, error) {
	var h models.Hash
	if err := rows.Scan(
		&h.ID,
		&h.HashValue,
		&h.OriginalHash,
		&h.Username,
		&h.Domain,
		&h.HashTypeID,
		&h.IsCracked,
		&h.Password,
		&h.LastUpdated,
		&h.CrackedAt,
	); err != nil {
		return nil, err
	}
	return &h, nil
}

// StreamCrackedHashes streams all cracked hashes, emitting each row via emit.
// It mirrors GetCrackedHashes' SELECT/WHERE/ORDER BY (and optional search +
// Limit>0 guard) exactly, but runs no COUNT query and builds no slice, so memory
// stays O(1) regardless of result size. Downloads pass Limit:0 (no LIMIT/OFFSET).
func (r *HashRepository) StreamCrackedHashes(ctx context.Context, params CrackedHashParams, emit func(*models.Hash) error) error {
	var query string
	var queryArgs []interface{}

	if params.Search != "" {
		searchPattern := "%" + escapeILIKE(params.Search) + "%"

		query = `
			SELECT id, hash_value, original_hash, username, domain, hash_type_id, is_cracked, password, last_updated, cracked_at
			FROM hashes
			WHERE is_cracked = true AND (
				original_hash ILIKE $1 OR
				password ILIKE $1 OR
				username ILIKE $1 OR
				domain ILIKE $1
			)
			ORDER BY COALESCE(cracked_at, last_updated) DESC, id DESC
		`
		queryArgs = []interface{}{searchPattern}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	} else {
		query = `
			SELECT id, hash_value, original_hash, username, domain, hash_type_id, is_cracked, password, last_updated, cracked_at
			FROM hashes
			WHERE is_cracked = true
			ORDER BY COALESCE(cracked_at, last_updated) DESC, id DESC
		`
		queryArgs = []interface{}{}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	}

	rows, err := r.db.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return fmt.Errorf("stream cracked hashes: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		h, err := scanCrackedHash(rows)
		if err != nil {
			return err
		}
		if err := emit(h); err != nil {
			return err
		}
	}
	return rows.Err()
}

// StreamCrackedHashesByClientIDs streams cracked hashes scoped to the given client
// IDs, emitting each row via emit. It mirrors GetCrackedHashesByClientIDs' query
// (wrapped DISTINCT ON team path, optional search + Limit>0 guard) exactly, with no
// COUNT query and O(1) memory. An empty clientIDs slice emits nothing.
func (r *HashRepository) StreamCrackedHashesByClientIDs(ctx context.Context, clientIDs []uuid.UUID, params CrackedHashParams, emit func(*models.Hash) error) error {
	if len(clientIDs) == 0 {
		return nil
	}

	// Convert UUIDs to strings for pq.Array
	idStrs := make([]string, len(clientIDs))
	for i, id := range clientIDs {
		idStrs[i] = id.String()
	}

	var query string
	var queryArgs []interface{}

	if params.Search != "" {
		searchPattern := "%" + escapeILIKE(params.Search) + "%"

		query = `
			SELECT sub.id, sub.hash_value, sub.original_hash, sub.username, sub.domain, sub.hash_type_id, sub.is_cracked, sub.password, sub.last_updated, sub.cracked_at
			FROM (
				SELECT DISTINCT ON (h.id) h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated, h.cracked_at
				FROM hashes h
				JOIN hashlist_hashes hh ON h.id = hh.hash_id
				JOIN hashlists hl ON hh.hashlist_id = hl.id
				WHERE hl.client_id = ANY($1) AND h.is_cracked = true AND (
					h.original_hash ILIKE $2 OR
					h.password ILIKE $2 OR
					h.username ILIKE $2 OR
					h.domain ILIKE $2
				)
				ORDER BY h.id, COALESCE(h.cracked_at, h.last_updated) DESC
			) sub
			ORDER BY COALESCE(sub.cracked_at, sub.last_updated) DESC, sub.id DESC
		`
		queryArgs = []interface{}{pq.Array(idStrs), searchPattern}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	} else {
		query = `
			SELECT sub.id, sub.hash_value, sub.original_hash, sub.username, sub.domain, sub.hash_type_id, sub.is_cracked, sub.password, sub.last_updated, sub.cracked_at
			FROM (
				SELECT DISTINCT ON (h.id) h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated, h.cracked_at
				FROM hashes h
				JOIN hashlist_hashes hh ON h.id = hh.hash_id
				JOIN hashlists hl ON hh.hashlist_id = hl.id
				WHERE hl.client_id = ANY($1) AND h.is_cracked = true
				ORDER BY h.id, COALESCE(h.cracked_at, h.last_updated) DESC
			) sub
			ORDER BY COALESCE(sub.cracked_at, sub.last_updated) DESC, sub.id DESC
		`
		queryArgs = []interface{}{pq.Array(idStrs)}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	}

	rows, err := r.db.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return fmt.Errorf("stream cracked hashes for client IDs: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		h, err := scanCrackedHash(rows)
		if err != nil {
			return err
		}
		if err := emit(h); err != nil {
			return err
		}
	}
	return rows.Err()
}

// StreamCrackedHashesByHashlist streams cracked hashes for a specific hashlist,
// emitting each row via emit. It mirrors GetCrackedHashesByHashlist' query exactly
// (optional search + Limit>0 guard), with no COUNT query and O(1) memory.
func (r *HashRepository) StreamCrackedHashesByHashlist(ctx context.Context, hashlistID int64, params CrackedHashParams, emit func(*models.Hash) error) error {
	var query string
	var queryArgs []interface{}

	if params.Search != "" {
		searchPattern := "%" + escapeILIKE(params.Search) + "%"

		query = `
			SELECT h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated, h.cracked_at
			FROM hashes h
			JOIN hashlist_hashes hh ON h.id = hh.hash_id
			WHERE hh.hashlist_id = $1 AND h.is_cracked = true AND (
				h.original_hash ILIKE $2 OR
				h.password ILIKE $2 OR
				h.username ILIKE $2 OR
				h.domain ILIKE $2
			)
			ORDER BY COALESCE(h.cracked_at, h.last_updated) DESC, h.id DESC
		`
		queryArgs = []interface{}{hashlistID, searchPattern}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	} else {
		query = `
			SELECT h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated, h.cracked_at
			FROM hashes h
			JOIN hashlist_hashes hh ON h.id = hh.hash_id
			WHERE hh.hashlist_id = $1 AND h.is_cracked = true
			ORDER BY COALESCE(h.cracked_at, h.last_updated) DESC, h.id DESC
		`
		queryArgs = []interface{}{hashlistID}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	}

	rows, err := r.db.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return fmt.Errorf("stream cracked hashes (hashlist %d): %w", hashlistID, err)
	}
	defer rows.Close()

	for rows.Next() {
		h, err := scanCrackedHash(rows)
		if err != nil {
			return err
		}
		if err := emit(h); err != nil {
			return err
		}
	}
	return rows.Err()
}

// StreamCrackedHashesByClient streams cracked hashes for a specific client,
// emitting each row via emit. It mirrors GetCrackedHashesByClient' query exactly
// (optional search + Limit>0 guard), with no COUNT query and O(1) memory.
func (r *HashRepository) StreamCrackedHashesByClient(ctx context.Context, clientID uuid.UUID, params CrackedHashParams, emit func(*models.Hash) error) error {
	var query string
	var queryArgs []interface{}

	if params.Search != "" {
		searchPattern := "%" + escapeILIKE(params.Search) + "%"

		query = `
			SELECT h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated, h.cracked_at
			FROM hashes h
			JOIN hashlist_hashes hh ON h.id = hh.hash_id
			JOIN hashlists hl ON hh.hashlist_id = hl.id
			WHERE hl.client_id = $1 AND h.is_cracked = true AND (
				h.original_hash ILIKE $2 OR
				h.password ILIKE $2 OR
				h.username ILIKE $2 OR
				h.domain ILIKE $2
			)
			ORDER BY COALESCE(h.cracked_at, h.last_updated) DESC, h.id DESC
		`
		queryArgs = []interface{}{clientID, searchPattern}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	} else {
		query = `
			SELECT h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated, h.cracked_at
			FROM hashes h
			JOIN hashlist_hashes hh ON h.id = hh.hash_id
			JOIN hashlists hl ON hh.hashlist_id = hl.id
			WHERE hl.client_id = $1 AND h.is_cracked = true
			ORDER BY COALESCE(h.cracked_at, h.last_updated) DESC, h.id DESC
		`
		queryArgs = []interface{}{clientID}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	}

	rows, err := r.db.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return fmt.Errorf("stream cracked hashes for client %s: %w", clientID, err)
	}
	defer rows.Close()

	for rows.Next() {
		h, err := scanCrackedHash(rows)
		if err != nil {
			return err
		}
		if err := emit(h); err != nil {
			return err
		}
	}
	return rows.Err()
}

// StreamCrackedHashesByJob streams cracked hashes for a specific job execution,
// emitting each row via emit. It mirrors GetCrackedHashesByJob' query exactly
// (optional search + Limit>0 guard), with no COUNT query and O(1) memory. Only
// hashes attributed to this job's tasks (hashes.cracked_by_task_id) are returned.
func (r *HashRepository) StreamCrackedHashesByJob(ctx context.Context, jobID uuid.UUID, params CrackedHashParams, emit func(*models.Hash) error) error {
	var query string
	var queryArgs []interface{}

	if params.Search != "" {
		searchPattern := "%" + escapeILIKE(params.Search) + "%"

		query = `
			SELECT h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated, h.cracked_at
			FROM hashes h
			JOIN job_tasks jt ON jt.id = h.cracked_by_task_id
			WHERE jt.job_execution_id = $1 AND h.is_cracked = true AND (
				h.original_hash ILIKE $2 OR
				h.password ILIKE $2 OR
				h.username ILIKE $2 OR
				h.domain ILIKE $2
			)
			ORDER BY COALESCE(h.cracked_at, h.last_updated) DESC, h.id DESC
		`
		queryArgs = []interface{}{jobID, searchPattern}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	} else {
		query = `
			SELECT h.id, h.hash_value, h.original_hash, h.username, h.domain, h.hash_type_id, h.is_cracked, h.password, h.last_updated, h.cracked_at
			FROM hashes h
			JOIN job_tasks jt ON jt.id = h.cracked_by_task_id
			WHERE jt.job_execution_id = $1 AND h.is_cracked = true
			ORDER BY COALESCE(h.cracked_at, h.last_updated) DESC, h.id DESC
		`
		queryArgs = []interface{}{jobID}
		if params.Limit > 0 {
			query += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(queryArgs)+1, len(queryArgs)+2)
			queryArgs = append(queryArgs, params.Limit, params.Offset)
		}
	}

	rows, err := r.db.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return fmt.Errorf("stream cracked hashes for job %s: %w", jobID, err)
	}
	defer rows.Close()

	for rows.Next() {
		h, err := scanCrackedHash(rows)
		if err != nil {
			return err
		}
		if err := emit(h); err != nil {
			return err
		}
	}
	return rows.Err()
}

// StreamHashesForHashlist streams all hashes for a hashlist with their original format.
// This is used for generating download files in the original uploaded format.
// The callback is called for each hash to allow streaming without loading all into memory.
func (r *HashRepository) StreamHashesForHashlist(ctx context.Context, hashlistID int64, callback func(*models.Hash) error) error {
	query := `
		SELECT
			h.id,
			h.hash_value,
			h.original_hash,
			h.username,
			h.domain,
			h.hash_type_id,
			h.is_cracked,
			h.password,
			h.last_updated
		FROM hashes h
		INNER JOIN hashlist_hashes hh ON h.id = hh.hash_id
		WHERE hh.hashlist_id = $1
		ORDER BY h.id
	`

	rows, err := r.db.QueryContext(ctx, query, hashlistID)
	if err != nil {
		return fmt.Errorf("failed to query hashes for hashlist %d: %w", hashlistID, err)
	}
	defer rows.Close()

	for rows.Next() {
		var hash models.Hash
		if err := rows.Scan(
			&hash.ID,
			&hash.HashValue,
			&hash.OriginalHash,
			&hash.Username,
			&hash.Domain,
			&hash.HashTypeID,
			&hash.IsCracked,
			&hash.Password,
			&hash.LastUpdated,
		); err != nil {
			return fmt.Errorf("failed to scan hash row for hashlist %d: %w", hashlistID, err)
		}

		// Call the callback for this hash
		if err := callback(&hash); err != nil {
			return fmt.Errorf("callback error for hash %s in hashlist %d: %w", hash.ID, hashlistID, err)
		}
	}

	if err = rows.Err(); err != nil {
		return fmt.Errorf("error iterating hash rows for hashlist %d: %w", hashlistID, err)
	}

	return nil
}

// StreamUncrackedHashValuesForHashlist streams only uncracked hash_value fields for agents.
// This is optimized for agent hashlist downloads - only returns hash_value (not full hash object)
// and only returns uncracked hashes. Uses streaming to minimize memory usage.
func (r *HashRepository) StreamUncrackedHashValuesForHashlist(
	ctx context.Context,
	hashlistID int64,
	callback func(hashValue string) error,
) error {
	query := `
		SELECT DISTINCT h.hash_value
		FROM hashes h
		INNER JOIN hashlist_hashes hh ON h.id = hh.hash_id
		WHERE hh.hashlist_id = $1 AND h.is_cracked = FALSE
		ORDER BY h.hash_value
	`

	rows, err := r.db.QueryContext(ctx, query, hashlistID)
	if err != nil {
		return fmt.Errorf("failed to query uncracked hash values for hashlist %d: %w", hashlistID, err)
	}
	defer rows.Close()

	for rows.Next() {
		var hashValue string
		if err := rows.Scan(&hashValue); err != nil {
			return fmt.Errorf("failed to scan hash value for hashlist %d: %w", hashlistID, err)
		}

		// Call callback for each hash value
		if err := callback(hashValue); err != nil {
			return fmt.Errorf("callback error for hashlist %d: %w", hashlistID, err)
		}
	}

	if err = rows.Err(); err != nil {
		return fmt.Errorf("error iterating hash values for hashlist %d: %w", hashlistID, err)
	}

	return nil
}

// StreamUncrackedHashesForJohn streams UNCRACKED hashes for a hashlist as John
// input lines "<tag>:<ciphertext>\n", where tag = hashes.id (a UUID — colon-free
// and reverse-mappable) and the ciphertext is produced by the John converter for
// the given john_input_kind. It is the John-engine analog of
// StreamUncrackedHashValuesForHashlist: that method emits only the raw hash_value
// (hashcat agent input), while this one emits a TAGGED, converted line so that
// `john --show` later yields "<tag>:<plaintext>", which the backend reverse-maps
// to a hash_value (see GetHashValuesByIDs).
//
// The query selects the fields every converter may need — id and hash_value
// always; original_hash, username and domain for the multi-field kinds wired in
// Package E part 2. A converter error (e.g. an unimplemented input kind) aborts
// the stream so a wrong or partial John input file is never served; the handler
// pre-checks john.InputKindImplemented to fail with a clean HTTP status before
// any bytes are written.
func (r *HashRepository) StreamUncrackedHashesForJohn(
	ctx context.Context,
	hashlistID int64,
	inputKind string,
	callback func(line string) error,
) error {
	query := `
		SELECT h.id, h.hash_value, COALESCE(h.original_hash, ''), h.username, h.domain
		FROM hashes h
		INNER JOIN hashlist_hashes hh ON h.id = hh.hash_id
		WHERE hh.hashlist_id = $1 AND h.is_cracked = FALSE
		ORDER BY h.id
	`

	rows, err := r.db.QueryContext(ctx, query, hashlistID)
	if err != nil {
		return fmt.Errorf("failed to query uncracked hashes for john (hashlist %d): %w", hashlistID, err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id        uuid.UUID
			hashValue string
			original  string
			username  sql.NullString
			domain    sql.NullString
		)
		if err := rows.Scan(&id, &hashValue, &original, &username, &domain); err != nil {
			return fmt.Errorf("failed to scan hash row for john (hashlist %d): %w", hashlistID, err)
		}

		ciphertext, err := john.Ciphertext(inputKind, john.HashRow{
			HashValue:    hashValue,
			OriginalHash: original,
			Username:     username.String,
			Domain:       domain.String,
		})
		if err != nil {
			return fmt.Errorf("john input conversion failed for hash %s (hashlist %d, kind %q): %w",
				id, hashlistID, inputKind, err)
		}

		// tag = hashes.id (UUID): colon-free, so the agent's first-colon split and
		// the backend's TAG->hash_value reverse map are both unambiguous even when
		// the plaintext (and some ciphertexts) contain colons.
		if err := callback(id.String() + ":" + ciphertext); err != nil {
			return fmt.Errorf("callback error for john stream (hashlist %d): %w", hashlistID, err)
		}
	}

	if err = rows.Err(); err != nil {
		return fmt.Errorf("error iterating john hash rows (hashlist %d): %w", hashlistID, err)
	}

	return nil
}

// GetHashValuesByIDs returns a map from hashes.id to hash_value for the given
// ids. It reverse-maps John crack TAGs (the hashes.id embedded in the John input
// file) back to hash_value, so the exact-match bulk lookup (GetByHashValues) and
// everything downstream of it is identical for John and hashcat. Ids with no
// matching row are simply absent from the map.
func (r *HashRepository) GetHashValuesByIDs(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	result := make(map[uuid.UUID]string, len(ids))
	if len(ids) == 0 {
		return result, nil
	}

	query := `SELECT id, hash_value FROM hashes WHERE id = ANY($1)`
	rows, err := r.db.QueryContext(ctx, query, pq.Array(ids))
	if err != nil {
		return nil, fmt.Errorf("failed to get hash values by ids: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			id        uuid.UUID
			hashValue string
		)
		if err := rows.Scan(&id, &hashValue); err != nil {
			return nil, fmt.Errorf("failed to scan hash id/value row: %w", err)
		}
		result[id] = hashValue
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating hash id/value rows: %w", err)
	}

	return result, nil
}

// StreamUncrackedLMHashHalvesForHashlist streams unique 16-character halves for LM hashlists.
// LM hashes must be cracked as two separate 16-character halves, not as full 32-character hashes.
// This method extracts both first and second halves from each LM hash and returns only unique values
// to avoid sending duplicates (e.g., the blank constant aad3b435b51404ee will appear only once).
func (r *HashRepository) StreamUncrackedLMHashHalvesForHashlist(
	ctx context.Context,
	hashlistID int64,
	callback func(hashHalf string) error,
) error {
	query := `
		SELECT DISTINCT half
		FROM (
			SELECT SUBSTRING(h.hash_value, 1, 16) AS half
			FROM hashes h
			INNER JOIN hashlist_hashes hh ON h.id = hh.hash_id
			WHERE hh.hashlist_id = $1 AND h.is_cracked = FALSE
			UNION
			SELECT SUBSTRING(h.hash_value, 17, 16) AS half
			FROM hashes h
			INNER JOIN hashlist_hashes hh ON h.id = hh.hash_id
			WHERE hh.hashlist_id = $1 AND h.is_cracked = FALSE
		) AS halves
		ORDER BY half
	`

	rows, err := r.db.QueryContext(ctx, query, hashlistID)
	if err != nil {
		return fmt.Errorf("failed to query LM hash halves for hashlist %d: %w", hashlistID, err)
	}
	defer rows.Close()

	for rows.Next() {
		var hashHalf string
		if err := rows.Scan(&hashHalf); err != nil {
			return fmt.Errorf("failed to scan LM hash half for hashlist %d: %w", hashlistID, err)
		}

		// Call callback for each unique hash half
		if err := callback(hashHalf); err != nil {
			return fmt.Errorf("callback error for hashlist %d: %w", hashlistID, err)
		}
	}

	if err = rows.Err(); err != nil {
		return fmt.Errorf("error iterating LM hash halves for hashlist %d: %w", hashlistID, err)
	}

	return nil
}

// GetHashlistIDsForHash returns all hashlist IDs that contain a specific hash.
// This is used to determine which hashlists need their counters updated when a hash is cracked.
func (r *HashRepository) GetHashlistIDsForHash(ctx context.Context, hashID uuid.UUID) ([]int64, error) {
	query := `
		SELECT hashlist_id
		FROM hashlist_hashes
		WHERE hash_id = $1
	`

	rows, err := r.db.QueryContext(ctx, query, hashID)
	if err != nil {
		return nil, fmt.Errorf("failed to query hashlists for hash %s: %w", hashID, err)
	}
	defer rows.Close()

	var hashlistIDs []int64
	for rows.Next() {
		var hashlistID int64
		if err := rows.Scan(&hashlistID); err != nil {
			return nil, fmt.Errorf("failed to scan hashlist ID for hash %s: %w", hashID, err)
		}
		hashlistIDs = append(hashlistIDs, hashlistID)
	}

	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating hashlist rows for hash %s: %w", hashID, err)
	}

	return hashlistIDs, nil
}

// membershipLookupChunk caps per-query id-array size for the batched lookups
// below (single array parameter, so this is comfort headroom, not a protocol
// limit).
const membershipLookupChunk = 30000

// GetHashlistMemberships returns all (hash_id, hashlist_id) junction rows for
// the given hashes, chunked over id arrays riding idx_hashlist_hashes_hash_id.
// Missing/empty result for an id means the hash currently has no junction rows.
//
// Used to prefetch hashlist membership once per crack-ingestion batch, replacing
// per-hash GetHashlistIDsForHash calls inside the ingest loop (N+1 elimination).
// The result is a BATCH-START SNAPSHOT: safe because crack ingestion never
// mutates hashlist_hashes mid-batch; revisit if that changes.
func (r *HashRepository) GetHashlistMemberships(ctx context.Context, hashIDs []uuid.UUID) (map[uuid.UUID][]int64, error) {
	result := make(map[uuid.UUID][]int64, len(hashIDs))
	if len(hashIDs) == 0 {
		return result, nil
	}

	// Serialize ids as strings for a plain uuid[] cast (no GenericArray quirks).
	idStrings := make([]string, 0, len(hashIDs))
	seen := make(map[uuid.UUID]struct{}, len(hashIDs))
	for _, id := range hashIDs {
		if id == uuid.Nil {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		idStrings = append(idStrings, id.String())
	}

	for start := 0; start < len(idStrings); start += membershipLookupChunk {
		end := start + membershipLookupChunk
		if end > len(idStrings) {
			end = len(idStrings)
		}
		chunk := idStrings[start:end]

		rows, err := r.db.QueryContext(ctx, `
			SELECT hash_id::text, hashlist_id
			FROM hashlist_hashes
			WHERE hash_id = ANY($1::uuid[])
		`, pq.Array(chunk))
		if err != nil {
			return nil, fmt.Errorf("failed to prefetch hashlist memberships (chunk %d-%d): %w", start, end, err)
		}

		for rows.Next() {
			var hashIDStr string
			var hashlistID int64
			if err := rows.Scan(&hashIDStr, &hashlistID); err != nil {
				rows.Close()
				return nil, fmt.Errorf("failed to scan hashlist membership row: %w", err)
			}
			hashID, parseErr := uuid.Parse(hashIDStr)
			if parseErr != nil {
				rows.Close()
				return nil, fmt.Errorf("failed to parse hash id %q from membership row: %w", hashIDStr, parseErr)
			}
			result[hashID] = append(result[hashID], hashlistID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("error iterating hashlist membership rows: %w", err)
		}
		rows.Close()
	}

	return result, nil
}

// GetLinkedHashesBatch is the batched form of GetLinkedHash: for each input id
// it resolves the (single) linked hash of the given link type, checking both
// directions of the linked_hashes relation exactly like the per-row version.
// Returns a map keyed by the REQUESTED id; a missing/absent key means "no
// linked hash", mirroring GetLinkedHash's (nil, nil) result. When the relation
// somehow yields multiple candidates for one id, the first row wins — matching
// the undirected LIMIT 1 behavior of the per-row query.
func (r *HashRepository) GetLinkedHashesBatch(ctx context.Context, hashIDs []uuid.UUID, linkType string) (map[uuid.UUID]*models.Hash, error) {
	result := make(map[uuid.UUID]*models.Hash, len(hashIDs))
	if len(hashIDs) == 0 {
		return result, nil
	}

	idStrings := make([]string, 0, len(hashIDs))
	seen := make(map[uuid.UUID]struct{}, len(hashIDs))
	for _, id := range hashIDs {
		if id == uuid.Nil {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		idStrings = append(idStrings, id.String())
	}

	for start := 0; start < len(idStrings); start += membershipLookupChunk {
		end := start + membershipLookupChunk
		if end > len(idStrings) {
			end = len(idStrings)
		}
		chunk := idStrings[start:end]

		rows, err := r.db.QueryContext(ctx, `
			SELECT g.gid, h.id::text, h.hash_value, h.original_hash, h.password, h.is_cracked,
			       h.username, h.domain, h.hash_type_id, h.last_updated
			FROM unnest($1::uuid[]) AS g(gid)
			INNER JOIN linked_hashes lh ON (
				(lh.hash_id_1 = g.gid AND lh.link_type = $2) OR
				(lh.hash_id_2 = g.gid AND lh.link_type = $2)
			)
			INNER JOIN hashes h ON h.id = CASE WHEN lh.hash_id_1 = g.gid THEN lh.hash_id_2 ELSE lh.hash_id_1 END
		`, pq.Array(chunk), linkType)
		if err != nil {
			return nil, fmt.Errorf("failed to prefetch linked hashes %q (chunk %d-%d): %w", linkType, start, end, err)
		}

		for rows.Next() {
			var gidStr, idStr string
			var hash models.Hash
			var originalHash sql.NullString
			var password sql.NullString
			var username sql.NullString
			var domain sql.NullString
			if err := rows.Scan(&gidStr, &idStr, &hash.HashValue, &originalHash, &password,
				&hash.IsCracked, &username, &domain, &hash.HashTypeID, &hash.LastUpdated); err != nil {
				rows.Close()
				return nil, fmt.Errorf("failed to scan linked hash row: %w", err)
			}
			gid, parseErr := uuid.Parse(gidStr)
			if parseErr != nil {
				rows.Close()
				return nil, fmt.Errorf("failed to parse requested hash id %q from linked hash row: %w", gidStr, parseErr)
			}
			hashID, parseErr := uuid.Parse(idStr)
			if parseErr != nil {
				rows.Close()
				return nil, fmt.Errorf("failed to parse linked hash id %q: %w", idStr, parseErr)
			}

			// Nullable fields, mirroring GetLinkedHash.
			if originalHash.Valid {
				hash.OriginalHash = originalHash.String
			}
			if password.Valid {
				hash.Password = &password.String
			}
			if username.Valid {
				hash.Username = &username.String
			}
			if domain.Valid {
				hash.Domain = &domain.String
			}
			hash.ID = hashID

			// First row per requested id wins (matches LIMIT 1 semantics).
			if _, exists := result[gid]; !exists {
				result[gid] = &hash
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("error iterating linked hash rows: %w", err)
		}
		rows.Close()
	}

	return result, nil
}

// CountUncrackedHashesForHashlist returns the number of uncracked hashes linked
// to a hashlist. Rides idx_hashlist_hashes_hashlist_id + the hashes PK; used to
// derive the freshness ETag for agent hashlist downloads (Phase 6).
func (r *HashRepository) CountUncrackedHashesForHashlist(ctx context.Context, hashlistID int64) (int64, error) {
	var count int64
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM hashes h
		INNER JOIN hashlist_hashes hh ON hh.hash_id = h.id
		WHERE hh.hashlist_id = $1 AND h.is_cracked = FALSE
	`, hashlistID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to count uncracked hashes for hashlist %d: %w", hashlistID, err)
	}
	return count, nil
}

// BatchLinkHashes creates links between pairs of hashes in bulk
func (r *HashRepository) BatchLinkHashes(ctx context.Context, links []struct {
	HashID1  uuid.UUID
	HashID2  uuid.UUID
	LinkType string
}) error {
	if len(links) == 0 {
		return nil
	}

	query := `
		INSERT INTO linked_hashes (hash_id_1, hash_id_2, link_type, created_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (hash_id_1, hash_id_2) DO NOTHING
	`

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction for batch link hashes: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return fmt.Errorf("failed to prepare batch link hashes statement: %w", err)
	}
	defer stmt.Close()

	now := time.Now()
	for _, link := range links {
		_, err := stmt.ExecContext(ctx, link.HashID1, link.HashID2, link.LinkType, now)
		if err != nil {
			return fmt.Errorf("failed to link hashes %s and %s: %w", link.HashID1, link.HashID2, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit batch link hashes transaction: %w", err)
	}

	return nil
}

// GetLinkedHash returns the linked hash for a given hash ID
func (r *HashRepository) GetLinkedHash(ctx context.Context, hashID uuid.UUID, linkType string) (*models.Hash, error) {
	// Check both directions: either hash_id_1 or hash_id_2 could be our ID
	query := `
		SELECT h.id, h.hash_value, h.original_hash, h.password, h.is_cracked,
		       h.username, h.domain, h.hash_type_id, h.last_updated
		FROM hashes h
		INNER JOIN linked_hashes lh ON (
			(lh.hash_id_1 = $1 AND lh.hash_id_2 = h.id) OR
			(lh.hash_id_2 = $1 AND lh.hash_id_1 = h.id)
		)
		WHERE lh.link_type = $2
		LIMIT 1
	`

	var hash models.Hash
	var originalHash sql.NullString
	var password sql.NullString
	var username sql.NullString
	var domain sql.NullString

	err := r.db.QueryRowContext(ctx, query, hashID, linkType).Scan(
		&hash.ID,
		&hash.HashValue,
		&originalHash,
		&password,
		&hash.IsCracked,
		&username,
		&domain,
		&hash.HashTypeID,
		&hash.LastUpdated,
	)

	if err == sql.ErrNoRows {
		return nil, nil // No linked hash found
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get linked hash for %s: %w", hashID, err)
	}

	// Handle nullable fields
	if originalHash.Valid {
		hash.OriginalHash = originalHash.String
	}
	if password.Valid {
		hash.Password = &password.String
	}
	if username.Valid {
		hash.Username = &username.String
	}
	if domain.Valid {
		hash.Domain = &domain.String
	}

	return &hash, nil
}

// GetCrackedHashesByTaskID returns hash values cracked by a specific task.
// Used for in-memory deduplication during retransmission.
func (r *HashRepository) GetCrackedHashesByTaskID(ctx context.Context, taskID uuid.UUID) ([]string, error) {
	query := `
		SELECT hash_value
		FROM hashes
		WHERE cracked_by_task_id = $1`

	rows, err := r.db.QueryContext(ctx, query, taskID)
	if err != nil {
		return nil, fmt.Errorf("failed to get cracked hashes for task %s: %w", taskID, err)
	}
	defer rows.Close()

	var hashes []string
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			return nil, fmt.Errorf("failed to scan hash value: %w", err)
		}
		hashes = append(hashes, hash)
	}

	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating hash rows: %w", err)
	}

	return hashes, nil
}

// CountCrackedByTaskID returns the count of hashes cracked by a specific task.
// This is used for verification to ensure all expected cracks were persisted to the database.
func (r *HashRepository) CountCrackedByTaskID(ctx context.Context, taskID uuid.UUID) (int, error) {
	query := `SELECT COUNT(*) FROM hashes WHERE cracked_by_task_id = $1`

	var count int
	err := r.db.QueryRowContext(ctx, query, taskID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to count cracked hashes for task %s: %w", taskID, err)
	}

	return count, nil
}
