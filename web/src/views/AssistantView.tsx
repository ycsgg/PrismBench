import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { StickToBottom } from 'use-stick-to-bottom';
import {
  Activity,
  AlertTriangle,
  BarChart3,
  Bot,
  ChevronDown,
  ChevronRight,
  Layers,
  Loader2,
  MessageSquarePlus,
  Send,
  Sparkles,
  Square,
  Trash2,
  Wrench,
  X,
} from 'lucide-react';
import type {
  AssetEnvelope,
  AssistantDraftCard,
  AssistantMessage,
  AssistantSession,
  AssistantToolInfo,
  Job,
} from '../types/prism';
import {
  createAssistantSession,
  deleteAssistantSession,
  getAssistantSession,
  getPrismTrajStatus,
  listAssistantSessions,
  listAssistantTools,
  resolveAssistantApproval,
  streamAssistantChat,
  updateAssistantSession,
  type AssistantStreamEvent,
} from '../utils/apiClient';
import { useI18n } from '../i18n';
import { AssistantMarkdown } from './assistant/AssistantMarkdown';
import { ToolStepRow, type ToolStepViewModel } from './assistant/AssistantCards';

const LAST_MODEL_KEY = 'prismbench.assistant.model_id';

export interface AssistantViewProps {
  jobs: Job[];
  modelAssets: AssetEnvelope[];
  activeSessionId: string | null;
  onChangeSessionId: (id: string | null) => void;
  initialContextJobIds?: string[];
  onConsumeInitialContext?: () => void;
  onLoadDraftIntoBuilder: (draft: AssistantDraftCard) => void;
  onOpenJob: (jobId: string) => void;
  onInspectTrial: (trialId: string) => void;
  onJobsMutated: () => void;
}

interface DisplayTurn {
  id: string;
  role: 'user' | 'assistant';
  content: string;
  reasoning?: string;
  tools: ToolStepViewModel[];
  streaming?: boolean;
}

/**
 * Groups persisted flat messages (`user`, `assistant` with tool_calls, `tool` results,
 * final `assistant` reply) into clean visual conversation turns.
 */
function groupMessagesToTurns(messages: AssistantMessage[]): DisplayTurn[] {
  const turns: DisplayTurn[] = [];
  const toolResultByCallId = new Map<string, AssistantMessage>();
  for (const m of messages) {
    if (m.role === 'tool' && m.tool_call_id) {
      toolResultByCallId.set(m.tool_call_id, m);
    }
  }

  let currentAssistant: DisplayTurn | null = null;
  for (const m of messages) {
    if (m.role === 'user') {
      currentAssistant = null;
      turns.push({
        id: m.id,
        role: 'user',
        content: m.content,
        tools: [],
      });
      continue;
    }
    if (m.role === 'assistant') {
      if (!currentAssistant) {
        currentAssistant = {
          id: m.id,
          role: 'assistant',
          content: '',
          reasoning: '',
          tools: [],
        };
        turns.push(currentAssistant);
      }
      if (m.reasoning) {
        currentAssistant.reasoning = currentAssistant.reasoning
          ? `${currentAssistant.reasoning}\n\n${m.reasoning}`
          : m.reasoning;
      }
      if (m.content) {
        currentAssistant.content = currentAssistant.content
          ? `${currentAssistant.content}\n\n${m.content}`
          : m.content;
      }
      for (const tc of m.tool_calls ?? []) {
        const resMsg = toolResultByCallId.get(tc.id);
        const meta = resMsg?.meta;
        currentAssistant.tools.push({
          callId: tc.id,
          name: tc.name,
          source: meta?.source || (tc.name.startsWith('traj_') ? 'prismtraj' : 'prismbench'),
          category: meta?.category || 'read',
          status: resMsg ? (resMsg.tool_ok ? 'ok' : 'error') : 'ok',
          argumentsRaw: tc.arguments,
          summary: meta?.summary,
          resultPreview: resMsg?.content?.slice(0, 1200),
          durationMs: meta?.duration_ms,
          approxTokens: meta?.approx_tokens,
          draftCard: meta?.draft_card,
          chartCard: meta?.chart_card,
          figures: meta?.figures,
          approval: meta?.approval
            ? {
                approvalId: meta.approval.approval_id,
                impact: meta.approval.impact,
                status: meta.approval.status,
                reason: meta.approval.reason,
              }
            : undefined,
        });
      }
    }
  }
  return turns;
}

