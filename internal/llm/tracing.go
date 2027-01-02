package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
)

// TracingEngine is the LLM layer's OTel-style tracing decorator (design doc §7 instrumentation #2 / §8).
//
// Shape mirrors LoggingEngine: same signature decorates Engine. Engine is the repo's sole LLM convergence point
// (engine.go:244), decorator added at this layer once covers all providers, no need to scatter at call sites.
//
// Assembly layering is fixed as LoggingEngine { TracingEngine { provider engine } } (see wrapEngine):
// Logging on the outside preserves existing log caliber and error escalation behavior, Tracing sits against the real call layer.
//
// Discipline:
//   - Sidecar observation — returns inner's (resp, err) unchanged, never rewrites errors, telemetry failure doesn't affect business
//     (genai/telemetry all panic-safe, span can be nil);
//   - Don't write zero-value usage attributes (Usage == nil → Available=false, attribute omitted entirely);
//   - Don't write GenAI attribute name literals: attribute names/metric names/span names all go through internal/telemetry/genai constants and functions.
type TracingEngine struct {
	inner    Engine
	provider string // provider name (value of genai.AttrProviderName), e.g. "openai" / "anthropic"
}

// NewTracingEngine constructs an Engine with chat span + metrics using inner.
// provider is low-cardinality provider name, written into genai.AttrProviderName attribute.
func NewTracingEngine(inner Engine, provider string) *TracingEngine {
	return &TracingEngine{inner: inner, provider: provider}
}

// GenerateContent wraps a chat {model} CLIENT span and metrics, business semantics identical to inner.
func (t *TracingEngine) GenerateContent(ctx context.Context, messages []Message, tools []ToolDef, opts *CallOptions) (*Response, error) {
	if t.inner == nil {
		return nil, fmt.Errorf("tracing engine: inner engine is nil")
	}

	model := t.inner.Model()
	start := time.Now()
	ctx, span := genai.StartChat(ctx, model, t.provider)
	defer span.End()

	// TTFT: wraps a StreamHandler to record first chunk arrival time. Must copy opts — can't modify caller's
	// *CallOptions (it may be shared with other calls). When no streaming, ttft stays -1 (metric not recorded).
	callOpts := opts
	ttft := -1.0
	var once sync.Once
	if opts != nil && opts.StreamHandler != nil {
		orig := opts.StreamHandler
		copied := *opts
		copied.StreamHandler = func(hctx context.Context, chunk []byte) error {
			once.Do(func() { ttft = time.Since(start).Seconds() })
			return orig(hctx, chunk)
		}
		callOpts = &copied
	}

	resp, err := t.inner.GenerateContent(ctx, messages, tools, callOpts)
	duration := time.Since(start)

	// Establish happens-before with StreamHandler: if handler runs on another goroutine,
	// this step ensures we can safely read ttft below (no-op if already triggered).
	once.Do(func() {})

	usage := chatUsageOf(resp)
	finishReasons := finishReasonsOf(resp)

	// Opt-In content attributes (design doc §9 / Appendix B Opt-In rows): default tier is off (no message body reported),
	// explicitly written as ref / full ([telemetry] content, TUI setting, or YAGENT_TELEMETRY_CONTENT) collects body
	// → body (including prompt.N / completion.N flat keys) goes into span; off means attachChatContent returns immediately,
	// no JSON serialization at all.
	attachChatContent(span, messages, tools, resp)

	// First set business-caliber error.type, then FinishChat (its SetError preserves already-set category and sets Status=error).
	if err != nil {
		span.SetErrorType(providerErrorType(err))
	}
	genai.FinishChat(span, usage, finishReasons, err)
	genai.RecordChatMetrics(model, t.provider, duration.Seconds(), usage, ttft)
	genai.IncInferenceCalls(agentNameOf(opts))

	return resp, err
}

// Model forwards inner's model name (nil check returns "").
func (t *TracingEngine) Model() string {
	if t.inner == nil {
		return ""
	}
	return t.inner.Model()
}

// CloseIdleConnections forwards to inner (nil-checked).
func (t *TracingEngine) CloseIdleConnections() {
	if t.inner != nil {
		t.inner.CloseIdleConnections()
	}
}

// chatUsageOf converts Response's TokenUsage to genai.ChatUsage.
// Usage == nil → nil: must not write zero-value usage attributes (0 would be treated as real consumption in cost aggregation).
// Input caliber prefers TotalInputTokens (includes cache hits, see engine.go field comment).
func chatUsageOf(resp *Response) *genai.ChatUsage {
	if resp == nil || resp.Usage == nil {
		return nil
	}
	u := resp.Usage
	in := u.PromptTokens
	if u.TotalInputTokens > 0 {
		in = u.TotalInputTokens
	}
	return &genai.ChatUsage{
		InputTokens:           in,
		OutputTokens:          u.CompletionTokens,
		CacheReadInputTokens:  u.CacheReadInputTokens,
		CacheWriteInputTokens: u.CacheCreationInputTokens,
		ReasoningOutputTokens: u.ReasoningOutputTokens,
		Available:             true,
	}
}

