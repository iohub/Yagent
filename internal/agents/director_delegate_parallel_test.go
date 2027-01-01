package agents

//

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"yagent/internal/agents/director"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/tools"
)

type concurrencyProbe struct {
	cur atomic.Int64

	maxCur atomic.Int64

	writing atomic.Bool

	overlap atomic.Int64
}

func (p *concurrencyProbe) readonlyTool(name string, delay time.Duration) *tools.Adapter {
	return tools.NewAdapter(name, "read-only mock tool", func(ctx context.Context, params map[string]interface{}) (interface{}, error) {
		if p.writing.Load() {
			p.overlap.Add(1)

		}
		c := p.cur.Add(1)
		for {
			old := p.maxCur.Load()
			if c <= old || p.maxCur.CompareAndSwap(old, c) {
				break
			}
		}
		defer p.cur.Add(-1)
		select {
		case <-time.After(delay):
			return "ok:" + name, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}).WithReadOnly(true)
}

func (p *concurrencyProbe) writeTool(name string, delay time.Duration) *tools.Adapter {
	return tools.NewAdapter(name, "write mock tool", func(ctx context.Context, params map[string]interface{}) (interface{}, error) {
		if p.cur.Load() > 0 {
			p.overlap.Add(p.cur.Load())

		}
		p.writing.Store(true)
		time.Sleep(delay)
		p.writing.Store(false)
		return "written:" + name, nil
	})
}

func TestRunAgentLoop_DelegateReadOnlyParallelGroup(t *testing.T) {
	var probe concurrencyProbe
	mockRepoDelegate := tools.NewAdapter("delegate_repo", "mock delegate", func(ctx context.Context, params map[string]interface{}) (interface{}, error) {
		if probe.writing.Load() {
			probe.overlap.Add(1)
		}
		c := probe.cur.Add(1)
		for {
			old := probe.maxCur.Load()
			if c <= old || probe.maxCur.CompareAndSwap(old, c) {
				break
			}
		}
		defer probe.cur.Add(-1)
		time.Sleep(60 * time.Millisecond)

		return `{"summary":"repo result"}`, nil
	}).WithReadOnly(true)

	mockChatDelegate := tools.NewAdapter("delegate_chat", "mock delegate", func(ctx context.Context, params map[string]interface{}) (interface{}, error) {
		if probe.writing.Load() {
			probe.overlap.Add(1)
		}
		c := probe.cur.Add(1)
		for {
			old := probe.maxCur.Load()
			if c <= old || probe.maxCur.CompareAndSwap(old, c) {
				break
			}
		}
		defer probe.cur.Add(-1)
		time.Sleep(60 * time.Millisecond)
		return "chat result", nil
	}).WithReadOnly(true)

	exitTool := tools.NewAdapter("agent_exit", "exit", func(ctx context.Context, params map[string]interface{}) (interface{}, error) {
		return "exiting", nil
	})

	cfg := DefaultExecutorConfig()
	cfg.SystemPrompt = "sys"
	cfg.UserInput = "task"
	cfg.Surface = tools.NewSurfaceFromAdapters("repo", mockRepoDelegate, mockChatDelegate, exitTool)
	cfg.LLM = &mockLLM{responses: []*llm.Response{
		newToolResponse(
			llm.ToolCall{ID: "call_ro_1", Type: "function", Function: llm.FunctionCall{Name: "delegate_repo", Arguments: `{}`}},
			llm.ToolCall{ID: "call_ro_2", Type: "function", Function: llm.FunctionCall{Name: "delegate_chat", Arguments: `{}`}},
		),
		newToolResponse(llm.ToolCall{ID: "call_exit", Type: "function", Function: llm.FunctionCall{Name: "agent_exit", Arguments: `{}`}}),
	}}
	cfg.MaxSteps = 3
	cfg.StopOnFinish = true
	cfg.MaxParallelReadOnlyTools = 4

	res, err := RunAgentLoop(context.Background(), cfg)
	if err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}

	if got := probe.maxCur.Load(); got < 2 {
		t.Fatalf("max concurrent read-only delegates = %d, want >= 2", got)
	}
	if got := probe.overlap.Load(); got != 0 {
		t.Fatalf("read/write overlap detected %d times, want 0", got)
	}

	var ids []string
	for _, m := range toolMessagesFromHistory(res.History) {
		ids = append(ids, m.ToolCallID)
	}
	want := []string{"call_ro_1", "call_ro_2"}
	if len(ids) < len(want) {
		t.Fatalf("tool message count = %d (%v), want >= %v", len(ids), ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("tool message order = %v, want %v", ids, want)
		}
	}
}

func TestDirectorSwitchPathMixedBatchViaPlanner(t *testing.T) {
	var probe concurrencyProbe

	agent := &DirectorAgent{
		surface: tools.NewSurfaceFromAdapters("test-agent",
			probe.readonlyTool("delegate_repo", 40*time.Millisecond),
			probe.writeTool("write_tool", 30*time.Millisecond),
			probe.readonlyTool("ro_2", 40*time.Millisecond)),
		maxParallelReadOnlyTools: NormalizeMaxParallelReadOnlyTools(4),
		delegateIdleTimeout:      2 * time.Second,
	}
	state := &director.RunState{MaxSteps: 4}
	toolRunner := newDirectorToolRunner(agent, state)

	mem := memory.NewConversationMemory(128)
	mem.AddHumanMessage("task input")
	sp := &spyPublisher{}

	cfg := director.PlannerConfig{
		LLM: &mockLLM{responses: []*llm.Response{
			{Choices: []llm.Choice{{ToolCalls: []llm.ToolCall{
				{ID: "call_ro_1", Type: "function", Function: llm.FunctionCall{Name: "delegate_repo", Arguments: `{}`}},
				{ID: "call_write", Type: "function", Function: llm.FunctionCall{Name: "write_tool", Arguments: `{}`}},
				{ID: "call_ro_2", Type: "function", Function: llm.FunctionCall{Name: "ro_2", Arguments: `{}`}},
			}}}},
			{Choices: []llm.Choice{{Content: "done"}}},
		}},
		Publisher:                sp,
		Tools:                    toolRunner,
		Prompts:                  func(_ context.Context, _ director.PromptInput) (string, error) { return "sys", nil },
		MaxSteps:                 4,
		LLMTimeout:               time.Minute,
		ToolTimeout:              5 * time.Second,
		MaxParallelReadOnlyTools: agent.maxParallelReadOnlyTools,
		IsParallelizableTool:     agent.isToolParallelizable,
	}
	res, err := director.NewPlanner(cfg, state).Run(context.Background(), director.PlanInput{
		Input: "task input",
		Mem:   mem,
	})
	if err != nil {
		t.Fatalf("Planner.Run via directorToolRunner: %v", err)
	}
	if res.StopReason != "plain_text" {
		t.Fatalf("StopReason = %q, want plain_text", res.StopReason)
	}

	if got := probe.overlap.Load(); got != 0 {
		t.Fatalf("read/write overlap detected %d times, want 0", got)
	}
	if got := probe.maxCur.Load(); got > 1 {
		t.Fatalf("max concurrent = %d, want 1 (single-element segments)", got)
	}

	var ids []string
	for _, m := range mem.GetMessages() {
		if m.Type == memory.MessageTypeTool && m.ToolCallID != nil {
			ids = append(ids, *m.ToolCallID)
		}
	}
	want := []string{"call_ro_1", "call_write", "call_ro_2"}
	if len(ids) != len(want) {
		t.Fatalf("tool message count = %d (%v), want %v", len(ids), ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("tool message order = %v, want %v", ids, want)
		}
	}
}
