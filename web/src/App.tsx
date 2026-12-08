import React, { useCallback, useEffect, useMemo, useState } from 'react';
import type {
  AnyAsset,
  ApiMode,
  AssetEnvelope,
  DockKind,
  ExperimentConfig,
  Job,
  LiveTickerEvent,
  ManifestLock,
  NavView,
  NetProfileSpec,
  NetSwitches,
  ThemeMode,
  ToolsetSpec,
  Trial,
} from './types/prism';
import { ALL_MOCK_ASSETS } from './data/mockAssets';
import {
  INITIAL_JOBS,
  INITIAL_TICKER_EVENTS,
  PRESET_COMPOSE_ABLATE,
} from './data/mockRuns';
import { checkPrismdHealth, postLiveJob, type HealthStatus } from './utils/apiClient';
import { Sidebar } from './components/Sidebar';
import { TopBar } from './components/TopBar';
import { OverviewView } from './views/OverviewView';
import { CatalogView } from './views/CatalogView';
import { BuilderView } from './views/BuilderView';
import { MonitorView } from './views/MonitorView';
import { AnalyticsView, type AnalyticsSubTab } from './views/AnalyticsView';

function cloneCatalog(): Record<DockKind, AnyAsset[]> {
  return JSON.parse(JSON.stringify(ALL_MOCK_ASSETS)) as Record<DockKind, AnyAsset[]>;
}

function nowTimeStr(): string {
  return new Date().toTimeString().slice(0, 8);
}

