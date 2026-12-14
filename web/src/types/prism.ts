export type DockKind =
  | 'model'
  | 'harness'
  | 'prompt'
  | 'context'
  | 'toolset'
  | 'mcp'
  | 'net_profile'
  | 'benchmark';

export type ExclusiveDockKind = 'model' | 'harness' | 'net_profile' | 'benchmark';
export type ComposableDockKind = 'toolset' | 'mcp' | 'context' | 'prompt';

export const EXCLUSIVE_DOCKS: ExclusiveDockKind[] = [
  'model',
  'harness',
  'net_profile',
  'benchmark',
];

export const COMPOSABLE_DOCKS: ComposableDockKind[] = ['toolset', 'mcp', 'context', 'prompt'];

export function isComposableDock(kind: DockKind): kind is ComposableDockKind {
  return kind === 'toolset' || kind === 'mcp' || kind === 'context' || kind === 'prompt';
}

export type ThemeMode = 'dark' | 'light';
export type NavView =
  | 'overview'
  | 'catalog'
  | 'builder'
  | 'monitor'
  | 'analytics'
  | 'arena'
  | 'assistant';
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

export interface ModelPricing {
  currency: string;
  per_tokens: number;
  input: number;
  output: number;
  cache_read?: number;
  cache_write?: number;
  cache_write_1h?: number;
}

export type AssetKind = DockKind | 'harness_preset';

export interface HarnessPresetAsset extends Omit<AssetEnvelope, 'kind'> {
  kind: 'harness_preset';
}

export interface HarnessParamOption {
  value: string;
  label?: string;
}

export interface HarnessParamSpec {
  label?: string;
  description?: string;
  type: 'int' | 'string' | 'enum' | 'bool';
  default?: string | number | boolean;
  min?: number;
  max?: number;
  options?: HarnessParamOption[];
  omit_when_zero?: boolean;
  omit_when_empty?: boolean;
  omit_when_default?: boolean;
}

export interface HarnessPresetDef {
  id: string;
  name: string;
  description?: string;
  params: Record<string, unknown>;
}

export type HarnessParamValue = string | number | boolean;
export type HarnessParamsSweep = Record<string, Record<string, HarnessParamValue[]>>;

export interface HarnessModelSlot {
  slot: string;
  label: string;
  env_var: string;
  required?: boolean;
  fallback_slot?: string;
}

export type NetMode = 'offline' | 'filtered_egress' | 'full';
export type NetFilterEngine = 'rule' | 'llm';

export interface NetSwitches {
  domain_url_filter: boolean;
  time_cutoff: boolean;
  content_guard: boolean;
}

export interface ReviewerLLMConfig {
  model_asset_id: string;
  model: string;
  base_url?: string;
  api_key_env?: string;
  api_key?: string;
  reasoning_effort?: string;
}

export interface NetModulesConfig extends NetSwitches {
  time_cutoff_engine: NetFilterEngine;
  content_guard_engine: NetFilterEngine;
  reviewer_llm?: ReviewerLLMConfig;
  reviewer_disable_thinking?: boolean;
}

export type TokenAccounting = 'total' | 'billable';

export interface BudgetConfig {
  max_turns: number;
  max_tokens: number;
  max_cost: number;
  max_cost_usd?: number;
  wall_timeout_sec: number;
  token_accounting: TokenAccounting;
  budget_notices?: boolean;
  budget_notice_pcts?: number[];
}

export interface JobBudgetConfig {
  total_max_tokens: number;
  total_max_cost: number;
}

export interface ContainerResourceLimits {
  memory_mb?: number;
  cpus?: number;
  pids_limit?: number;
}

