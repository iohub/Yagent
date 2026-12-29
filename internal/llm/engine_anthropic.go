package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"yagent/internal/config"
	"yagent/internal/telemetry/genai"
)

type anthropicRequest struct {
	Model       string             `json:"model"`
	MaxTokens   int                `json:"max_tokens"`
	Temperature float64            `json:"temperature,omitempty"`
	System      string             `json:"system,omitempty"`
	Messages    []anthropicMsg     `json:"messages"`
	Tools       []anthropicTool    `json:"tools,omitempty"`
	Thinking    *anthropicThinking `json:"thinking,omitempty"`
	Stream      bool               `json:"stream,omitempty"`
}

type anthropicMsg struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type anthropicContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	Data      string          `json:"data,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
}

type anthropicTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema"`
}

type anthropicThinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens"`
}

type anthropicResponse struct {
	ID         string                  `json:"id"`
	Type       string                  `json:"type"`
	Role       string                  `json:"role"`
	Content    []anthropicContentBlock `json:"content"`
	Model      string                  `json:"model"`
	StopReason string                  `json:"stop_reason"`
	Usage      anthropicUsage          `json:"usage"`
}

type anthropicUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
}

type anthropicAPIError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type anthropicErrorBody struct {
	Type  string            `json:"type"`
	Error anthropicAPIError `json:"error"`
}

// AnthropicEngine implements Engine using Anthropic's Messages API.
type AnthropicEngine struct {
	client          *http.Client
	streamClient    *http.Client
	transport       *http.Transport
	streamTransport *http.Transport
	baseURL         string
	apiKey          string
	model           string
	maxTokens       int
	temperature     float64 // provider 默认；<=0 表示不发，让服务端用自己的默认
	cfg             config.LLMConfig
	reasoningEffort string
}

// defaultAnthropicMaxTokens 只在 provider 没写 max_tokens 时兜底。
const defaultAnthropicMaxTokens = 8192

// NewAnthropicEngine creates a new AnthropicEngine from a provider configuration.
// 收整个 provider（与 NewOpenAIEngine 同理）：配置里新增的键才不会"写了没人读"。
func NewAnthropicEngine(provider *config.ProviderConfig, llmCfg config.LLMConfig) *AnthropicEngine {
	plainTransport := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		MaxIdleConns:          10,
		MaxIdleConnsPerHost:   5,
		IdleConnTimeout:       90 * time.Second,
		DisableKeepAlives:     false,
	}

	// 流式 / 非流式两个 transport：只有流式那份设 ResponseHeaderTimeout ——
	// 非流式的响应头要等整轮生成完才写，同一个字段在那边等于"整轮生成上限"。
	streamTransport := plainTransport.Clone()
	streamTransport.ResponseHeaderTimeout = resolveFirstByteTimeout(llmCfg)

	// 刻意**不设** http.Client.Timeout：它覆盖"发请求到读完响应体"的总时长，
	// 会把正常的长流（thinking 模型连续吐 token 几分钟）就地杀掉。

	maxTokens := provider.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultAnthropicMaxTokens
	}

	return &AnthropicEngine{
		client:          &http.Client{Transport: plainTransport},
		streamClient:    &http.Client{Transport: streamTransport},
		transport:       plainTransport,
		streamTransport: streamTransport,
		baseURL:         strings.TrimRight(provider.APIBaseURL, "/"),
		apiKey:          provider.APIKey,
		model:           provider.Model,
		maxTokens:       maxTokens,
		temperature:     provider.Temperature,
		cfg:             llmCfg,
		reasoningEffort: provider.ReasoningEffort,
	}
}

// Model returns the model name.
func (e *AnthropicEngine) Model() string { return e.model }

// CloseIdleConnections closes idle HTTP connections.
func (e *AnthropicEngine) CloseIdleConnections() {
	if e.transport != nil {
		e.transport.CloseIdleConnections()
	}
	if e.streamTransport != nil {
		e.streamTransport.CloseIdleConnections()
	}
}

