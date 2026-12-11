import React from 'react';
import { Activity, AlertTriangle } from 'lucide-react';
import type { Trial } from '../../types/prism';
import { formatNativeCost, getTrialDisplayStatus } from '../../utils/apiClient';
import { formatWallClock, getTrialPrimaryMetricChip } from '../../utils/trialFormat';
import { useI18n } from '../../i18n';
import { formatCompactTokens, getLiveDurationMs } from './monitorStyles';

export interface TrialSummaryCardsProps {
  trial: Trial;
  jobCurrency: string;
  nowMs: number;
  isActive: boolean;
}

export const TrialSummaryCards: React.FC<TrialSummaryCardsProps> = ({
  trial,
  jobCurrency,
  nowMs,
  isActive,
}) => {
  const { t } = useI18n();
  const disp = getTrialDisplayStatus(trial);
  const primaryChip = getTrialPrimaryMetricChip(trial);

  return (
    <>
      <div className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-6 gap-3 text-[12.5px] tabular-nums">
        <div className="surface-card rounded-xl p-3">
          <div className="text-[11px] text-[var(--pb-text-muted)]">{t.monitor.colStatus}</div>
          <div className="font-bold mt-1 flex flex-wrap items-center gap-1.5">
            {isActive && <Activity className="w-3.5 h-3.5 text-blue-600 animate-pulse" />}
            <span>{t.monitor.statuses[disp]}</span>
            {primaryChip && (
              <span className="font-mono text-[11px] font-semibold px-1.5 py-0.5 rounded bg-teal-50 dark:bg-teal-950/60 text-teal-700 dark:text-teal-300 border border-teal-200 dark:border-teal-800">
                {primaryChip.text}
              </span>
            )}
          </div>
        </div>
        <div className="surface-card rounded-xl p-3">
          <div className="text-[11px] text-[var(--pb-text-muted)]">{t.monitor.colTurns}</div>
          <div className="font-mono font-bold mt-1">
            {trial.budget?.max_turns && trial.budget.max_turns > 0
              ? `${trial.turns} / ${trial.budget.max_turns}`
              : trial.turns}
          </div>
        </div>
        <div className="surface-card rounded-xl p-3">
          <div className="text-[11px] text-[var(--pb-text-muted)]">{t.monitor.colTokens}</div>
          <div className="font-mono font-bold mt-1">
            {formatCompactTokens(trial.input_tokens + trial.output_tokens)}{' '}
            <span className="text-[11px] text-[var(--pb-text-muted)] font-normal">
              ({t.monitor.tokenInput} {formatCompactTokens(trial.input_tokens)} ·{' '}
              {t.monitor.tokenOutput} {formatCompactTokens(trial.output_tokens)} ·{' '}
              <span className="text-emerald-700 dark:text-emerald-400">
                {t.monitor.tokenCached} {formatCompactTokens(trial.cached_tokens)}
                {trial.input_tokens > 0
                  ? ` ${Math.round((trial.cached_tokens / trial.input_tokens) * 100)}%`
                  : ''}
              </span>
              )
            </span>
          </div>
        </div>
        <div className="surface-card rounded-xl p-3">
          <div className="text-[11px] text-[var(--pb-text-muted)]">{t.monitor.colCost}</div>
          <div className="font-mono font-bold mt-1 text-blue-700 dark:text-blue-400">
            {formatNativeCost(trial.cost_native ?? trial.cost_usd, trial.currency ?? jobCurrency)}
          </div>
        </div>
        <div className="surface-card rounded-xl p-3">
          <div className="text-[11px] text-[var(--pb-text-muted)]">{t.monitor.colDuration}</div>
          <div className="font-mono font-bold mt-1">
            {formatWallClock(getLiveDurationMs(trial, nowMs))}
          </div>
        </div>
        <div className="surface-card rounded-xl p-3">
          <div className="text-[11px] text-[var(--pb-text-muted)]">
            {t.analytics.metricNetTools}
          </div>
          <div className="font-mono font-bold mt-1">
            {trial.tool_calls || 0} tools · {trial.net_requests || 0} net
          </div>
        </div>
      </div>

      {trial.error && (
        <div className="rounded-xl border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/40 p-3.5 flex items-start gap-2.5 text-[12.5px] text-rose-800 dark:text-rose-200">
          <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5 text-rose-600" />
          <div className="min-w-0 space-y-0.5">
            <div className="font-bold">{t.monitor.errorBannerTitle}</div>
            <pre className="font-mono text-[12px] whitespace-pre-wrap break-words">
              {trial.error}
            </pre>
          </div>
        </div>
      )}
    </>
  );
};
