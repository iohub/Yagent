package genai

import (
	"context"
	"strings"

	"yagent/internal/telemetry"
)

// InvokeAgentOptions describes the span attributes of one agent invocation.
type InvokeAgentOptions struct {
	// AgentName is a low-cardinality controlled enum: built-in agent names (director / meta / repo / coding / chat /
	// devops / browser). Any other value is mapped to "custom" by SanitizeAgentName.
	AgentName string
	// AgentID is the Custom Agent's real name (optional; filled from the original name when AgentName misses the whitelist).
	AgentID string
	// Description is a static description; do not put task text in it.
	Description string
	// ConversationID is the task_id (one value per task).
	ConversationID string
	// Model is set only for single-model agents; the Director uses three-tier routing and leaves it empty.
	Model string
	// Root is true only for the root span (gen_ai.agent.invocation.root is only ever written as true; absent by default).
	Root bool
}

// StartInvokeAgent starts an invoke_agent span (kind internal).
//
// Span name "invoke_agent <AgentName>"; attributes: operation.name, agent.name, optional agent.id /
// description / conversation.id / request.model; invocation.root=true only when Root == true.
// Root also makes the span start its own trace (WithRoot), not inheriting the parent span on ctx.
func StartInvokeAgent(ctx context.Context, opts InvokeAgentOptions) (out context.Context, span *telemetry.Span) {
	out = ctx
	defer func() {
		if recover() != nil {
			span = nil
		}
	}()

	// Defensive sanitizing: even if the caller forgot to call SanitizeAgentName first, a user-defined name must
	// never reach gen_ai.agent.name (that would blow up cardinality). Idempotent on already-sanitized input.
	name, id := SanitizeAgentName(opts.AgentName)
	if id == "" {
		id = opts.AgentID
	}

	attrs := map[string]any{
		AttrOperationName: OperationInvokeAgent,
		AttrAgentName:     name,
	}
	if id != "" {
		attrs[AttrAgentID] = id
	}
	if opts.Description != "" {
		attrs[AttrAgentDescription] = opts.Description
	}
	if opts.ConversationID != "" {
		attrs[AttrConversationID] = opts.ConversationID
	}
	if opts.Model != "" {
		attrs[AttrRequestModel] = opts.Model
	}
	if opts.Root {
		// Hard constraint: invocation.root is only set to true, never false; non-root spans simply omit the attribute.
		attrs[AttrAgentInvocationRoot] = true
	}

	spanOpts := []telemetry.SpanOption{telemetry.WithAttrs(attrs)}
	if opts.Root {
		spanOpts = append(spanOpts, telemetry.WithRoot())
	}
	out, span = telemetry.Start(ctx, SpanNameInvokeAgent(name), telemetry.SpanKindInternal, spanOpts...)
	if out == nil {
		out = ctx
	}
	return out, span
}

// StartChat starts a chat span (kind client).
//
// Span name "chat <model>"; attributes: operation.name=chat, request.model=model,
// provider.name=provider (written only when non-empty).
func StartChat(ctx context.Context, model, provider string) (context.Context, *telemetry.Span) {
	attrs := map[string]any{
		AttrOperationName: OperationChat,
		AttrRequestModel:  model,
	}
	if provider != "" {
		attrs[AttrProviderName] = provider
	}
	return telemetry.Start(ctx, SpanNameChat(model), telemetry.SpanKindClient, telemetry.WithAttrs(attrs))
}

// StartExecuteTool starts an execute_tool span (kind internal).
//
// Span name "execute_tool <toolName>"; attributes: operation.name=execute_tool, tool.name.
func StartExecuteTool(ctx context.Context, toolName string) (context.Context, *telemetry.Span) {
	attrs := map[string]any{
		AttrOperationName: OperationExecuteTool,
		AttrToolName:      toolName,
	}
	return telemetry.Start(ctx, SpanNameExecuteTool(toolName), telemetry.SpanKindInternal, telemetry.WithAttrs(attrs))
}

// ChatUsage is the token usage of one chat call. Available == false means the provider did not report it
// (or the meaning is unclear); then NO usage attribute is written — never write 0 (design doc C.5).
type ChatUsage struct {
	InputTokens           int64
	OutputTokens          int64
	CacheReadInputTokens  int64
	CacheWriteInputTokens int64
	// ReasoningOutputTokens is the reasoning/thinking token count reported by the provider.
	// 0 = provider did not report it -> the metric is not recorded (never record 0).
	ReasoningOutputTokens int64
	Available             bool
}

