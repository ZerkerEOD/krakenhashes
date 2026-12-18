package scheduler

import (
	"context"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	wsservice "github.com/ZerkerEOD/krakenhashes/backend/internal/services/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestClassifyClientWordlistPath(t *testing.T) {
	clientUUID := "550e8400-e29b-41d4-a716-446655440000"

	tests := []struct {
		name         string
		path         string
		wantIsClient bool
		wantClientID string // expected UUID string when wantIsClient; ignored otherwise
		wantFilename string
	}{
		{
			name:         "client wordlist",
			path:         "wordlists/clients/" + clientUUID + "/rockyou.txt",
			wantIsClient: true,
			wantClientID: clientUUID,
			wantFilename: "rockyou.txt",
		},
		{
			name:         "client potfile",
			path:         "wordlists/clients/" + clientUUID + "/potfile.txt",
			wantIsClient: true,
			wantClientID: clientUUID,
			wantFilename: "potfile.txt",
		},
		{
			name:         "global wordlist",
			path:         "wordlists/general/rockyou.txt",
			wantIsClient: false,
		},
		{
			name:         "custom wordlist",
			path:         "wordlists/custom/x.txt",
			wantIsClient: false,
		},
		{
			name:         "association wordlist",
			path:         "wordlists/association/5_x.txt",
			wantIsClient: false,
		},
		{
			name:         "malformed uuid",
			path:         "wordlists/clients/not-a-uuid/x.txt",
			wantIsClient: false,
		},
		{
			name:         "wrong prefix",
			path:         "rules/clients/" + clientUUID + "/x.txt",
			wantIsClient: false,
		},
		{
			name:         "too few segments",
			path:         "wordlists/clients/" + clientUUID,
			wantIsClient: false,
		},
		{
			name:         "empty filename",
			path:         "wordlists/clients/" + clientUUID + "/",
			wantIsClient: false,
		},
		{
			name:         "empty path",
			path:         "",
			wantIsClient: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isClient, clientID, filename := classifyClientWordlistPath(tt.path)

			if isClient != tt.wantIsClient {
				t.Fatalf("isClient = %v, want %v", isClient, tt.wantIsClient)
			}

			if !tt.wantIsClient {
				// Non-client paths must return the zero values.
				if clientID != uuid.Nil {
					t.Errorf("clientID = %s, want uuid.Nil", clientID)
				}
				if filename != "" {
					t.Errorf("filename = %q, want empty", filename)
				}
				return
			}

			if clientID.String() != tt.wantClientID {
				t.Errorf("clientID = %s, want %s", clientID, tt.wantClientID)
			}
			if filename != tt.wantFilename {
				t.Errorf("filename = %q, want %q", filename, tt.wantFilename)
			}
		})
	}
}

// insertRouteTestClient creates a client plus one client_wordlists row and
// registers cleanup. Returns the client ID and the client_wordlists row ID.
func insertRouteTestClient(t *testing.T, database *db.DB, fileName, filePath string) (uuid.UUID, uuid.UUID) {
	t.Helper()
	ctx := context.Background()

	clientID := uuid.New()
	_, err := database.ExecContext(ctx,
		`INSERT INTO clients (id, name, description) VALUES ($1, $2, $3)`,
		clientID, "route-client-"+clientID.String()[:8], "gh135 routeClientLists test")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = database.ExecContext(context.Background(),
			`DELETE FROM clients WHERE id = $1`, clientID)
	})

	wordlistID := uuid.New()
	_, err = database.ExecContext(ctx,
		`INSERT INTO client_wordlists (id, client_id, file_path, file_name, file_size, line_count, md5_hash)
		 VALUES ($1, $2, $3, $4, 0, 0, '')`,
		wordlistID, clientID, filePath, fileName)
	require.NoError(t, err)
	return clientID, wordlistID
}

// TestRouteClientLists_RoutesAndStrips covers the happy path on a real
// client_wordlists row: the global ref is untouched, the client wordlist is
// routed into the dedicated index-aligned fields with the recovered row UUID,
// and — for straight mode — removed from the generic WordlistPaths so the
// agent's ensure chain handles it exclusively (GH #135).
func TestRouteClientLists_RoutesAndStrips(t *testing.T) {
	database := requireSchedulerTestDB(t)
	ctx := context.Background()

	clientID, wordlistID := insertRouteTestClient(t, database,
		"My List!.txt", "/data/krakenhashes/wordlists/clients/"+uuid.New().String()+"/my_list_.txt")
	sanitizedName := "my_list_.txt"

	payload := &wsservice.TaskAssignmentPayload{
		AttackMode:    AttackModeStraight,
		ClientID:      clientID.String(),
		WordlistPaths: []string{"wordlists/general/rockyou.txt", "wordlists/clients/" + clientID.String() + "/" + sanitizedName},
	}

	require.NoError(t, routeClientLists(ctx, database, payload))

	require.Equal(t, []string{"wordlists/general/rockyou.txt"}, payload.WordlistPaths,
		"client ref must be stripped from the generic wordlist paths in straight mode")
	require.Equal(t, []string{"wordlists/clients/" + clientID.String() + "/" + sanitizedName}, payload.ClientWordlistPaths)
	require.Equal(t, []string{wordlistID.String()}, payload.ClientWordlistIDs,
		"the routed ID must be the client_wordlists ROW uuid — the download URL resolves it via GetFilePath")
	require.Empty(t, payload.ClientPotfilePath)
}

