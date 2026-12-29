package agents

// executor_telemetry_test.go — 子 Agent 侧 execute_tool span 与 agent 名归一化的 hermetic 测试
// （设计文档 §7 #3）。断言的是落到本地 jsonl 的真实记录，不是内部调用次数。
//
// 遥测是进程级单例，本文件不写 t.Parallel()；main_test.go 的 TestMain 已把默认模式设成 off
// （并把 $HOME 指到临时目录），这里用 telemetry.Init 的显式字段覆盖它 —— 显式字段优先于
// 环境变量。

import (
	"context"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
	"yagent/internal/tools"
)

// TestExecutorAgentName 钉住"展示名 → 受控枚举"这一步：内建子 Agent 的 cfg.AgentName 是
// Name() 的展示名（"Coding-Agent"），白名单收的是委派目标名（"coding"）；Custom Agent 的
// DisplayName 必须落到 custom，空串落到 unknown。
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

// TestRunToolCallEmitsExecuteToolSpan：runToolCall 的每个出口都要留下 execute_tool span 与
// 两个指标。这里用"Surface 为 nil → 解析不到 adapter"的最早出口，正好钉住"埋点在函数入口"
// 这件事（若重新埋到 adapter 解析之后，这个用例会立刻失败）。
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

	// agent 标签是归一化后的值（coding），不是 cfg.AgentName 的展示名（Coding-Agent）。
	calls := findExecutorMetric(t, lines, genai.MetricInvokeAgentToolCalls)
	if v, _ := calls["value"].(float64); v != 1 {
		t.Errorf("%s value = %v, want 1", genai.MetricInvokeAgentToolCalls, calls["value"])
	}
	if labels, _ := calls["labels"].(map[string]any); labels[genai.AttrAgentName] != "coding" {
		t.Errorf("%s 标签 %s = %v, want coding（归一化后的枚举值）",
			genai.MetricInvokeAgentToolCalls, genai.AttrAgentName, labels[genai.AttrAgentName])
	}
}

// TestRunToolCallAttachesToolCallContent：execute_tool span 要带齐 agx 渲染工具步需要的
// 三件套（tool.call.id / .arguments / .result 三个 GenAI 属性）。这里走真 adapter 的完整出口 ——
// 参数与结果都非空，三个属性一次性验全（早退出口的 result 是空串，按契约不写）。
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
	// 工具结果是 JSON 编码后的字符串（adapter 返回的 string 被序列化成 `"PROBE_RESULT"`），
	// 断言写的是落盘后的原文。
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

// TestDirectorToolRunnerCallEmitsExecuteToolSpan：Director 侧工具入口起 execute_tool span，
// 并且 ad.Call 拿到的 ctx 必须已经带着这个 span（§7 #4 的"toolCtx 从带 span 的 ctx 派生"）。
// 用 delegate_alpha 走的是已有用例验证过的完整委派路径（槽位 / 超时 / 生命周期事件）。
func TestDirectorToolRunnerCallEmitsExecuteToolSpan(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "full")
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	// 工具适配器里读 ctx 上的 span：它若为 nil，说明 span 没进 -> toolCtx -> ad.Call 这条链。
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
	// Director 侧同样要落工具调用三件套（与 executor.go 的埋点同形）：入参是 Call 的
	// argsJSON / callID，结果是命名返回值 out（delegate_alpha 的 string 结果会被 JSON
	// 编码成 `"deliverable"`，断言写落盘后的原文）。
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

// readExecutorTelemetryLines 把 dir 下全部 *.jsonl 逐行解析（读之前必须先 Shutdown flush）。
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

// findExecutorSpan 找第一条指定名字的 span 行（返回 span 载荷）。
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

// findExecutorMetric 找第一条指定名字的 metric 行（返回 metric 载荷）。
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
