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
  validateBuilderRequiredFields,
} from '../compiler';
import { makeInitialBuilderConfig } from '../builderDefaults';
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
      reviewer_llm: { model_asset_id: 'claude-sonnet', model: 'fallback' },
      reviewer_disable_thinking: true,
    };

    const parsed = yaml.load(serializeExperimentYaml(cfg, catalog)) as Record<string, unknown>;
    expect(parsed.job_budget).toBeUndefined();
    expect(parsed.resources).toBeUndefined();
    expect(parsed.preemption).toBeUndefined();

    const extra = parsed.extra as Record<string, Record<string, unknown>>;
    expect(Object.keys(extra.net_modules).sort()).toEqual([
      'content_guard',
      'content_guard_engine',
      'domain_url_filter',
      'reviewer_llm',
      'time_cutoff',
      'time_cutoff_engine',
    ]);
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
    expect(lock.trials).toHaveLength(16);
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

  it('omits toolset/mcp/net_profile for pure no-harness YAML and warns on unsupported benchmarks', () => {
    const catalog = makeCatalog();
    catalog.harness.push({
      id: 'no-harness',
      kind: 'harness',
      name: 'No Harness (Direct LLM)',
      sha256: 'sha256:no-harness',
      spec: { execution_mode: 'direct_llm' },
    });
    catalog.benchmark.push({
      id: 'creative-story',
      kind: 'benchmark',
      name: 'Creative Story',
      sha256: 'sha256:story',
      spec: { supports_no_harness: true },
    });

    const cfg = makeBaseConfig();
    cfg.repeats = 1;
    cfg.sweep.harness = ['no-harness'];
    cfg.sweep.net_profile = [];
    cfg.sweep.benchmark = ['creative-story'];

    const yamlText = serializeExperimentYaml(cfg, catalog);
    const parsed = yaml.load(yamlText) as Record<string, any>;
    expect(parsed.sweep.harness).toEqual(['no-harness']);
    expect(parsed.sweep.net_profile).toBeUndefined();
    expect(parsed.compose?.toolset).toBeUndefined();
    expect(parsed.compose?.mcp).toBeUndefined();
    expect(parsed.compose?.prompt).toBeDefined();

    const okLock = compileExperimentMatrix(cfg, catalog);
    expect(okLock.trial_count).toBe(1);
    expect(okLock.warnings.some((w) => w.includes('supports_no_harness'))).toBe(false);

    // Unsupported benchmark triggers explicit warning
    cfg.sweep.benchmark = ['task-1'];
    const badLock = compileExperimentMatrix(cfg, catalog);
    expect(badLock.warnings.some((w) => w.includes('supports_no_harness'))).toBe(true);
  });
});

