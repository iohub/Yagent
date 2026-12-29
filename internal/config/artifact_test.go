package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// loadArtifactCfg 加载一份带指定 [artifact] 段的最小配置，测试结束恢复全局缺省。
func loadArtifactCfg(t *testing.T, section string) *Config {
	t.Helper()
	t.Cleanup(func() { SetGlobalArtifact(DefaultArtifactConfig(), ArtifactPresence{}) })
	cfg, err := LoadFromFile(minimalConfig(t, section))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	return cfg
}

// 老配置没有 [artifact] 段：必须落到默认 2000 token（零值会被误读成 0 = 退回旧 rune 行为）。
func TestArtifactDefaultsWhenSectionAbsent(t *testing.T) {
	cfg := loadArtifactCfg(t, "")

	if cfg.artifactSectionDefined {
		t.Error("artifactSectionDefined = true, want false for a config without the section")
	}
	if cfg.Artifact != (ArtifactConfig{}) {
		t.Errorf("raw decode = %+v, want all zero (TOML filled nothing)", cfg.Artifact)
	}
	if got := GlobalArtifact().ReadMaxTokens; got != 2000 {
		t.Errorf("effective read_max_tokens = %d, want default 2000", got)
	}
	// 期望值写字面量 2000 而不是只引常量：把默认值改成 0 这条照样绿，而"默认走 token 预算"
	// 正是它要守住的东西（与 TestLoadFromFile_ToolResultMaxTokens 同一套写法）。
	if DefaultArtifactReadMaxTokens != 2000 {
		t.Errorf("DefaultArtifactReadMaxTokens = %d, want 2000", DefaultArtifactReadMaxTokens)
	}
}

// read_max_tokens 的 0 是 kill switch（退回旧 rune 分页），而"没写这个键"解析出来同样是 0 ——
// presence 必须把它们分开。四种写法各自落成什么数在这里钉死。
func TestArtifactReadMaxTokensArms(t *testing.T) {
	cases := []struct {
		name        string
		section     string
		want        int
		wantSection bool
	}{
		// 空表（只有段头没有键）与整段缺省同一档：sectionHasDecodedKey 数的是"解出来的键"。
		{"section_without_key", "[artifact]\n", 2000, false},
		{"explicit_zero_is_legacy", "[artifact]\nread_max_tokens = 0\n", 0, true},
		{"positive_kept", "[artifact]\nread_max_tokens = 750\n", 750, true},
		{"negative_falls_back", "[artifact]\nread_max_tokens = -5\n", 2000, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadArtifactCfg(t, tc.section)
			if cfg.artifactSectionDefined != tc.wantSection {
				t.Errorf("artifactSectionDefined = %v, want %v", cfg.artifactSectionDefined, tc.wantSection)
			}
			if got := GlobalArtifact().ReadMaxTokens; got != tc.want {
				t.Errorf("read_max_tokens = %d, want %d", got, tc.want)
			}
		})
	}
}

// 模板是用户发现这组键存在的唯一入口：两份模板都必须写上 [artifact] 与 read_max_tokens。
func TestArtifactSectionIsInTemplates(t *testing.T) {
	for _, path := range []string{"default_config.toml", filepath.Join("..", "..", "config", "config.toml")} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Logf("跳过 %s: %v", path, err)
			continue
		}
		body := string(raw)
		if !strings.Contains(body, "[artifact]") {
			t.Errorf("%s 里没有 [artifact] 段", path)
		}
		if !strings.Contains(body, "read_max_tokens") {
			t.Errorf("%s 里没有 read_max_tokens（写了没人读/能读但没人发现都算静默）", path)
		}
	}
}
