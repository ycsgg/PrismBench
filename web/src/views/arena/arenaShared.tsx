import React, { useEffect, useState } from 'react';
import { Activity, ArrowRight, Award, ChevronDown, ChevronUp, Loader2, Package } from 'lucide-react';
import type {
  ArenaCandidate,
  ArenaNextResponse,
  DockKind,
  RevealedCandidate,
  TrajectoryDigestResponse,
} from '../../types/prism';
import { DOCK_META } from '../../data/dockMeta';
import { formatNativeCost, getTrialTrajectoryDigest } from '../../utils/apiClient';
import { DeliverablePreview } from '../../components/DeliverablePreview';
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

export interface ArenaCandidateContentTabsProps {
  candidate: ArenaCandidate;
  heightClass?: string;
}

export const ArenaCandidateContentTabs: React.FC<ArenaCandidateContentTabsProps> = ({
  candidate,
  heightClass = 'h-[460px]',
}) => {
  const { t } = useI18n();
  const [activeTab, setActiveTab] = useState<'deliverables' | 'digest'>('deliverables');
  const [digestData, setDigestData] = useState<TrajectoryDigestResponse | null>(null);
  const [digestLoading, setDigestLoading] = useState(false);
  const [digestError, setDigestError] = useState<string | null>(null);
  const loadedTrialRef = React.useRef<string | null>(null);

  // Reset tab & cached digest when candidate trial changes
  useEffect(() => {
    setActiveTab('deliverables');
    setDigestData(null);
    setDigestError(null);
    setDigestLoading(false);
    loadedTrialRef.current = null;
  }, [candidate.trial_id]);

  useEffect(() => {
    if (activeTab !== 'digest' || !candidate.trial_id || loadedTrialRef.current === candidate.trial_id) {
      return;
    }
    const controller = new AbortController();
    let cancelled = false;
    setDigestLoading(true);
    setDigestError(null);
    getTrialTrajectoryDigest(candidate.trial_id, controller.signal)
      .then((res) => {
        if (!cancelled) {
          loadedTrialRef.current = candidate.trial_id;
          setDigestData(res);
        }
      })
      .catch((err) => {
        if (!cancelled) {
          setDigestError(err instanceof Error ? err.message : t.common.loadError);
        }
      })
      .finally(() => {
        if (!cancelled) setDigestLoading(false);
      });
    return () => {
      cancelled = true;
      controller.abort();
    };
  }, [activeTab, candidate.trial_id, t.common.loadError]);

  const digestText =
    digestData?.digest ||
    digestData?.markdown ||
    digestData?.summary ||
    digestData?.text ||
    '';

  return (
    <div className="space-y-2.5">
      <div className="inline-flex items-center p-0.5 rounded-lg bg-[var(--pb-surface-2)] border border-[var(--pb-border)] text-[11.5px]">
        <button
          type="button"
          onClick={() => setActiveTab('deliverables')}
          className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md font-semibold transition cursor-pointer ${
            activeTab === 'deliverables'
              ? 'bg-blue-600 text-white'
              : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
          }`}
        >
          <Package className="w-3.5 h-3.5" />
          <span>
            {t.arena.tabDeliverables} ({candidate.deliverables.length})
          </span>
        </button>
        <button
          type="button"
          onClick={() => setActiveTab('digest')}
          className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md font-semibold transition cursor-pointer ${
            activeTab === 'digest'
              ? 'bg-indigo-600 text-white'
              : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
          }`}
        >
          <Activity className="w-3.5 h-3.5" />
          <span>{t.arena.tabTrajectoryDigest}</span>
        </button>
      </div>

      {activeTab === 'deliverables' ? (
        <DeliverablePreview deliverables={candidate.deliverables} heightClass={heightClass} />
      ) : (
        <div
          className={`${heightClass} rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3.5 overflow-auto`}
        >
          {digestLoading ? (
            <div className="h-full flex items-center justify-center gap-2 text-[12.5px] text-[var(--pb-text-muted)]">
              <Loader2 className="w-4 h-4 animate-spin" />
              <span>{t.arena.loadingTrajectoryDigest}</span>
            </div>
          ) : digestError ? (
            <div className="rounded-lg border border-amber-300 dark:border-amber-800 bg-amber-50 dark:bg-amber-950/40 px-3 py-2.5 text-[12px] text-amber-800 dark:text-amber-200">
              {digestError}
            </div>
          ) : digestText ? (
            <div className="space-y-2">
              {digestData?.source && (
                <div className="flex items-center justify-between gap-2 pb-2 border-b border-[var(--pb-border)] font-mono text-[11px] text-[var(--pb-text-muted)]">
                  <span>source: {digestData.source}</span>
                  {(digestData.turns != null || digestData.tool_calls != null) && (
                    <span>
                      {digestData.turns != null ? `${digestData.turns}t` : ''}
                      {digestData.tool_calls != null ? ` · ${digestData.tool_calls} tools` : ''}
                      {digestData.net_requests != null ? ` · ${digestData.net_requests} net` : ''}
                    </span>
                  )}
                </div>
              )}
              <pre className="font-mono text-[12px] leading-relaxed whitespace-pre-wrap break-words text-[var(--pb-text-secondary)]">
                {digestText}
              </pre>
            </div>
          ) : (
            <div className="h-full flex items-center justify-center text-[12.5px] text-[var(--pb-text-muted)]">
              {t.arena.noTrajectoryDigest}
            </div>
          )}
        </div>
      )}
    </div>
  );
};
