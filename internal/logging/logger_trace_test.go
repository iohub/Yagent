package logging

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"yagent/internal/telemetry"
)

func TestTraceHandler_StampsTraceFieldsFromCtx(t *testing.T) {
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

	buf.Reset()
	logger.InfoContext(context.Background(), "no trace")
	out = buf.String()
	if strings.Contains(out, "trace_id") || strings.Contains(out, "span_id") {
		t.Errorf("无 span 的 ctx 不该多出 trace 字段：%s", out)
	}
}
