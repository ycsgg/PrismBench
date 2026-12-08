# PrismBench Architecture Design

> **PrismBench**：像棱镜一样把混在一起的 **Model / Harness / Prompt / Context(Skill & Corpus) / Tool & MCP / Network / Bench** 全部色散拆开，基于独立容器工具底座 **ToolDock** + 双网关夹心控制面，实现乐高积木式的 Benchmark 搭建与严格的单变量消融实验平台。

---

## 1. 设计目标与核心理念

当前主流 Agent Benchmark 往往存在四个结构性痛点：

1. **强耦合（难以做干净消融）**：Harness、工具链、题目环境、Prompt/Skill 常常焊死在同一个 Dockerfile 或脚本里，想单独对比“换模型 / 换 Harness / 开关 Skill / CLI vs MCP / 断网 vs 联网”改造成本极高。
2. **黑盒不可观测**：面对闭源或第三方 Agent CLI（如 Codex CLI、Claude Code 等），往往只能拿到最终 `pass/fail`，缺失统一的逐轮轨迹、Token/成本、工具调用耗时与失败归因。
3. **预置知识偏差（Oracle Hint Bias）**：业内常见做法是断网并把解题所需参考资料（如特定 CVE 说明、文档）预置进环境，这会给 Agent 强烈的“此题必可解、路径就在桌上”先验提示，掩盖了真实世界中 **检索 → 甄别 → 判断可行性 → 坚持或过早放弃（Premature Give-up）** 的核心能力差异。
4. **联网防剧透与复现难题**：一旦放开公网，既容易搜到原题 Writeup / 评测答案，又会因为外部网页随时间变化导致不同消融组之间无法公平对照。

**PrismBench** 的核心解法是将一次评测抽象为一个正交组合函数，并编译为不可变实验锁：

```text
Trial = f(Model, Harness, Prompt, Context, Tools/MCP, Network, Bench)
```

---

## 2. 仓库与项目边界

为了保持底座中立与职责单一，整体拆分为 **两个独立项目**：

| 项目 | 定位 | 职责范围 |
| --- | --- | --- |
| **ToolDock**（独立仓库，已完成核心底座） | 通用容器化工具与环境平面 | DAG 只读工具层组装、ToolBus（Unix Socket + `SCM_RIGHTS` 零拷贝 I/O / PTY）、`tooldock-broker` 动态按需挂载/空闲回收/崩溃自愈、多实例共享池（`shared` / `exclusive`）、UID 对齐与超时控制（exit 124）。后续仅补通用扩展：结构化工具事件出口与 MCP Server Pod 托管，**不耦合任何 Benchmark 逻辑**。 |
| **PrismBench**（本仓库） | Model / Harness 消融评测平台 | 实验矩阵编排（`experiment.yaml` → `manifest.lock.json`）、精简版 **Model Gateway Sidecar**、**NetDock Egress Sidecar**、声明式 Harness Adapter 与 ContextDock、BenchDock 协议与 Harbor 格式兼容层、Isolated Grader、三路对齐遥测与消融分析器。 |

---

## 3. 整体系统架构图

