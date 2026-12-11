import type { Trial } from '../types/prism';
import { formatNativeCost, getTrialDisplayStatus } from './apiClient';

export const HARNESS_PARAM_AXIS_PREFIX = 'harness_param.';

export function isHarnessParamAxis(axisKey: string): boolean {
  return axisKey.startsWith(HARNESS_PARAM_AXIS_PREFIX);
}

export function extractHarnessParamName(axisKey: string): string {
  return isHarnessParamAxis(axisKey)
    ? axisKey.slice(HARNESS_PARAM_AXIS_PREFIX.length)
    : axisKey;
}

export function formatAxisLabel(
  axisKey: string,
  opts?: { withPrefix?: boolean; locale?: 'zh' | 'en' }
): string {
  if (axisKey === 'job') {
    return opts?.locale === 'zh' ? '实验' : 'Experiment';
  }
  if (isHarnessParamAxis(axisKey)) {
    const paramName = extractHarnessParamName(axisKey);
    return opts?.withPrefix ? `Harness: ${paramName}` : paramName;
  }
  return axisKey;
}

const MULTI_ITEM_PLUS_AXES = new Set(['toolset', 'mcp', 'context', 'prompt']);

/**
 * Formats an axis value compactly for UI display when it represents a `+`-joined
 * multi-item list (such as `toolset`, `mcp`, `context`, `prompt`).
 *
 * - `<= 2` items: unabbreviated (`a + b`)
 * - `> 2` items: compact (`first +N` by default, or `first, second +N` when `maxItems=2`)
 * - Non-list axes or single values: returned unchanged.
 *
 * Always pair with `title={rawValue}` in UI elements so hovering reveals all items.
 */
export function formatAxisValueDisplay(
  axis: string,
  value: string,
  opts?: { maxItems?: number }
): string {
  if (!value || !MULTI_ITEM_PLUS_AXES.has(axis) || !value.includes('+')) {
    return value;
  }
  const items = value
    .split('+')
    .map((part) => part.trim())
    .filter((part) => part.length > 0);
  if (items.length <= 1) return items[0] ?? value;
  if (items.length <= 2) return items.join(' + ');

  const maxItems = Math.max(1, opts?.maxItems ?? 1);
  if (maxItems >= items.length) return items.join(' + ');

  const head = items.slice(0, maxItems);
  const remaining = items.length - maxItems;
  if (maxItems === 1) {
    return `${head[0]} +${remaining}`;
  }
  return `${head.join(', ')} +${remaining}`;
}

export function extractTrialHarnessParams(
  tr: Pick<Trial, 'axes' | 'harness_params'>
): Array<{ key: string; value: string }> {
  const byKey = new Map<string, string>();
  for (const [k, v] of Object.entries(tr.axes ?? {})) {
    if (isHarnessParamAxis(k) && v !== undefined && v !== '') {
      byKey.set(extractHarnessParamName(k), v);
    }
  }
  if (tr.harness_params) {
    for (const [k, v] of Object.entries(tr.harness_params)) {
      if (!byKey.has(k) && v !== undefined) {
        byKey.set(k, String(v));
      }
    }
  }
  return Array.from(byKey.entries())
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([key, value]) => ({ key, value }));
}

export const TRIAL_AXIS_PRIORITY = [
  'harness',
  'benchmark',
  'model',
  'prompt',
  'context',
  'toolset',
  'mcp',
  'net_profile',
  'job',
];

export function orderedAxisKeys(allTrials: Trial[]): string[] {
  const seen = new Set<string>();
  for (const tr of allTrials) {
    for (const k of Object.keys(tr.axes ?? {})) seen.add(k);
  }
  const harnessParams = Array.from(seen)
    .filter((k) => isHarnessParamAxis(k))
    .sort();
  const rest = Array.from(seen)
    .filter((k) => !TRIAL_AXIS_PRIORITY.includes(k) && !isHarnessParamAxis(k))
    .sort();
  const ordered: string[] = [];
  for (const k of TRIAL_AXIS_PRIORITY) {
    if (seen.has(k)) ordered.push(k);
    if (k === 'harness' && harnessParams.length > 0) {
      ordered.push(...harnessParams);
    }
  }
  if (!seen.has('harness') && harnessParams.length > 0) {
    ordered.push(...harnessParams);
  }
  ordered.push(...rest);
  return ordered;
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
  const keys = orderedAxisKeys(allTrials).filter((k) => k !== 'job');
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
    .map((k) => {
      const val = tr.axes?.[k];
      if (!val || val === 'default') return null;
      return isHarnessParamAxis(k) ? `${extractHarnessParamName(k)}=${val}` : val;
    })
    .filter((v): v is string => Boolean(v));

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
  const jobPrefix = tr.axes?.job ? `[${tr.axes.job}] ` : '';
  const lead = axisParts.length > 0 ? axisParts.join(' · ') : tr.id;

  return `${jobPrefix}${lead}${repeatSuffix} — ${statusMark} ${turnsStr} · ${costStr} (${tr.id})`;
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
