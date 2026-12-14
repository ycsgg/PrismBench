import { DOCK_ORDER } from '../data/dockMeta';
import type {
  AblationReport,
  ArenaLeaderboard,
  ArenaNextResponse,
  AssetEnvelope,
  AssetsSyncResponse,
  AssetUploadResponse,
  AssistantChartCard,
  AssistantDraftCard,
  AssistantFigure,
  AssistantMessage,
  AssistantSession,
  AssistantToolInfo,
  Attempt,
  BenchmarkGroup,
  BenchmarkGroupInput,
  ComparisonRecord,
  DeclarativeAssetCreatePayload,
  DeclarativeAssetUpdatePayload,
  Deliverable,
  DisplayTrialStatus,
  DockKind,
  EvaluationSpec,
  HarnessModelSlot,
  HarnessParamOption,
  HarnessParamSpec,
  HarnessParamValue,
  HarnessPresetAsset,
  HarnessPresetDef,
  HostMetricsSnapshot,
  ImportJobConflictMode,
  ImportJobResponse,
  Job,
  JudgeRun,
  MetricValue,
  MilestoneResult,
  ModelAssetPayload,
  ModelDiscoverResponse,
  ModelLeaseStatus,
  ModelPricing,
  ModelProbeResponse,
  NetMode,
  NetModulesConfig,
  NetSwitches,
  Observation,
  RunMode,
  StartPairwiseJudgePayload,
  StartRubricJudgePayload,
  SubmitComparisonResponse,
  TraceEvent,
  TrajectoryDigestResponse,
  Trial,
  TrialAttemptsResponse,
} from '../types/prism';

// =========================================================================
// Native Currency Formatter (Layer 1)
// =========================================================================

export function formatNativeCost(
  cost?: number | null,
  currency?: string | null,
  decimals = 4
): string {
  const val = typeof cost === 'number' && !Number.isNaN(cost) ? cost : 0;
  const fixed = val.toFixed(decimals);
  const cur = (currency ?? '').trim().toUpperCase();
  if (!cur || cur === 'USD') return `$${fixed}`;
  if (cur === 'CNY' || cur === 'RMB') return `¥${fixed}`;
  if (cur === 'EUR') return `€${fixed}`;
  if (cur === 'GBP') return `£${fixed}`;
  return `${fixed} ${cur}`;
}

// =========================================================================
// Structured HTTP Error & REST + SSE Client for Live prismd (/api/v1/*)
// =========================================================================

export class ApiError extends Error {
  status: number;
  code?: string;
  body?: Record<string, unknown>;

  constructor(
    message: string,
    status: number,
    code?: string,
    body?: Record<string, unknown>
  ) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.body = body;
  }
}

async function apiJson<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, init);
  if (!res.ok) {
    let msg = `HTTP ${res.status}`;
    let code: string | undefined;
    let parsedBody: Record<string, unknown> | undefined;
    try {
      const errBody = (await res.json()) as Record<string, unknown>;
      if (errBody && typeof errBody === 'object') {
        parsedBody = errBody;
        if (typeof errBody.error === 'string' && errBody.error.trim()) {
          msg = errBody.error;
        } else if (typeof errBody.message === 'string' && errBody.message.trim()) {
          msg = errBody.message;
        }
        if (typeof errBody.code === 'string' && errBody.code.trim()) {
          code = errBody.code;
        }
      }
    } catch {
      // non-JSON error body
    }
    throw new ApiError(msg, res.status, code, parsedBody);
  }
  return (await res.json()) as T;
}

export interface RemoteCompileAssetDigest {
  id: string;
  kind?: string;
  sha256: string;
  source_path?: string;
}

export interface RemoteCompileFormulaFactor {
  axis: string;
  mode: string;
  label: string;
  factor: number;
  mounted_count?: number;
  ablate_count?: number;
}

export interface RemoteCompileTrialLock {
  trial_id: string;
  group_key: string;
  repeat_index: number;
  axes: Record<string, string>;
  mounted?: Record<string, string[]>;
  model_slots?: Record<string, string>;
  harness_params?: Record<string, HarnessParamValue>;
  resolved_digests: Record<string, string>;
  budget: Record<string, unknown>;
}

export interface RemoteCompileManifest {
  schema_version: string;
  lock_digest: string;
  compiled_at: string;
  experiment_name: string;
  description?: string;
  repeats: number;
  concurrency: number;
  formula?: RemoteCompileFormulaFactor[];
  resolved_assets?: Record<string, Record<string, RemoteCompileAssetDigest>>;
  trials: RemoteCompileTrialLock[];
  estimated_max_cost_usd?: number;
  warnings?: string[];
}

export interface RemoteCompileResult {
  manifest: RemoteCompileManifest | null;
  warnings?: string[];
  trial_count: number;
  estimated_max_cost_usd: number;
  formula?: RemoteCompileFormulaFactor[];
}

export async function compileExperimentRemote(
  yamlText: string,
  signal?: AbortSignal
): Promise<RemoteCompileResult> {
  return apiJson<RemoteCompileResult>('/api/v1/experiments/compile', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ yaml: yamlText }),
    signal,
  });
}

export interface WorkspaceAssetsBundle {
  catalog: Record<DockKind, AssetEnvelope[]>;
  harnessPresets: HarnessPresetAsset[];
}

export async function fetchAllAssetsBundle(): Promise<WorkspaceAssetsBundle> {
  const data = await apiJson<{ items?: Array<AssetEnvelope | HarnessPresetAsset> }>('/api/v1/assets');
  const catalog: Record<DockKind, AssetEnvelope[]> = {
    model: [],
    harness: [],
    prompt: [],
    context: [],
    toolset: [],
    mcp: [],
    net_profile: [],
    benchmark: [],
  };
  const harnessPresets: HarnessPresetAsset[] = [];
  for (const item of data.items ?? []) {
    if (item.kind === 'harness_preset') {
      harnessPresets.push(item as HarnessPresetAsset);
    } else if (DOCK_ORDER.includes(item.kind)) {
      catalog[item.kind].push(item as AssetEnvelope);
    }
  }
  return { catalog, harnessPresets };
}

export async function fetchAllAssets(): Promise<Record<DockKind, AssetEnvelope[]>> {
  const { catalog } = await fetchAllAssetsBundle();
  return catalog;
}

export async function fetchHarnessPresets(): Promise<HarnessPresetAsset[]> {
  const data = await apiJson<{ items?: HarnessPresetAsset[] }>(
    '/api/v1/assets?kind=harness_preset'
  );
  return (data.items ?? []).filter((item) => item.kind === 'harness_preset');
}

export interface SaveHarnessPresetPayload {
  id?: string;
  name: string;
  description?: string;
  harness: string;
  params: Record<string, unknown>;
}

