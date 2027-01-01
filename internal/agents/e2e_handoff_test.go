package agents

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"yagent/internal/blackboard"
	"yagent/internal/llm"
	"yagent/internal/memory"
)

//
//
//

func exitWithHandoff(text, conclusion string, facts ...[2]string) *llm.Response {
	handoff := map[string]interface{}{"conclusion": conclusion, "status": "ok"}
	if len(facts) > 0 {
		list := make([]map[string]string, 0, len(facts))
		for _, f := range facts {
			list = append(list, map[string]string{"claim": f[0], "where": f[1]})
		}
		handoff["facts"] = list
	}
	args, _ := json.Marshal(map[string]interface{}{"reason": "任务完成", "handoff": handoff})
	return &llm.Response{Choices: []llm.Choice{{
		Content: text,
		ToolCalls: []llm.ToolCall{{
			ID:       "call_exit",
			Type:     "function",
			Function: llm.FunctionCall{Name: "agent_exit", Arguments: string(args)},
		}},
	}}}
}

func marshalArgs(v map[string]interface{}) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

var noteRefRe = regexp.MustCompile(`note:\s*([A-Za-z0-9_\-./]+)`)
var artifactIDRe = regexp.MustCompile(`artifact:\s*([0-9]{8}-[0-9]{6}-[0-9a-f]{8})`)

func mustNoteRef(t *testing.T, text string) string {
	t.Helper()
	m := noteRefRe.FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("委派结果头部没有 note: 字段: %s", truncateForFailure(text))
	}
	return strings.TrimRight(m[1], ".,) ")
}

func mustArtifactID(t *testing.T, text string) string {
	t.Helper()
	m := artifactIDRe.FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("委派结果里没有 artifact id: %s", truncateForFailure(text))
	}
	return m[1]
}

func lastToolContent(msgs []llm.Message, toolName string) string {
	last := ""
	for _, m := range msgs {
		if m.Role == llm.RoleTool && m.ToolName == toolName {
			last = m.Content
		}
	}
	return last
}

func subAgentResult(t *testing.T, history []memory.ChatMessage, toolName string) string {
	t.Helper()
	needle := "[Sub-Agent Result: " + toolName + "]"
	last := ""
	for _, m := range history {
		if strings.Contains(m.Content, needle) {
			last = m.Content
		}
	}
	if last == "" {
		t.Fatalf("会话记忆里没有 %s 的回执（共 %d 条消息）", needle, len(history))
	}
	return last
}

