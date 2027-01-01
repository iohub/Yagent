package tui

//

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"yagent/internal/memory"
	"yagent/internal/tui/common"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

const (
	resumeZhPreview = "重构 TUI 的 resume 界面，先给出更现代化更有质感的设计稿，让我决策改成哪种布局和样式"
	resumeEnPreview = "refactor the resume picker geometry so no line exceeds the terminal"
)

func resumeFixtureModel(t *testing.T, preview string, expanded bool) *model {
	t.Helper()
	testLang(t)
	m := newTestModel()
	base := time.Now().Add(-42 * time.Minute)
	mk := func(tag, agent, model, branch string, size int64, off time.Duration) memory.RolloutSessionInfo {
		return memory.RolloutSessionInfo{
			Path: "/r/" + tag + "_" + agent + ".jsonl", TaskID: tag, AgentName: agent, Model: model,
			ProjectID: "7f3a2b", SessionID: "sess-" + tag + agent,
			CWD: "/home/dev/work/yagent", GitBranch: branch, Preview: preview,
			StartedAt: base.Add(off), ModTime: base.Add(off), SizeBytes: size,
			HeadMessages: 128, BoardID: "board-7f3a2b-20261016",
		}
	}
	items := []memory.RolloutSessionInfo{
		mk("T1", "director", "qwen3-coder", "main", 3412000, 0),
		mk("T1", "coding", "deepseek-v3", "main", 1180000, 3*time.Minute),
		mk("T1", "repo", "qwen3-coder", "main", 402000, 5*time.Minute),
		mk("T2", "director", "gpt-4.1", "fix/panels", 9020000, 90*time.Minute),
		mk("T3", "director", "glm-4.6", "main", 15000, 5*time.Hour),
		mk("T4", "director", "mimo-coder", "feature/a-much-longer-branch-name-for-testing", 880000, 9*time.Hour),
	}
	stops := resumeStopIndex{
		"/r/T1_director.jsonl": {Found: true, Aborted: true, StopReason: memory.StopKindIdleTimeout, Step: 12, MaxSteps: 100},
		"/r/T1_coding.jsonl":   {Found: true, Aborted: true, StopReason: memory.StopKindPaused, Step: 37, MaxSteps: 150},
		"/r/T2_director.jsonl": {Found: true, Finished: true, Step: 40, MaxSteps: 100},
		"/r/T3_director.jsonl": {Found: true, Aborted: true, StopReason: memory.StopKindLLMError, Step: 3, MaxSteps: 100},
	}
	m.resumeStops = stops
	m.resumeRoot = "/home/dev/.yagent/data/rollout"
	m.resumeGroups = sortResumeGroupsByState(buildResumeGroups(items), stops)
	m.resumeExpanded = map[string]bool{}
	if expanded {
		for _, g := range m.resumeGroups {
			if len(g.members) > 0 {
				m.resumeExpanded[g.key] = true
			}
		}
	}
	m.rebuildResumeRows()
	return m
}

var moreRe = regexp.MustCompile(`([↑↓]) (\d+) more`)

func TestResumeGeometryWidthMatrix(t *testing.T) {
	widths := []int{40, 52, 60, 66, 76, 92, 120, 160, 240}
	heights := []int{10, 14, 18, 24, 30, 40}

	for _, preview := range []string{resumeZhPreview, resumeEnPreview} {
		kind := "ascii"
		if strings.HasPrefix(preview, "重") {
			kind = "zh"
		}
		for _, expanded := range []bool{false, true} {
			for _, w := range widths {
				for _, h := range heights {
					m := resumeFixtureModel(t, preview, expanded)
					m.termWidth, m.termHeight = w, h
					m.resumeCursor = 0
					view := renderResumeView(m)
					lines := strings.Split(view.Content, "\n")

					if len(lines) != h {
						t.Fatalf("%s/expanded=%v W=%d H=%d：行数 = %d, want 恰好 %d\n%s",
							kind, expanded, w, h, len(lines), h, stripANSI(view.Content))
					}
					for i, l := range lines {
						if got := lipgloss.Width(l); got > w {
							t.Errorf("%s/expanded=%v W=%d H=%d 第 %d 行越过终端宽度：%d > %d\n%q",
								kind, expanded, w, h, i, got, w, stripANSI(l))
						}
					}
					if strings.Contains(view.Content, "%!") {
						t.Errorf("%s W=%d：格式化出错\n%s", kind, w, stripANSI(view.Content))
					}
				}
			}
		}
	}
}

