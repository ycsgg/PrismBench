import React from 'react';
import type { AssetEnvelope, DockKind } from '../../types/prism';
import { DOCK_META } from '../../data/dockMeta';
import { ContainerBlock } from '../ContainerBlock';
import { useI18n } from '../../i18n';
import { getAssetBadgesAndStatus } from './assetBadges';

export interface CatalogAssetListProps {
  activeDock: DockKind;
  items: AssetEnvelope[];
  selectedAssetId?: string;
  viewMode: 'compact' | 'cards';
  onSelect: (id: string) => void;
}

export const CatalogAssetList: React.FC<CatalogAssetListProps> = ({
  activeDock,
  items,
  selectedAssetId,
  viewMode,
  onSelect,
}) => {
  const { t } = useI18n();
  const meta = DOCK_META[activeDock];

  return (
    <div
      className={`max-h-[calc(100vh-220px)] overflow-y-auto ${
        viewMode === 'compact'
          ? 'rounded-xl border border-[var(--pb-border)] bg-[var(--pb-surface)] p-1.5 space-y-1'
          : 'pr-1 space-y-2.5'
      }`}
    >
      {items.length === 0 ? (
        <div className="p-8 text-center text-[13px] text-[var(--pb-text-muted)]">
          {t.catalog.noMatchingAssets}
        </div>
      ) : viewMode === 'compact' ? (
        items.map((asset) => {
          const isSelected = asset.id === selectedAssetId;
          return (
            <button
              key={asset.id}
              type="button"
              onClick={() => onSelect(asset.id)}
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
        items.map((asset) => {
          const info = getAssetBadgesAndStatus(asset, t.catalog.harnessFields.rolesCount);
          const isSelected = asset.id === selectedAssetId;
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
              onClick={() => onSelect(asset.id)}
            />
          );
        })
      )}
    </div>
  );
};
