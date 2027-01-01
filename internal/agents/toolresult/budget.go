// Package toolresult 是工具结果"写入侧预算闸门"的唯一实现。
//
// 两个 LLM 循环各有一处工具结果落账点（子 Agent 的 executor.go commitToolCall 与 Director 的
// planner_delegate.go commitPlannerToolCall）。落账之后同一条文本会被四处消费：messages、
// ConversationMemory、Publish 事件与 rollout。此前这两处都是零长度判断 —— 一条 list_dir 返回
// 6439 个文件（422,512 字节）原样进了 messages，Director 下一步的 input_tokens 从 12,577 冲到
// 194,121，随后十二轮贴着 194K–237K 跑。
//
// 闸门在提交**之前**跑一次，产物直接成为落账文本：只截 messages 却把原文写进 rollout 会让
// 回放与现场分成两份（同一份会话在磁盘上长得完全不一样），所以这里刻意不给"截一半"的入口。
//
// 超预算时先落盘全文再截断：截断文本里的 artifact 引用必须指得到真东西，顺序反了就只能给一句
// 取不回来的承诺。落盘失败时**不截**（保留全文）—— 既截断、又没有取回路径的输出等于静默丢信息。
//
// 依赖约束：只依赖 artifact / compression / tokenutil / toolspec，**不 import internal/agents**
// （Director 子包要能 import 本包，见 scripts/check_no_agents_import.sh）。
package toolresult

import (
	"fmt"
	"log/slog"

	"yagent/internal/artifact"
	"yagent/internal/compression"
	"yagent/internal/tokenutil"
	"yagent/internal/toolspec"
)

// DefaultMaxTokens 是 [agent] tool_result_max_tokens 的默认值。
// 必须与 config.DefaultToolResultMaxTokens 同值（聚合测试钉住，与 exit_payload.go 同一套做法）：
// 这里只是给"没有配置"的构造点（DefaultExecutorConfig）一个可用默认，不是第二个真相。
const DefaultMaxTokens = 4000

// Store 是闸门需要的持久化最小面：*artifact.Store 满足它，测试可注入假实现。
type Store interface {
	Save(projectID, agent, task, summary, fullText string) (artifact.Ref, error)
}

// kindStore 是 Store 的可选扩展：*artifact.Store 有 SaveWithKind，能在落盘时打上
// kind=artifact.KindToolOutput（供将来按来源差异化清理）。做成可选接口而不是直接写进
// Store，是为了不让"只实现了 Save 的假实现"被迫跟着改 —— 缺这个能力时退回 Save。
type kindStore interface {
	SaveWithKind(projectID, agent, task, summary, fullText, kind string) (artifact.Ref, error)
}

// saveToolOutput 用带 kind 的入口落盘，注入的 Store 没有该能力时退回 Save。
func saveToolOutput(st Store, projectID, agent, task, summary, fullText string) (artifact.Ref, error) {
	if ks, ok := st.(kindStore); ok {
		return ks.SaveWithKind(projectID, agent, task, summary, fullText, artifact.KindToolOutput)
	}
	return st.Save(projectID, agent, task, summary, fullText)
}

// Gate 是一条工具结果的预算闸门。
//
// MaxTokens <= 0 = 闸门关闭（跳过整个判定，保持旧行为）：这是 [agent] tool_result_max_tokens = 0
// 的语义，也是"没有接这根线的构造点"的零值 —— 与 MaxExitPayloadBytes 的归一化方向相反，
// 那边 0 会被折成默认值，这里 0 是明确的"不限制"。
type Gate struct {
	MaxTokens int
	// Agent 进 artifact 元信息：事后翻 artifact 目录时要知道这是谁的哪一条输出。
	Agent string
	// ProjectID 必须与 read_artifact 读取时同源（director.ComputeProjectID(项目路径)），
	// 不同源的话引用在 Director 那边取不回来。
	ProjectID string
	// Store 为 nil 或 artifact.Disabled() 为真 = 存储不可用：仍然截断，但只附重试提示。
	Store Store
	// PtcHint 报告这次截断该不该顺手带上那行 ptc_run 建议。**零值 false = 一个字不加**
	// （既有行为逐字节不变），由构造点按"画像 ∈ {coding,repo} 且此刻的工具面上真有
	// ptc_run"算好置位（判据只有一份：agents.ptcGuidanceApplies，与 system prompt 的
	// PTC 指导段同一个闸门）。本包不去猜这件事：它拿不到画像，也不该知道 PTC 的开关。
	PtcHint bool
}

// Result 是闸门的产出。Text 是应当提交（落 messages / memory / Publish / rollout）的文本。
type Result struct {
	Text           string
	Truncated      bool
	ArtifactID     string
	OriginalTokens int
	KeptTokens     int
}