export async function saveHarnessPreset(
  payload: SaveHarnessPresetPayload
): Promise<HarnessPresetAsset> {
  return apiJson<HarnessPresetAsset>('/api/v1/harness-presets', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function deleteHarnessPreset(id: string): Promise<{ deleted: string }> {
  return apiJson<{ deleted: string }>(
    `/api/v1/harness-presets/${encodeURIComponent(id)}`,
    {
      method: 'DELETE',
    }
  );
}

export async function fetchJobs(): Promise<Job[]> {
  const data = await apiJson<{ items?: Job[] }>('/api/v1/jobs');
  return data.items ?? [];
}

export interface JobDetailResponse {
  job: Job;
  trials: Trial[];
  summary?: {
    total_trials: number;
    completed_trials: number;
    passed_trials: number;
    failed_trials: number;
    evaluated_trials?: number;
    binary_trials?: number;
    pass_rate: number;
    total_cost_native?: number;
    currency?: string;
    total_cost_usd: number;
    total_input_tokens: number;
    total_output_tokens: number;
  };
}

export async function fetchJobDetail(jobId: string): Promise<JobDetailResponse> {
  const data = await apiJson<JobDetailResponse>(`/api/v1/jobs/${encodeURIComponent(jobId)}`);
  return {
    job: data.job,
    trials: data.trials ?? [],
    summary: data.summary,
  };
}

export async function getJobAblation(
  jobId: string,
  groupBy?: string[],
  signal?: AbortSignal
): Promise<AblationReport> {
  const params = new URLSearchParams();
  const cleaned = (groupBy ?? []).map((g) => g.trim()).filter(Boolean);
  if (cleaned.length > 0) {
    params.set('group_by', cleaned.join(','));
  }
  const qs = params.toString();
  return apiJson<AblationReport>(
    `/api/v1/jobs/${encodeURIComponent(jobId)}/ablation${qs ? `?${qs}` : ''}`,
    signal ? { signal } : undefined
  );
}

export async function createJob(
  yamlText: string,
  mode: RunMode
): Promise<{ id: string; job: Job; trials: Trial[]; warnings?: string[] }> {
  return apiJson<{ id: string; job: Job; trials: Trial[]; warnings?: string[] }>('/api/v1/jobs', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ yaml: yamlText, mode }),
  });
}

export async function cancelJob(jobId: string): Promise<Job> {
  return apiJson<Job>(`/api/v1/jobs/${encodeURIComponent(jobId)}/cancel`, {
    method: 'POST',
  });
}

export async function pauseJob(jobId: string): Promise<Job> {
  return apiJson<Job>(`/api/v1/jobs/${encodeURIComponent(jobId)}/pause`, {
    method: 'POST',
  });
}

export async function resumeJob(jobId: string): Promise<Job> {
  return apiJson<Job>(`/api/v1/jobs/${encodeURIComponent(jobId)}/resume`, {
    method: 'POST',
  });
}

export async function updateJobConcurrency(jobId: string, concurrency: number): Promise<Job> {
  return apiJson<Job>(`/api/v1/jobs/${encodeURIComponent(jobId)}/concurrency`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ concurrency }),
  });
}

export interface ImportJobArchiveOptions {
  onConflict?: ImportJobConflictMode;
  name?: string;
}

export async function importJobArchive(
  file: File,
  opts?: ImportJobArchiveOptions
): Promise<ImportJobResponse> {
  const form = new FormData();
  form.append('file', file);
  if (opts?.onConflict) {
    form.append('on_conflict', opts.onConflict);
  }
  if (opts?.name && opts.name.trim()) {
    form.append('name', opts.name.trim());
  }
  return apiJson<ImportJobResponse>('/api/v1/jobs/import', {
    method: 'POST',
    body: form,
  });
}

// =========================================================================
// AI Analysis & Operations Assistant API
// =========================================================================

export async function listAssistantTools(): Promise<AssistantToolInfo[]> {
  const data = await apiJson<{ items?: AssistantToolInfo[] }>('/api/v1/assistant/tools');
  return data.items ?? [];
}

export async function listAssistantSessions(): Promise<AssistantSession[]> {
  const data = await apiJson<{ items?: AssistantSession[] }>('/api/v1/assistant/sessions');
  return data.items ?? [];
}

export async function createAssistantSession(payload: {
  title?: string;
  model_id?: string;
  context_job_ids?: string[];
}): Promise<AssistantSession> {
  return apiJson<AssistantSession>('/api/v1/assistant/sessions', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function getAssistantSession(sessionId: string): Promise<{
  session: AssistantSession;
  messages: AssistantMessage[];
}> {
  return apiJson<{ session: AssistantSession; messages: AssistantMessage[] }>(
    `/api/v1/assistant/sessions/${encodeURIComponent(sessionId)}`
  );
}

export async function updateAssistantSession(
  sessionId: string,
  patch: { title?: string; model_id?: string; context_job_ids?: string[] }
): Promise<AssistantSession> {
  return apiJson<AssistantSession>(
    `/api/v1/assistant/sessions/${encodeURIComponent(sessionId)}`,
    {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(patch),
    }
  );
}

export async function deleteAssistantSession(sessionId: string): Promise<{ deleted: boolean }> {
  return apiJson<{ deleted: boolean }>(
    `/api/v1/assistant/sessions/${encodeURIComponent(sessionId)}`,
    { method: 'DELETE' }
  );
}

export async function resolveAssistantApproval(
  approvalId: string,
  approved: boolean,
  reason?: string
): Promise<{ approval_id: string; approved: boolean }> {
  return apiJson<{ approval_id: string; approved: boolean }>(
    `/api/v1/assistant/approvals/${encodeURIComponent(approvalId)}`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ approved, reason: reason ?? '' }),
    }
  );
}

export interface AssistantStreamEvent {
  type:
    | 'session'
    | 'step_start'
    | 'thinking_delta'
    | 'text_delta'
    | 'tool_start'
    | 'tool_end'
    | 'approval_required'
    | 'approval_resolved'
    | 'done'
    | 'error';
  session?: AssistantSession;
  step?: number;
  delta?: string;
  call_id?: string;
  name?: string;
  tool_name?: string;
  source?: string;
  category?: string;
  high_risk?: boolean;
  args_preview?: string;
  arguments?: string;
  ok?: boolean;
  duration_ms?: number;
  approx_tokens?: number;
  summary?: string;
  result_preview?: string;
  draft_card?: AssistantDraftCard;
  chart_card?: AssistantChartCard;
  figures?: AssistantFigure[];
  action_receipt?: Record<string, unknown>;
  approval_id?: string;
  impact?: string;
  approved?: boolean;
  reason?: string;
  error?: string;
  aborted?: boolean;
}

