package telemetry

// session_test.go — trace 文件按 session_id 命名（<session_id>.jsonl）的 hermetic 测试。
//
// 契约（设计文档 §9）：
//   - ctx 上带 telemetry.WithSessionID → span 落 <session_id>.jsonl（净化后作文件名）；
//   - 没有 session 的路径（如 HTTP）→ 回退 <date>.jsonl（改造前的行为）；
//   - 指标始终 <date>.metrics.jsonl（按日期，不变）；
//   - 同一 session 重启后合并既有文件；同进程多个 session 各落各的文件；
//   - 非法字符的 session_id 净化成安全文件名（不路径穿越）；
//   - ReadTraceLines 按 mtime 升序读文件（文件名不再有日期语义）。
//
// 遥测是进程级单例：本文件所有用例串行执行（不写 t.Parallel）。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSessionContextRoundTrip(t *testing.T) {
	if got := SessionIDFrom(nil); got != "" {
		t.Errorf("SessionIDFrom(nil) = %q, want 空", got)
	}
	base := context.Background()
	if ctx := WithSessionID(base, ""); ctx != base {
		t.Error("空 sessionID 时 WithSessionID 应原样返回 ctx（no-op）")
	}
	if ctx := WithSessionID(nil, "s1"); ctx != nil {
		t.Error("nil ctx 时 WithSessionID 应原样返回 nil（nil-safe，不 panic）")
	}
	ctx := WithSessionID(base, "s1")
	if got := SessionIDFrom(ctx); got != "s1" {
		t.Errorf("SessionIDFrom = %q, want s1", got)
	}
	if got := SessionIDFrom(base); got != "" {
		t.Errorf("未注入 session 的 ctx: SessionIDFrom = %q, want 空", got)
	}
	// 派生 ctx（WithCancel/WithValue）必须继续带着 session。
	derived, cancel := context.WithCancel(ctx)
	defer cancel()
	if got := SessionIDFrom(derived); got != "s1" {
		t.Errorf("派生 ctx 丢了 session: %q", got)
	}
}

func TestTraceFileKey(t *testing.T) {
	const date = "2026-01-02"
	cases := []struct {
		name      string
		sessionID string
		want      string
	}{
		{"无 session 回退日期", "", date},
		{"净化后为空回退日期", "///", date},
		{"uuid 原样保留", "550e8400-e29b-41d4-a716-446655440000", "550e8400-e29b-41d4-a716-446655440000"},
		{"路径分隔符与空白折叠成下划线", "../evil/session id", "evil_session_id"},
		{"点号被净化（不会撞上 metrics 后缀）", "2026-01-02.metrics", "2026-01-02_metrics"},
		{"控制字符被净化", "a\tb\nc", "a_b_c"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := traceFileKey(tc.sessionID, date); got != tc.want {
				t.Errorf("traceFileKey(%q) = %q, want %q", tc.sessionID, got, tc.want)
			}
		})
	}
}

func TestSanitizeTraceKeyLengthCap(t *testing.T) {
	long := strings.Repeat("a", maxTraceKeyLen+50)
	other := strings.Repeat("a", maxTraceKeyLen+49) + "b"
	got, gotOther := sanitizeTraceKey(long), sanitizeTraceKey(other)
	if len(got) != maxTraceKeyLen {
		t.Fatalf("净化后长度 = %d, want %d", len(got), maxTraceKeyLen)
	}
	if got != sanitizeTraceKey(long) {
		t.Error("净化必须是确定性的（同输入同输出）")
	}
	if got == gotOther {
		t.Error("两个不同的超长 session_id 截断后撞进了同一个文件名")
	}
	for _, r := range got {
		keep := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_'
		if !keep {
			t.Errorf("净化结果含非白名单字符 %q: %q", r, got)
		}
	}
}

