package genai

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"yagent/internal/artifact"
	"yagent/internal/telemetry"
)

// ChatContent 是已序列化好的 Opt-In 内容（空字符串 = 该部分不存在）。
//
// 为什么是「已序列化好的字符串」而不是结构化类型：本包**不得** import
// yagent/internal/llm（会成环，见 pin.go 的包注释），所以 llm.Message / ToolDef /
// Response.Choices 的 JSON 序列化留在 internal/llm 侧做，本包只负责按
// telemetry.ContentModeValue()（默认 off）把它放到 span 上（全仓唯一允许写
// gen_ai.* 属性名的地方）。
type ChatContent struct {
	InputMessages      string // JSON of request messages
	OutputMessages     string // JSON of response choices
	SystemInstructions string
	ToolDefinitions    string

	// PromptRoles / PromptContents 是 prompt 的**扁平数组键**取值（gen_ai.prompt.N.role /
	// .content），CompletionRoles / CompletionContents 是 completion 的同一组（gen_ai.completion.N.*）。
	//
	// 为什么要两份：整段 JSON 属性（上面四个）是给 OTel 后端的，而 agx（agx-tui）这类
	// GenAI 渲染器只认 prompt.N / completion.N 这组扁平键。两组数据同源，差别只是形状。
	// 下标一一对应：roles[i] 与 contents[i] 描述同一条消息，长度不等时按较短一侧对齐。
	PromptRoles        []string
	PromptContents     []string
	CompletionRoles    []string
	CompletionContents []string
}

// contentStore 是 ref 模式写正文用的 artifact store。
//
// 提成包级变量只为测试可替换（默认仍走 artifact.DefaultStore()，其根目录每次调用读
// YAGENT_ARTIFACT_ROOT）；对外 API 不变。
var contentStore = func() *artifact.Store { return artifact.DefaultStore() }

const (
	// contentRefPrefix 是 ref 模式写进 span 的 URI 前缀：artifact://<Ref.ID>。
	contentRefPrefix = "artifact://"
	// contentAgentName 是正文落到 artifact store 时用的 agent 字段（不是业务 agent 名，
	// 而是「这批 artifact 是遥测写的」的标记）。
	contentAgentName = "telemetry"
)

// contentPart 把一份正文与它的 *_ref 属性名、artifact task 名、summary 绑在一起，
// 避免四个部分各写一遍几乎相同的分支。
type contentPart struct {
	body    string
	refAttr string
	kind    string
	summary string
}

// parts 按固定顺序列出四份 Opt-In 正文（顺序稳定 → 落盘 ID 顺序与属性写入顺序可预测）。
func (cc ChatContent) parts() [4]contentPart {
	return [4]contentPart{
		{cc.InputMessages, AttrInputMessagesRef, "chat-input-messages", "LLM chat request messages"},
		{cc.OutputMessages, AttrOutputMessagesRef, "chat-output-messages", "LLM chat response choices"},
		{cc.SystemInstructions, AttrSystemInstructionsRef, "chat-system-instructions", "LLM chat system instructions"},
		{cc.ToolDefinitions, AttrToolDefinitionsRef, "chat-tool-definitions", "LLM chat tool definitions"},
	}
}

// AttachChatContent 按 telemetry.ContentModeValue()（默认 off：不上报消息体）把 Opt-In 内容写进 span：
//
//	off  → 什么都不做（默认；绝不落任何正文，设计文档 §9 / §11 内容泄露风险行）
//	full → 内联：span.SetAttr(AttrInputMessages, cc.InputMessages) 等 4 个属性
//	ref  → 把正文写进 artifact store（artifact.DefaultStore().Save(...)），
//	       span 上只留 URI：span.SetAttr(AttrInputMessagesRef, "artifact://"+ref.ID) 等
//
// 纪律：
//   - 只对非空字段处理（空字符串 = 该部分不存在，不写属性也不落盘）；
//   - 保存失败 / store 为 nil / artifact.Disabled() 时**静默跳过**（遥测是旁路观测，
//     绝不能因为落正文失败影响业务）—— artifact.Disabled() 时连 *_ref 也不写，
//     避免 span 上留下指向不存在文件的悬空 URI；
//   - span 不在记录态（nil / 已 End / 遥测 off 或已 Shutdown）时直接返回，
//     不在无人消费的 span 上写 artifact（否则 ref 模式会白落一堆盘）。
//
// 全函数 panic-safe。
func AttachChatContent(span *telemetry.Span, cc ChatContent) {
	defer func() { _ = recover() }()
	if span == nil || !span.IsRecording() {
		return
	}
	switch telemetry.ContentModeValue() {
	case telemetry.ContentFull:
		attachInline(span, cc)
	case telemetry.ContentRef:
		attachRef(span, cc)
	default: // ContentOff：不采任何内容属性
	}
}

// attachInline 是 full 模式：正文直接内联进 span 属性。
func attachInline(span *telemetry.Span, cc ChatContent) {
	if cc.InputMessages != "" {
		span.SetAttr(AttrInputMessages, cc.InputMessages)
	}
	if cc.OutputMessages != "" {
		span.SetAttr(AttrOutputMessages, cc.OutputMessages)
	}
	if cc.SystemInstructions != "" {
		span.SetAttr(AttrSystemInstructions, cc.SystemInstructions)
	}
	if cc.ToolDefinitions != "" {
		span.SetAttr(AttrToolDefinitions, cc.ToolDefinitions)
	}
	attachIndexedMessages(span, cc)
}

