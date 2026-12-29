package genai

import (
	"yagent/internal/artifact"
	"yagent/internal/telemetry"
)

// ChatContent 是已序列化好的 Opt-In 内容（空字符串 = 该部分不存在）。
//
// 为什么是「已序列化好的字符串」而不是结构化类型：本包**不得** import
// yagent/internal/llm（会成环，见 pin.go 的包注释），所以 llm.Message / ToolDef /
// Response.Choices 的 JSON 序列化留在 internal/llm 侧做，本包只负责按
// YAGENT_TELEMETRY_CONTENT 把它放到 span 上（全仓唯一允许写 gen_ai.* 属性名的地方）。
type ChatContent struct {
	InputMessages      string // JSON of request messages
	OutputMessages     string // JSON of response choices
	SystemInstructions string
	ToolDefinitions    string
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

// AttachChatContent 按 YAGENT_TELEMETRY_CONTENT 把 Opt-In 内容写进 span：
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
		ref, err := st.Save("", contentAgentName, p.kind, p.summary, p.body)
		if err != nil || ref.ID == "" {
			continue // 保存失败静默跳过（不得影响业务）
		}
		span.SetAttr(p.refAttr, contentRefPrefix+ref.ID)
	}
}
