import React, { useEffect, useMemo, useRef, useState } from 'react';
import { Check, ChevronDown, Layers, X } from 'lucide-react';
import { useI18n } from '../../i18n';
import { isHarnessParamAxis } from '../../utils/trialFormat';
import {
  formatAxisDisplayName,
  formatCompositeAxisTitle,
} from './axisCompose';

export interface AxisMultiPickerProps {
  /** Currently selected axes (ordered). Empty array represents 'None' when allowEmpty is true. */
  value: string[];
  onChange: (axes: string[]) => void;
  /** Selectable axes in preferred display order. */
  availableAxes: string[];
  /** Axes that vary across the current trial set (highlighted first). */
  varyingAxes?: string[];
  /** Allow an empty ('None') selection, e.g. for Chart Series. */
  allowEmpty?: boolean;
  /** Label shown when value is empty (allowEmpty=true). */
  emptyLabel?: string;
  /** Standalone 1-click axes that replace selection instead of composing (e.g. group_key, outcome_status). */
  standaloneAxes?: string[];
  /** Optional custom axis label formatter. */
  formatAxisName?: (axis: string) => string;
  /** Optional accessible label for the trigger button. */
  ariaLabel?: string;
  /** Popover alignment relative to trigger. */
  align?: 'left' | 'right';
  /** Extra classes for the trigger button. */
  triggerClassName?: string;
}

