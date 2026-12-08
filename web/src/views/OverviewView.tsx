import React from 'react';
import {
  AlertTriangle,
  ArrowRight,
  CheckCircle2,
  Container,
  DollarSign,
  FlaskConical,
  GitCompare,
  Layers,
  Play,
  ShieldCheck,
  TrendingDown,
  TrendingUp,
} from 'lucide-react';
import type { AnyAsset, DockKind, Job, NavView } from '../types/prism';
import { DOCK_ORDER } from '../data/dockMeta';
import { ContainerBlock } from '../components/ContainerBlock';
import { useI18n } from '../i18n';

interface OverviewViewProps {
  jobs: Job[];
  catalog: Record<DockKind, AnyAsset[]>;
  onNavigate: (view: NavView) => void;
  onInspectDiff: (taskId: string) => void;
  onSelectDockInCatalog: (kind: DockKind) => void;
}

export const OverviewView: React.FC<OverviewViewProps> = ({
  jobs,
  catalog,
  onNavigate,
  onInspectDiff,
  onSelectDockInCatalog,
}) => {
  const { t, dockLabel, dockDesc } = useI18n();

  const allTrials = jobs.flatMap((j) => j.trials);
  const completedTrials = allTrials.filter((tItem) => tItem.reward !== null);
  const avgCost =
    completedTrials.length > 0
      ? completedTrials.reduce((acc, item) => acc + item.cost_usd, 0) / completedTrials.length
      : 0;

  const ablationJob = jobs.find((j) => j.id === 'job_g1_g4_ablation') ?? jobs[0];
  const liveJob = jobs.find((j) => j.status === 'running') ?? jobs[0];

  const groupStats = (['G1', 'G2', 'G3', 'G4'] as const).map((code) => {
    const trials = ablationJob.trials.filter((item) => item.ablation_group === code);
    const total = Math.max(1, trials.length);
    const passed = trials.filter((item) => item.status === 'passed').length;
    const abandoned = trials.filter((item) => item.post_search_abandoned).length;
    const avgGroupCost = trials.reduce((s, item) => s + item.cost_usd, 0) / total;
    return {
      code,
      label: t.overview.gLabels[code],
      passRate: (passed / total) * 100,
      passed,
      total: trials.length,
      abandonRate: (abandoned / total) * 100,
      avgCost: avgGroupCost,
    };
  });

  const g1 = groupStats[0];
  const g3 = groupStats[2];
  const g4 = groupStats[3];

  const livePassed = liveJob.trials.filter((item) => item.status === 'passed').length;
  const liveRunning = liveJob.trials.filter((item) => item.status === 'running').length;
  const liveQueued = liveJob.trials.filter((item) => item.status === 'queued').length;
  const liveOther = liveJob.trials.length - livePassed - liveRunning - liveQueued;

  return (
    <div className="space-y-6">
      {/* KPI Strip */}
      <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-5 gap-4">
        <div className="surface-card rounded-xl p-4">
          <div className="flex items-center justify-between text-[12.5px] font-medium text-[var(--pb-text-muted)]">
            <span>{t.overview.kpiExperiments}</span>
            <FlaskConical className="w-4 h-4 text-blue-600 dark:text-blue-400" />
          </div>
          <div className="mt-2.5 flex items-baseline gap-2">
            <span className="text-2xl font-bold font-mono tabular-nums">{jobs.length}</span>
            <span className="text-[12px] text-blue-600 dark:text-blue-400 font-medium">
              {jobs.filter((j) => j.status === 'running').length} {t.overview.kpiLiveRig}
            </span>
          </div>
          <div className="mt-1.5 text-[12px] text-[var(--pb-text-muted)]">{t.overview.kpiLockHint}</div>
        </div>

        <div className="surface-card rounded-xl p-4">
          <div className="flex items-center justify-between text-[12.5px] font-medium text-[var(--pb-text-muted)]">
            <span>{t.overview.kpiTotalTrials}</span>
            <Layers className="w-4 h-4 text-sky-600 dark:text-sky-400" />
          </div>
          <div className="mt-2.5 flex items-baseline gap-2">
            <span className="text-2xl font-bold font-mono tabular-nums">{allTrials.length}</span>
            <span className="text-[12px] text-emerald-700 dark:text-emerald-400 font-medium tabular-nums">
              {allTrials.filter((item) => item.status === 'passed').length} {t.overview.kpiPassed}
            </span>
          </div>
          <div className="mt-1.5 text-[12px] text-[var(--pb-text-muted)]">
            {t.overview.kpiTelemetryHint}
          </div>
        </div>

        <div className="surface-card rounded-xl p-4">
          <div className="flex items-center justify-between text-[12.5px] font-medium text-[var(--pb-text-muted)]">
            <span>{t.overview.kpiBestPass}</span>
            <TrendingUp className="w-4 h-4 text-emerald-600" />
          </div>
          <div className="mt-2.5 flex flex-wrap items-baseline gap-2">
            <span className="text-2xl font-bold font-mono tabular-nums text-emerald-700 dark:text-emerald-400">
              {g4.passRate.toFixed(1)}%
            </span>
            <span className="font-mono text-[11.5px] px-1.5 py-0.5 rounded bg-emerald-50 dark:bg-emerald-950/50 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800 tabular-nums">
              +{(g4.passRate - g1.passRate).toFixed(1)}%
            </span>
          </div>
          <div className="mt-1.5 text-[12px] text-[var(--pb-text-muted)]">
            {t.overview.kpiBaselineG1}: {g1.passRate.toFixed(1)}%
          </div>
        </div>

        <div className="surface-card rounded-xl p-4">
          <div className="flex items-center justify-between text-[12.5px] font-medium text-[var(--pb-text-muted)]">
            <span>{t.overview.kpiAvgCost}</span>
            <DollarSign className="w-4 h-4 text-blue-600 dark:text-blue-400" />
          </div>
          <div className="mt-2.5 flex items-baseline gap-2">
            <span className="text-2xl font-bold font-mono tabular-nums">${avgCost.toFixed(3)}</span>
            <span className="text-[12px] text-[var(--pb-text-muted)]">{t.overview.kpiCacheHit}</span>
          </div>
          <div className="mt-1.5 text-[12px] text-[var(--pb-text-muted)]">
            {t.overview.kpiMeteringHint}
          </div>
        </div>

        <div className="surface-card rounded-xl p-4">
          <div className="flex items-center justify-between text-[12.5px] font-medium text-[var(--pb-text-muted)]">
            <span>{t.overview.kpiAbandonDelta}</span>
            <TrendingDown className="w-4 h-4 text-rose-600" />
          </div>
          <div className="mt-2.5 flex flex-wrap items-baseline gap-2">
            <span className="text-2xl font-bold font-mono tabular-nums text-emerald-700 dark:text-emerald-400">
              -{(g3.abandonRate - g4.abandonRate).toFixed(1)}%
            </span>
            <span className="font-mono text-[11.5px] px-1.5 py-0.5 rounded bg-rose-50 dark:bg-rose-950/50 text-rose-700 dark:text-rose-300 border border-rose-200 dark:border-rose-800 tabular-nums">
              {g3.abandonRate.toFixed(0)}%→{g4.abandonRate.toFixed(0)}%
            </span>
          </div>
          <div className="mt-1.5 text-[12px] text-[var(--pb-text-muted)]">
            {t.overview.kpiAbandonHint}
          </div>
        </div>
      </div>

      {/* Main Split: G1–G4 Spotlight + Active Experiment */}
      <div className="grid grid-cols-1 xl:grid-cols-12 gap-5 items-start">
        {/* G1–G4 Ablation Finding Spotlight */}
        <section className="xl:col-span-8 surface-card rounded-xl p-5">
          <div className="flex flex-wrap items-start justify-between gap-4 mb-5">
            <div className="max-w-2xl">
              <div className="inline-flex items-center gap-1.5 text-[12px] font-semibold px-2.5 py-1 rounded-md bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 border border-blue-200 dark:border-blue-800 mb-2">
                <ShieldCheck className="w-3.5 h-3.5" />
                {t.overview.spotlightTag}
              </div>
              <h2 className="text-[16px] font-bold tracking-tight text-[var(--pb-text)]">
                {t.overview.spotlightTitle}
              </h2>
              <p className="text-[13.5px] text-[var(--pb-text-secondary)] mt-1.5 leading-relaxed">
                {t.overview.spotlightDesc}
              </p>
            </div>

            <div className="flex flex-wrap items-center gap-2 shrink-0">
              <button
                onClick={() => onInspectDiff('grpc-retry-backoff-bug')}
                className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-lg bg-blue-600 hover:bg-blue-700 text-white text-[13px] font-semibold transition cursor-pointer"
              >
                <GitCompare className="w-4 h-4" />
                {t.overview.btnInspectDiff}
              </button>
              <button
                onClick={() => onNavigate('builder')}
                className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[13px] font-semibold text-[var(--pb-text)] transition cursor-pointer"
              >
                <Container className="w-4 h-4 text-blue-600 dark:text-blue-400" />
                {t.overview.btnOpenBuilder}
              </button>
            </div>
          </div>

          {/* 4-Stage Ablation Cards */}
          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3.5">
            {groupStats.map((g) => {
              const isG3 = g.code === 'G3';
              const isG4 = g.code === 'G4';
              const barColor = isG3
                ? '#DC2626'
                : isG4
                  ? '#059669'
                  : g.code === 'G2'
                    ? '#0284C7'
                    : '#2563EB';

              return (
                <div
                  key={g.code}
                  className={`rounded-lg border p-4 relative overflow-hidden ${
                    isG3
                      ? 'border-rose-200 dark:border-rose-800 bg-rose-50/40 dark:bg-rose-950/20'
                      : isG4
                        ? 'border-emerald-200 dark:border-emerald-800 bg-emerald-50/40 dark:bg-emerald-950/20'
                        : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)]'
                  }`}
                >
                  <div
                    className="absolute left-0 top-0 bottom-0 w-1"
                    style={{ backgroundColor: barColor }}
                  />
                  <div className="pl-2">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-mono text-[13px] font-bold" style={{ color: barColor }}>
                        {g.code}
                      </span>
                      {isG3 && (
                        <span className="inline-flex items-center gap-1 text-[11px] font-semibold px-2 py-0.5 rounded bg-rose-100 dark:bg-rose-950 text-rose-700 dark:text-rose-300">
                          <AlertTriangle className="w-3 h-3" />
                          {t.overview.badgeGiveUpTrap}
                        </span>
                      )}
                      {isG4 && (
                        <span className="inline-flex items-center gap-1 text-[11px] font-semibold px-2 py-0.5 rounded bg-emerald-100 dark:bg-emerald-950 text-emerald-700 dark:text-emerald-300">
                          <CheckCircle2 className="w-3 h-3" />
                          {t.overview.badgeRecovered}
                        </span>
                      )}
                    </div>

                    <div className="text-[13px] font-semibold text-[var(--pb-text)] mt-1.5">
                      {g.label}
                    </div>

                    <div className="mt-3 flex items-baseline justify-between">
                      <span className="font-mono text-2xl font-bold tabular-nums">
                        {g.passRate.toFixed(1)}%
                      </span>
                      <span className="font-mono text-[12px] text-[var(--pb-text-muted)] tabular-nums">
                        {g.passed}/{g.total} {t.overview.passLabel}
                      </span>
                    </div>

                    <div className="mt-2 h-2 w-full rounded-full bg-slate-200 dark:bg-slate-700 overflow-hidden">
                      <div
                        className="h-full rounded-full transition-all duration-300"
                        style={{ width: `${g.passRate}%`, backgroundColor: barColor }}
                      />
                    </div>

                    <div className="mt-3 flex items-center justify-between font-mono text-[11.5px] text-[var(--pb-text-muted)] tabular-nums">
                      <span>
                        {t.overview.abandonLabel}: {g.abandonRate.toFixed(0)}%
                      </span>
                      <span>${g.avgCost.toFixed(3)}</span>
                    </div>
                  </div>
                </div>
              );
            })}
          </div>
        </section>

        {/* Active Experiment Status */}
        <section className="xl:col-span-4 surface-card rounded-xl p-5 space-y-4">
          <div className="flex items-center justify-between gap-2">
            <span className="inline-flex items-center gap-2 text-[12.5px] font-semibold text-blue-700 dark:text-blue-400">
              <span className="w-2 h-2 rounded-full bg-blue-600" />
              {t.overview.activeExperiment}
            </span>
            <span className="font-mono text-[11px] font-semibold px-2 py-0.5 rounded bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 border border-blue-200 dark:border-blue-800 uppercase">
              {liveJob.status}
            </span>
          </div>

          <div>
            <h3 className="text-[14.5px] font-bold font-mono text-[var(--pb-text)] break-all">
              {liveJob.name}
            </h3>
            <p className="text-[12.5px] text-[var(--pb-text-muted)] mt-1 leading-relaxed">
              {liveJob.description}
            </p>
          </div>

          {/* Flat, Non-overlapping Docked Container Summary */}
          <div className="space-y-2.5">
            <ContainerBlock
              kind="model"
              id="claude-sonnet-4-5"
              name="Sonnet 4.5 + GPT-5 Codex"
              sha256={liveJob.lock_sha256}
              variant="deck-slot"
              locked
              stackCount={2}
            />
            <ContainerBlock
              kind="harness"
              id="claude-code"
              name="Claude Code × Codex CLI"
              sha256="sha256:CLD2a90c4f8b"
              variant="deck-slot"
              locked
              stackCount={2}
            />
            <ContainerBlock
              kind="net_profile"
              id="filtered-vcr"
              name="Filtered Egress + VCR"
              sha256="sha256:VCR42f3a4b5c"
              variant="deck-slot"
              locked
              statusLabel="4/4 ON"
            />
          </div>

          {/* Progress */}
          <div>
            <div className="flex items-center justify-between text-[12px] text-[var(--pb-text-muted)] mb-1.5 tabular-nums">
              <span>
                {livePassed} {t.overview.passLabel} · {liveRunning} {t.overview.runningLabel} ·{' '}
                {liveQueued} {t.overview.queuedLabel}
              </span>
              <span className="font-mono">
                {liveJob.trials.length} {t.overview.trialsUnit}
              </span>
            </div>
            <div className="h-2 w-full rounded-full bg-slate-200 dark:bg-slate-700 overflow-hidden flex">
              <div
                className="bg-emerald-600 transition-all duration-300"
                style={{ width: `${(livePassed / Math.max(1, liveJob.trials.length)) * 100}%` }}
              />
              <div
                className="bg-blue-600 transition-all duration-300"
                style={{ width: `${(liveRunning / Math.max(1, liveJob.trials.length)) * 100}%` }}
              />
              <div
                className="bg-rose-600 transition-all duration-300"
                style={{ width: `${(liveOther / Math.max(1, liveJob.trials.length)) * 100}%` }}
              />
            </div>
          </div>

          <button
            onClick={() => onNavigate('monitor')}
            className="w-full inline-flex items-center justify-center gap-2 px-4 py-2.5 rounded-lg bg-blue-50 dark:bg-blue-950/60 hover:bg-blue-100 dark:hover:bg-blue-900/60 border border-blue-200 dark:border-blue-800 text-blue-700 dark:text-blue-300 text-[13px] font-semibold transition cursor-pointer"
          >
            <Play className="w-4 h-4" />
            {t.overview.btnWatchLive}
            <ArrowRight className="w-4 h-4" />
          </button>
        </section>
      </div>

      {/* 7-Dock Container Yard Inventory (Spacious 4-col max grid so every card is clearly readable) */}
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
                subtitle={dockDesc(kind)}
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
