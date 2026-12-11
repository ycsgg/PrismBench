import React from 'react';
import {
  Activity,
  BarChart3,
  Boxes,
  LayoutDashboard,
  Scale,
  Sparkles,
  Wrench,
} from 'lucide-react';
import type { NavView } from '../types/prism';
import { useI18n } from '../i18n';

interface SidebarProps {
  activeView: NavView;
  onNavigate: (view: NavView) => void;
  runningTrialsCount: number;
  totalAssetsCount: number;
}

const NAV_ICONS: Record<NavView, React.FC<{ className?: string }>> = {
  overview: LayoutDashboard,
  catalog: Boxes,
  builder: Wrench,
  monitor: Activity,
  analytics: BarChart3,
  arena: Scale,
  assistant: Sparkles,
};

const NAV_ORDER: NavView[] = [
  'overview',
  'catalog',
  'builder',
  'monitor',
  'analytics',
  'arena',
  'assistant',
];

export const Sidebar: React.FC<SidebarProps> = ({
  activeView,
  onNavigate,
  runningTrialsCount,
  totalAssetsCount,
}) => {
  const { t } = useI18n();

  return (
    <aside className="w-60 shrink-0 border-r border-[var(--pb-border)] bg-[var(--pb-surface)] flex flex-col justify-between select-none">
      <div>
        {/* Brand Header: ONLY Logo + PrismBench */}
        <div className="px-4 h-[58px] border-b border-[var(--pb-border)] flex items-center gap-3">
          <div className="w-9 h-9 rounded-lg bg-blue-600 flex items-center justify-center shrink-0">
            <svg viewBox="0 0 32 32" className="w-8 h-8" aria-hidden="true">
              {/* Subtle internal refracted beam */}
              <polygon
                points="9.7,16.25 18.9,14.4 20.6,17.5"
                fill="#ffffff"
                fillOpacity="0.22"
              />
              {/* Incoming light ray */}
              <line
                x1="2.8"
                y1="18.6"
                x2="9.7"
                y2="16.25"
                stroke="#ffffff"
                strokeOpacity="0.95"
                strokeWidth="1.55"
                strokeLinecap="round"
              />
              {/* Dispersed outgoing rays */}
              <line
                x1="18.9"
                y1="14.4"
                x2="29.0"
                y2="12.6"
                stroke="#ffffff"
                strokeWidth="1.45"
                strokeLinecap="round"
              />
              <line
                x1="19.7"
                y1="16.0"
                x2="29.2"
                y2="16.6"
                stroke="#bae6fd"
                strokeWidth="1.45"
                strokeLinecap="round"
              />
              <line
                x1="20.6"
                y1="17.5"
                x2="28.8"
                y2="20.6"
                stroke="#7dd3fc"
                strokeWidth="1.45"
                strokeLinecap="round"
              />
              {/* Crisp white prism */}
              <polygon
                points="14.8,7.2 23.6,22.8 6.0,22.8"
                fill="none"
                stroke="#ffffff"
                strokeWidth="2.15"
                strokeLinejoin="round"
              />
            </svg>
          </div>
          <div className="min-w-0">
            <div className="font-bold text-[16px] tracking-tight text-[var(--pb-text)]">
              {t.brand.name}
            </div>
          </div>
        </div>

        {/* Navigation */}
        <nav className="p-3 space-y-1">
          <div className="px-3 pt-1 pb-2 text-[11.5px] font-semibold text-[var(--pb-text-muted)]">
            {t.nav.sectionTitle}
          </div>
          {NAV_ORDER.map((id) => {
            const Icon = NAV_ICONS[id];
            const isActive = activeView === id;
            const label = t.nav[id].title;
            return (
              <button
                key={id}
                onClick={() => onNavigate(id)}
                className={`w-full flex items-center justify-between gap-2.5 px-3 py-2.5 rounded-lg text-left transition cursor-pointer ${
                  isActive
                    ? 'bg-blue-50 dark:bg-blue-950/60 text-blue-700 dark:text-blue-300 border border-blue-200 dark:border-blue-800 font-semibold'
                    : 'text-[var(--pb-text-secondary)] hover:bg-[var(--pb-surface-2)] hover:text-[var(--pb-text)] border border-transparent'
                }`}
              >
                <div className="flex items-center gap-2.5 min-w-0">
                  <Icon
                    className={`w-4 h-4 shrink-0 ${
                      isActive ? 'text-blue-600 dark:text-blue-400' : 'text-slate-400'
                    }`}
                  />
                  <span className="text-[13.5px] truncate">{label}</span>
                </div>
                {id === 'monitor' && runningTrialsCount > 0 && (
                  <span className="font-mono text-[11px] font-semibold px-2 py-0.5 rounded bg-blue-600 text-white tabular-nums">
                    {runningTrialsCount}
                  </span>
                )}
                {id === 'catalog' && (
                  <span className="font-mono text-[11px] px-1.5 py-0.5 rounded bg-slate-100 dark:bg-slate-800 text-[var(--pb-text-muted)] tabular-nums">
                    {totalAssetsCount}
                  </span>
                )}
              </button>
            );
          })}
        </nav>
      </div>
    </aside>
  );
};
