import type { AssetEnvelope } from '../types/prism';

export type BenchmarkGroupId =
  | 'swe'
  | 'security'
  | 'ui'
  | 'famous'
  | 'hard'
  | 'examples';

export interface BenchmarkGroup {
  id: BenchmarkGroupId;
  labelZh: string;
  labelEn: string;
  shortZh: string;
  shortEn: string;
  assetIds: string[];
}

export interface TagCount {
  tag: string;
  count: number;
}

function normalizedTags(asset: AssetEnvelope): string[] {
  return (asset.tags ?? []).map((t) => t.trim().toLowerCase()).filter(Boolean);
}

export function deriveBenchmarkGroups(assets: AssetEnvelope[]): BenchmarkGroup[] {
  const swe: string[] = [];
  const security: string[] = [];
  const ui: string[] = [];
  const famous: string[] = [];
  const hard: string[] = [];
  const examples: string[] = [];

  for (const a of assets) {
    const id = a.id.toLowerCase();
    const tags = normalizedTags(a);
    const isExamplePath = (a.source_path ?? '').toLowerCase().includes('examples/');

    const isSwe = id.startsWith('swe-') || (!isExamplePath && tags.includes('swe'));
    const isSec = id.startsWith('sec-') || (!isExamplePath && tags.includes('security'));
    const isUi =
      id.startsWith('ui-') ||
      (!isExamplePath && (tags.includes('arena') || tags.includes('ui')));
    const isFamous = id.startsWith('bench-') || tags.includes('famous-benchmark');
    const isHard = tags.includes('hard') || id.includes('-hard-');

    if (isSwe) swe.push(a.id);
    if (isSec) security.push(a.id);
    if (isUi) ui.push(a.id);
    if (isFamous) famous.push(a.id);
    if (isHard) hard.push(a.id);

    if (isExamplePath || (!isSwe && !isSec && !isUi && !isFamous)) {
      examples.push(a.id);
    }
  }

  const all: BenchmarkGroup[] = [
    {
      id: 'swe',
      labelZh: '软件工程与调试',
      labelEn: 'SWE Debugging',
      shortZh: '软件工程',
      shortEn: 'SWE',
      assetIds: swe,
    },
    {
      id: 'security',
      labelZh: '安全逆向与密码',
      labelEn: 'Security & Crypto',
      shortZh: '安全逆向',
      shortEn: 'Security',
      assetIds: security,
    },
    {
      id: 'ui',
      labelZh: '前端 UI 与主观盲评',
      labelEn: 'UI & Blind Arena',
      shortZh: 'UI 盲评',
      shortEn: 'UI Arena',
      assetIds: ui,
    },
    {
      id: 'famous',
      labelZh: '知名基准代表题',
      labelEn: 'Famous Benchmarks',
      shortZh: '知名基准',
      shortEn: 'Famous',
      assetIds: famous,
    },
    {
      id: 'hard',
      labelZh: '高难度挑战题',
      labelEn: 'Hard Challenges',
      shortZh: '全部难题',
      shortEn: 'Hard',
      assetIds: hard,
    },
    {
      id: 'examples',
      labelZh: '内置示例题',
      labelEn: 'Built-in Examples',
      shortZh: '示例题',
      shortEn: 'Examples',
      assetIds: examples,
    },
  ];

  return all.filter((g) => g.assetIds.length > 0);
}

export function extractTagCounts(assets: AssetEnvelope[]): TagCount[] {
  const counts = new Map<string, number>();
  for (const a of assets) {
    for (const raw of a.tags ?? []) {
      const tag = raw.trim();
      if (!tag) continue;
      counts.set(tag, (counts.get(tag) ?? 0) + 1);
    }
  }
  return Array.from(counts.entries())
    .map(([tag, count]) => ({ tag, count }))
    .sort((a, b) => b.count - a.count || a.tag.localeCompare(b.tag));
}

export function filterAssets(
  assets: AssetEnvelope[],
  opts: {
    query: string;
    activeTag: string | null;
    activeGroupAssetIds?: Set<string> | null;
  }
): AssetEnvelope[] {
  const q = opts.query.trim().toLowerCase();
  const activeTagLower = opts.activeTag?.trim().toLowerCase() ?? null;

  return assets.filter((a) => {
    if (opts.activeGroupAssetIds && !opts.activeGroupAssetIds.has(a.id)) {
      return false;
    }
    if (activeTagLower) {
      const tags = normalizedTags(a);
      if (!tags.includes(activeTagLower)) return false;
    }
    if (q) {
      const haystack = [
        a.id,
        a.name,
        a.description ?? '',
        ...(a.tags ?? []),
      ]
        .join(' ')
        .toLowerCase();
      if (!haystack.includes(q)) return false;
    }
    return true;
  });
}