// GenerateContent implements Engine.
func (e *AnthropicEngine) GenerateContent(ctx context.Context, messages []Message, tools []ToolDef, opts *CallOptions) (*Response, error) {
	// 与 OpenAI 引擎共用同一个进程级闸门：429 记在账号上，不是某个引擎指针上；等格子先于超时。
	release, err := acquireInFlight(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	// 超时优先级：全局运行时值（TUI 可动态改）> 构造期局部配置（全局值为 0 时回落 e.cfg.Timeout）。
	// ApplyCallTimeout 只在 ctx 还没有 deadline 时才套，调用方给的预算必须原样生效。
	timeout := e.cfg.Timeout
	if t := config.GlobalLLMTimeout(); t > 0 {
		timeout = t
	}
	ctx, cancel := ApplyCallTimeout(ctx, timeout)
	defer cancel()

	messages = NormalizeMessages(messages)

	req := e.buildRequestBody(messages, tools, opts)

	if opts != nil && opts.StreamHandler != nil {
		return e.streamGenerate(ctx, req, opts.StreamHandler, opts.OnToolArgsDelta)
	}

	return e.nonStreamGenerate(ctx, req)
}

func (e *AnthropicEngine) buildRequestBody(messages []Message, tools []ToolDef, opts *CallOptions) *anthropicRequest {
	var systemParts []string
	var anthropicMsgs []anthropicMsg

	for _, msg := range messages {
		switch msg.Role {
		case RoleSystem:
			systemParts = append(systemParts, msg.Content)

		case RoleUser:
			if msg.Content != "" {
				anthropicMsgs = append(anthropicMsgs, anthropicMsg{
					Role:    "user",
					Content: json.RawMessage(`"` + jsonEscape(msg.Content) + `"`),
				})
			}

		case RoleAssistant:
			var blocks []anthropicContentBlock
			if msg.Content != "" {
				blocks = append(blocks, anthropicContentBlock{Type: "text", Text: msg.Content})
			}
			if msg.Reasoning != "" {
				blocks = append(blocks, anthropicContentBlock{Type: "thinking", Thinking: msg.Reasoning})
			}
			for _, tc := range msg.ToolCalls {
				// 只读 tc，绝不回写 msg.ToolCalls 的元素（Message 是值拷贝、ToolCalls
				// 共享底层数组，原地改会同时污染 history/rollout 那一份）。
				var input map[string]any
				if err := json.Unmarshal([]byte(tc.Function.Arguments), &input); err != nil {
					input = map[string]any{"raw": tc.Function.Arguments}
				} else if !UsableToolArguments(tc.Function.Arguments) {
					// 解析成功却仍"不可用"的只有字面量 null：留下 nil map 会 marshal 成
					// "input": null，而 tool_use.input 必须是对象，一个空参数就让整次请求 400。
					input = map[string]any{}
				}
				inputRaw, _ := json.Marshal(input)
				blocks = append(blocks, anthropicContentBlock{
					Type:  "tool_use",
					ID:    tc.ID,
					Name:  tc.Function.Name,
					Input: inputRaw,
				})
			}

			if len(blocks) == 0 {
				anthropicMsgs = append(anthropicMsgs, anthropicMsg{Role: "assistant", Content: jsonMustMarshal("")})
			} else if len(blocks) == 1 && blocks[0].Type == "text" {
				anthropicMsgs = append(anthropicMsgs, anthropicMsg{Role: "assistant", Content: jsonMustMarshal(blocks[0].Text)})
			} else {
				raw, _ := json.Marshal(blocks)
				anthropicMsgs = append(anthropicMsgs, anthropicMsg{Role: "assistant", Content: raw})
			}

		case RoleTool:
			block := anthropicContentBlock{
				Type:      "tool_result",
				ToolUseID: msg.ToolCallID,
			}
			if msg.Content != "" {
				block.Content = json.RawMessage(`"` + jsonEscape(msg.Content) + `"`)
			}
			blocks := []anthropicContentBlock{block}
			raw, _ := json.Marshal(blocks)
			anthropicMsgs = append(anthropicMsgs, anthropicMsg{Role: "user", Content: raw})
		}
	}

	req := &anthropicRequest{
		Model:     e.model,
		MaxTokens: e.maxTokens,
		Messages:  anthropicMsgs,
	}

	if len(systemParts) > 0 {
		req.System = strings.Join(systemParts, "\n\n")
	}

	// provider 默认在前，单次调用覆盖在后。
	if e.temperature > 0 {
		req.Temperature = e.temperature
	}
	if opts != nil {
		if opts.MaxTokens > 0 {
			req.MaxTokens = opts.MaxTokens
		}
		if opts.Temperature > 0 {
			req.Temperature = opts.Temperature
		}
	}

	if len(tools) > 0 {
		req.Tools = make([]anthropicTool, 0, len(tools))
		for _, t := range tools {
			if t.Type == "function" {
				inputSchema := t.Function.Parameters
				if inputSchema == nil {
					inputSchema = map[string]any{"type": "object"}
				}
				req.Tools = append(req.Tools, anthropicTool{
					Name:        t.Function.Name,
					Description: t.Function.Description,
					InputSchema: inputSchema,
				})
			}
		}
	}

	effort := e.reasoningEffort
	if opts != nil && opts.ReasoningEffort != "" {
		effort = opts.ReasoningEffort
	}
	// budget==0 表示 effort 认不出来：provider 要求 budget_tokens ≥1024，
	// 发出 0 会让此后每次调用都 400，也不该连带把 temperature 钉成 1.0。
	if budget := reasoningEffortToBudget(effort); budget > 0 {
		if req.MaxTokens <= budget {
			req.MaxTokens = budget + 4096
		}
		req.Thinking = &anthropicThinking{
			Type:         "enabled",
			BudgetTokens: budget,
		}
		req.Temperature = 1.0 // required when thinking is enabled
	}

	return req
}

func reasoningEffortToBudget(effort string) int {
	switch strings.ToLower(effort) {
	case "low":
		return 1024
	case "medium":
		return 8192
	case "high":
		return 24576
	case "max":
		return 32000
	default:
		return 0
	}
}

func jsonMustMarshal(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

// jsonEscape escapes a string for use in JSON string context (removes surrounding quotes).
func jsonEscape(s string) string {
	b, _ := json.Marshal(s)
	if len(b) >= 2 {
		return string(b[1 : len(b)-1])
	}
	return s
}

func (e *AnthropicEngine) executeRequest(ctx context.Context, req *anthropicRequest) (*http.Response, error) {
	bodyBytes, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("anthropic marshal: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, "POST", e.baseURL+"/messages", bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("anthropic create request: %w", err)
	}

	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-api-key", e.apiKey)
	httpReq.Header.Set("anthropic-version", "2023-06-01")
	if req.Stream {
		httpReq.Header.Set("Accept", "text/event-stream")
	}
	if req.Thinking != nil {
		httpReq.Header.Set("anthropic-beta", "interleaved-thinking-2025-05-14")
	}

	// 流式走 streamClient：只有它的 transport 带 ResponseHeaderTimeout（首字节兜底）。
	client := e.client
	if req.Stream && e.streamClient != nil {
		client = e.streamClient
	}
	return client.Do(httpReq)
}

func (e *AnthropicEngine) nonStreamGenerate(ctx context.Context, req *anthropicRequest) (*Response, error) {
	req.Stream = false
	return e.retryRequest(ctx, req, false, nil, nil)
}

func (e *AnthropicEngine) streamGenerate(ctx context.Context, req *anthropicRequest, handler StreamHandler, onToolArgsDelta func(index int, deltaBytes int)) (*Response, error) {
	req.Stream = true
	return e.retryRequest(ctx, req, true, handler, onToolArgsDelta)
}

func (e *AnthropicEngine) retryRequest(ctx context.Context, req *anthropicRequest, isStream bool, handler StreamHandler, onToolArgsDelta func(index int, deltaBytes int)) (*Response, error) {
	maxRetries := e.cfg.MaxRetries
	if maxRetries <= 0 {
		maxRetries = 5
	}
	baseDelay := 10 * time.Second

	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("anthropic retry aborted: %w", ctx.Err())
		}

		if attempt > 0 {
			// 提示放在退避**之前**：退避从 10s 起跳，那段时间静默的重试在 UI 上与卡死无法区分。
			notifyStream(ctx, handler, retryNoticeText(attempt, maxRetries))

			delay := baseDelay * (1 << (attempt - 1))

			// 钳制退避时间：不超过 ctx 剩余预算，避免最后一次重试被 sleep 吞掉
			if deadline, ok := ctx.Deadline(); ok {
				if remain := time.Until(deadline); remain < delay {
					delay = remain
				}
			}
			if delay <= 0 {
				// 预算已耗尽，交给循环顶部的 ctx 检查终止重试
				continue
			}

			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, fmt.Errorf("anthropic retry aborted during backoff: %w", ctx.Err())
			case <-timer.C:
			}
		}

		// 真正要发出去的这一次是重试（attempt > 0）就计一次 yagent.llm.retry.count；
		// 触发它的是上一次失败的类型。放在退避之后：退避途中被 ctx 打断时不该算重试。
		if attempt > 0 {
			genai.IncLLMRetry("anthropic", providerErrorType(lastErr))
		}

		resp, retriable, err := e.attempt(ctx, req, isStream, handler, onToolArgsDelta)
		if err == nil {
			return resp, nil
		}
		if !retriable {
			return nil, err
		}
		lastErr = err
	}

	// 重试预算用尽的出口也计一次（拿到的是最后一次失败的类型）。
	genai.IncLLMRetry("anthropic", providerErrorType(lastErr))
	return nil, fmt.Errorf("anthropic max retries (%d) exceeded: %w", maxRetries, lastErr)
}

