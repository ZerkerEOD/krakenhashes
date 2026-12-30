import { useMemo } from 'react';
import { Box, LinearProgress, Tooltip, Typography } from '@mui/material';
import { useTranslation } from 'react-i18next';
import { formatEtaClock } from '../../hooks/useProgressRate';

/**
 * OperationProgress — shared display for long-running operations
 * (hashlist upload ingest, hashlist delete, crack-result ingest).
 *
 * Display-only: this component never mutates job/task/hashlist state. It
 * renders a determinate bar when a positive total is known (percent capped at
 * 100), an indeterminate bar otherwise (unknown totals handled gracefully),
 * plus rate and ETA captions when derivable.
 *
 * largelist-optimization Phase 5.
 */
export interface OperationProgressProps {
  /** Units completed so far (progress.checked). */
  checked?: number | null;
  /** Total units; null/undefined/0 => indeterminate bar, no percent/ETA. */
  total?: number | null;
  /** Observed units/second (client-derived; see useProgressRate). */
  ratePerSecond?: number | null;
  /** Optional label line above the bar (already-translated). */
  label?: React.ReactNode;
  /** Bar height in px (default 6). */
  height?: number;
  /** Unit noun for the rate caption, e.g. "hashes", "cracks", "lines". */
  rateUnit?: string;
}

const clampPercent = (n: number): number => Math.max(0, Math.min(100, n));

export default function OperationProgress({
  checked = null,
  total = null,
  ratePerSecond = null,
  label,
  height = 6,
  rateUnit,
}: OperationProgressProps) {
  const { t } = useTranslation('common');

  const hasTotal = total != null && Number.isFinite(total) && total > 0;
  const percent = useMemo(() => {
    if (!hasTotal || checked == null) {
      return undefined;
    }
    return clampPercent((checked / total!) * 100);
  }, [hasTotal, checked, total]);

  const etaSeconds = useMemo(() => {
    if (!hasTotal || checked == null || !ratePerSecond || ratePerSecond <= 0) {
      return null;
    }
    const remaining = total! - checked;
    if (remaining <= 0) {
      return null;
    }
    return remaining / ratePerSecond;
  }, [hasTotal, checked, total, ratePerSecond]);

  const etaText = formatEtaClock(etaSeconds);

  const rateText =
    ratePerSecond != null && ratePerSecond > 0
      ? rateUnit
        ? `${Math.round(ratePerSecond).toLocaleString()} ${rateUnit}/${t('operationProgress.perSecondShort')}`
        : `${Math.round(ratePerSecond).toLocaleString()}/${t('operationProgress.perSecondShort')}`
      : null;

  const captionParts: string[] = [];
  if (percent !== undefined) {
    captionParts.push(`${Math.round(percent)}%`);
  }
  if (rateText) {
    captionParts.push(rateText);
  }
  if (etaText) {
    captionParts.push(t('operationProgress.eta', { time: etaText }));
  }

  return (
    <Box sx={{ width: '100%' }}>
      {label != null && (
        <Typography variant="caption" color="text.secondary" sx={{ display: 'block', mb: 0.25 }}>
          {label}
        </Typography>
      )}
      <LinearProgress
        variant={percent !== undefined ? 'determinate' : 'indeterminate'}
        value={percent}
        sx={{ height, borderRadius: height / 2 }}
      />
      {captionParts.length > 0 && (
        <Tooltip title={hasTotal && checked != null ? `${checked.toLocaleString()} / ${total!.toLocaleString()}` : ''}>
          <Typography variant="caption" color="text.secondary" sx={{ display: 'block', mt: 0.25 }}>
            {captionParts.join(' · ')}
          </Typography>
        </Tooltip>
      )}
    </Box>
  );
}
