import React, { useEffect, useId, useMemo, useRef, useState } from 'react';
import {
  AlertTriangle,
  ArrowLeftRight,
  BarChart3,
  Info,
  LineChart as LineChartIcon,
  PieChart as PieChartIcon,
} from 'lucide-react';
import type { AblationReport, Job, Trial } from '../../types/prism';
import { useI18n } from '../../i18n';
import {
  ADDITIVE_METRICS,
  buildChartDataset,
  buildPieDataset,
  type BuiltinChartMetricId,
  CHART_METRIC_IDS,
  type ChartBucketStats,
  type ChartDataset,
  type ChartMetricId,
  type ChartType,
  computeNiceTicks,
  discoverDynamicMetrics,
  extractDynamicMetricName,
  formatMetricValue,
  getAvailableChartAxes,
  getVaryingAxisKeys,
  isDynamicChartMetric,
  OUTCOME_STATUS_AXIS,
  pickDefaultChartConfig,
  type PieDataset,
  truncateLabel,
} from './analysisChartData';
import { formatAxisDisplayName } from './axisCompose';
import { AxisMultiPicker } from './AxisMultiPicker';

export interface AnalysisChartPanelProps {
  job: Job;
  trials: Trial[];
  ablationReport?: AblationReport | null;
  datasetKey?: string;
}

function polarToCartesian(cx: number, cy: number, radius: number, angleDeg: number) {
  const rad = ((angleDeg - 90) * Math.PI) / 180;
  return {
    x: cx + radius * Math.cos(rad),
    y: cy + radius * Math.sin(rad),
  };
}

function describeDonutArc(
  cx: number,
  cy: number,
  outerR: number,
  innerR: number,
  startAngle: number,
  endAngle: number
): string {
  const outerStart = polarToCartesian(cx, cy, outerR, endAngle);
  const outerEnd = polarToCartesian(cx, cy, outerR, startAngle);
  const innerStart = polarToCartesian(cx, cy, innerR, endAngle);
  const innerEnd = polarToCartesian(cx, cy, innerR, startAngle);
  const largeArc = endAngle - startAngle > 180 ? 1 : 0;

  return [
    `M ${outerStart.x.toFixed(2)} ${outerStart.y.toFixed(2)}`,
    `A ${outerR} ${outerR} 0 ${largeArc} 0 ${outerEnd.x.toFixed(2)} ${outerEnd.y.toFixed(2)}`,
    `L ${innerEnd.x.toFixed(2)} ${innerEnd.y.toFixed(2)}`,
    `A ${innerR} ${innerR} 0 ${largeArc} 1 ${innerStart.x.toFixed(2)} ${innerStart.y.toFixed(2)}`,
    'Z',
  ].join(' ');
}

