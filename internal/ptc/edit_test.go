package ptc

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

const editSample = `from ptc import emit

def main() -> None:
    total = 0
    for i in range(3):
        total += i
    emit({"total": total})
`

func TestApplyEditsUniqueHit(t *testing.T) {
	out, err := ApplyEdits(editSample, []Edit{{
		Find:    "    total = 0\n",
		Replace: "    total = 10\n",
	}})
	if err != nil {
		t.Fatalf("ApplyEdits：%v", err)
	}
	if out.Applied != 1 {
		t.Errorf("Applied=%d，期望 1", out.Applied)
	}
	if !strings.Contains(out.Content, "    total = 10\n") || strings.Contains(out.Content, "    total = 0\n") {
		t.Errorf("替换没生效：\n%s", out.Content)
	}
	if out.Lines != countLines(editSample) {
		t.Errorf("Lines=%d，期望 %d", out.Lines, countLines(editSample))
	}
	if !strings.Contains(out.Diff, "@@") || !strings.Contains(out.Diff, "-    total = 0") {
		t.Errorf("diff 不是 unified 风格：\n%s", out.Diff)
	}
}

func TestApplyEditsNoMatchHasNearestLine(t *testing.T) {
	_, err := ApplyEdits(editSample, []Edit{{
		Find:    "    total = 999\n",
		Replace: "    total = 1\n",
	}})
	if CodeOf(err) != CodeNoMatch {
		t.Fatalf("期望 NoMatch，得到 %v", err)
	}
	var pe *Error
	if !errors.As(err, &pe) {
		t.Fatalf("错误不是 *Error: %T", err)
	}
	// 最相近的是 `    total = 0`（第 4 行）。
	if !strings.Contains(pe.Hint, "第 4 行") {
		t.Errorf("NoMatch 的 Hint 应报最近似行号 4，得到：%s", pe.Hint)
	}
}

func TestApplyEditsAmbiguousMatchListsAllLines(t *testing.T) {
	src := "x = 1\ny = 2\nx = 1\nz = 3\nx = 1\n"
	_, err := ApplyEdits(src, []Edit{{Find: "x = 1\n", Replace: "x = 2\n"}})
	if CodeOf(err) != CodeAmbiguousMatch {
		t.Fatalf("期望 AmbiguousMatch，得到 %v", err)
	}
	var pe *Error
	if !errors.As(err, &pe) {
		t.Fatalf("错误不是 *Error: %T", err)
	}
	want := []int{1, 3, 5}
	if len(pe.Lines) != len(want) {
		t.Fatalf("Lines=%v，期望 %v", pe.Lines, want)
	}
	for i, line := range want {
		if pe.Lines[i] != line {
			t.Errorf("Lines[%d]=%d，期望 %d", i, pe.Lines[i], line)
		}
	}
	if !strings.Contains(pe.Hint, "3–5 行") {
		t.Errorf("Hint 应提示补充上下文，得到：%s", pe.Hint)
	}
}

func TestApplyEditsBatchIsAtomic(t *testing.T) {
	src := "alpha\nbeta\ngamma\n"
	_, err := ApplyEdits(src, []Edit{
		{Find: "alpha\n", Replace: "ALPHA\n"},
		{Find: "beta\n", Replace: "BETA\n"},
		{Find: "does-not-exist\n", Replace: "X\n"},
	})
	if CodeOf(err) != CodeNoMatch {
		t.Fatalf("第 3 条应报 NoMatch，得到 %v", err)
	}
	// 整批原子：出错时不应回内容（调用方也就不会落盘）。
	out, _ := ApplyEdits(src, []Edit{
		{Find: "alpha\n", Replace: "ALPHA\n"},
		{Find: "nope\n", Replace: "X\n"},
	})
	if out.Content != "" || out.Applied != 0 || out.Diff != "" {
		t.Errorf("失败时应返回零值结果，得到 %+v", out)
	}
}

func TestApplyEditsApplyInOrder(t *testing.T) {
	src := "value = 1\n"
	out, err := ApplyEdits(src, []Edit{
		{Find: "value = 1", Replace: "value = 2"},
		{Find: "value = 2", Replace: "value = 3"}, // 看到的是前一条的结果
	})
	if err != nil {
		t.Fatalf("链式编辑失败：%v", err)
	}
	if out.Content != "value = 3\n" {
		t.Errorf("链式编辑内容=%q，期望 value = 3", out.Content)
	}
	if out.Applied != 2 {
		t.Errorf("Applied=%d，期望 2", out.Applied)
	}
}

func TestApplyEditsEmptyFindIsInvalid(t *testing.T) {
	if _, err := ApplyEdits("x = 1\n", []Edit{{Find: "", Replace: "y"}}); CodeOf(err) != CodeInvalid {
		t.Errorf("空 find 应报 Invalid，得到 %v", err)
	}
}

func TestApplyEditsDiffIsTruncated(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&b, "line_%03d = %d\n", i, i)
	}
	src := b.String()
	var repl strings.Builder
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&repl, "changed_%03d = %d\n", i, i)
	}
	out, err := ApplyEdits(src, []Edit{{Find: src, Replace: repl.String()}})
	if err != nil {
		t.Fatalf("大 diff 编辑失败：%v", err)
	}
	if len(out.Diff) > maxDiffBytes {
		t.Errorf("diff %d 字节超过上限 %d", len(out.Diff), maxDiffBytes)
	}
	if !strings.Contains(out.Diff, "truncated") {
		t.Errorf("截断的 diff 应带 truncated 标记")
	}
	if out.Applied != 1 || !strings.HasPrefix(out.Content, "changed_000") {
		t.Errorf("编辑本身应当完整生效（只有 diff 被截断）")
	}
}
