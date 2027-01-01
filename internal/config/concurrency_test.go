package config

import (
	"os"
	"testing"
)

func TestConcurrencyEnabledKillSwitch(t *testing.T) {
	for _, arm := range []struct {
		value string
		set   bool
		want  bool
	}{
		{set: false, want: true},
		{value: "0", set: true, want: false},
		{value: "1", set: true, want: true},
		{value: "", set: true, want: true},
		{value: "false", set: true, want: true},
		{value: "00", set: true, want: true},
	} {
		if arm.set {
			t.Setenv("YAGENT_CONCURRENCY", arm.value)
		} else {
			t.Setenv("YAGENT_CONCURRENCY", "placeholder")
			if err := os.Unsetenv("YAGENT_CONCURRENCY"); err != nil {
				t.Fatalf("unsetenv: %v", err)
			}
		}
		if got := ConcurrencyEnabled(); got != arm.want {
			t.Errorf("YAGENT_CONCURRENCY=%q（set=%v）→ ConcurrencyEnabled() = %v, want %v",
				arm.value, arm.set, got, arm.want)
		}
	}
}

func TestLoadFromFile_MaxParallelDelegations(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders+"\n[agent]\nmax_parallel_delegations = 3\nmax_parallel_readonly_tools = 5\n"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Agent.MaxParallelDelegations != 3 {
		t.Errorf("MaxParallelDelegations = %d, want 3", cfg.Agent.MaxParallelDelegations)
	}
	if cfg.Agent.MaxParallelReadOnlyTools != 5 {
		t.Errorf("相邻的只读批键被写坏了：MaxParallelReadOnlyTools = %d, want 5", cfg.Agent.MaxParallelReadOnlyTools)
	}

	bare, err := LoadFromFile(writeCfg(t, twoProviders))
	if err != nil {
		t.Fatalf("load bare: %v", err)
	}
	if bare.Agent.MaxParallelDelegations != 0 {
		t.Errorf("没写这个键时 = %d, want 0（由 agents 折成默认）", bare.Agent.MaxParallelDelegations)
	}
}
