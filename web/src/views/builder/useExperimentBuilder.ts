import { useEffect, useMemo, useState } from 'react';
import {
  isComposableDock,
  type AssetEnvelope,
  type ComposableDockConfig,
  type ComposableDockKind,
  type DockKind,
  type ExcludeRule,
  type ExclusiveDockKind,
  type ExperimentConfig,
  type HarnessParamValue,
  type NetFilterEngine,
  type NetModulesConfig,
  type NetSwitches,
} from '../../types/prism';
import {
  compileExperimentMatrix,
  getDeclaredModelSlots,
  isBySlotActive,
  serializeExperimentYaml,
} from '../../utils/compiler';
import {
  benchmarkSupportsNoHarness,
  getDefaultNetModulesConfig,
  getModelRoleMap,
  getNetProfileMode,
  isDirectLLMHarness,
} from '../../utils/apiClient';
import { extractTagCounts, filterAssets } from '../../utils/assetGroups';
import { useDebouncedCompile } from '../../hooks/useDebouncedCompile';

export interface UseExperimentBuilderParams {
  catalog: Record<DockKind, AssetEnvelope[]>;
  config: ExperimentConfig;
  onChangeConfig: (next: ExperimentConfig) => void;
  variantDefaultPrefix: string;
}

export function useExperimentBuilder({
  catalog,
  config,
  onChangeConfig,
  variantDefaultPrefix,
}: UseExperimentBuilderParams) {
  const [pickerDock, setPickerDock] = useState<DockKind>('model');
  const [pickerSearch, setPickerSearch] = useState('');
  const [pickerTag, setPickerTag] = useState<string | null>(null);
  const [onlyNoHarnessBenchmarks, setOnlyNoHarnessBenchmarks] = useState(false);
  const [pickerViewModeByDock, setPickerViewModeByDock] = useState<
    Partial<Record<DockKind, 'compact' | 'cards'>>
  >({});
  const [focusedAssetIdByDock, setFocusedAssetIdByDock] = useState<
    Partial<Record<DockKind, string>>
  >({});
  const [activeVariantIdxByDock, setActiveVariantIdxByDock] = useState<
    Record<ComposableDockKind, number>
  >({
    toolset: 0,
    mcp: 0,
    context: 0,
    prompt: 0,
  });

  useEffect(() => {
    setPickerSearch('');
    setPickerTag(null);
  }, [pickerDock]);

  const declaredModelSlots = useMemo(
    () => getDeclaredModelSlots(config.sweep.harness, catalog),
    [config.sweep.harness, catalog]
  );
  const bySlotActive = isBySlotActive(config, declaredModelSlots);

  const yamlText = useMemo(() => serializeExperimentYaml(config, catalog), [config, catalog]);
  const fallbackLock = useMemo(() => compileExperimentMatrix(config, catalog), [config, catalog]);

  const metadataComplete =
    config.name.trim().length > 0 &&
    config.repeats !== null &&
    config.repeats >= 1 &&
    config.concurrency !== null &&
    config.concurrency >= 0;

  // Authoritative debounced server compilation (POST /api/v1/experiments/compile)
  // runs only when required metadata is complete; explicit Compile step also invokes
  // server compilation directly before allowing launch.
  const {
    lock,
    compiling: compileLoading,
    error: compileError,
    source: compileSource,
  } = useDebouncedCompile({
    yamlText,
    fallbackLock,
    enabled: metadataComplete && fallbackLock.trial_count > 0,
    delayMs: 300,
  });

  const selectedModels = useMemo(
    () => catalog.model.filter((a) => config.sweep.model.includes(a.id)),
    [catalog.model, config.sweep.model]
  );
  const selectedNets = useMemo(
    () => catalog.net_profile.filter((a) => config.sweep.net_profile.includes(a.id)),
    [catalog.net_profile, config.sweep.net_profile]
  );
  const selectedHarnesses = useMemo(
    () => catalog.harness.filter((a) => config.sweep.harness.includes(a.id)),
    [catalog.harness, config.sweep.harness]
  );
  const hasDirectLLMHarness = useMemo(
    () => selectedHarnesses.some(isDirectLLMHarness),
    [selectedHarnesses]
  );
  const isPureDirectLLM =
    selectedHarnesses.length > 0 && selectedHarnesses.every(isDirectLLMHarness);
  const selectedBenchmarks = useMemo(
    () => catalog.benchmark.filter((a) => config.sweep.benchmark.includes(a.id)),
    [catalog.benchmark, config.sweep.benchmark]
  );

  const firstFilteredNet = isPureDirectLLM
    ? undefined
    : selectedNets.find((n) => getNetProfileMode(n) === 'filtered_egress');
  const hasFilteredEgress = Boolean(firstFilteredNet);
  const effectiveNetModules: NetModulesConfig =
    config.net_modules ?? getDefaultNetModulesConfig(firstFilteredNet);

  const currentDockAssets = catalog[pickerDock] ?? [];
  const validBenchIdSet = useMemo(
    () => new Set((catalog.benchmark ?? []).map((b) => b.id)),
    [catalog.benchmark]
  );
  const noHarnessCompatibleCount = useMemo(
    () => (catalog.benchmark ?? []).filter(benchmarkSupportsNoHarness).length,
    [catalog.benchmark]
  );
  const pickerTagCounts = useMemo(() => extractTagCounts(currentDockAssets), [currentDockAssets]);
  const filteredPickerAssets = useMemo(() => {
    const base = filterAssets(currentDockAssets, {
      query: pickerSearch,
      activeTag: pickerTag,
    });
    if (pickerDock === 'benchmark' && onlyNoHarnessBenchmarks) {
      return base.filter(benchmarkSupportsNoHarness);
    }
    return base;
  }, [currentDockAssets, pickerSearch, pickerTag, pickerDock, onlyNoHarnessBenchmarks]);

  const effectivePickerViewMode: 'compact' | 'cards' =
    pickerViewModeByDock[pickerDock] ??
    (pickerDock === 'benchmark' || currentDockAssets.length > 8 ? 'compact' : 'cards');

  const focusedPickerAsset = useMemo(() => {
    const wanted = focusedAssetIdByDock[pickerDock];
    return (
      filteredPickerAssets.find((a) => a.id === wanted) ??
      currentDockAssets.find((a) => a.id === wanted) ??
      filteredPickerAssets[0] ??
      currentDockAssets[0] ??
      null
    );
  }, [focusedAssetIdByDock, pickerDock, filteredPickerAssets, currentDockAssets]);

  const activeComposableCfg = isComposableDock(pickerDock) ? config.compose[pickerDock] : null;
  const activeVarIdx =
    isComposableDock(pickerDock) && activeComposableCfg
      ? Math.min(
          activeVariantIdxByDock[pickerDock],
          Math.max(0, activeComposableCfg.variants.length - 1)
        )
      : 0;
  const activeVariant =
    activeComposableCfg && activeComposableCfg.mode === 'variants'
      ? activeComposableCfg.variants[activeVarIdx]
      : null;

  // --- Model Role Slot Mutations ---
  const switchModelMode = (mode: 'uniform' | 'by_slot') => {
    if (mode === 'by_slot') {
      const existingPrimary = config.model_slots?.primary;
      const fallbackPrimary =
        existingPrimary && existingPrimary.length > 0
          ? existingPrimary
          : config.sweep.model.filter((id) => {
              const a = catalog.model.find((m) => m.id === id);
              return !(a && getModelRoleMap(a));
            });
      const firstBase = catalog.model.find((m) => !getModelRoleMap(m))?.id;
      onChangeConfig({
        ...config,
        model_mode: 'by_slot',
        model_slots: {
          ...(config.model_slots ?? {}),
          primary:
            fallbackPrimary.length > 0 ? fallbackPrimary : firstBase ? [firstBase] : [],
        },
      });
    } else {
      onChangeConfig({ ...config, model_mode: 'uniform' });
    }
  };

  const toggleModelInSlot = (slotName: string, modelId: string) => {
    const curr = config.model_slots?.[slotName] ?? [];
    const next = curr.includes(modelId)
      ? curr.filter((x) => x !== modelId)
      : [...curr, modelId];
    onChangeConfig({
      ...config,
      model_mode: 'by_slot',
      model_slots: {
        ...(config.model_slots ?? {}),
        [slotName]: next,
      },
    });
  };

  // --- Exclusive Dock Mutations ---
  const computeNextNetModules = (kind: ExclusiveDockKind, nextList: string[]) => {
    let nextNetModules = config.net_modules;
    if (kind === 'net_profile') {
      const firstFiltered = nextList
        .map((nid) => catalog.net_profile.find((a) => a.id === nid))
        .find((a) => a && getNetProfileMode(a) === 'filtered_egress');
      if (firstFiltered && !nextNetModules) {
        nextNetModules = getDefaultNetModulesConfig(firstFiltered);
      } else if (!firstFiltered) {
        nextNetModules = undefined;
      }
    }
    return nextNetModules;
  };

  const toggleExclusiveAsset = (kind: ExclusiveDockKind, id: string) => {
    const curr = config.sweep[kind];
    const nextList = curr.includes(id) ? curr.filter((x) => x !== id) : [...curr, id];
    onChangeConfig({
      ...config,
      net_modules: computeNextNetModules(kind, nextList),
      sweep: { ...config.sweep, [kind]: nextList },
    });
  };

  const setExclusiveBatch = (kind: ExclusiveDockKind, ids: string[], select: boolean) => {
    const curr = config.sweep[kind];
    const idSet = new Set(ids);
    const nextList = select
      ? Array.from(new Set([...curr, ...ids]))
      : curr.filter((x) => !idSet.has(x));
    onChangeConfig({
      ...config,
      net_modules: computeNextNetModules(kind, nextList),
      sweep: { ...config.sweep, [kind]: nextList },
    });
  };

  const updateNetModules = (patch: Partial<NetModulesConfig>) => {
    onChangeConfig({
      ...config,
      net_modules: { ...effectiveNetModules, ...patch },
    });
  };

  const toggleBuilderNetModule = (sw: keyof NetSwitches) => {
    updateNetModules({ [sw]: !effectiveNetModules[sw] });
  };

  const setModuleEngine = (
    field: 'time_cutoff_engine' | 'content_guard_engine',
    engine: NetFilterEngine
  ) => {
    const defaultReviewerId =
      effectiveNetModules.reviewer_llm?.model_asset_id || catalog.model[0]?.id || '';
    updateNetModules({
      [field]: engine,
      ...(engine === 'llm' && !effectiveNetModules.reviewer_llm && defaultReviewerId
        ? {
            reviewer_llm: {
              model_asset_id: defaultReviewerId,
              model: defaultReviewerId,
              reasoning_effort:
                effectiveNetModules.reviewer_disable_thinking === false ? '' : 'none',
            },
          }
        : {}),
    });
  };

  // --- Composable Dock Mutations ---
  const updateComposable = (
    kind: ComposableDockKind,
    updater: (prev: ComposableDockConfig) => ComposableDockConfig
  ) => {
    onChangeConfig({
      ...config,
      compose: { ...config.compose, [kind]: updater(config.compose[kind]) },
    });
  };

  const handleComposableCardClick = (kind: ComposableDockKind, id: string) => {
    const cfg = config.compose[kind];
    if (cfg.mode === 'variants') {
      const activeIdx = Math.min(
        activeVariantIdxByDock[kind],
        Math.max(0, cfg.variants.length - 1)
      );
      if (!cfg.variants[activeIdx]) return;
      updateComposable(kind, (prev) => ({
        ...prev,
        variants: prev.variants.map((v, idx) =>
          idx !== activeIdx
            ? v
            : {
                ...v,
                items: v.items.includes(id)
                  ? v.items.filter((x) => x !== id)
                  : [...v.items, id],
              }
        ),
      }));
      return;
    }

    updateComposable(kind, (prev) => {
      if (prev.mount.includes(id)) {
        return { ...prev, mount: prev.mount.filter((x) => x !== id) };
      }
      if (prev.ablate.includes(id)) {
        return { ...prev, ablate: prev.ablate.filter((x) => x !== id) };
      }
      return { ...prev, mount: [...prev.mount, id] };
    });
  };

  const toggleMountVsAblate = (kind: ComposableDockKind, id: string) => {
    updateComposable(kind, (prev) => {
      if (prev.mount.includes(id)) {
        return {
          ...prev,
          mount: prev.mount.filter((x) => x !== id),
          ablate: prev.ablate.includes(id) ? prev.ablate : [...prev.ablate, id],
        };
      }
      if (prev.ablate.includes(id)) {
        return {
          ...prev,
          ablate: prev.ablate.filter((x) => x !== id),
          mount: prev.mount.includes(id) ? prev.mount : [...prev.mount, id],
        };
      }
      return prev;
    });
  };

  const addVariant = (kind: ComposableDockKind) => {
    const cfg = config.compose[kind];
    const nextNum = cfg.variants.length + 1;
    const baseItems = cfg.mount.length > 0 ? [...cfg.mount] : [];
    const newId = `v_${Date.now().toString(36)}`;
    updateComposable(kind, (prev) => ({
      ...prev,
      variants: [
        ...prev.variants,
        { id: newId, name: `${variantDefaultPrefix} ${nextNum}`, items: baseItems },
      ],
    }));
    setActiveVariantIdxByDock((prev) => ({ ...prev, [kind]: cfg.variants.length }));
  };

  const deleteVariant = (kind: ComposableDockKind, idx: number) => {
    const cfg = config.compose[kind];
    if (cfg.variants.length <= 1) return;
    updateComposable(kind, (prev) => ({
      ...prev,
      variants: prev.variants.filter((_, i) => i !== idx),
    }));
    setActiveVariantIdxByDock((prev) => ({
      ...prev,
      [kind]: Math.max(0, Math.min(prev[kind], cfg.variants.length - 2)),
    }));
  };

  const renameVariant = (kind: ComposableDockKind, idx: number, name: string) => {
    updateComposable(kind, (prev) => ({
      ...prev,
      variants: prev.variants.map((v, i) => (i === idx ? { ...v, name } : v)),
    }));
  };

  const applyFilteredBatch = (select: boolean) => {
    const ids = filteredPickerAssets.map((a) => a.id);
    if (ids.length === 0) return;

    if (!isComposableDock(pickerDock)) {
      setExclusiveBatch(pickerDock, ids, select);
      return;
    }

    const cfg = config.compose[pickerDock];
    const idSet = new Set(ids);
    if (cfg.mode === 'variants') {
      const activeIdx = Math.min(
        activeVariantIdxByDock[pickerDock],
        Math.max(0, cfg.variants.length - 1)
      );
      updateComposable(pickerDock, (prev) => ({
        ...prev,
        variants: prev.variants.map((v, idx) =>
          idx !== activeIdx
            ? v
            : {
                ...v,
                items: select
                  ? Array.from(new Set([...v.items, ...ids]))
                  : v.items.filter((x) => !idSet.has(x)),
              }
        ),
      }));
      return;
    }

    updateComposable(pickerDock, (prev) => {
      if (select) {
        const ablateSet = new Set(prev.ablate);
        const toMount = ids.filter((id) => !ablateSet.has(id));
        return { ...prev, mount: Array.from(new Set([...prev.mount, ...toMount])) };
      }
      return {
        ...prev,
        mount: prev.mount.filter((x) => !idSet.has(x)),
        ablate: prev.ablate.filter((x) => !idSet.has(x)),
      };
    });
  };

  const toggleBenchmarkGroup = (assetIds: string[]) => {
    const selectedSet = new Set(config.sweep.benchmark);
    const allSelected = assetIds.length > 0 && assetIds.every((id) => selectedSet.has(id));
    setExclusiveBatch('benchmark', assetIds, !allSelected);
  };

  const addExcludeRule = (rule: ExcludeRule) => {
    onChangeConfig({ ...config, exclude: [...config.exclude, rule] });
  };

  const removeExcludeRule = (idx: number) => {
    onChangeConfig({ ...config, exclude: config.exclude.filter((_, i) => i !== idx) });
  };

  // --- Harness Parameters & Presets Mutations ---
  const setHarnessParamValues = (
    harnessId: string,
    paramKey: string,
    values: HarnessParamValue[]
  ) => {
    const nextAll = { ...(config.harness_params ?? {}) };
    const nextForHarness = { ...(nextAll[harnessId] ?? {}) };
    if (values.length === 0) {
      delete nextForHarness[paramKey];
    } else {
      nextForHarness[paramKey] = values;
    }
    if (Object.keys(nextForHarness).length === 0) {
      delete nextAll[harnessId];
    } else {
      nextAll[harnessId] = nextForHarness;
    }
    onChangeConfig({
      ...config,
      harness_params: Object.keys(nextAll).length > 0 ? nextAll : undefined,
    });
  };

  const applyHarnessPreset = (
    harnessId: string,
    params: Record<string, HarnessParamValue[]>
  ) => {
    const nextAll = { ...(config.harness_params ?? {}) };
    const clean: Record<string, HarnessParamValue[]> = {};
    for (const [k, vals] of Object.entries(params)) {
      if (Array.isArray(vals) && vals.length > 0) {
        clean[k] = vals;
      }
    }
    if (Object.keys(clean).length === 0) {
      delete nextAll[harnessId];
    } else {
      nextAll[harnessId] = clean;
    }
    onChangeConfig({
      ...config,
      harness_params: Object.keys(nextAll).length > 0 ? nextAll : undefined,
    });
  };

  const resetHarnessParams = (harnessId: string) => {
    if (!config.harness_params?.[harnessId]) return;
    const nextAll = { ...config.harness_params };
    delete nextAll[harnessId];
    onChangeConfig({
      ...config,
      harness_params: Object.keys(nextAll).length > 0 ? nextAll : undefined,
    });
  };

  return {
    pickerDock,
    setPickerDock,
    pickerSearch,
    setPickerSearch,
    pickerTag,
    setPickerTag,
    effectivePickerViewMode,
    setPickerViewMode: (mode: 'compact' | 'cards') =>
      setPickerViewModeByDock((prev) => ({ ...prev, [pickerDock]: mode })),
    focusedPickerAsset,
    setFocusedAssetId: (dock: DockKind, id: string) =>
      setFocusedAssetIdByDock((prev) => ({ ...prev, [dock]: id })),
    activeVarIdx,
    setActiveVarIdx: (dock: ComposableDockKind, idx: number) =>
      setActiveVariantIdxByDock((prev) => ({ ...prev, [dock]: idx })),
    activeComposableCfg,
    activeVariant,
    declaredModelSlots,
    bySlotActive,
    yamlText,
    fallbackLock,
    lock,
    compileLoading,
    compileError,
    compileSource,
    selectedModels,
    selectedNets,
    selectedHarnesses,
    hasDirectLLMHarness,
    isPureDirectLLM,
    onlyNoHarnessBenchmarks,
    setOnlyNoHarnessBenchmarks,
    noHarnessCompatibleCount,
    selectedBenchmarks,
    hasFilteredEgress,
    effectiveNetModules,
    currentDockAssets,
    validBenchIdSet,
    pickerTagCounts,
    filteredPickerAssets,
    switchModelMode,
    toggleModelInSlot,
    toggleExclusiveAsset,
    updateNetModules,
    toggleBuilderNetModule,
    setModuleEngine,
    updateComposable,
    handleComposableCardClick,
    toggleMountVsAblate,
    addVariant,
    deleteVariant,
    renameVariant,
    applyFilteredBatch,
    toggleBenchmarkGroup,
    addExcludeRule,
    removeExcludeRule,
    setHarnessParamValues,
    applyHarnessPreset,
    resetHarnessParams,
  };
}
