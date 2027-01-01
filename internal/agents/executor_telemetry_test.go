package agents

//

import (
	"context"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
	"yagent/internal/tools"
)

func TestExecutorAgentName(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"Coding-Agent", "coding"},
		{"Repo-Agent", "repo"},
		{"Chat-Agent", "chat"},
		{"DevOps-Agent", "devops"},
		{"Browser-Agent", "browser"},
		{"coding", "coding"},
		{"director", "director"},
		{"Security Auditor", "custom"},
		{"", "unknown"},
	}
	for _, tc := range cases {
		if got := executorAgentName(tc.raw); got != tc.want {
			t.Errorf("executorAgentName(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestRunToolCallEmitsExecuteToolSpan(t *testing.T) {
	dir := t.TempDir()
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	cfg := &ExecutorConfig{AgentName: "Coding-Agent"}
	if _, _, err := runToolCall(context.Background(), cfg,
		llm.ToolCall{ID: "call-1", Function: llm.FunctionCall{Name: "read_file"}}); err != nil {
		t.Fatalf("runToolCall() error = %v, want nil（未解析到 adapter 是早退，不是错误）", err)
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("telemetry.Shutdown: %v", err)
	}

	lines := readExecutorTelemetryLines(t, dir)

	sp := findExecutorSpan(t, lines, genai.SpanNameExecuteTool("read_file"))
	if sp["kind"] != "internal" {
		t.Errorf("span kind = %v, want internal", sp["kind"])
	}
	attrs, ok := sp["attrs"].(map[string]any)
	if !ok {
		t.Fatalf("span 缺 attrs: %v", sp)
	}
	if got := attrs[genai.AttrOperationName]; got != genai.OperationExecuteTool {
		t.Errorf("%s = %v, want %v", genai.AttrOperationName, got, genai.OperationExecuteTool)
	}
	if got := attrs[genai.AttrToolName]; got != "read_file" {
		t.Errorf("%s = %v, want read_file", genai.AttrToolName, got)
	}

	dur := findExecutorMetric(t, lines, genai.MetricExecuteToolDuration)
	if v, _ := dur["value"].(float64); v < 0 {
		t.Errorf("%s value = %v, want >= 0", genai.MetricExecuteToolDuration, dur["value"])
	}
	if labels, _ := dur["labels"].(map[string]any); labels[genai.AttrToolName] != "read_file" {
		t.Errorf("%s 标签 %s = %v, want read_file", genai.MetricExecuteToolDuration, genai.AttrToolName, labels[genai.AttrToolName])
	}

	calls := findExecutorMetric(t, lines, genai.MetricInvokeAgentToolCalls)
	if v, _ := calls["value"].(float64); v != 1 {
		t.Errorf("%s value = %v, want 1", genai.MetricInvokeAgentToolCalls, calls["value"])
	}
	if labels, _ := calls["labels"].(map[string]any); labels[genai.AttrAgentName] != "coding" {
		t.Errorf("%s 标签 %s = %v, want coding（归一化后的枚举值）",
			genai.MetricInvokeAgentToolCalls, genai.AttrAgentName, labels[genai.AttrAgentName])
	}
}

func TestRunToolCallAttachesToolCallContent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "full")
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	cfg := &ExecutorConfig{
		AgentName: "Coding-Agent",
		Surface:   tools.NewSurfaceFromAdapters("test-agent", newFastAdapter("probe_tool", "probe", "PROBE_RESULT")),
	}
	if _, _, err := runToolCall(context.Background(), cfg, llm.ToolCall{
		ID:       "call_content_1",
		Function: llm.FunctionCall{Name: "probe_tool", Arguments: `{"path":"main.go"}`},
	}); err != nil {
		t.Fatalf("runToolCall() error = %v", err)
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("telemetry.Shutdown: %v", err)
	}

	sp := findExecutorSpan(t, readExecutorTelemetryLines(t, dir), genai.SpanNameExecuteTool("probe_tool"))
	attrs, _ := sp["attrs"].(map[string]any)
	for k, want := range map[string]any{
		genai.AttrToolCallID:        "call_content_1",
		genai.AttrToolCallArguments: `{"path":"main.go"}`,
		genai.AttrToolCallResult:    `"PROBE_RESULT"`,
	} {
		if got := attrs[k]; got != want {
			t.Errorf("%s = %#v, want %#v", k, got, want)
		}
	}
}

