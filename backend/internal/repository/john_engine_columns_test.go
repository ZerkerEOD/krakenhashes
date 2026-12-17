package repository

import (
	"context"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// These tests guard the John engine schema plumbing (migrations
// 20261117120000 and 20261117120100): every repository statement that reads or
// writes a full hash type, preset job or job execution row must carry the new
// columns, and rows written without them must read back as hashcat.

func TestHashTypeRepository_JohnColumnsRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	repo := NewHashTypeRepository(database)

	// Existing hashcat modes keep hashcat_supported = true and pick up their
	// mapped John format from migration 20261117120500 (MD5 -> raw-md5).
	md5, err := repo.GetByID(ctx, 0)
	require.NoError(t, err)
	require.True(t, md5.HashcatSupported, "existing rows default to hashcat_supported = true")
	require.Equal(t, models.JohnInputKindVerbatim, md5.JohnInputKind)
	require.NotNil(t, md5.JohnFormat)
	require.Equal(t, "raw-md5", *md5.JohnFormat)
	require.Nil(t, md5.JohnOpenCLFormat)

	// hash_types is preserved across truncation, so clean up our row explicitly.
	id := models.JohnOnlyHashTypeIDBase + 987654
	t.Cleanup(func() {
		_, _ = database.Exec(`DELETE FROM hash_types WHERE id = $1`, id)
	})

	format := "test-john-format"
	created := &models.HashType{
		ID:               id,
		Name:             "John-only round trip",
		IsEnabled:        false,
		JohnFormat:       &format,
		HashcatSupported: false,
		JohnInputKind:    "pwdump",
	}
	require.NoError(t, repo.Create(ctx, created))

	got, err := repo.GetByID(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, got.JohnFormat)
	require.Equal(t, format, *got.JohnFormat)
	require.Nil(t, got.JohnOpenCLFormat)
	require.False(t, got.HashcatSupported)
	require.Equal(t, "pwdump", got.JohnInputKind)

	// List (all, including disabled) scans the new columns too.
	all, err := repo.List(ctx, false)
	require.NoError(t, err)
	var listed *models.HashType
	for i := range all {
		if all[i].ID == id {
			listed = &all[i]
		}
	}
	require.NotNil(t, listed, "created row appears in List")
	require.Equal(t, *got, *listed)

	// Update writes every John column.
	opencl := "test-john-format-opencl"
	got.JohnOpenCLFormat = &opencl
	got.JohnFormat = nil
	got.JohnInputKind = "verbatim"
	require.NoError(t, repo.Update(ctx, got))
	updated, err := repo.GetByID(ctx, id)
	require.NoError(t, err)
	require.Nil(t, updated.JohnFormat)
	require.NotNil(t, updated.JohnOpenCLFormat)
	require.Equal(t, opencl, *updated.JohnOpenCLFormat)
	require.Equal(t, "verbatim", updated.JohnInputKind)
	require.False(t, updated.HashcatSupported)
}

