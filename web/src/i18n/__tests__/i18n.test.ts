import { describe, expect, it } from 'vitest';
import { en } from '../en';
import { zh } from '../zh';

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
