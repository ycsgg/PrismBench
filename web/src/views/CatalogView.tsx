import React, { useEffect, useMemo, useState } from 'react';
import {
  Activity,
  CheckCircle2,
  Cpu,
  FileCode2,
  Globe,
  HardDrive,
  LayoutGrid,
  List,
  Lock,
  Pencil,
  Plus,
  RefreshCw,
  Search,
  Trash2,
  Upload,
  X,
  XCircle,
} from 'lucide-react';
import type {
  AssetEnvelope,
  AssetsSyncResponse,
  BenchmarkGroup,
  BenchmarkGroupInput,
  DeclarativeAssetCreatePayload,
  DeclarativeAssetKind,
  DeclarativeAssetUpdatePayload,
  DockKind,
  ModelAssetPayload,
  ModelProbeResponse,
} from '../types/prism';
import { DOCK_META, DOCK_ORDER } from '../data/dockMeta';
import {
  asBool,
  asNumber,
  asRecord,
  asString,
  asStringArray,
  formatNativeCost,
  getModelPricing,
  getModelRoleMap,
  getModelSlotsFromHarness,
  getNetProfileMode,
  getNetSwitches,
  probeModelProtocol,
} from '../utils/apiClient';
import { extractTagCounts, filterAssets } from '../utils/assetGroups';
import { AssetEditorModal } from '../components/AssetEditorModal';
import { AssetUploadModal, type UploadTargetKind } from '../components/AssetUploadModal';
import { BenchmarkGroupModal } from '../components/BenchmarkGroupModal';
import { ModelEditorModal } from '../components/ModelEditorModal';
import { ContainerBlock } from '../components/ContainerBlock';
import { useI18n } from '../i18n';

function isDeclarativeEditableKind(kind: DockKind): kind is DeclarativeAssetKind {
  return (
    kind === 'prompt' ||
    kind === 'context' ||
    kind === 'mcp' ||
    kind === 'net_profile' ||
    kind === 'harness' ||
    kind === 'toolset'
  );
}

interface CatalogViewProps {
  catalog: Record<DockKind, AssetEnvelope[]>;
  activeDock: DockKind;
  onChangeDock: (kind: DockKind) => void;
  benchmarkGroups: BenchmarkGroup[];
  onSaveBenchmarkGroup: (payload: BenchmarkGroupInput, editingId?: string) => Promise<void>;
  onDeleteBenchmarkGroup: (id: string) => Promise<void>;
  onSaveModelAsset: (payload: ModelAssetPayload, editingId?: string) => Promise<void>;
  onDeleteModelAsset: (id: string) => Promise<void>;
  onSaveDeclarativeAsset: (
    kind: DeclarativeAssetKind,
    payload: DeclarativeAssetCreatePayload | DeclarativeAssetUpdatePayload,
    editingId?: string
  ) => Promise<void>;
  onDeleteAnyAsset: (kind: DockKind, id: string) => Promise<void>;
  onRefreshCatalog: () => Promise<void>;
  onSyncAssets: () => Promise<AssetsSyncResponse>;
}

