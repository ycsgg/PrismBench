import type { MetricValue, MilestoneResult, TraceEvent, Trial } from '../types/prism';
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
  const primaryChip = disp === 'evaluated' ? getTrialPrimaryMetricChip(tr) : null;
  const statusMark =
    disp === 'passed'
      ? '✓'
      : disp === 'evaluated'
        ? primaryChip
          ? `◈ ${primaryChip.text}`
          : locale === 'zh'
            ? '◈ 已评测'
            : '◈ Evaluated'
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

export function formatNumericWithUnit(
  value: number,
  unit?: string,
  opts?: { compact?: boolean }
): string {
  if (!Number.isFinite(value)) return '—';
  const u = (unit ?? '').trim();
  const abs = Math.abs(value);
  let numStr: string;
  if (Number.isInteger(value) && abs < 1_000_000) {
    numStr = String(value);
  } else if (abs >= 1000) {
    numStr = opts?.compact ? value.toFixed(0) : value.toFixed(1);
  } else if (abs >= 10) {
    numStr = opts?.compact ? value.toFixed(1) : value.toFixed(2).replace(/\.?0+$/, '');
  } else if (abs >= 1) {
    numStr = value.toFixed(2).replace(/\.?0+$/, '');
  } else if (abs === 0) {
    numStr = '0';
  } else {
    numStr = value.toPrecision(3).replace(/\.?0+$/, '');
  }
  if (!u) return numStr;
  if (u === '%' || u === 'x' || u === '×') return `${numStr}${u}`;
  if (u === 'ms' || u === 's' || u === 'us' || u === 'ns') return `${numStr}${u}`;
  return `${numStr} ${u}`;
}

export function formatMetricValueDisplay(
  mv: MetricValue | undefined | null,
  opts?: { compact?: boolean }
): string {
  if (!mv) return '—';
  const kind = (mv.kind || '').toLowerCase();
  if (kind === 'bool' || (kind === '' && mv.bool !== undefined)) {
    return mv.bool ? 'true' : 'false';
  }
  if (kind === 'number' || (kind === '' && mv.number !== undefined)) {
    if (typeof mv.number !== 'number' || !Number.isFinite(mv.number)) return '—';
    return formatNumericWithUnit(mv.number, mv.unit, opts);
  }
  if (mv.text !== undefined && mv.text !== '') {
    return mv.text;
  }
  return '—';
}

export function formatActiveElapsedMs(ms: number | undefined | null): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms) || ms < 0) return '—';
  if (ms < 1000) return `${Math.round(ms)}ms`;
  const totalSec = ms / 1000;
  if (totalSec < 60) return `${totalSec.toFixed(1)}s`;
  const mins = Math.floor(totalSec / 60);
  const remSec = Math.round(totalSec % 60);
  if (mins < 60) {
    return remSec === 60 ? `${mins + 1}m 0s` : `${mins}m ${remSec}s`;
  }
  const hrs = Math.floor(mins / 60);
  const remMin = mins % 60;
  return `${hrs}h ${remMin}m`;
}

export function getTrialMilestones(
  trial: Pick<Trial, 'reward' | 'live_milestones'>
): MilestoneResult[] {
  if (trial.reward?.milestones && trial.reward.milestones.length > 0) {
    return trial.reward.milestones;
  }
  return trial.live_milestones ?? [];
}

export interface MilestoneTraceInfo {
  milestoneId?: string;
  label: string;
  group?: string;
  achieved: boolean;
  achievedAtMs?: number;
  achievedCount?: number;
  totalCount?: number;
  progress?: string;
  summary: string;
}

export function formatMilestoneTraceEvent(
  ev: TraceEvent,
  achievedPrefix = 'Milestone achieved'
): MilestoneTraceInfo {
  const extra = ev.extra ?? {};
  const milestoneId =
    typeof extra.milestone_id === 'string' && extra.milestone_id.trim()
      ? extra.milestone_id.trim()
      : undefined;
  const label =
    (typeof extra.label === 'string' && extra.label.trim()) ||
    (typeof ev.detail === 'string' && ev.detail.trim()) ||
    milestoneId ||
    'milestone';
  const group =
    typeof extra.group === 'string' && extra.group.trim() ? extra.group.trim() : undefined;
  const achieved = typeof extra.achieved === 'boolean' ? extra.achieved : true;
  const achievedAtMs =
    typeof extra.achieved_at_ms === 'number' && Number.isFinite(extra.achieved_at_ms)
      ? extra.achieved_at_ms
      : undefined;
  const achievedCount =
    typeof extra.achieved_count === 'number' && Number.isFinite(extra.achieved_count)
      ? extra.achieved_count
      : undefined;
  const totalCount =
    typeof extra.total_count === 'number' && Number.isFinite(extra.total_count)
      ? extra.total_count
      : undefined;
  const progress =
    achievedCount != null && totalCount != null && totalCount > 0
      ? `${achievedCount}/${totalCount}`
      : undefined;
  const summary = `${achievedPrefix}: ${label}${progress ? ` (${progress})` : ''}`;

  return {
    milestoneId,
    label,
    group,
    achieved,
    achievedAtMs,
    achievedCount,
    totalCount,
    progress,
    summary,
  };
}

