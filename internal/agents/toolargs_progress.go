package agents

import (
	"context"
	"time"

	"yagent/internal/llm"
)

// toolArgsProgressInterval 是「模型正在生成长工具参数」的 status_update 上报间隔。
// 写成 var 只为让测试把它调小（否则一条用例要等满 2 秒）——与 toolHeartbeatInterval 同族。
var toolArgsProgressInterval = 2 * time.Second

// startToolArgsProgress 在 opts 上挂工具参数进度回调，并按 toolArgsProgressInterval 发布
// status_update（payload 形状只有一份，在 llm.StartToolArgsStatusUpdate）。
//
// 为什么需要它：模型生成一条超长工具参数（agent_exit 的整份正文等）时 StreamHandler 一片
// 正文都收不到，界面上长时间毫无动静，看起来与卡死无法区分。
//
// 没有 Publisher 时什么都不起：没有收件人就没有上报的意义，也不必为它占一条 goroutine。
// 返回的 stop 幂等：停掉 goroutine 并把 OnToolArgsDelta 摘回 nil —— opts 跨步复用，留着它
// 会让下一步的分片写进一个已经没人读的计数器。
func startToolArgsProgress(ctx context.Context, opts *llm.CallOptions, pub EventBus, agentName string) func() {
	if pub == nil {
		return func() {}
	}
	return llm.StartToolArgsStatusUpdate(ctx, opts, toolArgsProgressInterval, agentName, func(payload map[string]interface{}) {
		_ = pub.Publish(llm.ToolArgsProgressEventType, payload, agentName)
	})
}
