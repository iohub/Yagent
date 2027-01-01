package config

import (
	"testing"
	"time"
)

func fallbackCogToolTimeout(t *testing.T) time.Duration {
	t.Helper()
	want := DefaultCogToolTimeout
	if g := GlobalLLMTimeout(); g > want {
		want = g
	}
	return want
}

func TestCogToolOverrideFromTOML(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders+`
[llm.tools]
deepthinking = "main"
`))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}

	if cfg.Tools.LLM.DeepThinking == nil {
		t.Fatal("cfg.Tools.LLM.DeepThinking = nil，[llm.tools] 的条目没解进来")
	}
	if got := cfg.Tools.LLM.DeepThinking.UseProvider; got != "main" {
		t.Fatalf("UseProvider = %q, want main", got)
	}
	if got := cfg.Tools.LLM.DeepThinking.Timeout; got != 0 {
		t.Errorf("Timeout = %v, want 0（[llm.tools] 只认 provider 名）", got)
	}
	if got, want := cfg.CogToolTimeout("deepthinking"), fallbackCogToolTimeout(t); got != want {
		t.Errorf("CogToolTimeout(deepthinking) = %v, want 兜底 %v", got, want)
	}
	if got, want := cfg.CogToolTimeout("design"), fallbackCogToolTimeout(t); got != want {
		t.Errorf("CogToolTimeout(design) = %v, want %v", got, want)
	}
}

func TestCogToolTimeoutFallsBackToMax(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}

	prev := GlobalLLMTimeout()
	t.Cleanup(func() {
		if prev > 0 {
			SetGlobalLLMTimeout(prev)
			return
		}
		SetGlobalLLMTimeout(DefaultCogToolTimeout)
	})

	setGlobalTimeoutForTest(t, 0)
	if got := cfg.CogToolTimeout("deepthinking"); got != DefaultCogToolTimeout {
		t.Errorf("全局=0 时 = %v, want 兜底 %v", got, DefaultCogToolTimeout)
	}

	SetGlobalLLMTimeout(20 * time.Minute)
	if got := cfg.CogToolTimeout("design"); got != 20*time.Minute {
		t.Errorf("全局=20m 时 = %v, want 20m（兜底只保下限，不许压过更大的全局预算）", got)
	}
}

func TestCogToolTimeoutUnsetVariants(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	want := fallbackCogToolTimeout(t)

	for _, slot := range []string{"design", "deepthinking", "thinking", "micro_agent", "no-such-tool"} {
		if got := cfg.CogToolTimeout(slot); got != want {
			t.Errorf("CogToolTimeout(%q) = %v, want %v（未配置/未列出的槽位一律兜底）", slot, got, want)
		}
	}

	var nilCfg *Config
	if got := nilCfg.CogToolTimeout("deepthinking"); got != want {
		t.Errorf("nil cfg 时 = %v, want %v", got, want)
	}
}

func TestCogToolOverrideOldPathIsRemoved(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders+`
[tools.llm.deepthinking]
use_provider = "main"
timeout = "45m"
`))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	if cfg.Tools.LLM.DeepThinking != nil {
		t.Errorf("cfg.Tools.LLM.DeepThinking = %+v，旧路径 [tools.llm.*] 不该再被解码", cfg.Tools.LLM.DeepThinking)
	}
}

func setGlobalTimeoutForTest(t *testing.T, d time.Duration) {
	t.Helper()
	if d > 0 {
		SetGlobalLLMTimeout(d)
		return
	}
	SetGlobalLLMTimeout(time.Nanosecond)
}
