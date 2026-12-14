import React, { useCallback, useEffect, useMemo, useState } from 'react';
import { CheckCircle2, ListOrdered, RefreshCw, Scale, Trophy } from 'lucide-react';
import type {
  ArenaLeaderboard,
  ArenaNextResponse,
  AssetEnvelope,
  ComparisonRecord,
  Job,
  RevealedCandidate,
  Trial,
} from '../types/prism';
import {
  getArenaLeaderboard,
  getArenaNext,
  getTrialDisplayStatus,
  listComparisons,
  submitComparison,
} from '../utils/apiClient';
import { useI18n } from '../i18n';
import { JudgeSidebarPanel } from './arena/JudgeSidebarPanel';
import { BlindMatchupPanel, type PairwiseVoteOutcome } from './arena/BlindMatchupPanel';
import { RankingMatchupPanel } from './arena/RankingMatchupPanel';
import { ArenaLeaderboardPanel } from './arena/ArenaLeaderboardPanel';

export type ArenaTab = 'pairwise' | 'ranking' | 'leaderboard';

interface ArenaViewProps {
  jobs: Job[];
  selectedJobId: string | null;
  trials: Trial[];
  modelAssets: AssetEnvelope[];
  benchmarkAssets?: AssetEnvelope[];
  onSelectJob: (jobId: string) => void;
  onComparisonSubmitted?: (jobId: string) => void;
}

