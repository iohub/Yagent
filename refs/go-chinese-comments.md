# Go 源码中文注释统计报告
生成时间: 2027-01-02 14:59:21

## 汇总统计

### 主项目
- **总 .go 文件数**: 852
- **含中文注释的文件数**: 332
- **占比**: 332/852 = 39.0%
- **中文注释行总数**: 8601
- **中文注释条总数**: 17224

### codeseek 子模块
- **总 .go 文件数**: 2
- **含中文注释的文件数**: 0
- **占比**: 0/2 = 0.0%
- **中文注释行总数**: 0
- **中文注释条总数**: 0

## 主项目明细表

| 文件相对路径 | 总行数 | 中文注释行数 | 中文注释样例 |
|---|---|---|---|
| internal/telemetry/ptc_metrics.go | 210 | 55 | ptc_metrics.go — PTC（Programmatic Tool Calling）漏斗埋点。; PTC 的六个工具（ptc_help / ptc_write / ptc_edit / ptc_read / ptc_c |
| internal/thinklink/thinklink.go | 270 | 55 | Package thinklink 提供 Director （Ultimate Context Compression）; 以追加方式实时记录 (1) 用户原始输入与 (2) Director 输出的 Thought & Plan 块。 |
| internal/tui/tui_dashboard.go | 332 | 55 | dashSectionBgHex 是类别行横带的字面量。走 truecolor 而不是 256 索引：索引 16–255; 终端主题整段重映射（base16 一类方案就把 16–21 派给背景色），同一条带子在一台机器上是 |
| internal/agents/director/planner_run.go | 276 | 54 | MaxNonDelegationPrompts 是没委派任何子 Agent 时允许注入提醒的次数。; 导出是为了让门面层与测试引用同一个值（agents 里曾有一份只有测试在读的同名常量）。 |
| internal/tui/ask_panel.go | 334 | 54 | ASK / AUTH 面板的排版与渲染（设计稿 §4）。; 单一来源：面板只渲染一次、缓存成字符串，行数就数这个字符串 |
| internal/agents/director/planner.go | 192 | 53 | EventPublisher 是 planner 需要的最小面。刻意**不含** ForDelegation：; Director 每任务只有一个，自己的流不会与自己混；它的 tool_call_* 事件本来就带 tool_call_ |
| internal/agents/director/planner_delegate.go | 221 | 53 | planner_delegate.go — 一步之内的收尾判定与委派编排。; 原本是 planner_run.go 主循环末尾那两段（404-527）：没有 tool_calls 时决定 |
| internal/config/mcp.go | 214 | 53 | 本文件维护 与 （通用 MCP server 的配置面）。; 与 blueprint.go / resume.go / blackboard.go 同构：Manager 的生命周期、 |
| internal/config/persist.go | 368 | 53 | 这套写回机制的唯一目的：改一个键，其它字节原样不动。; 禁止整文件 TOML 重编码 —— toml.NewEncoder 会丢掉用户注释、打乱字段顺序， |
| internal/pause/gate.go | 211 | 53 | Package pause 提供进程内的暂停闸门 —— docs/pause-resume-design.md 的 A ; 为什么是而不是：ctx 一旦取消就不可复活，而子 Agent 的 |
| internal/plasma/store.go | 404 | 53 | Store 是内容寻址的 Agent 仓库：; {root}/{name}/{hash}/bundle.json 不可变（主键 = hash） |
| internal/ptc/proc.go | 474 | 53 | RunnerName 是执行器在 ~/.yagent/bin 下的文件名（与 plasma.pyz 同一分发机制，§4.; stderrTailBytes 是子进程 stderr 的尾巴上限（§10：2 KiB tail，只用于拼错误消息）。 |
| internal/toolspec/effect.go | 217 | 53 | Package toolspec 是工具注册表的单一事实来源：一个工具的能力标签、频率档、; 授权要求、截断优先级与执行器工厂都在这里声明一次。 |
| internal/config/profile.go | 172 | 52 | config profile（多配置档）：一个 profile 就是**一整份 config.toml**，切换 pro; 本文件只做这件事，不读不写配置文件内容：路径解析的优先级 |
| internal/memory/rollout_writer.go | 576 | 52 | 落盘批量化（docs/structured-concurrency-design.md §7）：每条记录一次 write; 入队上限；满了就阻塞生产者（背压），绝不丢记录 |
| internal/tui/ask_keys.go | 403 | 52 | 按键与键帽是同一张表（设计稿 §5.3）。; 今天键帽写在 getHintParts（user_help_dialog.go:785-826）、实现在 handleS |
| internal/tui/ask_state.go | 327 | 52 | 决策面板家族（ASK / AUTH / ANSWER）的状态与队列。; 设计稿：docs/ask-panel-redesign.md。这里只放： |
| cmd_plasma_propose_input.go | 235 | 51 | 本文件是 的**材料装配**：把 propose.py 需要的输入文档; （prompt 全文 + 遥测摘要 + 允许改动的字段）在 Go 侧拼好。 |
| internal/tools/system_operations.go | 268 | 51 | runBashWaitDelay 是这道等待的上限。; 它是测试用的 seam（与 agents.defaultToolTimeout 同理）：不改它的话每条用例都要付 2 秒 |
| internal/config/stream_timeout.go | 155 | 50 | 本文件维护流式响应的三个超时旋钮的运行时全局值与程序保证默认值。; 背景：流式请求曾经只有一层（ctx 的 [llm].timeout，默认 10 分钟）。连接被中间 |
| internal/toolspec/profile.go | 223 | 50 | Profile 描述一个 Agent 的工具面：它能拿到哪些能力、明确排除哪些、; 以及（Director 专用）可以发放给 Meta 设计的 Custom Agent 的上限。 |
| internal/llm/engine_anthropic.go | 809 | 49 | provider 默认；<=0 表示不发，让服务端用自己的默认; defaultAnthropicMaxTokens 只在 provider 没写 max_tokens 时兜底。 |
| internal/plasma/compile.go | 266 | 49 | 旋钮范围。max_parallel_readonly_tools 的上限与 agents.MaxMaxParallelR; 及根 AGENTS.md §7 的同源；plasma 不能 import agents（会成环）， |
| internal/agents/blueprint_commit.go | 259 | 48 | 本文件是设计稿 §8 的落盘钩子：接在 Repo 完成的那个既有接缝上。; 仓库级持久知识只有这一个 sink —— KV 仓库记忆与 codeseek 自动沉淀已整体删除。 |
| internal/agents/director_surface.go | 338 | 48 | 本文件取代 director.go 的三处手工装配（buildToolAdapters / buildDelegateA; 装配规则、能力标签、授权要求都在注册表里，Director 只提供依赖（toolDeps）与委派流水线（delegate |
| internal/blueprint/scan_partition.go | 295 | 48 | 本文件实现 §4.2 的规模阈值与链折叠（伪代码原样沿用，含两条确定性裁决，见 partitionNode）。; dirNode 是 partition 的中间形态：目录树的一个节点。 |
| internal/config/active_profile.go | 154 | 48 | active_profile：用户**选定**的档，持久化成 ~/.yagent/active_profile（一行纯文; 它回答的问题只有一个：。 |
| internal/config/profile_create.go | 149 | 48 | profile 的语义：一个档就是一整份 config.toml，新建 = 把某处已有的字节抄过来。; 这段逻辑住在叶子包而不是根包，是因为它有**两个**调用方：CLI 的 |
| internal/toolspec/profiles.go | 125 | 48 | 六个内建 Agent 的能力画像。这里是的唯一表达：; 过去它散在 5 个 lookupToolFunc/switch 里，漏一个 case 就是一个工具静默消失。 |
| internal/tui/tui_profile.go | 192 | 48 | / —— 在 TUI 内切换 config 档（方案 A：只改）。; 这个文件刻意**不**碰运行期状态，这是整个设计的核心： |
| profile_resolve.go | 153 | 48 | config profile 的**路径解析**：优先级、默认值、以及。; 放在根包而不是 internal/config：判据的来源是 flag 与环境变量，而它们只存在于这里； |
| internal/agents/repo.go | 211 | 47 | repoFinishReminder 是 Repo 停在纯文本上时的那一句提醒。; 它刻意**不是**通用那条（）：Repo 的报告本身就是 |
| internal/agents/trampoline.go | 335 | 47 | 本文件是 trampoline 驱动器（设计稿 §6.2 / ADR-14）：把"生成策略在 Python、; LLM 与流式在 Go"这条分工落成一个同步循环。 |
| internal/compression/compressor.go | 183 | 47 | Package compression — compressor.go — P0-1 Phase 3-0：上下文压缩编排; 从 DirectorAgent 抽取紧急压缩（第二级）与终极压缩（第三级，thinklink 重建）的 |
| internal/config/blueprint.go | 174 | 47 | 本文件维护 （仓库蓝图，docs/repo-blueprint-design.md v4）的运行时配置。; 与 resume.go / blackboard.go 同构：蓝图的派生、注入、落盘钩子、导出、GC 五处都要问同一件事 |
| internal/telemetry/otlp.go | 342 | 47 | 本文件是本地 span 落盘的 **OTLP JSON 信封**编码层（设计文档 §9 本地存储）。; 为什么是新信封而不是自研 NDJSON：trace 文件要被 agx（agx-tui，按内容识别 OTLP JSON |
| internal/telemetry/tracer.go | 393 | 46 | spanKey 是存入 context.Value 的非导出 key 类型（照 internal/pause/gate.; 非导出 struct 而非字符串，避免与其他包的 key 冲突）。 |
| internal/thinklink/thoughtplan.go | 288 | 46 | 结构化 Thought & Plan 块。; 旧格式是自由 markdown（ + 加粗小标题 + 复选框），Go 侧只能靠 |
| internal/tools/repo_operations.go | 492 | 46 | toolCaller 是 repo 桥对 MCP 客户端的**全部**需求：判活 + 调一个工具。; 抽成接口是为了让这条契约能被单测钉住（真 MCP 客户端要起子进程）； |
| internal/tui/ask_budget.go | 132 | 46 | 整屏高度分配的唯一口径（设计稿 §4.2.1）。; 实测事实：今天 footer + 正文 + tab 恰好等于 termHeight，**没有一行余量** |
| internal/tui/tui_chrome.go | 269 | 46 | 输入面板的骨架字符。顶/底边框是手绘的而不是交给 lipgloss 的 Border，; 因为需要在边框线上嵌入模式标签、光标坐标与快捷键提示（lipgloss 不支持边框标题）。 |
| internal/tui/tui_view.go | 648 | 46 | bodyLayout 是正文那几列的唯一口径：View 与所有会改写 viewport 尺寸的路径（resize、切标签; computeBodyLayout 收 totalLines 而不是读 m.viewport：每个标签页各有一份内容，溢 |
| internal/agents/plasma_behavioral.go | 222 | 45 | 本文件是阶段 5b：真 LLM 行为夹具（ADR-3 的下半层）。; 与 5a 的分工：5a 用 scripted 引擎验**接线**（工具解析、exit 契约、步数预算、 |
| internal/agents/plasma_meta.go | 245 | 45 | 本文件是 的**驱动器**（设计稿 §6.2 / ADR-14 / ADR-15）。; 分工：生成策略在 Python（plasma.pyz generate，P10），LLM 采样与流式在 Go |
| internal/config/plasma.go | 325 | 45 | 本文件维护 （docs/plasma-architecture.md §7.4）的运行时配置，走（与 blackboar; **两套取值约定不许混**（坑 13/26）：<=0 = 取默认（max_loaded_agents / max_llm |
| internal/llm/delegate_lifecycle.go | 112 | 45 | 这一文件是「委派生命周期」事件与 payload 形状的唯一定义处（P1-B）。; 为什么与 delegate_queue_progress.go 分开：那一份管的是**排队等槽**（拿到槽位之前）， |
| internal/plasma/proposal.go | 242 | 45 | 本文件是的落盘契约在 Go 侧的唯一实现。; 写侧是 Python（），读侧与判决侧是 Go（TUI 的 ， |
| internal/telemetry/otlp_export.go | 282 | 45 | otlp_export.go — OTLP/HTTP 远程导出器（设计文档 §7.2，里程碑 M2）。; 结构：有界队列（chan，容量 exportQueueBatches 批）+ 一条 supervise 管辖的 runn |
| internal/tui/render.go | 1215 | 45 | skipBodyTools 的判据来自注册表的 Display=DisplayCompact 声明。; 未注册的名字一律展开正文（与历史白名单行为一致）。 |
| internal/tui/tui_thinklink_fork.go | 284 | 45 | tui_thinklink_fork.go — thinklink 全屏按 b 键 fork 新会话：以某个节点为切点，; 切点有两条来源：A. rollout 行序（/resume 恢复的会话，坐标 RolloutOrdinal，异步读文件） |
| internal/agents/coding.go | 409 | 44 | backtick 是反引号字符，用于在 Go 字符串中嵌入代码标记; gitCheckpointPromptSection 是 Git Checkpoint 章节的提示词内容 |
| internal/agents/concurrency.go | 157 | 44 | 这一文件是的判据集中地（docs/structured-concurrency-design.md §8.2/§10）。; 两条闸门各自属于一个**循环**，不是进程： |
| internal/agents/director/planner_compress.go | 233 | 44 | compressionAudit 是一次压缩的：模型名、阈值解析结果、入口计量快照，; 以及写 compacted 快照的回调。 |
| internal/agents/director/planner_llm.go | 299 | 44 | planner_llm.go — Director 主循环里的那段：带退避的重试、事件发布、; provider 计量刷新，以及拿到响应之后的全部记账（token、rollout、ai_response 事件、 |
| internal/agents/plasma_fixture.go | 417 | 44 | 本文件实现 plasma.FixtureRunner（阶段 5a 的执行侧）：跑夹具要 Surface、RunAgent; scripted 引擎，三样都在 plasma 的 import 白名单之外（叶子约束）。静态断言只装配 Surface |
| internal/app/app.go | 865 | 44 | aiChunkStreamHandler 构造的; StreamHandler：deepthinking / design / micro_agent 三处共用，三者的现有 |
| internal/artifact/format.go | 198 | 44 | format.go — artifact 落盘格式的编解码（v1 纯 JSON / v2 front-matter + ; 为什么要有 v2：v1 把整份 Artifact（含 full_text）json.MarshalIndent 成一个  |
| internal/compression/threshold.go | 159 | 44 | ContextWindowRatio 压缩阈值与模型上下文窗口的比例系数：; token 用量超过窗口的 75%（0.75）即触发压缩，为工具结果和模型输出预留余量。 |
| internal/mcp/client.go | 646 | 44 | Env 是追加给子进程的环境变量（覆盖同名项）：第三方 server（github 这类）靠它拿 token；nil =; RequestTimeout 是**单条 JSON-RPC 请求**自己的 deadline，与调用方的 ctx 取小： |
| internal/ptc/run.go | 617 | 44 | RunStats 是一次运行的宿主侧统计：tool_calls 由宿主计数（不信 runner 的自报），; distinct_tools 是本次调过的不同工具数，wall_ms 是宿主墙钟（§11.1）。 |
| internal/tui/tui_update_system.go | 222 | 44 | tick 链唯一性守卫; 不变量：任一时刻，一个 model 上最多只应有一条活跃的 tick 链。否则每 100ms |
| cmd_plasma_evolve.go | 402 | 43 | 本文件是 ：离线进化管线的**驱动器**（§6.8）。; 分工是 ADR-1 的直接结果：Python 产出候选（评分 + 变异），Go 裁决候选 |
| internal/config/defaults.go | 127 | 43 | DefaultMaxSteps 定义各 agent 的默认最大步数; 来源说明: default_config.toml 中的值作为，此处为 |
| internal/llm/router.go | 395 | 43 | Tier 是模型自动路由的三个档位。; 快速模型：特别简单的执行类 / 运维类任务 |
| internal/skills/skills.go | 412 | 43 | 技能注册表：磁盘约定 + 合并语义 + 逐条账目。; 与改动前最大的区别是 Load 永不返回 nil 注册表：目录存在但读不出时记进 |
| internal/blueprint/index.go | 275 | 42 | 本文件是设计稿 §6.1 的形状②（spine + edges）渲染器：常驻注入的唯一形态。; 定案沿用 v3：常驻只用 ②，purpose 永不进常驻 —— 边是唯一无可替代的确定性事实， |
| internal/config/artifact.go | 139 | 42 | 本文件维护 段的运行时配置：read_artifact 的分页预算、; search_artifact 的返回预算，以及磁盘清理（TTL / 每项目配额）。 |
| internal/llm/stream_watchdog.go | 181 | 42 | 流式响应的三层兜底：; 首字节 http.Transport.ResponseHeaderTimeout（engine_*.go 构造期） |
| internal/steering/steering.go | 166 | 42 | Package steering 提供「实时 steering」的进程内邮箱 —— 用户在 Agent 运行中提交的转向; 指令。执行侧（Director Planner）只认 ctx 上的 *Mailbox：在 step 边界上把游标之后的 |
| internal/agents/director/planner_rollout.go | 172 | 41 | planner_rollout.go — Director 的落盘记录：终止事件、检查点、压缩快照。; 这些原本是 planner_run.go 里的闭包。主循环那个文件按行数冻结 |
| internal/blackboard/handoff.go | 275 | 41 | Handoff 是一次委派的结构化交付物。它是便签 front-matter 的 canonical 内容，; 也是 ContextPack、read_note 与 Director 摘要的共同渲染源。 |
| internal/blueprint/freshness.go | 263 | 41 | 本文件是设计稿 §5 的里的那两条可判定部分：; (a) 结构指纹不符 → 整片注解可疑（答） |
| internal/llm/llm.go | 798 | 41 | GetRouter 返回启动时构建并缓存的自动路由器（可能未启用）。; CloseIdleConnections 关闭默认引擎与所有已缓存 provider 引擎的空闲连接。 |
| internal/tools/workspace_guard.go | 387 | 41 | mu 保护下面四个授权状态：Director 会并行委派（internal/agents/specs.go:71），同一; 一边被 Check 读、一边被 RequestAuth 写 —— 无锁是 。 |
| internal/tui/tui_resume_list.go | 574 | 41 | tui_resume_list.go — /resume 会话选择器的几何层（docs/resume-tui-redes; 列宽按显示宽度算、截断只走 common.Ellipsize，否则中文任务名把一行顶到 135 格后软换行多出一行（F1 |
| internal/tui/tui_tasks.go | 345 | 41 | submitFromEditor 提交输入框内容（alt+s / ctrl+s 共用）。; ensureSessionID 保证本次提交有一块确定的便签板。 |
| cmd_plasma_propose_run.go | 266 | 40 | 本文件是 的**编排本体**：校验 → 可用性 → 目录 → 材料 →; 子进程 → 信封校验。一步一道门，顺序即诊断顺序。 |
| internal/agents/delegate_lifecycle.go | 120 | 40 | 这一文件是「委派拿到并发槽之后」的可观测性（P1-B）：生命周期事件; （delegate_started / delegate_finished）与执行期心跳（status_update |
| internal/llm/engine_openai.go | 605 | 40 | 流式与非流式必须是**两个** transport，只差一个 ResponseHeaderTimeout：; · 流式：SSE 的响应头在开始生成时就到，这个字段量的是真正的首字节（TTFT）， |
| internal/llm/scripted/scripted.go | 271 | 40 | Package scripted 是确定性的 llm.Engine 替身：按回放预设响应。; 它从 internal/agents 的 e2e 测试里提升出来（ADR-12），因为 5a 结构夹具必须在**生产路径 |
| internal/memory/rollout_stop.go | 205 | 40 | StopFacts 是的最小事实集。; 只从 rollout 的**尾部**读：终止事件与检查点都由写入端保证落在文件末尾 |
| internal/supervise/supervise.go | 332 | 40 | Package supervise 给进程里每一条 goroutine 一个名字、一次 recover、一个等它的人。; 存在理由（docs/structured-concurrency-design.md D1）：这 24 处裸 go 里  |
| internal/tui/setup_keys.go | 916 | 40 | 引导向导的按键分派、表单行规格与首启必答项（docs/setup-wizard-ui-design.md §3、§5）。; formGroup 是表单的一区：分组必须与 queueProviderOp / config.WriteProvide |
| internal/agents/spawner.go | 203 | 39 | 本文件实现 plasma.Spawner（P8）：把一次生成跑成一个**同步**子进程。; 为什么是同步而不是常驻连接：见设计稿 §3.5 —— 常驻连接要动 internal/mcp 的 readLoop |
| internal/config/sandbox.go | 182 | 39 | 本文件维护 段的运行时配置（docs/sandbox-implementation-design.md §7.1）。; 结构与 ptc.go 完全同构：启动时初始化 + 全局唯一事实源。理由也一样——两个消费点 |
| internal/tools/mcp_specs.go | 335 | 39 | 本文件把翻译成 toolspec.Spec。; 它不进全局注册表：动态规格只经 Deps.ExternalSpecs 到达 Surface.rebuild()， |
| internal/plasma/manifest.go | 158 | 38 | 本文件是 Python 侧唯一的**只读**能力/码表来源（设计稿 §6.3 的 manifest.json）。; 为什么必须由 Go 发布而不是让 Python 自己写一份： |
| internal/sandbox/wrap.go | 177 | 38 | Wrap 是 internal/tools 与 internal/ptc 唯一需要调用的入口：在 cmd.Start(); 清洗环境变量、按配置决定是否包裹 OS 沙箱，并把进程重写交给平台实现。 |
| internal/telemetry/otlp_decode.go | 274 | 38 | 本文件是 OTLP JSON 信封的**解码层**（otlp.go 的逆运算），并导出给各包测试与离线工具用。; 为什么导出：trace 落盘从 NDJSON 换成信封之后，全仓六处测试读取器（telemetry / llm / |
| internal/agents/plasma_gate.go | 156 | 37 | 本文件是的**唯一**判据（ADR-15）与它的端口适配。; 为什么判据在 agents 而不在 toolspec：它要读 [plasma] 配置、找解释器、stat |
| internal/blueprint/doc.go | 247 | 37 | docSchemaVersion 是本文档格式的版本号。; 认不出的版本**不猜**：Parse 返回 ErrUnknownVersion，由调用方决定"整份语义丢弃、 |
| internal/blueprint/prose.go | 288 | 37 | 本文件是的渲染器：read_blueprint 与委派前缀都走这里。; 常驻注入只用 index.go 的形状②（骨架），散文的入口只有这里 —— |
| internal/config/ptc.go | 159 | 37 | 本文件维护 段的运行时配置（docs/ptc-design.md §14）。; 与 blackboard.go / artifact.go 同构：走。 |
| internal/tui/components/model_select_dialog.go | 318 | 37 | ModelOption 是模型选择器中的一行：provider 名 + 其配置的模型 + 上下文窗口。; 配置中的 provider 名，确认后经 Selected 回传 |
| internal/tui/tui_plasma.go | 245 | 37 | 本文件是 命令：列 store、看某份 Agent 的诊断、升档。; 三条纪律（与 internal/tui/AGENTS.md 的斜杠命令条目同源）： |
| cmd_plasma.go | 253 | 36 | 本文件是 的命令树与共享装配（设计稿 §7.2）。; 装配纪律（§7.2 的列）是硬约束：manifest / list / promote **不装配 Agent** |
| cmd_plasma_compile.go | 239 | 36 | 本文件是 与 的执行体。两者的前半完全相同; （Elaborate → Compile → Link），差别只在与。 |
| internal/acp/permission.go | 232 | 36 | permission.go — ACP 的权限回路：把 yagent 的 user_help_needed 事件翻成; session/request_permission 请求，再把用户在 IDE 里点的按钮翻回 user_help_re |
| internal/agents/executor_steer.go | 136 | 36 | executor_steer.go — 子 Agent 循环的实时 steering 注入点。; 用户在任务运行中提交的转向指令挂在任务 ctx 的 steering.Mailbox 上（internal/steeri |
| internal/compression/emergency.go | 266 | 36 | DefaultEmergencyCompressKeepLastN 紧急压缩保留的最后 N 个 Thought & Pl; emergencySummaryMaxTokens LLM 总结输出最大 token 数 |
| main.go | 499 | 36 | --profile/-P 与 --config 同时给出时 --config 胜出；短名用大写 -P（-p 已是 --p; setupCmd 只写 config.toml，不装配 Agent/MCP：配置坏到加载不了时是唯一顺序。 |
| cmd_profile.go | 358 | 35 | 子命令树：list / create / delete / path / use。; 与 同形：**不装配 Agent**（不起 MCP、不连 codeseek、不进 TUI），只碰磁盘上的 config. |
| internal/agents/ports.go | 92 | 35 | 本文件定义按消费方划分的窄接口（ports），用于解耦各 Agent 对; globalctx.GlobalCtx 巨型上下文的依赖：每个 Agent 构造函数只声明 |
| internal/config/blackboard.go | 134 | 35 | 本文件维护跨 Agent 便签板（docs/blackboard-handoff-design.md §9）的运行时配置; 与 deferred_tools.go 同构：便签的索引与预算被装配层与执行循环深处读取 |
| internal/gitinfo/gitinfo.go | 139 | 35 | Package gitinfo 读取一个仓库的事实：HEAD 的 sha、当前分支名、origin URL，; 以及工作区是否脏（Status）。 |
| internal/telemetry/model.go | 150 | 35 | Package telemetry 提供零依赖的、OTel GenAI 风格的可观测性基础设施（设计文档 §5 的; internal/telemetry 层）。 |
| internal/agents/activity/activity.go | 214 | 34 | Package activity 提供监视机制：固定总时长超时必然误杀长任务，故有动作就续 idle、持续无动作才取消。; DefaultCheckInterval 是 CheckInterval 未配置（≤0）时的默认监视轮询间隔。 |
| internal/config/skills.go | 173 | 34 | 本文件维护 （用户技能目录与注入预算）的运行时配置。; 与 blueprint.go 同构：技能注册表在 app.Init 里加载一次，但目录预算、 |
| internal/http/task_manager.go | 332 | 34 | taskRetention 是终态任务在表里保留多久。它是测试用的 seam（同 datamanager 的; taskFlushDebounce）：不改它的话，这条用例要么等一小时，要么只能断言常量。 |
| internal/tui/components/profile_select_dialog.go | 346 | 34 | ProfileOption 是配置档选择器中的一行。Path 由调用方算好（组件层不知道 profile 布局规则）；; NotCreated 只对 default 有含义 —— 它是内置档，config.toml 可能还没生成，此时必须标出 |
| internal/agents/director/recovery.go | 224 | 33 | RecoveryConfig 恢复配置。; 步骤重试次数 |
| internal/agents/spawn.go | 95 | 33 | spawn.go — 每次委派一个新实例（docs/structured-concurrency-design.md D; 为什么这件事值得做：内建子 Agent 的结构体几乎全是**不可变接线** |
| internal/agents/telemetry.go | 129 | 33 | DelegationMetrics 是一次委派结束后可观测的指标切片（ADR-6 + ADR-13）。; 写入点是 directorToolRunner.Call 的 outcome 汇聚处 —— meta / custom  |
| internal/blackboard/index.go | 199 | 33 | 便签索引：从磁盘派生的一页目录，让每个 Agent 一落地就知道。; 它是**派生态**：每次调用都重扫磁盘，不进 ConversationMemory 也不进 rollout。 |
| internal/tui/components/dialog_list.go | 94 | 33 | 列表型对话框（ModelSelectDialog / AgentSelectDialog）共用的排版原语：; 尺寸、行数预算、滚动窗口、列宽分配与文本截断。集中在一处可保证两个对话框 |
| internal/agents/director/meta_handler.go | 106 | 32 | meta_handler.go — 自定义 Agent 注册表（P0-1 Phase 2d，P9a 收缩）。; P9a 之后这里**只剩注册表**：MetaAgentHandler（List/Register/Get/Names/L |
| internal/blueprint/scan_collect.go | 183 | 32 | FileRecord 是 WalkDir 单遍收集的一条记录（代码与文档/配置共用）。; 相对 POSIX 路径（WalkDir 原生产生，从不过 ..） |
| internal/telemetry/metric_otlp.go | 201 | 32 | metric_otlp.go — OTLP metric 编码器（设计文档 §7.4，里程碑 M3）。; 本地 metric 落盘是自定义 NDJSON（{ts,service,type,metric:{name,kind,v |
| internal/toolspec/queries.go | 175 | 32 | 本文件是的入口，用来替代原先散在 8 处的名字表：; toolTruncationPriority / isInteractiveUserTool / skipBodyToo |
| internal/tui/dim.go | 262 | 32 | 压暗背景的唯一内核：有待答求助/授权时把整屏其余部分推远一档，让面板浮上来。; 为什么重写颜色而不是加 SGR 2（faint）：faint 由终端自行解释，Apple Terminal 根本不实现， |
| internal/tui/tui_resume_stop.go | 157 | 32 | tui_resume_stop.go — 会话清单的（docs/resume-tui-redesign.md §3，R2; 判据走 memory.ReadRolloutStopFacts（尾读），不走 ReadRolloutMemory（整读） |
| internal/compression/truncate_results.go | 154 | 31 | DefaultContextCompressionThreshold 触发上下文压缩的**软**阈值（第一档规则截断的门; DefaultContextCompressionHardThreshold **硬**阈值（第二/三档 emergen |
| internal/plasma/consistency.go | 221 | 31 | PromptTokenBudget 是系统提示的 token 上限（warning 档，不阻断）。; 留余量的理由：tokenutil 的降级是一次性粘滞的，退回 len/4 后对中文约 4 倍低估， |
| internal/plasma/fixture_workspace.go | 159 | 31 | 本文件是 5b 的**沙箱复制**：夹具工作区快照（store 里的原始字节）在行为夹具执行前; 复制到一个临时目录，执行完删掉。 |
| internal/toolspec/schemas.go | 191 | 31 | schemas.json 是 description + parameters 的单一事实来源。; 它从 internal/agents/tools.json 搬来（D1）：注册表启动即与 Spec 集合双向对账， |
| internal/tui/components/compression_dialog.go | 308 | 31 | CompressionField 是压缩对话框里的一行（键名 / 空框占位 / 焦点行说明）。; 写回 config.toml [compression] 的键名，同时是界面标签 |
| internal/tui/components/info_dialogs.go | 326 | 31 | InfoPanel 是信息类对话框的按键契约。model 的分发按**接口**认它们，而不是往类型; switch 里逐个加 case —— 漏加的那个面板会同时失去 Esc 与滚动（按键漏给编辑模式， |
| cmd_plasma_propose.go | 154 | 30 | 本文件是 的命令层：flag、可选注入、渲染。; 编排本体在 cmd_plasma_propose_run.go，材料装配在 cmd_plasma_propose_inp |
| internal/agents/director/planner_steer_interrupt.go | 82 | 30 | planner_steer_interrupt.go — 的 Director 侧。; 上一批的 steering 注入点在 step 边界与收尾判定之前：它只在**一步走完之后**才看邮箱。 |
| internal/agents/ptc_prompt.go | 68 | 30 | PTC（Programmatic Tool Calling）指导段的**文本与注入判据**。; 为什么它不是第七个 .prompt.md：prompt_export.go 的 builtinPromptTable 把 |
| internal/llm/provider_error.go | 128 | 30 | ProviderHTTPError 是 provider 返回非 2xx 响应时的结构化错误：保留 HTTP 状态码与; 响应体里的 error.code / error.type / message。 |
| internal/tui/ask_wrap.go | 187 | 30 | 决策面板家族唯一的折行口径（设计稿 §6.2）。; 为什么不复用 wrapPlain（setup_render.go:339）：它按 rune 硬切超长 token， |
| internal/tui/tui_search.go | 182 | 30 | 搜索命中的行首色带。只设 Background 不设 Foreground：日志单元格自带颜色，; 外层 fg 会被内层转义覆盖，命中文本反而更难辨认。 |
| internal/tui/tui_update_timeline.go | 255 | 30 | timelineFullscreenUpdate — 原 L2266–2486 原样移动; timelineFullscreenUpdate 处理全屏时间线模式下的所有消息。 |
| cmd_plasma_support.go | 112 | 29 | 本文件是六个 plasma 子命令的共享装配：从配置派生 Elaborate 默认值、按 hash 读取; 升级批准、以及 compile / test 共用的前半。 |
| internal/agents/resume_state.go | 88 | 29 | resume_state.go — 重放入口：把交回 RunAgentLoop（§6.2）。; 为什么走 ctx 而不是给 ExecutorConfig 加字段、或改六个子 Agent 的 Run 签名： |
| internal/blueprint/scan_options.go | 122 | 29 | R2 扫描器的常数集中定义（设计稿 §10：配置只有 5 个键，其余是常数）。; 这些常数将来进 [blueprint] 配置注释时逐字引用 —— 别处不许出现魔法数。 |
| internal/llm/engine.go | 268 | 29 | 锚定标记，true 表示此消息永不压缩; 截断标记，记录工具结果被截断的信息 |
| internal/agents/blueprint_view.go | 136 | 28 | 本文件是设计稿 §6 的 Agent 侧视图：一处把渲染成能进; system prompt 的字符串，三处注入点共用同一份。 |
| internal/app/plasma.go | 104 | 28 | 本文件是生成式 Agent（plasma）在装配层的唯一落点：判可用性、装 trampoline、; 启动期清孤儿 workdir。 |
| internal/blueprint/section.go | 115 | 28 | Package blueprint 是仓库级导航知识的落盘形态：一份 markdown 文档，; 内容由 Repo agent 每次执行完成时提交的折叠而来 |
| internal/config/resume.go | 131 | 28 | 本文件维护（docs/pause-resume-design.md §8.4）的运行时配置。; 与 blackboard.go 同构：这些预算被装配层与循环深处读取（executor 的检查点写入、 |
| internal/messaging/message_publisher.go | 108 | 28 | publisherCore 是共享的那一份：dispatcher 会在每个新任务被换一次; （IntegrateMessaging），而 Publish 从各条 goroutine 上读它。 |
| internal/tui/components/resume_dialog.go | 271 | 28 | ResumeDialog 断点续跑确认框：展示中断原因、步数、未完成计划项与悬空工具调用，; Enter 续跑 / Esc 仅浏览。由 /resume 恢复出中断会话后弹出。 |
| internal/tui/tui_profile_create.go | 115 | 28 | —— 在 TUI 内新建一份 config 档。; 存在理由只有一条：面板里能**选**已有档，却一直不能**建**新档，想用一个新档必须切到 |
| internal/llm/toolargs_progress.go | 117 | 27 | ToolArgsProgress 把 CallOptions.OnToolArgsDelta 的字节增量聚成一个可查询的; 它解决的病：模型生成一条超长工具参数（agent_exit 的整份正文等）时 StreamHandler |
| internal/shutdown/shutdown.go | 116 | 27 | Package shutdown 把进程信号接成一条 ctx 取消链。; 存在理由（docs/run-bash-hang-fix.md §4）： 起了自己的进程组之后，终端信号就不再 |
| internal/tools/adapter.go | 203 | 27 | maxFallbackRawLogBytes 是兜底日志里原始入参的字节上限：一次被 max_tokens 截断的; write_file 参数可能有几十 KB，全量进日志会把这条线索本身埋掉。 |
| internal/tui/i18n.go | 894 | 27 | 授权确认弹窗选项; 授权确认弹窗快捷方式 |
| internal/tui/tui_tabs.go | 555 | 27 | 正文虚拟化状态与 viewport 必须同版本一起存，否则恢复后 bodySync 以为窗口没变而跳过 SetConte; sessionID 决定这块会话用哪块便签板：同一 tab 内多次任务共享结论，换 tab 或清空会话才换新 id（见  |
| internal/agents/blueprint_evidence.go | 148 | 26 | 本文件是设计稿 §7.5 第 2 条的采集端：一条提交能覆盖哪些模块，; 由决定，而不是由模型说了什么决定。 |
| internal/agents/director/planner_delegation_budget.go | 65 | 26 | planner_delegation_budget.go — 单 turn 委派次数上限（[agent] max_del; 存在的理由：DelegationAttempts 一直只自增、全仓没有消费者，于是"一个 director turn |
| internal/agents/git_checkpoint.go | 757 | 26 | 今天**没有任何代码读这个文件**（只有 persistState 写、clearState 删）：它是一份给人看的证据; docs/pause-resume-design.md 的 P2 阶段会把它接进恢复侧。 |
| internal/blackboard/resolve.go | 329 | 26 | ContextPack 的默认预算。可被 [blackboard] 配置覆盖（通过 ResolveOptions）。; 内联内容：全文，或预算不足时的节选（不再为空） |
| internal/plasma/render.go | 132 | 26 | 本文件是的**唯一**渲染实现。; 为什么在 plasma 而不是在某一个调用方里：同一批账目有两个读者 —— CLI 子命令 |
| internal/tools/flow_control.go | 170 | 26 | maxAgentExitReasonRunes 是 agent_exit 的 reason 在工具层的兜底上限（按 ru; schema 里 reason 的 maxLength 是 500（给模型的引导），这里是唯一会真正拒绝的那道关： |
| internal/tui/tui_update.go | 202 | 26 | keepListening 覆盖层模式（全屏 timeline / thinklink、历史、恢复选择器）消费掉一条; 事件后补回监听：listenForEvents 是一次性 cmd，本轮不接替，通道里后续到达的事件就 |
| internal/agents/plasma_cli.go | 152 | 25 | 本文件跑**离线一次性** Python 子命令（ / / ）。; 与 spawner.go 的 ExecSpawner 是两条路，不合并： |
| internal/agents/specs.go | 192 | 25 | git 快照工具。执行器由 Coding 每次 Run 用当次的 GitCheckpointManager 绑定，; 因此这里只声明能力与档位；绑定缺失（非 git 仓库或配置关闭）即不可用。 |
| internal/blueprint/commit.go | 93 | 25 | 本文件是设计稿 §8 的落盘口子 + §14 的多进程策略。; 没有新执行体：不起 goroutine、不排队、不调模型、不需要引擎与档位。 |
| internal/tools/browser_operations.go | 577 | 25 | BrowserOperationsTool 把上游 browser-control CLI 的子命令暴露成 yagent; 与其它工具层一样，它只做三件事：参数 → argv、输出 → 紧凑文本、失败 → 可自诊的提示。 |
| internal/blueprint/gc.go | 136 | 24 | 本文件是 §5.3 的第 2、3 条：孤儿子节的老化清理。; 为什么必须有它：模块集合是**派生**的，所以目录改名/删除后，旧注解永远不会再被扫到， |
| internal/llm/fallback.go | 176 | 24 | fallbackEntry 封装一个fallback engine及其元数据; FallbackEngine 实现 Engine 接口，支持带权重的故障转移。 |
| internal/telemetry/trace_key.go | 80 | 24 | trace_key.go — trace 落盘文件的 key：session_id（净化后）优先，无 session 回; 文件命名契约（设计文档 §9）： |
| internal/tui/common/list_metrics.go | 146 | 24 | 列表型表面（对话框与引导向导）共用的排版原语。; 这些函数原先是 components 包内私有的（dialog_list.go）。引导向导也需要同一套 |
| internal/tui/components/help_dialog.go | 586 | 24 | 对话框内容最大宽度（窄终端自动降级为单列）; 内容最小宽度 |
| internal/tui/layout/engine.go | 153 | 24 | Region 定义布局区域; IsEmpty 检查区域是否有效 |
| internal/tui/tui_proposals.go | 209 | 24 | 本文件是 命令：列待审批的内建 Agent prompt 提案、看 diff、判决。; **最重要的不变量：判决只改提案 JSON 里的 字段，绝不改写任何 。** |
| internal/agents/browser_agent.go | 166 | 23 | BrowserAgent 浏览器自动化 Agent：通过外部 browser-control CLI 驱动真实 Chro; Go 侧不直接讲 CDP——所有动作都是 exec 一次 CLI 子命令，浏览器进程与工作区 |
| internal/agents/director/planner_provider_error.go | 71 | 23 | planner_provider_error.go — P0-C：provider 报时的兜底压缩。; 阈值体系（planner_compress.go 的三档）是**事前预防**；这里是**事后兜底**：即便阈值没拦住 |
| internal/agents/module_docs.go | 201 | 23 | 局部文档注入（docs/agents-md-slimming-design.md §5）。; 包内住在 internalAGENTS.md。运行时注入的只有**目录级**那几份 |
| internal/agents/prompt_export.go | 67 | 23 | 本文件把内建 Agent 的 prompt 全文以**只读**形态导出（P12a：; 要把基准文本交给 Python 侧做确定性 diff 提案）。 |
| internal/app/blueprint_runtime.go | 162 | 23 | blueprintRuntime 是本进程对的全部持有：派生循环 + 存储根 + 生效配置。; 三件事在这里收口，而不是散到各 Agent 的构造函数里： |
| internal/app/mcp.go | 205 | 23 | codeseekCuratedBridges 是的手写桥对照表。; curated 的服务端工具不能同时以 mcp__codeseek__<name> 再注册一次 —— 同一个能力两个名字 |
| internal/blueprint/atom.go | 175 | 23 | 原子的落盘形态：**一行一条**，可见正文 + 行尾 HTML 注释里的元数据。; 为什么必须是一行：折叠是行级手术，git diff 只动那一行，段内容许长到几十条而合并仍然可靠。 |
| internal/compression/options.go | 42 | 23 | Options 是上下文压缩在执行层的**唯一**选项载体。; 存在的理由：同一组语义曾经在 ExecutorConfig 与 PlannerConfig 里各写一份、还各用一套名字 |
| internal/http/task_gate.go | 56 | 23 | task_gate.go — 任务上下文与暂停闸门（A 层）的装配。; 闸门必须与 ctx 同时创建：执行侧只认 ctx（RunAgentLoop 与 Director Planner 在 |
| cmd_plasma_render.go | 192 | 22 | 本文件是 plasma 子命令的渲染层。分成 JSON 与人读两条路，但**判据只有一份**：; JSON 是同一批字段的机器可读形态，不是另一套计算。人读模式也不许省略关键信息 —— |
| internal/agents/types.go | 58 | 22 | AgentResult 封装 sub-agent 的完整执行结果; 完整文本输出（程序化消费：输出解析/RepoSummary/错误消息）；不注入 Director LLM 上下文 |
| internal/models/score.go | 135 | 22 | 高智商基准权重：DeepSWE / SWE-Bench Pro / GPQA Diamond 计 1.5，其余计 1.0; ai_score = Σ(benchmark_score × weight)，求和范围为候选模型的基准交集。 |
| internal/plasma/ir.go | 155 | 22 | Package plasma 是生成式 Agent 的编译器与 IR。; 边界：本包只做的判定，不执行 Agent、 |
| internal/recovery/circuit_breaker.go | 146 | 22 | circuitBreakerMetricName 是 yagent.circuit_breaker.open.count; 低基数纪律（设计文档 §8）：CircuitBreaker 没有名字字段（一个 breaker 就是一个实例）， |
| internal/agents/toolbatch/plan.go | 59 | 21 | Package toolbatch —— 工具调用调度器（叶子包）。; 本包是纯调度器：不感知任何业务语义（不 import llm/tools 等业务包）， |
| internal/blueprint/prosepath.go | 115 | 21 | 本文件是 I14（）的判据来源。; 它挂在 AnchorChecker 上而不是 Snapshot 上，理由有两条： |
| internal/blueprint/scan.go | 206 | 21 | Scan 是 R2 扫描器的唯一入口（§4）：项目根护栏 → 单遍收集 → 折叠 → 边 → 指纹 → 快照。; 零 LLM、零写盘、零执行；每次调用返回全新 Snapshot（I15 不可变语义）， |
| internal/plasma/palette.go | 39 | 21 | PlasmaPalette 是生成式 Agent 的默认能力上限：只读族 + 收尾 + 取回冷工具。; 它刻意**不等于** toolspec.ProfileDirector.Palette —— 后者含 FSWrite\|S |
| internal/toolspec/spec.go | 379 | 21 | Callers 声明谁可以调用这个工具；零值 CallerDirect = 只有模型直接调用，; 与 PTC 引入之前的全部既有工具语义完全一致（direct 工具面不看这个字段）。 |
| internal/tui/components/timeout_dialog.go | 181 | 21 | TimeoutOption 是超时对话框的一个预设选项。; 规范 duration 字符串（如 ），TUI 层用 time.ParseDuration 解析 |
| internal/agents/deps.go | 70 | 20 | depsFor 组装一次工具装配的公共依赖。; AgentName 用的是画像键（//…），不是 Name() 的显示名 —— |
| internal/ptc/edit.go | 245 | 20 | Edit 是一次「唯一命中」的 find/replace（§6）。; EditOutcome 是整批编辑的结果。Content 只在全部成功时回填（整批原子）。 |
| internal/tools/cog_budget.go | 59 | 20 | CogToolBudget 由装配层（internal/app）注入，把 [tools.llm.<slot>.timeo; 解析成实际预算；返回 ≤0 表示未配置。用包级变量注入而非构造参数， |
| internal/tui/ask_reader.go | 218 | 20 | ctrl+o 全屏阅读器（设计稿 §6.3）。; 它是：面板里只留折叠摘要，全文在这里逐字可读。 |
| internal/agents/exit_payload.go | 57 | 19 | DefaultMaxExitPayloadBytes 是 agent_exit 原始参数（Function.Argume; 为什么收尾这一步需要字节上限：它是唯一没有预算的通道 —— 交付正文（报告 / 长代码）被塞进 |
| internal/blackboard/gc.go | 157 | 19 | GCOptions 是便签板的清理参数。零值都是，由调用方（config 层）负责填默认值。; TTL 是 board 目录的存活时长：目录 mtime 超过它就整板删除。<=0 表示不按时间清理。 |
| internal/config/llm_timeout.go | 71 | 19 | 本文件维护 LLM API 调用超时的运行时全局值。; 背景：LLM 调用超时的默认值分散在配置默认值与多处兜底常量中，且引擎持有 |
| internal/http/types.go | 110 | 19 | ========== Socket.IO 消息结构 ==========; SocketMessage 是 AgentEventEnvelope 的类型别名，保持向后兼容 |
| internal/llm/inflight.go | 88 | 19 | 进程级在飞请求闸门（docs/structured-concurrency-design.md §8.4）。; 为什么是进程级而不是每引擎一份：429 是 provider 的全局属性。两个引擎各放 8 格 |
| internal/memory/rollout_ctx.go | 54 | 19 | rollout_ctx.go — 父子会话之间的两个关联坐标，走 ctx 下传。; 为什么放 memory：写入端分属 internal/agents（executor）与 internal/agents |
| internal/plasma/report.go | 76 | 19 | 本文件是 report.json 的**落盘形态**与它唯一的读回入口。; 为什么单独成文件：写侧在 store.go（Put 落盘），读侧有两个读者 —— 进化管线与 |
| internal/tui/common/hintbar.go | 100 | 19 | 键帽行的配色沿用面板既有字面值（235/250/243/238），搬家不改外观。; HintDescStyle 给调用方复用同一种说明文字配色（补全面板等）。 |
| internal/tui/components/routing_dialog.go | 220 | 19 | RoutingTierView 是自动路由某一档的展示数据（由 tui 层从 llm.RouteSnapshot 映射，; 避免 components 包依赖 llm）。 |
| internal/tui/components/telemetry_content_dialog.go | 186 | 19 | TelemetryContentOption 是 OTel trace 消息体上报档位的一个可选值。; off \| ref \| full（与 telemetry.ParseContentMode 的写法一致） |
| internal/tui/tui_helpers.go | 220 | 19 | 获取终端尺寸，消除启动闪烁 — 使用 syscall 避免外部依赖; 退出前取消还在跑的任务：StartTUI 返回后 main 紧接着跑 FlushAll / yagent.Close， |
| cmd_plasma_render_evolve.go | 200 | 18 | 本文件是 的跨语言账目类型与渲染。; 账目形状（Python 侧 的 stdout）与 是**契约**： |
| internal/blueprint/scan_edges.go | 107 | 18 | 本文件实现 §4.3 的边抽取：go/parser ImportsOnly + go.mod module path 前; → 目录→目录边 → 聚合到模块级；package main 即入口（同一次解析零额外成本）。 |
| internal/blueprint/scan_manifest.go | 149 | 18 | 五个纯文本解析器（§4.3 的 manifest 事实来源）。全部确定性输出：排序、去重、零随机。; 它们只做，绝不执行任何读到的命令 —— 蓝图派生层不跑构建（§4.3）。 |
| internal/browserctl/session.go | 228 | 18 | Result 是一次 CLI 调用的结果。非零退出码不是 error：; 上游失败往往携带可自诊的信息（stderr 提示、trace 目录），交给工具层整形后再交给 LLM。 |
| internal/ptc/manifest.go | 82 | 18 | ValidatorVersion 进 cache_key：校验器口径一变（护栏名单、L 层规则）就 bump 它，; 让所有旧 state.json 的校验缓存自动失效（§8）。 |
| internal/sandbox/linux_mock.go | 45 | 18 | Linux 后端当前只有 mock：macOS 优先落地（Phase 1），Landlock 是 Phase 2。; 保留 mock 而不是不建这些符号，是为了让 通过、让 main.go 的 |
| internal/tokenutil/tokenutil.go | 65 | 18 | Package tokenutil 提供基于 tiktoken-go 的 token 数估算工具。; 使用 cl100k_base 编码（适用于 GPT-4/GPT-3.5/Codex 系列模型）， |
| internal/tools/specs_ptc.go | 153 | 18 | PTC（Programmatic Tool Calling）工具族的 Spec 声明（docs/ptc-design.m; 六个工具一律 EffectPtc + Hot + CallerDirect： |
| internal/tui/tui_history.go | 683 | 18 | historyStyles 预计算的样式集合，避免每帧重建; 选中行背景色 (lipgloss.Color string) |
| internal/tui/tui_steer.go | 76 | 18 | tui_steer.go — 运行中提交 = 投递 steering。; 任务跑着的时候输入框一直可以打字（见 tui_tasks.go 的 submitFromEditor 头注），此前 |
| internal/tui/tui_stream_discard.go | 59 | 18 | tui_stream_discard.go — 时把半截流式条目从 transcript 里整条丢掉。; 执行侧（Director 的 planner_steer_interrupt.go / 子 Agent 的 execut |
| internal/util/atomic.go | 94 | 18 | AtomicWriteOptions 描述一次原子写的落盘语义。零值可用：不建目录、0600、; tmp 后缀 .tmp、不继承原文件权限。 |
| internal/agents/blueprint_tool.go | 164 | 17 | 本文件是设计稿 §7.1 的读通道： 是蓝图唯一的散文入口。; 常驻注入只有形状②（目录 + 边），所以必须靠一次主动读取 —— |
| internal/artifact/summary.go | 92 | 17 | EstTokens 保守估算字符串 token 数：; ASCII 字符约 4 字符/token、非 ASCII 字符（如中文）约 1 字符/token。 |
| internal/models/autoupdate.go | 109 | 17 | DefaultAutoUpdateURL 是模型目录按周自动更新的下载地址。; AutoUpdateInterval 是本地副本的保鲜期：mtime 距现在不足一周时启动不联网， |
| internal/telemetry/meter.go | 118 | 17 | 低基数标签白名单（设计文档 §8）：; 允许出现在指标标签里的只有 error.type 与 yagent.tier（本包内置），以及 GenAI 语义约定的 |
| internal/tools/search_operations.go | 176 | 17 | maxGrepMatches 是 grep_search 单次返回的匹配条数上限。**内部常量，不是工具参数** ——; 加参数会改工具 schema 与 tool_surfaces.golden。超限的行照样读、照样数，只是不入列： |
| internal/tools/specs_file.go | 205 | 17 | 本文件是 Spec 声明的公共支撑。工具的能力标签、频率档、授权要求全部集中在; specs_*.go，与实现同包；Registry.Validate() 保证 schemas.json 与此处声明双向 |
| internal/acp/runner.go | 68 | 16 | runner.go — ACP 与 yagent 执行体之间唯一的接缝。; 为什么要这条接缝：一轮对话在真进程里要装配 dispatcher、注册消费者、换全局 |
| internal/agents/devops.go | 117 | 16 | DevOpsAgentParams 聚合 NewDevOpsAgent 所需的全部依赖。; 用具名字段替代原先 13 个位置参数，让调用点自文档化。 |
| internal/agents/director/stop_kind.go | 59 | 16 | stop_kind.go — Director 侧的停止原因分类。; 本包不能 import yagent/internal/agents（scripts/check_no_agents_i |
| internal/agents/director_adapter.go | 67 | 16 | DirectorAdapter 桥接旧 facade (director.go) 与新模块化组件 (director/ ; 实现 Strangler Fig 模式的第一步过渡：Metrics 收集和 CircuitBreaker 逻辑迁移。 |
| internal/blueprint/display.go | 70 | 16 | 本文件是渲染层的共用显示原语（形状②的索引行与按需视图都要用）。; 拆出来不是为了，是因为 §15 的棘轮把新文件钉在 300 行： |
| internal/plasma/grade.go | 50 | 16 | 本文件是的唯一判据（ADR-9 的准入列 + ADR-4 的升级门）。; 为什么需要一个函数而不是让调用方各自比字符串：判据有两半，而两半都容易被写漏一半 —— |
| internal/telemetry/session_ctx.go | 41 | 16 | session_ctx.go — session_id 走 ctx 下传，供 trace 落盘按 session 分文件; 为什么走 ctx 而不是给 Start/End 加参数：Start(ctx, name, kind, opts...)  |
| internal/agents/chat.go | 102 | 15 | ChatAgentParams 聚合 NewChatAgent 所需的全部依赖。; 用具名字段替代原先 10 个位置参数，让调用点自文档化。 |
| internal/agents/plasma_defaults.go | 58 | 15 | PlasmaDefaults 从配置派生 Elaborate 的默认值。; **不许硬编码**（设计稿 §4.2）：生成出来的 Agent 必须继承这台机器上真实生效的超时、 |
| internal/blackboard/board.go | 144 | 15 | Enabled 报告便签板是否可用。唯一判据是 YAGENT_BLACKBOARD=0：; 写便签、读便签、注入索引、启动清理四处都问它，开关规则因此只有一份。 |
| internal/blueprint/guard.go | 108 | 15 | 两条根护栏。它们的共同点：**宁可拒绝建蓝图，也不要一份假装可信的蓝图**。; 没有这两条，就会扫出几千个模块， |
| internal/blueprint/store.go | 86 | 15 | RootEnv 覆盖存储根，只为测试与这一条真实需求存在; （与 YAGENT_NOTES_ROOT 同族）。 |
| internal/http/websocket.go | 362 | 15 | HandleWebSocket 设置WebSocket处理器; 发送连接确认消息 |
| internal/messaging/consumers/tui.go | 909 | 15 | 工具参数生成期的进度（llm.StartToolArgsStatusUpdate，每 2 秒一条）：打成面板; 正文等于每 2 秒往终端刷一行 map[...]，这里只给一行紧凑文案。 |
| internal/ptc/stub.go | 240 | 15 | pyIdentRe 是 Python 标识符的近似正则（参数名/字段名能安全写进 .pyi 的前提）。; pyKeywords 是写进签名会变语法错误的 Python 关键字。 |
| internal/tools/deepthinking.go | 151 | 15 | engineMu 保护 engine：TUI 现在能在任务运行中切 provider，而 SetEngine 与 Exe; 可选的流式处理器，如果设置则使用流式推理 |
| cmd_acp.go | 106 | 14 | ：把 yagent 当 ACP Agent 挂在 stdio 上（Zed 等 IDE 是 ACP Client）。; 装配序列照抄 main.go 的 runHTTP / promptOnce，只有两点不同： |
| internal/agents/director/planner_steer.go | 49 | 14 | planner_steer.go — 实时 steering 的注入点。; 用户在 Agent 运行中提交的转向指令挂在任务 ctx 的 steering.Mailbox 上（internal/s |
| internal/agents/external.go | 44 | 14 | External 是两件套的注入点。刻意做成一个值而不是两个入参：; depsFor 已经有 5 个入参，而这两件事的装配来源是同一处（app.Init）—— |
| internal/blueprint/revisions.go | 122 | 14 | 本文件是 的滚动快照（§3.1：fold 前的整档，留 5 份）。; 它存在的唯一理由是 §5.3 第 3 条：**必须有 Undo**。 |
| internal/browserctl/policy.go | 156 | 14 | Policy 是浏览器侧的访问守卫。; 只拦是不够的：页面内点一个链接就能跳走， |
| internal/config/deferred_tools.go | 58 | 14 | 本文件维护 deferred tool schema（docs/tool-registry-design.md §7）的; 与各 Agent 局部配置的关系：工具面是的东西，而注册表与画像 |
| internal/embedbin/embedbin.go | 191 | 14 | 读取已安装的版本信息; 创建 checksums 副本，用于最终写入 |
| internal/http/task_executor.go | 158 | 14 | ExecuteTask 执行任务的通用函数; 使用任务的可取消上下文 |
| internal/tools/design.go | 156 | 14 | engineMu 保护 engine：TUI 现在能在任务运行中切 provider，而 SetEngine 与 Exe; 可选的流式处理器，如果设置则使用流式推理 |
| internal/tui/anim.go | 109 | 14 | animCycleDuration 是进度条从 0% 走到 100% 所需的墙钟时长，决定动画速度。; 可调：调大动画更慢、调小更快。 |
| internal/tui/setup_embed.go | 99 | 14 | 在主 TUI 里嵌入引导向导（/setup）。; 为什么运行中不进向导：向导独占键盘，而任务事件必须有消费者 —— listenForEvents 是一次性 |
| internal/tui/tui_keymap.go | 120 | 14 | 本文件维护 TUI 的按键翻译表（[tui.keybindings] → 消费点里的规范键名）。; 语义是**替换**而不是追加：规范键名（ 这些）是各 switch 分支的字面量， |
| internal/agents/director/board_index.go | 59 | 13 | messagesForLLMCall 返回喂给本次 LLM 调用的消息列表：原样加上便签板索引，**不改调用方的切片**; 名字即契约——调用点写成 ， |
| internal/llm/delegate_queue_progress.go | 33 | 13 | StatusUpdateEventType 是 status_update 事件名。它承载「长耗时操作期间的进度」这类上; 工具参数生成（phase=tool_args）与委派槽排队（phase=delegate_queue）。复用既有协议类型 |
| internal/memory/rollout_types.go | 396 | 13 | TraceID 是一次 task 的遥测 trace 坐标（设计文档 §7 #9）：把 rollout 这份"唯一带结构; 恢复语义的流"与 traces 的 jsonl 对上号。只加一个 omitempty 字段 —— 旧 rollout 文 |
| internal/ptc/check.go | 144 | 13 | Limits 是 PTC 的运行时预算（§11.1 / §14）。零值字段由 withDefaults 按 Defaul; 一份 Limits 会同时发给 runner（limits 帧）与宿主自己用（工具调用/emit/结果的硬上限）。 |
| internal/skills/render.go | 80 | 13 | Catalog 渲染注入 system prompt 的目录块。; 形状与 deferred 工具目录同族（一行一个 name: description + 一行截断标记）： |
| internal/tools/user_confirm.go | 233 | 13 | IsAffirmativeAnswer 是的**唯一**判据。; 两个消费点共用它：WorkspaceGuard 的逐次授权与 plasma 升级批准门（P9b）。 |
| internal/tui/components/info_text_panel.go | 53 | 13 | TextPanel 是信息面板：单列、可滚动。; 存在的理由： 与 的输出是诊断（）、夹具账目与 diff —— |
| internal/tui/setup_presets.go | 104 | 13 | Provider 端点预设（表单屏 ）。; 这些 URL 是，不是权威：网关地址会改，路径也会改。所以预设只填空字段 |
| internal/agents/director/project_context.go | 24 | 12 | project_context.go — projectID 的唯一算法入口（转发到 internal/projecti; 这里原本还负责读取并缓存工作区根的 YAGENT.md/CLAUDE.md/AGENTS.md。那份注入已整体删除： |
| internal/agents/tool_logger.go | 191 | 12 | toolLoggerMu 保护 toolLogger / toolLogFile 全局变量与 ensureToolLog; 重开逻辑。只读工具并发执行（toolbatch 游程组）后，多个 goroutine 会同时 |
| internal/config/tool_timeout.go | 34 | 12 | 本文件解析。; 背景：deepthinking/design 曾把 10 分钟硬编码在工具实现里（deepthinking.go:84、 |
| internal/llm/netretry.go | 97 | 12 | transientNetErrs 常见瞬时网络 errno，通过 errors.Is 匹配包装链。; transientNetErrKeywords 字符串兜底关键词（需先 ToLower）， |
| internal/memory/rollout_convert.go | 188 | 12 | LLMMessageToResponseItems 将 llm.Message 转换为 ResponseItem 列表; thinking/reasoning 会被回灌给 provider（AGENTS.md §2.3），所以它属于 |
| internal/plasma/elaborate.go | 174 | 12 | Defaults 是扩充最小 spec 时的取值来源。plasma 是叶子包、不 import config，; 所以配置值由装配层读出来后作为值传进来（与 blueprint 的预算/projectID 同一取向）。 |
| internal/projectid/projectid.go | 45 | 12 | Package projectid 把项目的绝对路径折算成文件系统安全的目录名。; 为什么单独成一个包：这个 ID 同时是 rollout 目录（）、 |
| internal/tools/file_edit.go | 239 | 12 | 动过行尾就必须看得见：不写这一行，; 只能靠猜（根 AGENTS.md §11 坑 43）。 |
| internal/tools/skill_operations.go | 112 | 12 | use_skill 的执行器。它只认 toolspec.SkillSource 这个窄接口，不认识; *skills.Registry —— 于是 internal/tools 不必依赖 internal/skills， |
| cmd_plasma_promote.go | 90 | 11 | 本文件是三个子命令：manifest（能力清单）、list（store 目录）、; promote（升档 + 指针切换）。三者的共同点是**不装配 Agent**：只要 config + store。 |
| cmd_plasma_sample.go | 88 | 11 | 本文件是 ：借生产引擎发一次调用，把 llm.Response 原样打出来。; 它是的（§7.2）：不装 Agent、不跑循环，只验引擎与 tier 解析这条路。 |
| internal/agents/compression_options.go | 29 | 11 | compressionOptionsFromConfig 是 [enhanced_commander] 压缩段到执行层选; 它同时服务两侧装配：四个启用压缩的子 Agent（repo / coding / devops / browser， |
| internal/llm/slow_call.go | 44 | 11 | SlowLLMCallThreshold 是「慢 LLM 调用」的告警阈值：单次调用耗时达到它就打一条; slog.Warn。120s 的来由：默认 [llm] timeout 是 10m，而一次的调用通常 |
| internal/skills/frontmatter.go | 114 | 11 | parseFrontMatter 解析技能文件头部的 块。; **这不是 YAML 解析器**：只认两种形状 —— |
| internal/agents/director/exit_payload.go | 32 | 10 | exit_payload.go — agent_exit 载荷上限在 Director 侧的同一条判据。; 为什么这里是副本而不是 import internal/agents 的那一份：scripts/check_no_age |
| internal/agents/director/metrics.go | 66 | 10 | MetricsCollector 负责收集和聚合 Director 的可观测性指标。; 生产侧只有 LLM 耗时这一路真的在记账（planner_run.go 每步调一次 RecordLLMDuration） |
| internal/agents/director/planner_diag.go | 62 | 10 | planner_diag.go — 会话启动的与计量诊断附注。; 存在的理由只有一个：事后取证。rollout 里必须能回答 |
| internal/agents/director/planner_memory.go | 27 | 10 | planner_memory.go — 本轮用户输入落进 ConversationMemory 的唯一一处。; 这里原本是 planner_run.go 主循环开头那几行。搬出来的理由没变：那个文件的行数被 |
| internal/app/skills.go | 47 | 10 | skillDirs 是技能目录的加载顺序：用户级 → 项目级 → [skills] dirs。; 后者覆盖前者（同名的最终获胜者是可预测的：越靠近项目越具体）。 |
| internal/browserctl/spawn.go | 88 | 10 | spawnHardCap 是单次命令读取的字节上限，超出即停止累积。; 业务层的裁剪按 Config.MaxOutputBytes，这里的上限只为兜住失控输出占满内存。 |
| internal/tui/tui_update_autocomplete.go | 260 | 10 | shouldAttemptCompletion 只查基本状态与光标位置、避免调用 m.input.Value()；实际字; scheduleAutocomplete 启动或重置补全防抖：细粒度缓存键（单词+是否有/）提高命中率，Value()/ |
| internal/util/ctx.go | 30 | 10 | detachedDeadline 继承 parent 的取消信号与 Value，只把 deadline 换成零值。; Deadline 恒为零值：本类型的全部意义就是让派生上下文不继承父级 deadline。 |
| internal/agents/checkpoint.go | 45 | 9 | checkpoint.go — 子 Agent 停止时落一条 agent_checkpoint 的薄封装。; 真正的写法在 memory.WriteCheckpoint（父子两个写入包不能互相 import， |
| internal/agents/toolargs_progress.go | 31 | 9 | toolArgsProgressInterval 是「模型正在生成长工具参数」的 status_update 上报间隔。; 写成 var 只为让测试把它调小（否则一条用例要等满 2 秒）——与 toolHeartbeatInterval 同族。 |
| internal/config/default_config.go | 41 | 9 | EnsureConfigExists 检查指定路径的配置文件是否存在，如果不存在则自动生成模板配置。; 生成的配置来自嵌入到二进制中的 default_config.toml。 |
| internal/llm/tool_arguments.go | 24 | 9 | UsableToolArguments 报告 raw 是否能被当作工具参数对象使用。; 判据：能 unmarshal 进 map[string]interface{} 且结果非 nil。 |
| internal/logging/logger.go | 263 | 9 | taskID 管理变量，带 RWMutex 保护; traceHandler 是 slog.Handler 的装饰器：每条**带 ctx** 的日志自动多两个字段 |
| internal/mcp/protocol.go | 141 | 9 | Instructions 是服务端自带的说明。codeseek 真的会发，; 以前被整个丢掉；收下后进状态账与 /mcp 面板，而不是让模型自己猜。 |
| internal/plasma/telemetry.go | 60 | 9 | TelemetryRecord 是遥测账本的一行（ADR-6）。一行而不是整个会话：; rollout 是重放账本，拿它做分析会把进化器耦合到重放格式变更上，且要反复解析大文件。 |
| internal/ptc/cache.go | 71 | 9 | State 是 <name>.py.state.json 的内容：校验缓存 + 失败计数 + 上次运行统计（§8）。; maxStateBytes 是 state.json 的读取上限（它只是缓存，不需要很大）。 |
| internal/blackboard/note.go | 321 | 8 | ok \| error \| degraded（后两档由系统判定，见 handoff.go：没有 paused，停住的委派不; Handoff 是便签的 canonical 内容；Summary 只是 v1 读者的兼容位。 |
| internal/browserctl/config.go | 76 | 8 | BinaryName 是上游安装出的可执行文件名（crates.io 上的包名是 browser-control-cli; MaxWaitSeconds 是本系统允许的最长等待秒数（browser_wait 的上限）。 |
| internal/tools/file_operations.go | 745 | 8 | maxListDirEntries 是 list_dir 单次返回的条目上限。**内部常量，不是工具参数** —— 加参; 这条工具的 schema 与 tool_surfaces.golden；而它要挡的是一个真实事故：一次 list_dir |
| internal/tools/specs_browser.go | 81 | 8 | 14 个浏览器工具的能力标签。argv 组装与结果渲染仍在 browser_operations.go 的; browserToolSpecs 表里，name/description/parameters 在 schemas.js |
| internal/agents/tool_budget.go | 27 | 7 | newToolResultGate 构造子 Agent 侧的写入预算闸门（两处落账点共用的判据都在 toolresult; projectID 必须与 read_artifact / FinalizeResult 同源（都是 ComputePr |
| internal/browserctl/render.go | 181 | 7 | RenderSnapshot 把 压成紧凑文本：; 丢掉坐标（LLM 用不上）、按 kind+text+href 去重（导航栏/列表页常见）、文本截断。 |
| internal/globalctx/repo_context_store.go | 32 | 7 | RepoContextStore 带锁的仓库上下文存储。; 替代原 GlobalCtx.RepoSummary 共享可变字段：Director 在处理 delegate_repo |
| internal/messaging/message_consumer.go | 22 | 7 | 旧版接口，保持向后兼容; Consume 处理事件，返回 error 触发重试机制 |
| internal/tools/specs_code.go | 108 | 7 | codeseek 桥接的仓库理解与调用图工具。; 并发说明：这些执行器走同一条 MCP stdio 管道。响应侧本来就按 request id |
| internal/tools/specs_cog.go | 87 | 7 | 认知族：隔离上下文的子 LLM 推理。无副作用，可与其他只读工具并发。; deepthinking / design 的结果不可重取（一次分析可能几千 token），标受保护不被截断 —— |
| internal/tui/components/dialog.go | 177 | 7 | SetBounds 把新的终端尺寸广播给栈内每个对话框。; 对话框的 width/height 是入栈前由调用方 SetBounds 一次性快照的（组件自己不读 |
| scripts/protoc-gen-yagent/generator_go.go | 142 | 7 | 事件类型常量; ===== 事件类型常量 =====\n") |
| scripts/protoc-gen-yagent/generator_schema.go | 148 | 7 | 为每个事件类型创建一个 JSON Schema 定义; 添加 event 字段作为判别器 |
| internal/agents/director/toolargs_progress.go | 27 | 6 | toolArgsProgressInterval 是「模型正在生成长工具参数」的 status_update 上报间隔。; 写成 var 只为让测试把它调小（否则一条用例要等满 2 秒）。 |
| internal/agents/list_notes_tool.go | 103 | 6 | list_notes 让子 Agent 自己枚举便签板上有什么。; 此前它只有 read_note：引用得由 Director 传进来，Director 忘了传就等于没有。 |
| internal/agents/tool_timeout.go | 15 | 6 | isInteractiveUserTool 判断给定工具是否会阻塞等待用户响应。; 这类工具（今天只有 ask_user_for_help）的耗时取决于人什么时候回答，调用侧不能包 |
| internal/config/concurrency.go | 15 | 6 | ConcurrencyEnabled 是的唯一判据。; 环境变量 YAGENT_CONCURRENCY=0 把两层并发一起退回串行： |
| internal/globalctx/env_view.go | 24 | 6 | EnvView 以方法视图暴露 GlobalCtx 中运行时可变的环境字段。; 保持动态读取语义：调用方每次调用 ProjectPath()/FullYoloMode() 都会 |
| internal/ptc/diag.go | 65 | 6 | Issue 是一条 PTC 诊断（与 runner 的 issues[] 逐字段对齐，§8）。; Diagnostics 是预算之内的一组诊断 + 被截掉的条数。 |
| scripts/protoc-gen-yagent/generator_ts.go | 88 | 6 | %s - TypeScript 类型定义\n", doc.Protocol.Name)); 版本: %s\n", doc.Protocol.Version)) |
| scripts/protoc-gen-yagent/utils.go | 87 | 6 | toPascalCase 将 snake_case 转换为 PascalCase; toCamelCaseUpper 将 snake_case 转换为 UpperCamelCase（首字母大写） |
| cmd_plasma_render_store.go | 52 | 5 | 本文件是 store 管理（list / promote）的**机器可读**渲染。; 人读那一半已经整体搬到 ：TUI 的 面板是同一批 |
| internal/agents/diagnostics.go | 30 | 5 | diagnostics.go — 子 Agent 侧写入 rollout 的计量诊断附注（与 Director 侧; planner_diag.go 的 tokenCountDiag 同义；两个包各一份是因为 director 不能反向 |
| internal/agents/director/types.go | 41 | 5 | CustomAgent 是一个已注册的生成式 Agent 的**运行期形状**。; 它由 plasma.LinkPlan.Agent（CustomAgentView）投影而来：生成与校验都在 plasma |
| internal/blueprint/scan_fingerprint.go | 64 | 5 | fingerprint 计算 §5.2(a) 的结构指纹：sha256(排序后的文件列表 + 语言直方图 + 出边 + ; edgesOut/edgesIn 用全量（未截断）数据 —— 显示截断只影响 Leaf 的字段，不影响哈希： |
| internal/llm/call_timeout.go | 25 | 5 | ApplyCallTimeout 只在 ctx 尚无 deadline 时套一层 configured 超时。; 调用方已经给了 deadline 就原样返回：工具（如 deepthinking）的预算可能远大于 |
| internal/memory/context.go | 27 | 5 | conversationMemoryCtxKey 私有 context key 类型（对齐 rollout_writer; WithConversationMemory 将 ConversationMemory 注入到 context 中。 |
| internal/plasma/suggest.go | 56 | 5 | suggestTool 给幻觉工具名一个最近候选。取向照 models 的三级（完整名→裸名→相似度），; 但这里只做相似度：完整名已经在 Resolve 里查过了，裸名对工具名没有意义（没有 provider 前缀）。 |
| internal/tools/specs_flow.go | 50 | 5 | 流程控制族。两者都必须 Hot 且串行：; - agent_exit 并发的话，同一批次里后续调用会落在已终止的循环上； |
| internal/tools/specs_skill.go | 25 | 5 | use_skill：技能正文的读通道。; Frequency=Hot：技能目录已经在 system prompt 里点名了它，让它自己再 Cold 一次 |
| internal/toolspec/probe.go | 128 | 5 | 本文件是 Profile.testDeps 用的探针实现：只为让 Available 的 nil 检查通过，; 一律返回零值。它们同时充当窄接口的编译期契约测试——接口方法一改，这里就编不过。 |
| internal/toolspec/text.go | 18 | 5 | FirstSentence 返回 text 的第一句话（含句号）。; 没有句号、或句号就在首位时返回原文 —— 后一种情况里是空串， |
| internal/browserctl/context.go | 52 | 4 | 一次浏览器委派独占一个工作区（.browser-control 目录），标识经 ctx 传给工具层。; 放在 browserctl 而不是 agents：工具层要读它，但不能反向依赖 internal/agents。 |
| internal/tools/micro_agent.go | 67 | 4 | 可选的流式处理器，如果设置则使用流式推理; 如果设置了 StreamHandler，则使用流式推理（引擎按 opts.StreamHandler != nil 分流 |
| internal/util/cappedbuffer.go | 32 | 4 | CappedBuffer 累积写入到 Max 为止，之后丢弃字节但仍然接受写入。; Write 永不返回错误：报错会让 io.Copy 提前收手，子进程下一次写管道就收 SIGPIPE—— |
| internal/util/snakecase.go | 32 | 4 | SnakeCase 把展示名归一化成 snake_case 标识符（Agent 名 → delegate_<name>）; 全仓单一实现：plasma 的 Elaborate 与 agents 的自定义 Agent 注册共用它， |
| internal/browserctl/binary.go | 58 | 3 | ResolveBinaryPath 依次尝试：[browser] binary_path → ~/.yagent/bin; release 构建已把 browser-control 内嵌进 dist/bin、启动时解出到 ~/.yagent/b |
| internal/browserctl/interfaces.go | 18 | 3 | Runner 是一次浏览器委派独占的工作区。由 *Session 实现。; 抽象出来是为了让工具层能在不启动浏览器的情况下测试参数映射与失败整形。 |
| internal/globalctx/global_context.go | 97 | 3 | MaxContextTokens 最大上下文token数; CodeSeekMCP MCP 客户端（用于代码分析，nil=未启用） |
| internal/tui/tui_dialogs.go | 23 | 3 | 求助与授权不再是对话框（docs/ask-panel-redesign.md）：它们是 footer 里的面板，; 入队、渲染与应答分别住在 ask_state.go / ask_panel.go / ask_keys.go。 |
| scripts/protoc-gen-yagent/main.go | 44 | 3 | 读取并解析 YAML; 确保输出目录存在 |
| internal/agents/read_note_tool.go | 122 | 2 | 让读的人知道结论的可信度：v1 存量与的便签，结论只是当年那句摘要。; handoff 块不分页：它是这条便签存在的主要理由，正文反而只是它的证据。 |
| internal/tui/styles.go | 186 | 2 | timelinePanelStyle 悬浮面板样式（类似 tokenDashboard）; timelineHintStyle 提示行样式 |
| internal/tui/tui_fzf.go | 140 | 2 | Read output in a goroutine（消费方靠 <-ch 收，close(ch) 就是它的 join）; 只允许选择单个文件 |
| scripts/protoc-gen-yagent/types.go | 51 | 1 | ProtocolDocument 是 YAML 协议定义文件的根结构 |
| cmd_plasma_behavioral_test.go | 144 | 0 | - |
| cmd_plasma_promote_test.go | 53 | 0 | - |
| cmd_plasma_propose_errors_test.go | 277 | 0 | - |
| cmd_plasma_propose_test.go | 319 | 0 | - |
| cmd_plasma_test.go | 225 | 0 | - |
| cmd_profile_test.go | 636 | 0 | - |
| embed.go | 10 | 0 | - |
| embed_test.go | 33 | 0 | - |
| internal/acp/acp_test.go | 553 | 0 | - |
| internal/acp/agent.go | 312 | 0 | - |
| internal/acp/permission_test.go | 255 | 0 | - |
| internal/acp/plan.go | 214 | 0 | - |
| internal/acp/plan_test.go | 403 | 0 | - |
| internal/acp/session.go | 439 | 0 | - |
| internal/acp/session_test.go | 416 | 0 | - |
| internal/acp/thought_markdown.go | 344 | 0 | - |
| internal/acp/thought_markdown_test.go | 364 | 0 | - |
| internal/agents/activity/activity_pause_test.go | 168 | 0 | - |
| internal/agents/activity/activity_test.go | 386 | 0 | - |
| internal/agents/blueprint_commit_test.go | 189 | 0 | - |
| internal/agents/blueprint_evidence_test.go | 142 | 0 | - |
| internal/agents/blueprint_schema_test.go | 188 | 0 | - |
| internal/agents/board_writer_test.go | 102 | 0 | - |
| internal/agents/browser_agent_test.go | 159 | 0 | - |
| internal/agents/compression_options_test.go | 62 | 0 | - |
| internal/agents/delegate_concurrency_test.go | 282 | 0 | - |
| internal/agents/delegate_idle_derive_test.go | 45 | 0 | - |
| internal/agents/delegate_lifecycle_test.go | 345 | 0 | - |
| internal/agents/delegate_queue_test.go | 237 | 0 | - |
| internal/agents/director.go | 1293 | 0 | - |
| internal/agents/director/board_index_test.go | 120 | 0 | - |
| internal/agents/director/main_test.go | 12 | 0 | - |
| internal/agents/director/meta_handler_test.go | 224 | 0 | - |
| internal/agents/director/metrics_test.go | 59 | 0 | - |
| internal/agents/director/planner_agent_exit_test.go | 163 | 0 | - |
| internal/agents/director/planner_compress_test.go | 419 | 0 | - |
| internal/agents/director/planner_delegation_budget_test.go | 115 | 0 | - |
| internal/agents/director/planner_finish_reason_test.go | 76 | 0 | - |
| internal/agents/director/planner_memory_test.go | 41 | 0 | - |
| internal/agents/director/planner_parallel_test.go | 239 | 0 | - |
| internal/agents/director/planner_prefix_trigger_test.go | 146 | 0 | - |
| internal/agents/director/planner_provider_error_test.go | 239 | 0 | - |
| internal/agents/director/planner_resumption_test.go | 128 | 0 | - |
| internal/agents/director/planner_steer_interrupt_test.go | 157 | 0 | - |
| internal/agents/director/planner_steer_test.go | 218 | 0 | - |
| internal/agents/director/planner_telemetry_test.go | 224 | 0 | - |
| internal/agents/director/planner_test.go | 713 | 0 | - |
| internal/agents/director/planner_tool_budget_test.go | 231 | 0 | - |
| internal/agents/director/planner_trace_test.go | 90 | 0 | - |
| internal/agents/director/project_context_test.go | 66 | 0 | - |
| internal/agents/director/recovery_test.go | 258 | 0 | - |
| internal/agents/director/toolargs_progress_test.go | 96 | 0 | - |
| internal/agents/director_characterization_test.go | 452 | 0 | - |
| internal/agents/director_delegate_parallel_test.go | 214 | 0 | - |
| internal/agents/director_fullchain_test.go | 568 | 0 | - |
| internal/agents/director_prompt_order_test.go | 96 | 0 | - |
| internal/agents/director_telemetry_chain_test.go | 123 | 0 | - |
| internal/agents/director_telemetry_tree_test.go | 345 | 0 | - |
| internal/agents/director_test.go | 520 | 0 | - |
| internal/agents/e2e_authorization_test.go | 500 | 0 | - |
| internal/agents/e2e_blueprint_test.go | 351 | 0 | - |
| internal/agents/e2e_engine_test.go | 65 | 0 | - |
| internal/agents/e2e_handoff_test.go | 316 | 0 | - |
| internal/agents/e2e_lifecycle_test.go | 211 | 0 | - |
| internal/agents/e2e_mcp_test.go | 297 | 0 | - |
| internal/agents/e2e_pause_test.go | 204 | 0 | - |
| internal/agents/e2e_plasma_test.go | 507 | 0 | - |
| internal/agents/e2e_replay_test.go | 266 | 0 | - |
| internal/agents/e2e_resume_test.go | 190 | 0 | - |
| internal/agents/e2e_step_retries_test.go | 115 | 0 | - |
| internal/agents/event_delegation_test.go | 81 | 0 | - |
| internal/agents/executor.go | 1139 | 0 | - |
| internal/agents/executor_agent_exit_test.go | 179 | 0 | - |
| internal/agents/executor_compression_test.go | 313 | 0 | - |
| internal/agents/executor_finish_reason_test.go | 110 | 0 | - |
| internal/agents/executor_noaction_test.go | 106 | 0 | - |
| internal/agents/executor_parallel_test.go | 664 | 0 | - |
| internal/agents/executor_prefix_trigger_test.go | 185 | 0 | - |
| internal/agents/executor_steer_interrupt_test.go | 192 | 0 | - |
| internal/agents/executor_steer_test.go | 194 | 0 | - |
| internal/agents/executor_stopkind_test.go | 408 | 0 | - |
| internal/agents/executor_telemetry_test.go | 224 | 0 | - |
| internal/agents/executor_test.go | 681 | 0 | - |
| internal/agents/executor_tool_heartbeat_test.go | 161 | 0 | - |
| internal/agents/exit_payload_test.go | 304 | 0 | - |
| internal/agents/exitpolicy/exitpolicy.go | 55 | 0 | - |
| internal/agents/exitpolicy/exitpolicy_test.go | 112 | 0 | - |
| internal/agents/git_checkpoint_test.go | 355 | 0 | - |
| internal/agents/injection_test.go | 140 | 0 | - |
| internal/agents/list_notes_tool_test.go | 201 | 0 | - |
| internal/agents/main_test.go | 27 | 0 | - |
| internal/agents/maxllmcall_test.go | 146 | 0 | - |
| internal/agents/metrics_test.go | 100 | 0 | - |
| internal/agents/module_docs_test.go | 216 | 0 | - |
| internal/agents/parallel_admission_test.go | 60 | 0 | - |
| internal/agents/planner_panic_test.go | 59 | 0 | - |
| internal/agents/planner_terminate_test.go | 252 | 0 | - |
| internal/agents/plasma_fixture_test.go | 456 | 0 | - |
| internal/agents/plasma_load.go | 285 | 0 | - |
| internal/agents/plasma_meta_test.go | 324 | 0 | - |
| internal/agents/prompt_export_test.go | 65 | 0 | - |
| internal/agents/ptc_e2e_test.go | 547 | 0 | - |
| internal/agents/ptc_prompt_test.go | 183 | 0 | - |
| internal/agents/read_artifact_token_test.go | 378 | 0 | - |
| internal/agents/read_artifact_tool.go | 478 | 0 | - |
| internal/agents/read_artifact_tool_test.go | 309 | 0 | - |
| internal/agents/registry_gate_test.go | 399 | 0 | - |
| internal/agents/result.go | 256 | 0 | - |
| internal/agents/result_handoff_test.go | 190 | 0 | - |
| internal/agents/result_test.go | 275 | 0 | - |
| internal/agents/result_wiring_test.go | 57 | 0 | - |
| internal/agents/resume.go | 244 | 0 | - |
| internal/agents/resume_degrade_test.go | 427 | 0 | - |
| internal/agents/resume_delegation.go | 540 | 0 | - |
| internal/agents/resume_test.go | 289 | 0 | - |
| internal/agents/search_artifact_tool.go | 376 | 0 | - |
| internal/agents/search_artifact_tool_test.go | 435 | 0 | - |
| internal/agents/spawn_test.go | 212 | 0 | - |
| internal/agents/telemetry_test.go | 77 | 0 | - |
| internal/agents/termination_gate_test.go | 42 | 0 | - |
| internal/agents/tool_budget_test.go | 457 | 0 | - |
| internal/agents/tool_exec_contract_test.go | 1128 | 0 | - |
| internal/agents/tool_logger_test.go | 71 | 0 | - |
| internal/agents/tool_pairing_test.go | 131 | 0 | - |
| internal/agents/toolargs_progress_test.go | 121 | 0 | - |
| internal/agents/toolbatch/plan_test.go | 91 | 0 | - |
| internal/agents/toolbatch/run.go | 180 | 0 | - |
| internal/agents/toolbatch/run_test.go | 449 | 0 | - |
| internal/agents/toolresult/budget.go | 186 | 0 | - |
| internal/agents/trampoline_python_test.go | 219 | 0 | - |
| internal/agents/trampoline_test.go | 533 | 0 | - |
| internal/app/ai_chunk_handler_test.go | 100 | 0 | - |
| internal/app/assembly_test.go | 217 | 0 | - |
| internal/app/blueprint_root_test.go | 109 | 0 | - |
| internal/app/blueprint_runtime_test.go | 132 | 0 | - |
| internal/app/mcp_test.go | 63 | 0 | - |
| internal/app/plasma_test.go | 27 | 0 | - |
| internal/artifact/format_test.go | 446 | 0 | - |
| internal/artifact/gc.go | 245 | 0 | - |
| internal/artifact/gc_test.go | 461 | 0 | - |
| internal/artifact/kind_test.go | 94 | 0 | - |
| internal/artifact/list_test.go | 198 | 0 | - |
| internal/artifact/store.go | 443 | 0 | - |
| internal/artifact/store_test.go | 295 | 0 | - |
| internal/artifact/summary_test.go | 170 | 0 | - |
| internal/blackboard/board_test.go | 369 | 0 | - |
| internal/blackboard/context.go | 17 | 0 | - |
| internal/blackboard/gc_test.go | 207 | 0 | - |
| internal/blackboard/handoff_test.go | 236 | 0 | - |
| internal/blackboard/index_test.go | 197 | 0 | - |
| internal/blackboard/note_stem_test.go | 87 | 0 | - |
| internal/blackboard/note_v2_test.go | 198 | 0 | - |
| internal/blackboard/resolve_test.go | 384 | 0 | - |
| internal/blueprint/atom_test.go | 89 | 0 | - |
| internal/blueprint/derive.go | 243 | 0 | - |
| internal/blueprint/derive_test.go | 289 | 0 | - |
| internal/blueprint/doc_test.go | 191 | 0 | - |
| internal/blueprint/fold.go | 293 | 0 | - |
| internal/blueprint/fold_prose_test.go | 93 | 0 | - |
| internal/blueprint/fold_test.go | 625 | 0 | - |
| internal/blueprint/freshness_test.go | 138 | 0 | - |
| internal/blueprint/gc_test.go | 219 | 0 | - |
| internal/blueprint/guard_test.go | 125 | 0 | - |
| internal/blueprint/index_test.go | 187 | 0 | - |
| internal/blueprint/merge.go | 463 | 0 | - |
| internal/blueprint/prose_test.go | 173 | 0 | - |
| internal/blueprint/scan_golden_test.go | 312 | 0 | - |
| internal/blueprint/scan_test.go | 299 | 0 | - |
| internal/blueprint/scan_types.go | 191 | 0 | - |
| internal/blueprint/section_test.go | 80 | 0 | - |
| internal/blueprint/store_test.go | 80 | 0 | - |
| internal/browserctl/helpers_test.go | 93 | 0 | - |
| internal/browserctl/manager.go | 672 | 0 | - |
| internal/browserctl/manager_test.go | 563 | 0 | - |
| internal/browserctl/policy_test.go | 122 | 0 | - |
| internal/browserctl/render_test.go | 108 | 0 | - |
| internal/browserctl/session_test.go | 229 | 0 | - |
| internal/compression/compressor_test.go | 374 | 0 | - |
| internal/compression/context_compressor_test.go | 535 | 0 | - |
| internal/compression/emergency_compressor_test.go | 421 | 0 | - |
| internal/compression/emergency_telemetry_test.go | 78 | 0 | - |
| internal/compression/options_test.go | 19 | 0 | - |
| internal/compression/prefix_test.go | 203 | 0 | - |
| internal/compression/threshold_test.go | 112 | 0 | - |
| internal/compression/truncate.go | 184 | 0 | - |
| internal/config/active_profile_test.go | 295 | 0 | - |
| internal/config/artifact_test.go | 79 | 0 | - |
| internal/config/blackboard_test.go | 175 | 0 | - |
| internal/config/blueprint_defaults_test.go | 33 | 0 | - |
| internal/config/blueprint_test.go | 161 | 0 | - |
| internal/config/browser_config_test.go | 156 | 0 | - |
| internal/config/concurrency_test.go | 56 | 0 | - |
| internal/config/config.go | 1271 | 0 | - |
| internal/config/defaults_test.go | 30 | 0 | - |
| internal/config/delegate_queue_timeout_test.go | 29 | 0 | - |
| internal/config/delegate_total_timeout_test.go | 74 | 0 | - |
| internal/config/exit_payload_test.go | 30 | 0 | - |
| internal/config/fallback_test.go | 90 | 0 | - |
| internal/config/inflight_test.go | 40 | 0 | - |
| internal/config/max_delegations_per_turn_test.go | 36 | 0 | - |
| internal/config/mcp_skills_test.go | 249 | 0 | - |
| internal/config/persist_test.go | 386 | 0 | - |
| internal/config/plasma_test.go | 329 | 0 | - |
| internal/config/profile_create_test.go | 273 | 0 | - |
| internal/config/profile_test.go | 211 | 0 | - |
| internal/config/provider_test.go | 404 | 0 | - |
| internal/config/ptc_test.go | 143 | 0 | - |
| internal/config/raw.go | 667 | 0 | - |
| internal/config/removed_keys_test.go | 178 | 0 | - |
| internal/config/resume_test.go | 119 | 0 | - |
| internal/config/sandbox_test.go | 184 | 0 | - |
| internal/config/setup.go | 459 | 0 | - |
| internal/config/setup_test.go | 420 | 0 | - |
| internal/config/stream_timeout_test.go | 142 | 0 | - |
| internal/config/telemetry_config_test.go | 182 | 0 | - |
| internal/config/template_test.go | 158 | 0 | - |
| internal/config/tool_result_budget_test.go | 76 | 0 | - |
| internal/config/tool_timeout_test.go | 110 | 0 | - |
| internal/config/validate_test.go | 401 | 0 | - |
| internal/datamanager/data_manager.go | 580 | 0 | - |
| internal/datamanager/data_manager_test.go | 590 | 0 | - |
| internal/datamanager/flush_lock_test.go | 118 | 0 | - |
| internal/datamanager/index.go | 610 | 0 | - |
| internal/datamanager/index_atomic_test.go | 93 | 0 | - |
| internal/diff/diff.go | 17 | 0 | - |
| internal/embedbin/embedbin_test.go | 28 | 0 | - |
| internal/gitinfo/gitinfo_test.go | 167 | 0 | - |
| internal/http/server.go | 559 | 0 | - |
| internal/http/task_manager_concurrency_test.go | 147 | 0 | - |
| internal/http/task_pause_test.go | 211 | 0 | - |
| internal/http/task_shutdown_test.go | 38 | 0 | - |
| internal/http/task_steer_test.go | 134 | 0 | - |
| internal/llm/agent_name_test.go | 45 | 0 | - |
| internal/llm/call_timeout_test.go | 164 | 0 | - |
| internal/llm/client_switch_test.go | 107 | 0 | - |
| internal/llm/engine_anthropic_test.go | 785 | 0 | - |
| internal/llm/engine_openai_test.go | 697 | 0 | - |
| internal/llm/engine_response_test.go | 116 | 0 | - |
| internal/llm/fallback_gate_test.go | 64 | 0 | - |
| internal/llm/fallback_test.go | 312 | 0 | - |
| internal/llm/inflight_test.go | 308 | 0 | - |
| internal/llm/main_test.go | 12 | 0 | - |
| internal/llm/messages.go | 267 | 0 | - |
| internal/llm/messages_test.go | 449 | 0 | - |
| internal/llm/netretry_test.go | 112 | 0 | - |
| internal/llm/provider_error_test.go | 75 | 0 | - |
| internal/llm/router_test.go | 164 | 0 | - |
| internal/llm/scripted/scripted_test.go | 115 | 0 | - |
| internal/llm/slow_call_test.go | 74 | 0 | - |
| internal/llm/stream_watchdog_test.go | 444 | 0 | - |
| internal/llm/tool_arguments_test.go | 262 | 0 | - |
| internal/llm/toolargs_progress_test.go | 297 | 0 | - |
| internal/llm/tracing.go | 265 | 0 | - |
| internal/llm/tracing_content_test.go | 295 | 0 | 前缀", k, v) |
| internal/llm/tracing_reasoning_test.go | 79 | 0 | - |
| internal/llm/tracing_test.go | 407 | 0 | - |
| internal/logging/logger_trace_test.go | 44 | 0 | - |
| internal/mcp/client_handshake_test.go | 200 | 0 | - |
| internal/mcp/client_process_test.go | 677 | 0 | - |
| internal/mcp/client_test.go | 128 | 0 | - |
| internal/mcp/manager.go | 882 | 0 | - |
| internal/mcp/manager_test.go | 459 | 0 | - |
| internal/memory/context_test.go | 56 | 0 | - |
| internal/memory/memory.go | 434 | 0 | - |
| internal/memory/memory_test.go | 155 | 0 | - |
| internal/memory/rollout_checkpoint.go | 222 | 0 | - |
| internal/memory/rollout_compaction_test.go | 154 | 0 | - |
| internal/memory/rollout_reader.go | 922 | 0 | - |
| internal/memory/rollout_reader_test.go | 1067 | 0 | - |
| internal/memory/rollout_replay.go | 430 | 0 | - |
| internal/memory/rollout_replay_test.go | 459 | 0 | 一整段很长的输出，不能被截断：x", 30000)}, |
| internal/memory/rollout_session_meta_trace_test.go | 93 | 0 | - |
| internal/memory/rollout_sessions.go | 355 | 0 | - |
| internal/memory/rollout_sessions_test.go | 234 | 0 | - |
| internal/memory/rollout_stop_test.go | 290 | 0 | - |
| internal/memory/rollout_test.go | 1380 | 0 | - |
| internal/memory/rollout_to_thinklink_test.go | 273 | 0 | - |
| internal/memory/rollout_writer_depth_test.go | 100 | 0 | - |
| internal/memory/rollout_writer_git_test.go | 223 | 0 | - |
| internal/memory/rollout_writer_queue_test.go | 421 | 0 | - |
| internal/messaging/consumers/summary_test.go | 25 | 0 | - |
| internal/messaging/consumers/websock.go | 24 | 0 | - |
| internal/messaging/dispatcher_lifecycle_test.go | 535 | 0 | - |
| internal/messaging/dispatcher_telemetry_test.go | 70 | 0 | - |
| internal/messaging/dispatcher_test.go | 204 | 0 | - |
| internal/messaging/envelope_test.go | 137 | 0 | - |
| internal/messaging/message_dispatcher.go | 410 | 0 | - |
| internal/messaging/message_event.go | 200 | 0 | - |
| internal/messaging/publisher_trace_test.go | 102 | 0 | - |
| internal/models/autoupdate_test.go | 277 | 0 | - |
| internal/models/catalog.go | 328 | 0 | - |
| internal/models/catalog_test.go | 266 | 0 | - |
| internal/models/score_test.go | 112 | 0 | - |
| internal/pause/gate_test.go | 286 | 0 | - |
| internal/plasma/compile_test.go | 275 | 0 | - |
| internal/plasma/consistency_test.go | 184 | 0 | - |
| internal/plasma/contract_py_test.go | 199 | 0 | - |
| internal/plasma/diag.go | 208 | 0 | - |
| internal/plasma/elaborate_test.go | 232 | 0 | - |
| internal/plasma/fixture.go | 302 | 0 | - |
| internal/plasma/fixture_test.go | 338 | 0 | - |
| internal/plasma/golden_test.go | 297 | 0 | - |
| internal/plasma/link.go | 246 | 0 | - |
| internal/plasma/link_test.go | 111 | 0 | - |
| internal/plasma/main_test.go | 19 | 0 | - |
| internal/plasma/manifest_test.go | 160 | 0 | - |
| internal/plasma/palette_test.go | 169 | 0 | - |
| internal/plasma/proposal_test.go | 257 | 0 | - |
| internal/plasma/render_test.go | 136 | 0 | - |
| internal/plasma/report_test.go | 86 | 0 | - |
| internal/plasma/store_test.go | 326 | 0 | - |
| internal/plasma/telemetry_test.go | 63 | 0 | - |
| internal/plasma/workdir.go | 334 | 0 | - |
| internal/plasma/workdir_test.go | 360 | 0 | - |
| internal/projectid/projectid_test.go | 48 | 0 | - |
| internal/protocol/agent_events.go | 427 | 0 | - |
| internal/ptc/cache_test.go | 86 | 0 | - |
| internal/ptc/check_test.go | 152 | 0 | - |
| internal/ptc/diag_test.go | 59 | 0 | - |
| internal/ptc/edit_test.go | 148 | 0 | - |
| internal/ptc/helpers_test.go | 137 | 0 | - |
| internal/ptc/manifest_test.go | 68 | 0 | - |
| internal/ptc/paths.go | 458 | 0 | - |
| internal/ptc/paths_test.go | 267 | 0 | - |
| internal/ptc/run_test.go | 234 | 0 | - |
| internal/ptc/sandbox_darwin_test.go | 100 | 0 | - |
| internal/ptc/stub_test.go | 59 | 0 | - |
| internal/recovery/circuit_breaker_telemetry_test.go | 87 | 0 | - |
| internal/recovery/circuit_breaker_test.go | 278 | 0 | - |
| internal/sandbox/policy.go | 366 | 0 | - |
| internal/sandbox/policy_test.go | 214 | 0 | - |
| internal/sandbox/seatbelt.go | 399 | 0 | - |
| internal/sandbox/seatbelt_test.go | 439 | 0 | - |
| internal/sandbox/wrap_test.go | 175 | 0 | - |
| internal/shutdown/shutdown_test.go | 135 | 0 | - |
| internal/skills/skills_test.go | 385 | 0 | - |
| internal/steering/steering_test.go | 190 | 0 | - |
| internal/supervise/supervise_test.go | 344 | 0 | - |
| internal/telemetry/config.go | 552 | 0 | - |
| internal/telemetry/content_mode_test.go | 128 | 0 | - |
| internal/telemetry/genai/content.go | 219 | 0 | - |
| internal/telemetry/genai/content_test.go | 387 | 0 | 前缀", attr, uri) |
| internal/telemetry/genai/genai.go | 327 | 0 | - |
| internal/telemetry/genai/genai_test.go | 478 | 0 | - |
| internal/telemetry/genai/pin.go | 152 | 0 | - |
| internal/telemetry/helpers_test.go | 28 | 0 | - |
| internal/telemetry/meter_test.go | 83 | 0 | - |
| internal/telemetry/metric_otlp_test.go | 356 | 0 | - |
| internal/telemetry/otlp_config_test.go | 368 | 0 | - |
| internal/telemetry/otlp_export_test.go | 328 | 0 | - |
| internal/telemetry/otlp_lifecycle_test.go | 150 | 0 | - |
| internal/telemetry/otlp_test.go | 295 | 0 | - |
| internal/telemetry/ptc_metrics_test.go | 155 | 0 | - |
| internal/telemetry/session_test.go | 290 | 0 | - |
| internal/telemetry/store.go | 552 | 0 | - |
| internal/telemetry/store_test.go | 255 | 0 | - |
| internal/telemetry/tracer_test.go | 225 | 0 | - |
| internal/thinklink/thinklink_test.go | 389 | 0 | - |
| internal/thinklink/thoughtplan_test.go | 208 | 0 | - |
| internal/tokenutil/tokenutil_test.go | 55 | 0 | - |
| internal/tools/adapter_call_test.go | 180 | 0 | - |
| internal/tools/browser_guard_test.go | 49 | 0 | - |
| internal/tools/browser_operations_e2e_test.go | 149 | 0 | - |
| internal/tools/browser_operations_test.go | 327 | 0 | - |
| internal/tools/cognitive.go | 35 | 0 | - |
| internal/tools/deepthinking_test.go | 204 | 0 | - |
| internal/tools/design_test.go | 202 | 0 | - |
| internal/tools/file_edit_crlf_test.go | 191 | 0 | - |
| internal/tools/file_operations_read_bench_test.go | 73 | 0 | - |
| internal/tools/file_operations_read_test.go | 543 | 0 | - |
| internal/tools/file_operations_test.go | 164 | 0 | - |
| internal/tools/flow_control_test.go | 175 | 0 | - |
| internal/tools/mcp_specs_test.go | 425 | 0 | - |
| internal/tools/micro_agent_test.go | 195 | 0 | - |
| internal/tools/ptc_help_guide_test.go | 123 | 0 | - |
| internal/tools/ptc_operations.go | 482 | 0 | - |
| internal/tools/ptc_surface_test.go | 173 | 0 | - |
| internal/tools/ptc_telemetry_surface_test.go | 353 | 0 | - |
| internal/tools/repo_operations_test.go | 203 | 0 | - |
| internal/tools/search_operations_test.go | 227 | 0 | - |
| internal/tools/skill_operations_test.go | 130 | 0 | - |
| internal/tools/surface.go | 908 | 0 | - |
| internal/tools/surface_test.go | 371 | 0 | - |
| internal/tools/system_operations_hang_test.go | 298 | 0 | - |
| internal/tools/system_operations_sandbox_darwin_test.go | 203 | 0 | - |
| internal/tools/system_operations_test.go | 107 | 0 | - |
| internal/tools/user_confirm_test.go | 314 | 0 | - |
| internal/tools/workspace_guard_concurrent_test.go | 214 | 0 | - |
| internal/tools/workspace_guard_test.go | 177 | 0 | - |
| internal/toolspec/deps.go | 241 | 0 | - |
| internal/toolspec/effect_test.go | 126 | 0 | - |
| internal/toolspec/profile_test.go | 447 | 0 | - |
| internal/toolspec/queries_test.go | 132 | 0 | - |
| internal/toolspec/registry_test.go | 774 | 0 | - |
| internal/toolspec/schemas_test.go | 85 | 0 | - |
| internal/toolspec/text_test.go | 21 | 0 | - |
| internal/tui/anim_test.go | 96 | 0 | - |
| internal/tui/ask_panel_test.go | 475 | 0 | - |
| internal/tui/common/common.go | 38 | 0 | - |
| internal/tui/common/grad.go | 115 | 0 | - |
| internal/tui/common/list_metrics_test.go | 41 | 0 | - |
| internal/tui/common/scrollbar.go | 51 | 0 | - |
| internal/tui/common/styles.go | 596 | 0 | - |
| internal/tui/components/agent_select_dialog.go | 430 | 0 | - |
| internal/tui/components/agent_select_dialog_test.go | 346 | 0 | - |
| internal/tui/components/completion_dialog.go | 160 | 0 | - |
| internal/tui/components/component.go | 45 | 0 | - |
| internal/tui/components/compression_dialog_test.go | 203 | 0 | - |
| internal/tui/components/dialog_resize_test.go | 67 | 0 | - |
| internal/tui/components/dialog_test.go | 119 | 0 | - |
| internal/tui/components/help_dialog_test.go | 134 | 0 | - |
| internal/tui/components/info_dialogs_test.go | 135 | 0 | - |
| internal/tui/components/info_text_panel_test.go | 103 | 0 | - |
| internal/tui/components/model_select_dialog_test.go | 209 | 0 | - |
| internal/tui/components/mouse.go | 155 | 0 | - |
| internal/tui/components/profile_select_dialog_test.go | 335 | 0 | - |
| internal/tui/components/quit_dialog.go | 238 | 0 | - |
| internal/tui/components/resume_dialog_agent_test.go | 128 | 0 | - |
| internal/tui/components/resume_dialog_test.go | 141 | 0 | - |
| internal/tui/components/routing_dialog_test.go | 131 | 0 | - |
| internal/tui/components/select_dialog_contract_test.go | 405 | 0 | - |
| internal/tui/components/shared_types.go | 17 | 0 | - |
| internal/tui/components/telemetry_content_dialog_test.go | 138 | 0 | - |
| internal/tui/components/timeout_dialog_test.go | 176 | 0 | - |
| internal/tui/compress_dashboard_test.go | 229 | 0 | - |
| internal/tui/compress_panel.go | 515 | 0 | - |
| internal/tui/compress_panel_test.go | 680 | 0 | - |
| internal/tui/compress_resume_test.go | 80 | 0 | - |
| internal/tui/dim_screen_test.go | 152 | 0 | - |
| internal/tui/dim_test.go | 158 | 0 | - |
| internal/tui/latency_panel.go | 716 | 0 | - |
| internal/tui/latency_panel_data_test.go | 257 | 0 | - |
| internal/tui/latency_panel_render_test.go | 352 | 0 | - |
| internal/tui/latency_panel_surfaces_test.go | 169 | 0 | - |
| internal/tui/latency_total_test.go | 142 | 0 | - |
| internal/tui/mcp_status_test.go | 38 | 0 | - |
| internal/tui/setup.go | 545 | 0 | - |
| internal/tui/setup_render.go | 464 | 0 | - |
| internal/tui/setup_screens.go | 899 | 0 | - |
| internal/tui/setup_test.go | 1120 | 0 | - |
| internal/tui/slash_skill_test.go | 226 | 0 | - |
| internal/tui/submit_clear_test.go | 122 | 0 | - |
| internal/tui/timeline_narrow_test.go | 188 | 0 | - |
| internal/tui/token_panel.go | 892 | 0 | - |
| internal/tui/token_panel_test.go | 474 | 0 | - |
| internal/tui/tui_body.go | 387 | 0 | - |
| internal/tui/tui_body_test.go | 290 | 0 | - |
| internal/tui/tui_chrome_test.go | 847 | 0 | - |
| internal/tui/tui_commands_i18n_test.go | 189 | 0 | - |
| internal/tui/tui_completion.go | 343 | 0 | - |
| internal/tui/tui_completion_i18n_test.go | 137 | 0 | - |
| internal/tui/tui_completion_panel_test.go | 442 | 0 | - |
| internal/tui/tui_completion_test.go | 126 | 0 | - |
| internal/tui/tui_compression_settings_test.go | 195 | 0 | - |
| internal/tui/tui_dashboard_border_test.go | 161 | 0 | - |
| internal/tui/tui_dashboard_overlap_repro_test.go | 473 | 0 | - |
| internal/tui/tui_dashboard_section_test.go | 209 | 0 | - |
| internal/tui/tui_delegate_queue_progress_test.go | 143 | 0 | - |
| internal/tui/tui_delegate_running_progress_test.go | 162 | 0 | - |
| internal/tui/tui_design_stream_markdown_test.go | 339 | 0 | - |
| internal/tui/tui_dialog_resize_test.go | 123 | 0 | - |
| internal/tui/tui_keymap_remap_test.go | 113 | 0 | - |
| internal/tui/tui_last_message_markdown_test.go | 322 | 0 | - |
| internal/tui/tui_livestream_test.go | 172 | 0 | - |
| internal/tui/tui_model.go | 895 | 0 | - |
| internal/tui/tui_model_switch_test.go | 158 | 0 | - |
| internal/tui/tui_parallel_stream_test.go | 93 | 0 | - |
| internal/tui/tui_paste_test.go | 45 | 0 | - |
| internal/tui/tui_pause_test.go | 183 | 0 | - |
| internal/tui/tui_plasma_test.go | 221 | 0 | - |
| internal/tui/tui_profile_test.go | 735 | 0 | - |
| internal/tui/tui_proposals_test.go | 241 | 0 | - |
| internal/tui/tui_render.go | 1418 | 0 | - |
| internal/tui/tui_render_test.go | 189 | 0 | - |
| internal/tui/tui_resume.go | 1033 | 0 | - |
| internal/tui/tui_resume_agent_test.go | 78 | 0 | - |
| internal/tui/tui_resume_list_test.go | 573 | 0 | - |
| internal/tui/tui_resume_restore_test.go | 814 | 0 | - |
| internal/tui/tui_resume_stop_render_test.go | 96 | 0 | - |
| internal/tui/tui_resume_stop_test.go | 181 | 0 | - |
| internal/tui/tui_session_board_test.go | 71 | 0 | - |
| internal/tui/tui_startup_cards.go | 656 | 0 | - |
| internal/tui/tui_startup_screen_test.go | 693 | 0 | - |
| internal/tui/tui_steer_test.go | 164 | 0 | - |
| internal/tui/tui_stream_discard_test.go | 101 | 0 | - |
| internal/tui/tui_stream_repaint_test.go | 235 | 0 | - |
| internal/tui/tui_task_cancel_test.go | 103 | 0 | - |
| internal/tui/tui_tasks_test.go | 61 | 0 | - |
| internal/tui/tui_telemetry_settings_test.go | 149 | 0 | - |
| internal/tui/tui_think_collapse_test.go | 174 | 0 | - |
| internal/tui/tui_thinking_merge_test.go | 188 | 0 | - |
| internal/tui/tui_thinklink_fork_test.go | 858 | 0 | - |
| internal/tui/tui_thinklink_fullscreen.go | 839 | 0 | - |
| internal/tui/tui_thinklink_fullscreen_test.go | 193 | 0 | - |
| internal/tui/tui_thinklink_render_test.go | 207 | 0 | - |
| internal/tui/tui_timeline_coords_test.go | 159 | 0 | - |
| internal/tui/tui_timeline_fullscreen.go | 1054 | 0 | - |
| internal/tui/tui_timeline_layout_test.go | 201 | 0 | - |
| internal/tui/tui_timeline_tree_render_test.go | 221 | 0 | - |
| internal/tui/tui_timeline_tree_test.go | 253 | 0 | - |
| internal/tui/tui_timeline_waterfall_color_test.go | 171 | 0 | - |
| internal/tui/tui_timeline_waterfall_test.go | 264 | 0 | - |
| internal/tui/tui_token_test.go | 942 | 0 | - |
| internal/tui/tui_toolargs_progress_test.go | 178 | 0 | - |
| internal/tui/tui_update_commands.go | 702 | 0 | - |
| internal/tui/tui_update_keys.go | 1035 | 0 | - |
| internal/tui/tui_update_tasks.go | 1394 | 0 | - |
| internal/tui/tui_view_layout_test.go | 102 | 0 | - |
| internal/tui/types.go | 186 | 0 | - |
| internal/tui/types_test.go | 94 | 0 | - |
| internal/util/atomic_agreement_test.go | 144 | 0 | - |
| internal/util/atomic_test.go | 192 | 0 | - |
| internal/util/cappedbuffer_test.go | 53 | 0 | - |
| internal/util/crash.go | 94 | 0 | - |
| internal/util/ctx_test.go | 65 | 0 | - |
| internal/util/error_utils.go | 101 | 0 | - |
| internal/util/snakecase_test.go | 33 | 0 | - |
| profile_resolve_test.go | 423 | 0 | - |
| protocol/go/agent-events.go | 346 | 0 | - |
| scripts/protoc-gen-yagent/generator_render.go | 69 | 0 | - |

## 无中文注释的 .go 文件

- `cmd_plasma_behavioral_test.go`
- `cmd_plasma_promote_test.go`
- `cmd_plasma_propose_errors_test.go`
- `cmd_plasma_propose_test.go`
- `cmd_plasma_test.go`
- `cmd_profile_test.go`
- `embed.go`
- `embed_test.go`
- `internal/acp/acp_test.go`
- `internal/acp/agent.go`
- `internal/acp/permission_test.go`
- `internal/acp/plan.go`
- `internal/acp/plan_test.go`
- `internal/acp/session.go`
- `internal/acp/session_test.go`
- `internal/acp/thought_markdown.go`
- `internal/acp/thought_markdown_test.go`
- `internal/agents/activity/activity_pause_test.go`
- `internal/agents/activity/activity_test.go`
- `internal/agents/blueprint_commit_test.go`
- `internal/agents/blueprint_evidence_test.go`
- `internal/agents/blueprint_schema_test.go`
- `internal/agents/board_writer_test.go`
- `internal/agents/browser_agent_test.go`
- `internal/agents/compression_options_test.go`
- `internal/agents/delegate_concurrency_test.go`
- `internal/agents/delegate_idle_derive_test.go`
- `internal/agents/delegate_lifecycle_test.go`
- `internal/agents/delegate_queue_test.go`
- `internal/agents/director.go`
- `internal/agents/director/board_index_test.go`
- `internal/agents/director/main_test.go`
- `internal/agents/director/meta_handler_test.go`
- `internal/agents/director/metrics_test.go`
- `internal/agents/director/planner_agent_exit_test.go`
- `internal/agents/director/planner_compress_test.go`
- `internal/agents/director/planner_delegation_budget_test.go`
- `internal/agents/director/planner_finish_reason_test.go`
- `internal/agents/director/planner_memory_test.go`
- `internal/agents/director/planner_parallel_test.go`
- `internal/agents/director/planner_prefix_trigger_test.go`
- `internal/agents/director/planner_provider_error_test.go`
- `internal/agents/director/planner_resumption_test.go`
- `internal/agents/director/planner_steer_interrupt_test.go`
- `internal/agents/director/planner_steer_test.go`
- `internal/agents/director/planner_telemetry_test.go`
- `internal/agents/director/planner_test.go`
- `internal/agents/director/planner_tool_budget_test.go`
- `internal/agents/director/planner_trace_test.go`
- `internal/agents/director/project_context_test.go`
- `internal/agents/director/recovery_test.go`
- `internal/agents/director/toolargs_progress_test.go`
- `internal/agents/director_characterization_test.go`
- `internal/agents/director_delegate_parallel_test.go`
- `internal/agents/director_fullchain_test.go`
- `internal/agents/director_prompt_order_test.go`
- `internal/agents/director_telemetry_chain_test.go`
- `internal/agents/director_telemetry_tree_test.go`
- `internal/agents/director_test.go`
- `internal/agents/e2e_authorization_test.go`
- `internal/agents/e2e_blueprint_test.go`
- `internal/agents/e2e_engine_test.go`
- `internal/agents/e2e_handoff_test.go`
- `internal/agents/e2e_lifecycle_test.go`
- `internal/agents/e2e_mcp_test.go`
- `internal/agents/e2e_pause_test.go`
- `internal/agents/e2e_plasma_test.go`
- `internal/agents/e2e_replay_test.go`
- `internal/agents/e2e_resume_test.go`
- `internal/agents/e2e_step_retries_test.go`
- `internal/agents/event_delegation_test.go`
- `internal/agents/executor.go`
- `internal/agents/executor_agent_exit_test.go`
- `internal/agents/executor_compression_test.go`
- `internal/agents/executor_finish_reason_test.go`
- `internal/agents/executor_noaction_test.go`
- `internal/agents/executor_parallel_test.go`
- `internal/agents/executor_prefix_trigger_test.go`
- `internal/agents/executor_steer_interrupt_test.go`
- `internal/agents/executor_steer_test.go`
- `internal/agents/executor_stopkind_test.go`
- `internal/agents/executor_telemetry_test.go`
- `internal/agents/executor_test.go`
- `internal/agents/executor_tool_heartbeat_test.go`
- `internal/agents/exit_payload_test.go`
- `internal/agents/exitpolicy/exitpolicy.go`
- `internal/agents/exitpolicy/exitpolicy_test.go`
- `internal/agents/git_checkpoint_test.go`
- `internal/agents/injection_test.go`
- `internal/agents/list_notes_tool_test.go`
- `internal/agents/main_test.go`
- `internal/agents/maxllmcall_test.go`
- `internal/agents/metrics_test.go`
- `internal/agents/module_docs_test.go`
- `internal/agents/parallel_admission_test.go`
- `internal/agents/planner_panic_test.go`
- `internal/agents/planner_terminate_test.go`
- `internal/agents/plasma_fixture_test.go`
- `internal/agents/plasma_load.go`
- `internal/agents/plasma_meta_test.go`
- `internal/agents/prompt_export_test.go`
- `internal/agents/ptc_e2e_test.go`
- `internal/agents/ptc_prompt_test.go`
- `internal/agents/read_artifact_token_test.go`
- `internal/agents/read_artifact_tool.go`
- `internal/agents/read_artifact_tool_test.go`
- `internal/agents/registry_gate_test.go`
- `internal/agents/result.go`
- `internal/agents/result_handoff_test.go`
- `internal/agents/result_test.go`
- `internal/agents/result_wiring_test.go`
- `internal/agents/resume.go`
- `internal/agents/resume_degrade_test.go`
- `internal/agents/resume_delegation.go`
- `internal/agents/resume_test.go`
- `internal/agents/search_artifact_tool.go`
- `internal/agents/search_artifact_tool_test.go`
- `internal/agents/spawn_test.go`
- `internal/agents/telemetry_test.go`
- `internal/agents/termination_gate_test.go`
- `internal/agents/tool_budget_test.go`
- `internal/agents/tool_exec_contract_test.go`
- `internal/agents/tool_logger_test.go`
- `internal/agents/tool_pairing_test.go`
- `internal/agents/toolargs_progress_test.go`
- `internal/agents/toolbatch/plan_test.go`
- `internal/agents/toolbatch/run.go`
- `internal/agents/toolbatch/run_test.go`
- `internal/agents/toolresult/budget.go`
- `internal/agents/trampoline_python_test.go`
- `internal/agents/trampoline_test.go`
- `internal/app/ai_chunk_handler_test.go`
- `internal/app/assembly_test.go`
- `internal/app/blueprint_root_test.go`
- `internal/app/blueprint_runtime_test.go`
- `internal/app/mcp_test.go`
- `internal/app/plasma_test.go`
- `internal/artifact/format_test.go`
- `internal/artifact/gc.go`
- `internal/artifact/gc_test.go`
- `internal/artifact/kind_test.go`
- `internal/artifact/list_test.go`
- `internal/artifact/store.go`
- `internal/artifact/store_test.go`
- `internal/artifact/summary_test.go`
- `internal/blackboard/board_test.go`
- `internal/blackboard/context.go`
- `internal/blackboard/gc_test.go`
- `internal/blackboard/handoff_test.go`
- `internal/blackboard/index_test.go`
- `internal/blackboard/note_stem_test.go`
- `internal/blackboard/note_v2_test.go`
- `internal/blackboard/resolve_test.go`
- `internal/blueprint/atom_test.go`
- `internal/blueprint/derive.go`
- `internal/blueprint/derive_test.go`
- `internal/blueprint/doc_test.go`
- `internal/blueprint/fold.go`
- `internal/blueprint/fold_prose_test.go`
- `internal/blueprint/fold_test.go`
- `internal/blueprint/freshness_test.go`
- `internal/blueprint/gc_test.go`
- `internal/blueprint/guard_test.go`
- `internal/blueprint/index_test.go`
- `internal/blueprint/merge.go`
- `internal/blueprint/prose_test.go`
- `internal/blueprint/scan_golden_test.go`
- `internal/blueprint/scan_test.go`
- `internal/blueprint/scan_types.go`
- `internal/blueprint/section_test.go`
- `internal/blueprint/store_test.go`
- `internal/browserctl/helpers_test.go`
- `internal/browserctl/manager.go`
- `internal/browserctl/manager_test.go`
- `internal/browserctl/policy_test.go`
- `internal/browserctl/render_test.go`
- `internal/browserctl/session_test.go`
- `internal/compression/compressor_test.go`
- `internal/compression/context_compressor_test.go`
- `internal/compression/emergency_compressor_test.go`
- `internal/compression/emergency_telemetry_test.go`
- `internal/compression/options_test.go`
- `internal/compression/prefix_test.go`
- `internal/compression/threshold_test.go`
- `internal/compression/truncate.go`
- `internal/config/active_profile_test.go`
- `internal/config/artifact_test.go`
- `internal/config/blackboard_test.go`
- `internal/config/blueprint_defaults_test.go`
- `internal/config/blueprint_test.go`
- `internal/config/browser_config_test.go`
- `internal/config/concurrency_test.go`
- `internal/config/config.go`
- `internal/config/defaults_test.go`
- `internal/config/delegate_queue_timeout_test.go`
- `internal/config/delegate_total_timeout_test.go`
- `internal/config/exit_payload_test.go`
- `internal/config/fallback_test.go`
- `internal/config/inflight_test.go`
- `internal/config/max_delegations_per_turn_test.go`
- `internal/config/mcp_skills_test.go`
- `internal/config/persist_test.go`
- `internal/config/plasma_test.go`
- `internal/config/profile_create_test.go`
- `internal/config/profile_test.go`
- `internal/config/provider_test.go`
- `internal/config/ptc_test.go`
- `internal/config/raw.go`
- `internal/config/removed_keys_test.go`
- `internal/config/resume_test.go`
- `internal/config/sandbox_test.go`
- `internal/config/setup.go`
- `internal/config/setup_test.go`
- `internal/config/stream_timeout_test.go`
- `internal/config/telemetry_config_test.go`
- `internal/config/template_test.go`
- `internal/config/tool_result_budget_test.go`
- `internal/config/tool_timeout_test.go`
- `internal/config/validate_test.go`
- `internal/datamanager/data_manager.go`
- `internal/datamanager/data_manager_test.go`
- `internal/datamanager/flush_lock_test.go`
- `internal/datamanager/index.go`
- `internal/datamanager/index_atomic_test.go`
- `internal/diff/diff.go`
- `internal/embedbin/embedbin_test.go`
- `internal/gitinfo/gitinfo_test.go`
- `internal/http/server.go`
- `internal/http/task_manager_concurrency_test.go`
- `internal/http/task_pause_test.go`
- `internal/http/task_shutdown_test.go`
- `internal/http/task_steer_test.go`
- `internal/llm/agent_name_test.go`
- `internal/llm/call_timeout_test.go`
- `internal/llm/client_switch_test.go`
- `internal/llm/engine_anthropic_test.go`
- `internal/llm/engine_openai_test.go`
- `internal/llm/engine_response_test.go`
- `internal/llm/fallback_gate_test.go`
- `internal/llm/fallback_test.go`
- `internal/llm/inflight_test.go`
- `internal/llm/main_test.go`
- `internal/llm/messages.go`
- `internal/llm/messages_test.go`
- `internal/llm/netretry_test.go`
- `internal/llm/provider_error_test.go`
- `internal/llm/router_test.go`
- `internal/llm/scripted/scripted_test.go`
- `internal/llm/slow_call_test.go`
- `internal/llm/stream_watchdog_test.go`
- `internal/llm/tool_arguments_test.go`
- `internal/llm/toolargs_progress_test.go`
- `internal/llm/tracing.go`
- `internal/llm/tracing_content_test.go`
- `internal/llm/tracing_reasoning_test.go`
- `internal/llm/tracing_test.go`
- `internal/logging/logger_trace_test.go`
- `internal/mcp/client_handshake_test.go`
- `internal/mcp/client_process_test.go`
- `internal/mcp/client_test.go`
- `internal/mcp/manager.go`
- `internal/mcp/manager_test.go`
- `internal/memory/context_test.go`
- `internal/memory/memory.go`
- `internal/memory/memory_test.go`
- `internal/memory/rollout_checkpoint.go`
- `internal/memory/rollout_compaction_test.go`
- `internal/memory/rollout_reader.go`
- `internal/memory/rollout_reader_test.go`
- `internal/memory/rollout_replay.go`
- `internal/memory/rollout_replay_test.go`
- `internal/memory/rollout_session_meta_trace_test.go`
- `internal/memory/rollout_sessions.go`
- `internal/memory/rollout_sessions_test.go`
- `internal/memory/rollout_stop_test.go`
- `internal/memory/rollout_test.go`
- `internal/memory/rollout_to_thinklink_test.go`
- `internal/memory/rollout_writer_depth_test.go`
- `internal/memory/rollout_writer_git_test.go`
- `internal/memory/rollout_writer_queue_test.go`
- `internal/messaging/consumers/summary_test.go`
- `internal/messaging/consumers/websock.go`
- `internal/messaging/dispatcher_lifecycle_test.go`
- `internal/messaging/dispatcher_telemetry_test.go`
- `internal/messaging/dispatcher_test.go`
- `internal/messaging/envelope_test.go`
- `internal/messaging/message_dispatcher.go`
- `internal/messaging/message_event.go`
- `internal/messaging/publisher_trace_test.go`
- `internal/models/autoupdate_test.go`
- `internal/models/catalog.go`
- `internal/models/catalog_test.go`
- `internal/models/score_test.go`
- `internal/pause/gate_test.go`
- `internal/plasma/compile_test.go`
- `internal/plasma/consistency_test.go`
- `internal/plasma/contract_py_test.go`
- `internal/plasma/diag.go`
- `internal/plasma/elaborate_test.go`
- `internal/plasma/fixture.go`
- `internal/plasma/fixture_test.go`
- `internal/plasma/golden_test.go`
- `internal/plasma/link.go`
- `internal/plasma/link_test.go`
- `internal/plasma/main_test.go`
- `internal/plasma/manifest_test.go`
- `internal/plasma/palette_test.go`
- `internal/plasma/proposal_test.go`
- `internal/plasma/render_test.go`
- `internal/plasma/report_test.go`
- `internal/plasma/store_test.go`
- `internal/plasma/telemetry_test.go`
- `internal/plasma/workdir.go`
- `internal/plasma/workdir_test.go`
- `internal/projectid/projectid_test.go`
- `internal/protocol/agent_events.go`
- `internal/ptc/cache_test.go`
- `internal/ptc/check_test.go`
- `internal/ptc/diag_test.go`
- `internal/ptc/edit_test.go`
- `internal/ptc/helpers_test.go`
- `internal/ptc/manifest_test.go`
- `internal/ptc/paths.go`
- `internal/ptc/paths_test.go`
- `internal/ptc/run_test.go`
- `internal/ptc/sandbox_darwin_test.go`
- `internal/ptc/stub_test.go`
- `internal/recovery/circuit_breaker_telemetry_test.go`
- `internal/recovery/circuit_breaker_test.go`
- `internal/sandbox/policy.go`
- `internal/sandbox/policy_test.go`
- `internal/sandbox/seatbelt.go`
- `internal/sandbox/seatbelt_test.go`
- `internal/sandbox/wrap_test.go`
- `internal/shutdown/shutdown_test.go`
- `internal/skills/skills_test.go`
- `internal/steering/steering_test.go`
- `internal/supervise/supervise_test.go`
- `internal/telemetry/config.go`
- `internal/telemetry/content_mode_test.go`
- `internal/telemetry/genai/content.go`
- `internal/telemetry/genai/content_test.go`
- `internal/telemetry/genai/genai.go`
- `internal/telemetry/genai/genai_test.go`
- `internal/telemetry/genai/pin.go`
- `internal/telemetry/helpers_test.go`
- `internal/telemetry/meter_test.go`
- `internal/telemetry/metric_otlp_test.go`
- `internal/telemetry/otlp_config_test.go`
- `internal/telemetry/otlp_export_test.go`
- `internal/telemetry/otlp_lifecycle_test.go`
- `internal/telemetry/otlp_test.go`
- `internal/telemetry/ptc_metrics_test.go`
- `internal/telemetry/session_test.go`
- `internal/telemetry/store.go`
- `internal/telemetry/store_test.go`
- `internal/telemetry/tracer_test.go`
- `internal/thinklink/thinklink_test.go`
- `internal/thinklink/thoughtplan_test.go`
- `internal/tokenutil/tokenutil_test.go`
- `internal/tools/adapter_call_test.go`
- `internal/tools/browser_guard_test.go`
- `internal/tools/browser_operations_e2e_test.go`
- `internal/tools/browser_operations_test.go`
- `internal/tools/cognitive.go`
- `internal/tools/deepthinking_test.go`
- `internal/tools/design_test.go`
- `internal/tools/file_edit_crlf_test.go`
- `internal/tools/file_operations_read_bench_test.go`
- `internal/tools/file_operations_read_test.go`
- `internal/tools/file_operations_test.go`
- `internal/tools/flow_control_test.go`
- `internal/tools/mcp_specs_test.go`
- `internal/tools/micro_agent_test.go`
- `internal/tools/ptc_help_guide_test.go`
- `internal/tools/ptc_operations.go`
- `internal/tools/ptc_surface_test.go`
- `internal/tools/ptc_telemetry_surface_test.go`
- `internal/tools/repo_operations_test.go`
- `internal/tools/search_operations_test.go`
- `internal/tools/skill_operations_test.go`
- `internal/tools/surface.go`
- `internal/tools/surface_test.go`
- `internal/tools/system_operations_hang_test.go`
- `internal/tools/system_operations_sandbox_darwin_test.go`
- `internal/tools/system_operations_test.go`
- `internal/tools/user_confirm_test.go`
- `internal/tools/workspace_guard_concurrent_test.go`
- `internal/tools/workspace_guard_test.go`
- `internal/toolspec/deps.go`
- `internal/toolspec/effect_test.go`
- `internal/toolspec/profile_test.go`
- `internal/toolspec/queries_test.go`
- `internal/toolspec/registry_test.go`
- `internal/toolspec/schemas_test.go`
- `internal/toolspec/text_test.go`
- `internal/tui/anim_test.go`
- `internal/tui/ask_panel_test.go`
- `internal/tui/common/common.go`
- `internal/tui/common/grad.go`
- `internal/tui/common/list_metrics_test.go`
- `internal/tui/common/scrollbar.go`
- `internal/tui/common/styles.go`
- `internal/tui/components/agent_select_dialog.go`
- `internal/tui/components/agent_select_dialog_test.go`
- `internal/tui/components/completion_dialog.go`
- `internal/tui/components/component.go`
- `internal/tui/components/compression_dialog_test.go`
- `internal/tui/components/dialog_resize_test.go`
- `internal/tui/components/dialog_test.go`
- `internal/tui/components/help_dialog_test.go`
- `internal/tui/components/info_dialogs_test.go`
- `internal/tui/components/info_text_panel_test.go`
- `internal/tui/components/model_select_dialog_test.go`
- `internal/tui/components/mouse.go`
- `internal/tui/components/profile_select_dialog_test.go`
- `internal/tui/components/quit_dialog.go`
- `internal/tui/components/resume_dialog_agent_test.go`
- `internal/tui/components/resume_dialog_test.go`
- `internal/tui/components/routing_dialog_test.go`
- `internal/tui/components/select_dialog_contract_test.go`
- `internal/tui/components/shared_types.go`
- `internal/tui/components/telemetry_content_dialog_test.go`
- `internal/tui/components/timeout_dialog_test.go`
- `internal/tui/compress_dashboard_test.go`
- `internal/tui/compress_panel.go`
- `internal/tui/compress_panel_test.go`
- `internal/tui/compress_resume_test.go`
- `internal/tui/dim_screen_test.go`
- `internal/tui/dim_test.go`
- `internal/tui/latency_panel.go`
- `internal/tui/latency_panel_data_test.go`
- `internal/tui/latency_panel_render_test.go`
- `internal/tui/latency_panel_surfaces_test.go`
- `internal/tui/latency_total_test.go`
- `internal/tui/mcp_status_test.go`
- `internal/tui/setup.go`
- `internal/tui/setup_render.go`
- `internal/tui/setup_screens.go`
- `internal/tui/setup_test.go`
- `internal/tui/slash_skill_test.go`
- `internal/tui/submit_clear_test.go`
- `internal/tui/timeline_narrow_test.go`
- `internal/tui/token_panel.go`
- `internal/tui/token_panel_test.go`
- `internal/tui/tui_body.go`
- `internal/tui/tui_body_test.go`
- `internal/tui/tui_chrome_test.go`
- `internal/tui/tui_commands_i18n_test.go`
- `internal/tui/tui_completion.go`
- `internal/tui/tui_completion_i18n_test.go`
- `internal/tui/tui_completion_panel_test.go`
- `internal/tui/tui_completion_test.go`
- `internal/tui/tui_compression_settings_test.go`
- `internal/tui/tui_dashboard_border_test.go`
- `internal/tui/tui_dashboard_overlap_repro_test.go`
- `internal/tui/tui_dashboard_section_test.go`
- `internal/tui/tui_delegate_queue_progress_test.go`
- `internal/tui/tui_delegate_running_progress_test.go`
- `internal/tui/tui_design_stream_markdown_test.go`
- `internal/tui/tui_dialog_resize_test.go`
- `internal/tui/tui_keymap_remap_test.go`
- `internal/tui/tui_last_message_markdown_test.go`
- `internal/tui/tui_livestream_test.go`
- `internal/tui/tui_model.go`
- `internal/tui/tui_model_switch_test.go`
- `internal/tui/tui_parallel_stream_test.go`
- `internal/tui/tui_paste_test.go`
- `internal/tui/tui_pause_test.go`
- `internal/tui/tui_plasma_test.go`
- `internal/tui/tui_profile_test.go`
- `internal/tui/tui_proposals_test.go`
- `internal/tui/tui_render.go`
- `internal/tui/tui_render_test.go`
- `internal/tui/tui_resume.go`
- `internal/tui/tui_resume_agent_test.go`
- `internal/tui/tui_resume_list_test.go`
- `internal/tui/tui_resume_restore_test.go`
- `internal/tui/tui_resume_stop_render_test.go`
- `internal/tui/tui_resume_stop_test.go`
- `internal/tui/tui_session_board_test.go`
- `internal/tui/tui_startup_cards.go`
- `internal/tui/tui_startup_screen_test.go`
- `internal/tui/tui_steer_test.go`
- `internal/tui/tui_stream_discard_test.go`
- `internal/tui/tui_stream_repaint_test.go`
- `internal/tui/tui_task_cancel_test.go`
- `internal/tui/tui_tasks_test.go`
- `internal/tui/tui_telemetry_settings_test.go`
- `internal/tui/tui_think_collapse_test.go`
- `internal/tui/tui_thinking_merge_test.go`
- `internal/tui/tui_thinklink_fork_test.go`
- `internal/tui/tui_thinklink_fullscreen.go`
- `internal/tui/tui_thinklink_fullscreen_test.go`
- `internal/tui/tui_thinklink_render_test.go`
- `internal/tui/tui_timeline_coords_test.go`
- `internal/tui/tui_timeline_fullscreen.go`
- `internal/tui/tui_timeline_layout_test.go`
- `internal/tui/tui_timeline_tree_render_test.go`
- `internal/tui/tui_timeline_tree_test.go`
- `internal/tui/tui_timeline_waterfall_color_test.go`
- `internal/tui/tui_timeline_waterfall_test.go`
- `internal/tui/tui_token_test.go`
- `internal/tui/tui_toolargs_progress_test.go`
- `internal/tui/tui_update_commands.go`
- `internal/tui/tui_update_keys.go`
- `internal/tui/tui_update_tasks.go`
- `internal/tui/tui_view_layout_test.go`
- `internal/tui/types.go`
- `internal/tui/types_test.go`
- `internal/util/atomic_agreement_test.go`
- `internal/util/atomic_test.go`
- `internal/util/cappedbuffer_test.go`
- `internal/util/crash.go`
- `internal/util/ctx_test.go`
- `internal/util/error_utils.go`
- `internal/util/snakecase_test.go`
- `profile_resolve_test.go`
- `protocol/go/agent-events.go`
- `scripts/protoc-gen-yagent/generator_render.go`

## codeseek 子模块明细

### codeseek/rust-core/tests/fixtures/cases/go/main.go
- 总行数: 26
- 中文注释行数: 0
- 中文注释条数: 0

### codeseek/rust-core/tests/fixtures/cases/go/shape.go
- 总行数: 21
- 中文注释行数: 0
- 中文注释条数: 0


## 结尾附注

- **中文范围**: Unicode CJK 基本区 \u4e00-\u9fff、中文标点 \u3000-\u303f、全角符号 \uff00-\uffef
- **字符串字面量排除**: 使用状态机剥离双引号字符串、单引号字符字面值和反引号(raw string)；仅统计注释内容
- **排除的目录**: .git、vendor、node_modules、testdata 以及 codeseek 子模块(作为独立分组而非排除)
- **统计时间**: 每次执行时的当前时间
- **判定逻辑**: 只统计真正的注释内容(//行注释和/* */块注释)中含有中文字符的行；代码中的中文字符串字面量被剥离后不计入