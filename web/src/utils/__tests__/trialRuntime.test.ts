import { describe, expect, it } from 'vitest';
import type { Trial } from '../../types/prism';
import { getTrialRuntime } from '../trialRuntime';

function makeBaseTrial(overrides: Partial<Trial> = {}): Trial {
  return {
    id: 'tr_001',
    job_id: 'job_001',
    group_key: 'g1',
    repeat_index: 1,
    status: 'paused',
    axes: { model: 'claude', harness: 'codex-cli' },
    turns: 3,
    input_tokens: 1000,
    output_tokens: 500,
    cached_tokens: 0,
    cost_usd: 0.05,
    duration_ms: 12000,
    tool_calls: 2,
    net_requests: 0,
    ...overrides,
  };
}

describe('getTrialRuntime', () => {
  it('prefers typed trial.runtime fields over legacy trial.extra keys', () => {
    const trial = makeBaseTrial({
      runtime: {
        pause_count: 3,
        cold_swap_count: 2,
        swap_mode: 'cold_swap',
        paused_reason: 'time_slice',
        frozen_memory_mb: 0,
        slice_started_at: '2026-12-10T01:02:03Z',
        mode_b_checkpoint_image: 'prism-ckpt:tr_001',
        auto_retry_count: 1,
        termination_reason: 'wall_timeout',
      },
      extra: {
        pause_count: 99,
        cold_swap_count: 99,
        swap_mode: 'hot_freeze',
        paused_reason: 'user_pause_job',
        frozen_memory_mb: 2048,
        slice_started_at: '2025-01-01T00:00:00Z',
        mode_b_checkpoint_image: 'legacy-ckpt',
        auto_retry_count: 5,
        termination_reason: 'harness_crash',
      },
    });

    expect(getTrialRuntime(trial)).toEqual({
      pause_count: 3,
      cold_swap_count: 2,
      swap_mode: 'cold_swap',
      paused_reason: 'time_slice',
      frozen_memory_mb: 0,
      slice_started_at: '2026-12-10T01:02:03Z',
      mode_b_checkpoint_image: 'prism-ckpt:tr_001',
      auto_retry_count: 1,
      termination_reason: 'wall_timeout',
    });
  });

  it('transparently falls back to legacy trial.extra keys when trial.runtime is absent', () => {
    const trial = makeBaseTrial({
      extra: {
        pause_count: 2,
        cold_swap_count: 1,
        swap_mode: 'hot_freeze',
        paused_reason: 'user_pause_trial',
        frozen_memory_mb: 1536,
        slice_started_at: '2026-12-10T00:30:00Z',
        mode_b_checkpoint_image: 'prism-ckpt:legacy',
        auto_retry_count: 2,
        termination_reason: 'budget_tripped',
        harness_env: { FOO: 'bar' },
      },
    });

    expect(getTrialRuntime(trial)).toEqual({
      pause_count: 2,
      cold_swap_count: 1,
      swap_mode: 'hot_freeze',
      paused_reason: 'user_pause_trial',
      frozen_memory_mb: 1536,
      slice_started_at: '2026-12-10T00:30:00Z',
      mode_b_checkpoint_image: 'prism-ckpt:legacy',
      auto_retry_count: 2,
      termination_reason: 'budget_tripped',
    });
  });

  it('hydrates per-field when runtime is partially populated and ignores malformed extra values', () => {
    const trial = makeBaseTrial({
      runtime: {
        swap_mode: 'cold_swap',
        pause_count: 4,
      },
      extra: {
        pause_count: 1,
        paused_reason: 'time_slice',
        frozen_memory_mb: 'not-a-number',
        auto_retry_count: Number.NaN,
        slice_started_at: '',
      },
    });

    expect(getTrialRuntime(trial)).toEqual({
      swap_mode: 'cold_swap',
      pause_count: 4,
      paused_reason: 'time_slice',
    });
  });

  it('returns an empty object when neither runtime nor legacy extra keys exist', () => {
    const trial = makeBaseTrial();
    expect(getTrialRuntime(trial)).toEqual({});
  });
});
