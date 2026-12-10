import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  BarChart3,
  ChevronDown,
  Download,
  ExternalLink,
  FileArchive,
  FileJson,
  FileSpreadsheet,
  Flame,
  GitCompare,
} from 'lucide-react';
import type { ArenaLeaderboardRow, Job, Trial } from '../types/prism';
import { getArenaLeaderboard, type OpenPrismTrajPayload } from '../utils/apiClient';
import { orderedAxisKeys } from '../utils/trialFormat';
import { useI18n } from '../i18n';
import { AblationTable } from './analytics/AblationTable';
import { TaskOutcomeMatrix } from './analytics/TaskOutcomeMatrix';
import { AnalyticsTraceTab } from './analytics/AnalyticsTraceTab';
import { AnalyticsDiffTab } from './analytics/AnalyticsDiffTab';

export type AnalyticsSubTab = 'matrix' | 'trace' | 'diff';

interface AnalyticsViewProps {
  jobs: Job[];
  selectedJobId: string | null;
  trials: Trial[];
  loading: boolean;
  onSelectJob: (jobId: string) => void;
  subTab: AnalyticsSubTab;
  onChangeSubTab: (tab: AnalyticsSubTab) => void;
  selectedTrialId: string | null;
  onSelectTrialId: (trialId: string) => void;
  onOpenInPrismTraj?: (jobId: string, opts?: OpenPrismTrajPayload) => void;
  openingPrismTraj?: boolean;
}

export const AnalyticsView: React.FC<AnalyticsViewProps> = ({
  jobs,
  selectedJobId,
  trials,
  loading,
  onSelectJob,
  subTab,
  onChangeSubTab,
  selectedTrialId,
  onSelectTrialId,
  onOpenInPrismTraj,
  openingPrismTraj,
}) => {
  const { t } = useI18n();
  const job = jobs.find((j) => j.id === selectedJobId) ?? jobs[0] ?? null;

  const [arenaEntries, setArenaEntries] = useState<ArenaLeaderboardRow[]>([]);
  const [exportMenuOpen, setExportMenuOpen] = useState(false);
  const exportMenuRef = useRef<HTMLDivElement | null>(null);
  const [diffTrialAId, setDiffTrialAId] = useState<string>('');
  const [diffTrialBId, setDiffTrialBId] = useState<string>('');

  const rawAxisKeys = useMemo(() => orderedAxisKeys(trials), [trials]);

  const varyingAxes = useMemo(
    () =>
      rawAxisKeys.filter((ax) => {
        const uniq = new Set(trials.map((tr) => tr.axes?.[ax] || ''));
        return uniq.size > 1;
      }),
    [rawAxisKeys, trials]
  );

  const constantAxes = useMemo(() => {
    if (trials.length === 0) return [] as Array<{ key: string; value: string }>;
    return rawAxisKeys
      .filter((ax) => {
        const uniq = new Set(trials.map((tr) => tr.axes?.[ax] || ''));
        return uniq.size === 1;
      })
      .map((ax) => ({ key: ax, value: trials[0]?.axes?.[ax] || '—' }))
      .filter((item) => Boolean(item.value && item.value !== '—'));
  }, [rawAxisKeys, trials]);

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

  useEffect(() => {
    if (!job) {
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
  }, [job?.id]);

  const activeTrial = useMemo(() => {
    if (selectedTrialId) {
      const found = trials.find((tr) => tr.id === selectedTrialId);
      if (found) return found;
    }
    return trials[0] ?? null;
  }, [trials, selectedTrialId]);

  const effectiveDiffA = trials.find((tr) => tr.id === diffTrialAId) ?? trials[0] ?? null;
  const effectiveDiffB =
    trials.find((tr) => tr.id === diffTrialBId) ?? trials[1] ?? trials[0] ?? null;

  const triggerExportDownload = (format: 'zip' | 'csv' | 'json') => {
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

  if (!job) {
    return (
      <div className="surface-card rounded-xl p-10 text-center text-[13.5px] text-[var(--pb-text-muted)]">
        {loading ? t.common.loading : t.monitor.noJobs}
      </div>
    );
  }

  return (
    <div className="space-y-5">
      {/* Sub-tab & Dataset Selector */}
      <div className="surface-card rounded-xl p-3.5 flex flex-wrap items-center justify-between gap-3">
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
          <select
            value={job.id}
            onChange={(e) => onSelectJob(e.target.value)}
            className="px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] cursor-pointer"
          >
            {jobs.map((j) => (
              <option key={j.id} value={j.id}>
                {j.name} · {j.id} ({j.total_trials})
              </option>
            ))}
          </select>

          {onOpenInPrismTraj && (
            <button
              type="button"
              disabled={!job || openingPrismTraj}
              onClick={() => {
                if (!job) return;
                if (subTab === 'diff' && effectiveDiffA && effectiveDiffB) {
                  onOpenInPrismTraj(job.id, {
                    view: 'compare',
                    trial_a: effectiveDiffA.id,
                    trial_b: effectiveDiffB.id,
                  });
                } else if (subTab === 'trace' && activeTrial) {
                  onOpenInPrismTraj(job.id, {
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

          <div className="relative" ref={exportMenuRef}>
            <button
              type="button"
              disabled={!job}
              onClick={() => setExportMenuOpen((v) => !v)}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 hover:text-blue-700 dark:hover:text-blue-400 disabled:opacity-40 text-[12.5px] font-semibold text-[var(--pb-text)] transition cursor-pointer"
            >
              <Download className="w-3.5 h-3.5 text-blue-600 dark:text-blue-400" />
              <span>{t.analytics.exportDataBtn}</span>
              <ChevronDown
                className={`w-3.5 h-3.5 text-[var(--pb-text-muted)] transition-transform ${
                  exportMenuOpen ? 'rotate-180' : ''
                }`}
              />
            </button>

            {exportMenuOpen && (
              <div className="absolute right-0 mt-1.5 w-80 rounded-xl border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] shadow-lg p-1.5 z-30 space-y-1">
                {(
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
                      onClick={() => triggerExportDownload(item.format)}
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
                })}
              </div>
            )}
          </div>
        </div>
      </div>

      {/* TAB 1: PIVOT MATRIX & TASK OUTCOME MATRIX */}
      {subTab === 'matrix' && (
        <div className="space-y-5">
          <AblationTable
            jobId={job.id}
            trials={trials}
            varyingAxes={varyingAxes}
            constantAxes={constantAxes}
            availableAxes={availableAxes}
            defaultRowAxis={defaultRowAxis}
            arenaEntries={arenaEntries}
          />
          <TaskOutcomeMatrix
            job={job}
            trials={trials}
            varyingAxes={varyingAxes}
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
          trials={trials}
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
          trials={trials}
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
