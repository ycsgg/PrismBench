import React, { useMemo, useState } from 'react';
import {
  ArrowUpRight,
  ChevronDown,
  ChevronUp,
  Cpu,
  Flag,
  Globe,
  Terminal,
} from 'lucide-react';
import type { LiveTickerEvent } from '../../types/prism';
import { useI18n } from '../../i18n';

export interface LiveActivityItem extends LiveTickerEvent {
  shortTrialId: string;
  taskId?: string;
}

export interface LiveActivityBarProps {
  items: LiveActivityItem[];
  isJobActive: boolean;
  onSelectTrial: (trialId: string) => void;
  onOpenLiveTraceTab?: () => void;
}

export function formatShortTrialId(trialId: string): string {
  const m = trialId.match(/_(\d+)$/);
  if (m) return `#${m[1]}`;
  return trialId.length > 10 ? trialId.slice(-8) : trialId;
}

function formatTickerTime(ts?: string): string {
  if (!ts) return '';
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return '';
  return d.toLocaleTimeString([], {
    hour12: false,
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
  });
}

function streamBadgeClass(stream: LiveTickerEvent['stream']): string {
  switch (stream) {
    case 'milestone':
      return 'bg-emerald-500/12 text-emerald-700 dark:text-emerald-300';
    case 'llm':
      return 'bg-indigo-500/12 text-indigo-700 dark:text-indigo-300';
    case 'tool':
      return 'bg-violet-500/12 text-violet-700 dark:text-violet-300';
    case 'net':
      return 'bg-rose-500/12 text-rose-700 dark:text-rose-300';
    default:
      return 'bg-slate-500/12 text-[var(--pb-text-muted)]';
  }
}

function summaryToneClass(tone?: LiveTickerEvent['tone']): string {
  switch (tone) {
    case 'good':
      return 'text-emerald-700 dark:text-emerald-300 font-medium';
    case 'warn':
      return 'text-amber-700 dark:text-amber-300';
    case 'danger':
      return 'text-rose-700 dark:text-rose-300';
    default:
      return 'text-[var(--pb-text-secondary)]';
  }
}

const StreamIcon: React.FC<{ stream: LiveTickerEvent['stream'] }> = ({ stream }) => {
  switch (stream) {
    case 'milestone':
      return <Flag className="w-2.5 h-2.5 shrink-0" />;
    case 'llm':
      return <Cpu className="w-2.5 h-2.5 shrink-0" />;
    case 'tool':
      return <Terminal className="w-2.5 h-2.5 shrink-0" />;
    case 'net':
      return <Globe className="w-2.5 h-2.5 shrink-0" />;
    default:
      return null;
  }
};

