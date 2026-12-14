import React, { useState } from 'react';
import { AlertTriangle, Check, Copy, FileCode, Lock, RefreshCw } from 'lucide-react';
import type { ManifestLock } from '../../types/prism';
import { localizeWarning, useI18n } from '../../i18n';

export interface YamlLockPreviewProps {
  yamlText: string;
  lock: ManifestLock;
  compiling?: boolean;
  compileSource?: 'server' | 'fallback';
  compileError?: string | null;
}

export const YamlLockPreview: React.FC<YamlLockPreviewProps> = ({
  yamlText,
  lock,
  compiling = false,
  compileSource = 'fallback',
  compileError = null,
}) => {
  const { t, locale } = useI18n();
  const [outputTab, setOutputTab] = useState<'yaml' | 'lock'>('yaml');
  const [copied, setCopied] = useState(false);

  const handleCopy = () => {
    const text = outputTab === 'yaml' ? yamlText : JSON.stringify(lock, null, 2);
    navigator.clipboard?.writeText(text);
    setCopied(true);
    setTimeout(() => setCopied(false), 1400);
  };

  return (
    <div className="space-y-4">
      {lock.warnings.length > 0 && (
        <div className="rounded-xl border border-amber-300 dark:border-amber-700 bg-amber-50 dark:bg-amber-950/40 p-3.5 space-y-1.5">
          {lock.warnings.map((w, idx) => (
            <div
              key={idx}
              className="flex items-start gap-2 text-[13px] text-amber-900 dark:text-amber-200"
            >
              <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5 text-amber-600" />
              <span>{localizeWarning(w, locale)}</span>
            </div>
          ))}
        </div>
      )}

      {/* Live Synced YAML / manifest.lock.json Viewer */}
      <div className="surface-card rounded-xl overflow-hidden">
        <div className="px-4 py-2.5 border-b border-[var(--pb-border)] flex flex-wrap items-center justify-between gap-2 bg-[var(--pb-surface-2)]">
          <div className="flex items-center gap-2">
            <button
              onClick={() => setOutputTab('yaml')}
              className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md font-mono text-[12px] font-semibold cursor-pointer ${
                outputTab === 'yaml'
                  ? 'bg-blue-600 text-white'
                  : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
              }`}
            >
              <FileCode className="w-3.5 h-3.5" />
              experiment.yaml
            </button>
            <button
              onClick={() => setOutputTab('lock')}
              className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md font-mono text-[12px] font-semibold cursor-pointer ${
                outputTab === 'lock'
                  ? 'bg-blue-600 text-white'
                  : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
              }`}
            >
              <Lock className="w-3.5 h-3.5" />
              manifest.lock.json
            </button>
          </div>

          <div className="flex items-center gap-2.5">
            {compiling ? (
              <span className="inline-flex items-center gap-1 font-mono text-[11px] text-blue-600 dark:text-blue-400">
                <RefreshCw className="w-3 h-3 animate-spin" />
              </span>
            ) : (
              <span
                title={compileError || undefined}
                className={`hidden sm:inline-flex items-center font-mono text-[10.5px] px-1.5 py-0.5 rounded border ${
                  compileSource === 'server'
                    ? 'border-emerald-200 dark:border-emerald-800 bg-emerald-50 dark:bg-emerald-950/50 text-emerald-700 dark:text-emerald-300'
                    : 'border-[var(--pb-border)] bg-[var(--pb-surface)] text-[var(--pb-text-muted)]'
                }`}
              >
                {compileSource === 'server'
                  ? t.builder.compileBadgeServer
                  : t.builder.compileBadgePreview}
              </span>
            )}
            {outputTab === 'lock' && (
              <span className="hidden sm:inline font-mono text-[11.5px] text-[var(--pb-text-muted)]">
                {lock.lock_sha256.slice(0, 18)}…
              </span>
            )}
            <button
              onClick={handleCopy}
              className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[12px] font-medium cursor-pointer hover:border-blue-500"
            >
              {copied ? (
                <Check className="w-3.5 h-3.5 text-emerald-600" />
              ) : (
                <Copy className="w-3.5 h-3.5" />
              )}
              {copied ? t.builder.copiedBtn : t.builder.copyBtn}
            </button>
          </div>
        </div>

        <pre className="p-4 bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] font-mono text-[12px] leading-relaxed overflow-auto max-h-72">
          {outputTab === 'yaml'
            ? yamlText
            : JSON.stringify(
                {
                  lock_version: lock.lock_version,
                  lock_sha256: lock.lock_sha256,
                  experiment_name: lock.experiment_name,
                  cartesian_total: lock.cartesian_total,
                  excluded_count: lock.excluded_count,
                  trial_count: lock.trial_count,
                  estimated_max_cost: lock.estimated_max_cost,
                  currency: lock.currency,
                  resolved_asset_digests: lock.resolved_asset_digests,
                  trials_preview: lock.trials.slice(0, 4),
                },
                null,
                2
              )}
        </pre>
      </div>
    </div>
  );
};
