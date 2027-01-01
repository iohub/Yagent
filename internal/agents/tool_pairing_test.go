package agents

//
//

import (
	"context"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/memory"
)

const (
	pairedCallID    = "call_delegate_coding_1"
	staleOutput     = "Error: context canceled"
	resumedOutput   = "RESUMED DELIVERABLE: added the gate to executor.go:375"
	pausedIndicator = "PRE-PAUSE OUTPUT (must not survive)"
)

func duplicateCallOutputs() []llm.Message {
	return []llm.Message{
		{Role: llm.RoleUser, Content: "implement the pause gate"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{
			ID:       pairedCallID,
			Type:     "function",
			Function: llm.FunctionCall{Name: "delegate_coding", Arguments: `{"task":"implement the pause gate"}`},
		}}},
		{Role: llm.RoleTool, ToolCallID: pairedCallID, ToolName: "delegate_coding", Content: staleOutput},
		{Role: llm.RoleTool, ToolCallID: pairedCallID, ToolName: "delegate_coding", Content: resumedOutput},
	}
}

func soleOutputFor(t *testing.T, msgs []llm.Message, callID string) string {
	t.Helper()
	var got []string
	for _, m := range msgs {
		if m.Role == llm.RoleTool && m.ToolCallID == callID {
			got = append(got, m.Content)
		}
	}
	if len(got) != 1 {
		t.Fatalf("call_id=%s 归一化后剩 %d 条 output，want 1: %q", callID, len(got), got)
	}
	return got[0]
}

func TestToolPairingNormalizersAgreeOnDuplicateOutput(t *testing.T) {
	if n := len(duplicateCallOutputs()); n != 4 {
		t.Fatalf("fixture = %d messages, want 4", n)
	}

	llmSide := soleOutputFor(t, llm.NormalizeMessages(duplicateCallOutputs()), pairedCallID)
	directorSide := soleOutputFor(t, validateAndRepairToolCallPairs(duplicateCallOutputs()), pairedCallID)
	readerSide := readBackRolledOutput(t)

	if llmSide != resumedOutput {
		t.Errorf("llm.NormalizeMessages 选中的不是后写的那条: got %q, want %q", llmSide, resumedOutput)
	}
	if directorSide != resumedOutput {
		t.Errorf("validateAndRepairToolCallPairs 选中的不是后写的那条: got %q, want %q", directorSide, resumedOutput)
	}
	if readerSide != resumedOutput {
		t.Errorf("ReadRolloutMemory 选中的不是后写的那条: got %q, want %q", readerSide, resumedOutput)
	}
	if llmSide != directorSide || directorSide != readerSide {
		t.Errorf("三条归一化路径结果不一致:\n  llm=%q\n  director=%q\n  reader=%q", llmSide, directorSide, readerSide)
	}
}

func readBackRolledOutput(t *testing.T) string {
	t.Helper()

	w, err := memory.NewRolloutWriter("pairing-agreement-agent", "task-pairing-agreement", "pairing-agreement-test")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}
	path := w.FilePath()
	ctx := memory.WithRolloutWriter(context.Background(), w)
	_ = ctx

	for _, msg := range duplicateCallOutputs() {
		items := memory.LLMMessageToResponseItems(msg, w.NextMessageID())
		for _, item := range items {
			if werr := w.WriteResponseItem(item); werr != nil {
				w.Close()
				t.Fatalf("write rollout item: %v", werr)
			}
		}
	}
	if cerr := w.Close(); cerr != nil {
		t.Fatalf("close rollout: %v", cerr)
	}

	mem, info, rerr := memory.ReadRolloutMemory(path, memory.DefaultRolloutReadOptions())
	if rerr != nil {
		t.Fatalf("ReadRolloutMemory: %v", rerr)
	}
	if info.SupersededOutputs != 1 {
		t.Errorf("SupersededOutputs = %d, want 1（读盘侧必须把后到的 output 记成覆盖而非丢弃）", info.SupersededOutputs)
	}
	if info.DroppedOrphanOutputs != 0 {
		t.Errorf("DroppedOrphanOutputs = %d, want 0（last-wins 不是孤儿丢弃）", info.DroppedOrphanOutputs)
	}
	if len(info.DanglingToolCalls) != 0 {
		t.Errorf("DanglingToolCalls = %+v, want 0（该 call 最终有了结果，不该再算悬空）", info.DanglingToolCalls)
	}
	return soleOutputFor(t, mem.ToMessages(), pairedCallID)
}

func TestToolPairingStaleOutputSurvivesWhenNeverSuperseded(t *testing.T) {
	single := []llm.Message{
		{Role: llm.RoleUser, Content: "task"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{
			ID:       pairedCallID,
			Type:     "function",
			Function: llm.FunctionCall{Name: "delegate_coding", Arguments: `{}`},
		}}},
		{Role: llm.RoleTool, ToolCallID: pairedCallID, Content: pausedIndicator},
	}

	for name, msgs := range map[string][]llm.Message{
		"llm":      llm.NormalizeMessages(single),
		"director": validateAndRepairToolCallPairs(single),
	} {
		if got := soleOutputFor(t, msgs, pairedCallID); got != pausedIndicator {
			t.Errorf("%s 侧改写了唯一一条 output: got %q, want %q", name, got, pausedIndicator)
		}
	}
}
