package models

import (
	"database/sql"
	"time"

	"github.com/google/uuid"
)

// HashListStatus represents the processing status of a hashlist.
const (
	HashListStatusUploading                  = "uploading"  // Initial state upon upload start
	HashListStatusProcessing                 = "processing" // State while hashes are being processed and added to DB
	HashListStatusReady                      = "ready"      // State when processing is complete and list is usable
	HashListStatusError                      = "error"      // State if an error occurred during processing
	HashListStatusDeleting                   = "deleting"
	HashListStatusReadyWithErrors            = "ready_with_errors"            // Processing finished, but some lines had errors
	HashListStatusAwaitingValidationDecision = "awaiting_validation_decision" // Validation found invalid lines; awaiting user confirm/cancel
	HashListStatusCancelled                  = "cancelled"                    // User cancelled the upload after validation preview
)

// HashList represents a collection of hashes uploaded by a user.
type HashList struct {
	ID                       int64          `json:"id"`                           // Primary key (Changed from UUID)
	Name                     string         `json:"name"`                         // User-defined name for the list
	UserID                   uuid.UUID      `json:"user_id"`                      // FK to users table
	ClientID                 uuid.UUID      `json:"client_id"`                    // Optional FK to clients table (nullable in DB)
	ClientName               *string        `json:"clientName,omitempty"`         // Optional Client Name (from JOIN)
	HashTypeID               int            `json:"hash_type_id"`                 // FK to hash_types table
	TotalHashes              int            `json:"total_hashes"`                 // Total number of hashes in the list
	CrackedHashes            int            `json:"cracked_hashes"`               // Number of hashes found cracked
	Status                   string         `json:"status"`                       // Processing status (uploading, processing, ready, error)
	ErrorMessage             sql.NullString `json:"error_message"`                // Use sql.NullString to handle NULL
	ExcludeFromPotfile       bool           `json:"exclude_from_potfile"`         // Flag to exclude cracked passwords from global potfile
	ExcludeFromClientPotfile bool           `json:"exclude_from_client_potfile"`  // Flag to exclude cracked passwords from client potfile
	OriginalFilePath         *string        `json:"original_file_path,omitempty"` // Path to original uploaded file for association attacks
	HasMixedWorkFactors      bool           `json:"has_mixed_work_factors"`       // Warning flag if hashes have different work factors

	// Validator workflow (GitHub issue #38)
	InvalidCount     int     `json:"invalid_count"`               // Lines that failed validation at upload
	TotalInputLines  int     `json:"total_input_lines"`           // Lines read from the source file (pre-filter)
	ValidationNotice *string `json:"validation_notice,omitempty"` // Non-blocking notice when no validator covered the hash type

	CreatedAt  time.Time  `json:"createdAt"`             // Timestamp of creation - Use camelCase
	UpdatedAt  time.Time  `json:"updatedAt"`             // Timestamp of last update - Use camelCase
	ArchivedAt *time.Time `json:"archived_at,omitempty"` // When the hashlist was archived (NULL = active)

	// Client potfile settings (populated from JOIN when available)
	ClientExcludeFromClientPotfile *bool `json:"client_exclude_from_client_potfile,omitempty"` // Client's exclude_from_client_potfile setting
	ClientExcludeFromGlobalPotfile *bool `json:"client_exclude_from_potfile,omitempty"`        // Client's exclude_from_potfile setting (for global)
	ClientRemoveFromGlobalOnDelete *bool `json:"client_remove_from_global_on_delete"`          // Client's remove_from_global_potfile_on_hashlist_delete setting (null = use system default)
	ClientRemoveFromClientOnDelete *bool `json:"client_remove_from_client_on_delete"`          // Client's remove_from_client_potfile_on_hashlist_delete setting (null = use system default)
	CanRemoveFromGlobalPotfile     bool  `json:"can_remove_from_global_potfile,omitempty"`     // Computed: can this hashlist's cracks be removed from global potfile
	CanRemoveFromClientPotfile     bool  `json:"can_remove_from_client_potfile,omitempty"`     // Computed: can this hashlist's cracks be removed from client potfile
}

