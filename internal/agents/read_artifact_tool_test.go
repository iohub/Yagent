package agents

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"yagent/internal/agents/director"
	"yagent/internal/artifact"
)

func saveTestArtifact(t *testing.T, fullText string) artifact.Ref {
	t.Helper()
	t.Setenv("YAGENT_ARTIFACT_ROOT", t.TempDir())
	ref, err := artifact.DefaultStore().Save(director.ComputeProjectID(currentProjectPath()), "coding", "test task", "", fullText)
	if err != nil {
		t.Fatalf("artifact Save failed: %v", err)
	}
	return ref
}

func callReadArtifact(t *testing.T, params map[string]interface{}) string {
	t.Helper()
	out, err := executeReadArtifact(context.Background(), params)
	if err != nil {
		t.Fatalf("executeReadArtifact returned error: %v", err)
	}
	s, ok := out.(string)
	if !ok {
		t.Fatalf("executeReadArtifact returned %T, want string", out)
	}
	return s
}

func multLines(n int) string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d", i+1)
	}
	return strings.Join(lines, "\n")
}

func TestReadArtifactFullRead(t *testing.T) {
	ref := saveTestArtifact(t, multLines(50))
	out := callReadArtifact(t, map[string]interface{}{"id": ref.ID})

	wantHeader := fmt.Sprintf("artifact %s | agent: coding | 50 lines | showing 1-50", ref.ID)
	if !strings.HasPrefix(out, wantHeader) {
		t.Errorf("header mismatch:\nwant prefix: %q\ngot:\n%s", wantHeader, out)
	}
	for i := 1; i <= 50; i++ {
		if !strings.Contains(out, fmt.Sprintf("%2d: line %d", i, i)) {
			t.Errorf("line %d with number prefix missing from output", i)
		}
	}
	if strings.Contains(out, "[more:") {
		t.Errorf("unexpected [more: hint in full read:\n%s", out)
	}
}

func TestReadArtifactPaging(t *testing.T) {
	tests := []struct {
		name     string
		start    interface{}
		maxLines interface{}
	}{
		{"json_float64", float64(10), float64(20)},
		{"programmatic_int", 10, 20},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ref := saveTestArtifact(t, multLines(50))
			out := callReadArtifact(t, map[string]interface{}{
				"id":         ref.ID,
				"start_line": tc.start,
				"max_lines":  tc.maxLines,
			})

			wantHeader := fmt.Sprintf("artifact %s | agent: coding | 50 lines | showing 10-29", ref.ID)
			if !strings.HasPrefix(out, wantHeader) {
				t.Errorf("header mismatch:\nwant prefix: %q\ngot:\n%s", wantHeader, out)
			}
			for i := 10; i <= 29; i++ {
				if !strings.Contains(out, fmt.Sprintf("%2d: line %d", i, i)) {
					t.Errorf("line %d missing from paged output", i)
				}
			}
			if strings.Contains(out, " 9: line 9\n") || strings.Contains(out, "30: line 30\n") {
				t.Errorf("lines outside [10,29] leaked into output")
			}
			wantMore := "[more: 21 lines left; continue with start_line=30]"
			if !strings.Contains(out, wantMore) {
				t.Errorf("more hint mismatch: want %q in output:\n%s", wantMore, out)
			}
		})
	}
}

func TestReadArtifactStartLineOutOfRange(t *testing.T) {
	ref := saveTestArtifact(t, multLines(50))
	out := callReadArtifact(t, map[string]interface{}{
		"id":         ref.ID,
		"start_line": float64(60),
	})

	if strings.Contains(out, "60: line 60") {
		t.Errorf("unexpected content for out-of-range start_line:\n%s", out)
	}
	if !strings.Contains(out, "exceeds total lines") {
		t.Errorf("friendly hint missing:\n%s", out)
	}
	if !strings.Contains(out, "50 lines") {
		t.Errorf("total lines info missing:\n%s", out)
	}
}

