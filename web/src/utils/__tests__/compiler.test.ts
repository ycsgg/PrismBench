import { describe, expect, it } from 'vitest';
import yaml from 'js-yaml';
import type { AssetEnvelope, DockKind, ExperimentConfig } from '../../types/prism';
import {
  compileExperimentMatrix,
  generateExperimentYaml,
  getDeclaredModelSlots,
  inferExperimentCurrency,
  isBySlotActive,
  serializeExperimentYaml,
} from '../compiler';
import { mergeRemoteCompileIntoLock } from '../../hooks/useDebouncedCompile';
import type { RemoteCompileResult } from '../apiClient';

function makeCatalog(): Record<DockKind, AssetEnvelope[]> {
  return {
    model: [
      {
        id: 'claude-sonnet',
        kind: 'model',
        name: 'Claude Sonnet',
        sha256: 'sha256:model-sonnet',
        spec: {
          upstream_model: 'claude-sonnet-4-5',
          base_url: 'https://api.example.com',
          api_key_env: 'ANTHROPIC_API_KEY',
          pricing: { currency: 'CNY', per_tokens: 1_000_000, input: 20, output: 100 },
        },
      },
      {
        id: 'haiku-fast',
        kind: 'model',
        name: 'Haiku Fast',
        sha256: 'sha256:model-haiku',
        spec: {
          upstream_model: 'claude-haiku-4-5',
          pricing: { currency: 'USD', per_tokens: 1_000_000, input: 1, output: 5 },
        },
      },
    ],
    harness: [
      {
        id: 'claude-code',
        kind: 'harness',
        name: 'Claude Code',
        tags: ['blackbox'],
        sha256: 'sha256:harness-cc',
        spec: {
          model_binding: {
            model_env: 'ANTHROPIC_MODEL',
            model_slots: {
              primary: { label: 'Primary', env: 'ANTHROPIC_MODEL', required: true },
              small_fast: { label: 'Fast', env: 'ANTHROPIC_SMALL_FAST_MODEL', required: false },
            },
          },
        },
      },
    ],
    prompt: [
      {
        id: 'p-replace',
        kind: 'prompt',
        name: 'Replace Prompt',
        sha256: 'sha256:prompt-replace',
        spec: { strategy: 'replace' },
      },
      {
        id: 'p-append',
        kind: 'prompt',
        name: 'Append Prompt',
        sha256: 'sha256:prompt-append',
        spec: { strategy: 'append' },
      },
    ],
    context: [
      { id: 'ctx-repo', kind: 'context', name: 'Repo Context', sha256: 'sha256:ctx-repo' },
    ],
    toolset: [
      { id: 'ts-core', kind: 'toolset', name: 'Core Tools', sha256: 'sha256:ts-core' },
      { id: 'ts-web', kind: 'toolset', name: 'Web Tools', sha256: 'sha256:ts-web' },
    ],
    mcp: [
      { id: 'mcp-fs', kind: 'mcp', name: 'FS MCP', sha256: 'sha256:mcp-fs' },
    ],
    net_profile: [
      {
        id: 'net-filtered',
        kind: 'net_profile',
        name: 'Filtered Egress',
        sha256: 'sha256:net-filtered',
        spec: { mode: 'filtered_egress' },
      },
      {
        id: 'net-offline',
        kind: 'net_profile',
        name: 'Offline',
        sha256: 'sha256:net-offline',
        spec: { mode: 'offline' },
      },
    ],
    benchmark: [
      { id: 'task-1', kind: 'benchmark', name: 'Task 1', sha256: 'sha256:bench-1' },
      { id: 'task-2', kind: 'benchmark', name: 'Task 2', sha256: 'sha256:bench-2' },
    ],
  };
}

function makeBaseConfig(): ExperimentConfig {
  return {
    version: '0.2',
    name: 'ablation-test',
    description: 'Unit test spec',
    repeats: 2,
    concurrency: 3,
    budget: {
      max_turns: 40,
      max_tokens: 200_000,
      max_cost: 2.5,
      wall_timeout_sec: 900,
      token_accounting: 'billable',
    },
    job_budget: {
      total_max_tokens: 2_000_000,
      total_max_cost: 25,
    },
    resources: {
      memory_mb: 4096,
      cpus: 2,
      pids_limit: 256,
    },
    preemption: {
      time_slice_sec: 120,
      max_paused_memory_mb: 8192,
      resume_grace_sec: 15,
      auto_retry_errors: true,
      max_error_retries: 2,
    },
    model_mode: 'uniform',
    sweep: {
      model: ['claude-sonnet'],
      harness: ['claude-code'],
      net_profile: ['net-offline'],
      benchmark: ['task-1', 'task-2'],
    },
    compose: {
      toolset: {
        mode: 'mount_ablate',
        mount: ['ts-core'],
        ablate: ['ts-web'],
        variants: [],
      },
      mcp: {
        mode: 'variants',
        mount: [],
        ablate: [],
        variants: [
          { id: 'v1', name: 'no-mcp', items: [] },
          { id: 'v2', name: 'with-fs', items: ['mcp-fs'] },
        ],
      },
      context: { mode: 'mount_ablate', mount: [], ablate: [], variants: [] },
      prompt: { mode: 'mount_ablate', mount: ['p-append'], ablate: [], variants: [] },
    },
    exclude: [{ benchmark: 'task-2', toolset: 'ts-web' }],
  };
}

