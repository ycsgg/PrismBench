import React, { useCallback, useEffect, useState } from 'react';
import {
  AlertTriangle,
  Box,
  Cpu,
  HardDrive,
  MemoryStick,
  RefreshCw,
  Server,
} from 'lucide-react';
import type { HostMetricsSnapshot } from '../types/prism';
import { fetchHostMetrics } from '../utils/apiClient';
import { useI18n } from '../i18n';

const POLL_INTERVAL_MS = 5000;

function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B';
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
  let idx = 0;
  let val = bytes;
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024;
    idx++;
  }
  return `${val.toFixed(idx >= 3 ? 1 : 0)} ${units[idx]}`;
}

function barColor(pct: number, warn: number, crit: number): string {
  if (pct >= crit) return 'bg-rose-500';
  if (pct >= warn) return 'bg-amber-500';
  return 'bg-emerald-500';
}

function textColor(pct: number, warn: number, crit: number): string {
  if (pct >= crit) return 'text-rose-600 dark:text-rose-400';
  if (pct >= warn) return 'text-amber-600 dark:text-amber-400';
  return 'text-[var(--pb-text)]';
}

export const HostStatusPanel: React.FC = () => {
  const { t } = useI18n();
  const hm = t.overview.hostMonitor;

  const [metrics, setMetrics] = useState<HostMetricsSnapshot | null>(null);
  const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const loadMetrics = useCallback(
    async (manual = false) => {
      if (manual) setRefreshing(true);
      try {
        const snap = await fetchHostMetrics();
        setMetrics(snap);
        setError(null);
      } catch (err) {
        setError(err instanceof Error ? err.message : hm.loadFailed);
      } finally {
        if (manual) setRefreshing(false);
      }
    },
    [hm.loadFailed]
  );

  useEffect(() => {
    void loadMetrics(false);
    const timer = window.setInterval(() => {
      if (typeof document !== 'undefined' && document.visibilityState === 'hidden') {
        return;
      }
      void loadMetrics(false);
    }, POLL_INTERVAL_MS);

    const onVisibility = () => {
      if (document.visibilityState === 'visible') {
        void loadMetrics(false);
      }
    };
    document.addEventListener('visibilitychange', onVisibility);
    return () => {
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', onVisibility);
    };
  }, [loadMetrics]);

  const status = metrics?.status ?? 'healthy';
  const statusMeta =
    status === 'critical'
      ? {
          label: hm.statusCritical,
          badge:
            'border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300',
          dot: 'bg-rose-500 animate-pulse',
          border: 'border-rose-300/80 dark:border-rose-800/80',
        }
      : status === 'warning'
        ? {
            label: hm.statusWarning,
            badge:
              'border-amber-300 dark:border-amber-800 bg-amber-50 dark:bg-amber-950/60 text-amber-700 dark:text-amber-300',
            dot: 'bg-amber-500 animate-pulse',
            border: 'border-amber-300/80 dark:border-amber-800/80',
          }
        : {
            label: hm.statusHealthy,
            badge:
              'border-emerald-200 dark:border-emerald-800 bg-emerald-50 dark:bg-emerald-950/50 text-emerald-700 dark:text-emerald-300',
            dot: 'bg-emerald-500',
            border: '',
          };

  const hasLoad =
    metrics != null &&
    typeof metrics.cpu.load_1m === 'number' &&
    typeof metrics.cpu.load_5m === 'number' &&
    typeof metrics.cpu.load_15m === 'number';
  const cpuBarPct =
    metrics == null
      ? 0
      : typeof metrics.cpu.usage_percent === 'number'
        ? metrics.cpu.usage_percent
        : hasLoad && metrics.cpu.cores > 0
          ? Math.min(100, ((metrics.cpu.load_1m ?? 0) / metrics.cpu.cores) * 100)
          : 0;
  const cpuHeadline =
    metrics == null
      ? '—'
      : typeof metrics.cpu.usage_percent === 'number'
        ? `${metrics.cpu.usage_percent.toFixed(1)}%`
        : hasLoad
          ? `${(metrics.cpu.load_1m ?? 0).toFixed(2)}`
          : '—';

  const alerts = metrics?.alerts ?? [];

  return (
    <section className={`surface-card rounded-xl p-4 space-y-3 ${statusMeta.border}`}>
      {/* Header Strip */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2.5 min-w-0">
          <div className="inline-flex items-center gap-1.5 text-[14px] font-bold tracking-tight">
            <Server className="w-4 h-4 text-blue-600 dark:text-blue-400 shrink-0" />
            <span>{hm.title}</span>
          </div>
          {metrics && (
            <>
              <span
                className={`inline-flex items-center gap-1.5 px-2 py-0.5 rounded-full border text-[11.5px] font-semibold ${statusMeta.badge}`}
              >
                <span className={`w-1.5 h-1.5 rounded-full ${statusMeta.dot}`} />
                {statusMeta.label}
              </span>
              <span className="font-mono text-[11.5px] px-2 py-0.5 rounded bg-slate-100 dark:bg-slate-800/80 text-[var(--pb-text-secondary)]">
                {metrics.hostname || 'localhost'} · {metrics.os}/{metrics.arch}
              </span>
            </>
          )}
        </div>

        <div className="flex items-center gap-2 text-[11.5px] text-[var(--pb-text-muted)]">
          {metrics?.collected_at && (
            <span className="font-mono tabular-nums">
              {new Date(metrics.collected_at).toLocaleTimeString()}
            </span>
          )}
          <button
            type="button"
            onClick={() => void loadMetrics(true)}
            title={t.common.refresh}
            className="inline-flex items-center justify-center p-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[var(--pb-text-secondary)] cursor-pointer transition"
          >
            <RefreshCw className={`w-3.5 h-3.5 ${refreshing ? 'animate-spin' : ''}`} />
          </button>
        </div>
      </div>

      {/* Error / Alert Banner */}
      {error && !metrics && (
        <div className="rounded-lg border border-rose-200 dark:border-rose-800 bg-rose-50/80 dark:bg-rose-950/40 px-3 py-2 text-[12.5px] text-rose-700 dark:text-rose-300 flex items-center gap-2">
          <AlertTriangle className="w-4 h-4 shrink-0" />
          <span>
            {hm.loadFailed}: {error}
          </span>
        </div>
      )}

      {alerts.length > 0 && (
        <div
          className={`rounded-lg border px-3 py-2 text-[12px] flex flex-wrap items-center gap-x-4 gap-y-1 ${
            status === 'critical'
              ? 'border-rose-300 dark:border-rose-800 bg-rose-50/90 dark:bg-rose-950/50 text-rose-800 dark:text-rose-200'
              : 'border-amber-300 dark:border-amber-800 bg-amber-50/90 dark:bg-amber-950/50 text-amber-800 dark:text-amber-200'
          }`}
        >
          <span className="inline-flex items-center gap-1.5 font-semibold shrink-0">
            <AlertTriangle className="w-3.5 h-3.5" />
            {statusMeta.label}:
          </span>
          {alerts.map((a) => (
            <span key={a.code} className="font-mono">
              {a.message}
            </span>
          ))}
        </div>
      )}

      {/* 4-Card Resource Grid: RAM, CPU, Disk, Docker */}
      {!metrics ? (
        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3">
          {[0, 1, 2, 3].map((i) => (
            <div
              key={i}
              className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface)] p-3 h-[76px] animate-pulse"
            />
          ))}
        </div>
      ) : (
        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3">
          {/* 1. RAM */}
          <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface)] p-3 space-y-2">
            <div className="flex items-center justify-between gap-1 text-[12px] text-[var(--pb-text-muted)]">
              <span className="inline-flex items-center gap-1.5 font-medium">
                <MemoryStick className="w-3.5 h-3.5 text-blue-600 dark:text-blue-400" />
                {hm.memory}
              </span>
              <span
                className={`font-mono font-bold tabular-nums ${textColor(
                  metrics.memory.used_percent,
                  80,
                  90
                )}`}
              >
                {metrics.memory.used_percent.toFixed(1)}%
              </span>
            </div>
            <div className="h-1.5 w-full rounded-full bg-slate-200/80 dark:bg-slate-800 overflow-hidden">
              <div
                className={`h-full rounded-full transition-all duration-300 ${barColor(
                  metrics.memory.used_percent,
                  80,
                  90
                )}`}
                style={{ width: `${Math.min(100, Math.max(0, metrics.memory.used_percent))}%` }}
              />
            </div>
            <div className="flex items-center justify-between gap-1 font-mono text-[11.5px] text-[var(--pb-text-muted)] tabular-nums">
              <span>
                {formatBytes(metrics.memory.used_bytes)} / {formatBytes(metrics.memory.total_bytes)}
              </span>
              <span>
                {hm.available} {formatBytes(metrics.memory.available_bytes)}
              </span>
            </div>
          </div>

          {/* 2. CPU */}
          <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface)] p-3 space-y-2">
            <div className="flex items-center justify-between gap-1 text-[12px] text-[var(--pb-text-muted)]">
              <span className="inline-flex items-center gap-1.5 font-medium">
                <Cpu className="w-3.5 h-3.5 text-indigo-600 dark:text-indigo-400" />
                {hm.cpu}
              </span>
              <span
                className={`font-mono font-bold tabular-nums ${textColor(cpuBarPct, 85, 95)}`}
              >
                {cpuHeadline}
              </span>
            </div>
            <div className="h-1.5 w-full rounded-full bg-slate-200/80 dark:bg-slate-800 overflow-hidden">
              <div
                className={`h-full rounded-full transition-all duration-300 ${barColor(
                  cpuBarPct,
                  85,
                  95
                )}`}
                style={{ width: `${Math.min(100, Math.max(0, cpuBarPct))}%` }}
              />
            </div>
            <div className="flex items-center justify-between gap-1 font-mono text-[11.5px] text-[var(--pb-text-muted)] tabular-nums">
              <span>
                {hasLoad
                  ? `${hm.loadLabel} ${metrics.cpu.load_1m!.toFixed(2)} / ${metrics.cpu.load_5m!.toFixed(2)} / ${metrics.cpu.load_15m!.toFixed(2)}`
                  : `${metrics.cpu.cores} ${hm.coresUnit}`}
              </span>
              {hasLoad && (
                <span>
                  {metrics.cpu.cores} {hm.coresUnit}
                </span>
              )}
            </div>
          </div>

          {/* 3. Disk */}
          <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface)] p-3 space-y-2">
            <div className="flex items-center justify-between gap-1 text-[12px] text-[var(--pb-text-muted)]">
              <span className="inline-flex items-center gap-1.5 font-medium">
                <HardDrive className="w-3.5 h-3.5 text-sky-600 dark:text-sky-400" />
                {hm.disk}
              </span>
              <span
                className={`font-mono font-bold tabular-nums ${textColor(
                  metrics.disk.used_percent,
                  85,
                  92
                )}`}
              >
                {metrics.disk.used_percent.toFixed(1)}%
              </span>
            </div>
            <div className="h-1.5 w-full rounded-full bg-slate-200/80 dark:bg-slate-800 overflow-hidden">
              <div
                className={`h-full rounded-full transition-all duration-300 ${barColor(
                  metrics.disk.used_percent,
                  85,
                  92
                )}`}
                style={{ width: `${Math.min(100, Math.max(0, metrics.disk.used_percent))}%` }}
              />
            </div>
            <div className="flex items-center justify-between gap-1 font-mono text-[11.5px] text-[var(--pb-text-muted)] tabular-nums">
              <span>
                {formatBytes(metrics.disk.used_bytes)} / {formatBytes(metrics.disk.total_bytes)}
              </span>
              <span>
                {hm.available} {formatBytes(metrics.disk.available_bytes)}
              </span>
            </div>
          </div>

          {/* 4. Docker */}
          <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface)] p-3 space-y-2">
            <div className="flex items-center justify-between gap-1 text-[12px] text-[var(--pb-text-muted)]">
              <span className="inline-flex items-center gap-1.5 font-medium">
                <Box className="w-3.5 h-3.5 text-teal-600 dark:text-teal-400" />
                {hm.docker}
              </span>
              <span className="font-mono font-bold tabular-nums text-[var(--pb-text)]">
                {metrics.docker.available ? metrics.docker.running_containers : '—'}
              </span>
            </div>
            <div className="font-mono text-[11.5px] text-[var(--pb-text-muted)] tabular-nums space-y-1">
              {metrics.docker.available ? (
                <>
                  <div className="flex items-center justify-between gap-1">
                    <span>{hm.prismManaged}</span>
                    <span>{metrics.docker.prism_containers}</span>
                  </div>
                  <div className="flex items-center justify-between gap-1">
                    <span>{hm.totalContainers}</span>
                    <span>{metrics.docker.running_containers}</span>
                  </div>
                </>
              ) : (
                <div
                  className="text-amber-600 dark:text-amber-400 truncate"
                  title={metrics.docker.error}
                >
                  {hm.dockerUnavailable}
                </div>
              )}
            </div>
          </div>
        </div>
      )}
    </section>
  );
};
