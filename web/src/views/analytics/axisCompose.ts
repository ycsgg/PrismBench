import type { Trial } from '../../types/prism';
import {
  extractHarnessParamName,
  formatAxisLabel,
  formatAxisValueDisplay,
  isHarnessParamAxis,
  orderedAxisKeys,
} from '../../utils/trialFormat';
import { getAxisVal } from './analyticsMetrics';

export const COMPOSITE_KEY_SEP = '\0';
export const COMPOSITE_DISPLAY_SEP = ' × ';

const CORE_AXIS_DISPLAY_NAMES: Record<string, { en: string; zh: string }> = {
  harness: { en: 'Harness', zh: '框架' },
  model: { en: 'Model', zh: '模型' },
  benchmark: { en: 'Benchmark', zh: '题目' },
  prompt: { en: 'Prompt', zh: '提示词' },
  context: { en: 'Context', zh: '上下文' },
  toolset: { en: 'Toolset', zh: '工具集' },
  mcp: { en: 'MCP', zh: 'MCP' },
  net_profile: { en: 'Net Profile', zh: '网络策略' },
  job: { en: 'Experiment', zh: '实验' },
  group_key: { en: 'Full Config', zh: '完整配置' },
  outcome_status: { en: 'Outcome Distribution', zh: '结果状态分布' },
};

const SECONDARY_AXIS_PRIORITY = [
  'prompt',
  'net_profile',
  'context',
  'toolset',
  'mcp',
];

/**
 * Normalizes a single axis string or axis array into a clean deduplicated
 * ordered list, filtering out empty strings and `'none'`.
 */
export function normalizeAxesInput(axes: string | string[]): string[] {
  const raw = Array.isArray(axes) ? axes : [axes];
  const out: string[] = [];
  const seen = new Set<string>();
  for (const ax of raw) {
    if (!ax || ax === 'none' || seen.has(ax)) continue;
    seen.add(ax);
    out.push(ax);
  }
  return out;
}

export function sameAxesList(a: string[], b: string[]): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

/**
 * Formats a human-friendly localized axis name for headers and multi-axis pickers.
 */
export function formatAxisDisplayName(
  axis: string,
  locale: 'en' | 'zh',
  opts?: { withPrefix?: boolean }
): string {
  const known = CORE_AXIS_DISPLAY_NAMES[axis];
  if (known) return known[locale];
  if (isHarnessParamAxis(axis)) {
    const paramName = extractHarnessParamName(axis);
    return opts?.withPrefix ? `Harness: ${paramName}` : paramName;
  }
  return axis;
}

/**
 * Formats a composed axis header title, e.g. `Harness × Model` / `框架 × 模型`.
 */
export function formatCompositeAxisTitle(
  axes: string[],
  locale: 'en' | 'zh',
  opts?: { withPrefix?: boolean; customFormatter?: (axis: string) => string }
): string {
  if (axes.length === 0) return '';
  return axes
    .map((ax) =>
      opts?.customFormatter
        ? opts.customFormatter(ax)
        : formatAxisDisplayName(ax, locale, { withPrefix: opts?.withPrefix })
    )
    .join(COMPOSITE_DISPLAY_SEP);
}

/**
 * Computes a deterministic internal grouping key for 1..N axes on a trial.
 * Uses `getAxisVal(tr, ax)` directly for single-axis selection and joins with
 * `\0` when composing multiple axes.
 */
export function getCompositeAxisKey(
  tr: Trial,
  axes: string[],
  valueGetter: (trial: Trial, axis: string) => string = getAxisVal
): string {
  if (axes.length === 0) return '';
  if (axes.length === 1) return valueGetter(tr, axes[0]);
  return axes.map((ax) => valueGetter(tr, ax)).join(COMPOSITE_KEY_SEP);
}

/**
 * Formats a clean human-readable value label for 1..N composed axes on a trial.
 * - Single axis: returns the raw value (or existing `group_key` expansion if provided).
 * - Multi-axis: joins values with ` × `, gracefully omitting empty `harness_param.*`
 *   values while displaying `—` for missing non-param axes.
 */
