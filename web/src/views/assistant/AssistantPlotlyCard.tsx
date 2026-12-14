import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import type * as PlotlyTypes from 'plotly.js';
import {
  AlertTriangle,
  Download,
  FileJson,
  Loader2,
  Maximize2,
  RotateCcw,
  Sparkles,
  X,
} from 'lucide-react';
import type { AssistantFigure } from '../../types/prism';
import { useI18n } from '../../i18n';
import {
  buildPlotlyConfig,
  buildResetZoomUpdate,
  buildThemedPlotlyLayout,
  buildThemeRelayoutUpdate,
  parsePlotlySpec,
  sanitizePlotlyFilename,
  type PlotlyFigureSpec,
} from './plotlyTheme';

type PlotlyRuntime = typeof PlotlyTypes;

let plotlyLoaderPromise: Promise<PlotlyRuntime> | null = null;

function loadPlotly(): Promise<PlotlyRuntime> {
  if (!plotlyLoaderPromise) {
    plotlyLoaderPromise = import('plotly.js-cartesian-dist-min')
      .then((mod) => {
        const runtime =
          (mod as unknown as { default?: PlotlyRuntime }).default ??
          (mod as unknown as PlotlyRuntime);
        if (!runtime || typeof runtime.react !== 'function') {
          throw new Error('Invalid Plotly runtime export from plotly.js-cartesian-dist-min');
        }
        return runtime;
      })
      .catch((err) => {
        plotlyLoaderPromise = null;
        throw err;
      });
  }
  return plotlyLoaderPromise;
}

function useDocumentDarkMode(): boolean {
  const [isDark, setIsDark] = useState<boolean>(() =>
    typeof document !== 'undefined' ? document.documentElement.classList.contains('dark') : false
  );

  useEffect(() => {
    if (typeof document === 'undefined') return;
    const root = document.documentElement;
    const sync = () => {
      setIsDark(root.classList.contains('dark'));
    };
    sync();

    const observer = new MutationObserver(sync);
    observer.observe(root, { attributes: true, attributeFilter: ['class'] });
    return () => observer.disconnect();
  }, []);

  return isDark;
}

interface PlotlyPlotCanvasProps {
  spec: PlotlyFigureSpec;
  isDark: boolean;
  cardTitle?: string;
  height?: number;
  className?: string;
  plotElRef: React.MutableRefObject<HTMLDivElement | null>;
  plotlyRef: React.MutableRefObject<PlotlyRuntime | null>;
  onReadyChange?: (ready: boolean) => void;
  onRenderError?: (message: string) => void;
}

