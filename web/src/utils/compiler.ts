import yaml from 'js-yaml';
import {
  COMPOSABLE_DOCKS,
  isComposableDock,
  type AssetEnvelope,
  type CompiledTrial,
  type ComposableDockConfig,
  type ComposableDockKind,
  type DockKind,
  type ExperimentConfig,
  type FormulaFactor,
  type HarnessFactorBreakdown,
  type HarnessModelSlot,
  type HarnessParamValue,
  type ManifestLock,
  type SlotFactorInfo,
} from '../types/prism';
import { DOCK_ORDER } from '../data/dockMeta';
import {
  asRecord,
  asString,
  benchmarkSupportsNoHarness,
  getModelPricing,
  getModelSlotsFromHarness,
  getNetProfileMode,
  isDirectLLMHarness,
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

export function sanitizeHarnessParams(
  config: ExperimentConfig
): Record<string, Record<string, HarnessParamValue[]>> {
  const out: Record<string, Record<string, HarnessParamValue[]>> = {};
  if (!config.harness_params) return out;
  for (const hid of config.sweep.harness) {
    const paramMap = config.harness_params[hid];
    if (!paramMap) continue;
    const cleanParams: Record<string, HarnessParamValue[]> = {};
    for (const [paramName, vals] of Object.entries(paramMap)) {
      if (Array.isArray(vals) && vals.length > 0) {
        cleanParams[paramName] = vals;
      }
    }
    if (Object.keys(cleanParams).length > 0) {
      out[hid] = cleanParams;
    }
  }
  return out;
}

export function expandHarnessParamCombos(
  paramMap?: Record<string, HarnessParamValue[]>
): Array<Record<string, HarnessParamValue> | undefined> {
  if (!paramMap) return [undefined];
  const entries = Object.entries(paramMap)
    .filter(([, vals]) => Array.isArray(vals) && vals.length > 0)
    .sort(([a], [b]) => a.localeCompare(b));
  if (entries.length === 0) return [undefined];

  let combos: Array<Record<string, HarnessParamValue>> = [{}];
  for (const [paramName, vals] of entries) {
    const next: Array<Record<string, HarnessParamValue>> = [];
    for (const base of combos) {
      for (const val of vals) {
        next.push({ ...base, [paramName]: val });
      }
    }
    combos = next;
  }
  return combos;
}

export function computeHarnessFactor(config: ExperimentConfig): {
  factor: number;
  selectedCount: number;
  breakdown: HarnessFactorBreakdown[];
} {
  const harnesses = config.sweep.harness ?? [];
  const breakdown: HarnessFactorBreakdown[] = [];
  let factor = 0;

  for (const hid of harnesses) {
    const paramMap = config.harness_params?.[hid];
    const activeEntries = paramMap
      ? Object.entries(paramMap).filter(([, vals]) => Array.isArray(vals) && vals.length > 0)
      : [];
    const paramFactor = activeEntries.reduce((prod, [, vals]) => prod * vals.length, 1);
    breakdown.push({
      harnessId: hid,
      paramFactor,
      configuredParamCount: activeEntries.length,
    });
    factor += paramFactor;
  }

  return {
    factor,
    selectedCount: harnesses.length,
    breakdown,
  };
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
  const selectedHarnessAssets = catalog
    ? config.sweep.harness
        .map((id) => catalog.harness.find((a) => a.id === id))
        .filter((a): a is AssetEnvelope => Boolean(a))
    : [];
  const isPureDirectLLM =
    selectedHarnessAssets.length > 0 && selectedHarnessAssets.every(isDirectLLMHarness);

  const composeYaml: Record<string, unknown> = {};
  for (const kind of COMPOSABLE_DOCKS) {
    if (isPureDirectLLM && (kind === 'toolset' || kind === 'mcp')) {
      continue;
    }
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
  if (!isPureDirectLLM && config.sweep.net_profile.length > 0) {
    sweepBlock.net_profile = config.sweep.net_profile;
  }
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

  const hasFilteredEgress = isPureDirectLLM
    ? false
    : catalog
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
      ...(reviewerPayload ? { reviewer_llm: reviewerPayload } : {}),
    };
  }

  const normalizedNoticePcts = (config.budget.budget_notice_pcts ?? [])
    .map((n) => Math.round(Number(n)))
    .filter((n, idx, arr) => Number.isFinite(n) && n >= 1 && n <= 99 && arr.indexOf(n) === idx)
    .sort((a, b) => a - b);

  const trialBudgetBlock: Record<string, unknown> = {
    max_turns: config.budget.max_turns,
    max_tokens: config.budget.max_tokens,
    max_cost: config.budget.max_cost,
    max_cost_usd: config.budget.max_cost,
    wall_timeout_sec: config.budget.wall_timeout_sec,
    token_accounting: config.budget.token_accounting || 'total',
    ...(config.budget.budget_notices
      ? {
          budget_notices: true,
          ...(normalizedNoticePcts.length > 0
            ? { budget_notice_pcts: normalizedNoticePcts }
            : {}),
        }
      : {}),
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

  const harnessParamsOut = sanitizeHarnessParams(config);

  const extraBlock: Record<string, unknown> = {};
  if (netModulesOut) extraBlock.net_modules = netModulesOut;

  const payload: Record<string, unknown> = {
    version: config.version,
    name: config.name.trim(),
    ...(config.description ? { description: config.description } : {}),
    ...(config.repeats !== null ? { repeats: config.repeats } : {}),
    ...(config.concurrency !== null ? { concurrency: config.concurrency } : {}),
    budget: trialBudgetBlock,
    trial_budget: trialBudgetBlock,
    ...(Object.keys(jobBudgetBlock).length > 0 ? { job_budget: jobBudgetBlock } : {}),
    ...(Object.keys(resourcesBlock).length > 0 ? { resources: resourcesBlock } : {}),
    ...(Object.keys(preemptionBlock).length > 0 ? { preemption: preemptionBlock } : {}),
    ...(useBySlot ? { model_slots: modelSlotsBlock } : {}),
    ...(Object.keys(harnessParamsOut).length > 0 ? { harness_params: harnessParamsOut } : {}),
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

  const selectedHarnessAssets = config.sweep.harness
    .map((id) => assetByKey.get(`harness:${id}`))
    .filter((a): a is AssetEnvelope => Boolean(a));
  const hasDirectLLM = selectedHarnessAssets.some(isDirectLLMHarness);
  const isPureDirectLLM =
    selectedHarnessAssets.length > 0 && selectedHarnessAssets.every(isDirectLLMHarness);

  for (const kind of ['harness', 'net_profile', 'benchmark'] as const) {
    if (kind === 'net_profile' && isPureDirectLLM) continue;
    if (!config.sweep[kind] || config.sweep[kind].length === 0) {
      warnings.push(`互斥层 "${kind}" 至少需要选择 1 个组件才能编译试验。`);
    }
  }

  if (hasDirectLLM) {
    for (const bid of config.sweep.benchmark ?? []) {
      const bAsset = assetByKey.get(`benchmark:${bid}`);
      if (bAsset && !benchmarkSupportsNoHarness(bAsset)) {
        warnings.push(
          `题目 "${bid}" 未声明 supports_no_harness = true，无法使用 No Harness (Direct LLM) 模式。`
        );
      }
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

  const harnessInfo = computeHarnessFactor(config);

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
    if (kind === 'harness') {
      return {
        kind: 'harness',
        isComposable: false,
        factor: harnessInfo.factor,
        selectedCount: harnessInfo.selectedCount,
        mountCount: 0,
        ablateCount: 0,
        variantCount: 0,
        ...(harnessInfo.breakdown.some((b) => b.configuredParamCount > 0)
          ? { harnessBreakdown: harnessInfo.breakdown }
          : {}),
      };
    }
    if (isComposableDock(kind)) {
      if (isPureDirectLLM && (kind === 'toolset' || kind === 'mcp')) {
        return {
          kind,
          isComposable: true,
          factor: 1,
          mode: 'mount_ablate',
          selectedCount: 0,
          mountCount: 0,
          ablateCount: 0,
          variantCount: 0,
        };
      }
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
    if (kind === 'net_profile' && isPureDirectLLM) {
      return {
        kind,
        isComposable: false,
        factor: 1,
        selectedCount: 0,
        mountCount: 0,
        ablateCount: 0,
        variantCount: 0,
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

  const repeats = Math.max(1, config.repeats ?? 1);
  const cartesianTotal =
    formulaFactors.reduce((prod, f) => prod * f.factor, 1) * repeats;

  const trials = buildPreviewTrials({
    config,
    assetByKey,
    declaredSlots,
    bySlotActive,
    isPureDirectLLM,
    repeats,
    cartesianTotal,
  });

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
    trials,
    warnings,
  };
}

const MAX_PREVIEW_TRIALS = 500;

interface ComposableChoice {
  label: string;
  items: string[];
}

function expandComposableChoices(
  kind: ComposableDockKind,
  cfg: ComposableDockConfig,
  isPureDirectLLM: boolean
): ComposableChoice[] {
  if (isPureDirectLLM && (kind === 'toolset' || kind === 'mcp')) {
    return [{ label: 'default', items: [] }];
  }
  if (cfg.mode === 'variants') {
    return cfg.variants.map((v) => ({
      label: v.name || (v.items.length > 0 ? v.items.join(' + ') : 'default'),
      items: [...v.items],
    }));
  }
  const ablateList = cfg.ablate ?? [];
  const totalMasks = 1 << ablateList.length;
  const out: ComposableChoice[] = [];
  for (let mask = 0; mask < totalMasks; mask++) {
    const items = [...cfg.mount];
    for (let bit = 0; bit < ablateList.length; bit++) {
      if ((mask & (1 << bit)) !== 0) {
        items.push(ablateList[bit]);
      }
    }
    out.push({
      label: items.length > 0 ? items.join(' + ') : 'default',
      items,
    });
  }
  return out;
}

interface ModelChoice {
  modelAxis: string;
  modelSlots?: Record<string, string>;
}

function expandModelChoices(
  config: ExperimentConfig,
  declaredSlots: HarnessModelSlot[],
  bySlotActive: boolean
): ModelChoice[] {
  if (!bySlotActive) {
    return (config.sweep.model ?? []).map((mid) => ({ modelAxis: mid }));
  }
  const primaryList = config.model_slots?.primary ?? [];
  if (primaryList.length === 0) return [];

  let combos: Array<Record<string, string>> = primaryList.map((p) => ({ primary: p }));
  for (const slotDef of declaredSlots) {
    if (slotDef.slot === 'primary') continue;
    const picked = config.model_slots?.[slotDef.slot] ?? [];
    if (picked.length === 0) {
      combos = combos.map((c) => ({ ...c, [slotDef.slot]: c.primary }));
    } else {
      const next: Array<Record<string, string>> = [];
      for (const c of combos) {
        for (const mid of picked) {
          next.push({ ...c, [slotDef.slot]: mid });
        }
      }
      combos = next;
    }
  }

  return combos.map((slotMap) => ({
    modelAxis: Object.entries(slotMap)
      .map(([s, m]) => `${s}=${m}`)
      .join('+'),
    modelSlots: slotMap,
  }));
}

function buildPreviewTrials(params: {
  config: ExperimentConfig;
  assetByKey: Map<string, AssetEnvelope>;
  declaredSlots: HarnessModelSlot[];
  bySlotActive: boolean;
  isPureDirectLLM: boolean;
  repeats: number;
  cartesianTotal: number;
}): CompiledTrial[] {
  const {
    config,
    assetByKey,
    declaredSlots,
    bySlotActive,
    isPureDirectLLM,
    repeats,
    cartesianTotal,
  } = params;
  if (cartesianTotal <= 0) return [];

  const modelChoices = expandModelChoices(config, declaredSlots, bySlotActive);
  const harnessChoices = (config.sweep.harness ?? []).flatMap((harnessId) =>
    expandHarnessParamCombos(config.harness_params?.[harnessId]).map((hp) => ({
      harnessId,
      harnessParams: hp,
    }))
  );
  const promptChoices = expandComposableChoices('prompt', config.compose.prompt, isPureDirectLLM);
  const contextChoices = expandComposableChoices('context', config.compose.context, isPureDirectLLM);
  const toolsetChoices = expandComposableChoices('toolset', config.compose.toolset, isPureDirectLLM);
  const mcpChoices = expandComposableChoices('mcp', config.compose.mcp, isPureDirectLLM);
  const netChoices = isPureDirectLLM ? [''] : config.sweep.net_profile ?? [];
  const benchChoices = config.sweep.benchmark ?? [];

  const trials: CompiledTrial[] = [];
  let seq = 0;

  outer: for (const modelChoice of modelChoices) {
    for (const hChoice of harnessChoices) {
      for (const promptChoice of promptChoices) {
        for (const contextChoice of contextChoices) {
          for (const toolsetChoice of toolsetChoices) {
            for (const mcpChoice of mcpChoices) {
              for (const netId of netChoices) {
                for (const benchId of benchChoices) {
                  const axes: Record<string, string> = {
                    model: modelChoice.modelAxis,
                    harness: hChoice.harnessId,
                    prompt: promptChoice.label,
                    context: contextChoice.label,
                    toolset: toolsetChoice.label,
                    mcp: mcpChoice.label,
                    ...(netId ? { net_profile: netId } : {}),
                    benchmark: benchId,
                  };

                  if (hChoice.harnessParams) {
                    const sortedKeys = Object.keys(hChoice.harnessParams).sort((a, b) =>
                      a.localeCompare(b)
                    );
                    for (const paramName of sortedKeys) {
                      axes[`harness_param.${paramName}`] = String(hChoice.harnessParams[paramName]);
                    }
                  }

                  const groupKey = Object.entries(axes)
                    .sort(([a], [b]) => a.localeCompare(b))
                    .map(([k, v]) => `${k}=${v}`)
                    .join('|');

                  const resolvedDigests = {} as Record<DockKind, string>;
                  const primaryModelId = modelChoice.modelSlots?.primary ?? modelChoice.modelAxis;
                  const mSha = assetByKey.get(`model:${primaryModelId}`)?.sha256;
                  if (mSha) resolvedDigests.model = mSha;
                  const hSha = assetByKey.get(`harness:${hChoice.harnessId}`)?.sha256;
                  if (hSha) resolvedDigests.harness = hSha;
                  if (netId) {
                    const nSha = assetByKey.get(`net_profile:${netId}`)?.sha256;
                    if (nSha) resolvedDigests.net_profile = nSha;
                  }
                  const bSha = assetByKey.get(`benchmark:${benchId}`)?.sha256;
                  if (bSha) resolvedDigests.benchmark = bSha;

                  for (let r = 1; r <= repeats; r++) {
                    if (trials.length >= MAX_PREVIEW_TRIALS) break outer;
                    seq += 1;
                    trials.push({
                      trial_id: `tr_${String(seq).padStart(4, '0')}`,
                      group_key: groupKey,
                      repeat_index: r,
                      axes: { ...axes },
                      mounted: {
                        toolset: [...toolsetChoice.items],
                        mcp: [...mcpChoice.items],
                        context: [...contextChoice.items],
                        prompt: [...promptChoice.items],
                      },
                      ...(modelChoice.modelSlots
                        ? { model_slots: { ...modelChoice.modelSlots } }
                        : {}),
                      ...(hChoice.harnessParams
                        ? { harness_params: { ...hChoice.harnessParams } }
                        : {}),
                      resolved_digests: resolvedDigests,
                      budget: { ...config.budget },
                    });
                  }
                }
              }
            }
          }
        }
      }
    }
  }

  return trials;
}

export const compileExperiment = compileExperimentMatrix;

export interface BuilderRequiredValidation {
  valid: boolean;
  nameMissing: boolean;
  repeatsMissing: boolean;
  concurrencyMissing: boolean;
  matrixEmpty: boolean;
}

/**
 * Validates that the user has explicitly filled required experiment metadata
 * (name, repeats >= 1, concurrency >= 0) and selected a non-empty matrix before
 * compiling or launching an experiment.
 */
export function validateBuilderRequiredFields(
  config: ExperimentConfig,
  trialCount: number
): BuilderRequiredValidation {
  const nameMissing = config.name.trim().length === 0;
  const repeatsMissing =
    config.repeats === null ||
    !Number.isFinite(config.repeats) ||
    !Number.isInteger(config.repeats) ||
    config.repeats < 1;
  const concurrencyMissing =
    config.concurrency === null ||
    !Number.isFinite(config.concurrency) ||
    !Number.isInteger(config.concurrency) ||
    config.concurrency < 0;
  const matrixEmpty = trialCount <= 0;
  return {
    valid: !nameMissing && !repeatsMissing && !concurrencyMissing && !matrixEmpty,
    nameMissing,
    repeatsMissing,
    concurrencyMissing,
    matrixEmpty,
  };
}
