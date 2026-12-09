import React, { useEffect, useMemo, useState } from 'react';
import {
  Activity,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Cpu,
  KeyRound,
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

export const ModelEditorModal: React.FC<ModelEditorModalProps> = ({
  open,
  editingModel,
  onClose,
  onSave,
  onDelete,
}) => {
  const { t } = useI18n();

  // Section 1: Endpoint & Auth
  const [baseUrl, setBaseUrl] = useState('');
  const [authMode, setAuthMode] = useState<'direct' | 'env'>('direct');
  const [apiKey, setApiKey] = useState('');
  const [apiKeyEnv, setApiKeyEnv] = useState('');
  const [hadExistingApiKey, setHadExistingApiKey] = useState(false);

  // Section 2: Discover & Probe
  const [upstreamModel, setUpstreamModel] = useState('');
  const [protocol, setProtocol] = useState<ModelProtocol>('openai_chat');
  const [discovering, setDiscovering] = useState(false);
  const [discoverError, setDiscoverError] = useState<string | null>(null);
  const [discoveredModels, setDiscoveredModels] = useState<DiscoveredModel[]>([]);
  const [discoverLatencyMs, setDiscoverLatencyMs] = useState<number | null>(null);
  const [discoverFilter, setDiscoverFilter] = useState('');

  const [probing, setProbing] = useState(false);
  const [probeError, setProbeError] = useState<string | null>(null);
  const [probeResults, setProbeResults] = useState<ProtocolProbeResult[]>([]);
  const [recommendedProtocol, setRecommendedProtocol] = useState<string | null>(null);
  const [supportedProtocols, setSupportedProtocols] = useState<string[]>([]);
  const [hasReasoning, setHasReasoning] = useState<boolean>(false);

  // Section 3: Identity & Concurrency
  const [modelId, setModelId] = useState('');
  const [displayName, setDisplayName] = useState('');
  const [tagsText, setTagsText] = useState('');
  const [maxConcurrency, setMaxConcurrency] = useState<number>(0);
  const [maxOutputTokens, setMaxOutputTokens] = useState<number>(0);

  // Section 4: Native Pricing
  const [pricingOpen, setPricingOpen] = useState(false);
  const [currency, setCurrency] = useState('USD');
  const [perTokens, setPerTokens] = useState<number>(1_000_000);
  const [priceInput, setPriceInput] = useState<number>(0);
  const [priceOutput, setPriceOutput] = useState<number>(0);
  const [priceCacheRead, setPriceCacheRead] = useState<number>(0);
  const [priceCacheWrite, setPriceCacheWrite] = useState<number>(0);

  // Submission state
  const [saving, setSaving] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [formError, setFormError] = useState<string | null>(null);

  useEffect(() => {
    if (!open) return;
    setFormError(null);
    setDiscoverError(null);
    setProbeError(null);
    setDiscoveredModels([]);
    setDiscoverLatencyMs(null);
    setDiscoverFilter('');
    setProbeResults([]);
    setRecommendedProtocol(null);

    if (editingModel) {
      const spec = asRecord(editingModel.spec);
      const caps = asRecord(spec.capabilities);
      const existingEnv = asString(spec.api_key_env);
      const existingKey = asString(spec.api_key);
      const pricing = getModelPricing(editingModel);

      setBaseUrl(asString(spec.base_url));
      if (existingEnv && !existingKey) {
        setAuthMode('env');
        setApiKeyEnv(existingEnv);
        setApiKey('');
        setHadExistingApiKey(false);
      } else {
        setAuthMode('direct');
        setApiKey('');
        setApiKeyEnv(existingEnv);
        setHadExistingApiKey(Boolean(existingKey) || !existingEnv);
      }

      setUpstreamModel(asString(spec.upstream_model));
      setProtocol(
        normalizeProtocol(asString(spec.protocol) || asString(spec.upstream_protocol))
      );
      setSupportedProtocols(asStringArray(caps.supported_protocols));
      setHasReasoning(Boolean(caps.reasoning));

      setModelId(editingModel.id);
      setDisplayName(editingModel.name);
      setTagsText((editingModel.tags ?? []).join(', '));
      setMaxConcurrency(asNumber(spec.max_concurrency, 0));
      setMaxOutputTokens(asNumber(spec.max_output_tokens, 0));

      if (pricing) {
        setPricingOpen(true);
        setCurrency(pricing.currency || 'USD');
        setPerTokens(pricing.per_tokens || 1_000_000);
        setPriceInput(pricing.input || 0);
        setPriceOutput(pricing.output || 0);
        setPriceCacheRead(pricing.cache_read || 0);
        setPriceCacheWrite(pricing.cache_write || 0);
      } else {
        setPricingOpen(false);
        setCurrency('USD');
        setPerTokens(1_000_000);
        setPriceInput(0);
        setPriceOutput(0);
        setPriceCacheRead(0);
        setPriceCacheWrite(0);
      }
    } else {
      setBaseUrl('');
      setAuthMode('direct');
      setApiKey('');
      setApiKeyEnv('');
      setHadExistingApiKey(false);
      setUpstreamModel('');
      setProtocol('openai_chat');
      setSupportedProtocols([]);
      setHasReasoning(false);
      setModelId('');
      setDisplayName('');
      setTagsText('');
      setMaxConcurrency(0);
      setMaxOutputTokens(0);
      setPricingOpen(false);
      setCurrency('USD');
      setPerTokens(1_000_000);
      setPriceInput(0);
      setPriceOutput(0);
      setPriceCacheRead(0);
      setPriceCacheWrite(0);
    }
  }, [open, editingModel]);

  const filteredDiscovered = useMemo(() => {
    const q = discoverFilter.trim().toLowerCase();
    if (!q) return discoveredModels;
    return discoveredModels.filter(
      (m) =>
        m.id.toLowerCase().includes(q) ||
        (m.display_name ?? '').toLowerCase().includes(q) ||
        (m.owned_by ?? '').toLowerCase().includes(q)
    );
  }, [discoveredModels, discoverFilter]);

  if (!open) return null;

  const authPayload = () => {
    if (authMode === 'env') {
      return { api_key_env: apiKeyEnv.trim() || undefined };
    }
    return { api_key: apiKey.trim() || undefined };
  };

  const handleFetchModels = async () => {
    if (!baseUrl.trim()) {
      setDiscoverError(t.modelEditor.baseUrlRequired);
      return;
    }
    setDiscovering(true);
    setDiscoverError(null);
    try {
      const resp = await discoverModels({
        base_url: baseUrl.trim(),
        ...authPayload(),
      });
      setDiscoverLatencyMs(resp.latency_ms ?? null);
      if (!resp.ok) {
        setDiscoverError(resp.error || t.common.loadError);
        setDiscoveredModels([]);
      } else {
        setDiscoveredModels(resp.models ?? []);
      }
    } catch (err) {
      setDiscoverError(err instanceof Error ? err.message : t.common.loadError);
    } finally {
      setDiscovering(false);
    }
  };

  const handleSelectDiscovered = (m: DiscoveredModel) => {
    setUpstreamModel(m.id);
    if (!editingModel && !modelId.trim()) {
      setModelId(slugifyModelId(m.id));
    }
    if (!displayName.trim()) {
      setDisplayName(m.display_name || prettifyModelName(m.id));
    }
  };

  const handleProbeProtocols = async () => {
    if (!baseUrl.trim()) {
      setProbeError(t.modelEditor.baseUrlRequired);
      return;
    }
    if (!upstreamModel.trim()) {
      setProbeError(t.modelEditor.upstreamRequired);
      return;
    }
    setProbing(true);
    setProbeError(null);
    try {
      const resp = await probeModelProtocol({
        base_url: baseUrl.trim(),
        upstream_model: upstreamModel.trim(),
        protocol: 'auto',
        ...(editingModel ? { model_id: editingModel.id } : {}),
        ...authPayload(),
      });
      setProbeResults(resp.results ?? []);
      if (resp.recommended_protocol) {
        const rec = normalizeProtocol(resp.recommended_protocol);
        setRecommendedProtocol(rec);
        setProtocol(rec);
      }
      if (Array.isArray(resp.supported_protocols)) {
        setSupportedProtocols(resp.supported_protocols);
      }
      if ((resp.results ?? []).some((r) => r.supported && r.has_reasoning)) {
        setHasReasoning(true);
      }
      if (!resp.ok && resp.error) {
        setProbeError(resp.error);
      }
    } catch (err) {
      setProbeError(err instanceof Error ? err.message : t.common.loadError);
    } finally {
      setProbing(false);
    }
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!baseUrl.trim()) {
      setFormError(t.modelEditor.baseUrlRequired);
      return;
    }
    if (!upstreamModel.trim()) {
      setFormError(t.modelEditor.upstreamRequired);
      return;
    }
    const finalName = displayName.trim() || prettifyModelName(upstreamModel.trim());
    if (!finalName) {
      setFormError(t.modelEditor.nameRequired);
      return;
    }

    const tags = tagsText
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean);

    const hasPricing =
      priceInput > 0 || priceOutput > 0 || priceCacheRead > 0 || priceCacheWrite > 0;

    const keepExisting =
      Boolean(editingModel) &&
      authMode === 'direct' &&
      !apiKey.trim() &&
      hadExistingApiKey;

    const finalSupported =
      supportedProtocols.length > 0
        ? Array.from(new Set([...supportedProtocols, protocol]))
        : [protocol];

    const payload: ModelAssetPayload = {
      ...(editingModel ? {} : { id: modelId.trim() || slugifyModelId(upstreamModel.trim()) }),
      name: finalName,
      tags,
      ...(keepExisting ? { keep_existing_api_key: true } : {}),
      spec: {
        base_url: baseUrl.trim(),
        protocol,
        upstream_protocol: protocol,
        upstream_model: upstreamModel.trim(),
        ...(authMode === 'env'
          ? { api_key_env: apiKeyEnv.trim() || undefined }
          : apiKey.trim()
            ? { api_key: apiKey.trim() }
            : {}),
        max_concurrency: Math.max(0, Math.trunc(maxConcurrency)),
        max_output_tokens: Math.max(0, Math.trunc(maxOutputTokens)),
        ...(hasPricing
          ? {
              pricing: {
                currency: currency.trim().toUpperCase() || 'USD',
                per_tokens: perTokens > 0 ? perTokens : 1_000_000,
                input: priceInput,
                output: priceOutput,
                ...(priceCacheRead > 0 ? { cache_read: priceCacheRead } : {}),
                ...(priceCacheWrite > 0 ? { cache_write: priceCacheWrite } : {}),
              },
            }
          : {}),
        capabilities: {
          supported_protocols: finalSupported,
          reasoning: hasReasoning,
          tool_calling: true,
        },
      },
    };

    setSaving(true);
    setFormError(null);
    try {
      await onSave(payload, editingModel?.id);
      onClose();
    } catch (err) {
      setFormError(err instanceof Error ? err.message : t.common.loadError);
    } finally {
      setSaving(false);
    }
  };

  const handleDelete = async () => {
    if (!editingModel || !onDelete) return;
    setDeleting(true);
    setFormError(null);
    try {
      await onDelete(editingModel.id);
      onClose();
    } catch (err) {
      setFormError(err instanceof Error ? err.message : t.common.loadError);
    } finally {
      setDeleting(false);
    }
  };

  const probeByProtocol = new Map<string, ProtocolProbeResult>();
  for (const r of probeResults) {
    probeByProtocol.set(r.protocol, r);
  }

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
          {formError && (
            <div className="rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 px-3 py-2 text-[12.5px] text-rose-700 dark:text-rose-300">
              {formError}
            </div>
          )}

          {/* Section 1: Endpoint & Authentication */}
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
                value={baseUrl}
                onChange={(e) => setBaseUrl(e.target.value)}
                placeholder={t.modelEditor.baseUrlPlaceholder}
                className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-indigo-600"
              />
            </div>

            <div className="space-y-2">
              <div className="inline-flex items-center rounded-lg p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)]">
                <button
                  type="button"
                  onClick={() => setAuthMode('direct')}
                  className={`px-2.5 py-1 rounded-md text-[12px] font-semibold transition cursor-pointer ${
                    authMode === 'direct'
                      ? 'bg-indigo-600 text-white'
                      : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                  }`}
                >
                  {t.modelEditor.authDirect}
                </button>
                <button
                  type="button"
                  onClick={() => setAuthMode('env')}
                  className={`px-2.5 py-1 rounded-md text-[12px] font-semibold transition cursor-pointer ${
                    authMode === 'env'
                      ? 'bg-indigo-600 text-white'
                      : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                  }`}
                >
                  {t.modelEditor.authEnv}
                </button>
              </div>

              {authMode === 'direct' ? (
                <input
                  type="password"
                  autoComplete="new-password"
                  value={apiKey}
                  onChange={(e) => setApiKey(e.target.value)}
                  placeholder={
                    editingModel && hadExistingApiKey
                      ? t.modelEditor.apiKeyKeepPlaceholder
                      : t.modelEditor.apiKeyPlaceholder
                  }
                  className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-indigo-600"
                />
              ) : (
                <input
                  type="text"
                  value={apiKeyEnv}
                  onChange={(e) => setApiKeyEnv(e.target.value)}
                  placeholder={t.modelEditor.apiKeyEnvPlaceholder}
                  className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-indigo-600"
                />
              )}
            </div>
          </div>

          {/* Section 2: Discover Models & Auto-Detect Protocol */}
          <div className="pt-4 border-t border-[var(--pb-border)] space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-2 text-[12.5px] font-bold text-indigo-700 dark:text-indigo-300">
                <Activity className="w-3.5 h-3.5" />
                <span>{t.modelEditor.secDiscover}</span>
              </div>
              <button
                type="button"
                disabled={discovering || !baseUrl.trim()}
                onClick={() => void handleFetchModels()}
                className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-indigo-300 dark:border-indigo-700 bg-indigo-50 dark:bg-indigo-950/50 hover:bg-indigo-100 disabled:opacity-40 text-indigo-700 dark:text-indigo-300 text-[12px] font-semibold cursor-pointer"
              >
                <RefreshCw className={`w-3.5 h-3.5 ${discovering ? 'animate-spin' : ''}`} />
                {discovering ? t.modelEditor.fetchingModels : t.modelEditor.btnFetchModels}
              </button>
            </div>

            {discoverError && (
              <div className="rounded-lg border border-amber-300 dark:border-amber-800 bg-amber-50 dark:bg-amber-950/40 px-3 py-2 text-[12px] text-amber-900 dark:text-amber-200">
                {discoverError}
              </div>
            )}

            {/* Discovered Models Quick-Pick List */}
            {discoveredModels.length > 0 && (
              <div className="rounded-lg border border-indigo-200 dark:border-indigo-800 bg-indigo-50/35 dark:bg-indigo-950/20 p-3 space-y-2">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-[11.5px] font-semibold text-indigo-800 dark:text-indigo-300 font-mono">
                    {t.modelEditor.discoveredCount}: {discoveredModels.length}
                    {discoverLatencyMs != null ? ` (${discoverLatencyMs}ms)` : ''}
                  </span>
                  <div className="relative w-56">
                    <Search className="w-3.5 h-3.5 text-[var(--pb-text-muted)] absolute left-2 top-1/2 -translate-y-1/2" />
                    <input
                      type="text"
                      value={discoverFilter}
                      onChange={(e) => setDiscoverFilter(e.target.value)}
                      placeholder={t.modelEditor.filterDiscoveredPlaceholder}
                      className="w-full pl-7 pr-2 py-1 rounded border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[11.5px] font-mono focus:outline-none focus:border-indigo-600"
                    />
                  </div>
                </div>
                <div className="max-h-36 overflow-y-auto flex flex-wrap gap-1.5">
                  {filteredDiscovered.slice(0, 60).map((m) => {
                    const active = upstreamModel === m.id;
                    return (
                      <button
                        key={m.id}
                        type="button"
                        onClick={() => handleSelectDiscovered(m)}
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

            {/* Upstream Model + Detect Protocol & Test Button */}
            <div className="flex flex-wrap items-end gap-2.5">
              <div className="flex-1 min-w-[220px]">
                <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                  {t.modelEditor.upstreamModelLabel} *
                </label>
                <input
                  type="text"
                  value={upstreamModel}
                  onChange={(e) => setUpstreamModel(e.target.value)}
                  placeholder={t.modelEditor.upstreamModelPlaceholder}
                  className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-indigo-600"
                />
              </div>
              <button
                type="button"
                disabled={probing || !baseUrl.trim() || !upstreamModel.trim()}
                onClick={() => void handleProbeProtocols()}
                className="inline-flex items-center gap-1.5 px-3.5 py-2 rounded-lg bg-blue-600 hover:bg-blue-700 disabled:opacity-40 text-white text-[12.5px] font-semibold transition cursor-pointer shrink-0"
              >
                <Activity className={`w-3.5 h-3.5 ${probing ? 'animate-pulse' : ''}`} />
                {probing ? t.modelEditor.probing : t.modelEditor.btnProbe}
              </button>
            </div>

            {probeError && (
              <div className="rounded-lg border border-amber-300 dark:border-amber-800 bg-amber-50 dark:bg-amber-950/40 px-3 py-2 text-[12px] text-amber-900 dark:text-amber-200">
                {probeError}
              </div>
            )}

            {/* 3 Protocol Cards with Live Probe Results */}
            <div className="space-y-1.5">
              <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)]">
                {t.modelEditor.protocolLabel}
              </label>
              <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                {PROTOCOL_OPTIONS.map((opt) => {
                  const res = probeByProtocol.get(opt.id);
                  const isSelected = protocol === opt.id;
                  const isRec = recommendedProtocol === opt.id;

                  return (
                    <button
                      key={opt.id}
                      type="button"
                      onClick={() => setProtocol(opt.id)}
                      className={`p-2.5 rounded-lg border text-left transition cursor-pointer space-y-1 ${
                        isSelected
                          ? 'bg-[#EEF2FF] dark:bg-indigo-500/18 border-indigo-600 dark:border-indigo-400'
                          : 'bg-[var(--pb-surface-2)] border-[var(--pb-border)] hover:border-indigo-400'
                      }`}
                    >
                      <div className="flex items-center justify-between gap-1.5">
                        <span className="text-[12px] font-bold text-[var(--pb-text)]">
                          {opt.label}
                        </span>
                        {isRec && (
                          <span className="text-[10px] font-semibold px-1.5 py-0.5 rounded bg-emerald-600 text-white">
                            {t.modelEditor.recommendedBadge}
                          </span>
                        )}
                      </div>
                      <div className="font-mono text-[10.5px] text-[var(--pb-text-muted)]">
                        {opt.id}
                      </div>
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

          {/* Section 3: Identity & Gateway Concurrency Limit */}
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
                  readOnly={Boolean(editingModel)}
                  value={modelId}
                  onChange={(e) => setModelId(e.target.value)}
                  placeholder={t.modelEditor.modelIdPlaceholder}
                  className={`w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] font-mono text-[12.5px] focus:outline-none focus:border-indigo-600 ${
                    editingModel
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
                  value={displayName}
                  onChange={(e) => setDisplayName(e.target.value)}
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
                value={tagsText}
                onChange={(e) => setTagsText(e.target.value)}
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
                  max={512}
                  value={maxConcurrency}
                  zeroMeansUnlimited
                  unlimitedLabel={t.builder.unlimitedBadge}
                  onChange={setMaxConcurrency}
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
                  value={maxOutputTokens}
                  zeroMeansUnlimited
                  unlimitedLabel={t.catalog.modelFields.maxOutputUnlimited}
                  onChange={setMaxOutputTokens}
                  className="py-2 rounded-lg"
                />
                <p className="text-[11px] text-[var(--pb-text-muted)] mt-1">
                  {t.modelEditor.maxOutputTokensHint}
                </p>
              </div>
            </div>
          </div>

          {/* Section 4: Native Currency Pricing (Collapsible) */}
          <div className="pt-4 border-t border-[var(--pb-border)] space-y-3">
            <button
              type="button"
              onClick={() => setPricingOpen((v) => !v)}
              className="flex items-center gap-1.5 text-[12.5px] font-bold text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)] cursor-pointer"
            >
              {pricingOpen ? (
                <ChevronDown className="w-4 h-4" />
              ) : (
                <ChevronRight className="w-4 h-4" />
              )}
              <span>{t.modelEditor.secPricing}</span>
            </button>

            {pricingOpen && (
              <div className="grid grid-cols-2 sm:grid-cols-3 gap-3">
                <div>
                  <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
                    {t.modelEditor.currencyLabel}
                  </label>
                  <select
                    value={currency}
                    onChange={(e) => setCurrency(e.target.value)}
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
                    value={perTokens}
                    onChange={setPerTokens}
                  />
                </div>
                <div>
                  <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
                    {t.modelEditor.inputPriceLabel} ({currency})
                  </label>
                  <NumericInput
                    min={0}
                    allowFloat
                    value={priceInput}
                    onChange={setPriceInput}
                  />
                </div>
                <div>
                  <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
                    {t.modelEditor.outputPriceLabel} ({currency})
                  </label>
                  <NumericInput
                    min={0}
                    allowFloat
                    value={priceOutput}
                    onChange={setPriceOutput}
                  />
                </div>
                <div>
                  <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
                    {t.modelEditor.cacheReadLabel} ({currency})
                  </label>
                  <NumericInput
                    min={0}
                    allowFloat
                    value={priceCacheRead}
                    onChange={setPriceCacheRead}
                  />
                </div>
                <div>
                  <label className="block text-[11.5px] text-[var(--pb-text-muted)] mb-1">
                    {t.modelEditor.cacheWriteLabel} ({currency})
                  </label>
                  <NumericInput
                    min={0}
                    allowFloat
                    value={priceCacheWrite}
                    onChange={setPriceCacheWrite}
                  />
                </div>
              </div>
            )}
          </div>
        </div>

        {/* Footer */}
        <div className="px-5 py-3 border-t border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex items-center justify-between gap-3">
          <div>
            {editingModel && onDelete && (
              <button
                type="button"
                disabled={deleting || saving}
                onClick={() => void handleDelete()}
                className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-rose-200 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/40 hover:bg-rose-100 disabled:opacity-50 text-rose-700 dark:text-rose-300 text-[12.5px] font-semibold cursor-pointer"
              >
                <Trash2 className="w-3.5 h-3.5" />
                {deleting ? t.modelEditor.deleting : t.modelEditor.btnDeleteModel}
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
              disabled={saving || deleting}
              className="px-4 py-1.5 rounded-lg bg-blue-600 hover:bg-blue-700 disabled:opacity-50 text-white text-[12.5px] font-semibold cursor-pointer"
            >
              {saving ? t.modelEditor.btnSaving : t.modelEditor.btnSave}
            </button>
          </div>
        </div>
      </form>
    </div>
  );
};
