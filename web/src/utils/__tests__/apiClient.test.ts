import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  ApiError,
  PrismTrajUnavailableError,
  compileExperimentRemote,
  deleteHarnessPreset,
  deleteJob,
  fetchAllAssetsBundle,
  fetchTrialTraces,
  formatNativeCost,
  getHarnessBuiltInPresets,
  getHarnessParamSpecs,
  getJobAblation,
  getTrialDisplayStatus,
  getTrialTrajectoryDigest,
  createTrialObservation,
  normalizePresetParams,
  openJobInPrismTraj,
  pauseTrial,
  retryTrial,
  saveHarnessPreset,
  updateJobConcurrency,
} from '../apiClient';

function mockJsonResponse(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe('apiClient structured HTTP error decoding', () => {
  it('decodes HTTP 409 Conflict with structured error message and code', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      mockJsonResponse(409, {
        error: 'trial is already terminal',
        code: 'trial_terminal',
      })
    );
    vi.stubGlobal('fetch', fetchMock);

    await expect(pauseTrial('tr_123')).rejects.toSatisfy((err: unknown) => {
      expect(err).toBeInstanceOf(ApiError);
      const apiErr = err as ApiError;
      expect(apiErr.status).toBe(409);
      expect(apiErr.code).toBe('trial_terminal');
      expect(apiErr.message).toBe('trial is already terminal');
      return true;
    });
    expect(fetchMock).toHaveBeenCalledWith('/api/v1/trials/tr_123/pause', { method: 'POST' });
  });

  it('decodes HTTP 404 Not Found and falls back to HTTP status when body is non-JSON', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(mockJsonResponse(404, { error: 'job not found' }))
      .mockResolvedValueOnce(new Response('not found plain text', { status: 404 }));
    vi.stubGlobal('fetch', fetchMock);

    await expect(deleteJob('job/with space', true)).rejects.toMatchObject({
      name: 'ApiError',
      status: 404,
      message: 'job not found',
    });
    expect(fetchMock).toHaveBeenNthCalledWith(
      1,
      '/api/v1/jobs/job%2Fwith%20space?force=true',
      { method: 'DELETE' }
    );

    await expect(deleteJob('missing')).rejects.toMatchObject({
      name: 'ApiError',
      status: 404,
      message: 'HTTP 404',
    });
  });

  it('decodes HTTP 503 for PrismTraj handoff into PrismTrajUnavailableError', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      mockJsonResponse(503, {
        error: 'prismtraj daemon unreachable',
        code: 'prismtraj_unreachable',
        url: 'http://127.0.0.1:8430',
        hint: 'prismtraj --port 8430',
      })
    );
    vi.stubGlobal('fetch', fetchMock);

    await expect(openJobInPrismTraj('job_1', { view: 'analytics' })).rejects.toSatisfy(
      (err: unknown) => {
        expect(err).toBeInstanceOf(PrismTrajUnavailableError);
        const ptErr = err as PrismTrajUnavailableError;
        expect(ptErr.code).toBe('prismtraj_unreachable');
        expect(ptErr.url).toBe('http://127.0.0.1:8430');
        expect(ptErr.hint).toBe('prismtraj --port 8430');
        return true;
      }
    );
  });

  it('decodes HTTP 503 on standard API endpoints as ApiError', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      mockJsonResponse(503, { error: 'scheduler overloaded', code: 'overloaded' })
    );
    vi.stubGlobal('fetch', fetchMock);

    await expect(compileExperimentRemote('version: "0.2"')).rejects.toMatchObject({
      name: 'ApiError',
      status: 503,
      code: 'overloaded',
      message: 'scheduler overloaded',
    });
  });
});

