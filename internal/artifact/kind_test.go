package artifact

import (
	"os"
	"strings"
	"testing"
)

func TestSaveWithKindRoundTrip(t *testing.T) {
	s := mustDefaultStore(t)
	ref, err := s.SaveWithKind("p", "coding", "task", "summary", "body\nline2", KindToolOutput)
	if err != nil {
		t.Fatalf("SaveWithKind: %v", err)
	}

	full, err := s.Load("p", ref.ID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if full.Kind != KindToolOutput {
		t.Errorf("Load().Kind = %q, want %q", full.Kind, KindToolOutput)
	}

	meta, err := s.LoadMeta("p", ref.ID)
	if err != nil {
		t.Fatalf("LoadMeta: %v", err)
	}
	if meta.Kind != KindToolOutput {
		t.Errorf("LoadMeta().Kind = %q, want %q", meta.Kind, KindToolOutput)
	}

	list, err := s.List("p")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].Kind != KindToolOutput {
		t.Errorf("List() = %+v, want one entry with kind %q", list, KindToolOutput)
	}

	if err := s.UpdateSummary("p", ref.ID, "new summary"); err != nil {
		t.Fatalf("UpdateSummary: %v", err)
	}
	after, err := s.Load("p", ref.ID)
	if err != nil {
		t.Fatalf("Load after UpdateSummary: %v", err)
	}
	if after.Kind != KindToolOutput {
		t.Errorf("UpdateSummary 之后 Kind = %q, want %q", after.Kind, KindToolOutput)
	}
	if after.FullText != "body\nline2" {
		t.Errorf("UpdateSummary 之后正文 = %q, want 原文", after.FullText)
	}
}

func TestSaveWithoutKindOmitsField(t *testing.T) {
	s := mustDefaultStore(t)
	ref, err := s.Save("p", "coding", "task", "summary", "body")
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	_, path, err := s.artifactPath("p", ref.ID)
	if err != nil {
		t.Fatalf("artifactPath: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if strings.Contains(string(raw), "kind") {
		t.Errorf("front-matter 里出现了 kind 键（kind 为空时应当被 omitempty 省掉）：\n%s", raw)
	}
	meta, err := s.LoadMeta("p", ref.ID)
	if err != nil {
		t.Fatalf("LoadMeta: %v", err)
	}
	if meta.Kind != "" {
		t.Errorf("LoadMeta().Kind = %q, want 空串", meta.Kind)
	}
}

func TestKindConstantsDistinct(t *testing.T) {
	kinds := map[string]bool{
		KindDelegateResult: true,
		KindToolOutput:     true,
		KindTelemetry:      true,
	}
	if len(kinds) != 3 {
		t.Errorf("kind 常量有重复：%v", kinds)
	}
	if KindDelegateResult != "delegate_result" || KindToolOutput != "tool_output" || KindTelemetry != "telemetry" {
		t.Errorf("kind 取值被改了：%q %q %q", KindDelegateResult, KindToolOutput, KindTelemetry)
	}
}
