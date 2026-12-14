import React from 'react';
import {
  ArrowDown,
  ArrowUp,
  CheckCircle2,
  Circle,
  ExternalLink,
  Flag,
  Gauge,
  Package,
  ShieldAlert,
  ShieldCheck,
  Star,
  UserCheck,
  X,
} from 'lucide-react';
import type {
  Deliverable,
  EvalMetricSpec,
  EvaluatorSpec,
  MetricValue,
  MilestoneResult,
  Observation,
  Trial,
} from '../../types/prism';
import {
  formatActiveElapsedMs,
  formatMetricValueDisplay,
  formatMilestoneSummary,
  formatNumericWithUnit,
  getTrialMilestones,
} from '../../utils/trialFormat';
import { DeliverablePreview } from '../../components/DeliverablePreview';
import { useI18n } from '../../i18n';
import type { HumanVerdictChoice } from './useMonitorTrialDetail';

export interface TrialDeliverablesPanelProps {
  trial: Trial;
  deliverables: Deliverable[];
  observations: Observation[];
  loading: boolean;
  humanScoreText: string;
  humanVerdict: HumanVerdictChoice;
  humanRationale: string;
  selectedEvaluatorId?: string;
  availableHumanEvaluators?: EvaluatorSpec[];
  activeDimensions?: EvalMetricSpec[];
  dimensionValues?: Record<string, string>;
  submittingObs: boolean;
  obsError: string | null;
  onChangeScoreText: (v: string) => void;
  onChangeVerdict: (v: HumanVerdictChoice) => void;
  onChangeRationale: (v: string) => void;
  onChangeEvaluatorId?: (v: string) => void;
  onChangeDimensionValue?: (dimName: string, value: string) => void;
  onSubmit: (e: React.FormEvent) => void;
  onJumpAnalytics: () => void;
  onClose?: () => void;
  frameless?: boolean;
}

function formatBaselineComparison(mv: MetricValue): string | null {
  if (typeof mv.number !== 'number' || !Number.isFinite(mv.number)) return null;
  if (typeof mv.baseline !== 'number' || !Number.isFinite(mv.baseline)) return null;
  const delta = mv.number - mv.baseline;
  const sign = delta > 0 ? '+' : '';
  const deltaStr = `${sign}${formatNumericWithUnit(delta, mv.unit, { compact: true })}`;
  if (mv.baseline > 0 && mv.number > 0) {
    const ratio =
      mv.direction === 'lower' ? mv.baseline / mv.number : mv.number / mv.baseline;
    if (Number.isFinite(ratio) && ratio > 0) {
      return `${deltaStr} (${ratio.toFixed(2)}× vs base)`;
    }
  }
  return `${deltaStr} vs base ${formatNumericWithUnit(mv.baseline, mv.unit, { compact: true })}`;
}

function sortMilestones(milestones: MilestoneResult[]): MilestoneResult[] {
  return [...milestones].sort((a, b) => {
    const oa = a.order ?? 0;
    const ob = b.order ?? 0;
    if (oa !== ob) {
      if (oa > 0 && ob > 0) return oa - ob;
      if (oa > 0) return -1;
      if (ob > 0) return 1;
    }
    if (a.achieved_at_ms != null && b.achieved_at_ms != null && a.achieved_at_ms !== b.achieved_at_ms) {
      return a.achieved_at_ms - b.achieved_at_ms;
    }
    return a.id.localeCompare(b.id);
  });
}

