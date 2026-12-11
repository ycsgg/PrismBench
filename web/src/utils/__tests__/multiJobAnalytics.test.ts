import { describe, expect, it } from 'vitest';
import type { Job, Trial } from '../../types/prism';
import {
  buildJobLabelMap,
  canonicalizePlusDelimitedAxis,
  mergeMultiJobTrials,
} from '../multiJobAnalytics';

function makeJob(overrides: Partial<Job> & { id: string }): Job {
  return {
    name: overrides.name ?? overrides.id,
    status: 'completed',
    mode: 'docker',
    manifest_digest: 'sha256:abc',
    total_trials: 2,
    completed_trials: 2,
    passed_trials: 1,
    failed_trials: 1,
    total_cost_usd: 0.1,
    total_input_tokens: 1000,
    total_output_tokens: 500,
    created_at: '2026-01-01T00:00:00Z',
    ...overrides,
  };
}

function makeTrial(overrides: Partial<Trial> & { id: string; job_id: string }): Trial {
  return {
    group_key: overrides.group_key ?? 'g1',
    repeat_index: overrides.repeat_index ?? 1,
    status: overrides.status ?? 'completed',
    axes: overrides.axes ?? {
      harness: 'claude-code',
      benchmark: 'task-1',
      model: 'claude-sonnet',
    },
    reward: overrides.reward !== undefined ? overrides.reward : { passed: true, score: 1 },
    turns: 8,
    input_tokens: 1000,
    output_tokens: 500,
    cached_tokens: 100,
    cost_usd: 0.05,
    duration_ms: 15_000,
    tool_calls: 4,
    net_requests: 0,
    ...overrides,
  };
}

describe('buildJobLabelMap', () => {
  it('returns job.name or falls back to job.id when name is empty', () => {
    const jobs = [
      makeJob({ id: 'job_1', name: 'Claude Baseline' }),
      makeJob({ id: 'job_2', name: '' }),
      makeJob({ id: 'job_3', name: '   ' }),
    ];
    expect(buildJobLabelMap(jobs, ['job_1', 'job_2', 'job_3', 'job_missing'])).toEqual({
      job_1: 'Claude Baseline',
      job_2: 'job_2',
      job_3: 'job_3',
      job_missing: 'job_missing',
    });
  });

  it('disambiguates duplicate job names among selected jobs with (job.id)', () => {
    const jobs = [
      makeJob({ id: 'job_a', name: 'SWE Sweep' }),
      makeJob({ id: 'job_b', name: 'SWE Sweep' }),
      makeJob({ id: 'job_c', name: 'Unique Run' }),
      makeJob({ id: 'job_d', name: 'Unique Run' }), // NOT selected -> should NOT disambiguate job_c
    ];

    expect(buildJobLabelMap(jobs, ['job_a', 'job_b', 'job_c'])).toEqual({
      job_a: 'SWE Sweep (job_a)',
      job_b: 'SWE Sweep (job_b)',
      job_c: 'Unique Run',
    });
  });
});

