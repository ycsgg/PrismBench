import React, { useEffect, useState } from 'react';
import { Code2, FileText, Plus, Trash2, X } from 'lucide-react';
import type {
  AssetEnvelope,
  DeclarativeAssetCreatePayload,
  DeclarativeAssetKind,
  DeclarativeAssetUpdatePayload,
} from '../types/prism';
import { DOCK_META } from '../data/dockMeta';
import { asBool, asRecord, asString, asStringArray } from '../utils/apiClient';
import { useI18n } from '../i18n';

interface AssetEditorModalProps {
  open: boolean;
  kind: DeclarativeAssetKind;
  editingAsset?: AssetEnvelope | null;
  onClose: () => void;
  onSave: (
    kind: DeclarativeAssetKind,
    payload: DeclarativeAssetCreatePayload | DeclarativeAssetUpdatePayload,
    editingId?: string
  ) => Promise<void>;
  onDelete?: (kind: DeclarativeAssetKind, id: string) => Promise<void>;
}

interface InlineFileEntry {
  filename: string;
  content: string;
}

const DEFAULT_SPEC_TEMPLATES: Record<DeclarativeAssetKind, Record<string, unknown>> = {
  prompt: {
    strategy: 'append',
    text: '',
    skip_auxiliary: true,
  },
  context: {
    discovery: 'skill',
    include_tooldock_skill: false,
    instructions: '',
    mount_path: '/workspace/docs',
    announce_corpus: true,
    files: {},
  },
  mcp: {
    transport: 'stdio',
    server_name: '',
    command: '',
    args: [],
    tool_prefix: '',
  },
  net_profile: {
    mode: 'offline',
  },
  harness: {
    image: 'prismbench/harness:latest',
    work_dir: '/workspace',
    invoke_cmd: ['agent', '--task', '{{instruction}}'],
    model_binding: {
      protocol: 'openai_chat',
      base_url_env: 'OPENAI_BASE_URL',
      api_key_env: 'OPENAI_API_KEY',
      model_env: 'OPENAI_MODEL',
    },
  },
  toolset: {
    exposure_mode: 'cli',
    shared_stateless_tools: [],
    exclusive_pods: [],
  },
};

function parseInlineFilesFromSpec(spec: Record<string, unknown>): InlineFileEntry[] {
  const rawFiles = asRecord(spec.files ?? spec.inline_files);
  const out: InlineFileEntry[] = [];
  for (const [k, v] of Object.entries(rawFiles)) {
    if (typeof v === 'string') {
      out.push({ filename: k, content: v });
    }
  }
  return out;
}

