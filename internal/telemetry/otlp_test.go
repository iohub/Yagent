package telemetry

// otlp_test.go — 落盘格式（OTLP JSON 信封 + 独立指标文件）的 hermetic 测试。
//
// 钉的是**写出去的真实字节**，不是内存里的结构：agx（agx-tui）按文件内容识别格式，
// 所以「trace 文件是单个 JSON 且顶层含 resourceSpans」本身就是对外契约。本文件的用例
// 都不注入 session，span 走「无 session 回退 <date>.jsonl」这条路径（按 session 命名
// 见 session_test.go）。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// todayTracePath / todayMetricsPath 是当天两个落盘文件（日期口径与 store 一致：本地日期）。
// todayTracePath 是**无 session 回退**的 trace 文件路径（注入了 session 的 span 落
// <session_id>.jsonl）；todayMetricsPath 是当天的指标文件（指标始终按日期命名）。
func todayTracePath(dir string) string {
	return filepath.Join(dir, time.Now().Format("2006-01-02")+".jsonl")
}

func todayMetricsPath(dir string) string {
	return filepath.Join(dir, time.Now().Format("2006-01-02")+".metrics.jsonl")
}

// TestStoreWritesSingleOTLPEnvelope：无 session 的 span 回退落在 <date>.jsonl 且是**单个
// JSON 信封**，指标另存 <date>.metrics.jsonl（NDJSON，行形状不变）。
func TestStoreWritesSingleOTLPEnvelope(t *testing.T) {
	dir := initTestLocal(t)

	_, span := Start(context.Background(), "chat gpt-x", SpanKindClient,
		WithAttrs(map[string]any{"yagent.test.op": "chat", "n": int64(3)}))
	if span == nil {
		t.Fatal("span 为 nil")
	}
	span.SetAttr("ok", true)
	span.AddEvent("step", map[string]any{"step": 1})
	span.End()
	AddCounter("test.counter", 2, nil)

	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	// ── span 文件：单个 JSON 信封，顶层含 resourceSpans ──
	raw, err := os.ReadFile(todayTracePath(dir))
	if err != nil {
		t.Fatalf("读 span 文件: %v", err)
	}
	trimmed := strings.TrimSpace(string(raw))
	if strings.Count(trimmed, "\n") != 0 {
		t.Errorf("<date>.jsonl 必须是**单个** JSON 信封（agx 逐行 NDJSON 一定解析失败），实际有多行:\n%s", trimmed)
	}
	if !strings.Contains(trimmed, `"resourceSpans"`) {
		t.Errorf("<date>.jsonl 缺少 resourceSpans 顶层键: %s", trimmed)
	}
	var env map[string]any
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("信封不是合法 JSON: %v\n%s", err, trimmed)
	}
	if _, ok := env["resourceSpans"].([]any); !ok {
		t.Fatalf("resourceSpans 不是数组: %v", env["resourceSpans"])
	}

	// 信封里必须带 resource.service.name=yagent 与一个固定 scope.name（查看器靠它们分源）。
	if !strings.Contains(trimmed, `"service.name"`) || !strings.Contains(trimmed, otlpServiceNameKey) {
		t.Errorf("resource 属性缺 %s: %s", otlpServiceNameKey, trimmed)
	}
	if !strings.Contains(trimmed, otlpScopeName) {
		t.Errorf("scopeSpans 缺固定 scope name %q", otlpScopeName)
	}

	// ── 指标文件：NDJSON，仍是 {type:"metric", metric:{…}} 行 ──
	metricsRaw, err := os.ReadFile(todayMetricsPath(dir))
	if err != nil {
		t.Fatalf("读指标文件: %v", err)
	}
	if strings.Contains(string(metricsRaw), `"resourceSpans"`) {
		t.Errorf("指标文件不该被写成信封: %s", metricsRaw)
	}
	var sawMetric bool
	for _, line := range strings.Split(strings.TrimSpace(string(metricsRaw)), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("指标行不可解析: %v\n%s", err, line)
		}
		if rec["type"] != "metric" {
			t.Errorf("指标文件里出现了非 metric 行: %v", rec)
		}
		if m, _ := rec["metric"].(map[string]any); m["name"] == "test.counter" {
			sawMetric = true
		}
	}
	if !sawMetric {
		t.Errorf("指标文件里没有 test.counter: %s", metricsRaw)
	}

	// ── 解码器往返：信封还原成原来的 span 行形状 ──
	spans, err := DecodeSpans(raw)
	if err != nil {
		t.Fatalf("DecodeSpans: %v", err)
	}
	if len(spans) != 1 {
		t.Fatalf("解码出 %d 条 span，want 1", len(spans))
	}
	sp := spans[0]
	if sp["name"] != "chat gpt-x" || sp["kind"] != "client" {
		t.Errorf("解码后的 name/kind 不对: %v / %v", sp["name"], sp["kind"])
	}
	if sp["trace_id"] != span.TraceID() || sp["span_id"] != span.SpanID() {
		t.Errorf("解码后的 ID 不对: %v / %v", sp["trace_id"], sp["span_id"])
	}
	if sp["parent_id"] != "" {
		t.Errorf("根 span 的 parent_id 应为空，得到 %v", sp["parent_id"])
	}
	attrs, _ := sp["attrs"].(map[string]any)
	if attrs["yagent.test.op"] != "chat" || attrs["ok"] != true || attrs["n"] != int64(3) {
		t.Errorf("解码后的 attrs 不对: %v", attrs)
	}
	events, _ := sp["events"].([]any)
	if len(events) != 1 {
		t.Fatalf("解码后的 events 应有 1 条: %v", events)
	}
	ev, _ := events[0].(map[string]any)
	if ev["name"] != "step" {
		t.Errorf("event name = %v, want step", ev["name"])
	}
	if a, _ := ev["attrs"].(map[string]any); a["step"] != int64(1) {
		t.Errorf("event attrs 不对: %v", ev["attrs"])
	}
	if d, _ := sp["duration_ms"].(float64); d < 0 {
		t.Errorf("duration_ms = %v，不应为负", sp["duration_ms"])
	}
}

