package urlimport

import (
	"sync"
	"time"

	"github.com/google/uuid"
)

// State is the lifecycle state of one background import.
type State string

const (
	StateDownloading State = "downloading" // fetch in flight
	StateProcessing  State = "processing"  // download done, dedupe/store running
	StateCompleted   State = "completed"   // resource created (or duplicate found)
	StateFailed      State = "failed"      // terminal failure; Error explains
)

// completedTTL is how long finished imports stay in the registry before
// being swept. Clients are expected to poll well within this window.
const completedTTL = time.Hour

// Status is the externally visible snapshot of an import, returned by the
// per-resource status endpoints as JSON.
type Status struct {
	ImportID        string  `json:"import_id"`
	UserID          string  `json:"-"` // ownership, not exposed
	State           State   `json:"state"`
	DownloadedBytes int64   `json:"downloaded_bytes"`
	TotalBytes      int64   `json:"total_bytes"` // 0 = unknown (indeterminate)
	ResourceID      int64   `json:"resource_id,omitempty"`
	Duplicate       bool    `json:"duplicate,omitempty"`
	Error           string  `json:"error,omitempty"`
	Percent         float64 `json:"percent"` // computed; meaningful when TotalBytes > 0
}

// snapshot is the internal registry record.
type snapshot struct {
	status       Status
	finishedAt   time.Time // zero while still running
	lastProgress time.Time
}

// Registry tracks in-flight background imports in process memory. Deliberate
// v1 trade-off (GH #157): no database persistence, so restarts drop records
// of running imports — acceptable because imports are short-lived (bounded by
// ImportTimeout) and a restart also kills their goroutines. Avoids a schema
// migration for a transient status feed.
type Registry struct {
	mu      sync.Mutex
	entries map[string]*snapshot
}

// DefaultRegistry is the process-wide import tracker shared by every resource
// type that supports URL import (wordlists, rules). Import ids are UUIDs, so
// a single registry can safely multiplex heterogeneous imports.
var DefaultRegistry = NewRegistry()

// NewRegistry returns an empty import registry.
func NewRegistry() *Registry {
	return &Registry{entries: make(map[string]*snapshot)}
}

// Create registers a new import owned by userID and returns its id.
func (r *Registry) Create(userID string) string {
	id := uuid.NewString()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked(time.Now())
	r.entries[id] = &snapshot{
		status: Status{
			ImportID: id,
			UserID:   userID,
			State:    StateDownloading,
		},
		lastProgress: time.Now(),
	}
	return id
}

// Get returns an owned snapshot. Lookups are scoped to the owning user: a
// different (or anonymous) caller gets false, indistinguishable from a
// nonexistent/expired import.
func (r *Registry) Get(importID, userID string) (Status, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.entries[importID]
	if !ok || s.status.UserID != userID {
		return Status{}, false
	}
	st := s.status
	if st.TotalBytes > 0 {
		st.Percent = float64(st.DownloadedBytes) / float64(st.TotalBytes) * 100
		if st.Percent > 100 {
			st.Percent = 100
		}
	}
	return st, true
}

// Update mutates an owned import under the registry lock. The update function
// must not call back into the Registry.
func (r *Registry) Update(importID string, fn func(*Status)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.entries[importID]
	if !ok {
		return
	}
	before := s.status.State
	fn(&s.status)
	now := time.Now()
	s.lastProgress = now
	if s.status.State != before && (s.status.State == StateCompleted || s.status.State == StateFailed) {
		s.finishedAt = now
	}
}

// Prune removes completed/failed imports older than completedTTL.
func (r *Registry) Prune() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked(time.Now())
}

func (r *Registry) pruneLocked(now time.Time) {
	for id, s := range r.entries {
		if !s.finishedAt.IsZero() && now.Sub(s.finishedAt) > completedTTL {
			delete(r.entries, id)
		}
	}
}