export const LiveActivityBar: React.FC<LiveActivityBarProps> = ({
  items,
  isJobActive,
  onSelectTrial,
  onOpenLiveTraceTab,
}) => {
  const { t } = useI18n();
  const [expanded, setExpanded] = useState(false);
  const [filterMode, setFilterMode] = useState<'all' | 'milestone'>('all');

  const recentItems = useMemo(() => items.slice(-16).reverse(), [items]);
  const milestoneItems = useMemo(
    () => items.filter((ev) => ev.stream === 'milestone').slice(-16).reverse(),
    [items]
  );

  // Pick the primary single-line headline event:
  // - While running: always show the latest live event (milestone or stream).
  // - Once completed: show the latest milestone if any exist.
  const headline = isJobActive ? recentItems[0] ?? null : milestoneItems[0] ?? null;

  if (!headline) {
    return null;
  }

  const visibleRows =
    filterMode === 'milestone' && milestoneItems.length > 0 ? milestoneItems : recentItems;
  const canExpand = recentItems.length > 1 || milestoneItems.length > 0;
  const headlineTime = formatTickerTime(headline.ts);

  const handleToggleMilestones = () => {
    if (expanded && filterMode === 'milestone') {
      setExpanded(false);
    } else {
      setFilterMode('milestone');
      setExpanded(true);
    }
  };

  const handleToggleExpand = () => {
    setExpanded((prev) => {
      if (!prev) setFilterMode('all');
      return !prev;
    });
  };

  return (
    <div className="surface-card rounded-xl overflow-hidden">
      {/* Strictly fixed single-line ticker bar (40px height, zero layout shift) */}
      <div className="h-10 px-3.5 flex items-center gap-2.5 text-[12px]">
        <span className="inline-flex items-center gap-1.5 font-semibold text-[var(--pb-text-muted)] shrink-0 select-none">
          {isJobActive ? (
            <span className="relative flex h-2 w-2 shrink-0">
              <span className="animate-ping absolute inline-flex h-full w-full rounded-full bg-emerald-400 opacity-75" />
              <span className="relative inline-flex rounded-full h-2 w-2 bg-emerald-500" />
            </span>
          ) : (
            <span className="inline-flex rounded-full h-2 w-2 bg-emerald-500/70 shrink-0" />
          )}
          <span>{t.monitor.liveTickerTitle}</span>
        </span>

        <span className="h-3.5 w-px bg-[var(--pb-border)] shrink-0" />

        <button
          type="button"
          onClick={() => onSelectTrial(headline.trial_id)}
          title={`${headline.trial_id}${headline.taskId ? ` · ${headline.taskId}` : ''} — ${headline.summary}`}
          className="flex-1 min-w-0 flex items-center gap-2 text-left rounded-md px-2 py-1 -mx-1 hover:bg-[var(--pb-surface-2)] transition cursor-pointer overflow-hidden group"
        >
          <span
            className={`inline-flex items-center gap-1 px-1.5 py-0.5 rounded font-mono text-[10.5px] font-semibold uppercase shrink-0 ${streamBadgeClass(
              headline.stream
            )}`}
          >
            <StreamIcon stream={headline.stream} />
            <span>{headline.badge || headline.stream}</span>
          </span>

          <span className="font-mono text-[11.5px] font-semibold text-[var(--pb-text)] tabular-nums shrink-0">
            {headline.shortTrialId}
          </span>

          {headline.taskId && (
            <span className="hidden md:inline font-mono text-[11px] text-[var(--pb-text-muted)] shrink-0 max-w-[160px] truncate">
              · {headline.taskId}
            </span>
          )}

          <span className={`flex-1 min-w-0 font-mono text-[11.5px] truncate ${summaryToneClass(headline.tone)}`}>
            {headline.summary}
          </span>

          {headlineTime && (
            <span className="hidden sm:inline font-mono text-[11px] tabular-nums text-[var(--pb-text-muted)] shrink-0">
              {headlineTime}
            </span>
          )}
        </button>

        <div className="shrink-0 flex items-center gap-1.5">
          <span className="h-3.5 w-px bg-[var(--pb-border)]" />

          {milestoneItems.length > 0 && (
            <button
              type="button"
              onClick={handleToggleMilestones}
              title={t.monitor.streamMilestone}
              className={`inline-flex items-center gap-1 px-2 py-1 rounded-md font-mono text-[11px] font-semibold tabular-nums transition cursor-pointer ${
                expanded && filterMode === 'milestone'
                  ? 'bg-emerald-600 text-white'
                  : 'bg-emerald-500/12 text-emerald-700 dark:text-emerald-300 hover:bg-emerald-500/20'
              }`}
            >
              <Flag className="w-3 h-3 shrink-0" />
              <span>{milestoneItems.length}</span>
            </button>
          )}

          {canExpand && (
            <button
              type="button"
              onClick={handleToggleExpand}
              aria-expanded={expanded}
              title={expanded ? t.monitor.liveTickerCollapse : t.monitor.liveTickerExpand}
              className="inline-flex items-center gap-1 px-2 py-1 rounded-md text-[11px] font-mono text-[var(--pb-text-muted)] hover:text-[var(--pb-text)] hover:bg-[var(--pb-surface-2)] transition cursor-pointer tabular-nums"
            >
              <span>{recentItems.length}</span>
              {expanded ? (
                <ChevronUp className="w-3.5 h-3.5" />
              ) : (
                <ChevronDown className="w-3.5 h-3.5" />
              )}
            </button>
          )}

          {onOpenLiveTraceTab && (
            <button
              type="button"
              onClick={onOpenLiveTraceTab}
              className="inline-flex items-center gap-1 px-2 py-1 rounded-md text-[11.5px] font-medium text-[var(--pb-text-muted)] hover:text-blue-600 dark:hover:text-blue-400 hover:bg-[var(--pb-surface-2)] transition cursor-pointer"
            >
              <span className="hidden sm:inline">{t.monitor.btnLiveTrace}</span>
              <ArrowUpRight className="w-3.5 h-3.5" />
            </button>
          )}
        </div>
      </div>

      {/* Expandable column-aligned log drawer */}
      {expanded && (
        <div className="border-t border-[var(--pb-border)] bg-[var(--pb-surface)]">
          {milestoneItems.length > 0 && (
            <div className="px-3.5 py-1.5 bg-[var(--pb-surface-2)]/60 border-b border-[var(--pb-border)]/70 flex items-center gap-1.5 text-[11px]">
              <button
                type="button"
                onClick={() => setFilterMode('all')}
                className={`px-2 py-0.5 rounded font-medium transition cursor-pointer ${
                  filterMode === 'all'
                    ? 'bg-blue-600 text-white'
                    : 'text-[var(--pb-text-muted)] hover:text-[var(--pb-text)]'
                }`}
              >
                {t.monitor.streamAll} ({recentItems.length})
              </button>
              <button
                type="button"
                onClick={() => setFilterMode('milestone')}
                className={`inline-flex items-center gap-1 px-2 py-0.5 rounded font-medium transition cursor-pointer ${
                  filterMode === 'milestone'
                    ? 'bg-emerald-600 text-white'
                    : 'text-[var(--pb-text-muted)] hover:text-[var(--pb-text)]'
                }`}
              >
                <Flag className="w-2.5 h-2.5" />
                {t.monitor.streamMilestone} ({milestoneItems.length})
              </button>
            </div>
          )}

          <div className="max-h-52 overflow-y-auto divide-y divide-[var(--pb-border)]/50">
            {visibleRows.map((ev) => {
              const rowTime = formatTickerTime(ev.ts);
              return (
                <button
                  key={ev.id}
                  type="button"
                  onClick={() => onSelectTrial(ev.trial_id)}
                  title={`${ev.trial_id}${ev.taskId ? ` · ${ev.taskId}` : ''} — ${ev.summary}`}
                  className="w-full grid grid-cols-[58px_66px_52px_1fr_14px] md:grid-cols-[58px_66px_52px_minmax(100px,160px)_1fr_14px] items-center gap-2.5 px-3.5 py-1.5 text-left hover:bg-[var(--pb-surface-2)] transition cursor-pointer group"
                >
                  <span className="font-mono text-[11px] tabular-nums text-[var(--pb-text-muted)] truncate">
                    {rowTime || '—'}
                  </span>
                  <span
                    className={`inline-flex items-center gap-1 px-1.5 py-0.5 rounded font-mono text-[10px] font-semibold uppercase w-fit ${streamBadgeClass(
                      ev.stream
                    )}`}
                  >
                    <StreamIcon stream={ev.stream} />
                    <span className="truncate">{ev.badge || ev.stream}</span>
                  </span>
                  <span className="font-mono text-[11.5px] font-semibold text-[var(--pb-text)] tabular-nums truncate">
                    {ev.shortTrialId}
                  </span>
                  <span className="hidden md:block font-mono text-[11px] text-[var(--pb-text-muted)] truncate">
                    {ev.taskId || '—'}
                  </span>
                  <span
                    className={`min-w-0 font-mono text-[11.5px] truncate ${summaryToneClass(
                      ev.tone
                    )}`}
                  >
                    {ev.summary}
                  </span>
                  <ArrowUpRight className="w-3.5 h-3.5 text-[var(--pb-text-muted)] opacity-0 group-hover:opacity-100 transition shrink-0" />
                </button>
              );
            })}
          </div>
        </div>
      )}
    </div>
  );
};
