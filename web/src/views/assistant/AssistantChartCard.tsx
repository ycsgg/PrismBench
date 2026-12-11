import React, { useMemo, useRef, useState } from 'react';
import {
  Bar,
  BarChart,
  CartesianGrid,
  Cell,
  Legend,
  Line,
  LineChart,
  Pie,
  PieChart,
  PolarAngleAxis,
  PolarGrid,
  PolarRadiusAxis,
  Radar,
  RadarChart,
  ResponsiveContainer,
  Scatter,
  ScatterChart,
  Tooltip,
  XAxis,
  YAxis,
  ZAxis,
} from 'recharts';
import { BarChart3, Download, Image as ImageIcon, Table2 } from 'lucide-react';
import type { AssistantChartCard as AssistantChartCardSpec, AssistantChartPoint } from '../../types/prism';
import { useI18n } from '../../i18n';

const PALETTE = [
  '#2563eb', // blue-600
  '#7c3aed', // violet-600
  '#059669', // emerald-600
  '#d97706', // amber-600
  '#e11d48', // rose-600
  '#0891b2', // cyan-600
  '#4f46e5', // indigo-600
  '#65a30d', // lime-600
];

function formatValue(val: number | null | undefined, unit?: string): string {
  if (val === null || val === undefined || Number.isNaN(val)) return '—';
  const u = (unit ?? '').trim();
  const formatted =
    Math.abs(val) >= 1000
      ? val.toLocaleString(undefined, { maximumFractionDigits: 1 })
      : Math.abs(val) < 1 && val !== 0
        ? val.toFixed(4).replace(/0+$/, '').replace(/\.$/, '')
        : Number(val.toFixed(2)).toString();
  if (!u) return formatted;
  if (u === '$' || u === '¥' || u === '€') return `${u}${formatted}`;
  if (u === '%') return `${formatted}%`;
  return `${formatted} ${u}`;
}

function sanitizeFilename(title: string): string {
  return (
    title
      .toLowerCase()
      .replace(/[^a-z0-9\u4e00-\u9fa5_-]+/g, '_')
      .replace(/^_+|_+$/g, '')
      .slice(0, 48) || 'prismbench_chart'
  );
}

function escapeXml(s: string): string {
  return s
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;');
}

function buildHeatmapSvg(chart: AssistantChartCardSpec): string {
  const rows = chart.rows ?? [];
  const cols = chart.columns ?? [];
  const cellMap = new Map<string, NonNullable<AssistantChartCardSpec['cells']>[number]>();
  let minVal = Infinity;
  let maxVal = -Infinity;
  for (const c of chart.cells ?? []) {
    cellMap.set(`${c.row}__${c.col}`, c);
    if (typeof c.value === 'number' && Number.isFinite(c.value)) {
      minVal = Math.min(minVal, c.value);
      maxVal = Math.max(maxVal, c.value);
    }
  }

  const rowLabelW = 190;
  const colW = Math.max(108, Math.min(160, Math.floor(640 / Math.max(1, cols.length))));
  const headerH = 44;
  const rowH = 30;
  const titleH = chart.subtitle ? 58 : 40;
  const pad = 16;
  const totalW = pad * 2 + rowLabelW + cols.length * colW;
  const totalH = pad * 2 + titleH + headerH + rows.length * rowH;

  const parts: string[] = [
    `<svg xmlns="http://www.w3.org/2000/svg" width="${totalW}" height="${totalH}" viewBox="0 0 ${totalW} ${totalH}" font-family="ui-sans-serif, system-ui, sans-serif">`,
    `<rect width="100%" height="100%" fill="#ffffff" rx="8"/>`,
    `<text x="${pad}" y="${pad + 18}" font-size="14" font-weight="700" fill="#0f172a">${escapeXml(chart.title)}</text>`,
  ];
  if (chart.subtitle) {
    parts.push(
      `<text x="${pad}" y="${pad + 36}" font-size="11" fill="#64748b">${escapeXml(chart.subtitle)}</text>`
    );
  }

  const gridTop = pad + titleH;
  cols.forEach((col, ci) => {
    const x = pad + rowLabelW + ci * colW + colW / 2;
    parts.push(
      `<text x="${x}" y="${gridTop + 26}" font-size="11" font-weight="600" fill="#334155" text-anchor="middle">${escapeXml(col.slice(0, 20))}</text>`
    );
  });

  rows.forEach((row, ri) => {
    const y = gridTop + headerH + ri * rowH;
    parts.push(
      `<text x="${pad + rowLabelW - 10}" y="${y + 19}" font-size="11" fill="#334155" text-anchor="end">${escapeXml(row.slice(0, 26))}</text>`
    );
    cols.forEach((col, ci) => {
      const cell = cellMap.get(`${row}__${col}`);
      const x = pad + rowLabelW + ci * colW;
      let fill = '#f1f5f9';
      let textFill = '#64748b';
      if (cell?.status === 'pass') {
        fill = '#dcfce7';
        textFill = '#166534';
      } else if (cell?.status === 'fail') {
        fill = '#ffe4e6';
        textFill = '#9f1239';
      } else if (cell?.status === 'error') {
        fill = '#fef3c7';
        textFill = '#92400e';
      } else if (typeof cell?.value === 'number' && maxVal > minVal) {
        const ratio = (cell.value - minVal) / (maxVal - minVal);
        const alpha = (0.15 + ratio * 0.65).toFixed(2);
        fill = `rgba(37, 99, 235, ${alpha})`;
        textFill = ratio > 0.55 ? '#ffffff' : '#1e3a8a';
      }
      const label =
        cell?.label ??
        (cell?.value !== null && cell?.value !== undefined
          ? formatValue(cell.value, chart.unit)
          : cell?.status === 'pass'
            ? 'PASS'
            : cell?.status === 'fail'
              ? 'FAIL'
              : cell?.status === 'error'
                ? 'ERR'
                : '—');
      parts.push(
        `<rect x="${x + 2}" y="${y + 2}" width="${colW - 4}" height="${rowH - 4}" rx="4" fill="${fill}" stroke="#e2e8f0" stroke-width="1"/>`,
        `<text x="${x + colW / 2}" y="${y + 19}" font-size="11" font-weight="600" fill="${textFill}" text-anchor="middle">${escapeXml(label.slice(0, 16))}</text>`
      );
    });
  });

  parts.push('</svg>');
  return parts.join('\n');
}

