// Basic types needed for form data - define here or import if defined elsewhere

/**
 * Cracking engine a job runs on. hashcat is the default/implied engine; "john"
 * only becomes selectable once the backend John gate (`GET /api/engines`
 * `john_enabled`) is on. An empty/undefined engine means hashcat.
 */
export type EngineId = 'hashcat' | 'john';

/** John compute preference (maps to EngineOptions.john_compute). */
export type JohnCompute = 'auto' | 'cpu' | 'opencl';

/**
 * Engine-specific job options. Empty for hashcat jobs. Mirrors the backend
 * models.EngineOptions JSONB payload.
 */
export interface EngineOptions {
  john_compute?: JohnCompute;
  // Note: the John incremental attack is deferred, so no incremental-mode option
  // is carried here yet.
}

export interface WordlistBasic {
  id: number;
  name: string;
}

export interface RuleBasic {
  id: number;
  name: string;
  /** Rule engine ("hashcat", "john", "custom") so forms can filter by engine. */
  rule_type?: string;
}

export interface BinaryVersionBasic {
  id: number; // Keep as int based on backend model
  name: string;
  is_default: boolean; // Whether this is the default binary version
  version?: string; // Semantic version string (e.g., "7.1.2")
  /** Binary engine ("hashcat" or "john") so the UI can filter by engine. */
  binary_type?: string;
}

/**
 * Binary version pattern for dropdown selection
 */
export interface BinaryVersionPattern {
  pattern: string; // e.g., "default", "7.x", "7.1.x", "7.1.2"
  display: string; // Human-readable display
  type: 'default' | 'major_wildcard' | 'minor_wildcard' | 'exact';
  isDefault: boolean;
}

// Corresponds to models.AttackMode
export enum AttackMode {
  Straight = 0,
  Combination = 1,
  BruteForce = 3,
  HybridWordlistMask = 6,
  HybridMaskWordlist = 7,
  Association = 9,
}

// Corresponds to models.PresetJob
export interface PresetJob {
  id: string; // uuid.UUID
  name: string;
  wordlist_ids: string[]; // UUIDs as strings to match backend
  rule_ids: string[]; // UUIDs as strings to match backend
  attack_mode: AttackMode;
  priority: number;
  chunk_size_seconds: number;
  status_updates_enabled: boolean;
  allow_high_priority_override: boolean;
  /** Binary version pattern (e.g., "default", "7.x", "7.1.x", "7.1.2") */
  binary_version: string;
  created_at: string; // ISO 8601 date string
  updated_at: string; // ISO 8601 date string
  binary_version_name?: string; // Optional, resolved display name from pattern
  mask?: string; // Mask pattern for mask-based attack modes
  custom_charsets?: Record<string, string> | null; // Custom charsets: {"1": "?u?d", "3": "?s"}
  custom_charset_file_ids?: Record<string, string> | null; // File charset references: {"1": "uuid", "2": "uuid"}
  custom_charset_files?: Record<string, { id: string; file_path: string; md5: string; byte_count: number }> | null; // Full file charset refs from API
  hex_charset?: boolean; // True if inline charsets use hex encoding
  keyspace?: number | null; // Pre-calculated base keyspace (--keyspace); for -a 0 equals wordlist line count
  effective_keyspace?: string | null; // Calculated keyspace (base x rules x salts) from --total-candidates; decimal string
  is_accurate_keyspace?: boolean; // True when effective_keyspace came from hashcat, not an estimate
  multiplication_factor?: number; // Rule multiplier (effective/base)
  max_agents: number; // Max agents allowed (0 = unlimited)
  increment_mode?: string; // Mask increment mode: off, increment, increment_inverse
  increment_min?: number | null; // Starting mask length
  increment_max?: number | null; // Maximum mask length
  additional_args?: string | null; // Additional hashcat arguments
  /**
   * Opts jobs created from this preset into renting paid GPU capacity. Off by
   * default — nothing bursts to paid capacity by accident.
   */
  cloud_burst_enabled?: boolean;
  /**
   * Opts jobs created from this preset onto PEER-OPERATED hardware (Vast.ai,
   * RunPod Community), where the machine's owner has root over the container.
   * Independent of cloud_burst_enabled: a preset may legitimately burst to
   * SOC 2 capacity while never touching someone else's machine.
   */
  cloud_allow_community_hosts?: boolean;
  /**
   * Caps rented instances, separately from max_agents. max_agents governs the
   * shared on-prem pool (fleet fairness); a rented instance is dedicated to one
   * job and paid for by its client, so it must not consume that budget.
   */
  cloud_max_instances?: number | null;
  /**
   * Cracking engine for jobs created from this preset. Absent/"hashcat" for
   * every pre-John preset; "john" only when the John gate is on.
   */
  engine?: EngineId;
  /** Engine-specific options (empty for hashcat). */
  engine_options?: EngineOptions;
}

