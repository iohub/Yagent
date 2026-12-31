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

// TracingEngine 是 LLM 层的 OTel 风格跟踪装饰器（设计文档 §7 埋点 #2 / §8）。
//
// 形状照 LoggingEngine：同签名装饰 Engine。Engine 是全仓唯一的 LLM 汇点
// （engine.go:244），装饰器加在这一层一次覆盖全部 provider，不必散在调用点。
//
// 装配层级固定为 LoggingEngine { TracingEngine { provider 引擎 } }（见 wrapEngine）：
// Logging 在外保持既有日志口径与错误提升行为不变，Tracing 贴着真实调用层。
//
// 纪律：
//   - 旁路观测 —— 原样返回 inner 的 (resp, err)，绝不改写错误，遥测失败不影响业务
//     （genai/telemetry 全部 panic-safe，span 可为 nil）；
//   - 不写 0 值 usage 属性（Usage == nil → Available=false，属性整体省略）；
//   - 不写 GenAI 属性名字面量：属性名/指标名/span 名一律走 internal/telemetry/genai 的常量与函数。
type TracingEngine struct {
	inner    Engine
	provider string // 供应商名（genai.AttrProviderName 的值），如 "openai" / "anthropic"
}

// NewTracingEngine 用 inner 构造带 chat span + 指标的 Engine。
// provider 是低基数供应商名，写进 genai.AttrProviderName 属性。
func NewTracingEngine(inner Engine, provider string) *TracingEngine {
	return &TracingEngine{inner: inner, provider: provider}
}

// GenerateContent 包一层 chat {model} CLIENT span 与指标，业务语义与 inner 完全一致。
func (t *TracingEngine) GenerateContent(ctx context.Context, messages []Message, tools []ToolDef, opts *CallOptions) (*Response, error) {
	if t.inner == nil {
		return nil, fmt.Errorf("tracing engine: inner engine is nil")
	}

	model := t.inner.Model()
	start := time.Now()
	ctx, span := genai.StartChat(ctx, model, t.provider)
	defer span.End()

	// TTFT：包一层 StreamHandler 记首片到达时刻。必须复制 opts —— 不能改调用者的
	// *CallOptions（它可能与别的调用共享）。无流式时 ttft 保持 -1（不记该指标）。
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

	// 与 StreamHandler 建立 happens-before：handler 若在别的 goroutine 上跑，
	// 这一步保证下面能安全读到 ttft（已触发时是 no-op）。
	once.Do(func() {})

	usage := chatUsageOf(resp)
	finishReasons := finishReasonsOf(resp)

	// Opt-In 内容属性（设计文档 §9 / 附录 B 的 Opt-In 行）：默认档位是 off（不上报消息体），
	// 显式写成 ref / full（[telemetry] content、TUI 设置项或 YAGENT_TELEMETRY_CONTENT）才采集正文
	// → 正文（含 prompt.N / completion.N 扁平键）落进 span；off 时 attachChatContent 立刻返回，
	// 连 JSON 序列化都不做。
	attachChatContent(span, messages, tools, resp)

	// 先给业务口径的 error.type，再 FinishChat（其 SetError 保留已设的分类并置 Status=error）。
	if err != nil {
		span.SetErrorType(providerErrorType(err))
	}
	genai.FinishChat(span, usage, finishReasons, err)
	genai.RecordChatMetrics(model, t.provider, duration.Seconds(), usage, ttft)
	genai.IncInferenceCalls(agentNameOf(opts))

	return resp, err
}

// Model 转发 inner 的模型名（nil 判空返回 ""）。
func (t *TracingEngine) Model() string {
	if t.inner == nil {
		return ""
	}
	return t.inner.Model()
}

// CloseIdleConnections 转发 inner（nil 判空）。
func (t *TracingEngine) CloseIdleConnections() {
	if t.inner != nil {
		t.inner.CloseIdleConnections()
	}
}

