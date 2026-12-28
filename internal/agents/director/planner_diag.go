package director

// planner_diag.go — 会话启动的"有效配置快照"与计量诊断附注。
//
// 存在的理由只有一个：事后取证。rollout 里必须能回答"这次会话是按哪套压缩配置跑的"
// —— 阈值多少、来源是 env/configured/catalog/default 哪一个、压缩开关是不是被显式关掉、
// 模型窗口多大、ultimate 开没开。没有这条记录时，"压缩为什么没触发 / 为什么在这个数触发"
// 只能靠翻配置文件和猜（现场那次 1M 窗口、194K–237K 始终不触发的会话就是例子）。

import (
	"yagent/internal/compression"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/tokenutil"
)

// writeCompressionConfig 写一条有效配置快照（event_msg type=compression_config）。
// 没有 rollout writer（落盘关闭或测试）时静默跳过。
func (j *directorJournal) writeCompressionConfig() {
	if !j.enabled() {
		return
	}
	model := ""
	if j.p.cfg.LLM != nil {
		model = j.p.cfg.LLM.Model()
	}
	// 与判定同一解析点：快照里的阈值必须就是这一轮真正会用的那两个数。
	info := compression.ResolveThresholdInfo(model, j.p.cfg.Compression.Threshold)
	snapshot := map[string]interface{}{
		"model":                           model,
		"context_window":                  info.Window,
		"soft_threshold":                  info.Soft,
		"soft_source":                     info.SoftSource,
		"hard_threshold":                  info.Hard,
		"hard_source":                     info.HardSource,
		"compression_enabled":             j.p.cfg.Compression.Enabled,
		"compression_explicitly_disabled": j.p.cfg.CompressionExplicitlyDisabled,
		"ultimate_enabled":                j.p.cfg.Compression.UltimateEnabled,
	}
	if j.p.cfg.ConfigPath != "" {
		snapshot["config_path"] = j.p.cfg.ConfigPath
	}
	_ = j.rw.WriteEventMsg(memory.EventMsg{Type: "compression_config", Info: snapshot})
}

// tokenCountDiag 把当前计量口径折成 token_count 的诊断附注（planner_llm.go 只调一行，
// 那边守着 300 行守卫只剩十几行余量）。
func tokenCountDiag(measured compression.Prefix, messages []llm.Message, resp *llm.Response) memory.TokenCountDiag {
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
