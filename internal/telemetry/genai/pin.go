// Package genai 是 yagent 内部可观测性模型到 OTel GenAI 语义约定的**唯一**翻译层
// （设计文档 §5 的 internal/telemetry/genai）。
//
// 纪律（硬约束，改任何代码前先看）：
//   - 全仓唯一允许出现 GenAI 属性名字面量的业务代码位置是本包的 pin.go —— 语义约定
//     v0.1.0 是 Development 版本、改名是既定风险，集中一处才能一次改完；
//   - 只依赖 internal/telemetry 与标准库，**不得** import yagent/internal/llm
//     （llm 之后会 import 本包做 TracingEngine，反向 import 会成环）；
//   - 低基数：gen_ai.agent.name 只允许受控枚举（SanitizeAgentName），用户自定义名走
//     gen_ai.agent.id；gen_ai.agent.invocation.root 只置 true、绝不置 false；
//   - 全部 exported API panic-safe、nil-safe（传给 telemetry.Span 的方法本就 nil 安全）。
package genai

import "yagent/internal/telemetry"

// SemconvVersion 锁定所对齐的 OTel GenAI 语义约定版本。
const SemconvVersion = "0.1.0-dev"

// ---------------------------------------------------------------------------
// 属性名常量（附录 B 的映射表逐条落在这里；改拼写只改这一个文件）
// ---------------------------------------------------------------------------

const (
	// AttrOperationName 是 span 的操作类别（invoke_agent / chat / execute_tool）。
	AttrOperationName = "gen_ai.operation.name"
	// AttrAgentName 是受控枚举的 agent 名（见 SanitizeAgentName）。
	AttrAgentName = "gen_ai.agent.name"
	// AttrAgentID 承载 Custom Agent 的真实名字（不进指标标签，避免基数爆炸）。
	AttrAgentID = "gen_ai.agent.id"
	// AttrAgentDescription 是 agent 的静态描述（绝不写 task 文本）。
	AttrAgentDescription = "gen_ai.agent.description"
	// AttrAgentInvocationRoot 只在根 span 上置 true，非根不写该属性。
	AttrAgentInvocationRoot = "gen_ai.agent.invocation.root"
	// AttrConversationID 是一次 task 的坐标（task_id）。
	AttrConversationID = "gen_ai.conversation.id"
	// AttrRequestModel 是真实模型名（chat span 与单模型 agent；Director 走路由不填）。
	AttrRequestModel = "gen_ai.request.model"
	// AttrProviderName 是模型供应商名。
	AttrProviderName = "gen_ai.provider.name"
	// AttrResponseFinishReasons 是 finish reason 数组。
	AttrResponseFinishReasons = "gen_ai.response.finish_reasons"
	// AttrUsageInputTokens / AttrUsageOutputTokens 只在 usage 可用时才写（不可用省略，
	// 绝不写 0 —— 0 会被后端当真实消耗进成本聚合，见设计文档 C.5）。
	AttrUsageInputTokens  = "gen_ai.usage.input_tokens"
	AttrUsageOutputTokens = "gen_ai.usage.output_tokens"
	// AttrErrorType 是错误分类（Stable 字段）。
	AttrErrorType = "error.type"
	// AttrToolName 是工具名（execute_tool span 属性与指标标签）。
	AttrToolName = "gen_ai.tool.name"
	// 以下四个是 Opt-In 内容属性：只有 YAGENT_TELEMETRY_CONTENT=full 才填；
	// ref 模式改填对应的 *_ref（artifact store 的引用 ID）；off 一律不采。
	AttrInputMessages      = "gen_ai.input.messages"
	AttrOutputMessages     = "gen_ai.output.messages"
	AttrSystemInstructions = "gen_ai.system_instructions"
	AttrToolDefinitions    = "gen_ai.tool.definitions"
	// AttrPromptPrefix / AttrCompletionPrefix 是**扁平数组键**的公共前缀：完整键 =
	// 前缀 + N + 后缀（gen_ai.prompt.0.role / gen_ai.completion.0.content）。
	// 与上面四个「整段 JSON」属性并存：整段给 OTel 后端，扁平键给 agx（agx-tui，按
	// OpenTelemetry GenAI 属性读时间线的工具）这类逐下标取值的查看器。仅 full 模式才写。
	AttrPromptPrefix     = "gen_ai.prompt."
	AttrCompletionPrefix = "gen_ai.completion."
	// AttrRoleSuffix / AttrContentSuffix 是上面两个前缀的成员后缀。
	AttrRoleSuffix    = ".role"
	AttrContentSuffix = ".content"
	// 三个工具调用内容属性（execute_tool span，仅 full 模式）：agx 靠它们在同一 span 里
	// 成对渲染 tool_use + tool_result。arguments/result 超长会被截断，空值不写。
	AttrToolCallID        = "gen_ai.tool.call.id"
	AttrToolCallArguments = "gen_ai.tool.call.arguments"
	AttrToolCallResult    = "gen_ai.tool.call.result"
	// AttrUsageCacheReadTokens / AttrUsageCacheCreationTokens 是 cache 命中的 token 数：
	// 与 input/output 同一条纪律 —— 只有 provider 真报了（> 0）才写，绝不写 0。
	AttrUsageCacheReadTokens     = "gen_ai.usage.cache_read_tokens"
	AttrUsageCacheCreationTokens = "gen_ai.usage.cache_creation_tokens"
	// 四个内容引用属性（ContentRef 模式）。
	AttrInputMessagesRef      = "gen_ai.input.messages_ref"
	AttrOutputMessagesRef     = "gen_ai.output.messages_ref"
	AttrSystemInstructionsRef = "gen_ai.system_instructions_ref"
	AttrToolDefinitionsRef    = "gen_ai.tool.definitions_ref"
	// AttrResponseID 是 provider 侧的响应 ID（拿不到 span 引用时用它把评分挂回 trace）。
	AttrResponseID = "gen_ai.response.id"
	// AttrTier 是 yagent 私有的路由档位标签（TierFast/Balanced/High，3 值低基数）。
	AttrTier = "yagent.tier"
)

