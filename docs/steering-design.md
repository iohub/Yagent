# 实时 Steering（运行中转向）机制设计

用户在 Agent 运行途中提交的指令不再被吞掉：它进入一个挂在**任务 ctx 上**的邮箱，执行侧
（Director 的主循环与子 Agent 的 `RunAgentLoop`）在下一个 step 边界、收尾判定之前、以及
**流式生成中途**把它注入成一条 user 消息，据此纠偏。不取消、不重开。

| 项 | 值 |
|---|---|
| 适用模块 | `internal/steering`（邮箱）、`internal/http`（装配 + 入口）、`internal/agents/director` / `internal/agents`（注入点）、`internal/tui`（入口 + 丢弃）、`internal/llm`（流式契约） |
| 关键类型 | `steering.Mailbox`、`steering.Message`、`agentSteering`、`plannerStep.steerCursor` |
| 关键常量 | `steering.MaxTextLen = 8000`（rune 口径）、`steering.ErrInterrupt` |
| 事件 | `steer_injected`（注入回执）、`ai_stream_discard`（放弃本次生成） |
| 证据来源 | 基于仓库当前代码实测（非推断） |

## 目录

1. [问题：运行中无法纠偏](#1-问题运行中无法纠偏)
2. [机制总览：ctx 上的邮箱](#2-机制总览ctx-上的邮箱)
3. [四个注入点](#3-四个注入点)
4. [流式中断：ErrInterrupt 与 ai_stream_discard](#4-流式中断errinterrupt-与-ai_stream_discard)
5. [入口：TUI 与 HTTP](#5-入口tui-与-http)
6. [硬约束与取舍](#6-硬约束与取舍)
7. [验证闸门](#7-验证闸门)
8. [一句话总结](#8-一句话总结)

## 1. 问题：运行中无法纠偏

三个叠加的事实让"改口"在机制上不可能：

1. **TUI 静默丢弃**：任务跑着时输入框能打字，但 `submitFromEditor` 在 `taskRunning` 分支里
   直接 `return nil`（原 `tui_tasks.go:36-39`）—— 用户以为改了向，其实什么都没发生。
2. **主循环是同步 for，没有注入点**：Director 的 `Planner.Run` 与子 Agent 的 `RunAgentLoop`
   都是"调 LLM → 执行工具 → 下一轮"的同步循环，没有 channel 或回调可以中途塞话；
   委派期间 Director 还正卡在 `delegate_*` 那次工具调用里，它的 step 边界压根不会到来。
3. **唯一打断手段是 ctx 取消**，而取消不可恢复：那一轮的副作用已经落了一半，重开等于把
   它们再做一遍。

所以需要一条**只追加不打断**的通道：指令排队，执行侧在"可以转向的地方"把它读走。

## 2. 机制总览：ctx 上的邮箱

`internal/steering`（叶子包，只 import 标准库）：

```go
type Message struct { Seq int64; Text, Source string; At time.Time }

type Mailbox struct { // 一把 mutex + 单调 seq + 只追加的切片
    mu sync.Mutex; seq int64; msgs []Message
}
```

| 方法 | 语义 |
|---|---|
| `Post(text, source)` | `TrimSpace` → 空文本 / 超 `MaxTextLen`（8000 rune）**拒绝不截断** → `seq++` 分配 `Seq` 追加 |
| `Since(cursor)` | 返回 `Seq > cursor` 的消息**副本**，不消费；同一游标重复调用幂等 |
| `Cursor()` | 当前最大 `Seq`（nil receiver → 0） |
| `Pending(cursor)` | `Seq > cursor` 的条数（nil receiver → 0）—— 流式回调只查它，不取正文 |
| `Format(msg)` | 注入文案：这是运行中的实时指令 / 与此前计划冲突时以它为准 / 继续手头工作不要从头重来 |

**ctx-value 约定照 `pause.WithGate`**：非导出 `mailboxKey struct{}`，`WithMailbox(ctx, mb)`
挂上、`From(ctx)` nil-safe（nil ctx 与"根本没挂"都返回 nil —— 那是单测、`--prompt`、
子 Agent 自己循环的常态，调用点一行就够）。

**装配只有一处**：`internal/http/task_gate.go` 的 `NewTaskContext` 里与暂停闸门并列
`ctx = steering.WithMailbox(ctx, steering.NewMailbox())`（`:50`）。所有建任务 ctx 的路径都走
它，于是整条委派链 `From(ctx)` 拿到**同一个**邮箱；绕过它建的任务没有邮箱，`/api/steer_task`
显式 409、TUI 显式报错，不假装成功。

**游标由调用方持有**而不是邮箱自己消费：同一条消息可能有多位读者（Director 与它派出的
子 Agent 各推进自己的游标），消费掉的话后来者就永远看不到那条转向指令。

## 3. 四个注入点

| # | 位置 | 代码坐标 | 时机 |
|---|---|---|---|
| ① | Director 主循环 step 边界 | `planner_run.go:182` → `injectSteering`（`planner_steer.go:28`） | 暂停闸门之后、熔断检查之前 |
| ② | 子 Agent 主循环 step 边界 | `executor.go:472` → `agentSteering.inject`（`executor_steer.go:59`） | 暂停闸门之后、`stepNumber++` 之后 |
| ③ | 收尾拦截 | `planner_delegate.go:49` / `executor.go:856` | 无 `tool_calls` 分支开头：`inject > 0` 就 `continue`，**不** plain_text 收尾 |
| ④ | 流式中断 | `planner_llm.go:114` / `executor.go:674` | `StreamHandler` 每 chunk 查一次 `Pending`，见 §4 |

**①②注入的形状**：`llm.Message{Role: user, Content: steering.Format(msg)}` 追加进
`*step.messages`；Director 侧同时 `journal.writeMessage`，**不写 ConversationMemory**（§6.1）。
子 Agent 侧同步 `messages` + `history` + rollout 三处（`agentSteering` 只持指针，不缓存底层
数组 —— 压缩会整段重建这两个切片）。

**游标起点 = 本轮 `mb.Cursor()`**（`planner_run.go:165`、`newAgentSteering`）：Run 开始之前
就躺在邮箱里的历史消息不是"新指令"，不许当成本轮转向注入。

**③为什么必须有一份**：模型刚说完一段纯文本、正要收尾，此时用户的话还没进上下文 ——
一次 plain_text 收尾会把转向指令整个吞掉（注入只进 messages，下一条人类消息之前都不会被
看见）。所以收尾判定之前再查一次，`injectSteering() > 0` 就继续下一步。

**每条注入发一个 `steer_injected` 事件**（`{agent, text}`），TUI 靠它回落待生效计数。

## 4. 流式中断：ErrInterrupt 与 ai_stream_discard

只靠 step 边界的注入要等一整段生成说完（长回答 / 长思考 / 长工具参数可以持续几十秒），
那半段被推翻的正文既白烧 token，还会先一步被记成 `ai_response` 冲进 transcript。所以判据
前移到**流式回调**上：

```text
StreamHandler 每收到一个 chunk：
    mb.Pending(cursor) > 0  →  return steering.ErrInterrupt
        ↓  引擎（OpenAI / Anthropic 两侧同一契约）当场 return nil, err 放弃本次生成
Director：callLLMWithRetry 四值返回 steered=true → interruptedBySteering → Run continue
子 Agent：内层重试循环 break → steerInterrupted → continue 外层
        ↓
不重试 / 不记熔断失败 / 不刷新压缩计量
不发 ai_stream_end，改发 ai_stream_discard（外加 llm_call_end 收掉转圈那行）
        ↓
TUI：ai_stream_discard → discardStreamEntry(slotKey) 整条删掉半截流式条目
```

- `opts.StreamHandler` **无条件赋值**（`planner_llm.go:86`、`executor.go:654`）：中断判据与
  事件发布无关，publisher 为 nil 时"能不能中断"不该变成另一种行为。
- 回调里**不读**游标字段：邮箱与游标在回调创建时各取一次快照（回调在引擎读循环里被调，
  游标只在主循环线程推进）。
- `steered` 与 `aborted` 是两回事：后者是 ctx 取消、终止事件已经写好；前者**不是终止**。
- Anthropic 引擎的 `parseStreamResponse` 已补齐与 OpenAI 一致的 handler error 冒泡契约
  （`engine_anthropic.go:601-604,643-644`，闸门 `TestAnthropicEngine_StreamHandlerErrorAborts`）。
- TUI 侧 `discardStreamEntry`（`tui_stream_discard.go:15`）：清该槽位的三张表（活动下标 /
  已完成下标 / 节流缓冲）后 `removeLogEntry` 删条目，并重排 `aiStreamActiveEntries` /
  `aiStreamCompletedEntries` / `llmCallActiveEntries` 三张按 index 存的下标表 —— 不重排会让
  后续 chunk 落进别人的条目（正文串台）。槽位不存在时安全 no-op。

## 5. 入口：TUI 与 HTTP

**TUI**：`submitFromEditor`（`tui_tasks.go:39`）在 `taskRunning` 时 → `postSteer`
（`tui_steer.go:26`）：

```text
mb.Post(text, "tui") → 清输入框 + errMsg 清空
  → 落一条 user_message 日志（复用用户言行的盒子渲染，不新造形态）
  → pendingSteerCount++ + invalidateFooterCache()
  → setInfoMsg("已排队 steering，将在下一个 step 生效")
```

`steer_injected` 回落计数（`noteSteerInjected`，`tui_steer.go:59`，下限 0 —— 一条指令可能被
Director 与子 Agent 各回执一次）；不落新日志行（原文在提交那一刻已经在正文里）。状态栏右段
显示 `⇢ STEER n`（`tui_view.go:463`，排耗时之后、spinner 之前）；任务结束、新一轮提交或新会话
时清零（切 tab 随 tab 保存 / 恢复）。空闲态那两条路（`submitTask` / `submitFollowUp`）一个字没动。

**HTTP**：`POST /api/steer_task`（路由 `server.go:113`，`handleSteerTask:475`），
body `{"task_id","message"}`：

| 状态码 | 条件 |
|---|---|
| 400 | JSON 不合法 / `task_id` 缺 / `message` 空 / `Post` 拒绝（空或超 `MaxTextLen`） |
| 404 | 任务不存在 |
| 409 | 任务在，但 ctx 上没有 steering 邮箱（绕过 `NewTaskContext` 建的旧路径） |
| 200 | `{"task_id": …, "message": "steering queued"}` |

拒绝必须是真的拒绝（同 pause 那一组的判据）：漏挂邮箱不静默。

## 6. 硬约束与取舍

1. **steering 消息不进 ConversationMemory**。只进 `messages`（+ Director 的 journal / 子
   Agent 的 rollout）—— 与强制委派提醒同一条理由（根 AGENTS.md §11 坑 11、`director`
   硬约束 3/12）：`ConversationMemory` 会被压缩与重放重写，注入文案写进去之后，`/resume`
   与压缩重建会把它当成用户真的说过的话。代价：**恢复侧看不到这些指令**。
2. **游标起点 = 本轮 `mb.Cursor()`**：Run 开始前投递的指令不会被当新指令注入（resume 一次
   不会把旧指令重放一遍）。
3. **toolbatch 不可中断**（`internal/agents` 硬约束 5：闸门只在 step 边界一处）：工具批次一旦
   开始就跑完。steering 只能落在 step 边界或流式生成中途，两次都不行就等下一个边界。
4. **每被打断一次计一个 step**：`steered → continue` 走主循环下一轮，而此时
   `p.state.Step = i + 1`（`planner_run.go:177`）/ `stepNumber++`（`executor.go:469`）已经推进。
   连续打断会吃 `MaxSteps`。
5. **不触碰终止记账**：`writeComplete` / `writeAborted` / `journal.aborted` 仍是单出口、
   `abortUnclaimed` 兜底；`stopKind` 与 checkpoint 只在 deferred 终止块写一条
   （`director` 硬约束 6、`internal/agents` 硬约束 12）。中断不是终止。
6. **熔断的"查询 → 调用 → 回报"配对必须维持**（`director` 硬约束 11）：被打断那次照记一次
   `RecordLLMSuccess()`（不记失败、不记 `RecordLLMDuration`）—— 转向不是故障。
7. **`steer_injected` / `ai_stream_discard` 未进 protocol 类型登记表**：`Publish(eventType
   string, …)` 按字符串透传，两处消费点（`tui_update_tasks.go:185`、`:476`）按字面量匹配。
   纯文本终端另有一条在 `internal/messaging/consumers/tui.go:221`。

## 7. 验证闸门

| 包 | 测试 |
|---|---|
| `internal/steering`（5） | `TestMailboxSeqSinceCursorPending`、`TestMailboxPostTrimsAndRejects`、`TestMailboxConcurrentPost`、`TestMailboxNilSafety`、`TestFormatCarriesThreeLayers` |
| director 注入（4） | `TestPlannerInjectsSteeringAtStepBoundary`、`TestPlannerInjectsSteeringBeforeFinishing`、`TestPlannerPlainTextExitWithoutSteering`、`TestPlannerIgnoresSteeringPostedBeforeRun` |
| director 中断（3） | `TestPlannerInterruptsGenerationOnSteering`、`TestPlannerSteerInterruptWithoutPublisher`、`TestPlannerSteerStreamHandlerNilMailbox` |
| executor 注入（3） | `TestRunAgentLoopInjectsSteeringPostedWhileRunning`、`TestRunAgentLoopPendingSteeringPreemptsPlainTextReturn`、`TestRunAgentLoopCursorStartsAtMailboxCursor` |
| executor 中断（3） | `TestRunAgentLoopInterruptsGenerationOnSteering`、`TestRunAgentLoopSteerInterruptWithoutPublisher`、`TestAgentSteeringStreamHandlerNilMailbox` |
| TUI discard（3） | `TestStreamDiscardRemovesPartialEntry`、`TestStreamDiscardWithoutSlotIsNoop`、`TestStreamDiscardRemapsOtherSlots` |
| TUI 入口（5） | `TestSubmitWhileRunningPostsSteering`、`TestSubmitWhileRunningWithoutMailboxReportsError`、`TestSubmitWhileRunningEmptyInputIsNoop`、`TestSteerInjectedEventDoesNotAppendTranscriptRow`、`TestPendingSteeringShowsInStatusBar` |
| HTTP（2 + 1） | `TestSteerTaskQueuesSteering`、`TestSteerTaskRejectsWhatItCannotDo`、`TestTaskContextCarriesMailbox`（`task_pause_test.go:104`） |
| `internal/llm`（1） | `TestAnthropicEngine_StreamHandlerErrorAborts` |

## 8. 一句话总结

> **一条 per-task 的 ctx-scoped 只追加邮箱（`steering.Mailbox`）把"用户中途说的话"变成可读
> 的有序消息：执行侧在 step 边界与收尾判定之前把游标之后的消息 `Format` 成一条 user 消息
> 注入 `messages`（不进 ConversationMemory、不碰终止记账），并在流式回调里用
> `Pending(cursor) > 0 → ErrInterrupt` 把正在生成的、已被推翻的半段当场放弃——不重试、
> 不记熔断失败、改发 `ai_stream_discard` 让 TUI 把半截条目整条删掉，然后回到循环顶部先
> 注入再重调。**
