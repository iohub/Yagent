# Yagent Agent 开发知识库

> 只收两类句子：**会改变跨模块决策的判据**，和**告诉读者去哪儿查的指针**。模块结构与文件计数由 `internal/blueprint` 每轮派生——抄进任何文档就是第二份会漂走的事实。
> **编号是契约**：`§4`/`§5.x`/`§6.x`/`§8.3`/`§9.2`/`§9.3` 被代码注释与 `scripts/check_no_bare_go.sh` 等指回，**要瘦身就在小节内部删，不要重排或改号**。
> 当前状态（核对 2026-10-24）：蓝图 R1–R6、结构化并发 C1–C6、停止/继续三层 A+B+C、配置连根拔 + 引导向导、MCP+技能接入均已落地。**仍待办**：`[blueprint] export_path` 没有消费者（R8 导出层与 `/blueprint` 入口未做，别写进 `docs/config-guide.md`）。`docs/` 下只有 `config-guide.md` 与 `skills-and-mcp-*` 是活的，`ARCHITECTURE*.md` 已知过期。
## 目录

1 概述 · 2 技术栈 · 3 知识分层 · 4 Agent 角色 · 5 工具与执行面 · 6 系统架构 · 7 配置 · 8 开发与构建 · 9 规范与不变量 · 10 Director 行为准则

---
## 1. 项目概述

**Yagent** 是 Go 编写的多智能体 AI 编程助手，**Hub-and-Spoke** 架构：**Director 是唯一与用户交互的 Agent**（分析、委派、评审），读写由专用子 Agent 完成。接口三套（TUI / HTTP+WS / `--prompt`）；代码引擎是 `codeseek`（Rust，git submodule，经 MCP stdio 调用，二进制 `go:embed` 分发）。
**五条设计原则**：**单一交互点** · **职责分离**（只读 / 可写 / 仅 Shell）· **强制委派**（改文件走 Coding，探索走 Repo，Director 自己只用只读工具）· **验证优先**（用 `go build`/测试验证，不起长驻进程）· **可追溯与可恢复**（任务记忆 JSONL + rollout 双写，`/resume` 断点续跑）。压缩与事件总线见 §6。
## 2. 技术栈
### 2.1 依赖
Go **1.25.8**，模块名 `yagent`，导入路径 `yagent/internal/...`（已无 `pkg/`）。关键依赖：`spf13/cobra`、`openai/openai-go/v3` + 自研 Anthropic Messages 引擎、`gin` + `olahol/melody`、`charm.land/bubbletea/v2`（**v2**）+ `bubbles`/`lipgloss`/`glamour`、`pkoukk/tiktoken-go`（cl100k_base，见 `internal/tokenutil`）、`BurntSushi/toml`、`aymanbagabas/go-udiff`。**`go-rod` 与 `fsnotify` 只在 `go.mod` 里活着，Go 代码零引用**（前者是 Browser-Agent 重构候选，后者意味着配置没有热加载）。
### 2.2 外部依赖
`ripgrep`（**git 树里没有**，运行时回落系统 PATH）、`fzf`、`codeseek`、`browser-control`（后两者随 release 内嵌，启动时解到 `~/.yagent/bin`）。`browser-control` 与 Chrome 缺一则 Browser-Agent 不可用，`delegate_browser` 的描述会自动降级并说明修复方式。
### 2.3 LLM 接入
两种 `api_format`（openai / anthropic），provider 只是 base_url + api_key 的组合，**没有 Bedrock 专用客户端**（`api_base_url` + `api_key` 对每个 provider 一视同仁必填，密钥可走 `api_key_env` 并在 `validate()` 里一次性展开）。`reasoning_effort` 在两侧是两件事（anthropic 映射 `thinking.budget_tokens`，认不出的取值一律当作没开思考）。provider 的 `max_tokens`/`temperature` 是**引擎级默认**，优先级 `单次 CallOptions > provider 配置 > 不发这个字段`，且 `0` 一律按"没配"处理。
## 3. 知识分层

