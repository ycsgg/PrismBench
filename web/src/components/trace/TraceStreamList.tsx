import React, { useEffect, useRef, useState } from 'react';
import type { TraceEvent } from '../../types/prism';
import type {
  TraceStreamCounts,
  TraceStreamFilter,
  TraceStreamKind,
} from '../../hooks/useTrialTraces';
import { useI18n } from '../../i18n';
import { TraceEventCard } from './TraceEventCard';

export interface TraceStreamListProps {
  traces: TraceEvent[];
  totalCount?: number;
  streamCounts: TraceStreamCounts;
  streamFilter?: TraceStreamFilter;
  onChangeStreamFilter?: (filter: TraceStreamFilter) => void;
  enabledStreams?: Record<TraceStreamKind, boolean>;
  onToggleStream?: (stream: TraceStreamKind) => void;
  loading?: boolean;
  fallbackCurrency?: string;
  newestFirst?: boolean;
  onToggleOrder?: () => void;
  autoScroll?: boolean;
  onToggleAutoScroll?: (enabled: boolean) => void;
  selectedSeq?: number | null;
  onSelectEvent?: (ev: TraceEvent) => void;
  timelineMaxMs?: number;
  maxHeightClass?: string;
  emptyMessage?: string;
  filteredEmptyMessage?: string;
  resetExpandKey?: string | null;
}