// ---------------------------------------------------------------------------
// 指标名常量（设计文档 §8）
// ---------------------------------------------------------------------------

const (
	// MetricOperationDuration 是 chat 调用耗时（秒），Histogram。
	MetricOperationDuration = "gen_ai.client.operation.duration"
	// MetricTimeToFirstChunk 是流式首片延迟（秒），Histogram；无流式则跳过。
	MetricTimeToFirstChunk = "gen_ai.client.operation.time_to_first_chunk"
	// 四个 token 用量 Histogram（只有 usage 可用时才记）。
	MetricUsageInputTokens           = "gen_ai.client.inference.usage.input_tokens"
	MetricUsageOutputTokens          = "gen_ai.client.inference.usage.output_tokens"
	MetricUsageCacheReadInputTokens  = "gen_ai.client.inference.usage.cache_read.input_tokens"
	MetricUsageCacheWriteInputTokens = "gen_ai.client.inference.usage.cache_write.input_tokens"
	// MetricUsageReasoningOutputTokens 是 reasoning（thinking）token 数 Histogram：
	// 只有 provider 真报了（> 0）才记 —— 0 会被后端当真实消耗进成本聚合。
	MetricUsageReasoningOutputTokens = "gen_ai.client.inference.usage.reasoning.output_tokens"
	// MetricInvokeAgentDuration 是 agent 调用耗时（秒），Histogram。
	MetricInvokeAgentDuration = "gen_ai.invoke_agent.duration"
	// MetricInvokeAgentInferenceCalls / MetricInvokeAgentToolCalls 是每次 task 的计数。
	MetricInvokeAgentInferenceCalls = "gen_ai.invoke_agent.inference_calls"
	MetricInvokeAgentToolCalls      = "gen_ai.invoke_agent.tool_calls"
	// MetricExecuteToolDuration 是工具调用耗时（秒），Histogram，标签 tool.name。
	MetricExecuteToolDuration = "gen_ai.execute_tool.duration"
	// 以下五个是 yagent 私有指标（不进规范）。
	MetricLLMRetryCount           = "yagent.llm.retry.count"
	MetricContextCompactionCount  = "yagent.context.compaction.count"
	MetricCircuitBreakerOpenCount = "yagent.circuit_breaker.open.count"
	MetricEventBusDropped         = "yagent.eventbus.dropped"
	MetricRolloutQueueDepth       = "yagent.rollout.queue.depth"
	MetricTelemetryDropped        = "yagent.telemetry.dropped"
)

// ---------------------------------------------------------------------------
// operation 名与 span 名构造函数
// ---------------------------------------------------------------------------

const (
	// OperationInvokeAgent / OperationChat / OperationExecuteTool 是三种核心 span 的类别。
	OperationInvokeAgent = "invoke_agent"
	OperationChat        = "chat"
	OperationExecuteTool = "execute_tool"
)

// SpanNameInvokeAgent 返回 "invoke_agent <agent>"。
func SpanNameInvokeAgent(agent string) string { return OperationInvokeAgent + " " + agent }

// SpanNameChat 返回 "chat <model>"。
func SpanNameChat(model string) string { return OperationChat + " " + model }

// SpanNameExecuteTool 返回 "execute_tool <tool>"。
func SpanNameExecuteTool(tool string) string { return OperationExecuteTool + " " + tool }

// init 把本包的属性名里允许做**指标标签**的那些键注册进 telemetry 的低基数白名单
// （§8 允许的标签只有 operation / agent / tool / provider / model / error.type /
// yagent.tier；GenAI 属性名字面量只能出现在本包，所以白名单由这一侧注入）。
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
