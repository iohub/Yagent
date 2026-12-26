# internal/acp — ACP（Agent Client Protocol）适配器

> 范围：把 yagent 当 ACP Agent 挂到 stdin/stdout，让 Zed 等 IDE 以 ACP Client 身份驱动它。
> 全局见仓库根 `AGENTS.md`；SDK 是 `github.com/coder/acp-go-sdk`，本包一律 `acpsdk` 别名
> （包名也叫 `acp`，不加别名就撞了）。装配在根目录 `cmd_acp.go`（`yagent acp`）。

## 边界

JSON-RPC over stdio 的协议层 + 事件映射 + 权限回路。**不**负责 Agent 装配（`internal/app`）、
**不**负责暂停语义（`internal/pause`）、**不**负责事件总线实现（`internal/messaging`）。

## 硬约束

**1. stdout 是 JSON-RPC 通道，一个字节都不许脏。** 日志只能走 `logging.Init(logging.ModeTUI)`
（`slog.SetDefault` 落到文件，开文件失败时退 `io.Discard`，都不碰 stdout）。任何
`fmt.Println` 都会让客户端解析失败。同理**绝不注册 TUIConsumer**：它读 stdin、写 stdout，
会吃掉整条协议流。

**2. 每轮任务的 ctx 必须走 `http.NewTaskContext(0)`**（`agent.go` 的 Prompt 第 4 步）。
暂停闸门、steering 邮箱、supervise 域、`shutdown.Root()` 四样只在那一处挂上；自己拼
`context.WithCancel` 会缺一整套（症状是这条路径的轮次从来停不了、一次 SIGTERM 停不住）。
`cmd_acp.go` 里 `shutdown.Install` 必须在派生出任何任务 ctx 之前。任务 ctx 的 cancel 有两条
触发路径且幂等：`Agent.Cancel`（session/cancel 通知）与 Prompt 的 watcher。

**3. turn 是进程级串行的，不是每会话串行。** `Agent.turnToken` 是容量 1 的 channel 而不是
`sync.Mutex`（等锁要能替 ctx 让路）。理由：`yagent.IntegrateMessaging(dispatcher)` 换的是
**全局单** dispatcher 引用（`app.Yagent` 与 `globalCtx.Publisher` 上那一份），两个会话的 turn
同时跑会把 A 会话的事件投到 B 的 dispatcher 上 —— 现场是"回答跑进别人的对话"，且没有报错。
**不要**改成 per-session 锁。

**4. 只转发 director 的流。** `directorAgentName = "director"`，出处
`internal/agents/director/planner_llm.go`（thinking / ai_response）与
`planner_steer_interrupt.go`（ai_chunk）：payload 的 `agent` 字段与 `Source` 都是这个值。
子 Agent（"Coding" / "Repo" …）的 chunk 一律丢弃 —— ACP 没有它们的展示位，丢错方向是
"IDE 里出现别人说的话"。

**5. 空正文丢弃，`streamed` 标记只在真发过正文时置真。** 非流式引擎靠 Prompt 收尾补发
`result`（agent.go 第 9 步）；空 ai_chunk 也置标记会让这一轮唯一的正文再也补不出来。

**6. 权限回路必须异步。** `permissionConsumer.Consume` 跑在 dispatcher 的 entryLoop
goroutine 上，`user_help_needed` 走 critical 旁路 —— 在里面等用户点按钮会把这条消费者后面
的事件全堵死。所以 Consume 只做一件事：`supervise.From(taskCtx).Go("acp/permission", …)`
（**禁止裸 `go`**，scripts/check_no_bare_go.sh）。`conn.RequestPermission` **不拿 `sendMu`**：
它阻塞到用户点完，那把锁是全进程级的，会冻住所有会话的流式更新。结果必须
`dispatcher.Publish("user_help_response", {request_id, response, cancelled}, "User")` 回投 ——
`UserConfirmManager.Consume` 靠 content 里的 `request_id` 配对，配不上是静默丢弃。

**7. watcher 挂在 SDK ctx 的域，不是任务域。** `supervise.From(ctx).Go("acp/turn-watch", …)`
的 ctx 是 SDK 传进 Prompt 的那个。`appRunner` 收尾会 `supervise.From(taskCtx).Drain(5s)`：
watcher 若挂在任务域就成了"收尾等自己"，每轮白等 5 秒。

