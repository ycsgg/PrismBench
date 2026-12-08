import React from 'react';
import { Check, Layers } from 'lucide-react';
import type { DockKind } from '../types/prism';
import { DOCK_META, makeIsoSerial } from '../data/dockMeta';

export type ContainerVariant = 'deck-slot' | 'yard-card' | 'stacked';
export type SelectionState = 'unselected' | 'mounted' | 'ablated';

export interface ContainerBlockProps {
  kind: DockKind;
  id: string;
  name: string;
  subtitle?: string;
  sha256?: string;
  statusLabel?: string;
  statusTone?: 'spectral' | 'good' | 'warn' | 'danger' | 'neutral';
  badges?: { label: string; tone?: 'spectral' | 'good' | 'warn' | 'danger' | 'neutral' }[];
  variant?: ContainerVariant;
  selected?: boolean;
  selectionState?: SelectionState;
  selectable?: boolean;
  locked?: boolean;
  stackCount?: number;
  countLabel?: string;
  onClick?: () => void;
  rightSlot?: React.ReactNode;
  footerSlot?: React.ReactNode;
  className?: string;
}

const TONE_CLASSES: Record<string, string> = {
  good: 'bg-emerald-50 text-emerald-700 dark:bg-emerald-950/50 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800',
  warn: 'bg-amber-50 text-amber-800 dark:bg-amber-950/50 dark:text-amber-300 border-amber-200 dark:border-amber-800',
  danger: 'bg-rose-50 text-rose-700 dark:bg-rose-950/50 dark:text-rose-300 border-rose-200 dark:border-rose-800',
  neutral: 'bg-slate-100 text-slate-600 dark:bg-slate-800 dark:text-slate-300 border-slate-200 dark:border-slate-700',
};