// attachIndexedMessages 写 prompt.N / completion.N 这组扁平数组键（agx 读的就是它）。
//
// 纪律：role 与 content 成对写，下标对齐 —— 只写一半会让查看器把两条消息错配成一条
// （agx 的 indexed_messages 只认「同一 N 上 role 与 content 都在」的项）。
//   - prompt：role 照写（system / user / assistant / tool 全写，agx 自己跳过非 user/assistant），
//     content 空也写空串（占位，保证下标不错位）；
//   - completion：content 为空的项**整条跳过**（只回了工具调用时没有正文，写个空壳只会让
//     查看器多出一个空步）；跳过不影响后续下标（agx 按下标号而不是按序数取值）。
func attachIndexedMessages(span *telemetry.Span, cc ChatContent) {
	for i, n := 0, min(len(cc.PromptRoles), len(cc.PromptContents)); i < n; i++ {
		span.SetAttr(indexedAttr(AttrPromptPrefix, i, AttrRoleSuffix), cc.PromptRoles[i])
		span.SetAttr(indexedAttr(AttrPromptPrefix, i, AttrContentSuffix), cc.PromptContents[i])
	}
	for i, n := 0, min(len(cc.CompletionRoles), len(cc.CompletionContents)); i < n; i++ {
		if strings.TrimSpace(cc.CompletionContents[i]) == "" {
			continue
		}
		span.SetAttr(indexedAttr(AttrCompletionPrefix, i, AttrRoleSuffix), cc.CompletionRoles[i])
		span.SetAttr(indexedAttr(AttrCompletionPrefix, i, AttrContentSuffix), cc.CompletionContents[i])
	}
}

// indexedAttr 拼出「前缀 + 下标 + 后缀」的扁平数组键（gen_ai.prompt.0.role）。
func indexedAttr(prefix string, i int, suffix string) string {
	return prefix + strconv.Itoa(i) + suffix
}

// attachRef 是 ref 模式：正文落 artifact store，span 上只留 artifact://<ID>。
//
// projectID 传空串（store 会落到 default 项目目录：遥测正文不属于任何业务项目）。
func attachRef(span *telemetry.Span, cc ChatContent) {
	if artifact.Disabled() {
		return // kill-switch：artifact 全关时不落正文也不写悬空 URI
	}
	st := contentStore()
	if st == nil {
		return
	}
	for _, p := range cc.parts() {
		if p.body == "" {
			continue
		}
		ref, err := st.SaveWithKind("", contentAgentName, p.kind, p.summary, p.body, artifact.KindTelemetry)
		if err != nil || ref.ID == "" {
			continue // 保存失败静默跳过（不得影响业务）
		}
		span.SetAttr(p.refAttr, contentRefPrefix+ref.ID)
	}
}

// ToolCallContent 是一次工具调用的 Opt-In 内容（只有 full 模式才落 span）。
//
// ID 是 provider 侧的调用 ID：查看器（agx）靠它在同一个 span 里把 tool_use 与
// tool_result 配成一对。Arguments / Result 是原始文本（JSON 串 / 工具输出）。
type ToolCallContent struct {
	ID        string
	Arguments string
	Result    string
}

const (
	// toolCallContentMaxRunes 是单个工具调用内容属性的字符上限（按 rune 计，不切坏 UTF-8）：
	// 工具结果动辄几万字符，原样内联会把 trace 文件撑大几个数量级。
	toolCallContentMaxRunes = 2000
	// toolCallTruncatedSuffix 是截断后追加的后缀：明确告诉读者"后面还有，只是没落盘"。
	toolCallTruncatedSuffix = "…[truncated]"
)

// AttachToolCall 按 telemetry.ContentModeValue()（只有 full 才写）把工具调用内容写进 execute_tool span：
//
//	full → 写 gen_ai.tool.call.id / .arguments / .result（超长按 rune 截断到 2000 并加后缀；
//	       空值不写 —— 空 result 会让查看器凭空多渲染一个空的 tool_result 步）
//	ref / off → 什么都不写：工具参数与结果同样是业务正文，ref 模式的隐私口径一并适用
//
// 必须在 span.End() 之前调用（End 之后写入是 no-op，属性会被丢掉）。
// 全函数 panic-safe：遥测失败不得影响业务。
func AttachToolCall(span *telemetry.Span, tc ToolCallContent) {
	defer func() { _ = recover() }()
	if span == nil || !span.IsRecording() {
		return
	}
	if telemetry.ContentModeValue() != telemetry.ContentFull {
		return
	}
	if id := strings.TrimSpace(tc.ID); id != "" {
		span.SetAttr(AttrToolCallID, id)
	}
	if args := truncateToolContent(tc.Arguments); args != "" {
		span.SetAttr(AttrToolCallArguments, args)
	}
	if res := truncateToolContent(tc.Result); res != "" {
		span.SetAttr(AttrToolCallResult, res)
	}
}

// truncateToolContent 把工具内容按 rune 截断到 toolCallContentMaxRunes（超限才加后缀）。
func truncateToolContent(s string) string {
	if s == "" || utf8.RuneCountInString(s) <= toolCallContentMaxRunes {
		return s
	}
	return string([]rune(s)[:toolCallContentMaxRunes]) + toolCallTruncatedSuffix
}
