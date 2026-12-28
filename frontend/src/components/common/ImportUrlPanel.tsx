/**
 * ImportUrlPanel — the "Import from URL" tab shared by the wordlist and rule
 * upload dialogs (GH #157).
 *
 * Sends a kick-off request, then polls the status endpoint once per second
 * while the backend import is downloading/processing, driving a progress
 * bar. The caller is notified on completion (including duplicates) and can
 * render extra fields (e.g. type selectors) via children.
 */
import React, { useCallback, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  Box,
  Button,
  CircularProgress,
  LinearProgress,
  Stack,
  TextField,
  Typography,
} from '@mui/material';
import LinkIcon from '@mui/icons-material/Link';
import type { ImportStatus } from '../../types/wordlists';

export interface ImportUrlPanelProps {
  /** Kick off the import; resolves with the import id to poll. */
  onKickOff: (req: {
    url: string;
    name?: string;
    description?: string;
    tags?: string[];
    expected_md5?: string;
    expected_sha256?: string;
  }) => Promise<string>;
  /** Poll the status of a running import. Should abort when signal fires. */
  fetchStatus: (importId: string, signal?: AbortSignal) => Promise<ImportStatus>;
  /** Called once the import reaches a terminal state. */
  onComplete: (status: ImportStatus) => void;
  /** Notifies the parent whenever an import is active (busy). The parent uses
   *  this to block dialog dismissal and tab changes that would unmount the
   *  panel and discard its poll tracking mid-import. */
  onBusyChange?: (busy: boolean) => void;
  /** Optional extra form fields (type selectors etc.), rendered above Name. */
  children?: React.ReactNode;
}

const POLL_INTERVAL_MS = 1000;
// Upper bound on a single status request. The shared API client sets no
// timeout, so without this a stalled GET would hold the serialize guard and
// freeze all further polling. On timeout the underlying request is aborted and
// the poll is treated as a miss, so polling can recover.
const POLL_TIMEOUT_MS = 10000;