func TestDirectorToolRunnerCallEmitsExecuteToolSpan(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "full")
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	var toolSpanID string
	adapter := tools.NewAdapter("delegate_alpha", "mock delegate",
		func(ctx context.Context, _ map[string]interface{}) (interface{}, error) {
			if s := telemetry.From(ctx); s != nil {
				toolSpanID = s.SpanID()
			}
			return "deliverable", nil
		})
	runner := delegateLifecycleRunner(&recordingPublisher{}, adapter)

	if _, err := runner.Call(context.Background(), "delegate_alpha", `{"task":"x"}`, "call_tel_1"); err != nil {
		t.Fatalf("Call err = %v, want nil", err)
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("telemetry.Shutdown: %v", err)
	}

	lines := readExecutorTelemetryLines(t, dir)
	sp := findExecutorSpan(t, lines, genai.SpanNameExecuteTool("delegate_alpha"))
	if toolSpanID == "" {
		t.Fatal("ad.Call 拿到的 ctx 上没有 span：toolCtx 没从带 span 的 ctx 派生")
	}
	if got := sp["span_id"]; got != toolSpanID {
		t.Errorf("ad.Call 看到的 span_id = %q, want %v（execute_tool span 自己）", toolSpanID, got)
	}
	if sp["kind"] != "internal" {
		t.Errorf("span kind = %v, want internal", sp["kind"])
	}
	attrs, _ := sp["attrs"].(map[string]any)
	if got := attrs[genai.AttrToolName]; got != "delegate_alpha" {
		t.Errorf("%s = %v, want delegate_alpha", genai.AttrToolName, got)
	}
	for k, want := range map[string]any{
		genai.AttrToolCallID:        "call_tel_1",
		genai.AttrToolCallArguments: `{"task":"x"}`,
		genai.AttrToolCallResult:    `"deliverable"`,
	} {
		if got := attrs[k]; got != want {
			t.Errorf("%s = %#v, want %#v", k, got, want)
		}
	}

	calls := findExecutorMetric(t, lines, genai.MetricInvokeAgentToolCalls)
	if labels, _ := calls["labels"].(map[string]any); labels[genai.AttrAgentName] != "director" {
		t.Errorf("%s 标签 %s = %v, want director",
			genai.MetricInvokeAgentToolCalls, genai.AttrAgentName, labels[genai.AttrAgentName])
	}
}

func readExecutorTelemetryLines(t *testing.T, dir string) []map[string]any {
	t.Helper()
	lines, err := telemetry.ReadTraceLines(dir)
	if err != nil {
		t.Fatalf("读 trace 落盘: %v", err)
	}
	if len(lines) == 0 {
		t.Fatalf("%s 下没有任何 trace 落盘（遥测没有落盘）", dir)
	}
	return lines
}

func findExecutorSpan(t *testing.T, lines []map[string]any, name string) map[string]any {
	t.Helper()
	for _, l := range lines {
		if l["type"] != "span" {
			continue
		}
		sp, ok := l["span"].(map[string]any)
		if !ok {
			t.Fatalf("span 行缺 span 载荷: %v", l)
		}
		if sp["name"] == name {
			return sp
		}
	}
	t.Fatalf("没有找到 span %q（已落盘 %d 行）", name, len(lines))
	return nil
}

func findExecutorMetric(t *testing.T, lines []map[string]any, name string) map[string]any {
	t.Helper()
	for _, l := range lines {
		if l["type"] != "metric" {
			continue
		}
		m, ok := l["metric"].(map[string]any)
		if !ok {
			t.Fatalf("metric 行缺 metric 载荷: %v", l)
		}
		if m["name"] == name {
			return m
		}
	}
	t.Fatalf("没有找到指标 %q（已落盘 %d 行）", name, len(lines))
	return nil
}
