import React from 'react';
import {
  AlertTriangle,
  ArrowLeft,
  CheckCircle2,
  Rocket,
  Sliders,
} from 'lucide-react';
import type {
  AssetEnvelope,
  DockKind,
  ExperimentConfig,
  HarnessModelSlot,
  ManifestLock,
  NetModulesConfig,
} from '../../types/prism';
import { formatNativeCost } from '../../utils/apiClient';
import { sanitizeHarnessParams } from '../../utils/compiler';
import { useI18n } from '../../i18n';
import { DockMatrixGrid } from './DockMatrixGrid';
import { YamlLockPreview } from './YamlLockPreview';

export interface CompileReviewPanelProps {
  catalog: Record<DockKind, AssetEnvelope[]>;
  config: ExperimentConfig;
  yamlText: string;
  lock: ManifestLock;
  compileSource: 'server' | 'fallback';
  selectedModels: AssetEnvelope[];
  selectedNets: AssetEnvelope[];
  selectedHarnesses: AssetEnvelope[];
  selectedBenchmarks: AssetEnvelope[];
  isPureDirectLLM: boolean;
  bySlotActive: boolean;
  declaredModelSlots: HarnessModelSlot[];
  hasFilteredEgress: boolean;
  effectiveNetModules: NetModulesConfig;
  submitting: boolean;
  submitError: string | null;
  onBackToEdit: (focusDock?: DockKind) => void;
  onLaunch: () => void;
}