export async function streamAssistantChat(
  sessionId: string,
  payload: {
    message: string;
    model_id: string;
    context_job_ids?: string[];
    language?: string;
  },
  onEvent: (ev: AssistantStreamEvent) => void,
  signal?: AbortSignal
): Promise<void> {
  const res = await fetch(`/api/v1/assistant/sessions/${encodeURIComponent(sessionId)}/chat`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Accept: 'text/event-stream' },
    body: JSON.stringify(payload),
    signal,
  });
  if (!res.ok) {
    const errText = await res.text();
    let msg = `HTTP ${res.status}`;
    try {
      const parsed = JSON.parse(errText) as { error?: string };
      if (parsed.error) msg = parsed.error;
    } catch {
      if (errText.trim()) msg = errText.trim();
    }
    throw new Error(msg);
  }
  const reader = res.body?.getReader();
  if (!reader) return;

  const decoder = new TextDecoder();
  let buffer = '';
  while (true) {
    const { done, value } = await reader.read();
    if (done) break;
    buffer += decoder.decode(value, { stream: true });
    let idx = buffer.indexOf('\n\n');
    while (idx !== -1) {
      const frame = buffer.slice(0, idx);
      buffer = buffer.slice(idx + 2);
      const dataLines: string[] = [];
      for (const line of frame.split('\n')) {
        if (line.startsWith('data:')) {
          dataLines.push(line.slice(5).trim());
        }
      }
      if (dataLines.length > 0) {
        try {
          const parsed = JSON.parse(dataLines.join('\n')) as AssistantStreamEvent;
          onEvent(parsed);
        } catch {
          // ignore malformed SSE chunk
        }
      }
      idx = buffer.indexOf('\n\n');
    }
  }
}

export interface FetchTrialTracesOptions {
  includeRaw?: boolean;
  expandRefs?: boolean;
  attemptId?: string;
  afterSeq?: number;
  stream?: string;
}

export async function fetchTrialTraces(
  trialId: string,
  opts?: FetchTrialTracesOptions
): Promise<TraceEvent[]> {
  const params = new URLSearchParams();
  if (opts?.includeRaw) params.set('include_raw', 'true');
  if (opts?.expandRefs) params.set('expand_refs', 'true');
  if (opts?.attemptId) params.set('attempt_id', opts.attemptId);
  if (typeof opts?.afterSeq === 'number' && opts.afterSeq > 0) {
    params.set('after_seq', String(opts.afterSeq));
  }
  if (opts?.stream) params.set('stream', opts.stream);
  const qs = params.toString();
  const data = await apiJson<{ count?: number; items?: TraceEvent[] }>(
    `/api/v1/trials/${encodeURIComponent(trialId)}/traces${qs ? `?${qs}` : ''}`
  );
  return computeTraceOffsets(data.items ?? []);
}

export const getTrialTraces = fetchTrialTraces;

export async function fetchTrialAttempts(trialId: string): Promise<TrialAttemptsResponse> {
  const data = await apiJson<Partial<TrialAttemptsResponse>>(
    `/api/v1/trials/${encodeURIComponent(trialId)}/attempts`
  );
  return {
    trial_id: data.trial_id ?? trialId,
    active_attempt_id: data.active_attempt_id ?? '',
    items: Array.isArray(data.items) ? data.items : [],
  };
}

export const getTrialAttempts = fetchTrialAttempts;

export function downloadTrialAtif(trialId: string): void {
  const url = `/api/v1/trials/${encodeURIComponent(trialId)}/atif`;
  const anchor = document.createElement('a');
  anchor.href = url;
  anchor.download = `${trialId}_trajectory.json`;
  document.body.appendChild(anchor);
  anchor.click();
  document.body.removeChild(anchor);
}

// =========================================================================
// Layer 7: Deliverables, Observations & Blind Arena API
// =========================================================================

export async function getTrialDeliverables(
  trialId: string,
  attemptId?: string
): Promise<Deliverable[]> {
  const qs = attemptId ? `?attempt_id=${encodeURIComponent(attemptId)}` : '';
  const data = await apiJson<{ items?: Deliverable[] }>(
    `/api/v1/trials/${encodeURIComponent(trialId)}/deliverables${qs}`
  );
  return data.items ?? [];
}

export async function getTrialObservations(
  trialId: string,
  attemptId?: string
): Promise<Observation[]> {
  const qs = attemptId ? `?attempt_id=${encodeURIComponent(attemptId)}` : '';
  const data = await apiJson<{ items?: Observation[] }>(
    `/api/v1/trials/${encodeURIComponent(trialId)}/observations${qs}`
  );
  return data.items ?? [];
}

export interface CreateTrialObservationPayload {
  source?: string;
  grader?: string;
  evaluator_id?: string;
  judge_id?: string;
  input_scope?: string;
  score?: number | null;
  passed?: boolean | null;
  metrics?: Record<string, MetricValue>;
  milestones?: MilestoneResult[];
  rationale?: string;
}

export async function createTrialObservation(
  trialId: string,
  payload: CreateTrialObservationPayload
): Promise<Observation> {
  const res = await apiJson<Observation | { observation: Observation }>(
    `/api/v1/trials/${encodeURIComponent(trialId)}/observations`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ source: 'human', ...payload }),
    }
  );
  if ('observation' in res && res.observation) return res.observation;
  return res as Observation;
}

export async function getTrialTrajectoryDigest(
  trialId: string,
  signal?: AbortSignal
): Promise<TrajectoryDigestResponse> {
  return apiJson<TrajectoryDigestResponse>(
    `/api/v1/trials/${encodeURIComponent(trialId)}/trajectory-digest`,
    signal ? { signal } : undefined
  );
}

export async function getArenaNext(
  jobId: string,
  mode: 'pairwise' | 'ranking',
  taskId?: string,
  count?: number
): Promise<ArenaNextResponse> {
  const params = new URLSearchParams({ mode });
  if (taskId) params.set('task_id', taskId);
  if (count && count > 0) params.set('count', String(count));
  const raw = await apiJson<Record<string, unknown>>(
    `/api/v1/jobs/${encodeURIComponent(jobId)}/arena/next?${params.toString()}`
  );
  const rawList = Array.isArray(raw.candidates) ? raw.candidates : [];
  const candidates: ArenaNextResponse['candidates'] = rawList.map((entry, idx) => {
    const c = asRecord(entry);
    const fallbackLetter = String.fromCharCode(65 + idx);
    const blindId = asString(c.blind_id) || asString(c.slot) || fallbackLetter;
    const label = asString(c.label) || asString(c.slot) || fallbackLetter;
    return {
      blind_id: blindId,
      slot: asString(c.slot) || blindId,
      label,
      token: asString(c.token) || undefined,
      trial_id: asString(c.trial_id),
      status: asString(c.status) || undefined,
      deliverables: Array.isArray(c.deliverables) ? (c.deliverables as Deliverable[]) : [],
      summary: asString(c.summary) || undefined,
    };
  });
  return {
    job_id: asString(raw.job_id, jobId),
    mode: asString(raw.mode, mode) as 'pairwise' | 'ranking',
    task_id: asString(raw.task_id),
    task_name: asString(raw.task_name) || undefined,
    instruction: asString(raw.instruction) || undefined,
    session_token: asString(raw.session_token) || undefined,
    candidates,
    remaining_pairs:
      typeof raw.remaining_pairs === 'number' ? raw.remaining_pairs : undefined,
    total_comparisons:
      typeof raw.total_comparisons === 'number' ? raw.total_comparisons : undefined,
    message: asString(raw.message) || undefined,
  };
}

