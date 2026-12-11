import React, { useEffect, useMemo, useRef, useState } from 'react';
import { AlertTriangle, ArrowDown, ArrowUp, Loader2, ShieldCheck } from 'lucide-react';
import type {
  AblationGroup,
  AblationReport,
  ArenaLeaderboardRow,
  MetricAgg,
  Trial,
} from '../../types/prism';
import { formatNativeCost } from '../../utils/apiClient';
import {
  formatAxisLabel,
  formatAxisValueDisplay,
  formatNumericWithUnit,
  formatWallClock,
  getTrialPrimaryMetricChip,
} from '../../utils/trialFormat';
import { useI18n } from '../../i18n';
import {
  aggregateTrials,
  type CellMetrics,
  computeRepeatK,
  formatTtft,
} from './analyticsMetrics';
import {
  COMPOSITE_KEY_SEP,
  formatCompositeAxisTitle,
  formatCompositeAxisValue,
  getCompositeAxisKey,
  pickSmartPrimaryAxes,
} from './axisCompose';
import { AxisMultiPicker } from './AxisMultiPicker';

export interface AblationTableProps {
  jobId: string;
  trials: Trial[];
  varyingAxes: string[];
  constantAxes: Array<{ key: string; value: string }>;
  availableAxes: string[];
  defaultRowAxis: string;
  arenaEntries: ArenaLeaderboardRow[];
  ablationReport?: AblationReport | null;
  loadingReport?: boolean;
  onChangeRowAxes?: (axes: string[]) => void;
}

export interface DiscoveredMetricColumn {
  name: string;
  kind: string;
  unit?: string;
  direction?: string;
  incompatibleUnits: boolean;
  incompatibleDirections: boolean;
}

export function extractPrimaryMetricAggValue(agg?: MetricAgg | null): {
  value: number | null;
  isGeoMean: boolean;
} {
  if (!agg || agg.incompatible_units || agg.incompatible_directions) {
    return { value: null, isGeoMean: false };
  }
  if (agg.kind === 'bool') {
    if (typeof agg.pass_rate === 'number' && Number.isFinite(agg.pass_rate)) {
      return { value: agg.pass_rate * 100, isGeoMean: false };
    }
    return { value: null, isGeoMean: false };
  }
  if (agg.kind === 'number') {
    if (typeof agg.geomean === 'number' && Number.isFinite(agg.geomean)) {
      return { value: agg.geomean, isGeoMean: true };
    }
    if (typeof agg.mean === 'number' && Number.isFinite(agg.mean)) {
      return { value: agg.mean, isGeoMean: false };
    }
    if (typeof agg.median === 'number' && Number.isFinite(agg.median)) {
      return { value: agg.median, isGeoMean: false };
    }
  }
  return { value: null, isGeoMean: false };
}

function buildMetricAggTooltip(agg: MetricAgg): string {
  const lines: string[] = [`${agg.name} (${agg.kind}) · n=${agg.valid_n}/${agg.n}`];
  if (agg.unit) lines.push(`unit: ${agg.unit}`);
  if (agg.direction) lines.push(`direction: ${agg.direction}`);
  if (agg.incompatible_units) lines.push('WARNING: Incompatible units across tasks');
  if (agg.incompatible_directions) lines.push('WARNING: Incompatible directions across tasks');
  if (agg.mean != null) lines.push(`mean: ${formatNumericWithUnit(agg.mean, agg.unit)}`);
  if (agg.geomean != null) lines.push(`geomean: ${formatNumericWithUnit(agg.geomean, agg.unit)}`);
  if (agg.median != null) lines.push(`median: ${formatNumericWithUnit(agg.median, agg.unit)}`);
  if (agg.min != null && agg.max != null) {
    lines.push(
      `range: ${formatNumericWithUnit(agg.min, agg.unit)} .. ${formatNumericWithUnit(agg.max, agg.unit)}`
    );
  }
  if (agg.std != null) lines.push(`std: ±${formatNumericWithUnit(agg.std, agg.unit)}`);
  if (agg.gate_pass_rate != null) {
    lines.push(`gate_pass_rate: ${(agg.gate_pass_rate * 100).toFixed(1)}%`);
  }
  if (agg.penalized_mean != null) {
    lines.push(`penalized_mean: ${formatNumericWithUnit(agg.penalized_mean, agg.unit)}`);
  }
  if (agg.pass_rate != null) lines.push(`pass_rate: ${(agg.pass_rate * 100).toFixed(1)}%`);
  if (agg.best_at_k && Object.keys(agg.best_at_k).length > 0) {
    const parts = Object.entries(agg.best_at_k).map(
      ([k, v]) => `best@${k}=${formatNumericWithUnit(v, agg.unit, { compact: true })}`
    );
    lines.push(parts.join(' · '));
  }
  if (agg.pass_power_k && Object.keys(agg.pass_power_k).length > 0) {
    const parts = Object.entries(agg.pass_power_k).map(
      ([k, v]) => `pass^${k}=${(v * 100).toFixed(1)}%`
    );
    lines.push(parts.join(' · '));
  }
  if (agg.counts && Object.keys(agg.counts).length > 0) {
    const dist = Object.entries(agg.counts)
      .sort(([, a], [, b]) => b - a)
      .slice(0, 6)
      .map(([cat, cnt]) => `${cat}: ${cnt}`)
      .join(', ');
    lines.push(`counts: ${dist}`);
  }
  return lines.join('\n');
}