// Hash represents a single hash entry in the system.
type Hash struct {
	ID           uuid.UUID  `json:"id"`                   // Primary key
	HashValue    string     `json:"hash_value"`           // The actual hash string to be cracked
	OriginalHash string     `json:"original_hash"`        // The original hash string from the input file
	Username     *string    `json:"username,omitempty"`   // Optional username extracted from the original hash
	Domain       *string    `json:"domain,omitempty"`     // Optional domain extracted from formats like DOMAIN\user or user@domain
	HashTypeID   int        `json:"hash_type_id"`         // FK to hash_types table
	IsCracked    bool       `json:"is_cracked"`           // Flag indicating if the hash is cracked
	Password     *string    `json:"password,omitempty"`   // The cracked password (if is_cracked is true)
	LastUpdated  time.Time  `json:"last_updated"`         // Timestamp of the last update (e.g., when cracked)
	CrackedAt    *time.Time `json:"cracked_at,omitempty"` // When the hash was cracked; set once and never rewritten (nullable for legacy rows)

	// LM hash partial crack status (only populated for hash_type_id 3000)
	IsPartiallyLMCracked bool    `json:"is_partially_lm_cracked"`           // True if only one half of the LM hash is cracked
	LMFirstHalfPassword  *string `json:"lm_first_half_password,omitempty"`  // Password for first 7 chars (if first half cracked)
	LMSecondHalfPassword *string `json:"lm_second_half_password,omitempty"` // Password for second 7 chars (if second half cracked)
}

// HashType represents a type of hash algorithm recognized by the system.
type HashType struct {
	ID              int     `json:"id"`                         // Primary key (e.g., hashcat mode number)
	Name            string  `json:"name"`                       // Common name (e.g., "MD5", "NTLM")
	Description     *string `json:"description,omitempty"`      // Description of the hash type (pointer to handle NULL)
	Example         *string `json:"example,omitempty"`          // Example hash format (pointer to handle NULL)
	NeedsProcessing bool    `json:"needs_processing"`           // Flag if special processing is needed before cracking (e.g., NTLM)
	ProcessingLogic *string `json:"processing_logic,omitempty"` // Description or identifier for the processing logic (pointer to handle NULL)
	IsEnabled       bool    `json:"is_enabled"`                 // Whether this hash type is currently supported/enabled
	Slow            bool    `json:"slow"`                       // Flag indicating if this is a slow hash algorithm (computationally expensive)
	IsSalted        bool    `json:"is_salted"`                  // Whether this hash type uses per-hash salts (affects chunk calculation)

	// John the Ripper mapping. NULL formats mean John cannot crack the type.
	JohnFormat       *string `json:"john_format"`        // John CPU format name (e.g. "nt", "raw-md5")
	JohnOpenCLFormat *string `json:"john_opencl_format"` // John OpenCL format name (e.g. "nt-opencl")
	HashcatSupported bool    `json:"hashcat_supported"`  // False for John-only types (ids >= JohnOnlyHashTypeIDBase)
	JohnInputKind    string  `json:"john_input_kind"`    // Converter id that turns the stored hash into John input ("verbatim" = unchanged)
	JohnMinVersion   *string `json:"john_min_version"`   // Minimum John build version a John format for this type needs (e.g. "1.9.0-jumbo-1"); NULL = no floor. Descriptive only (no gating this pass).
}

// JohnOnlyHashTypeIDBase is the first hash type id of the range reserved for
// John-only hash types. Hash type ids below it are hashcat -m mode numbers; ids
// at or above it are John-only types that have no hashcat mode and must have
// HashcatSupported = false.
const JohnOnlyHashTypeIDBase = 1_000_000

// Client represents a client or engagement associated with hashlists.
type Client struct {
	ID                                      uuid.UUID `json:"id"`                                            // Primary key
	Name                                    string    `json:"name"`                                          // Client name (unique)
	Description                             *string   `json:"description,omitempty"`                         // Optional description (Use pointer for optional field)
	ContactInfo                             *string   `json:"contactInfo,omitempty"`                         // Optional contact information (Use pointer for optional field)
	DataRetentionMonths                     *int      `json:"dataRetentionMonths,omitempty"`                 // Use pointer for nullable INT (Keep forever=0, Use Default=NULL)
	ExcludeFromPotfile                      bool      `json:"exclude_from_potfile"`                          // When true, cracks for this client are NOT added to global potfile
	ExcludeFromClientPotfile                bool      `json:"exclude_from_client_potfile"`                   // When true, cracks for this client are NOT added to client potfile
	RemoveFromGlobalPotfileOnHashlistDelete *bool     `json:"remove_from_global_potfile_on_hashlist_delete"` // NULL=use system default, true=always remove from global potfile, false=never remove
	RemoveFromClientPotfileOnHashlistDelete *bool     `json:"remove_from_client_potfile_on_hashlist_delete"` // NULL=use system default, true=always remove from client potfile, false=never remove
	CreatedAt                               time.Time `json:"createdAt"`                                     // Timestamp of creation
	UpdatedAt                               time.Time `json:"updatedAt"`                                     // Timestamp of last update
	CrackedCount                            *int      `json:"cracked_count,omitempty"`                       // Count of cracked hashes for this client (computed field)
	WordlistCount                           *int      `json:"wordlist_count,omitempty"`                      // Total client wordlists + potfile + association wordlists (computed field)
}

