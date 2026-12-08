import React, { useState } from 'react';
import {
  CheckCircle2,
  Cpu,
  FileCode2,
  Globe,
  HardDrive,
  Lock,
  Play,
  Shield,
  ShieldAlert,
  Terminal,
  X,
  Zap,
} from 'lucide-react';
import type {
  AnyAsset,
  AssetEnvelope,
  BenchmarkSpec,
  ContextSpec,
  DockKind,
  HarnessSpec,
  ModelSpec,
  NetProfileSpec,
  NetSwitches,
  PromptSpec,
  ToolsetSpec,
} from '../types/prism';
import { DOCK_META, DOCK_ORDER } from '../data/dockMeta';
import { ContainerBlock } from '../components/ContainerBlock';
import { useI18n } from '../i18n';

interface CatalogViewProps {
  catalog: Record<DockKind, AnyAsset[]>;
  activeDock: DockKind;
  onChangeDock: (kind: DockKind) => void;
  onToggleNetSwitch: (profileId: string, sw: keyof NetSwitches) => void;
  onToggleToolPodMode: (toolsetId: string, podId: string) => void;
}

interface OracleRunState {
  taskId: string;
  taskName: string;
  solveSh: string;
  expectedSec: number;
  phase: 'running' | 'passed';
  logs: string[];
}

