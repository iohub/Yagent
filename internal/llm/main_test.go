package llm

import (
	"os"
	"testing"
)

// TestMain 把本包测试二进制的遥测默认关掉。
//
// 为什么要它：Engine 装饰链（TracingEngine）与重试埋点都会打点，而遥测默认是 local 模式
// —— 不关的话，每次 `go test ./internal/llm/` 都会把单测造出来的 span/指标写进开发者真实的
// ~/.yagent/data/traces/<session_id>.jsonl（无 session 回退 <date>.jsonl）（还会在惰性初始化时顺手清扫旧 trace）。这与
// internal/agents/main_test.go 隔离 $HOME 是同一个理由。
//
// 遥测链路的断言在外部测试包 internal/llm/tracing_test.go 里做：那边用
// telemetry.Init(Config{Mode:"local", Dir:t.TempDir()}) 显式指定目录，Init 的显式字段优先于
// 环境变量，所以不受这里的默认值影响。
func TestMain(m *testing.M) {
	os.Setenv("YAGENT_TELEMETRY", "off")
	os.Exit(m.Run())
}
