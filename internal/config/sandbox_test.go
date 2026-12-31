package config

import (
	"reflect"
	"testing"
)

// loadSandboxCfg 加载一份带指定 [tools.sandbox] 段的最小配置，测试结束恢复全局缺省。
func loadSandboxCfg(t *testing.T, section string) *Config {
	t.Helper()
	t.Cleanup(func() { SetGlobalSandbox(DefaultSandboxConfig(), SandboxPresence{Enabled: true}) })
	cfg, err := LoadFromFile(minimalConfig(t, section))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	return cfg
}

// [tools.sandbox] 没写、只写 profile、显式写 enabled=false 三种情况必须给出不同结果：
// 缺省是"开着"，零值 false 不能把它读成"关掉"。normalizeTools 层与 LoadFromFile 层各测一遍。
func TestSandboxConfigDefaultsPresence(t *testing.T) {
	def := DefaultSandboxConfig()
	if !def.Enabled {
		t.Error("DefaultSandboxConfig().Enabled = false, want true（缺省就该有 OS 边界）")
	}
	if def.Profile != "workspace-write" || def.MinTier != "os" || def.Network {
		t.Errorf("DefaultSandboxConfig() = %+v, want profile=workspace-write min_tier=os network=false", def)
	}
	if def.ExtraReadPaths != nil || def.ExtraWritePaths != nil || def.DenyPaths != nil || def.EnvPassthrough != nil {
		t.Errorf("DefaultSandboxConfig() 的四个切片 = %+v, want 全 nil", def)
	}

	// normalizeTools 层：直接构造 raw 层，绕开 TOML 解码，逐条盯住 presence 判定。
	normCases := []struct {
		name        string
		sec         *rawSandbox
		wantEnabled bool
		wantProfile string
		wantNetwork bool
	}{
		{"no_sandbox_section", nil, true, "workspace-write", false},
		{"profile_only", &rawSandbox{Profile: "read-only"}, true, "read-only", false},
		{"enabled_false", &rawSandbox{Enabled: sandboxBoolPtr(false)}, false, "workspace-write", false},
		{"enabled_true", &rawSandbox{Enabled: sandboxBoolPtr(true)}, true, "workspace-write", false},
		{"network_true", &rawSandbox{Network: true}, true, "workspace-write", true},
	}
	for _, tc := range normCases {
		t.Run("normalize_"+tc.name, func(t *testing.T) {
			cfg := &Config{}
			normalizeTools(cfg, &rawConfig{Tools: &rawTools{Sandbox: tc.sec}})
			got := cfg.Tools.Sandbox
			if got.Enabled != tc.wantEnabled {
				t.Errorf("Enabled = %v, want %v", got.Enabled, tc.wantEnabled)
			}
			if got.Profile != tc.wantProfile {
				t.Errorf("Profile = %q, want %q", got.Profile, tc.wantProfile)
			}
			if got.Network != tc.wantNetwork {
				t.Errorf("Network = %v, want %v", got.Network, tc.wantNetwork)
			}
			if got.MinTier != "os" {
				t.Errorf("MinTier = %q, want os", got.MinTier)
			}
		})
	}

	// 切片要真的落到 Config 上（写进 TOML 的四个列表都得有人读）。
	cfg := &Config{}
	normalizeTools(cfg, &rawConfig{Tools: &rawTools{Sandbox: &rawSandbox{
		ExtraReadPaths:  []string{"/opt/x"},
		ExtraWritePaths: []string{"/var/out"},
		DenyPaths:       []string{"~/.ssh"},
		EnvPassthrough:  []string{"GOPATH"},
	}}})
	want := DefaultSandboxConfig()
	want.ExtraReadPaths = []string{"/opt/x"}
	want.ExtraWritePaths = []string{"/var/out"}
	want.DenyPaths = []string{"~/.ssh"}
	want.EnvPassthrough = []string{"GOPATH"}
	if !reflect.DeepEqual(cfg.Tools.Sandbox, want) {
		t.Errorf("normalizeTools 切片没落全: got %+v, want %+v", cfg.Tools.Sandbox, want)
	}

	// LoadFromFile 层：presence 判定取自 TOML 键是否存在（raw.sandboxEnabledSet）。
	loadCases := []struct {
		name        string
		section     string
		wantEnabled bool
		wantProfile string
	}{
		{"no_section", "", true, "workspace-write"},
		{"profile_only", "[tools.sandbox]\nprofile = \"read-only\"\n", true, "read-only"},
		{"enabled_false", "[tools.sandbox]\nenabled = false\n", false, "workspace-write"},
		{"enabled_true", "[tools.sandbox]\nenabled = true\n", true, "workspace-write"},
		{"profile_and_disabled", "[tools.sandbox]\nenabled = false\nprofile = \"read-only\"\n", false, "read-only"},
	}
	for _, tc := range loadCases {
		t.Run("load_"+tc.name, func(t *testing.T) {
			loadSandboxCfg(t, tc.section)
			got := GlobalSandbox()
			if got.Enabled != tc.wantEnabled {
				t.Errorf("GlobalSandbox().Enabled = %v, want %v", got.Enabled, tc.wantEnabled)
			}
			if got.Profile != tc.wantProfile {
				t.Errorf("GlobalSandbox().Profile = %q, want %q", got.Profile, tc.wantProfile)
			}
			if got.MinTier != "os" {
				t.Errorf("GlobalSandbox().MinTier = %q, want os", got.MinTier)
			}
		})
	}
}