export const ArenaView: React.FC<ArenaViewProps> = ({
  jobs,
  selectedJobId,
  trials,
  modelAssets,
  benchmarkAssets = [],
  onSelectJob,
  onComparisonSubmitted,
}) => {
  const { t } = useI18n();
  const job = jobs.find((j) => j.id === selectedJobId) ?? jobs[0] ?? null;

  const [tab, setTab] = useState<ArenaTab>('pairwise');
  const [taskFilter, setTaskFilter] = useState<string>('');
  const [showInstruction, setShowInstruction] = useState(false);
  const [allowRepeatRounds, setAllowRepeatRounds] = useState(false);

  const [nextRound, setNextRound] = useState<ArenaNextResponse | null>(null);
  const [loadingRound, setLoadingRound] = useState(false);
  const [roundError, setRoundError] = useState<string | null>(null);

  const [rationale, setRationale] = useState('');
  const [submittingVote, setSubmittingVote] = useState(false);
  const [revealed, setRevealed] = useState<RevealedCandidate[] | null>(null);
  const [lastOutcome, setLastOutcome] = useState<string | null>(null);
  const [rankOrder, setRankOrder] = useState<string[]>([]);

  const [leaderboard, setLeaderboard] = useState<ArenaLeaderboard | null>(null);
  const [comparisons, setComparisons] = useState<ComparisonRecord[]>([]);
  const [loadingBoard, setLoadingBoard] = useState(false);

  const pendingEvalTaskSet = useMemo(() => {
    const set = new Set<string>();
    for (const tr of trials) {
      if (tr.axes?.benchmark && getTrialDisplayStatus(tr) === 'pending_evaluation') {
        set.add(tr.axes.benchmark);
      }
    }
    return set;
  }, [trials]);

  const availableTasks = useMemo(() => {
    const uniq = Array.from(
      new Set(trials.map((tr) => tr.axes?.benchmark).filter(Boolean) as string[])
    );
    return uniq.sort((a, b) => {
      const pa = pendingEvalTaskSet.has(a) ? 0 : 1;
      const pb = pendingEvalTaskSet.has(b) ? 0 : 1;
      if (pa !== pb) return pa - pb;
      return a.localeCompare(b);
    });
  }, [trials, pendingEvalTaskSet]);

  const isCurrentRoundPendingEval = nextRound?.task_id
    ? pendingEvalTaskSet.has(nextRound.task_id)
    : false;

  const loadNextRound = useCallback(async () => {
    if (!job) return;
    if (tab !== 'pairwise' && tab !== 'ranking') return;
    setLoadingRound(true);
    setRoundError(null);
    setRevealed(null);
    setLastOutcome(null);
    setRationale('');
    try {
      const resp = await getArenaNext(
        job.id,
        tab,
        taskFilter || undefined,
        tab === 'ranking' ? 4 : 2
      );
      setNextRound(resp);
      setRankOrder(resp.candidates.map((c) => c.blind_id));
    } catch (err) {
      setNextRound(null);
      setRoundError(err instanceof Error ? err.message : t.common.loadError);
    } finally {
      setLoadingRound(false);
    }
  }, [job?.id, tab, taskFilter, t.common.loadError]);

  const loadLeaderboardData = useCallback(async () => {
    if (!job) return;
    setLoadingBoard(true);
    try {
      const [lb, hist] = await Promise.all([
        getArenaLeaderboard(job.id).catch(() => ({
          job_id: job.id,
          total_comparisons: 0,
          entries: [],
        })),
        listComparisons(job.id).catch(() => []),
      ]);
      setLeaderboard(lb);
      setComparisons(hist);
    } finally {
      setLoadingBoard(false);
    }
  }, [job?.id]);

  useEffect(() => {
    setAllowRepeatRounds(false);
  }, [tab, job?.id, taskFilter]);

  useEffect(() => {
    if (tab === 'pairwise' || tab === 'ranking') {
      void loadNextRound();
    } else {
      void loadLeaderboardData();
    }
  }, [tab, job?.id, taskFilter, loadNextRound, loadLeaderboardData]);

  const handlePairwiseVote = useCallback(
    async (outcome: PairwiseVoteOutcome) => {
      if (!job || !nextRound || nextRound.candidates.length < 2 || submittingVote || revealed) {
        return;
      }
      setSubmittingVote(true);
      setRoundError(null);
      try {
        const candA = nextRound.candidates[0];
        const candB = nextRound.candidates[1];
        const winnerMap: Record<PairwiseVoteOutcome, 'a' | 'b' | 'tie' | 'both_bad'> = {
          a_better: 'a',
          b_better: 'b',
          tie: 'tie',
          both_bad: 'both_bad',
        };
        const winner = winnerMap[outcome];
        const slotByTrialId: Record<string, string> = {};
        for (const c of nextRound.candidates) {
          if (c.trial_id) slotByTrialId[c.trial_id] = c.blind_id;
        }
        const resp = await submitComparison(
          job.id,
          {
            mode: 'pairwise',
            task_id: nextRound.task_id,
            trial_a_id: candA.trial_id,
            trial_b_id: candB.trial_id,
            winner,
            judge_kind: 'human',
            judge_id: 'webui',
            blind: true,
            rationale: rationale.trim() || undefined,
          },
          slotByTrialId
        );
        setRevealed(resp.revealed);
        setLastOutcome(winner);
        onComparisonSubmitted?.(job.id);
      } catch (err) {
        setRoundError(err instanceof Error ? err.message : t.arena.voteFailed);
      } finally {
        setSubmittingVote(false);
      }
    },
    [job, nextRound, submittingVote, revealed, rationale, onComparisonSubmitted, t.arena.voteFailed]
  );

  const moveRank = (blindId: string, delta: -1 | 1) => {
    setRankOrder((prev) => {
      const idx = prev.indexOf(blindId);
      const nextIdx = idx + delta;
      if (idx < 0 || nextIdx < 0 || nextIdx >= prev.length) return prev;
      const copy = [...prev];
      const [item] = copy.splice(idx, 1);
      copy.splice(nextIdx, 0, item);
      return copy;
    });
  };

  const setExactRank = (blindId: string, targetIdx: number) => {
    setRankOrder((prev) => {
      const idx = prev.indexOf(blindId);
      if (idx < 0 || targetIdx < 0 || targetIdx >= prev.length || idx === targetIdx) return prev;
      const copy = [...prev];
      const [item] = copy.splice(idx, 1);
      copy.splice(targetIdx, 0, item);
      return copy;
    });
  };

  const handleSubmitRanking = async () => {
    if (!job || !nextRound || rankOrder.length < 2 || submittingVote || revealed) return;
    setSubmittingVote(true);
    setRoundError(null);
    try {
      const orderedCandidates = rankOrder
        .map((bid) => nextRound.candidates.find((c) => c.blind_id === bid))
        .filter((c): c is NonNullable<typeof c> => Boolean(c));
      const slotByTrialId: Record<string, string> = {};
      for (const c of nextRound.candidates) {
        if (c.trial_id) slotByTrialId[c.trial_id] = c.blind_id;
      }
      const resp = await submitComparison(
        job.id,
        {
          mode: 'ranking',
          task_id: nextRound.task_id,
          ranking: orderedCandidates.map((c) => c.trial_id),
          judge_kind: 'human',
          judge_id: 'webui',
          blind: true,
          rationale: rationale.trim() || undefined,
        },
        slotByTrialId
      );
      setRevealed(resp.revealed);
      setLastOutcome('ranking');
      onComparisonSubmitted?.(job.id);
    } catch (err) {
      setRoundError(err instanceof Error ? err.message : t.arena.rankingSubmitFailed);
    } finally {
      setSubmittingVote(false);
    }
  };

  if (!job) {
    return (
      <div className="surface-card rounded-xl p-10 text-center text-[13.5px] text-[var(--pb-text-muted)]">
        {t.monitor.noJobs}
      </div>
    );
  }

  return (
    <div className="space-y-5">
      {/* Top Controls Bar */}
      <div className="surface-card rounded-xl p-3.5 flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2">
          {[
            { id: 'pairwise' as const, label: t.arena.tabPairwise, icon: Scale },
            { id: 'ranking' as const, label: t.arena.tabRanking, icon: ListOrdered },
            { id: 'leaderboard' as const, label: t.arena.tabLeaderboard, icon: Trophy },
          ].map((item) => {
            const Icon = item.icon;
            const active = tab === item.id;
            return (
              <button
                key={item.id}
                onClick={() => setTab(item.id)}
                className={`inline-flex items-center gap-2 px-3.5 py-2 rounded-lg text-[13px] font-semibold transition cursor-pointer ${
                  active
                    ? 'bg-blue-600 text-white'
                    : 'bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-blue-400 border border-[var(--pb-border)]'
                }`}
              >
                <Icon className="w-4 h-4" />
                {item.label}
              </button>
            );
          })}
        </div>

        <div className="flex flex-wrap items-center gap-2.5">
          <label className="flex items-center gap-1.5 text-[12.5px]">
            <span className="text-[var(--pb-text-muted)] font-medium">{t.arena.jobLabel}:</span>
            <select
              value={job.id}
              onChange={(e) => {
                setTaskFilter('');
                onSelectJob(e.target.value);
              }}
              className="px-2.5 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px] cursor-pointer"
            >
              {jobs.map((j) => (
                <option key={j.id} value={j.id}>
                  {j.name} · {j.id}
                </option>
              ))}
            </select>
          </label>

          {availableTasks.length > 1 && tab !== 'leaderboard' && (
            <label className="flex items-center gap-1.5 text-[12.5px]">
              <span className="text-[var(--pb-text-muted)] font-medium">
                {t.arena.taskFilterLabel}:
              </span>
              <select
                value={taskFilter}
                onChange={(e) => setTaskFilter(e.target.value)}
                className="px-2.5 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px] cursor-pointer"
              >
                <option value="">{t.arena.allTasks}</option>
                {availableTasks.map((tid) => (
                  <option key={tid} value={tid}>
                    {pendingEvalTaskSet.has(tid)
                      ? `${tid} [${t.monitor.statuses.pending_evaluation}]`
                      : tid}
                  </option>
                ))}
              </select>
            </label>
          )}

          <button
            onClick={() =>
              tab === 'leaderboard' ? void loadLeaderboardData() : void loadNextRound()
            }
            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[12px] font-semibold cursor-pointer"
          >
            <RefreshCw
              className={`w-3.5 h-3.5 ${loadingRound || loadingBoard ? 'animate-spin' : ''}`}
            />
            {t.common.refresh}
          </button>
        </div>
      </div>

      {/* Collapsible AI Auto-Judge (LLM-as-a-Judge) Panel */}
      <JudgeSidebarPanel
        jobId={job.id}
        taskFilter={taskFilter}
        trials={trials}
        modelAssets={modelAssets}
        benchmarkAssets={benchmarkAssets}
        onJudgeRunCompleted={() => {
          void loadLeaderboardData();
          onComparisonSubmitted?.(job.id);
        }}
      />

      {roundError && tab !== 'leaderboard' && (
        <div className="rounded-xl border border-amber-300 dark:border-amber-800 bg-amber-50 dark:bg-amber-950/40 px-4 py-3 text-[13px] text-amber-900 dark:text-amber-200">
          {roundError}
        </div>
      )}

      {(() => {
        const allPairsDone =
          (tab === 'pairwise' || tab === 'ranking') &&
          !loadingRound &&
          !revealed &&
          !allowRepeatRounds &&
          nextRound !== null &&
          nextRound.remaining_pairs === 0 &&
          (nextRound.total_comparisons ?? 0) > 0;

        if (allPairsDone && nextRound) {
          return (
            <div className="surface-card rounded-xl p-10 text-center space-y-4">
              <div className="inline-flex items-center justify-center w-12 h-12 rounded-full bg-emerald-100 dark:bg-emerald-950/60 text-emerald-600 dark:text-emerald-400">
                <CheckCircle2 className="w-6 h-6" />
              </div>
              <div className="space-y-1">
                <h3 className="text-[16px] font-bold text-[var(--pb-text)]">
                  {t.arena.allPairsCompletedTitle}
                </h3>
                <p className="text-[13px] text-[var(--pb-text-muted)]">
                  {t.arena.allPairsCompletedDesc.replace(
                    '{count}',
                    String(nextRound.total_comparisons ?? 0)
                  )}
                </p>
              </div>
              <div className="flex flex-wrap items-center justify-center gap-2.5 pt-1">
                <button
                  type="button"
                  onClick={() => setTab('leaderboard')}
                  className="inline-flex items-center gap-1.5 px-4 py-2 rounded-lg bg-blue-600 hover:bg-blue-700 text-white text-[13px] font-semibold cursor-pointer"
                >
                  <Trophy className="w-4 h-4" />
                  {t.arena.btnViewLeaderboard}
                </button>
                <button
                  type="button"
                  onClick={() => setAllowRepeatRounds(true)}
                  className="inline-flex items-center gap-1.5 px-4 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[13px] font-semibold text-[var(--pb-text)] cursor-pointer"
                >
                  <RefreshCw className="w-3.5 h-3.5" />
                  {t.arena.btnExtraRound}
                </button>
              </div>
            </div>
          );
        }

        if (tab === 'pairwise') {
          return (
            <BlindMatchupPanel
              loadingRound={loadingRound}
              nextRound={nextRound}
              isCurrentRoundPendingEval={isCurrentRoundPendingEval}
              showInstruction={showInstruction}
              onToggleInstruction={() => setShowInstruction((v) => !v)}
              revealed={revealed}
              lastOutcome={lastOutcome}
              rationale={rationale}
              onChangeRationale={setRationale}
              submittingVote={submittingVote}
              onVote={handlePairwiseVote}
              onNextRound={() => void loadNextRound()}
            />
          );
        }

        if (tab === 'ranking') {
          return (
            <RankingMatchupPanel
              loadingRound={loadingRound}
              nextRound={nextRound}
              rankOrder={rankOrder}
              isCurrentRoundPendingEval={isCurrentRoundPendingEval}
              showInstruction={showInstruction}
              onToggleInstruction={() => setShowInstruction((v) => !v)}
              revealed={revealed}
              lastOutcome={lastOutcome}
              rationale={rationale}
              onChangeRationale={setRationale}
              submittingVote={submittingVote}
              onMoveRank={moveRank}
              onSetExactRank={setExactRank}
              onSubmitRanking={handleSubmitRanking}
              onNextRound={() => void loadNextRound()}
            />
          );
        }

        return null;
      })()}

      {tab === 'leaderboard' && (
        <ArenaLeaderboardPanel
          leaderboard={leaderboard}
          comparisons={comparisons}
          loadingBoard={loadingBoard}
        />
      )}
    </div>
  );
};
