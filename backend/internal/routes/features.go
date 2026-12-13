package routes

import (
	"net/http"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/binary"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/handlers/admin"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/handlers/agent"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/handlers/dashboard"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/handlers/engines"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/handlers/jobs"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/handlers/pot"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/handlers/vouchers"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/middleware"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/services"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/gorilla/mux"
)

// SetupDashboardRoutes configures dashboard-related routes
func SetupDashboardRoutes(jwtRouter *mux.Router, database *db.DB) {
	h := dashboard.NewHandler(repository.NewDashboardRepository(database), repository.NewAgentRepository(database))
	jwtRouter.HandleFunc("/dashboard/stats", h.GetStats).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/dashboard/recent-cracks", h.GetRecentCracks).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/dashboard/agent-health", h.GetAgentHealth).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/dashboard/attention", h.GetAttention).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/dashboard/crack-trend", h.GetCrackTrend).Methods("GET", "OPTIONS")
	debug.Info("Configured dashboard endpoints: /dashboard/stats, /dashboard/recent-cracks, /dashboard/agent-health, /dashboard/attention, /dashboard/crack-trend")
}

// SetupJobRoutes configures job-related routes
func SetupJobRoutes(jwtRouter *mux.Router) {
	jwtRouter.HandleFunc("/jobs", jobs.GetJobs).Methods("GET", "OPTIONS")
	debug.Info("Configured jobs endpoint: /jobs")
}

// SetupEngineRoutes registers the read-only engine-capability endpoint on the
// authenticated jwtRouter. GET /api/engines reports which cracking engines are
// selectable so the user-facing UI can branch on it without the admin-only
// settings-status route. John is reported selectable exactly when an active,
// verified John binary is registered (binaryManager.CountActiveBinaries), the
// same check job creation uses.
func SetupEngineRoutes(jwtRouter *mux.Router, binaryManager binary.Manager) {
	handler := engines.NewHandler(services.NewJohnAvailabilityCheck(binaryManager))
	jwtRouter.HandleFunc("/engines", handler.ListEngines).Methods("GET", "OPTIONS")
	debug.Info("Configured engines endpoint: /engines")
}

// SetupAgentRoutes registers HTTP routes on the provided jwtRouter for agent management, device and runtime operations, manual overrides (clear-busy-status, retry-update), force-cleanup, and agent scheduling.
// It constructs handlers from the supplied agentService and database to handle the registered endpoints.
func SetupAgentRoutes(jwtRouter *mux.Router, agentService *services.AgentService, database *db.DB) {
	agentHandler := agent.NewAgentHandler(agentService)
	jwtRouter.HandleFunc("/agents", agentHandler.ListAgents).Methods("GET", "OPTIONS")
	// Revoked list must precede /agents/{id} so "revoked" is not read as an ID.
	jwtRouter.HandleFunc("/agents/revoked", agentHandler.ListRevokedAgents).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/agents/{id}", agentHandler.GetAgent).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/agents/{id}", agentHandler.UpdateAgent).Methods("PUT", "OPTIONS")
	jwtRouter.HandleFunc("/agents/{id}", agentHandler.DeleteAgent).Methods("DELETE", "OPTIONS")
	jwtRouter.HandleFunc("/agents/{id}/revoke", agentHandler.RevokeAgent).Methods("POST", "OPTIONS")

	// Device management routes
	jwtRouter.HandleFunc("/agents/{id}/devices", agentHandler.GetAgentDevices).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/agents/{id}/devices/{deviceId}", agentHandler.UpdateDeviceStatus).Methods("PUT", "OPTIONS")
	jwtRouter.HandleFunc("/agents/{id}/devices/{deviceId}/runtime", agentHandler.UpdateDeviceRuntime).Methods("PATCH", "OPTIONS")
	jwtRouter.HandleFunc("/agents/{id}/with-devices", agentHandler.GetAgentWithDevices).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/agents/{id}/activity", agentHandler.GetAgentRuntime).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/agents/{id}/metrics", agentHandler.GetAgentMetrics).Methods("GET", "OPTIONS")

	// Clear busy status route - manual override for stuck agents
	jwtRouter.HandleFunc("/agents/{id}/clear-busy-status", agentHandler.ClearBusyStatus).Methods("POST", "OPTIONS")
	// Retry auto-update route - recover an agent stuck after exhausting attempts
	jwtRouter.HandleFunc("/agents/{id}/retry-update", agentHandler.RetryUpdate).Methods("POST", "OPTIONS")

	// Force cleanup route - admin only. It broadcasts a destructive command to an agent's
	// hashcat process and has no user-facing caller, so the role check lives here (GH #100).
	jwtRouter.HandleFunc("/agents/{id}/force-cleanup", func(w http.ResponseWriter, r *http.Request) {
		if !middleware.IsAdminFromContext(r.Context()) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		// Use the global JobIntegrationManager if available
		if JobIntegrationManager != nil && JobIntegrationManager.GetWebSocketIntegration() != nil {
			handler := admin.NewForceCleanupHandler(JobIntegrationManager.GetWebSocketIntegration())
			handler.ForceCleanup(w, r)
		} else {
			http.Error(w, "WebSocket integration not available", http.StatusServiceUnavailable)
		}
	}).Methods("POST", "OPTIONS")

	// Scheduling routes
	agentRepo := repository.NewAgentRepository(database)
	scheduleRepo := repository.NewAgentScheduleRepository(database)
	schedulingHandler := agent.NewSchedulingHandler(scheduleRepo, agentRepo)

	jwtRouter.HandleFunc("/agents/{id}/schedules", schedulingHandler.GetAgentSchedules).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/agents/{id}/schedules", schedulingHandler.UpdateAgentSchedule).Methods("POST", "OPTIONS")
	jwtRouter.HandleFunc("/agents/{id}/schedules/{day}", schedulingHandler.DeleteAgentSchedule).Methods("DELETE", "OPTIONS")
	jwtRouter.HandleFunc("/agents/{id}/scheduling-enabled", schedulingHandler.ToggleAgentScheduling).Methods("PUT", "OPTIONS")
	jwtRouter.HandleFunc("/agents/{id}/schedules/bulk", schedulingHandler.BulkUpdateSchedules).Methods("POST", "OPTIONS")

	debug.Info("Configured agent management endpoints: /agents")
}

