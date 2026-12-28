package director

// planner_delegation_budget.go — 单 turn 委派次数上限（[agent] max_delegations_per_turn）。
//
// 存在的理由：DelegationAttempts 一直只自增、全仓没有消费者，于是"一个 director turn
// 能委派多少次"这件事根本没有上界 —— 现场事故里一个 turn 委派了 13 次 devops，
// 整个 turn 跑了 44 分钟。现有的收尾通道（plain_text 提醒配额 3 / agent_exit / max_steps）
// 都拦不住它：MaxSteps 数的是"步"，一次委派一步，100 步就是 100 次委派。
//
// 这个闸门只管**委派**：非 delegate_* 工具一律放行，它不是工具预算（那是 tool_result_max_tokens
// 的职责，判据在 toolresult 包里）。
//
// 放在独立文件而不是 planner_delegate.go 里：后者已 205 行，而 scripts/check_file_sizes.sh
// 对 director/ 非测试文件的硬上限是 300 行，判据 + 文案 + 注释放进去会把余量吃掉大半。

import (
	"fmt"
	"strings"
)

// delegateToolPrefix 是委派类工具的名字前缀（delegate_repo / delegate_coding /
// delegate_<plasma 名>）。全仓同一份判据都是前缀匹配（executor.go / director.go /
// messaging 的消费侧），这里沿用而不新造一张登记表 —— 两张表迟早会分叉。
const delegateToolPrefix = "delegate_"

// isDelegateToolName 报告 name 是不是委派类工具。
func isDelegateToolName(name string) bool {
	return strings.HasPrefix(name, delegateToolPrefix)
}

// delegationBudgetRejection 报告"这一发委派是否已经超出本轮预算"，超出时同时给出回给模型的文案。
//
// 判据只有一条：budget > 0（0/负数 = 不限制，旧行为）且已**真正发起**的委派次数 >= budget。
// 次数取自 RunState.DelegationAttempts（写侧是门面层 directorToolRunner.Call 里的
// RecordDelegation，即"真的起过子 Agent 才算一次"）。被拒的这一发**不计数**：
// 把拒绝也记进去会让上限在模型反复试探时自己收紧，而它记的应该是"起过几个子 Agent"。
//
// 已知的软边：两个只读委派（delegate_repo / delegate_chat）会被 toolbatch 排进同一并行段，
// 于是"检查 → 计数"之间有一个窄窗，最坏能多起 (并行度-1) 个子 Agent。这是刻意接受的 ——
// 把计数改成"预留"就要它计在启动之前，那会让排队失败/启动失败也吃掉配额，比多起一发更糟。
//
// 文案的三条要求（现场缺一条就会变成新的循环）：
//   - 说清上限是多少（否则模型不知道自己撞的是什么）；
//   - 明确"这次没有起子 Agent"，且再发一发会被同样拒绝 —— 模型没有去重，含糊措辞会换来原样重发；
//   - 给出立刻能做的下一步：用已有结果收尾（plain text 或 agent_exit）。
//
// 因此**不出现** retry / try again / later 这类词。
func (p *Planner) delegationBudgetRejection(name string) (string, bool) {
	budget := p.cfg.MaxDelegationsPerTurn
	if budget <= 0 || !isDelegateToolName(name) {
		return "", false
	}
	used := p.state.DelegationAttemptsUsed()
	if used < budget {
		return "", false
	}
	return fmt.Sprintf(
		"Error: delegation budget reached for this turn: %d of %d delegate_* calls have already been started "+
			"([agent] max_delegations_per_turn=%d), so %s was NOT executed and no sub-agent was started. "+
			"Do not send another delegate_* call in this turn: it would be rejected the same way. "+
			"Finish the task with the results you already have: reply with your final answer as plain text, "+
			"or call agent_exit if the work is complete.",
		used, budget, budget, name), true
}