| 层 | 内容 | 谁读它 |
|----|------|--------|
| 根 `AGENTS.md`（本文件） | 跨模块决策判据 + 导航 | 外部 agent；yagent 侧**不预置**，需要就 `read_file` |
| `internal/blueprint` | 模块集合、文件计数、依赖边、入口与 manifest | 运行时每轮派生；`read_blueprint` |
| `docs/` | 只有 `config-guide.md` 与 `skills-and-mcp-*` 是活的 | 人 |
### 3.1 写法约定
进任何目录动手前先读代码找不可派生的知识；**同一句话不要同时写在两处**；每条判据带 `internal/<包>/<文件>.go:行`，让读者能跳过去核实。
### 3.2 加载契约
运行时**不把工作区根的任何知识文件预置进上下文**：根 `AGENTS.md` 由想要它的 agent 自己 `read_file`，它必须精简的理由就是"谁读它都得整份读进来"。唯一还在注入的通道是 `internal/agents/module_docs.go`——每次委派前缀带上**任务点到的目录及其祖先**的目录文档（分母是磁盘上真实存在的文档，不猜路径），最深优先、最多 3 份 / 合计 12 KB，超预算写一行可见的省略账；根那一份**永不**由它注入。`browser` 目标连目录级都不注入（唯一判据 `moduleDocsExcludedTarget`）。**没有配置键、没有环境变量急停**：坏表现只是"多花一点 token"。
## 4. Agent 角色定义

所有 Agent 实现 `Agent` 接口（`internal/agents/types.go:39`），由 `internal/app/app.go` 统一构造，System Prompt 是同目录的 `<name>.prompt.md`——**改行为要同时改 prompt 与代码**。

| Agent | 定位 | 权限 | MaxSteps 默认 |
|-------|------|------|----------------|
| **Director** | 项目经理/技术主管，唯一对话入口 | 只读 + 委派 | 100 |
| **Coding** | 高级开发工程师 | 完整读写 + Shell | 150 |
| **Repo** | 架构师/审计员 | 只读 + 可委派 DevOps | 50 |
| **Chat** | 通用问答 | 无文件系统访问 | 50 |
| **DevOps** | 系统管理员 | 只读 + Shell | 50 |
| **Browser** | 经外部 `browser-control` 驱动真实 Chrome | 浏览器动作 + 会话工作区产物 | 200 |
| **Custom** | plasma 生成后运行时注册 | 由生成器选的工具子集（受 `PlasmaPalette` 约束） | 15 |

**"谁能用什么"只有一份**：能力画像 `internal/toolspec/profiles.go` + 装配点 `internal/agents/director_surface.go`，基线是 `internal/agents/testdata/tool_surfaces.golden`（本文件**不列工具清单**）。Director 的 `Deny: EffectFSWrite | EffectShell` 是"绝不直接写文件"的机械保证；改工具面必须以显式 `-update` 重写 golden 的方式被评审。

**Meta-Agent 已删除（P9a）**，`delegate_meta` 改由 **plasma 驱动器**执行：生成 → 对活注册表复核 → 结构夹具 → 在线止于 `provisional` → 落 store → 建 `delegate_<snake_name>` 追加进 Director 工具表 → 立即执行一次（落点 `internal/agents/plasma_meta.go`）。生成器不可用时该工具**不进工具面**，原因进 `Surface.Skipped`。
## 5. 工具与执行面
### 5.1 Adapter 模式与并发
`internal/tools/adapter.go`：`Adapter.Call()` 顺序是 JSON 解析 → 工作区边界检查 → 危险操作授权 → 执行；`ToToolDef()` 产出的声明上 provider 前**必须按名字排序**（顺序漂走的症状不是崩溃，是 provider 端前缀缓存逐条失效）。

**两道独立的并发闸门，判据各只有一个函数**：① **只读工具并发**——`Adapter.IsReadOnly()`（由 `!Mutates && !Serial` 派生）为真且不在 `toolspec.IsSerial` 名单 → 由 `toolbatch` 分批并行（默认 4，上限 8）；冷工具（schema 还没取回）也算可并行，它在这一批里只收到 teach 回执、不执行副作用。② **委派并发**——`delegate_*` 在子 Agent 侧一律 `Serial`；Director 侧只读委派可并发，跑几个由 `[agent] max_parallel_delegations` 决定，而**池子建在这一轮 Run 的 toolRunner 上**（`newDirectorToolRunner` 是唯一构造方式），不是进程级——"父占一格、子在同一格排队"的死锁形状从结构上不存在。

