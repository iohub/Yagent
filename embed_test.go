package main

import (
	"testing"

	"yagent/internal/models"
)

func TestEmbeddedModelCatalog(t *testing.T) {
	if err := models.Load(distDataFS); err != nil {
		t.Fatalf("models.Load(distDataFS) error = %v", err)
	}

	for _, model := range []string{
		"qwen3-coder-plus",
		"deepseek-v4-pro",
		"Qwen3-30B-A3B",
		"Qwen3.8-27B-GSQ-RCO",
	} {
		if got := models.ContextWindow(model); got <= 0 {
			t.Errorf("ContextWindow(%q) = %d, want > 0", model, got)
		}
	}

	if dotted, dashed := models.ContextWindow("claude-sonnet-4.5"), models.ContextWindow("anthropic/claude-sonnet-4-5"); dotted != dashed || dotted <= 0 {
		t.Errorf("ContextWindow(\"claude-sonnet-4.5\") = %d, want == ContextWindow(\"anthropic/claude-sonnet-4-5\") = %d (both > 0)", dotted, dashed)
	}

	if got := models.ContextWindow("totally-unrelated-zzz"); got != 0 {
		t.Errorf("ContextWindow(\"totally-unrelated-zzz\") = %d, want 0", got)
	}
}
