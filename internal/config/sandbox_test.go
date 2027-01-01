package config

import (
	"reflect"
	"testing"
)

func loadSandboxCfg(t *testing.T, section string) *Config {
	t.Helper()
	t.Cleanup(func() { SetGlobalSandbox(DefaultSandboxConfig(), SandboxPresence{Enabled: true}) })
	cfg, err := LoadFromFile(minimalConfig(t, section))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	return cfg
}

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

func TestSetGlobalSandboxNormalizes(t *testing.T) {
	t.Cleanup(func() { SetGlobalSandbox(DefaultSandboxConfig(), SandboxPresence{Enabled: true}) })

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

	SetGlobalSandbox(SandboxConfig{Enabled: false}, SandboxPresence{})
	if got := GlobalSandbox(); !got.Enabled {
		t.Error("presence 缺失时 Enabled 被读成 false：段里没写 enabled 必须默认开着")
	}
	SetGlobalSandbox(SandboxConfig{Enabled: false}, SandboxPresence{Enabled: true})
	if got := GlobalSandbox(); got.Enabled {
		t.Error("显式 enabled=false 没生效（逃生门关不掉沙箱）")
	}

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

func sandboxBoolPtr(b bool) *bool { return &b }
