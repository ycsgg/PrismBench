import React from 'react';
import { Trophy } from 'lucide-react';
import type { ArenaLeaderboard, ComparisonRecord } from '../../types/prism';
import { useI18n } from '../../i18n';
import { AxesChips, formatArenaOutcomeLabel } from './arenaShared';

export interface ArenaLeaderboardPanelProps {
  leaderboard: ArenaLeaderboard | null;
  comparisons: ComparisonRecord[];
  loadingBoard: boolean;
}

export const ArenaLeaderboardPanel: React.FC<ArenaLeaderboardPanelProps> = ({
  leaderboard,
  comparisons,
  loadingBoard,
}) => {
  const { t } = useI18n();

  return (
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
                    <td className="py-3 px-3.5 font-mono font-bold">#{row.rank ?? idx + 1}</td>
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
                    <td className="py-3 px-3.5 text-right font-mono tabular-nums">{row.matches}</td>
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
              const rawWinner =
                cmp.winner ?? cmp.outcome ?? (cmp.mode === 'ranking' ? 'ranking' : '');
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
  );
};
