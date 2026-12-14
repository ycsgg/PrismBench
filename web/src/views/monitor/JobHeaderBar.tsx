import React, { useEffect, useRef, useState } from 'react';
import {
  Cpu,
  ExternalLink,
  List,
  Pause,
  Play,
  Radio,
  RefreshCw,
  RotateCcw,
  SlidersHorizontal,
  StopCircle,
  Trash2,
} from 'lucide-react';
import type { DisplayTrialStatus, Job, ModelLeaseStatus } from '../../types/prism';
import { formatNativeCost, type OpenPrismTrajPayload } from '../../utils/apiClient';
import { useI18n } from '../../i18n';
import { formatCompactTokens, STATUS_STYLE } from './monitorStyles';

export type MonitorSubTab = 'trials' | 'live_trace' | 'config';

export interface TokenTotals {
  total: number;
  input: number;
  output: number;
  cached: number;
  cachePct: number;
}

export interface JobHeaderBarProps {
  jobs: Job[];
  job: Job;
  trialsCount: number;
  counts: Record<DisplayTrialStatus, number>;
  tokenTotals: TokenTotals;
  totalCost: number;
  jobCurrency: string;
  modelLeases: ModelLeaseStatus[];
  loading: boolean;
  sseConnected: boolean;
  subTab: MonitorSubTab;
  isJobActive: boolean;
  isJobPaused: boolean;
  hasRetryableTrials: boolean;
  hasResumableFailedTrials?: boolean;
  cancelling: boolean;
  pausingJob: boolean;
  retryingFailed: boolean;
  resumingFailed?: boolean;
  confirmDeleteJob: boolean;
  deletingJob: boolean;
  openingPrismTraj?: boolean;
  onSelectJob: (jobId: string) => void;
  onRefreshJob: () => void;
  onChangeSubTab: (tab: MonitorSubTab) => void;
  onOpenInPrismTraj?: (jobId: string, opts?: OpenPrismTrajPayload) => void;
  onPauseOrResumeJob?: () => void;
  onUpdateJobConcurrency?: (concurrency: number) => Promise<void>;
  onCancelJob: () => void;
  onRetryFailed: () => void;
  onResumeFailed?: () => void;
  onRequestDeleteJob: () => void;
  onConfirmDeleteJob: () => void;
  onCancelDeleteJob: () => void;
}

const LEGEND_ORDER: DisplayTrialStatus[] = [
  'passed',
  'evaluated',
  'pending_evaluation',
  'running',
  'paused',
  'grading',
  'pending',
  'failed',
  'error',
  'cancelled',
];

const BAR_ORDER: DisplayTrialStatus[] = [
  'passed',
  'evaluated',
  'pending_evaluation',
  'running',
  'paused',
  'grading',
  'failed',
  'error',
  'cancelled',
  'pending',
];

