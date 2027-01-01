package tui

import (
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func chromeTestModel(t *testing.T, w, h int) *model {
	t.Helper()
	InitLangManager()

	m := newTestModel()
	m.termWidth, m.termHeight = w, h
	m.viewport = viewport.New(viewport.WithWidth(w), viewport.WithHeight(h))
	m.viewport.Style = lipgloss.NewStyle().Padding(0, 1)
	m.input = newTaskInput("")
	m.anim = NewAnim(10)
	m.tokenUsagePerAgent = make(map[string]*AgentTokenUsage)
	m.bindViewportHooks()
	return m
}

func seedLog(m *model, text string) {
	m.logEntries = append(m.logEntries, logEntry{eventType: "thinking", content: text})
	m.contentParts = append(m.contentParts, text)
	m.bodyInvalidate(len(m.contentParts) - 1)
	m.bodySync()
}

func TestStatusBar_WidthIsExact(t *testing.T) {
	for _, w := range []int{30, 40, 60, 80, 100, 120, 160, 200, 240} {
		for _, mode := range []struct {
			name          string
			commandMode   bool
			taskRunning   bool
			taskCancelled bool
		}{
			{"insert", false, false, false},
			{"normal", true, false, false},
			{"run", false, true, false},
			{"cancelled", false, false, true},
		} {
			m := chromeTestModel(t, w, 40)
			m.commandMode = mode.commandMode
			m.taskRunning = mode.taskRunning
			m.taskCancelled = mode.taskCancelled
			m.currentProvider = "siliconflow"
			m.currentModel = "DeepSeek-V3.2"
			m.autoRouting = true
			m.currentAgent = "CodingAgent"

			bar := m.renderAirlineStatusBar()
			if got := lipgloss.Width(bar); got != w {
				t.Errorf("width=%d mode=%s: status bar width = %d, want %d\n%s",
					w, mode.name, got, w, stripANSI(bar))
			}
			if n := len(strings.Split(bar, "\n")); n != 1 {
				t.Errorf("width=%d mode=%s: status bar has %d lines, want 1", w, mode.name, n)
			}
		}
	}
}

func TestStatusBar_ModeSemantics(t *testing.T) {
	m := chromeTestModel(t, 120, 40)

	m.commandMode = true
	if got := m.renderAirlineStatusBar(); !strings.Contains(got, "NORMAL") {
		t.Errorf("command mode should render NORMAL:\n%s", stripANSI(got))
	}

	m.commandMode = false
	m.taskRunning = false
	m.taskCancelled = false
	if got := m.renderAirlineStatusBar(); !strings.Contains(got, "INSERT") {
		t.Errorf("edit mode should render INSERT:\n%s", stripANSI(got))
	}
}

func TestStatusBar_SearchProgress(t *testing.T) {
	m := chromeTestModel(t, 160, 40)
	seedLog(m, "alpha\nbeta gamma\ndelta gamma\nzeta")
	m.runSearch("gamma")

	bar := m.renderAirlineStatusBar()
	if !strings.Contains(bar, "[1/2]") {
		t.Errorf("status bar should show search progress [1/2]:\n%s", stripANSI(bar))
	}

	m.searchStep(1)
	if !strings.Contains(m.renderAirlineStatusBar(), "[2/2]") {
		t.Error("status bar should advance to [2/2] after n")
	}

	m.clearSearch()
	if strings.Contains(stripANSI(m.renderAirlineStatusBar()), "[") {
		t.Error("cleared search should not leave a progress chip")
	}
}

func TestPanelChrome_RowsAlign(t *testing.T) {
	for _, w := range []int{42, 60, 80, 100, 120, 160, 200} {
		m := chromeTestModel(t, w, 40)
		want := m.panelWidth()

		for _, tc := range []struct {
			name  string
			block func() string
		}{
			{"editor", m.renderEditorPanel},
			{"cmdline-idle", func() string { m.commandMode = true; return m.renderCmdlinePanel() }},
			{"cmdline-ex", func() string {
				m.commandMode = true
				m.commandBuffer = ":q"
				return m.renderCmdlinePanel()
			}},
			{"cmdline-search", func() string {
				m.commandMode = true
				m.commandBuffer = "/hello world"
				return m.renderCmdlinePanel()
			}},
		} {
			lines := strings.Split(tc.block(), "\n")
			for i, line := range lines {
				if got := lipgloss.Width(line); got != want {
					t.Errorf("w=%d case=%s line %d: width = %d, want %d\n%q",
						w, tc.name, i, got, want, stripANSI(line))
				}
			}
			top := stripANSI(lines[0])
			bottom := stripANSI(lines[len(lines)-1])
			if !strings.HasPrefix(top, "╭") || !strings.HasSuffix(top, "╮") {
				t.Errorf("w=%d case=%s: top row not rounded: %q", w, tc.name, top)
			}
			if !strings.HasPrefix(bottom, "╰") || !strings.HasSuffix(bottom, "╯") {
				t.Errorf("w=%d case=%s: bottom row not rounded: %q", w, tc.name, bottom)
			}
		}
	}
}

func TestCmdline_VisibleBuffer(t *testing.T) {
	m := chromeTestModel(t, 100, 40)
	m.commandMode = true

	if h := len(strings.Split(m.renderCmdlinePanel(), "\n")); h != 2 {
		t.Errorf("empty buffer should render a closed 2-row bar, got %d rows", h)
	}

	m.commandBuffer = ":help"
	out := stripANSI(m.renderCmdlinePanel())
	if h := len(strings.Split(out, "\n")); h != 3 {
		t.Errorf("active buffer should open a 3-row cmdline, got %d rows\n%s", h, out)
	}
	if !strings.Contains(out, ":help") {
		t.Errorf("cmdline must show what was typed:\n%s", out)
	}
	if !strings.Contains(out, "COMMAND") {
		t.Error("cmdline label should read COMMAND for ':' prefix")
	}

	m.commandBuffer = "/错误处理"
	out = stripANSI(m.renderCmdlinePanel())
	if !strings.Contains(out, "/错误处理") {
		t.Errorf("cmdline must show multibyte input:\n%s", out)
	}
	if !strings.Contains(out, "SEARCH") {
		t.Error("cmdline label should read SEARCH for '/' prefix")
	}
}

func TestCmdline_HistoryRecall(t *testing.T) {
	m := chromeTestModel(t, 100, 40)
	m.commandMode = true
	m.pushCmdHistory(":help")
	m.pushCmdHistory(":q")

	m.commandBuffer = ":"
	m.recallCmdHistory(-1)
	if m.commandBuffer != ":q" {
		t.Errorf("first recall = %q, want :q", m.commandBuffer)
	}
	m.recallCmdHistory(-1)
	if m.commandBuffer != ":help" {
		t.Errorf("second recall = %q, want :help", m.commandBuffer)
	}
	m.recallCmdHistory(1)
	m.recallCmdHistory(1)
	if m.commandBuffer != ":" {
		t.Errorf("recalling past the newest should restore the draft, got %q", m.commandBuffer)
	}
}

func TestCmdline_BackspaceIsRuneSafe(t *testing.T) {
	m := chromeTestModel(t, 100, 40)
	m.commandMode = true
	m.commandBuffer = "/修复"

	step := func() bool {
		_, _, handled := m.handleCmdlineKey("backspace", keyMsgFor("backspace"))
		return handled
	}

	step()
	if m.commandBuffer != "/修" {
		t.Errorf("after one rune-backspace: %q, want %q", m.commandBuffer, "/修")
	}
	if !utf8Valid(m.commandBuffer) {
		t.Errorf("buffer is not valid UTF-8: %q", m.commandBuffer)
	}

	step()
	if m.commandBuffer != "/" {
		t.Errorf("after two backspaces: %q, want /", m.commandBuffer)
	}

	step()
	if m.commandBuffer != "" {
		t.Errorf("third backspace should close the cmdline, got %q", m.commandBuffer)
	}
}

func utf8Valid(s string) bool {
	for _, r := range s {
		if r == '\uFFFD' {
			return false
		}
	}
	return true
}

func keyMsgFor(key string) tea.KeyMsg {
	switch key {
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	default:
		r := []rune(key)
		return tea.KeyPressMsg{Code: r[0], Text: key}
	}
}

func TestView_ExactHeight(t *testing.T) {
	sizes := []struct{ w, h int }{
		{24, 20}, {30, 20}, {42, 20}, {60, 24}, {80, 24},
		{100, 30}, {120, 36}, {140, 45}, {160, 50}, {200, 60},
	}
	for _, sz := range sizes {
		for _, mode := range []struct {
			name        string
			commandMode bool
			buffer      string
		}{
			{"insert", false, ""},
			{"normal", true, ""},
			{"normal-cmdline", true, ":help"},
			{"normal-search", true, "/some pattern"},
		} {
			m := chromeTestModel(t, sz.w, sz.h)
			m.commandMode = mode.commandMode
			m.commandBuffer = mode.buffer
			m.taskStarted = true
			seedLog(m, strings.Repeat("log line\n", 200))

			view := m.View()
			lines := strings.Split(view.Content, "\n")
			if len(lines) != sz.h {
				t.Errorf("w=%d h=%d mode=%s: view has %d lines, want %d\n----\n%s----",
					sz.w, sz.h, mode.name, len(lines), sz.h,
					truncateForTest(stripANSI(view.Content)))
			}
			for i, line := range lines {
				if got := lipgloss.Width(line); got > sz.w {
					t.Errorf("w=%d h=%d mode=%s line %d overflows: width=%d\n%q",
						sz.w, sz.h, mode.name, i, got, stripANSI(line))
				}
			}
		}
	}
}

func truncateForTest(s string) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= 40 {
		return s
	}
	return strings.Join(lines[:40], "\n") + "\n...(truncated)"
}

