import React, { useState } from 'react';
import {
  AlertTriangle,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  FileCode,
  Loader2,
  ShieldAlert,
  Wrench,
  XCircle,
} from 'lucide-react';
import type {
  AssistantChartCard as AssistantChartCardSpec,
  AssistantDraftCard,
  AssistantFigure,
} from '../../types/prism';
import { localizeWarning, useI18n } from '../../i18n';
import { AssistantChartCard } from './AssistantChartCard';
import { AssistantFigureCard } from './AssistantFigureCard';

export interface ToolStepViewModel {
  callId: string;
  name: string;
  source: string;
  category: string;
  status: 'running' | 'ok' | 'error' | 'awaiting_approval';
  argsPreview?: string;
  argumentsRaw?: string;
  summary?: string;
  resultPreview?: string;
  durationMs?: number;
  approxTokens?: number;
  draftCard?: AssistantDraftCard;
  chartCard?: AssistantChartCardSpec;
  figures?: AssistantFigure[];
  approval?: {
    approvalId: string;
    impact: string;
    status: 'pending' | 'approved' | 'rejected' | 'timeout';
    reason?: string;
  };
}

export const ToolStepRow: React.FC<{
  step: ToolStepViewModel;
  onLoadDraft?: (draft: AssistantDraftCard) => void;
  onResolveApproval?: (approvalId: string, approved: boolean, reason?: string) => Promise<void>;
}> = ({ step, onLoadDraft, onResolveApproval }) => {
  const { t } = useI18n();
  const [expanded, setExpanded] = useState(false);

  const isTraj = step.source === 'prismtraj';

  return (
    <div className="space-y-2">
      <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)]/70 overflow-hidden">
        <button
          type="button"
          onClick={() => setExpanded((v) => !v)}
          className="w-full px-3 py-1.5 flex items-center gap-2 text-left text-[12px] hover:bg-[var(--pb-surface-2)] transition cursor-pointer"
        >
          {expanded ? (
            <ChevronDown className="w-3.5 h-3.5 text-[var(--pb-text-muted)] shrink-0" />
          ) : (
            <ChevronRight className="w-3.5 h-3.5 text-[var(--pb-text-muted)] shrink-0" />
          )}

          {step.status === 'running' && (
            <Loader2 className="w-3.5 h-3.5 animate-spin text-blue-600 dark:text-blue-400 shrink-0" />
          )}
          {step.status === 'awaiting_approval' && (
            <ShieldAlert className="w-3.5 h-3.5 text-amber-600 dark:text-amber-400 shrink-0" />
          )}
          {step.status === 'ok' && (
            <CheckCircle2 className="w-3.5 h-3.5 text-emerald-600 dark:text-emerald-400 shrink-0" />
          )}
          {step.status === 'error' && (
            <XCircle className="w-3.5 h-3.5 text-rose-600 dark:text-rose-400 shrink-0" />
          )}

          <span
            className={`px-1.5 py-0.2 rounded font-mono text-[10px] font-semibold shrink-0 ${
              isTraj
                ? 'bg-indigo-100 dark:bg-indigo-950/70 text-indigo-700 dark:text-indigo-300'
                : 'bg-blue-100 dark:bg-blue-950/70 text-blue-700 dark:text-blue-300'
            }`}
          >
            {isTraj ? 'PrismTraj' : 'PrismBench'}
          </span>

          <code className="font-mono font-semibold text-[var(--pb-text)] shrink-0">
            {step.name}
          </code>

          <span className="text-[var(--pb-text-muted)] truncate flex-1 font-mono text-[11.5px]">
            {step.status === 'running'
              ? t.assistant.toolRunning
              : step.summary || step.argsPreview || ''}
          </span>

          {step.durationMs != null && step.durationMs > 0 && (
            <span className="font-mono text-[10.5px] text-[var(--pb-text-muted)] tabular-nums shrink-0">
              {step.durationMs}ms
            </span>
          )}
        </button>

        {expanded && (() => {
          let pythonCode: string | null = null;
          let pythonStdout: string | null = null;
          let pythonStderr: string | null = null;
          if (step.name === 'run_analysis_python') {
            try {
              const parsedArgs = JSON.parse(step.argumentsRaw || '') as { code?: unknown };
              if (typeof parsedArgs.code === 'string' && parsedArgs.code.trim()) {
                pythonCode = parsedArgs.code;
              }
            } catch {
              // fallback to raw preview
            }
            try {
              const parsedRes = JSON.parse(step.resultPreview || '') as {
                stdout?: unknown;
                stderr?: unknown;
              };
              if (typeof parsedRes.stdout === 'string' && parsedRes.stdout.trim()) {
                pythonStdout = parsedRes.stdout;
              }
              if (typeof parsedRes.stderr === 'string' && parsedRes.stderr.trim()) {
                pythonStderr = parsedRes.stderr;
              }
            } catch {
              // fallback to raw preview
            }
          }

          return (
            <div className="px-3 py-2.5 border-t border-[var(--pb-border)] bg-[var(--pb-surface)] space-y-2 text-[11.5px] font-mono">
              {pythonCode ? (
                <div>
                  <div className="text-[10.5px] font-sans font-semibold text-[var(--pb-text-muted)] mb-1">
                    Python
                  </div>
                  <pre className="p-2.5 rounded bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] overflow-x-auto max-h-64 whitespace-pre">
                    {pythonCode}
                  </pre>
                </div>
              ) : (
                (step.argumentsRaw || step.argsPreview) && (
                  <div>
                    <div className="text-[10.5px] font-sans font-semibold text-[var(--pb-text-muted)] mb-1">
                      {t.assistant.toolArgsLabel}
                    </div>
                    <pre className="p-2 rounded bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] overflow-x-auto max-h-40 whitespace-pre-wrap break-all">
                      {step.argumentsRaw || step.argsPreview}
                    </pre>
                  </div>
                )
              )}
              {pythonStdout || pythonStderr ? (
                <div className="space-y-2">
                  {pythonStdout && (
                    <div>
                      <div className="text-[10.5px] font-sans font-semibold text-[var(--pb-text-muted)] mb-1">
                        stdout
                      </div>
                      <pre className="p-2 rounded bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] overflow-x-auto max-h-56 whitespace-pre-wrap break-all">
                        {pythonStdout}
                      </pre>
                    </div>
                  )}
                  {pythonStderr && (
                    <div>
                      <div className="text-[10.5px] font-sans font-semibold text-rose-600 dark:text-rose-400 mb-1">
                        stderr
                      </div>
                      <pre className="p-2 rounded bg-rose-50 dark:bg-rose-950/40 text-rose-700 dark:text-rose-300 overflow-x-auto max-h-44 whitespace-pre-wrap break-all">
                        {pythonStderr}
                      </pre>
                    </div>
                  )}
                </div>
              ) : (
                step.resultPreview && (
                  <div>
                    <div className="text-[10.5px] font-sans font-semibold text-[var(--pb-text-muted)] mb-1">
                      {t.assistant.toolResultLabel}
                    </div>
                    <pre className="p-2 rounded bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] overflow-x-auto max-h-56 whitespace-pre-wrap break-all">
                      {step.resultPreview}
                    </pre>
                  </div>
                )
              )}
            </div>
          );
        })()}
      </div>

      {step.approval && onResolveApproval && (
        <ApprovalGateCard
          toolName={step.name}
          approvalId={step.approval.approvalId}
          impact={step.approval.impact}
          status={step.approval.status}
          resolvedReason={step.approval.reason}
          onResolve={onResolveApproval}
        />
      )}

      {step.draftCard && onLoadDraft && (
        <DraftExperimentCard draft={step.draftCard} onLoadDraft={onLoadDraft} />
      )}

      {step.chartCard && <AssistantChartCard chart={step.chartCard} />}

      {step.figures &&
        step.figures.length > 0 &&
        step.figures.map((fig) => <AssistantFigureCard key={fig.id} figure={fig} />)}
    </div>
  );
};

