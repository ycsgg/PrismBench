import type { DockKind, NavView } from '../types/prism';
import type { AnalyticsSubTab } from '../views/AnalyticsView';
import { DOCK_ORDER } from '../data/dockMeta';

const VALID_VIEWS: ReadonlySet<NavView> = new Set([
  'overview',
  'catalog',
  'builder',
  'monitor',
  'analytics',
  'arena',
  'assistant',
]);

const VALID_DOCKS: ReadonlySet<DockKind> = new Set(DOCK_ORDER);

const VALID_ANALYTICS_TABS: ReadonlySet<AnalyticsSubTab> = new Set([
  'matrix',
  'trace',
  'diff',
]);

export interface AppUrlState {
  view: NavView;
  catalogDock?: DockKind;
  monitorJobId?: string | null;
  analyticsJobIds?: string[];
  analyticsSubTab?: AnalyticsSubTab;
  selectedTrialId?: string | null;
  arenaJobId?: string | null;
  assistantSessionId?: string | null;
}

/**
 * Parses `window.location.pathname` + `window.location.search` into initial app navigation state.
 * Unknown paths cleanly fall back to `overview`.
 */
export function parseUrlState(pathname: string, search: string): AppUrlState {
  const seg = pathname
    .replace(/^\/+|\/+$/g, '')
    .split('/')[0]
    ?.toLowerCase();

  const view: NavView =
    seg && VALID_VIEWS.has(seg as NavView) ? (seg as NavView) : 'overview';

  const params = new URLSearchParams(search);
  const out: AppUrlState = { view };

  if (view === 'catalog') {
    const dock = params.get('dock')?.trim().toLowerCase() as DockKind | undefined;
    if (dock && VALID_DOCKS.has(dock)) {
      out.catalogDock = dock;
    }
  } else if (view === 'monitor') {
    const job = params.get('job')?.trim();
    if (job) {
      out.monitorJobId = job;
    }
  } else if (view === 'analytics') {
    const jobsRaw = params.get('jobs')?.trim();
    const jobSingle = params.get('job')?.trim();
    const parsedJobs = jobsRaw
      ? Array.from(
          new Set(
            jobsRaw
              .split(',')
              .map((s) => s.trim())
              .filter(Boolean)
          )
        )
      : jobSingle
        ? [jobSingle]
        : [];
    if (parsedJobs.length > 0) {
      out.analyticsJobIds = parsedJobs;
    }

    const tab = params.get('tab')?.trim().toLowerCase() as AnalyticsSubTab | undefined;
    if (tab && VALID_ANALYTICS_TABS.has(tab)) {
      out.analyticsSubTab = tab;
    }

    const trial = params.get('trial')?.trim();
    if (trial) {
      out.selectedTrialId = trial;
    }
  } else if (view === 'arena') {
    const job = params.get('job')?.trim();
    if (job) {
      out.arenaJobId = job;
    }
  } else if (view === 'assistant') {
    const session = params.get('session')?.trim();
    if (session) {
      out.assistantSessionId = session;
    }
  }

  return out;
}

/**
 * Builds a clean History API URL (path + minimal query params) for the current app state.
 */
export function buildUrlFromState(state: AppUrlState): string {
  const basePath = `/${state.view}`;
  const params = new URLSearchParams();

  if (state.view === 'catalog') {
    if (state.catalogDock && state.catalogDock !== 'model') {
      params.set('dock', state.catalogDock);
    }
  } else if (state.view === 'monitor') {
    if (state.monitorJobId) {
      params.set('job', state.monitorJobId);
    }
  } else if (state.view === 'analytics') {
    const jobIds = (state.analyticsJobIds ?? []).filter(Boolean);
    if (jobIds.length > 1) {
      params.set('jobs', jobIds.join(','));
    } else if (jobIds.length === 1) {
      params.set('job', jobIds[0]);
    }
    if (state.analyticsSubTab && state.analyticsSubTab !== 'matrix') {
      params.set('tab', state.analyticsSubTab);
    }
    if (state.analyticsSubTab === 'trace' && state.selectedTrialId) {
      params.set('trial', state.selectedTrialId);
    }
  } else if (state.view === 'arena') {
    if (state.arenaJobId) {
      params.set('job', state.arenaJobId);
    }
  } else if (state.view === 'assistant') {
    if (state.assistantSessionId) {
      params.set('session', state.assistantSessionId);
    }
  }

  const qs = params.toString();
  return qs ? `${basePath}?${qs}` : basePath;
}
