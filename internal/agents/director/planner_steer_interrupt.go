// planner_steer_interrupt.go — "生成途中收到 steering 就中断本次生成"的 Director 侧。
//
// 上一批的 steering 注入点在 step 边界与收尾判定之前：它只在**一步走完之后**才看邮箱。
// 可模型一次生成可能持续几十秒（长回答 / 长思考 / 长工具参数），用户在这段时间里插的
// 转向指令要等这一整段说完才生效 —— 那半段被推翻的正文既白烧 token，又会先一步被
// 记成 ai_response 冲进 transcript。
//
// 这里把判据前移到**流式回调**上：llm.StreamHandler 每收到一个 chunk 就问一次邮箱，
// 游标之后有新指令就返回 steering.ErrInterrupt，引擎当场 return nil, err 放弃本次生成
// （契约见 llm.StreamHandler：返回 error 直接中止；OpenAI 与 Anthropic 两侧都按这个契约
// 冒泡）。主循环收到这个错误后不重试、不记熔断失败，直接回到循环顶部 —— 那里的
// injectSteering 会把指令注入成一条 user 消息，然后重新调 LLM。
//
// 两处刻意的形状：
//   - opts.StreamHandler **无条件**赋值（不只是 Publisher 非 nil 时）：中断判据靠的是
//     回调被调用，与事件发布无关；publisher 为 nil 时"能不能中断"不该变成另一种行为。
//   - 中断那次调用不发 ai_stream_end 而发 ai_stream_discard：前者语义是"这段生成定稿"，
//     TUI 会让半截条目一直留在 transcript 里；后者让 TUI 把那条半截条目整条丢掉。

package director

import (
	"context"
	"log/slog"
	"time"

	"yagent/internal/llm"
	"yagent/internal/steering"
)

// steerStreamHandler 返回这一步的流式回调。
//
// 邮箱与游标在这里各取一次快照：回调在引擎的读循环里被调用，而游标只在主循环线程里
// 推进（plannerStep.steerCursor）。回调里**不读** step.steerCursor 字段 —— 读字段等于
// 把"两个 goroutine 之间没有写"这件事押在引擎的实现细节上。
//
// 没有邮箱（单测 / 非交互路径）时 mb 为 nil，Pending 对 nil receiver 返回 0，于是这条
// 路径退化成"只发 ai_chunk"的原样行为。
func (p *Planner) steerStreamHandler(step *plannerStep) llm.StreamHandler {
	mb := steering.From(step.ctx)
	cursor := step.steerCursor
	return func(_ context.Context, chunk []byte) error {
		if mb.Pending(cursor) > 0 {
			return steering.ErrInterrupt
		}
		if len(chunk) > 0 && p.cfg.Publisher != nil {
			_ = p.cfg.Publisher.Publish("ai_chunk", map[string]interface{}{
				"content": string(chunk),
				"agent":   "director",
			}, "director")
		}
		return nil
	}
}

// interruptedBySteering 收口"生成途中被用户转向打断"的那次 LLM 调用。
//
// 与正常返回刻意不同的四件事：
//   - 不发 ai_stream_end，改发 ai_stream_discard（content 带 agent 槽位信息，TUI 据此
//     算出与 ai_stream_start 同一个 slotKey 并整条丢弃那条半截流式条目）；
//   - 不记 RecordLLMFailure：转向不是失败，一次用户插话不该把熔断器推开；但熔断的
//     "查询 → 调用 → 回报"配对必须维持（本包硬约束 11），所以照记一次成功；
//   - 不记 RecordLLMDuration：那是"一次成功生成花了多久"的账，被放弃的半段不算；
//   - 仍发 llm_call_end（带时长）：llm_call_start 那行在 TUI 里靠它收尾，漏了就是永远
//     转圈；时长是用户真实等过的时间，照实填。
func (p *Planner) interruptedBySteering(i int, llmErr error, elapsed time.Duration) {
	if p.cfg.Recovery != nil {
		p.cfg.Recovery.RecordLLMSuccess()
	}
	if p.cfg.Publisher != nil {
		_ = p.cfg.Publisher.Publish("ai_stream_discard", map[string]interface{}{
			"agent": "director",
		}, "director")
		_ = p.cfg.Publisher.PublishWithMetadata("llm_call_end", "", "director", map[string]interface{}{
			"model":            p.cfg.LLM.Model(),
			"agent":            "director",
			"duration_seconds": elapsed.Seconds(),
		})
	}
	slog.Debug("DirectorAgent generation interrupted by steering", "step", i, "error", llmErr)
}
