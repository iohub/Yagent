package director

//

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"yagent/internal/llm"
	"yagent/internal/memory"
)

type seqConcurrentLLM struct {
	responses []*llm.Response
	n         int
}

func (m *seqConcurrentLLM) GenerateContent(_ context.Context, _ []llm.Message, _ []llm.ToolDef, _ *llm.CallOptions) (*llm.Response, error) {
	if m.n >= len(m.responses) {
		return nil, fmt.Errorf("seqConcurrentLLM: unexpected call #%d (only %d responses configured)", m.n, len(m.responses))
	}
	resp := m.responses[m.n]
	m.n++
	return resp, nil
}

func (m *seqConcurrentLLM) Model() string { return "mock-model-director" }

type seqCallSpyPublisher struct {
	mu    sync.Mutex
	calls []string
}

func (s *seqCallSpyPublisher) Publish(event string, payload interface{}, _ string) error {
	if m, ok := payload.(map[string]interface{}); ok {
		if id, _ := m["tool_call_id"].(string); id != "" {
			s.mu.Lock()
			s.calls = append(s.calls, event+":"+id)
			s.mu.Unlock()
			return nil
		}
	}
	s.mu.Lock()
	s.calls = append(s.calls, event)
	s.mu.Unlock()
	return nil
}

func (s *seqCallSpyPublisher) PublishWithMetadata(event string, payload interface{}, _ string, _ map[string]interface{}) error {
	return s.Publish(event, payload, "")
}

func (s *seqCallSpyPublisher) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

type concurrentSpyToolRunner struct {
	readOnly map[string]bool
	state    *RunState

	cur atomic.Int64

	maxCur atomic.Int64

	writing atomic.Bool

	overlap atomic.Int64
}

func (t *concurrentSpyToolRunner) Specs() []llm.ToolDef {
	defs := make([]llm.ToolDef, 0, len(t.readOnly)+2)
	for name := range t.readOnly {
		defs = append(defs, llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: name}})
	}
	defs = append(defs,
		llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: "write_tool"}},
		llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: "agent_exit"}},
	)
	return defs
}

func (t *concurrentSpyToolRunner) Call(_ context.Context, name string, _ string, _ string) (string, error) {
	if t.state != nil {
		t.state.RecordDelegation(true)
	}
	if t.readOnly[name] {
		if t.writing.Load() {
			t.overlap.Add(1)
		}
		c := t.cur.Add(1)
		for {
			old := t.maxCur.Load()
			if c <= old || t.maxCur.CompareAndSwap(old, c) {
				break
			}
		}
		defer t.cur.Add(-1)
		time.Sleep(40 * time.Millisecond)

		return "ok:" + name, nil
	}
	if t.cur.Load() > 0 {
		t.overlap.Add(t.cur.Load())
	}
	t.writing.Store(true)
	time.Sleep(30 * time.Millisecond)
	t.writing.Store(false)
	return "written:" + name, nil
}

func runPlannerBatch(t *testing.T, calls []llm.ToolCall, runner *concurrentSpyToolRunner, maxParallel int) (*memory.ConversationMemory, *seqCallSpyPublisher) {
	t.Helper()
	if maxParallel <= 0 {
		maxParallel = 4
	}
	isParallel := func(name string) bool {
		if name == "agent_exit" || name == "delegate_meta" {
			return false

		}
		return runner.readOnly[name]
	}
	mem := memory.NewConversationMemory(128)
	mem.AddHumanMessage("task input")

	sp := &seqCallSpyPublisher{}
	state := &RunState{MaxSteps: 4}
	runner.state = state
	cfg := PlannerConfig{
		LLM: &seqConcurrentLLM{responses: []*llm.Response{
			{Choices: []llm.Choice{{ToolCalls: calls}}},
			{Choices: []llm.Choice{{Content: "done"}}},
		}},
		Publisher:                sp,
		Tools:                    runner,
		Prompts:                  func(context.Context, PromptInput) (string, error) { return "sys", nil },
		MaxSteps:                 4,
		LLMTimeout:               time.Minute,
		ToolTimeout:              5 * time.Second,
		MaxParallelReadOnlyTools: maxParallel,
		IsParallelizableTool:     isParallel,
	}
	res, err := NewPlanner(cfg, state).Run(context.Background(), PlanInput{Input: "task input", Mem: mem})
	if err != nil {
		t.Fatalf("Planner.Run: %v", err)
	}
	if res.StopReason != "plain_text" {
		t.Fatalf("StopReason = %q, want plain_text", res.StopReason)
	}
	return mem, sp
}

