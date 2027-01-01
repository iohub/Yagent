package messaging

//
//

import (
	"context"
	"testing"

	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
)

func TestPushDropRecordsEventBusDroppedMetric(t *testing.T) {
	dir := t.TempDir()
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	e := &dispatcherEntry{id: "telemetry-test", ch: make(chan *Event, 1), wake: make(chan struct{}, 1)}
	e.push(&Event{ID: "evt-1", Type: EventType("ai_chunk")})
	e.push(&Event{ID: "evt-2", Type: EventType("ai_chunk")})

	if got := e.dropped.Load(); got != 1 {
		t.Fatalf("dropped = %d, want 1（用例前提：第二条必须被丢弃）", got)
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("telemetry.Shutdown: %v", err)
	}

	m := findMessagingMetric(t, readMessagingTelemetryLines(t, dir), genai.MetricEventBusDropped)
	if v, _ := m["value"].(float64); v != 1 {
		t.Errorf("%s value = %v, want 1（丢一条 = counter +1）", genai.MetricEventBusDropped, v)
	}
	if labels, _ := m["labels"].(map[string]any); len(labels) != 0 {
		t.Errorf("%s 不该带标签：%v", genai.MetricEventBusDropped, labels)
	}
}

func readMessagingTelemetryLines(t *testing.T, dir string) []map[string]any {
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

func findMessagingMetric(t *testing.T, lines []map[string]any, name string) map[string]any {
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
