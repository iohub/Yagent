package logging

// logger_trace_test.go — 设计文档 §7 #10 的闸门：traceHandler 是"兜底"那一层，
// 它必须做到两件事：
//   ① ctx 上有 span → 每条日志自动多出 trace_id / span_id（调用点不必自己加字段）；
//   ② ctx 上没有 span（遥测 off / 裸 context.Background()）→ 一个字段都不加，
//      record 与未套这一层时逐字节一致（所以存量日志断言不会红）。

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"yagent/internal/telemetry"
)

func TestTraceHandler_StampsTraceFieldsFromCtx(t *testing.T) {
	// Dir 指到 t.TempDir()：这条用例会真的起一次 store，绝不能写到 ~/.yagent 去。
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: t.TempDir()}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	defer func() { _ = telemetry.Shutdown(context.Background()) }()

	ctx, span := telemetry.Start(context.Background(), "test-span", telemetry.SpanKindInternal)
	if span == nil {
		t.Fatal("遥测已 init 成 local，Start 不该返回 nil span")
	}
	defer span.End()

	var buf bytes.Buffer
	logger := slog.New(traceHandler{slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})})

	logger.InfoContext(ctx, "with trace")
	out := buf.String()
	if !strings.Contains(out, "trace_id="+span.TraceID()) {
		t.Errorf("带 span 的日志缺 trace_id：%s", out)
	}
	if !strings.Contains(out, "span_id="+span.SpanID()) {
		t.Errorf("带 span 的日志缺 span_id：%s", out)
	}

	// 同一个 handler，换成一个没有 span 的 ctx：字段必须一个都不多。
	buf.Reset()
	logger.InfoContext(context.Background(), "no trace")
	out = buf.String()
	if strings.Contains(out, "trace_id") || strings.Contains(out, "span_id") {
		t.Errorf("无 span 的 ctx 不该多出 trace 字段：%s", out)
	}
}
