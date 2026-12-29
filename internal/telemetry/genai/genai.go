package genai

import (
	"context"
	"strings"

	"yagent/internal/telemetry"
)

// InvokeAgentOptions 描述一次 agent 调用的 span 属性。
type InvokeAgentOptions struct {
	// AgentName 受控枚举低基数：内置 agent 名（director / meta / repo / coding / chat /
	// devops / browser）。传了别的值会被 SanitizeAgentName 归到 "custom"。
	AgentName string
	// AgentID 是 Custom Agent 的真实名（可选；AgentName 未命中白名单时自动从原名补上）。
	AgentID string
	// Description 是静态描述，不要塞 task 文本。
	Description string
	// ConversationID 是 task_id（一次 task 一个值）。
	ConversationID string
	// Model 仅单模型 agent 填；Director 走三档路由不填（传空）。
	Model string
	// Root 只有根 span 才置 true（gen_ai.agent.invocation.root 只写 true，缺省即不写）。
	Root bool
}

// StartInvokeAgent 开启一个 invoke_agent span（kind internal）。
//
// span 名 "invoke_agent <AgentName>"；属性：operation.name、agent.name，可选 agent.id /
// description / conversation.id / request.model；仅 Root == true 时写 invocation.root=true。
// Root 同时让 span 另起一条 trace（WithRoot），不继承 ctx 上的父 span。
func StartInvokeAgent(ctx context.Context, opts InvokeAgentOptions) (out context.Context, span *telemetry.Span) {
	out = ctx
	defer func() {
		if recover() != nil {
			span = nil
		}
	}()

	// 防御性净化：即使调用方忘了先调 SanitizeAgentName，也绝不把用户自定义名
	// 塞进 gen_ai.agent.name（那会打爆基数）。对已净化的输入幂等。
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
		// 硬约束：invocation.root 只置 true，绝不置 false；非根 span 缺省即不写该属性。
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

// StartChat 开启一个 chat span（kind client）。
//
// span 名 "chat <model>"；属性：operation.name=chat、request.model=model、
// provider.name=provider（非空才写）。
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

// StartExecuteTool 开启一个 execute_tool span（kind internal）。
//
// span 名 "execute_tool <toolName>"；属性：operation.name=execute_tool、tool.name。
func StartExecuteTool(ctx context.Context, toolName string) (context.Context, *telemetry.Span) {
	attrs := map[string]any{
		AttrOperationName: OperationExecuteTool,
		AttrToolName:      toolName,
	}
	return telemetry.Start(ctx, SpanNameExecuteTool(toolName), telemetry.SpanKindInternal, telemetry.WithAttrs(attrs))
}

// ChatUsage 是一次 chat 调用的 token 用量。Available 为 false 时表示 provider 没给
// （或口径不明），此时**不写**任何 usage 属性 —— 不能写 0（设计文档 C.5）。
type ChatUsage struct {
	InputTokens           int64
	OutputTokens          int64
	CacheReadInputTokens  int64
	CacheWriteInputTokens int64
	// ReasoningOutputTokens 是 provider 报的 reasoning/thinking token 数。
	// 0 = provider 没报 → 不记对应指标（绝不记 0）。
	ReasoningOutputTokens int64
	Available             bool
}

// FinishChat 在 chat span 结束前落值：
//   - usage 为 nil 或 Available == false → 不写 usage 属性（绝不写 0）；
//   - cache read / creation 只有 provider 真报了（> 0）才写（0 = 不知道，不是"没命中"）；
//   - finishReasons 非空才写 response.finish_reasons；
//   - err != nil → span.SetError(err)（置 Status="error" 并填 ErrorType）。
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

// chatLabels 组装 chat 指标的低基数标签（只放非空值）。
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

// RecordChatMetrics 记一次 chat 调用的指标：
//   - gen_ai.client.operation.duration（Histogram，labels: operation.name=chat /
//     provider.name / request.model）；
//   - usage.Available 时记 4 个 token Histogram（input / output / cache_read / cache_write）；
//   - reasoning token 只有 provider 真报了（> 0）才记 — 0 不是"消耗 0"，是"不知道"；
//   - ttftSeconds > 0 时记 gen_ai.client.operation.time_to_first_chunk。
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

// RecordExecuteToolDuration 记一次工具调用耗时（秒），标签 gen_ai.tool.name。
func RecordExecuteToolDuration(toolName string, seconds float64) {
	defer func() { _ = recover() }()
	telemetry.RecordHistogram(MetricExecuteToolDuration, seconds, map[string]string{AttrToolName: toolName})
}

// RecordInvokeAgentDuration 记一次 agent 调用耗时（秒），标签 gen_ai.agent.name（先净化）。
func RecordInvokeAgentDuration(agentName string, seconds float64) {
	defer func() { _ = recover() }()
	name, _ := SanitizeAgentName(agentName)
	telemetry.RecordHistogram(MetricInvokeAgentDuration, seconds, map[string]string{AttrAgentName: name})
}

// IncInferenceCalls 给 agent 的 LLM 轮次计数 +1（标签 gen_ai.agent.name，先净化）。
func IncInferenceCalls(agentName string) {
	defer func() { _ = recover() }()
	name, _ := SanitizeAgentName(agentName)
	telemetry.AddCounter(MetricInvokeAgentInferenceCalls, 1, map[string]string{AttrAgentName: name})
}

// IncToolCalls 给 agent 的工具调用数 +1（标签 gen_ai.agent.name，先净化）。
func IncToolCalls(agentName string) {
	defer func() { _ = recover() }()
	name, _ := SanitizeAgentName(agentName)
	telemetry.AddCounter(MetricInvokeAgentToolCalls, 1, map[string]string{AttrAgentName: name})
}

// IncLLMRetry 记一次 LLM 重试（标签 provider.name / error.type，只放非空值）。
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

// IncCompaction 记一次上下文压缩（EmergencyCompressMessages 调用即 +1）。
func IncCompaction() {
	defer func() { _ = recover() }()
	telemetry.AddCounter(MetricContextCompactionCount, 1, nil)
}

// IncCircuitBreakerOpen 记一次熔断器跃迁到 open。
// 低基数纪律（§8）：白名单里没有熔断器名对应的标签键，故 name 不落指标标签。
func IncCircuitBreakerOpen(name string) {
	defer func() { _ = recover() }()
	_ = name
	telemetry.AddCounter(MetricCircuitBreakerOpenCount, 1, nil)
}

// IncEventBusDropped 给事件总线丢弃计数加 delta（与 message_dispatcher 的 dropped 同源）。
func IncEventBusDropped(delta int64) {
	defer func() { _ = recover() }()
	if delta <= 0 {
		return
	}
	telemetry.AddCounter(MetricEventBusDropped, delta, nil)
}

// SetRolloutQueueDepth 上报 rollout writer 队列当前深度（背压的直接可感来源）。
func SetRolloutQueueDepth(depth int) {
	defer func() { _ = recover() }()
	telemetry.SetGauge(MetricRolloutQueueDepth, float64(depth), nil)
}

// builtinAgentNames 是内置 agent 的受控枚举（低基数 gen_ai.agent.name 的全集）。
//
// 与 delegateTargets() 保持同步（internal/agents/director_surface.go）：
// repo / coding / chat / devops / browser；"meta" 是 delegateTo 里特判的内建目标；
// "director" 是根 agent。另加 "custom" / "unknown" 两个兜底值，使 SanitizeAgentName
// 对已净化的输入幂等（净化两次结果不变）。
//
// 不在白名单的（plasma 生成的 security_auditor 之类）一律视为 Custom Agent：返回
// ("custom", raw)，真实名走 gen_ai.agent.id。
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

// SanitizeAgentName 把任意 agent 名映射到低基数枚举：
//   - 命中内置白名单 → (raw, "")；
//   - 未命中（Custom Agent）→ ("custom", raw)，真实名进 gen_ai.agent.id；
//   - 空串 → ("unknown", "")。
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

// NormalizeAgentName 把**展示名**风格的 agent 名归一化成低基数枚举：它是
// SanitizeAgentName 之上的一层「展示名折叠」，两者是全仓唯一的 agent 名归一化入口。
//
// 为什么需要这一层：内建子 Agent 对外报的名字是展示名（各 Agent 的 Name() 返回
// "Coding-Agent" / "Repo-Agent" / "DevOps-Agent" …），而白名单收的是委派目标名
// （"coding" / "repo" / "devops" …，与 delegateTargets() 同源）。直接把展示名交给
// SanitizeAgentName 会把所有内建子 Agent 归成 "custom"，于是
// gen_ai.invoke_agent.inference_calls / tool_calls 上分不出谁在干活。这里先小写、再取
// 首个 '-' 前段（"Coding-Agent" → "coding"），折叠结果仍不命中白名单的（plasma Custom
// Agent 的 DisplayName）由 SanitizeAgentName 兜到 "custom"。
//
// 与 SanitizeAgentName 的差别只有这一层折叠，其余语义一致：
//   - "Coding-Agent" → ("coding", "")；"custom" → ("custom", "")；"" → ("unknown", "")；
//   - 折叠后仍不命中 → ("custom", 折叠**前**的原始展示名)：真实名走 gen_ai.agent.id，
//     用的是调用方给的原始名，不是被截断的那半截。
//
// 幂等：对返回的 agentName 再调一次 NormalizeAgentName 结果不变。
func NormalizeAgentName(raw string) (agentName, agentID string) {
	defer func() {
		if recover() != nil {
			agentName, agentID = "unknown", ""
		}
	}()
	trimmed := strings.TrimSpace(raw)
	name := strings.ToLower(trimmed)
	if i := strings.IndexByte(name, '-'); i > 0 { // i > 0：以 '-' 开头的名字不折成空串
		name = name[:i]
	}
	sanitized, id := SanitizeAgentName(name)
	if id == "" { // 命中白名单（含 "custom" 自身）或空 → 已是受控枚举
		return sanitized, ""
	}
	// 折叠后仍不命中白名单：真实名用**折叠前**的原始展示名（不是被截断的那半截）。
	return "custom", trimmed
}