export const CatalogView: React.FC<CatalogViewProps> = ({
  catalog,
  activeDock,
  onChangeDock,
  benchmarkGroups,
  onSaveBenchmarkGroup,
  onDeleteBenchmarkGroup,
  onSaveModelAsset,
  onDeleteModelAsset,
  onSaveDeclarativeAsset,
  onDeleteAnyAsset,
  onRefreshCatalog,
  onSyncAssets,
}) => {
  const { t, dockShort } = useI18n();
  const items = catalog[activeDock] ?? [];
  const [selectedIdByDock, setSelectedIdByDock] = useState<Partial<Record<DockKind, string>>>({});
  const [benchDocTab, setBenchDocTab] = useState<'instruction' | 'task_toml' | 'prism_toml'>(
    'instruction'
  );
  const [searchQuery, setSearchQuery] = useState('');
  const [activeGroupId, setActiveGroupId] = useState<string | null>(null);
  const [activeTag, setActiveTag] = useState<string | null>(null);
  const [viewModeByDock, setViewModeByDock] = useState<Partial<Record<DockKind, 'compact' | 'cards'>>>({});
  const [groupModalOpen, setGroupModalOpen] = useState(false);
  const [editingGroup, setEditingGroup] = useState<BenchmarkGroup | null>(null);

  // Model editor & live connectivity probe state
  const [modelModalOpen, setModelModalOpen] = useState(false);
  const [editingModel, setEditingModel] = useState<AssetEnvelope | null>(null);
  const [probingModelId, setProbingModelId] = useState<string | null>(null);
  const [probeByModelId, setProbeByModelId] = useState<Record<string, ModelProbeResponse>>({});
  const [deletingModelId, setDeletingModelId] = useState<string | null>(null);

  // Workspace sync state
  const [syncingAssets, setSyncingAssets] = useState(false);
  const [syncNotice, setSyncNotice] = useState<string | null>(null);

  // Declarative asset editor & archive upload modals
  const [assetModalOpen, setAssetModalOpen] = useState(false);
  const [assetModalKind, setAssetModalKind] = useState<DeclarativeAssetKind>('prompt');
  const [editingDeclarativeAsset, setEditingDeclarativeAsset] = useState<AssetEnvelope | null>(
    null
  );
  const [uploadModalOpen, setUploadModalOpen] = useState(false);
  const [confirmDeleteKey, setConfirmDeleteKey] = useState<string | null>(null);
  const [deletingAssetKey, setDeletingAssetKey] = useState<string | null>(null);
  const [deleteError, setDeleteError] = useState<string | null>(null);

  const defaultUploadKind: UploadTargetKind =
    activeDock === 'benchmark'
      ? 'benchmark'
      : activeDock === 'context'
        ? 'context'
        : 'auto';

  const openNewDeclarativeEditor = (k: DeclarativeAssetKind) => {
    setAssetModalKind(k);
    setEditingDeclarativeAsset(null);
    setAssetModalOpen(true);
  };

  const openEditDeclarativeEditor = (asset: AssetEnvelope) => {
    if (!isDeclarativeEditableKind(asset.kind)) return;
    setAssetModalKind(asset.kind);
    setEditingDeclarativeAsset(asset);
    setAssetModalOpen(true);
  };

  const handleSyncWorkspace = async () => {
    setSyncingAssets(true);
    setSyncNotice(null);
    try {
      const res = await onSyncAssets();
      setSyncNotice(
        `${t.catalog.syncedPrefix} ${res.assets_loaded} ${t.catalog.syncedAssetsUnit} · ${res.tasks_loaded} ${t.catalog.syncedTasksUnit}`
      );
      window.setTimeout(() => setSyncNotice(null), 6000);
    } catch (err) {
      setSyncNotice(err instanceof Error ? err.message : t.common.loadError);
    } finally {
      setSyncingAssets(false);
    }
  };

  // Reset filters when switching dock category
  useEffect(() => {
    setSearchQuery('');
    setActiveGroupId(null);
    setActiveTag(null);
  }, [activeDock]);

  // Clear activeGroupId if that group was deleted
  useEffect(() => {
    if (activeGroupId && !benchmarkGroups.some((g) => g.id === activeGroupId)) {
      setActiveGroupId(null);
    }
  }, [activeGroupId, benchmarkGroups]);

  const effectiveViewMode: 'compact' | 'cards' =
    viewModeByDock[activeDock] ?? (items.length > 8 ? 'compact' : 'cards');

  const validBenchIdSet = useMemo(
    () => new Set((catalog.benchmark ?? []).map((b) => b.id)),
    [catalog.benchmark]
  );

  const activeGroupAssetIds = useMemo(() => {
    if (activeDock !== 'benchmark' || !activeGroupId) return null;
    const grp = benchmarkGroups.find((g) => g.id === activeGroupId);
    return grp ? new Set(grp.task_ids) : null;
  }, [activeDock, activeGroupId, benchmarkGroups]);

  const tagCounts = useMemo(() => extractTagCounts(items), [items]);

  const filteredItems = useMemo(
    () =>
      filterAssets(items, {
        query: searchQuery,
        activeTag,
        activeGroupAssetIds,
      }),
    [items, searchQuery, activeTag, activeGroupAssetIds]
  );

  const selectedId = selectedIdByDock[activeDock] ?? filteredItems[0]?.id ?? items[0]?.id;
  const selectedAsset =
    filteredItems.find((a) => a.id === selectedId) ??
    items.find((a) => a.id === selectedId) ??
    filteredItems[0] ??
    items[0];
  const meta = DOCK_META[activeDock];

  const hasFilters = Boolean(searchQuery.trim() || activeGroupId || activeTag);

  const handleSelect = (id: string) => {
    setDeleteError(null);
    setConfirmDeleteKey(null);
    setSelectedIdByDock((prev) => ({ ...prev, [activeDock]: id }));
  };

  const getBadgesAndStatus = (asset: AssetEnvelope) => {
    const spec = asRecord(asset.spec);
    switch (asset.kind) {
      case 'model': {
        const pricing = getModelPricing(asset);
        const provider = asString(spec.provider);
        const proto = asString(spec.protocol) || asString(spec.upstream_protocol);
        return {
          statusLabel: provider ? provider.toUpperCase() : undefined,
          badges: [
            ...(proto ? [{ label: proto, tone: 'neutral' as const }] : []),
            ...(pricing
              ? [
                  {
                    label: `${formatNativeCost(pricing.input, pricing.currency, 2)} / ${formatNativeCost(pricing.output, pricing.currency, 2)}`,
                    tone: 'neutral' as const,
                  },
                ]
              : []),
            ...((asset.tags ?? []).slice(0, 2).map((tg) => ({ label: tg, tone: 'spectral' as const }))),
          ],
        };
      }
      case 'harness': {
        const slots = getModelSlotsFromHarness(asset);
        const binding = asRecord(spec.model_binding);
        const proto = asString(binding.protocol);
        return {
          statusLabel: (asset.tags ?? []).includes('blackbox') ? 'BLACKBOX' : 'HARNESS',
          badges: [
            ...(proto ? [{ label: proto, tone: 'spectral' as const }] : []),
            ...(slots.length > 1
              ? [{ label: `${slots.length} ${t.catalog.harnessFields.rolesCount}`, tone: 'spectral' as const }]
              : []),
          ],
        };
      }
      case 'prompt': {
        const strategy = asString(spec.strategy, 'none');
        const layer = asString(spec.layer);
        return {
          statusLabel: strategy.toUpperCase(),
          badges: [...(layer ? [{ label: layer, tone: 'neutral' as const }] : [])],
        };
      }
      case 'context': {
        const discovery = asString(spec.discovery, 'none');
        const corpus = asStringArray(spec.preloaded_corpus);
        const skills = asStringArray(spec.skills);
        return {
          statusLabel:
            corpus.length > 0 ? 'CORPUS' : skills.length > 0 ? 'SKILL' : discovery.toUpperCase(),
          badges: [
            ...(corpus.length > 0 ? [{ label: `${corpus.length} docs`, tone: 'spectral' as const }] : []),
            ...(skills.length > 0 ? [{ label: `${skills.length} skills`, tone: 'good' as const }] : []),
          ],
        };
      }
      case 'toolset': {
        const mode = asString(spec.exposure_mode, 'cli');
        const shared = asStringArray(spec.shared_stateless_tools);
        const excl = Array.isArray(spec.exclusive_pods) ? spec.exclusive_pods.length : 0;
        return {
          statusLabel: mode.toUpperCase(),
          badges: [
            ...(shared.length > 0 ? [{ label: `${shared.length} shared`, tone: 'good' as const }] : []),
            ...(excl > 0 ? [{ label: `${excl} exclusive`, tone: 'spectral' as const }] : []),
          ],
        };
      }
      case 'mcp': {
        const transport = asString(spec.transport, 'stdio');
        const prefix = asString(spec.tool_prefix);
        const envObj = asRecord(spec.env);
        const envCount = Object.keys(envObj).length;
        return {
          statusLabel: transport.toUpperCase(),
          badges: [
            ...(prefix ? [{ label: `prefix:${prefix}`, tone: 'spectral' as const }] : []),
            ...(envCount > 0 ? [{ label: `${envCount} env`, tone: 'neutral' as const }] : []),
          ],
        };
      }
      case 'net_profile': {
        const mode = getNetProfileMode(asset);
        const sw = getNetSwitches(asset);
        const activeCount = Object.values(sw).filter(Boolean).length;
        return {
          statusLabel: mode === 'filtered_egress' ? `${activeCount}/4 GUARD` : mode.toUpperCase(),
          statusTone:
            mode === 'offline'
              ? ('neutral' as const)
              : mode === 'filtered_egress'
                ? ('spectral' as const)
                : ('warn' as const),
          badges: [
            { label: mode, tone: 'spectral' as const },
            ...(sw.snapshot_cache ? [{ label: 'VCR', tone: 'good' as const }] : []),
            ...(sw.content_guard ? [{ label: 'SILENT GUARD', tone: 'warn' as const }] : []),
          ],
        };
      }
      case 'benchmark': {
        const hasTests = asBool(spec.has_tests);
        const hasOracle = asBool(spec.has_oracle_solution);
        const tags = (asset.tags ?? []).slice(0, 3);
        return {
          statusLabel: tags[0] ? tags[0].toUpperCase() : 'TASK',
          badges: [
            ...(hasTests ? [{ label: 'tests/', tone: 'good' as const }] : []),
            ...(hasOracle ? [{ label: 'solve.sh', tone: 'spectral' as const }] : []),
            ...tags.slice(1).map((tg) => ({ label: tg, tone: 'neutral' as const })),
          ],
        };
      }
    }
  };

  return (
    <div className="space-y-5">
      {/* 8-Dock Single-Row Tab Rail + Workspace Asset Actions */}
      <div className="surface-card rounded-xl p-2 flex items-center justify-between gap-2">
        <div className="flex flex-nowrap items-center gap-1.5 overflow-x-auto min-w-0">
          {DOCK_ORDER.map((kind) => {
            const m = DOCK_META[kind];
            const active = kind === activeDock;
            return (
              <button
                key={kind}
                onClick={() => onChangeDock(kind)}
                style={active ? { backgroundColor: m.hex, borderColor: m.hex } : undefined}
                className={`flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border text-[12.5px] font-semibold whitespace-nowrap shrink-0 transition cursor-pointer ${
                  active
                    ? 'text-white'
                    : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-slate-400 hover:text-[var(--pb-text)]'
                }`}
              >
                <span
                  className="w-2 h-2 rounded-[2px] shrink-0"
                  style={{ backgroundColor: active ? '#FFFFFF' : m.hex }}
                />
                <span className="font-mono text-[11px] opacity-80">{m.isoPrefix}</span>
                <span>{dockShort(kind)}</span>
                <span
                  className={`font-mono text-[10.5px] px-1.5 py-0.5 rounded tabular-nums ${
                    active ? 'bg-white/20 text-white' : 'bg-slate-200/70 dark:bg-slate-700'
                  }`}
                >
                  {(catalog[kind] ?? []).length}
                </span>
              </button>
            );
          })}
        </div>

        <div className="flex flex-nowrap items-center gap-1.5 shrink-0">
          {syncNotice && (
            <span className="font-mono text-[11px] font-semibold px-2 py-1 rounded-md bg-emerald-50 dark:bg-emerald-950/60 border border-emerald-200 dark:border-emerald-800 text-emerald-700 dark:text-emerald-300 whitespace-nowrap">
              {syncNotice}
            </span>
          )}
          <button
            type="button"
            onClick={() => setUploadModalOpen(true)}
            className={`inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg text-[12px] font-semibold whitespace-nowrap transition cursor-pointer ${
              activeDock === 'benchmark'
                ? 'bg-sky-600 hover:bg-sky-700 text-white'
                : 'border border-blue-200 dark:border-blue-800 bg-blue-50 dark:bg-blue-950/50 hover:bg-blue-100 text-blue-700 dark:text-blue-300'
            }`}
          >
            <Upload className="w-3.5 h-3.5" />
            <span>{t.assetUpload.btnUpload}</span>
          </button>
          <button
            type="button"
            disabled={syncingAssets}
            onClick={() => void handleSyncWorkspace()}
            className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 hover:text-blue-700 dark:hover:text-blue-400 disabled:opacity-50 text-[12px] font-semibold whitespace-nowrap text-[var(--pb-text-secondary)] transition cursor-pointer"
          >
            <RefreshCw className={`w-3.5 h-3.5 ${syncingAssets ? 'animate-spin' : ''}`} />
            <span>{syncingAssets ? t.catalog.syncingAssets : t.catalog.btnSyncAssets}</span>
          </button>
        </div>
      </div>

      {items.length === 0 ? (
        <div className="surface-card rounded-xl p-10 text-center space-y-3">
          <div className="text-[13.5px] text-[var(--pb-text-muted)]">{t.catalog.noAssets}</div>
          <div className="flex flex-wrap items-center justify-center gap-2">
            {activeDock === 'model' && (
              <button
                type="button"
                onClick={() => {
                  setEditingModel(null);
                  setModelModalOpen(true);
                }}
                className="inline-flex items-center gap-1.5 px-4 py-2 rounded-lg bg-indigo-600 hover:bg-indigo-700 text-white text-[13px] font-semibold cursor-pointer"
              >
                <Plus className="w-4 h-4" />
                {t.modelEditor.btnAddModel}
              </button>
            )}
            {isDeclarativeEditableKind(activeDock) && (
              <button
                type="button"
                onClick={() => openNewDeclarativeEditor(activeDock)}
                style={{ backgroundColor: meta.hex }}
                className="inline-flex items-center gap-1.5 px-4 py-2 rounded-lg text-white hover:opacity-90 text-[13px] font-semibold cursor-pointer"
              >
                <Plus className="w-4 h-4" />
                {activeDock === 'prompt'
                  ? t.assetEditor.btnNewPrompt
                  : t.assetEditor.btnNewAsset}
              </button>
            )}
            <button
              type="button"
              onClick={() => setUploadModalOpen(true)}
              className="inline-flex items-center gap-1.5 px-4 py-2 rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50 dark:bg-blue-950/50 hover:bg-blue-100 text-blue-700 dark:text-blue-300 text-[13px] font-semibold cursor-pointer"
            >
              <Upload className="w-4 h-4" />
              {t.assetUpload.btnUpload}
            </button>
          </div>
        </div>
      ) : (
        <div className="grid grid-cols-1 xl:grid-cols-12 gap-5 items-start">
          {/* Left Asset List with Search, Suite/Tag Filters & Bounded Scroll */}
          <div className="xl:col-span-5 space-y-3">
            {/* Search & Filter Toolbar */}
            <div className="surface-card rounded-xl p-3 space-y-2.5">
              <div className="flex flex-wrap items-center gap-2">
                <div className="relative flex-1 min-w-[140px]">
                  <Search className="w-3.5 h-3.5 text-[var(--pb-text-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
                  <input
                    type="text"
                    value={searchQuery}
                    onChange={(e) => setSearchQuery(e.target.value)}
                    placeholder={t.catalog.searchPlaceholder}
                    className="w-full pl-8 pr-7 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
                  />
                  {searchQuery && (
                    <button
                      type="button"
                      onClick={() => setSearchQuery('')}
                      className="absolute right-2 top-1/2 -translate-y-1/2 text-[var(--pb-text-muted)] hover:text-[var(--pb-text)] cursor-pointer"
                    >
                      <X className="w-3.5 h-3.5" />
                    </button>
                  )}
                </div>
                {activeDock === 'model' && (
                  <button
                    type="button"
                    onClick={() => {
                      setEditingModel(null);
                      setModelModalOpen(true);
                    }}
                    className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-lg bg-indigo-600 hover:bg-indigo-700 text-white text-[12px] font-semibold cursor-pointer shrink-0"
                  >
                    <Plus className="w-3.5 h-3.5" />
                    {t.modelEditor.btnAddModel}
                  </button>
                )}
                {isDeclarativeEditableKind(activeDock) && (
                  <button
                    type="button"
                    onClick={() => openNewDeclarativeEditor(activeDock)}
                    style={{ backgroundColor: meta.hex }}
                    className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-lg text-white hover:opacity-90 text-[12px] font-semibold cursor-pointer shrink-0"
                  >
                    <Plus className="w-3.5 h-3.5" />
                    {activeDock === 'prompt'
                      ? t.assetEditor.btnNewPrompt
                      : t.assetEditor.btnNewAsset}
                  </button>
                )}
                <span className="font-mono text-[11.5px] px-2 py-1 rounded-md bg-[var(--pb-surface-2)] border border-[var(--pb-border)] text-[var(--pb-text-secondary)] shrink-0 tabular-nums">
                  {t.catalog.showingCount} {filteredItems.length} / {items.length}
                </span>
                <div className="inline-flex items-center rounded-md p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] shrink-0">
                  <button
                    type="button"
                    onClick={() =>
                      setViewModeByDock((prev) => ({ ...prev, [activeDock]: 'compact' }))
                    }
                    className={`inline-flex items-center gap-1 px-2 py-0.5 rounded text-[11px] font-semibold transition cursor-pointer ${
                      effectiveViewMode === 'compact'
                        ? 'bg-blue-600 text-white'
                        : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                    }`}
                  >
                    <List className="w-3 h-3" />
                    {t.catalog.viewCompact}
                  </button>
                  <button
                    type="button"
                    onClick={() =>
                      setViewModeByDock((prev) => ({ ...prev, [activeDock]: 'cards' }))
                    }
                    className={`inline-flex items-center gap-1 px-2 py-0.5 rounded text-[11px] font-semibold transition cursor-pointer ${
                      effectiveViewMode === 'cards'
                        ? 'bg-blue-600 text-white'
                        : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                    }`}
                  >
                    <LayoutGrid className="w-3 h-3" />
                    {t.catalog.viewCards}
                  </button>
                </div>
                {hasFilters && (
                  <button
                    type="button"
                    onClick={() => {
                      setSearchQuery('');
                      setActiveGroupId(null);
                      setActiveTag(null);
                    }}
                    className="px-2 py-1 rounded-md text-[11.5px] font-medium text-blue-700 dark:text-blue-400 hover:bg-blue-50 dark:hover:bg-blue-950/50 cursor-pointer shrink-0"
                  >
                    {t.catalog.clearFilters}
                  </button>
                )}
              </div>

              {/* Prism-Managed Free Benchmark Groups */}
              {activeDock === 'benchmark' && (
                <div className="flex flex-wrap items-center gap-1.5">
                  {benchmarkGroups.length > 0 && (
                    <button
                      type="button"
                      onClick={() => setActiveGroupId(null)}
                      style={
                        activeGroupId === null
                          ? { backgroundColor: meta.hex, borderColor: meta.hex }
                          : undefined
                      }
                      className={`px-2 py-0.5 rounded-md border text-[11.5px] font-semibold transition cursor-pointer ${
                        activeGroupId === null
                          ? 'text-white'
                          : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-slate-400'
                      }`}
                    >
                      {t.groups.allGroups} ({items.length})
                    </button>
                  )}

                  {benchmarkGroups.map((grp) => {
                    const validCount = grp.task_ids.filter((id) => validBenchIdSet.has(id)).length;
                    const isAct = activeGroupId === grp.id;
                    return (
                      <div
                        key={grp.id}
                        style={
                          isAct
                            ? { backgroundColor: meta.hex, borderColor: meta.hex }
                            : undefined
                        }
                        className={`inline-flex items-center rounded-md border text-[11.5px] font-semibold transition ${
                          isAct
                            ? 'text-white'
                            : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-slate-400'
                        }`}
                      >
                        <button
                          type="button"
                          title={grp.description || grp.name}
                          onClick={() => setActiveGroupId(isAct ? null : grp.id)}
                          className="px-2 py-0.5 cursor-pointer"
                        >
                          {grp.name} ({validCount})
                        </button>
                        <button
                          type="button"
                          title={t.groups.editGroup}
                          onClick={(e) => {
                            e.stopPropagation();
                            setEditingGroup(grp);
                            setGroupModalOpen(true);
                          }}
                          className={`pr-1.5 pl-0.5 py-0.5 cursor-pointer transition ${
                            isAct
                              ? 'text-white/80 hover:text-white'
                              : 'text-[var(--pb-text-muted)] hover:text-blue-600'
                          }`}
                        >
                          <Pencil className="w-3 h-3" />
                        </button>
                      </div>
                    );
                  })}

                  {benchmarkGroups.length === 0 && (
                    <span className="text-[11.5px] text-[var(--pb-text-muted)] mr-1">
                      {t.groups.noGroupsYet}
                    </span>
                  )}

                  <button
                    type="button"
                    onClick={() => {
                      setEditingGroup(null);
                      setGroupModalOpen(true);
                    }}
                    className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md border border-dashed border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-sky-500 text-[11.5px] font-semibold text-sky-700 dark:text-sky-400 cursor-pointer"
                  >
                    <Plus className="w-3 h-3" />
                    {t.groups.newGroup}
                  </button>
                </div>
              )}

              {/* Tag Filter Chips */}
              {tagCounts.length > 0 && (
                <div className="flex flex-wrap gap-1.5 pt-1 border-t border-[var(--pb-border)]">
                  <button
                    type="button"
                    onClick={() => setActiveTag(null)}
                    className={`px-2 py-0.5 rounded font-mono text-[11px] border transition cursor-pointer ${
                      activeTag === null
                        ? 'bg-blue-600 border-blue-600 text-white font-semibold'
                        : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text-muted)] hover:border-slate-400'
                    }`}
                  >
                    {t.catalog.allTags}
                  </button>
                  {tagCounts.slice(0, 14).map(({ tag, count }) => {
                    const isAct = activeTag === tag;
                    return (
                      <button
                        key={tag}
                        type="button"
                        onClick={() => setActiveTag(isAct ? null : tag)}
                        className={`px-2 py-0.5 rounded font-mono text-[11px] border transition cursor-pointer ${
                          isAct
                            ? 'bg-blue-600 border-blue-600 text-white font-semibold'
                            : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-blue-400'
                        }`}
                      >
                        {tag} <span className="opacity-70">{count}</span>
                      </button>
                    );
                  })}
                </div>
              )}
            </div>

            {/* Bounded Scrollable Asset List (Compact Single-Line OR Cards) */}
            <div
              className={`max-h-[calc(100vh-220px)] overflow-y-auto ${
                effectiveViewMode === 'compact'
                  ? 'rounded-xl border border-[var(--pb-border)] bg-[var(--pb-surface)] p-1.5 space-y-1'
                  : 'pr-1 space-y-2.5'
              }`}
            >
              {filteredItems.length === 0 ? (
                <div className="p-8 text-center text-[13px] text-[var(--pb-text-muted)]">
                  {t.catalog.noMatchingAssets}
                </div>
              ) : effectiveViewMode === 'compact' ? (
                filteredItems.map((asset) => {
                  const isSelected = asset.id === selectedAsset?.id;
                  return (
                    <button
                      key={asset.id}
                      type="button"
                      onClick={() => handleSelect(asset.id)}
                      className={`w-full h-[36px] px-2.5 rounded-md border flex items-center gap-2 text-left transition cursor-pointer ${
                        isSelected
                          ? meta.compactSelectedClass
                          : 'border-transparent bg-transparent hover:bg-[var(--pb-surface-2)]'
                      }`}
                    >
                      <span
                        className="w-2 h-2 rounded-full shrink-0"
                        style={{
                          backgroundColor: isSelected ? meta.hex : 'transparent',
                          border: isSelected ? `1px solid ${meta.hex}` : '1px solid #CBD5E1',
                        }}
                      />
                      <span className="text-[12.5px] font-semibold text-[var(--pb-text)] truncate min-w-0 flex-1">
                        {asset.name}
                      </span>
                      <span className="font-mono text-[11px] text-[var(--pb-text-muted)] truncate max-w-[180px] shrink-0">
                        {asset.id}
                      </span>
                    </button>
                  );
                })
              ) : (
                filteredItems.map((asset) => {
                  const info = getBadgesAndStatus(asset);
                  const isSelected = asset.id === selectedAsset?.id;
                  return (
                    <ContainerBlock
                      key={asset.id}
                      kind={asset.kind}
                      id={asset.id}
                      name={asset.name}
                      subtitle={asset.description}
                      sha256={asset.sha256}
                      statusLabel={info.statusLabel}
                      statusTone={info.statusTone ?? 'spectral'}
                      badges={info.badges}
                      selected={isSelected}
                      selectable
                      onClick={() => handleSelect(asset.id)}
                    />
                  );
                })
              )}
            </div>
          </div>

          {/* Right Inspector */}
          <div className="xl:col-span-7 xl:sticky xl:top-20 surface-card rounded-xl p-5">
            {selectedAsset && (
              <div className="space-y-5">
                <div className="flex flex-wrap items-start justify-between gap-3 pb-4 border-b border-[var(--pb-border)]">
                  <div>
                    <div className="flex flex-wrap items-center gap-2">
                      <span className={`font-mono text-[11.5px] px-2 py-0.5 rounded ${meta.badgeClass}`}>
                        {meta.isoPrefix} · {selectedAsset.id}
                      </span>
                      {selectedAsset.source_path && (
                        <span className="font-mono text-[11.5px] text-[var(--pb-text-muted)]">
                          {selectedAsset.source_path}
                        </span>
                      )}
                    </div>
                    <h3 className="text-[17px] font-bold mt-2">{selectedAsset.name}</h3>
                    {selectedAsset.description && (
                      <p className="text-[13px] text-[var(--pb-text-secondary)] mt-1 leading-relaxed">
                        {selectedAsset.description}
                      </p>
                    )}
                  </div>

                  {selectedAsset.kind === 'model' && (
                    <div className="flex flex-wrap items-center gap-2 shrink-0">
                      <button
                        type="button"
                        disabled={probingModelId === selectedAsset.id}
                        onClick={async () => {
                          const sp = asRecord(selectedAsset.spec);
                          const bUrl = asString(sp.base_url);
                          const upModel = asString(sp.upstream_model);
                          if (!bUrl || !upModel) return;
                          setProbingModelId(selectedAsset.id);
                          try {
                            const res = await probeModelProtocol({
                              base_url: bUrl,
                              upstream_model: upModel,
                              api_key: asString(sp.api_key) || undefined,
                              api_key_env: asString(sp.api_key_env) || undefined,
                              model_id: selectedAsset.id,
                              protocol: 'auto',
                            });
                            setProbeByModelId((prev) => ({
                              ...prev,
                              [selectedAsset.id]: res,
                            }));
                          } catch (err) {
                            setProbeByModelId((prev) => ({
                              ...prev,
                              [selectedAsset.id]: {
                                ok: false,
                                results: [],
                                error: err instanceof Error ? err.message : t.common.loadError,
                              },
                            }));
                          } finally {
                            setProbingModelId(null);
                          }
                        }}
                        className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50 dark:bg-blue-950/50 hover:bg-blue-100 disabled:opacity-50 text-blue-700 dark:text-blue-300 text-[12px] font-semibold cursor-pointer"
                      >
                        <Activity
                          className={`w-3.5 h-3.5 ${
                            probingModelId === selectedAsset.id ? 'animate-pulse' : ''
                          }`}
                        />
                        {probingModelId === selectedAsset.id
                          ? t.modelEditor.testing
                          : t.modelEditor.btnTestConnectivity}
                      </button>

                      <button
                        type="button"
                        onClick={() => {
                          setEditingModel(selectedAsset);
                          setModelModalOpen(true);
                        }}
                        className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-indigo-500 text-[12px] font-semibold text-[var(--pb-text-secondary)] hover:text-indigo-700 cursor-pointer"
                      >
                        <Pencil className="w-3.5 h-3.5" />
                        {t.modelEditor.btnEdit}
                      </button>

                      {confirmDeleteKey === `model:${selectedAsset.id}` ? (
                        <div className="inline-flex items-center gap-1.5 px-2 py-1 rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 text-[11.5px]">
                          <span className="font-semibold text-rose-700 dark:text-rose-300">
                            {t.assetEditor.confirmDelete}
                          </span>
                          <button
                            type="button"
                            disabled={deletingModelId === selectedAsset.id}
                            onClick={async () => {
                              setDeleteError(null);
                              setDeletingModelId(selectedAsset.id);
                              try {
                                await onDeleteModelAsset(selectedAsset.id);
                                setConfirmDeleteKey(null);
                              } catch (err) {
                                setDeleteError(err instanceof Error ? err.message : String(err));
                              } finally {
                                setDeletingModelId(null);
                              }
                            }}
                            className="px-2 py-0.5 rounded bg-rose-600 hover:bg-rose-700 disabled:opacity-50 text-white font-semibold cursor-pointer"
                          >
                            {t.monitor.confirmYes}
                          </button>
                          <button
                            type="button"
                            disabled={deletingModelId === selectedAsset.id}
                            onClick={() => setConfirmDeleteKey(null)}
                            className="px-2 py-0.5 rounded border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[var(--pb-text-secondary)] font-semibold cursor-pointer"
                          >
                            {t.monitor.confirmCancel}
                          </button>
                        </div>
                      ) : (
                        <button
                          type="button"
                          disabled={deletingModelId === selectedAsset.id}
                          onClick={() => {
                            setDeleteError(null);
                            setConfirmDeleteKey(`model:${selectedAsset.id}`);
                          }}
                          className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-rose-200 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/40 hover:bg-rose-100 disabled:opacity-50 text-rose-700 dark:text-rose-300 text-[12px] font-semibold cursor-pointer"
                        >
                          <Trash2 className="w-3.5 h-3.5" />
                          {t.modelEditor.btnDelete}
                        </button>
                      )}
                    </div>
                  )}

                  {selectedAsset.kind !== 'model' && (() => {
                    const assetKey = `${selectedAsset.kind}:${selectedAsset.id}`;
                    const confirming = confirmDeleteKey === assetKey;
                    const deleting = deletingAssetKey === assetKey;
                    return (
                      <div className="flex flex-wrap items-center gap-2 shrink-0">
                        {isDeclarativeEditableKind(selectedAsset.kind) && (
                          <button
                            type="button"
                            onClick={() => openEditDeclarativeEditor(selectedAsset)}
                            className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[12px] font-semibold text-[var(--pb-text-secondary)] hover:text-blue-700 cursor-pointer"
                          >
                            <Pencil className="w-3.5 h-3.5" />
                            {t.assetEditor.btnEdit}
                          </button>
                        )}

                        {confirming ? (
                          <div className="inline-flex items-center gap-1.5 px-2 py-1 rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 text-[11.5px]">
                            <span className="font-semibold text-rose-700 dark:text-rose-300">
                              {t.assetEditor.confirmDelete}
                            </span>
                            <button
                              type="button"
                              disabled={deleting}
                              onClick={async () => {
                                setDeleteError(null);
                                setDeletingAssetKey(assetKey);
                                try {
                                  await onDeleteAnyAsset(selectedAsset.kind, selectedAsset.id);
                                  setConfirmDeleteKey(null);
                                } catch (err) {
                                  setDeleteError(err instanceof Error ? err.message : String(err));
                                } finally {
                                  setDeletingAssetKey(null);
                                }
                              }}
                              className="px-2 py-0.5 rounded bg-rose-600 hover:bg-rose-700 disabled:opacity-50 text-white font-semibold cursor-pointer"
                            >
                              {t.monitor.confirmYes}
                            </button>
                            <button
                              type="button"
                              disabled={deleting}
                              onClick={() => setConfirmDeleteKey(null)}
                              className="px-2 py-0.5 rounded border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[var(--pb-text-secondary)] font-semibold cursor-pointer"
                            >
                              {t.monitor.confirmCancel}
                            </button>
                          </div>
                        ) : (
                          <button
                            type="button"
                            onClick={() => setConfirmDeleteKey(assetKey)}
                            className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-rose-200 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/40 hover:bg-rose-100 text-rose-700 dark:text-rose-300 text-[12px] font-semibold cursor-pointer"
                          >
                            <Trash2 className="w-3.5 h-3.5" />
                            {t.assetEditor.btnDelete}
                          </button>
                        )}
                      </div>
                    );
                  })()}
                </div>

                {deleteError && (
                  <div className="px-3 py-2 rounded-lg border border-rose-200 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 text-rose-700 dark:text-rose-300 text-[12px] font-mono">
                    {deleteError}
                  </div>
                )}

                {selectedAsset.kind === 'model' && (
                  <ModelSpecInspector
                    asset={selectedAsset}
                    probeResult={probeByModelId[selectedAsset.id] ?? null}
                  />
                )}
                {selectedAsset.kind === 'harness' && <HarnessSpecInspector asset={selectedAsset} />}
                {selectedAsset.kind === 'prompt' && <PromptSpecInspector asset={selectedAsset} />}
                {selectedAsset.kind === 'context' && <ContextSpecInspector asset={selectedAsset} />}
                {selectedAsset.kind === 'toolset' && <ToolsetSpecInspector asset={selectedAsset} />}
                {selectedAsset.kind === 'mcp' && <MCPSpecInspector asset={selectedAsset} />}
                {selectedAsset.kind === 'net_profile' && (
                  <NetProfileInspector asset={selectedAsset} />
                )}
                {selectedAsset.kind === 'benchmark' && (
                  <BenchmarkSpecInspector
                    asset={selectedAsset}
                    activeTab={benchDocTab}
                    onChangeTab={setBenchDocTab}
                  />
                )}
              </div>
            )}
          </div>
        </div>
      )}
      <BenchmarkGroupModal
        open={groupModalOpen}
        benchmarks={catalog.benchmark ?? []}
        editingGroup={editingGroup}
        onClose={() => setGroupModalOpen(false)}
        onSave={onSaveBenchmarkGroup}
        onDelete={onDeleteBenchmarkGroup}
      />
      <ModelEditorModal
        open={modelModalOpen}
        editingModel={editingModel}
        onClose={() => setModelModalOpen(false)}
        onSave={onSaveModelAsset}
        onDelete={onDeleteModelAsset}
      />
      <AssetEditorModal
        open={assetModalOpen}
        kind={assetModalKind}
        editingAsset={editingDeclarativeAsset}
        onClose={() => setAssetModalOpen(false)}
        onSave={onSaveDeclarativeAsset}
        onDelete={(k, id) => onDeleteAnyAsset(k, id)}
      />
      <AssetUploadModal
        open={uploadModalOpen}
        defaultKind={defaultUploadKind}
        onClose={() => setUploadModalOpen(false)}
        onUploaded={onRefreshCatalog}
      />
    </div>
  );
};

