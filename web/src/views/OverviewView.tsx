import React from 'react';
import {
  Activity,
  ArrowRight,
  BarChart3,
  CheckCircle2,
  Cpu,
  DollarSign,
  ExternalLink,
  FlaskConical,
  Layers,
  Plus,
  RefreshCw,
  Upload,
} from 'lucide-react';
import type { AssetEnvelope, DockKind, Job, NavView } from '../types/prism';
import { DOCK_ORDER } from '../data/dockMeta';
import { formatNativeCost, type OpenPrismTrajPayload } from '../utils/apiClient';
import { ContainerBlock } from '../components/ContainerBlock';
import { HostStatusPanel } from '../components/HostStatusPanel';
import { useI18n } from '../i18n';

interface OverviewViewProps {
  jobs: Job[];
  catalog: Record<DockKind, AssetEnvelope[]>;
  loading: boolean;
  onRefresh: () => void;
  onNavigate: (view: NavView) => void;
  onOpenJobInMonitor: (jobId: string) => void;
  onOpenJobInAnalytics: (jobId: string) => void;
  onOpenInPrismTraj?: (jobId: string, opts?: OpenPrismTrajPayload) => void;
  openingPrismTraj?: boolean;
  onOpenImportJob?: () => void;
  onSelectDockInCatalog: (kind: DockKind) => void;
}

