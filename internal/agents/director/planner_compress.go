package director

import (
	"context"
	"fmt"
	"log/slog"

	"yagent/internal/compression"
	"yagent/internal/llm"
	"yagent/internal/memory"
)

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

	var modelName string
	if p.cfg.LLM != nil {
		modelName = p.cfg.LLM.Model()
	}
	// 软/硬两级阈值（唯一解析点）：第一档规则截断看 soft，第二/三档（emergency/ultimate）看 hard。
	// 目录窗口只是上限 —— 旧口径在未配阈值时直接拿目录值（1M 窗口 → 750k），因此永不触发。
	info := compression.ResolveThresholdInfo(modelName, p.cfg.Compression.Threshold)
	soft, hard := info.Soft, info.Hard
	// 诊断用的 provider 计量快照：值拷贝（四个字段），第二/三档会把 measured 作废，
	// 快照必须取在任何一档动手之前。
	prefixAtEntry := measured
	// 本地估算也要取"动手前"的值：第一档是**就地**截断（改写 messages 的元素），
	// 等第二档触发时再扫全量只会量到被截短的列表（provider/估算 会算出几千倍的假 bias）。
	// 惰性求值：没有压缩发生时一次都不算；第一档一旦真的截断，stats.OriginalTokens
	// 就是动手前算好的那个数，直接钉住，不必再扫一遍。
	estAtEntry := -1
	entryEstimate := func() int {
		if estAtEntry < 0 {
			estAtEntry = compression.EstimateMessagesTokens(messages)
		}
		return estAtEntry
	}
	payload := func(kind, summary string, before, after, saved, threshold int) memory.CompactedPayload {
		d := compression.DiagFor(prefixAtEntry, entryEstimate())
		return memory.CompactedPayload{
			Summary:         summary,
			TokensBefore:    before,
			TokensAfter:     after,
			Kind:            kind,
			SavedTokens:     saved,
			Reason:          memory.CompactionReasonThreshold,
			Threshold:       threshold,
			Model:           modelName,
			ContextWindow:   info.Window,
			PrefixTokens:    d.PrefixTokens,
			EstimatedTokens: d.EstimatedTokens,
			Bias:            d.Bias,
		}
	}
	keepTokens := p.cfg.Compression.KeepTokens
	if keepTokens <= 0 {
		keepTokens = compression.DefaultToolResultKeepTokens
	}
	var compStats *compression.ContextCompressionStats
	messages, compStats = compression.TruncateToolResultsToBudget(messages, measured, soft, keepTokens)
	if compStats != nil && compStats.TruncatedCount > 0 {
		estAtEntry = compStats.OriginalTokens // 第一档已就地改写 messages：钉住动手前的估算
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
		compact(payload(memory.CompactionKindRule, fmt.Sprintf(
			"tool-result truncation: %d results compacted, saved %d tokens (%d → %d)",
			compStats.TruncatedCount, compStats.SavedTokens,
			compStats.OriginalTokens, compStats.CompressedTokens),
			compStats.OriginalTokens, compStats.CompressedTokens, compStats.SavedTokens, soft))
	}

	if compression.OverThreshold(messages, measured, hard) {
		entryEstimate() // 重写前钉住估算（第一档没截断时列表仍是入口那一份）
		newMessages, emergencyStats := p.cfg.Compressor.ApplyEmergency(ctx, messages, hard, mem)
		messages = newMessages
		// 列表被整段重写，上一步的计量已经作废。
		measured = compression.Prefix{}
		if emergencyStats != nil && p.cfg.Publisher != nil {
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
			"summarized_by_llm", emergencyStats.SummarizedByLLM)
		compact(payload(memory.CompactionKindEmergency, fmt.Sprintf(
			"emergency compression: %d blocks extracted, %d summarized, %d kept, saved %d tokens (%d → %d)",
			emergencyStats.ExtractedBlocks, emergencyStats.SummarizedBlocks,
			emergencyStats.KeptBlocks, emergencyStats.SavedTokens,
			emergencyStats.OriginalTokens, emergencyStats.CompressedTokens),
			emergencyStats.OriginalTokens, emergencyStats.CompressedTokens, emergencyStats.SavedTokens, hard))
	}

	if p.cfg.Compression.UltimateEnabled && p.cfg.Journal != nil && compression.OverThreshold(messages, measured, hard) {
		entryEstimate() // 同上：第二档没触发时列表还是入口那一份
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
			compact(payload(memory.CompactionKindUltimate, fmt.Sprintf(
				"ultimate compression: context rebuilt from %d user inputs + %d/%d Thought & Plan blocks, saved %d tokens (%d → %d)",
				ultStats.UserInputs, ultStats.KeptPlans, ultStats.TotalPlans,
				ultStats.SavedTokens, ultStats.OriginalTokens, ultStats.CompressedTokens),
				ultStats.OriginalTokens, ultStats.CompressedTokens, ultStats.SavedTokens, hard))
		}
	}

	return messages, measured
}