export const CompileReviewPanel: React.FC<CompileReviewPanelProps> = ({
  catalog,
  config,
  yamlText,
  lock,
  compileSource,
  selectedModels,
  selectedNets,
  selectedHarnesses,
  selectedBenchmarks,
  isPureDirectLLM,
  bySlotActive,
  declaredModelSlots,
  hasFilteredEgress,
  effectiveNetModules,
  submitting,
  submitError,
  onBackToEdit,
  onLaunch,
}) => {
  const { t } = useI18n();
  const isCostUnlimited =
    (config.budget.max_cost ?? 0) <= 0 && (config.job_budget?.total_max_cost ?? 0) <= 0;

  const harnessParamsMap = sanitizeHarnessParams(config);
  const harnessParamEntries = Object.entries(harnessParamsMap).flatMap(([hid, pmap]) =>
    Object.entries(pmap).map(([k, vals]) => ({
      harness: hid,
      key: k,
      values: vals.map(String),
    }))
  );

  const policyTags: Array<{ label: string; value: string }> = [];
  if (config.budget.max_turns > 0) {
    policyTags.push({ label: t.builder.maxTurnsLabel, value: String(config.budget.max_turns) });
  }
  if (config.budget.max_tokens > 0) {
    policyTags.push({
      label: t.builder.maxTokensLabel,
      value: config.budget.max_tokens.toLocaleString(),
    });
  }
  if (config.budget.max_cost > 0) {
    policyTags.push({
      label: t.builder.maxCostLabel,
      value: formatNativeCost(config.budget.max_cost, lock.currency, 2),
    });
  }
  if (config.budget.wall_timeout_sec > 0) {
    policyTags.push({
      label: t.builder.wallTimeoutLabel,
      value: `${config.budget.wall_timeout_sec}s`,
    });
  }
  if (config.budget.budget_notices) {
    const pcts = config.budget.budget_notice_pcts?.length
      ? config.budget.budget_notice_pcts
      : [80, 90, 95];
    policyTags.push({
      label: t.builder.budgetNoticesLabel,
      value: pcts.map((p) => `${p}%`).join(' / '),
    });
  }
  if ((config.job_budget?.total_max_tokens ?? 0) > 0) {
    policyTags.push({
      label: t.builder.jobMaxTokensLabel,
      value: config.job_budget.total_max_tokens.toLocaleString(),
    });
  }
  if ((config.job_budget?.total_max_cost ?? 0) > 0) {
    policyTags.push({
      label: t.builder.jobMaxCostLabel,
      value: formatNativeCost(config.job_budget.total_max_cost, lock.currency, 2),
    });
  }
  if ((config.resources?.memory_mb ?? 0) > 0) {
    policyTags.push({ label: t.builder.resourceMemoryLabel, value: `${config.resources!.memory_mb} MB` });
  }
  if ((config.resources?.cpus ?? 0) > 0) {
    policyTags.push({ label: t.builder.resourceCpusLabel, value: `${config.resources!.cpus} vCPU` });
  }
  if ((config.resources?.pids_limit ?? 0) > 0) {
    policyTags.push({ label: t.builder.resourcePidsLabel, value: String(config.resources!.pids_limit) });
  }
  if ((config.preemption?.time_slice_sec ?? 0) > 0) {
    policyTags.push({
      label: t.builder.timeSliceLabel,
      value: `${config.preemption!.time_slice_sec}s`,
    });
  }
  if (config.preemption?.auto_retry_errors) {
    policyTags.push({
      label: t.builder.autoRetryErrorsLabel,
      value:
        (config.preemption.max_error_retries ?? 0) > 0
          ? `×${config.preemption.max_error_retries}`
          : 'ON',
    });
  }
  if (config.exclude.length > 0) {
    policyTags.push({
      label: t.builder.excludeTitle,
      value: `${config.exclude.length}`,
    });
  }

  return (
    <div className="space-y-5">
      {/* Top Action Bar for Step 2 */}
      <div className="surface-card rounded-xl p-4 space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex flex-wrap items-center gap-3 min-w-0">
            <button
              type="button"
              disabled={submitting}
              onClick={() => onBackToEdit()}
              className="inline-flex items-center gap-1.5 px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 disabled:opacity-40 text-[12.5px] font-semibold text-[var(--pb-text)] transition cursor-pointer"
            >
              <ArrowLeft className="w-3.5 h-3.5" />
              {t.builder.btnBackToEdit}
            </button>
            <div className="min-w-0">
              <div className="flex flex-wrap items-center gap-2">
                <CheckCircle2 className="w-4 h-4 text-emerald-600 dark:text-emerald-400 shrink-0" />
                <h2 className="text-[15px] font-bold text-[var(--pb-text)] truncate">
                  {t.builder.reviewTitle}
                </h2>
                <span
                  className={`font-mono text-[11px] px-2 py-0.5 rounded border ${
                    compileSource === 'server'
                      ? 'border-emerald-200 dark:border-emerald-800 bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300'
                      : 'border-amber-200 dark:border-amber-800 bg-amber-50 dark:bg-amber-950/60 text-amber-700 dark:text-amber-300'
                  }`}
                >
                  {compileSource === 'server'
                    ? t.builder.compileSourceServer
                    : t.builder.compileSourcePreview}
                </span>
              </div>
              <p className="text-[12px] text-[var(--pb-text-muted)] mt-0.5">
                {t.builder.reviewSubtitle}
              </p>
            </div>
          </div>

          <button
            type="button"
            disabled={lock.trial_count === 0 || submitting}
            onClick={onLaunch}
            className="inline-flex items-center gap-2 px-5 py-2.5 rounded-lg bg-emerald-600 hover:bg-emerald-700 disabled:opacity-40 text-white text-[13.5px] font-semibold shadow-sm transition cursor-pointer shrink-0"
          >
            <Rocket className="w-4 h-4" />
            {submitting ? t.builder.submitting : t.builder.btnConfirmRun}
          </button>
        </div>

        {submitError && (
          <div className="rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 px-3.5 py-2.5 text-[12.5px] text-rose-700 dark:text-rose-300 flex items-center gap-2">
            <AlertTriangle className="w-4 h-4 shrink-0" />
            <span>{submitError}</span>
          </div>
        )}
      </div>

      {/* Compiled Experiment Parameters Summary */}
      <div className="surface-card rounded-xl p-4 space-y-3.5">
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <Sliders className="w-4 h-4 text-blue-600 dark:text-blue-400" />
            <h3 className="text-[14px] font-bold text-[var(--pb-text)]">
              {t.builder.reviewParamsTitle}
            </h3>
          </div>
          {lock.lock_sha256 && (
            <code className="font-mono text-[11px] px-2 py-0.5 rounded bg-[var(--pb-surface-2)] text-[var(--pb-text-muted)] border border-[var(--pb-border)]">
              lock: {lock.lock_sha256.slice(0, 16)}…
            </code>
          )}
        </div>

        <div className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-6 gap-2.5">
          <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] px-3 py-2.5">
            <div className="text-[11px] font-semibold text-[var(--pb-text-muted)]">
              {t.builder.expName}
            </div>
            <div className="font-mono text-[13px] font-bold text-[var(--pb-text)] truncate mt-0.5" title={config.name.trim()}>
              {config.name.trim()}
            </div>
          </div>
          <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] px-3 py-2.5">
            <div className="text-[11px] font-semibold text-[var(--pb-text-muted)]">
              {t.builder.repeats}
            </div>
            <div className="font-mono text-[13px] font-bold text-[var(--pb-text)] mt-0.5 tabular-nums">
              {config.repeats}
            </div>
          </div>
          <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] px-3 py-2.5">
            <div className="text-[11px] font-semibold text-[var(--pb-text-muted)]">
              {t.builder.concurrencyShort}
            </div>
            <div className="font-mono text-[13px] font-bold text-[var(--pb-text)] mt-0.5 tabular-nums">
              {config.concurrency === 0 ? t.builder.unlimitedBadge : config.concurrency}
            </div>
          </div>
          <div className="rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50/70 dark:bg-blue-950/40 px-3 py-2.5">
            <div className="text-[11px] font-semibold text-blue-700 dark:text-blue-300">
              {t.builder.reviewTotalTrials}
            </div>
            <div className="font-mono text-[13px] font-bold text-blue-700 dark:text-blue-300 mt-0.5 tabular-nums">
              {lock.trial_count}
              {lock.excluded_count > 0 && (
                <span className="ml-1.5 text-[11px] font-normal text-amber-700 dark:text-amber-400">
                  (-{lock.excluded_count})
                </span>
              )}
            </div>
          </div>
          <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] px-3 py-2.5">
            <div className="text-[11px] font-semibold text-[var(--pb-text-muted)]">
              {t.builder.maxCeiling}
            </div>
            <div className="font-mono text-[13px] font-bold text-amber-700 dark:text-amber-400 mt-0.5 tabular-nums">
              {isCostUnlimited
                ? t.builder.unlimitedBadge
                : formatNativeCost(lock.estimated_max_cost, lock.currency, 2)}
            </div>
          </div>
          <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] px-3 py-2.5">
            <div className="text-[11px] font-semibold text-[var(--pb-text-muted)]">
              {t.builder.tokenAccountingLabel}
            </div>
            <div className="font-mono text-[12.5px] font-bold text-[var(--pb-text)] mt-0.5">
              {config.budget.token_accounting === 'billable'
                ? t.builder.accountingBillable
                : t.builder.accountingTotal}
            </div>
          </div>
        </div>

        {(policyTags.length > 0 || harnessParamEntries.length > 0) && (
          <div className="flex flex-wrap items-center gap-2 pt-1 border-t border-[var(--pb-border)]">
            {policyTags.map((tag, idx) => (
              <span
                key={`${tag.label}-${idx}`}
                className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md text-[11.5px] bg-[var(--pb-surface-2)] border border-[var(--pb-border)]"
              >
                <span className="text-[var(--pb-text-muted)]">{tag.label}:</span>
                <span className="font-mono font-semibold text-[var(--pb-text)]">{tag.value}</span>
              </span>
            ))}
            {harnessParamEntries.map((hp) => (
              <span
                key={`${hp.harness}.${hp.key}`}
                className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md text-[11.5px] bg-indigo-50/80 dark:bg-indigo-950/50 border border-indigo-200 dark:border-indigo-800 text-indigo-800 dark:text-indigo-200"
              >
                <span className="font-mono">{hp.harness}.{hp.key}:</span>
                <span className="font-mono font-semibold">{hp.values.join(', ')}</span>
              </span>
            ))}
          </div>
        )}
      </div>

      {/* Bench Assembly Diagram + Compiled YAML / Lockfile */}
      <div className="grid grid-cols-1 xl:grid-cols-12 gap-5 items-start">
        <div className="xl:col-span-7">
          <DockMatrixGrid
            catalog={catalog}
            config={config}
            selectedModels={selectedModels}
            selectedNets={selectedNets}
            selectedHarnesses={selectedHarnesses}
            selectedBenchmarks={selectedBenchmarks}
            isPureDirectLLM={isPureDirectLLM}
            bySlotActive={bySlotActive}
            declaredModelSlots={declaredModelSlots}
            hasFilteredEgress={hasFilteredEgress}
            effectiveNetModules={effectiveNetModules}
            onPickDock={(dock) => onBackToEdit(dock)}
          />
        </div>
        <div className="xl:col-span-5">
          <YamlLockPreview
            yamlText={yamlText}
            lock={lock}
            compiling={false}
            compileSource={compileSource}
            compileError={null}
          />
        </div>
      </div>
    </div>
  );
};
