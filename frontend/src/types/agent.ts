/**
 * Agent types and interfaces for the KrakenHashes frontend.
 * 
 * @packageDocumentation
 */

import { JobTask, JobExecution } from './jobs';

/**
 * Represents a registered agent in the system.
 * 
 * @interface Agent
 * @property {string} id - Unique identifier for the agent (UUID)
 * @property {string} name - Display name of the agent
 * @property {'inactive' | 'active' | 'error'} status - Current agent status
 * @property {string} lastHeartbeat - ISO timestamp of last heartbeat
 * @property {number} createdBy - User ID of agent creator
 * @property {string} createdAt - ISO timestamp of creation
 * @property {string} updatedAt - ISO timestamp of last update
 * @property {AgentMetrics} [metrics] - Optional current metrics
 */
export interface Agent {
    id: string;
    name: string;
    status: 'inactive' | 'active' | 'error' | 'updating';
    lastHeartbeat: string;
    createdBy: {
        id: string;
        username: string;
    };
    version: string;
    hardware: AgentHardware;
    /**
     * Cracking engines this agent advertises (e.g. `["hashcat"]`,
     * `["hashcat","john"]`). Serialized as `capabilities` (JSONB on the agent).
     * Empty or absent means hashcat-only (fail-closed) — display treats it as
     * a single "hashcat" engine.
     */
    capabilities?: string[];
    /**
     * John the Ripper binary version pattern (same syntax as `binaryVersion`,
     * e.g. "default", "1.9.x"). Serialized as `john_binary_version`. Empty when
     * the agent has no John binary.
     */
    john_binary_version?: string;
    /**
     * Version string of the John build the agent probed and reported (e.g.
     * "1.9.0-jumbo-1"). Serialized as `john_version`. Empty when the agent has
     * no John binary / never reported it. Display only — no scheduling gating.
     */
    john_version?: string;
    /**
     * Format names the agent's John build supports (e.g. `["nt","raw-md5"]`),
     * as probed and reported. Serialized as `john_formats`. Empty = none known.
     * Display only.
     */
    john_formats?: string[];
    teams: {
        id: string;
        name: string;
    }[];
    createdAt: string;
    updatedAt: string;
    metrics?: AgentMetrics;
    isEnabled?: boolean;
    ownerId?: string;
    /** Owner's username (JOIN on owner_id); absent for system/ownerless agents. */
    ownerUsername?: string;
    extraParameters?: string;
    /** Binary version pattern (e.g., "default", "7.x", "7.1.x", "7.1.2") */
    binaryVersion?: string;
    /** Auto-update: agent is version-stale but busy; updates when it goes idle */
    updatePending?: boolean;
    /** Auto-update: the version this agent is being updated to */
    targetVersion?: string;
    /** Auto-update: last update failure message (e.g. health-check timeout) */
    updateError?: string;
    metadata?: {
        busy_status?: string;
        current_task_id?: string;
        current_job_id?: string;
        [key: string]: any;
    };
}

/**
 * Represents an agent with its current task information.
 * Used in the dashboard to show agents and their active jobs.
 * 
 * @interface AgentWithTask
 * @extends Agent
 * @property {JobTask} [currentTask] - The current task assigned to this agent
 * @property {JobExecution} [jobExecution] - The job execution for the current task
 */
export interface AgentWithTask extends Agent {
    currentTask?: JobTask;
    jobExecution?: JobExecution;
}

/**
 * Represents real-time metrics data from an agent.
 * 
 * @interface AgentMetrics
 * @property {number} cpuUsage - CPU usage percentage (0-100)
 * @property {number} gpuUsage - GPU usage percentage (0-100)
 * @property {number} gpuTemp - GPU temperature in Celsius
 * @property {number} memoryUsage - Memory usage percentage (0-100)
 * @property {string} timestamp - ISO timestamp of metrics collection
 */
export interface AgentMetrics {
    cpuUsage: number;
    gpuUsage: number;
    gpuTemp: number;
    memoryUsage: number;
    timestamp: string;
}

/**
 * Form data structure for registering a new agent.
 * 
 * @interface AgentRegistrationForm
 * @property {string} name - Desired name for the new agent
 * @property {number} teamId - Team ID to associate with the agent
 * @property {boolean} continuous - Whether the claim code can be used multiple times
 */
export interface AgentRegistrationForm {
    name: string;
    teamId: number;
    continuous: boolean;
}

/**
 * Structure for agent claim codes.
 * 
 * @interface ClaimCode
 * @property {string} code - The generated claim code
 * @property {boolean} continuous - Whether the code can be used multiple times
 * @property {string} createdAt - ISO timestamp of code generation
 */