describe('compileExperimentRemote & query encoding', () => {
  it('posts YAML payload with AbortSignal to /api/v1/experiments/compile', async () => {
    const controller = new AbortController();
    const expected = {
      trial_count: 4,
      estimated_max_cost_usd: 10,
      manifest: {
        schema_version: '0.2',
        lock_digest: 'sha256:deadbeef',
        compiled_at: '2026-12-10T00:00:00Z',
        experiment_name: 'demo',
        repeats: 1,
        concurrency: 2,
        trials: [],
      },
    };
    const fetchMock = vi.fn().mockResolvedValue(mockJsonResponse(200, expected));
    vi.stubGlobal('fetch', fetchMock);

    const res = await compileExperimentRemote('name: demo\n', controller.signal);
    expect(res).toEqual(expected);
    expect(fetchMock).toHaveBeenCalledWith('/api/v1/experiments/compile', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ yaml: 'name: demo\n' }),
      signal: controller.signal,
    });
  });

  it('encodes expand_refs and include_raw query params and computes trace offsets', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      mockJsonResponse(200, {
        items: [
          { seq: 1, ts: '2026-12-10T00:00:00.000Z', trial_id: 'tr_1', stream: 'llm', duration_ms: 100 },
          { seq: 2, ts: '2026-12-10T00:00:01.250Z', trial_id: 'tr_1', stream: 'tool', duration_ms: 50 },
        ],
      })
    );
    vi.stubGlobal('fetch', fetchMock);

    const traces = await fetchTrialTraces('tr_1', { expandRefs: true, includeRaw: true });
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/v1/trials/tr_1/traces?include_raw=true&expand_refs=true',
      undefined
    );
    expect(traces[0].offset_ms).toBe(0);
    expect(traces[1].offset_ms).toBe(1250);
  });

  it('formats native currency symbols accurately', () => {
    expect(formatNativeCost(1.5, 'USD', 2)).toBe('$1.50');
    expect(formatNativeCost(12.3456, 'CNY', 4)).toBe('¥12.3456');
    expect(formatNativeCost(3.2, 'EUR', 2)).toBe('€3.20');
    expect(formatNativeCost(null, 'JPY', 0)).toBe('0 JPY');
  });

  it('posts single-trial retry and decodes 409 conflict', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        mockJsonResponse(200, {
          job: { id: 'job_1', status: 'running' },
          trial: { id: 'tr_1', status: 'pending' },
        })
      )
      .mockResolvedValueOnce(
        mockJsonResponse(409, { error: 'trial "tr_1" (status=running): trial is already active' })
      );
    vi.stubGlobal('fetch', fetchMock);

    const res = await retryTrial('tr_1');
    expect(res.trial.status).toBe('pending');
    expect(fetchMock).toHaveBeenNthCalledWith(1, '/api/v1/trials/tr_1/retry', { method: 'POST' });

    await expect(retryTrial('tr_1')).rejects.toMatchObject({
      name: 'ApiError',
      status: 409,
    });
  });

  it('separates execution error from graded fail in getTrialDisplayStatus', () => {
    const base = {
      id: 'tr_1',
      job_id: 'job_1',
      group_key: 'g1',
      repeat_index: 1,
      axes: {},
      turns: 1,
      input_tokens: 0,
      output_tokens: 0,
      cached_tokens: 0,
      cost_usd: 0,
      duration_ms: 0,
      tool_calls: 0,
      net_requests: 0,
    };
    expect(getTrialDisplayStatus({ ...base, status: 'failed' })).toBe('error');
    expect(
      getTrialDisplayStatus({
        ...base,
        status: 'completed',
        reward: { passed: false, score: 0, status: 'fail' },
      })
    ).toBe('failed');
    expect(
      getTrialDisplayStatus({
        ...base,
        status: 'completed',
        reward: { passed: true, score: 1, status: 'pass' },
      })
    ).toBe('passed');
    expect(
      getTrialDisplayStatus({
        ...base,
        status: 'completed',
        reward: { passed: false, score: 0, status: 'pending_evaluation' },
      })
    ).toBe('pending_evaluation');
    expect(
      getTrialDisplayStatus({
        ...base,
        status: 'completed',
        reward: {
          passed: false,
          score: 76.7,
          status: 'evaluated',
          primary_metric: 'speedup',
          metrics: { speedup: { kind: 'number', number: 76.7, unit: 'x', direction: 'higher' } },
        },
      })
    ).toBe('evaluated');
  });

  it('fetches job ablation report, trajectory digest, and posts unclamped observations', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        mockJsonResponse(200, {
          job_id: 'job_1',
          job_name: 'Opt Bench',
          status: 'completed',
          groups: [],
          overall: {
            total_trials: 2,
            completed_trials: 2,
            passed_trials: 0,
            evaluated_trials: 2,
            binary_trials: 0,
            pass_rate: 0,
            total_cost_native: 0,
            total_tokens: 0,
            avg_turns: 0,
          },
        })
      )
      .mockResolvedValueOnce(
        mockJsonResponse(200, {
          trial_id: 'tr_1',
          source: 'local',
          digest: 'Turn 1: ran pytest',
        })
      )
      .mockResolvedValueOnce(
        mockJsonResponse(201, {
          id: 'obs_1',
          trial_id: 'tr_1',
          source: 'human',
          evaluator_id: 'style-reviewer',
          score: null,
          passed: null,
          metrics: { overall_craft: { kind: 'number', number: 8.5, unit: 'pts' } },
        })
      );
    vi.stubGlobal('fetch', fetchMock);

    const report = await getJobAblation('job_1', ['harness', 'model']);
    expect(report.overall.evaluated_trials).toBe(2);
    expect(fetchMock).toHaveBeenNthCalledWith(
      1,
      '/api/v1/jobs/job_1/ablation?group_by=harness%2Cmodel',
      undefined
    );

    const digest = await getTrialTrajectoryDigest('tr_1');
    expect(digest.digest).toBe('Turn 1: ran pytest');
    expect(fetchMock).toHaveBeenNthCalledWith(
      2,
      '/api/v1/trials/tr_1/trajectory-digest',
      undefined
    );

    const obs = await createTrialObservation('tr_1', {
      source: 'human',
      evaluator_id: 'style-reviewer',
      score: null,
      passed: null,
      metrics: { overall_craft: { kind: 'number', number: 8.5, unit: 'pts' } },
    });
    expect(obs.score).toBeNull();
    expect(obs.metrics?.overall_craft?.number).toBe(8.5);
  });
});

