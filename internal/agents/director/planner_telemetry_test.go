package director

//

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
)

func setupDirectorTelemetry(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })
	return dir
}

func readDirectorTelemetryLines(t *testing.T, dir string) []map[string]any {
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
	if v, has := attrs[genai.AttrRequestModel]; has {
		t.Errorf("%s 不该出现在 root span 上，got %v", genai.AttrRequestModel, v)
	}

	events, ok := sp["events"].([]any)
	if !ok {
		t.Fatalf("span 缺 events: %v", sp)
	}
	steps := map[int64]bool{}
	for _, e := range events {
		ev, ok := e.(map[string]any)
		if !ok || ev["name"] != "step" {
			continue
		}
		if a, ok := ev["attrs"].(map[string]any); ok {
			if n, ok := a["step"].(int64); ok {
				steps[n] = true
			}
		}
	}
	for _, want := range []int64{0, 1} {
		if !steps[want] {
			t.Errorf("缺 step event step=%v；已落 %v", want, steps)
		}
	}

	dur := findDirectorMetric(t, lines, genai.MetricInvokeAgentDuration)
	if v, _ := dur["value"].(float64); v < 0 {
		t.Errorf("%s value = %v, want >= 0", genai.MetricInvokeAgentDuration, dur["value"])
	}
	labels, _ := dur["labels"].(map[string]any)
	if got := labels[genai.AttrAgentName]; got != "director" {
		t.Errorf("%s 标签 %s = %v, want director", genai.MetricInvokeAgentDuration, genai.AttrAgentName, got)
	}
}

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