// TestStoreEnvelopeKeepsSpansAcrossFlushesAndRestarts：信封整份重写，所以「当天已落的
// span」必须在多次 flush 之间、以及进程重启（重新 Init 同一个 dir）之后都还在。
func TestStoreEnvelopeKeepsSpansAcrossFlushesAndRestarts(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("YAGENT_TELEMETRY", "local")

	writeOne := func(name string) {
		if err := Init(Config{Dir: dir}); err != nil {
			t.Fatalf("Init: %v", err)
		}
		_, sp := Start(context.Background(), name, SpanKindInternal)
		if sp == nil {
			t.Fatalf("%s: span 为 nil", name)
		}
		sp.End()
		if err := Shutdown(context.Background()); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
	}
	writeOne("first_process_span")

	// 重启：新 store 在当天首次写之前必须把已有信封读回来合并，否则会把上一个进程的覆盖掉。
	writeOne("second_process_span")

	raw, err := os.ReadFile(todayTracePath(dir))
	if err != nil {
		t.Fatalf("读 span 文件: %v", err)
	}
	spans, err := DecodeSpans(raw)
	if err != nil {
		t.Fatalf("DecodeSpans: %v", err)
	}
	names := map[string]bool{}
	for _, sp := range spans {
		if n, ok := sp["name"].(string); ok {
			names[n] = true
		}
	}
	for _, want := range []string{"first_process_span", "second_process_span"} {
		if !names[want] {
			t.Errorf("信封里缺 span %q（已落: %v）", want, names)
		}
	}
}

