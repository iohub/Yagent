package agents

import (
	"fmt"
	"os"
	"strconv"

	"yagent/internal/toolspec"
)

// DefaultMaxExitPayloadBytes 是 agent_exit 原始参数（Function.Arguments 原文）的默认上限：32 KiB。
//
// 为什么收尾这一步需要字节上限：它是唯一没有预算的通道 —— 交付正文（报告 / 长代码）被塞进
// agent_exit 的 reason/handoff/blueprint 之后，同一份文本要在 tool_call_start 事件、工具回执、
// 便签正文、artifact 与 rollout 各落一遍，TUI 的事件循环随之卡住。而正文本来就有承载它的地方：
// 最后一条 assistant 消息（agents/result.go 的 deliverableText 按 "finished:true + reason" 的
// 形态取交付物，正文与收尾是两段）。所以超限时的正确动作是让模型把正文挪回正文区，而不是
// 把上限调大。
const DefaultMaxExitPayloadBytes = 32768

// NormalizeMaxExitPayloadBytes 是上限的唯一归一化点：<= 0（没配 / 配置侧钳制后的负数）折叠成
// 默认 32 KiB；环境变量 YAGENT_MAX_EXIT_PAYLOAD_BYTES 为非空正整数时就地覆盖配置值。
//
// 判据写在 Normalize 内部而不是调用点（与 config.ConcurrencyEnabled 同构：调用点有一堆 ——
// 五个子 Agent、Director 门面、plasma custom agent —— 每处各写一遍必然有一处漏）。
// 环境变量是"先一键改行为再排查"的急停位，语义与 YAGENT_CONCURRENCY=0 那套相反：这里不是
// 关掉能力，而是改限额（非正整数 / 不认识的值一律忽略，回落配置值）。
func NormalizeMaxExitPayloadBytes(n int) int {
	if v := os.Getenv("YAGENT_MAX_EXIT_PAYLOAD_BYTES"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			return parsed
		}
	}
	if n <= 0 {
		return DefaultMaxExitPayloadBytes
	}
	return n
}

// CheckExitPayload 在工具执行**之前**检查 agent_exit 的原始参数是否超限。
//
// 只看 toolName == toolspec.ExitToolName：别的工具不进这条闸门（它们的结果有自己的截断层，
// 而 agent_exit 的回执要原样进便签 / artifact / rollout，没有第二道关）。
// limit <= 0 表示"不检查"——归一化由调用方做完（ExecutorConfig / PlannerConfig 注入前）。
//
// 错误文案必须可执行：模型下一步要能照着改（正文放回 assistant 消息、收尾只留短 reason），
// 所以把"怎么改"与硬边界（500 rune reason / 12 facts / 8 blueprint）写进同一条错误里。
func CheckExitPayload(toolName, rawArgs string, limit int) error {
	if toolName != toolspec.ExitToolName || limit <= 0 || len(rawArgs) <= limit {
		return nil
	}
	return fmt.Errorf("agent_exit payload too large: %d bytes > %d bytes. "+
		"Put the deliverable (report / long text) in the final assistant message body — it is captured automatically. "+
		"Then call agent_exit again with a short reason (<=500 chars), at most 12 facts and 8 blueprint items.",
		len(rawArgs), limit)
}
