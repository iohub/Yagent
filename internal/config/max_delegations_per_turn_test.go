package config

import (
	"testing"
)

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
