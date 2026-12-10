import yaml from 'js-yaml';
import {
  COMPOSABLE_DOCKS,
  isComposableDock,
  type AssetEnvelope,
  type ComposableDockConfig,
  type DockKind,
  type ExperimentConfig,
  type FormulaFactor,
  type HarnessModelSlot,
  type ManifestLock,
  type SlotFactorInfo,
} from '../types/prism';
import { DOCK_ORDER } from '../data/dockMeta';
import {
  asRecord,
  asString,
  getModelPricing,
  getModelSlotsFromHarness,
  getNetProfileMode,
} from './apiClient';

export function getDeclaredModelSlots(
  harnessIds: string[],
  catalog: Record<DockKind, AssetEnvelope[]>
): HarnessModelSlot[] {
  const seen = new Map<string, HarnessModelSlot>();
  for (const hid of harnessIds) {
    const asset = catalog.harness.find((a) => a.id === hid);
    if (!asset) continue;
    for (const s of getModelSlotsFromHarness(asset)) {
      if (!seen.has(s.slot)) seen.set(s.slot, s);
    }
  }
  const slots = Array.from(seen.values());
  slots.sort((a, b) => (a.slot === 'primary' ? -1 : b.slot === 'primary' ? 1 : 0));
  return slots;
}

export function isBySlotActive(
  config: ExperimentConfig,
  declaredSlots: HarnessModelSlot[]
): boolean {
  return config.model_mode === 'by_slot' && declaredSlots.length > 1;
}

export function inferExperimentCurrency(
  config: ExperimentConfig,
  catalog?: Record<DockKind, AssetEnvelope[]>
): string {
  if (!catalog) return 'USD';
  const modelIds =
    config.model_mode === 'by_slot'
      ? Object.values(config.model_slots ?? {}).flat()
      : config.sweep.model;
  for (const mid of modelIds) {
    const asset = catalog.model.find((a) => a.id === mid);
    const pricing = asset ? getModelPricing(asset) : null;
    if (pricing?.currency) return pricing.currency;
  }
  return 'USD';
}