export default function ImportUrlPanel({ onKickOff, fetchStatus, onComplete, onBusyChange, children }: ImportUrlPanelProps) {
  const { t } = useTranslation('admin');

  const [url, setUrl] = useState('');
  const [name, setName] = useState('');
  const [description, setDescription] = useState('');
  const [tags, setTags] = useState('');
  const [expectedMd5, setExpectedMd5] = useState('');
  const [expectedSha256, setExpectedSha256] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [status, setStatus] = useState<ImportStatus | null>(null);
  const [importId, setImportId] = useState<string | null>(null);
  const [kickoffError, setKickoffError] = useState<string | null>(null);
  // Set after repeated status-poll failures. This is a retryable *connection*
  // problem, kept separate from a terminal ImportStatus: the server-side import
  // may still be running, so we do not report it as a failed import.
  const [connectionLost, setConnectionLost] = useState(false);

  const activeRef = useRef(false);
  const failuresRef = useRef(0);
  const completedRef = useRef(onComplete);
  const onBusyChangeRef = useRef(onBusyChange);
  // Monotonic token identifying the current import attempt. Incremented on
  // every new submit, on reset, and on unmount so that a late async
  // continuation from a superseded attempt can detect it is stale and avoid
  // mutating state or invoking onComplete for a dialog that has moved on.
  const generationRef = useRef(0);
  // Serializes status requests: a slow request must settle before the next
  // poll fires, so an older in-flight response cannot clobber a newer one.
  const inFlightRef = useRef(false);

  // Keep the callbacks fresh without re-triggering effects.
  useEffect(() => {
    completedRef.current = onComplete;
    onBusyChangeRef.current = onBusyChange;
  }, [onComplete, onBusyChange]);

  // Invalidate any in-flight continuation when the panel unmounts, so a late
  // response cannot call onComplete and close whatever dialog is now shown. Also
  // clear the parent's busy flag so it cannot stay locked after unmount.
  useEffect(() => {
    return () => {
      generationRef.current += 1;
      activeRef.current = false;
      onBusyChangeRef.current?.(false);
    };
  }, []);

  const isActive = status?.state === 'downloading' || status?.state === 'processing';
  // An accepted import is "in progress" from kick-off (importId set) until it
  // reaches a terminal state. This spans the window before the first status
  // read — and a failed first read — where isActive alone would be false and
  // would briefly unlock the dialog mid-import.
  const importInProgress =
    importId !== null && !connectionLost && status?.state !== 'completed' && status?.state !== 'failed';

  // Report busy state so the parent can block dialog dismissal and tab changes
  // while an import is active (closing would unmount the panel and discard its
  // poll tracking, so completion/duplicate would go unreported).
  useEffect(() => {
    onBusyChangeRef.current?.(submitting || importInProgress);
  }, [submitting, importInProgress]);

  const tick = useCallback(async (id: string, generation: number) => {
    // Serialize: skip if a previous status request has not settled yet, so a
    // slow response cannot land after and overwrite a newer one.
    if (inFlightRef.current) {
      return;
    }
    inFlightRef.current = true;
    // Bound the request: on timeout, abort the underlying GET (not just a
    // wrapper promise) so a stalled status request cannot leave connections
    // outstanding or wedge the serialize guard.
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), POLL_TIMEOUT_MS);
    try {
      const s = await fetchStatus(id, controller.signal);
      // Discard the response if this import attempt has been superseded
      // (reset, unmount, or a resubmission started a new generation).
      if (generation !== generationRef.current) {
        return;
      }
      failuresRef.current = 0;
      setConnectionLost(false);
      setStatus(s);
      if ((s.state === 'completed' || s.state === 'failed') && activeRef.current) {
        activeRef.current = false;
        completedRef.current(s);
      }
    } catch {
      if (generation !== generationRef.current) {
        return;
      }
      // A failed status read is a retryable connection error, not evidence the
      // server-side import failed. After several consecutive misses surface a
      // connection warning (which releases the dialog lock so the user is not
      // trapped) but keep polling and keep the import id, so a recovered
      // connection still reports the real terminal result.
      failuresRef.current += 1;
      if (failuresRef.current >= 10) {
        setConnectionLost(true);
      }
    } finally {
      clearTimeout(timeout);
      // Only release the guard for the current attempt. A superseded request
      // (reset/resubmit started a new generation) must not clear a guard the
      // newer in-flight request now owns, or overlapping polls could race and
      // a stale response overwrite a terminal state. Reset clears the guard for
      // the new generation itself.
      if (generation === generationRef.current) {
        inFlightRef.current = false;
      }
    }
  }, [fetchStatus, t]);

  // Poll while an import is in flight. Driven by the accepted import id rather
  // than the first status response, so polling still runs (and retries) even
  // when the first status read fails.
  useEffect(() => {
    if (!importId || !activeRef.current) {
      return;
    }
    const generation = generationRef.current;
    const timer = setInterval(() => {
      if (!activeRef.current || generation !== generationRef.current) {
        return;
      }
      tick(importId, generation);
    }, POLL_INTERVAL_MS);
    return () => clearInterval(timer);
  }, [importId, tick]);

  const handleSubmit = async () => {
    if (!url.trim() || submitting) {
      return;
    }
    // Begin a new attempt generation; this supersedes any prior in-flight
    // request so its late response is discarded.
    const generation = generationRef.current + 1;
    generationRef.current = generation;
    activeRef.current = false;
    failuresRef.current = 0;
    // Clear the in-flight guard for the new generation. A prior request may
    // still be pending (its generation-gated finally will no longer release the
    // guard), so without this the new generation's polls would all be skipped.
    inFlightRef.current = false;
    setSubmitting(true);
    setKickoffError(null);
    setStatus(null);
    setImportId(null);
    setConnectionLost(false);
    try {
      const req: Parameters<typeof onKickOff>[0] = { url: url.trim() };
      if (name.trim()) {
        req.name = name.trim();
      }
      if (description.trim()) {
        req.description = description.trim();
      }
      const tagList = tags.split(',').map((tg) => tg.trim()).filter(Boolean);
      if (tagList.length > 0) {
        req.tags = tagList;
      }
      if (expectedMd5.trim()) {
        req.expected_md5 = expectedMd5.trim();
      }
      if (expectedSha256.trim()) {
        req.expected_sha256 = expectedSha256.trim();
      }
      const id = await onKickOff(req);
      // Abort if a reset/unmount happened while the kick-off was in flight.
      if (generation !== generationRef.current) {
        return;
      }
      activeRef.current = true;
      setImportId(id); // starts the polling effect (retries even if first read fails)
      await tick(id, generation); // first read immediately
    } catch (err: unknown) {
      if (generation !== generationRef.current) {
        return;
      }
      const message =
        (err as { response?: { data?: { error?: string } } })?.response?.data?.error ??
        (err instanceof Error ? err.message : '');
      setKickoffError(message || (t('common.unknownError') as string));
    } finally {
      setSubmitting(false);
    }
  };

  const handleReset = () => {
    // Invalidate any in-flight request/continuation and tear down polling.
    generationRef.current += 1;
    activeRef.current = false;
    inFlightRef.current = false;
    failuresRef.current = 0;
    setImportId(null);
    setStatus(null);
    setConnectionLost(false);
    setKickoffError(null);
    setUrl('');
    setName('');
    setDescription('');
    setTags('');
    setExpectedMd5('');
    setExpectedSha256('');
  };

  return (
    <Stack spacing={2} sx={{ mt: 1 }}>
      <TextField
        label={t('wordlists.dialogs.importUrl.url') as string}
        value={url}
        onChange={(e) => setUrl(e.target.value)}
        fullWidth
        required
        disabled={submitting || isActive}
        placeholder="https://example.com/wordlist.txt"
        onBlur={() => {
          // Convenience: default the display name from the URL basename.
          if (!name.trim() && url.includes('/')) {
            try {
              const base = decodeURIComponent(new URL(url.trim()).pathname.split('/').pop() || '');
              if (base) {
                setName(base.replace(/\.[^.]+$/, '').toLowerCase());
              }
            } catch {
              // not a parseable URL yet; leave name alone
            }
          }
        }}
      />
      {children}
      <TextField
        label={t('wordlists.dialogs.importUrl.name') as string}
        value={name}
        onChange={(e) => setName(e.target.value)}
        fullWidth
        disabled={submitting || isActive}
      />
      <TextField
        label={t('wordlists.dialogs.importUrl.description') as string}
        value={description}
        onChange={(e) => setDescription(e.target.value)}
        fullWidth
        multiline
        rows={2}
        disabled={submitting || isActive}
      />
      <TextField
        label={t('wordlists.dialogs.importUrl.tags') as string}
        value={tags}
        onChange={(e) => setTags(e.target.value)}
        fullWidth
        disabled={submitting || isActive}
        helperText={t('wordlists.dialogs.importUrl.tagsHint') as string}
      />
      <Box sx={{ display: 'flex', gap: 2, flexWrap: 'wrap' }}>
        <TextField
          label={t('wordlists.dialogs.importUrl.expectedMd5') as string}
          value={expectedMd5}
          onChange={(e) => setExpectedMd5(e.target.value)}
          sx={{ flex: 1, minWidth: 220 }}
          disabled={submitting || isActive}
        />
        <TextField
          label={t('wordlists.dialogs.importUrl.expectedSha256') as string}
          value={expectedSha256}
          onChange={(e) => setExpectedSha256(e.target.value)}
          sx={{ flex: 1, minWidth: 220 }}
          disabled={submitting || isActive}
        />
      </Box>

      {kickoffError && (
        <Alert severity="error" onClose={() => setKickoffError(null)}>
          {kickoffError}
        </Alert>
      )}

      {isActive && (
        <Box sx={{ px: 0.5 }}>
          <Typography variant="body2" color="text.secondary" gutterBottom>
            {status?.state === 'processing'
              ? (t('wordlists.dialogs.importUrl.processing') as string)
              : (t('wordlists.dialogs.importUrl.downloading') as string)}
          </Typography>
          {status && status.total_bytes > 0 ? (
            <LinearProgress variant="determinate" value={status.percent} />
          ) : (
            <LinearProgress variant="indeterminate" />
          )}
          {status && status.total_bytes > 0 && (
            <Typography variant="caption" color="text.secondary">
              {`${Math.round(status.percent)}%`}
            </Typography>
          )}
        </Box>
      )}

      {status?.state === 'failed' && (
        <Alert severity="error">{status.error || (t('wordlists.dialogs.importUrl.failed') as string)}</Alert>
      )}

      {connectionLost && status?.state !== 'completed' && status?.state !== 'failed' && (
        <Alert severity="warning">{t('wordlists.dialogs.importUrl.lost') as string}</Alert>
      )}

      <Box sx={{ display: 'flex', gap: 1, justifyContent: 'flex-end', alignItems: 'center' }}>
        {(submitting || importInProgress) && <CircularProgress size={20} />}
        {/* No reset/close while an import is in progress: abandoning it would
            discard poll tracking while the server-side import keeps running.
            The import must reach a terminal state first; Clear stays available
            after a failure. */}
        {!importInProgress && (
          <>
            {(status?.state === 'failed' || connectionLost) && (
              <Button onClick={handleReset} color="inherit">
                {t('wordlists.dialogs.importUrl.clear') as string}
              </Button>
            )}
            <Button
              variant="contained"
              startIcon={<LinkIcon />}
              onClick={handleSubmit}
              disabled={!url.trim() || submitting}
            >
              {t('wordlists.dialogs.importUrl.submit') as string}
            </Button>
          </>
        )}
      </Box>
    </Stack>
  );
}