describe('mergeMultiJobTrials', () => {
  const job1 = makeJob({ id: 'job_1', name: 'Main Harnesses' });
  const job2 = makeJob({ id: 'job_2', name: 'Sol Goodman Run' });

  it('supports union vs intersection benchmark alignment cleanly', () => {
    const t1 = makeTrial({
      id: 't1',
      job_id: 'job_1',
      axes: { harness: 'claude-code', model: 'sonnet', benchmark: 'task-a' },
    });
    const t2 = makeTrial({
      id: 't2',
      job_id: 'job_1',
      axes: { harness: 'claude-code', model: 'sonnet', benchmark: 'task-b' },
    });
    const t3 = makeTrial({
      id: 't3',
      job_id: 'job_2',
      axes: { harness: 'opencode', model: 'sonnet', benchmark: 'task-b' },
    });
    const t4 = makeTrial({
      id: 't4',
      job_id: 'job_2',
      axes: { harness: 'opencode', model: 'sonnet', benchmark: 'task-c' },
    });

    const trialsByJobId = {
      job_1: [t1, t2],
      job_2: [t3, t4],
    };

    const unionRes = mergeMultiJobTrials([job1, job2], ['job_1', 'job_2'], trialsByJobId, 'union');
    expect(unionRes.unionBenchmarks).toEqual(['task-a', 'task-b', 'task-c']);
    expect(unionRes.commonBenchmarks).toEqual(['task-b']);
    expect(unionRes.totalBeforeAlign).toBe(4);
    expect(unionRes.trials.map((t) => t.id)).toEqual(['t1', 't2', 't3', 't4']);
    expect(unionRes.trials[0].axes.job).toBe('Main Harnesses');
    expect(unionRes.trials[2].axes.job).toBe('Sol Goodman Run');
    expect(unionRes.hasOverlappingTreatments).toBe(false);

    const interRes = mergeMultiJobTrials(
      [job1, job2],
      ['job_1', 'job_2'],
      trialsByJobId,
      'intersection'
    );
    expect(interRes.unionBenchmarks).toEqual(['task-a', 'task-b', 'task-c']);
    expect(interRes.commonBenchmarks).toEqual(['task-b']);
    expect(interRes.totalBeforeAlign).toBe(4);
    expect(interRes.trials.map((t) => t.id)).toEqual(['t2', 't3']);
    expect(interRes.hasOverlappingTreatments).toBe(false);
  });

  it('returns empty trials in intersection mode when selected jobs have disjoint benchmarks', () => {
    const trialsByJobId = {
      job_1: [
        makeTrial({
          id: 't1',
          job_id: 'job_1',
          axes: { harness: 'claude-code', benchmark: 'task-a' },
        }),
      ],
      job_2: [
        makeTrial({
          id: 't2',
          job_id: 'job_2',
          axes: { harness: 'codex-cli', benchmark: 'task-b' },
        }),
      ],
    };

    const res = mergeMultiJobTrials(
      [job1, job2],
      ['job_1', 'job_2'],
      trialsByJobId,
      'intersection'
    );
    expect(res.unionBenchmarks).toEqual(['task-a', 'task-b']);
    expect(res.commonBenchmarks).toEqual([]);
    expect(res.totalBeforeAlign).toBe(2);
    expect(res.trials).toEqual([]);
  });

  it('detects overlapping treatments across different jobs vs disjoint harnesses', () => {
    const disjointByJobId = {
      job_1: [
        makeTrial({
          id: 't1',
          job_id: 'job_1',
          axes: { harness: 'claude-code', model: 'sonnet', benchmark: 'task-1' },
        }),
        makeTrial({
          id: 't2',
          job_id: 'job_1',
          axes: { harness: 'codex-cli', model: 'sonnet', benchmark: 'task-1' },
        }),
      ],
      job_2: [
        makeTrial({
          id: 't3',
          job_id: 'job_2',
          axes: { harness: 'opencode', model: 'sonnet', benchmark: 'task-1' },
        }),
      ],
    };
    const disjointRes = mergeMultiJobTrials(
      [job1, job2],
      ['job_1', 'job_2'],
      disjointByJobId,
      'union'
    );
    expect(disjointRes.hasOverlappingTreatments).toBe(false);

    const overlappingByJobId = {
      job_1: [
        makeTrial({
          id: 't1',
          job_id: 'job_1',
          axes: { harness: 'claude-code', model: 'sonnet', benchmark: 'task-1' },
        }),
      ],
      job_2: [
        makeTrial({
          id: 't2',
          job_id: 'job_2',
          axes: { harness: 'claude-code', model: 'sonnet', benchmark: 'task-2' },
        }),
      ],
    };
    const overlapRes = mergeMultiJobTrials(
      [job1, job2],
      ['job_1', 'job_2'],
      overlappingByJobId,
      'union'
    );
    expect(overlapRes.hasOverlappingTreatments).toBe(true);
  });

  it('handles empty / unloaded jobs gracefully without wiping out commonBenchmarks', () => {
    const job3 = makeJob({ id: 'job_3', name: 'Still Loading' });
    const trialsByJobId = {
      job_1: [
        makeTrial({
          id: 't1',
          job_id: 'job_1',
          axes: { harness: 'claude-code', benchmark: 'task-a' },
        }),
        makeTrial({
          id: 't2',
          job_id: 'job_1',
          axes: { harness: 'claude-code', benchmark: 'task-b' },
        }),
      ],
      job_2: [
        makeTrial({
          id: 't3',
          job_id: 'job_2',
          axes: { harness: 'codex-cli', benchmark: 'task-b' },
        }),
      ],
      // job_3 intentionally missing / empty
    };

    const res = mergeMultiJobTrials(
      [job1, job2, job3],
      ['job_1', 'job_2', 'job_3'],
      trialsByJobId,
      'intersection'
    );
    expect(res.unionBenchmarks).toEqual(['task-a', 'task-b']);
    expect(res.commonBenchmarks).toEqual(['task-b']);
    expect(res.trials.map((t) => t.id)).toEqual(['t2', 't3']);
  });

  it('does not mutate cached trial objects or their axes maps', () => {
    const origAxes1 = Object.freeze({
      harness: 'claude-code',
      benchmark: 'task-a',
      model: 'sonnet',
    });
    const origAxes2 = Object.freeze({
      harness: 'codex-cli',
      benchmark: 'task-a',
      model: 'sonnet',
    });
    const cached1 = Object.freeze(
      makeTrial({ id: 't1', job_id: 'job_1', axes: origAxes1 })
    );
    const cached2 = Object.freeze(
      makeTrial({ id: 't2', job_id: 'job_2', axes: origAxes2 })
    );

    const dupJobs = [
      makeJob({ id: 'job_1', name: 'Run' }),
      makeJob({ id: 'job_2', name: 'Run' }),
    ];

    const res = mergeMultiJobTrials(
      dupJobs,
      ['job_1', 'job_2'],
      { job_1: [cached1], job_2: [cached2] },
      'union'
    );

    expect(res.trials[0]).not.toBe(cached1);
    expect(res.trials[0].axes).not.toBe(origAxes1);
    expect(res.trials[0].axes.job).toBe('Run (job_1)');
    expect(res.trials[1].axes.job).toBe('Run (job_2)');
    expect('job' in origAxes1).toBe(false);
    expect('job' in origAxes2).toBe(false);
  });

  it('keeps single-job selection clean without injecting virtual job axis', () => {
    const cached = makeTrial({
      id: 't1',
      job_id: 'job_1',
      axes: { harness: 'claude-code', benchmark: 'task-a' },
    });

    const res = mergeMultiJobTrials([job1], ['job_1'], { job_1: [cached] }, 'intersection');
    expect(res.trials).toHaveLength(1);
    expect(res.trials[0]).not.toBe(cached);
    expect(res.trials[0].axes.job).toBeUndefined();
    expect(res.commonBenchmarks).toEqual(['task-a']);
    expect(res.hasOverlappingTreatments).toBe(false);
  });

  it('canonicalizes unordered toolset and mcp axis values across jobs regardless of click order', () => {
    expect(
      canonicalizePlusDelimitedAxis(
        'chromium-misc+reverse+crypto-libs+pwntools+sage+web-pentest'
      )
    ).toBe('chromium-misc+crypto-libs+pwntools+reverse+sage+web-pentest');
    expect(canonicalizePlusDelimitedAxis(' b + a + b + ')).toBe('a+b');

    const raw1 = Object.freeze({
      harness: 'claude-code',
      model: 'deepseek-flash',
      benchmark: 'task-1',
      toolset: 'chromium-misc+reverse+crypto-libs+pwntools+sage+web-pentest',
      mcp: 'zeta+alpha',
      prompt: 'second+first', // ordered axis must NOT be reordered
    });
    const raw2 = Object.freeze({
      harness: 'claude-code',
      model: 'deepseek-flash',
      benchmark: 'task-1',
      toolset: 'chromium-misc+crypto-libs+reverse+pwntools+sage+web-pentest',
      mcp: 'alpha+zeta+alpha',
      prompt: 'second+first',
    });

    const t1 = Object.freeze(makeTrial({ id: 't1', job_id: 'job_1cccff8e', axes: raw1 }));
    const t2 = Object.freeze(makeTrial({ id: 't2', job_id: 'job_215eb13d', axes: raw2 }));

    const j1 = makeJob({ id: 'job_1cccff8e', name: 'Job A' });
    const j2 = makeJob({ id: 'job_215eb13d', name: 'Job B' });

    const res = mergeMultiJobTrials(
      [j1, j2],
      ['job_1cccff8e', 'job_215eb13d'],
      { job_1cccff8e: [t1], job_215eb13d: [t2] },
      'union'
    );

    const expectedToolset =
      'chromium-misc+crypto-libs+pwntools+reverse+sage+web-pentest';
    expect(res.trials[0].axes.toolset).toBe(expectedToolset);
    expect(res.trials[1].axes.toolset).toBe(expectedToolset);
    expect(res.trials[0].axes.mcp).toBe('alpha+zeta');
    expect(res.trials[1].axes.mcp).toBe('alpha+zeta');
    // Prompt order preserved
    expect(res.trials[0].axes.prompt).toBe('second+first');
    // Recognized as identical treatment across both jobs (toolset & mcp are constant)
    expect(res.hasOverlappingTreatments).toBe(true);
    // Originals untouched
    expect(raw1.toolset).toBe(
      'chromium-misc+reverse+crypto-libs+pwntools+sage+web-pentest'
    );
  });
});