// =========================================================================
// Live Spec Inspectors (Defensive against Open YAML/JSON Shapes)
// =========================================================================

const ModelSpecInspector: React.FC<{
  asset: AssetEnvelope;
  probeResult?: ModelProbeResponse | null;
}> = ({ asset, probeResult }) => {
  const { t } = useI18n();
  const spec = asRecord(asset.spec);
  const caps = asRecord(spec.capabilities);
  const pricing = getModelPricing(asset);
  const stripped = asStringArray(spec.strip_server_tools);
  const roleMap = getModelRoleMap(asset);
  const protocol = asString(spec.protocol) || asString(spec.upstream_protocol) || '—';
  const maxConc = asNumber(spec.max_concurrency, 0);
  const maxOutTokens = asNumber(spec.max_output_tokens, 0);
  const supportedProtocols = asStringArray(caps.supported_protocols);

  return (
    <div className="space-y-4">
      {/* Inline Connectivity Probe Result */}
      {probeResult && (
        <div
          className={`rounded-lg border p-3.5 space-y-2 ${
            probeResult.ok
              ? 'border-emerald-200 dark:border-emerald-800 bg-emerald-50/50 dark:bg-emerald-950/30'
              : 'border-amber-300 dark:border-amber-800 bg-amber-50/50 dark:bg-amber-950/30'
          }`}
        >
          <div className="flex items-center justify-between gap-2 text-[12.5px] font-bold">
            <span
              className={
                probeResult.ok
                  ? 'text-emerald-800 dark:text-emerald-300'
                  : 'text-amber-900 dark:text-amber-200'
              }
            >
              {probeResult.ok
                ? t.modelEditor.probePassSummary
                : probeResult.error || t.modelEditor.probeFailSummary}
            </span>
            {probeResult.recommended_protocol && (
              <span className="font-mono text-[11px] px-2 py-0.5 rounded bg-emerald-600 text-white">
                {t.modelEditor.recommendedBadge}: {probeResult.recommended_protocol}
              </span>
            )}
          </div>
          {probeResult.results.length > 0 && (
            <div className="flex flex-wrap gap-2 font-mono text-[11.5px]">
              {probeResult.results.map((r) => (
                <span
                  key={r.protocol}
                  className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded border ${
                    r.supported
                      ? 'bg-white dark:bg-slate-900 border-emerald-300 dark:border-emerald-700 text-emerald-700 dark:text-emerald-300'
                      : 'bg-white/60 dark:bg-slate-900/60 border-[var(--pb-border)] text-[var(--pb-text-muted)]'
                  }`}
                >
                  {r.supported ? (
                    <CheckCircle2 className="w-3.5 h-3.5 text-emerald-600" />
                  ) : (
                    <XCircle className="w-3.5 h-3.5 text-slate-400" />
                  )}
                  <span>{r.protocol}</span>
                  {r.supported && (
                    <span className="font-semibold">
                      {r.ttft_ms ?? r.latency_ms ?? 0}ms
                    </span>
                  )}
                </span>
              ))}
            </div>
          )}
        </div>
      )}

      <div className="grid grid-cols-2 sm:grid-cols-3 gap-3">
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">{t.catalog.modelFields.provider}</div>
          <div className="font-mono text-[12.5px] font-bold mt-1">
            {asString(spec.provider, roleMap ? 'multi-role' : '—')}
          </div>
        </div>
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">{t.catalog.modelFields.protocol}</div>
          <div className="font-mono text-[12.5px] font-bold mt-1">{protocol}</div>
        </div>
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">{t.catalog.modelFields.upstream}</div>
          <div className="font-mono text-[12px] font-bold mt-1 break-all">
            {asString(spec.upstream_model, '—')}
          </div>
        </div>
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">
            {t.catalog.modelFields.maxConcurrency}
          </div>
          <div className="text-[12px] font-bold mt-1 text-indigo-700 dark:text-indigo-300">
            {maxConc > 0
              ? `${t.catalog.modelFields.concurrencyQueuedPrefix} ${maxConc} ${t.catalog.modelFields.concurrencyQueuedSuffix}`
              : t.catalog.modelFields.concurrencyUnlimited}
          </div>
        </div>
        <div className="surface-panel rounded-lg p-3.5 sm:col-span-2">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">
            {t.catalog.modelFields.maxOutputTokens}
          </div>
          <div className="font-mono text-[12px] font-bold mt-1 text-[var(--pb-text)]">
            {maxOutTokens > 0
              ? `${maxOutTokens.toLocaleString()} tokens`
              : t.catalog.modelFields.maxOutputUnlimited}
          </div>
        </div>
      </div>

      {supportedProtocols.length > 0 && (
        <div className="surface-panel rounded-lg p-3.5 flex flex-wrap items-center gap-2">
          <span className="text-[12px] font-semibold text-[var(--pb-text-muted)]">
            {t.catalog.modelFields.supportedProtocols}:
          </span>
          {supportedProtocols.map((p) => (
            <span
              key={p}
              className={`font-mono text-[11.5px] px-2 py-0.5 rounded border ${
                p === protocol
                  ? 'bg-indigo-50 dark:bg-indigo-950/60 border-indigo-300 dark:border-indigo-700 text-indigo-700 dark:text-indigo-300 font-semibold'
                  : 'bg-[var(--pb-surface)] border-[var(--pb-border)] text-[var(--pb-text-secondary)]'
              }`}
            >
              {p}
            </span>
          ))}
        </div>
      )}

      {/* Native Currency Pricing Breakdown */}
      {pricing && (
        <div className="surface-panel rounded-lg p-4 space-y-2.5">
          <div className="flex items-center justify-between gap-2">
            <span className="text-[12.5px] font-semibold text-[var(--pb-text-secondary)]">
              {t.catalog.modelFields.pricing}
            </span>
            <span className="font-mono text-[11px] px-2 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[var(--pb-text-muted)]">
              {pricing.currency} / {(pricing.per_tokens / 1_000_000).toFixed(0)}M tokens
            </span>
          </div>
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-2.5 font-mono text-[12px] tabular-nums">
            <div className="rounded-md bg-[var(--pb-surface)] border border-[var(--pb-border)] p-2.5">
              <div className="text-[11px] text-[var(--pb-text-muted)]">
                {t.catalog.modelFields.pricingInput}
              </div>
              <div className="font-bold mt-0.5">
                {formatNativeCost(pricing.input, pricing.currency, 3)}
              </div>
            </div>
            <div className="rounded-md bg-[var(--pb-surface)] border border-[var(--pb-border)] p-2.5">
              <div className="text-[11px] text-[var(--pb-text-muted)]">
                {t.catalog.modelFields.pricingOutput}
              </div>
              <div className="font-bold mt-0.5">
                {formatNativeCost(pricing.output, pricing.currency, 3)}
              </div>
            </div>
            <div className="rounded-md bg-[var(--pb-surface)] border border-[var(--pb-border)] p-2.5">
              <div className="text-[11px] text-[var(--pb-text-muted)]">
                {t.catalog.modelFields.pricingCacheRead}
              </div>
              <div className="font-bold text-emerald-700 dark:text-emerald-400 mt-0.5">
                {pricing.cache_read !== undefined
                  ? formatNativeCost(pricing.cache_read, pricing.currency, 3)
                  : '—'}
              </div>
            </div>
            <div className="rounded-md bg-[var(--pb-surface)] border border-[var(--pb-border)] p-2.5">
              <div className="text-[11px] text-[var(--pb-text-muted)]">
                {t.catalog.modelFields.pricingCacheWrite}
              </div>
              <div className="font-bold mt-0.5">
                {pricing.cache_write !== undefined
                  ? formatNativeCost(pricing.cache_write, pricing.currency, 3)
                  : '—'}
              </div>
            </div>
          </div>
        </div>
      )}

      {asString(spec.base_url) && (
        <div className="surface-panel rounded-lg p-3.5 font-mono text-[12px]">
          <span className="text-[var(--pb-text-muted)]">{t.catalog.modelFields.baseUrl}: </span>
          <span className="break-all">{asString(spec.base_url)}</span>
        </div>
      )}

      {roleMap && (
        <div className="surface-panel rounded-lg p-4 space-y-2">
          <div className="text-[12.5px] font-semibold text-indigo-700 dark:text-indigo-300">
            {t.catalog.modelFields.roleMap}
          </div>
          <div className="space-y-1.5">
            {Object.entries(roleMap).map(([slot, mid]) => (
              <div
                key={slot}
                className="flex items-center justify-between gap-2 font-mono text-[12px] px-3 py-1.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)]"
              >
                <span className="font-semibold text-indigo-700 dark:text-indigo-300">{slot}</span>
                <span>→ {mid}</span>
              </div>
            ))}
          </div>
        </div>
      )}

      <div className="surface-panel rounded-lg p-4">
        <div className="text-[12.5px] font-semibold text-[var(--pb-text-secondary)] mb-2">
          {t.catalog.modelFields.strippedTools}
        </div>
        <div className="flex flex-wrap gap-2">
          {stripped.length > 0 ? (
            stripped.map((tool) => (
              <span
                key={tool}
                className="inline-flex items-center gap-1.5 font-mono text-[12px] px-2.5 py-1 rounded bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border border-indigo-200 dark:border-indigo-800"
              >
                <Lock className="w-3 h-3" />
                strip:{tool}
              </span>
            ))
          ) : (
            <span className="text-[12.5px] text-[var(--pb-text-muted)]">
              {t.catalog.modelFields.none}
            </span>
          )}
        </div>
      </div>
    </div>
  );
};

const HarnessSpecInspector: React.FC<{ asset: AssetEnvelope }> = ({ asset }) => {
  const { t } = useI18n();
  const spec = asRecord(asset.spec);
  const binding = asRecord(spec.model_binding);
  const projection = asRecord(spec.context_projection);
  const slots = getModelSlotsFromHarness(asset);
  const rawCmd = spec.invoke_cmd;
  const cmdStr = Array.isArray(rawCmd)
    ? rawCmd.map(String).join(' ')
    : asString(rawCmd);

  return (
    <div className="space-y-4">
      <div className="surface-panel rounded-lg p-4 space-y-2.5 text-[13px]">
        <div className="flex flex-wrap justify-between gap-2">
          <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.image}</span>
          <span className="font-mono text-[12px] break-all">{asString(spec.image, '—')}</span>
        </div>
        {asString(spec.work_dir) && (
          <div className="flex flex-wrap justify-between gap-2">
            <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.workDir}</span>
            <span className="font-mono text-[12px]">{asString(spec.work_dir)}</span>
          </div>
        )}
        <div className="flex flex-wrap justify-between gap-2">
          <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.protocol}</span>
          <span className="font-mono text-[12px] text-cyan-700 dark:text-cyan-300 font-semibold">
            {asString(binding.protocol, '—')}
          </span>
        </div>
        <div className="flex flex-wrap justify-between gap-2">
          <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.binding}</span>
          <span className="font-mono text-[12px]">
            {asString(binding.base_url_env, '—')} / {asString(binding.api_key_env, '—')}
          </span>
        </div>
        {asString(projection.instruction_file) && (
          <div className="flex flex-wrap justify-between gap-2">
            <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.projection}</span>
            <span className="font-mono text-[12px]">{asString(projection.instruction_file)}</span>
          </div>
        )}
      </div>

      {/* Model Role Slots */}
      <div className="surface-panel rounded-lg p-4 space-y-2.5">
        <div className="text-[12.5px] font-semibold text-[var(--pb-text-secondary)]">
          {t.catalog.harnessFields.modelSlots}
        </div>
        <div className="space-y-2">
          {slots.map((s) => (
            <div
              key={s.slot}
              className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 rounded-md bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[12.5px]"
            >
              <div className="flex items-center gap-2">
                <span className="font-semibold text-cyan-800 dark:text-cyan-300">{s.label}</span>
                <code className="font-mono text-[11px] px-1.5 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)]">
                  {s.slot}
                </code>
                <span className="text-[11.5px] text-[var(--pb-text-muted)]">
                  {s.required
                    ? t.catalog.harnessFields.requiredRole
                    : t.catalog.harnessFields.optionalRole}
                </span>
              </div>
              <code className="font-mono text-[11.5px] text-indigo-700 dark:text-indigo-300">
                {s.env_var || '—'}
              </code>
            </div>
          ))}
        </div>
      </div>

      {cmdStr && (
        <pre className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-3.5 font-mono text-[12px] overflow-x-auto">
          $ {cmdStr}
        </pre>
      )}
    </div>
  );
};

const PromptSpecInspector: React.FC<{ asset: AssetEnvelope }> = ({ asset }) => {
  const { t } = useI18n();
  const spec = asRecord(asset.spec);
  const filter = asRecord(spec.target_filter);
  const content = asString(spec.text) || asString(spec.content);
  const search = asString(spec.search);
  const replace = asString(spec.replace);
  const skipAux =
    asBool(spec.skip_auxiliary) ||
    asBool(spec.exclude_auxiliary) ||
    asBool(filter.exclude_auxiliary);

  return (
    <div className="space-y-3.5">
      <div className="flex flex-wrap gap-2">
        <span className="font-mono text-[12px] px-2.5 py-1 rounded bg-amber-50 dark:bg-amber-950/50 text-amber-800 dark:text-amber-300 border border-amber-200 dark:border-amber-800">
          {t.catalog.promptFields.strategy}: {asString(spec.strategy, 'none')}
        </span>
        {asString(spec.layer) && (
          <span className="font-mono text-[12px] px-2.5 py-1 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)]">
            {t.catalog.promptFields.layer}: {asString(spec.layer)}
          </span>
        )}
        {skipAux && (
          <span className="font-mono text-[12px] px-2.5 py-1 rounded bg-emerald-50 dark:bg-emerald-950/50 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800">
            {t.catalog.promptFields.excludeAux}
          </span>
        )}
        {asBool(filter.require_tools) && (
          <span className="font-mono text-[12px] px-2.5 py-1 rounded bg-blue-50 dark:bg-blue-950/50 text-blue-700 dark:text-blue-300 border border-blue-200 dark:border-blue-800">
            {t.catalog.promptFields.requireTools}
          </span>
        )}
      </div>

      {asString(spec.strategy) === 'patch' && (search || replace) ? (
        <div className="space-y-2.5">
          <pre className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-3.5 font-mono text-[12px] leading-relaxed whitespace-pre-wrap">
            {`--- search\n${search}\n+++ replace\n${replace}`}
          </pre>
        </div>
      ) : content ? (
        <pre className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-4 font-mono text-[12.5px] leading-relaxed whitespace-pre-wrap">
          {content}
        </pre>
      ) : (
        <div className="rounded-lg border border-dashed border-[var(--pb-border-strong)] p-5 text-center text-[13px] text-[var(--pb-text-muted)]">
          {t.catalog.promptFields.noContent}
        </div>
      )}
    </div>
  );
};

const ContextSpecInspector: React.FC<{ asset: AssetEnvelope }> = ({ asset }) => {
  const { t } = useI18n();
  const spec = asRecord(asset.spec);
  const corpus = asStringArray(spec.preloaded_corpus);
  const skills = asStringArray(spec.skills);

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap gap-2 font-mono text-[12px]">
        <span className="px-2.5 py-1 rounded bg-emerald-50 dark:bg-emerald-950/50 text-emerald-800 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800">
          {t.catalog.contextFields.discovery}: {asString(spec.discovery, 'none')}
        </span>
        {asString(spec.mount_path) && (
          <span className="px-2.5 py-1 rounded bg-slate-100 dark:bg-slate-800">
            {t.catalog.contextFields.mountPath}: {asString(spec.mount_path)}
          </span>
        )}
        {asBool(spec.read_only) && (
          <span className="px-2.5 py-1 rounded bg-slate-100 dark:bg-slate-800">
            {t.catalog.contextFields.readOnly}
          </span>
        )}
      </div>

      {corpus.length === 0 && skills.length === 0 ? (
        <div className="rounded-lg border border-dashed border-[var(--pb-border-strong)] p-5 text-center text-[13px] text-[var(--pb-text-muted)]">
          {t.catalog.contextFields.emptyDir}
        </div>
      ) : (
        <div className="space-y-3">
          {corpus.length > 0 && (
            <div className="surface-panel rounded-lg p-4 space-y-2">
              <div className="text-[12.5px] font-semibold text-emerald-700 dark:text-emerald-400">
                {t.catalog.contextFields.corpus} ({corpus.length})
              </div>
              <div className="space-y-1.5">
                {corpus.map((c) => (
                  <div
                    key={c}
                    className="font-mono text-[12px] px-3 py-1.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)]"
                  >
                    {c}
                  </div>
                ))}
              </div>
            </div>
          )}

          {skills.length > 0 && (
            <div className="surface-panel rounded-lg p-4 space-y-2">
              <div className="text-[12.5px] font-semibold text-emerald-700 dark:text-emerald-400">
                {t.catalog.contextFields.skills} ({skills.length})
              </div>
              <div className="space-y-1.5">
                {skills.map((s) => (
                  <div
                    key={s}
                    className="font-mono text-[12px] px-3 py-1.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)]"
                  >
                    {s}
                  </div>
                ))}
              </div>
            </div>
          )}
        </div>
      )}
    </div>
  );
};

const ToolsetSpecInspector: React.FC<{ asset: AssetEnvelope }> = ({ asset }) => {
  const { t } = useI18n();
  const spec = asRecord(asset.spec);
  const shared = asStringArray(spec.shared_stateless_tools);
  const rawExcl = Array.isArray(spec.exclusive_pods) ? spec.exclusive_pods : [];

  return (
    <div className="space-y-4">
      <div className="rounded-lg border border-violet-200 dark:border-violet-800 bg-violet-50/50 dark:bg-violet-950/30 p-3.5 flex items-center justify-between gap-2">
        <div className="flex items-center gap-2.5">
          <Cpu className="w-4 h-4 text-violet-600 dark:text-violet-400" />
          <span className="text-[13px] font-semibold">{t.catalog.toolsetFields.exposureMode}</span>
        </div>
        <span className="font-mono text-[12px] font-bold px-2.5 py-0.5 rounded bg-white dark:bg-slate-900 text-violet-700 dark:text-violet-300 border border-violet-200 dark:border-violet-800 uppercase">
          {asString(spec.exposure_mode, 'cli')}
        </span>
      </div>

      {shared.length > 0 && (
        <div className="surface-panel rounded-lg p-4 space-y-2.5">
          <div className="text-[12.5px] font-bold text-emerald-700 dark:text-emerald-400">
            {t.catalog.toolsetFields.sharedTools}
          </div>
          <div className="flex flex-wrap gap-2">
            {shared.map((tool) => (
              <code
                key={tool}
                className="font-mono text-[12px] px-2.5 py-1 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)]"
              >
                {tool}
              </code>
            ))}
          </div>
        </div>
      )}

      {rawExcl.length > 0 && (
        <div className="surface-panel rounded-lg p-4 space-y-2.5">
          <div className="text-[12.5px] font-bold text-violet-700 dark:text-violet-400">
            {t.catalog.toolsetFields.exclusivePods}
          </div>
          <div className="space-y-2">
            {rawExcl.map((raw, idx) => {
              const pod = asRecord(raw);
              const podTools = asStringArray(pod.tools);
              return (
                <div
                  key={idx}
                  className="rounded-lg bg-[var(--pb-surface)] border border-[var(--pb-border)] p-3 flex flex-wrap items-center justify-between gap-2"
                >
                  <div className="space-y-1">
                    <div className="font-mono text-[12.5px] font-bold">
                      {asString(pod.name, `pod-${idx + 1}`)}
                    </div>
                    <div className="flex flex-wrap gap-1.5">
                      {podTools.map((pt) => (
                        <code
                          key={pt}
                          className="font-mono text-[11.5px] px-2 py-0.5 rounded bg-slate-100 dark:bg-slate-800"
                        >
                          {pt}
                        </code>
                      ))}
                    </div>
                  </div>
                  {asBool(pod.attach_netdock) && (
                    <span className="font-mono text-[11px] px-2 py-0.5 rounded bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border border-rose-200 dark:border-rose-800">
                      {t.catalog.toolsetFields.attachNetdock}
                    </span>
                  )}
                </div>
              );
            })}
          </div>
        </div>
      )}
    </div>
  );
};

const NetProfileInspector: React.FC<{
  asset: AssetEnvelope;
}> = ({ asset }) => {
  const { t } = useI18n();
  const mode = getNetProfileMode(asset);
  const switches = getNetSwitches(asset);
  const spec = asRecord(asset.spec);
  const modules = asRecord(spec.modules);
  const domMod = asRecord(modules.domain_url_filter);
  const cutMod = asRecord(modules.time_cutoff);
  const guardMod = asRecord(modules.content_guard);
  const cacheMod = asRecord(modules.snapshot_cache);

  const blockedDomains = [
    ...asStringArray(domMod.block_domains),
    ...asStringArray(domMod.block_url_patterns),
  ];

  const switchKeys: Array<{
    key: 'domain_url_filter' | 'time_cutoff' | 'content_guard' | 'snapshot_cache';
    extra?: string;
  }> = [
    { key: 'domain_url_filter', extra: `${blockedDomains.length} rules` },
    {
      key: 'time_cutoff',
      extra: asString(cutMod.default_before || cutMod.before, 'inherit_from_task'),
    },
    {
      key: 'content_guard',
      extra: `silent HTTP ${asNumber(guardMod.silent_drop_status, 404)}`,
    },
    {
      key: 'snapshot_cache',
      extra: asString(cacheMod.mode, 'record_or_replay'),
    },
  ];

  return (
    <div className="space-y-4">
      <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
        {(['offline', 'filtered_egress', 'full'] as const).map((m) => {
          const active = mode === m;
          const copy = t.catalog.netModes[m];
          return (
            <div
              key={m}
              className={`rounded-lg border p-3.5 text-center ${
                active
                  ? 'border-rose-500 bg-rose-50 dark:bg-rose-950/40 text-[var(--pb-text)]'
                  : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text-muted)] opacity-65'
              }`}
            >
              <Globe
                className={`w-4 h-4 mx-auto mb-1.5 ${
                  active ? 'text-rose-600 dark:text-rose-400' : ''
                }`}
              />
              <div className="font-mono text-[12.5px] font-bold">{copy.title}</div>
              <div className="text-[12px] mt-1">{copy.desc}</div>
            </div>
          );
        })}
      </div>

      <div className="space-y-2.5">
        <div className="text-[13px] font-bold text-[var(--pb-text)]">
          {t.catalog.netSwitchesTitle}
        </div>

        <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
          {switchKeys.map(({ key, extra }) => {
            const on = switches[key];
            const copy = t.catalog.netSwitches[key];
            return (
              <div
                key={key}
                className={`rounded-lg border p-3.5 ${
                  on
                    ? 'border-rose-300 dark:border-rose-800 bg-rose-50/45 dark:bg-rose-950/25'
                    : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)]'
                }`}
              >
                <div className="flex items-center justify-between gap-3">
                  <span className="text-[13px] font-semibold text-[var(--pb-text)]">
                    {copy.label}
                  </span>
                  <span
                    className={`font-mono text-[11px] font-semibold px-2 py-0.5 rounded border shrink-0 ${
                      on
                        ? 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800'
                        : 'bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)] border-[var(--pb-border)]'
                    }`}
                  >
                    {on ? t.catalog.netSwitchOn : t.catalog.netSwitchOff}
                  </span>
                </div>
                <p className="text-[12.5px] text-[var(--pb-text-muted)] mt-1.5 leading-relaxed">
                  {copy.desc}
                </p>
                {extra && (
                  <div className="mt-2 font-mono text-[11.5px] text-rose-700 dark:text-rose-300">
                    {extra}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      </div>

      {blockedDomains.length > 0 && (
        <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3.5">
          <div className="text-[12px] font-semibold text-[var(--pb-text-muted)] mb-2">
            {t.catalog.blockedPatterns}
          </div>
          <div className="flex flex-wrap gap-2">
            {blockedDomains.map((d) => (
              <code
                key={d}
                className="font-mono text-[12px] px-2.5 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)] border border-[var(--pb-border)]"
              >
                {d}
              </code>
            ))}
          </div>
        </div>
      )}
    </div>
  );
};

const BenchmarkSpecInspector: React.FC<{
  asset: AssetEnvelope;
  activeTab: 'instruction' | 'task_toml' | 'prism_toml';
  onChangeTab: (tab: 'instruction' | 'task_toml' | 'prism_toml') => void;
}> = ({ asset, activeTab, onChangeTab }) => {
  const { t } = useI18n();
  const spec = asRecord(asset.spec);
  const instruction = asString(spec.instruction, '');
  const taskToml = asString(spec.task_toml, '');
  const prismToml = asString(spec.prism_toml, '');
  const files = asStringArray(spec.files);

  const tabContent =
    activeTab === 'instruction'
      ? instruction || JSON.stringify(spec, null, 2)
      : activeTab === 'task_toml'
        ? taskToml || '—'
        : prismToml || '—';

  return (
    <div className="space-y-4">
      <div className="rounded-lg border border-sky-200 dark:border-sky-800 bg-sky-50/50 dark:bg-sky-950/30 p-4 flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2">
          <HardDrive className="w-4 h-4 text-sky-600 dark:text-sky-400" />
          <span className="font-mono text-[12.5px] font-bold">
            {t.catalog.benchmarkFields.format}: {asString(spec.format, 'harbor')}
          </span>
        </div>
        <div className="flex flex-wrap gap-2 text-[12px]">
          {asBool(spec.has_environment) && (
            <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-white dark:bg-slate-900 border border-sky-200 dark:border-sky-800 text-sky-800 dark:text-sky-300">
              <CheckCircle2 className="w-3.5 h-3.5 text-emerald-600" />
              {t.catalog.benchmarkFields.hasEnv}
            </span>
          )}
          {asBool(spec.has_tests) && (
            <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-white dark:bg-slate-900 border border-sky-200 dark:border-sky-800 text-sky-800 dark:text-sky-300">
              <CheckCircle2 className="w-3.5 h-3.5 text-emerald-600" />
              {t.catalog.benchmarkFields.hasTests}
            </span>
          )}
          {asBool(spec.has_oracle_solution) && (
            <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-white dark:bg-slate-900 border border-sky-200 dark:border-sky-800 text-sky-800 dark:text-sky-300">
              <CheckCircle2 className="w-3.5 h-3.5 text-emerald-600" />
              {t.catalog.benchmarkFields.hasOracle}
            </span>
          )}
        </div>
      </div>

      <div>
        <div className="flex flex-wrap items-center gap-2 mb-2.5">
          {[
            { id: 'instruction' as const, label: 'instruction.md' },
            { id: 'task_toml' as const, label: 'task.toml' },
            { id: 'prism_toml' as const, label: 'prism.toml' },
          ].map((tab) => (
            <button
              key={tab.id}
              onClick={() => onChangeTab(tab.id)}
              className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md font-mono text-[12px] border transition cursor-pointer ${
                activeTab === tab.id
                  ? 'border-sky-600 bg-sky-600 text-white font-semibold'
                  : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-sky-400'
              }`}
            >
              <FileCode2 className="w-3.5 h-3.5" />
              {tab.label}
            </button>
          ))}
        </div>
        <pre className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-4 font-mono text-[12.5px] leading-relaxed overflow-x-auto whitespace-pre-wrap border border-slate-800 max-h-96">
          {tabContent}
        </pre>
      </div>

      {files.length > 0 && (
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[12px] font-semibold text-[var(--pb-text-muted)] mb-2">
            {t.catalog.benchmarkFields.files} ({files.length})
          </div>
          <div className="flex flex-wrap gap-1.5">
            {files.map((f) => (
              <code
                key={f}
                className="font-mono text-[11.5px] px-2 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)]"
              >
                {f}
              </code>
            ))}
          </div>
        </div>
      )}
    </div>
  );
};

