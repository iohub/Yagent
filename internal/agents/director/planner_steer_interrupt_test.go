// planner_steer_interrupt_test.go — "生成途中收到 steering 就中断本次生成"的 Director 侧闸门。
//
// 上一批的注入点在 step 边界：模型一次生成可能几十秒，用户在这段时间里插的转向指令要
// 等这一整段说完才生效。这里钉住新的行为：流式回调看到邮箱里有游标之后的新指令就返回
// steering.ErrInterrupt，引擎据此放弃本次生成；主循环不重试、不记熔断失败，回到顶部
// 先注入再重调。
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

// streamInterruptLLM 模拟"生成途中用户插了 steering"：在指定的那次调用里照引擎的样子
// 把 chunk 交给 opts.StreamHandler，中途往邮箱投一条指令，再看下一个 chunk 的回调是不是
// 拿到 steering.ErrInterrupt；回调一报错就按 OpenAI / Anthropic 两侧的行为 return nil, err
// （放弃本次生成，没有半截 Response）。
//
// 它也顺手钉住"StreamHandler 无条件赋值"：publisher 为 nil 时回调同样必须在。
type streamInterruptLLM struct {
	*fakePlannerLLM
	mb     *steering.Mailbox
	postAt map[int]string // 调用序号（1-indexed）→ 投进去的 steering 文案
	// requests 自己记一份（含被打断那次）：内嵌的 fakePlannerLLM 只在真正回放脚本时才
	// 记请求，被打断的那次不会走到它那里 —— 少了它，"第 1 次请求"的断言就整体错位。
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

// TestPlannerInterruptsGenerationOnSteering 主路径：第 1 次生成途中被 steering 打断 →
// 不重试、不记熔断失败、发 ai_stream_discard（不是 ai_stream_end）→ 回到循环顶部注入
// 之后重新调 LLM（第 2 次请求里能看到 steering 文案），最终正常收尾。
func TestPlannerInterruptsGenerationOnSteering(t *testing.T) {
	mb := steering.NewMailbox()
	eng := &streamInterruptLLM{
		fakePlannerLLM: &fakePlannerLLM{steps: []fakeLLMStep{
			// 被打断那次之后的脚本：先委派（把 HasDelegated 置起来），再收尾。
			{resp: toolCallResp("call-1", "delegate_sub_agent", `{"agent":"coder","task":"do it"}`)},
			{resp: textResp("FINAL_ANSWER")},
		}},
		mb:     mb,
		postAt: map[int]string{1: steerTestText},
	}
	tools := &fakePlannerTools{state: newState(false), results: map[string]string{"delegate_sub_agent": "DELEGATED_OK"}}
	pub := &fakePlannerPublisher{}

	p := newTestPlanner(6, tools.state, eng, tools, pub, thinklink.NewStore(0))
	// 配上重试次数：被 steering 打断**不许**走重试（否则同一步会白调一次 LLM）。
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

	// 3 次调用 = 被打断的那次 + 委派 + 收尾。多出来就是"被打断还重试了"。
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
	// 被放弃的那半段生成绝不能进上下文（刻意留下的可辨认 chunk，见 streamInterruptLLM）。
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

	// 熔断器不被转向推开：一次插话不是失败。
	if n := p.cfg.Recovery.ConsecutiveLLMFailures(); n != 0 {
		t.Errorf("连续 LLM 失败计数 = %d, want 0（转向不是失败）", n)
	}

	// 事件：被打断的那次发 discard，不发 end —— start 3 次、end 2 次、discard 1 次。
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

// TestPlannerSteerInterruptWithoutPublisher 钉住"StreamHandler 无条件赋值"：
// publisher 为 nil（单测 / 非交互路径）时中断判据同样要能生效 —— 它看的是邮箱，
// 不是事件发布。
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

// TestPlannerSteerStreamHandlerNilMailbox 钉住"没有邮箱时退化成原样行为"：
// 流式回调照旧返回 nil（不中断），未被实行的那条路径不会因为 nil 邮箱 panic。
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
