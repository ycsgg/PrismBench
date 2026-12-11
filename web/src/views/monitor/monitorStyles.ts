import type { DisplayTrialStatus, Trial } from '../../types/prism';
import { getTrialRuntime } from '../../utils/trialRuntime';

export const STATUS_STYLE: Record<DisplayTrialStatus, { badge: string; bar: string }> = {
  passed: {
    badge:
      'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800',
    bar: 'bg-emerald-600',
  },
  evaluated: {
    badge:
      'bg-teal-50 dark:bg-teal-950/60 text-teal-700 dark:text-teal-300 border-teal-200 dark:border-teal-800',
    bar: 'bg-teal-500',
  },
  running: {
    badge:
      'bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 border-blue-200 dark:border-blue-800',
    bar: 'bg-blue-600',
  },
  paused: {
    badge:
      'bg-violet-50 dark:bg-violet-950/60 text-violet-700 dark:text-violet-300 border-violet-200 dark:border-violet-800',
    bar: 'bg-violet-500',
  },
  grading: {
    badge:
      'bg-cyan-50 dark:bg-cyan-950/60 text-cyan-800 dark:text-cyan-300 border-cyan-200 dark:border-cyan-800',
    bar: 'bg-cyan-500',
  },
  pending_evaluation: {
    badge:
      'bg-sky-50 dark:bg-sky-950/50 text-sky-700 dark:text-sky-300 border-sky-200 dark:border-sky-800',
    bar: 'bg-sky-500',
  },
  pending: {
    badge:
      'bg-slate-100 dark:bg-slate-800 text-slate-600 dark:text-slate-300 border-slate-200 dark:border-slate-700',
    bar: 'bg-slate-300 dark:bg-slate-600',
  },
  failed: {
    badge:
      'bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border-amber-200 dark:border-amber-800',
    bar: 'bg-amber-500',
  },
  error: {
    badge:
      'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800',
    bar: 'bg-rose-600',
  },
  cancelled: {
    badge:
      'bg-slate-100 dark:bg-slate-800 text-slate-500 border-slate-200 dark:border-slate-700',
    bar: 'bg-slate-400',
  },
};

export function formatCompactTokens(n: number): string {
  if (n >= 1_000_000_000) return `${(n / 1_000_000_000).toFixed(2)}B`;
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(2)}M`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}K`;
  return String(n);
}

/**
 * Computes live wall-clock duration for a trial, preferring typed
 * `runtime.slice_started_at` (with legacy `extra.slice_started_at` fallback)
 * before falling back to `trial.started_at`.
 */
export function getLiveDurationMs(tr: Trial, nowMs: number): number {
  if (tr.status === 'running' || tr.status === 'grading') {
    const rt = getTrialRuntime(tr);
    if (rt.slice_started_at) {
      const sliceStart = Date.parse(rt.slice_started_at);
      if (!Number.isNaN(sliceStart) && sliceStart > 0) {
        return Math.max(tr.duration_ms || 0, Math.max(0, nowMs - sliceStart));
      }
    }
    if (tr.started_at) {
      const started = Date.parse(tr.started_at);
      if (!Number.isNaN(started) && started > 0) {
        return Math.max(tr.duration_ms || 0, Math.max(0, nowMs - started));
      }
    }
  }
  return tr.duration_ms || 0;
}