两个循环共用判据 `agents.toolCallIsParallelizable`。**新增可并发工具必须进 `signedReadOnlyAdditions` 或 `newTools` 集合并写明理由**（`TestDerivedMetadataMatchesLegacyTables`）；并发准入测试必须拿**真实画像**问判据——自己拼一个工具列表来测，测到的是假的。
### 5.2 声明面
`internal/toolspec/schemas.json` 当前 **50 条**，改动必须显式改基线数字（`registry_test.go:TestSchemasLoadAndDescribeEveryEntry`）。每个工具的完整契约 = schemas.json 的 description/parameters + `Spec` 的能力标签；并发/授权/截断/展示一律**从能力标签派生**，不再往任何名字表加条目。**不存在**名为 `flow_control` 的工具（流控制由 `agent_exit` 与 `ask_user_for_help` 承担）。
### 5.3 MCP、外部工具与技能
外部工具**不进全局注册表**（`toolspec` 仍是 `init()` 期写入的只读事实）：`tools.BuildExternalSpecs` 在运行期构造 Spec，经 `Deps.ExternalSpecs` 进 `Surface.rebuild()`，名字 `mcp__<server>__<tool>`，一律 Cold（走 deferred 目录 + `load_tool`），**不计入** §5.2 的基线。安全侧默认：**没有 annotations 一律按写处理**（`Mutates`+`Serial`+`NeedsAuth`），写类默认不注册，除非 `allow_write = true`。codeseek 是第一个内建 server，6 个手写桥经 curated 名单保留、不重复注册；**启动不等 MCP**（`Manager.Start` 只同步 spawn 子进程）。技能：目录进 system prompt 的稳定前缀，正文由 `use_skill` 按需取回。
### 5.4 安全机制

| 机制 | 实际行为 |
|------|----------|
| WorkspaceGuard | 危险工具（create/edit/delete/rename/run_bash）路径必须落在工作区内；只有"问用户"这一种强制，**没有硬拒绝路径**；放行状态三层（会话 / 项目级 `~/.yagent/settings.json` / YOLO） |
| UserConfirmManager | 走事件总线：发 `user_help_needed` 等 `user_help_response`，按 `request_id` 配对；这两个事件类型在 critical 旁路队列，永不丢弃 |
| `run_bash` 纵深防御 | **无黑名单**；信任 LLM 的 `is_dangerous` + 任何指向工作区外的绝对路径 token 都要授权（`safeSystemPaths` 例外，根目录恒危险） |
| 大小限制 | 编辑双向 10MB；read_file 单次 min(1500 行, 50KB)，>500MB 或二进制拒读（数值口径住 `internal/tools`） |
| YOLO / 分层守卫 | `-y` = **一切授权全绕过**（含工作区外路径）；`-Y` 隐含 `-y`，额外只做两件事：把 `ask_user_for_help` 摘出工具面 + 注入自主决策指令；`director/` 子包禁止 import `internal/agents`，子 Agent 依赖经 `agents/ports.go` 窄接口注入 |
## 6. 系统架构
### 6.1 消息流