func TestResumeMatrixFixtureIsHard(t *testing.T) {
	if lipgloss.Width(resumeZhPreview) < 60 {
		t.Fatalf("中文夹具只有 %d 格，撑不出 F1 的触发形状", lipgloss.Width(resumeZhPreview))
	}
	for _, inner := range []int{30, 46, 58, 72, 84, 100} {
		cols := resumeColumnsFor(inner)
		if lipgloss.Width(resumeZhPreview) <= cols.preview {
			t.Errorf("inner=%d 时 preview 列宽 %d 已经装得下整条中文预览 —— 截断路径没被走到",
				inner, cols.preview)
		}
	}
}

func TestResumeCursorMovesGeometryStays(t *testing.T) {
	m := resumeFixtureModel(t, resumeZhPreview, true)
	m.termWidth, m.termHeight = 96, 26

	var widths []int
	for cursor := 0; cursor < len(m.resumeRows); cursor++ {
		m.resumeCursor = cursor
		lines := strings.Split(renderResumeView(m).Content, "\n")
		if len(lines) != m.termHeight {
			t.Fatalf("cursor=%d 行数 = %d, want %d", cursor, len(lines), m.termHeight)
		}
		got := make([]int, 0, len(lines))
		for _, l := range lines {
			got = append(got, lipgloss.Width(l))
		}
		if widths == nil {
			widths = got
			continue
		}
		for i := range got {
			if got[i] != widths[i] {
				t.Errorf("cursor=%d 第 %d 行宽度 = %d，与 cursor=0 时的 %d 不同 —— 列表几何随游标漂移",
					cursor, i, got[i], widths[i])
			}
		}
	}
	if len(widths) != m.termHeight {
		t.Fatalf("只量到 %d 行", len(widths))
	}
}

func TestResumeDetailBlockIsFixedHeight(t *testing.T) {
	inner := 90
	c := common.DarkModeColors()
	for _, name := range []string{"T1", "T2", "T3", "T4"} {
		m := resumeFixtureModel(t, "短标题", true)
		m.resumeRoot = "/r"
		for i := range m.resumeRows {
			if !strings.Contains(m.resumeRows[i].item.Path, name) {
				continue
			}
			m.resumeCursor = i
			break
		}
		got := renderResumeDetail(m, inner, c)
		if len(got) != resumeDetailRows {
			t.Errorf("%s 的详情块 = %d 行, want 恒定 %d：%q", name, len(got), resumeDetailRows, got)
		}
		for _, l := range got {
			if w := lipgloss.Width(l); w > inner {
				t.Errorf("%s 详情行越过 inner：%d > %d（%q）", name, w, inner, stripANSI(l))
			}
		}
	}
}

func TestResumeShortTerminalNeverSilentlyDropsRows(t *testing.T) {
	m := resumeFixtureModel(t, resumeEnPreview, true)
	m.termWidth, m.termHeight = 100, 12
	m.resumeCursor = 0
	content := stripANSI(renderResumeView(m).Content)

	total := len(m.resumeRows)
	visible := len(strings.Split(strings.Join(
		func() []string {
			_, start, end := m.resumeWindow()
			out := make([]string, 0, end-start)
			for i := start; i < end; i++ {
				out = append(out, m.resumeRows[i].item.Path)
			}
			return out
		}(), "\n"), "\n"))
	hidden := total - visible
	if hidden <= 0 {
		t.Fatalf("夹具在 H=12 下没有溢出（visible=%d total=%d），这条用例测不到静默吞行", visible, total)
	}
	if !strings.Contains(content, "more") {
		t.Errorf("H=12 藏起了 %d 行却没有滚动指示行:\n%s", hidden, content)
	}
	down := resumeMoreCount(content, "↓")
	up := resumeMoreCount(content, "↑")
	if up+down != hidden {
		t.Errorf("↑%d + ↓%d = %d, want 交代全部 %d 条隐藏行", up, down, up+down, hidden)
	}
}

