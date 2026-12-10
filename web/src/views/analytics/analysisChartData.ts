import type { DisplayTrialStatus, Trial } from '../../types/prism';
import { formatNativeCost, getTrialDisplayStatus } from '../../utils/apiClient';
import { formatAxisLabel, isHarnessParamAxis, orderedAxisKeys } from '../../utils/trialFormat';
import { getAxisVal } from './analyticsMetrics';

export type ChartType = 'bar' | 'line' | 'pie';

export type ChartMetricId =
  | 'pass_rate'
  | 'avg_score'
  | 'passed_count'
  | 'trial_count'
  | 'avg_turns'
  | 'avg_duration_min'
  | 'total_cost'
  | 'avg_cost'
  | 'total_tokens'
  | 'avg_tokens';

export const CHART_METRIC_IDS: ChartMetricId[] = [
  'pass_rate',
  'avg_score',
  'passed_count',
  'trial_count',
  'avg_turns',
  'avg_duration_min',
  'total_cost',
  'avg_cost',
  'total_tokens',
  'avg_tokens',
];

export const ADDITIVE_METRICS: ReadonlySet<ChartMetricId> = new Set([
  'trial_count',
  'passed_count',
  'total_cost',
  'total_tokens',
]);

export const OUTCOME_STATUS_AXIS = 'outcome_status';

export const OUTCOME_STATUS_ORDER: DisplayTrialStatus[] = [
  'passed',
  'failed',
  'error',
  'pending_evaluation',
  'running',
  'grading',
  'paused',
  'pending',
  'cancelled',
];

export const OUTCOME_STATUS_COLORS: Record<DisplayTrialStatus, string> = {
  passed: '#10b981',
  failed: '#f59e0b',
  error: '#f43f5e',
  pending_evaluation: '#0ea5e9',
  running: '#3b82f6',
  grading: '#6366f1',
  paused: '#a855f7',
  pending: '#94a3b8',
  cancelled: '#64748b',
};

export const CHART_SERIES_PALETTE = [
  '#2563eb', // blue-600
  '#10b981', // emerald-500
  '#6366f1', // indigo-500
  '#f59e0b', // amber-500
  '#ec4899', // pink-500
  '#06b6d4', // cyan-500
  '#8b5cf6', // violet-500
  '#f97316', // orange-500
  '#14b8a6', // teal-500
  '#ef4444', // red-500
];

export interface ChartBucketStats {
  value: number;
  trialCount: number;
  passedCount: number;
  validCount: number;
  errorCount: number;
  scoredCount: number;
  hasData: boolean;
}

export interface ChartCategory {
  key: string;
  label: string;
}

export interface ChartSeries {
  key: string;
  label: string;
  color: string;
  points: ChartBucketStats[];
}

export interface ChartDataset {
  categories: ChartCategory[];
  series: ChartSeries[];
  metric: ChartMetricId;
  currency: string;
  isNumericX: boolean;
  maxValue: number;
  minValue: number;
  totalTrials: number;
}

export interface PieSlice {
  key: string;
  label: string;
  color: string;
  value: number;
  share: number;
  stats: ChartBucketStats;
}

export interface PieDataset {
  slices: PieSlice[];
  metric: ChartMetricId;
  currency: string;
  totalValue: number;
  averageValue: number;
  isAdditiveMetric: boolean;
  totalTrials: number;
}

export interface DefaultChartConfig {
  xAxis: string;
  seriesAxis: string;
  metric: ChartMetricId;
}