// TestStoreWritesTraceFilePerSession：带 session 的 span 落 <session_id>.jsonl（内容仍是
// 单个 OTLP 信封），无 session 的落 <date>.jsonl，指标仍落 <date>.metrics.jsonl；
// 同进程两个 session 各落各的文件、互不干扰，子 span 从父 ctx 派生也继承 session。
func TestStoreWritesTraceFilePerSession(t *testing.T) {
	dir := initTestLocal(t)

	ctxA := WithSessionID(context.Background(), "session-aaa")
	ctxA, parent := Start(ctxA, "span_a_root", SpanKindInternal)
	if parent == nil {
		t.Fatal("span 为 nil")
	}
	// 子 span 从父 ctx 派生：不重新注入 session 也应落进同一个 session 文件。
	_, child := Start(ctxA, "span_a_child", SpanKindClient)
	if child == nil {
		t.Fatal("child span 为 nil")
	}
	child.End()
	parent.End()

	ctxB := WithSessionID(context.Background(), "session-bbb")
	_, spB := Start(ctxB, "span_b", SpanKindInternal)
	if spB == nil {
		t.Fatal("span 为 nil")
	}
	spB.End()

	// 无 session 的路径（如 HTTP）：回退 <date>.jsonl。
	_, spNo := Start(context.Background(), "span_nosession", SpanKindInternal)
	if spNo == nil {
		t.Fatal("span 为 nil")
	}
	spNo.End()

	AddCounter("test.counter", 1, nil)
	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	dateTraceFile := time.Now().Format("2006-01-02") + ".jsonl"
	cases := []struct {
		file    string
		want    []string
		notWant []string
	}{
		{"session-aaa.jsonl", []string{"span_a_root", "span_a_child"}, []string{"span_b", "span_nosession"}},
		{"session-bbb.jsonl", []string{"span_b"}, []string{"span_a_root", "span_nosession"}},
		{dateTraceFile, []string{"span_nosession"}, []string{"span_a_root", "span_b"}},
	}
	for _, tc := range cases {
		path := filepath.Join(dir, tc.file)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("读 %s: %v", tc.file, err)
		}
		// 仍是单个 OTLP JSON 信封（agx 逐行 NDJSON 一定解析失败）。
		if trimmed := strings.TrimSpace(string(raw)); strings.Count(trimmed, "\n") != 0 {
			t.Errorf("%s 必须是单个 JSON 信封，实际有多行:\n%s", tc.file, trimmed)
		}
		if !strings.Contains(string(raw), `"resourceSpans"`) {
			t.Errorf("%s 缺少 resourceSpans 顶层键", tc.file)
		}
		spans, err := DecodeSpans(raw)
		if err != nil {
			t.Fatalf("DecodeSpans(%s): %v", tc.file, err)
		}
		names := map[string]bool{}
		for _, sp := range spans {
			if n, ok := sp["name"].(string); ok {
				names[n] = true
			}
		}
		for _, want := range tc.want {
			if !names[want] {
				t.Errorf("%s 缺 span %q（已有 %v）", tc.file, want, names)
			}
		}
		for _, notWant := range tc.notWant {
			if names[notWant] {
				t.Errorf("%s 不该含 span %q（已有 %v）", tc.file, notWant, names)
			}
		}
	}

	// 指标文件保持日期命名（<date>.metrics.jsonl），且行形状没被 session 字段污染。
	metricsRaw, err := os.ReadFile(todayMetricsPath(dir))
	if err != nil {
		t.Fatalf("指标文件应仍按日期命名: %v", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(metricsRaw)), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("指标行不可解析: %v\n%s", err, line)
		}
		for k := range rec {
			if strings.EqualFold(k, "session") {
				t.Errorf("metric 行多出了 session 字段（落盘形状被改了）: %v", rec)
			}
		}
	}
}

