/**
 * Type definitions for job-related data structures
 */
import type { EngineId } from './adminJobs';
export type { EngineId };

// Job status enum
export type JobStatus = 'preparing' | 'pending' | 'running' | 'processing' | 'completed' | 'failed' | 'cancelled';

// Job summary for list views
/** Reference to another entity, for links ({id, name}). */
export interface EntityRef {
  id: string;
  name: string;
}

export interface UserRef {
  id: string;
  username: string;
}

export interface JobSummary {
  id: string;
  name: string;
  hashlist_id: number;
  hashlist_name: string;
  preset_job_name?: string; // undefined for custom jobs (no preset)
  status: JobStatus;
  priority: number;
  max_agents: number;
  dispatched_percent: number;
  searched_percent: number;
  cracked_count: number;
  agent_count: number;
  total_speed: number;
  created_at: string;
  updated_at: string;
  completed_at?: string;
  archived_at?: string;
  created_by_username?: string;
  client?: EntityRef;
  preset_job?: EntityRef;
  workflow?: EntityRef;
  created_by?: UserRef;
  error_message?: string;
  // Enhanced chunking fields
  effective_keyspace?: string; // NUMERIC on the backend (base × rules × salts can exceed 2^53); sent as a decimal string
  multiplication_factor?: number;
  base_keyspace?: number;
  processed_keyspace?: string;
  dispatched_keyspace?: string;
  overall_progress_percent: number;
  engine?: EngineId; // cracking engine; an empty/undefined value means hashcat
}

// Pagination information
export interface PaginationInfo {
  page: number;
  page_size: number;
  total: number;
  total_pages: number;
}

// Job detail for detailed views
export interface JobDetail extends JobSummary {
  workflow_id?: string;
  workflow_name?: string;
  client_id?: string;
  client_name?: string;
  hashlist_count: number;
  hashlist_cracked: number;
  tasks?: JobTask[];
  agents?: JobAgent[];
}

// Job execution information
export interface JobExecution {
  id: string;
  preset_job_id: string;
  preset_job_name?: string;
  name?: string;
  hashlist_id: number;
  hashlist_name?: string;
  status: string;
  priority: number;
  max_agents: number;
  processed_keyspace: string;
  attack_mode: number;
  created_by?: string;
  created_at: string;
  started_at?: string;
  completed_at?: string;
  updated_at: string;
  error_message?: string;
  total_hashes?: number;
  cracked_hashes?: number;
  overall_progress_percent?: number;
}

// Job task information
export interface JobTask {
  id: string;
  job_id?: string;
  job_execution_id?: string;
  agent_id?: number;
  increment_layer_id?: string;
  status: 'pending' | 'assigned' | 'running' | 'processing' | 'processing_error' | 'completed' | 'failed' | 'cancelled' | 'reconnect_pending';
  priority?: number;
  chunk_start?: number;
  chunk_end?: number;
  keyspace_start: number;
  keyspace_end: number;
  keyspace_processed: number;
  effective_keyspace_start?: string;
  effective_keyspace_end?: string;
  effective_keyspace_processed?: string;
  benchmark_speed?: number;
  average_speed?: number;
  chunk_duration?: number;
  assigned_agent_id?: string;
  assigned_at?: string;
  started_at?: string;
  cracking_completed_at?: string;
  completed_at?: string;
  last_checkpoint?: string;
  error_message?: string;
  failure_reason?: string;
  crack_count: number;
  expected_crack_count?: number;
  received_crack_count?: number;
  progress_percent?: number;
  detailed_status?: string;
  created_at?: string;
  updated_at?: string;
  retry_count?: number;
}

// Job increment layer status - matches job execution statuses since layers are jobs in their own right
export type JobIncrementLayerStatus =
  | 'pending'
  | 'running'
  | 'paused'
  | 'completed'
  | 'failed'
  | 'cancelled';

// Job increment layer information
export interface JobIncrementLayer {
  id: string;
  job_execution_id: string;
  layer_index: number;
  mask: string;
  status: JobIncrementLayerStatus;
  base_keyspace?: number;
  effective_keyspace?: string; // NUMERIC on the backend (base × rules × salts can exceed 2^53); sent as a decimal string
  processed_keyspace: string;
  dispatched_keyspace: string;
  is_accurate_keyspace: boolean;
  overall_progress_percent: number;
  created_at: string;
  updated_at: string;
}

// Job increment layer with statistics
export interface JobIncrementLayerWithStats extends JobIncrementLayer {
  total_tasks?: number;
  completed_tasks?: number;
  running_tasks?: number;
  failed_tasks?: number;
  crack_count?: number;
}

// Job agent information
export interface JobAgent {
  id: string;
  name: string;
  status: string;
  speed: number;
  last_heartbeat: string;
}

// Job list response
export interface JobListResponse {
  jobs: JobSummary[];
  pagination: PaginationInfo;
  status_counts: Record<string, number>;
}

