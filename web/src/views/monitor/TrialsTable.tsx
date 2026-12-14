import React, { useEffect, useMemo, useState } from 'react';
import {
  AlertTriangle,
  ArrowDown,
  ArrowUp,
  ArrowUpDown,
  ArrowUpRight,
  CheckCircle2,
  ClipboardCheck,
  Clock,
  ExternalLink,
  Flag,
  Gauge,
  History,
  MoreHorizontal,
  Package,
  Pause,
  Play,
  Radio,
  RotateCcw,
  Search,
  StopCircle,
  XCircle,
} from 'lucide-react';
import type { DisplayTrialStatus, Job, Trial } from '../../types/prism';
import {
  formatNativeCost,
  getTrialDisplayStatus,
  type OpenPrismTrajPayload,
} from '../../utils/apiClient';
import {
  buildTrialEvalTooltip,
  extractTrialHarnessParams,
  formatWallClock,
  getTrialPrimaryMetricChip,
} from '../../utils/trialFormat';
import { getTrialRuntime } from '../../utils/trialRuntime';
import { useI18n } from '../../i18n';
import { getLiveDurationMs, STATUS_STYLE } from './monitorStyles';

const STATUS_FILTER_OPTIONS = [
  'all',
  'running',
  'paused',
  'passed',
  'evaluated',
  'pending_evaluation',
  'failed',
  'error',
  'pending',
] as const;

type TrialSortKey = 'status' | 'turns' | 'tokens' | 'cost' | 'duration';
type SortDir = 'asc' | 'desc';

