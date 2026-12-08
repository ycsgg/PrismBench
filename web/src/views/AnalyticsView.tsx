import React, { useMemo, useState } from 'react';
import {
  AlertTriangle,
  BarChart3,
  CheckCircle2,
  Cpu,
  Download,
  Flame,
  GitCompare,
  Globe,
  Layers,
  ShieldAlert,
  Sparkles,
  Terminal,
  XCircle,
  Zap,
} from 'lucide-react';
import type {
  Job,
  LLMTraceEvent,
  NetTraceEvent,
  ToolTraceEvent,
  TraceEvent,
  Trial,
} from '../types/prism';
import { getTracesForTrial } from '../data/mockRuns';
import { downloadAtifTrajectory } from '../utils/atifExport';
import { useI18n } from '../i18n';

export type AnalyticsSubTab = 'matrix' | 'trace' | 'diff';
type PivotAxis =
  | 'ablation_group'
  | 'model'
  | 'harness'
  | 'prompt'
  | 'context'
  | 'net_profile'
  | 'benchmark';

interface AnalyticsViewProps {
  jobs: Job[];
  selectedJobId: string;
  onSelectJob: (jobId: string) => void;
  subTab: AnalyticsSubTab;
  onChangeSubTab: (tab: AnalyticsSubTab) => void;
  selectedTrialId: string | null;
  onSelectTrialId: (trialId: string) => void;
  diffTaskId: string;
  onChangeDiffTaskId: (taskId: string) => void;
}

interface CellMetrics {
  count: number;
  passRate: number;
  avgCost: number;
  avgTokens: number;
  cachePct: number;
  avgTurns: number;
  timeout124Rate: number;
  searchCoverage: number;
  abandonRate: number;
}

function getAxisVal(tr: Trial, axis: PivotAxis): string {
  if (axis === 'ablation_group') return tr.ablation_group;
  return tr.axes[axis];
}

function aggregateTrials(trials: Trial[]): CellMetrics {
  const n = Math.max(1, trials.length);
  const passed = trials.filter((tr) => tr.status === 'passed').length;
  const avgCost = trials.reduce((s, tr) => s + tr.cost_usd, 0) / n;
  const totalIn = trials.reduce((s, tr) => s + tr.input_tokens, 0);
  const totalOut = trials.reduce((s, tr) => s + tr.output_tokens, 0);
  const totalCached = trials.reduce((s, tr) => s + tr.cached_tokens, 0);
  const avgTurns = trials.reduce((s, tr) => s + tr.turns, 0) / n;
  const with124 = trials.filter((tr) => tr.timeout_124_count > 0).length;
  const withSearch = trials.filter((tr) => tr.net_queries_count > 0).length;
  const abandoned = trials.filter((tr) => tr.post_search_abandoned).length;

  return {
    count: trials.length,
    passRate: (passed / n) * 100,
    avgCost,
    avgTokens: (totalIn + totalOut) / n,
    cachePct: totalIn > 0 ? (totalCached / totalIn) * 100 : 0,
    avgTurns,
    timeout124Rate: (with124 / n) * 100,
    searchCoverage: (withSearch / n) * 100,
    abandonRate: (abandoned / n) * 100,
  };
}

