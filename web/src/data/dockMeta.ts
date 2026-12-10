import type { DockKind } from '../types/prism';

export interface DockMeta {
  kind: DockKind;
  labelEn: string;
  labelZh: string;
  shortEn: string;
  shortZh: string;
  isoPrefix: string;
  deckZone: 'upper' | 'core' | 'hull';
  descEn: string;
  descZh: string;
  hex: string;
  badgeClass: string;
  borderClass: string;
  selectedSurfaceClass: string;
  compactSelectedClass: string;
  lockedSurfaceClass: string;
  dotClass: string;
  textClass: string;
}

export const DOCK_ORDER: DockKind[] = [
  'model',
  'harness',
  'prompt',
  'context',
  'toolset',
  'mcp',
  'net_profile',
  'benchmark',
];

// Clean, distinct, high-readability per-Dock colors on a crisp white/ice-gray minimalist shell
export const DOCK_META: Record<DockKind, DockMeta> = {
  model: {
    kind: 'model',
    labelEn: 'Models',
    labelZh: '模型层',
    shortEn: 'Model',
    shortZh: '模型',
    isoPrefix: 'MODEL',
    deckZone: 'upper',
    descEn: 'Model Gateway protocol normalization, token pricing & cloud-tool stripping',
    descZh: '模型网关协议统一、Token 计费与云端内置工具剥离',
    hex: '#4F46E5',
    badgeClass:
      'bg-indigo-50 text-indigo-700 dark:bg-indigo-950/60 dark:text-indigo-300 border border-indigo-200 dark:border-indigo-800',
    borderClass: 'border-indigo-300 dark:border-indigo-700',
    selectedSurfaceClass:
      'bg-[#EEF2FF] dark:bg-indigo-500/16 border-indigo-600 dark:border-indigo-400 ring-1 ring-indigo-500/20',
    compactSelectedClass:
      'bg-[#EEF2FF] dark:bg-indigo-500/16 border-indigo-500 dark:border-indigo-400',
    lockedSurfaceClass:
      'bg-indigo-50/45 dark:bg-indigo-950/25 border-indigo-200 dark:border-indigo-800/80',
    dotClass: 'bg-indigo-600',
    textClass: 'text-indigo-700 dark:text-indigo-400',
  },
  harness: {
    kind: 'harness',
    labelEn: 'Harnesses',
    labelZh: '执行框架',
    shortEn: 'Harness',
    shortZh: '框架',
    isoPrefix: 'HARNESS',
    deckZone: 'core',
    descEn: 'Thin declarative adapters for blackbox & OSS agent CLIs over ToolBus',
    descZh: '面向黑盒与开源 Agent CLI 的声明式轻适配层（挂载 ToolBus）',
    hex: '#0891B2',
    badgeClass:
      'bg-cyan-50 text-cyan-800 dark:bg-cyan-950/60 dark:text-cyan-300 border border-cyan-200 dark:border-cyan-800',
    borderClass: 'border-cyan-300 dark:border-cyan-700',
    selectedSurfaceClass:
      'bg-[#ECFEFF] dark:bg-cyan-500/16 border-cyan-600 dark:border-cyan-400 ring-1 ring-cyan-500/20',
    compactSelectedClass:
      'bg-[#ECFEFF] dark:bg-cyan-500/16 border-cyan-500 dark:border-cyan-400',
    lockedSurfaceClass:
      'bg-cyan-50/45 dark:bg-cyan-950/25 border-cyan-200 dark:border-cyan-800/80',
    dotClass: 'bg-cyan-600',
    textClass: 'text-cyan-700 dark:text-cyan-400',
  },
  prompt: {
    kind: 'prompt',
    labelEn: 'Prompts',
    labelZh: '提示改写',
    shortEn: 'Prompt',
    shortZh: '提示词',
    isoPrefix: 'PROMPT',
    deckZone: 'core',
    descEn: 'Layered gateway mutations (append/patch/replace) with aux-filter & KV cache protection',
    descZh: '网关层分级提示词改写（追加/补丁/替换），支持辅助请求过滤与 KV 缓存保护',
    hex: '#D97706',
    badgeClass:
      'bg-amber-50 text-amber-800 dark:bg-amber-950/50 dark:text-amber-300 border border-amber-200 dark:border-amber-800',
    borderClass: 'border-amber-300 dark:border-amber-700',
    selectedSurfaceClass:
      'bg-[#FFFBEB] dark:bg-amber-500/16 border-amber-500 dark:border-amber-400 ring-1 ring-amber-500/20',
    compactSelectedClass:
      'bg-[#FFFBEB] dark:bg-amber-500/16 border-amber-500 dark:border-amber-400',
    lockedSurfaceClass:
      'bg-amber-50/50 dark:bg-amber-950/25 border-amber-200 dark:border-amber-800/80',
    dotClass: 'bg-amber-600',
    textClass: 'text-amber-700 dark:text-amber-400',
  },
  context: {
    kind: 'context',
    labelEn: 'Contexts (Skills & Docs)',
    labelZh: '上下文资产',
    shortEn: 'Context',
    shortZh: '上下文',
    isoPrefix: 'CONTEXT',
    deckZone: 'core',
    descEn: 'Read-only ContextDock mounts: Skills, tool discovery hints, and preloaded migration errata',
    descZh: '只读上下文挂载：Skills 技能包、工具目录提示与预置迁移勘误文档',
    hex: '#059669',
    badgeClass:
      'bg-emerald-50 text-emerald-800 dark:bg-emerald-950/50 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800',
    borderClass: 'border-emerald-300 dark:border-emerald-700',
    selectedSurfaceClass:
      'bg-[#ECFDF5] dark:bg-emerald-500/16 border-emerald-600 dark:border-emerald-400 ring-1 ring-emerald-500/20',
    compactSelectedClass:
      'bg-[#ECFDF5] dark:bg-emerald-500/16 border-emerald-500 dark:border-emerald-400',
    lockedSurfaceClass:
      'bg-emerald-50/45 dark:bg-emerald-950/25 border-emerald-200 dark:border-emerald-800/80',
    dotClass: 'bg-emerald-600',
    textClass: 'text-emerald-700 dark:text-emerald-400',
  },
  toolset: {
    kind: 'toolset',
    labelEn: 'ToolDock & MCP',
    labelZh: '工具与 MCP 底座',
    shortEn: 'ToolDock',
    shortZh: '工具集',
    isoPrefix: 'TOOLS',
    deckZone: 'hull',
    descEn: 'ToolDock broker DAG: shared stateless offline pool vs exclusive containers & CLI/MCP bridge',
    descZh: 'ToolDock 代理拓扑：离线共享只读池、独占容器及 CLI/MCP 双模暴露',
    hex: '#7C3AED',
    badgeClass:
      'bg-violet-50 text-violet-800 dark:bg-violet-950/60 dark:text-violet-300 border border-violet-200 dark:border-violet-800',
    borderClass: 'border-violet-300 dark:border-violet-700',
    selectedSurfaceClass:
      'bg-[#F5F3FF] dark:bg-violet-500/16 border-violet-600 dark:border-violet-400 ring-1 ring-violet-500/20',
    compactSelectedClass:
      'bg-[#F5F3FF] dark:bg-violet-500/16 border-violet-500 dark:border-violet-400',
    lockedSurfaceClass:
      'bg-violet-50/45 dark:bg-violet-950/25 border-violet-200 dark:border-violet-800/80',
    dotClass: 'bg-violet-600',
    textClass: 'text-violet-700 dark:text-violet-400',
  },
  mcp: {
    kind: 'mcp',
    labelEn: 'MCP Servers',
    labelZh: 'MCP 服务',
    shortEn: 'MCP',
    shortZh: 'MCP',
    isoPrefix: 'MCP',
    deckZone: 'hull',
    descEn: 'Declarative MCP servers (tooldock_mcp / stdio / streamable_http) mounted or ablated on demand',
    descZh: '声明式 MCP 服务（tooldock_mcp / stdio / streamable_http），支持按需叠加挂载或消融对照',
    hex: '#0D9488',
    badgeClass:
      'bg-teal-50 text-teal-800 dark:bg-teal-950/60 dark:text-teal-300 border border-teal-200 dark:border-teal-800',
    borderClass: 'border-teal-300 dark:border-teal-700',
    selectedSurfaceClass:
      'bg-[#F0FDFA] dark:bg-teal-500/16 border-teal-600 dark:border-teal-400 ring-1 ring-teal-500/20',
    compactSelectedClass:
      'bg-[#F0FDFA] dark:bg-teal-500/16 border-teal-500 dark:border-teal-400',
    lockedSurfaceClass:
      'bg-teal-50/45 dark:bg-teal-950/25 border-teal-200 dark:border-teal-800/80',
    dotClass: 'bg-teal-600',
    textClass: 'text-teal-700 dark:text-teal-400',
  },
  net_profile: {
    kind: 'net_profile',
    labelEn: 'NetDock Profiles',
    labelZh: '网络出口策略',
    shortEn: 'NetDock',
    shortZh: '网络策略',
    isoPrefix: 'NETWORK',
    deckZone: 'upper',
    descEn: 'Egress Gateway: offline / filtered_egress (3 anti-contamination switches) / full',
    descZh: '网络出口网关：纯离线 / 过滤出口（3 个防污染开关）/ 全放行审计',
    hex: '#E11D48',
    badgeClass:
      'bg-rose-50 text-rose-800 dark:bg-rose-950/60 dark:text-rose-300 border border-rose-200 dark:border-rose-800',
    borderClass: 'border-rose-300 dark:border-rose-700',
    selectedSurfaceClass:
      'bg-[#FFF1F2] dark:bg-rose-500/16 border-rose-600 dark:border-rose-400 ring-1 ring-rose-500/20',
    compactSelectedClass:
      'bg-[#FFF1F2] dark:bg-rose-500/16 border-rose-500 dark:border-rose-400',
    lockedSurfaceClass:
      'bg-rose-50/45 dark:bg-rose-950/25 border-rose-200 dark:border-rose-800/80',
    dotClass: 'bg-rose-600',
    textClass: 'text-rose-700 dark:text-rose-400',
  },
  benchmark: {
    kind: 'benchmark',
    labelEn: 'Benchmarks',
    labelZh: '评测题库',
    shortEn: 'Benchmarks',
    shortZh: '评测题目',
    isoPrefix: 'BENCH',
    deckZone: 'hull',
    descEn: 'Engineering & UI evaluation tasks (task.toml, instruction.md, isolated tests/ & reference oracle)',
    descZh: '工程与前端评测题目（包含 task.toml、instruction.md、隔离测试与参考验证脚本）',
    hex: '#0284C7',
    badgeClass:
      'bg-sky-50 text-sky-800 dark:bg-sky-950/60 dark:text-sky-300 border border-sky-200 dark:border-sky-800',
    borderClass: 'border-sky-300 dark:border-sky-700',
    selectedSurfaceClass:
      'bg-[#F0F9FF] dark:bg-sky-500/16 border-sky-600 dark:border-sky-400 ring-1 ring-sky-500/20',
    compactSelectedClass:
      'bg-[#F0F9FF] dark:bg-sky-500/16 border-sky-500 dark:border-sky-400',
    lockedSurfaceClass:
      'bg-sky-50/45 dark:bg-sky-950/25 border-sky-200 dark:border-sky-800/80',
    dotClass: 'bg-sky-600',
    textClass: 'text-sky-700 dark:text-sky-400',
  },
};

export function makeIsoSerial(kind: DockKind): string {
  return DOCK_META[kind].isoPrefix;
}
