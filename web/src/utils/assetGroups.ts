import type { AssetEnvelope } from '../types/prism';

export interface TagCount {
  tag: string;
  count: number;
}

function normalizedTags(asset: AssetEnvelope): string[] {
  return (asset.tags ?? []).map((t) => t.trim().toLowerCase()).filter(Boolean);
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
