package artifact

import (
	"os"
	"strings"
	"testing"
)

// TestSaveWithKindRoundTrip：kind 写进 front-matter，Load / LoadMeta / List 三处都带得出来，
// 且 UpdateSummary（读-改-写）不会把它弄丢。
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

	// 回写摘要是一次 Load → 改 → write：正文与 kind 都必须原样保住。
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

// TestSaveWithoutKindOmitsField：老签名 Save 不写 kind 键（omitempty）——
// 未标注来源的调用方不会被迫编一个 kind，存量读出语义也一字不变。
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

// TestKindConstantsDistinct：三个取值互不重复（将来按 kind 差异化清理时靠它区分来源）。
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
