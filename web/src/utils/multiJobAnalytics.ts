import type { Job, Trial } from '../types/prism';

export type BenchmarkAlignMode = 'union' | 'intersection';

export interface MergeMultiJobTrialsResult {
  trials: Trial[];
  unionBenchmarks: string[];
  commonBenchmarks: string[];
  totalBeforeAlign: number;
  jobLabels: Record<string, string>;
  hasOverlappingTreatments: boolean;
}

/**
 * Builds human-readable experiment labels for the given selected job IDs.
 * Uses `job.name || job.id`, and disambiguates duplicate names among selected
 * jobs as `${name} (${job.id})`.
 */
export function buildJobLabelMap(
  jobs: Job[],
  selectedIds: string[]
): Record<string, string> {
  const uniqueIds = Array.from(new Set(selectedIds.filter(Boolean)));
  const jobsById = new Map<string, Job>();
  for (const j of jobs) {
    jobsById.set(j.id, j);
  }

  const baseNames = new Map<string, string>();
  const nameCounts = new Map<string, number>();

  for (const id of uniqueIds) {
    const job = jobsById.get(id);
    const trimmedName = (job?.name ?? '').trim();
    const base = trimmedName || id;
    baseNames.set(id, base);
    nameCounts.set(base, (nameCounts.get(base) ?? 0) + 1);
  }

  const result: Record<string, string> = {};
  for (const id of uniqueIds) {
    const base = baseNames.get(id) ?? id;
    result[id] = (nameCounts.get(base) ?? 0) > 1 ? `${base} (${id})` : base;
  }
  return result;
}

/**
 * Canonicalizes unordered `+`-delimited set axes (such as `toolset` and `mcp`)
 * by splitting on `+`, trimming non-empty items, deduplicating, sorting
 * lexicographically, and rejoining with `+`.
 */
export function canonicalizePlusDelimitedAxis(raw: string): string {
  if (!raw || !raw.includes('+')) return raw.trim();
  const uniqueSorted = Array.from(
    new Set(
      raw
        .split('+')
        .map((part) => part.trim())
        .filter((part) => part.length > 0)
    )
  ).sort((a, b) => a.localeCompare(b));
  return uniqueSorted.join('+');
}

const UNORDERED_SET_AXES = ['toolset', 'mcp'] as const;

/**
 * Computes a deterministic signature of all non-benchmark, non-job axes on a trial
 * so we can detect whether two different selected experiments share the exact same
 * treatment configuration (e.g. same model + harness).
 */
function treatmentSignature(tr: Trial): string {
  const entries = Object.entries(tr.axes ?? {})
    .filter(([k, v]) => k !== 'benchmark' && k !== 'job' && v !== undefined && v !== '')
    .sort(([a], [b]) => a.localeCompare(b));
  return JSON.stringify(entries);
}

/**
 * Merges trials from one or more selected jobs without mutating the cached trials.
 *
 * - In multi-job mode (`selectedIds.length > 1`), clones each trial with a virtual
 *   `axes.job` set to the disambiguated experiment label.
 * - Computes `unionBenchmarks` and `commonBenchmarks` (benchmarks present in EVERY
 *   selected job that has at least 1 trial with a non-empty `benchmark` axis).
 * - Filters trials to `commonBenchmarks` when `align === 'intersection'` and
 *   `selectedIds.length > 1` (provided at least one benchmark exists).
 * - Computes `hasOverlappingTreatments`: true when two distinct selected jobs share
 *   the same non-`benchmark`, non-`job` treatment signature.
 */
export function mergeMultiJobTrials(
  jobs: Job[],
  selectedIds: string[],
  trialsByJobId: Record<string, Trial[]>,
  align: BenchmarkAlignMode
): MergeMultiJobTrialsResult {
  const uniqueIds = Array.from(new Set(selectedIds.filter(Boolean)));
  const jobLabels = buildJobLabelMap(jobs, uniqueIds);
  const isMultiJob = uniqueIds.length > 1;

  const unionBenchmarks: string[] = [];
  const unionBenchSet = new Set<string>();
  const benchSetsPerPopulatedJob: Set<string>[] = [];

  const clonedAll: Trial[] = [];

  for (const jobId of uniqueIds) {
    const rawList = trialsByJobId[jobId] ?? [];
    const jobBenchSet = new Set<string>();

    for (const tr of rawList) {
      const bench = (tr.axes?.benchmark ?? '').trim();
      if (bench) {
        jobBenchSet.add(bench);
        if (!unionBenchSet.has(bench)) {
          unionBenchSet.add(bench);
          unionBenchmarks.push(bench);
        }
      }

      const clonedAxes: Record<string, string> = { ...(tr.axes ?? {}) };
      for (const setAxis of UNORDERED_SET_AXES) {
        if (typeof clonedAxes[setAxis] === 'string' && clonedAxes[setAxis]) {
          clonedAxes[setAxis] = canonicalizePlusDelimitedAxis(clonedAxes[setAxis]);
        }
      }
      if (isMultiJob) {
        const ownerId = tr.job_id || jobId;
        clonedAxes.job = jobLabels[ownerId] ?? jobLabels[jobId] ?? ownerId;
      }
      clonedAll.push({
        ...tr,
        axes: clonedAxes,
      });
    }

    if (jobBenchSet.size > 0) {
      benchSetsPerPopulatedJob.push(jobBenchSet);
    }
  }

  const commonBenchmarks =
    benchSetsPerPopulatedJob.length === 0
      ? []
      : unionBenchmarks.filter((bench) =>
          benchSetsPerPopulatedJob.every((set) => set.has(bench))
        );

  const totalBeforeAlign = clonedAll.length;

  let trials: Trial[];
  if (align === 'intersection' && isMultiJob && unionBenchmarks.length > 0) {
    const commonSet = new Set(commonBenchmarks);
    trials = clonedAll.filter((tr) => {
      const bench = (tr.axes?.benchmark ?? '').trim();
      return Boolean(bench && commonSet.has(bench));
    });
  } else {
    trials = clonedAll;
  }

  let hasOverlappingTreatments = false;
  if (isMultiJob) {
    const jobsBySignature = new Map<string, Set<string>>();
    for (const tr of trials) {
      const sig = treatmentSignature(tr);
      let ownerSet = jobsBySignature.get(sig);
      if (!ownerSet) {
        ownerSet = new Set<string>();
        jobsBySignature.set(sig, ownerSet);
      }
      ownerSet.add(tr.job_id);
      if (ownerSet.size > 1) {
        hasOverlappingTreatments = true;
        break;
      }
    }
  }

  return {
    trials,
    unionBenchmarks,
    commonBenchmarks,
    totalBeforeAlign,
    jobLabels,
    hasOverlappingTreatments,
  };
}
