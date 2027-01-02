// Package genai is the **only** translation layer from yagent's internal observability model to OTel GenAI semantic conventions
// (design doc §5's internal/telemetry/genai).
//
// Discipline (hard constraints, read before any code change):
//   - The only business code location in the entire repo allowed to contain GenAI attribute name literals is this package's pin.go — semantic convention
//     v0.1.0 is Development version, renaming is a known risk, centralizing in one place enables one-shot fix;
//   - Only depends on internal/telemetry and stdlib, **must not** import yagent/internal/llm
//     (llm later imports this package for TracingEngine, reverse import would create cycle);
//   - Low cardinality: gen_ai.agent.name only allows controlled enum (SanitizeAgentName), custom names go to
//     gen_ai.agent.id; gen_ai.agent.invocation.root only set to true, never false;
//   - All exported APIs panic-safe, nil-safe (methods passed to telemetry.Span are already nil-safe).
package genai

import "yagent/internal/telemetry"

// SemconvVersion locks the OTel GenAI semantic convention version being aligned to.
const SemconvVersion = "0.1.0-dev"

// ---------------------------------------------------------------------------
// Attribute name constants (Appendix B mapping table entries land here one by one; fix spelling only in this file)
// ---------------------------------------------------------------------------

const (
	// AttrOperationName is the span operation category (invoke_agent / chat / execute_tool).
	AttrOperationName = "gen_ai.operation.name"
	// AttrAgentName is the controlled enum agent name (see SanitizeAgentName).
	AttrAgentName = "gen_ai.agent.name"
	// AttrAgentID carries the Custom Agent's real name (not in metric labels, avoids cardinality explosion).
	AttrAgentID = "gen_ai.agent.id"
	// AttrAgentDescription is the agent's static description (never write task text).
	AttrAgentDescription = "gen_ai.agent.description"
	// AttrAgentInvocationRoot set to true only on root span, not written on non-root.
	AttrAgentInvocationRoot = "gen_ai.agent.invocation.root"
	// AttrConversationID is the coordinate for one task (task_id).
	AttrConversationID = "gen_ai.conversation.id"
	// AttrRequestModel is the actual model name (chat span and single-model agents; Director routes, doesn't fill).
	AttrRequestModel = "gen_ai.request.model"
	// AttrProviderName is the model provider name.
	AttrProviderName = "gen_ai.provider.name"
	// AttrResponseFinishReasons is the finish reason array.
	AttrResponseFinishReasons = "gen_ai.response.finish_reasons"
	// AttrUsageInputTokens / AttrUsageOutputTokens only written when usage available (unavailable = omitted,
	// never write 0 — 0 would be treated as real consumption in cost aggregation, see design doc C.5).
	AttrUsageInputTokens  = "gen_ai.usage.input_tokens"
	AttrUsageOutputTokens = "gen_ai.usage.output_tokens"
	// AttrErrorType is the error classification (Stable field).
	AttrErrorType = "error.type"
	// AttrToolName is the tool name (execute_tool span attribute and metric label).
	AttrToolName = "gen_ai.tool.name"
	// The following four are Opt-In content attributes: only filled when content tier is full (default off);
	// ref mode fills corresponding *_ref (artifact store reference ID); off collects nothing.
	AttrInputMessages      = "gen_ai.input.messages"
	AttrOutputMessages     = "gen_ai.output.messages"
	AttrSystemInstructions = "gen_ai.system_instructions"
	AttrToolDefinitions    = "gen_ai.tool.definitions"
	// AttrPromptPrefix / AttrCompletionPrefix are the **flat array keys** common prefix: full key =
	// prefix + N + suffix (gen_ai.prompt.0.role / gen_ai.completion.0.content).
	// Coexists with the four "whole JSON" attributes above: whole JSON for OTel backends, flat keys for agx (agx-tui, tools
	// that read timelines via OpenTelemetry GenAI attributes) type per-index readers. Only written in full mode.
	AttrPromptPrefix     = "gen_ai.prompt."
	AttrCompletionPrefix = "gen_ai.completion."
	// AttrRoleSuffix / AttrContentSuffix are the member suffixes for the two prefixes above.
	AttrRoleSuffix    = ".role"
	AttrContentSuffix = ".content"
	// Three tool call content attributes (execute_tool span, full mode only): agx uses them to pair-render
	// tool_use + tool_result in same span. arguments/result truncated if too long, empty values not written.
	AttrToolCallID        = "gen_ai.tool.call.id"
	AttrToolCallArguments = "gen_ai.tool.call.arguments"
	AttrToolCallResult    = "gen_ai.tool.call.result"
	// AttrUsageCacheReadTokens / AttrUsageCacheCreationTokens are cache hit token counts:
	// same discipline as input/output — only write when provider actually reports (> 0), never write 0.
	AttrUsageCacheReadTokens     = "gen_ai.usage.cache_read_tokens"
	AttrUsageCacheCreationTokens = "gen_ai.usage.cache_creation_tokens"
	// Four content reference attributes (ContentRef mode).
	AttrInputMessagesRef      = "gen_ai.input.messages_ref"
	AttrOutputMessagesRef     = "gen_ai.output.messages_ref"
	AttrSystemInstructionsRef = "gen_ai.system_instructions_ref"
	AttrToolDefinitionsRef    = "gen_ai.tool.definitions_ref"
	// AttrResponseID is provider-side response ID (use it to attach ratings back to trace when span reference unavailable).
	AttrResponseID = "gen_ai.response.id"
	// AttrTier is yagent's private routing tier label (TierFast/Balanced/High, 3-value low cardinality).
	AttrTier = "yagent.tier"
)

