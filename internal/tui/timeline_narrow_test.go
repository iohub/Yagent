package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
)

// ─────────────────────────────────────────────────────────────────────────────
//
// ─────────────────────────────────────────────────────────────────────────────

func narrowTimelineEntries(n int) []*TimelineEntry {
	names := []string{"tool_alpha", "tool_bravo", "tool_charlie", "tool_delta", "tool_echo", "tool_foxtrot"}
	if n > len(names) {
		n = len(names)
	}
	base := time.Now().Add(-time.Duration(n+1) * time.Second)
	entries := make([]*TimelineEntry, 0, n)
	for i := 0; i < n; i++ {
		entries = append(entries, &TimelineEntry{
			ID:        fmt.Sprintf("t%d", i),
			Kind:      TimelineKindTool,
			Status:    ToolStatusSuccess,
			Name:      names[i],
			Duration:  time.Duration(i+1) * 100 * time.Millisecond,
			Timestamp: base.Add(time.Duration(i) * time.Second),
		})
	}
	return entries
}

func timelinePanelInnerLines(panel string) []string {
	lines := strings.Split(stripANSI(panel), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, strings.TrimSpace(strings.Trim(strings.TrimSpace(line), "│")))
	}
	return out
}

func countTimelineConnectors(lines []string) int {
	n := 0
	for _, line := range lines {
		if strings.TrimSpace(line) == "│" {
			n++
		}
	}
	return n
}

func TestNarrowTimelinePanel_ShowsOnlyOneRecentActivity(t *testing.T) {
	m := chromeTestModel(t, 100, 40)
	if m.dashboardVisible() {
		t.Fatalf("termWidth=100 时 dashboardVisible=true：夹具没落在窄屏分支上，断言会变成空跑")
	}
	m.taskRunning = true
	entries := narrowTimelineEntries(6)
	m.timelineEntries = entries

	panel := m.renderTimelinePanel(m.termWidth)
	if panel == "" {
		t.Fatal("窄屏浮层没有渲染出任何内容")
	}
	plain := stripANSI(panel)

	if got, want := lipgloss.Height(panel), narrowCollapsedCount+3; got != want {
		t.Errorf("窄屏浮层高度 = %d 行，want %d（1 条活动 + 1 行提示 + 上下边框）\n%s",
			got, want, plain)
	}

	if !strings.Contains(plain, "tool_foxtrot") {
		t.Errorf("窄屏浮层丢了最近一条活动 tool_foxtrot：\n%s", plain)
	}
	for _, gone := range []string{"tool_alpha", "tool_bravo", "tool_charlie", "tool_delta", "tool_echo"} {
		if strings.Contains(plain, gone) {
			t.Errorf("窄屏浮层多画了更早的活动 %s：\n%s", gone, plain)
		}
	}

	if n := countTimelineConnectors(timelinePanelInnerLines(panel)); n != 0 {
		t.Errorf("窄屏浮层出现 %d 行脊柱连线，说明还留着多条活动：\n%s", n, plain)
	}

	if !strings.Contains(plain, "ctrl+l") {
		t.Errorf("窄屏浮层丢了 ctrl+l 提示行：\n%s", plain)
	}
}

func TestRenderTimelineWide_CollapseStillShowsThree(t *testing.T) {
	entries := narrowTimelineEntries(6)

	out := RenderTimeline(entries, false, true, 96, nil)
	plain := stripANSI(out)

	for _, want := range []string{"tool_delta", "tool_echo", "tool_foxtrot"} {
		if !strings.Contains(plain, want) {
			t.Errorf("宽屏折叠丢了最近 3 条里的 %s：\n%s", want, plain)
		}
	}
	for _, gone := range []string{"tool_alpha", "tool_bravo", "tool_charlie"} {
		if strings.Contains(plain, gone) {
			t.Errorf("宽屏折叠不该画更早的 %s：\n%s", gone, plain)
		}
	}

	lines := strings.Split(plain, "\n")
	if got, want := len(lines), 1+defaultCollapsedCount+(defaultCollapsedCount-1); got != want {
		t.Errorf("宽屏折叠 = %d 行，want %d（顶边框 + %d 条活动 + %d 行脊柱）\n%s",
			got, want, defaultCollapsedCount, defaultCollapsedCount-1, plain)
	}
	if n := countTimelineConnectors(lines); n != defaultCollapsedCount-1 {
		t.Errorf("宽屏折叠脊柱连线 = %d 行，want %d：\n%s", n, defaultCollapsedCount-1, plain)
	}
}

