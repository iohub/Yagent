package agents

//
//

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"yagent/internal/agents/director"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/tools"
)

type plannerTerminalEvent struct {
	kind       string // task_complete | turn_aborted
	stopReason string // memory.StopKind*
	reason     string
}

func readPlannerTerminalEvents(t *testing.T, path string) []plannerTerminalEvent {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读 rollout %s: %v", path, err)
	}
	var out []plannerTerminalEvent
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var env struct {
			Type    string `json:"type"`
			Payload struct {
				Type       string `json:"type"`
				Reason     string `json:"reason"`
				StopReason string `json:"stop_reason"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			t.Fatalf("rollout 行不是合法 JSON: %q err=%v", line, err)
		}
		if env.Type != "event_msg" {
			continue
		}
		if env.Payload.Type != "task_complete" && env.Payload.Type != "turn_aborted" {
			continue
		}
		out = append(out, plannerTerminalEvent{
			kind:       env.Payload.Type,
			stopReason: env.Payload.StopReason,
			reason:     env.Payload.Reason,
		})
	}
	return out
}

type plannerExitEngine struct {
	mu         sync.Mutex
	script     []*llm.Response
	repeatLast bool
	err        error

	cancelDuringRun func()
	calls           int
}

func (e *plannerExitEngine) fireCancelOnce() {
	e.mu.Lock()
	hook := e.cancelDuringRun
	e.cancelDuringRun = nil
	e.mu.Unlock()
	if hook != nil {
		hook()
	}
}

func (e *plannerExitEngine) GenerateContent(ctx context.Context, _ []llm.Message, _ []llm.ToolDef, _ *llm.CallOptions) (*llm.Response, error) {
	e.fireCancelOnce()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if e.err != nil {
		return nil, e.err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.calls >= len(e.script) {
		if e.repeatLast && len(e.script) > 0 {
			return e.script[len(e.script)-1], nil
		}
		return nil, fmt.Errorf("plannerExitEngine: 脚本只有 %d 条，第 %d 次调用没有回复", len(e.script), e.calls+1)
	}
	resp := e.script[e.calls]
	e.calls++
	return resp, nil
}

func (e *plannerExitEngine) Model() string         { return "planner-exit-mock" }
func (e *plannerExitEngine) CloseIdleConnections() {}

type plannerExitCase struct {
	name      string
	maxSteps  int
	toolNames []string

	panicTool string

	script     []*llm.Response
	repeatLast bool
	llmErr     error
	failPrompt bool

	cancelCtx bool

	wantKind string // task_complete | turn_aborted
	wantStop string // memory.StopKind*
}

func runPlannerExit(t *testing.T, c plannerExitCase) (director.PlanResult, error, []plannerTerminalEvent, *memory.ConversationMemory) {
	t.Helper()

	w, err := memory.NewRolloutWriter("director", "planner-exit-"+c.name, "planner-exit-test")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer 不可用: %v", err)
	}

	adapters := make([]*tools.Adapter, 0, len(c.toolNames)+1)
	for _, name := range c.toolNames {
		tool := name
		body := func(context.Context, map[string]interface{}) (interface{}, error) {
			if strings.HasPrefix(tool, "delegate_") {
				return "SUBAGENT_RESULT", nil
			}
			return map[string]interface{}{"finished": true, "reason": "done"}, nil
		}
		if c.panicTool == tool {
			body = func(context.Context, map[string]interface{}) (interface{}, error) { panic("boom") }
		}
		adapters = append(adapters, tools.NewAdapter(tool, "mock "+tool, body))
	}

	agent := &DirectorAgent{
		surface:                  tools.NewSurfaceFromAdapters("test-agent", adapters...),
		maxParallelReadOnlyTools: NormalizeMaxParallelReadOnlyTools(4),
		delegateIdleTimeout:      10 * time.Second,
	}
	state := &director.RunState{MaxSteps: c.maxSteps}

	prompts := func(context.Context, director.PromptInput) (string, error) { return "SYSTEM_PROMPT", nil }
	if c.failPrompt {
		prompts = func(context.Context, director.PromptInput) (string, error) {
			return "", errors.New("prompt template missing")
		}
	}

	engine := &plannerExitEngine{script: c.script, repeatLast: c.repeatLast, err: c.llmErr}

	ctx := context.Background()
	if c.cancelCtx {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		//
		engine.cancelDuringRun = cancel
	}

	cfg := director.PlannerConfig{
		LLM:                      engine,
		Rollout:                  w,
		Tools:                    newDirectorToolRunner(agent, state),
		Prompts:                  prompts,
		MaxSteps:                 c.maxSteps,
		LLMTimeout:               30 * time.Second,
		ToolTimeout:              30 * time.Second,
		MaxParallelReadOnlyTools: agent.maxParallelReadOnlyTools,
		IsParallelizableTool:     agent.isToolParallelizable,
	}

	mem := memory.NewConversationMemory(128)
	mem.AddHumanMessage("task input")

	res, runErr := director.NewPlanner(cfg, state).Run(ctx, director.PlanInput{Input: "task input", Mem: mem})
	return res, runErr, readPlannerTerminalEvents(t, w.FilePath()), mem
}

func TestPlanner_EveryExitPathWritesExactlyOneTerminal(t *testing.T) {
	cases := []plannerExitCase{
		{
			name: "plain_text", maxSteps: 5,
			toolNames: []string{"delegate_alpha"},
			script: []*llm.Response{
				makeToolCallResponse("delegate_alpha", `{"task":"go"}`),
				newTextResponse("FINAL_ANSWER"),
			},
			wantKind: "task_complete", wantStop: memory.StopKindPlainText,
		},
		{
			name: "agent_exit", maxSteps: 5,
			toolNames: []string{"agent_exit"},
			script:    []*llm.Response{makeToolCallResponse("agent_exit", `{"reason":"done"}`)},
			wantKind:  "task_complete", wantStop: memory.StopKindAgentExit,
		},
		{
			name: "max_steps", maxSteps: 2, repeatLast: true,
			toolNames: []string{"delegate_alpha"},
			script:    []*llm.Response{makeToolCallResponse("delegate_alpha", `{"task":"go"}`)},
			wantKind:  "turn_aborted", wantStop: memory.StopKindMaxSteps,
		},
		{
			name: "llm_error", maxSteps: 3,
			llmErr:   errors.New("provider exploded"),
			wantKind: "turn_aborted", wantStop: memory.StopKindLLMError,
		},
		{
			name: "cancelled", maxSteps: 3, cancelCtx: true,
			wantKind: "turn_aborted", wantStop: memory.StopKindCancelled,
		},
		{
			name: "prompts_error", maxSteps: 3, failPrompt: true,
			wantKind: "turn_aborted", wantStop: memory.StopKindUnaccounted,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, runErr, events, _ := runPlannerExit(t, c)

			if len(events) != 1 {
				t.Fatalf("终止事件 = %d 条, want 恰好 1 条: %+v", len(events), events)
			}
			got := events[0]
			if got.kind != c.wantKind {
				t.Errorf("终止事件类型 = %q, want %q", got.kind, c.wantKind)
			}
			if got.stopReason != c.wantStop {
				t.Errorf("stop_reason = %q, want %q（runErr=%v, res=%+v）", got.stopReason, c.wantStop, runErr, res)
			}
		})
	}
}
