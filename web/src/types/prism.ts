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

export type ApiMode = 'mock' | 'live';
export type ThemeMode = 'dark' | 'light';

export type NavView = 'overview' | 'catalog' | 'builder' | 'monitor' | 'analytics';

export interface AssetEnvelope<TSpec = Record<string, unknown>> {
  id: string;
  kind: DockKind;
  name: string;
  description: string;
  tags: string[];
  spec: TSpec;
  source_path: string;
  sha256: string;
  updated_at: string;
}

export interface ModelSpec {
  provider: string;
  upstream_model: string;
  upstream_protocol: 'openai_chat' | 'openai_responses' | 'anthropic_messages';
  context_window: number;
  price_input_per_1m: number;
  price_output_per_1m: number;
  price_cached_per_1m: number;
  stripped_cloud_tools: string[];
  supports_prompt_caching: boolean;
  role_map?: Record<string, string>;
}

export interface HarnessModelSlot {
  slot: string;
  labelZh: string;
  labelEn: string;
  env_var: string;
  required?: boolean;
}

export interface HarnessSpec {
  image: string;
  type: 'blackbox' | 'open_source';
  client_protocol: 'anthropic_messages' | 'openai_chat' | 'openai_responses';
  model_slots: HarnessModelSlot[];
  model_binding: {
    base_url_env: string;
    api_key_env: string;
  };
  context_projection: {
    instructions_file: string;
    skills_dir: string;
    mcp_config_path: string;
  };
  toolbus_attach: string;
  invoke_cmd: string;
}

export type PromptStrategy = 'append' | 'prepend' | 'patch' | 'replace' | 'instruction_append';

export interface PromptSpec {
  strategy: PromptStrategy;
  target_layer: 'gateway_system' | 'gateway_first_user' | 'context_file';
  auxiliary_request_filter: boolean;
  prefix_cache_protected: boolean;
  blackbox_safe: boolean;
  regex_pattern?: string;
  content: string;
}

export interface ContextSpec {
  discovery_mode: 'none' | 'catalog_hint' | 'skill' | 'mcp_schema';
  has_preloaded_corpus: boolean;
  mount_path: string;
  files: { path: string; size: string; summary: string }[];
  ablation_note: string;
}

export interface ToolPodNode {
  id: string;
  name: string;
  image: string;
  pool: 'shared' | 'exclusive';
  lazy_cold_start: boolean;
  cold_start_ms_est: number;
  offline_locked: boolean;
  readonly_rootfs: boolean;
  exposure: 'cli' | 'mcp' | 'both';
  active_mode: 'cli' | 'mcp';
  commands: string[];
  role: 'compute' | 'stateful' | 'mcp_server' | 'benchpod';
}

export interface ToolsetSpec {
  broker_socket: string;
  default_timeout_sec: number;
  pods: ToolPodNode[];
}

export type NetMode = 'offline' | 'filtered_egress' | 'full';

export interface NetSwitches {
  domain_url_filter: boolean;
  time_cutoff: boolean;
  content_guard: boolean;
  snapshot_cache: boolean;
}

export interface NetProfileSpec {
  mode: NetMode;
  switches: NetSwitches;
  blocked_domains: string[];
  cutoff_date?: string;
  content_guard_mode: 'silent_drop' | 'disabled';
  vcr_cassette_id?: string;
  audit_enabled: boolean;
}

export interface BenchmarkSpec {
  harbor_format: true;
  category: string;
  difficulty: 'easy' | 'medium' | 'hard';
  cve_id?: string;
  benchpod_image: string;
  target_services: string[];
  spoiler_guard_fingerprints: string[];
  task_toml: string;
  instruction_md: string;
  solve_sh: string;
  oracle_expected_sec: number;
}