func TestEditorCursorCoordinate(t *testing.T) {
	m := chromeTestModel(t, 100, 40)
	m.input.SetValue("first\nsecond")
	m.input.MoveToBegin()

	out := stripANSI(m.renderEditorPanel())
	if !strings.Contains(out, "1:1") {
		t.Errorf("top border should show 1:1 at buffer start:\n%s", out)
	}

	m.input.MoveToEnd()
	out = stripANSI(m.renderEditorPanel())
	if !strings.Contains(out, "2:7") {
		t.Errorf("top border should show 2:7 at buffer end:\n%s", out)
	}
}

func TestHintBar_FitsAndDegrades(t *testing.T) {
	hints := "j/k 滚动 · u/d 半页 · gg/G 首尾 · / 搜索 · : 命令 · i 编辑"
	for _, budget := range []int{10, 20, 30, 40, 60, 80, 120} {
		got := renderHintBar(hints, budget)
		if w := lipgloss.Width(got); w > budget {
			t.Errorf("budget=%d: hint bar width = %d, want <= %d (%q)", budget, w, budget, got)
		}
	}
	if got := renderHintBar(hints, 3); got != "" {
		t.Errorf("tiny budget should yield no hints, got %q", got)
	}
}

func TestSearch_JumpsAndCycles(t *testing.T) {
	m := chromeTestModel(t, 100, 20)
	var b strings.Builder
	for i := 0; i < 60; i++ {
		if i == 45 {
			b.WriteString("needle here\n")
		} else {
			b.WriteString("filler\n")
		}
	}
	seedLog(m, b.String())
	m.updateViewportCache()

	m.runSearch("needle")
	if len(m.searchLines) != 1 {
		t.Fatalf("expected exactly one match, got %v", m.searchLines)
	}
	line := m.searchLines[0]
	text := m.bodyText(0, m.bodyTotalLines())
	if got := stripANSI(sliceBodyLines(text, line, 1)); !strings.Contains(got, "needle") {
		t.Errorf("match line %d is %q, want the needle row", line, got)
	}
	if line < m.body.top || line >= m.body.top+m.bodyHeight() {
		t.Errorf("match should be scrolled into view, top=%d line=%d", m.body.top, line)
	}
	probe := "x"
	if got, want := m.searchLineStyle(line-m.body.top).Render(probe), searchCurrentStyle.Render(probe); got != want {
		t.Errorf("命中行 %d（窗口第 %d 行）没拿到高亮样式：got=%q want=%q", line, line-m.body.top, got, want)
	}
	if other := line - m.body.top - 1; other >= 0 {
		if got := m.searchLineStyle(other).Render(probe); got != probe {
			t.Errorf("第 %d 行不是命中行却拿到了高亮：%q", other, got)
		}
	}
	if got := m.searchLabel(); got != "[1/1]" {
		t.Errorf("search label = %q, want [1/1]", got)
	}
}

