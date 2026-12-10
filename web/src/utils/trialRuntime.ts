import type { Trial, TrialRuntimeState } from '../types/prism';

function pickNumber(primary: unknown, fallback: unknown): number | undefined {
  if (typeof primary === 'number' && Number.isFinite(primary)) return primary;
  if (typeof fallback === 'number' && Number.isFinite(fallback)) return fallback;
  return undefined;
}

function pickString(primary: unknown, fallback: unknown): string | undefined {
  if (typeof primary === 'string' && primary.length > 0) return primary;
  if (typeof fallback === 'string' && fallback.length > 0) return fallback;
  return undefined;
}

/**
 * Extracts typed runtime/preemption state from a Trial.
 * Reads first-class `trial.runtime` first, transparently falling back to
 * legacy `trial.extra` keys for historical SQLite records.
 */
export function getTrialRuntime(trial: Trial): TrialRuntimeState {
  const rt = trial.runtime;
  const ex = trial.extra;

  const pause_count = pickNumber(rt?.pause_count, ex?.pause_count);
  const cold_swap_count = pickNumber(rt?.cold_swap_count, ex?.cold_swap_count);
  const swap_mode = pickString(rt?.swap_mode, ex?.swap_mode);
  const paused_reason = pickString(rt?.paused_reason, ex?.paused_reason);
  const frozen_memory_mb = pickNumber(rt?.frozen_memory_mb, ex?.frozen_memory_mb);
  const slice_started_at = pickString(rt?.slice_started_at, ex?.slice_started_at);
  const mode_b_checkpoint_image = pickString(
    rt?.mode_b_checkpoint_image,
    ex?.mode_b_checkpoint_image
  );
  const auto_retry_count = pickNumber(rt?.auto_retry_count, ex?.auto_retry_count);
  const termination_reason = pickString(rt?.termination_reason, ex?.termination_reason);

  const out: TrialRuntimeState = {};
  if (pause_count !== undefined) out.pause_count = pause_count;
  if (cold_swap_count !== undefined) out.cold_swap_count = cold_swap_count;
  if (swap_mode !== undefined) out.swap_mode = swap_mode;
  if (paused_reason !== undefined) out.paused_reason = paused_reason;
  if (frozen_memory_mb !== undefined) out.frozen_memory_mb = frozen_memory_mb;
  if (slice_started_at !== undefined) out.slice_started_at = slice_started_at;
  if (mode_b_checkpoint_image !== undefined) {
    out.mode_b_checkpoint_image = mode_b_checkpoint_image;
  }
  if (auto_retry_count !== undefined) out.auto_retry_count = auto_retry_count;
  if (termination_reason !== undefined) out.termination_reason = termination_reason;
  return out;
}
