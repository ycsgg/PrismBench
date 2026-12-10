import type { AssetEnvelope, DeclarativeAssetKind, DockKind } from '../../types/prism';
import {
  asBool,
  asRecord,
  asString,
  asStringArray,
  formatNativeCost,
  getModelPricing,
  getModelSlotsFromHarness,
  getNetProfileMode,
  getNetSwitches,
} from '../../utils/apiClient';

export function isDeclarativeEditableKind(kind: DockKind): kind is DeclarativeAssetKind {
  return (
    kind === 'prompt' ||
    kind === 'context' ||
    kind === 'mcp' ||
    kind === 'net_profile' ||
    kind === 'harness' ||
    kind === 'toolset'
  );
}

export interface AssetBadgeSummary {
  statusLabel?: string;
  statusTone?: 'neutral' | 'spectral' | 'good' | 'warn';
  badges: Array<{ label: string; tone: 'neutral' | 'spectral' | 'good' | 'warn' }>;
}

export function getAssetBadgesAndStatus(
  asset: AssetEnvelope,
  rolesCountLabel: string
): AssetBadgeSummary {
  const spec = asRecord(asset.spec);
  switch (asset.kind) {
    case 'model': {
      const pricing = getModelPricing(asset);
      const provider = asString(spec.provider);
      const proto = asString(spec.protocol) || asString(spec.upstream_protocol);
      return {
        statusLabel: provider ? provider.toUpperCase() : undefined,
        badges: [
          ...(proto ? [{ label: proto, tone: 'neutral' as const }] : []),
          ...(pricing
            ? [
                {
                  label: `${formatNativeCost(pricing.input, pricing.currency, 2)} / ${formatNativeCost(pricing.output, pricing.currency, 2)}`,
                  tone: 'neutral' as const,
                },
              ]
            : []),
          ...(asset.tags ?? []).slice(0, 2).map((tg) => ({ label: tg, tone: 'spectral' as const })),
        ],
      };
    }
    case 'harness': {
      const slots = getModelSlotsFromHarness(asset);
      const binding = asRecord(spec.model_binding);
      const proto = asString(binding.protocol);
      return {
        statusLabel: (asset.tags ?? []).includes('blackbox') ? 'BLACKBOX' : 'HARNESS',
        badges: [
          ...(proto ? [{ label: proto, tone: 'spectral' as const }] : []),
          ...(slots.length > 1
            ? [{ label: `${slots.length} ${rolesCountLabel}`, tone: 'spectral' as const }]
            : []),
        ],
      };
    }
    case 'prompt': {
      const strategy = asString(spec.strategy, 'none');
      const layer = asString(spec.layer);
      return {
        statusLabel: strategy.toUpperCase(),
        badges: [...(layer ? [{ label: layer, tone: 'neutral' as const }] : [])],
      };
    }
    case 'context': {
      const discovery = asString(spec.discovery, 'none');
      const corpus = asStringArray(spec.preloaded_corpus);
      const skills = asStringArray(spec.skills);
      return {
        statusLabel:
          corpus.length > 0 ? 'CORPUS' : skills.length > 0 ? 'SKILL' : discovery.toUpperCase(),
        badges: [
          ...(corpus.length > 0 ? [{ label: `${corpus.length} docs`, tone: 'spectral' as const }] : []),
          ...(skills.length > 0 ? [{ label: `${skills.length} skills`, tone: 'good' as const }] : []),
        ],
      };
    }
    case 'toolset': {
      const mode = asString(spec.exposure_mode, 'cli');
      const shared = asStringArray(spec.shared_stateless_tools);
      const excl = Array.isArray(spec.exclusive_pods) ? spec.exclusive_pods.length : 0;
      return {
        statusLabel: mode.toUpperCase(),
        badges: [
          ...(shared.length > 0 ? [{ label: `${shared.length} shared`, tone: 'good' as const }] : []),
          ...(excl > 0 ? [{ label: `${excl} exclusive`, tone: 'spectral' as const }] : []),
        ],
      };
    }
    case 'mcp': {
      const transport = asString(spec.transport, 'stdio');
      const prefix = asString(spec.tool_prefix);
      const envObj = asRecord(spec.env);
      const envCount = Object.keys(envObj).length;
      return {
        statusLabel: transport.toUpperCase(),
        badges: [
          ...(prefix ? [{ label: `prefix:${prefix}`, tone: 'spectral' as const }] : []),
          ...(envCount > 0 ? [{ label: `${envCount} env`, tone: 'neutral' as const }] : []),
        ],
      };
    }
    case 'net_profile': {
      const mode = getNetProfileMode(asset);
      const sw = getNetSwitches(asset);
      const activeCount = Object.values(sw).filter(Boolean).length;
      return {
        statusLabel: mode === 'filtered_egress' ? `${activeCount}/4 GUARD` : mode.toUpperCase(),
        statusTone:
          mode === 'offline'
            ? ('neutral' as const)
            : mode === 'filtered_egress'
              ? ('spectral' as const)
              : ('warn' as const),
        badges: [
          { label: mode, tone: 'spectral' as const },
          ...(sw.snapshot_cache ? [{ label: 'VCR', tone: 'good' as const }] : []),
          ...(sw.content_guard ? [{ label: 'SILENT GUARD', tone: 'warn' as const }] : []),
        ],
      };
    }
    case 'benchmark': {
      const hasTests = asBool(spec.has_tests);
      const hasOracle = asBool(spec.has_oracle_solution);
      const tags = (asset.tags ?? []).slice(0, 3);
      return {
        statusLabel: tags[0] ? tags[0].toUpperCase() : 'TASK',
        badges: [
          ...(hasTests ? [{ label: 'tests/', tone: 'good' as const }] : []),
          ...(hasOracle ? [{ label: 'solve.sh', tone: 'spectral' as const }] : []),
          ...tags.slice(1).map((tg) => ({ label: tg, tone: 'neutral' as const })),
        ],
      };
    }
  }
}
