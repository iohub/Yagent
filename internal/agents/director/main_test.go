package director

import (
	"os"
	"testing"
)

// TestMain 把本包测试二进制的遥测默认关掉（与 internal/llm/main_test.go 同一个理由）。
//
// Planner.Run 现在会起根 invoke_agent span、MetricsCollector.RecordLLMDuration 会转接
// telemetry meter，而遥测默认是 local 模式 —— 不关的话，每次
// `go test ./internal/agents/director/` 都会把单测造出来的 span/指标写进开发者真实的
// ~/.yagent/data/traces/<session_id>.jsonl（无 session 回退 <date>.jsonl）（还会在惰性初始化时顺手清扫旧 trace）。本包没有
// $HOME 隔离（internal/agents 那边是靠把 HOME 指到临时目录做到的），只能从开关上关。
//
// 要断言 span/指标的用例请显式
// telemetry.Init(telemetry.Config{Mode: "local", Dir: t.TempDir()})：Init 的显式字段
// 优先于环境变量，所以不受这里的默认值影响。
func TestMain(m *testing.M) {
	os.Setenv("YAGENT_TELEMETRY", "off")
	os.Exit(m.Run())
}
