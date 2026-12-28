package director

// planner_provider_error.go — P0-C：provider 报"上下文超长"时的兜底压缩。
//
// 阈值体系（planner_compress.go 的三档）是**事前预防**；这里是**事后兜底**：即便阈值没拦住
// （刚追加了一条巨大 tool result 就发请求、或 provider 口径与本地估算偏差大），provider
// 已经把这一发打回来时也要能自愈 —— 强制做一次紧急摘要压缩，然后把同一发请求重发一次。
//
// 只兜底一次：整次 callLLMWithRetry 里最多触发一回（bool 由调用方持有）。第二次仍超长
// 说明压完还是装不下，按 llm_error 收尾；摘要 LLM 自己报错则立刻终止，不重放工具。

import (
	"fmt"
	"log/slog"

	"yagent/internal/compression"
	"yagent/internal/llm"
	"yagent/internal/memory"
)

// ctxExceededFallback 处理 callLLMWithRetry 的一次失败尝试（llmErr）。
//
// 返回值语义（三态，调用方按它决定下一步）：
//   - (true, nil)：已强制压缩完，调用方**立刻重发**同一发请求（不消耗重试预算、不等退避）；
//   - (false, terminalErr) 且 terminalErr != nil：兜底走不通（摘要报错）或这是第二次超长 ——
//     调用方直接以 llm_error 收尾，不再重发；
//   - (false, nil)：err 不是超长错误，调用方走原本的失败/重试流程。
//
// 这里**不看** p.cfg.Compression.Enabled、也**不看** OverThreshold：用户显式关闭的是
// "主动压缩"（阈值驱动的三档，见 config.ContextCompressionExplicitlyDisabled），而
// provider 已经把请求打回来时这一发无论如何发不出去 —— P0 方案里"显式 false 仍保留
// 超限兜底"说的就是这一次，所以这里不许被 Enabled 的早退挡住。
// 触发判据只认唯一的 llm.IsContextLengthExceeded（状态码 + 特征，不猜裸字符串）。
func (p *Planner) ctxExceededFallback(step *plannerStep, llmErr error, retried *bool) (retryNow bool, terminalErr error) {
	if !llm.IsContextLengthExceeded(llmErr) {
		return false, nil
	}
	// 兜底只触发一次：再压一次只是把同一份摘要 LLM 调用重放一遍。
	if *retried {
		return false, llmErr
	}
	if p.cfg.Compressor == nil {
		slog.Warn("context length exceeded but no compressor is configured", "error", llmErr)
		return false, llmErr
	}
	*retried = true

	// 记账口径与阈值路径同源（compressionAudit / emergencyCompress）：模型名、hard 阈值、
	// 入口计量与 compacted 快照都由它们统一产出，唯一差别是 reason = provider_error。
	messages := *step.messages
	audit := p.newCompressionAudit(step.measured, step.writeCompacted,
		func() int { return compression.EstimateMessagesTokens(messages) })
	hard := audit.info.Hard
	newMessages, measured, stats := p.emergencyCompress(step.ctx, messages, hard, step.mem, audit,
		memory.CompactionReasonProviderError)
	// 列表被整段重写：measured 作废（emergencyCompress 返回零值），与阈值路径同一套处理。
	*step.messages, step.measured = newMessages, measured

	if emergencySummaryFailed(stats) {
		// 摘要 LLM 自己报错：compression 侧只是静默降级成截断拼接，但兜底路径不能带着
		// 一份没被总结过的上下文把同一发请求再发一遍。立刻终止：不重放工具、不第二次兜底。
		summaryErr := fmt.Errorf("emergency compression summary failed after context length error (hard=%d): %w", hard, llmErr)
		slog.Error("context length fallback aborted: emergency summary failed",
			"hard", hard, "error", llmErr)
		return false, summaryErr
	}
	slog.Warn("context length fallback: forced emergency compression applied, retrying once",
		"hard", hard, "messages_after", len(newMessages))
	return true, nil
}
