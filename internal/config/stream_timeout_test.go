package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadFromFile_StreamTimeouts(t *testing.T) {
	cases := []struct {
		name                string
		llmBody             string
		wantIdle, wantFirst time.Duration
	}{
		{
			name:      "写了就用写的",
			llmBody:   "stream_idle_timeout = \"45s\"\n",
			wantIdle:  45 * time.Second,
			wantFirst: DefaultLLMFirstByteTimeout,
		},
		{
			name:      "没写 → 程序保证默认值",
			llmBody:   "",
			wantIdle:  DefaultLLMStreamIdleTimeout,
			wantFirst: DefaultLLMFirstByteTimeout,
		},
		{
			name:      "显式 0 不能关掉看门狗",
			llmBody:   "stream_idle_timeout = \"0s\"\n",
			wantIdle:  DefaultLLMStreamIdleTimeout,
			wantFirst: DefaultLLMFirstByteTimeout,
		},
		{
			name:      "裸整数（被解码成纳秒）按没配处理",
			llmBody:   "stream_idle_timeout = 90\n",
			wantIdle:  DefaultLLMStreamIdleTimeout,
			wantFirst: DefaultLLMFirstByteTimeout,
		},
		{
			name:      "负值按没配处理",
			llmBody:   "stream_idle_timeout = \"-30s\"\n",
			wantIdle:  DefaultLLMStreamIdleTimeout,
			wantFirst: DefaultLLMFirstByteTimeout,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := twoProvidersWithLLM(tc.llmBody)
			cfg, err := LoadFromFile(writeCfg(t, body))
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if cfg.LLM.StreamIdleTimeout != tc.wantIdle {
				t.Errorf("StreamIdleTimeout = %v, want %v", cfg.LLM.StreamIdleTimeout, tc.wantIdle)
			}
			if cfg.LLM.FirstByteTimeout != tc.wantFirst {
				t.Errorf("FirstByteTimeout = %v, want %v", cfg.LLM.FirstByteTimeout, tc.wantFirst)
			}
			if cfg.LLM.RetryAttemptTimeout != 0 {
				t.Errorf("RetryAttemptTimeout = %v, want 0（键已删除）", cfg.LLM.RetryAttemptTimeout)
			}
		})
	}
}

func saveStreamGlobals(t *testing.T) {
	t.Helper()
	prevIdle := globalStreamIdleTimeoutNS.Load()
	prevFirst := globalFirstByteTimeoutNS.Load()
	t.Cleanup(func() {
		globalStreamIdleTimeoutNS.Store(prevIdle)
		globalFirstByteTimeoutNS.Store(prevFirst)
	})
	globalStreamIdleTimeoutNS.Store(0)
	globalFirstByteTimeoutNS.Store(0)
}

func TestEffectiveStreamTimeoutsNeverReturnZero(t *testing.T) {
	saveStreamGlobals(t)

	if got := EffectiveStreamIdleTimeout(0); got != DefaultLLMStreamIdleTimeout {
		t.Errorf("EffectiveStreamIdleTimeout(0) = %v, want 默认值", got)
	}
	if got := EffectiveStreamIdleTimeout(-time.Minute); got != DefaultLLMStreamIdleTimeout {
		t.Errorf("EffectiveStreamIdleTimeout(负数) = %v, want 默认值", got)
	}
	if got := EffectiveStreamIdleTimeout(42 * time.Second); got != 42*time.Second {
		t.Errorf("EffectiveStreamIdleTimeout(显式值) = %v, want 42s", got)
	}
	if got := EffectiveFirstByteTimeout(0); got != DefaultLLMFirstByteTimeout {
		t.Errorf("EffectiveFirstByteTimeout(0) = %v, want 默认值", got)
	}
	if got := EffectiveFirstByteTimeout(5 * time.Second); got != 5*time.Second {
		t.Errorf("EffectiveFirstByteTimeout(显式值) = %v, want 5s", got)
	}
}

func TestSetGlobalStreamTimeoutsRefusesDisable(t *testing.T) {
	saveStreamGlobals(t)

	SetGlobalStreamIdleTimeout(30 * time.Second)
	SetGlobalStreamIdleTimeout(0)
	SetGlobalStreamIdleTimeout(-time.Second)
	if got := GlobalStreamIdleTimeout(); got != 30*time.Second {
		t.Errorf("GlobalStreamIdleTimeout() = %v, want 30s（0/负数必须被拒绝）", got)
	}

	SetGlobalFirstByteTimeout(15 * time.Second)
	SetGlobalFirstByteTimeout(0)
	if got := GlobalFirstByteTimeout(); got != 15*time.Second {
		t.Errorf("GlobalFirstByteTimeout() = %v, want 15s", got)
	}

	if got := EffectiveStreamIdleTimeout(0); got != 30*time.Second {
		t.Errorf("EffectiveStreamIdleTimeout(0) = %v, want 全局值 30s（零值 LLMConfig 的兜底路径）", got)
	}
	if got := EffectiveStreamIdleTimeout(7 * time.Second); got != 7*time.Second {
		t.Errorf("EffectiveStreamIdleTimeout(显式值) = %v, want 7s（全局值不得覆盖显式配置）", got)
	}
}

func TestStreamTimeoutsAreInTemplates(t *testing.T) {
	path := filepath.Join("..", "..", "config", "config.toml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Logf("跳过 %s: %v", path, err)
		return
	}
	body := string(raw)
	if !strings.Contains(body, "stream_idle_timeout") {
		t.Errorf("%s 里没有 stream_idle_timeout（写了没人读/能读但没人发现都算静默）", path)
	}
	for _, gone := range []string{"first_byte_timeout", "retry_attempt_timeout"} {
		if strings.Contains(body, gone) {
			t.Errorf("%s 里还留着已删除的键 %s", path, gone)
		}
	}
}