export type AnyAsset =
  | AssetEnvelope<ModelSpec>
  | AssetEnvelope<HarnessSpec>
  | AssetEnvelope<PromptSpec>
  | AssetEnvelope<ContextSpec>
  | AssetEnvelope<ToolsetSpec>
  | AssetEnvelope<NetProfileSpec>
  | AssetEnvelope<BenchmarkSpec>;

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
  sweep: Record<ExclusiveDockKind, string[]>;
  compose: Record<ComposableDockKind, ComposableDockConfig>;
  exclude: ExcludeRule[];
}

export interface SlotFactorInfo {
  slot: string;
  labelZh: string;
  labelEn: string;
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
  ablation_group?: string;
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

export type TrialStatus =
  | 'queued'
  | 'running'
  | 'passed'
  | 'failed'
  | 'abandoned'
  | 'budget_tripped'
  | 'canceled';

export interface Trial {
  trial_id: string;
  job_id: string;
  ablation_group: string;
  group_label: string;
  repeat_index: number;
  axes: Record<DockKind, string>;
  status: TrialStatus;
  reward: number | null;
  turns: number;
  max_turns: number;
  input_tokens: number;
  output_tokens: number;
  cached_tokens: number;
  cost_usd: number;
  duration_ms: number;
  timeout_124_count: number;
  tool_calls_count: number;
  net_queries_count: number;
  vcr_hits_count: number;
  content_guard_drops: number;
  post_search_abandoned: boolean;
  abandonment_turn?: number;
  budget_tripped?: string;
  started_at?: string;
  finished_at?: string;
  digests: Record<DockKind, string>;
}

export interface Job {
  id: string;
  name: string;
  description: string;
  created_at: string;
  status: 'running' | 'completed' | 'canceled';
  lock_sha256: string;
  concurrency: number;
  budget: BudgetConfig;
  trials: Trial[];
}

export interface BaseTraceEvent {
  seq: number;
  ts: string;
  offset_ms: number;
  trial_id: string;
  stream: 'llm' | 'tool' | 'net';
  duration_ms: number;
}

export interface LLMTraceEvent extends BaseTraceEvent {
  stream: 'llm';
  turn: number;
  request_id: string;
  client_protocol: string;
  upstream_protocol: string;
  model: string;
  upstream_model: string;
  is_auxiliary: boolean;
  prompt_mutations: string[];
  stripped_tools: string[];
  ttft_ms: number;
  input_tokens: number;
  output_tokens: number;
  cached_tokens: number;
  cost_usd: number;
  stop_reason: string;
  status_code: number;
  budget_tripped: string;
  request_preview: {
    system_tail: string;
    last_user_or_tool: string;
  };
  response_preview: {
    thought_summary: string;
    assistant_text: string;
  };
  tool_calls: { id: string; name: string; arguments_preview: string }[];
  abandonment_inflection?: boolean;
  error: string;
}

export interface ToolTraceEvent extends BaseTraceEvent {
  stream: 'tool';
  turn: number;
  pod: string;
  pool: 'shared' | 'exclusive';
  mode: 'cli' | 'mcp';
  cmd: string;
  args: string[];
  cold_start_ms: number;
  exit_code: number;
  timed_out: boolean;
  self_healed: boolean;
  stdout_preview: string;
  stderr_preview: string;
}

export interface NetTraceEvent extends BaseTraceEvent {
  stream: 'net';
  turn: number;
  mode: NetMode;
  method: string;
  url: string;
  domain: string;
  query: string;
  status_code: number;
  action:
    | 'allow'
    | 'domain_blocked'
    | 'time_cutoff_filtered'
    | 'content_guard_silenced'
    | 'cache_hit';
  cache_hit: boolean;
  bytes: number;
  detail_note: string;
}

export type TraceEvent = LLMTraceEvent | ToolTraceEvent | NetTraceEvent;

export interface LiveTickerEvent {
  id: string;
  ts: string;
  trial_id: string;
  stream: 'llm' | 'tool' | 'net';
  summary: string;
  badge?: string;
  tone?: 'neutral' | 'good' | 'warn' | 'danger';
}
