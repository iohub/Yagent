package llm

import "time"

// 这一文件是「委派生命周期」事件与 payload 形状的唯一定义处（P1-B）。
//
// 为什么与 delegate_queue_progress.go 分开：那一份管的是**排队等槽**（拿到槽位之前），
// 这一份管的是**拿到槽位之后**——什么时候真的开始跑（delegate_started）、跑着的时候
// 每隔 30s 有没有在动（status_update phase=delegate_running）、什么时候结束、
// 结束得怎么样（delegate_finished）。现场那次 725 秒 rollout 空档正是「拿到槽位之后
// 一条事件都没有」的产物：排队期有 delegate_queue 心跳，执行期什么都没有。
//
// 形状只在这里写一份（与 DelegateQueueStatusPayload 同一条理由）：发布侧在
// internal/agents，消费侧在 internal/tui，两侧各写一遍键名就是改了一边另一边静默失效。
const (
	// DelegateStartedEventType 是「这一发委派拿到并发槽、开始执行」的事件名。
	DelegateStartedEventType = "delegate_started"
	// DelegateFinishedEventType 是「这一发委派返回（成功 / 报错 / 取消 / panic）」的事件名。
	DelegateFinishedEventType = "delegate_finished"
)

// DelegateRunningProgressPhase 是 status_update payload 里「委派已拿到槽位、子 Agent
// 正在跑」的判据值。与 DelegateQueueProgressPhase 同一个词表，消费侧按 phase 分派：
// delegate_queue = 在等槽，delegate_running = 在跑。
const DelegateRunningProgressPhase = "delegate_running"

// delegate_finished 的 outcome 词表。failed 由它派生（只有 success 不算失败）——
// 两个字段分开写就是两份真相，消费侧迟早会读到一个与另一个矛盾的组合。
const (
	// DelegateOutcomeSuccess：正常返回（不代表子 Agent 完成了任务，只代表这条路没报错）。
	DelegateOutcomeSuccess = "success"
	// DelegateOutcomeError：报错（含 idle / total 超时）。
	DelegateOutcomeError = "error"
	// DelegateOutcomeCancelled：因为父 ctx 被取消（用户中断）而结束。
	DelegateOutcomeCancelled = "cancelled"
	// DelegateOutcomePanic：工具本体 panic（由上层 recover 兜住，这里如实记账）。
	DelegateOutcomePanic = "panic"
)

// DelegateStopKindUnknown 是 stop_kind 的「拿不到」占位值。
//
// 它必须是一个**明说的**未知而不是空串或猜一个值：builtin 子 Agent 的结果里带
// StopKind（memory.StopKind*），但走桩适配器的委派 / 没有 outcome 的路径拿不到它。
// 把它编辑成一个猜测值会让「是不是 agent_exit 收尾」变成编出来的结论 —— 消费侧要能
// 一眼看出这一条是「未知」，而不是「确认不是 agent_exit」。
const DelegateStopKindUnknown = "unknown"

// DelegateRunningStatusPayload 组装 status_update(phase=delegate_running) 的载荷形状：
//
//	{"phase":"delegate_running","running_ms":<已运行毫秒>,"agent":<目标 Agent 名>,"tool":<工具名>}
//
// 与 DelegateQueueStatusPayload 逐键同构（只有 phase 与计时字段换了名字）：消费侧
// 那一行在「等槽」与「在跑」之间切换时不需要认两套形状。running_ms 是**执行期**计时，
// 从拿到并发槽那一刻起算（排队时长在 delegate_queue 那一段的 waited_ms 里）。
func DelegateRunningStatusPayload(agent, tool string, running time.Duration) map[string]interface{} {
	return map[string]interface{}{
		"phase":      DelegateRunningProgressPhase,
		"running_ms": running.Milliseconds(),
		"agent":      agent,
		"tool":       tool,
	}
}

// DelegateStartedPayload 组装 delegate_started 的载荷形状：
//
//	{"delegation_id":<call id>,"agent":<目标 Agent 名>,"tool":<工具名>,"args_bytes":<参数字节数>}
//
// delegation_id 用 memory.WithDelegationID 绑定的那个 call id（同一坐标也在 rollout 的
// 每个条目上），所以「这一发委派」在事件流与 rollout 之间可以互相对上。
// args_bytes 只记长度不记内容：参数正文可能很大，事件流不是落盘通道。
func DelegateStartedPayload(agent, tool, delegationID string, argsBytes int) map[string]interface{} {
	return map[string]interface{}{
		"delegation_id": delegationID,
		"agent":         agent,
		"tool":          tool,
		"args_bytes":    argsBytes,
	}
}

// DelegateFinishedPayload 组装 delegate_finished 的载荷形状：
//
//	{"delegation_id":...,"agent":...,"tool":...,"duration_ms":<耗时毫秒>,"result_bytes":<结果字节数>,
//	 "outcome":<success|error|cancelled|panic>,"failed":<bool>,"stop_kind":<子 Agent 的收尾种类或 unknown>,
//	 "agent_exit":<bool>}
//
// 三条记账约定（都是"别编"的具体化）：
//   - failed 由 outcome 派生，不接受调用方另传一个值；
//   - stop_kind = DelegateStopKindUnknown 表示**拿不到**，此时 agent_exit 恒为 false 且
//     不构成"确认没走 agent_exit"的断言（消费侧要看 stop_kind 才知道是不是未知）；
//   - agent_exit 只在 stop_kind 真是 "agent_exit" 时为 true。
func DelegateFinishedPayload(agent, tool, delegationID string, duration time.Duration, resultBytes int, outcome, stopKind string) map[string]interface{} {
	if stopKind == "" {
		stopKind = DelegateStopKindUnknown
	}
	return map[string]interface{}{
		"delegation_id": delegationID,
		"agent":         agent,
		"tool":          tool,
		"duration_ms":   duration.Milliseconds(),
		"result_bytes":  resultBytes,
		"outcome":       outcome,
		"failed":        outcome != DelegateOutcomeSuccess,
		"stop_kind":     stopKind,
		// 与 memory.StopKindAgentExit 同字面量；llm 不能 import memory（memory 依赖 llm），
		// 所以这里写一份字面量并有测试钉住两者相等（agents 包那条守卫测试）。
		"agent_exit": stopKind == delegateStopKindAgentExit,
	}
}

// delegateStopKindAgentExit 是 memory.StopKindAgentExit 的字面量副本（循环依赖所限）。
const delegateStopKindAgentExit = "agent_exit"
