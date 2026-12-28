package agents

import (
	"testing"
	"time"

	"yagent/internal/config"
)

// delegate_idle_timeout 的派生输入必须是**运行期生效**的 LLM 调用超时，不是
// [llm] timeout 的配置原值。
//
// 回归点：未配 [llm] timeout 时配置原值是 0，DeriveDelegateIdleTimeout(0) 会走 5m 兜底 →
// max(10m, 5m+5m) = 10m，与真实的 10m 单次调用预算相等 —— 一次正常的长推理就能把空闲
// 阈值顶到，idle 门形同虚设。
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

	// 1) 未配 [llm] timeout → 生效值 = DefaultLLMCallTimeout(10m) → 派生 max(10m, 15m) = 15m。
	unset := build(0, 0)
	if want := 15 * time.Minute; unset.delegateIdleTimeout != want {
		t.Errorf("未配 [llm] timeout: delegateIdleTimeout = %v, want %v（由生效的 %v 派生）",
			unset.delegateIdleTimeout, want, config.DefaultLLMCallTimeout)
	}
	if degenerate := config.DeriveDelegateIdleTimeout(0); unset.delegateIdleTimeout == degenerate {
		t.Errorf("派生仍等于配置原值 0 的退化结果 %v —— idle 与单次 LLM 调用预算相等", degenerate)
	}

	// 2) 显式配 [llm] timeout = 20m → 生效值与派生值都跟着走（25m）。
	configured := build(20*time.Minute, 0)
	if want := 25 * time.Minute; configured.delegateIdleTimeout != want {
		t.Errorf("[llm] timeout=20m: delegateIdleTimeout = %v, want %v", configured.delegateIdleTimeout, want)
	}
	if configured.llmTimeout != 20*time.Minute {
		t.Errorf("[llm] timeout=20m: llmTimeout = %v, want 20m", configured.llmTimeout)
	}

	// 3) 显式 delegate_idle_timeout 优先于派生，不受生效 LLM 超时影响。
	explicit := build(0, 12*time.Minute)
	if explicit.delegateIdleTimeout != 12*time.Minute {
		t.Errorf("显式 delegate_idle_timeout: = %v, want 12m", explicit.delegateIdleTimeout)
	}
}