export const CatalogView: React.FC<CatalogViewProps> = ({
  catalog,
  activeDock,
  onChangeDock,
  onToggleNetSwitch,
  onToggleToolPodMode,
}) => {
  const { t, dockLabel, dockShort, dockDesc } = useI18n();
  const items = catalog[activeDock];
  const [selectedIdByDock, setSelectedIdByDock] = useState<Partial<Record<DockKind, string>>>({});
  const [benchDocTab, setBenchDocTab] = useState<'instruction' | 'toml' | 'solve'>('instruction');
  const [oracleRun, setOracleRun] = useState<OracleRunState | null>(null);

  const selectedId = selectedIdByDock[activeDock] ?? items[0]?.id;
  const selectedAsset = items.find((a) => a.id === selectedId) ?? items[0];
  const meta = DOCK_META[activeDock];

  const handleSelect = (id: string) => {
    setSelectedIdByDock((prev) => ({ ...prev, [activeDock]: id }));
  };

  const launchOracle = (asset: AssetEnvelope<BenchmarkSpec>) => {
    const baseLogs = [
      `[harbor-oracle] Spinning up isolated BenchPod: ${asset.spec.benchpod_image}`,
      `[harbor-oracle] Mounting /workspace & binding internal network (egress=none)...`,
      `[harbor-oracle] Executing solve.sh (isolated from agent during real trials)...`,
    ];
    setOracleRun({
      taskId: asset.id,
      taskName: asset.name,
      solveSh: asset.spec.solve_sh,
      expectedSec: asset.spec.oracle_expected_sec,
      phase: 'running',
      logs: baseLogs,
    });

    setTimeout(() => {
      setOracleRun((curr) =>
        curr && curr.taskId === asset.id
          ? {
              ...curr,
              logs: [
                ...curr.logs,
                `[harbor-oracle] Applied reference patch cleanly · invoking tests/test.sh...`,
                `[verifier] All targeted regression assertions PASSED (exit 0)`,
              ],
            }
          : curr
      );
    }, 650);

    setTimeout(() => {
      setOracleRun((curr) =>
        curr && curr.taskId === asset.id
          ? {
              ...curr,
              phase: 'passed',
              logs: [
                ...curr.logs,
                `[verifier] Wrote /logs/verifier/reward.json → { "reward": 1.0, "oracle_verified": true, "elapsed_sec": ${asset.spec.oracle_expected_sec} }`,
              ],
            }
          : curr
      );
    }, 1350);
  };

  const getBadgesAndStatus = (asset: AnyAsset) => {
    switch (asset.kind) {
      case 'model': {
        const s = asset.spec as ModelSpec;
        return {
          statusLabel: s.role_map ? 'MULTI-ROLE' : s.supports_prompt_caching ? 'KV CACHE' : 'STD',
          badges: [
            { label: s.provider, tone: 'spectral' as const },
            { label: s.upstream_protocol, tone: 'neutral' as const },
            { label: `$${s.price_input_per_1m}/$${s.price_output_per_1m}`, tone: 'neutral' as const },
          ],
        };
      }
      case 'harness': {
        const s = asset.spec as HarnessSpec;
        const slotCount = s.model_slots?.length ?? 1;
        return {
          statusLabel: s.type === 'blackbox' ? 'BLACKBOX' : 'OSS',
          badges: [
            { label: s.client_protocol, tone: 'spectral' as const },
            ...(slotCount > 1
              ? [{ label: `${slotCount} ${t.catalog.harnessFields.rolesCount}`, tone: 'spectral' as const }]
              : []),
            { label: 'ToolBus', tone: 'good' as const },
          ],
        };
      }
      case 'prompt': {
        const s = asset.spec as PromptSpec;
        return {
          statusLabel: s.strategy.toUpperCase(),
          statusTone: s.blackbox_safe ? ('spectral' as const) : ('warn' as const),
          badges: [
            { label: s.target_layer, tone: 'neutral' as const },
            {
              label: s.blackbox_safe ? t.catalog.promptFields.blackboxSafe : t.catalog.promptFields.ossOnly,
              tone: s.blackbox_safe ? ('good' as const) : ('warn' as const),
            },
          ],
        };
      }
      case 'context': {
        const s = asset.spec as ContextSpec;
        return {
          statusLabel: s.has_preloaded_corpus ? 'PRELOADED' : s.discovery_mode.toUpperCase(),
          badges: [
            { label: `${s.files.length} files`, tone: 'spectral' as const },
            { label: s.mount_path, tone: 'neutral' as const },
          ],
        };
      }
      case 'toolset': {
        const s = asset.spec as ToolsetSpec;
        const sharedCount = s.pods.filter((p) => p.pool === 'shared').length;
        const exclCount = s.pods.filter((p) => p.pool === 'exclusive').length;
        return {
          statusLabel: `${s.pods.length} PODS`,
          badges: [
            { label: `${sharedCount} shared`, tone: 'good' as const },
            { label: `${exclCount} exclusive`, tone: 'spectral' as const },
            { label: `timeout ${s.default_timeout_sec}s`, tone: 'neutral' as const },
          ],
        };
      }
      case 'net_profile': {
        const s = asset.spec as NetProfileSpec;
        const activeCount = Object.values(s.switches).filter(Boolean).length;
        return {
          statusLabel: s.mode === 'filtered_egress' ? `${activeCount}/4 GUARD` : s.mode.toUpperCase(),
          statusTone:
            s.mode === 'offline'
              ? ('neutral' as const)
              : s.mode === 'filtered_egress'
                ? ('spectral' as const)
                : ('warn' as const),
          badges: [
            { label: s.mode, tone: 'spectral' as const },
            ...(s.switches.snapshot_cache ? [{ label: 'VCR', tone: 'good' as const }] : []),
            ...(s.switches.content_guard ? [{ label: 'SILENT GUARD', tone: 'warn' as const }] : []),
          ],
        };
      }
      case 'benchmark': {
        const s = asset.spec as BenchmarkSpec;
        return {
          statusLabel: s.difficulty.toUpperCase(),
          statusTone:
            s.difficulty === 'hard'
              ? ('danger' as const)
              : s.difficulty === 'medium'
                ? ('warn' as const)
                : ('good' as const),
          badges: [
            { label: 'harbor/v1', tone: 'spectral' as const },
            { label: s.category, tone: 'neutral' as const },
            { label: `oracle ${s.oracle_expected_sec}s`, tone: 'good' as const },
          ],
        };
      }
    }
  };

  return (
    <div className="space-y-5">
      {/* 7-Dock Clean Blue/White Tab Rail */}
      <div className="surface-card rounded-xl p-2.5 flex flex-wrap gap-2">
        {DOCK_ORDER.map((kind) => {
          const m = DOCK_META[kind];
          const active = kind === activeDock;
          return (
            <button
              key={kind}
              onClick={() => onChangeDock(kind)}
              style={
                active
                  ? { backgroundColor: m.hex, borderColor: m.hex }
                  : undefined
              }
              className={`flex items-center gap-2 px-3.5 py-2 rounded-lg border text-[13px] font-semibold transition cursor-pointer ${
                active
                  ? 'text-white'
                  : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-slate-400 hover:text-[var(--pb-text)]'
              }`}
            >
              <span
                className="w-2.5 h-2.5 rounded-[2px]"
                style={{ backgroundColor: active ? '#FFFFFF' : m.hex }}
              />
              <span className="font-mono text-[11px] opacity-80">{m.isoPrefix}</span>
              <span>{dockShort(kind)}</span>
              <span
                className={`font-mono text-[11px] px-1.5 py-0.5 rounded tabular-nums ${
                  active ? 'bg-white/20 text-white' : 'bg-slate-200/70 dark:bg-slate-700'
                }`}
              >
                {catalog[kind].length}
              </span>
            </button>
          );
        })}
      </div>

      {/* Section Title */}
      <div className="flex flex-wrap items-center justify-between gap-2 px-1">
        <div className="flex items-center gap-2.5">
          <span className="w-3 h-3 rounded-[2px]" style={{ backgroundColor: meta.hex }} />
          <h2 className="text-[15px] font-bold">{dockLabel(activeDock)}</h2>
        </div>
        <p className="text-[13px] text-[var(--pb-text-muted)]">{dockDesc(activeDock)}</p>
      </div>

      {/* Main Split: Left Asset List + Right Inspector */}
      <div className="grid grid-cols-1 xl:grid-cols-12 gap-5 items-start">
        <div className="xl:col-span-5 space-y-3">
          {items.map((asset) => {
            const info = getBadgesAndStatus(asset);
            const isSelected = asset.id === selectedAsset?.id;
            return (
              <ContainerBlock
                key={asset.id}
                kind={asset.kind}
                id={asset.id}
                name={asset.name}
                subtitle={asset.description}
                sha256={asset.sha256}
                statusLabel={info.statusLabel}
                statusTone={info.statusTone ?? 'spectral'}
                badges={info.badges}
                selected={isSelected}
                selectable
                onClick={() => handleSelect(asset.id)}
              />
            );
          })}
        </div>

        <div className="xl:col-span-7 surface-card rounded-xl p-5">
          {selectedAsset && (
            <div className="space-y-5">
              {/* Header */}
              <div className="flex flex-wrap items-start justify-between gap-3 pb-4 border-b border-[var(--pb-border)]">
                <div>
                  <div className="flex flex-wrap items-center gap-2">
                    <span className={`font-mono text-[11.5px] px-2 py-0.5 rounded ${meta.badgeClass}`}>
                      {meta.isoPrefix} · {selectedAsset.id}
                    </span>
                    <span className="font-mono text-[11.5px] text-[var(--pb-text-muted)]">
                      {selectedAsset.source_path}
                    </span>
                  </div>
                  <h3 className="text-[17px] font-bold mt-2">{selectedAsset.name}</h3>
                  <p className="text-[13px] text-[var(--pb-text-secondary)] mt-1 leading-relaxed">
                    {selectedAsset.description}
                  </p>
                </div>
                <div className="text-right font-mono text-[11.5px] text-[var(--pb-text-muted)]">
                  <div>{selectedAsset.sha256.slice(0, 22)}…</div>
                  <div className="mt-0.5 text-[11px]">{t.catalog.lockedDigest}</div>
                </div>
              </div>

              {selectedAsset.kind === 'toolset' && (
                <ToolsetDagInspector
                  asset={selectedAsset as AssetEnvelope<ToolsetSpec>}
                  onTogglePodMode={(podId) => onToggleToolPodMode(selectedAsset.id, podId)}
                />
              )}
              {selectedAsset.kind === 'net_profile' && (
                <NetProfileInspector
                  asset={selectedAsset as AssetEnvelope<NetProfileSpec>}
                  onToggleSwitch={(sw) => onToggleNetSwitch(selectedAsset.id, sw)}
                />
              )}
              {selectedAsset.kind === 'benchmark' && (
                <BenchmarkHarborInspector
                  asset={selectedAsset as AssetEnvelope<BenchmarkSpec>}
                  activeTab={benchDocTab}
                  onChangeTab={setBenchDocTab}
                  onRunOracle={() => launchOracle(selectedAsset as AssetEnvelope<BenchmarkSpec>)}
                />
              )}
              {selectedAsset.kind === 'model' && (
                <ModelSpecInspector asset={selectedAsset as AssetEnvelope<ModelSpec>} />
              )}
              {selectedAsset.kind === 'harness' && (
                <HarnessSpecInspector asset={selectedAsset as AssetEnvelope<HarnessSpec>} />
              )}
              {selectedAsset.kind === 'prompt' && (
                <PromptSpecInspector asset={selectedAsset as AssetEnvelope<PromptSpec>} />
              )}
              {selectedAsset.kind === 'context' && (
                <ContextSpecInspector asset={selectedAsset as AssetEnvelope<ContextSpec>} />
              )}
            </div>
          )}
        </div>
      </div>

      {/* Oracle Verification Terminal Modal */}
      {oracleRun && (
        <div className="fixed inset-0 z-50 bg-slate-900/50 flex items-center justify-center p-4">
          <div className="w-full max-w-2xl rounded-xl border border-slate-700 bg-[#0b1120] text-slate-100 shadow-xl overflow-hidden">
            <div className="px-4 py-3 border-b border-slate-800 flex items-center justify-between bg-slate-900">
              <div className="flex items-center gap-2.5">
                <Terminal className="w-4 h-4 text-blue-400" />
                <span className="font-mono text-[13px] font-bold">
                  {t.catalog.oracleTitle} · {oracleRun.taskId}
                </span>
                {oracleRun.phase === 'running' ? (
                  <span className="font-mono text-[11px] px-2 py-0.5 rounded bg-blue-600/25 text-blue-300">
                    {t.catalog.oracleRunning}
                  </span>
                ) : (
                  <span className="inline-flex items-center gap-1 font-mono text-[11px] px-2 py-0.5 rounded bg-emerald-600/25 text-emerald-300">
                    <CheckCircle2 className="w-3.5 h-3.5" />
                    {t.catalog.oracleVerified}
                  </span>
                )}
              </div>
              <button
                onClick={() => setOracleRun(null)}
                className="p-1 rounded hover:bg-slate-800 text-slate-400 hover:text-white cursor-pointer"
              >
                <X className="w-4 h-4" />
              </button>
            </div>
            <div className="p-5 space-y-3.5">
              <div className="text-[13px] text-slate-300">
                {t.catalog.oracleDesc} <strong className="text-white">{oracleRun.taskName}</strong>
              </div>
              <div className="rounded-lg bg-black/70 border border-slate-800 p-4 font-mono text-[12px] leading-relaxed space-y-1.5 min-h-[170px]">
                {oracleRun.logs.map((line, idx) => (
                  <div
                    key={idx}
                    className={
                      line.includes('PASSED') || line.includes('reward')
                        ? 'text-emerald-400'
                        : 'text-slate-200'
                    }
                  >
                    {line}
                  </div>
                ))}
              </div>
              <div className="flex justify-end">
                <button
                  onClick={() => setOracleRun(null)}
                  className="px-4 py-2 rounded-lg bg-blue-600 hover:bg-blue-700 text-white text-[13px] font-semibold cursor-pointer"
                >
                  {t.catalog.oracleClose}
                </button>
              </div>
            </div>
          </div>
        </div>
      )}
    </div>
  );
};