// Apply 判定一条工具结果是否超预算，超了就落盘全文 + 截断 + 附引用行。
// 预算内（或闸门关闭、或该工具受保护）原样返回入参，Text 与入参逐字节相同。
func (g Gate) Apply(toolName, callID, result string) Result {
	if g.MaxTokens <= 0 || result == "" || skipTool(toolName) {
		return Result{Text: result}
	}
	// token 数不可能超过字节数（cl100k 的每个 token 至少覆盖一个字节，降级估算更是 len/4），
	// 所以长度没到预算就不必跑 tiktoken —— 绝大多数工具调用走的是这条快路径。
	if len(result) <= g.MaxTokens {
		return Result{Text: result}
	}
	original := tokenutil.EstimateTokens(result)
	if original <= g.MaxTokens {
		return Result{Text: result}
	}

	// 先落盘拿 ID，再截断：引用行里的 ID 必须指向一份真实存在的全文。
	id := ""
	if g.Store != nil && !artifact.Disabled() {
		ref, err := saveToolOutput(
			g.Store,
			g.ProjectID, g.Agent,
			fmt.Sprintf("tool output: %s (call_id=%s)", toolName, callID),
			fmt.Sprintf("工具输出全文（%s，原始 %d tokens）", toolName, original),
			result,
		)
		if err != nil {
			// 落盘失败宁可不截：一份被截断又没有取回路径的输出等于静默丢信息。
			slog.Warn("工具结果超出预算但 artifact 落盘失败，保留全文",
				"tool", toolName, "call_id", callID,
				"tokens", original, "budget_tokens", g.MaxTokens, "error", err)
			return Result{Text: result, OriginalTokens: original, KeptTokens: original}
		}
		id = ref.ID
	}

	// 引用行本身也占预算：先算出它再决定正文留多少，提交的总长才真的落在预算内。
	note := TruncationNote(id, original, g.MaxTokens)
	if g.PtcHint && toolspec.Programmatic(toolName) {
		// 截断点本身就是证据：模型正用一个"一次拿不完全"的只读工具硬扛。所以这里只
		// 补**一句**话，且必须两个条件同时成立 —— 这个工具脚本调得到（Spec.Callers，
		// run_bash / 写类工具 / delegate_* 一律不提示：许一个做不到的做法比不说更糟），
		// 以及 PtcHint（画像 ∈ {coding,repo} 且工具面上真有 ptc_run）。
		// 追加在 note 之后、keep 之前算进去，所以它不会把提交文本顶出预算。
		note += PtcHintLine
	}
	keep := g.MaxTokens - tokenutil.EstimateTokens(note)
	if keep < 1 {
		// 预算小到装不下标记：正文让位，引用行必须留下（模型要靠它取回全文或换更窄的参数）。
		keep = 1
	}
	truncated := compression.TruncateToTokenBudget(result, keep)
	slog.Warn("工具结果超出预算，已截断",
		"tool", toolName, "call_id", callID,
		"original_tokens", original, "budget_tokens", g.MaxTokens, "artifact_id", id)
	return Result{
		Text:           truncated + note,
		Truncated:      true,
		ArtifactID:     id,
		OriginalTokens: original,
		KeptTokens:     tokenutil.EstimateTokens(truncated),
	}
}

// skipTool 报告哪些工具的结果不走闸门，判据一律取自已有的声明，不在这里另立名单：
//   - agent_exit 的返回值是结构化交接载荷（finished / reason / handoff），下游要 JSON 解析
//     （isAgentExitResult → 收尾分类与 handoff 采集）—— 截断会把一次成功的收尾变成"不是
//     agent_exit 的结果"；它另有 [agent] max_exit_payload_bytes 这道入参预算。
//   - TruncProtected 是压缩层"永不截断"的承诺（deepthinking / design / load_tool 这类不可
//     重取的分析产物）。写入侧先截一刀，等于让那一层承诺在更早的地方失效。
//   - ResultBudgetExempt 是 read_artifact / read_note 这类分页读取器的声明（注册在
//     specs.go 的 registerContextSpecs）：它们自己就有单次返回上限（2000 行 /
//     24000 rune / 单行 4000 rune，见 read_artifact_tool.go），是"取回全文"的唯一入口。
//     再被闸门截一刀只会让模型拿到"指向截断副本的另一个 artifact id"—— 循环取回却
//     永远看不全，而截断文本里写着的"read_artifact 取回"也成了空话（E2E 往返用例
//     TestE2E_Handoff_OversizedResultRoundTripsThroughArtifact 正是钉这条链）。
func skipTool(name string) bool {
	return name == "agent_exit" ||
		toolspec.TruncationPriority(name) == -1 ||
		toolspec.ResultBudgetExempt(name)
}

// TruncationNote 是追加在截断正文末尾的引用行：模型靠它知道正文被裁过、以及去哪儿取回。
// artifactID 为空表示存储不可用 —— 那就给一条可操作的重试提示，而不是只说"被截断了"。
// 导出是为了让断言文案的地方（测试、TUI 诊断）与生产共用一份。
func TruncationNote(artifactID string, originalTokens, budgetTokens int) string {
	if artifactID != "" {
		return fmt.Sprintf("\n[工具输出已截断：原始 %d tokens 超出预算 %d tokens；全文见 artifact: %s（read_artifact(id=%q) 取回，或用更窄的参数重试）]",
			originalTokens, budgetTokens, artifactID, artifactID)
	}
	return fmt.Sprintf("\n[工具输出已截断：原始 %d tokens 超出预算 %d tokens；artifact 存储不可用，请改用更窄的参数重试（read_file 指定 start_line/max_lines、list_dir 换更窄的 dir_path、search_by_regex 收窄 query 或 search_directory）]",
		originalTokens, budgetTokens)
}

// PtcHintLine 是截断标记末尾那**一行** PTC 建议，只在 Gate.PtcHint 为真且该工具脚本
// 调得到时追加（判据与预算计入都在 Apply）。导出是为了让断言文案的地方与生产共用一份
// —— 同 TruncationNote 的理由。
//
// 阈值与措辞同 internal/agents/ptc_guidance.md 与 ptc_help 的 guide（"3+ 次同种只读
// 调用"、"4000 token 截断"）：这里已经是**第一次**截断之后，所以写"若还要 ≥2 次"。
// 只说方向、不教怎么写脚本 —— 那是指导段与 ptc_help 的活；这一行只负责在模型正被
// 截断卡住的这一秒把它指向另一条路。
const PtcHintLine = "\n[同类只读调用若还要 ≥2 次，改用 ptc_run 一次聚合：脚本内回调的结果不进上下文]"
