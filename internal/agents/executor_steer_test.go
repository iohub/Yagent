package agents

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/steering"
	"yagent/internal/tools"
)

// 子 Agent 循环的实时 steering：用户在委派执行期间提交的转向指令，必须在子 Agent 的
// 下一次 LLM 调用里可见（Director 正卡在 delegate_* 那次工具调用里，它的 step 边界
// 不会到来 —— 只有子 Agent 的循环在转）。断言落在**真正发给模型的那份 messages** 上，
// 而不是某个 getter：注入没发出去等于这条路径在生产里不存在。

// steeringCaptureLLM 记下每一次调用收到的 messages 快照，并允许在调用途中向邮箱投递 ——
// 复现"用户趁 Agent 跑着的时候提交指令"的真实时序（mockLLM 只回放响应，看不到 messages）。
type steeringCaptureLLM struct {
	responses []*llm.Response
	calls     [][]llm.Message
	onCall    func(callIdx int)
}

func (m *steeringCaptureLLM) GenerateContent(_ context.Context, messages []llm.Message, _ []llm.ToolDef, _ *llm.CallOptions) (*llm.Response, error) {
	idx := len(m.calls)
	m.calls = append(m.calls, append([]llm.Message(nil), messages...))
	if m.onCall != nil {
		m.onCall(idx)
	}
	if idx >= len(m.responses) {
		return nil, fmt.Errorf("steeringCaptureLLM: unexpected call #%d (only %d responses configured)", idx, len(m.responses))
	}
	return m.responses[idx], nil
}

func (m *steeringCaptureLLM) Model() string { return "steering-capture" }

func (m *steeringCaptureLLM) CloseIdleConnections() {}

// steeringMessages 挑出某次调用里所有 steering 注入消息（判据用 steering.Format 的头部文案）。
func steeringMessages(msgs []llm.Message) []llm.Message {
	var out []llm.Message
	for _, m := range msgs {
		if m.Role == llm.RoleUser && strings.Contains(m.Content, "USER STEERING") {
			out = append(out, m)
		}
	}
	return out
}

// TestRunAgentLoopInjectsSteeringPostedWhileRunning 钉住主路径：第一次 LLM 调用期间
// 投递的指令，在第二次调用的 messages 和交付用的 history 里都必须出现，且只出现一次，
// 同时发一条 steer_injected 事件（TUI / 遥测按事件名消费）。
func TestRunAgentLoopInjectsSteeringPostedWhileRunning(t *testing.T) {
	mb := steering.NewMailbox()
	ctx := steering.WithMailbox(context.Background(), mb)

	publisher := &spyPublisher{}
	const steerText = "改用 repo_agent 只读分析，不要动代码"
	mock := &steeringCaptureLLM{
		responses: []*llm.Response{
			newToolResponse(makeCall("c1", "echo_tool")),
			newTextResponse("done"),
		},
		onCall: func(idx int) {
			if idx == 0 {
				if _, err := mb.Post(steerText, "tui"); err != nil {
					t.Fatalf("Post: %v", err)
				}
			}
		},
	}

	cfg := ExecutorConfig{
		SystemPrompt: "You are a test agent.",
		UserInput:    "先跑一遍工具",
		Surface:      tools.NewSurfaceFromAdapters("test-agent", newFastAdapter("echo_tool", "echo", "OK")),
		LLM:          mock,
		MaxSteps:     4,
		StopOnFinish: true,
		AgentName:    "steer-inject-test",
		Publisher:    publisher,
	}
	res, err := RunAgentLoop(ctx, cfg)
	if err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}
	if len(mock.calls) != 2 {
		t.Fatalf("LLM 调用次数 = %d, 要 2（一步工具 + 一步收尾）", len(mock.calls))
	}
	if got := steeringMessages(mock.calls[0]); len(got) != 0 {
		t.Errorf("第一次调用不该已经有 steering（游标起点是 Cursor()）: %+v", got)
	}

	injected := steeringMessages(mock.calls[1])
	if len(injected) != 1 {
		t.Fatalf("第二次调用的 steering 消息数 = %d, 要 1: %+v", len(injected), injected)
	}
	if !strings.Contains(injected[0].Content, steerText) {
		t.Errorf("注入文案里没有用户原文: %q", injected[0].Content)
	}
	if injected[0].Role != llm.RoleUser {
		t.Errorf("注入角色 = %v, 要 user", injected[0].Role)
	}
	// history 是交付与 handoff 的取值来源：messages 里有、history 里没有等于白注入。
	if len(steeringMessages(res.History)) != 1 {
		t.Errorf("history 里 steering 消息数 = %d, 要 1", len(steeringMessages(res.History)))
	}
	// 事件：TUI 靠它知道指令已经落地。
	foundEvent := false
	for _, e := range publisher.snapshot() {
		if e.evType != "steer_injected" {
			continue
		}
		foundEvent = true
		m, ok := e.content.(map[string]interface{})
		if !ok {
			t.Fatalf("steer_injected 载荷类型 = %T, 要 map", e.content)
		}
		if m["agent"] != "steer-inject-test" || m["text"] != steerText {
			t.Errorf("steer_injected 载荷 = %+v, want agent/test + 用户原文", m)
		}
	}
	if !foundEvent {
		t.Error("没有发布 steer_injected 事件")
	}
}

