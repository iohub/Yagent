package director

// planner_telemetry_test.go — Planner.Run 根 span 与 MetricsCollector 转接的 hermetic 测试
// （设计文档 §7 #1 / #6 / #7）。
//
// 断言的是**落到本地 jsonl 的真实记录**（Init(Dir=t.TempDir()) → 跑一轮 → Shutdown flush
// → 读 *.jsonl），而不是内部方法被调了几次。遥测是进程级单例，本文件不写 t.Parallel()；
// main_test.go 的 TestMain 已把默认模式设成 off，这里用 Init 的显式字段覆盖它
// （Init 的显式字段优先于环境变量）。

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
)

// setupDirectorTelemetry 把全局遥测指到 t.TempDir()（local 模式），并注册 Cleanup 兜底关停。
func setupDirectorTelemetry(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })
	return dir
}

// readDirectorTelemetryLines 把 dir 下全部 *.jsonl 逐行解析（读之前必须先 Shutdown flush）。
func readDirectorTelemetryLines(t *testing.T, dir string) []map[string]any {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		t.Fatalf("glob %s: %v", dir, err)
	}
	if len(files) == 0 {
		t.Fatalf("%s 下没有任何 *.jsonl（遥测没有落盘）", dir)
	}
	var out []map[string]any
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("jsonl 行不可解析: %v\n%s", err, line)
			}
			out = append(out, m)
		}
	}
	return out
}