function formatBackendGroupLabel(
  group: AblationGroup,
  effectiveRowAxes: string[],
  locale: 'zh' | 'en',
  full = false
): string {
  const axes = group.axes ?? {};
  const orderedKeys =
    effectiveRowAxes.length > 0 && !effectiveRowAxes.includes('group_key')
      ? effectiveRowAxes
      : Object.keys(axes);
  const parts = orderedKeys
    .map((ax) => {
      const raw = axes[ax];
      if (!raw) return null;
      return full ? raw : formatAxisValueDisplay(ax, raw);
    })
    .filter((v): v is string => Boolean(v));
  if (parts.length > 0) {
    return parts.join(' × ');
  }
  if (group.group_key) return group.group_key;
  return locale === 'zh' ? '基准配置' : 'Baseline';
}

export const AblationTable: React.FC<AblationTableProps> = ({
  jobId,
  trials,
  varyingAxes,
  constantAxes,
  availableAxes,
  defaultRowAxis,
  arenaEntries,
  ablationReport,
  loadingReport = false,
  onChangeRowAxes,
}) => {
  const { t, locale } = useI18n();

  const smartDefaultRowAxes = useMemo(
    () => pickSmartPrimaryAxes(trials, varyingAxes, defaultRowAxis),
    [trials, varyingAxes, defaultRowAxis]
  );

  const [rowAxes, setRowAxes] = useState<string[]>(smartDefaultRowAxes);
  const [colAxes, setColAxes] = useState<string[]>([]);
  const [baselineKey, setBaselineKey] = useState<string>('');

  // Reset to smart defaults when switching dataset
  const prevJobIdRef = useRef<string>(jobId);
  useEffect(() => {
    if (prevJobIdRef.current !== jobId) {
      prevJobIdRef.current = jobId;
      setRowAxes(smartDefaultRowAxes);
      setColAxes([]);
      setBaselineKey('');
    }
  }, [jobId, smartDefaultRowAxes]);

  // Also initialize smart defaults when trials first finish loading for a dataset
  const hadTrialsRef = useRef<boolean>(trials.length > 0);
  useEffect(() => {
    if (!hadTrialsRef.current && trials.length > 0) {
      hadTrialsRef.current = true;
      setRowAxes(smartDefaultRowAxes);
      setColAxes([]);
      setBaselineKey('');
    } else if (trials.length === 0) {
      hadTrialsRef.current = false;
    }
  }, [trials.length, smartDefaultRowAxes]);

  const effectiveRowAxes = useMemo(() => {
    const valid = rowAxes.filter((ax) => availableAxes.includes(ax));
    if (valid.length > 0) return valid;
    const validDefaults = smartDefaultRowAxes.filter((ax) => availableAxes.includes(ax));
    if (validDefaults.length > 0) return validDefaults;
    return [defaultRowAxis];
  }, [rowAxes, availableAxes, smartDefaultRowAxes, defaultRowAxis]);

  // Notify parent of active row axes (for backend /ablation & aggregate group_by)
  const onChangeRowAxesRef = useRef(onChangeRowAxes);
  onChangeRowAxesRef.current = onChangeRowAxes;
  const lastReportedAxesKeyRef = useRef<string>('');
  useEffect(() => {
    const sig = effectiveRowAxes.join(COMPOSITE_KEY_SEP);
    if (sig !== lastReportedAxesKeyRef.current) {
      lastReportedAxesKeyRef.current = sig;
      onChangeRowAxesRef.current?.(effectiveRowAxes);
    }
  }, [effectiveRowAxes]);

  const effectiveColAxes = useMemo(
    () => colAxes.filter((ax) => availableAxes.includes(ax)),
    [colAxes, availableAxes]
  );
  const hasColSplit = effectiveColAxes.length > 0;

  // Backend Single Source of Truth mode when no 2D column split is active
  const backendGroups = useMemo<AblationGroup[]>(
    () => (ablationReport?.groups ? ablationReport.groups : []),
    [ablationReport]
  );
  const useBackendReport = !hasColSplit && backendGroups.length > 0;

  // Discover split metric columns from backend report
  const discoveredMetricCols = useMemo<DiscoveredMetricColumn[]>(() => {
    if (!ablationReport) return [];
    const primaryHint = trials.find((tr) => tr.reward?.primary_metric)?.reward?.primary_metric;
    const map = new Map<string, DiscoveredMetricColumn>();

    const absorb = (aggs?: Record<string, MetricAgg>) => {
      if (!aggs) return;
      for (const [name, agg] of Object.entries(aggs)) {
        const existing = map.get(name);
        if (!existing) {
          map.set(name, {
            name,
            kind: agg.kind || 'number',
            unit: agg.unit,
            direction: agg.direction,
            incompatibleUnits: Boolean(agg.incompatible_units),
            incompatibleDirections: Boolean(agg.incompatible_directions),
          });
        } else {
          if (agg.incompatible_units) existing.incompatibleUnits = true;
          if (agg.incompatible_directions) existing.incompatibleDirections = true;
          if (!existing.unit && agg.unit) existing.unit = agg.unit;
          if (!existing.direction && agg.direction) existing.direction = agg.direction;
        }
      }
    };

    absorb(ablationReport.overall?.metric_aggs);
    for (const g of backendGroups) {
      absorb(g.metric_aggs);
    }

    return Array.from(map.values()).sort((a, b) => {
      if (a.name === primaryHint) return -1;
      if (b.name === primaryHint) return 1;
      return a.name.localeCompare(b.name);
    });
  }, [ablationReport, backendGroups, trials]);

  const backendHasBinary = useMemo(() => {
    if (!ablationReport) return true;
    const overallBin = ablationReport.overall?.binary_trials ?? 0;
    const overallEval = ablationReport.overall?.evaluated_trials ?? 0;
    if (overallBin > 0) return true;
    if (backendGroups.some((g) => (g.binary_trials ?? 0) > 0 || g.passed_trials > 0)) {
      return true;
    }
    if (overallEval > 0 || backendGroups.some((g) => (g.evaluated_trials ?? 0) > 0)) {
      return false;
    }
    return true;
  }, [ablationReport, backendGroups]);

  const backendHasEvaluated = useMemo(() => {
    if (!ablationReport) return false;
    return (
      (ablationReport.overall?.evaluated_trials ?? 0) > 0 ||
      backendGroups.some((g) => (g.evaluated_trials ?? 0) > 0)
    );
  }, [ablationReport, backendGroups]);

  const backendRepeatK = useMemo(() => {
    const overallRep = ablationReport?.overall?.repeats ?? 1;
    const maxGroupRep = backendGroups.reduce((m, g) => Math.max(m, g.repeats ?? 1), 1);
    return Math.max(overallRep, maxGroupRep, computeRepeatK(trials));
  }, [ablationReport, backendGroups, trials]);

  const hasRepeats = backendRepeatK > 1;

  const hasModelSpeedMetrics = useMemo(() => {
    if (useBackendReport) {
      return backendGroups.some((g) => (g.avg_ttft_ms || 0) > 0 || (g.avg_tps || 0) > 0);
    }
    return trials.some((tr) => (tr.avg_ttft_ms || 0) > 0 || (tr.tps || 0) > 0);
  }, [useBackendReport, backendGroups, trials]);

  const showModelSpeedCols =
    (effectiveRowAxes.includes('model') || effectiveRowAxes.includes('group_key')) &&
    hasModelSpeedMetrics;

  const hasArenaScores = useMemo(() => {
    if (useBackendReport) {
      return backendGroups.some((g) => g.elo != null || (g.arena_matches ?? 0) > 0);
    }
    return arenaEntries.some((e) => (e.matches || 0) > 0);
  }, [useBackendReport, backendGroups, arenaEntries]);

  // Client-side row keys (used for 2D pivot mode or while backend report is loading)
  const { rowKeys, sampleTrialByRowKey } = useMemo(() => {
    const keys: string[] = [];
    const sampleMap = new Map<string, Trial>();
    for (const tr of trials) {
      const rk = getCompositeAxisKey(tr, effectiveRowAxes);
      if (!sampleMap.has(rk)) {
        sampleMap.set(rk, tr);
        keys.push(rk);
      }
    }
    return { rowKeys: keys, sampleTrialByRowKey: sampleMap };
  }, [trials, effectiveRowAxes]);

  const { colKeys, sampleTrialByColKey } = useMemo(() => {
    if (!hasColSplit) {
      return { colKeys: ['ALL'], sampleTrialByColKey: new Map<string, Trial>() };
    }
    const keys: string[] = [];
    const sampleMap = new Map<string, Trial>();
    for (const tr of trials) {
      const ck = getCompositeAxisKey(tr, effectiveColAxes);
      if (!sampleMap.has(ck)) {
        sampleMap.set(ck, tr);
        keys.push(ck);
      }
    }
    return { colKeys: keys, sampleTrialByColKey: sampleMap };
  }, [trials, hasColSplit, effectiveColAxes]);

  const selectableRowKeys = useMemo(
    () => (useBackendReport ? backendGroups.map((g) => g.group_key) : rowKeys),
    [useBackendReport, backendGroups, rowKeys]
  );

  const effectiveBaseline = selectableRowKeys.includes(baselineKey)
    ? baselineKey
    : selectableRowKeys[0] ?? '';

  const baselineBackendGroup = useMemo(
    () => backendGroups.find((g) => g.group_key === effectiveBaseline) ?? backendGroups[0] ?? null,
    [backendGroups, effectiveBaseline]
  );

  const baselineMetricsByCol = useMemo(() => {
    const map: Record<string, CellMetrics> = {};
    if (useBackendReport) return map;
    for (const ck of colKeys) {
      const subset = trials.filter(
        (tr) =>
          getCompositeAxisKey(tr, effectiveRowAxes) === effectiveBaseline &&
          (!hasColSplit || getCompositeAxisKey(tr, effectiveColAxes) === ck)
      );
      map[ck] = aggregateTrials(subset, backendRepeatK);
    }
    return map;
  }, [
    useBackendReport,
    trials,
    effectiveRowAxes,
    hasColSplit,
    effectiveColAxes,
    colKeys,
    effectiveBaseline,
    backendRepeatK,
  ]);

  const formatRowKeyDisplay = (rk: string, full = false): string => {
    if (useBackendReport) {
      const g = backendGroups.find((item) => item.group_key === rk);
      if (g) return formatBackendGroupLabel(g, effectiveRowAxes, locale, full);
      return rk;
    }
    const sample = sampleTrialByRowKey.get(rk);
    if (!sample) return rk;
    return formatCompositeAxisValue(sample, effectiveRowAxes, locale, {
      varyingAxes,
      excludeAxes: hasColSplit ? effectiveColAxes : undefined,
      baselineLabel: t.analytics.baselineConfigLabel,
      full,
    });
  };

  const formatColKeyDisplay = (ck: string, full = false): string => {
    const sample = sampleTrialByColKey.get(ck);
    if (!sample) return ck;
    return formatCompositeAxisValue(sample, effectiveColAxes, locale, {
      varyingAxes,
      excludeAxes: effectiveRowAxes,
      baselineLabel: t.analytics.baselineConfigLabel,
      full,
    });
  };

  const rowHeaderTitle = formatCompositeAxisTitle(effectiveRowAxes, locale);
  const colHeaderTitle = formatCompositeAxisTitle(effectiveColAxes, locale);

  return (
    <div className="surface-card rounded-xl p-5 space-y-4">
      <div className="space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h2 className="text-[15.5px] font-bold">{t.analytics.pivotTitle}</h2>
          {loadingReport && (
            <span className="inline-flex items-center gap-1.5 text-[11.5px] font-mono text-[var(--pb-text-muted)]">
              <Loader2 className="w-3.5 h-3.5 animate-spin" />
              {t.common.loading}
            </span>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-3 text-[12.5px]">
          <div className="flex items-center gap-1.5">
            <span className="text-[var(--pb-text-muted)]">{t.analytics.rowAxis}:</span>
            <AxisMultiPicker
              value={effectiveRowAxes}
              onChange={setRowAxes}
              availableAxes={availableAxes}
              varyingAxes={varyingAxes}
              allowEmpty={false}
              standaloneAxes={['group_key']}
              ariaLabel={t.analytics.rowAxis}
            />
          </div>

          <div className="flex items-center gap-1.5">
            <span className="text-[var(--pb-text-muted)]">{t.analytics.colAxis}:</span>
            <AxisMultiPicker
              value={effectiveColAxes}
              onChange={setColAxes}
              availableAxes={availableAxes}
              varyingAxes={varyingAxes}
              allowEmpty
              emptyLabel={t.analytics.colSummary}
              standaloneAxes={['group_key']}
              ariaLabel={t.analytics.colAxis}
            />
          </div>

          <label className="flex items-center gap-1.5">
            <span className="text-[var(--pb-text-muted)]">{t.analytics.baseline}:</span>
            <select
              value={effectiveBaseline}
              onChange={(e) => setBaselineKey(e.target.value)}
              className="px-2.5 py-1.5 rounded-md border border-blue-300 dark:border-blue-700 bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 font-mono text-[12px] font-semibold max-w-[260px]"
            >
              {selectableRowKeys.map((rk) => (
                <option key={rk} value={rk}>
                  {formatRowKeyDisplay(rk)}
                </option>
              ))}
            </select>
          </label>
        </div>

        {/* Fixed / Constant Configuration Axes Strip */}
        {constantAxes.length > 0 && (
          <div className="flex flex-wrap items-center gap-1.5 text-[11.5px] px-3 py-2 rounded-lg bg-[var(--pb-surface-2)] border border-[var(--pb-border)] text-[var(--pb-text-muted)]">
            <span className="font-semibold text-[var(--pb-text-secondary)]">
              {t.analytics.fixedConfigLabel}:
            </span>
            {constantAxes.map((item, idx) => (
              <React.Fragment key={item.key}>
                {idx > 0 && <span>·</span>}
                <span className="font-mono" title={item.value}>
                  {formatAxisLabel(item.key, { locale })}=
                  {formatAxisValueDisplay(item.key, item.value)}
                </span>
              </React.Fragment>
            ))}
          </div>
        )}
      </div>

      <div className="overflow-x-auto">
        {!hasColSplit && useBackendReport ? (
          <table className="w-full text-left border-collapse">
            <thead>
              <tr className="border-b border-[var(--pb-border)] text-[12px] font-semibold text-[var(--pb-text-muted)] bg-[var(--pb-surface-2)]">
                <th className="py-3 px-3.5">{rowHeaderTitle}</th>
                {backendHasBinary && (
                  <th className="py-3 px-3.5 text-right whitespace-nowrap">{t.analytics.thPass}</th>
                )}
                {backendHasBinary && hasRepeats && (
                  <th className="py-3 px-3.5 text-right whitespace-nowrap">
                    Pass@{backendRepeatK}
                  </th>
                )}
                {!backendHasBinary && backendHasEvaluated && (
                  <th className="py-3 px-3.5 text-right whitespace-nowrap">
                    {t.monitor.statuses.evaluated}
                  </th>
                )}
                {/* Split Columns Per Discovered Metric */}
                {discoveredMetricCols.map((col) => (
                  <th
                    key={col.name}
                    className="py-3 px-3.5 text-right whitespace-nowrap"
                    title={
                      col.incompatibleUnits || col.incompatibleDirections
                        ? t.analytics.incompatibleUnitsWarn
                        : `${col.name}${col.unit ? ` (${col.unit})` : ''}`
                    }
                  >
                    <span className="inline-flex items-center justify-end gap-1">
                      <span className="font-mono">{col.name}</span>
                      {col.unit && !col.incompatibleUnits && (
                        <span className="text-[10.5px] font-mono opacity-75">({col.unit})</span>
                      )}
                      {col.direction === 'higher' && !col.incompatibleDirections && (
                        <ArrowUp className="w-3 h-3 text-emerald-600 dark:text-emerald-400" />
                      )}
                      {col.direction === 'lower' && !col.incompatibleDirections && (
                        <ArrowDown className="w-3 h-3 text-sky-600 dark:text-sky-400" />
                      )}
                      {(col.incompatibleUnits || col.incompatibleDirections) && (
                        <AlertTriangle className="w-3.5 h-3.5 text-amber-500 shrink-0" />
                      )}
                    </span>
                  </th>
                ))}
                <th className="py-3 px-3.5 text-right whitespace-nowrap">{t.analytics.thCost}</th>
                <th className="py-3 px-3.5 text-right whitespace-nowrap">{t.analytics.thTokens}</th>
                <th className="py-3 px-3.5 text-right whitespace-nowrap">{t.analytics.thTurns}</th>
                <th className="py-3 px-3.5 text-right whitespace-nowrap">{t.analytics.thTools}</th>
                <th className="py-3 px-3.5 text-right whitespace-nowrap">
                  {t.analytics.thDuration}
                </th>
                {showModelSpeedCols && (
                  <>
                    <th className="py-3 px-3.5 text-right whitespace-nowrap">
                      {t.analytics.thTtft}
                    </th>
                    <th className="py-3 px-3.5 text-right whitespace-nowrap">
                      {t.analytics.thTps}
                    </th>
                  </>
                )}
                {hasArenaScores && (
                  <>
                    <th className="py-3 px-3.5 text-right whitespace-nowrap">
                      {t.analytics.thElo}
                    </th>
                    <th className="py-3 px-3.5 text-right whitespace-nowrap">
                      {t.analytics.thArenaWinRate}
                    </th>
                  </>
                )}
              </tr>
            </thead>
            <tbody className="divide-y divide-[var(--pb-border)] font-mono text-[13px] tabular-nums">
              {backendGroups.map((g) => {
                const isBase = g.group_key === effectiveBaseline;
                const passPct = g.pass_rate * (g.pass_rate <= 1 ? 100 : 1);
                const basePassPct = baselineBackendGroup
                  ? baselineBackendGroup.pass_rate *
                    (baselineBackendGroup.pass_rate <= 1 ? 100 : 1)
                  : 0;
                const passDelta = passPct - basePassPct;
                const gBinary = g.binary_trials ?? (g.passed_trials > 0 ? g.completed_trials : 0);
                const baseBinary =
                  baselineBackendGroup?.binary_trials ??
                  (baselineBackendGroup && baselineBackendGroup.passed_trials > 0
                    ? baselineBackendGroup.completed_trials
                    : 0);
                const gEval = g.evaluated_trials ?? 0;
                const gCost = g.avg_cost_native ?? g.avg_cost_usd ?? 0;
                const baseCost =
                  baselineBackendGroup?.avg_cost_native ??
                  baselineBackendGroup?.avg_cost_usd ??
                  0;
                const costDelta = gCost - baseCost;
                const avgTokens = (g.avg_input_tokens || 0) + (g.avg_output_tokens || 0);
                const gCurrency = g.currency || ablationReport?.overall?.currency || 'USD';
                const passStdPct =
                  g.pass_rate_std_dev != null
                    ? g.pass_rate_std_dev * (g.pass_rate_std_dev <= 1 ? 100 : 1)
                    : null;
                const passAtKPct =
                  g.pass_at_k != null ? g.pass_at_k * (g.pass_at_k <= 1 ? 100 : 1) : null;

                return (
                  <tr
                    key={g.group_key}
                    className={
                      isBase
                        ? 'bg-blue-50/50 dark:bg-blue-950/25'
                        : 'hover:bg-[var(--pb-surface-2)]'
                    }
                  >
                    <td className="py-3.5 px-3.5 font-bold">
                      <div className="flex items-center gap-2">
                        <span
                          className="break-all"
                          title={formatBackendGroupLabel(g, effectiveRowAxes, locale, true)}
                        >
                          {formatBackendGroupLabel(g, effectiveRowAxes, locale)}
                        </span>
                        {isBase && (
                          <span className="text-[11px] font-sans font-semibold px-2 py-0.5 rounded bg-blue-100 dark:bg-blue-950 text-blue-700 dark:text-blue-300 shrink-0">
                            {t.analytics.baseTag}
                          </span>
                        )}
                        <span className="text-[11.5px] font-normal text-[var(--pb-text-muted)] shrink-0">
                          n={g.total_trials}
                        </span>
                      </div>
                    </td>

                    {backendHasBinary && (
                      <td className="py-3.5 px-3.5 text-right whitespace-nowrap">
                        {gBinary === 0 && gEval > 0 ? (
                          <span className="font-sans text-[11.5px] font-semibold px-2 py-0.5 rounded bg-teal-50 dark:bg-teal-950/60 text-teal-700 dark:text-teal-300 border border-teal-200 dark:border-teal-800">
                            {t.monitor.statuses.evaluated} {gEval}/{g.total_trials}
                          </span>
                        ) : gBinary === 0 && g.completed_trials === 0 ? (
                          <span className="text-[var(--pb-text-muted)]">—</span>
                        ) : (
                          <>
                            <span className="font-bold text-[14px]">{passPct.toFixed(1)}%</span>
                            {hasRepeats && passStdPct != null && (
                              <span className="ml-1 text-[11px] text-[var(--pb-text-muted)]">
                                ±{passStdPct.toFixed(1)}%
                              </span>
                            )}
                            {!isBase && baseBinary > 0 && (
                              <DeltaPill value={passDelta} suffix="%" higherIsBetter />
                            )}
                          </>
                        )}
                      </td>
                    )}

                    {backendHasBinary && hasRepeats && (
                      <td className="py-3.5 px-3.5 text-right font-bold text-emerald-700 dark:text-emerald-400 whitespace-nowrap">
                        {passAtKPct != null ? `${passAtKPct.toFixed(1)}%` : '—'}
                      </td>
                    )}

                    {!backendHasBinary && backendHasEvaluated && (
                      <td className="py-3.5 px-3.5 text-right whitespace-nowrap">
                        <span className="font-sans text-[12px] font-semibold px-2 py-0.5 rounded bg-teal-50 dark:bg-teal-950/60 text-teal-700 dark:text-teal-300 border border-teal-200 dark:border-teal-800">
                          {gEval}/{g.total_trials}
                        </span>
                      </td>
                    )}

                    {/* Dynamic Split Metric Columns */}
                    {discoveredMetricCols.map((col) => {
                      const agg = g.metric_aggs?.[col.name];
                      if (!agg) {
                        return (
                          <td
                            key={col.name}
                            className="py-3.5 px-3.5 text-right text-[var(--pb-text-muted)]"
                          >
                            —
                          </td>
                        );
                      }
                      const tooltip = buildMetricAggTooltip(agg);
                      if (agg.incompatible_units || agg.incompatible_directions) {
                        return (
                          <td key={col.name} className="py-3.5 px-3.5 text-right" title={tooltip}>
                            <span className="inline-flex items-center gap-1 font-sans text-[11px] font-semibold px-2 py-0.5 rounded bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border border-amber-200 dark:border-amber-800">
                              <AlertTriangle className="w-3 h-3 shrink-0" />
                              {t.analytics.incompatibleUnitsShort}
                            </span>
                          </td>
                        );
                      }

                      if (agg.kind === 'category') {
                        return (
                          <td key={col.name} className="py-3.5 px-3.5 text-right" title={tooltip}>
                            <span className="font-mono text-[12px] font-semibold px-2 py-0.5 rounded bg-indigo-50 dark:bg-indigo-950/50 text-indigo-700 dark:text-indigo-300 border border-indigo-200 dark:border-indigo-800">
                              {agg.mode || '—'}
                            </span>
                          </td>
                        );
                      }

                      if (agg.kind === 'text') {
                        return (
                          <td
                            key={col.name}
                            className="py-3.5 px-3.5 text-right text-[12px] text-[var(--pb-text-muted)]"
                            title={tooltip}
                          >
                            n={agg.n}
                          </td>
                        );
                      }

                      const { value: val, isGeoMean } = extractPrimaryMetricAggValue(agg);
                      const baseAgg = baselineBackendGroup?.metric_aggs?.[col.name];
                      const { value: baseVal } = extractPrimaryMetricAggValue(baseAgg);
                      const showDelta =
                        !isBase &&
                        val != null &&
                        baseVal != null &&
                        agg.direction !== 'none';
                      const delta = showDelta ? val - baseVal : 0;
                      const higherIsBetter = agg.direction !== 'lower';

                      return (
                        <td
                          key={col.name}
                          className="py-3.5 px-3.5 text-right whitespace-nowrap"
                          title={tooltip}
                        >
                          <div className="inline-flex items-center justify-end gap-1">
                            <span className="font-bold text-[13.5px]">
                              {val != null
                                ? agg.kind === 'bool'
                                  ? `${val.toFixed(1)}%`
                                  : formatNumericWithUnit(val, agg.unit, { compact: true })
                                : '—'}
                            </span>
                            {isGeoMean && (
                              <span className="text-[10px] font-sans px-1 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)]">
                                geo
                              </span>
                            )}
                            {showDelta && (
                              <DeltaPill
                                value={delta}
                                suffix={agg.kind === 'bool' ? '%' : agg.unit ? ` ${agg.unit}` : ''}
                                decimals={Math.abs(delta) >= 10 ? 1 : 2}
                                higherIsBetter={higherIsBetter}
                              />
                            )}
                          </div>
                          {agg.gate_pass_rate != null && (
                            <div className="mt-0.5 flex justify-end">
                              <span
                                className={`inline-flex items-center gap-0.5 font-sans text-[10.5px] font-semibold px-1.5 py-0.5 rounded border ${
                                  agg.gate_pass_rate >= 1
                                    ? 'bg-emerald-50 dark:bg-emerald-950/50 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800'
                                    : 'bg-amber-50 dark:bg-amber-950/50 text-amber-800 dark:text-amber-300 border-amber-200 dark:border-amber-800'
                                }`}
                              >
                                <ShieldCheck className="w-2.5 h-2.5" />
                                gate {(agg.gate_pass_rate * 100).toFixed(0)}%
                              </span>
                            </div>
                          )}
                        </td>
                      );
                    })}

                    <td className="py-3.5 px-3.5 text-right whitespace-nowrap">
                      <span>{formatNativeCost(gCost, gCurrency)}</span>
                      {!isBase && (
                        <DeltaPill value={costDelta} decimals={4} higherIsBetter={false} />
                      )}
                    </td>
                    <td className="py-3.5 px-3.5 text-right whitespace-nowrap">
                      <span>{(avgTokens / 1000).toFixed(1)}k</span>
                    </td>
                    <td className="py-3.5 px-3.5 text-right whitespace-nowrap">
                      {(g.avg_turns || 0).toFixed(1)}
                    </td>
                    <td className="py-3.5 px-3.5 text-right whitespace-nowrap">
                      {(g.avg_tool_calls || 0).toFixed(1)}
                    </td>
                    <td className="py-3.5 px-3.5 text-right text-[var(--pb-text-secondary)] whitespace-nowrap">
                      <span>{formatWallClock(g.avg_duration_ms)}</span>
                      {hasRepeats &&
                        g.duration_std_dev_ms != null &&
                        g.duration_std_dev_ms > 0 && (
                          <span className="ml-1 text-[11px] text-[var(--pb-text-muted)]">
                            ±{formatWallClock(g.duration_std_dev_ms)}
                          </span>
                        )}
                    </td>
                    {showModelSpeedCols && (
                      <>
                        <td className="py-3.5 px-3.5 text-right whitespace-nowrap">
                          {formatTtft(g.avg_ttft_ms ?? null)}
                        </td>
                        <td className="py-3.5 px-3.5 text-right whitespace-nowrap">
                          {g.avg_tps != null && g.avg_tps > 0
                            ? `${g.avg_tps.toFixed(1)} tok/s`
                            : '—'}
                        </td>
                      </>
                    )}
                    {hasArenaScores && (
                      <>
                        <td className="py-3.5 px-3.5 text-right font-bold text-blue-700 dark:text-blue-400 whitespace-nowrap">
                          {g.elo != null ? Math.round(g.elo) : '—'}
                        </td>
                        <td className="py-3.5 px-3.5 text-right whitespace-nowrap">
                          {g.win_rate != null
                            ? `${(g.win_rate * (g.win_rate <= 1 ? 100 : 1)).toFixed(1)}%`
                            : '—'}
                        </td>
                      </>
                    )}
                  </tr>
                );
              })}
            </tbody>
          </table>
        ) : !hasColSplit ? (
          /* Loading fallback table before backend AblationReport resolves */
          <table className="w-full text-left border-collapse">
            <thead>
              <tr className="border-b border-[var(--pb-border)] text-[12px] font-semibold text-[var(--pb-text-muted)] bg-[var(--pb-surface-2)]">
                <th className="py-3 px-3.5">{rowHeaderTitle}</th>
                <th className="py-3 px-3.5 text-right">{t.analytics.thPass}</th>
                {hasRepeats && <th className="py-3 px-3.5 text-right">Pass@{backendRepeatK}</th>}
                <th className="py-3 px-3.5 text-right">{t.analytics.thCost}</th>
                <th className="py-3 px-3.5 text-right">{t.analytics.thTokens}</th>
                <th className="py-3 px-3.5 text-right">{t.analytics.thTurns}</th>
                <th className="py-3 px-3.5 text-right">{t.analytics.thTools}</th>
                <th className="py-3 px-3.5 text-right">{t.analytics.thDuration}</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[var(--pb-border)] font-mono text-[13px] tabular-nums">
              {rowKeys.map((rk) => {
                const subset = trials.filter(
                  (tr) => getCompositeAxisKey(tr, effectiveRowAxes) === rk
                );
                const m = aggregateTrials(subset, backendRepeatK);
                const base = baselineMetricsByCol.ALL;
                const isBase = rk === effectiveBaseline;
                const passDelta = m.passRate - (base?.passRate ?? 0);
                const costDelta = m.avgCost - (base?.avgCost ?? 0);

                return (
                  <tr
                    key={rk}
                    className={
                      isBase
                        ? 'bg-blue-50/50 dark:bg-blue-950/25'
                        : 'hover:bg-[var(--pb-surface-2)]'
                    }
                  >
                    <td className="py-3.5 px-3.5 font-bold">
                      <div className="flex items-center gap-2">
                        <span className="break-all" title={formatRowKeyDisplay(rk, true)}>
                          {formatRowKeyDisplay(rk)}
                        </span>
                        {isBase && (
                          <span className="text-[11px] font-sans font-semibold px-2 py-0.5 rounded bg-blue-100 dark:bg-blue-950 text-blue-700 dark:text-blue-300 shrink-0">
                            {t.analytics.baseTag}
                          </span>
                        )}
                        <span className="text-[11.5px] font-normal text-[var(--pb-text-muted)] shrink-0">
                          n={m.count}
                        </span>
                      </div>
                    </td>
                    <td className="py-3.5 px-3.5 text-right">
                      {m.gradedCount === 0 && m.evaluatedCount > 0 ? (
                        <span className="font-sans text-[12px] font-semibold px-2 py-0.5 rounded bg-teal-50 dark:bg-teal-950/60 text-teal-700 dark:text-teal-300 border border-teal-200 dark:border-teal-800">
                          {t.monitor.statuses.evaluated} {m.evaluatedCount}/{m.count}
                        </span>
                      ) : m.gradedCount === 0 && m.pendingEvalCount > 0 ? (
                        <span className="font-sans text-[12px] font-semibold px-2 py-0.5 rounded bg-sky-50 dark:bg-sky-950/60 text-sky-700 dark:text-sky-300 border border-sky-200 dark:border-sky-800">
                          {t.monitor.statuses.pending_evaluation}
                        </span>
                      ) : (
                        <>
                          <span className="font-bold text-[14px]">{m.passRate.toFixed(1)}%</span>
                          {!isBase && (base?.gradedCount ?? 0) > 0 && (
                            <DeltaPill value={passDelta} suffix="%" higherIsBetter />
                          )}
                        </>
                      )}
                    </td>
                    {hasRepeats && (
                      <td className="py-3.5 px-3.5 text-right font-bold text-emerald-700 dark:text-emerald-400">
                        {m.passAtK != null ? `${m.passAtK.toFixed(1)}%` : '—'}
                      </td>
                    )}
                    <td className="py-3.5 px-3.5 text-right">
                      <span>{formatNativeCost(m.avgCost, m.currency)}</span>
                      {!isBase && (
                        <DeltaPill value={costDelta} decimals={4} higherIsBetter={false} />
                      )}
                    </td>
                    <td className="py-3.5 px-3.5 text-right">
                      <span>{(m.avgTokens / 1000).toFixed(1)}k</span>
                    </td>
                    <td className="py-3.5 px-3.5 text-right">{m.avgTurns.toFixed(1)}</td>
                    <td className="py-3.5 px-3.5 text-right">{m.avgTools.toFixed(1)}</td>
                    <td className="py-3.5 px-3.5 text-right text-[var(--pb-text-secondary)]">
                      {formatWallClock(m.avgDurationMs)}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        ) : (
          /* 2D Pivot Split Table (Row × Col) */
          <table className="w-full text-left border-collapse">
            <thead>
              <tr className="border-b border-[var(--pb-border)] text-[12px] font-semibold text-[var(--pb-text-muted)] bg-[var(--pb-surface-2)]">
                <th className="py-3 px-3.5">
                  {rowHeaderTitle} \ {colHeaderTitle}
                </th>
                {colKeys.map((ck) => (
                  <th
                    key={ck}
                    title={formatColKeyDisplay(ck, true)}
                    className="py-3 px-3.5 font-mono"
                  >
                    {formatColKeyDisplay(ck)}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody className="divide-y divide-[var(--pb-border)] font-mono text-[13px] tabular-nums">
              {rowKeys.map((rk) => (
                <tr key={rk}>
                  <td className="py-3.5 px-3.5 font-bold" title={formatRowKeyDisplay(rk, true)}>
                    {formatRowKeyDisplay(rk)}
                  </td>
                  {colKeys.map((ck) => {
                    const subset = trials.filter(
                      (tr) =>
                        getCompositeAxisKey(tr, effectiveRowAxes) === rk &&
                        getCompositeAxisKey(tr, effectiveColAxes) === ck
                    );
                    if (subset.length === 0) {
                      return (
                        <td key={ck} className="py-3.5 px-3.5 text-[var(--pb-text-muted)]">
                          —
                        </td>
                      );
                    }
                    const m = aggregateTrials(subset, backendRepeatK);
                    const base = baselineMetricsByCol[ck];
                    const delta = base && base.count > 0 ? m.passRate - base.passRate : 0;
                    const sampleChip =
                      subset.length === 1 ? getTrialPrimaryMetricChip(subset[0]) : null;
                    return (
                      <td key={ck} className="py-3.5 px-3.5">
                        <div className="font-bold">
                          {m.gradedCount === 0 && m.evaluatedCount > 0 ? (
                            <span className="font-mono text-[12px] font-semibold px-2 py-0.5 rounded bg-teal-50 dark:bg-teal-950/60 text-teal-700 dark:text-teal-300 border border-teal-200 dark:border-teal-800">
                              {sampleChip
                                ? sampleChip.text
                                : `${t.monitor.statuses.evaluated} ${m.evaluatedCount}/${m.count}`}
                            </span>
                          ) : m.gradedCount === 0 && m.pendingEvalCount > 0 ? (
                            <span className="font-sans text-[11.5px] font-semibold px-2 py-0.5 rounded bg-sky-50 dark:bg-sky-950/60 text-sky-700 dark:text-sky-300 border border-sky-200 dark:border-sky-800">
                              {t.monitor.statuses.pending_evaluation}
                            </span>
                          ) : (
                            <>
                              {m.passRate.toFixed(1)}%
                              {rk !== effectiveBaseline && base && base.gradedCount > 0 && (
                                <DeltaPill value={delta} suffix="%" higherIsBetter />
                              )}
                            </>
                          )}
                        </div>
                        <div className="text-[11.5px] text-[var(--pb-text-muted)] mt-0.5">
                          {formatNativeCost(m.avgCost, m.currency)} · {m.avgTurns.toFixed(1)}t
                        </div>
                      </td>
                    );
                  })}
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  );
};

const DeltaPill: React.FC<{
  value: number;
  prefix?: string;
  suffix?: string;
  decimals?: number;
  higherIsBetter: boolean;
}> = ({ value, prefix = '', suffix = '', decimals = 1, higherIsBetter }) => {
  if (Math.abs(value) < 0.00005) {
    return <span className="ml-1.5 text-[11px] text-[var(--pb-text-muted)]">±0</span>;
  }
  const good = higherIsBetter ? value > 0 : value < 0;
  const sign = value > 0 ? '+' : '';
  return (
    <span
      className={`ml-1.5 px-1.5 py-0.5 rounded text-[11px] font-semibold ${
        good
          ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300'
          : 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300'
      }`}
    >
      {sign}
      {prefix}
      {value.toFixed(decimals)}
      {suffix}
    </span>
  );
};
