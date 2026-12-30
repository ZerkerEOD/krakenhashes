/**
 * MigrationGate - startup readiness gate.
 *
 * The backend binds its HTTP listener immediately but reports "not ready" (503 on
 * GET /api/health/ready) while a one-time database migration (the ref_count
 * populate) or the potfile bloom load is still running. This component polls that
 * endpoint and, until the server is ready, shows a migration progress screen
 * instead of mounting the app. It discourages an operator from restarting the
 * server mid-migration by surfacing phase + percent + ETA, and automatically
 * continues to the login screen (by mounting the app) once ready.
 *
 * It is deliberately mounted ABOVE the API-dependent providers so none of their
 * requests fire (and get 503'd) during the migration. It uses a plain fetch (no
 * auth/axios interceptors) so it works before anyone is logged in.
 */
import React, { useCallback, useEffect, useState } from 'react';
import { Alert, Box, LinearProgress, Paper, Stack, Typography } from '@mui/material';

interface ReadyStatus {
  ready: boolean;
  phase?: string;
  phase_label?: string;
  percent?: number;
  elapsed_seconds?: number;
  eta_seconds?: number;
  detail?: string;
  error?: string;
}

interface PollResult {
  ready: boolean;
  reachable: boolean;
  status?: ReadyStatus;
}

const POLL_MS = 2500;

function fmtDuration(sec?: number): string {
  if (sec == null || sec < 0 || !isFinite(sec)) return '';
  const s = Math.floor(sec % 60);
  const m = Math.floor((sec / 60) % 60);
  const h = Math.floor(sec / 3600);
  if (h > 0) return `${h}h ${m}m`;
  if (m > 0) return `${m}m ${s}s`;
  return `${s}s`;
}

const MigrationGate: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const [ready, setReady] = useState(false);
  const [reachable, setReachable] = useState(false);
  const [status, setStatus] = useState<ReadyStatus | undefined>(undefined);

  const poll = useCallback(async (): Promise<PollResult> => {
    try {
      const res = await fetch('/api/health/ready', {
        headers: { Accept: 'application/json' },
        cache: 'no-store',
      });
      if (res.ok) {
        return { ready: true, reachable: true };
      }
      let parsed: ReadyStatus | undefined;
      try {
        parsed = (await res.json()) as ReadyStatus;
      } catch {
        /* non-JSON body (e.g. a plain 502/503 from the proxy) */
      }
      return { ready: false, reachable: !!(parsed && parsed.phase), status: parsed };
    } catch {
      // Backend listener not bound yet (nginx returns 502 / network error).
      return { ready: false, reachable: false };
    }
  }, []);

  useEffect(() => {
    if (ready) return;
    let alive = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const loop = async () => {
      const r = await poll();
      if (!alive) return;
      if (r.ready) {
        setReady(true);
        return;
      }
      setReachable(r.reachable);
      setStatus(r.status);
      timer = setTimeout(loop, POLL_MS);
    };
    loop();
    return () => {
      alive = false;
      if (timer) clearTimeout(timer);
    };
  }, [ready, poll]);

  if (ready) {
    return <>{children}</>;
  }

  const percent = status?.percent ?? 0;
  const determinate = reachable && percent > 0;
  const label = reachable
    ? status?.phase_label || 'Migrating database…'
    : 'Starting server…';
  const eta = status?.eta_seconds;

  return (
    <Box
      sx={{
        minHeight: '100vh',
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'center',
        bgcolor: 'background.default',
        p: 2,
      }}
    >
      <Paper elevation={3} sx={{ p: 4, maxWidth: 540, width: '100%', textAlign: 'center' }}>
        <Typography variant="h5" gutterBottom>
          KrakenHashes is upgrading
        </Typography>
        <Typography variant="body2" color="text.secondary" sx={{ mb: 3 }}>
          A one-time database migration is running. This can take a while on large
          databases. This page continues to the login screen automatically when it
          finishes — you don&apos;t need to do anything.
        </Typography>

        <Box sx={{ mb: 2 }}>
          <LinearProgress
            variant={determinate ? 'determinate' : 'indeterminate'}
            value={determinate ? Math.min(percent, 100) : undefined}
          />
        </Box>

        <Stack spacing={0.5} sx={{ mb: 3 }}>
          <Typography variant="subtitle1">{label}</Typography>
          {determinate && (
            <Typography variant="body2" color="text.secondary">
              {percent.toFixed(1)}%
              {eta != null ? ` · about ${fmtDuration(eta)} remaining` : ''}
            </Typography>
          )}
          {status?.detail && (
            <Typography variant="caption" color="text.secondary">
              {status.detail}
            </Typography>
          )}
          {status?.elapsed_seconds != null && (
            <Typography variant="caption" color="text.secondary">
              Elapsed: {fmtDuration(status.elapsed_seconds)}
            </Typography>
          )}
        </Stack>

        {status?.error ? (
          <Alert severity="error" sx={{ textAlign: 'left' }}>
            Migration error: {status.error}. The server keeps retrying automatically;
            do not restart it unless instructed.
          </Alert>
        ) : (
          <Alert severity="warning" sx={{ textAlign: 'left' }}>
            Do not stop or restart the server while this is running. Interrupting it is
            safe (it resumes), but it will have to pick up where it left off.
          </Alert>
        )}
      </Paper>
    </Box>
  );
};

export default MigrationGate;
