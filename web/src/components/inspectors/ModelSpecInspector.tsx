import React from 'react';
import { CheckCircle2, Lock, XCircle } from 'lucide-react';
import type { AssetEnvelope, ModelProbeResponse } from '../../types/prism';
import {
  asNumber,
  asRecord,
  asString,
  asStringArray,
  formatNativeCost,
  getModelPricing,
  getModelRoleMap,
} from '../../utils/apiClient';
import { useI18n } from '../../i18n';

export interface ModelSpecInspectorProps {
  asset: AssetEnvelope;
  probeResult?: ModelProbeResponse | null;
}

export const ModelSpecInspector: React.FC<ModelSpecInspectorProps> = ({ asset, probeResult }) => {
  const { t } = useI18n();
  const spec = asRecord(asset.spec);
  const caps = asRecord(spec.capabilities);
  const pricing = getModelPricing(asset);
  const stripped = asStringArray(spec.strip_server_tools);
  const roleMap = getModelRoleMap(asset);
  const protocol = asString(spec.protocol) || asString(spec.upstream_protocol) || '—';
  const maxConc = asNumber(spec.max_concurrency, 0);
  const maxOutTokens = asNumber(spec.max_output_tokens, 0);
  const supportedProtocols = asStringArray(caps.supported_protocols);

  return (
    <div className="space-y-4">
      {/* Inline Connectivity Probe Result */}
      {probeResult && (
        <div
          className={`rounded-lg border p-3.5 space-y-2 ${
            probeResult.ok
              ? 'border-emerald-200 dark:border-emerald-800 bg-emerald-50/50 dark:bg-emerald-950/30'
              : 'border-amber-300 dark:border-amber-800 bg-amber-50/50 dark:bg-amber-950/30'
          }`}
        >
          <div className="flex items-center justify-between gap-2 text-[12.5px] font-bold">
            <span
              className={
                probeResult.ok
                  ? 'text-emerald-800 dark:text-emerald-300'
                  : 'text-amber-900 dark:text-amber-200'
              }
            >
              {probeResult.ok
                ? t.modelEditor.probePassSummary
                : probeResult.error || t.modelEditor.probeFailSummary}
            </span>
            {probeResult.recommended_protocol && (
              <span className="font-mono text-[11px] px-2 py-0.5 rounded bg-emerald-600 text-white">
                {t.modelEditor.recommendedBadge}: {probeResult.recommended_protocol}
              </span>
            )}
          </div>
          {probeResult.results.length > 0 && (
            <div className="flex flex-wrap gap-2 font-mono text-[11.5px]">
              {probeResult.results.map((r) => (
                <span
                  key={r.protocol}
                  className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded border ${
                    r.supported
                      ? 'bg-white dark:bg-slate-900 border-emerald-300 dark:border-emerald-700 text-emerald-700 dark:text-emerald-300'
                      : 'bg-white/60 dark:bg-slate-900/60 border-[var(--pb-border)] text-[var(--pb-text-muted)]'
                  }`}
                >
                  {r.supported ? (
                    <CheckCircle2 className="w-3.5 h-3.5 text-emerald-600" />
                  ) : (
                    <XCircle className="w-3.5 h-3.5 text-slate-400" />
                  )}
                  <span>{r.protocol}</span>
                  {r.supported && (
                    <span className="font-semibold">
                      {r.ttft_ms ?? r.latency_ms ?? 0}ms
                    </span>
                  )}
                </span>
              ))}
            </div>
          )}
        </div>
      )}

      <div className="grid grid-cols-2 sm:grid-cols-3 gap-3">
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">{t.catalog.modelFields.provider}</div>
          <div className="font-mono text-[12.5px] font-bold mt-1">
            {asString(spec.provider, roleMap ? 'multi-role' : '—')}
          </div>
        </div>
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">{t.catalog.modelFields.protocol}</div>
          <div className="font-mono text-[12.5px] font-bold mt-1">{protocol}</div>
        </div>
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">{t.catalog.modelFields.upstream}</div>
          <div className="font-mono text-[12px] font-bold mt-1 break-all">
            {asString(spec.upstream_model, '—')}
          </div>
        </div>
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">
            {t.catalog.modelFields.maxConcurrency}
          </div>
          <div className="text-[12px] font-bold mt-1 text-indigo-700 dark:text-indigo-300">
            {maxConc > 0
              ? `${t.catalog.modelFields.concurrencyQueuedPrefix} ${maxConc} ${t.catalog.modelFields.concurrencyQueuedSuffix}`
              : t.catalog.modelFields.concurrencyUnlimited}
          </div>
        </div>
        <div className="surface-panel rounded-lg p-3.5 sm:col-span-2">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">
            {t.catalog.modelFields.maxOutputTokens}
          </div>
          <div className="font-mono text-[12px] font-bold mt-1 text-[var(--pb-text)]">
            {maxOutTokens > 0
              ? `${maxOutTokens.toLocaleString()} tokens`
              : t.catalog.modelFields.maxOutputUnlimited}
          </div>
        </div>
      </div>

      {supportedProtocols.length > 0 && (
        <div className="surface-panel rounded-lg p-3.5 flex flex-wrap items-center gap-2">
          <span className="text-[12px] font-semibold text-[var(--pb-text-muted)]">
            {t.catalog.modelFields.supportedProtocols}:
          </span>
          {supportedProtocols.map((p) => (
            <span
              key={p}
              className={`font-mono text-[11.5px] px-2 py-0.5 rounded border ${
                p === protocol
                  ? 'bg-indigo-50 dark:bg-indigo-950/60 border-indigo-300 dark:border-indigo-700 text-indigo-700 dark:text-indigo-300 font-semibold'
                  : 'bg-[var(--pb-surface)] border-[var(--pb-border)] text-[var(--pb-text-secondary)]'
              }`}
            >
              {p}
            </span>
          ))}
        </div>
      )}

      {/* Native Currency Pricing Breakdown */}
      {pricing && (
        <div className="surface-panel rounded-lg p-4 space-y-2.5">
          <div className="flex items-center justify-between gap-2">
            <span className="text-[12.5px] font-semibold text-[var(--pb-text-secondary)]">
              {t.catalog.modelFields.pricing}
            </span>
            <span className="font-mono text-[11px] px-2 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[var(--pb-text-muted)]">
              {pricing.currency} / {(pricing.per_tokens / 1_000_000).toFixed(0)}M tokens
            </span>
          </div>
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-2.5 font-mono text-[12px] tabular-nums">
            <div className="rounded-md bg-[var(--pb-surface)] border border-[var(--pb-border)] p-2.5">
              <div className="text-[11px] text-[var(--pb-text-muted)]">
                {t.catalog.modelFields.pricingInput}
              </div>
              <div className="font-bold mt-0.5">
                {formatNativeCost(pricing.input, pricing.currency, 3)}
              </div>
            </div>
            <div className="rounded-md bg-[var(--pb-surface)] border border-[var(--pb-border)] p-2.5">
              <div className="text-[11px] text-[var(--pb-text-muted)]">
                {t.catalog.modelFields.pricingOutput}
              </div>
              <div className="font-bold mt-0.5">
                {formatNativeCost(pricing.output, pricing.currency, 3)}
              </div>
            </div>
            <div className="rounded-md bg-[var(--pb-surface)] border border-[var(--pb-border)] p-2.5">
              <div className="text-[11px] text-[var(--pb-text-muted)]">
                {t.catalog.modelFields.pricingCacheRead}
              </div>
              <div className="font-bold text-emerald-700 dark:text-emerald-400 mt-0.5">
                {pricing.cache_read !== undefined
                  ? formatNativeCost(pricing.cache_read, pricing.currency, 3)
                  : '—'}
              </div>
            </div>
            <div className="rounded-md bg-[var(--pb-surface)] border border-[var(--pb-border)] p-2.5">
              <div className="text-[11px] text-[var(--pb-text-muted)]">
                {t.catalog.modelFields.pricingCacheWrite}
              </div>
              <div className="font-bold mt-0.5">
                {pricing.cache_write !== undefined
                  ? formatNativeCost(pricing.cache_write, pricing.currency, 3)
                  : '—'}
              </div>
            </div>
          </div>
        </div>
      )}

      {asString(spec.base_url) && (
        <div className="surface-panel rounded-lg p-3.5 font-mono text-[12px]">
          <span className="text-[var(--pb-text-muted)]">{t.catalog.modelFields.baseUrl}: </span>
          <span className="break-all">{asString(spec.base_url)}</span>
        </div>
      )}

      {roleMap && (
        <div className="surface-panel rounded-lg p-4 space-y-2">
          <div className="text-[12.5px] font-semibold text-indigo-700 dark:text-indigo-300">
            {t.catalog.modelFields.roleMap}
          </div>
          <div className="space-y-1.5">
            {Object.entries(roleMap).map(([slot, mid]) => (
              <div
                key={slot}
                className="flex items-center justify-between gap-2 font-mono text-[12px] px-3 py-1.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)]"
              >
                <span className="font-semibold text-indigo-700 dark:text-indigo-300">{slot}</span>
                <span>→ {mid}</span>
              </div>
            ))}
          </div>
        </div>
      )}

      <div className="surface-panel rounded-lg p-4">
        <div className="text-[12.5px] font-semibold text-[var(--pb-text-secondary)] mb-2">
          {t.catalog.modelFields.strippedTools}
        </div>
        <div className="flex flex-wrap gap-2">
          {stripped.length > 0 ? (
            stripped.map((tool) => (
              <span
                key={tool}
                className="inline-flex items-center gap-1.5 font-mono text-[12px] px-2.5 py-1 rounded bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border border-indigo-200 dark:border-indigo-800"
              >
                <Lock className="w-3 h-3" />
                strip:{tool}
              </span>
            ))
          ) : (
            <span className="text-[12.5px] text-[var(--pb-text-muted)]">
              {t.catalog.modelFields.none}
            </span>
          )}
        </div>
      </div>
    </div>
  );
};
