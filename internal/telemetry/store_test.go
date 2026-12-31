package telemetry

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStoreWritesSpanAndMetric(t *testing.T) {
	dir := initTestLocal(t)

	_, span := Start(context.Background(), "do_work", SpanKindClient, WithAttrs(map[string]any{"a": 1}))
	if span == nil {
		t.Fatal("span 为 nil")
	}
	span.SetAttr("b", "two")
	span.SetAttrs(map[string]any{"c": true})
	span.AddEvent("step", map[string]any{"step": 1})
	span.AddLink("0123456789abcdef0123456789abcdef", "0123456789abcdef")
	span.SetError(errors.New("boom"))
	span.End()
	span.End() // 幂等

	AddCounter("test.counter", 3, map[string]string{"error.type": "boom"})
	RecordHistogram("test.histogram", 0.5, nil)
	SetGauge("test.gauge", 7, nil)

	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	lines := readJSONLines(t, dir)
	if len(lines) < 4 {
		t.Fatalf("期望至少 4 行（1 span + 3 metric），得到 %d", len(lines))
	}
	var spanLine map[string]any
	kinds := map[string]string{}
	for _, ln := range lines {
		if ln["ts"] == nil || ln["ts"] == "" {
			t.Error("每行都应有 ts")
		}
		switch ln["type"] {
		case "span":
			sp, _ := ln["span"].(map[string]any)
			if sp["name"] == "do_work" {
				spanLine = sp
			}
		case "metric":
			m, _ := ln["metric"].(map[string]any)
			if name, _ := m["name"].(string); name != "" {
				kinds[name], _ = m["kind"].(string)
			}
		}
	}
	if spanLine == nil {
		t.Fatal("没有找到 do_work 的 span 行")
	}
	for _, k := range []string{
		"trace_id", "span_id", "parent_id", "name", "kind", "start", "end",
		"duration_ms", "status", "error_type", "attrs", "events", "links",
	} {
		if _, ok := spanLine[k]; !ok {
			t.Errorf("span 行缺少字段 %q", k)
		}
	}
	if spanLine["trace_id"] != span.TraceID() {
		t.Errorf("trace_id = %v, want %v", spanLine["trace_id"], span.TraceID())
	}
	if spanLine["span_id"] != span.SpanID() {
		t.Errorf("span_id = %v, want %v", spanLine["span_id"], span.SpanID())
	}
	if spanLine["parent_id"] != "" {
		t.Errorf("parent_id = %v, want 空", spanLine["parent_id"])
	}
	if spanLine["kind"] != "client" {
		t.Errorf("kind = %v, want client", spanLine["kind"])
	}
	if spanLine["status"] != "error" {
		t.Errorf("status = %v, want error", spanLine["status"])
	}
	if spanLine["error_type"] == "" {
		t.Error("error_type 不应为空")
	}
	if d, _ := spanLine["duration_ms"].(float64); d < 0 {
		t.Errorf("duration_ms = %v，不应为负", spanLine["duration_ms"])
	}
	attrs, _ := spanLine["attrs"].(map[string]any)
	// 整型属性在信封里是 intValue（十进制字符串），解码回 int64 —— 与旧 NDJSON 逐行
	// 解析出来的 float64 不同，这是新落盘契约的一部分（见 DecodeSpans 的注释）。
	if attrs["a"] != int64(1) || attrs["b"] != "two" || attrs["c"] != true {
		t.Errorf("attrs 不对：%v", attrs)
	}
	events, _ := spanLine["events"].([]any)
	if len(events) != 1 {
		t.Errorf("events 应有 1 条，得到 %v", events)
	}
	links, _ := spanLine["links"].([]any)
	if len(links) != 1 {
		t.Errorf("links 应有 1 条，得到 %v", links)
	}

	if kinds["test.counter"] != "counter" {
		t.Errorf("test.counter kind = %q", kinds["test.counter"])
	}
	if kinds["test.histogram"] != "histogram" {
		t.Errorf("test.histogram kind = %q", kinds["test.histogram"])
	}
	if kinds["test.gauge"] != "gauge" {
		t.Errorf("test.gauge kind = %q", kinds["test.gauge"])
	}
}

func TestQueueFullDropsWithoutBlocking(t *testing.T) {
	// 不 start writer goroutine 的 store：等价于「落盘完全停摆」，队列容量 4096 灌满必丢。
	st := newStore(t.TempDir())
	prev := global.Swap(&runtimeState{mode: "local", store: st})
	t.Cleanup(func() { global.Store(prev) })

	start := time.Now()
	for i := 0; i < queueCapacity+512; i++ {
		AddCounter("test.counter", 1, nil)
	}
	_, sp := Start(context.Background(), "s", SpanKindInternal)
	if sp == nil {
		t.Fatal("span 为 nil")
	}
	sp.End() // 走 span.End 的入队路径
	elapsed := time.Since(start)

	if elapsed > 5*time.Second {
		t.Fatalf("入队耗时 %v：遥测绝不能阻塞调用方", elapsed)
	}
	if got := Dropped(); got <= 0 {
		t.Fatalf("Dropped() = %d，期望 > 0（队列已满应丢弃并计数）", got)
	}
}

