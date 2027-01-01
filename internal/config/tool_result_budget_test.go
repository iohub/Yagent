package config

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestLoadFromFile_ToolResultMaxTokens(t *testing.T) {
	if DefaultToolResultMaxTokens != 4000 {
		t.Errorf("DefaultToolResultMaxTokens = %d, want 4000", DefaultToolResultMaxTokens)
	}
	for _, arm := range []struct {
		line string
		want int
	}{
		{"", 4000},
		{"tool_result_max_tokens = 0", 0},
		{"tool_result_max_tokens = 1234", 1234},
		{"tool_result_max_tokens = -1", 0},
	} {
		body := twoProviders + fmt.Sprintf("\n[agent]\n%s\n", arm.line)
		cfg, err := LoadFromFile(writeCfg(t, body))
		if err != nil {
			t.Fatalf("line %q: load: %v", arm.line, err)
		}
		if cfg.Agent.ToolResultMaxTokens != arm.want {
			t.Errorf("line %q → ToolResultMaxTokens = %d, want %d", arm.line, cfg.Agent.ToolResultMaxTokens, arm.want)
		}
	}
}

func TestLoadFromFile_ToolResultBudgetDefaultWithoutAgentSection(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Agent.ToolResultMaxTokens != 4000 {
		t.Errorf("没有 [agent] 段时 ToolResultMaxTokens = %d, want 4000", cfg.Agent.ToolResultMaxTokens)
	}
}

func TestSetKeyInSection_ToolResultMaxTokens(t *testing.T) {
	path := writeCfg(t, twoProviders+"\n[agent]\nmeta_retry_count = 7 # keep me\n")

	if err := SetKeyInSection(path, "agent", "tool_result_max_tokens", "2500"); err != nil {
		t.Fatalf("SetKeyInSection: %v", err)
	}
	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatalf("load after write: %v", err)
	}
	if cfg.Agent.ToolResultMaxTokens != 2500 {
		t.Errorf("写回后 ToolResultMaxTokens = %d, want 2500", cfg.Agent.ToolResultMaxTokens)
	}
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	raw := string(rawBytes)
	if !strings.Contains(raw, "meta_retry_count = 7 # keep me") {
		t.Errorf("写回把同段其它行的注释改了：\n%s", raw)
	}
	if err := SetKeyInSection(path, "agent", "tool_result_max_tokens", "0"); err != nil {
		t.Fatalf("SetKeyInSection(2): %v", err)
	}
	cfg, err = LoadFromFile(path)
	if err != nil {
		t.Fatalf("load after second write: %v", err)
	}
	if cfg.Agent.ToolResultMaxTokens != 0 {
		t.Errorf("第二次写回后 ToolResultMaxTokens = %d, want 0（显式 0 = 不限制）", cfg.Agent.ToolResultMaxTokens)
	}
}