export const AxisMultiPicker: React.FC<AxisMultiPickerProps> = ({
  value,
  onChange,
  availableAxes,
  varyingAxes = [],
  allowEmpty = false,
  emptyLabel = 'None',
  standaloneAxes = ['group_key'],
  formatAxisName,
  ariaLabel,
  align = 'left',
  triggerClassName = '',
}) => {
  const { t, locale } = useI18n();
  const [open, setOpen] = useState(false);
  const containerRef = useRef<HTMLDivElement | null>(null);

  const selectedSet = useMemo(() => new Set(value), [value]);
  const varyingSet = useMemo(() => new Set(varyingAxes), [varyingAxes]);
  const standaloneSet = useMemo(() => new Set(standaloneAxes), [standaloneAxes]);

  const getLabel = (ax: string): string =>
    formatAxisName ? formatAxisName(ax) : formatAxisDisplayName(ax, locale);

  const { topStandalone, varyingOptions, otherOptions, bottomStandalone } = useMemo(() => {
    const topS: string[] = [];
    const bottomS: string[] = [];
    const varyingOpts: string[] = [];
    const otherOpts: string[] = [];
    const seen = new Set<string>();

    for (const ax of availableAxes) {
      if (!ax || ax === 'none' || seen.has(ax)) continue;
      seen.add(ax);
      if (standaloneSet.has(ax)) {
        if (ax === 'outcome_status') {
          topS.push(ax);
        } else {
          bottomS.push(ax);
        }
      } else if (varyingSet.has(ax)) {
        varyingOpts.push(ax);
      } else {
        otherOpts.push(ax);
      }
    }

    return {
      topStandalone: topS,
      varyingOptions: varyingOpts,
      otherOptions: otherOpts,
      bottomStandalone: bottomS,
    };
  }, [availableAxes, varyingSet, standaloneSet]);

  useEffect(() => {
    if (!open) return;
    const handleOutside = (e: MouseEvent) => {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setOpen(false);
      }
    };
    const handleKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setOpen(false);
    };
    document.addEventListener('mousedown', handleOutside);
    document.addEventListener('keydown', handleKeyDown);
    return () => {
      document.removeEventListener('mousedown', handleOutside);
      document.removeEventListener('keydown', handleKeyDown);
    };
  }, [open]);

  const toggleRegularAxis = (ax: string) => {
    const hasStandaloneActive = value.some((v) => standaloneSet.has(v));
    if (hasStandaloneActive) {
      onChange([ax]);
      return;
    }

    if (selectedSet.has(ax)) {
      if (!allowEmpty && value.length <= 1) return;
      onChange(value.filter((v) => v !== ax));
    } else {
      onChange([...value, ax]);
    }
  };

  const selectStandaloneAxis = (ax: string) => {
    onChange([ax]);
    setOpen(false);
  };

  const handleClear = () => {
    if (!allowEmpty) return;
    onChange([]);
    setOpen(false);
  };

  const removePill = (ax: string) => {
    if (!allowEmpty && value.length <= 1) return;
    onChange(value.filter((v) => v !== ax));
  };

  const isComposed = value.length >= 2;
  const isEmpty = value.length === 0;

  const triggerText = isEmpty
    ? emptyLabel
    : formatCompositeAxisTitle(value, locale, { customFormatter: getLabel });

  const renderRegularOption = (ax: string) => {
    const checked = selectedSet.has(ax);
    const isOnlySelected = checked && !allowEmpty && value.length <= 1;
    const display = getLabel(ax);
    const showRawKey =
      display.toLowerCase() !== ax.toLowerCase() && !isHarnessParamAxis(ax);

    return (
      <button
        key={ax}
        type="button"
        role="option"
        aria-selected={checked}
        title={isOnlySelected ? t.analytics.axisPickerKeepOneHint : ax}
        onClick={() => toggleRegularAxis(ax)}
        className={`w-full text-left px-2.5 py-1.5 rounded-md flex items-center gap-2 transition text-[12px] ${
          checked
            ? 'bg-blue-50/75 dark:bg-blue-950/40 text-[var(--pb-text)]'
            : 'hover:bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)]'
        } ${isOnlySelected ? 'cursor-default' : 'cursor-pointer'}`}
      >
        <span
          className={`w-3.5 h-3.5 rounded border flex items-center justify-center shrink-0 transition ${
            checked
              ? isOnlySelected
                ? 'bg-blue-600/70 border-blue-600/70 text-white'
                : 'bg-blue-600 border-blue-600 text-white'
              : 'border-[var(--pb-border-strong)] bg-[var(--pb-surface)]'
          }`}
        >
          {checked && <Check className="w-2.5 h-2.5 stroke-[2.75]" />}
        </span>
        <span className="truncate font-medium flex-1">{display}</span>
        {showRawKey && (
          <span className="font-mono text-[10.5px] text-[var(--pb-text-muted)] shrink-0">
            {ax}
          </span>
        )}
      </button>
    );
  };

  const renderStandaloneOption = (ax: string) => {
    const active = value.length === 1 && value[0] === ax;
    const display = getLabel(ax);
    return (
      <button
        key={ax}
        type="button"
        role="option"
        aria-selected={active}
        onClick={() => selectStandaloneAxis(ax)}
        className={`w-full text-left px-2.5 py-1.5 rounded-md flex items-center gap-2 transition text-[12px] cursor-pointer ${
          active
            ? 'bg-blue-50/75 dark:bg-blue-950/40 text-blue-700 dark:text-blue-300 font-semibold'
            : 'hover:bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)]'
        }`}
      >
        <span
          className={`w-3.5 h-3.5 rounded-full border flex items-center justify-center shrink-0 ${
            active
              ? 'border-blue-600 bg-blue-600'
              : 'border-[var(--pb-border-strong)] bg-[var(--pb-surface)]'
          }`}
        >
          {active && <span className="w-1.5 h-1.5 rounded-full bg-white" />}
        </span>
        <span className="truncate flex-1">{display}</span>
      </button>
    );
  };

  return (
    <div className="relative inline-block" ref={containerRef}>
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-label={ariaLabel}
        title={triggerText}
        className={`inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-md border text-[12px] transition cursor-pointer max-w-[260px] ${
          isComposed
            ? 'border-blue-300 dark:border-blue-700 bg-blue-50/80 dark:bg-blue-950/50 text-blue-700 dark:text-blue-300 font-semibold'
            : isEmpty
              ? 'border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[var(--pb-text-muted)] hover:border-blue-400'
              : 'border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[var(--pb-text)] font-medium hover:border-blue-400'
        } ${triggerClassName}`}
      >
        {isComposed && <Layers className="w-3.5 h-3.5 shrink-0" />}
        <span className="truncate">{triggerText}</span>
        <ChevronDown
          className={`w-3.5 h-3.5 shrink-0 text-[var(--pb-text-muted)] transition-transform ${
            open ? 'rotate-180' : ''
          }`}
        />
      </button>

      {open && (
        <div
          className={`absolute ${
            align === 'right' ? 'right-0' : 'left-0'
          } mt-1.5 w-[272px] max-w-[calc(100vw-2rem)] rounded-xl border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] shadow-xl z-40 overflow-hidden`}
        >
          {/* Active Composition Strip */}
          {value.length > 0 && (
            <div className="px-2.5 py-2 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)] space-y-1.5">
              <div className="flex items-center justify-between gap-2 text-[10.5px] text-[var(--pb-text-muted)]">
                <span className="truncate">{t.analytics.axisPickerMultiHint}</span>
                {allowEmpty && (
                  <button
                    type="button"
                    onClick={handleClear}
                    className="font-semibold text-blue-600 dark:text-blue-400 hover:underline shrink-0 cursor-pointer"
                  >
                    {t.analytics.axisPickerClear}
                  </button>
                )}
              </div>
              <div className="flex flex-wrap items-center gap-1">
                {value.map((ax, idx) => {
                  const canRemove = allowEmpty || value.length > 1;
                  return (
                    <React.Fragment key={ax}>
                      {idx > 0 && (
                        <span className="text-[11px] font-semibold text-[var(--pb-text-muted)]">
                          ×
                        </span>
                      )}
                      <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md bg-blue-100/80 dark:bg-blue-950/70 text-blue-700 dark:text-blue-300 border border-blue-200 dark:border-blue-800 text-[11px] font-semibold max-w-full">
                        <span className="truncate max-w-[140px]">{getLabel(ax)}</span>
                        {canRemove && (
                          <button
                            type="button"
                            onClick={() => removePill(ax)}
                            className="hover:text-blue-900 dark:hover:text-white cursor-pointer shrink-0"
                            aria-label={`Remove ${getLabel(ax)}`}
                          >
                            <X className="w-3 h-3" />
                          </button>
                        )}
                      </span>
                    </React.Fragment>
                  );
                })}
              </div>
            </div>
          )}

          {/* Options List */}
          <div
            role="listbox"
            aria-multiselectable="true"
            className="max-h-[280px] overflow-y-auto p-1.5 space-y-1"
          >
            {allowEmpty && (
              <button
                type="button"
                role="option"
                aria-selected={isEmpty}
                onClick={handleClear}
                className={`w-full text-left px-2.5 py-1.5 rounded-md flex items-center gap-2 transition text-[12px] cursor-pointer ${
                  isEmpty
                    ? 'bg-blue-50/75 dark:bg-blue-950/40 text-blue-700 dark:text-blue-300 font-semibold'
                    : 'hover:bg-[var(--pb-surface-2)] text-[var(--pb-text-muted)]'
                }`}
              >
                <span
                  className={`w-3.5 h-3.5 rounded-full border flex items-center justify-center shrink-0 ${
                    isEmpty
                      ? 'border-blue-600 bg-blue-600'
                      : 'border-[var(--pb-border-strong)] bg-[var(--pb-surface)]'
                  }`}
                >
                  {isEmpty && <span className="w-1.5 h-1.5 rounded-full bg-white" />}
                </span>
                <span className="truncate flex-1">{emptyLabel}</span>
              </button>
            )}

            {topStandalone.length > 0 && (
              <div className="space-y-0.5">
                {topStandalone.map(renderStandaloneOption)}
              </div>
            )}

            {varyingOptions.length > 0 && (
              <div className="space-y-0.5 pt-0.5">
                <div className="px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-[var(--pb-text-muted)]">
                  {t.analytics.axisPickerVarying}
                </div>
                {varyingOptions.map(renderRegularOption)}
              </div>
            )}

            {otherOptions.length > 0 && (
              <div
                className={`space-y-0.5 ${
                  varyingOptions.length > 0 || topStandalone.length > 0 || allowEmpty
                    ? 'pt-1.5 mt-1 border-t border-[var(--pb-border)]'
                    : ''
                }`}
              >
                <div className="px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-[var(--pb-text-muted)]">
                  {t.analytics.axisPickerOther}
                </div>
                {otherOptions.map(renderRegularOption)}
              </div>
            )}

            {bottomStandalone.length > 0 && (
              <div className="space-y-0.5 pt-1.5 mt-1 border-t border-[var(--pb-border)]">
                <div className="px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-[var(--pb-text-muted)]">
                  {t.analytics.axisPickerStandalone}
                </div>
                {bottomStandalone.map(renderStandaloneOption)}
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  );
};
