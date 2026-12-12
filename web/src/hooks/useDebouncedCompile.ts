import { useEffect, useMemo, useRef, useState } from 'react';
import {
  isComposableDock,
  type CompiledTrial,
  type ComposableDockKind,
  type DockKind,
  type FormulaFactor,
  type ManifestLock,
} from '../types/prism';
import {
  compileExperimentRemote,
  type RemoteCompileResult,
} from '../utils/apiClient';

export interface UseDebouncedCompileOptions {
  yamlText: string;
  fallbackLock: ManifestLock;
  enabled?: boolean;
  delayMs?: number;
}

export interface UseDebouncedCompileResult {
  lock: ManifestLock;
  remoteResult: RemoteCompileResult | null;
  compiling: boolean;
  error: string | null;
  source: 'server' | 'fallback';
}

/**
 * Merges an authoritative server `POST /api/v1/experiments/compile` response
 * into the frontend `ManifestLock` shape while preserving local UI metadata
 * (currency, slot factor labels) from `fallback`.
 */
export function mergeRemoteCompileIntoLock(
  remote: RemoteCompileResult,
  fallback: ManifestLock
): ManifestLock {
  const manifest = remote.manifest;
  const trialCount = remote.trial_count ?? manifest?.trials?.length ?? fallback.trial_count;
  const cartesianTotal = Math.max(fallback.cartesian_total, trialCount);
  const excludedCount = Math.max(0, cartesianTotal - trialCount);

  const resolvedAssetDigests: Record<string, string> = { ...fallback.resolved_asset_digests };
  if (manifest?.resolved_assets) {
    for (const [kind, byId] of Object.entries(manifest.resolved_assets)) {
      for (const [id, info] of Object.entries(byId ?? {})) {
        if (info?.sha256) {
          resolvedAssetDigests[`${kind}/${id}`] = info.sha256;
        }
      }
    }
  }

  const remoteFormula = remote.formula ?? manifest?.formula;
  let formulaFactors: FormulaFactor[] = fallback.formula_factors;
  if (remoteFormula && remoteFormula.length > 0) {
    const byAxis = new Map(remoteFormula.map((f) => [f.axis, f]));
    formulaFactors = fallback.formula_factors.map((local) => {
      const rf = byAxis.get(local.kind);
      if (!rf) return local;
      return {
        ...local,
        factor:
          local.kind === 'harness' &&
          local.harnessBreakdown?.some((b) => b.paramFactor > 1) &&
          rf.factor === local.selectedCount
            ? local.factor
            : rf.factor,
        mountCount: rf.mounted_count ?? local.mountCount,
        ablateCount: rf.ablate_count ?? local.ablateCount,
      };
    });
  }

  const trials: CompiledTrial[] = (manifest?.trials ?? []).map((tr) => {
    const mounted: Record<ComposableDockKind, string[]> = {
      toolset: tr.mounted?.toolset ?? [],
      mcp: tr.mounted?.mcp ?? [],
      context: tr.mounted?.context ?? [],
      prompt: tr.mounted?.prompt ?? [],
    };
    const axes: Record<string, string> = { ...(tr.axes ?? {}) };
    for (const k of Object.keys(mounted) as ComposableDockKind[]) {
      if (!axes[k] && isComposableDock(k)) {
        axes[k] = mounted[k].length > 0 ? mounted[k].join(' + ') : 'default';
      }
    }
    return {
      trial_id: tr.trial_id,
      group_key: tr.group_key,
      repeat_index: tr.repeat_index,
      axes,
      mounted,
      ...(tr.model_slots ? { model_slots: tr.model_slots } : {}),
      ...(tr.harness_params && Object.keys(tr.harness_params).length > 0
        ? { harness_params: tr.harness_params }
        : {}),
      resolved_digests: (tr.resolved_digests ?? {}) as Record<DockKind, string>,
      budget: {
        max_turns: Number(tr.budget?.max_turns ?? 0),
        max_tokens: Number(tr.budget?.max_tokens ?? 0),
        max_cost: Number(tr.budget?.max_cost ?? tr.budget?.max_cost_usd ?? 0),
        max_cost_usd: Number(tr.budget?.max_cost_usd ?? tr.budget?.max_cost ?? 0),
        wall_timeout_sec: Number(tr.budget?.wall_timeout_sec ?? 0),
        token_accounting:
          tr.budget?.token_accounting === 'billable' ? 'billable' : 'total',
        ...(tr.budget?.budget_notices ? { budget_notices: true } : {}),
        ...(Array.isArray(tr.budget?.budget_notice_pcts) && tr.budget.budget_notice_pcts.length > 0
          ? { budget_notice_pcts: tr.budget.budget_notice_pcts.map(Number) }
          : {}),
      },
    };
  });

  const warnings = remote.warnings ?? manifest?.warnings ?? fallback.warnings;
  const estimatedMaxCost =
    typeof remote.estimated_max_cost_usd === 'number' && remote.estimated_max_cost_usd > 0
      ? Number(remote.estimated_max_cost_usd.toFixed(4))
      : fallback.estimated_max_cost;

  return {
    lock_version: manifest?.schema_version || fallback.lock_version,
    lock_sha256: manifest?.lock_digest || fallback.lock_sha256,
    compiled_at: manifest?.compiled_at || fallback.compiled_at,
    experiment_name: manifest?.experiment_name || fallback.experiment_name,
    cartesian_total: cartesianTotal,
    excluded_count: excludedCount,
    trial_count: trialCount,
    estimated_max_cost: estimatedMaxCost,
    currency: fallback.currency,
    formula_factors: formulaFactors,
    resolved_asset_digests: resolvedAssetDigests,
    trials,
    warnings,
  };
}

/**
 * Debounced authoritative server compilation against POST /api/v1/experiments/compile.
 * Cancels in-flight requests via AbortController and falls back seamlessly to the
 * lightweight local preview when offline or while typing.
 */
export function useDebouncedCompile({
  yamlText,
  fallbackLock,
  enabled = true,
  delayMs = 300,
}: UseDebouncedCompileOptions): UseDebouncedCompileResult {
  const [remoteResult, setRemoteResult] = useState<RemoteCompileResult | null>(null);
  const [compiling, setCompiling] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const reqIdRef = useRef(0);

  useEffect(() => {
    if (!enabled || !yamlText.trim()) {
      setCompiling(false);
      setError(null);
      setRemoteResult(null);
      return;
    }

    const reqId = ++reqIdRef.current;
    const controller = new AbortController();
    setCompiling(true);

    const timer = window.setTimeout(() => {
      void compileExperimentRemote(yamlText, controller.signal)
        .then((res) => {
          if (reqIdRef.current !== reqId) return;
          setRemoteResult(res);
          setError(null);
        })
        .catch((err: unknown) => {
          if (controller.signal.aborted || reqIdRef.current !== reqId) return;
          setRemoteResult(null);
          setError(err instanceof Error ? err.message : String(err));
        })
        .finally(() => {
          if (reqIdRef.current === reqId) {
            setCompiling(false);
          }
        });
    }, delayMs);

    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [yamlText, enabled, delayMs]);

  const lock = useMemo(
    () => (remoteResult ? mergeRemoteCompileIntoLock(remoteResult, fallbackLock) : fallbackLock),
    [remoteResult, fallbackLock]
  );

  return {
    lock,
    remoteResult,
    compiling,
    error,
    source: remoteResult ? 'server' : 'fallback',
  };
}
