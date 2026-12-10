import React, { useEffect, useMemo, useState } from 'react';
import { Plus, Upload } from 'lucide-react';
import type {
  AssetEnvelope,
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
import { asRecord, asString, probeModelProtocol } from '../utils/apiClient';
import { extractTagCounts, filterAssets } from '../utils/assetGroups';
import { AssetEditorModal } from '../components/AssetEditorModal';
import { AssetUploadModal, type UploadTargetKind } from '../components/AssetUploadModal';
import { BenchmarkGroupModal } from '../components/BenchmarkGroupModal';
import { ModelEditorModal } from '../components/ModelEditorModal';
import {
  AssetInspectorHeader,
  AssetSpecInspector,
  CatalogAssetList,
  CatalogFilterToolbar,
  isDeclarativeEditableKind,
  type BenchmarkDocTab,
} from '../components/inspectors';
import { useI18n } from '../i18n';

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
  uploadModalOpen: boolean;
  onOpenUploadModal: () => void;
  onCloseUploadModal: () => void;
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
  uploadModalOpen,
  onOpenUploadModal,
  onCloseUploadModal,
}) => {
  const { t, dockShort } = useI18n();
  const items = catalog[activeDock] ?? [];
  const [selectedIdByDock, setSelectedIdByDock] = useState<Partial<Record<DockKind, string>>>({});
  const [benchDocTab, setBenchDocTab] = useState<BenchmarkDocTab>('instruction');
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

  // Declarative asset editor & delete confirmation state
  const [assetModalOpen, setAssetModalOpen] = useState(false);
  const [assetModalKind, setAssetModalKind] = useState<DeclarativeAssetKind>('prompt');
  const [editingDeclarativeAsset, setEditingDeclarativeAsset] = useState<AssetEnvelope | null>(
    null
  );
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

  useEffect(() => {
    setSearchQuery('');
    setActiveGroupId(null);
    setActiveTag(null);
  }, [activeDock]);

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

  const handleProbeModel = async (asset: AssetEnvelope) => {
    const sp = asRecord(asset.spec);
    const bUrl = asString(sp.base_url);
    const upModel = asString(sp.upstream_model);
    if (!bUrl || !upModel) return;
    setProbingModelId(asset.id);
    try {
      const res = await probeModelProtocol({
        base_url: bUrl,
        upstream_model: upModel,
        api_key: asString(sp.api_key) || undefined,
        api_key_env: asString(sp.api_key_env) || undefined,
        model_id: asset.id,
        protocol: 'auto',
      });
      setProbeByModelId((prev) => ({ ...prev, [asset.id]: res }));
    } catch (err) {
      setProbeByModelId((prev) => ({
        ...prev,
        [asset.id]: {
          ok: false,
          results: [],
          error: err instanceof Error ? err.message : t.common.loadError,
        },
      }));
    } finally {
      setProbingModelId(null);
    }
  };

  const handleConfirmDeleteModel = async (id: string) => {
    setDeleteError(null);
    setDeletingModelId(id);
    try {
      await onDeleteModelAsset(id);
      setConfirmDeleteKey(null);
    } catch (err) {
      setDeleteError(err instanceof Error ? err.message : String(err));
    } finally {
      setDeletingModelId(null);
    }
  };

  const handleConfirmDeleteAsset = async (kind: DockKind, id: string, assetKey: string) => {
    setDeleteError(null);
    setDeletingAssetKey(assetKey);
    try {
      await onDeleteAnyAsset(kind, id);
      setConfirmDeleteKey(null);
    } catch (err) {
      setDeleteError(err instanceof Error ? err.message : String(err));
    } finally {
      setDeletingAssetKey(null);
    }
  };

  return (
    <div className="space-y-5">
      {/* 8-Dock Single-Row Tab Rail */}
      <div className="surface-card rounded-xl p-2">
        <div className="flex flex-nowrap items-center gap-2 overflow-x-auto">
          {DOCK_ORDER.map((kind) => {
            const m = DOCK_META[kind];
            const active = kind === activeDock;
            return (
              <button
                key={kind}
                onClick={() => onChangeDock(kind)}
                style={active ? { backgroundColor: m.hex, borderColor: m.hex } : undefined}
                className={`flex items-center gap-2 px-3 py-1.5 rounded-lg border text-[13px] font-semibold whitespace-nowrap shrink-0 transition cursor-pointer ${
                  active
                    ? 'text-white'
                    : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-slate-400 hover:text-[var(--pb-text)]'
                }`}
              >
                <span
                  className="w-2.5 h-2.5 rounded-[2px] shrink-0"
                  style={{ backgroundColor: active ? '#FFFFFF' : m.hex }}
                />
                <span className="font-mono text-[11px] opacity-80">{m.isoPrefix}</span>
                <span>{dockShort(kind)}</span>
                <span
                  className={`font-mono text-[11px] px-1.5 py-0.5 rounded tabular-nums ${
                    active ? 'bg-white/20 text-white' : 'bg-slate-200/70 dark:bg-slate-700'
                  }`}
                >
                  {(catalog[kind] ?? []).length}
                </span>
              </button>
            );
          })}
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
                {activeDock === 'prompt' ? t.assetEditor.btnNewPrompt : t.assetEditor.btnNewAsset}
              </button>
            )}
            <button
              type="button"
              onClick={onOpenUploadModal}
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
            <CatalogFilterToolbar
              activeDock={activeDock}
              totalCount={items.length}
              filteredCount={filteredItems.length}
              searchQuery={searchQuery}
              onChangeSearch={setSearchQuery}
              effectiveViewMode={effectiveViewMode}
              onChangeViewMode={(mode) =>
                setViewModeByDock((prev) => ({ ...prev, [activeDock]: mode }))
              }
              hasFilters={hasFilters}
              onClearFilters={() => {
                setSearchQuery('');
                setActiveGroupId(null);
                setActiveTag(null);
              }}
              benchmarkGroups={benchmarkGroups}
              validBenchIdSet={validBenchIdSet}
              activeGroupId={activeGroupId}
              onSelectGroupId={setActiveGroupId}
              onEditGroup={(grp) => {
                setEditingGroup(grp);
                setGroupModalOpen(true);
              }}
              onNewGroup={() => {
                setEditingGroup(null);
                setGroupModalOpen(true);
              }}
              tagCounts={tagCounts}
              activeTag={activeTag}
              onSelectTag={setActiveTag}
              onAddModel={() => {
                setEditingModel(null);
                setModelModalOpen(true);
              }}
              onAddDeclarative={openNewDeclarativeEditor}
            />

            <CatalogAssetList
              activeDock={activeDock}
              items={filteredItems}
              selectedAssetId={selectedAsset?.id}
              viewMode={effectiveViewMode}
              onSelect={handleSelect}
            />
          </div>

          {/* Right Inspector */}
          <div className="xl:col-span-7 xl:sticky xl:top-20 surface-card rounded-xl p-5">
            {selectedAsset && (
              <div className="space-y-5">
                <AssetInspectorHeader
                  asset={selectedAsset}
                  probingModelId={probingModelId}
                  deletingModelId={deletingModelId}
                  confirmDeleteKey={confirmDeleteKey}
                  deletingAssetKey={deletingAssetKey}
                  deleteError={deleteError}
                  onProbeModel={(a) => void handleProbeModel(a)}
                  onEditModel={(a) => {
                    setEditingModel(a);
                    setModelModalOpen(true);
                  }}
                  onEditDeclarative={openEditDeclarativeEditor}
                  onRequestDelete={(key) => {
                    setDeleteError(null);
                    setConfirmDeleteKey(key);
                  }}
                  onConfirmDeleteModel={(id) => void handleConfirmDeleteModel(id)}
                  onConfirmDeleteAsset={(k, id, key) => void handleConfirmDeleteAsset(k, id, key)}
                />

                <AssetSpecInspector
                  asset={selectedAsset}
                  probeResult={probeByModelId[selectedAsset.id] ?? null}
                  benchDocTab={benchDocTab}
                  onChangeBenchDocTab={setBenchDocTab}
                />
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
        onClose={onCloseUploadModal}
        onUploaded={onRefreshCatalog}
      />
    </div>
  );
};
