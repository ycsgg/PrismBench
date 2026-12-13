import { useCallback, useEffect, useRef, useState } from 'react';
import type { Job, TraceEvent, Trial } from '../types/prism';
import { subscribeJobEvents } from '../utils/apiClient';

export interface UseJobEventsOptions {
  jobId: string | null;
  jobStatus?: string | null;
  onConnected?: (jobId: string) => void;
  onJobUpdated?: (job: Job) => void;
  onTrialUpdated?: (trial: Trial) => void;
  onJobTerminal?: (job: Job) => void;
  maxLiveEvents?: number;
  reconnectDelayMs?: number;
}

export interface UseJobEventsResult {
  liveTraceEvents: TraceEvent[];
  sseConnected: boolean;
  clearLiveEvents: () => void;
}

const TERMINAL_STATUSES = new Set(['completed', 'failed', 'cancelled']);

function isActiveStatus(status?: string | null): boolean {
  return !status || status === 'running' || status === 'pending' || status === 'paused';
}

function liveTraceEventKey(ev: TraceEvent): string {
  return ev.attempt_id
    ? `${ev.attempt_id}:${ev.seq}`
    : `${ev.trial_id}:${ev.stream}:${ev.seq}`;
}

/**
 * Subscribes to live Server-Sent Events (`/api/v1/jobs/{id}/events`) for an
 * active job, automatically reconnecting on transient disconnects and
 * maintaining a deduplicated ring buffer of live trace events.
 */
export function useJobEvents({
  jobId,
  jobStatus,
  onConnected,
  onJobUpdated,
  onTrialUpdated,
  onJobTerminal,
  maxLiveEvents = 600,
  reconnectDelayMs = 3000,
}: UseJobEventsOptions): UseJobEventsResult {
  const [liveTraceEvents, setLiveTraceEvents] = useState<TraceEvent[]>([]);
  const [sseConnected, setSseConnected] = useState(false);
  const [reconnectTick, setReconnectTick] = useState(0);

  const handlersRef = useRef({ onConnected, onJobUpdated, onTrialUpdated, onJobTerminal });
  handlersRef.current = { onConnected, onJobUpdated, onTrialUpdated, onJobTerminal };
  const lastEventIdRef = useRef<string | null>(null);

  const clearLiveEvents = useCallback(() => {
    setLiveTraceEvents([]);
  }, []);

  useEffect(() => {
    setLiveTraceEvents([]);
    lastEventIdRef.current = null;
  }, [jobId]);

  useEffect(() => {
    if (!jobId || !isActiveStatus(jobStatus)) {
      setSseConnected(false);
      return;
    }

    let disposed = false;
    let reconnectTimer: number | null = null;

    const unsubscribe = subscribeJobEvents(
      jobId,
      {
        onOpen: () => {
          if (disposed) return;
          setSseConnected(true);
          handlersRef.current.onConnected?.(jobId);
        },
        onEventId: (eventId) => {
          if (disposed) return;
          lastEventIdRef.current = eventId;
        },
        onJobUpdated: (updatedJob) => {
          if (disposed) return;
          setSseConnected(true);
          handlersRef.current.onJobUpdated?.(updatedJob);
          if (TERMINAL_STATUSES.has(updatedJob.status)) {
            setSseConnected(false);
            handlersRef.current.onJobTerminal?.(updatedJob);
          }
        },
        onTrialUpdated: (updatedTrial) => {
          if (disposed) return;
          handlersRef.current.onTrialUpdated?.(updatedTrial);
        },
        onTraceEvent: (ev) => {
          if (disposed) return;
          setLiveTraceEvents((prev) => {
            const key = liveTraceEventKey(ev);
            const exists = prev.some((x) => liveTraceEventKey(x) === key);
            if (exists) {
              return prev.map((x) => (liveTraceEventKey(x) === key ? ev : x));
            }
            return [...prev, ev].slice(-maxLiveEvents);
          });
        },
        onError: () => {
          if (disposed) return;
          setSseConnected(false);
          if (reconnectDelayMs > 0 && reconnectTimer === null) {
            reconnectTimer = window.setTimeout(() => {
              reconnectTimer = null;
              if (!disposed) {
                setReconnectTick((n) => n + 1);
              }
            }, reconnectDelayMs);
          }
        },
      },
      { lastEventId: lastEventIdRef.current }
    );

    return () => {
      disposed = true;
      if (reconnectTimer !== null) window.clearTimeout(reconnectTimer);
      unsubscribe();
      setSseConnected(false);
    };
  }, [jobId, jobStatus, maxLiveEvents, reconnectDelayMs, reconnectTick]);

  return {
    liveTraceEvents,
    sseConnected,
    clearLiveEvents,
  };
}