// TestRouteClientLists_PotfileRoutedByID checks the potfile special case: it
// is routed to ClientPotfilePath without any client_wordlists lookup (the
// serving endpoint keys on ClientID, which comes from hashlists.client_id).
func TestRouteClientLists_PotfileRoutedByID(t *testing.T) {
	database := requireSchedulerTestDB(t)
	ctx := context.Background()

	clientID, _ := insertRouteTestClient(t, database,
		"placeholder.txt", "/data/krakenhashes/wordlists/clients/"+uuid.New().String()+"/placeholder.txt")

	ref := "wordlists/clients/" + clientID.String() + "/potfile.txt"
	payload := &wsservice.TaskAssignmentPayload{
		AttackMode:    AttackModeStraight,
		ClientID:      clientID.String(),
		WordlistPaths: []string{ref},
	}

	require.NoError(t, routeClientLists(ctx, database, payload))
	require.Empty(t, payload.WordlistPaths)
	require.Empty(t, payload.ClientWordlistPaths)
	require.Equal(t, ref, payload.ClientPotfilePath)
}

// TestRouteClientLists_CombinatorKeepsPositionalRef checks that in combinator
// mode the routed client ref ALSO stays in WordlistPaths at its slot, because
// -a 1 reads two wordlists positionally.
func TestRouteClientLists_CombinatorKeepsPositionalRef(t *testing.T) {
	database := requireSchedulerTestDB(t)
	ctx := context.Background()

	clientID, wordlistID := insertRouteTestClient(t, database,
		"combo.txt", "/data/krakenhashes/wordlists/clients/"+uuid.New().String()+"/combo.txt")

	ref := "wordlists/clients/" + clientID.String() + "/combo.txt"
	payload := &wsservice.TaskAssignmentPayload{
		AttackMode:    AttackModeCombinator,
		ClientID:      clientID.String(),
		WordlistPaths: []string{ref, "wordlists/general/rockyou.txt"},
	}

	require.NoError(t, routeClientLists(ctx, database, payload))
	require.Equal(t, []string{ref, "wordlists/general/rockyou.txt"}, payload.WordlistPaths,
		"combinator needs the ref kept positionally")
	require.Equal(t, []string{ref}, payload.ClientWordlistPaths)
	require.Equal(t, []string{wordlistID.String()}, payload.ClientWordlistIDs)
}

// TestRouteClientLists_UnresolvableRefFailsDispatch is the GH #135 guard: a
// client ref with no matching client_wordlists row must FAIL the dispatch.
// The old best-effort behavior left the ref in WordlistPaths, but the agent's
// ensureWordlists deliberately skips "wordlists/clients/…" paths (the generic
// endpoint 404s there) — so the file was never downloaded and hashcat failed
// with "file not found" on the agent.
func TestRouteClientLists_UnresolvableRefFailsDispatch(t *testing.T) {
	database := requireSchedulerTestDB(t)
	ctx := context.Background()

	// A client with NO client_wordlists rows.
	clientID := uuid.New()
	_, err := database.ExecContext(ctx,
		`INSERT INTO clients (id, name, description) VALUES ($1, $2, $3)`,
		clientID, "route-client-empty-"+clientID.String()[:8], "gh135 routeClientLists test")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = database.ExecContext(context.Background(),
			`DELETE FROM clients WHERE id = $1`, clientID)
	})

	payload := &wsservice.TaskAssignmentPayload{
		AttackMode:    AttackModeStraight,
		ClientID:      clientID.String(),
		WordlistPaths: []string{"wordlists/clients/" + clientID.String() + "/ghost.txt"},
	}

	err = routeClientLists(ctx, database, payload)
	require.Error(t, err, "an unresolvable client ref must fail the dispatch instead of shipping a guaranteed hashcat failure")
	require.Contains(t, err.Error(), "ghost.txt")
}

// TestRouteClientLists_GlobalPathsUntouchedWhenNoClientRefs is a cheap sanity
// check that a payload with only global wordlists passes through unchanged and
// needs no database round trip beyond the (skipped) empty check.
func TestRouteClientLists_GlobalPathsUntouchedWhenNoClientRefs(t *testing.T) {
	database := requireSchedulerTestDB(t)
	ctx := context.Background()

	payload := &wsservice.TaskAssignmentPayload{
		AttackMode:    AttackModeStraight,
		WordlistPaths: []string{"wordlists/general/rockyou.txt", "wordlists/custom/x.txt"},
	}

	require.NoError(t, routeClientLists(ctx, database, payload))
	require.Equal(t, []string{"wordlists/general/rockyou.txt", "wordlists/custom/x.txt"}, payload.WordlistPaths)
	require.Empty(t, payload.ClientWordlistPaths)
	require.Empty(t, payload.ClientWordlistIDs)
	require.Empty(t, payload.ClientPotfilePath)
}
