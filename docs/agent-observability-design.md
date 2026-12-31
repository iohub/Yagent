# Agent 可观测性设计（对标 OTel GenAI 语义约定）

yagent 已经有一批**各自为政**的观测设施：slog 文本日志、四类独立日志文件、rollout JSONL
事件流、进程内事件总线、plasma telemetry 账本。它们都不缺"记录"，缺的是**关联**——没有
一样东西能把「第 3 轮 Director 那次 LLM 调用」和「它派出去的 coding 子 Agent 里那次
run_bash」串到同一条链路上。本文设计一个零外部依赖的 `internal/telemetry` 包，用已贯通的
`ctx` 做 trace 载体，把现有埋点**转接**成 OTel GenAI 语义约定（v0.1.0，Development）形状的
span / metric，默认落本地 JSONL，OTLP 导出留作可选项。**本文不落代码**，所有内容均为拟议方案。

| 项 | 值 |
|---|---|
| 适用模块 | `internal/telemetry`（新包）、`internal/agents`、`internal/agents/director`、`internal/llm`、`internal/memory`、`internal/messaging`、`internal/logging`、`internal/http` |
| 关键类型 | `telemetry.Tracer`、`telemetry.Span`、`telemetry.Meter`、`telemetry.SpanExporter`（拟）、`genai.Mapper`（拟） |
| 关键常量与开关 | `YAGENT_TELEMETRY=off\|local\|otlp`、`YAGENT_TELEMETRY_CONTENT=off\|ref\|full`（默认 off；`config.toml` 的 `[telemetry] content` 与 TUI 设置项优先）；沿用 `llm.Tier`（`internal/llm/router.go:16`）、`llm.TokenUsage`（`internal/llm/engine.go:65`） |
| 对照规范 | OTel GenAI Semantic Conventions v0.1.0（Status: Development），仓库 github.com/open-telemetry/semantic-conventions-genai |
| 证据来源 | 基于仓库当前代码实测（非推断） |

## 目录

