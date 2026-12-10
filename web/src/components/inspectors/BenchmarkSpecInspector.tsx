import React from 'react';
import { CheckCircle2, FileCode2, HardDrive } from 'lucide-react';
import type { AssetEnvelope } from '../../types/prism';
import { asBool, asRecord, asString, asStringArray } from '../../utils/apiClient';
import { useI18n } from '../../i18n';

export type BenchmarkDocTab = 'instruction' | 'task_toml' | 'prism_toml';

export interface BenchmarkSpecInspectorProps {
  asset: AssetEnvelope;
  activeTab: BenchmarkDocTab;
  onChangeTab: (tab: BenchmarkDocTab) => void;
}

export const BenchmarkSpecInspector: React.FC<BenchmarkSpecInspectorProps> = ({
  asset,
  activeTab,
  onChangeTab,
}) => {
  const { t } = useI18n();
  const spec = asRecord(asset.spec);
  const instruction = asString(spec.instruction, '');
  const taskToml = asString(spec.task_toml, '');
  const prismToml = asString(spec.prism_toml, '');
  const files = asStringArray(spec.files);

  const tabContent =
    activeTab === 'instruction'
      ? instruction || JSON.stringify(spec, null, 2)
      : activeTab === 'task_toml'
        ? taskToml || '—'
        : prismToml || '—';

  return (
    <div className="space-y-4">
      <div className="rounded-lg border border-sky-200 dark:border-sky-800 bg-sky-50/50 dark:bg-sky-950/30 p-4 flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2">
          <HardDrive className="w-4 h-4 text-sky-600 dark:text-sky-400" />
          <span className="font-mono text-[12.5px] font-bold">
            {t.catalog.benchmarkFields.format}: {asString(spec.format, 'harbor')}
          </span>
        </div>
        <div className="flex flex-wrap gap-2 text-[12px]">
          {asBool(spec.has_environment) && (
            <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-white dark:bg-slate-900 border border-sky-200 dark:border-sky-800 text-sky-800 dark:text-sky-300">
              <CheckCircle2 className="w-3.5 h-3.5 text-emerald-600" />
              {t.catalog.benchmarkFields.hasEnv}
            </span>
          )}
          {asBool(spec.has_tests) && (
            <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-white dark:bg-slate-900 border border-sky-200 dark:border-sky-800 text-sky-800 dark:text-sky-300">
              <CheckCircle2 className="w-3.5 h-3.5 text-emerald-600" />
              {t.catalog.benchmarkFields.hasTests}
            </span>
          )}
          {asBool(spec.has_oracle_solution) && (
            <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-white dark:bg-slate-900 border border-sky-200 dark:border-sky-800 text-sky-800 dark:text-sky-300">
              <CheckCircle2 className="w-3.5 h-3.5 text-emerald-600" />
              {t.catalog.benchmarkFields.hasOracle}
            </span>
          )}
        </div>
      </div>

      <div>
        <div className="flex flex-wrap items-center gap-2 mb-2.5">
          {[
            { id: 'instruction' as const, label: 'instruction.md' },
            { id: 'task_toml' as const, label: 'task.toml' },
            { id: 'prism_toml' as const, label: 'prism.toml' },
          ].map((tab) => (
            <button
              key={tab.id}
              onClick={() => onChangeTab(tab.id)}
              className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md font-mono text-[12px] border transition cursor-pointer ${
                activeTab === tab.id
                  ? 'border-sky-600 bg-sky-600 text-white font-semibold'
                  : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-sky-400'
              }`}
            >
              <FileCode2 className="w-3.5 h-3.5" />
              {tab.label}
            </button>
          ))}
        </div>
        <pre className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-4 font-mono text-[12.5px] leading-relaxed overflow-x-auto whitespace-pre-wrap border border-slate-800 max-h-96">
          {tabContent}
        </pre>
      </div>

      {files.length > 0 && (
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[12px] font-semibold text-[var(--pb-text-muted)] mb-2">
            {t.catalog.benchmarkFields.files} ({files.length})
          </div>
          <div className="flex flex-wrap gap-1.5">
            {files.map((f) => (
              <code
                key={f}
                className="font-mono text-[11.5px] px-2 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)]"
              >
                {f}
              </code>
            ))}
          </div>
        </div>
      )}
    </div>
  );
};
