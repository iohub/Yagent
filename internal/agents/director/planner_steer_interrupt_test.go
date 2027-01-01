package director

import (
	"context"
	"errors"
	"strings"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/steering"
	"yagent/internal/thinklink"
)

type streamInterruptLLM struct {
	*fakePlannerLLM
	mb     *steering.Mailbox
	postAt map[int]string

	requests   [][]llm.Message
	handlerErr error
	sawHandler bool
}

func (e *streamInterruptLLM) GenerateContent(ctx context.Context, messages []llm.Message, defs []llm.ToolDef, opts *llm.CallOptions) (*llm.Response, error) {
	e.requests = append(e.requests, cloneMessages(messages))
	if opts == nil || opts.StreamHandler == nil {
		return nil, errors.New("opts.StreamHandler 为 nil（必须无条件赋值，publisher 为 nil 时也要能中断）")
	}
	e.sawHandler = true
	if text, ok := e.postAt[len(e.requests)]; ok {
		if err := opts.StreamHandler(ctx, []byte("PARTIAL_ANSWER")); err != nil {
			return nil, err
		}
		if _, err := e.mb.Post(text, "tui"); err != nil {
			return nil, err
		}
		err := opts.StreamHandler(ctx, []byte("_TO_BE_DISCARDED"))
		e.handlerErr = err
		if err == nil {
			return nil, errors.New("投递 steering 之后 StreamHandler 仍然返回 nil（没有中断生成）")
		}
		return nil, err
	}
	return e.fakePlannerLLM.GenerateContent(ctx, messages, defs, opts)
}

func TestPlannerInterruptsGenerationOnSteering(t *testing.T) {
	mb := steering.NewMailbox()
	eng := &streamInterruptLLM{
		fakePlannerLLM: &fakePlannerLLM{steps: []fakeLLMStep{
			{resp: toolCallResp("call-1", "delegate_sub_agent", `{"agent":"coder","task":"do it"}`)},
			{resp: textResp("FINAL_ANSWER")},
		}},
		mb:     mb,
		postAt: map[int]string{1: steerTestText},
	}
	tools := &fakePlannerTools{state: newState(false), results: map[string]string{"delegate_sub_agent": "DELEGATED_OK"}}
	pub := &fakePlannerPublisher{}

	p := newTestPlanner(6, tools.state, eng, tools, pub, thinklink.NewStore(0))
	p.cfg.Recovery = NewRecoveryHandler(RecoveryConfig{LLMRetries: 3})

	res, err := p.Run(steering.WithMailbox(context.Background(), mb), PlanInput{Input: "STEER_INTERRUPT_TASK"})

	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if !eng.sawHandler {
		t.Fatal("GenerateContent 没拿到 StreamHandler：中断判据挂不上去")
	}
	if !errors.Is(eng.handlerErr, steering.ErrInterrupt) {
		t.Fatalf("投递 steering 之后 StreamHandler 返回 %v, want steering.ErrInterrupt", eng.handlerErr)
	}
	if res.Text != "FINAL_ANSWER" || res.StopReason != "plain_text" {
		t.Errorf("result = %+v, want plain_text / FINAL_ANSWER", res)
	}

	if len(eng.requests) != 3 {
		t.Fatalf("LLM calls = %d, want 3（被打断那次不许重试）", len(eng.requests))
	}
	if got := userContentsAt(t, eng.requests, 1); hasContentWith(got, steerTestText) {
		t.Errorf("第 1 次请求不该含 steering（投递发生在这次调用内部）：%v", got)
	}
	got := userContentsAt(t, eng.requests, 2)
	if !hasContentWith(got, steerTestText) || !hasContentWith(got, "USER STEERING") {
		t.Errorf("被打断后的第 2 次请求没有 steering 注入：%v", got)
	}
	if n := countContentWith(got, "USER STEERING"); n != 1 {
		t.Errorf("第 2 次请求里 steering 条数 = %d, want 1（游标只推进一次）", n)
	}
	for _, req := range eng.requests {
		for _, m := range req {
			if strings.Contains(m.Content, "PARTIAL_ANSWER") {
				t.Errorf("被放弃的生成内容漏进了下一次请求: %q", m.Content)
			}
		}
	}
	if n := countEvents(pub, "steer_injected"); n != 1 {
		t.Errorf("steer_injected 事件数 = %d, want 1；events = %v", n, pub.events)
	}

	if n := p.cfg.Recovery.ConsecutiveLLMFailures(); n != 0 {
		t.Errorf("连续 LLM 失败计数 = %d, want 0（转向不是失败）", n)
	}

	if n := countEvents(pub, "ai_stream_discard"); n != 1 {
		t.Errorf("ai_stream_discard 事件数 = %d, want 1；events = %v", n, pub.events)
	}
	if n := countEvents(pub, "ai_stream_start"); n != 3 {
		t.Errorf("ai_stream_start 事件数 = %d, want 3；events = %v", n, pub.events)
	}
	if n := countEvents(pub, "ai_stream_end"); n != 2 {
		t.Errorf("ai_stream_end 事件数 = %d, want 2（被打断那次不许发 end）；events = %v", n, pub.events)
	}
}

func TestPlannerSteerInterruptWithoutPublisher(t *testing.T) {
	mb := steering.NewMailbox()
	eng := &streamInterruptLLM{
		fakePlannerLLM: &fakePlannerLLM{steps: []fakeLLMStep{
			{resp: toolCallResp("call-1", "delegate_sub_agent", `{"agent":"coder","task":"do it"}`)},
			{resp: textResp("FINAL_ANSWER")},
		}},
		mb:     mb,
		postAt: map[int]string{1: steerTestText},
	}
	tools := &fakePlannerTools{state: newState(false), results: map[string]string{"delegate_sub_agent": "DELEGATED_OK"}}
	p := newTestPlanner(6, tools.state, eng, tools, nil, thinklink.NewStore(0))

	res, err := p.Run(steering.WithMailbox(context.Background(), mb), PlanInput{Input: "STEER_NO_PUB_TASK"})

	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if !eng.sawHandler {
		t.Fatal("publisher 为 nil 时 StreamHandler 被跳过了（必须无条件赋值）")
	}
	if res.Text != "FINAL_ANSWER" {
		t.Errorf("Text = %q, want FINAL_ANSWER", res.Text)
	}
	if got := userContentsAt(t, eng.requests, 2); !hasContentWith(got, steerTestText) {
		t.Errorf("被打断后的第 2 次请求没有 steering 注入：%v", got)
	}
}

func TestPlannerSteerStreamHandlerNilMailbox(t *testing.T) {
	p := newTestPlanner(1, newState(false), &fakePlannerLLM{}, &fakePlannerTools{}, nil, nil)
	step := &plannerStep{ctx: context.Background()}
	h := p.steerStreamHandler(step)
	if h == nil {
		t.Fatal("没有邮箱时 StreamHandler 也是非 nil 的（否则引擎不流式、也中断不了）")
	}
	if err := h(context.Background(), []byte("chunk")); err != nil {
		t.Errorf("空邮箱下 StreamHandler 返回 %v, want nil", err)
	}
}