const PlotlyPlotCanvas: React.FC<PlotlyPlotCanvasProps> = ({
  spec,
  isDark,
  cardTitle,
  height,
  className,
  plotElRef,
  plotlyRef,
  onReadyChange,
  onRenderError,
}) => {
  const { t } = useI18n();
  const hostRef = useRef<HTMLDivElement | null>(null);
  const mountedRef = useRef(false);
  const isDarkRef = useRef(isDark);
  isDarkRef.current = isDark;

  const [rendering, setRendering] = useState(true);

  const setPlotNode = useCallback(
    (node: HTMLDivElement | null) => {
      hostRef.current = node;
      plotElRef.current = node;
    },
    [plotElRef]
  );

  // Initial render & spec updates (intentionally decoupled from `isDark` so theme toggles
  // use `Plotly.relayout` below without losing active zoom/pan state).
  useEffect(() => {
    const el = hostRef.current;
    if (!el) return;

    let cancelled = false;
    setRendering(true);
    onReadyChange?.(false);

    void loadPlotly()
      .then(async (Plotly) => {
        if (cancelled || !hostRef.current) return;
        plotlyRef.current = Plotly;

        const themedLayout = buildThemedPlotlyLayout(spec, isDarkRef.current, {
          cardTitle,
          height,
        });
        const config = buildPlotlyConfig(spec.config);

        await Plotly.react(hostRef.current, spec.data, themedLayout, config);
        if (cancelled || !hostRef.current) return;

        if (spec.frames && spec.frames.length > 0 && typeof Plotly.addFrames === 'function') {
          await Plotly.addFrames(hostRef.current, spec.frames);
          if (cancelled || !hostRef.current) return;
        }

        mountedRef.current = true;
        setRendering(false);
        onReadyChange?.(true);
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        setRendering(false);
        onReadyChange?.(false);
        const message = err instanceof Error ? err.message : String(err);
        onRenderError?.(message);
      });

    return () => {
      cancelled = true;
      mountedRef.current = false;
      onReadyChange?.(false);
      if (el && plotlyRef.current) {
        try {
          plotlyRef.current.purge(el);
        } catch {
          // ignore purge errors during teardown
        }
      }
    };
  }, [spec, cardTitle, height, plotlyRef, onReadyChange, onRenderError]);

  // Seamless Light <-> Dark re-theming without losing zoom/pan state
  useEffect(() => {
    const el = hostRef.current;
    const Plotly = plotlyRef.current;
    if (!mountedRef.current || !el || !Plotly) return;

    const patch = buildThemeRelayoutUpdate(spec, isDark);
    void Plotly.relayout(el, patch as Partial<PlotlyTypes.Layout>).catch(() => {
      // ignore transient relayout errors if plot is unmounting
    });
  }, [isDark, spec, plotlyRef]);

  // Responsive ResizeObserver calling Plotly.Plots.resize(el)
  useEffect(() => {
    const el = hostRef.current;
    if (!el || typeof ResizeObserver === 'undefined') return;

    let rafId: number | null = null;
    const observer = new ResizeObserver((entries) => {
      const entry = entries[0];
      if (!entry) return;
      const { width, height: boxHeight } = entry.contentRect;
      if (width <= 0 || boxHeight <= 0) return;
      if (!mountedRef.current || !plotlyRef.current || !hostRef.current) return;

      if (rafId !== null) {
        cancelAnimationFrame(rafId);
      }
      rafId = requestAnimationFrame(() => {
        rafId = null;
        if (mountedRef.current && plotlyRef.current && hostRef.current) {
          try {
            plotlyRef.current.Plots.resize(hostRef.current);
          } catch {
            // ignore resize errors during unmount
          }
        }
      });
    });

    observer.observe(el);
    return () => {
      observer.disconnect();
      if (rafId !== null) {
        cancelAnimationFrame(rafId);
      }
    };
  }, [plotlyRef]);

  const minHeight = height ?? 420;

  return (
    <div
      className={`pb-plotly-host relative w-full ${className ?? ''}`}
      style={{ minHeight: `${minHeight}px` }}
    >
      <div ref={setPlotNode} className="w-full h-full" />
      {rendering && (
        <div className="absolute inset-0 flex items-center justify-center bg-[var(--pb-surface)]/80 backdrop-blur-[1px] pointer-events-none">
          <div className="inline-flex items-center gap-2 px-3 py-1.5 rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)] text-[12px] text-[var(--pb-text-muted)] shadow-xs">
            <Loader2 className="w-3.5 h-3.5 animate-spin text-blue-600 dark:text-blue-400" />
            <span>{t.assistant.renderingPlotly}</span>
          </div>
        </div>
      )}
    </div>
  );
};

export interface AssistantPlotlyCardProps {
  figure?: AssistantFigure;
  spec?: PlotlyFigureSpec;
  title?: string;
  subtitle?: string;
  height?: number;
}

