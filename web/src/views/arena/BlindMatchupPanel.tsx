import React, { useEffect } from 'react';
import type { ArenaNextResponse, RevealedCandidate } from '../../types/prism';
import { DeliverablePreview } from '../../components/DeliverablePreview';
import { useI18n } from '../../i18n';
import { ArenaTaskHeader, RevealedBanner } from './arenaShared';

export type PairwiseVoteOutcome = 'a_better' | 'b_better' | 'tie' | 'both_bad';

export interface BlindMatchupPanelProps {
  loadingRound: boolean;
  nextRound: ArenaNextResponse | null;
  isCurrentRoundPendingEval: boolean;
  showInstruction: boolean;
  onToggleInstruction: () => void;
  revealed: RevealedCandidate[] | null;
  lastOutcome: string | null;
  rationale: string;
  onChangeRationale: (value: string) => void;
  submittingVote: boolean;
  onVote: (outcome: PairwiseVoteOutcome) => Promise<void>;
  onNextRound: () => void;
}

export const BlindMatchupPanel: React.FC<BlindMatchupPanelProps> = ({
  loadingRound,
  nextRound,
  isCurrentRoundPendingEval,
  showInstruction,
  onToggleInstruction,
  revealed,
  lastOutcome,
  rationale,
  onChangeRationale,
  submittingVote,
  onVote,
  onNextRound,
}) => {
  const { t } = useI18n();

  // Keyboard shortcuts 1/2/3/4 for Blind 1v1 when not typing in an input
  useEffect(() => {
    if (revealed || !nextRound || nextRound.candidates.length < 2) return;
    const onKeyDown = (e: KeyboardEvent) => {
      const target = e.target as HTMLElement | null;
      if (
        target &&
        (target.tagName === 'INPUT' ||
          target.tagName === 'TEXTAREA' ||
          target.tagName === 'SELECT')
      ) {
        return;
      }
      if (e.key === '1') void onVote('a_better');
      else if (e.key === '2') void onVote('tie');
      else if (e.key === '3') void onVote('both_bad');
      else if (e.key === '4') void onVote('b_better');
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [revealed, nextRound, onVote]);

  if (loadingRound) {
    return (
      <div className="surface-card rounded-xl p-10 text-center text-[13px] text-[var(--pb-text-muted)]">
        {t.arena.loadingCandidates}
      </div>
    );
  }

  if (!nextRound || nextRound.candidates.length < 2) {
    return (
      <div className="surface-card rounded-xl p-10 text-center text-[13.5px] text-[var(--pb-text-muted)]">
        {nextRound?.message || t.arena.noMorePairs}
      </div>
    );
  }

  return (
    <div className="space-y-4">
      <ArenaTaskHeader
        nextRound={nextRound}
        isCurrentRoundPendingEval={isCurrentRoundPendingEval}
        showInstruction={showInstruction}
        onToggleInstruction={onToggleInstruction}
      />

      {revealed && (
        <RevealedBanner revealed={revealed} lastOutcome={lastOutcome} onNext={onNextRound} />
      )}

      {/* Candidate A vs Candidate B Side-by-Side */}
      <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
        {nextRound.candidates.slice(0, 2).map((cand, idx) => (
          <div key={cand.blind_id} className="surface-card rounded-xl p-4 space-y-3">
            <div className="flex items-center justify-between gap-2 pb-2.5 border-b border-[var(--pb-border)]">
              <span className="inline-flex items-center gap-2 text-[14px] font-bold text-[var(--pb-text)]">
                <span
                  className={`w-6 h-6 rounded-md inline-flex items-center justify-center font-mono text-[12px] text-white ${
                    idx === 0 ? 'bg-blue-600' : 'bg-emerald-600'
                  }`}
                >
                  {cand.blind_id}
                </span>
                {t.arena.candidatePrefix} {cand.blind_id}
              </span>
              <span className="font-mono text-[11.5px] text-[var(--pb-text-muted)]">
                {cand.deliverables.length} deliverables
              </span>
            </div>
            <DeliverablePreview deliverables={cand.deliverables} heightClass="h-[460px]" />
          </div>
        ))}
      </div>

      {/* Sticky Bottom Voting Bar */}
      {!revealed && (
        <div className="sticky bottom-3 z-20 surface-card rounded-xl p-4 shadow-md border-blue-200 dark:border-blue-800 space-y-3">
          <input
            value={rationale}
            onChange={(e) => onChangeRationale(e.target.value)}
            placeholder={t.arena.rationalePlaceholder}
            className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[13px] focus:outline-none focus:border-blue-600"
          />
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-2.5">
            <button
              disabled={submittingVote}
              onClick={() => void onVote('a_better')}
              className="py-2.5 px-3 rounded-lg bg-blue-600 hover:bg-blue-700 disabled:opacity-50 text-white text-[13px] font-semibold transition cursor-pointer"
            >
              {t.arena.btnABetter}
            </button>
            <button
              disabled={submittingVote}
              onClick={() => void onVote('tie')}
              className="py-2.5 px-3 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] hover:border-blue-500 disabled:opacity-50 text-[var(--pb-text)] text-[13px] font-semibold transition cursor-pointer"
            >
              {t.arena.btnTie}
            </button>
            <button
              disabled={submittingVote}
              onClick={() => void onVote('both_bad')}
              className="py-2.5 px-3 rounded-lg border border-rose-200 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/40 hover:bg-rose-100 disabled:opacity-50 text-rose-700 dark:text-rose-300 text-[13px] font-semibold transition cursor-pointer"
            >
              {t.arena.btnBothBad}
            </button>
            <button
              disabled={submittingVote}
              onClick={() => void onVote('b_better')}
              className="py-2.5 px-3 rounded-lg bg-emerald-600 hover:bg-emerald-700 disabled:opacity-50 text-white text-[13px] font-semibold transition cursor-pointer"
            >
              {t.arena.btnBBetter}
            </button>
          </div>
        </div>
      )}
    </div>
  );
};
