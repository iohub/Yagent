package tui

// tui_stream_discard_test.go — ai_stream_discard 的闸门。
//
// 执行侧在"生成途中被 steering 打断"时不发 ai_stream_end 而发 ai_stream_discard：
// 那条流式条目是一段已经被推翻的正文，必须从 transcript 里整条消失（连同槽表一起），
// 而不是像 ai_stream_end 那样留着等 ai_response 来改写。

import (
	"strings"
	"testing"
)

// assertStreamSlotsEmpty 断言三张槽表都空了：active / completed / 节流缓冲。
func assertStreamSlotsEmpty(t *testing.T, m *model) {
	t.Helper()
	if n := len(m.aiStreamActiveEntries); n != 0 {
		t.Errorf("aiStreamActiveEntries 还剩 %d 项: %v", n, m.aiStreamActiveEntries)
	}
	if n := len(m.aiStreamCompletedEntries); n != 0 {
		t.Errorf("aiStreamCompletedEntries 还剩 %d 项: %v", n, m.aiStreamCompletedEntries)
	}
	if n := len(m.aiChunkBuffers); n != 0 {
		t.Errorf("aiChunkBuffers 还剩 %d 项（攒着会随 tab 切换被带走）", n)
	}
}

// TestStreamDiscardRemovesPartialEntry 主路径：start → chunk*（落地进条目）→ discard 之后
// 条目整条消失、槽表清空、视口里也看不到那段被放弃的正文。
func TestStreamDiscardRemovesPartialEntry(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	m = feedEvent(m, buildEvent("ai_stream_start", "director", ""))
	for i := 0; i < aiChunkRenderThreshold+1; i++ {
		m = zzFeedChunk(t, m, "director", "被放弃的半截正文")
	}
	if len(m.logEntries) != 1 {
		t.Fatalf("流式条目数 = %d, want 1", len(m.logEntries))
	}
	if !strings.Contains(m.logEntries[0].streamContent, "被放弃的半截正文") {
		t.Fatalf("前置条件不成立：节流缓冲没落地进条目（%q）", m.logEntries[0].streamContent)
	}
	if _, ok := m.aiStreamActiveEntries["director"]; !ok {
		t.Fatal("ai_stream_start 之后槽位里没有 director")
	}

	m = feedEvent(m, buildEvent("ai_stream_discard", "director", map[string]interface{}{"agent": "director"}))

	if len(m.logEntries) != 0 {
		t.Errorf("丢弃之后还剩 %d 条日志，want 0：%+v", len(m.logEntries), m.logEntries)
	}
	assertStreamSlotsEmpty(t, m)

	// 渲染出来的正文里也不许再看到它（contentParts / 视口缓存都要跟着作废）。
	view := stripANSI(m.View().Content)
	if strings.Contains(view, "被放弃的半截正文") {
		t.Errorf("视图里还看得到被放弃的正文:\n%s", view)
	}
	if len(m.contentParts) != len(m.logEntries) {
		t.Errorf("contentParts 与 logEntries 长度失配: %d vs %d", len(m.contentParts), len(m.logEntries))
	}
}

// TestStreamDiscardWithoutSlotIsNoop 钉住"没有对应活动槽也要安全 no-op"：中断可能发生在
// ai_stream_start 之前（那一条被总线丢了），也可能槽已经被清掉。不 panic、不追加垃圾。
func TestStreamDiscardWithoutSlotIsNoop(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	before := len(m.logEntries)

	m = feedEvent(m, buildEvent("ai_stream_discard", "nobody", map[string]interface{}{"agent": "nobody"}))

	if len(m.logEntries) != before {
		t.Errorf("无槽位的 discard 往 transcript 追加了垃圾: %d → %d", before, len(m.logEntries))
	}
	assertStreamSlotsEmpty(t, m)
}

// TestStreamDiscardRemapsOtherSlots 钉住"删条目之后下标表必须重排"：两条并发流（Director
// 自己的下标 0 + 委派子 Agent 的下标 1），丢掉前一条之后，后一条的槽位下标要减一 ——
// 不重排的话后续 chunk 会落进一条不存在的下标（丢字）或者别人的条目（串台）。
func TestStreamDiscardRemapsOtherSlots(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	m = feedEvent(m, buildEvent("ai_stream_start", "director", ""))
	m = feedEvent(m, streamEvent("ai_stream_start", "Coding", "call_x", nil))
	if len(m.logEntries) != 2 {
		t.Fatalf("流式条目数 = %d, want 2", len(m.logEntries))
	}

	m = feedEvent(m, buildEvent("ai_stream_discard", "director", map[string]interface{}{"agent": "director"}))

	if len(m.logEntries) != 1 {
		t.Fatalf("丢弃后条目数 = %d, want 1", len(m.logEntries))
	}
	if m.logEntries[0].agentName != "Coding" {
		t.Fatalf("幸存的条目 = %q, want Coding", m.logEntries[0].agentName)
	}
	if idx, ok := m.aiStreamActiveEntries["Coding#call_x"]; !ok || idx != 0 {
		t.Fatalf("Coding#call_x 的下标 = %d (ok=%v), want 0（删条目后必须重排）", idx, ok)
	}

	for i := 0; i < aiChunkRenderThreshold+1; i++ {
		m = feedEvent(m, streamEvent("ai_chunk", "Coding", "call_x", "KEEP_ME"))
	}
	if got := m.logEntries[0].streamContent; !strings.Contains(got, "KEEP_ME") {
		t.Errorf("Coding 的 chunk 没落进自己的条目：%q", got)
	}
	if len(m.aiStreamActiveEntries) == 1 && m.aiStreamActiveEntries["Coding#call_x"] == 0 {
		return
	}
	t.Errorf("槽表状态异常: %v", m.aiStreamActiveEntries)
}
