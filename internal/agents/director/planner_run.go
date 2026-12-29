package director

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"yagent/internal/compression"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/pause"
	"yagent/internal/steering"
	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
)

// MaxNonDelegationPrompts 是没委派任何子 Agent 时允许注入"强制委派"提醒的次数。
// 导出是为了让门面层与测试引用同一个值（agents 里曾有一份只有测试在读的同名常量）。
const MaxNonDelegationPrompts = 3

// plannerStep 是主循环交给"一步之内"的两个协作者的那份局部状态：
// planner_llm.go（一次 LLM 调用与它的响应记账）与 planner_delegate.go（收尾判定与
// tool_calls 编排）原先都内联在 Run 里、靠闭包捕获这些变量。
//
// messages 与 journal 必须是指针：前者因为压缩会把列表整段重写、tool 回执要追加进主循环
// 那一份（值拷贝会把追加丢掉，下一步的模型就看不到工具结果）；后者因为 terminal 是"这一轮
// 谁认领了终止事件"的唯一账本，指针接收者落在副本上等于没记（见 planner_rollout.go）。
// measured 跨步存活，所以是字段而不是参数。
type plannerStep struct {
	ctx            context.Context
	mem            *memory.ConversationMemory
	journal        *directorJournal
	rollout        *memory.RolloutWriter
	messages       *[]llm.Message
	measured       compression.Prefix
	writeComplete  func(stopReason string)
	writeAborted   func(reason, stopReason string)
	writeCompacted func(memory.CompactedPayload)
	// steerCursor 是本轮已注入到的 steering Seq（游标由调用方持有，邮箱不消费）。
	// 起点是 Run 开始时的 mb.Cursor()：本轮之前到达的指令不在本轮重新注入。
	steerCursor int64
}

