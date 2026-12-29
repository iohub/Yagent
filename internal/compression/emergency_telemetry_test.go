package compression

// emergency_telemetry_test.go — yagent.context.compaction.count 的 hermetic 闸门（设计文档 §8）。
//
// 这条 counter 的回答是"这次任务被极致压缩了几次"：两档常规压缩（工具结果截断）之后仍超限才
// 会走到 EmergencyCompressMessages，而它每次调用都会把历史重建成单条 user 消息（LLM 总结成功
// 或降级截断两条路径都算一次压缩）。用例钉住：一次紧急压缩 = counter 恰好 +1，且不带标签。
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

	"yagent/internal/llm"
	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
)

func TestEmergencyCompressRecordsCompactionMetric(t *testing.T) {
	dir := t.TempDir()
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	// 只有 1 个过程块 ≤ keepLastN(3)，所以走"全部保留、不调 LLM"的分支 —— engine 传 nil 安全，
	// 用例不依赖任何 LLM 假件。maxTokens 给足，避免跑进"压缩后仍超限"的强制截断分支。
	msgs := []llm.Message{
		{Role: llm.RoleSystem, Content: "sys"},
		{Role: llm.RoleUser, Content: "原始任务"},
		{Role: llm.RoleAssistant, Content: "## Thought & Plan\n先读文件再改"},
	}
	newMsgs, stats := EmergencyCompressMessages(context.Background(), msgs, "原始任务", 100000, nil, "coding", DefaultEmergencyCompressKeepLastN)
	if stats == nil {
		t.Fatal("stats = nil，用例前提不成立")
	}
	if len(newMsgs) != 2 {
		t.Fatalf("压缩后消息数 = %d, want 2（system + 单条 user）", len(newMsgs))
	}
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("telemetry.Shutdown: %v", err)
	}

	values := compressionMetricValues(t, readCompressionTelemetryLines(t, dir), genai.MetricContextCompactionCount)
	if len(values) != 1 || values[0] != 1 {
		t.Errorf("%s = %v, want 恰好一条 1（一次紧急压缩 = +1）", genai.MetricContextCompactionCount, values)
	}
}

// readCompressionTelemetryLines 逐行解析 dir 下全部 *.jsonl（读之前必须先 Shutdown flush）。
func readCompressionTelemetryLines(t *testing.T, dir string) []map[string]any {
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

// compressionMetricValues 按落盘顺序取出某个指标的全部取值。
func compressionMetricValues(t *testing.T, lines []map[string]any, name string) []float64 {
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