```
用户 → TUI / HTTP / --prompt → Yagent(app) → DirectorAgent(planner)
                                              ├ delegate_repo   → RepoAgent   ┐
                                              ├ delegate_coding → CodingAgent ├ 各自跑 RunAgentLoop
                                              ├ delegate_browser→ BrowserAgent│  共享同一事件总线
                                              ├ delegate_chat/devops          ┘
                                              └ agent_exit
```
### 6.2 执行循环与"停止 / 继续"三层
- **子 Agent**：`RunAgentLoop(ctx, ExecutorConfig)`（`internal/agents/executor.go`）。每步 LLM 重试（指数退避 ≤30s）→ 三档压缩检查 → 带 `llmTimeout` 的调用 → 抽 `<thought>` → 纯文本回复则注入提醒或结束 → 工具调用交 `toolbatch` 分批并行 → `agent_exit` 立即返回；步数耗尽报错，panic 被 recover 并写 `turn_aborted`。**`Surface` 是唯一工具来源**（`Adapters` 已删）；`ExecutorConfig` 的按-Agent 标志（`StopOnFinish`/`StepRetries`/`NoActionRetryLimit`/`MaxParallelReadOnlyTools`）**没有中心默认**，漏一个就是那条路径静默少一套行为。
- **Director**：自己的 `director.Planner`（`director/planner_run.go`），额外有熔断器、未委派提醒（配额 3，耗尽后以 `plain_text` 收尾而不是报错）与 `activity.WithIdleTimeout` 包裹的委派超时。
- **A 活暂停**（`internal/pause`）：两个循环的 step 边界各有一行 `pause.From(ctx).Wait(ctx)`，闸门挂在任务 ctx 上（`http.NewTaskContext` 建、`Task.Gate()` 读回），嵌套委派自动继承。**闸门不取消 ctx**，所以恢复是"从阻塞点原地继续"而不是"一次失败的委派"；暂停期间 `activity` 的 idle **和** total 都必须显式冻结。
- **B 检查点重放**：两个循环各自只在**终止路径**上落一条 `agent_checkpoint`（不是每步一条），坐标里只存派生不出来的东西（step 游标、指纹、模型/档位、工作区事实、`delegation_id`）——消息正文、已取回的冷工具、T&P 块**刻意不存**。`memory.WithDelegationID` 把 `delegate_*` 的 `tool_call_id` 挂到委派 ctx，子 rollout 文件名带 `_{agent}` 后缀。**恢复不经过模型**：`Director.Run` 在 `planner.Run` **之前**处理 `PendingResumption`，结果作为同一个 `call_id` 的第二条 tool output（last-wins）交回，零 token、确定性。
- **C 降级交接报告**：`assessReplay` 的判据全部"不需要真跑一次就能判"，任一命中就改用**程序生成的**报告交回 Director 并写一张 `status=degraded` 的便签。**降级不是 error**——写成 error 的后果是 Director 把已做完的工作重做一遍。
### 6.3 路由（auto-routing）
`internal/llm/router.go` 的 **RoutingEngine 包裹每个 Agent 的引擎**，按任务难度路由到 fast / balanced / high；`Classify` 用 fast 模型输出 `{"tier":…}`（30s 上限，失败回落该角色 baseline）。`[llm.routing] mode = "auto" | "fixed"`。**优先级：TUI 运行时覆盖 > 路由档位 > `[llm.agents] <agent>`。** 运行中换模型不需要任务空闲（`Alt+M` / `:model`），代价是几个引擎指针会被并发替换，读写必须走各自的 getter/setter。**任何重建 Agent 引擎的地方都必须保留 `*RoutingEngine` 包装**，否则 auto-routing 静默失效（闸门 `internal/app/assembly_test.go:TestAgentEngineAlwaysWrapsWithRoutingEngine`）。
### 6.4 上下文与知识
四条通道各管一件事，**互不替代**：
- **Blackboard 便签**：每次委派 = 一张便签，**正文是交付物全文**，front-matter 是 `Handoff`。索引是**派生态且瞬态**（每轮重扫磁盘，只进这一次 LLM 调用的 messages，绝不进 `ConversationMemory`/rollout——这是它扛住压缩的唯一原因）。board 作用域 = session；`context_refs` 是**强调**不是准入；`status` 词表刻意没有 `paused`。→ `internal/blackboard`
- **Artifact**：超预算（默认 500 token）的委派全文落盘，上下文只留摘要 + ID，`read_artifact` 分页取回。
- **Blueprint**：**唯一的仓库级持久知识 sink**；**派生的不落盘，落盘的不派生**（模块级边由 `go/parser` 验过才写进派生层）。持久层 `~/.yagent/data/blueprint/{projectID}/blueprint.md` + `revisions/`，新鲜度三判据全部机械，**stale 是粘滞的**。读通道 `read_blueprint`；写通道是 `agent_exit` 的 `blueprint[]`，落盘只发生在 **Repo 完成接缝**。→ `internal/blueprint`
- **Skills / Thinklink**：技能 = 目录进 prompt 稳定前缀 + `use_skill` 按需取回正文（见 §5.3）；Thinklink 是 `<thought>` 块的持久 store，也是 ultimate 压缩的重建原料。
### 6.5 三档上下文压缩（`internal/compression`）
**阈值** = `min(256000, 模型目录 limit.context × 0.75)`（`YAGENT_COMPRESS_THRESHOLD` 可压过）；`[compression] context_compression_threshold` / `tool_result_keep_tokens` 就是这两个数的配置层（留空或填 0 = 删键 = 取代码默认 256000 / 200）。判定口径 = 上一步 provider 报的 `Usage.TotalInputTokens` 打底 + 此后新增消息的本地估算，计量缺失、还没跑过一步或列表被整段重写时必须作废。**判定只有一处实现 `compression.OverThreshold`**，两个循环各两处调用点共四处——不要再抄 `EstimateMessagesTokens(messages) > threshold`。总开关只有 `[compression] level` 一个键（`off` → 两个布尔全关；`soft` → 只开 `enable_context_compression`；`full` → 再加 `enable_ultimate_compression`），第三档还要非空 thinklink store。
1. **Rule**：按优先级截低价值工具结果（`deepthinking`/`design` 受保护）。
2. **Emergency**：T&P 块抽进 thinklink，最近 3 条保留原文，其余 LLM 摘要，记忆重写为 `[system, one user]`。
3. **Ultimate**：用 thinklink 日志重建（0 = 全部保留 T&P 块），最后硬截断。
三档都发 `context_*_compressed` 事件并写 `compacted` rollout 记录。
### 6.6 事件总线（`internal/messaging`）
`MessageDispatcher` 每 consumer 一条队列（容量只有一处定义 `NewDefaultMessageDispatcher()`）；普通事件满载即丢并限流告警，`user_help_needed`/`user_help_response` 走 **critical 旁路**（永不丢弃，满则丢最旧）。丢弃必须**可被知道**：`Dropped()` + 收尾 `WarnDropped(scope)`。
**并行必需的两个坐标**：`Seq` 由 dispatcher 在 `Publish` 里盖；`DelegationID` 由 `RunAgentLoop` 入口**一次**绑定（`Publisher.ForDelegation`），不是在十个发布点各传一遍——漏一处不报错，只留下没人能解释的现象。**`Source` 在并行委派下不再唯一**。总线类型清单以代码为准：`protocol/agent-events.yaml` 已落后于代码，`internal/protocol/agent_events.go` 头部写着 DO NOT EDIT 却含生成器不产出的手写类型，**生成物不能整体重跑**。
### 6.7 任务生命周期与持久化
`main.go` → `Yagent.Init(engine, repoPath)`（装配 MCP / 工具引擎 / 守卫 / 子 Agent / Director，sync.Once）→ TUI 建 Task(uuid + ConversationMemory) → `NewTaskRequest(...).WithProjectDir/WithUserMessage/WithMemory/WithResumed` → `ProcessCodingTaskWithCallback` / `ProcessConversation` → `Director.Run`（多轮复用同一 Memory）。
**`/resume` 的唯一事实来源是 rollout**：`~/.yagent/data/rollout/{projectID}/{ts}_{session}[_{agent}].jsonl`，入队即返回、攒批落盘（32 条 / 20ms，`Close` 会 join）；**读回自己写过的文件之前必须排干**。任务记忆 `~/.yagent/tasks/{taskID}.jsonl` 是 5s 防抖的副本，**不是**续跑来源。其余落点都在 `~/.yagent` 下：便签 `notes/{boardID}/{agent}/*.md`、artifact `data/artifacts/{id}`、蓝图 `data/blueprint/{projectID}/`、授权状态 `settings.json`、日志 `logs/`。
### 6.8 TUI
Bubble Tea **v2**（`internal/tui`）：一次性事件监听 cmd（**没有重放队列**）、弹窗守卫白名单（`taskCompleteMsg` 必须透传）、布局高度契约（侧栏四段抢同一份 `height-2`，让位序 token > Activity > ⧗≈⧉）、键位是**替换**语义。斜杠命令另有 `/plasma` 与 `/proposals`（**只改提案 JSON 的 `status`、绝不写 `*.prompt.md`**）：走 `components.TextPanel` 信息面板，错误只提示不 panic。
### 6.9 HTTP
`POST /api/{start_task,load_task,cancel_task,pause_task,continue_task}`、`GET /api/task_status`、`GET|DELETE /api/memory`、`GET /api/memory/:type`、`GET /api/history`、`GET /ws`。任务状态四档之外**另有 `paused`**（闸门不产生 task_complete）。WS 用 melody，每任务一个 Dispatcher + `WebSocketConsumer`，向所有连接广播 `realtime` envelope（**无按会话过滤**）；`Task.Gate()` 只从 ctx 读回、不在结构体里另存一份。
## 7. 配置系统

