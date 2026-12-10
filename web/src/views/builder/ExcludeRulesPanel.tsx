import React, { useState } from 'react';
import { Plus, Shield, Trash2 } from 'lucide-react';
import type { AssetEnvelope, DockKind, ExcludeRule } from '../../types/prism';
import { DOCK_ORDER } from '../../data/dockMeta';
import { useI18n } from '../../i18n';

export interface ExcludeRulesPanelProps {
  catalog: Record<DockKind, AssetEnvelope[]>;
  exclude: ExcludeRule[];
  onAddRule: (rule: ExcludeRule) => void;
  onRemoveRule: (idx: number) => void;
}

export const ExcludeRulesPanel: React.FC<ExcludeRulesPanelProps> = ({
  catalog,
  exclude,
  onAddRule,
  onRemoveRule,
}) => {
  const { t } = useI18n();
  const [exAxisA, setExAxisA] = useState<DockKind>('net_profile');
  const [exValA, setExValA] = useState<string>('');
  const [exAxisB, setExAxisB] = useState<DockKind>('context');
  const [exValB, setExValB] = useState<string>('');

  const effectiveExValA =
    exValA && (catalog[exAxisA] ?? []).some((a) => a.id === exValA)
      ? exValA
      : catalog[exAxisA]?.[0]?.id ?? '';
  const effectiveExValB =
    exValB && (catalog[exAxisB] ?? []).some((a) => a.id === exValB)
      ? exValB
      : catalog[exAxisB]?.[0]?.id ?? '';

  const handleAdd = () => {
    if (exAxisA === exAxisB || !effectiveExValA || !effectiveExValB) return;
    onAddRule({ [exAxisA]: effectiveExValA, [exAxisB]: effectiveExValB });
  };

  return (
    <div className="surface-card rounded-xl p-4 space-y-3">
      <div className="flex items-center gap-2 text-[13px] font-bold">
        <Shield className="w-4 h-4 text-blue-600 dark:text-blue-400" />
        {t.builder.excludeTitle} ({exclude.length})
      </div>

      <div className="space-y-2">
        {exclude.map((rule, idx) => (
          <div
            key={idx}
            className="flex items-center justify-between gap-2 px-3 py-2 rounded-lg bg-[var(--pb-surface-2)] border border-[var(--pb-border)] font-mono text-[11.5px]"
          >
            <span className="break-all">
              {Object.entries(rule)
                .map(([k, v]) => `${k}=${v}`)
                .join(' ∧ ')}
            </span>
            <button
              onClick={() => onRemoveRule(idx)}
              className="text-rose-600 hover:text-rose-500 cursor-pointer shrink-0"
            >
              <Trash2 className="w-4 h-4" />
            </button>
          </div>
        ))}
        {exclude.length === 0 && (
          <div className="text-[12.5px] text-[var(--pb-text-muted)]">
            {t.builder.fullCartesian}
          </div>
        )}
      </div>

      <div className="pt-2.5 border-t border-[var(--pb-border)] space-y-2">
        <div className="grid grid-cols-2 gap-2">
          <select
            value={exAxisA}
            onChange={(e) => {
              const k = e.target.value as DockKind;
              setExAxisA(k);
              setExValA(catalog[k]?.[0]?.id ?? '');
            }}
            className="px-2 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
          >
            {DOCK_ORDER.map((k) => (
              <option key={k} value={k}>
                {k}
              </option>
            ))}
          </select>
          <select
            value={effectiveExValA}
            onChange={(e) => setExValA(e.target.value)}
            className="px-2 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
          >
            {(catalog[exAxisA] ?? []).map((a) => (
              <option key={a.id} value={a.id}>
                {a.id}
              </option>
            ))}
          </select>
        </div>
        <div className="grid grid-cols-2 gap-2">
          <select
            value={exAxisB}
            onChange={(e) => {
              const k = e.target.value as DockKind;
              setExAxisB(k);
              setExValB(catalog[k]?.[0]?.id ?? '');
            }}
            className="px-2 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
          >
            {DOCK_ORDER.map((k) => (
              <option key={k} value={k}>
                {k}
              </option>
            ))}
          </select>
          <select
            value={effectiveExValB}
            onChange={(e) => setExValB(e.target.value)}
            className="px-2 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
          >
            {(catalog[exAxisB] ?? []).map((a) => (
              <option key={a.id} value={a.id}>
                {a.id}
              </option>
            ))}
          </select>
        </div>
        <button
          onClick={handleAdd}
          className="w-full inline-flex items-center justify-center gap-1.5 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] hover:border-blue-500 text-[12.5px] font-semibold cursor-pointer"
        >
          <Plus className="w-4 h-4" />
          {t.builder.btnAddExclude}
        </button>
      </div>
    </div>
  );
};
