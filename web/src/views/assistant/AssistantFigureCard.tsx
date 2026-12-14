import React, { Suspense, useEffect, useState } from 'react';
import { createPortal } from 'react-dom';
import { AlertTriangle, BarChart3, Download, Loader2, Maximize2, Sparkles, X } from 'lucide-react';
import type { AssistantFigure } from '../../types/prism';
import { useI18n } from '../../i18n';
import { isPlotlyFigure } from './plotlyTheme';

const LazyAssistantPlotlyCard = React.lazy(() => import('./AssistantPlotlyCard'));

const PlotlyCardSkeleton: React.FC<{ figure: AssistantFigure }> = ({ figure }) => {
  const { t } = useI18n();
  const minHeight =
    figure.height && figure.height >= 240 && figure.height <= 680 ? figure.height : 420;

  return (
    <div className="surface-card rounded-xl border border-[var(--pb-border)] bg-[var(--pb-surface)] overflow-hidden shadow-xs">
      <div className="px-4 py-2.5 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)]/60 flex items-center gap-2">
        <span className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-cyan-100/90 dark:bg-cyan-950/80 text-cyan-800 dark:text-cyan-300 border border-cyan-200/80 dark:border-cyan-800/60 font-mono text-[10px] font-bold tracking-wide shrink-0">
          <Sparkles className="w-3 h-3" />
          {t.assistant.plotlyBadge}
        </span>
        <h4 className="text-[13.5px] font-bold text-[var(--pb-text)] leading-snug truncate">
          {figure.title}
        </h4>
      </div>
      <div className="p-3">
        <div
          className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)]/50 flex flex-col items-center justify-center gap-2 text-[var(--pb-text-muted)]"
          style={{ minHeight: `${minHeight}px` }}
        >
          <Loader2 className="w-5 h-5 animate-spin text-blue-600 dark:text-blue-400" />
          <span className="text-[12px] font-medium">{t.assistant.plotlyLoading}</span>
        </div>
      </div>
    </div>
  );
};

function sanitizeFilename(title: string): string {
  return (
    title
      .toLowerCase()
      .replace(/[^a-z0-9\u4e00-\u9fa5_-]+/g, '_')
      .replace(/^_+|_+$/g, '')
      .slice(0, 48) || 'prismbench_figure'
  );
}

export const AssistantFigureCard: React.FC<{ figure: AssistantFigure }> = ({ figure }) => {
  if (isPlotlyFigure(figure)) {
    return (
      <Suspense fallback={<PlotlyCardSkeleton figure={figure} />}>
        <LazyAssistantPlotlyCard figure={figure} />
      </Suspense>
    );
  }
  return <StaticImageFigureCard figure={figure} />;
};