export async function submitComparison(
  jobId: string,
  payload: Record<string, unknown>,
  slotByTrialId?: Record<string, string>
): Promise<SubmitComparisonResponse> {
  const raw = await apiJson<Record<string, unknown>>(
    `/api/v1/jobs/${encodeURIComponent(jobId)}/comparisons`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    }
  );

  const normalizeAxes = (v: unknown): Record<string, string> => {
    const rec = asRecord(v);
    const out: Record<string, string> = {};
    for (const [k, val] of Object.entries(rec)) {
      if (typeof val === 'string') out[k] = val;
    }
    return out;
  };

  let revealed: SubmitComparisonResponse['revealed'] = [];
  const rawRev = raw.revealed;
  if (Array.isArray(rawRev)) {
    revealed = rawRev.map((entry, idx) => {
      const r = asRecord(entry);
      const trialId = asString(r.trial_id);
      const blindId =
        asString(r.blind_id) ||
        asString(r.slot) ||
        (trialId && slotByTrialId?.[trialId]) ||
        String.fromCharCode(65 + idx);
      return {
        blind_id: blindId,
        trial_id: trialId,
        group_key: asString(r.group_key) || undefined,
        axes: normalizeAxes(r.axes),
        model_slots: Object.keys(asRecord(r.model_slots)).length > 0
          ? normalizeAxes(r.model_slots)
          : undefined,
        cost_native: typeof r.cost_native === 'number' ? r.cost_native : undefined,
        currency: asString(r.currency) || undefined,
        cost_usd: typeof r.cost_usd === 'number' ? r.cost_usd : undefined,
        turns: typeof r.turns === 'number' ? r.turns : undefined,
      };
    });
  } else if (rawRev && typeof rawRev === 'object') {
    const entries = Object.entries(asRecord(rawRev));
    revealed = entries.map(([keyTrialId, val], idx) => {
      const r = asRecord(val);
      const trialId = asString(r.trial_id) || keyTrialId;
      const blindId =
        asString(r.blind_id) ||
        asString(r.slot) ||
        slotByTrialId?.[trialId] ||
        String.fromCharCode(65 + idx);
      return {
        blind_id: blindId,
        trial_id: trialId,
        group_key: asString(r.group_key) || undefined,
        axes: normalizeAxes(r.axes),
        model_slots: Object.keys(asRecord(r.model_slots)).length > 0
          ? normalizeAxes(r.model_slots)
          : undefined,
        cost_native: typeof r.cost_native === 'number' ? r.cost_native : undefined,
        currency: asString(r.currency) || undefined,
        cost_usd: typeof r.cost_usd === 'number' ? r.cost_usd : undefined,
        turns: typeof r.turns === 'number' ? r.turns : undefined,
      };
    });
    // Sort by blind_id (A, B, C, D) for consistent banner order
    revealed.sort((a, b) => a.blind_id.localeCompare(b.blind_id));
  }

  return {
    comparison: (raw.comparison ?? raw) as ComparisonRecord,
    revealed,
  };
}

export async function listComparisons(jobId: string): Promise<ComparisonRecord[]> {
  const data = await apiJson<{ items?: ComparisonRecord[] }>(
    `/api/v1/jobs/${encodeURIComponent(jobId)}/comparisons`
  );
  return data.items ?? [];
}

export async function getArenaLeaderboard(jobId: string): Promise<ArenaLeaderboard> {
  const raw = await apiJson<Record<string, unknown>>(
    `/api/v1/jobs/${encodeURIComponent(jobId)}/arena/leaderboard`
  );
  const entries = Array.isArray(raw.entries)
    ? (raw.entries as ArenaLeaderboard['entries'])
    : Array.isArray(raw.items)
      ? (raw.items as ArenaLeaderboard['entries'])
      : [];
  return {
    job_id: asString(raw.job_id, jobId),
    total_comparisons: asNumber(raw.total_comparisons, 0),
    entries,
  };
}

// =========================================================================
// Prism-Managed Free Benchmark Groups CRUD
// =========================================================================

export async function listBenchmarkGroups(): Promise<BenchmarkGroup[]> {
  const data = await apiJson<{ items?: BenchmarkGroup[] }>('/api/v1/benchmark-groups');
  return Array.isArray(data.items) ? data.items : [];
}

