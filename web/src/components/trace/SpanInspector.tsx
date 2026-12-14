import React from 'react';
import { Cpu, Flag, Globe, Layers, Sparkles, Terminal } from 'lucide-react';
import type { TraceEvent } from '../../types/prism';
import { formatNativeCost } from '../../utils/apiClient';
import {
  formatActiveElapsedMs,
  formatMilestoneTraceEvent,
  formatTracePreviewText,
} from '../../utils/trialFormat';
import { useI18n } from '../../i18n';
import { NetActionBadge } from './TraceEventCard';

export interface SpanInspectorProps {
  event: TraceEvent | null;
  fallbackCurrency?: string;
}

export const SpanInspector: React.FC<SpanInspectorProps> = ({
  event: ev,
  fallbackCurrency = 'USD',
}) => {
  const { t } = useI18n();

  if (!ev) {
    return (
      <div className="p-6 text-center text-[13px] text-[var(--pb-text-muted)]">
        {t.analytics.noTraces}
      </div>
    );
  }

  if (ev.stream === 'llm') {
    const reqText = formatTracePreviewText(ev.request_preview);
    const respText = formatTracePreviewText(ev.response_preview);
    return (
      <div className="space-y-3.5 text-[13px]">
        <div className="flex flex-wrap gap-2 font-mono text-[11.5px]">
          <span className="px-2.5 py-1 rounded bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border border-indigo-200 dark:border-indigo-800">
            {ev.client_protocol || '—'} → {ev.upstream_protocol || '—'}
          </span>
          <span className="px-2.5 py-1 rounded bg-[var(--pb-surface-2)] border border-[var(--pb-border)]">
            TTFT {ev.ttft_ms ?? 0}ms / {ev.duration_ms ?? 0}ms
          </span>
          <span className="px-2.5 py-1 rounded bg-emerald-50 dark:bg-emerald-950/50 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800">
            {formatNativeCost(ev.cost_native ?? ev.cost_usd, ev.currency ?? fallbackCurrency, 5)}
          </span>
        </div>

        <div className="surface-panel rounded-lg p-3 font-mono text-[12px] space-y-1">
          <div>
            <span className="text-[var(--pb-text-muted)]">{t.analytics.spanModel}: </span>
            <span className="font-semibold">{ev.model || '—'}</span>
          </div>
          {ev.upstream_model && (
            <div>
              <span className="text-[var(--pb-text-muted)]">{t.analytics.spanUpstreamModel}: </span>
              <span className="break-all">{ev.upstream_model}</span>
            </div>
          )}
          {ev.stop_reason && (
            <div>
              <span className="text-[var(--pb-text-muted)]">{t.analytics.spanStopReason}: </span>
              <span>{ev.stop_reason}</span>
            </div>
          )}
        </div>

        <div className="grid grid-cols-3 gap-2.5 font-mono text-[12px] tabular-nums">
          <div className="surface-panel rounded-lg p-2.5">
            <div className="text-[11px] text-[var(--pb-text-muted)]">
              {t.analytics.spanInputTokens}
            </div>
            <div className="font-bold mt-0.5">{(ev.input_tokens ?? 0).toLocaleString()}</div>
          </div>
          <div className="surface-panel rounded-lg p-2.5">
            <div className="text-[11px] text-[var(--pb-text-muted)]">
              {t.analytics.spanCachedTokens}
            </div>
            <div className="font-bold text-emerald-700 dark:text-emerald-400 mt-0.5">
              {(ev.cached_tokens ?? 0).toLocaleString()}
            </div>
          </div>
          <div className="surface-panel rounded-lg p-2.5">
            <div className="text-[11px] text-[var(--pb-text-muted)]">
              {t.analytics.spanOutputTokens}
            </div>
            <div className="font-bold mt-0.5">{(ev.output_tokens ?? 0).toLocaleString()}</div>
          </div>
        </div>

        {(ev.prompt_mutations ?? []).length > 0 && (
          <div className="rounded-lg border border-amber-200 dark:border-amber-800 bg-amber-50/70 dark:bg-amber-950/35 p-3">
            <div className="text-[12px] font-bold text-amber-800 dark:text-amber-300 flex items-center gap-1.5">
              <Sparkles className="w-3.5 h-3.5" />
              {t.analytics.gatewayMutationTitle}: {ev.prompt_mutations!.join(', ')}
            </div>
          </div>
        )}

        {reqText && reqText !== '{}' && (
          <div className="space-y-1.5">
            <div className="text-[12px] font-semibold text-[var(--pb-text-muted)]">
              {t.analytics.requestPreviewTitle}
            </div>
            <pre className="rounded-lg bg-[var(--pb-surface-2)] border border-[var(--pb-border)] p-3 font-mono text-[11.5px] whitespace-pre-wrap break-words max-h-44 overflow-auto">
              {reqText}
            </pre>
          </div>
        )}

        {respText && respText !== '{}' && (
          <div className="space-y-1.5">
            <div className="text-[12px] font-semibold text-[var(--pb-text-muted)]">
              {t.analytics.responsePreviewTitle}
            </div>
            <pre className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-3 font-mono text-[11.5px] whitespace-pre-wrap break-words max-h-56 overflow-auto">
              {respText}
            </pre>
          </div>
        )}

        {(ev.tool_calls ?? []).length > 0 && (
          <div className="space-y-1.5">
            <div className="text-[12px] font-semibold text-[var(--pb-text-muted)]">
              {t.analytics.toolCallsTitle}
            </div>
            {ev.tool_calls!.map((tc) => (
              <div
                key={tc.id}
                className="rounded-lg bg-blue-50/60 dark:bg-blue-950/40 border border-blue-200 dark:border-blue-800 p-2.5 font-mono text-[12px] break-all"
              >
                <strong className="text-blue-700 dark:text-blue-300">{tc.name}</strong>:{' '}
                {tc.arguments_preview}
              </div>
            ))}
          </div>
        )}

        {ev.error && (
          <div className="rounded-lg bg-rose-50 dark:bg-rose-950/50 border border-rose-200 dark:border-rose-800 p-3 font-mono text-[12px] text-rose-700 dark:text-rose-300">
            {ev.error}
          </div>
        )}
      </div>
    );
  }

  if (ev.stream === 'tool') {
    const stdoutText = ev.stdout_preview || ev.stdout || '';
    const stderrText = ev.stderr_preview || ev.stderr || '';
    return (
      <div className="space-y-3.5 text-[13px]">
        <div className="flex flex-wrap gap-2 font-mono text-[11.5px]">
          {ev.pod && (
            <span className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-violet-50 dark:bg-violet-950/60 text-violet-700 dark:text-violet-300 border border-violet-200 dark:border-violet-800">
              <Cpu className="w-3.5 h-3.5" />
              {ev.pod}
            </span>
          )}
          <span
            className={`px-2.5 py-1 rounded font-bold ${
              ev.exit_code === 0
                ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300'
                : 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300'
            }`}
          >
            exit {ev.exit_code ?? '—'}
            {ev.timed_out ? ' (TIMEOUT)' : ''}
          </span>
        </div>

        <div className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-3 font-mono text-[12px] flex items-center gap-2">
          <Terminal className="w-4 h-4 text-violet-400 shrink-0" />
          <span className="break-all">
            {ev.cmd} {(ev.args ?? []).join(' ')}
          </span>
        </div>

        <div className="grid grid-cols-2 gap-3 font-mono text-[12.5px] tabular-nums">
          <div className="surface-panel rounded-lg p-3">
            <div className="text-[11px] text-[var(--pb-text-muted)]">{t.analytics.coldStart}</div>
            <div className="font-bold text-amber-700 dark:text-amber-400 mt-0.5">
              {ev.cold_start_ms ?? 0} ms
            </div>
          </div>
          <div className="surface-panel rounded-lg p-3">
            <div className="text-[11px] text-[var(--pb-text-muted)]">{t.analytics.warmExec}</div>
            <div className="font-bold mt-0.5">
              {Math.max(0, (ev.duration_ms ?? 0) - (ev.cold_start_ms ?? 0))} ms
            </div>
          </div>
        </div>

        {stdoutText && (
          <div>
            <div className="font-mono text-[11.5px] text-[var(--pb-text-muted)] mb-1">stdout</div>
            <pre className="rounded-lg bg-[var(--pb-code-bg)] text-emerald-300 p-3 font-mono text-[12px] whitespace-pre-wrap overflow-x-auto max-h-52">
              {stdoutText}
            </pre>
          </div>
        )}

        {stderrText && (
          <div>
            <div className="font-mono text-[11.5px] text-rose-600 mb-1">stderr</div>
            <pre className="rounded-lg bg-rose-950 text-rose-200 border border-rose-800 p-3 font-mono text-[12px] whitespace-pre-wrap max-h-52 overflow-auto">
              {stderrText}
            </pre>
          </div>
        )}

        {ev.error && (
          <div className="rounded-lg bg-rose-50 dark:bg-rose-950/50 border border-rose-200 dark:border-rose-800 p-3 font-mono text-[12px] text-rose-700 dark:text-rose-300">
            {ev.error}
          </div>
        )}
      </div>
    );
  }

  if (ev.stream === 'milestone') {
    const info = formatMilestoneTraceEvent(ev, t.monitor.milestoneAchievedPrefix);
    return (
      <div className="space-y-3.5 text-[13px]">
        <div className="flex flex-wrap items-center gap-2 font-mono text-[11.5px]">
          <span className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800 font-semibold">
            <Flag className="w-3.5 h-3.5" />
            {t.monitor.streamMilestone}
          </span>
          {info.progress && (
            <span className="px-2.5 py-1 rounded bg-emerald-50 dark:bg-emerald-950/50 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800 tabular-nums font-semibold">
              {info.progress}
            </span>
          )}
          {info.achievedAtMs != null && (
            <span className="px-2.5 py-1 rounded bg-[var(--pb-surface-2)] border border-[var(--pb-border)] tabular-nums">
              @{formatActiveElapsedMs(info.achievedAtMs)}
            </span>
          )}
        </div>

        <div className="surface-panel rounded-lg p-3.5 space-y-2 font-mono text-[12px]">
          <div className="font-semibold text-[var(--pb-text)]">{info.summary}</div>
          {info.milestoneId && (
            <div>
              <span className="text-[var(--pb-text-muted)]">{t.analytics.spanMilestoneId}: </span>
              <span>{info.milestoneId}</span>
            </div>
          )}
          {info.group && (
            <div>
              <span className="text-[var(--pb-text-muted)]">{t.analytics.spanGroup}: </span>
              <span>{info.group}</span>
            </div>
          )}
          {ev.action && (
            <div>
              <span className="text-[var(--pb-text-muted)]">{t.analytics.spanAction}: </span>
              <span>{ev.action}</span>
            </div>
          )}
        </div>
      </div>
    );
  }

  return (
    <div className="space-y-3.5 text-[13px]">
      <div className="flex flex-wrap items-center gap-2 font-mono text-[11.5px]">
        <span className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border border-rose-200 dark:border-rose-800">
          <Globe className="w-3.5 h-3.5" />
          {ev.mode || 'egress'}
        </span>
        {ev.action && <NetActionBadge action={ev.action} />}
        {ev.status_code !== undefined && ev.status_code > 0 && (
          <span className="px-2.5 py-1 rounded bg-[var(--pb-surface-2)] border border-[var(--pb-border)]">
            HTTP {ev.status_code}
          </span>
        )}
      </div>

      <div className="surface-panel rounded-lg p-3.5 space-y-2 font-mono text-[12px]">
        <div>
          <span className="text-[var(--pb-text-muted)]">{t.analytics.spanMethodUrl}: </span>
          <span className="break-all">
            {ev.method || 'GET'} {ev.url || ev.domain || '—'}
          </span>
        </div>
        {ev.query && (
          <div>
            <span className="text-[var(--pb-text-muted)]">{t.analytics.spanQuery}: </span>
            <span>{ev.query}</span>
          </div>
        )}
        {ev.reason && (
          <div>
            <span className="text-[var(--pb-text-muted)]">{t.analytics.spanReason}: </span>
            <span>{ev.reason}</span>
          </div>
        )}
        {ev.detail && (
          <div>
            <span className="text-[var(--pb-text-muted)]">{t.analytics.spanDetail}: </span>
            <span className="break-words">{ev.detail}</span>
          </div>
        )}
        <div>
          <span className="text-[var(--pb-text-muted)]">{t.analytics.spanPayload}: </span>
          <span className="tabular-nums">
            {(ev.bytes ?? 0).toLocaleString()} bytes · {ev.duration_ms ?? 0}ms
          </span>
        </div>
      </div>

      {ev.extra && Object.keys(ev.extra).length > 0 && (
        <div className="rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50/50 dark:bg-blue-950/30 p-3.5">
          <div className="text-[12px] font-bold text-blue-800 dark:text-blue-300 flex items-center gap-1.5 mb-1">
            <Layers className="w-4 h-4" />
            {t.analytics.netAuditDecision}
          </div>
          <pre className="font-mono text-[11.5px] whitespace-pre-wrap break-words">
            {JSON.stringify(ev.extra, null, 2)}
          </pre>
        </div>
      )}
    </div>
  );
};
