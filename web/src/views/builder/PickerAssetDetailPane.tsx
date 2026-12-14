import React from 'react';
import type { AssetEnvelope, DockKind } from '../../types/prism';
import { DOCK_META } from '../../data/dockMeta';
import {
  asBool,
  asRecord,
  asString,
  asStringArray,
  formatNativeCost,
  getModelPricing,
  getModelSlotsFromHarness,
  getNetProfileMode,
} from '../../utils/apiClient';
import type { SelectionState } from '../../components/ContainerBlock';
import { useI18n } from '../../i18n';

export interface PickerAssetDetailPaneProps {
  asset: AssetEnvelope | null;
  dock: DockKind;
  selectionState: SelectionState;
  isMountAblate: boolean;
  onToggleSelect: () => void;
  onToggleAblate: () => void;
}

export const PickerAssetDetailPane: React.FC<PickerAssetDetailPaneProps> = ({
  asset,
  dock,
  selectionState,
  isMountAblate,
  onToggleSelect,
  onToggleAblate,
}) => {
  const { t } = useI18n();
  const meta = DOCK_META[dock];

  if (!asset) {
    return (
      <div className="py-12 text-center text-[12.5px] text-[var(--pb-text-muted)]">
        {t.builder.detailEmpty}
      </div>
    );
  }

  const spec = asRecord(asset.spec);
  const pricing = dock === 'model' ? getModelPricing(asset) : null;
  const slots = dock === 'harness' ? getModelSlotsFromHarness(asset) : [];
  const netMode = dock === 'net_profile' ? getNetProfileMode(asset) : null;
  const instruction = dock === 'benchmark' ? asString(spec.instruction) : '';
  const corpus = dock === 'context' ? asStringArray(spec.preloaded_corpus) : [];
  const skills = dock === 'context' ? asStringArray(spec.skills) : [];
  const sharedTools = dock === 'toolset' ? asStringArray(spec.shared_stateless_tools) : [];
  const exclusivePods =
    dock === 'toolset' && Array.isArray(spec.exclusive_pods) ? spec.exclusive_pods.length : 0;

  const isSelected = selectionState !== 'unselected';

  return (
    <div className="space-y-3">
      {/* Header */}
      <div className="space-y-1.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span
            className={`font-mono text-[10.5px] px-1.5 py-0.5 rounded font-semibold ${meta.badgeClass}`}
          >
            {meta.isoPrefix}
          </span>
          <span className="font-mono text-[11px] text-[var(--pb-text-muted)] break-all">
            {asset.id}
          </span>
        </div>
        <h4 className="text-[14px] font-bold text-[var(--pb-text)] leading-snug">{asset.name}</h4>
      </div>

      {/* Primary Action Bar */}
      <div className="flex flex-wrap items-center gap-2">
        <button
          type="button"
          onClick={onToggleSelect}
          style={!isSelected ? { backgroundColor: meta.hex } : undefined}
          className={`flex-1 inline-flex items-center justify-center gap-1.5 px-3 py-1.5 rounded-lg text-[12px] font-semibold transition cursor-pointer ${
            isSelected
              ? 'border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 text-rose-700 dark:text-rose-300 hover:bg-rose-100'
              : 'text-white hover:opacity-90'
          }`}
        >
          {isSelected ? t.builder.detailDeselect : t.builder.detailSelect}
        </button>

        {isMountAblate && isSelected && (
          <button
            type="button"
            onClick={onToggleAblate}
            className="px-2.5 py-1.5 rounded-lg text-[11.5px] font-semibold border bg-[var(--pb-surface)] hover:bg-slate-50 dark:hover:bg-slate-800 transition cursor-pointer"
            style={{ borderColor: meta.hex, color: meta.hex }}
          >
            {selectionState === 'ablated' ? t.builder.btnSetMounted : t.builder.btnSetAblate}
          </button>
        )}
      </div>

      {/* Description */}
      {asset.description && (
        <p className="text-[12px] text-[var(--pb-text-secondary)] leading-relaxed">
          {asset.description}
        </p>
      )}

      {/* Dock-Specific Summary */}
      <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface)] p-2.5 space-y-1.5 text-[11.5px]">
        {dock === 'model' && (
          <>
            <div className="flex justify-between gap-2">
              <span className="text-[var(--pb-text-muted)]">{t.catalog.modelFields.provider}</span>
              <span className="font-mono font-semibold">{asString(spec.provider, '—')}</span>
            </div>
            <div className="flex justify-between gap-2">
              <span className="text-[var(--pb-text-muted)]">{t.catalog.modelFields.protocol}</span>
              <span className="font-mono">{asString(spec.upstream_protocol, '—')}</span>
            </div>
            {pricing && (
              <div className="flex justify-between gap-2">
                <span className="text-[var(--pb-text-muted)]">{t.catalog.modelFields.pricing}</span>
                <span className="font-mono font-semibold tabular-nums">
                  {formatNativeCost(pricing.input, pricing.currency, 2)} /{' '}
                  {formatNativeCost(pricing.output, pricing.currency, 2)}
                </span>
              </div>
            )}
          </>
        )}

        {dock === 'harness' && (
          <>
            <div className="flex justify-between gap-2">
              <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.image}</span>
              <span className="font-mono truncate max-w-[170px]">{asString(spec.image, '—')}</span>
            </div>
            {slots.length > 0 && (
              <div className="flex justify-between gap-2">
                <span className="text-[var(--pb-text-muted)]">
                  {t.catalog.harnessFields.modelSlots}
                </span>
                <span className="font-mono">{slots.map((s) => s.slot).join(', ')}</span>
              </div>
            )}
          </>
        )}

        {dock === 'prompt' && (
          <>
            <div className="flex justify-between gap-2">
              <span className="text-[var(--pb-text-muted)]">{t.catalog.promptFields.strategy}</span>
              <span className="font-mono font-semibold">{asString(spec.strategy, 'none')}</span>
            </div>
            {asString(spec.layer) && (
              <div className="flex justify-between gap-2">
                <span className="text-[var(--pb-text-muted)]">{t.catalog.promptFields.layer}</span>
                <span className="font-mono">{asString(spec.layer)}</span>
              </div>
            )}
          </>
        )}

        {dock === 'context' && (
          <div className="flex flex-wrap gap-2 font-mono">
            <span>
              {t.catalog.contextFields.corpus}: {corpus.length}
            </span>
            <span>·</span>
            <span>
              {t.catalog.contextFields.skills}: {skills.length}
            </span>
          </div>
        )}

        {dock === 'toolset' && (
          <div className="flex flex-wrap gap-2 font-mono">
            <span>{asString(spec.exposure_mode, 'cli').toUpperCase()}</span>
            <span>·</span>
            <span>{sharedTools.length} shared</span>
            <span>·</span>
            <span>{exclusivePods} exclusive</span>
          </div>
        )}

        {dock === 'mcp' && (
          <div className="space-y-1 font-mono">
            <div className="flex justify-between gap-2">
              <span className="text-[var(--pb-text-muted)]">{t.catalog.mcpFields.transport}</span>
              <span className="font-semibold text-teal-700 dark:text-teal-300">
                {asString(spec.transport, 'stdio')}
              </span>
            </div>
            {asString(spec.command) && (
              <div className="text-[11px] text-[var(--pb-text-secondary)] truncate">
                $ {asString(spec.command)} {asStringArray(spec.args).join(' ')}
              </div>
            )}
            {asString(spec.url) && (
              <div className="text-[11px] text-[var(--pb-text-secondary)] break-all">
                {asString(spec.url)}
              </div>
            )}
            {asString(spec.tool_prefix) && (
              <div className="flex justify-between gap-2">
                <span className="text-[var(--pb-text-muted)]">
                  {t.catalog.mcpFields.toolPrefix}
                </span>
                <span>{asString(spec.tool_prefix)}</span>
              </div>
            )}
          </div>
        )}

        {dock === 'net_profile' && netMode && (
          <div className="flex justify-between gap-2">
            <span className="text-[var(--pb-text-muted)]">{t.builder.netModeLabel}</span>
            <span className="font-mono font-semibold">{netMode}</span>
          </div>
        )}

        {dock === 'benchmark' && (
          <>
            <div className="flex flex-wrap items-center gap-1.5 font-mono text-[11px]">
              {asBool(spec.has_environment) && (
                <span className="px-1.5 py-0.5 rounded bg-sky-50 dark:bg-sky-950/60 text-sky-700 dark:text-sky-300 border border-sky-200 dark:border-sky-800">
                  env
                </span>
              )}
              {asBool(spec.has_tests) && (
                <span className="px-1.5 py-0.5 rounded bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800">
                  tests/
                </span>
              )}
              {asBool(spec.has_oracle_solution) && (
                <span className="px-1.5 py-0.5 rounded bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border border-indigo-200 dark:border-indigo-800">
                  solve.sh
                </span>
              )}
            </div>
            {instruction && (
              <pre className="mt-1.5 p-2 rounded bg-[var(--pb-surface-2)] text-[11px] font-mono text-[var(--pb-text-secondary)] whitespace-pre-wrap line-clamp-6 border border-[var(--pb-border)]">
                {instruction.slice(0, 360)}
              </pre>
            )}
          </>
        )}
      </div>

      {/* Tags */}
      {asset.tags && asset.tags.length > 0 && (
        <div className="space-y-1">
          <div className="text-[11px] font-semibold text-[var(--pb-text-muted)]">
            {t.builder.detailTags}
          </div>
          <div className="flex flex-wrap gap-1.5">
            {asset.tags.map((tg) => (
              <span
                key={tg}
                className="font-mono text-[10.5px] px-1.5 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[var(--pb-text-secondary)]"
              >
                {tg}
              </span>
            ))}
          </div>
        </div>
      )}

      {/* Source Path */}
      {asset.source_path && (
        <div className="text-[11px] text-[var(--pb-text-muted)] font-mono break-all pt-1 border-t border-[var(--pb-border)]">
          {t.builder.detailSource}: {asset.source_path}
        </div>
      )}
    </div>
  );
};
