import { describe, expect, it } from 'vitest';
import type { AblationReport, Trial } from '../../../types/prism';
import { getTrialPrimaryMetricChip } from '../../../utils/trialFormat';
import { extractPrimaryMetricAggValue } from '../AblationTable';
import {
  buildChartDataset,
  buildPieDataset,
  computeBucketStats,
  computeNiceTicks,
  discoverDynamicMetrics,
  formatCompactTokens,
  formatMetricValue,
  getAvailableChartAxes,
  OUTCOME_STATUS_AXIS,
  pickDefaultChartConfig,
  sortCategoryKeys,
} from '../analysisChartData';

function makeTrial(overrides: Partial<Trial> = {}): Trial {
  return {
    id: overrides.id ?? 'trial-1',
    job_id: 'job-1',
    group_key: overrides.group_key ?? 'g1',
    repeat_index: overrides.repeat_index ?? 1,
    status: overrides.status ?? 'completed',
    axes: overrides.axes ?? {
      harness: 'claude-code',
      benchmark: 'task-a',
      model: 'claude-sonnet',
    },
    reward: overrides.reward !== undefined ? overrides.reward : { passed: true, score: 1 },
    turns: overrides.turns ?? 10,
    input_tokens: overrides.input_tokens ?? 1000,
    output_tokens: overrides.output_tokens ?? 500,
    cached_tokens: overrides.cached_tokens ?? 0,
    cost_native: overrides.cost_native,
    currency: overrides.currency ?? 'USD',
    cost_usd: overrides.cost_usd ?? 0.25,
    duration_ms: overrides.duration_ms ?? 120_000, // 2 min
    tool_calls: overrides.tool_calls ?? 5,
    net_requests: overrides.net_requests ?? 0,
  };
}