// ClientPotfile represents a client-specific potfile containing cracked passwords.
type ClientPotfile struct {
	ID        int       `json:"id"`
	ClientID  uuid.UUID `json:"client_id"`
	FilePath  string    `json:"file_path"`
	FileSize  int64     `json:"file_size"`
	LineCount int64     `json:"line_count"`
	MD5Hash   string    `json:"md5_hash,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ClientWordlist represents a client-specific wordlist available for any attack mode.
type ClientWordlist struct {
	ID        uuid.UUID `json:"id"`
	ClientID  uuid.UUID `json:"client_id"`
	FilePath  string    `json:"file_path"`
	FileName  string    `json:"file_name"`
	FileSize  int64     `json:"file_size"`
	LineCount int64     `json:"line_count"`
	MD5Hash   string    `json:"md5_hash,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// HashListHash represents the many-to-many relationship between hashlists and hashes.
type HashListHash struct {
	HashlistID int64     `json:"hashlist_id"` // FK to hashlists table (Changed from UUID)
	HashID     uuid.UUID `json:"hash_id"`     // FK to hashes table
}

// HashSearchResult represents the result of searching for a specific hash.
// It includes the hash details and the hashlists it belongs to (for the requesting user).
type HashSearchResult struct {
	Hash
	Hashlists []HashlistInfo `json:"hashlists"` // List of hashlists this hash belongs to
}

// HashlistInfo provides basic info about a hashlist for search results.
type HashlistInfo struct {
	ID   int64  `json:"id"`   // Hashlist ID (Changed from UUID)
	Name string `json:"name"` // Hashlist Name
}

// LinkedHashlistDetection represents the detection results for LM/NTLM hashes
type LinkedHashlistDetection struct {
	HasBothTypes   bool   `json:"has_both_types"`  // Whether file contains both LM and NTLM hashes
	LMCount        int    `json:"lm_count"`        // Count of LM hashes (excluding blank hashes)
	NTLMCount      int    `json:"ntlm_count"`      // Count of NTLM hashes
	BlankLMCount   int    `json:"blank_lm_count"`  // Count of blank LM hashes (AAD3B435B51404EE)
	TotalLines     int    `json:"total_lines"`     // Total lines processed
	SampleLine     string `json:"sample_line"`     // Sample line for format verification
	DetectedFormat string `json:"detected_format"` // Format detected (e.g., "pwdump")
}

// LinkedHashlistCreationRequest represents the request to create linked hashlists
type LinkedHashlistCreationRequest struct {
	Name               string    `json:"name" binding:"required"`
	ClientID           uuid.UUID `json:"client_id"`
	ExcludeFromPotfile bool      `json:"exclude_from_potfile"`
	CreateLinked       bool      `json:"create_linked"`      // Whether to create linked hashlists
	LMHashlistName     string    `json:"lm_hashlist_name"`   // Optional custom name for LM hashlist
	NTLMHashlistName   string    `json:"ntlm_hashlist_name"` // Optional custom name for NTLM hashlist
}

// InvalidHash is a line from a hashlist upload that failed validation. Stored
// in the invalid_hashes table; surfaced to the user via the validation
// preview dialog and consumed by the async processor to know which line
// numbers to skip when committing valid hashes.
type InvalidHash struct {
	ID         int64     `json:"id"`
	HashlistID int64     `json:"hashlist_id"`
	LineNumber int       `json:"line_number"`
	Content    string    `json:"content"`
	Reason     string    `json:"reason"`
	CreatedAt  time.Time `json:"created_at"`
}

// AssociationWordlist represents a wordlist uploaded for association attacks.
// Association wordlists are tied to a specific hashlist (not job) and can be reused
// across multiple jobs with different rules.
type AssociationWordlist struct {
	ID           uuid.UUID `json:"id"`
	HashlistID   int64     `json:"hashlist_id"`
	FilePath     string    `json:"-"` // Internal path, not exposed to API
	FileName     string    `json:"file_name"`
	FileSize     int64     `json:"file_size"`
	LineCount    int64     `json:"line_count"`
	MD5Hash      string    `json:"md5_hash"`
	CreatedAt    time.Time `json:"created_at"`
	HashlistName *string   `json:"hashlist_name,omitempty"` // Parent hashlist name (populated in by-client queries)
}
