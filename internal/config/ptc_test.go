package config

import (
	"testing"
	"time"
)

// loadPTCCfg 加载一份带指定 [tools.ptc] 段的最小配置，测试结束恢复全局缺省。
func loadPTCCfg(t *testing.T, section string) *Config {
	t.Helper()
	t.Cleanup(func() { SetGlobalPTC(DefaultPTCConfig(), PTCPresence{RequireAuth: true}) })
	cfg, err := LoadFromFile(minimalConfig(t, section))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	return cfg
}

// 没有 [tools.ptc] 段时：归一化出来的生效配置必须是 §14 的缺省（尤其是
// require_auth=true 与 enabled=false 这一对）。
func TestPTCDefaultsWhenSectionAbsent(t *testing.T) {
	cfg := loadPTCCfg(t, "")

	// schema v2：Config 上的 PTC 字段已在归一化时填满默认值（不再靠 presence 事后回填）。
	if cfg.Tools.PTC != DefaultPTCConfig() {
		t.Errorf("cfg.Tools.PTC = %+v, want DefaultPTCConfig() %+v", cfg.Tools.PTC, DefaultPTCConfig())
	}

	got := GlobalPTC()
	want := PTCConfig{
		Enabled:          false,
		RequireAuth:      true,
		Timeout:          60 * time.Second,
		MaxScriptBytes:   24576,
		MaxLines:         800,
		MaxToolCalls:     32,
		MaxEmitBytes:     16384,
		MaxResultBytes:   262144,
		MaxDiagnostics:   20,
		MaxDiagBytes:     4096,
		MaxCheckFailures: 5,
		MemoryLimitMB:    0,
		Python:           "python3",
	}
	if got != want {
		t.Errorf("GlobalPTC() = %+v,\n want %+v", got, want)
	}
	// 字面量再核一遍：把默认值改成 0 时复合字面量会跟着漂，而"关掉授权"与"总开关"
	// 正是这两条断言要守的东西（与 TestArtifactDefaultsWhenSectionAbsent 同一套写法）。
	if DefaultPTCConfig().RequireAuth != true || DefaultPTCConfig().Enabled != false {
		t.Errorf("DefaultPTCConfig() = %+v, want require_auth=true enabled=false", DefaultPTCConfig())
	}
}

// [tools.ptc] 只剩 enable（旧名 enabled）与 python：enable 的缺省是 false，
// 而 require_auth 等 11 个键已从 TOML 删除，只能取代码默认值。
func TestPTCEnablePresence(t *testing.T) {
	cases := []struct {
		name        string
		section     string
		wantEnabled bool
	}{
		{"no_section", "", false},
		{"enable_true", "[tools.ptc]\nenable = true\n", true},
		{"enable_false", "[tools.ptc]\nenable = false\n", false},
		{"python_only", "[tools.ptc]\npython = \"/usr/bin/python3\"\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loadPTCCfg(t, tc.section)
			got := GlobalPTC()
			if got.Enabled != tc.wantEnabled {
				t.Errorf("enabled = %v, want %v", got.Enabled, tc.wantEnabled)
			}
			if !got.RequireAuth {
				t.Error("require_auth 已从 TOML 删除，恒为缺省 true")
			}
		})
	}
}

// 被删掉的数值键（timeout / max_script_bytes / …）写进 TOML 也不再有任何作用：
// 生效值一律是 DefaultPTCConfig 的那一份；python 空串回落 "python3"。
func TestPTCZeroValuesNormalized(t *testing.T) {
	loadPTCCfg(t, `
[tools.ptc]
enable = true
timeout = "0s"
max_script_bytes = 0
max_lines = -7
max_tool_calls = 0
max_emit_bytes = -1
max_result_bytes = 0
max_diagnostics = 0
max_diag_bytes = -2
max_check_failures = 0
memory_limit_mb = -8
python = ""
`)
	got := GlobalPTC()
	def := DefaultPTCConfig()
	if !got.Enabled {
		t.Error("enable = false, want true（总开关不该被归一化吃掉）")
	}
	if got.Timeout != def.Timeout {
		t.Errorf("timeout = %v, want %v", got.Timeout, def.Timeout)
	}
	if got.MaxScriptBytes != def.MaxScriptBytes || got.MaxLines != def.MaxLines ||
		got.MaxToolCalls != def.MaxToolCalls || got.MaxEmitBytes != def.MaxEmitBytes ||
		got.MaxResultBytes != def.MaxResultBytes || got.MaxDiagnostics != def.MaxDiagnostics ||
		got.MaxDiagBytes != def.MaxDiagBytes || got.MaxCheckFailures != def.MaxCheckFailures {
		t.Errorf("limits = %+v, want 全部回落到缺省 %+v", got, def)
	}
	if got.MemoryLimitMB != 0 {
		t.Errorf("memory_limit_mb = %d, want 0（键已删除，取默认）", got.MemoryLimitMB)
	}
	if got.Python != "python3" {
		t.Errorf("python = %q, want python3", got.Python)
	}
}

// 写全的段必须逐键落到字段上（这里守的是"拼对了但读错人"）：schema v2 之后
// [tools.ptc] 只有 enable 与 python 两个键能被写入，其余字段恒为代码默认值。
func TestPTCFullSectionDecodes(t *testing.T) {
	loadPTCCfg(t, `
[tools.ptc]
enable = true
python = "/usr/bin/python3"
`)
	got := GlobalPTC()
	want := DefaultPTCConfig()
	want.Enabled = true
	want.Python = "/usr/bin/python3"
	if got != want {
		t.Errorf("GlobalPTC() = %+v,\n want %+v", got, want)
	}
	// 被删掉的键写到 TOML 里也读不到 —— 它们现在只能取默认值。
	for _, stale := range []string{"require_auth", "timeout", "max_script_bytes", "memory_limit_mb"} {
		if _, ok := removedKeyHints["tools.ptc"]; !ok {
			t.Fatalf("tools.ptc 不在移除登记表里（%s 的残留将被静默吞掉）", stale)
		}
	}
}

// SetGlobalPTC 之外没有任何写入口：GlobalPTC 必须返回拷贝，调用方改字段不能影响全局。
func TestGlobalPTCReturnsCopy(t *testing.T) {
	t.Cleanup(func() { SetGlobalPTC(DefaultPTCConfig(), PTCPresence{RequireAuth: true}) })
	SetGlobalPTC(PTCConfig{Enabled: true}, PTCPresence{RequireAuth: true})

	got := GlobalPTC()
	got.Enabled = false
	got.Python = "tampered"
	if again := GlobalPTC(); !again.Enabled || again.Python == "tampered" {
		t.Errorf("GlobalPTC() 被调用方改脏了：%+v", again)
	}
}
