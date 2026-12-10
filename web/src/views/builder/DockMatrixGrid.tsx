import React from 'react';
import { Layers, Lock } from 'lucide-react';
import type {
  AssetEnvelope,
  ComposableDockConfig,
  ComposableDockKind,
  DockKind,
  ExclusiveDockKind,
  ExperimentConfig,
  HarnessModelSlot,
  NetModulesConfig,
  NetSwitches,
} from '../../types/prism';
import { getModelRoleMap, getModelSlotsFromHarness } from '../../utils/apiClient';
import { ContainerBlock } from '../../components/ContainerBlock';
import { useI18n } from '../../i18n';

export interface DockMatrixGridProps {
  catalog: Record<DockKind, AssetEnvelope[]>;
  config: ExperimentConfig;
  selectedModels: AssetEnvelope[];
  selectedNets: AssetEnvelope[];
  selectedHarnesses: AssetEnvelope[];
  selectedBenchmarks: AssetEnvelope[];
  isPureDirectLLM: boolean;
  bySlotActive: boolean;
  declaredModelSlots: HarnessModelSlot[];
  hasFilteredEgress: boolean;
  effectiveNetModules: NetModulesConfig;
  onPickDock: (dock: DockKind) => void;
}

export const DockMatrixGrid: React.FC<DockMatrixGridProps> = ({
  catalog,
  config,
  selectedModels,
  selectedNets,
  selectedHarnesses,
  selectedBenchmarks,
  isPureDirectLLM,
  bySlotActive,
  declaredModelSlots,
  hasFilteredEgress,
  effectiveNetModules,
  onPickDock,
}) => {
  const { t, dockLabel } = useI18n();

  const netLedState = hasFilteredEgress
    ? {
        DOM: effectiveNetModules.domain_url_filter,
        CUT: effectiveNetModules.time_cutoff,
        GRD: effectiveNetModules.content_guard,
        VCR: effectiveNetModules.snapshot_cache,
      }
    : { DOM: false, CUT: false, GRD: false, VCR: false };

  return (
    <div className="surface-card rounded-xl p-5 blueprint-grid">
      <div className="flex flex-wrap items-center justify-between gap-2 mb-4">
        <div className="flex items-center gap-2">
          <Layers className="w-4 h-4 text-blue-600 dark:text-blue-400" />
          <span className="text-[14.5px] font-bold">{t.builder.rigTitle}</span>
        </div>
        <span className="font-mono text-[11.5px] font-medium px-2.5 py-0.5 rounded bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 border border-blue-200 dark:border-blue-800">
          {t.builder.rigLiveSync}
        </span>
      </div>

      <div className="space-y-4">
        {/* Gateway Layer */}
        <div className="rounded-xl border border-blue-200 dark:border-blue-800 bg-[var(--pb-surface)] p-4 space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-[12.5px] font-bold text-blue-700 dark:text-blue-300">
              {t.builder.deck1Title}
            </span>
            <div className="flex flex-wrap items-center gap-1.5 font-mono text-[11px]">
              {(['DOM', 'CUT', 'GRD', 'VCR'] as const).map((led) => (
                <span
                  key={led}
                  className={`inline-flex items-center gap-1 px-2 py-0.5 rounded border ${
                    netLedState[led]
                      ? 'border-rose-300 dark:border-rose-700 bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 font-semibold'
                      : 'border-[var(--pb-border)] text-[var(--pb-text-muted)] opacity-60'
                  }`}
                >
                  <span
                    className={`w-1.5 h-1.5 rounded-full ${
                      netLedState[led] ? 'bg-rose-600' : 'bg-slate-400'
                    }`}
                  />
                  {led}
                </span>
              ))}
            </div>
          </div>

          <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
            <ModelAssemblySlot
              assets={selectedModels}
              allModels={catalog.model}
              selectedHarnesses={selectedHarnesses}
              bySlotActive={bySlotActive}
              declaredSlots={declaredModelSlots}
              modelSlots={config.model_slots ?? {}}
              emptyText={`${t.builder.selectPrompt} ${dockLabel('model')}`}
              stackedPrefix={t.builder.stackedPrefix}
              onPick={() => onPickDock('model')}
            />
            <div className={isPureDirectLLM ? 'opacity-50 relative' : ''}>
              <NetworkAssemblySlot
                assets={isPureDirectLLM ? [] : selectedNets}
                hasFilteredEgress={isPureDirectLLM ? false : hasFilteredEgress}
                netModules={effectiveNetModules}
                emptyText={
                  isPureDirectLLM
                    ? t.builder.noHarnessUnusedBadge
                    : `${t.builder.selectPrompt} ${dockLabel('net_profile')}`
                }
                stackedPrefix={t.builder.stackedPrefix}
                onPick={() => onPickDock('net_profile')}
              />
            </div>
          </div>
        </div>

        <div className="grid grid-cols-2 text-center font-mono text-[11.5px] text-[var(--pb-text-muted)]">
          <span>{t.builder.bridgeTopLeft}</span>
          <span>{t.builder.bridgeTopRight}</span>
        </div>

        {/* Runtime Layer */}
        <div className="rounded-xl border-2 border-dashed border-cyan-300 dark:border-cyan-800 bg-cyan-50/25 dark:bg-cyan-950/15 p-4 space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="inline-flex items-center gap-1.5 text-[12.5px] font-bold text-cyan-800 dark:text-cyan-300">
              <Lock className="w-3.5 h-3.5" />
              {t.builder.deck2Title}
            </span>
            <span className="font-mono text-[11px] px-2 py-0.5 rounded bg-white dark:bg-slate-900 text-[var(--pb-text-muted)] border border-[var(--pb-border)]">
              {isPureDirectLLM ? t.builder.directLlmBadge : t.builder.deck2Tag}
            </span>
          </div>

          <HarnessAssemblySlot
            assets={selectedHarnesses}
            harnessParams={config.harness_params}
            emptyText={`${t.builder.selectPrompt} ${dockLabel('harness')}`}
            stackedPrefix={t.builder.stackedPrefix}
            onPick={() => onPickDock('harness')}
          />

          <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
            <ComposableAssemblySlot
              kind="prompt"
              cfg={config.compose.prompt}
              catalog={catalog.prompt}
              onPick={() => onPickDock('prompt')}
            />
            <ComposableAssemblySlot
              kind="context"
              cfg={config.compose.context}
              catalog={catalog.context}
              onPick={() => onPickDock('context')}
            />
          </div>
        </div>

        <div className="grid grid-cols-2 text-center font-mono text-[11.5px] text-[var(--pb-text-muted)]">
          <span>{t.builder.bridgeBotLeft}</span>
          <span>{t.builder.bridgeBotRight}</span>
        </div>

        {/* Execution & Bench Layer */}
        <div className="rounded-xl border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] p-4 space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-[12.5px] font-bold text-[var(--pb-text)]">
              {t.builder.deck3Title}
            </span>
            <span className="font-mono text-[11px] text-[var(--pb-text-muted)]">
              {t.builder.deck3Tag}
            </span>
          </div>

          <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
            <div className={isPureDirectLLM ? 'opacity-50' : ''}>
              <ComposableAssemblySlot
                kind="toolset"
                cfg={
                  isPureDirectLLM
                    ? { mode: 'mount_ablate', mount: [], ablate: [], variants: [] }
                    : config.compose.toolset
                }
                catalog={catalog.toolset}
                onPick={() => onPickDock('toolset')}
              />
            </div>
            <div className={isPureDirectLLM ? 'opacity-50' : ''}>
              <ComposableAssemblySlot
                kind="mcp"
                cfg={
                  isPureDirectLLM
                    ? { mode: 'mount_ablate', mount: [], ablate: [], variants: [] }
                    : config.compose.mcp
                }
                catalog={catalog.mcp}
                onPick={() => onPickDock('mcp')}
              />
            </div>
          </div>
          <ExclusiveAssemblySlot
            kind="benchmark"
            assets={selectedBenchmarks}
            emptyText={`${t.builder.selectPrompt} ${dockLabel('benchmark')}`}
            stackedPrefix={t.builder.stackedPrefix}
            onPick={() => onPickDock('benchmark')}
          />
        </div>
      </div>
    </div>
  );
};

