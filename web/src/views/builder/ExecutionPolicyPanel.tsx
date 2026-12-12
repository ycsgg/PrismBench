import React, { useEffect, useState } from 'react';
import { HelpCircle, Sliders } from 'lucide-react';
import type { ExperimentConfig, TokenAccounting } from '../../types/prism';
import { NumericInput } from '../../components/NumericInput';
import { useI18n } from '../../i18n';

interface ThresholdNumericInputProps {
  value: number;
  minPositive: number;
  zeroLabel: string;
  rangeHint: string;
  onChange: (value: number) => void;
}

/**
 * Numeric input accepting ONLY `0` (disabled/unlimited) or `>= minPositive`.
 * - Typing `1..(minPositive - 1)` keeps the draft visible with an inline amber warning
 *   without committing an invalid value, and clamps to `minPositive` on blur.
 * - ArrowUp from `0` jumps directly to `minPositive`; ArrowDown at/below `minPositive` jumps to `0`.
 */
const ThresholdNumericInput: React.FC<ThresholdNumericInputProps> = ({
  value,
  minPositive,
  zeroLabel,
  rangeHint,
  onChange,
}) => {
  const [focused, setFocused] = useState(false);
  const [draft, setDraft] = useState<string>(() => String(value));

  useEffect(() => {
    if (!focused) {
      setDraft(String(value));
    }
  }, [value, focused]);

  const parsedDraft = draft.trim() === '' ? null : Number.parseInt(draft.trim(), 10);
  const isInvalidDraft =
    parsedDraft !== null &&
    !Number.isNaN(parsedDraft) &&
    parsedDraft > 0 &&
    parsedDraft < minPositive;

  const commit = (next: number) => {
    const normalized = next <= 0 ? 0 : Math.max(minPositive, Math.trunc(next));
    setDraft(String(normalized));
    if (normalized !== value) {
      onChange(normalized);
    }
  };

  const handleChange = (e: React.ChangeEvent<HTMLInputElement>) => {
    const raw = e.target.value;
    if (!/^\d*$/.test(raw)) return;
    setDraft(raw);
    if (raw === '') return;
    const parsed = Number.parseInt(raw, 10);
    if (Number.isNaN(parsed)) return;
    if (parsed === 0 || parsed >= minPositive) {
      onChange(parsed);
    }
  };

  const handleBlur = () => {
    setFocused(false);
    const trimmed = draft.trim();
    if (trimmed === '') {
      commit(0);
      return;
    }
    const parsed = Number.parseInt(trimmed, 10);
    if (Number.isNaN(parsed)) {
      setDraft(String(value));
      return;
    }
    if (parsed <= 0) {
      commit(0);
    } else if (parsed < minPositive) {
      commit(minPositive);
    } else {
      commit(parsed);
    }
  };

  const handleKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'ArrowUp') {
      e.preventDefault();
      const curr = parsedDraft !== null && !Number.isNaN(parsedDraft) ? parsedDraft : value;
      commit(curr < minPositive ? minPositive : curr + 1);
    } else if (e.key === 'ArrowDown') {
      e.preventDefault();
      const curr = parsedDraft !== null && !Number.isNaN(parsedDraft) ? parsedDraft : value;
      commit(curr <= minPositive ? 0 : curr - 1);
    }
  };

  const showZeroPill = value === 0 && (!focused || draft === '0' || draft === '');

  return (
    <div>
      <div className="relative flex items-center">
        <input
          type="text"
          inputMode="numeric"
          value={draft}
          onFocus={() => setFocused(true)}
          onBlur={handleBlur}
          onChange={handleChange}
          onKeyDown={handleKeyDown}
          className={`w-full rounded-md border bg-[var(--pb-surface-2)] font-mono text-[13px] tabular-nums text-[var(--pb-text)] focus:outline-none ${
            isInvalidDraft
              ? 'border-amber-500 focus:border-amber-500'
              : 'border-[var(--pb-border-strong)] focus:border-blue-600'
          } ${showZeroPill ? 'pl-2.5 pr-16' : 'px-2.5'} py-1.5`}
        />
        {showZeroPill && (
          <span className="pointer-events-none absolute right-2 px-1.5 py-0.5 rounded text-[10.5px] font-semibold bg-emerald-50 dark:bg-emerald-950/70 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800 leading-none">
            {zeroLabel}
          </span>
        )}
      </div>
      <div
        className={`mt-1 text-[10.5px] leading-snug ${
          isInvalidDraft
            ? 'text-amber-600 dark:text-amber-400 font-medium'
            : 'text-[var(--pb-text-muted)]'
        }`}
      >
        {rangeHint}
      </div>
    </div>
  );
};

export interface ExecutionPolicyPanelProps {
  config: ExperimentConfig;
  currency: string;
  onChangeConfig: (next: ExperimentConfig) => void;
}