export const DraftExperimentCard: React.FC<{
  draft: AssistantDraftCard;
  onLoadDraft: (draft: AssistantDraftCard) => void;
}> = ({ draft, onLoadDraft }) => {
  const { t, locale } = useI18n();
  const [showYaml, setShowYaml] = useState(false);

  return (
    <div className="rounded-xl border border-blue-200 dark:border-blue-800 bg-blue-50/50 dark:bg-blue-950/30 p-4 space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2 min-w-0">
          <Wrench className="w-4 h-4 text-blue-600 dark:text-blue-400 shrink-0" />
          <span className="text-[13px] font-bold text-[var(--pb-text)]">
            {t.assistant.draftCardTitle}
          </span>
          {draft.name && (
            <code className="font-mono text-[11.5px] px-2 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)] text-[var(--pb-text)]">
              {draft.name}
            </code>
          )}
        </div>
        <button
          type="button"
          onClick={() => onLoadDraft(draft)}
          className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-lg bg-blue-600 hover:bg-blue-700 text-white text-[12.5px] font-semibold transition cursor-pointer shrink-0"
        >
          <Wrench className="w-3.5 h-3.5" />
          {t.assistant.draftLoadBtn}
        </button>
      </div>

      <div className="flex flex-wrap items-center gap-2 text-[12px] font-mono">
        <span className="px-2 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)]">
          {t.assistant.draftTrialsLabel}: <strong>{draft.trial_count}</strong>
        </span>
        {typeof draft.estimated_max_cost_usd === 'number' && draft.estimated_max_cost_usd > 0 && (
          <span className="px-2 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)] text-amber-700 dark:text-amber-300">
            {t.assistant.draftCostLabel}: ${draft.estimated_max_cost_usd.toFixed(2)}
          </span>
        )}
        {draft.models && draft.models.length > 0 && (
          <span className="px-2 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)]">
            models: {draft.models.join(', ')}
          </span>
        )}
        {draft.harnesses && draft.harnesses.length > 0 && (
          <span className="px-2 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)]">
            harnesses: {draft.harnesses.join(', ')}
          </span>
        )}
        {typeof draft.benchmarks_count === 'number' && (
          <span className="px-2 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)]">
            benchmarks: {draft.benchmarks_count}
          </span>
        )}
        {draft.toolsets && draft.toolsets.length > 0 && (
          <span className="px-2 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)]">
            toolsets: {draft.toolsets.join('+')}
          </span>
        )}
      </div>

      {draft.warnings && draft.warnings.length > 0 && (
        <div className="text-[11.5px] text-amber-800 dark:text-amber-300 flex items-start gap-1.5">
          <AlertTriangle className="w-3.5 h-3.5 shrink-0 mt-0.5" />
          <span>{draft.warnings.map((w) => localizeWarning(w, locale)).join(' · ')}</span>
        </div>
      )}

      <div>
        <button
          type="button"
          onClick={() => setShowYaml((v) => !v)}
          className="inline-flex items-center gap-1 text-[11.5px] font-semibold text-blue-700 dark:text-blue-400 hover:underline cursor-pointer"
        >
          <FileCode className="w-3.5 h-3.5" />
          {t.assistant.draftYamlToggle}
        </button>
        {showYaml && (
          <pre className="mt-2 p-3 rounded-lg bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] font-mono text-[11.5px] overflow-x-auto max-h-60">
            {draft.yaml}
          </pre>
        )}
      </div>
    </div>
  );
};

