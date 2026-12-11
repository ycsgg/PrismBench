import React, { useMemo, useState } from 'react';
import { Clock, Flag, TrendingUp } from 'lucide-react';
import type {
  AblationReport,
  MilestoneAgg,
  MilestoneTimePoint,
  Trial,
} from '../../types/prism';
import { formatActiveElapsedMs, formatNumericWithUnit } from '../../utils/trialFormat';
import { useI18n } from '../../i18n';
import { CHART_SERIES_PALETTE } from './analysisChartData';

export interface MilestoneProgressPanelProps {
  report?: AblationReport | null;
  trials?: Trial[];
}

interface GroupCurveSeries {
  key: string;
  label: string;
  color: string;
  points: MilestoneTimePoint[];
}

function formatGroupLabel(groupKey: string, axes?: Record<string, string>): string {
  const entries = Object.entries(axes ?? {}).filter(([, v]) => Boolean(v));
  if (entries.length === 0) return groupKey || 'All';
  if (entries.length === 1) return entries[0][1];
  return entries.map(([, v]) => v).join(' × ');
}

function deriveMilestoneAggsFromTrials(trials: Trial[]): MilestoneAgg[] {
  const byId = new Map<
    string,
    {
      id: string;
      label?: string;
      group?: string;
      order?: number;
      total: number;
      achieved: number;
      values: number[];
      maxValue?: number;
      times: number[];
    }
  >();

  for (const tr of trials) {
    const msList = tr.reward?.milestones;
    if (!msList || msList.length === 0) continue;
    for (const ms of msList) {
      let entry = byId.get(ms.id);
      if (!entry) {
        entry = {
          id: ms.id,
          label: ms.label,
          group: ms.group,
          order: ms.order,
          total: 0,
          achieved: 0,
          values: [],
          maxValue: ms.max_value,
          times: [],
        };
        byId.set(ms.id, entry);
      }
      entry.total += 1;
      if (ms.achieved) {
        entry.achieved += 1;
        if (typeof ms.value === 'number' && Number.isFinite(ms.value)) {
          entry.values.push(ms.value);
        }
        if (typeof ms.achieved_at_ms === 'number' && Number.isFinite(ms.achieved_at_ms)) {
          entry.times.push(ms.achieved_at_ms);
        }
      }
      if (ms.max_value != null && entry.maxValue == null) {
        entry.maxValue = ms.max_value;
      }
    }
  }

  const out: MilestoneAgg[] = Array.from(byId.values()).map((e) => {
    const sortedTimes = [...e.times].sort((a, b) => a - b);
    const medianTime =
      sortedTimes.length > 0
        ? sortedTimes[Math.floor(sortedTimes.length / 2)]
        : undefined;
    const meanVal =
      e.values.length > 0
        ? e.values.reduce((s, v) => s + v, 0) / e.total
        : undefined;
    return {
      id: e.id,
      label: e.label,
      group: e.group,
      order: e.order,
      total_n: e.total,
      achieved_n: e.achieved,
      achieve_rate: e.total > 0 ? e.achieved / e.total : 0,
      mean_value: meanVal,
      max_value: e.maxValue,
      median_achieved_at_ms: medianTime,
    };
  });

  out.sort((a, b) => {
    const oa = a.order ?? 0;
    const ob = b.order ?? 0;
    if (oa !== ob) {
      if (oa > 0 && ob > 0) return oa - ob;
      if (oa > 0) return -1;
      if (ob > 0) return 1;
    }
    return a.id.localeCompare(b.id);
  });

  return out;
}

