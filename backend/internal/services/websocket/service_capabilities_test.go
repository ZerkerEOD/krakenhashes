package websocket

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/services"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/testutil"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestHandleAgentStatus_CapabilityIngestion is the DB-backed end-to-end test of
// the Phase 1D capability wire path: an agent_status message's `capabilities`
// field must flow through handleAgentStatus into the agents.capabilities column
// via the real AgentService/repository, honoring the fail-closed nil-guard (an
// agent that never sends the key must not have its stored capabilities
// clobbered). This is the one hop the scheduler gate tests and the repo
// round-trip do not cover — the ingestion decision in service.go — and it
// exercises the real path without a live agent process.
func TestHandleAgentStatus_CapabilityIngestion(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping database test in short mode")
	}
	database := testutil.SetupTestDB(t)
	ctx := context.Background()

	agentRepo := repository.NewAgentRepository(database)
	svc := &Service{
		agentService: services.NewAgentService(
			agentRepo,
			repository.NewClaimVoucherRepository(database),
			repository.NewFileRepository(database, ""),
			repository.NewAgentDeviceRepository(database),
			repository.NewJobTaskRepository(database),
			repository.NewJobExecutionRepository(database),
		),
	}

	// readCaps returns the agent's persisted capabilities straight from the
	// column. (GetByID can't scan a NULL last_heartbeat, which freshly-created
	// test agents have; the GetByID capabilities scan path is covered by
	// repository.TestAgentRepository_Capabilities.)
	readCaps := func(id int) []string {
		var raw []byte
		require.NoError(t, database.QueryRowContext(ctx, `SELECT capabilities FROM agents WHERE id = $1`, id).Scan(&raw))
		var caps []string
		require.NoError(t, json.Unmarshal(raw, &caps))
		return caps
	}

	// status wraps a raw agent_status JSON body in a Message (Type is unused by
	// handleAgentStatus, so the raw body controls key presence exactly).
	status := func(body string) *Message { return &Message{Payload: json.RawMessage(body)} }

	newAgent := func() (int, *models.Agent) {
		suffix := uuid.NewString()[:8]
		user := testutil.CreateTestUser(t, database, "wscap-"+suffix, "wscap-"+suffix+"@test.local", testutil.DefaultTestPassword, "user")
		id := testutil.CreateTestAgent(t, database, user.ID, nil)
		return id, &models.Agent{ID: id}
	}

	t.Run("advertised engines are persisted", func(t *testing.T) {
		id, agent := newAgent()
		require.NoError(t, svc.handleAgentStatus(ctx, agent, status(`{"status":"active","capabilities":["hashcat","john"]}`)))
		require.ElementsMatch(t, []string{"hashcat", "john"}, readCaps(id))
	})

	t.Run("absent key does not clobber stored capabilities (fail-closed)", func(t *testing.T) {
		id, agent := newAgent()
		// The agent first advertises hashcat+john.
		require.NoError(t, svc.handleAgentStatus(ctx, agent, status(`{"status":"active","capabilities":["hashcat","john"]}`)))
		// A later status with NO capabilities key (an older agent, or a status
		// emitted before the field existed) must leave the column untouched.
		require.NoError(t, svc.handleAgentStatus(ctx, agent, status(`{"status":"active"}`)))
		require.ElementsMatch(t, []string{"hashcat", "john"}, readCaps(id), "a nil capabilities slice must not clobber the stored set")
	})

	t.Run("explicit empty array is persisted (agent now advertises nothing)", func(t *testing.T) {
		id, agent := newAgent()
		require.NoError(t, svc.handleAgentStatus(ctx, agent, status(`{"status":"active","capabilities":["hashcat","john"]}`)))
		// An explicit [] (present but empty) means the agent advertises no engine
		// → hashcat-only fail-closed. It IS persisted, overwriting the prior set.
		require.NoError(t, svc.handleAgentStatus(ctx, agent, status(`{"status":"active","capabilities":[]}`)))
		require.Empty(t, readCaps(id), "an explicit empty array must be persisted")
	})
}
