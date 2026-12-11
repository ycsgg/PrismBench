import React, { useEffect, useMemo, useReducer } from 'react';
import {
  Activity,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Cpu,
  KeyRound,
  Lock,
  RefreshCw,
  Search,
  Trash2,
  X,
  XCircle,
} from 'lucide-react';
import type {
  AssetEnvelope,
  DiscoveredModel,
  ModelAssetPayload,
  ModelProtocol,
  ProtocolProbeResult,
} from '../types/prism';
import {
  asNumber,
  asRecord,
  asString,
  asStringArray,
  discoverModels,
  getModelPricing,
  probeModelProtocol,
} from '../utils/apiClient';
import { NumericInput } from './NumericInput';
import { useI18n } from '../i18n';

interface ModelEditorModalProps {
  open: boolean;
  editingModel?: AssetEnvelope | null;
  onClose: () => void;
  onSave: (payload: ModelAssetPayload, editingId?: string) => Promise<void>;
  onDelete?: (id: string) => Promise<void>;
}

const PROTOCOL_OPTIONS: Array<{ id: ModelProtocol; label: string }> = [
  { id: 'openai_chat', label: 'OpenAI Chat' },
  { id: 'openai_responses', label: 'OpenAI Responses' },
  { id: 'anthropic_messages', label: 'Anthropic Messages' },
];

const DEFAULT_STRIP_TOOL_PRESETS = [
  'web_search*',
  'web_fetch*',
  'code_interpreter*',
  'file_search*',
  'computer_use*',
  'google_search*',
  'url_context*',
];

function parseStripPatterns(text: string): string[] {
  return Array.from(
    new Set(
      text
        .split(/[\n,]+/)
        .map((s) => s.trim())
        .filter(Boolean)
    )
  );
}

interface ModelEditorState {
  // Endpoint & Auth
  baseUrl: string;
  authMode: 'direct' | 'env';
  apiKey: string;
  apiKeyEnv: string;
  hadExistingApiKey: boolean;
  // Discover & Probe
  upstreamModel: string;
  protocol: ModelProtocol;
  discovering: boolean;
  discoverError: string | null;
  discoveredModels: DiscoveredModel[];
  discoverLatencyMs: number | null;
  discoverFilter: string;
  probing: boolean;
  probeError: string | null;
  probeResults: ProtocolProbeResult[];
  recommendedProtocol: string | null;
  supportedProtocols: string[];
  hasReasoning: boolean;
  // Identity & Concurrency
  modelId: string;
  displayName: string;
  tagsText: string;
  maxConcurrency: number;
  maxOutputTokens: number;
  stripServerToolsText: string;
  // Native Pricing
  pricingOpen: boolean;
  currency: string;
  perTokens: number;
  priceInput: number;
  priceOutput: number;
  priceCacheRead: number;
  priceCacheWrite: number;
  // Submission
  saving: boolean;
  deleting: boolean;
  formError: string | null;
}

type ModelEditorAction =
  | { type: 'RESET'; editingModel?: AssetEnvelope | null }
  | { type: 'PATCH'; patch: Partial<ModelEditorState> };

function slugifyModelId(upstream: string): string {
  const tail = upstream.includes('/') ? upstream.split('/').pop() || upstream : upstream;
  return tail
    .toLowerCase()
    .replace(/[^a-z0-9._-]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 64);
}

function prettifyModelName(upstream: string): string {
  const tail = upstream.includes('/') ? upstream.split('/').pop() || upstream : upstream;
  return tail
    .split(/[-_]+/)
    .filter(Boolean)
    .map((part) => (part.length <= 3 ? part.toUpperCase() : part[0].toUpperCase() + part.slice(1)))
    .join(' ');
}

function normalizeProtocol(raw: string): ModelProtocol {
  if (raw === 'openai_responses' || raw === 'anthropic_messages' || raw === 'openai_chat') {
    return raw;
  }
  return 'openai_chat';
}

