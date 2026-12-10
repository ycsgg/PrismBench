import React from 'react';
import type { AssetEnvelope } from '../../types/prism';
import {
  asRecord,
  asString,
  getHarnessBuiltInPresets,
  getHarnessParamSpecs,
  getModelSlotsFromHarness,
} from '../../utils/apiClient';
import { useI18n } from '../../i18n';

export const HarnessSpecInspector: React.FC<{ asset: AssetEnvelope }> = ({ asset }) => {
  const { t } = useI18n();
  const spec = asRecord(asset.spec);
  const binding = asRecord(spec.model_binding);
  const projection = asRecord(spec.context_projection);
  const slots = getModelSlotsFromHarness(asset);
  const paramSpecs = getHarnessParamSpecs(asset);
  const paramEntries = Object.entries(paramSpecs);
  const builtInPresets = getHarnessBuiltInPresets(asset);
  const rawCmd = spec.invoke_cmd;
  const cmdStr = Array.isArray(rawCmd) ? rawCmd.map(String).join(' ') : asString(rawCmd);

  return (
    <div className="space-y-4">
      <div className="surface-panel rounded-lg p-4 space-y-2.5 text-[13px]">
        <div className="flex flex-wrap justify-between gap-2">
          <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.image}</span>
          <span className="font-mono text-[12px] break-all">{asString(spec.image, '—')}</span>
        </div>
        {asString(spec.work_dir) && (
          <div className="flex flex-wrap justify-between gap-2">
            <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.workDir}</span>
            <span className="font-mono text-[12px]">{asString(spec.work_dir)}</span>
          </div>
        )}
        <div className="flex flex-wrap justify-between gap-2">
          <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.protocol}</span>
          <span className="font-mono text-[12px] text-cyan-700 dark:text-cyan-300 font-semibold">
            {asString(binding.protocol, '—')}
          </span>
        </div>
        <div className="flex flex-wrap justify-between gap-2">
          <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.binding}</span>
          <span className="font-mono text-[12px]">
            {asString(binding.base_url_env, '—')} / {asString(binding.api_key_env, '—')}
          </span>
        </div>
        {asString(projection.instruction_file) && (
          <div className="flex flex-wrap justify-between gap-2">
            <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.projection}</span>
            <span className="font-mono text-[12px]">{asString(projection.instruction_file)}</span>
          </div>
        )}
      </div>

      {/* Model Role Slots */}
      <div className="surface-panel rounded-lg p-4 space-y-2.5">
        <div className="text-[12.5px] font-semibold text-[var(--pb-text-secondary)]">
          {t.catalog.harnessFields.modelSlots}
        </div>
        <div className="space-y-2">
          {slots.map((s) => (
            <div
              key={s.slot}
              className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 rounded-md bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[12.5px]"
            >
              <div className="flex items-center gap-2">
                <span className="font-semibold text-cyan-800 dark:text-cyan-300">{s.label}</span>
                <code className="font-mono text-[11px] px-1.5 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)]">
                  {s.slot}
                </code>
                <span className="text-[11.5px] text-[var(--pb-text-muted)]">
                  {s.required
                    ? t.catalog.harnessFields.requiredRole
                    : t.catalog.harnessFields.optionalRole}
                </span>
              </div>
              <code className="font-mono text-[11.5px] text-indigo-700 dark:text-indigo-300">
                {s.env_var || '—'}
              </code>
            </div>
          ))}
        </div>
      </div>

      {paramEntries.length > 0 && (
        <div className="surface-panel rounded-lg p-4 space-y-2.5">
          <div className="text-[12.5px] font-semibold text-[var(--pb-text-secondary)]">
            {t.catalog.harnessFields.params}
          </div>
          <div className="space-y-1.5">
            {paramEntries.map(([key, pSpec]) => (
              <div
                key={key}
                className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 rounded-md bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[12px]"
              >
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="font-semibold text-[var(--pb-text)]">
                    {pSpec.label || key}
                  </span>
                  <code className="font-mono text-[11px] px-1.5 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)]">
                    {key}
                  </code>
                  <span className="font-mono text-[10px] uppercase px-1.5 py-0.5 rounded bg-cyan-50 dark:bg-cyan-950/60 text-cyan-800 dark:text-cyan-300 border border-cyan-200 dark:border-cyan-800">
                    {pSpec.type}
                  </span>
                </div>
                <span className="font-mono text-[11px] text-[var(--pb-text-muted)]">
                  {pSpec.default !== undefined ? `default=${String(pSpec.default)}` : '—'}
                </span>
              </div>
            ))}
          </div>
        </div>
      )}

      {builtInPresets.length > 0 && (
        <div className="surface-panel rounded-lg p-4 space-y-2">
          <div className="text-[12.5px] font-semibold text-[var(--pb-text-secondary)]">
            {t.catalog.harnessFields.presets}
          </div>
          <div className="flex flex-wrap gap-1.5">
            {builtInPresets.map((preset) => (
              <span
                key={preset.id}
                title={preset.description || preset.name}
                className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[12px] font-medium"
              >
                <span>{preset.name}</span>
                <code className="font-mono text-[10.5px] text-[var(--pb-text-muted)]">
                  {preset.id}
                </code>
              </span>
            ))}
          </div>
        </div>
      )}

      {cmdStr && (
        <pre className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-3.5 font-mono text-[12px] overflow-x-auto">
          $ {cmdStr}
        </pre>
      )}
    </div>
  );
};
