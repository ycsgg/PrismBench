import React, { useState } from 'react';
import type {
  AssetEnvelope,
  BenchmarkGroup,
  BenchmarkGroupInput,
  DockKind,
  ExperimentConfig,
  HarnessPresetAsset,
  ModelAssetPayload,
} from '../types/prism';
import type { SaveHarnessPresetPayload } from '../utils/apiClient';
import { BenchmarkGroupModal } from '../components/BenchmarkGroupModal';
import { ModelEditorModal } from '../components/ModelEditorModal';
import { NumericInput } from '../components/NumericInput';
import { useI18n } from '../i18n';
import { useExperimentBuilder } from './builder/useExperimentBuilder';
import { FormulaActionBar } from './builder/FormulaActionBar';
import { AssetPickerDrawer } from './builder/AssetPickerDrawer';
import { ExcludeRulesPanel } from './builder/ExcludeRulesPanel';
import { ExecutionPolicyPanel } from './builder/ExecutionPolicyPanel';
import { HarnessParamsPanel } from './builder/HarnessParamsPanel';
import { DockMatrixGrid } from './builder/DockMatrixGrid';
import { YamlLockPreview } from './builder/YamlLockPreview';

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

  const builder = useExperimentBuilder({
    catalog,
    config,
    onChangeConfig,
    variantDefaultPrefix: t.builder.variantDefaultPrefix,
  });

  return (
    <div className="space-y-4">
      {/* Top Formula & Run Action Bar */}
      <FormulaActionBar
        config={config}
        lock={builder.lock}
        compileError={builder.compileError}
        submitting={submitting}
        submitError={submitError}
        onSelectDock={builder.setPickerDock}
        onLaunch={() => void onLaunchJob(builder.yamlText)}
      />

      {/* Main Split */}
      <div className="grid grid-cols-1 xl:grid-cols-12 gap-5 items-start">
        {/* LEFT COLUMN */}
        <div className="xl:col-span-6 space-y-5">
          {/* Experiment Metadata */}
          <div className="surface-card rounded-xl p-4">
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
              <div>
                <label className="block text-[12px] font-semibold text-[var(--pb-text-muted)] mb-1.5">
                  {t.builder.expName}
                </label>
                <input
                  value={config.name}
                  onChange={(e) => onChangeConfig({ ...config, name: e.target.value })}
                  className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[13px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
                />
              </div>
              <div className="grid grid-cols-2 gap-3">
                <div>
                  <label className="block text-[12px] font-semibold text-[var(--pb-text-muted)] mb-1.5">
                    {t.builder.repeats}
                  </label>
                  <NumericInput
                    min={1}
                    max={50}
                    value={config.repeats}
                    onChange={(v) => onChangeConfig({ ...config, repeats: v })}
                    className="py-2 rounded-lg"
                  />
                </div>
                <div>
                  <label className="block text-[12px] font-semibold text-[var(--pb-text-muted)] mb-1.5">
                    {t.builder.concurrency}
                  </label>
                  <NumericInput
                    min={0}
                    max={256}
                    value={config.concurrency}
                    zeroMeansUnlimited
                    unlimitedLabel={t.builder.unlimitedBadge}
                    onChange={(v) => onChangeConfig({ ...config, concurrency: v })}
                    className="py-2 rounded-lg"
                  />
                </div>
              </div>
            </div>
          </div>

          {/* 8-Dock Interactive Component Picker */}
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

          {/* Harness Parameters & Presets Ablation Panel (auto-appears when selected harness declares spec.params) */}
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

          {/* Exclude Rules & 4-Tier Execution Policy */}
          <div className="space-y-4">
            <ExcludeRulesPanel
              catalog={catalog}
              exclude={config.exclude}
              onAddRule={builder.addExcludeRule}
              onRemoveRule={builder.removeExcludeRule}
            />
            <ExecutionPolicyPanel
              config={config}
              currency={builder.lock.currency}
              onChangeConfig={onChangeConfig}
            />
          </div>
        </div>

        {/* RIGHT COLUMN: Bench Assembly + YAML/Lock */}
        <div className="xl:col-span-6 space-y-5">
          <DockMatrixGrid
            catalog={catalog}
            config={config}
            selectedModels={builder.selectedModels}
            selectedNets={builder.selectedNets}
            selectedHarnesses={builder.selectedHarnesses}
            selectedBenchmarks={builder.selectedBenchmarks}
            isPureDirectLLM={builder.isPureDirectLLM}
            bySlotActive={builder.bySlotActive}
            declaredModelSlots={builder.declaredModelSlots}
            hasFilteredEgress={builder.hasFilteredEgress}
            effectiveNetModules={builder.effectiveNetModules}
            onPickDock={builder.setPickerDock}
          />

          <YamlLockPreview
            yamlText={builder.yamlText}
            lock={builder.lock}
            compiling={builder.compileLoading}
            compileSource={builder.compileSource}
            compileError={builder.compileError}
          />
        </div>
      </div>

      <BenchmarkGroupModal
        open={groupModalOpen}
        benchmarks={catalog.benchmark ?? []}
        editingGroup={editingGroup}
        initialTaskIds={modalInitialTaskIds}
        onClose={() => setGroupModalOpen(false)}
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
