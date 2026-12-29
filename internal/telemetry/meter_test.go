package telemetry

import (
	"context"
	"testing"
)

func TestMeterDropsHighCardinalityLabels(t *testing.T) {
	dir := initTestLocal(t)

	before := DroppedLabels()
	AddCounter("test.events", 2, map[string]string{
		"task_id":       "task-1", // 非法：span 维度，落进指标就是无界基数
		"trace_id":      "trace-1",
		"span_id":       "span-1",
		"delegation_id": "del-1",
		"error.type":    "timeout", // 合法：白名单
	})
	RecordHistogram("test.duration", 0.25, map[string]string{
		"yagent.tier": "fast", // 合法
		"session_id":  "s-1",  // 非法
	})
	SetGauge("test.depth", 5, map[string]string{"task_id": "task-1"})
	if got := DroppedLabels(); got <= before {
		t.Fatalf("DroppedLabels() = %d, 期望大于 %d", got, before)
	}

	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	lines := readJSONLines(t, dir)
	var sawCounter, sawHistogram, sawGauge bool
	banned := []string{"task_id", "session_id", "delegation_id", "span_id", "trace_id"}
	for _, ln := range lines {
		if ln["type"] != "metric" {
			continue
		}
		m, _ := ln["metric"].(map[string]any)
		name, _ := m["name"].(string)
		labels, _ := m["labels"].(map[string]any)
		switch name {
		case "test.events":
			sawCounter = true
			if m["kind"] != "counter" {
				t.Errorf("test.events kind = %v, want counter", m["kind"])
			}
			if labels["error.type"] != "timeout" {
				t.Errorf("合法标签 error.type 丢了：%v", labels)
			}
			for _, b := range banned {
				if _, ok := labels[b]; ok {
					t.Errorf("非法标签 %q 被导出了：%v", b, labels)
				}
			}
		case "test.duration":
			sawHistogram = true
			if m["kind"] != "histogram" {
				t.Errorf("test.duration kind = %v, want histogram", m["kind"])
			}
			if labels["yagent.tier"] != "fast" {
				t.Errorf("合法标签 yagent.tier 丢了：%v", labels)
			}
			if _, ok := labels["session_id"]; ok {
				t.Errorf("非法标签 session_id 被导出了：%v", labels)
			}
		case "test.depth":
			sawGauge = true
			if m["kind"] != "gauge" {
				t.Errorf("test.depth kind = %v, want gauge", m["kind"])
			}
			if len(labels) != 0 {
				t.Errorf("test.depth 不应有标签，得到 %v", labels)
			}
		}
	}
	if !sawCounter || !sawHistogram || !sawGauge {
		t.Fatalf("缺少指标行：counter=%v histogram=%v gauge=%v", sawCounter, sawHistogram, sawGauge)
	}
}