export const JobHeaderBar: React.FC<JobHeaderBarProps> = ({
  jobs,
  job,
  trialsCount,
  counts,
  tokenTotals,
  totalCost,
  jobCurrency,
  modelLeases,
  loading,
  sseConnected,
  subTab,
  isJobActive,
  isJobPaused,
  hasRetryableTrials,
  hasResumableFailedTrials,
  cancelling,
  pausingJob,
  retryingFailed,
  resumingFailed,
  confirmDeleteJob,
  deletingJob,
  openingPrismTraj,
  onSelectJob,
  onRefreshJob,
  onChangeSubTab,
  onOpenInPrismTraj,
  onPauseOrResumeJob,
  onUpdateJobConcurrency,
  onCancelJob,
  onRetryFailed,
  onResumeFailed,
  onRequestDeleteJob,
  onConfirmDeleteJob,
  onCancelDeleteJob,
}) => {
  const { t } = useI18n();
  const serverConcurrency =
    typeof job.manifest?.concurrency === 'number' ? job.manifest.concurrency : null;
  const [concDraft, setConcDraft] = useState<string>(
    serverConcurrency !== null ? String(serverConcurrency) : ''
  );
  const [updatingConc, setUpdatingConc] = useState(false);
  const concEditingRef = useRef(false);
  const lastJobIdRef = useRef(job.id);
  const lastServerConcRef = useRef<number | null>(serverConcurrency);

  useEffect(() => {
    const jobChanged = lastJobIdRef.current !== job.id;
    lastJobIdRef.current = job.id;
    if (jobChanged) {
      concEditingRef.current = false;
      lastServerConcRef.current = serverConcurrency;
      setConcDraft(serverConcurrency !== null ? String(serverConcurrency) : '');
      return;
    }
    if (serverConcurrency !== null && serverConcurrency !== lastServerConcRef.current) {
      lastServerConcRef.current = serverConcurrency;
      if (!concEditingRef.current) {
        setConcDraft(String(serverConcurrency));
      }
    }
  }, [job.id, serverConcurrency]);

  const parsedConc = concDraft.trim() === '' ? NaN : Number(concDraft);
  const concValid = Number.isInteger(parsedConc) && parsedConc >= 0;
  const concDirty =
    concValid && (serverConcurrency === null || parsedConc !== serverConcurrency);

  const handleApplyConcurrency = async () => {
    if (!onUpdateJobConcurrency || !concDirty || updatingConc) return;
    setUpdatingConc(true);
    try {
      await onUpdateJobConcurrency(parsedConc);
      concEditingRef.current = false;
    } finally {
      setUpdatingConc(false);
    }
  };

  return (
    <>
      {/* Compact Model Concurrency Pool Status Strip */}
      {modelLeases.length > 0 && (
        <div className="surface-card rounded-xl px-4 py-2 flex flex-wrap items-center gap-2 text-[12px] min-h-[42px]">
          <span className="inline-flex items-center gap-1.5 font-semibold text-indigo-700 dark:text-indigo-300 shrink-0">
            <Cpu className="w-3.5 h-3.5" />
            {t.monitor.modelPoolTitle}:
          </span>
          {modelLeases.map((lease) => {
            const isActive = lease.busy > 0 || lease.queued > 0;
            return (
              <span
                key={lease.model_key}
                className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border font-mono text-[11.5px] tabular-nums transition-colors ${
                  isActive
                    ? 'border-indigo-200 dark:border-indigo-800 bg-indigo-50/60 dark:bg-indigo-950/40'
                    : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)]'
                }`}
              >
                <span
                  className={`w-1.5 h-1.5 rounded-full shrink-0 ${
                    isActive
                      ? 'bg-indigo-600 dark:bg-indigo-400 animate-pulse'
                      : 'bg-slate-400 dark:bg-slate-500'
                  }`}
                />
                <span className="font-semibold text-[var(--pb-text)]">{lease.model_key}:</span>
                <span
                  className={
                    isActive
                      ? 'text-indigo-700 dark:text-indigo-300 font-semibold'
                      : 'text-[var(--pb-text-muted)] font-medium'
                  }
                >
                  {lease.busy} / {lease.limit > 0 ? lease.limit : t.monitor.unlimitedShort}{' '}
                  {t.monitor.inFlightSuffix}
                </span>
                {lease.queued > 0 && (
                  <span className="px-1.5 py-0.5 rounded bg-amber-100 dark:bg-amber-950/70 border border-amber-300 dark:border-amber-700 text-amber-800 dark:text-amber-300 font-semibold text-[10.5px]">
                    {t.monitor.queuedPrefix} {lease.queued}
                  </span>
                )}
              </span>
            );
          })}
        </div>
      )}

      {/* Job Selector & Stacked Progress Bar */}
      <div className="surface-card rounded-xl p-5 space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex flex-wrap items-center gap-3">
            <label className="text-[12.5px] font-semibold text-[var(--pb-text-muted)]">
              {t.monitor.activeJobLabel}:
            </label>
            <select
              value={job.id}
              onChange={(e) => onSelectJob(e.target.value)}
              className="px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[13px] font-semibold text-[var(--pb-text)] cursor-pointer"
            >
              {jobs.map((j) => (
                <option key={j.id} value={j.id}>
                  [{j.status.toUpperCase()}] {j.name} · {j.id} ({j.total_trials})
                </option>
              ))}
            </select>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <button
              onClick={onRefreshJob}
              className="inline-flex items-center gap-1.5 px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[12.5px] font-semibold cursor-pointer"
            >
              <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} />
              {t.monitor.refreshJob}
            </button>

            {onOpenInPrismTraj && (
              <button
                type="button"
                disabled={openingPrismTraj}
                onClick={() => onOpenInPrismTraj(job.id, { view: 'workspace' })}
                className="inline-flex items-center gap-1.5 px-3 py-2 rounded-lg border border-indigo-200 dark:border-indigo-800 bg-indigo-50/80 dark:bg-indigo-950/50 hover:bg-indigo-100 dark:hover:bg-indigo-950/80 disabled:opacity-50 text-indigo-700 dark:text-indigo-300 text-[12.5px] font-semibold transition cursor-pointer"
              >
                <ExternalLink className="w-3.5 h-3.5" />
                {t.prismTraj.btnOpen}
              </button>
            )}

            {!isJobPaused && hasResumableFailedTrials && onResumeFailed && (
              <button
                type="button"
                disabled={resumingFailed}
                onClick={onResumeFailed}
                className="inline-flex items-center gap-1.5 px-3 py-2 rounded-lg border border-emerald-200 dark:border-emerald-800 bg-emerald-50 dark:bg-emerald-950/50 hover:bg-emerald-100 disabled:opacity-40 text-emerald-700 dark:text-emerald-300 text-[12.5px] font-semibold transition cursor-pointer"
              >
                <Play className="w-3.5 h-3.5" />
                {resumingFailed ? t.monitor.resumingFailed : t.monitor.btnResumeFailed}
              </button>
            )}

            {!isJobActive && hasRetryableTrials && (
              <button
                type="button"
                disabled={retryingFailed}
                onClick={onRetryFailed}
                className="inline-flex items-center gap-1.5 px-3 py-2 rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50 dark:bg-blue-950/50 hover:bg-blue-100 disabled:opacity-40 text-blue-700 dark:text-blue-300 text-[12.5px] font-semibold transition cursor-pointer"
              >
                <RotateCcw className={`w-3.5 h-3.5 ${retryingFailed ? 'animate-spin' : ''}`} />
                {retryingFailed ? t.monitor.retryingFailed : t.monitor.btnRetryFailed}
              </button>
            )}

            {isJobActive && onPauseOrResumeJob && (
              <button
                type="button"
                disabled={pausingJob}
                onClick={onPauseOrResumeJob}
                className={`inline-flex items-center gap-1.5 px-3.5 py-2 rounded-lg border text-[12.5px] font-semibold transition cursor-pointer disabled:opacity-40 ${
                  isJobPaused
                    ? 'border-emerald-200 dark:border-emerald-800 bg-emerald-50 dark:bg-emerald-950/40 hover:bg-emerald-100 text-emerald-700 dark:text-emerald-300'
                    : 'border-violet-200 dark:border-violet-800 bg-violet-50 dark:bg-violet-950/40 hover:bg-violet-100 text-violet-700 dark:text-violet-300'
                }`}
              >
                {isJobPaused ? <Play className="w-3.5 h-3.5" /> : <Pause className="w-3.5 h-3.5" />}
                {isJobPaused ? t.monitor.resumeJob : t.monitor.pauseJob}
              </button>
            )}

            {isJobActive && (
              <button
                disabled={cancelling}
                onClick={onCancelJob}
                className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-lg border border-rose-200 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/40 hover:bg-rose-100 disabled:opacity-40 text-rose-700 dark:text-rose-300 text-[12.5px] font-semibold transition cursor-pointer"
              >
                <StopCircle className="w-3.5 h-3.5" />
                {t.monitor.cancelJob}
              </button>
            )}

            {confirmDeleteJob ? (
              <div className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 text-[12px]">
                <span className="font-semibold text-rose-700 dark:text-rose-300">
                  {t.monitor.confirmDeleteJob}
                </span>
                <button
                  type="button"
                  disabled={deletingJob}
                  onClick={onConfirmDeleteJob}
                  className="px-2 py-0.5 rounded bg-rose-600 hover:bg-rose-700 disabled:opacity-50 text-white font-semibold cursor-pointer"
                >
                  {deletingJob ? t.monitor.deletingJob : t.monitor.confirmYes}
                </button>
                <button
                  type="button"
                  disabled={deletingJob}
                  onClick={onCancelDeleteJob}
                  className="px-2 py-0.5 rounded border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[var(--pb-text-secondary)] font-semibold cursor-pointer"
                >
                  {t.monitor.confirmCancel}
                </button>
              </div>
            ) : (
              <button
                type="button"
                onClick={onRequestDeleteJob}
                className="inline-flex items-center gap-1.5 px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-rose-400 hover:text-rose-600 text-[12.5px] font-semibold text-[var(--pb-text-secondary)] transition cursor-pointer"
              >
                <Trash2 className="w-3.5 h-3.5" />
                {t.monitor.btnDeleteJob}
              </button>
            )}
          </div>
        </div>

        {/* Stacked Progress Bar */}
        <div className="space-y-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2 text-[12.5px] tabular-nums">
            <div className="flex flex-wrap items-center gap-4">
              {LEGEND_ORDER.filter((st) => counts[st] > 0).map((st) => (
                <span key={st} className="inline-flex items-center gap-1.5">
                  <span className={`w-2.5 h-2.5 rounded-full ${STATUS_STYLE[st].bar}`} />
                  <span className="text-[var(--pb-text-muted)]">{t.monitor.statuses[st]}:</span>
                  <strong className="font-mono text-[var(--pb-text)]">{counts[st]}</strong>
                </span>
              ))}
            </div>
            <div className="flex flex-wrap items-center gap-x-4 gap-y-1 font-mono text-[12.5px] text-[var(--pb-text-muted)]">
              <span
                title={`Input: ${tokenTotals.input.toLocaleString()} | Output: ${tokenTotals.output.toLocaleString()} | Cached: ${tokenTotals.cached.toLocaleString()}`}
              >
                {t.monitor.totalTokens}:{' '}
                <strong className="text-[var(--pb-text)]">
                  {formatCompactTokens(tokenTotals.total)}
                </strong>{' '}
                <span className="text-[11.5px]">
                  ({t.monitor.tokenInput} {formatCompactTokens(tokenTotals.input)} ·{' '}
                  {t.monitor.tokenOutput} {formatCompactTokens(tokenTotals.output)} ·{' '}
                  <span className="text-emerald-700 dark:text-emerald-400">
                    {t.monitor.tokenCached} {formatCompactTokens(tokenTotals.cached)}
                    {tokenTotals.input > 0 ? ` ${tokenTotals.cachePct}%` : ''}
                  </span>
                  )
                </span>
              </span>
              <span>
                {t.monitor.totalSpend}:{' '}
                <strong className="text-blue-700 dark:text-blue-400">
                  {formatNativeCost(totalCost, jobCurrency)}
                </strong>
              </span>
            </div>
          </div>

          <div className="h-2.5 w-full rounded-full bg-slate-200 dark:bg-slate-700 overflow-hidden flex">
            {BAR_ORDER.map((st) => {
              const pct = (counts[st] / Math.max(1, trialsCount)) * 100;
              if (pct <= 0) return null;
              return (
                <div
                  key={st}
                  style={{ width: `${pct}%` }}
                  className={`${STATUS_STYLE[st].bar} transition-all duration-300`}
                  title={`${t.monitor.statuses[st]}: ${counts[st]}`}
                />
              );
            })}
          </div>
        </div>
      </div>

      {/* 2 Crisp Sub-Tabs: 试验列表 | 实时轨迹 */}
      <div className="surface-card rounded-xl p-2.5 flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            onClick={() => onChangeSubTab('trials')}
            className={`inline-flex items-center gap-2 px-3.5 py-2 rounded-lg text-[13px] font-semibold transition cursor-pointer ${
              subTab === 'trials'
                ? 'bg-blue-600 text-white'
                : 'bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-blue-400 border border-[var(--pb-border)]'
            }`}
          >
            <List className="w-4 h-4" />
            <span>{t.monitor.tabTrials}</span>
            <span
              className={`font-mono text-[11px] px-1.5 py-0.5 rounded tabular-nums ${
                subTab === 'trials'
                  ? 'bg-white/20 text-white'
                  : 'bg-slate-200/75 dark:bg-slate-700 text-[var(--pb-text-secondary)]'
              }`}
            >
              {trialsCount}
            </span>
          </button>

          <button
            type="button"
            onClick={() => onChangeSubTab('live_trace')}
            className={`inline-flex items-center gap-2 px-3.5 py-2 rounded-lg text-[13px] font-semibold transition cursor-pointer ${
              subTab === 'live_trace'
                ? 'bg-blue-600 text-white'
                : 'bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-blue-400 border border-[var(--pb-border)]'
            }`}
          >
            <Radio className="w-4 h-4" />
            <span>{t.monitor.tabLiveTrace}</span>
            {counts.running + counts.grading > 0 && (
              <span
                className={`w-2 h-2 rounded-full animate-pulse ${
                  subTab === 'live_trace' ? 'bg-white' : 'bg-blue-600'
                }`}
              />
            )}
          </button>

          <button
            type="button"
            onClick={() => onChangeSubTab('config')}
            className={`inline-flex items-center gap-2 px-3.5 py-2 rounded-lg text-[13px] font-semibold transition cursor-pointer ${
              subTab === 'config'
                ? 'bg-blue-600 text-white'
                : 'bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-blue-400 border border-[var(--pb-border)]'
            }`}
          >
            <SlidersHorizontal className="w-4 h-4" />
            <span>{t.monitor.tabConfig}</span>
          </button>
        </div>

        <div className="flex flex-wrap items-center gap-2.5">
          {onUpdateJobConcurrency && (
            <div
              title={t.monitor.concurrencyHint}
              className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[12px]"
            >
              <span className="font-semibold text-[var(--pb-text-muted)]">
                {t.monitor.concurrencyLabel}:
              </span>
              <input
                type="number"
                min={0}
                step={1}
                value={concDraft}
                placeholder="—"
                onFocus={() => {
                  concEditingRef.current = true;
                }}
                onBlur={() => {
                  concEditingRef.current = false;
                }}
                onChange={(e) => {
                  concEditingRef.current = true;
                  setConcDraft(e.target.value);
                }}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') void handleApplyConcurrency();
                }}
                aria-label={t.monitor.concurrencyLabel}
                className="w-14 px-1.5 py-0.5 rounded border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] font-mono text-[12px] font-semibold text-center tabular-nums text-[var(--pb-text)] focus:outline-none focus:border-blue-500"
              />
              <button
                type="button"
                disabled={!concDirty || updatingConc}
                onClick={() => void handleApplyConcurrency()}
                className="px-2 py-0.5 rounded bg-blue-600 hover:bg-blue-700 disabled:bg-[var(--pb-surface)] disabled:text-[var(--pb-text-muted)] disabled:border disabled:border-[var(--pb-border)] disabled:opacity-60 text-white text-[11.5px] font-semibold cursor-pointer disabled:cursor-default transition-colors"
              >
                {t.monitor.concurrencyApply}
              </button>
            </div>
          )}

          {sseConnected && (
            <span className="inline-flex items-center gap-1.5 font-mono text-[11.5px] font-semibold px-2.5 py-1 rounded-md bg-blue-50 dark:bg-blue-950/60 border border-blue-200 dark:border-blue-800 text-blue-700 dark:text-blue-300">
              <span className="w-2 h-2 rounded-full bg-blue-600 animate-pulse" />
              {t.monitor.liveStreaming}
            </span>
          )}
        </div>
      </div>
    </>
  );
};
