import React, { useEffect, useMemo, useRef, useState } from 'react';
import { BarChart3, Table2 } from 'lucide-react';
import type { AblationReport, Job, Trial } from '../../types/prism';
import { formatNativeCost, getTrialDisplayStatus } from '../../utils/apiClient';
import {
  buildTrialEvalTooltip,
  formatNumericWithUnit,
  getTrialPrimaryMetricChip,
  orderedAxisKeys,
} from '../../utils/trialFormat';
import { useI18n } from '../../i18n';
import { AnalysisChartPanel } from './AnalysisChartPanel';
import {
  formatCompositeAxisTitle,
  formatCompositeAxisValue,
  getCompositeAxisKey,
  pickSmartPrimaryAxes,
} from './axisCompose';
import { AxisMultiPicker } from './AxisMultiPicker';

export interface TaskOutcomeMatrixProps {
  job: Job;
  trials: Trial[];
  varyingAxes: string[];
  availableAxes?: string[];
  ablationReport?: AblationReport | null;
  onInspectTrialTrace: (trialId: string) => void;
  datasetKey?: string;
}

export const TaskOutcomeMatrix: React.FC<TaskOutcomeMatrixProps> = ({
  job,
  trials,
  varyingAxes,
  availableAxes,
  ablationReport,
  onInspectTrialTrace,
  datasetKey,
}) => {
  const { t, locale } = useI18n();
  const [viewMode, setViewMode] = useState<'table' | 'chart'>('table');

  const effectiveDatasetKey = datasetKey ?? job.id;

  const heatmapTasks = useMemo(
    () => Array.from(new Set(trials.map((tr) => tr.axes?.benchmark || '—'))),
    [trials]
  );

  const varyingNonBenchAxes = useMemo(
    () => varyingAxes.filter((ax) => ax !== 'benchmark' && ax !== 'group_key'),
    [varyingAxes]
  );

  const availableColAxes = useMemo(() => {
    const source = availableAxes ?? orderedAxisKeys(trials);
    const nonBench = source.filter((ax) => ax !== 'benchmark' && ax !== 'group_key');
    const out: string[] = [];
    const seen = new Set<string>();
    for (const ax of varyingNonBenchAxes) {
      if (!seen.has(ax)) {
        seen.add(ax);
        out.push(ax);
      }
    }
    for (const ax of nonBench) {
      if (!seen.has(ax)) {
        seen.add(ax);
        out.push(ax);
      }
    }
    if (trials.length > 0) {
      out.push('group_key');
    }
    return out;
  }, [availableAxes, trials, varyingNonBenchAxes]);

  const smartDefaultColAxes = useMemo(() => {
    const fallbackAxis = availableColAxes.find((ax) => ax !== 'group_key');
    if (varyingNonBenchAxes.length === 0 && !fallbackAxis) {
      return [];
    }
    return pickSmartPrimaryAxes(trials, varyingNonBenchAxes, fallbackAxis);
  }, [trials, varyingNonBenchAxes, availableColAxes]);

  const [colAxes, setColAxes] = useState<string[]>(smartDefaultColAxes);

  // Reset column dimensions when switching dataset
  const prevDatasetKeyRef = useRef<string>(effectiveDatasetKey);
  useEffect(() => {
    if (prevDatasetKeyRef.current !== effectiveDatasetKey) {
      prevDatasetKeyRef.current = effectiveDatasetKey;
      setColAxes(smartDefaultColAxes);
    }
  }, [effectiveDatasetKey, smartDefaultColAxes]);

  // Also initialize smart defaults when trials first finish loading
  const hadTrialsRef = useRef<boolean>(trials.length > 0);
  useEffect(() => {
    if (!hadTrialsRef.current && trials.length > 0) {
      hadTrialsRef.current = true;
      setColAxes(smartDefaultColAxes);
    } else if (trials.length === 0) {
      hadTrialsRef.current = false;
    }
  }, [trials.length, smartDefaultColAxes]);

  const effectiveColAxes = useMemo(() => {
    const valid = colAxes.filter((ax) => availableColAxes.includes(ax));
    if (valid.length > 0) return valid;
    return smartDefaultColAxes.filter((ax) => availableColAxes.includes(ax));
  }, [colAxes, availableColAxes, smartDefaultColAxes]);

  const colAxesTitle = useMemo(
    () => formatCompositeAxisTitle(effectiveColAxes, locale),
    [effectiveColAxes, locale]
  );

  const { heatmapColumns, cellTrialsMap } = useMemo(() => {
    const cols: Array<{ key: string; label: string; fullLabel: string }> = [];
    const seenCol = new Set<string>();
    const map = new Map<string, Trial[]>();

    for (const tr of trials) {
      const task = tr.axes?.benchmark || '—';
      const colKey =
        effectiveColAxes.length > 0
          ? getCompositeAxisKey(tr, effectiveColAxes)
          : '__baseline__';

      if (!seenCol.has(colKey)) {
        seenCol.add(colKey);
        const label =
          effectiveColAxes.length > 0
            ? formatCompositeAxisValue(tr, effectiveColAxes, locale, {
                varyingAxes: varyingNonBenchAxes,
                baselineLabel: t.analytics.baselineConfigLabel,
              })
            : t.analytics.baselineConfigLabel;
        const fullLabel =
          effectiveColAxes.length > 0
            ? formatCompositeAxisValue(tr, effectiveColAxes, locale, {
                varyingAxes: varyingNonBenchAxes,
                baselineLabel: t.analytics.baselineConfigLabel,
                full: true,
              })
            : t.analytics.baselineConfigLabel;
        cols.push({ key: colKey, label, fullLabel });
      }

      const cellKey = `${task}\0${colKey}`;
      const list = map.get(cellKey);
      if (list) {
        list.push(tr);
      } else {
        map.set(cellKey, [tr]);
      }
    }

    return { heatmapColumns: cols, cellTrialsMap: map };
  }, [trials, effectiveColAxes, locale, varyingNonBenchAxes, t.analytics.baselineConfigLabel]);

  return (
    <div className="surface-card rounded-xl p-5 space-y-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h2 className="text-[15.5px] font-bold">{t.analytics.heatmapTitle}</h2>
          <p className="text-[13px] text-[var(--pb-text-muted)] mt-0.5">
            {viewMode === 'table' ? t.analytics.heatmapDesc : t.analytics.chartModeDesc}
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2.5 shrink-0">
          {/* Composable Column Dimensions Picker (Table Mode) */}
          {viewMode === 'table' && availableColAxes.length > 0 && (
            <div className="flex items-center gap-1.5 text-[12.5px]">
              <span className="text-[var(--pb-text-muted)] font-medium">
                {t.analytics.matrixColAxis}:
              </span>
              <AxisMultiPicker
                value={effectiveColAxes}
                onChange={setColAxes}
                availableAxes={availableColAxes}
                varyingAxes={varyingNonBenchAxes}
                allowEmpty={false}
                standaloneAxes={['group_key']}
                ariaLabel={t.analytics.matrixColAxis}
                align="right"
              />
            </div>
          )}

          {/* Top-Right Table | Chart Mode Segmented Toggle */}
          <div
            role="tablist"
            aria-label={t.analytics.heatmapTitle}
            className="inline-flex items-center p-0.5 rounded-lg bg-[var(--pb-surface-2)] border border-[var(--pb-border)] shrink-0"
          >
            <button
              type="button"
              role="tab"
              aria-selected={viewMode === 'table'}
              onClick={() => setViewMode('table')}
              className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md text-[12.5px] font-semibold transition cursor-pointer ${
                viewMode === 'table'
                  ? 'bg-blue-600 text-white shadow-xs'
                  : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
              }`}
            >
              <Table2 className="w-3.5 h-3.5" />
              <span>{t.analytics.viewModeTable}</span>
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={viewMode === 'chart'}
              onClick={() => setViewMode('chart')}
              className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md text-[12.5px] font-semibold transition cursor-pointer ${
                viewMode === 'chart'
                  ? 'bg-blue-600 text-white shadow-xs'
                  : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
              }`}
            >
              <BarChart3 className="w-3.5 h-3.5" />
              <span>{t.analytics.viewModeChart}</span>
            </button>
          </div>
        </div>
      </div>

      {viewMode === 'chart' ? (
        <AnalysisChartPanel
          job={job}
          trials={trials}
          ablationReport={ablationReport}
          datasetKey={datasetKey}
        />
      ) : (
        <div className="overflow-x-auto">
          <table className="w-full text-left border-collapse">
            <thead>
              <tr className="border-b border-[var(--pb-border)] text-[12px] font-semibold text-[var(--pb-text-muted)]">
                <th className="py-2.5 px-3.5">
                  <div className="font-mono">{t.analytics.benchmarkCol}</div>
                  {colAxesTitle && (
                    <div className="text-[10.5px] font-sans font-normal text-[var(--pb-text-muted)] opacity-80 mt-0.5">
                      → {colAxesTitle}
                    </div>
                  )}
                </th>
                {heatmapColumns.map((col) => (
                  <th
                    key={col.key}
                    title={colAxesTitle ? `${colAxesTitle}: ${col.fullLabel}` : col.fullLabel}
                    className="py-2.5 px-3 text-center font-mono text-[11.5px] align-bottom"
                  >
                    {col.label}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody className="divide-y divide-[var(--pb-border)]">
              {heatmapTasks.map((taskId) => (
                <tr key={taskId} className="hover:bg-[var(--pb-surface-2)] transition">
                  <td className="py-3 px-3.5 font-mono text-[13px] font-semibold text-blue-700 dark:text-blue-400">
                    {taskId}
                  </td>
                  {heatmapColumns.map((col) => {
                    const cellTrials = cellTrialsMap.get(`${taskId}\0${col.key}`) ?? [];
                    if (cellTrials.length === 0) {
                      return (
                        <td
                          key={col.key}
                          className="py-2.5 px-2 text-center font-mono text-xs text-[var(--pb-text-muted)]"
                        >
                          —
                        </td>
                      );
                    }

                    if (cellTrials.length === 1) {
                      const cellTrial = cellTrials[0];
                      const disp = getTrialDisplayStatus(cellTrial);
                      const primaryChip = getTrialPrimaryMetricChip(cellTrial);
                      const cellStyle =
                        disp === 'passed'
                          ? 'bg-emerald-50 dark:bg-emerald-950/50 border-emerald-200 dark:border-emerald-800 text-emerald-800 dark:text-emerald-300'
                          : disp === 'evaluated'
                            ? primaryChip?.gateFailed
                              ? 'bg-amber-50 dark:bg-amber-950/50 border-amber-200 dark:border-amber-800 text-amber-900 dark:text-amber-300'
                              : 'bg-teal-50 dark:bg-teal-950/50 border-teal-200 dark:border-teal-800 text-teal-800 dark:text-teal-300'
                            : disp === 'pending_evaluation'
                              ? 'bg-sky-50 dark:bg-sky-950/50 border-sky-200 dark:border-sky-800 text-sky-700 dark:text-sky-300'
                              : disp === 'running' || disp === 'grading'
                                ? 'bg-blue-50 dark:bg-blue-950/50 border-blue-200 dark:border-blue-800 text-blue-800 dark:text-blue-300'
                                : disp === 'error'
                                  ? 'bg-rose-50 dark:bg-rose-950/50 border-rose-200 dark:border-rose-800 text-rose-800 dark:text-rose-300'
                                  : 'bg-amber-50 dark:bg-amber-950/50 border-amber-200 dark:border-amber-800 text-amber-900 dark:text-amber-300';

                      return (
                        <td key={col.key} className="py-2.5 px-2">
                          <button
                            onClick={() => onInspectTrialTrace(cellTrial.id)}
                            title={buildTrialEvalTooltip(cellTrial)}
                            className={`w-full rounded-lg border px-3 py-2 text-center transition hover:border-blue-500 cursor-pointer ${cellStyle}`}
                          >
                            <div className="text-[12px] font-bold font-mono tabular-nums">
                              {disp === 'evaluated' && primaryChip
                                ? primaryChip.text
                                : t.monitor.statuses[disp]}
                            </div>
                            {disp !== 'evaluated' && primaryChip && (
                              <div className="font-mono text-[11px] font-semibold opacity-90 tabular-nums mt-0.5">
                                {primaryChip.text}
                              </div>
                            )}
                            <div className="font-mono text-[11px] opacity-80 tabular-nums mt-0.5">
                              {cellTrial.turns}t ·{' '}
                              {formatNativeCost(
                                cellTrial.cost_native ?? cellTrial.cost_usd,
                                cellTrial.currency ?? job.currency
                              )}
                            </div>
                          </button>
                        </td>
                      );
                    }

                    // Multiple trials pooled in the same (condition, benchmark) cell
                    const total = cellTrials.length;
                    let passed = 0;
                    let failed = 0;
                    let evaluated = 0;
                    let error = 0;
                    let pendingEval = 0;
                    let active = 0;
                    let sumTurns = 0;
                    let sumCost = 0;

                    for (const tr of cellTrials) {
                      const st = getTrialDisplayStatus(tr);
                      if (st === 'passed') passed += 1;
                      else if (st === 'failed') failed += 1;
                      else if (st === 'evaluated') evaluated += 1;
                      else if (st === 'error') error += 1;
                      else if (st === 'pending_evaluation') pendingEval += 1;
                      else if (
                        st === 'running' ||
                        st === 'grading' ||
                        st === 'paused' ||
                        st === 'pending'
                      ) {
                        active += 1;
                      }
                      sumTurns += tr.turns || 0;
                      sumCost += tr.cost_native ?? tr.cost_usd ?? 0;
                    }

                    const gradedCount = passed + failed;
                    const avgTurns = sumTurns / total;
                    const avgCost = sumCost / total;
                    const cellCurrency =
                      cellTrials.find((tr) => tr.currency)?.currency ?? job.currency;

                    // Compute pooled primary numeric metric summary when non-binary
                    let pooledMetricLabel: string | null = null;
                    if (gradedCount === 0 && evaluated > 0) {
                      const primaryName = cellTrials.find((tr) => tr.reward?.primary_metric)
                        ?.reward?.primary_metric;
                      if (primaryName) {
                        const vals: number[] = [];
                        let unit: string | undefined;
                        for (const tr of cellTrials) {
                          const mv = tr.reward?.metrics?.[primaryName];
                          if (mv && typeof mv.number === 'number' && Number.isFinite(mv.number)) {
                            vals.push(mv.number);
                            if (!unit && mv.unit) unit = mv.unit;
                          }
                        }
                        if (vals.length > 0) {
                          const mean = vals.reduce((s, v) => s + v, 0) / vals.length;
                          pooledMetricLabel = formatNumericWithUnit(mean, unit, { compact: true });
                        }
                      }
                    }

                    let badgeText: string;
                    let cellStyle: string;
                    if (gradedCount === 0 && evaluated > 0) {
                      badgeText = pooledMetricLabel
                        ? `${pooledMetricLabel} (n=${evaluated})`
                        : `${evaluated}/${total} ${t.monitor.statuses.evaluated}`;
                      cellStyle =
                        'bg-teal-50 dark:bg-teal-950/50 border-teal-200 dark:border-teal-800 text-teal-800 dark:text-teal-300';
                    } else if (gradedCount === 0 && pendingEval > 0) {
                      badgeText = `${pendingEval}/${total} ${t.monitor.statuses.pending_evaluation}`;
                      cellStyle =
                        'bg-sky-50 dark:bg-sky-950/50 border-sky-200 dark:border-sky-800 text-sky-700 dark:text-sky-300';
                    } else if (gradedCount === 0 && active > 0) {
                      badgeText = `${active}/${total} ${t.monitor.statuses.running}`;
                      cellStyle =
                        'bg-blue-50 dark:bg-blue-950/50 border-blue-200 dark:border-blue-800 text-blue-800 dark:text-blue-300';
                    } else if (passed === total) {
                      badgeText = `${passed}/${total} ${t.analytics.passedShort}`;
                      cellStyle =
                        'bg-emerald-50 dark:bg-emerald-950/50 border-emerald-200 dark:border-emerald-800 text-emerald-800 dark:text-emerald-300';
                    } else if (passed > 0) {
                      badgeText = `${passed}/${total} ${t.analytics.passedShort}`;
                      cellStyle =
                        'bg-indigo-50 dark:bg-indigo-950/50 border-indigo-200 dark:border-indigo-800 text-indigo-800 dark:text-indigo-300';
                    } else if (error === total) {
                      badgeText = `0/${total} ${t.monitor.statuses.error}`;
                      cellStyle =
                        'bg-rose-50 dark:bg-rose-950/50 border-rose-200 dark:border-rose-800 text-rose-800 dark:text-rose-300';
                    } else {
                      badgeText = `0/${total} ${t.analytics.passedShort}`;
                      cellStyle =
                        'bg-amber-50 dark:bg-amber-950/50 border-amber-200 dark:border-amber-800 text-amber-900 dark:text-amber-300';
                    }

                    const tooltipLines = cellTrials.map((tr) => {
                      const st = getTrialDisplayStatus(tr);
                      const chip = getTrialPrimaryMetricChip(tr);
                      const expPrefix = tr.axes?.job ? `[${tr.axes.job}] ` : '';
                      const rep = tr.repeat_index > 1 ? ` r${tr.repeat_index}` : '';
                      const metricPart = chip ? ` · ${chip.text}` : '';
                      return `${expPrefix}${tr.id}${rep}: ${t.monitor.statuses[st]}${metricPart} (${tr.turns}t)`;
                    });

                    return (
                      <td key={col.key} className="py-2.5 px-2">
                        <button
                          onClick={() => onInspectTrialTrace(cellTrials[0].id)}
                          title={tooltipLines.join('\n')}
                          className={`w-full rounded-lg border px-3 py-2 text-center transition hover:border-blue-500 cursor-pointer ${cellStyle}`}
                        >
                          <div className="text-[12px] font-bold tabular-nums">{badgeText}</div>
                          <div className="font-mono text-[11px] opacity-80 tabular-nums mt-0.5">
                            {avgTurns.toFixed(1)}t · {formatNativeCost(avgCost, cellCurrency)}
                          </div>
                        </button>
                      </td>
                    );
                  })}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
};