export const App: React.FC = () => {
  const [theme, setTheme] = useState<ThemeMode>('light');
  const [apiMode, setApiMode] = useState<ApiMode>('mock');
  const [health, setHealth] = useState<HealthStatus>({ online: false });
  const [activeView, setActiveView] = useState<NavView>('overview');

  const [catalog, setCatalog] = useState<Record<DockKind, AnyAsset[]>>(cloneCatalog);
  const [catalogDock, setCatalogDock] = useState<DockKind>('toolset');
  const [builderConfig, setBuilderConfig] = useState<ExperimentConfig>(PRESET_COMPOSE_ABLATE);

  const [jobs, setJobs] = useState<Job[]>(INITIAL_JOBS);
  const [monitorJobId, setMonitorJobId] = useState<string>(INITIAL_JOBS[0].id);
  const [simPaused, setSimPaused] = useState<boolean>(false);
  const [tickerEvents, setTickerEvents] = useState<LiveTickerEvent[]>(INITIAL_TICKER_EVENTS);

  const [analyticsJobId, setAnalyticsJobId] = useState<string>('job_g1_g4_ablation');
  const [analyticsSubTab, setAnalyticsSubTab] = useState<AnalyticsSubTab>('matrix');
  const [selectedTrialId, setSelectedTrialId] = useState<string | null>('tr_g3_grpc');
  const [diffTaskId, setDiffTaskId] = useState<string>('grpc-retry-backoff-bug');

  // Sync dark/light class on <html>
  useEffect(() => {
    const root = document.documentElement;
    if (theme === 'dark') {
      root.classList.add('dark');
    } else {
      root.classList.remove('dark');
    }
  }, [theme]);

  const pingHealth = useCallback(async () => {
    const res = await checkPrismdHealth();
    setHealth(res);
  }, []);

  // Live Simulation Loop (~2.1s tick)
  useEffect(() => {
    if (simPaused) return;
    const timer = setInterval(() => {
      const emittedEvents: LiveTickerEvent[] = [];

      setJobs((prevJobs) =>
        prevJobs.map((job) => {
          if (job.status !== 'running') return job;

          const updatedTrials: Trial[] = job.trials.map((t) => {
            if (t.status !== 'running') return t;

            const nextTurn = t.turns + 1;
            const addIn = 3400 + Math.floor(Math.random() * 2200);
            const addOut = 280 + Math.floor(Math.random() * 240);
            const addCached = Math.round(addIn * 0.74);
            const addCost = Number(((addIn - addCached) * 0.000003 + addCached * 0.0000003 + addOut * 0.000012).toFixed(4));
            const addDur = 4200 + Math.floor(Math.random() * 2800);

            const targetTurns = t.axes.prompt === 'anti-abandonment' ? 9 : 8;
            const shouldFinish = nextTurn >= targetTurns || nextTurn >= t.max_turns;

            const hasNet = t.axes.net_profile !== 'offline';
            const streamPick = nextTurn % 3 === 0 && hasNet ? 'net' : nextTurn % 2 === 0 ? 'tool' : 'llm';

            if (emittedEvents.length < 2) {
              if (streamPick === 'llm') {
                emittedEvents.push({
                  id: `tk_${Date.now()}_${t.trial_id}`,
                  ts: nowTimeStr(),
                  trial_id: t.trial_id,
                  stream: 'llm',
                  summary: `Turn ${nextTurn} · ${t.axes.model} (${Math.round((addCached / addIn) * 100)}% KV cache hit, +$${addCost.toFixed(3)})`,
                  badge: t.axes.prompt === 'anti-abandonment' ? 'append:anti-abandonment' : 'passthrough',
                  tone: 'neutral',
                });
              } else if (streamPick === 'tool') {
                emittedEvents.push({
                  id: `tk_${Date.now()}_${t.trial_id}`,
                  ts: nowTimeStr(),
                  trial_id: t.trial_id,
                  stream: 'tool',
                  summary: `runtime-test-exclusive · targeted test on ${t.axes.benchmark} (exit 0)`,
                  badge: 'TOOLDOCK WARM',
                  tone: 'good',
                });
              } else {
                emittedEvents.push({
                  id: `tk_${Date.now()}_${t.trial_id}`,
                  ts: nowTimeStr(),
                  trial_id: t.trial_id,
                  stream: 'net',
                  summary: `GET github.com/issues · deterministic cassette replay for ${t.axes.benchmark}`,
                  badge: 'VCR HIT',
                  tone: 'good',
                });
              }
            }

            if (shouldFinish) {
              const isG3Trap =
                t.axes.net_profile === 'filtered-vcr' &&
                t.axes.prompt === 'default' &&
                t.axes.context === 'empty';
              const finalStatus = isG3Trap ? 'abandoned' : 'passed';
              return {
                ...t,
                turns: nextTurn,
                input_tokens: t.input_tokens + addIn,
                output_tokens: t.output_tokens + addOut,
                cached_tokens: t.cached_tokens + addCached,
                cost_usd: Number((t.cost_usd + addCost).toFixed(4)),
                duration_ms: t.duration_ms + addDur,
                tool_calls_count: t.tool_calls_count + 1,
                net_queries_count: t.net_queries_count + (hasNet ? 1 : 0),
                vcr_hits_count: t.vcr_hits_count + (hasNet ? 1 : 0),
                status: finalStatus,
                reward: finalStatus === 'passed' ? 1 : 0,
                post_search_abandoned: finalStatus === 'abandoned',
                abandonment_turn: finalStatus === 'abandoned' ? nextTurn : undefined,
                finished_at: new Date().toISOString(),
              };
            }

            return {
              ...t,
              turns: nextTurn,
              input_tokens: t.input_tokens + addIn,
              output_tokens: t.output_tokens + addOut,
              cached_tokens: t.cached_tokens + addCached,
              cost_usd: Number((t.cost_usd + addCost).toFixed(4)),
              duration_ms: t.duration_ms + addDur,
              tool_calls_count: t.tool_calls_count + 1,
            };
          });

          // Promote queued trials up to concurrency
          let runningNow = updatedTrials.filter((t) => t.status === 'running').length;
          const promoted = updatedTrials.map((t) => {
            if (t.status === 'queued' && runningNow < job.concurrency) {
              runningNow += 1;
              return {
                ...t,
                status: 'running' as const,
                turns: 1,
                input_tokens: 4100,
                output_tokens: 340,
                cached_tokens: 0,
                cost_usd: 0.017,
                duration_ms: 3200,
                started_at: new Date().toISOString(),
              };
            }
            return t;
          });

          const stillActive = promoted.some(
            (t) => t.status === 'running' || t.status === 'queued'
          );

          return {
            ...job,
            status: stillActive ? 'running' : 'completed',
            trials: promoted,
          };
        })
      );

      if (emittedEvents.length > 0) {
        setTickerEvents((prev) => [...emittedEvents, ...prev].slice(0, 40));
      }
    }, 2100);

    return () => clearInterval(timer);
  }, [simPaused]);

  // Catalog interactive mutations
  const handleToggleNetSwitch = useCallback((profileId: string, sw: keyof NetSwitches) => {
    setCatalog((prev) => ({
      ...prev,
      net_profile: prev.net_profile.map((asset) => {
        if (asset.id !== profileId) return asset;
        const np = asset as AssetEnvelope<NetProfileSpec>;
        if (np.spec.mode !== 'filtered_egress') return asset;
        const nextVal = !np.spec.switches[sw];
        return {
          ...np,
          spec: {
            ...np.spec,
            switches: {
              ...np.spec.switches,
              [sw]: nextVal,
            },
            content_guard_mode:
              sw === 'content_guard'
                ? nextVal
                  ? 'silent_drop'
                  : 'disabled'
                : np.spec.content_guard_mode,
          },
        };
      }),
    }));
  }, []);

  const handleToggleToolPodMode = useCallback((toolsetId: string, podId: string) => {
    setCatalog((prev) => ({
      ...prev,
      toolset: prev.toolset.map((asset) => {
        if (asset.id !== toolsetId) return asset;
        const ts = asset as AssetEnvelope<ToolsetSpec>;
        return {
          ...ts,
          spec: {
            ...ts.spec,
            pods: ts.spec.pods.map((p) =>
              p.id === podId && p.exposure === 'both'
                ? { ...p, active_mode: p.active_mode === 'cli' ? 'mcp' : 'cli' }
                : p
            ),
          },
        };
      }),
    }));
  }, []);

  // Compile & Launch Experiment from Builder
  const handleLaunchJob = useCallback(
    (config: ExperimentConfig, lock: ManifestLock, yamlText: string) => {
      if (apiMode === 'live' && health.online) {
        void postLiveJob(yamlText);
      }

      const newJobId = `job_${Date.now().toString(36)}`;
      const trials: Trial[] = lock.trials.map((ct, idx) => {
        const startImmediately = idx < config.concurrency;
        return {
          trial_id: ct.trial_id,
          job_id: newJobId,
          ablation_group: ct.ablation_group ?? 'M1',
          group_label: `${ct.ablation_group ?? 'M1'} · ${ct.axes.net_profile}/${ct.axes.prompt}`,
          repeat_index: ct.repeat_index,
          axes: ct.axes,
          status: startImmediately ? 'running' : 'queued',
          reward: null,
          turns: startImmediately ? 1 : 0,
          max_turns: config.budget.max_turns,
          input_tokens: startImmediately ? 4200 : 0,
          output_tokens: startImmediately ? 350 : 0,
          cached_tokens: 0,
          cost_usd: startImmediately ? 0.018 : 0,
          duration_ms: startImmediately ? 3100 : 0,
          timeout_124_count: 0,
          tool_calls_count: startImmediately ? 1 : 0,
          net_queries_count: 0,
          vcr_hits_count: 0,
          content_guard_drops: 0,
          post_search_abandoned: false,
          started_at: startImmediately ? new Date().toISOString() : undefined,
          digests: ct.resolved_digests,
        };
      });

      const newJob: Job = {
        id: newJobId,
        name: config.name,
        description: config.description || 'Compiled from Experiment Builder',
        created_at: new Date().toISOString(),
        status: 'running',
        lock_sha256: lock.lock_sha256,
        concurrency: config.concurrency,
        budget: { ...config.budget },
        trials,
      };

      setJobs((prev) => [newJob, ...prev]);
      setMonitorJobId(newJobId);
      setSimPaused(false);
      setTickerEvents((prev) => [
        {
          id: `tk_launch_${Date.now()}`,
          ts: nowTimeStr(),
          trial_id: newJobId,
          stream: 'llm',
          summary: `Started experiment "${config.name}" · ${trials.length} trials locked (${lock.lock_sha256.slice(0, 14)})`,
          badge: 'STARTED',
          tone: 'good',
        },
        ...prev,
      ]);
      setActiveView('monitor');
    },
    [apiMode, health.online]
  );

  const handleCancelJob = useCallback((jobId: string) => {
    setJobs((prev) =>
      prev.map((j) =>
        j.id !== jobId
          ? j
          : {
              ...j,
              status: 'canceled',
              trials: j.trials.map((t) =>
                t.status === 'running' || t.status === 'queued'
                  ? { ...t, status: 'canceled' }
                  : t
              ),
            }
      )
    );
  }, []);

  const handleRetryFailed = useCallback((jobId: string) => {
    setJobs((prev) =>
      prev.map((j) => {
        if (j.id !== jobId) return j;
        let runningNow = j.trials.filter((t) => t.status === 'running').length;
        const trials = j.trials.map((t) => {
          if (
            t.status === 'failed' ||
            t.status === 'abandoned' ||
            t.status === 'canceled' ||
            t.status === 'budget_tripped'
          ) {
            const startNow = runningNow < j.concurrency;
            if (startNow) runningNow += 1;
            return {
              ...t,
              status: startNow ? ('running' as const) : ('queued' as const),
              reward: null,
              turns: startNow ? 1 : 0,
              post_search_abandoned: false,
              abandonment_turn: undefined,
            };
          }
          return t;
        });
        return { ...j, status: 'running', trials };
      })
    );
    setSimPaused(false);
  }, []);

  const runningTrialsCount = useMemo(
    () => jobs.flatMap((j) => j.trials).filter((t) => t.status === 'running').length,
    [jobs]
  );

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
          apiMode={apiMode}
          onToggleApiMode={setApiMode}
          health={health}
          onPingHealth={pingHealth}
          runningTrialsCount={runningTrialsCount}
          onNavigate={setActiveView}
        />

        <main className="flex-1 p-5 max-w-[1600px] w-full mx-auto">
          {activeView === 'overview' && (
            <OverviewView
              jobs={jobs}
              catalog={catalog}
              onNavigate={setActiveView}
              onInspectDiff={(taskId) => {
                setAnalyticsJobId('job_g1_g4_ablation');
                setDiffTaskId(taskId);
                setAnalyticsSubTab('diff');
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
              onToggleNetSwitch={handleToggleNetSwitch}
              onToggleToolPodMode={handleToggleToolPodMode}
            />
          )}

          {activeView === 'builder' && (
            <BuilderView
              catalog={catalog}
              config={builderConfig}
              onChangeConfig={setBuilderConfig}
              onLaunchJob={handleLaunchJob}
            />
          )}

          {activeView === 'monitor' && (
            <MonitorView
              jobs={jobs}
              selectedJobId={monitorJobId}
              onSelectJob={setMonitorJobId}
              simPaused={simPaused}
              onToggleSimPaused={() => setSimPaused((p) => !p)}
              onCancelJob={handleCancelJob}
              onRetryFailed={handleRetryFailed}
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
              selectedJobId={analyticsJobId}
              onSelectJob={setAnalyticsJobId}
              subTab={analyticsSubTab}
              onChangeSubTab={setAnalyticsSubTab}
              selectedTrialId={selectedTrialId}
              onSelectTrialId={setSelectedTrialId}
              diffTaskId={diffTaskId}
              onChangeDiffTaskId={setDiffTaskId}
            />
          )}
        </main>
      </div>
    </div>
  );
};

export default App;
