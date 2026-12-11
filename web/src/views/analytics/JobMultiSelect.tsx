import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  AlertTriangle,
  Check,
  ChevronDown,
  Layers,
  Loader2,
  Search,
  X,
} from 'lucide-react';
import type { Job } from '../../types/prism';
import type { BenchmarkAlignMode } from '../../utils/multiJobAnalytics';
import { useI18n } from '../../i18n';

function jobStatusBadgeClass(status: string): string {
  switch (status) {
    case 'completed':
      return 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800';
    case 'running':
      return 'bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 border-blue-200 dark:border-blue-800';
    case 'paused':
      return 'bg-violet-50 dark:bg-violet-950/60 text-violet-700 dark:text-violet-300 border-violet-200 dark:border-violet-800';
    case 'failed':
    case 'error':
      return 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800';
    case 'cancelled':
    case 'canceled':
      return 'bg-slate-100 dark:bg-slate-800 text-slate-500 border-slate-200 dark:border-slate-700';
    default:
      return 'bg-slate-100 dark:bg-slate-800 text-slate-600 dark:text-slate-300 border-slate-200 dark:border-slate-700';
  }
}

export interface JobMultiSelectProps {
  jobs: Job[];
  selectedJobIds: string[];
  onChangeSelectedJobIds: (jobIds: string[]) => void;
}

