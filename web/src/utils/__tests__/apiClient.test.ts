import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  ApiError,
  PrismTrajUnavailableError,
  compileExperimentRemote,
  deleteJob,
  fetchTrialTraces,
  formatNativeCost,
  getTrialDisplayStatus,
  openJobInPrismTraj,
  pauseTrial,
  retryTrial,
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
  });
});
