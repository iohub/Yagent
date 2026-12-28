package director

import (
	"context"
	"fmt"
	"log/slog"

	"yagent/internal/compression"
	"yagent/internal/llm"
	"yagent/internal/memory"
)

// compressionAudit 是一次压缩的"记账口径"：模型名、阈值解析结果、入口计量快照，
// 以及写 compacted 快照的回调。
//
// 抽出来的理由：三档压缩与"provider 报上下文超长"的兜底路径（planner_provider_error.go）
// 必须用**同一份**口径记账，否则事后翻 rollout 会看到两套不一致的 model/threshold/prefix；
// 诊断字段一律取动手**之前**的快照 —— 压缩之后列表已经换了一份，量到的是残值。
type compressionAudit struct {
	modelName     string
	info          compression.ThresholdInfo
	prefixAtEntry compression.Prefix
	// estAtEntry 是入口那一刻的本地估算（<0 = 还没算过：惰性求值，没有压缩发生时一次都不扫）。
	estAtEntry int
	estimate   func() int
	compact    func(memory.CompactedPayload)
}

// entryEstimate 返回入口估算，第一次调用时求值并钉住。
//
// 必须钉住的原因：第一档是**就地**截断（改写 messages 的元素），等第二档触发时再扫全量
// 只会量到被截短的列表（provider/估算 会算出几千倍的假 bias）。
func (a *compressionAudit) entryEstimate() int {
	if a.estAtEntry < 0 {
		a.estAtEntry = a.estimate()
	}
	return a.estAtEntry
}

// pinEstimate 钉住入口估算：第一档真的截断时用 compStats.OriginalTokens，
// 那是截断前算好的那个数，不必再扫一遍。
func (a *compressionAudit) pinEstimate(tokens int) { a.estAtEntry = tokens }

// payload 组装一条 compacted 快照。reason 区分触发判据（threshold / provider_error），
// threshold 记该档的阈值（第一档 soft，第二档 hard）。
func (a *compressionAudit) payload(kind, summary, reason string, before, after, saved, threshold int) memory.CompactedPayload {
	d := compression.DiagFor(a.prefixAtEntry, a.entryEstimate())
	return memory.CompactedPayload{
		Summary:         summary,
		TokensBefore:    before,
		TokensAfter:     after,
		Kind:            kind,
		SavedTokens:     saved,
		Reason:          reason,
		Threshold:       threshold,
		Model:           a.modelName,
		ContextWindow:   a.info.Window,
		PrefixTokens:    d.PrefixTokens,
		EstimatedTokens: d.EstimatedTokens,
		Bias:            d.Bias,
	}
}

// newCompressionAudit 取"动手之前"的记账口径：模型名、软/硬阈值（唯一解析点）、
// provider 计量快照与惰性的本地估算。
//
// estimate 由调用方给闭包（而不是在这里扫 messages 参数）：闭包要捕获调用方那个
// messages 变量，第一档就地截断后它才是"当前列表"的估算口径。
func (p *Planner) newCompressionAudit(measured compression.Prefix,
	compact func(memory.CompactedPayload), estimate func() int) *compressionAudit {
	var modelName string
	if p.cfg.LLM != nil {
		modelName = p.cfg.LLM.Model()
	}
	return &compressionAudit{
		modelName:     modelName,
		info:          compression.ResolveThresholdInfo(modelName, p.cfg.Compression.Threshold),
		prefixAtEntry: measured,
		estAtEntry:    -1,
		estimate:      estimate,
		compact:       compact,
	}
}

