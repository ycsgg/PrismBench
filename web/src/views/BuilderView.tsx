import React, { useEffect, useMemo, useState } from 'react';
import {
  AlertTriangle,
  Anchor,
  BookmarkPlus,
  Check,
  Copy,
  FileCode,
  GitBranch,
  Layers,
  LayoutGrid,
  List,
  Lock,
  Pencil,
  Plus,
  Rocket,
  Search,
  Shield,
  Sliders,
  Trash2,
  X,
} from 'lucide-react';
import {
  isComposableDock,
  type AssetEnvelope,
  type BenchmarkGroup,
  type BenchmarkGroupInput,
  type ComposableDockConfig,
  type ComposableDockKind,
  type DockKind,
  type ExcludeRule,
  type ExclusiveDockKind,
  type ExperimentConfig,
  type FormulaFactor,
  type HarnessModelSlot,
  type ModelAssetPayload,
  type NetFilterEngine,
  type NetModulesConfig,
  type NetSwitches,
  type TokenAccounting,
} from '../types/prism';
import { DOCK_META, DOCK_ORDER } from '../data/dockMeta';
import {
  compileExperimentMatrix,
  getDeclaredModelSlots,
  isBySlotActive,
  serializeExperimentYaml,
} from '../utils/compiler';
import {
  asBool,
  asRecord,
  asString,
  asStringArray,
  formatNativeCost,
  getDefaultNetModulesConfig,
  getModelPricing,
  getModelRoleMap,
  getModelSlotsFromHarness,
  getNetProfileMode,
} from '../utils/apiClient';
import { extractTagCounts, filterAssets } from '../utils/assetGroups';
import { BenchmarkGroupModal } from '../components/BenchmarkGroupModal';
import { ModelEditorModal } from '../components/ModelEditorModal';
import { ContainerBlock, type SelectionState } from '../components/ContainerBlock';
import { NumericInput } from '../components/NumericInput';
import { useI18n } from '../i18n';

interface BuilderViewProps {
  catalog: Record<DockKind, AssetEnvelope[]>;
  config: ExperimentConfig;
  onChangeConfig: (next: ExperimentConfig) => void;
  submitting: boolean;
  submitError: string | null;
  onLaunchJob: (yamlText: string) => Promise<void>;
  benchmarkGroups: BenchmarkGroup[];
  onSaveBenchmarkGroup: (payload: BenchmarkGroupInput, editingId?: string) => Promise<void>;
  onDeleteBenchmarkGroup: (id: string) => Promise<void>;
  onSaveModelAsset: (payload: ModelAssetPayload, editingId?: string) => Promise<void>;
}