// Job detail response from API
export interface JobDetailsResponse {
  id: string;
  name: string;
  hashlist_id: number;
  hashlist_name: string;
  status: JobStatus;
  priority: number;
  max_agents: number;
  attack_mode: number;
  effective_keyspace?: string; // NUMERIC on the backend (base × rules × salts can exceed 2^53); sent as a decimal string
  base_keyspace?: number;
  processed_keyspace?: string;
  dispatched_keyspace?: string;
  dispatched_percent: number;
  searched_percent: number;
  cracked_count: number;
  agent_count: number;
  total_speed: number;
  created_at: string;
  started_at?: string;
  cracking_completed_at?: string;
  completed_at?: string;
  updated_at?: string;
  // Cumulative seconds spent running across all segments (survives
  // running->pending->running interrupt/resume). The live current segment is
  // added on top while status === 'running'. See calculateTotalRunningTime.
  accumulated_run_seconds?: number;
  // Start of the current running segment (set while running, absent otherwise);
  // the live segment added to accumulated_run_seconds is measured from here.
  // started_at, by contrast, is the immutable first start.
  running_since?: string;
  error_message?: string;
  tasks: JobTask[];  // All tasks for the job
  tasks_page?: number;
  tasks_per_page?: number;
  total_tasks?: number;
  multiplication_factor?: number;
  overall_progress_percent?: number;
  consecutive_failures?: number;
  wordlist_ids?: string[];
  wordlist_names?: string[];
  rule_ids?: string[];
  rule_names?: string[];
  mask?: string;
  custom_charsets?: Record<string, string> | null;
  /** Binary version pattern (e.g., "default", "7.x", "7.1.x", "7.1.2") */
  binary_version?: string;
  chunk_size_seconds?: number;
  status_updates_enabled?: boolean;
  allow_high_priority_override?: boolean;
  additional_args?: string;
  hash_type?: string;
  engine?: EngineId; // cracking engine; an empty/undefined value means hashcat
  increment_mode?: string;
  increment_min?: number;
  increment_max?: number;
  /** True when this job may rent paid GPU capacity. Off by default. */
  cloud_burst_enabled?: boolean;
  /**
   * True when this job may land on PEER-OPERATED hardware (Vast.ai, RunPod
   * Community), where the machine's owner has root over the container. Off by
   * default and separate from cloud_burst_enabled: without it the job simply
   * does not see peer offers and may still rent secure capacity.
   */
  cloud_allow_community_hosts?: boolean;
  /**
   * Cap on rented instances, separate from max_agents (which governs the
   * shared on-prem pool). null lets the remaining budget decide.
   */
  cloud_max_instances?: number | null;
  /**
   * Why the scheduler or the cloud autoscaler is not acting on this job.
   *
   * Present because a cloud-only deployment has no other channel: every
   * provisioning refusal used to be a server log line, and the per-agent
   * diagnostics view cannot help an operator whose fleet is entirely rented,
   * since it iterates agents and there are none.
   */
  diagnostics?: SchedulingDiagnostic[] | null;
}

/** One deduplicated "why is nothing happening" reason. */
export interface SchedulingDiagnostic {
  id: number;
  scope: string;
  scope_id: string;
  reason_code: string;
  severity: 'info' | 'warning' | 'error' | string;
  detail: string;
  count: number;
  first_seen: string;
  last_seen: string;
}

// Job detail response
export interface JobDetailResponse {
  job: JobDetail;
}

// --- Job cloning (GH #156) ---

/**
 * The custom_job field set of the POST /api/hashlists/{id}/create-job payload,
 * as returned by GET /api/jobs/{id}/clone-source. Field-for-field the shape the
 * create dialog submits, so it can prefill the form directly.
 */
export interface JobCloneSourceCustomJob {
  name: string;
  attack_mode: number;
  wordlist_ids: string[];
  rule_ids: string[];
  mask: string;
  custom_charsets?: Record<string, string> | null;
  custom_charset_file_ids?: Record<string, string> | null;
  priority: number;
  max_agents: number;
  binary_version: string;
  allow_high_priority_override: boolean;
  chunk_size_seconds: number;
  increment_mode: 'off' | 'increment' | 'increment_inverse';
  increment_min?: number;
  increment_max?: number;
  association_wordlist_id?: string;
  hex_charset: boolean;
  additional_args?: string | null;
  cloud_burst_enabled: boolean;
  cloud_max_instances?: number | null;
  cloud_allow_community_hosts: boolean;
  engine: string;
  engine_options?: { john_compute?: string };
}

/** GET /api/jobs/{id}/clone-source response. */
export interface JobCloneSource {
  job_id: string;
  job_name: string;
  /** Where the configuration came from; a preset/workflow job clones as an equivalent custom job. */
  source_kind: 'custom' | 'preset' | 'workflow';
  /** Hashlist context the create dialog needs (its props don't appear on JobSummary). */
  hashlist: {
    id: number;
    name: string;
    hash_type_id: number;
    has_mixed_work_factors: boolean;
    total_hashes: number;
  };
  custom_job: JobCloneSourceCustomJob;
}