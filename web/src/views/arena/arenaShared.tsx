import React from 'react';
import { ArrowRight, Award, ChevronDown, ChevronUp } from 'lucide-react';
import type { ArenaNextResponse, DockKind, RevealedCandidate } from '../../types/prism';
import { DOCK_META } from '../../data/dockMeta';
import { formatNativeCost } from '../../utils/apiClient';
import { extractHarnessParamName, isHarnessParamAxis } from '../../utils/trialFormat';
import { useI18n } from '../../i18n';

export const AxesChips: React.FC<{ axes: Record<string, string> }> = ({ axes }) => {
  const entries = Object.entries(axes ?? {});
  if (entries.length === 0) return <span className="text-[var(--pb-text-muted)]">—</span>;
  return (
    <div className="flex flex-wrap gap-1.5">
      {entries.map(([k, v]) => {
        const meta = DOCK_META[k as DockKind];
        const isHarnessParam = isHarnessParamAxis(k);
        return (
          <span
            key={k}
            className={`font-mono text-[11px] px-2 py-0.5 rounded ${
              meta
                ? meta.badgeClass
                : isHarnessParam
                  ? 'bg-teal-50 dark:bg-teal-950/60 text-teal-800 dark:text-teal-300 border border-teal-200 dark:border-teal-800'
                  : 'bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)] border border-[var(--pb-border)]'
            }`}
          >
            {meta ? meta.isoPrefix : isHarnessParam ? extractHarnessParamName(k) : k}: {v}
          </span>
        );
      })}
    </div>
  );
};

export function formatArenaOutcomeLabel(
  raw: string | null | undefined,
  t: ReturnType<typeof useI18n>['t']
): string {
  switch (raw) {
    case 'a':
    case 'a_better':
      return t.arena.outcomeA;
    case 'b':
    case 'b_better':
      return t.arena.outcomeB;
    case 'tie':
      return t.arena.outcomeTie;
    case 'both_bad':
      return t.arena.outcomeBothBad;
    case 'ranking':
      return t.arena.outcomeRanking;
    default:
      return raw || '';
  }
}

export const RevealedBanner: React.FC<{
  revealed: RevealedCandidate[];
  lastOutcome: string | null;
  onNext: () => void;
}> = ({ revealed, lastOutcome, onNext }) => {
  const { t } = useI18n();
  const outcomeLabel = formatArenaOutcomeLabel(lastOutcome, t);
  return (
    <div className="rounded-xl border border-emerald-300 dark:border-emerald-700 bg-emerald-50/70 dark:bg-emerald-950/35 p-4 space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2 text-[14px] font-bold text-emerald-800 dark:text-emerald-300">
          <Award className="w-4 h-4" />
          <span>{t.arena.revealedTitle}</span>
          {outcomeLabel && (
            <span className="font-mono text-[11.5px] px-2 py-0.5 rounded bg-white dark:bg-slate-900 border border-emerald-200 dark:border-emerald-800">
              {outcomeLabel}
            </span>
          )}
        </div>
        <button
          onClick={onNext}
          className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-lg bg-blue-600 hover:bg-blue-700 text-white text-[13px] font-semibold cursor-pointer"
        >
          {t.arena.btnNextPair}
          <ArrowRight className="w-4 h-4" />
        </button>
      </div>

      <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
        {revealed.map((item) => (
          <div
            key={item.blind_id}
            className="rounded-lg bg-white dark:bg-[#111827] border border-[var(--pb-border)] p-3 space-y-2"
          >
            <div className="flex items-center justify-between gap-2 font-mono text-[12px]">
              <span className="font-bold text-[var(--pb-text)]">
                {t.arena.candidatePrefix} {item.blind_id} · {item.trial_id}
              </span>
              {(item.cost_native !== undefined || item.cost_usd !== undefined) && (
                <span className="text-[var(--pb-text-muted)] tabular-nums">
                  {formatNativeCost(item.cost_native ?? item.cost_usd, item.currency)}
                </span>
              )}
            </div>
            <AxesChips axes={item.axes} />
          </div>
        ))}
      </div>
    </div>
  );
};

export interface ArenaTaskHeaderProps {
  nextRound: ArenaNextResponse;
  isCurrentRoundPendingEval: boolean;
  showInstruction: boolean;
  onToggleInstruction: () => void;
}

export const ArenaTaskHeader: React.FC<ArenaTaskHeaderProps> = ({
  nextRound,
  isCurrentRoundPendingEval,
  showInstruction,
  onToggleInstruction,
}) => {
  const { t } = useI18n();
  return (
    <div className="surface-card rounded-xl p-4 space-y-2.5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2.5">
          <span className="font-mono text-[11px] font-semibold px-2 py-0.5 rounded bg-sky-50 dark:bg-sky-950/60 text-sky-800 dark:text-sky-300 border border-sky-200 dark:border-sky-800">
            BENCH
          </span>
          <span className="font-mono text-[14px] font-bold text-[var(--pb-text)]">
            {nextRound.task_name || nextRound.task_id}
          </span>
          <span
            className={`text-[11px] font-semibold px-2 py-0.5 rounded border ${
              isCurrentRoundPendingEval
                ? 'bg-sky-50 dark:bg-sky-950/60 text-sky-700 dark:text-sky-300 border-sky-200 dark:border-sky-800'
                : 'bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)] border-[var(--pb-border)]'
            }`}
          >
            {isCurrentRoundPendingEval
              ? t.arena.pendingEvalBadge
              : t.arena.objectiveCompareBadge}
          </span>
        </div>
        {nextRound.instruction && (
          <button
            onClick={onToggleInstruction}
            className="inline-flex items-center gap-1 text-[12.5px] font-semibold text-blue-600 dark:text-blue-400 hover:underline cursor-pointer"
          >
            {showInstruction ? (
              <>
                {t.arena.hideInstruction}
                <ChevronUp className="w-4 h-4" />
              </>
            ) : (
              <>
                {t.arena.showInstruction}
                <ChevronDown className="w-4 h-4" />
              </>
            )}
          </button>
        )}
      </div>
      {showInstruction && nextRound.instruction && (
        <pre className="rounded-lg bg-[var(--pb-surface-2)] border border-[var(--pb-border)] p-3.5 font-mono text-[12px] leading-relaxed whitespace-pre-wrap max-h-60 overflow-auto">
          {nextRound.instruction}
        </pre>
      )}
    </div>
  );
};
