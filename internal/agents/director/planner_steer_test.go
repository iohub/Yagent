package director

import (
	"context"
	"strings"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/steering"
	"yagent/internal/thinklink"
)

const steerTestText = "use port 8080 instead"

type steeringPlannerLLM struct {
	*fakePlannerLLM
	mb     *steering.Mailbox
	postAt map[int]string
	calls  int
}

func (e *steeringPlannerLLM) GenerateContent(ctx context.Context, messages []llm.Message, toolDefs []llm.ToolDef, opts *llm.CallOptions) (*llm.Response, error) {
	e.calls++
	if text, ok := e.postAt[e.calls]; ok {
		if _, err := e.mb.Post(text, "tui"); err != nil {
			return nil, err
		}
	}
	return e.fakePlannerLLM.GenerateContent(ctx, messages, toolDefs, opts)
}

func hasContentWith(contents []string, substr string) bool {
	for _, c := range contents {
		if strings.Contains(c, substr) {
			return true
		}
	}
	return false
}

func TestPlannerInjectsSteeringAtStepBoundary(t *testing.T) {
	mb := steering.NewMailbox()
	eng := &steeringPlannerLLM{
		fakePlannerLLM: &fakePlannerLLM{steps: []fakeLLMStep{
			{resp: toolCallResp("call-1", "delegate_sub_agent", `{"agent":"coder","task":"do it"}`)},
			{resp: textResp("FINAL_ANSWER")},
		}},
		mb:     mb,
		postAt: map[int]string{1: steerTestText},
	}
	tools := &fakePlannerTools{state: newState(false), results: map[string]string{"delegate_sub_agent": "DELEGATED_OK"}}
	state := tools.state
	pub := &fakePlannerPublisher{}
	journal := thinklink.NewStore(0)
	mem := memory.NewConversationMemory(300)
	p := newTestPlanner(5, state, eng, tools, pub, journal)

	res, err := p.Run(steering.WithMailbox(context.Background(), mb),
		PlanInput{Input: "STEER_BOUNDARY_TASK", Mem: mem})

	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if res.Text != "FINAL_ANSWER" || res.StopReason != "plain_text" {
		t.Errorf("result = %+v, want plain_text / FINAL_ANSWER", res)
	}
	if len(eng.requests) != 2 {
		t.Fatalf("LLM calls = %d, want 2", len(eng.requests))
	}
	if got := userContentsAt(t, eng.requests, 1); hasContentWith(got, steerTestText) {
		t.Errorf("第 1 次请求不该含 steering：%v", got)
	}
	got := userContentsAt(t, eng.requests, 2)
	if !hasContentWith(got, steerTestText) {
		t.Errorf("第 2 次请求的 user 消息里没有 steering：%v", got)
	}
	if !hasContentWith(got, "USER STEERING") {
		t.Errorf("注入的 user 消息没有 steering 文案前缀：%v", got)
	}
	for _, m := range mem.Snapshot() {
		if strings.Contains(m.Content, steerTestText) || strings.Contains(m.Content, "USER STEERING") {
			t.Errorf("ConversationMemory 里出现了 steering（必须只进 messages）：%q", m.Content)
		}
	}
	if n := countContentWith(got, "USER STEERING"); n != 1 {
		t.Errorf("第 2 次请求里 steering 条数 = %d, want 1", n)
	}
	if !pub.hasEvent("steer_injected") {
		t.Errorf("没有发布 steer_injected 事件；events = %v", pub.events)
	}
}

