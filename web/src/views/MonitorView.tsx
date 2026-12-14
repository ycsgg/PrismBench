import React, { useEffect, useMemo, useState } from 'react';
import { Cpu, Flag, Globe, Radio, Terminal } from 'lucide-react';
import type {
  AssetEnvelope,
  DisplayTrialStatus,
  Job,
  LiveTickerEvent,
  ModelLeaseStatus,
  TraceEvent,
  Trial,
} from '../types/prism';
import {
  getBenchmarkEvaluationSpec,
  getModelLeaseStatus,
  getTrialDisplayStatus,
  type OpenPrismTrajPayload,
} from '../utils/apiClient';
import { formatAxisLabel, formatMilestoneTraceEvent } from '../utils/trialFormat';
import { useI18n } from '../i18n';
import { JobHeaderBar, type MonitorSubTab } from './monitor/JobHeaderBar';
import { TrialsTable } from './monitor/TrialsTable';
import { LiveTracePane } from './monitor/LiveTracePane';
import { JobConfigPanel } from './monitor/JobConfigPanel';
import { TrialDeliverablesPanel } from './monitor/TrialDeliverablesPanel';
import { useMonitorTrialDetail } from './monitor/useMonitorTrialDetail';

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
  onUpdateJobConcurrency?: (jobId: string, concurrency: number) => Promise<void>;
  onCancelTrial: (jobId: string, trialId: string) => Promise<void>;
  onPauseTrial?: (jobId: string, trialId: string) => Promise<void>;
  onResumeTrial?: (jobId: string, trialId: string) => Promise<void>;
  onRetryTrial?: (jobId: string, trialId: string) => Promise<void>;
  onRetryFailed: (jobId: string) => Promise<void>;
  onResumeFailed?: (jobId: string) => Promise<void>;
  onDeleteJob: (jobId: string, force?: boolean) => Promise<void>;
  liveTraceEvents: TraceEvent[];
  benchmarkAssets?: AssetEnvelope[];
  onInspectTrial: (jobId: string, trialId: string) => void;
  onOpenInPrismTraj?: (jobId: string, opts?: OpenPrismTrajPayload) => void;
  openingPrismTraj?: boolean;
}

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
  onUpdateJobConcurrency,
  onCancelTrial,
  onPauseTrial,
  onResumeTrial,
  onRetryTrial,
  onRetryFailed,
  onResumeFailed,
  onDeleteJob,
  liveTraceEvents,
  benchmarkAssets = [],
  onInspectTrial,
  onOpenInPrismTraj,
  openingPrismTraj,
}) => {
  const { t } = useI18n();
  const [subTab, setSubTab] = useState<MonitorSubTab>('trials');
  const [searchText, setSearchText] = useState('');
  const [statusFilter, setStatusFilter] = useState<string>('all');
  const [cancelling, setCancelling] = useState(false);
  const [pausingJob, setPausingJob] = useState(false);
  const [retryingFailed, setRetryingFailed] = useState(false);
  const [resumingFailed, setResumingFailed] = useState(false);
  const [confirmDeleteJob, setConfirmDeleteJob] = useState(false);
  const [deletingJob, setDeletingJob] = useState(false);
  const [stoppingTrialId, setStoppingTrialId] = useState<string | null>(null);
  const [pausingTrialId, setPausingTrialId] = useState<string | null>(null);
  const [retryingTrialId, setRetryingTrialId] = useState<string | null>(null);

  const [drawerTrialId, setDrawerTrialId] = useState<string | null>(null);
  const [traceTrialId, setTraceTrialId] = useState<string | null>(null);
  const [nowMs, setNowMs] = useState<number>(() => Date.now());
  const [modelLeases, setModelLeases] = useState<ModelLeaseStatus[]>([]);

  useEffect(() => {
    setDrawerTrialId(null);
    setTraceTrialId(null);
    setConfirmDeleteJob(false);
    setStatusFilter('all');
    setSearchText('');
  }, [selectedJobId]);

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

  useEffect(() => {
    if (!drawerTrialId) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setDrawerTrialId(null);
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [drawerTrialId]);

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

  const drawerEvalSpec = useMemo(() => {
    const benchId = drawerTrial?.axes?.benchmark;
    if (!benchId) return null;
    const asset = benchmarkAssets.find((a) => a.id === benchId);
    return getBenchmarkEvaluationSpec(asset);
  }, [drawerTrial?.axes?.benchmark, benchmarkAssets]);

  const drawerDetail = useMonitorTrialDetail(subTab === 'trials' ? drawerTrial : null, {
    evaluationSpec: drawerEvalSpec,
    onObservationCreated: onRefreshJob,
  });

  useEffect(() => {
    if (!anyJobRunning) return;
    setNowMs(Date.now());
    const timer = window.setInterval(() => setNowMs(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [anyJobRunning]);

  const counts = useMemo(() => {
    const map: Record<DisplayTrialStatus, number> = {
      passed: 0,
      evaluated: 0,
      pending_evaluation: 0,
      running: 0,
      paused: 0,
      grading: 0,
      pending: 0,
      failed: 0,
      error: 0,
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

  const jobCurrency = job?.currency ?? trials.find((tr) => tr.currency)?.currency ?? 'USD';

  const filteredTrials = useMemo(() => {
    return trials.filter((tr) => {
      const disp = getTrialDisplayStatus(tr);
      if (statusFilter !== 'all' && disp !== statusFilter) return false;
      if (searchText.trim()) {
        const q = searchText.toLowerCase();
        const axesText = Object.entries(tr.axes ?? {})
          .map(([k, v]) => `${k} ${formatAxisLabel(k)}=${v} ${v}`)
          .join(' ');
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
        return d === 'error' || d === 'cancelled';
      }),
    [trials]
  );

  const liveTickerEvents = useMemo<LiveTickerEvent[]>(() => {
    if (liveTraceEvents.length === 0) return [];
    const trialIds = new Set(trials.map((tr) => tr.id));
    const items: LiveTickerEvent[] = [];
    for (const ev of liveTraceEvents) {
      if (trialIds.size > 0 && !trialIds.has(ev.trial_id)) continue;
      const id = ev.attempt_id
        ? `${ev.attempt_id}:${ev.seq}`
        : `${ev.trial_id}:${ev.stream}:${ev.seq}`;
      if (ev.stream === 'milestone') {
        const info = formatMilestoneTraceEvent(ev, t.monitor.milestoneAchievedPrefix);
        items.push({
          id,
          ts: ev.ts,
          trial_id: ev.trial_id,
          stream: 'milestone',
          summary: info.summary,
          badge: t.monitor.streamMilestone,
          tone: 'good',
        });
      } else if (ev.stream === 'llm') {
        const model = ev.upstream_model || ev.model || 'llm';
        const turnPrefix = ev.turn !== undefined ? `T${ev.turn} ` : '';
        items.push({
          id,
          ts: ev.ts,
          trial_id: ev.trial_id,
          stream: 'llm',
          summary: `${turnPrefix}${model}`,
          badge: t.monitor.streamLlm,
          tone: ev.error ? 'danger' : 'neutral',
        });
      } else if (ev.stream === 'tool') {
        const cmdText = `${ev.cmd ?? 'tool'} ${(ev.args ?? []).join(' ')}`.trim().slice(0, 64);
        items.push({
          id,
          ts: ev.ts,
          trial_id: ev.trial_id,
          stream: 'tool',
          summary: `$ ${cmdText}`,
          badge: t.monitor.streamTool,
          tone: ev.exit_code && ev.exit_code !== 0 ? 'warn' : 'neutral',
        });
      } else if (ev.stream === 'net') {
        const target = (ev.domain || ev.url || 'egress').slice(0, 64);
        items.push({
          id,
          ts: ev.ts,
          trial_id: ev.trial_id,
          stream: 'net',
          summary: `${ev.method || 'GET'} ${target}`,
          badge: t.monitor.streamNet,
          tone: ev.action === 'domain_blocked' ? 'danger' : 'neutral',
        });
      } else {
        items.push({
          id,
          ts: ev.ts,
          trial_id: ev.trial_id,
          stream: 'system',
          summary: ev.detail || ev.action || ev.stream,
          badge: ev.stream,
          tone: 'neutral',
        });
      }
    }
    return items;
  }, [
    liveTraceEvents,
    trials,
    t.monitor.milestoneAchievedPrefix,
    t.monitor.streamMilestone,
    t.monitor.streamLlm,
    t.monitor.streamTool,
    t.monitor.streamNet,
  ]);

  const recentMilestoneTickers = useMemo(
    () => liveTickerEvents.filter((ev) => ev.stream === 'milestone').slice(-4).reverse(),
    [liveTickerEvents]
  );

  const latestLiveTicker = useMemo(
    () => (liveTickerEvents.length > 0 ? liveTickerEvents[liveTickerEvents.length - 1] : null),
    [liveTickerEvents]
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

  const handleResumeFailedClick = async () => {
    if (!onResumeFailed) return;
    setResumingFailed(true);
    try {
      await onResumeFailed(job.id);
    } finally {
      setResumingFailed(false);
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

  const handleRetryTrialClick = async (trialId: string) => {
    if (!onRetryTrial) return;
    setRetryingTrialId(trialId);
    try {
      await onRetryTrial(job.id, trialId);
    } finally {
      setRetryingTrialId(null);
    }
  };

  const openTrialLiveTrace = (trialId: string) => {
    setTraceTrialId(trialId);
    setSubTab('live_trace');
  };

  return (
    <div className="space-y-4">
      <JobHeaderBar
        jobs={jobs}
        job={job}
        trialsCount={trials.length}
        counts={counts}
        tokenTotals={tokenTotals}
        totalCost={totalCost}
        jobCurrency={jobCurrency}
        modelLeases={modelLeases}
        loading={loading}
        sseConnected={sseConnected}
        subTab={subTab}
        isJobActive={isJobActive}
        isJobPaused={isJobPaused}
        hasRetryableTrials={hasRetryableTrials}
        hasResumableFailedTrials={(counts.error ?? 0) + (counts.cancelled ?? 0) > 0}
        cancelling={cancelling}
        pausingJob={pausingJob}
        retryingFailed={retryingFailed}
        resumingFailed={resumingFailed}
        confirmDeleteJob={confirmDeleteJob}
        deletingJob={deletingJob}
        openingPrismTraj={openingPrismTraj}
        onSelectJob={(jobId) => {
          setDrawerTrialId(null);
          setTraceTrialId(null);
          setConfirmDeleteJob(false);
          onSelectJob(jobId);
        }}
        onRefreshJob={onRefreshJob}
        onChangeSubTab={setSubTab}
        onOpenInPrismTraj={onOpenInPrismTraj}
        onPauseOrResumeJob={
          onPauseJob || onResumeJob ? () => void handlePauseOrResumeJob() : undefined
        }
        onUpdateJobConcurrency={
          onUpdateJobConcurrency
            ? (concurrency) => onUpdateJobConcurrency(job.id, concurrency)
            : undefined
        }
        onCancelJob={() => void handleCancel()}
        onRetryFailed={() => void handleRetryFailedClick()}
        onResumeFailed={onResumeFailed ? () => void handleResumeFailedClick() : undefined}
        onRequestDeleteJob={() => setConfirmDeleteJob(true)}
        onConfirmDeleteJob={() => void handleConfirmDeleteJob()}
        onCancelDeleteJob={() => setConfirmDeleteJob(false)}
      />

      {subTab === 'trials' && (
        <div className="space-y-4">
          {(recentMilestoneTickers.length > 0 || (isJobActive && latestLiveTicker)) && (
            <div className="surface-card rounded-xl px-3.5 py-2.5 flex flex-wrap items-center gap-2 text-[12px]">
              <span className="inline-flex items-center gap-1.5 font-semibold text-[var(--pb-text-muted)] shrink-0">
                <Radio className="w-3.5 h-3.5 text-emerald-600 dark:text-emerald-400" />
                <span>{t.monitor.liveTickerTitle}</span>
              </span>
              {recentMilestoneTickers.map((ev) => (
                <button
                  key={ev.id}
                  type="button"
                  onClick={() => openTrialLiveTrace(ev.trial_id)}
                  className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-emerald-200 dark:border-emerald-800 bg-emerald-50/85 dark:bg-emerald-950/50 hover:bg-emerald-100 dark:hover:bg-emerald-950/80 text-emerald-800 dark:text-emerald-200 transition cursor-pointer max-w-full"
                >
                  <span className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-emerald-600 text-white font-mono text-[10px] font-bold uppercase shrink-0">
                    <Flag className="w-2.5 h-2.5" />
                    {ev.badge}
                  </span>
                  <span className="font-mono text-[11px] font-semibold text-emerald-700 dark:text-emerald-300 shrink-0">
                    {ev.trial_id}
                  </span>
                  <span className="truncate font-medium">{ev.summary}</span>
                </button>
              ))}
              {isJobActive && latestLiveTicker && latestLiveTicker.stream !== 'milestone' && (
                <button
                  type="button"
                  onClick={() => openTrialLiveTrace(latestLiveTicker.trial_id)}
                  className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface-2)] hover:border-blue-400 text-[var(--pb-text-secondary)] transition cursor-pointer max-w-full ml-auto"
                >
                  <span
                    className={`inline-flex items-center gap-1 px-1.5 py-0.5 rounded font-mono text-[10px] font-bold uppercase shrink-0 border ${
                      latestLiveTicker.stream === 'llm'
                        ? 'bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border-indigo-200 dark:border-indigo-800'
                        : latestLiveTicker.stream === 'tool'
                          ? 'bg-violet-50 dark:bg-violet-950/60 text-violet-700 dark:text-violet-300 border-violet-200 dark:border-violet-800'
                          : latestLiveTicker.stream === 'net'
                            ? 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800'
                            : 'bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)] border-[var(--pb-border)]'
                    }`}
                  >
                    {latestLiveTicker.stream === 'llm' && <Cpu className="w-2.5 h-2.5" />}
                    {latestLiveTicker.stream === 'tool' && <Terminal className="w-2.5 h-2.5" />}
                    {latestLiveTicker.stream === 'net' && <Globe className="w-2.5 h-2.5" />}
                    {latestLiveTicker.badge}
                  </span>
                  <span className="font-mono text-[11px] font-semibold text-[var(--pb-text)] shrink-0">
                    {latestLiveTicker.trial_id}
                  </span>
                  <span className="font-mono text-[11.5px] truncate max-w-[260px]">
                    {latestLiveTicker.summary}
                  </span>
                </button>
              )}
            </div>
          )}

          <TrialsTable
            job={job}
            trials={filteredTrials}
            jobCurrency={jobCurrency}
            nowMs={nowMs}
            searchText={searchText}
            statusFilter={statusFilter}
            drawerTrialId={drawerTrial?.id ?? null}
            isJobPaused={isJobPaused}
            stoppingTrialId={stoppingTrialId}
            pausingTrialId={pausingTrialId}
            retryingTrialId={retryingTrialId}
            openingPrismTraj={openingPrismTraj}
            canPauseTrial={Boolean(onPauseTrial)}
            canResumeTrial={Boolean(onResumeTrial)}
            canRetryTrial={Boolean(onRetryTrial)}
            onChangeSearch={setSearchText}
            onChangeStatusFilter={setStatusFilter}
            onToggleDrawer={(tid) => setDrawerTrialId((prev) => (prev === tid ? null : tid))}
            onOpenLiveTrace={openTrialLiveTrace}
            onPauseOrResumeTrial={(tid, paused) => void handlePauseOrResumeTrial(tid, paused)}
            onStopTrial={(tid) => void handleStopTrial(tid)}
            onRetryTrial={(tid) => void handleRetryTrialClick(tid)}
            onInspectTrial={onInspectTrial}
            onOpenInPrismTraj={onOpenInPrismTraj}
          />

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
                  deliverables={drawerDetail.deliverables}
                  observations={drawerDetail.observations}
                  loading={drawerDetail.loading}
                  humanScoreText={drawerDetail.humanScoreText}
                  humanVerdict={drawerDetail.humanVerdict}
                  humanRationale={drawerDetail.humanRationale}
                  selectedEvaluatorId={drawerDetail.selectedEvaluatorId}
                  availableHumanEvaluators={drawerDetail.availableHumanEvaluators}
                  activeDimensions={drawerDetail.activeDimensions}
                  dimensionValues={drawerDetail.dimensionValues}
                  submittingObs={drawerDetail.submittingObs}
                  obsError={drawerDetail.obsError}
                  onChangeScoreText={drawerDetail.setHumanScoreText}
                  onChangeVerdict={drawerDetail.setHumanVerdict}
                  onChangeRationale={drawerDetail.setHumanRationale}
                  onChangeEvaluatorId={drawerDetail.setSelectedEvaluatorId}
                  onChangeDimensionValue={drawerDetail.setDimensionValue}
                  onSubmit={drawerDetail.handleSubmitObservation}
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

      {subTab === 'live_trace' && (
        <LiveTracePane
          job={job}
          trials={trials}
          traceTrial={traceTrial}
          jobCurrency={jobCurrency}
          nowMs={nowMs}
          liveTraceEvents={liveTraceEvents}
          benchmarkAssets={benchmarkAssets}
          openingPrismTraj={openingPrismTraj}
          onSelectTraceTrial={setTraceTrialId}
          onInspectTrial={onInspectTrial}
          onRefreshJob={onRefreshJob}
          onOpenInPrismTraj={onOpenInPrismTraj}
        />
      )}

      {subTab === 'config' && (
        <JobConfigPanel job={job} trials={trials} jobCurrency={jobCurrency} />
      )}
    </div>
  );
};