function useContainerWidth(ref: React.RefObject<HTMLDivElement | null>, fallback = 760): number {
  const [width, setWidth] = useState(fallback);

  useEffect(() => {
    const el = ref.current;
    if (!el) return;

    const update = () => {
      const next = Math.floor(el.clientWidth);
      if (next > 0) setWidth(next);
    };
    update();

    if (typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(update);
    observer.observe(el);
    return () => observer.disconnect();
  }, [ref]);

  return width;
}

export const AnalysisChartPanel: React.FC<AnalysisChartPanelProps> = ({
  job,
  trials,
  ablationReport,
  datasetKey,
}) => {
  const { t, locale } = useI18n();
  const [chartType, setChartType] = useState<ChartType>('bar');

  const dynamicMetrics = useMemo(
    () => discoverDynamicMetrics(trials, ablationReport),
    [trials, ablationReport]
  );

  const effectiveDatasetKey = datasetKey ?? job.id;
  const initialDefaults = useMemo(
    () => pickDefaultChartConfig(trials, 'bar', ablationReport),
    [trials, ablationReport]
  );
  const [xAxes, setXAxes] = useState<string[]>(initialDefaults.xAxes);
  const [seriesAxes, setSeriesAxes] = useState<string[]>(initialDefaults.seriesAxes);
  const [metric, setMetric] = useState<ChartMetricId>(initialDefaults.metric);
  const [hiddenSeries, setHiddenSeries] = useState<Set<string>>(() => new Set());

  // Reset axis selections when switching to a different job / multi-job dataset
  const prevJobIdRef = useRef<string>(effectiveDatasetKey);
  useEffect(() => {
    if (prevJobIdRef.current !== effectiveDatasetKey) {
      prevJobIdRef.current = effectiveDatasetKey;
      const nextDefaults = pickDefaultChartConfig(trials, chartType, ablationReport);
      setXAxes(nextDefaults.xAxes);
      setSeriesAxes(nextDefaults.seriesAxes);
      setMetric(nextDefaults.metric);
      setHiddenSeries(new Set());
    }
  }, [effectiveDatasetKey, trials, chartType, ablationReport]);

  // Also initialize smart defaults when trials first populate for a job
  const hadTrialsRef = useRef<boolean>(trials.length > 0);
  useEffect(() => {
    if (!hadTrialsRef.current && trials.length > 0) {
      hadTrialsRef.current = true;
      const nextDefaults = pickDefaultChartConfig(trials, chartType, ablationReport);
      setXAxes(nextDefaults.xAxes);
      setSeriesAxes(nextDefaults.seriesAxes);
      setMetric(nextDefaults.metric);
      setHiddenSeries(new Set());
    } else if (trials.length === 0) {
      hadTrialsRef.current = false;
    }
  }, [trials, chartType, ablationReport]);

  const activeDynamicMetric = useMemo(
    () =>
      isDynamicChartMetric(metric)
        ? dynamicMetrics.find((m) => m.id === metric) ?? null
        : null,
    [metric, dynamicMetrics]
  );

  const getMetricDisplayLabel = (mId: ChartMetricId): string => {
    if (isDynamicChartMetric(mId)) {
      const meta = dynamicMetrics.find((m) => m.id === mId);
      const baseName = meta?.name ?? extractDynamicMetricName(mId);
      const unitSuffix = meta?.unit && !meta.incompatibleUnits ? ` (${meta.unit})` : '';
      const dirSuffix =
        meta?.direction === 'higher'
          ? ' ↑'
          : meta?.direction === 'lower'
            ? ' ↓'
            : '';
      return `${baseName}${unitSuffix}${dirSuffix}`;
    }
    return t.analytics.chart.metrics[mId as BuiltinChartMetricId] ?? mId;
  };

  const availableXAxes = useMemo(
    () => getAvailableChartAxes(trials, chartType),
    [trials, chartType]
  );

  const varyingAxes = useMemo(() => getVaryingAxisKeys(trials), [trials]);

  const effectiveXAxes = useMemo(() => {
    const valid = xAxes.filter((ax) => availableXAxes.includes(ax));
    if (valid.length > 0) return valid;
    return pickDefaultChartConfig(trials, chartType).xAxes;
  }, [availableXAxes, xAxes, trials, chartType]);

  const effectiveXSet = useMemo(() => new Set(effectiveXAxes), [effectiveXAxes]);

  const availableSeriesAxes = useMemo(
    () =>
      availableXAxes.filter(
        (ax) => !effectiveXSet.has(ax) && ax !== OUTCOME_STATUS_AXIS
      ),
    [availableXAxes, effectiveXSet]
  );

  const effectiveSeriesAxes = useMemo(() => {
    if (chartType === 'pie') return [];
    return seriesAxes.filter((ax) => availableSeriesAxes.includes(ax));
  }, [chartType, seriesAxes, availableSeriesAxes]);

  const hasSeries = effectiveSeriesAxes.length > 0;

  const formatAxisOptionLabel = (ax: string): string => {
    if (ax === OUTCOME_STATUS_AXIS) return t.analytics.chart.axisOutcomeStatus;
    if (ax === 'group_key') return t.analytics.chart.axisGroupKey;
    return formatAxisDisplayName(ax, locale, { withPrefix: true });
  };

  const handleSelectChartType = (nextType: ChartType) => {
    if (nextType === chartType) return;
    setChartType(nextType);
    setHiddenSeries(new Set());

    if (nextType === 'pie') {
      if (varyingAxes.length === 0) {
        setXAxes([OUTCOME_STATUS_AXIS]);
        if (!ADDITIVE_METRICS.has(metric) || metric === 'passed_count') {
          setMetric('trial_count');
        }
      } else if (
        !ADDITIVE_METRICS.has(metric) &&
        effectiveXAxes.length === 1 &&
        effectiveXAxes[0] === OUTCOME_STATUS_AXIS
      ) {
        setMetric('trial_count');
      }
    } else {
      // Switching from Pie to Bar/Line
      if (effectiveXAxes.includes(OUTCOME_STATUS_AXIS)) {
        const defaults = pickDefaultChartConfig(trials, nextType);
        setXAxes(defaults.xAxes);
        setSeriesAxes(defaults.seriesAxes);
      }
    }
  };

  const handleChangeXAxes = (nextX: string[]) => {
    if (nextX.length === 0) return;
    setXAxes(nextX);
    setHiddenSeries(new Set());
    const nextXSet = new Set(nextX);
    setSeriesAxes((prev) => prev.filter((ax) => !nextXSet.has(ax)));
    if (nextX.length === 1 && nextX[0] === OUTCOME_STATUS_AXIS) {
      if (
        metric !== 'trial_count' &&
        metric !== 'total_cost' &&
        metric !== 'total_tokens'
      ) {
        setMetric('trial_count');
      }
    }
  };

  const handleChangeSeriesAxes = (nextSeries: string[]) => {
    setSeriesAxes(nextSeries);
    setHiddenSeries(new Set());
  };

  const handleSwapAxes = () => {
    if (!hasSeries) return;
    const prevX = effectiveXAxes;
    const prevS = effectiveSeriesAxes;
    setXAxes(prevS);
    setSeriesAxes(prevX);
    setHiddenSeries(new Set());
  };

  const toggleSeriesVisibility = (seriesKey: string) => {
    setHiddenSeries((prev) => {
      const next = new Set(prev);
      if (next.has(seriesKey)) {
        next.delete(seriesKey);
      } else {
        next.add(seriesKey);
      }
      return next;
    });
  };

  const cartesianDataset = useMemo(
    () =>
      buildChartDataset({
        trials,
        xAxis: effectiveXAxes,
        seriesAxis: effectiveSeriesAxes,
        metric,
        ablationReport,
        metricUnit: activeDynamicMetric?.unit,
        metricDirection: activeDynamicMetric?.direction,
        fallbackCurrency: job.currency,
        baselineLabel: t.analytics.baselineConfigLabel,
        singleSeriesLabel: getMetricDisplayLabel(metric),
        statusLabels: t.monitor.statuses,
        locale,
      }),
    [
      trials,
      effectiveXAxes,
      effectiveSeriesAxes,
      metric,
      ablationReport,
      activeDynamicMetric,
      job.currency,
      t.analytics.baselineConfigLabel,
      t.analytics.chart.metrics,
      t.monitor.statuses,
      locale,
      dynamicMetrics,
    ]
  );

  const pieDataset = useMemo(
    () =>
      buildPieDataset({
        trials,
        categoryAxis: effectiveXAxes,
        metric,
        ablationReport,
        metricUnit: activeDynamicMetric?.unit,
        fallbackCurrency: job.currency,
        baselineLabel: t.analytics.baselineConfigLabel,
        statusLabels: t.monitor.statuses,
        locale,
      }),
    [
      trials,
      effectiveXAxes,
      metric,
      ablationReport,
      activeDynamicMetric,
      job.currency,
      t.analytics.baselineConfigLabel,
      t.monitor.statuses,
      locale,
    ]
  );

  return (
    <div className="space-y-4">
      {/* Controls Bar */}
      <div className="flex flex-wrap items-center gap-3 text-[12.5px] pb-3 border-b border-[var(--pb-border)]">
        {/* Chart Type Pills */}
        <div
          role="tablist"
          aria-label={t.analytics.chartTypeAria}
          className="inline-flex items-center p-0.5 rounded-lg bg-[var(--pb-surface-2)] border border-[var(--pb-border)]"
        >
          {(
            [
              { id: 'bar' as const, label: t.analytics.chart.typeBar, icon: BarChart3 },
              { id: 'line' as const, label: t.analytics.chart.typeLine, icon: LineChartIcon },
              { id: 'pie' as const, label: t.analytics.chart.typePie, icon: PieChartIcon },
            ]
          ).map((item) => {
            const Icon = item.icon;
            const active = chartType === item.id;
            return (
              <button
                key={item.id}
                type="button"
                role="tab"
                aria-selected={active}
                onClick={() => handleSelectChartType(item.id)}
                className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md text-[12px] font-semibold transition cursor-pointer ${
                  active
                    ? 'bg-blue-600 text-white shadow-xs'
                    : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                }`}
              >
                <Icon className="w-3.5 h-3.5" />
                <span>{item.label}</span>
              </button>
            );
          })}
        </div>

        {/* X-Axis / Category Composable Selector */}
        <div className="flex items-center gap-1.5">
          <span className="text-[var(--pb-text-muted)] font-medium">
            {chartType === 'pie'
              ? t.analytics.chart.categoryLabel
              : t.analytics.chart.xAxisLabel}
            :
          </span>
          <AxisMultiPicker
            value={effectiveXAxes}
            onChange={handleChangeXAxes}
            availableAxes={availableXAxes}
            varyingAxes={varyingAxes}
            allowEmpty={false}
            standaloneAxes={
              chartType === 'pie' ? ['group_key', OUTCOME_STATUS_AXIS] : ['group_key']
            }
            formatAxisName={formatAxisOptionLabel}
            ariaLabel={
              chartType === 'pie'
                ? t.analytics.chart.categoryLabel
                : t.analytics.chart.xAxisLabel
            }
          />
        </div>

        {/* Y-Axis / Metric Selector */}
        <label className="flex items-center gap-1.5">
          <span className="text-[var(--pb-text-muted)] font-medium">
            {chartType === 'pie'
              ? t.analytics.chart.metricLabel
              : t.analytics.chart.yAxisLabel}
            :
          </span>
          <select
            value={metric}
            onChange={(e) => setMetric(e.target.value as ChartMetricId)}
            className="px-2.5 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[12px] font-medium text-[var(--pb-text)] cursor-pointer"
          >
            {dynamicMetrics.length > 0 && (
              <optgroup label={t.analytics.chart.dynamicMetricsGroup}>
                {dynamicMetrics.map((dm) => (
                  <option key={dm.id} value={dm.id}>
                    {getMetricDisplayLabel(dm.id)}
                  </option>
                ))}
              </optgroup>
            )}
            <optgroup label={t.analytics.chart.builtinMetricsGroup}>
              {CHART_METRIC_IDS.map((mId) => (
                <option key={mId} value={mId}>
                  {t.analytics.chart.metrics[mId]}
                </option>
              ))}
            </optgroup>
          </select>
        </label>

        {/* Series / Group-By Composable Selector (Bar & Line only) */}
        {chartType !== 'pie' && (
          <div className="flex items-center gap-1.5">
            <span className="text-[var(--pb-text-muted)] font-medium">
              {t.analytics.chart.seriesLabel}:
            </span>
            <AxisMultiPicker
              value={effectiveSeriesAxes}
              onChange={handleChangeSeriesAxes}
              availableAxes={availableSeriesAxes}
              varyingAxes={varyingAxes}
              allowEmpty={true}
              emptyLabel={t.analytics.chart.seriesNone}
              standaloneAxes={['group_key']}
              formatAxisName={formatAxisOptionLabel}
              ariaLabel={t.analytics.chart.seriesLabel}
            />

            {hasSeries && (
              <button
                type="button"
                onClick={handleSwapAxes}
                title={t.analytics.chart.swapAxesTitle}
                className="p-1.5 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface-2)] hover:border-blue-500 hover:text-blue-600 dark:hover:text-blue-400 text-[var(--pb-text-muted)] transition cursor-pointer"
              >
                <ArrowLeftRight className="w-3.5 h-3.5" />
              </button>
            )}
          </div>
        )}
      </div>

      {(activeDynamicMetric?.incompatibleUnits ||
        activeDynamicMetric?.incompatibleDirections) && (
        <div className="flex items-center gap-2 text-[12px] px-3 py-2 rounded-lg border border-amber-300 dark:border-amber-800 bg-amber-50 dark:bg-amber-950/40 text-amber-800 dark:text-amber-200">
          <AlertTriangle className="w-4 h-4 shrink-0" />
          <span>{t.analytics.incompatibleUnitsWarn}</span>
        </div>
      )}

      {/* Empty State */}
      {trials.length === 0 ? (
        <div className="py-14 text-center text-[13px] text-[var(--pb-text-muted)] rounded-lg bg-[var(--pb-surface-2)] border border-dashed border-[var(--pb-border)]">
          {t.analytics.chart.emptyData}
        </div>
      ) : chartType === 'pie' ? (
        <PieChartRenderer
          dataset={pieDataset}
          metricLabel={getMetricDisplayLabel(pieDataset.metric)}
        />
      ) : chartType === 'bar' ? (
        <BarChartRenderer
          dataset={cartesianDataset}
          isMultiSeries={hasSeries}
          hiddenSeries={hiddenSeries}
          onToggleSeries={toggleSeriesVisibility}
        />
      ) : (
        <LineChartRenderer
          dataset={cartesianDataset}
          isMultiSeries={hasSeries}
          hiddenSeries={hiddenSeries}
          onToggleSeries={toggleSeriesVisibility}
        />
      )}
    </div>
  );
};

// =========================================================================
// Shared Interactive Series Legend
// =========================================================================

interface SeriesLegendProps {
  series: ChartDataset['series'];
  hiddenSeries: Set<string>;
  onToggleSeries: (key: string) => void;
}

const SeriesLegend: React.FC<SeriesLegendProps> = ({
  series,
  hiddenSeries,
  onToggleSeries,
}) => {
  const { t } = useI18n();
  return (
    <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
      <div className="flex flex-wrap items-center gap-1.5">
        {series.map((s) => {
          const isHidden = hiddenSeries.has(s.key);
          return (
            <button
              key={s.key}
              type="button"
              onClick={() => onToggleSeries(s.key)}
              title={s.fullLabel ?? s.label}
              className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border text-[11.5px] font-mono transition cursor-pointer ${
                isHidden
                  ? 'border-[var(--pb-border)] bg-transparent text-[var(--pb-text-muted)] opacity-50 line-through'
                  : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-blue-400'
              }`}
            >
              <span
                className="w-2.5 h-2.5 rounded-full shrink-0"
                style={{ backgroundColor: s.color }}
              />
              <span className="max-w-[180px] truncate">{s.label}</span>
            </button>
          );
        })}
      </div>
      <span className="text-[11px] text-[var(--pb-text-muted)]">
        {t.analytics.chart.legendToggleHint}
      </span>
    </div>
  );
};