export const BuilderView: React.FC<BuilderViewProps> = ({
  catalog,
  config,
  onChangeConfig,
  submitting,
  submitError,
  onLaunchJob,
  benchmarkGroups,
  onSaveBenchmarkGroup,
  onDeleteBenchmarkGroup,
  onSaveModelAsset,
}) => {
  const { t, dockShort, dockLabel } = useI18n();
  const [pickerDock, setPickerDock] = useState<DockKind>('model');
  const [pickerSearch, setPickerSearch] = useState('');
  const [pickerTag, setPickerTag] = useState<string | null>(null);
  const [pickerViewModeByDock, setPickerViewModeByDock] = useState<
    Partial<Record<DockKind, 'compact' | 'cards'>>
  >({});
  const [focusedAssetIdByDock, setFocusedAssetIdByDock] = useState<
    Partial<Record<DockKind, string>>
  >({});
  const [groupModalOpen, setGroupModalOpen] = useState(false);
  const [editingGroup, setEditingGroup] = useState<BenchmarkGroup | null>(null);
  const [modalInitialTaskIds, setModalInitialTaskIds] = useState<string[] | undefined>(undefined);
  const [modelModalOpen, setModelModalOpen] = useState(false);
  const [activeVariantIdxByDock, setActiveVariantIdxByDock] = useState<
    Record<ComposableDockKind, number>
  >({
    toolset: 0,
    mcp: 0,
    context: 0,
    prompt: 0,
  });
  const [outputTab, setOutputTab] = useState<'yaml' | 'lock'>('yaml');
  const [copied, setCopied] = useState(false);

  // Reset search/tag filter when switching picker dock
  useEffect(() => {
    setPickerSearch('');
    setPickerTag(null);
  }, [pickerDock]);

  const [exAxisA, setExAxisA] = useState<DockKind>('net_profile');
  const [exValA, setExValA] = useState<string>('');
  const [exAxisB, setExAxisB] = useState<DockKind>('context');
  const [exValB, setExValB] = useState<string>('');

  const effectiveExValA =
    exValA && (catalog[exAxisA] ?? []).some((a) => a.id === exValA)
      ? exValA
      : catalog[exAxisA]?.[0]?.id ?? '';
  const effectiveExValB =
    exValB && (catalog[exAxisB] ?? []).some((a) => a.id === exValB)
      ? exValB
      : catalog[exAxisB]?.[0]?.id ?? '';

  const declaredModelSlots = useMemo(
    () => getDeclaredModelSlots(config.sweep.harness, catalog),
    [config.sweep.harness, catalog]
  );
  const bySlotActive = isBySlotActive(config, declaredModelSlots);

  const yamlText = useMemo(() => serializeExperimentYaml(config, catalog), [config, catalog]);
  const lock = useMemo(() => compileExperimentMatrix(config, catalog), [config, catalog]);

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
            fallbackPrimary.length > 0
              ? fallbackPrimary
              : firstBase
                ? [firstBase]
                : [],
        },
      });
    } else {
      onChangeConfig({
        ...config,
        model_mode: 'uniform',
      });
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
  const toggleExclusiveAsset = (kind: ExclusiveDockKind, id: string) => {
    const curr = config.sweep[kind];
    const nextList = curr.includes(id) ? curr.filter((x) => x !== id) : [...curr, id];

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

    onChangeConfig({
      ...config,
      net_modules: nextNetModules,
      sweep: {
        ...config.sweep,
        [kind]: nextList,
      },
    });
  };

  const updateNetModules = (patch: Partial<NetModulesConfig>) => {
    onChangeConfig({
      ...config,
      net_modules: {
        ...effectiveNetModules,
        ...patch,
      },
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
      compose: {
        ...config.compose,
        [kind]: updater(config.compose[kind]),
      },
    });
  };

  const handleComposableCardClick = (kind: ComposableDockKind, id: string) => {
    const cfg = config.compose[kind];
    if (cfg.mode === 'variants') {
      const activeIdx = Math.min(
        activeVariantIdxByDock[kind],
        Math.max(0, cfg.variants.length - 1)
      );
      const activeVar = cfg.variants[activeIdx];
      if (!activeVar) return;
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
        {
          id: newId,
          name: `${t.builder.variantDefaultPrefix} ${nextNum}`,
          items: baseItems,
        },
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

  // --- Batch Selection Helpers (Filtered / Benchmark Groups) ---
  const setExclusiveBatch = (kind: ExclusiveDockKind, ids: string[], select: boolean) => {
    const curr = config.sweep[kind];
    const idSet = new Set(ids);
    const nextList = select
      ? Array.from(new Set([...curr, ...ids]))
      : curr.filter((x) => !idSet.has(x));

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

    onChangeConfig({
      ...config,
      net_modules: nextNetModules,
      sweep: {
        ...config.sweep,
        [kind]: nextList,
      },
    });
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
        return {
          ...prev,
          mount: Array.from(new Set([...prev.mount, ...toMount])),
        };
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

  const currentDockAssets = catalog[pickerDock] ?? [];
  const validBenchIdSet = useMemo(
    () => new Set((catalog.benchmark ?? []).map((b) => b.id)),
    [catalog.benchmark]
  );
  const pickerTagCounts = useMemo(
    () => extractTagCounts(currentDockAssets),
    [currentDockAssets]
  );
  const filteredPickerAssets = useMemo(
    () =>
      filterAssets(currentDockAssets, {
        query: pickerSearch,
        activeTag: pickerTag,
      }),
    [currentDockAssets, pickerSearch, pickerTag]
  );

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

  const isCostUnlimited =
    (config.budget.max_cost ?? 0) <= 0 && (config.job_budget?.total_max_cost ?? 0) <= 0;

  // --- Exclude Rules ---
  const addExcludeRule = () => {
    if (exAxisA === exAxisB || !effectiveExValA || !effectiveExValB) return;
    const rule: ExcludeRule = { [exAxisA]: effectiveExValA, [exAxisB]: effectiveExValB };
    onChangeConfig({
      ...config,
      exclude: [...config.exclude, rule],
    });
  };

  const removeExcludeRule = (idx: number) => {
    onChangeConfig({
      ...config,
      exclude: config.exclude.filter((_, i) => i !== idx),
    });
  };

  const handleCopy = () => {
    const text = outputTab === 'yaml' ? yamlText : JSON.stringify(lock, null, 2);
    navigator.clipboard?.writeText(text);
    setCopied(true);
    setTimeout(() => setCopied(false), 1400);
  };

  const selectedModels = catalog.model.filter((a) => config.sweep.model.includes(a.id));
  const selectedNets = catalog.net_profile.filter((a) =>
    config.sweep.net_profile.includes(a.id)
  );
  const selectedHarnesses = catalog.harness.filter((a) => config.sweep.harness.includes(a.id));
  const selectedBenchmarks = catalog.benchmark.filter((a) => config.sweep.benchmark.includes(a.id));

  const firstFilteredNet = selectedNets.find((n) => getNetProfileMode(n) === 'filtered_egress');
  const hasFilteredEgress = Boolean(firstFilteredNet);
  const effectiveNetModules: NetModulesConfig =
    config.net_modules ?? getDefaultNetModulesConfig(firstFilteredNet);

  const usesReviewerLLM =
    hasFilteredEgress &&
    ((effectiveNetModules.time_cutoff && effectiveNetModules.time_cutoff_engine === 'llm') ||
      (effectiveNetModules.content_guard && effectiveNetModules.content_guard_engine === 'llm'));

  const netLedState = hasFilteredEgress
    ? {
        DOM: effectiveNetModules.domain_url_filter,
        CUT: effectiveNetModules.time_cutoff,
        GRD: effectiveNetModules.content_guard,
        VCR: effectiveNetModules.snapshot_cache,
      }
    : {
        DOM: false,
        CUT: false,
        GRD: false,
        VCR: false,
      };

  const activeComposableCfg = isComposableDock(pickerDock)
    ? config.compose[pickerDock]
    : null;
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

  const formatFormulaPill = (f: FormulaFactor): string => {
    const name = dockShort(f.kind);
    if (f.kind === 'model' && f.mode === 'by_slot' && f.slotFactors && f.slotFactors.length > 0) {
      const inner = f.slotFactors
        .map((sf) => (sf.inheritsPrimary ? `${sf.label}(=)` : `${sf.label}(${sf.factor})`))
        .join(' × ');
      return `${name} [${inner}]`;
    }
    if (!f.isComposable) {
      return `${name} (${f.factor})`;
    }
    if (f.mode === 'variants') {
      return `${name} (${f.variantCount} ${t.builder.formulaVariants} · ×${f.factor})`;
    }
    if (f.ablateCount > 0 && f.mountCount > 0) {
      return `${name} (${t.builder.formulaMounted} ${f.mountCount} + ±${f.ablateCount} · ×${f.factor})`;
    }
    if (f.ablateCount > 0) {
      return `${name} (±${f.ablateCount} · ×${f.factor})`;
    }
    if (f.mountCount > 0) {
      return `${name} (${t.builder.formulaMounted} ${f.mountCount} ${t.builder.formulaItems} · ×1)`;
    }
    return `${name} (${t.builder.formulaDefault} · ×1)`;
  };

  return (
    <div className="space-y-4">
      {/* Top Formula & Run Action Bar (No Presets!) */}
      <div className="surface-card rounded-xl p-4 space-y-3.5">
        <div className="flex flex-wrap items-center justify-between gap-4">
          {/* Transparent Live Multiplication Formula */}
          <div className="flex flex-wrap items-center gap-1.5 text-[12px] flex-1 min-w-[260px]">
            <span className="text-[11.5px] font-semibold text-[var(--pb-text-muted)] mr-1">
              {t.builder.formulaTitle}:
            </span>
            {lock.formula_factors.map((f, idx) => {
              const meta = DOCK_META[f.kind];
              return (
                <React.Fragment key={f.kind}>
                  {idx > 0 && (
                    <span className="font-mono text-[var(--pb-text-muted)] font-bold">×</span>
                  )}
                  <button
                    onClick={() => setPickerDock(f.kind)}
                    className={`inline-flex items-center gap-1.5 px-2 py-0.5 rounded-md font-mono text-[11.5px] border transition cursor-pointer ${
                      f.factor === 0
                        ? 'bg-rose-50 dark:bg-rose-950/60 border-rose-300 text-rose-700 dark:text-rose-300 font-bold'
                        : f.factor > 1
                          ? meta.badgeClass
                          : 'bg-[var(--pb-surface-2)] border-[var(--pb-border)] text-[var(--pb-text-secondary)] hover:border-slate-400'
                    }`}
                  >
                    <span
                      className="w-1.5 h-1.5 rounded-full shrink-0"
                      style={{ backgroundColor: meta.hex }}
                    />
                    <span>{formatFormulaPill(f)}</span>
                  </button>
                </React.Fragment>
              );
            })}

            {config.repeats > 1 && (
              <>
                <span className="font-mono text-[var(--pb-text-muted)] font-bold">×</span>
                <span className="px-2 py-0.5 rounded-md font-mono text-[11.5px] bg-[var(--pb-surface-2)] border border-[var(--pb-border)] text-[var(--pb-text-secondary)]">
                  {t.builder.formulaRepeats} ({config.repeats})
                </span>
              </>
            )}

            {lock.excluded_count > 0 && (
              <span className="px-2 py-0.5 rounded-md font-mono text-[11.5px] bg-amber-50 dark:bg-amber-950/50 border border-amber-200 dark:border-amber-800 text-amber-800 dark:text-amber-300">
                − {t.builder.excludedDetail} {lock.excluded_count}
              </span>
            )}

            <span className="font-mono font-bold text-[12.5px] text-blue-700 dark:text-blue-400 ml-1 tabular-nums">
              = {lock.trial_count} {t.builder.trialsSummary}
            </span>
          </div>

          {/* Right: Budget & Concurrency Summary + Submit */}
          <div className="flex flex-wrap items-center gap-3 shrink-0">
            <div className="flex flex-wrap items-center gap-2 font-mono text-[11.5px] tabular-nums">
              {config.concurrency === 0 && (
                <span className="px-2 py-0.5 rounded-md bg-emerald-50 dark:bg-emerald-950/60 border border-emerald-200 dark:border-emerald-800 text-emerald-700 dark:text-emerald-300 font-semibold">
                  {t.builder.concurrencyShort}: {t.builder.unlimitedBadge}
                </span>
              )}
              <div className="text-amber-700 dark:text-amber-400 font-semibold">
                {t.builder.maxCeiling}:{' '}
                {isCostUnlimited
                  ? t.builder.unlimitedBadge
                  : formatNativeCost(lock.estimated_max_cost, lock.currency, 2)}
              </div>
            </div>

            <button
              disabled={lock.trial_count === 0 || submitting}
              onClick={() => void onLaunchJob(yamlText)}
              className="inline-flex items-center gap-2 px-4 py-2.5 rounded-lg bg-blue-600 hover:bg-blue-700 disabled:opacity-40 text-white text-[13px] font-semibold transition cursor-pointer"
            >
              <Rocket className="w-4 h-4" />
              {submitting ? t.builder.submitting : t.builder.btnCompileLaunch}
            </button>
          </div>
        </div>

        {submitError && (
          <div className="rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 px-3.5 py-2.5 text-[12.5px] text-rose-700 dark:text-rose-300 flex items-center gap-2">
            <AlertTriangle className="w-4 h-4 shrink-0" />
            <span>{submitError}</span>
          </div>
        )}
      </div>

      {/* Main Split */}
      <div className="grid grid-cols-1 xl:grid-cols-12 gap-5 items-start">
        {/* LEFT COLUMN */}
        <div className="xl:col-span-6 space-y-5">
          {/* Experiment Metadata */}
          <div className="surface-card rounded-xl p-4">
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
              <div>
                <label className="block text-[12px] font-semibold text-[var(--pb-text-muted)] mb-1.5">
                  {t.builder.expName}
                </label>
                <input
                  value={config.name}
                  onChange={(e) => onChangeConfig({ ...config, name: e.target.value })}
                  className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[13px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
                />
              </div>
              <div className="grid grid-cols-2 gap-3">
                <div>
                  <label className="block text-[12px] font-semibold text-[var(--pb-text-muted)] mb-1.5">
                    {t.builder.repeats}
                  </label>
                  <NumericInput
                    min={1}
                    max={50}
                    value={config.repeats}
                    onChange={(v) => onChangeConfig({ ...config, repeats: v })}
                    className="py-2 rounded-lg"
                  />
                </div>
                <div>
                  <label className="block text-[12px] font-semibold text-[var(--pb-text-muted)] mb-1.5">
                    {t.builder.concurrency}
                  </label>
                  <NumericInput
                    min={0}
                    max={256}
                    value={config.concurrency}
                    zeroMeansUnlimited
                    unlimitedLabel={t.builder.unlimitedBadge}
                    onChange={(v) => onChangeConfig({ ...config, concurrency: v })}
                    className="py-2 rounded-lg"
                  />
                </div>
              </div>
            </div>
          </div>

          {/* 7-Dock Interactive Component Picker */}
          <div className="surface-card rounded-xl p-4 space-y-4">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <Anchor className="w-4 h-4 text-blue-600 dark:text-blue-400" />
                <h3 className="text-[14px] font-bold">{t.builder.pickerTitle}</h3>
              </div>

              <div className="flex flex-wrap items-center gap-2">
                {pickerDock === 'model' && (
                  <button
                    type="button"
                    onClick={() => setModelModalOpen(true)}
                    className="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg bg-indigo-600 hover:bg-indigo-700 text-white text-[12px] font-semibold cursor-pointer"
                  >
                    <Plus className="w-3.5 h-3.5" />
                    {t.modelEditor.btnAddModel}
                  </button>
                )}

                {/* Model Role Mode Switch (only when selected Harness declares >1 model_slots) */}
                {pickerDock === 'model' && declaredModelSlots.length > 1 && (
                <div className="inline-flex items-center rounded-lg p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)]">
                  <button
                    onClick={() => switchModelMode('uniform')}
                    className={`px-2.5 py-1 rounded-md text-[12px] font-semibold transition cursor-pointer ${
                      !bySlotActive
                        ? 'text-white'
                        : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                    }`}
                    style={!bySlotActive ? { backgroundColor: DOCK_META.model.hex } : undefined}
                  >
                    {t.builder.modelModeUniform}
                  </button>
                  <button
                    onClick={() => switchModelMode('by_slot')}
                    className={`px-2.5 py-1 rounded-md text-[12px] font-semibold transition cursor-pointer ${
                      bySlotActive
                        ? 'text-white'
                        : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                    }`}
                    style={bySlotActive ? { backgroundColor: DOCK_META.model.hex } : undefined}
                  >
                    {t.builder.modelModeBySlot}
                  </button>
                </div>
              )}

              {/* Composable Mode Switch (only for toolset / context / prompt) */}
              {isComposableDock(pickerDock) && activeComposableCfg && (
                <div className="inline-flex items-center rounded-lg p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)]">
                  <button
                    onClick={() =>
                      updateComposable(pickerDock, (prev) => ({
                        ...prev,
                        mode: 'mount_ablate',
                      }))
                    }
                    className={`px-2.5 py-1 rounded-md text-[12px] font-semibold transition cursor-pointer ${
                      activeComposableCfg.mode === 'mount_ablate'
                        ? 'text-white'
                        : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                    }`}
                    style={
                      activeComposableCfg.mode === 'mount_ablate'
                        ? { backgroundColor: DOCK_META[pickerDock].hex }
                        : undefined
                    }
                  >
                    {t.builder.modeMountAblate}
                  </button>
                  <button
                    onClick={() =>
                      updateComposable(pickerDock, (prev) => ({
                        ...prev,
                        mode: 'variants',
                        variants:
                          prev.variants.length > 0
                            ? prev.variants
                            : [
                                {
                                  id: 'v1',
                                  name: `${t.builder.variantDefaultPrefix} 1`,
                                  items: [...prev.mount],
                                },
                                {
                                  id: 'v2',
                                  name: `${t.builder.variantDefaultPrefix} 2`,
                                  items: [...prev.mount, ...prev.ablate],
                                },
                              ],
                      }))
                    }
                    className={`px-2.5 py-1 rounded-md text-[12px] font-semibold transition cursor-pointer ${
                      activeComposableCfg.mode === 'variants'
                        ? 'text-white'
                        : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                    }`}
                    style={
                      activeComposableCfg.mode === 'variants'
                        ? { backgroundColor: DOCK_META[pickerDock].hex }
                        : undefined
                    }
                  >
                    {t.builder.modeVariants}
                  </button>
                </div>
              )}
              </div>
            </div>

            {/* 7 Dock Tabs */}
            <div className="flex flex-wrap gap-2">
              {DOCK_ORDER.map((kind) => {
                const m = DOCK_META[kind];
                const composable = isComposableDock(kind);
                const active = pickerDock === kind;
                const factorInfo = lock.formula_factors.find((f) => f.kind === kind);
                const badgeNum = composable
                  ? factorInfo?.mode === 'variants'
                    ? `${factorInfo.variantCount}V`
                    : `${(factorInfo?.mountCount ?? 0) + (factorInfo?.ablateCount ?? 0)}`
                  : `${factorInfo?.selectedCount ?? 0}`;

                return (
                  <button
                    key={kind}
                    onClick={() => setPickerDock(kind)}
                    style={active ? { backgroundColor: m.hex, borderColor: m.hex } : undefined}
                    className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border text-[12.5px] font-semibold transition cursor-pointer ${
                      active
                        ? 'text-white'
                        : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-slate-400'
                    }`}
                  >
                    <span
                      className="w-2 h-2 rounded-[2px]"
                      style={{ backgroundColor: active ? '#FFFFFF' : m.hex }}
                    />
                    <span>{dockShort(kind)}</span>
                    <span
                      className={`text-[10.5px] px-1.5 py-0.2 rounded font-medium ${
                        active
                          ? 'bg-white/20 text-white'
                          : 'bg-slate-200/75 dark:bg-slate-700 text-[var(--pb-text-muted)]'
                      }`}
                    >
                      {composable ? t.builder.tagComposable : t.builder.tagExclusive}
                    </span>
                    <span
                      className={`font-mono text-[11px] px-1.5 py-0.2 rounded tabular-nums ${
                        !composable && (factorInfo?.selectedCount ?? 0) === 0
                          ? 'bg-rose-100 text-rose-700'
                          : active
                            ? 'bg-black/20 text-white'
                            : 'bg-slate-200/80 dark:bg-slate-700 text-[var(--pb-text)]'
                      }`}
                    >
                      {badgeNum}
                    </span>
                  </button>
                );
              })}
            </div>

            {/* Helper Hint */}
            <div className="text-[12.5px] text-[var(--pb-text-muted)] px-3 py-2 rounded-lg bg-[var(--pb-surface-2)] border border-[var(--pb-border)]">
              {pickerDock === 'model' && bySlotActive
                ? t.builder.pickerHintBySlot
                : !isComposableDock(pickerDock)
                  ? t.builder.pickerHintExclusive
                  : activeComposableCfg?.mode === 'variants'
                    ? t.builder.pickerHintVariants
                    : t.builder.pickerHintMountAblate}
            </div>

            {/* Variants Bar */}
            {isComposableDock(pickerDock) &&
              activeComposableCfg &&
              activeComposableCfg.mode === 'variants' && (
                <div className="rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] p-3 space-y-2.5">
                  <div className="flex flex-wrap items-center gap-2">
                    {activeComposableCfg.variants.map((v, idx) => {
                      const isCur = idx === activeVarIdx;
                      return (
                        <div
                          key={v.id}
                          className={`inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1 text-[12px] font-semibold transition ${
                            isCur
                              ? 'text-white border-transparent'
                              : 'bg-[var(--pb-surface)] border-[var(--pb-border)] text-[var(--pb-text-secondary)] hover:border-slate-400'
                          }`}
                          style={
                            isCur ? { backgroundColor: DOCK_META[pickerDock].hex } : undefined
                          }
                        >
                          <button
                            onClick={() =>
                              setActiveVariantIdxByDock((prev) => ({
                                ...prev,
                                [pickerDock]: idx,
                              }))
                            }
                            className="cursor-pointer inline-flex items-center gap-1.5"
                          >
                            <GitBranch className="w-3 h-3" />
                            <span>{v.name}</span>
                            <span className="font-mono text-[11px] opacity-80">
                              ({v.items.length})
                            </span>
                          </button>
                          {activeComposableCfg.variants.length > 1 && (
                            <button
                              onClick={() => deleteVariant(pickerDock, idx)}
                              className={`ml-0.5 p-0.5 rounded hover:bg-black/15 cursor-pointer ${
                                isCur ? 'text-white/90' : 'text-slate-400 hover:text-rose-600'
                              }`}
                            >
                              <X className="w-3 h-3" />
                            </button>
                          )}
                        </div>
                      );
                    })}

                    <button
                      onClick={() => addVariant(pickerDock)}
                      className="inline-flex items-center gap-1 px-2.5 py-1 rounded-md border border-dashed border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[12px] font-semibold text-blue-700 dark:text-blue-400 cursor-pointer"
                    >
                      <Plus className="w-3.5 h-3.5" />
                      {t.builder.addVariant}
                    </button>
                  </div>

                  {activeVariant && (
                    <div className="flex flex-wrap items-center gap-2.5 pt-2 border-t border-[var(--pb-border)]">
                      <input
                        value={activeVariant.name}
                        onChange={(e) => renameVariant(pickerDock, activeVarIdx, e.target.value)}
                        className="px-2.5 py-1 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[12.5px] font-semibold w-52 focus:outline-none focus:border-blue-600"
                      />
                      <span className="text-[12px] text-[var(--pb-text-muted)]">
                        {activeVariant.items.length === 0
                          ? t.builder.variantEmptyHint
                          : `${t.builder.variantItemsLabel}: ${activeVariant.items.join(' + ')}`}
                      </span>
                    </div>
                  )}
                </div>
              )}

            {/* Model By-Role Allocator OR Standard Dock Picker (Search + Groups + Tags + Compact/Card) */}
            {pickerDock === 'model' && bySlotActive ? (
              <div className="space-y-3">
                {declaredModelSlots.map((slotDef) => {
                  const selectedIds = config.model_slots?.[slotDef.slot] ?? [];
                  const isPrimary = slotDef.slot === 'primary';
                  const inherits = !isPrimary && selectedIds.length === 0;
                  const baseModels = catalog.model.filter((a) => !getModelRoleMap(a));

                  return (
                    <div
                      key={slotDef.slot}
                      className="rounded-xl border border-indigo-200 dark:border-indigo-800/80 bg-indigo-50/35 dark:bg-indigo-950/20 p-3.5 space-y-2.5"
                    >
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="text-[13.5px] font-bold text-indigo-900 dark:text-indigo-200">
                            {slotDef.label}
                          </span>
                          <code className="font-mono text-[11px] px-1.5 py-0.5 rounded bg-white dark:bg-slate-900 border border-indigo-200 dark:border-indigo-800 text-indigo-700 dark:text-indigo-300">
                            {slotDef.slot}
                          </code>
                          {slotDef.env_var && (
                            <code className="font-mono text-[11px] text-[var(--pb-text-muted)]">
                              {slotDef.env_var}
                            </code>
                          )}
                        </div>

                        <div>
                          {isPrimary && selectedIds.length === 0 ? (
                            <span className="font-mono text-[11px] font-semibold px-2 py-0.5 rounded bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border border-rose-200 dark:border-rose-800">
                              {t.builder.selectAtLeastOnePrimary}
                            </span>
                          ) : inherits ? (
                            <span className="font-mono text-[11.5px] font-medium px-2 py-0.5 rounded bg-white dark:bg-slate-900 text-[var(--pb-text-muted)] border border-[var(--pb-border)]">
                              {t.builder.inheritsPrimary} (×1)
                            </span>
                          ) : (
                            <span className="font-mono text-[11.5px] font-semibold px-2 py-0.5 rounded bg-indigo-600 text-white tabular-nums">
                              ×{selectedIds.length}
                            </span>
                          )}
                        </div>
                      </div>

                      <div className="flex flex-wrap gap-2">
                        {baseModels.map((mAsset) => {
                          const picked = selectedIds.includes(mAsset.id);
                          return (
                            <button
                              key={mAsset.id}
                              type="button"
                              onClick={() => toggleModelInSlot(slotDef.slot, mAsset.id)}
                              className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border text-[12.5px] font-medium transition cursor-pointer ${
                                picked
                                  ? 'bg-[#EEF2FF] dark:bg-indigo-500/22 border-indigo-600 dark:border-indigo-400 text-indigo-950 dark:text-indigo-100 font-semibold'
                                  : 'bg-white dark:bg-[#111827] border-slate-200 dark:border-slate-700 text-[var(--pb-text-secondary)] hover:border-indigo-400'
                              }`}
                            >
                              <span
                                className={`inline-flex items-center justify-center w-4 h-4 rounded border ${
                                  picked
                                    ? 'bg-indigo-600 border-indigo-600 text-white'
                                    : 'border-slate-300 dark:border-slate-600 bg-white dark:bg-slate-900'
                                }`}
                              >
                                {picked && <Check className="w-3 h-3 stroke-[2.8]" />}
                              </span>
                              <span>{mAsset.name}</span>
                              <span className="font-mono text-[11px] text-[var(--pb-text-muted)]">
                                {mAsset.id}
                              </span>
                            </button>
                          );
                        })}
                      </div>
                    </div>
                  );
                })}
              </div>
            ) : (
              <div className="space-y-3">
                {/* Search + Count + Batch Select + Compact/Card Toggle */}
                <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-2.5 space-y-2">
                  <div className="flex flex-wrap items-center gap-2">
                    <div className="relative flex-1 min-w-[180px]">
                      <Search className="w-3.5 h-3.5 text-[var(--pb-text-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
                      <input
                        type="text"
                        value={pickerSearch}
                        onChange={(e) => setPickerSearch(e.target.value)}
                        placeholder={t.builder.searchPlaceholder}
                        className="w-full pl-8 pr-7 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
                      />
                      {pickerSearch && (
                        <button
                          type="button"
                          onClick={() => setPickerSearch('')}
                          className="absolute right-2 top-1/2 -translate-y-1/2 text-[var(--pb-text-muted)] hover:text-[var(--pb-text)] cursor-pointer"
                        >
                          <X className="w-3.5 h-3.5" />
                        </button>
                      )}
                    </div>

                    <span className="font-mono text-[11.5px] px-2 py-1 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[var(--pb-text-secondary)] tabular-nums shrink-0">
                      {filteredPickerAssets.length} / {currentDockAssets.length}
                    </span>

                    <button
                      type="button"
                      disabled={filteredPickerAssets.length === 0}
                      onClick={() => applyFilteredBatch(true)}
                      className="px-2 py-1 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[11.5px] font-semibold text-blue-700 dark:text-blue-400 disabled:opacity-40 cursor-pointer shrink-0"
                    >
                      {t.builder.selectAllFiltered}
                    </button>
                    <button
                      type="button"
                      disabled={filteredPickerAssets.length === 0}
                      onClick={() => applyFilteredBatch(false)}
                      className="px-2 py-1 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-rose-400 text-[11.5px] font-semibold text-[var(--pb-text-secondary)] hover:text-rose-600 disabled:opacity-40 cursor-pointer shrink-0"
                    >
                      {t.builder.clearFiltered}
                    </button>

                    <div className="inline-flex items-center rounded-md p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] shrink-0">
                      <button
                        type="button"
                        onClick={() =>
                          setPickerViewModeByDock((prev) => ({
                            ...prev,
                            [pickerDock]: 'compact',
                          }))
                        }
                        className={`inline-flex items-center gap-1 px-2 py-0.5 rounded text-[11px] font-semibold transition cursor-pointer ${
                          effectivePickerViewMode === 'compact'
                            ? 'bg-blue-600 text-white'
                            : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                        }`}
                      >
                        <List className="w-3 h-3" />
                        {t.builder.viewCompact}
                      </button>
                      <button
                        type="button"
                        onClick={() =>
                          setPickerViewModeByDock((prev) => ({
                            ...prev,
                            [pickerDock]: 'cards',
                          }))
                        }
                        className={`inline-flex items-center gap-1 px-2 py-0.5 rounded text-[11px] font-semibold transition cursor-pointer ${
                          effectivePickerViewMode === 'cards'
                            ? 'bg-blue-600 text-white'
                            : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                        }`}
                      >
                        <LayoutGrid className="w-3 h-3" />
                        {t.builder.viewCards}
                      </button>
                    </div>
                  </div>

                  {/* Prism-Managed Free Benchmark Groups */}
                  {pickerDock === 'benchmark' && (
                    <div className="pt-2 border-t border-[var(--pb-border)] space-y-1.5">
                      <div className="flex flex-wrap items-center justify-between gap-2 text-[11px] text-[var(--pb-text-muted)]">
                        <span className="font-semibold text-[var(--pb-text-secondary)]">
                          {t.groups.sectionTitle}
                        </span>
                        <div className="flex flex-wrap items-center gap-1.5">
                          {config.sweep.benchmark.length > 0 && (
                            <button
                              type="button"
                              onClick={() => {
                                setEditingGroup(null);
                                setModalInitialTaskIds(config.sweep.benchmark);
                                setGroupModalOpen(true);
                              }}
                              className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md border border-sky-300 dark:border-sky-700 bg-sky-50 dark:bg-sky-950/50 hover:bg-sky-100 text-[11px] font-semibold text-sky-700 dark:text-sky-300 cursor-pointer"
                            >
                              <BookmarkPlus className="w-3 h-3" />
                              {t.groups.saveSelectedAsGroup} ({config.sweep.benchmark.length})
                            </button>
                          )}
                          <button
                            type="button"
                            onClick={() => {
                              setEditingGroup(null);
                              setModalInitialTaskIds(undefined);
                              setGroupModalOpen(true);
                            }}
                            className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md border border-dashed border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-sky-500 text-[11px] font-semibold text-sky-700 dark:text-sky-400 cursor-pointer"
                          >
                            <Plus className="w-3 h-3" />
                            {t.groups.newGroup}
                          </button>
                        </div>
                      </div>

                      {benchmarkGroups.length === 0 ? (
                        <div className="text-[11.5px] text-[var(--pb-text-muted)]">
                          {t.groups.noGroupsYet}
                        </div>
                      ) : (
                        <div className="flex flex-wrap gap-1.5">
                          {benchmarkGroups.map((grp) => {
                            const validIds = grp.task_ids.filter((id) => validBenchIdSet.has(id));
                            const selectedCount = validIds.filter((id) =>
                              config.sweep.benchmark.includes(id)
                            ).length;
                            const allSel =
                              validIds.length > 0 && selectedCount === validIds.length;
                            const partialSel = selectedCount > 0 && !allSel;

                            return (
                              <div
                                key={grp.id}
                                className={`inline-flex items-center rounded-md border text-[11.5px] font-semibold transition ${
                                  allSel
                                    ? 'bg-sky-600 border-sky-600 text-white'
                                    : partialSel
                                      ? 'bg-sky-50 dark:bg-sky-950/60 border-sky-400 text-sky-800 dark:text-sky-200'
                                      : 'bg-[var(--pb-surface)] border-[var(--pb-border)] text-[var(--pb-text-secondary)] hover:border-sky-400'
                                }`}
                              >
                                <button
                                  type="button"
                                  title={grp.description || grp.name}
                                  disabled={validIds.length === 0}
                                  onClick={() => toggleBenchmarkGroup(validIds)}
                                  className="inline-flex items-center gap-1.5 pl-2.5 pr-1.5 py-1 disabled:opacity-50 cursor-pointer"
                                >
                                  <span>{grp.name}</span>
                                  <span
                                    className={`font-mono text-[10.5px] px-1 py-0.2 rounded tabular-nums ${
                                      allSel
                                        ? 'bg-white/20 text-white'
                                        : partialSel
                                          ? 'bg-sky-200/70 dark:bg-sky-800 text-sky-900 dark:text-sky-100'
                                          : 'bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)]'
                                    }`}
                                  >
                                    {allSel
                                      ? `✓ ${selectedCount}/${validIds.length}`
                                      : partialSel
                                        ? `${selectedCount}/${validIds.length}`
                                        : `+${validIds.length}`}
                                  </span>
                                </button>
                                <button
                                  type="button"
                                  title={t.groups.editGroup}
                                  onClick={(e) => {
                                    e.stopPropagation();
                                    setEditingGroup(grp);
                                    setModalInitialTaskIds(undefined);
                                    setGroupModalOpen(true);
                                  }}
                                  className={`pr-1.5 pl-0.5 py-1 cursor-pointer transition ${
                                    allSel
                                      ? 'text-white/80 hover:text-white'
                                      : 'text-[var(--pb-text-muted)] hover:text-blue-600'
                                  }`}
                                >
                                  <Pencil className="w-3 h-3" />
                                </button>
                              </div>
                            );
                          })}
                        </div>
                      )}
                    </div>
                  )}

                  {/* Tag Filter Chips */}
                  {pickerTagCounts.length > 0 && (
                    <div className="flex flex-wrap items-center gap-1.5 pt-2 border-t border-[var(--pb-border)]">
                      <button
                        type="button"
                        onClick={() => setPickerTag(null)}
                        className={`px-2 py-0.5 rounded font-mono text-[11px] border transition cursor-pointer ${
                          pickerTag === null
                            ? 'bg-blue-600 border-blue-600 text-white font-semibold'
                            : 'bg-[var(--pb-surface)] border-[var(--pb-border)] text-[var(--pb-text-muted)] hover:border-slate-400'
                        }`}
                      >
                        {t.builder.allTags}
                      </button>
                      {pickerTagCounts.slice(0, 14).map(({ tag, count }) => {
                        const active = pickerTag === tag;
                        return (
                          <button
                            key={tag}
                            type="button"
                            onClick={() => setPickerTag(active ? null : tag)}
                            className={`px-2 py-0.5 rounded font-mono text-[11px] border transition cursor-pointer ${
                              active
                                ? 'bg-blue-600 border-blue-600 text-white font-semibold'
                                : 'bg-[var(--pb-surface)] border-[var(--pb-border)] text-[var(--pb-text-secondary)] hover:border-blue-400'
                            }`}
                          >
                            {tag} <span className="opacity-70">{count}</span>
                          </button>
                        );
                      })}
                    </div>
                  )}
                </div>

                {/* Picker Body: Compact 2-Col Split OR Bounded Card Grid */}
                {filteredPickerAssets.length === 0 ? (
                  <div className="rounded-xl border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-8 text-center text-[13px] text-[var(--pb-text-muted)]">
                    {t.builder.noMatchingCards}
                  </div>
                ) : effectivePickerViewMode === 'compact' ? (
                  <div className="grid grid-cols-1 lg:grid-cols-12 gap-3 items-start">
                    {/* Compact Left: Single-Line Rows */}
                    <div className="lg:col-span-7 max-h-[440px] overflow-y-auto rounded-xl border border-[var(--pb-border)] bg-[var(--pb-surface)] p-1.5 space-y-1">
                      {filteredPickerAssets.map((asset) => {
                        const dockMeta = DOCK_META[pickerDock];
                        const isFocused = focusedPickerAsset?.id === asset.id;

                        let selState: SelectionState = 'unselected';
                        if (!isComposableDock(pickerDock)) {
                          selState = config.sweep[pickerDock].includes(asset.id)
                            ? 'mounted'
                            : 'unselected';
                        } else {
                          const cfg = config.compose[pickerDock];
                          if (cfg.mode === 'variants') {
                            selState = activeVariant?.items.includes(asset.id)
                              ? 'mounted'
                              : 'unselected';
                          } else if (cfg.ablate.includes(asset.id)) {
                            selState = 'ablated';
                          } else if (cfg.mount.includes(asset.id)) {
                            selState = 'mounted';
                          }
                        }

                        const handleRowToggle = () => {
                          setFocusedAssetIdByDock((prev) => ({
                            ...prev,
                            [pickerDock]: asset.id,
                          }));
                          if (!isComposableDock(pickerDock)) {
                            toggleExclusiveAsset(pickerDock, asset.id);
                          } else {
                            handleComposableCardClick(pickerDock, asset.id);
                          }
                        };

                        return (
                          <div
                            key={asset.id}
                            onMouseEnter={() =>
                              setFocusedAssetIdByDock((prev) => ({
                                ...prev,
                                [pickerDock]: asset.id,
                              }))
                            }
                            className={`h-[36px] px-2.5 rounded-md border flex items-center gap-2 transition ${
                              selState === 'ablated'
                                ? 'border-amber-500 bg-amber-50/80 dark:bg-amber-950/35'
                                : selState === 'mounted'
                                  ? dockMeta.compactSelectedClass
                                  : isFocused
                                    ? 'border-transparent bg-[var(--pb-surface-2)]'
                                    : 'border-transparent bg-transparent hover:bg-[var(--pb-surface-2)]'
                            } ${isFocused ? 'ring-1 ring-inset ring-blue-400/70' : ''}`}
                          >
                            <button
                              type="button"
                              onClick={handleRowToggle}
                              className="flex items-center gap-2 flex-1 min-w-0 text-left cursor-pointer"
                            >
                              <span
                                className={`inline-flex items-center justify-center w-4 h-4 rounded border shrink-0 transition ${
                                  selState === 'ablated'
                                    ? 'bg-amber-500 border-amber-500 text-white'
                                    : selState === 'mounted'
                                      ? 'text-white border-transparent'
                                      : 'border-slate-300 dark:border-slate-600 bg-white dark:bg-slate-900'
                                }`}
                                style={
                                  selState === 'mounted'
                                    ? { backgroundColor: dockMeta.hex }
                                    : undefined
                                }
                              >
                                {selState === 'mounted' && (
                                  <Check className="w-2.5 h-2.5 stroke-[3]" />
                                )}
                                {selState === 'ablated' && (
                                  <span className="font-mono text-[10px] font-bold leading-none">
                                    ±
                                  </span>
                                )}
                              </span>
                              <span className="text-[12.5px] font-semibold text-[var(--pb-text)] truncate min-w-0 flex-1">
                                {asset.name}
                              </span>
                              <span className="font-mono text-[10.5px] text-[var(--pb-text-muted)] truncate max-w-[165px] shrink-0">
                                {asset.id}
                              </span>
                            </button>

                            {isComposableDock(pickerDock) &&
                              activeComposableCfg?.mode === 'mount_ablate' &&
                              selState !== 'unselected' && (
                                <button
                                  type="button"
                                  title={
                                    selState === 'ablated'
                                      ? t.builder.btnSetMounted
                                      : t.builder.btnSetAblate
                                  }
                                  onClick={(e) => {
                                    e.stopPropagation();
                                    toggleMountVsAblate(pickerDock, asset.id);
                                  }}
                                  className="px-1.5 py-0.5 rounded text-[10px] font-mono font-bold border bg-white dark:bg-slate-900 cursor-pointer shrink-0"
                                  style={{
                                    borderColor: dockMeta.hex,
                                    color: dockMeta.hex,
                                  }}
                                >
                                  {selState === 'ablated' ? '±' : '×1'}
                                </button>
                              )}
                          </div>
                        );
                      })}
                    </div>

                    {/* Compact Right: Live Detail Inspector */}
                    <div className="lg:col-span-5 max-h-[440px] overflow-y-auto rounded-xl border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3.5">
                      <PickerAssetDetailPane
                        asset={focusedPickerAsset}
                        dock={pickerDock}
                        selectionState={(() => {
                          if (!focusedPickerAsset) return 'unselected';
                          if (!isComposableDock(pickerDock)) {
                            return config.sweep[pickerDock].includes(focusedPickerAsset.id)
                              ? 'mounted'
                              : 'unselected';
                          }
                          const cfg = config.compose[pickerDock];
                          if (cfg.mode === 'variants') {
                            return activeVariant?.items.includes(focusedPickerAsset.id)
                              ? 'mounted'
                              : 'unselected';
                          }
                          if (cfg.ablate.includes(focusedPickerAsset.id)) return 'ablated';
                          if (cfg.mount.includes(focusedPickerAsset.id)) return 'mounted';
                          return 'unselected';
                        })()}
                        isMountAblate={
                          isComposableDock(pickerDock) &&
                          activeComposableCfg?.mode === 'mount_ablate'
                        }
                        onToggleSelect={() => {
                          if (!focusedPickerAsset) return;
                          if (!isComposableDock(pickerDock)) {
                            toggleExclusiveAsset(pickerDock, focusedPickerAsset.id);
                          } else {
                            handleComposableCardClick(pickerDock, focusedPickerAsset.id);
                          }
                        }}
                        onToggleAblate={() => {
                          if (!focusedPickerAsset || !isComposableDock(pickerDock)) return;
                          toggleMountVsAblate(pickerDock, focusedPickerAsset.id);
                        }}
                      />
                    </div>
                  </div>
                ) : (
                  <div className="max-h-[460px] overflow-y-auto pr-1 grid grid-cols-1 md:grid-cols-2 gap-3">
                    {filteredPickerAssets.map((asset) => {
                      if (!isComposableDock(pickerDock)) {
                        const isSelected = config.sweep[pickerDock].includes(asset.id);
                        return (
                          <ContainerBlock
                            key={asset.id}
                            kind={pickerDock}
                            id={asset.id}
                            name={asset.name}
                            subtitle={asset.description}
                            sha256={asset.sha256}
                            selectionState={isSelected ? 'mounted' : 'unselected'}
                            selectable
                            statusLabel={isSelected ? t.builder.dockedTag : t.builder.inYardTag}
                            statusTone={isSelected ? 'spectral' : 'neutral'}
                            badges={(asset.tags ?? [])
                              .slice(0, 3)
                              .map((tg) => ({ label: tg, tone: 'neutral' as const }))}
                            onClick={() => toggleExclusiveAsset(pickerDock, asset.id)}
                          />
                        );
                      }

                      const cfg = config.compose[pickerDock];
                      if (cfg.mode === 'variants') {
                        const inVar = activeVariant?.items.includes(asset.id) ?? false;
                        return (
                          <ContainerBlock
                            key={asset.id}
                            kind={pickerDock}
                            id={asset.id}
                            name={asset.name}
                            subtitle={asset.description}
                            sha256={asset.sha256}
                            selectionState={inVar ? 'mounted' : 'unselected'}
                            selectable
                            statusLabel={inVar ? t.builder.mountedTag : t.builder.inYardTag}
                            statusTone={inVar ? 'spectral' : 'neutral'}
                            onClick={() => handleComposableCardClick(pickerDock, asset.id)}
                          />
                        );
                      }

                      const isMounted = cfg.mount.includes(asset.id);
                      const isAblated = cfg.ablate.includes(asset.id);
                      const selState: SelectionState = isAblated
                        ? 'ablated'
                        : isMounted
                          ? 'mounted'
                          : 'unselected';
                      const statusText = isAblated
                        ? t.builder.ablatedTag
                        : isMounted
                          ? t.builder.mountedTag
                          : t.builder.inYardTag;

                      return (
                        <ContainerBlock
                          key={asset.id}
                          kind={pickerDock}
                          id={asset.id}
                          name={asset.name}
                          subtitle={asset.description}
                          sha256={asset.sha256}
                          selectionState={selState}
                          selectable
                          statusLabel={statusText}
                          statusTone={selState === 'unselected' ? 'neutral' : 'spectral'}
                          onClick={() => handleComposableCardClick(pickerDock, asset.id)}
                          footerSlot={
                            selState !== 'unselected' ? (
                              <div className="flex items-center justify-between gap-2">
                                <span className="font-mono text-[11px] text-[var(--pb-text-muted)]">
                                  {isAblated ? 'off / on (×2)' : 'stacked (×1)'}
                                </span>
                                <button
                                  type="button"
                                  onClick={() => toggleMountVsAblate(pickerDock, asset.id)}
                                  className="px-2.5 py-1 rounded-md text-[11.5px] font-semibold border transition cursor-pointer bg-white dark:bg-slate-900 hover:bg-slate-50 dark:hover:bg-slate-800"
                                  style={{
                                    borderColor: DOCK_META[pickerDock].hex,
                                    color: DOCK_META[pickerDock].hex,
                                  }}
                                >
                                  {isAblated ? t.builder.btnSetMounted : t.builder.btnSetAblate}
                                </button>
                              </div>
                            ) : undefined
                          }
                        />
                      );
                    })}
                  </div>
                )}
              </div>
            )}

            {/* 4 Independent Anti-Contamination Switches + rule | llm Engine & reviewer_llm */}
            {pickerDock === 'net_profile' && hasFilteredEgress && (
              <div className="pt-3 border-t border-[var(--pb-border)] space-y-3">
                <div className="text-[12.5px] font-bold text-rose-800 dark:text-rose-300">
                  {t.builder.netModulesTitle}
                </div>
                <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
                  {(
                    [
                      'domain_url_filter',
                      'time_cutoff',
                      'content_guard',
                      'snapshot_cache',
                    ] as const
                  ).map((sw) => {
                    const on = effectiveNetModules[sw];
                    const copy = t.catalog.netSwitches[sw];
                    const hasEngine = sw === 'time_cutoff' || sw === 'content_guard';
                    const engineField =
                      sw === 'time_cutoff' ? 'time_cutoff_engine' : 'content_guard_engine';
                    const currentEngine =
                      sw === 'time_cutoff'
                        ? effectiveNetModules.time_cutoff_engine
                        : effectiveNetModules.content_guard_engine;

                    return (
                      <div
                        key={sw}
                        className={`rounded-lg border p-3 transition space-y-2 ${
                          on
                            ? 'border-rose-500 bg-[#FFF1F2] dark:bg-rose-500/16'
                            : 'border-[var(--pb-border)] bg-white dark:bg-[#111827] hover:border-rose-300'
                        }`}
                      >
                        <button
                          type="button"
                          onClick={() => toggleBuilderNetModule(sw)}
                          className="w-full text-left cursor-pointer"
                        >
                          <div className="flex items-center justify-between gap-2">
                            <span className="text-[12.5px] font-semibold text-[var(--pb-text)]">
                              {copy.label}
                            </span>
                            <span
                              className={`inline-flex items-center w-9 h-5 rounded-full p-0.5 transition shrink-0 ${
                                on
                                  ? 'bg-rose-600 justify-end'
                                  : 'bg-slate-300 dark:bg-slate-600 justify-start'
                              }`}
                            >
                              <span className="w-4 h-4 rounded-full bg-white" />
                            </span>
                          </div>
                          <p className="text-[11.5px] text-[var(--pb-text-muted)] mt-1 leading-relaxed">
                            {copy.desc}
                          </p>
                        </button>

                        {/* Inline 2-option engine toggle (rule | llm ONLY — never hybrid) */}
                        {hasEngine && on && (
                          <div className="pt-2 border-t border-rose-200/80 dark:border-rose-800/70 flex items-center justify-between gap-2">
                            <div className="inline-flex items-center rounded-md p-0.5 border border-rose-200 dark:border-rose-800 bg-white dark:bg-slate-900">
                              <button
                                type="button"
                                onClick={() => setModuleEngine(engineField, 'rule')}
                                className={`px-2 py-0.5 rounded text-[11px] font-semibold cursor-pointer transition ${
                                  currentEngine === 'rule'
                                    ? 'bg-rose-600 text-white'
                                    : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                                }`}
                              >
                                {t.builder.engineRule}
                              </button>
                              <button
                                type="button"
                                onClick={() => setModuleEngine(engineField, 'llm')}
                                className={`px-2 py-0.5 rounded text-[11px] font-semibold cursor-pointer transition ${
                                  currentEngine === 'llm'
                                    ? 'bg-rose-600 text-white'
                                    : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                                }`}
                              >
                                {t.builder.engineLlm}
                              </button>
                            </div>
                          </div>
                        )}
                      </div>
                    );
                  })}
                </div>

                {/* Reviewer LLM Picker when either time_cutoff or content_guard uses llm */}
                {usesReviewerLLM && (
                  <div className="rounded-lg border border-indigo-200 dark:border-indigo-800 bg-indigo-50/50 dark:bg-indigo-950/30 p-3 flex flex-wrap items-center justify-between gap-3">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="text-[12px] font-bold text-indigo-800 dark:text-indigo-300">
                        {t.builder.reviewerModelLabel}:
                      </span>
                      <select
                        value={
                          effectiveNetModules.reviewer_llm?.model_asset_id ||
                          catalog.model[0]?.id ||
                          ''
                        }
                        onChange={(e) => {
                          const mid = e.target.value;
                          updateNetModules({
                            reviewer_llm: {
                              model_asset_id: mid,
                              model: mid,
                              reasoning_effort:
                                effectiveNetModules.reviewer_disable_thinking === false
                                  ? ''
                                  : 'none',
                            },
                          });
                        }}
                        className="px-2.5 py-1 rounded-md border border-indigo-300 dark:border-indigo-700 bg-white dark:bg-slate-900 font-mono text-[12px] cursor-pointer"
                      >
                        {catalog.model.map((m) => (
                          <option key={m.id} value={m.id}>
                            {m.name} ({m.id})
                          </option>
                        ))}
                      </select>
                    </div>

                    <label className="inline-flex items-center gap-2 text-[12px] font-medium text-[var(--pb-text-secondary)] cursor-pointer select-none">
                      <input
                        type="checkbox"
                        checked={effectiveNetModules.reviewer_disable_thinking !== false}
                        onChange={(e) =>
                          updateNetModules({
                            reviewer_disable_thinking: e.target.checked,
                          })
                        }
                        className="rounded border-indigo-400 text-indigo-600 focus:ring-indigo-500"
                      />
                      <span>{t.builder.reviewerDisableThinking}</span>
                    </label>
                  </div>
                )}
              </div>
            )}
          </div>

          {/* Exclude Rules & Hard Budget (stacked vertically for comfortable input width) */}
          <div className="space-y-4">
            <div className="surface-card rounded-xl p-4 space-y-3">
              <div className="flex items-center gap-2 text-[13px] font-bold">
                <Shield className="w-4 h-4 text-blue-600 dark:text-blue-400" />
                {t.builder.excludeTitle} ({config.exclude.length})
              </div>

              <div className="space-y-2">
                {config.exclude.map((rule, idx) => (
                  <div
                    key={idx}
                    className="flex items-center justify-between gap-2 px-3 py-2 rounded-lg bg-[var(--pb-surface-2)] border border-[var(--pb-border)] font-mono text-[11.5px]"
                  >
                    <span className="break-all">
                      {Object.entries(rule)
                        .map(([k, v]) => `${k}=${v}`)
                        .join(' ∧ ')}
                    </span>
                    <button
                      onClick={() => removeExcludeRule(idx)}
                      className="text-rose-600 hover:text-rose-500 cursor-pointer shrink-0"
                    >
                      <Trash2 className="w-4 h-4" />
                    </button>
                  </div>
                ))}
                {config.exclude.length === 0 && (
                  <div className="text-[12.5px] text-[var(--pb-text-muted)]">
                    {t.builder.fullCartesian}
                  </div>
                )}
              </div>

              <div className="pt-2.5 border-t border-[var(--pb-border)] space-y-2">
                <div className="grid grid-cols-2 gap-2">
                  <select
                    value={exAxisA}
                    onChange={(e) => {
                      const k = e.target.value as DockKind;
                      setExAxisA(k);
                      setExValA(catalog[k]?.[0]?.id ?? '');
                    }}
                    className="px-2 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
                  >
                    {DOCK_ORDER.map((k) => (
                      <option key={k} value={k}>
                        {k}
                      </option>
                    ))}
                  </select>
                  <select
                    value={effectiveExValA}
                    onChange={(e) => setExValA(e.target.value)}
                    className="px-2 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
                  >
                    {(catalog[exAxisA] ?? []).map((a) => (
                      <option key={a.id} value={a.id}>
                        {a.id}
                      </option>
                    ))}
                  </select>
                </div>
                <div className="grid grid-cols-2 gap-2">
                  <select
                    value={exAxisB}
                    onChange={(e) => {
                      const k = e.target.value as DockKind;
                      setExAxisB(k);
                      setExValB(catalog[k]?.[0]?.id ?? '');
                    }}
                    className="px-2 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
                  >
                    {DOCK_ORDER.map((k) => (
                      <option key={k} value={k}>
                        {k}
                      </option>
                    ))}
                  </select>
                  <select
                    value={effectiveExValB}
                    onChange={(e) => setExValB(e.target.value)}
                    className="px-2 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
                  >
                    {(catalog[exAxisB] ?? []).map((a) => (
                      <option key={a.id} value={a.id}>
                        {a.id}
                      </option>
                    ))}
                  </select>
                </div>
                <button
                  onClick={addExcludeRule}
                  className="w-full inline-flex items-center justify-center gap-1.5 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] hover:border-blue-500 text-[12.5px] font-semibold cursor-pointer"
                >
                  <Plus className="w-4 h-4" />
                  {t.builder.btnAddExclude}
                </button>
              </div>
            </div>

            <div className="surface-card rounded-xl p-4 space-y-4">
              <div className="flex items-center gap-2 text-[13px] font-bold">
                <Sliders className="w-4 h-4 text-blue-600 dark:text-blue-400" />
                {t.builder.budgetTitle}
              </div>

              {/* Tier 1: Per-Trial Budget */}
              <div className="space-y-2.5">
                <div className="text-[12px] font-semibold text-blue-700 dark:text-blue-400">
                  {t.builder.trialBudgetTitle}
                </div>
                <div className="grid grid-cols-2 gap-2.5">
                  <div>
                    <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
                      {t.builder.maxTurnsLabel}
                    </label>
                    <NumericInput
                      min={0}
                      value={config.budget.max_turns}
                      zeroMeansUnlimited
                      unlimitedLabel={t.builder.unlimitedBadge}
                      onChange={(v) =>
                        onChangeConfig({
                          ...config,
                          budget: { ...config.budget, max_turns: v },
                        })
                      }
                    />
                  </div>
                  <div>
                    <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
                      {t.builder.maxTokensLabel}
                    </label>
                    <NumericInput
                      min={0}
                      value={config.budget.max_tokens}
                      zeroMeansUnlimited
                      unlimitedLabel={t.builder.unlimitedBadge}
                      onChange={(v) =>
                        onChangeConfig({
                          ...config,
                          budget: { ...config.budget, max_tokens: v },
                        })
                      }
                    />
                  </div>
                  <div>
                    <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
                      {t.builder.maxCostLabel} ({lock.currency})
                    </label>
                    <NumericInput
                      min={0}
                      allowFloat
                      value={config.budget.max_cost}
                      zeroMeansUnlimited
                      unlimitedLabel={t.builder.unlimitedBadge}
                      onChange={(v) =>
                        onChangeConfig({
                          ...config,
                          budget: { ...config.budget, max_cost: v, max_cost_usd: v },
                        })
                      }
                    />
                  </div>
                  <div>
                    <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
                      {t.builder.wallTimeoutLabel}
                    </label>
                    <NumericInput
                      min={0}
                      value={config.budget.wall_timeout_sec}
                      zeroMeansUnlimited
                      unlimitedLabel={t.builder.unlimitedBadge}
                      onChange={(v) =>
                        onChangeConfig({
                          ...config,
                          budget: { ...config.budget, wall_timeout_sec: v },
                        })
                      }
                    />
                  </div>
                </div>

                {/* Token Accounting Toggle */}
                <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
                  <span className="text-[11.5px] text-[var(--pb-text-muted)]">
                    {t.builder.tokenAccountingLabel}
                  </span>
                  <div className="inline-flex items-center rounded-md p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)]">
                    {(
                      [
                        { id: 'total' as TokenAccounting, label: t.builder.accountingTotal },
                        { id: 'billable' as TokenAccounting, label: t.builder.accountingBillable },
                      ]
                    ).map((opt) => (
                      <button
                        key={opt.id}
                        type="button"
                        onClick={() =>
                          onChangeConfig({
                            ...config,
                            budget: { ...config.budget, token_accounting: opt.id },
                          })
                        }
                        className={`px-2 py-0.5 rounded text-[11.5px] font-semibold cursor-pointer transition ${
                          config.budget.token_accounting === opt.id
                            ? 'bg-blue-600 text-white'
                            : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                        }`}
                      >
                        {opt.label}
                      </button>
                    ))}
                  </div>
                </div>
              </div>

              {/* Tier 2: Job Total Budget */}
              <div className="pt-3 border-t border-[var(--pb-border)] space-y-2.5">
                <div className="text-[12px] font-semibold text-slate-700 dark:text-slate-300">
                  {t.builder.jobBudgetTitle}
                </div>
                <div className="grid grid-cols-2 gap-2.5">
                  <div>
                    <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
                      {t.builder.jobMaxTokensLabel}
                    </label>
                    <NumericInput
                      min={0}
                      value={config.job_budget.total_max_tokens}
                      zeroMeansUnlimited
                      unlimitedLabel={t.builder.unlimitedBadge}
                      onChange={(v) =>
                        onChangeConfig({
                          ...config,
                          job_budget: {
                            ...config.job_budget,
                            total_max_tokens: v,
                          },
                        })
                      }
                    />
                  </div>
                  <div>
                    <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
                      {t.builder.jobMaxCostLabel} ({lock.currency})
                    </label>
                    <NumericInput
                      min={0}
                      allowFloat
                      value={config.job_budget.total_max_cost}
                      zeroMeansUnlimited
                      unlimitedLabel={t.builder.unlimitedBadge}
                      onChange={(v) =>
                        onChangeConfig({
                          ...config,
                          job_budget: {
                            ...config.job_budget,
                            total_max_cost: v,
                          },
                        })
                      }
                    />
                  </div>
                </div>
              </div>

              {/* Tier 3: Container Resource Limits */}
              <div className="pt-3 border-t border-[var(--pb-border)] space-y-2.5">
                <div className="text-[12px] font-semibold text-slate-700 dark:text-slate-300">
                  {t.builder.resourcesTitle}
                </div>
                <div className="grid grid-cols-2 gap-2.5">
                  <div>
                    <label className="block text-[11px] text-[var(--pb-text-muted)] mb-1">
                      {t.builder.resourceMemoryLabel}
                    </label>
                    <NumericInput
                      min={0}
                      value={config.resources?.memory_mb ?? 0}
                      zeroMeansUnlimited
                      unlimitedLabel={t.builder.unlimitedBadge}
                      onChange={(v) =>
                        onChangeConfig({
                          ...config,
                          resources: {
                            ...(config.resources ?? {}),
                            memory_mb: v,
                          },
                        })
                      }
                    />
                  </div>
                  <div>
                    <label className="block text-[11px] text-[var(--pb-text-muted)] mb-1">
                      {t.builder.resourceCpusLabel}
                    </label>
                    <NumericInput
                      min={0}
                      allowFloat
                      value={config.resources?.cpus ?? 0}
                      zeroMeansUnlimited
                      unlimitedLabel={t.builder.unlimitedBadge}
                      onChange={(v) =>
                        onChangeConfig({
                          ...config,
                          resources: {
                            ...(config.resources ?? {}),
                            cpus: v,
                          },
                        })
                      }
                    />
                  </div>
                  <div>
                    <label className="block text-[11px] text-[var(--pb-text-muted)] mb-1">
                      {t.builder.resourcePidsLabel}
                    </label>
                    <NumericInput
                      min={0}
                      value={config.resources?.pids_limit ?? 0}
                      zeroMeansUnlimited
                      unlimitedLabel={t.builder.unlimitedBadge}
                      onChange={(v) =>
                        onChangeConfig({
                          ...config,
                          resources: {
                            ...(config.resources ?? {}),
                            pids_limit: v,
                          },
                        })
                      }
                    />
                  </div>
                </div>
              </div>

              {/* Tier 4: Time-Slicing & Pause Preemption */}
              <div className="pt-3 border-t border-[var(--pb-border)] space-y-2.5">
                <div className="text-[12px] font-semibold text-slate-700 dark:text-slate-300">
                  {t.builder.preemptionTitle}
                </div>
                <div className="grid grid-cols-2 gap-2.5">
                  <div>
                    <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
                      {t.builder.timeSliceLabel}
                    </label>
                    <NumericInput
                      min={0}
                      value={config.preemption?.time_slice_sec ?? 0}
                      zeroMeansUnlimited
                      unlimitedLabel={t.builder.unlimitedBadge}
                      onChange={(v) =>
                        onChangeConfig({
                          ...config,
                          preemption: {
                            ...(config.preemption ?? {}),
                            time_slice_sec: v,
                          },
                        })
                      }
                    />
                  </div>
                  <div>
                    <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
                      {t.builder.maxPausedMemoryLabel}
                    </label>
                    <NumericInput
                      min={0}
                      value={config.preemption?.max_paused_memory_mb ?? 0}
                      zeroMeansUnlimited
                      unlimitedLabel={t.builder.unlimitedBadge}
                      onChange={(v) =>
                        onChangeConfig({
                          ...config,
                          preemption: {
                            ...(config.preemption ?? {}),
                            max_paused_memory_mb: v,
                          },
                        })
                      }
                    />
                  </div>
                </div>
                <div className="flex items-center justify-between gap-3 pt-1.5">
                  <label className="flex items-start gap-2 cursor-pointer select-none">
                    <input
                      type="checkbox"
                      className="mt-0.5 h-4 w-4 rounded border-slate-300 text-blue-600 focus:ring-blue-500"
                      checked={Boolean(config.preemption?.auto_retry_errors)}
                      onChange={(e) =>
                        onChangeConfig({
                          ...config,
                          preemption: {
                            ...(config.preemption ?? {}),
                            auto_retry_errors: e.target.checked,
                            max_error_retries: e.target.checked
                              ? (config.preemption?.max_error_retries || 1)
                              : config.preemption?.max_error_retries,
                          },
                        })
                      }
                    />
                    <span className="text-[12px] leading-snug">
                      <span className="font-medium text-slate-700 dark:text-slate-200 block">
                        {t.builder.autoRetryErrorsLabel}
                      </span>
                      <span className="text-[11px] text-[var(--pb-text-muted)]">
                        {t.builder.autoRetryErrorsDesc}
                      </span>
                    </span>
                  </label>
                  {config.preemption?.auto_retry_errors && (
                    <div className="w-28 shrink-0">
                      <label className="block text-[10.5px] text-[var(--pb-text-muted)] mb-0.5">
                        {t.builder.maxErrorRetriesLabel}
                      </label>
                      <NumericInput
                        min={1}
                        max={5}
                        value={config.preemption?.max_error_retries ?? 1}
                        onChange={(v) =>
                          onChangeConfig({
                            ...config,
                            preemption: {
                              ...(config.preemption ?? {}),
                              max_error_retries: Math.max(1, v),
                            },
                          })
                        }
                      />
                    </div>
                  )}
                </div>
              </div>
            </div>
          </div>
        </div>

        {/* RIGHT COLUMN: Bench Assembly + YAML/Lock */}
        <div className="xl:col-span-6 space-y-5">
          <div className="surface-card rounded-xl p-5 blueprint-grid">
            <div className="flex flex-wrap items-center justify-between gap-2 mb-4">
              <div className="flex items-center gap-2">
                <Layers className="w-4 h-4 text-blue-600 dark:text-blue-400" />
                <span className="text-[14.5px] font-bold">{t.builder.rigTitle}</span>
              </div>
              <span className="font-mono text-[11.5px] font-medium px-2.5 py-0.5 rounded bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 border border-blue-200 dark:border-blue-800">
                {t.builder.rigLiveSync}
              </span>
            </div>

            <div className="space-y-4">
              {/* Gateway Layer */}
              <div className="rounded-xl border border-blue-200 dark:border-blue-800 bg-[var(--pb-surface)] p-4 space-y-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-[12.5px] font-bold text-blue-700 dark:text-blue-300">
                    {t.builder.deck1Title}
                  </span>
                  <div className="flex flex-wrap items-center gap-1.5 font-mono text-[11px]">
                    {(['DOM', 'CUT', 'GRD', 'VCR'] as const).map((led) => (
                      <span
                        key={led}
                        className={`inline-flex items-center gap-1 px-2 py-0.5 rounded border ${
                          netLedState[led]
                            ? 'border-rose-300 dark:border-rose-700 bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 font-semibold'
                            : 'border-[var(--pb-border)] text-[var(--pb-text-muted)] opacity-60'
                        }`}
                      >
                        <span
                          className={`w-1.5 h-1.5 rounded-full ${
                            netLedState[led] ? 'bg-rose-600' : 'bg-slate-400'
                          }`}
                        />
                        {led}
                      </span>
                    ))}
                  </div>
                </div>

                <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                  <ModelAssemblySlot
                    assets={selectedModels}
                    allModels={catalog.model}
                    bySlotActive={bySlotActive}
                    declaredSlots={declaredModelSlots}
                    modelSlots={config.model_slots ?? {}}
                    emptyText={`${t.builder.selectPrompt} ${dockLabel('model')}`}
                    stackedPrefix={t.builder.stackedPrefix}
                    onPick={() => setPickerDock('model')}
                  />
                  <NetworkAssemblySlot
                    assets={selectedNets}
                    hasFilteredEgress={hasFilteredEgress}
                    netModules={effectiveNetModules}
                    emptyText={`${t.builder.selectPrompt} ${dockLabel('net_profile')}`}
                    stackedPrefix={t.builder.stackedPrefix}
                    onPick={() => setPickerDock('net_profile')}
                  />
                </div>
              </div>

              <div className="grid grid-cols-2 text-center font-mono text-[11.5px] text-[var(--pb-text-muted)]">
                <span>{t.builder.bridgeTopLeft}</span>
                <span>{t.builder.bridgeTopRight}</span>
              </div>

              {/* Runtime Layer */}
              <div className="rounded-xl border-2 border-dashed border-cyan-300 dark:border-cyan-800 bg-cyan-50/25 dark:bg-cyan-950/15 p-4 space-y-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="inline-flex items-center gap-1.5 text-[12.5px] font-bold text-cyan-800 dark:text-cyan-300">
                    <Lock className="w-3.5 h-3.5" />
                    {t.builder.deck2Title}
                  </span>
                  <span className="font-mono text-[11px] px-2 py-0.5 rounded bg-white dark:bg-slate-900 text-[var(--pb-text-muted)] border border-[var(--pb-border)]">
                    {t.builder.deck2Tag}
                  </span>
                </div>

                <ExclusiveAssemblySlot
                  kind="harness"
                  assets={selectedHarnesses}
                  emptyText={`${t.builder.selectPrompt} ${dockLabel('harness')}`}
                  stackedPrefix={t.builder.stackedPrefix}
                  onPick={() => setPickerDock('harness')}
                />

                <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                  <ComposableAssemblySlot
                    kind="prompt"
                    cfg={config.compose.prompt}
                    catalog={catalog.prompt}
                    onPick={() => setPickerDock('prompt')}
                  />
                  <ComposableAssemblySlot
                    kind="context"
                    cfg={config.compose.context}
                    catalog={catalog.context}
                    onPick={() => setPickerDock('context')}
                  />
                </div>
              </div>

              <div className="grid grid-cols-2 text-center font-mono text-[11.5px] text-[var(--pb-text-muted)]">
                <span>{t.builder.bridgeBotLeft}</span>
                <span>{t.builder.bridgeBotRight}</span>
              </div>

              {/* Execution & Bench Layer */}
              <div className="rounded-xl border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] p-4 space-y-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-[12.5px] font-bold text-[var(--pb-text)]">
                    {t.builder.deck3Title}
                  </span>
                  <span className="font-mono text-[11px] text-[var(--pb-text-muted)]">
                    {t.builder.deck3Tag}
                  </span>
                </div>

                <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                  <ComposableAssemblySlot
                    kind="toolset"
                    cfg={config.compose.toolset}
                    catalog={catalog.toolset}
                    onPick={() => setPickerDock('toolset')}
                  />
                  <ComposableAssemblySlot
                    kind="mcp"
                    cfg={config.compose.mcp}
                    catalog={catalog.mcp}
                    onPick={() => setPickerDock('mcp')}
                  />
                </div>
                <ExclusiveAssemblySlot
                  kind="benchmark"
                  assets={selectedBenchmarks}
                  emptyText={`${t.builder.selectPrompt} ${dockLabel('benchmark')}`}
                  stackedPrefix={t.builder.stackedPrefix}
                  onPick={() => setPickerDock('benchmark')}
                />
              </div>
            </div>
          </div>

          {lock.warnings.length > 0 && (
            <div className="rounded-xl border border-amber-300 dark:border-amber-700 bg-amber-50 dark:bg-amber-950/40 p-3.5 space-y-1.5">
              {lock.warnings.map((w, idx) => (
                <div
                  key={idx}
                  className="flex items-start gap-2 text-[13px] text-amber-900 dark:text-amber-200"
                >
                  <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5 text-amber-600" />
                  <span>{w}</span>
                </div>
              ))}
            </div>
          )}

          {/* Live Synced YAML / manifest.lock.json Viewer */}
          <div className="surface-card rounded-xl overflow-hidden">
            <div className="px-4 py-2.5 border-b border-[var(--pb-border)] flex flex-wrap items-center justify-between gap-2 bg-[var(--pb-surface-2)]">
              <div className="flex items-center gap-2">
                <button
                  onClick={() => setOutputTab('yaml')}
                  className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md font-mono text-[12px] font-semibold cursor-pointer ${
                    outputTab === 'yaml'
                      ? 'bg-blue-600 text-white'
                      : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                  }`}
                >
                  <FileCode className="w-3.5 h-3.5" />
                  experiment.yaml
                </button>
                <button
                  onClick={() => setOutputTab('lock')}
                  className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md font-mono text-[12px] font-semibold cursor-pointer ${
                    outputTab === 'lock'
                      ? 'bg-blue-600 text-white'
                      : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                  }`}
                >
                  <Lock className="w-3.5 h-3.5" />
                  manifest.lock.json
                </button>
              </div>

              <div className="flex items-center gap-2.5">
                {outputTab === 'lock' && (
                  <span className="hidden sm:inline font-mono text-[11.5px] text-[var(--pb-text-muted)]">
                    {lock.lock_sha256.slice(0, 18)}…
                  </span>
                )}
                <button
                  onClick={handleCopy}
                  className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[12px] font-medium cursor-pointer hover:border-blue-500"
                >
                  {copied ? (
                    <Check className="w-3.5 h-3.5 text-emerald-600" />
                  ) : (
                    <Copy className="w-3.5 h-3.5" />
                  )}
                  {copied ? t.builder.copiedBtn : t.builder.copyBtn}
                </button>
              </div>
            </div>

            <pre className="p-4 bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] font-mono text-[12px] leading-relaxed overflow-auto max-h-72">
              {outputTab === 'yaml'
                ? yamlText
                : JSON.stringify(
                    {
                      lock_version: lock.lock_version,
                      lock_sha256: lock.lock_sha256,
                      experiment_name: lock.experiment_name,
                      cartesian_total: lock.cartesian_total,
                      excluded_count: lock.excluded_count,
                      trial_count: lock.trial_count,
                      estimated_max_cost: lock.estimated_max_cost,
                      currency: lock.currency,
                      resolved_asset_digests: lock.resolved_asset_digests,
                      trials_preview: lock.trials.slice(0, 4),
                    },
                    null,
                    2
                  )}
            </pre>
          </div>
        </div>
      </div>

      <BenchmarkGroupModal
        open={groupModalOpen}
        benchmarks={catalog.benchmark ?? []}
        editingGroup={editingGroup}
        initialTaskIds={modalInitialTaskIds}
        onClose={() => setGroupModalOpen(false)}
        onSave={onSaveBenchmarkGroup}
        onDelete={onDeleteBenchmarkGroup}
      />
      <ModelEditorModal
        open={modelModalOpen}
        editingModel={null}
        onClose={() => setModelModalOpen(false)}
        onSave={onSaveModelAsset}
      />
    </div>
  );
};

