import type { TraceEvent, Trial } from '../types/prism';

export function buildAtifTrajectory(trial: Trial, events: TraceEvent[]) {
  return {
    schema_version: 'atif/1.0',
    exporter: 'prismbench-webui/0.1',
    exported_at: new Date().toISOString(),
    trial: {
      trial_id: trial.trial_id,
      job_id: trial.job_id,
      ablation_group: trial.ablation_group,
      group_label: trial.group_label,
      status: trial.status,
      reward: trial.reward,
      axes: trial.axes,
      resolved_digests: trial.digests,
      metrics: {
        turns: trial.turns,
        max_turns: trial.max_turns,
        input_tokens: trial.input_tokens,
        output_tokens: trial.output_tokens,
        cached_tokens: trial.cached_tokens,
        cost_usd: trial.cost_usd,
        duration_ms: trial.duration_ms,
        timeout_124_count: trial.timeout_124_count,
        tool_calls_count: trial.tool_calls_count,
        net_queries_count: trial.net_queries_count,
        vcr_hits_count: trial.vcr_hits_count,
        content_guard_drops: trial.content_guard_drops,
        post_search_abandoned: trial.post_search_abandoned,
      },
    },
    steps: events.map((ev) => ({
      seq: ev.seq,
      ts: ev.ts,
      offset_ms: ev.offset_ms,
      stream: ev.stream,
      turn: ev.turn,
      duration_ms: ev.duration_ms,
      payload: ev,
    })),
  };
}

export function downloadAtifTrajectory(trial: Trial, events: TraceEvent[]): void {
  const payload = buildAtifTrajectory(trial, events);
  const blob = new Blob([JSON.stringify(payload, null, 2)], { type: 'application/json' });
  const url = URL.createObjectURL(blob);
  const anchor = document.createElement('a');
  anchor.href = url;
  anchor.download = `trajectory-${trial.trial_id}-${trial.ablation_group.toLowerCase()}.json`;
  document.body.appendChild(anchor);
  anchor.click();
  document.body.removeChild(anchor);
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}