export interface PreemptionConfig {
  time_slice_sec?: number;
  max_paused_memory_mb?: number;
  resume_grace_sec?: number;
  auto_retry_errors?: boolean;
  max_error_retries?: number;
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
  repeats: number | null;
  concurrency: number | null;
  budget: BudgetConfig;
  job_budget: JobBudgetConfig;
  resources?: ContainerResourceLimits;
  preemption?: PreemptionConfig;
  model_mode?: 'uniform' | 'by_slot';
  model_slots?: Record<string, string[]>;
  harness_params?: HarnessParamsSweep;
  net_modules?: NetModulesConfig;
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

export interface HarnessFactorBreakdown {
  harnessId: string;
  paramFactor: number;
  configuredParamCount: number;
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
  harnessBreakdown?: HarnessFactorBreakdown[];
}

export interface CompiledTrial {
  trial_id: string;
  group_key: string;
  repeat_index: number;
  axes: Record<string, string>;
  mounted: Record<ComposableDockKind, string[]>;
  model_slots?: Record<string, string>;
  model_slot_digests?: Record<string, string>;
  harness_params?: Record<string, HarnessParamValue>;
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
  estimated_max_cost: number;
  currency: string;
  formula_factors: FormulaFactor[];
  resolved_asset_digests: Record<string, string>;
  trials: CompiledTrial[];
  warnings: string[];
}

export type MetricKind = 'bool' | 'number' | 'category' | 'text';
export type MetricDirection = 'higher' | 'lower' | 'none';

export interface MetricValue {
  kind: MetricKind | string;
  bool?: boolean;
  number?: number;
  text?: string;
  unit?: string;
  direction?: MetricDirection | string;
  baseline?: number;
  min?: number;
  max?: number;
  is_gate?: boolean;
  evaluator_id?: string;
}

export interface MilestoneResult {
  id: string;
  label?: string;
  group?: string;
  order?: number;
  achieved: boolean;
  value?: number;
  max_value?: number;
  achieved_at?: string;
  achieved_at_ms?: number;
  detail?: string;
}

export interface TimeInterval {
  start: string;
  end?: string;
}

export interface EvalMetricSpec {
  name?: string;
  kind?: MetricKind | string;
  label?: string;
  unit?: string;
  direction?: MetricDirection | string;
  baseline?: number;
  min?: number;
  max?: number;
  is_gate?: boolean;
  pass_threshold?: number;
  aggregation?: 'mean' | 'median' | 'geomean' | 'sum' | string;
  fail_penalty?: number;
  categories?: string[];
}

export interface EvaluatorSpec {
  id: string;
  type: 'script' | 'llm_judge' | 'human' | 'arena' | string;
  trigger?: 'auto' | 'manual' | string;
  inputs?: string[];
  model_asset_id?: string;
  rubric?: string;
  dimensions?: EvalMetricSpec[];
}

export interface EvaluationSpec {
  primary_metric?: string;
  primary_evaluator?: string;
  aggregations?: string[];
  metrics?: Record<string, EvalMetricSpec>;
  evaluators?: EvaluatorSpec[];
}

export interface MetricAgg {
  name: string;
  kind: MetricKind | string;
  n: number;
  valid_n: number;
  unit?: string;
  direction?: MetricDirection | string;
  incompatible_units?: boolean;
  incompatible_directions?: boolean;
  pass_rate?: number;
  pass_at_k?: Record<string, number>;
  pass_power_k?: Record<string, number>;
  mean?: number;
  median?: number;
  geomean?: number;
  min?: number;
  max?: number;
  std?: number;
  best_at_k?: Record<string, number>;
  penalized_mean?: number;
  gate_pass_rate?: number;
  counts?: Record<string, number>;
  mode?: string;
}

export interface MilestoneAgg {
  id: string;
  label?: string;
  group?: string;
  order?: number;
  total_n: number;
  achieved_n: number;
  achieve_rate: number;
  mean_value?: number;
  max_value?: number;
  median_achieved_at_ms?: number;
}

export interface MilestoneTimePoint {
  elapsed_ms: number;
  mean_achieved: number;
  mean_value: number;
}

export interface Reward {
  passed: boolean;
  score: number;
  status?: 'pass' | 'fail' | 'evaluated' | 'pending_evaluation' | 'timeout' | string;
  primary_metric?: string;
  metrics?: Record<string, MetricValue>;
  milestones?: MilestoneResult[];
  breakdown?: Record<string, number>;
  verifier_output?: string;
  graded_at?: string;
  extra?: Record<string, unknown>;
}

export type DisplayTrialStatus =
  | 'pending'
  | 'running'
  | 'paused'
  | 'grading'
  | 'pending_evaluation'
  | 'evaluated'
  | 'passed'
  | 'failed'
  | 'error'
  | 'cancelled';

export type JobDesiredState = 'active' | 'paused' | 'cancelled' | string;
export type TrialDesiredState = 'run' | 'pause' | 'cancel' | string;
export type AttemptState =
  | 'pending'
  | 'starting'
  | 'running'
  | 'paused'
  | 'grading'
  | 'completed'
  | 'failed'
  | 'cancelled'
  | string;
export type AttemptTrigger = 'initial' | 'manual_retry' | 'auto_retry' | 'import' | string;

export interface AttemptSlice {
  slice_id: string;
  attempt_id: string;
  slice_no: number;
  started_at: string;
  ended_at?: string | null;
  pause_reason?: string;
  swap_mode?: string;
}

export interface Attempt {
  id: string;
  trial_id: string;
  job_id: string;
  attempt_no: number;
  trigger?: AttemptTrigger;
  state: AttemptState;
  slice_no?: number;
  shim_pid?: number;
  shim_sock?: string;
  swap_mode?: string;
  paused_reason?: string;
  frozen_memory_mb?: number;
  checkpoint_image?: string;
  turns: number;
  input_tokens: number;
  output_tokens: number;
  cached_tokens: number;
  cost_native?: number;
  currency?: string;
  cost_usd: number;
  duration_ms?: number;
  avg_ttft_ms?: number;
  tps?: number;
  tool_calls: number;
  net_requests: number;
  last_event_seq?: number;
  reward?: Reward | null;
  live_milestones?: MilestoneResult[];
  termination_reason?: string;
  error?: string;
  artifact_dir?: string;
  slices?: AttemptSlice[];
  created_at: string;
  started_at?: string | null;
  finished_at?: string | null;
}

export interface TrialAttemptsResponse {
  trial_id: string;
  active_attempt_id: string;
  items: Attempt[];
}

export interface TrialRuntimeState {
  pause_count?: number;
  cold_swap_count?: number;
  swap_mode?: 'cold_swap' | 'hot_freeze' | string;
  paused_reason?: 'time_slice' | 'user_pause_job' | 'user_pause_trial' | string;
  frozen_memory_mb?: number;
  slice_started_at?: string;
  mode_b_checkpoint_image?: string;
  auto_retry_count?: number;
  termination_reason?: string;
  active_slices?: TimeInterval[];
}

export interface Trial {
  id: string;
  job_id: string;
  lock_trial_id?: string;
  group_key: string;
  repeat_index: number;
  status: string;
  desired_state?: TrialDesiredState;
  active_attempt_id?: string;
  attempt_no?: number;
  attempt_count?: number;
  axes: Record<string, string>;
  mounted?: Record<string, string[]>;
  model_slots?: Record<string, string>;
  harness_params?: Record<string, HarnessParamValue>;
  resolved_digests?: Record<string, string>;
  budget?: Partial<BudgetConfig>;
  reward?: Reward | null;
  live_milestones?: MilestoneResult[];
  turns: number;
  input_tokens: number;
  output_tokens: number;
  cached_tokens: number;
  cost_native?: number;
  currency?: string;
  cost_usd: number;
  duration_ms: number;
  avg_ttft_ms?: number;
  tps?: number;
  tool_calls: number;
  net_requests: number;
  artifact_dir?: string;
  started_at?: string | null;
  finished_at?: string | null;
  error?: string;
  runtime?: TrialRuntimeState;
  extra?: Record<string, unknown>;
}

export interface JobManifestFormulaFactor {
  axis: string;
  mode: string;
  label: string;
  factor: number;
  mounted_count?: number;
  ablate_count?: number;
}

export interface JobManifestComposeAxis {
  mount?: string[];
  ablate?: string[];
  variants?: Array<{ name: string; items: string[] }>;
}

export interface JobManifest {
  schema_version?: string;
  lock_digest?: string;
  compiled_at?: string;
  experiment_name?: string;
  description?: string;
  repeats?: number;
  concurrency?: number;
  budget?: Partial<BudgetConfig>;
  job_budget?: Partial<JobBudgetConfig> & { currency?: string };
  resources?: ContainerResourceLimits;
  preemption?: PreemptionConfig;
  workspace_retention?: string;
  axes_order?: string[];
  matrix?: Record<string, string[]>;
  sweep?: Record<string, string[]>;
  compose?: Record<string, JobManifestComposeAxis>;
  model_slots?: Record<string, string[]>;
  harness_params?: Record<string, Record<string, unknown[]>>;
  default_judge_model?: string;
  eval_judges?: Record<string, string>;
  exclude?: Array<Record<string, string>>;
  formula?: JobManifestFormulaFactor[];
  warnings?: string[];
  extra?: Record<string, unknown>;
  [key: string]: unknown;
}

export interface Job {
  id: string;
  name: string;
  description?: string;
  status: string;
  desired_state?: JobDesiredState;
  concurrency?: number;
  abort_reason?: string;
  mode: string;
  manifest_digest: string;
  manifest?: JobManifest;
  experiment_yaml?: string;
  total_trials: number;
  completed_trials: number;
  passed_trials: number;
  failed_trials: number;
  evaluated_trials?: number;
  binary_trials?: number;
  total_cost_native?: number;
  currency?: string;
  total_cost_usd: number;
  total_input_tokens: number;
  total_output_tokens: number;
  created_at: string;
  started_at?: string | null;
  finished_at?: string | null;
  error?: string;
  extra?: Record<string, unknown>;
  trials?: Trial[];
}

export type ImportJobConflictMode = 'rename' | 'replace' | 'reject';

export interface ImportJobSummary {
  original_job_id: string;
  imported_job_id: string;
  remapped_ids: boolean;
  is_aggregate: boolean;
  replaced_existing: boolean;
  trials_imported: number;
  trace_files_imported: number;
  observations_imported: number;
  comparisons_imported: number;
  deliverables_imported: number;
}

export interface ImportJobResponse {
  job: Job;
  trials: Trial[];
  summary: ImportJobSummary;
}

export interface AssistantSession {
  id: string;
  title: string;
  model_id?: string;
  context_job_ids?: string[];
  created_at: string;
  updated_at: string;
}

export interface AssistantToolCall {
  id: string;
  name: string;
  arguments: string;
}

export interface AssistantDraftCard {
  name?: string;
  description?: string;
  trial_count: number;
  estimated_max_cost_usd?: number;
  warnings?: string[];
  models?: string[];
  model_slots?: Record<string, string[]>;
  harnesses?: string[];
  benchmarks_count?: number;
  benchmarks?: string[];
  toolsets?: string[];
  yaml: string;
  builder_config: Partial<ExperimentConfig>;
}

export interface AssistantChartSeries {
  name: string;
  values: Array<number | null>;
}

export interface AssistantChartPoint {
  label: string;
  group?: string;
  x: number;
  y: number;
  size?: number;
  pareto?: boolean;
}

export interface AssistantHeatmapCell {
  row: string;
  col: string;
  value: number | null;
  label?: string;
  status?: 'pass' | 'warn' | 'fail' | 'error' | 'na' | string;
}

export interface AssistantPieSlice {
  name: string;
  value: number;
}

export interface AssistantFigure {
  id: string;
  title: string;
  subtitle?: string;
  url: string;
  mime_type: string;
  width?: number;
  height?: number;
  size_bytes?: number;
}

export interface AssistantChartCard {
  chart_type: 'bar' | 'stacked_bar' | 'line' | 'scatter' | 'radar' | 'heatmap' | 'pie';
  title: string;
  subtitle?: string;
  x_label?: string;
  y_label?: string;
  unit?: string;
  x_unit?: string;
  y_unit?: string;
  x_goal?: 'min' | 'max';
  y_goal?: 'min' | 'max';
  categories?: string[];
  series?: AssistantChartSeries[];
  points?: AssistantChartPoint[];
  show_pareto_frontier?: boolean;
  rows?: string[];
  columns?: string[];
  cells?: AssistantHeatmapCell[];
  slices?: AssistantPieSlice[];
}

export interface AssistantApprovalInfo {
  approval_id: string;
  status: 'pending' | 'approved' | 'rejected' | 'timeout';
  impact: string;
  reason?: string;
}

export interface AssistantMessage {
  id: string;
  session_id: string;
  seq: number;
  role: 'user' | 'assistant' | 'tool';
  content: string;
  reasoning?: string;
  tool_calls?: AssistantToolCall[];
  tool_call_id?: string;
  tool_name?: string;
  tool_ok: boolean;
  meta?: {
    source?: 'prismbench' | 'prismtraj' | string;
    category?: 'read' | 'draft' | 'ops' | 'high_risk' | string;
    high_risk?: boolean;
    summary?: string;
    duration_ms?: number;
    approx_tokens?: number;
    draft_card?: AssistantDraftCard;
    chart_card?: AssistantChartCard;
    figures?: AssistantFigure[];
    action_receipt?: Record<string, unknown>;
    approval?: AssistantApprovalInfo;
  };
  created_at: string;
}

export interface AssistantToolInfo {
  name: string;
  source: 'prismbench' | 'prismtraj' | string;
  category: 'read' | 'draft' | 'ops' | 'high_risk' | string;
  high_risk: boolean;
  description: string;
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
  attempt_id?: string;
  stream: 'llm' | 'tool' | 'net' | 'milestone' | string;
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
  cost_native?: number;
  currency?: string;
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
  stdout?: string;
  stderr?: string;

