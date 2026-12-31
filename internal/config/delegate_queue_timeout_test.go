package config

import (
	"testing"
)

// delegate_queue_timeout 已从 TOML 删除（schema v2）：字段保留但永远停在 0，
// 由 agents.NormalizeDelegateQueueTimeout 折成默认 10m。这条用例钉住"键不在了"，
// 同时钉住它进了移除登记表（旧配置残留会被点名，而不是静默当成生效）。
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

// 负值同样不再有语义：键读不到，字段恒为 0（旧实现把它钳成 0）。
func TestLoadFromFile_DelegateQueueTimeoutNegativeIgnored(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders+"\n[agent]\ndelegate_queue_timeout = \"-5s\"\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Agent.DelegateQueueTimeout != 0 {
		t.Errorf("DelegateQueueTimeout = %v, want 0（键已删除）", cfg.Agent.DelegateQueueTimeout)
	}
}