// ---------------------------------------------------------------------------
// Metric name constants (design doc §8)
// ---------------------------------------------------------------------------

const (
	// MetricOperationDuration is chat call duration (seconds), Histogram.
	MetricOperationDuration = "gen_ai.client.operation.duration"
	// MetricTimeToFirstChunk is streaming first-chunk latency (seconds), Histogram; skipped when no streaming.
	MetricTimeToFirstChunk = "gen_ai.client.operation.time_to_first_chunk"
	// Four token usage Histograms (recorded only when usage available).
	MetricUsageInputTokens           = "gen_ai.client.inference.usage.input_tokens"
	MetricUsageOutputTokens          = "gen_ai.client.inference.usage.output_tokens"
	MetricUsageCacheReadInputTokens  = "gen_ai.client.inference.usage.cache_read.input_tokens"
	MetricUsageCacheWriteInputTokens = "gen_ai.client.inference.usage.cache_write.input_tokens"
	// MetricUsageReasoningOutputTokens is reasoning (thinking) token count Histogram:
	// Only recorded when provider actually reports (> 0) — 0 would be treated as real consumption in cost aggregation.
	MetricUsageReasoningOutputTokens = "gen_ai.client.inference.usage.reasoning.output_tokens"
	// MetricInvokeAgentDuration is agent call duration (seconds), Histogram.
	MetricInvokeAgentDuration = "gen_ai.invoke_agent.duration"
	// MetricInvokeAgentInferenceCalls / MetricInvokeAgentToolCalls are per-task counts.
	MetricInvokeAgentInferenceCalls = "gen_ai.invoke_agent.inference_calls"
	MetricInvokeAgentToolCalls      = "gen_ai.invoke_agent.tool_calls"
	// MetricExecuteToolDuration is tool call duration (seconds), Histogram, labeled with tool.name.
	MetricExecuteToolDuration = "gen_ai.execute_tool.duration"
	// The following five are yagent private metrics (not in spec).
	MetricLLMRetryCount           = "yagent.llm.retry.count"
	MetricContextCompactionCount  = "yagent.context.compaction.count"
	MetricCircuitBreakerOpenCount = "yagent.circuit_breaker.open.count"
	MetricEventBusDropped         = "yagent.eventbus.dropped"
	MetricRolloutQueueDepth       = "yagent.rollout.queue.depth"
	MetricTelemetryDropped        = "yagent.telemetry.dropped"
)

// ---------------------------------------------------------------------------
// operation name and span name constructors
// ---------------------------------------------------------------------------

const (
	// OperationInvokeAgent / OperationChat / OperationExecuteTool are the three core span categories.
	OperationInvokeAgent = "invoke_agent"
	OperationChat        = "chat"
	OperationExecuteTool = "execute_tool"
)

// SpanNameInvokeAgent returns "invoke_agent <agent>".
func SpanNameInvokeAgent(agent string) string { return OperationInvokeAgent + " " + agent }

// SpanNameChat returns "chat <model>".
func SpanNameChat(model string) string { return OperationChat + " " + model }

// SpanNameExecuteTool returns "execute_tool <tool>".
func SpanNameExecuteTool(tool string) string { return OperationExecuteTool + " " + tool }

// init registers the keys from this package's attribute names that are allowed as **metric labels** into telemetry's low-cardinality allowlist
// (§8 allows only operation / agent / tool / provider / model / error.type /
// yagent.tier; GenAI attribute name literals may only appear in this package, so the allowlist is injected from this side).
func init() {
	telemetry.RegisterLabelKeys(
		AttrOperationName,
		AttrAgentName,
		AttrToolName,
		AttrProviderName,
		AttrRequestModel,
		AttrErrorType,
		AttrTier,
	)
}