const ToolsetDagInspector: React.FC<{
  asset: AssetEnvelope<ToolsetSpec>;
  onTogglePodMode: (podId: string) => void;
}> = ({ asset, onTogglePodMode }) => {
  const { t } = useI18n();
  const sharedPods = asset.spec.pods.filter((p) => p.pool === 'shared');
  const exclusivePods = asset.spec.pods.filter((p) => p.pool === 'exclusive');

  return (
    <div className="space-y-4">
      <div className="rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50/60 dark:bg-blue-950/30 p-4 flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-3">
          <Cpu className="w-5 h-5 text-blue-600 dark:text-blue-400 shrink-0" />
          <div>
            <div className="text-[13.5px] font-bold">{t.catalog.brokerTitle}</div>
            <div className="font-mono text-[12px] text-[var(--pb-text-muted)]">
              {t.catalog.brokerMeta}: {asset.spec.broker_socket} · {t.catalog.brokerTimeout}:{' '}
              {asset.spec.default_timeout_sec}s (exit 124)
            </div>
          </div>
        </div>
        <span className="font-mono text-[11.5px] font-semibold px-2.5 py-1 rounded bg-white dark:bg-slate-900 text-blue-700 dark:text-blue-300 border border-blue-200 dark:border-blue-800">
          {t.catalog.dualBridge}
        </span>
      </div>

      <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
        {/* Shared Pool */}
        <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-4 space-y-3">
          <div className="flex items-center justify-between gap-2">
            <span className="text-[12.5px] font-bold text-emerald-700 dark:text-emerald-400">
              {t.catalog.sharedPoolTitle}
            </span>
            <span className="font-mono text-[11px] px-2 py-0.5 rounded bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800 shrink-0">
              {t.catalog.roRootfs}
            </span>
          </div>
          {sharedPods.map((pod) => (
            <div
              key={pod.id}
              className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface)] p-3.5 relative overflow-hidden"
            >
              <div className="absolute left-0 top-0 bottom-0 w-1 bg-emerald-600" />
              <div className="pl-2.5 space-y-2">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="font-mono text-[13px] font-bold">{pod.name}</span>
                  {pod.lazy_cold_start && (
                    <span className="inline-flex items-center gap-1 font-mono text-[11px] px-2 py-0.5 rounded bg-amber-50 dark:bg-amber-950/50 text-amber-800 dark:text-amber-300 border border-amber-200 dark:border-amber-800">
                      <Zap className="w-3 h-3" />
                      {t.catalog.lazyStart} +{pod.cold_start_ms_est}ms
                    </span>
                  )}
                </div>
                <div className="font-mono text-[11.5px] text-[var(--pb-text-muted)] break-all">
                  {pod.image}
                </div>
                <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
                  <div className="flex flex-wrap gap-1.5">
                    {pod.commands.map((c) => (
                      <code
                        key={c}
                        className="font-mono text-[11.5px] px-2 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)]"
                      >
                        {c}
                      </code>
                    ))}
                  </div>
                  <button
                    disabled={pod.exposure !== 'both'}
                    onClick={() => onTogglePodMode(pod.id)}
                    className={`font-mono text-[11.5px] font-semibold px-2.5 py-1 rounded border transition ${
                      pod.exposure === 'both' ? 'cursor-pointer' : 'opacity-55 cursor-not-allowed'
                    } ${
                      pod.active_mode === 'mcp'
                        ? 'bg-blue-600 text-white border-blue-600'
                        : 'bg-[var(--pb-surface-2)] text-[var(--pb-text)] border-[var(--pb-border-strong)] hover:border-blue-500'
                    }`}
                    title={pod.exposure === 'both' ? t.catalog.clickToggleMode : t.catalog.fixedMode}
                  >
                    {pod.active_mode.toUpperCase()}
                    {pod.exposure === 'both' ? ' ⇄' : ''}
                  </button>
                </div>
              </div>
            </div>
          ))}
        </div>

        {/* Exclusive Containers */}
        <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-4 space-y-3">
          <div className="flex items-center justify-between gap-2">
            <span className="text-[12.5px] font-bold text-blue-700 dark:text-blue-400">
              {t.catalog.exclusivePoolTitle}
            </span>
            <span className="font-mono text-[11px] px-2 py-0.5 rounded bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 border border-blue-200 dark:border-blue-800 shrink-0">
              {t.catalog.isolatedTag}
            </span>
          </div>
          {exclusivePods.map((pod) => (
            <div
              key={pod.id}
              className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface)] p-3.5 relative overflow-hidden"
            >
              <div className="absolute left-0 top-0 bottom-0 w-1 bg-blue-600" />
              <div className="pl-2.5 space-y-2">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="font-mono text-[13px] font-bold">{pod.name}</span>
                  <div className="flex flex-wrap items-center gap-1.5">
                    {pod.lazy_cold_start && (
                      <span className="inline-flex items-center gap-1 font-mono text-[11px] px-2 py-0.5 rounded bg-amber-50 dark:bg-amber-950/50 text-amber-800 dark:text-amber-300 border border-amber-200 dark:border-amber-800">
                        <Zap className="w-3 h-3" />+{pod.cold_start_ms_est}ms
                      </span>
                    )}
                    <span className="font-mono text-[11px] px-2 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)]">
                      {pod.offline_locked ? t.catalog.offlineTag : t.catalog.netdockTag}
                    </span>
                  </div>
                </div>
                <div className="font-mono text-[11.5px] text-[var(--pb-text-muted)] break-all">
                  {pod.image}
                </div>
                <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
                  <div className="flex flex-wrap gap-1.5">
                    {pod.commands.map((c) => (
                      <code
                        key={c}
                        className="font-mono text-[11.5px] px-2 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)]"
                      >
                        {c}
                      </code>
                    ))}
                  </div>
                  <button
                    disabled={pod.exposure !== 'both'}
                    onClick={() => onTogglePodMode(pod.id)}
                    className={`font-mono text-[11.5px] font-semibold px-2.5 py-1 rounded border transition ${
                      pod.exposure === 'both' ? 'cursor-pointer' : 'opacity-55 cursor-not-allowed'
                    } ${
                      pod.active_mode === 'mcp'
                        ? 'bg-blue-600 text-white border-blue-600'
                        : 'bg-[var(--pb-surface-2)] text-[var(--pb-text)] border-[var(--pb-border-strong)] hover:border-blue-500'
                    }`}
                    title={pod.exposure === 'both' ? t.catalog.clickToggleMode : t.catalog.fixedMode}
                  >
                    {pod.active_mode.toUpperCase()}
                    {pod.exposure === 'both' ? ' ⇄' : ''}
                  </button>
                </div>
              </div>
            </div>
          ))}
        </div>
      </div>
    </div>
  );
};

