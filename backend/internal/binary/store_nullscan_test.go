package binary

import (
	"context"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
)

// binaryVersionColumns is the canonical SELECT order scanBinaryVersion expects.
var binaryVersionColumns = []string{
	"id", "binary_type", "compression_type", "source_url", "file_name",
	"md5_hash", "file_size", "created_at", "created_by", "is_active",
	"is_default", "last_verified_at", "verification_status", "source_type",
	"description", "version",
}

// TestListVersions_NullNullableColumns guards the scheduler-wedge regression:
// an uploaded binary legitimately has a NULL source_url (and may have NULL
// description/version). Before the fix, scanning NULL source_url into the plain
// string field crashed ListVersions, which the scheduler calls every cycle to
// resolve a binary for benchmarking — one such row halted ALL dispatch.
func TestListVersions_NullNullableColumns(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer db.Close()

	rows := sqlmock.NewRows(binaryVersionColumns).AddRow(
		int64(8), "john", "zip", nil, "john-jumbo.zip",
		"d41d8cd98f00b204e9800998ecf8427e", int64(123456), time.Now(), uuid.New().String(), true,
		false, nil, "verified", "upload",
		nil, nil,
	)
	mock.ExpectQuery("SELECT").WillReturnRows(rows)

	s := NewStore(db)
	got, err := s.ListVersions(context.Background(), map[string]interface{}{
		"binary_type": "john",
		"is_active":   true,
	})
	if err != nil {
		t.Fatalf("ListVersions must tolerate NULL source_url, got error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 version, got %d", len(got))
	}
	if got[0].SourceURL != "" {
		t.Errorf("NULL source_url should flatten to empty string, got %q", got[0].SourceURL)
	}
	if got[0].Description != nil {
		t.Errorf("NULL description should scan to nil, got %q", *got[0].Description)
	}
	if got[0].Version != nil {
		t.Errorf("NULL version should scan to nil, got %q", *got[0].Version)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet sqlmock expectations: %v", err)
	}
}