func TestPresetJobRepository_EngineRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	repo := NewPresetJobRepository(database.DB)

	base := models.PresetJob{
		WordlistIDs:      models.IDArray{},
		RuleIDs:          models.IDArray{},
		AttackMode:       models.AttackModeBruteForce,
		Priority:         10,
		ChunkSizeSeconds: 300,
		BinaryVersion:    "default",
		Mask:             "?d?d",
		IncrementMode:    "off",
	}

	// An unset engine is written as hashcat with empty options.
	p := base
	p.Name = "engine-default-" + uuid.New().String()[:8]
	created, err := repo.Create(ctx, p)
	require.NoError(t, err)
	require.Equal(t, models.BinaryTypeHashcat, created.Engine, "RETURNING carries the engine")
	require.True(t, created.EngineOptions.IsEmpty())

	var rawOpts string
	require.NoError(t, database.QueryRow(`SELECT engine_options::text FROM preset_jobs WHERE id = $1`, created.ID).Scan(&rawOpts))
	require.Equal(t, "{}", rawOpts, "empty options are stored as an empty object")

	// A john preset round-trips through every full-row read.
	opts := models.EngineOptions{JohnCompute: models.JohnComputeOpenCL}
	p = base
	p.Name = "engine-john-" + uuid.New().String()[:8]
	p.Engine = models.BinaryTypeJohn
	p.EngineOptions = opts
	john, err := repo.Create(ctx, p)
	require.NoError(t, err)
	require.Equal(t, models.BinaryTypeJohn, john.Engine)
	require.Equal(t, opts, john.EngineOptions)

	byID, err := repo.GetByID(ctx, john.ID)
	require.NoError(t, err)
	require.Equal(t, models.BinaryTypeJohn, byID.Engine)
	require.Equal(t, opts, byID.EngineOptions)

	byName, err := repo.GetByName(ctx, john.Name)
	require.NoError(t, err)
	require.Equal(t, models.BinaryTypeJohn, byName.Engine)
	require.Equal(t, opts, byName.EngineOptions)

	list, err := repo.List(ctx)
	require.NoError(t, err)
	found := false
	for _, j := range list {
		if j.ID == john.ID {
			found = true
			require.Equal(t, models.BinaryTypeJohn, j.Engine)
			require.Equal(t, opts, j.EngineOptions)
		}
		if j.ID == created.ID {
			require.Equal(t, models.BinaryTypeHashcat, j.Engine)
		}
	}
	require.True(t, found)

	// Update writes the engine (back to hashcat here) and returns it.
	byID.Engine = models.BinaryTypeHashcat
	byID.EngineOptions = models.EngineOptions{}
	upd, err := repo.Update(ctx, byID.ID, *byID)
	require.NoError(t, err)
	require.Equal(t, models.BinaryTypeHashcat, upd.Engine)
	require.True(t, upd.EngineOptions.IsEmpty())

	// An update that leaves the engine empty also writes hashcat, not ''.
	upd.Engine = ""
	upd2, err := repo.Update(ctx, upd.ID, *upd)
	require.NoError(t, err)
	require.Equal(t, models.BinaryTypeHashcat, upd2.Engine)
}

