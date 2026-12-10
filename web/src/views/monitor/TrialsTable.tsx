import React, { useState } from 'react';
import {
  AlertTriangle,
  ArrowUpRight,
  CheckCircle2,
  ClipboardCheck,
  Clock,
  ExternalLink,
  Package,
  Pause,
  Play,
  Radio,
  RotateCcw,
  Search,
  StopCircle,
  XCircle,
} from 'lucide-react';
import type { Job, Trial } from '../../types/prism';
import {
  formatNativeCost,
  getTrialDisplayStatus,
  type OpenPrismTrajPayload,
} from '../../utils/apiClient';
import { formatWallClock } from '../../utils/trialFormat';
import { getTrialRuntime } from '../../utils/trialRuntime';
import { useI18n } from '../../i18n';
import { getLiveDurationMs, STATUS_STYLE } from './monitorStyles';

const STATUS_FILTER_OPTIONS = [
  'all',
  'running',
  'paused',
  'passed',
  'pending_evaluation',
  'failed',
  'error',
  'pending',
] as const;

export interface TrialsTableProps {
  job: Job;
  trials: Trial[];
  jobCurrency: string;
  nowMs: number;
  searchText: string;
  statusFilter: string;
  drawerTrialId: string | null;
  isJobPaused: boolean;
  stoppingTrialId: string | null;
  pausingTrialId: string | null;
  retryingTrialId: string | null;
  openingPrismTraj?: boolean;
  canPauseTrial: boolean;
  canResumeTrial: boolean;
  canRetryTrial: boolean;
  onChangeSearch: (value: string) => void;
  onChangeStatusFilter: (status: string) => void;
  onToggleDrawer: (trialId: string) => void;
  onOpenLiveTrace: (trialId: string) => void;
  onPauseOrResumeTrial: (trialId: string, currentlyPaused: boolean) => void;
  onStopTrial: (trialId: string) => void;
  onRetryTrial: (trialId: string) => void;
  onInspectTrial: (jobId: string, trialId: string) => void;
  onOpenInPrismTraj?: (jobId: string, opts?: OpenPrismTrajPayload) => void;
}

