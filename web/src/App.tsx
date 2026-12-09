import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type {
  AssetEnvelope,
  BenchmarkGroup,
  BenchmarkGroupInput,
  DockKind,
  ExperimentConfig,
  Job,
  LiveTickerEvent,
  NavView,
  RunMode,
  ThemeMode,
  TraceEvent,
  Trial,
} from './types/prism';
import {
  cancelJob,
  createBenchmarkGroup,
  createJob,
  deleteBenchmarkGroup,
  fetchAllAssets,
  fetchJobDetail,
  fetchJobs,
  formatNativeCost,
  getDefaultNetModulesConfig,
  getModelRoleMap,
  getNetProfileMode,
  listBenchmarkGroups,
  subscribeJobEvents,
  updateBenchmarkGroup,
} from './utils/apiClient';
import { Sidebar } from './components/Sidebar';
import { TopBar } from './components/TopBar';
import { OverviewView } from './views/OverviewView';
import { CatalogView } from './views/CatalogView';
import { BuilderView } from './views/BuilderView';
import { MonitorView } from './views/MonitorView';
import { AnalyticsView, type AnalyticsSubTab } from './views/AnalyticsView';
import { ArenaView } from './views/ArenaView';

const EMPTY_CATALOG: Record<DockKind, AssetEnvelope[]> = {
  model: [],
  harness: [],
  prompt: [],
  context: [],
  toolset: [],
  net_profile: [],
  benchmark: [],
};

function makeInitialBuilderConfig(
  catalog: Record<DockKind, AssetEnvelope[]>
): ExperimentConfig {
  const firstModel =
    catalog.model.find((m) => !getModelRoleMap(m))?.id ?? catalog.model[0]?.id;
  const firstHarness = catalog.harness[0]?.id;
  const firstNetAsset = catalog.net_profile[0];
  const firstNet = firstNetAsset?.id;
  const initialNetModules =
    firstNetAsset && getNetProfileMode(firstNetAsset) === 'filtered_egress'
      ? getDefaultNetModulesConfig(firstNetAsset)
      : undefined;
  const firstBench = catalog.benchmark[0]?.id;
  const firstToolset = catalog.toolset[0]?.id;

  return {
    version: '0.2',
    name: 'prism-experiment',
    description: '',
    repeats: 1,
    concurrency: 4,
    budget: {
      max_turns: 20,
      max_tokens: 150000,
      max_cost: 2.0,
      max_cost_usd: 2.0,
      wall_timeout_sec: 600,
      token_accounting: 'total',
    },
    job_budget: {
      total_max_tokens: 0,
      total_max_cost: 0,
    },
    model_mode: 'uniform',
    model_slots: firstModel ? { primary: [firstModel] } : {},
    net_modules: initialNetModules,
    sweep: {
      model: firstModel ? [firstModel] : [],
      harness: firstHarness ? [firstHarness] : [],
      net_profile: firstNet ? [firstNet] : [],
      benchmark: firstBench ? [firstBench] : [],
    },
    compose: {
      toolset: {
        mode: 'mount_ablate',
        mount: firstToolset ? [firstToolset] : [],
        ablate: [],
        variants: [{ id: 'v1', name: '方案 1', items: firstToolset ? [firstToolset] : [] }],
      },
      context: {
        mode: 'mount_ablate',
        mount: [],
        ablate: [],
        variants: [{ id: 'v1', name: '方案 1', items: [] }],
      },
      prompt: {
        mode: 'mount_ablate',
        mount: [],
        ablate: [],
        variants: [{ id: 'v1', name: '方案 1', items: [] }],
      },
    },
    exclude: [],
  };
}

function nowTimeStr(): string {
  return new Date().toTimeString().slice(0, 8);
}

