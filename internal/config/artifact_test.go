package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func loadArtifactCfg(t *testing.T, section string) *Config {
	t.Helper()
	t.Cleanup(func() { SetGlobalArtifact(DefaultArtifactConfig(), ArtifactPresence{}) })
	cfg, err := LoadFromFile(minimalConfig(t, section))
	if err != nil {
		t.Fatalf("LoadFromFile: %v", err)
	}
	return cfg
}

func TestArtifactDefaultsWhenSectionAbsent(t *testing.T) {
	cfg := loadArtifactCfg(t, "")

	if cfg.Artifact != DefaultArtifactConfig() {
		t.Errorf("cfg.Artifact = %+v, want %+v", cfg.Artifact, DefaultArtifactConfig())
	}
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