func TestE2E_Handoff_SecondDelegationSeesFirstNote(t *testing.T) {
	workDir := t.TempDir()
	if err := writeFile(t, workDir, "main.go", "package main\n\nfunc main() {}\n"); err != nil {
		t.Fatalf("write main.go: %v", err)
	}

	const (
		deliverable = "仓库里只有一个入口文件，打印后退出。DELIVERABLE-MARKER-7712"
		conclusion  = "CONCLUSION-ONLY-ONE-GO-FILE"
		sessionID   = "e2e-session-A"
	)

	engine := newScripted(map[string][]scriptStep{
		"director": {
			toolCallStep("delegate_repo", map[string]interface{}{"task": "数一下项目里有几个 Go 文件"}),
			toolCallStep("delegate_coding", map[string]interface{}{"task": "CODING-TASK-MARKER 给入口函数加一行注释"}),
		},
		"repo": {
			fixed(exitWithHandoff(deliverable, conclusion, [2]string{"只有 main.go", "main.go:1"})),
		},
		"coding": {
			fixed(exitWithHandoff("已加上注释", "注释已写入")),
		},
	})

	director := newFullChainDirector(t, workDir, engine)
	director.SetBoardScope(sessionID, "e2e-task-A")

	mem := memory.NewConversationMemory(300)
	res, err := director.Run(memory.WithConversationMemory(context.Background(), mem), "先数文件，再加注释")
	if err != nil {
		t.Fatalf("Director.Run: %v", err)
	}

	boardID := blackboard.SanitizeBoardID(sessionID)
	ref := mustNoteRef(t, callTextContaining(t, engine, "[Sub-Agent Result: repo]"))
	note, err := blackboard.ReadNote(boardID, ref)
	if err != nil {
		t.Fatalf("ReadNote(%s,%s): %v", boardID, ref, err)
	}

	if !strings.Contains(note.Body, "DELIVERABLE-MARKER-7712") {
		t.Errorf("便签正文里没有交付物: %q", note.Body)
	}
	if strings.Contains(note.Body, `"finished"`) {
		t.Errorf("便签正文写成了 agent_exit 的 JSON: %q", note.Body)
	}

	if note.Handoff.Conclusion != conclusion {
		t.Errorf("handoff.conclusion = %q, want %q", note.Handoff.Conclusion, conclusion)
	}
	if note.Handoff.Status != "ok" {
		t.Errorf("handoff.status = %q, want ok（枚举只有 ok|partial|error）", note.Handoff.Status)
	}
	if len(note.Handoff.Facts) != 1 || note.Handoff.Facts[0].Where != "main.go:1" {
		t.Errorf("handoff.facts = %+v, want 一条带 where 的论断", note.Handoff.Facts)
	}

	codingText := callTextContaining(t, engine, "CODING-TASK-MARKER")
	if !strings.Contains(codingText, "## Board Index (") {
		t.Errorf("第二次委派没有 Board Index:\n%s", truncateForFailure(codingText))
	}
	if !strings.Contains(codingText, conclusion) {
		t.Errorf("第二次委派看不到上一条结论:\n%s", truncateForFailure(codingText))
	}

	last := lastCallFor(t, engine, "director")
	if !strings.Contains(messagesText(last.Messages), "## Board Index (") {
		t.Error("Director 最后一轮没有 Board Index")
	}

	for _, m := range res.Memory {
		if strings.Contains(m.Content, "## Board Index (") {
			t.Fatalf("Board Index 被写进了会话记忆（它只应存在于这次 LLM 调用的 messages 上）: %s",
				truncateForFailure(m.Content))
		}
	}
}

func TestE2E_Handoff_OversizedResultRoundTripsThroughArtifact(t *testing.T) {
	workDir := t.TempDir()
	if err := writeFile(t, workDir, "big.txt", strings.Repeat("长报告的一行内容。\n", 200)); err != nil {
		t.Fatalf("write: %v", err)
	}

	longDeliverable := strings.Repeat("报告正文行，用于把结果顶出上下文预算。\n", 300) + "\nTAIL-MARKER-44771"
	var artifactID string

	pageStep := func(msgs []llm.Message, _ []llm.ToolDef) *llm.Response {
		last := lastToolContent(msgs, "read_artifact")
		if params := readArtifactNextParams(artifactID, last); params != nil {
			return makeToolCallResponse("read_artifact", mustMarshal(t, params))
		}
		if !strings.Contains(messagesText(msgs), "TAIL-MARKER-44771") {
			t.Errorf("翻页读完 read_artifact 仍没取回全文:\n%s", truncateForFailure(messagesText(msgs)))
		}
		return textResponse("已读到全文并确认结尾")
	}

	directorSteps := []scriptStep{
		toolCallStep("delegate_repo", map[string]interface{}{"task": "生成一份长报告"}),
		func(msgs []llm.Message, _ []llm.ToolDef) *llm.Response {
			artifactID = mustArtifactID(t, messagesText(msgs))
			return makeToolCallResponse("read_artifact",
				mustMarshal(t, map[string]interface{}{"id": artifactID, "start_line": 1}))
		},
		func(msgs []llm.Message, tools []llm.ToolDef) *llm.Response {
			echo := lastToolContent(msgs, "read_artifact")
			if !strings.Contains(echo, "schema for read_artifact was not loaded") {
				t.Errorf("第一次调用 Cold 工具没有拿到 schema 教学回执, got %q", truncateForFailure(echo))
			}
			if !strings.Contains(echo, `"id"`) {
				t.Errorf("教学回执没给出必填参数 id: %s", truncateForFailure(echo))
			}
			if !strings.Contains(echo, `"start_col"`) {
				t.Errorf("教学回执没带上 start_col 参数声明: %s", truncateForFailure(echo))
			}
			if !hasToolNamed(tools, "read_artifact") {
				t.Errorf("取回 schema 之后 read_artifact 没进下一步的 toolDefs: %v", toolNamesOf(tools))
			}
			return makeToolCallResponse("read_artifact",
				mustMarshal(t, map[string]interface{}{"id": artifactID, "start_line": 1}))
		},
	}
	for i := 0; i < 12; i++ {
		directorSteps = append(directorSteps, pageStep)
	}

	engine := newScripted(map[string][]scriptStep{
		"director": directorSteps,
		"repo": {
			fixed(exitWithHandoff(longDeliverable, "CONCLUSION-BIG-REPORT")),
		},
	})

	director := newFullChainDirector(t, workDir, engine)
	director.SetBoardScope("e2e-session-B", "e2e-task-B")

	mem := memory.NewConversationMemory(300)
	res, err := director.Run(memory.WithConversationMemory(context.Background(), mem), "生成并复读长报告")
	if err != nil {
		t.Fatalf("Director.Run: %v", err)
	}

	delegateResult := subAgentResult(t, res.Memory, "delegate_repo")
	if !strings.Contains(delegateResult, "artifact:") {
		t.Errorf("委派结果头部缺 artifact 字段: %s", truncateForFailure(delegateResult))
	}
	if strings.Contains(delegateResult, "TAIL-MARKER-44771") {
		t.Errorf("委派结果把全文塞进了上下文，artifact 没有生效: %s", truncateForFailure(delegateResult))
	}
}

