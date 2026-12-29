package messaging

// dispatcher_telemetry_test.go — yagent.eventbus.dropped 的 hermetic 闸门（设计文档 §8 #13）。
//
// 满载丢弃是**设计内的行为**（生产者绝不能被一个卡住的消费者挂住），所以它必须被看见：
// push 的 default 分支里 e.dropped.Add(1)（进程内计数，Dropped() 只能被问一次）与
// genai.IncEventBusDropped(1)（可累加的 counter，能看趋势）同源。这里钉住「丢一条 = counter +1」
// 且该 counter 不带任何标签（低基数纪律：丢弃没有维度）。
//
// 遥测是进程级单例：本包没有 TestMain 把默认模式关掉，所以用例自己 Init（显式字段优先于
// env）、用完 Shutdown，再读本地 jsonl 里的 metric 行。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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

	// 容量 1 且没人消费的普通队列：第二条 push 必然落进 default（丢弃）分支。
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

// readMessagingTelemetryLines 逐行解析 dir 下全部 *.jsonl（读之前必须先 Shutdown flush）。
func readMessagingTelemetryLines(t *testing.T, dir string) []map[string]any {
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

// findMessagingMetric 找第一条指定名字的 metric 行（返回 metric 载荷）。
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
