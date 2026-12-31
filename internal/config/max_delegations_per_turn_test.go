package config

import (
	"testing"
)

// [agent] max_delegations_per_turn 已从 TOML 删除（schema v2）：一个 turn 内的
// delegate_* 次数不再设闸门，Config 字段恒为默认值 0（=不限制，等于旧行为的默认）。
// 负数曾经被 validate() 拒收；现在键读不到，负值也只是一个无读者的 undecoded 键。
func TestMaxDelegationsPerTurnRemoved(t *testing.T) {
	if DefaultMaxDelegationsPerTurn != 0 {
		t.Errorf("DefaultMaxDelegationsPerTurn = %d, want 0（默认不限制）", DefaultMaxDelegationsPerTurn)
	}

	for _, arm := range []struct {
		name string
		body string
	}{
		{"整段 [agent] 都没写", twoProviders},
		{"写了正数", twoProviders + "\n[agent]\nmax_delegations_per_turn = 3\n"},
		{"写了负数", twoProviders + "\n[agent]\nmax_delegations_per_turn = -1\n"},
		{"显式写 0", twoProviders + "\n[agent]\nmax_delegations_per_turn = 0\n"},
	} {
		t.Run(arm.name, func(t *testing.T) {
			cfg, err := LoadFromFile(writeCfg(t, arm.body))
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if cfg.Agent.MaxDelegationsPerTurn != 0 {
				t.Errorf("MaxDelegationsPerTurn = %d, want 0（键已删除）", cfg.Agent.MaxDelegationsPerTurn)
			}
		})
	}

	if _, ok := removedKeyHints["agent.max_delegations_per_turn"]; !ok {
		t.Error("agent.max_delegations_per_turn 不在移除登记表里")
	}
}
