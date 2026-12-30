package routes

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/config"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/db"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/handlers/auth/api"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/john"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/services"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/storagepaths"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

// wordlistDirForCategory returns the parent directory for a served wordlist
// category. Client and association wordlists never move to a network share, so
// they always resolve to the local wordlists dir; every other category
// (general/specialized/targeted/custom, including the global potfile under
// custom) follows the active storage backend (local or share).
func wordlistDirForCategory(category string) string {
	if category == "clients" || category == "association" {
		return storagepaths.LocalWordlistsDir()
	}
	return storagepaths.WordlistsRoot()
}

// serveJohnHashlist streams a hashlist to a John-engine agent as TAG-embedded
// input lines "<hashes.id>:<ciphertext>\n" (one per uncracked hash), where the
// ciphertext is produced by the John converter for the hashlist's hash type
// (hash_types.john_input_kind). It mirrors the plain hashlist download's
// buffered, periodically-flushed streaming so John and hashcat downloads behave
// identically on the wire except for the tag/conversion. The hashcat path is
// untouched and byte-identical; this runs only for an explicit ?engine=john.
//
// The input kind is resolved and checked BEFORE any bytes are written, so an
// unimplemented converter (the phase-4E2 kinds) fails with a clean HTTP status
// instead of a half-streamed file.
func serveJohnHashlist(
	ctx context.Context,
	w http.ResponseWriter,
	hashRepo *repository.HashRepository,
	hashTypeRepo *repository.HashTypeRepository,
	hashlist *models.HashList,
) {
	// Resolve the hash type's John input kind. On lookup failure, fail before
	// headers so the agent sees a real error (and retries), not a truncated file.
	hashType, err := hashTypeRepo.GetByID(ctx, hashlist.HashTypeID)
	if err != nil {
		debug.Error("John hashlist %d: failed to load hash type %d: %v", hashlist.ID, hashlist.HashTypeID, err)
		http.Error(w, "Failed to resolve hash type for John input", http.StatusInternalServerError)
		return
	}
	kind := hashType.JohnInputKind
	if !john.InputKindImplemented(kind) {
		debug.Error("John hashlist %d: input kind %q is not implemented (phase 4E2)", hashlist.ID, kind)
		http.Error(w, fmt.Sprintf("John input kind %q not implemented yet", kind), http.StatusNotImplemented)
		return
	}

	debug.Info("Streaming uncracked hashes for hashlist %d to agent (john, kind=%q)", hashlist.ID, kind)

	// Set response headers for streaming. The .john extension distinguishes the
	// converted file from the plain .hash list so the agent keeps both locally.
	filename := fmt.Sprintf("%d.john", hashlist.ID)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", filename))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Transfer-Encoding", "chunked")

	const flushInterval = 32 * 1024 // 32KB flush interval (matches the plain path)
	var bytesWritten int

	bufWriter := bufio.NewWriterSize(w, 256*1024)
	defer bufWriter.Flush()

	hashCount := 0
	streamErr := hashRepo.StreamUncrackedHashesForJohn(ctx, hashlist.ID, kind, func(line string) error {
		hashCount++
		n, err := bufWriter.WriteString(line)
		if err != nil {
			return fmt.Errorf("failed to write john line: %w", err)
		}
		bufWriter.WriteByte('\n')
		bytesWritten += n + 1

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

	// Final flush is handled by the deferred bufWriter.Flush().
	if streamErr != nil {
		// Headers are already sent (chunked), so this cannot become an HTTP error;
		// log loudly. The pre-flight InputKindImplemented check means this is a DB
		// or write error, not an unimplemented converter.
		debug.Error("Failed to stream john hashlist %d to agent: %v", hashlist.ID, streamErr)
	} else {
		debug.Info("Successfully streamed %d uncracked john-converted hashes from hashlist %d to agent", hashCount, hashlist.ID)
	}
}

// SetupFileDownloadRoutes configures routes for agent file downloads
func SetupFileDownloadRoutes(r *mux.Router, sqlDB *sql.DB, cfg *config.Config, agentService *services.AgentService) *http.ServeMux {
	debug.Info("Setting up file download routes for agents")

	// Create repositories
	dbWrapper := &db.DB{DB: sqlDB}
	fileRepo := repository.NewFileRepository(dbWrapper, cfg.DataDir)
	hashRepo := repository.NewHashRepository(dbWrapper)
	hashlistRepo := repository.NewHashListRepository(dbWrapper)
	hashTypeRepo := repository.NewHashTypeRepository(dbWrapper)

	// Create file download handlers
	fileRouter := r.PathPrefix("/api/files").Subrouter()
	fileRouter.Use(api.APIKeyMiddleware(agentService))

	// Handler for /api/files/{file_type}/{category}/{filename}
	fileRouter.HandleFunc("/{file_type}/{category}/{filename}", func(w http.ResponseWriter, r *http.Request) {
		vars := mux.Vars(r)
		fileType := vars["file_type"]
		category := vars["category"]
		filename := vars["filename"]

		debug.Info("File download request: type=%s, category=%s, name=%s", fileType, category, filename)

		var filePath string
		var fileSize int64
		var contentType string = "application/octet-stream"

		// Determine file path based on type
		switch fileType {
		case "wordlist":
			filePath = filepath.Join(wordlistDirForCategory(category), category, filename)
		case "rule":
			filePath = filepath.Join(storagepaths.RulesRoot(), category, filename)
		case "charset":
			// Charset files are stored directly in the charsets directory
			filePath = filepath.Join(cfg.DataDir, "charsets", filename)
		case "binary":
			// Binary files are stored in directories named by their ID in the database
			// First try the provided category (might be an ID)
			filePath = filepath.Join(cfg.DataDir, "binaries", category, filename)

			// If the file doesn't exist at that path, query the database
			if _, err := os.Stat(filePath); err != nil {
				debug.Info("Binary file not found at primary path, querying database")

				// Create a short timeout context for the database query
				ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
				defer cancel()

				// Query database for binary info
				binaries, err := fileRepo.GetBinaries(ctx, "")
				if err != nil {
					debug.Error("Failed to query database for binaries: %v", err)
					http.Error(w, "Server error", http.StatusInternalServerError)
					return
				}

				// Look for matching filename
				var binaryID int
				found := false
				for _, binary := range binaries {
					if binary.Name == filename {
						binaryID = binary.ID
						found = true
						break
					}
				}

				if found {
					filePath = filepath.Join(cfg.DataDir, "binaries", fmt.Sprintf("%d", binaryID), filename)
					debug.Info("Found binary ID %d for file %s", binaryID, filename)
				} else {
					debug.Error("Binary file not found in database: %s", filename)
					http.Error(w, "File not found", http.StatusNotFound)
					return
				}
			}
		default:
			debug.Error("Unknown file type: %s", fileType)
			http.Error(w, "Unknown file type", http.StatusBadRequest)
			return
		}

		debug.Info("Looking for file at path: %s", filePath)

		// Check if file exists
		fileInfo, err := storagepaths.StatWithTimeout(filePath)
		if err != nil {
			if errors.Is(err, storagepaths.ErrStatTimeout) {
				// The mount is hung/high-latency: the bounded stat gave up rather
				// than blocking this request goroutine indefinitely. Transient —
				// don't touch the DB row (not "deleted"); the agent retries and the
				// task re-queues.
				debug.Warning("Stat timed out for %s: network share appears hung/high-latency (degraded, will retry)", filePath)
				http.Error(w, "Storage temporarily unavailable", http.StatusServiceUnavailable)
				return
			}
			debug.Error("File not found: %s", filePath)
			// Reconcile guard: only flag the row as unbacked when the storage is
			// actually reachable. If wordlists/rules live on a network share and
			// the mount has gone away, a stat failure means "the share is down",
			// NOT "the file was deleted" — flagging here would mass-mark every
			// share-backed resource missing on a transient blip. When the share
			// is unhealthy we return 404 (the agent retries / the task re-queues)
			// but leave the DB row alone.
			if storagepaths.ShareHealthy() {
				markCtx, markCancel := context.WithTimeout(r.Context(), 5*time.Second)
				if markErr := fileRepo.MarkMissingOnDisk(markCtx, fileType, filePath); markErr != nil {
					debug.Error("Failed to flag missing %s %s: %v", fileType, filePath, markErr)
				}
				markCancel()
			} else {
				debug.Warning("Not flagging %s %s missing: network share appears offline (degraded, will retry)", fileType, filePath)
			}
			http.Error(w, "File not found", http.StatusNotFound)
			return
		}

		fileSize = fileInfo.Size()

		// Open file
		file, err := os.Open(filePath)
		if err != nil {
			if os.IsNotExist(err) {
				debug.Error("File not found: %s (requested: %s)", filePath, filename)
				http.Error(w, fmt.Sprintf("File not found: %s", filename), http.StatusNotFound)
			} else {
				debug.Error("Failed to open file: %s - %v", filePath, err)
				http.Error(w, fmt.Sprintf("Failed to open file: %s - %v", filename, err), http.StatusInternalServerError)
			}
			return
		}
		defer file.Close()

		// A mutable, append-only file (the global potfile) may be requested as its
		// first N bytes via ?bytes=N so the delivered bytes match the md5 recorded
		// over that same prefix [0,N). Absent/invalid → serve the whole file (for
		// immutable files N == fileSize, so this is a harmless no-op).
		serveSize := fileSize
		if b := r.URL.Query().Get("bytes"); b != "" {
			if n, perr := strconv.ParseInt(b, 10, 64); perr == nil && n >= 0 && n <= fileSize {
				serveSize = n
			} else {
				debug.Warning("Ignoring invalid ?bytes=%q for %s (file size %d)", b, filename, fileSize)
			}
		}

		// Set headers
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s", filepath.Base(filename)))
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Length", fmt.Sprintf("%d", serveSize))

		// Stream file to response (bounded to serveSize)
		if _, err := io.CopyN(w, file, serveSize); err != nil && err != io.EOF {
			debug.Error("Failed to stream file: %v", err)
			// Can't send error response here as headers are already sent
		}
	}).Methods(http.MethodGet)

	// Fallback handler for legacy format: /api/files/{file_type}/{filename}
	// where filename might contain path information
	fileRouter.HandleFunc("/{file_type}/{filename:.*}", func(w http.ResponseWriter, r *http.Request) {
		vars := mux.Vars(r)
		fileType := vars["file_type"]
		filename := vars["filename"]

		debug.Info("Legacy file download request: type=%s, name=%s", fileType, filename)

		var filePath string
		var fileSize int64
		var contentType string = "application/octet-stream"

		// Determine file path based on type
		switch fileType {
		case "wordlist":
			// Extract category from filename (e.g., general/file.txt -> general)
			parts := strings.Split(filename, "/")
			if len(parts) < 2 {
				debug.Error("Invalid wordlist filename format: %s", filename)
				http.Error(w, "Invalid filename format", http.StatusBadRequest)
				return
			}
			category := parts[0]
			baseName := parts[len(parts)-1]
			filePath = filepath.Join(wordlistDirForCategory(category), category, baseName)
		case "rule":
			// Extract category from filename (e.g., hashcat/file.txt -> hashcat)
			parts := strings.Split(filename, "/")
			if len(parts) < 2 {
				debug.Error("Invalid rule filename format: %s", filename)
				http.Error(w, "Invalid filename format", http.StatusBadRequest)
				return
			}
			category := parts[0]
			baseName := parts[len(parts)-1]
			filePath = filepath.Join(storagepaths.RulesRoot(), category, baseName)
		case "charset":
			// Charset files are stored directly in the charsets directory
			filePath = filepath.Join(cfg.DataDir, "charsets", filename)
		case "binary":
			// For binary files without a category, query the database
			if !strings.Contains(filename, "/") {
				// Create a short timeout context for the database query
				ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
				defer cancel()

				// Query database for binary info
				binaries, err := fileRepo.GetBinaries(ctx, "")
				if err != nil {
					debug.Error("Failed to query database for binaries: %v", err)
					http.Error(w, "Server error", http.StatusInternalServerError)
					return
				}

				// Look for matching filename
				var binaryID int
				found := false
				for _, binary := range binaries {
					if binary.Name == filename {
						binaryID = binary.ID
						found = true
						break
					}
				}

				if found {
					filePath = filepath.Join(cfg.DataDir, "binaries", fmt.Sprintf("%d", binaryID), filename)
					debug.Info("Found binary ID %d for file %s", binaryID, filename)
				} else {
					debug.Error("Binary file not found in database: %s", filename)
					http.Error(w, "File not found", http.StatusNotFound)
					return
				}
			} else {
				// If filename contains a path separator, extract the parts
				parts := strings.Split(filename, "/")
				category := parts[0]
				baseName := parts[len(parts)-1]
				filePath = filepath.Join(cfg.DataDir, "binaries", category, baseName)
			}
		default:
			debug.Error("Unknown file type: %s", fileType)
			http.Error(w, "Unknown file type", http.StatusBadRequest)
			return
		}

		debug.Info("Looking for file at path: %s", filePath)

		// Check if file exists
		fileInfo, err := storagepaths.StatWithTimeout(filePath)
		if err != nil {
			if errors.Is(err, storagepaths.ErrStatTimeout) {
				// The mount is hung/high-latency: the bounded stat gave up rather
				// than blocking this request goroutine indefinitely. Transient —
				// don't touch the DB row (not "deleted"); the agent retries and the
				// task re-queues.
				debug.Warning("Stat timed out for %s: network share appears hung/high-latency (degraded, will retry)", filePath)
				http.Error(w, "Storage temporarily unavailable", http.StatusServiceUnavailable)
				return
			}
			debug.Error("File not found: %s", filePath)
			// Reconcile guard: only flag the row as unbacked when the storage is
			// actually reachable. If wordlists/rules live on a network share and
			// the mount has gone away, a stat failure means "the share is down",
			// NOT "the file was deleted" — flagging here would mass-mark every
			// share-backed resource missing on a transient blip. When the share
			// is unhealthy we return 404 (the agent retries / the task re-queues)
			// but leave the DB row alone.
			if storagepaths.ShareHealthy() {
				markCtx, markCancel := context.WithTimeout(r.Context(), 5*time.Second)
				if markErr := fileRepo.MarkMissingOnDisk(markCtx, fileType, filePath); markErr != nil {
					debug.Error("Failed to flag missing %s %s: %v", fileType, filePath, markErr)
				}
				markCancel()
			} else {
				debug.Warning("Not flagging %s %s missing: network share appears offline (degraded, will retry)", fileType, filePath)
			}
			http.Error(w, "File not found", http.StatusNotFound)
			return
		}

		fileSize = fileInfo.Size()

		// Open file
		file, err := os.Open(filePath)
		if err != nil {
			if os.IsNotExist(err) {
				debug.Error("File not found: %s (requested: %s)", filePath, filename)
				http.Error(w, fmt.Sprintf("File not found: %s", filename), http.StatusNotFound)
			} else {
				debug.Error("Failed to open file: %s - %v", filePath, err)
				http.Error(w, fmt.Sprintf("Failed to open file: %s - %v", filename, err), http.StatusInternalServerError)
			}
			return
		}
		defer file.Close()

		// A mutable, append-only file (the global potfile) may be requested as its
		// first N bytes via ?bytes=N so the delivered bytes match the md5 recorded
		// over that same prefix [0,N). Absent/invalid → serve the whole file (for
		// immutable files N == fileSize, so this is a harmless no-op).
		serveSize := fileSize
		if b := r.URL.Query().Get("bytes"); b != "" {
			if n, perr := strconv.ParseInt(b, 10, 64); perr == nil && n >= 0 && n <= fileSize {
				serveSize = n
			} else {
				debug.Warning("Ignoring invalid ?bytes=%q for %s (file size %d)", b, filename, fileSize)
			}
		}

		// Set headers
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s", filepath.Base(filename)))
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Length", fmt.Sprintf("%d", serveSize))

		// Stream file to response (bounded to serveSize)
		if _, err := io.CopyN(w, file, serveSize); err != nil && err != io.EOF {
			debug.Error("Failed to stream file: %v", err)
			// Can't send error response here as headers are already sent
		}
	}).Methods(http.MethodGet)

	// Add hashlist download route for agents
	// Create hashlist routes with API key authentication
	hashlistRouter := r.PathPrefix("/api/agent/hashlists").Subrouter()
	hashlistRouter.Use(api.APIKeyMiddleware(agentService))

	// Handler for /api/agent/hashlists/{id}/download
	hashlistRouter.HandleFunc("/{id}/download", func(w http.ResponseWriter, r *http.Request) {
		vars := mux.Vars(r)
		hashlistIDStr := vars["id"]

		debug.Info("Hashlist download request from agent: id=%s", hashlistIDStr)

		// Parse hashlist ID
		var hashlistID int64
		if _, err := fmt.Sscanf(hashlistIDStr, "%d", &hashlistID); err != nil {
			debug.Error("Invalid hashlist ID: %s", hashlistIDStr)
			http.Error(w, "Invalid hashlist ID", http.StatusBadRequest)
			return
		}

		ctx := r.Context()

		// Verify hashlist exists
		hashlist, err := hashlistRepo.GetByID(ctx, hashlistID)
		if err != nil {
			debug.Error("Failed to get hashlist %d: %v", hashlistID, err)
			http.Error(w, "Hashlist not found", http.StatusNotFound)
			return
		}

		// John-engine variant. When the agent requests ?engine=john (its John
		// executor needs a TAG-embedded input file), serve "<hashes.id>:<ciphertext>"
		// lines instead of the plain hash_value list, so `john --show` later yields
		// "<id>:<plaintext>" the backend reverse-maps to a hash_value. This diverts
		// ONLY on an explicit engine=john; a hashcat download has no engine param
		// (or engine=hashcat) and falls through to the byte-identical path below.
		if r.URL.Query().Get("engine") == string(models.BinaryTypeJohn) {
			// Freshness negotiation mirrors the plain path below; the ETag is
			// salted with "john" because this variant is a different byte stream
			// for the same hashlist (the agent caches them under distinct keys).
			if johnCount, jerr := hashRepo.CountUncrackedHashesForHashlist(ctx, hashlist.ID); jerr == nil {
				johnETag := fmt.Sprintf(`"john-%d-%d"`, johnCount, hashlist.UpdatedAt.Unix())
				if r.Header.Get("If-None-Match") == johnETag {
					debug.Info("John hashlist %d uncracked set unchanged for agent (ETag %s), replying 304", hashlist.ID, johnETag)
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", johnETag)
			}
			serveJohnHashlist(ctx, w, hashRepo, hashTypeRepo, hashlist)
			return
		}

		debug.Info("Streaming uncracked hashes for hashlist %d to agent", hashlist.ID)

		// Freshness negotiation (Phase 6): the agent caches the downloaded list
		// across chunks of a job and re-validates with If-None-Match. The ETag
		// combines the CURRENT uncracked count with the hashlist's updated_at,
		// so any crack ingest or hashlist modification forces a re-download,
		// while an unchanged uncracked set revalidates cheaply (304, no body).
		uncrackedCount, err := hashRepo.CountUncrackedHashesForHashlist(ctx, hashlist.ID)
		if err != nil {
			debug.Error("Failed to count uncracked hashes for hashlist %d ETag: %v", hashlist.ID, err)
			// Non-fatal: serve without ETag rather than refusing the download.
		} else {
			etag := fmt.Sprintf(`"%d-%d"`, uncrackedCount, hashlist.UpdatedAt.Unix())
			if r.Header.Get("If-None-Match") == etag {
				debug.Info("Hashlist %d uncracked set unchanged for agent (ETag %s), replying 304", hashlist.ID, etag)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", etag)
		}

		// Set response headers for streaming
		filename := fmt.Sprintf("%d.hash", hashlist.ID)
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", filename))
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Transfer-Encoding", "chunked")

		// Use buffered writer for much better performance
		// 256KB buffer with 32KB flush interval reduces flushes from millions to thousands
		const flushInterval = 32 * 1024 // 32KB flush interval
		var bytesWritten int

		bufWriter := bufio.NewWriterSize(w, 256*1024) // 256KB buffer
		defer bufWriter.Flush()

		// Stream uncracked hash values to agent
		hashCount := 0
		err = hashRepo.StreamUncrackedHashValuesForHashlist(ctx, hashlist.ID, func(hashValue string) error {
			hashCount++
			n, err := bufWriter.WriteString(hashValue)
			if err != nil {
				return fmt.Errorf("failed to write hash: %w", err)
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
			debug.Error("Failed to stream hashlist %d to agent: %v", hashlist.ID, err)
			// Can't send error response here as headers are already sent
		} else {
			debug.Info("Successfully streamed %d uncracked hashes from hashlist %d to agent", hashCount, hashlist.ID)
		}
	}).Methods(http.MethodGet)

	// Handler for /api/agent/hashlists/{id}/original - download original hashlist file for association attacks
	hashlistRouter.HandleFunc("/{id}/original", func(w http.ResponseWriter, r *http.Request) {
		vars := mux.Vars(r)
		hashlistIDStr := vars["id"]

		debug.Info("Original hashlist download request from agent: id=%s", hashlistIDStr)

		// Parse hashlist ID
		var hashlistID int64
		if _, err := fmt.Sscanf(hashlistIDStr, "%d", &hashlistID); err != nil {
			debug.Error("Invalid hashlist ID: %s", hashlistIDStr)
			http.Error(w, "Invalid hashlist ID", http.StatusBadRequest)
			return
		}

		ctx := r.Context()

		// Get the hashlist to find the original file path
		hashlist, err := hashlistRepo.GetByID(ctx, hashlistID)
		if err != nil {
			debug.Error("Failed to get hashlist %d: %v", hashlistID, err)
			http.Error(w, "Hashlist not found", http.StatusNotFound)
			return
		}

		// Check if original file exists
		if hashlist.OriginalFilePath == nil || *hashlist.OriginalFilePath == "" {
			debug.Error("Original file path not available for hashlist %d", hashlistID)
			http.Error(w, "Original hashlist file not available", http.StatusNotFound)
			return
		}

		originalPath := *hashlist.OriginalFilePath
		debug.Info("Serving original hashlist file: %s", originalPath)

		// Check if file exists
		fileInfo, err := os.Stat(originalPath)
		if err != nil {
			debug.Error("Original hashlist file not found: %s", originalPath)
			http.Error(w, "Original hashlist file not found", http.StatusNotFound)
			return
		}

		// Open the file
		file, err := os.Open(originalPath)
		if err != nil {
			debug.Error("Failed to open original hashlist file: %v", err)
			http.Error(w, "Failed to open file", http.StatusInternalServerError)
			return
		}
		defer file.Close()

		// Freshness negotiation (Phase 6): the original file is a static
		// artifact, so size+mtime identify its bytes exactly.
		origETag := fmt.Sprintf(`"%d-%d"`, fileInfo.Size(), fileInfo.ModTime().Unix())
		if r.Header.Get("If-None-Match") == origETag {
			debug.Info("Original hashlist %d unchanged for agent (ETag %s), replying 304", hashlistID, origETag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", origETag)

		// Set response headers
		originalFileName := filepath.Base(originalPath)
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%d_%s\"", hashlistID, originalFileName))
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", fileInfo.Size()))

		// Stream the file
		if _, err := io.Copy(w, file); err != nil {
			debug.Error("Failed to stream original hashlist file: %v", err)
		} else {
			debug.Info("Successfully streamed original hashlist %d (%s) to agent", hashlistID, originalFileName)
		}
	}).Methods(http.MethodGet)

	// Add client potfile download route for agents
	clientPotfileRepo := repository.NewClientPotfileRepository(dbWrapper)
	clientPotfileRouter := r.PathPrefix("/api/agent/client-potfiles").Subrouter()
	clientPotfileRouter.Use(api.APIKeyMiddleware(agentService))

	// Handler for /api/agent/client-potfiles/{client_id}
	clientPotfileRouter.HandleFunc("/{client_id}", func(w http.ResponseWriter, r *http.Request) {
		vars := mux.Vars(r)
		clientIDStr := vars["client_id"]

		debug.Info("Client potfile download request from agent: client_id=%s", clientIDStr)

		// Parse client ID
		clientID, err := uuid.Parse(clientIDStr)
		if err != nil {
			debug.Error("Invalid client ID: %s", clientIDStr)
			http.Error(w, "Invalid client ID", http.StatusBadRequest)
			return
		}

		ctx := r.Context()

		// Get client potfile record
		potfile, err := clientPotfileRepo.GetByClientID(ctx, clientID)
		if err != nil {
			debug.Error("Failed to get client potfile for client %s: %v", clientID, err)
			http.Error(w, "Client potfile not found", http.StatusNotFound)
			return
		}

		if potfile == nil {
			debug.Info("No potfile exists for client %s", clientID)
			http.Error(w, "Client potfile not found", http.StatusNotFound)
			return
		}

		debug.Info("Serving client potfile: %s (size=%d, lines=%d)", potfile.FilePath, potfile.FileSize, potfile.LineCount)

		// Check if file exists
		fileInfo, err := os.Stat(potfile.FilePath)
		if err != nil {
			debug.Error("Client potfile file not found: %s", potfile.FilePath)
			http.Error(w, "Client potfile file not found", http.StatusNotFound)
			return
		}

		// Open the file
		file, err := os.Open(potfile.FilePath)
		if err != nil {
			debug.Error("Failed to open client potfile file: %v", err)
			http.Error(w, "Failed to open file", http.StatusInternalServerError)
			return
		}
		defer file.Close()

		// Set response headers
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s_potfile.txt\"", clientID))
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", fileInfo.Size()))

		// Stream the file
		if _, err := io.Copy(w, file); err != nil {
			debug.Error("Failed to stream client potfile file: %v", err)
		} else {
			debug.Info("Successfully streamed client potfile for client %s to agent", clientID)
		}
	}).Methods(http.MethodGet)

	// Add client wordlist download route for agents
	clientWordlistRepo := repository.NewClientWordlistRepository(dbWrapper)
	clientWordlistRouter := r.PathPrefix("/api/agent/client-wordlists").Subrouter()
	clientWordlistRouter.Use(api.APIKeyMiddleware(agentService))

	// Handler for /api/agent/client-wordlists/{wordlist_id}
	clientWordlistRouter.HandleFunc("/{wordlist_id}", func(w http.ResponseWriter, r *http.Request) {
		vars := mux.Vars(r)
		wordlistIDStr := vars["wordlist_id"]

		debug.Info("Client wordlist download request from agent: wordlist_id=%s", wordlistIDStr)

		// Parse wordlist ID
		wordlistID, err := uuid.Parse(wordlistIDStr)
		if err != nil {
			debug.Error("Invalid wordlist ID: %s", wordlistIDStr)
			http.Error(w, "Invalid wordlist ID", http.StatusBadRequest)
			return
		}

		ctx := r.Context()

		// Get wordlist file path
		filePath, err := clientWordlistRepo.GetFilePath(ctx, wordlistID)
		if err != nil {
			debug.Error("Failed to get client wordlist path for %s: %v", wordlistID, err)
			http.Error(w, "Client wordlist not found", http.StatusNotFound)
			return
		}

		debug.Info("Serving client wordlist: %s", filePath)

		// Check if file exists
		fileInfo, err := os.Stat(filePath)
		if err != nil {
			debug.Error("Client wordlist file not found: %s", filePath)
			http.Error(w, "Client wordlist file not found", http.StatusNotFound)
			return
		}

		// Open the file
		file, err := os.Open(filePath)
		if err != nil {
			debug.Error("Failed to open client wordlist file: %v", err)
			http.Error(w, "Failed to open file", http.StatusInternalServerError)
			return
		}
		defer file.Close()

		// Set response headers
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", filepath.Base(filePath)))
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", fileInfo.Size()))

		// Stream the file
		if _, err := io.Copy(w, file); err != nil {
			debug.Error("Failed to stream client wordlist file: %v", err)
		} else {
			debug.Info("Successfully streamed client wordlist %s to agent", wordlistID)
		}
	}).Methods(http.MethodGet)

	debug.Info("Registered file download routes for agents (including hashlists, client potfiles, client wordlists)")
	return nil
}
