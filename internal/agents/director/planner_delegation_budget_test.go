package director

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"yagent/internal/llm"
)

func delegationBudgetPlanner(t *testing.T, budget int) (*Planner, *fakePlannerLLM, *fakePlannerTools, *RunState) {
	t.Helper()
	eng := &fakePlannerLLM{steps: []fakeLLMStep{
		{resp: toolCallResp("call-d1", "delegate_sub_agent", `{"task":"one"}`)},
		{resp: toolCallResp("call-d2", "delegate_sub_agent", `{"task":"two"}`)},
		{resp: toolCallResp("call-d3", "delegate_sub_agent", `{"task":"three"}`)},
		{resp: textResp("FINAL_ANSWER")},
	}}
	tools := &fakePlannerTools{state: newState(false), results: map[string]string{
		"delegate_sub_agent": "SUB_AGENT_OK",
	}}
	p := NewPlanner(PlannerConfig{
		LLM:                   eng,
		Tools:                 tools,
		Prompts:               func(_ context.Context, _ PromptInput) (string, error) { return "SYSTEM_PROMPT", nil },
		MaxSteps:              10,
		LLMTimeout:            30 * time.Second,
		MaxDelegationsPerTurn: budget,
	}, tools.state)
	return p, eng, tools, tools.state
}

func toolResultByCallID(t *testing.T, reqs [][]llm.Message, k int, callID string) string {
	t.Helper()
	for _, m := range reqs[k-1] {
		if m.Role == llm.RoleTool && m.ToolCallID == callID {
			return m.Content
		}
	}
	t.Fatalf("请求 #%d 里没有 tool_call_id=%s 的回执", k, callID)
	return ""
}

func TestDelegationBudget(t *testing.T) {
	t.Run("budget=0连续3次委派都不被拦", func(t *testing.T) {
		p, eng, tools, state := delegationBudgetPlanner(t, 0)

		res, err := p.Run(context.Background(), PlanInput{Input: "BUDGET_OFF_TASK"})
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		if res.StopReason != "plain_text" {
			t.Errorf("StopReason = %q, want plain_text", res.StopReason)
		}
		if len(tools.calls) != 3 {
			t.Fatalf("子 Agent 启动次数 = %d, want 3（budget=0 必须与旧行为一致）", len(tools.calls))
		}
		for i, c := range tools.calls {
			if c.Name != "delegate_sub_agent" {
				t.Errorf("calls[%d].Name = %q, want delegate_sub_agent", i, c.Name)
			}
		}
		if got := state.DelegationAttemptsUsed(); got != 3 {
			t.Errorf("DelegationAttempts = %d, want 3", got)
		}
		for _, callID := range []string{"call-d1", "call-d2", "call-d3"} {
			if got := toolResultByCallID(t, eng.requests, 4, callID); got != "SUB_AGENT_OK" {
				t.Errorf("%s 的回执 = %q, want SUB_AGENT_OK（budget=0 时不该有任何一发被拦）", callID, got)
			}
		}
	})

	t.Run("budget=2第3次被拦且不启动子Agent", func(t *testing.T) {
		const budget = 2
		p, eng, tools, state := delegationBudgetPlanner(t, budget)

		if _, err := p.Run(context.Background(), PlanInput{Input: "BUDGET_TASK"}); err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		if len(tools.calls) != 2 {
			t.Fatalf("子 Agent 启动次数 = %d, want 2（第 3 发必须根本不走到 Tools.Call）", len(tools.calls))
		}
		for i, c := range tools.calls {
			if c.CallID == "call-d3" {
				t.Errorf("calls[%d] 是被拒的 call-d3：拦截点必须在启动子 Agent 之前", i)
			}
		}
		if got := state.DelegationAttemptsUsed(); got != budget {
			t.Errorf("DelegationAttempts = %d, want %d（被拒的这一发不计数）", got, budget)
		}
		msg := toolResultByCallID(t, eng.requests, 4, "call-d3")
		for _, want := range []string{
			fmt.Sprintf("max_delegations_per_turn=%d", budget),
			fmt.Sprintf("%d of %d", budget, budget),
			"delegate_sub_agent",
			"NOT executed",
			"no sub-agent was started",
			"plain text",
			"agent_exit",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("拦截文案缺 %q：%q", want, msg)
			}
		}
		lower := strings.ToLower(msg)
		for _, banned := range []string{"retry", "try again", "later"} {
			if strings.Contains(lower, banned) {
				t.Errorf("拦截文案含诱导重发的措辞 %q：%q", banned, msg)
			}
		}
	})
}
