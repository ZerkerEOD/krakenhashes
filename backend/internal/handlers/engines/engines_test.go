package engines

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/services"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// findEngine returns the engine with the given id, or nil.
func findEngine(engines []Engine, id string) *Engine {
	for i := range engines {
		if engines[i].ID == id {
			return &engines[i]
		}
	}
	return nil
}

// johnAvailableFunc returns a JohnAvailabilityFunc that always reports the given
// availability and no error.
func johnAvailableFunc(available bool) services.JohnAvailabilityFunc {
	return func(context.Context) (bool, error) { return available, nil }
}

func doListEngines(t *testing.T, johnAvailable services.JohnAvailabilityFunc) EnginesResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/engines", nil)
	rec := httptest.NewRecorder()
	NewHandler(johnAvailable).ListEngines(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))

	var resp EnginesResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp
}

// With no verified John binary registered, John must be reported disabled while
// hashcat is always enabled.
func TestListEngines_NoJohnBinary(t *testing.T) {
	resp := doListEngines(t, johnAvailableFunc(false))
	assert.False(t, resp.JohnEnabled, "john_enabled must be false when no John binary is registered")

	hashcat := findEngine(resp.Engines, "hashcat")
	require.NotNil(t, hashcat, "hashcat engine must be listed")
	assert.True(t, hashcat.Enabled, "hashcat is always enabled")

	john := findEngine(resp.Engines, "john")
	require.NotNil(t, john, "john engine must be listed so the UI can show it")
	assert.False(t, john.Enabled, "john must be disabled when no John binary is registered")
}

// With a verified John binary registered, John is reported enabled, proving the
// endpoint reflects binary presence.
func TestListEngines_JohnBinaryRegistered(t *testing.T) {
	resp := doListEngines(t, johnAvailableFunc(true))
	assert.True(t, resp.JohnEnabled, "john_enabled must be true when a verified John binary is registered")

	john := findEngine(resp.Engines, "john")
	require.NotNil(t, john)
	assert.True(t, john.Enabled, "john engine must be enabled when a verified John binary is registered")

	hashcat := findEngine(resp.Engines, "hashcat")
	require.NotNil(t, hashcat)
	assert.True(t, hashcat.Enabled)
}

// A store lookup failure fails closed: John is reported disabled while hashcat
// stays enabled, so a transient error never advertises an engine that can't run.
func TestListEngines_LookupErrorFailsClosed(t *testing.T) {
	failing := services.JohnAvailabilityFunc(func(context.Context) (bool, error) {
		return false, errors.New("binary store unavailable")
	})
	resp := doListEngines(t, failing)
	assert.False(t, resp.JohnEnabled, "a lookup failure must fail closed")

	john := findEngine(resp.Engines, "john")
	require.NotNil(t, john)
	assert.False(t, john.Enabled)

	hashcat := findEngine(resp.Engines, "hashcat")
	require.NotNil(t, hashcat)
	assert.True(t, hashcat.Enabled)
}