const ModelAssemblySlot: React.FC<{
  assets: AssetEnvelope[];
  allModels: AssetEnvelope[];
  selectedHarnesses: AssetEnvelope[];
  bySlotActive: boolean;
  declaredSlots: HarnessModelSlot[];
  modelSlots: Record<string, string[]>;
  emptyText: string;
  stackedPrefix: string;
  onPick: () => void;
}> = ({
  assets,
  allModels,
  selectedHarnesses,
  bySlotActive,
  declaredSlots,
  modelSlots,
  emptyText,
  stackedPrefix,
  onPick,
}) => {
  const { t, dockLabel } = useI18n();

  if (bySlotActive) {
    const primaryIds = modelSlots.primary ?? [];
    if (primaryIds.length === 0) {
      return (
        <button
          onClick={onPick}
          className="w-full rounded-lg border border-dashed border-rose-300 dark:border-rose-700 bg-rose-50/50 dark:bg-rose-950/25 p-3.5 text-center text-[13px] font-medium text-rose-700 dark:text-rose-300 hover:bg-rose-50 transition cursor-pointer"
        >
          + {t.builder.selectAtLeastOnePrimary}
        </button>
      );
    }

    const ownersBySlot: Record<string, string[]> = {};
    for (const h of selectedHarnesses) {
      const hName = h.name || h.id;
      for (const s of getModelSlotsFromHarness(h)) {
        if (!ownersBySlot[s.slot]) ownersBySlot[s.slot] = [];
        if (!ownersBySlot[s.slot].includes(hName)) ownersBySlot[s.slot].push(hName);
      }
    }

    const primaryAsset = allModels.find((a) => a.id === primaryIds[0]);
    const totalFactor = declaredSlots.reduce((acc, s) => {
      const list = modelSlots[s.slot] ?? [];
      if (s.slot === 'primary') return acc * list.length;
      return acc * Math.max(1, list.length);
    }, 1);

    return (
      <ContainerBlock
        kind="model"
        id={primaryAsset?.id ?? primaryIds[0]}
        name={dockLabel('model')}
        sha256={primaryAsset?.sha256}
        variant="deck-slot"
        countLabel={totalFactor > 1 ? `×${totalFactor}` : t.builder.modelModeBySlot}
        locked
        onClick={onPick}
        footerSlot={
          <div className="space-y-1">
            {declaredSlots.map((s) => {
              const list = modelSlots[s.slot] ?? [];
              const owners = ownersBySlot[s.slot] ?? [];
              const valText =
                s.slot !== 'primary' && list.length === 0
                  ? t.builder.inheritsPrimary
                  : list.join(' / ');
              return (
                <div
                  key={s.slot}
                  className="flex items-center justify-between gap-2 font-mono text-[11.5px]"
                >
                  <span className="text-indigo-700 dark:text-indigo-300 font-semibold shrink-0">
                    {owners.length > 0 ? `${owners.join(', ')} · ${s.label}` : s.label}
                  </span>
                  <span className="text-[var(--pb-text-secondary)] truncate">→ {valText}</span>
                </div>
              );
            })}
          </div>
        }
      />
    );
  }

  if (assets.length === 1) {
    const roleMap = getModelRoleMap(assets[0]);
    if (roleMap) {
      return (
        <ContainerBlock
          kind="model"
          id={assets[0].id}
          name={assets[0].name}
          sha256={assets[0].sha256}
          variant="deck-slot"
          locked
          onClick={onPick}
          footerSlot={
            <div className="space-y-1">
              {Object.entries(roleMap).map(([slot, mid]) => (
                <div
                  key={slot}
                  className="flex items-center justify-between gap-2 font-mono text-[11.5px]"
                >
                  <span className="text-indigo-700 dark:text-indigo-300 font-semibold">{slot}</span>
                  <span className="text-[var(--pb-text-secondary)] truncate">→ {mid}</span>
                </div>
              ))}
            </div>
          }
        />
      );
    }
  }

  return (
    <ExclusiveAssemblySlot
      kind="model"
      assets={assets}
      emptyText={emptyText}
      stackedPrefix={stackedPrefix}
      onPick={onPick}
    />
  );
};

