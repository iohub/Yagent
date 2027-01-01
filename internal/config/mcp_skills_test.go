package config

//

import (
	"reflect"
	"strings"
	"testing"
)

func loadMCPCfg(t *testing.T, section string) *Config {
	t.Helper()
	t.Cleanup(func() {
		SetGlobalMCP(DefaultMCPConfig(), MCPPresence{})
	})
	cfg, err := LoadFromFile(minimalConfig(t, section))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	return cfg
}

func loadSkillsCfg(t *testing.T, section string) *Config {
	t.Helper()
	t.Cleanup(func() {
		SetGlobalSkills(DefaultSkillsConfig(), SkillsPresence{})
	})
	cfg, err := LoadFromFile(minimalConfig(t, section))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	return cfg
}

func TestMCPConfigDefaultsWhenSectionAbsent(t *testing.T) {
	cfg := loadMCPCfg(t, "")
	d := DefaultMCPConfig()

	if !reflect.DeepEqual(cfg.MCP, d) {
		t.Errorf("cfg.MCP = %+v, want 默认 %+v（归一化后不留零值）", cfg.MCP, d)
	}
	active := GlobalMCP()
	if !active.Enable {
		t.Error("整段缺省被读成 Enable=false —— 外部工具会静默整体退出")
	}
	if active.StartupTimeout != d.StartupTimeout || active.ReconnectBackoff != d.ReconnectBackoff {
		t.Errorf("超时 = %v/%v, want 默认 %v/%v", active.StartupTimeout, active.ReconnectBackoff, d.StartupTimeout, d.ReconnectBackoff)
	}
	if active.MaxReconnects != d.MaxReconnects || active.MaxToolsPerServer != d.MaxToolsPerServer {
		t.Errorf("上限 = %d/%d, want 默认 %d/%d", active.MaxReconnects, active.MaxToolsPerServer, d.MaxReconnects, d.MaxToolsPerServer)
	}
	if !active.StatusLine {
		t.Error("status_line 缺省必须是 true：没有它，模型看不见 server 为什么缺失")
	}
	if !MCPEnabled() {
		t.Error("MCPEnabled() = false，但配置里根本没提过这个特性")
	}
}

func TestMCPConfigEnableFalseIsHonored(t *testing.T) {
	loadMCPCfg(t, "\n[mcp]\nmax_tools_per_server = 12\n")
	if !GlobalMCP().Enable {
		t.Error("写了 [mcp] 段但没写 enable，被当成关掉（坑 26）")
	}
	if GlobalMCP().MaxToolsPerServer != 12 {
		t.Errorf("max_tools_per_server = %d, want 12", GlobalMCP().MaxToolsPerServer)
	}

	loadMCPCfg(t, "\n[mcp]\nenable = false\nstatus_line = false\nmax_tools_per_server = 12\n")
	active := GlobalMCP()
	if active.Enable {
		t.Error("显式 enable = false 没有生效")
	}
	if active.StatusLine {
		t.Error("显式 status_line = false 没有生效")
	}
	if MCPEnabled() {
		t.Error("MCPEnabled() 在 enable=false 时仍为真")
	}
}

func TestMCPEnabledKillSwitch(t *testing.T) {
	t.Cleanup(func() {
		SetGlobalMCP(DefaultMCPConfig(), MCPPresence{})
	})
	SetGlobalMCP(DefaultMCPConfig(), MCPPresence{Section: true, Enable: true})

	for _, value := range []string{"1", "", "false", "off"} {
		t.Setenv("YAGENT_MCP", value)
		if !MCPEnabled() {
			t.Errorf("YAGENT_MCP=%q 关掉了机制，want 只认精确的 \"0\"", value)
		}
	}
	t.Setenv("YAGENT_MCP", "0")
	if MCPEnabled() {
		t.Error("YAGENT_MCP=0 没有关掉机制")
	}
}

func TestMCPServerNameValidation(t *testing.T) {
	cases := []struct {
		name    string
		section string
		pointAt string
	}{
		{
			name:    "duplicate",
			section: "\n[mcp]\n[[mcp.servers]]\nname = \"dup\"\ncommand = \"x\"\n[[mcp.servers]]\nname = \"dup\"\ncommand = \"y\"\n",
			pointAt: "duplicate server name",
		},
		{
			name:    "illegal char",
			section: "\n[mcp]\n[[mcp.servers]]\nname = \"My Server\"\ncommand = \"x\"\n",
			pointAt: "must match",
		},
		{
			name:    "reserved name",
			section: "\n[mcp]\n[[mcp.servers]]\nname = \"codeseek\"\ncommand = \"x\"\n",
			pointAt: "reserved",
		},
		{
			name:    "missing command",
			section: "\n[mcp]\n[[mcp.servers]]\nname = \"npx-one\"\n",
			pointAt: "command is required",
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(func() { SetGlobalMCP(DefaultMCPConfig(), MCPPresence{}) })
			_, err := LoadFromFile(minimalConfig(t, tc.section))
			if err == nil {
				t.Fatalf("配置应该被拒收（%s）", tc.name)
			}
			if !strings.Contains(err.Error(), tc.pointAt) {
				t.Errorf("err = %v, want 含 %q（点名哪一个 server）", err, tc.pointAt)
			}
		})
	}

	cfg := loadMCPCfg(t, `
[mcp]
[[mcp.servers]]
name = "github"
command = "npx"
args = ["-y", "server-github"]
env = { TOKEN = "x" }
enabled = false
allow_write = true
read_only = ["list_issues"]
tools = ["list_issues"]
exclude = ["delete_repo"]
request_timeout = 9
`)
	if len(cfg.MCP.Servers) != 1 {
		t.Fatalf("servers = %d, want 1", len(cfg.MCP.Servers))
	}
	s := cfg.MCP.Servers[0]
	if s.IsEnabled() {
		t.Error("enabled = false 没有生效（指针判据）")
	}
	if s.Command != "npx" || len(s.Args) != 2 || s.Env["TOKEN"] != "x" || s.RequestTimeout != 9 {
		t.Errorf("server 字段 = %+v, want 原样到达", s)
	}
	if !s.AllowWrite || len(s.ReadOnly) != 1 || len(s.Tools) != 1 || len(s.Exclude) != 1 {
		t.Errorf("策略字段 = %+v, want 原样到达", s)
	}
	cfg = loadMCPCfg(t, "\n[mcp]\n[[mcp.servers]]\nname = \"plain\"\ncommand = \"x\"\n")
	if !cfg.MCP.Servers[0].IsEnabled() {
		t.Error("没写 enabled 的 server 被当成禁用")
	}
}

