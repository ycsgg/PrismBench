import React, { useMemo, useState } from 'react';
import { ExternalLink, RefreshCw } from 'lucide-react';
import type { AssetEnvelope, Job, TraceEvent, Trial } from '../../types/prism';
import {
  getBenchmarkEvaluationSpec,
  getTrialDisplayStatus,
  type OpenPrismTrajPayload,
} from '../../utils/apiClient';
import { formatTrialOptionLabel } from '../../utils/trialFormat';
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
  const traceEvalSpec = useMemo(() => {
    const benchId = traceTrial?.axes?.benchmark;
    if (!benchId) return null;
    const asset = benchmarkAssets.find((a) => a.id === benchId);
    return getBenchmarkEvaluationSpec(asset);
  }, [traceTrial?.axes?.benchmark, benchmarkAssets]);
  const detail = useMonitorTrialDetail(traceTrial, {
    evaluationSpec: traceEvalSpec,
    onObservationCreated: onRefreshJob,
  });

  const isTraceTrialActive =
    traceTrial != null &&
    (traceTrial.status === 'running' ||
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
    enabled: Boolean(traceTrial),
    expandRefs: true,
    liveEvents: liveTraceEvents,
    pollIntervalMs: isTraceTrialActive ? 2000 : 0,
  });

  if (!traceTrial) {
    return (
      <div className="surface-card rounded-xl p-10 text-center text-[13.5px] text-[var(--pb-text-muted)]">
        {t.common.empty}
      </div>
    );
  }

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
        trial={traceTrial}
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
        fallbackCurrency={traceTrial.currency ?? jobCurrency}
        newestFirst={newestFirst}
        onToggleOrder={() => setNewestFirst((v) => !v)}
        autoScroll={autoScroll}
        onToggleAutoScroll={setAutoScroll}
        resetExpandKey={traceTrial.id}
      />

      {/* Deliverables & Human Observation Section */}
      {(detail.deliverables.length > 0 || detail.observations.length > 0 || !isTraceTrialActive) && (
        <TrialDeliverablesPanel
          trial={traceTrial}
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