function createInitialModelState(editingModel?: AssetEnvelope | null): ModelEditorState {
  const base: ModelEditorState = {
    baseUrl: '',
    authMode: 'direct',
    apiKey: '',
    apiKeyEnv: '',
    hadExistingApiKey: false,
    upstreamModel: '',
    protocol: 'openai_chat',
    discovering: false,
    discoverError: null,
    discoveredModels: [],
    discoverLatencyMs: null,
    discoverFilter: '',
    probing: false,
    probeError: null,
    probeResults: [],
    recommendedProtocol: null,
    supportedProtocols: [],
    hasReasoning: false,
    modelId: '',
    displayName: '',
    tagsText: '',
    maxConcurrency: 0,
    maxOutputTokens: 0,
    stripServerToolsText: '',
    pricingOpen: false,
    currency: 'USD',
    perTokens: 1_000_000,
    priceInput: 0,
    priceOutput: 0,
    priceCacheRead: 0,
    priceCacheWrite: 0,
    saving: false,
    deleting: false,
    formError: null,
  };

  if (!editingModel) return base;

  const spec = asRecord(editingModel.spec);
  const caps = asRecord(spec.capabilities);
  const existingEnv = asString(spec.api_key_env);
  const existingKey = asString(spec.api_key);
  const pricing = getModelPricing(editingModel);
  const isEnvOnly = Boolean(existingEnv && !existingKey);

  return {
    ...base,
    baseUrl: asString(spec.base_url),
    authMode: isEnvOnly ? 'env' : 'direct',
    apiKey: '',
    apiKeyEnv: existingEnv,
    hadExistingApiKey: !isEnvOnly && (Boolean(existingKey) || !existingEnv),
    upstreamModel: asString(spec.upstream_model),
    protocol: normalizeProtocol(asString(spec.protocol) || asString(spec.upstream_protocol)),
    supportedProtocols: asStringArray(caps.supported_protocols),
    hasReasoning: Boolean(caps.reasoning),
    modelId: editingModel.id,
    displayName: editingModel.name,
    tagsText: (editingModel.tags ?? []).join(', '),
    maxConcurrency: asNumber(spec.max_concurrency, 0),
    maxOutputTokens: asNumber(spec.max_output_tokens, 0),
    stripServerToolsText: asStringArray(spec.strip_server_tools).join(', '),
    pricingOpen: Boolean(pricing),
    currency: pricing?.currency || 'USD',
    perTokens: pricing?.per_tokens || 1_000_000,
    priceInput: pricing?.input || 0,
    priceOutput: pricing?.output || 0,
    priceCacheRead: pricing?.cache_read || 0,
    priceCacheWrite: pricing?.cache_write || 0,
  };
}

function modelEditorReducer(state: ModelEditorState, action: ModelEditorAction): ModelEditorState {
  switch (action.type) {
    case 'RESET':
      return createInitialModelState(action.editingModel);
    case 'PATCH':
      return { ...state, ...action.patch };
  }
}