const NetProfileInspector: React.FC<{
  asset: AssetEnvelope<NetProfileSpec>;
  onToggleSwitch: (sw: keyof NetSwitches) => void;
}> = ({ asset, onToggleSwitch }) => {
  const { t } = useI18n();
  const { spec } = asset;
  const isFiltered = spec.mode === 'filtered_egress';

  const switchKeys: Array<{ key: keyof NetSwitches; extra?: string }> = [
    { key: 'domain_url_filter', extra: `${spec.blocked_domains.length} rules` },
    { key: 'time_cutoff', extra: spec.cutoff_date ? `<= ${spec.cutoff_date}` : 'unset' },
    { key: 'content_guard', extra: spec.switches.content_guard ? 'silent_drop' : 'disabled' },
    { key: 'snapshot_cache', extra: spec.vcr_cassette_id ?? 'live' },
  ];

  return (
    <div className="space-y-4">
      <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
        {(['offline', 'filtered_egress', 'full'] as const).map((m) => {
          const active = spec.mode === m;
          const copy = t.catalog.netModes[m];
          return (
            <div
              key={m}
              className={`rounded-lg border p-3.5 text-center transition ${
                active
                  ? 'border-blue-600 bg-blue-50 dark:bg-blue-950/50 text-[var(--pb-text)]'
                  : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text-muted)] opacity-65'
              }`}
            >
              <Globe
                className={`w-4 h-4 mx-auto mb-1.5 ${
                  active ? 'text-blue-600 dark:text-blue-400' : ''
                }`}
              />
              <div className="font-mono text-[12.5px] font-bold">{copy.title}</div>
              <div className="text-[12px] mt-1">{copy.desc}</div>
            </div>
          );
        })}
      </div>

      <div className="space-y-2.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="text-[13px] font-bold text-[var(--pb-text)]">
            {t.catalog.netSwitchesTitle}
          </span>
          {!isFiltered && (
            <span className="text-[12px] text-[var(--pb-text-muted)]">{t.catalog.netSwitchHint}</span>
          )}
        </div>

        <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
          {switchKeys.map(({ key, extra }) => {
            const on = spec.switches[key];
            const copy = t.catalog.netSwitches[key];
            return (
              <button
                key={key}
                type="button"
                disabled={!isFiltered}
                onClick={() => onToggleSwitch(key)}
                className={`text-left rounded-lg border p-3.5 transition ${
                  isFiltered ? 'cursor-pointer hover:border-blue-500' : 'opacity-60 cursor-not-allowed'
                } ${
                  on
                    ? 'border-blue-500 bg-blue-50/60 dark:bg-blue-950/35'
                    : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)]'
                }`}
              >
                <div className="flex items-center justify-between gap-3">
                  <span className="text-[13px] font-semibold text-[var(--pb-text)]">
                    {copy.label}
                  </span>
                  <span
                    className={`inline-flex items-center w-10 h-5 rounded-full p-0.5 transition shrink-0 ${
                      on ? 'bg-blue-600 justify-end' : 'bg-slate-300 dark:bg-slate-600 justify-start'
                    }`}
                  >
                    <span className="w-4 h-4 rounded-full bg-white" />
                  </span>
                </div>
                <p className="text-[12.5px] text-[var(--pb-text-muted)] mt-1.5 leading-relaxed">
                  {copy.desc}
                </p>
                {extra && (
                  <div className="mt-2 font-mono text-[11.5px] text-blue-700 dark:text-blue-300">
                    {extra}
                  </div>
                )}
              </button>
            );
          })}
        </div>
      </div>

      {spec.blocked_domains.length > 0 && (
        <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3.5">
          <div className="text-[12px] font-semibold text-[var(--pb-text-muted)] mb-2">
            {t.catalog.blockedPatterns}
          </div>
          <div className="flex flex-wrap gap-2">
            {spec.blocked_domains.map((d) => (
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

const BenchmarkHarborInspector: React.FC<{
  asset: AssetEnvelope<BenchmarkSpec>;
  activeTab: 'instruction' | 'toml' | 'solve';
  onChangeTab: (tab: 'instruction' | 'toml' | 'solve') => void;
  onRunOracle: () => void;
}> = ({ asset, activeTab, onChangeTab, onRunOracle }) => {
  const { t } = useI18n();
  const { spec } = asset;

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50/50 dark:bg-blue-950/30 p-4">
        <div className="space-y-1.5 min-w-0">
          <div className="flex items-center gap-2">
            <HardDrive className="w-4 h-4 text-blue-600 dark:text-blue-400 shrink-0" />
            <span className="font-mono text-[12.5px] font-bold break-all">
              {spec.benchpod_image}
            </span>
          </div>
          <div className="flex flex-wrap gap-1.5">
            {spec.target_services.length > 0 ? (
              spec.target_services.map((svc) => (
                <span
                  key={svc}
                  className="font-mono text-[11.5px] px-2 py-0.5 rounded bg-white dark:bg-slate-900 text-blue-700 dark:text-blue-300 border border-blue-200 dark:border-blue-800"
                >
                  {svc}
                </span>
              ))
            ) : (
              <span className="text-[12px] text-[var(--pb-text-muted)]">
                {t.catalog.singleBenchpod}
              </span>
            )}
          </div>
        </div>

        <button
          onClick={onRunOracle}
          className="inline-flex items-center gap-2 px-4 py-2 rounded-lg bg-blue-600 hover:bg-blue-700 text-white text-[13px] font-semibold transition cursor-pointer shrink-0"
        >
          <Play className="w-4 h-4" />
          {t.catalog.btnRunOracle}
        </button>
      </div>

      <div>
        <div className="flex flex-wrap items-center gap-2 mb-2.5">
          {[
            { id: 'instruction' as const, label: 'instruction.md' },
            { id: 'toml' as const, label: 'task.toml' },
            { id: 'solve' as const, label: 'solve.sh (Oracle)' },
          ].map((tab) => (
            <button
              key={tab.id}
              onClick={() => onChangeTab(tab.id)}
              className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md font-mono text-[12px] border transition cursor-pointer ${
                activeTab === tab.id
                  ? 'border-blue-600 bg-blue-600 text-white font-semibold'
                  : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-blue-400'
              }`}
            >
              <FileCode2 className="w-3.5 h-3.5" />
              {tab.label}
            </button>
          ))}
        </div>
        <pre className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-4 font-mono text-[12.5px] leading-relaxed overflow-x-auto border border-slate-800">
          {activeTab === 'instruction'
            ? spec.instruction_md
            : activeTab === 'toml'
              ? spec.task_toml
              : spec.solve_sh}
        </pre>
      </div>

      <div className="flex flex-wrap items-center gap-2 text-[12.5px]">
        <span className="inline-flex items-center gap-1.5 font-medium text-[var(--pb-text-muted)]">
          <Shield className="w-4 h-4 text-blue-600 dark:text-blue-400" />
          {t.catalog.spoilerFingerprints}:
        </span>
        {spec.spoiler_guard_fingerprints.map((fp) => (
          <code
            key={fp}
            className="font-mono text-[11.5px] px-2 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)] border border-[var(--pb-border)]"
          >
            {fp}
          </code>
        ))}
      </div>
    </div>
  );
};

const ModelSpecInspector: React.FC<{ asset: AssetEnvelope<ModelSpec> }> = ({ asset }) => {
  const { t } = useI18n();
  const { spec } = asset;
  return (
    <div className="space-y-4">
      <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">{t.catalog.modelFields.upstream}</div>
          <div className="font-mono text-[12.5px] font-bold mt-1 break-all">{spec.upstream_model}</div>
        </div>
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">{t.catalog.modelFields.protocol}</div>
          <div className="font-mono text-[12.5px] font-bold mt-1">{spec.upstream_protocol}</div>
        </div>
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">{t.catalog.modelFields.context}</div>
          <div className="font-mono text-[12.5px] font-bold mt-1 tabular-nums">
            {(spec.context_window / 1000).toLocaleString()}K tok
          </div>
        </div>
        <div className="surface-panel rounded-lg p-3.5">
          <div className="text-[11.5px] text-[var(--pb-text-muted)]">{t.catalog.modelFields.pricing}</div>
          <div className="font-mono text-[12.5px] font-bold mt-1 tabular-nums">
            ${spec.price_input_per_1m} / ${spec.price_output_per_1m}
          </div>
        </div>
      </div>

      {spec.role_map && (
        <div className="surface-panel rounded-lg p-4 space-y-2">
          <div className="text-[12.5px] font-semibold text-indigo-700 dark:text-indigo-300">
            {t.catalog.modelFields.roleMap}
          </div>
          <div className="space-y-1.5">
            {Object.entries(spec.role_map).map(([slot, mid]) => (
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
        <div className="text-[12.5px] font-semibold text-[var(--pb-text-secondary)] mb-2.5">
          {t.catalog.modelFields.strippedTools}
        </div>
        <div className="flex flex-wrap gap-2">
          {spec.stripped_cloud_tools.length > 0 ? (
            spec.stripped_cloud_tools.map((tool) => (
              <span
                key={tool}
                className="inline-flex items-center gap-1.5 font-mono text-[12px] px-2.5 py-1 rounded bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 border border-blue-200 dark:border-blue-800"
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

const HarnessSpecInspector: React.FC<{ asset: AssetEnvelope<HarnessSpec> }> = ({ asset }) => {
  const { t, locale } = useI18n();
  const { spec } = asset;
  return (
    <div className="space-y-3.5">
      <div className="surface-panel rounded-lg p-4 space-y-2.5 text-[13px]">
        <div className="flex flex-wrap justify-between gap-2">
          <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.image}</span>
          <span className="font-mono text-[12px] break-all">{spec.image}</span>
        </div>
        <div className="flex flex-wrap justify-between gap-2">
          <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.protocol}</span>
          <span className="font-mono text-[12px] text-blue-700 dark:text-blue-300 font-semibold">
            {spec.client_protocol}
          </span>
        </div>
        <div className="flex flex-wrap justify-between gap-2">
          <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.binding}</span>
          <span className="font-mono text-[12px]">{spec.model_binding.base_url_env}</span>
        </div>
        <div className="flex flex-wrap justify-between gap-2">
          <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.toolbus}</span>
          <span className="font-mono text-[12px]">{spec.toolbus_attach}</span>
        </div>
        <div className="flex flex-wrap justify-between gap-2">
          <span className="text-[var(--pb-text-muted)]">{t.catalog.harnessFields.projection}</span>
          <span className="font-mono text-[12px]">{spec.context_projection.instructions_file}</span>
        </div>
      </div>

      {/* Model Role Slots */}
      {spec.model_slots && spec.model_slots.length > 0 && (
        <div className="surface-panel rounded-lg p-4 space-y-2.5">
          <div className="text-[12.5px] font-semibold text-[var(--pb-text-secondary)]">
            {t.catalog.harnessFields.modelSlots}
          </div>
          <div className="space-y-2">
            {spec.model_slots.map((s) => (
              <div
                key={s.slot}
                className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 rounded-md bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[12.5px]"
              >
                <div className="flex items-center gap-2">
                  <span className="font-semibold text-cyan-800 dark:text-cyan-300">
                    {locale === 'zh' ? s.labelZh : s.labelEn}
                  </span>
                  <code className="font-mono text-[11px] px-1.5 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)]">
                    {s.slot}
                  </code>
                  <span className="text-[11.5px] text-[var(--pb-text-muted)]">
                    {s.required
                      ? t.catalog.harnessFields.requiredRole
                      : t.catalog.harnessFields.optionalRole}
                  </span>
                </div>
                <code className="font-mono text-[11.5px] text-indigo-700 dark:text-indigo-300">
                  {s.env_var}
                </code>
              </div>
            ))}
          </div>
        </div>
      )}

      <pre className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-3.5 font-mono text-[12px] overflow-x-auto">
        $ {spec.invoke_cmd}
      </pre>
    </div>
  );
};

const PromptSpecInspector: React.FC<{ asset: AssetEnvelope<PromptSpec> }> = ({ asset }) => {
  const { t } = useI18n();
  const { spec } = asset;
  return (
    <div className="space-y-3.5">
      <div className="flex flex-wrap gap-2">
        <span className="font-mono text-[12px] px-2.5 py-1 rounded bg-amber-50 dark:bg-amber-950/50 text-amber-800 dark:text-amber-300 border border-amber-200 dark:border-amber-800">
          {t.catalog.promptFields.strategy}: {spec.strategy}
        </span>
        <span className="font-mono text-[12px] px-2.5 py-1 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)]">
          {t.catalog.promptFields.layer}: {spec.target_layer}
        </span>
        <span
          className={`inline-flex items-center gap-1.5 font-mono text-[12px] px-2.5 py-1 rounded border ${
            spec.blackbox_safe
              ? 'bg-emerald-50 dark:bg-emerald-950/50 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800'
              : 'bg-rose-50 dark:bg-rose-950/50 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800'
          }`}
        >
          {!spec.blackbox_safe && <ShieldAlert className="w-3.5 h-3.5" />}
          {spec.blackbox_safe
            ? t.catalog.promptFields.blackboxSafe
            : t.catalog.promptFields.ossOnly}
        </span>
      </div>
      {spec.regex_pattern && (
        <div className="font-mono text-[12px] p-3 rounded-lg bg-[var(--pb-surface-2)] border border-[var(--pb-border)]">
          <span className="text-[var(--pb-text-muted)]">regex_pattern: </span>
          <span className="text-amber-700 dark:text-amber-300">{spec.regex_pattern}</span>
        </div>
      )}
      <pre className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-4 font-mono text-[12.5px] leading-relaxed whitespace-pre-wrap">
        {spec.content}
      </pre>
    </div>
  );
};

const ContextSpecInspector: React.FC<{ asset: AssetEnvelope<ContextSpec> }> = ({ asset }) => {
  const { t } = useI18n();
  const { spec } = asset;
  return (
    <div className="space-y-4">
      <div className="surface-panel rounded-lg p-4 text-[13px] text-[var(--pb-text-secondary)] leading-relaxed">
        <strong className="text-teal-700 dark:text-teal-400">
          {t.catalog.contextFields.ablationRole}：
        </strong>
        {spec.ablation_note}
      </div>
      <div className="space-y-2.5">
        <div className="text-[12.5px] font-semibold text-[var(--pb-text-muted)]">
          {t.catalog.contextFields.mountPath}: <code className="font-mono">{spec.mount_path}</code>
        </div>
        {spec.files.length > 0 ? (
          spec.files.map((f) => (
            <div
              key={f.path}
              className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3.5 flex items-start justify-between gap-3"
            >
              <div>
                <div className="font-mono text-[12.5px] font-semibold text-teal-700 dark:text-teal-300">
                  {f.path}
                </div>
                <div className="text-[12.5px] text-[var(--pb-text-muted)] mt-1">{f.summary}</div>
              </div>
              <span className="font-mono text-[12px] text-[var(--pb-text-muted)] shrink-0">
                {f.size}
              </span>
            </div>
          ))
        ) : (
          <div className="rounded-lg border border-dashed border-[var(--pb-border-strong)] p-5 text-center text-[13px] text-[var(--pb-text-muted)]">
            {t.catalog.contextFields.emptyDir}
          </div>
        )}
      </div>
    </div>
  );
};
