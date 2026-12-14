import { describe, expect, it } from 'vitest';
import type { AssetEnvelope, Job, Trial } from '../../../types/prism';
import { buildPinnedModelLeases, extractJobModelIds } from '../modelLeasePool';

const makeJob = (overrides: Partial<Job> = {}): Job => ({
  id: 'job_1',
  name: 'test-job',
  status: 'running',
  mode: 'matrix',
  manifest_digest: 'sha256:abc',
  total_trials: 4,
  completed_trials: 0,
  passed_trials: 0,
  failed_trials: 0,
  total_cost_usd: 0,
  total_input_tokens: 0,
  total_output_tokens: 0,
  created_at: '2026-12-14T00:00:00Z',
  ...overrides,
});

const makeModelAsset = (id: string, upstreamModel: string, maxConcurrency: number): AssetEnvelope => ({
  id,
  name: id,
  kind: 'model',
  spec: {
    upstream_model: upstreamModel,
    max_concurrency: maxConcurrency,
  },
});

describe('modelLeasePool', () => {
  it('extracts model ids from trials and manifest slots', () => {
    const job = makeJob({
      manifest: {
        matrix: { model: ['m-primary'] },
        model_slots: { control: ['m-control'] },
        default_judge_model: 'm-judge',
      },
    });
    const trials = [
      { id: 'tr_1', axes: { model: 'm-trial', 'model:fast': 'm-fast' } } as unknown as Trial,
    ];
    const ids = extractJobModelIds(job, trials);
    expect(ids.sort()).toEqual(['m-control', 'm-fast', 'm-judge', 'm-primary', 'm-trial']);
  });

  it('pins 0 / limit lanes while job is active even when live snapshot is empty', () => {
    const job = makeJob({
      status: 'running',
      manifest: { matrix: { model: ['glm-5-1'] } },
    });
    const leases = buildPinnedModelLeases({
      liveLeases: [],
      rememberedLimits: {},
      jobs: [job],
      currentJob: job,
      trials: [],
      modelAssets: [makeModelAsset('glm-5-1', 'ep-glm-5-1', 12)],
      anyJobRunning: true,
    });
    expect(leases).toEqual([{ model_key: 'ep-glm-5-1', busy: 0, limit: 12, queued: 0 }]);
  });

  it('keeps remembered lease at 0 / limit after busy drops back to 0', () => {
    const job = makeJob({ status: 'running' });
    const leases = buildPinnedModelLeases({
      liveLeases: [],
      rememberedLimits: { 'claude-opus-4-6': 8 },
      jobs: [job],
      currentJob: job,
      trials: [],
      modelAssets: [],
      anyJobRunning: true,
    });
    expect(leases).toEqual([{ model_key: 'claude-opus-4-6', busy: 0, limit: 8, queued: 0 }]);
  });

  it('overlays live busy/queued counts onto pinned lanes without changing order', () => {
    const job = makeJob({
      status: 'running',
      manifest: { matrix: { model: ['m-a', 'm-b'] } },
    });
    const leases = buildPinnedModelLeases({
      liveLeases: [{ model_key: 'alpha-model', busy: 3, limit: 10, queued: 1 }],
      rememberedLimits: {},
      jobs: [job],
      currentJob: job,
      trials: [],
      modelAssets: [
        makeModelAsset('m-b', 'zeta-model', 6),
        makeModelAsset('m-a', 'alpha-model', 10),
      ],
      anyJobRunning: true,
    });
    expect(leases).toEqual([
      { model_key: 'alpha-model', busy: 3, limit: 10, queued: 1 },
      { model_key: 'zeta-model', busy: 0, limit: 6, queued: 0 },
    ]);
  });

  it('returns empty when no jobs are active and no live leases exist', () => {
    const job = makeJob({
      status: 'completed',
      manifest: { matrix: { model: ['m-a'] } },
    });
    const leases = buildPinnedModelLeases({
      liveLeases: [],
      rememberedLimits: { 'alpha-model': 10 },
      jobs: [job],
      currentJob: job,
      trials: [],
      modelAssets: [makeModelAsset('m-a', 'alpha-model', 10)],
      anyJobRunning: false,
    });
    expect(leases).toEqual([]);
  });
});
