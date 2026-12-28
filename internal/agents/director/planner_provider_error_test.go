package director

// planner_provider_error_test.go — P0-C 验收：provider 报"上下文超长"时的一次性兜底
// （强制紧急摘要压缩 + 立刻重发一次）。四个用例名是批次约定，别改名。
//
// 夹具的共同点：历史里有 4 个 assistant 块（> DefaultEmergencyCompressKeepLastN=3），
// 紧急压缩才会真的去调摘要 LLM —— "摘要失败"那条路径只有在这种情况下才存在。

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"yagent/internal/compression"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/thinklink"
)

// ctxExceededErr 是与 provider 真实响应同形的"上下文超长"错误：
// 400 + invalid_request_error + "prompt is too long"（Anthropic 原文）。
func ctxExceededErr() error {
	return &llm.ProviderHTTPError{
		Provider:   "anthropic",
		StatusCode: 400,
		Type:       "invalid_request_error",
		Message:    "prompt is too long: 213456 tokens > 200000 maximum",
	}
}

// summaryLLM 是紧急摘要用的桩：记调用次数，可配成"报错"以触发摘要失败路径。
type summaryLLM struct {
	calls int
	err   error
}

func (s *summaryLLM) GenerateContent(_ context.Context, _ []llm.Message, _ []llm.ToolDef, _ *llm.CallOptions) (*llm.Response, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	return textResp("SUMMARY_OF_HISTORY"), nil
}

func (s *summaryLLM) Model() string { return "summary-model" }

// CloseIdleConnections 只为满足 llm.Engine（桩没有连接）。
func (s *summaryLLM) CloseIdleConnections() {}

// conversationWithBlocks 造一份"待摘要块数 > keepLastN(3)"的历史（4 条 assistant 内容）。
func conversationWithBlocks() *memory.ConversationMemory {
	mem := memory.NewConversationMemory(100)
	mem.AddHumanMessage("TASK_INPUT")
	for _, content := range []string{"plan A", "plan B", "plan C", "plan D"} {
		mem.AddAssistantMessage(content, nil)
	}
	return mem
}

// providerErrorFixture 装好 Director 侧的运行环境：真 rollout writer（取证 compacted /
// 终止事件）+ 真 thinklink store + 计数摘要桩。
//
// Tools 必须给：Director 在"没委派过就回散文"时会插强制委派提醒（最多 3 次），
// 成功收尾要靠一次真正的 delegate_* 调用（HasDelegated 由工具的 state 置位）。
type providerErrorFixture struct {
	planner *Planner
	path    string
	pub     *fakePlannerPublisher
	summary *summaryLLM
	tools   *fakePlannerTools
}

func newProviderErrorFixture(t *testing.T, taskID string, eng *fakePlannerLLM,
	summary *summaryLLM, compOpts compression.Options) *providerErrorFixture {
	t.Helper()
	w, path := newExitTestWriter(t, taskID)
	pub := &fakePlannerPublisher{}
	journal := thinklink.NewStore(0)
	st := newState(false)
	tools := &fakePlannerTools{state: st, results: map[string]string{"delegate_sub_agent": "DELEGATED_OK"}}
	p := NewPlanner(PlannerConfig{
		LLM:         eng,
		Publisher:   pub,
		Journal:     journal,
		Rollout:     w,
		Tools:       tools,
		Compressor:  compression.NewContextCompressor(summary, "director", journal),
		Prompts:     func(_ context.Context, _ PromptInput) (string, error) { return "SYSTEM_PROMPT", nil },
		MaxSteps:    5,
		LLMTimeout:  30 * time.Second,
		Compression: compOpts,
	}, st)
	return &providerErrorFixture{planner: p, path: path, pub: pub, summary: summary, tools: tools}
}

func (f *providerErrorFixture) rollout(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(f.path)
	if err != nil {
		t.Fatalf("read rollout: %v", err)
	}
	return string(raw)
}

// wantHard 是本次配置下 emergency 档会用的 hard 阈值（与实现同一解析点，不写死常量）。
func wantHard(model string, threshold int) int {
	return compression.ResolveThresholdInfo(model, threshold).Hard
}

