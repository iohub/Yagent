package agents

import (
	"encoding/json"
	"strings"
	"testing"

	"yagent/internal/llm"
)

//

type toolCallFixture struct {
	name string
	args map[string]interface{}
}

func assistantCalls(calls ...toolCallFixture) llm.Message {
	m := llm.Message{Role: llm.RoleAssistant}
	for i, c := range calls {
		b, _ := json.Marshal(c.args)
		m.ToolCalls = append(m.ToolCalls, llm.ToolCall{
			ID:       "call_" + string(rune('a'+i)),
			Type:     "function",
			Function: llm.FunctionCall{Name: c.name, Arguments: string(b)},
		})
	}
	return m
}

func toolResult(name, content string) llm.Message {
	return llm.Message{Role: llm.RoleTool, ToolName: name, Content: content}
}

func exitText(items ...map[string]interface{}) string {
	b, _ := json.Marshal(map[string]interface{}{
		"finished": true, "reason": "done", "blueprint": items,
	})
	return string(b)
}

func TestEvidenceSetIncludesSearchResults(t *testing.T) {
	hits := map[string]interface{}{"hits": []interface{}{
		map[string]interface{}{"file_path": "internal/a/a.go", "score": 0.9},
		map[string]interface{}{"file_path": "internal/b/b.go", "score": 0.8},
	}}
	payload, _ := json.Marshal(hits)
	exec := ExecutorResult{
		Text: exitText(map[string]interface{}{
			"section": "modules", "module": "internal/a", "field": "purpose", "claim": "a claim",
		}),
		History: []llm.Message{
			assistantCalls(toolCallFixture{"semantic_search", map[string]interface{}{"query": "alpha"}}),
			toolResult("semantic_search", string(payload)),
		},
	}

	items, files := collectBlueprintSubmission(exec)
	if len(items) != 1 {
		t.Fatalf("提交没被采集: %+v", items)
	}
	joined := strings.Join(files, ",")
	if !strings.Contains(joined, "internal/a/a.go") || !strings.Contains(joined, "internal/b/b.go") {
		t.Errorf("出参侧的命中文件没进证据集（只认入参的校验会误伤这一轮）: %q", joined)
	}
}

func TestEvidenceSetReadsAllPathParams(t *testing.T) {
	calls := []struct {
		tool string
		args map[string]interface{}
		want string
	}{
		{"read_file", map[string]interface{}{"target_file": "internal/a/a.go"}, "internal/a/a.go"},
		{"search_replace_in_file", map[string]interface{}{"path": "internal/b/b.go"}, "internal/b/b.go"},
		{"rename_file", map[string]interface{}{"old_path": "internal/c/c.go", "new_path": "internal/c/d.go"}, "internal/c/c.go"},
		{"print_dir_tree", map[string]interface{}{"paths": []interface{}{"internal/d/d.go"}}, "internal/d/d.go"},
		{"search_by_regex", map[string]interface{}{"regex": "Alpha"}, "internal/e/e.go"},
	}
	msg := assistantCalls()
	for _, c := range calls {
		b, _ := json.Marshal(c.args)
		msg.ToolCalls = append(msg.ToolCalls, llm.ToolCall{
			ID: "id_" + c.want, Type: "function",
			Function: llm.FunctionCall{Name: c.tool, Arguments: string(b)},
		})
	}
	history := []llm.Message{msg}
	history = append(history, toolResult("search_by_regex", "internal/e/e.go:12: func Alpha() {}\n"))

	exec := ExecutorResult{
		Text:    exitText(map[string]interface{}{"section": "gotchas", "claim": "x"}),
		History: history,
	}
	_, files := collectBlueprintSubmission(exec)
	got := strings.Join(files, ",")
	for _, want := range []string{"internal/a/a.go", "internal/b/b.go", "internal/c/c.go", "internal/d/d.go", "internal/e/e.go"} {
		if !strings.Contains(got, want) {
			t.Errorf("证据集少了 %q（该工具的路径参数没被认出来）: %q", want, got)
		}
	}
}

func TestEvidenceCollectedOnlyForRealSubmissions(t *testing.T) {
	history := []llm.Message{
		assistantCalls(toolCallFixture{"read_file", map[string]interface{}{"target_file": "internal/a/a.go"}}),
	}

	items, files := collectBlueprintSubmission(ExecutorResult{
		Text: "一段普通回复，没有 agent_exit", History: history,
	})
	if items != nil || files != nil {
		t.Errorf("非 agent_exit 的文本被当成提交了: items=%v files=%v", items, files)
	}

	items, files = collectBlueprintSubmission(ExecutorResult{
		Text: `{"finished":true,"reason":"done"}`, History: history,
	})
	if len(items) != 0 {
		t.Errorf("没有 blueprint 键却造出了提交: %+v", items)
	}
	if files != nil {
		t.Errorf("没有提交仍然扫了 History（R6 的成本被摊到每一轮）: %v", files)
	}
}

func TestEvidenceIgnoresNonPathToolOutput(t *testing.T) {
	exec := ExecutorResult{
		Text: exitText(map[string]interface{}{"section": "gotchas", "claim": "x"}),
		History: []llm.Message{
			assistantCalls(toolCallFixture{"run_bash", map[string]interface{}{"command": "ls internal/a"}}),
			toolResult("run_bash", "a.go\nfill01.go\n"),
		},
	}
	_, files := collectBlueprintSubmission(exec)
	for _, f := range files {
		if strings.Contains(f, "internal/a") {
			t.Errorf("run_bash 的裸文件名输出被当成了路径证据（会把它们映射到错误的片）: %v", files)
		}
	}
}
