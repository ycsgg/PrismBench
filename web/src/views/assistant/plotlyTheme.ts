import type { Config, Data, Frame, Layout, ModeBarDefaultButtons } from 'plotly.js';
import type { AssistantFigure } from '../../types/prism';

export const PLOTLY_MIME_TYPE = 'application/vnd.plotly.v1+json';

export interface PlotlyFigureSpec {
  data: Data[];
  layout?: Partial<Layout>;
  frames?: Frame[];
  config?: Partial<Config>;
}

export interface PlotlyThemePalette {
  paperBg: string;
  plotBg: string;
  text: string;
  textSecondary: string;
  textMuted: string;
  grid: string;
  zeroLine: string;
  axisLine: string;
  hoverBg: string;
  hoverBorder: string;
  hoverText: string;
  legendBg: string;
  legendBorder: string;
  colorway: string[];
}

export const PLOTLY_LIGHT_PALETTE: PlotlyThemePalette = {
  paperBg: '#ffffff',
  plotBg: '#f8fafc',
  text: '#0f172a',
  textSecondary: '#334155',
  textMuted: '#475569',
  grid: '#e2e8f0',
  zeroLine: '#cbd5e1',
  axisLine: '#cbd5e1',
  hoverBg: '#0f172a',
  hoverBorder: '#334155',
  hoverText: '#f8fafc',
  legendBg: 'rgba(255, 255, 255, 0.88)',
  legendBorder: '#e2e8f0',
  colorway: [
    '#2563eb',
    '#7c3aed',
    '#059669',
    '#d97706',
    '#e11d48',
    '#0891b2',
    '#4f46e5',
    '#65a30d',
  ],
};

export const PLOTLY_DARK_PALETTE: PlotlyThemePalette = {
  paperBg: '#111827',
  plotBg: '#172033',
  text: '#f1f5f9',
  textSecondary: '#cbd5e1',
  textMuted: '#94a3b8',
  grid: '#243045',
  zeroLine: '#334155',
  axisLine: '#334155',
  hoverBg: '#1e293b',
  hoverBorder: '#475569',
  hoverText: '#f8fafc',
  legendBg: 'rgba(17, 24, 39, 0.88)',
  legendBorder: '#243045',
  colorway: [
    '#60a5fa',
    '#a78bfa',
    '#34d399',
    '#fbbf24',
    '#fb7185',
    '#22d3ee',
    '#818cf8',
    '#a3e635',
  ],
};

export const PLOTLY_MODEBAR_REMOVE: ModeBarDefaultButtons[] = [
  'lasso2d',
  'select2d',
  'autoScale2d',
  'sendDataToCloud',
];

export const PLOTLY_DEFAULT_CONFIG: Partial<Config> = {
  displaylogo: false,
  responsive: true,
  displayModeBar: 'hover',
  modeBarButtonsToRemove: PLOTLY_MODEBAR_REMOVE,
};

export function isPlotlyFigure(figure: Pick<AssistantFigure, 'mime_type'> | null | undefined): boolean {
  if (!figure?.mime_type) return false;
  const normalized = figure.mime_type.toLowerCase().split(';')[0]?.trim();
  return normalized === PLOTLY_MIME_TYPE;
}

export function sanitizePlotlyFilename(title: string): string {
  return (
    title
      .toLowerCase()
      .replace(/[^a-z0-9\u4e00-\u9fa5_-]+/g, '_')
      .replace(/^_+|_+$/g, '')
      .slice(0, 48) || 'prismbench_plotly_chart'
  );
}

export function parsePlotlySpec(raw: unknown): PlotlyFigureSpec {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    throw new Error('Plotly figure JSON must be an object');
  }
  const obj = raw as Record<string, unknown>;
  if (!Array.isArray(obj.data)) {
    throw new Error('Plotly figure JSON is missing a valid "data" array');
  }
  const layout =
    obj.layout && typeof obj.layout === 'object' && !Array.isArray(obj.layout)
      ? (obj.layout as Partial<Layout>)
      : undefined;
  const frames = Array.isArray(obj.frames) ? (obj.frames as Frame[]) : undefined;
  const config =
    obj.config && typeof obj.config === 'object' && !Array.isArray(obj.config)
      ? (obj.config as Partial<Config>)
      : undefined;

  return {
    data: obj.data as Data[],
    layout,
    frames,
    config,
  };
}

const AXIS_KEY_RE = /^[xy]axis(\d+)?$/;

function isNonCartesianOnly(data: Data[]): boolean {
  if (data.length === 0) return false;
  return data.every((trace) => {
    const t = (trace as { type?: string }).type;
    return t === 'pie' || t === 'sunburst' || t === 'treemap' || t === 'indicator';
  });
}

/**
 * Discovers all cartesian x/y axis keys referenced by either layout or trace definitions
 * (e.g. xaxis, yaxis, xaxis2, yaxis2) so subplot theming and zoom resets cover every panel.
 */