func TestSkillsConfigDefaultsWhenSectionAbsent(t *testing.T) {
	cfg := loadSkillsCfg(t, "")
	if !reflect.DeepEqual(cfg.Skills, DefaultSkillsConfig()) {
		t.Errorf("cfg.Skills = %+v, want 默认 %+v", cfg.Skills, DefaultSkillsConfig())
	}
	active := GlobalSkills()
	if !active.Enable {
		t.Error("整段缺省被读成 Enable=false")
	}
	if got := strings.Join(active.InjectInto, ","); got != "director,coding,repo,chat" {
		t.Errorf("inject_into = %q", got)
	}
	if !reflect.DeepEqual(active.Dirs, DefaultSkillsConfig().Dirs) {
		t.Errorf("dirs = %v, want 默认（nil = 只用两级标准目录）", active.Dirs)
	}
	if !SkillsEnabled() || !SkillsInjectedInto("coding") {
		t.Error("SkillsEnabled/SkillsInjectedInto 在缺省配置下应为真")
	}
}

func TestSkillsRemovedKeysAreReportedAndIgnored(t *testing.T) {
	loadSkillsCfg(t, "\n[skills]\ninject_into = []\ncatalog_max_tokens = 5\nbody_max_tokens = 7\n")
	active := GlobalSkills()
	if got := strings.Join(active.InjectInto, ","); got != "director,coding,repo,chat" {
		t.Errorf("inject_into（已删除）不该改变生效值: %q", got)
	}
	if active.CatalogMaxTokens != DefaultSkillsConfig().CatalogMaxTokens ||
		active.BodyMaxTokens != DefaultSkillsConfig().BodyMaxTokens ||
		active.CatalogLineChars != DefaultSkillsConfig().CatalogLineChars {
		t.Errorf("被删的预算键必须取默认值: %+v", active)
	}
}

func TestSkillsConfigEachKeyChangesBehavior(t *testing.T) {
	loadSkillsCfg(t, `
[skills]
enable = false
dirs = ["/tmp/skills-a", "/tmp/skills-b"]
`)
	active := GlobalSkills()
	if active.Enable {
		t.Error("enable 没生效")
	}
	if SkillsEnabled() {
		t.Error("SkillsEnabled() 在 enable=false 时仍为真")
	}
	if !reflect.DeepEqual(active.Dirs, []string{"/tmp/skills-a", "/tmp/skills-b"}) {
		t.Errorf("dirs = %v", active.Dirs)
	}
	if active.CatalogMaxTokens != DefaultSkillsConfig().CatalogMaxTokens ||
		active.CatalogLineChars != DefaultSkillsConfig().CatalogLineChars ||
		active.BodyMaxTokens != DefaultSkillsConfig().BodyMaxTokens {
		t.Errorf("预算 = %d/%d/%d, want 代码默认 %d/%d/%d",
			active.CatalogMaxTokens, active.CatalogLineChars, active.BodyMaxTokens,
			DefaultSkillsConfig().CatalogMaxTokens, DefaultSkillsConfig().CatalogLineChars,
			DefaultSkillsConfig().BodyMaxTokens)
	}

	loadSkillsCfg(t, "\n[skills]\nenable = false\n")
	active = GlobalSkills()
	if active.CatalogMaxTokens != DefaultSkillsConfig().CatalogMaxTokens {
		t.Errorf("<=0 应归默认，得到 %d", active.CatalogMaxTokens)
	}

	loadSkillsCfg(t, "\n[skills]\nenable = false\n")
	t.Setenv("YAGENT_SKILLS", "0")
	if SkillsEnabled() {
		t.Error("YAGENT_SKILLS=0 没有关掉机制")
	}
	t.Setenv("YAGENT_SKILLS", "false")
	loadSkillsCfg(t, "\n[skills]\nenable = true\n")
	if !SkillsEnabled() {
		t.Error("YAGENT_SKILLS=false 被当成关掉，want 只认精确的 \"0\"")
	}
}
