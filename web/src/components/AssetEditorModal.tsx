import React, { useEffect, useReducer } from 'react';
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

interface PromptFormState {
  strategy: string;
  text: string;
  search: string;
  replace: string;
  skipAux: boolean;
}

interface ContextFormState {
  discovery: string;
  includeTooldock: boolean;
  instructions: string;
  mountPath: string;
  announceCorpus: boolean;
  files: InlineFileEntry[];
}

interface McpFormState {
  transport: string;
  serverName: string;
  toolPrefix: string;
  command: string;
  argsText: string;
  url: string;
  headersJson: string;
  toolsetsText: string;
  mode: string;
}

interface NetProfileFormState {
  mode: string;
  domFilter: boolean;
  timeCutoff: boolean;
  contentGuard: boolean;
  allowDomainsText: string;
  blockedText: string;
}

interface AssetEditorState {
  editTab: 'form' | 'json';
  assetId: string;
  name: string;
  description: string;
  tagsText: string;
  baseSpec: Record<string, unknown>;
  rawJson: string;
  prompt: PromptFormState;
  context: ContextFormState;
  mcp: McpFormState;
  netProfile: NetProfileFormState;
  saving: boolean;
  deleting: boolean;
  confirmDelete: boolean;
  error: string | null;
}

type AssetEditorAction =
  | { type: 'RESET'; kind: DeclarativeAssetKind; editingAsset?: AssetEnvelope | null }
  | { type: 'HYDRATE_SPEC'; kind: DeclarativeAssetKind; spec: Record<string, unknown>; editTab?: 'form' | 'json' }
  | { type: 'SET_FIELD'; patch: Partial<Pick<AssetEditorState, 'editTab' | 'assetId' | 'name' | 'description' | 'tagsText' | 'rawJson' | 'saving' | 'deleting' | 'confirmDelete' | 'error'>> }
  | { type: 'PATCH_PROMPT'; patch: Partial<PromptFormState> }
  | { type: 'PATCH_CONTEXT'; patch: Partial<ContextFormState> }
  | { type: 'PATCH_MCP'; patch: Partial<McpFormState> }
  | { type: 'PATCH_NET'; patch: Partial<NetProfileFormState> };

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

function hasDedicatedFormKind(kind: DeclarativeAssetKind): boolean {
  return kind === 'prompt' || kind === 'context' || kind === 'mcp' || kind === 'net_profile';
}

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

function hydrateSpecSlice(
  prev: AssetEditorState,
  spec: Record<string, unknown>,
  targetKind: DeclarativeAssetKind
): Pick<AssetEditorState, 'baseSpec' | 'rawJson' | 'prompt' | 'context' | 'mcp' | 'netProfile'> {
  const nextBase = {
    baseSpec: spec,
    rawJson: JSON.stringify(spec, null, 2),
    prompt: prev.prompt,
    context: prev.context,
    mcp: prev.mcp,
    netProfile: prev.netProfile,
  };

  if (targetKind === 'prompt') {
    const skip =
      spec.skip_auxiliary !== undefined
        ? asBool(spec.skip_auxiliary, true)
        : asBool(spec.exclude_auxiliary, true);
    nextBase.prompt = {
      strategy: asString(spec.strategy, 'append'),
      text: asString(spec.text) || asString(spec.content),
      search: asString(spec.search),
      replace: asString(spec.replace),
      skipAux: skip,
    };
  } else if (targetKind === 'context') {
    nextBase.context = {
      discovery: asString(spec.discovery, 'skill'),
      includeTooldock: asBool(spec.include_tooldock_skill, false),
      instructions: asString(spec.instructions),
      mountPath: asString(spec.mount_path, '/workspace/docs'),
      announceCorpus: asBool(spec.announce_corpus, true),
      files: parseInlineFilesFromSpec(spec),
    };
  } else if (targetKind === 'mcp') {
    const headers = asRecord(spec.headers);
    nextBase.mcp = {
      transport: asString(spec.transport, 'stdio'),
      serverName: asString(spec.server_name),
      toolPrefix: asString(spec.tool_prefix),
      command: asString(spec.command),
      argsText: asStringArray(spec.args).join(' '),
      url: asString(spec.url),
      headersJson: Object.keys(headers).length > 0 ? JSON.stringify(headers, null, 2) : '',
      toolsetsText: asStringArray(spec.toolsets).join(', '),
      mode: asString(spec.mode, 'mcp'),
    };
  } else if (targetKind === 'net_profile') {
    const mods = asRecord(spec.modules);
    const domMod = asRecord(mods.domain_url_filter);
    const existingBlocked = [
      ...asStringArray(domMod.block_url_patterns),
      ...asStringArray(spec.blocked_patterns),
    ];
    nextBase.netProfile = {
      mode: asString(spec.mode, 'offline'),
      domFilter: asBool(domMod.enabled, true),
      timeCutoff: asBool(asRecord(mods.time_cutoff).enabled, false),
      contentGuard: asBool(asRecord(mods.content_guard).enabled, true),
      allowDomainsText: asStringArray(domMod.allow_domains).join('\n'),
      blockedText: Array.from(new Set(existingBlocked)).join('\n'),
    };
  }

  return nextBase;
}

