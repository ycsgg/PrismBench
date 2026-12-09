import React, { useEffect, useState } from 'react';
import {
  Code2,
  ExternalLink,
  FileText,
  Globe,
  Image as ImageIcon,
  Monitor,
  Smartphone,
} from 'lucide-react';
import type { Deliverable } from '../types/prism';
import { useI18n } from '../i18n';

interface DeliverablePreviewProps {
  deliverables: Deliverable[];
  heightClass?: string;
}

export const DeliverablePreview: React.FC<DeliverablePreviewProps> = ({
  deliverables,
  heightClass = 'h-[420px]',
}) => {
  const { t } = useI18n();
  const [activeIdx, setActiveIdx] = useState(0);
  const [viewport, setViewport] = useState<'desktop' | 'mobile'>('desktop');
  const [fetchedText, setFetchedText] = useState<string | null>(null);
  const [fetching, setFetching] = useState(false);

  const safeIdx = Math.min(activeIdx, Math.max(0, deliverables.length - 1));
  const current = deliverables[safeIdx] ?? null;

  useEffect(() => {
    setActiveIdx(0);
  }, [deliverables]);

  useEffect(() => {
    if (!current) {
      setFetchedText(null);
      return;
    }
    const isTextual =
      current.kind === 'markdown' ||
      current.kind === 'text' ||
      current.kind === 'code' ||
      current.kind === 'diff';
    if (!isTextual || current.inline_text || !current.preview_url) {
      setFetchedText(null);
      return;
    }

    let cancelled = false;
    setFetching(true);
    fetch(current.preview_url)
      .then((res) => (res.ok ? res.text() : Promise.reject(new Error(`HTTP ${res.status}`))))
      .then((txt) => {
        if (!cancelled) setFetchedText(txt);
      })
      .catch(() => {
        if (!cancelled) setFetchedText(null);
      })
      .finally(() => {
        if (!cancelled) setFetching(false);
      });

    return () => {
      cancelled = true;
    };
  }, [current?.id, current?.preview_url, current?.inline_text, current?.kind]);

  if (!current) {
    return (
      <div className="rounded-lg border border-dashed border-[var(--pb-border-strong)] p-8 text-center text-[13px] text-[var(--pb-text-muted)]">
        {t.monitor.noDeliverables}
      </div>
    );
  }

  const kindIcon = (kind: string) => {
    if (kind === 'web_preview') return <Globe className="w-3.5 h-3.5" />;
    if (kind === 'image') return <ImageIcon className="w-3.5 h-3.5" />;
    if (kind === 'code' || kind === 'diff') return <Code2 className="w-3.5 h-3.5" />;
    return <FileText className="w-3.5 h-3.5" />;
  };

  const textBody = current.inline_text ?? fetchedText ?? '';

  return (
    <div className="space-y-2.5">
      {/* Top Bar: Switcher Pills + Web Preview Viewport Controls */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-1.5">
          {deliverables.length > 1 ? (
            deliverables.map((d, idx) => (
              <button
                key={d.id || `${d.name}-${idx}`}
                type="button"
                onClick={() => setActiveIdx(idx)}
                className={`inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border text-[12px] font-medium transition cursor-pointer ${
                  idx === safeIdx
                    ? 'border-blue-600 bg-blue-600 text-white'
                    : 'border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[var(--pb-text-secondary)] hover:border-blue-400'
                }`}
              >
                {kindIcon(d.kind)}
                <span className="truncate max-w-[180px]">{d.name}</span>
              </button>
            ))
          ) : (
            <span className="inline-flex items-center gap-1.5 font-mono text-[12px] font-semibold text-[var(--pb-text-secondary)]">
              {kindIcon(current.kind)}
              <span>{current.name}</span>
              {current.path && (
                <span className="text-[11px] text-[var(--pb-text-muted)] font-normal">
                  ({current.path})
                </span>
              )}
            </span>
          )}
        </div>

        {current.kind === 'web_preview' && current.preview_url && (
          <div className="flex items-center gap-1.5">
            <div className="inline-flex items-center rounded-md p-0.5 border border-[var(--pb-border)] bg-[var(--pb-surface-2)]">
              <button
                type="button"
                onClick={() => setViewport('desktop')}
                className={`inline-flex items-center gap-1 px-2 py-0.5 rounded text-[11.5px] font-medium cursor-pointer ${
                  viewport === 'desktop'
                    ? 'bg-blue-600 text-white'
                    : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                }`}
              >
                <Monitor className="w-3 h-3" />
                {t.arena.desktopView}
              </button>
              <button
                type="button"
                onClick={() => setViewport('mobile')}
                className={`inline-flex items-center gap-1 px-2 py-0.5 rounded text-[11.5px] font-medium cursor-pointer ${
                  viewport === 'mobile'
                    ? 'bg-blue-600 text-white'
                    : 'text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)]'
                }`}
              >
                <Smartphone className="w-3 h-3" />
                {t.arena.mobileView}
              </button>
            </div>

            <a
              href={current.preview_url}
              target="_blank"
              rel="noopener noreferrer"
              className="inline-flex items-center gap-1 px-2 py-1 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface-2)] hover:border-blue-400 text-[11.5px] font-medium text-blue-700 dark:text-blue-400"
            >
              <ExternalLink className="w-3 h-3" />
              {t.arena.openNewTab}
            </a>
          </div>
        )}
      </div>

      {/* Preview Body */}
      {current.kind === 'web_preview' && current.preview_url ? (
        <div className="rounded-lg border border-[var(--pb-border-strong)] bg-slate-100 dark:bg-slate-900 overflow-hidden flex justify-center">
          <iframe
            src={current.preview_url}
            sandbox="allow-scripts"
            title={current.name}
            className={`bg-white border-0 transition-all ${heightClass} ${
              viewport === 'mobile' ? 'w-[390px] border-x border-slate-300' : 'w-full'
            }`}
          />
        </div>
      ) : current.kind === 'image' && current.preview_url ? (
        <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] p-3 flex items-center justify-center overflow-auto">
          <img
            src={current.preview_url}
            alt={current.name}
            className="max-h-[420px] max-w-full rounded object-contain"
          />
        </div>
      ) : (
        <div className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-code-bg)] text-[var(--pb-code-text)] overflow-auto max-h-[420px]">
          {fetching ? (
            <div className="p-4 text-[12.5px] text-slate-400">{t.common.loading}</div>
          ) : (
            <pre className="p-4 font-mono text-[12px] leading-relaxed whitespace-pre-wrap break-words">
              {textBody || (current.preview_url ? current.preview_url : t.common.empty)}
            </pre>
          )}
        </div>
      )}
    </div>
  );
};
