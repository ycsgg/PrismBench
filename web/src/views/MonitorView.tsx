import React, { useMemo, useState } from 'react';
import {
  Activity,
  AlertTriangle,
  CheckCircle2,
  Clock,
  ExternalLink,
  Pause,
  Play,
  Radio,
  RotateCcw,
  Search,
  StopCircle,
  XCircle,
} from 'lucide-react';
import type { Job, LiveTickerEvent, TrialStatus } from '../types/prism';
import { useI18n } from '../i18n';

interface MonitorViewProps {
  jobs: Job[];
  selectedJobId: string;
  onSelectJob: (jobId: string) => void;
  simPaused: boolean;
  onToggleSimPaused: () => void;
  onCancelJob: (jobId: string) => void;
  onRetryFailed: (jobId: string) => void;
  tickerEvents: LiveTickerEvent[];
  onInspectTrial: (jobId: string, trialId: string) => void;
}

const STATUS_STYLE: Record<TrialStatus, { badge: string; bar: string }> = {
  passed: {
    badge: 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800',
    bar: 'bg-emerald-600',
  },
  running: {
    badge: 'bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 border-blue-200 dark:border-blue-800',
    bar: 'bg-blue-600',
  },
  queued: {
    badge: 'bg-slate-100 dark:bg-slate-800 text-slate-600 dark:text-slate-300 border-slate-200 dark:border-slate-700',
    bar: 'bg-slate-300 dark:bg-slate-600',
  },
  abandoned: {
    badge: 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800',
    bar: 'bg-rose-600',
  },
  failed: {
    badge: 'bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border-amber-200 dark:border-amber-800',
    bar: 'bg-amber-500',
  },
  budget_tripped: {
    badge: 'bg-orange-50 dark:bg-orange-950/60 text-orange-800 dark:text-orange-300 border-orange-200 dark:border-orange-800',
    bar: 'bg-orange-500',
  },
  canceled: {
    badge: 'bg-slate-100 dark:bg-slate-800 text-slate-500 border-slate-200 dark:border-slate-700',
    bar: 'bg-slate-400',
  },
};

