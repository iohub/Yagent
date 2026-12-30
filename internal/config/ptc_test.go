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

// 没有 [tools.ptc] 段时：raw 全是零值，生效配置必须是 §14 的缺省（尤其是
// require_auth=true 与 enabled=false 这一对）。
func TestPTCDefaultsWhenSectionAbsent(t *testing.T) {
	cfg := loadPTCCfg(t, "")

	if cfg.Tools.PTC != (PTCConfig{}) {
		t.Errorf("raw decode = %+v, want all zero (TOML 没有这一段时不该填任何键)", cfg.Tools.PTC)
	}

	got := GlobalPTC()
	want := PTCConfig{
		Enabled:          false,
		RequireAuth:      true,
		Timeout:          60 * time.Second,
		MaxScriptBytes:   8192,
		MaxLines:         300,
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

// require_auth 的零值是 false 而缺省是 true：必须靠 TOML 键的存在性区分
// "这段里没写"（→ true）与"显式写 false"（→ false）。四种写法在这里钉死。
func TestPTCRequireAuthPresence(t *testing.T) {
	cases := []struct {
		name        string
		section     string
		wantAuth    bool
		wantEnabled bool
	}{
		{"no_section", "", true, false},
		{"section_without_key", "[tools.ptc]\nenabled = true\n", true, true},
		{"explicit_false", "[tools.ptc]\nrequire_auth = false\n", false, false},
		{"explicit_true", "[tools.ptc]\nrequire_auth = true\n", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loadPTCCfg(t, tc.section)
			got := GlobalPTC()
			if got.RequireAuth != tc.wantAuth {
				t.Errorf("require_auth = %v, want %v", got.RequireAuth, tc.wantAuth)
			}
			if got.Enabled != tc.wantEnabled {
				t.Errorf("enabled = %v, want %v", got.Enabled, tc.wantEnabled)
			}
		})
	}
}

// 零值/负值归一化：数值键 <=0 取缺省（0 不是"不限"），memory_limit_mb 负数回落 0，
// python 空串回落 "python3"，而 enabled 永远保持传入值（它的缺省本来就是 false）。
func TestPTCZeroValuesNormalized(t *testing.T) {
	loadPTCCfg(t, `
[tools.ptc]
enabled = true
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
		t.Error("enabled = false, want true（总开关不该被归一化吃掉）")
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
		t.Errorf("memory_limit_mb = %d, want 0（负数是脏值，0 = 不设限）", got.MemoryLimitMB)
	}
	if got.Python != "python3" {
		t.Errorf("python = %q, want python3", got.Python)
	}
}

// 写全的段必须逐键落到字段上（键名拼错会被 template_test 的 Undecoded 抓住，
// 这里守的是"拼对了但读错人"）。
func TestPTCFullSectionDecodes(t *testing.T) {
	loadPTCCfg(t, `
[tools.ptc]
enabled = true
require_auth = false
timeout = "30s"
max_script_bytes = 4096
max_lines = 120
max_tool_calls = 8
max_emit_bytes = 1024
max_result_bytes = 2048
max_diagnostics = 5
max_diag_bytes = 512
max_check_failures = 2
memory_limit_mb = 256
python = "/usr/bin/python3"
`)
	got := GlobalPTC()
	want := PTCConfig{
		Enabled:          true,
		RequireAuth:      false,
		Timeout:          30 * time.Second,
		MaxScriptBytes:   4096,
		MaxLines:         120,
		MaxToolCalls:     8,
		MaxEmitBytes:     1024,
		MaxResultBytes:   2048,
		MaxDiagnostics:   5,
		MaxDiagBytes:     512,
		MaxCheckFailures: 2,
		MemoryLimitMB:    256,
		Python:           "/usr/bin/python3",
	}
	if got != want {
		t.Errorf("GlobalPTC() = %+v,\n want %+v", got, want)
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
