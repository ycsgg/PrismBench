import { describe, expect, it } from 'vitest';
import type { Trial } from '../../types/prism';
import {
  extractHarnessParamName,
  extractTrialHarnessParams,
  formatAxisLabel,
  formatTrialOptionLabel,
  isHarnessParamAxis,
  orderedAxisKeys,
} from '../trialFormat';

function makeTrial(overrides: Partial<Trial> = {}): Trial {
  return {
    id: 'tr_01',
    job_id: 'job_01',
    group_key: 'g1',
    repeat_index: 1,
    status: 'completed',
    axes: {
      harness: 'claude-code',
      benchmark: 'task-1',
      model: 'claude-sonnet',
    },
    reward: { passed: true, score: 1 },
    turns: 5,
    input_tokens: 1000,
    output_tokens: 500,
    cached_tokens: 200,
    cost_usd: 0.05,
    duration_ms: 12000,
    tool_calls: 3,
    net_requests: 0,
    ...overrides,
  };
}

describe('trialFormat harness_param axis formatting', () => {
  it('identifies and formats harness_param.* axis keys cleanly', () => {
    expect(isHarnessParamAxis('harness_param.auto_compact_window')).toBe(true);
    expect(isHarnessParamAxis('harness')).toBe(false);
    expect(extractHarnessParamName('harness_param.auto_compact_window')).toBe(
      'auto_compact_window'
    );
    expect(formatAxisLabel('harness_param.auto_compact_window')).toBe('auto_compact_window');
    expect(formatAxisLabel('harness_param.auto_compact_window', { withPrefix: true })).toBe(
      'Harness: auto_compact_window'
    );
    expect(formatAxisLabel('model', { withPrefix: true })).toBe('model');
  });

  it('orders harness_param.* axes immediately after harness', () => {
    const t1 = makeTrial({
      axes: {
        model: 'claude-sonnet',
        benchmark: 'task-1',
        harness: 'claude-code',
        'harness_param.disable_auto_memory': 'true',
        'harness_param.auto_compact_window': '100000',
      },
    });
    expect(orderedAxisKeys([t1])).toEqual([
      'harness',
      'harness_param.auto_compact_window',
      'harness_param.disable_auto_memory',
      'benchmark',
      'model',
    ]);
  });

  it('extracts trial harness params from axes and falls back to harness_params', () => {
    const tr = makeTrial({
      axes: {
        harness: 'claude-code',
        'harness_param.auto_compact_window': '150000',
      },
      harness_params: {
        auto_compact_window: 150000,
        disable_auto_memory: true,
      },
    });
    expect(extractTrialHarnessParams(tr)).toEqual([
      { key: 'auto_compact_window', value: '150000' },
      { key: 'disable_auto_memory', value: 'true' },
    ]);
  });

  it('includes param name in formatTrialOptionLabel when harness params vary', () => {
    const t1 = makeTrial({
      id: 'tr_a',
      axes: {
        harness: 'claude-code',
        benchmark: 'task-1',
        model: 'claude-sonnet',
        'harness_param.disable_auto_memory': 'true',
      },
    });
    const t2 = makeTrial({
      id: 'tr_b',
      axes: {
        harness: 'claude-code',
        benchmark: 'task-1',
        model: 'claude-sonnet',
        'harness_param.disable_auto_memory': 'false',
      },
    });
    const label = formatTrialOptionLabel(t1, [t1, t2], 'USD', 'en');
    expect(label).toContain('disable_auto_memory=true');
    expect(label).not.toContain('harness_param.');
  });
});