export const TraceStreamList: React.FC<TraceStreamListProps> = ({
  traces,
  totalCount,
  streamCounts,
  streamFilter,
  onChangeStreamFilter,
  enabledStreams,
  onToggleStream,
  loading = false,
  fallbackCurrency = 'USD',
  newestFirst = false,
  onToggleOrder,
  autoScroll = false,
  onToggleAutoScroll,
  selectedSeq = null,
  onSelectEvent,
  timelineMaxMs,
  maxHeightClass = 'max-h-[560px]',
  emptyMessage,
  filteredEmptyMessage,
  resetExpandKey,
}) => {
  const { t } = useI18n();
  const [expandedKeys, setExpandedKeys] = useState<Record<string, boolean>>({});
  const scrollRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    setExpandedKeys({});
  }, [resetExpandKey]);

  useEffect(() => {
    if (!autoScroll || !scrollRef.current) return;
    const el = scrollRef.current;
    el.scrollTop = newestFirst ? 0 : el.scrollHeight;
  }, [traces.length, autoScroll, newestFirst]);

  const toggleExpand = (key: string) => {
    setExpandedKeys((prev) => ({ ...prev, [key]: !prev[key] }));
  };

  const hasAny = (totalCount ?? streamCounts.all) > 0;
  const showHeader = Boolean(
    onChangeStreamFilter || onToggleStream || onToggleOrder || onToggleAutoScroll
  );

  return (
    <div className="surface-card rounded-xl overflow-hidden">
      {showHeader && (
        <div className="px-4 py-3 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex flex-wrap items-center justify-between gap-3">
          {/* Stream filter controls */}
          <div className="flex flex-wrap items-center gap-1.5">
            {onChangeStreamFilter && (
              <>
                {(
                  [
                    { id: 'all' as const, label: t.monitor.streamAll, count: streamCounts.all },
                    { id: 'llm' as const, label: t.monitor.streamLlm, count: streamCounts.llm },
                    { id: 'tool' as const, label: t.monitor.streamTool, count: streamCounts.tool },
                    { id: 'net' as const, label: t.monitor.streamNet, count: streamCounts.net },
                    ...(streamCounts.milestone > 0 || streamFilter === 'milestone'
                      ? [
                          {
                            id: 'milestone' as const,
                            label: t.monitor.streamMilestone,
                            count: streamCounts.milestone,
                          },
                        ]
                      : []),
                  ]
                ).map((chip) => (
                  <button
                    key={chip.id}
                    type="button"
                    onClick={() => onChangeStreamFilter(chip.id)}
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
              </>
            )}

            {!onChangeStreamFilter && onToggleStream && enabledStreams && (
              <>
                {(
                  [
                    { key: 'llm' as const, label: t.analytics.streamLlm, hex: '#4F46E5', count: streamCounts.llm },
                    { key: 'tool' as const, label: t.analytics.streamTool, hex: '#7C3AED', count: streamCounts.tool },
                    { key: 'net' as const, label: t.analytics.streamNet, hex: '#E11D48', count: streamCounts.net },
                    ...(streamCounts.milestone > 0 || !enabledStreams.milestone
                      ? [
                          {
                            key: 'milestone' as const,
                            label: t.monitor.streamMilestone,
                            hex: '#059669',
                            count: streamCounts.milestone,
                          },
                        ]
                      : []),
                  ]
                ).map((s) => (
                  <button
                    key={s.key}
                    type="button"
                    onClick={() => onToggleStream(s.key)}
                    className={`inline-flex items-center gap-1.5 px-3 py-1 rounded-md border text-[12px] font-semibold cursor-pointer transition ${
                      enabledStreams[s.key]
                        ? 'border-blue-300 dark:border-blue-700 bg-blue-50 dark:bg-blue-950/60 text-[var(--pb-text)]'
                        : 'border-[var(--pb-border)] text-[var(--pb-text-muted)] opacity-55'
                    }`}
                  >
                    <span className="w-2.5 h-2.5 rounded-full" style={{ backgroundColor: s.hex }} />
                    <span>{s.label}</span>
                    <span className="font-mono text-[11px] tabular-nums opacity-80">{s.count}</span>
                  </button>
                ))}
              </>
            )}
          </div>

          {/* Order & Auto-scroll controls */}
          {(onToggleOrder || onToggleAutoScroll) && (
            <div className="flex flex-wrap items-center gap-2 text-[12px]">
              {onToggleOrder && (
                <button
                  type="button"
                  onClick={onToggleOrder}
                  className="px-2.5 py-1 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 font-medium text-[var(--pb-text-secondary)] cursor-pointer"
                >
                  {newestFirst ? t.monitor.newestFirst : t.monitor.oldestFirst}
                </button>
              )}
              {onToggleAutoScroll && (
                <label className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface)] text-[var(--pb-text-secondary)] cursor-pointer select-none">
                  <input
                    type="checkbox"
                    checked={autoScroll}
                    onChange={(e) => onToggleAutoScroll(e.target.checked)}
                    className="rounded border-blue-400 text-blue-600 focus:ring-blue-500"
                  />
                  <span>{t.monitor.autoScroll}</span>
                </label>
              )}
            </div>
          )}
        </div>
      )}

      <div
        ref={scrollRef}
        className={`${maxHeightClass} overflow-y-auto p-3 space-y-2 bg-[var(--pb-surface)]`}
      >
        {loading && !hasAny ? (
          <div className="p-8 text-center text-[13px] text-[var(--pb-text-muted)]">
            {t.analytics.loadingTraces}
          </div>
        ) : traces.length === 0 ? (
          <div className="p-8 text-center text-[13px] text-[var(--pb-text-muted)]">
            {hasAny
              ? filteredEmptyMessage ?? t.monitor.noTraceForFilter
              : emptyMessage ?? t.monitor.waitingTrace}
          </div>
        ) : (
          traces.map((ev) => {
            const key = `${ev.trial_id || 'tr'}:${ev.stream}:${ev.seq}`;
            return (
              <TraceEventCard
                key={key}
                ev={ev}
                fallbackCurrency={fallbackCurrency}
                expanded={onSelectEvent ? false : Boolean(expandedKeys[key])}
                onToggle={onSelectEvent ? undefined : () => toggleExpand(key)}
                selected={onSelectEvent ? selectedSeq === ev.seq : false}
                onSelect={onSelectEvent}
                timelineMaxMs={timelineMaxMs}
              />
            );
          })
        )}
      </div>
    </div>
  );
};
