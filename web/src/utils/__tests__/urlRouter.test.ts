import { describe, expect, it } from 'vitest';
import { buildUrlFromState, parseUrlState } from '../urlRouter';

describe('urlRouter', () => {
  it('parses root and unknown paths as overview', () => {
    expect(parseUrlState('/', '')).toEqual({ view: 'overview' });
    expect(parseUrlState('/unknown-page', '')).toEqual({ view: 'overview' });
    expect(parseUrlState('/overview', '')).toEqual({ view: 'overview' });
  });

  it('parses builder, catalog, monitor, analytics, and arena routes with query params', () => {
    expect(parseUrlState('/builder', '')).toEqual({ view: 'builder' });
    expect(parseUrlState('/catalog', '?dock=benchmark')).toEqual({
      view: 'catalog',
      catalogDock: 'benchmark',
    });
    expect(parseUrlState('/catalog', '?dock=invalid')).toEqual({
      view: 'catalog',
    });
    expect(parseUrlState('/monitor', '?job=job_123')).toEqual({
      view: 'monitor',
      monitorJobId: 'job_123',
    });
    expect(
      parseUrlState('/analytics', '?jobs=job_a,job_b,job_a&tab=trace&trial=tr_1')
    ).toEqual({
      view: 'analytics',
      analyticsJobIds: ['job_a', 'job_b'],
      analyticsSubTab: 'trace',
      selectedTrialId: 'tr_1',
    });
    expect(parseUrlState('/analytics', '?job=job_single&tab=diff')).toEqual({
      view: 'analytics',
      analyticsJobIds: ['job_single'],
      analyticsSubTab: 'diff',
    });
    expect(parseUrlState('/arena', '?job=job_999')).toEqual({
      view: 'arena',
      arenaJobId: 'job_999',
    });
  });

  it('builds clean minimal URLs and round-trips accurately', () => {
    expect(buildUrlFromState({ view: 'overview' })).toBe('/overview');
    expect(buildUrlFromState({ view: 'builder' })).toBe('/builder');
    expect(buildUrlFromState({ view: 'catalog', catalogDock: 'model' })).toBe('/catalog');
    expect(buildUrlFromState({ view: 'catalog', catalogDock: 'toolset' })).toBe(
      '/catalog?dock=toolset'
    );
    expect(buildUrlFromState({ view: 'monitor', monitorJobId: 'job_abc' })).toBe(
      '/monitor?job=job_abc'
    );
    expect(
      buildUrlFromState({
        view: 'analytics',
        analyticsJobIds: ['job_a'],
        analyticsSubTab: 'matrix',
      })
    ).toBe('/analytics?job=job_a');
    expect(
      buildUrlFromState({
        view: 'analytics',
        analyticsJobIds: ['job_a', 'job_b'],
        analyticsSubTab: 'trace',
        selectedTrialId: 'tr_001',
      })
    ).toBe('/analytics?jobs=job_a%2Cjob_b&tab=trace&trial=tr_001');

    const built = buildUrlFromState({
      view: 'analytics',
      analyticsJobIds: ['job_1', 'job_2'],
      analyticsSubTab: 'trace',
      selectedTrialId: 'tr_02',
    });
    const [path, qs] = built.split('?');
    expect(parseUrlState(path, qs ? `?${qs}` : '')).toEqual({
      view: 'analytics',
      analyticsJobIds: ['job_1', 'job_2'],
      analyticsSubTab: 'trace',
      selectedTrialId: 'tr_02',
    });
  });
});
