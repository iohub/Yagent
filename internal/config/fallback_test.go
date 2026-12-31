package config

import "testing"

// [llm] enable_fallback 已从 TOML 删除（schema v2 迁移说明：有没有兜底由 provider 的
// fallback_providers 决定）。这条用例钉住 raw 层的推导：LLMConfig.EnableFallback 不再是
// "只有 defaults.go 的 false 一个来源"，而是「任一 provider 配了非空兜底链 → true」——
// 否则消费方（llm.Client 的 getOrCreateEngine）那道总闸门永远关着，fallback_providers 白配。
func TestEnableFallbackDerivedFromProviderFallbacks(t *testing.T) {
	// fallbackCfg 把 main 的额外键（必须写在 [llm.providers.main] 表内）拼进一份两个
	// provider 的最小合法配置。
	fallbackCfg := func(llmExtra, mainExtra string) string {
		return `[llm]
use_provider = "main"
` + llmExtra + `
[llm.providers.main]
model = "m-main"
api_base_url = "http://127.0.0.1:1"
api_key = "k"
` + mainExtra + `
[llm.providers.other]
model = "m-other"
api_base_url = "http://127.0.0.1:1"
api_key = "k"
`
	}

	cases := []struct {
		name string
		body string
		want bool
	}{
		{
			name: "配了字符串形式兜底链",
			body: fallbackCfg("", "fallback_providers = [\"other\"]\n"),
			want: true,
		},
		{
			// 数组里两个元素都算：EnableFallback 看的是"有没有"，不是有几条。
			name: "配了两条兜底链",
			body: fallbackCfg("", "fallback_providers = [\"other\", \"other\"]\n"),
			want: true,
		},
		{
			name: "没配兜底链",
			body: fallbackCfg("", ""),
			want: false,
		},
		{
			name: "只有兜底链指向自己（仍算配了：由 NewFallbackEngine 自己跳过）",
			body: fallbackCfg("", "fallback_providers = [\"main\"]\n"),
			want: true,
		},
		{
			name: "旧的 enable_fallback = true 单独写不再有效",
			body: fallbackCfg("enable_fallback = true\n", ""),
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadFromFile(writeCfg(t, tc.body))
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if cfg.LLM.EnableFallback != tc.want {
				t.Errorf("LLM.EnableFallback = %v, want %v", cfg.LLM.EnableFallback, tc.want)
			}
		})
	}
}

// 名字列在 fallback_providers 里但没配过的 provider 不能把开关点亮后又留下空兜底链 ——
// 这里只钉住"配了（非空列表）就算开"，名字的过滤留给 NewFallbackEngine（它自己 warn + 跳过）。
func TestEnableFallbackSeesAnyProvider(t *testing.T) {
	// 兜底链挂在非 active provider 上也必须算：开关是全局的，不是 active provider 的。
	body := `[llm]
use_provider = "main"

[llm.providers.main]
model = "m-main"
api_base_url = "http://127.0.0.1:1"
api_key = "k"

[llm.providers.other]
model = "m-other"
api_base_url = "http://127.0.0.1:1"
api_key = "k"
fallback_providers = ["main"]
`
	cfg, err := LoadFromFile(writeCfg(t, body))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !cfg.LLM.EnableFallback {
		t.Error("只有非 active provider 配了 fallback_providers 时 EnableFallback = false，want true")
	}
}
