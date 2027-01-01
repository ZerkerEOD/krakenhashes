package processor

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/config"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/repository"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/services"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/debug"
	"github.com/ZerkerEOD/krakenhashes/backend/pkg/hashutils"
	"github.com/google/uuid"
)

// Add a new constant for the status
const HashListStatusReadyWithErrors = "ready_with_errors"

// MalformedNotifier is called when a hashlist hits a parse / read / import
// failure that the operator should know about. Optional — when nil the
// processor simply skips the notification. Wiring lives outside this package
// (routes/api_v1.go and routes/hashlist.go) so the processor stays free of
// the notification subsystem dependency.
type MalformedNotifier func(ctx context.Context, hashlistID int64, hashlistName string, ownerID uuid.UUID, reason string, details map[string]interface{})

// HashlistDBProcessor handles the asynchronous processing of uploaded hashlists, focusing on DB interactions.
type HashlistDBProcessor struct {
	hashlistRepo       *repository.HashListRepository
	hashTypeRepo       *repository.HashTypeRepository
	hashRepo           *repository.HashRepository
	systemSettingsRepo *repository.SystemSettingsRepository
	// invalidHashRepo lets the processor skip line numbers the upload-time
	// validator already flagged as malformed (GitHub issue #38). Optional —
	// when nil the processor reads every line as before.
	invalidHashRepo *repository.InvalidHashRepository
	config          *config.Config
	progressService *services.ProcessingProgressService

	// SetMalformedNotifier wires a callback that fires whenever a hashlist
	// transitions to HashListStatusError because of a parse / read / import
	// failure. Set via SetMalformedNotifier; safe to leave nil.
	malformedNotifier MalformedNotifier

	// precheck runs the cross-type inheritance ONCE per hashlist after the
	// dispatcher drains (moved out of BulkImportHashes for F2: per-batch/per-
	// worker execution was O(batches x workers x listsize) redundant probing
	// with row-lock contention). Optional — when nil the step is skipped and
	// the reconciler eventually back-fills.
	precheck PrecheckInheritor
}

// PrecheckInheritor is the slice of the precheck service the processor needs.
type PrecheckInheritor interface {
	InheritForList(ctx context.Context, hashlistID int64) (int64, error)
}

// SetPrecheckService wires the precheck service used for one-shot cross-type
// inheritance after import. Safe to call after construction; wiring happens
// at startup before any goroutines run.
func (p *HashlistDBProcessor) SetPrecheckService(svc PrecheckInheritor) {
	p.precheck = svc
}

// defaultPrecheck backs instances whose constructor call sites live in files
// this branch may not modify: main.go registers the singleton BEFORE the HTTP
// listeners bind, so every import observes it. Per-instance SetPrecheckService
// (used by tests) still takes precedence.
var defaultPrecheck PrecheckInheritor

// SetDefaultPrecheck registers the process-wide precheck service used by
// HashlistDBProcessor instances that were constructed before wiring (the
// constructors live in master-owned route files). Call once from main.go
// before the listeners bind.
func SetDefaultPrecheck(svc PrecheckInheritor) {
	defaultPrecheck = svc
}

// SetInvalidHashRepo wires the InvalidHashRepository used to look up
// line numbers the validator flagged at upload time. Safe to call after
// construction; thread-safety is not required because the wiring happens at
// startup before any goroutines run.
func (p *HashlistDBProcessor) SetInvalidHashRepo(r *repository.InvalidHashRepository) {
	p.invalidHashRepo = r
}

// SetMalformedNotifier installs the malformed-hashlist callback. Idempotent.
func (p *HashlistDBProcessor) SetMalformedNotifier(n MalformedNotifier) {
	p.malformedNotifier = n
}