// attempt 执行一次完整尝试（发请求 + 解析响应）并套上单次尝试上限，total budget 仍在 ctx 上。
// 流内空闲看门狗判死返回不可重试错误：已等满一整个 idle 窗口，重试只是把同样的等待再来一遍。
func (e *AnthropicEngine) attempt(ctx context.Context, req *anthropicRequest, isStream bool, handler StreamHandler, onToolArgsDelta func(index int, deltaBytes int)) (*Response, bool, error) {
	attemptCtx, cancelAttempt := withAttemptTimeout(ctx, e.cfg.RetryAttemptTimeout)
	defer cancelAttempt()

	// 流内空闲看门狗必须建在**发请求之前**：它 cancel 的是本次尝试的 ctx，被阻塞的正是
	// 那次请求 body 的读。非流式没有"流内静默"，不挂看门狗。
	var wd *idleWatchdog
	if isStream {
		attemptCtx, wd = newIdleWatchdog(attemptCtx, resolveStreamIdleTimeout(e.cfg))
		defer wd.release()
	}

	httpResp, err := e.executeRequest(attemptCtx, req)
	if err != nil {
		return nil, isHTTPRetriableError(err), err
	}

	if httpResp.StatusCode != 200 {
		errResp := e.parseErrorResponse(httpResp)
		httpResp.Body.Close()
		return nil, isRetriableHTTPStatus(httpResp.StatusCode), errResp
	}

	var resp *Response
	if isStream {
		resp, err = e.parseStreamResponse(attemptCtx, httpResp.Body, handler, wd, onToolArgsDelta)
	} else {
		resp, err = e.parseNonStreamResponse(httpResp.Body)
	}
	httpResp.Body.Close()
	if err != nil {
		return nil, isHTTPRetriableError(err), err
	}
	return resp, false, nil
}

