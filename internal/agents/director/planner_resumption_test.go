package director

//

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/memory"
)

func TestPlannerCommitsResumedDelegationWithoutCallingLLM(t *testing.T) {
	mem := memory.NewConversationMemory(10)
	mem.AddHumanMessage("fix the flaky test")
	mem.AddAssistantMessage("delegating", []memory.ToolCallData{
		{ID: "call_1", Type: "function", Function: memory.ToolCallFunction{
			Name: "delegate_coding", Arguments: json.RawMessage(`{"task":"fix"}`)}},
	})
	mem.AddToolMessage("Error: context canceled", "call_1")

	eng := &fakePlannerLLM{steps: []fakeLLMStep{{resp: toolCallResp("c9", "agent_exit", `{"reason":"done"}`)}}}
	runner := &fakePlannerTools{results: map[string]string{"delegate_coding": "MUST_NOT_BE_CALLED"}}
	p := newTestPlanner(4, newState(true), eng, runner, nil, nil)

	res, err := p.Run(context.Background(), PlanInput{
		Input: "fix the flaky test",
		Mem:   mem,
		PendingResumption: &Resumption{
			DelegationID: "call_1",
			ToolName:     "delegate_coding",
			AgentName:    "coding",
			Result:       "RESUMED_DELIVERABLE",
			Degraded:     []string{"5: workspace moved"},
		},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.StopReason != "agent_exit" {
		t.Errorf("StopReason = %q, want agent_exit", res.StopReason)
	}

	if len(eng.requests) != 1 {
		t.Errorf("LLM 被调用 %d 次, want 1（恢复不该问模型）", len(eng.requests))
	}
	for _, c := range runner.calls {
		if strings.HasPrefix(c.Name, "delegate_") {
			t.Errorf("恢复阶段又执行了一次委派：%+v", c)
		}
	}

	var toolMsgs []llmMessageView
	for _, m := range mem.GetMessages() {
		if m.Type == memory.MessageTypeTool {
			toolMsgs = append(toolMsgs, llmMessageView{content: m.Content, callID: deref(m.ToolCallID)})
		}
	}
	if len(toolMsgs) != 3 {
		t.Fatalf("memory 里有 %d 条 tool 消息, want 3: %+v", len(toolMsgs), toolMsgs)
	}
	if toolMsgs[0].content != "Error: context canceled" || toolMsgs[0].callID != "call_1" {
		t.Errorf("取消时那条被改写了：%+v", toolMsgs[0])
	}
	if toolMsgs[1].content != "RESUMED_DELIVERABLE" || toolMsgs[1].callID != "call_1" {
		t.Errorf("提交的恢复结果 = %+v, want call_1 / RESUMED_DELIVERABLE", toolMsgs[1])
	}

	req := eng.requests[0]
	var seen []string
	for _, m := range req {
		if m.Role == llm.RoleTool && m.ToolCallID == "call_1" {
			seen = append(seen, m.Content)
		}
	}
	if len(seen) == 0 || seen[len(seen)-1] != "RESUMED_DELIVERABLE" {
		t.Errorf("发给模型的 call_1 结果末位 = %v, want 以 RESUMED_DELIVERABLE 结尾", seen)
	}
}

type llmMessageView struct {
	content string
	callID  string
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func TestPlannerWithoutResumptionIsUnchanged(t *testing.T) {
	mem := memory.NewConversationMemory(10)
	eng := &fakePlannerLLM{steps: []fakeLLMStep{{resp: toolCallResp("c9", "agent_exit", `{"reason":"done"}`)}}}
	p := newTestPlanner(3, newState(true), eng, &fakePlannerTools{}, nil, nil)

	if _, err := p.Run(context.Background(), PlanInput{Input: "hello", Mem: mem}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, m := range mem.GetMessages() {
		if m.Type == memory.MessageTypeTool && m.Content != "" {
			t.Fatalf("没有落点时也提交了带内容的 tool 消息：%+v", m)
		}
	}
}

func TestPlannerIgnoresResumptionWithoutCallID(t *testing.T) {
	mem := memory.NewConversationMemory(10)
	eng := &fakePlannerLLM{steps: []fakeLLMStep{{resp: toolCallResp("c9", "agent_exit", `{"reason":"done"}`)}}}
	p := newTestPlanner(3, newState(true), eng, &fakePlannerTools{}, nil, nil)

	if _, err := p.Run(context.Background(), PlanInput{
		Input:             "hello",
		Mem:               mem,
		PendingResumption: &Resumption{ToolName: "delegate_coding", Result: "ORPHAN"},
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, m := range mem.GetMessages() {
		if m.Type == memory.MessageTypeTool && m.Content == "ORPHAN" {
			t.Errorf("call_id 为空时提交了孤立的 tool 消息：%+v", m)
		}
	}
}