// notifyMalformed is the internal dispatch wrapper. It looks up the hashlist
// (cheap — usually already cached) so the notification carries the name and
// owner the operator UI expects.
func (p *HashlistDBProcessor) notifyMalformed(ctx context.Context, hashlistID int64, reason string, details map[string]interface{}) {
	if p.malformedNotifier == nil {
		return
	}
	hashlist, err := p.hashlistRepo.GetByID(ctx, hashlistID)
	if err != nil || hashlist == nil {
		// Still notify with what we have; recipients will see the ID but no
		// name. Better than silent.
		p.malformedNotifier(ctx, hashlistID, "", uuid.Nil, reason, details)
		return
	}
	p.malformedNotifier(ctx, hashlistID, hashlist.Name, hashlist.UserID, reason, details)
}

// NewHashlistDBProcessor creates a new instance of HashlistDBProcessor.
func NewHashlistDBProcessor(
	hashlistRepo *repository.HashListRepository,
	hashTypeRepo *repository.HashTypeRepository,
	hashRepo *repository.HashRepository,
	systemSettingsRepo *repository.SystemSettingsRepository,
	config *config.Config,
	progressService *services.ProcessingProgressService,
) *HashlistDBProcessor {
	return &HashlistDBProcessor{
		hashlistRepo:       hashlistRepo,
		hashTypeRepo:       hashTypeRepo,
		hashRepo:           hashRepo,
		systemSettingsRepo: systemSettingsRepo,
		config:             config,
		progressService:    progressService,
	}
}

// SubmitHashlistForProcessing initiates the background processing for a given hashlist ID.
func (p *HashlistDBProcessor) SubmitHashlistForProcessing(hashlistID int64, filePath string) {
	// Launch the actual processing in a goroutine
	go p.processHashlist(hashlistID, filePath)
}

// processHashlist contains the main logic for reading, processing, and storing hashes from a list.
// hashBatchDispatcher fans parsed hashes across N workers that each call
// BulkImportHashes in their own transaction. Hashes are partitioned by
// fnv(original_hash) % N, so a given original_hash is always handled by the same
// worker: no two workers ever touch the same hash. That keeps the per-batch ON
// CONFLICT dedup and ref_count accounting exactly as correct as the single-threaded
// path and avoids unique-index deadlocks between workers (md5/UUID keys are random,
// so index-leaf contention stays low). With N=1 it is simply the sequential path.
type hashBatchDispatcher struct {
	repo       *repository.HashRepository
	hashlistID int64
	batchSize  int
	chans      []chan *models.Hash
	wg         sync.WaitGroup
	cancel     context.CancelFunc
	cracked    int64 // atomic: BulkImportResult.CrackedInBatch summed across workers
	mu         sync.Mutex
	err        error
}

// newHashBatchDispatcher starts numWorkers goroutines and returns the dispatcher plus
// a derived context that is cancelled the moment any worker fails, so the producer
// stops promptly instead of blocking on a full channel.
func newHashBatchDispatcher(ctx context.Context, repo *repository.HashRepository, hashlistID int64, numWorkers, batchSize int) (*hashBatchDispatcher, context.Context) {
	if numWorkers < 1 {
		numWorkers = 1
	}
	wctx, cancel := context.WithCancel(ctx)
	d := &hashBatchDispatcher{
		repo:       repo,
		hashlistID: hashlistID,
		batchSize:  batchSize,
		chans:      make([]chan *models.Hash, numWorkers),
		cancel:     cancel,
	}
	for i := 0; i < numWorkers; i++ {
		// Buffer one batch so a worker flushing to the DB does not stall the producer.
		d.chans[i] = make(chan *models.Hash, batchSize)
		d.wg.Add(1)
		go d.worker(wctx, d.chans[i])
	}
	return d, wctx
}