// =========================================================================
// Tooltip Details Formatter Helper
// =========================================================================

interface BucketMetaTextProps {
  metric: ChartMetricId;
  stats: ChartBucketStats;
}

const BucketMetaText: React.FC<BucketMetaTextProps> = ({ metric, stats }) => {
  const { t } = useI18n();
  if (metric === 'pass_rate') {
    return (
      <span className="text-[10.5px] text-[var(--pb-text-muted)] font-mono tabular-nums">
        ({stats.passedCount}/{stats.validCount}
        {stats.errorCount > 0
          ? `, ${stats.errorCount} ${t.analytics.chart.tooltipErrors}`
          : ''}
        , n={stats.trialCount})
      </span>
    );
  }
  return (
    <span className="text-[10.5px] text-[var(--pb-text-muted)] font-mono tabular-nums">
      (n={stats.trialCount})
    </span>
  );
};

// =========================================================================
// 1. Bar Chart (SVG)
// =========================================================================

interface CartesianChartProps {
  dataset: ChartDataset;
  isMultiSeries: boolean;
  hiddenSeries: Set<string>;
  onToggleSeries: (key: string) => void;
}

const BarChartRenderer: React.FC<CartesianChartProps> = ({
  dataset,
  isMultiSeries,
  hiddenSeries,
  onToggleSeries,
}) => {
  const { t } = useI18n();
  const wrapperRef = useRef<HTMLDivElement | null>(null);
  const containerWidth = useContainerWidth(wrapperRef, 760);

  const [hoverInfo, setHoverInfo] = useState<{
    catIdx: number;
    seriesKey?: string;
    mouseX: number;
    mouseY: number;
  } | null>(null);

  const visibleSeries = useMemo(
    () => dataset.series.filter((s) => !hiddenSeries.has(s.key)),
    [dataset.series, hiddenSeries]
  );

  const visibleMax = useMemo(() => {
    let m = 0;
    for (const s of visibleSeries) {
      for (const p of s.points) {
        if (p.hasData && p.value > m) m = p.value;
      }
    }
    return m;
  }, [visibleSeries]);

  const { domainMax, ticks } = useMemo(
    () => computeNiceTicks(visibleMax, dataset.metric, 5),
    [visibleMax, dataset.metric]
  );

  const catCount = dataset.categories.length;
  const maxCatLabelLen = useMemo(
    () => dataset.categories.reduce((mx, c) => Math.max(mx, c.label.length), 0),
    [dataset.categories]
  );
  const rotateX = catCount > 6 || maxCatLabelLen > 14;

  const yTickLabels = useMemo(
    () =>
      ticks.map((v) =>
        formatMetricValue(dataset.metric, v, dataset.currency, {
          compact: true,
          unit: dataset.metricUnit,
        })
      ),
    [ticks, dataset.metric, dataset.currency, dataset.metricUnit]
  );
  const maxYTickChars = yTickLabels.reduce((mx, s) => Math.max(mx, s.length), 3);

  const marginLeft = Math.max(54, Math.min(86, maxYTickChars * 7.5 + 16));
  const marginRight = 20;
  const marginTop = 26;
  const marginBottom = rotateX ? 104 : 40;
  const plotHeight = 250;
  const svgHeight = marginTop + plotHeight + marginBottom;

  const seriesCount = Math.max(1, visibleSeries.length);
  const minSlotWidth = isMultiSeries ? Math.max(56, seriesCount * 20 + 20) : 52;
  const svgWidth = Math.max(
    containerWidth,
    marginLeft + marginRight + Math.max(1, catCount) * minSlotWidth
  );
  const plotWidth = svgWidth - marginLeft - marginRight;
  const slotWidth = plotWidth / Math.max(1, catCount);

  const groupWidth = Math.min(slotWidth * 0.72, isMultiSeries ? Math.max(44, seriesCount * 36) : 56);
  const barGap = isMultiSeries ? Math.min(4, Math.max(2, groupWidth * 0.06)) : 0;
  const barWidth = Math.max(
    6,
    (groupWidth - barGap * (seriesCount - 1)) / seriesCount
  );

  const showValueLabels =
    visibleSeries.length * catCount <= 16 && barWidth >= 24;

  const yPos = (val: number) =>
    marginTop + plotHeight - (Math.max(0, val) / Math.max(1e-9, domainMax)) * plotHeight;

  const handleMouseMove = (
    e: React.MouseEvent<SVGRectElement>,
    catIdx: number,
    seriesKey?: string
  ) => {
    const rect = wrapperRef.current?.getBoundingClientRect();
    if (!rect) return;
    setHoverInfo({
      catIdx,
      seriesKey,
      mouseX: e.clientX - rect.left,
      mouseY: e.clientY - rect.top,
    });
  };

  if (visibleSeries.length === 0) {
    return (
      <div className="space-y-3">
        <div className="py-12 text-center text-[13px] text-[var(--pb-text-muted)] rounded-lg bg-[var(--pb-surface-2)] border border-dashed border-[var(--pb-border)]">
          {t.analytics.chart.allSeriesHidden}
        </div>
        {isMultiSeries && (
          <SeriesLegend
            series={dataset.series}
            hiddenSeries={hiddenSeries}
            onToggleSeries={onToggleSeries}
          />
        )}
      </div>
    );
  }

  const hoveredCategory =
    hoverInfo != null ? dataset.categories[hoverInfo.catIdx] : null;
  const flipTooltipLeft = hoverInfo != null && hoverInfo.mouseX > containerWidth * 0.62;

  return (
    <div className="space-y-3">
      <div ref={wrapperRef} className="relative">
        <div className="overflow-x-auto">
          <svg
            width={svgWidth}
            height={svgHeight}
            className="block select-none"
            role="img"
            aria-label={t.analytics.chart.typeBar}
            onMouseLeave={() => setHoverInfo(null)}
          >
            {/* Horizontal gridlines & Y ticks */}
            {ticks.map((tickVal, idx) => {
              const y = yPos(tickVal);
              const isZero = idx === 0;
              return (
                <g key={tickVal}>
                  <line
                    x1={marginLeft}
                    x2={svgWidth - marginRight}
                    y1={y}
                    y2={y}
                    stroke={isZero ? 'var(--pb-border-strong)' : 'var(--pb-border)'}
                    strokeWidth={isZero ? 1.2 : 1}
                    strokeDasharray={isZero ? undefined : '3 3'}
                  />
                  <text
                    x={marginLeft - 10}
                    y={y + 3.5}
                    textAnchor="end"
                    fill="var(--pb-text-muted)"
                    fontSize={11}
                    className="font-mono tabular-nums"
                  >
                    {yTickLabels[idx]}
                  </text>
                </g>
              );
            })}

            {/* Category columns & bars */}
            {dataset.categories.map((cat, catIdx) => {
              const slotX = marginLeft + catIdx * slotWidth;
              const centerX = slotX + slotWidth / 2;
              const groupStartX =
                centerX - (barWidth * seriesCount + barGap * (seriesCount - 1)) / 2;
              const isHoveredCat = hoverInfo?.catIdx === catIdx;

              return (
                <g key={cat.key}>
                  {/* Hover backdrop band */}
                  {isHoveredCat && (
                    <rect
                      x={slotX + 2}
                      y={marginTop}
                      width={Math.max(4, slotWidth - 4)}
                      height={plotHeight}
                      rx={6}
                      fill="var(--pb-accent-soft)"
                      opacity={0.75}
                    />
                  )}

                  {/* Full-column hit target so even 0-height bars trigger tooltips */}
                  <rect
                    x={slotX}
                    y={marginTop}
                    width={slotWidth}
                    height={plotHeight}
                    fill="transparent"
                    onMouseMove={(e) => handleMouseMove(e, catIdx)}
                  />

                  {/* Bars for each visible series */}
                  {visibleSeries.map((s, sIdx) => {
                    const pt = s.points[catIdx];
                    if (!pt || !pt.hasData) return null;
                    const barX = groupStartX + sIdx * (barWidth + barGap);
                    const valY = yPos(pt.value);
                    const barH = Math.max(0, marginTop + plotHeight - valY);
                    const isFocused =
                      !hoverInfo ||
                      (hoverInfo.catIdx === catIdx &&
                        (!hoverInfo.seriesKey || hoverInfo.seriesKey === s.key));

                    return (
                      <g key={s.key}>
                        <rect
                          x={barX}
                          y={valY}
                          width={barWidth}
                          height={Math.max(pt.value > 0 ? 2 : 0, barH)}
                          rx={Math.min(4, barWidth / 2)}
                          fill={s.color}
                          opacity={isFocused ? 0.95 : 0.45}
                          className="transition-opacity duration-150 cursor-pointer"
                          onMouseMove={(e) => handleMouseMove(e, catIdx, s.key)}
                        />
                        {showValueLabels && pt.value > 0 && (
                          <text
                            x={barX + barWidth / 2}
                            y={Math.max(12, valY - 6)}
                            textAnchor="middle"
                            fill="var(--pb-text-secondary)"
                            fontSize={10.5}
                            className="font-mono tabular-nums pointer-events-none"
                          >
                            {formatMetricValue(dataset.metric, pt.value, dataset.currency, {
                              compact: true,
                              unit: dataset.metricUnit,
                            })}
                          </text>
                        )}
                      </g>
                    );
                  })}

                  {/* X-Axis label */}
                  {rotateX ? (
                    <g transform={`translate(${centerX}, ${marginTop + plotHeight + 10})`}>
                      <text
                        transform="rotate(-35)"
                        textAnchor="end"
                        fill={isHoveredCat ? 'var(--pb-text)' : 'var(--pb-text-muted)'}
                        fontSize={11}
                        fontWeight={isHoveredCat ? 600 : 400}
                        className="font-mono"
                      >
                        {truncateLabel(cat.label, 28)}
                      </text>
                    </g>
                  ) : (
                    <text
                      x={centerX}
                      y={marginTop + plotHeight + 22}
                      textAnchor="middle"
                      fill={isHoveredCat ? 'var(--pb-text)' : 'var(--pb-text-muted)'}
                      fontSize={11.5}
                      fontWeight={isHoveredCat ? 600 : 400}
                      className="font-mono"
                    >
                      {truncateLabel(cat.label, 18)}
                    </text>
                  )}
                </g>
              );
            })}
          </svg>
        </div>

        {/* Floating Tooltip */}
        {hoverInfo && hoveredCategory && (
          <div
            className="pointer-events-none absolute z-20 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] shadow-lg px-3 py-2.5 text-[12px] min-w-[190px] max-w-[300px]"
            style={{
              left: flipTooltipLeft
                ? Math.max(8, hoverInfo.mouseX - 220)
                : Math.min(Math.max(8, containerWidth - 240), hoverInfo.mouseX + 14),
              top: Math.max(8, Math.min(svgHeight - 110, hoverInfo.mouseY - 24)),
            }}
          >
            <div className="font-mono font-bold text-[12px] text-[var(--pb-text)] break-all pb-1.5 mb-1.5 border-b border-[var(--pb-border)]">
              {hoveredCategory.fullLabel ?? hoveredCategory.label}
            </div>
            <div className="space-y-1">
              {visibleSeries.map((s) => {
                const pt = s.points[hoverInfo.catIdx];
                const isDirect = hoverInfo.seriesKey === s.key;
                return (
                  <div
                    key={s.key}
                    className={`flex items-center justify-between gap-3 ${
                      isDirect ? 'font-bold text-[var(--pb-text)]' : 'text-[var(--pb-text-secondary)]'
                    }`}
                  >
                    <div className="flex items-center gap-1.5 min-w-0">
                      <span
                        className="w-2 h-2 rounded-full shrink-0"
                        style={{ backgroundColor: s.color }}
                      />
                      <span className="truncate font-mono text-[11.5px]" title={s.fullLabel ?? s.label}>
                        {s.label}
                      </span>
                    </div>
                    <div className="flex items-center gap-1.5 shrink-0 font-mono tabular-nums">
                      {pt && pt.hasData ? (
                        <>
                          <span className="font-semibold text-[var(--pb-text)]">
                            {formatMetricValue(dataset.metric, pt.value, dataset.currency, {
                              unit: dataset.metricUnit,
                            })}
                          </span>
                          <BucketMetaText metric={dataset.metric} stats={pt} />
                        </>
                      ) : (
                        <span className="text-[var(--pb-text-muted)]">—</span>
                      )}
                    </div>
                  </div>
                );
              })}
            </div>
          </div>
        )}
      </div>

      {isMultiSeries && (
        <SeriesLegend
          series={dataset.series}
          hiddenSeries={hiddenSeries}
          onToggleSeries={onToggleSeries}
        />
      )}
    </div>
  );
};

