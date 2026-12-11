import React from 'react';
import {
  Anchor,
  BookmarkPlus,
  Check,
  LayoutGrid,
  List,
  Pencil,
  Plus,
  Search,
  X,
} from 'lucide-react';
import {
  isComposableDock,
  type AssetEnvelope,
  type BenchmarkGroup,
  type ComposableDockConfig,
  type ComposableDockKind,
  type ComposableVariant,
  type DockKind,
  type ExclusiveDockKind,
  type ExperimentConfig,
  type FormulaFactor,
  type HarnessModelSlot,
  type NetFilterEngine,
  type NetModulesConfig,
  type NetSwitches,
} from '../../types/prism';
import { DOCK_META, DOCK_ORDER } from '../../data/dockMeta';
import { benchmarkSupportsNoHarness, isDirectLLMHarness } from '../../utils/apiClient';
import { ContainerBlock, type SelectionState } from '../../components/ContainerBlock';
import { useI18n } from '../../i18n';
import { ComposableDockPanel, ComposableModeSwitch } from './ComposableDockPanel';
import { ModelSlotsPanel } from './ModelSlotsPanel';
import { NetModulesConfigPanel } from './NetModulesConfigPanel';
import { PickerAssetDetailPane } from './PickerAssetDetailPane';

export interface AssetPickerDrawerProps {
  catalog: Record<DockKind, AssetEnvelope[]>;
  config: ExperimentConfig;
  formulaFactors: FormulaFactor[];
  pickerDock: DockKind;
  onSelectDock: (dock: DockKind) => void;
  pickerSearch: string;
  onChangeSearch: (q: string) => void;
  pickerTag: string | null;
  onSelectTag: (tag: string | null) => void;
  pickerTagCounts: Array<{ tag: string; count: number }>;
  currentDockAssets: AssetEnvelope[];
  filteredPickerAssets: AssetEnvelope[];
  effectivePickerViewMode: 'compact' | 'cards';
  onChangeViewMode: (mode: 'compact' | 'cards') => void;
  focusedPickerAsset: AssetEnvelope | null;
  onFocusAsset: (dock: DockKind, id: string) => void;
  declaredModelSlots: HarnessModelSlot[];
  bySlotActive: boolean;
  onSwitchModelMode: (mode: 'uniform' | 'by_slot') => void;
  onToggleModelInSlot: (slotName: string, modelId: string) => void;
  activeComposableCfg: ComposableDockConfig | null;
  activeVarIdx: number;
  activeVariant: ComposableVariant | null;
  onSelectVariant: (dock: ComposableDockKind, idx: number) => void;
  onAddVariant: (dock: ComposableDockKind) => void;
  onDeleteVariant: (dock: ComposableDockKind, idx: number) => void;
  onRenameVariant: (dock: ComposableDockKind, idx: number, name: string) => void;
  onUpdateComposable: (
    kind: ComposableDockKind,
    updater: (prev: ComposableDockConfig) => ComposableDockConfig
  ) => void;
  onToggleExclusiveAsset: (kind: ExclusiveDockKind, id: string) => void;
  onComposableCardClick: (kind: ComposableDockKind, id: string) => void;
  onToggleMountVsAblate: (kind: ComposableDockKind, id: string) => void;
  onApplyFilteredBatch: (select: boolean) => void;
  benchmarkGroups: BenchmarkGroup[];
  validBenchIdSet: Set<string>;
  onToggleBenchmarkGroup: (ids: string[]) => void;
  onOpenNewGroup: (initialTaskIds?: string[]) => void;
  onEditGroup: (grp: BenchmarkGroup) => void;
  onOpenAddModel: () => void;
  hasFilteredEgress: boolean;
  hasDirectLLMHarness: boolean;
  isPureDirectLLM: boolean;
  onlyNoHarnessBenchmarks: boolean;
  noHarnessCompatibleCount: number;
  onToggleOnlyNoHarness: () => void;
  effectiveNetModules: NetModulesConfig;
  onToggleNetModule: (sw: keyof NetSwitches) => void;
  onSetNetEngine: (
    field: 'time_cutoff_engine' | 'content_guard_engine',
    engine: NetFilterEngine
  ) => void;
  onUpdateNetModules: (patch: Partial<NetModulesConfig>) => void;
}

