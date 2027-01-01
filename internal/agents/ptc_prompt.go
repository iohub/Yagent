package agents

import (
	_ "embed"

	"yagent/internal/tools"
)

// PTC（Programmatic Tool Calling）指导段的**文本与注入判据**。
//
// 为什么它不是第七个 .prompt.md：prompt_export.go 的 builtinPromptTable 把每个
// *.prompt.md 都当成一个「内建 Agent 的基准文本」对外导出（`plasma propose --agent <name>`
// 的取值就是它），prompt_export_test.go 钉住恰好 6 个。PTC 段落不是第 7 个 Agent，
// 它是**运行期能力段落**——出现与否取决于这一刻的工具面（[tools.ptc] 开没开、python3
// 在不在 PATH 上），而不是取决于画像文件。所以正文放在 ptc_guidance.md（不叫
// *.prompt.md，不会被人或工具误认成某个 Agent 的基准），由本文件 embed + 条件拼接，
// 「何时注入」与「注入什么」因此待在同一个文件里，也不会凭空多出一个不可用的
// --agent 取值。
//
// 与 .prompt.md 的分工：.prompt.md 是每轮都在的画像文本；本文件只在 PTC 真的可用时
// 追加到 system prompt 最后一节。coding/repo 的并行 MUST 与 PTC 正面冲突，那两处
// .prompt.md 已改写为显式例外并指向本节。

//go:embed ptc_guidance.md
var ptcGuidancePrompt string

// ptcGuidanceAgents 是拿得到 PTC 指导段的画像（executorAgentName 归一化后的 agent 名）。
//
// 只有 coding 与 repo 的活是「跨文件聚合只读证据」：它们的 .prompt.md 里还各有一条
// 并行的 MUST（repo.prompt.md / coding.prompt.md 的 Parallel Execution 段），不注入
// 例外模型会继续选已知的并行直调。director / devops / browser / chat 一律不注入：
// director 多半在委派、devops 在跑 shell、browser 在操作页面、chat 是纯问答 —— 对它们
// 说「去写脚本」只会把简单任务推向更贵的一侧。
var ptcGuidanceAgents = map[string]bool{"coding": true, "repo": true}

// ptcGuidanceSection 返回该画像在**此刻的工具面**上应该追加的 PTC 指导段；
// 不该追加时返回 ""，调用方必须一字不加（禁用 PTC 的世界里 system prompt 与改动前
// 逐字节相同）。
func ptcGuidanceSection(agentName string, surface *tools.Surface) string {
	if !ptcGuidanceApplies(agentName, surface) {
		return ""
	}
	return ptcGuidancePrompt
}

// ptcGuidanceApplies 是"这个画像在此刻的工具面上该不该被教用 PTC"的唯一判据。
//
// 判据看工具面而不是配置开关：python3 缺失、脚本根加固失败时六个 ptc_* 会一起进
// Surface.Skipped（ptcAvailable），而 config 上 enabled 仍可能是 true。对着一个模型
// 根本调不到的工具写指导，等于教它去踩空 —— 失败原因在工具面之外，模型只会反复重试。
//
// 两个消费点共用它（因此两处口径不会各自演化）：
//   - ptcGuidanceSection：system prompt 的条件注入段（ptc_guidance.md）；
//   - newToolResultGate：截断标记里的那行"改用 ptc_run"（toolresult.Gate.PtcHint）。
//     那里只在工具结果被截断时说话，所以判据必须一样严：对从不用 PTC 的画像说这句话，
//     等于在每次截断后都推销一个它调不到的工具。
func ptcGuidanceApplies(agentName string, surface *tools.Surface) bool {
	if surface == nil || !ptcGuidanceAgents[executorAgentName(agentName)] {
		return false
	}
	for _, name := range surface.Names() {
		if name == "ptc_run" {
			return true
		}
	}
	return false
}
