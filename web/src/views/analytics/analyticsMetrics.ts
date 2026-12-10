import type { Trial } from '../../types/prism';
import { getTrialDisplayStatus } from '../../utils/apiClient';

export interface CellMetrics {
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

export function trialCellIdentity(tr: Trial): string {
  if (tr.group_key) return tr.group_key;
  return Object.entries(tr.axes ?? {})
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([k, v]) => `${k}=${v}`)
    .join('|');
}

export function unbiasedPassAtK(n: number, c: number, k: number): number {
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

export function computeStdDev(values: number[]): number | null {
  if (values.length <= 1) return null;
  const mean = values.reduce((s, v) => s + v, 0) / values.length;
  const variance = values.reduce((s, v) => s + (v - mean) ** 2, 0) / values.length;
  return Math.sqrt(variance);
}

export function formatTtft(ms: number | null): string {
  if (ms == null || ms <= 0) return '—';
  if (ms < 1000) return `${Math.round(ms)}ms`;
  return `${(ms / 1000).toFixed(2)}s`;
}

export function getAxisVal(tr: Trial, axis: string): string {
  if (axis === 'group_key') return tr.group_key || 'default';
  return tr.axes?.[axis] || '—';
}

export function computeRepeatK(trials: Trial[]): number {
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
}

export function aggregateTrials(trials: Trial[], repeatK = 1): CellMetrics {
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