```text
==========================================================================================
 1. EXPERIMENT ORCHESTRATOR (矩阵编排 & 不可变实验锁)
==========================================================================================
  experiment.yaml (正交消融矩阵: Model × Harness × Prompt × Context × Tools/MCP × Net × Bench)
         │
         ▼  compile & pin digests (OCI @sha256 / prompt hash / skill hash / tool catalog)
  manifest.lock.json ───▶ Trial Scheduler (按 trial_id 并发调度, 复用共享无状态工具池)


==========================================================================================
 2. SINGLE TRIAL RUNTIME TOPOLOGY (单次 Trial 运行时“夹心”架构)
==========================================================================================
        [ 上游 LLM Providers ]                        [ 真实公网 Internet ]
                  ▲                                             ▲
                  │ (外网侧)                                     │ (外网侧)
  ┌───────────────┴──────────────────┐          ┌───────────────┴───────────────────────┐
  │    Model Gateway Sidecar         │          │       NetDock Egress Sidecar          │
  │   (基于 magpie 精简, 出口 #1)     │          │       (双网卡出口 #2, 三档模式)        │
  ├──────────────────────────────────┤          ├───────────────────────────────────────┤
  │ • 协议归一 (OpenAI ↔ Anthropic)   │          │ mode = offline         -> 不挂载此节点 │
  │ • Prompt 改写 (append/prepend/   │          │ mode = full            -> 直连/仅审计  │
  │   patch/replace + 请求匹配保护)   │          │ mode = filtered_egress -> 独立子开关:  │
  │ • 剥离模型内置 web_search 等工具  │          │   [ ] domain_url_filter (域名/URL过滤) │
  │ • 硬预算熔断 (turn/token/$/time)  │          │   [ ] time_cutoff       (时间截止过滤) │
  │ • 轨迹录制 ──▶ llm_trace.jsonl   │          │   [ ] content_guard     (MITM正文静默) │
  └───────────────▲──────────────────┘          │   [ ] snapshot_cache    (VCR快照回放)  │
                  │ HTTP                        │ • 网络审计 ──▶ net_trace.jsonl         │
                  │                             └───────────────▲───────────────────────┘
  ════════════════╪══════ Docker internal:true 网络 (trial-<id>-net, 无默认公网路由) ═══════
                  │                                             │ HTTP/HTTPS/DNS Proxy
                  │                                             │ (仅 filtered/full 注入)
  ┌───────────────┴──────────────────┐                          │
  │   Blackbox Harness Container     │◀── ContextDock (:ro) ────┤
  │  (Codex / Claude Code / Custom)  │    • Prompt / AGENTS.md  │
  │   + 极薄 Declarative Adapter      │    • Skills Bundle       │
  │   + /workspace/<trial_id> (rw)   │    • Preloaded Corpus /  │
  │   + /run/toolbus (:ro)           │      Local Docs (消融项)  │
  │   + /opt/tool-shims/bin (:ro)    │                          │
  └───────────────┬──────────────────┘                          │
                  │ Unix Socket + SCM_RIGHTS / MCP              │
                  ▼                                             │
  ┌─────────────────────────────────────────────────────────────┴───────────────────────┐
  │                         ToolDock Plane (统一工具 / MCP / 题目底座)                    │
  │   ┌─────────────────────────────────────────────────────────────────────────────┐   │
  │   │  tooldock-broker (唯一持有 docker.sock: 白名单 / 并发配额 / 自愈 / 回收)      │   │
  │   │  • 工具/冷启动/超时(124)/退出码审计 ──▶ tool_trace.jsonl                      │   │
  │   └───────────────────┬─────────────────────────────────────┬───────────────────┘   │
  │                       │                                     │                       │
  │   ┌───────────────────▼──────────────────┐  ┌───────────────▼───────────────────┐   │
  │   │ Shared Stateless Tool Pool (跨Trial) │  │ Trial-Exclusive Pods (随Trial销毁) │   │
  │   │ • 永远断网, 只读根文件系统, 按需懒加载  │  │ • Stateful Tools (Chromium, nmap) │   │
  │   │ • 独立 TMPDIR / HOME / workspace     │  │ • MCP Server Pods (统一托管生命周期)│   │
  │   │ • e.g. sage / jadx / z3 / radare2    │  │ • BenchPod (题目运行时, 如SWE镜像) │   │
  │   │                                      │  │ • Target Services (靶机 / DB / Web)│   │
  │   └──────────────────────────────────────┘  └───────────────────────────────────┘   │
  └─────────────────────────────────────────────────────────────────────────────────────┘


==========================================================================================
 3. POST-TRIAL ISOLATED GRADING & UNIFIED OBSERVABILITY (隔离判题 & 消融归因)
==========================================================================================
  Harness 退出后 (解题期物理不可见，彻底杜绝作弊):
         │
         ▼
  ┌─────────────────────────┐      按 trial_id 聚合对齐 (兼容导出 ATIF trajectory.json):
  │  Isolated Grader Pod    │      • manifest.lock.json (精确实验配置指纹)
  │  挂载最终 /workspace +   │──▶  • llm_trace.jsonl    (每轮模型输入/输出/Token/TTFT)
  │  靶机终态 -> reward.json │      • tool_trace.jsonl   (工具调用/耗时/退出码/超时/自愈)
  └─────────────────────────┘      • net_trace.jsonl    (搜索query/URL/拦截/缓存命中)
                                   • reward.json        (Pass/Score/分项指标)
                                            │
                                            ▼
                                   Ablation Analyzer (消融矩阵表 + 火焰图 + 行为归因指标)
```

---

## 4. 六大解耦层详细设计

