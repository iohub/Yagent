package genai

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"yagent/internal/artifact"
	"yagent/internal/telemetry"
)

// ChatContent is the already-serialized Opt-In content (an empty string = that part does not exist).
//
// Why a "pre-serialized string" instead of a structured type: this package must **not** import
// yagent/internal/llm (that would be a cycle, see the package note in pin.go), so the JSON serialization of
// llm.Message / ToolDef / Response.Choices stays on the internal/llm side; this package only puts it on the
// span according to telemetry.ContentModeValue() (default off) (the one place in the repo allowed to write
// gen_ai.* attribute names).
type ChatContent struct {
	InputMessages      string // JSON of request messages
	OutputMessages     string // JSON of response choices
	SystemInstructions string
	ToolDefinitions    string

	// PromptRoles / PromptContents are the prompt's **flat array keys** (gen_ai.prompt.N.role /
	// .content); CompletionRoles / CompletionContents are the same pair for completion (gen_ai.completion.N.*).
	//
	// Why two sets: the whole-JSON attributes (the four above) are for the OTel backend, while GenAI renderers
	// such as agx (agx-tui) only understand the flat prompt.N / completion.N keys. Both come from the same data, differing only in shape.
	// Indices correspond one to one: roles[i] and contents[i] describe the same message; when the lengths differ, align to the shorter side.
	PromptRoles        []string
	PromptContents     []string
	CompletionRoles    []string
	CompletionContents []string
}

// contentStore is the artifact store used to write bodies in ref mode.
//
// A package-level variable only so tests can replace it (the default is still artifact.DefaultStore(), whose root
// reads YAGENT_ARTIFACT_ROOT on every call); the external API is unchanged.
var contentStore = func() *artifact.Store { return artifact.DefaultStore() }

const (
	// contentRefPrefix is the URI prefix written into the span in ref mode: artifact://<Ref.ID>.
	contentRefPrefix = "artifact://"
	// contentAgentName is the agent field used when a body lands in the artifact store (not a business agent name,
	// but the marker that "these artifacts were written by telemetry").
	contentAgentName = "telemetry"
)

// contentPart binds one body to its *_ref attribute name, artifact task name and summary,
// so the four parts do not each repeat a near-identical branch.
type contentPart struct {
	body    string
	refAttr string
	kind    string
	summary string
}

// parts lists the four Opt-In bodies in a fixed order (stable order → predictable on-disk ID order and attribute write order).
func (cc ChatContent) parts() [4]contentPart {
	return [4]contentPart{
		{cc.InputMessages, AttrInputMessagesRef, "chat-input-messages", "LLM chat request messages"},
		{cc.OutputMessages, AttrOutputMessagesRef, "chat-output-messages", "LLM chat response choices"},
		{cc.SystemInstructions, AttrSystemInstructionsRef, "chat-system-instructions", "LLM chat system instructions"},
		{cc.ToolDefinitions, AttrToolDefinitionsRef, "chat-tool-definitions", "LLM chat tool definitions"},
	}
}

// AttachChatContent writes the Opt-In content into the span according to telemetry.ContentModeValue() (default off: no message bodies):
//
//  off  → do nothing (the default; never persist any body, design doc §9 / §11 content-leak risk row)
//  full → inline: span.SetAttr(AttrInputMessages, cc.InputMessages) and the other 3 attributes
//  ref  → write the body into the artifact store (artifact.DefaultStore().Save(...)),
//         leaving only the URI on the span: span.SetAttr(AttrInputMessagesRef, "artifact://"+ref.ID) etc.
//
// Discipline:
//   - handle non-empty fields only (an empty string = the part does not exist: no attribute, no file);
//   - on save failure / a nil store / artifact.Disabled() **skip silently** (telemetry is a side-channel observation,
//     a failed body write must never affect the business) — with artifact.Disabled() not even *_ref is written,
//     so no dangling URI pointing at a missing file is left on the span;
//   - if the span is not recording (nil / already End-ed / telemetry off or Shutdown), return immediately —
//     do not write artifacts on a span nobody consumes (else ref mode would write a pile of files for nothing).
//
// The whole function is panic-safe.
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
	default: // ContentOff: no content attributes are collected
	}
}

// attachInline is full mode: the body is inlined into span attributes.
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

// attachIndexedMessages writes the flat prompt.N / completion.N array keys (the ones agx reads).
//
// Discipline: role and content are written in pairs with aligned indices — writing only half makes viewers
// mismatch two messages into one (agx's indexed_messages only accepts an item with both role and content at the same N).
//   - prompt: role is always written (system / user / assistant / tool, agx skips non user/assistant itself),
//     and content is written even when empty (a placeholder so the indices do not shift);
//   - completion: items with empty content are **skipped entirely** (a tool-call-only reply has no body, and
//     an empty shell would just add an empty step to the viewer); skipping does not shift later indices (agx reads by index, not by ordinal).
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

// indexedAttr builds the flat array key "prefix + index + suffix" (gen_ai.prompt.0.role).
func indexedAttr(prefix string, i int, suffix string) string {
	return prefix + strconv.Itoa(i) + suffix
}

// attachRef is ref mode: the body lands in the artifact store, the span keeps only artifact://<ID>.
//
// projectID is passed as an empty string (the store falls to the default project directory: telemetry bodies belong to no business project).
func attachRef(span *telemetry.Span, cc ChatContent) {
	if artifact.Disabled() {
		return // kill-switch: with artifacts disabled, write no body and no dangling URI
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
			continue // save failure is skipped silently (must not affect the business)
		}
		span.SetAttr(p.refAttr, contentRefPrefix+ref.ID)
	}
}

// ToolCallContent is the Opt-In content of one tool call (only written to the span in full mode).
//
// ID is the provider-side call ID: viewers (agx) use it to pair tool_use with
// tool_result within the same span. Arguments / Result are raw text (a JSON string / the tool output).
type ToolCallContent struct {
	ID        string
	Arguments string
	Result    string
}

const (
	// toolCallContentMaxRunes is the character cap of a single tool-call content attribute (counted in runes, never breaking UTF-8):
	// tool results run to tens of thousands of characters, and inlining them verbatim would inflate the trace file by orders of magnitude.
	toolCallContentMaxRunes = 2000
	// toolCallTruncatedSuffix is the suffix appended after truncation: it tells the reader "there is more, just not written".
	toolCallTruncatedSuffix = "…[truncated]"
)

// AttachToolCall writes the tool-call content into the execute_tool span according to telemetry.ContentModeValue() (only full mode writes):
//
//  full → write gen_ai.tool.call.id / .arguments / .result (over-long values truncated to 2000 runes plus the suffix;
//         empty values are not written — an empty result makes the viewer render an extra empty tool_result step)
//  ref / off → write nothing: tool arguments and results are business bodies too, and ref mode's privacy rule applies
//
// Must be called before span.End() (writing after End is a no-op and the attributes are dropped).
// The whole function is panic-safe: a telemetry failure must not affect the business.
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

// truncateToolContent cuts tool content to toolCallContentMaxRunes runes (adding the suffix only when over the limit).
func truncateToolContent(s string) string {
	if s == "" || utf8.RuneCountInString(s) <= toolCallContentMaxRunes {
		return s
	}
	return string([]rune(s)[:toolCallContentMaxRunes]) + toolCallTruncatedSuffix
}
