import React from 'react';
import { LayoutGrid, List, Pencil, Plus, Search, X } from 'lucide-react';
import type { BenchmarkGroup, DeclarativeAssetKind, DockKind } from '../../types/prism';
import { DOCK_META } from '../../data/dockMeta';
import { useI18n } from '../../i18n';
import { isDeclarativeEditableKind } from './assetBadges';

export interface CatalogFilterToolbarProps {
  activeDock: DockKind;
  totalCount: number;
  filteredCount: number;
  searchQuery: string;
  onChangeSearch: (q: string) => void;
  effectiveViewMode: 'compact' | 'cards';
  onChangeViewMode: (mode: 'compact' | 'cards') => void;
  hasFilters: boolean;
  onClearFilters: () => void;
  benchmarkGroups: BenchmarkGroup[];
  validBenchIdSet: Set<string>;
  activeGroupId: string | null;
  onSelectGroupId: (id: string | null) => void;
  onEditGroup: (grp: BenchmarkGroup) => void;
  onNewGroup: () => void;
  tagCounts: Array<{ tag: string; count: number }>;
  activeTag: string | null;
  onSelectTag: (tag: string | null) => void;
  onAddModel: () => void;
  onAddDeclarative: (kind: DeclarativeAssetKind) => void;
}

export const CatalogFilterToolbar: React.FC<CatalogFilterToolbarProps> = ({
  activeDock,
  totalCount,
  filteredCount,
  searchQuery,
  onChangeSearch,
  effectiveViewMode,
  onChangeViewMode,
  hasFilters,
  onClearFilters,
  benchmarkGroups,
  validBenchIdSet,
  activeGroupId,
  onSelectGroupId,
  onEditGroup,
  onNewGroup,
  tagCounts,
  activeTag,
  onSelectTag,
  onAddModel,
  onAddDeclarative,
}) => {
  const { t } = useI18n();
  const meta = DOCK_META[activeDock];

  return (
    <div className="surface-card rounded-xl p-3 space-y-2.5">
      <div className="flex flex-wrap items-center gap-2">
        <div className="relative flex-1 min-w-[140px]">
          <Search className="w-3.5 h-3.5 text-[var(--pb-text-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
          <input
            type="text"
            value={searchQuery}
            onChange={(e) => onChangeSearch(e.target.value)}
            placeholder={t.catalog.searchPlaceholder}
            className="w-full pl-8 pr-7 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
          />
          {searchQuery && (
            <button
              type="button"
              onClick={() => onChangeSearch('')}
              className="absolute right-2 top-1/2 -translate-y-1/2 text-[var(--pb-text-muted)] hover:text-[var(--pb-text)] cursor-pointer"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          )}
        </div>
        {activeDock === 'model' && (
          <button
            type="button"
            onClick={onAddModel}
            className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-lg bg-indigo-600 hover:bg-indigo-700 text-white text-[12px] font-semibold cursor-pointer shrink-0"
          >
            <Plus className="w-3.5 h-3.5" />
            {t.modelEditor.btnAddModel}
          </button>
        )}
        {isDeclarativeEditableKind(activeDock) && (
          <button
            type="button"
            onClick={() => onAddDeclarative(activeDock)}
            style={{ backgroundColor: meta.hex }}
            className="inline-flex items-center gap-1 px-2.5 py-1.5 rounded-lg text-white hover:opacity-90 text-[12px] font-semibold cursor-pointer shrink-0"
          >
            <Plus className="w-3.5 h-3.5" />
            {activeDock === 'prompt' ? t.assetEditor.btnNewPrompt : t.assetEditor.btnNewAsset}
          </button>
        )}
        <span className="font-mono text-[11.5px] px-2 py-1 rounded-md bg-[var(--pb-surface-2)] border border-[var(--pb-border)] text-[var(--pb-text-secondary)] shrink-0 tabular-nums">
          {t.catalog.showingCount} {filteredCount} / {totalCount}
        </span>
        <div className="inline-flex items-center rounded-md p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] shrink-0">
          <button
            type="button"
            onClick={() => onChangeViewMode('compact')}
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
            onClick={() => onChangeViewMode('cards')}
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
            onClick={onClearFilters}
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
              onClick={() => onSelectGroupId(null)}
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
              {t.groups.allGroups} ({totalCount})
            </button>
          )}

          {benchmarkGroups.map((grp) => {
            const validCount = grp.task_ids.filter((id) => validBenchIdSet.has(id)).length;
            const isAct = activeGroupId === grp.id;
            return (
              <div
                key={grp.id}
                style={isAct ? { backgroundColor: meta.hex, borderColor: meta.hex } : undefined}
                className={`inline-flex items-center rounded-md border text-[11.5px] font-semibold transition ${
                  isAct
                    ? 'text-white'
                    : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-slate-400'
                }`}
              >
                <button
                  type="button"
                  title={grp.description || grp.name}
                  onClick={() => onSelectGroupId(isAct ? null : grp.id)}
                  className="px-2 py-0.5 cursor-pointer"
                >
                  {grp.name} ({validCount})
                </button>
                <button
                  type="button"
                  title={t.groups.editGroup}
                  onClick={(e) => {
                    e.stopPropagation();
                    onEditGroup(grp);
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
            onClick={onNewGroup}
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
            onClick={() => onSelectTag(null)}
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
                onClick={() => onSelectTag(isAct ? null : tag)}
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
  );
};