func TestJobExecutionRepository_EngineRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()
	repo := NewJobExecutionRepository(database)

	user := testutil.CreateTestUser(t, database, "engine-user", "engine-user@test.local", testutil.DefaultTestPassword, "user")
	client := testutil.CreateTestClient(t, database, "Engine Client", testutil.ClientCloudOpts{})
	hl := testutil.CreateTestHashlist(t, database, user.ID, client, "engine-hl")

	newJob := func(name string, engine models.BinaryType, opts models.EngineOptions) *models.JobExecution {
		t.Helper()
		createdBy := user.ID
		effective := models.NewBigInt(1000)
		base := int64(1000)
		j := &models.JobExecution{
			HashlistID:                hl,
			Status:                    models.JobExecutionStatusPending,
			Priority:                  5,
			MaxAgents:                 1,
			AttackMode:                models.AttackModeBruteForce,
			CreatedBy:                 &createdBy,
			Name:                      name,
			WordlistIDs:               models.IDArray{},
			RuleIDs:                   models.IDArray{},
			Mask:                      "?d?d?d",
			BinaryVersion:             "default",
			HashType:                  0,
			ChunkSizeSeconds:          600,
			StatusUpdatesEnabled:      true,
			AllowHighPriorityOverride: true,
			IncrementMode:             "off",
			BaseKeyspace:              &base,
			EffectiveKeyspace:         &effective,
			MultiplicationFactor:      1,
			Engine:                    engine,
			EngineOptions:             opts,
		}
		require.NoError(t, repo.Create(ctx, j))
		return j
	}

	opts := models.EngineOptions{JohnCompute: models.JohnComputeCPU}
	john := newJob("engine-john-job", models.BinaryTypeJohn, opts)
	def := newJob("engine-default-job", "", models.EngineOptions{})

	// GetByID
	got, err := repo.GetByID(ctx, john.ID)
	require.NoError(t, err)
	require.Equal(t, models.BinaryTypeJohn, got.Engine)
	require.Equal(t, opts, got.EngineOptions)

	gotDef, err := repo.GetByID(ctx, def.ID)
	require.NoError(t, err)
	require.Equal(t, models.BinaryTypeHashcat, gotDef.Engine, "unset engine is written as hashcat")
	require.True(t, gotDef.EngineOptions.IsEmpty())

	// A row inserted without the columns (as the pre-John code did) reads as hashcat.
	legacy := testutil.CreateTestJobExecution(t, database, hl, user.ID, "running")
	gotLegacy, err := repo.GetByID(ctx, legacy)
	require.NoError(t, err)
	require.Equal(t, models.BinaryTypeHashcat, gotLegacy.Engine)
	require.True(t, gotLegacy.EngineOptions.IsEmpty())

	check := func(label string, jobs []models.JobExecution) {
		t.Helper()
		seen := map[uuid.UUID]bool{}
		for _, j := range jobs {
			switch j.ID {
			case john.ID:
				require.Equal(t, models.BinaryTypeJohn, j.Engine, label)
				require.Equal(t, opts, j.EngineOptions, label)
				seen[j.ID] = true
			case def.ID:
				require.Equal(t, models.BinaryTypeHashcat, j.Engine, label)
				require.True(t, j.EngineOptions.IsEmpty(), label)
				seen[j.ID] = true
			}
		}
		require.True(t, seen[john.ID] && seen[def.ID], "%s returns both jobs", label)
	}

	pending, err := repo.GetPendingJobs(ctx)
	require.NoError(t, err)
	check("GetPendingJobs", pending)

	override, err := repo.GetPendingJobsWithHighPriorityOverride(ctx)
	require.NoError(t, err)
	check("GetPendingJobsWithHighPriorityOverride", override)

	nonCompleted, err := repo.GetNonCompletedJobsByHashlistID(ctx, hl)
	require.NoError(t, err)
	check("GetNonCompletedJobsByHashlistID", nonCompleted)

	stuck, err := repo.GetPotentiallyStuckJobs(ctx, 0)
	require.NoError(t, err)
	check("GetPotentiallyStuckJobs", stuck)

	withWork, err := repo.GetJobsWithPendingWork(ctx)
	require.NoError(t, err)
	plain := make([]models.JobExecution, 0, len(withWork))
	for _, w := range withWork {
		plain = append(plain, w.JobExecution)
	}
	check("GetJobsWithPendingWork", plain)

	// The web-UI list queries must also populate engine (GH #162): both
	// previously omitted the column, which is how /api/v1 silently reported
	// "hashcat" for John jobs.
	filter := JobFilter{}
	listed, err := repo.ListWithFilters(ctx, 100, 0, filter)
	require.NoError(t, err)
	check("ListWithFilters", listed)

	withUser, err := repo.ListWithFiltersAndUser(ctx, 100, 0, filter)
	require.NoError(t, err)
	plainWU := make([]models.JobExecution, 0, len(withUser))
	for _, wu := range withUser {
		plainWU = append(plainWU, wu.JobExecution)
	}
	check("ListWithFiltersAndUser", plainWU)

	enriched, err := repo.GetByIDWithUser(ctx, john.ID)
	require.NoError(t, err)
	require.Equal(t, models.BinaryTypeJohn, enriched.Engine, "GetByIDWithUser")
	enrichedDef, err := repo.GetByIDWithUser(ctx, def.ID)
	require.NoError(t, err)
	require.Equal(t, models.BinaryTypeHashcat, enrichedDef.Engine, "GetByIDWithUser default")
}
