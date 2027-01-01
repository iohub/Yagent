package config

import (
	"testing"
)

func TestLoadFromFile_DelegateQueueTimeoutRemoved(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders+"\n[agent]\ndelegate_queue_timeout = \"3m\"\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Agent.DelegateQueueTimeout != 0 {
		t.Errorf("DelegateQueueTimeout = %v, want 0（键已删除，默认折叠在 agents 侧）", cfg.Agent.DelegateQueueTimeout)
	}
	if _, ok := removedKeyHints["agent.delegate_queue_timeout"]; !ok {
		t.Error("agent.delegate_queue_timeout 不在移除登记表里")
	}
}

func TestLoadFromFile_DelegateQueueTimeoutNegativeIgnored(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders+"\n[agent]\ndelegate_queue_timeout = \"-5s\"\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Agent.DelegateQueueTimeout != 0 {
		t.Errorf("DelegateQueueTimeout = %v, want 0（键已删除）", cfg.Agent.DelegateQueueTimeout)
	}
}