const NUMERIC_PATTERN = /^[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?$/;

export function parseNumericValue(raw: string): number | null {
  const trimmed = raw.trim();
  if (!trimmed || trimmed === '—') return null;
  if (!NUMERIC_PATTERN.test(trimmed)) return null;
  const num = Number(trimmed);
  return Number.isFinite(num) ? num : null;
}

export function isAllNumericValues(values: string[]): boolean {
  if (values.length === 0) return false;
  return values.every((v) => parseNumericValue(v) !== null);
}

export function sortCategoryKeys(keys: string[], axis: string): { sorted: string[]; isNumeric: boolean } {
  if (axis === OUTCOME_STATUS_AXIS) {
    const orderIdx = new Map<string, number>(
      OUTCOME_STATUS_ORDER.map((st, idx) => [st, idx])
    );
    const sorted = [...keys].sort((a, b) => {
      const ia = orderIdx.get(a) ?? 999;
      const ib = orderIdx.get(b) ?? 999;
      return ia - ib;
    });
    return { sorted, isNumeric: false };
  }

  if (isAllNumericValues(keys)) {
    const sorted = [...keys].sort(
      (a, b) => (parseNumericValue(a) ?? 0) - (parseNumericValue(b) ?? 0)
    );
    return { sorted, isNumeric: true };
  }

  // Keep stable first-seen natural order
  return { sorted: [...keys], isNumeric: false };
}

export function getChartAxisValue(tr: Trial, axis: string): string {
  if (axis === OUTCOME_STATUS_AXIS) {
    return getTrialDisplayStatus(tr);
  }
  return getAxisVal(tr, axis);
}

export function getVaryingAxisKeys(trials: Trial[]): string[] {
  const rawKeys = orderedAxisKeys(trials);
  return rawKeys.filter((ax) => {
    const uniq = new Set(trials.map((tr) => tr.axes?.[ax] || ''));
    return uniq.size > 1;
  });
}

export function getAvailableChartAxes(trials: Trial[], chartType: ChartType): string[] {
  const rawKeys = orderedAxisKeys(trials);
  const varying = getVaryingAxisKeys(trials);
  const varyingNonBench = varying.filter((ax) => ax !== 'benchmark');
  const rest = rawKeys.filter((ax) => !varyingNonBench.includes(ax) && ax !== 'benchmark');

  const out: string[] = [];
  if (chartType === 'pie') {
    out.push(OUTCOME_STATUS_AXIS);
  }
  out.push(...varyingNonBench);
  if (rawKeys.includes('benchmark')) {
    out.push('benchmark');
  }
  if (trials.length > 0) {
    out.push('group_key');
  }
  out.push(...rest);
  return out;
}

export function pickDefaultChartConfig(
  trials: Trial[],
  chartType: ChartType
): DefaultChartConfig {
  const rawKeys = orderedAxisKeys(trials);
  const varying = getVaryingAxisKeys(trials);
  const varyingNonBench = varying.filter((ax) => ax !== 'benchmark');

  if (chartType === 'pie') {
    if (varying.length === 0) {
      return {
        xAxis: OUTCOME_STATUS_AXIS,
        seriesAxis: 'none',
        metric: 'trial_count',
      };
    }
    const xAxis = varyingNonBench[0] ?? varying[0] ?? OUTCOME_STATUS_AXIS;
    return {
      xAxis,
      seriesAxis: 'none',
      metric: 'trial_count',
    };
  }

  // Bar & Line charts
  if (varyingNonBench.length >= 2) {
    // Prefer a numeric varying axis on X (ideal for ablation curves)
    const numericAxis = varyingNonBench.find((ax) => {
      const vals = Array.from(new Set(trials.map((tr) => getAxisVal(tr, ax))));
      return isAllNumericValues(vals);
    });
    const xAxis = numericAxis ?? varyingNonBench[0];
    const candidateSeries = varyingNonBench.find((ax) => ax !== xAxis) ?? 'none';
    const seriesUniq =
      candidateSeries !== 'none'
        ? new Set(trials.map((tr) => getAxisVal(tr, candidateSeries))).size
        : 0;
    return {
      xAxis,
      seriesAxis: seriesUniq > 0 && seriesUniq <= 8 ? candidateSeries : 'none',
      metric: 'pass_rate',
    };
  }

  if (varyingNonBench.length === 1) {
    const nonBench = varyingNonBench[0];
    const hasVaryingBench = varying.includes('benchmark');
    if (hasVaryingBench) {
      const benchCount = new Set(trials.map((tr) => getAxisVal(tr, 'benchmark'))).size;
      const nonBenchVals = Array.from(new Set(trials.map((tr) => getAxisVal(tr, nonBench))));
      const isNumericNonBench = isAllNumericValues(nonBenchVals);
      // If numeric sweep (e.g. auto_compact_window), keep it on X
      if (isNumericNonBench) {
        return {
          xAxis: nonBench,
          seriesAxis: benchCount <= 6 ? 'benchmark' : 'none',
          metric: 'pass_rate',
        };
      }
      // If few benchmarks (<= 6), show grouped/multi-series benchmark comparison cleanly
      if (benchCount <= 6) {
        return {
          xAxis: nonBench,
          seriesAxis: 'benchmark',
          metric: 'pass_rate',
        };
      }
    }
    return {
      xAxis: nonBench,
      seriesAxis: 'none',
      metric: 'pass_rate',
    };
  }

  if (varying.length === 1) {
    return {
      xAxis: varying[0],
      seriesAxis: 'none',
      metric: 'pass_rate',
    };
  }

  return {
    xAxis: rawKeys[0] ?? 'group_key',
    seriesAxis: 'none',
    metric: 'pass_rate',
  };
}

export function formatCategoryDisplayLabel(
  rawKey: string,
  axis: string,
  trials: Trial[],
  varyingAxes: string[],
  opts?: {
    excludeAxis?: string;
    baselineLabel?: string;
    statusLabels?: Partial<Record<DisplayTrialStatus, string>>;
  }
): string {
  if (axis === OUTCOME_STATUS_AXIS) {
    const st = rawKey as DisplayTrialStatus;
    return opts?.statusLabels?.[st] ?? rawKey;
  }
  if (axis === 'group_key') {
    const sample = trials.find((tr) => getAxisVal(tr, 'group_key') === rawKey);
    if (!sample) return rawKey;
    const activeVarying = varyingAxes.filter(
      (ax) => ax !== opts?.excludeAxis && !(isHarnessParamAxis(ax) && !sample.axes?.[ax])
    );
    if (activeVarying.length === 0) {
      return opts?.baselineLabel ?? rawKey;
    }
    return activeVarying
      .map((ax) => `${formatAxisLabel(ax)}=${sample.axes?.[ax] || '—'}`)
      .join(' · ');
  }
  return rawKey;
}

export function computeBucketStats(
  bucketTrials: Trial[],
  metric: ChartMetricId
): ChartBucketStats {
  const trialCount = bucketTrials.length;
  if (trialCount === 0) {
    return {
      value: 0,
      trialCount: 0,
      passedCount: 0,
      validCount: 0,
      errorCount: 0,
      scoredCount: 0,
      hasData: false,
    };
  }

  let passedCount = 0;
  let validCount = 0;
  let errorCount = 0;
  let scoredCount = 0;
  let sumScore = 0;
  let sumTurns = 0;
  let sumDurationMs = 0;
  let sumCost = 0;
  let sumTokens = 0;

  for (const tr of bucketTrials) {
    const disp = getTrialDisplayStatus(tr);
    if (disp === 'passed') {
      passedCount += 1;
      validCount += 1;
    } else if (disp === 'failed') {
      validCount += 1;
    } else if (disp === 'error') {
      errorCount += 1;
    }

    if (
      tr.reward &&
      tr.reward.status !== 'pending_evaluation' &&
      typeof tr.reward.score === 'number' &&
      Number.isFinite(tr.reward.score)
    ) {
      scoredCount += 1;
      sumScore += tr.reward.score;
    }

    sumTurns += tr.turns || 0;
    sumDurationMs += tr.duration_ms || 0;
    sumCost += tr.cost_native ?? tr.cost_usd ?? 0;
    sumTokens += (tr.input_tokens || 0) + (tr.output_tokens || 0);
  }

  let value = 0;
  switch (metric) {
    case 'pass_rate':
      value = validCount > 0 ? (passedCount / validCount) * 100 : 0;
      break;
    case 'avg_score':
      value = scoredCount > 0 ? sumScore / scoredCount : 0;
      break;
    case 'passed_count':
      value = passedCount;
      break;
    case 'trial_count':
      value = trialCount;
      break;
    case 'avg_turns':
      value = sumTurns / trialCount;
      break;
    case 'avg_duration_min':
      value = sumDurationMs / trialCount / 60000;
      break;
    case 'total_cost':
      value = sumCost;
      break;
    case 'avg_cost':
      value = sumCost / trialCount;
      break;
    case 'total_tokens':
      value = sumTokens;
      break;
    case 'avg_tokens':
      value = sumTokens / trialCount;
      break;
  }

  return {
    value,
    trialCount,
    passedCount,
    validCount,
    errorCount,
    scoredCount,
    hasData: true,
  };
}

export function buildChartDataset(params: {
  trials: Trial[];
  xAxis: string;
  seriesAxis: string;
  metric: ChartMetricId;
  fallbackCurrency?: string;
  baselineLabel?: string;
  singleSeriesLabel?: string;
  statusLabels?: Partial<Record<DisplayTrialStatus, string>>;
}): ChartDataset {
  const {
    trials,
    xAxis,
    seriesAxis,
    metric,
    fallbackCurrency,
    baselineLabel,
    singleSeriesLabel = 'All',
    statusLabels,
  } = params;

  const currency =
    trials.find((tr) => tr.currency)?.currency ?? fallbackCurrency ?? 'USD';

  if (trials.length === 0) {
    return {
      categories: [],
      series: [],
      metric,
      currency,
      isNumericX: false,
      maxValue: 0,
      minValue: 0,
      totalTrials: 0,
    };
  }

  const varyingAxes = getVaryingAxisKeys(trials);
  const effectiveSeriesAxis =
    seriesAxis && seriesAxis !== 'none' && seriesAxis !== xAxis ? seriesAxis : 'none';

  // Collect unique X keys in first-seen order
  const rawXKeys: string[] = [];
  const seenX = new Set<string>();
  for (const tr of trials) {
    const xk = getChartAxisValue(tr, xAxis);
    if (!seenX.has(xk)) {
      seenX.add(xk);
      rawXKeys.push(xk);
    }
  }
  const { sorted: sortedXKeys, isNumeric: isNumericX } = sortCategoryKeys(rawXKeys, xAxis);

  const categories: ChartCategory[] = sortedXKeys.map((key) => ({
    key,
    label: formatCategoryDisplayLabel(key, xAxis, trials, varyingAxes, {
      excludeAxis: effectiveSeriesAxis !== 'none' ? effectiveSeriesAxis : undefined,
      baselineLabel,
      statusLabels,
    }),
  }));

  // Collect series keys
  let sortedSeriesKeys: string[];
  if (effectiveSeriesAxis === 'none') {
    sortedSeriesKeys = ['__all__'];
  } else {
    const rawSKeys: string[] = [];
    const seenS = new Set<string>();
    for (const tr of trials) {
      const sk = getChartAxisValue(tr, effectiveSeriesAxis);
      if (!seenS.has(sk)) {
        seenS.add(sk);
        rawSKeys.push(sk);
      }
    }
    sortedSeriesKeys = sortCategoryKeys(rawSKeys, effectiveSeriesAxis).sorted;
  }

  // Group trials into Map<seriesKey, Map<xKey, Trial[]>>
  const buckets = new Map<string, Map<string, Trial[]>>();
  for (const sk of sortedSeriesKeys) {
    buckets.set(sk, new Map<string, Trial[]>());
  }
  for (const tr of trials) {
    const xk = getChartAxisValue(tr, xAxis);
    const sk =
      effectiveSeriesAxis === 'none' ? '__all__' : getChartAxisValue(tr, effectiveSeriesAxis);
    const byX = buckets.get(sk);
    if (!byX) continue;
    const arr = byX.get(xk);
    if (arr) {
      arr.push(tr);
    } else {
      byX.set(xk, [tr]);
    }
  }

  let maxValue = 0;
  let minValue = Number.POSITIVE_INFINITY;

  const series: ChartSeries[] = sortedSeriesKeys.map((sk, idx) => {
    const byX = buckets.get(sk) ?? new Map<string, Trial[]>();
    const points = sortedXKeys.map((xk) => {
      const stats = computeBucketStats(byX.get(xk) ?? [], metric);
      if (stats.hasData) {
        if (stats.value > maxValue) maxValue = stats.value;
        if (stats.value < minValue) minValue = stats.value;
      }
      return stats;
    });

    const label =
      effectiveSeriesAxis === 'none'
        ? singleSeriesLabel
        : formatCategoryDisplayLabel(sk, effectiveSeriesAxis, trials, varyingAxes, {
            excludeAxis: xAxis,
            baselineLabel,
            statusLabels,
          });

    return {
      key: sk,
      label,
      color: CHART_SERIES_PALETTE[idx % CHART_SERIES_PALETTE.length],
      points,
    };
  });

  if (!Number.isFinite(minValue)) minValue = 0;

  return {
    categories,
    series,
    metric,
    currency,
    isNumericX,
    maxValue,
    minValue,
    totalTrials: trials.length,
  };
}

export function buildPieDataset(params: {
  trials: Trial[];
  categoryAxis: string;
  metric: ChartMetricId;
  fallbackCurrency?: string;
  baselineLabel?: string;
  statusLabels?: Partial<Record<DisplayTrialStatus, string>>;
}): PieDataset {
  const { trials, categoryAxis, metric, fallbackCurrency, baselineLabel, statusLabels } = params;

  const currency =
    trials.find((tr) => tr.currency)?.currency ?? fallbackCurrency ?? 'USD';
  const isAdditiveMetric = ADDITIVE_METRICS.has(metric);

  if (trials.length === 0) {
    return {
      slices: [],
      metric,
      currency,
      totalValue: 0,
      averageValue: 0,
      isAdditiveMetric,
      totalTrials: 0,
    };
  }

  const varyingAxes = getVaryingAxisKeys(trials);
  const grouped = new Map<string, Trial[]>();
  const rawKeys: string[] = [];

  for (const tr of trials) {
    const k = getChartAxisValue(tr, categoryAxis);
    const arr = grouped.get(k);
    if (arr) {
      arr.push(tr);
    } else {
      rawKeys.push(k);
      grouped.set(k, [tr]);
    }
  }

  const { sorted } = sortCategoryKeys(rawKeys, categoryAxis);

  const rawSlices = sorted.map((key, idx) => {
    const stats = computeBucketStats(grouped.get(key) ?? [], metric);
    const label = formatCategoryDisplayLabel(key, categoryAxis, trials, varyingAxes, {
      baselineLabel,
      statusLabels,
    });
    const color =
      categoryAxis === OUTCOME_STATUS_AXIS
        ? OUTCOME_STATUS_COLORS[key as DisplayTrialStatus] ??
          CHART_SERIES_PALETTE[idx % CHART_SERIES_PALETTE.length]
        : CHART_SERIES_PALETTE[idx % CHART_SERIES_PALETTE.length];
    return {
      key,
      label,
      color,
      value: Math.max(0, stats.value),
      stats,
    };
  });

  const totalValue = rawSlices.reduce((s, item) => s + item.value, 0);
  const averageValue = rawSlices.length > 0 ? totalValue / rawSlices.length : 0;

  const slices: PieSlice[] = rawSlices.map((item) => ({
    ...item,
    share: totalValue > 0 ? item.value / totalValue : 0,
  }));

  return {
    slices,
    metric,
    currency,
    totalValue,
    averageValue,
    isAdditiveMetric,
    totalTrials: trials.length,
  };
}

export function formatCompactTokens(tokens: number): string {
  const abs = Math.abs(tokens);
  if (abs >= 1_000_000) {
    const m = tokens / 1_000_000;
    return `${abs >= 10_000_000 ? m.toFixed(1) : m.toFixed(2)}M`;
  }
  if (abs >= 1_000) {
    const k = tokens / 1_000;
    return `${abs >= 100_000 ? k.toFixed(0) : k.toFixed(1)}k`;
  }
  return `${Math.round(tokens)}`;
}

export function formatMetricValue(
  metric: ChartMetricId,
  value: number,
  currency: string,
  opts?: { compact?: boolean }
): string {
  const compact = opts?.compact === true;
  if (!Number.isFinite(value)) return '0';
  switch (metric) {
    case 'pass_rate':
      return compact ? `${Math.round(value)}%` : `${value.toFixed(1)}%`;
    case 'avg_score':
      return value.toFixed(2);
    case 'passed_count':
    case 'trial_count':
      return `${Math.round(value)}`;
    case 'avg_turns':
      return Number.isInteger(value) ? String(value) : value.toFixed(1);
    case 'avg_duration_min':
      if (compact) {
        return value >= 10 ? `${value.toFixed(1)}m` : `${value.toFixed(2)}m`;
      }
      return `${value.toFixed(2)} min`;
    case 'total_cost':
    case 'avg_cost': {
      const decimals = compact ? (value > 0 && value < 0.05 ? 4 : 2) : 4;
      return formatNativeCost(value, currency, decimals);
    }
    case 'total_tokens':
    case 'avg_tokens':
      return formatCompactTokens(value);
  }
}

export function computeNiceTicks(
  maxValue: number,
  metric: ChartMetricId,
  targetCount = 5
): { domainMax: number; ticks: number[] } {
  if (metric === 'pass_rate') {
    return { domainMax: 100, ticks: [0, 25, 50, 75, 100] };
  }
  if (metric === 'avg_score' && maxValue <= 1) {
    return { domainMax: 1, ticks: [0, 0.25, 0.5, 0.75, 1] };
  }

  const isIntegerMetric = metric === 'passed_count' || metric === 'trial_count';
  if (!Number.isFinite(maxValue) || maxValue <= 0) {
    if (isIntegerMetric) {
      return { domainMax: 4, ticks: [0, 1, 2, 3, 4] };
    }
    return { domainMax: 1, ticks: [0, 0.25, 0.5, 0.75, 1] };
  }

  const intervals = Math.max(2, targetCount - 1);
  const roughStep = maxValue / intervals;
  const magnitude = Math.pow(10, Math.floor(Math.log10(roughStep)));
  const residual = roughStep / magnitude;

  let niceResidual: number;
  if (residual <= 1) niceResidual = 1;
  else if (residual <= 2) niceResidual = 2;
  else if (residual <= 2.5) niceResidual = 2.5;
  else if (residual <= 5) niceResidual = 5;
  else niceResidual = 10;

  let step = niceResidual * magnitude;
  if (isIntegerMetric) {
    step = Math.max(1, Math.ceil(step));
  }

  const stepsCount = Math.max(1, Math.ceil(maxValue / step));
  const domainMax = Number((stepsCount * step).toPrecision(12));
  const ticks: number[] = [];
  for (let i = 0; i <= stepsCount; i++) {
    ticks.push(Number((i * step).toPrecision(12)));
  }

  return { domainMax, ticks };
}

export function truncateLabel(text: string, maxLen: number): string {
  if (text.length <= maxLen) return text;
  if (maxLen <= 1) return '…';
  return `${text.slice(0, maxLen - 1)}…`;
}