// TestContextExceededRetryOnce：桩 LLM 第一次返回上下文超长 → 触发一次 emergency →
// 第二次成功。断言：摘要只触发 1 次、compacted 的 Reason=provider_error、重发的请求
// 带的是压缩后的上下文、最终成功收尾。
func TestContextExceededRetryOnce(t *testing.T) {
	eng := &fakePlannerLLM{steps: []fakeLLMStep{
		{err: ctxExceededErr()}, // 第一发：provider 报上下文超长
		{resp: toolCallResp("call-1", "delegate_sub_agent", `{"agent":"coder","task":"do it"}`)}, // 兜底重发：压缩后能过
		{resp: textResp("FINAL_ANSWER")}, // 委派完成后收尾
	}}
	summary := &summaryLLM{}
	f := newProviderErrorFixture(t, "task-p0c-retry-once", eng, summary,
		compression.Options{Enabled: true, Threshold: 2000, KeepTokens: 8})

	res, err := f.planner.Run(context.Background(), PlanInput{Input: "TASK_INPUT", Mem: conversationWithBlocks()})
	if err != nil {
		t.Fatalf("Run() error = %v（兜底后重发应当成功）", err)
	}
	if res.Text != "FINAL_ANSWER" {
		t.Errorf("Text = %q, want FINAL_ANSWER", res.Text)
	}
	if res.StopReason != memory.StopKindPlainText {
		t.Errorf("StopReason = %q, want %q", res.StopReason, memory.StopKindPlainText)
	}
	if len(eng.requests) != 3 {
		t.Fatalf("主 LLM 调用次数 = %d, want 3（首发失败 + 兜底重发 + 委派后收尾）", len(eng.requests))
	}
	if summary.calls != 1 {
		t.Errorf("紧急摘要触发次数 = %d, want 1（兜底只做一次）", summary.calls)
	}
	// 首发是 7 条历史（system + human + 4 条 assistant + seedHumanInput 补的那条 human），
	// 重发那一发必须是压缩后的 2 条 [system, user]。
	if got := len(eng.requests[0]); got != 7 {
		t.Errorf("首发请求的消息数 = %d, want 7（夹具不成立：压缩前应为 7 条历史）", got)
	}
	if got := len(eng.requests[1]); got != 2 {
		t.Errorf("重发请求的消息数 = %d, want 2（emergency 重写为 [system, user]）", got)
	}
	// 事件走既有路径：context_emergency_compressed（不新造事件名）。
	if !f.pub.hasEvent("context_emergency_compressed") {
		t.Error("没有发布 context_emergency_compressed")
	}
	// compacted 快照：Reason=provider_error、Kind=emergency、Threshold=hard（来自同一解析点）。
	rollout := f.rollout(t)
	for _, want := range []string{
		`"type":"compacted"`,
		`"kind":"emergency"`,
		`"reason":"provider_error"`,
		`"threshold":` + strconv.Itoa(wantHard(eng.Model(), 2000)),
	} {
		if !strings.Contains(rollout, want) {
			t.Errorf("rollout 里缺少 %s", want)
		}
	}
}

// TestContextExceededGivesUp：桩 LLM 连续两次超长 → 只兜底 1 次，随后按 llm_error 终止，
// 且没有第三次请求（兜底不会循环）。
func TestContextExceededGivesUp(t *testing.T) {
	eng := &fakePlannerLLM{steps: []fakeLLMStep{
		{err: ctxExceededErr()},
		{err: ctxExceededErr()},
	}}
	summary := &summaryLLM{}
	f := newProviderErrorFixture(t, "task-p0c-gives-up", eng, summary,
		compression.Options{Enabled: true, Threshold: 2000, KeepTokens: 8})

	res, err := f.planner.Run(context.Background(), PlanInput{Input: "TASK_INPUT", Mem: conversationWithBlocks()})
	if err == nil {
		t.Fatal("Run() error = nil, want 第二次仍超长时以 llm_error 终止")
	}
	if res.StopReason != "llm_error" {
		t.Errorf("StopReason = %q, want llm_error", res.StopReason)
	}
	if len(eng.requests) != 2 {
		t.Errorf("主 LLM 调用次数 = %d, want 2（首发 + 一次兜底重发，不得有第三次）", len(eng.requests))
	}
	if summary.calls != 1 {
		t.Errorf("紧急摘要触发次数 = %d, want 1（只兜底一次）", summary.calls)
	}
	if !strings.Contains(f.rollout(t), `"reason":"provider_error"`) {
		t.Error("rollout 里没有 provider_error 的 compacted 快照")
	}
}

