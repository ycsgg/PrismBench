import React from 'react';
import type { AssetEnvelope } from '../../types/prism';
import { asRecord, asString, asStringArray } from '../../utils/apiClient';
import { useI18n } from '../../i18n';

export const MCPSpecInspector: React.FC<{ asset: AssetEnvelope }> = ({ asset }) => {
  const { t } = useI18n();
  const spec = asRecord(asset.spec);
  const transport = asString(spec.transport, 'stdio');
  const command = asString(spec.command);
  const args = asStringArray(spec.args);
  const url = asString(spec.url);
  const toolPrefix = asString(spec.tool_prefix);
  const envKeys = Object.keys(asRecord(spec.env));

  return (
    <div className="space-y-4">
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">
            {t.catalog.mcpFields.transport}
          </div>
          <div className="font-mono text-[12.5px] font-bold text-teal-700 dark:text-teal-300 mt-1">
            {transport}
          </div>
        </div>
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">
            {t.catalog.mcpFields.toolPrefix}
          </div>
          <div className="font-mono text-[12.5px] font-bold mt-1">
            {toolPrefix || t.catalog.mcpFields.none}
          </div>
        </div>
      </div>

      {command && (
        <div className="surface-panel rounded-lg p-3.5 space-y-1.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">
            {t.catalog.mcpFields.command}
          </div>
          <pre className="rounded bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] px-3 py-2 font-mono text-[12px] overflow-x-auto">
            {command}
            {args.length > 0 ? ` ${args.join(' ')}` : ''}
          </pre>
        </div>
      )}

      {url && (
        <div className="surface-panel rounded-lg p-3.5 font-mono text-[12px]">
          <span className="text-[var(--pb-text-muted)]">{t.catalog.mcpFields.url}: </span>
          <span className="break-all font-semibold">{url}</span>
        </div>
      )}

      <div className="surface-panel rounded-lg p-3.5 space-y-2">
        <div className="text-[12px] font-semibold text-[var(--pb-text-secondary)]">
          {t.catalog.mcpFields.envKeys} ({envKeys.length})
        </div>
        {envKeys.length > 0 ? (
          <div className="flex flex-wrap gap-1.5">
            {envKeys.map((k) => (
              <code
                key={k}
                className="font-mono text-[11.5px] px-2 py-0.5 rounded bg-teal-50 dark:bg-teal-950/60 text-teal-800 dark:text-teal-300 border border-teal-200 dark:border-teal-800"
              >
                {k}
              </code>
            ))}
          </div>
        ) : (
          <div className="text-[12px] text-[var(--pb-text-muted)]">
            {t.catalog.mcpFields.none}
          </div>
        )}
      </div>
    </div>
  );
};
