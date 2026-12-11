import { describe, expect, it } from 'vitest';
import type { Trial } from '../../../types/prism';
import {
  formatCompositeAxisTitle,
  formatCompositeAxisValue,
  getCompositeAxisKey,
  pickSmartPrimaryAxes,
} from '../axisCompose';

function makeTrial(overrides: Partial<Trial> = {}): Trial {
  return {
    id: overrides.id ?? 'trial-1',
    job_id: overrides.job_id ?? 'job-1',
    group_key: overrides.group_key ?? 'g1',
    repeat_index: overrides.repeat_index ?? 1,
    status: overrides.status ?? 'completed',
    axes: overrides.axes ?? {
      harness: 'claude-code',
      benchmark: 'task-a',
      model: 'deepseek-flash',
    },
    reward: overrides.reward !== undefined ? overrides.reward : { passed: true, score: 1 },
    turns: overrides.turns ?? 10,
    input_tokens: overrides.input_tokens ?? 1000,
    output_tokens: overrides.output_tokens ?? 500,
    cached_tokens: overrides.cached_tokens ?? 0,
    cost_usd: overrides.cost_usd ?? 0.1,
    duration_ms: overrides.duration_ms ?? 60_000,
    tool_calls: overrides.tool_calls ?? 4,
    net_requests: overrides.net_requests ?? 0,
  };
}