export const TrialDeliverablesPanel: React.FC<TrialDeliverablesPanelProps> = ({
  trial,
  deliverables,
  observations,
  loading,
  humanScoreText,
  humanVerdict,
  humanRationale,
  selectedEvaluatorId = 'human:default',
  availableHumanEvaluators = [],
  activeDimensions = [],
  dimensionValues = {},
  submittingObs,
  obsError,
  onChangeScoreText,
  onChangeVerdict,
  onChangeRationale,
  onChangeEvaluatorId,
  onChangeDimensionValue,
  onSubmit,
  onJumpAnalytics,
  onClose,
  frameless = false,
}) => {
  const { t } = useI18n();

  const rewardMetrics = trial.reward?.metrics ?? {};
  const metricEntries = Object.entries(rewardMetrics).sort(([a], [b]) => {
    if (a === trial.reward?.primary_metric) return -1;
    if (b === trial.reward?.primary_metric) return 1;
    const ga = rewardMetrics[a]?.is_gate ? 0 : 1;
    const gb = rewardMetrics[b]?.is_gate ? 0 : 1;
    if (ga !== gb) return ga - gb;
    return a.localeCompare(b);
  });
  const milestones = getTrialMilestones(trial);
  const sortedMilestones = sortMilestones(milestones);
  const isLiveMilestones =
    !(trial.reward?.milestones && trial.reward.milestones.length > 0) &&
    (trial.live_milestones?.length ?? 0) > 0 &&
    (trial.status === 'running' ||
      trial.status === 'starting' ||
      trial.status === 'paused' ||
      trial.status === 'grading');

  return (
    <div className={frameless ? 'space-y-5' : 'surface-card rounded-xl p-5 space-y-5'}>
      <div className="flex flex-wrap items-center justify-between gap-3 pb-3.5 border-b border-[var(--pb-border)]">
        <div className="flex flex-wrap items-center gap-2.5">
          <Package className="w-4 h-4 text-blue-600 dark:text-blue-400" />
          <span className="text-[14.5px] font-bold">
            {t.monitor.detailTitle} ·{' '}
            <code className="font-mono text-blue-700 dark:text-blue-400">{trial.id}</code>
          </span>
        </div>
        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={onJumpAnalytics}
            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 text-[12px] font-semibold cursor-pointer"
          >
            {t.monitor.btnOpenTraces}
            <ExternalLink className="w-3.5 h-3.5" />
          </button>
          {onClose && (
            <button
              type="button"
              onClick={onClose}
              className="p-1.5 rounded-md hover:bg-[var(--pb-surface-2)] text-[var(--pb-text-muted)] cursor-pointer"
            >
              <X className="w-4 h-4" />
            </button>
          )}
        </div>
      </div>

      <div className="space-y-5">
        {/* Structured Metrics Card */}
        {metricEntries.length > 0 && (
            <div className="space-y-2.5">
              <div className="flex items-center justify-between gap-2">
                <h4 className="text-[13px] font-bold text-[var(--pb-text)] inline-flex items-center gap-1.5">
                  <Gauge className="w-3.5 h-3.5 text-teal-600 dark:text-teal-400" />
                  <span>
                    {t.monitor.metricsCardTitle} ({metricEntries.length})
                  </span>
                </h4>
                {trial.reward?.primary_metric && (
                  <span className="font-mono text-[11px] px-2 py-0.5 rounded bg-teal-50 dark:bg-teal-950/50 text-teal-700 dark:text-teal-300 border border-teal-200 dark:border-teal-800">
                    {t.monitor.primaryMetricLabel}: {trial.reward.primary_metric}
                  </span>
                )}
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                {metricEntries.map(([name, mv]) => {
                  const isPrimary = name === trial.reward?.primary_metric;
                  const baselineCmp = formatBaselineComparison(mv);
                  const isGatePass = mv.is_gate && mv.bool === true;
                  const isGateFail = mv.is_gate && mv.bool === false;
                  return (
                    <div
                      key={name}
                      className={`rounded-lg border p-3 space-y-1 ${
                        isPrimary
                          ? 'border-teal-300 dark:border-teal-700 bg-teal-50/50 dark:bg-teal-950/30'
                          : isGateFail
                            ? 'border-rose-300 dark:border-rose-800 bg-rose-50/40 dark:bg-rose-950/20'
                            : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)]'
                      }`}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="font-mono text-[11.5px] font-semibold text-[var(--pb-text-secondary)] truncate flex items-center gap-1">
                          {isPrimary && (
                            <Star className="w-3 h-3 text-teal-600 dark:text-teal-400 shrink-0 fill-current" />
                          )}
                          <span>{name}</span>
                        </span>
                        <div className="flex items-center gap-1 shrink-0">
                          {mv.direction === 'higher' && (
                            <span
                              title={t.monitor.higherIsBetter}
                              className="text-emerald-600 dark:text-emerald-400"
                            >
                              <ArrowUp className="w-3 h-3" />
                            </span>
                          )}
                          {mv.direction === 'lower' && (
                            <span
                              title={t.monitor.lowerIsBetter}
                              className="text-sky-600 dark:text-sky-400"
                            >
                              <ArrowDown className="w-3 h-3" />
                            </span>
                          )}
                          {mv.is_gate && (
                            <span
                              className={`inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded font-mono text-[10px] font-bold uppercase border ${
                                isGatePass
                                  ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800'
                                  : isGateFail
                                    ? 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800'
                                    : 'bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)] border-[var(--pb-border)]'
                              }`}
                            >
                              {isGatePass ? (
                                <ShieldCheck className="w-2.5 h-2.5" />
                              ) : (
                                <ShieldAlert className="w-2.5 h-2.5" />
                              )}
                              {t.monitor.gateBadge}
                            </span>
                          )}
                        </div>
                      </div>
                      <div className="font-mono text-[15px] font-bold tabular-nums text-[var(--pb-text)]">
                        {formatMetricValueDisplay(mv)}
                      </div>
                      <div className="flex flex-wrap items-center justify-between gap-1 text-[11px] font-mono text-[var(--pb-text-muted)]">
                        {baselineCmp && <span>{baselineCmp}</span>}
                        {mv.evaluator_id && (
                          <span className="opacity-75 truncate">{mv.evaluator_id}</span>
                        )}
                      </div>
                    </div>
                  );
                })}
              </div>
            </div>
          )}

          {/* Milestones Checklist / Timeline */}
          {sortedMilestones.length > 0 && (
            <div className="space-y-2.5">
              <div className="flex items-center justify-between gap-2">
                <h4 className="text-[13px] font-bold text-[var(--pb-text)] inline-flex items-center gap-1.5">
                  <Flag
                    className={`w-3.5 h-3.5 ${
                      isLiveMilestones
                        ? 'text-emerald-600 dark:text-emerald-400'
                        : 'text-indigo-600 dark:text-indigo-400'
                    }`}
                  />
                  <span>{t.monitor.milestonesCardTitle}</span>
                  {isLiveMilestones && (
                    <span className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded font-mono text-[10px] font-bold uppercase tracking-wide bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800">
                      <span className="w-1.5 h-1.5 rounded-full bg-emerald-500 animate-pulse" />
                      {t.monitor.liveMilestonesBadge}
                    </span>
                  )}
                </h4>
                <span
                  className={`font-mono text-[11.5px] font-semibold px-2 py-0.5 rounded border tabular-nums ${
                    isLiveMilestones
                      ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800'
                      : 'bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border border-indigo-200 dark:border-indigo-800'
                  }`}
                >
                  {formatMilestoneSummary(sortedMilestones)}
                </span>
              </div>
              <div className="rounded-lg border border-[var(--pb-border)] divide-y divide-[var(--pb-border)] bg-[var(--pb-surface-2)] overflow-hidden">
                {sortedMilestones.map((ms) => (
                  <div
                    key={ms.id}
                    className="px-3 py-2.5 flex items-start justify-between gap-3 text-[12.5px]"
                  >
                    <div className="flex items-start gap-2 min-w-0">
                      {ms.achieved ? (
                        <CheckCircle2 className="w-4 h-4 text-emerald-600 dark:text-emerald-400 shrink-0 mt-0.5" />
                      ) : (
                        <Circle className="w-4 h-4 text-slate-400 dark:text-slate-600 shrink-0 mt-0.5" />
                      )}
                      <div className="min-w-0 space-y-0.5">
                        <div className="flex flex-wrap items-center gap-1.5">
                          {ms.order != null && ms.order > 0 && (
                            <span className="font-mono text-[10.5px] px-1.5 py-0.5 rounded bg-slate-200/70 dark:bg-slate-800 text-[var(--pb-text-muted)]">
                              #{ms.order}
                            </span>
                          )}
                          <span
                            className={`font-semibold ${
                              ms.achieved
                                ? 'text-[var(--pb-text)]'
                                : 'text-[var(--pb-text-muted)]'
                            }`}
                          >
                            {ms.label || ms.id}
                          </span>
                          {ms.group && (
                            <span className="font-mono text-[10.5px] px-1.5 py-0.5 rounded bg-sky-50 dark:bg-sky-950/50 text-sky-700 dark:text-sky-300 border border-sky-200 dark:border-sky-800">
                              {ms.group}
                            </span>
                          )}
                        </div>
                        {ms.detail && (
                          <div className="text-[11.5px] text-[var(--pb-text-muted)] break-words">
                            {ms.detail}
                          </div>
                        )}
                      </div>
                    </div>
                    <div className="flex items-center gap-2 shrink-0 font-mono text-[11.5px] tabular-nums">
                      {(typeof ms.value === 'number' || typeof ms.max_value === 'number') && (
                        <span
                          className={`font-semibold ${
                            ms.achieved
                              ? 'text-emerald-700 dark:text-emerald-400'
                              : 'text-[var(--pb-text-muted)]'
                          }`}
                        >
                          {typeof ms.value === 'number' ? ms.value : 0}
                          {typeof ms.max_value === 'number' ? `/${ms.max_value}` : ''}
                        </span>
                      )}
                      {ms.achieved && ms.achieved_at_ms != null && (
                        <span className="px-1.5 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[11px] text-[var(--pb-text-secondary)]">
                          @{formatActiveElapsedMs(ms.achieved_at_ms)}
                        </span>
                      )}
                    </div>
                  </div>
                ))}
              </div>
            </div>
          )}

          {loading ? (
            <div className="p-6 text-center text-[13px] text-[var(--pb-text-muted)]">
              {t.common.loading}
            </div>
          ) : (
            <>
              {/* Deliverables */}
              <div className="space-y-2">
            <h4 className="text-[13px] font-bold text-[var(--pb-text)]">
              {t.monitor.deliverablesTitle} ({deliverables.length})
            </h4>
            <DeliverablePreview deliverables={deliverables} heightClass="h-[360px]" />
          </div>

          {/* Observations History (Null-Safe!) */}
          <div className="space-y-2.5">
            <h4 className="text-[13px] font-bold text-[var(--pb-text)]">
              {t.monitor.observationsTitle} ({observations.length})
            </h4>
            {observations.length === 0 ? (
              <div className="rounded-lg border border-dashed border-[var(--pb-border-strong)] p-4 text-center text-[12.5px] text-[var(--pb-text-muted)]">
                {t.monitor.noObservations}
              </div>
            ) : (
              <div className="space-y-2">
                {observations.map((obs) => {
                  const hasScore =
                    typeof obs.score === 'number' && Number.isFinite(obs.score);
                  const obsMetricEntries = Object.entries(obs.metrics ?? {});
                  const obsMilestones = obs.milestones ?? [];
                  const evaluatorLabel = obs.evaluator_id || obs.judge_id || obs.grader;

                  return (
                    <div
                      key={obs.id}
                      className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3 flex flex-wrap items-start justify-between gap-2 text-[12.5px]"
                    >
                      <div className="space-y-1.5 min-w-0 flex-1">
                        <div className="flex flex-wrap items-center gap-2 font-mono">
                          <span
                            className={`px-2 py-0.5 rounded text-[11px] font-semibold uppercase border ${
                              obs.source === 'human'
                                ? 'bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border-indigo-200 dark:border-indigo-800'
                                : obs.source === 'llm'
                                  ? 'bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border-amber-200 dark:border-amber-800'
                                  : 'bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)] border-[var(--pb-border)]'
                            }`}
                          >
                            {obs.source}
                          </span>
                          {evaluatorLabel && (
                            <span className="text-[11px] px-1.5 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[var(--pb-text-secondary)]">
                              {evaluatorLabel}
                            </span>
                          )}
                          {obs.input_scope && (
                            <span className="text-[10.5px] px-1.5 py-0.5 rounded bg-sky-50 dark:bg-sky-950/50 text-sky-700 dark:text-sky-300 border border-sky-200 dark:border-sky-800">
                              {obs.input_scope}
                            </span>
                          )}
                          {hasScore && (
                            <span className="font-bold tabular-nums">
                              score={formatNumericWithUnit(obs.score!)}
                            </span>
                          )}
                          {obs.passed === true ? (
                            <span className="px-2 py-0.5 rounded text-[11px] font-semibold bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300">
                              PASSED
                            </span>
                          ) : obs.passed === false ? (
                            <span className="px-2 py-0.5 rounded text-[11px] font-semibold bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300">
                              FAILED
                            </span>
                          ) : (
                            <span className="px-2 py-0.5 rounded text-[11px] font-semibold bg-teal-50 dark:bg-teal-950/60 text-teal-700 dark:text-teal-300">
                              EVALUATED
                            </span>
                          )}
                        </div>

                        {obsMetricEntries.length > 0 && (
                          <div className="flex flex-wrap gap-1.5">
                            {obsMetricEntries.map(([mk, mv]) => (
                              <span
                                key={mk}
                                className="inline-flex items-center gap-1 px-2 py-0.5 rounded font-mono text-[11px] bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[var(--pb-text)]"
                              >
                                <span className="text-[var(--pb-text-muted)]">{mk}:</span>
                                <span className="font-semibold">
                                  {formatMetricValueDisplay(mv)}
                                </span>
                              </span>
                            ))}
                          </div>
                        )}

                        {obsMilestones.length > 0 && (
                          <div className="flex flex-wrap gap-1.5">
                            <span className="font-mono text-[11px] px-2 py-0.5 rounded bg-indigo-50 dark:bg-indigo-950/50 text-indigo-700 dark:text-indigo-300 border border-indigo-200 dark:border-indigo-800">
                              {t.monitor.milestonesCardTitle}: {formatMilestoneSummary(obsMilestones)}
                            </span>
                          </div>
                        )}

                        {obs.rationale && (
                          <p className="text-[var(--pb-text-secondary)] leading-relaxed whitespace-pre-wrap">
                            {obs.rationale}
                          </p>
                        )}
                      </div>
                      {obs.created_at && (
                        <span className="font-mono text-[11px] text-[var(--pb-text-muted)] shrink-0">
                          {new Date(obs.created_at).toLocaleString()}
                        </span>
                      )}
                    </div>
                  );
                })}
              </div>
            )}
          </div>

          {/* Human Grading Form (Unclamped + Dynamic Dimensions) */}
          <form
            onSubmit={onSubmit}
            className="rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50/40 dark:bg-blue-950/20 p-4 space-y-3"
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2 text-[13px] font-bold text-blue-800 dark:text-blue-300">
                <UserCheck className="w-4 h-4" />
                {t.monitor.humanGradeTitle}
              </div>
              {availableHumanEvaluators.length > 0 && onChangeEvaluatorId && (
                <label className="flex items-center gap-1.5 text-[12px]">
                  <span className="text-[var(--pb-text-muted)] font-medium">
                    {t.monitor.evaluatorLabel}:
                  </span>
                  <select
                    value={selectedEvaluatorId}
                    onChange={(e) => onChangeEvaluatorId(e.target.value)}
                    className="px-2 py-1 rounded-md border border-[var(--pb-border-strong)] bg-white dark:bg-slate-900 font-mono text-[11.5px]"
                  >
                    {availableHumanEvaluators.map((ev) => (
                      <option key={ev.id} value={ev.id}>
                        {ev.id} ({ev.type})
                      </option>
                    ))}
                    <option value="human:default">human:default</option>
                  </select>
                </label>
              )}
            </div>

            {/* Dynamic Benchmark Evaluator Dimensions */}
            {activeDimensions.length > 0 && onChangeDimensionValue && (
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5 pt-1">
                {activeDimensions.map((dim) => {
                  const key = (dim.name || dim.label || '').trim();
                  if (!key) return null;
                  const kind = (dim.kind || 'number').toLowerCase();
                  const val = dimensionValues[key] ?? '';
                  const rangeHint =
                    dim.min != null || dim.max != null
                      ? ` (${dim.min ?? '…'}–${dim.max ?? '…'})`
                      : dim.unit
                        ? ` (${dim.unit})`
                        : '';
                  return (
                    <label key={key} className="flex flex-col gap-1 text-[12px]">
                      <span className="font-mono font-semibold text-[var(--pb-text-secondary)]">
                        {dim.label || key}
                        <span className="font-normal text-[var(--pb-text-muted)]">{rangeHint}</span>
                      </span>
                      {kind === 'bool' ? (
                        <select
                          value={val}
                          onChange={(e) => onChangeDimensionValue(key, e.target.value)}
                          className="px-2.5 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-white dark:bg-slate-900 font-mono text-[12px]"
                        >
                          <option value="">—</option>
                          <option value="true">true</option>
                          <option value="false">false</option>
                        </select>
                      ) : kind === 'category' && dim.categories && dim.categories.length > 0 ? (
                        <select
                          value={val}
                          onChange={(e) => onChangeDimensionValue(key, e.target.value)}
                          className="px-2.5 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-white dark:bg-slate-900 font-mono text-[12px]"
                        >
                          <option value="">—</option>
                          {dim.categories.map((cat) => (
                            <option key={cat} value={cat}>
                              {cat}
                            </option>
                          ))}
                        </select>
                      ) : kind === 'number' ? (
                        <input
                          type="number"
                          step="any"
                          value={val}
                          placeholder={
                            dim.min != null && dim.max != null
                              ? `${dim.min} .. ${dim.max}`
                              : t.monitor.optionalScorePlaceholder
                          }
                          onChange={(e) => onChangeDimensionValue(key, e.target.value)}
                          className="px-2.5 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-white dark:bg-slate-900 font-mono text-[12.5px] tabular-nums"
                        />
                      ) : (
                        <input
                          type="text"
                          value={val}
                          onChange={(e) => onChangeDimensionValue(key, e.target.value)}
                          className="px-2.5 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-white dark:bg-slate-900 text-[12.5px]"
                        />
                      )}
                    </label>
                  );
                })}
              </div>
            )}

            <div className="flex flex-wrap items-center gap-4">
              <label className="flex items-center gap-2 text-[12.5px]">
                <span className="text-[var(--pb-text-secondary)] font-medium">
                  {t.monitor.scoreLabel}:
                </span>
                <input
                  type="number"
                  step="any"
                  value={humanScoreText}
                  placeholder={t.monitor.optionalScorePlaceholder}
                  onChange={(e) => onChangeScoreText(e.target.value)}
                  className="w-28 px-2.5 py-1 rounded-md border border-[var(--pb-border-strong)] bg-white dark:bg-slate-900 font-mono text-[13px] tabular-nums"
                />
              </label>

              <div className="inline-flex items-center gap-1.5 text-[12px]">
                <span className="text-[var(--pb-text-secondary)] font-medium">
                  {t.monitor.verdictLabel}:
                </span>
                <div className="inline-flex rounded-md border border-[var(--pb-border-strong)] bg-white dark:bg-slate-900 p-0.5">
                  {(
                    [
                      { id: 'none' as const, label: t.monitor.verdictNone },
                      { id: 'pass' as const, label: t.monitor.passedLabel },
                      { id: 'fail' as const, label: t.monitor.statuses.failed },
                    ]
                  ).map((opt) => (
                    <button
                      key={opt.id}
                      type="button"
                      onClick={() => onChangeVerdict(opt.id)}
                      className={`px-2 py-0.5 rounded text-[11.5px] font-semibold transition cursor-pointer ${
                        humanVerdict === opt.id
                          ? opt.id === 'pass'
                            ? 'bg-emerald-600 text-white'
                            : opt.id === 'fail'
                              ? 'bg-amber-600 text-white'
                              : 'bg-teal-600 text-white'
                          : 'text-[var(--pb-text-muted)] hover:text-[var(--pb-text)]'
                      }`}
                    >
                      {opt.label}
                    </button>
                  ))}
                </div>
              </div>
            </div>

            <div className="flex flex-wrap items-center gap-2.5">
              <input
                value={humanRationale}
                onChange={(e) => onChangeRationale(e.target.value)}
                placeholder={t.monitor.rationalePlaceholder}
                className="flex-1 min-w-[200px] px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-white dark:bg-slate-900 text-[13px] focus:outline-none focus:border-blue-600"
              />
              <button
                type="submit"
                disabled={submittingObs}
                className="px-4 py-1.5 rounded-lg bg-blue-600 hover:bg-blue-700 disabled:opacity-50 text-white text-[12.5px] font-semibold cursor-pointer"
              >
                {submittingObs ? t.monitor.submittingScore : t.monitor.btnSubmitScore}
              </button>
            </div>

            {obsError && (
              <div className="text-[12px] text-rose-600 dark:text-rose-400">{obsError}</div>
            )}
          </form>
            </>
          )}
      </div>
    </div>
  );
};