export const ModelEditorModal: React.FC<ModelEditorModalProps> = ({
  open,
  editingModel,
  onClose,
  onSave,
  onDelete,
}) => {
  const { t } = useI18n();
  const [state, dispatch] = useReducer(modelEditorReducer, undefined, () =>
    createInitialModelState(editingModel)
  );
  const patch = (next: Partial<ModelEditorState>) => dispatch({ type: 'PATCH', patch: next });

  useEffect(() => {
    if (!open) return;
    dispatch({ type: 'RESET', editingModel });
  }, [open, editingModel]);

  const filteredDiscovered = useMemo(() => {
    const q = state.discoverFilter.trim().toLowerCase();
    if (!q) return state.discoveredModels;
    return state.discoveredModels.filter(
      (m) =>
        m.id.toLowerCase().includes(q) ||
        (m.display_name ?? '').toLowerCase().includes(q) ||
        (m.owned_by ?? '').toLowerCase().includes(q)
    );
  }, [state.discoveredModels, state.discoverFilter]);

  if (!open) return null;

  const authPayload = () =>
    state.authMode === 'env'
      ? { api_key_env: state.apiKeyEnv.trim() || undefined }
      : { api_key: state.apiKey.trim() || undefined };

  const handleFetchModels = async () => {
    if (!state.baseUrl.trim()) {
      patch({ discoverError: t.modelEditor.baseUrlRequired });
      return;
    }
    patch({ discovering: true, discoverError: null });
    try {
      const resp = await discoverModels({ base_url: state.baseUrl.trim(), ...authPayload() });
      if (!resp.ok) {
        patch({
          discoverLatencyMs: resp.latency_ms ?? null,
          discoverError: resp.error || t.common.loadError,
          discoveredModels: [],
        });
      } else {
        patch({
          discoverLatencyMs: resp.latency_ms ?? null,
          discoveredModels: resp.models ?? [],
        });
      }
    } catch (err) {
      patch({ discoverError: err instanceof Error ? err.message : t.common.loadError });
    } finally {
      patch({ discovering: false });
    }
  };

  const handleSelectDiscovered = (m: DiscoveredModel) => {
    patch({
      upstreamModel: m.id,
      ...(!editingModel && !state.modelId.trim() ? { modelId: slugifyModelId(m.id) } : {}),
      ...(!state.displayName.trim()
        ? { displayName: m.display_name || prettifyModelName(m.id) }
        : {}),
    });
  };

  const handleProbeProtocols = async () => {
    if (!state.baseUrl.trim()) {
      patch({ probeError: t.modelEditor.baseUrlRequired });
      return;
    }
    if (!state.upstreamModel.trim()) {
      patch({ probeError: t.modelEditor.upstreamRequired });
      return;
    }
    patch({ probing: true, probeError: null });
    try {
      const resp = await probeModelProtocol({
        base_url: state.baseUrl.trim(),
        upstream_model: state.upstreamModel.trim(),
        protocol: 'auto',
        ...(editingModel ? { model_id: editingModel.id } : {}),
        ...authPayload(),
      });
      const rec = resp.recommended_protocol ? normalizeProtocol(resp.recommended_protocol) : null;
      patch({
        probeResults: resp.results ?? [],
        ...(rec ? { recommendedProtocol: rec, protocol: rec } : {}),
        ...(Array.isArray(resp.supported_protocols)
          ? { supportedProtocols: resp.supported_protocols }
          : {}),
        ...((resp.results ?? []).some((r) => r.supported && r.has_reasoning)
          ? { hasReasoning: true }
          : {}),
        ...(!resp.ok && resp.error ? { probeError: resp.error } : {}),
      });
    } catch (err) {
      patch({ probeError: err instanceof Error ? err.message : t.common.loadError });
    } finally {
      patch({ probing: false });
    }
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!state.baseUrl.trim()) {
      patch({ formError: t.modelEditor.baseUrlRequired });
      return;
    }
    if (!state.upstreamModel.trim()) {
      patch({ formError: t.modelEditor.upstreamRequired });
      return;
    }
    const finalName = state.displayName.trim() || prettifyModelName(state.upstreamModel.trim());
    if (!finalName) {
      patch({ formError: t.modelEditor.nameRequired });
      return;
    }

    const tags = state.tagsText
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean);

    const stripServerTools = parseStripPatterns(state.stripServerToolsText);

    const hasPricing =
      state.priceInput > 0 ||
      state.priceOutput > 0 ||
      state.priceCacheRead > 0 ||
      state.priceCacheWrite > 0;

    const keepExisting =
      Boolean(editingModel) &&
      state.authMode === 'direct' &&
      !state.apiKey.trim() &&
      state.hadExistingApiKey;

    const finalSupported =
      state.supportedProtocols.length > 0
        ? Array.from(new Set([...state.supportedProtocols, state.protocol]))
        : [state.protocol];

    const payload: ModelAssetPayload = {
      ...(editingModel
        ? {}
        : { id: state.modelId.trim() || slugifyModelId(state.upstreamModel.trim()) }),
      name: finalName,
      tags,
      ...(keepExisting ? { keep_existing_api_key: true } : {}),
      spec: {
        base_url: state.baseUrl.trim(),
        protocol: state.protocol,
        upstream_protocol: state.protocol,
        upstream_model: state.upstreamModel.trim(),
        ...(state.authMode === 'env'
          ? { api_key_env: state.apiKeyEnv.trim() || undefined }
          : state.apiKey.trim()
            ? { api_key: state.apiKey.trim() }
            : {}),
        max_concurrency: Math.max(0, Math.trunc(state.maxConcurrency)),
        max_output_tokens: Math.max(0, Math.trunc(state.maxOutputTokens)),
        ...(stripServerTools.length > 0 ? { strip_server_tools: stripServerTools } : {}),
        ...(hasPricing
          ? {
              pricing: {
                currency: state.currency.trim().toUpperCase() || 'USD',
                per_tokens: state.perTokens > 0 ? state.perTokens : 1_000_000,
                input: state.priceInput,
                output: state.priceOutput,
                ...(state.priceCacheRead > 0 ? { cache_read: state.priceCacheRead } : {}),
                ...(state.priceCacheWrite > 0 ? { cache_write: state.priceCacheWrite } : {}),
              },
            }
          : {}),
        capabilities: {
          supported_protocols: finalSupported,
          reasoning: state.hasReasoning,
          tool_calling: true,
        },
      },
    };

    patch({ saving: true, formError: null });
    try {
      await onSave(payload, editingModel?.id);
      onClose();
    } catch (err) {
      patch({ formError: err instanceof Error ? err.message : t.common.loadError });
    } finally {
      patch({ saving: false });
    }
  };

  const handleDelete = async () => {
    if (!editingModel || !onDelete) return;
    patch({ deleting: true, formError: null });
    try {
      await onDelete(editingModel.id);
      onClose();
    } catch (err) {
      patch({ formError: err instanceof Error ? err.message : t.common.loadError });
    } finally {
      patch({ deleting: false });
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/45 backdrop-blur-[1px] p-4"
      onClick={onClose}
    >
      <form
        onSubmit={(e) => void handleSubmit(e)}
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-2xl rounded-xl border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] shadow-xl overflow-hidden flex flex-col max-h-[90vh]"
      >
        {/* Header */}
        <div className="px-5 py-3.5 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex items-center justify-between gap-3">
          <div className="flex items-center gap-2 text-[14.5px] font-bold text-[var(--pb-text)]">
            <Cpu className="w-4 h-4 text-indigo-600 dark:text-indigo-400" />
            <span>{editingModel ? t.modelEditor.editTitle : t.modelEditor.createTitle}</span>
          </div>
          <button
            type="button"
            onClick={onClose}
            className="p-1 rounded-md text-[var(--pb-text-muted)] hover:text-[var(--pb-text)] hover:bg-[var(--pb-surface)] cursor-pointer"
          >
            <X className="w-4 h-4" />
          </button>
        </div>

        {/* Body */}
        <div className="p-5 space-y-5 overflow-y-auto flex-1">
          {state.formError && (
            <div className="rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 px-3 py-2 text-[12.5px] text-rose-700 dark:text-rose-300">
              {state.formError}
            </div>
          )}

          <EndpointAuthSection
            state={state}
            isEditing={Boolean(editingModel)}
            onPatch={patch}
          />

          <DiscoverProbeSection
            state={state}
            filteredDiscovered={filteredDiscovered}
            onPatch={patch}
            onFetchModels={() => void handleFetchModels()}
            onSelectDiscovered={handleSelectDiscovered}
            onProbeProtocols={() => void handleProbeProtocols()}
          />

          <IdentityConcurrencySection
            state={state}
            isEditing={Boolean(editingModel)}
            onPatch={patch}
          />

          <NativePricingSection state={state} onPatch={patch} />
        </div>

        {/* Footer */}
        <div className="px-5 py-3 border-t border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex items-center justify-between gap-3">
          <div>
            {editingModel && onDelete && (
              <button
                type="button"
                disabled={state.deleting || state.saving}
                onClick={() => void handleDelete()}
                className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-rose-200 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/40 hover:bg-rose-100 disabled:opacity-50 text-rose-700 dark:text-rose-300 text-[12.5px] font-semibold cursor-pointer"
              >
                <Trash2 className="w-3.5 h-3.5" />
                {state.deleting ? t.modelEditor.deleting : t.modelEditor.btnDeleteModel}
              </button>
            )}
          </div>

          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={onClose}
              className="px-3.5 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-slate-400 text-[12.5px] font-semibold text-[var(--pb-text-secondary)] cursor-pointer"
            >
              {t.modelEditor.btnCancel}
            </button>
            <button
              type="submit"
              disabled={state.saving || state.deleting}
              className="px-4 py-1.5 rounded-lg bg-blue-600 hover:bg-blue-700 disabled:opacity-50 text-white text-[12.5px] font-semibold cursor-pointer"
            >
              {state.saving ? t.modelEditor.btnSaving : t.modelEditor.btnSave}
            </button>
          </div>
        </div>
      </form>
    </div>
  );
};