export function formatMilestoneSummary(milestones: MilestoneResult[] | undefined | null): string {
  if (!milestones || milestones.length === 0) return '';
  const total = milestones.length;
  const achieved = milestones.filter((m) => m.achieved).length;
  const hasValues = milestones.some((m) => typeof m.value === 'number' || typeof m.max_value === 'number');
  if (hasValues) {
    const sumVal = milestones.reduce((s, m) => s + (m.achieved && typeof m.value === 'number' ? m.value : 0), 0);
    const rounded = Number.isInteger(sumVal) ? String(sumVal) : sumVal.toFixed(1).replace(/\.0$/, '');
    return `${achieved}/${total} · ${rounded} pts`;
  }
  return `${achieved}/${total}`;
}

export interface PrimaryMetricChip {
  text: string;
  metricName?: string;
  gateFailed?: boolean;
}

export function getTrialPrimaryMetricChip(trial: Trial): PrimaryMetricChip | null {
  const reward = trial.reward;
  if (!reward || reward.status === 'pending_evaluation') return null;

  const metrics = reward.metrics ?? {};
  const metricEntries = Object.entries(metrics);
  const gateFailed = metricEntries.some(([, mv]) => mv.is_gate && mv.bool === false);

  const primaryName = reward.primary_metric;
  const primaryVal = primaryName ? metrics[primaryName] : undefined;
  const milestoneSummary = formatMilestoneSummary(reward.milestones);

  if (primaryVal && (primaryVal.kind === 'number' || primaryVal.number !== undefined)) {
    const valStr = formatMetricValueDisplay(primaryVal, { compact: true });
    if (reward.milestones && reward.milestones.length > 0) {
      const achieved = reward.milestones.filter((m) => m.achieved).length;
      return {
        text: `${achieved}/${reward.milestones.length} · ${valStr}`,
        metricName: primaryName,
        gateFailed,
      };
    }
    return { text: valStr, metricName: primaryName, gateFailed };
  }

  if (primaryVal && (primaryVal.kind === 'category' || primaryVal.kind === 'text') && primaryVal.text) {
    return { text: primaryVal.text, metricName: primaryName, gateFailed };
  }

  if (milestoneSummary) {
    return { text: milestoneSummary, metricName: 'milestones', gateFailed };
  }

  // Look for first non-gate numeric metric
  const firstNumeric = metricEntries.find(
    ([, mv]) => !mv.is_gate && (mv.kind === 'number' || mv.number !== undefined)
  );
  if (firstNumeric) {
    return {
      text: formatMetricValueDisplay(firstNumeric[1], { compact: true }),
      metricName: firstNumeric[0],
      gateFailed,
    };
  }

  // Look for first categorical metric
  const firstCat = metricEntries.find(([, mv]) => mv.kind === 'category' && mv.text);
  if (firstCat) {
    return { text: firstCat[1].text!, metricName: firstCat[0], gateFailed };
  }

  if (reward.status === 'evaluated' && typeof reward.score === 'number' && Number.isFinite(reward.score)) {
    return { text: formatNumericWithUnit(reward.score, undefined, { compact: true }), gateFailed };
  }

  return null;
}

export function buildTrialEvalTooltip(trial: Trial): string {
  const lines: string[] = [];
  if (trial.axes?.job) {
    lines.push(`${trial.axes.job} · ${trial.id}`);
  } else {
    lines.push(trial.id);
  }
  const reward = trial.reward;
  if (reward) {
    const metrics = reward.metrics ?? {};
    const entries = Object.entries(metrics);
    if (entries.length > 0) {
      for (const [k, mv] of entries) {
        const val = formatMetricValueDisplay(mv);
        const gateTag = mv.is_gate ? ' [gate]' : '';
        const primaryTag = reward.primary_metric === k ? ' ★' : '';
        lines.push(`${k}: ${val}${gateTag}${primaryTag}`);
      }
    }
  }
  const milestones = getTrialMilestones(trial);
  if (milestones.length > 0) {
    lines.push(`milestones: ${formatMilestoneSummary(milestones)}`);
    for (const ms of milestones.slice(0, 8)) {
      const mark = ms.achieved ? '✓' : '○';
      const label = ms.label || ms.id;
      const valStr =
        typeof ms.value === 'number'
          ? ms.max_value != null
            ? ` (${ms.value}/${ms.max_value})`
            : ` (${ms.value})`
          : '';
      const timeStr =
        ms.achieved && ms.achieved_at_ms != null
          ? ` (${formatActiveElapsedMs(ms.achieved_at_ms)})`
          : '';
      lines.push(`  ${mark} ${label}${valStr}${timeStr}`);
    }
    if (milestones.length > 8) {
      lines.push(`  … +${milestones.length - 8} more`);
    }
  }
  return lines.join('\n');
}
