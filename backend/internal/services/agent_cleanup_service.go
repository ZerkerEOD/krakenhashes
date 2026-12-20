package services

import (
	"context"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
)

// AgentCleanupService handles agent status cleanup on startup
type AgentCleanupService struct {
	agentRepo *repository.AgentRepository
}

// NewAgentCleanupService creates a new agent cleanup service
func NewAgentCleanupService(agentRepo *repository.AgentRepository) *AgentCleanupService {
	return &AgentCleanupService{
		agentRepo: agentRepo,
	}
}

// MarkAllAgentsInactive marks all agents as inactive on startup
func (s *AgentCleanupService) MarkAllAgentsInactive(ctx context.Context) error {
	debug.Log("Marking all agents as inactive on startup", nil)

	// Reset agents stranded mid auto-update by the restart. They become
	// 'inactive' (so the scheduler's status<>'updating' exclusion no longer
	// hides them once they reconnect) while keeping update_pending so the
	// update resumes. Done in one statement before the per-agent pass below.
	if err := s.agentRepo.ResetStrandedUpdates(ctx); err != nil {
		debug.Error("Failed to reset stranded agent updates on startup: %v", err)
		// Non-fatal: continue with the normal inactive sweep.
	}

	// Get all agents
	agents, err := s.agentRepo.List(ctx, nil)
	if err != nil {
		return err
	}

	// Mark each agent as inactive
	for _, agent := range agents {
		if agent.Status == models.AgentStatusActive {
			debug.Log("Marking agent as inactive on startup", map[string]interface{}{
				"agent_id":        agent.ID,
				"previous_status": agent.Status,
			})

			err := s.agentRepo.UpdateStatus(ctx, agent.ID, models.AgentStatusInactive, nil)
			if err != nil {
				debug.Error("Failed to mark agent %d as inactive: %v", agent.ID, err)
				// Continue with other agents
			}
		}
	}

	debug.Log("Completed agent cleanup", map[string]interface{}{
		"total_agents": len(agents),
	})

	return nil
}

// ReapStaleEphemeralAgents DELETES ephemeral agents (KH_EPHEMERAL enrollments,
// e.g. disposable Kubernetes burst pods) whose heartbeat is older than
// heartbeatTimeout, so dead ephemeral rows don't accumulate. It returns the
// number of agents reaped.
//
// Deletion (not revocation) is deliberate: Delete removes the agent row and its
// api_key via the existing FK-safe transaction, so a copied client cert can no
// longer attach (it authenticates to an agent ID that no longer exists), and no
// entry is added to revoked_cert_serials — which nothing prunes and which would
// otherwise grow unbounded with pod churn. Cloud agents are excluded at the
// query level (they are soft-retired by the cloud reaper to keep cost
// attribution). Use a timeout comfortably longer than the 90s mark-inactive
// threshold so a brief network blip never deletes a live pod mid-job.
func (s *AgentCleanupService) ReapStaleEphemeralAgents(ctx context.Context, heartbeatTimeout time.Duration) (int, error) {
	cutoff := time.Now().Add(-heartbeatTimeout)
	ids, err := s.agentRepo.GetStaleEphemeralAgentIDs(ctx, cutoff)
	if err != nil {
		return 0, err
	}

	reaped := 0
	for _, id := range ids {
		// DeleteStaleEphemeral re-checks heartbeat freshness under a row lock in
		// the same transaction, so an agent that reconnected after the scan is
		// skipped (deleted=false) rather than wrongly removed.
		deleted, err := s.agentRepo.DeleteStaleEphemeral(ctx, id, cutoff)
		if err != nil {
			debug.Error("Failed to reap stale ephemeral agent %d: %v", id, err)
			// Continue with the rest; a single failure must not strand the sweep.
			continue
		}
		if !deleted {
			// Agent refreshed its heartbeat between the scan and the delete.
			continue
		}
		// WARNING level so this destructive lifecycle event is auditable in
		// default (DEBUG=false) logs, where INFO/Log output is suppressed.
		debug.Warning("Reaped stale ephemeral agent id=%d (no heartbeat for > %s)", id, heartbeatTimeout)
		reaped++
	}
	return reaped, nil
}

// CleanupStaleAgents marks agents as inactive if they haven't sent heartbeat recently
func (s *AgentCleanupService) CleanupStaleAgents(ctx context.Context, heartbeatTimeout time.Duration) error {
	agents, err := s.agentRepo.List(ctx, map[string]interface{}{"status": models.AgentStatusActive})
	if err != nil {
		return err
	}

	for _, agent := range agents {
		// Check if heartbeat is stale
		if agent.LastHeartbeat.IsZero() || time.Since(agent.LastHeartbeat) > heartbeatTimeout {
			debug.Log("Marking stale agent as inactive", map[string]interface{}{
				"agent_id":       agent.ID,
				"last_heartbeat": agent.LastHeartbeat,
				"timeout":        heartbeatTimeout,
			})

			err := s.agentRepo.UpdateStatus(ctx, agent.ID, models.AgentStatusInactive, nil)
			if err != nil {
				debug.Error("Failed to mark stale agent %d as inactive: %v", agent.ID, err)
			}
		}
	}

	return nil
}