const NetworkAssemblySlot: React.FC<{
  assets: AssetEnvelope[];
  hasFilteredEgress: boolean;
  netModules: NetSwitches;
  emptyText: string;
  stackedPrefix: string;
  onPick: () => void;
}> = ({ assets, hasFilteredEgress, netModules, emptyText, stackedPrefix, onPick }) => {
  const { t } = useI18n();
  if (assets.length === 0) {
    return (
      <button
        onClick={onPick}
        className="w-full rounded-lg border border-dashed border-rose-300 dark:border-rose-700 bg-rose-50/50 dark:bg-rose-950/25 p-3.5 text-center text-[13px] font-medium text-rose-700 dark:text-rose-300 hover:bg-rose-50 transition cursor-pointer"
      >
        + {emptyText}
      </button>
    );
  }

  const primary = assets[0];
  const allIds = assets.map((a) => a.id).join(', ');
  const ledItems: Array<{ key: keyof NetSwitches; code: string }> = [
    { key: 'domain_url_filter', code: 'DOM' },
    { key: 'time_cutoff', code: 'CUT' },
    { key: 'content_guard', code: 'GRD' },
    { key: 'snapshot_cache', code: 'VCR' },
  ];

  return (
    <ContainerBlock
      kind="net_profile"
      id={primary.id}
      name={primary.name}
      subtitle={assets.length > 1 ? `${stackedPrefix}: ${allIds}` : primary.id}
      sha256={primary.sha256}
      variant="deck-slot"
      stackCount={assets.length}
      locked
      onClick={onPick}
      footerSlot={
        hasFilteredEgress ? (
          <div className="flex flex-wrap items-center gap-1.5 font-mono text-[10.5px]">
            {ledItems.map(({ key, code }) => {
              const on = netModules[key];
              return (
                <span
                  key={key}
                  title={t.catalog.netSwitches[key].label}
                  className={`inline-flex items-center gap-1 px-1.5 py-0.5 rounded border ${
                    on
                      ? 'border-rose-300 dark:border-rose-700 bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 font-semibold'
                      : 'border-[var(--pb-border)] text-[var(--pb-text-muted)] opacity-55'
                  }`}
                >
                  <span
                    className={`w-1.5 h-1.5 rounded-full ${on ? 'bg-rose-600' : 'bg-slate-400'}`}
                  />
                  {code}
                </span>
              );
            })}
          </div>
        ) : undefined
      }
    />
  );
};

