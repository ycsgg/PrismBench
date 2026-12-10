import React from 'react';
import type { AssetEnvelope } from '../../types/prism';
import { asBool, asRecord, asString, asStringArray } from '../../utils/apiClient';
import { useI18n } from '../../i18n';

export const ContextSpecInspector: React.FC<{ asset: AssetEnvelope }> = ({ asset }) => {
  const { t } = useI18n();
  const spec = asRecord(asset.spec);
  const corpus = asStringArray(spec.preloaded_corpus);
  const skills = asStringArray(spec.skills);

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap gap-2 font-mono text-[12px]">
        <span className="px-2.5 py-1 rounded bg-emerald-50 dark:bg-emerald-950/50 text-emerald-800 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800">
          {t.catalog.contextFields.discovery}: {asString(spec.discovery, 'none')}
        </span>
        {asString(spec.mount_path) && (
          <span className="px-2.5 py-1 rounded bg-slate-100 dark:bg-slate-800">
            {t.catalog.contextFields.mountPath}: {asString(spec.mount_path)}
          </span>
        )}
        {asBool(spec.read_only) && (
          <span className="px-2.5 py-1 rounded bg-slate-100 dark:bg-slate-800">
            {t.catalog.contextFields.readOnly}
          </span>
        )}
      </div>

      {corpus.length === 0 && skills.length === 0 ? (
        <div className="rounded-lg border border-dashed border-[var(--pb-border-strong)] p-5 text-center text-[13px] text-[var(--pb-text-muted)]">
          {t.catalog.contextFields.emptyDir}
        </div>
      ) : (
        <div className="space-y-3">
          {corpus.length > 0 && (
            <div className="surface-panel rounded-lg p-4 space-y-2">
              <div className="text-[12.5px] font-semibold text-emerald-700 dark:text-emerald-400">
                {t.catalog.contextFields.corpus} ({corpus.length})
              </div>
              <div className="space-y-1.5">
                {corpus.map((c) => (
                  <div
                    key={c}
                    className="font-mono text-[12px] px-3 py-1.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)]"
                  >
                    {c}
                  </div>
                ))}
              </div>
            </div>
          )}

          {skills.length > 0 && (
            <div className="surface-panel rounded-lg p-4 space-y-2">
              <div className="text-[12.5px] font-semibold text-emerald-700 dark:text-emerald-400">
                {t.catalog.contextFields.skills} ({skills.length})
              </div>
              <div className="space-y-1.5">
                {skills.map((s) => (
                  <div
                    key={s}
                    className="font-mono text-[12px] px-3 py-1.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)]"
                  >
                    {s}
                  </div>
                ))}
              </div>
            </div>
          )}
        </div>
      )}
    </div>
  );
};
