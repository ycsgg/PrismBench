import React from 'react';
import { Activity, Languages, Moon, Sun } from 'lucide-react';
import type { NavView, ThemeMode } from '../types/prism';
import { useI18n } from '../i18n';

interface TopBarProps {
  activeView: NavView;
  theme: ThemeMode;
  onToggleTheme: () => void;
  runningTrialsCount: number;
  onNavigate: (view: NavView) => void;
}

export const TopBar: React.FC<TopBarProps> = ({
  activeView,
  theme,
  onToggleTheme,
  runningTrialsCount,
  onNavigate,
}) => {
  const { locale, toggleLocale, t } = useI18n();
  const meta = t.nav[activeView];

  return (
    <header className="sticky top-0 z-30 border-b border-[var(--pb-border)] bg-[var(--pb-surface)]">
      <div className="h-[2px] w-full bg-blue-600" />

      <div className="px-6 h-14 flex items-center justify-between gap-4">
        <div className="min-w-0">
          <h1 className="text-[16px] font-bold tracking-tight text-[var(--pb-text)] truncate">
            {meta.title}
          </h1>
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
            aria-label="Toggle color theme"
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