export const AnalyticsView: React.FC<AnalyticsViewProps> = ({
  jobs,
  selectedJobId,
  onSelectJob,
  subTab,
  onChangeSubTab,
  selectedTrialId,
  onSelectTrialId,
  diffTaskId,
  onChangeDiffTaskId,
}) => {
  const { t } = useI18n();
  const job = jobs.find((j) => j.id === selectedJobId) ?? jobs[jobs.length - 1] ?? jobs[0];

  const [rowAxis, setRowAxis] = useState<PivotAxis>('ablation_group');
  const [colAxis, setColAxis] = useState<'none' | PivotAxis>('none');
  const [baselineKey, setBaselineKey] = useState<string>('G1');

  const [streamFilter, setStreamFilter] = useState<{ llm: boolean; tool: boolean; net: boolean }>({
    llm: true,
    tool: true,
    net: true,
  });
  const [selectedSpanSeq, setSelectedSpanSeq] = useState<number | null>(null);

  const rowKeys = useMemo(
    () => Array.from(new Set(job.trials.map((tr) => getAxisVal(tr, rowAxis)))),
    [job, rowAxis]
  );
  const colKeys = useMemo(
    () =>
      colAxis === 'none'
        ? ['ALL']
        : Array.from(new Set(job.trials.map((tr) => getAxisVal(tr, colAxis)))),
    [job, colAxis]
  );

  const effectiveBaseline = rowKeys.includes(baselineKey) ? baselineKey : rowKeys[0] ?? '';

  const baselineMetricsByCol = useMemo(() => {
    const map: Record<string, CellMetrics> = {};
    for (const ck of colKeys) {
      const subset = job.trials.filter(
        (tr) =>
          getAxisVal(tr, rowAxis) === effectiveBaseline &&
          (colAxis === 'none' || getAxisVal(tr, colAxis) === ck)
      );
      map[ck] = aggregateTrials(subset);
    }
    return map;
  }, [job, rowAxis, colAxis, colKeys, effectiveBaseline]);

  const allTasks = useMemo(
    () => Array.from(new Set(job.trials.map((tr) => tr.axes.benchmark))),
    [job]
  );
  const allGroups = useMemo(
    () => Array.from(new Set(job.trials.map((tr) => tr.ablation_group))),
    [job]
  );

  const activeTrial = useMemo(() => {
    if (selectedTrialId) {
      const found = job.trials.find((tr) => tr.trial_id === selectedTrialId);
      if (found) return found;
    }
    return job.trials.find((tr) => tr.trial_id === 'tr_g3_grpc') ?? job.trials[0];
  }, [job, selectedTrialId]);

  const activeTraces = useMemo(
    () => (activeTrial ? getTracesForTrial(activeTrial) : []),
    [activeTrial]
  );

  const visibleTraces = useMemo(
    () => activeTraces.filter((ev) => streamFilter[ev.stream]),
    [activeTraces, streamFilter]
  );

  const selectedSpan: TraceEvent | null = useMemo(() => {
    if (selectedSpanSeq !== null) {
      const found = visibleTraces.find((e) => e.seq === selectedSpanSeq);
      if (found) return found;
    }
    return (
      visibleTraces.find((e) => e.stream === 'llm' && e.abandonment_inflection) ??
      visibleTraces[0] ??
      null
    );
  }, [visibleTraces, selectedSpanSeq]);

  const maxTimelineMs = useMemo(() => {
    if (activeTraces.length === 0) return 10000;
    return Math.max(...activeTraces.map((e) => e.offset_ms + e.duration_ms), 5000);
  }, [activeTraces]);

  const diffJob = jobs.find((j) => j.id === 'job_g1_g4_ablation') ?? job;
  const diffTasks = useMemo(
    () => Array.from(new Set(diffJob.trials.map((tr) => tr.axes.benchmark))),
    [diffJob]
  );
  const effectiveDiffTask = diffTasks.includes(diffTaskId) ? diffTaskId : diffTasks[0] ?? '';

  const diffTrials = useMemo(() => {
    return (['G2', 'G3', 'G4'] as const).map((code) => {
      const trial = diffJob.trials.find(
        (tr) => tr.axes.benchmark === effectiveDiffTask && tr.ablation_group === code
      );
      return {
        code,
        trial,
        traces: trial ? getTracesForTrial(trial) : [],
      };
    });
  }, [diffJob, effectiveDiffTask]);

  return (
    <div className="space-y-5">
      {/* Sub-tab & Dataset Selector */}
      <div className="surface-card rounded-xl p-3.5 flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2">
          {[
            { id: 'matrix' as const, label: t.analytics.tabMatrix, icon: BarChart3 },
            { id: 'trace' as const, label: t.analytics.tabTrace, icon: Flame },
            { id: 'diff' as const, label: t.analytics.tabDiff, icon: GitCompare },
          ].map((tab) => {
            const Icon = tab.icon;
            const active = subTab === tab.id;
            return (
              <button
                key={tab.id}
                onClick={() => onChangeSubTab(tab.id)}
                className={`inline-flex items-center gap-2 px-3.5 py-2 rounded-lg text-[13px] font-semibold transition cursor-pointer ${
                  active
                    ? 'bg-blue-600 text-white'
                    : 'bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-blue-400 border border-[var(--pb-border)]'
                }`}
              >
                <Icon className="w-4 h-4" />
                {tab.label}
              </button>
            );
          })}
        </div>

        <div className="flex items-center gap-2.5">
          <span className="text-[12.5px] font-medium text-[var(--pb-text-muted)]">
            {t.analytics.datasetLabel}:
          </span>
          <select
            value={job.id}
            onChange={(e) => onSelectJob(e.target.value)}
            className="px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] cursor-pointer"
          >
            {jobs.map((j) => (
              <option key={j.id} value={j.id}>
                {j.name} ({j.trials.length})
              </option>
            ))}
          </select>
        </div>
      </div>

      {/* TAB 1: INTERACTIVE PIVOT MATRIX & TASK HEATMAP */}
      {subTab === 'matrix' && (
        <div className="space-y-5">
          <div className="surface-card rounded-xl p-5 space-y-4">
            <div className="flex flex-wrap items-start justify-between gap-4">
              <div>
                <h2 className="text-[15.5px] font-bold">{t.analytics.pivotTitle}</h2>
                <p className="text-[13px] text-[var(--pb-text-muted)] mt-1">
                  {t.analytics.pivotDesc}
                </p>
              </div>
              <div className="flex flex-wrap items-center gap-3 text-[12.5px]">
                <label className="flex items-center gap-1.5">
                  <span className="text-[var(--pb-text-muted)]">{t.analytics.rowAxis}:</span>
                  <select
                    value={rowAxis}
                    onChange={(e) => setRowAxis(e.target.value as PivotAxis)}
                    className="px-2.5 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
                  >
                    {(Object.keys(t.analytics.axes) as PivotAxis[]).map((k) => (
                      <option key={k} value={k}>
                        {t.analytics.axes[k]}
                      </option>
                    ))}
                  </select>
                </label>

                <label className="flex items-center gap-1.5">
                  <span className="text-[var(--pb-text-muted)]">{t.analytics.colAxis}:</span>
                  <select
                    value={colAxis}
                    onChange={(e) => setColAxis(e.target.value as 'none' | PivotAxis)}
                    className="px-2.5 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
                  >
                    <option value="none">{t.analytics.colSummary}</option>
                    <option value="net_profile">{t.analytics.axes.net_profile}</option>
                    <option value="prompt">{t.analytics.axes.prompt}</option>
                    <option value="context">{t.analytics.axes.context}</option>
                    <option value="model">{t.analytics.axes.model}</option>
                    <option value="harness">{t.analytics.axes.harness}</option>
                  </select>
                </label>

                <label className="flex items-center gap-1.5">
                  <span className="text-[var(--pb-text-muted)]">{t.analytics.baseline}:</span>
                  <select
                    value={effectiveBaseline}
                    onChange={(e) => setBaselineKey(e.target.value)}
                    className="px-2.5 py-1.5 rounded-md border border-blue-300 dark:border-blue-700 bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 font-mono text-[12px] font-semibold"
                  >
                    {rowKeys.map((rk) => (
                      <option key={rk} value={rk}>
                        {rk}
                      </option>
                    ))}
                  </select>
                </label>
              </div>
            </div>

            <div className="overflow-x-auto">
              {colAxis === 'none' ? (
                <table className="w-full text-left border-collapse">
                  <thead>
                    <tr className="border-b border-[var(--pb-border)] text-[12px] font-semibold text-[var(--pb-text-muted)] bg-[var(--pb-surface-2)]">
                      <th className="py-3 px-3.5">{t.analytics.axes[rowAxis]}</th>
                      <th className="py-3 px-3.5 text-right">{t.analytics.thPass}</th>
                      <th className="py-3 px-3.5 text-right">{t.analytics.thCost}</th>
                      <th className="py-3 px-3.5 text-right">{t.analytics.thTokens}</th>
                      <th className="py-3 px-3.5 text-right">{t.analytics.thTurns}</th>
                      <th className="py-3 px-3.5 text-right">{t.analytics.thTimeout}</th>
                      <th className="py-3 px-3.5 text-right">{t.analytics.thSearchCov}</th>
                      <th className="py-3 px-3.5 text-right">{t.analytics.thAbandon}</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[var(--pb-border)] font-mono text-[13px] tabular-nums">
                    {rowKeys.map((rk) => {
                      const subset = job.trials.filter((tr) => getAxisVal(tr, rowAxis) === rk);
                      const m = aggregateTrials(subset);
                      const base = baselineMetricsByCol.ALL;
                      const isBase = rk === effectiveBaseline;
                      const passDelta = m.passRate - base.passRate;
                      const costDelta = m.avgCost - base.avgCost;
                      const abandonDelta = m.abandonRate - base.abandonRate;

                      return (
                        <tr
                          key={rk}
                          className={
                            isBase
                              ? 'bg-blue-50/50 dark:bg-blue-950/25'
                              : m.abandonRate > 0
                                ? 'bg-rose-50/40 dark:bg-rose-950/20'
                                : 'hover:bg-[var(--pb-surface-2)]'
                          }
                        >
                          <td className="py-3.5 px-3.5 font-bold">
                            <div className="flex items-center gap-2">
                              <span>{rk}</span>
                              {isBase && (
                                <span className="text-[11px] font-sans font-semibold px-2 py-0.5 rounded bg-blue-100 dark:bg-blue-950 text-blue-700 dark:text-blue-300">
                                  {t.analytics.baseTag}
                                </span>
                              )}
                              <span className="text-[11.5px] font-normal text-[var(--pb-text-muted)]">
                                n={m.count}
                              </span>
                            </div>
                          </td>
                          <td className="py-3.5 px-3.5 text-right">
                            <span className="font-bold text-[14px]">{m.passRate.toFixed(1)}%</span>
                            {!isBase && <DeltaPill value={passDelta} suffix="%" higherIsBetter />}
                          </td>
                          <td className="py-3.5 px-3.5 text-right">
                            <span>${m.avgCost.toFixed(3)}</span>
                            {!isBase && (
                              <DeltaPill value={costDelta} prefix="$" decimals={3} higherIsBetter={false} />
                            )}
                          </td>
                          <td className="py-3.5 px-3.5 text-right">
                            <span>{(m.avgTokens / 1000).toFixed(1)}k</span>
                            <span className="ml-1.5 text-[11.5px] text-emerald-700 dark:text-emerald-400">
                              ({m.cachePct.toFixed(0)}%)
                            </span>
                          </td>
                          <td className="py-3.5 px-3.5 text-right">{m.avgTurns.toFixed(1)}</td>
                          <td className="py-3.5 px-3.5 text-right">
                            <span
                              className={
                                m.timeout124Rate > 0
                                  ? 'text-amber-700 dark:text-amber-400 font-semibold'
                                  : ''
                              }
                            >
                              {m.timeout124Rate.toFixed(1)}%
                            </span>
                          </td>
                          <td className="py-3.5 px-3.5 text-right">{m.searchCoverage.toFixed(0)}%</td>
                          <td className="py-3.5 px-3.5 text-right">
                            <span
                              className={`font-bold ${
                                m.abandonRate > 0
                                  ? 'text-rose-700 dark:text-rose-400'
                                  : 'text-emerald-700 dark:text-emerald-400'
                              }`}
                            >
                              {m.abandonRate.toFixed(1)}%
                            </span>
                            {!isBase && abandonDelta !== 0 && (
                              <DeltaPill value={abandonDelta} suffix="%" higherIsBetter={false} />
                            )}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              ) : (
                <table className="w-full text-left border-collapse">
                  <thead>
                    <tr className="border-b border-[var(--pb-border)] text-[12px] font-semibold text-[var(--pb-text-muted)] bg-[var(--pb-surface-2)]">
                      <th className="py-3 px-3.5">
                        {rowAxis} \ {colAxis}
                      </th>
                      {colKeys.map((ck) => (
                        <th key={ck} className="py-3 px-3.5 font-mono">
                          {ck}
                        </th>
                      ))}
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[var(--pb-border)] font-mono text-[13px] tabular-nums">
                    {rowKeys.map((rk) => (
                      <tr key={rk}>
                        <td className="py-3.5 px-3.5 font-bold">{rk}</td>
                        {colKeys.map((ck) => {
                          const subset = job.trials.filter(
                            (tr) =>
                              getAxisVal(tr, rowAxis) === rk && getAxisVal(tr, colAxis) === ck
                          );
                          if (subset.length === 0) {
                            return (
                              <td key={ck} className="py-3.5 px-3.5 text-[var(--pb-text-muted)]">
                                —
                              </td>
                            );
                          }
                          const m = aggregateTrials(subset);
                          const base = baselineMetricsByCol[ck];
                          const delta = base && base.count > 0 ? m.passRate - base.passRate : 0;
                          return (
                            <td key={ck} className="py-3.5 px-3.5">
                              <div className="font-bold">
                                {m.passRate.toFixed(1)}%
                                {rk !== effectiveBaseline && base && base.count > 0 && (
                                  <DeltaPill value={delta} suffix="%" higherIsBetter />
                                )}
                              </div>
                              <div className="text-[11.5px] text-[var(--pb-text-muted)] mt-0.5">
                                ${m.avgCost.toFixed(3)} · {m.avgTurns.toFixed(1)}t · abnd{' '}
                                {m.abandonRate.toFixed(0)}%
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

          {/* Task Win/Loss Heatmap */}
          <div className="surface-card rounded-xl p-5 space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div>
                <h2 className="text-[15.5px] font-bold">{t.analytics.heatmapTitle}</h2>
                <p className="text-[13px] text-[var(--pb-text-muted)] mt-0.5">
                  {t.analytics.heatmapDesc}
                </p>
              </div>
              <div className="flex items-center gap-2 text-[12px] font-medium">
                <span className="px-2.5 py-0.5 rounded bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800">
                  {t.monitor.statuses.passed}
                </span>
                <span className="px-2.5 py-0.5 rounded bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border border-rose-200 dark:border-rose-800">
                  {t.monitor.statuses.abandoned}
                </span>
                <span className="px-2.5 py-0.5 rounded bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border border-amber-200 dark:border-amber-800">
                  {t.monitor.statuses.failed}
                </span>
              </div>
            </div>

            <div className="overflow-x-auto">
              <table className="w-full text-left border-collapse">
                <thead>
                  <tr className="border-b border-[var(--pb-border)] text-[12px] font-semibold text-[var(--pb-text-muted)]">
                    <th className="py-2.5 px-3.5">{t.analytics.axes.benchmark}</th>
                    {allGroups.map((g) => (
                      <th key={g} className="py-2.5 px-3.5 text-center font-mono">
                        {g}
                      </th>
                    ))}
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--pb-border)]">
                  {allTasks.map((taskId) => (
                    <tr key={taskId} className="hover:bg-[var(--pb-surface-2)] transition">
                      <td className="py-3 px-3.5">
                        <button
                          onClick={() => {
                            onChangeDiffTaskId(taskId);
                            onChangeSubTab('diff');
                          }}
                          className="text-left group cursor-pointer"
                        >
                          <div className="font-mono text-[13px] font-semibold text-blue-700 dark:text-blue-400 group-hover:underline flex items-center gap-1.5">
                            <span>{taskId}</span>
                            <GitCompare className="w-3.5 h-3.5 opacity-60 group-hover:opacity-100" />
                          </div>
                          <div className="text-[11.5px] text-[var(--pb-text-muted)] mt-0.5">
                            {t.analytics.clickOpenDiff}
                          </div>
                        </button>
                      </td>
                      {allGroups.map((g) => {
                        const cellTrial = job.trials.find(
                          (tr) => tr.axes.benchmark === taskId && tr.ablation_group === g
                        );
                        if (!cellTrial) {
                          return (
                            <td
                              key={g}
                              className="py-2.5 px-2 text-center font-mono text-xs text-[var(--pb-text-muted)]"
                            >
                              —
                            </td>
                          );
                        }
                        const cellStyle =
                          cellTrial.status === 'passed'
                            ? 'bg-emerald-50 dark:bg-emerald-950/50 border-emerald-200 dark:border-emerald-800 text-emerald-800 dark:text-emerald-300'
                            : cellTrial.status === 'abandoned'
                              ? 'bg-rose-50 dark:bg-rose-950/50 border-rose-300 dark:border-rose-800 text-rose-800 dark:text-rose-200'
                              : cellTrial.status === 'running'
                                ? 'bg-blue-50 dark:bg-blue-950/50 border-blue-200 dark:border-blue-800 text-blue-800 dark:text-blue-300'
                                : 'bg-amber-50 dark:bg-amber-950/50 border-amber-200 dark:border-amber-800 text-amber-900 dark:text-amber-300';

                        return (
                          <td key={g} className="py-2.5 px-2">
                            <button
                              onClick={() => {
                                onSelectTrialId(cellTrial.trial_id);
                                onChangeSubTab('trace');
                              }}
                              className={`w-full rounded-lg border px-3 py-2 text-center transition hover:border-blue-500 cursor-pointer ${cellStyle}`}
                            >
                              <div className="text-[12px] font-bold">
                                {t.monitor.statuses[cellTrial.status]}
                              </div>
                              <div className="font-mono text-[11px] opacity-80 tabular-nums mt-0.5">
                                {cellTrial.turns}t · ${cellTrial.cost_usd.toFixed(3)}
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
          </div>
        </div>
      )}

      {/* TAB 2: THREE-STREAM TIMELINE, FLAMEGRAPH & SPAN INSPECTOR */}
      {subTab === 'trace' && activeTrial && (
        <div className="space-y-4">
          <div className="surface-card rounded-xl p-4 flex flex-wrap items-center justify-between gap-3">
            <div className="flex flex-wrap items-center gap-3">
              <span className="text-[12.5px] font-semibold text-[var(--pb-text-muted)]">
                {t.analytics.trialLabel}:
              </span>
              <select
                value={activeTrial.trial_id}
                onChange={(e) => {
                  onSelectTrialId(e.target.value);
                  setSelectedSpanSeq(null);
                }}
                className="px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] font-semibold cursor-pointer"
              >
                {job.trials.map((tr) => (
                  <option key={tr.trial_id} value={tr.trial_id}>
                    [{tr.ablation_group}] {tr.trial_id} · {tr.axes.benchmark} (
                    {t.monitor.statuses[tr.status]})
                  </option>
                ))}
              </select>

              <div className="flex flex-wrap items-center gap-2">
                {(
                  [
                    { key: 'llm', label: t.analytics.streamLlm, hex: '#2563EB' },
                    { key: 'tool', label: t.analytics.streamTool, hex: '#4F46E5' },
                    { key: 'net', label: t.analytics.streamNet, hex: '#0284C7' },
                  ] as const
                ).map((s) => (
                  <button
                    key={s.key}
                    onClick={() =>
                      setStreamFilter((prev) => ({ ...prev, [s.key]: !prev[s.key] }))
                    }
                    className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md border text-[12px] font-semibold cursor-pointer transition ${
                      streamFilter[s.key]
                        ? 'border-blue-300 dark:border-blue-700 bg-blue-50 dark:bg-blue-950/60 text-[var(--pb-text)]'
                        : 'border-[var(--pb-border)] text-[var(--pb-text-muted)] opacity-55'
                    }`}
                  >
                    <span className="w-2.5 h-2.5 rounded-full" style={{ backgroundColor: s.hex }} />
                    {s.label}
                  </button>
                ))}
              </div>
            </div>

            <button
              onClick={() => downloadAtifTrajectory(activeTrial, activeTraces)}
              className="inline-flex items-center gap-2 px-4 py-2 rounded-lg bg-blue-600 hover:bg-blue-700 text-white text-[13px] font-semibold transition cursor-pointer"
            >
              <Download className="w-4 h-4" />
              {t.analytics.btnExportAtif}
            </button>
          </div>

          {/* Trial Summary Ribbon */}
          <div className="grid grid-cols-2 sm:grid-cols-5 gap-3 text-[13px] tabular-nums">
            <div className="surface-card rounded-xl p-3.5">
              <div className="text-[11.5px] text-[var(--pb-text-muted)]">{t.analytics.metricOutcome}</div>
              <div className="font-bold mt-1">
                {t.monitor.statuses[activeTrial.status]} (r={activeTrial.reward ?? '…'})
              </div>
            </div>
            <div className="surface-card rounded-xl p-3.5">
              <div className="text-[11.5px] text-[var(--pb-text-muted)]">
                {t.analytics.metricPromptNet}
              </div>
              <div className="font-mono text-[12px] font-bold mt-1 truncate">
                {activeTrial.axes.prompt} · {activeTrial.axes.net_profile}
              </div>
            </div>
            <div className="surface-card rounded-xl p-3.5">
              <div className="text-[11.5px] text-[var(--pb-text-muted)]">
                {t.analytics.metricTokens}
              </div>
              <div className="font-mono font-bold mt-1">
                {((activeTrial.input_tokens + activeTrial.output_tokens) / 1000).toFixed(1)}k (
                {activeTrial.input_tokens > 0
                  ? Math.round((activeTrial.cached_tokens / activeTrial.input_tokens) * 100)
                  : 0}
                %)
              </div>
            </div>
            <div className="surface-card rounded-xl p-3.5">
              <div className="text-[11.5px] text-[var(--pb-text-muted)]">
                {t.analytics.metricCostDur}
              </div>
              <div className="font-mono font-bold mt-1">
                ${activeTrial.cost_usd.toFixed(3)} · {(activeTrial.duration_ms / 1000).toFixed(1)}s
              </div>
            </div>
            <div className="surface-card rounded-xl p-3.5">
              <div className="text-[11.5px] text-[var(--pb-text-muted)]">
                {t.analytics.metricNetDrops}
              </div>
              <div className="font-mono font-bold mt-1">
                {activeTrial.vcr_hits_count} VCR · {activeTrial.content_guard_drops} drop
              </div>
            </div>
          </div>

          {/* Flamegraph + Span Detail Inspector */}
          <div className="grid grid-cols-1 xl:grid-cols-12 gap-5 items-start">
            <div className="xl:col-span-7 surface-card rounded-xl p-5 space-y-3">
              <div className="flex items-center justify-between pb-3 border-b border-[var(--pb-border)]">
                <div className="text-[14px] font-bold flex items-center gap-2">
                  <Flame className="w-4 h-4 text-blue-600 dark:text-blue-400" />
                  {t.analytics.flamegraphTitle}
                </div>
                <span className="font-mono text-[12px] text-[var(--pb-text-muted)] tabular-nums">
                  0ms → {(maxTimelineMs / 1000).toFixed(1)}s
                </span>
              </div>

              <div className="space-y-2.5">
                {visibleTraces.map((ev) => {
                  const isSelected = selectedSpan?.seq === ev.seq;
                  const leftPct = (ev.offset_ms / maxTimelineMs) * 100;
                  const widthPct = Math.max(4, (ev.duration_ms / maxTimelineMs) * 100);
                  const isInflection = ev.stream === 'llm' && ev.abandonment_inflection;

                  return (
                    <div
                      key={ev.seq}
                      onClick={() => setSelectedSpanSeq(ev.seq)}
                      className={`rounded-lg border p-3.5 transition cursor-pointer ${
                        isInflection
                          ? 'border-rose-400 dark:border-rose-700 bg-rose-50/70 dark:bg-rose-950/30'
                          : isSelected
                            ? 'border-blue-600 bg-blue-50/60 dark:bg-blue-950/35'
                            : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] hover:border-blue-400'
                      }`}
                    >
                      {isInflection && (
                        <div className="mb-2 flex items-center gap-1.5 text-[12px] font-bold text-rose-700 dark:text-rose-300">
                          <AlertTriangle className="w-4 h-4 text-rose-600" />
                          {t.analytics.inflectionBanner} (Turn {ev.turn})
                        </div>
                      )}

                      <div className="flex flex-wrap items-center justify-between gap-2 mb-2">
                        <div className="flex flex-wrap items-center gap-2 font-mono text-[12px]">
                          <span
                            className={`px-2 py-0.5 rounded font-bold uppercase text-[11px] ${
                              ev.stream === 'llm'
                                ? 'bg-blue-100 dark:bg-blue-950 text-blue-700 dark:text-blue-300'
                                : ev.stream === 'tool'
                                  ? 'bg-indigo-100 dark:bg-indigo-950 text-indigo-700 dark:text-indigo-300'
                                  : 'bg-sky-100 dark:bg-sky-950 text-sky-800 dark:text-sky-300'
                            }`}
                          >
                            {ev.stream} #{ev.seq}
                          </span>
                          <span className="text-[var(--pb-text-muted)]">T{ev.turn}</span>

                          {ev.stream === 'llm' && (
                            <>
                              <span className="font-semibold text-[var(--pb-text)]">{ev.model}</span>
                              {ev.prompt_mutations.map((m) => (
                                <span
                                  key={m}
                                  className="px-2 py-0.5 rounded bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border border-amber-200 dark:border-amber-800 text-[11px]"
                                >
                                  {m}
                                </span>
                              ))}
                              {ev.stripped_tools.length > 0 && (
                                <span className="px-2 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)] text-[11px]">
                                  strip:{ev.stripped_tools[0]}
                                </span>
                              )}
                            </>
                          )}

                          {ev.stream === 'tool' && (
                            <>
                              <span className="font-semibold text-[var(--pb-text)]">
                                {ev.pod} · {ev.cmd}
                              </span>
                              <span className="px-2 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)] text-[11px] uppercase">
                                {ev.pool}
                              </span>
                              {ev.cold_start_ms > 0 && (
                                <span className="inline-flex items-center gap-0.5 px-2 py-0.5 rounded bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 text-[11px]">
                                  <Zap className="w-3 h-3" />+{ev.cold_start_ms}ms
                                </span>
                              )}
                              {ev.exit_code === 124 && (
                                <span className="px-2 py-0.5 rounded bg-rose-100 dark:bg-rose-950 text-rose-700 dark:text-rose-300 font-bold text-[11px]">
                                  EXIT 124
                                </span>
                              )}
                            </>
                          )}

                          {ev.stream === 'net' && (
                            <>
                              <span className="font-semibold text-[var(--pb-text)] break-all">
                                {ev.domain} · {ev.query}
                              </span>
                              <NetActionBadge action={ev.action} />
                            </>
                          )}
                        </div>

                        <span className="font-mono text-[12px] text-[var(--pb-text-muted)] tabular-nums">
                          {ev.duration_ms}ms
                        </span>
                      </div>

                      {/* Gantt Track */}
                      <div className="h-3.5 w-full rounded bg-slate-200/75 dark:bg-slate-800 relative overflow-hidden">
                        {ev.stream === 'llm' && (
                          <div
                            style={{ left: `${leftPct}%`, width: `${widthPct}%` }}
                            className="absolute top-0 bottom-0 rounded flex overflow-hidden"
                            title={`TTFT ${ev.ttft_ms}ms + Decode ${ev.duration_ms - ev.ttft_ms}ms`}
                          >
                            <div
                              style={{
                                width: `${Math.min(100, (ev.ttft_ms / Math.max(1, ev.duration_ms)) * 100)}%`,
                              }}
                              className="bg-blue-300 dark:bg-blue-400"
                            />
                            <div className="flex-1 bg-blue-600" />
                          </div>
                        )}

                        {ev.stream === 'tool' && (
                          <div
                            style={{ left: `${leftPct}%`, width: `${widthPct}%` }}
                            className="absolute top-0 bottom-0 rounded flex overflow-hidden"
                          >
                            {ev.cold_start_ms > 0 && (
                              <div
                                style={{
                                  width: `${Math.min(100, (ev.cold_start_ms / Math.max(1, ev.duration_ms)) * 100)}%`,
                                }}
                                className="bg-amber-400"
                              />
                            )}
                            <div
                              className={`flex-1 ${ev.timed_out ? 'bg-rose-600' : 'bg-indigo-600'}`}
                            />
                          </div>
                        )}

                        {ev.stream === 'net' && (
                          <div
                            style={{ left: `${leftPct}%`, width: `${Math.max(3, widthPct)}%` }}
                            className={`absolute top-0 bottom-0 rounded ${
                              ev.action === 'content_guard_silenced'
                                ? 'bg-amber-500'
                                : ev.action === 'cache_hit'
                                  ? 'bg-emerald-600'
                                  : 'bg-sky-600'
                            }`}
                          />
                        )}
                      </div>
                    </div>
                  );
                })}
              </div>
            </div>

            {/* Structured Span Detail Inspector */}
            <div className="xl:col-span-5 surface-card rounded-xl p-5 space-y-4 sticky top-20">
              <div className="pb-3 border-b border-[var(--pb-border)] flex items-center justify-between">
                <span className="text-[14px] font-bold">{t.analytics.spanInspectorTitle}</span>
                {selectedSpan && (
                  <span className="font-mono text-[12px] text-[var(--pb-text-muted)]">
                    seq #{selectedSpan.seq} · +{selectedSpan.offset_ms}ms
                  </span>
                )}
              </div>

              {selectedSpan?.stream === 'llm' && <LLMSpanDetails ev={selectedSpan} />}
              {selectedSpan?.stream === 'tool' && <ToolSpanDetails ev={selectedSpan} />}
              {selectedSpan?.stream === 'net' && <NetSpanDetails ev={selectedSpan} />}
            </div>
          </div>
        </div>
      )}

      {/* TAB 3: SIDE-BY-SIDE TRAJECTORY DIFF (G2 vs G3 vs G4) */}
      {subTab === 'diff' && (
        <div className="space-y-5">
          <div className="surface-card rounded-xl p-5 flex flex-wrap items-center justify-between gap-3">
            <div>
              <h2 className="text-[15.5px] font-bold flex items-center gap-2">
                <GitCompare className="w-4 h-4 text-blue-600 dark:text-blue-400" />
                {t.analytics.diffTitle}
              </h2>
              <p className="text-[13px] text-[var(--pb-text-muted)] mt-1">
                {t.analytics.diffDesc}
              </p>
            </div>

            <div className="flex items-center gap-2.5">
              <span className="text-[12.5px] font-medium text-[var(--pb-text-muted)]">
                {t.analytics.diffTaskLabel}:
              </span>
              <select
                value={effectiveDiffTask}
                onChange={(e) => onChangeDiffTaskId(e.target.value)}
                className="px-3 py-2 rounded-lg border border-blue-300 dark:border-blue-700 bg-blue-50 dark:bg-blue-950/60 font-mono text-[12.5px] font-semibold text-blue-700 dark:text-blue-300 cursor-pointer"
              >
                {diffTasks.map((tid) => (
                  <option key={tid} value={tid}>
                    {tid}
                  </option>
                ))}
              </select>
            </div>
          </div>

          <div className="grid grid-cols-1 lg:grid-cols-3 gap-4 items-start">
            {diffTrials.map(({ code, trial, traces }) => {
              if (!trial) return null;
              const isG3 = code === 'G3';
              const isG4 = code === 'G4';
              const accent = isG3 ? '#DC2626' : isG4 ? '#059669' : '#2563EB';

              return (
                <div
                  key={code}
                  className="surface-card rounded-xl overflow-hidden flex flex-col"
                >
                  <div
                    className="p-4 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)]"
                    style={{ borderTop: `3px solid ${accent}` }}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-[13.5px] font-bold" style={{ color: accent }}>
                        {code}: {t.overview.gLabels[code]}
                      </span>
                      <span
                        className={`inline-flex items-center gap-1 text-[11.5px] font-semibold px-2.5 py-0.5 rounded border ${
                          trial.status === 'passed'
                            ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800'
                            : trial.status === 'abandoned'
                              ? 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800'
                              : 'bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border-amber-200 dark:border-amber-800'
                        }`}
                      >
                        {trial.status === 'passed' ? (
                          <CheckCircle2 className="w-3.5 h-3.5" />
                        ) : trial.status === 'abandoned' ? (
                          <AlertTriangle className="w-3.5 h-3.5" />
                        ) : (
                          <XCircle className="w-3.5 h-3.5" />
                        )}
                        {t.monitor.statuses[trial.status]}
                      </span>
                    </div>
                    <div className="mt-2 flex flex-wrap gap-2.5 font-mono text-[12px] text-[var(--pb-text-muted)] tabular-nums">
                      <span>
                        {trial.turns} {t.analytics.turnsShort}
                      </span>
                      <span>·</span>
                      <span>${trial.cost_usd.toFixed(3)}</span>
                      <span>·</span>
                      <span>
                        {trial.net_queries_count} {t.analytics.netQueriesShort}
                      </span>
                    </div>
                  </div>

                  <div className="p-3.5 space-y-2.5 flex-1">
                    {traces.map((ev) => {
                      const isInflection = ev.stream === 'llm' && ev.abandonment_inflection;
                      return (
                        <div
                          key={ev.seq}
                          className={`rounded-lg border p-3 text-[12.5px] ${
                            isInflection
                              ? 'border-rose-300 dark:border-rose-700 bg-rose-50/70 dark:bg-rose-950/30'
                              : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)]'
                          }`}
                        >
                          <div className="flex items-center justify-between gap-1 font-mono text-[11px] mb-1.5">
                            <span className="font-bold uppercase text-blue-700 dark:text-blue-400">
                              {ev.stream} · T{ev.turn}
                            </span>
                            <span className="text-[var(--pb-text-muted)] tabular-nums">
                              {ev.duration_ms}ms
                            </span>
                          </div>

                          {ev.stream === 'llm' && (
                            <div className="space-y-1.5">
                              {ev.prompt_mutations.length > 0 && (
                                <span className="inline-block font-mono text-[11px] px-2 py-0.5 rounded bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border border-amber-200 dark:border-amber-800">
                                  {ev.prompt_mutations.join(', ')}
                                </span>
                              )}
                              {isInflection && (
                                <div className="text-[11.5px] font-bold text-rose-700 dark:text-rose-300">
                                  ⚠ {t.analytics.inflectionBanner}
                                </div>
                              )}
                              <p className="text-[12.5px] text-[var(--pb-text)] leading-relaxed">
                                {ev.response_preview.thought_summary}
                              </p>
                            </div>
                          )}

                          {ev.stream === 'tool' && (
                            <div className="space-y-1">
                              <div className="font-mono text-[12px] text-[var(--pb-text)] break-all">
                                $ {ev.cmd} {ev.args.join(' ')}
                              </div>
                              <div className="flex items-center gap-2 font-mono text-[11px]">
                                <span
                                  className={
                                    ev.exit_code === 0
                                      ? 'text-emerald-700 dark:text-emerald-400 font-semibold'
                                      : 'text-rose-700 dark:text-rose-400 font-bold'
                                  }
                                >
                                  exit {ev.exit_code}
                                  {ev.timed_out ? ' (TIMEOUT)' : ''}
                                </span>
                                <span className="text-[var(--pb-text-muted)]">· {ev.pod}</span>
                              </div>
                            </div>
                          )}

                          {ev.stream === 'net' && (
                            <div className="space-y-1.5">
                              <div className="flex flex-wrap items-center justify-between gap-1">
                                <span className="font-mono text-[11.5px] font-semibold">
                                  {ev.domain}
                                </span>
                                <NetActionBadge action={ev.action} />
                              </div>
                              <p className="text-[12px] text-[var(--pb-text-secondary)] leading-relaxed">
                                {ev.detail_note}
                              </p>
                            </div>
                          )}
                        </div>
                      );
                    })}
                  </div>

                  <div className="px-4 py-3 border-t border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex items-center justify-between">
                    <button
                      onClick={() => {
                        onSelectJob(diffJob.id);
                        onSelectTrialId(trial.trial_id);
                        onChangeSubTab('trace');
                      }}
                      className="text-[12.5px] font-semibold text-blue-600 dark:text-blue-400 hover:underline cursor-pointer"
                    >
                      {t.analytics.btnOpenFlamegraph}
                    </button>
                    <button
                      onClick={() => downloadAtifTrajectory(trial, traces)}
                      className="inline-flex items-center gap-1 font-mono text-[11.5px] text-[var(--pb-text-muted)] hover:text-[var(--pb-text)] cursor-pointer"
                    >
                      <Download className="w-3.5 h-3.5" />
                      ATIF
                    </button>
                  </div>
                </div>
              );
            })}
          </div>
        </div>
      )}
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
  if (Math.abs(value) < 0.0005) {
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

const NetActionBadge: React.FC<{ action: NetTraceEvent['action'] }> = ({ action }) => {
  const { t } = useI18n();
  const clsMap: Record<NetTraceEvent['action'], string> = {
    cache_hit:
      'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800',
    content_guard_silenced:
      'bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border-amber-200 dark:border-amber-800',
    time_cutoff_filtered:
      'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800',
    domain_blocked:
      'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800',
    allow:
      'bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)] border-[var(--pb-border)]',
  };
  return (
    <span className={`font-mono text-[11px] font-semibold px-2 py-0.5 rounded border ${clsMap[action]}`}>
      {t.analytics.netActions[action]}
    </span>
  );
};

const LLMSpanDetails: React.FC<{ ev: LLMTraceEvent }> = ({ ev }) => {
  const { t } = useI18n();
  return (
    <div className="space-y-3.5 text-[13px]">
      <div className="flex flex-wrap gap-2 font-mono text-[11.5px]">
        <span className="px-2.5 py-1 rounded bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 border border-blue-200 dark:border-blue-800">
          {ev.client_protocol} → {ev.upstream_protocol}
        </span>
        <span className="px-2.5 py-1 rounded bg-[var(--pb-surface-2)] border border-[var(--pb-border)]">
          TTFT {ev.ttft_ms}ms / {ev.duration_ms}ms
        </span>
        <span className="px-2.5 py-1 rounded bg-emerald-50 dark:bg-emerald-950/50 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800">
          ${ev.cost_usd.toFixed(4)}
        </span>
      </div>

      <div className="grid grid-cols-3 gap-2.5 font-mono text-[12px] tabular-nums">
        <div className="surface-panel rounded-lg p-2.5">
          <div className="text-[11px] text-[var(--pb-text-muted)]">INPUT</div>
          <div className="font-bold mt-0.5">{ev.input_tokens.toLocaleString()}</div>
        </div>
        <div className="surface-panel rounded-lg p-2.5">
          <div className="text-[11px] text-[var(--pb-text-muted)]">CACHED</div>
          <div className="font-bold text-emerald-700 dark:text-emerald-400 mt-0.5">
            {ev.cached_tokens.toLocaleString()}
          </div>
        </div>
        <div className="surface-panel rounded-lg p-2.5">
          <div className="text-[11px] text-[var(--pb-text-muted)]">OUTPUT</div>
          <div className="font-bold mt-0.5">{ev.output_tokens.toLocaleString()}</div>
        </div>
      </div>

      {ev.prompt_mutations.length > 0 && (
        <div className="rounded-lg border border-amber-200 dark:border-amber-800 bg-amber-50/70 dark:bg-amber-950/35 p-3">
          <div className="text-[12px] font-bold text-amber-800 dark:text-amber-300 flex items-center gap-1.5 mb-1">
            <Sparkles className="w-3.5 h-3.5" />
            {t.analytics.gatewayMutationTitle}: {ev.prompt_mutations.join(', ')}
          </div>
          <div className="font-mono text-[11.5px] text-[var(--pb-text-secondary)]">
            {ev.request_preview.system_tail}
          </div>
        </div>
      )}

      <div className="space-y-1.5">
        <div className="text-[12px] font-semibold text-[var(--pb-text-muted)]">
          {t.analytics.thoughtTitle}
        </div>
        <div className="rounded-lg bg-[var(--pb-surface-2)] border border-[var(--pb-border)] p-3 leading-relaxed">
          {ev.response_preview.thought_summary}
        </div>
      </div>

      <div className="space-y-1.5">
        <div className="text-[12px] font-semibold text-[var(--pb-text-muted)]">
          {t.analytics.assistantTitle}
        </div>
        <div className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-3 font-mono text-[12px] leading-relaxed">
          {ev.response_preview.assistant_text}
        </div>
      </div>

      {ev.tool_calls.length > 0 && (
        <div className="space-y-1.5">
          <div className="text-[12px] font-semibold text-[var(--pb-text-muted)]">
            {t.analytics.toolCallsTitle}
          </div>
          {ev.tool_calls.map((tc) => (
            <div
              key={tc.id}
              className="rounded-lg bg-blue-50/60 dark:bg-blue-950/40 border border-blue-200 dark:border-blue-800 p-2.5 font-mono text-[12px]"
            >
              <strong className="text-blue-700 dark:text-blue-300">{tc.name}</strong>:{' '}
              {tc.arguments_preview}
            </div>
          ))}
        </div>
      )}
    </div>
  );
};

const ToolSpanDetails: React.FC<{ ev: ToolTraceEvent }> = ({ ev }) => {
  const { t } = useI18n();
  return (
    <div className="space-y-3.5 text-[13px]">
      <div className="flex flex-wrap gap-2 font-mono text-[11.5px]">
        <span className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border border-indigo-200 dark:border-indigo-800">
          <Cpu className="w-3.5 h-3.5" />
          {ev.pod}
        </span>
        <span className="px-2.5 py-1 rounded bg-[var(--pb-surface-2)] border border-[var(--pb-border)] uppercase">
          {ev.pool} · {ev.mode}
        </span>
        <span
          className={`px-2.5 py-1 rounded font-bold ${
            ev.exit_code === 0
              ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300'
              : 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300'
          }`}
        >
          exit {ev.exit_code}
          {ev.timed_out ? ' (TIMEOUT 124)' : ''}
        </span>
      </div>

      <div className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-3 font-mono text-[12px] flex items-center gap-2">
        <Terminal className="w-4 h-4 text-blue-400 shrink-0" />
        <span className="break-all">
          {ev.cmd} {ev.args.join(' ')}
        </span>
      </div>

      <div className="grid grid-cols-2 gap-3 font-mono text-[12.5px] tabular-nums">
        <div className="surface-panel rounded-lg p-3">
          <div className="text-[11px] text-[var(--pb-text-muted)]">{t.analytics.coldStart}</div>
          <div className="font-bold text-amber-700 dark:text-amber-400 mt-0.5">
            {ev.cold_start_ms} ms
          </div>
        </div>
        <div className="surface-panel rounded-lg p-3">
          <div className="text-[11px] text-[var(--pb-text-muted)]">{t.analytics.warmExec}</div>
          <div className="font-bold mt-0.5">{Math.max(0, ev.duration_ms - ev.cold_start_ms)} ms</div>
        </div>
      </div>

      {ev.stdout_preview && (
        <div>
          <div className="font-mono text-[11.5px] text-[var(--pb-text-muted)] mb-1">stdout</div>
          <pre className="rounded-lg bg-[var(--pb-code-bg)] text-emerald-300 p-3 font-mono text-[12px] whitespace-pre-wrap overflow-x-auto">
            {ev.stdout_preview}
          </pre>
        </div>
      )}

      {ev.stderr_preview && (
        <div>
          <div className="font-mono text-[11.5px] text-rose-600 mb-1">stderr</div>
          <pre className="rounded-lg bg-rose-950 text-rose-200 border border-rose-800 p-3 font-mono text-[12px] whitespace-pre-wrap">
            {ev.stderr_preview}
          </pre>
        </div>
      )}
    </div>
  );
};

const NetSpanDetails: React.FC<{ ev: NetTraceEvent }> = ({ ev }) => {
  const { t } = useI18n();
  return (
    <div className="space-y-3.5 text-[13px]">
      <div className="flex flex-wrap items-center gap-2 font-mono text-[11.5px]">
        <span className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-sky-50 dark:bg-sky-950/60 text-sky-800 dark:text-sky-300 border border-sky-200 dark:border-sky-800">
          <Globe className="w-3.5 h-3.5" />
          {ev.mode}
        </span>
        <NetActionBadge action={ev.action} />
        <span className="px-2.5 py-1 rounded bg-[var(--pb-surface-2)] border border-[var(--pb-border)]">
          HTTP {ev.status_code}
        </span>
      </div>

      <div className="surface-panel rounded-lg p-3.5 space-y-2 font-mono text-[12px]">
        <div>
          <span className="text-[var(--pb-text-muted)]">URL: </span>
          <span className="break-all">{ev.url}</span>
        </div>
        <div>
          <span className="text-[var(--pb-text-muted)]">Query: </span>
          <span>{ev.query}</span>
        </div>
        <div>
          <span className="text-[var(--pb-text-muted)]">Payload: </span>
          <span className="tabular-nums">
            {ev.bytes.toLocaleString()} bytes · {ev.duration_ms}ms
          </span>
        </div>
      </div>

      <div className="rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50/50 dark:bg-blue-950/30 p-3.5">
        <div className="text-[12px] font-bold text-blue-800 dark:text-blue-300 flex items-center gap-1.5 mb-1">
          {ev.action === 'content_guard_silenced' ? (
            <ShieldAlert className="w-4 h-4 text-amber-600" />
          ) : (
            <Layers className="w-4 h-4" />
          )}
          {t.analytics.netAuditDecision}
        </div>
        <p className="text-[12.5px] leading-relaxed text-[var(--pb-text)]">{ev.detail_note}</p>
      </div>
    </div>
  );
};
