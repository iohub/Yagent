// planner_steer_test.go — Director 侧实时 steering 注入的两个调用点（step 边界 / 收尾判定前）。
//
// 投递方（TUI / HTTP）还没接，所以这里用 steeringPlannerLLM 在指定的那次 GenerateContent
// 执行中向 ctx 上的 mailbox 投一条消息 —— 与生产的时序一致（用户正好在这一步运行中说话），
// 而不是 Run 之前就塞进去（那个是另一条契约：游标起点不许把本轮之前的消息当新指令）。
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

// steeringPlannerLLM 在指定调用序号（1-indexed）上先向 mailbox 投一条 steering，
// 再把调用转给 fakePlannerLLM —— 脚本响应与 requests 记录都复用现有夹具。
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

// hasContentWith 报告 user 消息内容里有没有出现某段文本（只看这一个请求切片）。
func hasContentWith(contents []string, substr string) bool {
	for _, c := range contents {
		if strings.Contains(c, substr) {
			return true
		}
	}
	return false
}

// TestPlannerInjectsSteeringAtStepBoundary 场景1（step 边界注入）：第一次 GenerateContent
// 回调里投一条 steering → 第二次调用的 messages 出现它，ConversationMemory 里没有它。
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
	// 投递发生在第 1 次调用内部：那一次不该看到它。
	if got := userContentsAt(t, eng.requests, 1); hasContentWith(got, steerTestText) {
		t.Errorf("第 1 次请求不该含 steering：%v", got)
	}
	// 第 2 次调用在 step 边界上拿到了注入。
	got := userContentsAt(t, eng.requests, 2)
	if !hasContentWith(got, steerTestText) {
		t.Errorf("第 2 次请求的 user 消息里没有 steering：%v", got)
	}
	if !hasContentWith(got, "USER STEERING") {
		t.Errorf("注入的 user 消息没有 steering 文案前缀：%v", got)
	}
	// 只进 messages，不写 ConversationMemory（与便签索引同一条路）。
	for _, m := range mem.Snapshot() {
		if strings.Contains(m.Content, steerTestText) || strings.Contains(m.Content, "USER STEERING") {
			t.Errorf("ConversationMemory 里出现了 steering（必须只进 messages）：%q", m.Content)
		}
	}
	// 本轮开始前为空邮箱 → 游标起点 0，第 2 次调用的注入恰好一条（不重复注入）。
	if n := countContentWith(got, "USER STEERING"); n != 1 {
		t.Errorf("第 2 次请求里 steering 条数 = %d, want 1", n)
	}
	if !pub.hasEvent("steer_injected") {
		t.Errorf("没有发布 steer_injected 事件；events = %v", pub.events)
	}
}

// TestPlannerInjectsSteeringBeforeFinishing 场景2（收尾前注入）：模型已经写出纯文本
// （本来是一次 plain_text 收尾），而 mailbox 里正好有待注入的转向指令 → 收尾被拦住、
// 注入后继续调 LLM。
func TestPlannerInjectsSteeringBeforeFinishing(t *testing.T) {
	mb := steering.NewMailbox()
	eng := &steeringPlannerLLM{
		fakePlannerLLM: &fakePlannerLLM{steps: []fakeLLMStep{
			{resp: toolCallResp("call-1", "delegate_sub_agent", `{"agent":"coder","task":"do it"}`)},
			{resp: textResp("PREMATURE_ANSWER")},
			{resp: textResp("CORRECTED_ANSWER")},
		}},
		mb: mb,
		// 第 2 次调用返回的就是那句纯文本，投递发生在它内部 → 收尾判定时已 pending。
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

// TestPlannerPlainTextExitWithoutSteering 是对照组：同一份脚本、不投 steering，
// 第 2 次调用的纯文本就是 plain_text 收尾 —— 证明上一条里"被拦住"确实是被 steering 拦的，
// 而不是那份脚本本来就跑不到收尾分支。
func TestPlannerPlainTextExitWithoutSteering(t *testing.T) {
	mb := steering.NewMailbox() // 空邮箱：没有转向指令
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

// TestPlannerIgnoresSteeringPostedBeforeRun 钉住游标起点：Run 开始时 mailbox 里已有的
// 历史指令不是本轮的"新指令"，不许被当成本轮的转向注入（Run 用 mb.Cursor() 打底）。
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

// countContentWith 数 user 消息里含某段文本的条数。
func countContentWith(contents []string, substr string) int {
	n := 0
	for _, c := range contents {
		if strings.Contains(c, substr) {
			n++
		}
	}
	return n
}

// countEvents 数某个事件名发布了多少次。
func countEvents(p *fakePlannerPublisher, name string) int {
	n := 0
	for _, e := range p.events {
		if e == name {
			n++
		}
	}
	return n
}