func TestSearch_StripANSIBeforeMatching(t *testing.T) {
	m := chromeTestModel(t, 100, 20)
	colored := lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Render("plain text")
	seedLog(m, colored)

	m.runSearch("39")
	if len(m.searchLines) != 0 {
		t.Errorf("color-code digits must not match: got lines %v", m.searchLines)
	}

	m.runSearch("plain")
	if len(m.searchLines) != 1 {
		t.Errorf("visible text should match, got %d lines", len(m.searchLines))
	}
}

func TestSearch_HighlightWired(t *testing.T) {
	m := chromeTestModel(t, 100, 34)
	seedLog(m, "alpha\nbeta needle\ngamma\ndelta\nepsilon\nzeta needle\neta")
	m.viewport.SetHeight(20)
	m.updateViewportCache()

	m.runSearch("needle")
	if len(m.searchLines) != 2 {
		t.Fatalf("expected 2 match lines, got %v", m.searchLines)
	}

	if got := m.searchLineStyle(m.searchLines[0]).Render("X"); !strings.Contains(got, "48;5;94") {
		t.Errorf("current match should carry the strong background, got %q", got)
	}
	if got := m.searchLineStyle(m.searchLines[1]).Render("X"); !strings.Contains(got, "48;5;238") {
		t.Errorf("other matches should carry the dim background, got %q", got)
	}
	if got := m.searchLineStyle(0).Render("X"); strings.Contains(got, "48;") {
		t.Errorf("non-match line must stay unstyled, got %q", got)
	}

	rendered := m.viewport.View()
	if !strings.Contains(rendered, "48;5;94m") || !strings.Contains(rendered, "48;5;238m") {
		t.Error("viewport render must actually emit the highlight escapes")
	}

	m.clearSearch()
	if got := m.searchLineStyle(1).Render("X"); strings.Contains(got, "48;") {
		t.Errorf("cleared search must stop styling lines, got %q", got)
	}
}

