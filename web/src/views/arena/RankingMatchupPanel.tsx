import React from 'react';
import { ArrowDown, ArrowUp } from 'lucide-react';
import type { ArenaNextResponse, RevealedCandidate } from '../../types/prism';
import { DeliverablePreview } from '../../components/DeliverablePreview';
import { useI18n } from '../../i18n';
import { ArenaTaskHeader, RevealedBanner } from './arenaShared';

export interface RankingMatchupPanelProps {
  loadingRound: boolean;
  nextRound: ArenaNextResponse | null;
  rankOrder: string[];
  isCurrentRoundPendingEval: boolean;
  showInstruction: boolean;
  onToggleInstruction: () => void;
  revealed: RevealedCandidate[] | null;
  lastOutcome: string | null;
  rationale: string;
  onChangeRationale: (value: string) => void;
  submittingVote: boolean;
  onMoveRank: (blindId: string, delta: -1 | 1) => void;
  onSetExactRank: (blindId: string, targetIdx: number) => void;
  onSubmitRanking: () => Promise<void>;
  onNextRound: () => void;
}

export const RankingMatchupPanel: React.FC<RankingMatchupPanelProps> = ({
  loadingRound,
  nextRound,
  rankOrder,
  isCurrentRoundPendingEval,
  showInstruction,
  onToggleInstruction,
  revealed,
  lastOutcome,
  rationale,
  onChangeRationale,
  submittingVote,
  onMoveRank,
  onSetExactRank,
  onSubmitRanking,
  onNextRound,
}) => {
  const { t } = useI18n();

  const orderedRankingCandidates = nextRound
    ? rankOrder
        .map((bid) => nextRound.candidates.find((c) => c.blind_id === bid))
        .filter((c): c is NonNullable<typeof c> => Boolean(c))
    : [];

  if (loadingRound) {
    return (
      <div className="surface-card rounded-xl p-10 text-center text-[13px] text-[var(--pb-text-muted)]">
        {t.arena.loadingCandidates}
      </div>
    );
  }

  if (!nextRound || orderedRankingCandidates.length < 2) {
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

      <div className="grid grid-cols-1 xl:grid-cols-2 gap-4">
        {orderedRankingCandidates.map((cand, rankIdx) => (
          <div key={cand.blind_id} className="surface-card rounded-xl p-4 space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-2 pb-2.5 border-b border-[var(--pb-border)]">
              <div className="flex items-center gap-2">
                <span className="font-mono text-[12px] font-bold px-2 py-0.5 rounded bg-blue-600 text-white">
                  #{rankIdx + 1}
                </span>
                <span className="text-[14px] font-bold">
                  {t.arena.candidatePrefix} {cand.blind_id}
                </span>
              </div>

              {!revealed && (
                <div className="flex items-center gap-1.5">
                  {orderedRankingCandidates.map((_, btnIdx) => (
                    <button
                      key={btnIdx}
                      type="button"
                      onClick={() => onSetExactRank(cand.blind_id, btnIdx)}
                      className={`w-7 h-7 rounded font-mono text-[11.5px] font-semibold border cursor-pointer transition ${
                        btnIdx === rankIdx
                          ? 'bg-blue-600 text-white border-blue-600'
                          : 'bg-[var(--pb-surface-2)] border-[var(--pb-border)] text-[var(--pb-text-secondary)] hover:border-blue-400'
                      }`}
                    >
                      #{btnIdx + 1}
                    </button>
                  ))}
                  <button
                    type="button"
                    disabled={rankIdx === 0}
                    onClick={() => onMoveRank(cand.blind_id, -1)}
                    title={t.arena.btnMoveUp}
                    className="p-1.5 rounded border border-[var(--pb-border)] bg-[var(--pb-surface-2)] hover:border-blue-400 disabled:opacity-35 cursor-pointer"
                  >
                    <ArrowUp className="w-3.5 h-3.5" />
                  </button>
                  <button
                    type="button"
                    disabled={rankIdx === orderedRankingCandidates.length - 1}
                    onClick={() => onMoveRank(cand.blind_id, 1)}
                    title={t.arena.btnMoveDown}
                    className="p-1.5 rounded border border-[var(--pb-border)] bg-[var(--pb-surface-2)] hover:border-blue-400 disabled:opacity-35 cursor-pointer"
                  >
                    <ArrowDown className="w-3.5 h-3.5" />
                  </button>
                </div>
              )}
            </div>

            <DeliverablePreview deliverables={cand.deliverables} heightClass="h-[340px]" />
          </div>
        ))}
      </div>

      {!revealed && (
        <div className="sticky bottom-3 z-20 surface-card rounded-xl p-4 shadow-md border-blue-200 dark:border-blue-800 flex flex-wrap items-center gap-3">
          <input
            value={rationale}
            onChange={(e) => onChangeRationale(e.target.value)}
            placeholder={t.arena.rationalePlaceholder}
            className="flex-1 min-w-[220px] px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[13px] focus:outline-none focus:border-blue-600"
          />
          <div className="font-mono text-[12px] text-[var(--pb-text-muted)]">
            {rankOrder.map((b, i) => `#${i + 1} ${b}`).join(' > ')}
          </div>
          <button
            disabled={submittingVote}
            onClick={() => void onSubmitRanking()}
            className="px-5 py-2 rounded-lg bg-blue-600 hover:bg-blue-700 disabled:opacity-50 text-white text-[13px] font-semibold cursor-pointer"
          >
            {t.arena.btnSubmitRanking}
          </button>
        </div>
      )}
    </div>
  );
};