**解析顺序**：`--config`（原样使用，**绝不自动创建**）→ `--profile/-P` 或 `$YAGENT_PROFILE` 选的档（default = `~/.yagent/config/config.toml`，命名档 = `config/<name>.toml`，缺失则用内嵌模板生成 0600，`created` 是首启判据）→ default；`./config/config.toml` **不是第二级查找**（只有 `UserHomeDir()` 失败才走 CWD 相对路径）；一个 profile 就是一整份文件、互不继承。
**三级 Provider 覆盖**：`ResolveProvider(agent, tool)` = `[llm.tools] <tool>` → `[llm.agents] <agent>` → `[llm] use_provider`（Agent 七个：`director / coding / repo / chat / devops / browser / meta`；工具四个：`thinking / deepthinking / design / micro_agent`）。
**运行时写回只有一个内核**：`config/persist.go` 的 `SetKeyInSection`（文本级、保注释、**永不整文件重编码**——那会蒸发用户注释），`Persist*` 是薄封装；**被任何 `use_provider` / `fallback_providers` 引用的 provider 拒绝删除**。
**首次使用引导**：`yagent setup` 子命令（不装配 Agent/MCP，配置坏了也能跑）、TUI `/setup`（任务运行中或弹窗打开时拒绝；**写完要重启才对新引擎生效**）、`config.NeedsSetup` 判出 `SetupFreshInstall / SetupPlaceholderKey / SetupBroken` 时 `main.go` 自动进入；判据全部从配置本身推导，**没有"看过一次就不再问"的标记文件**。配置坏了不静默 `os.Exit(1)`，而是 stderr 三行人话 + 退出码 2。
**完整键表见 `config/config.toml` 与 `docs/config-guide.md`**（本文件不再抄 TOML 示例块）。

