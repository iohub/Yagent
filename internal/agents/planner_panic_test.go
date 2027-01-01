package agents

//
//
//

import (
	"strings"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/memory"
)

func TestPlanner_AgentExitPanicNotTerminal(t *testing.T) {
	c := plannerExitCase{
		name:       "agent_exit_panic",
		maxSteps:   3,
		toolNames:  []string{"agent_exit"},
		panicTool:  "agent_exit",
		script:     []*llm.Response{makeToolCallResponse("agent_exit", `{"reason":"done"}`)},
		repeatLast: true,
		wantKind:   "turn_aborted", wantStop: memory.StopKindMaxSteps,
	}

	res, runErr, events, mem := runPlannerExit(t, c)

	if res.StopReason == "agent_exit" {
		t.Errorf("StopReason = %q, want 非 agent_exit：一次 panic 的工具执行被冒领成任务完成", res.StopReason)
	}
	if res.Text == "Task completed successfully" {
		t.Errorf("Text = %q, want 模型真正给出的答案（硬编的成功文案不该由崩溃路径交回）", res.Text)
	}

	if len(events) != 1 {
		t.Fatalf("终止事件 = %d 条, want 恰好 1 条: %+v", len(events), events)
	}
	got := events[0]

	if isSuccessKind(got.stopReason) {
		t.Errorf("rollout stop_reason = %q, want 失败类（panic 不该记成成功）", got.stopReason)
	}
	if got.kind != c.wantKind || got.stopReason != c.wantStop {
		t.Errorf("终止事件 = %s/%s, want %s/%s（runErr=%v, res=%+v）",
			got.kind, got.stopReason, c.wantKind, c.wantStop, runErr, res)
	}

	receipts := toolResults(mem)
	if len(receipts) != c.maxSteps {
		t.Fatalf("tool 回执数 = %d, want %d（每一步的 panic 都该各有一条配对回执）：%q",
			len(receipts), c.maxSteps, receipts)
	}
	for i, r := range receipts {
		if !strings.Contains(r, "Error: panic: boom") {
			t.Errorf("第 %d 条 tool 回执 = %q, want 含 \"Error: panic: boom\"", i, r)
		}
	}
}
