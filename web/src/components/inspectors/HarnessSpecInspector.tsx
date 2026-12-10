import React from 'react';
import type { AssetEnvelope } from '../../types/prism';
import { asRecord, asString, getModelSlotsFromHarness } from '../../utils/apiClient';
import { useI18n } from '../../i18n';

export const HarnessSpecInspector: React.FC<{ asset: AssetEnvelope }> = ({ asset }) => {
  const { t } = useI18n();
  const spec = asRecord(asset.spec);
  const binding = asRecord(spec.model_binding);
  const projection = asRecord(spec.context_projection);
  const slots = getModelSlotsFromHarness(asset);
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

      {cmdStr && (
        <pre className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-3.5 font-mono text-[12px] overflow-x-auto">
          $ {cmdStr}
        </pre>
      )}
    </div>
  );
};