function createInitialState(
  kind: DeclarativeAssetKind,
  editingAsset?: AssetEnvelope | null
): AssetEditorState {
  const base: AssetEditorState = {
    editTab: hasDedicatedFormKind(kind) ? 'form' : 'json',
    assetId: editingAsset?.id ?? '',
    name: editingAsset?.name ?? '',
    description: editingAsset?.description ?? '',
    tagsText: (editingAsset?.tags ?? []).join(', '),
    baseSpec: {},
    rawJson: '{}',
    prompt: { strategy: 'append', text: '', search: '', replace: '', skipAux: true },
    context: {
      discovery: 'skill',
      includeTooldock: false,
      instructions: '',
      mountPath: '/workspace/docs',
      announceCorpus: true,
      files: [],
    },
    mcp: {
      transport: 'stdio',
      serverName: '',
      toolPrefix: '',
      command: '',
      argsText: '',
      url: '',
      headersJson: '',
      toolsetsText: '',
      mode: 'mcp',
    },
    netProfile: {
      mode: 'offline',
      domFilter: true,
      timeCutoff: false,
      contentGuard: true,
      allowDomainsText: '',
      blockedText: '',
    },
    saving: false,
    deleting: false,
    confirmDelete: false,
    error: null,
  };
  const spec = editingAsset ? asRecord(editingAsset.spec) : DEFAULT_SPEC_TEMPLATES[kind];
  return { ...base, ...hydrateSpecSlice(base, spec, kind) };
}

function assetEditorReducer(state: AssetEditorState, action: AssetEditorAction): AssetEditorState {
  switch (action.type) {
    case 'RESET':
      return createInitialState(action.kind, action.editingAsset);
    case 'HYDRATE_SPEC':
      return {
        ...state,
        ...hydrateSpecSlice(state, action.spec, action.kind),
        ...(action.editTab ? { editTab: action.editTab } : {}),
      };
    case 'SET_FIELD':
      return { ...state, ...action.patch };
    case 'PATCH_PROMPT':
      return { ...state, prompt: { ...state.prompt, ...action.patch } };
    case 'PATCH_CONTEXT':
      return { ...state, context: { ...state.context, ...action.patch } };
    case 'PATCH_MCP':
      return { ...state, mcp: { ...state.mcp, ...action.patch } };
    case 'PATCH_NET':
      return { ...state, netProfile: { ...state.netProfile, ...action.patch } };
  }
}