// finishReasonsOf collects non-empty finish reasons from response (empty string means "don't know why stopped", not written).
func finishReasonsOf(resp *Response) []string {
	if resp == nil {
		return nil
	}
	var out []string
	for _, c := range resp.Choices {
		if fr := string(c.FinishReason); fr != "" {
			out = append(out, fr)
		}
	}
	return out
}

// attachChatContent passes this chat call's body to genai for span persistence per telemetry.ContentModeValue() (default off).
//
// Serialization stays on llm side: genai can't import internal/llm (would create cycle), it only receives already-serialized strings
// and two flat arrays (prompt.N / completion.N role+content).
// Content switch off or span not recording → **returns immediately** — ensures off drops no body (design doc
// §11 content leak risk row), and avoids JSON serialization + memory copy cost for uncollected content
// (when telemetry overall off, span not recording, serialization would have no consumer anyway).
//
// Serialization failures ignored silently (part left empty → genai doesn't write corresponding attribute): telemetry failure must not affect business.
func attachChatContent(span *telemetry.Span, messages []Message, tools []ToolDef, resp *Response) {
	if !span.IsRecording() || telemetry.ContentModeValue() == telemetry.ContentOff {
		return
	}
	roles, contents := promptPairs(messages)
	cRoles, cContents := completionPairs(resp)
	genai.AttachChatContent(span, genai.ChatContent{
		InputMessages:      jsonSliceString(messages),
		OutputMessages:     jsonSliceString(choicesOf(resp)),
		SystemInstructions: systemInstructionsOf(messages),
		ToolDefinitions:    jsonSliceString(tools),
		PromptRoles:        roles,
		PromptContents:     contents,
		CompletionRoles:    cRoles,
		CompletionContents: cContents,
	})
}

// promptPairs flattens input messages into two equal-length slices (values for prompt.N.role / .content flat keys,
// key name constants see genai/pin.go):
// role takes Role verbatim (system / user / assistant / tool as-is — GenAI attribute readers themselves
// skip non user/assistant), content takes message body. Both slices same length, indices correspond one-to-one,
// Thus role and content never get misaligned.
func promptPairs(messages []Message) (roles, contents []string) {
	for _, m := range messages {
		roles = append(roles, string(m.Role))
		contents = append(contents, m.Content)
	}
	return roles, contents
}

// completionPairs is the other side of promptPairs (completion.N.* flat keys): role fixed as assistant
// (this is the model's response side). Choices with empty Content (only returned tool calls) still occupy slots, whether to write
// decided by genai side per "skip empty body".
func completionPairs(resp *Response) (roles, contents []string) {
	for _, c := range choicesOf(resp) {
		roles = append(roles, string(RoleAssistant))
		contents = append(contents, c.Content)
	}
	return roles, contents
}

// jsonSliceString serializes a slice to JSON string; empty slice / nil / serialization failure all return ""
// (= part doesn't exist, aligned with genai.ChatContent empty string semantics).
func jsonSliceString[T any](v []T) string {
	if len(v) == 0 {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// choicesOf gets choices from response (resp == nil → nil).
func choicesOf(resp *Response) []Choice {
	if resp == nil {
		return nil
	}
	return resp.Choices
}

// systemInstructionsOf concatenates role == system message contents into system_instructions attribute value
// (multiple separated by blank line, human-readable); no system messages → "" (attribute not written).
func systemInstructionsOf(messages []Message) string {
	var parts []string
	for _, m := range messages {
		if m.Role == RoleSystem && strings.TrimSpace(m.Content) != "" {
			parts = append(parts, m.Content)
		}
	}
	return strings.Join(parts, "\n\n")
}

// agentNameOf gets caller-declared Agent name and normalizes to controlled enum (empty → "unknown").
//
// Normalization via genai.NormalizeAgentName (same entry as internal/agents executorAgentName):
// opts.AgentName on sub-agent paths holds the **display name** ("Coding-Agent"), passing only to
// SanitizeAgentName would collapse to "custom", causing all built-in sub-agent LLM rounds on inference_calls
// metric to be labeled with the same custom.
func agentNameOf(opts *CallOptions) string {
	if opts == nil || opts.AgentName == "" {
		return "unknown"
	}
	name, _ := genai.NormalizeAgentName(opts.AgentName)
	return name
}

// providerErrorType normalizes any error to low-cardinality error.type value (shared by span and yagent.llm.retry.count
// tags): provider structured error's type takes priority, empty falls to code; then ctx semantics
// (timeout / canceled); finally falls back to Go type name. err == nil returns "" (attribute not written).
func providerErrorType(err error) string {
	if err == nil {
		return ""
	}
	if _, code, typ, _, ok := providerErrorFields(err); ok {
		if typ != "" {
			return typ
		}
		if code != "" {
			return code
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	return fmt.Sprintf("%T", err)
}
