package telemetry

import (
	"context"
	"errors"
	"sync"
	"testing"
)

type offModeCtxKey struct{}

func TestFromNilAndNilSpanSafe(t *testing.T) {
	if From(nil) != nil {
		t.Fatal("From(nil) 应为 nil")
	}
	if From(context.Background()) != nil {
		t.Fatal("无 span 的 ctx 上 From 应为 nil")
	}
	if TraceID(nil) != "" || TraceID(context.Background()) != "" {
		t.Fatal("无 span 时 TraceID 应为空串")
	}
	if SpanID(nil) != "" || SpanID(context.Background()) != "" {
		t.Fatal("无 span 时 SpanID 应为空串")
	}

	// nil *Span 的每个方法都必须安全 no-op。
	var s *Span
	s.End()
	s.SetAttr("a", 1)
	s.SetAttrs(map[string]any{"a": 1})
	s.AddEvent("e", map[string]any{"k": "v"})
	s.AddLink("t", "s")
	s.SetError(errors.New("boom"))
	s.SetErrorType("boom_type")
	s.SetError(nil)
	if s.IsRecording() {
		t.Fatal("nil span 的 IsRecording 应为 false")
	}
	if s.TraceID() != "" || s.SpanID() != "" {
		t.Fatal("nil span 的 TraceID/SpanID 应为空串")
	}
}

func TestParentChildTraceIDs(t *testing.T) {
	initTestLocal(t)

	ctx, parent := Start(context.Background(), "root_span", SpanKindInternal)
	if parent == nil {
		t.Fatal("local 模式下 Start 不应返回 nil span")
	}
	if !parent.IsRecording() {
		t.Fatal("未 End 的 span IsRecording 应为 true")
	}
	if len(parent.TraceID()) != 32 {
		t.Fatalf("trace_id 应为 32 位 hex，得到 %q", parent.TraceID())
	}
	if len(parent.SpanID()) != 16 {
		t.Fatalf("span_id 应为 16 位 hex，得到 %q", parent.SpanID())
	}
	if parent.ParentID != "" {
		t.Fatalf("根 span 的 ParentID 应为空，得到 %q", parent.ParentID)
	}
	if From(ctx) != parent {
		t.Fatal("Start 返回的 ctx 上应能 From 回同一个 span")
	}
	if TraceID(ctx) != parent.TraceID() || SpanID(ctx) != parent.SpanID() {
		t.Fatal("TraceID/SpanID 便捷函数应与 span 一致")
	}

	childCtx, child := Start(ctx, "child_span", SpanKindClient)
	if child == nil {
		t.Fatal("child span 为 nil")
	}
	if child.TraceID() != parent.TraceID() {
		t.Fatalf("子 span 应继承父 trace_id：%q != %q", child.TraceID(), parent.TraceID())
	}
	if child.ParentID != parent.SpanID() {
		t.Fatalf("子 span 的 ParentID 应为父 SpanID：%q != %q", child.ParentID, parent.SpanID())
	}
	if child.Kind != SpanKindClient {
		t.Fatalf("kind = %v, want client", child.Kind)
	}

	_, grand := Start(childCtx, "grand_child", SpanKindInternal)
	if grand.TraceID() != parent.TraceID() || grand.ParentID != child.SpanID() {
		t.Fatalf("孙 span 挂错：trace=%q parent=%q", grand.TraceID(), grand.ParentID)
	}

	// WithRoot 忽略 ctx 上的父 span，另起 trace。
	_, other := Start(childCtx, "new_root", SpanKindInternal, WithRoot())
	if other.TraceID() == parent.TraceID() {
		t.Fatal("WithRoot 应另起 trace_id")
	}
	if other.ParentID != "" {
		t.Fatalf("WithRoot 的 ParentID 应为空，得到 %q", other.ParentID)
	}

	grand.End()
	child.End()
	other.End()
	parent.End()
	if parent.IsRecording() {
		t.Fatal("End 之后 IsRecording 应为 false")
	}
	// End 幂等：重复调用不 panic。
	parent.End()
}