function buildSpecFromState(
  state: AssetEditorState,
  kind: DeclarativeAssetKind,
  invalidJsonMsg: string
): { spec?: Record<string, unknown>; err?: string } {
  const next: Record<string, unknown> = { ...state.baseSpec };

  if (kind === 'prompt') {
    const p = state.prompt;
    next.strategy = p.strategy;
    next.skip_auxiliary = p.skipAux;
    next.exclude_auxiliary = p.skipAux;
    if (p.strategy === 'patch') {
      next.search = p.search;
      next.replace = p.replace;
      delete next.text;
      delete next.content;
    } else if (p.strategy === 'passthrough') {
      delete next.text;
      delete next.content;
      delete next.search;
      delete next.replace;
    } else {
      next.text = p.text;
      next.content = p.text;
      delete next.search;
      delete next.replace;
    }
    return { spec: next };
  }

  if (kind === 'context') {
    const c = state.context;
    next.discovery = c.discovery;
    next.include_tooldock_skill = c.includeTooldock;
    if (c.instructions.trim()) next.instructions = c.instructions;
    else delete next.instructions;
    next.mount_path = c.mountPath.trim() || '/workspace/docs';
    next.announce_corpus = c.announceCorpus;
    const filesMap: Record<string, string> = {};
    for (const f of c.files) {
      const fn = f.filename.trim();
      if (fn) filesMap[fn] = f.content;
    }
    if (Object.keys(filesMap).length > 0) next.files = filesMap;
    else delete next.files;
    return { spec: next };
  }

  if (kind === 'mcp') {
    const m = state.mcp;
    next.transport = m.transport;
    if (m.serverName.trim()) next.server_name = m.serverName.trim();
    else delete next.server_name;
    if (m.toolPrefix.trim()) next.tool_prefix = m.toolPrefix.trim();
    else delete next.tool_prefix;

    if (m.transport === 'stdio') {
      next.command = m.command.trim();
      next.args = m.argsText.trim().split(/\s+/).filter(Boolean);
      delete next.url;
      delete next.headers;
      delete next.toolsets;
    } else if (m.transport === 'streamable_http') {
      next.url = m.url.trim();
      if (m.headersJson.trim()) {
        try {
          const parsed = JSON.parse(m.headersJson) as unknown;
          if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
            return { err: invalidJsonMsg };
          }
          next.headers = parsed;
        } catch {
          return { err: invalidJsonMsg };
        }
      } else {
        delete next.headers;
      }
      delete next.command;
      delete next.args;
    } else {
      next.mode = m.mode.trim() || 'mcp';
      const ts = m.toolsetsText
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
    const n = state.netProfile;
    next.mode = n.mode;
    next.egress_sidecar = n.mode !== 'offline';
    if (n.mode === 'filtered_egress') {
      const existingMods = asRecord(next.modules);
      const existingDom = asRecord(existingMods.domain_url_filter);
      const allowDomains = n.allowDomainsText
        .split('\n')
        .map((s) => s.trim())
        .filter(Boolean);
      const patterns = n.blockedText
        .split('\n')
        .map((s) => s.trim())
        .filter(Boolean);
      next.modules = {
        ...existingMods,
        domain_url_filter: {
          ...existingDom,
          enabled: n.domFilter,
          allow_domains: allowDomains,
          block_url_patterns: patterns,
        },
        time_cutoff: { ...asRecord(existingMods.time_cutoff), enabled: n.timeCutoff },
        content_guard: { ...asRecord(existingMods.content_guard), enabled: n.contentGuard },
      };
      delete next.blocked_patterns;
    }
    return { spec: next };
  }

  return { spec: next };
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
  const hasDedicatedForm = hasDedicatedFormKind(kind);

  const [state, dispatch] = useReducer(assetEditorReducer, undefined, () =>
    createInitialState(kind, editingAsset)
  );

  useEffect(() => {
    if (!open) return;
    dispatch({ type: 'RESET', kind, editingAsset });
  }, [open, editingAsset, kind]);

  const switchTab = (target: 'form' | 'json') => {
    if (target === state.editTab) return;
    dispatch({ type: 'SET_FIELD', patch: { error: null } });
    if (target === 'json') {
      const built = buildSpecFromState(state, kind, t.assetEditor.invalidJson);
      if (built.err) {
        dispatch({ type: 'SET_FIELD', patch: { error: built.err } });
        return;
      }
      dispatch({
        type: 'SET_FIELD',
        patch: { rawJson: JSON.stringify(built.spec ?? {}, null, 2), editTab: 'json' },
      });
    } else {
      try {
        const parsed = JSON.parse(state.rawJson) as unknown;
        if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
          dispatch({ type: 'SET_FIELD', patch: { error: t.assetEditor.invalidJson } });
          return;
        }
        dispatch({
          type: 'HYDRATE_SPEC',
          kind,
          spec: parsed as Record<string, unknown>,
          editTab: 'form',
        });
      } catch {
        dispatch({ type: 'SET_FIELD', patch: { error: t.assetEditor.invalidJson } });
      }
    }
  };

  if (!open) return null;

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    dispatch({ type: 'SET_FIELD', patch: { error: null } });

    const trimmedId = state.assetId.trim();
    const trimmedName = state.name.trim();
    if (!editingAsset && (!trimmedId || !/^[a-zA-Z0-9._-]+$/.test(trimmedId))) {
      dispatch({ type: 'SET_FIELD', patch: { error: t.assetEditor.idRequired } });
      return;
    }
    if (!trimmedName) {
      dispatch({ type: 'SET_FIELD', patch: { error: t.assetEditor.nameRequired } });
      return;
    }

    let finalSpec: Record<string, unknown>;
    if (state.editTab === 'json' || !hasDedicatedForm) {
      try {
        const parsed = JSON.parse(state.rawJson) as unknown;
        if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
          dispatch({ type: 'SET_FIELD', patch: { error: t.assetEditor.invalidJson } });
          return;
        }
        finalSpec = parsed as Record<string, unknown>;
      } catch {
        dispatch({ type: 'SET_FIELD', patch: { error: t.assetEditor.invalidJson } });
        return;
      }
    } else {
      const built = buildSpecFromState(state, kind, t.assetEditor.invalidJson);
      if (built.err || !built.spec) {
        dispatch({
          type: 'SET_FIELD',
          patch: { error: built.err ?? t.assetEditor.invalidJson },
        });
        return;
      }
      finalSpec = built.spec;
    }

    const tags = state.tagsText
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean);

    dispatch({ type: 'SET_FIELD', patch: { saving: true } });
    try {
      if (editingAsset) {
        const payload: DeclarativeAssetUpdatePayload = {
          name: trimmedName,
          description: state.description.trim() || undefined,
          tags,
          spec: finalSpec,
        };
        await onSave(kind, payload, editingAsset.id);
      } else {
        const payload: DeclarativeAssetCreatePayload = {
          id: trimmedId,
          kind,
          name: trimmedName,
          description: state.description.trim() || undefined,
          tags,
          spec: finalSpec,
        };
        await onSave(kind, payload);
      }
      onClose();
    } catch (err) {
      dispatch({
        type: 'SET_FIELD',
        patch: { error: err instanceof Error ? err.message : t.common.loadError },
      });
    } finally {
      dispatch({ type: 'SET_FIELD', patch: { saving: false } });
    }
  };

  const handleDelete = async () => {
    if (!editingAsset || !onDelete) return;
    dispatch({ type: 'SET_FIELD', patch: { deleting: true, error: null } });
    try {
      await onDelete(kind, editingAsset.id);
      onClose();
    } catch (err) {
      dispatch({
        type: 'SET_FIELD',
        patch: { error: err instanceof Error ? err.message : t.common.loadError },
      });
    } finally {
      dispatch({ type: 'SET_FIELD', patch: { deleting: false } });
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
                    state.editTab === 'form'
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
                    state.editTab === 'json'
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
          {state.error && (
            <div className="rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 px-3 py-2 text-[12.5px] text-rose-700 dark:text-rose-300">
              {state.error}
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
                value={state.assetId}
                onChange={(e) => dispatch({ type: 'SET_FIELD', patch: { assetId: e.target.value } })}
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
                value={state.name}
                onChange={(e) => dispatch({ type: 'SET_FIELD', patch: { name: e.target.value } })}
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
                value={state.description}
                onChange={(e) =>
                  dispatch({ type: 'SET_FIELD', patch: { description: e.target.value } })
                }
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
                value={state.tagsText}
                onChange={(e) => dispatch({ type: 'SET_FIELD', patch: { tagsText: e.target.value } })}
                placeholder={t.assetEditor.tagsPlaceholder}
                className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
              />
            </div>
          </div>

          {/* Spec Section: Form View OR Raw JSON */}
          <div className="pt-3 border-t border-[var(--pb-border)] space-y-3.5">
            {state.editTab === 'json' || !hasDedicatedForm ? (
              <div className="space-y-1.5">
                <div className="text-[12px] text-[var(--pb-text-muted)]">
                  {t.assetEditor.jsonSpecHint}
                </div>
                <textarea
                  rows={12}
                  value={state.rawJson}
                  onChange={(e) => dispatch({ type: 'SET_FIELD', patch: { rawJson: e.target.value } })}
                  spellCheck={false}
                  className="w-full p-3 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] font-mono text-[12px] leading-relaxed focus:outline-none focus:border-blue-500"
                />
              </div>
            ) : kind === 'prompt' ? (
              <PromptSpecForm
                form={state.prompt}
                onPatch={(patch) => dispatch({ type: 'PATCH_PROMPT', patch })}
              />
            ) : kind === 'context' ? (
              <ContextSpecForm
                form={state.context}
                onPatch={(patch) => dispatch({ type: 'PATCH_CONTEXT', patch })}
              />
            ) : kind === 'mcp' ? (
              <McpSpecForm
                form={state.mcp}
                onPatch={(patch) => dispatch({ type: 'PATCH_MCP', patch })}
              />
            ) : (
              <NetProfileSpecForm
                form={state.netProfile}
                onPatch={(patch) => dispatch({ type: 'PATCH_NET', patch })}
              />
            )}
          </div>
        </div>

        {/* Footer */}
        <div className="px-5 py-3 border-t border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex items-center justify-between gap-3">
          <div>
            {editingAsset &&
              onDelete &&
              (state.confirmDelete ? (
                <div className="inline-flex items-center gap-1.5 text-[12px]">
                  <span className="font-semibold text-rose-700 dark:text-rose-300">
                    {t.assetEditor.confirmDelete}
                  </span>
                  <button
                    type="button"
                    disabled={state.deleting || state.saving}
                    onClick={() => void handleDelete()}
                    className="px-2.5 py-1 rounded bg-rose-600 hover:bg-rose-700 disabled:opacity-50 text-white font-semibold cursor-pointer"
                  >
                    {state.deleting ? t.assetEditor.deleting : t.monitor.confirmYes}
                  </button>
                  <button
                    type="button"
                    disabled={state.deleting}
                    onClick={() => dispatch({ type: 'SET_FIELD', patch: { confirmDelete: false } })}
                    className="px-2 py-1 rounded border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[var(--pb-text-secondary)] font-semibold cursor-pointer"
                  >
                    {t.monitor.confirmCancel}
                  </button>
                </div>
              ) : (
                <button
                  type="button"
                  onClick={() => dispatch({ type: 'SET_FIELD', patch: { confirmDelete: true } })}
                  className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-rose-200 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/40 hover:bg-rose-100 text-rose-700 dark:text-rose-300 text-[12.5px] font-semibold cursor-pointer"
                >
                  <Trash2 className="w-3.5 h-3.5" />
                  {t.assetEditor.btnDeleteAsset}
                </button>
              ))}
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
              disabled={state.saving || state.deleting}
              className="px-4 py-1.5 rounded-lg bg-blue-600 hover:bg-blue-700 disabled:opacity-50 text-white text-[12.5px] font-semibold cursor-pointer"
            >
              {state.saving ? t.assetEditor.btnSaving : t.assetEditor.btnSave}
            </button>
          </div>
        </div>
      </form>
    </div>
  );
};

const PromptSpecForm: React.FC<{
  form: PromptFormState;
  onPatch: (patch: Partial<PromptFormState>) => void;
}> = ({ form, onPatch }) => {
  const { t } = useI18n();
  return (
    <div className="space-y-3.5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="space-y-1">
          <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)]">
            {t.assetEditor.promptStrategyLabel}
          </label>
          <div className="inline-flex flex-wrap items-center rounded-lg p-0.5 border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)]">
            {(['append', 'prepend', 'replace', 'patch', 'passthrough'] as const).map((st) => (
              <button
                key={st}
                type="button"
                onClick={() => onPatch({ strategy: st })}
                className={`px-2.5 py-1 rounded-md font-mono text-[11.5px] font-semibold transition cursor-pointer ${
                  form.strategy === st
                    ? 'bg-amber-600 text-white'
                    : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                }`}
              >
                {st}
              </button>
            ))}
          </div>
        </div>

        <label className="inline-flex items-center gap-2 text-[12.5px] font-medium text-[var(--pb-text-secondary)] cursor-pointer select-none pt-4">
          <input
            type="checkbox"
            checked={form.skipAux}
            onChange={(e) => onPatch({ skipAux: e.target.checked })}
            className="rounded border-amber-500 text-amber-600 focus:ring-amber-500"
          />
          <span>{t.assetEditor.promptSkipAuxLabel}</span>
        </label>
      </div>

      {form.strategy === 'passthrough' ? (
        <div className="rounded-lg border border-dashed border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] p-4 text-[12.5px] text-[var(--pb-text-muted)]">
          {t.assetEditor.promptPassthroughHint}
        </div>
      ) : form.strategy === 'patch' ? (
        <div className="grid grid-cols-1 gap-3">
          <div>
            <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
              {t.assetEditor.promptSearchLabel}
            </label>
            <textarea
              rows={4}
              value={form.search}
              onChange={(e) => onPatch({ search: e.target.value })}
              className="w-full p-3 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
            />
          </div>
          <div>
            <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
              {t.assetEditor.promptReplaceLabel}
            </label>
            <textarea
              rows={4}
              value={form.replace}
              onChange={(e) => onPatch({ replace: e.target.value })}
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
            value={form.text}
            onChange={(e) => onPatch({ text: e.target.value })}
            placeholder={t.assetEditor.promptTextPlaceholder}
            className="w-full p-3 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] leading-relaxed text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
          />
        </div>
      )}
    </div>
  );
};

