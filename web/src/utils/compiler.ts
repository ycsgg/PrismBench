import yaml from 'js-yaml';
import {
  COMPOSABLE_DOCKS,
  EXCLUSIVE_DOCKS,
  type AnyAsset,
  type CompiledTrial,
  type ComposableDockConfig,
  type ComposableDockKind,
  type DockKind,
  type ExperimentConfig,
  type FormulaFactor,
  type HarnessSpec,
  type ManifestLock,
  type PromptSpec,
} from '../types/prism';
import { DOCK_ORDER } from '../data/dockMeta';

function fastHash(input: string): string {
  let h1 = 0xdeadbeef ^ input.length;
  let h2 = 0x41c6ce57 ^ input.length;
  for (let i = 0; i < input.length; i++) {
    const ch = input.charCodeAt(i);
    h1 = Math.imul(h1 ^ ch, 2654435761);
    h2 = Math.imul(h2 ^ ch, 1597334677);
  }
  h1 = Math.imul(h1 ^ (h1 >>> 16), 2246822507) ^ Math.imul(h2 ^ (h2 >>> 13), 3266489909);
  h2 = Math.imul(h2 ^ (h2 >>> 16), 2246822507) ^ Math.imul(h1 ^ (h1 >>> 13), 3266489909);
  const a = (h1 >>> 0).toString(16).padStart(8, '0');
  const b = (h2 >>> 0).toString(16).padStart(8, '0');
  return `${a}${b}${a.split('').reverse().join('')}${b.split('').reverse().join('')}`;
}

export function serializeExperimentYaml(config: ExperimentConfig): string {
  const composeYaml: Record<string, unknown> = {};
  for (const kind of COMPOSABLE_DOCKS) {
    const cfg = config.compose[kind];
    if (cfg.mode === 'variants') {
      composeYaml[kind] = {
        variants: cfg.variants.map((v) => ({
          name: v.name,
          items: v.items,
        })),
      };
    } else {
      const block: Record<string, unknown> = {
        mount: cfg.mount,
      };
      if (cfg.ablate.length > 0) {
        block.ablate = cfg.ablate;
      }
      composeYaml[kind] = block;
    }
  }

  const payload = {
    version: config.version,
    name: config.name,
    description: config.description,
    repeats: config.repeats,
    concurrency: config.concurrency,
    budget: config.budget,
    sweep: config.sweep,
    compose: composeYaml,
    ...(config.exclude.length > 0 ? { exclude: config.exclude } : {}),
  };

  return yaml.dump(payload, {
    indent: 2,
    lineWidth: 100,
    noRefs: true,
    sortKeys: false,
  });
}

interface ComposableOption {
  label: string;
  items: string[];
}

function expandComposableOptions(cfg: ComposableDockConfig): ComposableOption[] {
  if (cfg.mode === 'variants') {
    if (cfg.variants.length === 0) return [];
    return cfg.variants.map((v) => ({
      label: v.name || (v.items.length > 0 ? v.items.join(' + ') : 'empty'),
      items: [...v.items],
    }));
  }

  // mount_ablate mode: every subset of ablate[] combined with mount[]
  const baseMount = [...cfg.mount];
  const ablateList = [...cfg.ablate];
  const subsetCount = 1 << ablateList.length;
  const options: ComposableOption[] = [];

  for (let mask = 0; mask < subsetCount; mask++) {
    const activeAblates: string[] = [];
    for (let bit = 0; bit < ablateList.length; bit++) {
      if ((mask & (1 << bit)) !== 0) {
        activeAblates.push(ablateList[bit]);
      }
    }
    const items = Array.from(new Set([...baseMount, ...activeAblates]));
    const label = items.length > 0 ? items.join(' + ') : 'default';
    options.push({ label, items });
  }

  return options;
}

function classifyAblationGroup(
  axes: Record<DockKind, string>,
  mounted: Record<ComposableDockKind, string[]>
): string {
  const hasPreload = mounted.context.includes('preloaded-migration-docs');
  const hasAntiAbandon = mounted.prompt.includes('anti-abandonment');

  if (axes.net_profile === 'offline' && !hasPreload && !hasAntiAbandon) {
    return 'G1';
  }
  if (axes.net_profile === 'offline' && hasPreload && !hasAntiAbandon) {
    return 'G2';
  }
  if (axes.net_profile === 'filtered-vcr' && !hasPreload && !hasAntiAbandon) {
    return 'G3';
  }
  if (axes.net_profile === 'filtered-vcr' && !hasPreload && hasAntiAbandon) {
    return 'G4';
  }
  return `${axes.model.slice(0, 6)}/${axes.harness.slice(0, 6)}`;
}

