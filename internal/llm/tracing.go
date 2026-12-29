package llm

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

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
