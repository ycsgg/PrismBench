import React from 'react';
import { ChevronDown, ChevronRight, Cpu, Flag, Globe, Terminal, Zap } from 'lucide-react';
import type { TraceEvent } from '../../types/prism';
import { formatNativeCost } from '../../utils/apiClient';
import {
  formatActiveElapsedMs,
  formatMilestoneTraceEvent,
  formatTracePreviewText,
} from '../../utils/trialFormat';
import { useI18n } from '../../i18n';

export function formatLocalTimeLabel(ts?: string): { short: string; full: string } {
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

export function extractInlineLlmSummary(ev: TraceEvent): string {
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

export interface NetActionBadgeProps {
  action: string;
}

export const NetActionBadge: React.FC<NetActionBadgeProps> = ({ action }) => {
  const { t } = useI18n();
  const known = t.analytics.netActions as Record<string, string>;
  const label = known[action] ?? action.toUpperCase();
  const cls =
    action === 'cache_hit'
      ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800'
      : action === 'content_guard_silenced'
        ? 'bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border-amber-200 dark:border-amber-800'
        : action === 'time_cutoff_filtered' || action === 'domain_blocked'
          ? 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800'
          : 'bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)] border-[var(--pb-border)]';

  return (
    <span className={`font-mono text-[11px] font-semibold px-2 py-0.5 rounded border ${cls}`}>
      {label}
    </span>
  );
};

export interface TraceEventCardProps {
  ev: TraceEvent;
  fallbackCurrency?: string;
  expanded?: boolean;
  onToggle?: () => void;
  selected?: boolean;
  onSelect?: (ev: TraceEvent) => void;
  timelineMaxMs?: number;
}

export const TraceEventCard: React.FC<TraceEventCardProps> = ({
  ev,
  fallbackCurrency = 'USD',
  expanded = false,
  onToggle,
  selected = false,
  onSelect,
  timelineMaxMs,
}) => {
  const { t } = useI18n();
  const { short: timeLabel, full: fullTimeLabel } = formatLocalTimeLabel(ev.ts);
  const inlineSummary = ev.stream === 'llm' ? extractInlineLlmSummary(ev) : '';
  const milestoneInfo =
    ev.stream === 'milestone'
      ? formatMilestoneTraceEvent(ev, t.monitor.milestoneAchievedPrefix)
      : null;
  const isTimelineMode = typeof timelineMaxMs === 'number' && timelineMaxMs > 0;

  const badgeStyle =
    ev.stream === 'llm'
      ? 'bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border-indigo-200 dark:border-indigo-800'
      : ev.stream === 'tool'
        ? 'bg-violet-50 dark:bg-violet-950/60 text-violet-700 dark:text-violet-300 border-violet-200 dark:border-violet-800'
        : ev.stream === 'milestone'
          ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800'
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
      (ev.tool_calls && ev.tool_calls.length > 0) ||
      (ev.stream === 'milestone' && ev.extra && Object.keys(ev.extra).length > 0)
  );

  const handleHeaderClick = () => {
    if (onSelect) onSelect(ev);
    if (onToggle) onToggle();
  };

  const leftPct = isTimelineMode
    ? Math.min(96, ((ev.offset_ms ?? 0) / timelineMaxMs) * 100)
    : 0;
  const widthPct = isTimelineMode
    ? Math.max(3, Math.min(100 - leftPct, ((ev.duration_ms || 20) / timelineMaxMs) * 100))
    : 0;

  return (
    <div
      className={`rounded-lg border overflow-hidden transition ${
        selected
          ? 'border-blue-600 bg-blue-50/60 dark:bg-blue-950/35'
          : ev.stream === 'milestone'
            ? 'border-emerald-200 dark:border-emerald-800/80 bg-emerald-50/40 dark:bg-emerald-950/25 hover:border-emerald-400'
            : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] hover:border-blue-400/70'
      }`}
    >
      <button
        type="button"
        onClick={handleHeaderClick}
        className="w-full px-3.5 py-2.5 text-left space-y-2 hover:bg-[var(--pb-surface)]/70 transition cursor-pointer"
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2 min-w-0 flex-1 font-mono text-[12px]">
            {onToggle &&
              (hasDetails ? (
                expanded ? (
                  <ChevronDown className="w-3.5 h-3.5 text-[var(--pb-text-muted)] shrink-0" />
                ) : (
                  <ChevronRight className="w-3.5 h-3.5 text-[var(--pb-text-muted)] shrink-0" />
                )
              ) : (
                <span className="w-3.5 h-3.5 shrink-0" />
              ))}

            <span
              className={`inline-flex items-center gap-1 px-1.5 py-0.5 rounded border text-[10.5px] font-bold uppercase shrink-0 ${badgeStyle}`}
            >
              {ev.stream === 'llm' && <Cpu className="w-3 h-3" />}
              {ev.stream === 'tool' && <Terminal className="w-3 h-3" />}
              {ev.stream === 'net' && <Globe className="w-3 h-3" />}
              {ev.stream === 'milestone' && <Flag className="w-3 h-3" />}
              {ev.stream === 'milestone' ? t.monitor.streamMilestone : ev.stream} #{ev.seq}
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
                {ev.upstream_model && ev.model && ev.upstream_model !== ev.model && (
                  <span className="text-[11px] text-[var(--pb-text-muted)]">
                    ({ev.model})
                  </span>
                )}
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
                    {formatNativeCost(
                      ev.cost_native ?? ev.cost_usd,
                      ev.currency ?? fallbackCurrency
                    )}
                  </span>
                )}
                {ev.stop_reason && (
                  <span className="px-1.5 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[10.5px] text-[var(--pb-text-muted)]">
                    {ev.stop_reason}
                  </span>
                )}
                {(ev.prompt_mutations ?? []).map((m) => (
                  <span
                    key={m}
                    className="px-1.5 py-0.5 rounded bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border border-amber-200 dark:border-amber-800 text-[10.5px]"
                  >
                    {m}
                  </span>
                ))}
                {(ev.stripped_tools ?? []).length > 0 && (
                  <span className="px-1.5 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)] text-[10.5px]">
                    strip:{ev.stripped_tools![0]}
                  </span>
                )}
                {(ev.tool_calls ?? []).length > 0 && (
                  <span className="px-1.5 py-0.5 rounded bg-violet-50 dark:bg-violet-950/50 border border-violet-200 dark:border-violet-800 text-violet-700 dark:text-violet-300 text-[10.5px]">
                    {ev.tool_calls!.map((tc) => tc.name).join(', ')}
                  </span>
                )}
                {!isTimelineMode && inlineSummary && (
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
                {ev.exit_code !== undefined && ev.exit_code !== null && (
                  <span
                    className={`px-1.5 py-0.5 rounded text-[10.5px] font-bold ${
                      ev.exit_code === 0
                        ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300'
                        : 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300'
                    }`}
                  >
                    {ev.exit_code === 124 ? 'EXIT 124' : `exit ${ev.exit_code}`}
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
                  {ev.method || 'GET'} {ev.url || ev.domain || 'egress'}
                </span>
                {ev.status_code !== undefined && ev.status_code > 0 && (
                  <span className="text-[11px] text-[var(--pb-text-muted)]">
                    HTTP {ev.status_code}
                  </span>
                )}
                {ev.action && <NetActionBadge action={ev.action} />}
              </>
            )}

            {ev.stream === 'milestone' && milestoneInfo && (
              <>
                <span className="font-semibold text-emerald-800 dark:text-emerald-200 truncate">
                  {milestoneInfo.summary}
                </span>
                {milestoneInfo.group && (
                  <span className="px-1.5 py-0.5 rounded bg-sky-50 dark:bg-sky-950/50 text-sky-700 dark:text-sky-300 border border-sky-200 dark:border-sky-800 text-[10.5px]">
                    {milestoneInfo.group}
                  </span>
                )}
                {milestoneInfo.achievedAtMs != null && (
                  <span className="px-1.5 py-0.5 rounded bg-[var(--pb-surface)] border border-emerald-200 dark:border-emerald-800 text-[10.5px] text-emerald-700 dark:text-emerald-300 tabular-nums">
                    @{formatActiveElapsedMs(milestoneInfo.achievedAtMs)}
                  </span>
                )}
              </>
            )}
          </div>

          <div className="flex items-center gap-2.5 font-mono text-[11.5px] text-[var(--pb-text-muted)] tabular-nums shrink-0">
            {ev.duration_ms !== undefined &&
              (ev.stream !== 'milestone' || ev.duration_ms > 0) && <span>{ev.duration_ms}ms</span>}
            {!isTimelineMode && timeLabel && <span title={fullTimeLabel}>{timeLabel}</span>}
          </div>
        </div>

        {isTimelineMode && (
          <div className="h-3.5 w-full rounded bg-slate-200/75 dark:bg-slate-800 relative overflow-hidden">
            {ev.stream === 'llm' && (
              <div
                style={{ left: `${leftPct}%`, width: `${widthPct}%` }}
                className="absolute top-0 bottom-0 rounded flex overflow-hidden"
              >
                {(ev.ttft_ms ?? 0) > 0 && (
                  <div
                    style={{
                      width: `${Math.min(100, ((ev.ttft_ms ?? 0) / Math.max(1, ev.duration_ms || 1)) * 100)}%`,
                    }}
                    className="bg-indigo-300 dark:bg-indigo-400"
                  />
                )}
                <div className="flex-1 bg-indigo-600" />
              </div>
            )}

            {ev.stream === 'tool' && (
              <div
                style={{ left: `${leftPct}%`, width: `${widthPct}%` }}
                className="absolute top-0 bottom-0 rounded flex overflow-hidden"
              >
                {(ev.cold_start_ms ?? 0) > 0 && (
                  <div
                    style={{
                      width: `${Math.min(100, ((ev.cold_start_ms ?? 0) / Math.max(1, ev.duration_ms || 1)) * 100)}%`,
                    }}
                    className="bg-amber-400"
                  />
                )}
                <div className={`flex-1 ${ev.timed_out ? 'bg-rose-600' : 'bg-violet-600'}`} />
              </div>
            )}

            {ev.stream === 'net' && (
              <div
                style={{ left: `${leftPct}%`, width: `${widthPct}%` }}
                className={`absolute top-0 bottom-0 rounded ${
                  ev.action === 'content_guard_silenced'
                    ? 'bg-amber-500'
                    : ev.action === 'cache_hit'
                      ? 'bg-emerald-600'
                      : 'bg-rose-600'
                }`}
              />
            )}

            {ev.stream === 'milestone' && (
              <div
                style={{ left: `${leftPct}%`, width: `${Math.max(2, widthPct)}%` }}
                className="absolute top-0 bottom-0 rounded bg-emerald-500 dark:bg-emerald-400"
              />
            )}
          </div>
        )}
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

          {ev.stream === 'milestone' && milestoneInfo && (
            <div className="font-mono text-[11.5px] space-y-1 text-[var(--pb-text-secondary)]">
              {milestoneInfo.milestoneId && <div>milestone_id: {milestoneInfo.milestoneId}</div>}
              <div>label: {milestoneInfo.label}</div>
              {milestoneInfo.group && <div>group: {milestoneInfo.group}</div>}
              {milestoneInfo.progress && <div>progress: {milestoneInfo.progress}</div>}
              {milestoneInfo.achievedAtMs != null && (
                <div>achieved_at: {formatActiveElapsedMs(milestoneInfo.achievedAtMs)}</div>
              )}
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