func (d *hashBatchDispatcher) worker(ctx context.Context, ch chan *models.Hash) {
	defer d.wg.Done()
	batch := make([]*models.Hash, 0, d.batchSize)
	flush := func() bool {
		if len(batch) == 0 {
			return true
		}
		res, err := d.repo.BulkImportHashes(ctx, batch, d.hashlistID)
		if err != nil {
			d.setErr(err)
			d.cancel()
			return false
		}
		atomic.AddInt64(&d.cracked, res.CrackedInBatch)
		debug.Debug("[Processor:%d] worker imported batch of %d: New=%d, Updated=%d, Associations=%d",
			d.hashlistID, len(batch), res.NewHashes, res.UpdatedHashes, res.Associations)
		batch = batch[:0]
		return true
	}
	for h := range ch {
		batch = append(batch, h)
		if len(batch) >= d.batchSize {
			if !flush() {
				for range ch { // drain so the producer's send unblocks
				}
				return
			}
		}
	}
	flush()
}

// add routes one parsed hash to its owning worker, or returns the first worker error
// (the derived ctx is cancelled then, so this never blocks forever).
func (d *hashBatchDispatcher) add(ctx context.Context, h *models.Hash) error {
	idx := fnvMod(h.OriginalHash, len(d.chans))
	select {
	case d.chans[idx] <- h:
		return nil
	case <-ctx.Done():
		if e := d.getErr(); e != nil {
			return e
		}
		return ctx.Err()
	}
}

// finish closes the channels, waits for every worker to drain and flush its last
// batch, and returns the total cracks seen during import and the first worker error.
// It is safe to call exactly once after the producer stops.
func (d *hashBatchDispatcher) finish() (int64, error) {
	for _, ch := range d.chans {
		close(ch)
	}
	d.wg.Wait()
	d.cancel()
	return atomic.LoadInt64(&d.cracked), d.getErr()
}

func (d *hashBatchDispatcher) setErr(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err == nil {
		d.err = err
	}
}

func (d *hashBatchDispatcher) getErr() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.err
}

// fnvMod returns fnv-1a(s) % n, the worker partition for an original_hash.
func fnvMod(s string, n int) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return int(h.Sum32() % uint32(n))
}