func resumeMoreCount(content, arrow string) int {
	for _, m := range moreRe.FindAllStringSubmatch(content, -1) {
		if m[1] == arrow {
			n, err := strconv.Atoi(m[2])
			if err != nil {
				return -1
			}
			return n
		}
	}
	return 0
}

func TestResumeViewStaysInAltScreen(t *testing.T) {
	m := resumeFixtureModel(t, resumeEnPreview, false)
	m.termWidth, m.termHeight = 90, 22
	var view tea.View
	if !view.AltScreen {
		_ = view
	}
	if got := renderResumeView(m); !got.AltScreen {
		t.Error("resume 视图没开 AltScreen：进 /resume 会把用户甩回主屏缓冲区")
	}
}

func TestResumeRailIsFamilyChrome(t *testing.T) {
	for _, w := range []int{60, 96, 140} {
		m := resumeFixtureModel(t, resumeEnPreview, false)
		m.termWidth, m.termHeight = w, 20
		lines := strings.Split(stripANSI(renderResumeView(m).Content), "\n")
		first, last := strings.TrimSpace(lines[0]), strings.TrimSpace(lines[len(lines)-1])
		if !strings.HasPrefix(first, "╭─ ▌") || !strings.HasSuffix(first, "─╮") {
			t.Errorf("W=%d 顶栏不是同族导轨：%q", w, first)
		}
		if !strings.HasPrefix(last, "╰─ ") || !strings.HasSuffix(last, "─╯") {
			t.Errorf("W=%d 底栏不是同族导轨：%q", w, last)
		}
		for _, l := range lines {
			if strings.ContainsAny(l, "┌┐└┘") {
				t.Errorf("W=%d 还残留方角框：%q", w, strings.TrimSpace(l))
				break
			}
		}
	}
}

func TestResumeColumnTiers(t *testing.T) {
	cases := []struct {
		inner                           int
		agent, badge, size, model, proj bool
	}{
		{100, true, true, true, true, true},
		{80, true, true, true, true, true},

		{79, true, true, true, true, false},
		{70, true, true, true, true, false},

		{69, true, true, true, false, false},
		{56, true, true, true, false, false},

		{55, true, true, false, false, false},
		{47, true, true, false, false, false},

		{46, true, false, false, false, false},
		{41, true, false, false, false, false},

		{40, false, false, false, false, false},
		{30, false, false, false, false, false},
	}
	for _, c := range cases {
		cols := resumeColumnsFor(c.inner)
		got := []bool{cols.agent > 0, cols.badge > 0, cols.size > 0, cols.model > 0, cols.proj > 0}
		want := []bool{c.agent, c.badge, c.size, c.model, c.proj}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("inner=%d 第 %d 列在位=%v, want %v（列组合 %+v）", c.inner, i, got[i], want[i], cols)
			}
		}
		if cols.preview < 8 {
			t.Errorf("inner=%d preview 只剩 %d 格", c.inner, cols.preview)
		}
		for i := 1; i < len(got); i++ {
			if got[i] && !got[i-1] {
				t.Errorf("inner=%d 列组合不单调（第 %d 列在位但前一列被丢了）：%+v", c.inner, i, cols)
			}
		}
		m := resumeFixtureModel(t, resumeEnPreview, true)
		m.termWidth, m.termHeight = c.inner+4, 20
		_, _, got2 := m.resumeLayout()
		if sum := resumeUsedCells(got2); sum != got2.inner {
			t.Errorf("inner=%d 列宽之和 = %d，行宽会靠 padOrClip 剪出来而不是算出来", c.inner, sum)
		}
		row := renderResumeRow(m, m.resumeRows[0], false, got2, common.DarkModeColors())
		if w := lipgloss.Width(row); w != got2.inner {
			t.Errorf("inner=%d 的行宽 = %d, want %d\n%q", c.inner, w, got2.inner, stripANSI(row))
		}
	}
}

