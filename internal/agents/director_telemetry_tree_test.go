package agents

//
//
//

import (
	"context"
	"strings"
	"testing"
	"time"

	"yagent/internal/llm"
	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
)

var treeSpanKinds = map[string]bool{
	"internal": true, "client": true, "server": true, "producer": true, "consumer": true,
}

func TestE2E_ScriptedTelemetrySpanTree(t *testing.T) {
	dir := t.TempDir()
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	workDir := t.TempDir()
	if err := writeFile(t, workDir, "main.go", "package main\n\nfunc main() {}\n"); err != nil {
		t.Fatalf("write main.go: %v", err)
	}

	engine := newScripted(map[string][]scriptStep{
		"director": {
			toolCallStep("delegate_repo", map[string]interface{}{"task": "分析项目结构"}),
			fixed(textResponse("分析完成")),
		},
		"repo": {
			treeTwoReadOnlyCallsStep(),
			fixed(exitWithHandoff("项目结构分析完成", "根目录只有 main.go", [2]string{"只有 main.go", "main.go:1"})),
		},
	})

	traced := llm.NewTracingEngine(engine, "scripted")
	director := newFullChainDirector(t, workDir, traced)
	director.SetBoardScope("e2e-session-telemetry-tree", "e2e-task-telemetry-tree")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := director.Run(ctx, "请分析项目结构"); err != nil {
		t.Fatalf("director.Run: %v", err)
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("telemetry.Shutdown: %v", err)
	}

	spans := treeSpans(t, readExecutorTelemetryLines(t, dir))
	if len(spans) == 0 {
		t.Fatal("遥测落盘了但一条 span 都没有 —— 埋点或落盘没生效")
	}

	root := treeRoot(t, spans)
	rootID, _ := root["span_id"].(string)
	rootTrace, _ := root["trace_id"].(string)
	if rootID == "" {
		t.Fatalf("root span 没有 span_id: %v", root)
	}
	if rootTrace == "" {
		t.Fatal("root span 没有 trace_id")
	}
	if root["parent_id"] != "" {
		t.Errorf("root.parent_id = %v, want 空（根 span 不得挂到别人下面）", root["parent_id"])
	}
	if got, want := root["name"], genai.SpanNameInvokeAgent("director"); got != want {
		t.Errorf("root.name = %v, want %v", got, want)
	}

	byID := make(map[string]map[string]any, len(spans))
	for i, sp := range spans {
		id, _ := sp["span_id"].(string)
		if id == "" {
			t.Errorf("第 %d 个 span（%v）没有 span_id", i, sp["name"])
			continue
		}
		if _, dup := byID[id]; dup {
			t.Errorf("span_id 重复：%s（name=%v）—— 父子关系将无法唯一确定", id, sp["name"])
			continue
		}
		byID[id] = sp
		if name, _ := sp["name"].(string); strings.TrimSpace(name) == "" {
			t.Errorf("span %s 的 name 为空", id)
		}
		if kind, _ := sp["kind"].(string); !treeSpanKinds[kind] {
			t.Errorf("span %s（%v）的 kind = %q 不在合法集合里", id, sp["name"], kind)
		}
		if got, _ := sp["trace_id"].(string); got != rootTrace {
			t.Errorf("span %s（%v）的 trace_id = %q, want %q（一次 task 一条 trace）",
				id, sp["name"], got, rootTrace)
		}
	}

	orphans := 0
	for _, sp := range spans {
		pid, _ := sp["parent_id"].(string)
		if pid == "" {
			if sid, _ := sp["span_id"].(string); sid != rootID {
				orphans++
				t.Errorf("span %v（%s）既不是 root 也没有 parent_id —— 孤儿 span", sp["name"], sid)
			}
			continue
		}
		if _, ok := byID[pid]; !ok {
			orphans++
			t.Errorf("span %v 的 parent_id = %q 不在本次 span 集合里 —— 孤儿 span", sp["name"], pid)
		}
	}

	var chats, tools int
	var subAgents []map[string]any
	for _, sp := range spans {
		switch treeOperation(sp) {
		case genai.OperationChat:
			chats++
			treeAssertChatShape(t, sp)
		case genai.OperationExecuteTool:
			tools++
			treeAssertExecuteToolShape(t, sp)
		case genai.OperationInvokeAgent:
			if id, _ := sp["span_id"].(string); id == rootID {
				continue
			}
			subAgents = append(subAgents, sp)
		}
	}
	if chats < 2 {
		t.Errorf("chat span = %d, want ≥ 2（Director 一次 + 子 Agent 至少一次）；已落 span：%s",
			chats, treeSpanNames(spans))
	}
	if tools < 1 {
		t.Errorf("execute_tool span = %d, want ≥ 1（委派本身也是一次工具调用）；已落 span：%s",
			tools, treeSpanNames(spans))
	}
	if len(subAgents) == 0 {
		t.Fatalf("没有任何子 invoke_agent span；已落 span：%s", treeSpanNames(spans))
	}

	for _, sub := range subAgents {
		attrs := treeAttrs(sub)
		name, _ := attrs[genai.AttrAgentName].(string)
		if name == "" {
			t.Errorf("子 invoke_agent（%v）缺 %s", sub["name"], genai.AttrAgentName)
		}
		if name == "director" {
			t.Errorf("子 invoke_agent 的 %s = director（一条 task 只有根 span 才是 director）", genai.AttrAgentName)
		}
		if _, has := attrs[genai.AttrAgentInvocationRoot]; has {
			t.Errorf("子 invoke_agent（%s）不该写 %s —— root 只置 true 且只有根 span 置",
				name, genai.AttrAgentInvocationRoot)
		}
		if got, want := sub["name"], genai.SpanNameInvokeAgent(name); got != want {
			t.Errorf("子 invoke_agent 的 name = %v, want %v", got, want)
		}
		if kind, _ := sub["kind"].(string); kind != "internal" {
			t.Errorf("子 invoke_agent（%s）的 kind = %v, want internal", name, kind)
		}

		pid, _ := sub["parent_id"].(string)
		parent, ok := byID[pid]
		if !ok {
			continue
		}
		if got := treeOperation(parent); got != genai.OperationExecuteTool {
			t.Errorf("子 invoke_agent（%s）的父 span %v 的 %s = %q, want %q（委派是同进程同步调用，真子节点）",
				name, parent["name"], genai.AttrOperationName, got, genai.OperationExecuteTool)
			continue
		}
		if tool, _ := treeAttrs(parent)[genai.AttrToolName].(string); tool != "delegate_repo" {
			t.Errorf("子 invoke_agent（%s）的父 execute_tool 是 %q, want delegate_repo", name, tool)
		}
	}

	var rootChats, subChats int
	for _, sp := range spans {
		if treeOperation(sp) != genai.OperationChat {
			continue
		}
		pid, _ := sp["parent_id"].(string)
		if pid == rootID {
			rootChats++
		}
		for _, sub := range subAgents {
			if pid == sub["span_id"] {
				subChats++
			}
		}
	}
	if rootChats == 0 {
		t.Errorf("Director 根 span 下没有 chat span（%s 应当挂一次 LLM 调用）", rootID)
	}
	if subChats == 0 {
		t.Error("子 invoke_agent span 下没有 chat span（子 Agent 的 LLM 调用没挂到它自己那棵子树上）")
	}

	//
	groups := map[string][]string{}
	for _, sp := range spans {
		if treeOperation(sp) != genai.OperationExecuteTool {
			continue
		}
		pid, _ := sp["parent_id"].(string)
		id, _ := sp["span_id"].(string)
		groups[pid] = append(groups[pid], id)
	}
	siblings := 0
	for _, ids := range groups {
		if len(ids) > 1 {
			siblings = len(ids)
			break
		}
	}
	if siblings < 2 {
		t.Errorf("没有任何两个 execute_tool span 共享父 span（并行批的兄弟关系没体现出来）；分组：%v；已落 span：%s",
			groups, treeSpanNames(spans))
	}

	if orphans > 0 {
		t.Logf("（本次共 %d 个 span，其中 %d 个是孤儿）", len(spans), orphans)
	}
	t.Logf("span 树：%s", treeSpanNames(spans))
}

