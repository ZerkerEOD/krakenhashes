package routes

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/config"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	adminclient "github.com/ZerkerEOD/krakenhashes/backend/internal/handlers/admin/client"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/middleware"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/processor"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/services"
	clientsvc "github.com/ZerkerEOD/krakenhashes/backend/internal/services/client"
	retentionsvc "github.com/ZerkerEOD/krakenhashes/backend/internal/services/retention"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/fsutil"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"github.com/lib/pq"
)

// SetupHashlistRoutes configures minimal hashlist routes
// The comprehensive hashlist routes are configured in registerHashlistRoutes
func SetupHashlistRoutes(jwtRouter *mux.Router) {
	debug.Info("Skipping SetupHashlistRoutes - using registerHashlistRoutes instead")
}

// hashlistHandler handles HTTP requests for hashlist-related operations
type hashlistHandler struct {
	db                         *db.DB
	hashlistRepo               *repository.HashListRepository
	hashTypeRepo               *repository.HashTypeRepository
	clientRepo                 *repository.ClientRepository
	hashRepo                   *repository.HashRepository
	fileRepo                   *repository.FileRepository
	clientSettingsRepo         *repository.ClientSettingsRepository
	systemSettingsRepo         *repository.SystemSettingsRepository
	invalidHashRepo            *repository.InvalidHashRepository
	deletionProgressService    *services.DeletionProgressService
	processingProgressService  *services.ProcessingProgressService
	associationWordlistManager *services.AssociationWordlistManager
	clientWordlistManager      *services.ClientWordlistManager
	clientPotfileService       *services.ClientPotfileService
	potfileService             *services.PotfileService
	validationService          *services.HashlistValidationService
	dataDir                    string // Base directory for storing hashlist files
	cfg                        *config.Config
	agentService               *services.AgentService
	processor                  *processor.HashlistDBProcessor
	// Job-related dependencies
	jobsHandler interface {
		GetAvailablePresetJobs(w http.ResponseWriter, r *http.Request)
		CreateJobFromHashlist(w http.ResponseWriter, r *http.Request)
		JobExecutionService() *services.JobExecutionService
	}
	teamService    *services.TeamService
	clientTeamRepo *repository.ClientTeamRepository
}

// registerHashlistRoutes configures all hashlist, hash type, client, and hash search routes
func registerHashlistRoutes(r *mux.Router, sqlDB *sql.DB, cfg *config.Config, agentService *services.AgentService, clientPotfileService *services.ClientPotfileService, potfileService *services.PotfileService, jobsHandler interface {
	GetAvailablePresetJobs(w http.ResponseWriter, r *http.Request)
	CreateJobFromHashlist(w http.ResponseWriter, r *http.Request)
	JobExecutionService() *services.JobExecutionService
}, teamService *services.TeamService) {
	debug.Info("Registering hashlist, hash type, client, and hash search routes")

	// Create DB wrapper for repositories
	database := &db.DB{DB: sqlDB}

	// Create repositories
	hashlistRepo := repository.NewHashListRepository(database)
	hashTypeRepo := repository.NewHashTypeRepository(database)
	clientRepo := repository.NewClientRepository(database)
	hashRepo := repository.NewHashRepository(database)
	fileRepo := repository.NewFileRepository(database, cfg.HashUploadDir)
	clientSettingsRepo := repository.NewClientSettingsRepository(database)
	systemSettingsRepo := repository.NewSystemSettingsRepository(database)

	// Define the storage directory for hashlists
	hashlistDataDir := filepath.Join(cfg.DataDir, "hashlists")

	// Ensure storage directory exists
	if err := os.MkdirAll(hashlistDataDir, 0755); err != nil {
		debug.Error("Failed to create hashlist storage directory %s: %v", hashlistDataDir, err)
		// Depending on requirements, might want to panic or handle differently
	}

	// Create deletion progress service for async deletions
	deletionProgressSvc := services.NewDeletionProgressService(hashlistRepo)

	// Create processing progress service for tracking upload progress
	processingProgressSvc := services.NewProcessingProgressService()

	// Create processor with progress service
	proc := processor.NewHashlistDBProcessor(hashlistRepo, hashTypeRepo, hashRepo, systemSettingsRepo, cfg, processingProgressSvc)

	// Wire the invalid-hash repo so the processor skips lines flagged at
	// upload time (GitHub issue #38). Repository constructed here so it can
	// also be wired into the handler below.
	invalidHashRepoEarly := repository.NewInvalidHashRepository(database)
	proc.SetInvalidHashRepo(invalidHashRepoEarly)

	// Wire the malformed-hashlist notifier so parse failures emit a
	// hashlist_malformed notification to the owner + admins.
	if jobExec := jobsHandler.JobExecutionService(); jobExec != nil {
		proc.SetMalformedNotifier(jobExec.DispatchHashlistMalformedNotification)
	}

	// Create association wordlist repository and manager
	assocWordlistRepo := repository.NewAssociationWordlistRepository(database)
	assocWordlistBasePath := filepath.Join(cfg.DataDir, "wordlists", "association")
	if err := os.MkdirAll(assocWordlistBasePath, 0755); err != nil {
		debug.Error("Failed to create association wordlist directory %s: %v", assocWordlistBasePath, err)
	}
	assocWordlistManager := services.NewAssociationWordlistManager(assocWordlistRepo, hashlistRepo, assocWordlistBasePath)

	// Create client wordlist repository and manager
	// Uses same base directory as client potfiles: wordlists/clients/{clientID}/
	clientWordlistRepo := repository.NewClientWordlistRepository(database)
	clientWordlistBasePath := filepath.Join(cfg.DataDir, "wordlists", "clients")
	if err := os.MkdirAll(clientWordlistBasePath, 0755); err != nil {
		debug.Error("Failed to create client wordlist directory %s: %v", clientWordlistBasePath, err)
	}
	clientWordlistManager := services.NewClientWordlistManager(clientWordlistRepo, clientRepo, clientWordlistBasePath)

	// Create client team repository for team-based access control
	clientTeamRepo := repository.NewClientTeamRepository(database)

	// Hash validator wiring (GitHub issue #38). Re-use the repo instance the
	// processor already received so both sides reference the same singleton.
	invalidHashRepo := invalidHashRepoEarly
	validationSvc := services.NewHashlistValidationService(hashlistRepo, invalidHashRepo, hashTypeRepo)

	// Create handler
	h := &hashlistHandler{
		db:                         database,
		hashlistRepo:               hashlistRepo,
		hashTypeRepo:               hashTypeRepo,
		clientRepo:                 clientRepo,
		clientSettingsRepo:         clientSettingsRepo,
		systemSettingsRepo:         systemSettingsRepo,
		hashRepo:                   hashRepo,
		fileRepo:                   fileRepo,
		invalidHashRepo:            invalidHashRepo,
		deletionProgressService:    deletionProgressSvc,
		processingProgressService:  processingProgressSvc,
		associationWordlistManager: assocWordlistManager,
		clientWordlistManager:      clientWordlistManager,
		clientPotfileService:       clientPotfileService,
		potfileService:             potfileService,
		validationService:          validationSvc,
		dataDir:                    hashlistDataDir,
		cfg:                        cfg,
		agentService:               agentService,
		processor:                  proc,
		jobsHandler:                jobsHandler,
		teamService:                teamService,
		clientTeamRepo:             clientTeamRepo,
	}

	// === User Routes (Authenticated via JWT) ===
	// Use the provided router 'r' directly. It should already have the /api prefix
	// and the RequireAuth middleware applied from where it was called.
	// userRouter := r.PathPrefix("/api").Subrouter() // REMOVE: Don't create a new /api subrouter
	// userRouter.Use(middleware.RequireAuth(database)) // REMOVE: Middleware already applied

	// 2.1. Hashlist Management API
	hashlistRouter := r.PathPrefix("/hashlists").Subrouter() // Use 'r' directly
	hashlistRouter.HandleFunc("", h.handleUploadHashlist).Methods(http.MethodPost, http.MethodOptions)
	hashlistRouter.HandleFunc("", h.handleListHashlists).Methods(http.MethodGet, http.MethodOptions)
	hashlistRouter.HandleFunc("/detect-linked", h.handleDetectLinkedHashes).Methods(http.MethodPost, http.MethodOptions)
	hashlistRouter.HandleFunc("/{id}", h.handleGetHashlist).Methods(http.MethodGet, http.MethodOptions)
	hashlistRouter.HandleFunc("/{id}", h.handleDeleteHashlist).Methods(http.MethodDelete, http.MethodOptions)
	hashlistRouter.HandleFunc("/{id}/deletion-progress", h.handleGetDeletionProgress).Methods(http.MethodGet, http.MethodOptions)
	hashlistRouter.HandleFunc("/{id}/processing-progress", h.handleGetProcessingProgress).Methods(http.MethodGet, http.MethodOptions)
	hashlistRouter.HandleFunc("/{id}/download", h.handleDownloadHashlist).Methods(http.MethodGet, http.MethodOptions)
	hashlistRouter.HandleFunc("/{id}/hashes", h.handleGetHashlistHashes).Methods(http.MethodGet, http.MethodOptions)
	hashlistRouter.HandleFunc("/{id}/available-jobs", h.handleGetAvailableJobs).Methods(http.MethodGet, http.MethodOptions)
	hashlistRouter.HandleFunc("/{id}/create-job", h.handleCreateJob).Methods(http.MethodPost, http.MethodOptions)
	hashlistRouter.HandleFunc("/{id}/client", h.handleUpdateHashlistClient).Methods(http.MethodPatch, http.MethodOptions)
	hashlistRouter.HandleFunc("/{id}/archive", h.handleArchiveHashlist).Methods(http.MethodPost, http.MethodOptions)
	hashlistRouter.HandleFunc("/{id}/unarchive", h.handleUnarchiveHashlist).Methods(http.MethodPost, http.MethodOptions)

	// Hash validator workflow endpoints (GitHub issue #38)
	hashlistRouter.HandleFunc("/{id}/confirm", h.handleConfirmValidation).Methods(http.MethodPost, http.MethodOptions)
	hashlistRouter.HandleFunc("/{id}/revalidate", h.handleRevalidate).Methods(http.MethodPut, http.MethodOptions)
	hashlistRouter.HandleFunc("/{id}/hash-type", h.handleChangeHashlistHashType).Methods(http.MethodPatch, http.MethodOptions)
	hashlistRouter.HandleFunc("/{id}/invalid-hashes", h.handleListInvalidHashes).Methods(http.MethodGet, http.MethodOptions)

	// Association wordlist routes (for association attacks -a 9)
	hashlistRouter.HandleFunc("/{id}/association-wordlists", h.handleListAssociationWordlists).Methods(http.MethodGet, http.MethodOptions)
	hashlistRouter.HandleFunc("/{id}/association-wordlists", h.handleUploadAssociationWordlist).Methods(http.MethodPost, http.MethodOptions)

	// Association wordlist by wordlist ID (not hashlist ID)
	assocWordlistRouter := r.PathPrefix("/association-wordlists").Subrouter()
	assocWordlistRouter.HandleFunc("/{wordlist_id}/download", h.handleDownloadAssociationWordlist).Methods(http.MethodGet, http.MethodOptions)
	assocWordlistRouter.HandleFunc("/{wordlist_id}", h.handleGetAssociationWordlist).Methods(http.MethodGet, http.MethodOptions)
	assocWordlistRouter.HandleFunc("/{wordlist_id}", h.handleDeleteAssociationWordlist).Methods(http.MethodDelete, http.MethodOptions)

	// Client wordlist routes (visible across all hashlists for the same client)
	clientWordlistRouter := r.PathPrefix("/clients").Subrouter()
	clientWordlistRouter.HandleFunc("/{client_id}/wordlists/{wordlist_id}/download", h.handleDownloadClientWordlist).Methods(http.MethodGet, http.MethodOptions)
	clientWordlistRouter.HandleFunc("/{client_id}/wordlists", h.handleListClientWordlists).Methods(http.MethodGet, http.MethodOptions)
	clientWordlistRouter.HandleFunc("/{client_id}/wordlists", h.handleUploadClientWordlist).Methods(http.MethodPost, http.MethodOptions)
	clientWordlistRouter.HandleFunc("/{client_id}/wordlists/{wordlist_id}", h.handleGetClientWordlist).Methods(http.MethodGet, http.MethodOptions)
	clientWordlistRouter.HandleFunc("/{client_id}/wordlists/{wordlist_id}", h.handleDeleteClientWordlist).Methods(http.MethodDelete, http.MethodOptions)

	// Client potfile routes (auto-generated potfile containing cracked passwords)
	clientWordlistRouter.HandleFunc("/{client_id}/potfile/download", h.handleDownloadClientPotfile).Methods(http.MethodGet, http.MethodOptions)
	clientWordlistRouter.HandleFunc("/{client_id}/potfile", h.handleGetClientPotfile).Methods(http.MethodGet, http.MethodOptions)

	// Association wordlists aggregated by client (across all client's hashlists)
	clientWordlistRouter.HandleFunc("/{client_id}/association-wordlists", h.handleListAssociationWordlistsByClient).Methods(http.MethodGet, http.MethodOptions)

	// 2.2. Hash Types API
	hashTypeRouter := r.PathPrefix("/hashtypes").Subrouter() // Use 'r' directly
	hashTypeRouter.HandleFunc("", h.handleListHashTypes).Methods(http.MethodGet, http.MethodOptions)
	hashTypeRouter.HandleFunc("", h.handleCreateHashType).Methods(http.MethodPost, http.MethodOptions)
	hashTypeRouter.HandleFunc("/{id}", h.handleUpdateHashType).Methods(http.MethodPut, http.MethodOptions)
	hashTypeRouter.HandleFunc("/{id}", h.handleDeleteHashType).Methods(http.MethodDelete, http.MethodOptions)

	// 2.3. Clients API - Using admin handler for all authenticated users
	// Create the admin client handler with full functionality (including cracked counts)
	clientRepoForHandler := repository.NewClientRepository(database)
	clientSettingsRepoForHandler := repository.NewClientSettingsRepository(database)
	analyticsRepoForHandler := repository.NewAnalyticsRepository(database)
	retentionService := retentionsvc.NewRetentionService(database, hashlistRepo, hashRepo, clientRepoForHandler, clientSettingsRepoForHandler, analyticsRepoForHandler)
	clientService := clientsvc.NewClientService(clientRepoForHandler, hashlistRepo, clientSettingsRepoForHandler, retentionService)
	clientTeamRepoForHandler := repository.NewClientTeamRepository(database)
	clientHandler := adminclient.NewClientHandler(clientRepoForHandler, clientService, teamService, clientTeamRepoForHandler)

	// Register client routes for all authenticated users
	clientRouter := r.PathPrefix("/clients").Subrouter() // Use 'r' directly
	clientRouter.HandleFunc("", clientHandler.ListClients).Methods(http.MethodGet)
	clientRouter.HandleFunc("/search", h.handleSearchClients).Methods(http.MethodGet) // Keep the search handler from hashlist
	clientRouter.HandleFunc("/bulk-assign-team", clientHandler.BulkAssignTeam).Methods(http.MethodPost)
	clientRouter.HandleFunc("", clientHandler.CreateClient).Methods(http.MethodPost)
	clientRouter.HandleFunc("/{id:[0-9a-fA-F-]+}", clientHandler.GetClient).Methods(http.MethodGet)
	clientRouter.HandleFunc("/{id:[0-9a-fA-F-]+}/overview", clientHandler.GetClientOverview).Methods(http.MethodGet)
	clientRouter.HandleFunc("/{id:[0-9a-fA-F-]+}", clientHandler.UpdateClient).Methods(http.MethodPut)
	clientRouter.HandleFunc("/{id:[0-9a-fA-F-]+}", clientHandler.DeleteClient).Methods(http.MethodDelete)

	// 2.4. Hash Search API
	hashSearchRouter := r.PathPrefix("/hashes").Subrouter() // Use 'r' directly
	hashSearchRouter.HandleFunc("/search", h.handleSearchHashes).Methods(http.MethodPost)

	// 2.5. User-specific routes
	userRouter := r.PathPrefix("/user").Subrouter() // Use 'r' directly
	userRouter.HandleFunc("/hashlists", h.handleListUserHashlists).Methods(http.MethodGet, http.MethodOptions)

	// Agent routes are handled in filesync.go with proper API key authentication

	debug.Info("Registered hashlist, hash type, client, and hash search routes under JWT router")
}

