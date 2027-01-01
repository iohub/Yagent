package llm

import (
	"os"
	"path/filepath"
	"testing"

	"yagent/internal/config"
)

func TestFallbackEngineWiredFromProviderFallbackList(t *testing.T) {
	fixture := func(mainExtra string) string {
		return `[llm]
use_provider = "main"

[llm.providers.main]
model = "m-main"
api_base_url = "http://127.0.0.1:1"
api_key = "k"
` + mainExtra + `
[llm.providers.backup]
model = "m-backup"
api_base_url = "http://127.0.0.1:1"
api_key = "k"
`
	}

	for _, arm := range []struct {
		name     string
		extra    string
		wantWrap bool
	}{
		{"配了兜底链", "fallback_providers = [\"backup\"]\n", true},
		{"没配兜底链", "", false},
	} {
		t.Run(arm.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(fixture(arm.extra)), 0o600); err != nil {
				t.Fatalf("write fixture: %v", err)
			}
			cfg, err := config.LoadFromFile(path)
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if cfg.LLM.EnableFallback != arm.wantWrap {
				t.Errorf("LLM.EnableFallback = %v, want %v", cfg.LLM.EnableFallback, arm.wantWrap)
			}

			provider, err := cfg.GetProvider("main")
			if err != nil {
				t.Fatalf("GetProvider(main): %v", err)
			}
			c := &Client{Config: cfg, engines: make(map[string]Engine)}
			eng := c.getOrCreateEngine(provider, "main")
			t.Cleanup(eng.CloseIdleConnections)

			_, wrapped := eng.(*FallbackEngine)
			if wrapped != arm.wantWrap {
				t.Errorf("getOrCreateEngine 返回 %T, want FallbackEngine=%v", eng, arm.wantWrap)
			}
		})
	}
}
