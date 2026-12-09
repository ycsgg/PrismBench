import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  AlertTriangle,
  BarChart3,
  CheckCircle2,
  ChevronDown,
  Cpu,
  Download,
  ExternalLink,
  FileArchive,
  FileJson,
  FileSpreadsheet,
  Flame,
  GitCompare,
  Globe,
  Layers,
  Package,
  Sparkles,
  Terminal,
  XCircle,
  Zap,
} from 'lucide-react';
import type { ArenaLeaderboardRow, Deliverable, Job, TraceEvent, Trial } from '../types/prism';
import {
  downloadTrialAtif,
  fetchTrialTraces,
  formatNativeCost,
  getArenaLeaderboard,
  getTrialDeliverables,
  getTrialDisplayStatus,
  type OpenPrismTrajPayload,
} from '../utils/apiClient';
import {
  formatTrialOptionLabel,
  formatWallClock,
  orderedAxisKeys,
} from '../utils/trialFormat';
import { DeliverablePreview } from '../components/DeliverablePreview';
import { useI18n } from '../i18n';

export type AnalyticsSubTab = 'matrix' | 'trace' | 'diff';

interface AnalyticsViewProps {
  jobs: Job[];
  selectedJobId: string | null;
  trials: Trial[];
  loading: boolean;
  onSelectJob: (jobId: string) => void;
  subTab: AnalyticsSubTab;
  onChangeSubTab: (tab: AnalyticsSubTab) => void;
  selectedTrialId: string | null;
  onSelectTrialId: (trialId: string) => void;
  onOpenInPrismTraj?: (jobId: string, opts?: OpenPrismTrajPayload) => void;
  openingPrismTraj?: boolean;
}

interface CellMetrics {
  count: number;
  gradedCount: number;
  pendingEvalCount: number;
  passRate: number;
  passAtK: number | null;
  passRateStdDev: number | null;
  avgCost: number;
  currency: string;
  avgTokens: number;
  cachePct: number;
  avgTurns: number;
  avgTools: number;
  avgDurationMs: number;
  durationStdDevMs: number | null;
  avgTtftMs: number | null;
  avgTps: number | null;
  searchCoverage: number;
  abandonRate: number;
}

function trialCellIdentity(tr: Trial): string {
  if (tr.group_key) return tr.group_key;
  return Object.entries(tr.axes ?? {})
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([k, v]) => `${k}=${v}`)
    .join('|');
}

function unbiasedPassAtK(n: number, c: number, k: number): number {
  if (n <= 0 || k <= 0) return 0;
  if (c <= 0) return 0;
  const effK = Math.min(k, n);
  if (n - c < effK) return 1;
  let probFail = 1;
  for (let i = 0; i < effK; i++) {
    probFail *= (n - c - i) / (n - i);
  }
  return 1 - probFail;
}

function computeStdDev(values: number[]): number | null {
  if (values.length <= 1) return null;
  const mean = values.reduce((s, v) => s + v, 0) / values.length;
  const variance = values.reduce((s, v) => s + (v - mean) ** 2, 0) / values.length;
  return Math.sqrt(variance);
}

function formatTtft(ms: number | null): string {
  if (ms == null || ms <= 0) return '—';
  if (ms < 1000) return `${Math.round(ms)}ms`;
  return `${(ms / 1000).toFixed(2)}s`;
}

function getAxisVal(tr: Trial, axis: string): string {
  if (axis === 'group_key') return tr.group_key || 'default';
  return tr.axes?.[axis] || '—';
}

function aggregateTrials(trials: Trial[], repeatK = 1): CellMetrics {
  const n = Math.max(1, trials.length);
  const statuses = trials.map((tr) => getTrialDisplayStatus(tr));
  const gradedCount = statuses.filter(
    (s) => s === 'passed' || s === 'failed' || s === 'abandoned'
  ).length;
  const pendingEvalCount = statuses.filter((s) => s === 'pending_evaluation').length;
  const passed = statuses.filter((s) => s === 'passed').length;
  const avgCost = trials.reduce((s, tr) => s + (tr.cost_native ?? tr.cost_usd ?? 0), 0) / n;
  const currency = trials.find((tr) => tr.currency)?.currency ?? 'USD';
  const totalIn = trials.reduce((s, tr) => s + (tr.input_tokens || 0), 0);
  const totalOut = trials.reduce((s, tr) => s + (tr.output_tokens || 0), 0);
  const totalCached = trials.reduce((s, tr) => s + (tr.cached_tokens || 0), 0);
  const avgTurns = trials.reduce((s, tr) => s + (tr.turns || 0), 0) / n;
  const avgTools = trials.reduce((s, tr) => s + (tr.tool_calls || 0), 0) / n;
  const avgDurationMs = trials.reduce((s, tr) => s + (tr.duration_ms || 0), 0) / n;
  const ttftList = trials
    .map((tr) => tr.avg_ttft_ms)
    .filter((v): v is number => typeof v === 'number' && v > 0);
  const tpsList = trials
    .map((tr) => tr.tps)
    .filter((v): v is number => typeof v === 'number' && v > 0);
  const avgTtftMs =
    ttftList.length > 0 ? ttftList.reduce((s, v) => s + v, 0) / ttftList.length : null;
  const avgTps =
    tpsList.length > 0 ? tpsList.reduce((s, v) => s + v, 0) / tpsList.length : null;
  const withSearch = trials.filter((tr) => (tr.net_requests || 0) > 0).length;
  const abandoned = trials.filter((tr) => tr.post_search_abandoned).length;

  // Repeat stability metrics (Pass@k & ± σ across repeat indices)
  let passAtK: number | null = null;
  let passRateStdDev: number | null = null;
  let durationStdDevMs: number | null = null;

  if (repeatK > 1) {
    // Pass@k across unique (group, benchmark) cells
    const byCell = new Map<string, { total: number; passed: number }>();
    const byRepeatPass = new Map<number, { total: number; passed: number }>();
    const byRepeatDur = new Map<number, number[]>();

    trials.forEach((tr, idx) => {
      const st = statuses[idx];
      const rep = tr.repeat_index || 1;
      if ((tr.duration_ms || 0) > 0) {
        const list = byRepeatDur.get(rep) ?? [];
        list.push(tr.duration_ms);
        byRepeatDur.set(rep, list);
      }
      if (st === 'passed' || st === 'failed' || st === 'abandoned') {
        const ck = trialCellIdentity(tr);
        const cur = byCell.get(ck) ?? { total: 0, passed: 0 };
        cur.total += 1;
        if (st === 'passed') cur.passed += 1;
        byCell.set(ck, cur);

        const rCur = byRepeatPass.get(rep) ?? { total: 0, passed: 0 };
        rCur.total += 1;
        if (st === 'passed') rCur.passed += 1;
        byRepeatPass.set(rep, rCur);
      }
    });

    if (byCell.size > 0) {
      let sumProb = 0;
      for (const cell of byCell.values()) {
        sumProb += unbiasedPassAtK(cell.total, cell.passed, repeatK);
      }
      passAtK = (sumProb / byCell.size) * 100;
    }

    const repeatPassRates = Array.from(byRepeatPass.values())
      .filter((r) => r.total > 0)
      .map((r) => (r.passed / r.total) * 100);
    passRateStdDev = computeStdDev(repeatPassRates);

    const repeatAvgDurs = Array.from(byRepeatDur.values())
      .filter((arr) => arr.length > 0)
      .map((arr) => arr.reduce((s, v) => s + v, 0) / arr.length);
    durationStdDevMs = computeStdDev(repeatAvgDurs);
  }

  return {
    count: trials.length,
    gradedCount,
    pendingEvalCount,
    passRate: gradedCount > 0 ? (passed / gradedCount) * 100 : 0,
    passAtK,
    passRateStdDev,
    avgCost,
    currency,
    avgTokens: (totalIn + totalOut) / n,
    cachePct: totalIn > 0 ? (totalCached / totalIn) * 100 : 0,
    avgTurns,
    avgTools,
    avgDurationMs,
    durationStdDevMs,
    avgTtftMs,
    avgTps,
    searchCoverage: (withSearch / n) * 100,
    abandonRate: (abandoned / n) * 100,
  };
}