export function collectAxisKeys(data: Data[], layout?: Partial<Layout>): string[] {
  const keys = new Set<string>();

  if (layout && typeof layout === 'object') {
    for (const key of Object.keys(layout)) {
      if (AXIS_KEY_RE.test(key)) {
        keys.add(key);
      }
    }
  }

  for (const trace of data) {
    const rec = trace as Record<string, unknown>;
    if (typeof rec.xaxis === 'string' && /^x\d*$/.test(rec.xaxis)) {
      keys.add(rec.xaxis === 'x' ? 'xaxis' : `xaxis${rec.xaxis.slice(1)}`);
    }
    if (typeof rec.yaxis === 'string' && /^y\d*$/.test(rec.yaxis)) {
      keys.add(rec.yaxis === 'y' ? 'yaxis' : `yaxis${rec.yaxis.slice(1)}`);
    }
  }

  if (keys.size === 0 && !isNonCartesianOnly(data)) {
    keys.add('xaxis');
    keys.add('yaxis');
  }

  return Array.from(keys).sort();
}

function extractTitleText(title: Layout['title'] | undefined): string {
  if (!title) return '';
  if (typeof title === 'string') return title;
  if (typeof title === 'object' && typeof title.text === 'string') {
    return title.text;
  }
  return '';
}

function normalizeTitleForCompare(text: string): string {
  return text.replace(/<[^>]+>/g, '').replace(/\s+/g, ' ').trim().toLowerCase();
}

function isPlainObject(v: unknown): v is Record<string, unknown> {
  return Boolean(v) && typeof v === 'object' && !Array.isArray(v);
}

/**
 * Builds the initial PrismBench-themed Plotly layout while preserving author intent,
 * subplot axes, and zoom persistence via `uirevision`.
 */
export function buildThemedPlotlyLayout(
  spec: PlotlyFigureSpec,
  isDark: boolean,
  options?: {
    cardTitle?: string;
    height?: number;
  }
): Partial<Layout> {
  const palette = isDark ? PLOTLY_DARK_PALETTE : PLOTLY_LIGHT_PALETTE;
  const baseLayout = (spec.layout ?? {}) as Record<string, unknown>;
  const axisKeys = collectAxisKeys(spec.data, spec.layout);

  const layoutTitleText = extractTitleText(spec.layout?.title);
  const duplicatesHeader =
    Boolean(options?.cardTitle && layoutTitleText) &&
    normalizeTitleForCompare(layoutTitleText) === normalizeTitleForCompare(options!.cardTitle!);

  const baseFont = isPlainObject(baseLayout.font) ? baseLayout.font : {};
  const baseHover = isPlainObject(baseLayout.hoverlabel) ? baseLayout.hoverlabel : {};
  const baseHoverFont = isPlainObject(baseHover.font) ? baseHover.font : {};
  const baseLegend = isPlainObject(baseLayout.legend) ? baseLayout.legend : {};
  const baseLegendFont = isPlainObject(baseLegend.font) ? baseLegend.font : {};
  const baseMargin = isPlainObject(baseLayout.margin) ? baseLayout.margin : {};

  const themed: Record<string, unknown> = {
    ...baseLayout,
    autosize: true,
    uirevision: baseLayout.uirevision ?? 'prismbench-preserve-zoom',
    paper_bgcolor: palette.paperBg,
    plot_bgcolor: palette.plotBg,
    colorway: Array.isArray(baseLayout.colorway) ? baseLayout.colorway : palette.colorway,
    font: {
      family:
        'Inter, "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", -apple-system, BlinkMacSystemFont, sans-serif',
      size: 12,
      ...baseFont,
      color: palette.text,
    },
    hoverlabel: {
      ...baseHover,
      bgcolor: palette.hoverBg,
      bordercolor: palette.hoverBorder,
      font: {
        size: 12,
        ...baseHoverFont,
        color: palette.hoverText,
      },
    },
    legend: {
      ...baseLegend,
      bgcolor: palette.legendBg,
      bordercolor: palette.legendBorder,
      font: {
        ...baseLegendFont,
        color: palette.textSecondary,
      },
    },
    margin: {
      l: 56,
      r: 24,
      b: 48,
      ...baseMargin,
      t: duplicatesHeader ? Math.min(Number(baseMargin.t ?? 28), 32) : (baseMargin.t ?? (layoutTitleText ? 48 : 28)),
    },
  };

  if (options?.height && options.height > 0) {
    themed.height = options.height;
  } else if (baseLayout.height === undefined) {
    themed.height = 420;
  }

  if (duplicatesHeader) {
    themed.title = undefined;
  } else if (spec.layout?.title) {
    if (typeof spec.layout.title === 'string') {
      themed.title = {
        text: spec.layout.title,
        font: { color: palette.text, size: 14 },
      };
    } else if (isPlainObject(spec.layout.title)) {
      const titleFont = isPlainObject(spec.layout.title.font) ? spec.layout.title.font : {};
      themed.title = {
        ...spec.layout.title,
        font: { ...titleFont, color: palette.text },
      };
    }
  }

  for (const axisKey of axisKeys) {
    const existingAxis = isPlainObject(baseLayout[axisKey]) ? baseLayout[axisKey] : {};
    const existingTickFont = isPlainObject(existingAxis.tickfont) ? existingAxis.tickfont : {};
    const existingTitle = existingAxis.title;
    let themedAxisTitle = existingTitle;
    if (typeof existingTitle === 'string') {
      themedAxisTitle = {
        text: existingTitle,
        font: { color: palette.textSecondary },
      };
    } else if (isPlainObject(existingTitle)) {
      const axisTitleFont = isPlainObject(existingTitle.font) ? existingTitle.font : {};
      themedAxisTitle = {
        ...existingTitle,
        font: { ...axisTitleFont, color: palette.textSecondary },
      };
    }

    themed[axisKey] = {
      ...existingAxis,
      gridcolor: palette.grid,
      zerolinecolor: palette.zeroLine,
      linecolor: palette.axisLine,
      tickfont: {
        ...existingTickFont,
        color: palette.textMuted,
      },
      ...(themedAxisTitle !== undefined ? { title: themedAxisTitle } : {}),
    };
  }

  // Handle colorbar tick/title colors if coloraxis is defined (e.g., heatmaps)
  for (const key of Object.keys(baseLayout)) {
    if (/^coloraxis\d*$/.test(key) && isPlainObject(baseLayout[key])) {
      const coloraxis = baseLayout[key];
      const colorbar = isPlainObject(coloraxis.colorbar) ? coloraxis.colorbar : {};
      const cbTickFont = isPlainObject(colorbar.tickfont) ? colorbar.tickfont : {};
      themed[key] = {
        ...coloraxis,
        colorbar: {
          ...colorbar,
          tickfont: { ...cbTickFont, color: palette.textMuted },
        },
      };
    }
  }

  return themed as Partial<Layout>;
}

