package jobs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/middleware"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/services"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

/*
 * Engine surfacing for the job views (GH #162): the web-UI endpoints must
 * report job_executions.engine so operators can tell hashcat and John jobs
 * apart. Covers the list (GET /api/jobs), the user-scoped list
 * (GET /api/user/jobs) and the detail (GET /api/jobs/{id}) responses.
 *
 * The repository list queries previously omitted the engine column, which is
 * exactly how the /api/v1 list silently reported "hashcat" for John jobs
 * (the struct field existed but was never populated). These tests mount the
 * production handlers over the real repositories so the SELECT/scan plumbing
 * is exercised end to end, not just the JSON shape.
 *
 * Shares the test database with other packages: run under `go test -p 1`, no t.Parallel().
 */

// seedEngineFixtures creates one John job and one default (hashcat) job.
func seedEngineFixtures(t *testing.T, database *db.DB) (user *models.User, johnJob, hashcatJob uuid.UUID) {
	t.Helper()
	testutil.TruncateAll(t, database)
	testutil.SeedDefaults(t, database)
	testutil.SetTeamsEnabled(t, database, false)

	user = testutil.CreateTestUser(t, database, "engine-view-user", "engine-view-user@test.local", testutil.DefaultTestPassword, "user")
	client := testutil.CreateTestClient(t, database, "Engine View Client", testutil.ClientCloudOpts{})
	hl := testutil.CreateTestHashlist(t, database, user.ID, client, "engine-view-hl")

	hashcatJob = testutil.CreateTestJobExecution(t, database, hl, user.ID, "completed")
	johnJob = testutil.CreateTestJobExecution(t, database, hl, user.ID, "completed")

	// Flip one job to the John engine, as job creation does for engine=john.
	if _, err := database.ExecContext(context.Background(),
		`UPDATE job_executions SET engine = 'john' WHERE id = $1`, johnJob); err != nil {
		t.Fatalf("set engine=john on job %s: %v", johnJob, err)
	}
	return user, johnJob, hashcatJob
}

// newEngineRouter mounts the three read routes under test exactly as
// routes/user.go does. Teams are disabled in these tests, so the team
// middleware and teamService paths stay dormant; the repos the routes touch
// are real, everything else is nil (fixture jobs have no wordlists/rules,
// hash_type 0 and no preset, so those stores are never dereferenced).
func newEngineRouter(database *db.DB) http.Handler {
	h := NewUserJobsHandler(
		repository.NewJobExecutionRepository(database),
		repository.NewJobTaskRepository(database),
		nil,
		nil,
		repository.NewHashListRepository(database),
		nil,
		nil,
		nil,
		nil, nil, nil, nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		services.NewTeamService(
			database,
			repository.NewTeamRepository(database),
			repository.NewClientTeamRepository(database),
			repository.NewHashListRepository(database),
			repository.NewJobExecutionRepository(database),
			repository.NewAgentRepository(database),
			repository.NewSystemSettingsRepository(database),
			repository.NewTeamAgentTrustRepository(database),
		),
		nil,
		nil,
		nil,
	)
	root := mux.NewRouter()
	api := root.PathPrefix("/api").Subrouter()
	api.HandleFunc("/jobs", h.ListJobs).Methods("GET")
	api.HandleFunc("/jobs/{id}", h.GetJobDetail).Methods("GET")
	api.HandleFunc("/user/jobs", h.ListUserJobs).Methods("GET")
	return root
}

// doAs issues an authenticated request. Both context styles are provided:
// the middleware keys (ListJobs/GetJobDetail) and the plain "user_id" string
// key ListUserJobs reads.

func TestEngineVisibleInJobEndpoints(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	user, johnJob, hashcatJob := seedEngineFixtures(t, database)
	router := newEngineRouter(database)

	do := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		ctx := context.WithValue(req.Context(), middleware.ContextKeyUserID, user.ID.String())
		ctx = context.WithValue(ctx, middleware.ContextKeyUserRole, "user")
		ctx = context.WithValue(ctx, "user_id", user.ID.String())
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req.WithContext(ctx))
		return rec
	}

	decodeBody := func(rec *httptest.ResponseRecorder) map[string]interface{} {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		var body map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		return body
	}

	t.Run("list reports engine for both jobs", func(t *testing.T) {
		body := decodeBody(do("GET", "/api/jobs"))
		jobs, ok := body["jobs"].([]interface{})
		if !ok || len(jobs) != 2 {
			t.Fatalf("want 2 jobs in list response, got: %s", rec2str(body))
		}
		byID := map[string]map[string]interface{}{}
		for _, raw := range jobs {
			j := raw.(map[string]interface{})
			byID[j["id"].(string)] = j
			if _, ok := j["engine"]; !ok {
				t.Fatalf("job %s has no engine field", j["id"])
			}
		}
		if got := byID[johnJob.String()]["engine"]; got != "john" {
			t.Fatalf("john job engine = %v, want john", got)
		}
		if got := byID[hashcatJob.String()]["engine"]; got != "hashcat" {
			t.Fatalf("hashcat job engine = %v, want hashcat", got)
		}
	})

	t.Run("user list reports engine (dashboard source)", func(t *testing.T) {
		body := decodeBody(do("GET", "/api/user/jobs"))
		// The user-jobs payload shape mirrors ListJobs; find the jobs array
		// wherever the handler puts it.
		jobsRaw, ok := body["jobs"].([]interface{})
		if !ok {
			t.Fatalf("no jobs array in user jobs response: %s", rec2str(body))
		}
		engines := map[string]string{}
		for _, raw := range jobsRaw {
			j := raw.(map[string]interface{})
			if e, ok := j["engine"].(string); ok {
				engines[j["id"].(string)] = e
			}
		}
		if engines[johnJob.String()] != "john" || engines[hashcatJob.String()] != "hashcat" {
			t.Fatalf("user jobs engines = %v, want john/hashcat for %s/%s",
				engines, johnJob, hashcatJob)
		}
	})

	t.Run("detail reports engine", func(t *testing.T) {
		body := decodeBody(do("GET", "/api/jobs/"+johnJob.String()))
		if got := body["engine"]; got != "john" {
			t.Fatalf("detail engine = %v, want john", got)
		}
		body = decodeBody(do("GET", "/api/jobs/"+hashcatJob.String()))
		if got := body["engine"]; got != "hashcat" {
			t.Fatalf("detail engine = %v, want hashcat", got)
		}
	})
}

// rec2str renders a decoded body compactly for failure messages.
func rec2str(body map[string]interface{}) string {
	b, _ := json.Marshal(body)
	if len(b) > 512 {
		b = b[:512]
	}
	return string(b)
}
