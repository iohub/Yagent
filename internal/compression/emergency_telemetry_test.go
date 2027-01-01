package compression

//
//

import (
	"context"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
)

func TestEmergencyCompressRecordsCompactionMetric(t *testing.T) {
	dir := t.TempDir()
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	msgs := []llm.Message{
		{Role: llm.RoleSystem, Content: "sys"},
		{Role: llm.RoleUser, Content: "原始任务"},
		{Role: llm.RoleAssistant, Content: "## Thought & Plan\n先读文件再改"},
	}
	newMsgs, stats := EmergencyCompressMessages(context.Background(), msgs, "原始任务", 100000, nil, "coding", DefaultEmergencyCompressKeepLastN)
	if stats == nil {
		t.Fatal("stats = nil，用例前提不成立")
	}
	if len(newMsgs) != 2 {
		t.Fatalf("压缩后消息数 = %d, want 2（system + 单条 user）", len(newMsgs))
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("telemetry.Shutdown: %v", err)
	}

	values := compressionMetricValues(t, readCompressionTelemetryLines(t, dir), genai.MetricContextCompactionCount)
	if len(values) != 1 || values[0] != 1 {
		t.Errorf("%s = %v, want 恰好一条 1（一次紧急压缩 = +1）", genai.MetricContextCompactionCount, values)
	}
}

func readCompressionTelemetryLines(t *testing.T, dir string) []map[string]any {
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

func compressionMetricValues(t *testing.T, lines []map[string]any, name string) []float64 {
	t.Helper()
	var out []float64
	for _, l := range lines {
		if l["type"] != "metric" {
			continue
		}
		m, ok := l["metric"].(map[string]any)
		if !ok {
			t.Fatalf("metric 行缺 metric 载荷: %v", l)
		}
		if m["name"] != name {
			continue
		}
		v, _ := m["value"].(float64)
		out = append(out, v)
	}
	if len(out) == 0 {
		t.Fatalf("没有找到指标 %q（已落盘 %d 行）", name, len(lines))
	}
	return out
}
