import React, { useEffect, useMemo, useState } from 'react';
import { Check, FolderPlus, Search, Trash2, X } from 'lucide-react';
import type {
  AssetEnvelope,
  BenchmarkGroup,
  BenchmarkGroupInput,
} from '../types/prism';
import { extractTagCounts, filterAssets } from '../utils/assetGroups';
import { useI18n } from '../i18n';

interface BenchmarkGroupModalProps {
  open: boolean;
  benchmarks: AssetEnvelope[];
  editingGroup?: BenchmarkGroup | null;
  initialTaskIds?: string[];
  onClose: () => void;
  onSave: (payload: BenchmarkGroupInput, editingId?: string) => Promise<void>;
  onDelete?: (id: string) => Promise<void>;
}

export const BenchmarkGroupModal: React.FC<BenchmarkGroupModalProps> = ({
  open,
  benchmarks,
  editingGroup,
  initialTaskIds,
  onClose,
  onSave,
  onDelete,
}) => {
  const { t } = useI18n();
  const [name, setName] = useState('');
  const [description, setDescription] = useState('');
  const [selectedIds, setSelectedIds] = useState<string[]>([]);
  const [search, setSearch] = useState('');
  const [activeTag, setActiveTag] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const validIdSet = useMemo(() => new Set(benchmarks.map((b) => b.id)), [benchmarks]);

  useEffect(() => {
    if (!open) return;
    setError(null);
    setSearch('');
    setActiveTag(null);
    if (editingGroup) {
      setName(editingGroup.name);
      setDescription(editingGroup.description ?? '');
      setSelectedIds(editingGroup.task_ids.filter((id) => validIdSet.has(id)));
    } else {
      setName('');
      setDescription('');
      setSelectedIds((initialTaskIds ?? []).filter((id) => validIdSet.has(id)));
    }
  }, [open, editingGroup, initialTaskIds, validIdSet]);

  const tagCounts = useMemo(() => extractTagCounts(benchmarks), [benchmarks]);
  const filtered = useMemo(
    () =>
      filterAssets(benchmarks, {
        query: search,
        activeTag,
      }),
    [benchmarks, search, activeTag]
  );

  if (!open) return null;

  const selectedSet = new Set(selectedIds);

  const toggleTask = (id: string) => {
    setSelectedIds((prev) =>
      prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]
    );
  };

  const selectAllFiltered = () => {
    const filteredIds = filtered.map((b) => b.id);
    setSelectedIds((prev) => Array.from(new Set([...prev, ...filteredIds])));
  };

  const clearAll = () => {
    setSelectedIds([]);
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    const trimmedName = name.trim();
    if (!trimmedName) {
      setError(t.groups.nameRequired);
      return;
    }
    if (selectedIds.length === 0) {
      setError(t.groups.tasksRequired);
      return;
    }
    setSaving(true);
    setError(null);
    try {
      await onSave(
        {
          name: trimmedName,
          description: description.trim() || undefined,
          task_ids: selectedIds,
        },
        editingGroup?.id
      );
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : t.common.loadError);
    } finally {
      setSaving(false);
    }
  };

  const handleDelete = async () => {
    if (!editingGroup || !onDelete) return;
    setDeleting(true);
    setError(null);
    try {
      await onDelete(editingGroup.id);
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : t.common.loadError);
    } finally {
      setDeleting(false);
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/45 backdrop-blur-[1px] p-4"
      onClick={onClose}
    >
      <form
        onSubmit={(e) => void handleSubmit(e)}
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-2xl rounded-xl border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] shadow-xl overflow-hidden flex flex-col max-h-[88vh]"
      >
        {/* Modal Header */}
        <div className="px-5 py-3.5 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex items-center justify-between gap-3">
          <div className="flex items-center gap-2 text-[14.5px] font-bold text-[var(--pb-text)]">
            <FolderPlus className="w-4 h-4 text-sky-600 dark:text-sky-400" />
            <span>{editingGroup ? t.groups.editGroup : t.groups.newGroup}</span>
          </div>
          <button
            type="button"
            onClick={onClose}
            className="p-1 rounded-md text-[var(--pb-text-muted)] hover:text-[var(--pb-text)] hover:bg-[var(--pb-surface)] cursor-pointer"
          >
            <X className="w-4 h-4" />
          </button>
        </div>

        {/* Modal Body */}
        <div className="p-5 space-y-4 overflow-y-auto flex-1">
          {error && (
            <div className="rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 px-3 py-2 text-[12.5px] text-rose-700 dark:text-rose-300">
              {error}
            </div>
          )}

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
            <div>
              <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                {t.groups.groupName} *
              </label>
              <input
                type="text"
                autoFocus
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder={t.groups.groupNamePlaceholder}
                className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[13px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
              />
            </div>
            <div>
              <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                {t.groups.groupDesc}
              </label>
              <input
                type="text"
                value={description}
                onChange={(e) => setDescription(e.target.value)}
                placeholder={t.groups.groupDescPlaceholder}
                className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[13px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
              />
            </div>
          </div>

          {/* Task Selection Section */}
          <div className="space-y-2.5">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <span className="text-[12.5px] font-bold text-[var(--pb-text)]">
                  {t.groups.selectTasksLabel}
                </span>
                <span className="font-mono text-[11.5px] px-2 py-0.5 rounded bg-sky-50 dark:bg-sky-950/60 border border-sky-200 dark:border-sky-800 text-sky-700 dark:text-sky-300 font-semibold tabular-nums">
                  {t.groups.selectedCount} {selectedIds.length} / {benchmarks.length}
                </span>
              </div>
              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  disabled={filtered.length === 0}
                  onClick={selectAllFiltered}
                  className="px-2 py-1 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] hover:border-blue-500 text-[11.5px] font-semibold text-blue-700 dark:text-blue-400 disabled:opacity-40 cursor-pointer"
                >
                  {t.groups.selectAllFiltered} ({filtered.length})
                </button>
                <button
                  type="button"
                  disabled={selectedIds.length === 0}
                  onClick={clearAll}
                  className="px-2 py-1 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] hover:border-rose-400 text-[11.5px] font-semibold text-[var(--pb-text-secondary)] hover:text-rose-600 disabled:opacity-40 cursor-pointer"
                >
                  {t.groups.clearAll}
                </button>
              </div>
            </div>

            {/* Search + Tag Filter */}
            <div className="space-y-2">
              <div className="relative">
                <Search className="w-3.5 h-3.5 text-[var(--pb-text-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
                <input
                  type="text"
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                  placeholder={t.builder.searchPlaceholder}
                  className="w-full pl-8 pr-7 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
                />
                {search && (
                  <button
                    type="button"
                    onClick={() => setSearch('')}
                    className="absolute right-2 top-1/2 -translate-y-1/2 text-[var(--pb-text-muted)] hover:text-[var(--pb-text)] cursor-pointer"
                  >
                    <X className="w-3.5 h-3.5" />
                  </button>
                )}
              </div>

              {tagCounts.length > 0 && (
                <div className="flex flex-wrap gap-1.5">
                  <button
                    type="button"
                    onClick={() => setActiveTag(null)}
                    className={`px-2 py-0.5 rounded font-mono text-[11px] border transition cursor-pointer ${
                      activeTag === null
                        ? 'bg-blue-600 border-blue-600 text-white font-semibold'
                        : 'bg-[var(--pb-surface-2)] border-[var(--pb-border)] text-[var(--pb-text-muted)] hover:border-slate-400'
                    }`}
                  >
                    {t.builder.allTags}
                  </button>
                  {tagCounts.slice(0, 12).map(({ tag, count }) => {
                    const active = activeTag === tag;
                    return (
                      <button
                        key={tag}
                        type="button"
                        onClick={() => setActiveTag(active ? null : tag)}
                        className={`px-2 py-0.5 rounded font-mono text-[11px] border transition cursor-pointer ${
                          active
                            ? 'bg-blue-600 border-blue-600 text-white font-semibold'
                            : 'bg-[var(--pb-surface-2)] border-[var(--pb-border)] text-[var(--pb-text-secondary)] hover:border-blue-400'
                        }`}
                      >
                        {tag} <span className="opacity-70">{count}</span>
                      </button>
                    );
                  })}
                </div>
              )}
            </div>

            {/* Compact Checklist */}
            <div className="max-h-[280px] overflow-y-auto rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface)] p-1.5 space-y-1">
              {filtered.length === 0 ? (
                <div className="py-8 text-center text-[12.5px] text-[var(--pb-text-muted)]">
                  {t.builder.noMatchingCards}
                </div>
              ) : (
                filtered.map((b) => {
                  const checked = selectedSet.has(b.id);
                  return (
                    <button
                      key={b.id}
                      type="button"
                      onClick={() => toggleTask(b.id)}
                      className={`w-full h-[34px] px-2.5 rounded-md border flex items-center gap-2 text-left transition cursor-pointer ${
                        checked
                          ? 'bg-[#F0F9FF] dark:bg-sky-500/16 border-sky-500 dark:border-sky-400'
                          : 'border-transparent bg-transparent hover:bg-[var(--pb-surface-2)]'
                      }`}
                    >
                      <span
                        className={`inline-flex items-center justify-center w-4 h-4 rounded border shrink-0 ${
                          checked
                            ? 'bg-sky-600 border-sky-600 text-white'
                            : 'border-slate-300 dark:border-slate-600 bg-white dark:bg-slate-900'
                        }`}
                      >
                        {checked && <Check className="w-2.5 h-2.5 stroke-[3]" />}
                      </span>
                      <span className="text-[12.5px] font-semibold text-[var(--pb-text)] truncate flex-1 min-w-0">
                        {b.name}
                      </span>
                      <span className="font-mono text-[11px] text-[var(--pb-text-muted)] truncate max-w-[160px] shrink-0">
                        {b.id}
                      </span>
                    </button>
                  );
                })
              )}
            </div>
          </div>
        </div>

        {/* Modal Footer */}
        <div className="px-5 py-3 border-t border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex items-center justify-between gap-3">
          <div>
            {editingGroup && onDelete && (
              <button
                type="button"
                disabled={deleting || saving}
                onClick={() => void handleDelete()}
                className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-rose-200 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/40 hover:bg-rose-100 disabled:opacity-50 text-rose-700 dark:text-rose-300 text-[12.5px] font-semibold cursor-pointer"
              >
                <Trash2 className="w-3.5 h-3.5" />
                {deleting ? t.groups.deleting : t.groups.btnDelete}
              </button>
            )}
          </div>
          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={onClose}
              className="px-3.5 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-slate-400 text-[12.5px] font-semibold text-[var(--pb-text-secondary)] cursor-pointer"
            >
              {t.groups.btnCancel}
            </button>
            <button
              type="submit"
              disabled={saving || deleting}
              className="px-4 py-1.5 rounded-lg bg-blue-600 hover:bg-blue-700 disabled:opacity-50 text-white text-[12.5px] font-semibold cursor-pointer"
            >
              {saving ? t.groups.btnSaving : t.groups.btnSave}
            </button>
          </div>
        </div>
      </form>
    </div>
  );
};