const ModelAssemblySlot: React.FC<{
  assets: AssetEnvelope[];
  allModels: AssetEnvelope[];
  bySlotActive: boolean;
  declaredSlots: HarnessModelSlot[];
  modelSlots: Record<string, string[]>;
  emptyText: string;
  stackedPrefix: string;
  onPick: () => void;
}> = ({
  assets,
  allModels,
  bySlotActive,
  declaredSlots,
  modelSlots,
  emptyText,
  stackedPrefix,
  onPick,
}) => {
  const { t, dockLabel } = useI18n();

  if (bySlotActive) {
    const primaryIds = modelSlots.primary ?? [];
    if (primaryIds.length === 0) {
      return (
        <button
          onClick={onPick}
          className="w-full rounded-lg border border-dashed border-rose-300 dark:border-rose-700 bg-rose-50/50 dark:bg-rose-950/25 p-3.5 text-center text-[13px] font-medium text-rose-700 dark:text-rose-300 hover:bg-rose-50 transition cursor-pointer"
        >
          + {t.builder.selectAtLeastOnePrimary}
        </button>
      );
    }

    const primaryAsset = allModels.find((a) => a.id === primaryIds[0]);
    const totalFactor = declaredSlots.reduce((acc, s) => {
      const list = modelSlots[s.slot] ?? [];
      if (s.slot === 'primary') return acc * list.length;
      return acc * Math.max(1, list.length);
    }, 1);

    return (
      <ContainerBlock
        kind="model"
        id={primaryAsset?.id ?? primaryIds[0]}
        name={dockLabel('model')}
        sha256={primaryAsset?.sha256}
        variant="deck-slot"
        countLabel={totalFactor > 1 ? `×${totalFactor}` : t.builder.modelModeBySlot}
        locked
        onClick={onPick}
        footerSlot={
          <div className="space-y-1">
            {declaredSlots.map((s) => {
              const list = modelSlots[s.slot] ?? [];
              const valText =
                s.slot !== 'primary' && list.length === 0
                  ? t.builder.inheritsPrimary
                  : list.join(' / ');
              return (
                <div
                  key={s.slot}
                  className="flex items-center justify-between gap-2 font-mono text-[11.5px]"
                >
                  <span className="text-indigo-700 dark:text-indigo-300 font-semibold shrink-0">
                    {s.label}
                  </span>
                  <span className="text-[var(--pb-text-secondary)] truncate">→ {valText}</span>
                </div>
              );
            })}
          </div>
        }
      />
    );
  }

  if (assets.length === 1) {
    const roleMap = getModelRoleMap(assets[0]);
    if (roleMap) {
      return (
        <ContainerBlock
          kind="model"
          id={assets[0].id}
          name={assets[0].name}
          sha256={assets[0].sha256}
          variant="deck-slot"
          locked
          onClick={onPick}
          footerSlot={
            <div className="space-y-1">
              {Object.entries(roleMap).map(([slot, mid]) => (
                <div
                  key={slot}
                  className="flex items-center justify-between gap-2 font-mono text-[11.5px]"
                >
                  <span className="text-indigo-700 dark:text-indigo-300 font-semibold">{slot}</span>
                  <span className="text-[var(--pb-text-secondary)] truncate">→ {mid}</span>
                </div>
              ))}
            </div>
          }
        />
      );
    }
  }

  return (
    <ExclusiveAssemblySlot
      kind="model"
      assets={assets}
      emptyText={emptyText}
      stackedPrefix={stackedPrefix}
      onPick={onPick}
    />
  );
};