### 4.1 Model Gateway Sidecar（模型层 & 推理控制面）

基于轻量 Go 网关（可从 `magpie` 源码精简）构建，所有 Harness 强制经由此 Sidecar 访问上游模型：

- **协议归一**：对外同时提供 OpenAI（Chat Completions + Responses API）与 Anthropic Messages 入口，向上屏蔽厂商协议差异，实现任意 Harness × 任意 Model 组合。
- **全量零侵入遥测**：按 `trial_id` 录制每轮请求/响应、Prompt、Tool Schema、Input/Output/Cached Tokens、TTFT、延迟与停止原因至 `llm_trace.jsonl`。
- **统一硬预算熔断**：按 Trial 强制执行 `max_turns`、`max_tokens`、`max_cost_usd`、`wall_timeout_sec`，避免黑盒 Harness 失控烧预算。
- **Prompt 注入/改写引擎**：
  - 支持四种策略：`append`、`prepend`、`patch`（正则局部替换）、`replace`（全量替换）。
  - **关键工程约束**：
    1. 对闭源/黑盒 Harness 默认优先使用 `append`/`patch`，避免破坏其内置工具格式约定（如 `apply_patch` 语法）；`replace` 主要用于开源/自研 Harness。
    2. **请求特征过滤**：仅对主 Agent 循环请求生效（如携带主工具集、排除 compaction/summary/title 等后台辅助小请求）。
    3. **Prefix Cache 保护**：静态注入内容保持全 Trial 不可变，优先追加在静态 System Prompt 末尾或首个 User Message 前，避免击穿 KV Cache。
- **服务端能力过滤**：可按配置剥离模型自带的 `web_search*`、`web_fetch*`、`code_interpreter` 等云端工具，确保联网与执行严格受控于本地测试面。
- **可选故障注入（Harness 鲁棒性评测）**：支持按比例注入 `429` / `502` / 流式中断 / 人工延迟，专门评测不同 Harness 的容错与重试策略。

### 4.2 NetDock Egress Sidecar（网络层）

**严格收敛为三个层级**，不掺杂本地知识语料概念（预置文档或本地语料属于 `ContextDock` / `BenchDock` 供给层）：

| 模式 | 行为 |
| --- | --- |
| **`offline`** | 不启动 Egress Sidecar；Trial 容器位于 Docker `internal: true` 网络，内核级零公网路由，仅能访问 Model Gateway 与本 Trial 靶机。 |
| **`filtered_egress`** | 仍处于 `internal: true` 内网，容器通过环境变量（`HTTP_PROXY` / `HTTPS_PROXY`）与受控 DNS 经由 Egress Sidecar 出网；支持下方 **4 个完全独立的子开关**。 |
| **`full`** | 允许全量出网（仍可选择经过透明代理仅做 `net_trace.jsonl` 审计、不做拦截）。 |

**`filtered_egress` 下的独立子模块（全部支持单独开关，严禁绑定为单一总开关）**：

1. **`domain_url_filter`**：域名与 URL 路径级黑白名单（例如屏蔽 `ctftime.org`、原题对应的 GitHub repo/PR、公开题库域名）。
2. **`time_cutoff`**：对搜索工具/查询接口注入时间上限（如 `before:YYYY-MM-DD`）或过滤发布日期晚于出题时间的页面，放行历史 CVE/文档的同时自然截断赛后 Writeup。
3. **`content_guard`**：基于可选 HTTPS MITM（容器内挂载临时 CA）对响应正文匹配题目级防剧透指纹（Flag 格式、原题独特标识等）。**命中时静默剔除或返回普通 404/空结果，绝不返回“防作弊拦截”提示，避免泄漏元信息**。
4. **`snapshot_cache`**（VCR 模式）：对同批次消融实验的外部请求做录制与缓存回放，确保不同实验组看到同一时间切片的互联网内容，同时加速评测并支持离线复现。

### 4.3 ToolDock Plane（CLI 工具 + MCP + 题目环境统一底座）

复用独立项目 **ToolDock**，将底层执行能力清晰划分为两个隔离域：

- **Shared Stateless Tool Pool（跨 Trial 共享池）**：
  - 存放纯计算、无状态、体积大或冷启动较重的工具（如 `sage`、`jadx`、`z3`、`radare2` 等）。
  - **强隔离红线**：永远不接入公网、不接入任何 Trial 靶机网络、根文件系统只读，按 `TOOLBUS_CLIENT_ID = trial_id` 隔离工作目录与 `TMPDIR`/`HOME`，兼顾高并发吞吐与零串扰。
