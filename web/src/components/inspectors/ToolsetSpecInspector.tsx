import React from 'react';
import { Cpu } from 'lucide-react';
import type { AssetEnvelope } from '../../types/prism';
import { asBool, asRecord, asString, asStringArray } from '../../utils/apiClient';
import { useI18n } from '../../i18n';

export const ToolsetSpecInspector: React.FC<{ asset: AssetEnvelope }> = ({ asset }) => {
  const { t } = useI18n();
  const spec = asRecord(asset.spec);
  const shared = asStringArray(spec.shared_stateless_tools);
  const rawExcl = Array.isArray(spec.exclusive_pods) ? spec.exclusive_pods : [];

  return (
    <div className="space-y-4">
      <div className="rounded-lg border border-violet-200 dark:border-violet-800 bg-violet-50/50 dark:bg-violet-950/30 p-3.5 flex items-center justify-between gap-2">
        <div className="flex items-center gap-2.5">
          <Cpu className="w-4 h-4 text-violet-600 dark:text-violet-400" />
          <span className="text-[13px] font-semibold">{t.catalog.toolsetFields.exposureMode}</span>
        </div>
        <span className="font-mono text-[12px] font-bold px-2.5 py-0.5 rounded bg-white dark:bg-slate-900 text-violet-700 dark:text-violet-300 border border-violet-200 dark:border-violet-800 uppercase">
          {asString(spec.exposure_mode, 'cli')}
        </span>
      </div>

      {shared.length > 0 && (
        <div className="surface-panel rounded-lg p-4 space-y-2.5">
          <div className="text-[12.5px] font-bold text-emerald-700 dark:text-emerald-400">
            {t.catalog.toolsetFields.sharedTools}
          </div>
          <div className="flex flex-wrap gap-2">
            {shared.map((tool) => (
              <code
                key={tool}
                className="font-mono text-[12px] px-2.5 py-1 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)]"
              >
                {tool}
              </code>
            ))}
          </div>
        </div>
      )}

      {rawExcl.length > 0 && (
        <div className="surface-panel rounded-lg p-4 space-y-2.5">
          <div className="text-[12.5px] font-bold text-violet-700 dark:text-violet-400">
            {t.catalog.toolsetFields.exclusivePods}
          </div>
          <div className="space-y-2">
            {rawExcl.map((raw, idx) => {
              const pod = asRecord(raw);
              const podTools = asStringArray(pod.tools);
              return (
                <div
                  key={idx}
                  className="rounded-lg bg-[var(--pb-surface)] border border-[var(--pb-border)] p-3 flex flex-wrap items-center justify-between gap-2"
                >
                  <div className="space-y-1">
                    <div className="font-mono text-[12.5px] font-bold">
                      {asString(pod.name, `pod-${idx + 1}`)}
                    </div>
                    <div className="flex flex-wrap gap-1.5">
                      {podTools.map((pt) => (
                        <code
                          key={pt}
                          className="font-mono text-[11.5px] px-2 py-0.5 rounded bg-slate-100 dark:bg-slate-800"
                        >
                          {pt}
                        </code>
                      ))}
                    </div>
                  </div>
                  {asBool(pod.attach_netdock) && (
                    <span className="font-mono text-[11px] px-2 py-0.5 rounded bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border border-rose-200 dark:border-rose-800">
                      {t.catalog.toolsetFields.attachNetdock}
                    </span>
                  )}
                </div>
              );
            })}
          </div>
        </div>
      )}
    </div>
  );
};