const NetworkAssemblySlot: React.FC<{
  assets: AssetEnvelope[];
  hasFilteredEgress: boolean;
  netModules: NetSwitches;
  emptyText: string;
  stackedPrefix: string;
  onPick: () => void;
}> = ({ assets, hasFilteredEgress, netModules, emptyText, stackedPrefix, onPick }) => {
  const { t } = useI18n();
  if (assets.length === 0) {
    return (
      <button
        onClick={onPick}
        className="w-full rounded-lg border border-dashed border-rose-300 dark:border-rose-700 bg-rose-50/50 dark:bg-rose-950/25 p-3.5 text-center text-[13px] font-medium text-rose-700 dark:text-rose-300 hover:bg-rose-50 transition cursor-pointer"
      >
        + {emptyText}
      </button>
    );
  }

  const primary = assets[0];
  const allIds = assets.map((a) => a.id).join(', ');
  const ledItems: Array<{ key: keyof NetSwitches; code: string }> = [
    { key: 'domain_url_filter', code: 'DOM' },
    { key: 'time_cutoff', code: 'CUT' },
    { key: 'content_guard', code: 'GRD' },
    { key: 'snapshot_cache', code: 'VCR' },
  ];

  return (
    <ContainerBlock
      kind="net_profile"
      id={primary.id}
      name={primary.name}
      subtitle={assets.length > 1 ? `${stackedPrefix}: ${allIds}` : primary.id}
      sha256={primary.sha256}
      variant="deck-slot"
      stackCount={assets.length}
      locked
      onClick={onPick}
      footerSlot={
        hasFilteredEgress ? (
          <div className="flex flex-wrap items-center gap-1.5 font-mono text-[10.5px]">
            {ledItems.map(({ key, code }) => {
              const on = netModules[key];
              return (
                <span
                  key={key}
                  title={t.catalog.netSwitches[key].label}
                  className={`inline-flex items-center gap-1 px-1.5 py-0.5 rounded border ${
                    on
                      ? 'border-rose-300 dark:border-rose-700 bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 font-semibold'
                      : 'border-[var(--pb-border)] text-[var(--pb-text-muted)] opacity-55'
                  }`}
                >
                  <span
                    className={`w-1.5 h-1.5 rounded-full ${on ? 'bg-rose-600' : 'bg-slate-400'}`}
                  />
                  {code}
                </span>
              );
            })}
          </div>
        ) : undefined
      }
    />
  );
};