export const MilestoneProgressPanel: React.FC<MilestoneProgressPanelProps> = ({
  report,
  trials = [],
}) => {
  const { t } = useI18n();
  const [curveMetric, setCurveMetric] = useState<'count' | 'value'>('count');

  const overallMilestones = useMemo<MilestoneAgg[]>(() => {
    if (report?.overall?.milestone_aggs && report.overall.milestone_aggs.length > 0) {
      return report.overall.milestone_aggs;
    }
    return deriveMilestoneAggsFromTrials(trials);
  }, [report, trials]);

  const groupCurves = useMemo<GroupCurveSeries[]>(() => {
    const groups = report?.groups ?? [];
    const series: GroupCurveSeries[] = [];
    groups.forEach((g, idx) => {
      if (g.milestone_curve && g.milestone_curve.length > 0) {
        series.push({
          key: g.group_key,
          label: formatGroupLabel(g.group_key, g.axes),
          color: CHART_SERIES_PALETTE[idx % CHART_SERIES_PALETTE.length],
          points: g.milestone_curve,
        });
      }
    });
    if (series.length === 0 && report?.overall?.milestone_curve && report.overall.milestone_curve.length > 0) {
      series.push({
        key: '__overall__',
        label: t.analytics.milestonesOverall,
        color: CHART_SERIES_PALETTE[0],
        points: report.overall.milestone_curve,
      });
    }
    return series;
  }, [report, t.analytics.milestonesOverall]);

  const groupsWithMilestones = useMemo(
    () =>
      (report?.groups ?? []).filter(
        (g) => Array.isArray(g.milestone_aggs) && g.milestone_aggs.length > 0
      ),
    [report]
  );

  const hasCurveValues = useMemo(
    () =>
      groupCurves.some((s) =>
        s.points.some((p) => typeof p.mean_value === 'number' && p.mean_value > 0)
      ),
    [groupCurves]
  );

  if (overallMilestones.length === 0 && groupCurves.length === 0) {
    return null;
  }

  // Build SVG coordinates for the cumulative progression curve
  const svgW = 640;
  const svgH = 240;
  const padL = 48;
  const padR = 20;
  const padT = 16;
  const padB = 34;
  const plotW = svgW - padL - padR;
  const plotH = svgH - padT - padB;

  let maxElapsed = 0;
  let maxY = 0;
  for (const s of groupCurves) {
    for (const p of s.points) {
      if (p.elapsed_ms > maxElapsed) maxElapsed = p.elapsed_ms;
      const yVal = curveMetric === 'value' ? p.mean_value : p.mean_achieved;
      if (yVal > maxY) maxY = yVal;
    }
  }
  const safeMaxElapsed = Math.max(maxElapsed, 1000);
  const safeMaxY = Math.max(maxY, 1);
  const xTicks = [0, 0.25, 0.5, 0.75, 1].map((r) => Math.round(safeMaxElapsed * r));
  const yTicks = [0, 0.25, 0.5, 0.75, 1].map((r) => safeMaxY * r);

  return (
    <div className="surface-card rounded-xl p-5 space-y-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-[15.5px] font-bold flex items-center gap-2">
            <Flag className="w-4 h-4 text-indigo-600 dark:text-indigo-400" />
            <span>{t.analytics.milestonesTitle}</span>
          </h2>
          <p className="text-[13px] text-[var(--pb-text-muted)] mt-0.5">
            {t.analytics.milestonesDesc}
          </p>
        </div>

        {groupCurves.length > 0 && hasCurveValues && (
          <div className="inline-flex items-center p-0.5 rounded-lg bg-[var(--pb-surface-2)] border border-[var(--pb-border)] text-[12px]">
            <button
              type="button"
              onClick={() => setCurveMetric('count')}
              className={`px-2.5 py-1 rounded-md font-semibold transition cursor-pointer ${
                curveMetric === 'count'
                  ? 'bg-indigo-600 text-white'
                  : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
              }`}
            >
              {t.analytics.milestonesMetricCount}
            </button>
            <button
              type="button"
              onClick={() => setCurveMetric('value')}
              className={`px-2.5 py-1 rounded-md font-semibold transition cursor-pointer ${
                curveMetric === 'value'
                  ? 'bg-indigo-600 text-white'
                  : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
              }`}
            >
              {t.analytics.milestonesMetricValue}
            </button>
          </div>
        )}
      </div>

      <div className="grid grid-cols-1 xl:grid-cols-12 gap-5 items-start">
        {/* Left: Per-Milestone Funnel / Achievement Bars */}
        {overallMilestones.length > 0 && (
          <div
            className={`${
              groupCurves.length > 0 ? 'xl:col-span-6' : 'xl:col-span-12'
            } space-y-2.5`}
          >
            <div className="text-[12.5px] font-bold text-[var(--pb-text-secondary)] uppercase tracking-wide">
              {t.analytics.milestonesFunnelTitle}
            </div>
            <div className="space-y-2.5">
              {overallMilestones.map((ms) => {
                const pct = Math.max(0, Math.min(100, ms.achieve_rate * 100));
                return (
                  <div
                    key={ms.id}
                    className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3 space-y-2"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2 text-[12.5px]">
                      <div className="flex items-center gap-1.5 min-w-0">
                        {ms.order != null && ms.order > 0 && (
                          <span className="font-mono text-[10.5px] px-1.5 py-0.5 rounded bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border border-indigo-200 dark:border-indigo-800">
                            #{ms.order}
                          </span>
                        )}
                        <span className="font-semibold text-[var(--pb-text)] truncate">
                          {ms.label || ms.id}
                        </span>
                        {ms.group && (
                          <span className="font-mono text-[10.5px] px-1.5 py-0.5 rounded bg-sky-50 dark:bg-sky-950/50 text-sky-700 dark:text-sky-300 border border-sky-200 dark:border-sky-800">
                            {ms.group}
                          </span>
                        )}
                      </div>
                      <div className="flex items-center gap-2.5 font-mono text-[11.5px] tabular-nums shrink-0">
                        <span className="font-bold text-indigo-700 dark:text-indigo-300">
                          {pct.toFixed(0)}% ({ms.achieved_n}/{ms.total_n})
                        </span>
                        {ms.mean_value != null && (
                          <span className="text-[var(--pb-text-secondary)]">
                            {formatNumericWithUnit(ms.mean_value, undefined, { compact: true })}
                            {ms.max_value != null ? `/${ms.max_value}` : ''}
                          </span>
                        )}
                        {ms.median_achieved_at_ms != null && (
                          <span className="inline-flex items-center gap-0.5 text-[var(--pb-text-muted)]">
                            <Clock className="w-3 h-3" />
                            {formatActiveElapsedMs(ms.median_achieved_at_ms)}
                          </span>
                        )}
                      </div>
                    </div>

                    {/* Overall bar or per-group comparison bars */}
                    {groupsWithMilestones.length > 1 ? (
                      <div className="space-y-1">
                        {groupsWithMilestones.map((g, gIdx) => {
                          const gm = g.milestone_aggs?.find((item) => item.id === ms.id);
                          const gPct = gm ? Math.max(0, Math.min(100, gm.achieve_rate * 100)) : 0;
                          const color =
                            CHART_SERIES_PALETTE[gIdx % CHART_SERIES_PALETTE.length];
                          return (
                            <div
                              key={g.group_key}
                              className="flex items-center gap-2 text-[11px] font-mono"
                            >
                              <span
                                className="w-28 truncate text-[var(--pb-text-muted)] shrink-0"
                                title={formatGroupLabel(g.group_key, g.axes)}
                              >
                                {formatGroupLabel(g.group_key, g.axes)}
                              </span>
                              <div className="flex-1 h-2 rounded-full bg-slate-200 dark:bg-slate-700 overflow-hidden">
                                <div
                                  className="h-full rounded-full transition-all duration-300"
                                  style={{ width: `${gPct}%`, backgroundColor: color }}
                                />
                              </div>
                              <span className="w-10 text-right tabular-nums text-[var(--pb-text-secondary)]">
                                {gPct.toFixed(0)}%
                              </span>
                            </div>
                          );
                        })}
                      </div>
                    ) : (
                      <div className="h-2 rounded-full bg-slate-200 dark:bg-slate-700 overflow-hidden">
                        <div
                          className="h-full rounded-full bg-indigo-500 transition-all duration-300"
                          style={{ width: `${pct}%` }}
                        />
                      </div>
                    )}
                  </div>
                );
              })}
            </div>
          </div>
        )}

        {/* Right: Cumulative Milestone Achievement Over Active Time */}
        {groupCurves.length > 0 && (
          <div
            className={`${
              overallMilestones.length > 0 ? 'xl:col-span-6' : 'xl:col-span-12'
            } space-y-2.5`}
          >
            <div className="text-[12.5px] font-bold text-[var(--pb-text-secondary)] uppercase tracking-wide flex items-center gap-1.5">
              <TrendingUp className="w-3.5 h-3.5 text-teal-600 dark:text-teal-400" />
              <span>{t.analytics.milestonesCurveTitle}</span>
            </div>

            <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3 space-y-3">
              <svg
                viewBox={`0 0 ${svgW} ${svgH}`}
                className="w-full h-auto overflow-visible"
                role="img"
                aria-label={t.analytics.milestonesCurveTitle}
              >
                {/* Horizontal gridlines & Y ticks */}
                {yTicks.map((tick, idx) => {
                  const y = padT + plotH - (tick / safeMaxY) * plotH;
                  return (
                    <g key={`y-${idx}`}>
                      <line
                        x1={padL}
                        x2={svgW - padR}
                        y1={y}
                        y2={y}
                        stroke="currentColor"
                        className="text-slate-200 dark:text-slate-700"
                        strokeDasharray="3 3"
                      />
                      <text
                        x={padL - 8}
                        y={y + 4}
                        textAnchor="end"
                        className="fill-[var(--pb-text-muted)] text-[10px] font-mono"
                      >
                        {formatNumericWithUnit(tick, undefined, { compact: true })}
                      </text>
                    </g>
                  );
                })}

                {/* X ticks */}
                {xTicks.map((tick, idx) => {
                  const x = padL + (tick / safeMaxElapsed) * plotW;
                  return (
                    <g key={`x-${idx}`}>
                      <line
                        x1={x}
                        x2={x}
                        y1={padT + plotH}
                        y2={padT + plotH + 4}
                        stroke="currentColor"
                        className="text-slate-300 dark:text-slate-600"
                      />
                      <text
                        x={x}
                        y={padT + plotH + 18}
                        textAnchor="middle"
                        className="fill-[var(--pb-text-muted)] text-[10px] font-mono"
                      >
                        {formatActiveElapsedMs(tick)}
                      </text>
                    </g>
                  );
                })}

                {/* Axes border */}
                <line
                  x1={padL}
                  x2={svgW - padR}
                  y1={padT + plotH}
                  y2={padT + plotH}
                  stroke="currentColor"
                  className="text-slate-300 dark:text-slate-600"
                />
                <line
                  x1={padL}
                  x2={padL}
                  y1={padT}
                  y2={padT + plotH}
                  stroke="currentColor"
                  className="text-slate-300 dark:text-slate-600"
                />

                {/* Step-line curves per group */}
                {groupCurves.map((s) => {
                  const sortedPts = [...s.points].sort((a, b) => a.elapsed_ms - b.elapsed_ms);
                  const coords = sortedPts.map((pt) => {
                    const x = padL + (pt.elapsed_ms / safeMaxElapsed) * plotW;
                    const yVal = curveMetric === 'value' ? pt.mean_value : pt.mean_achieved;
                    const y = padT + plotH - (yVal / safeMaxY) * plotH;
                    return { x, y, pt, yVal };
                  });

                  // Build step-after SVG path starting from (0, 0)
                  const pathParts: string[] = [`M ${padL.toFixed(1)} ${(padT + plotH).toFixed(1)}`];
                  let prevY = padT + plotH;
                  for (const c of coords) {
                    pathParts.push(`L ${c.x.toFixed(1)} ${prevY.toFixed(1)}`);
                    pathParts.push(`L ${c.x.toFixed(1)} ${c.y.toFixed(1)}`);
                    prevY = c.y;
                  }
                  if (coords.length > 0) {
                    pathParts.push(`L ${(svgW - padR).toFixed(1)} ${prevY.toFixed(1)}`);
                  }

                  return (
                    <g key={s.key}>
                      <path
                        d={pathParts.join(' ')}
                        fill="none"
                        stroke={s.color}
                        strokeWidth={2.2}
                        strokeLinejoin="round"
                      />
                      {coords.map((c, cIdx) => (
                        <circle
                          key={`${s.key}-${cIdx}`}
                          cx={c.x}
                          cy={c.y}
                          r={3.2}
                          fill={s.color}
                        >
                          <title>
                            {`${s.label} @ ${formatActiveElapsedMs(c.pt.elapsed_ms)}: ${formatNumericWithUnit(
                              c.yVal,
                              undefined,
                              { compact: true }
                            )}`}
                          </title>
                        </circle>
                      ))}
                    </g>
                  );
                })}
              </svg>

              {/* Legend */}
              <div className="flex flex-wrap items-center gap-3 pt-1 text-[11.5px] font-mono">
                {groupCurves.map((s) => (
                  <span key={s.key} className="inline-flex items-center gap-1.5">
                    <span
                      className="w-2.5 h-2.5 rounded-full shrink-0"
                      style={{ backgroundColor: s.color }}
                    />
                    <span className="text-[var(--pb-text-secondary)]">{s.label}</span>
                  </span>
                ))}
              </div>
            </div>
          </div>
        )}
      </div>
    </div>
  );
};
