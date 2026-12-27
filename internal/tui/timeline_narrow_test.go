package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
)

// ─────────────────────────────────────────────────────────────────────────────
// 窄屏时间线浮层的条数语义。
//
// 窄屏（termWidth < 120，侧栏不可见）时正文下面是 renderTimelinePanel 渲染的浮层，
// 它只留一条最近活动（RenderTimelineNarrow，narrowCollapsedCount=1）：浮层的每一行
// 都是从正文里扣出来的，而窄终端的正文本来就最窄。
// 宽屏侧栏 Activity 段（tui_dashboard.go 的 RenderTimeline）继续留 3 条
// （defaultCollapsedCount）：那里是和 token/⧗/⧉ 四段抢的是侧栏内部的行，不占正文。
// 本文件同时钉住两侧：窄屏变 1 条、宽屏不回退。
// ─────────────────────────────────────────────────────────────────────────────

// narrowTimelineEntries 造 n（<=6）条名字互不相同的已完成工具条目：
// 名字可辨认才能断言"留下的到底是哪一条、其余的是否真的没画"。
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

// timelinePanelInnerLines 去色并剥掉浮层的圆角外框与两侧留白，得到"内容行"。
// 脊柱行剥完就只剩一个 "│"，据此能认出节点之间的连线。
func timelinePanelInnerLines(panel string) []string {
	lines := strings.Split(stripANSI(panel), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, strings.TrimSpace(strings.Trim(strings.TrimSpace(line), "│")))
	}
	return out
}

// countTimelineConnectors 数内容里的脊柱行（节点之间的 │）。
func countTimelineConnectors(lines []string) int {
	n := 0
	for _, line := range lines {
		if strings.TrimSpace(line) == "│" {
			n++
		}
	}
	return n
}

// TestNarrowTimelinePanel_ShowsOnlyOneRecentActivity 窄屏浮层只展示最近一条活动：
// 事件行恰好 1 行（+ ctrl+l 提示行 + 上下边框），更早的 5 条一条都不许出现，
// 也不许残留脊柱连线。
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

	// 1 条活动 + 1 行 ctrl+l 提示 + 上下圆角边框 = narrowCollapsedCount + 3。
	if got, want := lipgloss.Height(panel), narrowCollapsedCount+3; got != want {
		t.Errorf("窄屏浮层高度 = %d 行，want %d（1 条活动 + 1 行提示 + 上下边框）\n%s",
			got, want, plain)
	}

	// 最近一条（tool_foxtrot）留在面板里，其余 5 条一条都不许出现。
	if !strings.Contains(plain, "tool_foxtrot") {
		t.Errorf("窄屏浮层丢了最近一条活动 tool_foxtrot：\n%s", plain)
	}
	for _, gone := range []string{"tool_alpha", "tool_bravo", "tool_charlie", "tool_delta", "tool_echo"} {
		if strings.Contains(plain, gone) {
			t.Errorf("窄屏浮层多画了更早的活动 %s：\n%s", gone, plain)
		}
	}

	// 脊柱行只在多于一条活动时才存在。
	if n := countTimelineConnectors(timelinePanelInnerLines(panel)); n != 0 {
		t.Errorf("窄屏浮层出现 %d 行脊柱连线，说明还留着多条活动：\n%s", n, plain)
	}

	// 提示行（ctrl+l 展开全屏）必须在：单条活动不能把入口一起砍掉。
	if !strings.Contains(plain, "ctrl+l") {
		t.Errorf("窄屏浮层丢了 ctrl+l 提示行：\n%s", plain)
	}
}

// TestRenderTimelineWide_CollapseStillShowsThree 同一批条目走宽屏入口（侧栏 Activity 段
// 的 RenderTimeline）仍按 defaultCollapsedCount 折叠成 3 条 —— 窄屏改造不许把宽屏
// 侧栏一起改掉（那条路径占的是侧栏内部的行，不占正文）。
func TestRenderTimelineWide_CollapseStillShowsThree(t *testing.T) {
	entries := narrowTimelineEntries(6)

	out := RenderTimeline(entries, false, true, 96, nil)
	plain := stripANSI(out)

	// 6 条里留最近 3 条，更早的 3 条不出现。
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
	// 1 行顶边框 + 3 条活动 + 2 行脊柱。
	if got, want := len(lines), 1+defaultCollapsedCount+(defaultCollapsedCount-1); got != want {
		t.Errorf("宽屏折叠 = %d 行，want %d（顶边框 + %d 条活动 + %d 行脊柱）\n%s",
			got, want, defaultCollapsedCount, defaultCollapsedCount-1, plain)
	}
	if n := countTimelineConnectors(lines); n != defaultCollapsedCount-1 {
		t.Errorf("宽屏折叠脊柱连线 = %d 行，want %d：\n%s", n, defaultCollapsedCount-1, plain)
	}
}

// TestNarrowTimelinePanel_SingleEntry 边界：只有 1 条条目时窄屏浮层照常渲染
// （selectCollapsedEntries 在 len<=maxCount 时原样返回，不许因为名额=1 就空掉）。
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

// TestNarrowTimelinePanel_RunningEntryWins 窄屏只留一条时沿用既有折叠语义
// （selectCollapsedEntries）：运行中的工具条目优先占位，而不是机械取最后一条。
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
		entries[2].Status = ToolStatusRunning // tool_charlie 在飞，后面还有更新的已完成活动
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
