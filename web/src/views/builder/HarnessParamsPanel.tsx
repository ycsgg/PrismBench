import React, { useEffect, useMemo, useState } from 'react';
import {
  BookmarkPlus,
  Check,
  ChevronDown,
  ChevronUp,
  Plus,
  RotateCcw,
  SlidersHorizontal,
  Sparkles,
  X,
} from 'lucide-react';
import type {
  AssetEnvelope,
  HarnessParamSpec,
  HarnessParamValue,
  HarnessParamsSweep,
  HarnessPresetAsset,
} from '../../types/prism';
import {
  getHarnessBuiltInPresets,
  getHarnessParamSpecs,
  getHarnessPresetSpec,
  normalizePresetParams,
  type SaveHarnessPresetPayload,
} from '../../utils/apiClient';
import { useI18n } from '../../i18n';

export interface HarnessParamsPanelProps {
  selectedHarnesses: AssetEnvelope[];
  harnessParams: HarnessParamsSweep;
  customPresets: HarnessPresetAsset[];
  onSetParamValues: (
    harnessId: string,
    paramKey: string,
    values: HarnessParamValue[]
  ) => void;
  onApplyPreset: (
    harnessId: string,
    params: Record<string, HarnessParamValue[]>
  ) => void;
  onResetHarness: (harnessId: string) => void;
  onSavePreset: (payload: SaveHarnessPresetPayload) => Promise<HarnessPresetAsset>;
  onDeletePreset: (id: string) => Promise<void>;
}

function areParamMapsEqual(
  a: Record<string, HarnessParamValue[]>,
  b: Record<string, HarnessParamValue[]>
): boolean {
  const keysA = Object.keys(a)
    .filter((k) => (a[k]?.length ?? 0) > 0)
    .sort();
  const keysB = Object.keys(b)
    .filter((k) => (b[k]?.length ?? 0) > 0)
    .sort();
  if (keysA.length !== keysB.length) return false;
  for (let i = 0; i < keysA.length; i++) {
    const k = keysA[i];
    if (k !== keysB[i]) return false;
    const listA = a[k] ?? [];
    const listB = b[k] ?? [];
    if (listA.length !== listB.length) return false;
    for (let j = 0; j < listA.length; j++) {
      if (listA[j] !== listB[j]) return false;
    }
  }
  return true;
}

function computeHarnessParamFactor(paramMap?: Record<string, HarnessParamValue[]>): number {
  if (!paramMap) return 1;
  return Object.values(paramMap).reduce(
    (prod, vals) => (Array.isArray(vals) && vals.length > 0 ? prod * vals.length : prod),
    1
  );
}

function serializeParamsForPreset(
  paramMap: Record<string, HarnessParamValue[]>
): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const [k, vals] of Object.entries(paramMap)) {
    if (!Array.isArray(vals) || vals.length === 0) continue;
    out[k] = vals.length === 1 ? vals[0] : [...vals];
  }
  return out;
}