// FinishChat writes values before the chat span ends:
//   - usage is nil or Available == false -> no usage attributes (never write 0);
//   - cache read / creation only when the provider actually reported them (> 0) (0 = unknown, not "miss");
//   - response.finish_reasons only when finishReasons is non-empty;
//   - err != nil -> span.SetError(err) (sets Status="error" and fills ErrorType).
func FinishChat(span *telemetry.Span, usage *ChatUsage, finishReasons []string, err error) {
	defer func() { _ = recover() }()
	if span == nil {
		return
	}
	if usage != nil && usage.Available {
		span.SetAttr(AttrUsageInputTokens, usage.InputTokens)
		span.SetAttr(AttrUsageOutputTokens, usage.OutputTokens)
		if usage.CacheReadInputTokens > 0 {
			span.SetAttr(AttrUsageCacheReadTokens, usage.CacheReadInputTokens)
		}
		if usage.CacheWriteInputTokens > 0 {
			span.SetAttr(AttrUsageCacheCreationTokens, usage.CacheWriteInputTokens)
		}
	}
	if len(finishReasons) > 0 {
		span.SetAttr(AttrResponseFinishReasons, append([]string(nil), finishReasons...))
	}
	if err != nil {
		span.SetError(err)
	}
}

// chatLabels builds the low-cardinality labels for chat metrics (non-empty values only).
func chatLabels(model, provider string) map[string]string {
	labels := map[string]string{AttrOperationName: OperationChat}
	if provider != "" {
		labels[AttrProviderName] = provider
	}
	if model != "" {
		labels[AttrRequestModel] = model
	}
	return labels
}

// RecordChatMetrics records the metrics of one chat call:
//   - gen_ai.client.operation.duration (Histogram, labels: operation.name=chat /
//     provider.name / request.model);
//   - when usage.Available, four token Histograms (input / output / cache_read / cache_write);
//   - reasoning tokens only when the provider reported them (> 0) — 0 is not "used none", it is "unknown";
//   - when ttftSeconds > 0, gen_ai.client.operation.time_to_first_chunk.
func RecordChatMetrics(model, provider string, durationSeconds float64, usage *ChatUsage, ttftSeconds float64) {
	defer func() { _ = recover() }()
	labels := chatLabels(model, provider)
	telemetry.RecordHistogram(MetricOperationDuration, durationSeconds, labels)
	if usage != nil && usage.Available {
		telemetry.RecordHistogram(MetricUsageInputTokens, float64(usage.InputTokens), labels)
		telemetry.RecordHistogram(MetricUsageOutputTokens, float64(usage.OutputTokens), labels)
		telemetry.RecordHistogram(MetricUsageCacheReadInputTokens, float64(usage.CacheReadInputTokens), labels)
		telemetry.RecordHistogram(MetricUsageCacheWriteInputTokens, float64(usage.CacheWriteInputTokens), labels)
		if usage.ReasoningOutputTokens > 0 {
			telemetry.RecordHistogram(MetricUsageReasoningOutputTokens, float64(usage.ReasoningOutputTokens), labels)
		}
	}
	if ttftSeconds > 0 {
		telemetry.RecordHistogram(MetricTimeToFirstChunk, ttftSeconds, labels)
	}
}

// RecordExecuteToolDuration records one tool call duration (seconds), label gen_ai.tool.name.
func RecordExecuteToolDuration(toolName string, seconds float64) {
	defer func() { _ = recover() }()
	telemetry.RecordHistogram(MetricExecuteToolDuration, seconds, map[string]string{AttrToolName: toolName})
}

// RecordInvokeAgentDuration records one agent invocation duration (seconds), label gen_ai.agent.name (sanitized first).
func RecordInvokeAgentDuration(agentName string, seconds float64) {
	defer func() { _ = recover() }()
	name, _ := SanitizeAgentName(agentName)
	telemetry.RecordHistogram(MetricInvokeAgentDuration, seconds, map[string]string{AttrAgentName: name})
}

// IncInferenceCalls adds 1 to an agent's LLM turn count (label gen_ai.agent.name, sanitized first).
func IncInferenceCalls(agentName string) {
	defer func() { _ = recover() }()
	name, _ := SanitizeAgentName(agentName)
	telemetry.AddCounter(MetricInvokeAgentInferenceCalls, 1, map[string]string{AttrAgentName: name})
}

// IncToolCalls adds 1 to an agent's tool call count (label gen_ai.agent.name, sanitized first).
func IncToolCalls(agentName string) {
	defer func() { _ = recover() }()
	name, _ := SanitizeAgentName(agentName)
	telemetry.AddCounter(MetricInvokeAgentToolCalls, 1, map[string]string{AttrAgentName: name})
}

// IncLLMRetry records one LLM retry (labels provider.name / error.type, non-empty values only).
func IncLLMRetry(provider, errorType string) {
	defer func() { _ = recover() }()
	labels := map[string]string{}
	if provider != "" {
		labels[AttrProviderName] = provider
	}
	if errorType != "" {
		labels[AttrErrorType] = errorType
	}
	telemetry.AddCounter(MetricLLMRetryCount, 1, labels)
}

