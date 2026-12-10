import React from 'react';
import { ExternalLink, Package, UserCheck, X } from 'lucide-react';
import type { Deliverable, Observation, Trial } from '../../types/prism';
import { DeliverablePreview } from '../../components/DeliverablePreview';
import { useI18n } from '../../i18n';

export interface TrialDeliverablesPanelProps {
  trial: Trial;
  deliverables: Deliverable[];
  observations: Observation[];
  loading: boolean;
  humanScore: number;
  humanPassed: boolean;
  humanRationale: string;
  submittingObs: boolean;
  obsError: string | null;
  onChangeScore: (v: number) => void;
  onChangePassed: (v: boolean) => void;
  onChangeRationale: (v: string) => void;
  onSubmit: (e: React.FormEvent) => void;
  onJumpAnalytics: () => void;
  onClose?: () => void;
  frameless?: boolean;
}

export const TrialDeliverablesPanel: React.FC<TrialDeliverablesPanelProps> = ({
  trial,
  deliverables,
  observations,
  loading,
  humanScore,
  humanPassed,
  humanRationale,
  submittingObs,
  obsError,
  onChangeScore,
  onChangePassed,
  onChangeRationale,
  onSubmit,
  onJumpAnalytics,
  onClose,
  frameless = false,
}) => {
  const { t } = useI18n();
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

      {loading ? (
        <div className="p-6 text-center text-[13px] text-[var(--pb-text-muted)]">
          {t.common.loading}
        </div>
      ) : (
        <div className="space-y-5">
          <div className="space-y-2">
            <h4 className="text-[13px] font-bold text-[var(--pb-text)]">
              {t.monitor.deliverablesTitle} ({deliverables.length})
            </h4>
            <DeliverablePreview deliverables={deliverables} heightClass="h-[360px]" />
          </div>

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
                {observations.map((obs) => (
                  <div
                    key={obs.id}
                    className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3 flex flex-wrap items-start justify-between gap-2 text-[12.5px]"
                  >
                    <div className="space-y-1">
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
                        <span className="font-bold tabular-nums">
                          score={obs.score.toFixed(2)}
                        </span>
                        <span
                          className={`px-2 py-0.5 rounded text-[11px] font-semibold ${
                            obs.passed
                              ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300'
                              : 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300'
                          }`}
                        >
                          {obs.passed ? 'PASSED' : 'FAILED'}
                        </span>
                      </div>
                      {obs.rationale && (
                        <p className="text-[var(--pb-text-secondary)] leading-relaxed">
                          {obs.rationale}
                        </p>
                      )}
                    </div>
                    {obs.created_at && (
                      <span className="font-mono text-[11px] text-[var(--pb-text-muted)]">
                        {new Date(obs.created_at).toLocaleString()}
                      </span>
                    )}
                  </div>
                ))}
              </div>
            )}
          </div>

          <form
            onSubmit={onSubmit}
            className="rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50/40 dark:bg-blue-950/20 p-4 space-y-3"
          >
            <div className="flex items-center gap-2 text-[13px] font-bold text-blue-800 dark:text-blue-300">
              <UserCheck className="w-4 h-4" />
              {t.monitor.humanGradeTitle}
            </div>
            <div className="flex flex-wrap items-center gap-4">
              <label className="flex items-center gap-2 text-[12.5px]">
                <span className="text-[var(--pb-text-secondary)] font-medium">
                  {t.monitor.scoreLabel}:
                </span>
                <input
                  type="number"
                  min={0}
                  max={1}
                  step={0.05}
                  value={humanScore}
                  onChange={(e) => onChangeScore(Number(e.target.value))}
                  className="w-24 px-2.5 py-1 rounded-md border border-[var(--pb-border-strong)] bg-white dark:bg-slate-900 font-mono text-[13px] tabular-nums"
                />
              </label>

              <label className="inline-flex items-center gap-2 text-[12.5px] font-medium cursor-pointer select-none">
                <input
                  type="checkbox"
                  checked={humanPassed}
                  onChange={(e) => onChangePassed(e.target.checked)}
                  className="rounded border-blue-400 text-blue-600 focus:ring-blue-500"
                />
                <span>{t.monitor.passedLabel}</span>
              </label>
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
        </div>
      )}
    </div>
  );
};