const ExclusiveAssemblySlot: React.FC<{
  kind: ExclusiveDockKind;
  assets: AssetEnvelope[];
  emptyText: string;
  stackedPrefix: string;
  onPick: () => void;
}> = ({ kind, assets, emptyText, stackedPrefix, onPick }) => {
  if (assets.length === 0) {
    return (
      <button
        onClick={onPick}
        className="w-full rounded-lg border border-dashed border-rose-300 dark:border-rose-700 bg-rose-50/50 dark:bg-rose-950/25 p-3.5 text-center text-[13px] font-medium text-rose-700 dark:text-rose-300 hover:bg-rose-50 transition cursor-pointer"
      >
        + {emptyText}
      </button>
    );
  }

  const primary = assets[0];
  const allIds = assets.map((a) => a.id).join(', ');
  return (
    <ContainerBlock
      kind={kind}
      id={primary.id}
      name={primary.name}
      subtitle={assets.length > 1 ? `${stackedPrefix}: ${allIds}` : primary.id}
      sha256={primary.sha256}
      variant="deck-slot"
      stackCount={assets.length}
      locked
      onClick={onPick}
    />
  );
};

const ComposableAssemblySlot: React.FC<{
  kind: ComposableDockKind;
  cfg: ComposableDockConfig;
  catalog: AssetEnvelope[];
  onPick: () => void;
}> = ({ kind, cfg, catalog, onPick }) => {
  const { t, dockLabel } = useI18n();
  const findAsset = (id: string) => catalog.find((a) => a.id === id);

  if (cfg.mode === 'variants') {
    const varNames = cfg.variants.map((v) => v.name).join(' / ');
    const firstId = cfg.variants[0]?.items[0] ?? kind;
    const firstAsset = findAsset(firstId);
    return (
      <ContainerBlock
        kind={kind}
        id={firstAsset?.id ?? kind}
        name={dockLabel(kind)}
        subtitle={varNames || t.builder.defaultEmptyLabel}
        sha256={firstAsset?.sha256}
        variant="deck-slot"
        countLabel={`×${cfg.variants.length} ${t.builder.variantsBadgeSuffix}`}
        locked
        onClick={onPick}
      />
    );
  }

  const mountAssets = cfg.mount.map(findAsset).filter(Boolean) as AssetEnvelope[];
  const ablateAssets = cfg.ablate.map(findAsset).filter(Boolean) as AssetEnvelope[];

  if (mountAssets.length === 0 && ablateAssets.length === 0) {
    return (
      <ContainerBlock
        kind={kind}
        id="default"
        name={dockLabel(kind)}
        subtitle={t.builder.defaultEmptyLabel}
        variant="deck-slot"
        statusLabel="×1"
        statusTone="neutral"
        onClick={onPick}
      />
    );
  }

  const primary = mountAssets[0] ?? ablateAssets[0];
  const factor = 1 << ablateAssets.length;

  let countLabel: string;
  if (ablateAssets.length === 0) {
    countLabel =
      mountAssets.length > 1
        ? `${t.builder.stackedBadge} ${mountAssets.length} ${t.builder.formulaItems} · ×1`
        : `${t.builder.mountedTag} · ×1`;
  } else {
    countLabel =
      mountAssets.length > 0
        ? `${t.builder.ablateSummaryPrefix} ${mountAssets.length} + ±${ablateAssets.length} · ×${factor}`
        : `±${ablateAssets.length} · ×${factor}`;
  }

  const parts: string[] = [];
  if (mountAssets.length > 0) {
    parts.push(mountAssets.map((a) => a.name).join(' + '));
  }
  if (ablateAssets.length > 0) {
    parts.push(`± ${ablateAssets.map((a) => a.name).join(', ')}`);
  }

  return (
    <ContainerBlock
      kind={kind}
      id={primary.id}
      name={mountAssets.length === 1 && ablateAssets.length === 0 ? primary.name : dockLabel(kind)}
      subtitle={parts.join(' | ')}
      sha256={primary.sha256}
      variant="deck-slot"
      countLabel={countLabel}
      selectionState={ablateAssets.length > 0 ? 'ablated' : undefined}
      locked
      onClick={onPick}
    />
  );
};