export const AssistantPlotlyCard: React.FC<AssistantPlotlyCardProps> = ({
  figure,
  spec: inlineSpec,
  title: titleProp,
  subtitle: subtitleProp,
  height: heightProp,
}) => {
  const { t } = useI18n();
  const isDark = useDocumentDarkMode();

  const [fetchedSpec, setFetchedSpec] = useState<PlotlyFigureSpec | null>(null);
  const [loadingSpec, setLoadingSpec] = useState<boolean>(!inlineSpec && Boolean(figure?.url));
  const [errorMsg, setErrorMsg] = useState<string | null>(null);
  const [retryToken, setRetryToken] = useState(0);
  const [lightboxOpen, setLightboxOpen] = useState(false);
  const [inlineReady, setInlineReady] = useState(false);
  const [modalReady, setModalReady] = useState(false);
  const [exportingPng, setExportingPng] = useState(false);

  const inlinePlotElRef = useRef<HTMLDivElement | null>(null);
  const inlinePlotlyRef = useRef<PlotlyRuntime | null>(null);
  const modalPlotElRef = useRef<HTMLDivElement | null>(null);
  const modalPlotlyRef = useRef<PlotlyRuntime | null>(null);

  const displayTitle = titleProp ?? figure?.title ?? 'Interactive Chart';
  const displaySubtitle = subtitleProp ?? figure?.subtitle;

  const resolvedHeight = useMemo(() => {
    if (heightProp && heightProp > 0) return heightProp;
    if (figure?.height && figure.height >= 240 && figure.height <= 680) {
      return figure.height;
    }
    return 420;
  }, [heightProp, figure?.height]);

  const [modalHeight, setModalHeight] = useState<number>(() =>
    typeof window !== 'undefined' ? Math.max(460, Math.round(window.innerHeight * 0.72)) : 620
  );

  useEffect(() => {
    if (!lightboxOpen || typeof window === 'undefined') return;
    const handleResize = () => {
      setModalHeight(Math.max(440, Math.round(window.innerHeight * 0.72)));
    };
    handleResize();
    window.addEventListener('resize', handleResize);
    return () => window.removeEventListener('resize', handleResize);
  }, [lightboxOpen]);

  // Fetch Plotly JSON when `figure.url` is provided without inline `spec`
  useEffect(() => {
    if (inlineSpec) {
      setFetchedSpec(null);
      setLoadingSpec(false);
      setErrorMsg(null);
      return;
    }

    if (!figure?.url) {
      setFetchedSpec(null);
      setLoadingSpec(false);
      setErrorMsg('No Plotly figure URL or inline spec provided');
      return;
    }

    const controller = new AbortController();
    setLoadingSpec(true);
    setErrorMsg(null);

    void fetch(figure.url, {
      signal: controller.signal,
      headers: {
        Accept: 'application/vnd.plotly.v1+json, application/json',
      },
    })
      .then(async (res) => {
        if (!res.ok) {
          throw new Error(`HTTP ${res.status} ${res.statusText}`);
        }
        const raw: unknown = await res.json();
        return parsePlotlySpec(raw);
      })
      .then((parsed) => {
        if (!controller.signal.aborted) {
          setFetchedSpec(parsed);
          setLoadingSpec(false);
        }
      })
      .catch((err: unknown) => {
        if (controller.signal.aborted) return;
        setFetchedSpec(null);
        setLoadingSpec(false);
        setErrorMsg(err instanceof Error ? err.message : String(err));
      });

    return () => controller.abort();
  }, [figure?.url, inlineSpec, retryToken]);

  // Close lightbox on Escape key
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

  const activeSpec = inlineSpec ?? fetchedSpec;

  const handleResetZoom = useCallback(
    (target: 'inline' | 'modal') => {
      if (!activeSpec) return;
      const el = target === 'modal' ? modalPlotElRef.current : inlinePlotElRef.current;
      const Plotly = target === 'modal' ? modalPlotlyRef.current : inlinePlotlyRef.current;
      if (!el || !Plotly) return;
      const patch = buildResetZoomUpdate(activeSpec);
      void Plotly.relayout(el, patch as Partial<PlotlyTypes.Layout>);
    },
    [activeSpec]
  );

  const handleDownloadPng = useCallback(
    async (target: 'inline' | 'modal') => {
      const el = target === 'modal' ? modalPlotElRef.current : inlinePlotElRef.current;
      const Plotly = target === 'modal' ? modalPlotlyRef.current : inlinePlotlyRef.current;
      if (!el || !Plotly) return;

      setExportingPng(true);
      try {
        const rect = el.getBoundingClientRect();
        const width = Math.max(Math.round(rect.width), 800);
        const height = Math.max(Math.round(rect.height), 450);
        await Plotly.downloadImage(el, {
          format: 'png',
          scale: 2,
          width,
          height,
          filename: sanitizePlotlyFilename(displayTitle),
        });
      } finally {
        setExportingPng(false);
      }
    },
    [displayTitle]
  );

  const handleDownloadJson = useCallback(() => {
    if (!activeSpec || typeof document === 'undefined') return;
    const payload = JSON.stringify(activeSpec, null, 2);
    const blob = new Blob([payload], {
      type: 'application/vnd.plotly.v1+json;charset=utf-8',
    });
    const url = URL.createObjectURL(blob);
    const link = document.createElement('a');
    link.href = url;
    link.download = `${sanitizePlotlyFilename(displayTitle)}.plotly.json`;
    document.body.appendChild(link);
    link.click();
    document.body.removeChild(link);
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }, [activeSpec, displayTitle]);

  const handleRenderError = useCallback((message: string) => {
    setErrorMsg(message);
  }, []);

  const actionBtnClass =
    'inline-flex items-center gap-1 px-2 py-1 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface)] hover:border-blue-500 text-[11px] font-medium text-[var(--pb-text-secondary)] hover:text-[var(--pb-text)] disabled:opacity-40 disabled:cursor-not-allowed transition cursor-pointer';

  const lightboxModal =
    lightboxOpen && activeSpec && !errorMsg && typeof document !== 'undefined'
      ? createPortal(
          <div
            role="dialog"
            aria-modal="true"
            aria-label={displayTitle}
            onClick={() => setLightboxOpen(false)}
            className="fixed inset-0 z-50 bg-slate-950/80 backdrop-blur-xs flex items-center justify-center p-4 sm:p-6"
          >
            <div
              onClick={(e) => e.stopPropagation()}
              className="w-[94vw] max-w-[1440px] max-h-[92vh] flex flex-col rounded-xl border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] shadow-2xl overflow-hidden"
            >
              {/* Lightbox Header */}
              <div className="px-4 py-3 border-b border-[var(--pb-border)] bg-[var(--pb-surface-2)]/80 flex flex-wrap items-start justify-between gap-3">
                <div className="min-w-0 space-y-0.5">
                  <div className="flex items-center gap-2 flex-wrap">
                    <span className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-cyan-100/90 dark:bg-cyan-950/80 text-cyan-800 dark:text-cyan-300 border border-cyan-200/80 dark:border-cyan-800/60 font-mono text-[10px] font-bold tracking-wide shrink-0">
                      <Sparkles className="w-3 h-3" />
                      {t.assistant.plotlyBadge}
                    </span>
                    <h4 className="text-[14px] font-bold text-[var(--pb-text)] leading-snug">
                      {displayTitle}
                    </h4>
                  </div>
                  {displaySubtitle && (
                    <p className="text-[12px] text-[var(--pb-text-muted)] leading-snug">
                      {displaySubtitle}
                    </p>
                  )}
                </div>

                <div className="flex items-center gap-1.5 flex-wrap shrink-0">
                  <button
                    type="button"
                    disabled={!modalReady}
                    onClick={() => handleResetZoom('modal')}
                    title={t.assistant.plotlyResetZoom}
                    className={actionBtnClass}
                  >
                    <RotateCcw className="w-3.5 h-3.5" />
                    <span>{t.assistant.plotlyResetZoom}</span>
                  </button>
                  <button
                    type="button"
                    disabled={!modalReady || exportingPng}
                    onClick={() => void handleDownloadPng('modal')}
                    title={t.assistant.downloadPng}
                    className={actionBtnClass}
                  >
                    <Download className="w-3.5 h-3.5" />
                    <span>PNG</span>
                  </button>
                  <button
                    type="button"
                    onClick={handleDownloadJson}
                    title={t.assistant.plotlyDownloadJson}
                    className={actionBtnClass}
                  >
                    <FileJson className="w-3.5 h-3.5" />
                    <span>JSON</span>
                  </button>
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

              {/* Lightbox Interactive Plotly Body */}
              <div className="p-4 flex-1 overflow-auto bg-[var(--pb-surface)]">
                <PlotlyPlotCanvas
                  spec={activeSpec}
                  isDark={isDark}
                  cardTitle={displayTitle}
                  height={modalHeight}
                  plotElRef={modalPlotElRef}
                  plotlyRef={modalPlotlyRef}
                  onReadyChange={setModalReady}
                  onRenderError={handleRenderError}
                />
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
              <span className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-cyan-100/90 dark:bg-cyan-950/80 text-cyan-800 dark:text-cyan-300 border border-cyan-200/80 dark:border-cyan-800/60 font-mono text-[10px] font-bold tracking-wide shrink-0">
                <Sparkles className="w-3 h-3" />
                {t.assistant.plotlyBadge}
              </span>
              <h4 className="text-[13.5px] font-bold text-[var(--pb-text)] leading-snug">
                {displayTitle}
              </h4>
            </div>
            {displaySubtitle && (
              <p className="text-[11.5px] text-[var(--pb-text-muted)] leading-snug">
                {displaySubtitle}
              </p>
            )}
          </div>

          <div className="flex items-center gap-1.5 flex-wrap shrink-0">
            <button
              type="button"
              disabled={!inlineReady || Boolean(errorMsg)}
              onClick={() => handleResetZoom('inline')}
              title={t.assistant.plotlyResetZoom}
              className={actionBtnClass}
            >
              <RotateCcw className="w-3.5 h-3.5" />
              <span className="hidden sm:inline">{t.assistant.plotlyResetZoom}</span>
            </button>
            <button
              type="button"
              disabled={!activeSpec || Boolean(errorMsg)}
              onClick={() => setLightboxOpen(true)}
              title={t.assistant.expandFigure}
              className={actionBtnClass}
            >
              <Maximize2 className="w-3.5 h-3.5" />
              <span>{t.assistant.expandFigure}</span>
            </button>
            <button
              type="button"
              disabled={!inlineReady || Boolean(errorMsg) || exportingPng}
              onClick={() => void handleDownloadPng('inline')}
              title={t.assistant.downloadPng}
              className={actionBtnClass}
            >
              <Download className="w-3.5 h-3.5" />
              <span>PNG</span>
            </button>
            <button
              type="button"
              disabled={!activeSpec || Boolean(errorMsg)}
              onClick={handleDownloadJson}
              title={t.assistant.plotlyDownloadJson}
              className={actionBtnClass}
            >
              <FileJson className="w-3.5 h-3.5" />
              <span>JSON</span>
            </button>
          </div>
        </div>

        {/* Interactive Chart Body */}
        <div className="p-3">
          {errorMsg ? (
            <div className="rounded-lg border border-rose-200 dark:border-rose-900/60 bg-rose-50/60 dark:bg-rose-950/30 px-4 py-6 flex flex-col items-center justify-center gap-2 text-center">
              <AlertTriangle className="w-5 h-5 text-rose-500 dark:text-rose-400" />
              <div className="text-[12.5px] font-semibold text-rose-700 dark:text-rose-300">
                {t.assistant.plotlyLoadFailed}
              </div>
              <div className="text-[11px] font-mono text-[var(--pb-text-muted)] break-all max-w-full">
                {errorMsg}
              </div>
              {figure?.url && !inlineSpec && (
                <button
                  type="button"
                  onClick={() => setRetryToken((n) => n + 1)}
                  className="mt-1 inline-flex items-center gap-1.5 px-3 py-1 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface)] hover:border-blue-500 text-[11.5px] font-medium text-[var(--pb-text)] transition cursor-pointer"
                >
                  <RotateCcw className="w-3.5 h-3.5" />
                  <span>{t.assistant.plotlyRetry}</span>
                </button>
              )}
            </div>
          ) : loadingSpec || !activeSpec ? (
            <div
              className="rounded-lg border border-[var(--pb-border)] bg-[var(--pb-surface-2)]/50 flex flex-col items-center justify-center gap-2 text-[var(--pb-text-muted)]"
              style={{ minHeight: `${resolvedHeight}px` }}
            >
              <Loader2 className="w-5 h-5 animate-spin text-blue-600 dark:text-blue-400" />
              <span className="text-[12px] font-medium">{t.assistant.plotlyLoading}</span>
            </div>
          ) : (
            <div className="rounded-lg border border-[var(--pb-border)]/70 bg-[var(--pb-surface)] overflow-hidden">
              <PlotlyPlotCanvas
                spec={activeSpec}
                isDark={isDark}
                cardTitle={displayTitle}
                height={resolvedHeight}
                plotElRef={inlinePlotElRef}
                plotlyRef={inlinePlotlyRef}
                onReadyChange={setInlineReady}
                onRenderError={handleRenderError}
              />
            </div>
          )}
        </div>
      </div>

      {lightboxModal}
    </>
  );
};

export default AssistantPlotlyCard;