// applyContextCompression 是 Director 侧的三档压缩：规则截断 → 紧急摘要 → 终极重建。
// 它从 Planner.Run 的循环里搬出来（planner_run.go 的 PENDING 行数债务就是这段），
// 判据统一走 compression.OverThreshold —— 原来同样的比较在两个循环里抄了四份。
//
// measured（provider 计量口径）既要传进来也要传回去：第二、三档会把消息列表整段重写，
// 那时旧基数已经不属于任何一条消息，必须作废，否则同一步里紧跟着的下一档判定会拿着
// 一个不存在的规模做决定（docs/compression-trigger-design.md §5.3 的生命周期表）。
func (p *Planner) applyContextCompression(ctx context.Context, messages []llm.Message,
	measured compression.Prefix, mem *memory.ConversationMemory,
	compact func(memory.CompactedPayload)) ([]llm.Message, compression.Prefix) {
	if !p.cfg.Compression.Enabled {
		return messages, measured
	}

	// 软/硬两级阈值（唯一解析点）：第一档规则截断看 soft，第二/三档（emergency/ultimate）看 hard。
	// 目录窗口只是上限 —— 旧口径在未配阈值时直接拿目录值（1M 窗口 → 750k），因此永不触发。
	audit := p.newCompressionAudit(measured, compact, func() int { return compression.EstimateMessagesTokens(messages) })
	soft, hard := audit.info.Soft, audit.info.Hard
	keepTokens := p.cfg.Compression.KeepTokens
	if keepTokens <= 0 {
		keepTokens = compression.DefaultToolResultKeepTokens
	}
	var compStats *compression.ContextCompressionStats
	messages, compStats = compression.TruncateToolResultsToBudget(messages, measured, soft, keepTokens)
	if compStats != nil && compStats.TruncatedCount > 0 {
		audit.pinEstimate(compStats.OriginalTokens) // 第一档已就地改写 messages：钉住动手前的估算
	}
	if compStats != nil && compStats.TruncatedCount > 0 && p.cfg.Publisher != nil {
		truncatedTools := make([]map[string]interface{}, len(compStats.TruncatedTools))
		for ti, tool := range compStats.TruncatedTools {
			truncatedTools[ti] = map[string]interface{}{
				"tool_name":       tool.ToolName,
				"original_tokens": tool.OriginalTokens,
				"kept_tokens":     tool.KeptTokens,
				"omitted_tokens":  tool.OmittedTokens,
			}
		}
		_ = p.cfg.Publisher.Publish("context_compressed", map[string]interface{}{
			"original_tokens":   compStats.OriginalTokens,
			"compressed_tokens": compStats.CompressedTokens,
			"saved_tokens":      compStats.SavedTokens,
			"saved_percent":     compStats.SavedPercent,
			"truncated_count":   compStats.TruncatedCount,
			"truncated_tools":   truncatedTools,
		}, "director")
		slog.Debug("context compression applied",
			"original_tokens", compStats.OriginalTokens,
			"compressed_tokens", compStats.CompressedTokens,
			"saved_tokens", compStats.SavedTokens,
			"saved_percent", compStats.SavedPercent,
			"truncated_count", compStats.TruncatedCount)
		audit.compact(audit.payload(memory.CompactionKindRule, fmt.Sprintf(
			"tool-result truncation: %d results compacted, saved %d tokens (%d → %d)",
			compStats.TruncatedCount, compStats.SavedTokens,
			compStats.OriginalTokens, compStats.CompressedTokens),
			memory.CompactionReasonThreshold,
			compStats.OriginalTokens, compStats.CompressedTokens, compStats.SavedTokens, soft))
	}

	if compression.OverThreshold(messages, measured, hard) {
		audit.entryEstimate() // 重写前钉住估算（第一档没截断时列表仍是入口那一份）
		messages, measured, _ = p.emergencyCompress(ctx, messages, hard, mem, audit, memory.CompactionReasonThreshold)
	}

	if p.cfg.Compression.UltimateEnabled && p.cfg.Journal != nil && compression.OverThreshold(messages, measured, hard) {
		audit.entryEstimate() // 同上：第二档没触发时列表还是入口那一份
		newMessages, ultStats := p.cfg.Compressor.ApplyUltimate(messages, hard, mem, p.cfg.Compression.UltimateKeepPlans)
		messages = newMessages
		measured = compression.Prefix{} // 同 emergency：列表被重建
		if p.cfg.Publisher != nil && ultStats != nil {
			_ = p.cfg.Publisher.Publish("context_ultimate_compressed", map[string]interface{}{
				"original_tokens":   ultStats.OriginalTokens,
				"compressed_tokens": ultStats.CompressedTokens,
				"saved_tokens":      ultStats.SavedTokens,
				"total_plans":       ultStats.TotalPlans,
				"kept_plans":        ultStats.KeptPlans,
				"user_inputs":       ultStats.UserInputs,
				"truncated":         ultStats.Truncated,
				"detail":            "终极压缩(ultimate compression)已触发,上下文已重置为用户原始输入 + Thought & Plan 块",
			}, "director")
			audit.compact(audit.payload(memory.CompactionKindUltimate, fmt.Sprintf(
				"ultimate compression: context rebuilt from %d user inputs + %d/%d Thought & Plan blocks, saved %d tokens (%d → %d)",
				ultStats.UserInputs, ultStats.KeptPlans, ultStats.TotalPlans,
				ultStats.SavedTokens, ultStats.OriginalTokens, ultStats.CompressedTokens),
				memory.CompactionReasonThreshold,
				ultStats.OriginalTokens, ultStats.CompressedTokens, ultStats.SavedTokens, hard))
		}
	}

	return messages, measured
}