func (p *HashlistDBProcessor) processHashlist(hashlistID int64, filePath string) {
	ctx := context.Background() // Use background context for async task
	debug.Info("Starting background processing for hashlist %d from file: %s", hashlistID, filePath)

	// Get hashlist details
	hashlist, err := p.hashlistRepo.GetByID(ctx, hashlistID)
	if err != nil || hashlist == nil {
		debug.Error("Background task: Failed to get hashlist %d: %v", hashlistID, err)
		if p.progressService != nil {
			p.progressService.FailProcessing(hashlistID, "Failed to get hashlist details")
		}
		return
	}

	if hashlist.Status != models.HashListStatusProcessing {
		debug.Warning("Background task: Hashlist %d status is %s, expected 'processing'. Aborting.", hashlistID, hashlist.Status)
		return
	}
	if filePath == "" {
		p.updateHashlistStatus(ctx, hashlistID, models.HashListStatusError, "File path is missing")
		if p.progressService != nil {
			p.progressService.FailProcessing(hashlistID, "File path is missing")
		}
		p.notifyMalformed(ctx, hashlistID, "File path is missing", map[string]interface{}{"stage": "preflight"})
		return
	}

	// Get hash type info
	hashType, err := p.hashTypeRepo.GetByID(ctx, hashlist.HashTypeID)
	if err != nil || hashType == nil {
		debug.Error("Background task: Failed to get hash type %d for hashlist %d: %v", hashlist.HashTypeID, hashlistID, err)
		p.updateHashlistStatus(ctx, hashlistID, models.HashListStatusError, "Invalid hash type")
		if p.progressService != nil {
			p.progressService.FailProcessing(hashlistID, "Invalid hash type")
		}
		p.notifyMalformed(ctx, hashlistID, "Invalid hash type", map[string]interface{}{"hash_type_id": hashlist.HashTypeID, "stage": "preflight"})
		return
	}

	// Open the file
	file, err := os.Open(filePath)
	if err != nil {
		debug.Error("Background task: Failed to open file %s for hashlist %d: %v", filePath, hashlistID, err)
		p.updateHashlistStatus(ctx, hashlistID, models.HashListStatusError, "Failed to open hashlist file")
		if p.progressService != nil {
			p.progressService.FailProcessing(hashlistID, "Failed to open hashlist file")
		}
		p.notifyMalformed(ctx, hashlistID, "Failed to open hashlist file", map[string]interface{}{"stage": "open"})
		return
	}
	defer file.Close()

	// Count actual lines for accurate progress tracking
	debug.Info("[Processor:%d] Counting lines in file...", hashlistID)
	lineCount, err := countFileLines(filePath)
	if err != nil {
		debug.Warning("[Processor:%d] Failed to count lines, using estimate: %v", hashlistID, err)
		// Fallback to file size estimation
		if fileInfo, statErr := file.Stat(); statErr == nil {
			lineCount = fileInfo.Size() / 50
		}
	}
	if lineCount < 100 {
		lineCount = 100 // Minimum for progress display
	}
	debug.Info("[Processor:%d] File has %d lines", hashlistID, lineCount)

	// Start progress tracking
	if p.progressService != nil {
		p.progressService.StartProcessing(hashlistID, lineCount)
	}

	// --- Process the file line by line ---
	scanner := bufio.NewScanner(file)
	var totalHashes, crackedHashes int64

	// Get configurable batch size + parallel worker count from system settings.
	bulkBatchSize := 100000 // Default
	numWorkers := 1
	if p.systemSettingsRepo != nil {
		if size, err := p.systemSettingsRepo.GetHashlistBulkBatchSize(ctx); err == nil {
			bulkBatchSize = size
		}
		if n, err := p.systemSettingsRepo.GetHashlistIngestWorkers(ctx); err == nil {
			numWorkers = n
		}
	}

	// Fan parsed hashes across numWorkers that each BulkImportHashes in parallel,
	// partitioned by original_hash so dedup + ref_count stay correct (see
	// hashBatchDispatcher). importErr captures the first worker failure.
	dispatcher, dctx := newHashBatchDispatcher(ctx, p.hashRepo, hashlist.ID, numWorkers, bulkBatchSize)
	debug.Info("[Processor:%d] Importing with %d worker(s), batch size %d", hashlistID, numWorkers, bulkBatchSize)
	var importErr error

	lineNumber := 0
	firstLineErrorMsg := ""     // Store the first line processing error
	lineErrorsOccurred := false // Track if any line errors happened

	// Work factor tracking for association attack validation
	var detectedWorkFactors []string
	hasMixedWorkFactors := false

	// valueProcessor, processorFound := p.valueProcessors[hashType.ID] // Removed unused variables

	// Get the needs_processing flag from the fetched hashType
	needsProcessing := hashType.NeedsProcessing

	// Skip-set: line numbers the upload-time validator flagged as invalid
	// (GitHub issue #38). Empty when the upload had no invalid lines or when
	// the validator wasn't wired in.
	var invalidLineSet map[int]struct{}
	if p.invalidHashRepo != nil {
		if s, err := p.invalidHashRepo.LineNumbersByHashlist(ctx, hashlistID); err == nil {
			invalidLineSet = s
			if len(invalidLineSet) > 0 {
				debug.Info("[Processor:%d] Skipping %d lines flagged by upload-time validation", hashlistID, len(invalidLineSet))
			}
		} else {
			debug.Warning("[Processor:%d] Failed to load invalid-line skip set: %v — proceeding without skipping", hashlistID, err)
		}
	}

	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue // Skip empty lines and comments
		}

		// Skip lines the upload-time validator already flagged. We still
		// counted them as "input lines" in hashlists.total_input_lines, but
		// they don't contribute to total_hashes.
		if _, skip := invalidLineSet[lineNumber]; skip {
			continue
		}

		totalHashes++

		// --- New Processing Logic ---
		originalHash := line // Store the raw line
		usernameAndDomain := hashutils.ExtractUsernameAndDomain(originalHash, hashType.ID)
		hashValue := hashutils.ProcessHashIfNeeded(originalHash, hashType.ID, needsProcessing)

		// --- Work Factor Detection for Association Attack Validation ---
		// Check for variable work factor hash types (bcrypt 3200, etc.)
		if hashType.ID == 3200 { // bcrypt
			workFactor := extractBcryptWorkFactor(hashValue)
			if workFactor != "" {
				if len(detectedWorkFactors) == 0 {
					detectedWorkFactors = append(detectedWorkFactors, workFactor)
				} else if detectedWorkFactors[0] != workFactor && !hasMixedWorkFactors {
					hasMixedWorkFactors = true
					debug.Warning("[Processor:%d] Mixed bcrypt work factors detected: first=%s, current=%s at line %d",
						hashlistID, detectedWorkFactors[0], workFactor, lineNumber)
				}
			}
		}

		// Skip blank LM hashes for LM hash type (3000)
		if hashType.ID == 3000 {
			upperHashValue := strings.ToUpper(hashValue)
			if upperHashValue == "AAD3B435B51404EEAAD3B435B51404EE" {
				debug.Debug("[Processor:%d] Line %d: Skipping blank LM hash", hashlistID, lineNumber)
				totalHashes-- // Don't count blank LM hashes
				continue
			}
		}

		// Extract username and domain from result
		var username *string
		var domain *string
		if usernameAndDomain != nil {
			username = usernameAndDomain.Username
			// Normalize (trim + lowercase, drop empty) at this single write
			// chokepoint so every extraction path stores a consistent domain.
			domain = hashutils.NormalizeDomain(usernameAndDomain.Domain)
		}

		// --- End New Processing Logic ---

		// Determine if cracked (e.g., from input format like hash:pass)
		// Note: ProcessHashIfNeeded doesn't handle cracking detection currently.
		// We might need a separate mechanism or refine processing rules.
		// For now, let's assume a simple heuristic for :password suffix if no specific processor modified it.
		var password *string
		isCracked := false
		if hashValue == originalHash { // Only apply suffix check if ProcessHashIfNeeded didn't modify it
			parts := strings.SplitN(originalHash, ":", 2)
			if len(parts) > 1 {
				// Basic check: is the first part potentially the hashValue we expect?
				// This is weak. A better approach might involve hash length/format checks.
				if parts[0] == hashValue { // Check if splitting by ':' gives back the expected hash
					pwd := parts[1]
					password = &pwd
					isCracked = true
				}
				// Else: it might be user:hash or some other format, don't assume crack.
			}
		}

		if isCracked {
			crackedHashes++
		}

		// Create hash model
		hash := &models.Hash{
			ID:           uuid.New(),   // Generate new UUID for potential insert
			HashValue:    hashValue,    // The value to crack (potentially processed)
			OriginalHash: originalHash, // Always store the original line
			Username:     username,     // Store the extracted username (or nil)
			Domain:       domain,       // Store the extracted domain (or nil)
			HashTypeID:   hashlist.HashTypeID,
			IsCracked:    isCracked,  // Mark cracked based on heuristic above
			Password:     password,   // Store potential password from heuristic
			LastUpdated:  time.Now(), // Set initial time
		}
		if err := dispatcher.add(dctx, hash); err != nil {
			importErr = err
			break
		}

		// Log + report progress every 100K lines. Bulk imports run asynchronously
		// in the dispatcher's workers, so progress tracks lines parsed.
		if lineNumber%100000 == 0 {
			debug.Info("[Processor:%d] Parsed %d lines...", hashlistID, lineNumber)
			if p.progressService != nil {
				p.progressService.UpdateProgress(hashlistID, int64(lineNumber), totalHashes)
			}
		}
	}

	// Close the dispatcher: flush every worker's last batch and wait for them all.
	crackedDuringImport, finishErr := dispatcher.finish()
	_ = crackedDuringImport // hashlist cracked count comes from the parse heuristic and is corrected later by SyncCrackedCount
	if importErr == nil {
		importErr = finishErr
	}
	if importErr != nil {
		debug.Error("Background task: Error bulk importing hashes for hashlist %d: %v", hashlistID, importErr)
		p.updateHashlistStatus(ctx, hashlistID, models.HashListStatusError, "Error bulk importing hashes")
		if p.progressService != nil {
			p.progressService.FailProcessing(hashlistID, "Error bulk importing hashes")
		}
		p.notifyMalformed(ctx, hashlistID, "Error bulk importing hashes", map[string]interface{}{
			"stage":     "bulk_import",
			"last_line": lineNumber,
		})
		return
	}

	// Cross-type precheck: ONCE per hashlist, after all workers drained (F2).
	// Adds crack flags only; the authoritative SyncCrackedCount below (runs
	// unconditionally right after) recounts cracked_hashes from the real
	// tables, absorbing both parse-heuristic cracks and these inherits.
	svc := p.precheck
	if svc == nil {
		svc = defaultPrecheck
	}
	if svc != nil {
		if inherited, err := svc.InheritForList(ctx, hashlistID); err != nil {
			// Non-fatal: the reconciler back-fills anything missed.
			debug.Warning("[Processor:%d] cross-type precheck inherit failed: %v", hashlistID, err)
		} else if inherited > 0 {
			debug.Info("[Processor:%d] cross-type precheck inherited %d cracks after import", hashlistID, inherited)
		}
	}

	// Check for scanner errors after loop
	if err := scanner.Err(); err != nil {
		debug.Error("Background task: Error reading file %s for hashlist %d: %v", filePath, hashlistID, err)
		p.updateHashlistStatus(ctx, hashlistID, models.HashListStatusError, "Error reading hashlist file")
		if p.progressService != nil {
			p.progressService.FailProcessing(hashlistID, "Error reading hashlist file")
		}
		p.notifyMalformed(ctx, hashlistID, "Error reading hashlist file (encoding or I/O failure)", map[string]interface{}{
			"stage":     "scan",
			"last_line": lineNumber,
			"detail":    err.Error(),
		})
		return
	}

	debug.Info("Successfully created all hashlist associations for %d", hashlistID)

	// Hashlists are now generated on-demand from database when agents request them
	// No static files are created during processing

	// --- Copy original upload file to standardized location for association attacks ---
	// Association attack mode (-a 9) requires the original hashlist with preserved line order
	// Copy to hashlists/{id}_original.hash for predictable path resolution
	originalHashlistPath := filepath.Join(p.config.DataDir, "hashlists", fmt.Sprintf("%d_original.hash", hashlistID))
	if err := copyFile(filePath, originalHashlistPath); err != nil {
		debug.Error("Failed to copy original hashlist file for association attacks: %v", err)
		// Don't fail processing - association attacks just won't work for this hashlist
	} else {
		debug.Info("Copied original hashlist to %s for association attacks", originalHashlistPath)
		// Clean up the temporary upload file since we've copied it
		if err := os.Remove(filePath); err != nil {
			debug.Warning("Failed to remove temporary upload file %s: %v", filePath, err)
		}
		// Update filePath to the new standardized location
		filePath = originalHashlistPath
	}

	// Determine final status
	finalStatus := models.HashListStatusReady
	if lineErrorsOccurred {
		finalStatus = HashListStatusReadyWithErrors // Use the new status constant
	}

	// Update final hashlist status, counts, file path (for association attacks), and work factor flag
	hashlist.TotalHashes = int(totalHashes)
	hashlist.CrackedHashes = int(crackedHashes) // Note: This counts cracks found *during* ingest heuristic, not pre-cracked ones
	hashlist.Status = finalStatus
	hashlist.ErrorMessage = sql.NullString{String: firstLineErrorMsg, Valid: firstLineErrorMsg != ""}
	hashlist.OriginalFilePath = &filePath // Store for association attacks
	hashlist.HasMixedWorkFactors = hasMixedWorkFactors
	hashlist.UpdatedAt = time.Now()

	// Log work factor warning if detected
	if hasMixedWorkFactors {
		debug.Warning("[Processor:%d] Hashlist has mixed work factors - association attacks will be blocked for this hashlist", hashlistID)
	}

	err = p.hashlistRepo.UpdateStatsStatusAndAssociationFields(ctx, hashlist.ID, int(totalHashes), int(crackedHashes), hashlist.Status, hashlist.ErrorMessage.String, filePath, hasMixedWorkFactors)
	if err != nil {
		debug.Error("Background task: Failed to update final stats/status/path for hashlist %d: %v", hashlistID, err)
		// Status is likely 'processing' still, but processing technically finished.
		// Might need manual intervention or retry logic.
		return
	}

	debug.Info("Successfully processed hashlist %d. Total: %d hashes", hashlistID, totalHashes)

	// Mark processing as complete
	if p.progressService != nil {
		p.progressService.CompleteProcessing(hashlistID, totalHashes)
	}

	// Sync the cracked count to reflect actual state (including pre-cracked hashes)
	if err := p.hashlistRepo.SyncCrackedCount(ctx, hashlistID); err != nil {
		debug.Error("Failed to sync cracked count for hashlist %d: %v", hashlistID, err)
		// Don't fail the entire process, just log the error
	} else {
		debug.Info("Successfully synced cracked count for hashlist %d", hashlistID)
	}

	// Check if this hashlist is linked to another hashlist for LM/NTLM pairing
	linkedHashlist, err := p.hashlistRepo.GetLinkedHashlist(ctx, hashlistID, "lm_ntlm")
	if err != nil {
		debug.Warning("Failed to check for linked hashlist: %v", err)
	} else if linkedHashlist != nil {
		debug.Info("Hashlist %d is linked to hashlist %d (link_type=lm_ntlm), creating individual hash links", hashlistID, linkedHashlist.ID)

		// Determine which is LM (3000) and which is NTLM (1000)
		var lmHashlistID, ntlmHashlistID int64
		if hashlist.HashTypeID == 3000 {
			lmHashlistID = hashlistID
			ntlmHashlistID = linkedHashlist.ID
		} else if hashlist.HashTypeID == 1000 {
			ntlmHashlistID = hashlistID
			lmHashlistID = linkedHashlist.ID
		} else {
			debug.Warning("Linked hashlists are not LM/NTLM (hash_type %d and %d)", hashlist.HashTypeID, linkedHashlist.HashTypeID)
			goto skipLinking
		}

		// Call helper to create hash links
		if err := p.createHashLinksForLMNTLM(ctx, lmHashlistID, ntlmHashlistID); err != nil {
			debug.Error("Failed to create hash links between hashlists %d and %d: %v", lmHashlistID, ntlmHashlistID, err)
		} else {
			debug.Info("Successfully created hash links between LM hashlist %d and NTLM hashlist %d", lmHashlistID, ntlmHashlistID)
		}
	}