func TestNarrowTimelinePanel_SingleEntry(t *testing.T) {
	m := chromeTestModel(t, 80, 24)
	m.timelineEntries = narrowTimelineEntries(1)

	panel := m.renderTimelinePanel(m.termWidth)
	if panel == "" {
		t.Fatal("单条条目时窄屏浮层渲染成了空串")
	}
	plain := stripANSI(panel)
	if got, want := lipgloss.Height(panel), narrowCollapsedCount+3; got != want {
		t.Errorf("单条条目时浮层高度 = %d 行，want %d\n%s", got, want, plain)
	}
	if !strings.Contains(plain, "tool_alpha") {
		t.Errorf("单条条目没画出来：\n%s", plain)
	}
	if !strings.Contains(plain, "ctrl+l") {
		t.Errorf("单条条目时丢了 ctrl+l 提示行：\n%s", plain)
	}
	if n := countTimelineConnectors(timelinePanelInnerLines(panel)); n != 0 {
		t.Errorf("单条条目不该有脊柱连线：\n%s", plain)
	}
}

func TestNarrowTimelinePanel_RunningEntryWins(t *testing.T) {
	t.Run("last_running", func(t *testing.T) {
		m := chromeTestModel(t, 100, 40)
		m.taskRunning = true
		entries := narrowTimelineEntries(6)
		entries[len(entries)-1].Status = ToolStatusRunning
		m.timelineEntries = entries

		plain := stripANSI(m.renderTimelinePanel(m.termWidth))
		if !strings.Contains(plain, "tool_foxtrot") {
			t.Errorf("最后一条运行中时窄屏应留下它：\n%s", plain)
		}
		if got, want := lipgloss.Height(m.renderTimelinePanel(m.termWidth)), narrowCollapsedCount+3; got != want {
			t.Errorf("浮层高度 = %d 行，want %d\n%s", got, want, plain)
		}
		for _, gone := range []string{"tool_alpha", "tool_bravo", "tool_charlie", "tool_delta", "tool_echo"} {
			if strings.Contains(plain, gone) {
				t.Errorf("窄屏多画了更早的活动 %s：\n%s", gone, plain)
			}
		}
	})

	t.Run("middle_running_beats_newer", func(t *testing.T) {
		m := chromeTestModel(t, 100, 40)
		m.taskRunning = true
		entries := narrowTimelineEntries(6)
		entries[2].Status = ToolStatusRunning

		m.timelineEntries = entries

		panel := m.renderTimelinePanel(m.termWidth)
		plain := stripANSI(panel)
		if !strings.Contains(plain, "tool_charlie") {
			t.Errorf("运行中的 tool_charlie 应优先占唯一的那个名额：\n%s", plain)
		}
		for _, gone := range []string{"tool_alpha", "tool_bravo", "tool_delta", "tool_echo", "tool_foxtrot"} {
			if strings.Contains(plain, gone) {
				t.Errorf("窄屏多画了活动 %s（名额只有一个）：\n%s", gone, plain)
			}
		}
		if got, want := lipgloss.Height(panel), narrowCollapsedCount+3; got != want {
			t.Errorf("浮层高度 = %d 行，want %d（运行中条目也只占一行+提示行+边框）\n%s", got, want, plain)
		}
	})
}