describe('harness_params scoped ablation expansion & YAML serialization', () => {
  function makeMinimalConfig(): ExperimentConfig {
    return {
      version: '0.2',
      name: 'harness-params-test',
      description: '',
      repeats: 1,
      concurrency: 2,
      budget: {
        max_turns: 20,
        max_tokens: 100_000,
        max_cost: 1.0,
        wall_timeout_sec: 300,
        token_accounting: 'billable',
      },
      job_budget: { total_max_tokens: 0, total_max_cost: 0 },
      model_mode: 'uniform',
      sweep: {
        model: ['claude-sonnet'],
        harness: ['claude-code'],
        net_profile: ['net-offline'],
        benchmark: ['task-1'],
      },
      compose: {
        toolset: { mode: 'mount_ablate', mount: [], ablate: [], variants: [] },
        mcp: { mode: 'mount_ablate', mount: [], ablate: [], variants: [] },
        context: { mode: 'mount_ablate', mount: [], ablate: [], variants: [] },
        prompt: { mode: 'mount_ablate', mount: [], ablate: [], variants: [] },
      },
      exclude: [],
    };
  }

  it('omits harness_params from YAML and trials when empty or targeting unselected harness', () => {
    const catalog = makeCatalog();
    const cfg = makeMinimalConfig();
    cfg.harness_params = {
      'claude-code': { auto_compact_window: [] },
      'unselected-harness': { effort: ['high'] },
    };

    const parsed = yaml.load(serializeExperimentYaml(cfg, catalog)) as Record<string, unknown>;
    expect(parsed.harness_params).toBeUndefined();

    const lock = compileExperimentMatrix(cfg, catalog);
    expect(lock.trial_count).toBe(1);
    expect(lock.trials).toHaveLength(1);
    expect(lock.trials[0].axes.harness).toBe('claude-code');
    expect(lock.trials[0].harness_params).toBeUndefined();
    expect(Object.keys(lock.trials[0].axes).some((k) => k.startsWith('harness_param.'))).toBe(
      false
    );
    const harnessFactor = lock.formula_factors.find((f) => f.kind === 'harness');
    expect(harnessFactor?.factor).toBe(1);
    expect(harnessFactor?.harnessBreakdown).toBeUndefined();
  });

  it('expands all 4 parameter types (int | string | enum | bool) with typed harness_params and string axes', () => {
    const catalog = makeCatalog();
    const cfg = makeMinimalConfig();
    cfg.harness_params = {
      'claude-code': {
        auto_compact_window: [100000, 150000], // int (2)
        disable_auto_memory: [true, false], // bool (2)
        reasoning_effort: ['medium', 'high'], // enum (2)
        custom_flag: ['alpha'], // string (1)
      },
    };

    const parsed = yaml.load(serializeExperimentYaml(cfg, catalog)) as Record<string, unknown>;
    expect(parsed.harness_params).toEqual({
      'claude-code': {
        auto_compact_window: [100000, 150000],
        disable_auto_memory: [true, false],
        reasoning_effort: ['medium', 'high'],
        custom_flag: ['alpha'],
      },
    });

    const lock = compileExperimentMatrix(cfg, catalog);
    // 2 * 2 * 2 * 1 = 8 trials
    expect(lock.cartesian_total).toBe(8);
    expect(lock.trial_count).toBe(8);
    expect(lock.trials).toHaveLength(8);

    const harnessFactor = lock.formula_factors.find((f) => f.kind === 'harness');
    expect(harnessFactor?.factor).toBe(8);
    expect(harnessFactor?.selectedCount).toBe(1);

    for (const tr of lock.trials) {
      expect(tr.axes.harness).toBe('claude-code');
      expect(tr.harness_params).toBeDefined();
      expect(typeof tr.harness_params!.auto_compact_window).toBe('number');
      expect(typeof tr.harness_params!.disable_auto_memory).toBe('boolean');
      expect(typeof tr.harness_params!.reasoning_effort).toBe('string');
      expect(tr.harness_params!.custom_flag).toBe('alpha');
      expect(tr.axes['harness_param.auto_compact_window']).toBe(
        String(tr.harness_params!.auto_compact_window)
      );
      expect(tr.axes['harness_param.disable_auto_memory']).toBe(
        String(tr.harness_params!.disable_auto_memory)
      );
      expect(tr.axes['harness_param.reasoning_effort']).toBe(
        String(tr.harness_params!.reasoning_effort)
      );
      expect(tr.axes['harness_param.custom_flag']).toBe('alpha');
    }

    const uniqueGroupKeys = new Set(lock.trials.map((t) => t.group_key));
    expect(uniqueGroupKeys.size).toBe(8);
  });

  it('uses scoped per-harness expansion for multi-harness (claude-code 2x2 + codex-cli 1 = 5 trials, NOT 8)', () => {
    const catalog = makeCatalog();
    catalog.harness.push({
      id: 'codex-cli',
      kind: 'harness',
      name: 'OpenAI Codex CLI',
      sha256: 'sha256:harness-codex',
      spec: {},
    });

    const cfg = makeMinimalConfig();
    cfg.sweep.harness = ['claude-code', 'codex-cli'];
    cfg.harness_params = {
      'claude-code': {
        auto_compact_window: [100000, 150000],
        disable_auto_memory: [true, false],
      },
    };

    const lock = compileExperimentMatrix(cfg, catalog);
    expect(lock.cartesian_total).toBe(5);
    expect(lock.trial_count).toBe(5);
    expect(lock.trials).toHaveLength(5);

    const harnessFactor = lock.formula_factors.find((f) => f.kind === 'harness');
    expect(harnessFactor?.factor).toBe(5);
    expect(harnessFactor?.selectedCount).toBe(2);
    expect(harnessFactor?.harnessBreakdown).toEqual([
      { harnessId: 'claude-code', paramFactor: 4, configuredParamCount: 2 },
      { harnessId: 'codex-cli', paramFactor: 1, configuredParamCount: 0 },
    ]);

    const ccTrials = lock.trials.filter((t) => t.axes.harness === 'claude-code');
    const codexTrials = lock.trials.filter((t) => t.axes.harness === 'codex-cli');
    expect(ccTrials).toHaveLength(4);
    expect(codexTrials).toHaveLength(1);

    for (const tr of ccTrials) {
      expect(tr.harness_params).toBeDefined();
      expect(tr.axes['harness_param.auto_compact_window']).toBeDefined();
      expect(tr.axes['harness_param.disable_auto_memory']).toBeDefined();
    }

    // Sibling harness is NEVER multiplied or polluted with claude-code params
    expect(codexTrials[0].harness_params).toBeUndefined();
    expect(
      Object.keys(codexTrials[0].axes).some((k) => k.startsWith('harness_param.'))
    ).toBe(false);
  });

  it('preserves harness_params and harness_param.* axes when merging server compile output', () => {
    const catalog = makeCatalog();
    const cfg = makeMinimalConfig();
    cfg.harness_params = { 'claude-code': { auto_compact_window: [100000] } };
    const fallback = compileExperimentMatrix(cfg, catalog);

    const remote: RemoteCompileResult = {
      trial_count: 1,
      estimated_max_cost_usd: 1.0,
      manifest: {
        schema_version: '0.2',
        lock_digest: 'sha256:hp-digest',
        compiled_at: '2026-12-10T00:00:00Z',
        experiment_name: 'harness-params-test',
        repeats: 1,
        concurrency: 2,
        trials: [
          {
            trial_id: 'tr_hp_01',
            group_key: 'g_hp',
            repeat_index: 1,
            axes: {
              model: 'claude-sonnet',
              harness: 'claude-code',
              benchmark: 'task-1',
              'harness_param.auto_compact_window': '100000',
            },
            harness_params: { auto_compact_window: 100000 },
            resolved_digests: { harness: 'sha256:harness-cc' },
            budget: { max_turns: 20 },
          },
        ],
      },
    };

    const merged = mergeRemoteCompileIntoLock(remote, fallback);
    expect(merged.trials).toHaveLength(1);
    expect(merged.trials[0].harness_params).toEqual({ auto_compact_window: 100000 });
    expect(merged.trials[0].axes['harness_param.auto_compact_window']).toBe('100000');
  });

  it('leaves name, repeats, and concurrency blank by default and enforces explicit input', () => {
    const catalog = makeCatalog();
    const initial = makeInitialBuilderConfig(catalog);
    expect(initial.name).toBe('');
    expect(initial.repeats).toBeNull();
    expect(initial.concurrency).toBeNull();

    const emptyCheck = validateBuilderRequiredFields(initial, 1);
    expect(emptyCheck).toEqual({
      valid: false,
      nameMissing: true,
      repeatsMissing: true,
      concurrencyMissing: true,
      matrixEmpty: false,
    });

    // Concurrency = 0 (unlimited) is explicitly valid once entered
    const validZeroConc = validateBuilderRequiredFields(
      { ...initial, name: '  actf-run-1  ', repeats: 1, concurrency: 0 },
      4
    );
    expect(validZeroConc).toEqual({
      valid: true,
      nameMissing: false,
      repeatsMissing: false,
      concurrencyMissing: false,
      matrixEmpty: false,
    });

    // Matrix empty blocks compilation even when metadata is filled
    const emptyMatrix = validateBuilderRequiredFields(
      { ...initial, name: 'actf-run-1', repeats: 2, concurrency: 4 },
      0
    );
    expect(emptyMatrix.valid).toBe(false);
    expect(emptyMatrix.matrixEmpty).toBe(true);
  });
});
