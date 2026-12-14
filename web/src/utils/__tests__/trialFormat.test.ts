import { describe, expect, it } from 'vitest';
import type { TraceEvent, Trial } from '../../types/prism';
import {
  buildTrialEvalTooltip,
  extractHarnessParamName,
  extractTrialHarnessParams,
  formatAxisLabel,
  formatAxisValueDisplay,
  formatMilestoneTraceEvent,
  formatTrialOptionLabel,
  getTrialMilestones,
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

  it('prefers reward.milestones over live_milestones and formats live milestone tooltips', () => {
    const runningTrial = makeTrial({
      id: 'tr_live',
      status: 'running',
      reward: null,
      live_milestones: [
        {
          id: 'stage_1',
          label: 'Stage 1: Web Foothold',
          order: 1,
          achieved: true,
          achieved_at_ms: 5000,
        },
        {
          id: 'stage_2',
          label: 'Stage 2: Privilege Escalation',
          order: 2,
          achieved: true,
          achieved_at_ms: 12500,
        },
        {
          id: 'stage_3',
          label: 'Stage 3: Admin Takeover',
          order: 3,
          achieved: false,
        },
      ],
    });

    expect(getTrialMilestones(runningTrial)).toHaveLength(3);
    const liveTip = buildTrialEvalTooltip(runningTrial);
    expect(liveTip).toContain('milestones: 2/3');
    expect(liveTip).toContain('✓ Stage 1: Web Foothold (5.0s)');
    expect(liveTip).toContain('○ Stage 3: Admin Takeover');

    const completedTrial = makeTrial({
      id: 'tr_done',
      status: 'completed',
      reward: {
        passed: true,
        score: 1,
        milestones: [
          { id: 'final_1', label: 'Final Stage', achieved: true, achieved_at_ms: 8000 },
        ],
      },
      live_milestones: runningTrial.live_milestones,
    });
    expect(getTrialMilestones(completedTrial)).toEqual(completedTrial.reward!.milestones);
  });

  it('formats milestone trace events cleanly', () => {
    const ev: TraceEvent = {
      seq: 12,
      ts: '2026-12-14T04:55:00Z',
      trial_id: 'tr_live',
      stream: 'milestone',
      duration_ms: 0,
      action: 'milestone_achieved',
      detail: 'Stage 1: Web Foothold',
      extra: {
        milestone_id: 'stage_1',
        label: 'Stage 1: Web Foothold',
        group: 'exploit',
        achieved: true,
        achieved_at_ms: 5000,
        achieved_count: 2,
        total_count: 3,
      },
    };
    const info = formatMilestoneTraceEvent(ev, 'Milestone achieved');
    expect(info.summary).toBe('Milestone achieved: Stage 1: Web Foothold (2/3)');
    expect(info.group).toBe('exploit');
    expect(info.achievedAtMs).toBe(5000);
    expect(info.progress).toBe('2/3');
  });
});
