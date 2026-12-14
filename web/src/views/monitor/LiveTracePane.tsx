import React, { useEffect, useMemo, useState } from 'react';
import { ExternalLink, Flag, History, RefreshCw } from 'lucide-react';
import type { AssetEnvelope, Attempt, Job, TraceEvent, Trial } from '../../types/prism';
import {
  computeAttemptDurationMs,
  getAttemptDisplayStatus,
  getBenchmarkEvaluationSpec,
  getTrialAttempts,
  getTrialDisplayStatus,
  type OpenPrismTrajPayload,
} from '../../utils/apiClient';
import {
  buildTrialEvalTooltip,
  formatTrialOptionLabel,
  getTrialMilestones,
} from '../../utils/trialFormat';
import { useTrialTraces } from '../../hooks';
import { TraceStreamList } from '../../components/trace';
import { useI18n } from '../../i18n';
import { STATUS_STYLE } from './monitorStyles';
import { TrialSummaryCards } from './TrialSummaryCards';
import { TrialDeliverablesPanel } from './TrialDeliverablesPanel';
import { useMonitorTrialDetail } from './useMonitorTrialDetail';

export interface LiveTracePaneProps {
  job: Job;
  trials: Trial[];
  traceTrial: Trial | null;
  jobCurrency: string;
  nowMs: number;
  liveTraceEvents: TraceEvent[];
  benchmarkAssets?: AssetEnvelope[];
  openingPrismTraj?: boolean;
  onSelectTraceTrial: (trialId: string) => void;
  onInspectTrial: (jobId: string, trialId: string) => void;
  onRefreshJob?: () => void;
  onOpenInPrismTraj?: (jobId: string, opts?: OpenPrismTrajPayload) => void;
}

