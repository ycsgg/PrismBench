import React, { useEffect, useMemo, useState } from 'react';
import {
  Activity,
  AlertTriangle,
  ArrowUpRight,
  CheckCircle2,
  Clock,
  ExternalLink,
  Package,
  Radio,
  RefreshCw,
  Search,
  StopCircle,
  UserCheck,
  X,
  XCircle,
} from 'lucide-react';
import type {
  Deliverable,
  DisplayTrialStatus,
  Job,
  LiveTickerEvent,
  Observation,
  Trial,
} from '../types/prism';
import {
  createTrialObservation,
  formatNativeCost,
  getTrialDeliverables,
  getTrialDisplayStatus,
  getTrialObservations,
} from '../utils/apiClient';
import { DeliverablePreview } from '../components/DeliverablePreview';
import { useI18n } from '../i18n';

interface MonitorViewProps {
  jobs: Job[];
  selectedJobId: string | null;
  trials: Trial[];
  loading: boolean;
  sseConnected: boolean;
  onSelectJob: (jobId: string) => void;
  onRefreshJob: () => void;
  onCancelJob: (jobId: string) => Promise<void>;
  tickerEvents: LiveTickerEvent[];
  onInspectTrial: (jobId: string, trialId: string) => void;
}

const STATUS_STYLE: Record<DisplayTrialStatus, { badge: string; bar: string }> = {
  passed: {
    badge: 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800',
    bar: 'bg-emerald-600',
  },
  running: {
    badge: 'bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 border-blue-200 dark:border-blue-800',
    bar: 'bg-blue-600',
  },
  grading: {
    badge: 'bg-cyan-50 dark:bg-cyan-950/60 text-cyan-800 dark:text-cyan-300 border-cyan-200 dark:border-cyan-800',
    bar: 'bg-cyan-500',
  },
  pending: {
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
  cancelled: {
    badge: 'bg-slate-100 dark:bg-slate-800 text-slate-500 border-slate-200 dark:border-slate-700',
    bar: 'bg-slate-400',
  },
};

export const MonitorView: React.FC<MonitorViewProps> = ({
  jobs,
  selectedJobId,
  trials,
  loading,
  sseConnected,
  onSelectJob,
  onRefreshJob,
  onCancelJob,
  tickerEvents,
  onInspectTrial,
}) => {
  const { t } = useI18n();
  const [searchText, setSearchText] = useState('');
  const [statusFilter, setStatusFilter] = useState<string>('all');
  const [cancelling, setCancelling] = useState(false);

  // Selected trial for Deliverables & Human Observations panel
  const [focusedTrialId, setFocusedTrialId] = useState<string | null>(null);
  const [deliverables, setDeliverables] = useState<Deliverable[]>([]);
  const [observations, setObservations] = useState<Observation[]>([]);
  const [loadingDetail, setLoadingDetail] = useState(false);

  // Inline Human Score form
  const [humanScore, setHumanScore] = useState<number>(1.0);
  const [humanPassed, setHumanPassed] = useState<boolean>(true);
  const [humanRationale, setHumanRationale] = useState<string>('');
  const [submittingObs, setSubmittingObs] = useState(false);
  const [obsError, setObsError] = useState<string | null>(null);

  const job = jobs.find((j) => j.id === selectedJobId) ?? jobs[0] ?? null;
  const focusedTrial = useMemo(
    () => (focusedTrialId ? trials.find((tr) => tr.id === focusedTrialId) ?? null : null),
    [trials, focusedTrialId]
  );

  useEffect(() => {
    if (!focusedTrial) return;
    let cancelled = false;
    setLoadingDetail(true);
    setObsError(null);
    Promise.all([
      getTrialDeliverables(focusedTrial.id).catch(() => []),
      getTrialObservations(focusedTrial.id).catch(() => []),
    ])
      .then(([delivs, obs]) => {
        if (cancelled) return;
        setDeliverables(delivs);
        setObservations(obs);
      })
      .finally(() => {
        if (!cancelled) setLoadingDetail(false);
      });
    return () => {
      cancelled = true;
    };
  }, [focusedTrial?.id]);

  const counts = useMemo(() => {
    const map: Record<DisplayTrialStatus, number> = {
      passed: 0,
      running: 0,
      grading: 0,
      pending: 0,
      abandoned: 0,
      failed: 0,
      cancelled: 0,
    };
    for (const tr of trials) {
      map[getTrialDisplayStatus(tr)] += 1;
    }
    return map;
  }, [trials]);

  const totalCost = useMemo(
    () => trials.reduce((s, tr) => s + (tr.cost_native ?? tr.cost_usd ?? 0), 0),
    [trials]
  );
  const jobCurrency =
    job?.currency ?? trials.find((tr) => tr.currency)?.currency ?? 'USD';

  const filteredTrials = useMemo(() => {
    return trials.filter((tr) => {
      const disp = getTrialDisplayStatus(tr);
      if (statusFilter !== 'all' && disp !== statusFilter) return false;
      if (searchText.trim()) {
        const q = searchText.toLowerCase();
        const axesText = Object.values(tr.axes ?? {}).join(' ');
        const hay = `${tr.id} ${tr.group_key} ${axesText}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
  }, [trials, statusFilter, searchText]);

  if (!job) {
    return (
      <div className="surface-card rounded-xl p-10 text-center text-[13.5px] text-[var(--pb-text-muted)]">
        {loading ? t.common.loading : t.monitor.noJobs}
      </div>
    );
  }

  const isJobActive = job.status === 'running' || job.status === 'pending';

  const handleCancel = async () => {
    setCancelling(true);
    try {
      await onCancelJob(job.id);
    } finally {
      setCancelling(false);
    }
  };

  const handleSubmitObservation = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!focusedTrial) return;
    setSubmittingObs(true);
    setObsError(null);
    try {
      const created = await createTrialObservation(focusedTrial.id, {
        source: 'human',
        score: Math.max(0, Math.min(1, humanScore)),
        passed: humanPassed,
        rationale: humanRationale.trim() || undefined,
      });
      setObservations((prev) => [created, ...prev]);
      setHumanRationale('');
    } catch (err) {
      setObsError(err instanceof Error ? err.message : 'Submit failed');
    } finally {
      setSubmittingObs(false);
    }
  };

  return (
    <div className="space-y-5">
      {/* Job Selector & Live Controls */}
      <div className="surface-card rounded-xl p-5 space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex flex-wrap items-center gap-3">
            <label className="text-[12.5px] font-semibold text-[var(--pb-text-muted)]">
              {t.monitor.activeJobLabel}:
            </label>
            <select
              value={job.id}
              onChange={(e) => {
                setFocusedTrialId(null);
                onSelectJob(e.target.value);
              }}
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

            <button
              disabled={!isJobActive || cancelling}
              onClick={() => void handleCancel()}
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
              {(['passed', 'running', 'grading', 'pending', 'abandoned', 'failed', 'cancelled'] as DisplayTrialStatus[])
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
              {t.monitor.modeLabel}: <strong className="text-[var(--pb-text)]">{job.mode || 'docker'}</strong> ·{' '}
              {t.monitor.totalSpend}:{' '}
              <strong className="text-blue-700 dark:text-blue-400">
                {formatNativeCost(totalCost, jobCurrency)}
              </strong>
            </div>
          </div>

          <div className="h-2.5 w-full rounded-full bg-slate-200 dark:bg-slate-700 overflow-hidden flex">
            {(['passed', 'running', 'grading', 'abandoned', 'failed', 'cancelled', 'pending'] as DisplayTrialStatus[]).map(
              (st) => {
                const pct = (counts[st] / Math.max(1, trials.length)) * 100;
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

      {/* Main Split: Trial Table + Real SSE Ticker */}
      <div className="grid grid-cols-1 xl:grid-cols-12 gap-5 items-start">
        <div className="xl:col-span-8 space-y-5">
          <div className="surface-card rounded-xl overflow-hidden">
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
                {(['all', 'running', 'passed', 'failed', 'abandoned', 'pending'] as const).map((st) => (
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
                    const disp = getTrialDisplayStatus(tr);
                    const cachePct =
                      tr.input_tokens > 0
                        ? Math.round((tr.cached_tokens / tr.input_tokens) * 100)
                        : 0;
                    const st = STATUS_STYLE[disp];
                    const maxTurns = tr.budget?.max_turns;
                    const isFocused = focusedTrial?.id === tr.id;

                    return (
                      <tr
                        key={tr.id}
                        onClick={() => setFocusedTrialId(tr.id)}
                        className={`transition cursor-pointer ${
                          isFocused
                            ? 'bg-blue-50/80 dark:bg-blue-950/35'
                            : 'hover:bg-blue-50/40 dark:hover:bg-blue-950/20'
                        }`}
                      >
                        <td className="py-3 px-3.5 font-mono">
                          <button
                            type="button"
                            onClick={(e) => {
                              e.stopPropagation();
                              onInspectTrial(job.id, tr.id);
                            }}
                            title={t.monitor.btnInspect}
                            className="group inline-flex items-center gap-1 font-semibold text-[12.5px] text-blue-600 dark:text-blue-400 hover:underline cursor-pointer text-left"
                          >
                            <span>{tr.id}</span>
                            <ArrowUpRight className="w-3.5 h-3.5 opacity-65 group-hover:opacity-100 shrink-0 transition" />
                          </button>
                          {tr.repeat_index > 1 && (
                            <div className="text-[11px] text-[var(--pb-text-muted)]">
                              r{tr.repeat_index}
                            </div>
                          )}
                        </td>
                        <td className="py-3 px-3.5">
                          <div className="font-mono text-[12.5px] font-semibold text-blue-700 dark:text-blue-400">
                            {tr.axes?.benchmark || '—'}
                          </div>
                          <div className="font-mono text-[11.5px] text-[var(--pb-text-muted)] flex flex-wrap gap-1.5 mt-0.5">
                            <span>{tr.axes?.model || '—'}</span>
                            <span>·</span>
                            <span>{tr.axes?.harness || '—'}</span>
                            {tr.axes?.net_profile && (
                              <>
                                <span>·</span>
                                <span>{tr.axes.net_profile}</span>
                              </>
                            )}
                          </div>
                          {tr.error && (
                            <div className="text-[11.5px] text-rose-600 dark:text-rose-400 mt-0.5 truncate max-w-md">
                              {tr.error}
                            </div>
                          )}
                        </td>
                        <td className="py-3 px-3.5">
                          <span
                            className={`inline-flex items-center gap-1.5 text-[11.5px] font-semibold px-2.5 py-0.5 rounded-md border ${st.badge}`}
                          >
                            {disp === 'passed' && <CheckCircle2 className="w-3.5 h-3.5" />}
                            {(disp === 'running' || disp === 'grading') && (
                              <Activity className="w-3.5 h-3.5" />
                            )}
                            {disp === 'abandoned' && <AlertTriangle className="w-3.5 h-3.5" />}
                            {disp === 'failed' && <XCircle className="w-3.5 h-3.5" />}
                            {disp === 'pending' && <Clock className="w-3.5 h-3.5" />}
                            {t.monitor.statuses[disp]}
                          </span>
                        </td>
                        <td className="py-3 px-3.5 text-right font-mono tabular-nums text-[12.5px]">
                          {maxTurns ? `${tr.turns}/${maxTurns}` : tr.turns}
                        </td>
                        <td className="py-3 px-3.5 text-right font-mono tabular-nums text-[12.5px]">
                          <div>{((tr.input_tokens + tr.output_tokens) / 1000).toFixed(1)}k</div>
                          <div className="text-[11px] text-emerald-700 dark:text-emerald-400">
                            {cachePct}% {t.monitor.cacheHitShort}
                          </div>
                        </td>
                        <td className="py-3 px-3.5 text-right font-mono tabular-nums text-[12.5px]">
                          {formatNativeCost(
                            tr.cost_native ?? tr.cost_usd,
                            tr.currency ?? jobCurrency
                          )}
                        </td>
                        <td className="py-3 px-3.5 text-right">
                          <div className="inline-flex items-center gap-1.5">
                            <button
                              onClick={(e) => {
                                e.stopPropagation();
                                setFocusedTrialId(tr.id);
                              }}
                              className="inline-flex items-center gap-1 px-2 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[11.5px] font-medium cursor-pointer"
                            >
                              <Package className="w-3.5 h-3.5 text-blue-600 dark:text-blue-400" />
                              {t.monitor.tabDeliverables}
                            </button>
                            <button
                              onClick={(e) => {
                                e.stopPropagation();
                                onInspectTrial(job.id, tr.id);
                              }}
                              className="inline-flex items-center gap-1 px-2 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[11.5px] font-medium cursor-pointer"
                            >
                              {t.monitor.btnInspect}
                              <ExternalLink className="w-3 h-3" />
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

          {/* Trial Deliverables & Pointwise Human Observation Panel */}
          {focusedTrial && (
            <div className="surface-card rounded-xl p-5 space-y-5">
              <div className="flex flex-wrap items-center justify-between gap-3 pb-3.5 border-b border-[var(--pb-border)]">
                <div className="flex flex-wrap items-center gap-2.5">
                  <Package className="w-4 h-4 text-blue-600 dark:text-blue-400" />
                  <span className="text-[14.5px] font-bold">
                    {t.monitor.detailTitle} ·{' '}
                    <code className="font-mono text-blue-700 dark:text-blue-400">
                      {focusedTrial.id}
                    </code>
                  </span>
                </div>
                <div className="flex items-center gap-2">
                  <button
                    onClick={() => onInspectTrial(job.id, focusedTrial.id)}
                    className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 text-[12px] font-semibold cursor-pointer"
                  >
                    {t.monitor.btnOpenTraces}
                    <ExternalLink className="w-3.5 h-3.5" />
                  </button>
                  <button
                    onClick={() => setFocusedTrialId(null)}
                    className="p-1.5 rounded-md hover:bg-[var(--pb-surface-2)] text-[var(--pb-text-muted)] cursor-pointer"
                  >
                    <X className="w-4 h-4" />
                  </button>
                </div>
              </div>

              {loadingDetail ? (
                <div className="p-6 text-center text-[13px] text-[var(--pb-text-muted)]">
                  {t.common.loading}
                </div>
              ) : (
                <div className="space-y-5">
                  {/* Deliverables Preview */}
                  <div className="space-y-2">
                    <h4 className="text-[13px] font-bold text-[var(--pb-text)]">
                      {t.monitor.deliverablesTitle} ({deliverables.length})
                    </h4>
                    <DeliverablePreview deliverables={deliverables} heightClass="h-[360px]" />
                  </div>

                  {/* Observations List */}
                  <div className="space-y-2.5">
                    <h4 className="text-[13px] font-bold text-[var(--pb-text)]">
                      {t.monitor.observationsTitle} ({observations.length})
                    </h4>
                    {observations.length === 0 ? (
                      <div className="rounded-lg border border-dashed border-[var(--pb-border-strong)] p-4 text-center text-[12.5px] text-[var(--pb-text-muted)]">
                        {t.monitor.noObservations}
                      </div>
                    ) : (
                      <div className="space-y-2">
                        {observations.map((obs) => (
                          <div
                            key={obs.id}
                            className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3 flex flex-wrap items-start justify-between gap-2 text-[12.5px]"
                          >
                            <div className="space-y-1">
                              <div className="flex flex-wrap items-center gap-2 font-mono">
                                <span
                                  className={`px-2 py-0.5 rounded text-[11px] font-semibold uppercase border ${
                                    obs.source === 'human'
                                      ? 'bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border-indigo-200 dark:border-indigo-800'
                                      : obs.source === 'llm'
                                        ? 'bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border-amber-200 dark:border-amber-800'
                                        : 'bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)] border-[var(--pb-border)]'
                                  }`}
                                >
                                  {obs.source}
                                </span>
                                <span className="font-bold tabular-nums">
                                  score={obs.score.toFixed(2)}
                                </span>
                                <span
                                  className={`px-2 py-0.5 rounded text-[11px] font-semibold ${
                                    obs.passed
                                      ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300'
                                      : 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300'
                                  }`}
                                >
                                  {obs.passed ? 'PASSED' : 'FAILED'}
                                </span>
                              </div>
                              {obs.rationale && (
                                <p className="text-[var(--pb-text-secondary)] leading-relaxed">
                                  {obs.rationale}
                                </p>
                              )}
                            </div>
                            {obs.created_at && (
                              <span className="font-mono text-[11px] text-[var(--pb-text-muted)]">
                                {new Date(obs.created_at).toLocaleString()}
                              </span>
                            )}
                          </div>
                        ))}
                      </div>
                    )}
                  </div>

                  {/* Compact Pointwise Human Grading Form */}
                  <form
                    onSubmit={(e) => void handleSubmitObservation(e)}
                    className="rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50/40 dark:bg-blue-950/20 p-4 space-y-3"
                  >
                    <div className="flex items-center gap-2 text-[13px] font-bold text-blue-800 dark:text-blue-300">
                      <UserCheck className="w-4 h-4" />
                      {t.monitor.humanGradeTitle}
                    </div>
                    <div className="flex flex-wrap items-center gap-4">
                      <label className="flex items-center gap-2 text-[12.5px]">
                        <span className="text-[var(--pb-text-secondary)] font-medium">
                          {t.monitor.scoreLabel}:
                        </span>
                        <input
                          type="number"
                          min={0}
                          max={1}
                          step={0.05}
                          value={humanScore}
                          onChange={(e) => setHumanScore(Number(e.target.value))}
                          className="w-24 px-2.5 py-1 rounded-md border border-[var(--pb-border-strong)] bg-white dark:bg-slate-900 font-mono text-[13px] tabular-nums"
                        />
                      </label>

                      <label className="inline-flex items-center gap-2 text-[12.5px] font-medium cursor-pointer select-none">
                        <input
                          type="checkbox"
                          checked={humanPassed}
                          onChange={(e) => setHumanPassed(e.target.checked)}
                          className="rounded border-blue-400 text-blue-600 focus:ring-blue-500"
                        />
                        <span>{t.monitor.passedLabel}</span>
                      </label>
                    </div>

                    <div className="flex flex-wrap items-center gap-2.5">
                      <input
                        value={humanRationale}
                        onChange={(e) => setHumanRationale(e.target.value)}
                        placeholder={t.monitor.rationalePlaceholder}
                        className="flex-1 min-w-[200px] px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-white dark:bg-slate-900 text-[13px] focus:outline-none focus:border-blue-600"
                      />
                      <button
                        type="submit"
                        disabled={submittingObs}
                        className="px-4 py-1.5 rounded-lg bg-blue-600 hover:bg-blue-700 disabled:opacity-50 text-white text-[12.5px] font-semibold cursor-pointer"
                      >
                        {submittingObs ? t.monitor.submittingScore : t.monitor.btnSubmitScore}
                      </button>
                    </div>

                    {obsError && (
                      <div className="text-[12px] text-rose-600 dark:text-rose-400">{obsError}</div>
                    )}
                  </form>
                </div>
              )}
            </div>
          )}
        </div>

        {/* Real SSE Event Stream Ticker */}
        <div className="xl:col-span-4 surface-card rounded-xl overflow-hidden flex flex-col">
          <div className="px-4 py-3.5 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex items-center justify-between">
            <div className="flex items-center gap-2">
              <Radio
                className={`w-4 h-4 ${
                  sseConnected ? 'text-blue-600 dark:text-blue-400' : 'text-slate-400'
                }`}
              />
              <span className="text-[13px] font-bold">{t.monitor.tickerTitle}</span>
            </div>
            <span className="font-mono text-[11px] text-[var(--pb-text-muted)]">
              {sseConnected ? t.monitor.sseConnected : t.monitor.sseIdle}
            </span>
          </div>

          <div className="divide-y divide-[var(--pb-border)] max-h-[540px] overflow-y-auto">
            {tickerEvents.length === 0 ? (
              <div className="p-6 text-center text-[12.5px] text-[var(--pb-text-muted)]">
                {t.monitor.noEventsYet}
              </div>
            ) : (
              tickerEvents.map((ev) => {
                const streamColor =
                  ev.stream === 'llm'
                    ? 'bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border-indigo-200 dark:border-indigo-800'
                    : ev.stream === 'tool'
                      ? 'bg-violet-50 dark:bg-violet-950/60 text-violet-700 dark:text-violet-300 border-violet-200 dark:border-violet-800'
                      : ev.stream === 'net'
                        ? 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800'
                        : 'bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 border-blue-200 dark:border-blue-800';

                return (
                  <div
                    key={ev.id}
                    className="p-3.5 space-y-1.5 hover:bg-[var(--pb-surface-2)] transition"
                  >
                    <div className="flex items-center justify-between gap-2 font-mono text-[11.5px]">
                      <div className="flex items-center gap-2">
                        <span
                          className={`px-1.5 py-0.5 rounded border uppercase font-bold text-[10.5px] ${streamColor}`}
                        >
                          {ev.stream}
                        </span>
                        <span className="text-[var(--pb-text)] font-semibold">{ev.trial_id}</span>
                      </div>
                      <span className="text-[var(--pb-text-muted)] tabular-nums">{ev.ts}</span>
                    </div>
                    <div className="text-[12.5px] text-[var(--pb-text-secondary)] leading-relaxed break-words">
                      {ev.summary}
                    </div>
                    {ev.badge && (
                      <div>
                        <span className="inline-block font-mono text-[11px] font-medium px-2 py-0.5 rounded border bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)] border-[var(--pb-border)]">
                          {ev.badge}
                        </span>
                      </div>
                    )}
                  </div>
                );
              })
            )}
          </div>
        </div>
      </div>
    </div>
  );
};