// --- Handler Implementations ---

// 2.1. Hashlist Management Handlers

// handleDetectLinkedHashes analyzes an uploaded file to detect if it contains both LM and NTLM hashes
func (h *hashlistHandler) handleDetectLinkedHashes(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, err := getUserIDFromContext(ctx)
	if err != nil {
		jsonError(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	// Limit request body size (10GB for the whole request)
	r.Body = http.MaxBytesReader(w, r.Body, 10<<30)

	if err := r.ParseMultipartForm(32 << 20); err != nil { // 32MB max memory
		debug.Error("Failed to parse multipart form for linked hash detection: %v", err)
		jsonError(w, "Invalid form data", http.StatusBadRequest)
		return
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		debug.Error("Failed to retrieve file from form: %v", err)
		jsonError(w, "File is required", http.StatusBadRequest)
		return
	}
	defer file.Close()

	// Scan the entire file to detect both LM and NTLM hashes
	detection := &models.LinkedHashlistDetection{
		HasBothTypes: false,
		LMCount:      0,
		NTLMCount:    0,
		BlankLMCount: 0,
		TotalLines:   0,
	}

	const blankLMHash = "aad3b435b51404eeaad3b435b51404ee"
	scanner := bufio.NewScanner(file)
	lineNum := 0

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		lineNum++
		detection.TotalLines++

		if line == "" {
			continue
		}

		// Save first non-empty line as sample
		if detection.SampleLine == "" {
			detection.SampleLine = line
		}

		// Check for pwdump format: [DOMAIN\]username:rid:LMHASH:NTHASH:::
		parts := strings.Split(line, ":")
		if len(parts) >= 4 {
			lmHash := strings.ToLower(strings.TrimSpace(parts[2]))
			ntHash := strings.ToLower(strings.TrimSpace(parts[3]))

			// Check if LM hash is valid
			if len(lmHash) == 32 && isHexString(lmHash) {
				if lmHash == blankLMHash {
					detection.BlankLMCount++
				} else {
					detection.LMCount++
				}
			}

			// Check if NTLM hash is valid
			if len(ntHash) == 32 && isHexString(ntHash) {
				detection.NTLMCount++
			}

			if detection.DetectedFormat == "" && len(parts) >= 4 {
				detection.DetectedFormat = "pwdump"
			}
		}
	}

	if err := scanner.Err(); err != nil {
		debug.Error("Error reading file for detection: %v", err)
		jsonError(w, "Error reading file", http.StatusInternalServerError)
		return
	}

	// Determine if both types are present
	detection.HasBothTypes = detection.LMCount > 0 && detection.NTLMCount > 0

	debug.Info("Linked hash detection complete: LM=%d, NTLM=%d, Blank=%d, Total=%d",
		detection.LMCount, detection.NTLMCount, detection.BlankLMCount, detection.TotalLines)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(detection)
}

func (h *hashlistHandler) handleUploadHashlist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, err := getUserIDFromContext(ctx)
	if err != nil {
		jsonError(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	// Limit request body size (10GB for the whole request)
	r.Body = http.MaxBytesReader(w, r.Body, 10<<30)

	if err := r.ParseMultipartForm(32 << 20); err != nil { // 32MB max memory
		if err == http.ErrNotMultipart {
			jsonError(w, "Request content type is not multipart/form-data", http.StatusBadRequest)
		} else if err.Error() == "http: request body too large" {
			jsonError(w, "Request body too large", http.StatusRequestEntityTooLarge)
		} else {
			debug.Error("Error parsing multipart form: %v", err)
			jsonError(w, "Error processing upload form", http.StatusBadRequest)
		}
		return
	}

	// Parse form values
	name := r.FormValue("name")
	hashTypeIDStr := r.FormValue("hash_type_id")
	clientName := r.FormValue("client_name") // Expect client_name
	excludeStr := r.FormValue("exclude_from_potfile")
	excludeClientStr := r.FormValue("exclude_from_client_potfile")
	createLinkedStr := r.FormValue("create_linked") // Support linked LM/NTLM hashlists
	teamIDStr := r.FormValue("team_id")             // Optional: explicit team for client assignment
	// Optional client creation overrides (used when "Create New Client" is selected)
	clientDescriptionStr := r.FormValue("client_description")
	clientContactInfoStr := r.FormValue("client_contact_info")
	clientRetentionStr := r.FormValue("client_data_retention_months")
	clientExcludePotfileStr := r.FormValue("client_exclude_from_potfile")
	clientExcludeClientPotfileStr := r.FormValue("client_exclude_from_client_potfile")
	debug.Info("Received hashlist upload: name='%s', hashTypeID='%s', clientName='%s', excludeFromPotfile='%s', excludeFromClientPotfile='%s', createLinked='%s', teamID='%s'", name, hashTypeIDStr, clientName, excludeStr, excludeClientStr, createLinkedStr, teamIDStr)

	// Validate and resolve explicit team_id if provided
	var explicitTeamID *uuid.UUID
	if teamIDStr != "" {
		parsed, parseErr := uuid.Parse(teamIDStr)
		if parseErr != nil {
			jsonError(w, "Invalid team_id format", http.StatusBadRequest)
			return
		}
		// Validate user is a member of this team (admins can bypass)
		if !middleware.IsAdminFromContext(ctx) {
			userTeamIDs := middleware.GetUserTeamIDsFromContext(ctx)
			isMember := false
			for _, tid := range userTeamIDs {
				if tid == parsed {
					isMember = true
					break
				}
			}
			if !isMember {
				jsonError(w, "You are not a member of the specified team", http.StatusForbidden)
				return
			}
		}
		explicitTeamID = &parsed
	}

	// --- Parse and validate hash type ID ---
	hashTypeID, err := strconv.Atoi(hashTypeIDStr)
	if err != nil {
		jsonError(w, "Invalid hash_type_id format", http.StatusBadRequest)
		return
	}
	// Re-verify hash type exists and is enabled (important!)
	hashType, err := h.hashTypeRepo.GetByID(ctx, hashTypeID)
	if err != nil || hashType == nil || !hashType.IsEnabled {
		debug.Error("Invalid or disabled hash type ID %d provided during upload: %v", hashTypeID, err)
		jsonError(w, fmt.Sprintf("Invalid or disabled hash type ID: %d", hashTypeID), http.StatusBadRequest)
		return
	}

	// --- Check if client is required ---
	trimmedClientName := strings.TrimSpace(clientName)
	requireClientSetting, err := h.systemSettingsRepo.GetSetting(ctx, "require_client_for_hashlist")
	if err == nil && requireClientSetting != nil && requireClientSetting.Value != nil {
		requireClient := *requireClientSetting.Value == "true"
		if requireClient && trimmedClientName == "" {
			debug.Warning("Client is required but not provided for hashlist upload")
			jsonError(w, "Client is required when uploading hashlists", http.StatusBadRequest)
			return
		}
	}

	// --- Lookup or Create Client by Name ---
	var clientID uuid.UUID = uuid.Nil // Default to Nil (no client)

	if trimmedClientName != "" {
		debug.Info("Processing client name from upload: '%s'", trimmedClientName)
		client, err := h.clientRepo.GetByName(ctx, trimmedClientName)

		// Corrected Error Handling:
		if err != nil {
			debug.Error("Error during client lookup for '%s': %v", trimmedClientName, err)
			jsonError(w, "Failed to lookup client", http.StatusInternalServerError)
			return
		}

		// If err is nil, check if client was found or not
		if client == nil {
			// *** Client Not Found - Proceed with Creation ***
			debug.Info("Client '%s' not found, creating new client.", trimmedClientName)

			if len(trimmedClientName) > 255 {
				jsonError(w, "Client name exceeds 255 character limit", http.StatusBadRequest)
				return
			}

			// Determine retention: use override from form if provided, otherwise fetch default
			var retentionMonths *int
			if clientRetentionStr != "" {
				if val, convErr := strconv.Atoi(clientRetentionStr); convErr == nil && val >= 0 {
					retentionMonths = &val
					debug.Info("Using client retention override of %d months for new client '%s'", val, trimmedClientName)
				} else if convErr != nil {
					debug.Warning("Invalid client_data_retention_months value '%s': %v. Falling back to system default.", clientRetentionStr, convErr)
				}
			}
			if retentionMonths == nil {
				// Fetch default retention setting
				debug.Info("Fetching default retention setting...")
				defaultRetentionSetting, settingErr := h.clientSettingsRepo.GetSetting(ctx, "default_data_retention_months")
				if settingErr != nil {
					debug.Error("Failed to get default retention setting during client creation: %v. Client will have NULL retention.", settingErr)
				} else if defaultRetentionSetting.Value != nil {
					val, convErr := strconv.Atoi(*defaultRetentionSetting.Value)
					if convErr != nil {
						debug.Error("Failed to convert default retention setting '%s' to int: %v. Client will have NULL retention.", *defaultRetentionSetting.Value, convErr)
					} else {
						retentionMonths = &val
						debug.Info("Applying default retention of %d months to new client '%s'", val, trimmedClientName)
					}
				}
			}

			// Parse optional client field overrides
			var clientDescription *string
			if clientDescriptionStr != "" {
				clientDescription = &clientDescriptionStr
			}
			var clientContactInfo *string
			if clientContactInfoStr != "" {
				clientContactInfo = &clientContactInfoStr
			}
			clientExcludePotfile := clientExcludePotfileStr == "true"
			clientExcludeClientPotfile := clientExcludeClientPotfileStr == "true"

			// Construct the new client model
			newClient := &models.Client{
				ID:                       uuid.New(),
				Name:                     trimmedClientName,
				Description:              clientDescription,
				ContactInfo:              clientContactInfo,
				DataRetentionMonths:      retentionMonths,
				ExcludeFromPotfile:       clientExcludePotfile,
				ExcludeFromClientPotfile: clientExcludeClientPotfile,
				CreatedAt:                time.Now(),
				UpdatedAt:                time.Now(),
			}

			// Log before calling Create
			if retentionMonths == nil {
				debug.Warning("[Pre-Create] Attempting to create client with ID %s with NULL DataRetentionMonths.", newClient.ID)
			} else {
				debug.Info("[Pre-Create] Attempting to create client with ID %s with DataRetentionMonths = %d.", newClient.ID, *retentionMonths)
			}

			// Create the client
			createErr := h.clientRepo.Create(ctx, newClient) // Use createErr
			if createErr != nil {
				if repoErr, ok := createErr.(*pq.Error); ok && repoErr.Code == "23505" { // Check createErr
					debug.Warning("Race condition during client creation, re-fetching...")
					// Re-fetch necessary if race condition possible
					client, err = h.clientRepo.GetByName(ctx, trimmedClientName) // Re-assign client and err
					if err != nil || client == nil {
						debug.Error("Failed to re-fetch client after creation conflict: %v", err)
						jsonError(w, "Failed to create or find client after conflict", http.StatusInternalServerError)
						return
					}
					clientID = client.ID
					debug.Info("Successfully re-fetched client after conflict, ID: %s", clientID)
				} else {
					debug.Error("Error creating new client: %v", createErr) // Use createErr
					jsonError(w, "Failed to create client", http.StatusInternalServerError)
					return
				}
			} else {
				// Creation successful
				clientID = newClient.ID
				debug.Info("Successfully created new client '%s' with ID %s", trimmedClientName, clientID)

				// Auto-assign new client to team when teams are enabled
				if middleware.IsTeamsEnabledFromContext(ctx) {
					var assignTeamID uuid.UUID
					if explicitTeamID != nil {
						// Use explicitly selected team from upload form
						assignTeamID = *explicitTeamID
					} else {
						// Fall back to user's first team
						teamIDs := middleware.GetUserTeamIDsFromContext(ctx)
						if len(teamIDs) > 0 {
							assignTeamID = teamIDs[0]
						}
					}
					if assignTeamID != uuid.Nil {
						if assignErr := h.clientTeamRepo.AssignClientToTeam(ctx, clientID, assignTeamID, &userID); assignErr != nil {
							debug.Error("Failed to auto-assign new client %s to team %s: %v", clientID, assignTeamID, assignErr)
						} else {
							debug.Info("Auto-assigned new client %s to team %s", clientID, assignTeamID)
						}
					}
				}
			}
		} else {
			// *** Client Found - Use Existing ID ***
			clientID = client.ID
			debug.Info("Found existing client '%s' with ID %s", trimmedClientName, clientID)
		}
	}

	// Verify client access when teams enabled (server-side defense)
	if clientID != uuid.Nil && middleware.IsTeamsEnabledFromContext(ctx) && !middleware.IsAdminFromContext(ctx) {
		canAccess, accessErr := h.teamService.CanUserAccessClient(ctx, userID, clientID, false)
		if accessErr != nil {
			debug.Error("Error checking client access for user %s, client %s: %v", userID, clientID, accessErr)
			jsonError(w, "Failed to verify client access", http.StatusInternalServerError)
			return
		}
		if !canAccess {
			debug.Warning("User %s attempted to upload hashlist to inaccessible client %s", userID, clientID)
			jsonError(w, "You do not have access to this client", http.StatusForbidden)
			return
		}
	}

	// --- Get the file ---
	file, header, err := r.FormFile("hashlist_file")
	if err != nil {
		if err == http.ErrMissingFile {
			jsonError(w, "hashlist_file is required", http.StatusBadRequest)
		} else {
			debug.Error("Error getting file from request: %v", err)
			jsonError(w, "Error processing uploaded file", http.StatusInternalServerError)
		}
		return
	}
	defer file.Close()

	// --- Parse exclude_from_potfile boolean ---
	excludeFromPotfile := false
	if excludeStr != "" {
		excludeFromPotfile, err = strconv.ParseBool(excludeStr)
		if err != nil {
			debug.Error("Failed to parse exclude_from_potfile '%s': %v, defaulting to false", excludeStr, err)
			excludeFromPotfile = false
		}
	}
	debug.Info("Parsed exclude_from_potfile as: %v", excludeFromPotfile)

	// --- Parse exclude_from_client_potfile boolean ---
	excludeFromClientPotfile := false
	if excludeClientStr != "" {
		excludeFromClientPotfile, err = strconv.ParseBool(excludeClientStr)
		if err != nil {
			debug.Error("Failed to parse exclude_from_client_potfile '%s': %v, defaulting to false", excludeClientStr, err)
			excludeFromClientPotfile = false
		}
	}
	debug.Info("Parsed exclude_from_client_potfile as: %v", excludeFromClientPotfile)

	// --- Parse create_linked boolean ---
	createLinked := false
	if createLinkedStr != "" {
		createLinked, err = strconv.ParseBool(createLinkedStr)
		if err != nil {
			debug.Error("Failed to parse create_linked '%s': %v, defaulting to false", createLinkedStr, err)
			createLinked = false
		}
	}

	// --- Check if linked hashlist creation is requested and valid ---
	if createLinked && (hashTypeID == 1000 || hashTypeID == 3000) {
		debug.Info("Linked hashlist creation requested for hash type %d", hashTypeID)
		h.handleLinkedHashlistUpload(w, r, ctx, userID, clientID, name, excludeFromPotfile, excludeFromClientPotfile, file, header)
		return
	}

	// --- Create database entry ---
	now := time.Now()
	hashlist := &models.HashList{
		Name:                     name,
		UserID:                   userID,
		ClientID:                 clientID, // Will be zero UUID if not provided
		HashTypeID:               hashTypeID,
		Status:                   models.HashListStatusUploading,
		ExcludeFromPotfile:       excludeFromPotfile,
		ExcludeFromClientPotfile: excludeFromClientPotfile,
		CreatedAt:                now,
		UpdatedAt:                now,
	}

	err = h.hashlistRepo.Create(ctx, hashlist)
	if err != nil {
		debug.Error("Error creating hashlist DB entry: %v", err)
		jsonError(w, "Failed to create hashlist record", http.StatusInternalServerError)
		return
	}

	// Ensure hashlist.ID is populated before using it
	if hashlist.ID == 0 {
		debug.Error("Hashlist ID is 0 after creation for name %s", name)
		jsonError(w, "Failed to retrieve generated hashlist ID", http.StatusInternalServerError)
		return
	}

	// --- Save the file ---
	// Create a unique-ish filename
	filename := fmt.Sprintf("%d_%s%s", // Use %d for int64 hashlist.ID
		hashlist.ID,
		SanitizeFilenameSimple(strings.ReplaceAll(strings.ToLower(name), " ", "_")),
		filepath.Ext(header.Filename),
	)
	hashlistPath, err := fsutil.JoinUnderBase(h.dataDir, filename)
	if err != nil {
		debug.Error("Rejected hashlist filename %q: %v", filename, err)
		jsonError(w, "Invalid hashlist filename", http.StatusBadRequest)
		return
	}

	// Create the destination file
	dst, err := os.Create(hashlistPath)
	if err != nil {
		debug.Error("Failed to create hashlist file %s: %v", hashlistPath, err)
		h.updateHashlistStatus(ctx, hashlist.ID, models.HashListStatusError, "Failed to save uploaded file")
		jsonError(w, "Failed to save uploaded file", http.StatusInternalServerError)
		return
	}
	defer dst.Close()

	// Copy the uploaded file data
	_, err = io.Copy(dst, file)
	if err != nil {
		debug.Error("Failed to copy uploaded file to %s: %v", hashlistPath, err)
		h.updateHashlistStatus(ctx, hashlist.ID, models.HashListStatusError, "Failed to copy uploaded file data")
		jsonError(w, "Failed to copy uploaded file data", http.StatusInternalServerError)
		return
	}
	// Force-close so subsequent reads see all written bytes.
	dst.Close()

	// --- Upload-time hash validation (GitHub issue #38) ---
	force := parseBoolForm(r.FormValue("force"))
	outcome, err := h.validationService.ValidateUpload(ctx, hashlist.ID, hashlistPath, hashTypeID)
	if err != nil {
		debug.Error("Hash validation failed for hashlist %d: %v", hashlist.ID, err)
		h.updateHashlistStatus(ctx, hashlist.ID, models.HashListStatusError, "Hash validation failed")
		os.Remove(hashlistPath)
		jsonError(w, "Failed to validate hashlist contents", http.StatusInternalServerError)
		return
	}

	// If invalid lines were found and the user hasn't pre-approved, pause for
	// confirmation. The hashlist stays at 'awaiting_validation_decision' until
	// the user POSTs /hashlists/{id}/confirm with action=proceed|cancel.
	if outcome.HasValidator && outcome.InvalidCount > 0 && !force {
		if err := h.hashlistRepo.UpdateStatus(ctx, hashlist.ID, models.HashListStatusAwaitingValidationDecision, ""); err != nil {
			debug.Error("Failed to mark hashlist %d as awaiting_validation_decision: %v", hashlist.ID, err)
			os.Remove(hashlistPath)
			jsonError(w, "Failed to finalize hashlist upload", http.StatusInternalServerError)
			return
		}
		hashlist.Status = models.HashListStatusAwaitingValidationDecision
		hashlist.InvalidCount = outcome.InvalidCount
		hashlist.TotalInputLines = outcome.TotalInputLines

		// Mirror the hashlist's standard JSON shape and tack the validation
		// summary on as sibling fields so existing clients can still read
		// `response.id` / `response.status` etc.
		body, err := flattenHashlistResponse(hashlist, map[string]interface{}{
			"validation_status": "awaiting_decision",
			"total_input_lines": outcome.TotalInputLines,
			"valid_count":       outcome.ValidCount,
			"invalid_count":     outcome.InvalidCount,
			"truncated":         outcome.Truncated,
			"sample_invalid":    outcome.InvalidSample,
			"message":           "Validation found malformed hashes. POST /hashlists/{id}/confirm with action=\"proceed\" to keep the valid hashes, or action=\"cancel\" to delete the upload.",
		})
		if err != nil {
			debug.Error("Failed to encode validation response: %v", err)
			jsonError(w, "Failed to encode response", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
		return
	}

	// A forced upload (force=true) bypassed the pause above even though the
	// validator flagged lines. Honor that as "import everything": clear the
	// invalid_hashes skip-set so the processor imports all input lines rather
	// than silently dropping the flagged ones. Mirrors the import_invalid branch
	// of handleConfirmValidation (GitHub issue #145).
	if force && outcome.HasValidator && outcome.InvalidCount > 0 {
		if err := h.invalidHashRepo.DeleteByHashlist(ctx, hashlist.ID); err != nil {
			debug.Warning("Forced upload: failed to clear invalid_hashes for hashlist %d: %v", hashlist.ID, err)
		}
	}

	// --- Update database status and trigger processing ---
	hashlist.Status = models.HashListStatusProcessing // Ready for background processing
	hashlist.UpdatedAt = time.Now()

	err = h.hashlistRepo.UpdateStatus(ctx, hashlist.ID, hashlist.Status, "")
	if err != nil {
		debug.Error("Failed to update hashlist status for %d: %v", hashlist.ID, err)
		// Attempt cleanup of the uploaded file
		os.Remove(hashlistPath)
		jsonError(w, "Failed to finalize hashlist upload", http.StatusInternalServerError)
		return
	}

	// --- Start background processing ---
	go h.processor.SubmitHashlistForProcessing(hashlist.ID, hashlistPath)
	debug.Info("Hashlist %d uploaded successfully, path: %s. Background processing triggered.", hashlist.ID, hashlistPath)

	// Return the initial hashlist record alongside a non-blocking notice when
	// the hash type had no validator coverage. Body matches the historical
	// shape (top-level hashlist fields) plus an optional validation_notice.
	if !outcome.HasValidator {
		body, encErr := flattenHashlistResponse(hashlist, map[string]interface{}{
			"validation_notice": outcome.Notice,
		})
		if encErr != nil {
			debug.Error("Failed to encode upload response with notice: %v", encErr)
			jsonError(w, "Failed to encode response", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write(body)
		return
	}
	jsonResponse(w, http.StatusAccepted, hashlist)
}

// parseBoolForm interprets a multipart form field as a boolean. Defaults to
// false if the field is missing or unparseable.
func parseBoolForm(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes", "on":
		return true
	default:
		return false
	}
}

// handleLinkedHashlistUpload creates two linked hashlists (LM and NTLM) from a single pwdump file
func (h *hashlistHandler) handleLinkedHashlistUpload(w http.ResponseWriter, r *http.Request, ctx context.Context,
	userID, clientID uuid.UUID, baseName string, excludeFromPotfile, excludeFromClientPotfile bool, file multipart.File, header *multipart.FileHeader) {

	debug.Info("Creating linked LM/NTLM hashlists for base name: %s", baseName)

	// Create two hashlist records: one for LM (3000), one for NTLM (1000)
	now := time.Now()

	lmHashlist := &models.HashList{
		Name:                     baseName + "-LM",
		UserID:                   userID,
		ClientID:                 clientID,
		HashTypeID:               3000, // LM
		Status:                   models.HashListStatusUploading,
		ExcludeFromPotfile:       excludeFromPotfile,
		ExcludeFromClientPotfile: excludeFromClientPotfile,
		CreatedAt:                now,
		UpdatedAt:                now,
	}

	ntlmHashlist := &models.HashList{
		Name:                     baseName + "-NTLM",
		UserID:                   userID,
		ClientID:                 clientID,
		HashTypeID:               1000, // NTLM
		Status:                   models.HashListStatusUploading,
		ExcludeFromPotfile:       excludeFromPotfile,
		ExcludeFromClientPotfile: excludeFromClientPotfile,
		CreatedAt:                now,
		UpdatedAt:                now,
	}

	// Create both hashlists in database
	err := h.hashlistRepo.Create(ctx, lmHashlist)
	if err != nil {
		debug.Error("Error creating LM hashlist DB entry: %v", err)
		jsonError(w, "Failed to create LM hashlist record", http.StatusInternalServerError)
		return
	}

	err = h.hashlistRepo.Create(ctx, ntlmHashlist)
	if err != nil {
		debug.Error("Error creating NTLM hashlist DB entry: %v", err)
		jsonError(w, "Failed to create NTLM hashlist record", http.StatusInternalServerError)
		return
	}

	debug.Info("Created hashlists: LM=%d, NTLM=%d", lmHashlist.ID, ntlmHashlist.ID)

	// Link the hashlists
	err = h.hashlistRepo.LinkHashlists(ctx, lmHashlist.ID, ntlmHashlist.ID, "lm_ntlm")
	if err != nil {
		debug.Error("Error linking hashlists %d and %d: %v", lmHashlist.ID, ntlmHashlist.ID, err)
		jsonError(w, "Failed to link hashlists", http.StatusInternalServerError)
		return
	}

	debug.Info("Linked hashlists %d and %d with link_type='lm_ntlm'", lmHashlist.ID, ntlmHashlist.ID)

	// Save the file (shared by both hashlists)
	filename := fmt.Sprintf("%d_%s%s",
		lmHashlist.ID,
		SanitizeFilenameSimple(strings.ReplaceAll(strings.ToLower(baseName), " ", "_")),
		filepath.Ext(header.Filename),
	)
	hashlistPath, err := fsutil.JoinUnderBase(h.dataDir, filename)
	if err != nil {
		debug.Error("Rejected hashlist filename %q: %v", filename, err)
		h.updateHashlistStatus(ctx, lmHashlist.ID, models.HashListStatusError, "Invalid hashlist filename")
		h.updateHashlistStatus(ctx, ntlmHashlist.ID, models.HashListStatusError, "Invalid hashlist filename")
		jsonError(w, "Invalid hashlist filename", http.StatusBadRequest)
		return
	}

	// Reset file position to beginning
	file.Seek(0, 0)

	dst, err := os.Create(hashlistPath)
	if err != nil {
		debug.Error("Failed to create hashlist file %s: %v", hashlistPath, err)
		h.updateHashlistStatus(ctx, lmHashlist.ID, models.HashListStatusError, "Failed to save uploaded file")
		h.updateHashlistStatus(ctx, ntlmHashlist.ID, models.HashListStatusError, "Failed to save uploaded file")
		jsonError(w, "Failed to save uploaded file", http.StatusInternalServerError)
		return
	}
	defer dst.Close()

	_, err = io.Copy(dst, file)
	if err != nil {
		debug.Error("Failed to copy uploaded file to %s: %v", hashlistPath, err)
		h.updateHashlistStatus(ctx, lmHashlist.ID, models.HashListStatusError, "Failed to copy uploaded file data")
		h.updateHashlistStatus(ctx, ntlmHashlist.ID, models.HashListStatusError, "Failed to copy uploaded file data")
		jsonError(w, "Failed to copy uploaded file data", http.StatusInternalServerError)
		return
	}

	// Update both hashlists to processing status
	err = h.hashlistRepo.UpdateStatus(ctx, lmHashlist.ID, models.HashListStatusProcessing, "")
	if err != nil {
		debug.Error("Failed to update LM hashlist status: %v", err)
		jsonError(w, "Failed to update LM hashlist status", http.StatusInternalServerError)
		return
	}

	err = h.hashlistRepo.UpdateStatus(ctx, ntlmHashlist.ID, models.HashListStatusProcessing, "")
	if err != nil {
		debug.Error("Failed to update NTLM hashlist status: %v", err)
		jsonError(w, "Failed to update NTLM hashlist status", http.StatusInternalServerError)
		return
	}

	// Start background processing for both hashlists
	go h.processor.SubmitHashlistForProcessing(lmHashlist.ID, hashlistPath)
	go h.processor.SubmitHashlistForProcessing(ntlmHashlist.ID, hashlistPath)

	debug.Info("Linked hashlists uploaded successfully. LM=%d, NTLM=%d, path=%s", lmHashlist.ID, ntlmHashlist.ID, hashlistPath)

	// Return both hashlists
	response := map[string]interface{}{
		"lm_hashlist":   lmHashlist,
		"ntlm_hashlist": ntlmHashlist,
		"linked":        true,
	}
	jsonResponse(w, http.StatusAccepted, response)
}

func (h *hashlistHandler) handleListHashlists(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Parse query parameters
	queryVals := r.URL.Query()

	// Pagination
	limitStr := queryVals.Get("limit")
	offsetStr := queryVals.Get("offset")
	limit, err := strconv.Atoi(limitStr)
	if err != nil || limit <= 0 {
		limit = 50 // Default limit
	}
	offset, err := strconv.Atoi(offsetStr)
	if err != nil || offset < 0 {
		offset = 0 // Default offset
	}

	// Filtering
	params := repository.ListHashlistsParams{
		Limit:  limit,
		Offset: offset,
	}

	if status := queryVals.Get("status"); status != "" {
		params.Status = &status
	}
	// The frontend sends the name search as `name_like`; accept the legacy
	// `name` param too so older callers keep working. Without this the search
	// box on /hashlists silently did nothing (the handler read `name`).
	if name := queryVals.Get("name_like"); name != "" {
		params.NameLike = &name
	} else if name := queryVals.Get("name"); name != "" {
		params.NameLike = &name
	}
	// Sorting is validated against an allowlist in the repository layer, so an
	// unknown sort_by simply falls back to the default ordering.
	if sortBy := queryVals.Get("sort_by"); sortBy != "" {
		params.SortBy = sortBy
	}
	if order := queryVals.Get("order"); order != "" {
		params.Order = order
	}
	if queryVals.Get("include_archived") == "true" {
		params.IncludeArchived = true
	}
	if clientIDStr := queryVals.Get("client_id"); clientIDStr != "" {
		clientID, err := uuid.Parse(clientIDStr)
		if err == nil {
			params.ClientID = &clientID
		} else {
			// Optionally return bad request if client_id format is invalid
			// jsonError(w, "Invalid client_id format", http.StatusBadRequest)
			// return
			debug.Warning("Invalid client_id format in query param: %s", clientIDStr)
		}
	}

	// Strict team boundaries when teams are enabled: only hashlists whose client
	// is in the caller's teams. ?team_id= narrows to one team (admin or member;
	// otherwise ignored). Admins see everything unless they pass ?scope=teams.
	// A nil TeamIDs with TeamsEnabled → ListWithTeamFilter returns empty (fail-closed).
	if middleware.IsTeamsEnabledFromContext(ctx) {
		isAdmin := middleware.IsAdminFromContext(ctx)
		var selected []uuid.UUID
		if param := queryVals.Get("team_id"); param != "" {
			if teamID, err := uuid.Parse(param); err == nil && (isAdmin || middleware.IsUserInTeamFromContext(ctx, teamID)) {
				selected = []uuid.UUID{teamID}
			}
		}
		switch {
		case selected != nil:
			params.TeamsEnabled = true
			params.TeamIDs = selected
		case !isAdmin || queryVals.Get("scope") == "teams":
			params.TeamsEnabled = true
			params.TeamIDs = middleware.GetUserTeamIDsFromContext(ctx)
		}
	}

	// Fetch data from repository using team-aware query
	hashlists, totalCount64, err := h.hashlistRepo.ListWithTeamFilter(ctx, params)
	totalCount := int(totalCount64)
	if err != nil {
		// Error already logged in repository
		jsonError(w, "Failed to retrieve hashlists", http.StatusInternalServerError)
		return
	}

	// Compute potfile removal eligibility for each hashlist
	// Eligibility requires: system potfile enabled AND client NOT opted out
	potfileEnabled := true        // default
	clientPotfilesEnabled := true // default

	if setting, err := h.systemSettingsRepo.GetSetting(ctx, "potfile_enabled"); err == nil && setting != nil && setting.Value != nil {
		potfileEnabled = *setting.Value == "true"
	}
	if setting, err := h.systemSettingsRepo.GetSetting(ctx, "client_potfiles_enabled"); err == nil && setting != nil && setting.Value != nil {
		clientPotfilesEnabled = *setting.Value == "true"
	}

	for i := range hashlists {
		hl := &hashlists[i]
		// Global potfile eligibility: system enabled AND client not opted out (exclude=false)
		if potfileEnabled && hl.ClientExcludeFromGlobalPotfile != nil && !*hl.ClientExcludeFromGlobalPotfile {
			hl.CanRemoveFromGlobalPotfile = true
		}
		// Client potfile eligibility: system enabled AND client not opted out (exclude=false)
		if clientPotfilesEnabled && hl.ClientExcludeFromClientPotfile != nil && !*hl.ClientExcludeFromClientPotfile {
			hl.CanRemoveFromClientPotfile = true
		}
	}

	// Log the data before sending the response
	debug.Info("[handleListHashlists] Retrieved %d hashlists (TotalCount: %d)", len(hashlists), totalCount)
	if len(hashlists) > 0 {
		debug.Debug("[handleListHashlists] First hashlist data to be sent: %+v", hashlists[0])
	} else {
		debug.Info("[handleListHashlists] No hashlists retrieved.")
	}

	// Prepare response with pagination metadata
	response := struct {
		Data       []models.HashList `json:"data"` // Ensure this matches frontend expectation
		TotalCount int               `json:"total_count"`
		Limit      int               `json:"limit"`
		Offset     int               `json:"offset"`
	}{
		Data:       hashlists,
		TotalCount: totalCount,
		Limit:      limit,
		Offset:     offset,
	}

	// Log the data just before sending the response for debugging
	debug.Debug("[handleListHashlists] Final response structure to be sent: %+v", response)
	if len(response.Data) > 0 {
		debug.Debug("[handleListHashlists] First hashlist in response data: ClientID=%s, ClientName=%v", response.Data[0].ClientID, response.Data[0].ClientName)
	}

	jsonResponse(w, http.StatusOK, response)
}

// handleListUserHashlists returns hashlists created by the authenticated user
func (h *hashlistHandler) handleListUserHashlists(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, err := getUserIDFromContext(ctx)
	if err != nil {
		jsonError(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	// Parse query parameters
	queryVals := r.URL.Query()

	// Pagination
	limitStr := queryVals.Get("limit")
	offsetStr := queryVals.Get("offset")
	limit, err := strconv.Atoi(limitStr)
	if err != nil || limit <= 0 {
		limit = 10 // Default limit for dashboard
	}
	offset, err := strconv.Atoi(offsetStr)
	if err != nil || offset < 0 {
		offset = 0 // Default offset
	}

	// Filtering
	params := repository.ListHashlistsParams{
		Limit:  limit,
		Offset: offset,
		UserID: &userID, // Filter by authenticated user
	}

	// Support additional filters
	if status := queryVals.Get("status"); status != "" {
		params.Status = &status
	}
	if name := queryVals.Get("name"); name != "" {
		params.NameLike = &name
	}
	if queryVals.Get("include_archived") == "true" {
		params.IncludeArchived = true
	}

	// Fetch data from repository
	hashlists, totalCount, err := h.hashlistRepo.List(ctx, params)
	if err != nil {
		debug.Error("Error fetching user hashlists for user %s: %v", userID, err)
		jsonError(w, "Failed to retrieve hashlists", http.StatusInternalServerError)
		return
	}

	// Prepare response with pagination metadata
	response := struct {
		Data       []models.HashList `json:"data"`
		TotalCount int               `json:"total_count"`
		Limit      int               `json:"limit"`
		Offset     int               `json:"offset"`
	}{
		Data:       hashlists,
		TotalCount: totalCount,
		Limit:      limit,
		Offset:     offset,
	}

	jsonResponse(w, http.StatusOK, response)
}

func (h *hashlistHandler) handleGetHashlist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := getInt64FromPath(r, "id")
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Team access check - return 404 to prevent enumeration
	if !h.requireHashlistAccess(w, ctx, id) {
		return
	}

	hashlist, err := h.hashlistRepo.GetByID(ctx, id)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonError(w, "Hashlist not found", http.StatusNotFound)
		} else {
			debug.Error("Error getting hashlist %d: %v", id, err)
			jsonError(w, "Failed to retrieve hashlist", http.StatusInternalServerError)
		}
		return
	}

	// Compute potfile removal eligibility
	// Eligibility requires: system potfile enabled AND client NOT opted out
	potfileEnabled := true        // default
	clientPotfilesEnabled := true // default

	if setting, err := h.systemSettingsRepo.GetSetting(ctx, "potfile_enabled"); err == nil && setting != nil && setting.Value != nil {
		potfileEnabled = *setting.Value == "true"
	}
	if setting, err := h.systemSettingsRepo.GetSetting(ctx, "client_potfiles_enabled"); err == nil && setting != nil && setting.Value != nil {
		clientPotfilesEnabled = *setting.Value == "true"
	}

	// Global potfile eligibility: system enabled AND client not opted out (exclude=false)
	if potfileEnabled && hashlist.ClientExcludeFromGlobalPotfile != nil && !*hashlist.ClientExcludeFromGlobalPotfile {
		hashlist.CanRemoveFromGlobalPotfile = true
	}
	// Client potfile eligibility: system enabled AND client not opted out (exclude=false)
	if clientPotfilesEnabled && hashlist.ClientExcludeFromClientPotfile != nil && !*hashlist.ClientExcludeFromClientPotfile {
		hashlist.CanRemoveFromClientPotfile = true
	}

	// Fetch hash type to enrich response
	hashType, err := h.hashTypeRepo.GetByID(ctx, hashlist.HashTypeID)
	if err != nil {
		debug.Error("Error getting hash type %d for hashlist %d: %v", hashlist.HashTypeID, id, err)
		// Don't fail the request, just won't have enriched data
	}

	// Create enriched response
	response := map[string]interface{}{
		"id":                                  hashlist.ID,
		"name":                                hashlist.Name,
		"user_id":                             hashlist.UserID,
		"client_id":                           hashlist.ClientID,
		"client_name":                         hashlist.ClientName,
		"hash_type_id":                        hashlist.HashTypeID,
		"total_hashes":                        hashlist.TotalHashes,
		"cracked_hashes":                      hashlist.CrackedHashes,
		"status":                              hashlist.Status,
		"error_message":                       hashlist.ErrorMessage,
		"exclude_from_potfile":                hashlist.ExcludeFromPotfile,
		"exclude_from_client_potfile":         hashlist.ExcludeFromClientPotfile,
		"client_exclude_from_client_potfile":  hashlist.ClientExcludeFromClientPotfile,
		"client_exclude_from_potfile":         hashlist.ClientExcludeFromGlobalPotfile,
		"client_remove_from_global_on_delete": hashlist.ClientRemoveFromGlobalOnDelete,
		"client_remove_from_client_on_delete": hashlist.ClientRemoveFromClientOnDelete,
		"can_remove_from_global_potfile":      hashlist.CanRemoveFromGlobalPotfile,
		"can_remove_from_client_potfile":      hashlist.CanRemoveFromClientPotfile,
		// Validator workflow (GitHub issue #38)
		"invalid_count":     hashlist.InvalidCount,
		"total_input_lines": hashlist.TotalInputLines,
		"validation_notice": pointerString(hashlist.ValidationNotice),
		"createdAt":         hashlist.CreatedAt,
		"updatedAt":         hashlist.UpdatedAt,
	}

	// Add enriched hash type field if available
	if hashType != nil {
		response["hashTypeName"] = fmt.Sprintf("%s (%d)", hashType.Name, hashType.ID)
		response["hashTypeID"] = hashType.ID
	}

	jsonResponse(w, http.StatusOK, response)
}

func (h *hashlistHandler) handleDeleteHashlist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := getInt64FromPath(r, "id")
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Team access check - return 404 to prevent enumeration
	if !h.requireHashlistAccess(w, ctx, id) {
		return
	}

	// Parse optional request body for potfile removal options (TWO separate options)
	var deleteRequest struct {
		RemoveFromGlobalPotfile *bool `json:"remove_from_global_potfile,omitempty"`
		RemoveFromClientPotfile *bool `json:"remove_from_client_potfile,omitempty"`
	}
	// Try to parse body, but don't fail if empty (DELETE requests often have no body)
	if r.Body != nil && r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&deleteRequest); err != nil {
			debug.Debug("Could not parse delete request body: %v (continuing with defaults)", err)
		}
	}

	// Check if hashlist exists first
	hashlist, err := h.hashlistRepo.GetByID(ctx, id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			jsonError(w, "Hashlist not found", http.StatusNotFound)
			return
		}
		debug.Error("Error fetching hashlist %d: %v", id, err)
		jsonError(w, "Failed to fetch hashlist", http.StatusInternalServerError)
		return
	}

	// Determine removal eligibility and whether to remove from each potfile type
	var client *models.Client
	removeFromGlobalPotfile := false
	removeFromClientPotfile := false
	canRemoveFromGlobal := false
	canRemoveFromClient := false

	// Get system settings
	potfileEnabled := true
	clientPotfilesEnabled := true

	potfileEnabledSetting, _ := h.systemSettingsRepo.GetSetting(ctx, "potfile_enabled")
	if potfileEnabledSetting != nil && potfileEnabledSetting.Value != nil {
		potfileEnabled = *potfileEnabledSetting.Value == "true"
	}
	clientPotfilesEnabledSetting, _ := h.systemSettingsRepo.GetSetting(ctx, "client_potfiles_enabled")
	if clientPotfilesEnabledSetting != nil && clientPotfilesEnabledSetting.Value != nil {
		clientPotfilesEnabled = *clientPotfilesEnabledSetting.Value == "true"
	}

	if hashlist.ClientID != uuid.Nil {
		// Get client for potfile settings
		client, err = h.clientRepo.GetByID(ctx, hashlist.ClientID)
		if err != nil {
			debug.Warning("Could not fetch client %s for potfile settings: %v", hashlist.ClientID, err)
		}

		if client != nil {
			// === ELIGIBILITY CHECK ===
			// Can only remove if cracks WERE written (potfile enabled AND client not opted out)
			canRemoveFromGlobal = potfileEnabled && !client.ExcludeFromPotfile
			canRemoveFromClient = clientPotfilesEnabled && !client.ExcludeFromClientPotfile

			// === GLOBAL POTFILE REMOVAL LOGIC ===
			if canRemoveFromGlobal {
				// 1. Start with system default
				globalDefaultSetting, _ := h.systemSettingsRepo.GetSetting(ctx, "remove_from_global_potfile_on_hashlist_delete_default")
				if globalDefaultSetting != nil && globalDefaultSetting.Value != nil && *globalDefaultSetting.Value == "true" {
					removeFromGlobalPotfile = true
				}

				// 2. Client override (NULL = use system, non-NULL = force)
				if client.RemoveFromGlobalPotfileOnHashlistDelete != nil {
					removeFromGlobalPotfile = *client.RemoveFromGlobalPotfileOnHashlistDelete
					// Client forces - do NOT allow user override
				} else {
					// 3. User ad-hoc override (only when client doesn't force)
					if deleteRequest.RemoveFromGlobalPotfile != nil {
						removeFromGlobalPotfile = *deleteRequest.RemoveFromGlobalPotfile
					}
				}
			}

			// === CLIENT POTFILE REMOVAL LOGIC ===
			if canRemoveFromClient {
				// 1. Start with system default
				clientDefaultSetting, _ := h.systemSettingsRepo.GetSetting(ctx, "remove_from_client_potfile_on_hashlist_delete_default")
				if clientDefaultSetting != nil && clientDefaultSetting.Value != nil && *clientDefaultSetting.Value == "true" {
					removeFromClientPotfile = true
				}

				// 2. Client override (NULL = use system, non-NULL = force)
				if client.RemoveFromClientPotfileOnHashlistDelete != nil {
					removeFromClientPotfile = *client.RemoveFromClientPotfileOnHashlistDelete
					// Client forces - do NOT allow user override
				} else {
					// 3. User ad-hoc override (only when client doesn't force)
					if deleteRequest.RemoveFromClientPotfile != nil {
						removeFromClientPotfile = *deleteRequest.RemoveFromClientPotfile
					}
				}
			}

			debug.Info("[Delete] Hashlist %d: canRemoveFromGlobal=%v, canRemoveFromClient=%v, "+
				"removeFromGlobal=%v, removeFromClient=%v (client=%s)",
				id, canRemoveFromGlobal, canRemoveFromClient,
				removeFromGlobalPotfile, removeFromClientPotfile, client.ID)
		}
	}

	// === QUERY UNIQUE PLAINTEXTS BEFORE DELETION ===
	// This MUST happen before the hashlist is deleted, otherwise we lose reference information
	var globalRemovalSet map[string]struct{}
	var clientRemovalSet map[string]struct{}

	if removeFromGlobalPotfile && canRemoveFromGlobal && h.potfileService != nil {
		globalRemovalSet, err = h.potfileService.GetUniquePlaintextsForGlobalRemoval(ctx, id)
		if err != nil {
			debug.Error("Failed to get unique plaintexts for global removal: %v", err)
			// Don't fail the deletion, just skip potfile removal
			globalRemovalSet = nil
		}
	}

	if removeFromClientPotfile && canRemoveFromClient && client != nil && h.potfileService != nil {
		clientRemovalSet, err = h.potfileService.GetUniquePlaintextsForClientRemoval(ctx, id, client.ID)
		if err != nil {
			debug.Error("Failed to get unique plaintexts for client removal: %v", err)
			// Don't fail the deletion, just skip potfile removal
			clientRemovalSet = nil
		}
	}

	// Query actual hash count from hashlist_hashes table (not cached total_hashes which may be stale)
	var actualCount int64
	err = h.db.DB.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM hashlist_hashes WHERE hashlist_id = $1", id).Scan(&actualCount)
	if err != nil {
		debug.Error("Error getting actual hash count for hashlist %d: %v", id, err)
		// On error, default to async deletion to be safe
		actualCount = 10000
	}
	debug.Info("[Delete] Hashlist %d: cached total_hashes=%d, actual count=%d", id, hashlist.TotalHashes, actualCount)

	// For small hashlists (< 10,000 hashes), delete synchronously for faster response
	if actualCount < 10000 {
		err = h.hashlistRepo.Delete(ctx, id)
		if err != nil {
			debug.Error("Error deleting hashlist %d from DB: %v", id, err)
			jsonError(w, "Failed to delete hashlist record", http.StatusInternalServerError)
			return
		}

		// === SURGICAL REMOVAL FROM POTFILES (async) ===
		h.performPotfileRemoval(client, globalRemovalSet, clientRemovalSet, id)

		w.WriteHeader(http.StatusNoContent)
		return
	}

	// For large hashlists, use async deletion with progress tracking
	started := h.deletionProgressService.StartDeletion(id)
	if !started {
		// Deletion already in progress
		jsonError(w, "Deletion already in progress for this hashlist", http.StatusConflict)
		return
	}

	// Perform potfile removal after async deletion completes
	if (len(globalRemovalSet) > 0 || len(clientRemovalSet) > 0) && client != nil {
		clientCopy := *client
		go func() {
			// Wait for deletion to complete
			for {
				progress := h.deletionProgressService.GetProgress(id)
				if progress == nil || progress.Status == "completed" || progress.Status == "error" {
					break
				}
				time.Sleep(1 * time.Second)
			}
			// Perform surgical removal
			h.performPotfileRemoval(&clientCopy, globalRemovalSet, clientRemovalSet, id)
		}()
	}

	// Return 202 Accepted with progress URL
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"message":      "Deletion started",
		"hashlist_id":  id,
		"progress_url": fmt.Sprintf("/api/hashlists/%d/deletion-progress", id),
	})
}

