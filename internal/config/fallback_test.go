package config

import "testing"

func TestEnableFallbackDerivedFromProviderFallbacks(t *testing.T) {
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

func TestEnableFallbackSeesAnyProvider(t *testing.T) {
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