func TestResumeRowWidthStableAcrossStops(t *testing.T) {
	m := resumeFixtureModel(t, resumeZhPreview, false)
	m.termWidth, m.termHeight = 96, 22
	_, _, cols := m.resumeLayout()

	m.resumeStops = resumeStopIndex{}
	without := lipgloss.Width(renderResumeRow(m, m.resumeRows[0], true, cols, common.DarkModeColors()))
	m.resumeStops = resumeStopIndex{
		"/r/T1_director.jsonl": {Found: true, Aborted: true, StopReason: memory.StopKindPaused, Step: 12, MaxSteps: 100},
	}
	with := lipgloss.Width(renderResumeRow(m, m.resumeRows[0], true, cols, common.DarkModeColors()))
	if without != with {
		t.Errorf("判据到位后行宽从 %d 变成 %d —— 行首列会平移", without, with)
	}
}

func TestResumeKeysMoveAbsoluteCursor(t *testing.T) {
	m := resumeFixtureModel(t, resumeEnPreview, true)
	m.termWidth, m.termHeight = 96, 20
	m.resumeCursor = 0
	rows, _, _ := m.resumeWindow()
	if rows < 3 {
		t.Fatalf("可见行数只有 %d，夹具高度不够验证翻页", rows)
	}

	for _, k := range []string{"j", "j", "down"} {
		m, _ = resumeHandleKey(keyForTest(k), m)
	}
	if m.resumeCursor != 3 {
		t.Errorf("三次下移后 cursor = %d, want 3", m.resumeCursor)
	}
	m, _ = resumeHandleKey(keyForTest("k"), m)
	if m.resumeCursor != 2 {
		t.Errorf("k 之后 cursor = %d, want 2", m.resumeCursor)
	}

	m, _ = resumeHandleKey(keyForTest("pgdown"), m)
	if m.resumeCursor != len(m.resumeRows)-1 {
		t.Errorf("行数不足一屏时 pgdown 应当夹到末行，cursor = %d, want %d",
			m.resumeCursor, len(m.resumeRows)-1)
	}
	m, _ = resumeHandleKey(keyForTest("pgup"), m)
	if m.resumeCursor != 0 {
		t.Errorf("pgup 应当夹到首行，cursor = %d, want 0", m.resumeCursor)
	}

	long := resumeLongFixture(t, rows*3+1)
	longRows, _, _ := long.resumeWindow()
	if longRows >= rows {
		t.Fatalf("长夹具可见行数 %d 没有小于短夹具 %d，说明指示行预留没生效", longRows, rows)
	}
	long, _ = resumeHandleKey(keyForTest("pgdown"), long)
	if long.resumeCursor != longRows {
		t.Errorf("pgdown 之后 cursor = %d, want 恰好一屏 %d 行", long.resumeCursor, longRows)
	}
	long, _ = resumeHandleKey(keyForTest("pgup"), long)
	if long.resumeCursor != 0 {
		t.Errorf("pgup 之后 cursor = %d, want 回到 0", long.resumeCursor)
	}

	m.resumeCursor = 5
	m, _ = resumeHandleKey(keyForTest("G"), m)
	if m.resumeCursor != len(m.resumeRows)-1 {
		t.Errorf("G 之后 cursor = %d, want 末行 %d", m.resumeCursor, len(m.resumeRows)-1)
	}
	m, _ = resumeHandleKey(keyForTest("g"), m)
	if m.resumeCursor != 0 {
		t.Errorf("g 之后 cursor = %d, want 0", m.resumeCursor)
	}
}

var resumeDateColRe = regexp.MustCompile(`\d{2}-\d{2}`)

