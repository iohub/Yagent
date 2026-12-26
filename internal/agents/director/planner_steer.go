// planner_steer.go — 实时 steering 的注入点。
//
// 用户在 Agent 运行中提交的转向指令挂在任务 ctx 的 steering.Mailbox 上（internal/steering，
// 与暂停闸门同挂在 http.NewTaskContext）。注入只有这一处实现，两个调用点：
//   - 主循环的 step 边界（planner_run.go，暂停闸门之后、熔断检查之前）：上一个 step 期间
//     到达的指令，在这一步的 LLM 调用之前进上下文。
//   - 收尾判定之前（planner_delegate.go，无 tool_calls 的分支开头）：用户刚说了话，模型
//     得先看到它再决定要不要收尾，否则一次 plain_text 收尾就把转向指令吞掉了。
//
// 与「强制委派提醒」同一条路：只进 *step.messages 与 journal，**绝不写 ConversationMemory**
// （与便签索引同一个理由：那是会被压缩与重放重写的会话历史，注入文案写进去之后恢复侧会
// 把它当成用户真的说过的话）。终止记账一概不碰。
//
// 游标在 plannerStep 上（steerCursor），由 Run 开始时用 mb.Cursor() 打底：本轮开始之前
// 的历史消息不是"新指令"，不许当成本轮的转向注入。

package director

import (
	"log/slog"

	"yagent/internal/llm"
	"yagent/internal/steering"
)

// injectSteering 把 ctx 上 mailbox 里游标之后的新 steering 消息注入本步上下文。
// 返回本次注入的条数。ctx 上没有邮箱（单测、--prompt、子 Agent 自己的循环）是常态，返回 0。
func (p *Planner) injectSteering(step *plannerStep) int {
	mb := steering.From(step.ctx)
	if mb == nil {
		return 0
	}
	msgs := mb.Since(step.steerCursor)
	for _, msg := range msgs {
		step.steerCursor = msg.Seq
		userMsg := llm.Message{Role: llm.RoleUser, Content: steering.Format(msg)}
		*step.messages = append(*step.messages, userMsg)
		step.journal.writeMessage(userMsg)
		slog.Debug("DirectorAgent steering injected", "seq", msg.Seq, "source", msg.Source)
		if p.cfg.Publisher != nil {
			_ = p.cfg.Publisher.Publish("steer_injected", map[string]interface{}{
				"agent": "director",
				"text":  msg.Text,
			}, "director")
		}
	}
	return len(msgs)
}
