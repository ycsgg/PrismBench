import React, { useEffect, useState } from 'react';

interface NumericInputProps {
  value: number;
  onChange: (value: number) => void;
  min?: number;
  max?: number;
  allowFloat?: boolean;
  zeroMeansUnlimited?: boolean;
  unlimitedLabel?: string;
  placeholder?: string;
  className?: string;
  ariaLabel?: string;
}

/**
 * Ergonomic numeric input that keeps a local string draft while focused so users can
 * freely backspace to empty and type new values without mid-edit snap-back.
 */
export const NumericInput: React.FC<NumericInputProps> = ({
  value,
  onChange,
  min = 0,
  max,
  allowFloat = false,
  zeroMeansUnlimited = false,
  unlimitedLabel = 'Unlimited',
  placeholder,
  className = '',
  ariaLabel,
}) => {
  const [focused, setFocused] = useState(false);
  const [draft, setDraft] = useState<string>(() => String(value));

  useEffect(() => {
    if (!focused) {
      setDraft(String(value));
    }
  }, [value, focused]);

  const clampValue = (num: number): number => {
    let next = allowFloat ? num : Math.trunc(num);
    if (next < min) next = min;
    if (max !== undefined && next > max) next = max;
    return next;
  };

  const handleChange = (e: React.ChangeEvent<HTMLInputElement>) => {
    const raw = e.target.value;
    const pattern = allowFloat ? /^\d*\.?\d*$/ : /^\d*$/;
    if (!pattern.test(raw)) return;

    setDraft(raw);

    if (raw === '' || raw === '.' || raw.endsWith('.')) {
      return;
    }

    const parsed = allowFloat ? Number.parseFloat(raw) : Number.parseInt(raw, 10);
    if (Number.isNaN(parsed)) return;

    if (parsed >= min && (max === undefined || parsed <= max)) {
      onChange(parsed);
    }
  };

  const handleBlur = () => {
    setFocused(false);
    const trimmed = draft.trim();
    if (trimmed === '' || trimmed === '.') {
      const fallback = zeroMeansUnlimited || min === 0 ? 0 : min;
      setDraft(String(fallback));
      if (fallback !== value) onChange(fallback);
      return;
    }
    const parsed = allowFloat ? Number.parseFloat(trimmed) : Number.parseInt(trimmed, 10);
    if (Number.isNaN(parsed)) {
      setDraft(String(value));
      return;
    }
    const normalized = clampValue(parsed);
    setDraft(String(normalized));
    if (normalized !== value) onChange(normalized);
  };

  const showUnlimitedPill =
    zeroMeansUnlimited &&
    value === 0 &&
    (!focused || draft === '0' || draft === '');

  return (
    <div className="relative flex items-center">
      <input
        type="text"
        inputMode={allowFloat ? 'decimal' : 'numeric'}
        aria-label={ariaLabel}
        value={draft}
        placeholder={placeholder}
        onFocus={() => setFocused(true)}
        onBlur={handleBlur}
        onChange={handleChange}
        className={`w-full rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[13px] tabular-nums text-[var(--pb-text)] focus:outline-none focus:border-blue-600 ${
          showUnlimitedPill ? 'pl-2.5 pr-16' : 'px-2.5'
        } py-1.5 ${className}`}
      />
      {showUnlimitedPill && (
        <span className="pointer-events-none absolute right-2 px-1.5 py-0.5 rounded text-[10.5px] font-semibold bg-emerald-50 dark:bg-emerald-950/70 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800 leading-none">
          {unlimitedLabel}
        </span>
      )}
    </div>
  );
};

interface RequiredNumericInputProps {
  value: number | null;
  onChange: (value: number | null) => void;
  min?: number;
  max?: number;
  zeroMeansUnlimited?: boolean;
  unlimitedLabel?: string;
  placeholder?: string;
  invalid?: boolean;
  inputRef?: React.Ref<HTMLInputElement>;
  className?: string;
  ariaLabel?: string;
}

/**
 * Numeric input for required integer fields that intentionally start empty (`null`)
 * and stay empty on blur rather than silently filling a default value.
 */
export const RequiredNumericInput: React.FC<RequiredNumericInputProps> = ({
  value,
  onChange,
  min = 0,
  max,
  zeroMeansUnlimited = false,
  unlimitedLabel = 'Unlimited',
  placeholder,
  invalid = false,
  inputRef,
  className = '',
  ariaLabel,
}) => {
  const [focused, setFocused] = useState(false);
  const [draft, setDraft] = useState<string>(() => (value === null ? '' : String(value)));

  useEffect(() => {
    if (!focused) {
      setDraft(value === null ? '' : String(value));
    }
  }, [value, focused]);

  const clampValue = (num: number): number => {
    let next = Math.trunc(num);
    if (next < min) next = min;
    if (max !== undefined && next > max) next = max;
    return next;
  };

  const handleChange = (e: React.ChangeEvent<HTMLInputElement>) => {
    const raw = e.target.value;
    if (!/^\d*$/.test(raw)) return;

    setDraft(raw);
    if (raw === '') {
      onChange(null);
      return;
    }

    const parsed = Number.parseInt(raw, 10);
    if (Number.isNaN(parsed)) return;

    if (parsed >= min && (max === undefined || parsed <= max)) {
      onChange(parsed);
    } else if (parsed < min) {
      onChange(null);
    }
  };

  const handleBlur = () => {
    setFocused(false);
    const trimmed = draft.trim();
    if (trimmed === '') {
      setDraft('');
      if (value !== null) onChange(null);
      return;
    }
    const parsed = Number.parseInt(trimmed, 10);
    if (Number.isNaN(parsed)) {
      setDraft(value === null ? '' : String(value));
      return;
    }
    const normalized = clampValue(parsed);
    setDraft(String(normalized));
    if (normalized !== value) onChange(normalized);
  };

  const showUnlimitedPill =
    zeroMeansUnlimited && value === 0 && draft.trim() === '0';

  return (
    <div className="relative flex items-center">
      <input
        ref={inputRef}
        type="text"
        inputMode="numeric"
        aria-label={ariaLabel}
        value={draft}
        placeholder={placeholder}
        onFocus={() => setFocused(true)}
        onBlur={handleBlur}
        onChange={handleChange}
        className={`w-full rounded-md border bg-[var(--pb-surface-2)] font-mono text-[13px] tabular-nums text-[var(--pb-text)] focus:outline-none ${
          invalid
            ? 'border-rose-500 dark:border-rose-500 focus:border-rose-600'
            : 'border-[var(--pb-border-strong)] focus:border-blue-600'
        } ${showUnlimitedPill ? 'pl-2.5 pr-16' : 'px-2.5'} py-1.5 ${className}`}
      />
      {showUnlimitedPill && (
        <span className="pointer-events-none absolute right-2 px-1.5 py-0.5 rounded text-[10.5px] font-semibold bg-emerald-50 dark:bg-emerald-950/70 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800 leading-none">
          {unlimitedLabel}
        </span>
      )}
    </div>
  );
};