describe('analysisChartData', () => {
  describe('computeBucketStats across all 10 metrics', () => {
    const sampleTrials: Trial[] = [
      makeTrial({
        id: 't1',
        status: 'completed',
        reward: { passed: true, score: 1.0 },
        turns: 8,
        duration_ms: 60_000, // 1 min
        cost_native: 0.4,
        cost_usd: 0.4,
        input_tokens: 2000,
        output_tokens: 1000,
      }),
      makeTrial({
        id: 't2',
        status: 'completed',
        reward: { passed: true, score: 0.8 },
        turns: 12,
        duration_ms: 180_000, // 3 min
        cost_native: 0.6,
        cost_usd: 0.6,
        input_tokens: 3000,
        output_tokens: 2000,
      }),
      makeTrial({
        id: 't3',
        status: 'completed',
        reward: { passed: false, score: 0.2 },
        turns: 20,
        duration_ms: 120_000, // 2 min
        cost_native: 1.0,
        cost_usd: 1.0,
        input_tokens: 4000,
        output_tokens: 1000,
      }),
      // Error trial: MUST be excluded from pass_rate denominator (validCount = 3, not 4)
      makeTrial({
        id: 't4',
        status: 'failed',
        reward: null,
        turns: 0,
        duration_ms: 0,
        cost_native: 0.0,
        cost_usd: 0.0,
        input_tokens: 0,
        output_tokens: 0,
      }),
      // Pending evaluation trial: MUST also be excluded from pass_rate & avg_score denominator
      makeTrial({
        id: 't5',
        status: 'completed',
        reward: { passed: false, score: 0, status: 'pending_evaluation' },
        turns: 10,
        duration_ms: 240_000, // 4 min
        cost_native: 0.5,
        cost_usd: 0.5,
        input_tokens: 1500,
        output_tokens: 500,
      }),
    ];

    it('computes pass_rate excluding error and pending_evaluation trials', () => {
      const stats = computeBucketStats(sampleTrials, 'pass_rate');
      expect(stats.passedCount).toBe(2);
      expect(stats.validCount).toBe(3); // t1, t2, t3 only
      expect(stats.errorCount).toBe(1); // t4
      expect(stats.trialCount).toBe(5);
      expect(stats.value).toBeCloseTo((2 / 3) * 100, 6);
    });

    it('computes avg_score over graded trials only', () => {
      const stats = computeBucketStats(sampleTrials, 'avg_score');
      expect(stats.scoredCount).toBe(3);
      expect(stats.value).toBeCloseTo((1.0 + 0.8 + 0.2) / 3, 6);
    });

    it('computes passed_count and trial_count', () => {
      expect(computeBucketStats(sampleTrials, 'passed_count').value).toBe(2);
      expect(computeBucketStats(sampleTrials, 'trial_count').value).toBe(5);
    });

    it('computes avg_turns and avg_duration_min', () => {
      // turns: (8 + 12 + 20 + 0 + 10) / 5 = 10
      expect(computeBucketStats(sampleTrials, 'avg_turns').value).toBeCloseTo(10, 6);
      // duration: (1 + 3 + 2 + 0 + 4) / 5 = 2.0 min
      expect(computeBucketStats(sampleTrials, 'avg_duration_min').value).toBeCloseTo(2.0, 6);
    });

    it('computes total_cost and avg_cost using cost_native fallback to cost_usd', () => {
      // cost: 0.4 + 0.6 + 1.0 + 0.0 + 0.5 = 2.5
      expect(computeBucketStats(sampleTrials, 'total_cost').value).toBeCloseTo(2.5, 6);
      expect(computeBucketStats(sampleTrials, 'avg_cost').value).toBeCloseTo(0.5, 6);
    });

    it('computes total_tokens and avg_tokens (input + output)', () => {
      // tokens: 3000 + 5000 + 5000 + 0 + 2000 = 15000
      expect(computeBucketStats(sampleTrials, 'total_tokens').value).toBe(15_000);
      expect(computeBucketStats(sampleTrials, 'avg_tokens').value).toBe(3_000);
    });

    it('returns safe zero stats for empty bucket', () => {
      const empty = computeBucketStats([], 'pass_rate');
      expect(empty.hasData).toBe(false);
      expect(empty.value).toBe(0);
      expect(empty.trialCount).toBe(0);
    });
  });

  describe('numeric-aware X-axis sorting', () => {
    it('sorts numeric harness_param values ascending numerically instead of lexicographically', () => {
      const trials: Trial[] = [
        makeTrial({
          id: 'w256',
          axes: {
            harness: 'claude-code',
            'harness_param.auto_compact_window': '256000',
            benchmark: 'task-1',
          },
          reward: { passed: true, score: 1 },
        }),
        makeTrial({
          id: 'w32',
          axes: {
            harness: 'claude-code',
            'harness_param.auto_compact_window': '32000',
            benchmark: 'task-1',
          },
          reward: { passed: false, score: 0 },
        }),
        makeTrial({
          id: 'w0',
          axes: {
            harness: 'claude-code',
            'harness_param.auto_compact_window': '0',
            benchmark: 'task-1',
          },
          reward: { passed: false, score: 0 },
        }),
        makeTrial({
          id: 'w200',
          axes: {
            harness: 'claude-code',
            'harness_param.auto_compact_window': '200000',
            benchmark: 'task-1',
          },
          reward: { passed: true, score: 1 },
        }),
      ];

      const ds = buildChartDataset({
        trials,
        xAxis: 'harness_param.auto_compact_window',
        seriesAxis: 'none',
        metric: 'pass_rate',
      });

      expect(ds.isNumericX).toBe(true);
      expect(ds.categories.map((c) => c.key)).toEqual(['0', '32000', '200000', '256000']);
      expect(ds.series[0].points.map((p) => p.value)).toEqual([0, 0, 100, 100]);
    });

    it('preserves first-seen natural order for non-numeric categories', () => {
      const { sorted, isNumeric } = sortCategoryKeys(
        ['zebra-task', 'alpha-task', 'mid-task'],
        'benchmark'
      );
      expect(isNumeric).toBe(false);
      expect(sorted).toEqual(['zebra-task', 'alpha-task', 'mid-task']);
    });
  });

  describe('multi-series grouping (benchmark × harness)', () => {
    const trials: Trial[] = [
      makeTrial({
        id: 't1',
        axes: { benchmark: 'actf2026-crypto-ohmycaptcha', harness: 'claude' },
        reward: { passed: true, score: 1 },
        turns: 10,
      }),
      makeTrial({
        id: 't2',
        axes: { benchmark: 'actf2026-crypto-ohmycaptcha', harness: 'codex' },
        reward: { passed: false, score: 0 },
        turns: 25,
      }),
      makeTrial({
        id: 't3',
        axes: { benchmark: 'actf2026-pwn-heap', harness: 'claude' },
        reward: { passed: true, score: 1 },
        turns: 14,
      }),
      // Intentionally omit (actf2026-pwn-heap, codex) to test missing data point handling
    ];

    it('groups points accurately by X category and Series with missing cell detection', () => {
      const ds = buildChartDataset({
        trials,
        xAxis: 'benchmark',
        seriesAxis: 'harness',
        metric: 'avg_turns',
      });

      expect(ds.categories.map((c) => c.key)).toEqual([
        'actf2026-crypto-ohmycaptcha',
        'actf2026-pwn-heap',
      ]);
      expect(ds.series.map((s) => s.key)).toEqual(['claude', 'codex']);

      const claudeSeries = ds.series[0];
      const codexSeries = ds.series[1];

      expect(claudeSeries.points.map((p) => p.value)).toEqual([10, 14]);
      expect(claudeSeries.points.every((p) => p.hasData)).toBe(true);

      expect(codexSeries.points[0].hasData).toBe(true);
      expect(codexSeries.points[0].value).toBe(25);
      expect(codexSeries.points[1].hasData).toBe(false);
      expect(codexSeries.points[1].trialCount).toBe(0);
    });

    it('picks sensible multi-series default when >= 2 varying axes exist', () => {
      const def = pickDefaultChartConfig(trials, 'bar');
      expect(def.xAxis).toBe('harness');
      expect(def.seriesAxis).toBe('benchmark');
      expect(def.metric).toBe('pass_rate');
    });
  });

  describe('Pie chart outcome_status distribution', () => {
    const trials: Trial[] = [
      makeTrial({ id: 'p1', status: 'completed', reward: { passed: true, score: 1 } }),
      makeTrial({ id: 'p2', status: 'completed', reward: { passed: true, score: 1 } }),
      makeTrial({ id: 'f1', status: 'completed', reward: { passed: false, score: 0 } }),
      makeTrial({ id: 'e1', status: 'failed', reward: null }),
      makeTrial({
        id: 'pe1',
        status: 'completed',
        reward: { passed: false, score: 0, status: 'pending_evaluation' },
      }),
      makeTrial({ id: 'c1', status: 'cancelled', reward: null }),
    ];

    it('exposes outcome_status axis only for pie chart', () => {
      expect(getAvailableChartAxes(trials, 'pie')).toContain(OUTCOME_STATUS_AXIS);
      expect(getAvailableChartAxes(trials, 'bar')).not.toContain(OUTCOME_STATUS_AXIS);
      expect(getAvailableChartAxes(trials, 'line')).not.toContain(OUTCOME_STATUS_AXIS);
    });

    it('aggregates canonical outcome_status slices with accurate shares', () => {
      const pie = buildPieDataset({
        trials,
        categoryAxis: OUTCOME_STATUS_AXIS,
        metric: 'trial_count',
        statusLabels: {
          passed: 'Passed',
          failed: 'Failed',
          error: 'Error',
          pending_evaluation: 'Pending Eval',
          cancelled: 'Cancelled',
        },
      });

      expect(pie.isAdditiveMetric).toBe(true);
      expect(pie.totalValue).toBe(6);
      expect(pie.slices.map((s) => s.key)).toEqual([
        'passed',
        'failed',
        'error',
        'pending_evaluation',
        'cancelled',
      ]);
      expect(pie.slices.map((s) => s.label)).toEqual([
        'Passed',
        'Failed',
        'Error',
        'Pending Eval',
        'Cancelled',
      ]);
      expect(pie.slices.map((s) => s.value)).toEqual([2, 1, 1, 1, 1]);
      expect(pie.slices[0].share).toBeCloseTo(2 / 6, 6);
      const totalShare = pie.slices.reduce((acc, s) => acc + s.share, 0);
      expect(totalShare).toBeCloseTo(1, 6);
    });

    it('defaults pie chart to outcome_status when no axes vary', () => {
      const def = pickDefaultChartConfig(trials, 'pie');
      expect(def.xAxis).toBe(OUTCOME_STATUS_AXIS);
      expect(def.metric).toBe('trial_count');
    });

    it('flags non-additive metrics on pie chart and computes relative shares', () => {
      const rateTrials: Trial[] = [
        makeTrial({ id: 'a1', axes: { harness: 'A' }, reward: { passed: true, score: 1 } }),
        makeTrial({ id: 'b1', axes: { harness: 'B' }, reward: { passed: true, score: 1 } }),
        makeTrial({ id: 'b2', axes: { harness: 'B' }, reward: { passed: false, score: 0 } }),
      ];
      const pie = buildPieDataset({
        trials: rateTrials,
        categoryAxis: 'harness',
        metric: 'pass_rate',
      });
      expect(pie.isAdditiveMetric).toBe(false);
      // A = 100%, B = 50% -> shares 2/3 and 1/3, average = 75%
      expect(pie.slices[0].share).toBeCloseTo(100 / 150, 6);
      expect(pie.slices[1].share).toBeCloseTo(50 / 150, 6);
      expect(pie.averageValue).toBeCloseTo(75, 6);
    });
  });

  describe('formatting and tick helpers', () => {
    it('formats tokens compactly with k and M suffixes', () => {
      expect(formatCompactTokens(850)).toBe('850');
      expect(formatCompactTokens(12_400)).toBe('12.4k');
      expect(formatCompactTokens(250_000)).toBe('250k');
      expect(formatCompactTokens(1_450_000)).toBe('1.45M');
    });

    it('formats native currency costs properly', () => {
      expect(formatMetricValue('total_cost', 1.2345, 'CNY')).toBe('¥1.2345');
      expect(formatMetricValue('avg_cost', 0.5, 'USD', { compact: true })).toBe('$0.50');
    });

    it('produces clean 0..100 ticks for pass_rate and integer ticks for counts', () => {
      expect(computeNiceTicks(63, 'pass_rate')).toEqual({
        domainMax: 100,
        ticks: [0, 25, 50, 75, 100],
      });
      const countTicks = computeNiceTicks(7, 'trial_count');
      expect(countTicks.domainMax).toBeGreaterThanOrEqual(7);
      expect(countTicks.ticks.every((t) => Number.isInteger(t))).toBe(true);
    });
  });

  describe('multi-job virtual job axis support', () => {
    const multiJobTrials: Trial[] = [
      makeTrial({
        id: 'mj1',
        job_id: 'job_1',
        axes: { harness: 'claude-code', benchmark: 'task-1', job: 'Exp A' },
        reward: { passed: true, score: 1 },
      }),
      makeTrial({
        id: 'mj2',
        job_id: 'job_2',
        axes: { harness: 'claude-code', benchmark: 'task-1', job: 'Exp B' },
        reward: { passed: false, score: 0 },
      }),
      makeTrial({
        id: 'mj3',
        job_id: 'job_2',
        axes: { harness: 'claude-code', benchmark: 'task-2', job: 'Exp B' },
        reward: { passed: true, score: 1 },
      }),
    ];

    it('exposes job axis and supports grouping by job on X-axis, Series, and Pie', () => {
      expect(getAvailableChartAxes(multiJobTrials, 'bar')).toContain('job');

      const byJobX = buildChartDataset({
        trials: multiJobTrials,
        xAxis: 'job',
        seriesAxis: 'none',
        metric: 'pass_rate',
      });
      expect(byJobX.categories.map((c) => c.key)).toEqual(['Exp A', 'Exp B']);
      expect(byJobX.series[0].points.map((p) => p.value)).toEqual([100, 50]);

      const byJobSeries = buildChartDataset({
        trials: multiJobTrials,
        xAxis: 'benchmark',
        seriesAxis: 'job',
        metric: 'trial_count',
      });
      expect(byJobSeries.series.map((s) => s.key)).toEqual(['Exp A', 'Exp B']);
      expect(byJobSeries.series[0].points.map((p) => p.value)).toEqual([1, 0]);
      expect(byJobSeries.series[1].points.map((p) => p.value)).toEqual([1, 1]);

      const byJobPie = buildPieDataset({
        trials: multiJobTrials,
        categoryAxis: 'job',
        metric: 'trial_count',
      });
      expect(byJobPie.slices.map((s) => ({ key: s.key, value: s.value }))).toEqual([
        { key: 'Exp A', value: 1 },
        { key: 'Exp B', value: 2 },
      ]);
    });
  });

  describe('composable multi-axis chart grouping (harness × model across 3 experiments)', () => {
    const threeJobTrials: Trial[] = [
      // Exp 1: claude-code & codex-cli on deepseek-flash
      makeTrial({
        id: 'e1-claude-t1',
        job_id: 'job-1',
        axes: {
          harness: 'claude-code',
          model: 'deepseek-flash',
          benchmark: 'task-1',
          toolset: 'chromium-misc+crypto-libs+pwntools+reverse+sage+web-pentest',
          job: 'Exp 1',
        },
        reward: { passed: true, score: 1 },
      }),
      makeTrial({
        id: 'e1-claude-t2',
        job_id: 'job-1',
        axes: {
          harness: 'claude-code',
          model: 'deepseek-flash',
          benchmark: 'task-2',
          toolset: 'chromium-misc+crypto-libs+pwntools+reverse+sage+web-pentest',
          job: 'Exp 1',
        },
        reward: { passed: false, score: 0 },
      }),
      makeTrial({
        id: 'e1-codex-t1',
        job_id: 'job-1',
        axes: {
          harness: 'codex-cli',
          model: 'deepseek-flash',
          benchmark: 'task-1',
          toolset: 'chromium-misc+crypto-libs+pwntools+reverse+sage+web-pentest',
          job: 'Exp 1',
        },
        reward: { passed: true, score: 1 },
      }),
      // Exp 2: opencode on deepseek-flash
      makeTrial({
        id: 'e2-oc-t1',
        job_id: 'job-2',
        axes: {
          harness: 'opencode',
          model: 'deepseek-flash',
          benchmark: 'task-1',
          toolset: 'minimal',
          job: 'Exp 2',
        },
        reward: { passed: false, score: 0 },
      }),
      // Exp 3: opencode on deepseek-flash-cyber
      makeTrial({
        id: 'e3-oc-cyber-t1',
        job_id: 'job-3',
        axes: {
          harness: 'opencode',
          model: 'deepseek-flash-cyber',
          benchmark: 'task-1',
          toolset: 'minimal',
          job: 'Exp 3',
        },
        reward: { passed: true, score: 1 },
      }),
      makeTrial({
        id: 'e3-oc-cyber-t2',
        job_id: 'job-3',
        axes: {
          harness: 'opencode',
          model: 'deepseek-flash-cyber',
          benchmark: 'task-2',
          toolset: 'minimal',
          job: 'Exp 3',
        },
        reward: { passed: true, score: 1 },
      }),
    ];

    it('defaults Bar and Pie charts to ["harness", "model"] when both harness and model vary', () => {
      const barDef = pickDefaultChartConfig(threeJobTrials, 'bar');
      expect(barDef.xAxes).toEqual(['harness', 'model']);
      expect(barDef.seriesAxes).toEqual([]);
      expect(barDef.xAxis).toEqual(['harness', 'model']);
      expect(barDef.seriesAxis).toBe('none');
      expect(barDef.metric).toBe('pass_rate');

      const pieDef = pickDefaultChartConfig(threeJobTrials, 'pie');
      expect(pieDef.xAxes).toEqual(['harness', 'model']);
      expect(pieDef.metric).toBe('trial_count');
    });

    it('supports composite ["harness", "model"] on X-axis without mixing models', () => {
      const ds = buildChartDataset({
        trials: threeJobTrials,
        xAxis: ['harness', 'model'],
        seriesAxis: 'none',
        metric: 'pass_rate',
      });

      expect(ds.categories.map((c) => c.label)).toEqual([
        'claude-code × deepseek-flash',
        'codex-cli × deepseek-flash',
        'opencode × deepseek-flash',
        'opencode × deepseek-flash-cyber',
      ]);
      // Pass rates: claude(1/2=50%), codex(1/1=100%), opencode/flash(0/1=0%), opencode/cyber(2/2=100%)
      expect(ds.series[0].points.map((p) => p.value)).toEqual([50, 100, 0, 100]);
    });

    it('supports composite ["harness", "model"] as Series grouped by benchmark X-axis', () => {
      const ds = buildChartDataset({
        trials: threeJobTrials,
        xAxis: 'benchmark',
        seriesAxis: ['harness', 'model'],
        metric: 'pass_rate',
      });

      expect(ds.categories.map((c) => c.label)).toEqual(['task-1', 'task-2']);
      expect(ds.series.map((s) => s.label)).toEqual([
        'claude-code × deepseek-flash',
        'codex-cli × deepseek-flash',
        'opencode × deepseek-flash',
        'opencode × deepseek-flash-cyber',
      ]);
      // claude-code × deepseek-flash: task-1=100%, task-2=0%
      expect(ds.series[0].points.map((p) => p.value)).toEqual([100, 0]);
      // opencode × deepseek-flash-cyber: task-1=100%, task-2=100%
      expect(ds.series[3].points.map((p) => p.value)).toEqual([100, 100]);
      // codex-cli × deepseek-flash missing task-2
      expect(ds.series[1].points[1].hasData).toBe(false);
    });

    it('supports composite ["harness", "model"] slices on Pie chart', () => {
      const pie = buildPieDataset({
        trials: threeJobTrials,
        categoryAxis: ['harness', 'model'],
        metric: 'trial_count',
      });

      expect(pie.slices.map((s) => ({ label: s.label, value: s.value }))).toEqual([
        { label: 'claude-code × deepseek-flash', value: 2 },
        { label: 'codex-cli × deepseek-flash', value: 1 },
        { label: 'opencode × deepseek-flash', value: 1 },
        { label: 'opencode × deepseek-flash-cyber', value: 2 },
      ]);
      expect(pie.totalValue).toBe(6);
    });

    it('compacts long multi-item toolset labels while retaining fullLabel for tooltips', () => {
      const ds = buildChartDataset({
        trials: threeJobTrials,
        xAxis: 'toolset',
        seriesAxis: 'none',
        metric: 'trial_count',
      });
      expect(ds.categories[0].label).toBe('chromium-misc +5');
      expect(ds.categories[0].fullLabel).toBe(
        'chromium-misc+crypto-libs+pwntools+reverse+sage+web-pentest'
      );
      expect(ds.categories[1].label).toBe('minimal');
    });
  });

  describe('universal evaluation model: dynamic metrics, backend report, negative pie values & primary chips', () => {
    const optTrials: Trial[] = [
      makeTrial({
        id: 'opt-1',
        axes: { model: 'model-a', benchmark: 'matmul' },
        reward: {
          passed: false,
          score: 76.7,
          status: 'evaluated',
          primary_metric: 'speedup',
          metrics: {
            correct: { kind: 'bool', bool: true, is_gate: true },
            speedup: { kind: 'number', number: 76.7, unit: 'x', direction: 'higher', baseline: 1 },
            delta_score: { kind: 'number', number: -2.5, unit: 'pts', direction: 'higher' },
          },
        },
      }),
      makeTrial({
        id: 'opt-2',
        axes: { model: 'model-b', benchmark: 'matmul' },
        reward: {
          passed: false,
          score: 12.4,
          status: 'evaluated',
          primary_metric: 'speedup',
          metrics: {
            correct: { kind: 'bool', bool: true, is_gate: true },
            speedup: { kind: 'number', number: 12.4, unit: 'x', direction: 'higher', baseline: 1 },
            delta_score: { kind: 'number', number: 5.0, unit: 'pts', direction: 'higher' },
          },
          milestones: [
            { id: 'm1', label: 'Flag 1', achieved: true, value: 200, max_value: 200, achieved_at_ms: 15000 },
            { id: 'm2', label: 'Flag 2', achieved: true, value: 400, max_value: 400, achieved_at_ms: 45000 },
            { id: 'm3', label: 'Flag 3', achieved: false, value: 0, max_value: 400 },
          ],
        },
      }),
    ];

    const backendReport: AblationReport = {
      job_id: 'job_opt',
      job_name: 'Optimization Run',
      status: 'completed',
      groups: [
        {
          group_key: 'model=model-a',
          axes: { model: 'model-a' },
          total_trials: 1,
          completed_trials: 1,
          passed_trials: 0,
          evaluated_trials: 1,
          binary_trials: 0,
          pass_rate: 0,
          avg_score: 76.7,
          avg_cost_native: 0.2,
          total_cost_native: 0.2,
          avg_input_tokens: 1000,
          avg_output_tokens: 500,
          avg_turns: 8,
          avg_duration_ms: 30000,
          avg_tool_calls: 4,
          avg_net_requests: 0,
          elo: 1540,
          win_rate: 0.75,
          arena_matches: 4,
          metric_aggs: {
            speedup: {
              name: 'speedup',
              kind: 'number',
              n: 1,
              valid_n: 1,
              unit: 'x',
              direction: 'higher',
              mean: 76.7,
              geomean: 76.7,
              gate_pass_rate: 1,
            },
          },
        },
        {
          group_key: 'model=model-b',
          axes: { model: 'model-b' },
          total_trials: 1,
          completed_trials: 1,
          passed_trials: 0,
          evaluated_trials: 1,
          binary_trials: 0,
          pass_rate: 0,
          avg_score: 12.4,
          avg_cost_native: 0.2,
          total_cost_native: 0.2,
          avg_input_tokens: 1000,
          avg_output_tokens: 500,
          avg_turns: 8,
          avg_duration_ms: 30000,
          avg_tool_calls: 4,
          avg_net_requests: 0,
          elo: 1460,
          win_rate: 0.25,
          arena_matches: 4,
          metric_aggs: {
            speedup: {
              name: 'speedup',
              kind: 'number',
              n: 1,
              valid_n: 1,
              unit: 'x',
              direction: 'higher',
              mean: 12.4,
              geomean: 12.4,
              gate_pass_rate: 1,
            },
          },
        },
      ],
      overall: {
        total_trials: 2,
        completed_trials: 2,
        passed_trials: 0,
        evaluated_trials: 2,
        binary_trials: 0,
        pass_rate: 0,
        total_cost_native: 0.4,
        total_tokens: 3000,
        avg_turns: 8,
      },
    };

    it('defaults non-binary evaluated jobs to primary dynamic metric instead of pass_rate', () => {
      const dyn = discoverDynamicMetrics(optTrials, backendReport);
      expect(dyn[0].id).toBe('metric:speedup');
      expect(dyn[0].unit).toBe('x');

      const cfg = pickDefaultChartConfig(optTrials, 'bar', backendReport);
      expect(cfg.metric).toBe('metric:speedup');
    });

    it('consumes backend AblationReport metric_aggs and arena_elo without client drift', () => {
      const speedDs = buildChartDataset({
        trials: optTrials,
        xAxis: 'model',
        seriesAxis: 'none',
        metric: 'metric:speedup',
        ablationReport: backendReport,
      });
      expect(speedDs.metricUnit).toBe('x');
      expect(speedDs.series[0].points.map((p) => p.value)).toEqual([76.7, 12.4]);
      expect(formatMetricValue('metric:speedup', 76.7, 'USD', { unit: 'x', compact: true })).toBe(
        '76.7x'
      );

      const eloDs = buildChartDataset({
        trials: optTrials,
        xAxis: 'model',
        seriesAxis: 'none',
        metric: 'arena_elo',
        ablationReport: backendReport,
      });
      expect(eloDs.series[0].points.map((p) => p.value)).toEqual([1540, 1460]);
    });

    it('preserves negative signed values in buildPieDataset instead of clamping to 0', () => {
      const pie = buildPieDataset({
        trials: optTrials,
        categoryAxis: 'model',
        metric: 'metric:delta_score',
      });
      expect(pie.hasNegativeValues).toBe(true);
      expect(pie.slices.map((s) => s.value)).toEqual([-2.5, 5]);
      // Shares use absolute magnitude so slice angles sum to 1 without silently dropping negatives
      expect(pie.slices[0].share).toBeCloseTo(2.5 / 7.5, 6);
      expect(pie.slices[1].share).toBeCloseTo(5.0 / 7.5, 6);
    });

    it('refuses to average incompatible_units in AblationTable metric extraction', () => {
      const res = extractPrimaryMetricAggValue({
        name: 'score',
        kind: 'number',
        n: 4,
        valid_n: 4,
        mean: 42,
        incompatible_units: true,
      });
      expect(res.value).toBeNull();
    });

    it('formats primary metric chips for speedup and milestones cleanly', () => {
      expect(getTrialPrimaryMetricChip(optTrials[0])?.text).toBe('76.7x');
      expect(getTrialPrimaryMetricChip(optTrials[1])?.text).toBe('2/3 · 12.4x');
    });
  });
});
