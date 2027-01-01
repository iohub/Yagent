package agents

//

import (
	"context"
	"strings"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/tools"
)

func newProductionAgentExit(t *testing.T) *tools.Adapter {
	t.Helper()
	return tools.NewAdapter("agent_exit", "finish the run",
		tools.NewFlowControlTool(t.TempDir()).ExecuteAgentExit)
}

func agentExitCall(id, args string) llm.ToolCall {
	return llm.ToolCall{
		ID:       id,
		Type:     "function",
		Function: llm.FunctionCall{Name: "agent_exit", Arguments: args},
	}
}

func readStopKind(t *testing.T, w *memory.RolloutWriter) memory.RolloutInfo {
	t.Helper()
	path := w.FilePath()
	if err := w.Close(); err != nil {
		t.Fatalf("close rollout: %v", err)
	}
	_, info, err := memory.ReadRolloutMemory(path, memory.DefaultRolloutReadOptions())
	if err != nil {
		t.Fatalf("ReadRolloutMemory: %v", err)
	}
	return info
}

func historyToolContents(history []llm.Message) []string {
	var out []string
	for _, m := range history {
		if m.Role == llm.RoleTool {
			out = append(out, m.Content)
		}
	}
	return out
}

func TestExecutor_AgentExitToolError_DoesNotStopAsSuccess(t *testing.T) {
	w, err := memory.NewRolloutWriter("retry-exit-agent", "task-retry-exit", "agent-exit-test")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}
	ctx := memory.WithRolloutWriter(context.Background(), w)

	script := &mockLLM{responses: []*llm.Response{
		newToolResponse(agentExitCall("c1", `{}`)),
		newToolResponse(agentExitCall("c2", `{"reason":"done"}`)),
	}}

	res, runErr := RunAgentLoop(ctx, ExecutorConfig{
		SystemPrompt: "sp",
		UserInput:    "ui",
		Surface:      tools.NewSurfaceFromAdapters("retry-exit-agent", newProductionAgentExit(t)),
		LLM:          script,
		MaxSteps:     4,
		StopOnFinish: true,
		AgentName:    "retry-exit-agent",
	})
	if runErr != nil {
		t.Fatalf("RunAgentLoop: %v", runErr)
	}
	if script.callCount < 2 {
		t.Errorf("LLM called %d times, want >=2: 失败的 agent_exit 被当成收尾，模型没机会重试", script.callCount)
	}
	if strings.HasPrefix(res.Text, "Error:") {
		t.Errorf("Text = %q, want 合法收尾的 JSON 而不是错误回执", res.Text)
	}
	if !strings.Contains(res.Text, `"finished":true`) || !strings.Contains(res.Text, "done") {
		t.Errorf("Text = %q, want the successful agent_exit payload", res.Text)
	}

	var sawError bool
	for _, c := range historyToolContents(res.History) {
		if strings.Contains(c, "Error:") && strings.Contains(c, "reason") {
			sawError = true
		}
	}
	if !sawError {
		t.Errorf("history = %v, want a tool result carrying the agent_exit error", historyToolContents(res.History))
	}

	if info := readStopKind(t, w); info.StopReason != StopKindAgentExit {
		t.Errorf("StopReason = %q, want %q（重试之后仍然要认领 agent_exit）",
			info.StopReason, StopKindAgentExit)
	}
}

func TestExecutor_AgentExitSuccess_StopsImmediately(t *testing.T) {
	w, err := memory.NewRolloutWriter("clean-exit-agent", "task-clean-exit", "agent-exit-test")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}
	ctx := memory.WithRolloutWriter(context.Background(), w)

	script := &mockLLM{responses: []*llm.Response{
		newToolResponse(agentExitCall("c1", `{"reason":"done"}`)),
		newTextResponse("should never be reached"),
	}}

	res, runErr := RunAgentLoop(ctx, ExecutorConfig{
		SystemPrompt: "sp",
		UserInput:    "ui",
		Surface:      tools.NewSurfaceFromAdapters("clean-exit-agent", newProductionAgentExit(t)),
		LLM:          script,
		MaxSteps:     4,
		StopOnFinish: true,
		AgentName:    "clean-exit-agent",
	})
	if runErr != nil {
		t.Fatalf("RunAgentLoop: %v", runErr)
	}
	if script.callCount != 1 {
		t.Errorf("LLM called %d times, want 1（成功的 agent_exit 必须当步收尾）", script.callCount)
	}
	if !strings.Contains(res.Text, `"finished":true`) {
		t.Errorf("Text = %q, want the agent_exit payload", res.Text)
	}
	if info := readStopKind(t, w); info.StopReason != StopKindAgentExit {
		t.Errorf("StopReason = %q, want %q", info.StopReason, StopKindAgentExit)
	}
}

func TestExecutor_AgentExitKeepsFailing_BoundedByMaxSteps(t *testing.T) {
	w, err := memory.NewRolloutWriter("doomed-exit-agent", "task-doomed-exit", "agent-exit-test")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}
	ctx := memory.WithRolloutWriter(context.Background(), w)

	script := &mockLLM{responses: []*llm.Response{
		newToolResponse(agentExitCall("c1", `{}`)),
		newToolResponse(agentExitCall("c2", `{}`)),
		newToolResponse(agentExitCall("c3", `{}`)),
	}}

	_, runErr := RunAgentLoop(ctx, ExecutorConfig{
		SystemPrompt: "sp",
		UserInput:    "ui",
		Surface:      tools.NewSurfaceFromAdapters("doomed-exit-agent", newProductionAgentExit(t)),
		LLM:          script,
		MaxSteps:     3,
		StopOnFinish: true,
		AgentName:    "doomed-exit-agent",
	})
	if runErr == nil {
		t.Fatal("RunAgentLoop 返回 nil：反复失败的 agent_exit 被当成跑完了")
	}
	if !strings.Contains(runErr.Error(), "exceeded max steps") {
		t.Errorf("error = %v, want the MaxSteps bound (%q)", runErr, "exceeded max steps")
	}
	if script.callCount != 3 {
		t.Errorf("LLM called %d times, want 3 (= MaxSteps, 没有死循环也没有提前收尾)", script.callCount)
	}
	info := readStopKind(t, w)
	if info.StopReason == StopKindAgentExit {
		t.Errorf("StopReason = %q, want max_steps（失败的收尾不许冒领成功）", info.StopReason)
	}
	if info.StopReason != StopKindMaxSteps {
		t.Errorf("StopReason = %q, want %q", info.StopReason, StopKindMaxSteps)
	}
	if info.Finished {
		t.Errorf("Finished = true, want false：%+v", info)
	}
}