// =========================================================================
// 2. Line Chart (SVG)
// =========================================================================

const LineChartRenderer: React.FC<CartesianChartProps> = ({
  dataset,
  isMultiSeries,
  hiddenSeries,
  onToggleSeries,
}) => {
  const { t } = useI18n();
  const gradientId = useId();
  const wrapperRef = useRef<HTMLDivElement | null>(null);
  const containerWidth = useContainerWidth(wrapperRef, 760);

  const [hoverInfo, setHoverInfo] = useState<{
    catIdx: number;
    mouseX: number;
    mouseY: number;
  } | null>(null);

  const visibleSeries = useMemo(
    () => dataset.series.filter((s) => !hiddenSeries.has(s.key)),
    [dataset.series, hiddenSeries]
  );

  const visibleMax = useMemo(() => {
    let m = 0;
    for (const s of visibleSeries) {
      for (const p of s.points) {
        if (p.hasData && p.value > m) m = p.value;
      }
    }
    return m;
  }, [visibleSeries]);

  const { domainMax, ticks } = useMemo(
    () => computeNiceTicks(visibleMax, dataset.metric, 5),
    [visibleMax, dataset.metric]
  );

  const catCount = dataset.categories.length;
  const maxCatLabelLen = useMemo(
    () => dataset.categories.reduce((mx, c) => Math.max(mx, c.label.length), 0),
    [dataset.categories]
  );
  const rotateX = catCount > 6 || maxCatLabelLen > 14;

  const yTickLabels = useMemo(
    () =>
      ticks.map((v) =>
        formatMetricValue(dataset.metric, v, dataset.currency, {
          compact: true,
          unit: dataset.metricUnit,
        })
      ),
    [ticks, dataset.metric, dataset.currency, dataset.metricUnit]
  );
  const maxYTickChars = yTickLabels.reduce((mx, s) => Math.max(mx, s.length), 3);

  const marginLeft = Math.max(54, Math.min(86, maxYTickChars * 7.5 + 16));
  const marginRight = 24;
  const marginTop = 24;
  const marginBottom = rotateX ? 104 : 40;
  const plotHeight = 250;
  const svgHeight = marginTop + plotHeight + marginBottom;

  const minStepWidth = 56;
  const svgWidth = Math.max(
    containerWidth,
    marginLeft + marginRight + Math.max(1, catCount) * minStepWidth
  );
  const plotWidth = svgWidth - marginLeft - marginRight;

  const xPos = (idx: number) => {
    if (catCount <= 1) return marginLeft + plotWidth / 2;
    const padX = Math.min(36, plotWidth / (catCount * 2));
    return marginLeft + padX + (idx / (catCount - 1)) * (plotWidth - padX * 2);
  };

  const yPos = (val: number) =>
    marginTop + plotHeight - (Math.max(0, val) / Math.max(1e-9, domainMax)) * plotHeight;

  const handleMouseMove = (e: React.MouseEvent<SVGRectElement>, catIdx: number) => {
    const rect = wrapperRef.current?.getBoundingClientRect();
    if (!rect) return;
    setHoverInfo({
      catIdx,
      mouseX: e.clientX - rect.left,
      mouseY: e.clientY - rect.top,
    });
  };

  if (visibleSeries.length === 0) {
    return (
      <div className="space-y-3">
        <div className="py-12 text-center text-[13px] text-[var(--pb-text-muted)] rounded-lg bg-[var(--pb-surface-2)] border border-dashed border-[var(--pb-border)]">
          {t.analytics.chart.allSeriesHidden}
        </div>
        {isMultiSeries && (
          <SeriesLegend
            series={dataset.series}
            hiddenSeries={hiddenSeries}
            onToggleSeries={onToggleSeries}
          />
        )}
      </div>
    );
  }

  const singleVisibleSeries = visibleSeries.length === 1 ? visibleSeries[0] : null;
  const hoveredCategory =
    hoverInfo != null ? dataset.categories[hoverInfo.catIdx] : null;
  const flipTooltipLeft = hoverInfo != null && hoverInfo.mouseX > containerWidth * 0.62;

  // Build path string breaking cleanly across missing data points
  const buildLinePath = (points: ChartBucketStats[]) => {
    let d = '';
    let drawing = false;
    points.forEach((pt, idx) => {
      if (!pt.hasData) {
        drawing = false;
        return;
      }
      const x = xPos(idx).toFixed(2);
      const y = yPos(pt.value).toFixed(2);
      d += drawing ? ` L ${x} ${y}` : ` M ${x} ${y}`;
      drawing = true;
    });
    return d.trim();
  };

  // Build area path for single-series subtle gradient fill
  const buildAreaPath = (points: ChartBucketStats[]) => {
    const validIndices = points
      .map((pt, idx) => (pt.hasData ? idx : -1))
      .filter((idx) => idx >= 0);
    if (validIndices.length < 2) return '';
    // Only fill contiguous single segment cleanly
    const isContiguous =
      validIndices[validIndices.length - 1] - validIndices[0] + 1 === validIndices.length;
    if (!isContiguous) return '';
    const linePart = buildLinePath(points);
    const lastX = xPos(validIndices[validIndices.length - 1]).toFixed(2);
    const firstX = xPos(validIndices[0]).toFixed(2);
    const baseY = (marginTop + plotHeight).toFixed(2);
    return `${linePart} L ${lastX} ${baseY} L ${firstX} ${baseY} Z`;
  };

  return (
    <div className="space-y-3">
      <div ref={wrapperRef} className="relative">
        <div className="overflow-x-auto">
          <svg
            width={svgWidth}
            height={svgHeight}
            className="block select-none"
            role="img"
            aria-label={t.analytics.chart.typeLine}
            onMouseLeave={() => setHoverInfo(null)}
          >
            {singleVisibleSeries && (
              <defs>
                <linearGradient id={gradientId} x1="0" y1="0" x2="0" y2="1">
                  <stop offset="0%" stopColor={singleVisibleSeries.color} stopOpacity={0.22} />
                  <stop offset="100%" stopColor={singleVisibleSeries.color} stopOpacity={0.01} />
                </linearGradient>
              </defs>
            )}

            {/* Horizontal gridlines & Y ticks */}
            {ticks.map((tickVal, idx) => {
              const y = yPos(tickVal);
              const isZero = idx === 0;
              return (
                <g key={tickVal}>
                  <line
                    x1={marginLeft}
                    x2={svgWidth - marginRight}
                    y1={y}
                    y2={y}
                    stroke={isZero ? 'var(--pb-border-strong)' : 'var(--pb-border)'}
                    strokeWidth={isZero ? 1.2 : 1}
                    strokeDasharray={isZero ? undefined : '3 3'}
                  />
                  <text
                    x={marginLeft - 10}
                    y={y + 3.5}
                    textAnchor="end"
                    fill="var(--pb-text-muted)"
                    fontSize={11}
                    className="font-mono tabular-nums"
                  >
                    {yTickLabels[idx]}
                  </text>
                </g>
              );
            })}

            {/* Subtle area fill for single series */}
            {singleVisibleSeries && (() => {
              const areaD = buildAreaPath(singleVisibleSeries.points);
              return areaD ? <path d={areaD} fill={`url(#${gradientId})`} /> : null;
            })()}

            {/* Vertical hover crosshair */}
            {hoverInfo != null && (
              <line
                x1={xPos(hoverInfo.catIdx)}
                x2={xPos(hoverInfo.catIdx)}
                y1={marginTop}
                y2={marginTop + plotHeight}
                stroke="var(--pb-border-strong)"
                strokeWidth={1.25}
                strokeDasharray="4 3"
              />
            )}

            {/* Series polylines */}
            {visibleSeries.map((s) => {
              const pathD = buildLinePath(s.points);
              if (!pathD) return null;
              return (
                <path
                  key={`line-${s.key}`}
                  d={pathD}
                  fill="none"
                  stroke={s.color}
                  strokeWidth={2.25}
                  strokeLinecap="round"
                  strokeLinejoin="round"
                />
              );
            })}

            {/* Data point markers */}
            {visibleSeries.map((s) =>
              s.points.map((pt, idx) => {
                if (!pt.hasData) return null;
                const cx = xPos(idx);
                const cy = yPos(pt.value);
                const isHovered = hoverInfo?.catIdx === idx;
                return (
                  <circle
                    key={`pt-${s.key}-${idx}`}
                    cx={cx}
                    cy={cy}
                    r={isHovered ? 5.5 : 3.75}
                    fill={isHovered ? s.color : 'var(--pb-surface)'}
                    stroke={s.color}
                    strokeWidth={2.25}
                    className="transition-all duration-100 pointer-events-none"
                  />
                );
              })
            )}

            {/* X-Axis labels & invisible column hover zones */}
            {dataset.categories.map((cat, idx) => {
              const cx = xPos(idx);
              const prevX = idx > 0 ? (xPos(idx - 1) + cx) / 2 : marginLeft;
              const nextX =
                idx < catCount - 1 ? (cx + xPos(idx + 1)) / 2 : svgWidth - marginRight;
              const hitW = Math.max(8, nextX - prevX);
              const isHovered = hoverInfo?.catIdx === idx;

              return (
                <g key={cat.key}>
                  <rect
                    x={prevX}
                    y={marginTop}
                    width={hitW}
                    height={plotHeight}
                    fill="transparent"
                    className="cursor-crosshair"
                    onMouseMove={(e) => handleMouseMove(e, idx)}
                  />
                  {rotateX ? (
                    <g transform={`translate(${cx}, ${marginTop + plotHeight + 10})`}>
                      <text
                        transform="rotate(-35)"
                        textAnchor="end"
                        fill={isHovered ? 'var(--pb-text)' : 'var(--pb-text-muted)'}
                        fontSize={11}
                        fontWeight={isHovered ? 600 : 400}
                        className="font-mono"
                      >
                        {truncateLabel(cat.label, 28)}
                      </text>
                    </g>
                  ) : (
                    <text
                      x={cx}
                      y={marginTop + plotHeight + 22}
                      textAnchor="middle"
                      fill={isHovered ? 'var(--pb-text)' : 'var(--pb-text-muted)'}
                      fontSize={11.5}
                      fontWeight={isHovered ? 600 : 400}
                      className="font-mono"
                    >
                      {truncateLabel(cat.label, 18)}
                    </text>
                  )}
                </g>
              );
            })}
          </svg>
        </div>

        {/* Floating Tooltip */}
        {hoverInfo && hoveredCategory && (
          <div
            className="pointer-events-none absolute z-20 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] shadow-lg px-3 py-2.5 text-[12px] min-w-[200px] max-w-[310px]"
            style={{
              left: flipTooltipLeft
                ? Math.max(8, hoverInfo.mouseX - 230)
                : Math.min(Math.max(8, containerWidth - 250), hoverInfo.mouseX + 16),
              top: Math.max(8, Math.min(svgHeight - 110, hoverInfo.mouseY - 24)),
            }}
          >
            <div className="font-mono font-bold text-[12px] text-[var(--pb-text)] break-all pb-1.5 mb-1.5 border-b border-[var(--pb-border)]">
              {hoveredCategory.fullLabel ?? hoveredCategory.label}
            </div>
            <div className="space-y-1">
              {visibleSeries.map((s) => {
                const pt = s.points[hoverInfo.catIdx];
                return (
                  <div
                    key={s.key}
                    className="flex items-center justify-between gap-3 text-[var(--pb-text-secondary)]"
                  >
                    <div className="flex items-center gap-1.5 min-w-0">
                      <span
                        className="w-2.5 h-0.5 rounded-full shrink-0"
                        style={{ backgroundColor: s.color }}
                      />
                      <span className="truncate font-mono text-[11.5px]" title={s.fullLabel ?? s.label}>
                        {s.label}
                      </span>
                    </div>
                    <div className="flex items-center gap-1.5 shrink-0 font-mono tabular-nums">
                      {pt && pt.hasData ? (
                        <>
                          <span className="font-semibold text-[var(--pb-text)]">
                            {formatMetricValue(dataset.metric, pt.value, dataset.currency, {
                              unit: dataset.metricUnit,
                            })}
                          </span>
                          <BucketMetaText metric={dataset.metric} stats={pt} />
                        </>
                      ) : (
                        <span className="text-[var(--pb-text-muted)]">—</span>
                      )}
                    </div>
                  </div>
                );
              })}
            </div>
          </div>
        )}
      </div>

      {isMultiSeries && (
        <SeriesLegend
          series={dataset.series}
          hiddenSeries={hiddenSeries}
          onToggleSeries={onToggleSeries}
        />
      )}
    </div>
  );
};