func (p *Planner) Run(ctx context.Context, in PlanInput) (plan PlanResult, retErr error) {
	// 根 invoke_agent span（设计文档 §6 / §7 #1）：一次 task 一条 trace。Root 让它另起
	// trace_id（不继承 ctx 上的父 span）；Director 走三档路由，**刻意不填 request.model**
	// （§6 要点 5）—— 模型只在 chat span 上由 TracingEngine 落真实值。
	//
	// conversation.id 取 TaskID（门面 SetBoardScope 写、director.go 透传，一次 task 一个
	// 值）；空则回落 rollout session id（同样是这次运行一个值，不会一会有一会没有）。
	//
	// 命名返回值只为下面这个 defer 能看见错误：成功/取消/失败都要记一次 duration，
	// 出错还要把 span 置 error。defer 顺序 = LIFO：先记 duration/置错，最后 span.End()。
	convID := in.TaskID
	if convID == "" {
		convID = memory.RolloutSessionIDFrom(ctx)
	}
	ctx, span := genai.StartInvokeAgent(ctx, genai.InvokeAgentOptions{
		AgentName:      "director",
		ConversationID: convID,
		Description:    "yagent director main loop",
		Root:           true,
	})
	defer span.End()
	runStart := time.Now()
	defer func() {
		genai.RecordInvokeAgentDuration("director", time.Since(runStart).Seconds())
		if retErr != nil {
			span.SetError(retErr)
		}
	}()

	// trace 坐标（设计文档 §7 #8）：与委派坐标同一个套路 —— Publisher 是整条主循环共用的一份，
	// 在唯一入口绑一次、publish 时统一盖章，"忘了在某个 publish 点传 trace" 就不可能发生。
	// Publisher 是 EventBus 窄接口（两个 Publish 方法），绑定走能力断言：遥测 off（TraceID 返回
	// 空串）或测试 mock 没这个方法时静默跳过，事件行为与从前一致。
	if ts, ok := p.cfg.Publisher.(interface{ SetTraceID(string) }); ok {
		ts.SetTraceID(telemetry.TraceID(ctx))
	}

	p.state.HasDelegated = false
	p.state.NonDelegationPrompts = 0

	var directorRolloutWriter *memory.RolloutWriter
	if rw := p.cfg.Rollout; rw != nil {
		directorRolloutWriter = rw
		defer func() {
			if directorRolloutWriter != nil {
				directorRolloutWriter.Close()
			}
		}()
	}

	// journal 是这一轮所有落盘动作的唯一出口：消息、压缩快照、终止事件。
	//
	// 兜底 defer 必须注册在**任何 return 之前**（这里是能选的最早点：writer 一建好就登记），
	// 否则注册点之前的 return 依旧绕过它 —— 与子 Agent 侧 executor.go 的单一 defer 收口对齐。
	// 提到 Prompts 之前的现成收益：装配期失败（拿不到 system prompt）以前一条终止事件都不写，
	// rollout 看起来像"被切断"，而不是"根本没跑起来"。
	// 上面那个 rollout Close 是本函数第一个 defer，LIFO 保证兜底先写、再关文件。
	journal := directorJournal{ctx: ctx, p: p, rw: directorRolloutWriter}
	defer journal.abortUnclaimed()
	writeComplete := func(stopReason string) { journal.complete(stopReason) }
	writeAborted := func(reason, stopReason string) { journal.aborted(reason, stopReason) }
	writeCompacted := func(payload memory.CompactedPayload) {
		journal.compacted(payload)
	}

	if p.cfg.Journal != nil {
		if entry, added := p.cfg.Journal.AddUserInput(in.Input, 0); added {
			if p.cfg.Publisher != nil {
				_ = p.cfg.Publisher.Publish("thinklink_entry", map[string]interface{}{
					"id":        entry.ID,
					"kind":      entry.Kind.String(),
					"agent":     "Director",
					"content":   entry.Content,
					"timestamp": entry.Timestamp.Format(time.RFC3339Nano),
					"step":      entry.Step,
				}, "director")
			}
			if directorRolloutWriter != nil && directorRolloutWriter.Enabled() {
				_ = directorRolloutWriter.WriteEventMsg(memory.EventMsg{
					Type:       "thinklink_entry",
					Kind:       entry.Kind.String(),
					Text:       entry.Content,
					StepNumber: entry.Step,
				})
			}
		}
	}

	seedHumanInput(in.Mem, in.Input)

	var messages []llm.Message

	systemPrompt, err := p.cfg.Prompts(ctx, PromptInput{
		Input: in.Input,
	})
	if err != nil {
		return PlanResult{}, err
	}

	messages = append(messages, llm.Message{
		Role:    llm.RoleSystem,
		Content: systemPrompt,
	})

	if in.Mem != nil {
		for _, m := range in.Mem.GetMessages() {
			if m.Type == memory.MessageTypeSystem {
				continue
			}
			if m.IsSubAgent {
				continue
			}
			messages = append(messages, memory.ConvertMemoryMessageToLLMSMessage(m))
		}
	} else {
		messages = append(messages, llm.Message{
			Role:    llm.RoleUser,
			Content: in.Input,
		})
	}

	// 恢复的收尾（§4.3 / D6）：把重放结果作为**原 call_id 的第二条** tool output 追加。
	// 取消那一刻 Director 已经把 "Error: context canceled" 记进了 memory 与 rollout；
	// reader 与 LLM 侧都是 last-wins，所以这条真实结果会把它顶掉 ——
	// 模型看到的是"这次委派成功了"，它完全不需要知道中间停过。
	// 不调 LLM，所以恢复本身是确定性的、零 token 成本的。
	if res := in.PendingResumption; res != nil && res.DelegationID != "" {
		if in.Mem != nil {
			in.Mem.AddToolMessage(res.Result, res.DelegationID)
		}
		messages = append(messages, llm.Message{
			Role:       llm.RoleTool,
			Content:    res.Result,
			ToolCallID: res.DelegationID,
			ToolName:   res.ToolName,
		})
	}

	if p.cfg.Publisher != nil {
		_ = p.cfg.Publisher.Publish("model_info", map[string]interface{}{
			"model": p.cfg.LLM.Model(),
			"agent": "director",
		}, "director")
	}

	initialMsgCount := len(messages)
	for i := 0; i < initialMsgCount; i++ {
		journal.writeMessage(messages[i])
	}
	// 会话启动的有效配置快照（必须落在 session_meta 之后：写 session_meta 的那次 writeMessage 已经完成）。
	journal.writeCompressionConfig()

	// 一步之内的三段职责按文件切分：LLM 调用与响应记账在 planner_llm.go，
	// 收尾判定与委派编排在 planner_delegate.go。它们共用下面这份状态束。
	// steering 游标以本轮的起点打底（Cursor 对 nil 邮箱返回 0）：本轮开始之前的
	// 历史指令不是新指令，不许在本轮被当成转向注入。
	step := &plannerStep{
		ctx: ctx, mem: in.Mem, journal: &journal, rollout: directorRolloutWriter,
		messages: &messages, writeComplete: writeComplete,
		writeAborted: writeAborted, writeCompacted: writeCompacted,
		steerCursor: steering.From(ctx).Cursor(),
	}

	for i := 0; i < p.cfg.MaxSteps; i++ {
		// step 级信息用 span event 承载，不为每轮开 span（设计文档 §6 要点 1 + §7 #1）：
		// 挂在上面那个 root invoke_agent span 上。遥测 off 时 From 返回 nil，跳过。
		if s := telemetry.From(ctx); s != nil {
			s.AddEvent("step", map[string]any{"step": i})
		}
		// 暂停闸门（A 层）与子 Agent 用同一个：ctx 不取消，停在 step 边界，
		// 放开后原地继续。p.state.Step 不推进 —— 这一步根本没跑过，
		// 推进会让恢复侧的游标多算一步。
		if perr := pause.From(ctx).Wait(ctx); perr != nil {
			writeAborted(perr.Error(), memory.StopKindPaused)
			return PlanResult{Steps: p.state.Step, StopReason: memory.StopKindPaused}, perr
		}

		p.state.Step = i + 1

		// 实时 steering：把上一个 step 期间到达的转向指令注入本步上下文（与强制委派
		// 提醒同一条路：只进 messages 与 journal，不写 ConversationMemory）。与闸门同一个
		// 边界、排在熔断之前：停在闸门上等的那段时间里用户提交的指令，放开后的这一步必须先看到。
		p.injectSteering(step)

		if p.cfg.Recovery != nil && p.cfg.Recovery.IsCircuitBreakerOpen() {
			slog.ErrorContext(ctx, "Circuit breaker open, too many consecutive LLM failures", "step", i)
			writeAborted("circuit breaker open", memory.StopKindCircuitBreakerOpen)
			return PlanResult{Steps: p.state.Step, StopReason: "circuit_breaker_open"},
				fmt.Errorf("circuit breaker open: LLM calls blocked")
		}

		// 重试、事件发布、计量刷新与压缩都在 planner_llm.go。aborted 表示取消打断的是重试
		// 等待：终止事件已按 cancelled 写好，这里只负责出口（与 llm_error 不是同一个停点）。
		resp, llmErr, aborted, steered := p.callLLMWithRetry(step, i)
		if aborted {
			return PlanResult{Steps: p.state.Step, StopReason: "cancelled"}, ctx.Err()
		}
		// 生成途中被用户转向打断：这一轮没有响应可记账（不是失败、也不是终止）。
		// 回到循环顶部 —— 暂停闸门与 injectSteering 都在那里，转向指令会以一条 user
		// 消息进上下文，然后重新调 LLM。
		if steered {
			continue
		}

		if llmErr != nil {
			slog.ErrorContext(ctx, "DirectorAgent LLM error after all retries",
				"error", llmErr, "step", i)
			writeAborted(llmErr.Error(), StopKindOf(llmErr, ctx))
			return PlanResult{Steps: p.state.Step, StopReason: "llm_error"}, llmErr
		}

		choice, choiceErr := resp.FirstChoice()
		if choiceErr != nil {
			writeAborted(choiceErr.Error(), StopKindOf(choiceErr, ctx))
			return PlanResult{Steps: p.state.Step, StopReason: "llm_error"}, choiceErr
		}
		assistantMsg := choice.AssistantMessage()

		// token/rollout/事件/memory/thinklink 的记账（planner_llm.go）
		p.accountAssistantResponse(step, i, resp, choice, assistantMsg)

		// 未委派提醒、纯文本收尾与 tool_calls 编排（planner_delegate.go）：
		// finished 时终止事件已由它认领，主循环直接出口。
		if result, err, finished := p.finishStepOrDelegate(step, i, choice, assistantMsg); finished {
			return result, err
		}
	}

	writeAborted("DirectorAgent exceeded max steps", memory.StopKindMaxSteps)
	return PlanResult{Steps: p.state.Step, StopReason: "max_steps"}, fmt.Errorf("DirectorAgent exceeded max steps")
}