export const TrialsTable: React.FC<TrialsTableProps> = ({
  job,
  trials,
  jobCurrency,
  nowMs,
  searchText,
  statusFilter,
  drawerTrialId,
  isJobPaused,
  stoppingTrialId,
  pausingTrialId,
  retryingTrialId,
  openingPrismTraj,
  canPauseTrial,
  canResumeTrial,
  canRetryTrial,
  onChangeSearch,
  onChangeStatusFilter,
  onToggleDrawer,
  onOpenLiveTrace,
  onPauseOrResumeTrial,
  onStopTrial,
  onRetryTrial,
  onInspectTrial,
  onOpenInPrismTraj,
}) => {
  const { t } = useI18n();
  const [confirmRetryTrialId, setConfirmRetryTrialId] = useState<string | null>(null);

  return (
    <div className="surface-card rounded-xl overflow-hidden">
      <div className="p-4 border-b border-[var(--pb-border)] flex flex-wrap items-center justify-between gap-3 bg-[var(--pb-surface-2)]">
        <div className="relative flex-1 min-w-[220px] max-w-md">
          <Search className="w-4 h-4 text-[var(--pb-text-muted)] absolute left-3 top-1/2 -translate-y-1/2" />
          <input
            value={searchText}
            onChange={(e) => onChangeSearch(e.target.value)}
            placeholder={t.monitor.searchPlaceholder}
            className="w-full pl-9 pr-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[13px] focus:outline-none focus:border-blue-600"
          />
        </div>
        <div className="flex flex-wrap gap-1.5">
          {STATUS_FILTER_OPTIONS.map((st) => (
            <button
              key={st}
              onClick={() => onChangeStatusFilter(st)}
              className={`px-2.5 py-1.5 rounded-md text-[12px] font-medium cursor-pointer transition ${
                statusFilter === st
                  ? 'bg-blue-600 text-white'
                  : 'bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[var(--pb-text-secondary)] hover:border-blue-400'
              }`}
            >
              {st === 'all' ? t.monitor.filterAll : t.monitor.statuses[st]}
            </button>
          ))}
        </div>
      </div>

      <div className="overflow-x-auto">
        <table className="w-full text-left border-collapse">
          <thead>
            <tr className="border-b border-[var(--pb-border)] text-[12px] font-semibold text-[var(--pb-text-muted)] bg-[var(--pb-surface-2)]">
              <th className="py-3 px-3.5">{t.monitor.colTrial}</th>
              <th className="py-3 px-3.5">{t.monitor.colTaskStack}</th>
              <th className="py-3 px-3.5">{t.monitor.colStatus}</th>
              <th className="py-3 px-3.5 text-right">{t.monitor.colTurns}</th>
              <th className="py-3 px-3.5 text-right">{t.monitor.colTokens}</th>
              <th className="py-3 px-3.5 text-right">{t.monitor.colCost}</th>
              <th className="py-3 px-3.5 text-right">{t.monitor.colDuration}</th>
              <th className="py-3 px-3.5 text-right">{t.monitor.colActions}</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-[var(--pb-border)] text-[13px]">
            {trials.map((tr) => {
              const disp = getTrialDisplayStatus(tr);
              const rt = getTrialRuntime(tr);
              const cachePct =
                tr.input_tokens > 0
                  ? Math.round((tr.cached_tokens / tr.input_tokens) * 100)
                  : 0;
              const st = STATUS_STYLE[disp];
              const maxTurns = tr.budget?.max_turns;
              const isDrawerOpen = drawerTrialId === tr.id;
              const isPulsing = disp === 'running' || disp === 'grading';
              const pauseCount = rt.pause_count ?? 0;
              const frozenMemMB = rt.frozen_memory_mb ?? 0;
              const autoRetryCount = rt.auto_retry_count ?? 0;

              return (
                <tr
                  key={tr.id}
                  onClick={() => onToggleDrawer(tr.id)}
                  className={`transition cursor-pointer ${
                    isDrawerOpen
                      ? 'bg-blue-50/75 dark:bg-blue-950/35'
                      : 'hover:bg-blue-50/40 dark:hover:bg-blue-950/20'
                  }`}
                >
                  <td className="py-3 px-3.5 font-mono whitespace-nowrap">
                    <button
                      type="button"
                      onClick={(e) => {
                        e.stopPropagation();
                        onOpenLiveTrace(tr.id);
                      }}
                      title={t.monitor.btnLiveTrace}
                      className="group inline-flex items-center gap-1 font-semibold text-[12.5px] text-blue-600 dark:text-blue-400 hover:underline cursor-pointer text-left"
                    >
                      <span>{tr.id}</span>
                    </button>
                    {tr.repeat_index > 1 && (
                      <div className="text-[11px] text-[var(--pb-text-muted)]">
                        r{tr.repeat_index}
                      </div>
                    )}
                  </td>
                  <td className="py-3 px-3.5">
                    <div className="flex flex-wrap items-center gap-1.5 font-mono text-[11.5px]">
                      {tr.axes?.harness && (
                        <span className="px-1.5 py-0.5 rounded bg-cyan-50 dark:bg-cyan-950/60 text-cyan-800 dark:text-cyan-300 border border-cyan-200 dark:border-cyan-800 font-semibold">
                          {tr.axes.harness}
                        </span>
                      )}
                      {tr.axes?.benchmark && (
                        <span className="px-1.5 py-0.5 rounded bg-sky-50 dark:bg-sky-950/60 text-sky-800 dark:text-sky-300 border border-sky-200 dark:border-sky-800 font-semibold">
                          {tr.axes.benchmark}
                        </span>
                      )}
                      {tr.axes?.model && (
                        <span className="px-1.5 py-0.5 rounded bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border border-indigo-200 dark:border-indigo-800">
                          {tr.axes.model}
                        </span>
                      )}
                      {tr.axes?.net_profile && (
                        <span className="text-[var(--pb-text-muted)]">{tr.axes.net_profile}</span>
                      )}
                    </div>
                    {tr.error && (
                      <div
                        title={tr.error}
                        className="text-[11.5px] text-rose-600 dark:text-rose-400 mt-1 truncate max-w-lg font-mono"
                      >
                        {tr.error}
                      </div>
                    )}
                  </td>
                  <td className="py-3 px-3.5 whitespace-nowrap">
                    <span
                      className={`inline-flex items-center gap-1.5 text-[11.5px] font-semibold px-2.5 py-0.5 rounded-md border ${st.badge}`}
                    >
                      {isPulsing ? (
                        <span className="w-2 h-2 rounded-full bg-current animate-pulse" />
                      ) : disp === 'paused' ? (
                        <Pause className="w-3.5 h-3.5" />
                      ) : disp === 'passed' ? (
                        <CheckCircle2 className="w-3.5 h-3.5" />
                      ) : disp === 'pending_evaluation' ? (
                        <ClipboardCheck className="w-3.5 h-3.5" />
                      ) : disp === 'failed' ? (
                        <XCircle className="w-3.5 h-3.5" />
                      ) : disp === 'error' ? (
                        <AlertTriangle className="w-3.5 h-3.5" />
                      ) : (
                        <Clock className="w-3.5 h-3.5" />
                      )}
                      {t.monitor.statuses[disp]}
                    </span>
                    {disp === 'failed' &&
                      (rt.termination_reason === 'wall_timeout' ||
                        rt.termination_reason === 'budget_tripped') && (
                        <div className="mt-1 text-[10.5px] font-mono text-amber-700 dark:text-amber-400">
                          {rt.termination_reason === 'wall_timeout'
                            ? t.monitor.terminationTimeoutTag
                            : t.monitor.terminationBudgetTag}
                        </div>
                      )}
                    {disp === 'paused' && rt.swap_mode && (
                      <div className="mt-1 text-[10.5px] font-mono text-violet-600 dark:text-violet-400">
                        {rt.swap_mode === 'hot_freeze'
                          ? `${t.monitor.swapHotTag}${frozenMemMB > 0 ? ` · ${frozenMemMB}MB` : ''}`
                          : `${t.monitor.swapColdTag}${pauseCount > 0 ? ` #${pauseCount}` : ''}`}
                      </div>
                    )}
                    {disp !== 'paused' && pauseCount > 0 && (
                      <div className="mt-1 text-[10.5px] font-mono text-slate-500 dark:text-slate-400">
                        {t.monitor.rotatedTag} ×{pauseCount}
                      </div>
                    )}
                    {autoRetryCount > 0 && (
                      <div className="mt-0.5 text-[10.5px] font-mono text-amber-600 dark:text-amber-400">
                        {t.monitor.autoRetryTag} #{autoRetryCount}
                      </div>
                    )}
                  </td>
                  <td className="py-3 px-3.5 text-right font-mono tabular-nums text-[12.5px] whitespace-nowrap">
                    {maxTurns && maxTurns > 0 ? `${tr.turns}/${maxTurns}` : tr.turns}
                  </td>
                  <td className="py-3 px-3.5 text-right font-mono tabular-nums text-[12.5px] whitespace-nowrap">
                    <div>{((tr.input_tokens + tr.output_tokens) / 1000).toFixed(1)}k</div>
                    <div className="text-[11px] text-emerald-700 dark:text-emerald-400">
                      {cachePct}% {t.monitor.cacheHitShort}
                    </div>
                  </td>
                  <td className="py-3 px-3.5 text-right font-mono tabular-nums text-[12.5px] whitespace-nowrap">
                    {formatNativeCost(tr.cost_native ?? tr.cost_usd, tr.currency ?? jobCurrency)}
                  </td>
                  <td className="py-3 px-3.5 text-right font-mono tabular-nums text-[12.5px] text-[var(--pb-text-secondary)] whitespace-nowrap">
                    {formatWallClock(getLiveDurationMs(tr, nowMs))}
                  </td>
                  <td className="py-3 px-3.5 text-right whitespace-nowrap">
                    <div className="inline-flex items-center gap-1.5">
                      {(disp === 'running' || disp === 'pending') && canPauseTrial && (
                        <button
                          type="button"
                          disabled={pausingTrialId === tr.id}
                          onClick={(e) => {
                            e.stopPropagation();
                            onPauseOrResumeTrial(tr.id, false);
                          }}
                          className="inline-flex items-center gap-1 px-2 py-1.5 rounded-md border border-violet-300 dark:border-violet-800 bg-violet-50/70 dark:bg-violet-950/40 hover:bg-violet-100 disabled:opacity-50 text-violet-700 dark:text-violet-300 text-[11.5px] font-semibold cursor-pointer"
                        >
                          <Pause className="w-3 h-3" />
                          {t.monitor.btnPauseTrial}
                        </button>
                      )}
                      {disp === 'paused' && !isJobPaused && canResumeTrial && (
                        <button
                          type="button"
                          disabled={pausingTrialId === tr.id}
                          onClick={(e) => {
                            e.stopPropagation();
                            onPauseOrResumeTrial(tr.id, true);
                          }}
                          className="inline-flex items-center gap-1 px-2 py-1.5 rounded-md border border-emerald-300 dark:border-emerald-800 bg-emerald-50/70 dark:bg-emerald-950/40 hover:bg-emerald-100 disabled:opacity-50 text-emerald-700 dark:text-emerald-300 text-[11.5px] font-semibold cursor-pointer"
                        >
                          <Play className="w-3 h-3" />
                          {t.monitor.btnResumeTrial}
                        </button>
                      )}
                      {(disp === 'running' ||
                        disp === 'pending' ||
                        disp === 'paused' ||
                        disp === 'grading') && (
                        <button
                          type="button"
                          disabled={stoppingTrialId === tr.id}
                          onClick={(e) => {
                            e.stopPropagation();
                            onStopTrial(tr.id);
                          }}
                          className="inline-flex items-center gap-1 px-2 py-1.5 rounded-md border border-rose-300 dark:border-rose-800 bg-rose-50/70 dark:bg-rose-950/40 hover:bg-rose-100 disabled:opacity-50 text-rose-700 dark:text-rose-300 text-[11.5px] font-semibold cursor-pointer"
                        >
                          <StopCircle className="w-3 h-3" />
                          {t.monitor.btnStopTrial}
                        </button>
                      )}
                      {canRetryTrial &&
                        disp !== 'running' &&
                        disp !== 'pending' &&
                        disp !== 'paused' &&
                        disp !== 'grading' &&
                        (confirmRetryTrialId === tr.id ? (
                          <span
                            className="inline-flex items-center gap-1 px-1.5 py-1 rounded-md border border-amber-300 dark:border-amber-700 bg-amber-50 dark:bg-amber-950/50 text-[11px]"
                            onClick={(e) => e.stopPropagation()}
                          >
                            <span className="text-amber-800 dark:text-amber-300 font-medium">
                              {t.monitor.confirmRetryTrial}
                            </span>
                            <button
                              type="button"
                              disabled={retryingTrialId === tr.id}
                              onClick={() => {
                                setConfirmRetryTrialId(null);
                                onRetryTrial(tr.id);
                              }}
                              className="px-1.5 py-0.5 rounded bg-amber-600 hover:bg-amber-700 text-white font-semibold cursor-pointer"
                            >
                              {t.monitor.confirmYes}
                            </button>
                            <button
                              type="button"
                              onClick={() => setConfirmRetryTrialId(null)}
                              className="px-1.5 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[var(--pb-text-muted)] cursor-pointer"
                            >
                              {t.monitor.confirmCancel}
                            </button>
                          </span>
                        ) : (
                          <button
                            type="button"
                            disabled={retryingTrialId === tr.id}
                            onClick={(e) => {
                              e.stopPropagation();
                              if (disp === 'passed' || disp === 'pending_evaluation') {
                                setConfirmRetryTrialId(tr.id);
                              } else {
                                onRetryTrial(tr.id);
                              }
                            }}
                            className="inline-flex items-center gap-1 px-2 py-1.5 rounded-md border border-amber-300 dark:border-amber-800 bg-amber-50/80 dark:bg-amber-950/40 hover:bg-amber-100 disabled:opacity-50 text-amber-800 dark:text-amber-300 text-[11.5px] font-semibold cursor-pointer"
                          >
                            <RotateCcw
                              className={`w-3 h-3 ${retryingTrialId === tr.id ? 'animate-spin' : ''}`}
                            />
                            {t.monitor.btnRetryTrial}
                          </button>
                        ))}
                      <button
                        type="button"
                        onClick={(e) => {
                          e.stopPropagation();
                          onOpenLiveTrace(tr.id);
                        }}
                        className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-md border border-blue-200 dark:border-blue-800 bg-blue-50 dark:bg-blue-950/50 hover:bg-blue-100 text-blue-700 dark:text-blue-300 text-[11.5px] font-semibold cursor-pointer"
                      >
                        <Radio className="w-3 h-3" />
                        {t.monitor.btnLiveTrace}
                      </button>
                      <button
                        type="button"
                        onClick={(e) => {
                          e.stopPropagation();
                          onToggleDrawer(tr.id);
                        }}
                        className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[11.5px] font-medium cursor-pointer"
                      >
                        <Package className="w-3.5 h-3.5 text-blue-600 dark:text-blue-400" />
                        {t.monitor.tabDeliverables}
                      </button>
                      {onOpenInPrismTraj && (
                        <button
                          type="button"
                          disabled={openingPrismTraj}
                          title={t.prismTraj.btnAuditTrial}
                          onClick={(e) => {
                            e.stopPropagation();
                            onOpenInPrismTraj(job.id, {
                              trial_id: tr.id,
                              tab: 'trace',
                            });
                          }}
                          className="inline-flex items-center gap-1 px-2 py-1.5 rounded-md border border-indigo-200 dark:border-indigo-800 bg-indigo-50/80 dark:bg-indigo-950/50 hover:bg-indigo-100 disabled:opacity-50 text-indigo-700 dark:text-indigo-300 text-[11.5px] font-semibold cursor-pointer"
                        >
                          <ExternalLink className="w-3 h-3" />
                          {t.prismTraj.btnShort}
                        </button>
                      )}
                      <button
                        type="button"
                        title={t.monitor.btnJumpAnalytics}
                        onClick={(e) => {
                          e.stopPropagation();
                          onInspectTrial(job.id, tr.id);
                        }}
                        className="p-1.5 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface)] hover:border-blue-500 text-[var(--pb-text-muted)] hover:text-blue-600 cursor-pointer"
                      >
                        <ArrowUpRight className="w-3.5 h-3.5" />
                      </button>
                    </div>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </div>
  );
};