func TestSearch_NoMatchReports(t *testing.T) {
	m := chromeTestModel(t, 100, 34)
	seedLog(m, "alpha\nbeta\ngamma")
	m.updateViewportCache()

	m.runSearch("nothinghere")
	if m.infoMsg == "" {
		t.Error("a failed search should surface a message")
	}
	if m.hasActiveSearch() {
		t.Error("a failed search should not leave an active highlight state")
	}
}

func TestSearch_RefreshesAfterContentChange(t *testing.T) {
	m := chromeTestModel(t, 100, 20)
	seedLog(m, "alpha\nbeta\ngamma")
	m.updateViewportCache()
	m.runSearch("gamma")
	if len(m.searchLines) != 1 {
		t.Fatalf("initial match = %v, want exactly one", m.searchLines)
	}

	seedLog(m, "intro\nintro2\nalpha\nbeta\ngamma")
	m.syncSearchMatches()
	text := m.bodyText(0, m.bodyTotalLines())
	if len(m.searchLines) != 2 {
		t.Fatalf("match line should follow the new content, got %v", m.searchLines)
	}
	for _, line := range m.searchLines {
		if got := stripANSI(sliceBodyLines(text, line, 1)); !strings.Contains(got, "gamma") {
			t.Errorf("match line %d is %q, want a gamma row", line, got)
		}
	}
}

