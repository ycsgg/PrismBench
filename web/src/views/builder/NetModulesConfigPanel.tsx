import React from 'react';
import type {
  AssetEnvelope,
  NetFilterEngine,
  NetModulesConfig,
  NetSwitches,
} from '../../types/prism';
import { useI18n } from '../../i18n';

export interface NetModulesConfigPanelProps {
  effectiveNetModules: NetModulesConfig;
  models: AssetEnvelope[];
  onToggleModule: (sw: keyof NetSwitches) => void;
  onSetEngine: (
    field: 'time_cutoff_engine' | 'content_guard_engine',
    engine: NetFilterEngine
  ) => void;
  onUpdateModules: (patch: Partial<NetModulesConfig>) => void;
}

export const NetModulesConfigPanel: React.FC<NetModulesConfigPanelProps> = ({
  effectiveNetModules,
  models,
  onToggleModule,
  onSetEngine,
  onUpdateModules,
}) => {
  const { t } = useI18n();
  const usesReviewerLLM =
    (effectiveNetModules.time_cutoff && effectiveNetModules.time_cutoff_engine === 'llm') ||
    (effectiveNetModules.content_guard && effectiveNetModules.content_guard_engine === 'llm');

  return (
    <div className="pt-3 border-t border-[var(--pb-border)] space-y-3">
      <div className="text-[12.5px] font-bold text-rose-800 dark:text-rose-300">
        {t.builder.netModulesTitle}
      </div>
      <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
        {(['domain_url_filter', 'time_cutoff', 'content_guard', 'snapshot_cache'] as const).map(
          (sw) => {
            const on = effectiveNetModules[sw];
            const copy = t.catalog.netSwitches[sw];
            const hasEngine = sw === 'time_cutoff' || sw === 'content_guard';
            const engineField =
              sw === 'time_cutoff' ? 'time_cutoff_engine' : 'content_guard_engine';
            const currentEngine =
              sw === 'time_cutoff'
                ? effectiveNetModules.time_cutoff_engine
                : effectiveNetModules.content_guard_engine;

            return (
              <div
                key={sw}
                className={`rounded-lg border p-3 transition space-y-2 ${
                  on
                    ? 'border-rose-500 bg-[#FFF1F2] dark:bg-rose-500/16'
                    : 'border-[var(--pb-border)] bg-white dark:bg-[#111827] hover:border-rose-300'
                }`}
              >
                <button
                  type="button"
                  onClick={() => onToggleModule(sw)}
                  className="w-full text-left cursor-pointer"
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-[12.5px] font-semibold text-[var(--pb-text)]">
                      {copy.label}
                    </span>
                    <span
                      className={`inline-flex items-center w-9 h-5 rounded-full p-0.5 transition shrink-0 ${
                        on
                          ? 'bg-rose-600 justify-end'
                          : 'bg-slate-300 dark:bg-slate-600 justify-start'
                      }`}
                    >
                      <span className="w-4 h-4 rounded-full bg-white" />
                    </span>
                  </div>
                  <p className="text-[11.5px] text-[var(--pb-text-muted)] mt-1 leading-relaxed">
                    {copy.desc}
                  </p>
                </button>

                {/* Inline 2-option engine toggle (rule | llm ONLY — never hybrid) */}
                {hasEngine && on && (
                  <div className="pt-2 border-t border-rose-200/80 dark:border-rose-800/70 flex items-center justify-between gap-2">
                    <div className="inline-flex items-center rounded-md p-0.5 border border-rose-200 dark:border-rose-800 bg-white dark:bg-slate-900">
                      <button
                        type="button"
                        onClick={() => onSetEngine(engineField, 'rule')}
                        className={`px-2 py-0.5 rounded text-[11px] font-semibold cursor-pointer transition ${
                          currentEngine === 'rule'
                            ? 'bg-rose-600 text-white'
                            : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                        }`}
                      >
                        {t.builder.engineRule}
                      </button>
                      <button
                        type="button"
                        onClick={() => onSetEngine(engineField, 'llm')}
                        className={`px-2 py-0.5 rounded text-[11px] font-semibold cursor-pointer transition ${
                          currentEngine === 'llm'
                            ? 'bg-rose-600 text-white'
                            : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                        }`}
                      >
                        {t.builder.engineLlm}
                      </button>
                    </div>
                  </div>
                )}
              </div>
            );
          }
        )}
      </div>

      {/* Reviewer LLM Picker when either time_cutoff or content_guard uses llm */}
      {usesReviewerLLM && (
        <div className="rounded-lg border border-indigo-200 dark:border-indigo-800 bg-indigo-50/50 dark:bg-indigo-950/30 p-3 flex flex-wrap items-center justify-between gap-3">
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-[12px] font-bold text-indigo-800 dark:text-indigo-300">
              {t.builder.reviewerModelLabel}:
            </span>
            <select
              value={
                effectiveNetModules.reviewer_llm?.model_asset_id || models[0]?.id || ''
              }
              onChange={(e) => {
                const mid = e.target.value;
                onUpdateModules({
                  reviewer_llm: {
                    model_asset_id: mid,
                    model: mid,
                    reasoning_effort:
                      effectiveNetModules.reviewer_disable_thinking === false ? '' : 'none',
                  },
                });
              }}
              className="px-2.5 py-1 rounded-md border border-indigo-300 dark:border-indigo-700 bg-white dark:bg-slate-900 font-mono text-[12px] cursor-pointer"
            >
              {models.map((m) => (
                <option key={m.id} value={m.id}>
                  {m.name} ({m.id})
                </option>
              ))}
            </select>
          </div>

          <label className="inline-flex items-center gap-2 text-[12px] font-medium text-[var(--pb-text-secondary)] cursor-pointer select-none">
            <input
              type="checkbox"
              checked={effectiveNetModules.reviewer_disable_thinking !== false}
              onChange={(e) =>
                onUpdateModules({ reviewer_disable_thinking: e.target.checked })
              }
              className="rounded border-indigo-400 text-indigo-600 focus:ring-indigo-500"
            />
            <span>{t.builder.reviewerDisableThinking}</span>
          </label>
        </div>
      )}
    </div>
  );
};