// TestStoreSessionEnvelopeMergesAcrossRestart：同一个 session 跨进程重启（重新 Init 同一个
// dir）时，首次 flush 必须把磁盘上已有的 <session_id>.jsonl 读回来合并 —— 否则新进程会把
// 上一个进程落的 span 覆盖掉。
func TestStoreSessionEnvelopeMergesAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("YAGENT_TELEMETRY", "local")

	writeOne := func(name string) {
		if err := Init(Config{Dir: dir}); err != nil {
			t.Fatalf("Init: %v", err)
		}
		_, sp := Start(WithSessionID(context.Background(), "session-restart"), name, SpanKindInternal)
		if sp == nil {
			t.Fatalf("%s: span 为 nil", name)
		}
		sp.End()
		if err := Shutdown(context.Background()); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
	}
	writeOne("before_restart")
	writeOne("after_restart")

	raw, err := os.ReadFile(filepath.Join(dir, "session-restart.jsonl"))
	if err != nil {
		t.Fatalf("读 session 文件: %v", err)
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
	for _, want := range []string{"before_restart", "after_restart"} {
		if !names[want] {
			t.Errorf("session 信封里缺 span %q（已落: %v）", want, names)
		}
	}
	// 带 session 的 span 不该再落进 <date>.jsonl。
	if _, err := os.Stat(todayTracePath(dir)); !os.IsNotExist(err) {
		t.Errorf("带 session 的 span 不该落进 <date>.jsonl（stat err = %v）", err)
	}
}

// TestStoreSanitizesSessionIDForFileName：session_id 里的路径分隔符 / 空白等非法字符必须被
// 净化（不能产生子目录或路径穿越），文件仍落在 dir 下一层。
func TestStoreSanitizesSessionIDForFileName(t *testing.T) {
	dir := initTestLocal(t)

	_, sp := Start(WithSessionID(context.Background(), "../evil/session id"), "evil_span", SpanKindInternal)
	if sp == nil {
		t.Fatal("span 为 nil")
	}
	sp.End()
	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "evil_session_id.jsonl"))
	if err != nil {
		t.Fatalf("净化后的文件名应是 evil_session_id.jsonl: %v", err)
	}
	spans, err := DecodeSpans(raw)
	if err != nil {
		t.Fatalf("DecodeSpans: %v", err)
	}
	if len(spans) != 1 || spans[0]["name"] != "evil_span" {
		t.Errorf("净化后文件内容不对: %v", spans)
	}
	// 没有路径穿越：dir 的父目录里不该出现 evil 目录/文件。
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "evil")); !os.IsNotExist(err) {
		t.Errorf("session_id 的路径分隔符不该产生目录穿越（stat err = %v）", err)
	}
}

// TestReadTraceLinesOrdersFilesByModTime：trace 文件按 session_id 命名后文件名字典序不再
// 等于写入顺序，ReadTraceLines 必须按 mtime 升序（同刻按文件名）读取。
func TestReadTraceLinesOrdersFilesByModTime(t *testing.T) {
	dir := initTestLocal(t)

	writeSessionSpan := func(session, name string) {
		_, sp := Start(WithSessionID(context.Background(), session), name, SpanKindInternal)
		if sp == nil {
			t.Fatalf("%s: span 为 nil", name)
		}
		sp.End()
	}
	writeSessionSpan("session-aaa", "span_aaa")
	writeSessionSpan("session-bbb", "span_bbb")
	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	// session-bbb 的文件名字典序在后（aaa < bbb），但把它改成更早的 mtime：
	// 按 mtime 升序读的话它必须先出现。
	older := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "session-bbb.jsonl"), older, older); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	lines, err := ReadTraceLines(dir)
	if err != nil {
		t.Fatalf("ReadTraceLines: %v", err)
	}
	var order []string
	for _, ln := range lines {
		if ln["type"] != "span" {
			continue
		}
		sp, _ := ln["span"].(map[string]any)
		if n, ok := sp["name"].(string); ok {
			order = append(order, n)
		}
	}
	if len(order) != 2 || order[0] != "span_bbb" || order[1] != "span_aaa" {
		t.Errorf("文件顺序应按 mtime 升序：得到 %v，want [span_bbb span_aaa]", order)
	}
}
