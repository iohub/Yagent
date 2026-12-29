package memory

// rollout_writer_depth_test.go — yagent.rollout.queue.depth 的 hermetic 闸门（设计文档 §8）。
//
// 这条 gauge 的语义是「队列上限 256 的当下占用」，它是**直接的用户可感卡顿来源**：队列满了
// 生产者就地阻塞（背压），rollout 是 /resume 唯一的事实来源，一条都不能丢，所以不能像事件总线
// 那样丢了再计数 —— 只能上报深度。用例钉住两件事：
//   ① 入队之后上报的是入队**当下**的深度（1、2，不是容量）；
//   ② 上报是纯观测，背压语义不变（这里不碰写循环，只造收件箱那半边）。
//
// 遥测是进程级单例：本包没有 TestMain 关掉默认模式，所以用例自己 Init（显式字段优先于 env）、
// 用完 Shutdown，再读本地 jsonl 里的 metric 行。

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

func TestEnqueueReportsRolloutQueueDepthGauge(t *testing.T) {
	dir := t.TempDir()
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	// 只造收件箱那半边：enqueueLocked 不碰 file/buf，quit/loopDone 保持打开，所以两条都
	// 确定走「入队」分支（而不是 quit / 写循环已退出的分支）。
	w := &RolloutWriter{
		enabled:  true,
		q:        make(chan rolloutJob, rolloutQueueSize),
		quit:     make(chan struct{}),
		loopDone: make(chan struct{}),
	}
	for i := 0; i < 2; i++ {
		if err := w.enqueueLocked("response_item", []byte("{}\n")); err != nil {
			t.Fatalf("enqueueLocked[%d]: %v", i, err)
		}
	}
	if n := len(w.q); n != 2 {
		t.Fatalf("队列深度 = %d, want 2（用例前提：两条都进了收件箱）", n)
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("telemetry.Shutdown: %v", err)
	}

	depths := memoryGaugeValues(t, readMemoryTelemetryLines(t, dir), genai.MetricRolloutQueueDepth)
	if len(depths) != 2 || depths[0] != 1 || depths[1] != 2 {
		t.Errorf("%s = %v, want [1 2]（每次入队上报当下深度）", genai.MetricRolloutQueueDepth, depths)
	}
}

// readMemoryTelemetryLines 逐行解析 dir 下全部 *.jsonl（读之前必须先 Shutdown flush）。
func readMemoryTelemetryLines(t *testing.T, dir string) []map[string]any {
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

// memoryGaugeValues 按落盘顺序取出某个指标的全部取值（gauge 每次 set 一行）。
func memoryGaugeValues(t *testing.T, lines []map[string]any, name string) []float64 {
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
