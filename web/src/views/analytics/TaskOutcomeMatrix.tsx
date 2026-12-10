import React, { useMemo, useState } from 'react';
import { BarChart3, Table2 } from 'lucide-react';
import type { Job, Trial } from '../../types/prism';
import { formatNativeCost, getTrialDisplayStatus } from '../../utils/apiClient';
import { formatAxisLabel, isHarnessParamAxis } from '../../utils/trialFormat';
import { useI18n } from '../../i18n';
import { AnalysisChartPanel } from './AnalysisChartPanel';

export interface TaskOutcomeMatrixProps {
  job: Job;
  trials: Trial[];
  varyingAxes: string[];
  onInspectTrialTrace: (trialId: string) => void;
}

export const TaskOutcomeMatrix: React.FC<TaskOutcomeMatrixProps> = ({
  job,
  trials,
  varyingAxes,
  onInspectTrialTrace,
}) => {
  const { t } = useI18n();
  const [viewMode, setViewMode] = useState<'table' | 'chart'>('table');

  const heatmapTasks = useMemo(
    () => Array.from(new Set(trials.map((tr) => tr.axes?.benchmark || '—'))),
    [trials]
  );

  const varyingNonBenchAxes = useMemo(
    () => varyingAxes.filter((ax) => ax !== 'benchmark'),
    [varyingAxes]
  );

  const conditionLabel = (tr: Trial) => {
    if (varyingNonBenchAxes.length === 0) return t.analytics.baselineConfigLabel;
    const parts = varyingNonBenchAxes
      .filter((ax) => !(isHarnessParamAxis(ax) && !tr.axes?.[ax]))
      .map((ax) => `${formatAxisLabel(ax)}=${tr.axes?.[ax] || '—'}`);
    return parts.length > 0 ? parts.join(' · ') : t.analytics.baselineConfigLabel;
  };

  const heatmapConditions = useMemo(
    () => Array.from(new Set(trials.map(conditionLabel))),
    [trials, varyingNonBenchAxes, t.analytics.baselineConfigLabel]
  );

  return (
    <div className="surface-card rounded-xl p-5 space-y-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h2 className="text-[15.5px] font-bold">{t.analytics.heatmapTitle}</h2>
          <p className="text-[13px] text-[var(--pb-text-muted)] mt-0.5">
            {viewMode === 'table' ? t.analytics.heatmapDesc : t.analytics.chartModeDesc}
          </p>
        </div>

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

      {viewMode === 'chart' ? (
        <AnalysisChartPanel job={job} trials={trials} />
      ) : (
      <div className="overflow-x-auto">
        <table className="w-full text-left border-collapse">
          <thead>
            <tr className="border-b border-[var(--pb-border)] text-[12px] font-semibold text-[var(--pb-text-muted)]">
              <th className="py-2.5 px-3.5 font-mono">benchmark</th>
              {heatmapConditions.map((cond) => (
                <th key={cond} className="py-2.5 px-3 text-center font-mono text-[11.5px]">
                  {cond}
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
                {heatmapConditions.map((cond) => {
                  const cellTrial = trials.find(
                    (tr) => (tr.axes?.benchmark || '—') === taskId && conditionLabel(tr) === cond
                  );
                  if (!cellTrial) {
                    return (
                      <td
                        key={cond}
                        className="py-2.5 px-2 text-center font-mono text-xs text-[var(--pb-text-muted)]"
                      >
                        —
                      </td>
                    );
                  }
                  const disp = getTrialDisplayStatus(cellTrial);
                  const cellStyle =
                    disp === 'passed'
                      ? 'bg-emerald-50 dark:bg-emerald-950/50 border-emerald-200 dark:border-emerald-800 text-emerald-800 dark:text-emerald-300'
                      : disp === 'pending_evaluation'
                        ? 'bg-sky-50 dark:bg-sky-950/50 border-sky-200 dark:border-sky-800 text-sky-700 dark:text-sky-300'
                        : disp === 'running' || disp === 'grading'
                          ? 'bg-blue-50 dark:bg-blue-950/50 border-blue-200 dark:border-blue-800 text-blue-800 dark:text-blue-300'
                          : disp === 'error'
                            ? 'bg-rose-50 dark:bg-rose-950/50 border-rose-200 dark:border-rose-800 text-rose-800 dark:text-rose-300'
                            : 'bg-amber-50 dark:bg-amber-950/50 border-amber-200 dark:border-amber-800 text-amber-900 dark:text-amber-300';

                  return (
                    <td key={cond} className="py-2.5 px-2">
                      <button
                        onClick={() => onInspectTrialTrace(cellTrial.id)}
                        className={`w-full rounded-lg border px-3 py-2 text-center transition hover:border-blue-500 cursor-pointer ${cellStyle}`}
                      >
                        <div className="text-[12px] font-bold">{t.monitor.statuses[disp]}</div>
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