describe('axisCompose', () => {
  describe('getCompositeAxisKey & formatCompositeAxisValue', () => {
    it('returns raw single axis value and deterministic NUL-joined composite key', () => {
      const tr = makeTrial({
        axes: {
          harness: 'claude-code',
          model: 'deepseek-flash',
          job: 'Exp 1',
        },
      });
      expect(getCompositeAxisKey(tr, ['harness'])).toBe('claude-code');
      expect(getCompositeAxisKey(tr, ['harness', 'model'])).toBe(
        'claude-code\0deepseek-flash'
      );
      expect(getCompositeAxisKey(tr, ['harness', 'model', 'job'])).toBe(
        'claude-code\0deepseek-flash\0Exp 1'
      );
    });

    it('formats composite values cleanly, omitting empty harness_param.* and showing — for missing non-param axes', () => {
      const trWithParam = makeTrial({
        axes: {
          harness: 'claude-code',
          model: 'deepseek-flash',
          'harness_param.auto_compact_window': '64000',
        },
      });
      const trWithoutParam = makeTrial({
        axes: {
          harness: 'codex-cli',
          model: 'deepseek-flash',
        },
      });
      const trMissingModel = makeTrial({
        axes: {
          harness: 'codex-cli',
        },
      });

      expect(
        formatCompositeAxisValue(trWithParam, ['harness', 'model'], 'en')
      ).toBe('claude-code × deepseek-flash');
      expect(
        formatCompositeAxisValue(
          trWithParam,
          ['harness', 'harness_param.auto_compact_window'],
          'en'
        )
      ).toBe('claude-code × 64000');
      expect(
        formatCompositeAxisValue(
          trWithoutParam,
          ['harness', 'harness_param.auto_compact_window'],
          'en'
        )
      ).toBe('codex-cli');
      expect(
        formatCompositeAxisValue(trMissingModel, ['harness', 'model'], 'en')
      ).toBe('codex-cli × —');
    });

    it('compacts long multi-item toolset values by default and supports full=true for tooltips', () => {
      const tr = makeTrial({
        axes: {
          harness: 'claude-code',
          toolset: 'chromium-misc+crypto-libs+pwntools+reverse+sage+web-pentest',
        },
      });
      expect(formatCompositeAxisValue(tr, ['harness', 'toolset'], 'en')).toBe(
        'claude-code × chromium-misc +5'
      );
      expect(
        formatCompositeAxisValue(tr, ['harness', 'toolset'], 'en', { full: true })
      ).toBe(
        'claude-code × chromium-misc+crypto-libs+pwntools+reverse+sage+web-pentest'
      );
    });

    it('formats bilingual composite titles cleanly', () => {
      expect(formatCompositeAxisTitle(['harness', 'model'], 'en')).toBe(
        'Harness × Model'
      );
      expect(formatCompositeAxisTitle(['harness', 'model'], 'zh')).toBe(
        '框架 × 模型'
      );
      expect(formatCompositeAxisTitle(['harness', 'model', 'job'], 'zh')).toBe(
        '框架 × 模型 × 实验'
      );
      expect(
        formatCompositeAxisTitle(['harness', 'harness_param.auto_compact_window'], 'en')
      ).toBe('Harness × auto_compact_window');
    });
  });

  describe('pickSmartPrimaryAxes', () => {
    it('picks ["harness", "model"] cleanly for the 3-experiment multi-job dataset despite noisy varying axes', () => {
      const trials: Trial[] = [
        // Exp 1: claude-code & codex-cli on deepseek-flash
        makeTrial({
          id: 'e1-1',
          job_id: 'job-1',
          axes: {
            harness: 'claude-code',
            model: 'deepseek-flash',
            benchmark: 'task-1',
            toolset: 'a+b',
            context: 'ctx-a',
            prompt: 'p1',
            job: 'Exp 1',
          },
        }),
        makeTrial({
          id: 'e1-2',
          job_id: 'job-1',
          axes: {
            harness: 'codex-cli',
            model: 'deepseek-flash',
            benchmark: 'task-1',
            toolset: 'a+b',
            context: 'ctx-a',
            prompt: 'p1',
            job: 'Exp 1',
          },
        }),
        // Exp 2: codex-cli on deepseek-flash
        makeTrial({
          id: 'e2-1',
          job_id: 'job-2',
          axes: {
            harness: 'codex-cli',
            model: 'deepseek-flash',
            benchmark: 'task-1',
            toolset: 'c+d',
            context: 'ctx-b',
            prompt: 'p2',
            job: 'Exp 2',
          },
        }),
        // Exp 3: codex-cli on deepseek-flash-cyber
        makeTrial({
          id: 'e3-1',
          job_id: 'job-3',
          axes: {
            harness: 'codex-cli',
            model: 'deepseek-flash-cyber',
            benchmark: 'task-2',
            toolset: 'c+d',
            context: 'ctx-b',
            prompt: 'p2',
            job: 'Exp 3',
          },
        }),
      ];

      const varyingAxes = [
        'harness',
        'benchmark',
        'model',
        'prompt',
        'context',
        'toolset',
        'job',
      ];
      expect(pickSmartPrimaryAxes(trials, varyingAxes)).toEqual(['harness', 'model']);
    });

    it('returns single primary axis when other varying axes are purely incidental across jobs', () => {
      const trials: Trial[] = [
        makeTrial({
          id: 't1',
          job_id: 'job-1',
          axes: {
            harness: 'claude-code',
            model: 'deepseek-flash',
            toolset: 'ts-a',
            job: 'Exp 1',
          },
        }),
        makeTrial({
          id: 't2',
          job_id: 'job-2',
          axes: {
            harness: 'codex-cli',
            model: 'deepseek-flash',
            toolset: 'ts-b',
            job: 'Exp 2',
          },
        }),
      ];
      expect(pickSmartPrimaryAxes(trials, ['harness', 'toolset', 'job'])).toEqual([
        'harness',
      ]);
    });

    it('includes secondary config axis when it genuinely varies within primary axis groups', () => {
      const trials: Trial[] = [
        makeTrial({
          id: 't1',
          axes: { harness: 'claude-code', model: 'deepseek-flash', prompt: 'concise' },
        }),
        makeTrial({
          id: 't2',
          axes: { harness: 'claude-code', model: 'deepseek-flash', prompt: 'detailed' },
        }),
        makeTrial({
          id: 't3',
          axes: { harness: 'codex-cli', model: 'deepseek-flash', prompt: 'concise' },
        }),
      ];
      expect(pickSmartPrimaryAxes(trials, ['harness', 'prompt'])).toEqual([
        'harness',
        'prompt',
      ]);
    });

    it('returns ["job"] when only job varies across identical configs', () => {
      const trials: Trial[] = [
        makeTrial({
          id: 't1',
          job_id: 'job-1',
          axes: { harness: 'claude-code', model: 'deepseek-flash', benchmark: 'task-1', job: 'Run 1' },
        }),
        makeTrial({
          id: 't2',
          job_id: 'job-2',
          axes: { harness: 'claude-code', model: 'deepseek-flash', benchmark: 'task-1', job: 'Run 2' },
        }),
      ];
      expect(pickSmartPrimaryAxes(trials, ['job'])).toEqual(['job']);
    });

    it('falls back gracefully when no non-benchmark axes vary', () => {
      const trials: Trial[] = [
        makeTrial({
          id: 't1',
          axes: { harness: 'claude-code', model: 'deepseek-flash', benchmark: 'task-1' },
        }),
        makeTrial({
          id: 't2',
          axes: { harness: 'claude-code', model: 'deepseek-flash', benchmark: 'task-2' },
        }),
      ];
      expect(pickSmartPrimaryAxes(trials, ['benchmark'], 'benchmark')).toEqual([
        'benchmark',
      ]);
      expect(pickSmartPrimaryAxes(trials, [], 'model')).toEqual(['model']);
    });
  });
});