func TestReadArtifactMaxLinesClamp(t *testing.T) {
	withReadMaxTokens(t, 0)
	lines := make([]string, 2500)
	for i := range lines {
		lines[i] = fmt.Sprintf("%d", i+1)
	}
	ref := saveTestArtifact(t, strings.Join(lines, "\n"))
	out := callReadArtifact(t, map[string]interface{}{
		"id":        ref.ID,
		"max_lines": float64(3000),
	})

	wantHeader := fmt.Sprintf("artifact %s | agent: coding | 2500 lines | showing 1-2000", ref.ID)
	if !strings.HasPrefix(out, wantHeader) {
		t.Errorf("header mismatch (clamp to 2000 expected):\nwant: %q\ngot:\n%s", wantHeader, out)
	}
	wantMore := "[more: 500 lines left; continue with start_line=2001]"
	if !strings.Contains(out, wantMore) {
		t.Errorf("more hint mismatch: want %q in output", wantMore)
	}
}

func TestReadArtifactInvalidID(t *testing.T) {
	_ = saveTestArtifact(t, multLines(5))

	for _, id := range []string{"../etc/passwd", ""} {
		out := callReadArtifact(t, map[string]interface{}{"id": id})
		if !strings.Contains(out, "invalid artifact id") {
			t.Errorf("id %q: want invalid id text, got:\n%s", id, out)
		}
		if !strings.Contains(out, "请核对委派结果头部中的 artifact id") {
			t.Errorf("id %q: correction hint missing:\n%s", id, out)
		}
	}
}

func TestReadArtifactNotFound(t *testing.T) {
	_ = saveTestArtifact(t, multLines(5))

	out := callReadArtifact(t, map[string]interface{}{"id": "20260101-000000-deadbeef"})
	if !strings.Contains(out, "artifact not found") {
		t.Errorf("want not found text, got:\n%s", out)
	}
}

func TestReadArtifactLongLine(t *testing.T) {
	withReadMaxTokens(t, 0)
	long := strings.Repeat("x", 10000)
	full := "short head\n" + long + "\nshort tail"
	ref := saveTestArtifact(t, full)

	out := callReadArtifact(t, map[string]interface{}{"id": ref.ID})

	if !strings.Contains(out, fmt.Sprintf("[line 2 truncated, %d runes total]", len([]rune(long)))) {
		t.Errorf("truncation marker missing:\n%s", out)
	}
	if runes := len([]rune(out)); runes > 5000 {
		t.Errorf("output too long: %d runes (want <= 5000)", runes)
	}
	if !strings.Contains(out, "1: short head") || !strings.Contains(out, "3: short tail") {
		t.Errorf("short lines corrupted:\n%s", out)
	}
}

func TestReadArtifactLongLineContinue(t *testing.T) {
	withReadMaxTokens(t, 0)
	long := strings.Repeat("x", 10000)
	full := "short head\n" + long + "\nshort tail"
	ref := saveTestArtifact(t, full)

	first := callReadArtifact(t, map[string]interface{}{"id": ref.ID})
	if !strings.Contains(first, "[continue with start_line=2 start_col=4001]") {
		t.Fatalf("长行截断处没有给出续读坐标：\n%s", first)
	}

	all := readArtifactAll(t, ref.ID)
	if got := strings.Count(all, "x"); got != len(long) {
		t.Errorf("续读取回的长行 rune 数 = %d, want %d（长行尾部没取回来？）", got, len(long))
	}
	if !strings.Contains(all, "short tail") {
		t.Errorf("续读后短行 3 丢了：\n%s", all)
	}

	bad := callReadArtifact(t, map[string]interface{}{
		"id":         ref.ID,
		"start_line": float64(2),
		"start_col":  float64(99999),
	})
	if !strings.Contains(bad, "start_col=99999 exceeds line 2 length (10000 runes)") {
		t.Errorf("start_col 越界提示不符：\n%s", bad)
	}
	if !strings.Contains(bad, "Retry with start_col between 1 and 10000") {
		t.Errorf("start_col 越界缺少可操作范围：\n%s", bad)
	}
}