export const HarnessParamsPanel: React.FC<HarnessParamsPanelProps> = ({
  selectedHarnesses,
  harnessParams,
  customPresets,
  onSetParamValues,
  onApplyPreset,
  onResetHarness,
  onSavePreset,
  onDeletePreset,
}) => {
  const { t } = useI18n();
  const hp = t.builder.harnessParams;

  const configurableHarnesses = useMemo(
    () =>
      selectedHarnesses
        .map((asset) => ({
          asset,
          paramSpecs: getHarnessParamSpecs(asset),
          builtInPresets: getHarnessBuiltInPresets(asset),
        }))
        .filter((entry) => Object.keys(entry.paramSpecs).length > 0),
    [selectedHarnesses]
  );

  const [collapsed, setCollapsed] = useState(false);
  const [activeHarnessId, setActiveHarnessId] = useState<string>('');
  const [savePopoverOpen, setSavePopoverOpen] = useState(false);
  const [presetName, setPresetName] = useState('');
  const [presetDesc, setPresetDesc] = useState('');
  const [savingPreset, setSavingPreset] = useState(false);
  const [deletingPresetId, setDeletingPresetId] = useState<string | null>(null);
  const [presetError, setPresetError] = useState<string | null>(null);

  useEffect(() => {
    if (configurableHarnesses.length === 0) return;
    if (!configurableHarnesses.some((h) => h.asset.id === activeHarnessId)) {
      setActiveHarnessId(configurableHarnesses[0].asset.id);
    }
  }, [configurableHarnesses, activeHarnessId]);

  useEffect(() => {
    setSavePopoverOpen(false);
    setPresetError(null);
  }, [activeHarnessId]);

  if (configurableHarnesses.length === 0) return null;

  const activeEntry =
    configurableHarnesses.find((h) => h.asset.id === activeHarnessId) ??
    configurableHarnesses[0];
  const activeHarness = activeEntry.asset;
  const activeParamSpecs = activeEntry.paramSpecs;
  const activeCurrentParams = harnessParams[activeHarness.id] ?? {};
  const activeConfiguredKeys = Object.keys(activeCurrentParams).filter(
    (k) => (activeCurrentParams[k]?.length ?? 0) > 0
  );
  const activeFactor = computeHarnessParamFactor(activeCurrentParams);

  const activeCustomPresets = customPresets.filter(
    (p) => getHarnessPresetSpec(p).harness === activeHarness.id
  );

  const totalConfiguredAcrossAll = configurableHarnesses.reduce((sum, entry) => {
    const map = harnessParams[entry.asset.id] ?? {};
    return (
      sum + Object.values(map).filter((vals) => Array.isArray(vals) && vals.length > 0).length
    );
  }, 0);

  const maxSweepFactorAcrossAll = configurableHarnesses.reduce(
    (maxF, entry) => Math.max(maxF, computeHarnessParamFactor(harnessParams[entry.asset.id])),
    1
  );

  const handleSavePresetSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    const trimmedName = presetName.trim();
    if (!trimmedName) return;
    const serialized = serializeParamsForPreset(activeCurrentParams);
    if (Object.keys(serialized).length === 0) {
      setPresetError(hp.saveNeedParams);
      return;
    }
    setSavingPreset(true);
    setPresetError(null);
    try {
      await onSavePreset({
        name: trimmedName,
        ...(presetDesc.trim() ? { description: presetDesc.trim() } : {}),
        harness: activeHarness.id,
        params: serialized,
      });
      setPresetName('');
      setPresetDesc('');
      setSavePopoverOpen(false);
    } catch (err) {
      setPresetError(err instanceof Error ? err.message : hp.saveFailed);
    } finally {
      setSavingPreset(false);
    }
  };

  const handleDeleteCustomPreset = async (id: string) => {
    setDeletingPresetId(id);
    setPresetError(null);
    try {
      await onDeletePreset(id);
    } catch (err) {
      setPresetError(err instanceof Error ? err.message : hp.deleteFailed);
    } finally {
      setDeletingPresetId(null);
    }
  };

  return (
    <div className="surface-card rounded-xl overflow-hidden">
      {/* Collapsible Header */}
      <div
        role="button"
        tabIndex={0}
        onClick={() => setCollapsed((v) => !v)}
        onKeyDown={(e) => {
          if (e.key === 'Enter' || e.key === ' ') {
            e.preventDefault();
            setCollapsed((v) => !v);
          }
        }}
        className="w-full px-4 py-3 flex flex-wrap items-center justify-between gap-2 bg-[var(--pb-surface-2)] border-b border-[var(--pb-border)] cursor-pointer select-none"
      >
        <div className="flex flex-wrap items-center gap-2">
          <SlidersHorizontal className="w-4 h-4 text-cyan-600 dark:text-cyan-400 shrink-0" />
          <span className="text-[13.5px] font-bold text-[var(--pb-text)]">{hp.title}</span>
          {configurableHarnesses.length === 1 && (
            <span className="font-mono text-[11px] px-2 py-0.5 rounded bg-cyan-50 dark:bg-cyan-950/60 text-cyan-800 dark:text-cyan-300 border border-cyan-200 dark:border-cyan-800 font-semibold">
              {activeHarness.name || activeHarness.id}
            </span>
          )}
        </div>

        <div className="flex items-center gap-2">
          {totalConfiguredAcrossAll > 0 && (
            <span className="font-mono text-[11px] px-2 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[var(--pb-text-secondary)]">
              {totalConfiguredAcrossAll} {hp.configuredCountSuffix}
            </span>
          )}
          {maxSweepFactorAcrossAll > 1 && (
            <span className="font-mono text-[11px] font-semibold px-2 py-0.5 rounded bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border border-amber-200 dark:border-amber-800">
              {activeFactor > 1 ? `${hp.scopedSweepTag} · ×${activeFactor}` : hp.scopedSweepTag}
            </span>
          )}
          <span className="text-[var(--pb-text-muted)]">
            {collapsed ? <ChevronDown className="w-4 h-4" /> : <ChevronUp className="w-4 h-4" />}
          </span>
        </div>
      </div>

      {!collapsed && (
        <div className="p-4 space-y-3.5">
          {/* Subtitle Hint */}
          <div className="text-[12px] text-[var(--pb-text-muted)] leading-snug">
            {hp.subtitle}
          </div>

          {/* Multi-Harness Tabs */}
          {configurableHarnesses.length > 1 && (
            <div className="flex flex-wrap gap-1.5 border-b border-[var(--pb-border)] pb-3">
              {configurableHarnesses.map((entry) => {
                const isActive = entry.asset.id === activeHarness.id;
                const map = harnessParams[entry.asset.id] ?? {};
                const count = Object.values(map).filter(
                  (v) => Array.isArray(v) && v.length > 0
                ).length;
                const factor = computeHarnessParamFactor(map);
                return (
                  <button
                    key={entry.asset.id}
                    type="button"
                    onClick={() => setActiveHarnessId(entry.asset.id)}
                    className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border text-[12px] font-semibold transition cursor-pointer ${
                      isActive
                        ? 'bg-cyan-600 border-cyan-600 text-white'
                        : 'bg-[var(--pb-surface-2)] border-[var(--pb-border)] text-[var(--pb-text-secondary)] hover:border-cyan-400'
                    }`}
                  >
                    <span>{entry.asset.name || entry.asset.id}</span>
                    {factor > 1 ? (
                      <span
                        className={`font-mono text-[10.5px] px-1.5 py-0.2 rounded ${
                          isActive
                            ? 'bg-black/20 text-white'
                            : 'bg-amber-100 dark:bg-amber-950/70 text-amber-800 dark:text-amber-300'
                        }`}
                      >
                        ×{factor}
                      </span>
                    ) : count > 0 ? (
                      <span
                        className={`font-mono text-[10.5px] px-1.5 py-0.2 rounded ${
                          isActive
                            ? 'bg-white/20 text-white'
                            : 'bg-cyan-100 dark:bg-cyan-950/70 text-cyan-800 dark:text-cyan-300'
                        }`}
                      >
                        {count}
                      </span>
                    ) : null}
                  </button>
                );
              })}
            </div>
          )}

          {/* Preset Bar */}
          <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-2.5 space-y-2">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-1.5 min-w-0 flex-1">
                <span className="inline-flex items-center gap-1 text-[11.5px] font-semibold text-[var(--pb-text-muted)] mr-0.5 shrink-0">
                  <Sparkles className="w-3.5 h-3.5 text-cyan-600 dark:text-cyan-400" />
                  {hp.presetsLabel}:
                </span>

                {activeEntry.builtInPresets.length === 0 && activeCustomPresets.length === 0 && (
                  <span className="text-[11.5px] text-[var(--pb-text-muted)]">
                    {hp.noPresets}
                  </span>
                )}

                {/* Built-in Presets */}
                {activeEntry.builtInPresets.map((preset) => {
                  const normalized = normalizePresetParams(preset.params, activeParamSpecs);
                  const matched =
                    Object.keys(normalized).length > 0 &&
                    areParamMapsEqual(activeCurrentParams, normalized);
                  return (
                    <button
                      key={`builtin:${preset.id}`}
                      type="button"
                      title={preset.description || preset.name}
                      onClick={() => onApplyPreset(activeHarness.id, normalized)}
                      className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border text-[11.5px] font-medium transition cursor-pointer ${
                        matched
                          ? 'bg-cyan-600 border-cyan-600 text-white font-semibold'
                          : 'bg-[var(--pb-surface)] border-[var(--pb-border-strong)] text-[var(--pb-text-secondary)] hover:border-cyan-500 hover:text-[var(--pb-text)]'
                      }`}
                    >
                      <span>{preset.name}</span>
                      <span
                        className={`text-[10px] px-1 py-0.2 rounded font-semibold ${
                          matched
                            ? 'bg-white/20 text-white'
                            : 'bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)]'
                        }`}
                      >
                        {hp.builtInBadge}
                      </span>
                    </button>
                  );
                })}

                {/* Custom User-Saved Presets */}
                {activeCustomPresets.map((presetAsset) => {
                  const spec = getHarnessPresetSpec(presetAsset);
                  const normalized = normalizePresetParams(spec.params, activeParamSpecs);
                  const matched =
                    Object.keys(normalized).length > 0 &&
                    areParamMapsEqual(activeCurrentParams, normalized);
                  const isDeleting = deletingPresetId === presetAsset.id;
                  return (
                    <span
                      key={`custom:${presetAsset.id}`}
                      className={`inline-flex items-center rounded-md border text-[11.5px] font-medium transition ${
                        matched
                          ? 'bg-indigo-600 border-indigo-600 text-white font-semibold'
                          : 'bg-[var(--pb-surface)] border-indigo-200 dark:border-indigo-800 text-indigo-800 dark:text-indigo-200 hover:border-indigo-400'
                      }`}
                    >
                      <button
                        type="button"
                        title={presetAsset.description || presetAsset.name}
                        onClick={() => onApplyPreset(activeHarness.id, normalized)}
                        className="inline-flex items-center gap-1.5 pl-2.5 pr-1.5 py-1 cursor-pointer"
                      >
                        <span>{presetAsset.name}</span>
                        <span
                          className={`text-[10px] px-1 py-0.2 rounded font-semibold ${
                            matched
                              ? 'bg-white/20 text-white'
                              : 'bg-indigo-50 dark:bg-indigo-950/70 text-indigo-600 dark:text-indigo-300'
                          }`}
                        >
                          {hp.customBadge}
                        </span>
                      </button>
                      <button
                        type="button"
                        disabled={isDeleting}
                        aria-label={`Delete ${presetAsset.name}`}
                        onClick={(e) => {
                          e.stopPropagation();
                          void handleDeleteCustomPreset(presetAsset.id);
                        }}
                        className={`pr-1.5 pl-0.5 py-1 transition cursor-pointer disabled:opacity-40 ${
                          matched
                            ? 'text-white/80 hover:text-white'
                            : 'text-[var(--pb-text-muted)] hover:text-rose-600'
                        }`}
                      >
                        <X className="w-3 h-3" />
                      </button>
                    </span>
                  );
                })}
              </div>

              <div className="flex items-center gap-1.5 shrink-0">
                <button
                  type="button"
                  onClick={() => {
                    setPresetError(null);
                    setSavePopoverOpen((v) => !v);
                  }}
                  className="inline-flex items-center gap-1 px-2 py-1 rounded-md border border-cyan-300 dark:border-cyan-800 bg-cyan-50/80 dark:bg-cyan-950/40 hover:bg-cyan-100 dark:hover:bg-cyan-950/70 text-cyan-800 dark:text-cyan-300 text-[11.5px] font-semibold transition cursor-pointer"
                >
                  <BookmarkPlus className="w-3 h-3" />
                  + {hp.btnSavePreset}
                </button>
                <button
                  type="button"
                  disabled={activeConfiguredKeys.length === 0}
                  onClick={() => onResetHarness(activeHarness.id)}
                  className="inline-flex items-center gap-1 px-2 py-1 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-rose-400 hover:text-rose-600 disabled:opacity-40 text-[var(--pb-text-secondary)] text-[11.5px] font-semibold transition cursor-pointer"
                >
                  <RotateCcw className="w-3 h-3" />
                  {hp.btnReset}
                </button>
              </div>
            </div>

            {/* Inline Save Preset Form */}
            {savePopoverOpen && (
              <form
                onSubmit={(e) => void handleSavePresetSubmit(e)}
                className="pt-2 border-t border-[var(--pb-border)] flex flex-wrap items-center gap-2"
              >
                <input
                  type="text"
                  value={presetName}
                  onChange={(e) => setPresetName(e.target.value)}
                  placeholder={hp.saveNamePlaceholder}
                  autoFocus
                  className="flex-1 min-w-[160px] px-2.5 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[12px] text-[var(--pb-text)] focus:outline-none focus:border-cyan-500"
                />
                <input
                  type="text"
                  value={presetDesc}
                  onChange={(e) => setPresetDesc(e.target.value)}
                  placeholder={hp.saveDescPlaceholder}
                  className="flex-1 min-w-[140px] px-2.5 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[12px] text-[var(--pb-text)] focus:outline-none focus:border-cyan-500"
                />
                <button
                  type="submit"
                  disabled={savingPreset || !presetName.trim()}
                  className="inline-flex items-center gap-1 px-3 py-1.5 rounded-md bg-cyan-600 hover:bg-cyan-700 disabled:opacity-40 text-white text-[12px] font-semibold cursor-pointer"
                >
                  <Check className="w-3.5 h-3.5" />
                  {savingPreset ? t.common.saving : hp.saveConfirm}
                </button>
                <button
                  type="button"
                  onClick={() => {
                    setSavePopoverOpen(false);
                    setPresetError(null);
                  }}
                  className="px-2.5 py-1.5 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface)] text-[12px] text-[var(--pb-text-muted)] hover:text-[var(--pb-text)] cursor-pointer"
                >
                  {hp.saveCancel}
                </button>
              </form>
            )}

            {presetError && (
              <div className="text-[11.5px] text-rose-600 dark:text-rose-400 font-medium">
                {presetError}
              </div>
            )}
          </div>

          {/* Parameter Controls Grid */}
          <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
            {Object.entries(activeParamSpecs).map(([paramKey, spec]) => (
              <ParamControlRow
                key={`${activeHarness.id}:${paramKey}`}
                paramKey={paramKey}
                spec={spec}
                values={activeCurrentParams[paramKey] ?? []}
                onChange={(nextVals) => onSetParamValues(activeHarness.id, paramKey, nextVals)}
              />
            ))}
          </div>
        </div>
      )}
    </div>
  );
};

