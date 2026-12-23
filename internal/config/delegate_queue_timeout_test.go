package config

import (
	"testing"
	"time"
)

// delegate_queue_timeout 的三态（与 max_exit_payload_bytes 同一套约定）：
//   - 写了就落到结构体上；
//   - 没写 = 0（由 agents.NormalizeDelegateQueueTimeout 折成默认 10m，不是"不限"）；
//   - 负数在 validate() 里钳成 0（否则它是个当场到期的排队上限，委派一排队就失败）。
func TestLoadFromFile_DelegateQueueTimeout(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders+"\n[agent]\ndelegate_queue_timeout = \"3m\"\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Agent.DelegateQueueTimeout != 3*time.Minute {
		t.Errorf("DelegateQueueTimeout = %v, want 3m", cfg.Agent.DelegateQueueTimeout)
	}

	bare, err := LoadFromFile(writeCfg(t, twoProviders))
	if err != nil {
		t.Fatalf("load bare: %v", err)
	}
	if bare.Agent.DelegateQueueTimeout != 0 {
		t.Errorf("没写这个键时 = %v, want 0（默认折叠在 agents.NormalizeDelegateQueueTimeout）", bare.Agent.DelegateQueueTimeout)
	}

	neg, err := LoadFromFile(writeCfg(t, twoProviders+"\n[agent]\ndelegate_queue_timeout = \"-5s\"\n"))
	if err != nil {
		t.Fatalf("load negative: %v", err)
	}
	if neg.Agent.DelegateQueueTimeout != 0 {
		t.Errorf("负值 = %v, want 0（按未配置处理）", neg.Agent.DelegateQueueTimeout)
	}
}
