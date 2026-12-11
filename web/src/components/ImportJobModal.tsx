import React, { useEffect, useRef, useState } from 'react';
import {
  AlertTriangle,
  BarChart3,
  CheckCircle2,
  FileArchive,
  Loader2,
  Upload,
  X,
} from 'lucide-react';
import type { ImportJobConflictMode, ImportJobResponse } from '../types/prism';
import type { ImportJobArchiveOptions } from '../utils/apiClient';
import { useI18n } from '../i18n';

interface ImportJobModalProps {
  open: boolean;
  onClose: () => void;
  onImport: (file: File, opts?: ImportJobArchiveOptions) => Promise<ImportJobResponse>;
  onOpenImportedInAnalytics: (jobId: string) => void;
}

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  if (bytes < 1024 * 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} GB`;
}

export const ImportJobModal: React.FC<ImportJobModalProps> = ({
  open,
  onClose,
  onImport,
  onOpenImportedInAnalytics,
}) => {
  const { t } = useI18n();
  const copy = t.analytics.jobImport;
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  const [file, setFile] = useState<File | null>(null);
  const [dragging, setDragging] = useState(false);
  const [nameOverride, setNameOverride] = useState('');
  const [onConflict, setOnConflict] = useState<ImportJobConflictMode>('rename');
  const [importing, setImporting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<ImportJobResponse | null>(null);

  useEffect(() => {
    if (!open) return;
    setFile(null);
    setDragging(false);
    setNameOverride('');
    setOnConflict('rename');
    setImporting(false);
    setError(null);
    setResult(null);
  }, [open]);

  if (!open) return null;

  const acceptFile = (picked: File | null | undefined) => {
    if (!picked) return;
    if (!picked.name.toLowerCase().endsWith('.zip')) {
      setError(copy.invalidFileError);
      return;
    }
    setFile(picked);
    setError(null);
    setResult(null);
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!file || importing) return;
    setImporting(true);
    setError(null);
    try {
      const res = await onImport(file, {
        onConflict,
        name: nameOverride.trim() || undefined,
      });
      setResult(res);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setImporting(false);
    }
  };

  const resetForAnother = () => {
    setFile(null);
    setNameOverride('');
    setError(null);
    setResult(null);
    if (fileInputRef.current) {
      fileInputRef.current.value = '';
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/60 backdrop-blur-xs p-4"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget && !importing) {
          onClose();
        }
      }}
    >
      <div className="surface-card w-full max-w-lg rounded-2xl border border-[var(--pb-border-strong)] shadow-2xl overflow-hidden">
        <div className="px-5 py-4 border-b border-[var(--pb-border)] flex items-start justify-between gap-3">
          <div className="flex items-start gap-2.5 min-w-0">
            <div className="w-8 h-8 rounded-lg bg-blue-50 dark:bg-blue-950/60 border border-blue-200 dark:border-blue-800 flex items-center justify-center shrink-0 mt-0.5">
              <FileArchive className="w-4 h-4 text-blue-600 dark:text-blue-400" />
            </div>
            <div className="min-w-0">
              <h3 className="text-[15px] font-bold text-[var(--pb-text)] leading-snug">
                {copy.title}
              </h3>
              <p className="text-[12px] text-[var(--pb-text-muted)] mt-0.5 leading-relaxed">
                {copy.subtitle}
              </p>
            </div>
          </div>
          <button
            type="button"
            disabled={importing}
            onClick={onClose}
            className="p-1.5 rounded-lg text-[var(--pb-text-muted)] hover:text-[var(--pb-text)] hover:bg-[var(--pb-surface-2)] disabled:opacity-40 cursor-pointer"
          >
            <X className="w-4 h-4" />
          </button>
        </div>

        <form onSubmit={(e) => void handleSubmit(e)} className="p-5 space-y-4">
          {result ? (
            <div className="space-y-4">
              <div className="rounded-xl border border-emerald-200 dark:border-emerald-800 bg-emerald-50/70 dark:bg-emerald-950/40 p-4 space-y-2.5">
                <div className="flex items-center gap-2 text-emerald-800 dark:text-emerald-300 font-semibold text-[13.5px]">
                  <CheckCircle2 className="w-4 h-4 shrink-0" />
                  <span>{copy.successTitle}</span>
                  {result.summary.is_aggregate && (
                    <span className="ml-auto text-[11px] font-mono px-2 py-0.5 rounded bg-indigo-100 dark:bg-indigo-950/80 text-indigo-700 dark:text-indigo-300">
                      {copy.successAggregated}
                    </span>
                  )}
                </div>
                <div className="text-[13px] font-semibold text-[var(--pb-text)]">
                  {result.job.name}
                </div>
                <div className="grid grid-cols-3 gap-2 pt-1 text-[12px] font-mono">
                  <div className="rounded-lg bg-[var(--pb-surface)] border border-[var(--pb-border)] px-2.5 py-2">
                    <div className="text-[10.5px] text-[var(--pb-text-muted)]">
                      {copy.successJobId}
                    </div>
                    <div className="font-semibold text-[var(--pb-text)] truncate mt-0.5">
                      {result.summary.imported_job_id}
                    </div>
                  </div>
                  <div className="rounded-lg bg-[var(--pb-surface)] border border-[var(--pb-border)] px-2.5 py-2">
                    <div className="text-[10.5px] text-[var(--pb-text-muted)]">
                      {copy.successTrials}
                    </div>
                    <div className="font-semibold text-[var(--pb-text)] mt-0.5">
                      {result.summary.trials_imported}
                    </div>
                  </div>
                  <div className="rounded-lg bg-[var(--pb-surface)] border border-[var(--pb-border)] px-2.5 py-2">
                    <div className="text-[10.5px] text-[var(--pb-text-muted)]">
                      {copy.successTraces}
                    </div>
                    <div className="font-semibold text-[var(--pb-text)] mt-0.5">
                      {result.summary.trace_files_imported}
                    </div>
                  </div>
                </div>
                {result.summary.remapped_ids && (
                  <div className="text-[11.5px] text-emerald-700 dark:text-emerald-400">
                    {copy.successRemapped}
                  </div>
                )}
              </div>

              <div className="flex items-center justify-end gap-2 pt-1">
                <button
                  type="button"
                  onClick={resetForAnother}
                  className="px-3.5 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[12.5px] font-semibold cursor-pointer"
                >
                  {copy.btnImportAnother}
                </button>
                <button
                  type="button"
                  onClick={() => {
                    onOpenImportedInAnalytics(result.job.id);
                    onClose();
                  }}
                  className="inline-flex items-center gap-1.5 px-4 py-2 rounded-lg bg-blue-600 hover:bg-blue-700 text-white text-[12.5px] font-semibold cursor-pointer"
                >
                  <BarChart3 className="w-3.5 h-3.5" />
                  {copy.btnOpenAnalytics}
                </button>
              </div>
            </div>
          ) : (
            <>
              <div
                onClick={() => !importing && fileInputRef.current?.click()}
                onDragOver={(e) => {
                  e.preventDefault();
                  if (!importing) setDragging(true);
                }}
                onDragLeave={() => setDragging(false)}
                onDrop={(e) => {
                  e.preventDefault();
                  setDragging(false);
                  if (!importing) {
                    acceptFile(e.dataTransfer.files?.[0]);
                  }
                }}
                className={`rounded-xl border-2 border-dashed p-6 text-center transition cursor-pointer ${
                  dragging
                    ? 'border-blue-500 bg-blue-50/70 dark:bg-blue-950/40'
                    : file
                      ? 'border-emerald-400 dark:border-emerald-700 bg-emerald-50/40 dark:bg-emerald-950/20'
                      : 'border-[var(--pb-border-strong)] hover:border-blue-400 bg-[var(--pb-surface-2)]/60'
                }`}
              >
                <input
                  ref={fileInputRef}
                  type="file"
                  accept=".zip,application/zip"
                  className="hidden"
                  onChange={(e) => acceptFile(e.target.files?.[0])}
                />
                <div className="flex flex-col items-center gap-2">
                  <div className="w-10 h-10 rounded-full bg-[var(--pb-surface)] border border-[var(--pb-border)] flex items-center justify-center">
                    {file ? (
                      <FileArchive className="w-5 h-5 text-emerald-600 dark:text-emerald-400" />
                    ) : (
                      <Upload className="w-5 h-5 text-blue-600 dark:text-blue-400" />
                    )}
                  </div>
                  {file ? (
                    <div className="space-y-0.5">
                      <div className="text-[13px] font-semibold text-[var(--pb-text)] break-all">
                        {file.name}
                      </div>
                      <div className="text-[11.5px] font-mono text-[var(--pb-text-muted)]">
                        {formatBytes(file.size)}
                      </div>
                    </div>
                  ) : (
                    <>
                      <div className="text-[13px] font-semibold text-[var(--pb-text)]">
                        {copy.dropTitle}
                      </div>
                      <div className="text-[11.5px] text-[var(--pb-text-muted)]">
                        {copy.dropHint}
                      </div>
                    </>
                  )}
                </div>
              </div>

              <div className="space-y-3">
                <div>
                  <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                    {copy.nameLabel}
                  </label>
                  <input
                    type="text"
                    value={nameOverride}
                    disabled={importing}
                    onChange={(e) => setNameOverride(e.target.value)}
                    placeholder={copy.namePlaceholder}
                    className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[13px] text-[var(--pb-text)] focus:outline-none focus:border-blue-500"
                  />
                </div>

                <div>
                  <label className="block text-[12px] font-semibold text-[var(--pb-text-secondary)] mb-1">
                    {copy.conflictLabel}
                  </label>
                  <select
                    value={onConflict}
                    disabled={importing}
                    onChange={(e) => setOnConflict(e.target.value as ImportJobConflictMode)}
                    className="w-full px-3 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] text-[13px] text-[var(--pb-text)] focus:outline-none focus:border-blue-500"
                  >
                    <option value="rename">{copy.conflictRename}</option>
                    <option value="replace">{copy.conflictReplace}</option>
                    <option value="reject">{copy.conflictReject}</option>
                  </select>
                </div>
              </div>

              {error && (
                <div className="rounded-lg border border-rose-300 dark:border-rose-800 bg-rose-50 dark:bg-rose-950/50 px-3 py-2.5 text-[12.5px] text-rose-700 dark:text-rose-300 flex items-start gap-2">
                  <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
                  <span className="break-words">{error}</span>
                </div>
              )}

              <div className="flex items-center justify-end gap-2 pt-1">
                <button
                  type="button"
                  disabled={importing}
                  onClick={onClose}
                  className="px-3.5 py-2 rounded-lg border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 disabled:opacity-40 text-[12.5px] font-semibold cursor-pointer"
                >
                  {copy.btnCancel}
                </button>
                <button
                  type="submit"
                  disabled={!file || importing}
                  className="inline-flex items-center gap-1.5 px-4 py-2 rounded-lg bg-blue-600 hover:bg-blue-700 disabled:opacity-40 text-white text-[12.5px] font-semibold cursor-pointer"
                >
                  {importing ? (
                    <>
                      <Loader2 className="w-3.5 h-3.5 animate-spin" />
                      {copy.importing}
                    </>
                  ) : (
                    <>
                      <Upload className="w-3.5 h-3.5" />
                      {copy.btnImport}
                    </>
                  )}
                </button>
              </div>
            </>
          )}
        </form>
      </div>
    </div>
  );
};