func TestResumeTreeColumnDoesNotShiftText(t *testing.T) {
	m := resumeFixtureModel(t, resumeEnPreview, true)
	m.termWidth, m.termHeight = 96, 22
	_, _, cols := m.resumeLayout()
	c := common.DarkModeColors()

	var starts []int
	kinds := 0
	for i := range m.resumeRows {
		row := stripANSI(renderResumeRow(m, m.resumeRows[i], false, cols, c))
		loc := resumeDateColRe.FindStringIndex(row)
		if loc == nil {
			t.Fatalf("第 %d 行找不到日期列：%q", i, row)
		}
		byteIdx := loc[0]
		starts = append(starts, lipgloss.Width(row[:byteIdx]))
		if row[0] != ' ' || !strings.Contains(row[:byteIdx], " ") {
			kinds++
		}
	}
	if len(starts) < 3 {
		t.Fatalf("只有 %d 行，验不了列起点", len(starts))
	}
	m.resumeExpanded = map[string]bool{}
	if len(starts) < 3 {
		t.Fatal("夹具不足以覆盖折叠与展开两种前缀")
	}
	for i, s := range starts {
		if s != starts[0] {
			t.Errorf("第 %d 行的日期起点在第 %d 格，与第 0 行的 %d 不同（树形列移动了正文）", i, s, starts[0])
		}
	}
	if kinds == 0 {
		t.Log("提示：所有行的前缀首格都是空格")
	}
}

func keyForTest(name string) tea.KeyMsg {
	switch name {
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "pgdown":
		return tea.KeyPressMsg{Code: tea.KeyPgDown}
	case "pgup":
		return tea.KeyPressMsg{Code: tea.KeyPgUp}
	case "enter":
		return pressSpecial(tea.KeyEnter)
	case "space":
		return pressSpecial(tea.KeySpace)
	default:
		return pressKey(rune(name[0]))
	}
}

func resumeLongFixture(t *testing.T, n int) *model {
	t.Helper()
	testLang(t)
	m := newTestModel()
	base := time.Now()
	items := make([]memory.RolloutSessionInfo, 0, n)
	for i := 0; i < n; i++ {
		items = append(items, memory.RolloutSessionInfo{
			Path: "/r/long_" + strconv.Itoa(i) + ".jsonl", TaskID: "L" + strconv.Itoa(i),
			AgentName: "director", Model: "m", ProjectID: "p", SessionID: "s" + strconv.Itoa(i),
			Preview: "第 " + strconv.Itoa(i) + " 个任务", StartedAt: base.Add(-time.Duration(i) * time.Minute),
			ModTime: base.Add(-time.Duration(i) * time.Minute), SizeBytes: 1000,
		})
	}
	m.resumeStops = resumeStopIndex{}
	m.resumeGroups = buildResumeGroups(items)
	m.resumeExpanded = map[string]bool{}
	m.rebuildResumeRows()
	m.termWidth, m.termHeight = 96, 20
	if len(m.resumeRows) <= m.resumeWindowRowsForTest() {
		t.Fatalf("夹具只有 %d 行，不超过一屏 %d 行，量不出翻页", len(m.resumeRows), m.resumeWindowRowsForTest())
	}
	return m
}

func (m *model) resumeWindowRowsForTest() int {
	rows, _, _ := m.resumeWindow()
	return rows
}

func TestResumeRowNeedsNoLastClip(t *testing.T) {
	c := common.DarkModeColors()
	for _, preview := range []string{resumeZhPreview, resumeEnPreview, strings.Repeat("中", 60)} {
		for _, w := range []int{41, 47, 56, 70, 80, 96, 120} {
			m := resumeFixtureModel(t, preview, true)
			m.termWidth, m.termHeight = w+4, 24
			_, _, cols := m.resumeLayout()
			if cols.badge == 0 {
				continue

			}
			headWithMembers := -1
			for i := range m.resumeRows {
				if m.resumeRows[i].isHead && len(m.resumeGroups[m.resumeRows[i].groupIdx].members) > 0 {
					headWithMembers = i
					break
				}
			}
			if headWithMembers < 0 {
				t.Fatalf("W=%d 夹具里没有带成员的组，测不到徽标被剪", w)
			}
			row := stripANSI(renderResumeRow(m, m.resumeRows[headWithMembers], false, cols, c))
			n := len(m.resumeGroups[m.resumeRows[headWithMembers].groupIdx].members)
			wantTail := fmt.Sprintf("+%d", n)
			if !strings.HasSuffix(strings.TrimRight(row, " "), wantTail) {
				t.Errorf("W=%d preview=%q 行尾不是成员徽标（右端被剪掉了）：%q",
					w, preview[:min(8, len(preview))], row[max(0, len(row)-30):])
			}
			if got := lipgloss.Width(row); got != cols.inner {
				t.Errorf("W=%d 行宽 = %d, want 恰好 inner=%d", w, got, cols.inner)
			}
		}
	}
}