export function serializeExperimentYaml(
  config: ExperimentConfig,
  catalog?: Record<DockKind, AssetEnvelope[]>
): string {
  const composeYaml: Record<string, unknown> = {};
  for (const kind of COMPOSABLE_DOCKS) {
    const cfg = config.compose[kind];
    if (cfg.mode === 'variants') {
      composeYaml[kind] = {
        variants: cfg.variants.map((v) => ({ name: v.name, items: v.items })),
      };
    } else if (cfg.mount.length > 0 || cfg.ablate.length > 0) {
      const block: Record<string, unknown> = {};
      if (cfg.mount.length > 0) block.mount = cfg.mount;
      if (cfg.ablate.length > 0) block.ablate = cfg.ablate;
      composeYaml[kind] = block;
    }
  }

  const declaredSlots = catalog ? getDeclaredModelSlots(config.sweep.harness, catalog) : [];
  const useBySlot = catalog
    ? isBySlotActive(config, declaredSlots)
    : config.model_mode === 'by_slot';

  const sweepBlock: Record<string, unknown> = {};
  if (!useBySlot && config.sweep.model.length > 0) sweepBlock.model = config.sweep.model;
  if (config.sweep.harness.length > 0) sweepBlock.harness = config.sweep.harness;
  if (config.sweep.net_profile.length > 0) sweepBlock.net_profile = config.sweep.net_profile;
  if (config.sweep.benchmark.length > 0) sweepBlock.benchmark = config.sweep.benchmark;

  const modelSlotsBlock: Record<string, string[]> = {};
  if (useBySlot) {
    const slotOrder =
      declaredSlots.length > 0
        ? declaredSlots.map((s) => s.slot)
        : Object.keys(config.model_slots ?? { primary: config.sweep.model });
    for (const slotName of slotOrder) {
      const list = config.model_slots?.[slotName] ?? [];
      if (slotName === 'primary' || list.length > 0) {
        modelSlotsBlock[slotName] = list;
      }
    }
  }

  const hasFilteredEgress = catalog
    ? config.sweep.net_profile.some((nid) => {
        const asset = catalog.net_profile.find((a) => a.id === nid);
        return asset ? getNetProfileMode(asset) === 'filtered_egress' : false;
      })
    : Boolean(config.net_modules);

  let netModulesOut: Record<string, unknown> | undefined;
  if (hasFilteredEgress && config.net_modules) {
    const nm = config.net_modules;
    const usesLLM =
      (nm.time_cutoff && nm.time_cutoff_engine === 'llm') ||
      (nm.content_guard && nm.content_guard_engine === 'llm');

    let reviewerPayload: Record<string, unknown> | undefined;
    if (usesLLM) {
      const reviewerId = nm.reviewer_llm?.model_asset_id || catalog?.model?.[0]?.id || '';
      const selectedModel = catalog?.model.find((m) => m.id === reviewerId);
      const mSpec = selectedModel ? asRecord(selectedModel.spec) : {};
      reviewerPayload = {
        model_asset_id: selectedModel?.id || reviewerId,
        model:
          asString(mSpec.upstream_model) ||
          asString(mSpec.model) ||
          nm.reviewer_llm?.model ||
          reviewerId,
        base_url: asString(mSpec.base_url) || nm.reviewer_llm?.base_url || '',
        api_key_env: asString(mSpec.api_key_env) || nm.reviewer_llm?.api_key_env || '',
        api_key: asString(mSpec.api_key) || nm.reviewer_llm?.api_key || '',
        reasoning_effort: nm.reviewer_disable_thinking === false ? '' : 'none',
      };
    }

    netModulesOut = {
      domain_url_filter: nm.domain_url_filter,
      time_cutoff: nm.time_cutoff,
      time_cutoff_engine: nm.time_cutoff_engine,
      content_guard: nm.content_guard,
      content_guard_engine: nm.content_guard_engine,
      snapshot_cache: nm.snapshot_cache,
      ...(reviewerPayload ? { reviewer_llm: reviewerPayload } : {}),
    };
  }

  const trialBudgetBlock: Record<string, unknown> = {
    max_turns: config.budget.max_turns,
    max_tokens: config.budget.max_tokens,
    max_cost: config.budget.max_cost,
    max_cost_usd: config.budget.max_cost,
    wall_timeout_sec: config.budget.wall_timeout_sec,
    token_accounting: config.budget.token_accounting || 'total',
  };

  const jobBudgetBlock: Record<string, unknown> = {};
  if ((config.job_budget?.total_max_tokens ?? 0) > 0) {
    jobBudgetBlock.total_max_tokens = config.job_budget.total_max_tokens;
  }
  if ((config.job_budget?.total_max_cost ?? 0) > 0) {
    jobBudgetBlock.total_max_cost = config.job_budget.total_max_cost;
  }

  const resourcesBlock: Record<string, unknown> = {};
  if ((config.resources?.memory_mb ?? 0) > 0) resourcesBlock.memory_mb = config.resources!.memory_mb;
  if ((config.resources?.cpus ?? 0) > 0) resourcesBlock.cpus = config.resources!.cpus;
  if ((config.resources?.pids_limit ?? 0) > 0) resourcesBlock.pids_limit = config.resources!.pids_limit;

  const preemptionBlock: Record<string, unknown> = {};
  if ((config.preemption?.time_slice_sec ?? 0) > 0) {
    preemptionBlock.time_slice_sec = config.preemption!.time_slice_sec;
  }
  if ((config.preemption?.max_paused_memory_mb ?? 0) > 0) {
    preemptionBlock.max_paused_memory_mb = config.preemption!.max_paused_memory_mb;
  }
  if ((config.preemption?.resume_grace_sec ?? 0) > 0) {
    preemptionBlock.resume_grace_sec = config.preemption!.resume_grace_sec;
  }
  if (config.preemption?.auto_retry_errors) {
    preemptionBlock.auto_retry_errors = true;
    if ((config.preemption.max_error_retries ?? 0) > 0) {
      preemptionBlock.max_error_retries = config.preemption.max_error_retries;
    }
  }

  const extraBlock: Record<string, unknown> = {};
  if (netModulesOut) extraBlock.net_modules = netModulesOut;

  const payload: Record<string, unknown> = {
    version: config.version,
    name: config.name,
    ...(config.description ? { description: config.description } : {}),
    repeats: config.repeats,
    concurrency: config.concurrency,
    budget: trialBudgetBlock,
    trial_budget: trialBudgetBlock,
    ...(Object.keys(jobBudgetBlock).length > 0 ? { job_budget: jobBudgetBlock } : {}),
    ...(Object.keys(resourcesBlock).length > 0 ? { resources: resourcesBlock } : {}),
    ...(Object.keys(preemptionBlock).length > 0 ? { preemption: preemptionBlock } : {}),
    ...(useBySlot ? { model_slots: modelSlotsBlock } : {}),
    sweep: sweepBlock,
    ...(Object.keys(composeYaml).length > 0 ? { compose: composeYaml } : {}),
    ...(config.exclude.length > 0 ? { exclude: config.exclude } : {}),
    ...(Object.keys(extraBlock).length > 0 ? { extra: extraBlock } : {}),
  };

  return yaml.dump(payload, { indent: 2, lineWidth: 100, noRefs: true, sortKeys: false });
}

