// exit_payload.go — agent_exit 载荷上限在 Director 侧的同一条判据。
//
// 为什么这里是副本而不是 import internal/agents 的那一份：scripts/check_no_agents_import.sh
// 禁止 director 子包反向依赖门面包（循环依赖），与 StopKindOf / classifyStop 同一个原因。
// 两份实现靠聚合测试对齐：TestExitPayloadCheckersAgree（internal/agents/exit_payload_test.go）
// 把同一批输入同时喂给两侧，任何一侧的文案或边界漂了都会红。
//
// 与子 Agent 侧唯一的差别是限值来源：这边由门面层归一化后经 PlannerConfig.MaxExitPayloadBytes
// 注入（NewDirectorAgent 读 [agent] max_exit_payload_bytes），那边是 ExecutorConfig。
package director

import (
	"fmt"

	"yagent/internal/toolspec"
)

// DefaultMaxExitPayloadBytes 必须与 agents.DefaultMaxExitPayloadBytes 同值（聚合测试钉住）。
const DefaultMaxExitPayloadBytes = 32768

// CheckExitPayload 与 agents.CheckExitPayload 同形：只在工具名对上、limit > 0 且原始参数
// 超限时返回可执行的错误文本（正文挪回最后一条 assistant 消息）。limit <= 0 表示不检查。
func CheckExitPayload(toolName, rawArgs string, limit int) error {
	if toolName != toolspec.ExitToolName || limit <= 0 || len(rawArgs) <= limit {
		return nil
	}
	return fmt.Errorf("agent_exit payload too large: %d bytes > %d bytes. "+
		"Put the deliverable (report / long text) in the final assistant message body — it is captured automatically. "+
		"Then call agent_exit again with a short reason (<=500 chars), at most 12 facts and 8 blueprint items.",
		len(rawArgs), limit)
}
