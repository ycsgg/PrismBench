import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { TraceEvent } from '../types/prism';
import { fetchTrialTraces } from '../utils/apiClient';

export type TraceStreamKind = 'llm' | 'tool' | 'net';
export type TraceStreamFilter = 'all' | TraceStreamKind;

export interface TraceStreamCounts {
  all: number;
  llm: number;
  tool: number;
  net: number;
}

export interface UseTrialTracesOptions {
  trialId: string | null;
  enabled?: boolean;
  expandRefs?: boolean;
  includeRaw?: boolean;
  liveEvents?: TraceEvent[];
  pollIntervalMs?: number;
  defaultNewestFirst?: boolean;
}

export interface UseTrialTracesResult {
  traces: TraceEvent[];
  filteredTraces: TraceEvent[];
  streamCounts: TraceStreamCounts;
  streamFilter: TraceStreamFilter;
  setStreamFilter: (filter: TraceStreamFilter) => void;
  enabledStreams: Record<TraceStreamKind, boolean>;
  toggleStream: (stream: TraceStreamKind) => void;
  newestFirst: boolean;
  setNewestFirst: (value: boolean | ((prev: boolean) => boolean)) => void;
  loading: boolean;
  error: string | null;
  refresh: () => Promise<void>;
}

const ALL_STREAMS_ENABLED: Record<TraceStreamKind, boolean> = {
  llm: true,
  tool: true,
  net: true,
};

/**
 * Fetches persisted trial traces (supporting `expand_refs` & `include_raw`),
 * merges live SSE trace events deduplicated by `stream:seq`, optionally polls
 * while active, and provides unified single-chip or multi-toggle stream filtering.
 */
export function useTrialTraces({
  trialId,
  enabled = true,
  expandRefs = true,
  includeRaw = false,
  liveEvents = [],
  pollIntervalMs = 0,
  defaultNewestFirst = false,
}: UseTrialTracesOptions): UseTrialTracesResult {
  const [fetched, setFetched] = useState<{ trialId: string | null; items: TraceEvent[] }>({
    trialId: null,
    items: [],
  });
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [enabledStreams, setEnabledStreams] =
    useState<Record<TraceStreamKind, boolean>>(ALL_STREAMS_ENABLED);
  const [newestFirst, setNewestFirst] = useState(defaultNewestFirst);
  const reqSeqRef = useRef(0);

  const load = useCallback(
    async (targetId: string, showSpinner: boolean) => {
      const reqSeq = ++reqSeqRef.current;
      if (showSpinner) {
        setLoading(true);
        setError(null);
        setFetched((prev) => (prev.trialId === targetId ? prev : { trialId: targetId, items: [] }));
      }
      try {
        const items = await fetchTrialTraces(targetId, { expandRefs, includeRaw });
        if (reqSeqRef.current !== reqSeq) return;
        setFetched({ trialId: targetId, items });
        setError(null);
      } catch (err) {
        if (reqSeqRef.current !== reqSeq) return;
        setError(err instanceof Error ? err.message : String(err));
        if (showSpinner) setFetched({ trialId: targetId, items: [] });
      } finally {
        if (reqSeqRef.current === reqSeq && showSpinner) {
          setLoading(false);
        }
      }
    },
    [expandRefs, includeRaw]
  );

  useEffect(() => {
    if (!enabled || !trialId) {
      setLoading(false);
      return;
    }
    void load(trialId, true);
  }, [enabled, trialId, load]);

  useEffect(() => {
    if (!enabled || !trialId || pollIntervalMs <= 0) return;
    const timer = window.setInterval(() => {
      void load(trialId, false);
    }, pollIntervalMs);
    return () => window.clearInterval(timer);
  }, [enabled, trialId, pollIntervalMs, load]);

  const refresh = useCallback(async () => {
    if (!trialId) return;
    await load(trialId, false);
  }, [trialId, load]);

  const traces = useMemo(() => {
    if (!trialId) return [];
    const byKey = new Map<string, TraceEvent>();
    if (fetched.trialId === trialId) {
      for (const ev of fetched.items) {
        if (ev.trial_id && ev.trial_id !== trialId) continue;
        byKey.set(`${ev.stream}:${ev.seq}`, ev);
      }
    }
    for (const ev of liveEvents) {
      if (ev.trial_id !== trialId) continue;
      byKey.set(`${ev.stream}:${ev.seq}`, ev);
    }
    const list = Array.from(byKey.values());
    list.sort((a, b) => {
      const ta = Date.parse(a.ts || '') || 0;
      const tb = Date.parse(b.ts || '') || 0;
      if (ta !== tb) return ta - tb;
      return (a.seq ?? 0) - (b.seq ?? 0);
    });
    return list;
  }, [trialId, fetched, liveEvents]);

  const streamCounts = useMemo<TraceStreamCounts>(() => {
    const c: TraceStreamCounts = { all: traces.length, llm: 0, tool: 0, net: 0 };
    for (const ev of traces) {
      if (ev.stream === 'llm') c.llm += 1;
      else if (ev.stream === 'tool') c.tool += 1;
      else if (ev.stream === 'net') c.net += 1;
    }
    return c;
  }, [traces]);

  const streamFilter = useMemo<TraceStreamFilter>(() => {
    const active = (['llm', 'tool', 'net'] as const).filter((k) => enabledStreams[k]);
    if (active.length === 1) return active[0];
    return 'all';
  }, [enabledStreams]);

  const setStreamFilter = useCallback((filter: TraceStreamFilter) => {
    if (filter === 'all') {
      setEnabledStreams(ALL_STREAMS_ENABLED);
    } else {
      setEnabledStreams({
        llm: filter === 'llm',
        tool: filter === 'tool',
        net: filter === 'net',
      });
    }
  }, []);

  const toggleStream = useCallback((stream: TraceStreamKind) => {
    setEnabledStreams((prev) => ({ ...prev, [stream]: !prev[stream] }));
  }, []);

  const filteredTraces = useMemo(() => {
    const list = traces.filter((ev) => {
      if (ev.stream === 'llm') return enabledStreams.llm;
      if (ev.stream === 'tool') return enabledStreams.tool;
      if (ev.stream === 'net') return enabledStreams.net;
      return true;
    });
    return newestFirst ? [...list].reverse() : list;
  }, [traces, enabledStreams, newestFirst]);

  return {
    traces,
    filteredTraces,
    streamCounts,
    streamFilter,
    setStreamFilter,
    enabledStreams,
    toggleStream,
    newestFirst,
    setNewestFirst,
    loading,
    error,
    refresh,
  };
}
