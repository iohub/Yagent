package agents

// executor_steer.go — 子 Agent 循环的实时 steering 注入点。
//
// 用户在任务运行中提交的转向指令挂在任务 ctx 的 steering.Mailbox 上（internal/steering，
// 与暂停闸门同挂在 http.NewTaskContext）。Director 侧的注入在
// director/planner_steer.go；这里是子 Agent 自己那条循环的对应实现 —— 委派执行期间
// Director 正卡在 delegate_* 那次工具调用里，它的 step 边界不会到来，只有子 Agent 的
// 循环在转。同一条指令必须在这里也能落地，否则「运行中转向」在委派期间等于没发生。
//
// 形状与 Director 侧一致（游标 + Since + Format），差别只有坐标：executor 没有
// ConversationMemory，它的会话是 messages 与 history 两个局部切片 + writeRollout。
// 所以注入只同步这三处，**不写 ConversationMemory**（没有可写的），也不碰
// stopKind / 终止记账 / checkpoint（硬约束 12：检查点只在 deferred 终止块写一条）。
//
// 游标用 mb.Cursor() 打底：本轮开始之前的历史消息不是"新指令"。

import (
	"context"
	"log/slog"

	"yagent/internal/llm"
	"yagent/internal/steering"
)

// agentSteering 把一个子 Agent 循环的 steering 注入状态绑在一起。
//
// messages 与 history 只持指针、绝不缓存底层数组：压缩（emergency / ultimate）会整段
// 重建这两个切片并原地赋值，缓存下来的旧数组会让后续注入落进一个没人再读的副本。
type agentSteering struct {
	cfg      *ExecutorConfig
	mailbox  *steering.Mailbox
	cursor   int64
	messages *[]llm.Message
	history  *[]llm.Message
	rollout  func(llm.Message)
}

// newAgentSteering 用邮箱当前游标打底建注入器。
// ctx 上没有邮箱（单测、--prompt、非交互路径）是常态：mailbox 为 nil，inject 恒返回 0。
func newAgentSteering(ctx context.Context, cfg *ExecutorConfig, messages, history *[]llm.Message, writeRollout func(llm.Message)) *agentSteering {
	mb := steering.From(ctx)
	return &agentSteering{
		cfg:      cfg,
		mailbox:  mb,
		cursor:   mb.Cursor(),
		messages: messages,
		history:  history,
		rollout:  writeRollout,
	}
}

// inject 把游标之后的新 steering 消息各注入成一条 user 消息（messages + history +
// rollout 三处同步），返回本次注入的条数。
//
// 两个调用点：循环顶部（上一个 step 期间到达的指令，在这一次 LLM 调用之前进上下文）、
// 无 tool_calls 分支开头（用户刚说了话，模型得先看到它再决定要不要收尾）。同一个游标
// 重复调用是幂等的：第一次就把游标推到了最后一条，后面再调 Since 返回空。
func (s *agentSteering) inject(stepNumber int) int {
	if s == nil || s.mailbox == nil {
		return 0
	}
	msgs := s.mailbox.Since(s.cursor)
	for _, sm := range msgs {
		s.cursor = sm.Seq
		userMsg := llm.Message{Role: llm.RoleUser, Content: steering.Format(sm)}
		*s.messages = append(*s.messages, userMsg)
		*s.history = append(*s.history, userMsg)
		if s.rollout != nil {
			s.rollout(userMsg)
		}
		slog.Debug("AgentExecutor steering injected",
			"agent", s.cfg.AgentName, "step", stepNumber, "seq", sm.Seq, "source", sm.Source)
		if s.cfg.Publisher != nil {
			_ = s.cfg.Publisher.Publish("steer_injected", map[string]interface{}{
				"agent": s.cfg.AgentName,
				"text":  sm.Text,
			}, s.cfg.AgentName)
		}
	}
	return len(msgs)
}

// streamHandler 返回这一步的流式回调：**先问邮箱、再发 chunk**。
//
// 每收到一个 chunk 就问一次"游标之后还有没有新指令"，有就返回 steering.ErrInterrupt ——
// 引擎当场 return nil, err 放弃本次生成（不改上限：让那半段被推翻的正文说完只是白烧
// token，而且它会先一步落成 ai_response 冲进 transcript）。外层循环看到这个错误不重试，
// 直接回到顶部让 inject 把指令放进上下文再重调。
//
// 邮箱与游标在这里各取一次快照：回调在引擎的读循环里被调，而 cursor 只在外层循环里
// 推进（inject）。回调里**不读** s.cursor 字段。
//
// 没有邮箱（单测 / --prompt）时 s.mailbox 为 nil，Pending 对 nil receiver 返回 0，
// 这条路径于是退化成"只发 ai_chunk"的原样行为。
func (s *agentSteering) streamHandler() llm.StreamHandler {
	if s == nil {
		return nil
	}
	mb := s.mailbox
	cursor := s.cursor
	return func(_ context.Context, chunk []byte) error {
		if mb.Pending(cursor) > 0 {
			return steering.ErrInterrupt
		}
		if len(chunk) > 0 && s.cfg.Publisher != nil {
			s.cfg.Publisher.Publish("ai_chunk", map[string]interface{}{
				"content": string(chunk),
				"agent":   s.cfg.AgentName,
			}, s.cfg.AgentName)
		}
		return nil
	}
}

// publishSteerInterrupt 收口"生成途中被转向打断"的那次 LLM 调用：发 ai_stream_discard
// （TUI 据此把该槽位的半截流式条目整条丢掉）与 llm_call_end（llm_call_start 那行靠它
// 收尾，漏了就是永远转圈）。**不发** ai_stream_end —— 那条的语义是"这段生成到此定稿"。
//
// 事件照旧经 cfg.Publisher 发：RunAgentLoop 开头早把 ForDelegation 绑好的作用域装进了
// cfg.Publisher，所以 TUI 算出的 slotKey 与其它事件是同一个。不碰 stopKind / 终止记账 /
// checkpoint（硬约束 12：中断不是终止）。
func publishSteerInterrupt(cfg *ExecutorConfig, model string, durationSeconds float64) {
	if cfg.Publisher == nil {
		return
	}
	cfg.Publisher.Publish("ai_stream_discard", map[string]interface{}{
		"agent": cfg.AgentName,
	}, cfg.AgentName)
	cfg.Publisher.PublishWithMetadata("llm_call_end", "", cfg.AgentName, map[string]interface{}{
		"model":            model,
		"agent":            cfg.AgentName,
		"duration_seconds": durationSeconds,
	})
}