const MCPSpecInspector: React.FC<{ asset: AssetEnvelope }> = ({ asset }) => {
  const { t } = useI18n();
  const spec = asRecord(asset.spec);
  const transport = asString(spec.transport, 'stdio');
  const command = asString(spec.command);
  const args = asStringArray(spec.args);
  const url = asString(spec.url);
  const toolPrefix = asString(spec.tool_prefix);
  const envKeys = Object.keys(asRecord(spec.env));

  return (
    <div className="space-y-4">
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">
            {t.catalog.mcpFields.transport}
          </div>
          <div className="font-mono text-[12.5px] font-bold text-teal-700 dark:text-teal-300 mt-1">
            {transport}
          </div>
        </div>
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">
            {t.catalog.mcpFields.toolPrefix}
          </div>
          <div className="font-mono text-[12.5px] font-bold mt-1">
            {toolPrefix || t.catalog.mcpFields.none}
          </div>
        </div>
      </div>

      {command && (
        <div className="surface-panel rounded-lg p-3.5 space-y-1.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">
            {t.catalog.mcpFields.command}
          </div>
          <pre className="rounded bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] px-3 py-2 font-mono text-[12px] overflow-x-auto">
            {command}
            {args.length > 0 ? ` ${args.join(' ')}` : ''}
          </pre>
        </div>
      )}

      {url && (
        <div className="surface-panel rounded-lg p-3.5 font-mono text-[12px]">
          <span className="text-[var(--pb-text-muted)]">{t.catalog.mcpFields.url}: </span>
          <span className="break-all font-semibold">{url}</span>
        </div>
      )}

      <div className="surface-panel rounded-lg p-3.5 space-y-2">
        <div className="text-[12px] font-semibold text-[var(--pb-text-secondary)]">
          {t.catalog.mcpFields.envKeys} ({envKeys.length})
        </div>
        {envKeys.length > 0 ? (
          <div className="flex flex-wrap gap-1.5">
            {envKeys.map((k) => (
              <code
                key={k}
                className="font-mono text-[11.5px] px-2 py-0.5 rounded bg-teal-50 dark:bg-teal-950/60 text-teal-800 dark:text-teal-300 border border-teal-200 dark:border-teal-800"
              >
                {k}
              </code>
            ))}
          </div>
        ) : (
          <div className="text-[12px] text-[var(--pb-text-muted)]">
            {t.catalog.mcpFields.none}
          </div>
        )}
      </div>
    </div>
  );
};
