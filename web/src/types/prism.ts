export type DockKind =
  | 'model'
  | 'harness'
  | 'prompt'
  | 'context'
  | 'toolset'
  | 'net_profile'
  | 'benchmark';

export type ExclusiveDockKind = 'model' | 'harness' | 'net_profile' | 'benchmark';
export type ComposableDockKind = 'toolset' | 'context' | 'prompt';

export const EXCLUSIVE_DOCKS: ExclusiveDockKind[] = [
  'model',
  'harness',
  'net_profile',
  'benchmark',
];

export const COMPOSABLE_DOCKS: ComposableDockKind[] = ['toolset', 'context', 'prompt'];

export function isComposableDock(kind: DockKind): kind is ComposableDockKind {
  return kind === 'toolset' || kind === 'context' || kind === 'prompt';
}

export type ThemeMode = 'dark' | 'light';
export type NavView = 'overview' | 'catalog' | 'builder' | 'monitor' | 'analytics';
export type RunMode = 'docker' | 'dry_run';

export interface AssetEnvelope {
  id: string;
  kind: DockKind;
  name: string;
  description?: string;
  tags?: string[];
  spec?: Record<string, unknown>;
  source_path?: string;
  sha256?: string;
  updated_at?: string;
  extra?: Record<string, unknown>;
}

export interface HarnessModelSlot {
  slot: string;
  label: string;
  env_var: string;
  required?: boolean;
  fallback_slot?: string;
}

export type NetMode = 'offline' | 'filtered_egress' | 'full';

export interface NetSwitches {
  domain_url_filter: boolean;
  time_cutoff: boolean;
  content_guard: boolean;
  snapshot_cache: boolean;
}

export interface BudgetConfig {
  max_turns: number;
  max_tokens: number;
  max_cost_usd: number;
  wall_timeout_sec: number;
}

export type ExcludeRule = Partial<Record<DockKind, string>>;

export interface ComposableVariant {
  id: string;
  name: string;
  items: string[];
}

export interface ComposableDockConfig {
  mode: 'mount_ablate' | 'variants';
  mount: string[];
  ablate: string[];
  variants: ComposableVariant[];
}

export interface ExperimentConfig {
  version: string;
  name: string;
  description: string;
  repeats: number;
  concurrency: number;
  budget: BudgetConfig;
  model_mode?: 'uniform' | 'by_slot';
  model_slots?: Record<string, string[]>;
  net_modules?: NetSwitches;
  sweep: Record<ExclusiveDockKind, string[]>;
  compose: Record<ComposableDockKind, ComposableDockConfig>;
  exclude: ExcludeRule[];
}

export interface SlotFactorInfo {
  slot: string;
  label: string;
  factor: number;
  inheritsPrimary: boolean;
}

export interface FormulaFactor {
  kind: DockKind;
  isComposable: boolean;
  factor: number;
  mode?: 'mount_ablate' | 'variants' | 'uniform' | 'by_slot';
  selectedCount: number;
  mountCount: number;
  ablateCount: number;
  variantCount: number;
  slotFactors?: SlotFactorInfo[];
}

export interface CompiledTrial {
  trial_id: string;
  group_key: string;
  repeat_index: number;
  axes: Record<DockKind, string>;
  mounted: Record<ComposableDockKind, string[]>;
  model_slots?: Record<string, string>;
  model_slot_digests?: Record<string, string>;
  resolved_digests: Record<DockKind, string>;
  budget: BudgetConfig;
}

export interface ManifestLock {
  lock_version: string;
  lock_sha256: string;
  compiled_at: string;
  experiment_name: string;
  cartesian_total: number;
  excluded_count: number;
  trial_count: number;
  estimated_max_cost_usd: number;
  formula_factors: FormulaFactor[];
  resolved_asset_digests: Record<string, string>;
  trials: CompiledTrial[];
  warnings: string[];
}

export interface Reward {
  passed: boolean;
  score: number;
  status?: string;
  breakdown?: Record<string, number>;
  verifier_output?: string;
  graded_at?: string;
}

export type DisplayTrialStatus =
  | 'pending'
  | 'running'
  | 'grading'
  | 'passed'
  | 'failed'
  | 'abandoned'
  | 'cancelled';

export interface Trial {
  id: string;
  job_id: string;
  lock_trial_id?: string;
  group_key: string;
  repeat_index: number;
  status: string; // pending | running | grading | completed | failed | cancelled
  axes: Record<string, string>;
  mounted?: Record<string, string[]>;
  model_slots?: Record<string, string>;
  resolved_digests?: Record<string, string>;
  budget?: Partial<BudgetConfig>;
  reward?: Reward | null;
  turns: number;
  input_tokens: number;
  output_tokens: number;
  cached_tokens: number;
  cost_usd: number;
  duration_ms: number;
  tool_calls: number;
  net_requests: number;
  post_search_abandoned: boolean;
  artifact_dir?: string;
  started_at?: string | null;
  finished_at?: string | null;
  error?: string;
}

export interface Job {
  id: string;
  name: string;
  description?: string;
  status: string; // pending | running | completed | failed | cancelled
  mode: string; // docker | dry_run
  manifest_digest: string;
  experiment_yaml?: string;
  total_trials: number;
  completed_trials: number;
  passed_trials: number;
  failed_trials: number;
  total_cost_usd: number;
  total_input_tokens: number;
  total_output_tokens: number;
  created_at: string;
  started_at?: string | null;
  finished_at?: string | null;
  error?: string;
  trials?: Trial[];
}

export interface ToolCallSummary {
  id: string;
  name: string;
  arguments_preview?: string;
}

export interface TraceEvent {
  seq: number;
  ts: string;
  offset_ms?: number;
  trial_id: string;
  stream: 'llm' | 'tool' | 'net' | string;
  duration_ms: number;

  // LLM fields
  turn?: number;
  request_id?: string;
  client_protocol?: string;
  upstream_protocol?: string;
  model?: string;
  upstream_model?: string;
  is_auxiliary?: boolean;
  prompt_mutations?: string[];
  stripped_tools?: string[];
  ttft_ms?: number;
  input_tokens?: number;
  output_tokens?: number;
  cached_tokens?: number;
  cost_usd?: number;
  stop_reason?: string;
  status_code?: number;
  budget_tripped?: string;
  request_preview?: Record<string, unknown>;
  response_preview?: Record<string, unknown>;
  tool_calls?: ToolCallSummary[];
  error?: string;

  // Tool fields
  pod?: string;
  cmd?: string;
  args?: string[];
  cold_start_ms?: number;
  exit_code?: number | null;
  timed_out?: boolean;
  self_healed?: boolean;
  stdout_preview?: string;
  stderr_preview?: string;

  // Net fields
  mode?: string;
  method?: string;
  url?: string;
  domain?: string;
  query?: string;
  action?: string;
  cache_hit?: boolean;
  bytes?: number;

  extra?: Record<string, unknown>;
}

export interface LiveTickerEvent {
  id: string;
  ts: string;
  trial_id: string;
  stream: 'llm' | 'tool' | 'net' | 'system';
  summary: string;
  badge?: string;
  tone?: 'neutral' | 'good' | 'warn' | 'danger';
}
