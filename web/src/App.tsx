import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { AlertTriangle, Check, Copy, Download, X } from 'lucide-react';
import type {
  AssistantDraftCard,
  DockKind,
  ExperimentConfig,
  NavView,
  ThemeMode,
} from './types/prism';
import {
  openJobInPrismTraj,
  PrismTrajUnavailableError,
  type OpenPrismTrajPayload,
} from './utils/apiClient';
import { makeInitialBuilderConfig } from './utils/builderDefaults';
import { buildUrlFromState, parseUrlState } from './utils/urlRouter';
import { useJobEvents } from './hooks/useJobEvents';
import { useWorkspaceData } from './hooks/useWorkspaceData';
import { useI18n } from './i18n';
import { Sidebar } from './components/Sidebar';
import { TopBar } from './components/TopBar';
import { ImportJobModal } from './components/ImportJobModal';
import { OverviewView } from './views/OverviewView';
import { CatalogView } from './views/CatalogView';
import { BuilderView } from './views/BuilderView';
import { MonitorView } from './views/MonitorView';
import { AnalyticsView, type AnalyticsSubTab } from './views/AnalyticsView';
import { ArenaView } from './views/ArenaView';
import { AssistantView } from './views/AssistantView';

interface PrismTrajNotice {
  jobId: string;
  message: string;
  url?: string;
  hint?: string;
  unavailable?: boolean;
}

