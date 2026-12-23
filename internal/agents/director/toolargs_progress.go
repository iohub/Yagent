package director

import (
	"context"
	"time"

	"yagent/internal/llm"
)

// toolArgsProgressInterval 是「模型正在生成长工具参数」的 status_update 上报间隔。
// 写成 var 只为让测试把它调小（否则一条用例要等满 2 秒）。
var toolArgsProgressInterval = 2 * time.Second

// startToolArgsProgress 在 opts 上挂工具参数进度回调并按间隔发布 status_update。
// 与 agents 侧同形，payload 形状单源在 llm.StartToolArgsStatusUpdate。
//
// Publisher 可以是 nil（Director 有自己的测试替身）：那时什么都不起，返回空 stop。
// 返回的 stop 幂等：停掉 goroutine 并把 OnToolArgsDelta 摘回 nil。
func startToolArgsProgress(ctx context.Context, opts *llm.CallOptions, pub EventPublisher, agentName string) func() {
	if pub == nil {
		return func() {}
	}
	return llm.StartToolArgsStatusUpdate(ctx, opts, toolArgsProgressInterval, agentName, func(payload map[string]interface{}) {
		_ = pub.Publish(llm.ToolArgsProgressEventType, payload, agentName)
	})
}