interface ParamControlRowProps {
  paramKey: string;
  spec: HarnessParamSpec;
  values: HarnessParamValue[];
  onChange: (nextValues: HarnessParamValue[]) => void;
}

const ParamControlRow: React.FC<ParamControlRowProps> = ({
  paramKey,
  spec,
  values,
  onChange,
}) => {
  const { t } = useI18n();
  const hp = t.builder.harnessParams;
  const isOverridden = values.length > 0;
  const isSweep = values.length > 1;

  const defaultDisplay =
    spec.default !== undefined && spec.default !== ''
      ? String(spec.default)
      : hp.defaultEmpty;

  return (
    <div
      className={`rounded-lg border p-3 space-y-2 transition ${
        isSweep
          ? 'border-amber-300 dark:border-amber-800 bg-amber-50/30 dark:bg-amber-950/15'
          : isOverridden
            ? 'border-cyan-300 dark:border-cyan-800 bg-cyan-50/25 dark:bg-cyan-950/15'
            : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)]/60'
      }`}
    >
      {/* Top label & status row */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-1.5 min-w-0">
          <span className="text-[12.5px] font-semibold text-[var(--pb-text)]">
            {spec.label || paramKey}
          </span>
          {spec.label && spec.label !== paramKey && (
            <code className="font-mono text-[10.5px] px-1.5 py-0.2 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[var(--pb-text-muted)]">
              {paramKey}
            </code>
          )}
          <span className="font-mono text-[10px] uppercase px-1.5 py-0.2 rounded bg-slate-200/75 dark:bg-slate-800 text-[var(--pb-text-muted)]">
            {spec.type}
          </span>
        </div>

        <div className="flex items-center gap-1.5 shrink-0">
          {!isOverridden ? (
            <span className="font-mono text-[11px] text-[var(--pb-text-muted)]">
              {hp.defaultPrefix}: {defaultDisplay}
            </span>
          ) : (
            <>
              {isSweep ? (
                <span
                  title={hp.ablationSweepHint}
                  className="font-mono text-[11px] font-bold px-1.5 py-0.5 rounded bg-amber-100 dark:bg-amber-950/80 text-amber-800 dark:text-amber-300 border border-amber-300 dark:border-amber-700 tabular-nums"
                >
                  ×{values.length}
                </span>
              ) : (
                <span className="font-mono text-[10.5px] font-semibold px-1.5 py-0.5 rounded bg-cyan-100 dark:bg-cyan-950/70 text-cyan-800 dark:text-cyan-300">
                  {hp.overrideBadge}
                </span>
              )}
              <button
                type="button"
                title={hp.clearParamTitle}
                onClick={() => onChange([])}
                className="p-0.5 rounded text-[var(--pb-text-muted)] hover:text-rose-600 cursor-pointer"
              >
                <X className="w-3.5 h-3.5" />
              </button>
            </>
          )}
        </div>
      </div>

      {spec.description && (
        <div className="text-[11.5px] text-[var(--pb-text-muted)] leading-snug">
          {spec.description}
        </div>
      )}

      {/* Control Input by Type */}
      {spec.type === 'bool' && (
        <BoolParamControl spec={spec} values={values} onChange={onChange} />
      )}
      {spec.type === 'enum' && (
        <EnumParamControl spec={spec} values={values} onChange={onChange} />
      )}
      {spec.type === 'int' && (
        <ChipParamControl mode="int" spec={spec} values={values} onChange={onChange} />
      )}
      {spec.type === 'string' && (
        <ChipParamControl mode="string" spec={spec} values={values} onChange={onChange} />
      )}
    </div>
  );
};

const BoolParamControl: React.FC<{
  spec: HarnessParamSpec;
  values: HarnessParamValue[];
  onChange: (nextValues: HarnessParamValue[]) => void;
}> = ({ spec, values, onChange }) => {
  const { t } = useI18n();
  const hp = t.builder.harnessParams;
  const boolValues = values.filter((v): v is boolean => typeof v === 'boolean');

  const toggle = (target: boolean) => {
    const exists = boolValues.includes(target);
    const next = exists
      ? boolValues.filter((v) => v !== target)
      : [...boolValues, target].sort((a, b) => Number(b) - Number(a));
    onChange(next);
  };

  return (
    <div className="flex flex-wrap items-center gap-2">
      {([true, false] as const).map((boolVal) => {
        const picked = boolValues.includes(boolVal);
        const isDefault = boolValues.length === 0 && spec.default === boolVal;
        return (
          <button
            key={String(boolVal)}
            type="button"
            onClick={() => toggle(boolVal)}
            className={`inline-flex items-center gap-1.5 px-3 py-1 rounded-md border font-mono text-[12px] font-semibold transition cursor-pointer ${
              picked
                ? 'bg-cyan-600 border-cyan-600 text-white'
                : isDefault
                  ? 'bg-[var(--pb-surface)] border-dashed border-cyan-400 dark:border-cyan-700 text-[var(--pb-text-secondary)] hover:border-cyan-500'
                  : 'bg-[var(--pb-surface)] border-[var(--pb-border-strong)] text-[var(--pb-text-secondary)] hover:border-cyan-400'
            }`}
          >
            {picked && <Check className="w-3 h-3 stroke-[2.8]" />}
            <span>{boolVal ? hp.boolTrue : hp.boolFalse}</span>
          </button>
        );
      })}
    </div>
  );
};

const EnumParamControl: React.FC<{
  spec: HarnessParamSpec;
  values: HarnessParamValue[];
  onChange: (nextValues: HarnessParamValue[]) => void;
}> = ({ spec, values, onChange }) => {
  const strValues = values.map(String);
  const options = spec.options ?? [];

  const toggle = (val: string) => {
    const exists = strValues.includes(val);
    const next = exists ? strValues.filter((v) => v !== val) : [...strValues, val];
    onChange(next);
  };

  return (
    <div className="flex flex-wrap items-center gap-1.5">
      {options.map((opt) => {
        const picked = strValues.includes(opt.value);
        const isDefault = strValues.length === 0 && String(spec.default ?? '') === opt.value;
        return (
          <button
            key={opt.value}
            type="button"
            onClick={() => toggle(opt.value)}
            className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border text-[12px] font-medium transition cursor-pointer ${
              picked
                ? 'bg-cyan-600 border-cyan-600 text-white font-semibold'
                : isDefault
                  ? 'bg-[var(--pb-surface)] border-dashed border-cyan-400 dark:border-cyan-700 text-[var(--pb-text-secondary)] hover:border-cyan-500'
                  : 'bg-[var(--pb-surface)] border-[var(--pb-border-strong)] text-[var(--pb-text-secondary)] hover:border-cyan-400'
            }`}
          >
            {picked && <Check className="w-3 h-3 stroke-[2.8]" />}
            <span>{opt.label || opt.value}</span>
            {opt.label && opt.label !== opt.value && (
              <span
                className={`font-mono text-[10.5px] ${
                  picked ? 'text-white/80' : 'text-[var(--pb-text-muted)]'
                }`}
              >
                {opt.value}
              </span>
            )}
          </button>
        );
      })}
    </div>
  );
};

const ChipParamControl: React.FC<{
  mode: 'int' | 'string';
  spec: HarnessParamSpec;
  values: HarnessParamValue[];
  onChange: (nextValues: HarnessParamValue[]) => void;
}> = ({ mode, spec, values, onChange }) => {
  const { t } = useI18n();
  const hp = t.builder.harnessParams;
  const [draft, setDraft] = useState('');
  const [errorMsg, setErrorMsg] = useState<string | null>(null);

  const commitDraft = (rawText: string) => {
    const tokens = rawText
      .split(',')
      .map((s) => s.trim())
      .filter((s) => s.length > 0);
    if (tokens.length === 0) {
      setDraft('');
      setErrorMsg(null);
      return;
    }

    const next = [...values];
    for (const token of tokens) {
      if (mode === 'int') {
        if (!/^-?\d+$/.test(token)) {
          setErrorMsg(hp.invalidInt);
          return;
        }
        const parsed = Number.parseInt(token, 10);
        if (spec.min !== undefined && parsed < spec.min) {
          setErrorMsg(`${hp.outOfRangeMin} ${spec.min}`);
          return;
        }
        if (spec.max !== undefined && parsed > spec.max) {
          setErrorMsg(`${hp.outOfRangeMax} ${spec.max}`);
          return;
        }
        if (!next.includes(parsed)) {
          next.push(parsed);
        }
      } else {
        if (!next.includes(token)) {
          next.push(token);
        }
      }
    }

    setDraft('');
    setErrorMsg(null);
    onChange(next);
  };

  const removeAt = (idx: number) => {
    onChange(values.filter((_, i) => i !== idx));
  };

  const boundsHint =
    mode === 'int' && (spec.min !== undefined || spec.max !== undefined)
      ? `${hp.rangeHintBetween}: ${spec.min ?? '−∞'} ~ ${spec.max ?? '+∞'}`
      : null;

  return (
    <div className="space-y-1.5">
      <div className="flex flex-wrap items-center gap-1.5 px-2 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] focus-within:border-cyan-500">
        {values.map((val, idx) => (
          <span
            key={`${String(val)}-${idx}`}
            className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-cyan-50 dark:bg-cyan-950/70 border border-cyan-300 dark:border-cyan-700 text-cyan-900 dark:text-cyan-200 font-mono text-[11.5px] font-semibold"
          >
            <span>{String(val)}</span>
            <button
              type="button"
              onClick={() => removeAt(idx)}
              className="text-cyan-700 dark:text-cyan-400 hover:text-rose-600 cursor-pointer"
            >
              <X className="w-3 h-3" />
            </button>
          </span>
        ))}

        <input
          type="text"
          inputMode={mode === 'int' ? 'numeric' : 'text'}
          value={draft}
          onChange={(e) => {
            setDraft(e.target.value);
            if (errorMsg) setErrorMsg(null);
          }}
          onKeyDown={(e) => {
            if (e.key === 'Enter' || e.key === ',') {
              e.preventDefault();
              commitDraft(draft);
            } else if (e.key === 'Backspace' && draft === '' && values.length > 0) {
              removeAt(values.length - 1);
            }
          }}
          onBlur={() => {
            if (draft.trim()) commitDraft(draft);
          }}
          placeholder={mode === 'int' ? hp.intPlaceholder : hp.stringPlaceholder}
          className="flex-1 min-w-[140px] bg-transparent font-mono text-[12px] text-[var(--pb-text)] focus:outline-none py-0.5"
        />

        {draft.trim() && (
          <button
            type="button"
            onMouseDown={(e) => e.preventDefault()}
            onClick={() => commitDraft(draft)}
            className="inline-flex items-center gap-0.5 px-1.5 py-0.5 rounded bg-cyan-600 hover:bg-cyan-700 text-white text-[11px] font-semibold cursor-pointer shrink-0"
          >
            <Plus className="w-3 h-3" />
            {hp.btnAddChip}
          </button>
        )}
      </div>

      {(errorMsg || boundsHint) && (
        <div className="flex flex-wrap items-center justify-between gap-2 text-[11px]">
          {errorMsg ? (
            <span className="text-rose-600 dark:text-rose-400 font-medium">{errorMsg}</span>
          ) : (
            <span />
          )}
          {boundsHint && (
            <span className="font-mono text-[var(--pb-text-muted)]">{boundsHint}</span>
          )}
        </div>
      )}
    </div>
  );
};