export interface ClaimCode {
    code: string;
    continuous: boolean;
    createdAt: string;
}

/**
 * Represents hardware information reported by an agent
 */
export interface AgentHardware {
    cpus: {
        model: string;
        cores: number;
        threads: number;
    }[];
    gpus: {
        model: string;
        memory: string;
        driver: string;
    }[];
    networkInterfaces: {
        name: string;
        ipAddress: string;
    }[];
}

/**
 * Represents a runtime option for a device (CUDA, HIP, OpenCL)
 */
export interface RuntimeOption {
    backend: string;
    device_id: number;
    processors: number;
    clock: number;
    memory_total: number;
    memory_free: number;
    pci_address: string;
}

/**
 * Represents a device detected by an agent
 */
export interface AgentDevice {
    id: number;
    agent_id: number;
    device_id: number; // Physical device index (0-based)
    device_name: string;
    device_type: string;
    enabled: boolean;
    runtime_options: RuntimeOption[];
    selected_runtime: string;
    /**
     * OpenCL device number John the Ripper would target for this device. Only a
     * GPU agent running an OpenCL John build reports it; it is absent on
     * hashcat-only agents, on CPU devices, and on agents that have not reported
     * a John OpenCL device list. The agent-detail view renders an em-dash when
     * it is unset, so the display degrades gracefully to empty rather than
     * erroring. Serialized as `john_opencl_device_id` (additive; omitted today).
     */
    john_opencl_device_id?: number | null;
    created_at: string;
    updated_at: string;
}

/**
 * Represents a claim voucher in the system
 */
export interface ClaimVoucher {
    code: string;
    created_by: {
        id: string;
        username: string;
        email: string;
        role: string;
    };
    created_by_id: string;
    is_continuous: boolean;
    is_active: boolean;
    created_at: string;
    updated_at: string;
    used_at?: {
        Time: string;
        Valid: boolean;
    };
    used_by_agent_id?: {
        Int64: number;
        Valid: boolean;
    };
}

/**
 * Represents a binary version available in the system
 */
export interface BinaryVersion {
    id: number;
    binary_type: 'hashcat' | 'john';
    file_name: string;
    is_active: boolean;
    is_default: boolean;
    verification_status: 'pending' | 'verified' | 'failed' | 'deleted';
    created_at: string;
    version?: string;
}

/**
 * Represents a binary version pattern option for dropdown selection.
 * Patterns can be: "default", "7.x", "7.1.x", "7.1.2", etc.
 */
export interface BinaryVersionPattern {
    /** The pattern string (e.g., "default", "7.x", "7.1.x", "7.1.2") */
    pattern: string;
    /** Human-readable display label */
    display: string;
    /** Type of pattern: default, major_wildcard, minor_wildcard, exact */
    type: 'default' | 'major_wildcard' | 'minor_wildcard' | 'exact';
    /** Whether this pattern represents the system default binary */
    isDefault: boolean;
}

/**
 * Response from the /binary/patterns endpoint
 */
export interface BinaryPatternsResponse {
    /** Available version patterns for dropdown */
    patterns: BinaryVersionPattern[];
    /** IDs of binaries that are currently active */
    activeBinaryIds: number[];
    /** ID of the current default binary */
    defaultBinaryId: number | null;
} 
/**
 * Go `sql.NullString` as serialized to JSON.
 */
export interface NullString {
    String: string;
    Valid: boolean;
}

/**
 * Go `sql.NullTime` as serialized to JSON.
 */
export interface NullTime {
    Time: string;
    Valid: boolean;
}

/**
 * A revoked agent as returned by `GET /api/agents/revoked` (admin only).
 *
 * Revoke is a hard, permanent action distinct from "disable": it invalidates
 * the agent's client certificate, severs its connection, and moves it out of
 * the active list while retaining its history. Nullable columns arrive in the
 * Go `sql.Null*` JSON shape (`{ Valid, String/Time }`).
 *
 * @interface RevokedAgent
 */
export interface RevokedAgent {
    id: number;
    name: string;
    status: string;
    version: string;
    /** ISO timestamp of the agent's last heartbeat before revocation. */
    lastHeartbeat: string;
    /** ISO timestamp of agent creation. */
    createdAt: string;
    /** When the agent was revoked (nullable). */
    revokedAt: NullTime;
    /** Serial of the client certificate that was revoked (nullable). */
    clientCertSerial: NullString;
    /** Username of the admin who revoked the agent (nullable). */
    revokedByUsername: NullString;
}