// findDirectorSpan 找第一条指定名字的 span 行（返回 span 载荷）。
func findDirectorSpan(t *testing.T, lines []map[string]any, name string) map[string]any {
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

// findDirectorMetric 找第一条指定名字的 metric 行（返回 metric 载荷）。
func findDirectorMetric(t *testing.T, lines []map[string]any, name string) map[string]any {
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

// TestPlannerRunRootInvokeAgentSpan：一次成功运行 → 一条 root invoke_agent director span，
// 带 conversation.id / invocation.root=true / 两个 step event，且**不写** request.model。
func TestPlannerRunRootInvokeAgentSpan(t *testing.T) {
	dir := setupDirectorTelemetry(t)

	eng := &fakePlannerLLM{steps: []fakeLLMStep{
		{resp: toolCallResp("call-1", "delegate_sub_agent", `{"agent":"coder","task":"do it"}`)},
		{resp: textResp("FINAL_ANSWER")},
	}}
	tools := &fakePlannerTools{state: newState(false), results: map[string]string{"delegate_sub_agent": "DELEGATED_OK"}}
	p := newTestPlanner(5, tools.state, eng, tools, nil, nil)

	if _, err := p.Run(context.Background(), PlanInput{Input: "PLAIN_TASK", TaskID: "task-telemetry-1"}); err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("telemetry.Shutdown: %v", err)
	}

	lines := readDirectorTelemetryLines(t, dir)
	sp := findDirectorSpan(t, lines, genai.SpanNameInvokeAgent("director"))

	if sp["kind"] != "internal" {
		t.Errorf("span kind = %v, want internal", sp["kind"])
	}
	if sp["parent_id"] != "" {
		t.Errorf("parent_id = %v, want 空（root span 不挂父节点）", sp["parent_id"])
	}
	if tid, _ := sp["trace_id"].(string); tid == "" {
		t.Error("trace_id 为空，want 一条新 trace")
	}

	attrs, ok := sp["attrs"].(map[string]any)
	if !ok {
		t.Fatalf("span 缺 attrs: %v", sp)
	}
	if got := attrs[genai.AttrOperationName]; got != genai.OperationInvokeAgent {
		t.Errorf("%s = %v, want %v", genai.AttrOperationName, got, genai.OperationInvokeAgent)
	}
	if got := attrs[genai.AttrAgentName]; got != "director" {
		t.Errorf("%s = %v, want director", genai.AttrAgentName, got)
	}
	if got := attrs[genai.AttrConversationID]; got != "task-telemetry-1" {
		t.Errorf("%s = %v, want task-telemetry-1（来自 PlanInput.TaskID）", genai.AttrConversationID, got)
	}
	if got, _ := attrs[genai.AttrAgentInvocationRoot].(bool); !got {
		t.Errorf("%s = %v, want true", genai.AttrAgentInvocationRoot, attrs[genai.AttrAgentInvocationRoot])
	}
	// 硬约束（§6 要点 5）：Director 走三档路由，根 span 绝不写 request.model。
	if v, has := attrs[genai.AttrRequestModel]; has {
		t.Errorf("%s 不该出现在 root span 上，got %v", genai.AttrRequestModel, v)
	}

	// step 级信息走 span event：两轮（委派 + 纯文本收尾）→ step 0 与 step 1。
	events, ok := sp["events"].([]any)
	if !ok {
		t.Fatalf("span 缺 events: %v", sp)
	}
	steps := map[float64]bool{}
	for _, e := range events {
		ev, ok := e.(map[string]any)
		if !ok || ev["name"] != "step" {
			continue
		}
		if a, ok := ev["attrs"].(map[string]any); ok {
			if n, ok := a["step"].(float64); ok {
				steps[n] = true
			}
		}
	}
	for _, want := range []float64{0, 1} {
		if !steps[want] {
			t.Errorf("缺 step event step=%v；已落 %v", want, steps)
		}
	}

	// 指标：invoke_agent.duration 带 agent.name=director。
	dur := findDirectorMetric(t, lines, genai.MetricInvokeAgentDuration)
	if v, _ := dur["value"].(float64); v < 0 {
		t.Errorf("%s value = %v, want >= 0", genai.MetricInvokeAgentDuration, dur["value"])
	}
	labels, _ := dur["labels"].(map[string]any)
	if got := labels[genai.AttrAgentName]; got != "director" {
		t.Errorf("%s 标签 %s = %v, want director", genai.MetricInvokeAgentDuration, genai.AttrAgentName, got)
	}
}

// TestPlannerRunSpanErrorStatus：LLM 报错收尾 → root span 的 status=error（defer 里的
// SetError 必须早于 End，否则记录已经封存）。
func TestPlannerRunSpanErrorStatus(t *testing.T) {
	dir := setupDirectorTelemetry(t)

	eng := &fakePlannerLLM{steps: []fakeLLMStep{{err: errors.New("fake llm failure")}}}
	p := newTestPlanner(1, newState(false), eng, &fakePlannerTools{}, nil, nil)

	if _, err := p.Run(context.Background(), PlanInput{Input: "TASK", TaskID: "task-telemetry-err"}); err == nil {
		t.Fatal("Run() error = nil, want 非 nil（LLM 报错收尾）")
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("telemetry.Shutdown: %v", err)
	}

	sp := findDirectorSpan(t, readDirectorTelemetryLines(t, dir), genai.SpanNameInvokeAgent("director"))
	if sp["status"] != "error" {
		t.Errorf("span status = %v, want error", sp["status"])
	}
	if sp["error_type"] == "" {
		t.Error("error_type 为空，want 由 SetError 填上错误类型")
	}
}

// TestMetricsCollectorForwardsToTelemetry：旧 map 累计保留（§7 #7），并且额外喂一次
// telemetry meter（§7 #6/#7 的"转接"）；enabled=false 时两条路都不写。
func TestMetricsCollectorForwardsToTelemetry(t *testing.T) {
	dir := setupDirectorTelemetry(t)

	mc := NewMetricsCollector(true)
	mc.RecordLLMDuration(1500 * time.Millisecond)

	if got := mc.Snapshot().DurationMs["llm_total"]; got != 1500 {
		t.Errorf("DurationMs[llm_total] = %v, want 1500（旧口径必须原样保留）", got)
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("telemetry.Shutdown: %v", err)
	}

	lines := readDirectorTelemetryLines(t, dir)
	m := findDirectorMetric(t, lines, genai.MetricOperationDuration)
	if v, _ := m["value"].(float64); v != 1.5 {
		t.Errorf("%s value = %v, want 1.5", genai.MetricOperationDuration, m["value"])
	}
	labels, _ := m["labels"].(map[string]any)
	if got := labels[genai.AttrOperationName]; got != genai.OperationChat {
		t.Errorf("标签 %s = %v, want %v", genai.AttrOperationName, got, genai.OperationChat)
	}
}

// TestMetricsCollectorDisabledForwardsNothing：enabled=false 的早退语义不变 ——
// 旧 map 不写，telemetry meter 也不喂。
func TestMetricsCollectorDisabledForwardsNothing(t *testing.T) {
	dir := setupDirectorTelemetry(t)

	mc := NewMetricsCollector(false)
	mc.RecordLLMDuration(1500 * time.Millisecond)

	if got := mc.Snapshot().DurationMs["llm_total"]; got != 0 {
		t.Errorf("disabled: DurationMs[llm_total] = %v, want 0", got)
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("telemetry.Shutdown: %v", err)
	}

	if files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl")); len(files) > 0 {
		data, _ := os.ReadFile(files[0])
		if strings.Contains(string(data), genai.MetricOperationDuration) {
			t.Errorf("disabled 的 MetricsCollector 不该产出指标；落盘内容: %s", string(data))
		}
	}
}