export const AssetPickerDrawer: React.FC<AssetPickerDrawerProps> = ({
  catalog,
  config,
  formulaFactors,
  pickerDock,
  onSelectDock,
  pickerSearch,
  onChangeSearch,
  pickerTag,
  onSelectTag,
  pickerTagCounts,
  currentDockAssets,
  filteredPickerAssets,
  effectivePickerViewMode,
  onChangeViewMode,
  focusedPickerAsset,
  onFocusAsset,
  declaredModelSlots,
  bySlotActive,
  onSwitchModelMode,
  onToggleModelInSlot,
  activeComposableCfg,
  activeVarIdx,
  activeVariant,
  onSelectVariant,
  onAddVariant,
  onDeleteVariant,
  onRenameVariant,
  onUpdateComposable,
  onToggleExclusiveAsset,
  onComposableCardClick,
  onToggleMountVsAblate,
  onApplyFilteredBatch,
  benchmarkGroups,
  validBenchIdSet,
  onToggleBenchmarkGroup,
  onOpenNewGroup,
  onEditGroup,
  onOpenAddModel,
  hasFilteredEgress,
  hasDirectLLMHarness,
  isPureDirectLLM,
  onlyNoHarnessBenchmarks,
  noHarnessCompatibleCount,
  onToggleOnlyNoHarness,
  effectiveNetModules,
  onToggleNetModule,
  onSetNetEngine,
  onUpdateNetModules,
}) => {
  const { t, dockShort } = useI18n();

  const getSelectionState = (assetId: string): SelectionState => {
    if (!isComposableDock(pickerDock)) {
      return config.sweep[pickerDock].includes(assetId) ? 'mounted' : 'unselected';
    }
    const cfg = config.compose[pickerDock];
    if (cfg.mode === 'variants') {
      return activeVariant?.items.includes(assetId) ? 'mounted' : 'unselected';
    }
    if (cfg.ablate.includes(assetId)) return 'ablated';
    if (cfg.mount.includes(assetId)) return 'mounted';
    return 'unselected';
  };

  return (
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
              onClick={onOpenAddModel}
              className="inline-flex items-center gap-1 px-2.5 py-1 rounded-lg bg-indigo-600 hover:bg-indigo-700 text-white text-[12px] font-semibold cursor-pointer"
            >
              <Plus className="w-3.5 h-3.5" />
              {t.modelEditor.btnAddModel}
            </button>
          )}

          {/* Model Role Mode Switch */}
          {pickerDock === 'model' && declaredModelSlots.length > 1 && (
            <div className="inline-flex items-center rounded-lg p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)]">
              <button
                onClick={() => onSwitchModelMode('uniform')}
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
                onClick={() => onSwitchModelMode('by_slot')}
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

          {/* Composable Mode Switch */}
          {isComposableDock(pickerDock) && activeComposableCfg && (
            <ComposableModeSwitch
              dock={pickerDock}
              cfg={activeComposableCfg}
              onSelectMode={(mode) => {
                if (mode === 'mount_ablate') {
                  onUpdateComposable(pickerDock, (prev) => ({ ...prev, mode: 'mount_ablate' }));
                } else {
                  onUpdateComposable(pickerDock, (prev) => ({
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
                  }));
                }
              }}
            />
          )}
        </div>
      </div>

      {/* 8 Dock Tabs */}
      <div className="flex flex-wrap gap-2">
        {DOCK_ORDER.map((kind) => {
          const m = DOCK_META[kind];
          const composable = isComposableDock(kind);
          const active = pickerDock === kind;
          const factorInfo = formulaFactors.find((f) => f.kind === kind);
          const badgeNum = composable
            ? factorInfo?.mode === 'variants'
              ? `${factorInfo.variantCount}V`
              : `${(factorInfo?.mountCount ?? 0) + (factorInfo?.ablateCount ?? 0)}`
            : `${factorInfo?.selectedCount ?? 0}`;

          return (
            <button
              key={kind}
              onClick={() => onSelectDock(kind)}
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
      {isComposableDock(pickerDock) && activeComposableCfg && (
        <ComposableDockPanel
          dock={pickerDock}
          cfg={activeComposableCfg}
          activeVarIdx={activeVarIdx}
          onSelectVariant={(idx) => onSelectVariant(pickerDock, idx)}
          onAddVariant={() => onAddVariant(pickerDock)}
          onDeleteVariant={(idx) => onDeleteVariant(pickerDock, idx)}
          onRenameVariant={(idx, name) => onRenameVariant(pickerDock, idx, name)}
        />
      )}

      {/* Model By-Role Allocator OR Standard Dock Picker */}
      {pickerDock === 'model' && bySlotActive ? (
        <ModelSlotsPanel
          declaredSlots={declaredModelSlots}
          selectedHarnesses={catalog.harness.filter((h) => config.sweep.harness.includes(h.id))}
          modelSlots={config.model_slots ?? {}}
          allModels={catalog.model}
          onToggleModelInSlot={onToggleModelInSlot}
        />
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
                  onChange={(e) => onChangeSearch(e.target.value)}
                  placeholder={t.builder.searchPlaceholder}
                  className="w-full pl-8 pr-7 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
                />
                {pickerSearch && (
                  <button
                    type="button"
                    onClick={() => onChangeSearch('')}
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
                onClick={() => onApplyFilteredBatch(true)}
                className="px-2 py-1 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[11.5px] font-semibold text-blue-700 dark:text-blue-400 disabled:opacity-40 cursor-pointer shrink-0"
              >
                {t.builder.selectAllFiltered}
              </button>
              <button
                type="button"
                disabled={filteredPickerAssets.length === 0}
                onClick={() => onApplyFilteredBatch(false)}
                className="px-2 py-1 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-rose-400 text-[11.5px] font-semibold text-[var(--pb-text-secondary)] hover:text-rose-600 disabled:opacity-40 cursor-pointer shrink-0"
              >
                {t.builder.clearFiltered}
              </button>

              <div className="inline-flex items-center rounded-md p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] shrink-0">
                <button
                  type="button"
                  onClick={() => onChangeViewMode('compact')}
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
                  onClick={() => onChangeViewMode('cards')}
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

            {/* Benchmark Groups */}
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
                        onClick={() => onOpenNewGroup(config.sweep.benchmark)}
                        className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md border border-sky-300 dark:border-sky-700 bg-sky-50 dark:bg-sky-950/50 hover:bg-sky-100 text-[11px] font-semibold text-sky-700 dark:text-sky-300 cursor-pointer"
                      >
                        <BookmarkPlus className="w-3 h-3" />
                        {t.groups.saveSelectedAsGroup} ({config.sweep.benchmark.length})
                      </button>
                    )}
                    <button
                      type="button"
                      onClick={() => onOpenNewGroup(undefined)}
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
                      const allSel = validIds.length > 0 && selectedCount === validIds.length;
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
                            onClick={() => onToggleBenchmarkGroup(validIds)}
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
                              onEditGroup(grp);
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
            {(pickerTagCounts.length > 0 || pickerDock === 'benchmark') && (
              <div className="flex flex-wrap items-center gap-1.5 pt-2 border-t border-[var(--pb-border)]">
                {pickerDock === 'benchmark' && (
                  <button
                    type="button"
                    onClick={onToggleOnlyNoHarness}
                    className={`px-2 py-0.5 rounded font-mono text-[11px] border transition cursor-pointer ${
                      onlyNoHarnessBenchmarks
                        ? 'bg-teal-600 border-teal-600 text-white font-semibold'
                        : 'bg-teal-50/70 dark:bg-teal-950/40 border-teal-300 dark:border-teal-800 text-teal-700 dark:text-teal-300 hover:border-teal-500'
                    }`}
                  >
                    {t.builder.noHarnessOnlyFilter}{' '}
                    <span className="opacity-80">{noHarnessCompatibleCount}</span>
                  </button>
                )}
                {pickerTagCounts.length > 0 && (
                  <button
                    type="button"
                    onClick={() => onSelectTag(null)}
                    className={`px-2 py-0.5 rounded font-mono text-[11px] border transition cursor-pointer ${
                      pickerTag === null
                        ? 'bg-blue-600 border-blue-600 text-white font-semibold'
                        : 'bg-[var(--pb-surface)] border-[var(--pb-border)] text-[var(--pb-text-muted)] hover:border-slate-400'
                    }`}
                  >
                    {t.builder.allTags}
                  </button>
                )}
                {pickerTagCounts.slice(0, 14).map(({ tag, count }) => {
                  const active = pickerTag === tag;
                  return (
                    <button
                      key={tag}
                      type="button"
                      onClick={() => onSelectTag(active ? null : tag)}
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

          {isPureDirectLLM &&
            (pickerDock === 'toolset' || pickerDock === 'mcp' || pickerDock === 'net_profile') && (
              <div className="rounded-lg border border-teal-300 dark:border-teal-800 bg-teal-50/70 dark:bg-teal-950/40 px-3 py-2 text-[12px] text-teal-800 dark:text-teal-300">
                {t.builder.noHarnessPickerNotice}
              </div>
            )}

          {/* Picker Body: Compact 2-Col Split OR Bounded Card Grid */}
          {filteredPickerAssets.length === 0 ? (
            <div className="rounded-xl border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-8 text-center text-[13px] text-[var(--pb-text-muted)]">
              {t.builder.noMatchingCards}
            </div>
          ) : effectivePickerViewMode === 'compact' ? (
            <div className="grid grid-cols-1 lg:grid-cols-12 gap-3 items-start">
              <div className="lg:col-span-7 max-h-[520px] overflow-y-auto rounded-xl border border-[var(--pb-border)] bg-[var(--pb-surface)] p-1.5 space-y-1">
                {filteredPickerAssets.map((asset) => {
                  const dockMeta = DOCK_META[pickerDock];
                  const isFocused = focusedPickerAsset?.id === asset.id;
                  const selState = getSelectionState(asset.id);

                  const handleRowToggle = () => {
                    onFocusAsset(pickerDock, asset.id);
                    if (!isComposableDock(pickerDock)) {
                      onToggleExclusiveAsset(pickerDock, asset.id);
                    } else {
                      onComposableCardClick(pickerDock, asset.id);
                    }
                  };

                  return (
                    <div
                      key={asset.id}
                      onMouseEnter={() => onFocusAsset(pickerDock, asset.id)}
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
                            selState === 'mounted' ? { backgroundColor: dockMeta.hex } : undefined
                          }
                        >
                          {selState === 'mounted' && <Check className="w-2.5 h-2.5 stroke-[3]" />}
                          {selState === 'ablated' && (
                            <span className="font-mono text-[10px] font-bold leading-none">±</span>
                          )}
                        </span>
                        <span className="text-[12.5px] font-semibold text-[var(--pb-text)] truncate min-w-0 flex-1">
                          {asset.name}
                        </span>
                        {pickerDock === 'harness' && isDirectLLMHarness(asset) && (
                          <span className="px-1.5 py-0.5 rounded font-mono text-[10px] font-semibold bg-teal-50 dark:bg-teal-950/60 border border-teal-300 dark:border-teal-800 text-teal-700 dark:text-teal-300 shrink-0">
                            {t.builder.directLlmBadge}
                          </span>
                        )}
                        {pickerDock === 'benchmark' && benchmarkSupportsNoHarness(asset) && (
                          <span className="px-1.5 py-0.5 rounded font-mono text-[10px] font-semibold bg-teal-50 dark:bg-teal-950/60 border border-teal-300 dark:border-teal-800 text-teal-700 dark:text-teal-300 shrink-0">
                            {t.builder.noHarnessTag}
                          </span>
                        )}
                        {pickerDock === 'benchmark' &&
                          hasDirectLLMHarness &&
                          !benchmarkSupportsNoHarness(asset) && (
                            <span
                              title={t.builder.noHarnessUnsupportedHint}
                              className="px-1.5 py-0.5 rounded font-mono text-[10px] bg-slate-100 dark:bg-slate-800 text-slate-500 border border-slate-200 dark:border-slate-700 shrink-0"
                            >
                              Container
                            </span>
                          )}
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
                              onToggleMountVsAblate(pickerDock, asset.id);
                            }}
                            className="px-1.5 py-0.5 rounded text-[10px] font-mono font-bold border bg-white dark:bg-slate-900 cursor-pointer shrink-0"
                            style={{ borderColor: dockMeta.hex, color: dockMeta.hex }}
                          >
                            {selState === 'ablated' ? '±' : '×1'}
                          </button>
                        )}
                    </div>
                  );
                })}
              </div>

              <div className="lg:col-span-5 max-h-[520px] overflow-y-auto rounded-xl border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3.5">
                <PickerAssetDetailPane
                  asset={focusedPickerAsset}
                  dock={pickerDock}
                  selectionState={
                    focusedPickerAsset ? getSelectionState(focusedPickerAsset.id) : 'unselected'
                  }
                  isMountAblate={
                    isComposableDock(pickerDock) && activeComposableCfg?.mode === 'mount_ablate'
                  }
                  onToggleSelect={() => {
                    if (!focusedPickerAsset) return;
                    if (!isComposableDock(pickerDock)) {
                      onToggleExclusiveAsset(pickerDock, focusedPickerAsset.id);
                    } else {
                      onComposableCardClick(pickerDock, focusedPickerAsset.id);
                    }
                  }}
                  onToggleAblate={() => {
                    if (!focusedPickerAsset || !isComposableDock(pickerDock)) return;
                    onToggleMountVsAblate(pickerDock, focusedPickerAsset.id);
                  }}
                />
              </div>
            </div>
          ) : (
            <div className="max-h-[540px] overflow-y-auto pr-1 grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-3">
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
                      onClick={() => onToggleExclusiveAsset(pickerDock, asset.id)}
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
                      onClick={() => onComposableCardClick(pickerDock, asset.id)}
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
                    onClick={() => onComposableCardClick(pickerDock, asset.id)}
                    footerSlot={
                      selState !== 'unselected' ? (
                        <div className="flex items-center justify-between gap-2">
                          <span className="font-mono text-[11px] text-[var(--pb-text-muted)]">
                            {isAblated ? 'off / on (×2)' : 'stacked (×1)'}
                          </span>
                          <button
                            type="button"
                            onClick={() => onToggleMountVsAblate(pickerDock, asset.id)}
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

      {/* 3 Independent Anti-Contamination Switches */}
      {pickerDock === 'net_profile' && hasFilteredEgress && (
        <NetModulesConfigPanel
          effectiveNetModules={effectiveNetModules}
          models={catalog.model}
          onToggleModule={onToggleNetModule}
          onSetEngine={onSetNetEngine}
          onUpdateModules={onUpdateNetModules}
        />
      )}
    </div>
  );
};