// SetupVoucherRoutes configures voucher management routes
func SetupVoucherRoutes(jwtRouter *mux.Router, voucherService *services.ClaimVoucherService) {
	voucherHandler := vouchers.NewVoucherHandler(voucherService)
	jwtRouter.HandleFunc("/vouchers/temp", voucherHandler.GenerateVoucher).Methods("POST", "OPTIONS")
	jwtRouter.HandleFunc("/vouchers", voucherHandler.ListVouchers).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/vouchers/{code}/disable", voucherHandler.DeactivateVoucher).Methods("DELETE", "OPTIONS")
	debug.Info("Configured voucher management endpoints: /vouchers")
}

// SetupPotRoutes configures pot (cracked hashes) routes
func SetupPotRoutes(jwtRouter *mux.Router, hashRepo *repository.HashRepository, hashlistRepo *repository.HashListRepository, clientRepo *repository.ClientRepository, jobRepo *repository.JobExecutionRepository, teamService *services.TeamService) {
	potHandler := pot.NewHandler(hashRepo, hashlistRepo, clientRepo, jobRepo, teamService)

	// List routes
	jwtRouter.HandleFunc("/pot", potHandler.HandleListCrackedHashes).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/hashlist/{id}", potHandler.HandleListCrackedHashesByHashlist).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/client/{id}", potHandler.HandleListCrackedHashesByClient).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/job/{id}", potHandler.HandleListCrackedHashesByJob).Methods("GET", "OPTIONS")

	// Download routes for all cracked hashes
	jwtRouter.HandleFunc("/pot/download/hash-pass", potHandler.HandleDownloadHashPass).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/download/user-pass", potHandler.HandleDownloadUserPass).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/download/user", potHandler.HandleDownloadUser).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/download/pass", potHandler.HandleDownloadPass).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/download/domain-user", potHandler.HandleDownloadDomainUser).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/download/domain-user-pass", potHandler.HandleDownloadDomainUserPass).Methods("GET", "OPTIONS")

	// Download routes for hashlist-specific cracked hashes
	jwtRouter.HandleFunc("/pot/hashlist/{id}/download/hash-pass", potHandler.HandleDownloadHashPassByHashlist).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/hashlist/{id}/download/user-pass", potHandler.HandleDownloadUserPassByHashlist).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/hashlist/{id}/download/user", potHandler.HandleDownloadUserByHashlist).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/hashlist/{id}/download/pass", potHandler.HandleDownloadPassByHashlist).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/hashlist/{id}/download/domain-user", potHandler.HandleDownloadDomainUserByHashlist).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/hashlist/{id}/download/domain-user-pass", potHandler.HandleDownloadDomainUserPassByHashlist).Methods("GET", "OPTIONS")

	// Download routes for client-specific cracked hashes
	jwtRouter.HandleFunc("/pot/client/{id}/download/hash-pass", potHandler.HandleDownloadHashPassByClient).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/client/{id}/download/user-pass", potHandler.HandleDownloadUserPassByClient).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/client/{id}/download/user", potHandler.HandleDownloadUserByClient).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/client/{id}/download/pass", potHandler.HandleDownloadPassByClient).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/client/{id}/download/domain-user", potHandler.HandleDownloadDomainUserByClient).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/client/{id}/download/domain-user-pass", potHandler.HandleDownloadDomainUserPassByClient).Methods("GET", "OPTIONS")

	// Download routes for job-specific cracked hashes
	jwtRouter.HandleFunc("/pot/job/{id}/download/hash-pass", potHandler.HandleDownloadHashPassByJob).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/job/{id}/download/user-pass", potHandler.HandleDownloadUserPassByJob).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/job/{id}/download/user", potHandler.HandleDownloadUserByJob).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/job/{id}/download/pass", potHandler.HandleDownloadPassByJob).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/job/{id}/download/domain-user", potHandler.HandleDownloadDomainUserByJob).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/job/{id}/download/domain-user-pass", potHandler.HandleDownloadDomainUserPassByJob).Methods("GET", "OPTIONS")

	// Potfile (hashcat format) download routes
	jwtRouter.HandleFunc("/pot/download/potfile", potHandler.HandleDownloadPotfile).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/hashlist/{id}/download/potfile", potHandler.HandleDownloadPotfileByHashlist).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/client/{id}/download/potfile", potHandler.HandleDownloadPotfileByClient).Methods("GET", "OPTIONS")
	jwtRouter.HandleFunc("/pot/job/{id}/download/potfile", potHandler.HandleDownloadPotfileByJob).Methods("GET", "OPTIONS")

	debug.Info("Configured pot endpoints: list and download routes for all/hashlist/client/job contexts")
}
