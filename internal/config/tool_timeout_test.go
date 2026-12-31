package config

import (
	"testing"
	"time"
)

// [llm.tools] 是"工具级 LLM 覆盖"的唯一配置入口：map 工具名 → provider 名。
// schema v2 之后 ToolLLMOverride.Timeout 不再能从 TOML 写进来（旧键
// [tools.llm.<slot>].timeout 已删除），所以这里钉住两件事：
//   ① map 形式真的把 provider 覆盖解进来了（不是被静默忽略的未识别键）；
//   ② 没有 timeout 之后 CogToolTimeout 一律回落 max(DefaultCogToolTimeout, 全局值)。

// fallbackCogToolTimeout 是"没有任何 override 时"的兜底：max(DefaultCogToolTimeout, 全局值)。
func fallbackCogToolTimeout(t *testing.T) time.Duration {
	t.Helper()
	want := DefaultCogToolTimeout
	if g := GlobalLLMTimeout(); g > want {
		want = g
	}
	return want
}

// [llm.tools] deepthinking = "main" 必须落成 ToolLLMOverride{UseProvider:"main"}。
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
	// Timeout 键已删除：只能是 0，由 CogToolTimeout 回落。
	if got := cfg.Tools.LLM.DeepThinking.Timeout; got != 0 {
		t.Errorf("Timeout = %v, want 0（[llm.tools] 只认 provider 名）", got)
	}
	if got, want := cfg.CogToolTimeout("deepthinking"), fallbackCogToolTimeout(t); got != want {
		t.Errorf("CogToolTimeout(deepthinking) = %v, want 兜底 %v", got, want)
	}
	// design 槽位没配 → 兜底下限（而不是被 deepthinking 的值串台）。
	if got, want := cfg.CogToolTimeout("design"), fallbackCogToolTimeout(t); got != want {
		t.Errorf("CogToolTimeout(design) = %v, want %v", got, want)
	}
}

// 未配置时取 max(DefaultCogToolTimeout, GlobalLLMTimeout())。
func TestCogToolTimeoutFallsBackToMax(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}

	prev := GlobalLLMTimeout()
	// 还原成 prev；prev 为 0（未初始化）时无法写回 0 —— SetGlobalLLMTimeout 拒绝非正值，
	// 于是还原成与兜底等值的 DefaultCogToolTimeout：对本包后续用例的判据逐字相同。
	t.Cleanup(func() {
		if prev > 0 {
			SetGlobalLLMTimeout(prev)
			return
		}
		SetGlobalLLMTimeout(DefaultCogToolTimeout)
	})

	// 场景一：全局未初始化（0）→ 只剩兜底常量。
	setGlobalTimeoutForTest(t, 0)
	if got := cfg.CogToolTimeout("deepthinking"); got != DefaultCogToolTimeout {
		t.Errorf("全局=0 时 = %v, want 兜底 %v", got, DefaultCogToolTimeout)
	}

	// 场景二：全局 20m > 兜底 10m → 取全局。
	SetGlobalLLMTimeout(20 * time.Minute)
	if got := cfg.CogToolTimeout("design"); got != 20*time.Minute {
		t.Errorf("全局=20m 时 = %v, want 20m（兜底只保下限，不许压过更大的全局预算）", got)
	}
}

// 没写这个键 / 认不出的槽位名，都回落兜底。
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

	// nil receiver 必须安全：装配层在配置加载失败时仍会把解析器注入工具。
	var nilCfg *Config
	if got := nilCfg.CogToolTimeout("deepthinking"); got != want {
		t.Errorf("nil cfg 时 = %v, want %v", got, want)
	}
}

// [tools.llm.<slot>] 的旧写法现在是已删除路径：整段落不进新 schema，[llm.tools] 才是它
// 的替代。这条用例钉住"搬家之后旧路径不再是合法入口"。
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

// setGlobalTimeoutForTest 把全局 LLM 超时置成 d（0 表示"当作未初始化"）。
// 归零只能靠写一个非正值被拒绝这条路上的反向操作，所以这里用 1ns 的"极小值"模拟"没有预算"：
// 对 CogToolTimeout 而言 < DefaultCogToolTimeout 与 0 等价（都取兜底常量）。
func setGlobalTimeoutForTest(t *testing.T, d time.Duration) {
	t.Helper()
	if d > 0 {
		SetGlobalLLMTimeout(d)
		return
	}
	SetGlobalLLMTimeout(time.Nanosecond)
}