const EndpointAuthSection: React.FC<{
  state: ModelEditorState;
  isEditing: boolean;
  onPatch: (patch: Partial<ModelEditorState>) => void;
}> = ({ state, isEditing, onPatch }) => {
  const { t } = useI18n();
  return (
    <div className="space-y-3">
      <div className="flex items-center gap-2 text-[12.5px] font-bold text-indigo-700 dark:text-indigo-300">
        <KeyRound className="w-3.5 h-3.5" />
        <span>{t.modelEditor.secEndpoint}</span>
      </div>

      <div>
        <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
          {t.modelEditor.baseUrlLabel} *
        </label>
        <input
          type="text"
          value={state.baseUrl}
          onChange={(e) => onPatch({ baseUrl: e.target.value })}
          placeholder={t.modelEditor.baseUrlPlaceholder}
          className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-indigo-600"
        />
      </div>

      <div className="space-y-2">
        <div className="inline-flex items-center rounded-lg p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)]">
          <button
            type="button"
            onClick={() => onPatch({ authMode: 'direct' })}
            className={`px-2.5 py-1 rounded-md text-[12px] font-semibold transition cursor-pointer ${
              state.authMode === 'direct'
                ? 'bg-indigo-600 text-white'
                : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
            }`}
          >
            {t.modelEditor.authDirect}
          </button>
          <button
            type="button"
            onClick={() => onPatch({ authMode: 'env' })}
            className={`px-2.5 py-1 rounded-md text-[12px] font-semibold transition cursor-pointer ${
              state.authMode === 'env'
                ? 'bg-indigo-600 text-white'
                : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
            }`}
          >
            {t.modelEditor.authEnv}
          </button>
        </div>

        {state.authMode === 'direct' ? (
          <input
            type="password"
            autoComplete="new-password"
            value={state.apiKey}
            onChange={(e) => onPatch({ apiKey: e.target.value })}
            placeholder={
              isEditing && state.hadExistingApiKey
                ? t.modelEditor.apiKeyKeepPlaceholder
                : t.modelEditor.apiKeyPlaceholder
            }
            className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-indigo-600"
          />
        ) : (
          <input
            type="text"
            value={state.apiKeyEnv}
            onChange={(e) => onPatch({ apiKeyEnv: e.target.value })}
            placeholder={t.modelEditor.apiKeyEnvPlaceholder}
            className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-indigo-600"
          />
        )}
      </div>
    </div>
  );
};