  // Net fields
  mode?: string;
  method?: string;
  url?: string;
  domain?: string;
  query?: string;
  action?: string;
  reason?: string;
  detail?: string;
  cache_hit?: boolean;
  bytes?: number;

  extra?: Record<string, unknown>;
}

export interface LiveTickerEvent {
  id: string;
  ts: string;
  trial_id: string;
  stream: 'llm' | 'tool' | 'net' | 'milestone' | 'system';
  summary: string;
  badge?: string;
  tone?: 'neutral' | 'good' | 'warn' | 'danger';
}

// =========================================================================
// Layer 7: Deliverables, Observations & Blind Arena Types
// =========================================================================

export interface Deliverable {
  id: string;
  trial_id?: string;
  attempt_id?: string;
  name: string;
  kind: 'web_preview' | 'markdown' | 'text' | 'code' | 'diff' | 'image' | 'file' | string;
  path?: string;
  mime_type?: string;
  preview_url?: string;
  inline_text?: string;
  size_bytes?: number;
  meta?: Record<string, unknown>;
}

export interface Observation {
  id: string;
  trial_id: string;
  attempt_id?: string;
  job_id?: string;
  source: 'script' | 'llm' | 'human' | string;
  judge_id?: string;
  evaluator_id?: string;
  input_scope?: string;
  passed?: boolean | null;
  score?: number | null;
  metrics?: Record<string, MetricValue>;
  milestones?: MilestoneResult[];
  rationale?: string;
  created_at?: string;
  grader?: string;
  status?: string;
  breakdown?: Record<string, number>;
}

export interface TrajectoryDigestResponse {
  trial_id?: string;
  source?: string;
  digest?: string;
  summary?: string;
  markdown?: string;
  text?: string;
  turns?: number;
  tool_calls?: number;
  net_requests?: number;
  error?: string;
}

export interface ArenaCandidate {
  blind_id: string; // e.g. "A", "B", "C", "D"
  slot?: string;
  label?: string;
  token?: string;
  trial_id: string;
  status?: string;
  deliverables: Deliverable[];
  summary?: string;
}

export interface ArenaNextResponse {
  job_id: string;
  mode: 'pairwise' | 'ranking';
  task_id: string;
  task_name?: string;
  instruction?: string;
  session_token?: string;
  candidates: ArenaCandidate[];
  remaining_pairs?: number;
  total_comparisons?: number;
  message?: string;
}

export interface RevealedCandidate {
  blind_id: string;
  trial_id: string;
  group_key?: string;
  axes: Record<string, string>;
  model_slots?: Record<string, string>;
  cost_native?: number;
  currency?: string;
  cost_usd?: number;
  turns?: number;
}

export interface ComparisonRecord {
  id: string;
  job_id: string;
  task_id: string;
  mode: 'pairwise' | 'ranking' | string;
  winner?: 'a' | 'b' | 'tie' | 'both_bad' | string;
  outcome?: 'a_better' | 'b_better' | 'tie' | 'both_bad' | string;
  trial_a_id?: string;
  trial_b_id?: string;
  winner_trial_id?: string;
  ranking?: string[];
  ranked_trial_ids?: string[];
  candidates?: RevealedCandidate[];
  rationale?: string;
  judge_kind?: string;
  judge_id?: string;
  rater?: string;
  created_at?: string;
}

export interface SubmitComparisonResponse {
  comparison: ComparisonRecord;
  revealed: RevealedCandidate[];
}

export interface ArenaLeaderboardRow {
  rank?: number;
  group_key: string;
  axes: Record<string, string>;
  elo: number;
  win_rate: number;
  wins: number;
  losses: number;
  ties: number;
  both_bad: number;
  matches: number;
}

export interface ArenaLeaderboard {
  job_id: string;
  total_comparisons: number;
  entries: ArenaLeaderboardRow[];
}

export interface BenchmarkGroup {
  id: string;
  name: string;
  description?: string;
  task_ids: string[];
  created_at: string;
  updated_at: string;
}

export interface BenchmarkGroupInput {
  name: string;
  description?: string;
  task_ids: string[];
}

export type ModelProtocol =
  | 'openai_chat'
  | 'openai_responses'
  | 'anthropic_messages';

export interface DiscoveredModel {
  id: string;
  owned_by?: string;
  display_name?: string;
}

export interface ModelDiscoverResponse {
  ok: boolean;
  models: DiscoveredModel[];
  latency_ms: number;
  error?: string;
}

export interface ProtocolProbeResult {
  protocol: ModelProtocol | string;
  supported: boolean;
  status_code?: number;
  ttft_ms?: number;
  latency_ms?: number;
  has_reasoning?: boolean;
  error?: string;
}

export interface ModelProbeResponse {
  ok: boolean;
  recommended_protocol?: string;
  supported_protocols?: string[];
  results: ProtocolProbeResult[];
  error?: string;
}

export interface ModelAssetPayload {
  id?: string;
  name: string;
  description?: string;
  tags?: string[];
  keep_existing_api_key?: boolean;
  spec: {
    base_url: string;
    protocol: ModelProtocol;
    upstream_protocol?: ModelProtocol;
    upstream_model: string;
    provider?: string;
    api_key?: string;
    api_key_env?: string;
    max_concurrency: number;
    max_output_tokens?: number;
    reasoning_effort?: string;
    strip_server_tools?: string[];
    pricing?: ModelPricing;
    capabilities?: {
      supported_protocols?: string[];
      reasoning?: boolean;
      tool_calling?: boolean;
    };
  };
}

export interface ModelLeaseStatus {
  model_key: string;
  busy: number;
  limit: number;
  queued: number;
}

export interface AssetsSyncResponse {
  assets_loaded: number;
  tasks_loaded: number;
  warnings?: string[];
}

export interface JudgeRun {
  id: string;
  job_id: string;
  kind: 'rubric' | 'pairwise';
  judge_model_id: string;
  status: 'running' | 'completed' | 'failed';
  total: number;
  completed: number;
  failed: number;
  created_at: string;
  finished_at?: string;
  error?: string;
}

export interface StartRubricJudgePayload {
  judge_model_id: string;
  task_id?: string;
  trial_ids?: string[];
  evaluator_id?: string;
  inputs?: string[];
  dimensions?: EvalMetricSpec[];
  rubric?: string;
  skip_existing?: boolean;
  concurrency?: number;
}

export interface StartPairwiseJudgePayload {
  judge_model_id: string;
  task_id?: string;
  rubric?: string;
  max_pairs?: number;
  position_swap?: boolean;
  prioritize_subjective?: boolean;
  concurrency?: number;
}

export type DeclarativeAssetKind =
  | 'prompt'
  | 'context'
  | 'mcp'
  | 'net_profile'
  | 'harness'
  | 'toolset';

export interface DeclarativeAssetCreatePayload {
  id: string;
  kind: DeclarativeAssetKind;
  name: string;
  description?: string;
  tags: string[];
  spec: Record<string, unknown>;
}

export interface DeclarativeAssetUpdatePayload {
  name: string;
  description?: string;
  tags: string[];
  spec: Record<string, unknown>;
}

export interface AssetUploadImportedItem {
  kind: string;
  id: string;
  name: string;
  path: string;
  action: 'created' | 'updated';
}

export interface AssetUploadSkippedItem {
  kind: string;
  id: string;
  reason: string;
}

export interface AssetUploadResponse {
  imported: AssetUploadImportedItem[];
  skipped: AssetUploadSkippedItem[];
  warnings: string[];
  assets_loaded: number;
  tasks_loaded: number;
}

export interface AblationGroup {
  group_key: string;
  axes: Record<string, string>;
  total_trials: number;
  completed_trials: number;
  passed_trials: number;
  evaluated_trials?: number;
  binary_trials?: number;
  pass_rate: number;
  repeats?: number;
  unique_tasks?: number;
  pass_at_k?: number | null;
  pass_rate_std_dev?: number | null;
  avg_score: number;
  avg_cost_native: number;
  cost_std_dev_native?: number;
  total_cost_native: number;
  currency?: string;
  avg_cost_usd?: number;
  total_cost_usd?: number;
  avg_input_tokens: number;
  avg_output_tokens: number;
  avg_turns: number;
  avg_duration_ms: number;
  duration_std_dev_ms?: number;
  avg_ttft_ms?: number;
  avg_tps?: number;
  avg_tool_calls: number;
  avg_net_requests: number;
  elo?: number | null;
  win_rate?: number | null;
  arena_matches?: number;
  metric_aggs?: Record<string, MetricAgg>;
  milestone_aggs?: MilestoneAgg[];
  milestone_curve?: MilestoneTimePoint[];
  extra?: Record<string, unknown>;
}

export interface AblationSummary {
  total_trials: number;
  completed_trials: number;
  passed_trials: number;
  evaluated_trials?: number;
  binary_trials?: number;
  pass_rate: number;
  repeats?: number;
  pass_at_k?: number | null;
  pass_rate_std_dev?: number | null;
  total_cost_native: number;
  currency?: string;
  total_cost_usd?: number;
  total_tokens: number;
  avg_turns: number;
  metric_aggs?: Record<string, MetricAgg>;
  milestone_aggs?: MilestoneAgg[];
  milestone_curve?: MilestoneTimePoint[];
}

export interface AblationReport {
  job_id: string;
  job_name: string;
  status: string;
  axes_order?: string[];
  groups: AblationGroup[];
  overall: AblationSummary;
}

// =========================================================================
// Layer 8: Host Machine Health & Resource Monitor (/api/v1/system/metrics)
// =========================================================================

export interface HostMetricAlert {
  code: string;
  severity: 'warning' | 'critical' | string;
  message: string;
}

export interface HostCPUMetrics {
  cores: number;
  usage_percent?: number | null;
  load_1m?: number | null;
  load_5m?: number | null;
  load_15m?: number | null;
}

export interface HostMemoryMetrics {
  total_bytes: number;
  used_bytes: number;
  available_bytes: number;
  used_percent: number;
}

export interface HostDiskMetrics {
  path: string;
  total_bytes: number;
  used_bytes: number;
  available_bytes: number;
  used_percent: number;
}

export interface HostDockerMetrics {
  available: boolean;
  running_containers: number;
  prism_containers: number;
  error?: string;
}

export interface HostMetricsSnapshot {
  collected_at: string;
  hostname: string;
  os: string;
  arch: string;
  uptime_sec: number;
  status: 'healthy' | 'warning' | 'critical' | string;
  alerts?: HostMetricAlert[];
  cpu: HostCPUMetrics;
  memory: HostMemoryMetrics;
  disk: HostDiskMetrics;
  docker: HostDockerMetrics;
}