skipLinking:
}

// createHashLinksForLMNTLM creates individual hash-to-hash links between LM and NTLM hashlists
func (p *HashlistDBProcessor) createHashLinksForLMNTLM(ctx context.Context, lmHashlistID, ntlmHashlistID int64) error {
	// Get all hashes from both hashlists with username/domain
	lmHashes, err := p.hashRepo.GetAllHashesByHashlistID(ctx, lmHashlistID)
	if err != nil {
		return fmt.Errorf("failed to get LM hashes: %w", err)
	}

	ntlmHashes, err := p.hashRepo.GetAllHashesByHashlistID(ctx, ntlmHashlistID)
	if err != nil {
		return fmt.Errorf("failed to get NTLM hashes: %w", err)
	}

	// Create map: username+domain -> NTLM hash
	ntlmMap := make(map[string]*models.Hash)
	for _, h := range ntlmHashes {
		key := makeUserDomainKey(h.Username, h.Domain)
		ntlmMap[key] = h
	}

	// Match LM hashes to NTLM hashes and build link array
	var hashLinks []struct {
		HashID1  uuid.UUID
		HashID2  uuid.UUID
		LinkType string
	}

	for _, lmHash := range lmHashes {
		key := makeUserDomainKey(lmHash.Username, lmHash.Domain)
		if ntlmHash, found := ntlmMap[key]; found {
			hashLinks = append(hashLinks, struct {
				HashID1  uuid.UUID
				HashID2  uuid.UUID
				LinkType string
			}{
				HashID1:  lmHash.ID,
				HashID2:  ntlmHash.ID,
				LinkType: "lm_ntlm",
			})
		}
	}

	if len(hashLinks) == 0 {
		debug.Warning("No matching username/domain pairs found between LM and NTLM hashlists")
		return nil
	}

	debug.Info("Creating %d hash links between LM hashlist %d and NTLM hashlist %d", len(hashLinks), lmHashlistID, ntlmHashlistID)

	// Call BatchLinkHashes to create links
	return p.hashRepo.BatchLinkHashes(ctx, hashLinks)
}

