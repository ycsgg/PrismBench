import { describe, expect, it } from 'vitest';
import type { Trial } from '../../types/prism';
import {
  extractHarnessParamName,
  extractTrialHarnessParams,
  formatAxisLabel,
  formatAxisValueDisplay,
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

  it('formats job axis bilingually, places job cleanly in orderedAxisKeys, and prefixes multi-job option labels', () => {
    expect(formatAxisLabel('job')).toBe('Experiment');
    expect(formatAxisLabel('job', { locale: 'en' })).toBe('Experiment');
    expect(formatAxisLabel('job', { locale: 'zh' })).toBe('实验');

    const t1 = makeTrial({
      id: 'tr_1',
      job_id: 'job_1',
      axes: {
        job: 'Exp Alpha',
        model: 'claude-sonnet',
        benchmark: 'task-1',
        harness: 'claude-code',
        custom_axis: 'foo',
      },
    });
    const t2 = makeTrial({
      id: 'tr_2',
      job_id: 'job_2',
      axes: {
        job: 'Exp Beta',
        model: 'claude-sonnet',
        benchmark: 'task-1',
        harness: 'codex-cli',
        custom_axis: 'foo',
      },
    });

    expect(orderedAxisKeys([t1, t2])).toEqual([
      'harness',
      'benchmark',
      'model',
      'job',
      'custom_axis',
    ]);

    const label = formatTrialOptionLabel(t1, [t1, t2], 'USD', 'en');
    expect(label.startsWith('[Exp Alpha] ')).toBe(true);
    expect(label).toContain('claude-code');
    expect(label.match(/Exp Alpha/g)?.length).toBe(1);
  });

  it('compacts multi-item plus-joined axes while keeping <= 2 items and non-list axes intact', () => {
    const sixToolsets =
      'chromium-misc+crypto-libs+pwntools+reverse+sage+web-pentest';
    expect(formatAxisValueDisplay('toolset', sixToolsets)).toBe('chromium-misc +5');
    expect(formatAxisValueDisplay('toolset', sixToolsets, { maxItems: 2 })).toBe(
      'chromium-misc, crypto-libs +4'
    );
    expect(formatAxisValueDisplay('toolset', 'crypto-libs+pwntools')).toBe(
      'crypto-libs + pwntools'
    );
    expect(formatAxisValueDisplay('toolset', 'pwntools')).toBe('pwntools');
    expect(formatAxisValueDisplay('mcp', 'a+b+c')).toBe('a +2');
    expect(formatAxisValueDisplay('context', 'ctx1+ctx2+ctx3+ctx4')).toBe('ctx1 +3');
    // Non-list axes remain untouched even if containing '+'
    expect(formatAxisValueDisplay('model', 'claude-3+sonnet+v2')).toBe(
      'claude-3+sonnet+v2'
    );
  });
});
