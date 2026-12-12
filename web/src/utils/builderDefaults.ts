import type { AssetEnvelope, DockKind, ExperimentConfig } from '../types/prism';
import {
  getDefaultNetModulesConfig,
  getModelRoleMap,
  getNetProfileMode,
} from './apiClient';

export const EMPTY_CATALOG: Record<DockKind, AssetEnvelope[]> = {
  model: [],
  harness: [],
  prompt: [],
  context: [],
  toolset: [],
  mcp: [],
  net_profile: [],
  benchmark: [],
};

export function makeInitialBuilderConfig(
  catalog: Record<DockKind, AssetEnvelope[]>
): ExperimentConfig {
  const firstModel =
    catalog.model.find((m) => !getModelRoleMap(m))?.id ?? catalog.model[0]?.id;
  const firstHarness = catalog.harness[0]?.id;
  const firstNetAsset = catalog.net_profile[0];
  const firstNet = firstNetAsset?.id;
  const initialNetModules =
    firstNetAsset && getNetProfileMode(firstNetAsset) === 'filtered_egress'
      ? getDefaultNetModulesConfig(firstNetAsset)
      : undefined;
  const firstBench = catalog.benchmark[0]?.id;
  const firstToolset = catalog.toolset[0]?.id;

  return {
    version: '0.2',
    name: '',
    description: '',
    repeats: null,
    concurrency: null,
    budget: {
      max_turns: 0,
      max_tokens: 0,
      max_cost: 0,
      max_cost_usd: 0,
      wall_timeout_sec: 0,
      token_accounting: 'billable',
      budget_notices: false,
      budget_notice_pcts: [80, 90, 95],
    },
    job_budget: {
      total_max_tokens: 0,
      total_max_cost: 0,
    },
    resources: {
      memory_mb: 0,
      cpus: 0,
      pids_limit: 0,
    },
    model_mode: 'uniform',
    model_slots: firstModel ? { primary: [firstModel] } : {},
    net_modules: initialNetModules,
    sweep: {
      model: firstModel ? [firstModel] : [],
      harness: firstHarness ? [firstHarness] : [],
      net_profile: firstNet ? [firstNet] : [],
      benchmark: firstBench ? [firstBench] : [],
    },
    compose: {
      toolset: {
        mode: 'mount_ablate',
        mount: firstToolset ? [firstToolset] : [],
        ablate: [],
        variants: [{ id: 'v1', name: '方案 1', items: firstToolset ? [firstToolset] : [] }],
      },
      mcp: {
        mode: 'mount_ablate',
        mount: [],
        ablate: [],
        variants: [{ id: 'v1', name: '方案 1', items: [] }],
      },
      context: {
        mode: 'mount_ablate',
        mount: [],
        ablate: [],
        variants: [{ id: 'v1', name: '方案 1', items: [] }],
      },
      prompt: {
        mode: 'mount_ablate',
        mount: [],
        ablate: [],
        variants: [{ id: 'v1', name: '方案 1', items: [] }],
      },
    },
    exclude: [],
  };
}
