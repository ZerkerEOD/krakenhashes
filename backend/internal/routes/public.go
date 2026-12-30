package routes

import (
	"encoding/json"
	"net/http"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/config"
	khdatabase "github.com/ZerkerEOD/krakenhashes/backend/internal/database"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/email"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/handlers"
	agenthandlers "github.com/ZerkerEOD/krakenhashes/backend/internal/handlers/agent"
	authhandler "github.com/ZerkerEOD/krakenhashes/backend/internal/handlers/auth"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/handlers/public"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/readiness"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/services"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/services/branding"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/sso"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/tls"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/gorilla/mux"
)

// SetupPublicRoutes configures all public routes that don't require authentication
// SetupPublicRoutes registers all public (unauthenticated) HTTP routes on the provided Gorilla mux router.
// It configures authentication endpoints, SSO routes, health and version checks, agent registration and configuration,
// the password policy endpoint, and public agent/launcher download endpoints. It returns the initialized SSO manager for use by admin routes.
func SetupPublicRoutes(apiRouter *mux.Router, database *db.DB, agentService *services.AgentService, binaryService *services.AgentBinaryService, appConfig *config.Config, tlsProvider tls.Provider) *sso.Manager {
	debug.Debug("Setting up public routes")

	// Auth endpoints
	emailService := email.NewService(database.DB)
	authHandler := authhandler.NewHandler(database, emailService)
	apiRouter.HandleFunc("/login", authHandler.LoginHandler).Methods("POST", "OPTIONS")
	apiRouter.HandleFunc("/logout", authHandler.LogoutHandler).Methods("POST", "OPTIONS")
	apiRouter.HandleFunc("/check-auth", authHandler.CheckAuthHandler).Methods("GET", "OPTIONS")
	apiRouter.HandleFunc("/verify-mfa", authHandler.VerifyMFAHandler).Methods("POST", "OPTIONS")
	debug.Info("Configured authentication endpoints: /login, /logout, /check-auth, /verify-mfa")

	// Setup SSO routes (LDAP, SAML, OAuth/OIDC)
	ssoManager := SetupSSORoutes(apiRouter, database.DB, appConfig)

	// Health check endpoint - publicly accessible
	publicRouter := apiRouter.PathPrefix("").Subrouter()
	publicRouter.Use(CORSMiddleware)
	publicRouter.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		debug.Info("Health check request from %s", r.RemoteAddr)
		debug.Debug("Health check request headers: %s", debug.SanitizeHeaders(r.Header))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK"))
	}).Methods("GET", "OPTIONS")
	debug.Info("Configured health check endpoint: /health")

	// Ref-count backfill status - publicly accessible, informational only.
	// Reports the startup ref_count backfill snapshot (see internal/database/backfill.go).
	// Body intentionally kept OUT of /health so its plain-"OK" contract is unchanged.
	publicRouter.HandleFunc("/health/backfill", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		status := khdatabase.GetBackfillStatus()
		if status.Completed && status.Error == "" {
			w.WriteHeader(http.StatusOK)
		} else if status.Error != "" {
			w.WriteHeader(http.StatusServiceUnavailable)
		} else {
			w.WriteHeader(http.StatusOK)
		}
		json.NewEncoder(w).Encode(status)
	}).Methods("GET", "OPTIONS")
	debug.Info("Configured health backfill status endpoint: /health/backfill")

	// Readiness + migration progress. Drives the Kubernetes readiness probe
	// (200 when the app has finished its async startup work, 503 while a startup
	// migration or the potfile bloom load is still running) AND the frontend
	// migration screen, which reads the JSON body (phase, percent, ETA) and
	// redirects to the login page once ready. Liveness/startup probes use /health
	// (always 200 once bound); this endpoint reflects true readiness.
	publicRouter.HandleFunc("/health/ready", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		snap := readiness.Snapshot()
		if snap.Ready {
			w.WriteHeader(http.StatusOK)
		} else {
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		json.NewEncoder(w).Encode(snap)
	}).Methods("GET", "OPTIONS")
	debug.Info("Configured readiness endpoint: /health/ready")

	// Version endpoint - publicly accessible
	publicRouter.HandleFunc("/version", handlers.GetVersion).Methods("GET", "OPTIONS")
	debug.Info("Configured version endpoint: /version")

	// Branding endpoints - publicly accessible so the login page can render the
	// configured name, colours, logo and favicon before authentication.
	brandingHandler := public.NewBrandingHandler(branding.Default())
	publicRouter.HandleFunc("/branding", brandingHandler.Get).Methods("GET", "OPTIONS")
	publicRouter.HandleFunc("/branding/logo", brandingHandler.Logo).Methods("GET", "OPTIONS")
	publicRouter.HandleFunc("/branding/favicon", brandingHandler.Favicon).Methods("GET", "OPTIONS")
	debug.Info("Configured branding endpoints: /branding, /branding/logo, /branding/favicon")

	// Agent registration endpoint
	registrationHandler := handlers.NewRegistrationHandler(agentService, appConfig, tlsProvider)
	apiRouter.HandleFunc("/agent/register", registrationHandler.HandleRegistration).Methods("POST", "OPTIONS")
	debug.Info("Configured agent registration endpoint: /agent/register")

	// Agent configuration endpoint - publicly accessible for agents to get WebSocket config
	apiRouter.HandleFunc("/agent/config", agenthandlers.GetConfig).Methods("GET", "OPTIONS")
	debug.Info("Configured agent configuration endpoint: /agent/config")

	// Get password policy endpoint
	publicRouter.HandleFunc("/password/policy", func(w http.ResponseWriter, r *http.Request) {
		settings, err := database.GetAuthSettings()
		if err != nil {
			debug.Error("Failed to get password policy: %v", err)
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}

		response := struct {
			MinPasswordLength   int  `json:"minPasswordLength"`
			RequireUppercase    bool `json:"requireUppercase"`
			RequireLowercase    bool `json:"requireLowercase"`
			RequireNumbers      bool `json:"requireNumbers"`
			RequireSpecialChars bool `json:"requireSpecialChars"`
		}{
			MinPasswordLength:   settings.MinPasswordLength,
			RequireUppercase:    settings.RequireUppercase,
			RequireLowercase:    settings.RequireLowercase,
			RequireNumbers:      settings.RequireNumbers,
			RequireSpecialChars: settings.RequireSpecialChars,
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(response)
	}).Methods("GET")
	debug.Info("Configured password policy endpoint: /password/policy")

	// Agent download endpoints - publicly accessible
	agentDownloadHandler := public.NewAgentDownloadHandler(binaryService)
	apiRouter.HandleFunc("/public/agent/platforms", agentDownloadHandler.GetAvailablePlatforms).Methods("GET", "OPTIONS")
	apiRouter.HandleFunc("/public/agent/download/{os}/{arch}", agentDownloadHandler.DownloadAgent).Methods("GET", "OPTIONS")
	apiRouter.HandleFunc("/public/agent/version", agentDownloadHandler.GetAgentVersion).Methods("GET", "OPTIONS")
	apiRouter.HandleFunc("/public/agent/checksums", agentDownloadHandler.GetChecksums).Methods("GET", "OPTIONS")
	// Launcher (auto-updating supervisor) download endpoints
	apiRouter.HandleFunc("/public/agent/launcher/platforms", agentDownloadHandler.GetLauncherPlatforms).Methods("GET", "OPTIONS")
	apiRouter.HandleFunc("/public/agent/launcher/download/{os}/{arch}", agentDownloadHandler.DownloadLauncher).Methods("GET", "OPTIONS")
	apiRouter.HandleFunc("/public/agent/launcher/version", agentDownloadHandler.GetLauncherVersion).Methods("GET", "OPTIONS")
	debug.Info("Configured agent + launcher download endpoints")

	return ssoManager
}