func TestE2E_Handoff_SameBoardAcrossTwoTasks(t *testing.T) {
	workDir := t.TempDir()
	if err := writeFile(t, workDir, "a.txt", "alpha"); err != nil {
		t.Fatalf("write: %v", err)
	}

	const sessionID = "e2e-session-C"
	const firstConclusion = "CONCLUSION-FROM-TASK-1"

	engine1 := newScripted(map[string][]scriptStep{
		"director": {toolCallStep("delegate_repo", map[string]interface{}{"task": "读 a.txt"})},
		"repo":     {fixed(exitWithHandoff("文件内容是 alpha", firstConclusion))},
	})
	d1 := newFullChainDirector(t, workDir, engine1)
	d1.SetBoardScope(sessionID, "task-1")
	if _, err := d1.Run(context.Background(), "任务1"); err != nil {
		t.Fatalf("task1 run: %v", err)
	}

	engine2 := newScripted(map[string][]scriptStep{
		"director": {func(msgs []llm.Message, _ []llm.ToolDef) *llm.Response {
			if !strings.Contains(messagesText(msgs), firstConclusion) {
				t.Errorf("同一会话的新任务看不见上一任务的结论:\n%s", truncateForFailure(messagesText(msgs)))
			}
			return textResponse("任务2完成")
		}},
	})
	d2 := newFullChainDirector(t, workDir, engine2)
	d2.SetBoardScope(sessionID, "task-2")
	if _, err := d2.Run(context.Background(), "任务2"); err != nil {
		t.Fatalf("task2 run: %v", err)
	}

	engine3 := newScripted(map[string][]scriptStep{
		"director": {func(msgs []llm.Message, _ []llm.ToolDef) *llm.Response {
			if strings.Contains(messagesText(msgs), firstConclusion) {
				t.Error("另一个会话的任务看见了本会话的便签（board 作用域串了）")
			}
			return textResponse("任务3完成")
		}},
	})
	d3 := newFullChainDirector(t, workDir, engine3)
	d3.SetBoardScope("e2e-session-D", "task-3")
	if _, err := d3.Run(context.Background(), "任务3"); err != nil {
		t.Fatalf("task3 run: %v", err)
	}
}

func hasToolNamed(defs []llm.ToolDef, name string) bool {
	for _, d := range defs {
		if d.Function.Name == name {
			return true
		}
	}
	return false
}

func toolNamesOf(defs []llm.ToolDef) []string {
	out := make([]string, 0, len(defs))
	for _, d := range defs {
		out = append(out, d.Function.Name)
	}
	return out
}

func mustMarshal(t *testing.T, v map[string]interface{}) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	return string(b)
}