export const ApprovalGateCard: React.FC<{
  toolName: string;
  approvalId: string;
  impact: string;
  status: 'pending' | 'approved' | 'rejected' | 'timeout';
  resolvedReason?: string;
  onResolve: (approvalId: string, approved: boolean, reason?: string) => Promise<void>;
}> = ({ toolName, approvalId, impact, status, resolvedReason, onResolve }) => {
  const { t } = useI18n();
  const [reason, setReason] = useState('');
  const [submitting, setSubmitting] = useState(false);

  const handleDecision = async (approved: boolean) => {
    setSubmitting(true);
    try {
      await onResolve(approvalId, approved, reason.trim() || undefined);
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div
      className={`rounded-xl border p-4 space-y-2.5 ${
        status === 'pending'
          ? 'border-amber-300 dark:border-amber-700 bg-amber-50/80 dark:bg-amber-950/40'
          : status === 'approved'
            ? 'border-emerald-200 dark:border-emerald-800 bg-emerald-50/50 dark:bg-emerald-950/30'
            : 'border-rose-200 dark:border-rose-800 bg-rose-50/50 dark:bg-rose-950/30'
      }`}
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <ShieldAlert className="w-4 h-4 text-amber-600 dark:text-amber-400 shrink-0" />
          <span className="text-[13px] font-bold text-[var(--pb-text)]">
            {t.assistant.approvalTitle}
          </span>
          <code className="font-mono text-[11.5px] px-1.5 py-0.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)]">
            {toolName}
          </code>
        </div>
        {status !== 'pending' && (
          <span
            className={`text-[11px] font-semibold px-2 py-0.5 rounded ${
              status === 'approved'
                ? 'bg-emerald-100 dark:bg-emerald-950 text-emerald-700 dark:text-emerald-300'
                : 'bg-rose-100 dark:bg-rose-950 text-rose-700 dark:text-rose-300'
            }`}
          >
            {status === 'approved'
              ? t.assistant.approvalApprovedBadge
              : status === 'timeout'
                ? t.assistant.approvalTimeoutBadge
                : t.assistant.approvalRejectedBadge}
          </span>
        )}
      </div>

      <div className="text-[12.5px] text-[var(--pb-text-secondary)]">{impact}</div>
      {resolvedReason && (
        <div className="text-[11.5px] text-[var(--pb-text-muted)]">{resolvedReason}</div>
      )}

      {status === 'pending' && (
        <div className="flex flex-wrap items-center gap-2 pt-1">
          <input
            type="text"
            value={reason}
            disabled={submitting}
            onChange={(e) => setReason(e.target.value)}
            placeholder={t.assistant.approvalReasonPlaceholder}
            className="flex-1 min-w-[180px] px-2.5 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[12px] text-[var(--pb-text)] focus:outline-none focus:border-blue-500"
          />
          <button
            type="button"
            disabled={submitting}
            onClick={() => void handleDecision(false)}
            className="px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-rose-500 text-[12px] font-semibold text-[var(--pb-text)] disabled:opacity-40 cursor-pointer"
          >
            {t.assistant.approvalRejectBtn}
          </button>
          <button
            type="button"
            disabled={submitting}
            onClick={() => void handleDecision(true)}
            className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-lg bg-rose-600 hover:bg-rose-700 text-white text-[12px] font-semibold disabled:opacity-40 cursor-pointer"
          >
            {submitting && <Loader2 className="w-3.5 h-3.5 animate-spin" />}
            {t.assistant.approvalConfirmBtn}
          </button>
        </div>
      )}
    </div>
  );
};