const DiscoverProbeSection: React.FC<{
  state: ModelEditorState;
  filteredDiscovered: DiscoveredModel[];
  onPatch: (patch: Partial<ModelEditorState>) => void;
  onFetchModels: () => void;
  onSelectDiscovered: (m: DiscoveredModel) => void;
  onProbeProtocols: () => void;
}> = ({
  state,
  filteredDiscovered,
  onPatch,
  onFetchModels,
  onSelectDiscovered,
  onProbeProtocols,
}) => {
  const { t } = useI18n();
  const probeByProtocol = new Map<string, ProtocolProbeResult>();
  for (const r of state.probeResults) {
    probeByProtocol.set(r.protocol, r);
  }

  return (
    <div className="pt-4 border-t border-[var(--pb-border)] space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2 text-[12.5px] font-bold text-indigo-700 dark:text-indigo-300">
          <Activity className="w-3.5 h-3.5" />
          <span>{t.modelEditor.secDiscover}</span>
        </div>
        <button
          type="button"
          disabled={state.discovering || !state.baseUrl.trim()}
          onClick={onFetchModels}
          className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-indigo-300 dark:border-indigo-700 bg-indigo-50 dark:bg-indigo-950/50 hover:bg-indigo-100 disabled:opacity-40 text-indigo-700 dark:text-indigo-300 text-[12px] font-semibold cursor-pointer"
        >
          <RefreshCw className={`w-3.5 h-3.5 ${state.discovering ? 'animate-spin' : ''}`} />
          {state.discovering ? t.modelEditor.fetchingModels : t.modelEditor.btnFetchModels}
        </button>
      </div>

      {state.discoverError && (
        <div className="rounded-lg border border-amber-300 dark:border-amber-800 bg-amber-50 dark:bg-amber-950/40 px-3 py-2 text-[12px] text-amber-900 dark:text-amber-200">
          {state.discoverError}
        </div>
      )}

      {state.discoveredModels.length > 0 && (
        <div className="rounded-lg border border-indigo-200 dark:border-indigo-800 bg-indigo-50/35 dark:bg-indigo-950/20 p-3 space-y-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-[11.5px] font-semibold text-indigo-800 dark:text-indigo-300 font-mono">
              {t.modelEditor.discoveredCount}: {state.discoveredModels.length}
              {state.discoverLatencyMs != null ? ` (${state.discoverLatencyMs}ms)` : ''}
            </span>
            <div className="relative w-56">
              <Search className="w-3.5 h-3.5 text-[var(--pb-text-muted)] absolute left-2 top-1/2 -translate-y-1/2" />
              <input
                type="text"
                value={state.discoverFilter}
                onChange={(e) => onPatch({ discoverFilter: e.target.value })}
                placeholder={t.modelEditor.filterDiscoveredPlaceholder}
                className="w-full pl-7 pr-2 py-1 rounded border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[11.5px] font-mono focus:outline-none focus:border-indigo-600"
              />
            </div>
          </div>
          <div className="max-h-36 overflow-y-auto flex flex-wrap gap-1.5">
            {filteredDiscovered.slice(0, 60).map((m) => {
              const active = state.upstreamModel === m.id;
              return (
                <button
                  key={m.id}
                  type="button"
                  onClick={() => onSelectDiscovered(m)}
                  className={`px-2 py-1 rounded-md border font-mono text-[11.5px] transition cursor-pointer ${
                    active
                      ? 'bg-indigo-600 border-indigo-600 text-white font-semibold'
                      : 'bg-[var(--pb-surface)] border-[var(--pb-border)] text-[var(--pb-text-secondary)] hover:border-indigo-400'
                  }`}
                >
                  {m.id}
                </button>
              );
            })}
          </div>
        </div>
      )}

      <div className="flex flex-wrap items-end gap-2.5">
        <div className="flex-1 min-w-[220px]">
          <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
            {t.modelEditor.upstreamModelLabel} *
          </label>
          <input
            type="text"
            value={state.upstreamModel}
            onChange={(e) => onPatch({ upstreamModel: e.target.value })}
            placeholder={t.modelEditor.upstreamModelPlaceholder}
            className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-indigo-600"
          />
        </div>
        <button
          type="button"
          disabled={state.probing || !state.baseUrl.trim() || !state.upstreamModel.trim()}
          onClick={onProbeProtocols}
          className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-lg bg-blue-600 hover:bg-blue-700 disabled:opacity-40 text-white text-[12.5px] font-semibold transition cursor-pointer shrink-0"
        >
          <Activity className={`w-3.5 h-3.5 ${state.probing ? 'animate-pulse' : ''}`} />
          {state.probing ? t.modelEditor.probing : t.modelEditor.btnProbe}
        </button>
      </div>

      {state.probeError && (
        <div className="rounded-lg border border-amber-300 dark:border-amber-800 bg-amber-50 dark:bg-amber-950/40 px-3 py-2 text-[12px] text-amber-900 dark:text-amber-200">
          {state.probeError}
        </div>
      )}

      <div className="space-y-1.5">
        <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)]">
          {t.modelEditor.protocolLabel}
        </label>
        <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
          {PROTOCOL_OPTIONS.map((opt) => {
            const res = probeByProtocol.get(opt.id);
            const isSelected = state.protocol === opt.id;
            const isRec = state.recommendedProtocol === opt.id;

            return (
              <button
                key={opt.id}
                type="button"
                onClick={() => onPatch({ protocol: opt.id })}
                className={`p-2.5 rounded-lg border text-left transition cursor-pointer space-y-1 ${
                  isSelected
                    ? 'bg-[#EEF2FF] dark:bg-indigo-500/18 border-indigo-600 dark:border-indigo-400'
                    : 'bg-[var(--pb-surface-2)] border-[var(--pb-border)] hover:border-indigo-400'
                }`}
              >
                <div className="flex items-center justify-between gap-1.5">
                  <span className="text-[12px] font-bold text-[var(--pb-text)]">{opt.label}</span>
                  {isRec && (
                    <span className="text-[10px] font-semibold px-1.5 py-0.5 rounded bg-emerald-600 text-white">
                      {t.modelEditor.recommendedBadge}
                    </span>
                  )}
                </div>
                <div className="font-mono text-[10.5px] text-[var(--pb-text-muted)]">{opt.id}</div>
                {res && (
                  <div className="pt-1 border-t border-[var(--pb-border)] flex items-center gap-1 font-mono text-[11px]">
                    {res.supported ? (
                      <>
                        <CheckCircle2 className="w-3.5 h-3.5 text-emerald-600 shrink-0" />
                        <span className="text-emerald-700 dark:text-emerald-400 font-semibold">
                          TTFT {res.ttft_ms ?? res.latency_ms ?? 0}ms
                        </span>
                      </>
                    ) : (
                      <>
                        <XCircle className="w-3.5 h-3.5 text-slate-400 shrink-0" />
                        <span className="text-[var(--pb-text-muted)] truncate">
                          {res.error || t.modelEditor.unsupportedLabel}
                        </span>
                      </>
                    )}
                  </div>
                )}
              </button>
            );
          })}
        </div>
      </div>
    </div>
  );
};

