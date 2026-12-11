import React from 'react';
import {
  AlertTriangle,
  CheckCircle2,
  Download,
  ExternalLink,
  Gauge,
  GitCompare,
  XCircle,
} from 'lucide-react';
import type { Job, Trial } from '../../types/prism';
import {
  downloadTrialAtif,
  formatNativeCost,
  getTrialDisplayStatus,
  type OpenPrismTrajPayload,
} from '../../utils/apiClient';
import {
  formatAxisLabel,
  formatTracePreviewText,
  formatTrialOptionLabel,
  getTrialPrimaryMetricChip,
  orderedAxisKeys,
} from '../../utils/trialFormat';
import { useTrialTraces } from '../../hooks';
import { NetActionBadge } from '../../components/trace';
import { useI18n } from '../../i18n';

export interface AnalyticsDiffTabProps {
  job: Job;
  trials: Trial[];
  effectiveDiffA: Trial | null;
  effectiveDiffB: Trial | null;
  onChangeDiffTrialA: (trialId: string) => void;
  onChangeDiffTrialB: (trialId: string) => void;
  onInspectTrialTrace: (trialId: string) => void;
  onOpenInPrismTraj?: (jobId: string, opts?: OpenPrismTrajPayload) => void;
  openingPrismTraj?: boolean;
}

