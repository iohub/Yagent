package ptc

import (
	"fmt"
	"testing"
)

func TestBudgetIssuesSortsByLine(t *testing.T) {
	issues := []Issue{
		{Kind: "B", Message: "m3", Line: 30, Col: 2, Hint: "h"},
		{Kind: "A", Message: "m1", Line: 5, Col: 9, Hint: "h"},
		{Kind: "C", Message: "m2", Line: 5, Col: 1, Hint: "h"},
	}
	d := BudgetIssues(issues, 20, 4096)
	if len(d.Issues) != 3 || d.Elided != 0 {
		t.Fatalf("期望 3 条不截断，得到 %d 条 / elided=%d", len(d.Issues), d.Elided)
	}
	if d.Issues[0].Line != 5 || d.Issues[0].Col != 1 {
		t.Errorf("按 (line, col) 排序失败：%+v", d.Issues)
	}
	if d.Issues[2].Line != 30 {
		t.Errorf("最大行应在最后：%+v", d.Issues)
	}
	// 原切片不被改写（调用方可能还要用）。
	if issues[0].Line != 30 {
		t.Errorf("BudgetIssues 改写了入参顺序")
	}
}

func TestBudgetIssuesTruncatesByCountAndBytes(t *testing.T) {
	var issues []Issue
	for i := 1; i <= 10; i++ {
		issues = append(issues, Issue{Kind: "Structure", Message: fmt.Sprintf("第 %d 条", i), Line: i, Col: 1, Hint: "hint"})
	}
	d := BudgetIssues(issues, 3, 4096)
	if len(d.Issues) != 3 {
		t.Fatalf("maxCount=3 应保留 3 条，得到 %d", len(d.Issues))
	}
	if d.Elided != 7 {
		t.Errorf("Elided=%d，期望 7", d.Elided)
	}
	// 字节预算：一条诊断的 JSON 约 100 字节，给 250 字节 → 只能留 1–2 条。
	d2 := BudgetIssues(issues, 20, 250)
	if len(d2.Issues) == 0 {
		t.Fatalf("maxBytes 再小也要至少留第一条")
	}
	if len(d2.Issues) >= 10 {
		t.Errorf("maxBytes=250 不该保留全部 10 条（得到 %d）", len(d2.Issues))
	}
	if d2.Elided == 0 {
		t.Errorf("被字节预算砍掉的条目应计入 Elided")
	}
}

func TestBudgetIssuesEmpty(t *testing.T) {
	d := BudgetIssues(nil, 20, 4096)
	if len(d.Issues) != 0 || d.Elided != 0 {
		t.Errorf("空输入应得到零值 Diagnostics，得到 %+v", d)
	}
}
