// planner_delegate.go — 一步之内的收尾判定与委派编排。
//
// 原本是 planner_run.go 主循环末尾那两段（404-527）：没有 tool_calls 时决定"提醒还没委派"
// 还是"以 plain_text 收尾"，有 tool_calls 时按 toolbatch 的分段执行并逐条落账。
// 搬迁逐字，包括几条容易看丢的语义：
//   - 强制委派提醒是"配额 3 + 两条文案"，注入的是本步 messages 与 rollout，绝不写进
//     ConversationMemory（与便签索引同一条理由，见 AGENTS.md 硬约束 3/12）；配额用尽走
//     plain_text 正常返回，写成 error 会让上层把一次已经写完的回答当成失败重做。
//   - 是否收尾只认 exitpolicy.Terminate（本文件是 Director 侧唯一的调用点）：把判据内联回
//     循环就是第二份实现，闸门 TestTerminationDecisionIsNotInlinedInLoops 扫的是本文件。
//   - exec 闭包自己 recover 并把 failed 置 true：toolbatch 的 guardedExec 只能把 panic 折成
//     T 的零值，而零值回执恰好满足收尾判据，会把一次崩溃冒领成"任务完成"。
//   - toolbatch.Run 的分段顺序就是"写类元素执行窗口内没有任何只读元素在飞"的断言前提。
//
// cancelled 与 agent_exit 两条 return 的 StopReason 字符串是恢复侧读的值，不许与
// llm_error / max_steps 合并成同一个出口。

package director

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"yagent/internal/agents/exitpolicy"
	"yagent/internal/agents/toolbatch"
	"yagent/internal/agents/toolresult"
	"yagent/internal/artifact"
	"yagent/internal/llm"
	"yagent/internal/memory"
)

// toolResultGate 是 Director 侧的写入预算闸门。判据（预算、受保护工具、落盘失败不截）
// 全在 toolresult 包里，这里只填 Director 的两个坐标：Agent 名进 artifact 元信息，
// ProjectID 必须与 read_artifact 同源，否则截断文本里的 ref 在取回时是 "artifact not found"。
//
// PtcHint 刻意不置位（零值 false）：那行"改用 ptc_run"建议的门控是"画像 ∈ {coding,repo}
// 且工具面上真有 ptc_run"，而 Director 的画像名就是 "director"，从来不在那张表里
// （见 agents.ptcGuidanceAgents）—— 而且 director.ToolRunner 只暴露 Specs/Call，本包
// 拿不到 Surface，也无法自行验证工具面。子 Agent 那侧的截断走 agents.newToolResultGate，
// 它按自己的画像与工具面置位 —— 真正会被只读证据截断卡住的正是那一侧。
func (p *Planner) toolResultGate() toolresult.Gate {
	return toolresult.Gate{
		MaxTokens: p.cfg.ToolResultMaxTokens,
		Agent:     "director",
		ProjectID: p.cfg.ProjectID,
		Store:     artifact.DefaultStore(),
	}
}

// plannerToolOutcome 是一次 tool_call 的执行回执（原本是 Run 里的局部类型）。
type plannerToolOutcome struct {
	result    string
	cancelled bool
	failed    bool // 这次工具执行报错了；失败那次的 agent_exit 不许冒领收尾（判据在 exitpolicy）
}