func TestParallelSiblingSpansShareParent(t *testing.T) {
	initTestLocal(t)

	ctx, parent := Start(context.Background(), "root", SpanKindInternal)
	if parent == nil {
		t.Fatal("parent 为 nil")
	}

	const n = 16
	parentIDs := make([]string, n)
	traceIDs := make([]string, n)
	spans := make([]*Span, n)

	// 并行工具批语义：每个 goroutine 从同一个父 ctx 里 Start，兄弟 span 的 ParentID 必须相同。
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, s := Start(ctx, "execute_tool", SpanKindInternal)
			if s == nil {
				return
			}
			s.SetAttr("idx", i)
			s.AddEvent("tick", map[string]any{"i": i})
			spans[i] = s
			parentIDs[i] = s.ParentID
			traceIDs[i] = s.TraceID()
		}(i)
	}
	wg.Wait()

	for i := 0; i < n; i++ {
		if parentIDs[i] != parent.SpanID() {
			t.Fatalf("兄弟 %d 的 ParentID = %q, want %q", i, parentIDs[i], parent.SpanID())
		}
		if traceIDs[i] != parent.TraceID() {
			t.Fatalf("兄弟 %d 的 TraceID = %q, want %q", i, traceIDs[i], parent.TraceID())
		}
	}

	// 同一个 span 被多 goroutine 并发写 + 并发 End（-race 下验证互斥）。
	var wg2 sync.WaitGroup
	for i := 0; i < n; i++ {
		wg2.Add(1)
		go func(i int) {
			defer wg2.Done()
			spans[i].SetAttr("done", true)
			spans[i].AddEvent("end", nil)
			spans[i].End()
		}(i)
	}
	wg2.Wait()
	parent.End()
}

func TestOffModeNoop(t *testing.T) {
	t.Setenv("YAGENT_TELEMETRY", "off")
	if err := Init(Config{Dir: t.TempDir()}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if Enabled() {
		t.Fatal("off 模式 Enabled() 应为 false")
	}
	ctx := context.WithValue(context.Background(), offModeCtxKey{}, "v")
	out, span := Start(ctx, "x", SpanKindInternal)
	if span != nil {
		t.Fatal("off 模式 Start 应返回 nil span")
	}
	if out != ctx {
		t.Fatal("off 模式 Start 应原样返回 ctx")
	}
	if From(out) != nil {
		t.Fatal("off 模式 ctx 上不应挂 span")
	}
	if TraceID(out) != "" || SpanID(out) != "" {
		t.Fatal("off 模式 TraceID/SpanID 应为空串")
	}
	// meter 在 off 模式退化为 no-op，不 panic 不阻塞。
	AddCounter("test.counter", 1, map[string]string{"task_id": "t"})
	RecordHistogram("test.histogram", 1, nil)
	SetGauge("test.gauge", 1, nil)
}

func TestShutdownAfterCallsAreSafe(t *testing.T) {
	dir := initTestLocal(t)
	_, span := Start(context.Background(), "before_shutdown", SpanKindInternal)
	if span == nil {
		t.Fatal("span 为 nil")
	}
	span.End()
	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	// Shutdown 之后的调用不得 panic、不得阻塞。
	AddCounter("test.after", 1, nil)
	RecordHistogram("test.after", 1, nil)
	SetGauge("test.after", 1, nil)
	out, after := Start(context.Background(), "after_shutdown", SpanKindInternal)
	if after != nil {
		t.Fatal("Shutdown 后 Start 应返回 nil span")
	}
	if out == nil {
		t.Fatal("Shutdown 后 Start 仍应返回可用 ctx")
	}
	if Enabled() {
		t.Fatal("Shutdown 后 Enabled() 应为 false")
	}
	if err := Shutdown(context.Background()); err != nil {
		t.Fatalf("重复 Shutdown 应为 nil：%v", err)
	}
	lines := readJSONLines(t, dir)
	if len(lines) == 0 {
		t.Fatal("Shutdown 后应能读到落盘的行")
	}
	for _, ln := range lines {
		if m, _ := ln["metric"].(map[string]any); m != nil {
			if m["name"] == "test.after" {
				t.Fatal("Shutdown 之后的指标不应落盘")
			}
		}
	}
}
