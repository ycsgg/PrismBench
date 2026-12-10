import { useCallback, useEffect, useRef, useState } from 'react';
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
  RunMode,
  Trial,
} from '../types/prism';
import {
  cancelJob,
  cancelTrial,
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
  listBenchmarkGroups,
  pauseJob,
  pauseTrial,
  resumeJob,
  resumeTrial,
  retryFailedTrials,
  retryTrial,
  syncWorkspaceAssets,
  updateAsset,
  updateBenchmarkGroup,
  updateModelAsset,
} from '../utils/apiClient';
import { EMPTY_CATALOG, makeInitialBuilderConfig } from '../utils/builderDefaults';

export interface UseWorkspaceDataOptions {
  onFirstJobsLoaded?: (firstJobId: string) => void;
  onJobDeleted?: (deletedJobId: string, nextJobId: string | null) => void;
}

/**
 * Owns live workspace state (catalog assets, benchmark groups, builder config,
 * jobs, trials) and all REST CRUD/lifecycle mutations against `prismd`.
 */
export function useWorkspaceData(options?: UseWorkspaceDataOptions) {
  const [catalog, setCatalog] = useState<Record<DockKind, AssetEnvelope[]>>(EMPTY_CATALOG);
  const [benchmarkGroups, setBenchmarkGroups] = useState<BenchmarkGroup[]>([]);
  const [builderConfig, setBuilderConfig] = useState<ExperimentConfig>(() =>
    makeInitialBuilderConfig(EMPTY_CATALOG)
  );
  const builderInitialized = useRef(false);

  const [jobs, setJobs] = useState<Job[]>([]);
  const [trialsByJobId, setTrialsByJobId] = useState<Record<string, Trial[]>>({});
  const [loadingData, setLoadingData] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [submittingJob, setSubmittingJob] = useState(false);
  const [submitError, setSubmitError] = useState<string | null>(null);

  const optsRef = useRef(options);
  optsRef.current = options;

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
        optsRef.current?.onFirstJobsLoaded?.(jobsData[0].id);
      }
    } catch (err) {
      setLoadError(err instanceof Error ? err.message : 'Failed to connect to prismd');
    } finally {
      setLoadingData(false);
    }
  }, []);

  useEffect(() => {
    void refreshAll();
  }, [refreshAll]);

  const loadJobDetail = useCallback(async (jobId: string) => {
    try {
      const detail = await fetchJobDetail(jobId);
      setJobs((prev) =>
        prev.some((j) => j.id === detail.job.id)
          ? prev.map((j) => (j.id === detail.job.id ? detail.job : j))
          : [detail.job, ...prev]
      );
      setTrialsByJobId((prev) => ({ ...prev, [jobId]: detail.trials }));
    } catch {
      // ignore transient poll/detail error
    }
  }, []);

  const applyJobUpdate = useCallback((updatedJob: Job) => {
    setJobs((prev) => prev.map((j) => (j.id === updatedJob.id ? updatedJob : j)));
  }, []);

  const applyTrialUpdate = useCallback((updatedTrial: Trial) => {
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
  }, []);

  const handleSaveBenchmarkGroup = useCallback(
    async (payload: BenchmarkGroupInput, editingId?: string) => {
      if (editingId) {
        const updated = await updateBenchmarkGroup(editingId, payload);
        setBenchmarkGroups((prev) => prev.map((g) => (g.id === updated.id ? updated : g)));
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
      void fetchAllAssets().then(setCatalog).catch(() => {});
    },
    []
  );

  const handleDeleteModelAsset = useCallback(async (id: string) => {
    await deleteModelAsset(id);
    setCatalog((prev) => ({ ...prev, model: prev.model.filter((m) => m.id !== id) }));
    setBuilderConfig((prev) => ({
      ...prev,
      sweep: { ...prev.sweep, model: prev.sweep.model.filter((mid) => mid !== id) },
    }));
  }, []);

  const handleSaveDeclarativeAsset = useCallback(
    async (
      kind: DeclarativeAssetKind,
      payload: DeclarativeAssetCreatePayload | DeclarativeAssetUpdatePayload,
      editingId?: string
    ) => {
      if (editingId) {
        const updated = await updateAsset(kind, editingId, payload as DeclarativeAssetUpdatePayload);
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
      void fetchAllAssets().then(setCatalog).catch(() => {});
    },
    []
  );

  const handleDeleteAnyAsset = useCallback(async (kind: DockKind, id: string) => {
    await deleteAsset(kind, id);
    setCatalog((prev) => ({ ...prev, [kind]: prev[kind].filter((a) => a.id !== id) }));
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

  const handleSyncAssets = useCallback(async (): Promise<AssetsSyncResponse> => {
    const res = await syncWorkspaceAssets();
    setCatalog(await fetchAllAssets());
    return res;
  }, []);

  const handleRefreshCatalog = useCallback(async () => {
    setCatalog(await fetchAllAssets());
  }, []);

  const handleLaunchJob = useCallback(async (yamlText: string): Promise<Job | null> => {
    setSubmittingJob(true);
    setSubmitError(null);
    try {
      const mode: RunMode = 'docker';
      const res = await createJob(yamlText, mode);
      setJobs((prev) => [res.job, ...prev.filter((j) => j.id !== res.job.id)]);
      setTrialsByJobId((prev) => ({ ...prev, [res.job.id]: res.trials ?? [] }));
      return res.job;
    } catch (err) {
      setSubmitError(err instanceof Error ? err.message : 'Failed to create job');
      return null;
    } finally {
      setSubmittingJob(false);
    }
  }, []);

  const handleCancelJob = useCallback(
    async (jobId: string) => {
      applyJobUpdate(await cancelJob(jobId));
      void loadJobDetail(jobId);
    },
    [applyJobUpdate, loadJobDetail]
  );

  const handlePauseJob = useCallback(
    async (jobId: string) => {
      applyJobUpdate(await pauseJob(jobId));
      void loadJobDetail(jobId);
    },
    [applyJobUpdate, loadJobDetail]
  );

  const handleResumeJob = useCallback(
    async (jobId: string) => {
      applyJobUpdate(await resumeJob(jobId));
      void loadJobDetail(jobId);
    },
    [applyJobUpdate, loadJobDetail]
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

  const handleRetryTrial = useCallback(
    async (jobId: string, trialId: string) => {
      const res = await retryTrial(trialId);
      if (res?.job) applyJobUpdate(res.job);
      if (res?.trial) applyTrialUpdate(res.trial);
      await loadJobDetail(jobId);
    },
    [applyJobUpdate, applyTrialUpdate, loadJobDetail]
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
      optsRef.current?.onJobDeleted?.(jobId, remaining[0]?.id ?? null);
      return remaining;
    });
    setTrialsByJobId((prev) => {
      const next = { ...prev };
      delete next[jobId];
      return next;
    });
  }, []);

  return {
    catalog,
    benchmarkGroups,
    builderConfig,
    setBuilderConfig,
    jobs,
    trialsByJobId,
    loadingData,
    loadError,
    submittingJob,
    submitError,
    refreshAll,
    loadJobDetail,
    applyJobUpdate,
    applyTrialUpdate,
    handleSaveBenchmarkGroup,
    handleDeleteBenchmarkGroup,
    handleSaveModelAsset,
    handleDeleteModelAsset,
    handleSaveDeclarativeAsset,
    handleDeleteAnyAsset,
    handleSyncAssets,
    handleRefreshCatalog,
    handleLaunchJob,
    handleCancelJob,
    handlePauseJob,
    handleResumeJob,
    handleCancelTrial,
    handlePauseTrial,
    handleResumeTrial,
    handleRetryTrial,
    handleRetryFailedTrials,
    handleDeleteJob,
  };
}
