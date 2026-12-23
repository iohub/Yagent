package llm

import (
	"log/slog"
	"time"
)

// SlowLLMCallThreshold 是「慢 LLM 调用」的告警阈值：单次调用耗时达到它就打一条
// slog.Warn。120s 的来由：默认 [llm] timeout 是 10m，而一次"感觉卡住了"的调用通常
// 在 1~2 分钟就已经越过了人的耐心；低于它的告警会把正常的长推理也刷成噪音。
//
// 写成常量而不是配置：这一条只影响可观测性（日志 + 遥测的 max_llm_call_ms 永远记），
// 不值得为它多一个没人调的配置键。
const SlowLLMCallThreshold = 120 * time.Second

// WarnSlowLLMCall 在单次 LLM 调用耗时达到 SlowLLMCallThreshold 时打一条 slog.Warn。
// 挂两个调用点：子 Agent 的循环（executor.go 的 llm_call_end 附近）与 Director 的
// 主循环（director/planner_llm.go）—— 它们是两条各自独立的调用路径，分层守卫不允许
// 互相 import，所以判据与日志形状收在本包，两边只各留一行调用。
//
// resp 可以为 nil（失败时引擎常常没有响应）：那时不写 completion_tokens，但 error
// 与 duration 照写 —— "慢且失败"正是最该被看见的一格。
func WarnSlowLLMCall(agent, model string, elapsed time.Duration, resp *Response, err error) {
	if elapsed < SlowLLMCallThreshold {
		return
	}
	attrs := []any{
		"agent", agent,
		"model", model,
		"duration_seconds", elapsed.Seconds(),
		"threshold_seconds", SlowLLMCallThreshold.Seconds(),
	}
	if resp != nil && resp.Usage != nil {
		attrs = append(attrs,
			"completion_tokens", resp.Usage.CompletionTokens,
			"prompt_tokens", resp.Usage.PromptTokens,
		)
	}
	if err != nil {
		attrs = append(attrs, "error", err.Error())
	}
	slog.Warn("slow LLM call", attrs...)
}