const IdentityConcurrencySection: React.FC<{
  state: ModelEditorState;
  isEditing: boolean;
  onPatch: (patch: Partial<ModelEditorState>) => void;
}> = ({ state, isEditing, onPatch }) => {
  const { t } = useI18n();
  return (
    <div className="pt-4 border-t border-[var(--pb-border)] space-y-3">
      <div className="text-[12.5px] font-bold text-indigo-700 dark:text-indigo-300">
        {t.modelEditor.secIdentity}
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
            {t.modelEditor.modelIdLabel}
          </label>
          <input
            type="text"
            readOnly={isEditing}
            value={state.modelId}
            onChange={(e) => onPatch({ modelId: e.target.value })}
            placeholder={t.modelEditor.modelIdPlaceholder}
            className={`w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] font-mono text-[12.5px] focus:outline-none focus:border-indigo-600 ${
              isEditing
                ? 'bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)] cursor-not-allowed'
                : 'bg-[var(--pb-surface-2)] text-[var(--pb-text)]'
            }`}
          />
        </div>
        <div>
          <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
            {t.modelEditor.displayNameLabel} *
          </label>
          <input
            type="text"
            value={state.displayName}
            onChange={(e) => onPatch({ displayName: e.target.value })}
            placeholder={t.modelEditor.displayNamePlaceholder}
            className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[13px] text-[var(--pb-text)] focus:outline-none focus:border-indigo-600"
          />
        </div>
      </div>

      <div>
        <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
          {t.modelEditor.tagsLabel}
        </label>
        <input
          type="text"
          value={state.tagsText}
          onChange={(e) => onPatch({ tagsText: e.target.value })}
          placeholder={t.modelEditor.tagsPlaceholder}
          className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-indigo-600"
        />
      </div>

      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
            {t.modelEditor.maxConcurrencyLabel}
          </label>
          <NumericInput
            min={0}
            value={state.maxConcurrency}
            zeroMeansUnlimited
            unlimitedLabel={t.builder.unlimitedBadge}
            onChange={(v) => onPatch({ maxConcurrency: v })}
            className="py-2 rounded-lg"
          />
          <p className="text-[11px] text-[var(--pb-text-muted)] mt-1">
            {t.modelEditor.maxConcurrencyHint}
          </p>
        </div>

        <div>
          <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
            {t.modelEditor.maxOutputTokensLabel}
          </label>
          <NumericInput
            min={0}
            value={state.maxOutputTokens}
            zeroMeansUnlimited
            unlimitedLabel={t.catalog.modelFields.maxOutputUnlimited}
            onChange={(v) => onPatch({ maxOutputTokens: v })}
            className="py-2 rounded-lg"
          />
          <p className="text-[11px] text-[var(--pb-text-muted)] mt-1">
            {t.modelEditor.maxOutputTokensHint}
          </p>
        </div>
      </div>

      {/* Model Gateway Stripped Cloud/Server Tools */}
      <div className="space-y-2 pt-1">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <label className="inline-flex items-center gap-1.5 text-[12px] font-semibold text-[var(--pb-text-secondary)]">
            <Lock className="w-3.5 h-3.5 text-indigo-600 dark:text-indigo-400" />
            <span>{t.modelEditor.stripToolsLabel}</span>
          </label>
          <div className="flex items-center gap-2 text-[11px]">
            <button
              type="button"
              onClick={() => {
                const cur = parseStripPatterns(state.stripServerToolsText);
                const merged = Array.from(new Set([...cur, ...DEFAULT_STRIP_TOOL_PRESETS]));
                onPatch({ stripServerToolsText: merged.join(', ') });
              }}
              className="text-indigo-600 dark:text-indigo-400 hover:underline font-semibold cursor-pointer"
            >
              {t.modelEditor.stripToolsSelectAll}
            </button>
            {state.stripServerToolsText.trim() && (
              <button
                type="button"
                onClick={() => onPatch({ stripServerToolsText: '' })}
                className="text-[var(--pb-text-muted)] hover:text-rose-600 hover:underline cursor-pointer"
              >
                {t.modelEditor.stripToolsClear}
              </button>
            )}
          </div>
        </div>

        <div className="flex flex-wrap gap-1.5">
          {DEFAULT_STRIP_TOOL_PRESETS.map((preset) => {
            const current = parseStripPatterns(state.stripServerToolsText);
            const active = current.includes(preset);
            return (
              <button
                key={preset}
                type="button"
                onClick={() => {
                  const next = active
                    ? current.filter((p) => p !== preset)
                    : [...current, preset];
                  onPatch({ stripServerToolsText: next.join(', ') });
                }}
                className={`px-2 py-0.5 rounded-md border font-mono text-[11px] transition cursor-pointer ${
                  active
                    ? 'bg-indigo-600 border-indigo-600 text-white font-semibold'
                    : 'bg-[var(--pb-surface-2)] border-[var(--pb-border)] text-[var(--pb-text-secondary)] hover:border-indigo-400'
                }`}
              >
                {preset}
              </button>
            );
          })}
        </div>

        <input
          type="text"
          value={state.stripServerToolsText}
          onChange={(e) => onPatch({ stripServerToolsText: e.target.value })}
          placeholder={t.modelEditor.stripToolsPlaceholder}
          className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px] text-[var(--pb-text)] focus:outline-none focus:border-indigo-600"
        />
        <p className="text-[11px] text-[var(--pb-text-muted)] leading-relaxed">
          {t.modelEditor.stripToolsHint}
        </p>
      </div>
    </div>
  );
};

