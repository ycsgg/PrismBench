import type { Locale } from './index';

type WarningRule = {
  pattern: RegExp;
  zh?: (...groups: string[]) => string;
  en?: (...groups: string[]) => string;
};

const WARNING_RULES: WarningRule[] = [
  // Privileged sidecar warnings (backend domain/harbor.go & api/assets_upload.go)
  {
    pattern:
      /^WARNING:\s*benchmark "([^"]+)" enables privileged: true on sidecar service\(s\) \[([^\]]+)\] via \[benchpod\] allow_privileged = true\./,
    zh: (id, svcs) =>
      `警告：题目「${id}」通过 [benchpod] allow_privileged = true 为 sidecar 服务 [${svcs}] 启用了 privileged: true。若特权容器被攻破可能导致宿主机容器逃逸，请仅在专用/隔离宿主机上谨慎运行。`,
  },
  {
    pattern:
      /^WARNING:\s*benchmark "([^"]+)" declares \[benchpod\] allow_privileged = true\./,
    zh: (id) =>
      `警告：题目「${id}」声明了 [benchpod] allow_privileged = true。若特权 sidecar 容器被攻破可能导致宿主机容器逃逸，请仅在专用/隔离宿主机上谨慎运行。`,
  },
  {
    pattern:
      /^WARNING:\s*benchmark "([^"]+)" compose sidecar service\(s\) \[([^\]]+)\] set privileged: true without \[benchpod\] allow_privileged = true in prism\.toml/,
    zh: (id, svcs) =>
      `警告：题目「${id}」的 compose sidecar 服务 [${svcs}] 设置了 privileged: true，但 prism.toml 未声明 [benchpod] allow_privileged = true（编译和运行时将被拒绝）。`,
  },

  // Budget ceiling warning (backend compiler/compiler.go)
  {
    pattern: /^budget\.max_cost \/ max_cost_usd not set; estimated ceiling assumes ([0-9.]+)\/trial$/,
    zh: (unit) => `未设置单试验费用上限（budget.max_cost），预估上限按每试验 ${unit} 估算`,
  },

  // Compiler matrix / axis / compatibility warnings (backend compiler/compiler.go & harness_params.go)
  {
    pattern: /^duplicate value "([^"]+)" in axis "([^"]+)" ignored$/,
    zh: (dup, axis) => `维度「${axis}」中的重复取值「${dup}」已忽略`,
  },
  {
    pattern: /^axis "([^"]+)" specified in both matrix and sweep; values merged$/,
    zh: (axis) => `维度「${axis}」同时出现在 matrix 与 sweep 中，已合并取值`,
  },
  {
    pattern: /^duplicate model "([^"]+)" in model_slots\.([^ ]+) ignored$/,
    zh: (model, slot) => `模型槽位 model_slots.${slot} 中的重复模型「${model}」已忽略`,
  },
  {
    pattern: /^both model_slots and sweep\/matrix\.model specified; model_slots takes precedence$/,
    zh: () => '同时配置了 model_slots 与 sweep/matrix.model，以 model_slots 为准',
  },
  {
    pattern: /^axis "([^"]+)" specified in both sweep\/matrix and compose; compose takes precedence$/,
    zh: (axis) => `维度「${axis}」同时出现在 sweep/matrix 与 compose 中，以 compose 为准`,
  },
  {
    pattern: /^experiment defines no axes \(matrix\/sweep\/compose\/model_slots\); 0 trials generated$/,
    zh: () => '实验未定义任何维度（matrix/sweep/compose/model_slots），生成 0 条试验',
  },
  {
    pattern: /^asset ([^/]+)\/([^ ]+) not found in registry; pinned synthetic digest$/,
    zh: (kind, id) => `资产库中未找到 ${kind}/${id}，已使用合成摘要锁定`,
  },
  {
    pattern:
      /^incompatible pair: benchmark "([^"]+)" requires rootfs injection \(needs_rootfs \/ inject_harness\), but harness "([^"]+)" only defines a monolithic image \(no spec\.layer_image\)$/,
    zh: (bid, hid) =>
      `不兼容组合：题目「${bid}」要求 rootfs 注入（needs_rootfs / inject_harness），但框架「${hid}」仅定义了整包镜像（未配置 spec.layer_image）`,
  },
  {
    pattern:
      /^harness "([^"]+)" \(direct_llm\) does not attach ToolDock\/MCP\/NetDock; mounted toolsets\/mcp will be ignored for its trials$/,
    zh: (hid) =>
      `框架「${hid}」（无框架 Direct LLM 模式）不挂载 ToolDock/MCP/NetDock，其试验将忽略已挂载的工具集/MCP`,
  },
  {
    pattern: /^all (\d+) matrix combinations were filtered out by exclude rules$/,
    zh: (count) => `全部 ${count} 组矩阵组合均被排除规则过滤`,
  },
  {
    pattern: /^compose\.([^ ]+) defines variants alongside mount\/ablate; variants takes precedence$/,
    zh: (axis) => `compose.${axis} 同时定义了 variants 与 mount/ablate，以 variants 为准`,
  },
  {
    pattern: /^compose\.([^ ]+) item "([^"]+)" is in both mount and ablate; keeping in mount only$/,
    zh: (axis, id) => `compose.${axis} 中的「${id}」同时在固定挂载与消融列表中，已仅保留固定挂载`,
  },
  {
    pattern: /^harness_params specified for "([^"]+)" which is not in selected harnesses; ignored$/,
    zh: (hid) => `为未选中的框架「${hid}」配置了 harness_params，已忽略`,
  },
  {
    pattern: /^harness "([^"]+)" does not declare param "([^"]+)" in spec\.params; passing through untyped$/,
    zh: (hid, param) => `框架「${hid}」未在 spec.params 中声明参数「${param}」，将按原始值透传`,
  },
  {
    pattern: /^duplicate value "([^"]+)" in harness_params\.([^.]+)\.([^ ]+) ignored$/,
    zh: (val, hid, param) => `harness_params.${hid}.${param} 中的重复取值「${val}」已忽略`,
  },

  // Client-side preview compiler warnings (web/src/utils/compiler.ts, authored in zh -> localize for en)
  {
    pattern: /^互斥层 "model" 至少需要选择 1 个模型才能编译试验。$/,
    en: () => 'Exclusive layer "model" requires at least 1 selected model to compile trials.',
  },
  {
    pattern: /^按角色分配模式下，主模型 \(primary\) 至少需要选择 1 个模型。$/,
    en: () => 'In by-slot mode, the primary model slot requires at least 1 selected model.',
  },
  {
    pattern: /^互斥层 "([^"]+)" 至少需要选择 1 个组件才能编译试验。$/,
    en: (kind) => `Exclusive layer "${kind}" requires at least 1 selected asset to compile trials.`,
  },
  {
    pattern: /^题目 "([^"]+)" 未声明 supports_no_harness = true，无法使用 No Harness \(Direct LLM\) 模式。$/,
    en: (bid) =>
      `Benchmark "${bid}" does not declare supports_no_harness = true and cannot run in No Harness (Direct LLM) mode.`,
  },
  {
    pattern: /^可叠加层 "([^"]+)" 处于多方案对照模式，请至少保留 1 个方案。$/,
    en: (kind) => `Composable layer "${kind}" is in multi-variant mode; keep at least 1 variant.`,
  },
  {
    pattern: /^提示词 "([^"]+)" 使用 replace 策略，与黑盒框架 "([^"]+)" 可能冲突。$/,
    en: (pid, hid) =>
      `Prompt "${pid}" uses the replace strategy, which may conflict with blackbox harness "${hid}".`,
  },
];

/**
 * Translates known backend Go compiler / asset-upload warnings (authored in English)
 * and client-side preview compiler warnings (authored in Chinese) to match the active UI locale.
 */
export function localizeWarning(raw: string, locale: Locale): string {
  const trimmed = raw.trim();
  if (!trimmed) return raw;
  for (const rule of WARNING_RULES) {
    const fn = locale === 'zh' ? rule.zh : rule.en;
    if (!fn) continue;
    const match = trimmed.match(rule.pattern);
    if (match) {
      return fn(...match.slice(1));
    }
  }
  return raw;
}