// finishStepOrDelegate 处理"模型这一句回复"之后的全部去向。
//
// 第三个返回值为 true 时 Run 必须立刻 return 前两个值 —— 终止事件（task_complete /
// turn_aborted）已由本函数认领，主循环不许再补写第二条。为 false 表示这一步跑完、
// 继续下一步（原本循环里那个 continue）。
func (p *Planner) finishStepOrDelegate(step *plannerStep, i int, choice llm.Choice, assistantMsg llm.Message) (PlanResult, error, bool) {
	if len(choice.ToolCalls) == 0 {
		// 实时 steering：这期间来了新指令，就注入并继续下一步，而不是收尾/提醒。
		// 用户刚说了话，模型得先看到它再决定要不要收尾 —— 否则一次 plain_text 收尾
		// 就把转向指令吞掉了（它只进 messages，下一条人类消息之前都不会被看见）。
		if p.injectSteering(step) > 0 {
			return PlanResult{}, nil, false
		}
		if !p.state.HasDelegated && p.state.NonDelegationPrompts < MaxNonDelegationPrompts {
			p.state.NonDelegationPrompts++
			var forceMsg string
			if p.state.NonDelegationPrompts == 1 {
				forceMsg = "You must delegate an agent to complete the task. Do not reply with plain text — call a delegate_* tool now."
			} else {
				forceMsg = "You still have not delegated any agent. You MUST call a delegate_* tool to complete the task before responding."
			}
			userMsg := llm.Message{Role: llm.RoleUser, Content: forceMsg}
			*step.messages = append(*step.messages, userMsg)
			step.journal.writeMessage(userMsg)
			slog.Debug("DirectorAgent force delegation via user message", "step", i, "prompt_count", p.state.NonDelegationPrompts)
			return PlanResult{}, nil, false
		}
		step.writeComplete(memory.StopKindPlainText)
		return PlanResult{Text: assistantMsg.Content, Steps: p.state.Step, StopReason: "plain_text"}, nil, true
	}

	maxParallel := p.cfg.MaxParallelReadOnlyTools
	toolCalls := choice.ToolCalls
	plan := toolbatch.Plan(len(toolCalls), func(i int) bool {
		if p.cfg.IsParallelizableTool == nil {
			return false
		}
		return p.cfg.IsParallelizableTool(toolCalls[i].Function.Name)
	})

	// 具名返回 + 自己 recover：toolbatch 的 guardedExec 只能把 panic 折成 T 的**零值**
	// （result=""、failed=false），而零值回执会满足下面 exitpolicy 的收尾判据、把一次
	// 崩溃冒领成"任务完成"。泛型签名 Run[T any] 决定了那一层无法给任意 T 的 failed
	// 赋值，所以这道防线只能在业务 exec 闭包里建（与 executor.go 的并行闭包同形）。
	execPlannerToolCall := func(callCtx context.Context, i int) (out plannerToolOutcome) {
		defer func() {
			if r := recover(); r != nil {
				out = plannerToolOutcome{result: fmt.Sprintf("Error: panic: %v", r), failed: true}
			}
		}()
		tc := toolCalls[i]

		if p.cfg.Publisher != nil {
			_ = p.cfg.Publisher.Publish("tool_call_start", map[string]interface{}{
				"tool_name":    tc.Function.Name,
				"arguments":    tc.Function.Arguments,
				"tool_call_id": tc.ID,
			}, "director")
		}
		if callCtx.Err() != nil {
			out.cancelled = true
			return out
		}

		// agent_exit 的原始参数在这里也卡一道：Director 自己的收尾载荷同样会原样进
		// 便签 / rollout。超限时**不调用**工具执行，可执行的错误文本走下面的失败回执
		// 分支 —— out.failed 让 exitpolicy 不认领这次收尾，模型下一轮看得见错误并重试。
		// 限值由门面层归一化后注入（p.cfg.MaxExitPayloadBytes）；0 = 不检查。
		if payloadErr := CheckExitPayload(tc.Function.Name, tc.Function.Arguments, p.cfg.MaxExitPayloadBytes); payloadErr != nil {
			out.result, out.failed = fmt.Sprintf("Error: %v", payloadErr), true
			return out
		}

		// 单 turn 委派次数上限（[agent] max_delegations_per_turn，判据与文案在
		// planner_delegation_budget.go）。位置必须在 Tools.Call **之前** —— 超限时连调用都不发，
		// 子 Agent 才不会被起起来；只拦 delegate_* ，非委派工具不受影响。
		// 回执走失败分支（out.failed），且**不**调 RecordDelegation：被拒的这一发不占配额。
		if budgetMsg, blocked := p.delegationBudgetRejection(tc.Function.Name); blocked {
			out.result, out.failed = budgetMsg, true
			return out
		}

		// 是否可执行由 runner 按注册表判定（未注册 → "Tool x not found"，
		// 冷工具未取回 → 回吐 schema），这里不再拿一份可能已过时的声明快照当门控。
		toolResult, err := p.cfg.Tools.Call(callCtx, tc.Function.Name, tc.Function.Arguments, tc.ID)
		out.result, out.failed = toolResult, err != nil
		if err != nil {
			errMsg := err.Error()
			if len(errMsg) > 1000 {
				errMsg = errMsg[:1000] + "... [truncated]"
			}
			if errors.Is(err, context.DeadlineExceeded) {
				out.result = fmt.Sprintf("Error: tool execution timed out after %d seconds", int(p.cfg.ToolTimeout.Seconds()))
			} else {
				out.result = fmt.Sprintf("Error: %s", errMsg)
			}
		}
		return out
	}

	commitPlannerToolCall := func(i int, out plannerToolOutcome) string {
		tc := toolCalls[i]
		if out.cancelled {
			return "cancelled"
		}
		// 残缺参数会被工具层当成裸字符串执行，回执不点名截断的话模型只看到一条陌生的参数错误。
		out.result += choice.ToolCallNote(tc)

		// 写入侧预算闸门：产物同时进下面的 Publish 事件、ConversationMemory、messages 与
		// journal（rollout）—— 只截 messages 却把原文写进 rollout 会让回放与现场分成两份。
		// 判据与子 Agent 那一侧同源（internal/agents/toolresult），不是第二份实现。
		out.result = p.toolResultGate().Apply(tc.Function.Name, tc.ID, out.result).Text

		if p.cfg.Publisher != nil {
			_ = p.cfg.Publisher.Publish("tool_call_result", map[string]interface{}{
				"tool_name":    tc.Function.Name,
				"result":       out.result,
				"tool_call_id": tc.ID,
			}, "director")
		}

		if step.mem != nil {
			step.mem.AddToolMessage(out.result, tc.ID)
		}

		toolMsg := llm.Message{Role: llm.RoleTool, Content: out.result, ToolCallID: tc.ID, ToolName: tc.Function.Name}
		*step.messages = append(*step.messages, toolMsg)
		step.journal.writeMessage(toolMsg)

		if exitpolicy.Terminate(tc.Function.Name, out.failed) {
			step.writeComplete(memory.StopKindAgentExit)
			return memory.StopKindAgentExit
		}
		return ""
	}

	for _, seg := range plan {
		stop := ""
		// 走 RunWithHooks 是因为 P1-B 要在 OnItemDone 里立刻发"某委派已完成"事件
		// （快元素不再被慢兄弟扣住）；本批只接线，OnItemDone 故意留 nil，行为等价。
		// OnCommit 仍是有序提交（原索引序、父线程单线程），所以下面的 stop 变量
		// 与"第一个收尾决定说了算"的语义不用改。
		toolbatch.RunWithHooks(step.ctx, seg, maxParallel, execPlannerToolCall,
			toolbatch.Hooks[plannerToolOutcome]{
				OnCommit: func(i int, out plannerToolOutcome) {
					if stop != "" {
						return
					}
					stop = commitPlannerToolCall(i, out)
				},
			})
		if stop == "cancelled" {
			step.writeAborted(step.ctx.Err().Error(), StopKindOf(step.ctx.Err(), step.ctx))
			return PlanResult{Steps: p.state.Step, StopReason: "cancelled"}, step.ctx.Err(), true
		}
		if stop == memory.StopKindAgentExit {
			return PlanResult{Text: "Task completed successfully", Steps: p.state.Step, StopReason: stop}, nil, true
		}
	}

	return PlanResult{}, nil, false
}