export const AssetEditorModal: React.FC<AssetEditorModalProps> = ({
  open,
  kind,
  editingAsset,
  onClose,
  onSave,
  onDelete,
}) => {
  const { t, dockShort } = useI18n();
  const meta = DOCK_META[kind];
  const hasDedicatedForm =
    kind === 'prompt' || kind === 'context' || kind === 'mcp' || kind === 'net_profile';

  const [editTab, setEditTab] = useState<'form' | 'json'>(hasDedicatedForm ? 'form' : 'json');

  // Common metadata
  const [assetId, setAssetId] = useState('');
  const [name, setName] = useState('');
  const [description, setDescription] = useState('');
  const [tagsText, setTagsText] = useState('');

  // Base spec preserved across edits so unknown fields are not lost
  const [baseSpec, setBaseSpec] = useState<Record<string, unknown>>({});
  const [rawJson, setRawJson] = useState('{}');

  // Prompt fields
  const [promptStrategy, setPromptStrategy] = useState<string>('append');
  const [promptText, setPromptText] = useState<string>('');
  const [promptSearch, setPromptSearch] = useState<string>('');
  const [promptReplace, setPromptReplace] = useState<string>('');
  const [promptSkipAux, setPromptSkipAux] = useState<boolean>(true);

  // Context fields
  const [ctxDiscovery, setCtxDiscovery] = useState<string>('skill');
  const [ctxIncludeTooldock, setCtxIncludeTooldock] = useState<boolean>(false);
  const [ctxInstructions, setCtxInstructions] = useState<string>('');
  const [ctxMountPath, setCtxMountPath] = useState<string>('/workspace/docs');
  const [ctxAnnounceCorpus, setCtxAnnounceCorpus] = useState<boolean>(true);
  const [ctxFiles, setCtxFiles] = useState<InlineFileEntry[]>([]);

  // MCP fields
  const [mcpTransport, setMcpTransport] = useState<string>('stdio');
  const [mcpServerName, setMcpServerName] = useState<string>('');
  const [mcpToolPrefix, setMcpToolPrefix] = useState<string>('');
  const [mcpCommand, setMcpCommand] = useState<string>('');
  const [mcpArgsText, setMcpArgsText] = useState<string>('');
  const [mcpUrl, setMcpUrl] = useState<string>('');
  const [mcpHeadersJson, setMcpHeadersJson] = useState<string>('');
  const [mcpToolsetsText, setMcpToolsetsText] = useState<string>('');
  const [mcpMode, setMcpMode] = useState<string>('mcp');

  // Net Profile fields
  const [netMode, setNetMode] = useState<string>('offline');
  const [netDomFilter, setNetDomFilter] = useState<boolean>(true);
  const [netTimeCutoff, setNetTimeCutoff] = useState<boolean>(false);
  const [netContentGuard, setNetContentGuard] = useState<boolean>(true);
  const [netSnapshotCache, setNetSnapshotCache] = useState<boolean>(false);
  const [netBlockedText, setNetBlockedText] = useState<string>('');

  // Submit / delete states
  const [saving, setSaving] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const hydrateFormFromSpec = (spec: Record<string, unknown>, targetKind: DeclarativeAssetKind) => {
    setBaseSpec(spec);
    setRawJson(JSON.stringify(spec, null, 2));

    if (targetKind === 'prompt') {
      setPromptStrategy(asString(spec.strategy, 'append'));
      setPromptText(asString(spec.text) || asString(spec.content));
      setPromptSearch(asString(spec.search));
      setPromptReplace(asString(spec.replace));
      const skip =
        spec.skip_auxiliary !== undefined
          ? asBool(spec.skip_auxiliary, true)
          : asBool(spec.exclude_auxiliary, true);
      setPromptSkipAux(skip);
    } else if (targetKind === 'context') {
      setCtxDiscovery(asString(spec.discovery, 'skill'));
      setCtxIncludeTooldock(asBool(spec.include_tooldock_skill, false));
      setCtxInstructions(asString(spec.instructions));
      setCtxMountPath(asString(spec.mount_path, '/workspace/docs'));
      setCtxAnnounceCorpus(asBool(spec.announce_corpus, true));
      setCtxFiles(parseInlineFilesFromSpec(spec));
    } else if (targetKind === 'mcp') {
      setMcpTransport(asString(spec.transport, 'stdio'));
      setMcpServerName(asString(spec.server_name));
      setMcpToolPrefix(asString(spec.tool_prefix));
      setMcpCommand(asString(spec.command));
      setMcpArgsText(asStringArray(spec.args).join(' '));
      setMcpUrl(asString(spec.url));
      const headers = asRecord(spec.headers);
      setMcpHeadersJson(Object.keys(headers).length > 0 ? JSON.stringify(headers, null, 2) : '');
      setMcpToolsetsText(asStringArray(spec.toolsets).join(', '));
      setMcpMode(asString(spec.mode, 'mcp'));
    } else if (targetKind === 'net_profile') {
      setNetMode(asString(spec.mode, 'offline'));
      const mods = asRecord(spec.modules);
      setNetDomFilter(asBool(asRecord(mods.domain_url_filter).enabled, true));
      setNetTimeCutoff(asBool(asRecord(mods.time_cutoff).enabled, false));
      setNetContentGuard(asBool(asRecord(mods.content_guard).enabled, true));
      setNetSnapshotCache(asBool(asRecord(mods.snapshot_cache).enabled, false));
      setNetBlockedText(asStringArray(spec.blocked_patterns).join('\n'));
    }
  };

  useEffect(() => {
    if (!open) return;
    setError(null);
    setConfirmDelete(false);
    setEditTab(hasDedicatedForm ? 'form' : 'json');

    if (editingAsset) {
      setAssetId(editingAsset.id);
      setName(editingAsset.name);
      setDescription(editingAsset.description ?? '');
      setTagsText((editingAsset.tags ?? []).join(', '));
      hydrateFormFromSpec(asRecord(editingAsset.spec), kind);
    } else {
      setAssetId('');
      setName('');
      setDescription('');
      setTagsText('');
      hydrateFormFromSpec(DEFAULT_SPEC_TEMPLATES[kind], kind);
    }
  }, [open, editingAsset, kind, hasDedicatedForm]);

  const buildSpecFromForm = (): { spec?: Record<string, unknown>; err?: string } => {
    const next: Record<string, unknown> = { ...baseSpec };

    if (kind === 'prompt') {
      next.strategy = promptStrategy;
      next.skip_auxiliary = promptSkipAux;
      next.exclude_auxiliary = promptSkipAux;
      if (promptStrategy === 'patch') {
        next.search = promptSearch;
        next.replace = promptReplace;
        delete next.text;
        delete next.content;
      } else if (promptStrategy === 'passthrough') {
        delete next.text;
        delete next.content;
        delete next.search;
        delete next.replace;
      } else {
        next.text = promptText;
        next.content = promptText;
        delete next.search;
        delete next.replace;
      }
      return { spec: next };
    }

    if (kind === 'context') {
      next.discovery = ctxDiscovery;
      next.include_tooldock_skill = ctxIncludeTooldock;
      if (ctxInstructions.trim()) {
        next.instructions = ctxInstructions;
      } else {
        delete next.instructions;
      }
      next.mount_path = ctxMountPath.trim() || '/workspace/docs';
      next.announce_corpus = ctxAnnounceCorpus;
      const filesMap: Record<string, string> = {};
      for (const f of ctxFiles) {
        const fn = f.filename.trim();
        if (fn) filesMap[fn] = f.content;
      }
      if (Object.keys(filesMap).length > 0) {
        next.files = filesMap;
      } else {
        delete next.files;
      }
      return { spec: next };
    }

    if (kind === 'mcp') {
      next.transport = mcpTransport;
      if (mcpServerName.trim()) next.server_name = mcpServerName.trim();
      else delete next.server_name;
      if (mcpToolPrefix.trim()) next.tool_prefix = mcpToolPrefix.trim();
      else delete next.tool_prefix;

      if (mcpTransport === 'stdio') {
        next.command = mcpCommand.trim();
        next.args = mcpArgsText
          .trim()
          .split(/\s+/)
          .filter(Boolean);
        delete next.url;
        delete next.headers;
        delete next.toolsets;
      } else if (mcpTransport === 'streamable_http') {
        next.url = mcpUrl.trim();
        if (mcpHeadersJson.trim()) {
          try {
            const parsed = JSON.parse(mcpHeadersJson) as unknown;
            if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
              return { err: t.assetEditor.invalidJson };
            }
            next.headers = parsed;
          } catch {
            return { err: t.assetEditor.invalidJson };
          }
        } else {
          delete next.headers;
        }
        delete next.command;
        delete next.args;
      } else {
        next.mode = mcpMode.trim() || 'mcp';
        const ts = mcpToolsetsText
          .split(',')
          .map((s) => s.trim())
          .filter(Boolean);
        if (ts.length > 0) next.toolsets = ts;
        else delete next.toolsets;
        delete next.command;
        delete next.args;
        delete next.url;
      }
      return { spec: next };
    }

    if (kind === 'net_profile') {
      next.mode = netMode;
      if (netMode === 'filtered_egress') {
        const existingMods = asRecord(next.modules);
        next.modules = {
          ...existingMods,
          domain_url_filter: {
            ...asRecord(existingMods.domain_url_filter),
            enabled: netDomFilter,
          },
          time_cutoff: {
            ...asRecord(existingMods.time_cutoff),
            enabled: netTimeCutoff,
          },
          content_guard: {
            ...asRecord(existingMods.content_guard),
            enabled: netContentGuard,
          },
          snapshot_cache: {
            ...asRecord(existingMods.snapshot_cache),
            enabled: netSnapshotCache,
          },
        };
        const patterns = netBlockedText
          .split('\n')
          .map((s) => s.trim())
          .filter(Boolean);
        if (patterns.length > 0) next.blocked_patterns = patterns;
        else delete next.blocked_patterns;
      }
      return { spec: next };
    }

    return { spec: next };
  };

  const switchTab = (target: 'form' | 'json') => {
    if (target === editTab) return;
    setError(null);
    if (target === 'json') {
      const built = buildSpecFromForm();
      if (built.err) {
        setError(built.err);
        return;
      }
      setRawJson(JSON.stringify(built.spec ?? {}, null, 2));
      setEditTab('json');
    } else {
      try {
        const parsed = JSON.parse(rawJson) as unknown;
        if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
          setError(t.assetEditor.invalidJson);
          return;
        }
        hydrateFormFromSpec(parsed as Record<string, unknown>, kind);
        setEditTab('form');
      } catch {
        setError(t.assetEditor.invalidJson);
      }
    }
  };

  if (!open) return null;

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError(null);

    const trimmedId = assetId.trim();
    const trimmedName = name.trim();
    if (!editingAsset && (!trimmedId || !/^[a-zA-Z0-9._-]+$/.test(trimmedId))) {
      setError(t.assetEditor.idRequired);
      return;
    }
    if (!trimmedName) {
      setError(t.assetEditor.nameRequired);
      return;
    }

    let finalSpec: Record<string, unknown>;
    if (editTab === 'json' || !hasDedicatedForm) {
      try {
        const parsed = JSON.parse(rawJson) as unknown;
        if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
          setError(t.assetEditor.invalidJson);
          return;
        }
        finalSpec = parsed as Record<string, unknown>;
      } catch {
        setError(t.assetEditor.invalidJson);
        return;
      }
    } else {
      const built = buildSpecFromForm();
      if (built.err || !built.spec) {
        setError(built.err ?? t.assetEditor.invalidJson);
        return;
      }
      finalSpec = built.spec;
    }

    const tags = tagsText
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean);

    setSaving(true);
    try {
      if (editingAsset) {
        const payload: DeclarativeAssetUpdatePayload = {
          name: trimmedName,
          description: description.trim() || undefined,
          tags,
          spec: finalSpec,
        };
        await onSave(kind, payload, editingAsset.id);
      } else {
        const payload: DeclarativeAssetCreatePayload = {
          id: trimmedId,
          kind,
          name: trimmedName,
          description: description.trim() || undefined,
          tags,
          spec: finalSpec,
        };
        await onSave(kind, payload);
      }
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : t.common.loadError);
    } finally {
      setSaving(false);
    }
  };

  const handleDelete = async () => {
    if (!editingAsset || !onDelete) return;
    setDeleting(true);
    setError(null);
    try {
      await onDelete(kind, editingAsset.id);
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : t.common.loadError);
    } finally {
      setDeleting(false);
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
        {/* Modal Header */}
        <div className="px-5 py-3.5 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2 text-[14.5px] font-bold text-[var(--pb-text)]">
            <span className={`font-mono text-[11px] px-2 py-0.5 rounded ${meta.badgeClass}`}>
              {meta.isoPrefix}
            </span>
            <span>
              {editingAsset
                ? `${t.assetEditor.editTitlePrefix} ${dockShort(kind)}`
                : `${t.assetEditor.createTitlePrefix} ${dockShort(kind)}`}
            </span>
          </div>

          <div className="flex items-center gap-2">
            {hasDedicatedForm && (
              <div className="inline-flex items-center rounded-md p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface)]">
                <button
                  type="button"
                  onClick={() => switchTab('form')}
                  className={`inline-flex items-center gap-1 px-2 py-0.5 rounded text-[11.5px] font-semibold transition cursor-pointer ${
                    editTab === 'form'
                      ? 'bg-blue-600 text-white'
                      : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                  }`}
                >
                  <FileText className="w-3 h-3" />
                  {t.assetEditor.tabForm}
                </button>
                <button
                  type="button"
                  onClick={() => switchTab('json')}
                  className={`inline-flex items-center gap-1 px-2 py-0.5 rounded text-[11.5px] font-semibold transition cursor-pointer ${
                    editTab === 'json'
                      ? 'bg-blue-600 text-white'
                      : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                  }`}
                >
                  <Code2 className="w-3 h-3" />
                  {t.assetEditor.tabJson}
                </button>
              </div>
            )}

            <button
              type="button"
              onClick={onClose}
              className="p-1 rounded-md text-[var(--pb-text-muted)] hover:text-[var(--pb-text)] hover:bg-[var(--pb-surface)] cursor-pointer"
            >
              <X className="w-4 h-4" />
            </button>
          </div>
        </div>

        {/* Modal Body */}
        <div className="p-5 space-y-4 overflow-y-auto flex-1">
          {error && (
            <div className="rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 px-3 py-2 text-[12.5px] text-rose-700 dark:text-rose-300">
              {error}
            </div>
          )}

          {/* Common Metadata Fields */}
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div>
              <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                {t.assetEditor.idLabel} *
              </label>
              <input
                type="text"
                readOnly={Boolean(editingAsset)}
                value={assetId}
                onChange={(e) => setAssetId(e.target.value)}
                placeholder={t.assetEditor.idPlaceholder}
                className={`w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] font-mono text-[12.5px] focus:outline-none focus:border-blue-600 ${
                  editingAsset
                    ? 'bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)] cursor-not-allowed'
                    : 'bg-[var(--pb-surface-2)] text-[var(--pb-text)]'
                }`}
              />
            </div>

            <div>
              <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                {t.assetEditor.nameLabel} *
              </label>
              <input
                type="text"
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder={t.assetEditor.namePlaceholder}
                className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[13px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
              />
            </div>

            <div>
              <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                {t.assetEditor.descLabel}
              </label>
              <input
                type="text"
                value={description}
                onChange={(e) => setDescription(e.target.value)}
                placeholder={t.assetEditor.descPlaceholder}
                className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
              />
            </div>

            <div>
              <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                {t.assetEditor.tagsLabel}
              </label>
              <input
                type="text"
                value={tagsText}
                onChange={(e) => setTagsText(e.target.value)}
                placeholder={t.assetEditor.tagsPlaceholder}
                className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
              />
            </div>
          </div>

          {/* Spec Section: Form View OR Raw JSON */}
          <div className="pt-3 border-t border-[var(--pb-border)] space-y-3.5">
            {editTab === 'json' || !hasDedicatedForm ? (
              <div className="space-y-1.5">
                <div className="text-[12px] text-[var(--pb-text-muted)]">
                  {t.assetEditor.jsonSpecHint}
                </div>
                <textarea
                  rows={12}
                  value={rawJson}
                  onChange={(e) => setRawJson(e.target.value)}
                  spellCheck={false}
                  className="w-full p-3 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] font-mono text-[12px] leading-relaxed focus:outline-none focus:border-blue-500"
                />
              </div>
            ) : kind === 'prompt' ? (
              <div className="space-y-3.5">
                <div className="flex flex-wrap items-center justify-between gap-3">
                  <div className="space-y-1">
                    <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)]">
                      {t.assetEditor.promptStrategyLabel}
                    </label>
                    <div className="inline-flex flex-wrap items-center rounded-lg p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)]">
                      {(['append', 'prepend', 'replace', 'patch', 'passthrough'] as const).map(
                        (st) => (
                          <button
                            key={st}
                            type="button"
                            onClick={() => setPromptStrategy(st)}
                            className={`px-2.5 py-1 rounded-md font-mono text-[11.5px] font-semibold transition cursor-pointer ${
                              promptStrategy === st
                                ? 'bg-amber-600 text-white'
                                : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                            }`}
                          >
                            {st}
                          </button>
                        )
                      )}
                    </div>
                  </div>

                  <label className="inline-flex items-center gap-2 text-[12.5px] font-medium text-[var(--pb-text-secondary)] cursor-pointer select-none pt-4">
                    <input
                      type="checkbox"
                      checked={promptSkipAux}
                      onChange={(e) => setPromptSkipAux(e.target.checked)}
                      className="rounded border-amber-500 text-amber-600 focus:ring-amber-500"
                    />
                    <span>{t.assetEditor.promptSkipAuxLabel}</span>
                  </label>
                </div>

                {promptStrategy === 'passthrough' ? (
                  <div className="rounded-lg border border-dashed border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] p-4 text-[12.5px] text-[var(--pb-text-muted)]">
                    {t.assetEditor.promptPassthroughHint}
                  </div>
                ) : promptStrategy === 'patch' ? (
                  <div className="grid grid-cols-1 gap-3">
                    <div>
                      <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                        {t.assetEditor.promptSearchLabel}
                      </label>
                      <textarea
                        rows={4}
                        value={promptSearch}
                        onChange={(e) => setPromptSearch(e.target.value)}
                        className="w-full p-3 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
                      />
                    </div>
                    <div>
                      <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                        {t.assetEditor.promptReplaceLabel}
                      </label>
                      <textarea
                        rows={4}
                        value={promptReplace}
                        onChange={(e) => setPromptReplace(e.target.value)}
                        className="w-full p-3 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
                      />
                    </div>
                  </div>
                ) : (
                  <div>
                    <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                      {t.assetEditor.promptTextLabel}
                    </label>
                    <textarea
                      rows={10}
                      value={promptText}
                      onChange={(e) => setPromptText(e.target.value)}
                      placeholder={t.assetEditor.promptTextPlaceholder}
                      className="w-full p-3 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] leading-relaxed text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
                    />
                  </div>
                )}
              </div>
            ) : kind === 'context' ? (
              <div className="space-y-3.5">
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                  <div>
                    <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                      {t.assetEditor.contextDiscoveryLabel}
                    </label>
                    <select
                      value={ctxDiscovery}
                      onChange={(e) => setCtxDiscovery(e.target.value)}
                      className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px]"
                    >
                      <option value="none">none</option>
                      <option value="catalog_hint">catalog_hint</option>
                      <option value="skill">skill</option>
                    </select>
                  </div>
                  <div>
                    <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                      {t.assetEditor.contextMountPathLabel}
                    </label>
                    <input
                      type="text"
                      value={ctxMountPath}
                      onChange={(e) => setCtxMountPath(e.target.value)}
                      className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
                    />
                  </div>
                </div>

                <div className="flex flex-wrap gap-4 text-[12.5px]">
                  <label className="inline-flex items-center gap-2 text-[var(--pb-text-secondary)] cursor-pointer select-none">
                    <input
                      type="checkbox"
                      checked={ctxIncludeTooldock}
                      onChange={(e) => setCtxIncludeTooldock(e.target.checked)}
                      className="rounded border-emerald-500 text-emerald-600 focus:ring-emerald-500"
                    />
                    <span>{t.assetEditor.contextIncludeTooldock}</span>
                  </label>
                  <label className="inline-flex items-center gap-2 text-[var(--pb-text-secondary)] cursor-pointer select-none">
                    <input
                      type="checkbox"
                      checked={ctxAnnounceCorpus}
                      onChange={(e) => setCtxAnnounceCorpus(e.target.checked)}
                      className="rounded border-emerald-500 text-emerald-600 focus:ring-emerald-500"
                    />
                    <span>{t.assetEditor.contextAnnounceCorpus}</span>
                  </label>
                </div>

                <div>
                  <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                    {t.assetEditor.contextInstructionsLabel}
                  </label>
                  <textarea
                    rows={5}
                    value={ctxInstructions}
                    onChange={(e) => setCtxInstructions(e.target.value)}
                    placeholder={t.assetEditor.contextInstructionsPlaceholder}
                    className="w-full p-3 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] leading-relaxed text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
                  />
                </div>

                {/* Inline Reference Files */}
                <div className="space-y-2">
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-[12px] font-semibold text-[var(--pb-text-secondary)]">
                      {t.assetEditor.contextFilesLabel} ({ctxFiles.length})
                    </span>
                    <button
                      type="button"
                      onClick={() =>
                        setCtxFiles((prev) => [...prev, { filename: '', content: '' }])
                      }
                      className="inline-flex items-center gap-1 px-2.5 py-1 rounded-md border border-dashed border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] hover:border-emerald-500 text-[11.5px] font-semibold text-emerald-700 dark:text-emerald-400 cursor-pointer"
                    >
                      <Plus className="w-3.5 h-3.5" />
                      {t.assetEditor.contextAddFile}
                    </button>
                  </div>

                  {ctxFiles.map((f, idx) => (
                    <div
                      key={idx}
                      className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-2.5 space-y-2"
                    >
                      <div className="flex items-center gap-2">
                        <input
                          type="text"
                          value={f.filename}
                          onChange={(e) =>
                            setCtxFiles((prev) =>
                              prev.map((item, i) =>
                                i === idx ? { ...item, filename: e.target.value } : item
                              )
                            )
                          }
                          placeholder={t.assetEditor.contextFileNamePlaceholder}
                          className="flex-1 px-2.5 py-1 rounded border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] font-mono text-[12px]"
                        />
                        <button
                          type="button"
                          onClick={() =>
                            setCtxFiles((prev) => prev.filter((_, i) => i !== idx))
                          }
                          className="p-1 text-rose-600 hover:bg-rose-50 dark:hover:bg-rose-950/40 rounded cursor-pointer"
                        >
                          <Trash2 className="w-3.5 h-3.5" />
                        </button>
                      </div>
                      <textarea
                        rows={3}
                        value={f.content}
                        onChange={(e) =>
                          setCtxFiles((prev) =>
                            prev.map((item, i) =>
                              i === idx ? { ...item, content: e.target.value } : item
                            )
                          )
                        }
                        placeholder={t.assetEditor.contextFileContentPlaceholder}
                        className="w-full p-2 rounded border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] font-mono text-[12px]"
                      />
                    </div>
                  ))}
                </div>
              </div>
            ) : kind === 'mcp' ? (
              <div className="space-y-3.5">
                <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                  <div>
                    <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                      {t.assetEditor.mcpTransportLabel}
                    </label>
                    <select
                      value={mcpTransport}
                      onChange={(e) => setMcpTransport(e.target.value)}
                      className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px]"
                    >
                      <option value="stdio">stdio</option>
                      <option value="streamable_http">streamable_http</option>
                      <option value="tooldock_mcp">tooldock_mcp</option>
                    </select>
                  </div>
                  <div>
                    <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                      {t.assetEditor.mcpServerNameLabel}
                    </label>
                    <input
                      type="text"
                      value={mcpServerName}
                      onChange={(e) => setMcpServerName(e.target.value)}
                      className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px]"
                    />
                  </div>
                  <div>
                    <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                      {t.assetEditor.mcpToolPrefixLabel}
                    </label>
                    <input
                      type="text"
                      value={mcpToolPrefix}
                      onChange={(e) => setMcpToolPrefix(e.target.value)}
                      className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px]"
                    />
                  </div>
                </div>

                {mcpTransport === 'stdio' && (
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                    <div>
                      <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                        {t.assetEditor.mcpCommandLabel}
                      </label>
                      <input
                        type="text"
                        value={mcpCommand}
                        onChange={(e) => setMcpCommand(e.target.value)}
                        placeholder="npx / python3 / uvx"
                        className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px]"
                      />
                    </div>
                    <div>
                      <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                        {t.assetEditor.mcpArgsLabel}
                      </label>
                      <input
                        type="text"
                        value={mcpArgsText}
                        onChange={(e) => setMcpArgsText(e.target.value)}
                        placeholder="-y @modelcontextprotocol/server-filesystem /workspace"
                        className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px]"
                      />
                    </div>
                  </div>
                )}

                {mcpTransport === 'streamable_http' && (
                  <div className="space-y-3">
                    <div>
                      <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                        {t.assetEditor.mcpUrlLabel}
                      </label>
                      <input
                        type="text"
                        value={mcpUrl}
                        onChange={(e) => setMcpUrl(e.target.value)}
                        placeholder="http://127.0.0.1:8787/mcp"
                        className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px]"
                      />
                    </div>
                    <div>
                      <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                        {t.assetEditor.mcpHeadersLabel}
                      </label>
                      <textarea
                        rows={3}
                        value={mcpHeadersJson}
                        onChange={(e) => setMcpHeadersJson(e.target.value)}
                        placeholder='{"Authorization": "Bearer ..."}'
                        className="w-full p-2.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
                      />
                    </div>
                  </div>
                )}

                {mcpTransport === 'tooldock_mcp' && (
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                    <div>
                      <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                        {t.assetEditor.mcpModeLabel}
                      </label>
                      <select
                        value={mcpMode}
                        onChange={(e) => setMcpMode(e.target.value)}
                        className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px]"
                      >
                        <option value="mcp">mcp</option>
                        <option value="cli">cli</option>
                      </select>
                    </div>
                    <div>
                      <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                        {t.assetEditor.mcpToolsetsLabel}
                      </label>
                      <input
                        type="text"
                        value={mcpToolsetsText}
                        onChange={(e) => setMcpToolsetsText(e.target.value)}
                        placeholder="reverse-tools, web-tools"
                        className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px]"
                      />
                    </div>
                  </div>
                )}
              </div>
            ) : (
              /* net_profile form */
              <div className="space-y-3.5">
                <div>
                  <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                    {t.assetEditor.netModeLabel}
                  </label>
                  <div className="inline-flex items-center rounded-lg p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)]">
                    {(['offline', 'filtered_egress', 'full'] as const).map((m) => (
                      <button
                        key={m}
                        type="button"
                        onClick={() => setNetMode(m)}
                        className={`px-3 py-1 rounded-md font-mono text-[12px] font-semibold transition cursor-pointer ${
                          netMode === m
                            ? 'bg-rose-600 text-white'
                            : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                        }`}
                      >
                        {m}
                      </button>
                    ))}
                  </div>
                </div>

                {netMode === 'filtered_egress' && (
                  <>
                    <div className="grid grid-cols-2 gap-2.5 text-[12.5px]">
                      {(
                        [
                          {
                            key: 'domain_url_filter' as const,
                            checked: netDomFilter,
                            set: setNetDomFilter,
                          },
                          {
                            key: 'time_cutoff' as const,
                            checked: netTimeCutoff,
                            set: setNetTimeCutoff,
                          },
                          {
                            key: 'content_guard' as const,
                            checked: netContentGuard,
                            set: setNetContentGuard,
                          },
                          {
                            key: 'snapshot_cache' as const,
                            checked: netSnapshotCache,
                            set: setNetSnapshotCache,
                          },
                        ]
                      ).map((sw) => (
                        <label
                          key={sw.key}
                          className="flex items-center gap-2 p-2.5 rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] cursor-pointer select-none"
                        >
                          <input
                            type="checkbox"
                            checked={sw.checked}
                            onChange={(e) => sw.set(e.target.checked)}
                            className="rounded border-rose-400 text-rose-600 focus:ring-rose-500"
                          />
                          <span className="font-medium text-[var(--pb-text)]">
                            {t.catalog.netSwitches[sw.key].label}
                          </span>
                        </label>
                      ))}
                    </div>

                    <div>
                      <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                        {t.assetEditor.netBlockedPatternsLabel}
                      </label>
                      <textarea
                        rows={4}
                        value={netBlockedText}
                        onChange={(e) => setNetBlockedText(e.target.value)}
                        placeholder="github.com/*/solutions*"
                        className="w-full p-2.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
                      />
                    </div>
                  </>
                )}
              </div>
            )}
          </div>
        </div>

        {/* Footer */}
        <div className="px-5 py-3 border-t border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex items-center justify-between gap-3">
          <div>
            {editingAsset && onDelete && (
              confirmDelete ? (
                <div className="inline-flex items-center gap-1.5 text-[12px]">
                  <span className="font-semibold text-rose-700 dark:text-rose-300">
                    {t.assetEditor.confirmDelete}
                  </span>
                  <button
                    type="button"
                    disabled={deleting || saving}
                    onClick={() => void handleDelete()}
                    className="px-2.5 py-1 rounded bg-rose-600 hover:bg-rose-700 disabled:opacity-50 text-white font-semibold cursor-pointer"
                  >
                    {deleting ? t.assetEditor.deleting : t.monitor.confirmYes}
                  </button>
                  <button
                    type="button"
                    disabled={deleting}
                    onClick={() => setConfirmDelete(false)}
                    className="px-2 py-1 rounded border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[var(--pb-text-secondary)] font-semibold cursor-pointer"
                  >
                    {t.monitor.confirmCancel}
                  </button>
                </div>
              ) : (
                <button
                  type="button"
                  onClick={() => setConfirmDelete(true)}
                  className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-rose-200 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/40 hover:bg-rose-100 text-rose-700 dark:text-rose-300 text-[12.5px] font-semibold cursor-pointer"
                >
                  <Trash2 className="w-3.5 h-3.5" />
                  {t.assetEditor.btnDeleteAsset}
                </button>
              )
            )}
          </div>

          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={onClose}
              className="px-3.5 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-slate-400 text-[12.5px] font-semibold text-[var(--pb-text-secondary)] cursor-pointer"
            >
              {t.assetEditor.btnCancel}
            </button>
            <button
              type="submit"
              disabled={saving || deleting}
              className="px-4 py-1.5 rounded-lg bg-blue-600 hover:bg-blue-700 disabled:opacity-50 text-white text-[12.5px] font-semibold cursor-pointer"
            >
              {saving ? t.assetEditor.btnSaving : t.assetEditor.btnSave}
            </button>
          </div>
        </div>
      </form>
    </div>
  );
};