func toolMessageOrder(mem *memory.ConversationMemory) []string {
	var ids []string
	for _, m := range mem.GetMessages() {
		if m.Type == memory.MessageTypeTool && m.ToolCallID != nil {
			ids = append(ids, *m.ToolCallID)
		}
	}
	return ids
}

func assertEqualStrings(t *testing.T, got, want []string, label string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s = %v, want %v (index %d)", label, got, want, i)
		}
	}
}

func TestPlannerReadOnlyBatchParallelism(t *testing.T) {
	runner := &concurrentSpyToolRunner{readOnly: map[string]bool{"delegate_repo": true, "delegate_chat": true}}
	mem, sp := runPlannerBatch(t, []llm.ToolCall{
		{ID: "call_ro_1", Type: "function", Function: llm.FunctionCall{Name: "delegate_repo", Arguments: `{}`}},
		{ID: "call_ro_2", Type: "function", Function: llm.FunctionCall{Name: "delegate_chat", Arguments: `{}`}},
	}, runner, 4)

	if got := runner.maxCur.Load(); got < 2 {
		t.Fatalf("max concurrent read-only delegates = %d, want >= 2", got)
	}
	if got := runner.overlap.Load(); got != 0 {
		t.Fatalf("read/write overlap detected %d times, want 0", got)
	}
	assertEqualStrings(t, toolMessageOrder(mem), []string{"call_ro_1", "call_ro_2"}, "tool message order")
	var results, starts []string
	for _, c := range sp.snapshot() {
		if strings.HasPrefix(c, "tool_call_result:") {
			results = append(results, c)
		}
		if strings.HasPrefix(c, "tool_call_start:") {
			starts = append(starts, c)
		}
	}
	assertEqualStrings(t, results, []string{"tool_call_result:call_ro_1", "tool_call_result:call_ro_2"}, "result event order")
	sort.Strings(starts)
	assertEqualStrings(t, starts, []string{"tool_call_start:call_ro_1", "tool_call_start:call_ro_2"}, "start events sorted (pairing)")
}

func TestPlannerMixedBatchSegmentation(t *testing.T) {
	runner := &concurrentSpyToolRunner{readOnly: map[string]bool{"ro_1": true, "ro_2": true}}
	mem, _ := runPlannerBatch(t, []llm.ToolCall{
		{ID: "call_ro_1", Type: "function", Function: llm.FunctionCall{Name: "ro_1", Arguments: `{}`}},
		{ID: "call_write", Type: "function", Function: llm.FunctionCall{Name: "write_tool", Arguments: `{}`}},
		{ID: "call_ro_2", Type: "function", Function: llm.FunctionCall{Name: "ro_2", Arguments: `{}`}},
	}, runner, 4)

	if got := runner.overlap.Load(); got != 0 {
		t.Fatalf("read/write overlap detected %d times, want 0", got)
	}
	if got := runner.maxCur.Load(); got > 1 {
		t.Fatalf("max concurrent = %d, want 1 (single-element segments)", got)
	}
	assertEqualStrings(t, toolMessageOrder(mem), []string{"call_ro_1", "call_write", "call_ro_2"}, "tool message order")
}

func TestPlannerParallelKillSwitch(t *testing.T) {
	runner := &concurrentSpyToolRunner{readOnly: map[string]bool{"delegate_repo": true, "delegate_chat": true}}
	_, _ = runPlannerBatch(t, []llm.ToolCall{
		{ID: "call_ro_1", Type: "function", Function: llm.FunctionCall{Name: "delegate_repo", Arguments: `{}`}},
		{ID: "call_ro_2", Type: "function", Function: llm.FunctionCall{Name: "delegate_chat", Arguments: `{}`}},
	}, runner, 1)

	if got := runner.maxCur.Load(); got != 1 {
		t.Fatalf("max concurrent with kill-switch = %d, want 1 (strict serial)", got)
	}
}