describe('harness presets API & spec extractors', () => {
  it('saves and deletes custom harness presets via /api/v1/harness-presets', async () => {
    const savedAsset = {
      id: 'preset-fast',
      kind: 'harness_preset' as const,
      name: 'Fast Compact',
      spec: { harness: 'claude-code', params: { auto_compact_window: 100000 } },
    };
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(mockJsonResponse(201, savedAsset))
      .mockResolvedValueOnce(mockJsonResponse(200, { deleted: 'preset-fast' }));
    vi.stubGlobal('fetch', fetchMock);

    const created = await saveHarnessPreset({
      name: 'Fast Compact',
      harness: 'claude-code',
      params: { auto_compact_window: 100000 },
    });
    expect(created).toEqual(savedAsset);
    expect(fetchMock).toHaveBeenNthCalledWith(1, '/api/v1/harness-presets', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        name: 'Fast Compact',
        harness: 'claude-code',
        params: { auto_compact_window: 100000 },
      }),
    });

    const del = await deleteHarnessPreset('preset/fast');
    expect(del).toEqual({ deleted: 'preset-fast' });
    expect(fetchMock).toHaveBeenNthCalledWith(2, '/api/v1/harness-presets/preset%2Ffast', {
      method: 'DELETE',
    });
  });

  it('splits harness_preset assets from dock catalog in fetchAllAssetsBundle', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      mockJsonResponse(200, {
        items: [
          { id: 'claude-code', kind: 'harness', name: 'Claude Code', spec: {} },
          {
            id: 'my-preset',
            kind: 'harness_preset',
            name: 'My Preset',
            spec: { harness: 'claude-code', params: { disable_auto_memory: true } },
          },
        ],
      })
    );
    vi.stubGlobal('fetch', fetchMock);

    const bundle = await fetchAllAssetsBundle();
    expect(bundle.catalog.harness).toHaveLength(1);
    expect(bundle.harnessPresets).toHaveLength(1);
    expect(bundle.harnessPresets[0].id).toBe('my-preset');
  });

  it('parses harness spec.params, spec.presets, and normalizes scalar/array preset params', () => {
    const harnessAsset = {
      id: 'claude-code',
      kind: 'harness' as const,
      name: 'Claude Code',
      spec: {
        params: {
          auto_compact_window: {
            label: 'Auto Compact Window',
            type: 'int',
            default: 150000,
            min: 10000,
            max: 200000,
          },
          disable_auto_memory: {
            type: 'bool',
            default: false,
          },
          effort: {
            type: 'enum',
            default: 'medium',
            options: [{ value: 'low', label: 'Low' }, 'high'],
          },
        },
        presets: [
          {
            id: 'ablation-mem',
            name: 'Memory Ablation',
            params: {
              auto_compact_window: 120000,
              disable_auto_memory: [true, false],
              effort: ['low', 'high'],
            },
          },
        ],
      },
    };

    const specs = getHarnessParamSpecs(harnessAsset);
    expect(Object.keys(specs)).toEqual(['auto_compact_window', 'disable_auto_memory', 'effort']);
    expect(specs.effort.options).toEqual([
      { value: 'low', label: 'Low' },
      { value: 'high' },
    ]);

    const presets = getHarnessBuiltInPresets(harnessAsset);
    expect(presets).toHaveLength(1);
    const normalized = normalizePresetParams(presets[0].params, specs);
    expect(normalized).toEqual({
      auto_compact_window: [120000],
      disable_auto_memory: [true, false],
      effort: ['low', 'high'],
    });
  });

  it('updateJobConcurrency sends PATCH /api/v1/jobs/{id}/concurrency with integer payload', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      mockJsonResponse(200, {
        id: 'job_live',
        status: 'running',
        manifest: { concurrency: 16 },
      })
    );
    vi.stubGlobal('fetch', fetchMock);

    const updated = await updateJobConcurrency('job_live', 16);
    expect(updated.manifest?.concurrency).toBe(16);
    expect(fetchMock).toHaveBeenCalledWith('/api/v1/jobs/job_live/concurrency', {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ concurrency: 16 }),
    });
  });
});