func TestReadArtifactDynamicFullRead(t *testing.T) {
	withReadMaxTokens(t, 0)
	ref := saveTestArtifact(t, multLines(1200))

	out := callReadArtifact(t, map[string]interface{}{
		"id": ref.ID,
	})

	wantHeader := fmt.Sprintf("artifact %s | agent: coding | 1200 lines | showing 1-1200", ref.ID)
	if !strings.HasPrefix(out, wantHeader) {
		t.Errorf("header mismatch:\nwant prefix: %q\ngot:\n%s", wantHeader, out)
	}

	if !strings.Contains(out, "1200: line 1200") {
		t.Error("expected to include last line '1200: line 1200'")
	}

	if strings.Contains(out, "[more:") {
		t.Errorf("expected no [more: hint when full read, but got:\n%s", out)
	}
}

func TestReadArtifactTwoPassRead(t *testing.T) {
	withReadMaxTokens(t, 0)
	lines := make([]string, 4000)
	for i := 0; i < 4000; i++ {
		lines[i] = fmt.Sprintf("%d", i+1)
	}
	fullText := strings.Join(lines, "\n")
	ref := saveTestArtifact(t, fullText)

	out1 := callReadArtifact(t, map[string]interface{}{
		"id": ref.ID,
	})

	wantHeader1 := fmt.Sprintf("artifact %s | agent: coding | 4000 lines | showing 1-2000", ref.ID)
	if !strings.HasPrefix(out1, wantHeader1) {
		t.Errorf("first pass header mismatch:\nwant prefix: %q\ngot:\n%s", wantHeader1, out1)
	}

	if !strings.Contains(out1, "[more: 2000 lines left; continue with start_line=2001]") {
		t.Errorf("expected [more: 2000 lines left; continue with start_line=2001] but got:\n%s", out1)
	}

	out2 := callReadArtifact(t, map[string]interface{}{
		"id":         ref.ID,
		"start_line": float64(2001),
	})

	wantHeader2 := fmt.Sprintf("artifact %s | agent: coding | 4000 lines | showing 2001-4000", ref.ID)
	if !strings.HasPrefix(out2, wantHeader2) {
		t.Errorf("second pass header mismatch:\nwant prefix: %q\ngot:\n%s", wantHeader2, out2)
	}

	if !strings.Contains(out2, "4000: 4000") {
		t.Error("expected to include last line '4000: 4000' in second pass")
	}

	if strings.Contains(out2, "[more:") {
		t.Errorf("expected no [more: hint in second pass, but got:\n%s", out2)
	}
}

func TestReadArtifactRuneBudget(t *testing.T) {
	withReadMaxTokens(t, 0)
	longLine := strings.Repeat("x", 500)
	lines := make([]string, 100)
	for i := 0; i < 100; i++ {
		lines[i] = longLine
	}
	fullText := strings.Join(lines, "\n")
	ref := saveTestArtifact(t, fullText)

	out := callReadArtifact(t, map[string]interface{}{
		"id": ref.ID,
	})

	totalLines := strings.Count(out, "\n")
	if totalLines >= 100 {
		t.Errorf("expected output lines < 100 due to rune budget, but got %d lines", totalLines)
	}

	if !strings.Contains(out, "[more:") {
		t.Errorf("expected [more: hint due to rune budget truncation, but got:\n%s", out)
	}
	if !strings.Contains(out, "continue with start_line=") {
		t.Errorf("expected 'continue with start_line=' in [more: hint, but got:\n%s", out)
	}

	contentLines := totalLines - 1

	if !strings.Contains(out, fmt.Sprintf("showing 1-%d", contentLines)) {
		t.Errorf("expected header showing 1-%d, but got:\n%s", contentLines, out)
	}
}
