import React, { useMemo, useState } from 'react';
import {
  AlertTriangle,
  Check,
  ChevronDown,
  ChevronUp,
  Copy,
  FileCode2,
  Info,
  Layers,
  Shield,
} from 'lucide-react';
import type { Job, JobManifestComposeAxis, Trial } from '../../types/prism';
import { formatNativeCost } from '../../utils/apiClient';
import { formatAxisLabel } from '../../utils/trialFormat';
import { localizeWarning, useI18n } from '../../i18n';
import { formatCompactTokens } from './monitorStyles';

interface JobConfigPanelProps {
  job: Job;
  trials: Trial[];
  jobCurrency: string;
}

function formatSecondsHuman(sec: number | undefined, unlimitedLabel: string): string {
  if (!sec || sec <= 0) return unlimitedLabel;
  if (sec < 60) return `${sec}s`;
  const h = Math.floor(sec / 3600);
  const m = Math.floor((sec % 3600) / 60);
  const s = sec % 60;
  const parts: string[] = [];
  if (h > 0) parts.push(`${h}h`);
  if (m > 0) parts.push(`${m}m`);
  if (s > 0) parts.push(`${s}s`);
  return `${parts.join(' ')} (${sec}s)`;
}

function formatTimestamp(ts?: string | null): string {
  if (!ts) return '—';
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return ts;
  return d.toLocaleString();
}

function formatParamValue(v: unknown): string {
  if (typeof v === 'string' || typeof v === 'number' || typeof v === 'boolean') {
    return String(v);
  }
  try {
    return JSON.stringify(v);
  } catch {
    return String(v);
  }
}

