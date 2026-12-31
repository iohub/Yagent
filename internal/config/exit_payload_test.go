package config

import (
	"testing"
)

// max_exit_payload_bytes 已从 TOML 删除（schema v2）：Config 字段保留但恒为 0，
// 由 agents.NormalizeMaxExitPayloadBytes 折成默认 32768。写了也没人读 —— 这条用例
// 钉住"键不在了"以及它进了移除登记表。
func TestLoadFromFile_MaxExitPayloadBytesRemoved(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders+"\n[agent]\nmax_exit_payload_bytes = 1024\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Agent.MaxExitPayloadBytes != 0 {
		t.Errorf("MaxExitPayloadBytes = %d, want 0（键已删除，由 agents 折成默认 32768）",
			cfg.Agent.MaxExitPayloadBytes)
	}
	if _, ok := removedKeyHints["agent.max_exit_payload_bytes"]; !ok {
		t.Error("agent.max_exit_payload_bytes 不在移除登记表里")
	}
}

// 负数同样读不到（旧实现把负数钳成 0 = 取默认）。
func TestLoadFromFile_MaxExitPayloadBytesNegativeIgnored(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders+"\n[agent]\nmax_exit_payload_bytes = -1\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Agent.MaxExitPayloadBytes != 0 {
		t.Errorf("MaxExitPayloadBytes = %d, want 0", cfg.Agent.MaxExitPayloadBytes)
	}
}
