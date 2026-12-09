import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  ArrowDown,
  ArrowRight,
  ArrowUp,
  Award,
  Bot,
  ChevronDown,
  ChevronUp,
  ListOrdered,
  Play,
  RefreshCw,
  Scale,
  Trophy,
} from 'lucide-react';
import type {
  ArenaLeaderboard,
  ArenaNextResponse,
  AssetEnvelope,
  ComparisonRecord,
  DockKind,
  Job,
  JudgeRun,
  RevealedCandidate,
  Trial,
} from '../types/prism';
import { DOCK_META } from '../data/dockMeta';
import {
  formatNativeCost,
  getArenaLeaderboard,
  getArenaNext,
  getTrialDisplayStatus,
  listComparisons,
  listJudgeRuns,
  startPairwiseJudge,
  startRubricJudge,
  submitComparison,
} from '../utils/apiClient';
import { DeliverablePreview } from '../components/DeliverablePreview';
import { NumericInput } from '../components/NumericInput';
import { useI18n } from '../i18n';

export type ArenaTab = 'pairwise' | 'ranking' | 'leaderboard';

interface ArenaViewProps {
  jobs: Job[];
  selectedJobId: string | null;
  trials: Trial[];
  modelAssets: AssetEnvelope[];
  onSelectJob: (jobId: string) => void;
}