export async function createBenchmarkGroup(
  payload: BenchmarkGroupInput
): Promise<BenchmarkGroup> {
  return apiJson<BenchmarkGroup>('/api/v1/benchmark-groups', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function updateBenchmarkGroup(
  id: string,
  payload: BenchmarkGroupInput
): Promise<BenchmarkGroup> {
  return apiJson<BenchmarkGroup>(`/api/v1/benchmark-groups/${encodeURIComponent(id)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function deleteBenchmarkGroup(
  id: string
): Promise<{ deleted: boolean; id: string }> {
  return apiJson<{ deleted: boolean; id: string }>(
    `/api/v1/benchmark-groups/${encodeURIComponent(id)}`,
    {
      method: 'DELETE',
    }
  );
}

// =========================================================================
// Web Model Gateway Configuration (Discover, Probe & CRUD)
// =========================================================================

export async function discoverModels(payload: {
  base_url: string;
  api_key?: string;
  api_key_env?: string;
}): Promise<ModelDiscoverResponse> {
  return apiJson<ModelDiscoverResponse>('/api/v1/models/discover', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function probeModelProtocol(payload: {
  base_url: string;
  api_key?: string;
  api_key_env?: string;
  upstream_model: string;
  protocol?: 'auto' | 'openai_chat' | 'openai_responses' | 'anthropic_messages';
  model_id?: string;
}): Promise<ModelProbeResponse> {
  return apiJson<ModelProbeResponse>('/api/v1/models/probe', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function createModelAsset(payload: ModelAssetPayload): Promise<AssetEnvelope> {
  return apiJson<AssetEnvelope>('/api/v1/models', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function updateModelAsset(
  id: string,
  payload: ModelAssetPayload
): Promise<AssetEnvelope> {
  return apiJson<AssetEnvelope>(`/api/v1/models/${encodeURIComponent(id)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function deleteModelAsset(
  id: string
): Promise<{ deleted: boolean; id: string }> {
  return apiJson<{ deleted: boolean; id: string }>(
    `/api/v1/models/${encodeURIComponent(id)}`,
    {
      method: 'DELETE',
    }
  );
}

export async function getModelLeaseStatus(): Promise<ModelLeaseStatus[]> {
  const data = await apiJson<{ items?: ModelLeaseStatus[] }>(
    '/api/v1/runtime/model-leases/status'
  );
  return Array.isArray(data.items) ? data.items : [];
}

// =========================================================================
// Batch Experiment Ops & Workspace Asset Sync
// =========================================================================

export async function cancelTrial(trialId: string): Promise<Trial> {
  return apiJson<Trial>(`/api/v1/trials/${encodeURIComponent(trialId)}/cancel`, {
    method: 'POST',
  });
}

export async function pauseTrial(trialId: string): Promise<Trial> {
  return apiJson<Trial>(`/api/v1/trials/${encodeURIComponent(trialId)}/pause`, {
    method: 'POST',
  });
}

export async function resumeTrial(trialId: string): Promise<Trial> {
  return apiJson<Trial>(`/api/v1/trials/${encodeURIComponent(trialId)}/resume`, {
    method: 'POST',
  });
}

export async function retryTrial(
  trialId: string
): Promise<{ job: Job; trial: Trial }> {
  return apiJson<{ job: Job; trial: Trial }>(
    `/api/v1/trials/${encodeURIComponent(trialId)}/retry`,
    {
      method: 'POST',
    }
  );
}

export async function retryFailedTrials(
  jobId: string,
  opts?: { trial_ids?: string[]; include_timeout?: boolean }
): Promise<Record<string, unknown>> {
  return apiJson<Record<string, unknown>>(
    `/api/v1/jobs/${encodeURIComponent(jobId)}/retry-failed`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(opts ?? { include_timeout: true }),
    }
  );
}

export async function resumeFailedTrials(
  jobId: string,
  opts?: { trial_ids?: string[] }
): Promise<{ job: Job; resumed_trial_ids: string[]; skipped_trial_ids?: string[] }> {
  return apiJson<{ job: Job; resumed_trial_ids: string[]; skipped_trial_ids?: string[] }>(
    `/api/v1/jobs/${encodeURIComponent(jobId)}/resume-failed`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(opts ?? {}),
    }
  );
}

export async function deleteJob(
  jobId: string,
  force?: boolean
): Promise<{ deleted: boolean; id: string }> {
  return apiJson<{ deleted: boolean; id: string }>(
    `/api/v1/jobs/${encodeURIComponent(jobId)}${force ? '?force=true' : ''}`,
    {
      method: 'DELETE',
    }
  );
}

export async function syncWorkspaceAssets(): Promise<AssetsSyncResponse> {
  return apiJson<AssetsSyncResponse>('/api/v1/assets/sync', {
    method: 'POST',
  });
}

// =========================================================================
// Declarative Asset CRUD & Archive Upload
// =========================================================================

export async function createAsset(
  payload: DeclarativeAssetCreatePayload
): Promise<AssetEnvelope> {
  return apiJson<AssetEnvelope>('/api/v1/assets', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  });
}

export async function updateAsset(
  kind: DockKind,
  id: string,
  payload: DeclarativeAssetUpdatePayload
): Promise<AssetEnvelope> {
  return apiJson<AssetEnvelope>(
    `/api/v1/assets/${encodeURIComponent(kind)}/${encodeURIComponent(id)}`,
    {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    }
  );
}

export async function deleteAsset(
  kind: DockKind,
  id: string
): Promise<{ deleted: boolean; kind: string; id: string }> {
  return apiJson<{ deleted: boolean; kind: string; id: string }>(
    `/api/v1/assets/${encodeURIComponent(kind)}/${encodeURIComponent(id)}`,
    {
      method: 'DELETE',
    }
  );
}

export async function uploadAssetArchive(
  formData: FormData
): Promise<AssetUploadResponse> {
  return apiJson<AssetUploadResponse>('/api/v1/assets/upload', {
    method: 'POST',
    body: formData,
  });
}

// =========================================================================
// LLM-as-a-Judge (Rubric & Pairwise)
// =========================================================================

export async function startRubricJudge(
  jobId: string,
  payload: StartRubricJudgePayload
): Promise<JudgeRun> {
  return apiJson<JudgeRun>(
    `/api/v1/jobs/${encodeURIComponent(jobId)}/judge/rubric`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    }
  );
}

export async function startPairwiseJudge(
  jobId: string,
  payload: StartPairwiseJudgePayload
): Promise<JudgeRun> {
  return apiJson<JudgeRun>(
    `/api/v1/jobs/${encodeURIComponent(jobId)}/judge/pairwise`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    }
  );
}

export async function listJudgeRuns(jobId: string): Promise<JudgeRun[]> {
  const data = await apiJson<{ items?: JudgeRun[] }>(
    `/api/v1/jobs/${encodeURIComponent(jobId)}/judge/runs`
  );
  return Array.isArray(data.items) ? data.items : [];
}

// =========================================================================
// Multi-Experiment Aggregated Analytics API
// =========================================================================

export interface AggregateAnalyticsPayload {
  job_ids: string[];
  benchmark_align?: 'union' | 'intersection';
  group_by?: string[];
  format?: 'json' | 'csv' | 'zip';
}

export interface AggregateAnalyticsResponse {
  job_ids: string[];
  jobs: Job[];
  benchmark_align: 'union' | 'intersection';
  union_benchmarks: string[];
  common_benchmarks: string[];
  total_trials_before_align: number;
  total_trials_after_align: number;
  report: AblationReport;
}

export async function fetchAggregatedAnalytics(
  payload: AggregateAnalyticsPayload,
  signal?: AbortSignal
): Promise<AggregateAnalyticsResponse> {
  return apiJson<AggregateAnalyticsResponse>('/api/v1/analytics/aggregate', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ ...payload, format: 'json' }),
    signal,
  });
}

function extractDownloadFilename(
  contentDisposition: string | null,
  fallback: string
): string {
  if (!contentDisposition) return fallback;
  const utf8Match = contentDisposition.match(/filename\*=UTF-8''([^;\s]+)/i);
  if (utf8Match?.[1]) {
    try {
      return decodeURIComponent(utf8Match[1]);
    } catch {
      return utf8Match[1];
    }
  }
  const plainMatch = contentDisposition.match(/filename="?([^";]+)"?/i);
  if (plainMatch?.[1]) return plainMatch[1];
  return fallback;
}

