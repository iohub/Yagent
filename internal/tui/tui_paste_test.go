package tui

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"yagent/internal/protocol"
)

func TestPaste_LandsInAskAnswerBox(t *testing.T) {
	m, rec := askTestModel(t, 100, 30)
	m.taskRunning = true
	p := feedHelpAsk(m, "贴出报错原文", "", nil, protocol.InteractionInput)
	if !p.inputMode {
		t.Fatal("input 模式应当从输入态开始")
	}

	pasted := "panic: runtime error: invalid memory address\ngoroutine 1 [running]:"
	updated, _ := m.Update(tea.PasteMsg{Content: pasted})
	m = updated.(*model)
	if got := m.input.Value(); got != pasted {
		t.Fatalf("粘贴没有落进答案框：got %q want %q", got, pasted)
	}

	if handled, _ := m.handleAskKey("alt+s"); !handled {
		t.Fatal("alt+s 在输入态没有认领这张键")
	}
	select {
	case sent := <-rec.ch:
		if sent["response"] != pasted {
			t.Errorf("发出去的答案是 %v，want 粘贴的原文", sent["response"])
		}
		if sent["cancelled"] == true {
			t.Error("有答案的回答不该带 cancelled")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("alt+s 之后 2s 内没有发布 user_help_response")
	}
	if m.input.Value() != "" {
		t.Errorf("答完之后答案草稿没清掉: %q", m.input.Value())
	}
}