> **两条容易搞反的语义**：① 三级覆盖顺序是 `工具级 > Agent 级 > use_provider`，别在调用点自己拼优先级；② `max_in_flight_requests`、`[agent] tool_result_max_tokens`、`[blackboard] index_max_notes`、`[tools.deferred] budget_tokens` 的 **0 / 负值本身有语义**（如"不限流"），必须靠 **TOML 键的存在性**区分"没写"与"写了 0"——存在性在 raw 层用指针表达（nil = 没写这个键），**不要在 Config 上加非导出 presence 布尔**。环境变量急停：`YAGENT_CONCURRENCY`、`YAGENT_BLUEPRINT`、`YAGENT_BLACKBOARD`、`YAGENT_RESUME`、`YAGENT_MCP`、`YAGENT_SKILLS`、`YAGENT_COMPRESS_THRESHOLD`（只给调试）；已删除的键残留时由 `removedKeyHints` 启动逐条点名并给替代写法。
## 8. 开发与构建
### 8.1 构建

```bash
./build.sh                    # Rust(codeseek release) + Go 一体 → dist/bin/codeseek 与 ./yagent
SKIP_RUST=true ./build.sh     # 只构建 Go（复用已存在的 dist/bin）；BUILD_TYPE=debug；./build.sh clean|release|help
```
### 8.2 运行

```bash
./yagent                      # 默认 TUI；./yagent -p "问题"（非交互单轮）；./yagent http --port 9080
./yagent plasma <compile|test|sample|manifest|list|promote>   # 生成式 Agent 的编译/夹具/采样/store（不装配 Agent）
# 通用 flag: -d/--disable-agents  -c/--config  -y/--yolo  -Y/--full-yolo  -Q/--force-quit
```

工作目录即项目根（`os.Getwd()`），没有 `--cwd` 类参数。**没有 CI 质量闸门**：`release.yml` 只做构建 + 发布。
### 8.3 测试

```bash
bash scripts/check_all.sh                 # 本地闸门：build + vet + 十四把守卫 + 全量单测
RACE=true bash scripts/check_all.sh       # 再对并发包跑 -race（慢 3-8 倍，改到并发时手动跑）
go test ./... -count=1 -timeout 600s      # 26 个测试包，墙钟约 12s
```

