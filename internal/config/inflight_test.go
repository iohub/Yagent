package config

import (
	"testing"
)

func TestLoadFromFile_MaxInFlightRequests(t *testing.T) {
	if DefaultMaxInFlightRequests != 8 {
		t.Errorf("DefaultMaxInFlightRequests = %d, want 8", DefaultMaxInFlightRequests)
	}
	for _, arm := range []struct {
		line string
		want int
	}{
		{"", 8},
		{"max_in_flight_requests = 0", 0},
		{"max_in_flight_requests = 3", 3},
		{"max_in_flight_requests = -1", 8},
	} {
		body := twoProvidersWithLLM(arm.line + "\n")
		cfg, err := LoadFromFile(writeCfg(t, body))
		if err != nil {
			t.Fatalf("line %q: load: %v", arm.line, err)
		}
		if cfg.LLM.MaxInFlightRequests != arm.want {
			t.Errorf("line %q → MaxInFlightRequests = %d, want %d", arm.line, cfg.LLM.MaxInFlightRequests, arm.want)
		}
	}
}

func TestLoadFromFile_InFlightDefaultWithoutLLMSection(t *testing.T) {
	cfg, err := LoadFromFile(writeCfg(t, twoProviders))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.LLM.MaxInFlightRequests != 8 {
		t.Errorf("没有 [llm] 段时 MaxInFlightRequests = %d, want 8", cfg.LLM.MaxInFlightRequests)
	}
}