const ThinkingBlock: React.FC<{ text: string; defaultOpen?: boolean; label: string }> = ({
  text,
  defaultOpen = false,
  label,
}) => {
  const [open, setOpen] = useState(defaultOpen);
  if (!text.trim()) return null;
  return (
    <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)]/50 overflow-hidden">
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        className="w-full px-3 py-1.5 flex items-center gap-1.5 text-[11.5px] font-semibold text-[var(--pb-text-muted)] hover:text-[var(--pb-text)] cursor-pointer"
      >
        {open ? <ChevronDown className="w-3.5 h-3.5" /> : <ChevronRight className="w-3.5 h-3.5" />}
        <span>{label}</span>
      </button>
      {open && (
        <div className="px-3 pb-2.5 pt-1 text-[12px] text-[var(--pb-text-muted)] whitespace-pre-wrap leading-relaxed border-t border-[var(--pb-border)] max-h-60 overflow-y-auto">
          {text}
        </div>
      )}
    </div>
  );
};

export const AssistantView: React.FC<AssistantViewProps> = ({
  jobs,
  modelAssets,
  activeSessionId,
  onChangeSessionId,
  initialContextJobIds,
  onConsumeInitialContext,
  onLoadDraftIntoBuilder,
  onOpenJob,
  onInspectTrial,
  onJobsMutated,
}) => {
  const { t, locale } = useI18n();

  const [sessions, setSessions] = useState<AssistantSession[]>([]);
  const [messages, setMessages] = useState<AssistantMessage[]>([]);
  const [toolsInfo, setToolsInfo] = useState<AssistantToolInfo[]>([]);
  const [prismTrajAvailable, setPrismTrajAvailable] = useState<boolean>(false);

  const [selectedModelId, setSelectedModelId] = useState<string>(() => {
    try {
      return window.localStorage.getItem(LAST_MODEL_KEY) || '';
    } catch {
      return '';
    }
  });
  const [contextJobIds, setContextJobIds] = useState<string[]>([]);
  const [inputText, setInputText] = useState('');
  const [streaming, setStreaming] = useState(false);
  const [liveTurn, setLiveTurn] = useState<DisplayTurn | null>(null);
  const [errorMsg, setErrorMsg] = useState<string | null>(null);
  const abortRef = useRef<AbortController | null>(null);

  // Ensure a valid model is selected once modelAssets load
  useEffect(() => {
    if (modelAssets.length === 0) return;
    if (!selectedModelId || !modelAssets.some((m) => m.id === selectedModelId)) {
      setSelectedModelId(modelAssets[0].id);
    }
  }, [modelAssets, selectedModelId]);

  useEffect(() => {
    if (!selectedModelId) return;
    try {
      window.localStorage.setItem(LAST_MODEL_KEY, selectedModelId);
    } catch {
      // ignore storage errors
    }
  }, [selectedModelId]);

  // Initial load: sessions, tools, PrismTraj status
  const refreshSessions = useCallback(async () => {
    try {
      const list = await listAssistantSessions();
      setSessions(list);
      return list;
    } catch {
      return [] as AssistantSession[];
    }
  }, []);

  useEffect(() => {
    void refreshSessions();
    void listAssistantTools().then(setToolsInfo).catch(() => {});
    void getPrismTrajStatus()
      .then((st) => setPrismTrajAvailable(Boolean(st.enabled && st.available)))
      .catch(() => setPrismTrajAvailable(false));
  }, [refreshSessions]);

  // Apply one-shot handoff context jobs from Analytics / Monitor ("AI Analysis" button)
  useEffect(() => {
    if (initialContextJobIds && initialContextJobIds.length > 0) {
      setContextJobIds(Array.from(new Set(initialContextJobIds)));
      onChangeSessionId(null);
      setMessages([]);
      setLiveTurn(null);
      onConsumeInitialContext?.();
    }
  }, [initialContextJobIds, onChangeSessionId, onConsumeInitialContext]);

  // Load persisted messages whenever activeSessionId changes (unless streaming that session)
  useEffect(() => {
    if (!activeSessionId) {
      setMessages([]);
      return;
    }
    if (streaming) return;
    let cancelled = false;
    getAssistantSession(activeSessionId)
      .then((detail) => {
        if (cancelled) return;
        setMessages(detail.messages ?? []);
        if (detail.session.model_id && modelAssets.some((m) => m.id === detail.session.model_id)) {
          setSelectedModelId(detail.session.model_id);
        }
        setContextJobIds(detail.session.context_job_ids ?? []);
      })
      .catch(() => {
        if (!cancelled) {
          setMessages([]);
        }
      });
    return () => {
      cancelled = true;
    };
  }, [activeSessionId, streaming, modelAssets]);

  const persistedTurns = useMemo(() => groupMessagesToTurns(messages), [messages]);
  const allTurns = useMemo(
    () => (liveTurn ? [...persistedTurns, liveTurn] : persistedTurns),
    [persistedTurns, liveTurn]
  );

  const toggleContextJob = async (jobId: string) => {
    const next = contextJobIds.includes(jobId)
      ? contextJobIds.filter((id) => id !== jobId)
      : [...contextJobIds, jobId];
    setContextJobIds(next);
    if (activeSessionId) {
      try {
        const updated = await updateAssistantSession(activeSessionId, { context_job_ids: next });
        setSessions((prev) => prev.map((s) => (s.id === updated.id ? updated : s)));
      } catch {
        // non-fatal
      }
    }
  };

  const handleNewSession = () => {
    if (streaming) {
      abortRef.current?.abort();
    }
    onChangeSessionId(null);
    setMessages([]);
    setLiveTurn(null);
    setErrorMsg(null);
  };

  const handleDeleteSession = async (id: string) => {
    try {
      await deleteAssistantSession(id);
      setSessions((prev) => prev.filter((s) => s.id !== id));
      if (activeSessionId === id) {
        onChangeSessionId(null);
        setMessages([]);
        setLiveTurn(null);
      }
    } catch {
      // ignore
    }
  };

  const handleResolveApproval = async (
    approvalId: string,
    approved: boolean,
    reason?: string
  ) => {
    await resolveAssistantApproval(approvalId, approved, reason);
  };

  const handleSend = async (overrideText?: string) => {
    const text = (overrideText ?? inputText).trim();
    if (!text || streaming) return;
    if (!selectedModelId) {
      setErrorMsg(t.assistant.noModelsHint);
      return;
    }

    setErrorMsg(null);
    setInputText('');
    setStreaming(true);

    let sessionId = activeSessionId;
    try {
      if (!sessionId) {
        const created = await createAssistantSession({
          title: text.slice(0, 42),
          model_id: selectedModelId,
          context_job_ids: contextJobIds,
        });
        sessionId = created.id;
        setSessions((prev) => [created, ...prev]);
        onChangeSessionId(created.id);
      }

      // Optimistically append user bubble locally until session reloads on done
      const tempUserMsg: AssistantMessage = {
        id: `temp_user_${Date.now()}`,
        session_id: sessionId,
        seq: messages.length + 1,
        role: 'user',
        content: text,
        tool_ok: true,
        created_at: new Date().toISOString(),
      };
      setMessages((prev) => [...prev, tempUserMsg]);

      setLiveTurn({
        id: `live_${Date.now()}`,
        role: 'assistant',
        content: '',
        reasoning: '',
        tools: [],
        streaming: true,
      });

      const controller = new AbortController();
      abortRef.current = controller;

      let mutatedJobs = false;

      await streamAssistantChat(
        sessionId,
        {
          message: text,
          model_id: selectedModelId,
          context_job_ids: contextJobIds,
          language: locale,
        },
        (ev: AssistantStreamEvent) => {
          if (ev.type === 'session' && ev.session) {
            const updatedSess = ev.session;
            setSessions((prev) =>
              prev.some((s) => s.id === updatedSess.id)
                ? prev.map((s) => (s.id === updatedSess.id ? updatedSess : s))
                : [updatedSess, ...prev]
            );
            return;
          }
          if (ev.type === 'error') {
            setErrorMsg(ev.error || t.assistant.assistantErrorFallback);
            return;
          }
          setLiveTurn((prev) => {
            if (!prev) return prev;
            switch (ev.type) {
              case 'thinking_delta':
                return { ...prev, reasoning: (prev.reasoning || '') + (ev.delta || '') };
              case 'text_delta':
                return { ...prev, content: prev.content + (ev.delta || '') };
              case 'tool_start':
                return {
                  ...prev,
                  tools: [
                    ...prev.tools,
                    {
                      callId: ev.call_id || `tc_${Date.now()}`,
                      name: ev.name || 'tool',
                      source: ev.source || 'prismbench',
                      category: ev.category || 'read',
                      status: 'running',
                      argsPreview: ev.args_preview,
                      argumentsRaw: ev.arguments,
                    },
                  ],
                };
              case 'approval_required':
                return {
                  ...prev,
                  tools: prev.tools.map((tool) =>
                    tool.callId === ev.call_id
                      ? {
                          ...tool,
                          status: 'awaiting_approval',
                          approval: {
                            approvalId: ev.approval_id || '',
                            impact: ev.impact || '',
                            status: 'pending',
                          },
                        }
                      : tool
                  ),
                };
              case 'approval_resolved':
                return {
                  ...prev,
                  tools: prev.tools.map((tool) =>
                    tool.callId === ev.call_id && tool.approval
                      ? {
                          ...tool,
                          status: ev.approved ? 'running' : 'error',
                          approval: {
                            ...tool.approval,
                            status: ev.approved ? 'approved' : 'rejected',
                            reason: ev.reason,
                          },
                        }
                      : tool
                  ),
                };
              case 'tool_end':
                if (ev.action_receipt) {
                  mutatedJobs = true;
                }
                return {
                  ...prev,
                  tools: prev.tools.map((tool) =>
                    tool.callId === ev.call_id
                      ? {
                          ...tool,
                          status: ev.ok ? 'ok' : 'error',
                          summary: ev.summary,
                          resultPreview: ev.result_preview,
                          durationMs: ev.duration_ms,
                          approxTokens: ev.approx_tokens,
                          draftCard: ev.draft_card ?? tool.draftCard,
                          chartCard: ev.chart_card ?? tool.chartCard,
                          figures: ev.figures ?? tool.figures,
                        }
                      : tool
                  ),
                };
              default:
                return prev;
            }
          });
        },
        controller.signal
      );

      if (mutatedJobs) {
        onJobsMutated();
      }
      if (sessionId) {
        const detail = await getAssistantSession(sessionId);
        setMessages(detail.messages ?? []);
        void refreshSessions();
      }
    } catch (err) {
      if ((err as Error)?.name !== 'AbortError') {
        setErrorMsg(err instanceof Error ? err.message : String(err));
      }
    } finally {
      abortRef.current = null;
      setLiveTurn(null);
      setStreaming(false);
    }
  };

  const starters = [
    {
      icon: Activity,
      title: t.assistant.starters.inspectTitle,
      desc: t.assistant.starters.inspectDesc,
      prompt: t.assistant.starters.inspectPrompt,
      accent: 'text-blue-600 dark:text-blue-400',
    },
    {
      icon: BarChart3,
      title: t.assistant.starters.compareTitle,
      desc: t.assistant.starters.compareDesc,
      prompt: t.assistant.starters.comparePrompt,
      accent: 'text-indigo-600 dark:text-indigo-400',
    },
    {
      icon: Wrench,
      title: t.assistant.starters.draftTitle,
      desc: t.assistant.starters.draftDesc,
      prompt: t.assistant.starters.draftPrompt,
      accent: 'text-emerald-600 dark:text-emerald-400',
    },
    {
      icon: Layers,
      title: t.assistant.starters.opsTitle,
      desc: t.assistant.starters.opsDesc,
      prompt: t.assistant.starters.opsPrompt,
      accent: 'text-amber-600 dark:text-amber-400',
    },
  ];

  const pinnedJobs = useMemo(
    () =>
      contextJobIds
        .map((id) => jobs.find((j) => j.id === id))
        .filter((j): j is Job => Boolean(j)),
    [contextJobIds, jobs]
  );

  return (
    <div className="grid grid-cols-1 lg:grid-cols-12 gap-4 h-[calc(100vh-110px)] min-h-[600px]">
      {/* Left Rail: Sessions + Pinned Experiment Context */}
      <aside className="lg:col-span-3 surface-card rounded-xl flex flex-col overflow-hidden min-h-0">
        <div className="p-3 border-b border-[var(--pb-border)]">
          <button
            type="button"
            onClick={handleNewSession}
            className="w-full inline-flex items-center justify-center gap-2 px-3 py-2 rounded-lg bg-blue-600 hover:bg-blue-700 text-white text-[13px] font-semibold transition cursor-pointer"
          >
            <MessageSquarePlus className="w-4 h-4" />
            {t.assistant.newSession}
          </button>
        </div>

        {/* Sessions List */}
        <div className="flex-1 overflow-y-auto p-2.5 space-y-1 min-h-0">
          <div className="px-2 py-1 text-[11px] font-semibold uppercase tracking-wide text-[var(--pb-text-muted)]">
            {t.assistant.sessionsTitle}
          </div>
          {sessions.length === 0 ? (
            <div className="px-2 py-4 text-[12px] text-[var(--pb-text-muted)]">
              {t.assistant.noSessions}
            </div>
          ) : (
            sessions.map((s) => {
              const active = s.id === activeSessionId;
              return (
                <div
                  key={s.id}
                  className={`group flex items-center gap-1.5 px-2.5 py-2 rounded-lg text-[12.5px] transition ${
                    active
                      ? 'bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 font-semibold border border-blue-200 dark:border-blue-800'
                      : 'text-[var(--pb-text-secondary)] hover:bg-[var(--pb-surface-2)] border border-transparent'
                  }`}
                >
                  <button
                    type="button"
                    onClick={() => onChangeSessionId(s.id)}
                    className="flex-1 min-w-0 text-left truncate cursor-pointer"
                  >
                    {s.title}
                  </button>
                  <button
                    type="button"
                    title={t.assistant.deleteSessionTitle}
                    onClick={(e) => {
                      e.stopPropagation();
                      void handleDeleteSession(s.id);
                    }}
                    className="opacity-0 group-hover:opacity-100 p-1 rounded text-[var(--pb-text-muted)] hover:text-rose-600 cursor-pointer transition"
                  >
                    <Trash2 className="w-3.5 h-3.5" />
                  </button>
                </div>
              );
            })
          )}
        </div>

        {/* Context Job Pinner */}
        <div className="border-t border-[var(--pb-border)] p-3 space-y-2 max-h-[250px] flex flex-col">
          <div>
            <div className="text-[11.5px] font-bold text-[var(--pb-text)]">
              {t.assistant.contextJobsTitle} ({contextJobIds.length})
            </div>
            <div className="text-[11px] text-[var(--pb-text-muted)]">
              {t.assistant.contextJobsHint}
            </div>
          </div>
          <div className="overflow-y-auto space-y-1 pr-0.5 flex-1">
            {jobs.length === 0 ? (
              <div className="text-[11.5px] text-[var(--pb-text-muted)]">
                {t.assistant.noJobsAvailable}
              </div>
            ) : (
              jobs.slice(0, 15).map((j) => {
                const checked = contextJobIds.includes(j.id);
                return (
                  <label
                    key={j.id}
                    className={`flex items-center gap-2 px-2 py-1.5 rounded-md text-[12px] cursor-pointer transition ${
                      checked
                        ? 'bg-blue-50/80 dark:bg-blue-950/50 text-blue-800 dark:text-blue-200'
                        : 'hover:bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)]'
                    }`}
                  >
                    <input
                      type="checkbox"
                      checked={checked}
                      onChange={() => void toggleContextJob(j.id)}
                      className="rounded border-slate-300 text-blue-600 focus:ring-blue-500"
                    />
                    <span className="truncate flex-1 font-medium" title={`${j.name} (${j.id})`}>
                      {j.name}
                    </span>
                    <span className="font-mono text-[10.5px] text-[var(--pb-text-muted)] shrink-0">
                      {(j.binary_trials ?? 0) === 0 && (j.evaluated_trials ?? 0) > 0
                        ? `${j.evaluated_trials}/${j.total_trials}`
                        : `${j.passed_trials}/${j.total_trials}`}
                    </span>
                  </label>
                );
              })
            )}
          </div>
        </div>
      </aside>

      {/* Main Chat Column */}
      <section className="lg:col-span-9 surface-card rounded-xl flex flex-col overflow-hidden min-h-0">
        {/* Top Bar: Model Selector + Pinned Jobs + PrismTraj Tools Status */}
        <div className="px-4 py-2.5 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)]/60 flex flex-wrap items-center justify-between gap-2.5">
          <div className="flex flex-wrap items-center gap-2 min-w-0">
            <label className="inline-flex items-center gap-1.5 text-[12px] font-semibold text-[var(--pb-text-muted)]">
              <Bot className="w-4 h-4 text-blue-600 dark:text-blue-400" />
              <span>{t.assistant.modelLabel}:</span>
              <select
                value={selectedModelId}
                disabled={streaming || modelAssets.length === 0}
                onChange={(e) => setSelectedModelId(e.target.value)}
                className="px-2.5 py-1 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] font-mono text-[12px] text-[var(--pb-text)] focus:outline-none focus:border-blue-500"
              >
                {modelAssets.length === 0 ? (
                  <option value="">{t.assistant.noModelsHint}</option>
                ) : (
                  modelAssets.map((m) => (
                    <option key={m.id} value={m.id}>
                      {m.name} ({m.id})
                    </option>
                  ))
                )}
              </select>
            </label>

            {pinnedJobs.map((j) => (
              <span
                key={j.id}
                className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md bg-blue-50 dark:bg-blue-950/60 border border-blue-200 dark:border-blue-800 text-[11.5px] text-blue-700 dark:text-blue-300 font-medium"
              >
                <button
                  type="button"
                  onClick={() => onOpenJob(j.id)}
                  className="hover:underline cursor-pointer truncate max-w-[140px]"
                >
                  {j.name}
                </button>
                <button
                  type="button"
                  onClick={() => void toggleContextJob(j.id)}
                  className="hover:text-rose-500 cursor-pointer"
                >
                  <X className="w-3 h-3" />
                </button>
              </span>
            ))}
          </div>

          <div className="flex items-center gap-2 text-[11.5px] shrink-0">
            <span
              className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full border font-medium ${
                prismTrajAvailable
                  ? 'border-emerald-200 dark:border-emerald-800 bg-emerald-50/70 dark:bg-emerald-950/40 text-emerald-700 dark:text-emerald-300'
                  : 'border-amber-200 dark:border-amber-800 bg-amber-50/70 dark:bg-amber-950/40 text-amber-700 dark:text-amber-300'
              }`}
            >
              <span
                className={`w-1.5 h-1.5 rounded-full ${
                  prismTrajAvailable ? 'bg-emerald-500' : 'bg-amber-500'
                }`}
              />
              <span>
                {prismTrajAvailable ? t.assistant.prismTrajReady : t.assistant.prismTrajOffline}
              </span>
              {toolsInfo.length > 0 && (
                <span className="font-mono opacity-80">
                  · {toolsInfo.length} {t.assistant.toolsCountLabel}
                </span>
              )}
            </span>
          </div>
        </div>

        {/* Message Scroll Area (StickToBottom prevents scroll-fighting during streaming) */}
        <StickToBottom className="flex-1 overflow-y-auto relative min-h-0" resize="smooth" initial="instant">
          <StickToBottom.Content className="p-5 space-y-5 max-w-4xl mx-auto">
            {allTurns.length === 0 ? (
              <div className="py-10 space-y-6">
                <div className="text-center space-y-2 max-w-xl mx-auto">
                  <div className="w-11 h-11 rounded-2xl bg-blue-50 dark:bg-blue-950/70 border border-blue-200 dark:border-blue-800 flex items-center justify-center mx-auto">
                    <Sparkles className="w-5 h-5 text-blue-600 dark:text-blue-400" />
                  </div>
                  <h2 className="text-[17px] font-bold text-[var(--pb-text)]">
                    {t.assistant.emptyTitle}
                  </h2>
                  <p className="text-[13px] text-[var(--pb-text-muted)] leading-relaxed">
                    {t.assistant.emptySubtitle}
                  </p>
                </div>

                <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                  {starters.map((st) => {
                    const Icon = st.icon;
                    return (
                      <button
                        key={st.title}
                        type="button"
                        disabled={!selectedModelId || streaming}
                        onClick={() => void handleSend(st.prompt)}
                        className="text-left p-4 rounded-xl border border-[var(--pb-border)] bg-[var(--pb-surface-2)]/50 hover:border-blue-500 hover:bg-[var(--pb-surface-2)] disabled:opacity-40 transition space-y-1.5 cursor-pointer"
                      >
                        <div className="flex items-center gap-2 font-semibold text-[13.5px] text-[var(--pb-text)]">
                          <Icon className={`w-4 h-4 shrink-0 ${st.accent}`} />
                          <span>{st.title}</span>
                        </div>
                        <p className="text-[12px] text-[var(--pb-text-muted)] leading-relaxed">
                          {st.desc}
                        </p>
                      </button>
                    );
                  })}
                </div>
              </div>
            ) : (
              allTurns.map((turn) =>
                turn.role === 'user' ? (
                  <div key={turn.id} className="flex justify-end">
                    <div className="max-w-[82%] rounded-2xl rounded-br-sm bg-blue-600 text-white px-4 py-2.5 text-[13.5px] leading-relaxed whitespace-pre-wrap shadow-xs">
                      {turn.content}
                    </div>
                  </div>
                ) : (
                  <div key={turn.id} className="flex items-start gap-3">
                    <div className="w-7 h-7 rounded-lg bg-blue-50 dark:bg-blue-950/70 border border-blue-200 dark:border-blue-800 flex items-center justify-center shrink-0 mt-0.5">
                      <Sparkles className="w-3.5 h-3.5 text-blue-600 dark:text-blue-400" />
                    </div>
                    <div className="flex-1 min-w-0 space-y-2.5">
                      {turn.reasoning && (
                        <ThinkingBlock
                          text={turn.reasoning}
                          defaultOpen={Boolean(turn.streaming && !turn.content)}
                          label={t.assistant.thinkingLabel}
                        />
                      )}

                      {turn.tools.length > 0 && (
                        <div className="space-y-2">
                          {turn.tools.map((step) => (
                            <ToolStepRow
                              key={step.callId}
                              step={step}
                              onLoadDraft={onLoadDraftIntoBuilder}
                              onResolveApproval={handleResolveApproval}
                            />
                          ))}
                        </div>
                      )}

                      {turn.content ? (
                        <AssistantMarkdown
                          content={turn.content}
                          onClickJobId={onOpenJob}
                          onClickTrialId={onInspectTrial}
                        />
                      ) : turn.streaming && turn.tools.length === 0 && !turn.reasoning ? (
                        <div className="inline-flex items-center gap-2 text-[12.5px] text-[var(--pb-text-muted)]">
                          <Loader2 className="w-3.5 h-3.5 animate-spin text-blue-600" />
                          <span>{t.assistant.thinkingInProgress}</span>
                        </div>
                      ) : null}
                    </div>
                  </div>
                )
              )
            )}
          </StickToBottom.Content>
        </StickToBottom>

        {/* Error Banner */}
        {errorMsg && (
          <div className="mx-4 mb-2 rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 px-3.5 py-2 text-[12.5px] text-rose-700 dark:text-rose-300 flex items-center justify-between gap-2">
            <div className="flex items-center gap-2 min-w-0">
              <AlertTriangle className="w-4 h-4 shrink-0" />
              <span className="truncate">{errorMsg}</span>
            </div>
            <button
              type="button"
              onClick={() => setErrorMsg(null)}
              className="p-0.5 hover:text-rose-900 cursor-pointer"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </div>
        )}

        {/* Composer */}
        <div className="p-3 border-t border-[var(--pb-border)] bg-[var(--pb-surface)]">
          <div className="max-w-4xl mx-auto flex items-end gap-2">
            <textarea
              rows={2}
              value={inputText}
              disabled={streaming}
              onChange={(e) => setInputText(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && !e.shiftKey) {
                  e.preventDefault();
                  void handleSend();
                }
              }}
              placeholder={t.assistant.inputPlaceholder}
              className="flex-1 resize-none px-3.5 py-2.5 rounded-xl border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[13.5px] text-[var(--pb-text)] focus:outline-none focus:border-blue-500 max-h-40"
            />
            {streaming ? (
              <button
                type="button"
                onClick={() => abortRef.current?.abort()}
                className="inline-flex items-center gap-1.5 px-4 py-2.5 rounded-xl bg-rose-600 hover:bg-rose-700 text-white text-[13px] font-semibold transition cursor-pointer shrink-0 h-[44px]"
              >
                <Square className="w-3.5 h-3.5 fill-current" />
                {t.assistant.stopBtn}
              </button>
            ) : (
              <button
                type="button"
                disabled={!inputText.trim() || !selectedModelId}
                onClick={() => void handleSend()}
                className="inline-flex items-center gap-1.5 px-4 py-2.5 rounded-xl bg-blue-600 hover:bg-blue-700 disabled:opacity-40 text-white text-[13px] font-semibold transition cursor-pointer shrink-0 h-[44px]"
              >
                <Send className="w-3.5 h-3.5" />
                {t.assistant.sendBtn}
              </button>
            )}
          </div>
        </div>
      </section>
    </div>
  );
};
