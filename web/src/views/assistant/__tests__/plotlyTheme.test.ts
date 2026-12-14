import { describe, expect, it } from 'vitest';
import {
  PLOTLY_DARK_PALETTE,
  PLOTLY_LIGHT_PALETTE,
  PLOTLY_MIME_TYPE,
  buildPlotlyConfig,
  buildResetZoomUpdate,
  buildThemeRelayoutUpdate,
  buildThemedPlotlyLayout,
  collectAxisKeys,
  isPlotlyFigure,
  parsePlotlySpec,
  sanitizePlotlyFilename,
  type PlotlyFigureSpec,
} from '../plotlyTheme';

describe('plotlyTheme helpers', () => {
  it('detects Plotly MIME types cleanly and leaves image/png static', () => {
    expect(isPlotlyFigure({ mime_type: PLOTLY_MIME_TYPE })).toBe(true);
    expect(isPlotlyFigure({ mime_type: 'APPLICATION/VND.PLOTLY.V1+JSON; charset=utf-8' })).toBe(
      true
    );
    expect(isPlotlyFigure({ mime_type: 'image/png' })).toBe(false);
    expect(isPlotlyFigure({ mime_type: 'application/json' })).toBe(false);
    expect(isPlotlyFigure(null)).toBe(false);
  });

  it('validates and parses Plotly figure JSON specs', () => {
    const valid = parsePlotlySpec({
      data: [{ type: 'scatter', x: [1, 2], y: [3, 4] }],
      layout: { title: 'Latency vs Pass Rate' },
    });
    expect(valid.data).toHaveLength(1);
    expect(valid.layout?.title).toBe('Latency vs Pass Rate');

    expect(() => parsePlotlySpec(null)).toThrow(/object/i);
    expect(() => parsePlotlySpec([])).toThrow(/object/i);
    expect(() => parsePlotlySpec({ layout: {} })).toThrow(/data/i);
  });

  it('collects all subplot axes from both layout and trace refs and skips cartesian axes for pie-only charts', () => {
    const subplotSpec: PlotlyFigureSpec = {
      data: [
        { type: 'scatter', x: [1, 2], y: [3, 4], xaxis: 'x', yaxis: 'y' },
        { type: 'bar', x: ['a', 'b'], y: [5, 6], xaxis: 'x2', yaxis: 'y2' },
      ],
      layout: {
        yaxis3: { title: { text: 'Cost' } },
      } as PlotlyFigureSpec['layout'],
    };
    expect(collectAxisKeys(subplotSpec.data, subplotSpec.layout)).toEqual([
      'xaxis',
      'xaxis2',
      'yaxis',
      'yaxis2',
      'yaxis3',
    ]);

    const pieSpec: PlotlyFigureSpec = {
      data: [{ type: 'pie', labels: ['Pass', 'Fail'], values: [80, 20] }],
    };
    expect(collectAxisKeys(pieSpec.data, pieSpec.layout)).toEqual([]);
  });

  it('builds Light and Dark themed layouts, sets uirevision, and suppresses duplicate card titles', () => {
    const spec: PlotlyFigureSpec = {
      data: [{ type: 'scatter', x: [1, 2], y: [10, 20] }],
      layout: {
        title: { text: 'Pass Rate vs Cost ($)' },
        xaxis: { title: { text: 'Cost ($)' } },
        yaxis: { title: { text: 'Pass Rate (%)' } },
      },
    };

    const light = buildThemedPlotlyLayout(spec, false, { cardTitle: 'Pass Rate vs Cost ($)' });
    expect(light.paper_bgcolor).toBe(PLOTLY_LIGHT_PALETTE.paperBg);
    expect(light.plot_bgcolor).toBe(PLOTLY_LIGHT_PALETTE.plotBg);
    expect(light.font?.color).toBe(PLOTLY_LIGHT_PALETTE.text);
    expect(light.uirevision).toBe('prismbench-preserve-zoom');
    expect(light.title).toBeUndefined();

    const dark = buildThemedPlotlyLayout(spec, true, { cardTitle: 'Different Header' });
    expect(dark.paper_bgcolor).toBe(PLOTLY_DARK_PALETTE.paperBg);
    expect(dark.plot_bgcolor).toBe(PLOTLY_DARK_PALETTE.plotBg);
    expect(dark.hoverlabel?.bgcolor).toBe(PLOTLY_DARK_PALETTE.hoverBg);
    expect((dark.xaxis as { gridcolor?: string })?.gridcolor).toBe(PLOTLY_DARK_PALETTE.grid);
    expect((dark.title as { text?: string })?.text).toBe('Pass Rate vs Cost ($)');
  });

  it('builds Light/Dark relayout patches that never touch axis ranges or autorange (preserves zoom)', () => {
    const spec: PlotlyFigureSpec = {
      data: [
        { type: 'scatter', x: [1, 2], y: [3, 4] },
        { type: 'bar', x: [1, 2], y: [5, 6], xaxis: 'x2', yaxis: 'y2' },
      ],
      layout: {
        xaxis: { range: [0, 10] },
        coloraxis: { colorscale: 'Viridis' },
      } as PlotlyFigureSpec['layout'],
    };

    const darkPatch = buildThemeRelayoutUpdate(spec, true);
    expect(darkPatch.paper_bgcolor).toBe(PLOTLY_DARK_PALETTE.paperBg);
    expect(darkPatch.plot_bgcolor).toBe(PLOTLY_DARK_PALETTE.plotBg);
    expect(darkPatch['xaxis.gridcolor']).toBe(PLOTLY_DARK_PALETTE.grid);
    expect(darkPatch['xaxis2.tickfont.color']).toBe(PLOTLY_DARK_PALETTE.textMuted);
    expect(darkPatch['yaxis2.title.font.color']).toBe(PLOTLY_DARK_PALETTE.textSecondary);
    expect(darkPatch['hoverlabel.bgcolor']).toBe(PLOTLY_DARK_PALETTE.hoverBg);
    expect(darkPatch['coloraxis.colorbar.tickfont.color']).toBe(PLOTLY_DARK_PALETTE.textMuted);

    // Must never reset zoom/pan state on theme switch
    for (const key of Object.keys(darkPatch)) {
      expect(key).not.toMatch(/\.range$/);
      expect(key).not.toMatch(/\.autorange$/);
    }
  });

  it('builds reset-zoom updates for both autorange and explicitly ranged axes', () => {
    const spec: PlotlyFigureSpec = {
      data: [{ type: 'scatter', x: [1, 2], y: [3, 4] }],
      layout: {
        xaxis: { range: [0, 100] },
        yaxis: {},
      },
    };
    const resetPatch = buildResetZoomUpdate(spec);
    expect(resetPatch).toEqual({
      'xaxis.autorange': false,
      'xaxis.range': [0, 100],
      'yaxis.autorange': true,
    });
  });

  it('builds clean Plotly config with required modebar removals and displaylogo disabled', () => {
    const cfg = buildPlotlyConfig({ modeBarButtonsToRemove: ['zoomIn2d'] });
    expect(cfg.displaylogo).toBe(false);
    expect(cfg.responsive).toBe(true);
    expect(cfg.displayModeBar).toBe('hover');
    expect(cfg.modeBarButtonsToRemove).toEqual(
      expect.arrayContaining(['lasso2d', 'select2d', 'autoScale2d', 'sendDataToCloud', 'zoomIn2d'])
    );
  });

  it('sanitizes download filenames safely', () => {
    expect(sanitizePlotlyFilename('Pass Rate vs Cost ($)!')).toBe('pass_rate_vs_cost');
    expect(sanitizePlotlyFilename('   ')).toBe('prismbench_plotly_chart');
  });
});
