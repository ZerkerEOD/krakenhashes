// Package engines exposes the cracking engines the backend can run jobs with
// and whether each is currently selectable. It exists so the user-facing UI can
// branch on John availability without the admin-only settings-status endpoint:
// GET /api/engines is readable by any authenticated user. John has no on/off
// toggle; it is selectable exactly when an active, verified John binary has been
// registered (plus, per job, an agent that advertises the john capability).
package engines

import (
	"encoding/json"
	"net/http"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/services"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
)

// Engine describes one cracking engine and whether it is currently selectable.
// The frontend lists these to populate an engine selector and gates every John
// affordance on the john engine's Enabled flag (also surfaced as the top-level
// JohnEnabled).
type Engine struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

// EnginesResponse is the body of GET /api/engines.
type EnginesResponse struct {
	// JohnEnabled lets the UI branch on a single top-level flag. It is true
	// exactly when an active, verified John binary is registered, computed live
	// on every request, so registering or removing a John binary flips it with
	// no restart and with no change here.
	JohnEnabled bool     `json:"john_enabled"`
	Engines     []Engine `json:"engines"`
}

// Handler serves GET /api/engines. It holds the John-availability check so the
// endpoint reports john as selectable exactly when a verified John binary is
// registered — the same check job creation uses (see
// services.NewJohnAvailabilityCheck).
type Handler struct {
	johnAvailable services.JohnAvailabilityFunc
}

// NewHandler builds the engines handler. johnAvailable reports whether an
// active, verified John binary exists.
func NewHandler(johnAvailable services.JohnAvailabilityFunc) *Handler {
	return &Handler{johnAvailable: johnAvailable}
}

// ListEngines handles GET /api/engines. It reports the cracking engines the
// backend knows about and whether each is selectable. John is selectable
// exactly when an active, verified John binary is registered; hashcat is always
// enabled. A lookup failure fails closed (john reported disabled) so a transient
// store error never advertises an engine that cannot run.
func (h *Handler) ListEngines(w http.ResponseWriter, r *http.Request) {
	johnEnabled := false
	if h.johnAvailable != nil {
		available, err := h.johnAvailable(r.Context())
		if err != nil {
			debug.Error("engines: failed to determine John engine availability: %v", err)
		} else {
			johnEnabled = available
		}
	}

	resp := EnginesResponse{
		JohnEnabled: johnEnabled,
		Engines: []Engine{
			{ID: string(models.BinaryTypeHashcat), Name: "Hashcat", Enabled: true},
			{ID: string(models.BinaryTypeJohn), Name: "John the Ripper", Enabled: johnEnabled},
		},
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		debug.Error("engines: failed to encode response: %v", err)
	}
}
