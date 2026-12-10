import React, { useMemo } from 'react';
import { Check } from 'lucide-react';
import type { AssetEnvelope, HarnessModelSlot } from '../../types/prism';
import { getModelRoleMap, getModelSlotsFromHarness } from '../../utils/apiClient';
import { useI18n } from '../../i18n';

export interface ModelSlotsPanelProps {
  declaredSlots: HarnessModelSlot[];
  selectedHarnesses: AssetEnvelope[];
  modelSlots: Record<string, string[]>;
  allModels: AssetEnvelope[];
  onToggleModelInSlot: (slotName: string, modelId: string) => void;
}

export const ModelSlotsPanel: React.FC<ModelSlotsPanelProps> = ({
  declaredSlots,
  selectedHarnesses,
  modelSlots,
  allModels,
  onToggleModelInSlot,
}) => {
  const { t } = useI18n();
  const baseModels = allModels.filter((a) => !getModelRoleMap(a));

  const ownersBySlot = useMemo(() => {
    const map: Record<string, string[]> = {};
    for (const harness of selectedHarnesses) {
      const label = harness.name || harness.id;
      for (const s of getModelSlotsFromHarness(harness)) {
        if (!map[s.slot]) map[s.slot] = [];
        if (!map[s.slot].includes(label)) {
          map[s.slot].push(label);
        }
      }
    }
    return map;
  }, [selectedHarnesses]);

  return (
    <div className="space-y-3">
      {declaredSlots.map((slotDef) => {
        const selectedIds = modelSlots[slotDef.slot] ?? [];
        const isPrimary = slotDef.slot === 'primary';
        const inherits = !isPrimary && selectedIds.length === 0;
        const owners = ownersBySlot[slotDef.slot] ?? [];

        return (
          <div
            key={slotDef.slot}
            className="rounded-xl border border-indigo-200 dark:border-indigo-800/80 bg-indigo-50/35 dark:bg-indigo-950/20 p-3.5 space-y-2.5"
          >
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-[13.5px] font-bold text-indigo-900 dark:text-indigo-200">
                  {owners.length > 0 && (
                    <>
                      <span className="text-cyan-700 dark:text-cyan-300 font-semibold">
                        {owners.join(', ')}
                      </span>
                      <span className="mx-1.5 text-[var(--pb-text-muted)] font-normal">·</span>
                    </>
                  )}
                  {slotDef.label}
                </span>
                <code className="font-mono text-[11px] px-1.5 py-0.5 rounded bg-white dark:bg-slate-900 border border-indigo-200 dark:border-indigo-800 text-indigo-700 dark:text-indigo-300">
                  {slotDef.slot}
                </code>
                {slotDef.env_var && (
                  <code className="font-mono text-[11px] text-[var(--pb-text-muted)]">
                    {slotDef.env_var}
                  </code>
                )}
              </div>

              <div>
                {isPrimary && selectedIds.length === 0 ? (
                  <span className="font-mono text-[11px] font-semibold px-2 py-0.5 rounded bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border border-rose-200 dark:border-rose-800">
                    {t.builder.selectAtLeastOnePrimary}
                  </span>
                ) : inherits ? (
                  <span className="font-mono text-[11.5px] font-medium px-2 py-0.5 rounded bg-white dark:bg-slate-900 text-[var(--pb-text-muted)] border border-[var(--pb-border)]">
                    {t.builder.inheritsPrimary} (×1)
                  </span>
                ) : (
                  <span className="font-mono text-[11.5px] font-semibold px-2 py-0.5 rounded bg-indigo-600 text-white tabular-nums">
                    ×{selectedIds.length}
                  </span>
                )}
              </div>
            </div>

            <div className="flex flex-wrap gap-2">
              {baseModels.map((mAsset) => {
                const picked = selectedIds.includes(mAsset.id);
                return (
                  <button
                    key={mAsset.id}
                    type="button"
                    onClick={() => onToggleModelInSlot(slotDef.slot, mAsset.id)}
                    className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border text-[12.5px] font-medium transition cursor-pointer ${
                      picked
                        ? 'bg-[#EEF2FF] dark:bg-indigo-500/22 border-indigo-600 dark:border-indigo-400 text-indigo-950 dark:text-indigo-100 font-semibold'
                        : 'bg-white dark:bg-[#111827] border-slate-200 dark:border-slate-700 text-[var(--pb-text-secondary)] hover:border-indigo-400'
                    }`}
                  >
                    <span
                      className={`inline-flex items-center justify-center w-4 h-4 rounded border ${
                        picked
                          ? 'bg-indigo-600 border-indigo-600 text-white'
                          : 'border-slate-300 dark:border-slate-600 bg-white dark:bg-slate-900'
                      }`}
                    >
                      {picked && <Check className="w-3 h-3 stroke-[2.8]" />}
                    </span>
                    <span>{mAsset.name}</span>
                    <span className="font-mono text-[11px] text-[var(--pb-text-muted)]">
                      {mAsset.id}
                    </span>
                  </button>
                );
              })}
            </div>
          </div>
        );
      })}
    </div>
  );
};
