package services

import (
	"context"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/binary"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/binary/version"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Binary ids shared by the engine-isolation tests. 7.1.2 is the hashcat
// default; the John binary is the John default and is listed FIRST (newest),
// so any path that still looked at every type would meet it before hashcat.
const (
	resHashcat626 int64 = 10
	resHashcat712 int64 = 11
	resJohn190    int64 = 20
)

func hashcatOnlyManager() *testutil.FakeBinaryManager {
	return &testutil.FakeBinaryManager{Versions: []*binary.BinaryVersion{
		testutil.NewFakeBinaryVersion(resHashcat712, binary.BinaryTypeHashcat, "7.1.2", true),
		testutil.NewFakeBinaryVersion(resHashcat626, binary.BinaryTypeHashcat, "6.2.6", false),
	}}
}

func withJohnManager(ignoreTypeFilter bool) *testutil.FakeBinaryManager {
	m := hashcatOnlyManager()
	m.Versions = append([]*binary.BinaryVersion{
		testutil.NewFakeBinaryVersion(resJohn190, binary.BinaryTypeJohn, "1.9.0", true),
	}, m.Versions...)
	m.IgnoreTypeFilter = ignoreTypeFilter
	return m
}

// TestResolveServerBinaryPattern_HashcatUnchangedByJohn: the server-side
// (keyspace probe) resolution returns the same hashcat id with or without a
// John binary registered, for every pattern shape.
func TestResolveServerBinaryPattern_HashcatUnchangedByJohn(t *testing.T) {
	ctx := context.Background()
	patterns := []string{"", "default", "7.x", "6.x", "7.1.x", "7.1.2", "6.2.6", "1.x", "1.9.0", "5.x"}
	for _, leaky := range []bool{false, true} {
		for _, p := range patterns {
			wantID, wantErr := resolveServerBinaryPattern(ctx, hashcatOnlyManager(), models.BinaryTypeHashcat, p)
			gotID, gotErr := resolveServerBinaryPattern(ctx, withJohnManager(leaky), models.BinaryTypeHashcat, p)
			require.Equal(t, wantErr != nil, gotErr != nil, "pattern %q (leaky=%v): err hashcat-only=%v with-john=%v", p, leaky, wantErr, gotErr)
			require.Equal(t, wantID, gotID, "pattern %q (leaky=%v)", p, leaky)
			require.NotEqual(t, resJohn190, gotID, "pattern %q resolved the John binary", p)
		}
	}

	// Absolute expectations for the common cases.
	for p, want := range map[string]int64{"default": resHashcat712, "": resHashcat712, "7.x": resHashcat712, "6.x": resHashcat626} {
		got, err := resolveServerBinaryPattern(ctx, withJohnManager(true), "", p)
		require.NoError(t, err, p)
		require.Equal(t, want, got, p)
	}
}

// TestResolveServerBinaryPattern_RefusesJohn: a John job can never be handed a
// hashcat binary for a server-side probe.
func TestResolveServerBinaryPattern_RefusesJohn(t *testing.T) {
	for _, p := range []string{"default", "1.x", "7.x"} {
		_, err := resolveServerBinaryPattern(context.Background(), withJohnManager(false), models.BinaryTypeJohn, p)
		require.ErrorIs(t, err, ErrServerBinaryHashcatOnly, p)
	}
	_, err := resolveServerBinaryPattern(context.Background(), withJohnManager(false), "bogus", "default")
	require.ErrorIs(t, err, ErrServerBinaryHashcatOnly)
}

// TestBinaryStoreAdapter_TypeScoped: the adapter returns only rows of the
// requested type even when the store ignores the filter, and the hashcat
// filename fallback never applies to John.
func TestBinaryStoreAdapter_TypeScoped(t *testing.T) {
	ctx := context.Background()
	m := withJohnManager(true)
	// A John row with no version string and a hashcat-looking file name must
	// still be skipped: the filename fallback is hashcat-only.
	m.Versions = append(m.Versions, &binary.BinaryVersion{
		ID: 30, BinaryType: binary.BinaryTypeJohn, FileName: "hashcat-9.9.9.7z", IsActive: true,
	})
	// A hashcat row with no version keeps the existing filename fallback.
	m.Versions = append(m.Versions, &binary.BinaryVersion{
		ID: 31, BinaryType: binary.BinaryTypeHashcat, FileName: "hashcat-6.1.0.7z", IsActive: true,
	})
	a := &binaryStoreAdapter{manager: m}

	hc, err := a.ListActive(ctx, version.BinaryTypeHashcat)
	require.NoError(t, err)
	var hcIDs []int64
	for _, b := range hc {
		require.Equal(t, version.BinaryTypeHashcat, b.Type)
		hcIDs = append(hcIDs, b.ID)
	}
	require.Equal(t, []int64{resHashcat712, resHashcat626, 31}, hcIDs)
	require.Equal(t, "6.1.0", hc[2].Version)

	jn, err := a.ListActive(ctx, version.BinaryTypeJohn)
	require.NoError(t, err)
	require.Len(t, jn, 1)
	require.Equal(t, resJohn190, jn[0].ID)
	require.Equal(t, version.BinaryTypeJohn, jn[0].Type)

	def, err := a.GetDefault(ctx, version.BinaryTypeHashcat)
	require.NoError(t, err)
	require.Equal(t, resHashcat712, def.ID)
	def, err = a.GetDefault(ctx, version.BinaryTypeJohn)
	require.NoError(t, err)
	require.Equal(t, resJohn190, def.ID)
}

// --- DB-backed: DetermineBinaryForTask and the agent John pattern -----------

func TestDetermineBinaryForTask_EngineScoped(t *testing.T) {
	database := requireCompletionTestDB(t)
	ctx := context.Background()

	suffix := uuid.NewString()[:8]
	user := testutil.CreateTestUser(t, database, "binres-"+suffix, "binres-"+suffix+"@test.local", testutil.DefaultTestPassword, "user")

	var hashlistID int64
	require.NoError(t, database.QueryRowContext(ctx, `
		INSERT INTO hashlists (name, user_id, hash_type_id, status)
		VALUES ('binres', $1, 0, $2) RETURNING id
	`, user.ID, models.HashListStatusReady).Scan(&hashlistID))
	// Column set mirrors testutil.CreateTestJobExecution (the non-nullable
	// columns JobExecutionRepository.GetByID scans) plus engine and pattern.
	newJob := func(engine, pattern string) uuid.UUID {
		var id uuid.UUID
		require.NoError(t, database.QueryRowContext(ctx, `
			INSERT INTO job_executions (
				hashlist_id, status, priority, max_agents, attack_mode, created_by,
				name, wordlist_ids, rule_ids, hash_type, chunk_size_seconds,
				status_updates_enabled, allow_high_priority_override,
				increment_mode, multiplication_factor, is_accurate_keyspace,
				cloud_burst_enabled, mask, binary_version, engine
			) VALUES ($1,'pending',5,1,0,$2,$3,'[]'::jsonb,'[]'::jsonb,0,1200,
			          true,false,'off',1,false,false,'',$4,$5::binary_type)
			RETURNING id`,
			hashlistID, user.ID, "binres-"+uuid.NewString()[:8], pattern, engine,
		).Scan(&id))
		return id
	}
	newAgent := func(hashcatPattern, johnPattern string) int {
		id := testutil.CreateTestAgent(t, database, user.ID, nil)
		_, err := database.ExecContext(ctx,
			`UPDATE agents SET binary_version = $2, john_binary_version = $3 WHERE id = $1`,
			id, hashcatPattern, johnPattern)
		require.NoError(t, err)
		makeAgentScannable(t, ctx, database, id)
		return id
	}

	svc := &JobExecutionService{
		agentRepo:     repository.NewAgentRepository(database),
		jobExecRepo:   repository.NewJobExecutionRepository(database),
		binaryManager: withJohnManager(true),
	}
	baseline := &JobExecutionService{
		agentRepo:     svc.agentRepo,
		jobExecRepo:   svc.jobExecRepo,
		binaryManager: hashcatOnlyManager(),
	}

	// Hashcat jobs: identical to the hashcat-only result, never John, and the
	// John pattern on the agent is irrelevant.
	// want is the absolute expectation (0 = error), checked in addition to
	// parity with the hashcat-only baseline.
	type hc struct {
		agentHC, agentJohn, job string
		want                    int64
	}
	for _, c := range []hc{
		{"default", "default", "default", resHashcat712},
		{"default", "1.x", "default", resHashcat712},
		{"6.x", "default", "default", resHashcat626},
		{"default", "default", "7.x", resHashcat712},
		{"7.x", "1.x", "7.1.2", resHashcat712},
		{"6.x", "1.x", "7.x", 0}, // incompatible
		{"1.x", "default", "default", 0},
	} {
		agentID := newAgent(c.agentHC, c.agentJohn)
		jobID := newJob("hashcat", c.job)
		wantID, wantErr := baseline.DetermineBinaryForTask(ctx, agentID, jobID, models.BinaryTypeHashcat)
		gotID, gotErr := svc.DetermineBinaryForTask(ctx, agentID, jobID, models.BinaryTypeHashcat)
		require.Equal(t, wantErr != nil, gotErr != nil, "%+v: err hashcat-only=%v with-john=%v", c, wantErr, gotErr)
		require.Equal(t, wantID, gotID, "%+v", c)
		require.NotEqual(t, resJohn190, gotID, "%+v resolved the John binary for a hashcat job", c)
		if c.want == 0 {
			require.Error(t, gotErr, "%+v", c)
		} else {
			require.NoError(t, gotErr, "%+v", c)
			require.Equal(t, c.want, gotID, "%+v", c)
		}
		// Empty engine from the caller means hashcat.
		gotEmpty, _ := svc.DetermineBinaryForTask(ctx, agentID, jobID, "")
		require.Equal(t, gotID, gotEmpty, "%+v empty engine", c)
	}

	// John jobs resolve John only, against the agent's John pattern.
	johnJob := newJob("john", "default")
	got, err := svc.DetermineBinaryForTask(ctx, newAgent("6.x", "default"), johnJob, models.BinaryTypeJohn)
	require.NoError(t, err)
	require.Equal(t, resJohn190, got)
	got, err = svc.DetermineBinaryForTask(ctx, newAgent("default", "1.x"), johnJob, models.BinaryTypeJohn)
	require.NoError(t, err)
	require.Equal(t, resJohn190, got)
	_, err = svc.DetermineBinaryForTask(ctx, newAgent("default", "2.x"), johnJob, models.BinaryTypeJohn)
	require.Error(t, err, "agent John pattern 2.x matches no John binary")

	// Caller engine must agree with the job row.
	agentID := newAgent("default", "default")
	_, err = svc.DetermineBinaryForTask(ctx, agentID, johnJob, models.BinaryTypeHashcat)
	require.Error(t, err, "hashcat engine for a John job must not resolve")
	_, err = svc.DetermineBinaryForTask(ctx, agentID, newJob("hashcat", "default"), models.BinaryTypeJohn)
	require.Error(t, err, "john engine for a hashcat job must not resolve")
}

// makeAgentScannable fills the columns testutil.CreateTestAgent leaves NULL
// but AgentRepository.GetByID scans into non-nullable fields.
func makeAgentScannable(t *testing.T, ctx context.Context, database *db.DB, agentID int) {
	t.Helper()
	_, err := database.ExecContext(ctx, `
		UPDATE agents
		   SET last_heartbeat = NOW(), os_info = '{}'::jsonb,
		       api_key_created_at = NOW(), api_key_last_used = NOW()
		 WHERE id = $1`, agentID)
	require.NoError(t, err)
}

// TestAgentService_UpdateAgentJohnBinaryVersion: omitting the John pattern
// keeps the stored value; an explicit empty value means "default"; the
// hashcat pattern behaves exactly as before.
func TestAgentService_UpdateAgentJohnBinaryVersion(t *testing.T) {
	database := requireCompletionTestDB(t)
	ctx := context.Background()

	suffix := uuid.NewString()[:8]
	user := testutil.CreateTestUser(t, database, "agjohn-"+suffix, "agjohn-"+suffix+"@test.local", testutil.DefaultTestPassword, "user")
	agentID := testutil.CreateTestAgent(t, database, user.ID, nil)
	makeAgentScannable(t, ctx, database, agentID)

	repo := repository.NewAgentRepository(database)
	svc := &AgentService{agentRepo: repo}

	a, err := repo.GetByID(ctx, agentID)
	require.NoError(t, err)
	require.Equal(t, "default", a.BinaryVersion)
	require.Equal(t, "default", a.JohnBinaryVersion, "column default")

	john := "1.x"
	require.NoError(t, svc.UpdateAgent(ctx, agentID, true, nil, "", "7.x", &john, nil, nil))
	a, err = repo.GetByID(ctx, agentID)
	require.NoError(t, err)
	require.Equal(t, "7.x", a.BinaryVersion)
	require.Equal(t, "1.x", a.JohnBinaryVersion)

	// Omitted: preserved.
	require.NoError(t, svc.UpdateAgent(ctx, agentID, true, nil, "", "6.x", nil, nil, nil))
	a, err = repo.GetByID(ctx, agentID)
	require.NoError(t, err)
	require.Equal(t, "6.x", a.BinaryVersion)
	require.Equal(t, "1.x", a.JohnBinaryVersion, "omitted john_binary_version must keep the stored value")

	// Explicit empty: default, same as binaryVersion.
	empty := ""
	require.NoError(t, svc.UpdateAgent(ctx, agentID, true, nil, "", "", &empty, nil, nil))
	a, err = repo.GetByID(ctx, agentID)
	require.NoError(t, err)
	require.Equal(t, "default", a.BinaryVersion)
	require.Equal(t, "default", a.JohnBinaryVersion)
}