export const generateExperimentYaml = serializeExperimentYaml;

function composableFactor(cfg: ComposableDockConfig): number {
  if (cfg.mode === 'variants') return cfg.variants.length;
  return 1 << cfg.ablate.length;
}

function computeModelFactor(
  config: ExperimentConfig,
  declaredSlots: HarnessModelSlot[]
): { factor: number; slotFactors?: SlotFactorInfo[]; warnings: string[] } {
  const warnings: string[] = [];
  if (!isBySlotActive(config, declaredSlots)) {
    const count = config.sweep.model?.length ?? 0;
    if (count === 0) warnings.push('互斥层 "model" 至少需要选择 1 个模型才能编译试验。');
    return { factor: count, warnings };
  }

  const primaryList = config.model_slots?.primary ?? [];
  if (primaryList.length === 0) {
    warnings.push('按角色分配模式下，主模型 (primary) 至少需要选择 1 个模型。');
  }

  let factor = 1;
  const slotFactors: SlotFactorInfo[] = [];
  for (const s of declaredSlots) {
    const selected = config.model_slots?.[s.slot] ?? [];
    if (s.slot === 'primary') {
      slotFactors.push({ slot: s.slot, label: s.label, factor: selected.length, inheritsPrimary: false });
      factor *= selected.length;
    } else if (selected.length === 0) {
      slotFactors.push({ slot: s.slot, label: s.label, factor: 1, inheritsPrimary: true });
    } else {
      slotFactors.push({ slot: s.slot, label: s.label, factor: selected.length, inheritsPrimary: false });
      factor *= selected.length;
    }
  }
  return { factor, slotFactors, warnings };
}

/**
 * Lightweight offline fallback preview (formula factors, trial count estimate,
 * basic compatibility warnings). Authoritative Cartesian expansion, exclude
 * rules, and SHA-256 lock digests come from POST /api/v1/experiments/compile
 * via `useDebouncedCompile`.
 */