export const JobMultiSelect: React.FC<JobMultiSelectProps> = ({
  jobs,
  selectedJobIds,
  onChangeSelectedJobIds,
}) => {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const [search, setSearch] = useState('');
  const containerRef = useRef<HTMLDivElement | null>(null);
  const searchInputRef = useRef<HTMLInputElement | null>(null);

  const selectedSet = useMemo(() => new Set(selectedJobIds), [selectedJobIds]);
  const primaryJob = useMemo(
    () => jobs.find((j) => j.id === selectedJobIds[0]) ?? jobs[0] ?? null,
    [jobs, selectedJobIds]
  );
  const isMultiJob = selectedJobIds.length > 1;
  const showSearch = jobs.length > 5;

  const filteredJobs = useMemo(() => {
    const q = search.trim().toLowerCase();
    if (!q) return jobs;
    return jobs.filter(
      (j) =>
        (j.name ?? '').toLowerCase().includes(q) ||
        j.id.toLowerCase().includes(q) ||
        (j.status ?? '').toLowerCase().includes(q)
    );
  }, [jobs, search]);

  useEffect(() => {
    if (!open) return;
    const handleOutside = (e: MouseEvent) => {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setOpen(false);
      }
    };
    const handleKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setOpen(false);
    };
    document.addEventListener('mousedown', handleOutside);
    document.addEventListener('keydown', handleKeyDown);
    return () => {
      document.removeEventListener('mousedown', handleOutside);
      document.removeEventListener('keydown', handleKeyDown);
    };
  }, [open]);

  useEffect(() => {
    if (open && showSearch) {
      window.setTimeout(() => searchInputRef.current?.focus(), 0);
    }
    if (!open) {
      setSearch('');
    }
  }, [open, showSearch]);

  const toggleJob = (jobId: string) => {
    if (selectedSet.has(jobId)) {
      if (selectedJobIds.length <= 1) return; // always keep at least 1 selected
      onChangeSelectedJobIds(selectedJobIds.filter((id) => id !== jobId));
    } else {
      onChangeSelectedJobIds([...selectedJobIds, jobId]);
    }
  };

  const handleSelectAll = () => {
    const targetIds = filteredJobs.map((j) => j.id);
    if (targetIds.length === 0) return;
    const merged = Array.from(new Set([...selectedJobIds, ...targetIds]));
    onChangeSelectedJobIds(merged);
  };

  const handleResetToCurrent = () => {
    const currentId = selectedJobIds[0] ?? jobs[0]?.id;
    if (currentId) {
      onChangeSelectedJobIds([currentId]);
    }
  };

  const triggerLabel = isMultiJob
    ? t.analytics.experimentsAggregated.replace('{count}', String(selectedJobIds.length))
    : primaryJob
      ? `${primaryJob.name || primaryJob.id} · ${primaryJob.id} (${primaryJob.total_trials})`
      : '';

  return (
    <div className="relative" ref={containerRef}>
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        aria-haspopup="listbox"
        aria-expanded={open}
        className={`inline-flex items-center gap-2 px-3 py-1.5 rounded-lg border text-[12.5px] transition cursor-pointer max-w-[360px] ${
          isMultiJob
            ? 'border-blue-300 dark:border-blue-700 bg-blue-50/80 dark:bg-blue-950/50 text-blue-700 dark:text-blue-300 font-semibold'
            : 'border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[var(--pb-text)] font-mono hover:border-blue-400'
        }`}
      >
        {isMultiJob && <Layers className="w-3.5 h-3.5 shrink-0" />}
        <span className="truncate">{triggerLabel}</span>
        <ChevronDown
          className={`w-3.5 h-3.5 shrink-0 text-[var(--pb-text-muted)] transition-transform ${
            open ? 'rotate-180' : ''
          }`}
        />
      </button>

      {open && (
        <div className="absolute right-0 mt-1.5 w-[390px] max-w-[calc(100vw-2rem)] rounded-xl border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] shadow-xl z-40 overflow-hidden">
          {showSearch && (
            <div className="p-2.5 border-b border-[var(--pb-border)]">
              <div className="relative">
                <Search className="w-3.5 h-3.5 text-[var(--pb-text-muted)] absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none" />
                <input
                  ref={searchInputRef}
                  type="text"
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                  placeholder={t.analytics.multiJobSearchPlaceholder}
                  className="w-full pl-8 pr-7 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[12.5px] text-[var(--pb-text)] placeholder:text-[var(--pb-text-muted)] focus:outline-none focus:border-blue-500"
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
            </div>
          )}

          {/* Quick Actions Header */}
          <div className="px-3 py-2 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex items-center justify-between gap-2 text-[11.5px]">
            <span className="font-medium text-[var(--pb-text-muted)]">
              {t.analytics.multiJobSelectedCount
                .replace('{selected}', String(selectedJobIds.length))
                .replace('{total}', String(jobs.length))}
            </span>
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={handleSelectAll}
                disabled={filteredJobs.length === 0 || filteredJobs.every((j) => selectedSet.has(j.id))}
                className="font-semibold text-blue-600 dark:text-blue-400 hover:underline disabled:opacity-40 disabled:no-underline cursor-pointer"
              >
                {t.analytics.multiJobSelectAll}
              </button>
              <span className="text-[var(--pb-border-strong)]">·</span>
              <button
                type="button"
                onClick={handleResetToCurrent}
                disabled={selectedJobIds.length <= 1}
                className="font-semibold text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)] hover:underline disabled:opacity-40 disabled:no-underline cursor-pointer"
              >
                {t.analytics.multiJobResetSingle}
              </button>
            </div>
          </div>

          {/* Job Checkbox List */}
          <div
            role="listbox"
            aria-multiselectable="true"
            className="max-h-[300px] overflow-y-auto p-1.5 space-y-0.5"
          >
            {filteredJobs.map((j) => {
              const checked = selectedSet.has(j.id);
              const isOnlySelected = checked && selectedJobIds.length === 1;
              return (
                <button
                  key={j.id}
                  type="button"
                  role="option"
                  aria-selected={checked}
                  title={isOnlySelected ? t.analytics.multiJobKeepOneHint : undefined}
                  onClick={() => toggleJob(j.id)}
                  className={`w-full text-left px-2.5 py-2 rounded-lg flex items-center gap-2.5 transition ${
                    checked
                      ? 'bg-blue-50/70 dark:bg-blue-950/35'
                      : 'hover:bg-[var(--pb-surface-2)]'
                  } ${isOnlySelected ? 'cursor-default' : 'cursor-pointer'}`}
                >
                  <span
                    className={`w-4 h-4 rounded border flex items-center justify-center shrink-0 transition ${
                      checked
                        ? isOnlySelected
                          ? 'bg-blue-600/70 border-blue-600/70 text-white'
                          : 'bg-blue-600 border-blue-600 text-white'
                        : 'border-[var(--pb-border-strong)] bg-[var(--pb-surface)]'
                    }`}
                  >
                    {checked && <Check className="w-3 h-3 stroke-[2.5]" />}
                  </span>

                  <div className="min-w-0 flex-1">
                    <div className="text-[12.5px] font-semibold text-[var(--pb-text)] truncate">
                      {j.name || j.id}
                    </div>
                    <div className="font-mono text-[11px] text-[var(--pb-text-muted)] truncate">
                      {j.id}
                    </div>
                  </div>

                  <div className="flex items-center gap-1.5 shrink-0">
                    <span
                      className={`text-[10.5px] font-semibold px-1.5 py-0.5 rounded border ${jobStatusBadgeClass(
                        j.status
                      )}`}
                    >
                      {j.status}
                    </span>
                    <span className="font-mono text-[11px] text-[var(--pb-text-muted)] tabular-nums min-w-[2.2rem] text-right">
                      ({j.total_trials})
                    </span>
                  </div>
                </button>
              );
            })}
          </div>
        </div>
      )}
    </div>
  );
};

export interface MultiJobAggregationBarProps {
  selectedJobIds: string[];
  jobLabels: Record<string, string>;
  loadingJobIds: string[];
  align: BenchmarkAlignMode;
  onChangeAlign: (align: BenchmarkAlignMode) => void;
  unionBenchmarks: string[];
  commonBenchmarks: string[];
  totalBeforeAlign: number;
  totalAfterAlign: number;
  onRemoveJob: (jobId: string) => void;
}