**测试纪律**：① **不要写"永远不会失败"的测试**——断言不能在异步完成之前，夹具必须真的触发被测分支；`scripts/check_test_hygiene.sh` 按**名字**认断言（`t.Error*`/`t.Fatal*`，或 `assert*/check*/verify*/expect*/require*` 辅助），所以自定义等待辅助**不算**断言，"等异步"的用例仍必须补一条直接的 `t.Errorf`；函数体第一层不得出现裸 `t.Skip*`，同包只准一个 ANSI 剥离辅助。② **测试与生产必须共用同一个载体**：新增"生产只填 A、测试却填 B"的字段对，就是埋下一个永远不会红的测试。③ **链路级 E2E 只 mock 模型，不 mock 被测组件**：`internal/agents/e2e_*_test.go` 用真实 dispatcher、真实 `WorkspaceGuard`、真实便签盘、真实 rollout 文件，harness 接线顺序照抄 `internal/app/app.go`；脚本引擎**按 Agent 身份分派而不是全局调用序号**，且**必须先看 ctx**。④ **耗时必须由测试自己负责**：计时走 seam（`datamanager.taskFlushDebounce`、`agents.stepRetryBackoffBase`、`tools.defaultToolTimeout`），不要 `time.Sleep`；"扫目录再计数"的用例必须拥有那个目录（唯一 projectID 或 `t.Setenv("HOME", …)`）。
## 9. 编码规范与架构不变量
### 9.1 规范
错误用 `fmt.Errorf("…: %w", err)` 包装，不吞错误；长任务必须响应 `ctx` 取消；注释默认不写，只写"为什么"且不超过一行；`gofmt` 为准，但**存量文件有对齐漂移**（`internal/tui` 若干），改到被 `gofmt -l` 报出的文件时先 `gofmt -d` 区分"我写的"与"历史遗留"。`scan`/树遍历类的 fixture 落地后顺手跑一次 `gofmt -l <目录>`——`go build/vet/test` **都不看 `testdata/`**。
### 9.2 守卫与全局不变量
**十四把守卫**（`bash scripts/check_all.sh` 一条命令跑完；每条都对应一次"曾经静默漂移"）：

```
check_no_manual_lookup / check_toolspec_leaf / check_no_agents_import — 不许重新出现按名字查工具（FORBIDDEN 名单必须为零）；toolspec 不得反向依赖 agents/tools；director/ 子包不得 import internal/agents（扫传递闭包，防循环）
check_blueprint_leaf / check_plasma_leaf / check_llm_scripted / check_plasma_pyz_sync — blueprint 只准标准库 + util + projectid；plasma 只准 stdlib + toolspec + util + projectid + tokenutil；scripted 只准 stdlib + llm；pyz 生成物必须与源逐字节同步
check_supervise_leaf / check_shutdown_leaf / check_no_bare_go — supervise 只准标准库；shutdown 只准标准库 + supervise；裸 go 全仓硬禁、**无 PENDING 名单**（唯一例外：supervise 自己）
check_no_inline_atomic_write / check_file_sizes — tmp+rename 只准 internal/util/atomic.go 一处；director/ 非测试文件 ≤300 行，存量按 PENDING 冻结
check_agents_md_size / check_test_hygiene — AGENTS.md 体积棘轮（防本文件再次膨胀）；每个 Test* 必须能失败、裸 t.Skip 要有条件、同包只准一个 ANSI 剥离辅助
```

> **棘轮的纪律**：超限即红、长回去即红、改小了必须同步下调 PENDING 否则脚本主动报失步；一条常红的守卫等于没有守卫，所以 `check_no_bare_go.sh` 刻意不留名单。

