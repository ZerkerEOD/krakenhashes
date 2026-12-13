import { api } from './api';
import { EngineId } from '../types/adminJobs';

/**
 * GET /api/engines — the cracking engines the backend can run jobs with and
 * whether each is currently selectable. Readable by any authenticated user
 * (unlike the admin-only settings-status probe), so the user-facing job forms
 * can gate every John affordance on `john_enabled` without admin access.
 *
 * John has no on/off toggle: `john_enabled` (and john's `enabled`) is true
 * exactly when an active, verified John binary is registered on the backend,
 * computed live per request. Registering or removing a John binary flips it,
 * turning the UI and API on or off together.
 */
export interface Engine {
  id: EngineId;
  name: string;
  enabled: boolean;
}

export interface EnginesResponse {
  john_enabled: boolean;
  engines: Engine[];
}

export const getEngines = async (): Promise<EnginesResponse> => {
  const response = await api.get<EnginesResponse>('/api/engines');
  return response.data;
};
