package repository

import (
	"context"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/stretchr/testify/require"
)

// TestJobAnalytics_GetJobsListEngine pins GH #162's analytics requirement: the
// admin job-analytics jobs list must report job_executions.engine so the
// execution table can show (and unit-speed-label) John rows. The engine column
// was previously absent from the SELECT, so every entry read as the zero value.
func TestJobAnalytics_GetJobsListEngine(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()

	testutil.TruncateAll(t, database)
	testutil.SeedDefaults(t, database)

	user := testutil.CreateTestUser(t, database, "analytics-engine-user", "analytics-engine-user@test.local", testutil.DefaultTestPassword, "user")
	client := testutil.CreateTestClient(t, database, "Analytics Engine Client", testutil.ClientCloudOpts{})
	hl := testutil.CreateTestHashlist(t, database, user.ID, client, "analytics-engine-hl")

	// GetJobsList only considers jobs with started_at IS NOT NULL; the fixture
	// leaves it NULL, so set it directly. The John job flips engine; the other
	// keeps the column's DDL default, mimicking a legacy pre-3.3.0 row.
	johnJob := testutil.CreateTestJobExecution(t, database, hl, user.ID, "completed")
	hashcatJob := testutil.CreateTestJobExecution(t, database, hl, user.ID, "completed")
	if _, err := database.ExecContext(ctx,
		`UPDATE job_executions SET engine = 'john', started_at = NOW(), effective_keyspace = 1000 WHERE id = $1`, johnJob); err != nil {
		t.Fatalf("seed john job: %v", err)
	}
	if _, err := database.ExecContext(ctx,
		`UPDATE job_executions SET started_at = NOW(), effective_keyspace = 1000 WHERE id = $1`, hashcatJob); err != nil {
		t.Fatalf("seed hashcat job: %v", err)
	}

	repo := NewJobAnalyticsRepository(database)
	jobs, total, err := repo.GetJobsList(ctx, &JobAnalyticsFilter{}, 1, 50, "started_at", "desc")
	require.NoError(t, err)
	require.Equal(t, 2, total)
	require.Len(t, jobs, 2)

	byID := map[string]string{}
	for _, j := range jobs {
		byID[j.ID.String()] = j.Engine
	}
	require.Equal(t, "john", byID[johnJob.String()], "john job engine")
	require.Equal(t, "hashcat", byID[hashcatJob.String()], "default engine normalizes to hashcat")
}