// Internal form state type for use in the UI - keeps IDs as numbers
export interface PresetJobFormData {
  name: string;
  wordlist_ids: number[]; // IDs as numbers for form handling
  rule_ids: number[]; // IDs as numbers for form handling
  attack_mode: AttackMode;
  priority: number | string; // Allow string for empty placeholder state
  chunk_size_seconds: number;
  /** Binary version pattern (e.g., "default", "7.x", "7.1.x", "7.1.2") */
  binary_version: string;
  mask?: string; // Mask pattern for mask-based attack modes
  custom_charsets?: Record<string, string> | null; // Custom charsets: {"1": "?u?d", "3": "?s"}
  custom_charset_file_ids?: Record<string, string> | null; // File charset references: {"1": "uuid", "2": "uuid"}
  hex_charset?: boolean; // True if inline charsets use hex encoding
  allow_high_priority_override: boolean;
  max_agents: number;
  increment_mode: string; // Mask increment mode
  increment_min: number | undefined; // Optional, backend applies defaults
  increment_max: number | undefined; // Optional, backend applies defaults
  additional_args: string; // Additional hashcat arguments
  cloud_burst_enabled: boolean;
  cloud_allow_community_hosts: boolean;
  cloud_max_instances: number | undefined;
  /** Selected cracking engine (defaults to "hashcat"). */
  engine: EngineId;
  /** Engine-specific options (empty for hashcat). */
  engine_options: EngineOptions;
}

// API type for create/update operations - using string UUIDs
export type PresetJobApiData = Omit<PresetJob, 'id' | 'created_at' | 'updated_at' | 'binary_version_name' | 'status_updates_enabled'>;

// Corresponds to models.JobWorkflow
export interface JobWorkflow {
  id: string; // uuid.UUID
  name: string;
  created_at: string; // ISO 8601 date string
  updated_at: string; // ISO 8601 date string
  steps?: JobWorkflowStep[]; // Optional, included in GetByID
  step_count?: number; // Number of steps, reported by list endpoints (GH #78)
  /**
   * Distinct engines across the workflow's steps (e.g. ["hashcat", "john"]),
   * populated by the list endpoint via a cheap aggregate so the engine column
   * has data without loading full steps. Empty/absent for stepless or pre-John
   * workflows.
   */
  step_engines?: string[];
  has_high_priority_override?: boolean; // True if any step has high priority override
  loopback_all_eligible?: boolean; // Master loopback toggle (GH #64)
  /**
   * Opts every job created from this workflow into cloud burst, overriding the
   * individual presets. Workflow-level only: a per-step toggle would rent and
   * tear down an instance between steps, paying boot and file sync each time.
   */
  cloud_burst_enabled?: boolean;
}