const HarnessAssemblySlot: React.FC<{
  assets: AssetEnvelope[];
  harnessParams?: ExperimentConfig['harness_params'];
  emptyText: string;
  stackedPrefix: string;
  onPick: () => void;
}> = ({ assets, harnessParams, emptyText, stackedPrefix, onPick }) => {
  if (assets.length === 0) {
    return (
      <button
        onClick={onPick}
        className="w-full rounded-lg border border-dashed border-rose-300 dark:border-rose-700 bg-rose-50/50 dark:bg-rose-950/25 p-3.5 text-center text-[13px] font-medium text-rose-700 dark:text-rose-300 hover:bg-rose-50 transition cursor-pointer"
      >
        + {emptyText}
      </button>
    );
  }

  const primary = assets[0];
  const allIds = assets.map((a) => a.id).join(', ');
  const paramSummaries: Array<{ label: string; isSweep: boolean }> = [];
  let totalFactor = 0;

  for (const h of assets) {
    const pMap = harnessParams?.[h.id];
    const entries = pMap
      ? Object.entries(pMap).filter(([, vals]) => Array.isArray(vals) && vals.length > 0)
      : [];
    const hFactor = entries.reduce((prod, [, vals]) => prod * vals.length, 1);
    totalFactor += hFactor;
    for (const [k, vals] of entries) {
      const prefix = assets.length > 1 ? `${h.id}.` : '';
      paramSummaries.push({
        label: `${prefix}${k}=${vals.map(String).join(',')}`,
        isSweep: vals.length > 1,
      });
    }
  }

  return (
    <ContainerBlock
      kind="harness"
      id={primary.id}
      name={primary.name}
      subtitle={assets.length > 1 ? `${stackedPrefix}: ${allIds}` : primary.id}
      sha256={primary.sha256}
      variant="deck-slot"
      stackCount={assets.length}
      countLabel={totalFactor > assets.length ? `×${totalFactor}` : undefined}
      locked
      onClick={onPick}
      footerSlot={
        paramSummaries.length > 0 ? (
          <div className="flex flex-wrap items-center gap-1 font-mono text-[10.5px]">
            {paramSummaries.slice(0, 6).map((item) => (
              <span
                key={item.label}
                className={`px-1.5 py-0.5 rounded border ${
                  item.isSweep
                    ? 'border-amber-300 dark:border-amber-700 bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 font-semibold'
                    : 'border-teal-200 dark:border-teal-800 bg-teal-50 dark:bg-teal-950/60 text-teal-800 dark:text-teal-300'
                }`}
              >
                {item.label}
              </span>
            ))}
            {paramSummaries.length > 6 && (
              <span className="text-[var(--pb-text-muted)]">
                +{paramSummaries.length - 6}
              </span>
            )}
          </div>
        ) : undefined
      }
    />
  );
};

