package recovery

//
//

import (
	"context"
	"testing"
	"time"

	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
)

func TestCircuitBreakerOpenRecordsMetricOnBothTransitions(t *testing.T) {
	dir := t.TempDir()
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	cb := NewCircuitBreaker(1, time.Minute)
	cb.Failure()

	if got := cb.State(); got != "open" {
		t.Fatalf("state = %q, want open（用例前提：第一次失败就熔断）", got)
	}
	cb.Failure()

	cb.mu.Lock()
	cb.state = "half-open"
	cb.mu.Unlock()
	cb.Failure() // half-open→open
	if got := cb.State(); got != "open" {
		t.Fatalf("state = %q, want open（探针失败必须重新熔断）", got)
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("telemetry.Shutdown: %v", err)
	}

	values := recoveryMetricValues(t, readRecoveryTelemetryLines(t, dir), genai.MetricCircuitBreakerOpenCount)
	if len(values) != 2 {
		t.Fatalf("%s 记录数 = %d (%v), want 2（两条跃迁各一次；已 open 的再次失败不记）",
			genai.MetricCircuitBreakerOpenCount, len(values), values)
	}
	for i, v := range values {
		if v != 1 {
			t.Errorf("%s[%d] = %v, want 1（每次跃迁该 +1）", genai.MetricCircuitBreakerOpenCount, i, v)
		}
	}
}

func readRecoveryTelemetryLines(t *testing.T, dir string) []map[string]any {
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

func recoveryMetricValues(t *testing.T, lines []map[string]any, name string) []float64 {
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