export const JobConfigPanel: React.FC<JobConfigPanelProps> = ({ job, trials, jobCurrency }) => {
  const { t, locale } = useI18n();
  const cp = t.monitor.configPanel;
  const [copiedYaml, setCopiedYaml] = useState(false);
  const [copiedDigest, setCopiedDigest] = useState(false);
  const [yamlExpanded, setYamlExpanded] = useState(false);

  const manifest = job.manifest;
  const effectiveConcurrency =
    typeof job.concurrency === 'number'
      ? job.concurrency
      : typeof manifest?.concurrency === 'number'
        ? manifest.concurrency
        : null;
  const compiledConcurrency =
    typeof manifest?.concurrency === 'number' ? manifest.concurrency : null;

  // Extract sweep / compose / model_slots / harness_params from manifest,
  // with clean fallback derivation from trials when manifest isn't hydrated.
  const derivedMatrix = useMemo(() => {
    const manifestSweep = manifest?.sweep ?? manifest?.matrix;
    const hasManifestSweep = Boolean(manifestSweep && Object.keys(manifestSweep).length > 0);
    const hasManifestCompose = Boolean(
      manifest?.compose && Object.keys(manifest.compose).length > 0
    );
    const hasManifestSlots = Boolean(
      manifest?.model_slots && Object.keys(manifest.model_slots).length > 0
    );
    const hasManifestHarnessParams = Boolean(
      manifest?.harness_params && Object.keys(manifest.harness_params).length > 0
    );

    if (hasManifestSweep || hasManifestCompose || hasManifestSlots) {
      return {
        derived: false,
        sweep: manifestSweep ?? {},
        compose: manifest?.compose ?? {},
        modelSlots: manifest?.model_slots ?? {},
        harnessParams: hasManifestHarnessParams ? manifest!.harness_params! : {},
      };
    }

    const sweepMap: Record<string, Set<string>> = {};
    const mountedMap: Record<string, Set<string>> = {};
    const slotMap: Record<string, Set<string>> = {};
    const hParamMap: Record<string, Record<string, Set<string>>> = {};

    for (const tr of trials) {
      for (const [k, v] of Object.entries(tr.axes ?? {})) {
        if (!v) continue;
        if (!sweepMap[k]) sweepMap[k] = new Set();
        sweepMap[k].add(v);
      }
      for (const [k, list] of Object.entries(tr.mounted ?? {})) {
        for (const item of list ?? []) {
          if (!item) continue;
          if (!mountedMap[k]) mountedMap[k] = new Set();
          mountedMap[k].add(item);
        }
      }
      for (const [slot, m] of Object.entries(tr.model_slots ?? {})) {
        if (!m) continue;
        if (!slotMap[slot]) slotMap[slot] = new Set();
        slotMap[slot].add(m);
      }
      const harnessId = tr.axes?.harness;
      if (harnessId && tr.harness_params) {
        if (!hParamMap[harnessId]) hParamMap[harnessId] = {};
        for (const [pk, pv] of Object.entries(tr.harness_params)) {
          if (!hParamMap[harnessId][pk]) hParamMap[harnessId][pk] = new Set();
          hParamMap[harnessId][pk].add(formatParamValue(pv));
        }
      }
    }

    const sweep: Record<string, string[]> = {};
    for (const [k, set] of Object.entries(sweepMap)) {
      sweep[k] = Array.from(set);
    }
    const compose: Record<string, JobManifestComposeAxis> = {};
    for (const [k, set] of Object.entries(mountedMap)) {
      compose[k] = { mount: Array.from(set) };
    }
    const modelSlots: Record<string, string[]> = {};
    for (const [k, set] of Object.entries(slotMap)) {
      modelSlots[k] = Array.from(set);
    }
    const harnessParams: Record<string, Record<string, unknown[]>> = {};
    for (const [hid, params] of Object.entries(hParamMap)) {
      harnessParams[hid] = {};
      for (const [pk, set] of Object.entries(params)) {
        harnessParams[hid][pk] = Array.from(set);
      }
    }

    return {
      derived: trials.length > 0,
      sweep,
      compose,
      modelSlots,
      harnessParams,
    };
  }, [manifest, trials]);

  const budget = manifest?.budget ?? trials[0]?.budget;
  const jobBudget = manifest?.job_budget;
  const resources = manifest?.resources;
  const preemption = manifest?.preemption;
  const warnings = manifest?.warnings ?? [];
  const excludeRules = manifest?.exclude ?? [];
  const formula = manifest?.formula ?? [];

  const netModules = useMemo(() => {
    const raw =
      (manifest?.extra?.net_modules as Record<string, unknown> | undefined) ??
      (job.extra?.net_modules as Record<string, unknown> | undefined);
    if (!raw || typeof raw !== 'object') return null;
    return Object.keys(raw).length > 0 ? raw : null;
  }, [manifest?.extra, job.extra]);

  const retentionLabel = (val?: string) => {
    switch (val) {
      case 'deliverables_only':
        return cp.retentionDeliverablesOnly;
      case 'keep_all':
        return cp.retentionKeepAll;
      case 'compact':
      case '':
      case undefined:
        return cp.retentionCompact;
      default:
        return val;
    }
  };

  const handleCopyYaml = async () => {
    if (!job.experiment_yaml) return;
    try {
      await navigator.clipboard.writeText(job.experiment_yaml);
      setCopiedYaml(true);
      window.setTimeout(() => setCopiedYaml(false), 1600);
    } catch {
      // ignore clipboard errors
    }
  };

  const handleCopyDigest = async () => {
    const digest = manifest?.lock_digest || job.manifest_digest;
    if (!digest) return;
    try {
      await navigator.clipboard.writeText(digest);
      setCopiedDigest(true);
      window.setTimeout(() => setCopiedDigest(false), 1600);
    } catch {
      // ignore clipboard errors
    }
  };

  const sweepEntries = Object.entries(derivedMatrix.sweep).filter(([, vals]) => vals.length > 0);
  const slotEntries = Object.entries(derivedMatrix.modelSlots).filter(([, vals]) => vals.length > 0);
  const composeEntries = Object.entries(derivedMatrix.compose).filter(([, cfg]) => {
    return (
      (cfg.mount?.length ?? 0) > 0 ||
      (cfg.ablate?.length ?? 0) > 0 ||
      (cfg.variants?.length ?? 0) > 0
    );
  });
  const harnessParamEntries = Object.entries(derivedMatrix.harnessParams).filter(
    ([, params]) => Object.keys(params ?? {}).length > 0
  );

  const hasMatrixContent =
    sweepEntries.length > 0 ||
    slotEntries.length > 0 ||
    composeEntries.length > 0 ||
    harnessParamEntries.length > 0 ||
    excludeRules.length > 0;

  const lockDigest = manifest?.lock_digest || job.manifest_digest;
  const maxCostVal = budget?.max_cost || budget?.max_cost_usd || 0;
  const yamlLineCount = job.experiment_yaml ? job.experiment_yaml.split('\n').length : 0;

  return (
    <div className="space-y-4">
      {warnings.length > 0 && (
        <div className="rounded-xl border border-amber-200 dark:border-amber-800 bg-amber-50/80 dark:bg-amber-950/40 px-4 py-3 text-[12.5px] text-amber-800 dark:text-amber-200 space-y-1">
          <div className="inline-flex items-center gap-1.5 font-semibold">
            <AlertTriangle className="w-4 h-4 shrink-0" />
            <span>
              {cp.warningsTitle} ({warnings.length})
            </span>
          </div>
          <ul className="list-disc pl-5 space-y-0.5 text-[12px]">
            {warnings.map((w, idx) => (
              <li key={idx}>{localizeWarning(w, locale)}</li>
            ))}
          </ul>
        </div>
      )}

      {/* Card 1: Overview & Runtime Status */}
      <div className="surface-card rounded-xl p-5 space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h3 className="inline-flex items-center gap-2 text-[14px] font-bold text-[var(--pb-text)]">
            <Info className="w-4 h-4 text-blue-600 dark:text-blue-400" />
            <span>{cp.overviewTitle}</span>
          </h3>
          {lockDigest && (
            <button
              type="button"
              onClick={() => void handleCopyDigest()}
              title={cp.copyDigest}
              className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface-2)] hover:border-blue-400 font-mono text-[11.5px] text-[var(--pb-text-muted)] cursor-pointer transition"
            >
              <span>
                {cp.lockDigest}: {lockDigest.slice(0, 12)}
              </span>
              {copiedDigest ? (
                <Check className="w-3 h-3 text-emerald-600" />
              ) : (
                <Copy className="w-3 h-3" />
              )}
            </button>
          )}
        </div>

        <div className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-4 gap-3 text-[12.5px]">
          <KVItem label={cp.jobId} value={job.id} mono />
          <KVItem
            label={cp.status}
            value={
              job.desired_state
                ? `${job.status} (${cp.desiredState}: ${job.desired_state})`
                : job.status
            }
            mono
          />
          <KVItem label={cp.mode} value={job.mode || '—'} mono />
          <KVItem
            label={cp.concurrency}
            value={
              effectiveConcurrency === null
                ? '—'
                : effectiveConcurrency === 0
                  ? cp.unlimited
                  : compiledConcurrency !== null && compiledConcurrency !== effectiveConcurrency
                    ? `${effectiveConcurrency} (${cp.compiledSuffix}: ${
                        compiledConcurrency === 0 ? cp.unlimited : compiledConcurrency
                      })`
                    : String(effectiveConcurrency)
            }
            mono
          />
          <KVItem
            label={cp.repeats}
            value={typeof manifest?.repeats === 'number' ? String(manifest.repeats) : '—'}
            mono
          />
          <KVItem label={cp.totalTrials} value={String(job.total_trials)} mono />
          <KVItem
            label={cp.workspaceRetention}
            value={retentionLabel(manifest?.workspace_retention)}
          />
          <KVItem label={cp.createdAt} value={formatTimestamp(job.created_at)} />
          {job.started_at && (
            <KVItem label={cp.startedAt} value={formatTimestamp(job.started_at)} />
          )}
          {job.finished_at && (
            <KVItem label={cp.finishedAt} value={formatTimestamp(job.finished_at)} />
          )}
        </div>

        {(job.description || manifest?.description) && (
          <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] px-3.5 py-2.5 text-[12.5px] text-[var(--pb-text-secondary)]">
            <span className="font-semibold text-[var(--pb-text-muted)] mr-2">
              {cp.description}:
            </span>
            <span>{job.description || manifest?.description}</span>
          </div>
        )}

        {(job.abort_reason || job.error) && (
          <div className="rounded-lg border border-rose-200 dark:border-rose-800 bg-rose-50/70 dark:bg-rose-950/40 px-3.5 py-2.5 text-[12.5px] text-rose-700 dark:text-rose-300">
            <span className="font-semibold mr-2">{cp.abortReason}:</span>
            <span className="font-mono break-all">{job.abort_reason || job.error}</span>
          </div>
        )}
      </div>

      {/* Main 2-column grid: Matrix + Policy */}
      <div className="grid grid-cols-1 xl:grid-cols-2 gap-4">
        {/* Card 2: Experiment Matrix & Parameter Configuration */}
        <div className="surface-card rounded-xl p-5 space-y-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h3 className="inline-flex items-center gap-2 text-[14px] font-bold text-[var(--pb-text)]">
              <Layers className="w-4 h-4 text-indigo-600 dark:text-indigo-400" />
              <span>{cp.matrixTitle}</span>
            </h3>
            {formula.length > 0 && (
              <div className="inline-flex flex-wrap items-center gap-1 font-mono text-[11px] text-[var(--pb-text-muted)]">
                <span>{cp.formulaLabel}:</span>
                {formula.map((f, idx) => (
                  <React.Fragment key={`${f.axis}-${idx}`}>
                    {idx > 0 && <span>×</span>}
                    <span
                      title={`${f.label} (${f.mode})`}
                      className="px-1.5 py-0.5 rounded bg-[var(--pb-surface-2)] border border-[var(--pb-border)] text-[var(--pb-text)]"
                    >
                      {formatAxisLabel(f.axis)}:{f.factor}
                    </span>
                  </React.Fragment>
                ))}
                <span>=</span>
                <strong className="text-blue-700 dark:text-blue-400">{job.total_trials}</strong>
              </div>
            )}
          </div>

          {derivedMatrix.derived && (
            <div className="text-[11.5px] text-[var(--pb-text-muted)] bg-[var(--pb-surface-2)] border border-[var(--pb-border)] rounded-lg px-3 py-2">
              {cp.derivedHint}
            </div>
          )}

          {!hasMatrixContent ? (
            <div className="text-[12.5px] text-[var(--pb-text-muted)] py-4 text-center">
              {cp.noMatrixData}
            </div>
          ) : (
            <div className="space-y-4">
              {sweepEntries.length > 0 && (
                <SectionBlock title={cp.sweepAxes}>
                  <div className="space-y-2.5">
                    {sweepEntries.map(([axis, vals]) => (
                      <div key={axis} className="space-y-1">
                        <div className="flex items-center gap-1.5 text-[11.5px] font-semibold text-[var(--pb-text-muted)]">
                          <span>{formatAxisLabel(axis)}</span>
                          <span className="font-mono text-[10.5px] px-1.5 py-0.2 rounded bg-[var(--pb-surface-2)] border border-[var(--pb-border)]">
                            {vals.length}
                          </span>
                        </div>
                        <div className="flex flex-wrap gap-1.5">
                          {vals.map((v) => (
                            <span
                              key={v}
                              className="px-2 py-0.5 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface-2)] font-mono text-[11.5px] text-[var(--pb-text)]"
                            >
                              {v}
                            </span>
                          ))}
                        </div>
                      </div>
                    ))}
                  </div>
                </SectionBlock>
              )}

              {slotEntries.length > 0 && (
                <SectionBlock title={cp.modelSlots}>
                  <div className="space-y-2">
                    {slotEntries.map(([slot, models]) => (
                      <div key={slot} className="flex flex-wrap items-center gap-1.5 text-[12px]">
                        <span className="px-2 py-0.5 rounded bg-indigo-50 dark:bg-indigo-950/60 border border-indigo-200 dark:border-indigo-800 text-indigo-700 dark:text-indigo-300 font-mono text-[11px] font-semibold">
                          {slot}
                        </span>
                        <span className="text-[var(--pb-text-muted)]">→</span>
                        {models.map((m) => (
                          <span
                            key={m}
                            className="px-2 py-0.5 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface-2)] font-mono text-[11.5px] text-[var(--pb-text)]"
                          >
                            {m}
                          </span>
                        ))}
                      </div>
                    ))}
                  </div>
                </SectionBlock>
              )}

              {composeEntries.length > 0 && (
                <SectionBlock title={cp.composeAxes}>
                  <div className="space-y-2.5">
                    {composeEntries.map(([axis, cfg]) => (
                      <div key={axis} className="space-y-1.5">
                        <div className="text-[11.5px] font-semibold text-[var(--pb-text-muted)]">
                          {formatAxisLabel(axis)}
                        </div>
                        <div className="flex flex-wrap items-center gap-1.5">
                          {(cfg.mount ?? []).map((item) => (
                            <span
                              key={`m-${item}`}
                              className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md border border-blue-200 dark:border-blue-800 bg-blue-50/75 dark:bg-blue-950/50 font-mono text-[11.5px] text-blue-800 dark:text-blue-200"
                            >
                              <span className="text-[10px] font-sans font-semibold opacity-75">
                                {cp.composeMount}
                              </span>
                              <span>{item}</span>
                            </span>
                          ))}
                          {(cfg.ablate ?? []).map((item) => (
                            <span
                              key={`a-${item}`}
                              className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md border border-violet-200 dark:border-violet-800 bg-violet-50/75 dark:bg-violet-950/50 font-mono text-[11.5px] text-violet-800 dark:text-violet-200"
                            >
                              <span className="text-[10px] font-sans font-semibold opacity-75">
                                {cp.composeAblate}
                              </span>
                              <span>{item}</span>
                            </span>
                          ))}
                          {(cfg.variants ?? []).map((v) => (
                            <span
                              key={`v-${v.name}`}
                              className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md border border-emerald-200 dark:border-emerald-800 bg-emerald-50/75 dark:bg-emerald-950/50 font-mono text-[11.5px] text-emerald-800 dark:text-emerald-200"
                            >
                              <span className="text-[10px] font-sans font-semibold opacity-75">
                                {cp.composeVariants}
                              </span>
                              <span>
                                {v.name}: [{(v.items ?? []).join(', ')}]
                              </span>
                            </span>
                          ))}
                        </div>
                      </div>
                    ))}
                  </div>
                </SectionBlock>
              )}

              {harnessParamEntries.length > 0 && (
                <SectionBlock title={cp.harnessParams}>
                  <div className="space-y-2">
                    {harnessParamEntries.map(([harnessId, params]) => (
                      <div key={harnessId} className="space-y-1">
                        <div className="font-mono text-[11.5px] font-semibold text-[var(--pb-text)]">
                          {harnessId}
                        </div>
                        <div className="flex flex-wrap gap-1.5">
                          {Object.entries(params).map(([pk, pvals]) => (
                            <span
                              key={pk}
                              className="px-2 py-0.5 rounded-md border border-amber-200 dark:border-amber-800 bg-amber-50/70 dark:bg-amber-950/40 font-mono text-[11.5px] text-amber-900 dark:text-amber-200"
                            >
                              {pk} = {(pvals ?? []).map(formatParamValue).join(' | ')}
                            </span>
                          ))}
                        </div>
                      </div>
                    ))}
                  </div>
                </SectionBlock>
              )}

              {excludeRules.length > 0 && (
                <SectionBlock title={cp.excludeRules}>
                  <div className="flex flex-wrap gap-1.5">
                    {excludeRules.map((rule, idx) => (
                      <span
                        key={idx}
                        className="px-2 py-0.5 rounded-md border border-rose-200 dark:border-rose-800 bg-rose-50/60 dark:bg-rose-950/40 font-mono text-[11.5px] text-rose-700 dark:text-rose-300"
                      >
                        {Object.entries(rule)
                          .map(([k, v]) => `${formatAxisLabel(k)}=${v}`)
                          .join(' ∧ ')}
                      </span>
                    ))}
                  </div>
                </SectionBlock>
              )}
            </div>
          )}
        </div>

        {/* Card 3: Budgets, Resources & Scheduling */}
        <div className="surface-card rounded-xl p-5 space-y-4">
          <h3 className="inline-flex items-center gap-2 text-[14px] font-bold text-[var(--pb-text)]">
            <Shield className="w-4 h-4 text-emerald-600 dark:text-emerald-400" />
            <span>{cp.policyTitle}</span>
          </h3>

          <SectionBlock title={cp.trialBudget}>
            <div className="grid grid-cols-2 sm:grid-cols-3 gap-2.5 text-[12px]">
              <KVItem
                label={cp.maxTurns}
                value={budget?.max_turns && budget.max_turns > 0 ? String(budget.max_turns) : cp.unlimited}
                mono
              />
              <KVItem
                label={cp.maxTokens}
                value={
                  budget?.max_tokens && budget.max_tokens > 0
                    ? formatCompactTokens(budget.max_tokens)
                    : cp.unlimited
                }
                mono
              />
              <KVItem
                label={cp.tokenAccounting}
                value={
                  budget?.token_accounting === 'billable' ? cp.tokenBillable : cp.tokenTotal
                }
              />
              <KVItem
                label={cp.maxCost}
                value={
                  maxCostVal > 0 ? formatNativeCost(maxCostVal, jobCurrency) : cp.unlimited
                }
                mono
              />
              <KVItem
                label={cp.wallTimeout}
                value={formatSecondsHuman(budget?.wall_timeout_sec, cp.unlimited)}
                mono
              />
              <KVItem
                label={cp.budgetNotices}
                value={
                  budget?.budget_notices
                    ? `${cp.enabled}${
                        budget.budget_notice_pcts && budget.budget_notice_pcts.length > 0
                          ? ` (${budget.budget_notice_pcts.map((p) => `${p}%`).join(', ')})`
                          : ''
                      }`
                    : cp.disabled
                }
              />
            </div>
          </SectionBlock>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
            <SectionBlock title={cp.jobBudget}>
              <div className="grid grid-cols-2 gap-2.5 text-[12px]">
                <KVItem
                  label={cp.totalMaxTokens}
                  value={
                    jobBudget?.total_max_tokens && jobBudget.total_max_tokens > 0
                      ? formatCompactTokens(jobBudget.total_max_tokens)
                      : cp.unlimited
                  }
                  mono
                />
                <KVItem
                  label={cp.totalMaxCost}
                  value={
                    jobBudget?.total_max_cost && jobBudget.total_max_cost > 0
                      ? formatNativeCost(
                          jobBudget.total_max_cost,
                          jobBudget.currency || jobCurrency
                        )
                      : cp.unlimited
                  }
                  mono
                />
              </div>
            </SectionBlock>

            <SectionBlock title={cp.resources}>
              <div className="grid grid-cols-3 gap-2 text-[12px]">
                <KVItem
                  label={cp.memoryLimit}
                  value={
                    resources?.memory_mb && resources.memory_mb > 0
                      ? `${resources.memory_mb} MiB`
                      : cp.unlimited
                  }
                  mono
                />
                <KVItem
                  label={cp.cpuLimit}
                  value={resources?.cpus && resources.cpus > 0 ? String(resources.cpus) : cp.unlimited}
                  mono
                />
                <KVItem
                  label={cp.pidsLimit}
                  value={
                    resources?.pids_limit && resources.pids_limit > 0
                      ? String(resources.pids_limit)
                      : cp.unlimited
                  }
                  mono
                />
              </div>
            </SectionBlock>
          </div>

          <SectionBlock title={cp.preemption}>
            <div className="grid grid-cols-2 sm:grid-cols-3 gap-2.5 text-[12px]">
              <KVItem
                label={cp.timeSlice}
                value={formatSecondsHuman(preemption?.time_slice_sec, cp.disabled)}
                mono
              />
              <KVItem
                label={cp.maxPausedMemory}
                value={
                  preemption?.max_paused_memory_mb && preemption.max_paused_memory_mb > 0
                    ? `${preemption.max_paused_memory_mb} MiB`
                    : cp.unlimited
                }
                mono
              />
              <KVItem
                label={cp.resumeGrace}
                value={
                  preemption?.resume_grace_sec && preemption.resume_grace_sec > 0
                    ? `${preemption.resume_grace_sec}s`
                    : '10s'
                }
                mono
              />
              <KVItem
                label={cp.autoRetryErrors}
                value={preemption?.auto_retry_errors ? cp.enabled : cp.disabled}
              />
              {preemption?.auto_retry_errors && (
                <KVItem
                  label={cp.maxErrorRetries}
                  value={String(
                    preemption.max_error_retries && preemption.max_error_retries > 0
                      ? preemption.max_error_retries
                      : 1
                  )}
                  mono
                />
              )}
            </div>
          </SectionBlock>

          {netModules && (
            <SectionBlock title={cp.netModules}>
              <div className="flex flex-wrap gap-1.5 text-[11.5px] font-mono">
                {Object.entries(netModules).map(([k, v]) => (
                  <span
                    key={k}
                    className="px-2 py-0.5 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text)]"
                  >
                    {k}: {formatParamValue(v)}
                  </span>
                ))}
              </div>
            </SectionBlock>
          )}

          {(manifest?.default_judge_model ||
            (manifest?.eval_judges && Object.keys(manifest.eval_judges).length > 0)) && (
            <SectionBlock title={cp.judges}>
              <div className="flex flex-wrap gap-1.5 text-[11.5px] font-mono">
                {manifest.default_judge_model && (
                  <span className="px-2 py-0.5 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text)]">
                    {cp.defaultJudge}: {manifest.default_judge_model}
                  </span>
                )}
                {Object.entries(manifest.eval_judges ?? {}).map(([evId, modelId]) => (
                  <span
                    key={evId}
                    className="px-2 py-0.5 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text)]"
                  >
                    {evId}: {modelId}
                  </span>
                ))}
              </div>
            </SectionBlock>
          )}
        </div>
      </div>

      {/* Card 4: Raw experiment.yaml */}
      <div className="surface-card rounded-xl p-5 space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h3 className="inline-flex items-center gap-2 text-[14px] font-bold text-[var(--pb-text)]">
            <FileCode2 className="w-4 h-4 text-slate-600 dark:text-slate-400" />
            <span>{cp.yamlTitle}</span>
            {yamlLineCount > 0 && (
              <span className="font-mono text-[11px] font-normal px-1.5 py-0.5 rounded bg-[var(--pb-surface-2)] border border-[var(--pb-border)] text-[var(--pb-text-muted)]">
                {yamlLineCount} lines
              </span>
            )}
          </h3>
          {job.experiment_yaml && (
            <div className="flex items-center gap-2">
              {yamlLineCount > 18 && (
                <button
                  type="button"
                  onClick={() => setYamlExpanded((prev) => !prev)}
                  className="inline-flex items-center gap-1 px-2.5 py-1 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[12px] font-semibold text-[var(--pb-text-secondary)] cursor-pointer transition"
                >
                  {yamlExpanded ? (
                    <>
                      <ChevronUp className="w-3.5 h-3.5" />
                      <span>{cp.collapseYaml}</span>
                    </>
                  ) : (
                    <>
                      <ChevronDown className="w-3.5 h-3.5" />
                      <span>{cp.expandYaml}</span>
                    </>
                  )}
                </button>
              )}
              <button
                type="button"
                onClick={() => void handleCopyYaml()}
                className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[12px] font-semibold text-[var(--pb-text-secondary)] cursor-pointer transition"
              >
                {copiedYaml ? (
                  <>
                    <Check className="w-3.5 h-3.5 text-emerald-600" />
                    <span className="text-emerald-700 dark:text-emerald-400">{cp.copied}</span>
                  </>
                ) : (
                  <>
                    <Copy className="w-3.5 h-3.5" />
                    <span>{cp.copyYaml}</span>
                  </>
                )}
              </button>
            </div>
          )}
        </div>

        {job.experiment_yaml ? (
          <pre
            className={`rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3.5 font-mono text-[12px] leading-relaxed text-[var(--pb-text)] overflow-x-auto whitespace-pre ${
              yamlExpanded ? '' : 'max-h-[340px] overflow-y-auto'
            }`}
          >
            {job.experiment_yaml}
          </pre>
        ) : (
          <div className="rounded-lg border border-dashed border-[var(--pb-border)] bg-[var(--pb-surface-2)] px-4 py-6 text-center text-[12.5px] text-[var(--pb-text-muted)]">
            {cp.noYaml}
          </div>
        )}
      </div>
    </div>
  );
};

const SectionBlock: React.FC<{ title: string; children: React.ReactNode }> = ({
  title,
  children,
}) => (
  <div className="space-y-2 pt-1 border-t border-[var(--pb-border)] first:border-t-0 first:pt-0">
    <div className="text-[11.5px] font-bold uppercase tracking-wide text-[var(--pb-text-muted)]">
      {title}
    </div>
    {children}
  </div>
);

const KVItem: React.FC<{ label: string; value: string; mono?: boolean }> = ({
  label,
  value,
  mono,
}) => (
  <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] px-3 py-2 min-w-0">
    <div className="text-[11px] text-[var(--pb-text-muted)] truncate">{label}</div>
    <div
      className={`text-[12.5px] font-semibold text-[var(--pb-text)] truncate mt-0.5 ${
        mono ? 'font-mono tabular-nums' : ''
      }`}
      title={value}
    >
      {value}
    </div>
  </div>
);