export async function downloadAggregatedAnalytics(
  payload: Omit<AggregateAnalyticsPayload, 'format'>,
  format: 'json' | 'csv' | 'zip'
): Promise<void> {
  const res = await fetch('/api/v1/analytics/aggregate', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ ...payload, format }),
  });
  if (!res.ok) {
    let msg = `HTTP ${res.status}`;
    let code: string | undefined;
    let parsedBody: Record<string, unknown> | undefined;
    try {
      const errBody = (await res.json()) as Record<string, unknown>;
      if (errBody && typeof errBody === 'object') {
        parsedBody = errBody;
        if (typeof errBody.error === 'string' && errBody.error.trim()) {
          msg = errBody.error;
        } else if (typeof errBody.message === 'string' && errBody.message.trim()) {
          msg = errBody.message;
        }
        if (typeof errBody.code === 'string' && errBody.code.trim()) {
          code = errBody.code;
        }
      }
    } catch {
      // non-JSON error body
    }
    throw new ApiError(msg, res.status, code, parsedBody);
  }

  const blob = await res.blob();
  const alignTag = payload.benchmark_align ?? 'union';
  const fallbackName = `prismbench_aggregate_${payload.job_ids.length}jobs_${alignTag}.${format}`;
  const filename = extractDownloadFilename(
    res.headers.get('content-disposition'),
    fallbackName
  );

  const objectUrl = URL.createObjectURL(blob);
  try {
    const anchor = document.createElement('a');
    anchor.href = objectUrl;
    anchor.download = filename;
    document.body.appendChild(anchor);
    anchor.click();
    document.body.removeChild(anchor);
  } finally {
    URL.revokeObjectURL(objectUrl);
  }
}

// =========================================================================
// PrismTraj One-Click Trajectory Audit Handoff
// =========================================================================

export interface PrismTrajStatusResponse {
  enabled: boolean;
  available: boolean;
  url: string;
  version?: string;
  datasets?: number;
  error?: string;
}

export interface OpenPrismTrajPayload {
  trial_id?: string;
  trial_a?: string;
  trial_b?: string;
  view?: 'workspace' | 'analytics' | 'compare' | 'search';
  sub?: 'pareto' | 'ab' | 'funnel';
  tab?: 'trace' | 'changes' | 'timeline' | 'raw';
}

export interface OpenPrismTrajResponse {
  url: string;
  dataset_id: string;
  mode: 'local_mount' | 'zip_upload';
  trial_count: number;
  resolved_trial_id?: string;
  resolved_trial_a?: string;
  resolved_trial_b?: string;
}

export class PrismTrajUnavailableError extends Error {
  code: string;
  url?: string;
  hint?: string;
  constructor(message: string, code: string, url?: string, hint?: string) {
    super(message);
    this.name = 'PrismTrajUnavailableError';
    this.code = code;
    this.url = url;
    this.hint = hint;
  }
}

export async function getPrismTrajStatus(): Promise<PrismTrajStatusResponse> {
  return apiJson<PrismTrajStatusResponse>('/api/v1/integrations/prismtraj');
}

export async function openJobInPrismTraj(
  jobId: string,
  payload?: OpenPrismTrajPayload
): Promise<OpenPrismTrajResponse> {
  const res = await fetch(
    `/api/v1/jobs/${encodeURIComponent(jobId)}/prismtraj`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload ?? {}),
    }
  );
  const text = await res.text();
  let parsed: Record<string, unknown> = {};
  try {
    parsed = text ? (JSON.parse(text) as Record<string, unknown>) : {};
  } catch {
    // ignore non-json
  }
  if (!res.ok) {
    const msg =
      typeof parsed.error === 'string' && parsed.error
        ? parsed.error
        : text || `HTTP ${res.status}`;
    if (
      res.status === 503 ||
      parsed.code === 'prismtraj_unreachable' ||
      parsed.code === 'prismtraj_disabled'
    ) {
      throw new PrismTrajUnavailableError(
        msg,
        typeof parsed.code === 'string' ? parsed.code : 'prismtraj_unreachable',
        typeof parsed.url === 'string' ? parsed.url : undefined,
        typeof parsed.hint === 'string' ? parsed.hint : undefined
      );
    }
    throw new Error(msg);
  }
  return parsed as unknown as OpenPrismTrajResponse;
}

export interface JobEventHandlers {
  onOpen?: () => void;
  onEventId?: (lastEventId: string) => void;
  onJobUpdated?: (job: Job) => void;
  onTrialUpdated?: (trial: Trial) => void;
  onTraceEvent?: (ev: TraceEvent) => void;
  onError?: () => void;
}

export interface SubscribeJobEventsOptions {
  lastEventId?: string | null;
}

export function subscribeJobEvents(
  jobId: string,
  handlers: JobEventHandlers,
  opts?: SubscribeJobEventsOptions
): () => void {
  const qs = opts?.lastEventId
    ? `?last_event_id=${encodeURIComponent(opts.lastEventId)}`
    : '';
  const es = new EventSource(`/api/v1/jobs/${encodeURIComponent(jobId)}/events${qs}`);

  const trackEventId = (e: Event) => {
    const evId = (e as MessageEvent).lastEventId;
    if (typeof evId === 'string' && evId.length > 0) {
      handlers.onEventId?.(evId);
    }
  };

  es.onopen = () => {
    handlers.onOpen?.();
  };

  es.addEventListener('job.updated', (e) => {
    trackEventId(e);
    try {
      const payload = JSON.parse((e as MessageEvent).data) as Job;
      handlers.onJobUpdated?.(payload);
    } catch {
      // ignore malformed event
    }
  });

  es.addEventListener('trial.updated', (e) => {
    trackEventId(e);
    try {
      const payload = JSON.parse((e as MessageEvent).data) as Trial;
      handlers.onTrialUpdated?.(payload);
    } catch {
      // ignore
    }
  });

  es.addEventListener('trace.event', (e) => {
    trackEventId(e);
    try {
      const payload = JSON.parse((e as MessageEvent).data) as TraceEvent;
      handlers.onTraceEvent?.(payload);
    } catch {
      // ignore
    }
  });

  es.onerror = () => {
    handlers.onError?.();
  };

  return () => {
    es.close();
  };
}

// =========================================================================
// Defensive Spec Extractors for Open prismd YAML/JSON Asset Specs
// =========================================================================

export function asRecord(v: unknown): Record<string, unknown> {
  return v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : {};
}

export function asString(v: unknown, fallback = ''): string {
  return typeof v === 'string' ? v : fallback;
}

export function asNumber(v: unknown, fallback = 0): number {
  return typeof v === 'number' && !Number.isNaN(v) ? v : fallback;
}

export function asBool(v: unknown, fallback = false): boolean {
  return typeof v === 'boolean' ? v : fallback;
}

export function asStringArray(v: unknown): string[] {
  if (!Array.isArray(v)) return [];
  return v.filter((x): x is string => typeof x === 'string');
}

