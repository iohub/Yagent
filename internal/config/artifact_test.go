package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// loadArtifactCfg 加载一份最小配置（可选附加段），测试结束恢复全局缺省。
func loadArtifactCfg(t *testing.T, section string) *Config {
	t.Helper()
	t.Cleanup(func() { SetGlobalArtifact(DefaultArtifactConfig(), ArtifactPresence{}) })
	cfg, err := LoadFromFile(minimalConfig(t, section))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	return cfg
}

// [artifact] 整节已删除，但 Config.Artifact 与全局单例仍然是 read_artifact /
// search_artifact / 启动 GC 的取值来源 —— 它必须恒定落在默认值上。
func TestArtifactDefaultsWhenSectionAbsent(t *testing.T) {
	cfg := loadArtifactCfg(t, "")

	if cfg.Artifact != DefaultArtifactConfig() {
		t.Errorf("cfg.Artifact = %+v, want %+v", cfg.Artifact, DefaultArtifactConfig())
	}
	// 期望值写字面量 2000 而不是只引常量：把默认值改成 0 这条照样绿，而"默认走 token 预算"
	// 正是它要守住的东西（与 TestLoadFromFile_ToolResultMaxTokens 同一套写法）。
	if got := GlobalArtifact().ReadMaxTokens; got != 2000 {
		t.Errorf("effective read_max_tokens = %d, want default 2000", got)
	}
	if DefaultArtifactReadMaxTokens != 2000 {
		t.Errorf("DefaultArtifactReadMaxTokens = %d, want 2000", DefaultArtifactReadMaxTokens)
	}
	if DefaultArtifactSearchMaxTokens != 2500 {
		t.Errorf("DefaultArtifactSearchMaxTokens = %d, want 2500", DefaultArtifactSearchMaxTokens)
	}
}

// [artifact] 的四个键（read_max_tokens / search_max_tokens / ttl / max_files_per_project）
// 已从 schema 删除：写了也不再生效，而且必须被 removedKeyReports 点名。
func TestArtifactRemovedKeysAreReportedAndIgnored(t *testing.T) {
	path := minimalConfig(t, `
[artifact]
read_max_tokens = 0
search_max_tokens = 1
ttl = "1h"
max_files_per_project = 2
`)
	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Artifact != DefaultArtifactConfig() {
		t.Errorf("被删键不该改变生效值: %+v", cfg.Artifact)
	}
	if got := GlobalArtifact(); got != DefaultArtifactConfig() {
		t.Errorf("全局 artifact = %+v, want %+v", got, DefaultArtifactConfig())
	}

	md, err := toml.DecodeFile(path, &rawConfig{})
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if reports := strings.Join(removedKeyReports(md), "; "); !strings.Contains(reports, "artifact") {
		t.Errorf("removedKeyReports 里没有 [artifact]: %s", reports)
	}
}

// 模板是用户发现一组键存在的唯一入口：两份模板都不能再写 [artifact]（写了没人读）。
func TestArtifactSectionIsGoneFromTemplates(t *testing.T) {
	for _, path := range []string{"default_config.toml", filepath.Join("..", "..", "config", "config.toml")} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Logf("跳过 %s: %v", path, err)
			continue
		}
		if strings.Contains(string(raw), "[artifact]") {
			t.Errorf("%s 里还留着已删除的 [artifact] 段", path)
		}
	}
}