// SetGlobalSandbox 是唯一写入口：枚举回落、切片清洗、presence 语义与深拷贝都在这里守。
func TestSetGlobalSandboxNormalizes(t *testing.T) {
	t.Cleanup(func() { SetGlobalSandbox(DefaultSandboxConfig(), SandboxPresence{Enabled: true}) })

	// 认不出来的枚举必须回落缺省（拼错一个词不能悄悄换成更宽的策略）。
	SetGlobalSandbox(SandboxConfig{
		Enabled: true,
		Profile: "read-write-anywhere",
		MinTier: "kernel",
	}, SandboxPresence{Enabled: true})
	got := GlobalSandbox()
	if got.Profile != "workspace-write" {
		t.Errorf("未知 profile → %q, want workspace-write", got.Profile)
	}
	if got.MinTier != "os" {
		t.Errorf("未知 min_tier → %q, want os", got.MinTier)
	}

	// 合法值（带大小写/空白抖动）必须认，且归一化到小写。
	SetGlobalSandbox(SandboxConfig{
		Enabled: true,
		Profile: "  READ-ONLY ",
		MinTier: " NONE\t",
	}, SandboxPresence{Enabled: true})
	got = GlobalSandbox()
	if got.Profile != "read-only" {
		t.Errorf("Profile = %q, want read-only（TrimSpace+ToLower 没做）", got.Profile)
	}
	if got.MinTier != "none" {
		t.Errorf("MinTier = %q, want none", got.MinTier)
	}

	// 切片：逐项 TrimSpace、丢空串、全空回落 nil。
	SetGlobalSandbox(SandboxConfig{
		Enabled:         true,
		Profile:         "workspace-write",
		MinTier:         "os",
		ExtraReadPaths:  []string{" /opt/x ", "", "   ", "~/y"},
		ExtraWritePaths: []string{"", "  "},
		DenyPaths:       []string{"\t~/.ssh\n"},
		EnvPassthrough:  []string{},
	}, SandboxPresence{Enabled: true})
	got = GlobalSandbox()
	if want := []string{"/opt/x", "~/y"}; !reflect.DeepEqual(got.ExtraReadPaths, want) {
		t.Errorf("ExtraReadPaths = %#v, want %#v", got.ExtraReadPaths, want)
	}
	if got.ExtraWritePaths != nil {
		t.Errorf("ExtraWritePaths = %#v, want nil（全是空串等同于没写）", got.ExtraWritePaths)
	}
	if want := []string{"~/.ssh"}; !reflect.DeepEqual(got.DenyPaths, want) {
		t.Errorf("DenyPaths = %#v, want %#v", got.DenyPaths, want)
	}
	if got.EnvPassthrough != nil {
		t.Errorf("EnvPassthrough = %#v, want nil", got.EnvPassthrough)
	}

	// presence：键没出现（SandboxPresence 零值）→ 缺省 true，哪怕传入值写了 false。
	SetGlobalSandbox(SandboxConfig{Enabled: false}, SandboxPresence{})
	if got := GlobalSandbox(); !got.Enabled {
		t.Error("presence 缺失时 Enabled 被读成 false：段里没写 enabled 必须默认开着")
	}
	// 键真的出现了 → 采用传入值。
	SetGlobalSandbox(SandboxConfig{Enabled: false}, SandboxPresence{Enabled: true})
	if got := GlobalSandbox(); got.Enabled {
		t.Error("显式 enabled=false 没生效（逃生门关不掉沙箱）")
	}

	// 深拷贝两向：调用方事后改传入切片、或改 GlobalSandbox 的返回值，都不能动到全局。
	in := []string{"/opt/a"}
	SetGlobalSandbox(SandboxConfig{Enabled: true, ExtraReadPaths: in}, SandboxPresence{Enabled: true})
	in[0] = "/opt/tampered"
	if got := GlobalSandbox(); !reflect.DeepEqual(got.ExtraReadPaths, []string{"/opt/a"}) {
		t.Errorf("全局配置与调用方共享底层数组：ExtraReadPaths = %#v", got.ExtraReadPaths)
	}
	leak := GlobalSandbox()
	leak.ExtraReadPaths[0] = "/opt/tampered"
	leak.Enabled = false
	if again := GlobalSandbox(); !again.Enabled || !reflect.DeepEqual(again.ExtraReadPaths, []string{"/opt/a"}) {
		t.Errorf("GlobalSandbox() 返回的不是拷贝：%#v", again)
	}
}

// sandboxBoolPtr 只为在夹具里表达 raw 层的"这个键写了"。
func sandboxBoolPtr(b bool) *bool { return &b }