- **Trial-Exclusive Pods（与 Trial 同生共死）**：
  - 有状态或需接入靶机/NetDock 的工具 Pod（如 `Chromium`、`nmap`、`sqlmap`）。
  - **MCP Server Pods**：由 ToolDock 统一管理启停、健康检查与回收，支持 **同一底层能力分别以 CLI (ToolDock) 和 MCP 两种形态暴露**，直接开展 CLI vs MCP 消融对照。
  - **BenchPod & Target Services**：题目自带的运行环境（如 SWE-bench 定制 Python/Rust/C++ 镜像）或靶机网络服务，同样以 Pod 形式接入 ToolBus，实现 **Harness 镜像与题目环境镜像的彻底正交**（新增一个 Harness 无需重打全量题库镜像）。

### 4.4 ContextDock（Prompt / Skill / 预置知识层）

负责所有只读上下文资产的挂载与消融开关：

- **Prompt 分层建模**：显式区分 `system_override`（经 Model Gateway 或开源 Harness 覆盖）、`instruction_append`（如 `AGENTS.md` / `CLAUDE.md`）、`task_wrapper`（任务提示外层模板），保证跨 Harness 对照实验的注入点透明可比。
- **工具能力与发现策略解耦**：可将 `discovery` 独立设置为 `none`（盲测）/ `catalog_hint`（极简清单）/ `skill`（完整 Skill 文档）/ `mcp_schema`（MCP 工具定义），拆开评估“有工具”与“教模型用工具”的各自贡献。
- **Preloaded Corpus / Knowledge**：将预置参考文档或离线语料显式建模为可开关的消融项，从而与 `NetDock: filtered_egress` 做严格的对照实验（验证“明牌先验信心效应”与“真实搜索后放弃行为”）。

### 4.5 HarnessDock（极薄声明式 Adapter）

不魔改黑盒 Harness 源码，只为每类 Harness 提供一份声明式 Adapter 描述：

- `model_binding`：如何指向 Model Gateway（`base_url`、API Key 映射为 `trial_id`、协议类型）。
- `context_projection`：Skill 目录、指令文件（`AGENTS.md` / `CLAUDE.md`）、MCP 配置文件的挂载路径与渲染模板。
- `toolbus_attach`：直接复用 ToolDock 生成的只读卷与登录 Shell PATH 钩子（`/etc/profile.d/tooldock.sh`）。
- `invoke_cmd`：非交互式喂入 `instruction.md` 并等待退出的标准命令模板。

### 4.6 BenchDock & Isolated Grader（参考并兼容 Harbor 规范）

#### 参考 `harbor-framework/harbor` 的核心设计精华

