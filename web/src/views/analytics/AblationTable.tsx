import React, { useEffect, useMemo, useState } from 'react';
import type { ArenaLeaderboardRow, Trial } from '../../types/prism';
import { formatNativeCost } from '../../utils/apiClient';
import { formatWallClock } from '../../utils/trialFormat';
import { useI18n } from '../../i18n';
import {
  aggregateTrials,
  type CellMetrics,
  computeRepeatK,
  formatTtft,
  getAxisVal,
} from './analyticsMetrics';

export interface AblationTableProps {
  jobId: string;
  trials: Trial[];
  varyingAxes: string[];
  constantAxes: Array<{ key: string; value: string }>;
  availableAxes: string[];
  defaultRowAxis: string;
  arenaEntries: ArenaLeaderboardRow[];
}

export const AblationTable: React.FC<AblationTableProps> = ({
  jobId,
  trials,
  varyingAxes,
  constantAxes,
  availableAxes,
  defaultRowAxis,
  arenaEntries,
}) => {
  const { t } = useI18n();
  const [rowAxis, setRowAxis] = useState<string>(defaultRowAxis);
  const [colAxis, setColAxis] = useState<string>('none');
  const [baselineKey, setBaselineKey] = useState<string>('');

  useEffect(() => {
    setRowAxis(defaultRowAxis);
    setColAxis('none');
    setBaselineKey('');
  }, [jobId, defaultRowAxis]);

  const hasNetworkMetrics = useMemo(
    () => trials.some((tr) => (tr.net_requests || 0) > 0 || tr.post_search_abandoned),
    [trials]
  );

  const hasModelSpeedMetrics = useMemo(
    () => trials.some((tr) => (tr.avg_ttft_ms || 0) > 0 || (tr.tps || 0) > 0),
    [trials]
  );

  const repeatK = useMemo(() => computeRepeatK(trials), [trials]);
  const hasRepeats = repeatK > 1;

  const hasArenaScores = useMemo(
    () => arenaEntries.some((e) => (e.matches || 0) > 0),
    [arenaEntries]
  );

  const effectiveRowAxis = availableAxes.includes(rowAxis) ? rowAxis : defaultRowAxis;
  const showModelSpeedCols =
    effectiveRowAxis === 'model' || (effectiveRowAxis === 'group_key' && hasModelSpeedMetrics);
  const effectiveColAxis =
    colAxis === 'none' || availableAxes.includes(colAxis) ? colAxis : 'none';

  const rowKeys = useMemo(
    () => Array.from(new Set(trials.map((tr) => getAxisVal(tr, effectiveRowAxis)))),
    [trials, effectiveRowAxis]
  );
  const colKeys = useMemo(
    () =>
      effectiveColAxis === 'none'
        ? ['ALL']
        : Array.from(new Set(trials.map((tr) => getAxisVal(tr, effectiveColAxis)))),
    [trials, effectiveColAxis]
  );

  const effectiveBaseline = rowKeys.includes(baselineKey) ? baselineKey : rowKeys[0] ?? '';

  const baselineMetricsByCol = useMemo(() => {
    const map: Record<string, CellMetrics> = {};
    for (const ck of colKeys) {
      const subset = trials.filter(
        (tr) =>
          getAxisVal(tr, effectiveRowAxis) === effectiveBaseline &&
          (effectiveColAxis === 'none' || getAxisVal(tr, effectiveColAxis) === ck)
      );
      map[ck] = aggregateTrials(subset, repeatK);
    }
    return map;
  }, [trials, effectiveRowAxis, effectiveColAxis, colKeys, effectiveBaseline, repeatK]);

  const arenaStatsForRow = (rk: string) => {
    const matched = arenaEntries.filter(
      (e) =>
        (e.matches || 0) > 0 &&
        (effectiveRowAxis === 'group_key'
          ? e.group_key === rk
          : (e.axes?.[effectiveRowAxis] || '—') === rk)
    );
    if (matched.length === 0) return null;
    const totalMatches = matched.reduce((s, e) => s + (e.matches || 0), 0);
    const avgElo = matched.reduce((s, e) => s + e.elo, 0) / matched.length;
    const avgWinRate =
      matched.reduce((s, e) => s + e.win_rate * (e.win_rate <= 1 ? 100 : 1), 0) / matched.length;
    return { elo: avgElo, winRate: avgWinRate, matches: totalMatches };
  };

  const formatRowKeyDisplay = (rk: string, axis: string): string => {
    if (axis !== 'group_key') return rk;
    const sample = trials.find((tr) => getAxisVal(tr, 'group_key') === rk);
    if (!sample) return rk;
    const activeVarying = varyingAxes.filter((ax) => ax !== effectiveColAxis);
    if (activeVarying.length === 0) return t.analytics.baselineConfigLabel;
    return activeVarying.map((ax) => `${ax}=${sample.axes?.[ax] || '—'}`).join(' · ');
  };

  return (
    <div className="surface-card rounded-xl p-5 space-y-4">
      <div className="space-y-3">
        <h2 className="text-[15.5px] font-bold">{t.analytics.pivotTitle}</h2>
        <div className="flex flex-wrap items-center gap-3 text-[12.5px]">
          <label className="flex items-center gap-1.5">
            <span className="text-[var(--pb-text-muted)]">{t.analytics.rowAxis}:</span>
            <select
              value={effectiveRowAxis}
              onChange={(e) => setRowAxis(e.target.value)}
              className="px-2.5 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
            >
              {availableAxes.map((ax) => (
                <option key={ax} value={ax}>
                  {ax}
                </option>
              ))}
            </select>
          </label>

          <label className="flex items-center gap-1.5">
            <span className="text-[var(--pb-text-muted)]">{t.analytics.colAxis}:</span>
            <select
              value={effectiveColAxis}
              onChange={(e) => setColAxis(e.target.value)}
              className="px-2.5 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
            >
              <option value="none">{t.analytics.colSummary}</option>
              {availableAxes.map((ax) => (
                <option key={ax} value={ax}>
                  {ax}
                </option>
              ))}
            </select>
          </label>

          <label className="flex items-center gap-1.5">
            <span className="text-[var(--pb-text-muted)]">{t.analytics.baseline}:</span>
            <select
              value={effectiveBaseline}
              onChange={(e) => setBaselineKey(e.target.value)}
              className="px-2.5 py-1.5 rounded-md border border-blue-300 dark:border-blue-700 bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 font-mono text-[12px] font-semibold"
            >
              {rowKeys.map((rk) => (
                <option key={rk} value={rk}>
                  {formatRowKeyDisplay(rk, effectiveRowAxis)}
                </option>
              ))}
            </select>
          </label>
        </div>

        {/* Fixed / Constant Configuration Axes Strip */}
        {constantAxes.length > 0 && (
          <div className="flex flex-wrap items-center gap-1.5 text-[11.5px] px-3 py-2 rounded-lg bg-[var(--pb-surface-2)] border border-[var(--pb-border)] text-[var(--pb-text-muted)]">
            <span className="font-semibold text-[var(--pb-text-secondary)]">
              {t.analytics.fixedConfigLabel}:
            </span>
            {constantAxes.map((item, idx) => (
              <React.Fragment key={item.key}>
                {idx > 0 && <span>·</span>}
                <span className="font-mono">
                  {item.key}={item.value}
                </span>
              </React.Fragment>
            ))}
          </div>
        )}
      </div>

      <div className="overflow-x-auto">
        {effectiveColAxis === 'none' ? (
          <table className="w-full text-left border-collapse">
            <thead>
              <tr className="border-b border-[var(--pb-border)] text-[12px] font-semibold text-[var(--pb-text-muted)] bg-[var(--pb-surface-2)]">
                <th className="py-3 px-3.5 font-mono">{effectiveRowAxis}</th>
                <th className="py-3 px-3.5 text-right">{t.analytics.thPass}</th>
                {hasRepeats && <th className="py-3 px-3.5 text-right">Pass@{repeatK}</th>}
                <th className="py-3 px-3.5 text-right">{t.analytics.thCost}</th>
                <th className="py-3 px-3.5 text-right">{t.analytics.thTokens}</th>
                <th className="py-3 px-3.5 text-right">{t.analytics.thTurns}</th>
                <th className="py-3 px-3.5 text-right">{t.analytics.thTools}</th>
                <th className="py-3 px-3.5 text-right">{t.analytics.thDuration}</th>
                {showModelSpeedCols && (
                  <>
                    <th className="py-3 px-3.5 text-right">{t.analytics.thTtft}</th>
                    <th className="py-3 px-3.5 text-right">{t.analytics.thTps}</th>
                  </>
                )}
                {hasNetworkMetrics && (
                  <>
                    <th className="py-3 px-3.5 text-right">{t.analytics.thSearchCov}</th>
                    <th className="py-3 px-3.5 text-right">{t.analytics.thAbandon}</th>
                  </>
                )}
                {hasArenaScores && (
                  <>
                    <th className="py-3 px-3.5 text-right">{t.analytics.thElo}</th>
                    <th className="py-3 px-3.5 text-right">{t.analytics.thArenaWinRate}</th>
                  </>
                )}
              </tr>
            </thead>
            <tbody className="divide-y divide-[var(--pb-border)] font-mono text-[13px] tabular-nums">
              {rowKeys.map((rk) => {
                const subset = trials.filter((tr) => getAxisVal(tr, effectiveRowAxis) === rk);
                const m = aggregateTrials(subset, repeatK);
                const base = baselineMetricsByCol.ALL;
                const isBase = rk === effectiveBaseline;
                const passDelta = m.passRate - (base?.passRate ?? 0);
                const costDelta = m.avgCost - (base?.avgCost ?? 0);
                const abandonDelta = m.abandonRate - (base?.abandonRate ?? 0);

                return (
                  <tr
                    key={rk}
                    className={
                      isBase
                        ? 'bg-blue-50/50 dark:bg-blue-950/25'
                        : m.abandonRate > 0
                          ? 'bg-rose-50/40 dark:bg-rose-950/20'
                          : 'hover:bg-[var(--pb-surface-2)]'
                    }
                  >
                    <td className="py-3.5 px-3.5 font-bold">
                      <div className="flex items-center gap-2">
                        <span className="break-all">
                          {formatRowKeyDisplay(rk, effectiveRowAxis)}
                        </span>
                        {isBase && (
                          <span className="text-[11px] font-sans font-semibold px-2 py-0.5 rounded bg-blue-100 dark:bg-blue-950 text-blue-700 dark:text-blue-300 shrink-0">
                            {t.analytics.baseTag}
                          </span>
                        )}
                        <span className="text-[11.5px] font-normal text-[var(--pb-text-muted)] shrink-0">
                          n={m.count}
                        </span>
                      </div>
                    </td>
                    <td className="py-3.5 px-3.5 text-right">
                      {m.gradedCount === 0 && m.pendingEvalCount > 0 ? (
                        <span className="font-sans text-[12px] font-semibold px-2 py-0.5 rounded bg-sky-50 dark:bg-sky-950/60 text-sky-700 dark:text-sky-300 border border-sky-200 dark:border-sky-800">
                          {t.monitor.statuses.pending_evaluation}
                        </span>
                      ) : (
                        <>
                          <span className="font-bold text-[14px]">{m.passRate.toFixed(1)}%</span>
                          {hasRepeats && m.passRateStdDev != null && (
                            <span className="ml-1 text-[11px] text-[var(--pb-text-muted)]">
                              ±{m.passRateStdDev.toFixed(1)}%
                            </span>
                          )}
                          {!isBase && (base?.gradedCount ?? 0) > 0 && (
                            <DeltaPill value={passDelta} suffix="%" higherIsBetter />
                          )}
                          {m.pendingEvalCount > 0 && (
                            <span className="ml-1.5 font-sans text-[11px] font-medium px-1.5 py-0.5 rounded bg-sky-50 dark:bg-sky-950/60 text-sky-700 dark:text-sky-300 border border-sky-200 dark:border-sky-800">
                              +{m.pendingEvalCount} {t.monitor.statuses.pending_evaluation}
                            </span>
                          )}
                        </>
                      )}
                    </td>
                    {hasRepeats && (
                      <td className="py-3.5 px-3.5 text-right font-bold text-emerald-700 dark:text-emerald-400">
                        {m.passAtK != null ? `${m.passAtK.toFixed(1)}%` : '—'}
                      </td>
                    )}
                    <td className="py-3.5 px-3.5 text-right">
                      <span>{formatNativeCost(m.avgCost, m.currency)}</span>
                      {!isBase && (
                        <DeltaPill value={costDelta} decimals={4} higherIsBetter={false} />
                      )}
                    </td>
                    <td className="py-3.5 px-3.5 text-right">
                      <span>{(m.avgTokens / 1000).toFixed(1)}k</span>
                      <span className="ml-1.5 text-[11.5px] text-emerald-700 dark:text-emerald-400">
                        ({m.cachePct.toFixed(0)}%)
                      </span>
                    </td>
                    <td className="py-3.5 px-3.5 text-right">{m.avgTurns.toFixed(1)}</td>
                    <td className="py-3.5 px-3.5 text-right">{m.avgTools.toFixed(1)}</td>
                    <td className="py-3.5 px-3.5 text-right text-[var(--pb-text-secondary)]">
                      <span>{formatWallClock(m.avgDurationMs)}</span>
                      {hasRepeats && m.durationStdDevMs != null && m.durationStdDevMs > 0 && (
                        <span className="ml-1 text-[11px] text-[var(--pb-text-muted)]">
                          ±{formatWallClock(m.durationStdDevMs)}
                        </span>
                      )}
                    </td>
                    {showModelSpeedCols && (
                      <>
                        <td className="py-3.5 px-3.5 text-right">{formatTtft(m.avgTtftMs)}</td>
                        <td className="py-3.5 px-3.5 text-right">
                          {m.avgTps != null && m.avgTps > 0 ? `${m.avgTps.toFixed(1)} tok/s` : '—'}
                        </td>
                      </>
                    )}
                    {hasNetworkMetrics && (
                      <>
                        <td className="py-3.5 px-3.5 text-right">
                          {m.searchCoverage.toFixed(0)}%
                        </td>
                        <td className="py-3.5 px-3.5 text-right">
                          <span
                            className={`font-bold ${
                              m.abandonRate > 0
                                ? 'text-rose-700 dark:text-rose-400'
                                : 'text-emerald-700 dark:text-emerald-400'
                            }`}
                          >
                            {m.abandonRate.toFixed(1)}%
                          </span>
                          {!isBase && abandonDelta !== 0 && (
                            <DeltaPill value={abandonDelta} suffix="%" higherIsBetter={false} />
                          )}
                        </td>
                      </>
                    )}
                    {hasArenaScores &&
                      (() => {
                        const st = arenaStatsForRow(rk);
                        return (
                          <>
                            <td className="py-3.5 px-3.5 text-right font-bold text-blue-700 dark:text-blue-400">
                              {st ? Math.round(st.elo) : '—'}
                            </td>
                            <td className="py-3.5 px-3.5 text-right">
                              {st ? `${st.winRate.toFixed(1)}%` : '—'}
                            </td>
                          </>
                        );
                      })()}
                  </tr>
                );
              })}
            </tbody>
          </table>
        ) : (
          <table className="w-full text-left border-collapse">
            <thead>
              <tr className="border-b border-[var(--pb-border)] text-[12px] font-semibold text-[var(--pb-text-muted)] bg-[var(--pb-surface-2)]">
                <th className="py-3 px-3.5 font-mono">
                  {effectiveRowAxis} \ {effectiveColAxis}
                </th>
                {colKeys.map((ck) => (
                  <th key={ck} className="py-3 px-3.5 font-mono">
                    {ck}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody className="divide-y divide-[var(--pb-border)] font-mono text-[13px] tabular-nums">
              {rowKeys.map((rk) => (
                <tr key={rk}>
                  <td className="py-3.5 px-3.5 font-bold">
                    {formatRowKeyDisplay(rk, effectiveRowAxis)}
                  </td>
                  {colKeys.map((ck) => {
                    const subset = trials.filter(
                      (tr) =>
                        getAxisVal(tr, effectiveRowAxis) === rk &&
                        getAxisVal(tr, effectiveColAxis) === ck
                    );
                    if (subset.length === 0) {
                      return (
                        <td key={ck} className="py-3.5 px-3.5 text-[var(--pb-text-muted)]">
                          —
                        </td>
                      );
                    }
                    const m = aggregateTrials(subset, repeatK);
                    const base = baselineMetricsByCol[ck];
                    const delta = base && base.count > 0 ? m.passRate - base.passRate : 0;
                    return (
                      <td key={ck} className="py-3.5 px-3.5">
                        <div className="font-bold">
                          {m.gradedCount === 0 && m.pendingEvalCount > 0 ? (
                            <span className="font-sans text-[11.5px] font-semibold px-2 py-0.5 rounded bg-sky-50 dark:bg-sky-950/60 text-sky-700 dark:text-sky-300 border border-sky-200 dark:border-sky-800">
                              {t.monitor.statuses.pending_evaluation}
                            </span>
                          ) : (
                            <>
                              {m.passRate.toFixed(1)}%
                              {rk !== effectiveBaseline && base && base.gradedCount > 0 && (
                                <DeltaPill value={delta} suffix="%" higherIsBetter />
                              )}
                            </>
                          )}
                        </div>
                        <div className="text-[11.5px] text-[var(--pb-text-muted)] mt-0.5">
                          {formatNativeCost(m.avgCost, m.currency)} · {m.avgTurns.toFixed(1)}t
                        </div>
                      </td>
                    );
                  })}
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  );
};

const DeltaPill: React.FC<{
  value: number;
  prefix?: string;
  suffix?: string;
  decimals?: number;
  higherIsBetter: boolean;
}> = ({ value, prefix = '', suffix = '', decimals = 1, higherIsBetter }) => {
  if (Math.abs(value) < 0.00005) {
    return <span className="ml-1.5 text-[11px] text-[var(--pb-text-muted)]">±0</span>;
  }
  const good = higherIsBetter ? value > 0 : value < 0;
  const sign = value > 0 ? '+' : '';
  return (
    <span
      className={`ml-1.5 px-1.5 py-0.5 rounded text-[11px] font-semibold ${
        good
          ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300'
          : 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300'
      }`}
    >
      {sign}
      {prefix}
      {value.toFixed(decimals)}
      {suffix}
    </span>
  );
};
