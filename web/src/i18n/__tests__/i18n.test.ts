import { describe, expect, it } from 'vitest';
import { en } from '../en';
import { zh } from '../zh';
import { localizeWarning } from '../warnings';

function collectLeafPaths(obj: unknown, prefix = ''): Map<string, string> {
  const result = new Map<string, string>();
  if (obj === null || typeof obj !== 'object' || Array.isArray(obj)) {
    result.set(prefix, Array.isArray(obj) ? 'array' : typeof obj);
    return result;
  }
  for (const [key, val] of Object.entries(obj as Record<string, unknown>)) {
    const path = prefix ? `${prefix}.${key}` : key;
    if (val !== null && typeof val === 'object' && !Array.isArray(val)) {
      for (const [subPath, subType] of collectLeafPaths(val, path)) {
        result.set(subPath, subType);
      }
    } else {
      result.set(path, Array.isArray(val) ? 'array' : typeof val);
    }
  }
  return result;
}

describe('i18n en/zh dictionary parity', () => {
  it('has identical recursive key sets and leaf value types between en and zh', () => {
    const enLeaves = collectLeafPaths(en);
    const zhLeaves = collectLeafPaths(zh);

    const enKeys = Array.from(enLeaves.keys()).sort();
    const zhKeys = Array.from(zhLeaves.keys()).sort();

    const missingInEn = zhKeys.filter((k) => !enLeaves.has(k));
    const missingInZh = enKeys.filter((k) => !zhLeaves.has(k));

    expect(missingInEn).toEqual([]);
    expect(missingInZh).toEqual([]);
    expect(enKeys).toEqual(zhKeys);

    const typeMismatches: string[] = [];
    for (const key of enKeys) {
      if (enLeaves.get(key) !== zhLeaves.get(key)) {
        typeMismatches.push(`${key}: en=${enLeaves.get(key)} vs zh=${zhLeaves.get(key)}`);
      }
    }
    expect(typeMismatches).toEqual([]);
    expect(enKeys.length).toBeGreaterThan(50);
  });
});

describe('localizeWarning', () => {
  it('translates privileged sidecar and budget warnings to Chinese', () => {
    const priv =
      'WARNING: benchmark "argus-061-26" enables privileged: true on sidecar service(s) [inner-host] via [benchpod] allow_privileged = true. Compromising a privileged sidecar can lead to host container escape — run at your own risk on dedicated/isolated hosts only.';
    const zhPriv = localizeWarning(priv, 'zh');
    expect(zhPriv).toContain('argus-061-26');
    expect(zhPriv).toContain('inner-host');
    expect(zhPriv).toContain('容器逃逸');
    expect(localizeWarning(priv, 'en')).toBe(priv);

    const budget =
      'budget.max_cost / max_cost_usd not set; estimated ceiling assumes 1.00/trial';
    const zhBudget = localizeWarning(budget, 'zh');
    expect(zhBudget).toContain('未设置单试验费用上限');
    expect(zhBudget).toContain('1.00');
    expect(localizeWarning(budget, 'en')).toBe(budget);
  });

  it('translates local Chinese preview warnings to English', () => {
    const zhWarn = '互斥层 "model" 至少需要选择 1 个模型才能编译试验。';
    expect(localizeWarning(zhWarn, 'en')).toBe(
      'Exclusive layer "model" requires at least 1 selected model to compile trials.'
    );
    expect(localizeWarning(zhWarn, 'zh')).toBe(zhWarn);
  });
});