const ContextSpecForm: React.FC<{
  form: ContextFormState;
  onPatch: (patch: Partial<ContextFormState>) => void;
}> = ({ form, onPatch }) => {
  const { t } = useI18n();
  return (
    <div className="space-y-3.5">
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <div>
          <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
            {t.assetEditor.contextDiscoveryLabel}
          </label>
          <select
            value={form.discovery}
            onChange={(e) => onPatch({ discovery: e.target.value })}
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
            value={form.mountPath}
            onChange={(e) => onPatch({ mountPath: e.target.value })}
            className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
          />
        </div>
      </div>

      <div className="flex flex-wrap gap-4 text-[12.5px]">
        <label className="inline-flex items-center gap-2 text-[var(--pb-text-secondary)] cursor-pointer select-none">
          <input
            type="checkbox"
            checked={form.includeTooldock}
            onChange={(e) => onPatch({ includeTooldock: e.target.checked })}
            className="rounded border-emerald-500 text-emerald-600 focus:ring-emerald-500"
          />
          <span>{t.assetEditor.contextIncludeTooldock}</span>
        </label>
        <label className="inline-flex items-center gap-2 text-[var(--pb-text-secondary)] cursor-pointer select-none">
          <input
            type="checkbox"
            checked={form.announceCorpus}
            onChange={(e) => onPatch({ announceCorpus: e.target.checked })}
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
          value={form.instructions}
          onChange={(e) => onPatch({ instructions: e.target.value })}
          placeholder={t.assetEditor.contextInstructionsPlaceholder}
          className="w-full p-3 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px] leading-relaxed text-[var(--pb-text)] focus:outline-none focus:border-blue-600"
        />
      </div>

      <div className="space-y-2">
        <div className="flex items-center justify-between gap-2">
          <span className="text-[12px] font-semibold text-[var(--pb-text-secondary)]">
            {t.assetEditor.contextFilesLabel} ({form.files.length})
          </span>
          <button
            type="button"
            onClick={() => onPatch({ files: [...form.files, { filename: '', content: '' }] })}
            className="inline-flex items-center gap-1 px-2.5 py-1 rounded-md border border-dashed border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] hover:border-emerald-500 text-[11.5px] font-semibold text-emerald-700 dark:text-emerald-400 cursor-pointer"
          >
            <Plus className="w-3.5 h-3.5" />
            {t.assetEditor.contextAddFile}
          </button>
        </div>

        {form.files.map((f, idx) => (
          <div
            key={idx}
            className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-2.5 space-y-2"
          >
            <div className="flex items-center gap-2">
              <input
                type="text"
                value={f.filename}
                onChange={(e) =>
                  onPatch({
                    files: form.files.map((item, i) =>
                      i === idx ? { ...item, filename: e.target.value } : item
                    ),
                  })
                }
                placeholder={t.assetEditor.contextFileNamePlaceholder}
                className="flex-1 px-2.5 py-1 rounded border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] font-mono text-[12px]"
              />
              <button
                type="button"
                onClick={() => onPatch({ files: form.files.filter((_, i) => i !== idx) })}
                className="p-1 text-rose-600 hover:bg-rose-50 dark:hover:bg-rose-950/40 rounded cursor-pointer"
              >
                <Trash2 className="w-3.5 h-3.5" />
              </button>
            </div>
            <textarea
              rows={3}
              value={f.content}
              onChange={(e) =>
                onPatch({
                  files: form.files.map((item, i) =>
                    i === idx ? { ...item, content: e.target.value } : item
                  ),
                })
              }
              placeholder={t.assetEditor.contextFileContentPlaceholder}
              className="w-full p-2 rounded border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] font-mono text-[12px]"
            />
          </div>
        ))}
      </div>
    </div>
  );
};

