import React, { useEffect, useMemo, useState } from 'react';
import { Download, ExternalLink, Flame, Package } from 'lucide-react';
import type { Deliverable, Job, TraceEvent, Trial } from '../../types/prism';
import {
  downloadTrialAtif,
  formatNativeCost,
  getTrialDeliverables,
  getTrialDisplayStatus,
  type OpenPrismTrajPayload,
} from '../../utils/apiClient';
import { formatTrialOptionLabel } from '../../utils/trialFormat';
import { useTrialTraces } from '../../hooks';
import { SpanInspector, TraceStreamList } from '../../components/trace';
import { DeliverablePreview } from '../../components/DeliverablePreview';
import { useI18n } from '../../i18n';

export interface AnalyticsTraceTabProps {
  job: Job;
  trials: Trial[];
  activeTrial: Trial;
  onSelectTrialId: (trialId: string) => void;
  onOpenInPrismTraj?: (jobId: string, opts?: OpenPrismTrajPayload) => void;
  openingPrismTraj?: boolean;
}

export const AnalyticsTraceTab: React.FC<AnalyticsTraceTabProps> = ({
  job,
  trials,
  activeTrial,
  onSelectTrialId,
  onOpenInPrismTraj,
  openingPrismTraj,
}) => {
  const { t, locale } = useI18n();
  const [selectedSpanSeq, setSelectedSpanSeq] = useState<number | null>(null);
  const [activeDeliverables, setActiveDeliverables] = useState<Deliverable[]>([]);

  const {
    traces,
    filteredTraces,
    streamCounts,
    enabledStreams,
    toggleStream,
    loading: tracesLoading,
  } = useTrialTraces({
    trialId: activeTrial.id,
    enabled: true,
    expandRefs: true,
  });

  useEffect(() => {
    setSelectedSpanSeq(null);
    let cancelled = false;
    setActiveDeliverables([]);
    getTrialDeliverables(activeTrial.id)
      .then((delivs) => {
        if (!cancelled) setActiveDeliverables(delivs);
      })
      .catch(() => {
        if (!cancelled) setActiveDeliverables([]);
      });
    return () => {
      cancelled = true;
    };
  }, [activeTrial.id]);

  const selectedSpan: TraceEvent | null = useMemo(() => {
    if (selectedSpanSeq !== null) {
      const found = filteredTraces.find((e) => e.seq === selectedSpanSeq);
      if (found) return found;
    }
    return filteredTraces[0] ?? null;
  }, [filteredTraces, selectedSpanSeq]);

  const maxTimelineMs = useMemo(() => {
    if (traces.length === 0) return 1000;
    return Math.max(
      ...traces.map((e) => (e.offset_ms ?? 0) + Math.max(10, e.duration_ms || 0)),
      500
    );
  }, [traces]);

  return (
    <div className="space-y-4">
      {/* Top Trial Selector + Actions */}
      <div className="surface-card rounded-xl p-4 flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-3">
          <span className="text-[12.5px] font-semibold text-[var(--pb-text-muted)]">
            {t.analytics.trialLabel}:
          </span>
          <select
            value={activeTrial.id}
            onChange={(e) => {
              onSelectTrialId(e.target.value);
              setSelectedSpanSeq(null);
            }}
            className="px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px] font-semibold cursor-pointer max-w-full sm:max-w-[560px]"
          >
            {trials.map((tr) => (
              <option key={tr.id} value={tr.id}>
                {formatTrialOptionLabel(tr, trials, job.currency, locale)}
              </option>
            ))}
          </select>
          {activeTrial.axes?.job && (
            <span className="inline-flex items-center px-2 py-0.5 rounded-md border border-blue-200 dark:border-blue-800 bg-blue-50/70 dark:bg-blue-950/40 font-mono text-[11.5px] font-semibold text-blue-700 dark:text-blue-300">
              {t.analytics.axisJob}: {activeTrial.axes.job}
            </span>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {onOpenInPrismTraj && (
            <button
              type="button"
              disabled={openingPrismTraj}
              onClick={() =>
                onOpenInPrismTraj(activeTrial.job_id || job.id, {
                  trial_id: activeTrial.id,
                  tab: 'trace',
                })
              }
              className="inline-flex items-center gap-2 px-3.5 py-2 rounded-lg border border-indigo-200 dark:border-indigo-800 bg-indigo-50/90 dark:bg-indigo-950/50 hover:bg-indigo-100 disabled:opacity-50 text-indigo-700 dark:text-indigo-300 text-[13px] font-semibold transition cursor-pointer"
            >
              <ExternalLink className="w-4 h-4" />
              {t.prismTraj.btnAuditTrial}
            </button>
          )}
          <button
            onClick={() => downloadTrialAtif(activeTrial.id)}
            className="inline-flex items-center gap-2 px-4 py-2 rounded-lg bg-blue-600 hover:bg-blue-700 text-white text-[13px] font-semibold transition cursor-pointer"
          >
            <Download className="w-4 h-4" />
            {t.analytics.btnExportAtif}
          </button>
        </div>
      </div>

      {/* Trial Summary Ribbon */}
      <div className="grid grid-cols-2 sm:grid-cols-5 gap-3 text-[13px] tabular-nums">
        <div className="surface-card rounded-xl p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">
            {t.analytics.metricOutcome}
          </div>
          <div className="font-bold mt-1">
            {t.monitor.statuses[getTrialDisplayStatus(activeTrial)]} (
            {activeTrial.reward ? `score=${activeTrial.reward.score}` : activeTrial.status})
          </div>
        </div>
        <div className="surface-card rounded-xl p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">
            {t.analytics.metricPromptNet}
          </div>
          <div className="font-mono text-[12px] font-bold mt-1 truncate">
            {activeTrial.axes?.prompt || 'default'} · {activeTrial.axes?.net_profile || '—'}
          </div>
        </div>
        <div className="surface-card rounded-xl p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">
            {t.analytics.metricTokens}
          </div>
          <div className="font-mono font-bold mt-1">
            {((activeTrial.input_tokens + activeTrial.output_tokens) / 1000).toFixed(1)}k (
            {activeTrial.input_tokens > 0
              ? Math.round((activeTrial.cached_tokens / activeTrial.input_tokens) * 100)
              : 0}
            %)
          </div>
        </div>
        <div className="surface-card rounded-xl p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">
            {t.analytics.metricCostDur}
          </div>
          <div className="font-mono font-bold mt-1">
            {formatNativeCost(
              activeTrial.cost_native ?? activeTrial.cost_usd,
              activeTrial.currency ?? job.currency
            )}{' '}
            · {((activeTrial.duration_ms || 0) / 1000).toFixed(1)}s
          </div>
        </div>
        <div className="surface-card rounded-xl p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">
            {t.analytics.metricNetTools}
          </div>
          <div className="font-mono font-bold mt-1">
            {activeTrial.tool_calls || 0} tools · {activeTrial.net_requests || 0} net
          </div>
        </div>
      </div>

      {/* Unified Shared 3-Stream Timeline Flamegraph + Span Inspector */}
      <div className="grid grid-cols-1 xl:grid-cols-12 gap-5 items-start">
        <div className="xl:col-span-7 space-y-2.5">
          <div className="flex items-center justify-between px-1">
            <div className="text-[14px] font-bold flex items-center gap-2">
              <Flame className="w-4 h-4 text-blue-600 dark:text-blue-400" />
              {t.analytics.flamegraphTitle} ({filteredTraces.length})
            </div>
            <span className="font-mono text-[12px] text-[var(--pb-text-muted)] tabular-nums">
              0ms → {(maxTimelineMs / 1000).toFixed(1)}s
            </span>
          </div>

          <TraceStreamList
            traces={filteredTraces}
            totalCount={streamCounts.all}
            streamCounts={streamCounts}
            enabledStreams={enabledStreams}
            onToggleStream={toggleStream}
            loading={tracesLoading}
            fallbackCurrency={activeTrial.currency ?? job.currency}
            selectedSeq={selectedSpan?.seq ?? null}
            onSelectEvent={(ev) => setSelectedSpanSeq(ev.seq)}
            timelineMaxMs={maxTimelineMs}
            maxHeightClass="max-h-[720px]"
            emptyMessage={t.analytics.noTraces}
            filteredEmptyMessage={t.analytics.noTraces}
            resetExpandKey={activeTrial.id}
          />
        </div>

        <div className="xl:col-span-5 surface-card rounded-xl p-5 space-y-4 sticky top-20">
          <div className="pb-3 border-b border-[var(--pb-border)] flex items-center justify-between">
            <span className="text-[14px] font-bold">{t.analytics.spanInspectorTitle}</span>
            {selectedSpan && (
              <span className="font-mono text-[12px] text-[var(--pb-text-muted)]">
                seq #{selectedSpan.seq} · +{selectedSpan.offset_ms ?? 0}ms
              </span>
            )}
          </div>

          <SpanInspector
            event={selectedSpan}
            fallbackCurrency={activeTrial.currency ?? job.currency}
          />
        </div>
      </div>

      {/* Trial Deliverables Preview (when available) */}
      {activeDeliverables.length > 0 && (
        <div className="surface-card rounded-xl p-5 space-y-3">
          <div className="flex items-center gap-2 text-[14px] font-bold">
            <Package className="w-4 h-4 text-blue-600 dark:text-blue-400" />
            <span>{t.monitor.deliverablesTitle}</span>
            <span className="font-mono text-[11.5px] text-[var(--pb-text-muted)]">
              ({activeDeliverables.length})
            </span>
          </div>
          <DeliverablePreview deliverables={activeDeliverables} heightClass="h-[380px]" />
        </div>
      )}
    </div>
  );
};