// =========================================================================
// 3. Pie / Donut Chart (SVG)
// =========================================================================

interface PieChartRendererProps {
  dataset: PieDataset;
  metricLabel: string;
}

const PieChartRenderer: React.FC<PieChartRendererProps> = ({ dataset, metricLabel }) => {
  const { t } = useI18n();
  const svgWrapRef = useRef<HTMLDivElement | null>(null);
  const [hoveredKey, setHoveredKey] = useState<string | null>(null);
  const [tooltipPos, setTooltipPos] = useState<{ x: number; y: number } | null>(null);

  const nonZeroSlices = useMemo(
    () => dataset.slices.filter((s) => s.value !== 0),
    [dataset.slices]
  );

  const hoveredSlice = useMemo(
    () => dataset.slices.find((s) => s.key === hoveredKey) ?? null,
    [dataset.slices, hoveredKey]
  );

  const size = 264;
  const cx = size / 2;
  const cy = size / 2;
  const outerR = 104;
  const innerR = 62;

  const sliceGeometry = useMemo(() => {
    let currentAngle = 0;
    return nonZeroSlices.map((slice) => {
      const sweep = slice.share * 360;
      const startAngle = currentAngle;
      const endAngle = currentAngle + sweep;
      currentAngle = endAngle;
      return { slice, startAngle, endAngle, sweep };
    });
  }, [nonZeroSlices]);

  const handleSvgSliceMove = (e: React.MouseEvent<SVGElement>, key: string) => {
    const rect = svgWrapRef.current?.getBoundingClientRect();
    setHoveredKey(key);
    if (rect) {
      setTooltipPos({
        x: e.clientX - rect.left,
        y: e.clientY - rect.top,
      });
    }
  };

  const centerHeading = hoveredSlice
    ? `${(hoveredSlice.share * 100).toFixed(1)}%`
    : formatMetricValue(
        dataset.metric,
        dataset.isAdditiveMetric ? dataset.totalValue : dataset.averageValue,
        dataset.currency,
        { compact: true, unit: dataset.metricUnit }
      );

  const centerSubLabel = hoveredSlice
    ? truncateLabel(hoveredSlice.label, 14)
    : dataset.isAdditiveMetric
      ? t.analytics.chart.pieTotalLabel
      : t.analytics.chart.pieAvgLabel;

  const centerFootLabel = hoveredSlice
    ? formatMetricValue(dataset.metric, hoveredSlice.value, dataset.currency, {
        compact: true,
        unit: dataset.metricUnit,
      })
    : `n=${dataset.totalTrials}`;

  return (
    <div className="space-y-3">
      {!dataset.isAdditiveMetric && (
        <div className="flex items-center gap-2 text-[11.5px] px-3 py-1.5 rounded-lg bg-[var(--pb-surface-2)] border border-[var(--pb-border)] text-[var(--pb-text-muted)]">
          <Info className="w-3.5 h-3.5 text-blue-500 shrink-0" />
          <span>{t.analytics.chart.pieNonAdditiveNote}</span>
        </div>
      )}

      <div className="flex flex-col md:flex-row items-center md:items-start justify-center gap-6 py-2">
        {/* Donut SVG */}
        <div
          ref={svgWrapRef}
          className="relative shrink-0 flex items-center justify-center"
          onMouseLeave={() => {
            setHoveredKey(null);
            setTooltipPos(null);
          }}
        >
          <svg
            width={size}
            height={size}
            viewBox={`0 0 ${size} ${size}`}
            className="block select-none overflow-visible"
            role="img"
            aria-label={t.analytics.chart.typePie}
          >
            {dataset.totalValue <= 0 || nonZeroSlices.length === 0 ? (
              <circle
                cx={cx}
                cy={cy}
                r={(outerR + innerR) / 2}
                fill="none"
                stroke="var(--pb-border-strong)"
                strokeWidth={outerR - innerR}
                strokeDasharray="6 4"
                opacity={0.6}
              />
            ) : sliceGeometry.length === 1 ? (
              // Full 360-degree single slice rendered safely as donut ring
              <circle
                cx={cx}
                cy={cy}
                r={
                  ((hoveredKey === sliceGeometry[0].slice.key ? outerR + 6 : outerR) +
                    innerR) /
                  2
                }
                fill="none"
                stroke={sliceGeometry[0].slice.color}
                strokeWidth={
                  (hoveredKey === sliceGeometry[0].slice.key ? outerR + 6 : outerR) - innerR
                }
                className="transition-all duration-150 cursor-pointer"
                onMouseMove={(e) =>
                  handleSvgSliceMove(e, sliceGeometry[0].slice.key)
                }
              />
            ) : (
              sliceGeometry.map(({ slice, startAngle, endAngle }) => {
                const isHovered = hoveredKey === slice.key;
                const isDimmed = hoveredKey !== null && !isHovered;
                const rOut = isHovered ? outerR + 7 : outerR;
                const pathD = describeDonutArc(cx, cy, rOut, innerR, startAngle, endAngle);
                return (
                  <path
                    key={slice.key}
                    d={pathD}
                    fill={slice.color}
                    stroke="var(--pb-surface)"
                    strokeWidth={2}
                    opacity={isDimmed ? 0.55 : 0.96}
                    className="transition-all duration-150 cursor-pointer"
                    onMouseMove={(e) => handleSvgSliceMove(e, slice.key)}
                  />
                );
              })
            )}

            {/* Center Summary */}
            <g className="pointer-events-none">
              <text
                x={cx}
                y={cy - 14}
                textAnchor="middle"
                fill="var(--pb-text-muted)"
                fontSize={11}
                fontWeight={500}
              >
                {centerSubLabel}
              </text>
              <text
                x={cx}
                y={cy + 9}
                textAnchor="middle"
                fill="var(--pb-text)"
                fontSize={19}
                fontWeight={700}
                className="font-mono tabular-nums"
              >
                {dataset.totalValue <= 0 ? '0' : centerHeading}
              </text>
              <text
                x={cx}
                y={cy + 27}
                textAnchor="middle"
                fill="var(--pb-text-muted)"
                fontSize={11}
                className="font-mono tabular-nums"
              >
                {centerFootLabel}
              </text>
            </g>
          </svg>

          {/* Floating Tooltip on Donut Hover */}
          {hoveredSlice && tooltipPos && (
            <div
              className="pointer-events-none absolute z-20 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] shadow-lg px-3 py-2 text-[12px] min-w-[180px] max-w-[260px]"
              style={{
                left: tooltipPos.x > size / 2 ? Math.max(-20, tooltipPos.x - 190) : tooltipPos.x + 14,
                top: Math.max(0, Math.min(size - 80, tooltipPos.y - 20)),
              }}
            >
              <div className="flex items-center gap-1.5 font-mono font-bold text-[var(--pb-text)] pb-1 mb-1 border-b border-[var(--pb-border)]">
                <span
                  className="w-2.5 h-2.5 rounded-full shrink-0"
                  style={{ backgroundColor: hoveredSlice.color }}
                />
                <span className="break-all">{hoveredSlice.fullLabel ?? hoveredSlice.label}</span>
              </div>
              <div className="space-y-0.5 font-mono tabular-nums text-[11.5px]">
                <div className="flex items-center justify-between gap-4">
                  <span className="text-[var(--pb-text-muted)] font-sans">
                    {metricLabel}
                  </span>
                  <span className="font-semibold text-[var(--pb-text)]">
                    {formatMetricValue(dataset.metric, hoveredSlice.value, dataset.currency, {
                      unit: dataset.metricUnit,
                    })}
                  </span>
                </div>
                <div className="flex items-center justify-between gap-4">
                  <span className="text-[var(--pb-text-muted)] font-sans">
                    {t.analytics.chart.tooltipShare}
                  </span>
                  <span className="font-semibold text-blue-600 dark:text-blue-400">
                    {(hoveredSlice.share * 100).toFixed(1)}%
                  </span>
                </div>
                <div className="flex items-center justify-between gap-4">
                  <span className="text-[var(--pb-text-muted)] font-sans">
                    {dataset.metric === 'pass_rate'
                      ? t.analytics.chart.tooltipPassedValid
                      : t.analytics.chart.tooltipSamples}
                  </span>
                  <span className="text-[var(--pb-text-secondary)]">
                    {dataset.metric === 'pass_rate'
                      ? `${hoveredSlice.stats.passedCount}/${hoveredSlice.stats.validCount} (n=${hoveredSlice.stats.trialCount})`
                      : `n=${hoveredSlice.stats.trialCount}`}
                  </span>
                </div>
              </div>
            </div>
          )}
        </div>

        {/* Right-Hand Legend Table */}
        <div className="flex-1 min-w-[220px] w-full max-w-[460px]">
          {dataset.slices.every((s) => s.value === 0) && (
            <div className="mb-2 text-[12px] text-[var(--pb-text-muted)]">
              {t.analytics.chart.allZeroData}
            </div>
          )}
          <div className="max-h-[264px] overflow-y-auto divide-y divide-[var(--pb-border)] rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)]/50">
            {dataset.slices.map((slice) => {
              const isHovered = hoveredKey === slice.key;
              return (
                <div
                  key={slice.key}
                  onMouseEnter={() => setHoveredKey(slice.key)}
                  onMouseLeave={() => setHoveredKey(null)}
                  className={`flex items-center justify-between gap-3 px-3 py-2 text-[12px] transition cursor-default ${
                    isHovered ? 'bg-[var(--pb-accent-soft)]' : 'hover:bg-[var(--pb-surface-2)]'
                  }`}
                >
                  <div className="flex items-center gap-2 min-w-0">
                    <span
                      className="w-2.5 h-2.5 rounded-full shrink-0"
                      style={{ backgroundColor: slice.color }}
                    />
                    <span
                      className="font-mono text-[var(--pb-text)] truncate"
                      title={slice.fullLabel ?? slice.label}
                    >
                      {slice.label}
                    </span>
                  </div>
                  <div className="flex items-center gap-3 shrink-0 font-mono tabular-nums">
                    <span className="font-semibold text-[var(--pb-text)]">
                      {formatMetricValue(dataset.metric, slice.value, dataset.currency, {
                        unit: dataset.metricUnit,
                      })}
                    </span>
                    <span className="w-[46px] text-right text-[11.5px] text-[var(--pb-text-muted)]">
                      {(slice.share * 100).toFixed(1)}%
                    </span>
                  </div>
                </div>
              );
            })}
          </div>
        </div>
      </div>
    </div>
  );
};