const ExclusiveAssemblySlot: React.FC<{
  kind: ExclusiveDockKind;
  assets: AssetEnvelope[];
  emptyText: string;
  stackedPrefix: string;
  onPick: () => void;
}> = ({ kind, assets, emptyText, stackedPrefix, onPick }) => {
  if (assets.length === 0) {
    return (
      <button
        onClick={onPick}
        className="w-full rounded-lg border border-dashed border-rose-300 dark:border-rose-700 bg-rose-50/50 dark:bg-rose-950/25 p-3.5 text-center text-[13px] font-medium text-rose-700 dark:text-rose-300 hover:bg-rose-50 transition cursor-pointer"
      >
        + {emptyText}
      </button>
    );
  }

  const primary = assets[0];
  const allIds = assets.map((a) => a.id).join(', ');
  return (
    <ContainerBlock
      kind={kind}
      id={primary.id}
      name={primary.name}
      subtitle={assets.length > 1 ? `${stackedPrefix}: ${allIds}` : primary.id}
      sha256={primary.sha256}
      variant="deck-slot"
      stackCount={assets.length}
      locked
      onClick={onPick}
    />
  );
};

const ComposableAssemblySlot: React.FC<{
  kind: ComposableDockKind;
  cfg: ComposableDockConfig;
  catalog: AssetEnvelope[];
  onPick: () => void;
}> = ({ kind, cfg, catalog, onPick }) => {
  const { t, dockLabel } = useI18n();
  const findAsset = (id: string) => catalog.find((a) => a.id === id);

  if (cfg.mode === 'variants') {
    const varNames = cfg.variants.map((v) => v.name).join(' / ');
    const firstId = cfg.variants[0]?.items[0] ?? kind;
    const firstAsset = findAsset(firstId);
    return (
      <ContainerBlock
        kind={kind}
        id={firstAsset?.id ?? kind}
        name={dockLabel(kind)}
        subtitle={varNames || t.builder.defaultEmptyLabel}
        sha256={firstAsset?.sha256}
        variant="deck-slot"
        countLabel={`×${cfg.variants.length} ${t.builder.variantsBadgeSuffix}`}
        locked
        onClick={onPick}
      />
    );
  }

  const mountAssets = cfg.mount.map(findAsset).filter(Boolean) as AssetEnvelope[];
  const ablateAssets = cfg.ablate.map(findAsset).filter(Boolean) as AssetEnvelope[];

  if (mountAssets.length === 0 && ablateAssets.length === 0) {
    return (
      <ContainerBlock
        kind={kind}
        id="default"
        name={dockLabel(kind)}
        subtitle={t.builder.defaultEmptyLabel}
        variant="deck-slot"
        statusLabel="×1"
        statusTone="neutral"
        onClick={onPick}
      />
    );
  }

  const primary = mountAssets[0] ?? ablateAssets[0];
  const factor = 1 << ablateAssets.length;

  let countLabel: string;
  if (ablateAssets.length === 0) {
    countLabel =
      mountAssets.length > 1
        ? `${t.builder.stackedBadge} ${mountAssets.length} ${t.builder.formulaItems} · ×1`
        : `${t.builder.mountedTag} · ×1`;
  } else {
    countLabel =
      mountAssets.length > 0
        ? `${t.builder.ablateSummaryPrefix} ${mountAssets.length} + ±${ablateAssets.length} · ×${factor}`
        : `±${ablateAssets.length} · ×${factor}`;
  }

  const parts: string[] = [];
  if (mountAssets.length > 0) {
    parts.push(mountAssets.map((a) => a.name).join(' + '));
  }
  if (ablateAssets.length > 0) {
    parts.push(`± ${ablateAssets.map((a) => a.name).join(', ')}`);
  }

  return (
    <ContainerBlock
      kind={kind}
      id={primary.id}
      name={mountAssets.length === 1 && ablateAssets.length === 0 ? primary.name : dockLabel(kind)}
      subtitle={parts.join(' | ')}
      sha256={primary.sha256}
      variant="deck-slot"
      countLabel={countLabel}
      selectionState={ablateAssets.length > 0 ? 'ablated' : undefined}
      locked
      onClick={onPick}
    />
  );
};