export const ExecutionPolicyPanel: React.FC<ExecutionPolicyPanelProps> = ({
  config,
  currency,
  onChangeConfig,
}) => {
  const { t } = useI18n();

  return (
    <div className="surface-card rounded-xl p-4 space-y-4">
      <div className="flex items-center gap-2 text-[13px] font-bold">
        <Sliders className="w-4 h-4 text-blue-600 dark:text-blue-400" />
        {t.builder.budgetTitle}
      </div>

      {/* Tier 1: Per-Trial Budget */}
      <div className="space-y-2.5">
        <div className="text-[12px] font-semibold text-blue-700 dark:text-blue-400">
          {t.builder.trialBudgetTitle}
        </div>
        <div className="grid grid-cols-2 gap-2.5">
          <div>
            <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
              {t.builder.maxTurnsLabel}
            </label>
            <NumericInput
              min={0}
              value={config.budget.max_turns}
              zeroMeansUnlimited
              unlimitedLabel={t.builder.unlimitedBadge}
              onChange={(v) =>
                onChangeConfig({
                  ...config,
                  budget: { ...config.budget, max_turns: v },
                })
              }
            />
          </div>
          <div>
            <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
              {t.builder.maxTokensLabel}
            </label>
            <NumericInput
              min={0}
              value={config.budget.max_tokens}
              zeroMeansUnlimited
              unlimitedLabel={t.builder.unlimitedBadge}
              onChange={(v) =>
                onChangeConfig({
                  ...config,
                  budget: { ...config.budget, max_tokens: v },
                })
              }
            />
          </div>
          <div>
            <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
              {t.builder.maxCostLabel} ({currency})
            </label>
            <NumericInput
              min={0}
              allowFloat
              value={config.budget.max_cost}
              zeroMeansUnlimited
              unlimitedLabel={t.builder.unlimitedBadge}
              onChange={(v) =>
                onChangeConfig({
                  ...config,
                  budget: { ...config.budget, max_cost: v, max_cost_usd: v },
                })
              }
            />
          </div>
          <div>
            <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
              {t.builder.wallTimeoutLabel}
            </label>
            <NumericInput
              min={0}
              value={config.budget.wall_timeout_sec}
              zeroMeansUnlimited
              unlimitedLabel={t.builder.unlimitedBadge}
              onChange={(v) =>
                onChangeConfig({
                  ...config,
                  budget: { ...config.budget, wall_timeout_sec: v },
                })
              }
            />
          </div>
        </div>

        {/* Token Accounting Toggle */}
        <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
          <span className="inline-flex items-center gap-1 text-[11.5px] text-[var(--pb-text-muted)]">
            <span>{t.builder.tokenAccountingLabel}</span>
            <span
              className="relative inline-flex items-center group cursor-help"
              title={t.builder.tokenAccountingTooltip}
              tabIndex={0}
              aria-label={t.builder.tokenAccountingTooltip}
            >
              <HelpCircle className="w-3.5 h-3.5 text-[var(--pb-text-muted)] hover:text-blue-600 dark:hover:text-blue-400 transition" />
              <span className="pointer-events-none opacity-0 group-hover:opacity-100 group-focus:opacity-100 transition-opacity duration-150 absolute bottom-full left-0 mb-1.5 w-64 p-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[11px] leading-relaxed text-[var(--pb-text-secondary)] shadow-lg z-30">
                {t.builder.tokenAccountingTooltip}
              </span>
            </span>
          </span>
          <div className="inline-flex items-center rounded-md p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)]">
            {(
              [
                { id: 'total' as TokenAccounting, label: t.builder.accountingTotal },
                { id: 'billable' as TokenAccounting, label: t.builder.accountingBillable },
              ]
            ).map((opt) => (
              <button
                key={opt.id}
                type="button"
                onClick={() =>
                  onChangeConfig({
                    ...config,
                    budget: { ...config.budget, token_accounting: opt.id },
                  })
                }
                className={`px-2 py-0.5 rounded text-[11.5px] font-semibold cursor-pointer transition ${
                  config.budget.token_accounting === opt.id
                    ? 'bg-blue-600 text-white'
                    : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                }`}
              >
                {opt.label}
              </button>
            ))}
          </div>
        </div>

        {/* Timeout / Budget Countdown Notice Toggle & Percentage Thresholds (opt-in, default off) */}
        <div className="pt-2 border-t border-[var(--pb-border)]/70 space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="inline-flex items-center gap-1 text-[11.5px] text-[var(--pb-text-muted)]">
              <span>{t.builder.budgetNoticesLabel}</span>
              <span
                className="relative inline-flex items-center group cursor-help"
                title={t.builder.budgetNoticesTooltip}
                tabIndex={0}
                aria-label={t.builder.budgetNoticesTooltip}
              >
                <HelpCircle className="w-3.5 h-3.5 text-[var(--pb-text-muted)] hover:text-blue-600 dark:hover:text-blue-400 transition" />
                <span className="pointer-events-none opacity-0 group-hover:opacity-100 group-focus:opacity-100 transition-opacity duration-150 absolute bottom-full left-0 mb-1.5 w-64 p-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[11px] leading-relaxed text-[var(--pb-text-secondary)] shadow-lg z-30">
                  {t.builder.budgetNoticesTooltip}
                </span>
              </span>
            </span>
            <div className="inline-flex items-center rounded-md p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)]">
              {(
                [
                  { id: false, label: t.builder.budgetNoticesOff },
                  { id: true, label: t.builder.budgetNoticesOn },
                ]
              ).map((opt) => (
                <button
                  key={String(opt.id)}
                  type="button"
                  onClick={() =>
                    onChangeConfig({
                      ...config,
                      budget: {
                        ...config.budget,
                        budget_notices: opt.id,
                        budget_notice_pcts:
                          opt.id && !(config.budget.budget_notice_pcts?.length)
                            ? [80, 90, 95]
                            : config.budget.budget_notice_pcts,
                      },
                    })
                  }
                  className={`px-2 py-0.5 rounded text-[11.5px] font-semibold cursor-pointer transition ${
                    Boolean(config.budget.budget_notices) === opt.id
                      ? opt.id
                        ? 'bg-blue-600 text-white'
                        : 'bg-slate-600 text-white'
                      : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                  }`}
                >
                  {opt.label}
                </button>
              ))}
            </div>
          </div>

          {config.budget.budget_notices && (
            <div className="flex flex-wrap items-center justify-between gap-2 pl-0.5">
              <label className="text-[11.5px] text-[var(--pb-text-muted)]">
                {t.builder.budgetNoticePctsLabel}
              </label>
              <div className="flex items-center gap-1.5">
                <input
                  type="text"
                  defaultValue={(config.budget.budget_notice_pcts?.length
                    ? config.budget.budget_notice_pcts
                    : [80, 90, 95]
                  ).join(', ')}
                  key={(config.budget.budget_notice_pcts ?? [80, 90, 95]).join(',')}
                  placeholder="80, 90, 95"
                  onBlur={(e) => {
                    const parsed = e.target.value
                      .split(/[,，\s]+/)
                      .map((s) => Math.round(Number(s.replace(/%/g, '').trim())))
                      .filter((n, idx, arr) => Number.isFinite(n) && n >= 1 && n <= 99 && arr.indexOf(n) === idx)
                      .sort((a, b) => a - b);
                    const next = parsed.length > 0 ? parsed : [80, 90, 95];
                    onChangeConfig({
                      ...config,
                      budget: { ...config.budget, budget_notice_pcts: next },
                    });
                  }}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter') {
                      (e.currentTarget as HTMLInputElement).blur();
                    }
                  }}
                  className="w-36 px-2 py-1 text-[12px] font-mono rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[var(--pb-text)] focus:outline-none focus:border-blue-500"
                />
                <span className="text-[11px] font-mono text-[var(--pb-text-muted)]">%</span>
              </div>
            </div>
          )}
        </div>
      </div>

      {/* Tier 2: Job Total Budget */}
      <div className="pt-3 border-t border-[var(--pb-border)] space-y-2.5">
        <div className="text-[12px] font-semibold text-slate-700 dark:text-slate-300">
          {t.builder.jobBudgetTitle}
        </div>
        <div className="grid grid-cols-2 gap-2.5">
          <div>
            <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
              {t.builder.jobMaxTokensLabel}
            </label>
            <NumericInput
              min={0}
              value={config.job_budget.total_max_tokens}
              zeroMeansUnlimited
              unlimitedLabel={t.builder.unlimitedBadge}
              onChange={(v) =>
                onChangeConfig({
                  ...config,
                  job_budget: { ...config.job_budget, total_max_tokens: v },
                })
              }
            />
          </div>
          <div>
            <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
              {t.builder.jobMaxCostLabel} ({currency})
            </label>
            <NumericInput
              min={0}
              allowFloat
              value={config.job_budget.total_max_cost}
              zeroMeansUnlimited
              unlimitedLabel={t.builder.unlimitedBadge}
              onChange={(v) =>
                onChangeConfig({
                  ...config,
                  job_budget: { ...config.job_budget, total_max_cost: v },
                })
              }
            />
          </div>
        </div>
      </div>

      {/* Tier 3: Container Resource Limits */}
      <div className="pt-3 border-t border-[var(--pb-border)] space-y-2.5">
        <div className="text-[12px] font-semibold text-slate-700 dark:text-slate-300">
          {t.builder.resourcesTitle}
        </div>
        <div className="grid grid-cols-2 gap-2.5">
          <div>
            <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
              {t.builder.resourceMemoryLabel}
            </label>
            <NumericInput
              min={0}
              value={config.resources?.memory_mb ?? 0}
              zeroMeansUnlimited
              unlimitedLabel={t.builder.unlimitedBadge}
              onChange={(v) =>
                onChangeConfig({
                  ...config,
                  resources: { ...(config.resources ?? {}), memory_mb: v },
                })
              }
            />
          </div>
          <div>
            <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
              {t.builder.resourceCpusLabel}
            </label>
            <NumericInput
              min={0}
              allowFloat
              value={config.resources?.cpus ?? 0}
              zeroMeansUnlimited
              unlimitedLabel={t.builder.unlimitedBadge}
              onChange={(v) =>
                onChangeConfig({
                  ...config,
                  resources: { ...(config.resources ?? {}), cpus: v },
                })
              }
            />
          </div>
        </div>
      </div>

      {/* Tier 4: Time-Slicing & Pause Preemption */}
      <div className="pt-3 border-t border-[var(--pb-border)] space-y-2.5">
        <div className="text-[12px] font-semibold text-slate-700 dark:text-slate-300">
          {t.builder.preemptionTitle}
        </div>
        <div className="grid grid-cols-2 gap-2.5">
          <div>
            <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
              {t.builder.timeSliceLabel}
            </label>
            <ThresholdNumericInput
              value={config.preemption?.time_slice_sec ?? 0}
              minPositive={120}
              zeroLabel={t.builder.noRotationBadge}
              rangeHint={t.builder.timeSliceRangeHint}
              onChange={(v) =>
                onChangeConfig({
                  ...config,
                  preemption: { ...(config.preemption ?? {}), time_slice_sec: v },
                })
              }
            />
          </div>
          <div>
            <label className="flex items-center gap-1 text-[11.5px] text-[var(--pb-text-muted)] mb-1">
              <span>{t.builder.maxPausedMemoryLabel}</span>
              <span
                className="relative inline-flex items-center group cursor-help"
                title={t.builder.maxPausedMemoryTooltip}
                tabIndex={0}
                aria-label={t.builder.maxPausedMemoryTooltip}
              >
                <HelpCircle className="w-3.5 h-3.5 text-[var(--pb-text-muted)] hover:text-blue-600 dark:hover:text-blue-400 transition" />
                <span className="pointer-events-none opacity-0 group-hover:opacity-100 group-focus:opacity-100 transition-opacity duration-150 absolute bottom-full right-0 mb-1.5 w-64 p-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[11px] leading-relaxed text-[var(--pb-text-secondary)] shadow-lg z-30">
                  {t.builder.maxPausedMemoryTooltip}
                </span>
              </span>
            </label>
            <ThresholdNumericInput
              value={config.preemption?.max_paused_memory_mb ?? 0}
              minPositive={100}
              zeroLabel={t.builder.unlimitedBadge}
              rangeHint={t.builder.maxPausedMemoryRangeHint}
              onChange={(v) =>
                onChangeConfig({
                  ...config,
                  preemption: { ...(config.preemption ?? {}), max_paused_memory_mb: v },
                })
              }
            />
          </div>
        </div>
        <div className="flex items-center justify-between gap-3 pt-1.5">
          <label className="flex items-start gap-2 cursor-pointer select-none">
            <input
              type="checkbox"
              className="mt-0.5 h-4 w-4 rounded border-slate-300 text-blue-600 focus:ring-blue-500"
              checked={Boolean(config.preemption?.auto_retry_errors)}
              onChange={(e) =>
                onChangeConfig({
                  ...config,
                  preemption: {
                    ...(config.preemption ?? {}),
                    auto_retry_errors: e.target.checked,
                    max_error_retries: e.target.checked
                      ? config.preemption?.max_error_retries || 1
                      : config.preemption?.max_error_retries,
                  },
                })
              }
            />
            <span className="text-[12px] leading-snug">
              <span className="font-medium text-slate-700 dark:text-slate-200 block">
                {t.builder.autoRetryErrorsLabel}
              </span>
              <span className="text-[11px] text-[var(--pb-text-muted)]">
                {t.builder.autoRetryErrorsDesc}
              </span>
            </span>
          </label>
          {config.preemption?.auto_retry_errors && (
            <div className="w-28 shrink-0">
              <label className="block text-[10.5px] text-[var(--pb-text-muted)] mb-0.5">
                {t.builder.maxErrorRetriesLabel}
              </label>
              <NumericInput
                min={1}
                max={5}
                value={config.preemption?.max_error_retries ?? 1}
                onChange={(v) =>
                  onChangeConfig({
                    ...config,
                    preemption: {
                      ...(config.preemption ?? {}),
                      max_error_retries: Math.max(1, v),
                    },
                  })
                }
              />
            </div>
          )}
        </div>
      </div>
    </div>
  );
};