// Corresponds to models.JobWorkflowStep with PresetJobName always populated
export interface JobWorkflowStep {
  id: number; // int64 in Go
  job_workflow_id: string; // uuid.UUID
  preset_job_id: string; // uuid.UUID
  step_order: number;
  preset_job_name: string; // Always populated when fetched
  preset_job_attack_mode?: AttackMode; // Attack mode of the preset job
  preset_job_priority?: number; // Priority of the preset job
  preset_job_binary_version?: string; // Binary version pattern (e.g., "default", "7.x")
  preset_job_binary_name?: string; // Resolved binary version name for display
  preset_job_wordlist_ids?: string[]; // Wordlist IDs as strings
  preset_job_rule_ids?: string[]; // Rule IDs as strings
  loopback_enabled?: boolean; // Per-step loopback toggle (GH #64)
  /** The step's preset's cracking engine ("hashcat" or "john"); for the engine badge. */
  preset_job_engine?: string;
}

// A loopback step's attack is re-run against the delta only when its mutation is
// separable from the wordlist: straight (0) WITH rules, or a hybrid (6/7) with a mask.
export function isLoopbackEligible(attackMode?: AttackMode, ruleIds?: string[]): boolean {
  switch (attackMode) {
    case AttackMode.Straight:
      return !!ruleIds && ruleIds.length > 0;
    case AttackMode.HybridWordlistMask:
    case AttackMode.HybridMaskWordlist:
      return true;
    default:
      return false;
  }
}

// Corresponds to models.PresetJobBasic - for selection in forms
export interface PresetJobBasic {
  id: string; // uuid.UUID
  name: string;
  allow_high_priority_override?: boolean;
  attack_mode?: AttackMode; // For loopback eligibility (GH #64)
  rule_ids?: string[]; // For loopback eligibility (GH #64)
}

// Form data response for job workflow forms
export interface JobWorkflowFormDataResponse {
  preset_jobs: PresetJobBasic[];
}

// Internal form state for workflow forms
export interface JobWorkflowFormData {
  name: string;
  preset_job_ids: string[]; // Array of preset job UUIDs
  orderedJobs: PresetJobBasic[]; // For UI to manage order
  loopback_all_eligible: boolean; // Master loopback toggle (GH #64)
  loopback_preset_job_ids: string[]; // Preset IDs with per-step loopback enabled
  cloud_burst_enabled: boolean; // Workflow-level cloud burst opt-in
}

// Request type for creating/updating job workflows
export interface CreateWorkflowRequest {
  name: string;
  preset_job_ids: string[]; // Array of preset job UUIDs
  loopback_all_eligible: boolean; // Master loopback toggle (GH #64)
  loopback_preset_job_ids: string[]; // Subset of preset_job_ids with per-step loopback
  // Applies to every step, overriding each preset's own setting.
  cloud_burst_enabled: boolean;
}

// Alias for update, same structure
export type UpdateWorkflowRequest = CreateWorkflowRequest;

// --- Loopback sessions (GH #64) ---
export type LoopbackSessionStatus =
  | 'waiting'
  | 'active'
  | 'completed'
  | 'failed'
  | 'cancelled';
export type LoopbackSourceType = 'workflow' | 'preset' | 'custom';

export interface LoopbackSessionJob {
  id: number;
  session_id: string;
  job_execution_id: string;
  round: number;
  role: 'original' | 'rerun';
  is_mutatable: boolean;
  origin_job_id?: string;
  created_at: string;
  job_name?: string;
  job_status?: string;
}

export interface LoopbackSession {
  id: string;
  hashlist_id: number;
  source_type: LoopbackSourceType;
  source_workflow_id?: string;
  name: string;
  status: LoopbackSessionStatus;
  current_round: number;
  max_rounds: number;
  error_message?: string;
  created_by?: string;
  created_at: string;
  updated_at: string;
  jobs?: LoopbackSessionJob[];
}

// Corresponds to repository.PresetJobFormData
export interface PresetJobFormDataResponse {
  wordlists: WordlistBasic[];
  rules: RuleBasic[];
  binary_versions: BinaryVersionBasic[];
}

// Utility type for PresetJob create/update forms
export type PresetJobInput = Omit<PresetJob, 'id' | 'created_at' | 'updated_at' | 'binary_version_name' | 'status_updates_enabled'> & {
  wordlist_ids: number[] | string[];
  rule_ids: number[] | string[];
  // increment_min/max inherit from PresetJob as number | null | undefined
}; 