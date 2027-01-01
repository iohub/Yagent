package director

import (
	"testing"

	"yagent/internal/memory"
)

func TestSeedHumanInputDedupesPrewrittenMessage(t *testing.T) {
	mem := memory.NewConversationMemory(300)
	seedHumanInput(mem, "HTTP_TASK")
	seedHumanInput(mem, "HTTP_TASK")
	if got := contentsOfType(mem, memory.MessageTypeHuman); len(got) != 1 || got[0] != "HTTP_TASK" {
		t.Errorf("human 消息 = %v, want [HTTP_TASK]（去重）", got)
	}

	mem.AddAssistantMessage("REPLY", nil)
	seedHumanInput(mem, "FOLLOW_UP")
	if got := contentsOfType(mem, memory.MessageTypeHuman); len(got) != 2 || got[1] != "FOLLOW_UP" {
		t.Errorf("human 消息 = %v, want [HTTP_TASK FOLLOW_UP]", got)
	}

	seedHumanInput(nil, "NO_MEMORY")
	if contentsOfType(nil, memory.MessageTypeHuman) != nil {
		t.Error("nil memory 不该产出消息")
	}
}

func contentsOfType(mem *memory.ConversationMemory, kind memory.MessageType) []string {
	if mem == nil {
		return nil
	}
	var out []string
	for _, m := range mem.GetMessages() {
		if m.Type == kind {
			out = append(out, m.Content)
		}
	}
	return out
}
