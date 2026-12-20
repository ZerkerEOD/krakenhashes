package scheduler

import (
	"context"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestBuildBenchmarkRequest_ForwardsClientIDForClientPotfile is the backend
// regression guard for the first GH #135 follow-up. A benchmark whose job
// references a client potfile must carry the owning client's UUID on the
// payload: the agent's ensureClientPotfile downloads the potfile using ClientID
// as the request Category, so an empty value makes the backend reject the
// download and the benchmark fails preflight. routeClientLists set
// ClientPotfilePath but never ClientID on the benchmark path (it is populated
// on the dispatch path, not here); the fix reads hashlists.client_id in
// buildBenchmarkRequest.
//
// DB-backed: skips cleanly when no Postgres is reachable.
func TestBuildBenchmarkRequest_ForwardsClientIDForClientPotfile(t *testing.T) {
	database := requireSchedulerTestDB(t)
	ctx := context.Background()

	jobID := createTestJobExecution(t, database)

	var hashlistID int64
	require.NoError(t, database.QueryRowContext(ctx,
		`SELECT hashlist_id FROM job_executions WHERE id = $1`, jobID).Scan(&hashlistID))

	clientID := uuid.New()
	_, err := database.ExecContext(ctx,
		`INSERT INTO clients (id, name, description) VALUES ($1, $2, $3)`,
		clientID, "bench-client-"+clientID.String()[:8], "gh135 followup potfile test")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = database.ExecContext(context.Background(), `DELETE FROM clients WHERE id = $1`, clientID)
	})

	_, err = database.ExecContext(ctx,
		`UPDATE hashlists SET client_id = $2 WHERE id = $1`, hashlistID, clientID)
	require.NoError(t, err)

	ref := "wordlists/clients/" + clientID.String() + "/potfile.txt"
	unit := &models.SchedulingUnit{
		ParentJobID:  jobID,
		AttackMode:   AttackModeStraight,
		WordlistRefs: []string{ref},
	}
	gap := BenchmarkGap{
		AgentID:    987654, // no agent row — lookups are non-fatal
		UnitID:     uuid.New(),
		AttackMode: AttackModeStraight,
		HashType:   0,
	}

	req, err := buildBenchmarkRequest(ctx, database, fakeBinaryResolver{}, unit, gap)
	require.NoError(t, err)
	require.NotNil(t, req)

	require.Equal(t, ref, req.ClientPotfilePath,
		"the client potfile must be routed onto the benchmark payload")
	require.Equal(t, clientID.String(), req.ClientID,
		"ClientID must ride the benchmark payload so the agent can download the client potfile by its category")
}

// TestBuildBenchmarkRequest_CompressedClientWordlistSelectsCompressedTimeout is
// the backend regression guard for the second GH #135 follow-up. routeClientLists
// moves a client wordlist ref OUT of WordlistPaths into ClientWordlistPaths, so
// a client-only compressed (.gz) list would be invisible to the compression
// check and get the short uncompressed speed-test window — risking a
// BENCHMARK_TIMEOUT and a 24h blocklist. The fix passes ClientWordlistPaths to
// the timeout resolver too.
func TestBuildBenchmarkRequest_CompressedClientWordlistSelectsCompressedTimeout(t *testing.T) {
	database := requireSchedulerTestDB(t)
	ctx := context.Background()

	jobID := createTestJobExecution(t, database)

	var hashlistID int64
	require.NoError(t, database.QueryRowContext(ctx,
		`SELECT hashlist_id FROM job_executions WHERE id = $1`, jobID).Scan(&hashlistID))

	// A client whose only wordlist is COMPRESSED (.gz). The on-disk basename
	// must match the wire ref basename so lookupClientWordlistID resolves it.
	clientID, _ := insertRouteTestClient(t, database,
		"big.gz", "/data/krakenhashes/wordlists/clients/"+uuid.New().String()+"/big.gz")

	_, err := database.ExecContext(ctx,
		`UPDATE hashlists SET client_id = $2 WHERE id = $1`, hashlistID, clientID)
	require.NoError(t, err)

	ref := "wordlists/clients/" + clientID.String() + "/big.gz"
	unit := &models.SchedulingUnit{
		ParentJobID:  jobID,
		AttackMode:   AttackModeStraight,
		WordlistRefs: []string{ref},
	}
	gap := BenchmarkGap{
		AgentID:    987654,
		UnitID:     uuid.New(),
		AttackMode: AttackModeStraight,
		HashType:   0,
	}

	req, err := buildBenchmarkRequest(ctx, database, fakeBinaryResolver{}, unit, gap)
	require.NoError(t, err)
	require.NotNil(t, req)

	// Precondition: routing really did pull the ref out of the generic paths.
	require.Equal(t, []string{ref}, req.ClientWordlistPaths,
		"the client wordlist must be routed into ClientWordlistPaths")
	require.Empty(t, req.WordlistPaths,
		"straight mode strips the routed client ref from WordlistPaths")

	// Compare against the resolver's own compressed vs uncompressed answers for
	// the same DB settings, so the assertion holds whatever the seeded values.
	reader := dbIntSettingReader(ctx, database)
	compressedWant, _, _ := ResolveSpeedTestParameters(reader, []string{"x.gz"}, "")
	uncompressedWant, _, _ := ResolveSpeedTestParameters(reader, []string{"x.txt"}, "")
	require.Greater(t, compressedWant, uncompressedWant,
		"precondition: the compressed speed-test window must exceed the uncompressed one")
	require.Equal(t, compressedWant, req.TestDuration,
		"a compressed client .gz must select the compressed window even after routing moved it out of WordlistPaths")
}
