import React from 'react';
import { AlertTriangle, FileCheck2, Loader2 } from 'lucide-react';
import type { DockKind, ExperimentConfig, FormulaFactor, ManifestLock } from '../../types/prism';
import { DOCK_META } from '../../data/dockMeta';
import { formatNativeCost } from '../../utils/apiClient';
import { useI18n } from '../../i18n';

export interface FormulaActionBarProps {
  config: ExperimentConfig;
  lock: ManifestLock;
  compiling?: boolean;
  validationMessage?: string | null;
  compileError?: string | null;
  submitError?: string | null;
  onSelectDock: (dock: DockKind) => void;
  onCompile: () => void;
}

export const FormulaActionBar: React.FC<FormulaActionBarProps> = ({
  config,
  lock,
  compiling = false,
  validationMessage = null,
  compileError = null,
  submitError = null,
  onSelectDock,
  onCompile,
}) => {
  const { t, dockShort } = useI18n();
  const isCostUnlimited =
    (config.budget.max_cost ?? 0) <= 0 && (config.job_budget?.total_max_cost ?? 0) <= 0;

  const formatFormulaPill = (f: FormulaFactor): string => {
    const name = dockShort(f.kind);
    if (f.kind === 'model' && f.mode === 'by_slot' && f.slotFactors && f.slotFactors.length > 0) {
      const inner = f.slotFactors
        .map((sf) => (sf.inheritsPrimary ? `${sf.label}(=)` : `${sf.label}(${sf.factor})`))
        .join(' × ');
      return `${name} [${inner}]`;
    }
    if (f.kind === 'harness' && f.harnessBreakdown && f.harnessBreakdown.length > 0) {
      const hasAnySweep = f.harnessBreakdown.some((b) => b.paramFactor > 1);
      if (hasAnySweep) {
        if (f.harnessBreakdown.length === 1) {
          return `${name} (1×${f.factor})`;
        }
        const sumExpr = f.harnessBreakdown.map((b) => b.paramFactor).join('+');
        return `${name} (${sumExpr}=${f.factor})`;
      }
    }
    if (!f.isComposable) {
      return `${name} (${f.factor})`;
    }
    if (f.mode === 'variants') {
      return `${name} (${f.variantCount} ${t.builder.formulaVariants} · ×${f.factor})`;
    }
    if (f.ablateCount > 0 && f.mountCount > 0) {
      return `${name} (${t.builder.formulaMounted} ${f.mountCount} + ±${f.ablateCount} · ×${f.factor})`;
    }
    if (f.ablateCount > 0) {
      return `${name} (±${f.ablateCount} · ×${f.factor})`;
    }
    if (f.mountCount > 0) {
      return `${name} (${t.builder.formulaMounted} ${f.mountCount} ${t.builder.formulaItems} · ×1)`;
    }
    return `${name} (${t.builder.formulaDefault} · ×1)`;
  };

  return (
    <div className="surface-card rounded-xl p-4 space-y-3.5">
      <div className="flex flex-wrap items-center justify-between gap-4">
        {/* Transparent Live Multiplication Formula */}
        <div className="flex flex-wrap items-center gap-1.5 text-[12px] flex-1 min-w-[260px]">
          <span className="text-[11.5px] font-semibold text-[var(--pb-text-muted)] mr-1">
            {t.builder.formulaTitle}:
          </span>
          {lock.formula_factors.map((f, idx) => {
            const meta = DOCK_META[f.kind];
            return (
              <React.Fragment key={f.kind}>
                {idx > 0 && (
                  <span className="font-mono text-[var(--pb-text-muted)] font-bold">×</span>
                )}
                <button
                  onClick={() => onSelectDock(f.kind)}
                  className={`inline-flex items-center gap-1.5 px-2 py-0.5 rounded-md font-mono text-[11.5px] border transition cursor-pointer ${
                    f.factor === 0
                      ? 'bg-rose-50 dark:bg-rose-950/60 border-rose-300 text-rose-700 dark:text-rose-300 font-bold'
                      : f.factor > 1
                        ? meta.badgeClass
                        : 'bg-[var(--pb-surface-2)] border-[var(--pb-border)] text-[var(--pb-text-secondary)] hover:border-slate-400'
                  }`}
                >
                  <span
                    className="w-1.5 h-1.5 rounded-full shrink-0"
                    style={{ backgroundColor: meta.hex }}
                  />
                  <span>{formatFormulaPill(f)}</span>
                </button>
              </React.Fragment>
            );
          })}

          {(config.repeats ?? 0) > 1 && (
            <>
              <span className="font-mono text-[var(--pb-text-muted)] font-bold">×</span>
              <span className="px-2 py-0.5 rounded-md font-mono text-[11.5px] bg-[var(--pb-surface-2)] border border-[var(--pb-border)] text-[var(--pb-text-secondary)]">
                {t.builder.formulaRepeats} ({config.repeats})
              </span>
            </>
          )}

          {lock.excluded_count > 0 && (
            <span className="px-2 py-0.5 rounded-md font-mono text-[11.5px] bg-amber-50 dark:bg-amber-950/50 border border-amber-200 dark:border-amber-800 text-amber-800 dark:text-amber-300">
              − {t.builder.excludedDetail} {lock.excluded_count}
            </span>
          )}

          <span className="font-mono font-bold text-[12.5px] text-blue-700 dark:text-blue-400 ml-1 tabular-nums">
            = {lock.trial_count} {t.builder.trialsSummary}
          </span>
        </div>

        {/* Right: Budget & Concurrency Summary + Submit */}
        <div className="flex flex-wrap items-center gap-3 shrink-0">
          <div className="flex flex-wrap items-center gap-2 font-mono text-[11.5px] tabular-nums">
            {config.concurrency === 0 && (
              <span className="px-2 py-0.5 rounded-md bg-emerald-50 dark:bg-emerald-950/60 border border-emerald-200 dark:border-emerald-800 text-emerald-700 dark:text-emerald-300 font-semibold">
                {t.builder.concurrencyShort}: {t.builder.unlimitedBadge}
              </span>
            )}
            <div className="text-amber-700 dark:text-amber-400 font-semibold">
              {t.builder.maxCeiling}:{' '}
              {isCostUnlimited
                ? t.builder.unlimitedBadge
                : formatNativeCost(lock.estimated_max_cost, lock.currency, 2)}
            </div>
          </div>

          <button
            type="button"
            disabled={compiling}
            onClick={onCompile}
            className="inline-flex items-center gap-2 px-4 py-2.5 rounded-lg bg-blue-600 hover:bg-blue-700 disabled:opacity-40 text-white text-[13px] font-semibold transition cursor-pointer"
          >
            {compiling ? (
              <Loader2 className="w-4 h-4 animate-spin" />
            ) : (
              <FileCheck2 className="w-4 h-4" />
            )}
            {compiling ? t.builder.compilingBtn : t.builder.btnCompile}
          </button>
        </div>
      </div>

      {(validationMessage || submitError || compileError) && (
        <div className="rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 px-3.5 py-2.5 text-[12.5px] text-rose-700 dark:text-rose-300 flex items-center gap-2">
          <AlertTriangle className="w-4 h-4 shrink-0" />
          <span>{validationMessage || submitError || compileError}</span>
        </div>
      )}
    </div>
  );
};