function serializeChartSvg(container: HTMLElement | null, chart: AssistantChartCardSpec): string | null {
  if (chart.chart_type === 'heatmap') {
    return buildHeatmapSvg(chart);
  }
  const svg = container?.querySelector('svg.recharts-surface') ?? container?.querySelector('svg');
  if (!svg) return null;

  const rect = svg.getBoundingClientRect();
  const w = Math.max(480, Math.round(rect.width || 680));
  const h = Math.max(260, Math.round(rect.height || 320));
  const headerH = chart.subtitle ? 56 : 38;
  const pad = 16;

  const cloned = svg.cloneNode(true) as SVGSVGElement;
  cloned.setAttribute('x', String(pad));
  cloned.setAttribute('y', String(pad + headerH));
  cloned.setAttribute('width', String(w));
  cloned.setAttribute('height', String(h));

  const serializer = new XMLSerializer();
  const innerSvg = serializer.serializeToString(cloned);

  const totalW = w + pad * 2;
  const totalH = h + headerH + pad * 2;

  return [
    `<svg xmlns="http://www.w3.org/2000/svg" width="${totalW}" height="${totalH}" viewBox="0 0 ${totalW} ${totalH}" font-family="ui-sans-serif, system-ui, sans-serif">`,
    `<rect width="100%" height="100%" fill="#ffffff" rx="8"/>`,
    `<text x="${pad}" y="${pad + 18}" font-size="14" font-weight="700" fill="#0f172a">${escapeXml(chart.title)}</text>`,
    chart.subtitle
      ? `<text x="${pad}" y="${pad + 36}" font-size="11" fill="#64748b">${escapeXml(chart.subtitle)}</text>`
      : '',
    innerSvg,
    '</svg>',
  ].join('\n');
}

function triggerDownload(blob: Blob, filename: string) {
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  URL.revokeObjectURL(url);
}

const CHART_TYPE_BADGE: Record<AssistantChartCardSpec['chart_type'], string> = {
  bar: 'BAR',
  stacked_bar: 'STACKED BAR',
  line: 'LINE',
  scatter: 'SCATTER / PARETO',
  radar: 'RADAR',
  heatmap: 'HEATMAP',
  pie: 'PIE',
};