export const MonitorView: React.FC<MonitorViewProps> = ({
  jobs,
  selectedJobId,
  onSelectJob,
  simPaused,
  onToggleSimPaused,
  onCancelJob,
  onRetryFailed,
  tickerEvents,
  onInspectTrial,
}) => {
  const { t } = useI18n();
  const [searchText, setSearchText] = useState('');
  const [statusFilter, setStatusFilter] = useState<string>('all');

  const job = jobs.find((j) => j.id === selectedJobId) ?? jobs[0];

  const counts = useMemo(() => {
    const map: Record<TrialStatus, number> = {
      passed: 0,
      running: 0,
      queued: 0,
      abandoned: 0,
      failed: 0,
      budget_tripped: 0,
      canceled: 0,
    };
    for (const tr of job.trials) {
      map[tr.status] += 1;
    }
    return map;
  }, [job]);

  const totalCost = useMemo(() => job.trials.reduce((s, tr) => s + tr.cost_usd, 0), [job]);

  const filteredTrials = useMemo(() => {
    return job.trials.filter((tr) => {
      if (statusFilter !== 'all' && tr.status !== statusFilter) return false;
      if (searchText.trim()) {
        const q = searchText.toLowerCase();
        const hay = `${tr.trial_id} ${tr.ablation_group} ${tr.axes.benchmark} ${tr.axes.model} ${tr.axes.harness} ${tr.axes.net_profile}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
  }, [job, statusFilter, searchText]);

  const retryableCount =
    counts.failed + counts.abandoned + counts.canceled + counts.budget_tripped;

  return (
    <div className="space-y-5">
      {/* Job Selector & Controls */}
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
                  [{j.status.toUpperCase()}] {j.name} ({j.trials.length})
                </option>
              ))}
            </select>
            <span className="font-mono text-[12px] text-[var(--pb-text-muted)]">
              lock: {job.lock_sha256.slice(0, 16)}…
            </span>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <button
              onClick={onToggleSimPaused}
              className={`inline-flex items-center gap-1.5 px-3.5 py-2 rounded-lg border text-[12.5px] font-semibold transition cursor-pointer ${
                simPaused
                  ? 'border-emerald-300 dark:border-emerald-700 bg-emerald-50 dark:bg-emerald-950/50 text-emerald-700 dark:text-emerald-300'
                  : 'border-amber-300 dark:border-amber-700 bg-amber-50 dark:bg-amber-950/50 text-amber-800 dark:text-amber-300'
              }`}
            >
              {simPaused ? <Play className="w-3.5 h-3.5" /> : <Pause className="w-3.5 h-3.5" />}
              {simPaused ? t.monitor.resumeSim : t.monitor.pauseSim}
            </button>

            <button
              disabled={retryableCount === 0}
              onClick={() => onRetryFailed(job.id)}
              className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 disabled:opacity-40 text-[12.5px] font-semibold transition cursor-pointer"
            >
              <RotateCcw className="w-3.5 h-3.5 text-blue-600 dark:text-blue-400" />
              {t.monitor.retryFailed} ({retryableCount})
            </button>

            <button
              disabled={job.status !== 'running'}
              onClick={() => onCancelJob(job.id)}
              className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-lg border border-rose-200 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/40 hover:bg-rose-100 disabled:opacity-40 text-rose-700 dark:text-rose-300 text-[12.5px] font-semibold transition cursor-pointer"
            >
              <StopCircle className="w-3.5 h-3.5" />
              {t.monitor.cancelJob}
            </button>
          </div>
        </div>

        {/* Stacked Progress Bar */}
        <div className="space-y-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2 text-[12.5px] tabular-nums">
            <div className="flex flex-wrap items-center gap-4">
              {(['passed', 'running', 'queued', 'abandoned', 'failed', 'budget_tripped', 'canceled'] as TrialStatus[])
                .filter((st) => counts[st] > 0)
                .map((st) => (
                  <span key={st} className="inline-flex items-center gap-1.5">
                    <span className={`w-2.5 h-2.5 rounded-full ${STATUS_STYLE[st].bar}`} />
                    <span className="text-[var(--pb-text-muted)]">{t.monitor.statuses[st]}:</span>
                    <strong className="font-mono text-[var(--pb-text)]">{counts[st]}</strong>
                  </span>
                ))}
            </div>
            <div className="font-mono text-[12.5px] text-[var(--pb-text-muted)]">
              {t.monitor.concurrency}: <strong className="text-[var(--pb-text)]">{job.concurrency}</strong> ·{' '}
              {t.monitor.totalSpend}:{' '}
              <strong className="text-blue-700 dark:text-blue-400">${totalCost.toFixed(3)}</strong>
            </div>
          </div>

          <div className="h-2.5 w-full rounded-full bg-slate-200 dark:bg-slate-700 overflow-hidden flex">
            {(['passed', 'running', 'abandoned', 'failed', 'budget_tripped', 'canceled', 'queued'] as TrialStatus[]).map(
              (st) => {
                const pct = (counts[st] / Math.max(1, job.trials.length)) * 100;
                if (pct <= 0) return null;
                return (
                  <div
                    key={st}
                    style={{ width: `${pct}%` }}
                    className={`${STATUS_STYLE[st].bar} transition-all duration-300`}
                    title={`${t.monitor.statuses[st]}: ${counts[st]}`}
                  />
                );
              }
            )}
          </div>
        </div>
      </div>

      {/* Main Split: Trial Table + Live Telemetry Ticker */}
      <div className="grid grid-cols-1 xl:grid-cols-12 gap-5 items-start">
        <div className="xl:col-span-8 surface-card rounded-xl overflow-hidden">
          <div className="p-4 border-b border-[var(--pb-border)] flex flex-wrap items-center justify-between gap-3 bg-[var(--pb-surface-2)]">
            <div className="relative flex-1 min-w-[220px]">
              <Search className="w-4 h-4 text-[var(--pb-text-muted)] absolute left-3 top-1/2 -translate-y-1/2" />
              <input
                value={searchText}
                onChange={(e) => setSearchText(e.target.value)}
                placeholder={t.monitor.searchPlaceholder}
                className="w-full pl-9 pr-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[13px] focus:outline-none focus:border-blue-600"
              />
            </div>
            <div className="flex flex-wrap gap-1.5">
              {(['all', 'running', 'passed', 'abandoned', 'failed', 'queued'] as const).map((st) => (
                <button
                  key={st}
                  onClick={() => setStatusFilter(st)}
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
                  <th className="py-3 px-3.5 text-right">{t.monitor.colTrace}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-[var(--pb-border)] text-[13px]">
                {filteredTrials.map((tr) => {
                  const cachePct =
                    tr.input_tokens > 0
                      ? Math.round((tr.cached_tokens / tr.input_tokens) * 100)
                      : 0;
                  const st = STATUS_STYLE[tr.status];

                  return (
                    <tr
                      key={tr.trial_id}
                      onClick={() => onInspectTrial(job.id, tr.trial_id)}
                      className="hover:bg-blue-50/50 dark:hover:bg-blue-950/25 transition cursor-pointer"
                    >
                      <td className="py-3 px-3.5 font-mono">
                        <div className="font-semibold text-[12.5px] text-[var(--pb-text)]">
                          {tr.trial_id}
                        </div>
                        <div className="text-[11.5px] text-[var(--pb-text-muted)]">
                          {tr.ablation_group}
                        </div>
                      </td>
                      <td className="py-3 px-3.5">
                        <div className="font-mono text-[12.5px] font-semibold text-blue-700 dark:text-blue-400">
                          {tr.axes.benchmark}
                        </div>
                        <div className="font-mono text-[11.5px] text-[var(--pb-text-muted)] flex flex-wrap gap-1.5 mt-0.5">
                          <span>{tr.axes.model}</span>
                          <span>·</span>
                          <span>{tr.axes.harness}</span>
                          <span>·</span>
                          <span>{tr.axes.net_profile}</span>
                        </div>
                      </td>
                      <td className="py-3 px-3.5">
                        <div className="flex flex-col items-start gap-1">
                          <span
                            className={`inline-flex items-center gap-1.5 text-[11.5px] font-semibold px-2.5 py-0.5 rounded-md border ${st.badge}`}
                          >
                            {tr.status === 'passed' && <CheckCircle2 className="w-3.5 h-3.5" />}
                            {tr.status === 'running' && <Activity className="w-3.5 h-3.5" />}
                            {tr.status === 'abandoned' && <AlertTriangle className="w-3.5 h-3.5" />}
                            {tr.status === 'failed' && <XCircle className="w-3.5 h-3.5" />}
                            {tr.status === 'queued' && <Clock className="w-3.5 h-3.5" />}
                            {t.monitor.statuses[tr.status]}
                          </span>
                          {tr.timeout_124_count > 0 && (
                            <span className="font-mono text-[11px] text-amber-700 dark:text-amber-400">
                              exit 124 ×{tr.timeout_124_count}
                            </span>
                          )}
                        </div>
                      </td>
                      <td className="py-3 px-3.5 text-right font-mono tabular-nums text-[12.5px]">
                        {tr.turns}/{tr.max_turns}
                      </td>
                      <td className="py-3 px-3.5 text-right font-mono tabular-nums text-[12.5px]">
                        <div>{((tr.input_tokens + tr.output_tokens) / 1000).toFixed(1)}k</div>
                        <div className="text-[11px] text-emerald-700 dark:text-emerald-400">
                          {cachePct}% {t.monitor.cacheHitShort}
                        </div>
                      </td>
                      <td className="py-3 px-3.5 text-right font-mono tabular-nums text-[12.5px]">
                        ${tr.cost_usd.toFixed(3)}
                      </td>
                      <td className="py-3 px-3.5 text-right">
                        <button
                          onClick={(e) => {
                            e.stopPropagation();
                            onInspectTrial(job.id, tr.trial_id);
                          }}
                          className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[12px] font-medium cursor-pointer"
                        >
                          {t.monitor.btnInspect}
                          <ExternalLink className="w-3.5 h-3.5" />
                        </button>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </div>

        {/* Live 3-Stream SSE Telemetry Ticker */}
        <div className="xl:col-span-4 surface-card rounded-xl overflow-hidden flex flex-col">
          <div className="px-4 py-3.5 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex items-center justify-between">
            <div className="flex items-center gap-2">
              <Radio
                className={`w-4 h-4 ${simPaused ? 'text-slate-400' : 'text-blue-600 dark:text-blue-400'}`}
              />
              <span className="text-[13px] font-bold">{t.monitor.tickerTitle}</span>
            </div>
            <span className="font-mono text-[11px] text-[var(--pb-text-muted)]">
              {simPaused ? t.monitor.tickerPaused : t.monitor.tickerLive}
            </span>
          </div>

          <div className="divide-y divide-[var(--pb-border)] max-h-[540px] overflow-y-auto">
            {tickerEvents.map((ev) => {
              const streamColor =
                ev.stream === 'llm'
                  ? 'bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 border-blue-200 dark:border-blue-800'
                  : ev.stream === 'tool'
                    ? 'bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border-indigo-200 dark:border-indigo-800'
                    : 'bg-sky-50 dark:bg-sky-950/60 text-sky-800 dark:text-sky-300 border-sky-200 dark:border-sky-800';

              return (
                <div key={ev.id} className="p-3.5 space-y-1.5 hover:bg-[var(--pb-surface-2)] transition">
                  <div className="flex items-center justify-between gap-2 font-mono text-[11.5px]">
                    <div className="flex items-center gap-2">
                      <span className={`px-1.5 py-0.5 rounded border uppercase font-bold text-[10.5px] ${streamColor}`}>
                        {ev.stream}
                      </span>
                      <span className="text-[var(--pb-text)] font-semibold">{ev.trial_id}</span>
                    </div>
                    <span className="text-[var(--pb-text-muted)] tabular-nums">{ev.ts}</span>
                  </div>
                  <div className="text-[12.5px] text-[var(--pb-text-secondary)] leading-relaxed">
                    {ev.summary}
                  </div>
                  {ev.badge && (
                    <div>
                      <span
                        className={`inline-block font-mono text-[11px] font-medium px-2 py-0.5 rounded border ${
                          ev.tone === 'good'
                            ? 'bg-emerald-50 dark:bg-emerald-950/50 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800'
                            : ev.tone === 'warn'
                              ? 'bg-amber-50 dark:bg-amber-950/50 text-amber-800 dark:text-amber-300 border-amber-200 dark:border-amber-800'
                              : ev.tone === 'danger'
                                ? 'bg-rose-50 dark:bg-rose-950/50 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800'
                                : 'bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)] border-[var(--pb-border)]'
                        }`}
                      >
                        {ev.badge}
                      </span>
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        </div>
      </div>
    </div>
  );
};