export const MultiJobAggregationBar: React.FC<MultiJobAggregationBarProps> = ({
  selectedJobIds,
  jobLabels,
  loadingJobIds,
  align,
  onChangeAlign,
  unionBenchmarks,
  commonBenchmarks,
  totalBeforeAlign,
  totalAfterAlign,
  onRemoveJob,
}) => {
  const { t } = useI18n();
  const loadingSet = useMemo(() => new Set(loadingJobIds), [loadingJobIds]);

  if (selectedJobIds.length <= 1) return null;

  const showZeroCommonWarning =
    align === 'intersection' &&
    commonBenchmarks.length === 0 &&
    unionBenchmarks.length > 0 &&
    loadingJobIds.length === 0;

  return (
    <div className="pt-3 mt-3 border-t border-[var(--pb-border)] space-y-2.5">
      <div className="flex flex-wrap items-center justify-between gap-2.5">
        {/* Selected Job Chips */}
        <div className="flex flex-wrap items-center gap-1.5 min-w-0">
          {selectedJobIds.map((id) => {
            const label = jobLabels[id] ?? id;
            const isLoading = loadingSet.has(id);
            return (
              <span
                key={id}
                className="inline-flex items-center gap-1.5 pl-2.5 pr-1.5 py-1 rounded-md border border-blue-200 dark:border-blue-800/80 bg-blue-50/70 dark:bg-blue-950/40 text-[12px] font-medium text-blue-800 dark:text-blue-200 max-w-[260px]"
              >
                {isLoading && <Loader2 className="w-3 h-3 animate-spin shrink-0 text-blue-600" />}
                <span className="truncate font-mono text-[11.5px]" title={`${label} (${id})`}>
                  {label}
                </span>
                <button
                  type="button"
                  onClick={() => onRemoveJob(id)}
                  aria-label={`Remove ${label}`}
                  className="p-0.5 rounded hover:bg-blue-200/70 dark:hover:bg-blue-900/70 text-blue-700/80 dark:text-blue-300/80 transition cursor-pointer shrink-0"
                >
                  <X className="w-3 h-3" />
                </button>
              </span>
            );
          })}
          {loadingJobIds.length > 0 && (
            <span className="inline-flex items-center gap-1 text-[11.5px] text-[var(--pb-text-muted)] ml-1">
              <Loader2 className="w-3 h-3 animate-spin" />
              {t.analytics.multiJobLoadingJobs.replace('{count}', String(loadingJobIds.length))}
            </span>
          )}
        </div>

        {/* Benchmark Alignment Segmented Toggle */}
        <div className="flex flex-wrap items-center gap-2 shrink-0">
          <span className="text-[11.5px] font-medium text-[var(--pb-text-muted)]">
            {t.analytics.alignLabel}:
          </span>
          <div
            role="tablist"
            aria-label={t.analytics.alignLabel}
            className="inline-flex items-center p-0.5 rounded-lg bg-[var(--pb-surface-2)] border border-[var(--pb-border)]"
          >
            <button
              type="button"
              role="tab"
              aria-selected={align === 'union'}
              onClick={() => onChangeAlign('union')}
              className={`px-2.5 py-1 rounded-md text-[12px] font-semibold transition cursor-pointer ${
                align === 'union'
                  ? 'bg-blue-600 text-white shadow-xs'
                  : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
              }`}
            >
              {t.analytics.alignUnion.replace('{count}', String(unionBenchmarks.length))}
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={align === 'intersection'}
              onClick={() => onChangeAlign('intersection')}
              className={`px-2.5 py-1 rounded-md text-[12px] font-semibold transition cursor-pointer ${
                align === 'intersection'
                  ? 'bg-blue-600 text-white shadow-xs'
                  : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
              }`}
            >
              {t.analytics.alignIntersection
                .replace('{common}', String(commonBenchmarks.length))
                .replace('{union}', String(unionBenchmarks.length))}
            </button>
          </div>
          {align === 'intersection' && totalBeforeAlign > 0 && totalAfterAlign !== totalBeforeAlign && (
            <span className="font-mono text-[11.5px] text-[var(--pb-text-muted)] tabular-nums">
              {t.analytics.alignFilteredTrials
                .replace('{after}', String(totalAfterAlign))
                .replace('{before}', String(totalBeforeAlign))}
            </span>
          )}
        </div>
      </div>

      {/* Zero Common Benchmarks Warning Banner */}
      {showZeroCommonWarning && (
        <div className="rounded-lg border border-amber-300 dark:border-amber-700 bg-amber-50/90 dark:bg-amber-950/40 px-3.5 py-2.5 flex flex-wrap items-center justify-between gap-3 text-[12.5px]">
          <div className="flex items-start gap-2.5 min-w-0 flex-1">
            <AlertTriangle className="w-4 h-4 text-amber-600 dark:text-amber-400 shrink-0 mt-0.5" />
            <div className="min-w-0">
              <div className="font-semibold text-amber-950 dark:text-amber-200">
                {t.analytics.alignEmptyWarningTitle}
              </div>
              <div className="text-[12px] text-amber-900/80 dark:text-amber-300/80 mt-0.5">
                {t.analytics.alignEmptyWarningDesc.replace(
                  '{count}',
                  String(unionBenchmarks.length)
                )}
              </div>
            </div>
          </div>
          <button
            type="button"
            onClick={() => onChangeAlign('union')}
            className="px-3 py-1.5 rounded-lg bg-amber-600 hover:bg-amber-700 text-white text-[12px] font-semibold transition cursor-pointer shrink-0"
          >
            {t.analytics.alignSwitchToUnionBtn}
          </button>
        </div>
      )}
    </div>
  );
};