// makeUserDomainKey creates a consistent key for matching hashes by username and domain
func makeUserDomainKey(username, domain *string) string {
	user := ""
	if username != nil {
		user = *username
	}

	dom := ""
	if domain != nil {
		dom = *domain
	}

	if dom != "" {
		return fmt.Sprintf("%s\\%s", dom, user)
	}
	return user
}

// Helper to update hashlist status (avoids direct repo access from other funcs if needed)
func (p *HashlistDBProcessor) updateHashlistStatus(ctx context.Context, id int64, status string, errMsg string) {
	err := p.hashlistRepo.UpdateStatus(ctx, id, status, errMsg)
	if err != nil {
		debug.Error("Failed to update hashlist %d status to %s: %v", id, status, err)
	}
}

// countFileLines efficiently counts newlines in a file using buffered reading.
// This is much more accurate than file-size estimation for progress tracking.
func countFileLines(filePath string) (int64, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return 0, err
	}
	defer file.Close()

	var count int64
	buf := make([]byte, 64*1024) // 64KB buffer for efficient reading
	lineSep := []byte{'\n'}

	for {
		n, err := file.Read(buf)
		count += int64(bytes.Count(buf[:n], lineSep))
		if err == io.EOF {
			return count, nil
		}
		if err != nil {
			return count, err
		}
	}
}