func TestRetentionCleanup(t *testing.T) {
	dir := t.TempDir()
	oldTime := time.Now().AddDate(0, 0, -30)

	// trace 文件现在按 session_id 命名（名字里没有日期），保留期清扫只能看 mtime：
	// 两个旧的（span 信封 + 指标 NDJSON）必须一起清；今天的（含 session 命名的）必须留；
	// 非遥测文件（后缀不是 .jsonl）不能误删。
	oldTrace := filepath.Join(dir, "old-session-id.jsonl")
	oldMetrics := filepath.Join(dir, "2001-01-01.metrics.jsonl")
	freshSessionTrace := filepath.Join(dir, "fresh-session-id.jsonl")
	freshDateTrace := filepath.Join(dir, time.Now().Format("2006-01-02")+".jsonl")
	unrelated := filepath.Join(dir, "notes.txt")
	for _, f := range []string{oldTrace, oldMetrics, freshSessionTrace, freshDateTrace, unrelated} {
		if err := os.WriteFile(f, []byte("{}\n"), 0o644); err != nil {
			t.Fatalf("prepare %s: %v", f, err)
		}
	}
	for _, f := range []string{oldTrace, oldMetrics, unrelated} {
		if err := os.Chtimes(f, oldTime, oldTime); err != nil {
			t.Fatalf("chtimes %s: %v", f, err)
		}
	}

	t.Setenv("YAGENT_TELEMETRY", "local")
	if err := Init(Config{Dir: dir}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = Shutdown(context.Background()) })

	// span 信封与指标文件同属一天的遥测，保留期清扫必须两种一起清。
	for _, f := range []string{oldTrace, oldMetrics} {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Fatalf("超出保留期的旧文件 %s 未被清扫：%v", filepath.Base(f), err)
		}
	}
	for _, f := range []string{freshSessionTrace, freshDateTrace, unrelated} {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("%s 不该被清扫：%v", filepath.Base(f), err)
		}
	}
}

func TestInitReentrant(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	t.Setenv("YAGENT_TELEMETRY", "local")

	if err := Init(Config{Dir: dirA}); err != nil {
		t.Fatalf("Init A: %v", err)
	}
	AddCounter("test.a", 1, nil)

	if err := Init(Config{Dir: dirB}); err != nil {
		t.Fatalf("Init B: %v", err)
	}
	t.Cleanup(func() { _ = Shutdown(context.Background()) })
	AddCounter("test.b", 1, nil)

	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	hasMetric := func(lines []map[string]any, name string) bool {
		for _, ln := range lines {
			if ln["type"] != "metric" {
				continue
			}
			if m, _ := ln["metric"].(map[string]any); m["name"] == name {
				return true
			}
		}
		return false
	}
	linesA := readJSONLines(t, dirA)
	linesB := readJSONLines(t, dirB)
	if !hasMetric(linesA, "test.a") {
		t.Fatal("旧 store 在重建前应已 flush 出 test.a")
	}
	if !hasMetric(linesB, "test.b") {
		t.Fatal("新 store 应写出 test.b")
	}
	if hasMetric(linesB, "test.a") {
		t.Fatal("新 store 不应写出旧的 test.a")
	}
}

func TestContentModeValue(t *testing.T) {
	// 默认值是 off：不上报消息体（正文会让 trace 文件迅速膨胀）。
	t.Setenv("YAGENT_TELEMETRY", "off")
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "")
	t.Cleanup(ResetContentMode)

	if err := Init(Config{Dir: t.TempDir()}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if got := ContentModeValue(); got != ContentOff {
		t.Fatalf("默认内容级别应为 off，得到 %v", got)
	}

	// 显式写 ref / full 才采集正文。
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "ref")
	if err := Init(Config{Dir: t.TempDir()}); err != nil {
		t.Fatalf("Init env ref: %v", err)
	}
	if got := ContentModeValue(); got != ContentRef {
		t.Fatalf("env ref 得到 %v", got)
	}

	if err := Init(Config{Dir: t.TempDir(), Content: ContentFull}); err != nil {
		t.Fatalf("Init full: %v", err)
	}
	if got := ContentModeValue(); got != ContentFull {
		t.Fatalf("显式 ContentFull 得到 %v", got)
	}

	t.Setenv("YAGENT_TELEMETRY_CONTENT", "full")
	if err := Init(Config{Dir: t.TempDir()}); err != nil {
		t.Fatalf("Init env full: %v", err)
	}
	if got := ContentModeValue(); got != ContentFull {
		t.Fatalf("env full 得到 %v", got)
	}
}
