package agents

// executor_steer_interrupt_test.go — "生成途中收到 steering 就中断本次生成"的子 Agent 侧闸门。
//
// 上一批的注入点在 step 边界：子 Agent 一次生成可能几十秒（长回答 / 长思考），而委派期间
// Director 正卡在 delegate_* 那次工具调用里，它的 step 边界不会到来 —— 用户插的转向指令
// 要等这一整段说完才生效。这里钉住新的行为：流式回调看到邮箱里有游标之后的新指令就返回
// steering.ErrInterrupt，引擎据此放弃本次生成；循环不重试、不记 stopKind / checkpoint，
// 回到外层顶部先注入再重调。

import (
	"context"
	"errors"
	"strings"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/steering"
)

// streamInterruptExecutorLLM 在指定的那次 GenerateContent 里照引擎的样子把 chunk 交给
// opts.StreamHandler，中途往邮箱投一条指令，再看下一个 chunk 的回调是不是拿到
// steering.ErrInterrupt；回调一报错就 return nil, err（放弃本次生成，没有半截 Response）。
//
// 它也顺手钉住"StreamHandler 无条件赋值"：publisher 为 nil 时回调同样必须在。
type streamInterruptExecutorLLM struct {
	responses  []*llm.Response
	calls      [][]llm.Message
	mb         *steering.Mailbox
	postAt     map[int]string // 调用序号（1-indexed）→ 投进去的 steering 文案
	respIdx    int
	handlerErr error
	sawHandler bool
}

func (m *streamInterruptExecutorLLM) GenerateContent(ctx context.Context, messages []llm.Message, _ []llm.ToolDef, opts *llm.CallOptions) (*llm.Response, error) {
	m.calls = append(m.calls, append([]llm.Message(nil), messages...))
	if opts == nil || opts.StreamHandler == nil {
		return nil, errors.New("opts.StreamHandler 为 nil（必须无条件赋值，publisher 为 nil 时也要能中断）")
	}
	m.sawHandler = true
	if text, ok := m.postAt[len(m.calls)]; ok {
		if err := opts.StreamHandler(ctx, []byte("PARTIAL")); err != nil {
			return nil, err
		}
		if _, err := m.mb.Post(text, "tui"); err != nil {
			return nil, err
		}
		err := opts.StreamHandler(ctx, []byte("_TO_BE_DISCARDED"))
		m.handlerErr = err
		if err == nil {
			return nil, errors.New("投递 steering 之后 StreamHandler 仍然返回 nil（没有中断生成）")
		}
		return nil, err
	}
	if m.respIdx >= len(m.responses) {
		return nil, errors.New("streamInterruptExecutorLLM: 脚本响应已用尽")
	}
	resp := m.responses[m.respIdx]
	m.respIdx++
	return resp, nil
}

func (m *streamInterruptExecutorLLM) Model() string         { return "steer-interrupt" }
func (m *streamInterruptExecutorLLM) CloseIdleConnections() {}

func countSpyEvents(pub *spyPublisher, evType string) int {
	n := 0
	for _, e := range pub.snapshot() {
		if e.evType == evType {
			n++
		}
	}
	return n
}

