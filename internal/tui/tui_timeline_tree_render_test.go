package tui

import (
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"

	"yagent/internal/messaging"
)

// ─────────────────────────────────────────────────────────────────────────────
//
// ─────────────────────────────────────────────────────────────────────────────

func ztEntry(id string, kind TimelineKind, delegationID, name string) *TimelineEntry {
	return &TimelineEntry{ID: id, Kind: kind, DelegationID: delegationID, Name: name}
}

func TestTimelineTreeCursorMapsDetailOffsetToEntryIndex(t *testing.T) {
	m := newTestModel()
	m.termWidth, m.termHeight = 120, 24
	m.timelineFullscreenMode = true

	ts := time.Now()
	mk := func(id string, kind TimelineKind, delegationID string) *TimelineEntry {
		e := ztEntry(id, kind, delegationID, id)
		e.Timestamp = ts
		e.Status = ToolStatusSuccess
		return e
	}

	entries := []*TimelineEntry{
		mk("dir", TimelineKindLLMCall, ""),

		mk("dir_t", TimelineKindThinking, ""),

		mk("call1", TimelineKindTool, ""),

		mk("sub_llm", TimelineKindLLMCall, "call1"),

		mk("sub_t", TimelineKindThinking, "call1"),

		mk("sub_llm2", TimelineKindLLMCall, "call1"),

		mk("tail1", TimelineKindTool, ""),

		mk("tail2", TimelineKindTool, ""),

		mk("tail3", TimelineKindTool, ""),
	}
	m.timelineEntries = entries

	rebuildTimelineTreeRows(m)
	initTimelineDetailViewport(m)

	if m.timelineDetailVP == nil || len(m.timelineDetailOffsets) != len(entries) {
		t.Fatalf("详情 viewport/offsets 未就绪: vp=%v offsets=%d entries=%d",
			m.timelineDetailVP != nil, len(m.timelineDetailOffsets), len(entries))
	}

	nestedTreeRow := -1
	for i, r := range m.timelineTreeRows {
		if r.entryIndex == 3 {
			nestedTreeRow = i
			break
		}
	}
	if nestedTreeRow < 0 {
		t.Fatalf("树行里没有 entryIndex=3: rows=%+v", m.timelineTreeRows)
	}
	if nestedTreeRow == 3 {
		t.Fatalf("期望树行下标与扁平下标错位，got==3 说明过滤未生效")
	}

	m.timelineFullscreenCursor = nestedTreeRow
	syncDetailToCursor(m)

	got := m.timelineDetailVP.YOffset()
	want := m.timelineDetailOffsets[3]

	wrong := m.timelineDetailOffsets[nestedTreeRow]

	if want >= m.timelineDetailVP.Height() {
		t.Fatalf("目标 offset(%d) 太靠前，文档不够长无法区分错位", want)
	}
	if got != want {
		t.Errorf("详情定位错位: YOffset=%d, want offsets[entryIndex=3]=%d", got, want)
	}
	if wrong != want && got == wrong {
		t.Errorf("YOffset 命中了'树行下标当扁平下标'的错误 offset=%d（应=%d）", got, want)
	}
}

func TestTimelineTreeLeftHidesThinkingRightKeepsFullText(t *testing.T) {
	const marker = "THEMARKER_zz_thinking_full_text"

	m := newTestModel()
	m.termWidth, m.termHeight = 240, 60
	m.timelineFullscreenMode = true

	ts := time.Now()
	dir := ztEntry("dir", TimelineKindLLMCall, "", "llm_call")
	dir.Timestamp = ts
	dir.Status = ToolStatusSuccess
	think := ztEntry("dir_think", TimelineKindThinking, "", "thinking")
	think.Timestamp = ts

	m.timelineEntries = []*TimelineEntry{dir, think}

	m.logEntries = append(m.logEntries, logEntry{
		eventType: "thinking",
		timestamp: ts,
		content:   marker,
	})

	rebuildTimelineTreeRows(m)
	initTimelineDetailViewport(m)

	m.timelineFullscreenCursor = 0
	syncDetailToCursor(m)

	layout := computeTimelineLayout(m.termWidth, m.termHeight)
	left := renderTimelineFullscreenList(m, layout.LeftW, layout.ContentH)
	right := m.timelineDetailVP.View()

	if strings.Contains(left, marker) {
		t.Errorf("左列不应含被过滤的 Thinking 正文，却含 marker: %q", left)
	}
	if !strings.Contains(right, marker) {
		t.Errorf("右列详情应含合并的 Thinking 全文 marker，实际未含:\n%s", right)
	}
	if strings.Contains(left, "dir_think") {
		t.Errorf("左列不应出现 thinking 条目名 dir_think: %q", left)
	}
}