export const OverviewView: React.FC<OverviewViewProps> = ({
  jobs,
  catalog,
  loading,
  onRefresh,
  onNavigate,
  onOpenJobInMonitor,
  onOpenJobInAnalytics,
  onOpenInPrismTraj,
  openingPrismTraj,
  onOpenImportJob,
  onSelectDockInCatalog,
}) => {
  const { t, dockLabel } = useI18n();

  const runningJobsCount = jobs.filter(
    (j) => j.status === 'running' || j.status === 'pending'
  ).length;
  const completedJobsCount = jobs.filter((j) => j.status === 'completed').length;
  const totalTrials = jobs.reduce((acc, j) => acc + (j.total_trials || 0), 0);
  const completedTrials = jobs.reduce((acc, j) => acc + (j.completed_trials || 0), 0);
  const passedTrials = jobs.reduce((acc, j) => acc + (j.passed_trials || 0), 0);
  const evaluatedTrials = jobs.reduce((acc, j) => acc + (j.evaluated_trials || 0), 0);
  const binaryTrials = jobs.reduce((acc, j) => {
    // Backward-compatible: if backend reports binary_trials, use it; otherwise treat
    // completed_trials (excluding evaluated_trials) as binary trials.
    if (typeof j.binary_trials === 'number') {
      if (j.binary_trials > 0 || (j.evaluated_trials ?? 0) > 0 || j.completed_trials === 0) {
        return acc + j.binary_trials;
      }
    }
    return acc + Math.max(0, (j.completed_trials || 0) - (j.evaluated_trials || 0));
  }, 0);
  const totalCost = jobs.reduce(
    (acc, j) => acc + (j.total_cost_native ?? j.total_cost_usd ?? 0),
    0
  );
  const primaryCurrency = jobs.find((j) => j.currency)?.currency ?? 'USD';
  const totalInputTokens = jobs.reduce((acc, j) => acc + (j.total_input_tokens || 0), 0);
  const totalOutputTokens = jobs.reduce((acc, j) => acc + (j.total_output_tokens || 0), 0);
  const totalTokens = totalInputTokens + totalOutputTokens;

  const avgCost = completedTrials > 0 ? totalCost / completedTrials : 0;
  const overallPassRate = binaryTrials > 0 ? (passedTrials / binaryTrials) * 100 : 0;

  const formatTokenCount = (n: number): string => {
    if (n >= 1_000_000_000) return `${(n / 1_000_000_000).toFixed(2)}B`;
    if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(2)}M`;
    if (n >= 1_000) return `${(n / 1_000).toFixed(1)}K`;
    return String(n);
  };

  return (
    <div className="space-y-6">
      {/* Real KPI Summary Cards */}
      <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-5 gap-4">
        <div className="surface-card rounded-xl p-4">
          <div className="flex items-center justify-between text-[12.5px] font-medium text-[var(--pb-text-muted)]">
            <span>{t.overview.kpiJobs}</span>
            <FlaskConical className="w-4 h-4 text-blue-600 dark:text-blue-400" />
          </div>
          <div className="mt-2.5 flex items-baseline gap-2">
            <span className="text-2xl font-bold font-mono tabular-nums">{jobs.length}</span>
            {runningJobsCount > 0 && (
              <span className="text-[12px] text-blue-600 dark:text-blue-400 font-medium tabular-nums">
                {runningJobsCount} {t.overview.kpiRunningJobs}
              </span>
            )}
          </div>
          <div className="mt-1.5 text-[12px] text-[var(--pb-text-muted)] tabular-nums">
            {completedJobsCount} {t.overview.kpiCompletedJobs}
          </div>
        </div>

        <div className="surface-card rounded-xl p-4">
          <div className="flex items-center justify-between text-[12.5px] font-medium text-[var(--pb-text-muted)]">
            <span>{t.overview.kpiTotalTrials}</span>
            <Layers className="w-4 h-4 text-sky-600 dark:text-sky-400" />
          </div>
          <div className="mt-2.5 flex items-baseline gap-2 flex-wrap">
            <span className="text-2xl font-bold font-mono tabular-nums">{totalTrials}</span>
            {binaryTrials > 0 && (
              <span className="text-[12px] text-emerald-700 dark:text-emerald-400 font-medium tabular-nums">
                {passedTrials} {t.overview.kpiPassed}
              </span>
            )}
            {evaluatedTrials > 0 && (
              <span className="text-[12px] text-teal-700 dark:text-teal-400 font-medium tabular-nums">
                {evaluatedTrials} {t.monitor.statuses.evaluated}
              </span>
            )}
          </div>
          <div className="mt-1.5 text-[12px] text-[var(--pb-text-muted)] tabular-nums">
            {completedTrials} / {totalTrials} {t.overview.kpiCompletedJobs}
          </div>
        </div>

        <div className="surface-card rounded-xl p-4">
          <div className="flex items-center justify-between text-[12.5px] font-medium text-[var(--pb-text-muted)]">
            <span>
              {binaryTrials === 0 && evaluatedTrials > 0
                ? t.monitor.statuses.evaluated
                : t.overview.kpiPassRate}
            </span>
            <CheckCircle2
              className={`w-4 h-4 ${
                binaryTrials === 0 && evaluatedTrials > 0
                  ? 'text-teal-600 dark:text-teal-400'
                  : 'text-emerald-600'
              }`}
            />
          </div>
          <div className="mt-2.5 flex items-baseline gap-2">
            {binaryTrials > 0 ? (
              <span className="text-2xl font-bold font-mono tabular-nums text-emerald-700 dark:text-emerald-400">
                {`${overallPassRate.toFixed(1)}%`}
              </span>
            ) : evaluatedTrials > 0 ? (
              <span className="text-2xl font-bold font-mono tabular-nums text-teal-700 dark:text-teal-400">
                {`${evaluatedTrials}/${totalTrials}`}
              </span>
            ) : (
              <span className="text-2xl font-bold font-mono tabular-nums text-emerald-700 dark:text-emerald-400">
                —
              </span>
            )}
          </div>
          <div className="mt-1.5 text-[12px] text-[var(--pb-text-muted)] tabular-nums">
            {binaryTrials > 0
              ? `${passedTrials} / ${binaryTrials} ${t.overview.trialsUnit}${
                  evaluatedTrials > 0
                    ? ` · ${evaluatedTrials} ${t.monitor.statuses.evaluated}`
                    : ''
                }`
              : evaluatedTrials > 0
                ? `${evaluatedTrials} / ${totalTrials} ${t.overview.trialsUnit}`
                : `0 / ${completedTrials} ${t.overview.trialsUnit}`}
          </div>
        </div>

        <div className="surface-card rounded-xl p-4">
          <div className="flex items-center justify-between text-[12.5px] font-medium text-[var(--pb-text-muted)]">
            <span>{t.overview.kpiAvgCost}</span>
            <DollarSign className="w-4 h-4 text-blue-600 dark:text-blue-400" />
          </div>
          <div className="mt-2.5 flex items-baseline gap-2">
            <span className="text-2xl font-bold font-mono tabular-nums">
              {formatNativeCost(avgCost, primaryCurrency)}
            </span>
          </div>
          <div className="mt-1.5 text-[12px] text-[var(--pb-text-muted)] tabular-nums">
            {t.overview.kpiTotalCost}: {formatNativeCost(totalCost, primaryCurrency)}
          </div>
        </div>

        <div className="surface-card rounded-xl p-4">
          <div className="flex items-center justify-between text-[12.5px] font-medium text-[var(--pb-text-muted)]">
            <span>{t.overview.kpiTotalTokens}</span>
            <Cpu className="w-4 h-4 text-indigo-600 dark:text-indigo-400" />
          </div>
          <div className="mt-2.5 flex items-baseline gap-2">
            <span
              className="text-2xl font-bold font-mono tabular-nums"
              title={totalTokens.toLocaleString()}
            >
              {formatTokenCount(totalTokens)}
            </span>
          </div>
          <div className="mt-1.5 text-[12px] text-[var(--pb-text-muted)] font-mono tabular-nums">
            {t.overview.kpiInputOutput}: {formatTokenCount(totalInputTokens)} /{' '}
            {formatTokenCount(totalOutputTokens)}
          </div>
        </div>
      </div>

      {/* Host Machine Health & Resource Monitor */}
      <HostStatusPanel />

      {/* Live Jobs Table from prismd */}
      <section className="surface-card rounded-xl p-5 space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h2 className="text-[15.5px] font-bold tracking-tight">{t.overview.recentJobsTitle}</h2>
            <p className="text-[13px] text-[var(--pb-text-muted)] mt-0.5">
              {t.overview.recentJobsSubtitle}
            </p>
          </div>
          <div className="flex items-center gap-2">
            <button
              onClick={onRefresh}
              className="inline-flex items-center gap-1.5 px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[12.5px] font-semibold cursor-pointer"
            >
              <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} />
              {t.common.refresh}
            </button>
            {onOpenImportJob && (
              <button
                type="button"
                onClick={onOpenImportJob}
                className="inline-flex items-center gap-1.5 px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 hover:text-blue-700 dark:hover:text-blue-400 text-[12.5px] font-semibold transition cursor-pointer"
              >
                <Upload className="w-3.5 h-3.5 text-blue-600 dark:text-blue-400" />
                {t.overview.btnImportJob}
              </button>
            )}
            <button
              onClick={() => onNavigate('builder')}
              className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-lg bg-blue-600 hover:bg-blue-700 text-white text-[13px] font-semibold transition cursor-pointer"
            >
              <Plus className="w-4 h-4" />
              {t.overview.btnOpenBuilder}
            </button>
          </div>
        </div>

        {jobs.length === 0 ? (
          <div className="rounded-lg border border-dashed border-[var(--pb-border-strong)] p-8 text-center text-[13px] text-[var(--pb-text-muted)]">
            {loading ? t.common.loading : t.overview.noJobsYet}
          </div>
        ) : (
          <div className="divide-y divide-[var(--pb-border)] border border-[var(--pb-border)] rounded-lg overflow-hidden">
            {jobs.map((job) => {
              const jobEvalCount = job.evaluated_trials ?? 0;
              const jobBinaryCount =
                typeof job.binary_trials === 'number' &&
                (job.binary_trials > 0 || jobEvalCount > 0 || job.completed_trials === 0)
                  ? job.binary_trials
                  : Math.max(0, (job.completed_trials || 0) - jobEvalCount);
              const isNonBinaryJob = jobBinaryCount === 0 && jobEvalCount > 0;
              const passRate =
                jobBinaryCount > 0 ? (job.passed_trials / jobBinaryCount) * 100 : 0;
              const isRunning = job.status === 'running' || job.status === 'pending';
              const statusBadge =
                job.status === 'completed'
                  ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800'
                  : isRunning
                    ? 'bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 border-blue-200 dark:border-blue-800'
                    : 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800';

              return (
                <div
                  key={job.id}
                  className="p-4 bg-[var(--pb-surface)] hover:bg-[var(--pb-surface-2)] transition flex flex-wrap items-center justify-between gap-4"
                >
                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-mono text-[13.5px] font-bold text-[var(--pb-text)]">
                        {job.name}
                      </span>
                      <code className="font-mono text-[11.5px] px-1.5 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)]">
                        {job.id}
                      </code>
                      <span
                        className={`font-mono text-[11px] font-semibold px-2 py-0.5 rounded border uppercase ${statusBadge}`}
                      >
                        {job.status}
                      </span>
                      <span className="font-mono text-[11px] px-2 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)]">
                        {job.mode || 'docker'}
                      </span>
                      {job.extra?.imported === true && (
                        <span className="font-mono text-[10.5px] font-semibold px-2 py-0.5 rounded border border-violet-200 dark:border-violet-800 bg-violet-50 dark:bg-violet-950/60 text-violet-700 dark:text-violet-300">
                          {t.overview.importedBadge}
                        </span>
                      )}
                    </div>
                    {job.description && (
                      <p className="text-[12.5px] text-[var(--pb-text-muted)] truncate">
                        {job.description}
                      </p>
                    )}
                    <div className="flex flex-wrap items-center gap-3 font-mono text-[12px] text-[var(--pb-text-muted)] tabular-nums">
                      {isNonBinaryJob ? (
                        <span className="text-teal-700 dark:text-teal-400 font-semibold">
                          {t.monitor.statuses.evaluated} {jobEvalCount}/{job.total_trials}
                        </span>
                      ) : (
                        <span>
                          {job.passed_trials}/{jobBinaryCount > 0 ? jobBinaryCount : job.total_trials}{' '}
                          {t.overview.kpiPassed} (
                          {jobBinaryCount > 0 ? `${passRate.toFixed(0)}%` : '—'})
                          {jobEvalCount > 0
                            ? ` · ${jobEvalCount} ${t.monitor.statuses.evaluated}`
                            : ''}
                        </span>
                      )}
                      <span>·</span>
                      <span>
                        {formatNativeCost(
                          job.total_cost_native ?? job.total_cost_usd,
                          job.currency
                        )}
                      </span>
                      <span>·</span>
                      <span>
                        {(((job.total_input_tokens || 0) + (job.total_output_tokens || 0)) / 1000).toFixed(
                          1
                        )}
                        k tok
                      </span>
                      {job.created_at && (
                        <>
                          <span>·</span>
                          <span>{new Date(job.created_at).toLocaleString()}</span>
                        </>
                      )}
                    </div>
                  </div>

                  <div className="flex items-center gap-2 shrink-0">
                    <button
                      onClick={() => onOpenJobInMonitor(job.id)}
                      className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[12.5px] font-semibold cursor-pointer"
                    >
                      <Activity className="w-3.5 h-3.5 text-blue-600 dark:text-blue-400" />
                      {t.overview.btnMonitor}
                    </button>
                    <button
                      onClick={() => onOpenJobInAnalytics(job.id)}
                      className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg bg-blue-50 dark:bg-blue-950/60 hover:bg-blue-100 border border-blue-200 dark:border-blue-800 text-blue-700 dark:text-blue-300 text-[12.5px] font-semibold cursor-pointer"
                    >
                      <BarChart3 className="w-3.5 h-3.5" />
                      {t.overview.btnAnalytics}
                    </button>
                    {onOpenInPrismTraj && (
                      <button
                        type="button"
                        disabled={openingPrismTraj}
                        title={t.prismTraj.btnAnalyzeJob}
                        onClick={() =>
                          onOpenInPrismTraj(job.id, { view: 'analytics', sub: 'pareto' })
                        }
                        className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-indigo-200 dark:border-indigo-800 bg-indigo-50/80 dark:bg-indigo-950/50 hover:bg-indigo-100 dark:hover:bg-indigo-950/80 disabled:opacity-50 text-indigo-700 dark:text-indigo-300 text-[12.5px] font-semibold transition cursor-pointer"
                      >
                        <ExternalLink className="w-3.5 h-3.5" />
                        {t.prismTraj.btnShort}
                      </button>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </section>

      {/* Real 7-Dock Asset Inventory */}
      <section className="surface-card rounded-xl p-5">
        <div className="flex flex-wrap items-center justify-between gap-2 mb-4">
          <div>
            <h3 className="text-[15px] font-bold tracking-tight">{t.overview.yardTitle}</h3>
            <p className="text-[13px] text-[var(--pb-text-muted)] mt-0.5">
              {t.overview.yardSubtitle}
            </p>
          </div>
          <button
            onClick={() => onNavigate('catalog')}
            className="inline-flex items-center gap-1 text-[13px] font-semibold text-blue-600 dark:text-blue-400 hover:underline cursor-pointer"
          >
            {t.overview.btnOpenCatalog}
            <ArrowRight className="w-4 h-4" />
          </button>
        </div>

        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4 gap-3.5">
          {DOCK_ORDER.map((kind) => {
            const items = catalog[kind];
            return (
              <ContainerBlock
                key={kind}
                kind={kind}
                id={items[0]?.id ?? kind}
                name={dockLabel(kind)}
                sha256={items[0]?.sha256}
                variant="deck-slot"
                statusLabel={`${items.length} ${t.overview.unitsLabel}`}
                onClick={() => onSelectDockInCatalog(kind)}
              />
            );
          })}
        </div>
      </section>
    </div>
  );
};