export const AssistantChartCard: React.FC<{ chart: AssistantChartCardSpec }> = ({ chart }) => {
  const { t } = useI18n();
  const chartBoxRef = useRef<HTMLDivElement | null>(null);
  const [viewMode, setViewMode] = useState<'chart' | 'table'>('chart');
  const [hiddenSeries, setHiddenSeries] = useState<Record<string, boolean>>({});

  const toggleSeries = (name: string) => {
    setHiddenSeries((prev) => ({ ...prev, [name]: !prev[name] }));
  };

  // Transform category + series arrays into Recharts row objects
  const seriesChartData = useMemo(() => {
    const cats = chart.categories ?? [];
    const series = chart.series ?? [];
    return cats.map((cat, idx) => {
      const row: Record<string, string | number | null> = { category: cat };
      for (const s of series) {
        row[s.name] = idx < s.values.length ? s.values[idx] : null;
      }
      return row;
    });
  }, [chart.categories, chart.series]);

  // Group scatter points & compute sorted Pareto frontier
  const scatterModel = useMemo(() => {
    const pts = chart.points ?? [];
    const grouped = new Map<string, AssistantChartPoint[]>();
    for (const p of pts) {
      const key = (p.group ?? '').trim() || 'Default';
      const arr = grouped.get(key) ?? [];
      arr.push(p);
      grouped.set(key, arr);
    }
    const paretoPts = pts
      .filter((p) => p.pareto)
      .slice()
      .sort((a, b) => a.x - b.x || a.y - b.y);
    return {
      groups: Array.from(grouped.entries()),
      paretoPts,
    };
  }, [chart.points]);

  // Heatmap lookup + numeric range
  const heatmapModel = useMemo(() => {
    const map = new Map<string, NonNullable<AssistantChartCardSpec['cells']>[number]>();
    let minVal = Infinity;
    let maxVal = -Infinity;
    for (const c of chart.cells ?? []) {
      map.set(`${c.row}__${c.col}`, c);
      if (typeof c.value === 'number' && Number.isFinite(c.value)) {
        minVal = Math.min(minVal, c.value);
        maxVal = Math.max(maxVal, c.value);
      }
    }
    return { map, minVal, maxVal };
  }, [chart.cells]);

  const handleExportSvg = () => {
    const svgStr = serializeChartSvg(chartBoxRef.current, chart);
    if (!svgStr) return;
    const blob = new Blob([svgStr], { type: 'image/svg+xml;charset=utf-8' });
    triggerDownload(blob, `${sanitizeFilename(chart.title)}.svg`);
  };

  const handleExportPng = () => {
    const svgStr = serializeChartSvg(chartBoxRef.current, chart);
    if (!svgStr) return;
    const svgBlob = new Blob([svgStr], { type: 'image/svg+xml;charset=utf-8' });
    const url = URL.createObjectURL(svgBlob);
    const img = new Image();
    img.onload = () => {
      const scale = 2;
      const canvas = document.createElement('canvas');
      canvas.width = img.width * scale;
      canvas.height = img.height * scale;
      const ctx = canvas.getContext('2d');
      if (ctx) {
        ctx.fillStyle = '#ffffff';
        ctx.fillRect(0, 0, canvas.width, canvas.height);
        ctx.scale(scale, scale);
        ctx.drawImage(img, 0, 0);
        canvas.toBlob((pngBlob) => {
          if (pngBlob) {
            triggerDownload(pngBlob, `${sanitizeFilename(chart.title)}.png`);
          }
          URL.revokeObjectURL(url);
        }, 'image/png');
      } else {
        URL.revokeObjectURL(url);
      }
    };
    img.onerror = () => URL.revokeObjectURL(url);
    img.src = url;
  };

  const tooltipStyle: React.CSSProperties = {
    backgroundColor: 'var(--pb-surface)',
    border: '1px solid var(--pb-border-strong)',
    borderRadius: '8px',
    fontSize: '12px',
    color: 'var(--pb-text)',
    boxShadow: '0 8px 24px rgba(15, 23, 42, 0.14)',
  };

  const renderChartBody = () => {
    const series = chart.series ?? [];

    if (chart.chart_type === 'bar' || chart.chart_type === 'stacked_bar') {
      const stacked = chart.chart_type === 'stacked_bar';
      const manyCats = (chart.categories?.length ?? 0) > 7;
      return (
        <ResponsiveContainer width="100%" height={310}>
          <BarChart
            data={seriesChartData}
            margin={{ top: 12, right: 20, left: 8, bottom: manyCats ? 44 : 18 }}
          >
            <CartesianGrid strokeDasharray="3 3" stroke="var(--pb-border)" vertical={false} />
            <XAxis
              dataKey="category"
              tick={{ fill: 'var(--pb-text-muted)', fontSize: 11 }}
              angle={manyCats ? -25 : 0}
              textAnchor={manyCats ? 'end' : 'middle'}
              interval={0}
              height={manyCats ? 56 : 30}
              label={
                chart.x_label
                  ? {
                      value: chart.x_label,
                      position: 'insideBottom',
                      offset: manyCats ? -28 : -8,
                      fill: 'var(--pb-text-muted)',
                      fontSize: 11,
                    }
                  : undefined
              }
            />
            <YAxis
              tick={{ fill: 'var(--pb-text-muted)', fontSize: 11 }}
              tickFormatter={(v) => formatValue(Number(v), chart.unit)}
              label={
                chart.y_label
                  ? {
                      value: chart.y_label,
                      angle: -90,
                      position: 'insideLeft',
                      fill: 'var(--pb-text-muted)',
                      fontSize: 11,
                      offset: 4,
                    }
                  : undefined
              }
            />
            <Tooltip
              contentStyle={tooltipStyle}
              formatter={(value: unknown, name: unknown) => [
                formatValue(typeof value === 'number' ? value : Number(value), chart.unit),
                String(name ?? ''),
              ]}
            />
            <Legend
              wrapperStyle={{ fontSize: '12px', cursor: 'pointer', paddingTop: '6px' }}
              onClick={(entry) => {
                if (entry?.value) toggleSeries(String(entry.value));
              }}
            />
            {series.map((s, idx) => (
              <Bar
                key={s.name}
                dataKey={s.name}
                stackId={stacked ? 'stack' : undefined}
                fill={PALETTE[idx % PALETTE.length]}
                hide={Boolean(hiddenSeries[s.name])}
                radius={stacked ? [0, 0, 0, 0] : [4, 4, 0, 0]}
                maxBarSize={48}
                isAnimationActive={false}
              />
            ))}
          </BarChart>
        </ResponsiveContainer>
      );
    }

    if (chart.chart_type === 'line') {
      return (
        <ResponsiveContainer width="100%" height={300}>
          <LineChart data={seriesChartData} margin={{ top: 12, right: 22, left: 10, bottom: 20 }}>
            <CartesianGrid strokeDasharray="3 3" stroke="var(--pb-border)" />
            <XAxis
              dataKey="category"
              tick={{ fill: 'var(--pb-text-muted)', fontSize: 11 }}
              label={
                chart.x_label
                  ? {
                      value: chart.x_label,
                      position: 'insideBottom',
                      offset: -10,
                      fill: 'var(--pb-text-muted)',
                      fontSize: 11,
                    }
                  : undefined
              }
            />
            <YAxis
              tick={{ fill: 'var(--pb-text-muted)', fontSize: 11 }}
              tickFormatter={(v) => formatValue(Number(v), chart.unit)}
              label={
                chart.y_label
                  ? {
                      value: chart.y_label,
                      angle: -90,
                      position: 'insideLeft',
                      fill: 'var(--pb-text-muted)',
                      fontSize: 11,
                    }
                  : undefined
              }
            />
            <Tooltip
              contentStyle={tooltipStyle}
              formatter={(value: unknown, name: unknown) => [
                formatValue(typeof value === 'number' ? value : Number(value), chart.unit),
                String(name ?? ''),
              ]}
            />
            <Legend
              wrapperStyle={{ fontSize: '12px', cursor: 'pointer', paddingTop: '6px' }}
              onClick={(entry) => {
                if (entry?.value) toggleSeries(String(entry.value));
              }}
            />
            {series.map((s, idx) => (
              <Line
                key={s.name}
                type="monotone"
                dataKey={s.name}
                stroke={PALETTE[idx % PALETTE.length]}
                strokeWidth={2.2}
                dot={{ r: 3.5 }}
                activeDot={{ r: 5.5 }}
                hide={Boolean(hiddenSeries[s.name])}
                connectNulls
                isAnimationActive={false}
              />
            ))}
          </LineChart>
        </ResponsiveContainer>
      );
    }

    if (chart.chart_type === 'scatter') {
      return (
        <ResponsiveContainer width="100%" height={320}>
          <ScatterChart margin={{ top: 16, right: 28, left: 12, bottom: 24 }}>
            <CartesianGrid strokeDasharray="3 3" stroke="var(--pb-border)" />
            <XAxis
              type="number"
              dataKey="x"
              name={chart.x_label || 'X'}
              tick={{ fill: 'var(--pb-text-muted)', fontSize: 11 }}
              label={
                chart.x_label
                  ? {
                      value: chart.x_label,
                      position: 'insideBottom',
                      offset: -12,
                      fill: 'var(--pb-text-muted)',
                      fontSize: 11,
                    }
                  : undefined
              }
            />
            <YAxis
              type="number"
              dataKey="y"
              name={chart.y_label || 'Y'}
              tick={{ fill: 'var(--pb-text-muted)', fontSize: 11 }}
              label={
                chart.y_label
                  ? {
                      value: chart.y_label,
                      angle: -90,
                      position: 'insideLeft',
                      fill: 'var(--pb-text-muted)',
                      fontSize: 11,
                    }
                  : undefined
              }
            />
            <ZAxis type="number" dataKey="size" range={[55, 220]} />
            <Tooltip
              cursor={{ strokeDasharray: '3 3' }}
              content={({ active, payload }) => {
                if (!active || !payload || payload.length === 0) return null;
                const pt = payload[0]?.payload as AssistantChartPoint | undefined;
                if (!pt) return null;
                return (
                  <div style={tooltipStyle} className="px-3 py-2 space-y-1">
                    <div className="font-semibold text-[12.5px] flex items-center gap-1.5">
                      <span>{pt.label}</span>
                      {pt.pareto && (
                        <span className="px-1.5 py-0.2 rounded text-[10px] font-semibold bg-emerald-100 dark:bg-emerald-950 text-emerald-700 dark:text-emerald-300">
                          {t.assistant.chartParetoBadge}
                        </span>
                      )}
                    </div>
                    {pt.group && (
                      <div className="text-[11px] text-[var(--pb-text-muted)]">{pt.group}</div>
                    )}
                    <div className="font-mono text-[11.5px]">
                      {chart.x_label || 'X'}: <strong>{formatValue(pt.x)}</strong>
                    </div>
                    <div className="font-mono text-[11.5px]">
                      {chart.y_label || 'Y'}: <strong>{formatValue(pt.y, chart.unit)}</strong>
                    </div>
                  </div>
                );
              }}
            />
            <Legend wrapperStyle={{ fontSize: '12px', paddingTop: '6px' }} />
            {chart.show_pareto_frontier && scatterModel.paretoPts.length >= 2 && (
              <Scatter
                name={t.assistant.chartParetoFrontier}
                data={scatterModel.paretoPts}
                fill="#10b981"
                line={{ stroke: '#10b981', strokeWidth: 2, strokeDasharray: '6 4' }}
                shape={() => <g />}
                isAnimationActive={false}
              />
            )}
            {scatterModel.groups.map(([grpName, grpPts], idx) => (
              <Scatter
                key={grpName}
                name={grpName}
                data={grpPts}
                fill={PALETTE[idx % PALETTE.length]}
                isAnimationActive={false}
                shape={(props: unknown) => {
                  const p = props as {
                    cx?: number;
                    cy?: number;
                    fill?: string;
                    payload?: AssistantChartPoint;
                  };
                  const cx = p.cx ?? 0;
                  const cy = p.cy ?? 0;
                  const isPareto = Boolean(p.payload?.pareto);
                  return (
                    <g>
                      {isPareto && (
                        <circle
                          cx={cx}
                          cy={cy}
                          r={10}
                          fill="none"
                          stroke="#10b981"
                          strokeWidth={2}
                          strokeDasharray="3 2"
                        />
                      )}
                      <circle
                        cx={cx}
                        cy={cy}
                        r={isPareto ? 6 : 5}
                        fill={p.fill || PALETTE[idx % PALETTE.length]}
                        fillOpacity={0.9}
                        stroke="#ffffff"
                        strokeWidth={1.5}
                      />
                      {p.payload?.label && scatterModel.groups.reduce((n, [, a]) => n + a.length, 0) <= 14 && (
                        <text
                          x={cx + 9}
                          y={cy + 4}
                          fontSize={10.5}
                          fill="var(--pb-text-secondary)"
                        >
                          {p.payload.label.slice(0, 22)}
                        </text>
                      )}
                    </g>
                  );
                }}
              />
            ))}
          </ScatterChart>
        </ResponsiveContainer>
      );
    }

    if (chart.chart_type === 'radar') {
      return (
        <ResponsiveContainer width="100%" height={330}>
          <RadarChart data={seriesChartData} outerRadius="74%">
            <PolarGrid stroke="var(--pb-border)" />
            <PolarAngleAxis
              dataKey="category"
              tick={{ fill: 'var(--pb-text-secondary)', fontSize: 11.5 }}
            />
            <PolarRadiusAxis
              tick={{ fill: 'var(--pb-text-muted)', fontSize: 10 }}
              tickFormatter={(v) => formatValue(Number(v), chart.unit)}
            />
            <Tooltip
              contentStyle={tooltipStyle}
              formatter={(value: unknown, name: unknown) => [
                formatValue(typeof value === 'number' ? value : Number(value), chart.unit),
                String(name ?? ''),
              ]}
            />
            <Legend
              wrapperStyle={{ fontSize: '12px', cursor: 'pointer' }}
              onClick={(entry) => {
                if (entry?.value) toggleSeries(String(entry.value));
              }}
            />
            {series.map((s, idx) => (
              <Radar
                key={s.name}
                name={s.name}
                dataKey={s.name}
                stroke={PALETTE[idx % PALETTE.length]}
                fill={PALETTE[idx % PALETTE.length]}
                fillOpacity={0.18}
                strokeWidth={2}
                hide={Boolean(hiddenSeries[s.name])}
                isAnimationActive={false}
              />
            ))}
          </RadarChart>
        </ResponsiveContainer>
      );
    }

    if (chart.chart_type === 'pie') {
      const slices = chart.slices ?? [];
      const total = slices.reduce((acc, s) => acc + (Number(s.value) || 0), 0);
      return (
        <ResponsiveContainer width="100%" height={290}>
          <PieChart>
            <Pie
              data={slices}
              dataKey="value"
              nameKey="name"
              cx="50%"
              cy="50%"
              innerRadius={52}
              outerRadius={96}
              paddingAngle={2}
              isAnimationActive={false}
              label={({ name, value }) => {
                const pct = total > 0 ? ((Number(value) / total) * 100).toFixed(1) : '0';
                return `${name} (${pct}%)`;
              }}
              labelLine={{ stroke: 'var(--pb-text-muted)' }}
            >
              {slices.map((s, idx) => (
                <Cell key={s.name} fill={PALETTE[idx % PALETTE.length]} />
              ))}
            </Pie>
            <Tooltip
              contentStyle={tooltipStyle}
              formatter={(value: unknown, name: unknown) => [
                formatValue(typeof value === 'number' ? value : Number(value), chart.unit),
                String(name ?? ''),
              ]}
            />
            <Legend wrapperStyle={{ fontSize: '12px' }} />
          </PieChart>
        </ResponsiveContainer>
      );
    }

    // Heatmap matrix
    const rows = chart.rows ?? [];
    const cols = chart.columns ?? [];
    return (
      <div className="overflow-x-auto max-h-[380px] overflow-y-auto">
        <table className="w-full border-collapse text-[12px]">
          <thead>
            <tr>
              <th className="sticky left-0 top-0 z-20 bg-[var(--pb-surface-2)] text-left px-3 py-2 font-semibold text-[var(--pb-text-muted)] border-b border-[var(--pb-border)]">
                {chart.y_label || 'Task'}
              </th>
              {cols.map((col) => (
                <th
                  key={col}
                  className="sticky top-0 z-10 bg-[var(--pb-surface-2)] text-center px-3 py-2 font-semibold text-[var(--pb-text)] border-b border-[var(--pb-border)] whitespace-nowrap"
                >
                  {col}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {rows.map((row) => (
              <tr key={row} className="border-b border-[var(--pb-border)]/60">
                <td className="sticky left-0 z-10 bg-[var(--pb-surface)] px-3 py-1.5 font-mono text-[11.5px] text-[var(--pb-text)] whitespace-nowrap max-w-[220px] truncate">
                  {row}
                </td>
                {cols.map((col) => {
                  const cell = heatmapModel.map.get(`${row}__${col}`);
                  let cellClass = 'bg-[var(--pb-surface-2)] text-[var(--pb-text-muted)]';
                  let inlineStyle: React.CSSProperties | undefined;

                  if (cell?.status === 'pass') {
                    cellClass =
                      'bg-emerald-100/90 dark:bg-emerald-950/70 text-emerald-800 dark:text-emerald-200';
                  } else if (cell?.status === 'fail') {
                    cellClass =
                      'bg-rose-100/90 dark:bg-rose-950/70 text-rose-800 dark:text-rose-200';
                  } else if (cell?.status === 'error') {
                    cellClass =
                      'bg-amber-100/90 dark:bg-amber-950/70 text-amber-800 dark:text-amber-200';
                  } else if (
                    typeof cell?.value === 'number' &&
                    heatmapModel.maxVal > heatmapModel.minVal
                  ) {
                    const ratio =
                      (cell.value - heatmapModel.minVal) /
                      (heatmapModel.maxVal - heatmapModel.minVal);
                    inlineStyle = {
                      backgroundColor: `rgba(37, 99, 235, ${(0.12 + ratio * 0.65).toFixed(2)})`,
                      color: ratio > 0.55 ? '#ffffff' : undefined,
                    };
                    cellClass = 'text-[var(--pb-text)]';
                  }

                  const displayText =
                    cell?.label ??
                    (cell?.value !== null && cell?.value !== undefined
                      ? formatValue(cell.value, chart.unit)
                      : cell?.status === 'pass'
                        ? 'PASS'
                        : cell?.status === 'fail'
                          ? 'FAIL'
                          : cell?.status === 'error'
                            ? 'ERR'
                            : '—');

                  return (
                    <td
                      key={col}
                      style={inlineStyle}
                      title={`${row} × ${col}: ${displayText}`}
                      className={`px-2.5 py-1.5 text-center font-mono text-[11.5px] font-semibold border-l border-[var(--pb-border)]/40 whitespace-nowrap ${cellClass}`}
                    >
                      {displayText}
                    </td>
                  );
                })}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    );
  };

  const renderDataTable = () => {
    if (
      chart.chart_type === 'bar' ||
      chart.chart_type === 'stacked_bar' ||
      chart.chart_type === 'line' ||
      chart.chart_type === 'radar'
    ) {
      const series = chart.series ?? [];
      return (
        <div className="overflow-x-auto max-h-[320px] overflow-y-auto">
          <table className="w-full text-[12px] border-collapse">
            <thead>
              <tr className="bg-[var(--pb-surface-2)] text-[var(--pb-text-muted)]">
                <th className="text-left px-3 py-2 font-semibold border-b border-[var(--pb-border)]">
                  {chart.x_label || 'Category'}
                </th>
                {series.map((s) => (
                  <th
                    key={s.name}
                    className="text-right px-3 py-2 font-semibold border-b border-[var(--pb-border)] whitespace-nowrap"
                  >
                    {s.name}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {(chart.categories ?? []).map((cat, idx) => (
                <tr key={cat} className="border-b border-[var(--pb-border)]/60">
                  <td className="px-3 py-1.5 font-mono text-[var(--pb-text)]">{cat}</td>
                  {series.map((s) => (
                    <td
                      key={s.name}
                      className="px-3 py-1.5 text-right font-mono tabular-nums text-[var(--pb-text-secondary)]"
                    >
                      {formatValue(s.values[idx], chart.unit)}
                    </td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      );
    }

    if (chart.chart_type === 'scatter') {
      return (
        <div className="overflow-x-auto max-h-[320px] overflow-y-auto">
          <table className="w-full text-[12px] border-collapse">
            <thead>
              <tr className="bg-[var(--pb-surface-2)] text-[var(--pb-text-muted)]">
                <th className="text-left px-3 py-2 font-semibold border-b border-[var(--pb-border)]">
                  Label
                </th>
                <th className="text-left px-3 py-2 font-semibold border-b border-[var(--pb-border)]">
                  Group
                </th>
                <th className="text-right px-3 py-2 font-semibold border-b border-[var(--pb-border)]">
                  {chart.x_label || 'X'}
                </th>
                <th className="text-right px-3 py-2 font-semibold border-b border-[var(--pb-border)]">
                  {chart.y_label || 'Y'}
                </th>
                <th className="text-center px-3 py-2 font-semibold border-b border-[var(--pb-border)]">
                  Pareto
                </th>
              </tr>
            </thead>
            <tbody>
              {(chart.points ?? []).map((pt, idx) => (
                <tr key={`${pt.label}_${idx}`} className="border-b border-[var(--pb-border)]/60">
                  <td className="px-3 py-1.5 font-mono text-[var(--pb-text)]">{pt.label}</td>
                  <td className="px-3 py-1.5 text-[var(--pb-text-muted)]">{pt.group || '—'}</td>
                  <td className="px-3 py-1.5 text-right font-mono tabular-nums">
                    {formatValue(pt.x)}
                  </td>
                  <td className="px-3 py-1.5 text-right font-mono tabular-nums">
                    {formatValue(pt.y, chart.unit)}
                  </td>
                  <td className="px-3 py-1.5 text-center">
                    {pt.pareto ? (
                      <span className="px-1.5 py-0.5 rounded text-[10px] font-semibold bg-emerald-100 dark:bg-emerald-950 text-emerald-700 dark:text-emerald-300">
                        ★
                      </span>
                    ) : (
                      '—'
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      );
    }

    if (chart.chart_type === 'pie') {
      const slices = chart.slices ?? [];
      const total = slices.reduce((acc, s) => acc + (Number(s.value) || 0), 0);
      return (
        <div className="overflow-x-auto max-h-[320px] overflow-y-auto">
          <table className="w-full text-[12px] border-collapse">
            <thead>
              <tr className="bg-[var(--pb-surface-2)] text-[var(--pb-text-muted)]">
                <th className="text-left px-3 py-2 font-semibold border-b border-[var(--pb-border)]">
                  Slice
                </th>
                <th className="text-right px-3 py-2 font-semibold border-b border-[var(--pb-border)]">
                  Value
                </th>
                <th className="text-right px-3 py-2 font-semibold border-b border-[var(--pb-border)]">
                  Share
                </th>
              </tr>
            </thead>
            <tbody>
              {slices.map((s) => (
                <tr key={s.name} className="border-b border-[var(--pb-border)]/60">
                  <td className="px-3 py-1.5 font-medium text-[var(--pb-text)]">{s.name}</td>
                  <td className="px-3 py-1.5 text-right font-mono tabular-nums">
                    {formatValue(s.value, chart.unit)}
                  </td>
                  <td className="px-3 py-1.5 text-right font-mono tabular-nums text-[var(--pb-text-muted)]">
                    {total > 0 ? `${((s.value / total) * 100).toFixed(1)}%` : '0%'}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      );
    }

    // Heatmap is already tabular
    return renderChartBody();
  };

  return (
    <div className="rounded-xl border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] overflow-hidden shadow-xs">
      {/* Header Bar */}
      <div className="px-4 py-2.5 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)]/60 flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0 space-y-0.5">
          <div className="flex items-center gap-2 flex-wrap">
            <span className="px-1.5 py-0.5 rounded bg-indigo-100 dark:bg-indigo-950/80 text-indigo-700 dark:text-indigo-300 font-mono text-[10px] font-bold tracking-wide shrink-0">
              {CHART_TYPE_BADGE[chart.chart_type] ?? chart.chart_type.toUpperCase()}
            </span>
            <h4 className="text-[13.5px] font-bold text-[var(--pb-text)] leading-snug">
              {chart.title}
            </h4>
          </div>
          {chart.subtitle && (
            <p className="text-[11.5px] text-[var(--pb-text-muted)] leading-snug">
              {chart.subtitle}
            </p>
          )}
        </div>

        <div className="flex items-center gap-1.5 shrink-0">
          {chart.chart_type !== 'heatmap' && (
            <button
              type="button"
              onClick={() => setViewMode((m) => (m === 'chart' ? 'table' : 'chart'))}
              className="inline-flex items-center gap-1 px-2 py-1 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface)] hover:border-blue-500 text-[11px] font-medium text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)] transition cursor-pointer"
            >
              {viewMode === 'chart' ? (
                <>
                  <Table2 className="w-3.5 h-3.5" />
                  <span>{t.assistant.chartTableBtn}</span>
                </>
              ) : (
                <>
                  <BarChart3 className="w-3.5 h-3.5" />
                  <span>{t.assistant.chartChartBtn}</span>
                </>
              )}
            </button>
          )}
          <button
            type="button"
            onClick={handleExportSvg}
            title={t.assistant.chartExportSvg}
            className="inline-flex items-center gap-1 px-2 py-1 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface)] hover:border-blue-500 text-[11px] font-medium text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)] transition cursor-pointer"
          >
            <Download className="w-3.5 h-3.5" />
            <span>SVG</span>
          </button>
          <button
            type="button"
            onClick={handleExportPng}
            title={t.assistant.chartExportPng}
            className="inline-flex items-center gap-1 px-2 py-1 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface)] hover:border-blue-500 text-[11px] font-medium text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)] transition cursor-pointer"
          >
            <ImageIcon className="w-3.5 h-3.5" />
            <span>PNG</span>
          </button>
        </div>
      </div>

      {/* Chart / Table Canvas */}
      <div ref={chartBoxRef} className="p-4">
        {viewMode === 'chart' ? renderChartBody() : renderDataTable()}
      </div>
    </div>
  );
};
