package config

import (
	"testing"
)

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

func TestLoadFromFile_MaxExitPayloadBytesNegativeIgnored(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders+"\n[agent]\nmax_exit_payload_bytes = -1\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Agent.MaxExitPayloadBytes != 0 {
		t.Errorf("MaxExitPayloadBytes = %d, want 0", cfg.Agent.MaxExitPayloadBytes)
	}
}