func TestPlannerInjectsSteeringBeforeFinishing(t *testing.T) {
	mb := steering.NewMailbox()
	eng := &steeringPlannerLLM{
		fakePlannerLLM: &fakePlannerLLM{steps: []fakeLLMStep{
			{resp: toolCallResp("call-1", "delegate_sub_agent", `{"agent":"coder","task":"do it"}`)},
			{resp: textResp("PREMATURE_ANSWER")},
			{resp: textResp("CORRECTED_ANSWER")},
		}},
		mb:     mb,
		postAt: map[int]string{2: steerTestText},
	}
	tools := &fakePlannerTools{state: newState(false), results: map[string]string{"delegate_sub_agent": "DELEGATED_OK"}}
	pub := &fakePlannerPublisher{}
	p := newTestPlanner(5, tools.state, eng, tools, pub, thinklink.NewStore(0))

	res, err := p.Run(steering.WithMailbox(context.Background(), mb), PlanInput{Input: "STEER_FINISH_TASK"})

	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if res.Text != "CORRECTED_ANSWER" {
		t.Errorf("Text = %q, want %q（转向指令必须拦住 PREMATURE_ANSWER 那次收尾）", res.Text, "CORRECTED_ANSWER")
	}
	if res.StopReason != "plain_text" {
		t.Errorf("StopReason = %q, want plain_text", res.StopReason)
	}
	if len(eng.requests) != 3 {
		t.Fatalf("LLM calls = %d, want 3（被拦下的收尾之后必须再调一次）", len(eng.requests))
	}
	if got := userContentsAt(t, eng.requests, 2); hasContentWith(got, steerTestText) {
		t.Errorf("第 2 次请求不该含 steering（投递发生在这次调用内部）：%v", got)
	}
	if got := userContentsAt(t, eng.requests, 3); !hasContentWith(got, steerTestText) {
		t.Errorf("第 3 次请求的 user 消息里没有 steering：%v", got)
	}
	if count := countEvents(pub, "steer_injected"); count != 1 {
		t.Errorf("steer_injected 事件数 = %d, want 1；events = %v", count, pub.events)
	}
}

func TestPlannerPlainTextExitWithoutSteering(t *testing.T) {
	mb := steering.NewMailbox()

	eng := &steeringPlannerLLM{
		fakePlannerLLM: &fakePlannerLLM{steps: []fakeLLMStep{
			{resp: toolCallResp("call-1", "delegate_sub_agent", `{"agent":"coder","task":"do it"}`)},
			{resp: textResp("PREMATURE_ANSWER")},
		}},
		mb: mb,
	}
	tools := &fakePlannerTools{state: newState(false), results: map[string]string{"delegate_sub_agent": "DELEGATED_OK"}}
	pub := &fakePlannerPublisher{}
	p := newTestPlanner(5, tools.state, eng, tools, pub, thinklink.NewStore(0))

	res, err := p.Run(steering.WithMailbox(context.Background(), mb),
		PlanInput{Input: "NO_STEER_TASK"})

	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if res.Text != "PREMATURE_ANSWER" || res.StopReason != "plain_text" {
		t.Errorf("result = %+v, want plain_text / PREMATURE_ANSWER", res)
	}
	if len(eng.requests) != 2 {
		t.Errorf("LLM calls = %d, want 2（没有 steering 时纯文本就是收尾）", len(eng.requests))
	}
	if countEvents(pub, "steer_injected") != 0 {
		t.Errorf("空邮箱不该发布 steer_injected；events = %v", pub.events)
	}
}

func TestPlannerIgnoresSteeringPostedBeforeRun(t *testing.T) {
	mb := steering.NewMailbox()
	if _, err := mb.Post("stale instruction from an earlier run", "tui"); err != nil {
		t.Fatalf("预置 steering error = %v", err)
	}
	eng := &steeringPlannerLLM{
		fakePlannerLLM: &fakePlannerLLM{steps: []fakeLLMStep{
			{resp: toolCallResp("call-1", "delegate_sub_agent", `{"agent":"coder","task":"do it"}`)},
			{resp: textResp("DONE")},
		}},
		mb: mb,
	}
	tools := &fakePlannerTools{state: newState(false), results: map[string]string{"delegate_sub_agent": "DELEGATED_OK"}}
	pub := &fakePlannerPublisher{}
	p := newTestPlanner(5, tools.state, eng, tools, pub, thinklink.NewStore(0))

	res, err := p.Run(steering.WithMailbox(context.Background(), mb), PlanInput{Input: "STALE_STEER_TASK"})

	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if res.Text != "DONE" || res.StopReason != "plain_text" {
		t.Errorf("result = %+v, want plain_text / DONE", res)
	}
	for k := 1; k <= len(eng.requests); k++ {
		if hasContentWith(userContentsAt(t, eng.requests, k), "stale instruction") {
			t.Errorf("第 %d 次请求注入了本轮之前的历史 steering", k)
		}
	}
	if countEvents(pub, "steer_injected") != 0 {
		t.Errorf("历史指令不该触发 steer_injected；events = %v", pub.events)
	}
}

func countContentWith(contents []string, substr string) int {
	n := 0
	for _, c := range contents {
		if strings.Contains(c, substr) {
			n++
		}
	}
	return n
}

func countEvents(p *fakePlannerPublisher, name string) int {
	n := 0
	for _, e := range p.events {
		if e == name {
			n++
		}
	}
	return n
}
