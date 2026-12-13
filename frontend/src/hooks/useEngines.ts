import { useQuery } from '@tanstack/react-query';
import { qk } from '../services/queryKeys';
import { Engine, getEngines } from '../services/engines';

/**
 * One shared query for cracking-engine availability. Every John affordance in
 * the job/preset/workflow/binary forms branches on `johnEnabled`, which is true
 * only when the backend reports a verified John binary is registered. With no
 * John binary (or the request failing) this is fail-closed: `johnEnabled` is
 * `false` and the forms render exactly as they did before John.
 *
 * Mirrors useSettingsStatus, but is NOT admin-gated: regular users create jobs
 * and must see the same gate. GET /api/engines is readable by any authenticated
 * user.
 */
export const useEngines = () => {
  const query = useQuery({
    queryKey: qk.engines.all,
    queryFn: getEngines,
    staleTime: 60_000,
  });

  const johnEnabled = query.data?.john_enabled ?? false;
  const engines: Engine[] = query.data?.engines ?? [];

  return { ...query, johnEnabled, engines, isLoading: query.isLoading };
};

export default useEngines;
