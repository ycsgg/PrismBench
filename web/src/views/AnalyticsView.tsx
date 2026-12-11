import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  AlertTriangle,
  BarChart3,
  ChevronDown,
  Download,
  ExternalLink,
  FileArchive,
  FileJson,
  FileSpreadsheet,
  Flame,
  GitCompare,
  Loader2,
  Sparkles,
  Upload,
  X,
} from 'lucide-react';
import type { AblationReport, ArenaLeaderboardRow, Job, Trial } from '../types/prism';
import {
  downloadAggregatedAnalytics,
  fetchAggregatedAnalytics,
  getArenaLeaderboard,
  getJobAblation,
  type OpenPrismTrajPayload,
} from '../utils/apiClient';
import {
  mergeMultiJobTrials,
  type BenchmarkAlignMode,
} from '../utils/multiJobAnalytics';
import { orderedAxisKeys } from '../utils/trialFormat';
import { useI18n } from '../i18n';
import { AblationTable } from './analytics/AblationTable';
import { MilestoneProgressPanel } from './analytics/MilestoneProgressPanel';
import { TaskOutcomeMatrix } from './analytics/TaskOutcomeMatrix';
import { AnalyticsTraceTab } from './analytics/AnalyticsTraceTab';
import { AnalyticsDiffTab } from './analytics/AnalyticsDiffTab';
import {
  JobMultiSelect,
  MultiJobAggregationBar,
} from './analytics/JobMultiSelect';

export type AnalyticsSubTab = 'matrix' | 'trace' | 'diff';

interface AnalyticsViewProps {
  jobs: Job[];
  selectedJobId: string | null;
  selectedJobIds?: string[];
  trials: Trial[];
  trialsByJobId?: Record<string, Trial[]>;
  loading: boolean;
  onSelectJob: (jobId: string) => void;
  onChangeSelectedJobIds?: (jobIds: string[]) => void;
  subTab: AnalyticsSubTab;
  onChangeSubTab: (tab: AnalyticsSubTab) => void;
  selectedTrialId: string | null;
  onSelectTrialId: (trialId: string) => void;
  onOpenInPrismTraj?: (jobId: string, opts?: OpenPrismTrajPayload) => void;
  openingPrismTraj?: boolean;
  onOpenImportJob?: () => void;
  onOpenInAssistant?: (jobIds: string[]) => void;
}

