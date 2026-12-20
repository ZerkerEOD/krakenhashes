package retention

import (
	"context"
	"io/ioutil"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSecureDeleteFile tests the secure file deletion functionality
func TestSecureDeleteFile(t *testing.T) {
	// Create a temporary directory for testing
	tempDir, err := ioutil.TempDir("", "retention_test")
	require.NoError(t, err)
	defer os.RemoveAll(tempDir)

	// Create a test file with known content
	testFile := filepath.Join(tempDir, "test.txt")
	testContent := []byte("sensitive data that should be overwritten")
	err = ioutil.WriteFile(testFile, testContent, 0644)
	require.NoError(t, err)

	// Create retention service (mock dependencies not needed for this test)
	service := &RetentionService{}

	// Test successful deletion
	err = service.secureDeleteFile(testFile)
	assert.NoError(t, err)

	// Verify file no longer exists
	_, err = os.Stat(testFile)
	assert.True(t, os.IsNotExist(err), "File should not exist after deletion")

	// Test deletion of non-existent file (should not error)
	err = service.secureDeleteFile(testFile)
	assert.NoError(t, err)
}

// TestDeleteHashlistAndOrphanedHashes tests the complete hashlist deletion process
func TestDeleteHashlistAndOrphanedHashes(t *testing.T) {
	// Create a mock database
	mockDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer mockDB.Close()

	// Create a temporary directory for test files
	tempDir, err := ioutil.TempDir("", "retention_test")
	require.NoError(t, err)
	defer os.RemoveAll(tempDir)

	// Create a test hashlist file
	testFile := filepath.Join(tempDir, "hashlist.txt")
	err = ioutil.WriteFile(testFile, []byte("test hashes"), 0644)
	require.NoError(t, err)

	// Setup repositories
	dbWrapper := &db.DB{DB: mockDB}
	hashlistRepo := repository.NewHashListRepository(dbWrapper)
	hashRepo := repository.NewHashRepository(dbWrapper)
	clientRepo := repository.NewClientRepository(dbWrapper)
	clientSettingsRepo := repository.NewClientSettingsRepository(dbWrapper)
	analyticsRepo := repository.NewAnalyticsRepository(dbWrapper)

	service := NewRetentionService(dbWrapper, hashlistRepo, hashRepo, clientRepo, clientSettingsRepo, analyticsRepo)

	ctx := context.Background()
	hashlistID := int64(1)
	userID := uuid.New()

	// Mock GetByID. It now LEFT JOINs clients and scans 24 columns; the original
	// hashlist file (used for association attacks) lives in original_file_path,
	// which is what the service securely deletes.
	mock.ExpectQuery(`h\.id, h\.name, h\.user_id, h\.client_id, h\.hash_type_id,`).
		WithArgs(hashlistID).
		WillReturnRows(
			sqlmock.NewRows([]string{
				"id", "name", "user_id", "client_id", "hash_type_id",
				"total_hashes", "cracked_hashes", "status", "error_message",
				"exclude_from_potfile", "exclude_from_client_potfile", "original_file_path", "has_mixed_work_factors",
				"invalid_count", "total_input_lines", "validation_notice",
				"created_at", "updated_at", "archived_at",
				"client_name", "client_exclude_from_global", "client_exclude_from_client",
				"remove_from_global_potfile_on_hashlist_delete", "remove_from_client_potfile_on_hashlist_delete",
			}).AddRow(
				hashlistID, "Test Hashlist", userID.String(), nil, 1,
				10, 0, "completed", nil,
				false, false, testFile, false,
				0, 0, nil,
				time.Now(), time.Now(), nil,
				nil, nil, nil,
				nil, nil,
			),
		)

	// Before the delete transaction the flow clears association wordlists (not in
	// a transaction): a SELECT of their file paths followed by a DELETE.
	mock.ExpectQuery(`SELECT file_path FROM association_wordlists WHERE hashlist_id`).
		WithArgs(hashlistID).
		WillReturnRows(sqlmock.NewRows([]string{"file_path"}))
	mock.ExpectExec(`DELETE FROM association_wordlists WHERE hashlist_id`).
		WithArgs(hashlistID).
		WillReturnResult(sqlmock.NewResult(0, 0))

	// Mock transaction begin
	mock.ExpectBegin()

	// Mock getting the hash IDs associated with the hashlist
	hashID1 := uuid.New()
	hashID2 := uuid.New()
	mock.ExpectQuery(`SELECT hash_id FROM hashlist_hashes`).
		WithArgs(hashlistID).
		WillReturnRows(
			sqlmock.NewRows([]string{"hash_id"}).
				AddRow(hashID1.String()).
				AddRow(hashID2.String()),
		)

	// Mock deleting the hashlist (this cascades to hashlist_hashes)
	mock.ExpectExec(`DELETE FROM hashlists`).
		WithArgs(hashlistID).
		WillReturnResult(sqlmock.NewResult(0, 1))

	// Orphan detection is now a single batched "NOT EXISTS" query that returns
	// only the orphaned hash IDs (hashID1); hashID2 is still referenced elsewhere.
	mock.ExpectQuery(`SELECT id FROM hashes`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(hashID1.String()))

	// Mock deleting the orphaned hash(es) in a batch
	mock.ExpectExec(`DELETE FROM hashes WHERE id = ANY`).
		WillReturnResult(sqlmock.NewResult(0, 1))

	// Mock transaction commit
	mock.ExpectCommit()

	// Execute the deletion
	err = service.DeleteHashlistAndOrphanedHashes(ctx, hashlistID)
	assert.NoError(t, err)

	// Verify file was deleted
	_, err = os.Stat(testFile)
	assert.True(t, os.IsNotExist(err), "Hashlist file should be deleted")

	// Verify all expectations were met
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestPurgeOldHashlists tests the main purge function
func TestPurgeOldHashlists(t *testing.T) {
	// Create a mock database
	mockDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer mockDB.Close()

	// Setup repositories
	dbWrapper := &db.DB{DB: mockDB}
	hashlistRepo := repository.NewHashListRepository(dbWrapper)
	hashRepo := repository.NewHashRepository(dbWrapper)
	clientRepo := repository.NewClientRepository(dbWrapper)
	clientSettingsRepo := repository.NewClientSettingsRepository(dbWrapper)
	analyticsRepo := repository.NewAnalyticsRepository(dbWrapper)

	service := NewRetentionService(dbWrapper, hashlistRepo, hashRepo, clientRepo, clientSettingsRepo, analyticsRepo)

	ctx := context.Background()

	// Mock getting default retention setting.
	// GetSetting scans key, value, description, updated_at.
	retentionMonths := "6"
	mock.ExpectQuery(`SELECT key, value, description, updated_at`).
		WithArgs("default_data_retention_months").
		WillReturnRows(
			sqlmock.NewRows([]string{"key", "value", "description", "updated_at"}).
				AddRow("default_data_retention_months", &retentionMonths, nil, time.Now()),
		)

	// Mock listing clients. ListClientsQuery now returns 11 columns, adding the
	// potfile-exclusion and remove-on-delete flags.
	clientID := uuid.New()
	clientRetention := 3
	description := "Test client description"
	contactInfo := "test@example.com"
	mock.ExpectQuery(`SELECT id, name, description, contact_info, data_retention_months, exclude_from_potfile, exclude_from_client_potfile, remove_from_global_potfile_on_hashlist_delete, remove_from_client_potfile_on_hashlist_delete, created_at, updated_at`).
		WillReturnRows(
			sqlmock.NewRows([]string{
				"id", "name", "description", "contact_info", "data_retention_months",
				"exclude_from_potfile", "exclude_from_client_potfile",
				"remove_from_global_potfile_on_hashlist_delete", "remove_from_client_potfile_on_hashlist_delete",
				"created_at", "updated_at",
			}).AddRow(
				clientID.String(), "Test Client", &description, &contactInfo, &clientRetention,
				false, false,
				nil, nil,
				time.Now(), time.Now(),
			),
		)

	// Hashlist dates: one older than the 3-month client retention (expired), one
	// recent (retained).
	oldDate := time.Now().Add(-365 * 24 * time.Hour) // 1 year old
	newDate := time.Now().Add(-24 * time.Hour)       // 1 day old
	userID := uuid.New()

	// Mock the count query first
	mock.ExpectQuery(`SELECT COUNT\(h\.id\) FROM hashlists h LEFT JOIN clients c`).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))

	// Then mock the paginated select. List now returns 24 columns (validation,
	// archive and client-potfile columns), matching GetByID's shape plus the
	// client_name join column.
	hashlistRows := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"id", "name", "user_id", "client_id", "hash_type_id",
			"total_hashes", "cracked_hashes", "status", "error_message",
			"exclude_from_potfile", "exclude_from_client_potfile", "original_file_path", "has_mixed_work_factors",
			"invalid_count", "total_input_lines", "validation_notice",
			"created_at", "updated_at", "archived_at",
			"client_name", "client_exclude_from_global", "client_exclude_from_client",
			"remove_from_global_potfile_on_hashlist_delete", "remove_from_client_potfile_on_hashlist_delete",
		})
	}
	mock.ExpectQuery(`h\.id, h\.name, h\.user_id, h\.client_id, h\.hash_type_id,`).
		WillReturnRows(
			hashlistRows().AddRow(
				1, "Old Hashlist", userID.String(), clientID.String(), 1,
				100, 50, "completed", nil,
				false, false, nil, false,
				0, 0, nil,
				oldDate, oldDate, nil,
				"Test Client", nil, nil,
				nil, nil,
			).AddRow(
				2, "New Hashlist", userID.String(), clientID.String(), 1,
				200, 100, "completed", nil,
				false, false, nil, false,
				0, 0, nil,
				newDate, newDate, nil,
				"Test Client", nil, nil,
				nil, nil,
			),
		)

	// Only the expired hashlist (ID 1) is deleted. Its GetByID is fetched first.
	mock.ExpectQuery(`h\.id, h\.name, h\.user_id, h\.client_id, h\.hash_type_id,`).
		WithArgs(int64(1)).
		WillReturnRows(
			hashlistRows().AddRow(
				1, "Old Hashlist", userID.String(), clientID.String(), 1,
				100, 50, "completed", nil,
				false, false, nil, false,
				0, 0, nil,
				oldDate, oldDate, nil,
				"Test Client", nil, nil,
				nil, nil,
			),
		)

	// Association wordlist cleanup (outside the transaction): SELECT then DELETE.
	mock.ExpectQuery(`SELECT file_path FROM association_wordlists WHERE hashlist_id`).
		WithArgs(int64(1)).
		WillReturnRows(sqlmock.NewRows([]string{"file_path"}))
	mock.ExpectExec(`DELETE FROM association_wordlists WHERE hashlist_id`).
		WithArgs(int64(1)).
		WillReturnResult(sqlmock.NewResult(0, 0))

	// Deletion transaction. No associated hashes, so no orphan cleanup runs.
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT hash_id FROM hashlist_hashes`).
		WithArgs(int64(1)).
		WillReturnRows(sqlmock.NewRows([]string{"hash_id"}))
	mock.ExpectExec(`DELETE FROM hashlists`).
		WithArgs(int64(1)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	// The loop stops after the first batch (offset == total), so only one List
	// pass occurs. A deletion happened, so VACUUM runs on all six affected tables.
	mock.ExpectExec("VACUUM ANALYZE hashlists").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("VACUUM ANALYZE hashlist_hashes").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("VACUUM ANALYZE hashes").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("VACUUM ANALYZE agent_hashlists").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("VACUUM ANALYZE job_executions").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("VACUUM ANALYZE analytics_reports").
		WillReturnResult(sqlmock.NewResult(0, 0))

	// Mock updating the last purge timestamp (SetSetting issues an UPDATE).
	mock.ExpectExec("UPDATE client_settings").
		WillReturnResult(sqlmock.NewResult(1, 1))

	// Execute the purge
	err = service.PurgeOldHashlists(ctx)
	assert.NoError(t, err)

	// Verify all expectations were met
	assert.NoError(t, mock.ExpectationsWereMet())
}

// TestVacuumTables tests the VACUUM operation
func TestVacuumTables(t *testing.T) {
	// Create a mock database
	mockDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer mockDB.Close()

	dbWrapper := &db.DB{DB: mockDB}
	service := &RetentionService{db: dbWrapper}

	ctx := context.Background()

	// Mock VACUUM operations
	mock.ExpectExec("VACUUM ANALYZE hashlists").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("VACUUM ANALYZE hashlist_hashes").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("VACUUM ANALYZE hashes").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("VACUUM ANALYZE agent_hashlists").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("VACUUM ANALYZE job_executions").
		WillReturnResult(sqlmock.NewResult(0, 0))

	// Execute VACUUM
	err = service.VacuumTables(ctx)
	assert.NoError(t, err)

	// Verify all expectations were met
	assert.NoError(t, mock.ExpectationsWereMet())
}