export const App: React.FC = () => {
  const [theme, setTheme] = useState<ThemeMode>('light');
  const [activeView, setActiveView] = useState<NavView>('overview');

  const [catalog, setCatalog] = useState<Record<DockKind, AssetEnvelope[]>>(EMPTY_CATALOG);
  const [benchmarkGroups, setBenchmarkGroups] = useState<BenchmarkGroup[]>([]);
  const [catalogDock, setCatalogDock] = useState<DockKind>('model');

  const [builderConfig, setBuilderConfig] = useState<ExperimentConfig>(() =>
    makeInitialBuilderConfig(EMPTY_CATALOG)
  );
  const builderInitialized = useRef(false);
  const [submittingJob, setSubmittingJob] = useState(false);
  const [submitError, setSubmitError] = useState<string | null>(null);

  const [jobs, setJobs] = useState<Job[]>([]);
  const [trialsByJobId, setTrialsByJobId] = useState<Record<string, Trial[]>>({});
  const [loadingData, setLoadingData] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);

  const [monitorJobId, setMonitorJobId] = useState<string | null>(null);
  const [analyticsJobId, setAnalyticsJobId] = useState<string | null>(null);
  const [analyticsSubTab, setAnalyticsSubTab] = useState<AnalyticsSubTab>('matrix');
  const [selectedTrialId, setSelectedTrialId] = useState<string | null>(null);

  const [tickerEvents, setTickerEvents] = useState<LiveTickerEvent[]>([]);
  const [sseConnected, setSseConnected] = useState(false);

  // Sync dark/light class on <html>
  useEffect(() => {
    const root = document.documentElement;
    if (theme === 'dark') {
      root.classList.add('dark');
    } else {
      root.classList.remove('dark');
    }
  }, [theme]);

  // Load real assets, benchmark groups & jobs from prismd
  const refreshAll = useCallback(async () => {
    setLoadingData(true);
    setLoadError(null);
    try {
      const [assetsData, jobsData, groupsData] = await Promise.all([
        fetchAllAssets(),
        fetchJobs(),
        listBenchmarkGroups().catch(() => [] as BenchmarkGroup[]),
      ]);
      setCatalog(assetsData);
      setBenchmarkGroups(groupsData);
      if (!builderInitialized.current) {
        builderInitialized.current = true;
        setBuilderConfig(makeInitialBuilderConfig(assetsData));
      }
      setJobs(jobsData);
      if (jobsData.length > 0) {
        setMonitorJobId((prev) => prev ?? jobsData[0].id);
        setAnalyticsJobId((prev) => prev ?? jobsData[0].id);
      }
    } catch (err) {
      setLoadError(err instanceof Error ? err.message : 'Failed to connect to prismd');
    } finally {
      setLoadingData(false);
    }
  }, []);

  const handleSaveBenchmarkGroup = useCallback(
    async (payload: BenchmarkGroupInput, editingId?: string) => {
      if (editingId) {
        const updated = await updateBenchmarkGroup(editingId, payload);
        setBenchmarkGroups((prev) =>
          prev.map((g) => (g.id === updated.id ? updated : g))
        );
      } else {
        const created = await createBenchmarkGroup(payload);
        setBenchmarkGroups((prev) => [created, ...prev]);
      }
    },
    []
  );

  const handleDeleteBenchmarkGroup = useCallback(async (id: string) => {
    await deleteBenchmarkGroup(id);
    setBenchmarkGroups((prev) => prev.filter((g) => g.id !== id));
  }, []);

  useEffect(() => {
    void refreshAll();
  }, [refreshAll]);

  // Load trials for a specific job
  const loadJobDetail = useCallback(async (jobId: string) => {
    try {
      const detail = await fetchJobDetail(jobId);
      setJobs((prev) => {
        const exists = prev.some((j) => j.id === detail.job.id);
        return exists
          ? prev.map((j) => (j.id === detail.job.id ? detail.job : j))
          : [detail.job, ...prev];
      });
      setTrialsByJobId((prev) => ({
        ...prev,
        [jobId]: detail.trials,
      }));
    } catch {
      // ignore transient error
    }
  }, []);

  const activeMonitorJobId = monitorJobId ?? jobs[0]?.id ?? null;
  const activeAnalyticsJobId = analyticsJobId ?? jobs[0]?.id ?? null;

  useEffect(() => {
    if (activeMonitorJobId) {
      void loadJobDetail(activeMonitorJobId);
    }
  }, [activeMonitorJobId, loadJobDetail]);

  useEffect(() => {
    if (activeAnalyticsJobId && activeAnalyticsJobId !== activeMonitorJobId) {
      void loadJobDetail(activeAnalyticsJobId);
    }
  }, [activeAnalyticsJobId, activeMonitorJobId, loadJobDetail]);

  // Subscribe to real SSE events for the active monitor job
  const monitorJob = useMemo(
    () => jobs.find((j) => j.id === activeMonitorJobId) ?? null,
    [jobs, activeMonitorJobId]
  );

  useEffect(() => {
    if (!activeMonitorJobId) {
      setSseConnected(false);
      return;
    }
    const isActive =
      !monitorJob || monitorJob.status === 'running' || monitorJob.status === 'pending';
    if (!isActive) {
      setSseConnected(false);
      return;
    }

    setSseConnected(true);
    const unsubscribe = subscribeJobEvents(activeMonitorJobId, {
      onJobUpdated: (updatedJob) => {
        setJobs((prev) =>
          prev.map((j) => (j.id === updatedJob.id ? updatedJob : j))
        );
        if (
          updatedJob.status === 'completed' ||
          updatedJob.status === 'failed' ||
          updatedJob.status === 'cancelled'
        ) {
          setSseConnected(false);
          void loadJobDetail(updatedJob.id);
        }
      },
      onTrialUpdated: (updatedTrial) => {
        setTrialsByJobId((prev) => {
          const list = prev[updatedTrial.job_id] ?? [];
          const exists = list.some((t) => t.id === updatedTrial.id);
          return {
            ...prev,
            [updatedTrial.job_id]: exists
              ? list.map((t) => (t.id === updatedTrial.id ? updatedTrial : t))
              : [...list, updatedTrial],
          };
        });
        setTickerEvents((prev) =>
          [
            {
              id: `tr_${Date.now()}_${updatedTrial.id}_${updatedTrial.turns}`,
              ts: nowTimeStr(),
              trial_id: updatedTrial.id,
              stream: 'system' as const,
              summary: `Trial ${updatedTrial.status} · turns=${updatedTrial.turns} · ${formatNativeCost(
                updatedTrial.cost_native ?? updatedTrial.cost_usd,
                updatedTrial.currency
              )}`,
              badge: updatedTrial.reward
                ? updatedTrial.reward.passed
                  ? 'PASSED'
                  : 'FAILED'
                : updatedTrial.status.toUpperCase(),
            },
            ...prev,
          ].slice(0, 60)
        );
      },
      onTraceEvent: (ev: TraceEvent) => {
        const stream: LiveTickerEvent['stream'] =
          ev.stream === 'llm' || ev.stream === 'tool' || ev.stream === 'net'
            ? ev.stream
            : 'system';
        let summary = `${ev.stream} #${ev.seq}`;
        let badge: string | undefined;
        if (ev.stream === 'llm') {
          summary = `Turn ${ev.turn ?? 0} · ${ev.model || ev.upstream_model || 'llm'} (${ev.duration_ms}ms, ${formatNativeCost(ev.cost_native ?? ev.cost_usd, ev.currency)})`;
          badge = ev.prompt_mutations?.[0] || ev.stop_reason || undefined;
        } else if (ev.stream === 'tool') {
          summary = `${ev.pod ? `${ev.pod} · ` : ''}${ev.cmd || 'tool'} (exit ${ev.exit_code ?? '—'}, ${ev.duration_ms}ms)`;
          badge = ev.timed_out ? 'TIMEOUT' : undefined;
        } else if (ev.stream === 'net') {
          summary = `${ev.method || 'GET'} ${ev.url || ev.domain || ''}`;
          badge = ev.action || undefined;
        }
        setTickerEvents((prev) =>
          [
            {
              id: `ev_${Date.now()}_${ev.trial_id}_${ev.seq}`,
              ts: nowTimeStr(),
              trial_id: ev.trial_id,
              stream,
              summary,
              badge,
            },
            ...prev,
          ].slice(0, 60)
        );
      },
      onError: () => {
        setSseConnected(false);
      },
    });

    return () => {
      unsubscribe();
      setSseConnected(false);
    };
  }, [activeMonitorJobId, monitorJob?.status, loadJobDetail]);

  // Submit real job to POST /api/v1/jobs (always real Docker execution)
  const handleLaunchJob = useCallback(async (yamlText: string) => {
    setSubmittingJob(true);
    setSubmitError(null);
    try {
      const mode: RunMode = 'docker';
      const res = await createJob(yamlText, mode);
      setJobs((prev) => [res.job, ...prev.filter((j) => j.id !== res.job.id)]);
      setTrialsByJobId((prev) => ({
        ...prev,
        [res.job.id]: res.trials ?? [],
      }));
      setMonitorJobId(res.job.id);
      setTickerEvents([
        {
          id: `launch_${Date.now()}`,
          ts: nowTimeStr(),
          trial_id: res.job.id,
          stream: 'system',
          summary: `Started "${res.job.name}" (${mode}) · ${res.job.total_trials} trials`,
          badge: mode.toUpperCase(),
        },
      ]);
      setActiveView('monitor');
    } catch (err) {
      setSubmitError(err instanceof Error ? err.message : 'Failed to create job');
    } finally {
      setSubmittingJob(false);
    }
  }, []);

  const handleCancelJob = useCallback(
    async (jobId: string) => {
      const updated = await cancelJob(jobId);
      setJobs((prev) => prev.map((j) => (j.id === updated.id ? updated : j)));
      void loadJobDetail(jobId);
    },
    [loadJobDetail]
  );

  const runningTrialsCount = useMemo(() => {
    let total = 0;
    for (const j of jobs) {
      if (j.status === 'running' || j.status === 'pending') {
        const list = trialsByJobId[j.id];
        if (list) {
          total += list.filter((t) => t.status === 'running' || t.status === 'grading').length;
        } else {
          total += Math.max(0, (j.total_trials || 0) - (j.completed_trials || 0));
        }
      }
    }
    return total;
  }, [jobs, trialsByJobId]);

  const totalAssetsCount = useMemo(
    () => Object.values(catalog).reduce((sum, list) => sum + list.length, 0),
    [catalog]
  );

  return (
    <div className="min-h-screen flex bg-[var(--pb-bg)] text-[var(--pb-text)]">
      <Sidebar
        activeView={activeView}
        onNavigate={setActiveView}
        runningTrialsCount={runningTrialsCount}
        totalAssetsCount={totalAssetsCount}
      />

      <div className="flex-1 flex flex-col min-w-0">
        <TopBar
          activeView={activeView}
          theme={theme}
          onToggleTheme={() => setTheme((t) => (t === 'dark' ? 'light' : 'dark'))}
          runningTrialsCount={runningTrialsCount}
          onNavigate={setActiveView}
        />

        <main className="flex-1 p-5 max-w-[1600px] w-full mx-auto">
          {loadError && (
            <div className="mb-4 rounded-xl border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 px-4 py-3 text-[13px] text-rose-700 dark:text-rose-300 flex items-center justify-between gap-3">
              <span>{loadError}</span>
              <button
                onClick={() => void refreshAll()}
                className="px-3 py-1 rounded-md bg-rose-600 text-white text-xs font-semibold cursor-pointer"
              >
                Retry
              </button>
            </div>
          )}

          {activeView === 'overview' && (
            <OverviewView
              jobs={jobs}
              catalog={catalog}
              loading={loadingData}
              onRefresh={() => void refreshAll()}
              onNavigate={setActiveView}
              onOpenJobInMonitor={(jobId) => {
                setMonitorJobId(jobId);
                setActiveView('monitor');
              }}
              onOpenJobInAnalytics={(jobId) => {
                setAnalyticsJobId(jobId);
                setAnalyticsSubTab('matrix');
                setActiveView('analytics');
              }}
              onSelectDockInCatalog={(kind) => {
                setCatalogDock(kind);
                setActiveView('catalog');
              }}
            />
          )}

          {activeView === 'catalog' && (
            <CatalogView
              catalog={catalog}
              activeDock={catalogDock}
              onChangeDock={setCatalogDock}
              benchmarkGroups={benchmarkGroups}
              onSaveBenchmarkGroup={handleSaveBenchmarkGroup}
              onDeleteBenchmarkGroup={handleDeleteBenchmarkGroup}
            />
          )}

          {activeView === 'builder' && (
            <BuilderView
              catalog={catalog}
              config={builderConfig}
              onChangeConfig={setBuilderConfig}
              submitting={submittingJob}
              submitError={submitError}
              onLaunchJob={handleLaunchJob}
              benchmarkGroups={benchmarkGroups}
              onSaveBenchmarkGroup={handleSaveBenchmarkGroup}
              onDeleteBenchmarkGroup={handleDeleteBenchmarkGroup}
            />
          )}

          {activeView === 'monitor' && (
            <MonitorView
              jobs={jobs}
              selectedJobId={activeMonitorJobId}
              trials={activeMonitorJobId ? trialsByJobId[activeMonitorJobId] ?? [] : []}
              loading={loadingData}
              sseConnected={sseConnected}
              onSelectJob={setMonitorJobId}
              onRefreshJob={() => {
                void refreshAll();
                if (activeMonitorJobId) void loadJobDetail(activeMonitorJobId);
              }}
              onCancelJob={handleCancelJob}
              tickerEvents={tickerEvents}
              onInspectTrial={(jobId, trialId) => {
                setAnalyticsJobId(jobId);
                setSelectedTrialId(trialId);
                setAnalyticsSubTab('trace');
                setActiveView('analytics');
              }}
            />
          )}

          {activeView === 'analytics' && (
            <AnalyticsView
              jobs={jobs}
              selectedJobId={activeAnalyticsJobId}
              trials={activeAnalyticsJobId ? trialsByJobId[activeAnalyticsJobId] ?? [] : []}
              loading={loadingData}
              onSelectJob={setAnalyticsJobId}
              subTab={analyticsSubTab}
              onChangeSubTab={setAnalyticsSubTab}
              selectedTrialId={selectedTrialId}
              onSelectTrialId={setSelectedTrialId}
            />
          )}

          {activeView === 'arena' && (
            <ArenaView
              jobs={jobs}
              selectedJobId={activeAnalyticsJobId}
              trials={activeAnalyticsJobId ? trialsByJobId[activeAnalyticsJobId] ?? [] : []}
              onSelectJob={setAnalyticsJobId}
            />
          )}
        </main>
      </div>
    </div>
  );
};

export default App;
