package director

//

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/thinklink"
)

type flakyAgentExitTools struct {
	state   *RunState
	calls   []fakeToolCall
	failFor int

	results map[string]string
}

func (t *flakyAgentExitTools) Specs() []llm.ToolDef {
	return []llm.ToolDef{
		{Type: "function", Function: llm.FunctionDef{Name: "agent_exit"}},
		{Type: "function", Function: llm.FunctionDef{Name: "delegate_coding"}},
	}
}

func (t *flakyAgentExitTools) Call(_ context.Context, name, argsJSON, callID string) (string, error) {
	t.calls = append(t.calls, fakeToolCall{Name: name, Args: argsJSON, CallID: callID})
	if t.state != nil && strings.HasPrefix(name, "delegate_") {
		t.state.HasDelegated = true
	}
	if name == "agent_exit" && t.failFor > 0 {
		t.failFor--
		return "", errors.New(`agent_exit: required parameter "reason" is missing (tool arguments were empty or malformed)`)
	}
	return t.results[name], nil
}

func newJournalPlanner(maxSteps int, state *RunState, eng *fakePlannerLLM, tools ToolRunner, w *memory.RolloutWriter) *Planner {
	return NewPlanner(PlannerConfig{
		LLM:        eng,
		Journal:    thinklink.NewStore(0),
		Rollout:    w,
		Tools:      tools,
		Prompts:    func(_ context.Context, _ PromptInput) (string, error) { return "SYSTEM_PROMPT", nil },
		MaxSteps:   maxSteps,
		LLMTimeout: 30 * time.Second,
	}, state)
}

func newExitTestWriter(t *testing.T, taskID string) (*memory.RolloutWriter, string) {
	t.Helper()
	w, err := memory.NewRolloutWriter("director", taskID, "planner-agent-exit-test")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}
	return w, w.FilePath()
}

func readDirectorStopReason(t *testing.T, path string) memory.RolloutInfo {
	t.Helper()
	_, info, err := memory.ReadRolloutMemory(path, memory.DefaultRolloutReadOptions())
	if err != nil {
		t.Fatalf("ReadRolloutMemory: %v", err)
	}
	return info
}

func TestPlanner_AgentExitError_DoesNotWriteComplete(t *testing.T) {
	w, path := newExitTestWriter(t, "task-exit-err")

	eng := &fakePlannerLLM{steps: []fakeLLMStep{
		{resp: toolCallResp("call-1", "agent_exit", `{}`)},
		{resp: toolCallResp("call-2", "delegate_coding", `{"task":"keep going"}`)},
		{resp: textResp("FINAL_ANSWER")},
	}}
	state := newState(false)

	tools := &flakyAgentExitTools{
		state:   state,
		failFor: 1,
		results: map[string]string{
			"agent_exit":      `{"finished":true,"reason":"done"}`,
			"delegate_coding": "SUB_AGENT_RESULT",
		},
	}
	p := newJournalPlanner(5, state, eng, tools, w)

	res, err := p.Run(context.Background(), PlanInput{Input: "EXIT_ERR"})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil（失败的收尾只是普通工具错误）", err)
	}
	if len(eng.requests) != 3 {
		t.Fatalf("LLM calls = %d, want 3: 失败的 agent_exit 被当成收尾（或被提醒拖满），循环没按预期继续", len(eng.requests))
	}
	if res.StopReason == "agent_exit" {
		t.Errorf("StopReason = %q, want 非 agent_exit（执行失败的收尾不许冒领）", res.StopReason)
	}
	if res.Text == "Task completed successfully" {
		t.Errorf("Text = %q, want 模型真正给出的答案", res.Text)
	}
	if res.StopReason != "plain_text" || res.Text != "FINAL_ANSWER" {
		t.Errorf("StopReason/Text = %q/%q, want plain_text/FINAL_ANSWER", res.StopReason, res.Text)
	}
	if len(tools.calls) != 2 || tools.calls[0].Name != "agent_exit" || tools.calls[1].Name != "delegate_coding" {
		t.Errorf("tool calls = %+v, want agent_exit 之后继续干活", tools.calls)
	}

	var toolMsg string
	for _, m := range eng.requests[1] {
		if m.Role == llm.RoleTool {
			toolMsg = m.Content
		}
	}
	if !strings.Contains(toolMsg, "Error:") || !strings.Contains(toolMsg, "reason") {
		t.Errorf("第二轮的 tool 回执 = %q, want 带上 agent_exit 的错误", toolMsg)
	}

	info := readDirectorStopReason(t, path)
	if info.StopReason == "agent_exit" {
		t.Errorf("rollout StopReason = %q, want plain_text（writeComplete 被失败的收尾冒领了）", info.StopReason)
	}
	if info.StopReason != "plain_text" {
		t.Errorf("rollout StopReason = %q, want %q", info.StopReason, "plain_text")
	}
}

func TestPlanner_AgentExitSuccess_WritesCompleteAndStops(t *testing.T) {
	w, path := newExitTestWriter(t, "task-exit-ok")

	eng := &fakePlannerLLM{steps: []fakeLLMStep{
		{resp: toolCallResp("call-1", "agent_exit", `{"reason":"task done"}`)},
		{resp: textResp("SHOULD_NOT_BE_REACHED")},
	}}
	tools := &flakyAgentExitTools{
		failFor: 0,
		results: map[string]string{"agent_exit": `{"finished":true,"reason":"task done"}`},
	}
	p := newJournalPlanner(5, newState(true), eng, tools, w)

	res, err := p.Run(context.Background(), PlanInput{Input: "EXIT_OK"})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if res.StopReason != "agent_exit" {
		t.Errorf("StopReason = %q, want %q", res.StopReason, "agent_exit")
	}
	if res.Text != "Task completed successfully" {
		t.Errorf("Text = %q, want %q", res.Text, "Task completed successfully")
	}
	if len(eng.requests) != 1 {
		t.Errorf("LLM calls = %d, want 1（成功的收尾必须当步结束）", len(eng.requests))
	}
	if info := readDirectorStopReason(t, path); info.StopReason != "agent_exit" {
		t.Errorf("rollout StopReason = %q, want %q", info.StopReason, "agent_exit")
	}
}