// TestEmergencySummaryFailureAborts：emergency 摘要本身报错 → 立即终止，
// 不重发请求（更不重放工具）、不第二次兜底。
func TestEmergencySummaryFailureAborts(t *testing.T) {
	eng := &fakePlannerLLM{steps: []fakeLLMStep{
		{err: ctxExceededErr()},
		{resp: textResp("NEVER_REACHED")},
	}}
	summary := &summaryLLM{err: errors.New("summary llm exploded")}
	f := newProviderErrorFixture(t, "task-p0c-summary-fail", eng, summary,
		compression.Options{Enabled: true, Threshold: 2000, KeepTokens: 8})

	res, err := f.planner.Run(context.Background(), PlanInput{Input: "TASK_INPUT", Mem: conversationWithBlocks()})
	if err == nil {
		t.Fatal("Run() error = nil, want 摘要失败时立刻终止")
	}
	if res.StopReason != "llm_error" {
		t.Errorf("StopReason = %q, want llm_error", res.StopReason)
	}
	if len(eng.requests) != 1 {
		t.Errorf("主 LLM 调用次数 = %d, want 1（摘要失败不得重发同一发请求）", len(eng.requests))
	}
	if summary.calls != 1 {
		t.Errorf("紧急摘要触发次数 = %d, want 1（不得第二次兜底）", summary.calls)
	}
	if !strings.Contains(err.Error(), "emergency compression summary failed") {
		t.Errorf("error = %v, want 带 emergency compression summary failed", err)
	}
	if !strings.Contains(f.rollout(t), "emergency compression summary failed") {
		t.Error("rollout 的终止事件里没有摘要失败的痕迹")
	}
}

// TestContextExceededDespiteCompressionDisabled：Compression.Enabled=false（用户显式关闭
// 主动压缩）时，这一次超限兜底仍然执行 —— "显式关闭主动压缩仍保留超限兜底"。
func TestContextExceededDespiteCompressionDisabled(t *testing.T) {
	eng := &fakePlannerLLM{steps: []fakeLLMStep{
		{err: ctxExceededErr()},
		{resp: toolCallResp("call-1", "delegate_sub_agent", `{"agent":"coder","task":"do it"}`)},
		{resp: textResp("FINAL_ANSWER")},
	}}
	summary := &summaryLLM{}
	f := newProviderErrorFixture(t, "task-p0c-disabled", eng, summary,
		compression.Options{Enabled: false, Threshold: 2000, KeepTokens: 8})

	res, err := f.planner.Run(context.Background(), PlanInput{Input: "TASK_INPUT", Mem: conversationWithBlocks()})
	if err != nil {
		t.Fatalf("Run() error = %v（显式关闭主动压缩时仍要兜底并重发成功）", err)
	}
	if res.Text != "FINAL_ANSWER" {
		t.Errorf("Text = %q, want FINAL_ANSWER", res.Text)
	}
	if summary.calls != 1 {
		t.Errorf("紧急摘要触发次数 = %d, want 1（Enabled=false 也要兜底一次）", summary.calls)
	}
	if len(eng.requests) != 3 {
		t.Errorf("主 LLM 调用次数 = %d, want 3（首发失败 + 兜底重发 + 委派后收尾）", len(eng.requests))
	}
	if got := len(eng.requests[1]); got != 2 {
		t.Errorf("重发请求的消息数 = %d, want 2（兜底压缩已重写列表）", got)
	}
	if !f.pub.hasEvent("context_emergency_compressed") {
		t.Error("没有发布 context_emergency_compressed")
	}
	if !strings.Contains(f.rollout(t), `"reason":"provider_error"`) {
		t.Error("rollout 里没有 provider_error 的 compacted 快照")
	}
}
