import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Bot, ChevronDown, ChevronUp, Play } from 'lucide-react';
import type { AssetEnvelope, JudgeRun } from '../../types/prism';
import { listJudgeRuns, startPairwiseJudge, startRubricJudge } from '../../utils/apiClient';
import { NumericInput } from '../../components/NumericInput';
import { useI18n } from '../../i18n';

export interface JudgeSidebarPanelProps {
  jobId: string;
  taskFilter: string;
  modelAssets: AssetEnvelope[];
  onJudgeRunCompleted: () => void;
}

export const JudgeSidebarPanel: React.FC<JudgeSidebarPanelProps> = ({
  jobId,
  taskFilter,
  modelAssets,
  onJudgeRunCompleted,
}) => {
  const { t } = useI18n();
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

  const fetchJudgeRuns = useCallback(async () => {
    try {
      const runs = await listJudgeRuns(jobId);
      setJudgeRuns(runs);
      const runningNow = runs.filter((r) => r.status === 'running').length;
      if (prevRunningJudgeCountRef.current > 0 && runningNow === 0) {
        onJudgeRunCompleted();
      }
      prevRunningJudgeCountRef.current = runningNow;
    } catch {
      // ignore transient errors
    }
  }, [jobId, onJudgeRunCompleted]);

  useEffect(() => {
    prevRunningJudgeCountRef.current = 0;
    void fetchJudgeRuns();
  }, [fetchJudgeRuns]);

  const hasRunningJudge = useMemo(
    () => judgeRuns.some((r) => r.status === 'running'),
    [judgeRuns]
  );

  useEffect(() => {
    if (!hasRunningJudge) return;
    const timer = window.setInterval(() => {
      void fetchJudgeRuns();
    }, 2000);
    return () => window.clearInterval(timer);
  }, [hasRunningJudge, jobId, fetchJudgeRuns]);

  const handleStartJudge = async () => {
    if (!effectiveJudgeModelId) return;
    setStartingJudge(true);
    setJudgeError(null);
    try {
      const created =
        judgeMode === 'rubric'
          ? await startRubricJudge(jobId, {
              judge_model_id: effectiveJudgeModelId,
              task_id: taskFilter || undefined,
              rubric: judgeRubric.trim() || undefined,
              skip_existing: false,
            })
          : await startPairwiseJudge(jobId, {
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

  return (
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
  );
};