const PickerAssetDetailPane: React.FC<{
  asset: AssetEnvelope | null;
  dock: DockKind;
  selectionState: SelectionState;
  isMountAblate: boolean;
  onToggleSelect: () => void;
  onToggleAblate: () => void;
}> = ({ asset, dock, selectionState, isMountAblate, onToggleSelect, onToggleAblate }) => {
  const { t } = useI18n();
  const meta = DOCK_META[dock];

  if (!asset) {
    return (
      <div className="py-12 text-center text-[12.5px] text-[var(--pb-text-muted)]">
        {t.builder.detailEmpty}
      </div>
    );
  }

  const spec = asRecord(asset.spec);
  const pricing = dock === 'model' ? getModelPricing(asset) : null;
  const slots = dock === 'harness' ? getModelSlotsFromHarness(asset) : [];
  const netMode = dock === 'net_profile' ? getNetProfileMode(asset) : null;
  const instruction = dock === 'benchmark' ? asString(spec.instruction) : '';
  const corpus = dock === 'context' ? asStringArray(spec.preloaded_corpus) : [];
  const skills = dock === 'context' ? asStringArray(spec.skills) : [];
  const sharedTools = dock === 'toolset' ? asStringArray(spec.shared_stateless_tools) : [];
  const exclusivePods =
    dock === 'toolset' && Array.isArray(spec.exclusive_pods) ? spec.exclusive_pods.length : 0;

  const isSelected = selectionState !== 'unselected';

  return (
    <div className="space-y-3">
      {/* Header */}
      <div className="space-y-1.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className={`font-mono text-[10.5px] px-1.5 py-0.5 rounded font-semibold ${meta.badgeClass}`}>
            {meta.isoPrefix}
          </span>
          <span className="font-mono text-[11px] text-[var(--pb-text-muted)] break-all">
            {asset.id}
          </span>
        </div>
        <h4 className="text-[14px] font-bold text-[var(--pb-text)] leading-snug">
          {asset.name}
        </h4>
      </div>

      {/* Primary Action Bar */}
      <div className="flex flex-wrap items-center gap-2">
        <button
          type="button"
          onClick={onToggleSelect}
          style={!isSelected ? { backgroundColor: meta.hex } : undefined}
          className={`flex-1 inline-flex items-center justify-center gap-1.5 px-3 py-1.5 rounded-lg text-[12px] font-semibold transition cursor-pointer ${
            isSelected
              ? 'border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 text-rose-700 dark:text-rose-300 hover:bg-rose-100'
              : 'text-white hover:opacity-90'
          }`}
        >
          {isSelected ? t.builder.detailDeselect : t.builder.detailSelect}
        </button>

        {isMountAblate && isSelected && (
          <button
            type="button"
            onClick={onToggleAblate}
            className="px-2.5 py-1.5 rounded-lg text-[11.5px] font-semibold border bg-[var(--pb-surface)] hover:bg-slate-50 dark:hover:bg-slate-800 transition cursor-pointer"
            style={{ borderColor: meta.hex, color: meta.hex }}
          >
            {selectionState === 'ablated' ? t.builder.btnSetMounted : t.builder.btnSetAblate}
          </button>
        )}
      </div>

      {/* Description */}
      {asset.description && (
        <p className="text-[12px] text-[var(--pb-text-secondary)] leading-relaxed">
          {asset.description}
        </p>
      )}

      {/* Dock-Specific Summary */}
      <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface)] p-2.5 space-y-1.5 text-[11.5px]">
        {dock === 'model' && (
          <>
            <div className="flex justify-between gap-2">
              <span className="text-[var(--pb-text-muted)]">{t.catalog.modelFields.provider}</span>
              <span className="font-mono font-semibold">{asString(spec.provider, '—')}</span>
            </div>
            <div className="flex justify-between gap-2">
              <span className="text-[var(--pb-text-muted)]">{t.catalog.modelFields.protocol}</span>
              <span className="font-mono">{asString(spec.upstream_protocol, '—')}</span>
            </div>
            {pricing && (
              <div className="flex justify-between gap-2">
                <span className="text-[var(--pb-text-muted)]">{t.catalog.modelFields.pricing}</span>
                <span className="font-mono font-semibold tabular-nums">
                  {formatNativeCost(pricing.input, pricing.currency, 2)} /{' '}
                  {formatNativeCost(pricing.output, pricing.currency, 2)}
                </span>
              </div>
            )}
          </>
        )}

        {dock === 'harness' && (
          <>
            <div className="flex justify-between gap-2">
              <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.image}</span>
              <span className="font-mono truncate max-w-[170px]">{asString(spec.image, '—')}</span>
            </div>
            {slots.length > 0 && (
              <div className="flex justify-between gap-2">
                <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.modelSlots}</span>
                <span className="font-mono">{slots.map((s) => s.slot).join(', ')}</span>
              </div>
            )}
          </>
        )}

        {dock === 'prompt' && (
          <>
            <div className="flex justify-between gap-2">
              <span className="text-[var(--pb-text-muted)]">{t.catalog.promptFields.strategy}</span>
              <span className="font-mono font-semibold">{asString(spec.strategy, 'none')}</span>
            </div>
            {asString(spec.layer) && (
              <div className="flex justify-between gap-2">
                <span className="text-[var(--pb-text-muted)]">{t.catalog.promptFields.layer}</span>
                <span className="font-mono">{asString(spec.layer)}</span>
              </div>
            )}
          </>
        )}

        {dock === 'context' && (
          <div className="flex flex-wrap gap-2 font-mono">
            <span>{t.catalog.contextFields.corpus}: {corpus.length}</span>
            <span>·</span>
            <span>{t.catalog.contextFields.skills}: {skills.length}</span>
          </div>
        )}

        {dock === 'toolset' && (
          <div className="flex flex-wrap gap-2 font-mono">
            <span>{asString(spec.exposure_mode, 'cli').toUpperCase()}</span>
            <span>·</span>
            <span>{sharedTools.length} shared</span>
            <span>·</span>
            <span>{exclusivePods} exclusive</span>
          </div>
        )}

        {dock === 'mcp' && (
          <div className="space-y-1 font-mono">
            <div className="flex justify-between gap-2">
              <span className="text-[var(--pb-text-muted)]">{t.catalog.mcpFields.transport}</span>
              <span className="font-semibold text-teal-700 dark:text-teal-300">
                {asString(spec.transport, 'stdio')}
              </span>
            </div>
            {asString(spec.command) && (
              <div className="text-[11px] text-[var(--pb-text-secondary)] truncate">
                $ {asString(spec.command)} {asStringArray(spec.args).join(' ')}
              </div>
            )}
            {asString(spec.url) && (
              <div className="text-[11px] text-[var(--pb-text-secondary)] break-all">
                {asString(spec.url)}
              </div>
            )}
            {asString(spec.tool_prefix) && (
              <div className="flex justify-between gap-2">
                <span className="text-[var(--pb-text-muted)]">{t.catalog.mcpFields.toolPrefix}</span>
                <span>{asString(spec.tool_prefix)}</span>
              </div>
            )}
          </div>
        )}

        {dock === 'net_profile' && netMode && (
          <div className="flex justify-between gap-2">
            <span className="text-[var(--pb-text-muted)]">Mode</span>
            <span className="font-mono font-semibold">{netMode}</span>
          </div>
        )}

        {dock === 'benchmark' && (
          <>
            <div className="flex flex-wrap items-center gap-1.5 font-mono text-[11px]">
              {asBool(spec.has_environment) && (
                <span className="px-1.5 py-0.5 rounded bg-sky-50 dark:bg-sky-950/60 text-sky-700 dark:text-sky-300 border border-sky-200 dark:border-sky-800">
                  env
                </span>
              )}
              {asBool(spec.has_tests) && (
                <span className="px-1.5 py-0.5 rounded bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800">
                  tests/
                </span>
              )}
              {asBool(spec.has_oracle_solution) && (
                <span className="px-1.5 py-0.5 rounded bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border border-indigo-200 dark:border-indigo-800">
                  solve.sh
                </span>
              )}
            </div>
            {instruction && (
              <pre className="mt-1.5 p-2 rounded bg-[var(--pb-surface-2)] text-[11px] font-mono text-[var(--pb-text-secondary)] whitespace-pre-wrap line-clamp-6 border border-[var(--pb-border)]">
                {instruction.slice(0, 360)}
              </pre>
            )}
          </>
        )}
      </div>

      {/* Tags */}
      {asset.tags && asset.tags.length > 0 && (
        <div className="space-y-1">
          <div className="text-[11px] font-semibold text-[var(--pb-text-muted)]">
            {t.builder.detailTags}
          </div>
          <div className="flex flex-wrap gap-1.5">
            {asset.tags.map((tg) => (
              <span
                key={tg}
                className="font-mono text-[10.5px] px-1.5 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[var(--pb-text-secondary)]"
              >
                {tg}
              </span>
            ))}
          </div>
        </div>
      )}

      {/* Source Path */}
      {asset.source_path && (
        <div className="text-[11px] text-[var(--pb-text-muted)] font-mono break-all pt-1 border-t border-[var(--pb-border)]">
          {t.builder.detailSource}: {asset.source_path}
        </div>
      )}
    </div>
  );
};