// TestStoreMigratesLegacyNDJSON：升级当天的旧 <date>.jsonl 是 NDJSON。它必须被**迁移**成
// 信封里的 span（旧 span 不能丢），而旧 metric 行不该被塞进 span 文件。
func TestStoreMigratesLegacyNDJSON(t *testing.T) {
	dir := t.TempDir()
	legacy := `{"ts":"2026-01-01T00:00:00Z","service":"yagent","type":"span","span":{"trace_id":"0123456789abcdef0123456789abcdef","span_id":"0123456789abcdef","parent_id":"","name":"legacy_span","kind":"internal","start":"2026-01-01T00:00:00Z","end":"2026-01-01T00:00:01Z","duration_ms":1000,"status":"ok","error_type":"","attrs":{"a":1},"events":[],"links":[]}}` + "\n" +
		`{"ts":"2026-01-01T00:00:00Z","service":"yagent","type":"metric","metric":{"name":"legacy.metric","kind":"counter","value":1,"labels":{}}}` + "\n"
	if err := os.WriteFile(todayTracePath(dir), []byte(legacy), 0o644); err != nil {
		t.Fatalf("prepare legacy file: %v", err)
	}

	t.Setenv("YAGENT_TELEMETRY", "local")
	if err := Init(Config{Dir: dir}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = Shutdown(context.Background()) })
	_, sp := Start(context.Background(), "new_span", SpanKindInternal)
	if sp == nil {
		t.Fatal("span 为 nil")
	}
	sp.End()
	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	raw, err := os.ReadFile(todayTracePath(dir))
	if err != nil {
		t.Fatalf("读 span 文件: %v", err)
	}
	spans, err := DecodeSpans(raw)
	if err != nil {
		t.Fatalf("迁移后的文件不是合法信封: %v\n%s", err, raw)
	}
	names := map[string]bool{}
	for _, s := range spans {
		if n, ok := s["name"].(string); ok {
			names[n] = true
		}
	}
	if !names["legacy_span"] {
		t.Errorf("旧 NDJSON 的 span 没被迁移进信封（已落: %v）", names)
	}
	if !names["new_span"] {
		t.Errorf("新 span 没落进信封（已落: %v）", names)
	}
	if strings.Contains(string(raw), "legacy.metric") {
		t.Error("旧 NDJSON 的 metric 行不该被搬进 span 信封")
	}
}

// TestStoreOverwritesUnparsableTraceFile：当天文件不可解析时忽略旧内容、直接覆盖
// （不能因为一个坏文件让当天的遥测从此写不出去）。
func TestStoreOverwritesUnparsableTraceFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(todayTracePath(dir), []byte("这不是 JSON\n"), 0o644); err != nil {
		t.Fatalf("prepare garbage file: %v", err)
	}

	t.Setenv("YAGENT_TELEMETRY", "local")
	if err := Init(Config{Dir: dir}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = Shutdown(context.Background()) })
	_, sp := Start(context.Background(), "after_garbage", SpanKindInternal)
	if sp == nil {
		t.Fatal("span 为 nil")
	}
	sp.End()
	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	raw, err := os.ReadFile(todayTracePath(dir))
	if err != nil {
		t.Fatalf("读 span 文件: %v", err)
	}
	spans, err := DecodeSpans(raw)
	if err != nil {
		t.Fatalf("坏文件没被覆盖成合法信封: %v\n%s", err, raw)
	}
	if len(spans) != 1 || spans[0]["name"] != "after_garbage" {
		t.Errorf("覆盖后的信封内容不对: %v", spans)
	}
}

// TestDecodeSpansRejectsNonEnvelope：解码器对外导出，喂错东西必须报错而不是静默返回空。
func TestDecodeSpansRejectsNonEnvelope(t *testing.T) {
	if _, err := DecodeSpans([]byte(`{"ts":"x","type":"span"}`)); err == nil {
		t.Error("非信封输入应报错")
	}
	if _, err := DecodeSpans([]byte(`{"resourceSpans": 3}`)); err == nil {
		t.Error("resourceSpans 形状不对应报错")
	}
}

// TestReadTraceLinesReadsBothFiles：ReadTraceLines 把信封与指标文件还原成同一套行形状
// （各包测试读取器都走它）。
func TestReadTraceLinesReadsBothFiles(t *testing.T) {
	dir := initTestLocal(t)

	_, sp := Start(context.Background(), "readable", SpanKindServer)
	if sp == nil {
		t.Fatal("span 为 nil")
	}
	sp.End()
	SetGauge("test.gauge", 4, nil)
	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	lines, err := ReadTraceLines(dir)
	if err != nil {
		t.Fatalf("ReadTraceLines: %v", err)
	}
	var sawSpan, sawMetric bool
	for _, ln := range lines {
		if ln["ts"] == nil || ln["ts"] == "" {
			t.Errorf("每行都应有 ts: %v", ln)
		}
		switch ln["type"] {
		case "span":
			if payload, _ := ln["span"].(map[string]any); payload["name"] == "readable" {
				sawSpan = true
			}
		case "metric":
			if payload, _ := ln["metric"].(map[string]any); payload["name"] == "test.gauge" {
				sawMetric = true
			}
		}
	}
	if !sawSpan || !sawMetric {
		t.Errorf("ReadTraceLines 应同时读回 span 与 metric：span=%v metric=%v", sawSpan, sawMetric)
	}
}