const StaticImageFigureCard: React.FC<{ figure: AssistantFigure }> = ({ figure }) => {
  const { t } = useI18n();
  const [lightboxOpen, setLightboxOpen] = useState(false);
  const [loadError, setLoadError] = useState(false);

  useEffect(() => {
    setLoadError(false);
  }, [figure.url]);

  useEffect(() => {
    if (!lightboxOpen) return;
    const handleKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        setLightboxOpen(false);
      }
    };
    window.addEventListener('keydown', handleKeyDown);
    return () => window.removeEventListener('keydown', handleKeyDown);
  }, [lightboxOpen]);

  const downloadFilename = `${sanitizeFilename(figure.title)}.png`;

  const lightboxModal =
    lightboxOpen && !loadError && typeof document !== 'undefined'
      ? createPortal(
          <div
            role="dialog"
            aria-modal="true"
            aria-label={figure.title}
            onClick={() => setLightboxOpen(false)}
            className="fixed inset-0 z-50 bg-slate-950/80 backdrop-blur-xs flex items-center justify-center p-4 sm:p-6"
          >
            <div
              onClick={(e) => e.stopPropagation()}
              className="max-w-[94vw] max-h-[92vh] w-fit flex flex-col rounded-xl border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] shadow-2xl overflow-hidden"
            >
              {/* Lightbox Header */}
              <div className="px-4 py-3 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)]/80 flex items-start justify-between gap-4">
                <div className="min-w-0 space-y-0.5">
                  <div className="flex items-center gap-2 flex-wrap">
                    <span className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-indigo-100 dark:bg-indigo-950/80 text-indigo-700 dark:text-indigo-300 font-mono text-[10px] font-bold tracking-wide shrink-0">
                      <BarChart3 className="w-3 h-3" />
                      {t.assistant.figureBadge}
                    </span>
                    <h4 className="text-[14px] font-bold text-[var(--pb-text)] leading-snug">
                      {figure.title}
                    </h4>
                  </div>
                  {figure.subtitle && (
                    <p className="text-[12px] text-[var(--pb-text-muted)] leading-snug">
                      {figure.subtitle}
                    </p>
                  )}
                </div>

                <div className="flex items-center gap-1.5 shrink-0">
                  <a
                    href={figure.url}
                    download={downloadFilename}
                    title={t.assistant.downloadPng}
                    className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface)] hover:border-blue-500 text-[11.5px] font-medium text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)] transition cursor-pointer"
                  >
                    <Download className="w-3.5 h-3.5" />
                    <span>PNG</span>
                  </a>
                  <button
                    type="button"
                    onClick={() => setLightboxOpen(false)}
                    title={t.assistant.closeLightbox}
                    aria-label={t.assistant.closeLightbox}
                    className="inline-flex items-center justify-center p-1.5 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface)] hover:border-rose-500 text-[var(--pb-text-secondary)] hover:text-rose-600 transition cursor-pointer"
                  >
                    <X className="w-4 h-4" />
                  </button>
                </div>
              </div>

              {/* Lightbox Image Body */}
              <div className="p-4 overflow-auto flex items-center justify-center bg-[var(--pb-surface-2)]/40">
                <div className="bg-white rounded-lg border border-slate-200/80 dark:border-slate-700/60 p-3">
                  <img
                    src={figure.url}
                    alt={figure.title}
                    className="max-w-[88vw] max-h-[76vh] w-auto h-auto object-contain block mx-auto"
                  />
                </div>
              </div>
            </div>
          </div>,
          document.body
        )
      : null;

  return (
    <>
      <div className="surface-card rounded-xl border border-[var(--pb-border)] bg-[var(--pb-surface)] overflow-hidden shadow-xs">
        {/* Header Bar */}
        <div className="px-4 py-2.5 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)]/60 flex flex-wrap items-start justify-between gap-2">
          <div className="min-w-0 space-y-0.5">
            <div className="flex items-center gap-2 flex-wrap">
              <span className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-indigo-100 dark:bg-indigo-950/80 text-indigo-700 dark:text-indigo-300 font-mono text-[10px] font-bold tracking-wide shrink-0">
                <BarChart3 className="w-3 h-3" />
                {t.assistant.figureBadge}
              </span>
              <h4 className="text-[13.5px] font-bold text-[var(--pb-text)] leading-snug">
                {figure.title}
              </h4>
            </div>
            {figure.subtitle && (
              <p className="text-[11.5px] text-[var(--pb-text-muted)] leading-snug">
                {figure.subtitle}
              </p>
            )}
          </div>

          <div className="flex items-center gap-1.5 shrink-0">
            <button
              type="button"
              disabled={loadError}
              onClick={() => setLightboxOpen(true)}
              title={t.assistant.expandFigure}
              className="inline-flex items-center gap-1 px-2 py-1 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface)] hover:border-blue-500 text-[11px] font-medium text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)] disabled:opacity-40 disabled:cursor-not-allowed transition cursor-pointer"
            >
              <Maximize2 className="w-3.5 h-3.5" />
              <span>{t.assistant.expandFigure}</span>
            </button>
            <a
              href={figure.url}
              download={downloadFilename}
              title={t.assistant.downloadPng}
              className="inline-flex items-center gap-1 px-2 py-1 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface)] hover:border-blue-500 text-[11px] font-medium text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)] transition cursor-pointer"
            >
              <Download className="w-3.5 h-3.5" />
              <span>PNG</span>
            </a>
          </div>
        </div>

        {/* Figure Body */}
        <div className="p-3.5">
          {loadError ? (
            <div className="rounded-lg border border-rose-200 dark:border-rose-900/60 bg-rose-50/60 dark:bg-rose-950/30 px-4 py-6 flex flex-col items-center justify-center gap-1.5 text-center">
              <AlertTriangle className="w-5 h-5 text-rose-500 dark:text-rose-400" />
              <div className="text-[12.5px] font-semibold text-rose-700 dark:text-rose-300">
                {t.assistant.figureLoadFailed}
              </div>
              <div className="text-[11px] font-mono text-[var(--pb-text-muted)] break-all max-w-full">
                {figure.url}
              </div>
            </div>
          ) : (
            <div className="bg-white rounded-lg border border-slate-200/80 dark:border-slate-700/60 p-2">
              <button
                type="button"
                onClick={() => setLightboxOpen(true)}
                title={t.assistant.expandFigure}
                className="group relative block w-full cursor-zoom-in focus:outline-none focus-visible:ring-2 focus-visible:ring-blue-500 rounded"
              >
                <img
                  src={figure.url}
                  alt={figure.title}
                  loading="lazy"
                  onError={() => setLoadError(true)}
                  className="w-full h-auto max-h-[520px] object-contain mx-auto block rounded transition-opacity group-hover:opacity-95"
                />
              </button>
            </div>
          )}
        </div>
      </div>

      {lightboxModal}
    </>
  );
};