// TestRunAgentLoopInterruptsGenerationOnSteering 主路径：第 1 次生成途中被 steering 打断 →
// 不重试（StepRetries=2 也不许用掉）、不记 stopKind、发 ai_stream_discard（不发
// ai_stream_end）→ 回到外层顶部注入后重调，第 2 次调用正常收尾。
func TestRunAgentLoopInterruptsGenerationOnSteering(t *testing.T) {
	mb := steering.NewMailbox()
	ctx := steering.WithMailbox(context.Background(), mb)
	const steerText = "改用另一种做法，别动 internal/"

	mock := &streamInterruptExecutorLLM{
		responses: []*llm.Response{newTextResponse("FINAL_ANSWER")},
		mb:        mb,
		postAt:    map[int]string{1: steerText},
	}
	publisher := &spyPublisher{}

	cfg := ExecutorConfig{
		SystemPrompt: "You are a test agent.",
		UserInput:    "先做第一步",
		LLM:          mock,
		MaxSteps:     4,
		StepRetries:  2, // 被打断不许重试：重试一次这里就会多出第 2 次调用的内容错位
		AgentName:    "steer-interrupt-test",
		Publisher:    publisher,
	}
	res, err := RunAgentLoop(ctx, cfg)
	if err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}
	if !mock.sawHandler {
		t.Fatal("GenerateContent 没拿到 StreamHandler：中断判据挂不上去")
	}
	if !errors.Is(mock.handlerErr, steering.ErrInterrupt) {
		t.Fatalf("投递 steering 之后 StreamHandler 返回 %v, want steering.ErrInterrupt", mock.handlerErr)
	}
	if res.Text != "FINAL_ANSWER" {
		t.Errorf("Text = %q, want FINAL_ANSWER", res.Text)
	}
	// 中断不是终止：stopKind 必须是正常的纯文本收尾，而不是 error/cancel。
	if res.StopKind != StopKindPlainTextReply {
		t.Errorf("StopKind = %q, want %q（中断不是终止）", res.StopKind, StopKindPlainTextReply)
	}

	// 2 次调用 = 被打断的那次 + 注入后重调。多出来就是"被打断还重试了"。
	if len(mock.calls) != 2 {
		t.Fatalf("LLM 调用次数 = %d, want 2（被打断那次不许重试）", len(mock.calls))
	}
	if got := steeringMessages(mock.calls[0]); len(got) != 0 {
		t.Errorf("第 1 次调用不该含 steering（投递发生在这次调用内部）: %+v", got)
	}
	injected := steeringMessages(mock.calls[1])
	if len(injected) != 1 || !strings.Contains(injected[0].Content, steerText) {
		t.Fatalf("第 2 次调用的 steering 消息 = %+v, want 恰好 1 条且含原文", injected)
	}
	if len(steeringMessages(res.History)) != 1 {
		t.Errorf("history 里 steering 消息数 = %d, want 1（history 是交付与 handoff 的取值来源）",
			len(steeringMessages(res.History)))
	}
	// 被放弃的那半段生成绝不能进上下文（刻意留下的可辨认 chunk，见 streamInterruptExecutorLLM）。
	for _, call := range mock.calls {
		for _, m := range call {
			if strings.Contains(m.Content, "PARTIAL") {
				t.Errorf("被放弃的生成内容漏进了 messages: %q", m.Content)
			}
		}
	}

	// 事件：被打断的那次发 discard、不发 end；start/end/discard 的数要对得上。
	if n := countSpyEvents(publisher, "ai_stream_discard"); n != 1 {
		t.Errorf("ai_stream_discard 事件数 = %d, want 1", n)
	}
	if n := countSpyEvents(publisher, "ai_stream_start"); n != 2 {
		t.Errorf("ai_stream_start 事件数 = %d, want 2", n)
	}
	if n := countSpyEvents(publisher, "ai_stream_end"); n != 1 {
		t.Errorf("ai_stream_end 事件数 = %d, want 1（被打断那次不许发 end）", n)
	}
	// llm_call_start 那行靠 llm_call_end 收尾：漏一条就是 TUI 里永远转圈。
	if n := countSpyEvents(publisher, "llm_call_end"); n != 2 {
		t.Errorf("llm_call_end 事件数 = %d, want 2", n)
	}
}

// TestRunAgentLoopSteerInterruptWithoutPublisher 钉住"StreamHandler 无条件赋值"：
// publisher 为 nil 时中断判据同样要生效（它看的是邮箱，不是事件发布）。
func TestRunAgentLoopSteerInterruptWithoutPublisher(t *testing.T) {
	mb := steering.NewMailbox()
	ctx := steering.WithMailbox(context.Background(), mb)
	const steerText = "换个方向"

	mock := &streamInterruptExecutorLLM{
		responses: []*llm.Response{newTextResponse("DONE")},
		mb:        mb,
		postAt:    map[int]string{1: steerText},
	}
	cfg := ExecutorConfig{
		SystemPrompt: "You are a test agent.",
		UserInput:    "开始",
		LLM:          mock,
		MaxSteps:     3,
		AgentName:    "steer-no-pub",
	}
	res, err := RunAgentLoop(ctx, cfg)
	if err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}
	if !mock.sawHandler {
		t.Fatal("publisher 为 nil 时 StreamHandler 被跳过了（必须无条件赋值）")
	}
	if res.Text != "DONE" {
		t.Errorf("Text = %q, want DONE", res.Text)
	}
	if len(mock.calls) != 2 {
		t.Fatalf("LLM 调用次数 = %d, want 2", len(mock.calls))
	}
	if got := steeringMessages(mock.calls[1]); len(got) != 1 {
		t.Errorf("第 2 次调用的 steering 消息数 = %d, want 1", len(got))
	}
}

// TestAgentSteeringStreamHandlerNilMailbox 钉住"没有邮箱时退化成原样行为"：
// 流式回调照旧返回 nil（不中断），nil 邮箱不会 panic。
func TestAgentSteeringStreamHandlerNilMailbox(t *testing.T) {
	var messages, history []llm.Message
	s := newAgentSteering(context.Background(), &ExecutorConfig{AgentName: "a"}, &messages, &history, nil)
	h := s.streamHandler()
	if h == nil {
		t.Fatal("StreamHandler 必须是可用的回调（没有邮箱时也要挂着）")
	}
	if err := h(context.Background(), []byte("chunk")); err != nil {
		t.Errorf("空邮箱下 StreamHandler 返回 %v, want nil", err)
	}
	var nilSteer *agentSteering
	if h := nilSteer.streamHandler(); h != nil {
		t.Error("nil 接收者应返回 nil 回调（由引擎忽略），而不是 panic")
	}
}