**跨模块不变量**：
- **goroutine 只能经 `internal/supervise` 起**（`supervise.From(ctx).Go("名字", fn)`：具名 + recover + 可等待；`Drain(timeout)` 返回"哪几条还没退"的名字清单）。两条纪律：**需要"等这一批"的地方仍用本地 WaitGroup**（`toolbatch`、`tui_resume_stop`）——Drain 等的是整条域，把批次当成域会把不相关的后台工作算进来；**跑任务的那条 goroutine 不进任务自己的域**（收尾时 Drain 自己 = 死锁）。
- **锁不许跨过 IO；投递一律"锁内装配、锁外写"**（`internal/http` 六个状态点、`DataManager.FlushAll`；且**首错不得提前 return**——退出时"第一条刷失败"不该让后面 N-1 条任务记忆蒸发）。
- **排在闸门上的调用要替 ctx 让路，而且照样产出结果**：在飞闸门与委派池都 `select` 上 `ctx.Done()`，取不到格子返回错误而不是硬等。不变量：**每个 tool_call 必有一条 tool 结果**（少一条就是 provider 400），从未取得的一格绝不去做 `<-sem` 接收（会与其他释放方的接收互相吃掉）。
- **把指针装进 interface 的那一瞬间就不再等于 `nil`**：凡"具体类型指针 → interface"的返回必须在具体类型上先判 nil，否则"not wired"那条守卫永远不成立。
- **"配置项存在"不等于"配置项生效"**：判据只有一个——改这个值，有没有一条用户可观察的行为会变；新增配置项必须同时新增一个**能因为改值而失败**的测试。
- **"两份同形实现"必须各自有输入进聚合测试**（如 `agents.classifyStop` 与 `director.StopKindOf`）：加词表值时**先给聚合测试喂一个新输入**，再让两边实现去追它，否则只有一边漂走时测试是绿的。Director 是**门面 + 子包**；`toolbatch` 是无业务依赖的叶子包，不要往里加业务。
### 9.3 新增一个工具
① `internal/tools/` 实现执行器 → ② `internal/toolspec/schemas.json` 加 name/description/JSON Schema → ③ 实现旁 `toolspec.MustRegister(Spec{Effect, Frequency, Mutates, Serial, NeedsAuth, PathParams, Trunc, Display, Brief, Build})`（并发/授权/截断/展示**全部派生**）→ ④ 让它进某个画像的工具面（优先靠能力标签自动匹配；只有委派类工具才写 `Audience`），**先看清 diff** 再 `-update` golden → ⑤ 需要 LLM 的工具用 `client.GetToolEngine("<name>")` + `[llm.tools] <name>` → ⑥ 补 `internal/tools/*_test.go`，涉及循环则补 `agents` 的执行循环测试。**MCP 外部工具走另一条通道**（运行期构造 Spec、不进 schemas.json / 全局注册表 / golden），判据见 §5.3。
## 10. Director 行为准则

1. **禁止幻觉** — 不编造文件名/函数名/代码；不确定就委派 Repo。
2. **编码分离** — 不向用户输出代码块，所有修改经 `delegate_coding`。
3. **逐步执行** — 一次委派一个子任务，验证后再继续。
4. **强制委派** — 仓库探索走 `delegate_repo`；文件写走 Coding；Director 自己只用只读工具。
5. **禁止长驻进程** — 用 `go build` / 测试验证，不起 dev server。
6. **并行执行** — 只读工具与独立只读委派可以并行（由 `toolbatch` 调度）。
7. **思考先于行动** — 每次工具调用前给出 `<thought>` 块。

`<thought>` 格式契约（`internal/thinklink/thoughtplan.go`）：定界符字面成对、每轮恰好一个块、置于工具调用之前；`goal`/`step`/`reason`/`plan` 是固定小写 key 各占一行（`current goal`/`reasoning` 等别名会被归一）；`Validate()` 要求 `goal` 与 `reason` 非空且**至多一条** `[>]`；状态标记 `[x]` / `[>]` / `[ ]`。字段**值**用 `[agent] lang` 的语言书写，key、标记、标签保持英文。该块同时是 TUI thinklink 面板的内容与 ultimate 压缩的重建原料；**解析失败不报错、只静默丢失**，所以格式必须严格遵守。目前 Director、Coding、Browser 的 prompt 强制该格式；Repo/Chat/DevOps 未要求。

<!-- CODESEEK_INJECTION -->
# Code exploration: use CodeSeek MCP tools first

Before any Grep/Glob/Bash for code search, try CodeSeek tools first.
They give you AST-verified definitions with signatures and line numbers.

Tool priority (use in this order):
1. codeseek_search("query")      — FIRST for finding code by name or behavior
2. codeseek_callers("fn")        — REQUIRED before modifying any function
3. codeseek_callees("fn")        — to understand internal dependencies
4. codeseek_callgraph("fn", 2)   — to explore full calling context with depth
5. codeseek_skeleton("filepaths") — to explore file structure before reading full files
6. codeseek_snippet("fn", "filepath") — to read exact function implementation
7. Grep — ONLY for exact strings (error messages, UUIDs, log formats)
8. Glob — ONLY when you already know the exact filename pattern
<!-- /CODESEEK_INJECTION -->