export function compileExperimentMatrix(
  config: ExperimentConfig,
  catalog: Record<DockKind, AnyAsset[]>
): ManifestLock {
  const warnings: string[] = [];
  const assetByKindAndId = new Map<string, AnyAsset>();
  for (const kind of DOCK_ORDER) {
    for (const a of catalog[kind]) {
      assetByKindAndId.set(`${kind}:${a.id}`, a);
    }
  }

  // Validate exclusive docks
  for (const kind of EXCLUSIVE_DOCKS) {
    if (!config.sweep[kind] || config.sweep[kind].length === 0) {
      warnings.push(`互斥层 "${kind}" 至少需要选择 1 个组件才能编译试验。`);
    }
  }

  // Expand composable options & validate
  const composableOptions: Record<ComposableDockKind, ComposableOption[]> = {
    toolset: expandComposableOptions(config.compose.toolset),
    context: expandComposableOptions(config.compose.context),
    prompt: expandComposableOptions(config.compose.prompt),
  };

  for (const kind of COMPOSABLE_DOCKS) {
    const cfg = config.compose[kind];
    if (cfg.mode === 'variants' && cfg.variants.length === 0) {
      warnings.push(`可叠加层 "${kind}" 处于多方案对照模式，请至少保留 1 个方案。`);
    }
  }

  // Check blackbox-unsafe prompt with blackbox harness
  const allReferencedPrompts = new Set<string>();
  for (const opt of composableOptions.prompt) {
    for (const pid of opt.items) allReferencedPrompts.add(pid);
  }
  for (const pid of allReferencedPrompts) {
    const pAsset = assetByKindAndId.get(`prompt:${pid}`);
    if (pAsset && pAsset.kind === 'prompt' && !(pAsset.spec as PromptSpec).blackbox_safe) {
      for (const hid of config.sweep.harness) {
        const hAsset = assetByKindAndId.get(`harness:${hid}`);
        if (hAsset && hAsset.kind === 'harness' && (hAsset.spec as HarnessSpec).type === 'blackbox') {
          warnings.push(
            `提示词 "${pid}" 为非黑盒安全策略，但同时选择了黑盒框架 "${hid}"。`
          );
        }
      }
    }
  }

  // Build exact formula factors in DOCK_ORDER
  const formulaFactors: FormulaFactor[] = DOCK_ORDER.map((kind) => {
    if (kind === 'toolset' || kind === 'context' || kind === 'prompt') {
      const cfg = config.compose[kind];
      const opts = composableOptions[kind];
      return {
        kind,
        isComposable: true,
        factor: opts.length,
        mode: cfg.mode,
        selectedCount:
          cfg.mode === 'variants'
            ? cfg.variants.length
            : cfg.mount.length + cfg.ablate.length,
        mountCount: cfg.mount.length,
        ablateCount: cfg.ablate.length,
        variantCount: cfg.variants.length,
      };
    }
    const list = config.sweep[kind] ?? [];
    return {
      kind,
      isComposable: false,
      factor: list.length,
      selectedCount: list.length,
      mountCount: 0,
      ablateCount: 0,
      variantCount: 0,
    };
  });

  // Expand full combinations cleanly
  interface PartialCombo {
    axes: Record<DockKind, string>;
    mounted: Record<ComposableDockKind, string[]>;
  }

  let combos: PartialCombo[] = [
    {
      axes: {} as Record<DockKind, string>,
      mounted: { toolset: [], context: [], prompt: [] },
    },
  ];

  for (const kind of DOCK_ORDER) {
    if (kind === 'toolset' || kind === 'context' || kind === 'prompt') {
      const opts = composableOptions[kind];
      if (opts.length === 0) {
        combos = [];
        break;
      }
      const next: PartialCombo[] = [];
      for (const c of combos) {
        for (const opt of opts) {
          next.push({
            axes: { ...c.axes, [kind]: opt.label },
            mounted: { ...c.mounted, [kind]: opt.items },
          });
        }
      }
      combos = next;
    } else {
      const ids = config.sweep[kind];
      if (!ids || ids.length === 0) {
        combos = [];
        break;
      }
      const next: PartialCombo[] = [];
      for (const c of combos) {
        for (const id of ids) {
          next.push({
            axes: { ...c.axes, [kind]: id },
            mounted: { ...c.mounted },
          });
        }
      }
      combos = next;
    }
  }

  const repeats = Math.max(1, config.repeats);
  const cartesianTotal = combos.length * repeats;
  const resolvedAssetDigests: Record<string, string> = {};
  const trials: CompiledTrial[] = [];
  let excludedCount = 0;

  for (const combo of combos) {
    const isExcluded = config.exclude.some((rule) => {
      const entries = Object.entries(rule).filter(([, val]) => Boolean(val));
      if (entries.length === 0) return false;
      return entries.every(([k, val]) => {
        const dock = k as DockKind;
        if (dock === 'toolset' || dock === 'context' || dock === 'prompt') {
          const items = combo.mounted[dock];
          if (val === 'empty' || val === 'default') {
            return items.length === 0 || items.includes(val);
          }
          return items.includes(val!) || combo.axes[dock] === val;
        }
        return combo.axes[dock] === val;
      });
    });

    if (isExcluded) {
      excludedCount += repeats;
      continue;
    }

    const resolvedDigests = {} as Record<DockKind, string>;
    for (const kind of DOCK_ORDER) {
      if (kind === 'toolset' || kind === 'context' || kind === 'prompt') {
        const items = combo.mounted[kind];
        if (items.length === 0) {
          resolvedDigests[kind] = 'sha256:0000000000000000';
        } else {
          const itemDigests = items.map((id) => {
            const asset = assetByKindAndId.get(`${kind}:${id}`);
            const d = asset?.sha256 ?? `sha256:${fastHash(`${kind}:${id}`).slice(0, 32)}`;
            resolvedAssetDigests[`${kind}/${id}`] = d;
            return d;
          });
          resolvedDigests[kind] =
            itemDigests.length === 1
              ? itemDigests[0]
              : `sha256:${fastHash(itemDigests.join('+')).slice(0, 32)}`;
        }
      } else {
        const id = combo.axes[kind];
        const asset = assetByKindAndId.get(`${kind}:${id}`);
        const digest = asset?.sha256 ?? `sha256:${fastHash(`${kind}:${id}`).slice(0, 32)}`;
        resolvedDigests[kind] = digest;
        resolvedAssetDigests[`${kind}/${id}`] = digest;
      }
    }

    const groupKey = DOCK_ORDER.map((k) => `${k}=${combo.axes[k]}`).join('|');
    const ablationGroup = classifyAblationGroup(combo.axes, combo.mounted);

    for (let r = 1; r <= repeats; r++) {
      const trialHash = fastHash(`${config.name}:${groupKey}:r${r}`);
      trials.push({
        trial_id: `tr_${trialHash.slice(0, 8)}`,
        group_key: groupKey,
        ablation_group: ablationGroup,
        repeat_index: r,
        axes: { ...combo.axes },
        mounted: {
          toolset: [...combo.mounted.toolset],
          context: [...combo.mounted.context],
          prompt: [...combo.mounted.prompt],
        },
        resolved_digests: resolvedDigests,
        budget: { ...config.budget },
      });
    }
  }

  const lockHash = fastHash(
    JSON.stringify({
      name: config.name,
      budget: config.budget,
      digests: resolvedAssetDigests,
      trials: trials.map((t) => t.trial_id),
    })
  );

  return {
    lock_version: '0.2',
    lock_sha256: `sha256:${lockHash}`,
    compiled_at: new Date().toISOString(),
    experiment_name: config.name,
    cartesian_total: cartesianTotal,
    excluded_count: excludedCount,
    trial_count: trials.length,
    estimated_max_cost_usd: Number((trials.length * config.budget.max_cost_usd).toFixed(2)),
    formula_factors: formulaFactors,
    resolved_asset_digests: resolvedAssetDigests,
    trials,
    warnings,
  };
}
