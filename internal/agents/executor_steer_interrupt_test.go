package agents

//

import (
	"context"
	"errors"
	"strings"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/steering"
)

type streamInterruptExecutorLLM struct {
	responses []*llm.Response
	calls     [][]llm.Message
	mb        *steering.Mailbox
	postAt    map[int]string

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
		StepRetries:  2,

		AgentName: "steer-interrupt-test",
		Publisher: publisher,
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
	if res.StopKind != StopKindPlainTextReply {
		t.Errorf("StopKind = %q, want %q（中断不是终止）", res.StopKind, StopKindPlainTextReply)
	}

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
	for _, call := range mock.calls {
		for _, m := range call {
			if strings.Contains(m.Content, "PARTIAL") {
				t.Errorf("被放弃的生成内容漏进了 messages: %q", m.Content)
			}
		}
	}

	if n := countSpyEvents(publisher, "ai_stream_discard"); n != 1 {
		t.Errorf("ai_stream_discard 事件数 = %d, want 1", n)
	}
	if n := countSpyEvents(publisher, "ai_stream_start"); n != 2 {
		t.Errorf("ai_stream_start 事件数 = %d, want 2", n)
	}
	if n := countSpyEvents(publisher, "ai_stream_end"); n != 1 {
		t.Errorf("ai_stream_end 事件数 = %d, want 1（被打断那次不许发 end）", n)
	}
	if n := countSpyEvents(publisher, "llm_call_end"); n != 2 {
		t.Errorf("llm_call_end 事件数 = %d, want 2", n)
	}
}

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
