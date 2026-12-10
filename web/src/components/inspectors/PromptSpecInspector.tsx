import React from 'react';
import type { AssetEnvelope } from '../../types/prism';
import { asBool, asRecord, asString } from '../../utils/apiClient';
import { useI18n } from '../../i18n';

export const PromptSpecInspector: React.FC<{ asset: AssetEnvelope }> = ({ asset }) => {
  const { t } = useI18n();
  const spec = asRecord(asset.spec);
  const filter = asRecord(spec.target_filter);
  const content = asString(spec.text) || asString(spec.content);
  const search = asString(spec.search);
  const replace = asString(spec.replace);
  const skipAux =
    asBool(spec.skip_auxiliary) ||
    asBool(spec.exclude_auxiliary) ||
    asBool(filter.exclude_auxiliary);

  return (
    <div className="space-y-3.5">
      <div className="flex flex-wrap gap-2">
        <span className="font-mono text-[12px] px-2.5 py-1 rounded bg-amber-50 dark:bg-amber-950/50 text-amber-800 dark:text-amber-300 border border-amber-200 dark:border-amber-800">
          {t.catalog.promptFields.strategy}: {asString(spec.strategy, 'none')}
        </span>
        {asString(spec.layer) && (
          <span className="font-mono text-[12px] px-2.5 py-1 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)]">
            {t.catalog.promptFields.layer}: {asString(spec.layer)}
          </span>
        )}
        {skipAux && (
          <span className="font-mono text-[12px] px-2.5 py-1 rounded bg-emerald-50 dark:bg-emerald-950/50 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800">
            {t.catalog.promptFields.excludeAux}
          </span>
        )}
        {asBool(filter.require_tools) && (
          <span className="font-mono text-[12px] px-2.5 py-1 rounded bg-blue-50 dark:bg-blue-950/50 text-blue-700 dark:text-blue-300 border border-blue-200 dark:border-blue-800">
            {t.catalog.promptFields.requireTools}
          </span>
        )}
      </div>

      {asString(spec.strategy) === 'patch' && (search || replace) ? (
        <div className="space-y-2.5">
          <pre className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-3.5 font-mono text-[12px] leading-relaxed whitespace-pre-wrap">
            {`--- search\n${search}\n+++ replace\n${replace}`}
          </pre>
        </div>
      ) : content ? (
        <pre className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-4 font-mono text-[12.5px] leading-relaxed whitespace-pre-wrap">
          {content}
        </pre>
      ) : (
        <div className="rounded-lg border border-dashed border-[var(--pb-border-strong)] p-5 text-center text-[13px] text-[var(--pb-text-muted)]">
          {t.catalog.promptFields.noContent}
        </div>
      )}
    </div>
  );
};