export const App: React.FC = () => {
  const { t } = useI18n();
  const initialUrl = useMemo(
    () =>
      typeof window !== 'undefined'
        ? parseUrlState(window.location.pathname, window.location.search)
        : { view: 'overview' as NavView },
    []
  );

  const [theme, setTheme] = useState<ThemeMode>('light');
  const [activeView, setActiveView] = useState<NavView>(initialUrl.view);

  const [catalogDock, setCatalogDock] = useState<DockKind>(initialUrl.catalogDock ?? 'model');
  const [catalogUploadOpen, setCatalogUploadOpen] = useState(false);
  const [importJobModalOpen, setImportJobModalOpen] = useState(false);
  const [catalogSyncing, setCatalogSyncing] = useState(false);
  const [catalogSyncNotice, setCatalogSyncNotice] = useState<string | null>(null);

  const [monitorJobId, setMonitorJobId] = useState<string | null>(
    initialUrl.monitorJobId ?? null
  );
  const [analyticsJobId, setAnalyticsJobId] = useState<string | null>(
    initialUrl.analyticsJobIds?.[0] ?? initialUrl.arenaJobId ?? null
  );
  const [analyticsJobIds, setAnalyticsJobIds] = useState<string[]>(
    initialUrl.analyticsJobIds ?? (initialUrl.arenaJobId ? [initialUrl.arenaJobId] : [])
  );
  const [analyticsSubTab, setAnalyticsSubTab] = useState<AnalyticsSubTab>(
    initialUrl.analyticsSubTab ?? 'matrix'
  );
  const [selectedTrialId, setSelectedTrialId] = useState<string | null>(
    initialUrl.selectedTrialId ?? null
  );
  const [assistantSessionId, setAssistantSessionId] = useState<string | null>(
    initialUrl.assistantSessionId ?? null
  );
  const [assistantHandoffJobs, setAssistantHandoffJobs] = useState<string[]>([]);
  const [draftLoadedBanner, setDraftLoadedBanner] = useState<string | null>(null);

  const pushNextUrlRef = useRef(false);
  const isPoppingHistoryRef = useRef(false);

  const navigateToView = useCallback((nextView: NavView) => {
    setActiveView((prev) => {
      if (prev !== nextView) {
        pushNextUrlRef.current = true;
      }
      return nextView;
    });
  }, []);

  const [openingPrismTrajKey, setOpeningPrismTrajKey] = useState<string | null>(null);
  const [prismTrajNotice, setPrismTrajNotice] = useState<PrismTrajNotice | null>(null);
  const [copiedTrajCmd, setCopiedTrajCmd] = useState(false);

  const workspace = useWorkspaceData({
    onFirstJobsLoaded: (firstId) => {
      setMonitorJobId((prev) => prev ?? firstId);
      setAnalyticsJobId((prev) => prev ?? firstId);
      setAnalyticsJobIds((prev) => (prev.length > 0 ? prev : [firstId]));
    },
    onJobDeleted: (deletedId, nextId) => {
      setMonitorJobId((cur) => (cur === deletedId ? nextId : cur));
      setAnalyticsJobId((cur) => (cur === deletedId ? nextId : cur));
      setAnalyticsJobIds((cur) => {
        const remaining = cur.filter((id) => id !== deletedId);
        if (remaining.length > 0) return remaining;
        return nextId ? [nextId] : [];
      });
    },
  });

  useEffect(() => {
    document.documentElement.classList.toggle('dark', theme === 'dark');
  }, [theme]);

  const activeMonitorJobId = monitorJobId ?? workspace.jobs[0]?.id ?? null;
  const activeAnalyticsJobId = analyticsJobId ?? workspace.jobs[0]?.id ?? null;

  const activeAnalyticsJobIds = useMemo(() => {
    if (workspace.jobs.length === 0) {
      if (analyticsJobIds.length > 0) return analyticsJobIds;
      return analyticsJobId ? [analyticsJobId] : [];
    }
    const validIds = new Set(workspace.jobs.map((j) => j.id));
    const filtered = analyticsJobIds.filter((id) => validIds.has(id));
    if (filtered.length > 0) return filtered;
    if (activeAnalyticsJobId) return [activeAnalyticsJobId];
    return [];
  }, [analyticsJobIds, workspace.jobs, analyticsJobId, activeAnalyticsJobId]);

  // Sync browser URL with active view & key view state (push on view switches, replace on in-view updates)
  useEffect(() => {
    if (typeof window === 'undefined') return;
    if (isPoppingHistoryRef.current) {
      isPoppingHistoryRef.current = false;
      return;
    }
    const nextUrl = buildUrlFromState({
      view: activeView,
      catalogDock,
      monitorJobId: workspace.jobs.length > 0 ? activeMonitorJobId : monitorJobId,
      analyticsJobIds: workspace.jobs.length > 0 ? activeAnalyticsJobIds : analyticsJobIds,
      analyticsSubTab,
      selectedTrialId,
      arenaJobId: workspace.jobs.length > 0 ? activeAnalyticsJobId : analyticsJobId,
      assistantSessionId,
    });
    const currentUrl = window.location.pathname + window.location.search;
    if (currentUrl !== nextUrl) {
      if (pushNextUrlRef.current) {
        window.history.pushState(null, '', nextUrl);
      } else {
        window.history.replaceState(null, '', nextUrl);
      }
    }
    pushNextUrlRef.current = false;
  }, [
    activeView,
    catalogDock,
    monitorJobId,
    activeMonitorJobId,
    analyticsJobIds,
    activeAnalyticsJobIds,
    analyticsJobId,
    activeAnalyticsJobId,
    analyticsSubTab,
    selectedTrialId,
    assistantSessionId,
    workspace.jobs.length,
  ]);

  // Support browser Back / Forward navigation seamlessly
  useEffect(() => {
    if (typeof window === 'undefined') return;
    const handlePopState = () => {
      const parsed = parseUrlState(window.location.pathname, window.location.search);
      isPoppingHistoryRef.current = true;
      setActiveView(parsed.view);
      if (parsed.catalogDock) setCatalogDock(parsed.catalogDock);
      if (parsed.monitorJobId !== undefined) setMonitorJobId(parsed.monitorJobId);
      if (parsed.analyticsJobIds && parsed.analyticsJobIds.length > 0) {
        setAnalyticsJobIds(parsed.analyticsJobIds);
        setAnalyticsJobId(parsed.analyticsJobIds[0]);
      } else if (parsed.arenaJobId) {
        setAnalyticsJobId(parsed.arenaJobId);
        setAnalyticsJobIds([parsed.arenaJobId]);
      }
      if (parsed.analyticsSubTab) setAnalyticsSubTab(parsed.analyticsSubTab);
      if (parsed.selectedTrialId !== undefined) setSelectedTrialId(parsed.selectedTrialId);
      if (parsed.assistantSessionId !== undefined) {
        setAssistantSessionId(parsed.assistantSessionId);
      }
    };
    window.addEventListener('popstate', handlePopState);
    return () => window.removeEventListener('popstate', handlePopState);
  }, []);

  const activeAnalyticsJobIdsKey = activeAnalyticsJobIds.join(',');

  const trialsByJobIdRef = useRef(workspace.trialsByJobId);
  trialsByJobIdRef.current = workspace.trialsByJobId;
  const jobsRef = useRef(workspace.jobs);
  jobsRef.current = workspace.jobs;

  const handleSelectAnalyticsJob = useCallback((jobId: string) => {
    setAnalyticsJobId(jobId);
    setAnalyticsJobIds([jobId]);
  }, []);

  const handleChangeAnalyticsJobIds = useCallback((nextIds: string[]) => {
    const unique = Array.from(new Set(nextIds.filter(Boolean)));
    if (unique.length === 0) return;
    setAnalyticsJobIds(unique);
    setAnalyticsJobId(unique[0]);
  }, []);

  useEffect(() => {
    if (activeMonitorJobId) void workspace.loadJobDetail(activeMonitorJobId);
  }, [activeMonitorJobId, activeView, workspace.loadJobDetail]);

  useEffect(() => {
    if (activeAnalyticsJobId && activeAnalyticsJobId !== activeMonitorJobId) {
      void workspace.loadJobDetail(activeAnalyticsJobId);
    }
  }, [activeAnalyticsJobId, activeMonitorJobId, workspace.loadJobDetail]);

  // Ensure every selected analytics job has its trials loaded when viewing Analytics
  useEffect(() => {
    if (activeView !== 'analytics') return;
    const ids = activeAnalyticsJobIdsKey ? activeAnalyticsJobIdsKey.split(',') : [];
    for (const id of ids) {
      const cached = trialsByJobIdRef.current[id];
      const jobMeta = jobsRef.current.find((j) => j.id === id);
      const isRunning =
        jobMeta != null &&
        (jobMeta.status === 'running' ||
          jobMeta.status === 'pending' ||
          jobMeta.status === 'paused');
      if (!cached || isRunning || (jobMeta != null && jobMeta.total_trials > cached.length)) {
        void workspace.loadJobDetail(id);
      }
    }
  }, [activeView, activeAnalyticsJobIdsKey, workspace.loadJobDetail]);

  const monitorJob = useMemo(
    () => workspace.jobs.find((j) => j.id === activeMonitorJobId) ?? null,
    [workspace.jobs, activeMonitorJobId]
  );

  const anyJobActive = useMemo(
    () =>
      workspace.jobs.some(
        (j) => j.status === 'running' || j.status === 'pending' || j.status === 'paused'
      ),
    [workspace.jobs]
  );

  const { liveTraceEvents, sseConnected, clearLiveEvents } = useJobEvents({
    jobId: activeMonitorJobId,
    jobStatus: monitorJob?.status,
    onConnected: (jid) => void workspace.loadJobDetail(jid),
    onJobUpdated: workspace.applyJobUpdate,
    onTrialUpdated: workspace.applyTrialUpdate,
    onJobTerminal: (job) => {
      void workspace.loadJobDetail(job.id);
      void workspace.refreshJobsList();
    },
  });

  // Keep multi-job list and currently selected monitor job in sync even when multiple jobs run concurrently.
  useEffect(() => {
    if (!anyJobActive) return;
    if (activeView !== 'monitor' && activeView !== 'overview') return;
    const timer = window.setInterval(() => {
      void workspace.refreshJobsList();
      if (activeView === 'monitor' && activeMonitorJobId) {
        void workspace.loadJobDetail(activeMonitorJobId);
      }
    }, 5000);
    return () => window.clearInterval(timer);
  }, [anyJobActive, activeView, activeMonitorJobId, workspace.refreshJobsList, workspace.loadJobDetail]);

  const handleSelectMonitorJob = useCallback(
    (jobId: string) => {
      setMonitorJobId(jobId);
      clearLiveEvents();
      void workspace.loadJobDetail(jobId);
    },
    [clearLiveEvents, workspace.loadJobDetail]
  );

  const handleLaunchJob = useCallback(
    async (yamlText: string) => {
      const created = await workspace.handleLaunchJob(yamlText);
      if (created) {
        setMonitorJobId(created.id);
        clearLiveEvents();
        navigateToView('monitor');
      }
    },
    [workspace.handleLaunchJob, clearLiveEvents, navigateToView]
  );

  const handleTopBarSyncAssets = useCallback(async () => {
    setCatalogSyncing(true);
    setCatalogSyncNotice(null);
    try {
      const res = await workspace.handleSyncAssets();
      setCatalogSyncNotice(`+${res.assets_loaded} · ${res.tasks_loaded} tasks`);
      window.setTimeout(() => setCatalogSyncNotice(null), 5000);
    } catch (err) {
      setCatalogSyncNotice(err instanceof Error ? err.message : t.common.syncFailed);
    } finally {
      setCatalogSyncing(false);
    }
  }, [workspace.handleSyncAssets, t.common.syncFailed]);

  const handleOpenInPrismTraj = useCallback(
    async (jobId: string, opts?: OpenPrismTrajPayload) => {
      const key = `${jobId}:${opts?.trial_id ?? opts?.trial_a ?? opts?.view ?? 'job'}`;
      setOpeningPrismTrajKey(key);
      setPrismTrajNotice(null);

      const pendingWin = window.open('about:blank', '_blank');
      try {
        const res = await openJobInPrismTraj(jobId, opts);
        if (pendingWin && !pendingWin.closed) {
          pendingWin.location.href = res.url;
        } else {
          window.open(res.url, '_blank', 'noopener,noreferrer');
        }
      } catch (err) {
        if (pendingWin && !pendingWin.closed) pendingWin.close();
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

  const handleLoadDraftIntoBuilder = useCallback(
    (draft: AssistantDraftCard) => {
      const base = makeInitialBuilderConfig(workspace.catalog);
      const patch = draft.builder_config ?? {};
      const next: ExperimentConfig = {
        ...base,
        ...patch,
        name: typeof patch.name === 'string' ? patch.name : base.name,
        description: typeof patch.description === 'string' ? patch.description : base.description,
        repeats: typeof patch.repeats === 'number' ? patch.repeats : null,
        concurrency: typeof patch.concurrency === 'number' ? patch.concurrency : null,
        budget: { ...base.budget, ...(patch.budget ?? {}) },
        job_budget: { ...base.job_budget, ...(patch.job_budget ?? {}) },
        resources: { ...base.resources, ...(patch.resources ?? {}) },
        preemption: { ...(base.preemption ?? {}), ...(patch.preemption ?? {}) },
        sweep: { ...base.sweep, ...(patch.sweep ?? {}) },
        compose: {
          toolset: patch.compose?.toolset ?? base.compose.toolset,
          mcp: patch.compose?.mcp ?? base.compose.mcp,
          context: patch.compose?.context ?? base.compose.context,
          prompt: patch.compose?.prompt ?? base.compose.prompt,
        },
        exclude: Array.isArray(patch.exclude) ? patch.exclude : [],
      };
      workspace.setBuilderConfig(next);
      navigateToView('builder');
      setDraftLoadedBanner(t.assistant.draftLoadedToast);
      window.setTimeout(() => setDraftLoadedBanner(null), 6000);
    },
    [workspace.catalog, workspace.setBuilderConfig, navigateToView, t.assistant.draftLoadedToast]
  );

  const handleOpenAssistantWithJobs = useCallback(
    (jobIds: string[]) => {
      setAssistantHandoffJobs(jobIds);
      navigateToView('assistant');
    },
    [navigateToView]
  );

  const handleInspectTrialById = useCallback(
    (trialId: string) => {
      for (const [jid, list] of Object.entries(workspace.trialsByJobId)) {
        if (list.some((tr) => tr.id === trialId)) {
          handleSelectAnalyticsJob(jid);
          setSelectedTrialId(trialId);
          setAnalyticsSubTab('trace');
          navigateToView('analytics');
          return;
        }
      }
      // Fallback: match job suffix `tr_<8hex>_...` -> `job_<8hex>`
      const m = trialId.match(/^tr_([a-zA-Z0-9]+?)_\d+$/);
      if (m) {
        const candidateJob = workspace.jobs.find((j) => j.id.endsWith(m[1]));
        if (candidateJob) {
          handleSelectAnalyticsJob(candidateJob.id);
          setSelectedTrialId(trialId);
          setAnalyticsSubTab('trace');
          navigateToView('analytics');
          return;
        }
      }
      setSelectedTrialId(trialId);
      setAnalyticsSubTab('trace');
      navigateToView('analytics');
    },
    [workspace.trialsByJobId, workspace.jobs, handleSelectAnalyticsJob, navigateToView]
  );

  const runningTrialsCount = useMemo(() => {
    let total = 0;
    for (const j of workspace.jobs) {
      if (j.status === 'running' || j.status === 'pending') {
        const list = workspace.trialsByJobId[j.id];
        total += list
          ? list.filter((tr) => tr.status === 'running' || tr.status === 'grading').length
          : Math.max(0, (j.total_trials || 0) - (j.completed_trials || 0));
      }
    }
    return total;
  }, [workspace.jobs, workspace.trialsByJobId]);

  const totalAssetsCount = useMemo(
    () => Object.values(workspace.catalog).reduce((sum, list) => sum + list.length, 0),
    [workspace.catalog]
  );

  return (
    <div className="min-h-screen flex bg-[var(--pb-bg)] text-[var(--pb-text)]">
      <Sidebar
        activeView={activeView}
        onNavigate={navigateToView}
        runningTrialsCount={runningTrialsCount}
        totalAssetsCount={totalAssetsCount}
      />

      <div className="flex-1 flex flex-col min-w-0">
        <TopBar
          activeView={activeView}
          theme={theme}
          onToggleTheme={() => setTheme((prev) => (prev === 'dark' ? 'light' : 'dark'))}
          runningTrialsCount={runningTrialsCount}
          onNavigate={navigateToView}
          catalogActions={{
            activeDock: catalogDock,
            onOpenUpload: () => setCatalogUploadOpen(true),
            onSyncAssets: () => void handleTopBarSyncAssets(),
            syncingAssets: catalogSyncing,
            syncNotice: catalogSyncNotice,
          }}
        />

        <main className="flex-1 p-5 max-w-[1600px] w-full mx-auto">
          {workspace.loadError && (
            <div className="mb-4 rounded-xl border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 px-4 py-3 text-[13px] text-rose-700 dark:text-rose-300 flex items-center justify-between gap-3">
              <span>{workspace.loadError}</span>
              <button
                onClick={() => void workspace.refreshAll()}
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

          {draftLoadedBanner && (
            <div className="mb-4 rounded-xl border border-emerald-300 dark:border-emerald-800 bg-emerald-50 dark:bg-emerald-950/50 px-4 py-2.5 text-[13px] text-emerald-800 dark:text-emerald-200 flex items-center justify-between gap-3">
              <span>{draftLoadedBanner}</span>
              <button
                type="button"
                onClick={() => setDraftLoadedBanner(null)}
                className="p-0.5 hover:opacity-75 cursor-pointer"
              >
                <X className="w-4 h-4" />
              </button>
            </div>
          )}

          {activeView === 'overview' && (
            <OverviewView
              jobs={workspace.jobs}
              catalog={workspace.catalog}
              loading={workspace.loadingData}
              onRefresh={() => void workspace.refreshAll()}
              onNavigate={navigateToView}
              onOpenJobInMonitor={(jobId) => {
                handleSelectMonitorJob(jobId);
                navigateToView('monitor');
              }}
              onOpenJobInAnalytics={(jobId) => {
                handleSelectAnalyticsJob(jobId);
                setAnalyticsSubTab('matrix');
                navigateToView('analytics');
              }}
              onOpenInPrismTraj={(jobId, opts) => void handleOpenInPrismTraj(jobId, opts)}
              openingPrismTraj={openingPrismTrajKey !== null}
              onOpenImportJob={() => setImportJobModalOpen(true)}
              onSelectDockInCatalog={(kind) => {
                setCatalogDock(kind);
                navigateToView('catalog');
              }}
            />
          )}

          {activeView === 'catalog' && (
            <CatalogView
              catalog={workspace.catalog}
              activeDock={catalogDock}
              onChangeDock={setCatalogDock}
              benchmarkGroups={workspace.benchmarkGroups}
              onSaveBenchmarkGroup={workspace.handleSaveBenchmarkGroup}
              onDeleteBenchmarkGroup={workspace.handleDeleteBenchmarkGroup}
              onSaveModelAsset={workspace.handleSaveModelAsset}
              onDeleteModelAsset={workspace.handleDeleteModelAsset}
              onSaveDeclarativeAsset={workspace.handleSaveDeclarativeAsset}
              onDeleteAnyAsset={workspace.handleDeleteAnyAsset}
              onRefreshCatalog={workspace.handleRefreshCatalog}
              uploadModalOpen={catalogUploadOpen}
              onOpenUploadModal={() => setCatalogUploadOpen(true)}
              onCloseUploadModal={() => setCatalogUploadOpen(false)}
            />
          )}

          {activeView === 'builder' && (
            <BuilderView
              catalog={workspace.catalog}
              config={workspace.builderConfig}
              onChangeConfig={workspace.setBuilderConfig}
              submitting={workspace.submittingJob}
              submitError={workspace.submitError}
              onLaunchJob={handleLaunchJob}
              benchmarkGroups={workspace.benchmarkGroups}
              onSaveBenchmarkGroup={workspace.handleSaveBenchmarkGroup}
              onDeleteBenchmarkGroup={workspace.handleDeleteBenchmarkGroup}
              onSaveModelAsset={workspace.handleSaveModelAsset}
              harnessPresets={workspace.harnessPresets}
              onSaveHarnessPreset={workspace.handleSaveHarnessPreset}
              onDeleteHarnessPreset={workspace.handleDeleteHarnessPreset}
            />
          )}

          {activeView === 'monitor' && (
            <MonitorView
              jobs={workspace.jobs}
              selectedJobId={activeMonitorJobId}
              trials={activeMonitorJobId ? workspace.trialsByJobId[activeMonitorJobId] ?? [] : []}
              loading={workspace.loadingData}
              sseConnected={sseConnected}
              onSelectJob={handleSelectMonitorJob}
              onRefreshJob={() => {
                void workspace.refreshAll();
                if (activeMonitorJobId) void workspace.loadJobDetail(activeMonitorJobId);
              }}
              onCancelJob={workspace.handleCancelJob}
              onPauseJob={workspace.handlePauseJob}
              onResumeJob={workspace.handleResumeJob}
              onUpdateJobConcurrency={workspace.handleUpdateJobConcurrency}
              onCancelTrial={workspace.handleCancelTrial}
              onPauseTrial={workspace.handlePauseTrial}
              onResumeTrial={workspace.handleResumeTrial}
              onRetryTrial={workspace.handleRetryTrial}
              onRetryFailed={workspace.handleRetryFailedTrials}
              onResumeFailed={workspace.handleResumeFailedTrials}
              onDeleteJob={workspace.handleDeleteJob}
              liveTraceEvents={liveTraceEvents}
              benchmarkAssets={workspace.catalog.benchmark}
              modelAssets={workspace.catalog.model}
              onInspectTrial={(jobId, trialId) => {
                handleSelectAnalyticsJob(jobId);
                setSelectedTrialId(trialId);
                setAnalyticsSubTab('trace');
                navigateToView('analytics');
              }}
              onOpenInPrismTraj={(jobId, opts) => void handleOpenInPrismTraj(jobId, opts)}
              openingPrismTraj={openingPrismTrajKey !== null}
            />
          )}

          {activeView === 'analytics' && (
            <AnalyticsView
              jobs={workspace.jobs}
              selectedJobId={activeAnalyticsJobId}
              selectedJobIds={activeAnalyticsJobIds}
              trials={activeAnalyticsJobId ? workspace.trialsByJobId[activeAnalyticsJobId] ?? [] : []}
              trialsByJobId={workspace.trialsByJobId}
              loading={workspace.loadingData}
              onSelectJob={handleSelectAnalyticsJob}
              onChangeSelectedJobIds={handleChangeAnalyticsJobIds}
              subTab={analyticsSubTab}
              onChangeSubTab={setAnalyticsSubTab}
              selectedTrialId={selectedTrialId}
              onSelectTrialId={setSelectedTrialId}
              onOpenInPrismTraj={(jobId, opts) => void handleOpenInPrismTraj(jobId, opts)}
              openingPrismTraj={openingPrismTrajKey !== null}
              onOpenImportJob={() => setImportJobModalOpen(true)}
              onOpenInAssistant={handleOpenAssistantWithJobs}
            />
          )}

          {activeView === 'arena' && (
            <ArenaView
              jobs={workspace.jobs}
              selectedJobId={activeAnalyticsJobId}
              trials={activeAnalyticsJobId ? workspace.trialsByJobId[activeAnalyticsJobId] ?? [] : []}
              modelAssets={workspace.catalog.model}
              benchmarkAssets={workspace.catalog.benchmark}
              onSelectJob={setAnalyticsJobId}
              onComparisonSubmitted={(jid) => {
                void workspace.loadJobDetail(jid);
                void workspace.refreshJobsList();
              }}
            />
          )}

          {activeView === 'assistant' && (
            <AssistantView
              jobs={workspace.jobs}
              modelAssets={workspace.catalog.model}
              activeSessionId={assistantSessionId}
              onChangeSessionId={setAssistantSessionId}
              initialContextJobIds={assistantHandoffJobs}
              onConsumeInitialContext={() => setAssistantHandoffJobs([])}
              onLoadDraftIntoBuilder={handleLoadDraftIntoBuilder}
              onOpenJob={(jobId) => {
                handleSelectMonitorJob(jobId);
                navigateToView('monitor');
              }}
              onInspectTrial={handleInspectTrialById}
              onJobsMutated={() => {
                void workspace.refreshJobsList();
              }}
            />
          )}
        </main>
      </div>

      <ImportJobModal
        open={importJobModalOpen}
        onClose={() => setImportJobModalOpen(false)}
        onImport={workspace.handleImportJobArchive}
        onOpenImportedInAnalytics={(jobId) => {
          handleSelectAnalyticsJob(jobId);
          setAnalyticsSubTab('matrix');
          navigateToView('analytics');
        }}
      />
    </div>
  );
};

export default App;