// emergencyCompress 执行第二档（紧急摘要）并统一记账：发布 context_emergency_compressed、
// 记一条 slog.Warn、写 compacted 快照，返回重写后的消息列表与**作废后的**计量。
//
// 阈值路径（applyContextCompression）与"provider 报上下文超长"的兜底路径
// （planner_provider_error.go）共用这一份实现与同一份记账代码 —— 两条路径唯一的差别是
// compacted 快照的 reason（threshold / provider_error）。列表被整段重写，上一步的 provider
// 计量已经不属于任何一条消息，所以返回的 measured 一律是零值
// （docs/compression-trigger-design.md §5.3 的生命周期表）。
//
// 摘要 LLM 自己失败时 compression 侧不会报错，而是静默降级成截断拼接（只把
// stats.SummarizedByLLM 置 false）：阈值路径接受这个降级，兜底路径不接受 ——
// 判定在 emergencySummaryFailed，由调用方决定。
func (p *Planner) emergencyCompress(ctx context.Context, messages []llm.Message, hard int,
	mem *memory.ConversationMemory, audit *compressionAudit, reason string,
) ([]llm.Message, compression.Prefix, *compression.EmergencyCompressionStats) {
	newMessages, emergencyStats := p.cfg.Compressor.ApplyEmergency(ctx, messages, hard, mem)
	if emergencyStats == nil {
		return newMessages, compression.Prefix{}, nil
	}
	if p.cfg.Publisher != nil {
		_ = p.cfg.Publisher.Publish("context_emergency_compressed", map[string]interface{}{
			"original_tokens":   emergencyStats.OriginalTokens,
			"compressed_tokens": emergencyStats.CompressedTokens,
			"saved_tokens":      emergencyStats.SavedTokens,
			"extracted_blocks":  emergencyStats.ExtractedBlocks,
			"summarized_blocks": emergencyStats.SummarizedBlocks,
			"kept_blocks":       emergencyStats.KeptBlocks,
			"summarized_by_llm": emergencyStats.SummarizedByLLM,
		}, "director")
	}
	slog.Warn("emergency context compression applied",
		"original_tokens", emergencyStats.OriginalTokens,
		"compressed_tokens", emergencyStats.CompressedTokens,
		"extracted_blocks", emergencyStats.ExtractedBlocks,
		"kept_blocks", emergencyStats.KeptBlocks,
		"summarized_by_llm", emergencyStats.SummarizedByLLM,
		"reason", reason)
	audit.compact(audit.payload(memory.CompactionKindEmergency, fmt.Sprintf(
		"emergency compression: %d blocks extracted, %d summarized, %d kept, saved %d tokens (%d → %d)",
		emergencyStats.ExtractedBlocks, emergencyStats.SummarizedBlocks,
		emergencyStats.KeptBlocks, emergencyStats.SavedTokens,
		emergencyStats.OriginalTokens, emergencyStats.CompressedTokens),
		reason,
		emergencyStats.OriginalTokens, emergencyStats.CompressedTokens, emergencyStats.SavedTokens, hard))
	return newMessages, compression.Prefix{}, emergencyStats
}

// emergencySummaryFailed 判定"紧急压缩的 LLM 摘要自己报错了"。
//
// compression 侧在 summarizeBlocksWithLLM 失败时不报错，而是静默降级成截断拼接，
// 只把 SummarizedByLLM 置 false；但 SummarizedByLLM=false 也可能只是"块数 ≤ keepLastN、
// 根本没试过摘要"（那时 SummarizedBlocks==0）—— 两个条件一起看才是"试过、失败了"。
// 兜底路径靠它决定要不要立刻终止（见 planner_provider_error.go）。
func emergencySummaryFailed(stats *compression.EmergencyCompressionStats) bool {
	return stats != nil && stats.SummarizedBlocks > 0 && !stats.SummarizedByLLM
}