// performPotfileRemoval performs surgical removal of plaintexts from potfiles
func (h *hashlistHandler) performPotfileRemoval(client *models.Client, globalRemovalSet, clientRemovalSet map[string]struct{}, hashlistID int64) {
	if h.potfileService == nil {
		return
	}

	// Remove from global potfile
	if len(globalRemovalSet) > 0 {
		go func() {
			globalPotfilePath := h.potfileService.GetPotfilePath()
			removed, err := h.potfileService.RemovePlaintextsFromPotfile(globalPotfilePath, globalRemovalSet)
			if err != nil {
				debug.Error("Failed to remove plaintexts from global potfile after hashlist %d deletion: %v",
					hashlistID, err)
			} else {
				debug.Info("Removed %d plaintexts from global potfile after hashlist %d deletion",
					removed, hashlistID)
				// Refresh the global potfile's DB hash+size after the rewrite.
				// RemovePlaintextsFromPotfile rewrites the file to a NEW inode
				// (removing plaintexts + collapsing blank lines), which shifts the
				// [0,N) prefix. Without this the DB metadata stays stale against the
				// rewritten file, so agents fail MD5 verification (expected=old-prefix
				// hash, got=new-inode prefix) until the next batch append happens to
				// recompute it — a 10+ minute window under slow ingestion. Mirrors the
				// client branch below (UpdateClientPotfileMetadata).
				if err := h.potfileService.UpdatePotfileMetadata(context.Background()); err != nil {
					debug.Error("Failed to update global potfile metadata after hashlist %d deletion: %v",
						hashlistID, err)
				}
			}
		}()
	}

	// Remove from client potfile
	if len(clientRemovalSet) > 0 && client != nil {
		clientID := client.ID
		go func() {
			clientPotfilePath := h.potfileService.GetClientPotfilePath(clientID)
			removed, err := h.potfileService.RemovePlaintextsFromPotfile(clientPotfilePath, clientRemovalSet)
			if err != nil {
				debug.Error("Failed to remove plaintexts from client potfile for client %s after hashlist %d deletion: %v",
					clientID, hashlistID, err)
			} else {
				debug.Info("Removed %d plaintexts from client potfile for client %s after hashlist %d deletion",
					removed, clientID, hashlistID)
				// Update client potfile metadata in database
				if err := h.potfileService.UpdateClientPotfileMetadata(context.Background(), clientID); err != nil {
					debug.Error("Failed to update client potfile metadata for client %s: %v", clientID, err)
				}
			}
		}()
	}
}

