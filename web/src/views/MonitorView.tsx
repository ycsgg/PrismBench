import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Activity,
  AlertTriangle,
  ArrowUpRight,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  ClipboardCheck,
  Clock,
  Cpu,
  ExternalLink,
  Globe,
  List,
  Package,
  Pause,
  Play,
  Radio,
  RefreshCw,
  RotateCcw,
  Search,
  StopCircle,
  Terminal,
  Trash2,
  UserCheck,
  X,
  XCircle,
  Zap,
} from 'lucide-react';
import type {
  Deliverable,
  DisplayTrialStatus,
  Job,
  ModelLeaseStatus,
  Observation,
  TraceEvent,
  Trial,
} from '../types/prism';
import {
  createTrialObservation,
  fetchTrialTraces,
  formatNativeCost,
  getModelLeaseStatus,
  getTrialDeliverables,
  getTrialDisplayStatus,
  getTrialObservations,
  type OpenPrismTrajPayload,
} from '../utils/apiClient';
import {
  formatTracePreviewText,
  formatTrialOptionLabel,
  formatWallClock,
} from '../utils/trialFormat';
import { DeliverablePreview } from '../components/DeliverablePreview';
import { useI18n } from '../i18n';

type MonitorSubTab = 'trials' | 'live_trace';
type StreamFilter = 'all' | 'llm' | 'tool' | 'net';

interface MonitorViewProps {
  jobs: Job[];
  selectedJobId: string | null;
  trials: Trial[];
  loading: boolean;
  sseConnected: boolean;
  onSelectJob: (jobId: string) => void;
  onRefreshJob: () => void;
  onCancelJob: (jobId: string) => Promise<void>;
  onPauseJob?: (jobId: string) => Promise<void>;
  onResumeJob?: (jobId: string) => Promise<void>;
  onCancelTrial: (jobId: string, trialId: string) => Promise<void>;
  onPauseTrial?: (jobId: string, trialId: string) => Promise<void>;
  onResumeTrial?: (jobId: string, trialId: string) => Promise<void>;
  onRetryFailed: (jobId: string) => Promise<void>;
  onDeleteJob: (jobId: string, force?: boolean) => Promise<void>;
  liveTraceEvents: TraceEvent[];
  onInspectTrial: (jobId: string, trialId: string) => void;
  onOpenInPrismTraj?: (jobId: string, opts?: OpenPrismTrajPayload) => void;
  openingPrismTraj?: boolean;
}