**8. 收尾三件套照抄 http**（`runner.go:appRunner.Run` 的 defer）：`dispatcher.Shutdown()`
→ `dispatcher.WarnDropped("acp/turn")` → `supervise.From(ctx).Drain(5s)`。不等的话权限回路
那条 goroutine 会带着已结束的轮次继续往 dispatcher 里投响应。调度器用
`NewDefaultMessageDispatcher()`（容量只有一处定义，根 AGENTS.md 坑 35）。

**9. 工作区根是进程 cwd，不是 NewSession 的 cwd。** `app.Yagent.Init` 是 `sync.Once`，
`initApp()` 取 `os.Getwd()` —— 所以 `yagent acp` 必须从项目根启动。`NewSession` 的 `cwd`
只进 `WithProjectDir`（每轮任务的项目目录），改不动 Init 挂上的工作区根。`params.Cwd`
不是绝对路径 → `NewInvalidParams`。

**10. 能力表宁少不虚。** Initialize 只广告 `PromptCapabilities{EmbeddedContext: true}`
（image / audio / loadSession 都不广告：内部没有多模态通道，也没有 ACP 语义下的会话重放）。
没广告的可选方法（Logout / CloseSession / DeleteSession / ListSessions / ResumeSession /
SetSessionConfigOption / SetSessionMode）一律 `acpsdk.NewMethodNotFound(...)` —— 广告了做不到
比不广告更糟。未知会话用 `-32002`（`unknownSessionCode`），data 带 `sessionId`。

**11. 出站 session/update 统一走 `Agent.sessionUpdate`（`sendMu` 内）；`RequestPermission`
不走它**（见硬约束 6）。

**12. 消费者走旧版 `RegisterConsumer`**：拿到的 `*MessageEvent` 是 5 字段副本（无
ID/Seq/DelegationID）。本包两条消费者（`Session`、`permissionConsumer`）只读
Type / Content / Source，够用；将来要坐标请改走 `Subscribe`（见 internal/http/AGENTS.md 硬约束 8）。

## 入口

- `agent.go` — `Agent`（`acpsdk.Agent` 12 个方法；`Prompt` 的 11 步顺序是契约）
- `session.go` — `Session` + 纯函数映射（`eventToUpdate` / `toolKind` / `blocksToText` /
  `truncateBytes`；工具结果截断 4KB 且不切断多字节字符）
- `permission.go` — 权限回路与纯函数（`permissionOptions` / `permissionOutcome` /
  `parseOptionList` / `permissionCallID`）
- `runner.go` — `Runner` 接口 seam + `appRunner`（真进程装配；`IntegrateMessaging` 三件套）
- 根 `cmd_acp.go` — cobra 子命令 `acp` 的装配序列（照 main.go 的 runHTTP / promptOnce）

## 测试

`acp_test.go` 经 `net.Pipe()` 把 SDK 的真实两端接起来（agent 端 / client 端各执一端），
`fakeRunner` 直接调 `s.HandleEvent(...)` 灌合成事件，不碰 LLM：
- `TestInitializeNewSessionPrompt` — Initialize 版本与 agentInfo → NewSession 相对路径被拒 →
  Prompt 的 update 序列 + `end_turn`（含"子 Agent 流被丢"与"非流式补发正文"两支）
- `TestPromptUnknownSession` — -32002
- `TestPromptCancelStopsTurn` — client 侧发 session/cancel → `stopReason=cancelled`
- `TestPermissionRoundTrip` — 编排 RequestPermission 应答 → `user_help_response` 回投

表驱动纯函数：`session_test.go` 的 `TestEventToUpdateMapping` / `TestToolKindMapping` /
`TestBlocksToText` / `TestToolCallResultTruncated` / `TestTruncateBytesKeepsUTF8Intact`；
`permission_test.go` 的 `TestPermissionOptionsConfirmFlow` / `TestPermissionOptionsHelpFlow` /
`TestPermissionOutcomeMapping` / `TestParseOptionList`。
