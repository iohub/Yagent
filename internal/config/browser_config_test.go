package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func minimalConfig(t *testing.T, extraSection string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	content := `
[llm]
use_provider = "p"

[llm.providers.p]
model = "m"
api_base_url = "http://127.0.0.1:1"
api_key = "k"
` + extraSection
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestBrowserDefaultsWhenSectionAbsent(t *testing.T) {
	cfg, err := LoadFromFile(minimalConfig(t, ""))
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	b := cfg.Browser
	if !b.Enabled {
		t.Error("missing [browser] section must default to enabled, not silently disable the agent")
	}
	if b.Mode != "headless" {
		t.Errorf("mode = %q, want headless", b.Mode)
	}
	if b.CDPPortBase != 9333 {
		t.Errorf("cdp_port_base = %d, want 9333 (避开上游硬扫的 9222/9223)", b.CDPPortBase)
	}
	if b.CDPTimeout < MinBrowserCDPTimeout || b.CommandTimeout <= b.CDPTimeout {
		t.Errorf("timeouts not floored: cdp=%s command=%s", b.CDPTimeout, b.CommandTimeout)
	}
	if len(b.DeniedDomains) == 0 {
		t.Error("private-network denial list must not be empty by default")
	}
}

func TestBrowserExplicitDisableIsRespected(t *testing.T) {
	cfg, err := LoadFromFile(minimalConfig(t, `
[browser]
enable = false
`))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Browser.Enabled {
		t.Error("an explicit [browser] enable=false must stay disabled")
	}
	if cfg.Browser.MaxOutputBytes <= 0 || cfg.Browser.DialogPolicy == "" {
		t.Errorf("partial section should still be filled: %+v", cfg.Browser)
	}
}

func TestBrowserRemovedKeysAreReportedAndIgnored(t *testing.T) {
	path := minimalConfig(t, `
[browser]
enabled = false
cdp_timeout = "1s"
command_timeout = "2s"
max_chrome = 3
`)
	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !cfg.Browser.Enabled {
		t.Error("[browser] enabled（旧名）必须被忽略：enable 缺省 true")
	}
	if cfg.Browser.CDPTimeout != DefaultBrowserConfig().CDPTimeout {
		t.Errorf("cdp_timeout（已删除）不该改变生效值: got %s want %s",
			cfg.Browser.CDPTimeout, DefaultBrowserConfig().CDPTimeout)
	}

	md, err := toml.DecodeFile(path, &rawConfig{})
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	reports := strings.Join(removedKeyReports(md), "; ")
	for _, want := range []string{"browser.enabled", "browser →"} {
		if !strings.Contains(reports, want) {
			t.Errorf("removedKeyReports 里没有 %s: %s", want, reports)
		}
	}
}

func TestBrowserLegacyOnlySectionKeepsDefaults(t *testing.T) {
	cfg, err := LoadFromFile(minimalConfig(t, `
[browser]
headless = true
browser_path = "/bin/google-chrome"
`))
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if !cfg.Browser.Enabled {
		t.Error("a [browser] section holding only stale keys must fall back to defaults, not disable the agent")
	}
	if cfg.Browser.Mode != "headless" || cfg.Browser.DialogPolicy == "" {
		t.Errorf("defaults should be applied to the legacy section: %+v", cfg.Browser)
	}
	if cfg.Browser.CommandTimeout <= cfg.Browser.CDPTimeout {
		t.Errorf("timeouts must be floored: cdp=%s command=%s", cfg.Browser.CDPTimeout, cfg.Browser.CommandTimeout)
	}
}

func TestBrowserMixedSectionKeepsExplicitDisable(t *testing.T) {
	cfg, err := LoadFromFile(minimalConfig(t, `
[browser]
enable = false
mode = "headful"
`))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Browser.Enabled {
		t.Error("a configured section with enable=false must stay disabled")
	}
	if cfg.Browser.Mode != "headful" {
		t.Errorf("mode = %q, want headful", cfg.Browser.Mode)
	}
}

func TestBrowserTimeoutFloors(t *testing.T) {
	cfg, err := LoadFromFile(minimalConfig(t, ""))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Browser.CDPTimeout < MinBrowserCDPTimeout {
		t.Errorf("cdp_timeout = %s, want >= %s", cfg.Browser.CDPTimeout, MinBrowserCDPTimeout)
	}
	if cfg.Browser.CommandTimeout <= cfg.Browser.CDPTimeout {
		t.Errorf("command_timeout (%s) must exceed cdp_timeout (%s)",
			cfg.Browser.CommandTimeout, cfg.Browser.CDPTimeout)
	}
	if cfg.Browser.CommandTimeout < MinBrowserCommandTimeout {
		t.Errorf("command_timeout = %s, want >= %s", cfg.Browser.CommandTimeout, MinBrowserCommandTimeout)
	}
}