const McpSpecForm: React.FC<{
  form: McpFormState;
  onPatch: (patch: Partial<McpFormState>) => void;
}> = ({ form, onPatch }) => {
  const { t } = useI18n();
  return (
    <div className="space-y-3.5">
      <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
        <div>
          <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
            {t.assetEditor.mcpTransportLabel}
          </label>
          <select
            value={form.transport}
            onChange={(e) => onPatch({ transport: e.target.value })}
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
            value={form.serverName}
            onChange={(e) => onPatch({ serverName: e.target.value })}
            className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px]"
          />
        </div>
        <div>
          <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
            {t.assetEditor.mcpToolPrefixLabel}
          </label>
          <input
            type="text"
            value={form.toolPrefix}
            onChange={(e) => onPatch({ toolPrefix: e.target.value })}
            className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px]"
          />
        </div>
      </div>

      {form.transport === 'stdio' && (
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div>
            <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
              {t.assetEditor.mcpCommandLabel}
            </label>
            <input
              type="text"
              value={form.command}
              onChange={(e) => onPatch({ command: e.target.value })}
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
              value={form.argsText}
              onChange={(e) => onPatch({ argsText: e.target.value })}
              placeholder="-y @modelcontextprotocol/server-filesystem /workspace"
              className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px]"
            />
          </div>
        </div>
      )}

      {form.transport === 'streamable_http' && (
        <div className="space-y-3">
          <div>
            <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
              {t.assetEditor.mcpUrlLabel}
            </label>
            <input
              type="text"
              value={form.url}
              onChange={(e) => onPatch({ url: e.target.value })}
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
              value={form.headersJson}
              onChange={(e) => onPatch({ headersJson: e.target.value })}
              placeholder='{"Authorization": "Bearer ..."}'
              className="w-full p-2.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
            />
          </div>
        </div>
      )}

      {form.transport === 'tooldock_mcp' && (
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div>
            <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
              {t.assetEditor.mcpModeLabel}
            </label>
            <select
              value={form.mode}
              onChange={(e) => onPatch({ mode: e.target.value })}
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
              value={form.toolsetsText}
              onChange={(e) => onPatch({ toolsetsText: e.target.value })}
              placeholder="reverse-tools, web-tools"
              className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12.5px]"
            />
          </div>
        </div>
      )}
    </div>
  );
};

