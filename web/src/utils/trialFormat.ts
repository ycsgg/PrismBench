import type { Trial } from '../types/prism';
import { formatNativeCost, getTrialDisplayStatus } from './apiClient';

export const TRIAL_AXIS_PRIORITY = [
  'harness',
  'benchmark',
  'model',
  'prompt',
  'context',
  'toolset',
  'mcp',
  'net_profile',
];

export function orderedAxisKeys(allTrials: Trial[]): string[] {
  const seen = new Set<string>();
  for (const tr of allTrials) {
    for (const k of Object.keys(tr.axes ?? {})) seen.add(k);
  }
  const rest = Array.from(seen)
    .filter((k) => !TRIAL_AXIS_PRIORITY.includes(k))
    .sort();
  return [...TRIAL_AXIS_PRIORITY.filter((k) => seen.has(k)), ...rest];
}

export function formatWallClock(ms: number | undefined | null): string {
  if (!ms || ms <= 0) return '—';
  const totalSec = ms / 1000;
  if (totalSec < 60) return `${totalSec.toFixed(1)}s`;
  const mins = Math.floor(totalSec / 60);
  const remSec = Math.round(totalSec % 60);
  return remSec === 60 ? `${mins + 1}m 0s` : `${mins}m ${remSec}s`;
}

export function formatTrialOptionLabel(
  tr: Trial,
  allTrials: Trial[],
  fallbackCurrency: string | undefined,
  locale: 'zh' | 'en'
): string {
  const keys = orderedAxisKeys(allTrials);
  const varying = keys.filter((k) => {
    const vals = new Set(allTrials.map((x) => x.axes?.[k] || ''));
    return vals.size > 1;
  });

  const pickedKeys: string[] = [...varying];
  for (const core of ['harness', 'benchmark', 'model']) {
    if (pickedKeys.length >= 4) break;
    if (!pickedKeys.includes(core) && tr.axes?.[core]) {
      pickedKeys.push(core);
    }
  }
  if (pickedKeys.length === 0) {
    for (const k of keys.slice(0, 3)) {
      if (tr.axes?.[k]) pickedKeys.push(k);
    }
  }

  const axisParts = pickedKeys
    .map((k) => tr.axes?.[k])
    .filter((v): v is string => Boolean(v && v !== 'default'));

  const disp = getTrialDisplayStatus(tr);
  const statusMark =
    disp === 'passed'
      ? '✓'
      : disp === 'pending_evaluation'
        ? locale === 'zh'
          ? '◔ 待测评'
          : '◔ Pending Eval'
        : disp === 'error'
          ? '!'
          : disp === 'failed' || disp === 'cancelled'
            ? '✗'
            : '⋯';

  const turnsStr = `${tr.turns ?? 0}${locale === 'zh' ? '轮' : 't'}`;
  const costStr = formatNativeCost(
    tr.cost_native ?? tr.cost_usd,
    tr.currency ?? fallbackCurrency
  );
  const repeatSuffix = tr.repeat_index > 1 ? ` r${tr.repeat_index}` : '';
  const lead = axisParts.length > 0 ? axisParts.join(' · ') : tr.id;

  return `${lead}${repeatSuffix} — ${statusMark} ${turnsStr} · ${costStr} (${tr.id})`;
}

export function formatTracePreviewText(v: unknown): string {
  if (typeof v === 'string') return v;
  if (v === null || v === undefined) return '';
  try {
    return JSON.stringify(v, null, 2);
  } catch {
    return String(v);
  }
}
