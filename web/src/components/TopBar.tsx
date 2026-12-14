import React from 'react';
import { Activity, Languages, Moon, RefreshCw, Sun, Upload } from 'lucide-react';
import type { DockKind, NavView, ThemeMode } from '../types/prism';
import { useI18n } from '../i18n';

export interface CatalogTopBarActions {
  activeDock: DockKind;
  onOpenUpload: () => void;
  onSyncAssets: () => void;
  syncingAssets: boolean;
  syncNotice: string | null;
}

interface TopBarProps {
  activeView: NavView;
  theme: ThemeMode;
  onToggleTheme: () => void;
  runningTrialsCount: number;
  onNavigate: (view: NavView) => void;
  catalogActions?: CatalogTopBarActions;
}

export const TopBar: React.FC<TopBarProps> = ({
  activeView,
  theme,
  onToggleTheme,
  runningTrialsCount,
  onNavigate,
  catalogActions,
}) => {
  const { locale, toggleLocale, t } = useI18n();
  const meta = t.nav[activeView];

  return (
    <header className="sticky top-0 z-30 border-b border-[var(--pb-border)] bg-[var(--pb-surface)]">
      <div className="h-[2px] w-full bg-blue-600" />

      <div className="px-6 h-14 flex items-center justify-between gap-4">
        <div className="min-w-0 flex items-center gap-3">
          <h1 className="text-[16px] font-bold tracking-tight text-[var(--pb-text)] truncate shrink-0">
            {meta.title}
          </h1>

          {activeView === 'catalog' && catalogActions && (
            <div className="flex items-center gap-2 shrink-0">
              <button
                type="button"
                onClick={catalogActions.onOpenUpload}
                className={`inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-md text-[12px] font-semibold whitespace-nowrap transition cursor-pointer ${
                  catalogActions.activeDock === 'benchmark'
                    ? 'bg-sky-600 hover:bg-sky-700 text-white'
                    : 'border border-blue-200 dark:border-blue-800 bg-blue-50 dark:bg-blue-950/50 hover:bg-blue-100 text-blue-700 dark:text-blue-300'
                }`}
              >
                <Upload className="w-3.5 h-3.5" />
                <span>{t.assetUpload.btnUpload}</span>
              </button>
              <button
                type="button"
                disabled={catalogActions.syncingAssets}
                onClick={catalogActions.onSyncAssets}
                className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-md border border-[var(--pb-border-strong)] bg-[var(--pb-surface-2)] hover:border-blue-500 hover:text-blue-700 dark:hover:text-blue-400 disabled:opacity-50 text-[12px] font-semibold whitespace-nowrap text-[var(--pb-text-secondary)] transition cursor-pointer"
              >
                <RefreshCw className={`w-3.5 h-3.5 ${catalogActions.syncingAssets ? 'animate-spin' : ''}`} />
                <span>
                  {catalogActions.syncingAssets ? t.catalog.syncingAssets : t.catalog.btnSyncAssets}
                </span>
              </button>
              {catalogActions.syncNotice && (
                <span className="font-mono text-[11px] font-semibold px-2 py-1 rounded-md bg-emerald-50 dark:bg-emerald-950/60 border border-emerald-200 dark:border-emerald-800 text-emerald-700 dark:text-emerald-300 whitespace-nowrap">
                  {catalogActions.syncNotice}
                </span>
              )}
            </div>
          )}
        </div>

        <div className="flex items-center gap-2.5 shrink-0">
          {/* Running Trials Live Indicator */}
          <button
            onClick={() => onNavigate('monitor')}
            className="hidden sm:inline-flex items-center gap-2 px-3 py-1.5 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface-2)] hover:border-blue-400 transition text-xs cursor-pointer"
          >
            <span
              className={`w-2 h-2 rounded-full ${
                runningTrialsCount > 0 ? 'bg-blue-600' : 'bg-emerald-600'
              }`}
            />
            <Activity className="w-3.5 h-3.5 text-blue-600 dark:text-blue-400" />
            <span className="font-mono text-[12px] font-medium tabular-nums text-[var(--pb-text)]">
              {runningTrialsCount > 0
                ? `${runningTrialsCount} ${t.topbar.running}`
                : t.topbar.idle}
            </span>
          </button>

          {/* Language Toggle: 中文 / EN */}
          <button
            onClick={toggleLocale}
            className="inline-flex items-center gap-1.5 px-2.5 py-1.5 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface-2)] hover:border-blue-400 text-[12px] font-semibold text-[var(--pb-text)] transition cursor-pointer"
            title="Switch Language / 切换语言"
          >
            <Languages className="w-3.5 h-3.5 text-blue-600 dark:text-blue-400" />
            <span>{locale === 'zh' ? '中文 / EN' : 'EN / 中文'}</span>
          </button>

          {/* Light / Dark Mode Toggle */}
          <button
            onClick={onToggleTheme}
            aria-label={t.topbar.toggleThemeAria}
            className="inline-flex items-center justify-center w-9 h-9 rounded-md border border-[var(--pb-border)] bg-[var(--pb-surface-2)] hover:border-blue-400 text-[var(--pb-text-muted)] hover:text-[var(--pb-text)] transition cursor-pointer"
            title={theme === 'dark' ? t.topbar.switchToLight : t.topbar.switchToDark}
          >
            {theme === 'dark' ? (
              <Sun className="w-4 h-4 text-amber-400" />
            ) : (
              <Moon className="w-4 h-4 text-slate-600" />
            )}
          </button>
        </div>
      </div>
    </header>
  );
};
