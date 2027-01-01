package tui

import (
	"testing"
	"time"
)

//

func TestTimelineEntryCarriesDelegationCoordinates(t *testing.T) {
	cases := []struct {
		name    string
		typ     string
		content interface{}
	}{
		{"llm_call_start", "llm_call_start", map[string]interface{}{"model": "test-model"}},
		{"thinking", "thinking", "一段思考"},
		{"commit_context", "commit_context_loaded", map[string]interface{}{"count": float64(3)}},
		{"rule", "context_compressed", map[string]interface{}{
			"original_tokens": 9000, "compressed_tokens": 6000, "saved_tokens": 3000}},
		{"emergency", "context_emergency_compressed", map[string]interface{}{
			"original_tokens": 9000, "compressed_tokens": 6000, "saved_tokens": 3000}},
		{"ultimate", "context_ultimate_compressed", map[string]interface{}{
			"original_tokens": 9000, "compressed_tokens": 6000, "saved_tokens": 3000}},
		{"tool_call_start", "tool_call_start", map[string]interface{}{
			"tool_name": "read_file", "tool_call_id": "call_tool_1", "arguments": `{"path":"a.go"}`}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestModel()
			e := buildEvent(tc.typ, "Coding", tc.content)
			e.DelegationID = "call_delegate_1"
			feedEvent(m, e)

			if len(m.timelineEntries) != 1 {
				t.Fatalf("%s 没有产出时间线条目（共 %d 条）—— 该分支本身没跑到，坐标断言就是空跑",
					tc.name, len(m.timelineEntries))
			}
			got := m.timelineEntries[0]
			if got.Agent != "Coding" {
				t.Errorf("%s 的 Agent = %q, want \"Coding\"（构造点漏填 msg.event.From）", tc.name, got.Agent)
			}
			if got.DelegationID != "call_delegate_1" {
				t.Errorf("%s 的 DelegationID = %q, want \"call_delegate_1\"（构造点漏填 event.DelegationID）",
					tc.name, got.DelegationID)
			}
		})
	}
}

func TestDirectorOwnEventsCarryEmptyDelegation(t *testing.T) {
	m := newTestModel()
	e := buildEvent("tool_call_start", "director", map[string]interface{}{
		"tool_name": "read_file", "tool_call_id": "call_own_1", "arguments": `{"path":"a.go"}`})
	feedEvent(m, e)

	if len(m.timelineEntries) != 1 {
		t.Fatalf("条目数 = %d, want 1", len(m.timelineEntries))
	}
	if got := m.timelineEntries[0].DelegationID; got != "" {
		t.Errorf("DelegationID = %q, want 空（Director 的调用不属于任何一轮委派）", got)
	}
	if got := m.timelineEntries[0].Agent; got != "director" {
		t.Errorf("Agent = %q, want \"director\"", got)
	}
}

func TestParallelSameToolDoesNotMergeAcrossDelegations(t *testing.T) {
	m := newTestModel()
	for i, delegation := range []string{"call_coding_a", "call_coding_b"} {
		e := buildEvent("tool_call_start", "Coding", map[string]interface{}{
			"tool_name":    "read_file",
			"tool_call_id": "call_tool_1",
			"arguments":    `{"path":"a.go"}`,
		})
		e.DelegationID = delegation
		e.Timestamp = time.Now().Add(time.Duration(i) * time.Second)
		feedEvent(m, e)
	}

	if len(m.timelineEntries) != 2 {
		names := make([]string, 0, len(m.timelineEntries))
		for _, te := range m.timelineEntries {
			names = append(names, te.Name)
		}
		t.Fatalf("条目数 = %d, want 2 —— 不同轮委派的同名工具被合并成了一个节点：%v",
			len(m.timelineEntries), names)
	}
	if m.timelineEntries[0].MergedCount() != 1 || m.timelineEntries[1].MergedCount() != 1 {
		t.Errorf("两条都该只有自己：×%d 与 ×%d",
			m.timelineEntries[0].MergedCount(), m.timelineEntries[1].MergedCount())
	}
}

func TestSameDelegationStillMergesSameTool(t *testing.T) {
	m := newTestModel()
	for i, id := range []string{"call_tool_1", "call_tool_2"} {
		e := buildEvent("tool_call_start", "Coding", map[string]interface{}{
			"tool_name":    "read_file",
			"tool_call_id": id,
			"arguments":    `{"path":"a.go"}`,
		})
		e.DelegationID = "call_coding_a"
		e.Timestamp = time.Now().Add(time.Duration(i) * time.Second)
		feedEvent(m, e)
	}

	if len(m.timelineEntries) != 1 {
		t.Fatalf("条目数 = %d, want 1（同一轮的连续同类工具必须合并）", len(m.timelineEntries))
	}
	if got := m.timelineEntries[0].MergedCount(); got != 2 {
		t.Errorf("MergedCount = %d, want 2", got)
	}
}

func TestLLMCallEndClosesOwnAgentRow(t *testing.T) {
	m := newTestModel()

	start := func(agent, delegation string) {
		e := buildEvent("llm_call_start", agent, map[string]interface{}{"model": "m"})
		e.DelegationID = delegation
		e.Timestamp = time.Now()
		feedEvent(m, e)
	}
	start("Coding", "call_a")
	start("Repo", "call_b")
	if n := len(m.timelineEntries); n != 2 {
		t.Fatalf("条目数 = %d, want 2", n)
	}

	end := buildEvent("llm_call_end", "Coding", map[string]interface{}{"model": "m"})
	end.DelegationID = "call_a"
	end.Metadata = map[string]interface{}{"duration_seconds": 2.5}
	feedEvent(m, end)

	if got := m.timelineEntries[0].Status; got != ToolStatusSuccess {
		t.Errorf("Coding 那一行 Status = %v, want Success", got)
	}
	if got := m.timelineEntries[0].Duration; got != 2500*time.Millisecond {
		t.Errorf("Coding 那一行 Duration = %v, want 2.5s", got)
	}
	if got := m.timelineEntries[1].Status; got != ToolStatusRunning {
		t.Errorf("Repo 那一行被别人的 llm_call_end 关掉了：Status = %v, want 仍是 Running", got)
	}
}

func TestAddTimelineEntryInvalidatesPanelCache(t *testing.T) {
	m := newTestModel()
	m.timelineCacheKey = "stale"
	m.addTimelineEntry(&TimelineEntry{ID: "x", Kind: TimelineKindTool, Name: "read_file"})
	if m.timelineCacheKey != "" {
		t.Errorf("timelineCacheKey = %q, want 空（新条目必须让浮层缓存作废）", m.timelineCacheKey)
	}
	if n := len(m.timelineEntries); n != 1 {
		t.Fatalf("条目数 = %d, want 1", n)
	}
}