describe('compiler YAML serialization', () => {
  it('serializes sweep, compose (mount/ablate & variants), budget, resources, preemption, and exclude', () => {
    const catalog = makeCatalog();
    const cfg = makeBaseConfig();
    const text = serializeExperimentYaml(cfg, catalog);
    expect(generateExperimentYaml(cfg, catalog)).toBe(text);

    const parsed = yaml.load(text) as Record<string, unknown>;
    expect(parsed.version).toBe('0.2');
    expect(parsed.name).toBe('ablation-test');
    expect(parsed.description).toBe('Unit test spec');
    expect(parsed.repeats).toBe(2);
    expect(parsed.concurrency).toBe(3);

    expect(parsed.sweep).toEqual({
      model: ['claude-sonnet'],
      harness: ['claude-code'],
      net_profile: ['net-offline'],
      benchmark: ['task-1', 'task-2'],
    });
    expect(parsed.model_slots).toBeUndefined();

    expect(parsed.compose).toEqual({
      toolset: { mount: ['ts-core'], ablate: ['ts-web'] },
      mcp: {
        variants: [
          { name: 'no-mcp', items: [] },
          { name: 'with-fs', items: ['mcp-fs'] },
        ],
      },
      prompt: { mount: ['p-append'] },
    });

    expect(parsed.budget).toEqual({
      max_turns: 40,
      max_tokens: 200_000,
      max_cost: 2.5,
      max_cost_usd: 2.5,
      wall_timeout_sec: 900,
      token_accounting: 'billable',
    });
    expect(parsed.trial_budget).toEqual(parsed.budget);
    expect(parsed.job_budget).toEqual({
      total_max_tokens: 2_000_000,
      total_max_cost: 25,
    });
    expect(parsed.resources).toEqual({
      memory_mb: 4096,
      cpus: 2,
      pids_limit: 256,
    });
    expect(parsed.preemption).toEqual({
      time_slice_sec: 120,
      max_paused_memory_mb: 8192,
      resume_grace_sec: 15,
      auto_retry_errors: true,
      max_error_retries: 2,
    });
    expect(parsed.exclude).toEqual([{ benchmark: 'task-2', toolset: 'ts-web' }]);
  });

  it('serializes model_slots in by_slot mode and omits sweep.model', () => {
    const catalog = makeCatalog();
    const cfg = makeBaseConfig();
    cfg.model_mode = 'by_slot';
    cfg.model_slots = {
      primary: ['claude-sonnet'],
      small_fast: ['haiku-fast'],
    };

    const slots = getDeclaredModelSlots(cfg.sweep.harness, catalog);
    expect(slots.map((s) => s.slot)).toEqual(['primary', 'small_fast']);
    expect(isBySlotActive(cfg, slots)).toBe(true);

    const parsed = yaml.load(serializeExperimentYaml(cfg, catalog)) as Record<string, unknown>;
    expect(parsed.model_slots).toEqual({
      primary: ['claude-sonnet'],
      small_fast: ['haiku-fast'],
    });
    expect((parsed.sweep as Record<string, unknown>).model).toBeUndefined();
  });

  it('omits preemption/resources/job_budget when unset or zero and includes reviewer_llm for filtered_egress', () => {
    const catalog = makeCatalog();
    const cfg = makeBaseConfig();
    cfg.job_budget = { total_max_tokens: 0, total_max_cost: 0 };
    cfg.resources = { memory_mb: 0, cpus: 0, pids_limit: 0 };
    cfg.preemption = {
      time_slice_sec: 0,
      max_paused_memory_mb: 0,
      auto_retry_errors: false,
      max_error_retries: 3,
    };
    cfg.sweep.net_profile = ['net-filtered'];
    cfg.net_modules = {
      domain_url_filter: true,
      time_cutoff: true,
      time_cutoff_engine: 'llm',
      content_guard: false,
      content_guard_engine: 'rule',
      snapshot_cache: true,
      reviewer_llm: { model_asset_id: 'claude-sonnet', model: 'fallback' },
      reviewer_disable_thinking: true,
    };

    const parsed = yaml.load(serializeExperimentYaml(cfg, catalog)) as Record<string, unknown>;
    expect(parsed.job_budget).toBeUndefined();
    expect(parsed.resources).toBeUndefined();
    expect(parsed.preemption).toBeUndefined();

    const extra = parsed.extra as Record<string, Record<string, unknown>>;
    expect(extra.net_modules.time_cutoff).toBe(true);
    expect(extra.net_modules.reviewer_llm).toMatchObject({
      model_asset_id: 'claude-sonnet',
      model: 'claude-sonnet-4-5',
      base_url: 'https://api.example.com',
      api_key_env: 'ANTHROPIC_API_KEY',
      reasoning_effort: 'none',
    });
  });

  it('serializes auto_retry_errors even when time_slice_sec is 0', () => {
    const catalog = makeCatalog();
    const cfg = makeBaseConfig();
    cfg.preemption = {
      time_slice_sec: 0,
      auto_retry_errors: true,
      max_error_retries: 1,
    };
    const parsed = yaml.load(serializeExperimentYaml(cfg, catalog)) as Record<string, unknown>;
    expect(parsed.preemption).toEqual({
      auto_retry_errors: true,
      max_error_retries: 1,
    });
  });
});

