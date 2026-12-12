import React from 'react';
import { Globe } from 'lucide-react';
import type { AssetEnvelope } from '../../types/prism';
import {
  asNumber,
  asRecord,
  asString,
  asStringArray,
  getNetProfileMode,
  getNetSwitches,
} from '../../utils/apiClient';
import { useI18n } from '../../i18n';

export const NetProfileInspector: React.FC<{ asset: AssetEnvelope }> = ({ asset }) => {
  const { t } = useI18n();
  const mode = getNetProfileMode(asset);
  const switches = getNetSwitches(asset);
  const spec = asRecord(asset.spec);
  const modules = asRecord(spec.modules);
  const domMod = asRecord(modules.domain_url_filter);
  const cutMod = asRecord(modules.time_cutoff);
  const guardMod = asRecord(modules.content_guard);

  const allowedDomains = asStringArray(domMod.allow_domains);
  const blockedDomains = [
    ...asStringArray(domMod.block_domains),
    ...asStringArray(domMod.block_url_patterns),
  ];

  const domSummary =
    allowedDomains.length > 0
      ? `${t.catalog.allowlistTag} (${allowedDomains.length})`
      : `${blockedDomains.length} rules`;

  const switchKeys: Array<{
    key: 'domain_url_filter' | 'time_cutoff' | 'content_guard';
    extra?: string;
  }> = [
    { key: 'domain_url_filter', extra: domSummary },
    {
      key: 'time_cutoff',
      extra: asString(cutMod.default_before || cutMod.before, 'inherit_from_task'),
    },
    {
      key: 'content_guard',
      extra: `silent HTTP ${asNumber(guardMod.silent_drop_status, 404)}`,
    },
  ];

  return (
    <div className="space-y-4">
      <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
        {(['offline', 'filtered_egress', 'full'] as const).map((m) => {
          const active = mode === m;
          const copy = t.catalog.netModes[m];
          return (
            <div
              key={m}
              className={`rounded-lg border p-3.5 text-center ${
                active
                  ? 'border-rose-500 bg-rose-50 dark:bg-rose-950/40 text-[var(--pb-text)]'
                  : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text-muted)] opacity-65'
              }`}
            >
              <Globe
                className={`w-4 h-4 mx-auto mb-1.5 ${
                  active ? 'text-rose-600 dark:text-rose-400' : ''
                }`}
              />
              <div className="font-mono text-[12.5px] font-bold">{copy.title}</div>
              <div className="text-[12px] mt-1">{copy.desc}</div>
            </div>
          );
        })}
      </div>

      <div className="space-y-2.5">
        <div className="text-[13px] font-bold text-[var(--pb-text)]">
          {t.catalog.netSwitchesTitle}
        </div>

        <div className="grid grid-cols-1 md:grid-cols-3 gap-3">
          {switchKeys.map(({ key, extra }) => {
            const on = switches[key];
            const copy = t.catalog.netSwitches[key];
            return (
              <div
                key={key}
                className={`rounded-lg border p-3.5 ${
                  on
                    ? 'border-rose-300 dark:border-rose-800 bg-rose-50/45 dark:bg-rose-950/25'
                    : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)]'
                }`}
              >
                <div className="flex items-center justify-between gap-3">
                  <span className="text-[13px] font-semibold text-[var(--pb-text)]">
                    {copy.label}
                  </span>
                  <span
                    className={`font-mono text-[11px] font-semibold px-2 py-0.5 rounded border shrink-0 ${
                      on
                        ? 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800'
                        : 'bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)] border-[var(--pb-border)]'
                    }`}
                  >
                    {on ? t.catalog.netSwitchOn : t.catalog.netSwitchOff}
                  </span>
                </div>
                <p className="text-[12.5px] text-[var(--pb-text-muted)] mt-1.5 leading-relaxed">
                  {copy.desc}
                </p>
                {extra && (
                  <div className="mt-2 font-mono text-[11.5px] text-rose-700 dark:text-rose-300">
                    {extra}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      </div>

      {allowedDomains.length > 0 && (
        <div className="rounded-lg border border-emerald-200 dark:border-emerald-900/70 bg-emerald-50/40 dark:bg-emerald-950/20 p-3.5">
          <div className="text-[12px] font-semibold text-emerald-700 dark:text-emerald-300 mb-2">
            {t.catalog.allowedDomains} ({allowedDomains.length})
          </div>
          <div className="flex flex-wrap gap-2">
            {allowedDomains.map((d) => (
              <code
                key={d}
                className="font-mono text-[12px] px-2.5 py-0.5 rounded bg-emerald-100/80 dark:bg-emerald-950/60 text-emerald-800 dark:text-emerald-200 border border-emerald-200 dark:border-emerald-800"
              >
                {d}
              </code>
            ))}
          </div>
        </div>
      )}

      {blockedDomains.length > 0 && (
        <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3.5">
          <div className="text-[12px] font-semibold text-[var(--pb-text-muted)] mb-2">
            {t.catalog.blockedPatterns}
          </div>
          <div className="flex flex-wrap gap-2">
            {blockedDomains.map((d) => (
              <code
                key={d}
                className="font-mono text-[12px] px-2.5 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)] border border-[var(--pb-border)]"
              >
                {d}
              </code>
            ))}
          </div>
        </div>
      )}
    </div>
  );
};
