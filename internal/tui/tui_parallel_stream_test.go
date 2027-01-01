package tui

//

import (
	"strings"
	"testing"

	"yagent/internal/messaging"
)

func streamEvent(typ, from, delegationID string, content interface{}) *messaging.MessageEvent {
	e := buildEvent(typ, from, content)
	e.DelegationID = delegationID
	return e
}

func TestParallelStreamsSameAgentDoNotMerge(t *testing.T) {
	m := newTestModel()

	m = feedEvent(m, streamEvent("ai_stream_start", "Coding", "call_1", nil))
	m = feedEvent(m, streamEvent("ai_stream_start", "Coding", "call_2", nil))

	for i := 0; i < 2; i++ {
		m = feedEvent(m, streamEvent("ai_chunk", "Coding", "call_1", "AAA"))
		m = feedEvent(m, streamEvent("ai_chunk", "Coding", "call_2", "BBB"))
	}
	m = feedEvent(m, streamEvent("ai_stream_end", "Coding", "call_1", nil))
	m = feedEvent(m, streamEvent("ai_stream_end", "Coding", "call_2", nil))

	got := streamEntryContents(m)
	if len(got) != 2 {
		t.Fatalf("流式条目数 = %d, want 2：%v", len(got), got)
	}
	first, second := got[0], got[1]
	if !strings.Contains(first, "AAA") || strings.Contains(first, "BBB") {
		t.Errorf("第一条流的内容 = %q, 只该有 AAA —— 两股流粘在一起了", first)
	}
	if !strings.Contains(second, "BBB") || strings.Contains(second, "AAA") {
		t.Errorf("第二条流的内容 = %q, 只该有 BBB", second)
	}
	if len(m.aiChunkBuffers) != 0 {
		t.Errorf("两条流结束后还留着 %d 个缓冲槽, want 0（槽会随 tab 切换被带走，攒着就是内存与错位）", len(m.aiChunkBuffers))
	}
}

func TestLegacyStreamsWithoutDelegationKeepOldBehavior(t *testing.T) {
	m := newTestModel()

	m = feedEvent(m, buildEvent("ai_stream_start", "Coding", nil))
	m = feedEvent(m, buildEvent("ai_stream_start", "Coding", nil))
	m = feedEvent(m, buildEvent("ai_chunk", "Coding", "AAA"))
	m = feedEvent(m, buildEvent("ai_chunk", "Coding", "BBB"))
	m = feedEvent(m, buildEvent("ai_stream_end", "Coding", nil))

	got := streamEntryContents(m)
	if len(got) != 2 {
		t.Fatalf("流式条目数 = %d, want 2", len(got))
	}
	if got[0] != "" {
		t.Errorf("第一条条目 = %q, want 空 —— 无坐标时不该出现新行为", got[0])
	}
	if got[1] != "AAABBB" {
		t.Errorf("第一条条目 = %q, want AAABBB（按名字共用一个槽）", got[1])
	}
}

func TestStreamSlotKeyShape(t *testing.T) {
	if got := streamSlotKey(&messaging.MessageEvent{DelegationID: ""}, "Coding"); got != "Coding" {
		t.Errorf("无坐标时的键 = %q, want 原名", got)
	}
	if got := streamSlotKey(&messaging.MessageEvent{DelegationID: "call_9"}, "Coding"); got != "Coding#call_9" {
		t.Errorf("有坐标时的键 = %q, want Coding#call_9", got)
	}
	if got := streamSlotKey(nil, "Coding"); got != "Coding" {
		t.Errorf("nil 事件 = %q, want 原名（不能让界面因为一条缺事件panic）", got)
	}
}

func streamEntryContents(m *model) []string {
	var out []string
	for _, le := range m.logEntries {
		if le.eventType == "ai_stream" || le.eventType == "ai_response" {
			c := le.streamContent
			if c == "" {
				c = le.content
			}
			out = append(out, c)
		}
	}
	return out
}