const STATUS_SORT_RANK: Record<DisplayTrialStatus, number> = {
  running: 0,
  grading: 1,
  paused: 2,
  pending: 3,
  error: 4,
  failed: 5,
  pending_evaluation: 6,
  evaluated: 7,
  passed: 8,
  cancelled: 9,
};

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
  const { t, locale } = useI18n();
  const [confirmRetryTrialId, setConfirmRetryTrialId] = useState<string | null>(null);
  const [sortKey, setSortKey] = useState<TrialSortKey | null>(null);
  const [sortDir, setSortDir] = useState<SortDir>('desc');
  const [openMenu, setOpenMenu] = useState<{
    trialId: string;
    top: number;
    right: number;
    openUp: boolean;
  } | null>(null);

  useEffect(() => {
    if (!openMenu) return;
    const close = () => setOpenMenu(null);
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setOpenMenu(null);
    };
    window.addEventListener('click', close);
    window.addEventListener('keydown', onKeyDown);
    window.addEventListener('scroll', close, true);
    window.addEventListener('resize', close);
    return () => {
      window.removeEventListener('click', close);
      window.removeEventListener('keydown', onKeyDown);
      window.removeEventListener('scroll', close, true);
      window.removeEventListener('resize', close);
    };
  }, [openMenu]);

  const toggleRowMenu = (trialId: string, buttonEl: HTMLButtonElement) => {
    setOpenMenu((prev) => {
      if (prev?.trialId === trialId) return null;
      const rect = buttonEl.getBoundingClientRect();
      const spaceBelow = window.innerHeight - rect.bottom;
      const openUp = spaceBelow < 210 && rect.top > 210;
      return {
        trialId,
        top: openUp ? rect.top - 6 : rect.bottom + 6,
        right: Math.max(12, window.innerWidth - rect.right),
        openUp,
      };
    });
  };

  const handleToggleSort = (key: TrialSortKey) => {
    const defaultDir: SortDir = key === 'status' ? 'asc' : 'desc';
    const oppositeDir: SortDir = defaultDir === 'asc' ? 'desc' : 'asc';
    if (sortKey !== key) {
      setSortKey(key);
      setSortDir(defaultDir);
    } else if (sortDir === defaultDir) {
      setSortDir(oppositeDir);
    } else {
      setSortKey(null);
    }
  };

  const sortedTrials = useMemo(() => {
    if (!sortKey) return trials;
    const copy = [...trials];
    const dir = sortDir === 'asc' ? 1 : -1;
    copy.sort((a, b) => {
      let diff = 0;
      switch (sortKey) {
        case 'status':
          diff =
            STATUS_SORT_RANK[getTrialDisplayStatus(a)] -
            STATUS_SORT_RANK[getTrialDisplayStatus(b)];
          break;
        case 'turns':
          diff = (a.turns || 0) - (b.turns || 0);
          break;
        case 'tokens':
          diff =
            (a.input_tokens || 0) +
            (a.output_tokens || 0) -
            ((b.input_tokens || 0) + (b.output_tokens || 0));
          break;
        case 'cost':
          diff = (a.cost_native ?? a.cost_usd ?? 0) - (b.cost_native ?? b.cost_usd ?? 0);
          break;
        case 'duration':
          diff = getLiveDurationMs(a, nowMs) - getLiveDurationMs(b, nowMs);
          break;
      }
      if (diff !== 0) return diff * dir;
      return a.id.localeCompare(b.id);
    });
    return copy;
  }, [trials, sortKey, sortDir, nowMs]);

  const renderSortIcon = (key: TrialSortKey) => {
    if (sortKey !== key) {
      return <ArrowUpDown className="w-3 h-3 opacity-40 group-hover:opacity-80 shrink-0" />;
    }
    return sortDir === 'asc' ? (
      <ArrowUp className="w-3 h-3 text-blue-600 dark:text-blue-400 shrink-0" />
    ) : (
      <ArrowDown className="w-3 h-3 text-blue-600 dark:text-blue-400 shrink-0" />
    );
  };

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
              <th
                className="py-3 px-3.5 whitespace-nowrap"
                aria-sort={
                  sortKey === 'status'
                    ? sortDir === 'asc'
                      ? 'ascending'
                      : 'descending'
                    : 'none'
                }
              >
                <button
                  type="button"
                  onClick={() => handleToggleSort('status')}
                  className={`group inline-flex items-center gap-1 cursor-pointer select-none transition hover:text-[var(--pb-text)] ${
                    sortKey === 'status' ? 'text-blue-600 dark:text-blue-400' : ''
                  }`}
                >
                  <span>{t.monitor.colStatus}</span>
                  {renderSortIcon('status')}
                </button>
              </th>
              {(
                [
                  ['turns', t.monitor.colTurns],
                  ['tokens', t.monitor.colTokens],
                  ['cost', t.monitor.colCost],
                  ['duration', t.monitor.colDuration],
                ] as const
              ).map(([key, label]) => (
                <th
                  key={key}
                  className="py-3 px-3.5 text-right whitespace-nowrap"
                  aria-sort={
                    sortKey === key
                      ? sortDir === 'asc'
                        ? 'ascending'
                        : 'descending'
                      : 'none'
                  }
                >
                  <button
                    type="button"
                    onClick={() => handleToggleSort(key)}
                    className={`group inline-flex items-center justify-end gap-1 cursor-pointer select-none transition hover:text-[var(--pb-text)] ${
                      sortKey === key ? 'text-blue-600 dark:text-blue-400' : ''
                    }`}
                  >
                    <span>{label}</span>
                    {renderSortIcon(key)}
                  </button>
                </th>
              ))}
              <th className="py-3 px-3.5 text-right">{t.monitor.colActions}</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-[var(--pb-border)] text-[13px]">
            {sortedTrials.map((tr) => {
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
              const attemptTotal = Math.max(tr.attempt_count ?? 0, tr.attempt_no ?? 1);
              const harnessParamEntries = extractTrialHarnessParams(tr);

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
                    {(tr.repeat_index > 1 || attemptTotal > 1) && (
                      <div className="flex items-center gap-1.5 mt-0.5">
                        {tr.repeat_index > 1 && (
                          <span className="text-[11px] text-[var(--pb-text-muted)]">
                            r{tr.repeat_index}
                          </span>
                        )}
                        {attemptTotal > 1 && (
                          <button
                            type="button"
                            onClick={(e) => {
                              e.stopPropagation();
                              onOpenLiveTrace(tr.id);
                            }}
                            title={
                              locale === 'zh'
                                ? `共 ${attemptTotal} 次尝试，点击查看历史轨迹`
                                : `${attemptTotal} attempts recorded — inspect attempt history`
                            }
                            className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded border border-amber-200 dark:border-amber-800/80 bg-amber-50/70 dark:bg-amber-950/40 text-amber-800 dark:text-amber-300 text-[10.5px] font-semibold hover:bg-amber-100 dark:hover:bg-amber-950/70 cursor-pointer"
                          >
                            <History className="w-2.5 h-2.5 shrink-0" />
                            <span>#{tr.attempt_no ?? attemptTotal}</span>
                          </button>
                        )}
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
                      {harnessParamEntries.map(({ key, value }) => (
                        <span
                          key={key}
                          title={`harness_param.${key}=${value}`}
                          className="px-1.5 py-0.5 rounded bg-teal-50 dark:bg-teal-950/60 text-teal-800 dark:text-teal-300 border border-teal-200 dark:border-teal-800"
                        >
                          {key}={value}
                        </span>
                      ))}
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
                    {(() => {
                      const primaryChip = getTrialPrimaryMetricChip(tr);
                      const liveMilestones =
                        !tr.reward && tr.live_milestones && tr.live_milestones.length > 0
                          ? [...tr.live_milestones].sort((a, b) => {
                              const oa = a.order ?? 0;
                              const ob = b.order ?? 0;
                              if (oa !== ob) {
                                if (oa > 0 && ob > 0) return oa - ob;
                                if (oa > 0) return -1;
                                if (ob > 0) return 1;
                              }
                              return 0;
                            })
                          : null;
                      const liveTotal = liveMilestones?.length ?? 0;
                      const liveAchieved = liveMilestones
                        ? liveMilestones.filter((m) => m.achieved).length
                        : 0;
                      return (
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span
                            className={`inline-flex items-center gap-1.5 text-[11.5px] font-semibold px-2.5 py-0.5 rounded-md border ${st.badge}`}
                          >
                            {isPulsing ? (
                              <span className="w-2 h-2 rounded-full bg-current animate-pulse" />
                            ) : disp === 'paused' ? (
                              <Pause className="w-3.5 h-3.5" />
                            ) : disp === 'passed' ? (
                              <CheckCircle2 className="w-3.5 h-3.5" />
                            ) : disp === 'evaluated' ? (
                              <Gauge className="w-3.5 h-3.5" />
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
                          {primaryChip && (
                            <span
                              title={buildTrialEvalTooltip(tr)}
                              className={`font-mono text-[11px] font-semibold px-1.5 py-0.5 rounded border tabular-nums ${
                                primaryChip.gateFailed
                                  ? 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800'
                                  : 'bg-teal-50/80 dark:bg-teal-950/50 text-teal-800 dark:text-teal-300 border-teal-200 dark:border-teal-800'
                              }`}
                            >
                              {primaryChip.text}
                            </span>
                          )}
                          {liveMilestones && (
                            <span
                              title={buildTrialEvalTooltip(tr)}
                              className={`inline-flex items-center gap-1.5 font-mono text-[11px] font-semibold px-2 py-0.5 rounded-md border tabular-nums transition-colors ${
                                liveAchieved > 0
                                  ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800'
                                  : 'bg-slate-50 dark:bg-slate-900/60 text-slate-600 dark:text-slate-300 border-slate-200 dark:border-slate-700'
                              }`}
                            >
                              <Flag className="w-3 h-3 shrink-0" />
                              <span>
                                {liveAchieved}/{liveTotal}
                              </span>
                              {liveTotal <= 8 ? (
                                <span
                                  className="inline-flex items-center gap-0.5"
                                  aria-hidden="true"
                                >
                                  {liveMilestones.map((ms) => (
                                    <span
                                      key={ms.id}
                                      className={`w-1.5 h-1.5 rounded-full transition-colors ${
                                        ms.achieved
                                          ? 'bg-emerald-500 dark:bg-emerald-400'
                                          : 'bg-slate-300 dark:bg-slate-600'
                                      }`}
                                    />
                                  ))}
                                </span>
                              ) : (
                                <span
                                  className="w-10 h-1.5 rounded-full bg-slate-200 dark:bg-slate-700 overflow-hidden inline-flex"
                                  aria-hidden="true"
                                >
                                  <span
                                    style={{
                                      width: `${Math.round((liveAchieved / liveTotal) * 100)}%`,
                                    }}
                                    className="h-full bg-emerald-500 dark:bg-emerald-400 transition-all duration-300"
                                  />
                                </span>
                              )}
                            </span>
                          )}
                        </div>
                      );
                    })()}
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
                      {/* 1. Primary contextual control button: Pause / Resume / Retry */}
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
                      {(disp === 'paused' || disp === 'error' || disp === 'cancelled') &&
                        !isJobPaused &&
                        canResumeTrial && (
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
                              if (
                                disp === 'passed' ||
                                disp === 'evaluated' ||
                                disp === 'pending_evaluation'
                              ) {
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

                      {/* 2. Primary inspect button: PrismTraj */}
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
                          className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-md border border-indigo-200 dark:border-indigo-800 bg-indigo-50/80 dark:bg-indigo-950/50 hover:bg-indigo-100 disabled:opacity-50 text-indigo-700 dark:text-indigo-300 text-[11.5px] font-semibold cursor-pointer"
                        >
                          <ExternalLink className="w-3 h-3" />
                          {t.prismTraj.btnShort}
                        </button>
                      )}

                      {/* 3. Overflow menu for secondary navigation & destructive actions */}
                      <button
                        type="button"
                        aria-haspopup="menu"
                        aria-expanded={openMenu?.trialId === tr.id}
                        onClick={(e) => {
                          e.stopPropagation();
                          toggleRowMenu(tr.id, e.currentTarget);
                        }}
                        className={`p-1.5 rounded-md border transition cursor-pointer ${
                          openMenu?.trialId === tr.id
                            ? 'border-blue-500 bg-blue-50 dark:bg-blue-950/60 text-blue-600 dark:text-blue-400'
                            : 'border-[var(--pb-border)] bg-[var(--pb-surface)] hover:border-blue-500 text-[var(--pb-text-muted)] hover:text-[var(--pb-text)]'
                        }`}
                      >
                        <MoreHorizontal className="w-3.5 h-3.5" />
                      </button>
                    </div>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>

      {/* Fixed-position row overflow menu (never clipped by overflow-x-auto) */}
      {openMenu &&
        (() => {
          const activeTrial = sortedTrials.find((item) => item.id === openMenu.trialId);
          if (!activeTrial) return null;
          const activeDisp = getTrialDisplayStatus(activeTrial);
          const isStoppable =
            activeDisp === 'running' ||
            activeDisp === 'pending' ||
            activeDisp === 'paused' ||
            activeDisp === 'grading';

          return (
            <div
              role="menu"
              onClick={(e) => e.stopPropagation()}
              style={{
                top: openMenu.top,
                right: openMenu.right,
                transform: openMenu.openUp ? 'translateY(-100%)' : undefined,
              }}
              className="fixed z-50 min-w-[172px] rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] shadow-xl py-1 text-[12px]"
            >
              <button
                type="button"
                role="menuitem"
                onClick={() => {
                  setOpenMenu(null);
                  onOpenLiveTrace(activeTrial.id);
                }}
                className="w-full px-3 py-1.5 flex items-center gap-2 text-left text-blue-700 dark:text-blue-300 hover:bg-[var(--pb-surface-2)] cursor-pointer"
              >
                <Radio className="w-3.5 h-3.5 shrink-0" />
                <span>{t.monitor.btnLiveTrace}</span>
              </button>
              <button
                type="button"
                role="menuitem"
                onClick={() => {
                  setOpenMenu(null);
                  onToggleDrawer(activeTrial.id);
                }}
                className="w-full px-3 py-1.5 flex items-center gap-2 text-left text-[var(--pb-text)] hover:bg-[var(--pb-surface-2)] cursor-pointer"
              >
                <Package className="w-3.5 h-3.5 text-blue-600 dark:text-blue-400 shrink-0" />
                <span>{t.monitor.tabDeliverables}</span>
              </button>
              <button
                type="button"
                role="menuitem"
                onClick={() => {
                  setOpenMenu(null);
                  onInspectTrial(job.id, activeTrial.id);
                }}
                className="w-full px-3 py-1.5 flex items-center gap-2 text-left text-[var(--pb-text)] hover:bg-[var(--pb-surface-2)] cursor-pointer"
              >
                <ArrowUpRight className="w-3.5 h-3.5 text-[var(--pb-text-muted)] shrink-0" />
                <span>{t.monitor.btnJumpAnalytics}</span>
              </button>
              {isStoppable && (
                <>
                  <div className="my-1 border-t border-[var(--pb-border)]" />
                  <button
                    type="button"
                    role="menuitem"
                    disabled={stoppingTrialId === activeTrial.id}
                    onClick={() => {
                      setOpenMenu(null);
                      onStopTrial(activeTrial.id);
                    }}
                    className="w-full px-3 py-1.5 flex items-center gap-2 text-left text-rose-700 dark:text-rose-300 hover:bg-rose-50 dark:hover:bg-rose-950/40 disabled:opacity-50 font-semibold cursor-pointer"
                  >
                    <StopCircle className="w-3.5 h-3.5 shrink-0" />
                    <span>{t.monitor.btnStopTrial}</span>
                  </button>
                </>
              )}
            </div>
          );
        })()}
    </div>
  );
};
