package agents

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"yagent/internal/blackboard"
	"yagent/internal/blueprint"
	"yagent/internal/memory"
)

func commitWithBlueprint(t *testing.T, withSnapshot bool) *BlueprintCommit {
	t.Helper()
	_, snap := blueprintProject(t)
	src := &testBlueprintSource{root: t.TempDir() + "/blueprint"}
	if withSnapshot {
		src.snap = snap
	}
	view := NewBlueprintView(src, "repo", true, 4000, 1500, nil)
	c := NewBlueprintCommit(view)
	if c == nil {
		t.Fatalf("钩子没建出来")
	}
	return c
}

func TestNoSubmissionNoteNamesTheMissingExit(t *testing.T) {
	c := commitWithBlueprint(t, true)
	res := AgentResult{
		Text:   "internal/a 是算法片……（一段直接结束的报告）",
		Memory: openedMemoryOf("internal/a/a.go"),
	}
	got := c.noSubmissionNote(res)
	for _, want := range []string{"agent_exit", "internal/a"} {
		if !strings.Contains(got, want) {
			t.Errorf("回执少了 %q，实得: %q", want, got)
		}
	}
	if !strings.Contains(got, "纯文本") {
		t.Errorf("纯文本收尾这条判据没说出来: %q", got)
	}
}

func TestNoSubmissionNoteDistinguishesEmptyArray(t *testing.T) {
	c := commitWithBlueprint(t, true)
	res := AgentResult{
		Text:   `{"finished":true,"reason":"done"}`,
		Memory: openedMemoryOf("internal/a/a.go"),
	}
	got := c.noSubmissionNote(res)
	if !strings.Contains(got, "blueprint[]") {
		t.Errorf("该说清是数组为空: %q", got)
	}
	if strings.Contains(got, "纯文本") {
		t.Errorf("走了 agent_exit 却被告知其没走: %q", got)
	}
}

func TestNoSubmissionNoteStaysSilentWhenIrrelevant(t *testing.T) {
	if got := commitWithBlueprint(t, false).noSubmissionNote(AgentResult{
		Text: "x", Memory: openedMemoryOf("internal/a/a.go"),
	}); got != "派生还没就绪" {
		t.Errorf("没派生时该说明派生没就绪, 实得 %q", got)
	}

	c := commitWithBlueprint(t, true)
	if got := c.noSubmissionNote(AgentResult{Text: "x"}); got != "" {
		t.Errorf("这一轮没读过任何目录时不该记这条账: %q", got)
	}
	if got := NewBlueprintCommit(nil); got != nil {
		t.Errorf("没有视图时钩子不该存在")
	}
	if (*BlueprintCommit)(nil).noSubmissionNote(AgentResult{Text: "x"}) != "" {
		t.Errorf("nil 接收者必须安全")
	}
}

func openedMemoryOf(paths ...string) []memory.ChatMessage {
	var calls []memory.ToolCallData
	for i, p := range paths {
		args, _ := json.Marshal(map[string]interface{}{"target_file": p})
		calls = append(calls, memory.ToolCallData{
			ID:   "c" + string(rune('0'+i)),
			Type: "function",
			Function: memory.ToolCallFunction{
				Name:      "read_file",
				Arguments: args,
			},
		})
	}
	return []memory.ChatMessage{{
		Type:      memory.MessageTypeAssistant,
		ToolCalls: calls,
	}}
}

//

func exitedResult(items []blueprint.FoldItem, opened ...string) AgentResult {
	return AgentResult{
		Text:          `{"finished":true,"reason":"done"}`,
		Deliverable:   "这是交付物正文。",
		Summary:       "这是交付物正文。",
		Memory:        openedMemoryOf(opened...),
		Blueprint:     items,
		EvidenceFiles: opened,
	}
}

func TestCommitAccountNamesEachRejectionReason(t *testing.T) {
	c := commitWithBlueprint(t, true)
	res := exitedResult([]blueprint.FoldItem{{
		Section: "modules", Module: "internal/a", Field: "purpose",
		Claim: "a claim about a module this run never opened", Where: "internal/a/a.go",
	}}, "internal/b/b.go")
	account := c.Commit(context.Background(), "Repo-Agent", res)
	for _, want := range []string{"提交 1 条", "写入 0 条", "outside-evidence-set", "internal/a"} {
		if !strings.Contains(account, want) {
			t.Errorf("账目少了 %q，实得: %q", want, account)
		}
	}
}

func TestCommitAccountOnLandedSubmission(t *testing.T) {
	c := commitWithBlueprint(t, true)
	res := exitedResult([]blueprint.FoldItem{{
		Section: "modules", Module: "internal/a", Field: "purpose",
		Claim: "holds the fixture algorithms", Where: "internal/a/a.go",
	}}, "internal/a/a.go")
	account := c.Commit(context.Background(), "Repo-Agent", res)
	if !strings.Contains(account, "写入 1 条") {
		t.Errorf("落地账目不对: %q", account)
	}
	if strings.Contains(account, "拒收") {
		t.Errorf("没有拒收时不该提拒收: %q", account)
	}
}

func TestCommitAccountStaysSilentWhenUnwired(t *testing.T) {
	var nilCommit *BlueprintCommit
	if got := nilCommit.Commit(context.Background(), "Repo-Agent", exitedResult(nil)); got != "" {
		t.Errorf("nil 钩子说话了: %q", got)
	}
	src := &testBlueprintSource{root: "", snap: nil}
	view := NewBlueprintView(src, "repo", true, 4000, 1500, nil)
	c := NewBlueprintCommit(view)
	if c == nil {
		t.Fatalf("钩子该建出来（root 为空是运行期判据，不是构造判据）")
	}
	res := exitedResult([]blueprint.FoldItem{{Section: "modules", Module: "internal/a", Field: "purpose", Claim: "x"}})
	if got := c.Commit(context.Background(), "Repo-Agent", res); got != "" {
		t.Errorf("没有存储根时不该说话: %q", got)
	}
}

func TestBlueprintAccountReachesDirectorTextAndNote(t *testing.T) {
	res := AgentResult{
		Deliverable:      "这是交付物正文。",
		Summary:          "这是交付物正文。",
		BlueprintAccount: "蓝图：提交 4 条，写入 0 条；拒收 4 条：outside-evidence-set（片：internal/tui）",
	}
	out := FormatForDirector("delegate_repo", res, "", 0)
	if !strings.Contains(out, "[blueprint] 蓝图：提交 4 条") {
		t.Errorf("Director 的工具输出少了账目:\n%s", out)
	}

	a := newResumeTestDirector(t)
	a.SetBoardScope("bp-account-"+strings.ReplaceAll(t.Name(), "/", "_"), "bp-account-task")
	ref := a.writeDelegateNote("repo_agent", "delegate_repo", "讲一下架构", res, nil)
	if ref == "" {
		t.Fatal("便签没落")
	}
	note, err := blackboard.ReadNote(a.boardID, ref)
	if err != nil {
		t.Fatalf("ReadNote(%s): %v", ref, err)
	}
	if !strings.Contains(note.Body, "> [blueprint] 蓝图：提交 4 条") {
		t.Errorf("便签正文尾部少了账目:\n%s", note.Body)
	}
	if !strings.Contains(note.Body, "这是交付物正文") {
		t.Errorf("尾注挤掉了交付物正文:\n%s", note.Body)
	}
	if strings.Contains(note.Handoff.Conclusion, "蓝图：") {
		t.Errorf("conclusion 冒充了账目: %q", note.Handoff.Conclusion)
	}
}