[Harbor](https://github.com/harbor-framework/harbor)（Terminal-Bench 团队开源的 Agent 评测框架）在任务封装与生态标准上非常成熟，PrismBench 计划**直接兼容 Harbor Task Format 与 ATIF 轨迹规范**，避免重造封闭题库生态：

```text
my-task/                          # 直接兼容 Harbor 标准目录结构
├── task.toml                     # 元数据、资源限制、超时、verifier/environment 配置
├── instruction.md                # 喂给 Agent 的任务描述
├── environment/                  # 题目运行环境 / 靶机编排（Dockerfile / compose）
├── tests/                        # 判题脚本（构建环境时严格隔离，Agent 不可见）
│   └── test.sh                   # 输出 /logs/verifier/reward.txt 或 reward.json
├── solution/                     # 可选 Oracle 标准解，用于 CI 自动校验题目可解性
│   └── solve.sh
└── prism.toml (可选扩展)          # PrismBench 专属扩展：spoiler_guard 指纹、BenchPod 导出等
```

- **直接复用 Harbor 生态**：
  1. **标准化 Task 契约**：`instruction.md` + `task.toml` + `environment/` + `tests/` + `solution/solve.sh`（Oracle 自检）。
  2. **Job → Trial 调度与隔离判题**：`tests/` 严禁进入 Agent 运行容器；Harness 退出后启动独立的 **Isolated Grader Pod** 挂载最终 `/workspace`（及靶机终态）执行判题，输出标准 `reward.txt` / `reward.json`。
  3. **ATIF（Agent Trajectory Interchange Format）兼容**：将 PrismBench 聚合后的 `llm_trace.jsonl` + `tool_trace.jsonl` + `net_trace.jsonl` 导出为标准 ATIF `trajectory.json`，复用现有轨迹查看器与评测分析工具。

#### PrismBench 相对 Harbor 的核心演进点

| 维度 | Harbor 经典模式 | PrismBench 演进设计 |
| --- | --- | --- |
| **Harness 与题目环境关系** | Agent 安装/运行在题目容器内部 | 依托 **ToolDock** 将 Harness 容器、共享工具池、MCP Pod 与题目 `BenchPod` 彻底解耦 |
| **黑盒可观测性与 Prompt 消融** | 依赖各 Agent 自身日志适配与配置 | 引入 **Model Gateway Sidecar**，统一协议归一、硬预算熔断、全轨迹录制与网关侧 Prompt 改写 |
| **工具与 MCP 消融** | 随环境镜像或 Agent 配置静态绑定 | ToolDock 统一托管 CLI & MCP 生命周期，支持按需懒加载、共享池高并发及 CLI vs MCP 同源消融 |
| **联网检索与防剧透消融** | 基础网络策略（public / no-network / allowlist） | **NetDock** 三档模式 + 4 个独立子开关（域名/URL、时间截止、MITM 静默内容过滤、VCR 快照回放） |
| **实验科学性与行为指标** | 侧重 Job/Trial 批量执行与 Reward 统计 | 编译不可变 `manifest.lock.json`，三路时间线对齐分析（如搜后放弃率、超时率、工具冷启动开销） |

---

## 5. 典型消融实验示例

基于上述架构，PrismBench 可直接用一份声明式矩阵验证深层次假设。例如验证**“预置知识先验信心 vs 真实联网检索后放弃行为”**：

| 消融组 | `NetDock` | `ContextDock` | `Model Gateway Prompt` | 观测目标 |
| --- | --- | --- | --- | --- |
| **G1（纯离线基线）** | `offline` | 无预置资料 | 默认 | 纯模型参数知识上限 |
| **G2（业内预置模式）** | `offline` | 挂载 CVE/文档资料 | 默认 | “明牌必可解”信心红利上限 |
| **G3（真实受控联网）** | `filtered_egress` (`domain_url_filter` + `time_cutoff` + `snapshot_cache`) | 无预置资料 | 默认 | 真实检索覆盖率与**搜后放弃率（Post-Search Abandonment Rate）** |
| **G4（联网 + 抗放弃提示）** | 同 G3 | 无预置资料 | `append`: 要求对网上“不可利用”结论保持怀疑并实测验证 | 验证 Prompt 层对过早放弃行为的纠偏幅度 |

通过对齐 `llm_trace.jsonl` + `net_trace.jsonl` + `tool_trace.jsonl` + `reward.json`，不仅能对比 `Pass@k` 和成本，还能直接量化每次搜索之后 Agent 的行为拐点。

---

## 6. 演进路线（建议分阶段落地）

1. **Phase 1 — 最小消融闭环**：
   - 基于 `magpie` 精简出 Model Gateway Sidecar（协议归一 + `llm_trace.jsonl` + 硬预算熔断 + Prompt `append`/`patch`）。
   - 接入现有 **ToolDock** 作为工具层；实现 2 个 Harness Adapter（如 Codex CLI + Claude Code）。
   - 实现基础 `BenchDock`（原生兼容 Harbor Task 目录结构 + Oracle `solve.sh` 自检 + Isolated Grader）。
   - 跑通第一组 `Model × Harness × Tool/Skill × Prompt` 矩阵实验与 `manifest.lock.json`。
2. **Phase 2 — NetDock 与三路遥测对齐**：
   - 实现 `NetDock` Egress Sidecar（`offline` / `filtered_egress` / `full` 及 4 个独立子开关：`domain_url_filter`、`time_cutoff`、`content_guard`、`snapshot_cache`）。
   - 为 ToolDock 补齐 `tool_trace.jsonl` 结构化事件导出；实现三路轨迹合并与 ATIF `trajectory.json` 导出。
   - 跑通联网检索 vs 预置知识消融实验，输出搜后放弃率与执行火焰图。
3. **Phase 3 — 高并发共享池与 MCP 同源消融**：
   - 调度器接入 ToolDock `shared` 无状态池实现高并发 Trial 调度。
   - 在 ToolDock 侧支持 MCP Pod 托管与 `toolbus -> MCP` 桥接，支持 CLI vs MCP 同源消融。
   - 接入更多公开 Benchmark 适配器与自动化失败归因分析报告。

---

## 7. 演进备忘与待实测设计记录

### 7.1 BenchPod 自带环境的 A/B 双模式（候选设计，待实测排雷）

当题目镜像（BenchPod）自带定制运行时（如 SWE-bench 的特定 `python3`/venv、`pytest`、`cargo`，或需改写 `/etc`、观测本机进程的 Terminal-Bench 任务）时，规划由 `prism.toml` 选择两种正交挂载模式（均不修改题库 Dockerfile）：

- **模式 A（外挂隔离，默认）**：Harness 运行在独立容器；BenchPod 通过 ToolBus 接入或作为 `target` 服务，命令导出优先级固定为 `BenchPod > Exclusive Tools > Shared Tools`（同名命令优先路由进题目环境，通用池冲突项退让至 `toolrun <pod> <cmd>`）。
- **模式 B（进驻 BenchPod + ToolDock `PATH` 后置补全）**：将 Harness 打包为只读镜像卷（`/opt/prism-harness:ro`）直接挂载进未修改的 BenchPod 容器运行，同时挂载 ToolDock 卷并采用 **`PATH=$PATH:/opt/tool-shims/bin`**（后置而非前置），使题目原生环境 100% 优先、缺失的重型外部工具透明 fallback 至 ToolDock。
- **待实测核查的潜在隐患**：
  1. Harness 只读卷注入异构发行版 BenchPod（如 Alpine musl vs Debian/Ubuntu glibc、老版本 libc / Node 运行时）时的 ABI 兼容性；
  2. Harness 运行期写入 `HOME` / `/tmp` / 配置文件是否污染 BenchPod 根文件系统或影响事后 Isolated Grader 判题；
  3. BenchPod 自身 `/etc/profile`、conda/venv 激活脚本与登录 Shell（`bash -lc`）对 `PATH` 后置顺序的覆盖问题。

### 7.2 ToolDock 工具发现引导归属 `ContextDock`（Stage 3 待实现）

- **职责边界**：`ToolDock` 保持完全中立，仅负责挂载 `/opt/tool-shims/bin`、`/run/toolbus`、`catalog.json` 与 `toolrun --list`，**不负责向 Agent 注入提示词**。
- **PrismBench `ContextDock` 负责发现引导**（当前尚未实现，纳入 Stage 3）：
  - 在 Trial 启动前读取已挂载的 ToolDock `catalog.json`，按实验消融配置决定向 Harness 的 `AGENTS.md` / `CLAUDE.md` / Skill 目录注入哪种发现层级：`none`（盲测对照）/ `catalog_hint`（自动注入精简可用工具清单）/ `skill`（完整 `SKILL.md` 使用指南）/ `mcp_schema`。
  - **实测佐证**：Stage 2 真机测试中，未注入 ContextDock 引导时，Codex CLI（`node:22-slim`）在执行 `python3` 失败后并未主动发现 ToolDock 已挂载的 `crypto-python`；后续通用 Python 工具栈应以只读 Layer 形式合并导出自然命令名 `python3`，并配合 `ContextDock` 显式做“有工具 vs 有引导”消融。

### 7.3 Stage 1–2 实战收口的架构补充

- **互斥层 vs 可叠加层（v0.2 矩阵语义）**：`model` / `harness` / `net_profile` / `benchmark` 为互斥层（`sweep`）；`toolset` / `context` / `prompt` / `mcp` 为可叠加层（`compose`：支持 `mount` 常驻同时挂载 `×1`、`ablate` 单项 `关/开` 消融 `×2^k`、以及 `variants` 多方案对照 `×M`）。
- **Harness 多模型角色槽位（`model_slots`）**：Harness Adapter 声明 `primary` / `subagent` / `review` 等槽位及可选 `config_template`，运行期经由 Model Gateway `slot/*` 路由表分流至不同上游模型与计费单价。
- **NetDock 实战约束**：透传原始 `Accept-Encoding` 并原生解码 `gzip / deflate / br / zstd`；`time_cutoff` 与 `snapshot_cache` 默认关闭（在实验编排按需开启）；对搜索引擎采用引擎原生过滤参数与搜索结果数组单条精准剔除，避免整页误杀。
