# Yagent 系统架构文档

> 版本：v3.0.0 | 最后更新：2026-12-31
>
> 本文描述系统架构；开发规范与坑索引见根 [AGENTS.md](../AGENTS.md)；深度设计见
> [docs/plasma-architecture.md](plasma-architecture.md)、[docs/ptc-design.md](ptc-design.md)、
> [docs/steering-design.md](steering-design.md)。

## 目录

- [1. 概述](#1-概述)
- [2. 整体架构分层](#2-整体架构分层)
- [3. Agent 系统](#3-agent-系统)
  - [3.1 六个内建画像](#31-六个内建画像)
  - [3.2 Director 与 Planner 主循环](#32-director-与-planner-主循环)
  - [3.3 子 Agent 执行循环](#33-子-agent-执行循环)
  - [3.4 委派模型](#34-委派模型)
  - [3.5 Custom Agent 与 plasma 生成](#35-custom-agent-与-plasma-生成)
  - [3.6 只读工具并行](#36-只读工具并行)
  - [3.7 停止与继续三层](#37-停止与继续三层)
  - [3.8 运行中转向](#38-运行中转向)
  - [3.9 子包一览](#39-子包一览)
- [4. 工具系统](#4-工具系统)
  - [4.1 toolspec 能力标签](#41-toolspec-能力标签)
  - [4.2 schemas.json 的 57 条工具](#42-schemasjson-的-57-条工具)
  - [4.3 工具面与基线快照](#43-工具面与基线快照)
  - [4.4 MCP 外部工具](#44-mcp-外部工具)
  - [4.5 工具调用链](#45-工具调用链)
  - [4.6 委派工具](#46-委派工具)
  - [4.7 浏览器工具](#47-浏览器工具)
  - [4.8 PTC](#48-ptc)
  - [4.9 上下文与证据取回工具](#49-上下文与证据取回工具)
  - [4.10 deferred tools 与 load_tool](#410-deferred-tools-与-load_tool)
- [5. LLM 引擎](#5-llm-引擎)
- [6. 内存系统](#6-内存系统)
- [7. 事件与消息系统](#7-事件与消息系统)
- [8. 上下文压缩引擎](#8-上下文压缩引擎)
- [9. Thinklink 日志](#9-thinklink-日志)
- [10. Artifact 存储](#10-artifact-存储)
- [11. Blackboard 便签](#11-blackboard-便签)
- [12. Blueprint 仓库知识](#12-blueprint-仓库知识)
- [13. Plasma](#13-plasma)
- [14. 外部服务集成](#14-外部服务集成)
- [15. 表示层](#15-表示层)
- [16. 应用启动](#16-应用启动)
- [17. 配置系统](#17-配置系统)
- [18. 关键设计模式与分层校验](#18-关键设计模式与分层校验)
- [19. 数据流图](#19-数据流图)
- [20. 术语表](#20-术语表)
- [附录 A. 关键文件索引](#附录-a-关键文件索引)
- [附录 B. 配置示例](#附录-b-配置示例)
- [附录 C. 与旧版的差异](#附录-c-与旧版的差异)

---

## 1. 概述

Yagent 是用 Go 编写的 **Hub-and-Spoke（中心与分支）** 多 Agent 编程助手：`Director` 是唯一
与用户交互的 Agent，只做分析、规划、委派与评审，**不直接改代码**；一切读写由专职子 Agent
完成。代码语义引擎是 Rust 子模块 `codeseek`，经 MCP（stdio JSON-RPC）调用，
二进制随主程序内嵌分发。核心原则：单一交互点、职责分离、强制委派、验证优先、可追溯可恢复。

### 核心特性

| 特性 | 说明 |
|---|---|
| 单交互点编排 | Director + Planner 主循环（`internal/agents/director`），子 Agent 只能被委派调用 |
| 能力标签驱动的工具系统 | `internal/toolspec` 用一支 `Spec` 声明效果位/频率/变更/授权/截断，并发、授权、分档、展示全部**派生** |
| 6 个内建画像 + 生成式 Agent | 6 个内建 `*.prompt.md`；`delegate_meta` 是 plasma trampoline 驱动器，产出的 Custom Agent 以 `delegate_<name>` 注册 |
| 三档上下文压缩 | 规则截断 → 紧急压缩 → 终极压缩（基于 thinklink 重建），判定唯一实现 `compression.OverThreshold` |
| 停止与继续三层 | A 暂停闸门（不取消 ctx）／B checkpoint 重放（零 token）／C 降级交接（**降级不是 error**） |
| 运行中转向 | `internal/steering` 邮箱，单条上限 8000 rune，触发流式丢弃 |
| 证据分层 | 便签正文＝交付物；索引**派生且瞬态**；超预算全文落 artifact；blueprint 是唯一落盘的仓库级知识 |
| 自动模型路由 | `RoutingEngine` 三档 fast／balanced／high，按任务难度分级调用 |
| PTC | 模型写 Python 脚本回调白名单只读工具，L0–L5 静态诊断，脚本落 `/tmp/ptc` |
| 四套入口 | TUI（默认）／HTTP + WebSocket／ACP（stdio）／`--prompt` 单轮 |
| 结构化并发 | goroutine 一律经 `supervise.From(ctx).Go`；停止链由 `shutdown` 装配 |

### 顶层目录

| 路径 | 职责 |
|---|---|
| `main.go`、`cmd_*.go`（顶层共 25 个 `.go`） | cobra 子命令：`tui`（默认）／`http`／`setup`／`acp`／`plasma`／`profile`，以及 `-p` 单轮模式 |
| `embed.go` + `dist/` | `//go:embed dist/bin/*` 内嵌 codeseek、browser-control、fzf、ptc_runner.py、plasma.pyz；启动时解到 `~/.yagent/bin` |
| `internal/` | 全部 Go 业务代码：38 个一级包、840 个 `.go` 文件（含测试） |
| `plasma/` | 生成式 Agent 的 Python **策略层**（纯标准库 zipapp）：generate／author-fixtures／judge／explain／evolve／propose |
| `ptc/` | PTC 的 Python 侧（`__init__.py` + `tests/test_runner.py`） |
| `protocol/` | `agent-events.yaml`（名义 SSOT）+ 生成的 Go/TS/JSON Schema 产物 |
| `config/` | 配置模板 `config/config.toml`（供参考，程序内嵌的是 `internal/config/default_config.toml`） |
| `scripts/` | 19 个 `.sh`（含 `check_all.sh` 串起 14 道守卫）+ `protoc-gen-yagent/` |
| `docs/` | 17 份文档 |
| `codeseek/` | Rust 子模块（索引／语义检索／调用图），独立的 Cargo + TS 工程 |
| `AGENTS.md` | 仓库唯一成体系的开发规范与坑索引 |

### 快速事实

| 指标 | 值 | 出处 |
|---|---|---|
| 工具定义 | **57**（51 静态 + 6 个 `ptc_*`） | `internal/toolspec/schemas.json` |
| 内建画像 | **6**（工具面 26／38／27／18／21／28） | `internal/agents/testdata/tool_surfaces.golden` |
| 委派工具 | 6 个 `delegate_*` | `internal/agents/specs.go` |
| 事件类型 | **22** | `internal/protocol/agent_events.go` |
| 分层校验 | **14** 道守卫 | `scripts/check_all.sh` |
| internal 一级包 | **38** | `internal/` |
| 压缩阈值 | 窗口 ×0.75／×0.90，兜底 256000／180000 | `internal/compression/threshold.go` |
| artifact 摘要预算 | 500 token | `internal/artifact/summary.go` |
| blueprint 版本保留 | 5 份 | `internal/blueprint/revisions.go` |
| steering 单条上限 | 8000 rune | `internal/steering/steering.go` |
| PTC 脚本目录 | `/tmp/ptc` | `internal/ptc/paths.go` |
| HTTP 端点 | 12 条 | `internal/http/server.go` |

---

## 2. 整体架构分层

```mermaid
graph TB
    subgraph P["表示层"]
        TUI["TUI - Bubble Tea v2"]
        HTTPS["HTTP + WebSocket"]
        ACP["ACP stdio 适配层"]
        PROMPT["--prompt 单轮"]
    end

    subgraph C["通信层"]
        DISP["messaging Dispatcher / Publisher"]
        PROTO["protocol 事件类型 22 个"]
    end

    subgraph E["核心引擎层 app.Yagent"]
        DIR["Director + Planner 主循环"]
        subgraph SA["子 Agent"]
            R["repo"]
            CO["coding"]
            CH["chat"]
            DV["devops"]
            BR["browser"]
            ME["delegate_meta plasma 驱动"]
        end
        subgraph SUP["支撑系统"]
            TS["toolspec + tools"]
            LLM["llm + models"]
            MEM["memory + rollout"]
            COMP["compression + thinklink"]
            EVID["blackboard + artifact + blueprint"]
            PL["plasma + ptc"]
            CTL["steering + pause + supervise + shutdown"]
        end
    end

    subgraph X["外部服务"]
        CS["codeseek MCP stdio"]
        API["LLM Provider API"]
        CHR["browser-control to Chrome"]
        PY["python3 ptc_runner.py / plasma.pyz"]
    end

    TUI --> DISP
    HTTPS --> DISP
    ACP --> DISP
    PROMPT --> DIR
    DISP --> DIR
    DIR --> SA
    DIR --> SUP
    SA --> TS
    TS --> CS
    TS --> CHR
    TS --> PY
    LLM --> API
    DIR --> PROTO
    PROTO --> DISP
```

### 各层说明

| 层 | 组成 | 关键约束 |
|---|---|---|
| 表示层 | `internal/tui`、`internal/http`、`internal/acp`、`main.go` 的 `--prompt` | 表示层只做输入输出与状态投影；业务一律回到 `app.Yagent` |
| 通信层 | `internal/messaging`（publisher + dispatcher + 2 个 consumer）、`internal/protocol` | 每个 consumer 一条队列；`user_help_*` 等 critical 事件旁路；事件类型 22 个 |
| 核心引擎层 | `app.Yagent`（一次性装配门面）→ `Director` + `Planner` → 6 个子 Agent；支撑系统 8 组 | `Init` 由 `sync.Once` 保护；子 Agent 只能经 `delegate_*` 触达 |
| 外部服务层 | codeseek（MCP）、LLM Provider、`browser-control` 驱动的真 Chrome、`python3`（ptc_runner / plasma.pyz） | 全部走子进程或 HTTP；密钥只在 Go 侧 |

> 依赖方向由守卫脚本强制：`internal/agents/director` 不得 import `internal/agents`；
> `toolspec`／`blueprint`／`plasma`／`supervise`／`shutdown` 均为叶子包（见 §18）。

---

## 3. Agent 系统

`internal/agents`（138 项）是 Agent 域主体：Agent 接口、6 个内建画像、执行循环、
Director 门面、便签/artifact/blueprint 工具接线、plasma 驱动器与断点恢复都在这里；
Director 的主循环拆到子包 `internal/agents/director`（非测试 `.go` 受 ≤300 行约束）。

### 3.1 六个内建画像

System prompt 与实现同目录，各自 `//go:embed`；统一导出器是 `internal/agents/prompt_export.go`
的 `LookupPrompt`（不重复 embed）。画像（工具面）唯一定义处是 `internal/toolspec/profiles.go`
的 `BuiltinProfiles()`；`Meta` **不是内建 Agent**，生成职责在 plasma/Python（ADR-15）。
每个画像都 `RequiresExit: true`。

| Agent | prompt 文件 | 核心职责 | 工具面 | grant / deny |
|---|---|---|---|---|
| **director** | `director.prompt.md` | 唯一用户交互点与技术负责人：分析、分步规划、委派、严格评审；绝不改代码 | **26** | grant `fs_read,search_regex,context,tool_load,cog_deep,flow,delegate,external_read,skill,ptc`；deny `fs_write,shell` |
| **coding** | `coding.prompt.md` | 自主软件工程师：完整读写 + shell + 测试验证；可自行委派 browser | **38** | grant 含 `fs_write,shell,cog_reflect,cog_subllm,cog_deep,cog_design,code_semantic,code_graph,checkpoint,external_write`（**唯一拿到 external_write 的画像**）；deny 空 |
| **repo** | `repo.prompt.md` | 只读代码分析师：语义检索 + 调用图 + 审计；可委派 devops | **27** | grant `fs_read,search_regex,code_semantic,code_graph,context,tool_load,cog_deep,flow,delegate,external_read,skill,ptc`；deny `cog_reflect,cog_subllm,cog_design` |
| **chat** | `chat.prompt.md` | 通用问答、解释、常识、创作；无任何文件系统能力 | **18** | grant `context,tool_load,cog_reflect,cog_subllm,cog_deep,flow,skill,ptc` |
| **devops** | `devops.prompt.md` | 运维：`run_bash` 为主 + 只读文件检查；无专用写文件工具 | **21** | grant `fs_read,search_regex,context,tool_load,cog_reflect,cog_subllm,shell,flow,external_read,ptc`（不给 `skill`、不给 `external_write`） |
| **browser** | `browser.prompt.md` | 真 Chrome（CDP）：读页、点击、填表、截图；无 shell、无写文件 | **28** | grant `context,tool_load,browser_observe,browser_act,browser_eval,browser_artifact,flow,ptc` |

委派工具命名规则：内建为 `delegate_<agent>` —— `delegate_repo`／`delegate_coding`／
`delegate_chat`／`delegate_devops`／`delegate_browser`／`delegate_meta`，全部 `tier=hot`；
`delegate_meta` 额外 `serial`，`delegate_repo`／`delegate_chat` 为只读可并发。

### 3.2 Director 与 Planner 主循环

`internal/agents/director`（43 项）按职责分组：

| 分组 | 文件 | 职责 |
|---|---|---|
| 主循环 | `planner.go`、`planner_run.go`、`planner_llm.go` | `Planner` + `RunState` + `PlannerConfig`；单步 LLM 调用；检查点与恢复接线 |
| 压缩 | `planner_compress.go` | 两处 `compression.OverThreshold` 调用（硬阈值 → 紧急压缩／终极压缩） |
| 委派 | `planner_delegate.go`、`planner_delegation_budget.go`、`meta_handler.go` | 委派调度、未委派提醒、Custom Agent 注册表（`List`／`Names` 按字典序） |
| 转向 | `planner_steer.go`、`planner_steer_interrupt.go` | 从 `steering.Mailbox` 取用户新指令，必要时打断流式输出 |
| 容错 | `recovery.go`、`stop_kind.go`、`planner_provider_error.go` | 熔断与重试统计；停止原因词表；provider 错误归类 |
| 状态 | `planner_memory.go`、`planner_rollout.go`、`planner_diag.go`、`metrics.go` | 记忆注入、rollout 写入、诊断与指标 |
| 上下文 | `board_index.go`、`project_context.go`、`toolargs_progress.go`、`exit_payload.go`、`types.go` | 便签索引注入、项目上下文、工具参数流式进度、`agent_exit` 载荷、类型 |

Director 独有机制：

- **未委派提醒**：检测到连续只答不做时提醒委派，配额 3；耗尽后以 `plain_text` 收尾而非报错。
- **熔断器**：`internal/recovery`（closed／open／half-open），阈值不再可配 —— 旧键
  `[llm] circuit_breaker_threshold` 已删除，只剩代码默认 **0 = 关闭**。
- **活动看门狗**：每次委派包在 `activity.WithIdleTimeout` 中（见 §3.9）。
- **每轮预算**：`[agent] max_parallel_delegations`；旧键 `max_delegations_per_turn` 已删除，
  一个 turn 内的 `delegate_*` 次数不再设闸门。

### 3.3 子 Agent 执行循环

`internal/agents/executor.go` 的 `RunAgentLoop(ctx, ExecutorConfig)` 是唯一执行循环：

1. 步级重试（旧键 `[llm] step_retries` 已删除，重试策略只剩 `max_retries`）＋指数退避；
2. 步级压缩检查（`executor.go` 内两处 `OverThreshold`，位于重试循环内部）；
3. 带 `llmTimeout` 的 LLM 调用，流式回调经 `ai_chunk` 事件推出；
4. 抽 `<thought>` 块写入 thinklink；
5. 纯文本回复 → 视配置注入提醒或结束；
6. 工具调用交 `internal/agents/toolbatch` 分批并行；
7. `agent_exit` 立即返回。

`Surface`（`internal/tools/surface.go`）是子 Agent 的**唯一**工具来源（旧的 `Adapters`
列表已删除）。`agent_exit` 的终止判定只有一处：`exitpolicy.Terminate`
（`internal/agents/exitpolicy/exitpolicy.go`）。`agent_exit` 的原始参数受代码默认 **32768 字节**硬上限约束（旧键 `[agent] max_exit_payload_bytes`
已删除；`YAGENT_MAX_EXIT_PAYLOAD_BYTES` 环境变量仍可覆盖），超限被拒绝并回提示让模型重写；
`exit_payload.go` 做解析，`toolresult` 做收尾卸载。

其它执行期文件：`executor_steer.go`（步边界消费转向）、`spawn.go`/`spawner.go`
（子 Agent 实例化与 `ExitSampling` 处理）、`tool_timeout.go`、`tool_budget.go`、
`tool_logger.go`、`toolargs_progress.go`、`module_docs.go`（嵌套文档注入，最多 3 份 / 12 KB）、
`diagnostics.go`、`deps.go`、`ports.go`（窄接口）、`types.go`。

### 3.4 委派模型

```
Planner 的 toolbatch 调用 → directorToolRunner.Call（internal/agents/director_surface.go）
  → 取并发槽（[agent] max_parallel_delegations，池子建在「这一轮 Run 的 toolRunner」上）
  → activity 看门狗
  → delegateTo（internal/agents/director_surface.go）
       packDelegateTask（internal/agents/director.go）：蓝图散文 + 局部文档 + 便签索引 + context_refs
    → SpawnForDelegation 新建子 Agent 实例 → 子 Agent 跑 RunAgentLoop
  → 便签 / artifact / blueprint 落盘
  → FormatForDirector 摘要经 outcome 载体回注 currentMemory
```

- **同步阻塞**：`delegateTo` 用 `withDelegationOutcome` 往 ctx 注入结果槽，子 Agent 同步跑完，
  `recordDelegationOutcome` 回写，再 `injectSubAgentMemory` 注入记忆。
- **并发槽**：`max_parallel_delegations` 默认 2，≤0 归一 2、>8 归一 8；嵌套委派
  （Repo → devops）拥有自己的池子，父 Agent 不会等自己持有的槽。`YAGENT_CONCURRENCY=0`
  是两层并发的统一关闭开关。
- **超时**：委派空闲超时恒由 `[llm] timeout` 推导为 `max(10m, timeout + 5m)`（旧键
  `[agent] delegate_idle_timeout` 已删除）；`delegate_total_timeout`（省略/0 → 20m，负值 = 显式不设上限）
  是 `[agent]` 段里唯一保留的委派超时键；排队等待上限固定 10m（旧键 `delegate_queue_timeout` 已删除），
  **只让排队的那一次调用失败**，已运行的委派继续且结果仍可用。
- **生命周期**：`internal/agents/delegate_lifecycle.go`、`internal/llm/delegate_lifecycle.go`、
  `internal/llm/delegate_queue_progress.go` 负责进度与事件。

### 3.5 Custom Agent 与 plasma 生成

- `delegate_meta` 不再是「Meta-Agent 角色」，而是 **plasma trampoline 驱动器**：调用它即驱动
  `plasma.pyz` 跑编译／校验流水线，Go 侧裁决、Python 侧提议（见 §13）。
- 产出 Agent 名字必须 `snake_case`（`internal/plasma/compile.go` 的 `snakeCasePattern`；注释明写
  「它要拼成 `delegate_<name>` 工具名，字符集受 provider 约束」）。
- 注册后成为永久的 `delegate_<name>` 工具并进 system prompt 的 Custom Agents 段
  （`director_surface.go` 的 `registerCustomAgent`、`customAgentSpec`、`runCustomAgent`）。
- 相关文件：`plasma_meta.go`、`plasma_cli.go`、`plasma_load.go`、`plasma_gate.go`、
  `plasma_behavioral.go`、`plasma_fixture.go`、`plasma_defaults.go`、`trampoline.go`。

### 3.6 只读工具并行

`internal/agents/toolbatch`（`plan.go` 规划 + `run.go` 执行）把同一步内**连续**的只读工具调用
归并为运行组并发执行。判据只有一处：`tools.Adapter.IsReadOnly()`，由
`!Spec.Mutates && !Spec.Serial` 派生。`[agent] max_parallel_readonly_tools` 默认 4
（≤0 → 4，>8 → 8，1 = 严格串行）。同步工具（委派、`ask_user_for_help`、`agent_exit`）
是**串行闸门**：阻塞到工具返回，其间不产生 rollout 更新。

### 3.7 停止与继续三层

| 层 | 机制 | 实现 | 关键性质 |
|---|---|---|---|
| **A 暂停闸门** | 步边界等待，不取消 ctx | `internal/pause`（`From(ctx).Wait(ctx)`） | 恢复是原地继续，不丢上下文；HTTP `pause_task`／`continue_task`、TUI 暂停键 |
| **B checkpoint 重放** | 终止路径只写一条 `agent_checkpoint`（只存派生不出的坐标） | `internal/agents/checkpoint.go`、`git_checkpoint.go`、`resume.go`、`resume_state.go`、`resume_delegation.go` | 恢复**不经过模型**，以同一 `call_id` 的第二条 tool output last-wins 交回，**零 token** |
| **C 降级交接** | `assessReplay` 命中不可重放 → 程序生成交接报告 + `status=degraded` 便签 | `resume_delegation.go` | **降级不是 error**；`status` 词表刻意没有 `paused` |

`internal/agents/resume.go` 的 `ScanResumeCandidates(dir)` 扫描 rollout 目录挑出带中断记录的
会话候选（扫描在 agents，**不在 memory**）；`resume_delegation.go` 复用
`compression.ResolveThreshold(model, 0)` 算重放预算。

### 3.8 运行中转向

`internal/steering/steering.go`：`steering.Mailbox` 邮箱，单条上限 `MaxTextLen = 8000` rune，
满则报 `ErrInterrupt` 触发流式丢弃（TUI 侧 `tui_stream_discard.go`）。投递路径：TUI
`tui_steer.go`／HTTP `POST /api/steer_task`／ACP 无独立入口；消费点在
`planner_steer.go`＋`planner_steer_interrupt.go` 与 `executor_steer.go`（子 Agent 同样可被转向）。
设计细节见 `docs/steering-design.md`。

### 3.9 子包一览

| 子包 / 文件 | 职责 |
|---|---|
| `internal/agents/activity` | 委派活动看门狗：`WithIdleTimeout` 派生空闲/总时长超时；暂停时需显式冻结 |
| `internal/agents/exitpolicy` | Director 与子 Agent 共用的唯一 `agent_exit` 终止判定 |
| `internal/agents/toolresult` | 工具结果收尾 Gate：超 `tool_result_max_tokens` 落 artifact 并回摘要行 |
| `internal/agents/toolbatch` | 只读运行组规划 + 并行执行（无业务依赖的叶子包） |
| `internal/agents/resume.go` 等 | 断点候选扫描与重放/降级判定（见 §3.7） |

---

## 4. 工具系统

### 4.1 toolspec 能力标签

`Spec`（`internal/toolspec/spec.go`）是工具元数据的**唯一声明处**，`Validate()` 强制
其与 `schemas.json` 双向 1:1。

| 字段 | 说明 |
|---|---|
| `Effect` | 位掩码，23 个命名位：`fs_read, search_regex, code_semantic, code_graph, context, tool_load, cog_reflect, cog_subllm, cog_deep, cog_design, fs_write, shell, browser_observe, browser_act, browser_eval, browser_artifact, checkpoint, flow, delegate, external_read, external_write, skill, ptc`；零值在 `Validate()` 是致命错 |
| `Frequency` | `Hot` / `Warm` / `Cold` —— 决定声明是否进 deferred 目录 |
| `Mutates` / `Serial` | `IsReadOnly() = !Mutates && !Serial`，只读并发与串行闸门的唯一判据 |
| `NeedsAuth` / `PathParams` | 授权路径走 `WorkspaceGuard`；不变量：`NeedsAuth == (Effect ∈ authEffects)` |
| `Trunc` | `TruncNormal` / `TruncFirst` / `TruncProtected` → `ToPriority()` 0 / 1 / -1 |
| `Display` | `DisplayFull` / `DisplayCompact` |
| `Brief` | ≤40 rune（`maxBriefRunes`），deferred 目录里的一句话描述 |
| `Build` | `func(*Deps) (ToolFunc, error)`，nil 即报错 |
| `BlocksOnUser` | 要求 `Serial` + `Hot`（如 `ask_user_for_help`） |
| `Callers` | `CallerDirect` / `CallerProgrammatic` / `CallerAll` —— PTC 回调准入 |
| `ModelSlot`、`ResultPaths`、`ResultBudgetExempt`、`Audience`、`Available` / `Describe` / `Inline` | 模型档位、结果路径元数据、结果是否豁免预算、受众门控、动态可用性与展示 |

派生常量（`internal/toolspec/effect.go`）：

- `writeEffects = FSWrite | Shell | BrowserEval | ExternalWrite`：命中即必须 `Mutates=true`；
- `authEffects` 同集合：命中即必须 `NeedsAuth=true`；
- `flowEffects = EffectFlow | EffectToolLoad`：**永远 Hot**，否则模型无法收尾；
- `programmaticForbiddenEffects = Shell | Delegate | BrowserEval`：只能直接调用，PTC 脚本禁调。

由此派生：并发（`IsReadOnly`）、授权（`authEffects`）、分档（`Frequency` + 每步声明预算）、
截断（`Trunc`）、展示（`Display`/`Brief`）。**禁止按工具名手写 switch/白名单**，
由 `scripts/check_no_manual_lookup.sh` 守卫。

### 4.2 schemas.json 的 57 条工具

`internal/toolspec/schemas.json` 顶层为 list，共 **57** 条 = 51 静态 + 6 个 `ptc_*`：

| 族 | 工具名 | 数 |
|---|---|---|
| 文件读写改 + 目录/正则 | `read_file`, `create_file`, `search_replace_in_file`, `delete_file`, `rename_file`, `list_dir`, `print_dir_tree`, `search_by_regex` | 8 |
| codeseek 语义 + 调用图（`RepoAll` = `code_semantic｜code_graph`） | `semantic_search`, `query_code_skeleton`, `query_code_snippet`, `find_function_callee`, `find_function_caller`, `query_call_graph` | 6 |
| 认知族（`CogAll`） | `thinking`, `micro_agent`, `deepthinking`, `design` | 4 |
| Shell | `run_bash` | 1 |
| 流程控制（`flow`） | `agent_exit`, `ask_user_for_help` | 2 |
| 委派（`delegate`） | `delegate_repo`, `delegate_coding`, `delegate_chat`, `delegate_devops`, `delegate_browser`, `delegate_meta` | 6 |
| Git 快照（`checkpoint`） | `git_checkpoint_create`, `git_checkpoint_list`, `git_checkpoint_rollback` | 3 |
| 浏览器（`browser_observe｜act｜eval｜artifact`） | `browser_status`, `browser_open`, `browser_inspect`, `browser_snapshot`, `browser_click`, `browser_fill`, `browser_type`, `browser_press`, `browser_scroll`, `browser_select`, `browser_tabs`, `browser_wait`, `browser_screenshot`, `browser_eval` | 14 |
| 上下文/证据取回（`context`） | `read_note`, `list_notes`, `read_artifact`, `search_artifact`, `read_blueprint` | 5 |
| 元工具 / 技能 | `load_tool`, `use_skill` | 2 |
| PTC（`ptc`） | `ptc_help`, `ptc_write`, `ptc_edit`, `ptc_read`, `ptc_check`, `ptc_run` | 6 |

实现分组（`internal/tools`）：`specs_file.go`、`specs_code.go`、`specs_cog.go`、
`specs_flow.go`、`specs_browser.go`、`specs_ptc.go`、`specs_skill.go`，对应实现文件
`file_operations.go`、`file_edit.go`、`search_operations.go`、`repo_operations.go`、
`system_operations.go`、`flow_control.go`、`cognitive.go`、`deepthinking.go`、`design.go`、
`micro_agent.go`、`cog_budget.go`、`browser_operations.go`、`ptc_operations.go`、
`skill_operations.go`、`mcp_specs.go`。
委派 / git 快照 / context 四工具的 Spec 在 `internal/agents/specs.go`（`registerDelegateSpecs`、
`registerContextSpecs` 与 init 里的 checkpoint 三件套），`read_blueprint` 的 Spec 在
`internal/agents/blueprint_tool.go`，`load_tool` 的 Spec 在 `internal/tools/surface.go`。

### 4.3 工具面与基线快照

- `tools.Surface`（`internal/tools/surface.go`）：按画像解析出该 Agent 的 `Adapter` 列表，
  执行循环只问 `Surface.Lookup`。
- `internal/toolspec/profiles.go`：`ProfileDirector` / `Coding` / `Repo` / `Chat` / `DevOps` / `Browser`
  + `BuiltinProfiles()`，声明 grant/deny、`Promote`/`Demote` 重分档（**按工具的 hot/cold 列表
  配置已删除**，重分档只在代码里）。
- `internal/agents/testdata/tool_surfaces.golden`：6 个内建画像的**工具面快照**（每个 Agent 一行
  `N tools grant=[…] deny=[…]`，随后逐工具一行 `tier=hot|warm|cold` 与 `ro`/`auth`/`serial`/`blocks`）。
  改画像是必然让 golden 一起变，**那个 diff 就是评审物**；用 `-update` 重写。相关测试
  `internal/agents/registry_gate_test.go`。`internal/toolspec/probe.go` 与
  `internal/agents/director_surface.go` 的 `rebuildSurface` 是唯一重建入口。

### 4.4 MCP 外部工具

运行期发现的第三方 MCP 工具**不进** `schemas.json`、不进 golden、不进注册表：

| 项 | 规则 |
|---|---|
| 命名 | `mcp__<server>__<tool>`（`internal/tools/mcp_specs.go` 的 `ExternalToolName`）；校验正则 `^mcp__[A-Za-z0-9_-]{1,59}$`，总长 ≤64 |
| 默认标签 | `Frequency=Cold`（走 deferred 目录 + `load_tool`）、`Trunc=TruncFirst`（大体积可重取）、`Brief` = 描述首句截断 40 rune（`maxExternalBriefRunes`） |
| 能力位 | 无 annotations 的第三方工具**一律落 `EffectExternalWrite`**（fail-safe），于是 `Mutates`/`NeedsAuth` 为真；有只读标注才落 `EffectExternalRead` |
| 通道 | 只经 `Deps.ExternalSpecs` 到达 `Surface.rebuild()`，因此 1:1 对账、golden 探针、plasma 工具池不受污染 |
| 账目 | `ExternalAccount{Total,Registered,Excluded,ByReason}` 记录发现/注册/拒收原因 |

### 4.5 工具调用链

`tools.Adapter.Call`（`internal/tools/adapter.go`）是唯一执行入口：

```
JSON 解析 → WorkspaceGuard.Check / RequestAuth（internal/tools/workspace_guard.go）
  → 危险操作 user_confirm（internal/tools/user_confirm.go，走 user_help_needed/response 事件）
  → 执行 fn
  → Marshal → toolresult.Gate（internal/agents/toolresult/budget.go）
```

- `WorkspaceGuard.Check` 按 `EffectOf` 分派，只有三类分支：Shell / FSWrite / BrowserEval；
  `EffectExternalWrite` 进入 `authEffects` 但尚无专属分派分支（已知缺口：声明与分派尚未对齐）。
- **超预算卸载**：单条工具结果超 `[agent] tool_result_max_tokens`（默认 4000）时，全文落
  artifact 并回一段 `TruncationNote`，模型可 `read_artifact` 取回。
- `Adapter.IsReadOnly()` 由 `!Mutates && !Serial` 派生，被 `toolbatch` 并发判定与
  委派槽判定共用。
- `Adapter.ToToolDef()` 生成 LLM 声明，**必须按名字排序**，否则 provider 的前缀缓存逐条失效。

### 4.6 委派工具

6 个 `delegate_*`（`internal/agents/specs.go` 的 `registerDelegateSpecs` 声明，
`internal/agents/director_surface.go` 执行）：
名称与内建画像 1:1；`delegate_meta` 另走 plasma 驱动器；`delegate_repo`/`delegate_chat` 为
只读可并发；每个 `delegate_*` 都是**同步闸门**。Custom Agent 注册后追加 `delegate_<name>`。

### 4.7 浏览器工具

14 个 `browser_*`（`internal/tools/specs_browser.go` + `browser_operations.go`）经
`internal/browserctl`（14 项）驱动仓库外的 `browser-control` 子进程，再由它控制真 Chrome（CDP）：
`binary.go`（二进制解析）、`spawn.go`（进程启动）、`session.go`、`manager.go`、`policy.go`（安全策略）、
`render.go`、`config.go`、`context.go`、`interfaces.go`。安全约束：`browser_eval` 属
`authEffects`，需用户授权；`[browser]` 段配置启动参数。

### 4.8 PTC

- 6 个工具 `ptc_help` / `ptc_write` / `ptc_edit` / `ptc_read` / `ptc_check` / `ptc_run`
  （Spec 在 `internal/tools/specs_ptc.go`，实现在 `ptc_operations.go`）；
  宿主内核在 `internal/ptc`（18 项），**本包不实现工具、不做 Gate**。
- 开关：`[tools.ptc] enable`（默认 false = 任何工具面都没有 `ptc_*`；旧键是 `enabled`）与
  `python`（解释器，默认 `python3`）。`require_auth`（代码默认 true）与 `timeout` 等旧键已从 TOML 删除。
- 路径：`internal/ptc/paths.go` 的 `rootDir = "/tmp/ptc"`（包内 var，**不是配置键**）→
  `/tmp/ptc/u<euid>/<projectID>/<name>.py`，`namePattern ^[a-z0-9_]{1,40}$`（保留名 `ptc`）；
  同目录另有 `<Dir>/.lock` 与自动生成的 `<Dir>/ptc.pyi`（`stub.go` 的 `RenderStub`，
  从 manifest 生成 TypedDict 返回类型，头部注明勿手工编辑）。
- **L0–L5 静态诊断**：L0 编译 · L1 护栏 · L2 结构 · L3 调用点 · L4 结果字段 · L5 预算预检；
  `CheckSource` 只跑 L0–L5（`spawn runner --check`，**不执行**），`run.go` 的 `precheckSize`
  是写入前 L5 预检。
- 预算值（`internal/ptc/check.go` 的 `DefaultLimits()`，与 `internal/config/ptc.go`
  的默认值逐项对齐）：`MaxScriptBytes=24576`、`MaxLines=800`、`MaxToolCalls=32`、
  `MaxEmitBytes=16384`、`MaxResultBytes=262144`、`MaxDiagnostics=20`、`MaxDiagBytes=4096`、
  `MaxCheckFailures=5`。
- 子进程协议：`proc.go`（JSON-lines RPC 帧 + `frameLimit`）、`run.go`、`cache.go`（校验缓存）、
  `edit.go`（原子编辑）、`manifest.go`、`diag.go`（`BudgetIssues`）。执行
  子进程命令 `python3 -I -S -B` 加 `ptc_runner.py`。

### 4.9 上下文与证据取回工具

5 个（`internal/agents` 内实现，effect=`context`）：

| 工具 | 实现文件 | 作用 |
|---|---|---|
| `read_note` | `read_note_tool.go` | 读黑板书便签全文（分页） |
| `list_notes` | `list_notes_tool.go` | 枚举便签（一行摘要） |
| `read_artifact` | `read_artifact_tool.go` | 按 token 预算分页取回被卸载的全文 |
| `search_artifact` | `search_artifact_tool.go` | 在 artifact 正文里按字面量搜索 |
| `read_blueprint` | `blueprint_tool.go` | 读仓库蓝图的模块/散文段（另有 `blueprint_view.go`） |

### 4.10 deferred tools 与 load_tool

`[tools.deferred]` 段：`enable`（false = 每步都给全量声明，无目录、无 `load_tool`；旧键是**反义**的
`disable`）、`budget_tokens`（每步声明预算，默认 2500；负值 = 不设预算仅按 `Frequency` 分档）。
超预算的 `Warm` 工具按声明体积从大到小降级为 `Cold`。`Cold` 工具的声明只在 `load_tool`
里按需加载；`flowEffects` 永远 `Hot`。目录条目由 `internal/config/deferred_tools.go` 与
`internal/toolspec/queries.go` 提供，`load_tool` 的 `Spec` 与实现都在 `internal/tools/surface.go`
（必须 `Hot` 且 `TruncProtected`，否则模型连「怎么取回 schema」都得先取回）。

---

## 5. LLM 引擎

`internal/llm`（39 项，含 `scripted/`）是唯一的模型调用层。

### 5.1 Engine 接口与装饰器

| 文件 | 作用 |
|---|---|
| `engine.go` | `Engine.GenerateContent(ctx, messages, tools, opts)` 单一签名 |
| `engine_openai.go` | `api_format = "openai"` 兼容实现（OpenAI / DashScope / DeepSeek / vLLM / Ollama 等任何 OpenAI 兼容端点） |
| `engine_anthropic.go` | `api_format = "anthropic"`：自研 Anthropic Messages 引擎（Extended Thinking） |
| `tracing.go` | chat span 与 prompt/completion 正文，唯一观测起点 |
| `messages.go` | `NormalizeMessages`、`MergeConsecutiveAssistants`、`repairToolCallPairs`（**少一条 tool 结果就是 provider 400**）、`dropEmptyMessages`、`ensureValidStart` |
| `tool_arguments.go`、`toolargs_progress.go` | 工具参数流式解析与进度 |
| `llm.go` | `Client`：`SetAgentProvider` / `GetAgentProvider` / `SetToolProvider` / `GetToolProvider` / `SwitchProvider`（受锁保护的运行期覆盖表） |

`Logging`、`Routing`、`Fallback` 都是**同签名装饰器**，可以层层包裹；`app` 的
`assembly_test.go` 强制 RoutingEngine 包装不能丢。

### 5.2 双 api_format 与 provider

- provider = `api_base_url` + `api_key`（或 `api_key_env`，加载期展开一次），没有厂商专属客户端。
- `reasoning_effort`：openai 侧原样透传并置 `thinking={type:enabled}`；anthropic 侧映射
  `thinking.budget_tokens`（low／medium／high／max = 1024／8192／24576／32000，并把
  `max_tokens` 抬到 budget+4096、`temperature` 强制 1.0）。
- `temperature = 0` 恒等于「未设置」（字段被省略，交给服务端默认值）。
- `max_tokens`：调用级覆盖 > provider 级 > 省略（anthropic 侧必填，兜底 8192）。
- 上下文窗口只来自模型目录（`models.ContextWindow`）—— provider 的 `context_window` 旧键已删除；
  TUI 上下文进度条与压缩阈值读的是同一份目录值。

### 5.3 自动路由 RoutingEngine

`internal/llm/router.go`：`TierFast` / `TierBalanced` / `TierHigh`、`ParseTier`、`WithTier` /
`TierFrom`（ctx 传档）。`defaultBaselines`：devops = fast；repo／chat／coding／browser = balanced；
meta／director = high（可被 `[llm.routing.baselines]` 覆盖）。

`[llm.routing] mode = "auto"`（空值也是 auto）启动时按内嵌 benchmark 目录给所有已配置模型打分，
取 top = high-IQ、median = balanced、最低 = fast；每次委派先分类任务难度再选档，
`deepthinking` 恒用高智档。打分口径是候选模型 benchmark 条目的严格交集、
`ai_score = Σ(score × weight)`（DeepSWE / SWE-Bench Pro / GPQA Diamond 权重 1.5）。
可打分候选 < 3 或交集为空时退化为 fixed 行为。`mode = "fixed"` 关闭路由；
TUI 可在运行期切换并把该行写回配置。`app` 侧入口：`SetRoutingMode`、`GetRouteSnapshot`。

### 5.4 韧性与故障转移

| 文件 | 机制 |
|---|---|
| `fallback.go` | provider／模型回退链：`fallback_providers` 支持简写（按声明顺序）与带 `weight` 的完整形式；旧键 `[llm] enable_fallback` 已删除（见下注） |
| `netretry.go` | 瞬时网络错误分类 + 指数退避（引擎级 `max_retries`，总请求数 = 值 + 1；SDK 内建重试被禁用） |
| `call_timeout.go` | 单次调用超时（`[llm] timeout`，默认 10m；运行期优先级 TUI Alt+M 面板 > 配置 > 10m） |
| `slow_call.go` | 慢调用观测 |
| `stream_watchdog.go` | 流式看门狗（分层覆盖不同种类的静默，见 `[llm]` 的流式存活说明） |
| `provider_error.go` | provider 错误归类，供压缩判据（`CompactionReasonProviderError`）与 Director 的 `planner_provider_error.go` 使用 |
| `inflight.go` | 全进程在飞请求上限 `max_in_flight_requests`（默认 8；重试与流式都占槽） |

> `[llm] enable_fallback` 已从 schema 删除，但 `Config.LLM.EnableFallback` 仍是内部字段
> （`internal/llm/llm.go:396` 用它做总闸门），只是不再有 TOML 键：`normalizeLLM`
> （`internal/config/raw.go` 的 `anyFallbackProviders`）从「任一 provider 配了非空
> `fallback_providers`」推导它 —— **配了 `fallback_providers` 即自动启用 failover**
> （旧→新对照见 [config-guide.md](./config-guide.md) §7）。

### 5.5 模型目录 models.json

`internal/models`（`catalog.go` 的 `Load` / `LoadFile` / `ContextWindow` / `Benchmarks`、
`autoupdate.go`、`score.go`）：加载顺序 `~/.yagent/models.json` → 失败回退内嵌
`dist/data/models.json`（`embed.go` 的 `//go:embed dist/data/models.json`）；
`StartAutoUpdate` 在本地缺失或 mtime 超过一周时后台重下并热重载。
按 完整 id → 裸名 → 模糊（Levenshtein）三级查找。唯一消费者是**上下文窗口**
（压缩阈值与 TUI 进度条）与路由打分。

### 5.6 provider 三级覆盖

`config.Config.ResolveProvider(agentName, toolName)`（`internal/config/config.go`）：
① `resolveToolProvider`（`[llm.tools] <tool>`）→ ② `resolveAgentProvider`
（`[llm.agents] <agent>`，识别 director／coding／repo／chat／devops／browser／meta 七个名字）
→ ③ `GetProvider`（`[llm]` 的 `use_provider`）。
`[llm.routing]` 的自动路由在这些静态设置之上；TUI 里手选的模型又在其上。

### 5.7 scripted 引擎

`internal/llm/scripted` 是确定性 `Engine`（生产与测试共用）：identity-keyed step replay、
`CallsFor` / `Calls` 记录、`SetExhaust`。plasma 的阶段 5a 夹具、并发与压缩测试都跑它，
import 约束由 `scripts/check_llm_scripted.sh` 守卫。

---

## 6. 内存系统

`internal/memory`（24 项）；**`LocalMemory` 与 `SharedMemory` 已删除**（见附录 C）。

| 项 | 位置 | 说明 |
|---|---|---|
| `ConversationMemory` | `memory.go`、`context.go` | 多轮复用同一份内存；`IsSubAgent` 段落区分 Director 与子 Agent |
| rollout 写侧 | `rollout_writer.go`、`rollout_types.go`、`rollout_stop.go` | Codex 兼容 JSONL，写 `~/.yagent/data/rollout/<projectID>/`；队列满则阻塞不丢；`rollout_types.go` 持有压缩判据与 stop_reason 常量（含 `CompactionReasonProviderError`） |
| rollout 读侧与回放 | `rollout_reader.go`、`rollout_replay.go`、`rollout_convert.go`、`rollout_checkpoint.go` | `ReadRolloutForReplay(path, ReplayOptions) (*Replay, error)` |
| 会话与上下文 | `rollout_sessions.go`、`rollout_ctx.go` | `generateSessionID`、`WithRolloutSessionID`、`DelegationIDFrom` |
| 断点候选扫描 | **不在 memory**：`internal/agents/resume.go` 的 `ScanResumeCandidates(dir)`，配套 `resume_state.go`、`resume_delegation.go` | 见 §3.7 |

任务数据（与 rollout 分开）由 `internal/datamanager`（5 项，`data_manager.go` + `index.go`）负责：
任务记忆 JSONL 读写 + 索引，5s 防抖刷盘（`NewDataManager` / `Start` / `FlushAll` / `Stop`）。

---

## 7. 事件与消息系统

### 7.1 发布订阅机制

`internal/messaging`（10 项）：`message_publisher.go`（唯一发布口，统一盖 `DelegationID` 与 `Seq`）、
`message_dispatcher.go`（每个 consumer 一条队列，`user_help_*` 等 critical 事件旁路不丢）、
`message_consumer.go`、`message_event.go`（`Event` + `Clone`）、`consumers/`。
客户端集成点是 `app.Yagent.IntegrateMessaging(dispatcher)`；HTTP 每个任务建一个 Dispatcher +
WebSocketConsumer，`defer dispatcher.Shutdown()`。

### 7.2 22 个事件类型

`internal/protocol/agent_events.go` 的 `EventType` 常量（另有 `EventTypeRegistry`、
`EventRenderHints`）：

| 分组 | 事件 |
|---|---|
| 模型与会话 | `model_info`、`status_update`、`thinking` |
| LLM 调用与流式 | `llm_call_start`、`llm_call_end`、`ai_response`、`ai_stream_start`、`ai_chunk`、`ai_stream_end` |
| 工具 | `tool_call_start`、`tool_call_result`、`tool_call_error` |
| 上下文与外部服务 | `context_loaded`、`commit_context_loaded`、`mcp_server_status` |
| 用户交互 | `user_help_needed`、`user_help_response` |
| 任务生命周期 | `task_complete`、`task_paused`、`task_resumed`、`conversation_result`、`conversation_error` |

### 7.3 消费者

`internal/messaging/consumers/` 只剩 2 个：`tui.go`（`TUIConsumer`，读 stdin 写 stdout）与
`websock.go`（`WebSocketConsumer`）。**ACP 不注册 TUIConsumer**——`internal/acp/runner.go`
自己 `RegisterConsumer(s)` 并加 `newPermissionConsumer`，因为注册 TUIConsumer 会把
JSON-RPC 通道吃掉。

### 7.4 protocol 与 agent-events.yaml

`protocol/` 目录只有 `README.md`、`agent-events.yaml`、`agent-events.schema.json`、
`go/agent-events.go`、`ts/agent-events.ts`、`ts/render-mapping.ts`（**没有 `schema/` 目录**）。
名义 SSOT 是 `agent-events.yaml`，生成器 `scripts/protoc-gen-yagent`；但当前
`agent-events.yaml` 已落后于代码（缺 `model_routed`、`context_*_compressed`、`thinklink_entry`），
且 `internal/protocol/agent_events.go` 虽标 `DO NOT EDIT` 却含手写类型，
**不能整体重跑生成器**。运行期事实源是 `internal/protocol/agent_events.go`。

---

## 8. 上下文压缩引擎

`internal/compression`（13 项）：`compressor.go`（第一档编排）、`emergency.go`（第二档）、
`truncate.go`（`OverThreshold` 与 token 预算辅助）、`truncate_results.go`（阈值常量）、
`threshold.go`（阈值解析）、`options.go`（`DefaultOptions`）。

### 8.1 阈值

| 项 | 事实 |
|---|---|
| 软阈值 | `min(模型目录 limit.context × 0.75, context_compression_threshold)`；都无值才 256000。解析优先级：`YAGENT_COMPRESS_THRESHOLD`（调试覆盖）→ `[compression] context_compression_threshold`（配置层，0/没写 = 不进这一档）→ 目录 → `DefaultContextCompressionThreshold`（256000） |
| 硬阈值 | `min(180000, limit.context × 0.90)`（`DefaultContextCompressionHardThreshold`）；低于软阈值时被抬到软阈值 |
| API | `ResolveThreshold(model, configured)`、`ResolveThresholdInfo(model, configured) *ThresholdInfo{Soft,Hard,SoftSource,HardSource,Window}`、`ResolveThresholds`；`Source ∈ {env, configured, catalog, default, soft}` |
| 触发判定 | **唯一实现 `truncate.go` 的 `OverThreshold(messages, prefix, threshold)`（严格大于）**；调用点 4 处：`internal/agents/executor.go` 两处、`internal/agents/director/planner_compress.go` 两处 |
| 计量口径 | 上一步 `Usage.TotalInputTokens` + 本地估算 |

适用范围：Director 与 Repo／Coding／DevOps／Browser；**Chat 与 Meta 永不压缩**。

### 8.2 三档压缩

| 档 | 触发 | 做法 | 实现 |
|---|---|---|---|
| 一档：规则截断 | 软阈值 | 把超预算的工具结果按 `Trunc` 优先级截断（保留 `tool_result_keep_tokens`，默认 200 token） | `compressor.go` + `truncate_results.go` |
| 二档：紧急压缩 | 硬阈值 | 对 Thinklink 的 Thought & Plan 块做 LLM 摘要，替换历史 | `emergency.go` |
| 三档：终极压缩 | 硬阈值 + 开关 + 非空 thinklink 存储 | 用 thinklink 日志**重建**上下文（保留全部 Thought & Plan 块，超预算时由循环保护逐次递减） | `compressor.go` + `internal/thinklink` |

### 8.3 开关与参数

| 配置键 | 说明 |
|---|---|
| `[compression] level` | **唯一**压缩开关：`off` = 不压缩 · `soft` = 只压工具结果 · `full` = 工具结果 + 终极压缩（缺省 `full`） |
| `[compression] context_compression_threshold` | 软阈值配置层；**0 或没写 = 取代码默认**（按模型目录窗口解析）。在 alt+m 模型设置面板的 compression 行设置（留空 = 删键，保存后下次启动生效） |
| `[compression] tool_result_keep_tokens` | 一档截断后每条工具结果保留量；0 或没写 = 200（validate 回填）。同一个 compression 行里设置 |
| `YAGENT_COMPRESS_THRESHOLD` | 调试用环境变量，优先级最高 |
| `[agent] tool_result_max_tokens` | 单条工具结果写入侧预算（默认 4000，超则落 artifact） |

旧段 `[enhanced_commander]` 整节仍然不存在（`enable_context_compression` /
`enable_ultimate_compression` 两个布尔由 `[compression] level` 折算，见 `internal/config/raw.go`
的 `normalizeCompression`；连同早先删除的第三档保留数量上限键）。`[compression]` 段里的两个数值键
由 raw 层就地解码进 `EnhancedCommanderConfig`，0 仍表示取 `internal/compression` 的代码默认
（软阈值 256000、截断保留 200 token）。

---

## 9. Thinklink 日志

`internal/thinklink`（4 项）= `thinklink.go`（存储）+ `thoughtplan.go`（Thought & Plan 解析）。

| 项 | 事实 |
|---|---|
| 存储 | `Store`：`AddUserInput`、`AddThoughtPlan`、`Snapshot`、`Seed`、`Len`、`Count`、`NewStore(maxEntries)`；环形容量 `DefaultMaxEntries = 200` |
| 抽取 | `ExtractThoughtBlocks` / `SplitThoughtBlocks`：正则匹配 `<thought>…</thought>`，把块与正文分离 |
| 解析 | `ParseThoughtPlan` → `ThoughtPlan{Goal, Step, Reason, Plan []PlanItem}`；计划项状态 `[x]` 完成 / `[>]` 进行中 / `[ ]` 待办 / `[-]`；`PlanStatus.Marker()` 回写 |
| 校验 | `ThoughtPlan.Validate()` 返回问题列表：定界符成对、每轮恰一块、`goal` 与 `reason` 非空、至多一条 `[>]` |
| 用法 | 是 Director 与子 Agent **计划数据的唯一来源**，也是第三档（终极）压缩的**重建原料**（`RebuildPrompt(keepPlans)`） |
| 已知痛点 | 解析失败不报错、只静默丢失——块被吞掉后重建材料随之缺失 |

事件侧有 `thinklink_entry`（未登记进 `protocol/agent-events.yaml`，见 §7.4）。

---

## 10. Artifact 存储

`internal/artifact`（10 项）：`store.go`、`format.go`、`summary.go`、`gc.go`。

| 项 | 事实 |
|---|---|
| 摘要预算 | `summary.go` 的 `DefaultBudgetTokens = 500`（**token 口径**，非字节）；`Reduce(fullText, id, budgetTokens)` 产出摘要 + 是否截断 |
| 格式 | `schemaVersion = 2`：写侧恒 2、读侧 1／2 都认；v2 = front-matter（JSON）+ 原文 body（`encodeArtifact` / `decodeArtifact` / `splitFrontMatter`） |
| ID 形态 | `Ref{ID, CharCount}`；ID 形如 `{8 位日期}-{6 位时间}-{8 位 hex}`（`idPattern`）；落盘路径 `{root}/{projectID}/{id}.json`，`projectIDPattern ^[A-Za-z0-9_]{1,128}$` 防目录穿越 |
| 读写 | `NewStore(root)` / `DefaultStore()`、`Save` / `SaveWithKind` / `UpdateSummary` / `Load` / `LoadMeta` / `List` / `LoadFullText` / `TotalLines`；流式读避免大文件全量进内存 |
| 取回 | 工具 `read_artifact`（按 token 预算分页，默认 2000）与 `search_artifact`（整答默认 2500，最多 200 命中）；`[artifact]` 整节已删除，这两个预算固定取 `internal/config/artifact.go` 的代码默认值 |
| GC | `gc.go`：按 TTL（0 = 永不删）与每项目文件配额（0 = 无配额）清理，两者默认都关（`[artifact] ttl` / `max_files_per_project` 旧键已删除）；**仍被便签或消息引用的 artifact 不豁免 GC** |
| 卸载点 | ① 委派结果超摘要预算（`internal/agents/result.go`）；② 单条工具结果超 `tool_result_max_tokens`（`internal/agents/toolresult/budget.go`） |

---

## 11. Blackboard 便签

`internal/blackboard`（14 项）：`board.go`、`note.go`、`handoff.go`、`index.go`、`resolve.go`、
`context.go`、`gc.go`。

| 项 | 事实 |
|---|---|
| 一次委派 = 一张便签 | 便签**正文就是交付物全文**；front-matter 是 `Handoff` 结构（`handoff.go`）；`noteSchemaVersion = 2` |
| 索引派生 | `index.go` 的 `BuildIndex(boardID, opts)` **每次调用重扫磁盘**，索引不进 `ConversationMemory`、不进 rollout——这是它能在压缩后幸存的唯一原因 |
| 索引常量 | 锚点前缀 `IndexHeaderPrefix = "## Board Index ("`（幂等识别）；`DefaultIndexMaxNotes = 12`、`DefaultIndexLineChars = 160`；`IndexOptions{MaxNotes, LineChars}`，`IndexOptionsFromConfig` 负责 0 语义换算（`MaxNotes == 0` 表示**不生成索引**） |
| 读写 API | `WriteNote(NoteInput)`、`ReadNote(boardID, ref)`、`ListNotes(boardID, agent, maxEntries)`；目录 `NotesRootDir()` / `BoardDir` / `AgentDir`，写入走 `AtomicWrite` |
| 工具面 | `read_note` / `list_notes`（`context` 族，`Warm`，`Callers: CallerAll`；`read_note` 结果豁免结果预算闸门，`list_notes` 不豁免） |
| 配置 | TOML 只认 `[blackboard] index_max_notes`（0 关索引）；`index_line_chars`（160）、`summary_max_runes`（1200）、`ttl`（168h）、`max_notes_per_board`（200）**旧键已删除**，固定取代码默认值 |
| 清理 | `gc.go` 按 ttl 与每板上限回收，`context.go` 负责注入用的索引上下文 |

`context_refs` 在委派参数里是**强调而非准入**：引用指向不存在的便签不会被拒绝，只是被忽略。

---

## 12. Blueprint 仓库知识

`internal/blueprint`（39 项）是**唯一的仓库级持久知识写入通道**（KV 仓库记忆与知识注入已于
2026-10-22 整体删除）。

| 项 | 事实 |
|---|---|
| 两层 | **派生层**（目录骨架/依赖边/原子知识，`scan*.go` + `derive.go` + `fold.go` + `merge.go` + `index.go` + `atom.go` + `freshness.go`）**不落盘**，每次从仓库现算；**持久层**（散文，`prose.go` / `section.go` / `doc.go` / `store.go`）落盘 |
| 唯一写通道 | `agent_exit.blueprint[]` → `internal/agents/blueprint_commit.go`；落盘只发生在 Repo/Coding 完成接缝 |
| 版本轮转 | `revisions.go`：`RevisionsKeep = 5`，文件名 `20060102T150405Z-<4 位随机 hex>.md`（字典序即时间序）；`SaveRevision` / `ListRevisions` / `RevisionsDir`；失败只告警不 panic（「删错了必须有 Undo」） |
| 位置 | 真相源 `~/.yagent/data/blueprint/{projectID}/blueprint.md`；工作区副本只在 `export_path` 非空时写出，且那份是幂等导出，**永不是可写源** |
| 读通道 | `read_blueprint` 工具（`internal/agents/blueprint_tool.go`、`blueprint_view.go`）+ 常驻注入 `[blueprint] inject_into = ["director","repo","coding"]`（`[]` = 一处都不注入）；`index_max_tokens`（1000）与 `prose_budget_tokens`（1500）**旧键已删除**，固定取代码默认值 |
| 守卫 | `guard.go`（写入前校验）、`gc.go`、`display.go`、`prosepath.go` |
| 叶子性 | 只依赖 `internal/projectid` 与 `internal/util`，由 `scripts/check_blueprint_leaf.sh` 守卫 |

---

## 13. Plasma

Plasma = **Go 机制层**（`internal/plasma`，35 项）+ **Python 策略层**（顶层 `plasma/`，纯标准库
zipapp，打包为 `dist/bin/plasma.pyz`）。分工铁律：**Go 裁决、Python 提议；LLM 调用与流式始终在
Go，Python 全程不接触 provider、不持密钥、不碰工作区**。设计全文见
[docs/plasma-architecture.md](plasma-architecture.md)。

### 13.1 internal/plasma 关键文件

| 文件 | 作用 |
|---|---|
| `compile.go` | `Compiler{Palette, EscalationApproved}`：`Compile` 跑阶段 1–4，`loadReport` 跑 1–3；横幅常量 `LLMTimeoutMin/Max`、`MaxStepsMin/Max = 1/500`、`ParallelToolsMax = 8` |
| `elaborate.go` | 最小 spec → IR |
| `ir.go`、`diag.go` | IR 结构与诊断码表（单一来源，`PLS-0xx…7xx`） |
| `consistency.go` | 阶段 4：prompt↔schema 参数名对账 + `tokenutil.EstimateTokens` + `ThoughtPlan.Validate` |
| `palette.go` | `PlasmaPalette`：Palette 是只读族，与 `ValidateDynamic`/`ValidateProfile` 同源 |
| `fixture.go`、`fixture_workspace.go` | 阶段 5a：自动生成夹具并用 `llm/scripted` 跑 |
| `link.go`、`store.go`、`manifest.go` | `LoadLink`、store 落盘/读取、能力码清单（发布给 Python） |
| `grade.go`、`report.go`、`suggest.go`、`proposal.go`、`telemetry.go` | 评分、报告、建议、提案落盘、遥测 |
| `render.go`、`workdir.go` | 渲染与 trampoline 工作目录 |

### 13.2 六阶段编译与加载期

| # | 阶段 | 判据来源 | 码族 |
|---|---|---|---|
| 1 | **Parse** | IR schema + 归一化 | PLS-0xx |
| 2 | **Resolve** | 活注册表 `MatchNames`（did-you-mean） | PLS-1xx |
| 3 | **Typecheck** | `PlasmaPalette` + 动态校验同源 + knob 范围 | PLS-2xx |
| 4 | **Consistency** | prompt↔schema 参数名、token 估算、`ThoughtPlan.Validate` | PLS-3xx |
| 5 | **Verify** | 5a 自动生成夹具 + `llm/scripted`（离线）；5b 真 LLM（**只离线**） | PLS-5xx |
| 6 | **Emit** | `util.AtomicWrite` + sha256 + grade + 夹具不可变 | PLS-6xx |

**加载期**（不是阶段）：store → 重算 hash → 复核阶段 2–3 → `LinkPlan` → `Surface.Add`；
加载期**不跑阶段 4**（不做 token 计数），hash 漂移则拒载（PLS-7xx）。

### 13.3 trampoline 与工作目录

`workdir.go`：Go 与 Python 双向交换靠**工作目录里的 JSON 文件 + 退出码**。
退出码契约：`0` 完成、`1` 业务失败、`2` 用法错、`3` 超时被杀、**`4` = 需要一次 LLM 采样**
（`ExitSampling`，正常信号而非协议错误）。文件：`req.json` / `manifest.json`（Go 写）、
`state.json` / `llm_req_NNN.json` / `bundle.json`（Python 写）、`llm_resp_NNN.json` /
`diagnostics.json`（Go 写）。工作目录建在系统临时目录（`os.TempDir` 下 `plasma-*`，0700），
**不落用户仓库**。Go 侧驱动器：`internal/agents/plasma_meta.go`、`trampoline.go`、`spawner.go`。

### 13.4 plasma/ Python 策略层

| 文件 | 作用 |
|---|---|
| `__main__.py`、`cli.py` | zipapp 入口与子命令分发 |
| `generate.py` | 生成候选 Agent 包 |
| `author_fixtures.py` | 自动编写结构夹具 |
| `judge.py` | 评判候选质量 |
| `explain.py` | 解释编译/诊断码 |
| `evolve.py` | 离线进化：遥测 → fitness → 候选 → 编译/夹具/评判 |
| `propose.py` | 运行期提议入口（由 `delegate_meta` 驱动） |
| `contract.py`、`manifest.py`、`sampling.py`、`state.py` | 契约校验、清单读写、LLM 采样请求封装、状态文件 |
| `prompts/generate_seed.md` | 生成阶段的种子提示词 |
| `testdata/contract/`、`tests/` | 契约夹具与 6 个测试模块（`test_contract`、`test_evolve`、`test_generate`、`test_judge`、`test_offline`、`test_propose`） |

### 13.5 CLI

打包 `scripts/build_plasma.sh` → `dist/bin/plasma.pyz`（同步性由
`scripts/check_plasma_pyz_sync.sh` 守卫）。Go 侧子命令（`cmd_plasma*.go`）：
`yagent plasma compile|test|sample|manifest|list|promote|propose|evolve`
（还有 TUI 内的 `tui_plasma.go` / `tui_proposals.go` 入口）。

---

## 14. 外部服务集成

### 14.1 codeseek

| 项 | 事实 |
|---|---|
| 形态 | Rust 子模块 `codeseek/`（独立的 Cargo + TypeScript 工程）：代码索引、语义检索、调用图 |
| 通信 | MCP（stdio JSON-RPC）。服务端每个 MCP 工具都**重新 exec 自身二进制**跑对应 CLI 子命令：stdout/stderr 分离捕获，成功只取 stdout 再 `from_str` → pretty 重排进单个 text 块；日志全部走 stderr 保证 stdout 纯 JSON |
| 分发 | `dist/bin/codeseek` 由 `//go:embed dist/bin/*` 内嵌，启动时解到 `~/.yagent/bin/codeseek` |
| 配置 | `[llm.codeseek] binary_path`（空 = 用解出的内嵌二进制；两者都没有则 MCP 关闭，Agent 退回纯文件工具）；`mcp_args` / `request_timeout` / `ready_timeout` 等旧键已删除，固定取代码默认值（argv `serve --mcp`） |
| 暴露给模型的工具 | 6 个：`semantic_search`、`query_code_skeleton`、`query_code_snippet`、`find_function_callee`、`find_function_caller`、`query_call_graph`（`RepoAll` 能力位） |
| 索引未就绪 | 见 §14.3 的 `ErrIndexBuilding` |

### 14.2 browser-control

`dist/bin/browser-control`（内嵌，解到 `~/.yagent/bin/`）是独立子进程，负责启动与控制真 Chrome
（CDP）。Yagent 侧封装在 `internal/browserctl`（`manager.go`、`session.go`、`spawn.go`、
`binary.go`、`policy.go`、`render.go`、`config.go`、`context.go`、`interfaces.go`）。
`[browser] enable` 缺省 **true**（schema v2 把旧键 `enabled` 改名 `enable`，也修掉了"布尔无默认值、
必须显式写"的零值坑），`Manager.Probe` 只看它和 browser-control 二进制能否解析；任一不满足则
`delegate_browser` 降级为「不可用 + 原因 + 修复建议」。

### 14.3 MCP 客户端（internal/mcp）

`internal/mcp`（7 项）：`client.go`、`manager.go`、`protocol.go`。

| 项 | 事实 |
|---|---|
| 传输 | 只经 stdin/stdout 的 JSON-RPC 与子进程通信，带握手重试退避；**代码里没有 HTTP／SSE transport** |
| 启动 | `Manager.Start` 只**同步 spawn** 子进程；`initialize` / `tools/list` 异步，启动绝不等 MCP |
| 配置 | TOML 只认 `[mcp] enable`（kill-switch `YAGENT_MCP=0`）、`status_line`、`max_tools_per_server`（默认 40，按名字排序截断）；`startup_timeout` / `reconnect_backoff`（5s 起倍增到 5m）/ `max_reconnects`（默认 3，耗尽即 offline）/ `status_max_lines` 等**旧键已删除**，固定取代码默认值 |
| 每 server | `[[mcp.servers]]`：`name`（成为工具名前缀，`codeseek` 保留）、`command`/`args`/`env`、`enabled`、`request_timeout`、`working_dir`、`allow_write`（写类工具默认**根本不注册**）、`read_only`（无 annotations 也信任为只读的名字）、`tools`/`exclude` 白名单 |
| 未就绪语义 | `IsAlive` 只反映 `alive && !stopped`；`initialized=false` 时 `CallTool` 直接返回 `ErrIndexBuilding` + `IndexBuildingMessage`（提示改用 `read_file`/`list_dir`/`search_by_regex`/`print_dir_tree`）。因此**「正在建索引」与「initialize 永久失败」在客户端层不可区分** |

---

## 15. 表示层

### 15.1 TUI

`internal/tui`（123 项）+ `common/`（6）+ `components/`（28）+ `layout/`（1，`engine.go`）。
入口 `internal/tui/tui_helpers.go` 的
`StartTUI(taskFilePath, *app.Yagent, *http.TaskManager, *datamanager.DataManager, *config.Config)`。
Bubble Tea **v2**。

| 分组 | 关键文件 |
|---|---|
| 模型与视图 | `tui_model.go`、`tui_update.go`、`tui_update_keys.go`、`tui_update_commands.go`、`tui_update_tasks.go`、`tui_update_timeline.go`、`tui_update_system.go`、`tui_update_autocomplete.go`、`tui_view.go`、`render.go`、`tui_body.go`、`tui_chrome.go`、`types.go` |
| 交互 | `tui_keymap.go`、`tui_completion.go`、`tui_fzf.go`、`tui_search.go`、`tui_tabs.go`、`tui_dialogs.go`、`tui_history.go`、`tui_tasks.go` |
| 生命周期 | `tui_resume.go`／`tui_resume_list.go`／`tui_resume_stop.go`、`tui_steer.go`、`tui_stream_discard.go` |
| 面板 | `token_panel.go`、`latency_panel.go`、`compress_panel.go`、`tui_dashboard.go`、`tui_startup_cards.go` |
| 引导向导 | `setup.go`、`setup_embed.go`、`setup_keys.go`、`setup_presets.go`、`setup_render.go`、`setup_screens.go`（`tui.RunSetup`） |
| 专题面板 | `tui_plasma.go`、`tui_proposals.go`（plasma 与提案）、`tui_thinklink_fork.go`、`tui_thinklink_fullscreen.go`、`tui_timeline_fullscreen.go`（thinklink 与时间线） |
| 问答（`ask_user_for_help`） | `ask_budget.go`、`ask_keys.go`、`ask_panel.go`、`ask_reader.go`、`ask_state.go`、`ask_wrap.go` |
| profile | `tui_profile.go`、`tui_profile_create.go` |
| 基础 | `i18n.go`、`styles.go`、`anim.go`、`dim.go`、`common/`、`components/`、`layout/` |

任务运行中再次提交会走 steering 邮箱（`tui_tasks.go`），不再静默丢弃。

### 15.2 HTTP 与 WebSocket 服务

`internal/http`（10 项）：`server.go`、`task_manager.go`、`task_executor.go`、`task_gate.go`、
`websocket.go`、`types.go`。端点共 **12 条**（`internal/http/server.go`）：

| 方法 | 路径 | handler |
|---|---|---|
| GET | `/ws` | 匿名（melody 广播） |
| POST | `/api/start_task` | `handleStartTask` |
| POST | `/api/load_task` | `handleLoadTask` |
| GET | `/api/task_status` | `handleTaskStatus` |
| POST | `/api/cancel_task` | `handleCancelTask` |
| POST | `/api/pause_task` | `handlePauseTask` |
| POST | `/api/continue_task` | `handleContinueTask` |
| POST | `/api/steer_task` | `handleSteerTask` |
| GET | `/api/memory` | `handleGetMemory` |
| DELETE | `/api/memory` | `handleClearMemory` |
| GET | `/api/memory/:type` | `handleGetMemoryByType` |
| GET | `/api/history` | `handleListHistory` |

**没有** provider／plasma／blueprint 端点。任务状态四档之外另有 `paused`。
`NewTaskContext` 装配 pause 闸门与 steering 邮箱；每个任务一个 Dispatcher + WebSocketConsumer。
端口 `--port 0` 时从 9800 起自动探测。根级 `task_timeout` 只对 HTTP 模式生效。

### 15.3 ACP 适配层

`internal/acp`（11 项）：`agent.go`（实现 `acpsdk.Agent`：会话表 + 容量 1 的 turnToken 进程级互斥
+ 串行 `sendMu`）、`session.go`（事件 → `session/update`、`resetTurn`）、
**`runner.go`**（与执行体的唯一接缝）、`permission.go`、`plan.go`、`thought_markdown.go`。

```go
type Runner interface {
    Run(ctx context.Context, s *Session, text string) (string, error)
}
```

`NewAppRunner(*app.Yagent)` 是唯一实现；`appRunner.Run` 每轮
`NewDefaultMessageDispatcher` → `NewMessagePublisher` → 注册 `s`(Session) 与
`newPermissionConsumer` → `IntegrateMessaging` → `app.NewTaskRequest(...)`（`WithSessionID` /
`WithProjectDir` / `WithUserMessage` / `WithMemory`）→ `ProcessConversation`；
`defer` 里 `Shutdown` / `WarnDropped` / `Drain(5s)`。**不注册 TUIConsumer**（会吃掉 JSON-RPC 通道）。

> 旧的 `webui/`（Web 前端）与 `vscode/`（VS Code 扩展）目录**已删除**，仓库中不再存在；
> IDE 接入统一走 `yagent acp`（见 `docs/zed-acp.md`）。

---

## 16. 应用启动

### 16.1 main 与装配序列

`main()`（`main.go`）：`util.RecoverPanic` → `models.LoadFile(~/.yagent/models.json)`，
失败回退内嵌 `dist/data/models.json`（`models.Load(distDataFS)`）→
`models.StartAutoUpdate(...)` → `rootCmd.Execute()`（用法错误退出码 2，其余 1）。

三条装配函数形态一致（`runTUI` / `runHTTP` / `runPrompt`，外加 `cmd_acp.go` 的 `runACP`）：

```
logging.Init → initApp()（工作区根 = os.Getwd()，无 --cwd）
  → loadConfigForStartup("<tui|http|prompt>") → llm.NewClient(cfg)
  → app.NewYagent(client) → yagent.SetEmbeddedBinaries(distBinFS)
  → 设置 DisabledAgents / YoloMode / FullYoloMode / ForceQuit
  → yagent.Init(client.Engine, repoPath)   ← sync.Once 一次性装配
```

`Init` 装配 MCP、工具引擎与守卫、子 Agent、Director。追加项：

| 模式 | 追加 |
|---|---|
| TUI | `agents.InitToolLogger()` → `http.NewTaskManager(nil, config.TaskTimeout)` → `datamanager.NewDataManager()` + `Start()` → `shutdown.Install(Config{OnHardExit: tools.KillLiveProcessGroups})` → `tui.StartTUI(...)` |
| HTTP | `logs/server.log` 双写 → `NewDefaultMessageDispatcher()` + `yagent.IntegrateMessaging()` → `http.NewServer(yagent).Run(port)` |
| ACP | 不装配 TUI／HTTP／DataManager；日志走 `logging.ModeTUI` 到 `~/.yagent/logs`，stdout 只有 JSON-RPC |
| setup | `yagent setup` 刻意**不装配** Agent／MCP：配置坏到加载不了时优先进入引导向导 |
| --prompt | `promptOnce` 返回退出码，保证 `logging.Close` / `yagent.Close` / `dispatcher.Shutdown` 都被执行 |

### 16.2 cobra 子命令

| 命令 | 说明 |
|---|---|
| 根（无子命令） | 启动 TUI；带 `-p/--prompt` 走单轮 |
| `tui` | 显式 TUI |
| `http` | HTTP + WS 服务（`--port`，0 = 从 9800 起探测） |
| `setup` | 引导向导（不装配 Agent） |
| `acp` | ACP 适配器挂 stdio（`cmd_acp.go`） |
| `plasma` | `compile` / `test` / `sample` / `manifest` / `list` / `promote` / `propose` / `evolve` |
| `profile` | `list` / `create` / `delete` / `path` / `use`（每个 profile 是一整份 `config.toml`） |

全局持久标志：`-f/--taskfile`、`-p/--prompt`、`-d/--disable-agents`、`-c/--config`、
`-P/--profile`、`-y/--yolo`、`-Y/--full-yolo`、`-Q/--force-quit`。

### 16.3 内嵌资产

```go
//go:embed dist/bin/*            → distBinFS (embed.go)
//go:embed dist/data/models.json → distDataFS (embed.go)
```

| `dist/bin/` 条目 | 说明 |
|---|---|
| `codeseek` | Rust 代码索引引擎（MCP server） |
| `browser-control` | 真 Chrome 驱动（CDP） |
| `fzf` | TUI 模糊查找后端 |
| `ptc_runner.py` | PTC 子进程入口（`python3 -I -S -B` 运行） |
| `plasma.pyz` | Python 策略层 zipapp |
| `1` | 0 字节占位文件（构建脚本刻意放置，保证 `dist/bin` 永不为空） |
| `yagent-profile` | 135 MB 剖析用二进制，**当前仍被 `dist/bin/*` 通配一并嵌入**（待仓库所有者决定是否移出） |

解出：`internal/embedbin` 的 `ExtractBinaries(binFS, "dist/bin")` → **`~/.yagent/bin/`**，
按 md5 checksum 增量安装；权限：`plasma.pyz`／`.py` 类 0700，其余 0755。

### 16.4 关闭序列

TUI 退出路径：`stopSignals()` → `datamanager.FlushAll()` → `Stop()`（`main.go`）。
`internal/shutdown`（2 项，叶子包，只准 stdlib + supervise）负责把信号接到任务取消：
一按取消当前任务，再按硬退（`OnHardExit: tools.KillLiveProcessGroups` 杀掉残留进程组）。
`internal/supervise` 的 `Drain(timeout)` 返回未退出的 goroutine 名单用于告警。
`-Q/--force-quit` 立即退出，不等 codeseek 安全关停。

---

## 17. 配置系统

`internal/config`（50 项）。解析顺序：`--config/-c` → `--profile/-P` → default。

| 项 | 事实 |
|---|---|
| Config 结构 | `Config`（`config.go`）的运行时字段仍是 `Global.LLM` / `Agents.LLM` / `Tools.LLM` / `Routing` / `Agent` / `LLM` / `CodeSeek` / `MCP` / `Browser` / `Blackboard` / `Artifact` / `Resume` / `Blueprint` / `Skills` / `Plasma` / `EnhancedCommander` / `GitCheckpoint` / `TUI` / `TaskTimeout` 等；**TOML 面由 `raw.go` 重新定义**（`[llm]` / `[agent]` / `[tools]` / `[compression]` / `[browser]` / `[mcp]` / `[skills]` / `[blackboard]` / `[resume]` / `[blueprint]` / `[plasma]` / `[git_checkpoint]` / `[tui]`），`normalizeConfig` 一对一映射并填默认值 |
| profile | `profile.go`、`profile_create.go`、`active_profile.go`：**每个 profile 是一整份 `config.toml`，互不继承**；当前 profile 记在 `~/.yagent/active_profile` |
| 写回内核 | `persist.go` 的 `SetKeyInSection(path, section, key, renderedValue)` —— **全仓唯一运行期写回内核**，文本级替换、逐字节保留注释与顺序（禁止整档 TOML 重编码）；`PersistUseProvider` 是其上层 |
| 首次引导 | `setup.go`：`ProviderDraft`、`WriteProvider`、`DeleteProvider`、`providerNameRe ^[A-Za-z0-9_-]{1,64}$`、`SetupReason`（含 `SetupNotNeeded`）、`NeedsSetup(cfg, path, fileCreated, loadErr)` |
| 内嵌默认 | `default_config.go` 的 `//go:embed default_config.toml` |
| 模板 | 仓库根 `config/config.toml` 是带完整注释的键目录，与内嵌默认**同一套键**（改一个就要改另一个） |
| provider 三级 | `ResolveProvider(agentName, toolName)`：工具 → Agent → 全局（见 §5.6） |
| 已删键 | 只有解析无消费者的键已删除；旧配置里残留会在启动时点名并给出替代写法 |
| 分文件 | `deferred_tools.go`、`concurrency.go`、`resume.go`、`mcp.go`、`skills.go`、`ptc.go`、`plasma.go`、`artifact.go`、`blackboard.go`、`blueprint.go`、`llm_timeout.go`、`tool_timeout.go`、`stream_timeout.go`、`defaults.go` |

---

## 18. 关键设计模式与分层校验

### 18.1 硬约束

| 约束 | 内容 |
|---|---|
| 单一交互点 | 只有 Director 面对用户；子 Agent 只能被委派触达 |
| 派生优先 | 并发/授权/分档/截断/展示全部由 `Spec` 派生；**禁止按工具名手写 switch 或白名单** |
| 声明排序 | `ToToolDef()` 必须按名字排序，否则 provider 前缀缓存逐条失效 |
| 工具结果配对 | 每个 `tool_call` 必有且只有一条 tool 结果（少一条就是 provider 400） |
| goroutine | 一律 `supervise.From(ctx).Go(name, fn)`，**禁止裸 `go func()`** |
| 原子写 | 唯一实现在 `internal/util/atomic.go`，其它包不得内联实现 |
| 叶子包 | `toolspec`／`blueprint`／`plasma`／`supervise`／`shutdown` 不得反向依赖业务包 |
| 依赖方向 | `internal/agents/director` 不得 import `internal/agents` |
| director 文件大小 | `internal/agents/director` 的非测试 `.go` **≤300 行**（`MAX_LINES=300`，`PENDING` 名单为空） |
| 锁纪律 | 锁不跨 IO；锁内装配、锁外投递；指针装进 interface 前必须在具体类型上判 nil |

### 18.2 十四道守卫

`scripts/check_all.sh` 的流程：`go build ./...` → `go vet ./...` → **14 道守卫** →
`go test ./...`（`--fast` 只跑 `./internal/...`）→ 可选 `RACE=true` 跑 12 个并发包。

| # | 脚本 | 校验什么 |
|---|---|---|
| 1 | `check_no_manual_lookup.sh` | 手工查表回潮（禁止按工具名手写 switch/白名单） |
| 2 | `check_toolspec_leaf.sh` | 注册表叶子性：`toolspec` 禁 import 任何 yagent 内部包 |
| 3 | `check_no_agents_import.sh` | `internal/agents/director/` 不得 import `internal/agents` |
| 4 | `check_blueprint_leaf.sh` | 蓝图包叶子性 |
| 5 | `check_plasma_leaf.sh` | plasma 叶子性（只许 stdlib + toolspec/util/projectid/tokenutil） |
| 6 | `check_llm_scripted.sh` | `llm/scripted` 引擎 import 约束 |
| 7 | `check_plasma_pyz_sync.sh` | `plasma.pyz` 生成物与源码同步 |
| 8 | `check_supervise_leaf.sh` | 并发域叶子性 |
| 9 | `check_shutdown_leaf.sh` | 停止链叶子性（只准 stdlib + supervise） |
| 10 | `check_no_bare_go.sh` | 禁止裸 `go func()` |
| 11 | `check_file_sizes.sh` | `internal/agents/director/` 非测试 `.go` ≤300 行 |
| 12 | `check_test_hygiene.sh` | 单测卫生 |
| 13 | `check_no_inline_atomic_write.sh` | 原子写单一实现（只有 `internal/util/atomic.go`） |
| 14 | `check_agents_md_size.sh` | 根 `AGENTS.md` 体积棘轮 |

并发包清单（`RACE_PKGS`）：`supervise`、`shutdown`、`memory`、`messaging/...`、`mcp`、
`datamanager`、`http`、`llm`、`toolspec`、`recovery`、`agents/toolbatch`、`tools`。

### 18.3 其它贯穿性模式

- **Adapter 模式**：工具是 `toolspec.Spec` + `Adapter`，执行循环只见 `Surface.Lookup` / `Call`。
- **端口与适配器**：`internal/agents/ports.go` 用窄接口解耦 Agent 与全局上下文。
- **装饰器**：LLM 引擎的 Logging／Routing／Fallback 同签名可叠加。
- **Gate 模式**：`workspace_guard`（边界与授权）、`user_confirm`（人工确认）、
  `toolresult.Gate`（结果预算）三道闸门串联在 `Adapter.Call` 上。
- **证据分层**：便签（瞬态索引）+ artifact（超预算全文）+ blueprint（持久知识）。

---

## 19. 数据流图

### 19.1 任务处理完整数据流

```mermaid
flowchart TB
    U["用户输入"] --> IN["TUI 提交 / HTTP start_task / ACP session prompt / --prompt"]
    IN --> REQ["app.NewTaskRequest → ProcessConversation"]
    REQ --> DIR["Director.Run → Planner.Run 主循环"]
    DIR --> LLM1["llm.Engine 装饰链 Logging → Routing → Fallback"]
    LLM1 --> OUT["文本 或 tool_calls"]
    OUT --> TB["toolbatch 只读并发 或 同步闸门"]
    TB --> AD["tools.Adapter.Call"]
    AD --> G1["workspace_guard → user_confirm"]
    G1 --> FN["工具实现"]
    FN --> G2["toolresult.Gate 结果预算"]
    G2 --> MEM["ConversationMemory 与 rollout JSONL"]
    DIR --> CMP["compression: OverThreshold"]
    CMP --> T1["一档 规则截断"]
    CMP --> T2["二档 紧急压缩"]
    CMP --> T3["三档 终极压缩 基于 thinklink 重建"]
    FN --> EV["artifact 卸载 / blackboard 便签 / blueprint 提交"]
    DIR --> PB["messaging.Publisher → Dispatcher → TUI 与 WebSocket"]
    DIR --> RES["最终回复 agent_exit"]
```

### 19.2 子 Agent 结果分层数据流

```mermaid
flowchart LR
    D["Director"] --> DT["delegate_* 调用"]
    DT --> PK["packDelegateTask: 蓝图散文 + 便签索引 + context_refs"]
    PK --> SUB["子 Agent RunAgentLoop"]
    SUB --> EX["agent_exit exitpolicy.Terminate"]
    EX --> SUM["摘要 artifact.Reduce 500 token 预算"]
    EX --> NOTE["blackboard 便签 正文即交付物"]
    EX --> BP["blueprint 提交 仅 Repo/Coding 接缝"]
    SUM --> INJ["FormatForDirector → injectSubAgentMemory"]
    SUM -->|超预算| ART["artifact.Store → Ref ID"]
    ART --> INJ
    NOTE --> IDX["索引 派生瞬态 只进这一轮 messages"]
    IDX --> INJ
    BP --> BPF["~/.yagent/data/blueprint/projectID/blueprint.md"]
```

---

## 20. 术语表

| 术语 | 英文 | 说明 |
|---|---|---|
| Agent 画像 | Profile | `toolspec.BuiltinProfiles()` 定义的能力与工具面组合；内建 6 个 |
| Director | Director | 唯一用户交互点，负责分析、规划、委派与评审 |
| Planner | Planner | Director 的主循环状态机（`internal/agents/director`） |
| 子 Agent | Sub-Agent | 被委派任务的专用 Agent（repo／coding／chat／devops／browser + Custom） |
| 委派工具 | `delegate_*` | 触发子 Agent 的同步闸门工具，一个工具对应一个目标 Agent |
| 工具面 | Surface | Agent 在某轮可见的 `Adapter` 集合，唯一来源是 `tools.Surface` |
| 能力位 | Effect | `toolspec` 的位掩码，派生并发、授权、截断与分档 |
| 运行组 | Run Group | 同一步内连续只读工具调用的并发执行单元（`toolbatch`） |
| 认知族 | cognitive tools | `thinking`、`micro_agent`、`deepthinking`、`design` 四个自调用工具 |
| 三档压缩 | tiered compression | 规则截断 → 紧急压缩 → 终极压缩 |
| Thinklink 日志 | Thinklink | 用户输入与 Thought & Plan 块的滚动记录，终极压缩的重建原料 |
| 便签 | Note / Board | blackboard 的一次委派交付物；索引派生自磁盘、瞬态不落 memory |
| Artifact | Artifact | 超预算全文的磁盘存储，经 `read_artifact` 分页取回 |
| Blueprint | Blueprint | 唯一的仓库级持久知识（派生骨架 + 散文）；写通道仅 `agent_exit.blueprint[]` |
| 降级交接 | degraded handoff | 重放不可行时程序生成交接报告，`status=degraded`，**不是 error** |
| checkpoint 重放 | replay | 以同一 `call_id` 的第二条 tool output last-wins 交回，零 token |
| 转向 | steering | 运行中向 Director／子 Agent 投递新指令的邮箱 |
| PTC | Programmatic Tool Calling | 模型写 Python 脚本回调用工具，带 L0–L5 静态诊断 |
| Plasma | Plasma | 生成式 Agent 流水线：Go 机制层 + Python 策略层 |
| Trampoline | trampoline | Go 与 Python 之间靠工作目录 JSON + 退出码 4 借 Go 调 LLM 的机制 |
| Rollout | Rollout | Codex 兼容的 JSONL 会话录制与回放 |
| 熔断器 | Circuit Breaker | 连续失败后暂停、半开恢复（`internal/recovery`，默认关闭） |
| MCP | Model Context Protocol | 集成外部服务的 stdio JSON-RPC 协议 |
| 频率分档 | Frequency | `Hot`／`Warm`／`Cold` + 每步声明预算决定 deferred 分档 |

## 附录 A. 关键文件索引

| 包 | 关键文件 |
|---|---|
| `internal/agents` | `types.go`、`executor.go`、`director.go`、`director_surface.go`、`director_adapter.go`、`executor_steer.go`、`specs.go`、`prompt_export.go`、`spawn.go`、`spawner.go`、`trampoline.go`、`resume.go`、`result.go`、`ports.go`、`module_docs.go`、`exit_payload.go`、`blueprint_commit.go`、`blueprint_tool.go`、`read_note_tool.go`、`list_notes_tool.go`、`read_artifact_tool.go`、`search_artifact_tool.go`、`*.prompt.md` |
| `internal/agents/director` | `planner.go`、`planner_run.go`、`planner_llm.go`、`planner_compress.go`、`planner_delegate.go`、`planner_delegation_budget.go`、`planner_steer.go`、`planner_steer_interrupt.go`、`planner_memory.go`、`planner_rollout.go`、`planner_provider_error.go`、`planner_diag.go`、`recovery.go`、`stop_kind.go`、`board_index.go`、`meta_handler.go`、`metrics.go`、`project_context.go` |
| `internal/agents/{activity,exitpolicy,toolresult,toolbatch}` | `activity/activity.go`、`exitpolicy/exitpolicy.go`、`toolresult/budget.go`、`toolbatch/plan.go`、`toolbatch/run.go` |
| `internal/tools` | `adapter.go`、`surface.go`、`workspace_guard.go`、`user_confirm.go`、`mcp_specs.go`、`specs_*.go`（file、code、cog、flow、browser、ptc、skill）、`*_operations.go` |
| `internal/toolspec` | `spec.go`、`effect.go`、`profiles.go`、`profile.go`、`schemas.go`、`schemas.json`、`queries.go`、`probe.go`、`text.go`、`deps.go` |
| `internal/llm` | `engine.go`、`engine_openai.go`、`engine_anthropic.go`、`router.go`、`fallback.go`、`netretry.go`、`call_timeout.go`、`stream_watchdog.go`、`provider_error.go`、`inflight.go`、`tracing.go`、`messages.go`、`llm.go`、`scripted/scripted.go` |
| `internal/memory` | `memory.go`、`context.go`、`rollout_writer.go`、`rollout_types.go`、`rollout_reader.go`、`rollout_replay.go`、`rollout_checkpoint.go`、`rollout_sessions.go`、`rollout_ctx.go` |
| `internal/compression` | `threshold.go`、`truncate.go`、`truncate_results.go`、`compressor.go`、`emergency.go`、`options.go` |
| `internal/thinklink` | `thinklink.go`、`thoughtplan.go` |
| `internal/artifact` | `store.go`、`format.go`、`summary.go`、`gc.go` |
| `internal/blackboard` | `board.go`、`note.go`、`handoff.go`、`index.go`、`context.go`、`resolve.go`、`gc.go` |
| `internal/blueprint` | `scan.go`、`derive.go`、`fold.go`、`merge.go`、`index.go`、`prose.go`、`section.go`、`doc.go`、`store.go`、`revisions.go`、`commit.go`、`guard.go`、`gc.go`、`freshness.go`、`atom.go` |
| `internal/plasma` | `compile.go`、`elaborate.go`、`ir.go`、`diag.go`、`consistency.go`、`palette.go`、`fixture.go`、`link.go`、`store.go`、`manifest.go`、`grade.go`、`proposal.go`、`workdir.go` |
| `internal/ptc` | `paths.go`、`stub.go`、`check.go`、`run.go`、`proc.go`、`edit.go`、`cache.go`、`manifest.go`、`diag.go` |
| `internal/messaging` | `message_publisher.go`、`message_dispatcher.go`、`message_consumer.go`、`message_event.go`、`consumers/tui.go`、`consumers/websock.go` |
| `internal/protocol` | `agent_events.go` |
| `internal/http` | `server.go`、`task_manager.go`、`task_executor.go`、`task_gate.go`、`websocket.go`、`types.go` |
| `internal/acp` | `agent.go`、`session.go`、`runner.go`、`permission.go`、`plan.go`、`thought_markdown.go` |
| `internal/tui` | `tui_helpers.go`、`tui_model.go`、`tui_update*.go`、`tui_view.go`、`setup.go`、`tui_plasma.go`、`tui_steer.go`、`tui_resume.go`、`ask_*.go` |
| `internal/config` | `config.go`、`persist.go`、`setup.go`、`default_config.go`、`default_config.toml`、`profile.go`、`active_profile.go`、`ptc.go`、`deferred_tools.go` |
| `internal/app` | `app.go`、`blueprint_runtime.go`、`plasma.go`、`skills.go`、`mcp.go` |
| `internal/mcp` | `client.go`、`manager.go`、`protocol.go` |
| `internal/browserctl` | `manager.go`、`session.go`、`spawn.go`、`binary.go`、`policy.go`、`render.go` |
| 基础设施 | `supervise/supervise.go`、`shutdown/shutdown.go`、`pause/gate.go`、`steering/steering.go`、`recovery/circuit_breaker.go`、`logging/logger.go`、`tokenutil/tokenutil.go`、`diff/diff.go`、`embedbin/embedbin.go`、`gitinfo/gitinfo.go`、`projectid/projectid.go`、`globalctx/`、`models/{catalog,autoupdate,score}.go`、`datamanager/{data_manager,index}.go`、`skills/`、`telemetry/`、`util/atomic.go` |
| 顶层 | `main.go`、`cmd_acp.go`、`cmd_profile.go`、`cmd_plasma*.go`、`embed.go`、`plasma/cli.py`、`protocol/agent-events.yaml`、`scripts/check_all.sh`、`config/config.toml` |

## 附录 B. 配置示例

> 完整带注释的键目录见 `config/config.toml`；下面只列常用键，**键名与默认值取自 `internal/config/raw.go`
> + `config/config.toml`（schema v2）**。

```toml
[llm]
use_provider = "aliyun"
timeout = "10m"                           # 单次 LLM 调用预算
max_retries = 5
max_in_flight_requests = 8                # 0 = 不限
stream_idle_timeout = "90s"
task_timeout = "30m"                      # 单任务总预算（原根级 task_timeout）
[llm.providers.aliyun]
model = "qwen3-coder-plus"
api_base_url = "https://dashscope.aliyuncs.com/compatible-mode/v1"
api_key_env = "DASHSCOPE_API_KEY"
max_tokens = 28000
[llm.providers.claude]
model = "claude-sonnet-4-5"
api_format = "anthropic"
api_base_url = "https://api.anthropic.com"
api_key_env = "ANTHROPIC_API_KEY"
reasoning_effort = "high"                 # → thinking.budget_tokens = 24576
[llm.agents]                              # agent → provider（原 [agents.llm.<agent>]）
director = "claude"
[llm.tools]                               # tool → provider（原 [tools.llm.<tool>]）
deepthinking = "claude"                   # 工具级覆盖 outranks 所有 Agent 级设置
[llm.routing]
mode = "auto"                             # auto | fixed
baselines = { director = "high" }
[llm.codeseek]
binary_path = ""                          # 空 = 用解出的内嵌二进制
[agent]
yolo_mode = "off"                         # off | workspace | full（取代两个 YOLO 布尔键）
lang = ""
tool_result_max_tokens = 4000             # 0 = 不设写入侧预算
max_parallel_readonly_tools = 4
max_parallel_delegations = 2
delegate_total_timeout = "20m"
meta_retry_count = 5
[agent.max_steps]                         # 取代 6 个 *_max_steps 键
director = 100
coding = 150
repo = 50
chat = 50
devops = 50
browser = 200
[tools.deferred]
enable = true                             # 旧键是反义的 disable
budget_tokens = 2500
[tools.ptc]
enable = false                            # 关 → 所有工具面都没有 ptc_*
python = "python3"
[compression]
level = "full"                            # off | soft | full（取代整节 [enhanced_commander]）
# context_compression_threshold / tool_result_keep_tokens：0 或留空 = 取代码默认（256000 / 200）
[browser]
enable = true
mode = "headless"                         # headless | headed
denied_domains = ["localhost", "127.0.0.1", "169.254.169.254"]
[mcp]
enable = true
status_line = true
max_tools_per_server = 40
[skills]
enable = true
dirs = []
[blackboard]
index_max_notes = 12                      # 0 = 不注入索引
[resume]
enable = true
[blueprint]
enable = true
inject_into = ["director", "repo", "coding"]   # [] = 一处都不注入
[plasma]
enable = true
python = ""                               # 空 = PATH 上的 python3
store = ""                                # 空 = ~/.yagent/agents
evolve_enable = false
[git_checkpoint]
enable = true
agent_branch_prefix = "agent"
auto_merge_on_exit = false
```

## 附录 C. 与旧版的差异

### C.1 已移除的模块与文件

| 旧文档提到的项 | 现状 | 替代 |
|---|---|---|
| `internal/knowledge/`（`KnowledgeInjector`） | **已删**（2026-10-22 知识注入整体删除） | 仓库级知识只剩 `internal/blueprint`；对话前注入不再存在 |
| `internal/browser/`（go-rod `BrowserManager`） | **已删** | `internal/browserctl` + 外部 `browser-control` 子进程驱动真 Chrome |
| `internal/tools/browser/`（10 个工具目录） | **已删** | `internal/tools/specs_browser.go` + `browser_operations.go`（14 个工具） |
| `consolidation_worker.go`、`repo_memory.go`、`knowledge_hook.go` | **已删** | 无（异步记忆整理与仓库记忆缓存整体移除） |
| `SharedMemory` / `LocalMemory` | **已删** | 只剩 `ConversationMemory` + rollout；跨 Agent 证据走 blackboard／artifact |
| `internal/agents/tools.json`（26 工具） | **已删** | `internal/toolspec/schemas.json`（57 条）＋ `Spec` 注册表 |
| `vscode/`、`webui/` | **已删** | IDE 接入走 `yagent acp`；HTTP + WS 只服务外部集成 |
| 多个 messaging consumer | **已删到只剩 2 个** | `consumers/tui.go`、`consumers/websock.go`；ACP 自建 consumer |
| `protocol/schema/` 目录 | **不存在** | `protocol/agent-events.schema.json` + `go/` + `ts/` |
| 内建 Meta-Agent 角色（`MetaAgent` 门面与 `delegate_meta` 旧实现） | **已删** | `delegate_meta` 现为 plasma trampoline 驱动器；生成职责在 Python |
| 配置面：`[global.llm]` / `[agents.llm.*]` / `[tools.llm.*]` / `[routing]` / `[codeseek]` | **已删**（schema v2 合并） | `[llm]` 一棵树：`[llm.providers.*]`、`[llm.agents]`、`[llm.tools]`、`[llm.routing]`、`[llm.codeseek]` |
| 配置面：`[enhanced_commander]` 整节（含 `enable` 双开关） | **已删** | `[compression]`：`level = "off" \| "soft" \| "full"` 与两个数值键 `context_compression_threshold` / `tool_result_keep_tokens`（0 或留空 = 取代码默认） |
| 配置面：`[artifact]` 整节、`[agent]` 6 个 `*_max_steps`、`[agent]` 的 `full_yolo_mode` | **已删** | 预算固定取代码默认值；步数改 `[agent.max_steps]`；YOLO 折成 `[agent] yolo_mode` 枚举 |
| 工具级 hot/cold 配置列表 | **已删** | 重分档只在 `profiles.go` 的 `Promote`/`Demote` |
| 嵌套 `internal/**/AGENTS.md` | **已删**（2026-12-27） | 开发规范与坑索引统一在根 `AGENTS.md` |

### C.2 主要新增子系统

`internal/plasma`（生成式 Agent 机制层）、`internal/ptc`（PTC 宿主内核与 6 个 `ptc_*` 工具）、
`internal/acp`（ACP 适配层）、`internal/steering`（运行中转向）、`internal/pause`（暂停闸门）、
`internal/blueprint`（唯一仓库级持久知识）、`internal/blackboard`（跨 Agent 便签）、
`internal/browserctl`、`internal/skills`、`internal/supervise` / `internal/shutdown`（结构化并发与
停止链）、`internal/telemetry`（OTLP 导出）、`internal/globalctx`、
`internal/agents/testdata/tool_surfaces.golden`（工具面基线快照）、14 道守卫脚本。

### C.3 数字修正

| 项 | 旧文档 | 现在 |
|---|---|---|
| 工具数 | 26（`tools.json`） | **57**（51 静态 + 6 个 `ptc_*`） |
| 事件类型 | 19 种 | **22** |
| 浏览器工具 | 10 个（`internal/tools/browser/`） | **14** 个 `browser_*` |
| 内建 Agent | 6 子 Agent + 1 编排器 + Meta-Agent | **6 个内建画像**（Meta 已不是内建 Agent）+ plasma 生成的 Custom Agent |
| internal 一级包 | — | **38** |
