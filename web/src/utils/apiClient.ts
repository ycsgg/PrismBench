import { DOCK_ORDER } from '../data/dockMeta';
import type {
  AssetEnvelope,
  DisplayTrialStatus,
  DockKind,
  HarnessModelSlot,
  Job,
  NetMode,
  NetSwitches,
  RunMode,
  TraceEvent,
  Trial,
} from '../types/prism';

// =========================================================================
// REST + SSE Client for Live prismd (/api/v1/*)
// =========================================================================

async function apiJson<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, init);
  if (!res.ok) {
    let msg = `HTTP ${res.status}`;
    try {
      const errBody = (await res.json()) as { error?: string };
      if (errBody?.error) msg = errBody.error;
    } catch {
      // ignore
    }
    throw new Error(msg);
  }
  return (await res.json()) as T;
}

export async function fetchAllAssets(): Promise<Record<DockKind, AssetEnvelope[]>> {
  const data = await apiJson<{ items?: AssetEnvelope[] }>('/api/v1/assets');
  const grouped: Record<DockKind, AssetEnvelope[]> = {
    model: [],
    harness: [],
    prompt: [],
    context: [],
    toolset: [],
    net_profile: [],
    benchmark: [],
  };
  for (const item of data.items ?? []) {
    if (DOCK_ORDER.includes(item.kind)) {
      grouped[item.kind].push(item);
    }
  }
  return grouped;
}

export async function updateAsset(asset: AssetEnvelope): Promise<AssetEnvelope> {
  return apiJson<AssetEnvelope>(`/api/v1/assets/${encodeURIComponent(asset.kind)}/${encodeURIComponent(asset.id)}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(asset),
  });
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
    pass_rate: number;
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

export async function fetchTrialTraces(trialId: string): Promise<TraceEvent[]> {
  const data = await apiJson<{ count?: number; items?: TraceEvent[] }>(
    `/api/v1/trials/${encodeURIComponent(trialId)}/traces`
  );
  return computeTraceOffsets(data.items ?? []);
}

export function downloadTrialAtif(trialId: string): void {
  const url = `/api/v1/trials/${encodeURIComponent(trialId)}/atif`;
  const anchor = document.createElement('a');
  anchor.href = url;
  anchor.download = `${trialId}_trajectory.json`;
  document.body.appendChild(anchor);
  anchor.click();
  document.body.removeChild(anchor);
}

export interface JobEventHandlers {
  onJobUpdated?: (job: Job) => void;
  onTrialUpdated?: (trial: Trial) => void;
  onTraceEvent?: (ev: TraceEvent) => void;
  onError?: () => void;
}

export function subscribeJobEvents(jobId: string, handlers: JobEventHandlers): () => void {
  const es = new EventSource(`/api/v1/jobs/${encodeURIComponent(jobId)}/events`);

  es.addEventListener('job.updated', (e) => {
    try {
      const payload = JSON.parse((e as MessageEvent).data) as Job;
      handlers.onJobUpdated?.(payload);
    } catch {
      // ignore malformed event
    }
  });

  es.addEventListener('trial.updated', (e) => {
    try {
      const payload = JSON.parse((e as MessageEvent).data) as Trial;
      handlers.onTrialUpdated?.(payload);
    } catch {
      // ignore
    }
  });

  es.addEventListener('trace.event', (e) => {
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
    snapshot_cache: asBool(asRecord(modules.snapshot_cache).enabled, false),
  };
}

export function toggleNetSwitchInAsset(
  asset: AssetEnvelope,
  sw: keyof NetSwitches
): AssetEnvelope {
  const spec = asRecord(asset.spec);
  const modules = asRecord(spec.modules);
  const mod = asRecord(modules[sw]);
  const nextEnabled = !asBool(mod.enabled, false);
  return {
    ...asset,
    spec: {
      ...spec,
      modules: {
        ...modules,
        [sw]: {
          ...mod,
          enabled: nextEnabled,
        },
      },
    },
  };
}

export function getTrialDisplayStatus(trial: Trial): DisplayTrialStatus {
  if (trial.post_search_abandoned) return 'abandoned';
  if (trial.status === 'pending') return 'pending';
  if (trial.status === 'running') return 'running';
  if (trial.status === 'grading') return 'grading';
  if (trial.status === 'cancelled' || trial.status === 'canceled') return 'cancelled';
  if (trial.status === 'failed') return 'failed';
  if (trial.status === 'completed') {
    if (trial.reward && trial.reward.passed) return 'passed';
    if (trial.reward && !trial.reward.passed) return 'failed';
    return 'passed';
  }
  return 'failed';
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
