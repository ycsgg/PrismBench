export interface HealthStatus {
  online: boolean;
  version?: string;
  uptime_sec?: number;
  storage?: string;
  error?: string;
}

export async function checkPrismdHealth(): Promise<HealthStatus> {
  try {
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), 1800);
    const res = await fetch('/api/v1/health', { signal: controller.signal });
    clearTimeout(timer);
    if (!res.ok) {
      return { online: false, error: `HTTP ${res.status}` };
    }
    const data = (await res.json()) as {
      status?: string;
      version?: string;
      uptime_sec?: number;
      storage?: string;
    };
    return {
      online: data.status === 'ok' || res.ok,
      version: data.version ?? '0.1.0',
      uptime_sec: data.uptime_sec ?? 0,
      storage: data.storage ?? 'sqlite',
    };
  } catch (err) {
    return {
      online: false,
      error: err instanceof Error ? err.message : 'Connection refused (:8420)',
    };
  }
}

export async function postLiveCompile(yamlText: string): Promise<unknown | null> {
  try {
    const res = await fetch('/api/v1/experiments/compile', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ yaml: yamlText }),
    });
    if (!res.ok) return null;
    return await res.json();
  } catch {
    return null;
  }
}

export async function postLiveJob(yamlText: string): Promise<unknown | null> {
  try {
    const res = await fetch('/api/v1/jobs', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ yaml: yamlText }),
    });
    if (!res.ok) return null;
    return await res.json();
  } catch {
    return null;
  }
}