export const AnalyticsView: React.FC<AnalyticsViewProps> = ({
  jobs,
  selectedJobId,
  trials,
  loading,
  onSelectJob,
  subTab,
  onChangeSubTab,
  selectedTrialId,
  onSelectTrialId,
  onOpenInPrismTraj,
  openingPrismTraj,
}) => {
  const { t, locale } = useI18n();
  const job = jobs.find((j) => j.id === selectedJobId) ?? jobs[0] ?? null;

  // Detect varying vs constant axes across the job's trials
  const rawAxisKeys = useMemo(() => orderedAxisKeys(trials), [trials]);

  const varyingAxes = useMemo(
    () =>
      rawAxisKeys.filter((ax) => {
        const uniq = new Set(trials.map((tr) => tr.axes?.[ax] || ''));
        return uniq.size > 1;
      }),
    [rawAxisKeys, trials]
  );

  const constantAxes = useMemo(() => {
    if (trials.length === 0) return [] as Array<{ key: string; value: string }>;
    return rawAxisKeys
      .filter((ax) => {
        const uniq = new Set(trials.map((tr) => tr.axes?.[ax] || ''));
        return uniq.size === 1;
      })
      .map((ax) => ({ key: ax, value: trials[0]?.axes?.[ax] || '—' }))
      .filter((item) => Boolean(item.value && item.value !== '—'));
  }, [rawAxisKeys, trials]);

  // Prioritize varying non-benchmark axes first in dropdowns
  const availableAxes = useMemo(() => {
    const varyingNonBench = varyingAxes.filter((ax) => ax !== 'benchmark');
    const rest = rawAxisKeys.filter(
      (ax) => !varyingNonBench.includes(ax) && ax !== 'benchmark'
    );
    const out = [...varyingNonBench];
    if (rawAxisKeys.includes('benchmark')) out.push('benchmark');
    out.push('group_key');
    out.push(...rest);
    return out;
  }, [rawAxisKeys, varyingAxes]);

  // Default row axis strictly to a varying non-benchmark axis when available
  const defaultRowAxis = useMemo(() => {
    const firstVaryingNonBench = varyingAxes.find((ax) => ax !== 'benchmark');
    if (firstVaryingNonBench) return firstVaryingNonBench;
    if (varyingAxes.length > 0) return varyingAxes[0];
    return availableAxes[0] ?? 'model';
  }, [varyingAxes, availableAxes]);

  const [rowAxis, setRowAxis] = useState<string>(defaultRowAxis);
  const [colAxis, setColAxis] = useState<string>('none');
  const [baselineKey, setBaselineKey] = useState<string>('');
  const [arenaEntries, setArenaEntries] = useState<ArenaLeaderboardRow[]>([]);
  const [exportMenuOpen, setExportMenuOpen] = useState(false);
  const exportMenuRef = useRef<HTMLDivElement | null>(null);

  // Reset rowAxis to the job's primary varying axis when switching datasets
  useEffect(() => {
    setRowAxis(defaultRowAxis);
    setColAxis('none');
    setBaselineKey('');
  }, [job?.id, defaultRowAxis]);

  useEffect(() => {
    if (!exportMenuOpen) return;
    const handleOutside = (e: MouseEvent) => {
      if (exportMenuRef.current && !exportMenuRef.current.contains(e.target as Node)) {
        setExportMenuOpen(false);
      }
    };
    document.addEventListener('mousedown', handleOutside);
    return () => document.removeEventListener('mousedown', handleOutside);
  }, [exportMenuOpen]);

  const triggerExportDownload = (format: 'zip' | 'csv' | 'json') => {
    if (!job) return;
    const url = `/api/v1/jobs/${encodeURIComponent(job.id)}/export?format=${format}`;
    const a = document.createElement('a');
    a.href = url;
    a.download = '';
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    setExportMenuOpen(false);
  };

  useEffect(() => {
    if (!job) {
      setArenaEntries([]);
      return;
    }
    let cancelled = false;
    getArenaLeaderboard(job.id)
      .then((lb) => {
        if (!cancelled) setArenaEntries(lb.entries ?? []);
      })
      .catch(() => {
        if (!cancelled) setArenaEntries([]);
      });
    return () => {
      cancelled = true;
    };
  }, [job?.id]);

  const hasNetworkMetrics = useMemo(
    () => trials.some((tr) => (tr.net_requests || 0) > 0 || tr.post_search_abandoned),
    [trials]
  );

  const hasModelSpeedMetrics = useMemo(
    () => trials.some((tr) => (tr.avg_ttft_ms || 0) > 0 || (tr.tps || 0) > 0),
    [trials]
  );

  const repeatK = useMemo(() => {
    const countsByCell = new Map<string, number>();
    let maxRep = 1;
    for (const tr of trials) {
      if ((tr.repeat_index || 1) > maxRep) maxRep = tr.repeat_index;
      const ck = trialCellIdentity(tr);
      const next = (countsByCell.get(ck) ?? 0) + 1;
      countsByCell.set(ck, next);
      if (next > maxRep) maxRep = next;
    }
    return maxRep;
  }, [trials]);
  const hasRepeats = repeatK > 1;

  const hasArenaScores = useMemo(
    () => arenaEntries.some((e) => (e.matches || 0) > 0),
    [arenaEntries]
  );

  const arenaStatsForRow = (rk: string) => {
    const matched = arenaEntries.filter(
      (e) =>
        (e.matches || 0) > 0 &&
        (effectiveRowAxis === 'group_key'
          ? e.group_key === rk
          : (e.axes?.[effectiveRowAxis] || '—') === rk)
    );
    if (matched.length === 0) return null;
    const totalMatches = matched.reduce((s, e) => s + (e.matches || 0), 0);
    const avgElo = matched.reduce((s, e) => s + e.elo, 0) / matched.length;
    const avgWinRate =
      matched.reduce((s, e) => s + e.win_rate * (e.win_rate <= 1 ? 100 : 1), 0) /
      matched.length;
    return { elo: avgElo, winRate: avgWinRate, matches: totalMatches };
  };

  const effectiveRowAxis = availableAxes.includes(rowAxis) ? rowAxis : defaultRowAxis;
  const showModelSpeedCols =
    effectiveRowAxis === 'model' ||
    (effectiveRowAxis === 'group_key' && hasModelSpeedMetrics);
  const effectiveColAxis =
    colAxis === 'none' || availableAxes.includes(colAxis) ? colAxis : 'none';

  const rowKeys = useMemo(
    () => Array.from(new Set(trials.map((tr) => getAxisVal(tr, effectiveRowAxis)))),
    [trials, effectiveRowAxis]
  );
  const colKeys = useMemo(
    () =>
      effectiveColAxis === 'none'
        ? ['ALL']
        : Array.from(new Set(trials.map((tr) => getAxisVal(tr, effectiveColAxis)))),
    [trials, effectiveColAxis]
  );

  const effectiveBaseline = rowKeys.includes(baselineKey) ? baselineKey : rowKeys[0] ?? '';

  const baselineMetricsByCol = useMemo(() => {
    const map: Record<string, CellMetrics> = {};
    for (const ck of colKeys) {
      const subset = trials.filter(
        (tr) =>
          getAxisVal(tr, effectiveRowAxis) === effectiveBaseline &&
          (effectiveColAxis === 'none' || getAxisVal(tr, effectiveColAxis) === ck)
      );
      map[ck] = aggregateTrials(subset, repeatK);
    }
    return map;
  }, [trials, effectiveRowAxis, effectiveColAxis, colKeys, effectiveBaseline, repeatK]);

  // Format row/group keys stripping constant axes so only differing axes are shown
  const formatRowKeyDisplay = (rk: string, axis: string): string => {
    if (axis !== 'group_key') return rk;
    const sample = trials.find((tr) => getAxisVal(tr, 'group_key') === rk);
    if (!sample) return rk;
    const activeVarying = varyingAxes.filter((ax) => ax !== effectiveColAxis);
    if (activeVarying.length === 0) return t.analytics.baselineConfigLabel;
    return activeVarying
      .map((ax) => `${ax}=${sample.axes?.[ax] || '—'}`)
      .join(' · ');
  };

  // Task Outcome Matrix (benchmarks × differing non-benchmark axes only)
  const heatmapTasks = useMemo(
    () => Array.from(new Set(trials.map((tr) => tr.axes?.benchmark || '—'))),
    [trials]
  );

  const varyingNonBenchAxes = useMemo(
    () => varyingAxes.filter((ax) => ax !== 'benchmark'),
    [varyingAxes]
  );

  const conditionLabel = (tr: Trial) => {
    if (varyingNonBenchAxes.length === 0) return t.analytics.baselineConfigLabel;
    return varyingNonBenchAxes
      .map((ax) => `${ax}=${tr.axes?.[ax] || '—'}`)
      .join(' · ');
  };

  const heatmapConditions = useMemo(
    () => Array.from(new Set(trials.map(conditionLabel))),
    [trials, varyingNonBenchAxes, t.analytics.baselineConfigLabel]
  );

  // --- Tab 2: Live 3-Stream Trace Fetching ---
  const [streamFilter, setStreamFilter] = useState<{ llm: boolean; tool: boolean; net: boolean }>({
    llm: true,
    tool: true,
    net: true,
  });
  const [activeTraces, setActiveTraces] = useState<TraceEvent[]>([]);
  const [activeDeliverables, setActiveDeliverables] = useState<Deliverable[]>([]);
  const [tracesLoading, setTracesLoading] = useState(false);
  const [selectedSpanSeq, setSelectedSpanSeq] = useState<number | null>(null);

  const activeTrial = useMemo(() => {
    if (selectedTrialId) {
      const found = trials.find((tr) => tr.id === selectedTrialId);
      if (found) return found;
    }
    return trials[0] ?? null;
  }, [trials, selectedTrialId]);

  useEffect(() => {
    if (subTab !== 'trace' || !activeTrial) return;
    let cancelled = false;
    setTracesLoading(true);
    setActiveTraces([]);
    setActiveDeliverables([]);
    setSelectedSpanSeq(null);
    Promise.all([
      fetchTrialTraces(activeTrial.id).catch(() => []),
      getTrialDeliverables(activeTrial.id).catch(() => []),
    ])
      .then(([items, delivs]) => {
        if (!cancelled) {
          setActiveTraces(items.filter((ev) => !ev.trial_id || ev.trial_id === activeTrial.id));
          setActiveDeliverables(delivs);
        }
      })
      .finally(() => {
        if (!cancelled) setTracesLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [subTab, activeTrial?.id]);

  const visibleTraces = useMemo(
    () =>
      activeTraces.filter((ev) => {
        if (ev.stream === 'llm') return streamFilter.llm;
        if (ev.stream === 'tool') return streamFilter.tool;
        if (ev.stream === 'net') return streamFilter.net;
        return true;
      }),
    [activeTraces, streamFilter]
  );

  const selectedSpan: TraceEvent | null = useMemo(() => {
    if (selectedSpanSeq !== null) {
      const found = visibleTraces.find((e) => e.seq === selectedSpanSeq);
      if (found) return found;
    }
    return visibleTraces[0] ?? null;
  }, [visibleTraces, selectedSpanSeq]);

  const maxTimelineMs = useMemo(() => {
    if (activeTraces.length === 0) return 1000;
    return Math.max(
      ...activeTraces.map((e) => (e.offset_ms ?? 0) + Math.max(10, e.duration_ms || 0)),
      500
    );
  }, [activeTraces]);

  // --- Tab 3: Live Side-by-Side Diff (Any Trial A vs Any Trial B) ---
  const [diffTrialAId, setDiffTrialAId] = useState<string>('');
  const [diffTrialBId, setDiffTrialBId] = useState<string>('');
  const [diffTracesA, setDiffTracesA] = useState<TraceEvent[]>([]);
  const [diffTracesB, setDiffTracesB] = useState<TraceEvent[]>([]);
  const [diffLoading, setDiffLoading] = useState(false);

  const effectiveDiffA =
    trials.find((tr) => tr.id === diffTrialAId) ?? trials[0] ?? null;
  const effectiveDiffB =
    trials.find((tr) => tr.id === diffTrialBId) ?? trials[1] ?? trials[0] ?? null;

  useEffect(() => {
    if (subTab !== 'diff' || !effectiveDiffA) return;
    let cancelled = false;
    setDiffLoading(true);
    Promise.all([
      fetchTrialTraces(effectiveDiffA.id).catch(() => []),
      effectiveDiffB && effectiveDiffB.id !== effectiveDiffA.id
        ? fetchTrialTraces(effectiveDiffB.id).catch(() => [])
        : Promise.resolve<TraceEvent[]>([]),
    ])
      .then(([aItems, bItems]) => {
        if (cancelled) return;
        setDiffTracesA(aItems);
        setDiffTracesB(
          effectiveDiffB && effectiveDiffB.id === effectiveDiffA.id ? aItems : bItems
        );
      })
      .finally(() => {
        if (!cancelled) setDiffLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [subTab, effectiveDiffA?.id, effectiveDiffB?.id]);

  if (!job) {
    return (
      <div className="surface-card rounded-xl p-10 text-center text-[13.5px] text-[var(--pb-text-muted)]">
        {loading ? t.common.loading : t.monitor.noJobs}
      </div>
    );
  }

  return (
    <div className="space-y-5">
      {/* Sub-tab & Dataset Selector */}
      <div className="surface-card rounded-xl p-3.5 flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2">
          {[
            { id: 'matrix' as const, label: t.analytics.tabMatrix, icon: BarChart3 },
            { id: 'trace' as const, label: t.analytics.tabTrace, icon: Flame },
            { id: 'diff' as const, label: t.analytics.tabDiff, icon: GitCompare },
          ].map((tab) => {
            const Icon = tab.icon;
            const active = subTab === tab.id;
            return (
              <button
                key={tab.id}
                onClick={() => onChangeSubTab(tab.id)}
                className={`inline-flex items-center gap-2 px-3.5 py-2 rounded-lg text-[13px] font-semibold transition cursor-pointer ${
                  active
                    ? 'bg-blue-600 text-white'
                    : 'bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-blue-400 border border-[var(--pb-border)]'
                }`}
              >
                <Icon className="w-4 h-4" />
                {tab.label}
              </button>
            );
          })}
        </div>

        <div className="flex flex-wrap items-center gap-2.5">
          <span className="text-[12.5px] font-medium text-[var(--pb-text-muted)]">
            {t.analytics.datasetLabel}:
          </span>
          <select
            value={job.id}
            onChange={(e) => onSelectJob(e.target.value)}
            className="px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] cursor-pointer"
          >
            {jobs.map((j) => (
              <option key={j.id} value={j.id}>
                {j.name} · {j.id} ({j.total_trials})
              </option>
            ))}
          </select>

          {/* One-Click PrismTraj Deep Analysis Handoff */}
          {onOpenInPrismTraj && (
            <button
              type="button"
              disabled={!job || openingPrismTraj}
              onClick={() => {
                if (!job) return;
                if (subTab === 'diff' && effectiveDiffA && effectiveDiffB) {
                  onOpenInPrismTraj(job.id, {
                    view: 'compare',
                    trial_a: effectiveDiffA.id,
                    trial_b: effectiveDiffB.id,
                  });
                } else if (subTab === 'trace' && activeTrial) {
                  onOpenInPrismTraj(job.id, {
                    trial_id: activeTrial.id,
                    tab: 'trace',
                  });
                } else {
                  onOpenInPrismTraj(job.id, { view: 'analytics', sub: 'pareto' });
                }
              }}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-indigo-200 dark:border-indigo-800 bg-indigo-50/90 dark:bg-indigo-950/50 hover:bg-indigo-100 dark:hover:bg-indigo-950/80 disabled:opacity-40 text-[12.5px] font-semibold text-indigo-700 dark:text-indigo-300 transition cursor-pointer"
            >
              <ExternalLink className="w-3.5 h-3.5" />
              <span>
                {openingPrismTraj ? t.prismTraj.opening : t.prismTraj.btnAnalyzeJob}
              </span>
            </button>
          )}

          {/* Export Data Dropdown */}
          <div className="relative" ref={exportMenuRef}>
            <button
              type="button"
              disabled={!job}
              onClick={() => setExportMenuOpen((v) => !v)}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 hover:text-blue-700 dark:hover:text-blue-400 disabled:opacity-40 text-[12.5px] font-semibold text-[var(--pb-text)] transition cursor-pointer"
            >
              <Download className="w-3.5 h-3.5 text-blue-600 dark:text-blue-400" />
              <span>{t.analytics.exportDataBtn}</span>
              <ChevronDown
                className={`w-3.5 h-3.5 text-[var(--pb-text-muted)] transition-transform ${
                  exportMenuOpen ? 'rotate-180' : ''
                }`}
              />
            </button>

            {exportMenuOpen && (
              <div className="absolute right-0 mt-1.5 w-80 rounded-xl border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] shadow-lg p-1.5 z-30 space-y-1">
                {(
                  [
                    {
                      format: 'zip' as const,
                      title: t.analytics.exportZipTitle,
                      desc: t.analytics.exportZipDesc,
                      icon: FileArchive,
                      iconClass: 'text-blue-600 dark:text-blue-400',
                    },
                    {
                      format: 'csv' as const,
                      title: t.analytics.exportCsvTitle,
                      desc: t.analytics.exportCsvDesc,
                      icon: FileSpreadsheet,
                      iconClass: 'text-emerald-600 dark:text-emerald-400',
                    },
                    {
                      format: 'json' as const,
                      title: t.analytics.exportJsonTitle,
                      desc: t.analytics.exportJsonDesc,
                      icon: FileJson,
                      iconClass: 'text-indigo-600 dark:text-indigo-400',
                    },
                  ]
                ).map((item) => {
                  const Icon = item.icon;
                  return (
                    <button
                      key={item.format}
                      type="button"
                      onClick={() => triggerExportDownload(item.format)}
                      className="w-full text-left px-3 py-2 rounded-lg hover:bg-[var(--pb-surface-2)] flex items-start gap-2.5 transition cursor-pointer"
                    >
                      <Icon className={`w-4 h-4 shrink-0 mt-0.5 ${item.iconClass}`} />
                      <div className="min-w-0">
                        <div className="text-[12.5px] font-semibold text-[var(--pb-text)] leading-snug">
                          {item.title}
                        </div>
                        <div className="text-[11px] text-[var(--pb-text-muted)] leading-snug mt-0.5">
                          {item.desc}
                        </div>
                      </div>
                    </button>
                  );
                })}
              </div>
            )}
          </div>
        </div>
      </div>

      {/* TAB 1: PIVOT MATRIX & TASK OUTCOME MATRIX */}
      {subTab === 'matrix' && (
        <div className="space-y-5">
          <div className="surface-card rounded-xl p-5 space-y-4">
            <div className="space-y-3">
              <h2 className="text-[15.5px] font-bold">{t.analytics.pivotTitle}</h2>
              <div className="flex flex-wrap items-center gap-3 text-[12.5px]">
                <label className="flex items-center gap-1.5">
                  <span className="text-[var(--pb-text-muted)]">{t.analytics.rowAxis}:</span>
                  <select
                    value={effectiveRowAxis}
                    onChange={(e) => setRowAxis(e.target.value)}
                    className="px-2.5 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
                  >
                    {availableAxes.map((ax) => (
                      <option key={ax} value={ax}>
                        {ax}
                      </option>
                    ))}
                  </select>
                </label>

                <label className="flex items-center gap-1.5">
                  <span className="text-[var(--pb-text-muted)]">{t.analytics.colAxis}:</span>
                  <select
                    value={effectiveColAxis}
                    onChange={(e) => setColAxis(e.target.value)}
                    className="px-2.5 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
                  >
                    <option value="none">{t.analytics.colSummary}</option>
                    {availableAxes.map((ax) => (
                      <option key={ax} value={ax}>
                        {ax}
                      </option>
                    ))}
                  </select>
                </label>

                <label className="flex items-center gap-1.5">
                  <span className="text-[var(--pb-text-muted)]">{t.analytics.baseline}:</span>
                  <select
                    value={effectiveBaseline}
                    onChange={(e) => setBaselineKey(e.target.value)}
                    className="px-2.5 py-1.5 rounded-md border border-blue-300 dark:border-blue-700 bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 font-mono text-[12px] font-semibold"
                  >
                    {rowKeys.map((rk) => (
                      <option key={rk} value={rk}>
                        {formatRowKeyDisplay(rk, effectiveRowAxis)}
                      </option>
                    ))}
                  </select>
                </label>
              </div>

              {/* Fixed / Constant Configuration Axes Strip */}
              {constantAxes.length > 0 && (
                <div className="flex flex-wrap items-center gap-1.5 text-[11.5px] px-3 py-2 rounded-lg bg-[var(--pb-surface-2)] border border-[var(--pb-border)] text-[var(--pb-text-muted)]">
                  <span className="font-semibold text-[var(--pb-text-secondary)]">
                    {t.analytics.fixedConfigLabel}:
                  </span>
                  {constantAxes.map((item, idx) => (
                    <React.Fragment key={item.key}>
                      {idx > 0 && <span>·</span>}
                      <span className="font-mono">
                        {item.key}={item.value}
                      </span>
                    </React.Fragment>
                  ))}
                </div>
              )}
            </div>

            <div className="overflow-x-auto">
              {effectiveColAxis === 'none' ? (
                <table className="w-full text-left border-collapse">
                  <thead>
                    <tr className="border-b border-[var(--pb-border)] text-[12px] font-semibold text-[var(--pb-text-muted)] bg-[var(--pb-surface-2)]">
                      <th className="py-3 px-3.5 font-mono">{effectiveRowAxis}</th>
                      <th className="py-3 px-3.5 text-right">{t.analytics.thPass}</th>
                      {hasRepeats && (
                        <th className="py-3 px-3.5 text-right">Pass@{repeatK}</th>
                      )}
                      <th className="py-3 px-3.5 text-right">{t.analytics.thCost}</th>
                      <th className="py-3 px-3.5 text-right">{t.analytics.thTokens}</th>
                      <th className="py-3 px-3.5 text-right">{t.analytics.thTurns}</th>
                      <th className="py-3 px-3.5 text-right">{t.analytics.thTools}</th>
                      <th className="py-3 px-3.5 text-right">{t.analytics.thDuration}</th>
                      {showModelSpeedCols && (
                        <>
                          <th className="py-3 px-3.5 text-right">{t.analytics.thTtft}</th>
                          <th className="py-3 px-3.5 text-right">{t.analytics.thTps}</th>
                        </>
                      )}
                      {hasNetworkMetrics && (
                        <>
                          <th className="py-3 px-3.5 text-right">{t.analytics.thSearchCov}</th>
                          <th className="py-3 px-3.5 text-right">{t.analytics.thAbandon}</th>
                        </>
                      )}
                      {hasArenaScores && (
                        <>
                          <th className="py-3 px-3.5 text-right">{t.analytics.thElo}</th>
                          <th className="py-3 px-3.5 text-right">{t.analytics.thArenaWinRate}</th>
                        </>
                      )}
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[var(--pb-border)] font-mono text-[13px] tabular-nums">
                    {rowKeys.map((rk) => {
                      const subset = trials.filter(
                        (tr) => getAxisVal(tr, effectiveRowAxis) === rk
                      );
                      const m = aggregateTrials(subset, repeatK);
                      const base = baselineMetricsByCol.ALL;
                      const isBase = rk === effectiveBaseline;
                      const passDelta = m.passRate - (base?.passRate ?? 0);
                      const costDelta = m.avgCost - (base?.avgCost ?? 0);
                      const abandonDelta = m.abandonRate - (base?.abandonRate ?? 0);

                      return (
                        <tr
                          key={rk}
                          className={
                            isBase
                              ? 'bg-blue-50/50 dark:bg-blue-950/25'
                              : m.abandonRate > 0
                                ? 'bg-rose-50/40 dark:bg-rose-950/20'
                                : 'hover:bg-[var(--pb-surface-2)]'
                          }
                        >
                          <td className="py-3.5 px-3.5 font-bold">
                            <div className="flex items-center gap-2">
                              <span className="break-all">
                                {formatRowKeyDisplay(rk, effectiveRowAxis)}
                              </span>
                              {isBase && (
                                <span className="text-[11px] font-sans font-semibold px-2 py-0.5 rounded bg-blue-100 dark:bg-blue-950 text-blue-700 dark:text-blue-300 shrink-0">
                                  {t.analytics.baseTag}
                                </span>
                              )}
                              <span className="text-[11.5px] font-normal text-[var(--pb-text-muted)] shrink-0">
                                n={m.count}
                              </span>
                            </div>
                          </td>
                          <td className="py-3.5 px-3.5 text-right">
                            {m.gradedCount === 0 && m.pendingEvalCount > 0 ? (
                              <span className="font-sans text-[12px] font-semibold px-2 py-0.5 rounded bg-sky-50 dark:bg-sky-950/60 text-sky-700 dark:text-sky-300 border border-sky-200 dark:border-sky-800">
                                {t.monitor.statuses.pending_evaluation}
                              </span>
                            ) : (
                              <>
                                <span className="font-bold text-[14px]">
                                  {m.passRate.toFixed(1)}%
                                </span>
                                {hasRepeats && m.passRateStdDev != null && (
                                  <span className="ml-1 text-[11px] text-[var(--pb-text-muted)]">
                                    ±{m.passRateStdDev.toFixed(1)}%
                                  </span>
                                )}
                                {!isBase && (base?.gradedCount ?? 0) > 0 && (
                                  <DeltaPill value={passDelta} suffix="%" higherIsBetter />
                                )}
                                {m.pendingEvalCount > 0 && (
                                  <span className="ml-1.5 font-sans text-[11px] font-medium px-1.5 py-0.5 rounded bg-sky-50 dark:bg-sky-950/60 text-sky-700 dark:text-sky-300 border border-sky-200 dark:border-sky-800">
                                    +{m.pendingEvalCount} {t.monitor.statuses.pending_evaluation}
                                  </span>
                                )}
                              </>
                            )}
                          </td>
                          {hasRepeats && (
                            <td className="py-3.5 px-3.5 text-right font-bold text-emerald-700 dark:text-emerald-400">
                              {m.passAtK != null ? `${m.passAtK.toFixed(1)}%` : '—'}
                            </td>
                          )}
                          <td className="py-3.5 px-3.5 text-right">
                            <span>{formatNativeCost(m.avgCost, m.currency)}</span>
                            {!isBase && (
                              <DeltaPill
                                value={costDelta}
                                decimals={4}
                                higherIsBetter={false}
                              />
                            )}
                          </td>
                          <td className="py-3.5 px-3.5 text-right">
                            <span>{(m.avgTokens / 1000).toFixed(1)}k</span>
                            <span className="ml-1.5 text-[11.5px] text-emerald-700 dark:text-emerald-400">
                              ({m.cachePct.toFixed(0)}%)
                            </span>
                          </td>
                          <td className="py-3.5 px-3.5 text-right">{m.avgTurns.toFixed(1)}</td>
                          <td className="py-3.5 px-3.5 text-right">{m.avgTools.toFixed(1)}</td>
                          <td className="py-3.5 px-3.5 text-right text-[var(--pb-text-secondary)]">
                            <span>{formatWallClock(m.avgDurationMs)}</span>
                            {hasRepeats && m.durationStdDevMs != null && m.durationStdDevMs > 0 && (
                              <span className="ml-1 text-[11px] text-[var(--pb-text-muted)]">
                                ±{formatWallClock(m.durationStdDevMs)}
                              </span>
                            )}
                          </td>
                          {showModelSpeedCols && (
                            <>
                              <td className="py-3.5 px-3.5 text-right">
                                {formatTtft(m.avgTtftMs)}
                              </td>
                              <td className="py-3.5 px-3.5 text-right">
                                {m.avgTps != null && m.avgTps > 0
                                  ? `${m.avgTps.toFixed(1)} tok/s`
                                  : '—'}
                              </td>
                            </>
                          )}
                          {hasNetworkMetrics && (
                            <>
                              <td className="py-3.5 px-3.5 text-right">{m.searchCoverage.toFixed(0)}%</td>
                              <td className="py-3.5 px-3.5 text-right">
                                <span
                                  className={`font-bold ${
                                    m.abandonRate > 0
                                      ? 'text-rose-700 dark:text-rose-400'
                                      : 'text-emerald-700 dark:text-emerald-400'
                                  }`}
                                >
                                  {m.abandonRate.toFixed(1)}%
                                </span>
                                {!isBase && abandonDelta !== 0 && (
                                  <DeltaPill value={abandonDelta} suffix="%" higherIsBetter={false} />
                                )}
                              </td>
                            </>
                          )}
                          {hasArenaScores && (() => {
                            const st = arenaStatsForRow(rk);
                            return (
                              <>
                                <td className="py-3.5 px-3.5 text-right font-bold text-blue-700 dark:text-blue-400">
                                  {st ? Math.round(st.elo) : '—'}
                                </td>
                                <td className="py-3.5 px-3.5 text-right">
                                  {st ? `${st.winRate.toFixed(1)}%` : '—'}
                                </td>
                              </>
                            );
                          })()}
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              ) : (
                <table className="w-full text-left border-collapse">
                  <thead>
                    <tr className="border-b border-[var(--pb-border)] text-[12px] font-semibold text-[var(--pb-text-muted)] bg-[var(--pb-surface-2)]">
                      <th className="py-3 px-3.5 font-mono">
                        {effectiveRowAxis} \ {effectiveColAxis}
                      </th>
                      {colKeys.map((ck) => (
                        <th key={ck} className="py-3 px-3.5 font-mono">
                          {ck}
                        </th>
                      ))}
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[var(--pb-border)] font-mono text-[13px] tabular-nums">
                    {rowKeys.map((rk) => (
                      <tr key={rk}>
                        <td className="py-3.5 px-3.5 font-bold">
                          {formatRowKeyDisplay(rk, effectiveRowAxis)}
                        </td>
                        {colKeys.map((ck) => {
                          const subset = trials.filter(
                            (tr) =>
                              getAxisVal(tr, effectiveRowAxis) === rk &&
                              getAxisVal(tr, effectiveColAxis) === ck
                          );
                          if (subset.length === 0) {
                            return (
                              <td key={ck} className="py-3.5 px-3.5 text-[var(--pb-text-muted)]">
                                —
                              </td>
                            );
                          }
                          const m = aggregateTrials(subset, repeatK);
                          const base = baselineMetricsByCol[ck];
                          const delta = base && base.count > 0 ? m.passRate - base.passRate : 0;
                          return (
                            <td key={ck} className="py-3.5 px-3.5">
                              <div className="font-bold">
                                {m.gradedCount === 0 && m.pendingEvalCount > 0 ? (
                                  <span className="font-sans text-[11.5px] font-semibold px-2 py-0.5 rounded bg-sky-50 dark:bg-sky-950/60 text-sky-700 dark:text-sky-300 border border-sky-200 dark:border-sky-800">
                                    {t.monitor.statuses.pending_evaluation}
                                  </span>
                                ) : (
                                  <>
                                    {m.passRate.toFixed(1)}%
                                    {rk !== effectiveBaseline && base && base.gradedCount > 0 && (
                                      <DeltaPill value={delta} suffix="%" higherIsBetter />
                                    )}
                                  </>
                                )}
                              </div>
                              <div className="text-[11.5px] text-[var(--pb-text-muted)] mt-0.5">
                                {formatNativeCost(m.avgCost, m.currency)} · {m.avgTurns.toFixed(1)}t
                              </div>
                            </td>
                          );
                        })}
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
            </div>
          </div>

          {/* Task Outcome Matrix */}
          <div className="surface-card rounded-xl p-5 space-y-4">
            <div>
              <h2 className="text-[15.5px] font-bold">{t.analytics.heatmapTitle}</h2>
              <p className="text-[13px] text-[var(--pb-text-muted)] mt-0.5">
                {t.analytics.heatmapDesc}
              </p>
            </div>

            <div className="overflow-x-auto">
              <table className="w-full text-left border-collapse">
                <thead>
                  <tr className="border-b border-[var(--pb-border)] text-[12px] font-semibold text-[var(--pb-text-muted)]">
                    <th className="py-2.5 px-3.5 font-mono">benchmark</th>
                    {heatmapConditions.map((cond) => (
                      <th key={cond} className="py-2.5 px-3 text-center font-mono text-[11.5px]">
                        {cond}
                      </th>
                    ))}
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--pb-border)]">
                  {heatmapTasks.map((taskId) => (
                    <tr key={taskId} className="hover:bg-[var(--pb-surface-2)] transition">
                      <td className="py-3 px-3.5 font-mono text-[13px] font-semibold text-blue-700 dark:text-blue-400">
                        {taskId}
                      </td>
                      {heatmapConditions.map((cond) => {
                        const cellTrial = trials.find(
                          (tr) => (tr.axes?.benchmark || '—') === taskId && conditionLabel(tr) === cond
                        );
                        if (!cellTrial) {
                          return (
                            <td
                              key={cond}
                              className="py-2.5 px-2 text-center font-mono text-xs text-[var(--pb-text-muted)]"
                            >
                              —
                            </td>
                          );
                        }
                        const disp = getTrialDisplayStatus(cellTrial);
                        const cellStyle =
                          disp === 'passed'
                            ? 'bg-emerald-50 dark:bg-emerald-950/50 border-emerald-200 dark:border-emerald-800 text-emerald-800 dark:text-emerald-300'
                            : disp === 'pending_evaluation'
                              ? 'bg-sky-50 dark:bg-sky-950/50 border-sky-200 dark:border-sky-800 text-sky-700 dark:text-sky-300'
                              : disp === 'abandoned'
                                ? 'bg-rose-50 dark:bg-rose-950/50 border-rose-300 dark:border-rose-800 text-rose-800 dark:text-rose-200'
                                : disp === 'running' || disp === 'grading'
                                  ? 'bg-blue-50 dark:bg-blue-950/50 border-blue-200 dark:border-blue-800 text-blue-800 dark:text-blue-300'
                                  : 'bg-amber-50 dark:bg-amber-950/50 border-amber-200 dark:border-amber-800 text-amber-900 dark:text-amber-300';

                        return (
                          <td key={cond} className="py-2.5 px-2">
                            <button
                              onClick={() => {
                                onSelectTrialId(cellTrial.id);
                                onChangeSubTab('trace');
                              }}
                              className={`w-full rounded-lg border px-3 py-2 text-center transition hover:border-blue-500 cursor-pointer ${cellStyle}`}
                            >
                              <div className="text-[12px] font-bold">
                                {t.monitor.statuses[disp]}
                              </div>
                              <div className="font-mono text-[11px] opacity-80 tabular-nums mt-0.5">
                                {cellTrial.turns}t ·{' '}
                                {formatNativeCost(
                                  cellTrial.cost_native ?? cellTrial.cost_usd,
                                  cellTrial.currency ?? job.currency
                                )}
                              </div>
                            </button>
                          </td>
                        );
                      })}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </div>
        </div>
      )}

      {/* TAB 2: REAL THREE-STREAM TIMELINE, FLAMEGRAPH & SPAN INSPECTOR */}
      {subTab === 'trace' && activeTrial && (
        <div className="space-y-4">
          <div className="surface-card rounded-xl p-4 flex flex-wrap items-center justify-between gap-3">
            <div className="flex flex-wrap items-center gap-3">
              <span className="text-[12.5px] font-semibold text-[var(--pb-text-muted)]">
                {t.analytics.trialLabel}:
              </span>
              <select
                value={activeTrial.id}
                onChange={(e) => {
                  onSelectTrialId(e.target.value);
                  setSelectedSpanSeq(null);
                }}
                className="px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px] font-semibold cursor-pointer max-w-full sm:max-w-[520px]"
              >
                {trials.map((tr) => (
                  <option key={tr.id} value={tr.id}>
                    {formatTrialOptionLabel(tr, trials, job.currency, locale)}
                  </option>
                ))}
              </select>

              <div className="flex flex-wrap items-center gap-2">
                {(
                  [
                    { key: 'llm', label: t.analytics.streamLlm, hex: '#4F46E5' },
                    { key: 'tool', label: t.analytics.streamTool, hex: '#7C3AED' },
                    { key: 'net', label: t.analytics.streamNet, hex: '#E11D48' },
                  ] as const
                ).map((s) => (
                  <button
                    key={s.key}
                    onClick={() =>
                      setStreamFilter((prev) => ({ ...prev, [s.key]: !prev[s.key] }))
                    }
                    className={`inline-flex items-center gap-1.5 px-3 py-1.5 rounded-md border text-[12px] font-semibold cursor-pointer transition ${
                      streamFilter[s.key]
                        ? 'border-blue-300 dark:border-blue-700 bg-blue-50 dark:bg-blue-950/60 text-[var(--pb-text)]'
                        : 'border-[var(--pb-border)] text-[var(--pb-text-muted)] opacity-55'
                    }`}
                  >
                    <span className="w-2.5 h-2.5 rounded-full" style={{ backgroundColor: s.hex }} />
                    {s.label}
                  </button>
                ))}
              </div>
            </div>

            <div className="flex flex-wrap items-center gap-2">
              {onOpenInPrismTraj && (
                <button
                  type="button"
                  disabled={openingPrismTraj}
                  onClick={() =>
                    onOpenInPrismTraj(job.id, {
                      trial_id: activeTrial.id,
                      tab: 'trace',
                    })
                  }
                  className="inline-flex items-center gap-2 px-3.5 py-2 rounded-lg border border-indigo-200 dark:border-indigo-800 bg-indigo-50/90 dark:bg-indigo-950/50 hover:bg-indigo-100 disabled:opacity-50 text-indigo-700 dark:text-indigo-300 text-[13px] font-semibold transition cursor-pointer"
                >
                  <ExternalLink className="w-4 h-4" />
                  {t.prismTraj.btnAuditTrial}
                </button>
              )}
              <button
                onClick={() => downloadTrialAtif(activeTrial.id)}
                className="inline-flex items-center gap-2 px-4 py-2 rounded-lg bg-blue-600 hover:bg-blue-700 text-white text-[13px] font-semibold transition cursor-pointer"
              >
                <Download className="w-4 h-4" />
                {t.analytics.btnExportAtif}
              </button>
            </div>
          </div>

          {/* Trial Summary Ribbon */}
          <div className="grid grid-cols-2 sm:grid-cols-5 gap-3 text-[13px] tabular-nums">
            <div className="surface-card rounded-xl p-3.5">
              <div className="text-[11.5px] text-[var(--pb-text-muted)]">
                {t.analytics.metricOutcome}
              </div>
              <div className="font-bold mt-1">
                {t.monitor.statuses[getTrialDisplayStatus(activeTrial)]} (
                {activeTrial.reward ? `score=${activeTrial.reward.score}` : activeTrial.status})
              </div>
            </div>
            <div className="surface-card rounded-xl p-3.5">
              <div className="text-[11.5px] text-[var(--pb-text-muted)]">
                {t.analytics.metricPromptNet}
              </div>
              <div className="font-mono text-[12px] font-bold mt-1 truncate">
                {activeTrial.axes?.prompt || 'default'} · {activeTrial.axes?.net_profile || '—'}
              </div>
            </div>
            <div className="surface-card rounded-xl p-3.5">
              <div className="text-[11.5px] text-[var(--pb-text-muted)]">
                {t.analytics.metricTokens}
              </div>
              <div className="font-mono font-bold mt-1">
                {((activeTrial.input_tokens + activeTrial.output_tokens) / 1000).toFixed(1)}k (
                {activeTrial.input_tokens > 0
                  ? Math.round((activeTrial.cached_tokens / activeTrial.input_tokens) * 100)
                  : 0}
                %)
              </div>
            </div>
            <div className="surface-card rounded-xl p-3.5">
              <div className="text-[11.5px] text-[var(--pb-text-muted)]">
                {t.analytics.metricCostDur}
              </div>
              <div className="font-mono font-bold mt-1">
                {formatNativeCost(
                  activeTrial.cost_native ?? activeTrial.cost_usd,
                  activeTrial.currency ?? job.currency
                )}{' '}
                · {((activeTrial.duration_ms || 0) / 1000).toFixed(1)}s
              </div>
            </div>
            <div className="surface-card rounded-xl p-3.5">
              <div className="text-[11.5px] text-[var(--pb-text-muted)]">
                {t.analytics.metricNetTools}
              </div>
              <div className="font-mono font-bold mt-1">
                {activeTrial.tool_calls || 0} tools · {activeTrial.net_requests || 0} net
              </div>
            </div>
          </div>

          {tracesLoading ? (
            <div className="surface-card rounded-xl p-10 text-center text-[13px] text-[var(--pb-text-muted)]">
              {t.analytics.loadingTraces}
            </div>
          ) : visibleTraces.length === 0 ? (
            <div className="surface-card rounded-xl p-10 text-center text-[13px] text-[var(--pb-text-muted)]">
              {t.analytics.noTraces}
            </div>
          ) : (
            <div className="grid grid-cols-1 xl:grid-cols-12 gap-5 items-start">
              {/* Timeline Flamegraph */}
              <div className="xl:col-span-7 surface-card rounded-xl p-5 space-y-3">
                <div className="flex items-center justify-between pb-3 border-b border-[var(--pb-border)]">
                  <div className="text-[14px] font-bold flex items-center gap-2">
                    <Flame className="w-4 h-4 text-blue-600 dark:text-blue-400" />
                    {t.analytics.flamegraphTitle} ({visibleTraces.length})
                  </div>
                  <span className="font-mono text-[12px] text-[var(--pb-text-muted)] tabular-nums">
                    0ms → {(maxTimelineMs / 1000).toFixed(1)}s
                  </span>
                </div>

                <div className="space-y-2.5">
                  {visibleTraces.map((ev) => {
                    const isSelected = selectedSpan?.seq === ev.seq;
                    const leftPct = Math.min(96, ((ev.offset_ms ?? 0) / maxTimelineMs) * 100);
                    const widthPct = Math.max(
                      3,
                      Math.min(100 - leftPct, ((ev.duration_ms || 20) / maxTimelineMs) * 100)
                    );

                    return (
                      <div
                        key={`${ev.stream}-${ev.seq}`}
                        onClick={() => setSelectedSpanSeq(ev.seq)}
                        className={`rounded-lg border p-3.5 transition cursor-pointer ${
                          isSelected
                            ? 'border-blue-600 bg-blue-50/60 dark:bg-blue-950/35'
                            : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] hover:border-blue-400'
                        }`}
                      >
                        <div className="flex flex-wrap items-center justify-between gap-2 mb-2">
                          <div className="flex flex-wrap items-center gap-2 font-mono text-[12px]">
                            <span
                              className={`px-2 py-0.5 rounded font-bold uppercase text-[11px] ${
                                ev.stream === 'llm'
                                  ? 'bg-indigo-100 dark:bg-indigo-950 text-indigo-700 dark:text-indigo-300'
                                  : ev.stream === 'tool'
                                    ? 'bg-violet-100 dark:bg-violet-950 text-violet-700 dark:text-violet-300'
                                    : 'bg-rose-100 dark:bg-rose-950 text-rose-700 dark:text-rose-300'
                              }`}
                            >
                              {ev.stream} #{ev.seq}
                            </span>
                            {ev.turn !== undefined && ev.turn > 0 && (
                              <span className="text-[var(--pb-text-muted)]">T{ev.turn}</span>
                            )}

                            {ev.stream === 'llm' && (
                              <>
                                <span className="font-semibold text-[var(--pb-text)]">
                                  {ev.model || ev.upstream_model || 'llm'}
                                </span>
                                {ev.upstream_model && ev.upstream_model !== ev.model && (
                                  <span className="text-[11px] text-[var(--pb-text-muted)]">
                                    → {ev.upstream_model}
                                  </span>
                                )}
                                {(ev.prompt_mutations ?? []).map((m) => (
                                  <span
                                    key={m}
                                    className="px-2 py-0.5 rounded bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border border-amber-200 dark:border-amber-800 text-[11px]"
                                  >
                                    {m}
                                  </span>
                                ))}
                                {(ev.stripped_tools ?? []).length > 0 && (
                                  <span className="px-2 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)] text-[11px]">
                                    strip:{ev.stripped_tools![0]}
                                  </span>
                                )}
                              </>
                            )}

                            {ev.stream === 'tool' && (
                              <>
                                <span className="font-semibold text-[var(--pb-text)]">
                                  {ev.pod ? `${ev.pod} · ` : ''}
                                  {ev.cmd}
                                </span>
                                {(ev.cold_start_ms ?? 0) > 0 && (
                                  <span className="inline-flex items-center gap-0.5 px-2 py-0.5 rounded bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 text-[11px]">
                                    <Zap className="w-3 h-3" />+{ev.cold_start_ms}ms
                                  </span>
                                )}
                                {ev.exit_code === 124 && (
                                  <span className="px-2 py-0.5 rounded bg-rose-100 dark:bg-rose-950 text-rose-700 dark:text-rose-300 font-bold text-[11px]">
                                    EXIT 124
                                  </span>
                                )}
                              </>
                            )}

                            {ev.stream === 'net' && (
                              <>
                                <span className="font-semibold text-[var(--pb-text)] break-all">
                                  {ev.domain || ev.url || 'egress'}
                                </span>
                                {ev.action && <NetActionBadge action={ev.action} />}
                              </>
                            )}
                          </div>

                          <span className="font-mono text-[12px] text-[var(--pb-text-muted)] tabular-nums">
                            {ev.duration_ms || 0}ms
                          </span>
                        </div>

                        {/* Gantt Track */}
                        <div className="h-3.5 w-full rounded bg-slate-200/75 dark:bg-slate-800 relative overflow-hidden">
                          {ev.stream === 'llm' && (
                            <div
                              style={{ left: `${leftPct}%`, width: `${widthPct}%` }}
                              className="absolute top-0 bottom-0 rounded flex overflow-hidden"
                            >
                              {(ev.ttft_ms ?? 0) > 0 && (
                                <div
                                  style={{
                                    width: `${Math.min(100, ((ev.ttft_ms ?? 0) / Math.max(1, ev.duration_ms || 1)) * 100)}%`,
                                  }}
                                  className="bg-indigo-300 dark:bg-indigo-400"
                                />
                              )}
                              <div className="flex-1 bg-indigo-600" />
                            </div>
                          )}

                          {ev.stream === 'tool' && (
                            <div
                              style={{ left: `${leftPct}%`, width: `${widthPct}%` }}
                              className="absolute top-0 bottom-0 rounded flex overflow-hidden"
                            >
                              {(ev.cold_start_ms ?? 0) > 0 && (
                                <div
                                  style={{
                                    width: `${Math.min(100, ((ev.cold_start_ms ?? 0) / Math.max(1, ev.duration_ms || 1)) * 100)}%`,
                                  }}
                                  className="bg-amber-400"
                                />
                              )}
                              <div
                                className={`flex-1 ${ev.timed_out ? 'bg-rose-600' : 'bg-violet-600'}`}
                              />
                            </div>
                          )}

                          {ev.stream === 'net' && (
                            <div
                              style={{ left: `${leftPct}%`, width: `${widthPct}%` }}
                              className={`absolute top-0 bottom-0 rounded ${
                                ev.action === 'content_guard_silenced'
                                  ? 'bg-amber-500'
                                  : ev.action === 'cache_hit'
                                    ? 'bg-emerald-600'
                                    : 'bg-rose-600'
                              }`}
                            />
                          )}
                        </div>
                      </div>
                    );
                  })}
                </div>
              </div>

              {/* Structured Span Detail Inspector */}
              <div className="xl:col-span-5 surface-card rounded-xl p-5 space-y-4 sticky top-20">
                <div className="pb-3 border-b border-[var(--pb-border)] flex items-center justify-between">
                  <span className="text-[14px] font-bold">{t.analytics.spanInspectorTitle}</span>
                  {selectedSpan && (
                    <span className="font-mono text-[12px] text-[var(--pb-text-muted)]">
                      seq #{selectedSpan.seq} · +{selectedSpan.offset_ms ?? 0}ms
                    </span>
                  )}
                </div>

                {selectedSpan && <SpanDetailInspector ev={selectedSpan} />}
              </div>
            </div>
          )}

          {/* Trial Deliverables Preview (when available) */}
          {activeDeliverables.length > 0 && (
            <div className="surface-card rounded-xl p-5 space-y-3">
              <div className="flex items-center gap-2 text-[14px] font-bold">
                <Package className="w-4 h-4 text-blue-600 dark:text-blue-400" />
                <span>{t.monitor.deliverablesTitle}</span>
                <span className="font-mono text-[11.5px] text-[var(--pb-text-muted)]">
                  ({activeDeliverables.length})
                </span>
              </div>
              <DeliverablePreview deliverables={activeDeliverables} heightClass="h-[380px]" />
            </div>
          )}
        </div>
      )}

      {/* TAB 3: LIVE SIDE-BY-SIDE TRIAL DIFF (ANY A vs ANY B) */}
      {subTab === 'diff' && (
        <div className="space-y-5">
          <div className="surface-card rounded-xl p-5 space-y-4">
            <div className="flex flex-wrap items-start justify-between gap-3">
              <div>
                <h2 className="text-[15.5px] font-bold flex items-center gap-2">
                  <GitCompare className="w-4 h-4 text-blue-600 dark:text-blue-400" />
                  {t.analytics.diffTitle}
                </h2>
                <p className="text-[13px] text-[var(--pb-text-muted)] mt-1">
                  {t.analytics.diffDesc}
                </p>
              </div>
              {onOpenInPrismTraj && effectiveDiffA && effectiveDiffB && (
                <button
                  type="button"
                  disabled={openingPrismTraj}
                  onClick={() =>
                    onOpenInPrismTraj(job.id, {
                      view: 'compare',
                      trial_a: effectiveDiffA.id,
                      trial_b: effectiveDiffB.id,
                    })
                  }
                  className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-lg border border-indigo-200 dark:border-indigo-800 bg-indigo-50/90 dark:bg-indigo-950/50 hover:bg-indigo-100 disabled:opacity-50 text-indigo-700 dark:text-indigo-300 text-[12.5px] font-semibold transition cursor-pointer shrink-0"
                >
                  <ExternalLink className="w-3.5 h-3.5" />
                  {t.prismTraj.btnCompareTrials}
                </button>
              )}
            </div>

            <div className="grid grid-cols-1 lg:grid-cols-2 gap-3 text-[12.5px]">
              <label className="flex flex-col sm:flex-row sm:items-center gap-1.5 min-w-0">
                <span className="font-semibold text-blue-700 dark:text-blue-400 shrink-0">
                  {t.analytics.diffTrialA}:
                </span>
                <select
                  value={effectiveDiffA?.id ?? ''}
                  onChange={(e) => setDiffTrialAId(e.target.value)}
                  className="flex-1 min-w-0 px-2.5 py-1.5 rounded-lg border border-blue-300 dark:border-blue-700 bg-blue-50 dark:bg-blue-950/60 font-mono text-[12px] cursor-pointer"
                >
                  {trials.map((tr) => (
                    <option key={tr.id} value={tr.id}>
                      {formatTrialOptionLabel(tr, trials, job.currency, locale)}
                    </option>
                  ))}
                </select>
              </label>

              <label className="flex flex-col sm:flex-row sm:items-center gap-1.5 min-w-0">
                <span className="font-semibold text-emerald-700 dark:text-emerald-400 shrink-0">
                  {t.analytics.diffTrialB}:
                </span>
                <select
                  value={effectiveDiffB?.id ?? ''}
                  onChange={(e) => setDiffTrialBId(e.target.value)}
                  className="flex-1 min-w-0 px-2.5 py-1.5 rounded-lg border border-emerald-300 dark:border-emerald-700 bg-emerald-50 dark:bg-emerald-950/60 font-mono text-[12px] cursor-pointer"
                >
                  {trials.map((tr) => (
                    <option key={tr.id} value={tr.id}>
                      {formatTrialOptionLabel(tr, trials, job.currency, locale)}
                    </option>
                  ))}
                </select>
              </label>
            </div>

            {/* A vs B Identity & Diff Summary Card */}
            {effectiveDiffA && effectiveDiffB && (() => {
              const allKeys = orderedAxisKeys([effectiveDiffA, effectiveDiffB]);
              const diffAxes = allKeys.filter(
                (k) => (effectiveDiffA.axes?.[k] || '—') !== (effectiveDiffB.axes?.[k] || '—')
              );
              const sharedAxes = allKeys.filter(
                (k) => (effectiveDiffA.axes?.[k] || '—') === (effectiveDiffB.axes?.[k] || '—')
              );
              const dispA = getTrialDisplayStatus(effectiveDiffA);
              const dispB = getTrialDisplayStatus(effectiveDiffB);

              return (
                <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3.5 space-y-2.5">
                  {/* Diff vs Shared Axes */}
                  <div className="flex flex-wrap items-center gap-2 text-[12px]">
                    <span className="font-semibold text-[var(--pb-text-muted)] shrink-0">
                      {t.analytics.diffDiffAxes}:
                    </span>
                    {diffAxes.length > 0 ? (
                      diffAxes.map((k) => (
                        <span
                          key={k}
                          className="inline-flex items-center gap-1.5 px-2.5 py-0.5 rounded-md bg-[var(--pb-surface)] border border-[var(--pb-border-strong)] font-mono text-[11.5px]"
                        >
                          <span className="text-[var(--pb-text-muted)]">{k}:</span>
                          <span className="font-semibold text-blue-700 dark:text-blue-400">
                            {effectiveDiffA.axes?.[k] || '—'}
                          </span>
                          <span className="text-[var(--pb-text-muted)]">↔</span>
                          <span className="font-semibold text-emerald-700 dark:text-emerald-400">
                            {effectiveDiffB.axes?.[k] || '—'}
                          </span>
                        </span>
                      ))
                    ) : (
                      <span className="text-[12px] text-[var(--pb-text-muted)]">
                        {t.analytics.diffIdenticalNote}
                      </span>
                    )}
                  </div>

                  {sharedAxes.length > 0 && (
                    <div className="flex flex-wrap items-center gap-1.5 text-[11.5px] font-mono text-[var(--pb-text-muted)]">
                      <span className="font-sans font-semibold">{t.analytics.diffSharedAxes}:</span>
                      {sharedAxes.map((k, idx) => (
                        <React.Fragment key={k}>
                          {idx > 0 && <span>·</span>}
                          <span>
                            {k}={effectiveDiffA.axes?.[k] || '—'}
                          </span>
                        </React.Fragment>
                      ))}
                    </div>
                  )}

                  {/* Compact A vs B Metric Comparison Strip */}
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5 pt-2 border-t border-[var(--pb-border)] font-mono text-[12px] tabular-nums">
                    {[
                      {
                        tag: t.analytics.diffTrialA,
                        tr: effectiveDiffA,
                        disp: dispA,
                        colorClass:
                          'border-blue-200 dark:border-blue-800/80 bg-blue-50/50 dark:bg-blue-950/30',
                        tagClass: 'text-blue-700 dark:text-blue-400',
                      },
                      {
                        tag: t.analytics.diffTrialB,
                        tr: effectiveDiffB,
                        disp: dispB,
                        colorClass:
                          'border-emerald-200 dark:border-emerald-800/80 bg-emerald-50/50 dark:bg-emerald-950/30',
                        tagClass: 'text-emerald-700 dark:text-emerald-400',
                      },
                    ].map(({ tag, tr, disp, colorClass, tagClass }) => (
                      <div
                        key={tag}
                        className={`rounded-md border px-3 py-2 flex flex-wrap items-center justify-between gap-2 ${colorClass}`}
                      >
                        <div className="flex items-center gap-2 min-w-0">
                          <span className={`font-sans font-bold ${tagClass}`}>{tag}</span>
                          <span
                            className={`font-sans text-[11px] font-semibold px-1.5 py-0.5 rounded ${
                              disp === 'passed'
                                ? 'bg-emerald-100 dark:bg-emerald-950 text-emerald-700 dark:text-emerald-300'
                                : disp === 'pending_evaluation'
                                  ? 'bg-sky-100 dark:bg-sky-950 text-sky-700 dark:text-sky-300'
                                  : disp === 'abandoned'
                                    ? 'bg-rose-100 dark:bg-rose-950 text-rose-700 dark:text-rose-300'
                                    : 'bg-amber-100 dark:bg-amber-950 text-amber-800 dark:text-amber-300'
                            }`}
                          >
                            {t.monitor.statuses[disp]}
                          </span>
                        </div>
                        <div className="flex items-center gap-2 text-[var(--pb-text-secondary)]">
                          <span>
                            {tr.turns} {t.analytics.turnsShort}
                          </span>
                          <span>·</span>
                          <span className="font-semibold text-[var(--pb-text)]">
                            {formatNativeCost(
                              tr.cost_native ?? tr.cost_usd,
                              tr.currency ?? job.currency
                            )}
                          </span>
                          <span>·</span>
                          <span>{((tr.duration_ms || 0) / 1000).toFixed(1)}s</span>
                        </div>
                      </div>
                    ))}
                  </div>
                </div>
              );
            })()}
          </div>

          {diffLoading ? (
            <div className="surface-card rounded-xl p-10 text-center text-[13px] text-[var(--pb-text-muted)]">
              {t.analytics.loadingTraces}
            </div>
          ) : (
            <div className="grid grid-cols-1 lg:grid-cols-2 gap-4 items-start">
              {[
                { label: t.analytics.diffTrialA, accent: '#2563EB', trial: effectiveDiffA, traces: diffTracesA },
                { label: t.analytics.diffTrialB, accent: '#059669', trial: effectiveDiffB, traces: diffTracesB },
              ].map(({ label, accent, trial, traces }) => {
                if (!trial) return null;
                const disp = getTrialDisplayStatus(trial);
                return (
                  <div
                    key={label}
                    className="surface-card rounded-xl overflow-hidden flex flex-col"
                  >
                    <div
                      className="p-4 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)]"
                      style={{ borderTop: `3px solid ${accent}` }}
                    >
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <span className="font-mono text-[13.5px] font-bold" style={{ color: accent }}>
                          {label}: {trial.id}
                        </span>
                        <span
                          className={`inline-flex items-center gap-1 text-[11.5px] font-semibold px-2.5 py-0.5 rounded border ${
                            disp === 'passed'
                              ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800'
                              : disp === 'pending_evaluation'
                                ? 'bg-sky-50 dark:bg-sky-950/60 text-sky-700 dark:text-sky-300 border-sky-200 dark:border-sky-800'
                                : disp === 'abandoned'
                                  ? 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800'
                                  : 'bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border-amber-200 dark:border-amber-800'
                          }`}
                        >
                          {disp === 'passed' ? (
                            <CheckCircle2 className="w-3.5 h-3.5" />
                          ) : disp === 'abandoned' ? (
                            <AlertTriangle className="w-3.5 h-3.5" />
                          ) : (
                            <XCircle className="w-3.5 h-3.5" />
                          )}
                          {t.monitor.statuses[disp]}
                        </span>
                      </div>
                      <div className="mt-1.5 font-mono text-[11.5px] text-[var(--pb-text-secondary)]">
                        {Object.entries(trial.axes ?? {})
                          .map(([k, v]) => `${k}=${v}`)
                          .join(' · ')}
                      </div>
                      <div className="mt-1.5 flex flex-wrap gap-2.5 font-mono text-[12px] text-[var(--pb-text-muted)] tabular-nums">
                        <span>
                          {trial.turns} {t.analytics.turnsShort}
                        </span>
                        <span>·</span>
                        <span>
                          {formatNativeCost(
                            trial.cost_native ?? trial.cost_usd,
                            trial.currency ?? job.currency
                          )}
                        </span>
                        <span>·</span>
                        <span>
                          {trial.net_requests || 0} {t.analytics.netQueriesShort}
                        </span>
                      </div>
                    </div>

                    <div className="p-3.5 space-y-2.5 flex-1">
                      {traces.length === 0 ? (
                        <div className="p-6 text-center text-[12.5px] text-[var(--pb-text-muted)]">
                          {t.analytics.noTraces}
                        </div>
                      ) : (
                        traces.map((ev) => (
                          <div
                            key={`${ev.stream}-${ev.seq}`}
                            className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3 text-[12.5px] space-y-1.5"
                          >
                            <div className="flex items-center justify-between gap-1 font-mono text-[11px]">
                              <span className="font-bold uppercase text-blue-700 dark:text-blue-400">
                                {ev.stream} #{ev.seq}
                                {ev.turn ? ` · T${ev.turn}` : ''}
                              </span>
                              <span className="text-[var(--pb-text-muted)] tabular-nums">
                                {ev.duration_ms || 0}ms
                              </span>
                            </div>

                            {ev.stream === 'llm' && (
                              <div className="space-y-1">
                                <div className="font-mono text-[11.5px] font-semibold">
                                  {ev.model} {ev.upstream_model ? `→ ${ev.upstream_model}` : ''}
                                </div>
                                {(ev.prompt_mutations ?? []).length > 0 && (
                                  <span className="inline-block font-mono text-[11px] px-2 py-0.5 rounded bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border border-amber-200 dark:border-amber-800">
                                    {ev.prompt_mutations!.join(', ')}
                                  </span>
                                )}
                                {ev.response_preview && (
                                  <pre className="text-[11.5px] font-mono text-[var(--pb-text-secondary)] whitespace-pre-wrap break-words max-h-28 overflow-auto">
                                    {formatPreviewText(ev.response_preview)}
                                  </pre>
                                )}
                              </div>
                            )}

                            {ev.stream === 'tool' && (
                              <div className="font-mono text-[11.5px] break-all">
                                $ {ev.cmd} {(ev.args ?? []).join(' ')} (exit {ev.exit_code ?? '—'})
                              </div>
                            )}

                            {ev.stream === 'net' && (
                              <div className="space-y-1">
                                <div className="flex flex-wrap items-center justify-between gap-1">
                                  <span className="font-mono text-[11.5px] font-semibold break-all">
                                    {ev.method || 'GET'} {ev.url || ev.domain}
                                  </span>
                                  {ev.action && <NetActionBadge action={ev.action} />}
                                </div>
                              </div>
                            )}
                          </div>
                        ))
                      )}
                    </div>

                    <div className="px-4 py-3 border-t border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex items-center justify-between">
                      <button
                        onClick={() => {
                          onSelectTrialId(trial.id);
                          onChangeSubTab('trace');
                        }}
                        className="text-[12.5px] font-semibold text-blue-600 dark:text-blue-400 hover:underline cursor-pointer"
                      >
                        {t.analytics.btnOpenFlamegraph}
                      </button>
                      <button
                        onClick={() => downloadTrialAtif(trial.id)}
                        className="inline-flex items-center gap-1 font-mono text-[11.5px] text-[var(--pb-text-muted)] hover:text-[var(--pb-text)] cursor-pointer"
                      >
                        <Download className="w-3.5 h-3.5" />
                        ATIF
                      </button>
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </div>
      )}
    </div>
  );
};

function formatPreviewText(obj: Record<string, unknown>): string {
  const candidates = ['text', 'assistant_text', 'content', 'thinking', 'thought_summary', 'message'];
  for (const k of candidates) {
    if (typeof obj[k] === 'string' && (obj[k] as string).trim()) {
      return obj[k] as string;
    }
  }
  return JSON.stringify(obj, null, 2);
}

const DeltaPill: React.FC<{
  value: number;
  prefix?: string;
  suffix?: string;
  decimals?: number;
  higherIsBetter: boolean;
}> = ({ value, prefix = '', suffix = '', decimals = 1, higherIsBetter }) => {
  if (Math.abs(value) < 0.00005) {
    return <span className="ml-1.5 text-[11px] text-[var(--pb-text-muted)]">±0</span>;
  }
  const good = higherIsBetter ? value > 0 : value < 0;
  const sign = value > 0 ? '+' : '';
  return (
    <span
      className={`ml-1.5 px-1.5 py-0.5 rounded text-[11px] font-semibold ${
        good
          ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300'
          : 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300'
      }`}
    >
      {sign}
      {prefix}
      {value.toFixed(decimals)}
      {suffix}
    </span>
  );
};

const NetActionBadge: React.FC<{ action: string }> = ({ action }) => {
  const { t } = useI18n();
  const known = t.analytics.netActions as Record<string, string>;
  const label = known[action] ?? action.toUpperCase();
  const cls =
    action === 'cache_hit'
      ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border-emerald-200 dark:border-emerald-800'
      : action === 'content_guard_silenced'
        ? 'bg-amber-50 dark:bg-amber-950/60 text-amber-800 dark:text-amber-300 border-amber-200 dark:border-amber-800'
        : action === 'time_cutoff_filtered' || action === 'domain_blocked'
          ? 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border-rose-200 dark:border-rose-800'
          : 'bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-secondary)] border-[var(--pb-border)]';

  return (
    <span className={`font-mono text-[11px] font-semibold px-2 py-0.5 rounded border ${cls}`}>
      {label}
    </span>
  );
};

const SpanDetailInspector: React.FC<{ ev: TraceEvent }> = ({ ev }) => {
  const { t } = useI18n();

  if (ev.stream === 'llm') {
    return (
      <div className="space-y-3.5 text-[13px]">
        <div className="flex flex-wrap gap-2 font-mono text-[11.5px]">
          <span className="px-2.5 py-1 rounded bg-indigo-50 dark:bg-indigo-950/60 text-indigo-700 dark:text-indigo-300 border border-indigo-200 dark:border-indigo-800">
            {ev.client_protocol || '—'} → {ev.upstream_protocol || '—'}
          </span>
          <span className="px-2.5 py-1 rounded bg-[var(--pb-surface-2)] border border-[var(--pb-border)]">
            TTFT {ev.ttft_ms ?? 0}ms / {ev.duration_ms ?? 0}ms
          </span>
          <span className="px-2.5 py-1 rounded bg-emerald-50 dark:bg-emerald-950/50 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800">
            {formatNativeCost(ev.cost_native ?? ev.cost_usd, ev.currency, 5)}
          </span>
        </div>

        <div className="surface-panel rounded-lg p-3 font-mono text-[12px] space-y-1">
          <div>
            <span className="text-[var(--pb-text-muted)]">model: </span>
            <span className="font-semibold">{ev.model || '—'}</span>
          </div>
          {ev.upstream_model && (
            <div>
              <span className="text-[var(--pb-text-muted)]">upstream_model: </span>
              <span className="break-all">{ev.upstream_model}</span>
            </div>
          )}
          {ev.stop_reason && (
            <div>
              <span className="text-[var(--pb-text-muted)]">stop_reason: </span>
              <span>{ev.stop_reason}</span>
            </div>
          )}
        </div>

        <div className="grid grid-cols-3 gap-2.5 font-mono text-[12px] tabular-nums">
          <div className="surface-panel rounded-lg p-2.5">
            <div className="text-[11px] text-[var(--pb-text-muted)]">INPUT</div>
            <div className="font-bold mt-0.5">{(ev.input_tokens ?? 0).toLocaleString()}</div>
          </div>
          <div className="surface-panel rounded-lg p-2.5">
            <div className="text-[11px] text-[var(--pb-text-muted)]">CACHED</div>
            <div className="font-bold text-emerald-700 dark:text-emerald-400 mt-0.5">
              {(ev.cached_tokens ?? 0).toLocaleString()}
            </div>
          </div>
          <div className="surface-panel rounded-lg p-2.5">
            <div className="text-[11px] text-[var(--pb-text-muted)]">OUTPUT</div>
            <div className="font-bold mt-0.5">{(ev.output_tokens ?? 0).toLocaleString()}</div>
          </div>
        </div>

        {(ev.prompt_mutations ?? []).length > 0 && (
          <div className="rounded-lg border border-amber-200 dark:border-amber-800 bg-amber-50/70 dark:bg-amber-950/35 p-3">
            <div className="text-[12px] font-bold text-amber-800 dark:text-amber-300 flex items-center gap-1.5">
              <Sparkles className="w-3.5 h-3.5" />
              {t.analytics.gatewayMutationTitle}: {ev.prompt_mutations!.join(', ')}
            </div>
          </div>
        )}

        {ev.request_preview && Object.keys(ev.request_preview).length > 0 && (
          <div className="space-y-1.5">
            <div className="text-[12px] font-semibold text-[var(--pb-text-muted)]">
              {t.analytics.requestPreviewTitle}
            </div>
            <pre className="rounded-lg bg-[var(--pb-surface-2)] border border-[var(--pb-border)] p-3 font-mono text-[11.5px] whitespace-pre-wrap break-words max-h-44 overflow-auto">
              {JSON.stringify(ev.request_preview, null, 2)}
            </pre>
          </div>
        )}

        {ev.response_preview && Object.keys(ev.response_preview).length > 0 && (
          <div className="space-y-1.5">
            <div className="text-[12px] font-semibold text-[var(--pb-text-muted)]">
              {t.analytics.responsePreviewTitle}
            </div>
            <pre className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-3 font-mono text-[11.5px] whitespace-pre-wrap break-words max-h-56 overflow-auto">
              {JSON.stringify(ev.response_preview, null, 2)}
            </pre>
          </div>
        )}

        {(ev.tool_calls ?? []).length > 0 && (
          <div className="space-y-1.5">
            <div className="text-[12px] font-semibold text-[var(--pb-text-muted)]">
              {t.analytics.toolCallsTitle}
            </div>
            {ev.tool_calls!.map((tc) => (
              <div
                key={tc.id}
                className="rounded-lg bg-blue-50/60 dark:bg-blue-950/40 border border-blue-200 dark:border-blue-800 p-2.5 font-mono text-[12px] break-all"
              >
                <strong className="text-blue-700 dark:text-blue-300">{tc.name}</strong>:{' '}
                {tc.arguments_preview}
              </div>
            ))}
          </div>
        )}

        {ev.error && (
          <div className="rounded-lg bg-rose-50 dark:bg-rose-950/50 border border-rose-200 dark:border-rose-800 p-3 font-mono text-[12px] text-rose-700 dark:text-rose-300">
            {ev.error}
          </div>
        )}
      </div>
    );
  }

  if (ev.stream === 'tool') {
    return (
      <div className="space-y-3.5 text-[13px]">
        <div className="flex flex-wrap gap-2 font-mono text-[11.5px]">
          {ev.pod && (
            <span className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-violet-50 dark:bg-violet-950/60 text-violet-700 dark:text-violet-300 border border-violet-200 dark:border-violet-800">
              <Cpu className="w-3.5 h-3.5" />
              {ev.pod}
            </span>
          )}
          <span
            className={`px-2.5 py-1 rounded font-bold ${
              ev.exit_code === 0
                ? 'bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300'
                : 'bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300'
            }`}
          >
            exit {ev.exit_code ?? '—'}
            {ev.timed_out ? ' (TIMEOUT)' : ''}
          </span>
        </div>

        <div className="rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] p-3 font-mono text-[12px] flex items-center gap-2">
          <Terminal className="w-4 h-4 text-violet-400 shrink-0" />
          <span className="break-all">
            {ev.cmd} {(ev.args ?? []).join(' ')}
          </span>
        </div>

        <div className="grid grid-cols-2 gap-3 font-mono text-[12.5px] tabular-nums">
          <div className="surface-panel rounded-lg p-3">
            <div className="text-[11px] text-[var(--pb-text-muted)]">{t.analytics.coldStart}</div>
            <div className="font-bold text-amber-700 dark:text-amber-400 mt-0.5">
              {ev.cold_start_ms ?? 0} ms
            </div>
          </div>
          <div className="surface-panel rounded-lg p-3">
            <div className="text-[11px] text-[var(--pb-text-muted)]">{t.analytics.warmExec}</div>
            <div className="font-bold mt-0.5">
              {Math.max(0, (ev.duration_ms ?? 0) - (ev.cold_start_ms ?? 0))} ms
            </div>
          </div>
        </div>

        {ev.stdout_preview && (
          <div>
            <div className="font-mono text-[11.5px] text-[var(--pb-text-muted)] mb-1">stdout</div>
            <pre className="rounded-lg bg-[var(--pb-code-bg)] text-emerald-300 p-3 font-mono text-[12px] whitespace-pre-wrap overflow-x-auto max-h-52">
              {ev.stdout_preview}
            </pre>
          </div>
        )}

        {ev.stderr_preview && (
          <div>
            <div className="font-mono text-[11.5px] text-rose-600 mb-1">stderr</div>
            <pre className="rounded-lg bg-rose-950 text-rose-200 border border-rose-800 p-3 font-mono text-[12px] whitespace-pre-wrap max-h-52 overflow-auto">
              {ev.stderr_preview}
            </pre>
          </div>
        )}
      </div>
    );
  }

  return (
    <div className="space-y-3.5 text-[13px]">
      <div className="flex flex-wrap items-center gap-2 font-mono text-[11.5px]">
        <span className="inline-flex items-center gap-1 px-2.5 py-1 rounded bg-rose-50 dark:bg-rose-950/60 text-rose-700 dark:text-rose-300 border border-rose-200 dark:border-rose-800">
          <Globe className="w-3.5 h-3.5" />
          {ev.mode || 'egress'}
        </span>
        {ev.action && <NetActionBadge action={ev.action} />}
        {ev.status_code !== undefined && ev.status_code > 0 && (
          <span className="px-2.5 py-1 rounded bg-[var(--pb-surface-2)] border border-[var(--pb-border)]">
            HTTP {ev.status_code}
          </span>
        )}
      </div>

      <div className="surface-panel rounded-lg p-3.5 space-y-2 font-mono text-[12px]">
        <div>
          <span className="text-[var(--pb-text-muted)]">Method / URL: </span>
          <span className="break-all">
            {ev.method || 'GET'} {ev.url || ev.domain || '—'}
          </span>
        </div>
        {ev.query && (
          <div>
            <span className="text-[var(--pb-text-muted)]">Query: </span>
            <span>{ev.query}</span>
          </div>
        )}
        <div>
          <span className="text-[var(--pb-text-muted)]">Payload: </span>
          <span className="tabular-nums">
            {(ev.bytes ?? 0).toLocaleString()} bytes · {ev.duration_ms ?? 0}ms
          </span>
        </div>
      </div>

      {ev.extra && Object.keys(ev.extra).length > 0 && (
        <div className="rounded-lg border border-blue-200 dark:border-blue-800 bg-blue-50/50 dark:bg-blue-950/30 p-3.5">
          <div className="text-[12px] font-bold text-blue-800 dark:text-blue-300 flex items-center gap-1.5 mb-1">
            <Layers className="w-4 h-4" />
            {t.analytics.netAuditDecision}
          </div>
          <pre className="font-mono text-[11.5px] whitespace-pre-wrap break-words">
            {JSON.stringify(ev.extra, null, 2)}
          </pre>
        </div>
      )}
    </div>
  );
};