// IncCompaction records one context compaction (each EmergencyCompressMessages call adds 1).
func IncCompaction() {
	defer func() { _ = recover() }()
	telemetry.AddCounter(MetricContextCompactionCount, 1, nil)
}

// IncCircuitBreakerOpen records one circuit breaker transition to open.
// Low-cardinality discipline (§8): the whitelist has no label key for the breaker name, so name is not a metric label.
func IncCircuitBreakerOpen(name string) {
	defer func() { _ = recover() }()
	_ = name
	telemetry.AddCounter(MetricCircuitBreakerOpenCount, 1, nil)
}

// IncEventBusDropped adds delta to the event bus drop counter (same source as message_dispatcher's dropped).
func IncEventBusDropped(delta int64) {
	defer func() { _ = recover() }()
	if delta <= 0 {
		return
	}
	telemetry.AddCounter(MetricEventBusDropped, delta, nil)
}

// SetRolloutQueueDepth reports the current rollout writer queue depth (the most direct signal of backpressure).
func SetRolloutQueueDepth(depth int) {
	defer func() { _ = recover() }()
	telemetry.SetGauge(MetricRolloutQueueDepth, float64(depth), nil)
}

// builtinAgentNames is the controlled enum of built-in agents (the full low-cardinality gen_ai.agent.name set).
//
// Kept in sync with delegateTargets() (internal/agents/director_surface.go):
// repo / coding / chat / devops / browser; "meta" is an inner target special-cased in delegateTo;
// "director" is the root agent. "custom" / "unknown" are the two fallback values so that SanitizeAgentName
// is idempotent on already-sanitized input (sanitizing twice is the same).
//
// Anything not in the whitelist (e.g. a plasma-generated security_auditor) is treated as a Custom Agent: returns
// ("custom", raw), with the real name going into gen_ai.agent.id.
var builtinAgentNames = map[string]struct{}{
	"director": {},
	"meta":     {},
	"repo":     {},
	"coding":   {},
	"chat":     {},
	"devops":   {},
	"browser":  {},
	"custom":   {},
	"unknown":  {},
}

// SanitizeAgentName maps any agent name to the low-cardinality enum:
//   - hits the built-in whitelist -> (raw, "");
//   - misses (Custom Agent) -> ("custom", raw), real name into gen_ai.agent.id;
//   - empty string -> ("unknown", "").
func SanitizeAgentName(raw string) (agentName, agentID string) {
	defer func() {
		if recover() != nil {
			agentName, agentID = "unknown", ""
		}
	}()
	name := strings.TrimSpace(raw)
	if name == "" {
		return "unknown", ""
	}
	if _, ok := builtinAgentNames[name]; ok {
		return name, ""
	}
	return "custom", name
}

// NormalizeAgentName folds a display-name style agent name into the low-cardinality enum: it is one
// layer of "display-name folding" on top of SanitizeAgentName, and the two are the repo's only agent-name normalizers.
//
// Why this layer is needed: built-in child Agents report display names (each Agent's Name() returns
// "Coding-Agent" / "Repo-Agent" / "DevOps-Agent" ...), while the whitelist holds delegation target names
// ("coding" / "repo" / "devops" ..., same source as delegateTargets()). Passing a display name straight to
// SanitizeAgentName would classify every built-in child Agent as "custom", so
// gen_ai.invoke_agent.inference_calls / tool_calls could not tell who did the work. Here we lowercase and then take
// the segment before the first '-' ("Coding-Agent" -> "coding"); a folded name still missing the whitelist (a plasma Custom
// Agent's DisplayName) falls back to "custom" via SanitizeAgentName.
//
// The only difference from SanitizeAgentName is this folding; the rest is identical:
//   - "Coding-Agent" -> ("coding", ""); "custom" -> ("custom", ""); "" -> ("unknown", "");
//   - folded still missing -> ("custom", the original display name BEFORE folding): the real name goes into gen_ai.agent.id
//     using the caller's original name, not the truncated half.
//
// Idempotent: calling NormalizeAgentName again on the returned agentName yields the same result.
func NormalizeAgentName(raw string) (agentName, agentID string) {
	defer func() {
		if recover() != nil {
			agentName, agentID = "unknown", ""
		}
	}()
	trimmed := strings.TrimSpace(raw)
	name := strings.ToLower(trimmed)
	if i := strings.IndexByte(name, '-'); i > 0 { // i > 0 so a name starting with '-' does not fold to empty
		name = name[:i]
	}
	sanitized, id := SanitizeAgentName(name)
	if id == "" { // hits the whitelist (including "custom" itself) or empty -> already the controlled enum
		return sanitized, ""
	}
	// Folded name still misses the whitelist: use the display name BEFORE folding as the real name, not the truncated half.
	return "custom", trimmed
}