func TestNormalMode_CountScroll(t *testing.T) {
	m := chromeTestModel(t, 100, 20)
	m.commandMode = true
	seedLog(m, strings.Repeat("line\n", 200))
	m.viewport.SetHeight(10)
	m.bodyGotoTop()

	press := func(k string) {
		m.handleCommandModeKey(keyMsgFor(k))
	}
	press("1")
	press("0")
	press("j")

	if got := m.body.top; got != 10 {
		t.Errorf("10j scrolled to %d, want 10", got)
	}
	if m.pendingCount != "" {
		t.Errorf("count prefix should be consumed, got %q", m.pendingCount)
	}

	press("k")
	if got := m.body.top; got != 9 {
		t.Errorf("plain k should scroll by 1, body.top=%d want 9", got)
	}
}

func TestNormalMode_GotoTop(t *testing.T) {
	m := chromeTestModel(t, 100, 20)
	m.commandMode = true
	seedLog(m, strings.Repeat("line\n", 200))
	m.viewport.SetHeight(10)
	m.bodyGotoBottom()
	if m.body.top == 0 {
		t.Fatalf("fixture did not scroll away from the top, body.top=%d", m.body.top)
	}

	m.handleCommandModeKey(keyMsgFor("g"))
	if m.body.top == 0 {
		t.Errorf("a single g jumped to the top, want it to wait for the second one")
	}
	m.handleCommandModeKey(keyMsgFor("g"))

	if m.body.top != 0 {
		t.Errorf("gg left body.top at %d, want 0", m.body.top)
	}
	if m.body.renderedTop != 0 {
		t.Errorf("viewport still shows the window from row %d, want the head of the transcript", m.body.renderedTop)
	}
}

func TestNormalMode_PrintableDoesNotPolluteBuffer(t *testing.T) {
	m := chromeTestModel(t, 100, 20)
	m.commandMode = true
	seedLog(m, strings.Repeat("line\n", 100))

	m.handleCommandModeKey(keyMsgFor("x"))
	if m.commandBuffer != "" {
		t.Errorf("unbound printable should not enter the buffer, got %q", m.commandBuffer)
	}

	m.handleCommandModeKey(keyMsgFor(":"))
	m.handleCommandModeKey(keyMsgFor("q"))
	if m.commandBuffer != ":q" {
		t.Errorf("cmdline should accumulate, got %q", m.commandBuffer)
	}
}

func TestEditMode_EscEntersNormalMode(t *testing.T) {
	m := chromeTestModel(t, 100, 20)
	seedLog(m, "line\n")

	m.handleEditModeKey(keyMsgFor("esc"))
	if !m.commandMode {
		t.Error("esc in edit mode should enter NORMAL mode")
	}

	m.commandMode = false
	m.skillAutoComplete = true
	m.skillSuggestions = []completionItem{{name: "demo", kind: completionCmd}}
	m.handleEditModeKey(keyMsgFor("esc"))
	if m.commandMode {
		t.Error("esc should only close the completion popup first")
	}
	if m.skillAutoComplete {
		t.Error("completion popup should be closed")
	}
}

