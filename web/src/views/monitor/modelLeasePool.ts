import type { AssetEnvelope, Job, ModelLeaseStatus, Trial } from '../../types/prism';
import { asNumber, asRecord, asString } from '../../utils/apiClient';

function addStringValues(target: Set<string>, values: unknown): void {
  if (!Array.isArray(values)) return;
  for (const item of values) {
    if (typeof item === 'string' && item.trim()) {
      target.add(item.trim());
    }
  }
}

export function extractJobModelIds(job: Job | null | undefined, trials: Trial[] = []): string[] {
  const ids = new Set<string>();

  for (const tr of trials) {
    for (const [k, v] of Object.entries(tr.axes ?? {})) {
      if ((k === 'model' || k.startsWith('model:')) && typeof v === 'string' && v.trim()) {
        ids.add(v.trim());
      }
    }
  }

  const manifest = job?.manifest;
  if (manifest) {
    addStringValues(ids, manifest.matrix?.model);
    addStringValues(ids, manifest.sweep?.model);
    if (manifest.model_slots && typeof manifest.model_slots === 'object') {
      for (const slotModels of Object.values(manifest.model_slots)) {
        addStringValues(ids, slotModels);
      }
    }
    if (typeof manifest.default_judge_model === 'string' && manifest.default_judge_model.trim()) {
      ids.add(manifest.default_judge_model.trim());
    }
    if (manifest.eval_judges && typeof manifest.eval_judges === 'object') {
      for (const judgeModel of Object.values(manifest.eval_judges)) {
        if (typeof judgeModel === 'string' && judgeModel.trim()) {
          ids.add(judgeModel.trim());
        }
      }
    }
  }

  return Array.from(ids);
}

export interface BuildPinnedModelLeasesParams {
  liveLeases: ModelLeaseStatus[];
  rememberedLimits: Record<string, number>;
  jobs: Job[];
  currentJob: Job | null;
  trials: Trial[];
  modelAssets: AssetEnvelope[];
  anyJobRunning: boolean;
}

/**
 * Keeps active model concurrency lanes pinned in the Monitor header strip so
 * in-flight counts transition smoothly between `0 / N` and `k / N` without the
 * header bar appearing/disappearing and shifting layout.
 */
export function buildPinnedModelLeases({
  liveLeases,
  rememberedLimits,
  jobs,
  currentJob,
  trials,
  modelAssets,
  anyJobRunning,
}: BuildPinnedModelLeasesParams): ModelLeaseStatus[] {
  const byKey = new Map<string, ModelLeaseStatus>();

  if (anyJobRunning) {
    const assetById = new Map<string, AssetEnvelope>();
    for (const asset of modelAssets) {
      assetById.set(asset.id, asset);
    }

    const activeModelIds = new Set<string>();
    const activeJobs = jobs.filter(
      (j) => j.status === 'running' || j.status === 'pending' || j.status === 'paused'
    );
    for (const activeJob of activeJobs) {
      const jobTrials = currentJob && activeJob.id === currentJob.id ? trials : [];
      for (const id of extractJobModelIds(activeJob, jobTrials)) {
        activeModelIds.add(id);
      }
    }
    if (
      currentJob &&
      (currentJob.status === 'running' ||
        currentJob.status === 'pending' ||
        currentJob.status === 'paused')
    ) {
      for (const id of extractJobModelIds(currentJob, trials)) {
        activeModelIds.add(id);
      }
    }

    for (const modelId of activeModelIds) {
      const asset = assetById.get(modelId);
      if (!asset) continue;
      const spec = asRecord(asset.spec);
      const maxConcurrency = Math.trunc(asNumber(spec.max_concurrency, 0));
      if (maxConcurrency <= 0) continue;
      const laneKey = asString(spec.upstream_model) || asString(spec.model) || asset.id;
      if (!laneKey) continue;
      const existing = byKey.get(laneKey);
      if (!existing || maxConcurrency > existing.limit) {
        byKey.set(laneKey, {
          model_key: laneKey,
          busy: 0,
          limit: maxConcurrency,
          queued: 0,
        });
      }
    }

    for (const [modelKey, limit] of Object.entries(rememberedLimits)) {
      if (!modelKey) continue;
      if (!byKey.has(modelKey)) {
        byKey.set(modelKey, {
          model_key: modelKey,
          busy: 0,
          limit,
          queued: 0,
        });
      }
    }
  }

  for (const live of liveLeases) {
    if (!live.model_key) continue;
    const existing = byKey.get(live.model_key);
    if (existing) {
      byKey.set(live.model_key, {
        model_key: live.model_key,
        busy: live.busy,
        limit: live.limit > 0 ? live.limit : existing.limit,
        queued: live.queued,
      });
    } else if (anyJobRunning || live.busy > 0 || live.queued > 0) {
      byKey.set(live.model_key, { ...live });
    }
  }

  return Array.from(byKey.values()).sort((a, b) => a.model_key.localeCompare(b.model_key));
}