func treeTwoReadOnlyCallsStep() scriptStep {
	return func([]llm.Message, []llm.ToolDef) *llm.Response {
		return &llm.Response{Choices: []llm.Choice{{
			ToolCalls: []llm.ToolCall{
				{ID: "call_tree_list_dir", Type: "function", Function: llm.FunctionCall{
					Name:      "list_dir",
					Arguments: `{"dir_path": ".", "max_depth": 2}`,
				}},
				{ID: "call_tree_read_file", Type: "function", Function: llm.FunctionCall{
					Name:      "read_file",
					Arguments: `{"target_file": "main.go"}`,
				}},
			},
		}}}
	}
}

func treeSpans(t *testing.T, lines []map[string]any) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range lines {
		if l["type"] != "span" {
			continue
		}
		sp, ok := l["span"].(map[string]any)
		if !ok {
			t.Fatalf("span 行缺 span 载荷: %v", l)
		}
		out = append(out, sp)
	}
	return out
}

func treeRoot(t *testing.T, spans []map[string]any) map[string]any {
	t.Helper()
	var roots []map[string]any
	for _, sp := range spans {
		if v, _ := treeAttrs(sp)[genai.AttrAgentInvocationRoot].(bool); v {
			roots = append(roots, sp)
		}
	}
	if len(roots) != 1 {
		t.Fatalf("root span（%s=true）应恰好 1 个，实际 %d 个；已落 span：%s",
			genai.AttrAgentInvocationRoot, len(roots), treeSpanNames(spans))
	}
	return roots[0]
}