func TestView_ExactHeightWithPanels(t *testing.T) {
	variants := []struct {
		name  string
		tweak func(*model)
	}{
		{"timeline", func(m *model) {
			m.taskRunning = true
			m.timelineEntries = []*TimelineEntry{
				{ID: "t1", Kind: TimelineKindTool, Name: "read_file", Status: ToolStatusSuccess},
				{ID: "t2", Kind: TimelineKindLLMCall, Name: "llm_call", Status: ToolStatusRunning},
			}
		}},
		{"token-dashboard-collapsed", func(m *model) {
			m.taskStarted = true
			m.inputTokens = 120000
			m.outputTokens = 34000
			m.dashboardCollapsed = true
			m.setRun(AgentRunTokens{AgentName: "Director", InputTokens: 120000, OutputTokens: 34000})
		}},
		{"token-dashboard-expanded", func(m *model) {
			m.taskStarted = true
			m.inputTokens = 120000
			m.outputTokens = 34000
			m.tokenUsagePerAgent["Director"] = &AgentTokenUsage{AgentName: "Director", InputTokens: 100000, OutputTokens: 30000}
			m.tokenUsagePerAgent["Coding"] = &AgentTokenUsage{AgentName: "Coding", InputTokens: 20000, OutputTokens: 4000}
		}},
		{"side-dashboard", func(m *model) {
			m.taskRunning = true
			m.inputTokens = 500000
			m.outputTokens = 120000
			m.dashboardCollapsed = false
		}},
		{"compress-block", func(m *model) {
			m.taskRunning = true
			m.inputTokens = 500000
			m.outputTokens = 120000
			m.dashboardCollapsed = false
			m.compress = compressFixture()
		}},
		{"compress-footer", func(m *model) {
			m.taskStarted = true
			m.inputTokens = 120000
			m.outputTokens = 34000
			m.totalInputTokens = 140000
			m.cacheReadInputTokens = 90000
			m.tokenUsagePerAgent["Director"] = &AgentTokenUsage{AgentName: "Director", TotalInputTokens: 140000, OutputTokens: 34000}
			m.setRun(AgentRunTokens{AgentName: "Director", ContextTokens: 45000})
			m.compress = compressFixture()
		}},
		{"err-and-info", func(m *model) {
			m.errMsg = "project dir is not writable"
			m.setInfoMsg("cannot switch model while running")
		}},
		{"slash-completion", func(m *model) {
			m.skillAutoComplete = true
			m.skillSuggestions = []completionItem{
				{name: "resume", kind: completionCmd, desc: "Resume a session"},
				{name: "history", kind: completionCmd, desc: "Browse task history"},
				{name: "pdf-split", kind: completionSkill, desc: "按页拆分 PDF"},
			}
		}},
	}

	for _, sz := range []struct{ w, h int }{{100, 34}, {120, 40}, {160, 50}} {
		for _, v := range variants {
			for _, commandMode := range []bool{false, true} {
				m := chromeTestModel(t, sz.w, sz.h)
				v.tweak(m)
				m.commandMode = commandMode
				seedLog(m, strings.Repeat("streaming output line\n", 300))

				view := m.View()
				lines := strings.Split(view.Content, "\n")
				label := v.name
				if commandMode {
					label += "/normal"
				} else {
					label += "/insert"
				}
				if len(lines) != sz.h {
					t.Errorf("w=%d h=%d variant=%s: %d lines, want %d",
						sz.w, sz.h, label, len(lines), sz.h)
				}
				for i, line := range lines {
					if got := lipgloss.Width(line); got > sz.w {
						t.Errorf("w=%d h=%d variant=%s line %d overflows to %d: %q",
							sz.w, sz.h, label, i, got, stripANSI(line))
					}
				}
			}
		}
	}
}

func compressFixture() compressStats {
	return compressStats{
		tiers: [compressTierCount]tierStat{
			{count: 2, saved: 180200, original: 900000},
			{count: 1, saved: 1240000, original: 3750000},
		},
		cutByTool: map[string]*cutStat{
			"read_file":       {tool: "read_file", count: 7, omitted: 120000},
			"search_by_regex": {tool: "search_by_regex", count: 2, omitted: 30000},
		},
		ctxSamples:  []int64{100000, 114286, 142857, 185714, 200000},
		peakCtx:     200000,
		maxOriginal: 3750000,
	}
}