describe('compiler lightweight offline fallback & server lock merge', () => {
  it('computes formula factors, trial count estimate, currency, and blackbox replace warning', () => {
    const catalog = makeCatalog();
    const cfg = makeBaseConfig();
    cfg.compose.prompt.mount = ['p-replace'];

    const lock = compileExperimentMatrix(cfg, catalog);
    // model(1) * harness(1) * prompt(1) * context(1) * toolset(2^1=2) * mcp(2 variants) * net(1) * bench(2) * repeats(2) = 16
    expect(lock.cartesian_total).toBe(16);
    expect(lock.trial_count).toBe(16);
    expect(lock.trials).toEqual([]);
    expect(lock.currency).toBe('CNY');
    expect(inferExperimentCurrency(cfg, catalog)).toBe('CNY');
    // 16 * 2.5 = 40, capped by job_budget.total_max_cost = 25
    expect(lock.estimated_max_cost).toBe(25);
    expect(lock.resolved_asset_digests['model/claude-sonnet']).toBe('sha256:model-sonnet');
    expect(lock.warnings.some((w) => w.includes('p-replace') && w.includes('claude-code'))).toBe(
      true
    );
  });

  it('merges authoritative server compile output into ManifestLock', () => {
    const catalog = makeCatalog();
    const cfg = makeBaseConfig();
    const fallback = compileExperimentMatrix(cfg, catalog);

    const remote: RemoteCompileResult = {
      trial_count: 12,
      estimated_max_cost_usd: 20,
      warnings: ['server warning'],
      manifest: {
        schema_version: '0.2',
        lock_digest: 'sha256:abcdef1234567890',
        compiled_at: '2026-12-10T00:00:00Z',
        experiment_name: 'ablation-test',
        repeats: 2,
        concurrency: 3,
        resolved_assets: {
          model: {
            'claude-sonnet': { id: 'claude-sonnet', sha256: 'sha256:server-digest' },
          },
        },
        trials: [
          {
            trial_id: 'tr_001',
            group_key: 'g1',
            repeat_index: 1,
            axes: { model: 'claude-sonnet', harness: 'claude-code', benchmark: 'task-1', net_profile: 'net-offline' },
            mounted: { toolset: ['ts-core'], mcp: [], context: [], prompt: ['p-append'] },
            resolved_digests: { model: 'sha256:server-digest' },
            budget: { max_turns: 40, max_tokens: 200000, max_cost: 2.5, wall_timeout_sec: 900, token_accounting: 'billable' },
          },
        ],
      },
    };

    const merged = mergeRemoteCompileIntoLock(remote, fallback);
    expect(merged.lock_sha256).toBe('sha256:abcdef1234567890');
    expect(merged.trial_count).toBe(12);
    expect(merged.excluded_count).toBe(4);
    expect(merged.estimated_max_cost).toBe(20);
    expect(merged.currency).toBe('CNY');
    expect(merged.resolved_asset_digests['model/claude-sonnet']).toBe('sha256:server-digest');
    expect(merged.trials).toHaveLength(1);
    expect(merged.trials[0].trial_id).toBe('tr_001');
    expect(merged.warnings).toEqual(['server warning']);
  });
});