export function getModelPricing(asset: AssetEnvelope): ModelPricing | null {
  const spec = asRecord(asset.spec);
  const pricing = asRecord(spec.pricing);
  if (Object.keys(pricing).length > 0 && (pricing.input !== undefined || pricing.output !== undefined)) {
    return {
      currency: asString(pricing.currency, 'USD').toUpperCase(),
      per_tokens: asNumber(pricing.per_tokens, 1_000_000),
      input: asNumber(pricing.input, 0),
      output: asNumber(pricing.output, 0),
      cache_read: pricing.cache_read !== undefined ? asNumber(pricing.cache_read) : undefined,
      cache_write: pricing.cache_write !== undefined ? asNumber(pricing.cache_write) : undefined,
      cache_write_1h:
        pricing.cache_write_1h !== undefined ? asNumber(pricing.cache_write_1h) : undefined,
    };
  }
  const legacy = asRecord(spec.pricing_per_1m_usd);
  if (Object.keys(legacy).length > 0 && (legacy.input !== undefined || legacy.output !== undefined)) {
    return {
      currency: 'USD',
      per_tokens: 1_000_000,
      input: asNumber(legacy.input, 0),
      output: asNumber(legacy.output, 0),
      cache_read: legacy.cached_input !== undefined ? asNumber(legacy.cached_input) : undefined,
      cache_write: legacy.cache_write !== undefined ? asNumber(legacy.cache_write) : undefined,
    };
  }
  return null;
}

export function getModelRoleMap(asset: AssetEnvelope): Record<string, string> | null {
  const spec = asRecord(asset.spec);
  const raw = asRecord(spec.slots);
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(raw)) {
    if (typeof v === 'string' && v.trim()) {
      out[k] = v;
    }
  }
  return Object.keys(out).length > 0 ? out : null;
}

export function getModelSlotsFromHarness(asset: AssetEnvelope): HarnessModelSlot[] {
  const spec = asRecord(asset.spec);
  const binding = asRecord(spec.model_binding);
  const rawSlots = asRecord(binding.model_slots);
  const entries = Object.entries(rawSlots);

  if (entries.length === 0) {
    const envVar = asString(binding.model_env, 'OPENAI_MODEL');
    return [
      {
        slot: 'primary',
        label: 'Primary',
        env_var: envVar,
        required: true,
      },
    ];
  }

  const out: HarnessModelSlot[] = entries.map(([slotKey, rawVal]) => {
    const obj = asRecord(rawVal);
    return {
      slot: slotKey,
      label: asString(obj.label, slotKey),
      env_var: asString(obj.env, asString(binding.model_env, '')),
      required: asBool(obj.required, slotKey === 'primary'),
      fallback_slot: asString(obj.fallback_slot) || undefined,
    };
  });

  out.sort((a, b) => (a.slot === 'primary' ? -1 : b.slot === 'primary' ? 1 : 0));
  return out;
}

export function getHarnessParamSpecs(
  asset?: AssetEnvelope | null
): Record<string, HarnessParamSpec> {
  if (!asset || !asset.spec) return {};
  const spec = asRecord(asset.spec);
  const rawParams = asRecord(spec.params);
  const out: Record<string, HarnessParamSpec> = {};

  for (const [paramKey, rawVal] of Object.entries(rawParams)) {
    const obj = asRecord(rawVal);
    const rawType = asString(obj.type).toLowerCase();
    if (rawType !== 'int' && rawType !== 'string' && rawType !== 'enum' && rawType !== 'bool') {
      continue;
    }

    let options: HarnessParamOption[] | undefined;
    if (Array.isArray(obj.options)) {
      options = obj.options
        .map((item): HarnessParamOption | null => {
          if (typeof item === 'string') return { value: item };
          const rec = asRecord(item);
          const val =
            typeof rec.value === 'string'
              ? rec.value
              : typeof rec.value === 'number' || typeof rec.value === 'boolean'
                ? String(rec.value)
                : '';
          if (!val) return null;
          const lbl = asString(rec.label);
          return lbl ? { value: val, label: lbl } : { value: val };
        })
        .filter((x): x is HarnessParamOption => x !== null);
    }

    let defaultVal: string | number | boolean | undefined;
    if (
      typeof obj.default === 'string' ||
      typeof obj.default === 'number' ||
      typeof obj.default === 'boolean'
    ) {
      defaultVal = obj.default;
    }

    out[paramKey] = {
      type: rawType,
      ...(asString(obj.label) ? { label: asString(obj.label) } : {}),
      ...(asString(obj.description) ? { description: asString(obj.description) } : {}),
      ...(defaultVal !== undefined ? { default: defaultVal } : {}),
      ...(typeof obj.min === 'number' && !Number.isNaN(obj.min) ? { min: obj.min } : {}),
      ...(typeof obj.max === 'number' && !Number.isNaN(obj.max) ? { max: obj.max } : {}),
      ...(options && options.length > 0 ? { options } : {}),
      ...(typeof obj.omit_when_zero === 'boolean' ? { omit_when_zero: obj.omit_when_zero } : {}),
      ...(typeof obj.omit_when_empty === 'boolean'
        ? { omit_when_empty: obj.omit_when_empty }
        : {}),
      ...(typeof obj.omit_when_default === 'boolean'
        ? { omit_when_default: obj.omit_when_default }
        : {}),
    };
  }

  return out;
}

export function getHarnessBuiltInPresets(asset?: AssetEnvelope | null): HarnessPresetDef[] {
  if (!asset || !asset.spec) return [];
  const spec = asRecord(asset.spec);
  const rawPresets = spec.presets;
  const out: HarnessPresetDef[] = [];

  if (Array.isArray(rawPresets)) {
    for (const entry of rawPresets) {
      const obj = asRecord(entry);
      const id = asString(obj.id).trim();
      const name = asString(obj.name).trim() || id;
      if (!id && !name) continue;
      out.push({
        id: id || name,
        name,
        ...(asString(obj.description) ? { description: asString(obj.description) } : {}),
        params: asRecord(obj.params),
      });
    }
  } else if (rawPresets && typeof rawPresets === 'object') {
    for (const [idKey, entry] of Object.entries(asRecord(rawPresets))) {
      const obj = asRecord(entry);
      const name = asString(obj.name).trim() || idKey;
      out.push({
        id: asString(obj.id).trim() || idKey,
        name,
        ...(asString(obj.description) ? { description: asString(obj.description) } : {}),
        params: asRecord(obj.params),
      });
    }
  }

  return out;
}

export function getHarnessPresetSpec(presetAsset: HarnessPresetAsset): {
  harness: string;
  params: Record<string, unknown>;
} {
  const spec = asRecord(presetAsset.spec);
  return {
    harness: asString(spec.harness).trim(),
    params: asRecord(spec.params),
  };
}

export function coerceHarnessParamValue(
  raw: unknown,
  spec?: HarnessParamSpec
): HarnessParamValue | null {
  if (raw === null || raw === undefined) return null;
  if (!spec) {
    if (typeof raw === 'string' || typeof raw === 'number' || typeof raw === 'boolean') {
      return raw;
    }
    return String(raw);
  }
  switch (spec.type) {
    case 'bool': {
      if (typeof raw === 'boolean') return raw;
      if (typeof raw === 'string') {
        const low = raw.trim().toLowerCase();
        if (low === 'true' || low === '1') return true;
        if (low === 'false' || low === '0') return false;
      }
      if (typeof raw === 'number') return raw !== 0;
      return null;
    }
    case 'int': {
      const num = typeof raw === 'number' ? raw : Number(String(raw).trim());
      if (!Number.isFinite(num) || !Number.isInteger(num)) return null;
      return num;
    }
    case 'enum':
    case 'string': {
      const str = String(raw);
      return str;
    }
  }
}

