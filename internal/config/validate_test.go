package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeCfg(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

var twoProviders = twoProvidersWithLLM("")

func twoProvidersWithLLM(extraKeys string) string {
	return `[llm]
use_provider = "main"
` + extraKeys + `
[llm.providers.main]
model = "m-main"
api_base_url = "http://127.0.0.1:1"
api_key = "k"

[llm.providers.other]
model = "m-other"
api_base_url = "http://127.0.0.1:1"
api_key = "k"
`
}

func TestLoadFromFile_RequiredFields(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "没有任何 use_provider",
			body: `
[llm.providers.main]
model = "m"
api_base_url = "http://127.0.0.1:1"
api_key = "k"
`,
			want: "use_provider",
		},
		{
			name: "一个 provider 都没配",
			body: "[llm]\nuse_provider = \"main\"\n",
			want: "no providers configured",
		},
		{
			name: "use_provider 指到不存在的名字",
			body: "[llm]\nuse_provider = \"ghost\"\n\n[llm.providers.main]\nmodel = \"m\"\napi_base_url = \"http://127.0.0.1:1\"\napi_key = \"k\"\n",
			want: "provider 'ghost' not found",
		},
		{
			name: "provider 没有 model",
			body: "[llm]\nuse_provider = \"main\"\n\n[llm.providers.main]\napi_base_url = \"http://127.0.0.1:1\"\napi_key = \"k\"\n",
			want: "model must be specified",
		},
		{
			name: "provider 没有 api_key",
			body: "[llm]\nuse_provider = \"main\"\n\n[llm.providers.main]\nmodel = \"m\"\napi_base_url = \"http://127.0.0.1:1\"\n",
			want: "api_key must be specified",
		},
		{
			name: "provider 没有 api_base_url",
			body: "[llm]\nuse_provider = \"main\"\n\n[llm.providers.main]\nmodel = \"m\"\napi_key = \"k\"\n",
			want: "api_base_url must be specified",
		},
		{
			name: "bedrock 命名的 provider 也不再豁免 api_key",
			body: "[llm]\nuse_provider = \"bedrock\"\n\n[llm.providers.bedrock]\nmodel = \"anthropic.claude-v2\"\n",
			want: "api_key must be specified",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadFromFile(writeCfg(t, tc.body))
			if err == nil {
				t.Fatalf("LoadFromFile 接受了非法配置, want 含 %q 的错误", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %q, want 含 %q", err.Error(), tc.want)
			}
			if !strings.Contains(err.Error(), "config validation failed") {
				t.Errorf("err = %q, want 带 \"config validation failed\" 前缀（区分加载失败与校验失败）", err.Error())
			}
		})
	}
}

func TestLoadFromFile_BedrockNoLongerExempted(t *testing.T) {
	broken := writeCfg(t, `
[llm]
use_provider = "bedrock"

[llm.providers.bedrock]
model = "anthropic.claude-v2"
aws_region = "us-west-2"
`)
	if _, err := LoadFromFile(broken); err == nil {
		t.Fatal("只带 aws_region 的 bedrock 配置仍然合法 —— 豁免没删干净")
	} else if !strings.Contains(err.Error(), "api_key") {
		t.Errorf("err = %q, want 点名 api_key", err)
	}

	cfg, err := LoadFromFile(writeCfg(t, `
[llm]
use_provider = "bedrock"

[llm.providers.bedrock]
model = "anthropic.claude-v2"
api_base_url = "https://bedrock-runtime.us-west-2.amazonaws.com/openai/v1"
api_key = "k"
`))
	if err != nil {
		t.Fatalf("指向 OpenAI-compatible 端点的 bedrock 配置应当合法: %v", err)
	}

	if cfg.Agent.DirectorMaxSteps != DefaultMaxSteps.Director {
		t.Errorf("DirectorMaxSteps = %d, want %d", cfg.Agent.DirectorMaxSteps, DefaultMaxSteps.Director)
	}
	if cfg.Agent.CodingMaxSteps != DefaultMaxSteps.Coding {
		t.Errorf("CodingMaxSteps = %d, want %d", cfg.Agent.CodingMaxSteps, DefaultMaxSteps.Coding)
	}
	if cfg.LLM.MaxRetries != DefaultLLMConfig().MaxRetries {
		t.Errorf("LLM.MaxRetries = %d, want %d", cfg.LLM.MaxRetries, DefaultLLMConfig().MaxRetries)
	}
	if cfg.Browser.Mode != DefaultBrowserConfig().Mode {
		t.Errorf("Browser.Mode = %q, want %q（缺省没填等于新能力被静默关闭）",
			cfg.Browser.Mode, DefaultBrowserConfig().Mode)
	}
	if cfg.Browser.CDPTimeout < MinBrowserCDPTimeout {
		t.Errorf("Browser.CDPTimeout = %v, want ≥ 下限 %v", cfg.Browser.CDPTimeout, MinBrowserCDPTimeout)
	}
	if cfg.TUI.Keybindings.Edit.SubmitTask == "" {
		t.Error("TUI 键位没有被归一化，界面快捷键会全部失效")
	}
	if cfg.EnhancedCommander.ToolResultKeepTokens != 200 {
		t.Errorf("ToolResultKeepTokens = %d, want 200", cfg.EnhancedCommander.ToolResultKeepTokens)
	}
	if !cfg.EnhancedCommander.EnableUltimateCompression {
		t.Error("没写 enable_ultimate_compression 时第三档 = false, want 缺省为开")
	}
}