func (e *AnthropicEngine) parseNonStreamResponse(body io.Reader) (*Response, error) {
	var ar anthropicResponse
	if err := json.NewDecoder(body).Decode(&ar); err != nil {
		return nil, fmt.Errorf("anthropic decode response: %w", err)
	}
	return e.convertResponse(&ar)
}

func (e *AnthropicEngine) convertResponse(ar *anthropicResponse) (*Response, error) {
	if len(ar.Content) == 0 {
		return nil, fmt.Errorf("%w: anthropic sent no content blocks (stop_reason=%q)",
			ErrEmptyCompletion, ar.StopReason)
	}

	resp := &Response{
		Choices: []Choice{{FinishReason: normalizeFinishReason(ar.StopReason)}},
		Usage: &TokenUsage{
			PromptTokens:             int64(ar.Usage.InputTokens),
			CompletionTokens:         int64(ar.Usage.OutputTokens),
			TotalTokens:              int64(ar.Usage.InputTokens + ar.Usage.OutputTokens),
			CacheCreationInputTokens: int64(ar.Usage.CacheCreationInputTokens),
			CacheReadInputTokens:     int64(ar.Usage.CacheReadInputTokens),
			// Anthropic 的 input_tokens 不含 cache，TotalInputTokens = 三者之和
			TotalInputTokens: int64(ar.Usage.InputTokens + ar.Usage.CacheReadInputTokens + ar.Usage.CacheCreationInputTokens),
		},
	}

	choice := &resp.Choices[0]
	for _, block := range ar.Content {
		switch block.Type {
		case "text":
			choice.Content += block.Text
		case "tool_use":
			argsStr := string(block.Input)
			if argsStr == "" {
				argsStr = "{}"
			}
			choice.ToolCalls = append(choice.ToolCalls, ToolCall{
				ID:   block.ID,
				Type: "function",
				Function: FunctionCall{
					Name:      block.Name,
					Arguments: argsStr,
				},
			})
		case "thinking":
			choice.Reasoning += block.Thinking
		case "redacted_thinking":
			choice.Reasoning += "[redacted thinking]"
		}
	}

	if err := validateResponse(e.model, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// parseStreamResponse 解析 Anthropic SSE 流；wd 是本次尝试的空闲看门狗（可为 nil，nil 上空操作）。
// 每读到一行就续期 —— 看门狗只关心"有没有字节"，ping、空行都算活着。
func (e *AnthropicEngine) parseStreamResponse(ctx context.Context, body io.Reader, handler StreamHandler, wd *idleWatchdog, onToolArgsDelta func(index int, deltaBytes int)) (*Response, error) {
	scanner := bufio.NewScanner(body)
	// 1MB 上限：SSE 单行可能非常长（整段工具参数或网关压成一行），512KB 会触发
	// `bufio.Scanner: token too long`，表象只是"流莫名其妙断了"。
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	type streamToolCall struct {
		id        string
		name      string
		arguments strings.Builder
	}

	var (
		contentBuilder   strings.Builder
		reasoningBuilder strings.Builder
		toolCallByIndex  = make(map[int]*streamToolCall)
		currentEvent     string
		currentData      strings.Builder
		finalUsage       *TokenUsage
		// stop_reason 只出现在 message_delta 上（message_start 那份是 null）。
		finish FinishReason
	)

	for scanner.Scan() {
		line := scanner.Text()
		// 任意一行到账都算链路活着（event:/data:/空行/ping 都算字节，慢思考阶段只有 ping）。
		wd.touch()

		if strings.HasPrefix(line, "event: ") {
			currentEvent = strings.TrimPrefix(line, "event: ")
			currentData.Reset()
		} else if strings.HasPrefix(line, "data: ") {
			currentData.WriteString(strings.TrimPrefix(line, "data: "))
		} else if line == "" && currentEvent != "" {
			data := currentData.String()
			if data == "" {
				currentEvent = ""
				continue
			}

			switch currentEvent {
			case "ping":

			case "message_start":
				var evt struct {
					Message *anthropicResponse `json:"message"`
				}
				if json.Unmarshal([]byte(data), &evt) == nil && evt.Message != nil {
					if evt.Message.Usage.InputTokens > 0 {
						finalUsage = &TokenUsage{
							PromptTokens: int64(evt.Message.Usage.InputTokens),
						}
					}
				}

			case "content_block_start":
				var evt struct {
					Index        int                    `json:"index"`
					ContentBlock *anthropicContentBlock `json:"content_block"`
				}
				if json.Unmarshal([]byte(data), &evt) == nil && evt.ContentBlock != nil {
					idx := evt.Index
					cb := evt.ContentBlock
					switch cb.Type {
					case "text":
						contentBuilder.WriteString(cb.Text)
						if handler != nil && cb.Text != "" {
							// 契约与 OpenAI 侧一致：handler 返回 error 直接中止本次生成
							// 并把错误原样冒泡（steering.ErrInterrupt 靠这条放弃半截生成）。
							if herr := handler(ctx, []byte(cb.Text)); herr != nil {
								return nil, herr
							}
						}
					case "thinking":
						reasoningBuilder.WriteString(cb.Thinking)
					case "tool_use":
						if _, ok := toolCallByIndex[idx]; !ok {
							toolCallByIndex[idx] = &streamToolCall{
								id:   cb.ID,
								name: cb.Name,
							}
						}
					}
				}

			case "content_block_delta":
				var evt struct {
					Index int             `json:"index"`
					Delta json.RawMessage `json:"delta"`
				}
				if json.Unmarshal([]byte(data), &evt) != nil {
					break
				}

				var deltaType struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(evt.Delta, &deltaType) != nil {
					break
				}

				switch deltaType.Type {
				case "text_delta":
					var d struct {
						Text string `json:"text"`
					}
					if json.Unmarshal(evt.Delta, &d) == nil {
						contentBuilder.WriteString(d.Text)
						if handler != nil && d.Text != "" {
							if herr := handler(ctx, []byte(d.Text)); herr != nil {
								return nil, herr
							}
						}
					}
				case "thinking_delta":
					var d struct {
						Thinking string `json:"thinking"`
					}
					if json.Unmarshal(evt.Delta, &d) == nil {
						reasoningBuilder.WriteString(d.Thinking)
					}
				case "input_json_delta":
					var d struct {
						PartialJSON string `json:"partial_json"`
					}
					if json.Unmarshal(evt.Delta, &d) == nil {
						idx := evt.Index
						if _, ok := toolCallByIndex[idx]; !ok {
							toolCallByIndex[idx] = &streamToolCall{}
						}
						toolCallByIndex[idx].arguments.WriteString(d.PartialJSON)
						// 参数分片不进 StreamHandler（那里只有正文）：生成长参数期间上层
						// 唯一的动静就是这条回调。块索引按实际 idx 传，见下方"不保证从 0 连续"。
						if onToolArgsDelta != nil && len(d.PartialJSON) > 0 {
							onToolArgsDelta(idx, len(d.PartialJSON))
						}
					}
				}

			case "message_delta":
				var evt struct {
					Delta struct {
						StopReason   string `json:"stop_reason"`
						StopSequence string `json:"stop_sequence"`
					} `json:"delta"`
					Usage *anthropicUsage `json:"usage"`
				}
				if json.Unmarshal([]byte(data), &evt) == nil {
					if evt.Delta.StopReason != "" {
						finish = normalizeFinishReason(evt.Delta.StopReason)
					}
					if evt.Usage != nil {
						promptTokens := int64(0)
						if finalUsage != nil {
							promptTokens = finalUsage.PromptTokens
						}
						finalUsage = &TokenUsage{
							PromptTokens:     promptTokens,
							CompletionTokens: int64(evt.Usage.OutputTokens),
							TotalTokens:      promptTokens + int64(evt.Usage.OutputTokens),
						}
						if evt.Usage.CacheReadInputTokens > 0 {
							finalUsage.CacheReadInputTokens = int64(evt.Usage.CacheReadInputTokens)
						}
						if evt.Usage.CacheCreationInputTokens > 0 {
							finalUsage.CacheCreationInputTokens = int64(evt.Usage.CacheCreationInputTokens)
						}
						// Anthropic 的 input_tokens 不含 cache，TotalInputTokens = 三者之和
						finalUsage.TotalInputTokens = promptTokens + finalUsage.CacheReadInputTokens + finalUsage.CacheCreationInputTokens
					}
				}

			case "content_block_stop", "message_stop":

			default:
			}

			currentEvent = ""
			currentData.Reset()
		}
	}

	if err := scanner.Err(); err != nil {
		// 看门狗判死优先：取消子 ctx 让这个读返回，scanner.Err() 报的只是"我们自己的取消"。
		if stalled := wd.err(); stalled != nil {
			return nil, stalled
		}
		return nil, fmt.Errorf("anthropic stream scan: %w", err)
	}

	// 按块索引排序而非"从 0 连续递增"：toolCallByIndex 只收 tool_use，块索引里混着
	// text/thinking，连续性遍历会在 index 0 就 break 把工具整批丢掉。
	indexes := make([]int, 0, len(toolCallByIndex))
	for i := range toolCallByIndex {
		indexes = append(indexes, i)
	}
	sort.Ints(indexes)

	var toolCalls []ToolCall
	for _, i := range indexes {
		tc := toolCallByIndex[i]
		args := tc.arguments.String()
		if args == "" {
			args = "{}"
		}
		toolCalls = append(toolCalls, ToolCall{
			ID:   tc.id,
			Type: "function",
			Function: FunctionCall{
				Name:      tc.name,
				Arguments: args,
			},
		})
	}

	if finalUsage == nil {
		finalUsage = &TokenUsage{}
	}

	resp := &Response{
		Choices: []Choice{{
			Content:      contentBuilder.String(),
			Reasoning:    reasoningBuilder.String(),
			ToolCalls:    toolCalls,
			FinishReason: finish,
		}},
		Usage: finalUsage,
	}
	// 什么都没产出的流不是"空回答"：循环会把空白 assistant 轮读成一次成功的收尾。
	choice := resp.Choices[0]
	if choice.Content == "" && choice.Reasoning == "" && len(choice.ToolCalls) == 0 {
		return nil, fmt.Errorf("%w: anthropic stream ended with stop_reason=%q", ErrEmptyCompletion, finish)
	}
	if err := validateResponse(e.model, resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// parseErrorResponse 把非 200 响应转成结构化错误（ProviderHTTPError）：状态码与
// error.type/message 必须留给上层 —— Director 的"上下文超长兜底"靠
// IsContextLengthExceeded 判定，只看拼出来的字符串会把普通 400 一起认成超长。
// Error() 的文案与改动前逐字一致。
func (e *AnthropicEngine) parseErrorResponse(resp *http.Response) error {
	body, _ := io.ReadAll(resp.Body)
	var errBody anthropicErrorBody
	if json.Unmarshal(body, &errBody) == nil && errBody.Error.Message != "" {
		return &ProviderHTTPError{
			Provider:   "anthropic",
			StatusCode: resp.StatusCode,
			Type:       errBody.Error.Type,
			Message:    errBody.Error.Message,
		}
	}
	return &ProviderHTTPError{Provider: "anthropic", StatusCode: resp.StatusCode, Raw: string(body)}
}

func isRetriableHTTPStatus(statusCode int) bool {
	return statusCode == 429 || (statusCode >= 500 && statusCode < 600)
}

// 复用统一的瞬时网络错误分类（connection reset/refused、EOF、GOAWAY 等）。
func isHTTPRetriableError(err error) bool {
	return isTransientNetworkError(err)
}
