import React from 'react';
import { Activity, Pencil, Trash2 } from 'lucide-react';
import type { AssetEnvelope, DockKind } from '../../types/prism';
import { DOCK_META } from '../../data/dockMeta';
import { useI18n } from '../../i18n';
import { isDeclarativeEditableKind } from './assetBadges';

export interface AssetInspectorHeaderProps {
  asset: AssetEnvelope;
  probingModelId: string | null;
  deletingModelId: string | null;
  confirmDeleteKey: string | null;
  deletingAssetKey: string | null;
  deleteError: string | null;
  onProbeModel: (asset: AssetEnvelope) => void;
  onEditModel: (asset: AssetEnvelope) => void;
  onEditDeclarative: (asset: AssetEnvelope) => void;
  onRequestDelete: (key: string | null) => void;
  onConfirmDeleteModel: (id: string) => void;
  onConfirmDeleteAsset: (kind: DockKind, id: string, assetKey: string) => void;
}

export const AssetInspectorHeader: React.FC<AssetInspectorHeaderProps> = ({
  asset,
  probingModelId,
  deletingModelId,
  confirmDeleteKey,
  deletingAssetKey,
  deleteError,
  onProbeModel,
  onEditModel,
  onEditDeclarative,
  onRequestDelete,
  onConfirmDeleteModel,
  onConfirmDeleteAsset,
}) => {
  const { t } = useI18n();
  const meta = DOCK_META[asset.kind];
  const assetKey = `${asset.kind}:${asset.id}`;

  return (
    <>
      <div className="flex flex-wrap items-start justify-between gap-3 pb-4 border-b border-[var(--pb-border)]">
        <div>
          <div className="flex flex-wrap items-center gap-2">
            <span className={`font-mono text-[11.5px] px-2 py-0.5 rounded ${meta.badgeClass}`}>
              {meta.isoPrefix} · {asset.id}
            </span>
            {asset.source_path && (
              <span className="font-mono text-[11.5px] text-[var(--pb-text-muted)]">
                {asset.source_path}
              </span>
            )}
          </div>
          <h3 className="text-[17px] font-bold mt-2">{asset.name}</h3>
          {asset.description && (
            <p className="text-[13px] text-[var(--pb-text-secondary)] mt-1 leading-relaxed">
              {asset.description}
            </p>
          )}
        </div>

        {asset.kind === 'model' ? (
          <div className="flex flex-wrap items-center gap-2 shrink-0">
            <button
              type="button"
              disabled={probingModelId === asset.id}
              onClick={() => onProbeModel(asset)}
              className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50 dark:bg-blue-950/50 hover:bg-blue-100 disabled:opacity-50 text-blue-700 dark:text-blue-300 text-[12px] font-semibold cursor-pointer"
            >
              <Activity
                className={`w-3.5 h-3.5 ${probingModelId === asset.id ? 'animate-pulse' : ''}`}
              />
              {probingModelId === asset.id
                ? t.modelEditor.testing
                : t.modelEditor.btnTestConnectivity}
            </button>

            <button
              type="button"
              onClick={() => onEditModel(asset)}
              className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-indigo-500 text-[12px] font-semibold text-[var(--pb-text-secondary)] hover:text-indigo-700 cursor-pointer"
            >
              <Pencil className="w-3.5 h-3.5" />
              {t.modelEditor.btnEdit}
            </button>

            {confirmDeleteKey === assetKey ? (
              <div className="inline-flex items-center gap-1.5 px-2 py-1 rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 text-[11.5px]">
                <span className="font-semibold text-rose-700 dark:text-rose-300">
                  {t.assetEditor.confirmDelete}
                </span>
                <button
                  type="button"
                  disabled={deletingModelId === asset.id}
                  onClick={() => onConfirmDeleteModel(asset.id)}
                  className="px-2 py-0.5 rounded bg-rose-600 hover:bg-rose-700 disabled:opacity-50 text-white font-semibold cursor-pointer"
                >
                  {t.monitor.confirmYes}
                </button>
                <button
                  type="button"
                  disabled={deletingModelId === asset.id}
                  onClick={() => onRequestDelete(null)}
                  className="px-2 py-0.5 rounded border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[var(--pb-text-secondary)] font-semibold cursor-pointer"
                >
                  {t.monitor.confirmCancel}
                </button>
              </div>
            ) : (
              <button
                type="button"
                disabled={deletingModelId === asset.id}
                onClick={() => onRequestDelete(assetKey)}
                className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-rose-200 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/40 hover:bg-rose-100 disabled:opacity-50 text-rose-700 dark:text-rose-300 text-[12px] font-semibold cursor-pointer"
              >
                <Trash2 className="w-3.5 h-3.5" />
                {t.modelEditor.btnDelete}
              </button>
            )}
          </div>
        ) : (
          <div className="flex flex-wrap items-center gap-2 shrink-0">
            {isDeclarativeEditableKind(asset.kind) && (
              <button
                type="button"
                onClick={() => onEditDeclarative(asset)}
                className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[12px] font-semibold text-[var(--pb-text-secondary)] hover:text-blue-700 cursor-pointer"
              >
                <Pencil className="w-3.5 h-3.5" />
                {t.assetEditor.btnEdit}
              </button>
            )}

            {confirmDeleteKey === assetKey ? (
              <div className="inline-flex items-center gap-1.5 px-2 py-1 rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 text-[11.5px]">
                <span className="font-semibold text-rose-700 dark:text-rose-300">
                  {t.assetEditor.confirmDelete}
                </span>
                <button
                  type="button"
                  disabled={deletingAssetKey === assetKey}
                  onClick={() => onConfirmDeleteAsset(asset.kind, asset.id, assetKey)}
                  className="px-2 py-0.5 rounded bg-rose-600 hover:bg-rose-700 disabled:opacity-50 text-white font-semibold cursor-pointer"
                >
                  {t.monitor.confirmYes}
                </button>
                <button
                  type="button"
                  disabled={deletingAssetKey === assetKey}
                  onClick={() => onRequestDelete(null)}
                  className="px-2 py-0.5 rounded border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[var(--pb-text-secondary)] font-semibold cursor-pointer"
                >
                  {t.monitor.confirmCancel}
                </button>
              </div>
            ) : (
              <button
                type="button"
                onClick={() => onRequestDelete(assetKey)}
                className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-lg border border-rose-200 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/40 hover:bg-rose-100 text-rose-700 dark:text-rose-300 text-[12px] font-semibold cursor-pointer"
              >
                <Trash2 className="w-3.5 h-3.5" />
                {t.assetEditor.btnDelete}
              </button>
            )}
          </div>
        )}
      </div>

      {deleteError && (
        <div className="px-3 py-2 rounded-lg border border-rose-200 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 text-rose-700 dark:text-rose-300 text-[12px] font-mono">
          {deleteError}
        </div>
      )}
    </>
  );
};