const NetProfileSpecForm: React.FC<{
  form: NetProfileFormState;
  onPatch: (patch: Partial<NetProfileFormState>) => void;
}> = ({ form, onPatch }) => {
  const { t } = useI18n();
  const switches: Array<{
    key: 'domain_url_filter' | 'time_cutoff' | 'content_guard';
    field: 'domFilter' | 'timeCutoff' | 'contentGuard';
  }> = [
    { key: 'domain_url_filter', field: 'domFilter' },
    { key: 'time_cutoff', field: 'timeCutoff' },
    { key: 'content_guard', field: 'contentGuard' },
  ];

  return (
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
              onClick={() => onPatch({ mode: m })}
              className={`px-3 py-1 rounded-md font-mono text-[12px] font-semibold transition cursor-pointer ${
                form.mode === m
                  ? 'bg-rose-600 text-white'
                  : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
              }`}
            >
              {m}
            </button>
          ))}
        </div>
      </div>

      {form.mode === 'filtered_egress' && (
        <>
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5 text-[12.5px]">
            {switches.map(({ key, field }) => (
              <label
                key={key}
                className="flex items-center gap-2 p-2.5 rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] cursor-pointer select-none"
              >
                <input
                  type="checkbox"
                  checked={form[field]}
                  onChange={(e) => onPatch({ [field]: e.target.checked })}
                  className="rounded border-rose-400 text-rose-600 focus:ring-rose-500"
                />
                <span className="font-medium text-[var(--pb-text)]">
                  {t.catalog.netSwitches[key].label}
                </span>
              </label>
            ))}
          </div>

          <div>
            <label className="block text-[12px] font-semibold text-emerald-700 dark:text-emerald-300 mb-1">
              {t.assetEditor.netAllowedDomainsLabel}
            </label>
            <textarea
              rows={5}
              value={form.allowDomainsText}
              onChange={(e) => onPatch({ allowDomainsText: e.target.value })}
              placeholder={'pypi.org\nfiles.pythonhosted.org\nregistry.npmjs.org\ndeveloper.mozilla.org'}
              className="w-full p-2.5 rounded-lg border border-emerald-300 dark:border-emerald-800 bg-[var(--pb-surface-2)] font-mono text-[12px]"
            />
          </div>

          <div>
            <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
              {t.assetEditor.netBlockedPatternsLabel}
            </label>
            <textarea
              rows={4}
              value={form.blockedText}
              onChange={(e) => onPatch({ blockedText: e.target.value })}
              placeholder="github.com/*/solutions*"
              className="w-full p-2.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
            />
          </div>
        </>
      )}
    </div>
  );
};