func TestLoadFromFile_AppliesDefaultsForAbsentSections(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders))
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if got, want := cfg.Agent, DefaultMaxSteps; got.DirectorMaxSteps != want.Director ||
		got.CodingMaxSteps != want.Coding || got.RepoMaxSteps != want.Repo ||
		got.ChatMaxSteps != want.Chat || got.DevOpsMaxSteps != want.DevOps ||
		got.BrowserMaxSteps != want.Browser ||
		got.MetaRetryCount != want.MetaRetry {
		t.Errorf("max steps 未全部归一化: %+v", got)
	}

	custom, err := LoadFromFile(writeCfg(t, twoProviders+"[agent.max_steps]\ncoding = 7\n"))
	if err != nil {
		t.Fatalf("load custom: %v", err)
	}
	if custom.Agent.CodingMaxSteps != 7 {
		t.Errorf("CodingMaxSteps = %d, want 保留用户写的 7", custom.Agent.CodingMaxSteps)
	}
	if custom.Agent.DirectorMaxSteps != DefaultMaxSteps.Director {
		t.Errorf("同段里没写的 DirectorMaxSteps = %d, want 默认 %d",
			custom.Agent.DirectorMaxSteps, DefaultMaxSteps.Director)
	}

	if cfg.LLM.MaxRetries != DefaultLLMConfig().MaxRetries {
		t.Errorf("MaxRetries = %d, want %d", cfg.LLM.MaxRetries, DefaultLLMConfig().MaxRetries)
	}
	if cfg.LLM.FallbackMaxRetries != cfg.LLM.MaxRetries {
		t.Errorf("FallbackMaxRetries = %d, want 跟随 MaxRetries=%d", cfg.LLM.FallbackMaxRetries, cfg.LLM.MaxRetries)
	}
	withRetries, err := LoadFromFile(writeCfg(t, twoProvidersWithLLM("max_retries = 9\n")))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if withRetries.LLM.FallbackMaxRetries != 9 {
		t.Errorf("max_retries=9 时 FallbackMaxRetries = %d, want 9", withRetries.LLM.FallbackMaxRetries)
	}

	if cfg.LLM.CircuitBreakerThreshold != 0 || cfg.LLM.CircuitBreakerResetTimeout != 0 {
		t.Errorf("熔断默认值 = (%d, %v), want (0, 0)",
			cfg.LLM.CircuitBreakerThreshold, cfg.LLM.CircuitBreakerResetTimeout)
	}
	if cfg.LLM.FirstByteTimeout != DefaultLLMFirstByteTimeout {
		t.Errorf("FirstByteTimeout = %v, want 默认 %v", cfg.LLM.FirstByteTimeout, DefaultLLMFirstByteTimeout)
	}

	neg, err := LoadFromFile(writeCfg(t, twoProviders+"[agent]\ndelegate_total_timeout = \"-1m\"\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if neg.Agent.DelegateIdleTimeout != 0 {
		t.Errorf("delegate_idle_timeout = %v, want 0（键已删除，只留派生路径）", neg.Agent.DelegateIdleTimeout)
	}
	if neg.Agent.DelegateTotalTimeout >= 0 {
		t.Errorf("负 delegate_total_timeout = %v, want 保持负值（显式禁用总上限的哨兵）", neg.Agent.DelegateTotalTimeout)
	}

	if !cfg.GitCheckpoint.Enabled || cfg.GitCheckpoint.AgentBranchPrefix != "agent" {
		t.Errorf("[git_checkpoint] 缺省没有被填成 DefaultGitCheckpointConfig(): %+v", cfg.GitCheckpoint)
	}
	partial, err := LoadFromFile(writeCfg(t, twoProviders+"[git_checkpoint]\nenable = true\nagent_branch_prefix = \"agent/\"\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !partial.GitCheckpoint.Enabled {
		t.Error("[git_checkpoint] enabled=true 被整段默认覆盖掉了")
	}
	if partial.GitCheckpoint.AgentBranchPrefix != "agent/" {
		t.Errorf("AgentBranchPrefix = %q, want 保留 agent/", partial.GitCheckpoint.AgentBranchPrefix)
	}

	off, err := LoadFromFile(writeCfg(t, twoProviders+"[git_checkpoint]\nenable = false\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if off.GitCheckpoint.Enabled {
		t.Error("[git_checkpoint] enabled = false 被顶回 true（段级存在性判定失效）")
	}
	if off.GitCheckpoint.AgentBranchPrefix != DefaultGitCheckpointConfig().AgentBranchPrefix {
		t.Errorf("前缀 = %q, want 空值仍兜默认（否则会拼出 /<session> 这种坏分支名）",
			off.GitCheckpoint.AgentBranchPrefix)
	}

	for i, key := range []string{cfg.TUI.Keybindings.Edit.Tab1, cfg.TUI.Keybindings.Edit.Tab9} {
		want := []string{"alt+1", "alt+9"}[i]
		if key != want {
			t.Errorf("Tab 键位 = %q, want %q", key, want)
		}
	}

	if !cfg.Routing.IsAuto() {
		t.Error("[routing] 缺省时 IsAuto() = false, want true")
	}
	fixed, err := LoadFromFile(writeCfg(t, twoProviders+"[llm.routing]\nmode = \"fixed\"\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if fixed.Routing.IsAuto() {
		t.Error("mode=fixed 时 IsAuto() = true")
	}
}

func TestLoadFromFile_CompressionLevel(t *testing.T) {
	cases := []struct {
		name         string
		body         string
		wantCtx      bool
		wantUltimate bool
	}{
		{"缺省", "", true, true},
		{"full", "[compression]\nlevel = \"full\"\n", true, true},
		{"soft", "[compression]\nlevel = \"soft\"\n", true, false},
		{"off", "[compression]\nlevel = \"off\"\n", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadFromFile(writeCfg(t, twoProviders+tc.body))
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if got := cfg.EnhancedCommander.EnableContextCompression; got != tc.wantCtx {
				t.Errorf("EnableContextCompression = %v, want %v", got, tc.wantCtx)
			}
			if got := cfg.EnhancedCommander.EnableUltimateCompression; got != tc.wantUltimate {
				t.Errorf("EnableUltimateCompression = %v, want %v", got, tc.wantUltimate)
			}
			if cfg.EnhancedCommander.ToolResultKeepTokens != 200 {
				t.Errorf("ToolResultKeepTokens = %d, want 200（键已删除，由 validate 回填默认）",
					cfg.EnhancedCommander.ToolResultKeepTokens)
			}
		})
	}
}

func TestLoadFromFile_EnhancedCommanderSectionIsRemoved(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders+"[enhanced_commander]\nenable_context_compression = false\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !cfg.EnhancedCommander.EnableContextCompression {
		t.Error("旧段 [enhanced_commander] 被解码进来了 —— 它应该已经整节删除")
	}
	if _, ok := removedKeyHints["enhanced_commander"]; !ok {
		t.Error("enhanced_commander 不在移除表里：旧配置里残留它会被静默当成没写")
	}
}

func TestLoadFromFile_CompressionThresholds(t *testing.T) {
	t.Run("写了正数", func(t *testing.T) {
		cfg, err := LoadFromFile(writeCfg(t, twoProviders+
			"[compression]\nlevel = \"soft\"\ncontext_compression_threshold = 300000\ntool_result_keep_tokens = 500\n"))
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if got := cfg.EnhancedCommander.ContextCompressionThreshold; got != 300000 {
			t.Errorf("ContextCompressionThreshold = %d, want 300000", got)
		}
		if got := cfg.EnhancedCommander.ToolResultKeepTokens; got != 500 {
			t.Errorf("ToolResultKeepTokens = %d, want 500", got)
		}
		if !cfg.EnhancedCommander.EnableContextCompression || cfg.EnhancedCommander.EnableUltimateCompression {
			t.Errorf("level=\"soft\" 折成了 (%v,%v), want (true,false)",
				cfg.EnhancedCommander.EnableContextCompression, cfg.EnhancedCommander.EnableUltimateCompression)
		}
	})

	t.Run("写了零与没写同义", func(t *testing.T) {
		cfg, err := LoadFromFile(writeCfg(t, twoProviders+
			"[compression]\nlevel = \"full\"\ncontext_compression_threshold = 0\ntool_result_keep_tokens = 0\n"))
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if got := cfg.EnhancedCommander.ContextCompressionThreshold; got != 0 {
			t.Errorf("ContextCompressionThreshold = %d, want 0（0 = 取代码默认）", got)
		}
		if got := cfg.EnhancedCommander.ToolResultKeepTokens; got != 200 {
			t.Errorf("ToolResultKeepTokens = %d, want 200（validate 回填）", got)
		}
	})

	t.Run("负数也当没写", func(t *testing.T) {
		cfg, err := LoadFromFile(writeCfg(t, twoProviders+
			"[compression]\ncontext_compression_threshold = -1\ntool_result_keep_tokens = -5\n"))
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if got := cfg.EnhancedCommander.ContextCompressionThreshold; got != 0 {
			t.Errorf("ContextCompressionThreshold = %d, want 0", got)
		}
		if got := cfg.EnhancedCommander.ToolResultKeepTokens; got != 200 {
			t.Errorf("ToolResultKeepTokens = %d, want 200", got)
		}
	})
}

func TestLoadConfigSameAsLoadFromFile(t *testing.T) {
	path := writeCfg(t, "[llm]\nuse_provider = \"ghost\"\n")
	if _, err := LoadConfig(path); err == nil {
		t.Error("LoadConfig 跳过了校验")
	}
	if _, err := LoadFromFile(path); err == nil {
		t.Error("LoadFromFile 跳过了校验")
	}

	if _, err := LoadFromFile(filepath.Join(t.TempDir(), "nope.toml")); err == nil {
		t.Error("LoadFromFile 对不存在的文件返回了 nil error")
	}
}

func TestEnsureConfigExistsDoesNotOverwrite(t *testing.T) {
	path := writeCfg(t, "# 用户自己的配置\n")
	created, err := EnsureConfigExists(path)
	if err != nil {
		t.Fatalf("EnsureConfigExists: %v", err)
	}
	if created {
		t.Error("已存在的配置被报告成\"本次生成\"，会把老用户领进引导页")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if string(got) != "# 用户自己的配置\n" {
		t.Errorf("已存在的配置被覆盖成了 %d 字节的模板", len(got))
	}

	fresh := filepath.Join(t.TempDir(), "sub", "config.toml")
	created, err = EnsureConfigExists(fresh)
	if err != nil {
		t.Fatalf("生成缺失的配置: %v", err)
	}
	if !created {
		t.Error("新建模板后 created = false，首启引导不会触发")
	}
	st, err := os.Stat(fresh)
	if err != nil || st.Size() == 0 {
		t.Fatalf("模板没有生成: err=%v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Errorf("生成的模板权限 = %o, want 600", perm)
	}
}