export const ArenaView: React.FC<ArenaViewProps> = ({
  jobs,
  selectedJobId,
  trials,
  modelAssets,
  onSelectJob,
}) => {
  const { t } = useI18n();
  const job = jobs.find((j) => j.id === selectedJobId) ?? jobs[0] ?? null;

  const [tab, setTab] = useState<ArenaTab>('pairwise');
  const [taskFilter, setTaskFilter] = useState<string>('');
  const [showInstruction, setShowInstruction] = useState(false);

  const [nextRound, setNextRound] = useState<ArenaNextResponse | null>(null);
  const [loadingRound, setLoadingRound] = useState(false);
  const [roundError, setRoundError] = useState<string | null>(null);

  const [rationale, setRationale] = useState('');
  const [submittingVote, setSubmittingVote] = useState(false);
  const [revealed, setRevealed] = useState<RevealedCandidate[] | null>(null);
  const [lastOutcome, setLastOutcome] = useState<string | null>(null);

  // Ranking order state (array of blind_ids in rank order #1..#N)
  const [rankOrder, setRankOrder] = useState<string[]>([]);

  // Leaderboard + history state
  const [leaderboard, setLeaderboard] = useState<ArenaLeaderboard | null>(null);
  const [comparisons, setComparisons] = useState<ComparisonRecord[]>([]);
  const [loadingBoard, setLoadingBoard] = useState(false);

  // LLM-as-a-Judge panel state
  const [judgeOpen, setJudgeOpen] = useState(false);
  const [judgeModelId, setJudgeModelId] = useState<string>('');
  const [judgeMode, setJudgeMode] = useState<'rubric' | 'pairwise'>('pairwise');
  const [judgeRubric, setJudgeRubric] = useState('');
  const [judgeMaxPairs, setJudgeMaxPairs] = useState<number>(10);
  const [judgePositionSwap, setJudgePositionSwap] = useState<boolean>(true);
  const [startingJudge, setStartingJudge] = useState(false);
  const [judgeError, setJudgeError] = useState<string | null>(null);
  const [judgeRuns, setJudgeRuns] = useState<JudgeRun[]>([]);
  const prevRunningJudgeCountRef = useRef<number>(0);

  const effectiveJudgeModelId =
    judgeModelId && modelAssets.some((m) => m.id === judgeModelId)
      ? judgeModelId
      : modelAssets[0]?.id ?? '';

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
    if (tab === 'pairwise' || tab === 'ranking') {
      void loadNextRound();
    } else {
      void loadLeaderboardData();
    }
  }, [tab, job?.id, taskFilter, loadNextRound, loadLeaderboardData]);

  // Load & poll LLM-as-a-Judge runs every 2s while any run is active
  const fetchJudgeRuns = useCallback(async () => {
    if (!job) {
      setJudgeRuns([]);
      return;
    }
    try {
      const runs = await listJudgeRuns(job.id);
      setJudgeRuns(runs);
      const runningNow = runs.filter((r) => r.status === 'running').length;
      if (prevRunningJudgeCountRef.current > 0 && runningNow === 0) {
        // A judge run just completed -> auto-refresh leaderboard & comparisons
        void loadLeaderboardData();
      }
      prevRunningJudgeCountRef.current = runningNow;
    } catch {
      // ignore transient errors
    }
  }, [job?.id, loadLeaderboardData]);

  useEffect(() => {
    prevRunningJudgeCountRef.current = 0;
    void fetchJudgeRuns();
  }, [fetchJudgeRuns]);

  const hasRunningJudge = useMemo(
    () => judgeRuns.some((r) => r.status === 'running'),
    [judgeRuns]
  );

  useEffect(() => {
    if (!hasRunningJudge || !job) return;
    const timer = window.setInterval(() => {
      void fetchJudgeRuns();
    }, 2000);
    return () => window.clearInterval(timer);
  }, [hasRunningJudge, job?.id, fetchJudgeRuns]);

  const handleStartJudge = async () => {
    if (!job || !effectiveJudgeModelId) return;
    setStartingJudge(true);
    setJudgeError(null);
    try {
      const created =
        judgeMode === 'rubric'
          ? await startRubricJudge(job.id, {
              judge_model_id: effectiveJudgeModelId,
              task_id: taskFilter || undefined,
              rubric: judgeRubric.trim() || undefined,
              skip_existing: false,
            })
          : await startPairwiseJudge(job.id, {
              judge_model_id: effectiveJudgeModelId,
              task_id: taskFilter || undefined,
              rubric: judgeRubric.trim() || undefined,
              max_pairs: Math.max(1, judgeMaxPairs),
              position_swap: judgePositionSwap,
              prioritize_subjective: true,
            });
      setJudgeRuns((prev) => [created, ...prev.filter((r) => r.id !== created.id)]);
      prevRunningJudgeCountRef.current = Math.max(prevRunningJudgeCountRef.current, 1);
    } catch (err) {
      setJudgeError(err instanceof Error ? err.message : t.common.loadError);
    } finally {
      setStartingJudge(false);
    }
  };

  const handlePairwiseVote = useCallback(
    async (outcome: 'a_better' | 'b_better' | 'tie' | 'both_bad') => {
      if (!job || !nextRound || nextRound.candidates.length < 2 || submittingVote || revealed) {
        return;
      }
      setSubmittingVote(true);
      setRoundError(null);
      try {
        const candA = nextRound.candidates[0];
        const candB = nextRound.candidates[1];
        const winnerMap: Record<'a_better' | 'b_better' | 'tie' | 'both_bad', 'a' | 'b' | 'tie' | 'both_bad'> = {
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
      } catch (err) {
        setRoundError(err instanceof Error ? err.message : 'Vote failed');
      } finally {
        setSubmittingVote(false);
      }
    },
    [job, nextRound, submittingVote, revealed, rationale]
  );

  // Keyboard shortcuts 1/2/3/4 for Blind 1v1 when not typing in an input
  useEffect(() => {
    if (tab !== 'pairwise' || revealed || !nextRound || nextRound.candidates.length < 2) return;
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
      if (e.key === '1') void handlePairwiseVote('a_better');
      else if (e.key === '2') void handlePairwiseVote('tie');
      else if (e.key === '3') void handlePairwiseVote('both_bad');
      else if (e.key === '4') void handlePairwiseVote('b_better');
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [tab, revealed, nextRound, handlePairwiseVote]);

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
    } catch (err) {
      setRoundError(err instanceof Error ? err.message : 'Ranking submit failed');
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

  const orderedRankingCandidates =
    tab === 'ranking' && nextRound
      ? rankOrder
          .map((bid) => nextRound.candidates.find((c) => c.blind_id === bid))
          .filter((c): c is NonNullable<typeof c> => Boolean(c))
      : [];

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
      <div className="surface-card rounded-xl overflow-hidden">
        <button
          type="button"
          onClick={() => setJudgeOpen((v) => !v)}
          className="w-full px-4 py-3 bg-[var(--pb-surface-2)] hover:bg-[var(--pb-surface)] flex flex-wrap items-center justify-between gap-3 text-left transition cursor-pointer"
        >
          <div className="flex flex-wrap items-center gap-2.5">
            <Bot className="w-4 h-4 text-indigo-600 dark:text-indigo-400 shrink-0" />
            <span className="text-[13.5px] font-bold text-[var(--pb-text)]">
              {t.arena.llmJudgeTitle}
            </span>
            {judgeRuns.slice(0, 3).map((run) => {
              const isRun = run.status === 'running';
              const isFail = run.status === 'failed';
              return (
                <span
                  key={run.id}
                  className={`inline-flex items-center gap-1.5 px-2 py-0.5 rounded font-mono text-[11px] font-semibold border tabular-nums ${
                    isRun
                      ? 'bg-indigo-50 dark:bg-indigo-950/60 border-indigo-200 dark:border-indigo-800 text-indigo-700 dark:text-indigo-300'
                      : isFail
                        ? 'bg-rose-50 dark:bg-rose-950/60 border-rose-200 dark:border-rose-800 text-rose-700 dark:text-rose-300'
                        : 'bg-emerald-50 dark:bg-emerald-950/60 border-emerald-200 dark:border-emerald-800 text-emerald-700 dark:text-emerald-300'
                  }`}
                >
                  {isRun && (
                    <span className="w-1.5 h-1.5 rounded-full bg-indigo-600 animate-pulse" />
                  )}
                  <span>{run.kind}</span>
                  <span>
                    {isRun
                      ? `${t.arena.judgeRunning} ${run.completed}/${run.total}`
                      : isFail
                        ? `${t.arena.judgeFailed} ${run.completed}/${run.total}`
                        : `${t.arena.judgeCompleted} ${run.completed}/${run.total}`}
                  </span>
                </span>
              );
            })}
          </div>
          <span className="text-[var(--pb-text-muted)]">
            {judgeOpen ? <ChevronUp className="w-4 h-4" /> : <ChevronDown className="w-4 h-4" />}
          </span>
        </button>

        {judgeOpen && (
          <div className="p-4 border-t border-[var(--pb-border)] space-y-3">
            {modelAssets.length === 0 ? (
              <div className="text-[12.5px] text-[var(--pb-text-muted)]">
                {t.arena.noModelsForJudge}
              </div>
            ) : (
              <>
                <div className="flex flex-wrap items-center gap-3 text-[12.5px]">
                  <label className="flex items-center gap-1.5">
                    <span className="font-semibold text-[var(--pb-text-muted)]">
                      {t.arena.judgeModelLabel}:
                    </span>
                    <select
                      value={effectiveJudgeModelId}
                      onChange={(e) => setJudgeModelId(e.target.value)}
                      className="px-2.5 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px] cursor-pointer"
                    >
                      {modelAssets.map((m) => (
                        <option key={m.id} value={m.id}>
                          {m.name} ({m.id})
                        </option>
                      ))}
                    </select>
                  </label>

                  <div className="inline-flex items-center rounded-lg p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)]">
                    <button
                      type="button"
                      onClick={() => setJudgeMode('rubric')}
                      className={`px-2.5 py-1 rounded-md text-[12px] font-semibold transition cursor-pointer ${
                        judgeMode === 'rubric'
                          ? 'bg-indigo-600 text-white'
                          : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                      }`}
                    >
                      {t.arena.judgeModeRubric}
                    </button>
                    <button
                      type="button"
                      onClick={() => setJudgeMode('pairwise')}
                      className={`px-2.5 py-1 rounded-md text-[12px] font-semibold transition cursor-pointer ${
                        judgeMode === 'pairwise'
                          ? 'bg-indigo-600 text-white'
                          : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                      }`}
                    >
                      {t.arena.judgeModePairwise}
                    </button>
                  </div>

                  {judgeMode === 'pairwise' && (
                    <>
                      <label className="flex items-center gap-1.5">
                        <span className="text-[var(--pb-text-muted)]">
                          {t.arena.judgeMaxPairsLabel}:
                        </span>
                        <div className="w-20">
                          <NumericInput
                            min={1}
                            max={200}
                            value={judgeMaxPairs}
                            onChange={setJudgeMaxPairs}
                          />
                        </div>
                      </label>

                      <label className="inline-flex items-center gap-1.5 text-[12px] font-medium text-[var(--pb-text-secondary)] cursor-pointer select-none">
                        <input
                          type="checkbox"
                          checked={judgePositionSwap}
                          onChange={(e) => setJudgePositionSwap(e.target.checked)}
                          className="rounded border-indigo-400 text-indigo-600 focus:ring-indigo-500"
                        />
                        <span>{t.arena.judgePositionSwap}</span>
                      </label>
                    </>
                  )}
                </div>

                <div className="flex flex-wrap items-center gap-2.5">
                  <input
                    type="text"
                    value={judgeRubric}
                    onChange={(e) => setJudgeRubric(e.target.value)}
                    placeholder={t.arena.judgeRubricPlaceholder}
                    className="flex-1 min-w-[240px] px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[12.5px] focus:outline-none focus:border-indigo-600"
                  />
                  <button
                    type="button"
                    disabled={startingJudge || !effectiveJudgeModelId}
                    onClick={() => void handleStartJudge()}
                    className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-lg bg-indigo-600 hover:bg-indigo-700 disabled:opacity-50 text-white text-[12.5px] font-semibold cursor-pointer shrink-0"
                  >
                    <Play className="w-3.5 h-3.5" />
                    {startingJudge ? t.arena.startingJudge : t.arena.btnStartJudge}
                  </button>
                </div>

                {judgeError && (
                  <div className="rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 px-3 py-2 text-[12px] text-rose-700 dark:text-rose-300">
                    {judgeError}
                  </div>
                )}
              </>
            )}
          </div>
        )}
      </div>

      {roundError && tab !== 'leaderboard' && (
        <div className="rounded-xl border border-amber-300 dark:border-amber-800 bg-amber-50 dark:bg-amber-950/40 px-4 py-3 text-[13px] text-amber-900 dark:text-amber-200">
          {roundError}
        </div>
      )}

      {/* ================================================================= */}
      {/* TAB 1: BLIND 1v1 PAIRWISE                                         */}
      {/* ================================================================= */}
      {tab === 'pairwise' && (
        <div className="space-y-4">
          {loadingRound ? (
            <div className="surface-card rounded-xl p-10 text-center text-[13px] text-[var(--pb-text-muted)]">
              {t.arena.loadingCandidates}
            </div>
          ) : !nextRound || nextRound.candidates.length < 2 ? (
            <div className="surface-card rounded-xl p-10 text-center text-[13.5px] text-[var(--pb-text-muted)]">
              {nextRound?.message || t.arena.noMorePairs}
            </div>
          ) : (
            <>
              {/* Task Header + Collapsible Instruction */}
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
                      onClick={() => setShowInstruction((v) => !v)}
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

              {/* Revealed Identities Banner (only after voting) */}
              {revealed && (
                <RevealedBanner
                  revealed={revealed}
                  lastOutcome={lastOutcome}
                  onNext={() => void loadNextRound()}
                />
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
                    onChange={(e) => setRationale(e.target.value)}
                    placeholder={t.arena.rationalePlaceholder}
                    className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[13px] focus:outline-none focus:border-blue-600"
                  />
                  <div className="grid grid-cols-2 sm:grid-cols-4 gap-2.5">
                    <button
                      disabled={submittingVote}
                      onClick={() => void handlePairwiseVote('a_better')}
                      className="py-2.5 px-3 rounded-lg bg-blue-600 hover:bg-blue-700 disabled:opacity-50 text-white text-[13px] font-semibold transition cursor-pointer"
                    >
                      {t.arena.btnABetter}
                    </button>
                    <button
                      disabled={submittingVote}
                      onClick={() => void handlePairwiseVote('tie')}
                      className="py-2.5 px-3 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] hover:border-blue-500 disabled:opacity-50 text-[var(--pb-text)] text-[13px] font-semibold transition cursor-pointer"
                    >
                      {t.arena.btnTie}
                    </button>
                    <button
                      disabled={submittingVote}
                      onClick={() => void handlePairwiseVote('both_bad')}
                      className="py-2.5 px-3 rounded-lg border border-rose-200 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/40 hover:bg-rose-100 disabled:opacity-50 text-rose-700 dark:text-rose-300 text-[13px] font-semibold transition cursor-pointer"
                    >
                      {t.arena.btnBothBad}
                    </button>
                    <button
                      disabled={submittingVote}
                      onClick={() => void handlePairwiseVote('b_better')}
                      className="py-2.5 px-3 rounded-lg bg-emerald-600 hover:bg-emerald-700 disabled:opacity-50 text-white text-[13px] font-semibold transition cursor-pointer"
                    >
                      {t.arena.btnBBetter}
                    </button>
                  </div>
                </div>
              )}
            </>
          )}
        </div>
      )}

      {/* ================================================================= */}
      {/* TAB 2: MULTI-CANDIDATE RANKING                                    */}
      {/* ================================================================= */}
      {tab === 'ranking' && (
        <div className="space-y-4">
          {loadingRound ? (
            <div className="surface-card rounded-xl p-10 text-center text-[13px] text-[var(--pb-text-muted)]">
              {t.arena.loadingCandidates}
            </div>
          ) : !nextRound || orderedRankingCandidates.length < 2 ? (
            <div className="surface-card rounded-xl p-10 text-center text-[13.5px] text-[var(--pb-text-muted)]">
              {nextRound?.message || t.arena.noMorePairs}
            </div>
          ) : (
            <>
              <div className="surface-card rounded-xl p-4 flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2.5">
                  <span className="font-mono text-[11px] font-semibold px-2 py-0.5 rounded bg-sky-50 dark:bg-sky-950/60 text-sky-800 dark:text-sky-300 border border-sky-200 dark:border-sky-800">
                    BENCH
                  </span>
                  <span className="font-mono text-[14px] font-bold">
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
                    onClick={() => setShowInstruction((v) => !v)}
                    className="inline-flex items-center gap-1 text-[12.5px] font-semibold text-blue-600 dark:text-blue-400 hover:underline cursor-pointer"
                  >
                    {showInstruction ? t.arena.hideInstruction : t.arena.showInstruction}
                  </button>
                )}
              </div>

              {showInstruction && nextRound.instruction && (
                <pre className="surface-card rounded-xl p-4 font-mono text-[12px] leading-relaxed whitespace-pre-wrap max-h-56 overflow-auto">
                  {nextRound.instruction}
                </pre>
              )}

              {revealed && (
                <RevealedBanner
                  revealed={revealed}
                  lastOutcome={lastOutcome}
                  onNext={() => void loadNextRound()}
                />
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
                              onClick={() => setExactRank(cand.blind_id, btnIdx)}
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
                            onClick={() => moveRank(cand.blind_id, -1)}
                            title={t.arena.btnMoveUp}
                            className="p-1.5 rounded border border-[var(--pb-border)] bg-[var(--pb-surface-2)] hover:border-blue-400 disabled:opacity-35 cursor-pointer"
                          >
                            <ArrowUp className="w-3.5 h-3.5" />
                          </button>
                          <button
                            type="button"
                            disabled={rankIdx === orderedRankingCandidates.length - 1}
                            onClick={() => moveRank(cand.blind_id, 1)}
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
                    onChange={(e) => setRationale(e.target.value)}
                    placeholder={t.arena.rationalePlaceholder}
                    className="flex-1 min-w-[220px] px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[13px] focus:outline-none focus:border-blue-600"
                  />
                  <div className="font-mono text-[12px] text-[var(--pb-text-muted)]">
                    {rankOrder.map((b, i) => `#${i + 1} ${b}`).join(' > ')}
                  </div>
                  <button
                    disabled={submittingVote}
                    onClick={() => void handleSubmitRanking()}
                    className="px-5 py-2 rounded-lg bg-blue-600 hover:bg-blue-700 disabled:opacity-50 text-white text-[13px] font-semibold cursor-pointer"
                  >
                    {t.arena.btnSubmitRanking}
                  </button>
                </div>
              )}
            </>
          )}
        </div>
      )}

      {/* ================================================================= */}
      {/* TAB 3: LEADERBOARD & HISTORY                                      */}
      {/* ================================================================= */}
      {tab === 'leaderboard' && (
        <div className="space-y-5">
          <div className="surface-card rounded-xl p-5 space-y-4">
            <div className="flex items-center justify-between gap-2">
              <h2 className="text-[15.5px] font-bold flex items-center gap-2">
                <Trophy className="w-4 h-4 text-amber-500" />
                {t.arena.tabLeaderboard}
              </h2>
              {leaderboard && (
                <span className="font-mono text-[12px] text-[var(--pb-text-muted)] tabular-nums">
                  {leaderboard.total_comparisons} comparisons
                </span>
              )}
            </div>

            {loadingBoard ? (
              <div className="p-8 text-center text-[13px] text-[var(--pb-text-muted)]">
                {t.common.loading}
              </div>
            ) : !leaderboard || leaderboard.entries.length === 0 ? (
              <div className="rounded-lg border border-dashed border-[var(--pb-border-strong)] p-8 text-center text-[13px] text-[var(--pb-text-muted)]">
                {t.arena.noLeaderboard}
              </div>
            ) : (
              <div className="overflow-x-auto">
                <table className="w-full text-left border-collapse">
                  <thead>
                    <tr className="border-b border-[var(--pb-border)] text-[12px] font-semibold text-[var(--pb-text-muted)] bg-[var(--pb-surface-2)]">
                      <th className="py-3 px-3.5">{t.arena.thRank}</th>
                      <th className="py-3 px-3.5">{t.arena.thConfig}</th>
                      <th className="py-3 px-3.5 text-right">{t.arena.thElo}</th>
                      <th className="py-3 px-3.5 text-right">{t.arena.thWinRate}</th>
                      <th className="py-3 px-3.5 text-right">{t.arena.thRecord}</th>
                      <th className="py-3 px-3.5 text-right">{t.arena.thMatches}</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[var(--pb-border)] text-[13px]">
                    {leaderboard.entries.map((row, idx) => (
                      <tr key={row.group_key} className="hover:bg-[var(--pb-surface-2)]">
                        <td className="py-3 px-3.5 font-mono font-bold">
                          #{row.rank ?? idx + 1}
                        </td>
                        <td className="py-3 px-3.5">
                          <AxesChips axes={row.axes} />
                        </td>
                        <td className="py-3 px-3.5 text-right font-mono font-bold text-[14px] text-blue-700 dark:text-blue-400 tabular-nums">
                          {Math.round(row.elo)}
                        </td>
                        <td className="py-3 px-3.5 text-right font-mono font-semibold tabular-nums">
                          {(row.win_rate * (row.win_rate <= 1 ? 100 : 1)).toFixed(1)}%
                        </td>
                        <td className="py-3 px-3.5 text-right font-mono text-[12px] tabular-nums">
                          <span className="text-emerald-700 dark:text-emerald-400">{row.wins}</span> /{' '}
                          <span className="text-rose-700 dark:text-rose-400">{row.losses}</span> /{' '}
                          <span>{row.ties}</span> /{' '}
                          <span className="text-amber-700 dark:text-amber-400">{row.both_bad}</span>
                        </td>
                        <td className="py-3 px-3.5 text-right font-mono tabular-nums">
                          {row.matches}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>

          {comparisons.length > 0 && (
            <div className="surface-card rounded-xl p-5 space-y-3">
              <h3 className="text-[14.5px] font-bold">{t.arena.recentComparisons}</h3>
              <div className="divide-y divide-[var(--pb-border)] border border-[var(--pb-border)] rounded-lg overflow-hidden">
                {comparisons.slice(0, 20).map((cmp) => {
                  const rawWinner = cmp.winner ?? cmp.outcome ?? (cmp.mode === 'ranking' ? 'ranking' : '');
                  const winnerLabel = formatArenaOutcomeLabel(rawWinner, t);
                  return (
                    <div
                      key={cmp.id}
                      className="p-3.5 bg-[var(--pb-surface)] flex flex-wrap items-center justify-between gap-2 text-[12.5px]"
                    >
                      <div className="space-y-1">
                        <div className="flex flex-wrap items-center gap-2 font-mono">
                          <span
                            className={`font-sans px-2 py-0.5 rounded text-[11px] font-semibold border ${
                              cmp.judge_kind === 'llm'
                                ? 'bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border-indigo-200 dark:border-indigo-800'
                                : 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800'
                            }`}
                          >
                            {cmp.judge_kind === 'llm'
                              ? `${t.arena.judgeBadgeAi} · ${cmp.judge_id || 'llm'}`
                              : t.arena.judgeBadgeHuman}
                          </span>
                          <span className="font-semibold text-blue-700 dark:text-blue-400">
                            {cmp.task_id}
                          </span>
                          <span className="px-2 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[11px] uppercase">
                            {cmp.mode}
                          </span>
                          {winnerLabel && (
                            <span className="px-2 py-0.5 rounded bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 text-[11px] font-bold">
                              {winnerLabel}
                            </span>
                          )}
                          {cmp.trial_a_id && cmp.trial_b_id && (
                            <span className="text-[11px] text-[var(--pb-text-muted)]">
                              {cmp.trial_a_id} vs {cmp.trial_b_id}
                            </span>
                          )}
                          {cmp.ranking && cmp.ranking.length > 0 && (
                            <span className="text-[11px] text-[var(--pb-text-muted)]">
                              {cmp.ranking.join(' > ')}
                            </span>
                          )}
                        </div>
                        {cmp.rationale && (
                          <div className="text-[var(--pb-text-secondary)]">{cmp.rationale}</div>
                        )}
                      </div>
                      {cmp.created_at && (
                        <span className="font-mono text-[11.5px] text-[var(--pb-text-muted)]">
                          {new Date(cmp.created_at).toLocaleString()}
                        </span>
                      )}
                    </div>
                  );
                })}
              </div>
            </div>
          )}
        </div>
      )}
    </div>
  );
};

const AxesChips: React.FC<{ axes: Record<string, string> }> = ({ axes }) => {
  const entries = Object.entries(axes ?? {});
  if (entries.length === 0) return <span className="text-[var(--pb-text-muted)]">—</span>;
  return (
    <div className="flex flex-wrap gap-1.5">
      {entries.map(([k, v]) => {
        const meta = DOCK_META[k as DockKind];
        return (
          <span
            key={k}
            className={`font-mono text-[11px] px-2 py-0.5 rounded ${
              meta
                ? meta.badgeClass
                : 'bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)] border border-[var(--pb-border)]'
            }`}
          >
            {meta ? meta.isoPrefix : k}: {v}
          </span>
        );
      })}
    </div>
  );
};

function formatArenaOutcomeLabel(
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

const RevealedBanner: React.FC<{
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
