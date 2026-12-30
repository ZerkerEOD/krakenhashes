package integration

import (
	"context"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	services "github.com/ZerkerEOD/krakenhashes/backend/internal/services"
	wsservice "github.com/ZerkerEOD/krakenhashes/backend/internal/services/websocket"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// retransmitWS is a wsHandler that records the message types it is asked to
// send, so a test can assert whether an outfile-delete approval went out.
type retransmitWS struct{ sent []wsservice.MessageType }

func (w *retransmitWS) SendMessage(agentID int, msg *wsservice.Message) error {
	w.sent = append(w.sent, msg.Type)
	return nil
}
func (w *retransmitWS) RegisterInventoryCallback(agentID int) <-chan *wsservice.FileSyncResponsePayload {
	return nil
}
func (w *retransmitWS) UnregisterInventoryCallback(agentID int) {}
func (w *retransmitWS) MarkRejected(agentID int)                {}

func (w *retransmitWS) sentType(t wsservice.MessageType) bool {
	for _, mt := range w.sent {
		if mt == t {
			return true
		}
	}
	return false
}

// retransmitHarness wires the minimal JobWebSocketIntegration that
// processCrackedHashes needs for a simple hashcat task: a DB, the hash and task
// repos, and a JobExecutionService whose only used method here
// (GetJobExecutionByID) touches only jobExecRepo, so every other dependency is
// nil. potfileService/systemSettingsRepo/hashlistRepo are left nil so potfile
// staging and hashlist-counter updates are skipped.
func retransmitHarness(database *db.DB) (*JobWebSocketIntegration, *retransmitWS) {
	jobExecRepo := repository.NewJobExecutionRepository(database)
	jobExecSvc := services.NewJobExecutionService(
		database, jobExecRepo, repository.NewJobTaskRepository(database),
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, "", "",
	)
	ws := &retransmitWS{}
	return &JobWebSocketIntegration{
		db:                  database.DB,
		hashRepo:            repository.NewHashRepository(database),
		jobTaskRepo:         repository.NewJobTaskRepository(database),
		jobExecutionService: jobExecSvc,
		wsHandler:           ws,
	}, ws
}

// TestProcessCrackedHashes_StoredCountIsNoLossSignal is the foundation of the
// retransmit no-loss accounting: the count returned must reflect what was
// actually STORED, so a crack the agent sent whose hash is not in the DB (an
// "unmatched" crack) is NEVER counted toward coverage. If it were, the task
// could complete while that password is still missing.
//
// It feeds four cracks at one task: two match uncracked hashes (stored), one
// matches an already-cracked hash (skipped), one references a hash that does not
// exist (unmatched - skipped). The returned count must be exactly 2.
func TestProcessCrackedHashes_StoredCountIsNoLossSignal(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	s, _ := retransmitHarness(database)

	suffix := uuid.NewString()[:8]
	user := testutil.CreateTestUser(t, database, "retx-"+suffix,
		"retx-"+suffix+"@test.local", testutil.DefaultTestPassword, "user")

	var hashlistID int64
	require.NoError(t, database.QueryRowContext(ctx, `
		INSERT INTO hashlists (name, user_id, hash_type_id, status)
		VALUES ('retx-'||$3, $1, 0, $2) RETURNING id
	`, user.ID, models.HashListStatusReady, suffix).Scan(&hashlistID))

	jobID := uuid.New()
	_, err := database.ExecContext(ctx, `
		INSERT INTO job_executions (id, name, hashlist_id, attack_mode, priority, status, engine, hash_type, mask)
		VALUES ($1, 'retx-job', $2, 0, 0, 'running', 'hashcat', 0, '')
	`, jobID, hashlistID)
	require.NoError(t, err)

	taskID := uuid.New()
	_, err = database.ExecContext(ctx, `
		INSERT INTO job_tasks (id, job_execution_id, agent_id, status, detailed_status,
		                       keyspace_start, keyspace_end, range_start, range_end, restore_point, chunk_duration)
		VALUES ($1, $2, NULL, 'processing', 'processing', 0, 100, 0, 100, 50, 60)
	`, taskID, jobID)
	require.NoError(t, err)

	// Insert three hashes. hC starts already cracked.
	insert := func(value string, cracked bool) {
		_, ierr := database.ExecContext(ctx, `
			INSERT INTO hashes (hash_value, original_hash, hash_type_id, is_cracked)
			VALUES ($1, $1, 0, $2)
		`, value, cracked)
		require.NoError(t, ierr)
	}
	hA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hB := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	hC := "cccccccccccccccccccccccccccccccc"
	hUnknown := "dddddddddddddddddddddddddddddddd" // never inserted
	insert(hA, false)
	insert(hB, false)
	insert(hC, true)

	cracks := []models.CrackedHash{
		{Hash: hA, Plain: "alpha"},
		{Hash: hB, Plain: "bravo"},
		{Hash: hC, Plain: "charlie"}, // already cracked -> not counted
		{Hash: hUnknown, Plain: "x"}, // unmatched -> not counted, must NOT inflate coverage
	}

	stored, err := s.processCrackedHashes(ctx, taskID, cracks)
	require.NoError(t, err)
	require.Equal(t, 2, stored,
		"only hA and hB were newly stored; the already-cracked and the unmatched crack must not count")

	// hA and hB are now cracked in the DB; hUnknown still does not exist.
	var crackedCount int
	require.NoError(t, database.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM hashes WHERE hash_value = ANY($1) AND is_cracked = TRUE`,
		[]string{hA, hB}).Scan(&crackedCount))
	require.Equal(t, 2, crackedCount)
}

// TestProcessRetransmitCompletion_UnmatchedPreservedNotLooped covers the
// deterministic-defect branch: a retransmit whose stored coverage stays below
// expected because some cracks cannot be matched to a dispatched hash. The
// matched cracks MUST be stored (no loss), the outfile MUST NOT be approved for
// deletion (invariant 1), and because re-requesting the same outfile would miss
// identically, NO further retransmit may be requested (no infinite loop).
func TestProcessRetransmitCompletion_UnmatchedPreservedNotLooped(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	s, ws := retransmitHarness(database)

	suffix := uuid.NewString()[:8]
	user := testutil.CreateTestUser(t, database, "retxs-"+suffix,
		"retxs-"+suffix+"@test.local", testutil.DefaultTestPassword, "user")

	var hashlistID int64
	require.NoError(t, database.QueryRowContext(ctx, `
		INSERT INTO hashlists (name, user_id, hash_type_id, status)
		VALUES ('retxs-'||$3, $1, 0, $2) RETURNING id
	`, user.ID, models.HashListStatusReady, suffix).Scan(&hashlistID))

	jobID := uuid.New()
	_, err := database.ExecContext(ctx, `
		INSERT INTO job_executions (id, name, hashlist_id, attack_mode, priority, status, engine, hash_type, mask)
		VALUES ($1, 'retxs-job', $2, 0, 0, 'running', 'hashcat', 0, '')
	`, jobID, hashlistID)
	require.NoError(t, err)

	// expected=5; the outfile delivers 4 cracks, of which only 2 map to a real
	// hash, so coverage (2) < expected (5) with unmatched = 2 (a defect scenario).
	taskID := uuid.New()
	_, err = database.ExecContext(ctx, `
		INSERT INTO job_tasks (id, job_execution_id, agent_id, status, detailed_status,
		                       keyspace_start, keyspace_end, range_start, range_end, restore_point, chunk_duration,
		                       expected_crack_count, received_crack_count, batches_complete_signaled)
		VALUES ($1, $2, NULL, 'processing', 'processing', 0, 100, 0, 100, 50, 60, 5, 0, true)
	`, taskID, jobID)
	require.NoError(t, err)

	hA := "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	hB := "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
	for _, v := range []string{hA, hB} {
		_, ierr := database.ExecContext(ctx, `
			INSERT INTO hashes (hash_value, original_hash, hash_type_id, is_cracked)
			VALUES ($1, $1, 0, FALSE)
		`, v)
		require.NoError(t, ierr)
	}
	// hX and hY are never inserted -> unmatched.
	hX := "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
	hY := "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1"

	retransmitCollectionMu.Lock()
	retransmitCollection[taskID] = &retransmitCollectionState{
		agentID: 1,
		collectedHashes: []models.CrackedHash{
			{Hash: hA, Plain: "alpha"},
			{Hash: hB, Plain: "bravo"},
			{Hash: hX, Plain: "x"},
			{Hash: hY, Plain: "y"},
		},
		batchesReceived: 1,
		expected:        5,
	}
	retransmitCollectionMu.Unlock()

	task, err := s.jobTaskRepo.GetByID(ctx, taskID)
	require.NoError(t, err)

	require.NoError(t, s.processRetransmitCompletion(ctx, 1, taskID, task))

	// No-loss: the two MATCHED cracks were stored even though coverage is short.
	var stored int
	require.NoError(t, database.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM hashes WHERE hash_value = ANY($1) AND is_cracked = TRUE`,
		[]string{hA, hB}).Scan(&stored))
	require.Equal(t, 2, stored, "matched cracks must be stored, never dropped")

	// Invariant 1: coverage short -> outfile deletion must NOT be approved.
	require.False(t, ws.sentType(wsservice.TypeOutfileDeleteApproved),
		"outfile deletion must NOT be approved while coverage is short")
	// No loop: a deterministic unmatched miss must not trigger another retransmit.
	require.False(t, ws.sentType(wsservice.TypeRequestCrackRetransmit),
		"deterministic unmatched miss must not re-request (would loop)")

	// The collection buffer was freed.
	retransmitCollectionMu.Lock()
	_, present := retransmitCollection[taskID]
	retransmitCollectionMu.Unlock()
	require.False(t, present, "collection buffer must be freed after the short path")
}