export const LiveTracePane: React.FC<LiveTracePaneProps> = ({
  job,
  trials,
  traceTrial,
  jobCurrency,
  nowMs,
  liveTraceEvents,
  benchmarkAssets = [],
  openingPrismTraj,
  onSelectTraceTrial,
  onInspectTrial,
  onRefreshJob,
  onOpenInPrismTraj,
}) => {
  const { t, locale } = useI18n();
  const [autoScroll, setAutoScroll] = useState(true);
  const [attempts, setAttempts] = useState<Attempt[]>([]);
  const [activeAttemptIdFromApi, setActiveAttemptIdFromApi] = useState<string>('');
  const [selectedAttemptId, setSelectedAttemptId] = useState<string | null>(null);

  const declaredAttemptCount = Math.max(
    traceTrial?.attempt_count ?? 0,
    traceTrial?.attempt_no ?? 1
  );

  useEffect(() => {
    setSelectedAttemptId(null);
    setAttempts([]);
    setActiveAttemptIdFromApi('');
  }, [traceTrial?.id]);

  useEffect(() => {
    if (!traceTrial || declaredAttemptCount <= 1) {
      setAttempts([]);
      setActiveAttemptIdFromApi('');
      return;
    }
    let cancelled = false;
    getTrialAttempts(traceTrial.id)
      .then((res) => {
        if (cancelled) return;
        const sorted = [...res.items].sort((a, b) => b.attempt_no - a.attempt_no);
        setAttempts(sorted);
        setActiveAttemptIdFromApi(res.active_attempt_id || '');
      })
      .catch(() => {
        if (!cancelled) {
          setAttempts([]);
        }
      });
    return () => {
      cancelled = true;
    };
  }, [
    traceTrial?.id,
    traceTrial?.active_attempt_id,
    traceTrial?.status,
    declaredAttemptCount,
  ]);

  const activeAttemptId = traceTrial?.active_attempt_id || activeAttemptIdFromApi || '';
  const effectiveAttemptId = selectedAttemptId ?? (activeAttemptId || null);
  const selectedAttempt = useMemo(
    () => (effectiveAttemptId ? attempts.find((a) => a.id === effectiveAttemptId) ?? null : null),
    [attempts, effectiveAttemptId]
  );
  const isViewingHistoricalAttempt = Boolean(
    selectedAttempt && activeAttemptId && selectedAttempt.id !== activeAttemptId
  );

  const displayTrial = useMemo<Trial | null>(() => {
    if (!traceTrial) return null;
    if (!isViewingHistoricalAttempt || !selectedAttempt) return traceTrial;
    return {
      ...traceTrial,
      status: selectedAttempt.state === 'starting' ? 'running' : selectedAttempt.state,
      active_attempt_id: selectedAttempt.id,
      attempt_no: selectedAttempt.attempt_no,
      turns: selectedAttempt.turns,
      input_tokens: selectedAttempt.input_tokens,
      output_tokens: selectedAttempt.output_tokens,
      cached_tokens: selectedAttempt.cached_tokens,
      cost_native: selectedAttempt.cost_native ?? selectedAttempt.cost_usd,
      currency: selectedAttempt.currency ?? traceTrial.currency,
      cost_usd: selectedAttempt.cost_usd,
      duration_ms: computeAttemptDurationMs(selectedAttempt, nowMs),
      avg_ttft_ms: selectedAttempt.avg_ttft_ms,
      tps: selectedAttempt.tps,
      tool_calls: selectedAttempt.tool_calls,
      net_requests: selectedAttempt.net_requests,
      reward: selectedAttempt.reward ?? null,
      live_milestones: selectedAttempt.live_milestones,
      error: selectedAttempt.error,
      started_at: selectedAttempt.started_at ?? null,
      finished_at: selectedAttempt.finished_at ?? null,
    };
  }, [traceTrial, isViewingHistoricalAttempt, selectedAttempt, nowMs]);

  const traceEvalSpec = useMemo(() => {
    const benchId = traceTrial?.axes?.benchmark;
    if (!benchId) return null;
    const asset = benchmarkAssets.find((a) => a.id === benchId);
    return getBenchmarkEvaluationSpec(asset);
  }, [traceTrial?.axes?.benchmark, benchmarkAssets]);
  const detail = useMonitorTrialDetail(displayTrial, {
    attemptId: isViewingHistoricalAttempt ? selectedAttempt?.id ?? null : null,
    evaluationSpec: traceEvalSpec,
    onObservationCreated: onRefreshJob,
  });

  const isTraceTrialActive =
    !isViewingHistoricalAttempt &&
    traceTrial != null &&
    (traceTrial.status === 'running' ||
      traceTrial.status === 'starting' ||
      traceTrial.status === 'grading' ||
      traceTrial.status === 'pending');

  const {
    filteredTraces,
    streamCounts,
    streamFilter,
    setStreamFilter,
    newestFirst,
    setNewestFirst,
    loading: loadingTraces,
    refresh,
  } = useTrialTraces({
    trialId: traceTrial?.id ?? null,
    attemptId: isViewingHistoricalAttempt ? selectedAttempt?.id ?? null : null,
    enabled: Boolean(traceTrial),
    expandRefs: true,
    liveEvents: isViewingHistoricalAttempt ? [] : liveTraceEvents,
    pollIntervalMs: isTraceTrialActive ? 2000 : 0,
  });

  if (!traceTrial || !displayTrial) {
    return (
      <div className="surface-card rounded-xl p-10 text-center text-[13.5px] text-[var(--pb-text-muted)]">
        {t.common.empty}
      </div>
    );
  }

  const totalAttempts = Math.max(declaredAttemptCount, attempts.length);
  const showAttemptSelector = totalAttempts > 1;
  const activeDisplayStatus = getTrialDisplayStatus(displayTrial);
  const displayMilestones = getTrialMilestones(displayTrial);
  const displayMilestonesAchieved = displayMilestones.filter((m) => m.achieved).length;
  const showLiveMilestoneBadge = !displayTrial.reward && displayMilestones.length > 0;

  return (
    <div className="space-y-4">
      {/* Top Trial Selector + Live Status Pill + Jump to Results */}
      <div className="surface-card rounded-xl p-4 flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2.5 min-w-0 flex-1">
          <span className="text-[12.5px] font-semibold text-[var(--pb-text-muted)] shrink-0">
            {t.monitor.selectTrialLabel}:
          </span>
          <select
            value={traceTrial.id}
            onChange={(e) => onSelectTraceTrial(e.target.value)}
            className="px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px] font-semibold cursor-pointer max-w-full sm:max-w-[540px]"
          >
            {trials.map((tr) => (
              <option key={tr.id} value={tr.id}>
                {formatTrialOptionLabel(tr, trials, jobCurrency, locale)}
              </option>
            ))}
          </select>

          {showAttemptSelector && (
            <div className="inline-flex items-center gap-1.5 px-2 py-1 rounded-lg border border-amber-200 dark:border-amber-800/80 bg-amber-50/70 dark:bg-amber-950/40 text-amber-800 dark:text-amber-200 text-[11.5px] font-semibold">
              <History className="w-3.5 h-3.5 shrink-0 text-amber-600 dark:text-amber-400" />
              {attempts.length > 1 ? (
                <select
                  aria-label={locale === 'zh' ? '历史尝试版本' : 'Attempt history'}
                  value={effectiveAttemptId ?? ''}
                  onChange={(e) => {
                    const next = e.target.value;
                    setSelectedAttemptId(next === activeAttemptId ? null : next);
                  }}
                  className="bg-transparent font-mono text-[11.5px] font-semibold text-amber-900 dark:text-amber-200 focus:outline-none cursor-pointer pr-1"
                >
                  {attempts.map((att) => {
                    const isActiveAtt = att.id === activeAttemptId;
                    const disp = getAttemptDisplayStatus(att);
                    const statusLabel = t.monitor.statuses[disp];
                    const activeSuffix = isActiveAtt
                      ? locale === 'zh'
                        ? ' · 当前'
                        : ' · active'
                      : '';
                    return (
                      <option key={att.id} value={att.id}>
                        {locale === 'zh'
                          ? `第 #${att.attempt_no}/${totalAttempts} 次 (${statusLabel}${activeSuffix})`
                          : `Attempt #${att.attempt_no} of ${totalAttempts} (${statusLabel}${activeSuffix})`}
                      </option>
                    );
                  })}
                </select>
              ) : (
                <span className="font-mono">
                  {locale === 'zh'
                    ? `第 #${traceTrial.attempt_no ?? totalAttempts}/${totalAttempts} 次`
                    : `Attempt #${traceTrial.attempt_no ?? totalAttempts} of ${totalAttempts}`}
                </span>
              )}
              {isViewingHistoricalAttempt && (
                <button
                  type="button"
                  onClick={() => setSelectedAttemptId(null)}
                  className="ml-0.5 px-1.5 py-0.5 rounded bg-amber-600 hover:bg-amber-700 text-white text-[10.5px] font-semibold cursor-pointer"
                >
                  {locale === 'zh' ? '返回最新' : 'Latest'}
                </button>
              )}
            </div>
          )}

          {isTraceTrialActive ? (
            <span className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-blue-200 dark:border-blue-800 bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 text-[11.5px] font-semibold">
              <span className="w-2 h-2 rounded-full bg-blue-600 animate-pulse" />
              {t.monitor.liveStreaming}
            </span>
          ) : (
            <span
              className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border text-[11.5px] font-semibold ${
                STATUS_STYLE[activeDisplayStatus].badge
              }`}
            >
              {t.monitor.statuses[activeDisplayStatus]}
            </span>
          )}

          {showLiveMilestoneBadge && (
            <span
              title={buildTrialEvalTooltip(displayTrial)}
              className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border font-mono text-[11.5px] font-semibold tabular-nums ${
                displayMilestonesAchieved > 0
                  ? 'border-emerald-200 dark:border-emerald-800 bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300'
                  : 'border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-900/60 text-slate-600 dark:text-slate-300'
              }`}
            >
              <Flag className="w-3.5 h-3.5 shrink-0" />
              <span>
                {displayMilestonesAchieved}/{displayMilestones.length}
              </span>
              {isTraceTrialActive && (
                <span className="text-[10px] font-bold uppercase opacity-80">
                  {t.monitor.liveMilestonesBadge}
                </span>
              )}
            </span>
          )}
        </div>

        <div className="flex items-center gap-2 shrink-0">
          <button
            type="button"
            onClick={() => void refresh()}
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

      {/* Single-Trial Real-Time KPI Mini-Strip & Error Banner */}
      <TrialSummaryCards
        trial={displayTrial}
        jobCurrency={jobCurrency}
        nowMs={nowMs}
        isActive={isTraceTrialActive}
      />

      {/* Shared Unified 3-Stream Trace Timeline */}
      <TraceStreamList
        traces={filteredTraces}
        totalCount={streamCounts.all}
        streamCounts={streamCounts}
        streamFilter={streamFilter}
        onChangeStreamFilter={setStreamFilter}
        loading={loadingTraces}
        fallbackCurrency={displayTrial.currency ?? jobCurrency}
        newestFirst={newestFirst}
        onToggleOrder={() => setNewestFirst((v) => !v)}
        autoScroll={autoScroll}
        onToggleAutoScroll={setAutoScroll}
        resetExpandKey={`${traceTrial.id}:${effectiveAttemptId ?? ''}`}
      />

      {/* Deliverables & Human Observation Section */}
      {(detail.deliverables.length > 0 ||
        detail.observations.length > 0 ||
        displayMilestones.length > 0 ||
        !isTraceTrialActive) && (
        <TrialDeliverablesPanel
          trial={displayTrial}
          deliverables={detail.deliverables}
          observations={detail.observations}
          loading={detail.loading}
          humanScoreText={detail.humanScoreText}
          humanVerdict={detail.humanVerdict}
          humanRationale={detail.humanRationale}
          selectedEvaluatorId={detail.selectedEvaluatorId}
          availableHumanEvaluators={detail.availableHumanEvaluators}
          activeDimensions={detail.activeDimensions}
          dimensionValues={detail.dimensionValues}
          submittingObs={detail.submittingObs}
          obsError={detail.obsError}
          onChangeScoreText={detail.setHumanScoreText}
          onChangeVerdict={detail.setHumanVerdict}
          onChangeRationale={detail.setHumanRationale}
          onChangeEvaluatorId={detail.setSelectedEvaluatorId}
          onChangeDimensionValue={detail.setDimensionValue}
          onSubmit={detail.handleSubmitObservation}
          onJumpAnalytics={() => onInspectTrial(job.id, traceTrial.id)}
        />
      )}
    </div>
  );
};