func treeAttrs(sp map[string]any) map[string]any {
	if a, ok := sp["attrs"].(map[string]any); ok && a != nil {
		return a
	}
	return map[string]any{}
}

func treeOperation(sp map[string]any) string {
	s, _ := treeAttrs(sp)[genai.AttrOperationName].(string)
	return s
}

func treeAssertChatShape(t *testing.T, sp map[string]any) {
	t.Helper()
	attrs := treeAttrs(sp)
	if kind, _ := sp["kind"].(string); kind != "client" {
		t.Errorf("chat span（%v）的 kind = %v, want client", sp["name"], kind)
	}
	model, _ := attrs[genai.AttrRequestModel].(string)
	if model == "" {
		t.Errorf("chat span（%v）缺 %s —— chat 一律填真实模型名", sp["name"], genai.AttrRequestModel)
		return
	}
	if got, want := sp["name"], genai.SpanNameChat(model); got != want {
		t.Errorf("chat span name = %v, want %v（%s）", got, want, genai.AttrRequestModel)
	}
}

func treeAssertExecuteToolShape(t *testing.T, sp map[string]any) {
	t.Helper()
	attrs := treeAttrs(sp)
	if kind, _ := sp["kind"].(string); kind != "internal" {
		t.Errorf("execute_tool span（%v）的 kind = %v, want internal", sp["name"], kind)
	}
	tool, _ := attrs[genai.AttrToolName].(string)
	if tool == "" {
		t.Errorf("execute_tool span（%v）缺 %s", sp["name"], genai.AttrToolName)
		return
	}
	if got, want := sp["name"], genai.SpanNameExecuteTool(tool); got != want {
		t.Errorf("execute_tool span name = %v, want %v", got, want)
	}
}

func treeSpanNames(spans []map[string]any) string {
	var b strings.Builder
	for _, sp := range spans {
		str := func(v any) string {
			s, _ := v.(string)
			return s
		}
		b.WriteString("\n  ")
		b.WriteString(str(sp["name"]))
		b.WriteString(" [")
		b.WriteString(str(sp["kind"]))
		b.WriteString("] parent=")
		b.WriteString(str(sp["parent_id"]))
		b.WriteString(" id=")
		b.WriteString(str(sp["span_id"]))
		b.WriteString(" trace=")
		b.WriteString(str(sp["trace_id"]))
	}
	return b.String()
}
