import React, { createContext, useContext, useEffect, useState } from 'react';
import { zh, type I18nDict } from './zh';
import { en } from './en';
import { DOCK_META } from '../data/dockMeta';
import type { DockKind } from '../types/prism';
export { localizeWarning } from './warnings';

export type Locale = 'zh' | 'en';

interface I18nContextValue {
  locale: Locale;
  setLocale: (loc: Locale) => void;
  toggleLocale: () => void;
  t: I18nDict;
  dockLabel: (kind: DockKind) => string;
  dockShort: (kind: DockKind) => string;
  dockDesc: (kind: DockKind) => string;
}

const I18nContext = createContext<I18nContextValue | null>(null);

export const I18nProvider: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const [locale, setLocale] = useState<Locale>('zh');

  useEffect(() => {
    document.documentElement.lang = locale === 'zh' ? 'zh-CN' : 'en';
  }, [locale]);

  const t = locale === 'zh' ? zh : en;

  const value: I18nContextValue = {
    locale,
    setLocale,
    toggleLocale: () => setLocale((prev) => (prev === 'zh' ? 'en' : 'zh')),
    t,
    dockLabel: (kind) => (locale === 'zh' ? DOCK_META[kind].labelZh : DOCK_META[kind].labelEn),
    dockShort: (kind) => (locale === 'zh' ? DOCK_META[kind].shortZh : DOCK_META[kind].shortEn),
    dockDesc: (kind) => (locale === 'zh' ? DOCK_META[kind].descZh : DOCK_META[kind].descEn),
  };

  return <I18nContext.Provider value={value}>{children}</I18nContext.Provider>;
};

export function useI18n(): I18nContextValue {
  const ctx = useContext(I18nContext);
  if (!ctx) throw new Error('useI18n must be used inside I18nProvider');
  return ctx;
}