// chatUsageOf 把 Response 的 TokenUsage 翻成 genai.ChatUsage。
// Usage == nil → nil：不得写 0 值 usage 属性（0 会被后端当真实消耗进成本聚合）。
// 输入口径优先用 TotalInputTokens（含缓存命中部分，见 engine.go 的字段注释）。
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

// finishReasonsOf 收集响应里非空的 finish reason（空串含义是"不知道为什么停"，不写）。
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

// attachChatContent 按 telemetry.ContentModeValue()（默认 off）把这次 chat 调用的正文交给 genai 落进 span。
//
// 序列化留在 llm 侧：genai 不能 import internal/llm（会成环），它只收已序列化好的字符串
// 与两组扁平数组（prompt.N / completion.N 的 role+content）。
// 内容开关 off 或 span 不在记录态时**直接返回** —— 既保证 off 时不落任何正文（设计文档
// §11 内容泄露风险行），也不为不采的内容付 JSON 序列化与内存拷贝的代价
// （遥测整体 off 时 span 不记录，序列化出来也没人消费）。
//
// 序列化失败一律忽略（该部分留空 → genai 不写对应属性）：遥测失败不得影响业务。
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

// promptPairs 把输入消息摊成两个等长切片（prompt.N.role / .content 扁平键的取值，
// 键名常量见 genai/pin.go）：
// role 取 Role 原文（system / user / assistant / tool 照写 —— 按 GenAI 属性读的查看器
// 自己会跳过非 user/assistant），content 取消息正文。两个切片同长、下标一一对应，
// 于是 role 与 content 永远不会错位。
func promptPairs(messages []Message) (roles, contents []string) {
	for _, m := range messages {
		roles = append(roles, string(m.Role))
		contents = append(contents, m.Content)
	}
	return roles, contents
}

// completionPairs 是 promptPairs 的另一侧（completion.N.* 扁平键）：role 固定 assistant
// （这是模型回的那一侧）。Content 为空的 choice（只回了工具调用）照样占位，写不写由
// genai 那边按"空正文跳过"决定。
func completionPairs(resp *Response) (roles, contents []string) {
	for _, c := range choicesOf(resp) {
		roles = append(roles, string(RoleAssistant))
		contents = append(contents, c.Content)
	}
	return roles, contents
}

// jsonSliceString 把一个切片序列化成 JSON 字符串；空切片 / nil / 序列化失败都返回 ""
// （= 该部分不存在，与 genai.ChatContent 的空串语义对齐）。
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

// choicesOf 取响应里的 choices（resp 为 nil → nil）。
func choicesOf(resp *Response) []Choice {
	if resp == nil {
		return nil
	}
	return resp.Choices
}

// systemInstructionsOf 把 role == system 的消息内容拼成 system_instructions 属性值
// （多条以空行分隔，纯文本可读）；没有 system 消息 → ""（不写该属性）。
func systemInstructionsOf(messages []Message) string {
	var parts []string
	for _, m := range messages {
		if m.Role == RoleSystem && strings.TrimSpace(m.Content) != "" {
			parts = append(parts, m.Content)
		}
	}
	return strings.Join(parts, "\n\n")
}

// agentNameOf 取调用方声明的 Agent 名并归一化成受控枚举（空 → "unknown"）。
//
// 归一化走 genai.NormalizeAgentName（与 internal/agents 的 executorAgentName 同一个入口）：
// opts.AgentName 在子 Agent 路径上放的是**展示名**（"Coding-Agent"），只交给
// SanitizeAgentName 会被归成 "custom"，于是 inference_calls 指标上所有内建子 Agent 的
// LLM 轮次都被标成同一个 custom。
func agentNameOf(opts *CallOptions) string {
	if opts == nil || opts.AgentName == "" {
		return "unknown"
	}
	name, _ := genai.NormalizeAgentName(opts.AgentName)
	return name
}

// providerErrorType 把任意错误归一成低基数的 error.type 值（span 与 yagent.llm.retry.count
// 标签共用）：provider 结构化错误的 type 优先、空则 code；再退回 ctx 语义
// （timeout / canceled）；最后退到 Go 类型名。err 为 nil 返回 ""（不写该属性）。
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