// handleGetDeletionProgress returns the current progress of an async hashlist deletion.
func (h *hashlistHandler) handleGetDeletionProgress(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, err := getUserIDFromContext(ctx)
	if err != nil {
		jsonError(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	id, err := getInt64FromPath(r, "id")
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if !h.requireHashlistAccess(w, ctx, id) {
		return
	}

	progress := h.deletionProgressService.GetProgress(id)
	if progress == nil {
		// No deletion in progress or recently completed
		jsonError(w, "No deletion in progress for this hashlist", http.StatusNotFound)
		return
	}

	jsonResponse(w, http.StatusOK, progress)
}

// handleGetProcessingProgress returns the current progress of hashlist processing.
func (h *hashlistHandler) handleGetProcessingProgress(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, err := getUserIDFromContext(ctx)
	if err != nil {
		jsonError(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	id, err := getInt64FromPath(r, "id")
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if !h.requireHashlistAccess(w, ctx, id) {
		return
	}

	progress := h.processingProgressService.GetProgress(id)
	if progress == nil {
		// No processing in progress - return hashlist status instead
		hashlist, err := h.hashlistRepo.GetByID(ctx, id)
		if err != nil {
			jsonError(w, "Hashlist not found", http.StatusNotFound)
			return
		}
		// Return minimal response with just the status
		jsonResponse(w, http.StatusOK, map[string]interface{}{
			"hashlist_id": id,
			"status":      hashlist.Status,
		})
		return
	}

	jsonResponse(w, http.StatusOK, progress)
}

func (h *hashlistHandler) handleUpdateHashlistClient(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, err := getUserIDFromContext(ctx)
	if err != nil {
		jsonError(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	id, err := getInt64FromPath(r, "id")
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Parse request body
	var request struct {
		ClientID *string `json:"client_id"` // UUID as string, nullable
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		jsonError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	// Convert string UUID to uuid.UUID
	var clientID uuid.UUID
	if request.ClientID != nil && *request.ClientID != "" {
		clientID, err = uuid.Parse(*request.ClientID)
		if err != nil {
			jsonError(w, "Invalid client_id format", http.StatusBadRequest)
			return
		}

		// Verify client exists
		_, err = h.clientRepo.GetByID(ctx, clientID)
		if err != nil {
			if strings.Contains(err.Error(), "not found") {
				jsonError(w, "Client not found", http.StatusNotFound)
			} else {
				debug.Error("Error verifying client %s: %v", clientID, err)
				jsonError(w, "Failed to verify client", http.StatusInternalServerError)
			}
			return
		}
	} else {
		clientID = uuid.Nil // Set to NULL
	}

	// Verify hashlist exists
	hashlist, err := h.hashlistRepo.GetByID(ctx, id)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonError(w, "Hashlist not found", http.StatusNotFound)
		} else {
			debug.Error("Error getting hashlist %d: %v", id, err)
			jsonError(w, "Failed to retrieve hashlist", http.StatusInternalServerError)
		}
		return
	}

	// Verify team-based access when teams are enabled (server-side defense —
	// never trust the client_id the caller supplied). No-op when teams are
	// disabled or the caller is an admin.
	if middleware.IsTeamsEnabledFromContext(ctx) && !middleware.IsAdminFromContext(ctx) {
		// The user must be able to access the hashlist being modified (via its
		// current client). Hashlists with no client fall back to ownership.
		if hashlist.ClientID != uuid.Nil {
			canAccess, accessErr := h.teamService.CanUserAccessClient(ctx, userID, hashlist.ClientID, false)
			if accessErr != nil {
				debug.Error("Error checking hashlist access for user %s, hashlist %d: %v", userID, id, accessErr)
				jsonError(w, "Failed to verify hashlist access", http.StatusInternalServerError)
				return
			}
			if !canAccess {
				debug.Warning("User %s attempted to reassign inaccessible hashlist %d", userID, id)
				jsonError(w, "You do not have access to this hashlist", http.StatusForbidden)
				return
			}
		} else if hashlist.UserID != userID {
			debug.Warning("User %s attempted to reassign hashlist %d owned by %s", userID, id, hashlist.UserID)
			jsonError(w, "You do not have access to this hashlist", http.StatusForbidden)
			return
		}

		// The user must be able to access the client the hashlist is being
		// assigned to.
		if clientID != uuid.Nil {
			canAccess, accessErr := h.teamService.CanUserAccessClient(ctx, userID, clientID, false)
			if accessErr != nil {
				debug.Error("Error checking client access for user %s, client %s: %v", userID, clientID, accessErr)
				jsonError(w, "Failed to verify client access", http.StatusInternalServerError)
				return
			}
			if !canAccess {
				debug.Warning("User %s attempted to reassign hashlist %d to inaccessible client %s", userID, id, clientID)
				jsonError(w, "You do not have access to this client", http.StatusForbidden)
				return
			}
		}
	}

	// Update the client
	err = h.hashlistRepo.UpdateClientID(ctx, id, clientID)
	if err != nil {
		debug.Error("Error updating client for hashlist %d: %v", id, err)
		jsonError(w, "Failed to update hashlist client", http.StatusInternalServerError)
		return
	}

	// Fetch updated hashlist to return
	hashlist, err = h.hashlistRepo.GetByID(ctx, id)
	if err != nil {
		debug.Error("Error getting updated hashlist %d: %v", id, err)
		jsonError(w, "Failed to retrieve updated hashlist", http.StatusInternalServerError)
		return
	}

	jsonResponse(w, http.StatusOK, hashlist)
}

// handleArchiveHashlist archives a hashlist, hiding it from default list views.
func (h *hashlistHandler) handleArchiveHashlist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, err := getUserIDFromContext(ctx)
	if err != nil {
		jsonError(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	id, err := getInt64FromPath(r, "id")
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if !h.requireHashlistAccess(w, ctx, id) {
		return
	}

	// Check for active jobs
	hasActive, err := h.hashlistRepo.HasActiveJobs(ctx, id)
	if err != nil {
		debug.Error("Error checking active jobs for hashlist %d: %v", id, err)
		jsonError(w, "Failed to check active jobs", http.StatusInternalServerError)
		return
	}
	if hasActive {
		jsonError(w, "Cannot archive a hashlist with active (pending/running) jobs", http.StatusConflict)
		return
	}

	err = h.hashlistRepo.Archive(ctx, id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			jsonError(w, "Hashlist not found or already archived", http.StatusNotFound)
		} else {
			debug.Error("Error archiving hashlist %d: %v", id, err)
			jsonError(w, "Failed to archive hashlist", http.StatusInternalServerError)
		}
		return
	}

	jsonResponse(w, http.StatusOK, map[string]string{"message": "Hashlist archived successfully"})
}

// handleUnarchiveHashlist unarchives a hashlist, making it visible in default list views.
func (h *hashlistHandler) handleUnarchiveHashlist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, err := getUserIDFromContext(ctx)
	if err != nil {
		jsonError(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	id, err := getInt64FromPath(r, "id")
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if !h.requireHashlistAccess(w, ctx, id) {
		return
	}

	err = h.hashlistRepo.Unarchive(ctx, id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			jsonError(w, "Hashlist not found or not archived", http.StatusNotFound)
		} else {
			debug.Error("Error unarchiving hashlist %d: %v", id, err)
			jsonError(w, "Failed to unarchive hashlist", http.StatusInternalServerError)
		}
		return
	}

	jsonResponse(w, http.StatusOK, map[string]string{"message": "Hashlist unarchived successfully"})
}

func (h *hashlistHandler) handleDownloadHashlist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := getInt64FromPath(r, "id")
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Team access check - return 404 to prevent enumeration.
	// Agent downloads do not go through this handler (see filesync.go /api/agent/hashlists).
	if !h.requireHashlistAccess(w, ctx, id) {
		return
	}

	hashlist, err := h.hashlistRepo.GetByID(ctx, id)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonError(w, "Hashlist not found", http.StatusNotFound)
		} else {
			debug.Error("Error getting hashlist %d for download: %v", id, err)
			jsonError(w, "Failed to retrieve hashlist", http.StatusInternalServerError)
		}
		return
	}

	// Generate the original format dynamically from the database
	h.serveOriginalHashlist(w, r, hashlist)
}

// serveOriginalHashlist generates and serves the original format hashlist from the database
func (h *hashlistHandler) serveOriginalHashlist(w http.ResponseWriter, r *http.Request, hashlist *models.HashList) {
	ctx := r.Context()

	// Set headers for file download
	filename := fmt.Sprintf("%s.txt", hashlist.Name)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", filename))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Transfer-Encoding", "chunked")

	// Use buffered writer for much better performance
	// 256KB buffer with 32KB flush interval reduces flushes from millions to thousands
	const flushInterval = 32 * 1024 // 32KB flush interval
	var bytesWritten int

	bufWriter := bufio.NewWriterSize(w, 256*1024) // 256KB buffer
	defer bufWriter.Flush()

	// Stream hashes from database
	err := h.hashRepo.StreamHashesForHashlist(ctx, hashlist.ID, func(hash *models.Hash) error {
		// Format the hash in its original format
		line := formatHashForDownload(hash)

		// Write the line (with newline)
		n, err := bufWriter.WriteString(line)
		if err != nil {
			return fmt.Errorf("failed to write hash line: %w", err)
		}
		bufWriter.WriteByte('\n')
		bytesWritten += n + 1

		// Flush periodically for streaming (every 32KB, not every line)
		if bytesWritten >= flushInterval {
			if err := bufWriter.Flush(); err != nil {
				return fmt.Errorf("failed to flush buffer: %w", err)
			}
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			bytesWritten = 0
		}

		return nil
	})

	// Final flush is handled by defer bufWriter.Flush()
	if err != nil {
		debug.Error("Error streaming hashlist %d: %v", hashlist.ID, err)
		// Can't send error response here as headers are already sent
	}
}

// formatHashForDownload formats a hash in its original upload format
func formatHashForDownload(hash *models.Hash) string {
	// Use original_hash if available, otherwise fall back to hash_value
	hashStr := hash.OriginalHash
	if hashStr == "" {
		hashStr = hash.HashValue
	}

	// If there's a username or domain, reconstruct the original format
	// Common formats: DOMAIN\username:hash, username@domain:hash, username:hash
	if hash.Username != nil && *hash.Username != "" {
		if hash.Domain != nil && *hash.Domain != "" {
			// DOMAIN\username:hash format (common for NetNTLM, NTLM, etc.)
			return fmt.Sprintf("%s\\%s:%s", *hash.Domain, *hash.Username, hashStr)
		}
		// username:hash format
		return fmt.Sprintf("%s:%s", *hash.Username, hashStr)
	}

	// Just the hash (no username/domain metadata)
	return hashStr
}

// handleGetHashlistHashes retrieves hashes for a specific hashlist with pagination
func (h *hashlistHandler) handleGetHashlistHashes(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, err := getUserIDFromContext(ctx)
	if err != nil {
		debug.Error("Error extracting user from context: %v", err)
		jsonError(w, "Authentication required", http.StatusUnauthorized)
		return
	}

	// Parse hashlist ID from URL
	vars := mux.Vars(r)
	idStr := vars["id"]
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		jsonError(w, "Invalid hashlist ID", http.StatusBadRequest)
		return
	}

	if !h.requireHashlistAccess(w, ctx, id) {
		return
	}

	// Check if the hashlist exists
	_, err = h.hashlistRepo.GetByID(ctx, id)
	if err != nil {
		if err == sql.ErrNoRows {
			jsonError(w, "Hashlist not found", http.StatusNotFound)
			return
		}
		debug.Error("Error retrieving hashlist (ID: %d) for user %s: %v", id, userID, err)
		jsonError(w, "Failed to retrieve hashlist", http.StatusInternalServerError)
		return
	}

	// Parse pagination parameters
	limit := 500 // Default limit increased to 500 for better UX
	offset := 0
	if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
		// Support -1 for "all results" (similar to pot table)
		if limitStr == "-1" {
			limit = 999999 // Effectively unlimited
		} else if parsedLimit, err := strconv.Atoi(limitStr); err == nil && parsedLimit > 0 && parsedLimit <= 2000 {
			limit = parsedLimit // Max limit increased from 100 to 2000
		}
	}
	if offsetStr := r.URL.Query().Get("offset"); offsetStr != "" {
		if parsedOffset, err := strconv.Atoi(offsetStr); err == nil && parsedOffset >= 0 {
			offset = parsedOffset
		}
	}

	// Parse optional search parameter
	search := r.URL.Query().Get("search")
	if search != "" {
		search = strings.TrimSpace(search)
	}

	// Get hashes for this hashlist
	hashes, total, err := h.hashRepo.GetHashesByHashlistID(ctx, id, search, limit, offset)
	if err != nil {
		debug.Error("Error retrieving hashes for hashlist %d: %v", id, err)
		jsonError(w, "Failed to retrieve hashes", http.StatusInternalServerError)
		return
	}

	// Return the hashes with pagination info
	response := map[string]interface{}{
		"hashes": hashes,
		"total":  total,
		"limit":  limit,
		"offset": offset,
	}

	jsonResponse(w, http.StatusOK, response)
}

