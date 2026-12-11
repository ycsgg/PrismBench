import React, { useMemo, useRef, useState } from 'react';
import { Check, ChevronRight } from 'lucide-react';
import type {
  AssetEnvelope,
  BenchmarkGroup,
  BenchmarkGroupInput,
  DockKind,
  ExperimentConfig,
  HarnessPresetAsset,
  ManifestLock,
  ModelAssetPayload,
} from '../types/prism';
import {
  compileExperimentRemote,
  type SaveHarnessPresetPayload,
} from '../utils/apiClient';
import { validateBuilderRequiredFields } from '../utils/compiler';
import { mergeRemoteCompileIntoLock } from '../hooks/useDebouncedCompile';
import { BenchmarkGroupModal } from '../components/BenchmarkGroupModal';
import { ModelEditorModal } from '../components/ModelEditorModal';
import { RequiredNumericInput } from '../components/NumericInput';
import { useI18n } from '../i18n';
import { useExperimentBuilder } from './builder/useExperimentBuilder';
import { FormulaActionBar } from './builder/FormulaActionBar';
import { AssetPickerDrawer } from './builder/AssetPickerDrawer';
import { ExcludeRulesPanel } from './builder/ExcludeRulesPanel';
import { ExecutionPolicyPanel } from './builder/ExecutionPolicyPanel';
import { HarnessParamsPanel } from './builder/HarnessParamsPanel';
import { CompileReviewPanel } from './builder/CompileReviewPanel';

interface BuilderViewProps {
  catalog: Record<DockKind, AssetEnvelope[]>;
  config: ExperimentConfig;
  onChangeConfig: (next: ExperimentConfig) => void;
  submitting: boolean;
  submitError: string | null;
  onLaunchJob: (yamlText: string) => Promise<void>;
  benchmarkGroups: BenchmarkGroup[];
  onSaveBenchmarkGroup: (payload: BenchmarkGroupInput, editingId?: string) => Promise<void>;
  onDeleteBenchmarkGroup: (id: string) => Promise<void>;
  onSaveModelAsset: (payload: ModelAssetPayload, editingId?: string) => Promise<void>;
  harnessPresets: HarnessPresetAsset[];
  onSaveHarnessPreset: (payload: SaveHarnessPresetPayload) => Promise<HarnessPresetAsset>;
  onDeleteHarnessPreset: (id: string) => Promise<void>;
}

interface CompiledSnapshot {
  yamlText: string;
  lock: ManifestLock;
  source: 'server' | 'fallback';
}