const STATUS_STYLE: Record<DisplayTrialStatus, { badge: string; bar: string }> = {
  passed: {
    badge:
      'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800',
    bar: 'bg-emerald-600',
  },
  running: {
    badge:
      'bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 border-blue-200 dark:border-blue-800',
    bar: 'bg-blue-600',
  },
  paused: {
    badge:
      'bg-violet-50 dark:bg-violet-950/60 text-violet-700 dark:text-violet-300 border-violet-200 dark:border-violet-800',
    bar: 'bg-violet-500',
  },
  grading: {
    badge:
      'bg-cyan-50 dark:bg-cyan-950/60 text-cyan-800 dark:text-cyan-300 border-cyan-200 dark:border-cyan-800',
    bar: 'bg-cyan-500',
  },
  pending_evaluation: {
    badge:
      'bg-sky-50 dark:bg-sky-950/50 text-sky-700 dark:text-sky-300 border-sky-200 dark:border-sky-800',
    bar: 'bg-sky-500',
  },
  pending: {
    badge:
      'bg-slate-100 dark:bg-slate-800 text-slate-600 dark:text-slate-300 border-slate-200 dark:border-slate-700',
    bar: 'bg-slate-300 dark:bg-slate-600',
  },
  abandoned: {
    badge:
      'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800',
    bar: 'bg-rose-600',
  },
  failed: {
    badge:
      'bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border-amber-200 dark:border-amber-800',
    bar: 'bg-amber-500',
  },
  cancelled: {
    badge:
      'bg-slate-100 dark:bg-slate-800 text-slate-500 border-slate-200 dark:border-slate-700',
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
  onPauseJob,
  onResumeJob,
  onCancelTrial,
  onPauseTrial,
  onResumeTrial,
  onRetryFailed,
  onDeleteJob,
  liveTraceEvents,
  onInspectTrial,
  onOpenInPrismTraj,
  openingPrismTraj,
}) => {
  const { t, locale } = useI18n();
  const [subTab, setSubTab] = useState<MonitorSubTab>('trials');
  const [searchText, setSearchText] = useState('');
  const [statusFilter, setStatusFilter] = useState<string>('all');
  const [cancelling, setCancelling] = useState(false);
  const [pausingJob, setPausingJob] = useState(false);
  const [retryingFailed, setRetryingFailed] = useState(false);
  const [confirmDeleteJob, setConfirmDeleteJob] = useState(false);
  const [deletingJob, setDeletingJob] = useState(false);
  const [stoppingTrialId, setStoppingTrialId] = useState<string | null>(null);
  const [pausingTrialId, setPausingTrialId] = useState<string | null>(null);

  // Tab 1 Deliverables drawer selection
  const [drawerTrialId, setDrawerTrialId] = useState<string | null>(null);

  // Tab 2 Live Trace selection & state (strictly bound to owning trialId + race-safe seq guard)
  const [traceTrialId, setTraceTrialId] = useState<string | null>(null);
  const [fetchedTracesState, setFetchedTracesState] = useState<{
    trialId: string | null;
    items: TraceEvent[];
  }>({ trialId: null, items: [] });
  const traceReqSeqRef = useRef(0);
  const [loadingTraces, setLoadingTraces] = useState(false);
  const [streamFilter, setStreamFilter] = useState<StreamFilter>('all');
  const [newestFirst, setNewestFirst] = useState(false);
  const [autoScroll, setAutoScroll] = useState(true);
  const [expandedKeys, setExpandedKeys] = useState<Record<string, boolean>>({});
  const traceScrollRef = useRef<HTMLDivElement | null>(null);
  const [nowMs, setNowMs] = useState<number>(() => Date.now());

  // Deliverables & Observations shared loader (for active drawer in Tab 1 OR traceTrial in Tab 2)
  const [deliverables, setDeliverables] = useState<Deliverable[]>([]);
  const [observations, setObservations] = useState<Observation[]>([]);
  const [loadingDetail, setLoadingDetail] = useState(false);

  // Inline Human Score form
  const [humanScore, setHumanScore] = useState<number>(1.0);
  const [humanPassed, setHumanPassed] = useState<boolean>(true);
  const [humanRationale, setHumanRationale] = useState<string>('');
  const [submittingObs, setSubmittingObs] = useState(false);
  const [obsError, setObsError] = useState<string | null>(null);

  // Model Gateway concurrency lease pool status
  const [modelLeases, setModelLeases] = useState<ModelLeaseStatus[]>([]);

  const job = jobs.find((j) => j.id === selectedJobId) ?? jobs[0] ?? null;
  const anyJobRunning = useMemo(
    () =>
      jobs.some(
        (j) => j.status === 'running' || j.status === 'pending' || j.status === 'paused'
      ),
    [jobs]
  );

  useEffect(() => {
    let cancelled = false;
    const pollLeases = async () => {
      try {
        const items = await getModelLeaseStatus();
        if (!cancelled) {
          setModelLeases(items.filter((it) => it.busy > 0 || it.queued > 0));
        }
      } catch {
        // ignore transient poll errors
      }
    };
    void pollLeases();
    if (!anyJobRunning) {
      return () => {
        cancelled = true;
      };
    }
    const timer = window.setInterval(() => {
      void pollLeases();
    }, 2000);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [anyJobRunning, job?.id]);

  const drawerTrial = useMemo(
    () => (drawerTrialId ? trials.find((tr) => tr.id === drawerTrialId) ?? null : null),
    [trials, drawerTrialId]
  );

  // Close right-side slide-over drawer on Escape key
  useEffect(() => {
    if (!drawerTrialId) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setDrawerTrialId(null);
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [drawerTrialId]);

  // Default traceTrial to explicit selection, or first running/grading trial, or first trial
  const traceTrial = useMemo(() => {
    if (traceTrialId) {
      const exact = trials.find((tr) => tr.id === traceTrialId);
      if (exact) return exact;
    }
    return (
      trials.find((tr) => tr.status === 'running' || tr.status === 'grading') ??
      trials[0] ??
      null
    );
  }, [trials, traceTrialId]);

  const activeDetailTrial = subTab === 'live_trace' ? traceTrial : drawerTrial;

  // Fetch deliverables & observations for whichever trial is inspected
  useEffect(() => {
    if (!activeDetailTrial) {
      setDeliverables([]);
      setObservations([]);
      return;
    }
    let cancelled = false;
    setLoadingDetail(true);
    setObsError(null);
    Promise.all([
      getTrialDeliverables(activeDetailTrial.id).catch(() => []),
      getTrialObservations(activeDetailTrial.id).catch(() => []),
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
  }, [activeDetailTrial?.id, activeDetailTrial?.status]);

  useEffect(() => {
    if (!anyJobRunning) return;
    setNowMs(Date.now());
    const timer = window.setInterval(() => setNowMs(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [anyJobRunning]);

  const getLiveDurationMs = useCallback(
    (tr: Trial): number => {
      if (tr.status === 'running' || tr.status === 'grading') {
        const sliceStartRaw =
          typeof tr.extra?.slice_started_at === 'string' ? tr.extra.slice_started_at : null;
        if (sliceStartRaw) {
          const sliceStart = Date.parse(sliceStartRaw);
          if (!Number.isNaN(sliceStart) && sliceStart > 0) {
            return Math.max(tr.duration_ms || 0, Math.max(0, nowMs - sliceStart));
          }
        }
        if (tr.started_at) {
          const started = Date.parse(tr.started_at);
          if (!Number.isNaN(started) && started > 0) {
            return Math.max(tr.duration_ms || 0, Math.max(0, nowMs - started));
          }
        }
      }
      return tr.duration_ms || 0;
    },
    [nowMs]
  );

  // Fetch traces for Tab 2 selected trial (initial + gentle 2s backup polling while running)
  const loadTraces = useCallback(async (trialId: string, showSpinner: boolean) => {
    const reqSeq = ++traceReqSeqRef.current;
    if (showSpinner) {
      setLoadingTraces(true);
      setFetchedTracesState((prev) =>
        prev.trialId === trialId ? prev : { trialId, items: [] }
      );
    }
    try {
      const items = await fetchTrialTraces(trialId);
      if (traceReqSeqRef.current !== reqSeq) return;
      setFetchedTracesState({ trialId, items });
    } catch {
      if (traceReqSeqRef.current !== reqSeq) return;
      if (showSpinner) setFetchedTracesState({ trialId, items: [] });
    } finally {
      if (traceReqSeqRef.current === reqSeq && showSpinner) {
        setLoadingTraces(false);
      }
    }
  }, []);

  const isTraceTrialActive =
    traceTrial != null &&
    (traceTrial.status === 'running' ||
      traceTrial.status === 'grading' ||
      traceTrial.status === 'pending');

  useEffect(() => {
    if (subTab !== 'live_trace' || !traceTrial) return;
    setExpandedKeys({});
    setFetchedTracesState({ trialId: traceTrial.id, items: [] });
    void loadTraces(traceTrial.id, true);
  }, [subTab, traceTrial?.id, loadTraces]);

  useEffect(() => {
    if (subTab !== 'live_trace' || !traceTrial || !isTraceTrialActive) return;
    const activeId = traceTrial.id;
    const timer = window.setInterval(() => {
      void loadTraces(activeId, false);
    }, 2000);
    return () => window.clearInterval(timer);
  }, [subTab, traceTrial?.id, isTraceTrialActive, loadTraces]);

  // Merge fetched traces + live SSE trace events strictly for traceTrial.id, deduped by stream:seq
  const mergedTraces = useMemo(() => {
    if (!traceTrial) return [];
    const byKey = new Map<string, TraceEvent>();
    if (fetchedTracesState.trialId === traceTrial.id) {
      for (const ev of fetchedTracesState.items) {
        if (ev.trial_id && ev.trial_id !== traceTrial.id) continue;
        byKey.set(`${ev.stream}:${ev.seq}`, ev);
      }
    }
    for (const ev of liveTraceEvents) {
      if (ev.trial_id !== traceTrial.id) continue;
      byKey.set(`${ev.stream}:${ev.seq}`, ev);
    }
    const list = Array.from(byKey.values());
    list.sort((a, b) => {
      const ta = Date.parse(a.ts || '') || 0;
      const tb = Date.parse(b.ts || '') || 0;
      if (ta !== tb) return ta - tb;
      return (a.seq ?? 0) - (b.seq ?? 0);
    });
    return list;
  }, [traceTrial?.id, fetchedTracesState, liveTraceEvents]);

  const streamCounts = useMemo(() => {
    const c = { all: mergedTraces.length, llm: 0, tool: 0, net: 0 };
    for (const ev of mergedTraces) {
      if (ev.stream === 'llm') c.llm += 1;
      else if (ev.stream === 'tool') c.tool += 1;
      else if (ev.stream === 'net') c.net += 1;
    }
    return c;
  }, [mergedTraces]);

  const visibleTraces = useMemo(() => {
    const filtered =
      streamFilter === 'all'
        ? mergedTraces
        : mergedTraces.filter((ev) => ev.stream === streamFilter);
    return newestFirst ? [...filtered].reverse() : filtered;
  }, [mergedTraces, streamFilter, newestFirst]);

  // Auto-scroll trace container when new events arrive
  useEffect(() => {
    if (subTab !== 'live_trace' || !autoScroll || !traceScrollRef.current) return;
    const el = traceScrollRef.current;
    if (newestFirst) {
      el.scrollTop = 0;
    } else {
      el.scrollTop = el.scrollHeight;
    }
  }, [visibleTraces.length, subTab, autoScroll, newestFirst]);

  const counts = useMemo(() => {
    const map: Record<DisplayTrialStatus, number> = {
      passed: 0,
      pending_evaluation: 0,
      running: 0,
      paused: 0,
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
  const tokenTotals = useMemo(() => {
    let input = 0;
    let output = 0;
    let cached = 0;
    for (const tr of trials) {
      input += tr.input_tokens ?? 0;
      output += tr.output_tokens ?? 0;
      cached += tr.cached_tokens ?? 0;
    }
    const total = input + output;
    const cachePct = input > 0 ? Math.round((cached / input) * 100) : 0;
    return { total, input, output, cached, cachePct };
  }, [trials]);
  const formatCompactTokens = (n: number): string => {
    if (n >= 1_000_000_000) return `${(n / 1_000_000_000).toFixed(2)}B`;
    if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(2)}M`;
    if (n >= 1_000) return `${(n / 1_000).toFixed(1)}K`;
    return String(n);
  };
  const jobCurrency =
    job?.currency ?? trials.find((tr) => tr.currency)?.currency ?? 'USD';

  const filteredTrials = useMemo(() => {
    return trials.filter((tr) => {
      const disp = getTrialDisplayStatus(tr);
      if (statusFilter !== 'all' && disp !== statusFilter) return false;
      if (searchText.trim()) {
        const q = searchText.toLowerCase();
        const axesText = Object.values(tr.axes ?? {}).join(' ');
        const hay = `${tr.id} ${tr.group_key} ${axesText} ${tr.error ?? ''}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
  }, [trials, statusFilter, searchText]);

  const hasRetryableTrials = useMemo(
    () =>
      trials.some((tr) => {
        const d = getTrialDisplayStatus(tr);
        return d === 'failed' || d === 'cancelled' || d === 'abandoned';
      }),
    [trials]
  );

  if (!job) {
    return (
      <div className="surface-card rounded-xl p-10 text-center text-[13.5px] text-[var(--pb-text-muted)]">
        {loading ? t.common.loading : t.monitor.noJobs}
      </div>
    );
  }

  const isJobPaused = job.status === 'paused';
  const isJobActive = job.status === 'running' || job.status === 'pending' || isJobPaused;

  const handlePauseOrResumeJob = async () => {
    setPausingJob(true);
    try {
      if (isJobPaused && onResumeJob) {
        await onResumeJob(job.id);
      } else if (!isJobPaused && onPauseJob) {
        await onPauseJob(job.id);
      }
    } finally {
      setPausingJob(false);
    }
  };

  const handlePauseOrResumeTrial = async (trialId: string, currentlyPaused: boolean) => {
    setPausingTrialId(trialId);
    try {
      if (currentlyPaused && onResumeTrial) {
        await onResumeTrial(job.id, trialId);
      } else if (!currentlyPaused && onPauseTrial) {
        await onPauseTrial(job.id, trialId);
      }
    } finally {
      setPausingTrialId(null);
    }
  };

  const handleCancel = async () => {
    setCancelling(true);
    try {
      await onCancelJob(job.id);
    } finally {
      setCancelling(false);
    }
  };

  const handleRetryFailedClick = async () => {
    setRetryingFailed(true);
    try {
      await onRetryFailed(job.id);
    } finally {
      setRetryingFailed(false);
    }
  };

  const handleConfirmDeleteJob = async () => {
    setDeletingJob(true);
    try {
      await onDeleteJob(job.id, isJobActive);
      setConfirmDeleteJob(false);
    } finally {
      setDeletingJob(false);
    }
  };

  const handleStopTrial = async (trialId: string) => {
    setStoppingTrialId(trialId);
    try {
      await onCancelTrial(job.id, trialId);
    } finally {
      setStoppingTrialId(null);
    }
  };

  const openTrialLiveTrace = (trialId: string) => {
    traceReqSeqRef.current += 1;
    setFetchedTracesState({ trialId, items: [] });
    setTraceTrialId(trialId);
    setSubTab('live_trace');
  };

  const handleSubmitObservation = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!activeDetailTrial) return;
    setSubmittingObs(true);
    setObsError(null);
    try {
      const created = await createTrialObservation(activeDetailTrial.id, {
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

  const toggleExpandEvent = (key: string) => {
    setExpandedKeys((prev) => ({ ...prev, [key]: !prev[key] }));
  };

  return (
    <div className="space-y-4">
      {/* Compact Model Concurrency Pool Status Strip (only shown when models have active/queued leases) */}
      {modelLeases.length > 0 && (
        <div className="surface-card rounded-xl px-4 py-2.5 flex flex-wrap items-center gap-2.5 text-[12px]">
          <span className="inline-flex items-center gap-1.5 font-semibold text-indigo-700 dark:text-indigo-300 shrink-0">
            <Cpu className="w-3.5 h-3.5" />
            {t.monitor.modelPoolTitle}:
          </span>
          {modelLeases.map((lease) => (
            <span
              key={lease.model_key}
              className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-indigo-200 dark:border-indigo-800 bg-indigo-50/60 dark:bg-indigo-950/40 font-mono text-[11.5px] tabular-nums"
            >
              <span className="w-1.5 h-1.5 rounded-full bg-indigo-600 animate-pulse shrink-0" />
              <span className="font-semibold text-[var(--pb-text)]">{lease.model_key}:</span>
              <span className="text-indigo-700 dark:text-indigo-300 font-semibold">
                {lease.busy} / {lease.limit > 0 ? lease.limit : t.monitor.unlimitedShort}{' '}
                {t.monitor.inFlightSuffix}
              </span>
              {lease.queued > 0 && (
                <span className="px-1.5 py-0.5 rounded bg-amber-100 dark:bg-amber-950/70 border border-amber-300 dark:border-amber-700 text-amber-800 dark:text-amber-300 font-semibold text-[10.5px]">
                  {t.monitor.queuedPrefix} {lease.queued}
                </span>
              )}
            </span>
          ))}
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
              onChange={(e) => {
                traceReqSeqRef.current += 1;
                setDrawerTrialId(null);
                setTraceTrialId(null);
                setFetchedTracesState({ trialId: null, items: [] });
                setConfirmDeleteJob(false);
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

            {!isJobActive && hasRetryableTrials && (
              <button
                type="button"
                disabled={retryingFailed}
                onClick={() => void handleRetryFailedClick()}
                className="inline-flex items-center gap-1.5 px-3 py-2 rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50 dark:bg-blue-950/50 hover:bg-blue-100 disabled:opacity-40 text-blue-700 dark:text-blue-300 text-[12.5px] font-semibold transition cursor-pointer"
              >
                <RotateCcw className={`w-3.5 h-3.5 ${retryingFailed ? 'animate-spin' : ''}`} />
                {retryingFailed ? t.monitor.retryingFailed : t.monitor.btnRetryFailed}
              </button>
            )}

            {isJobActive && (onPauseJob || onResumeJob) && (
              <button
                type="button"
                disabled={pausingJob}
                onClick={() => void handlePauseOrResumeJob()}
                className={`inline-flex items-center gap-1.5 px-3.5 py-2 rounded-lg border text-[12.5px] font-semibold transition cursor-pointer disabled:opacity-40 ${
                  isJobPaused
                    ? 'border-emerald-200 dark:border-emerald-800 bg-emerald-50 dark:bg-emerald-950/40 hover:bg-emerald-100 text-emerald-700 dark:text-emerald-300'
                    : 'border-violet-200 dark:border-violet-800 bg-violet-50 dark:bg-violet-950/40 hover:bg-violet-100 text-violet-700 dark:text-violet-300'
                }`}
              >
                {isJobPaused ? (
                  <Play className="w-3.5 h-3.5" />
                ) : (
                  <Pause className="w-3.5 h-3.5" />
                )}
                {isJobPaused ? t.monitor.resumeJob : t.monitor.pauseJob}
              </button>
            )}

            {isJobActive && (
              <button
                disabled={cancelling}
                onClick={() => void handleCancel()}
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
                  onClick={() => void handleConfirmDeleteJob()}
                  className="px-2 py-0.5 rounded bg-rose-600 hover:bg-rose-700 disabled:opacity-50 text-white font-semibold cursor-pointer"
                >
                  {deletingJob ? t.monitor.deletingJob : t.monitor.confirmYes}
                </button>
                <button
                  type="button"
                  disabled={deletingJob}
                  onClick={() => setConfirmDeleteJob(false)}
                  className="px-2 py-0.5 rounded border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[var(--pb-text-secondary)] font-semibold cursor-pointer"
                >
                  {t.monitor.confirmCancel}
                </button>
              </div>
            ) : (
              <button
                type="button"
                onClick={() => setConfirmDeleteJob(true)}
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
              {(
                [
                  'passed',
                  'pending_evaluation',
                  'running',
                  'paused',
                  'grading',
                  'pending',
                  'abandoned',
                  'failed',
                  'cancelled',
                ] as DisplayTrialStatus[]
              )
                .filter((st) => counts[st] > 0)
                .map((st) => (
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
            {(
              [
                'passed',
                'pending_evaluation',
                'running',
                'paused',
                'grading',
                'abandoned',
                'failed',
                'cancelled',
                'pending',
              ] as DisplayTrialStatus[]
            ).map((st) => {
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
            })}
          </div>
        </div>
      </div>

      {/* 2 Crisp Sub-Tabs: 试验列表 | 实时轨迹 */}
      <div className="surface-card rounded-xl p-2.5 flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            onClick={() => setSubTab('trials')}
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
              {trials.length}
            </span>
          </button>

          <button
            type="button"
            onClick={() => setSubTab('live_trace')}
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
        </div>

        {sseConnected && (
          <span className="inline-flex items-center gap-1.5 font-mono text-[11.5px] font-semibold px-2.5 py-1 rounded-md bg-blue-50 dark:bg-blue-950/60 border border-blue-200 dark:border-blue-800 text-blue-700 dark:text-blue-300">
            <span className="w-2 h-2 rounded-full bg-blue-600 animate-pulse" />
            {t.monitor.liveStreaming}
          </span>
        )}
      </div>

      {/* ================================================================= */}
      {/* TAB 1: FULL-WIDTH TRIALS TABLE                                    */}
      {/* ================================================================= */}
      {subTab === 'trials' && (
        <div className="space-y-4">
          <div className="surface-card rounded-xl overflow-hidden">
            <div className="p-4 border-b border-[var(--pb-border)] flex flex-wrap items-center justify-between gap-3 bg-[var(--pb-surface-2)]">
              <div className="relative flex-1 min-w-[220px] max-w-md">
                <Search className="w-4 h-4 text-[var(--pb-text-muted)] absolute left-3 top-1/2 -translate-y-1/2" />
                <input
                  value={searchText}
                  onChange={(e) => setSearchText(e.target.value)}
                  placeholder={t.monitor.searchPlaceholder}
                  className="w-full pl-9 pr-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[13px] focus:outline-none focus:border-blue-600"
                />
              </div>
              <div className="flex flex-wrap gap-1.5">
                {(
                  [
                    'all',
                    'running',
                    'paused',
                    'passed',
                    'pending_evaluation',
                    'failed',
                    'abandoned',
                    'pending',
                  ] as const
                ).map(
                  (st) => (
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
                  )
                )}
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
                  {filteredTrials.map((tr) => {
                    const disp = getTrialDisplayStatus(tr);
                    const cachePct =
                      tr.input_tokens > 0
                        ? Math.round((tr.cached_tokens / tr.input_tokens) * 100)
                        : 0;
                    const st = STATUS_STYLE[disp];
                    const maxTurns = tr.budget?.max_turns;
                    const isDrawerOpen = drawerTrial?.id === tr.id;
                    const isPulsing = disp === 'running' || disp === 'grading';

                    return (
                      <tr
                        key={tr.id}
                        onClick={() =>
                          setDrawerTrialId((prev) => (prev === tr.id ? null : tr.id))
                        }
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
                              openTrialLiveTrace(tr.id);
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
                              <span className="text-[var(--pb-text-muted)]">
                                {tr.axes.net_profile}
                              </span>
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
                            ) : disp === 'abandoned' ? (
                              <AlertTriangle className="w-3.5 h-3.5" />
                            ) : disp === 'failed' ? (
                              <XCircle className="w-3.5 h-3.5" />
                            ) : (
                              <Clock className="w-3.5 h-3.5" />
                            )}
                            {t.monitor.statuses[disp]}
                          </span>
                          {disp === 'paused' && typeof tr.extra?.swap_mode === 'string' && (
                            <div className="mt-1 text-[10.5px] font-mono text-violet-600 dark:text-violet-400">
                              {tr.extra.swap_mode === 'hot_freeze'
                                ? `${t.monitor.swapHotTag}${
                                    typeof tr.extra.frozen_memory_mb === 'number' &&
                                    tr.extra.frozen_memory_mb > 0
                                      ? ` · ${tr.extra.frozen_memory_mb}MB`
                                      : ''
                                  }`
                                : `${t.monitor.swapColdTag}${
                                    typeof tr.extra.pause_count === 'number' &&
                                    tr.extra.pause_count > 0
                                      ? ` #${tr.extra.pause_count}`
                                      : ''
                                  }`}
                            </div>
                          )}
                          {disp !== 'paused' &&
                            typeof tr.extra?.pause_count === 'number' &&
                            tr.extra.pause_count > 0 && (
                              <div className="mt-1 text-[10.5px] font-mono text-slate-500 dark:text-slate-400">
                                {t.monitor.rotatedTag} ×{tr.extra.pause_count}
                              </div>
                            )}
                          {typeof tr.extra?.auto_retry_count === 'number' &&
                            tr.extra.auto_retry_count > 0 && (
                              <div className="mt-0.5 text-[10.5px] font-mono text-amber-600 dark:text-amber-400">
                                {t.monitor.autoRetryTag} #{tr.extra.auto_retry_count}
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
                          {formatNativeCost(
                            tr.cost_native ?? tr.cost_usd,
                            tr.currency ?? jobCurrency
                          )}
                        </td>
                        <td className="py-3 px-3.5 text-right font-mono tabular-nums text-[12.5px] text-[var(--pb-text-secondary)] whitespace-nowrap">
                          {formatWallClock(getLiveDurationMs(tr))}
                        </td>
                        <td className="py-3 px-3.5 text-right whitespace-nowrap">
                          <div className="inline-flex items-center gap-1.5">
                            {((disp === 'running' || disp === 'pending') && onPauseTrial) && (
                              <button
                                type="button"
                                disabled={pausingTrialId === tr.id}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  void handlePauseOrResumeTrial(tr.id, false);
                                }}
                                className="inline-flex items-center gap-1 px-2 py-1.5 rounded-md border border-violet-300 dark:border-violet-800 bg-violet-50/70 dark:bg-violet-950/40 hover:bg-violet-100 disabled:opacity-50 text-violet-700 dark:text-violet-300 text-[11.5px] font-semibold cursor-pointer"
                              >
                                <Pause className="w-3 h-3" />
                                {t.monitor.btnPauseTrial}
                              </button>
                            )}
                            {disp === 'paused' && !isJobPaused && onResumeTrial && (
                              <button
                                type="button"
                                disabled={pausingTrialId === tr.id}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  void handlePauseOrResumeTrial(tr.id, true);
                                }}
                                className="inline-flex items-center gap-1 px-2 py-1.5 rounded-md border border-emerald-300 dark:border-emerald-800 bg-emerald-50/70 dark:bg-emerald-950/40 hover:bg-emerald-100 disabled:opacity-50 text-emerald-700 dark:text-emerald-300 text-[11.5px] font-semibold cursor-pointer"
                              >
                                <Play className="w-3 h-3" />
                                {t.monitor.btnResumeTrial}
                              </button>
                            )}
                            {(disp === 'running' || disp === 'pending' || disp === 'paused' || disp === 'grading') && (
                              <button
                                type="button"
                                disabled={stoppingTrialId === tr.id}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  void handleStopTrial(tr.id);
                                }}
                                className="inline-flex items-center gap-1 px-2 py-1.5 rounded-md border border-rose-300 dark:border-rose-800 bg-rose-50/70 dark:bg-rose-950/40 hover:bg-rose-100 disabled:opacity-50 text-rose-700 dark:text-rose-300 text-[11.5px] font-semibold cursor-pointer"
                              >
                                <StopCircle className="w-3 h-3" />
                                {t.monitor.btnStopTrial}
                              </button>
                            )}
                            <button
                              type="button"
                              onClick={(e) => {
                                e.stopPropagation();
                                openTrialLiveTrace(tr.id);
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
                                setDrawerTrialId((prev) => (prev === tr.id ? null : tr.id));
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

          {/* Fixed Right-Side Slide-Over Drawer for Deliverables & Human Observation */}
          {drawerTrial && (
            <div
              className="fixed inset-0 z-50 flex justify-end bg-slate-900/35 backdrop-blur-[1px]"
              onClick={() => setDrawerTrialId(null)}
            >
              <div
                onClick={(e) => e.stopPropagation()}
                className="w-full max-w-3xl h-full overflow-y-auto bg-[var(--pb-surface)] border-l border-[var(--pb-border)] shadow-2xl p-6"
              >
                <TrialDeliverablesPanel
                  trial={drawerTrial}
                  deliverables={deliverables}
                  observations={observations}
                  loading={loadingDetail}
                  humanScore={humanScore}
                  humanPassed={humanPassed}
                  humanRationale={humanRationale}
                  submittingObs={submittingObs}
                  obsError={obsError}
                  onChangeScore={setHumanScore}
                  onChangePassed={setHumanPassed}
                  onChangeRationale={setHumanRationale}
                  onSubmit={handleSubmitObservation}
                  onJumpAnalytics={() => {
                    const tid = drawerTrial.id;
                    setDrawerTrialId(null);
                    onInspectTrial(job.id, tid);
                  }}
                  onClose={() => setDrawerTrialId(null)}
                  frameless
                />
              </div>
            </div>
          )}
        </div>
      )}

      {/* ================================================================= */}
      {/* TAB 2: PER-TRIAL LIVE TRACE                                       */}
      {/* ================================================================= */}
      {subTab === 'live_trace' && (
        <div className="space-y-4">
          {!traceTrial ? (
            <div className="surface-card rounded-xl p-10 text-center text-[13.5px] text-[var(--pb-text-muted)]">
              {t.common.empty}
            </div>
          ) : (
            <>
              {/* Top Trial Selector + Live Status Pill + Jump to Results */}
              <div className="surface-card rounded-xl p-4 flex flex-wrap items-center justify-between gap-3">
                <div className="flex flex-wrap items-center gap-2.5 min-w-0 flex-1">
                  <span className="text-[12.5px] font-semibold text-[var(--pb-text-muted)] shrink-0">
                    {t.monitor.selectTrialLabel}:
                  </span>
                  <select
                    value={traceTrial.id}
                    onChange={(e) => {
                      const nextId = e.target.value;
                      traceReqSeqRef.current += 1;
                      setFetchedTracesState({ trialId: nextId, items: [] });
                      setTraceTrialId(nextId);
                    }}
                    className="px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px] font-semibold cursor-pointer max-w-full sm:max-w-[540px]"
                  >
                    {trials.map((tr) => (
                      <option key={tr.id} value={tr.id}>
                        {formatTrialOptionLabel(tr, trials, jobCurrency, locale)}
                      </option>
                    ))}
                  </select>

                  {isTraceTrialActive ? (
                    <span className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-blue-200 dark:border-blue-800 bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 text-[11.5px] font-semibold">
                      <span className="w-2 h-2 rounded-full bg-blue-600 animate-pulse" />
                      {t.monitor.liveStreaming}
                    </span>
                  ) : (
                    <span
                      className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border text-[11.5px] font-semibold ${
                        STATUS_STYLE[getTrialDisplayStatus(traceTrial)].badge
                      }`}
                    >
                      {t.monitor.statuses[getTrialDisplayStatus(traceTrial)]}
                    </span>
                  )}
                </div>

                <div className="flex items-center gap-2 shrink-0">
                  <button
                    type="button"
                    onClick={() => void loadTraces(traceTrial.id, true)}
                    className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[12px] font-semibold cursor-pointer"
                  >
                    <RefreshCw className={`w-3.5 h-3.5 ${loadingTraces ? 'animate-spin' : ''}`} />
                    {t.common.refresh}
                  </button>
                  {onOpenInPrismTraj && (
                    <button
                      type="button"
                      disabled={openingPrismTraj}
                      onClick={() =>
                        onOpenInPrismTraj(job.id, {
                          trial_id: traceTrial.id,
                          tab: 'trace',
                        })
                      }
                      className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-indigo-200 dark:border-indigo-800 bg-indigo-50/80 dark:bg-indigo-950/50 hover:bg-indigo-100 disabled:opacity-50 text-indigo-700 dark:text-indigo-300 text-[12px] font-semibold cursor-pointer"
                    >
                      <ExternalLink className="w-3.5 h-3.5" />
                      {t.prismTraj.btnAuditTrial}
                    </button>
                  )}
                  <button
                    type="button"
                    onClick={() => onInspectTrial(job.id, traceTrial.id)}
                    className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg bg-blue-600 hover:bg-blue-700 text-white text-[12px] font-semibold cursor-pointer"
                  >
                    {t.monitor.btnJumpAnalytics}
                    <ExternalLink className="w-3.5 h-3.5" />
                  </button>
                </div>
              </div>

              {/* Single-Trial Real-Time KPI Mini-Strip */}
              <div className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-6 gap-3 text-[12.5px] tabular-nums">
                <div className="surface-card rounded-xl p-3">
                  <div className="text-[11px] text-[var(--pb-text-muted)]">
                    {t.monitor.colStatus}
                  </div>
                  <div className="font-bold mt-1 flex items-center gap-1.5">
                    {isTraceTrialActive && (
                      <Activity className="w-3.5 h-3.5 text-blue-600 animate-pulse" />
                    )}
                    <span>{t.monitor.statuses[getTrialDisplayStatus(traceTrial)]}</span>
                  </div>
                </div>
                <div className="surface-card rounded-xl p-3">
                  <div className="text-[11px] text-[var(--pb-text-muted)]">
                    {t.monitor.colTurns}
                  </div>
                  <div className="font-mono font-bold mt-1">
                    {traceTrial.budget?.max_turns && traceTrial.budget.max_turns > 0
                      ? `${traceTrial.turns} / ${traceTrial.budget.max_turns}`
                      : traceTrial.turns}
                  </div>
                </div>
                <div className="surface-card rounded-xl p-3">
                  <div className="text-[11px] text-[var(--pb-text-muted)]">
                    {t.monitor.colTokens}
                  </div>
                  <div className="font-mono font-bold mt-1">
                    {formatCompactTokens(traceTrial.input_tokens + traceTrial.output_tokens)}{' '}
                    <span className="text-[11px] text-[var(--pb-text-muted)] font-normal">
                      ({t.monitor.tokenInput} {formatCompactTokens(traceTrial.input_tokens)} ·{' '}
                      {t.monitor.tokenOutput} {formatCompactTokens(traceTrial.output_tokens)} ·{' '}
                      <span className="text-emerald-700 dark:text-emerald-400">
                        {t.monitor.tokenCached} {formatCompactTokens(traceTrial.cached_tokens)}
                        {traceTrial.input_tokens > 0
                          ? ` ${Math.round((traceTrial.cached_tokens / traceTrial.input_tokens) * 100)}%`
                          : ''}
                      </span>
                      )
                    </span>
                  </div>
                </div>
                <div className="surface-card rounded-xl p-3">
                  <div className="text-[11px] text-[var(--pb-text-muted)]">
                    {t.monitor.colCost}
                  </div>
                  <div className="font-mono font-bold mt-1 text-blue-700 dark:text-blue-400">
                    {formatNativeCost(
                      traceTrial.cost_native ?? traceTrial.cost_usd,
                      traceTrial.currency ?? jobCurrency
                    )}
                  </div>
                </div>
                <div className="surface-card rounded-xl p-3">
                  <div className="text-[11px] text-[var(--pb-text-muted)]">
                    {t.monitor.colDuration}
                  </div>
                  <div className="font-mono font-bold mt-1">
                    {formatWallClock(getLiveDurationMs(traceTrial))}
                  </div>
                </div>
                <div className="surface-card rounded-xl p-3">
                  <div className="text-[11px] text-[var(--pb-text-muted)]">
                    {t.analytics.metricNetTools}
                  </div>
                  <div className="font-mono font-bold mt-1">
                    {traceTrial.tool_calls || 0} tools · {traceTrial.net_requests || 0} net
                  </div>
                </div>
              </div>

              {/* Error Banner if Failed */}
              {traceTrial.error && (
                <div className="rounded-xl border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/40 p-3.5 flex items-start gap-2.5 text-[12.5px] text-rose-800 dark:text-rose-200">
                  <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5 text-rose-600" />
                  <div className="min-w-0 space-y-0.5">
                    <div className="font-bold">{t.monitor.errorBannerTitle}</div>
                    <pre className="font-mono text-[12px] whitespace-pre-wrap break-words">
                      {traceTrial.error}
                    </pre>
                  </div>
                </div>
              )}

              {/* Chronological Per-Trial Live Trace Timeline */}
              <div className="surface-card rounded-xl overflow-hidden">
                <div className="px-4 py-3 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex flex-wrap items-center justify-between gap-3">
                  {/* Stream Filter Chips */}
                  <div className="flex flex-wrap items-center gap-1.5">
                    {(
                      [
                        { id: 'all' as const, label: t.monitor.streamAll, count: streamCounts.all },
                        { id: 'llm' as const, label: t.monitor.streamLlm, count: streamCounts.llm },
                        {
                          id: 'tool' as const,
                          label: t.monitor.streamTool,
                          count: streamCounts.tool,
                        },
                        { id: 'net' as const, label: t.monitor.streamNet, count: streamCounts.net },
                      ]
                    ).map((chip) => (
                      <button
                        key={chip.id}
                        type="button"
                        onClick={() => setStreamFilter(chip.id)}
                        className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md text-[12px] font-semibold transition cursor-pointer ${
                          streamFilter === chip.id
                            ? 'bg-blue-600 text-white'
                            : 'bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[var(--pb-text-secondary)] hover:border-blue-400'
                        }`}
                      >
                        <span>{chip.label}</span>
                        <span
                          className={`font-mono text-[11px] tabular-nums ${
                            streamFilter === chip.id ? 'opacity-90' : 'text-[var(--pb-text-muted)]'
                          }`}
                        >
                          {chip.count}
                        </span>
                      </button>
                    ))}
                  </div>

                  {/* Order & Auto-scroll Controls */}
                  <div className="flex flex-wrap items-center gap-2 text-[12px]">
                    <button
                      type="button"
                      onClick={() => setNewestFirst((v) => !v)}
                      className="px-2.5 py-1 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 font-medium text-[var(--pb-text-secondary)] cursor-pointer"
                    >
                      {newestFirst ? t.monitor.newestFirst : t.monitor.oldestFirst}
                    </button>
                    <label className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface)] text-[var(--pb-text-secondary)] cursor-pointer select-none">
                      <input
                        type="checkbox"
                        checked={autoScroll}
                        onChange={(e) => setAutoScroll(e.target.checked)}
                        className="rounded border-blue-400 text-blue-600 focus:ring-blue-500"
                      />
                      <span>{t.monitor.autoScroll}</span>
                    </label>
                  </div>
                </div>

                {/* Trace Event List */}
                <div
                  ref={traceScrollRef}
                  className="max-h-[560px] overflow-y-auto p-3 space-y-2 bg-[var(--pb-surface)]"
                >
                  {loadingTraces && mergedTraces.length === 0 ? (
                    <div className="p-8 text-center text-[13px] text-[var(--pb-text-muted)]">
                      {t.analytics.loadingTraces}
                    </div>
                  ) : visibleTraces.length === 0 ? (
                    <div className="p-8 text-center text-[13px] text-[var(--pb-text-muted)]">
                      {mergedTraces.length === 0
                        ? t.monitor.waitingTrace
                        : t.monitor.noTraceForFilter}
                    </div>
                  ) : (
                    visibleTraces.map((ev) => {
                      const key = `${traceTrial.id}:${ev.stream}:${ev.seq}`;
                      const expanded = Boolean(expandedKeys[key]);
                      return (
                        <LiveTraceEventCard
                          key={key}
                          ev={ev}
                          fallbackCurrency={traceTrial.currency ?? jobCurrency}
                          expanded={expanded}
                          onToggle={() => toggleExpandEvent(key)}
                        />
                      );
                    })
                  )}
                </div>
              </div>

              {/* Deliverables & Human Observation Section (when trial has deliverables/observations or completed) */}
              {(deliverables.length > 0 || observations.length > 0 || !isTraceTrialActive) && (
                <TrialDeliverablesPanel
                  trial={traceTrial}
                  deliverables={deliverables}
                  observations={observations}
                  loading={loadingDetail}
                  humanScore={humanScore}
                  humanPassed={humanPassed}
                  humanRationale={humanRationale}
                  submittingObs={submittingObs}
                  obsError={obsError}
                  onChangeScore={setHumanScore}
                  onChangePassed={setHumanPassed}
                  onChangeRationale={setHumanRationale}
                  onSubmit={handleSubmitObservation}
                  onJumpAnalytics={() => onInspectTrial(job.id, traceTrial.id)}
                />
              )}
            </>
          )}
        </div>
      )}
    </div>
  );
};

// =========================================================================
// Expandable Per-Trial Trace Event Card
// =========================================================================

function formatLocalTimeLabel(ts?: string): { short: string; full: string } {
  if (!ts) return { short: '', full: '' };
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) {
    return { short: ts.slice(11, 19), full: ts };
  }
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  const ss = String(d.getSeconds()).padStart(2, '0');
  return { short: `${hh}:${mm}:${ss}`, full: d.toLocaleString() };
}

function extractInlineLlmSummary(ev: TraceEvent): string {
  const rp = ev.response_preview as Record<string, unknown> | string | undefined;
  if (typeof rp === 'string' && rp.trim()) {
    return rp.trim().replace(/\s+/g, ' ').slice(0, 96);
  }
  if (rp && typeof rp === 'object') {
    const text =
      (typeof rp.text === 'string' && rp.text.trim()) ||
      (typeof rp.thinking === 'string' && rp.thinking.trim()) ||
      '';
    if (text) return text.replace(/\s+/g, ' ').slice(0, 96);
  }
  const reqp = ev.request_preview as Record<string, unknown> | string | undefined;
  if (reqp && typeof reqp === 'object' && typeof reqp.last_user_preview === 'string') {
    const u = reqp.last_user_preview.trim();
    if (u) return u.replace(/\s+/g, ' ').slice(0, 96);
  }
  return '';
}

const LiveTraceEventCard: React.FC<{
  ev: TraceEvent;
  fallbackCurrency: string;
  expanded: boolean;
  onToggle: () => void;
}> = ({ ev, fallbackCurrency, expanded, onToggle }) => {
  const { t } = useI18n();
  const { short: timeLabel, full: fullTimeLabel } = formatLocalTimeLabel(ev.ts);
  const inlineSummary = ev.stream === 'llm' ? extractInlineLlmSummary(ev) : '';

  const badgeStyle =
    ev.stream === 'llm'
      ? 'bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border-indigo-200 dark:border-indigo-800'
      : ev.stream === 'tool'
        ? 'bg-violet-50 dark:bg-violet-950/60 text-violet-700 dark:text-violet-300 border-violet-200 dark:border-violet-800'
        : 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800';

  const stdoutText = ev.stdout_preview || ev.stdout || '';
  const stderrText = ev.stderr_preview || ev.stderr || '';

  const hasDetails = Boolean(
    ev.request_preview ||
      ev.response_preview ||
      stdoutText ||
      stderrText ||
      ev.url ||
      ev.reason ||
      ev.detail ||
      ev.error ||
      (ev.tool_calls && ev.tool_calls.length > 0)
  );

  return (
    <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] overflow-hidden">
      <button
        type="button"
        onClick={onToggle}
        className="w-full px-3.5 py-2.5 text-left flex flex-wrap items-center justify-between gap-2 hover:bg-[var(--pb-surface)] transition cursor-pointer"
      >
        <div className="flex flex-wrap items-center gap-2 min-w-0 flex-1 font-mono text-[12px]">
          {hasDetails ? (
            expanded ? (
              <ChevronDown className="w-3.5 h-3.5 text-[var(--pb-text-muted)] shrink-0" />
            ) : (
              <ChevronRight className="w-3.5 h-3.5 text-[var(--pb-text-muted)] shrink-0" />
            )
          ) : (
            <span className="w-3.5 h-3.5 shrink-0" />
          )}

          <span
            className={`inline-flex items-center gap-1 px-1.5 py-0.5 rounded border text-[10.5px] font-bold uppercase shrink-0 ${badgeStyle}`}
          >
            {ev.stream === 'llm' && <Cpu className="w-3 h-3" />}
            {ev.stream === 'tool' && <Terminal className="w-3 h-3" />}
            {ev.stream === 'net' && <Globe className="w-3 h-3" />}
            {ev.stream} #{ev.seq}
          </span>

          {ev.stream === 'llm' && (
            <>
              {ev.turn !== undefined && (
                <span className="px-1.5 py-0.5 rounded bg-slate-200/70 dark:bg-slate-700 text-[11px] font-semibold">
                  T{ev.turn}
                </span>
              )}
              <span className="font-semibold text-[var(--pb-text)] truncate">
                {ev.upstream_model || ev.model || 'llm'}
              </span>
              {ev.ttft_ms ? (
                <span className="text-[11px] text-[var(--pb-text-muted)]">
                  TTFT {ev.ttft_ms}ms
                </span>
              ) : null}
              <span className="text-[11px] text-[var(--pb-text-secondary)]">
                in:{ev.input_tokens ?? 0} / out:{ev.output_tokens ?? 0}
                {(ev.cached_tokens ?? 0) > 0 ? ` (cache:${ev.cached_tokens})` : ''}
              </span>
              {(ev.cost_native !== undefined || ev.cost_usd !== undefined) && (
                <span className="text-[11px] font-semibold text-blue-700 dark:text-blue-400">
                  {formatNativeCost(ev.cost_native ?? ev.cost_usd, ev.currency ?? fallbackCurrency)}
                </span>
              )}
              {ev.stop_reason && (
                <span className="px-1.5 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[10.5px] text-[var(--pb-text-muted)]">
                  {ev.stop_reason}
                </span>
              )}
              {(ev.tool_calls ?? []).length > 0 && (
                <span className="px-1.5 py-0.5 rounded bg-violet-50 dark:bg-violet-950/50 border border-violet-200 dark:border-violet-800 text-violet-700 dark:text-violet-300 text-[10.5px]">
                  {ev.tool_calls!.map((tc) => tc.name).join(', ')}
                </span>
              )}
              {inlineSummary && (
                <span className="text-[11px] text-[var(--pb-text-muted)] truncate max-w-[340px] font-sans">
                  {inlineSummary}
                </span>
              )}
            </>
          )}

          {ev.stream === 'tool' && (
            <>
              {ev.pod && (
                <span className="text-[11px] text-violet-700 dark:text-violet-300 font-semibold">
                  {ev.pod}
                </span>
              )}
              <span className="font-semibold text-[var(--pb-text)] truncate">
                $ {ev.cmd} {(ev.args ?? []).join(' ')}
              </span>
              {ev.exit_code !== undefined && (
                <span
                  className={`px-1.5 py-0.5 rounded text-[10.5px] font-bold ${
                    ev.exit_code === 0
                      ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300'
                      : 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300'
                  }`}
                >
                  exit {ev.exit_code}
                </span>
              )}
              {(ev.cold_start_ms ?? 0) > 0 && (
                <span className="inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 text-[10.5px]">
                  <Zap className="w-3 h-3" />+{ev.cold_start_ms}ms
                </span>
              )}
            </>
          )}

          {ev.stream === 'net' && (
            <>
              <span className="font-semibold text-[var(--pb-text)] break-all">
                {ev.method || 'GET'} {ev.url || ev.domain || ''}
              </span>
              {ev.status_code !== undefined && (
                <span className="text-[11px] text-[var(--pb-text-muted)]">
                  HTTP {ev.status_code}
                </span>
              )}
              {ev.action && (
                <span className="px-1.5 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[10.5px] font-semibold">
                  {(t.analytics.netActions as Record<string, string>)[ev.action] ?? ev.action}
                </span>
              )}
            </>
          )}
        </div>

        <div className="flex items-center gap-2.5 font-mono text-[11.5px] text-[var(--pb-text-muted)] tabular-nums shrink-0">
          {ev.duration_ms !== undefined && <span>{ev.duration_ms}ms</span>}
          {timeLabel && <span title={fullTimeLabel}>{timeLabel}</span>}
        </div>
      </button>

      {expanded && hasDetails && (
        <div className="px-4 py-3 border-t border-[var(--pb-border)] bg-[var(--pb-surface)] space-y-2.5 text-[12px]">
          {ev.stream === 'llm' && (
            <>
              {(ev.prompt_mutations ?? []).length > 0 && (
                <div className="font-mono text-[11.5px] text-amber-800 dark:text-amber-300">
                  {t.analytics.gatewayMutationTitle}: {ev.prompt_mutations!.join(', ')}
                </div>
              )}
              {ev.request_preview && (
                <div className="space-y-1">
                  <div className="text-[11px] font-semibold text-[var(--pb-text-muted)]">
                    {t.analytics.requestPreviewTitle}
                  </div>
                  <pre className="p-2.5 rounded-md bg-[var(--pb-surface-2)] border border-[var(--pb-border)] font-mono text-[11.5px] whitespace-pre-wrap break-words max-h-48 overflow-auto">
                    {formatTracePreviewText(ev.request_preview)}
                  </pre>
                </div>
              )}
              {ev.response_preview && (
                <div className="space-y-1">
                  <div className="text-[11px] font-semibold text-[var(--pb-text-muted)]">
                    {t.analytics.responsePreviewTitle}
                  </div>
                  <pre className="p-2.5 rounded-md bg-[var(--pb-surface-2)] border border-[var(--pb-border)] font-mono text-[11.5px] whitespace-pre-wrap break-words max-h-60 overflow-auto">
                    {formatTracePreviewText(ev.response_preview)}
                  </pre>
                </div>
              )}
            </>
          )}

          {ev.stream === 'tool' && (
            <>
              {stdoutText && (
                <div className="space-y-1">
                  <div className="text-[11px] font-semibold text-[var(--pb-text-muted)]">stdout</div>
                  <pre className="p-2.5 rounded-md bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] font-mono text-[11.5px] whitespace-pre-wrap break-words max-h-56 overflow-auto">
                    {stdoutText}
                  </pre>
                </div>
              )}
              {stderrText && (
                <div className="space-y-1">
                  <div className="text-[11px] font-semibold text-rose-600 dark:text-rose-400">
                    stderr
                  </div>
                  <pre className="p-2.5 rounded-md bg-rose-50 dark:bg-rose-950/40 border border-rose-200 dark:border-rose-800 text-rose-800 dark:text-rose-200 font-mono text-[11.5px] whitespace-pre-wrap break-words max-h-48 overflow-auto">
                    {stderrText}
                  </pre>
                </div>
              )}
            </>
          )}

          {ev.stream === 'net' && (
            <div className="font-mono text-[11.5px] space-y-1 text-[var(--pb-text-secondary)]">
              {ev.url && <div className="break-all">URL: {ev.url}</div>}
              {ev.reason && <div>Reason: {ev.reason}</div>}
              {ev.detail && <div>Detail: {ev.detail}</div>}
            </div>
          )}

          {ev.error && (
            <div className="font-mono text-[11.5px] text-rose-700 dark:text-rose-300 break-words">
              Error: {ev.error}
            </div>
          )}
        </div>
      )}
    </div>
  );
};

// =========================================================================
// Shared Deliverables & Pointwise Human Observation Panel
// =========================================================================

const TrialDeliverablesPanel: React.FC<{
  trial: Trial;
  deliverables: Deliverable[];
  observations: Observation[];
  loading: boolean;
  humanScore: number;
  humanPassed: boolean;
  humanRationale: string;
  submittingObs: boolean;
  obsError: string | null;
  onChangeScore: (v: number) => void;
  onChangePassed: (v: boolean) => void;
  onChangeRationale: (v: string) => void;
  onSubmit: (e: React.FormEvent) => void;
  onJumpAnalytics: () => void;
  onClose?: () => void;
  frameless?: boolean;
}> = ({
  trial,
  deliverables,
  observations,
  loading,
  humanScore,
  humanPassed,
  humanRationale,
  submittingObs,
  obsError,
  onChangeScore,
  onChangePassed,
  onChangeRationale,
  onSubmit,
  onJumpAnalytics,
  onClose,
  frameless = false,
}) => {
  const { t } = useI18n();
  return (
    <div className={frameless ? 'space-y-5' : 'surface-card rounded-xl p-5 space-y-5'}>
      <div className="flex flex-wrap items-center justify-between gap-3 pb-3.5 border-b border-[var(--pb-border)]">
        <div className="flex flex-wrap items-center gap-2.5">
          <Package className="w-4 h-4 text-blue-600 dark:text-blue-400" />
          <span className="text-[14.5px] font-bold">
            {t.monitor.detailTitle} ·{' '}
            <code className="font-mono text-blue-700 dark:text-blue-400">{trial.id}</code>
          </span>
        </div>
        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={onJumpAnalytics}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 text-[12px] font-semibold cursor-pointer"
          >
            {t.monitor.btnOpenTraces}
            <ExternalLink className="w-3.5 h-3.5" />
          </button>
          {onClose && (
            <button
              type="button"
              onClick={onClose}
              className="p-1.5 rounded-md hover:bg-[var(--pb-surface-2)] text-[var(--pb-text-muted)] cursor-pointer"
            >
              <X className="w-4 h-4" />
            </button>
          )}
        </div>
      </div>

      {loading ? (
        <div className="p-6 text-center text-[13px] text-[var(--pb-text-muted)]">
          {t.common.loading}
        </div>
      ) : (
        <div className="space-y-5">
          <div className="space-y-2">
            <h4 className="text-[13px] font-bold text-[var(--pb-text)]">
              {t.monitor.deliverablesTitle} ({deliverables.length})
            </h4>
            <DeliverablePreview deliverables={deliverables} heightClass="h-[360px]" />
          </div>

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

          <form
            onSubmit={onSubmit}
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
                  onChange={(e) => onChangeScore(Number(e.target.value))}
                  className="w-24 px-2.5 py-1 rounded-md border border-[var(--pb-border-strong)] bg-white dark:bg-slate-900 font-mono text-[13px] tabular-nums"
                />
              </label>

              <label className="inline-flex items-center gap-2 text-[12.5px] font-medium cursor-pointer select-none">
                <input
                  type="checkbox"
                  checked={humanPassed}
                  onChange={(e) => onChangePassed(e.target.checked)}
                  className="rounded border-blue-400 text-blue-600 focus:ring-blue-500"
                />
                <span>{t.monitor.passedLabel}</span>
              </label>
            </div>

            <div className="flex flex-wrap items-center gap-2.5">
              <input
                value={humanRationale}
                onChange={(e) => onChangeRationale(e.target.value)}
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
  );
};
