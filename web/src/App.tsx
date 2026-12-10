import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type {
  AssetEnvelope,
  AssetsSyncResponse,
  BenchmarkGroup,
  BenchmarkGroupInput,
  DeclarativeAssetCreatePayload,
  DeclarativeAssetKind,
  DeclarativeAssetUpdatePayload,
  DockKind,
  ExperimentConfig,
  Job,
  ModelAssetPayload,
  NavView,
  RunMode,
  ThemeMode,
  TraceEvent,
  Trial,
} from './types/prism';
import {
  cancelJob,
  cancelTrial,
  pauseJob,
  pauseTrial,
  resumeJob,
  resumeTrial,
  createAsset,
  createBenchmarkGroup,
  createJob,
  createModelAsset,
  deleteAsset,
  deleteBenchmarkGroup,
  deleteJob,
  deleteModelAsset,
  fetchAllAssets,
  fetchJobDetail,
  fetchJobs,
  getDefaultNetModulesConfig,
  getModelRoleMap,
  getNetProfileMode,
  listBenchmarkGroups,
  openJobInPrismTraj,
  PrismTrajUnavailableError,
  retryFailedTrials,
  subscribeJobEvents,
  syncWorkspaceAssets,
  updateAsset,
  updateBenchmarkGroup,
  updateModelAsset,
  type OpenPrismTrajPayload,
} from './utils/apiClient';
import { useI18n } from './i18n';
import { AlertTriangle, Check, Copy, Download, X } from 'lucide-react';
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
  mcp: [],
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
      max_turns: 0,
      max_tokens: 0,
      max_cost: 0,
      max_cost_usd: 0,
      wall_timeout_sec: 0,
      token_accounting: 'billable',
    },
    job_budget: {
      total_max_tokens: 0,
      total_max_cost: 0,
    },
    resources: {
      memory_mb: 0,
      cpus: 0,
      pids_limit: 0,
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
      mcp: {
        mode: 'mount_ablate',
        mount: [],
        ablate: [],
        variants: [{ id: 'v1', name: '方案 1', items: [] }],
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

export const App: React.FC = () => {
  const [theme, setTheme] = useState<ThemeMode>('light');
  const [activeView, setActiveView] = useState<NavView>('overview');

  const [catalog, setCatalog] = useState<Record<DockKind, AssetEnvelope[]>>(EMPTY_CATALOG);
  const [benchmarkGroups, setBenchmarkGroups] = useState<BenchmarkGroup[]>([]);
  const [catalogDock, setCatalogDock] = useState<DockKind>('model');
  const [catalogUploadOpen, setCatalogUploadOpen] = useState(false);
  const [catalogSyncing, setCatalogSyncing] = useState(false);
  const [catalogSyncNotice, setCatalogSyncNotice] = useState<string | null>(null);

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

  const [liveTraceEvents, setLiveTraceEvents] = useState<TraceEvent[]>([]);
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

  const handleSaveModelAsset = useCallback(
    async (payload: ModelAssetPayload, editingId?: string) => {
      if (editingId) {
        const updated = await updateModelAsset(editingId, payload);
        setCatalog((prev) => ({
          ...prev,
          model: prev.model.map((m) => (m.id === updated.id ? updated : m)),
        }));
      } else {
        const created = await createModelAsset(payload);
        setCatalog((prev) => ({
          ...prev,
          model: [created, ...prev.model.filter((m) => m.id !== created.id)],
        }));
      }
      // Background re-sync for authoritative catalog order & digests
      void fetchAllAssets()
        .then((assetsData) => setCatalog(assetsData))
        .catch(() => {});
    },
    []
  );

  const handleDeleteModelAsset = useCallback(async (id: string) => {
    await deleteModelAsset(id);
    setCatalog((prev) => ({
      ...prev,
      model: prev.model.filter((m) => m.id !== id),
    }));
    setBuilderConfig((prev) => ({
      ...prev,
      sweep: {
        ...prev.sweep,
        model: prev.sweep.model.filter((mid) => mid !== id),
      },
    }));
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
    setLiveTraceEvents([]);
  }, [activeMonitorJobId]);

  useEffect(() => {
    if (!activeMonitorJobId) {
      setSseConnected(false);
      return;
    }
    const isActive =
      !monitorJob ||
      monitorJob.status === 'running' ||
      monitorJob.status === 'pending' ||
      monitorJob.status === 'paused';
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
      },
      onTraceEvent: (ev: TraceEvent) => {
        setLiveTraceEvents((prev) => {
          const key = `${ev.trial_id}:${ev.stream}:${ev.seq}`;
          const exists = prev.some((x) => `${x.trial_id}:${x.stream}:${x.seq}` === key);
          if (exists) {
            return prev.map((x) =>
              `${x.trial_id}:${x.stream}:${x.seq}` === key ? ev : x
            );
          }
          return [...prev, ev].slice(-600);
        });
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
      setLiveTraceEvents([]);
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

  const handlePauseJob = useCallback(
    async (jobId: string) => {
      const updated = await pauseJob(jobId);
      setJobs((prev) => prev.map((j) => (j.id === updated.id ? updated : j)));
      void loadJobDetail(jobId);
    },
    [loadJobDetail]
  );

  const handleResumeJob = useCallback(
    async (jobId: string) => {
      const updated = await resumeJob(jobId);
      setJobs((prev) => prev.map((j) => (j.id === updated.id ? updated : j)));
      void loadJobDetail(jobId);
    },
    [loadJobDetail]
  );

  const handleCancelTrial = useCallback(
    async (jobId: string, trialId: string) => {
      await cancelTrial(trialId);
      await loadJobDetail(jobId);
    },
    [loadJobDetail]
  );

  const handlePauseTrial = useCallback(
    async (jobId: string, trialId: string) => {
      await pauseTrial(trialId);
      await loadJobDetail(jobId);
    },
    [loadJobDetail]
  );

  const handleResumeTrial = useCallback(
    async (jobId: string, trialId: string) => {
      await resumeTrial(trialId);
      await loadJobDetail(jobId);
    },
    [loadJobDetail]
  );

  const handleRetryFailedTrials = useCallback(
    async (jobId: string) => {
      await retryFailedTrials(jobId, { include_timeout: true });
      await loadJobDetail(jobId);
    },
    [loadJobDetail]
  );

  const handleDeleteJob = useCallback(async (jobId: string, force?: boolean) => {
    await deleteJob(jobId, force);
    setJobs((prev) => {
      const remaining = prev.filter((j) => j.id !== jobId);
      const nextId = remaining[0]?.id ?? null;
      setMonitorJobId((cur) => (cur === jobId ? nextId : cur));
      setAnalyticsJobId((cur) => (cur === jobId ? nextId : cur));
      return remaining;
    });
    setTrialsByJobId((prev) => {
      const next = { ...prev };
      delete next[jobId];
      return next;
    });
  }, []);

  const handleSyncAssets = useCallback(async (): Promise<AssetsSyncResponse> => {
    const res = await syncWorkspaceAssets();
    const assetsData = await fetchAllAssets();
    setCatalog(assetsData);
    return res;
  }, []);

  const handleRefreshCatalog = useCallback(async () => {
    const assetsData = await fetchAllAssets();
    setCatalog(assetsData);
  }, []);

  const handleSaveDeclarativeAsset = useCallback(
    async (
      kind: DeclarativeAssetKind,
      payload: DeclarativeAssetCreatePayload | DeclarativeAssetUpdatePayload,
      editingId?: string
    ) => {
      if (editingId) {
        const updated = await updateAsset(
          kind,
          editingId,
          payload as DeclarativeAssetUpdatePayload
        );
        setCatalog((prev) => ({
          ...prev,
          [kind]: prev[kind].map((a) => (a.id === updated.id ? updated : a)),
        }));
      } else {
        const created = await createAsset(payload as DeclarativeAssetCreatePayload);
        setCatalog((prev) => ({
          ...prev,
          [kind]: [created, ...prev[kind].filter((a) => a.id !== created.id)],
        }));
      }
      void fetchAllAssets()
        .then((assetsData) => setCatalog(assetsData))
        .catch(() => {});
    },
    []
  );

  const handleDeleteAnyAsset = useCallback(async (kind: DockKind, id: string) => {
    await deleteAsset(kind, id);
    setCatalog((prev) => ({
      ...prev,
      [kind]: prev[kind].filter((a) => a.id !== id),
    }));
    setBuilderConfig((prev) => {
      const nextSweep = { ...prev.sweep };
      if (kind === 'model' || kind === 'harness' || kind === 'net_profile' || kind === 'benchmark') {
        nextSweep[kind] = nextSweep[kind].filter((aid) => aid !== id);
      }
      const nextCompose = { ...prev.compose };
      if (kind === 'prompt' || kind === 'context' || kind === 'toolset' || kind === 'mcp') {
        nextCompose[kind] = {
          ...nextCompose[kind],
          mount: nextCompose[kind].mount.filter((aid) => aid !== id),
          ablate: nextCompose[kind].ablate.filter((aid) => aid !== id),
          variants: nextCompose[kind].variants.map((v) => ({
            ...v,
            items: v.items.filter((aid) => aid !== id),
          })),
        };
      }
      return { ...prev, sweep: nextSweep, compose: nextCompose };
    });
  }, []);

  const handleTopBarSyncAssets = useCallback(async () => {
    setCatalogSyncing(true);
    setCatalogSyncNotice(null);
    try {
      const res = await handleSyncAssets();
      setCatalogSyncNotice(`+${res.assets_loaded} · ${res.tasks_loaded} tasks`);
      window.setTimeout(() => setCatalogSyncNotice(null), 5000);
    } catch (err) {
      setCatalogSyncNotice(err instanceof Error ? err.message : 'Sync failed');
    } finally {
      setCatalogSyncing(false);
    }
  }, [handleSyncAssets]);

  const { t } = useI18n();
  const [openingPrismTrajKey, setOpeningPrismTrajKey] = useState<string | null>(null);
  const [prismTrajNotice, setPrismTrajNotice] = useState<{
    jobId: string;
    message: string;
    url?: string;
    hint?: string;
    unavailable?: boolean;
  } | null>(null);
  const [copiedTrajCmd, setCopiedTrajCmd] = useState(false);

  const handleOpenInPrismTraj = useCallback(
    async (jobId: string, opts?: OpenPrismTrajPayload) => {
      const key = `${jobId}:${opts?.trial_id ?? opts?.trial_a ?? opts?.view ?? 'job'}`;
      setOpeningPrismTrajKey(key);
      setPrismTrajNotice(null);

      // Open a blank tab synchronously during the user click event so browser popup blockers don't block it.
      const pendingWin = window.open('about:blank', '_blank');
      try {
        const res = await openJobInPrismTraj(jobId, opts);
        if (pendingWin && !pendingWin.closed) {
          pendingWin.location.href = res.url;
        } else {
          window.open(res.url, '_blank', 'noopener,noreferrer');
        }
      } catch (err) {
        if (pendingWin && !pendingWin.closed) {
          pendingWin.close();
        }
        if (err instanceof PrismTrajUnavailableError) {
          setPrismTrajNotice({
            jobId,
            message: err.message,
            url: err.url,
            hint: err.hint || 'prismtraj --port 8430',
            unavailable: true,
          });
        } else {
          setPrismTrajNotice({
            jobId,
            message: err instanceof Error ? err.message : String(err),
            unavailable: false,
          });
        }
      } finally {
        setOpeningPrismTrajKey(null);
      }
    },
    []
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
          catalogActions={{
            activeDock: catalogDock,
            onOpenUpload: () => setCatalogUploadOpen(true),
            onSyncAssets: () => void handleTopBarSyncAssets(),
            syncingAssets: catalogSyncing,
            syncNotice: catalogSyncNotice,
          }}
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

          {prismTrajNotice && (
            <div className="fixed top-16 right-5 z-50 w-[min(560px,calc(100vw-2.5rem))] rounded-xl border border-amber-300 dark:border-amber-700 bg-amber-50/95 dark:bg-slate-900/95 backdrop-blur px-4 py-3.5 text-[13px] text-[var(--pb-text)] flex items-start justify-between gap-3 shadow-2xl">
              <div className="flex items-start gap-2.5 min-w-0 flex-1">
                <AlertTriangle className="w-4 h-4 text-amber-600 dark:text-amber-400 shrink-0 mt-0.5" />
                <div className="space-y-1.5 min-w-0">
                  <div className="font-semibold text-amber-950 dark:text-amber-200">
                    {prismTrajNotice.unavailable
                      ? t.prismTraj.unreachableTitle
                      : prismTrajNotice.message}
                  </div>
                  {prismTrajNotice.unavailable && (
                    <>
                      <div className="text-[12px] text-[var(--pb-text-muted)]">
                        {t.prismTraj.unreachableDesc}
                        {prismTrajNotice.url ? ` (${prismTrajNotice.url})` : ''}
                      </div>
                      <div className="flex flex-wrap items-center gap-2 pt-0.5">
                        <code className="px-2.5 py-1 rounded-md bg-[var(--pb-surface)] border border-[var(--pb-border-strong)] font-mono text-[12px] text-[var(--pb-text)]">
                          {prismTrajNotice.hint || 'prismtraj --port 8430'}
                        </code>
                        <button
                          type="button"
                          onClick={() => {
                            const cmd = prismTrajNotice.hint || 'prismtraj --port 8430';
                            navigator.clipboard?.writeText(cmd).catch(() => {});
                            setCopiedTrajCmd(true);
                            window.setTimeout(() => setCopiedTrajCmd(false), 2000);
                          }}
                          className="inline-flex items-center gap-1 px-2.5 py-1 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[12px] font-semibold cursor-pointer"
                        >
                          {copiedTrajCmd ? (
                            <Check className="w-3.5 h-3.5 text-emerald-600" />
                          ) : (
                            <Copy className="w-3.5 h-3.5 text-blue-600" />
                          )}
                          {copiedTrajCmd ? t.prismTraj.copied : t.prismTraj.btnCopyCmd}
                        </button>
                        <a
                          href={`/api/v1/jobs/${encodeURIComponent(prismTrajNotice.jobId)}/export?format=zip`}
                          download
                          className="inline-flex items-center gap-1 px-2.5 py-1 rounded-md bg-blue-600 hover:bg-blue-700 text-white text-[12px] font-semibold"
                        >
                          <Download className="w-3.5 h-3.5" />
                          {t.prismTraj.btnExportZipFallback}
                        </a>
                      </div>
                    </>
                  )}
                </div>
              </div>
              <button
                type="button"
                aria-label={t.prismTraj.btnDismiss}
                onClick={() => setPrismTrajNotice(null)}
                className="p-1 rounded-md text-[var(--pb-text-muted)] hover:text-[var(--pb-text)] cursor-pointer"
              >
                <X className="w-4 h-4" />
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
              onOpenInPrismTraj={(jobId, opts) => void handleOpenInPrismTraj(jobId, opts)}
              openingPrismTraj={openingPrismTrajKey !== null}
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
              onSaveModelAsset={handleSaveModelAsset}
              onDeleteModelAsset={handleDeleteModelAsset}
              onSaveDeclarativeAsset={handleSaveDeclarativeAsset}
              onDeleteAnyAsset={handleDeleteAnyAsset}
              onRefreshCatalog={handleRefreshCatalog}
              uploadModalOpen={catalogUploadOpen}
              onOpenUploadModal={() => setCatalogUploadOpen(true)}
              onCloseUploadModal={() => setCatalogUploadOpen(false)}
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
              onSaveModelAsset={handleSaveModelAsset}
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
              onPauseJob={handlePauseJob}
              onResumeJob={handleResumeJob}
              onCancelTrial={handleCancelTrial}
              onPauseTrial={handlePauseTrial}
              onResumeTrial={handleResumeTrial}
              onRetryFailed={handleRetryFailedTrials}
              onDeleteJob={handleDeleteJob}
              liveTraceEvents={liveTraceEvents}
              onInspectTrial={(jobId, trialId) => {
                setAnalyticsJobId(jobId);
                setSelectedTrialId(trialId);
                setAnalyticsSubTab('trace');
                setActiveView('analytics');
              }}
              onOpenInPrismTraj={(jobId, opts) => void handleOpenInPrismTraj(jobId, opts)}
              openingPrismTraj={openingPrismTrajKey !== null}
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
              onOpenInPrismTraj={(jobId, opts) => void handleOpenInPrismTraj(jobId, opts)}
              openingPrismTraj={openingPrismTrajKey !== null}
            />
          )}

          {activeView === 'arena' && (
            <ArenaView
              jobs={jobs}
              selectedJobId={activeAnalyticsJobId}
              trials={activeAnalyticsJobId ? trialsByJobId[activeAnalyticsJobId] ?? [] : []}
              modelAssets={catalog.model}
              onSelectJob={setAnalyticsJobId}
            />
          )}
        </main>
      </div>
    </div>
  );
};

export default App;