1. [背景与目标](#1-背景与目标)
2. [现状：已有观测设施与三个缺口](#2-现状已有观测设施与三个缺口)
3. [参考规范：OTel GenAI 语义约定](#3-参考规范otel-genai-语义约定)
4. [设计原则](#4-设计原则)
5. [分层架构](#5-分层架构)
6. [Span 模型：一次 task 一条 trace](#6-span-模型一次-task-一条-trace)
7. [埋点位置清单](#7-埋点位置清单)
8. [Metrics 与 Evaluation](#8-metrics-与-evaluation)
9. [导出、采样、成本与隐私](#9-导出采样成本与隐私)
10. [分阶段落地 P0/P1/P2](#10-分阶段落地-p0p1p2)
11. [风险与验证](#11-风险与验证)
12. [一句话总结](#12-一句话总结)
- [附录 A：事实锚点索引](#附录-a事实锚点索引)
- [附录 B：内部属性 → gen_ai.* 映射表](#附录-b内部属性--gen_ai-映射表)
- [附录 C：Go Agent 接入 OpenTelemetry 的三条路径](#附录-cgo-agent-接入-opentelemetry-的三条路径)

## 1. 背景与目标

yagent 是**本地优先**的 LLM Agent 运行时：一个 Director 主循环（`planner_run.go:43`）按需
`delegate_*` 出子 Agent，子 Agent 各自跑自己的工具调用循环（`executor.go:270`），三层
（Director → 委派工具 → 子 Agent）在**同一个进程**里同步嵌套，还会被并发工具批
（`internal/agents/toolbatch/run.go:67`）和并行委派打散。这种形状下"某次调用慢在哪 / 贵在哪 /
失败了哪一环"靠读四份日志文件拼，成本极高。

目标：

1. **可关联**：一次 task 一条 trace；LLM 调用、工具执行、委派、恢复都挂在同一条链上。
2. **可对标**：span 名 / 属性 / 指标名对齐 OTel GenAI 语义约定，将来接 OTLP 不用重写语义层。
3. **零新增依赖也能跑**：不引入 `go.opentelemetry.io/otel`，默认导出到本地 JSONL。
4. **不污染**：TUI 独占 stdout、ACP 的 stdout 是 JSON-RPC 通道，遥测绝不能往这两个流写。

## 2. 现状：已有观测设施与三个缺口

### 2.1 已有设施（五套，互不关联）

| 设施 | 位置 | 现状要点 |
|---|---|---|
| 全局 slog | `internal/logging/logger.go:47` | `slog.NewTextHandler`。`ModeTUI` 只写文件、永不 stdout/stderr（`:75-76`）；`ModeHTTP` 写 `MultiWriter(stderr, 文件)`（`:78-80`）；未知 mode 落文件（`:82-84`）。**无轮转** |
| 独立日志家族 | `internal/llm/llm.go:143`（`llm-<date>.log`，文件路径 `:29`）、`internal/agents/tool_logger.go:125`（`delegate-<date>.log`）、`:163`（`tool-<date>.log`）、`internal/util/crash.go:52`（`crash-<date>.log`） | 每类各开各的文件、各写各的格式；`LogLLMContent` 无条件写原文 |
| rollout JSONL | `internal/memory/rollout_types.go:9-13`（`RolloutEnvelope{Timestamp,Type,Payload}`）、`:15-30`（`SessionMeta` 16 个字段）、`rollout_writer.go:221`（`writeEnvelope`）、`:293` 起 11 个 `Write*`（`WriteSessionMeta`/`WriteAgentCheckpoint`/`WriteTurnContext`/`WriteResponseItem`/`WriteEventMsg`/`WriteRunComplete`/`WriteRunAborted`/`WriteCompacted`/`WriteTokenCount`/`WriteTokenCountWithDiag` 等） | 唯一带**结构化恢复语义**的流。写循环批量化：队列 256 / 批 32 / 20ms（`rollout_writer.go:38-43`）；满了**阻塞生产者**（背压，绝不丢记录） |
| messaging 事件总线 | `protocol/go/agent-events.go:13-34`（22 个 `EventType`）、`internal/messaging/message_dispatcher.go:208`（`Publish`）、`:179`（`Dropped()`）、`message_publisher.go:65`（`publish` 统一盖坐标） | 面向 UI 的实时事件；每消费者有界队列，满了丢弃并计数（`message_dispatcher.go:107`） |
| plasma telemetry | `internal/agents/telemetry.go:15`（`DelegationMetrics` 20 字段）、`:65`（`PlasmaTelemetrySink`）、`:96`（`emitDelegationMetrics`）；旁路 `internal/agents/director/metrics.go:10` `MetricsCollector` | 委派级账本，一行一次 `AppendTelemetry` 落 `~/.yagent/agents/telemetry.jsonl`，供 plasma 离线进化用 |

### 2.2 缺口①：没有标准的指标出口

`go.mod` 无 `opentelemetry` / `prometheus` / `zap` / `zerolog` / `sqlite` 任何依赖；HTTP 侧
只挂了两个 gin 中间件（`internal/http/server.go:59-62`：`Recovery` + `LoggerWithConfig`
（`SkipPaths: /api/task_status`）），**没有 `/metrics` 端点**。`director.MetricsCollector`
（`metrics.go:10`）只有一个 map + 一个 `enabled` 布尔，生产侧仅 `RecordLLMDuration`
（`:25`）这一路真在记账，其余字段是死账。

### 2.3 缺口②：没有 trace_id 传播

三处证据互相对照即可确认这条链是断的：

- **`Event.TraceID` 是死字段**：定义在 `internal/messaging/message_event.go:71`，生产代码
  从不赋值，只有 `Clone` 在 `:187` 原样拷贝一次。
- **rollout 承载不了 trace**：`RolloutEnvelope`（`rollout_types.go:9-13`）只有 `timestamp`
  / `type` / `payload` 三个字段，**没有 trace 字段**；11 个 `Write*` 方法**全都不接 ctx**
  （`rollout_writer.go:293` 起），即使 ctx 上有 trace 也取不到。
- **日志只有进程级坐标**：`logging` 只有 `currentTaskID`（`logger.go:29`，`SetCurrentTaskID`
  在 `:180`，用于目录路由 `GetTaskLogDir:171`），它区分任务但**区分不了同任务内的并发
  子 Agent**，也没有 span 概念。

### 2.4 缺口③：没有 cost / latency / depth 字段

`TokenUsage`（`internal/llm/engine.go:65`）有 6 个 token 字段（含 2 个 cache 字段与
`TotalInputTokens`），`Response`（`:78-81`）只有 `Choices` + `Usage`：**没有 latency、没有
cost、没有 provider 名**。耗时只能由调用点自己 `time.Since`（`planner_llm.go:124`、
`executor.go:187`）。委派深度同样没有字段——`SessionMeta` 靠 `DelegationID` +
`ParentSessionID`（`rollout_types.go:20-21`）两个 ID 隐式表达层级，没有显式 `depth`。

## 3. 参考规范：OTel GenAI 语义约定

**规范已整体迁移**：原 `opentelemetry.io/docs/specs/semconv/gen-ai/` 已是 Moved 存根页，正文
迁到 **github.com/open-telemetry/semantic-conventions-genai**（文档按 operation 拆分成
`docs/gen-ai/*.md` + `registry/`）。Schema URL 形态为
`https://opentelemetry.io/schemas/semconv-genai-dev/X.Y.Z-dev`。当前版本 **v0.1.0，
Status: Development** —— 意味着定名可能变，本文因此要求所有 `gen_ai.*` 字符串集中在
映射层单文件里 pin 住（见 §5）。

### 3.1 核心 span

| 项 | 规定 |
|---|---|
| span 名 | `gen_ai.invoke_agent.internal`，kind **INTERNAL**（agent 在进程内被调用）；远程调用走 `gen_ai.client.invoke_agent` |
| `gen_ai.operation.name` | 三档：`invoke_agent` / `invoke_workflow` / `invoke_{framework_entrypoint}` |
| Span name 格式 | 优先 `{operation.name} {gen_ai.agent.name}` |
| Entity | `gen_ai.main_agent` |

### 3.2 属性分级

| 级别 | 属性 |
|---|---|
| Required | `gen_ai.operation.name` |
| Conditionally Required | `error.type`（Stable）、`gen_ai.agent.name`、`gen_ai.agent.description`、`gen_ai.agent.invocation.root`、`gen_ai.conversation.id`、`gen_ai.data_source.id` |
| Recommended | `gen_ai.request.model`、`gen_ai.response.finish_reasons`、`gen_ai.usage.input_tokens`、`gen_ai.usage.output_tokens` |
| Opt-In | `gen_ai.input.messages`、`gen_ai.output.messages`、`gen_ai.system_instructions`、`gen_ai.tool.definitions`，以及各自的 `*_ref` 变体 |

另有 `gen_ai.agent.id`、`gen_ai.provider.name` 列在 registry 的属性表中（非本 operation 独有）。

**硬约束（照抄规范，实现时不得变通）**：

1. `gen_ai.agent.name` **MUST 低基数**——不许把模型名、task 文本、随机 ID 塞进去，也**禁用
   框架默认类型名**（不能所有 agent 都叫 `planner`）。
2. `gen_ai.agent.invocation.root` **只在根置 `true`，不置 `false`**（缺省即非根）。
3. `gen_ai.request.model` **只在单模型 agent 才填**。yagent 的 Director 走 `RoutingEngine`
   （`internal/llm/router.go:328`，`GenerateContent:338`）按 `TierFast/TierBalanced/TierHigh`
   （`router.go:19-21`）三档路由 —— **Director 不填**，模型名归 LLM span。
4. **target 类操作上，`agent.name` MUST NOT 从外层上下文传播**。

### 3.3 registry 规模与易踩的改名

registry 侧是 **12 spans / 11 events / 20+ metrics** 的清单（逐个列名见规范仓库
`registry/`）。events 里包含 `gen_ai.evaluation.result`：它**应挂到被评测的那个 span 下**，
或至少带上 `gen_ai.response.id` 才能定位。

> ⚠️ **旧名已失效**：`gen_ai.client.token.usage` 与 `gen_ai.agent.duration` 在新仓库里
> **不存在**了。按旧博客 / 旧 SDK 常量写会静默丢指标（采集端订阅不到），因此本文 §8 的
> 指标名一律以"落地时按 `registry/` 快照核对并写进 `pin.go`"为准。

## 4. 设计原则

**① 沿用 `ctx` 做 trace 载体，不新造传递通道。**
ctx 已经全程贯通三个嵌套层次，这是本方案能"零侵入"成立的前提：

```text
Director  Planner.Run(ctx)            planner_run.go:43
   LLM    WithTimeout(step.ctx) ──┐   planner_llm.go:105
          GenerateContent(llmCtx) ─┴─ planner_llm.go:109
   工具    Tools.Call(callCtx)         planner_delegate.go:137
   委派    delegateTo → agent.Run(ctx) director_surface.go:139 → :172
子 Agent  RunAgentLoop(ctx)            executor.go:270
   LLM    WithTimeout(ctx)            executor.go:687
          GenerateContent(llmCtx)      executor.go:692
   工具    ad.Call(toolCtx)             executor.go:214
  传输层   NewRequestWithContext       engine_anthropic.go:352
```

于是只需在**装配点往 ctx 塞一个 span**，下游 `From(ctx)`（nil-safe，形状照
`pause.From` `internal/pause/gate.go:88`）就能取回来当父 span —— 不改任何一个函数签名。

**② 内部稳定模型 ⟂ OTel 字段名。**
`internal/telemetry` 里只出现自己的中性结构（`Span.Kind`、`Span.Attrs map[string]any`、
`Metric.Name`），**`gen_ai.*` 字符串只许出现在 `internal/telemetry/genai/` 一个包内**。
理由：v0.1.0 是 Development 版本，改名是既定风险；集中一处才能一次改完并在 `pin.go` 里
写死版本号。附带的收益是内部模型可以保留 yagent 特有的东西（`tier`、`delegation_id`、
`retry.count`），不用挤进规范属性。

**③ 零依赖可跑 + 可选导出。**
默认走本地 JSONL；OTLP（P2）是编译期以外的可选项，**不把 OTel Go SDK 拉进主链**。
同时硬性保证：遥测写**文件**，永不写 stdout —— TUI 独占 stdout，ACP 的 stdout 是
JSON-RPC 通道（`docs/acp-adapter-research.md:80` 那组约束里"agent MUST NOT 向 stdout 写
任何非合法 ACP 消息"）。

## 5. 分层架构

```text
             业务层（只做一件事：给 span 起个名 + 挂几个属性）
  internal/agents/director   internal/agents   internal/llm   internal/http
        │ planner_run.go:43      │ executor.go:168   │ GenerateContent  │ server.go:59
        └───────────────────────┴───────────────────┴──────────────────┘
                                      │  只依赖接口
                                      ▼
  ┌──────────────────────────────────────────────────────────────────────┐
  │  internal/telemetry        （新包，零外部依赖，只 import 标准库）        │
  │    model.go   Span{Name,Kind,TraceID,SpanID,ParentID,Attrs,Events,Links}│
  │    tracer.go  Start(ctx,name,kind,opts) → (ctx, *Span)；From(ctx) 取当前 │
  │    meter.go   Counter/Histogram/Gauge + 低基数标签检查                    │
  │    store.go   有界队列 → 批量 → <session_id>.jsonl（无 session 回退日期）│
  └──────────────────────────────────────────────────────────────────────┘
                                      │  唯一的翻译层
                                      ▼
  ┌──────────────────────────────────────────────────────────────────────┐
  │  internal/telemetry/genai      全仓唯一出现 gen_ai.* 字符串的位置        │
  │    genai.go   invoke_agent / chat / execute_tool 三种 span 的落值       │
  │    pin.go     const SemconvVersion = "0.1.0-dev" + 全部字段名常量       │
  └──────────────────────────────────────────────────────────────────────┘
                                      │
                    ┌─────────────────┴──────────────────┐
                    ▼                                    ▼
        本地 OTLP JSON 信封（P0 默认）      OTLP exporter（P2，可选、可裁剪）
        ~/.yagent/data/traces/<session_id>.jsonl  不引 OTel Go SDK：自带 OTLP JSON 信封编码
```

**为什么不把 OTel Go SDK 拉进主链**：主链现在只有 `gin` / `melody` / 两个 provider SDK 这种
"必须"依赖；`go.opentelemetry.io/otel` + `sdk` + `otlp` exporter 会一次带进 10+ 个模块，
且它的 `TracerProvider` 是**全局单例 + 启动期装配**的形状，与 yagent 按 task 装配 ctx
（`internal/http/task_gate.go:38` `NewTaskContext`）的并发多任务模型不搭。改成零依赖的内
部模型，导出器就是"一个 Reader 罢了"，随时能换。

> 生态里其实有**三条现成的接入路径**（框架中间件 / GenAI 埋点库 / 手动 SDK 插桩），本方案
> 三条都不采用 —— 逐条对比与取舍理由见**附录 C**；那三条路径里的工程纪律（Resource
> `service.name`、token 可用性、内容 opt-in、基数 allowlist）已被逐条吸收进 §8 / §9。

## 6. Span 模型：一次 task 一条 trace

```text
trace_id = 7f3a…（gen_ai.conversation.id = task_id）

invoke_agent director                    INTERNAL  planner_run.go:43      [root=true]
├─ chat {model}                          CLIENT    planner_llm.go:109    attrs: model/usage/finish_reason
├─ execute_tool delegate_coding          INTERNAL  director.go:852       attrs: tool.name
│  └─ invoke_agent coding                INTERNAL  director_surface.go:139→:172
│     ├─ chat {model}                    CLIENT    executor.go:692
│     ├─ execute_tool read_file          INTERNAL  executor.go:168
│     ├─ execute_tool read_file          INTERNAL  executor.go:168       ← 并行批：兄弟
│     └─ execute_tool run_bash           INTERNAL  executor.go:168
├─ chat {model}                          CLIENT    planner_llm.go:109
└─ execute_tool agent_exit               INTERNAL  director.go:852
```

要点：

1. **turn 级不做 span**。每一轮 step 都开 span 会把 span 数乘上十几倍、把树的层级压平，
   丢掉的正是"一次 task 的因果链"。step 级信息用 **span event**（`span.AddEvent("step",
   {step:i})`）与指标承载。阶跃边界锚点：`planner_run.go:170`（Director 轮次 for）、
   `executor.go:471`（子 Agent 轮次 for）。
2. **恢复用 `Span.Link` 指回原 trace**。恢复/续跑（`internal/pause/gate.go` 的暂停-恢复、
   `internal/datamanager` 的落盘-重放）会产生一条**新 trace**，用 Link 关联原 trace 而不
   假装同一条 —— 否则同 trace 里出现两段不连续的 span 序列，采集端会算出错误的 duration。
3. **并行工具批的父子关系自动正确**。`toolbatch.RunWithHooks`
   （`internal/agents/toolbatch/run.go:67`）把父 ctx 传给每个元素的 `exec`，每个元素在里面
   `Start(ctx,…)` 就自然挂成兄弟 span，**不需要任何额外 bookkeeping**；串行段走无 goroutine
   快路径（`:75` 起的 `parallel < 1` 归一化），行为与现在一致。
4. **子 Agent 是同进程同步调用，不是子进程**。`delegateTo` 里
   `result, err := agent.Run(ctx, packedTask)`（`director_surface.go:172`）是直接函数调用，
   所以子 `invoke_agent` span 是父 span 的**真子节点**，不需要 `gen_ai.client.invoke_agent`
   那套远程语义，也不用处理跨进程 header 注入。
5. **`gen_ai.request.model` 的处理**（对应 §3.2 硬约束 3）：Director span **不填**模型名
   （走三档路由）；子 Agent 若也走路由则同样不填；`chat` span 一律填真实模型（
   `Engine.Model()`，`engine.go:250`）。
6. **`gen_ai.agent.name` 的取值**必须是稳定、有限的一小组字符串：`director` 与
   `delegateTargets()` 的 target 名（`coding` / `security_auditor` / `meta` …）。禁止把
   Custom Agent 的用户自定义名直接塞进去（那会打爆基数）—— 后者改用
   `gen_ai.agent.id` 承载。

## 7. 埋点位置清单

| # | 位置（已核实） | 埋什么 | 备注 |
|---|---|---|---|
| 1 | `internal/agents/director/planner_run.go:43` | root `invoke_agent` span 起止（`defer span.End()`）；`gen_ai.agent.name=director`、`invocation.root=true`、`conversation.id` | 轮次 for 在 `:170`；轮次只加 span event 不加 span |
| 2 | **新增** `internal/llm/tracing.go` 的 `TracingEngine` 装饰器 | 每次 `GenerateContent` 一个 `chat {model}` CLIENT span，填 usage / finish_reasons / 耗时 | 形状照 `LoggingEngine`（`internal/llm/llm.go:169`，`GenerateContent:179`）；装配点照 `llm.go:344/374/699` 那三处 wrap。Engine 是唯一 LLM 汇点（`engine.go:244-246`），装饰器加在这里一次覆盖全部 provider |
| 3 | `internal/agents/executor.go:168` `runToolCall` | 子 Agent 侧 `execute_tool` span | 已有 `startTime := time.Now()`（`:187`）、`logToolCall`（`:224`，定义 `:1071`）—— 耗时现成，直接复用 |
| 4 | `internal/agents/director.go:852` `directorToolRunner.Call` | Director 侧 `execute_tool` span（`delegate_*` 也在这里出 span） | 已有 `LogDelegateCall`（`:867`）、`ad.Call`（`:959`）、`emitDelegationMetrics`（`:967`，定义 `telemetry.go:96`）—— 三处都在同一个函数体内，耗时/结果一次拿齐 |
| 5 | `internal/agents/director_surface.go:139`–`:172` `delegateTo` → `agent.Run` | 子 `invoke_agent` span 的落点；`gen_ai.agent.name` = target 名 | 同进程同步调用（§6 要点 4）；`recordDelegationOutcome`、`writeDelegateNote` 都在这一段的视野内 |
| 6 | `internal/agents/director/planner_llm.go:124-171` | 现有 `llmElapsed`（`:124`）/ `RecordLLMDuration`（`:148`）/ `llm_call_end` 事件（`:170`）**只转接不重写** | 在这些点上**额外**喂一次 telemetry meter；不新造观测路径，也不删旧路径 |
| 7 | `internal/agents/director/metrics.go:10` `MetricsCollector` | 换成（或并行喂）telemetry meter | **保留 `enabled` 开关语义**（`:25` 起 `RecordLLMDuration` 内 `if !m.enabled` 早退，`:26`） |
| 8 | `internal/messaging/message_dispatcher.go:208` `Publish` | 填 `Event.TraceID`（字段在 `message_event.go:71`） | 更省一层：在 `message_publisher.go:65` 的 `publish` 里统一盖 —— delegation 坐标已经在 `:74` 一并盖了，是同一个落点 |
| 9 | `internal/memory/rollout_types.go:15-30` `SessionMeta` | 加一个 `TraceID string \`json:"trace_id,omitempty"\`` | 在 `createRolloutWriter`（`internal/agents/director.go:532`）里从 ctx 取 trace 绑定；**不改** 11 个 `Write*` 的签名（`rollout_writer.go:293`…`:454`） |
| 10 | `internal/logging/logger.go:47` `Init` | 包一层 `traceHandler`：从 ctx 抽 trace_id/span_id 写进日志字段 | 热路径由 `slog.Info` 改 `slog.InfoContext`；**不新开日志文件**、不改 mode 分支（`:75-84`） |
| 11 | `internal/http/server.go:59-62` 旁 | 加 trace 中间件：提取 `traceparent`，无则新建；任务 ctx 由 `NewTaskContext`（`internal/http/task_gate.go:38`）继承 | 与现有三个中间件并列；`/api/task_status` 已被 `SkipPaths` 排除在 gin 日志外，遥测中间件可照抄同一份 SkipPaths |
| 12 | ACP `_meta.traceparent` | 跨进程 trace 透传 | `docs/acp-adapter-research.md:80`：`_meta` 根级**已保留** `traceparent` / `tracestate` / `baggage`。**未实现**，排 P2 |
| 13 | `internal/messaging/message_dispatcher.go:179` `Dropped()` | → `yagent.eventbus.dropped` counter | 现在是"有丢就 Warn 一次"（`:200-203`），改成可累加指标才能看趋势 |

**明确不做**（写下来是为了避免实现时"顺手"扩大改动面）：

- **不在 `tools.Adapter` 层加 observer 字段**。`Adapter.Call`（`internal/tools/adapter.go:118`）
  是纯函数式入口，没有 hook 面；在 #3/#4 两处调用点埋已经能覆盖全部工具执行，往 40+ 个工具
  构造器里传 observer 得不偿失。
- **不批量改现有 slog 调用点**。全仓非测试的 `slog.Info/Warn/Error/Debug` 调用实测 **405 处**；
  本次只改真正在热路径上、且需要带 trace 的那几处（#10 起头），其余原地不动 —— 有
  `traceHandler` 兜底后，未改的点仍能拿到 trace_id（靠 handler 从 ctx 抽不到时留空）。

## 8. Metrics 与 Evaluation

| 指标名（拟） | 类型 | 来源 | 说明 |
|---|---|---|---|
| `gen_ai.client.operation.duration` | Histogram | `TracingEngine`（#2） | 单位秒；标签 `gen_ai.operation.name`、`gen_ai.provider.name` |
| `gen_ai.client.inference.usage.input_tokens` | Histogram | `TokenUsage.PromptTokens`（`engine.go:65`） | 旧的 `gen_ai.client.token.usage` 在新 registry 已不存在 |
| `gen_ai.client.inference.usage.output_tokens` | Histogram | `TokenUsage.CompletionTokens` | — |
| `gen_ai.client.inference.usage.cache_read.input_tokens` | Histogram | `CacheReadInputTokens` | OpenAI/Anthropic 口径不同，用 `TotalInputTokens`（`engine.go:71-74` 有注释）对齐 |
| `gen_ai.client.inference.usage.cache_write.input_tokens` | Histogram | `CacheCreationInputTokens` | — |
| `gen_ai.client.inference.usage.reasoning.output_tokens` | Histogram | 需从 provider 响应补齐 | 当前 `TokenUsage` **无此字段**，P1 再加 |
| `gen_ai.client.operation.time_to_first_chunk` | Histogram | `CallOptions.StreamHandler`（`engine.go:216-238`，字段 `:219`；类型定义 `:241`） | 首片到达即记；无流式则跳过 |
| `gen_ai.invoke_agent.duration` | Histogram | root span duration | 规范里 agent 级 duration 的 name 以 registry 为准 |
| `gen_ai.invoke_agent.inference_calls` | Counter | #2 的调用计数 | 每次 task 的 LLM 轮次数 |
| `gen_ai.invoke_agent.tool_calls` | Counter | #3/#4 | 每次 task 的工具调用数 |
| `gen_ai.execute_tool.duration` | Histogram | #3/#4 的 span duration | 标签 `gen_ai.tool.name` |
| `yagent.llm.retry.count` | Counter | `engine_openai.go:520` `retryChatCompletion`、`engine_anthropic.go:385` `retryRequest` | yagent 私有，不进规范 |
| `yagent.context.compaction.count` | Counter | `internal/compression/emergency.go:135` `EmergencyCompressMessages`（统计在返回的 `*EmergencyCompressionStats` 里） | — |
| `yagent.circuit_breaker.open.count` | Counter | `internal/recovery/circuit_breaker.go:10` `CircuitBreaker` 状态跃迁到 `open` | — |
| `yagent.eventbus.dropped` | Counter | `message_dispatcher.go:179` `Dropped()` | 与 `:107` 的 `e.dropped.Add(1)` 同源 |
| `yagent.rollout.queue.depth` | Gauge | `rollout_writer.go:39` 队列上限 256 的占用 | 满了会阻塞生产者（背压），是直接的用户可感卡顿来源 |

**低基数标签纪律**：允许的标签只有 `gen_ai.operation.name`、`gen_ai.agent.name`（受控枚举）、
`gen_ai.tool.name`、`gen_ai.provider.name`、`gen_ai.request.model`、`error.type`、
`yagent.tier`（`TierFast/Balanced/High`）。**禁止** `task_id`、`session_id`、
`delegation_id`、`span_id`、`trace_id` 出现在指标标签里 —— 它们是 span 维度，落进指标就是
无界基数（这也是为什么它们只能进 §6 的 trace 树与 §7 的属性，而不是 §8 的标签）。

**Evaluation**：**保留 plasma 现有离线链路**不动 —— `emitDelegationMetrics`
（`telemetry.go:96`）→ `PlasmaTelemetrySink`（`:65`）→ `~/.yagent/agents/telemetry.jsonl`
→ `plasma/evolve.py`。这是"事后进化"的账本，不需要实时性，也不该被 trace 化改造。**新增**
的一点是：任何评分结果（离线先用 `plasma.judge`，在线留接口）**额外发一个
`gen_ai.evaluation.result` event**，挂到被评测的那个 span 下（拿不到 span 引用就带
`gen_ai.response.id`）—— 规范对这类 event 的要求就是这两条之一，否则评分与 trace 失联。

## 9. 导出、采样、成本与隐私

**存储与轮转**：默认落 `~/.yagent/data/traces/`。**trace 文件按 session 分文件**（TUI 的
tab 级 uuid 会话 id），指标仍按天分文件：

- `<session_id>.jsonl` —— **span 的单个 OTLP JSON 信封**（顶层 `resourceSpans`；`resource.attributes`
  至少含 `service.name=yagent`，scope 固定名；span 字段为 traceId / spanId / parentSpanId /
  name / kind / startTimeUnixNano / endTimeUnixNano / attributes / events / links / status）。
  `session_id` 来自任务 ctx 上的 `telemetry.WithSessionID`（`internal/app` 从
  `TaskRequest.sessionID` 注入：TUI 传 tab 级 uuid，ACP 传会话 id），净化掉文件名非法字符
  （只留 `[A-Za-z0-9_-]`，其余折叠成 `_`，超长截断加短哈希）后作文件名；**没有 session 的
  路径（如 HTTP）回退为 `<date>.jsonl`**（本地日期，与 `~/.yagent/logs/app-<date>.log` 的
  日期口径一致）。每次 flush **原子重写**该文件的整份信封（写同目录临时文件再 rename，
  reader 不会读到半份 JSON）；该 key 首次写之前先把已有文件读回来合并（同一 session 重启/
  恢复不丢上一个进程的 span；升级当天的旧 NDJSON 逐行迁移其中的 `type:"span"` 行）。span 按
  start 排序、属性按键名排序 → 同样的输入必得同样的字节。解码走 `telemetry.ReadTraceLines` /
  `telemetry.DecodeSpans`（导出给六处测试读取器与离线工具；按 mtime 升序读文件，保持跨文件
  时间顺序）。
- `<date>.metrics.jsonl` —— 指标 NDJSON（一行一条 `{ts,service,type:"metric",metric:{…}}`，
  行形状与改造前完全一致），**始终按日期命名**。span 与 metric 分家：信封是整份重写的
  O(该文件 span 数) 操作，不能拿 500ms 一次的定时 flush 去重刷它（只有 metric 的 flush
  不重写信封）。

为什么用 OTLP JSON 信封：**agx（agx-tui 0.4.2）按内容识别 OTLP JSON**（整文件是单个 JSON 且
含 `resourceSpans` 即判为 OTelJson，扩展名无关），用户直接
`agx ~/.yagent/data/traces/<session_id>.jsonl`（无 session 的路径是 `<date>.jsonl`）就能看到 user/assistant/tool 时间线与 token 用量
（逐行 NDJSON 一定解析失败）。为此 chat span 还要带 `gen_ai.prompt.{N}.role/.content` 与
`gen_ai.completion.{N}.role/.content`（见附录 B），`execute_tool` span 带
`gen_ai.tool.call.id/.arguments/.result`；内容**默认 off**（不上报消息体，避免 trace 文件过大），
要看正文须显式开到 `ref` / `full`（`[telemetry] content`、TUI 设置项或 `YAGENT_TELEMETRY_CONTENT`）。
agx 在存在普通 LLM span 时会丢弃 `invoke_agent` 这类聚合 span（agx 自身的行为，不影响文件
仍是完整 OTLP）。

**轮转是必须的**：全局 slog 现在"无轮转"（`logging/logger.go:47` 只开当天的文件、不清理旧
文件），trace 的体量比日志大一个量级（每条 task 数十个 span），不加保留期策略会在几个月内
吃满磁盘。保留 N 天（默认 7）由启动时的一次清扫负责 —— 清扫**按文件 mtime** 同时覆盖
`<session_id>.jsonl` / `<date>.jsonl` 与 `<date>.metrics.jsonl`（trace 文件名里没有日期，
只能看 mtime；还在写的 session 文件 mtime 不断刷新，不会被误清）。

**有界队列 + 丢遥测不阻塞**。注意这里要与 rollout 的语义**反过来**：
`rollout_writer.go:39` 的注释明确写了"满了就阻塞生产者（背压），绝不丢记录"—— rollout 是
恢复语义的一部分，丢一条就等于恢复出错。遥测**不是**：它是旁路观测，队列满时应当**丢弃并
计数**（`yagent.telemetry.dropped`），绝不允许因为观测把主循环拖住。同理，导出失败只 Warn
一次，不重试、不影响业务返回值。

**采样**：默认 `YAGENT_TELEMETRY=local` **全采样**（本地文件便宜，宁可多写）。启用 OTLP 时
按"**root span 结束时判定**"的尾部采样：错误、超时、重试、耗时超阈值、工具调用数超阈值的
trace **全采**，其余按概率采样。理由：`Planner.Run` 的 root span 生命周期正好覆盖整条
trace，在它 `End()` 时已经知道结果，不需要额外的缓冲追溯机制。

**开关**（拟）：

| 环境变量 | 取值 | 语义 |
|---|---|---|
| `YAGENT_TELEMETRY` | `off` \| `local`（默认）\| `otlp` | `off` = 所有 tracer/meter 变 no-op（零分配、零 goroutine）；`local` = 只写本地文件（`<session_id>.jsonl` span 信封，无 session 回退 `<date>.jsonl`；`<date>.metrics.jsonl` 指标）；`otlp` = 本地 + 导出 |
| `YAGENT_TELEMETRY_CONTENT` | `off`（默认）\| `ref` \| `full` | 控制 Opt-In 属性（`gen_ai.input.messages` 等 + `gen_ai.prompt.{N}.*` / `gen_ai.completion.{N}.*` / `gen_ai.tool.call.*` / `gen_ai.usage.cache_*_tokens`）；`full` 内联正文；`ref` 时把正文写进 artifact store（`internal/artifact/store.go:22` 的 ID 白名单 `idPattern`、`:28-33` `Ref`），span 上只留 `gen_ai.input.messages_ref` 这类 URI；`off` 一个内容属性都不采（**默认**，避免 trace 文件过大）。优先级：`config.toml` 的 `[telemetry] content`（或 TUI 设置项）> 本环境变量 > 默认 `off` |

**审计提醒（必须写进文档，因为它是个既有的独立问题）**：`LogLLMContent`
（`internal/llm/llm.go:143`）**已经无条件地把 LLM 原文写进 `llm-<date>.log`**（无论是
prompt 还是回复），没有开关也没有脱敏。而 `YAGENT_TELEMETRY_CONTENT` 的默认档位已改为 **off**
（不上报消息体，避免 trace 文件过大）：要看到对话与工具参数/结果必须显式写
`YAGENT_TELEMETRY_CONTENT=full`，或在 `config.toml` 的 `[telemetry] content` / TUI 设置项里选
`full`（`ref` 只留 artifact 引用）。也就是说，trace 侧默认不含原文，但 `LogLLMContent` 写的日志里
仍然有 —— 敏感内容的保护只能靠目录权限与保留期
（默认 7 天）；要真正脱敏仍须改 `LogLLMContent` 与内容属性，属独立待修问题（改它属于
`internal/llm` 的日志策略变更），不是本方案的范围。

## 10. 分阶段落地 P0/P1/P2

### P0（最小可用：能出一条 trace 就停）

1. **建包** `internal/telemetry`：`model.go` / `tracer.go` / `meter.go` / `store.go`，
   只 import 标准库；`From(ctx)` nil-safe。加 `internal/telemetry/genai` 与 `pin.go`。
2. **三类 span** 上线：#1 root `invoke_agent`、#2 `TracingEngine`（新增
   `internal/llm/tracing.go`）、#3/#4 `execute_tool`。
3. **委派 span**：#5 子 `invoke_agent`，`gen_ai.agent.name` 取 target 名。
4. **打通两处载体**：#8 填 `Event.TraceID`、#9 `SessionMeta.TraceID`。
5. **验证闸门**：`go test -race ./...`；再加一个端到端断言，用
   `internal/llm/scripted`（`scripted/scripted.go:44` `New`）跑一局 Director → delegate →
   子 Agent，**断言 span 树**（root 1 个、chat ≥2 个、tool ≥1 个、子 invoke_agent 1 个、
   父子 ID 正确、无孤儿 span）。这条断言就是"树真的对"的唯一凭据。

### P1（指标 + 日志关联 + 全部埋点面）

- #6/#7 转接现有 `llmElapsed`/`RecordLLMDuration`/`llm_call_end` 与 `MetricsCollector`。
- #10 `traceHandler` + 热路径改 `slog.InfoContext`；#13 `yagent.eventbus.dropped`。
- §8 的全部指标（含 `yagent.rollout.queue.depth`）；补 `reasoning.output_tokens` 字段。
- `YAGENT_TELEMETRY_CONTENT=ref` → artifact store。
- 断言"低基数纪律"：给 meter 加一个测试，注入 `task_id` 形态的标签直接 panic（或单测断言拒绝）。

### P2（跨进程 + 导出）

- #11 HTTP trace 中间件 + `traceparent` 提取/生成（含 `SkipPaths` 对齐）。
- #12 ACP `_meta.traceparent`（规范已保留该键，但 yagent 侧未实现）。
- OTLP exporter（自有编码，不引 OTel Go SDK）+ 尾部采样。
- 尾部采样判定、保留期清扫、`yagent.telemetry.dropped` 告警阈值。

## 11. 风险与验证

| 风险 | 对策与验证 |
|---|---|
| 遥测阻塞主循环 | 导出走有界队列；满则丢+计数（与 rollout 的背压语义**相反**，写进注释）；验证：单测灌满队列断言 `Start()` 立即返回且 `yagent.telemetry.dropped` >0 |
| 规范改名（v0.1.0 Development） | 所有 `gen_ai.*` 只在 `internal/telemetry/genai/pin.go` 出现；验证：`grep -rn "gen_ai\." internal/ \| grep -v internal/telemetry/genai` 必须为空 |
| 回放 / 恢复兼容性 | `SessionMeta` 只加 `omitempty` 字段（§7 #9），不改 `Write*` 签名；验证：用旧 rollout 文件回放，断言解析不报错、`trace_id` 为空 |
| stdout 污染（TUI / ACP） | 遥测只写文件；验证：`grep` 断言 `internal/telemetry` 里无 `os.Stdout` / `fmt.Print`，并在 ACP 集成测试里断言 stdout 只有 JSON-RPC 行 |
| 指标高基数 | 标签白名单表（§8）+ meter 侧拒绝非法标签；`gen_ai.agent.name` 只允许受控枚举，Custom Agent 走 `gen_ai.agent.id` |
| 内容泄露 | `YAGENT_TELEMETRY_CONTENT` 默认 `off`（不上报消息体；显式写 `full` 才内联正文、`ref` 只写 artifact ID；`config.toml` 的 `[telemetry] content` 与 TUI 设置项优先）。**同时必须承认** `LogLLMContent`（`llm.go:143`）已无条件写原文，属独立待修问题（§9） |
| 并发父子错乱（并行工具批 / 并行委派） | 父 span 只从**传下去的 ctx** 取，不读任何共享可变字段（对比 `director_surface.go` 里那些被刻意避免的"全局槽"）；验证：`go test -race` + 并行批测试断言所有兄弟 span 的 `ParentID` 相同 |
| 观测本身出 bug 拖垮任务 | 全部 telemetry 调用 panic-safe（`defer recover`）；回滚开关 `YAGENT_TELEMETRY=off` 使所有调用退化为 no-op |

## 12. 一句话总结

把已经贯通全链的 `ctx` 当 trace 载体，新增一个零依赖的 `internal/telemetry` 包 + 一层集中
的 `gen_ai.*` 映射（pin 在 v0.1.0），用 13 个埋点点亮"Director → LLM → 工具 → 子 Agent"
的因果链，默认落本地 OTLP JSON 信封（`<session_id>.jsonl`，无 session 回退 `<date>.jsonl`，
可被 agx 直接打开）+ 指标 NDJSON（`<date>.metrics.jsonl`）、内容默认 off（显式开 `ref` / `full` 也可经 `[telemetry] content` 或 TUI 设置项），OTLP 导出留作可选
P2 —— 不引 OTel Go SDK，不加 `/metrics`，也一个字不改现有日志与 rollout 的写入路径。

---

## 附录 A：事实锚点索引

| 文件:行号 | 一句话 |
|---|---|
| `internal/agents/director/planner_run.go:43` | `(*Planner).Run` —— Director 主循环入口，root span 落点 |
| `internal/agents/director/planner_run.go:170` | Director 轮次 for 循环 |
| `internal/agents/director/planner_run.go:174` | 暂停闸门 `pause.From(ctx).Wait(ctx)` |
| `internal/agents/director/planner_llm.go:105` | `llmCtx := context.WithTimeout(step.ctx, …)` |
| `internal/agents/director/planner_llm.go:109` | Director 侧 `GenerateContent(llmCtx, …)` |
| `internal/agents/director/planner_llm.go:124` | `llmElapsed := time.Since(llmStartTime)` |
| `internal/agents/director/planner_llm.go:148` | `RecordLLMDuration` 调用点 |
| `internal/agents/director/planner_llm.go:170` | `llm_call_end` 事件发布 |
| `internal/agents/director/planner_delegate.go:137` | Director 侧 `p.cfg.Tools.Call(callCtx, …)` |
| `internal/agents/director/planner_delegate.go:141-142` | 工具错误文本 1000 字符截断 |
| `internal/agents/director/planner_delegate.go:153` | `commitPlannerToolCall` —— Director 侧工具回执提交 |
| `internal/agents/executor.go:168` | `runToolCall` 定义（子 Agent 侧工具调用） |
| `internal/agents/executor.go:187` | `startTime := time.Now()` |
| `internal/agents/executor.go:214` | `ad.Call(toolCtx, …)` |
| `internal/agents/executor.go:224` | `logToolCall(…)` |
| `internal/agents/executor.go:270` | `RunAgentLoop` —— 子 Agent 主循环 |
| `internal/agents/executor.go:471` | 子 Agent 轮次 for 循环 |
| `internal/agents/executor.go:687` | `llmCtx, llmCancel := context.WithTimeout(ctx, llmTimeout)` |
| `internal/agents/executor.go:692` | 子 Agent `GenerateContent(llmCtx, …)` |
| `internal/agents/executor.go:932` | `commitToolCall` 闭包 —— 子 Agent 侧工具回执提交 |
| `internal/agents/director.go:532` | `createRolloutWriter` —— rollout writer 创建点 |
| `internal/agents/director.go:852` | `(*directorToolRunner).Call` —— Director 工具/委派统一入口 |
| `internal/agents/director.go:867` | `LogDelegateCall(…)` |
| `internal/agents/director.go:959` | `ad.Call(toolCtx, argsJSON)` |
| `internal/agents/director.go:967` | `emitDelegationMetrics(…)` |
| `internal/agents/director_surface.go:139` | `delegateTo` 定义 —— 全部 `delegate_*` 的唯一实现 |
| `internal/agents/director_surface.go:172` | `result, err := agent.Run(ctx, packedTask)`（同进程同步） |
| `internal/agents/director/metrics.go:10` | `MetricsCollector` 结构（`enabled` 开关 + map） |
| `internal/agents/director/metrics.go:25` | `RecordLLMDuration`（唯一真在记账的一路） |
| `internal/agents/telemetry.go:15` | `DelegationMetrics` 结构（20 字段委派账本） |
| `internal/agents/telemetry.go:65` | `PlasmaTelemetrySink` → `~/.yagent/agents/telemetry.jsonl` |
| `internal/agents/telemetry.go:96` | `emitDelegationMetrics` |
| `internal/agents/tool_logger.go:125` | `LogDelegateCall` → `delegate-<date>.log` |
| `internal/agents/tool_logger.go:163` | `LogToolCall` → `tool-<date>.log` |
| `internal/agents/toolbatch/run.go:67` | `RunWithHooks` —— 并行工具批唯一调度入口（exec 收父 ctx） |
| `internal/llm/engine.go:65` | `TokenUsage`（6 个 token 字段，无 latency/cost） |
| `internal/llm/engine.go:78-81` | `Response{Choices, Usage}` |
| `internal/llm/engine.go:216-238` | `CallOptions`（`:219` `StreamHandler`、`:237` `OnToolArgsDelta`） |
| `internal/llm/engine.go:241` | `type StreamHandler func(ctx, chunk) error` |
| `internal/llm/engine.go:244-246` | `Engine` 接口 + `GenerateContent(ctx,messages,tools,opts)` 唯一签名 |
| `internal/llm/llm.go:29` | `llm-<date>.log` 路径 |
| `internal/llm/llm.go:143` | `LogLLMContent` —— **无条件**写 LLM 原文 |
| `internal/llm/llm.go:169` | `LoggingEngine` 装饰器（`GenerateContent:179`）—— `TracingEngine` 的照抄模板 |
| `internal/llm/router.go:16` | `type Tier int`；`:19-21` 三档 `TierFast/TierBalanced/TierHigh` |
| `internal/llm/router.go:328` | `RoutingEngine`（`GenerateContent:338`）—— Director 走路由，故不填 `request.model` |
| `internal/llm/engine_openai.go:520` | `retryChatCompletion` —— 重试计数埋点 |
| `internal/llm/engine_anthropic.go:385` | `retryRequest` —— 重试计数埋点 |
| `internal/llm/engine_anthropic.go:352` | `http.NewRequestWithContext(ctx, …)` —— ctx 到底传输层 |
| `internal/llm/scripted/scripted.go:44` | `scripted.New` —— 端到端 span 树断言用的可编程引擎 |
| `internal/memory/rollout_types.go:9-13` | `RolloutEnvelope{Timestamp,Type,Payload}`（无 trace 字段） |
| `internal/memory/rollout_types.go:15-30` | `SessionMeta`（`DelegationID:20`、`ParentSessionID:21`，无 depth） |
| `internal/memory/rollout_writer.go:38-43` | 队列 256 / 批 32 / 20ms / 写缓冲 64KB |
| `internal/memory/rollout_writer.go:221` | `writeEnvelope` —— 全部 `Write*` 的唯一落点 |
| `internal/memory/rollout_writer.go:293`…`:454` | 11 个 `Write*` 方法，**全不接 ctx** |
| `internal/messaging/message_event.go:71` | `Event.TraceID`（死字段）/ `:187` `Clone` 拷贝 |
| `internal/messaging/message_dispatcher.go:107` | 队列满丢弃 + `e.dropped.Add(1)` |
| `internal/messaging/message_dispatcher.go:179` | `Dropped()` |
| `internal/messaging/message_dispatcher.go:208` | `Publish` —— 唯一发布口 |
| `internal/messaging/message_publisher.go:65` | `publish` —— 统一盖章落点（`:74` 起构 `Event`） |
| `protocol/go/agent-events.go:13-34` | 22 个 `EventType` 常量 |
| `internal/logging/logger.go:29` | `currentTaskID`（进程级，无 span 概念） |
| `internal/logging/logger.go:47` | `Init` —— `slog.NewTextHandler` 装配点 |
| `internal/logging/logger.go:75-76` | `ModeTUI`：只写文件，永不 stdout/stderr |
| `internal/logging/logger.go:78-80` | `ModeHTTP`：`MultiWriter(stderr, 文件)` |
| `internal/logging/logger.go:180` | `SetCurrentTaskID` |
| `internal/util/crash.go:52` | `crash-<date>.log` |
| `internal/http/server.go:59-62` | gin 仅有 `Recovery` + `LoggerWithConfig`（无 `/metrics`、无 trace 中间件） |
| `internal/http/task_gate.go:38` | `NewTaskContext` —— 任务 ctx 唯一装配点 |
| `internal/artifact/store.go:22` | `idPattern`（ID 白名单，挡路径穿越）；`:28-33` `Ref` |
| `internal/pause/gate.go:88` | `From(ctx)`（nil-safe，`ctx` 取值形状的模板） |
| `internal/pause/gate.go:103` | `(*Gate).Wait`（暂停中取消 → `AbandonedError`） |
| `internal/compression/emergency.go:135` | `EmergencyCompressMessages`（返回 stats） |
| `internal/recovery/circuit_breaker.go:10` | `CircuitBreaker`（closed/open/half-open） |
| `internal/tools/adapter.go:118` | `(*Adapter).Call` —— 无 hook 面（故不在这一层埋 observer） |
| `docs/acp-adapter-research.md:80` | `_meta` 根级保留 `traceparent`/`tracestate`/`baggage`（未实现） |

## 附录 B：内部属性 → gen_ai.* 映射表

| 内部来源（已在代码中存在） | 目标 gen_ai.* 字段 | 级别 | 备注 |
|---|---|---|---|
| span 种类 = agent 调用 | `gen_ai.operation.name` = `invoke_agent` | Required | 三档中的第一档 |
| `Planner` / `delegateTargets()` target 名 | `gen_ai.agent.name` | Cond. Required | 受控枚举；禁用框架类型名 |
| agent 的说明文案 | `gen_ai.agent.description` | Cond. Required | 取静态描述，不取 task 文本 |
| 是否为根 span | `gen_ai.agent.invocation.root` | Cond. Required | **只置 true，不置 false** |
| `task_id` / session 坐标 | `gen_ai.conversation.id` | Cond. Required | 一次 task 一个值 |
| — （yagent 无 data source） | `gen_ai.data_source.id` | Cond. Required | 留空 |
| 错误分类（`error.type`） | `error.type` | Cond. Required（Stable） | 用 `llm.ProviderError` 的分类值 |
| `Engine.Model()`（`engine.go:250`） | `gen_ai.request.model` | Recommended | 仅 `chat` span 与单模型 agent；Director **不填**（`router.go:328` 三档路由） |
| `Choice.FinishReason` | `gen_ai.response.finish_reasons` | Recommended | 数组 |
| `TokenUsage.PromptTokens` / `TotalInputTokens` | `gen_ai.usage.input_tokens` | Recommended | `engine.go:66,74` |
| `TokenUsage.CompletionTokens` | `gen_ai.usage.output_tokens` | Recommended | `engine.go:67` |
| `TokenUsage.CacheReadInputTokens` | `gen_ai.usage.cache_read_tokens` + 指标 `…usage.cache_read.input_tokens` | Recommended | provider 真报了（>0）才写 span 属性，绝不写 0 |
| `TokenUsage.CacheCreationInputTokens` | `gen_ai.usage.cache_creation_tokens` + 指标 `…usage.cache_write.input_tokens` | Recommended | 同上 |
| `TC.Function.Name` | `gen_ai.tool.name` | — | `execute_tool` span 标签 |
| `TC.ID` / `TC.Function.Arguments` / 工具结果 | `gen_ai.tool.call.id` / `.arguments` / `.result` | Opt-In | `execute_tool` span（`executor.go` 与 `director.go` 两处）；`full` 才写（默认 off），正文按 2000 rune 截断（后缀 `…[truncated]`），空值不写 |
| `ToolDef` 定义列表 | `gen_ai.tool.definitions` | Opt-In | `YAGENT_TELEMETRY_CONTENT=full` 才填 |
| `*step.messages` / `resp.Choices` | `gen_ai.input.messages` / `output.messages` | Opt-In | `ref` 模式改填 `*_ref` → `artifact.Ref.ID`（`store.go:28-33`） |
| `*step.messages` 按下标展开 | `gen_ai.prompt.{N}.role` / `.content` | Opt-In | agx 读的扁平键；仅 `full`（`ref` / `off` 不写）；下标与输入顺序一一对应 |
| `resp.Choices` 按下标展开 | `gen_ai.completion.{N}.role` / `.content` | Opt-In | 同上；空正文的项整条跳过 |
| 系统提示词 | `gen_ai.system_instructions` | Opt-In | 同上；`full` 才落明文（默认 off），`off` / `ref` 不落明文 |
| `session.DelegationID` / `ParentSessionID` | （无对应规范字段） | — | 放 span 私有属性 `yagent.delegation_id`；**不进指标标签** |
| `router.Tier` | （无对应规范字段） | — | 放 `yagent.tier`（3 值低基数）；不进 span 的 gen_ai.* |

## 附录 C：Go Agent 接入 OpenTelemetry 的三条路径

在 Go 的 Agent 中接入 OpenTelemetry，路径比"从零实现 GenAI 语义约定"要具体得多：**不需要自己
逐字段拼 `gen_ai.*` 字符串，而是选一种与 Agent 形态匹配的埋点方式，让 `invoke_agent` / `chat` /
`execute_tool` 这类 span 自动或半自动地产出。** 按 Agent 是"框架驱动"还是"自研运行时"，接
入方式分三层：**框架内置中间件、专用 GenAI 埋点库、手动 SDK 插桩**。

### C.1 方式一：框架内置中间件（Agent 基于某个 Go 框架时）

部分 Agent 框架已内置 OpenTelemetry 中间件，接入成本最低。以微软 `agent-framework-go` 为例，
只需注册 `otelprovider` 中间件：

```go
import (
    "github.com/microsoft/agent-framework-go/provider/otelprovider"
    "go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
    sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// 创建 TracerProvider（生产环境替换为 OTLP exporter）
exporter, _ := stdouttrace.New()
tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter))
otel.SetTracerProvider(tp)

// 注册 OTel 中间件到 Agent 配置
agentConfig := agent.Config{
    Middlewares: []agent.Middleware{
        otelprovider.NewMiddleware(),
    },
}
```

框架会为 Agent 执行、函数工具调用、模型供应商调用自动产出符合 GenAI 语义约定的 span。腾讯
`trpc-agent-go` 同样内置 `telemetry/trace` 与 `telemetry/metric` 子包，可直接经 OTLP 上报到
CLS 等后端。

**判断标准**：如果 Agent 已经在用某个框架，优先查它有没有 OTel 中间件或 telemetry 子包 ——
这是"零散字段手动拼凑"与"语义完整、属性规范"之间最省力的分界线。

### C.2 方式二：专用 GenAI 埋点库（自研 Agent 的推荐路径）

自研运行时从 `go.opentelemetry.io/otel` 手动建 span 可行，但 `gen_ai.*` 属性名要自己维护，
容易遗漏或写错。更推荐已封装好 GenAI 语义约定的库，如阿里云 `loongsuite-go/util-genai` 或
`agentotel`。

**`util-genai`** 只依赖 OTel API、不绑定 SDK（TracerProvider 由使用方配置，采集管道保持可
控）。核心模式是 **Handler + Start/Stop/Fail 三阶段**：

```go
import (
    "go.opentelemetry.io/otel"
    utilgenai "github.com/alibaba/loongsuite-go/util-genai"
)

handler := utilgenai.GetTelemetryHandler()

// 一次 LLM 调用
inv := &utilgenai.LLMInvocation{
    Request: utilgenai.LLMRequest{
        Model: "gpt-4o",
        // ...
    },
}
ctx = handler.StartLLM(ctx, inv)

var callErr error
defer func() {
    if callErr != nil {
        handler.FailLLM(inv, &utilgenai.Error{Message: callErr.Error()})
    } else {
        handler.StopLLM(inv) // 自动记录 token 用量、耗时等指标
    }
}()
```

`StopLLM` 自动完成 GenAI 属性写入与指标记录（duration、token usage、TTFT）；`FailLLM` 标记
错误状态。工具调用用 `handler.StartExecuteTool` / `StopExecuteTool`，Agent 调用用
`handler.StartInvokeAgent` —— 产出的 span 名与属性均对齐 OTel GenAI 语义约定。

**`agentotel`** 是同类但更偏"bootstrap"的封装：`agentotel.Init` 一次性构建 trace / metric /
log 三个 provider，并按 OTLP 环境变量优先级解析端点；`StartModelCall` 创建模型调用 span，
`Usage` 结构体的 token 计数映射到 `gen_ai.usage.input_tokens` / `output_tokens`；内置**基数
检查**（cardinality allowlist），避免高基数标签拖垮指标后端。

### C.3 方式三：手动 SDK 插桩（需要完全控制时）

只插少量关键 span、或要与既有 OTel 管道深度集成时，直接用 OTel Go SDK，但**务必使用 GenAI
语义约定的属性名**而不是自定义 key —— 否则后端无法按标准语义关联与分析。最简的 LLM 调用
span：

```go
tracer := otel.Tracer("my-agent")

ctx, span := tracer.Start(ctx, "chat gpt-4o", // span 名遵循 "chat {model}"
    trace.WithSpanKind(trace.SpanKindClient),
    trace.WithAttributes(
        attribute.String("gen_ai.system", "openai"),
        attribute.String("gen_ai.operation.name", "chat"),
        attribute.String("gen_ai.request.model", "gpt-4o"),
    ),
)
defer span.End()

resp, err := llmClient.Chat(ctx, req)
if err == nil {
    span.SetAttributes(
        attribute.Int("gen_ai.usage.input_tokens", resp.Usage.PromptTokens),
        attribute.Int("gen_ai.usage.output_tokens", resp.Usage.CompletionTokens),
        attribute.StringSlice("gen_ai.response.finish_reasons", []string{resp.FinishReason}),
    )
}
```

span 名建议 `chat {model}`、`execute_tool {name}`、`invoke_agent {name}`。若 Agent 含 ReAct 循
环或记忆读写，可用 `gen_ai.span.kind` 扩展属性标记 `STEP` / `MEMORY` 让后端识别这类非标准
span。

> ⚠️ 上面的示例用了 `gen_ai.system` —— 这是**旧名**，新仓库已改为 `gen_ai.provider.name`
> （见 §3.2）。照抄旧示例会写出后端认不出的属性，这正是本方案要求 `gen_ai.*` 只出现在
> `internal/telemetry/genai/pin.go` 一个文件里的直接理由。

### C.4 上下文传播：让 trace 树跨 goroutine 与 Agent 边界

无论选哪种方式，**`ctx` 必须显式传递**。`context.Context` 是 Go 里 trace 上下文传播的唯一载
体：任何启动新 goroutine、调用子 Agent、发起下游 HTTP/gRPC 请求的地方，都要把带 span 的 ctx
传进去。

```go
// 正确：子 goroutine 携带 ctx
go func(ctx context.Context) {
    resp, err := subAgent.Process(ctx, msg) // trace 上下文随 ctx 流入
}(ctx)
```

跨进程边界（Agent 之间的 HTTP 调用）用 W3C Trace Context 传播器：

```go
import "go.opentelemetry.io/otel/propagation"

otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
    propagation.TraceContext{},
    propagation.Baggage{},
))

// 发送端
carrier := propagation.HeaderCarrier{}
otel.GetTextMapPropagator().Inject(ctx, carrier)

// 接收端
ctx := otel.GetTextMapPropagator().Extract(context.Background(), carrier)
```

多智能体编排结构下，子 Agent 的 `invoke_agent` span 应当是父 Agent 中触发它的那个 span 的
子 span，后端才能还原完整决策树。

**对 yagent 的对照**：这条要求在 yagent 里**已经满足**——`toolbatch.RunWithHooks`
（`internal/agents/toolbatch/run.go:67`）把父 ctx 传给每个元素的 `exec`；`delegateTo`
（`director_surface.go:139`）里的 `agent.Run(ctx, packedTask)`（`:172`）是同进程同步调用，子
`invoke_agent` 天然是子 span（§6 要点 4）。需要新增传播器的地方只有两处跨进程边界：HTTP
（§7 #11）与 ACP `_meta.traceparent`（§7 #12）。

### C.5 关键实践要点（本方案逐条采纳）

| 要点 | 说明 | 本方案对应处 |
|---|---|---|
| 配置 TracerProvider **不要跳过 Resource** | 至少设 `service.name`，否则后端分不清数据来自哪个 Agent；生产用 `sdktrace.WithBatcher(exporter)` 而非同步导出，避免遥测管道拖慢推理延迟 | §9 有界队列 + 批量落盘；Resource 字段进 `store.go` 的每行 envelope |
| **Token 计数的可用性要显式处理** | response 里没有 usage 时**不要**写 `gen_ai.usage.input_tokens: 0` —— 0 会被后端当真实值参与成本聚合；应省略该属性，或用 `usage.available=false` 之类标记区分"不可用"与"零消耗" | §8 指标表 + 附录 B：`TotalInputTokens`（`engine.go:71-74`）的口径注释即此问题的同类；`TokenUsage` 指针为 nil 时整体省略属性 |
| **Prompt / response 内容捕获须显式 opt-in 且经脱敏** | 语义约定要求内容捕获必须显式 opt-in 且经脱敏；`util-genai` 用 `CompletionHook` 异步卸载大 payload，`agentotel` 用 `WithPayloadCapture(redactor, …)` 在附加到 span event 之前先跑 redactor；生产应保持关闭 | 本仓取 opt-in 口径且**默认 off**（不上报消息体）；要开写 `YAGENT_TELEMETRY_CONTENT=full` 或 `config.toml` 的 `[telemetry] content`，`ref` 模式落 artifact、span 只留引用；并已标注 `LogLLMContent`（`llm.go:143`）这一既有例外 |
| **指标基数要主动控制** | `gen_ai.request.model`、`gen_ai.system`（旧名，新名 `gen_ai.provider.name`）是合理维度；`user.id`、`session.id`、`tool.call.id` **不要**做 metric 标签，只出现在 trace 属性里；`agentotel` 的 cardinality allowlist 正是为此 | §8 低基数标签纪律（禁 `task_id` / `session_id` / `delegation_id`）+ §10 P1 的 meter 非法标签断言 |

### C.6 对 yagent 的取舍结论：三条都不选，但纪律全收

1. **方式一（框架中间件）不适用**：yagent 是自研运行时，没有 `agent-framework-go` /
   `trpc-agent-go` 这类宿主框架。
2. **方式二（util-genai / agentotel）不采用**：两者虽把语义约定封装好了，但仍要求把
   `go.opentelemetry.io/otel`（`util-genai` 是"只依赖 API 不绑定 SDK"，API 本身仍是外部模块）
   拉进主链；且 `GetTelemetryHandler()` / `agentotel.Init` 都是**全局单例 + 启动期装配**的形
   状，与 yagent 按 task 装配 ctx（`internal/http/task_gate.go:38` `NewTaskContext`）的并发多
   任务模型不搭。
3. **方式三（手动 SDK 插桩）留作 P2 的可选实现**：真要上 OTLP 时，`TracingEngine`
   （§7 #2 —— 本方案唯一的 LLM 汇点）内部换成 OTel SDK 调用即可 —— 因为 `gen_ai.*` 全部集
   中在 `internal/telemetry/genai/pin.go`，换实现**不需要动任何业务埋点**。

> 结论：本方案坚持 §4 原则③（零依赖可跑 + 可选导出），把三条路径当作"将来接 SDK 时的落地清
> 单"，同时把它们暴露的四个工程坑（Resource、token 可用性、内容 opt-in、基数）提前在本地
> 实现里规避掉。
