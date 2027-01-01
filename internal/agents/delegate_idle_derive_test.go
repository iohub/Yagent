package agents

import (
	"testing"
	"time"

	"yagent/internal/config"
)

func TestDirector_DelegateIdleTimeoutDerivesFromEffectiveLLMTimeout(t *testing.T) {
	if g := config.GlobalLLMTimeout(); g > 0 {
		t.Skipf("全局 LLM 超时已被初始化为 %v，本用例按“未初始化”语义断言", g)
	}
	workDir := t.TempDir()
	build := func(llmTimeout, idle time.Duration) *DirectorAgent {
		cfg := config.Config{}
		cfg.LLM.Timeout = llmTimeout
		cfg.Agent.DelegateIdleTimeout = idle
		return newDirectorAgentForTest(newTestGlobalCtx(workDir), &mockEngine{},
			nil, nil, nil, nil, nil, nil, 10, nil, 3, cfg, nil)
	}

	unset := build(0, 0)
	if want := 15 * time.Minute; unset.delegateIdleTimeout != want {
		t.Errorf("未配 [llm] timeout: delegateIdleTimeout = %v, want %v（由生效的 %v 派生）",
			unset.delegateIdleTimeout, want, config.DefaultLLMCallTimeout)
	}
	if degenerate := config.DeriveDelegateIdleTimeout(0); unset.delegateIdleTimeout == degenerate {
		t.Errorf("派生仍等于配置原值 0 的退化结果 %v —— idle 与单次 LLM 调用预算相等", degenerate)
	}

	configured := build(20*time.Minute, 0)
	if want := 25 * time.Minute; configured.delegateIdleTimeout != want {
		t.Errorf("[llm] timeout=20m: delegateIdleTimeout = %v, want %v", configured.delegateIdleTimeout, want)
	}
	if configured.llmTimeout != 20*time.Minute {
		t.Errorf("[llm] timeout=20m: llmTimeout = %v, want 20m", configured.llmTimeout)
	}

	explicit := build(0, 12*time.Minute)
	if explicit.delegateIdleTimeout != 12*time.Minute {
		t.Errorf("显式 delegate_idle_timeout: = %v, want 12m", explicit.delegateIdleTimeout)
	}
}