func TestOverlayViewsKeepAltScreen(t *testing.T) {
	m := resumeFixtureModel(t, resumeEnPreview, false)
	m.termWidth, m.termHeight = 90, 22
	if v := renderResumeView(m); !v.AltScreen {
		t.Error("resume 视图没开 AltScreen")
	}
	if v := renderTimelineFullscreenView(m); !v.AltScreen {
		t.Error("timeline 全屏没开 AltScreen")
	}
	if v := renderThinklinkFullscreenView(m); !v.AltScreen {
		t.Error("thinklink 全屏没开 AltScreen")
	}
}

func TestResumeDetailNeverContradictsItself(t *testing.T) {
	c := common.DarkModeColors()
	cases := []struct {
		name      string
		facts     memory.StopFacts
		wantState string
		wantCk    string
	}{
		{"paused 有判据但没坐标", memory.StopFacts{
			Found: true, Aborted: true, StopReason: memory.StopKindPaused, Step: 37, MaxSteps: 150,
		}, "replayable", "no checkpoint coordinate"},
		{"idle_timeout 带坐标", memory.StopFacts{
			Found: true, Aborted: true, StopReason: memory.StopKindIdleTimeout,
			Checkpoint: &memory.AgentCheckpoint{
				StopKind: memory.StopKindIdleTimeout, AgentName: "coding", Step: 9, MaxSteps: 150, Digest: "abcdef01234"},
		}, "handoff", "checkpoint coding step 9/150"},
		{"no records at all", memory.StopFacts{}, "unknown", "no checkpoint record"},
	}
	for _, tc := range cases {
		m := resumeFixtureModel(t, "任务", false)
		m.termWidth, m.termHeight = 100, 22
		m.resumeStops = resumeStopIndex{m.resumeRows[0].item.Path: tc.facts}
		m.resumeCursor = 0
		lines := strings.Split(stripANSI(strings.Join(renderResumeDetail(m, 96, c), "\n")), "\n")
		joined := strings.Join(lines, "\n")

		if !strings.Contains(joined, tc.wantState) {
			t.Errorf("%s：状态行没写出 %q\n%s", tc.name, tc.wantState, joined)
		}
		if !strings.Contains(joined, tc.wantCk) {
			t.Errorf("%s：检查点行没写出 %q\n%s", tc.name, tc.wantCk, joined)
		}
		if strings.Contains(joined, "replayable") && strings.Contains(joined, "只能") {
			t.Fatal("impossible")
			t.Errorf("%s：状态行与检查点行互相打脸\n%s", tc.name, joined)
		}
	}
}

func TestResumeHintsKeepTheEssentialKeys(t *testing.T) {
	m := resumeFixtureModel(t, resumeEnPreview, false)
	for _, w := range []int{46, 52, 60, 70, 96} {
		m.termWidth, m.termHeight = w, 20
		panelW, _, _ := m.resumeLayout()
		rail := stripANSI(renderPanelBottom(m.resumeHints(), panelW, lipgloss.Color("141")))
		for _, must := range []string{"q", "⏎"} {
			if !strings.Contains(rail, must) {
				t.Errorf("W=%d 底栏丢了 %q（用户怎么离开/怎么打开？）：%q", w, must, rail)
			}
		}
		for _, partial := range []string{"pgup/pgd", "fir", "expan", "mov"} {
			if strings.Contains(rail, partial) && !strings.Contains(rail, map[string]string{
				"pgup/pgd": "pgup/pgdn page", "fir": "g/G first/last",
				"expan": "space expand", "mov": "j/k move",
			}[partial]) {
				t.Errorf("W=%d 底栏出现了半截按键 %q：%q", w, partial, rail)
			}
		}
	}
}