const NativePricingSection: React.FC<{
  state: ModelEditorState;
  onPatch: (patch: Partial<ModelEditorState>) => void;
}> = ({ state, onPatch }) => {
  const { t } = useI18n();
  return (
    <div className="pt-4 border-t border-[var(--pb-border)] space-y-3">
      <button
        type="button"
        onClick={() => onPatch({ pricingOpen: !state.pricingOpen })}
        className="flex items-center gap-1.5 text-[12.5px] font-bold text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)] cursor-pointer"
      >
        {state.pricingOpen ? (
          <ChevronDown className="w-4 h-4" />
        ) : (
          <ChevronRight className="w-4 h-4" />
        )}
        <span>{t.modelEditor.secPricing}</span>
      </button>

      {state.pricingOpen && (
        <div className="grid grid-cols-2 sm:grid-cols-3 gap-3">
          <div>
            <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
              {t.modelEditor.currencyLabel}
            </label>
            <select
              value={state.currency}
              onChange={(e) => onPatch({ currency: e.target.value })}
              className="w-full px-2.5 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[13px]"
            >
              <option value="USD">USD ($)</option>
              <option value="CNY">CNY (¥)</option>
              <option value="EUR">EUR (€)</option>
            </select>
          </div>
          <div>
            <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
              {t.modelEditor.perTokensLabel}
            </label>
            <NumericInput
              min={1000}
              value={state.perTokens}
              onChange={(v) => onPatch({ perTokens: v })}
            />
          </div>
          <div>
            <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
              {t.modelEditor.inputPriceLabel} ({state.currency})
            </label>
            <NumericInput
              min={0}
              allowFloat
              value={state.priceInput}
              onChange={(v) => onPatch({ priceInput: v })}
            />
          </div>
          <div>
            <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
              {t.modelEditor.outputPriceLabel} ({state.currency})
            </label>
            <NumericInput
              min={0}
              allowFloat
              value={state.priceOutput}
              onChange={(v) => onPatch({ priceOutput: v })}
            />
          </div>
          <div>
            <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
              {t.modelEditor.cacheReadLabel} ({state.currency})
            </label>
            <NumericInput
              min={0}
              allowFloat
              value={state.priceCacheRead}
              onChange={(v) => onPatch({ priceCacheRead: v })}
            />
          </div>
          <div>
            <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
              {t.modelEditor.cacheWriteLabel} ({state.currency})
            </label>
            <NumericInput
              min={0}
              allowFloat
              value={state.priceCacheWrite}
              onChange={(v) => onPatch({ priceCacheWrite: v })}
            />
          </div>
        </div>
      )}
    </div>
  );
};
