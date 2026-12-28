package agents

// diagnostics.go — 子 Agent 侧写入 rollout 的计量诊断附注（与 Director 侧
// planner_diag.go 的 tokenCountDiag 同义；两个包各一份是因为 director 不能反向
// import 门面层，而重复的只是 10 行转换，判据本身仍在 compression.Diagnose 一处）。

import (
	"yagent/internal/compression"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/tokenutil"
)

// tokenCountDiagFor 把当前的计量口径折成 token_count 的诊断附注：
// provider 实测 vs 本地估算（bias）、增量计量基数、以及 token 估算是否已降级。
func tokenCountDiagFor(measured compression.Prefix, messages []llm.Message, resp *llm.Response) memory.TokenCountDiag {
	d := compression.Diagnose(measured, messages)
	out := memory.TokenCountDiag{
		PrefixTokens:    d.PrefixTokens,
		EstimatedTokens: d.EstimatedTokens,
		Bias:            d.Bias,
		FallbackEngaged: tokenutil.IsFallback(),
	}
	if resp != nil && resp.Usage != nil {
		out.ProviderTokens = resp.Usage.TotalInputTokens
		out.CachedInputTokens = resp.Usage.CacheReadInputTokens
	}
	return out
}