export function formatCompositeAxisValue(
  tr: Trial,
  axes: string[],
  locale: 'en' | 'zh',
  opts?: {
    varyingAxes?: string[];
    excludeAxes?: string[];
    baselineLabel?: string;
    valueGetter?: (trial: Trial, axis: string) => string;
    full?: boolean;
    maxItems?: number;
  }
): string {
  const getter = opts?.valueGetter ?? getAxisVal;
  const fmtVal = (axis: string, raw: string) =>
    opts?.full ? raw : formatAxisValueDisplay(axis, raw, { maxItems: opts?.maxItems });

  if (axes.length === 0) {
    return opts?.baselineLabel ?? '—';
  }

  if (axes.length === 1) {
    const ax = axes[0];
    if (ax === 'group_key') {
      if (opts?.varyingAxes) {
        const excludeSet = new Set(opts.excludeAxes ?? []);
        const activeVarying = opts.varyingAxes.filter(
          (vAx) => !excludeSet.has(vAx) && !(isHarnessParamAxis(vAx) && !tr.axes?.[vAx])
        );
        if (activeVarying.length === 0) {
          return opts.baselineLabel ?? (tr.group_key || 'default');
        }
        return activeVarying
          .map(
            (vAx) =>
              `${formatAxisLabel(vAx, { locale })}=${fmtVal(vAx, tr.axes?.[vAx] || '—')}`
          )
          .join(' · ');
      }
      return tr.group_key || 'default';
    }
    return fmtVal(ax, getter(tr, ax));
  }

  const parts: string[] = [];
  for (const ax of axes) {
    if (isHarnessParamAxis(ax)) {
      const raw = tr.axes?.[ax];
      if (!raw) continue;
      parts.push(raw);
      continue;
    }
    if (ax === 'group_key') {
      parts.push(tr.group_key || 'default');
      continue;
    }
    const val = getter(tr, ax);
    parts.push(val ? fmtVal(ax, val) : '—');
  }

  return parts.length > 0 ? parts.join(COMPOSITE_DISPLAY_SEP) : (opts?.baselineLabel ?? '—');
}

function variesWithinGroups(
  trials: Trial[],
  groupAxes: string[],
  candidateAxis: string
): boolean {
  const seenByGroup = new Map<string, Set<string>>();
  for (const tr of trials) {
    const gk = getCompositeAxisKey(tr, groupAxes);
    let vals = seenByGroup.get(gk);
    if (!vals) {
      vals = new Set<string>();
      seenByGroup.set(gk, vals);
    }
    vals.add(getAxisVal(tr, candidateAxis));
    if (vals.size > 1) return true;
  }
  return false;
}

function sortSecondaryAxes(axes: string[]): string[] {
  const known: string[] = [];
  for (const p of SECONDARY_AXIS_PRIORITY) {
    if (axes.includes(p)) known.push(p);
  }
  const harnessParams = axes.filter((ax) => isHarnessParamAxis(ax)).sort();
  const others = axes
    .filter((ax) => !SECONDARY_AXIS_PRIORITY.includes(ax) && !isHarnessParamAxis(ax))
    .sort();
  return [...known, ...harnessParams, ...others];
}

/**
 * Picks a smart, noise-free default axis composition for row/column/chart grouping.
 *
 * Rules:
 * - Excludes `'benchmark'` and `'group_key'`.
 * - Priority semantic pair: if BOTH `'harness'` and `'model'` vary, returns `['harness', 'model']`.
 * - If one of `'harness'` / `'model'` varies, starts with it and only adds a secondary
 *   non-job config axis if it genuinely varies within groups of the primary axis
 *   (avoiding noise from incidental differences like `toolset` or `job` across harnesses).
 * - If neither `'harness'` nor `'model'` varies, picks the primary varying non-job axis
 *   (plus a second if genuinely varying within groups), or `['job']` when only `'job'` varies.
 * - Falls back to `[fallbackAxis]` (or `['benchmark']` / first available axis / `['model']`).
 */
export function pickSmartPrimaryAxes(
  trials: Trial[],
  varyingAxes: string[],
  fallbackAxis?: string
): string[] {
  const varyingNonBench = varyingAxes.filter(
    (ax) => ax !== 'benchmark' && ax !== 'group_key'
  );

  const hasHarness = varyingNonBench.includes('harness');
  const hasModel = varyingNonBench.includes('model');

  if (hasHarness && hasModel) {
    return ['harness', 'model'];
  }

  if (hasHarness || hasModel) {
    const primary = hasHarness ? 'harness' : 'model';
    const picked = [primary];
    const secondaryCandidates = sortSecondaryAxes(
      varyingNonBench.filter((ax) => ax !== primary && ax !== 'job')
    );
    for (const candidate of secondaryCandidates) {
      if (variesWithinGroups(trials, picked, candidate)) {
        picked.push(candidate);
        break;
      }
    }
    return picked;
  }

  const nonJobVarying = sortSecondaryAxes(
    varyingNonBench.filter((ax) => ax !== 'job')
  );
  if (nonJobVarying.length > 0) {
    const picked = [nonJobVarying[0]];
    for (const candidate of nonJobVarying.slice(1)) {
      if (variesWithinGroups(trials, picked, candidate)) {
        picked.push(candidate);
        break;
      }
    }
    return picked;
  }

  if (varyingNonBench.includes('job')) {
    return ['job'];
  }

  if (fallbackAxis) {
    return [fallbackAxis];
  }

  if (varyingAxes.includes('benchmark')) {
    return ['benchmark'];
  }

  const ordered = orderedAxisKeys(trials);
  return [ordered[0] ?? 'model'];
}