// 2.2. Hash Types Handlers

func (h *hashlistHandler) handleListHashTypes(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// No user context needed, this is public info (or maybe require auth?)
	// For now, assume auth required by middleware

	// Optionally allow filtering by `enabled_only` query param
	enabledOnly := true // Default to enabled only
	if r.URL.Query().Get("enabled_only") == "false" {
		enabledOnly = false
	}

	hashTypes, err := h.hashTypeRepo.List(ctx, enabledOnly)
	if err != nil {
		debug.Error("Error listing hash types: %v", err)
		jsonError(w, "Failed to retrieve hash types", http.StatusInternalServerError)
		return
	}

	// Ensure we return an empty array [] instead of null if no hash types are found
	if hashTypes == nil {
		hashTypes = []models.HashType{} // Or make([]models.HashType, 0)
	}

	jsonResponse(w, http.StatusOK, hashTypes)
}

// requireAdmin checks if the user role in the context is 'admin'.
func requireAdmin(ctx context.Context) (bool, error) {
	role, err := getUserRoleFromContext(ctx)
	if err != nil {
		// Role not found or error parsing context
		debug.Warning("Could not determine user role from context: %v", err)
		return false, err
	}
	isAdmin := role == "admin"
	if !isAdmin {
		debug.Warning("Admin privileges required, but user role is '%s'", role)
	}
	return isAdmin, nil
}