// extractBcryptWorkFactor extracts the cost parameter from a bcrypt hash.
// Bcrypt format: $2a$XX$... or $2b$XX$... or $2y$XX$... where XX is the cost (04-31).
// Returns the cost as a string (e.g., "10", "12") or empty string if not found.
func extractBcryptWorkFactor(hashValue string) string {
	// bcrypt hashes start with $2a$, $2b$, or $2y$ followed by cost
	if len(hashValue) < 7 {
		return ""
	}

	// Check for valid bcrypt prefix
	if hashValue[0] != '$' || hashValue[1] != '2' {
		return ""
	}

	// Find the second and third '$' to extract cost
	// Format: $2X$CC$hash... where X is a/b/y and CC is cost
	if len(hashValue) > 4 && hashValue[3] == '$' {
		// Extract the two-digit cost between positions 4 and 6
		if len(hashValue) > 6 && hashValue[6] == '$' {
			return hashValue[4:6]
		}
	}

	return ""
}

// copyFile copies a file from src to dst.
// If dst already exists, it will be overwritten.
func copyFile(src, dst string) error {
	sourceFile, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("failed to open source file: %w", err)
	}
	defer sourceFile.Close()

	// Create destination file
	destFile, err := os.Create(dst)
	if err != nil {
		return fmt.Errorf("failed to create destination file: %w", err)
	}
	defer destFile.Close()

	// Copy contents
	if _, err := io.Copy(destFile, sourceFile); err != nil {
		return fmt.Errorf("failed to copy file contents: %w", err)
	}

	// Sync to ensure data is written to disk
	if err := destFile.Sync(); err != nil {
		return fmt.Errorf("failed to sync destination file: %w", err)
	}

	return nil
}
