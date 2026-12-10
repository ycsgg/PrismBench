import React from 'react';
import { GitBranch, Plus, X } from 'lucide-react';
import type { ComposableDockConfig, ComposableDockKind } from '../../types/prism';
import { DOCK_META } from '../../data/dockMeta';
import { useI18n } from '../../i18n';

export interface ComposableModeSwitchProps {
  dock: ComposableDockKind;
  cfg: ComposableDockConfig;
  onSelectMode: (mode: 'mount_ablate' | 'variants') => void;
}

export const ComposableModeSwitch: React.FC<ComposableModeSwitchProps> = ({
  dock,
  cfg,
  onSelectMode,
}) => {
  const { t } = useI18n();
  const hex = DOCK_META[dock].hex;

  return (
    <div className="inline-flex items-center rounded-lg p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)]">
      <button
        onClick={() => onSelectMode('mount_ablate')}
        className={`px-2.5 py-1 rounded-md text-[12px] font-semibold transition cursor-pointer ${
          cfg.mode === 'mount_ablate'
            ? 'text-white'
            : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
        }`}
        style={cfg.mode === 'mount_ablate' ? { backgroundColor: hex } : undefined}
      >
        {t.builder.modeMountAblate}
      </button>
      <button
        onClick={() => onSelectMode('variants')}
        className={`px-2.5 py-1 rounded-md text-[12px] font-semibold transition cursor-pointer ${
          cfg.mode === 'variants'
            ? 'text-white'
            : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
        }`}
        style={cfg.mode === 'variants' ? { backgroundColor: hex } : undefined}
      >
        {t.builder.modeVariants}
      </button>
    </div>
  );
};

export interface ComposableDockPanelProps {
  dock: ComposableDockKind;
  cfg: ComposableDockConfig;
  activeVarIdx: number;
  onSelectVariant: (idx: number) => void;
  onAddVariant: () => void;
  onDeleteVariant: (idx: number) => void;
  onRenameVariant: (idx: number, name: string) => void;
}

export const ComposableDockPanel: React.FC<ComposableDockPanelProps> = ({
  dock,
  cfg,
  activeVarIdx,
  onSelectVariant,
  onAddVariant,
  onDeleteVariant,
  onRenameVariant,
}) => {
  const { t } = useI18n();
  if (cfg.mode !== 'variants') return null;

  const activeVariant = cfg.variants[activeVarIdx] ?? null;

  return (
    <div className="rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] p-3 space-y-2.5">
      <div className="flex flex-wrap items-center gap-2">
        {cfg.variants.map((v, idx) => {
          const isCur = idx === activeVarIdx;
          return (
            <div
              key={v.id}
              className={`inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1 text-[12px] font-semibold transition ${
                isCur
                  ? 'text-white border-transparent'
                  : 'bg-[var(--pb-surface)] border-[var(--pb-border)] text-[var(--pb-text-secondary)] hover:border-slate-400'
              }`}
              style={isCur ? { backgroundColor: DOCK_META[dock].hex } : undefined}
            >
              <button
                onClick={() => onSelectVariant(idx)}
                className="cursor-pointer inline-flex items-center gap-1.5"
              >
                <GitBranch className="w-3 h-3" />
                <span>{v.name}</span>
                <span className="font-mono text-[11px] opacity-80">({v.items.length})</span>
              </button>
              {cfg.variants.length > 1 && (
                <button
                  onClick={() => onDeleteVariant(idx)}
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
          onClick={onAddVariant}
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
            onChange={(e) => onRenameVariant(activeVarIdx, e.target.value)}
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
  );
};