export const AnalyticsView: React.FC<AnalyticsViewProps> = ({
  jobs,
  selectedJobId,
  selectedJobIds,
  trials,
  trialsByJobId,
  loading,
  onSelectJob,
  onChangeSelectedJobIds,
  subTab,
  onChangeSubTab,
  selectedTrialId,
  onSelectTrialId,
  onOpenInPrismTraj,
  openingPrismTraj,
  onOpenImportJob,
  onOpenInAssistant,
}) => {
  const { t } = useI18n();

  const effectiveSelectedJobIds = useMemo(() => {
    if (selectedJobIds && selectedJobIds.length > 0) return selectedJobIds;
    if (selectedJobId) return [selectedJobId];
    if (jobs[0]) return [jobs[0].id];
    return [];
  }, [selectedJobIds, selectedJobId, jobs]);

  const primaryJobId = effectiveSelectedJobIds[0] ?? selectedJobId ?? jobs[0]?.id ?? null;
  const job = jobs.find((j) => j.id === primaryJobId) ?? jobs[0] ?? null;
  const isMultiJob = effectiveSelectedJobIds.length > 1;
  const datasetKey = effectiveSelectedJobIds.join(',');

  const effectiveTrialsByJobId = useMemo<Record<string, Trial[]>>(() => {
    if (trialsByJobId) return trialsByJobId;
    if (primaryJobId) return { [primaryJobId]: trials };
    return {};
  }, [trialsByJobId, primaryJobId, trials]);

  const loadingJobIds = useMemo(
    () =>
      effectiveSelectedJobIds.filter(
        (id) => !Object.prototype.hasOwnProperty.call(effectiveTrialsByJobId, id)
      ),
    [effectiveSelectedJobIds, effectiveTrialsByJobId]
  );

  const [benchmarkAlign, setBenchmarkAlign] = useState<BenchmarkAlignMode>('union');
  const [activeRowAxes, setActiveRowAxes] = useState<string[]>([]);
  const [arenaEntries, setArenaEntries] = useState<ArenaLeaderboardRow[]>([]);
  const [ablationReport, setAblationReport] = useState<AblationReport | null>(null);
  const [loadingReport, setLoadingReport] = useState(false);
  const [exportMenuOpen, setExportMenuOpen] = useState(false);
  const [exportingAggregate, setExportingAggregate] = useState(false);
  const [exportError, setExportError] = useState<string | null>(null);
  const exportMenuRef = useRef<HTMLDivElement | null>(null);
  const [diffTrialAId, setDiffTrialAId] = useState<string>('');
  const [diffTrialBId, setDiffTrialBId] = useState<string>('');

  const handleChangeSelectedIds = (nextIds: string[]) => {
    const unique = Array.from(new Set(nextIds.filter(Boolean)));
    if (unique.length === 0) return;
    if (onChangeSelectedJobIds) {
      onChangeSelectedJobIds(unique);
    } else {
      onSelectJob(unique[0]);
    }
  };

  const handleRemoveJobChip = (jobId: string) => {
    const next = effectiveSelectedJobIds.filter((id) => id !== jobId);
    if (next.length > 0) {
      handleChangeSelectedIds(next);
    }
  };

  const merged = useMemo(
    () =>
      mergeMultiJobTrials(
        jobs,
        effectiveSelectedJobIds,
        effectiveTrialsByJobId,
        benchmarkAlign
      ),
    [jobs, effectiveSelectedJobIds, effectiveTrialsByJobId, benchmarkAlign]
  );

  const mergedTrials = merged.trials;

  const rawAxisKeys = useMemo(() => orderedAxisKeys(mergedTrials), [mergedTrials]);

  const varyingAxes = useMemo(
    () =>
      rawAxisKeys.filter((ax) => {
        const uniq = new Set(mergedTrials.map((tr) => tr.axes?.[ax] || ''));
        return uniq.size > 1;
      }),
    [rawAxisKeys, mergedTrials]
  );

  const constantAxes = useMemo(() => {
    if (mergedTrials.length === 0) return [] as Array<{ key: string; value: string }>;
    return rawAxisKeys
      .filter((ax) => {
        const uniq = new Set(mergedTrials.map((tr) => tr.axes?.[ax] || ''));
        return uniq.size === 1;
      })
      .map((ax) => ({ key: ax, value: mergedTrials[0]?.axes?.[ax] || '—' }))
      .filter((item) => Boolean(item.value && item.value !== '—'));
  }, [rawAxisKeys, mergedTrials]);

  const availableAxes = useMemo(() => {
    const varyingNonBench = varyingAxes.filter((ax) => ax !== 'benchmark');
    const rest = rawAxisKeys.filter(
      (ax) => !varyingNonBench.includes(ax) && ax !== 'benchmark'
    );
    const out = [...varyingNonBench];
    if (rawAxisKeys.includes('benchmark')) out.push('benchmark');
    out.push('group_key');
    out.push(...rest);
    return out;
  }, [rawAxisKeys, varyingAxes]);

  const defaultRowAxis = useMemo(() => {
    const firstVaryingNonBench = varyingAxes.find((ax) => ax !== 'benchmark');
    if (firstVaryingNonBench) return firstVaryingNonBench;
    if (varyingAxes.length > 0) return varyingAxes[0];
    return availableAxes[0] ?? 'model';
  }, [varyingAxes, availableAxes]);

  useEffect(() => {
    if (!exportMenuOpen) return;
    const handleOutside = (e: MouseEvent) => {
      if (exportMenuRef.current && !exportMenuRef.current.contains(e.target as Node)) {
        setExportMenuOpen(false);
      }
    };
    document.addEventListener('mousedown', handleOutside);
    return () => document.removeEventListener('mousedown', handleOutside);
  }, [exportMenuOpen]);

  // Single Source of Truth: fetch backend AblationReport for single-job or multi-job aggregate
  const reportGroupByKey = useMemo(() => {
    const cleaned = activeRowAxes.filter((ax) => ax && ax !== 'group_key');
    return cleaned.join(',');
  }, [activeRowAxes]);

  const trialsSyncKey = useMemo(() => {
    let completed = 0;
    let graded = 0;
    for (const tr of mergedTrials) {
      if (tr.status === 'completed' || tr.status === 'failed') completed += 1;
      if (tr.reward) graded += 1;
    }
    return `${mergedTrials.length}:${completed}:${graded}`;
  }, [mergedTrials]);

  useEffect(() => {
    if (effectiveSelectedJobIds.length === 0) {
      setAblationReport(null);
      return;
    }
    const controller = new AbortController();
    let cancelled = false;
    setLoadingReport(true);

    const groupByList = reportGroupByKey ? reportGroupByKey.split(',') : undefined;
    const req =
      effectiveSelectedJobIds.length === 1
        ? getJobAblation(effectiveSelectedJobIds[0], groupByList, controller.signal)
        : fetchAggregatedAnalytics(
            {
              job_ids: effectiveSelectedJobIds,
              benchmark_align: benchmarkAlign,
              ...(groupByList ? { group_by: groupByList } : {}),
            },
            controller.signal
          ).then((res) => res.report);

    req
      .then((rep) => {
        if (!cancelled) setAblationReport(rep);
      })
      .catch(() => {
        if (!cancelled) setAblationReport(null);
      })
      .finally(() => {
        if (!cancelled) setLoadingReport(false);
      });

    return () => {
      cancelled = true;
      controller.abort();
    };
  }, [datasetKey, reportGroupByKey, benchmarkAlign, trialsSyncKey]);

  // Keep single-job Arena leaderboard; skip in multi-job mode
  useEffect(() => {
    if (!job || isMultiJob) {
      setArenaEntries([]);
      return;
    }
    let cancelled = false;
    getArenaLeaderboard(job.id)
      .then((lb) => {
        if (!cancelled) setArenaEntries(lb.entries ?? []);
      })
      .catch(() => {
        if (!cancelled) setArenaEntries([]);
      });
    return () => {
      cancelled = true;
    };
  }, [job?.id, isMultiJob]);

  const activeTrial = useMemo(() => {
    if (selectedTrialId) {
      const found = mergedTrials.find((tr) => tr.id === selectedTrialId);
      if (found) return found;
    }
    return mergedTrials[0] ?? null;
  }, [mergedTrials, selectedTrialId]);

  const effectiveDiffA =
    mergedTrials.find((tr) => tr.id === diffTrialAId) ?? mergedTrials[0] ?? null;
  const effectiveDiffB =
    mergedTrials.find((tr) => tr.id === diffTrialBId) ??
    mergedTrials[1] ??
    mergedTrials[0] ??
    null;

  const triggerSingleJobExportDownload = (format: 'zip' | 'csv' | 'json') => {
    if (!job) return;
    const url = `/api/v1/jobs/${encodeURIComponent(job.id)}/export?format=${format}`;
    const a = document.createElement('a');
    a.href = url;
    a.download = '';
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    setExportMenuOpen(false);
  };

  const triggerAggregatedExportDownload = async (format: 'zip' | 'csv' | 'json') => {
    if (effectiveSelectedJobIds.length === 0) return;
    setExportMenuOpen(false);
    setExportingAggregate(true);
    setExportError(null);
    try {
      const groupBy =
        activeRowAxes.length > 0 && !activeRowAxes.includes('group_key')
          ? activeRowAxes
          : undefined;
      await downloadAggregatedAnalytics(
        {
          job_ids: effectiveSelectedJobIds,
          benchmark_align: benchmarkAlign,
          ...(groupBy ? { group_by: groupBy } : {}),
        },
        format
      );
    } catch (err) {
      setExportError(
        err instanceof Error ? err.message : t.analytics.exportFailed
      );
    } finally {
      setExportingAggregate(false);
    }
  };

  const headerPrismTrajAllowed =
    Boolean(onOpenInPrismTraj) &&
    Boolean(job) &&
    (!isMultiJob ||
      (subTab === 'trace' && Boolean(activeTrial)) ||
      (subTab === 'diff' &&
        Boolean(effectiveDiffA && effectiveDiffB) &&
        (effectiveDiffA?.job_id || job?.id) === (effectiveDiffB?.job_id || job?.id)));

  if (!job) {
    return (
      <div className="surface-card rounded-xl p-10 text-center space-y-3 text-[13.5px] text-[var(--pb-text-muted)]">
        <div>{loading ? t.common.loading : t.monitor.noJobs}</div>
        {!loading && onOpenImportJob && (
          <button
            type="button"
            onClick={onOpenImportJob}
            className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-lg bg-blue-600 hover:bg-blue-700 text-white text-[12.5px] font-semibold cursor-pointer"
          >
            <Upload className="w-3.5 h-3.5" />
            {t.analytics.importJobBtn}
          </button>
        )}
      </div>
    );
  }

  return (
    <div className="space-y-5">
      {/* Sub-tab & Dataset Selector */}
      <div className="surface-card rounded-xl p-3.5">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex flex-wrap items-center gap-2">
            {[
              { id: 'matrix' as const, label: t.analytics.tabMatrix, icon: BarChart3 },
              { id: 'trace' as const, label: t.analytics.tabTrace, icon: Flame },
              { id: 'diff' as const, label: t.analytics.tabDiff, icon: GitCompare },
            ].map((tab) => {
              const Icon = tab.icon;
              const active = subTab === tab.id;
              return (
                <button
                  key={tab.id}
                  onClick={() => onChangeSubTab(tab.id)}
                  className={`inline-flex items-center gap-2 px-3.5 py-2 rounded-lg text-[13px] font-semibold transition cursor-pointer ${
                    active
                      ? 'bg-blue-600 text-white'
                      : 'bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-blue-400 border border-[var(--pb-border)]'
                  }`}
                >
                  <Icon className="w-4 h-4" />
                  {tab.label}
                </button>
              );
            })}
          </div>

          <div className="flex flex-wrap items-center gap-2.5">
            <span className="text-[12.5px] font-medium text-[var(--pb-text-muted)]">
              {t.analytics.datasetLabel}:
            </span>
            <JobMultiSelect
              jobs={jobs}
              selectedJobIds={effectiveSelectedJobIds}
              onChangeSelectedJobIds={handleChangeSelectedIds}
            />

            {headerPrismTrajAllowed && onOpenInPrismTraj && (
              <button
                type="button"
                disabled={!job || openingPrismTraj}
                onClick={() => {
                  if (!job) return;
                  if (subTab === 'diff' && effectiveDiffA && effectiveDiffB) {
                    onOpenInPrismTraj(effectiveDiffA.job_id || job.id, {
                      view: 'compare',
                      trial_a: effectiveDiffA.id,
                      trial_b: effectiveDiffB.id,
                    });
                  } else if (subTab === 'trace' && activeTrial) {
                    onOpenInPrismTraj(activeTrial.job_id || job.id, {
                      trial_id: activeTrial.id,
                      tab: 'trace',
                    });
                  } else {
                    onOpenInPrismTraj(job.id, { view: 'analytics', sub: 'pareto' });
                  }
                }}
                className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-indigo-200 dark:border-indigo-800 bg-indigo-50/90 dark:bg-indigo-950/50 hover:bg-indigo-100 dark:hover:bg-indigo-950/80 disabled:opacity-40 text-[12.5px] font-semibold text-indigo-700 dark:text-indigo-300 transition cursor-pointer"
              >
                <ExternalLink className="w-3.5 h-3.5" />
                <span>{openingPrismTraj ? t.prismTraj.opening : t.prismTraj.btnAnalyzeJob}</span>
              </button>
            )}

            {onOpenInAssistant && effectiveSelectedJobIds.length > 0 && (
              <button
                type="button"
                onClick={() => onOpenInAssistant(effectiveSelectedJobIds)}
                className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50/90 dark:bg-blue-950/50 hover:bg-blue-100 dark:hover:bg-blue-950/80 text-[12.5px] font-semibold text-blue-700 dark:text-blue-300 transition cursor-pointer"
              >
                <Sparkles className="w-3.5 h-3.5" />
                <span>{t.assistant.btnOpenAiAnalysis}</span>
              </button>
            )}

            {onOpenImportJob && (
              <button
                type="button"
                onClick={onOpenImportJob}
                className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 hover:text-blue-700 dark:hover:text-blue-400 text-[12.5px] font-semibold text-[var(--pb-text)] transition cursor-pointer"
              >
                <Upload className="w-3.5 h-3.5 text-blue-600 dark:text-blue-400" />
                <span>{t.analytics.importJobBtn}</span>
              </button>
            )}

            <div className="relative" ref={exportMenuRef}>
              <button
                type="button"
                disabled={!job || exportingAggregate}
                onClick={() => setExportMenuOpen((v) => !v)}
                className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 hover:text-blue-700 dark:hover:text-blue-400 disabled:opacity-40 text-[12.5px] font-semibold text-[var(--pb-text)] transition cursor-pointer"
              >
                {exportingAggregate ? (
                  <Loader2 className="w-3.5 h-3.5 animate-spin text-blue-600 dark:text-blue-400" />
                ) : (
                  <Download className="w-3.5 h-3.5 text-blue-600 dark:text-blue-400" />
                )}
                <span>
                  {exportingAggregate ? t.analytics.exporting : t.analytics.exportDataBtn}
                </span>
                <ChevronDown
                  className={`w-3.5 h-3.5 text-[var(--pb-text-muted)] transition-transform ${
                    exportMenuOpen ? 'rotate-180' : ''
                  }`}
                />
              </button>

              {exportMenuOpen && (
                <div className="absolute right-0 mt-1.5 w-80 rounded-xl border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] shadow-lg p-1.5 z-30 space-y-1">
                  {isMultiJob ? (
                    (
                      [
                        {
                          format: 'zip' as const,
                          title: t.analytics.exportAggZipTitle,
                          desc: t.analytics.exportAggZipDesc,
                          icon: FileArchive,
                          iconClass: 'text-blue-600 dark:text-blue-400',
                        },
                        {
                          format: 'csv' as const,
                          title: t.analytics.exportAggCsvTitle,
                          desc: t.analytics.exportAggCsvDesc,
                          icon: FileSpreadsheet,
                          iconClass: 'text-emerald-600 dark:text-emerald-400',
                        },
                        {
                          format: 'json' as const,
                          title: t.analytics.exportAggJsonTitle,
                          desc: t.analytics.exportAggJsonDesc,
                          icon: FileJson,
                          iconClass: 'text-indigo-600 dark:text-indigo-400',
                        },
                      ]
                    ).map((item) => {
                      const Icon = item.icon;
                      return (
                        <button
                          key={item.format}
                          type="button"
                          onClick={() => void triggerAggregatedExportDownload(item.format)}
                          className="w-full text-left px-3 py-2 rounded-lg hover:bg-[var(--pb-surface-2)] flex items-start gap-2.5 transition cursor-pointer"
                        >
                          <Icon className={`w-4 h-4 shrink-0 mt-0.5 ${item.iconClass}`} />
                          <div className="min-w-0">
                            <div className="text-[12.5px] font-semibold text-[var(--pb-text)] leading-snug">
                              {item.title}
                            </div>
                            <div className="text-[11px] text-[var(--pb-text-muted)] leading-snug mt-0.5">
                              {item.desc}
                            </div>
                          </div>
                        </button>
                      );
                    })
                  ) : (
                    (
                      [
                        {
                          format: 'zip' as const,
                          title: t.analytics.exportZipTitle,
                          desc: t.analytics.exportZipDesc,
                          icon: FileArchive,
                          iconClass: 'text-blue-600 dark:text-blue-400',
                        },
                        {
                          format: 'csv' as const,
                          title: t.analytics.exportCsvTitle,
                          desc: t.analytics.exportCsvDesc,
                          icon: FileSpreadsheet,
                          iconClass: 'text-emerald-600 dark:text-emerald-400',
                        },
                        {
                          format: 'json' as const,
                          title: t.analytics.exportJsonTitle,
                          desc: t.analytics.exportJsonDesc,
                          icon: FileJson,
                          iconClass: 'text-indigo-600 dark:text-indigo-400',
                        },
                      ]
                    ).map((item) => {
                      const Icon = item.icon;
                      return (
                        <button
                          key={item.format}
                          type="button"
                          onClick={() => triggerSingleJobExportDownload(item.format)}
                          className="w-full text-left px-3 py-2 rounded-lg hover:bg-[var(--pb-surface-2)] flex items-start gap-2.5 transition cursor-pointer"
                        >
                          <Icon className={`w-4 h-4 shrink-0 mt-0.5 ${item.iconClass}`} />
                          <div className="min-w-0">
                            <div className="text-[12.5px] font-semibold text-[var(--pb-text)] leading-snug">
                              {item.title}
                            </div>
                            <div className="text-[11px] text-[var(--pb-text-muted)] leading-snug mt-0.5">
                              {item.desc}
                            </div>
                          </div>
                        </button>
                      );
                    })
                  )}
                </div>
              )}
            </div>
          </div>
        </div>

        {/* Multi-Job Selected Chips, Benchmark Alignment Toggle & Zero-Overlap Warning */}
        <MultiJobAggregationBar
          selectedJobIds={effectiveSelectedJobIds}
          jobLabels={merged.jobLabels}
          loadingJobIds={loadingJobIds}
          align={benchmarkAlign}
          onChangeAlign={setBenchmarkAlign}
          unionBenchmarks={merged.unionBenchmarks}
          commonBenchmarks={merged.commonBenchmarks}
          totalBeforeAlign={merged.totalBeforeAlign}
          totalAfterAlign={mergedTrials.length}
          onRemoveJob={handleRemoveJobChip}
        />

        {/* Export Error Banner */}
        {exportError && (
          <div className="mt-3 rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/40 px-3 py-2 text-[12px] text-rose-700 dark:text-rose-300 flex items-center justify-between gap-2">
            <div className="flex items-center gap-2 min-w-0">
              <AlertTriangle className="w-3.5 h-3.5 shrink-0" />
              <span className="truncate">
                {t.analytics.exportFailed}: {exportError}
              </span>
            </div>
            <button
              type="button"
              onClick={() => setExportError(null)}
              className="p-0.5 rounded hover:bg-rose-200/60 dark:hover:bg-rose-900/60 cursor-pointer shrink-0"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </div>
        )}
      </div>

      {/* TAB 1: PIVOT MATRIX, MILESTONES & TASK OUTCOME MATRIX */}
      {subTab === 'matrix' && (
        <div className="space-y-5">
          <AblationTable
            jobId={datasetKey}
            trials={mergedTrials}
            varyingAxes={varyingAxes}
            constantAxes={constantAxes}
            availableAxes={availableAxes}
            defaultRowAxis={defaultRowAxis}
            arenaEntries={arenaEntries}
            ablationReport={ablationReport}
            loadingReport={loadingReport}
            onChangeRowAxes={setActiveRowAxes}
          />
          <MilestoneProgressPanel report={ablationReport} trials={mergedTrials} />
          <TaskOutcomeMatrix
            job={job}
            trials={mergedTrials}
            varyingAxes={varyingAxes}
            availableAxes={availableAxes}
            ablationReport={ablationReport}
            datasetKey={datasetKey}
            onInspectTrialTrace={(trialId) => {
              onSelectTrialId(trialId);
              onChangeSubTab('trace');
            }}
          />
        </div>
      )}

      {/* TAB 2: THREE-STREAM TIMELINE, FLAMEGRAPH & SPAN INSPECTOR */}
      {subTab === 'trace' && activeTrial && (
        <AnalyticsTraceTab
          job={job}
          trials={mergedTrials}
          activeTrial={activeTrial}
          onSelectTrialId={onSelectTrialId}
          onOpenInPrismTraj={onOpenInPrismTraj}
          openingPrismTraj={openingPrismTraj}
        />
      )}

      {/* TAB 3: LIVE SIDE-BY-SIDE TRIAL DIFF */}
      {subTab === 'diff' && (
        <AnalyticsDiffTab
          job={job}
          trials={mergedTrials}
          effectiveDiffA={effectiveDiffA}
          effectiveDiffB={effectiveDiffB}
          onChangeDiffTrialA={setDiffTrialAId}
          onChangeDiffTrialB={setDiffTrialBId}
          onInspectTrialTrace={(trialId) => {
            onSelectTrialId(trialId);
            onChangeSubTab('trace');
          }}
          onOpenInPrismTraj={onOpenInPrismTraj}
          openingPrismTraj={openingPrismTraj}
        />
      )}
    </div>
  );
};