export function compileExperimentMatrix(
  config: ExperimentConfig,
  catalog: Record<DockKind, AssetEnvelope[]>
): ManifestLock {
  const warnings: string[] = [];
  const assetByKey = new Map<string, AssetEnvelope>();
  for (const kind of DOCK_ORDER) {
    for (const a of catalog[kind]) assetByKey.set(`${kind}:${a.id}`, a);
  }

  for (const kind of ['harness', 'net_profile', 'benchmark'] as const) {
    if (!config.sweep[kind] || config.sweep[kind].length === 0) {
      warnings.push(`互斥层 "${kind}" 至少需要选择 1 个组件才能编译试验。`);
    }
  }

  const declaredSlots = getDeclaredModelSlots(config.sweep.harness, catalog);
  const bySlotActive = isBySlotActive(config, declaredSlots);
  const modelInfo = computeModelFactor(config, declaredSlots);
  warnings.push(...modelInfo.warnings);

  for (const kind of COMPOSABLE_DOCKS) {
    const cfg = config.compose[kind];
    if (cfg.mode === 'variants' && cfg.variants.length === 0) {
      warnings.push(`可叠加层 "${kind}" 处于多方案对照模式，请至少保留 1 个方案。`);
    }
  }

  const promptIds = new Set<string>(
    config.compose.prompt.mode === 'variants'
      ? config.compose.prompt.variants.flatMap((v) => v.items)
      : [...config.compose.prompt.mount, ...config.compose.prompt.ablate]
  );
  for (const pid of promptIds) {
    const pAsset = assetByKey.get(`prompt:${pid}`);
    if (pAsset && asString(asRecord(pAsset.spec).strategy) === 'replace') {
      for (const hid of config.sweep.harness) {
        const hAsset = assetByKey.get(`harness:${hid}`);
        if (hAsset && (hAsset.tags ?? []).includes('blackbox')) {
          warnings.push(`提示词 "${pid}" 使用 replace 策略，与黑盒框架 "${hid}" 可能冲突。`);
        }
      }
    }
  }

  const formulaFactors: FormulaFactor[] = DOCK_ORDER.map((kind) => {
    if (kind === 'model') {
      return {
        kind: 'model',
        isComposable: false,
        factor: modelInfo.factor,
        mode: bySlotActive ? 'by_slot' : 'uniform',
        selectedCount: modelInfo.factor,
        mountCount: 0,
        ablateCount: 0,
        variantCount: 0,
        slotFactors: modelInfo.slotFactors,
      };
    }
    if (isComposableDock(kind)) {
      const cfg = config.compose[kind];
      return {
        kind,
        isComposable: true,
        factor: composableFactor(cfg),
        mode: cfg.mode,
        selectedCount:
          cfg.mode === 'variants' ? cfg.variants.length : cfg.mount.length + cfg.ablate.length,
        mountCount: cfg.mount.length,
        ablateCount: cfg.ablate.length,
        variantCount: cfg.variants.length,
      };
    }
    const count = config.sweep[kind]?.length ?? 0;
    return {
      kind,
      isComposable: false,
      factor: count,
      selectedCount: count,
      mountCount: 0,
      ablateCount: 0,
      variantCount: 0,
    };
  });

  const resolvedAssetDigests: Record<string, string> = {};
  const recordDigest = (kind: DockKind, id: string) => {
    const sha = assetByKey.get(`${kind}:${id}`)?.sha256;
    if (sha) resolvedAssetDigests[`${kind}/${id}`] = sha;
  };
  const selectedModels = bySlotActive
    ? Object.values(config.model_slots ?? {}).flat()
    : config.sweep.model;
  for (const id of selectedModels) recordDigest('model', id);
  for (const kind of ['harness', 'net_profile', 'benchmark'] as const) {
    for (const id of config.sweep[kind] ?? []) recordDigest(kind, id);
  }
  for (const kind of COMPOSABLE_DOCKS) {
    const cfg = config.compose[kind];
    const ids =
      cfg.mode === 'variants'
        ? cfg.variants.flatMap((v) => v.items)
        : [...cfg.mount, ...cfg.ablate];
    for (const id of ids) recordDigest(kind, id);
  }

  const repeats = Math.max(1, config.repeats);
  const cartesianTotal =
    formulaFactors.reduce((prod, f) => prod * f.factor, 1) * repeats;

  const currency = inferExperimentCurrency(config, catalog);
  const perTrialCap = Math.max(0, config.budget.max_cost ?? 0);
  const jobCap = Math.max(0, config.job_budget?.total_max_cost ?? 0);
  let estimatedMaxCost = 0;
  if (perTrialCap > 0) {
    const rawMax = cartesianTotal * perTrialCap;
    estimatedMaxCost = jobCap > 0 ? Math.min(rawMax, jobCap) : rawMax;
  } else if (jobCap > 0) {
    estimatedMaxCost = jobCap;
  }

  return {
    lock_version: '0.2',
    lock_sha256: 'offline-preview',
    compiled_at: new Date().toISOString(),
    experiment_name: config.name,
    cartesian_total: cartesianTotal,
    excluded_count: 0,
    trial_count: cartesianTotal,
    estimated_max_cost: Number(estimatedMaxCost.toFixed(4)),
    currency,
    formula_factors: formulaFactors,
    resolved_asset_digests: resolvedAssetDigests,
    trials: [],
    warnings,
  };
}

export const compileExperiment = compileExperimentMatrix;