func TestChrome_InfoLineRenders(t *testing.T) {
	m := chromeTestModel(t, 100, 40)
	if m.renderInfoLine() != "" {
		t.Error("empty infoMsg should render nothing")
	}
	m.setInfoMsg("cannot do that")
	got := stripANSI(m.renderInfoLine())
	if !strings.Contains(got, "cannot do that") || !strings.Contains(got, "ℹ") {
		t.Errorf("info line should render with a marker, got %q", got)
	}
	if h := m.computeFooterHeight(); h < 1 {
		t.Errorf("footer should grow for the info line, height=%d", h)
	}
}

func tabTestModel(t *testing.T, w, h int) *model {
	t.Helper()
	m := chromeTestModel(t, w, h)
	m.maxTabs = 3
	m.initSessionTabs()
	return m
}

func TestTabBar_GlobalKeycaps(t *testing.T) {
	m := tabTestModel(t, 140, 40)
	row := stripANSI(m.renderTabBar())
	for _, key := range []string{"ctrl+t", "alt+w", "alt+m", "alt+r"} {
		if !strings.Contains(row, key) {
			t.Errorf("tab row should advertise %s, got %q", key, row)
		}
	}

	if !strings.Contains(row, "alt+d") {
		t.Errorf("tab row should advertise alt+d while the dashboard is hidden, got %q", row)
	}
	m.inputTokens = 1000
	if strings.Contains(stripANSI(m.renderTabBar()), "alt+d") {
		t.Error("dashboard header already shows alt+d; the tab row should not repeat it")
	}
}

func TestTabBar_KeycapsDegradeByPrefix(t *testing.T) {
	order := []string{"ctrl+t", "alt+w", "alt+m", "alt+r", "alt+d"}
	for _, w := range []int{40, 60, 80, 100, 120, 140, 200} {
		m := tabTestModel(t, w, 40)
		m.maxTabs = 10
		for i := 2; i <= 4; i++ {
			m.sessionTabs = append(m.sessionTabs, m.newSessionTab(i, m.generateTabTitle(i)))
		}
		row := stripANSI(m.renderTabBar())

		seen := -1
		for i, key := range order {
			if strings.Contains(row, key) {
				if i != seen+1 {
					t.Errorf("width=%d: %s shown while an earlier key is missing, row=%q", w, key, row)
				}
				seen = i
			}
		}
	}
}

func TestTabBar_WidthMatrix(t *testing.T) {
	for _, w := range []int{30, 40, 60, 80, 100, 120, 160, 200, 240} {
		m := tabTestModel(t, w, 40)
		row := m.renderTabBar()
		if n := len(strings.Split(row, "\n")); n != 1 {
			t.Errorf("width=%d: tab row has %d lines, want 1", w, n)
		}
		if got := lipgloss.Width(row); got > w {
			t.Errorf("width=%d: tab row width = %d, want <= %d\n%s", w, got, w, stripANSI(row))
		}
	}
}

func TestStatusBar_CarriesNoKeyHints(t *testing.T) {
	m := tabTestModel(t, 140, 40)
	m.currentProvider = "siliconflow"
	m.currentModel = "DeepSeek-V3.2"

	for _, mode := range []struct {
		name          string
		commandMode   bool
		taskRunning   bool
		taskCancelled bool
	}{
		{"insert", false, false, false},
		{"normal", true, false, false},
		{"run", false, true, false},
		{"cancelled", false, false, true},
	} {
		m.commandMode, m.taskRunning, m.taskCancelled = mode.commandMode, mode.taskRunning, mode.taskCancelled
		bar := stripANSI(m.renderAirlineStatusBar())
		for _, unwanted := range []string{"alt+", "ctrl+", "token", "timeline"} {
			if strings.Contains(bar, unwanted) {
				t.Errorf("%s: status bar should not contain %q, got %q", mode.name, unwanted, bar)
			}
		}
	}
}

