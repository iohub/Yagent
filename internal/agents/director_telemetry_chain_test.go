package agents

//
//	  └─ execute_tool delegate_repo
//	       └─ invoke_agent repo
//	            └─ execute_tool list_dir
//
//

import (
	"context"
	"testing"
	"time"

	"yagent/internal/llm"
	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
)

func TestFullChain_TelemetrySpanTree(t *testing.T) {
	dir := t.TempDir()
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	workDir := t.TempDir()
	if err := writeFile(t, workDir, "main.go", "package main\n\nfunc main() {}\n"); err != nil {
		t.Fatalf("failed to create main.go: %v", err)
	}

	mock := &fullChainMockLLM{
		responses: []*llm.Response{
			makeToolCallResponse("delegate_repo", `{"task": "分析项目结构"}`),
			makeToolCallResponse("list_dir", `{"dir_path": ".", "max_depth": 3}`),
			makeTextThenExitResponse("项目结构分析完成"),
			makeTextThenExitResponse("已收到分析结果"),
		},
		defaultOnExhaust: safeExitResponse,
	}
	d := newFullChainDirector(t, workDir, mock)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := d.Run(ctx, "请分析项目结构"); err != nil {
		t.Fatalf("director.Run() returned error: %v", err)
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("telemetry.Shutdown: %v", err)
	}

	lines := readExecutorTelemetryLines(t, dir)

	root := findExecutorSpan(t, lines, genai.SpanNameInvokeAgent("director"))
	delTool := findExecutorSpan(t, lines, genai.SpanNameExecuteTool("delegate_repo"))
	subAgent := findExecutorSpan(t, lines, genai.SpanNameInvokeAgent("repo"))
	subTool := findExecutorSpan(t, lines, genai.SpanNameExecuteTool("list_dir"))

	links := []struct {
		child, parent map[string]any
		what          string
	}{
		{delTool, root, "director → delegate_repo"},
		{subAgent, delTool, "delegate_repo → invoke_agent repo"},
		{subTool, subAgent, "invoke_agent repo → list_dir"},
	}
	for _, l := range links {
		if l.parent["span_id"] == "" || l.parent["span_id"] == nil {
			t.Fatalf("%s：父 span 没有 span_id: %v", l.what, l.parent)
		}
		if l.child["parent_id"] != l.parent["span_id"] {
			t.Errorf("%s：parent_id = %v, want %v（父的 span_id）", l.what, l.child["parent_id"], l.parent["span_id"])
		}
		if l.child["trace_id"] != root["trace_id"] {
			t.Errorf("%s：trace_id = %v, want %v（全程一条 trace）", l.what, l.child["trace_id"], root["trace_id"])
		}
	}

	if root["parent_id"] != "" {
		t.Errorf("root.parent_id = %v, want 空", root["parent_id"])
	}
	rootAttrs, _ := root["attrs"].(map[string]any)
	if v, has := rootAttrs[genai.AttrRequestModel]; has {
		t.Errorf("root span 不该写 %s，got %v", genai.AttrRequestModel, v)
	}
	if got, _ := rootAttrs[genai.AttrAgentInvocationRoot].(bool); !got {
		t.Errorf("root 的 %s = %v, want true", genai.AttrAgentInvocationRoot, rootAttrs[genai.AttrAgentInvocationRoot])
	}

	subAttrs, _ := subAgent["attrs"].(map[string]any)
	if _, has := subAttrs[genai.AttrAgentInvocationRoot]; has {
		t.Errorf("子 invoke_agent 不该写 %s", genai.AttrAgentInvocationRoot)
	}
	if got := subAttrs[genai.AttrAgentName]; got != "repo" {
		t.Errorf("子 span 的 %s = %v, want repo", genai.AttrAgentName, got)
	}

	steps := stepEventIndices(root)
	if len(steps) == 0 {
		t.Error("root span 上没有任何 step event")
	}
	if !steps[0] {
		t.Errorf("root span 缺 step=0 event；已落 %v", steps)
	}
}

func stepEventIndices(sp map[string]any) map[int64]bool {
	out := map[int64]bool{}
	events, _ := sp["events"].([]any)
	for _, e := range events {
		ev, ok := e.(map[string]any)
		if !ok || ev["name"] != "step" {
			continue
		}
		if a, ok := ev["attrs"].(map[string]any); ok {
			if n, ok := a["step"].(int64); ok {
				out[n] = true
			}
		}
	}
	return out
}