export const BuilderView: React.FC<BuilderViewProps> = ({
  catalog,
  config,
  onChangeConfig,
  submitting,
  submitError,
  onLaunchJob,
  benchmarkGroups,
  onSaveBenchmarkGroup,
  onDeleteBenchmarkGroup,
  onSaveModelAsset,
  harnessPresets,
  onSaveHarnessPreset,
  onDeleteHarnessPreset,
}) => {
  const { t } = useI18n();
  const [groupModalOpen, setGroupModalOpen] = useState(false);
  const [editingGroup, setEditingGroup] = useState<BenchmarkGroup | null>(null);
  const [modalInitialTaskIds, setModalInitialTaskIds] = useState<string[] | undefined>(undefined);
  const [modelModalOpen, setModelModalOpen] = useState(false);

  const [step, setStep] = useState<'edit' | 'review'>('edit');
  const [attemptedCompile, setAttemptedCompile] = useState(false);
  const [explicitCompiling, setExplicitCompiling] = useState(false);
  const [explicitCompileError, setExplicitCompileError] = useState<string | null>(null);
  const [compiledSnapshot, setCompiledSnapshot] = useState<CompiledSnapshot | null>(null);

  const nameInputRef = useRef<HTMLInputElement | null>(null);
  const repeatsInputRef = useRef<HTMLInputElement | null>(null);
  const concurrencyInputRef = useRef<HTMLInputElement | null>(null);

  const builder = useExperimentBuilder({
    catalog,
    config,
    onChangeConfig,
    variantDefaultPrefix: t.builder.variantDefaultPrefix,
  });

  const validation = useMemo(
    () => validateBuilderRequiredFields(config, builder.lock.trial_count),
    [config, builder.lock.trial_count]
  );

  const validationBanner = useMemo(() => {
    if (!attemptedCompile || validation.valid) return null;
    const missing: string[] = [];
    if (validation.nameMissing) missing.push(t.builder.expName);
    if (validation.repeatsMissing) missing.push(t.builder.repeats);
    if (validation.concurrencyMissing) missing.push(t.builder.concurrencyShort);
    if (missing.length > 0) {
      return `${t.builder.requiredFieldsErrorPrefix}: ${missing.join(' / ')}`;
    }
    if (validation.matrixEmpty) {
      return t.builder.matrixEmptyError;
    }
    return null;
  }, [attemptedCompile, validation, t]);

  const handleCompileClick = async () => {
    setAttemptedCompile(true);
    setExplicitCompileError(null);

    if (!validation.valid) {
      if (validation.nameMissing) {
        nameInputRef.current?.focus();
      } else if (validation.repeatsMissing) {
        repeatsInputRef.current?.focus();
      } else if (validation.concurrencyMissing) {
        concurrencyInputRef.current?.focus();
      }
      return;
    }

    setExplicitCompiling(true);
    try {
      const remote = await compileExperimentRemote(builder.yamlText);
      const mergedLock = mergeRemoteCompileIntoLock(remote, builder.fallbackLock);
      if (mergedLock.trial_count === 0) {
        setExplicitCompileError(t.builder.matrixEmptyError);
        return;
      }
      setCompiledSnapshot({
        yamlText: builder.yamlText,
        lock: mergedLock,
        source: 'server',
      });
      setStep('review');
      window.scrollTo({ top: 0, behavior: 'smooth' });
    } catch (err) {
      setExplicitCompileError(
        err instanceof Error ? err.message : t.builder.compileFailedFallback
      );
    } finally {
      setExplicitCompiling(false);
    }
  };

  const handleBackToEdit = (focusDock?: DockKind) => {
    if (focusDock) {
      builder.setPickerDock(focusDock);
    }
    setStep('edit');
  };

  const handleLaunchCompiled = async () => {
    if (!compiledSnapshot) return;
    await onLaunchJob(compiledSnapshot.yamlText);
  };

  return (
    <div className="space-y-4">
      {/* Compact Two-Step Stepper */}
      <div className="flex flex-wrap items-center gap-2 text-[12.5px]">
        <button
          type="button"
          onClick={() => setStep('edit')}
          className={`inline-flex items-center gap-2 px-3 py-1.5 rounded-lg font-semibold border transition cursor-pointer ${
            step === 'edit'
              ? 'bg-blue-600 text-white border-blue-600 shadow-xs'
              : 'bg-[var(--pb-surface)] text-[var(--pb-text-secondary)] border-[var(--pb-border-strong)] hover:border-blue-500'
          }`}
        >
          <span
            className={`w-5 h-5 rounded-full text-[11px] font-mono font-bold inline-flex items-center justify-center ${
              step === 'review'
                ? 'bg-emerald-100 dark:bg-emerald-950 text-emerald-700 dark:text-emerald-300'
                : 'bg-white/20 text-white'
            }`}
          >
            {step === 'review' ? <Check className="w-3 h-3" /> : '1'}
          </span>
          <span>{t.builder.stepEditTitle}</span>
        </button>

        <ChevronRight className="w-4 h-4 text-[var(--pb-text-muted)]" />

        <button
          type="button"
          disabled={!compiledSnapshot && step === 'edit'}
          onClick={() => {
            if (compiledSnapshot && step === 'edit') {
              void handleCompileClick();
            }
          }}
          className={`inline-flex items-center gap-2 px-3 py-1.5 rounded-lg font-semibold border transition ${
            step === 'review'
              ? 'bg-emerald-600 text-white border-emerald-600 shadow-xs cursor-default'
              : compiledSnapshot
                ? 'bg-[var(--pb-surface)] text-[var(--pb-text-secondary)] border-[var(--pb-border-strong)] hover:border-blue-500 cursor-pointer'
                : 'bg-[var(--pb-surface-2)] text-[var(--pb-text-muted)] border-[var(--pb-border)] opacity-60 cursor-not-allowed'
          }`}
        >
          <span
            className={`w-5 h-5 rounded-full text-[11px] font-mono font-bold inline-flex items-center justify-center ${
              step === 'review'
                ? 'bg-white/20 text-white'
                : 'bg-[var(--pb-surface)] text-[var(--pb-text-muted)]'
            }`}
          >
            2
          </span>
          <span>{t.builder.stepReviewTitle}</span>
        </button>
      </div>

      {step === 'review' && compiledSnapshot ? (
        <CompileReviewPanel
          catalog={catalog}
          config={config}
          yamlText={compiledSnapshot.yamlText}
          lock={compiledSnapshot.lock}
          compileSource={compiledSnapshot.source}
          selectedModels={builder.selectedModels}
          selectedNets={builder.selectedNets}
          selectedHarnesses={builder.selectedHarnesses}
          selectedBenchmarks={builder.selectedBenchmarks}
          isPureDirectLLM={builder.isPureDirectLLM}
          bySlotActive={builder.bySlotActive}
          declaredModelSlots={builder.declaredModelSlots}
          hasFilteredEgress={builder.hasFilteredEgress}
          effectiveNetModules={builder.effectiveNetModules}
          submitting={submitting}
          submitError={submitError}
          onBackToEdit={handleBackToEdit}
          onLaunch={() => void handleLaunchCompiled()}
        />
      ) : (
        <div className="space-y-4">
          {/* Top Formula & Compile Action Bar */}
          <FormulaActionBar
            config={config}
            lock={builder.lock}
            compiling={explicitCompiling}
            validationMessage={validationBanner}
            compileError={explicitCompileError || builder.compileError}
            submitError={submitError}
            onSelectDock={builder.setPickerDock}
            onCompile={() => void handleCompileClick()}
          />

          {/* Functional 8 / 4 Workspace Split: Interactive Component Selection (Left) + Experiment Settings & Policies (Right) */}
          <div className="grid grid-cols-1 xl:grid-cols-12 gap-5 items-start">
            {/* LEFT 8 COLS: Component Picker + Harness Parameters */}
            <div className="xl:col-span-8 space-y-5 min-w-0">
              <AssetPickerDrawer
                catalog={catalog}
                config={config}
                formulaFactors={builder.lock.formula_factors}
                pickerDock={builder.pickerDock}
                onSelectDock={builder.setPickerDock}
                pickerSearch={builder.pickerSearch}
                onChangeSearch={builder.setPickerSearch}
                pickerTag={builder.pickerTag}
                onSelectTag={builder.setPickerTag}
                pickerTagCounts={builder.pickerTagCounts}
                currentDockAssets={builder.currentDockAssets}
                filteredPickerAssets={builder.filteredPickerAssets}
                effectivePickerViewMode={builder.effectivePickerViewMode}
                onChangeViewMode={builder.setPickerViewMode}
                focusedPickerAsset={builder.focusedPickerAsset}
                onFocusAsset={builder.setFocusedAssetId}
                declaredModelSlots={builder.declaredModelSlots}
                bySlotActive={builder.bySlotActive}
                onSwitchModelMode={builder.switchModelMode}
                onToggleModelInSlot={builder.toggleModelInSlot}
                activeComposableCfg={builder.activeComposableCfg}
                activeVarIdx={builder.activeVarIdx}
                activeVariant={builder.activeVariant}
                onSelectVariant={builder.setActiveVarIdx}
                onAddVariant={builder.addVariant}
                onDeleteVariant={builder.deleteVariant}
                onRenameVariant={builder.renameVariant}
                onUpdateComposable={builder.updateComposable}
                onToggleExclusiveAsset={builder.toggleExclusiveAsset}
                onComposableCardClick={builder.handleComposableCardClick}
                onToggleMountVsAblate={builder.toggleMountVsAblate}
                onApplyFilteredBatch={builder.applyFilteredBatch}
                benchmarkGroups={benchmarkGroups}
                validBenchIdSet={builder.validBenchIdSet}
                onToggleBenchmarkGroup={builder.toggleBenchmarkGroup}
                onOpenNewGroup={(initialIds) => {
                  setEditingGroup(null);
                  setModalInitialTaskIds(initialIds);
                  setGroupModalOpen(true);
                }}
                onEditGroup={(grp) => {
                  setEditingGroup(grp);
                  setModalInitialTaskIds(undefined);
                  setGroupModalOpen(true);
                }}
                onOpenAddModel={() => setModelModalOpen(true)}
                hasFilteredEgress={builder.hasFilteredEgress}
                hasDirectLLMHarness={builder.hasDirectLLMHarness}
                isPureDirectLLM={builder.isPureDirectLLM}
                onlyNoHarnessBenchmarks={builder.onlyNoHarnessBenchmarks}
                noHarnessCompatibleCount={builder.noHarnessCompatibleCount}
                onToggleOnlyNoHarness={() =>
                  builder.setOnlyNoHarnessBenchmarks((prev) => !prev)
                }
                effectiveNetModules={builder.effectiveNetModules}
                onToggleNetModule={builder.toggleBuilderNetModule}
                onSetNetEngine={builder.setModuleEngine}
                onUpdateNetModules={builder.updateNetModules}
              />

              <HarnessParamsPanel
                selectedHarnesses={builder.selectedHarnesses}
                harnessParams={config.harness_params ?? {}}
                customPresets={harnessPresets}
                onSetParamValues={builder.setHarnessParamValues}
                onApplyPreset={builder.applyHarnessPreset}
                onResetHarness={builder.resetHarnessParams}
                onSavePreset={onSaveHarnessPreset}
                onDeletePreset={onDeleteHarnessPreset}
              />
            </div>

            {/* RIGHT 4 COLS: Required Metadata + Execution Policies + Exclude Rules */}
            <div className="xl:col-span-4 space-y-4 min-w-0">
              {/* Required Experiment Metadata (No Silent Defaults) */}
              <div className="surface-card rounded-xl p-4 space-y-3">
                <div>
                  <label className="flex items-center gap-1 text-[12px] font-semibold text-[var(--pb-text-muted)] mb-1.5">
                    <span>{t.builder.expName}</span>
                    <span className="text-rose-500 font-bold">*</span>
                  </label>
                  <input
                    ref={nameInputRef}
                    value={config.name}
                    placeholder={t.builder.expNamePlaceholder}
                    onChange={(e) => {
                      setExplicitCompileError(null);
                      onChangeConfig({ ...config, name: e.target.value });
                    }}
                    className={`w-full px-3 py-2 rounded-lg border bg-[var(--pb-surface-2)] font-mono text-[13px] text-[var(--pb-text)] focus:outline-none ${
                      attemptedCompile && validation.nameMissing
                        ? 'border-rose-500 focus:border-rose-600'
                        : 'border-[var(--pb-border-strong)] focus:border-blue-600'
                    }`}
                  />
                  {attemptedCompile && validation.nameMissing && (
                    <p className="mt-1 text-[11.5px] text-rose-600 dark:text-rose-400">
                      {t.builder.expNameRequiredHint}
                    </p>
                  )}
                </div>

                <div className="grid grid-cols-2 gap-3 items-start">
                  <div>
                    <label className="flex items-center gap-1 text-[12px] font-semibold text-[var(--pb-text-muted)] mb-1.5">
                      <span>{t.builder.repeats}</span>
                      <span className="text-rose-500 font-bold">*</span>
                    </label>
                    <RequiredNumericInput
                      inputRef={repeatsInputRef}
                      min={1}
                      max={50}
                      value={config.repeats}
                      placeholder={t.builder.repeatsPlaceholder}
                      invalid={attemptedCompile && validation.repeatsMissing}
                      onChange={(v) => {
                        setExplicitCompileError(null);
                        onChangeConfig({ ...config, repeats: v });
                      }}
                      className="py-2 rounded-lg"
                    />
                    {attemptedCompile && validation.repeatsMissing && (
                      <p className="mt-1 text-[11.5px] text-rose-600 dark:text-rose-400">
                        {t.builder.repeatsRequiredHint}
                      </p>
                    )}
                  </div>

                  <div>
                    <label className="flex items-center gap-1 text-[12px] font-semibold text-[var(--pb-text-muted)] mb-1.5">
                      <span>{t.builder.concurrency}</span>
                      <span className="text-rose-500 font-bold">*</span>
                    </label>
                    <RequiredNumericInput
                      inputRef={concurrencyInputRef}
                      min={0}
                      max={256}
                      value={config.concurrency}
                      placeholder={t.builder.concurrencyPlaceholder}
                      zeroMeansUnlimited
                      unlimitedLabel={t.builder.unlimitedBadge}
                      invalid={attemptedCompile && validation.concurrencyMissing}
                      onChange={(v) => {
                        setExplicitCompileError(null);
                        onChangeConfig({ ...config, concurrency: v });
                      }}
                      className="py-2 rounded-lg"
                    />
                    {attemptedCompile && validation.concurrencyMissing && (
                      <p className="mt-1 text-[11.5px] text-rose-600 dark:text-rose-400">
                        {t.builder.concurrencyRequiredHint}
                      </p>
                    )}
                  </div>
                </div>
              </div>

              <ExecutionPolicyPanel
                config={config}
                currency={builder.lock.currency}
                onChangeConfig={onChangeConfig}
              />

              <ExcludeRulesPanel
                catalog={catalog}
                exclude={config.exclude}
                onAddRule={builder.addExcludeRule}
                onRemoveRule={builder.removeExcludeRule}
              />
            </div>
          </div>
        </div>
      )}

      <BenchmarkGroupModal
        open={groupModalOpen}
        benchmarks={catalog.benchmark ?? []}
        editingGroup={editingGroup}
        initialTaskIds={modalInitialTaskIds}
        onClose={() => {
          setGroupModalOpen(false);
          setEditingGroup(null);
        }}
        onSave={onSaveBenchmarkGroup}
        onDelete={onDeleteBenchmarkGroup}
      />

      <ModelEditorModal
        open={modelModalOpen}
        editingModel={null}
        onClose={() => setModelModalOpen(false)}
        onSave={onSaveModelAsset}
      />
    </div>
  );
};