func TestTimelineFullscreenTreeWidthMatrix(t *testing.T) {
	widths := []int{30, 40, 60, 80, 100, 120, 240}
	heights := []int{20, 24, 40, 60}

	for _, w := range widths {
		for _, h := range heights {
			m := newTestModel()
			m.termWidth, m.termHeight = w, h
			m.timelineFullscreenMode = true
			m.timelineEntries = []*TimelineEntry{
				ztEntry("dir", TimelineKindLLMCall, "", "llm_call"),
				ztEntry("call1", TimelineKindTool, "", "delegate_coding"),
				ztEntry("sub", TimelineKindLLMCall, "call1", "read_file"),
				ztEntry("sub2", TimelineKindLLMCall, "call1", "search_by_regex"),
				ztEntry("deep", TimelineKindTool, "call1", "run_bash"),
			}
			rebuildTimelineTreeRows(m)
			initTimelineDetailViewport(m)

			v := renderTimelineFullscreenView(m)
			if !v.AltScreen {
				t.Fatalf("w%d_h%d: AltScreen=false", w, h)
			}
			for _, line := range strings.Split(v.Content, "\n") {
				if got := lipgloss.Width(line); got > w {
					t.Fatalf("w%d_h%d: 行宽 %d > %d，行=%q", w, h, got, w, line)
				}
			}
		}
	}
}

func TestTimelineFullscreenTreeConsumesTaskEvents(t *testing.T) {
	m := newTestModel()
	m.termWidth, m.termHeight = 120, 40
	m.timelineFullscreenMode = true
	m.timelineFullscreenFocus = "list"
	rebuildTimelineTreeRows(m)
	initTimelineDetailViewport(m)
	m.taskRunning = true

	before := len(m.logEntries)
	updated, cmd := m.Update(taskEventMsg{event: &messaging.MessageEvent{
		Type:      messaging.EventType("info"),
		From:      "coding_agent",
		Content:   "hello while fullscreen",
		Timestamp: time.Now(),
	}})
	got := updated.(*model)

	if !got.timelineFullscreenMode {
		t.Fatalf("全屏模式应在全事件消费后保持 true")
	}
	if cmd == nil {
		t.Fatalf("taskEventMsg 必须续监听，cmd 不应为 nil")
	}
	if len(got.logEntries) <= before {
		t.Fatalf("事件应被消费进日志（logEntries 未增长），before=%d after=%d", before, len(got.logEntries))
	}
}

func TestTimelineFullscreenOpenWithEmptyEntries(t *testing.T) {
	m := newTestModel()
	m.termWidth, m.termHeight = 80, 24
	m.timelineEntries = nil

	m.toggleTimelineFullscreen()

	if !m.timelineFullscreenMode {
		t.Fatalf("toggle 后应进入全屏")
	}
	if m.timelineFullscreenCursor != 0 {
		t.Errorf("空树 cursor 应为 0, got %d", m.timelineFullscreenCursor)
	}
	if len(m.timelineTreeRows) != 0 {
		t.Errorf("空 entries 应派生 0 行, got %d", len(m.timelineTreeRows))
	}
	v := renderTimelineFullscreenView(m)
	if !v.AltScreen {
		t.Errorf("空树全屏视图 AltScreen 应为 true")
	}
}