export const AnalyticsDiffTab: React.FC<AnalyticsDiffTabProps> = ({
  job,
  trials,
  effectiveDiffA,
  effectiveDiffB,
  onChangeDiffTrialA,
  onChangeDiffTrialB,
  onInspectTrialTrace,
  onOpenInPrismTraj,
  openingPrismTraj,
}) => {
  const { t, locale } = useI18n();
  const sameTrial = Boolean(
    effectiveDiffA && effectiveDiffB && effectiveDiffA.id === effectiveDiffB.id
  );
  const diffJobA = effectiveDiffA?.job_id || job.id;
  const diffJobB = effectiveDiffB?.job_id || job.id;
  const sameJobForCompare = diffJobA === diffJobB;

  const traceStateA = useTrialTraces({
    trialId: effectiveDiffA?.id ?? null,
    enabled: Boolean(effectiveDiffA),
    expandRefs: true,
  });

  const traceStateB = useTrialTraces({
    trialId: sameTrial ? null : effectiveDiffB?.id ?? null,
    enabled: Boolean(effectiveDiffB) && !sameTrial,
    expandRefs: true,
  });

  const diffTracesA = traceStateA.traces;
  const diffTracesB = sameTrial ? traceStateA.traces : traceStateB.traces;
  const diffLoading = traceStateA.loading || (!sameTrial && traceStateB.loading);

  return (
    <div className="space-y-5">
      <div className="surface-card rounded-xl p-5 space-y-4">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div>
            <h2 className="text-[15.5px] font-bold flex items-center gap-2">
              <GitCompare className="w-4 h-4 text-blue-600 dark:text-blue-400" />
              {t.analytics.diffTitle}
            </h2>
            <p className="text-[13px] text-[var(--pb-text-muted)] mt-1">{t.analytics.diffDesc}</p>
          </div>
          {onOpenInPrismTraj && effectiveDiffA && effectiveDiffB && (
            <button
              type="button"
              disabled={openingPrismTraj || !sameJobForCompare}
              title={!sameJobForCompare ? t.analytics.crossJobPrismTrajDisabled : undefined}
              onClick={() =>
                onOpenInPrismTraj(diffJobA, {
                  view: 'compare',
                  trial_a: effectiveDiffA.id,
                  trial_b: effectiveDiffB.id,
                })
              }
              className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-lg border border-indigo-200 dark:border-indigo-800 bg-indigo-50/90 dark:bg-indigo-950/50 hover:bg-indigo-100 disabled:opacity-50 text-indigo-700 dark:text-indigo-300 text-[12.5px] font-semibold transition cursor-pointer shrink-0"
            >
              <ExternalLink className="w-3.5 h-3.5" />
              {t.prismTraj.btnCompareTrials}
            </button>
          )}
        </div>

        <div className="grid grid-cols-1 lg:grid-cols-2 gap-3 text-[12.5px]">
          <label className="flex flex-col sm:flex-row sm:items-center gap-1.5 min-w-0">
            <span className="font-semibold text-blue-700 dark:text-blue-400 shrink-0">
              {t.analytics.diffTrialA}:
            </span>
            <select
              value={effectiveDiffA?.id ?? ''}
              onChange={(e) => onChangeDiffTrialA(e.target.value)}
              className="flex-1 min-w-0 px-2.5 py-1.5 rounded-lg border border-blue-300 dark:border-blue-700 bg-blue-50 dark:bg-blue-950/60 font-mono text-[12px] cursor-pointer"
            >
              {trials.map((tr) => (
                <option key={tr.id} value={tr.id}>
                  {formatTrialOptionLabel(tr, trials, job.currency, locale)}
                </option>
              ))}
            </select>
          </label>

          <label className="flex flex-col sm:flex-row sm:items-center gap-1.5 min-w-0">
            <span className="font-semibold text-emerald-700 dark:text-emerald-400 shrink-0">
              {t.analytics.diffTrialB}:
            </span>
            <select
              value={effectiveDiffB?.id ?? ''}
              onChange={(e) => onChangeDiffTrialB(e.target.value)}
              className="flex-1 min-w-0 px-2.5 py-1.5 rounded-lg border border-emerald-300 dark:border-emerald-700 bg-emerald-50 dark:bg-emerald-950/60 font-mono text-[12px] cursor-pointer"
            >
              {trials.map((tr) => (
                <option key={tr.id} value={tr.id}>
                  {formatTrialOptionLabel(tr, trials, job.currency, locale)}
                </option>
              ))}
            </select>
          </label>
        </div>

        {/* A vs B Identity & Diff Summary Card */}
        {effectiveDiffA &&
          effectiveDiffB &&
          (() => {
            const allKeys = orderedAxisKeys([effectiveDiffA, effectiveDiffB]);
            const diffAxes = allKeys.filter(
              (k) => (effectiveDiffA.axes?.[k] || '—') !== (effectiveDiffB.axes?.[k] || '—')
            );
            const sharedAxes = allKeys.filter(
              (k) => (effectiveDiffA.axes?.[k] || '—') === (effectiveDiffB.axes?.[k] || '—')
            );
            const dispA = getTrialDisplayStatus(effectiveDiffA);
            const dispB = getTrialDisplayStatus(effectiveDiffB);

            return (
              <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3.5 space-y-2.5">
                <div className="flex flex-wrap items-center gap-2 text-[12px]">
                  <span className="font-semibold text-[var(--pb-text-muted)] shrink-0">
                    {t.analytics.diffDiffAxes}:
                  </span>
                  {diffAxes.length > 0 ? (
                    diffAxes.map((k) => (
                      <span
                        key={k}
                        className="inline-flex items-center gap-1.5 px-2.5 py-0.5 rounded-md bg-[var(--pb-surface)] border border-[var(--pb-border-strong)] font-mono text-[11.5px]"
                      >
                        <span className="text-[var(--pb-text-muted)]">
                          {formatAxisLabel(k, { withPrefix: true, locale })}:
                        </span>
                        <span className="font-semibold text-blue-700 dark:text-blue-400">
                          {effectiveDiffA.axes?.[k] || '—'}
                        </span>
                        <span className="text-[var(--pb-text-muted)]">↔</span>
                        <span className="font-semibold text-emerald-700 dark:text-emerald-400">
                          {effectiveDiffB.axes?.[k] || '—'}
                        </span>
                      </span>
                    ))
                  ) : (
                    <span className="text-[12px] text-[var(--pb-text-muted)]">
                      {t.analytics.diffIdenticalNote}
                    </span>
                  )}
                </div>

                {sharedAxes.length > 0 && (
                  <div className="flex flex-wrap items-center gap-1.5 text-[11.5px] font-mono text-[var(--pb-text-muted)]">
                    <span className="font-sans font-semibold">{t.analytics.diffSharedAxes}:</span>
                    {sharedAxes.map((k, idx) => (
                      <React.Fragment key={k}>
                        {idx > 0 && <span>·</span>}
                        <span>
                          {formatAxisLabel(k, { locale })}={effectiveDiffA.axes?.[k] || '—'}
                        </span>
                      </React.Fragment>
                    ))}
                  </div>
                )}

                <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5 pt-2 border-t border-[var(--pb-border)] font-mono text-[12px] tabular-nums">
                  {[
                    {
                      tag: t.analytics.diffTrialA,
                      tr: effectiveDiffA,
                      disp: dispA,
                      colorClass:
                        'border-blue-200 dark:border-blue-800/80 bg-blue-50/50 dark:bg-blue-950/30',
                      tagClass: 'text-blue-700 dark:text-blue-400',
                    },
                    {
                      tag: t.analytics.diffTrialB,
                      tr: effectiveDiffB,
                      disp: dispB,
                      colorClass:
                        'border-emerald-200 dark:border-emerald-800/80 bg-emerald-50/50 dark:bg-emerald-950/30',
                      tagClass: 'text-emerald-700 dark:text-emerald-400',
                    },
                  ].map(({ tag, tr, disp, colorClass, tagClass }) => (
                    <div
                      key={tag}
                      className={`rounded-md border px-3 py-2 flex flex-wrap items-center justify-between gap-2 ${colorClass}`}
                    >
                      <div className="flex items-center gap-2 min-w-0">
                        <span className={`font-sans font-bold ${tagClass}`}>{tag}</span>
                        <span
                          className={`font-sans text-[11px] font-semibold px-1.5 py-0.5 rounded ${
                            disp === 'passed'
                              ? 'bg-emerald-100 dark:bg-emerald-950 text-emerald-700 dark:text-emerald-300'
                              : disp === 'evaluated'
                                ? 'bg-teal-100 dark:bg-teal-950 text-teal-700 dark:text-teal-300'
                                : disp === 'pending_evaluation'
                                  ? 'bg-sky-100 dark:bg-sky-950 text-sky-700 dark:text-sky-300'
                                  : disp === 'error'
                                    ? 'bg-rose-100 dark:bg-rose-950 text-rose-700 dark:text-rose-300'
                                    : 'bg-amber-100 dark:bg-amber-950 text-amber-800 dark:text-amber-300'
                          }`}
                        >
                          {t.monitor.statuses[disp]}
                        </span>
                        {(() => {
                          const chip = getTrialPrimaryMetricChip(tr);
                          return chip ? (
                            <span className="font-mono text-[11px] font-semibold px-1.5 py-0.5 rounded bg-teal-50 dark:bg-teal-950/60 text-teal-700 dark:text-teal-300 border border-teal-200 dark:border-teal-800">
                              {chip.text}
                            </span>
                          ) : null;
                        })()}
                      </div>
                      <div className="flex items-center gap-2 text-[var(--pb-text-secondary)]">
                        <span>
                          {tr.turns} {t.analytics.turnsShort}
                        </span>
                        <span>·</span>
                        <span className="font-semibold text-[var(--pb-text)]">
                          {formatNativeCost(
                            tr.cost_native ?? tr.cost_usd,
                            tr.currency ?? job.currency
                          )}
                        </span>
                        <span>·</span>
                        <span>{((tr.duration_ms || 0) / 1000).toFixed(1)}s</span>
                      </div>
                    </div>
                  ))}
                </div>
              </div>
            );
          })()}
      </div>

      {diffLoading ? (
        <div className="surface-card rounded-xl p-10 text-center text-[13px] text-[var(--pb-text-muted)]">
          {t.analytics.loadingTraces}
        </div>
      ) : (
        <div className="grid grid-cols-1 lg:grid-cols-2 gap-4 items-start">
          {[
            {
              label: t.analytics.diffTrialA,
              accent: '#2563EB',
              trial: effectiveDiffA,
              traces: diffTracesA,
            },
            {
              label: t.analytics.diffTrialB,
              accent: '#059669',
              trial: effectiveDiffB,
              traces: diffTracesB,
            },
          ].map(({ label, accent, trial, traces }) => {
            if (!trial) return null;
            const disp = getTrialDisplayStatus(trial);
            return (
              <div
                key={label}
                className="surface-card rounded-xl overflow-hidden flex flex-col"
              >
                <div
                  className="p-4 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)]"
                  style={{ borderTop: `3px solid ${accent}` }}
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span
                      className="font-mono text-[13.5px] font-bold"
                      style={{ color: accent }}
                    >
                      {label}: {trial.id}
                    </span>
                    <span
                      className={`inline-flex items-center gap-1 text-[11.5px] font-semibold px-2.5 py-0.5 rounded border ${
                        disp === 'passed'
                          ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800'
                          : disp === 'evaluated'
                            ? 'bg-teal-50 dark:bg-teal-950/60 text-teal-700 dark:text-teal-300 border-teal-200 dark:border-teal-800'
                            : disp === 'pending_evaluation'
                              ? 'bg-sky-50 dark:bg-sky-950/60 text-sky-700 dark:text-sky-300 border-sky-200 dark:border-sky-800'
                              : disp === 'error'
                                ? 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800'
                                : 'bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border-amber-200 dark:border-amber-800'
                      }`}
                    >
                      {disp === 'passed' ? (
                        <CheckCircle2 className="w-3.5 h-3.5" />
                      ) : disp === 'evaluated' ? (
                        <Gauge className="w-3.5 h-3.5" />
                      ) : disp === 'error' ? (
                        <AlertTriangle className="w-3.5 h-3.5" />
                      ) : (
                        <XCircle className="w-3.5 h-3.5" />
                      )}
                      {t.monitor.statuses[disp]}
                    </span>
                  </div>
                  <div className="mt-1.5 font-mono text-[11.5px] text-[var(--pb-text-secondary)]">
                    {orderedAxisKeys([trial])
                      .map((k) => `${formatAxisLabel(k, { locale })}=${trial.axes?.[k]}`)
                      .join(' · ')}
                  </div>
                  <div className="mt-1.5 flex flex-wrap gap-2.5 font-mono text-[12px] text-[var(--pb-text-muted)] tabular-nums">
                    <span>
                      {trial.turns} {t.analytics.turnsShort}
                    </span>
                    <span>·</span>
                    <span>
                      {formatNativeCost(
                        trial.cost_native ?? trial.cost_usd,
                        trial.currency ?? job.currency
                      )}
                    </span>
                    <span>·</span>
                    <span>
                      {trial.net_requests || 0} {t.analytics.netQueriesShort}
                    </span>
                  </div>
                </div>

                <div className="p-3.5 space-y-2.5 flex-1">
                  {traces.length === 0 ? (
                    <div className="p-6 text-center text-[12.5px] text-[var(--pb-text-muted)]">
                      {t.analytics.noTraces}
                    </div>
                  ) : (
                    traces.map((ev) => (
                      <div
                        key={`${ev.stream}-${ev.seq}`}
                        className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3 text-[12.5px] space-y-1.5"
                      >
                        <div className="flex items-center justify-between gap-1 font-mono text-[11px]">
                          <span className="font-bold uppercase text-blue-700 dark:text-blue-400">
                            {ev.stream} #{ev.seq}
                            {ev.turn ? ` · T${ev.turn}` : ''}
                          </span>
                          <span className="text-[var(--pb-text-muted)] tabular-nums">
                            {ev.duration_ms || 0}ms
                          </span>
                        </div>

                        {ev.stream === 'llm' && (
                          <div className="space-y-1">
                            <div className="font-mono text-[11.5px] font-semibold">
                              {ev.model} {ev.upstream_model ? `→ ${ev.upstream_model}` : ''}
                            </div>
                            {(ev.prompt_mutations ?? []).length > 0 && (
                              <span className="inline-block font-mono text-[11px] px-2 py-0.5 rounded bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border border-amber-200 dark:border-amber-800">
                                {ev.prompt_mutations!.join(', ')}
                              </span>
                            )}
                            {ev.response_preview && (
                              <pre className="text-[11.5px] font-mono text-[var(--pb-text-secondary)] whitespace-pre-wrap break-words max-h-28 overflow-auto">
                                {formatTracePreviewText(ev.response_preview)}
                              </pre>
                            )}
                          </div>
                        )}

                        {ev.stream === 'tool' && (
                          <div className="font-mono text-[11.5px] break-all">
                            $ {ev.cmd} {(ev.args ?? []).join(' ')} (exit {ev.exit_code ?? '—'})
                          </div>
                        )}

                        {ev.stream === 'net' && (
                          <div className="space-y-1">
                            <div className="flex flex-wrap items-center justify-between gap-1">
                              <span className="font-mono text-[11.5px] font-semibold break-all">
                                {ev.method || 'GET'} {ev.url || ev.domain}
                              </span>
                              {ev.action && <NetActionBadge action={ev.action} />}
                            </div>
                          </div>
                        )}
                      </div>
                    ))
                  )}
                </div>

                <div className="px-4 py-3 border-t border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex items-center justify-between gap-2">
                  <button
                    onClick={() => onInspectTrialTrace(trial.id)}
                    className="text-[12.5px] font-semibold text-blue-600 dark:text-blue-400 hover:underline cursor-pointer"
                  >
                    {t.analytics.btnOpenFlamegraph}
                  </button>
                  <div className="flex items-center gap-3">
                    {onOpenInPrismTraj && (
                      <button
                        type="button"
                        disabled={openingPrismTraj}
                        onClick={() =>
                          onOpenInPrismTraj(trial.job_id || job.id, {
                            trial_id: trial.id,
                            tab: 'trace',
                          })
                        }
                        className="inline-flex items-center gap-1 text-[11.5px] font-semibold text-indigo-600 dark:text-indigo-400 hover:underline disabled:opacity-50 cursor-pointer"
                      >
                        <ExternalLink className="w-3.5 h-3.5" />
                        {t.prismTraj.btnShort}
                      </button>
                    )}
                    <button
                      onClick={() => downloadTrialAtif(trial.id)}
                      className="inline-flex items-center gap-1 font-mono text-[11.5px] text-[var(--pb-text-muted)] hover:text-[var(--pb-text)] cursor-pointer"
                    >
                      <Download className="w-3.5 h-3.5" />
                      ATIF
                    </button>
                  </div>
                </div>
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
};
