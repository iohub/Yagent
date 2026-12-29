package recovery

// circuit_breaker_telemetry_test.go — yagent.circuit_breaker.open.count 的 hermetic 闸门（设计文档 §8）。
//
// 熔断器跃迁到 open 在 Failure() 里有两处：closed→open（失败数到阈值）与 half-open→open（探针
// 失败，立刻重新熔断）。两处都要各自 +1 —— 少记一处，"恢复失败又被打回去"这件事在指标上就看不
// 见了。用例钉住两条跃迁各记一次，且该 counter 不带标签（低基数纪律：没有"熔断器名"这个维度键，
// 调用方传的 name 只做占位）。
//
// 遥测是进程级单例：本包没有 TestMain 把默认模式关掉，所以用例自己 Init（显式字段优先于 env）、
// 用完 Shutdown，再读本地 jsonl 里的 metric 行。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
	cb.Failure() // closed→open（failures 1 ≥ threshold 1）
	if got := cb.State(); got != "open" {
		t.Fatalf("state = %q, want open（用例前提：第一次失败就熔断）", got)
	}
	cb.Failure() // 已经 open：switch 里没有 open 分支，不该再加计数

	// 把状态摆到 half-open（等价于 Allow() 在 resetTimeout 之后放行的那个瞬间），再失败一次。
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

// readRecoveryTelemetryLines 逐行解析 dir 下全部 *.jsonl（读之前必须先 Shutdown flush）。
func readRecoveryTelemetryLines(t *testing.T, dir string) []map[string]any {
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

// recoveryMetricValues 按落盘顺序取出某个指标的全部取值。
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