export function normalizePresetParams(
  rawParams: Record<string, unknown>,
  paramSpecs: Record<string, HarnessParamSpec>
): Record<string, HarnessParamValue[]> {
  const out: Record<string, HarnessParamValue[]> = {};
  for (const [paramKey, rawVal] of Object.entries(rawParams)) {
    const spec = paramSpecs[paramKey];
    const list = Array.isArray(rawVal) ? rawVal : [rawVal];
    const coerced: HarnessParamValue[] = [];
    for (const item of list) {
      const val = coerceHarnessParamValue(item, spec);
      if (val !== null && !coerced.some((existing) => existing === val)) {
        coerced.push(val);
      }
    }
    if (coerced.length > 0) {
      out[paramKey] = coerced;
    }
  }
  return out;
}

export function getNetProfileMode(asset: AssetEnvelope): NetMode {
  const mode = asString(asRecord(asset.spec).mode, 'offline');
  if (mode === 'filtered_egress' || mode === 'full' || mode === 'offline') return mode;
  return 'offline';
}

export function getNetSwitches(asset: AssetEnvelope): NetSwitches {
  const spec = asRecord(asset.spec);
  const modules = asRecord(spec.modules);
  return {
    domain_url_filter: asBool(asRecord(modules.domain_url_filter).enabled, false),
    time_cutoff: asBool(asRecord(modules.time_cutoff).enabled, false),
    content_guard: asBool(asRecord(modules.content_guard).enabled, false),
  };
}

export function getDefaultNetModulesConfig(asset?: AssetEnvelope): NetModulesConfig {
  if (!asset) {
    return {
      domain_url_filter: true,
      time_cutoff: false,
      time_cutoff_engine: 'rule',
      content_guard: true,
      content_guard_engine: 'rule',
      reviewer_disable_thinking: true,
    };
  }
  const spec = asRecord(asset.spec);
  const modules = asRecord(spec.modules);
  const tcMod = asRecord(modules.time_cutoff);
  const cgMod = asRecord(modules.content_guard);
  return {
    domain_url_filter: asBool(asRecord(modules.domain_url_filter).enabled, true),
    // time_cutoff defaults OFF unless explicitly requested
    time_cutoff: false,
    time_cutoff_engine: asString(tcMod.engine) === 'llm' ? 'llm' : 'rule',
    content_guard: asBool(cgMod.enabled, true),
    content_guard_engine: asString(cgMod.engine) === 'llm' ? 'llm' : 'rule',
    reviewer_disable_thinking: true,
  };
}

export function isDirectLLMHarness(asset?: AssetEnvelope | null): boolean {
  if (!asset || !asset.spec) return false;
  return asString(asRecord(asset.spec).execution_mode).toLowerCase() === 'direct_llm';
}

export function benchmarkSupportsNoHarness(asset?: AssetEnvelope | null): boolean {
  if (!asset || !asset.spec) return false;
  const spec = asRecord(asset.spec);
  if (spec.supports_no_harness === true) return true;
  const prismToml = asRecord(spec.prism_toml);
  const rt = asRecord(prismToml.runtime);
  return rt.supports_no_harness === true;
}

export function getBenchmarkEvaluationSpec(
  asset?: AssetEnvelope | null
): EvaluationSpec | null {
  if (!asset || !asset.spec) return null;
  const spec = asRecord(asset.spec);
  const rawEval = spec.evaluation ?? asRecord(spec.prism_toml).evaluation;
  if (!rawEval || typeof rawEval !== 'object' || Array.isArray(rawEval)) return null;
  return rawEval as EvaluationSpec;
}

export function getTrialDisplayStatus(trial: Pick<Trial, 'status' | 'reward'>): DisplayTrialStatus {
  if (trial.status === 'pending') return 'pending';
  if (trial.status === 'running' || trial.status === 'starting') return 'running';
  if (trial.status === 'paused') return 'paused';
  if (trial.status === 'grading') return 'grading';
  if (trial.status === 'cancelled' || trial.status === 'canceled') return 'cancelled';
  if (trial.status === 'failed') return 'error';
  if (trial.status === 'completed') {
    if (!trial.reward || trial.reward.status === 'pending_evaluation') {
      return 'pending_evaluation';
    }
    const rewardStatus = (trial.reward.status ?? '').trim().toLowerCase();
    if (rewardStatus === 'evaluated') return 'evaluated';
    if (rewardStatus === 'pass') return 'passed';
    if (rewardStatus === 'fail' || rewardStatus === 'timeout') return 'failed';
    if (trial.reward.passed) return 'passed';
    return 'failed';
  }
  return 'error';
}

export function getAttemptDisplayStatus(attempt: Pick<Attempt, 'state' | 'reward'>): DisplayTrialStatus {
  return getTrialDisplayStatus({ status: attempt.state, reward: attempt.reward });
}

export function computeAttemptDurationMs(attempt: Attempt, nowMs?: number): number {
  if (Array.isArray(attempt.slices) && attempt.slices.length > 0) {
    let total = 0;
    const now = nowMs ?? Date.now();
    for (const slice of attempt.slices) {
      const start = Date.parse(slice.started_at || '');
      if (Number.isNaN(start) || start <= 0) continue;
      if (slice.ended_at) {
        const end = Date.parse(slice.ended_at);
        if (!Number.isNaN(end) && end >= start) {
          total += end - start;
        }
      } else if (attempt.state === 'running') {
        total += Math.max(0, now - start);
      }
    }
    if (total > 0) return total;
  }
  if (typeof attempt.duration_ms === 'number' && attempt.duration_ms > 0) {
    return attempt.duration_ms;
  }
  if (attempt.started_at && attempt.finished_at) {
    const start = Date.parse(attempt.started_at);
    const end = Date.parse(attempt.finished_at);
    if (!Number.isNaN(start) && !Number.isNaN(end) && end >= start) {
      return end - start;
    }
  }
  return 0;
}

export async function fetchHostMetrics(): Promise<HostMetricsSnapshot> {
  return apiJson<HostMetricsSnapshot>('/api/v1/system/metrics');
}

export function computeTraceOffsets(events: TraceEvent[]): TraceEvent[] {
  if (events.length === 0) return [];
  const parsed = events.map((e) => {
    const t = Date.parse(e.ts);
    return Number.isNaN(t) ? 0 : t;
  });
  const validTimes = parsed.filter((t) => t > 0);
  const minTs = validTimes.length > 0 ? Math.min(...validTimes) : 0;
  return events.map((ev, idx) => ({
    ...ev,
    offset_ms:
      minTs > 0 && parsed[idx] > 0
        ? Math.max(0, parsed[idx] - minTs)
        : idx * 500,
  }));
}
