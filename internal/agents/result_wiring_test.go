package agents

import (
	"strings"
	"testing"

	"yagent/internal/artifact"
)

//

func TestFinalizeResultFullLongText(t *testing.T) {
	setArtifactRoot(t)
	text := strings.Repeat("中", 3000)
	got := FinalizeResultFull("repo_agent", "wiring task", newTestExecutor(text))

	if got.ArtifactRef == nil {
		t.Fatal("ArtifactRef = nil, want non-nil for over-budget text (Full variant)")
	}
	if !strings.Contains(got.Summary, "Truncated") {
		t.Errorf("Summary should contain truncation marker, got: %s", got.Summary)
	}
	if !strings.Contains(got.Summary, got.ArtifactRef.ID) {
		t.Errorf("Summary should contain artifact id %s, got: %s", got.ArtifactRef.ID, got.Summary)
	}
	if got.Text != text {
		t.Errorf("Full variant: Text should be the full output, got %d chars, want %d", len(got.Text), len(text))
	}
	if got.Summary == text {
		t.Error("Summary should be truncated, not the full text")
	}
	if len(got.Memory) != 0 {
		t.Errorf("Memory = %d messages, want 0 (empty history)", len(got.Memory))
	}

	full, err := artifact.DefaultStore().LoadFullText("default", got.ArtifactRef.ID)
	if err != nil {
		t.Fatalf("LoadFullText failed: %v", err)
	}
	if full != text {
		t.Errorf("FullText round-trip mismatch: got %d chars, want %d", len(full), len(text))
	}
}

func TestFinalizeResultFullShortText(t *testing.T) {
	setArtifactRoot(t)
	text := strings.Repeat("a", 400)

	gotFull := FinalizeResultFull("repo_agent", "task", newTestExecutor(text))
	if gotFull.ArtifactRef != nil {
		t.Errorf("FinalizeResultFull: ArtifactRef = %+v, want nil (within budget)", gotFull.ArtifactRef)
	}
	if gotFull.Summary != text || gotFull.Text != text {
		t.Error("FinalizeResultFull: short text Summary/Text should equal full text")
	}
}
