import React, { useEffect, useRef, useState } from 'react';
import {
  AlertTriangle,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  FileArchive,
  Upload,
  X,
} from 'lucide-react';
import type { AssetUploadResponse, DockKind } from '../types/prism';
import { DOCK_ORDER } from '../data/dockMeta';
import { uploadAssetArchive } from '../utils/apiClient';
import { localizeWarning, useI18n } from '../i18n';

export type UploadTargetKind = 'auto' | DockKind;

interface AssetUploadModalProps {
  open: boolean;
  defaultKind?: UploadTargetKind;
  onClose: () => void;
  onUploaded: () => Promise<void>;
}

const ACCEPT_ATTR = '.zip,.tar,.tar.gz,.tgz,.yaml,.yml';

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
}

export const AssetUploadModal: React.FC<AssetUploadModalProps> = ({
  open,
  defaultKind = 'auto',
  onClose,
  onUploaded,
}) => {
  const { t, locale, dockShort } = useI18n();
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  const [file, setFile] = useState<File | null>(null);
  const [dragging, setDragging] = useState(false);
  const [targetKind, setTargetKind] = useState<UploadTargetKind>(defaultKind);
  const [showOverrides, setShowOverrides] = useState(defaultKind === 'context');
  const [idOverride, setIdOverride] = useState('');
  const [nameOverride, setNameOverride] = useState('');
  const [overwrite, setOverwrite] = useState(false);

  const [uploading, setUploading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<AssetUploadResponse | null>(null);

  useEffect(() => {
    if (!open) return;
    setFile(null);
    setDragging(false);
    setTargetKind(defaultKind);
    setShowOverrides(defaultKind === 'context');
    setIdOverride('');
    setNameOverride('');
    setOverwrite(false);
    setError(null);
    setResult(null);
  }, [open, defaultKind]);

  useEffect(() => {
    if (targetKind === 'context') {
      setShowOverrides(true);
    }
  }, [targetKind]);

  if (!open) return null;

  const handlePickFile = (f: File | null | undefined) => {
    if (!f) return;
    setFile(f);
    setError(null);
    setResult(null);
  };

  const handleDrop = (e: React.DragEvent<HTMLDivElement>) => {
    e.preventDefault();
    setDragging(false);
    const dropped = e.dataTransfer.files?.[0];
    handlePickFile(dropped);
  };

  const handleUpload = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!file) {
      setError(t.assetUpload.fileRequired);
      return;
    }

    const fd = new FormData();
    fd.append('file', file);
    fd.append('kind', targetKind);
    if (idOverride.trim()) fd.append('id', idOverride.trim());
    if (nameOverride.trim()) fd.append('name', nameOverride.trim());
    fd.append('overwrite', overwrite ? 'true' : 'false');

    setUploading(true);
    setError(null);
    try {
      const resp = await uploadAssetArchive(fd);
      setResult(resp);
      await onUploaded();
    } catch (err) {
      setError(err instanceof Error ? err.message : t.common.loadError);
    } finally {
      setUploading(false);
    }
  };

  const resetForAnother = () => {
    setFile(null);
    setResult(null);
    setError(null);
    setIdOverride('');
    setNameOverride('');
    if (fileInputRef.current) fileInputRef.current.value = '';
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-slate-900/45 backdrop-blur-[1px] p-4"
      onClick={onClose}
    >
      <form
        onSubmit={(e) => void handleUpload(e)}
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-xl rounded-xl border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] shadow-xl overflow-hidden flex flex-col max-h-[90vh]"
      >
        {/* Header */}
        <div className="px-5 py-3.5 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex items-center justify-between gap-3">
          <div className="flex items-center gap-2 text-[14.5px] font-bold text-[var(--pb-text)]">
            <Upload className="w-4 h-4 text-blue-600 dark:text-blue-400" />
            <span>{t.assetUpload.title}</span>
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
        <div className="p-5 space-y-4 overflow-y-auto flex-1">
          {error && (
            <div className="rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 px-3 py-2 text-[12.5px] text-rose-700 dark:text-rose-300">
              {error}
            </div>
          )}

          {result ? (
            <div className="space-y-4">
              {/* Imported Summary */}
              <div className="rounded-lg border border-emerald-200 dark:border-emerald-800 bg-emerald-50/55 dark:bg-emerald-950/30 p-3.5 space-y-2">
                <div className="flex items-center justify-between gap-2">
                  <span className="inline-flex items-center gap-1.5 text-[13px] font-bold text-emerald-800 dark:text-emerald-300">
                    <CheckCircle2 className="w-4 h-4" />
                    {t.assetUpload.resultImported} ({result.imported.length})
                  </span>
                  <span className="font-mono text-[11.5px] text-emerald-700 dark:text-emerald-400">
                    {result.assets_loaded} {t.catalog.syncedAssetsUnit} · {result.tasks_loaded}{' '}
                    {t.catalog.syncedTasksUnit}
                  </span>
                </div>

                {result.imported.length > 0 && (
                  <div className="max-h-44 overflow-y-auto space-y-1">
                    {result.imported.map((item, idx) => (
                      <div
                        key={`${item.kind}:${item.id}:${idx}`}
                        className="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5 rounded bg-[var(--pb-surface)] border border-[var(--pb-border)] font-mono text-[11.5px]"
                      >
                        <div className="flex items-center gap-2 min-w-0">
                          <span className="px-1.5 py-0.5 rounded bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 font-semibold uppercase text-[10.5px]">
                            {item.kind}
                          </span>
                          <span className="font-semibold text-[var(--pb-text)] truncate">
                            {item.id}
                          </span>
                        </div>
                        <span className="text-[10.5px] font-sans font-semibold px-1.5 py-0.5 rounded bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300">
                          {item.action === 'updated'
                            ? t.assetUpload.actionUpdated
                            : t.assetUpload.actionCreated}
                        </span>
                      </div>
                    ))}
                  </div>
                )}
              </div>

              {/* Skipped Items */}
              {result.skipped.length > 0 && (
                <div className="rounded-lg border border-amber-200 dark:border-amber-800 bg-amber-50/50 dark:bg-amber-950/30 p-3.5 space-y-2">
                  <div className="text-[12.5px] font-bold text-amber-900 dark:text-amber-200">
                    {t.assetUpload.resultSkipped} ({result.skipped.length})
                  </div>
                  <div className="max-h-32 overflow-y-auto space-y-1 font-mono text-[11.5px]">
                    {result.skipped.map((sk, idx) => (
                      <div
                        key={`${sk.kind}:${sk.id}:${idx}`}
                        className="flex items-center justify-between gap-2 text-amber-900 dark:text-amber-200"
                      >
                        <span>
                          {sk.kind}/{sk.id}
                        </span>
                        <span className="text-[11px] opacity-80">{sk.reason}</span>
                      </div>
                    ))}
                  </div>
                </div>
              )}

              {/* Warnings */}
              {result.warnings.length > 0 && (
                <div className="rounded-lg border border-amber-300 dark:border-amber-700 bg-amber-50 dark:bg-amber-950/40 p-3 space-y-1">
                  <div className="flex items-center gap-1.5 text-[12px] font-bold text-amber-900 dark:text-amber-200">
                    <AlertTriangle className="w-3.5 h-3.5" />
                    {t.assetUpload.resultWarnings}
                  </div>
                  {result.warnings.map((w, idx) => (
                    <div key={idx} className="text-[12px] text-amber-900 dark:text-amber-200">
                      • {localizeWarning(w, locale)}
                    </div>
                  ))}
                </div>
              )}
            </div>
          ) : (
            <>
              {/* Drag & Drop Zone */}
              <div
                onDragOver={(e) => {
                  e.preventDefault();
                  setDragging(true);
                }}
                onDragLeave={() => setDragging(false)}
                onDrop={handleDrop}
                onClick={() => fileInputRef.current?.click()}
                className={`rounded-xl border-2 border-dashed p-6 text-center transition cursor-pointer ${
                  dragging
                    ? 'border-blue-500 bg-blue-50/70 dark:bg-blue-950/35'
                    : file
                      ? 'border-blue-400 bg-blue-50/35 dark:bg-blue-950/20'
                      : 'border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] hover:border-blue-400'
                }`}
              >
                <input
                  ref={fileInputRef}
                  type="file"
                  accept={ACCEPT_ATTR}
                  className="hidden"
                  onChange={(e) => handlePickFile(e.target.files?.[0])}
                />

                {file ? (
                  <div className="flex flex-col items-center gap-1.5">
                    <FileArchive className="w-8 h-8 text-blue-600 dark:text-blue-400" />
                    <div className="font-mono text-[13px] font-bold text-[var(--pb-text)] break-all">
                      {file.name}
                    </div>
                    <div className="font-mono text-[11.5px] text-[var(--pb-text-muted)]">
                      {formatBytes(file.size)}
                    </div>
                  </div>
                ) : (
                  <div className="flex flex-col items-center gap-1.5">
                    <Upload className="w-7 h-7 text-blue-600 dark:text-blue-400" />
                    <div className="text-[13.5px] font-semibold text-[var(--pb-text)]">
                      {t.assetUpload.dropzoneTitle}
                    </div>
                    <div className="text-[12px] text-[var(--pb-text-muted)]">
                      {t.assetUpload.dropzoneHint}
                    </div>
                  </div>
                )}
              </div>

              <p className="text-[12px] text-[var(--pb-text-muted)] leading-relaxed">
                {t.assetUpload.supportedFormatsHint}
              </p>

              {/* Target Kind & Overwrite */}
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3 items-end">
                <div>
                  <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                    {t.assetUpload.targetKindLabel}
                  </label>
                  <select
                    value={targetKind}
                    onChange={(e) => setTargetKind(e.target.value as UploadTargetKind)}
                    className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[12.5px] font-medium cursor-pointer"
                  >
                    <option value="auto">{t.assetUpload.kindAuto}</option>
                    {DOCK_ORDER.map((k) => (
                      <option key={k} value={k}>
                        {dockShort(k)} ({k})
                      </option>
                    ))}
                  </select>
                </div>

                <label className="inline-flex items-center gap-2 py-2 text-[12.5px] font-medium text-[var(--pb-text-secondary)] cursor-pointer select-none">
                  <input
                    type="checkbox"
                    checked={overwrite}
                    onChange={(e) => setOverwrite(e.target.checked)}
                    className="rounded border-blue-400 text-blue-600 focus:ring-blue-500"
                  />
                  <span>{t.assetUpload.overwriteLabel}</span>
                </label>
              </div>

              {/* Optional ID / Name Overrides */}
              <div className="pt-2 border-t border-[var(--pb-border)] space-y-2.5">
                <button
                  type="button"
                  onClick={() => setShowOverrides((v) => !v)}
                  className="inline-flex items-center gap-1 text-[12px] font-semibold text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)] cursor-pointer"
                >
                  {showOverrides ? (
                    <ChevronDown className="w-3.5 h-3.5" />
                  ) : (
                    <ChevronRight className="w-3.5 h-3.5" />
                  )}
                  <span>{t.assetUpload.overridesToggle}</span>
                </button>

                {showOverrides && (
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                    <div>
                      <label className="block text-[11.5px] font-semibold text-[var(--pb-text-muted)] mb-1">
                        {t.assetUpload.idOverrideLabel}
                      </label>
                      <input
                        type="text"
                        value={idOverride}
                        onChange={(e) => setIdOverride(e.target.value)}
                        placeholder={t.assetUpload.idOverridePlaceholder}
                        className="w-full px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] font-mono text-[12px]"
                      />
                    </div>
                    <div>
                      <label className="block text-[11.5px] font-semibold text-[var(--pb-text-muted)] mb-1">
                        {t.assetUpload.nameOverrideLabel}
                      </label>
                      <input
                        type="text"
                        value={nameOverride}
                        onChange={(e) => setNameOverride(e.target.value)}
                        placeholder={t.assetUpload.nameOverridePlaceholder}
                        className="w-full px-3 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] text-[12.5px]"
                      />
                    </div>
                  </div>
                )}
              </div>
            </>
          )}
        </div>

        {/* Footer */}
        <div className="px-5 py-3 border-t border-[var(--pb-border)] bg-[var(--pb-surface-2)] flex items-center justify-end gap-2">
          {result ? (
            <>
              <button
                type="button"
                onClick={resetForAnother}
                className="px-3.5 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[12.5px] font-semibold text-[var(--pb-text-secondary)] cursor-pointer"
              >
                {t.assetUpload.btnUploadAnother}
              </button>
              <button
                type="button"
                onClick={onClose}
                className="px-4 py-1.5 rounded-lg bg-blue-600 hover:bg-blue-700 text-white text-[12.5px] font-semibold cursor-pointer"
              >
                {t.assetUpload.btnDone}
              </button>
            </>
          ) : (
            <>
              <button
                type="button"
                onClick={onClose}
                className="px-3.5 py-1.5 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-slate-400 text-[12.5px] font-semibold text-[var(--pb-text-secondary)] cursor-pointer"
              >
                {t.assetEditor.btnCancel}
              </button>
              <button
                type="submit"
                disabled={uploading || !file}
                className="inline-flex items-center gap-1.5 px-4 py-1.5 rounded-lg bg-blue-600 hover:bg-blue-700 disabled:opacity-45 text-white text-[12.5px] font-semibold cursor-pointer"
              >
                <Upload className={`w-3.5 h-3.5 ${uploading ? 'animate-pulse' : ''}`} />
                {uploading ? t.assetUpload.uploading : t.assetUpload.btnStartUpload}
              </button>
            </>
          )}
        </div>
      </form>
    </div>
  );
};