func (h *hashlistHandler) handleCreateHashType(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	isAdmin, err := requireAdmin(ctx)
	if err != nil {
		// Error already logged in requireAdmin
		jsonError(w, "Error checking admin privileges", http.StatusInternalServerError)
		return
	}
	if !isAdmin {
		jsonError(w, "Forbidden: Admin privileges required", http.StatusForbidden)
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		jsonError(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	hashType, johnKeys, err := decodeHashTypeRequest(body)
	if err != nil {
		if errors.Is(err, errHashcatSupportedNull) {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		jsonError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	// Basic validation (add more as needed)
	if hashType.ID <= 0 || hashType.Name == "" {
		jsonError(w, "Hash Type ID must be positive and Name is required", http.StatusBadRequest)
		return
	}

	// John columns: absent hashcat_supported means true, absent john_input_kind
	// means verbatim.
	if err := prepareHashTypeJohnFields(&hashType, johnKeys, nil); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	err = h.hashTypeRepo.Create(ctx, &hashType)
	if err != nil {
		if strings.Contains(err.Error(), "already exists") { // Check based on repository error
			jsonError(w, err.Error(), http.StatusConflict)
		} else {
			debug.Error("Error creating hash type %d: %v", hashType.ID, err)
			jsonError(w, "Failed to create hash type", http.StatusInternalServerError)
		}
		return
	}

	jsonResponse(w, http.StatusCreated, hashType)
}

func (h *hashlistHandler) handleUpdateHashType(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	isAdmin, err := requireAdmin(ctx)
	if err != nil {
		jsonError(w, "Error checking admin privileges", http.StatusInternalServerError)
		return
	}
	if !isAdmin {
		jsonError(w, "Forbidden: Admin privileges required", http.StatusForbidden)
		return
	}

	vars := mux.Vars(r)
	idStr := vars["id"]
	id, err := strconv.Atoi(idStr)
	if err != nil {
		jsonError(w, "Invalid hash type ID format", http.StatusBadRequest)
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		jsonError(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	hashType, johnKeys, err := decodeHashTypeRequest(body)
	if err != nil {
		if errors.Is(err, errHashcatSupportedNull) {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		jsonError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	// Ensure the ID in the path matches the ID in the body (if provided and not 0)
	if hashType.ID != 0 && hashType.ID != id {
		jsonError(w, "Hash type ID in path does not match ID in body", http.StatusBadRequest)
		return
	}
	hashType.ID = id // Use ID from path

	if hashType.Name == "" { // Basic validation
		jsonError(w, "Hash Type Name is required", http.StatusBadRequest)
		return
	}

	// The admin edit dialog sends a body without the John keys. Keep the stored
	// John columns for every key the request omitted, so an ordinary edit does
	// not wipe them. (needs_processing/processing_logic keep their existing
	// behaviour.)
	stored, err := h.hashTypeRepo.GetByID(ctx, id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			jsonError(w, "Hash type not found", http.StatusNotFound)
		} else {
			debug.Error("Error loading hash type %d for update: %v", id, err)
			jsonError(w, "Failed to update hash type", http.StatusInternalServerError)
		}
		return
	}
	if err := prepareHashTypeJohnFields(&hashType, johnKeys, stored); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	err = h.hashTypeRepo.Update(ctx, &hashType)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			jsonError(w, "Hash type not found", http.StatusNotFound)
		} else {
			debug.Error("Error updating hash type %d: %v", id, err)
			jsonError(w, "Failed to update hash type", http.StatusInternalServerError)
		}
		return
	}

	jsonResponse(w, http.StatusOK, hashType)
}

func (h *hashlistHandler) handleDeleteHashType(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	isAdmin, err := requireAdmin(ctx)
	if err != nil {
		jsonError(w, "Error checking admin privileges", http.StatusInternalServerError)
		return
	}
	if !isAdmin {
		jsonError(w, "Forbidden: Admin privileges required", http.StatusForbidden)
		return
	}

	vars := mux.Vars(r)
	idStr := vars["id"]
	id, err := strconv.Atoi(idStr)
	if err != nil {
		jsonError(w, "Invalid hash type ID format", http.StatusBadRequest)
		return
	}

	err = h.hashTypeRepo.Delete(ctx, id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			jsonError(w, "Hash type not found", http.StatusNotFound)
		} else if strings.Contains(err.Error(), "still referenced") { // Check repo error string
			jsonError(w, err.Error(), http.StatusConflict)
		} else {
			debug.Error("Error deleting hash type %d: %v", id, err)
			jsonError(w, "Failed to delete hash type", http.StatusInternalServerError)
		}
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// 2.3. Clients Handlers

func (h *hashlistHandler) handleSearchClients(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := r.URL.Query().Get("q")
	if len(query) < 1 {
		jsonError(w, "Search query 'q' is required and must be at least 1 character", http.StatusBadRequest)
		return
	}

	var clients []models.Client
	var err error

	// Filter by team access when teams enabled
	if middleware.IsTeamsEnabledFromContext(ctx) {
		// Determine which team(s) to filter by
		var filterTeamIDs []uuid.UUID

		// If specific team_id provided, use it (after validation)
		if teamIDParam := r.URL.Query().Get("team_id"); teamIDParam != "" {
			parsed, parseErr := uuid.Parse(teamIDParam)
			if parseErr != nil {
				jsonError(w, "Invalid team_id format", http.StatusBadRequest)
				return
			}
			// Validate membership for non-admins
			if !middleware.IsAdminFromContext(ctx) {
				userTeamIDs := middleware.GetUserTeamIDsFromContext(ctx)
				isMember := false
				for _, tid := range userTeamIDs {
					if tid == parsed {
						isMember = true
						break
					}
				}
				if !isMember {
					jsonError(w, "You are not a member of the specified team", http.StatusForbidden)
					return
				}
			}
			filterTeamIDs = []uuid.UUID{parsed}
		} else if !middleware.IsAdminFromContext(ctx) {
			// No specific team — use all user teams (non-admin only)
			filterTeamIDs = middleware.GetUserTeamIDsFromContext(ctx)
		}

		if filterTeamIDs != nil && len(filterTeamIDs) > 0 {
			clients, err = h.clientRepo.ListForTeams(ctx, filterTeamIDs, &repository.ClientListFilters{
				Search: query,
				Limit:  50,
			})
		} else if !middleware.IsAdminFromContext(ctx) {
			// Fail closed: no teams or middleware error = empty result
			clients = []models.Client{}
		} else {
			// Admin with no specific team filter — show all
			clients, err = h.clientRepo.Search(ctx, query)
		}
	} else {
		clients, err = h.clientRepo.Search(ctx, query)
	}

	if err != nil {
		debug.Error("Error searching clients with query '%s': %v", query, err)
		jsonError(w, "Failed to search clients", http.StatusInternalServerError)
		return
	}

	jsonResponse(w, http.StatusOK, clients)
}

// 2.4. Hash Search Handlers

func (h *hashlistHandler) handleSearchHashes(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	userID, err := getUserIDFromContext(ctx)
	if err != nil {
		jsonError(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	var request struct {
		Hashes []string `json:"hashes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		jsonError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	if len(request.Hashes) == 0 {
		jsonError(w, "'hashes' array cannot be empty", http.StatusBadRequest)
		return
	}
	if len(request.Hashes) > 1000 { // Limit bulk search size
		jsonError(w, "Too many hashes requested (max 1000)", http.StatusBadRequest)
		return
	}

	// Perform search
	results, err := h.hashRepo.SearchHashes(ctx, request.Hashes, userID)
	if err != nil {
		debug.Error("Error searching hashes for user %s: %v", userID, err)
		jsonError(w, "Failed to search hashes", http.StatusInternalServerError)
		return
	}

	jsonResponse(w, http.StatusOK, results)
}

// --- Helper Functions ---

// AgentAPIKeyMiddleware validates agent API keys and IDs
func AgentAPIKeyMiddleware(agentService *services.AgentService) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			apiKey := r.Header.Get("X-API-Key")
			agentIDStr := r.Header.Get("X-Agent-ID") // Agent ID is expected as an integer string

			if apiKey == "" || agentIDStr == "" {
				debug.Warning("Agent request missing X-API-Key or X-Agent-ID header")
				jsonError(w, "API Key and Agent ID required", http.StatusUnauthorized)
				return
			}

			// Convert Agent ID header to integer
			agentIDHeader, err := strconv.Atoi(agentIDStr)
			if err != nil {
				debug.Warning("Agent request with invalid X-Agent-ID format: %s", agentIDStr)
				jsonError(w, "Invalid Agent ID format", http.StatusUnauthorized)
				return
			}

			// Validate API Key using AgentService and get the agent associated with the key
			agent, err := agentService.GetByAPIKey(r.Context(), apiKey)
			if err != nil {
				debug.Error("Error validating agent API key: %v", err)
				// Check if the error indicates the key wasn't found vs. a DB error
				if strings.Contains(err.Error(), "not found") { // Adjust based on actual error message
					jsonError(w, "Invalid API Key", http.StatusUnauthorized)
				} else {
					jsonError(w, "Error validating agent credentials", http.StatusInternalServerError)
				}
				return
			}

			if agent == nil {
				debug.Warning("Invalid agent API key provided (key exists but no agent found?)") // Should ideally not happen if GetByAPIKey works correctly
				jsonError(w, "Invalid API Key", http.StatusUnauthorized)
				return
			}

			// Verify that the agent ID from the header matches the agent associated with the API key
			if agent.ID != agentIDHeader {
				debug.Warning("Agent ID mismatch: Header (%d) != API Key Owner (%d)", agentIDHeader, agent.ID)
				jsonError(w, "API Key does not match Agent ID", http.StatusUnauthorized)
				return
			}

			// Add agent info to context
			ctx := context.WithValue(r.Context(), "agent_id", agent.ID) // Store int agent ID
			debug.Debug("Agent authentication successful for agent ID: %d", agent.ID)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// getUserIDFromContext extracts user ID from context set by RequireAuth middleware
func getUserIDFromContext(ctx context.Context) (uuid.UUID, error) {
	userIDStr, ok := ctx.Value("user_id").(string) // Use string literal key
	if !ok || userIDStr == "" {
		return uuid.Nil, fmt.Errorf("user ID not found in context")
	}
	userID, err := uuid.Parse(userIDStr)
	if err != nil {
		return uuid.Nil, fmt.Errorf("invalid user ID format in context: %w", err)
	}
	return userID, nil
}

// requireHashlistAccess enforces Multi-Team access to a hashlist. It writes the HTTP error and
// returns false when the caller may not touch hashlistID.
//   - Teams disabled: shared workspace, no check (matches handleGetHashlist semantics).
//   - Admin: always allowed.
//   - Otherwise: the caller must be in a team assigned to the hashlist's client.
//
// Denials return 404 (not 403) so hashlist IDs cannot be enumerated.
func (h *hashlistHandler) requireHashlistAccess(w http.ResponseWriter, ctx context.Context, hashlistID int64) bool {
	if !middleware.IsTeamsEnabledFromContext(ctx) || middleware.IsAdminFromContext(ctx) {
		return true
	}
	userID, err := getUserIDFromContext(ctx)
	if err != nil {
		jsonError(w, "Unauthorized", http.StatusUnauthorized)
		return false
	}
	canAccess, err := h.teamService.CanUserAccessHashlist(ctx, userID, hashlistID, false)
	if err != nil || !canAccess {
		if err != nil {
			debug.Warning("Hashlist access check failed for user %s, hashlist %d: %v", userID, hashlistID, err)
		}
		jsonError(w, "Hashlist not found", http.StatusNotFound)
		return false
	}
	return true
}

// requireClientAccess is the client-level counterpart of requireHashlistAccess. Denials return
// 404 so client UUIDs cannot be confirmed by probing.
func (h *hashlistHandler) requireClientAccess(w http.ResponseWriter, ctx context.Context, clientID uuid.UUID) bool {
	if !middleware.IsTeamsEnabledFromContext(ctx) || middleware.IsAdminFromContext(ctx) {
		return true
	}
	userID, err := getUserIDFromContext(ctx)
	if err != nil {
		jsonError(w, "Unauthorized", http.StatusUnauthorized)
		return false
	}
	canAccess, err := h.teamService.CanUserAccessClient(ctx, userID, clientID, false)
	if err != nil || !canAccess {
		if err != nil {
			debug.Warning("Client access check failed for user %s, client %s: %v", userID, clientID, err)
		}
		jsonError(w, "Client not found", http.StatusNotFound)
		return false
	}
	return true
}

// getUserRoleFromContext extracts user role from context
func getUserRoleFromContext(ctx context.Context) (string, error) {
	role, ok := ctx.Value("user_role").(string) // Use the key set in RequireAuth
	if !ok || role == "" {
		return "", fmt.Errorf("role not found in context")
	}
	return role, nil
}

// getUUIDFromPath extracts a UUID from gorilla/mux path variables
func getUUIDFromPath(r *http.Request, key string) (uuid.UUID, error) {
	vars := mux.Vars(r)
	idStr := vars[key]
	id, err := uuid.Parse(idStr)
	if err != nil {
		return uuid.Nil, fmt.Errorf("invalid UUID format for '%s' parameter: %s", key, idStr)
	}
	return id, nil
}

// getInt64FromPath extracts an int64 from gorilla/mux path variables
func getInt64FromPath(r *http.Request, key string) (int64, error) {
	vars := mux.Vars(r)
	idStr := vars[key]
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid int64 format for '%s' parameter: %s", key, idStr)
	}
	return id, nil
}

// jsonError sends a JSON error response
func jsonError(w http.ResponseWriter, message string, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": message})
}

// jsonResponse sends a JSON success response
func jsonResponse(w http.ResponseWriter, status int, payload interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if payload != nil {
		json.NewEncoder(w).Encode(payload)
	}
}

// Helper to update hashlist status and error message
func (h *hashlistHandler) updateHashlistStatus(ctx context.Context, id int64, status string, errMsg string) {
	err := h.hashlistRepo.UpdateStatus(ctx, id, status, errMsg)
	if err != nil {
		debug.Error("Failed to update hashlist %d status to %s: %v", id, status, err)
	}
}

// processHashValue handles special processing for certain hash types (like NTLM)
func processHashValue(line string, hashType *models.HashType) (string, bool) {
	if !hashType.NeedsProcessing {
		return line, false
	}

	// NTLM special processing (Mode 1000)
	if hashType.ID == 1000 {
		// NTLM hashes are typically in the format: username:sid:LM hash:NT hash:::
		parts := strings.Split(line, ":")
		if len(parts) >= 4 {
			// Extract the NT hash (4th part)
			return parts[3], true
		}
	}

	// TODO: Implement other processing logic based on hashType.ProcessingLogic field

	// No special processing applied or recognized
	return line, false
}

// SanitizeFilenameSimple provides basic filename sanitization.
// Replace with a more robust library if needed.
func SanitizeFilenameSimple(filename string) string {
	// Replace potentially problematic characters with underscores
	replacer := strings.NewReplacer(
		"/", "_", "\\", "_", ":", "_", "*", "_", "?", "_",
		"\"", "_", "<", "_", ">", "_", "|", "_",
	)
	return replacer.Replace(filename)
}

// handleGetAvailableJobs delegates to the jobs handler
func (h *hashlistHandler) handleGetAvailableJobs(w http.ResponseWriter, r *http.Request) {
	if h.jobsHandler == nil {
		jsonError(w, "Job functionality not available", http.StatusNotImplemented)
		return
	}

	// Team access check before delegating: the jobs handler only verifies the hashlist exists.
	id, err := getInt64FromPath(r, "id")
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !h.requireHashlistAccess(w, r.Context(), id) {
		return
	}

	h.jobsHandler.GetAvailablePresetJobs(w, r)
}

// handleCreateJob delegates to the jobs handler
func (h *hashlistHandler) handleCreateJob(w http.ResponseWriter, r *http.Request) {
	if h.jobsHandler == nil {
		jsonError(w, "Job functionality not available", http.StatusNotImplemented)
		return
	}

	// Team access check before delegating: the jobs handler only verifies the hashlist exists.
	id, err := getInt64FromPath(r, "id")
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !h.requireHashlistAccess(w, r.Context(), id) {
		return
	}

	h.jobsHandler.CreateJobFromHashlist(w, r)
}

// isHexString checks if a string consists only of hexadecimal characters
func isHexString(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

// --- Association Wordlist Handlers (for association attacks -a 9) ---

// handleListAssociationWordlists returns all association wordlists for a hashlist.
func (h *hashlistHandler) handleListAssociationWordlists(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Get hashlist ID from URL
	vars := mux.Vars(r)
	hashlistIDStr := vars["id"]
	hashlistID, err := strconv.ParseInt(hashlistIDStr, 10, 64)
	if err != nil {
		jsonError(w, "Invalid hashlist ID", http.StatusBadRequest)
		return
	}

	if !h.requireHashlistAccess(w, ctx, hashlistID) {
		return
	}

	// Verify hashlist exists
	_, err = h.hashlistRepo.GetByID(ctx, hashlistID)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonError(w, "Hashlist not found", http.StatusNotFound)
			return
		}
		debug.Error("Failed to get hashlist %d: %v", hashlistID, err)
		jsonError(w, "Failed to get hashlist", http.StatusInternalServerError)
		return
	}

	// Get association wordlists
	wordlists, err := h.associationWordlistManager.List(ctx, hashlistID)
	if err != nil {
		debug.Error("Failed to list association wordlists for hashlist %d: %v", hashlistID, err)
		jsonError(w, "Failed to list association wordlists", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(wordlists)
}

// handleUploadAssociationWordlist handles uploading a new association wordlist for a hashlist.
func (h *hashlistHandler) handleUploadAssociationWordlist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Get hashlist ID from URL
	vars := mux.Vars(r)
	hashlistIDStr := vars["id"]
	hashlistID, err := strconv.ParseInt(hashlistIDStr, 10, 64)
	if err != nil {
		jsonError(w, "Invalid hashlist ID", http.StatusBadRequest)
		return
	}

	if !h.requireHashlistAccess(w, ctx, hashlistID) {
		return
	}

	// Verify hashlist exists and check for mixed work factors
	hashlist, err := h.hashlistRepo.GetByID(ctx, hashlistID)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonError(w, "Hashlist not found", http.StatusNotFound)
			return
		}
		debug.Error("Failed to get hashlist %d: %v", hashlistID, err)
		jsonError(w, "Failed to get hashlist", http.StatusInternalServerError)
		return
	}

	// Limit request body size (10GB for the whole request)
	r.Body = http.MaxBytesReader(w, r.Body, 10<<30)

	if err := r.ParseMultipartForm(32 << 20); err != nil { // 32MB max memory
		debug.Error("Failed to parse multipart form for association wordlist upload: %v", err)
		jsonError(w, "Invalid form data", http.StatusBadRequest)
		return
	}

	// Get the uploaded file
	file, header, err := r.FormFile("file")
	if err != nil {
		debug.Error("Failed to get file from form: %v", err)
		jsonError(w, "No file provided", http.StatusBadRequest)
		return
	}
	defer file.Close()

	// Save to temp file
	tempFile, err := os.CreateTemp("", "assoc_wordlist_*")
	if err != nil {
		debug.Error("Failed to create temp file: %v", err)
		jsonError(w, "Failed to process upload", http.StatusInternalServerError)
		return
	}
	tempPath := tempFile.Name()
	defer func() {
		tempFile.Close()
		os.Remove(tempPath) // Clean up temp file if not moved
	}()

	if _, err := io.Copy(tempFile, file); err != nil {
		debug.Error("Failed to save uploaded file: %v", err)
		jsonError(w, "Failed to save file", http.StatusInternalServerError)
		return
	}
	tempFile.Close()

	// Upload and validate via the manager
	result, err := h.associationWordlistManager.Upload(ctx, hashlistID, header.Filename, tempPath)
	if err != nil {
		// Line-count mismatch is a hard reject — return a structured 422 so
		// the frontend can show a precise error (GitHub issue #38).
		var lcm *services.LineCountMismatchError
		if errors.As(err, &lcm) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error":          "line_count_mismatch",
				"message":        fmt.Sprintf("Wordlist has %d lines but the hashlist has %d valid hashes. Either re-upload a matching wordlist, or fix the hashlist.", lcm.WordlistLines, lcm.HashlistLines),
				"hashlist_id":    lcm.HashlistID,
				"wordlist_lines": lcm.WordlistLines,
				"hashlist_lines": lcm.HashlistLines,
			})
			return
		}
		debug.Error("Failed to upload association wordlist: %v", err)
		jsonError(w, fmt.Sprintf("Failed to upload wordlist: %v", err), http.StatusInternalServerError)
		return
	}

	// Build response
	response := map[string]interface{}{
		"wordlist":         result.Wordlist,
		"line_count_match": result.LineCountMatch,
		"hashlist_lines":   result.HashlistLines,
		"wordlist_lines":   result.WordlistLines,
	}

	// Add warnings if applicable
	var warnings []string
	if result.Warning != "" {
		warnings = append(warnings, result.Warning)
	}
	if hashlist.HasMixedWorkFactors {
		warnings = append(warnings, "This hashlist has mixed work factors. Association attacks will be blocked for this hashlist.")
	}
	if len(warnings) > 0 {
		response["warnings"] = warnings
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(response)
}

// handleGetAssociationWordlist retrieves a specific association wordlist.
func (h *hashlistHandler) handleGetAssociationWordlist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Get wordlist ID from URL
	vars := mux.Vars(r)
	wordlistIDStr := vars["wordlist_id"]
	wordlistID, err := uuid.Parse(wordlistIDStr)
	if err != nil {
		jsonError(w, "Invalid wordlist ID", http.StatusBadRequest)
		return
	}

	wordlist, err := h.associationWordlistManager.Get(ctx, wordlistID)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonError(w, "Association wordlist not found", http.StatusNotFound)
			return
		}
		debug.Error("Failed to get association wordlist %s: %v", wordlistID, err)
		jsonError(w, "Failed to get association wordlist", http.StatusInternalServerError)
		return
	}

	if !h.requireHashlistAccess(w, ctx, wordlist.HashlistID) {
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(wordlist)
}

// handleDeleteAssociationWordlist deletes an association wordlist and its file.
func (h *hashlistHandler) handleDeleteAssociationWordlist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Get wordlist ID from URL
	vars := mux.Vars(r)
	wordlistIDStr := vars["wordlist_id"]
	wordlistID, err := uuid.Parse(wordlistIDStr)
	if err != nil {
		jsonError(w, "Invalid wordlist ID", http.StatusBadRequest)
		return
	}

	// Resolve the wordlist first so the team check can run against its parent hashlist.
	wordlist, err := h.associationWordlistManager.Get(ctx, wordlistID)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonError(w, "Association wordlist not found", http.StatusNotFound)
			return
		}
		debug.Error("Failed to get association wordlist %s: %v", wordlistID, err)
		jsonError(w, "Failed to get association wordlist", http.StatusInternalServerError)
		return
	}
	if !h.requireHashlistAccess(w, ctx, wordlist.HashlistID) {
		return
	}

	if err := h.associationWordlistManager.Delete(ctx, wordlistID); err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonError(w, "Association wordlist not found", http.StatusNotFound)
			return
		}
		debug.Error("Failed to delete association wordlist %s: %v", wordlistID, err)
		jsonError(w, "Failed to delete association wordlist", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// --- Client Wordlist Handlers (visible across all hashlists for the same client) ---

// handleListClientWordlists returns all wordlists for a client.
func (h *hashlistHandler) handleListClientWordlists(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Get client ID from URL
	vars := mux.Vars(r)
	clientIDStr := vars["client_id"]
	clientID, err := uuid.Parse(clientIDStr)
	if err != nil {
		jsonError(w, "Invalid client ID", http.StatusBadRequest)
		return
	}

	if !h.requireClientAccess(w, ctx, clientID) {
		return
	}

	// Verify client exists
	_, err = h.clientRepo.GetByID(ctx, clientID)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonError(w, "Client not found", http.StatusNotFound)
			return
		}
		debug.Error("Failed to get client %s: %v", clientID, err)
		jsonError(w, "Failed to get client", http.StatusInternalServerError)
		return
	}

	// Get client wordlists
	wordlists, err := h.clientWordlistManager.List(ctx, clientID)
	if err != nil {
		debug.Error("Failed to list client wordlists for client %s: %v", clientID, err)
		jsonError(w, "Failed to list client wordlists", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(wordlists)
}

// handleUploadClientWordlist handles uploading a new wordlist for a client.
func (h *hashlistHandler) handleUploadClientWordlist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Get client ID from URL
	vars := mux.Vars(r)
	clientIDStr := vars["client_id"]
	clientID, err := uuid.Parse(clientIDStr)
	if err != nil {
		jsonError(w, "Invalid client ID", http.StatusBadRequest)
		return
	}

	if !h.requireClientAccess(w, ctx, clientID) {
		return
	}

	// Verify client exists
	_, err = h.clientRepo.GetByID(ctx, clientID)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonError(w, "Client not found", http.StatusNotFound)
			return
		}
		debug.Error("Failed to get client %s: %v", clientID, err)
		jsonError(w, "Failed to get client", http.StatusInternalServerError)
		return
	}

	// Limit request body size (10GB for the whole request)
	r.Body = http.MaxBytesReader(w, r.Body, 10<<30)

	if err := r.ParseMultipartForm(32 << 20); err != nil { // 32MB max memory
		debug.Error("Failed to parse multipart form for client wordlist upload: %v", err)
		jsonError(w, "Invalid form data", http.StatusBadRequest)
		return
	}

	// Get the uploaded file
	file, header, err := r.FormFile("file")
	if err != nil {
		debug.Error("Failed to get file from form: %v", err)
		jsonError(w, "No file provided", http.StatusBadRequest)
		return
	}
	defer file.Close()

	// Save to temp file
	tempFile, err := os.CreateTemp("", "client_wordlist_*")
	if err != nil {
		debug.Error("Failed to create temp file: %v", err)
		jsonError(w, "Failed to process upload", http.StatusInternalServerError)
		return
	}
	tempPath := tempFile.Name()
	defer func() {
		tempFile.Close()
		os.Remove(tempPath) // Clean up temp file if not moved
	}()

	if _, err := io.Copy(tempFile, file); err != nil {
		debug.Error("Failed to save uploaded file: %v", err)
		jsonError(w, "Failed to save file", http.StatusInternalServerError)
		return
	}
	tempFile.Close()

	// Upload via the manager
	result, err := h.clientWordlistManager.Upload(ctx, clientID, header.Filename, tempPath)
	if err != nil {
		debug.Error("Failed to upload client wordlist: %v", err)
		jsonError(w, fmt.Sprintf("Failed to upload wordlist: %v", err), http.StatusInternalServerError)
		return
	}

	// Build response
	response := map[string]interface{}{
		"wordlist":   result.Wordlist,
		"line_count": result.LineCount,
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(response)
}

// handleGetClientWordlist retrieves a specific client wordlist.
func (h *hashlistHandler) handleGetClientWordlist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Get client ID and wordlist ID from URL
	vars := mux.Vars(r)
	clientIDStr := vars["client_id"]
	clientID, err := uuid.Parse(clientIDStr)
	if err != nil {
		jsonError(w, "Invalid client ID", http.StatusBadRequest)
		return
	}

	if !h.requireClientAccess(w, ctx, clientID) {
		return
	}

	wordlistIDStr := vars["wordlist_id"]
	wordlistID, err := uuid.Parse(wordlistIDStr)
	if err != nil {
		jsonError(w, "Invalid wordlist ID", http.StatusBadRequest)
		return
	}

	wordlist, err := h.clientWordlistManager.Get(ctx, wordlistID)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonError(w, "Client wordlist not found", http.StatusNotFound)
			return
		}
		debug.Error("Failed to get client wordlist %s: %v", wordlistID, err)
		jsonError(w, "Failed to get client wordlist", http.StatusInternalServerError)
		return
	}

	// Verify the wordlist belongs to the specified client
	if wordlist.ClientID != clientID {
		jsonError(w, "Wordlist does not belong to this client", http.StatusForbidden)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(wordlist)
}

// handleDeleteClientWordlist deletes a client wordlist and its file.
func (h *hashlistHandler) handleDeleteClientWordlist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Get client ID and wordlist ID from URL
	vars := mux.Vars(r)
	clientIDStr := vars["client_id"]
	clientID, err := uuid.Parse(clientIDStr)
	if err != nil {
		jsonError(w, "Invalid client ID", http.StatusBadRequest)
		return
	}

	if !h.requireClientAccess(w, ctx, clientID) {
		return
	}

	wordlistIDStr := vars["wordlist_id"]
	wordlistID, err := uuid.Parse(wordlistIDStr)
	if err != nil {
		jsonError(w, "Invalid wordlist ID", http.StatusBadRequest)
		return
	}

	// Get the wordlist to verify ownership
	wordlist, err := h.clientWordlistManager.Get(ctx, wordlistID)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonError(w, "Client wordlist not found", http.StatusNotFound)
			return
		}
		debug.Error("Failed to get client wordlist %s: %v", wordlistID, err)
		jsonError(w, "Failed to get client wordlist", http.StatusInternalServerError)
		return
	}

	// Verify the wordlist belongs to the specified client
	if wordlist.ClientID != clientID {
		jsonError(w, "Wordlist does not belong to this client", http.StatusForbidden)
		return
	}

	if err := h.clientWordlistManager.Delete(ctx, wordlistID); err != nil {
		debug.Error("Failed to delete client wordlist %s: %v", wordlistID, err)
		jsonError(w, "Failed to delete client wordlist", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// --- Client Potfile Handler ---

// handleGetClientPotfile returns the potfile metadata for a client.
// This is the auto-generated potfile containing cracked passwords for the client.
func (h *hashlistHandler) handleGetClientPotfile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Get client ID from URL
	vars := mux.Vars(r)
	clientIDStr := vars["client_id"]
	clientID, err := uuid.Parse(clientIDStr)
	if err != nil {
		jsonError(w, "Invalid client ID", http.StatusBadRequest)
		return
	}

	if !h.requireClientAccess(w, ctx, clientID) {
		return
	}

	// Verify client exists
	_, err = h.clientRepo.GetByID(ctx, clientID)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonError(w, "Client not found", http.StatusNotFound)
			return
		}
		debug.Error("Failed to get client %s: %v", clientID, err)
		jsonError(w, "Failed to get client", http.StatusInternalServerError)
		return
	}

	// Get client potfile info
	potfile, err := h.clientPotfileService.GetClientPotfileInfo(ctx, clientID)
	if err != nil {
		// No potfile exists yet - return null response (not an error)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("null"))
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(potfile)
}

// --- Download Handlers ---

// handleDownloadClientWordlist serves a client wordlist file for download.
func (h *hashlistHandler) handleDownloadClientWordlist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	vars := mux.Vars(r)
	clientID, err := uuid.Parse(vars["client_id"])
	if err != nil {
		jsonError(w, "Invalid client ID", http.StatusBadRequest)
		return
	}

	if !h.requireClientAccess(w, ctx, clientID) {
		return
	}

	wordlistID, err := uuid.Parse(vars["wordlist_id"])
	if err != nil {
		jsonError(w, "Invalid wordlist ID", http.StatusBadRequest)
		return
	}

	wordlist, err := h.clientWordlistManager.Get(ctx, wordlistID)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonError(w, "Client wordlist not found", http.StatusNotFound)
			return
		}
		debug.Error("Failed to get client wordlist %s: %v", wordlistID, err)
		jsonError(w, "Failed to get client wordlist", http.StatusInternalServerError)
		return
	}

	if wordlist.ClientID != clientID {
		jsonError(w, "Wordlist does not belong to this client", http.StatusForbidden)
		return
	}

	if _, err := os.Stat(wordlist.FilePath); os.IsNotExist(err) {
		jsonError(w, "Wordlist file not found on disk", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", wordlist.FileName))
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, wordlist.FilePath)
}

// handleDownloadClientPotfile serves the client's auto-generated potfile for download.
func (h *hashlistHandler) handleDownloadClientPotfile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	vars := mux.Vars(r)
	clientID, err := uuid.Parse(vars["client_id"])
	if err != nil {
		jsonError(w, "Invalid client ID", http.StatusBadRequest)
		return
	}

	if !h.requireClientAccess(w, ctx, clientID) {
		return
	}

	// Verify client exists
	client, err := h.clientRepo.GetByID(ctx, clientID)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonError(w, "Client not found", http.StatusNotFound)
			return
		}
		debug.Error("Failed to get client %s: %v", clientID, err)
		jsonError(w, "Failed to get client", http.StatusInternalServerError)
		return
	}

	potfilePath := h.clientPotfileService.GetClientPotfilePath(clientID)

	if _, err := os.Stat(potfilePath); os.IsNotExist(err) {
		jsonError(w, "Client potfile not found", http.StatusNotFound)
		return
	}

	filename := fmt.Sprintf("potfile_%s.txt", client.Name)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", filename))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	http.ServeFile(w, r, potfilePath)
}

// handleDownloadAssociationWordlist serves an association wordlist file for download.
func (h *hashlistHandler) handleDownloadAssociationWordlist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	vars := mux.Vars(r)
	wordlistID, err := uuid.Parse(vars["wordlist_id"])
	if err != nil {
		jsonError(w, "Invalid wordlist ID", http.StatusBadRequest)
		return
	}

	wordlist, err := h.associationWordlistManager.Get(ctx, wordlistID)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonError(w, "Association wordlist not found", http.StatusNotFound)
			return
		}
		debug.Error("Failed to get association wordlist %s: %v", wordlistID, err)
		jsonError(w, "Failed to get association wordlist", http.StatusInternalServerError)
		return
	}

	if !h.requireHashlistAccess(w, ctx, wordlist.HashlistID) {
		return
	}

	filePath, err := h.associationWordlistManager.GetFilePath(ctx, wordlistID)
	if err != nil {
		debug.Error("Failed to get file path for association wordlist %s: %v", wordlistID, err)
		jsonError(w, "Failed to get wordlist file path", http.StatusInternalServerError)
		return
	}

	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		jsonError(w, "Association wordlist file not found on disk", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", wordlist.FileName))
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, filePath)
}

// handleListAssociationWordlistsByClient returns all association wordlists for a client (across all hashlists).
func (h *hashlistHandler) handleListAssociationWordlistsByClient(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	vars := mux.Vars(r)
	clientID, err := uuid.Parse(vars["client_id"])
	if err != nil {
		jsonError(w, "Invalid client ID", http.StatusBadRequest)
		return
	}

	if !h.requireClientAccess(w, ctx, clientID) {
		return
	}

	// Verify client exists
	_, err = h.clientRepo.GetByID(ctx, clientID)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			jsonError(w, "Client not found", http.StatusNotFound)
			return
		}
		debug.Error("Failed to get client %s: %v", clientID, err)
		jsonError(w, "Failed to get client", http.StatusInternalServerError)
		return
	}

	wordlists, err := h.associationWordlistManager.ListByClientID(ctx, clientID)
	if err != nil {
		debug.Error("Failed to list association wordlists for client %s: %v", clientID, err)
		jsonError(w, "Failed to list association wordlists", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(wordlists)
}
