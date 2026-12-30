import { useEffect, useRef, useState } from 'react';

/**
 * Derives an instantaneous rate (units/second) from successive values of a
 * monotonically increasing counter (e.g. deletion "checked", crack ingestion
 * "received"). Purely client-side: rate comes from poll-to-poll deltas, so no
 * backend timestamp persistence is needed (largelist-optimization Phase 5).
 *
 * Returns the smoothed rate, or null while it cannot be determined yet
 * (fewer than two samples, non-positive interval, or counter regression —
 * e.g. a new phase restarted the count).
 */
export function useProgressRate(
  value: number | null | undefined,
  options?: { smoothingWindow?: number },
): number | null {
  const smoothingWindow = options?.smoothingWindow ?? 3;
  const prevRef = useRef<{ value: number; at: number } | null>(null);
  const samplesRef = useRef<Array<{ dv: number; dt: number }>>([]);
  const [rate, setRate] = useState<number | null>(null);

  useEffect(() => {
    if (value == null || !Number.isFinite(value)) {
      return;
    }
    const now = Date.now();
    const prev = prevRef.current;
    prevRef.current = { value, at: now };

    if (!prev) {
      return; // First sample — need a second to differentiate.
    }

    const dt = (now - prev.at) / 1000;
    const dv = value - prev.value;

    // Ignore hyperfast re-renders and counter regressions (phase resets).
    if (dt < 0.25 || dv < 0) {
      return;
    }

    samplesRef.current.push({ dv, dt });
    if (samplesRef.current.length > smoothingWindow) {
      samplesRef.current.shift();
    }

    const totDV = samplesRef.current.reduce((s, x) => s + x.dv, 0);
    const totDT = samplesRef.current.reduce((s, x) => s + x.dt, 0);
    if (totDT <= 0) {
      return;
    }
    setRate(totDV / totDT);
  }, [value, smoothingWindow]);

  return rate;
}

/**
 * Formats a duration in seconds as a compact clock string (mm:ss, or h:mm:ss
 * when an hour or more is involved). Returns null for non-finite/non-positive
 * input so callers can hide the ETA cleanly.
 */
export function formatEtaClock(seconds: number | null | undefined): string | null {
  if (seconds == null || !Number.isFinite(seconds) || seconds <= 0) {
    return null;
  }
  const total = Math.round(seconds);
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  const pad = (n: number) => String(n).padStart(2, '0');
  if (h > 0) {
    return `${h}:${pad(m)}:${pad(s)}`;
  }
  return `${m}:${pad(s)}`;
}