func TestPanelHints_CtrlLOrdering(t *testing.T) {
	prev := langManager.currentLang
	t.Cleanup(func() { langManager.SetLanguage(prev) })

	keycaps := func(s string) []string {
		var caps []string
		for _, seg := range strings.Split(s, "·") {
			if fields := strings.Fields(seg); len(fields) > 0 {
				caps = append(caps, fields[0])
			}
		}
		return caps
	}
	pos := func(caps []string, want string) int {
		for i, c := range caps {
			if c == want {
				return i
			}
		}
		return -1
	}

	for _, lang := range []Language{LangChinese, LangEnglish} {
		langManager.SetLanguage(lang)

		editor := keycaps(langManager.GetText("EditorHintEdit"))
		li, hi := pos(editor, "ctrl+l"), pos(editor, "ctrl+h")
		if li < 0 || hi < 0 {
			t.Fatalf("lang=%s: editor hint bar should carry both toggles, got %q", lang, editor)
		}
		if li > hi {
			t.Errorf("lang=%s: ctrl+l must precede ctrl+h, got %v", lang, editor)
		}

		cmdline := keycaps(langManager.GetText("CmdlineHintIdle"))
		iIdx, clIdx := pos(cmdline, "i"), pos(cmdline, "ctrl+l")
		if iIdx < 0 || clIdx < 0 {
			t.Fatalf("lang=%s: cmdline hint bar should carry the i keycap and ctrl+l, got %v", lang, cmdline)
		}
		if clIdx < iIdx {
			t.Errorf("lang=%s: ctrl+l must follow the last motion keycap, got %v", lang, cmdline)
		}
	}
}

func TestDashboard_ActivityChainsEvents(t *testing.T) {
	m := chromeTestModel(t, 140, 40)
	m.taskRunning = true
	m.inputTokens = 1000
	m.tokenUsagePerAgent["Director"] = &AgentTokenUsage{
		AgentName: "Director", InputTokens: 500, OutputTokens: 200,
	}
	m.timelineEntries = []*TimelineEntry{
		{ID: "1", Kind: TimelineKindTool, Status: ToolStatusSuccess, Name: "search_by_regex", Duration: 1200 * time.Millisecond},
		{ID: "2", Kind: TimelineKindTool, Status: ToolStatusRunning, Name: "read_file"},
	}

	dash := stripANSI(m.renderDashboard(dashboardPanelWidth, 20))
	if strings.ContainsAny(dash, "░▒█") {
		t.Errorf("dashboard should not render the progress animation, got:\n%s", dash)
	}
	if strings.Contains(dash, "running") {
		t.Errorf("dashboard should not spell out a running label, got:\n%s", dash)
	}
	if !strings.Contains(dash, "\n│  │") {
		t.Errorf("dashboard should chain the two events with a connector, got:\n%s", dash)
	}
	for _, name := range []string{"search_by_regex", "read_file"} {
		if !strings.Contains(dash, name) {
			t.Errorf("dashboard lost the %q entry, got:\n%s", name, dash)
		}
	}

	if !strings.Contains(dash, "ctrl+l") {
		t.Errorf("dashboard should show the detail hint at height 20, got:\n%s", dash)
	}
	for _, h := range []int{10, 12, 14, 16, 18, 20, 24} {
		lines := strings.Split(stripANSI(m.renderDashboard(dashboardPanelWidth, h)), "\n")
		for i, l := range lines {
			if i == 0 || !strings.Contains(l, "ctrl+l") {
				continue
			}
			if inner := strings.TrimSpace(strings.Trim(lines[i-1], "│")); inner == "│" {
				t.Errorf("height=%d: dangling connector above the hint:\n%s", h,
					strings.Join(lines, "\n"))
			}
		}
	}

	m.currentAgent = "Director"
	if bar := m.renderAirlineStatusBar(); !strings.ContainsAny(bar, "░▒█") {
		t.Errorf("status bar should still carry the progress animation:\n%s",
			stripANSI(bar))
	}
}
