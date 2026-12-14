import React, { useEffect, useMemo, useState } from 'react';
import type {
  AssetEnvelope,
  DisplayTrialStatus,
  Job,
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
import {
  formatShortTrialId,
  LiveActivityBar,
  type LiveActivityItem,
} from './monitor/LiveActivityBar';
import { buildPinnedModelLeases } from './monitor/modelLeasePool';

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
  modelAssets?: AssetEnvelope[];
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
  modelAssets = [],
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
  const [liveModelLeases, setLiveModelLeases] = useState<ModelLeaseStatus[]>([]);
  const [rememberedLeaseLimits, setRememberedLeaseLimits] = useState<Record<string, number>>({});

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
    if (!anyJobRunning) {
      setRememberedLeaseLimits({});
    }
  }, [anyJobRunning]);

  useEffect(() => {
    let cancelled = false;
    const pollLeases = async () => {
      try {
        const items = await getModelLeaseStatus();
        if (!cancelled) {
          setLiveModelLeases(items);
          if (items.length > 0) {
            setRememberedLeaseLimits((prev) => {
              let changed = false;
              const next = { ...prev };
              for (const it of items) {
                if (!it.model_key) continue;
                if (next[it.model_key] !== it.limit) {
                  next[it.model_key] = it.limit;
                  changed = true;
                }
              }
              return changed ? next : prev;
            });
          }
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

  const modelLeases = useMemo(
    () =>
      buildPinnedModelLeases({
        liveLeases: liveModelLeases,
        rememberedLimits: rememberedLeaseLimits,
        jobs,
        currentJob: job,
        trials,
        modelAssets,
        anyJobRunning,
      }),
    [liveModelLeases, rememberedLeaseLimits, jobs, job, trials, modelAssets, anyJobRunning]
  );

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

  const liveActivityItems = useMemo<LiveActivityItem[]>(() => {
    if (liveTraceEvents.length === 0) return [];
    const trialMap = new Map<string, Trial>();
    for (const tr of trials) {
      trialMap.set(tr.id, tr);
    }
    const items: LiveActivityItem[] = [];
    for (const ev of liveTraceEvents) {
      if (trialMap.size > 0 && !trialMap.has(ev.trial_id)) continue;
      const tr = trialMap.get(ev.trial_id);
      const taskId = tr?.axes?.benchmark;
      const shortTrialId = formatShortTrialId(ev.trial_id);
      const id = ev.attempt_id
        ? `${ev.attempt_id}:${ev.seq}`
        : `${ev.trial_id}:${ev.stream}:${ev.seq}`;
      if (ev.stream === 'milestone') {
        const info = formatMilestoneTraceEvent(ev, t.monitor.milestoneAchievedPrefix);
        items.push({
          id,
          ts: ev.ts,
          trial_id: ev.trial_id,
          shortTrialId,
          taskId,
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
          shortTrialId,
          taskId,
          stream: 'llm',
          summary: `${turnPrefix}${model}`,
          badge: t.monitor.streamLlm,
          tone: ev.error ? 'danger' : 'neutral',
        });
      } else if (ev.stream === 'tool') {
        const cmdText = `${ev.cmd ?? 'tool'} ${(ev.args ?? []).join(' ')}`.trim().slice(0, 96);
        items.push({
          id,
          ts: ev.ts,
          trial_id: ev.trial_id,
          shortTrialId,
          taskId,
          stream: 'tool',
          summary: `$ ${cmdText}`,
          badge: t.monitor.streamTool,
          tone: ev.exit_code && ev.exit_code !== 0 ? 'warn' : 'neutral',
        });
      } else if (ev.stream === 'net') {
        const target = (ev.domain || ev.url || 'egress').slice(0, 96);
        items.push({
          id,
          ts: ev.ts,
          trial_id: ev.trial_id,
          shortTrialId,
          taskId,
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
          shortTrialId,
          taskId,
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
          <LiveActivityBar
            items={liveActivityItems}
            isJobActive={isJobActive}
            onSelectTrial={openTrialLiveTrace}
            onOpenLiveTraceTab={() => setSubTab('live_trace')}
          />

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
