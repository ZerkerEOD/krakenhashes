export interface JobAnalyticsFilterOptions {
  attack_modes: { value: number; label: string }[];
  hash_types: { id: number; name: string }[];
  agents: { id: number; name: string }[];
  hashlists: { id: number; name: string }[];
}

export interface JobAnalyticsSummary {
  total_jobs: number;
  completed_jobs: number;
  cancelled_jobs: number;
  failed_jobs: number;
  total_cracks: number;
  average_speed: number;
  total_keyspace_processed: number;
  average_duration_seconds: number;
}

export interface JobAnalyticsEntry {
  id: string;
  name: string;
  attack_mode: number;
  hash_type: number;
  hash_type_name: string;
  effective_keyspace: number;
  status: string;
  priority: number;
  started_at: string | null;
  completed_at: string | null;
  duration_seconds: number | null;
  task_count: number;
  total_cracks: number;
  avg_speed: number;
  max_speed: number;
  unique_agents: number;
  hashlist_id: number;
  hashlist_name: string;
  overall_progress_percent: number;
  engine?: 'hashcat' | 'john'; // cracking engine; an empty/undefined value means hashcat
}

export interface TimelinePoint {
  timestamp: string;
  value: number;
  job_count?: number;
}

export interface TaskSegment {
  task_id: string;
  agent_id: number;
  agent_name: string;
  started_at: string | null;
  completed_at: string | null;
  average_speed: number;
  benchmark_speed: number;
  crack_count: number;
  status: string;
}

export interface SuccessRateEntry {
  display_name: string;
  is_preset: boolean;
  /** Preset job UUID when `is_preset` (omitted otherwise). */
  preset_id?: string;
  preset_name: string;
  attack_mode: number;
  attack_mode_label: string;
  hash_type: number;
  hash_type_name: string;
  wordlist_names: string;
  rule_names: string;
  mask: string;
  increment_mode: string;
  increment_min: number | null;
  increment_max: number | null;
  total_runs: number;
  total_cracks: number;
  total_hashes: number;
  success_rate_percent: number;
  avg_job_duration_seconds: number;
  total_compute_seconds: number;
}

export interface BenchmarkHistoryEntry {
  id: string;
  agent_id: number;
  attack_mode: number;
  hash_type: number;
  salt_count: number | null;
  speed: number;
  success: boolean;
  error_message: string | null;
  recorded_at: string;
}

export interface PaginatedResponse<T> {
  items?: T[];
  jobs?: T[];
  pagination: {
    page: number;
    page_size: number;
    total: number;
    total_pages: number;
  };
}

export interface JobAnalyticsFilterParams {
  date_start?: string;
  date_end?: string;
  attack_mode?: number;
  hash_type?: number;
  agent_id?: number;
  hashlist_id?: number;
  status?: string[];
  min_keyspace?: number;
  max_keyspace?: number;
}
