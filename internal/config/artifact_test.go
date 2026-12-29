package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

// search_max_tokens 的四种写法：0 = 关闭搜索预算（显式）、正数保留、负数回落默认、缺键取默认；
// 而且它与 read_max_tokens 的 presence 互不影响。
func TestArtifactSearchMaxTokensArms(t *testing.T) {
	if DefaultArtifactSearchMaxTokens != 2500 {
		t.Errorf("DefaultArtifactSearchMaxTokens = %d, want 2500", DefaultArtifactSearchMaxTokens)
	}
	cases := []struct {
		name        string
		section     string
		wantSearch  int
		wantReadMax int
	}{
		{"section_without_key", "[artifact]\n", 2500, 2000},
		{"explicit_zero_disables", "[artifact]\nsearch_max_tokens = 0\n", 0, 2000},
		{"positive_kept", "[artifact]\nsearch_max_tokens = 900\n", 900, 2000},
		{"negative_falls_back", "[artifact]\nsearch_max_tokens = -1\n", 2500, 2000},
		// 只写 read_max_tokens：search 取默认，read 的显式 0（legacy kill switch）保留 ——
		// 两个键的 presence 各管各的。
		{"read_only_keeps_search_default", "[artifact]\nread_max_tokens = 0\n", 2500, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loadArtifactCfg(t, tc.section)
			if got := GlobalArtifact().SearchMaxTokens; got != tc.wantSearch {
				t.Errorf("search_max_tokens = %d, want %d", got, tc.wantSearch)
			}
			if got := GlobalArtifact().ReadMaxTokens; got != tc.wantReadMax {
				t.Errorf("read_max_tokens = %d, want %d", got, tc.wantReadMax)
			}
		})
	}
}

// ttl / max_files_per_project：默认 0（不启用删除），正数保留，负数按 0（脏值不生产"当场过期"）。
func TestArtifactGCOptionsArms(t *testing.T) {
	if d := DefaultArtifactConfig(); d.TTL != 0 || d.MaxFilesPerProject != 0 {
		t.Errorf("默认清理阈值 = (ttl=%v, max_files=%d), want (0, 0)（默认不启用删除）",
			d.TTL, d.MaxFilesPerProject)
	}
	cases := []struct {
		name    string
		section string
		wantTTL time.Duration
		wantMax int
	}{
		{"section_without_keys", "[artifact]\n", 0, 0},
		{"absent_section", "", 0, 0},
		{"positive_kept", "[artifact]\nttl = \"720h\"\nmax_files_per_project = 50\n", 720 * time.Hour, 50},
		{"negative_ttl_clamped", "[artifact]\nttl = \"-1h\"\n", 0, 0},
		{"negative_max_clamped", "[artifact]\nmax_files_per_project = -3\n", 0, 0},
		// 两个清理键与两个预算键互不干扰：只写 ttl 不会把 read/search 的默认值顶掉。
		{"ttl_only_keeps_budgets", "[artifact]\nttl = \"24h\"\n", 24 * time.Hour, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loadArtifactCfg(t, tc.section)
			got := GlobalArtifact()
			if got.TTL != tc.wantTTL {
				t.Errorf("ttl = %v, want %v", got.TTL, tc.wantTTL)
			}
			if got.MaxFilesPerProject != tc.wantMax {
				t.Errorf("max_files_per_project = %d, want %d", got.MaxFilesPerProject, tc.wantMax)
			}
			if got.ReadMaxTokens != DefaultArtifactReadMaxTokens {
				t.Errorf("read_max_tokens = %d, want %d", got.ReadMaxTokens, DefaultArtifactReadMaxTokens)
			}
			if got.SearchMaxTokens != DefaultArtifactSearchMaxTokens {
				t.Errorf("search_max_tokens = %d, want %d", got.SearchMaxTokens, DefaultArtifactSearchMaxTokens)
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
		if !strings.Contains(body, "search_max_tokens") {
			t.Errorf("%s 里没有 search_max_tokens（新增键必须能被用户发现）", path)
		}
		// 清理的两个键同理：写进模板，用户才知道 GC 是存在的、默认是关的。
		if !strings.Contains(body, "max_files_per_project") {
			t.Errorf("%s 里没有 max_files_per_project", path)
		}
		if !strings.Contains(body, "ttl") {
			t.Errorf("%s 里没有 ttl", path)
		}
	}
}