export const ContainerBlock: React.FC<ContainerBlockProps> = ({
  kind,
  id,
  name,
  subtitle,
  sha256,
  statusLabel,
  statusTone = 'spectral',
  badges = [],
  variant = 'yard-card',
  selected = false,
  selectionState,
  selectable = false,
  locked = false,
  stackCount = 1,
  countLabel,
  onClick,
  rightSlot,
  footerSlot,
  className = '',
}) => {
  const meta = DOCK_META[kind];
  const serial = makeIsoSerial(kind, id, sha256);
  const shortSha = sha256 ? sha256.replace('sha256:', '').slice(0, 7) : id.slice(0, 7);
  const isCompact = variant === 'deck-slot';
  const showCountPill = Boolean(countLabel) || stackCount > 1;

  const effectiveState: SelectionState =
    selectionState ?? (selected ? 'mounted' : 'unselected');
  const isSelected = effectiveState !== 'unselected';
  const isAblated = effectiveState === 'ablated';

  // 3 unmistakable visual states with per-Dock color accents:
  // - unselected: crisp white card + neutral border + faded Dock left stripe
  // - mounted: soft Dock pastel fill + solid Dock border + solid colored ✓ badge
  // - ablated: soft Dock pastel fill + dashed 2px Dock border + ± badge
  const surfaceClasses = isAblated
    ? `${meta.selectedSurfaceClass} border-dashed border-2`
    : isSelected
      ? meta.selectedSurfaceClass
      : locked
        ? meta.lockedSurfaceClass
        : 'bg-white dark:bg-[#111827] border-slate-200 dark:border-slate-700';

  const leftBarColor = selectable && !isSelected ? `${meta.hex}40` : meta.hex;
  const cornerColor = isSelected || locked ? meta.hex : 'var(--pb-corner)';

  const isSolidSelectedBadge = isSelected && selectable && !isAblated;
  const statusPillClass = isSolidSelectedBadge
    ? 'text-white border border-transparent'
    : isAblated
      ? 'bg-white/95 dark:bg-slate-900 font-bold border-dashed border'
      : statusTone === 'spectral'
        ? meta.badgeClass
        : `border ${TONE_CLASSES[statusTone] ?? TONE_CLASSES.neutral}`;

  return (
    <div
      role={onClick ? 'button' : undefined}
      tabIndex={onClick ? 0 : undefined}
      onClick={onClick}
      onKeyDown={
        onClick
          ? (e) => {
              if (e.key === 'Enter' || e.key === ' ') {
                e.preventDefault();
                onClick();
              }
            }
          : undefined
      }
      className={[
        'relative overflow-hidden rounded-lg border transition-colors select-none container-ribs',
        surfaceClasses,
        onClick
          ? isSelected
            ? 'cursor-pointer'
            : 'cursor-pointer hover:border-slate-400 dark:hover:border-slate-500 hover:bg-slate-50/70 dark:hover:bg-slate-800/50'
          : '',
        className,
      ].join(' ')}
    >
      {/* Left Per-Dock Accent Bar */}
      <div
        className="absolute left-0 top-0 bottom-0 w-1.5 transition-colors"
        style={{ backgroundColor: leftBarColor }}
      />

      {/* Subtle Blueprint Corner Ticks */}
      <span
        style={{ borderColor: cornerColor }}
        className="pointer-events-none absolute top-1.5 right-1.5 w-2 h-2 border-t border-r"
      />
      <span
        style={{ borderColor: cornerColor }}
        className="pointer-events-none absolute bottom-1.5 right-1.5 w-2 h-2 border-b border-r"
      />

      {/* Card Body */}
      <div className={isCompact ? 'pl-4 pr-3.5 py-3' : 'pl-5 pr-4 py-3.5'}>
        {/* Header Strip */}
        <div className="flex flex-wrap items-center justify-between gap-2 mb-1.5">
          <div className="flex items-center gap-2 min-w-0">
            <span
              className={`font-mono text-[11px] font-semibold tracking-wider uppercase px-1.5 py-0.5 rounded border ${
                isSelected || locked
                  ? meta.badgeClass
                  : 'bg-slate-100 dark:bg-slate-800 border-slate-200 dark:border-slate-700 text-slate-600 dark:text-slate-300'
              }`}
            >
              {serial}
            </span>
            <span className="font-mono text-[11px] text-[var(--pb-text-muted)] tabular-nums truncate">
              #{shortSha}
            </span>
          </div>

          <div className="flex items-center gap-1.5 shrink-0">
            {showCountPill && (
              <span
                className="inline-flex items-center gap-1 font-mono text-[11px] font-semibold px-2 py-0.5 rounded text-white tabular-nums"
                style={{ backgroundColor: meta.hex }}
              >
                <Layers className="w-3 h-3" />
                {countLabel ?? `×${stackCount}`}
              </span>
            )}
            {statusLabel && (
              <span
                style={
                  isSolidSelectedBadge
                    ? { backgroundColor: meta.hex }
                    : isAblated
                      ? { color: meta.hex, borderColor: meta.hex }
                      : undefined
                }
                className={`inline-flex items-center gap-1 text-[11.5px] font-semibold px-2 py-0.5 rounded ${statusPillClass}`}
              >
                {isSolidSelectedBadge && <Check className="w-3 h-3 stroke-[2.8]" />}
                {statusLabel}
              </span>
            )}
            {selectable && !statusLabel && (
              <span
                style={
                  isSelected ? { backgroundColor: meta.hex, borderColor: meta.hex } : undefined
                }
                className={`inline-flex items-center justify-center w-5 h-5 rounded border transition-colors ${
                  isSelected
                    ? 'text-white'
                    : 'bg-white dark:bg-slate-900 border-slate-300 dark:border-slate-600'
                }`}
              >
                {isSelected && <Check className="w-3.5 h-3.5 stroke-[2.8]" />}
              </span>
            )}
            {rightSlot}
          </div>
        </div>

        {/* Title & Subtitle */}
        <div className="min-w-0">
          <div className="text-[14px] font-semibold tracking-tight leading-snug break-words text-[var(--pb-text)]">
            {name}
          </div>
          {subtitle && (
            <div
              className={`text-[12.5px] mt-1 leading-relaxed break-words ${
                isSelected ? 'text-slate-700 dark:text-slate-200' : 'text-[var(--pb-text-muted)]'
              }`}
            >
              {subtitle}
            </div>
          )}
        </div>

        {/* Spec Badges */}
        {badges.length > 0 && (
          <div className="flex flex-wrap gap-1.5 mt-2.5">
            {badges.map((b, idx) => (
              <span
                key={`${b.label}-${idx}`}
                className={`font-mono text-[11px] px-2 py-0.5 rounded border ${
                  isSelected
                    ? 'bg-white/85 dark:bg-slate-900/75 text-slate-700 dark:text-slate-200 border-slate-300/80 dark:border-slate-600'
                    : b.tone === 'spectral'
                      ? meta.badgeClass
                      : TONE_CLASSES[b.tone ?? 'neutral'] ?? TONE_CLASSES.neutral
                }`}
              >
                {b.label}
              </span>
            ))}
          </div>
        )}

        {footerSlot && (
          <div
            className="mt-3 pt-2.5 border-t border-slate-200/80 dark:border-slate-700/80"
            onClick={(e) => e.stopPropagation()}
          >
            {footerSlot}
          </div>
        )}
      </div>
    </div>
  );
};
