package agents

import (
	"yagent/internal/agents/director"
	"yagent/internal/agents/toolresult"
	"yagent/internal/artifact"
)

// newToolResultGate 构造子 Agent 侧的写入预算闸门（两处落账点共用的判据都在 toolresult 包里）。
//
// projectID 必须与 read_artifact / FinalizeResult 同源（都是 ComputeProjectID(currentProjectPath())）：
// 不同源的话截断文本里的 artifact 引用在 Director 那边取不回来，模型只会收到
// "artifact not found" —— 一份写了取回路径却取不回的输出比不写更糟。
//
// PtcHint 走 ptcGuidanceApplies：与 system prompt 里 PTC 指导段的注入**同一个闸门**
// （画像 ∈ {coding,repo} 且此刻工具面上真有 ptc_run）。两个判据一旦分家，就会出现
// "prompt 教了但截断不提示"或"提示了但模型根本没有 ptc_run"这种自相矛盾的状态。
func newToolResultGate(cfg *ExecutorConfig) toolresult.Gate {
	return toolresult.Gate{
		MaxTokens: cfg.ToolResultMaxTokens,
		Agent:     cfg.AgentName,
		ProjectID: director.ComputeProjectID(currentProjectPath()),
		Store:     artifact.DefaultStore(),
		PtcHint:   ptcGuidanceApplies(cfg.AgentName, cfg.Surface),
	}
}