/**
 * Builds a minimal `Plotly.relayout` patch for Light <-> Dark theme switching.
 * Deliberately excludes axis `range` / `autorange` so active zoom & pan state is preserved!
 */
export function buildThemeRelayoutUpdate(
  spec: PlotlyFigureSpec,
  isDark: boolean
): Record<string, unknown> {
  const palette = isDark ? PLOTLY_DARK_PALETTE : PLOTLY_LIGHT_PALETTE;
  const baseLayout = (spec.layout ?? {}) as Record<string, unknown>;
  const axisKeys = collectAxisKeys(spec.data, spec.layout);

  const patch: Record<string, unknown> = {
    paper_bgcolor: palette.paperBg,
    plot_bgcolor: palette.plotBg,
    'font.color': palette.text,
    'title.font.color': palette.text,
    'hoverlabel.bgcolor': palette.hoverBg,
    'hoverlabel.bordercolor': palette.hoverBorder,
    'hoverlabel.font.color': palette.hoverText,
    'legend.bgcolor': palette.legendBg,
    'legend.bordercolor': palette.legendBorder,
    'legend.font.color': palette.textSecondary,
  };

  for (const axisKey of axisKeys) {
    patch[`${axisKey}.gridcolor`] = palette.grid;
    patch[`${axisKey}.zerolinecolor`] = palette.zeroLine;
    patch[`${axisKey}.linecolor`] = palette.axisLine;
    patch[`${axisKey}.tickfont.color`] = palette.textMuted;
    patch[`${axisKey}.title.font.color`] = palette.textSecondary;
  }

  for (const key of Object.keys(baseLayout)) {
    if (/^coloraxis\d*$/.test(key)) {
      patch[`${key}.colorbar.tickfont.color`] = palette.textMuted;
    }
  }

  return patch;
}

/**
 * Builds a `Plotly.relayout` patch that resets zoom/pan across every axis
 * (restoring any author-provided initial range, or enabling autorange).
 */
export function buildResetZoomUpdate(spec: PlotlyFigureSpec): Record<string, unknown> {
  const baseLayout = (spec.layout ?? {}) as Record<string, unknown>;
  const axisKeys = collectAxisKeys(spec.data, spec.layout);
  const patch: Record<string, unknown> = {};

  for (const axisKey of axisKeys) {
    const existingAxis = isPlainObject(baseLayout[axisKey]) ? baseLayout[axisKey] : null;
    if (existingAxis && Array.isArray(existingAxis.range) && existingAxis.range.length === 2) {
      patch[`${axisKey}.autorange`] = false;
      patch[`${axisKey}.range`] = [...existingAxis.range];
    } else {
      patch[`${axisKey}.autorange`] = true;
    }
  }

  return patch;
}

export function buildPlotlyConfig(specConfig?: Partial<Config>): Partial<Config> {
  const extraRemoved = Array.isArray(specConfig?.modeBarButtonsToRemove)
    ? specConfig.modeBarButtonsToRemove
    : [];
  const mergedRemoved = Array.from(new Set([...PLOTLY_MODEBAR_REMOVE, ...extraRemoved]));

  return {
    ...specConfig,
    ...PLOTLY_DEFAULT_CONFIG,
    modeBarButtonsToRemove: mergedRemoved,
  };
}