// TestRunAgentLoopPendingSteeringPreemptsPlainTextReturn 钉住第二个注入点：
// 模型想用纯文本收尾时若邮箱里还有未消费的指令，必须先注入并重新问一次模型 ——
// 否则一次 plain_text 收尾就把用户刚说的转向指令吞掉了。这里 NoActionRetryLimit=0
// （关掉"无动作提醒"），所以能拦住它的只可能是 steering。
func TestRunAgentLoopPendingSteeringPreemptsPlainTextReturn(t *testing.T) {
	mb := steering.NewMailbox()
	ctx := steering.WithMailbox(context.Background(), mb)

	const steerText = "先别收尾：把 plan 也写进 handoff"
	mock := &steeringCaptureLLM{
		responses: []*llm.Response{
			newTextResponse("我准备收尾了"),
			newTextResponse("按新指令做完了"),
		},
		onCall: func(idx int) {
			if idx == 0 {
				if _, err := mb.Post(steerText, "http"); err != nil {
					t.Fatalf("Post: %v", err)
				}
			}
		},
	}

	cfg := ExecutorConfig{
		SystemPrompt:       "You are a test agent.",
		UserInput:          "do the thing",
		Surface:            tools.NewSurfaceFromAdapters("test-agent"),
		LLM:                mock,
		MaxSteps:           4,
		StopOnFinish:       true,
		AgentName:          "steer-plaintext-test",
		NoActionRetryLimit: 0,
	}
	res, err := RunAgentLoop(ctx, cfg)
	if err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}
	if len(mock.calls) != 2 {
		t.Fatalf("LLM 调用次数 = %d, 要 2（第一次纯文本被 pending steering 拦下后重问）", len(mock.calls))
	}
	if res.Text != "按新指令做完了" {
		t.Errorf("交付文本 = %q, 要第二次的回复（第一次的纯文本收尾必须作废）", res.Text)
	}
	if res.StopKind != StopKindPlainTextReply {
		t.Errorf("StopKind = %q, 要 %q", res.StopKind, StopKindPlainTextReply)
	}
	injected := steeringMessages(mock.calls[1])
	if len(injected) != 1 || !strings.Contains(injected[0].Content, steerText) {
		t.Fatalf("重问的那次调用没带上 steering: %+v", injected)
	}
}

// TestRunAgentLoopCursorStartsAtMailboxCursor 钉住游标契约：本轮开始之前就在邮箱里的
// 消息属于历史，不是"新指令"，不能被注入（否则每次续跑都会把上一轮的话重放一遍）。
func TestRunAgentLoopCursorStartsAtMailboxCursor(t *testing.T) {
	mb := steering.NewMailbox()
	ctx := steering.WithMailbox(context.Background(), mb)
	if _, err := mb.Post("这轮之前就说过的话", "tui"); err != nil {
		t.Fatalf("Post: %v", err)
	}

	mock := &steeringCaptureLLM{responses: []*llm.Response{newTextResponse("done")}}
	cfg := ExecutorConfig{
		SystemPrompt: "You are a test agent.",
		UserInput:    "answer something",
		Surface:      tools.NewSurfaceFromAdapters("test-agent"),
		LLM:          mock,
		MaxSteps:     3,
		StopOnFinish: true,
		AgentName:    "steer-cursor-test",
	}
	if _, err := RunAgentLoop(ctx, cfg); err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}
	if len(mock.calls) == 0 {
		t.Fatal("LLM 一次都没被调用")
	}
	if got := steeringMessages(mock.calls[0]); len(got) != 0 {
		t.Errorf("本轮开始前投递的消息被当成新指令注入了: %+v", got)
	}
}
