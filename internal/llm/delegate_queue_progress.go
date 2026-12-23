package llm

import "time"

// StatusUpdateEventType 是 status_update 事件名。它承载「长耗时操作期间的进度」这类上报：
// 工具参数生成（phase=tool_args）与委派槽排队（phase=delegate_queue）。复用既有协议类型，
// 不新造事件名；ToolArgsProgressEventType 是它的别名（P0-3 的调用点与测试读那个名字）。
//
// 放在 llm 是因为发布侧（internal/agents 的委派池排队、llm 自己的参数进度）与消费侧
// （internal/tui 的时间线 running 行）都 import 本包 —— 两侧各写一遍字符串的后果是
// 改了一边另一边静默失效。
const StatusUpdateEventType = "status_update"

// DelegateQueueProgressPhase 是 status_update payload 里「这次 delegate_* 调用正在等并发槽」
// 的判据值。与 ToolArgsProgressPhase 同一个词表，消费侧按 phase 分派。
const DelegateQueueProgressPhase = "delegate_queue"

// DelegateQueueStatusPayload 组装 status_update(phase=delegate_queue) 的载荷形状：
//
//	{"phase":"delegate_queue","waited_ms":<已等待毫秒>,"agent":<目标 Agent 名>,"tool":<工具名>}
//
// 形状只在这里写一份（与 StartToolArgsStatusUpdate 同一条理由）。agent 是目标 Agent 名
// （delegate_coding → coding），tool 是完整的工具名 —— 消费侧两种坐标都可能用到：
// 时间线按 tool 配 running 的那一行，日志/统计按 agent 分组。
func DelegateQueueStatusPayload(agent, tool string, waited time.Duration) map[string]interface{} {
	return map[string]interface{}{
		"phase":     DelegateQueueProgressPhase,
		"waited_ms": waited.Milliseconds(),
		"agent":     agent,
		"tool":      tool,
	}
}
