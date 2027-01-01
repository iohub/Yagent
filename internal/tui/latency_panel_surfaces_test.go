package tui

import (
	"strings"
	"testing"
	"time"

	"yagent/internal/memory"

	"charm.land/lipgloss/v2"
)

func footerLatencyModel(t *testing.T, w, h int) *model {
	t.Helper()
	m := chromeTestModel(t, w, h)
	m.taskStarted = true
	m.inputTokens = 120000
	m.outputTokens = 34000
	m.totalInputTokens = 154000
	m.tokenUsagePerAgent = map[string]*AgentTokenUsage{
		"Director": {AgentName: "Director", TotalInputTokens: 154000, OutputTokens: 34000},
	}
	base := time.Now()
	m.latency.taskStart = base.Add(-210 * time.Second)
	m.latency.endedAt = base
	for i, d := range []time.Duration{900 * time.Millisecond, 8900 * time.Millisecond, 21 * time.Second} {
		m.latency.observe(latencySample{id: "s", label: "search_by_regex", dur: d,
			ts: base.Add(time.Duration(i) * time.Second), agent: "Coding"})
	}
	return m
}

func TestLatencyFooterRow_AppearsWhenSidebarHidden(t *testing.T) {
	m := footerLatencyModel(t, 100, 34)
	if m.dashboardVisible() {
		t.Fatal("夹具本该让侧栏不可见，footer 这条路才走得到")
	}
	block := m.tokenDashboardBlock()
	if !strings.Contains(stripANSI(block), "⧗") {
		t.Errorf("底部面板没有 ⧗ 那行：\n%s", stripANSI(block))
	}
	if !strings.Contains(stripANSI(block), "total 3.5m") {
		t.Errorf("底部那行没带 total：\n%s", stripANSI(block))
	}
}

func TestLatencyFooterRow_NeverExceedsInner(t *testing.T) {
	for _, w := range []int{30, 40, 44, 50, 62, 80, 120, 240} {
		m := footerLatencyModel(t, w, 30)
		inner := m.footerInnerWidth()
		row := latencySummaryRow(m.latencySnapshot(), inner)
		if row == "" {
			t.Errorf("w=%d 时那行为空（total 明明有 3.5m）", w)
			continue
		}
		if got := lipgloss.Width(row); got > inner {
			t.Errorf("w=%d inner=%d 行宽 %d 超出：%q", w, inner, got, stripANSI(row))
		}
	}
}

func TestLatencyFooterRow_CountedInFooterHeight(t *testing.T) {
	with := footerLatencyModel(t, 100, 34)
	with.invalidateFooterCache()
	hWith := with.computeFooterHeight()

	without := footerLatencyModel(t, 100, 34)
	without.latency = latencyStats{}
	without.invalidateFooterCache()
	hWithout := without.computeFooterHeight()

	if !strings.Contains(stripANSI(with.tokenDashboardBlock()), "⧗") {
		t.Fatal("夹具的底部面板没有 ⧗ 行，下面的比较是空跑")
	}
	if strings.Contains(stripANSI(without.tokenDashboardBlock()), "⧗") {
		t.Fatal("清空耗时账后底部仍给 ⧗ 行，行数差就不是这一行造成的")
	}
	if got := hWith - hWithout; got != 1 {
		t.Errorf("加了 ⧗ 行后 footer 长了 %d 行, want 1（computeFooterHeight 没数到它 → 整屏会抖）", got)
	}
}

func TestLatencyFooterWidthLadder(t *testing.T) {
	m := footerLatencyModel(t, 100, 34)
	s := m.latencySnapshot()

	narrow := stripANSI(latencySummaryRow(s, 28))
	if !strings.Contains(narrow, "total") {
		t.Errorf("28 列时连 total 都没了：%q", narrow)
	}
	if strings.Contains(narrow, "▲") || strings.Contains(narrow, "p50") {
		t.Errorf("28 列还留着细节段：%q", narrow)
	}

	wide := stripANSI(latencySummaryRow(s, 100))
	for _, want := range []string{"▲", "p50"} {
		if !strings.Contains(wide, want) {
			t.Errorf("100 列少了 %q：%q", want, wide)
		}
	}
}

func TestLatencyFooterEmptyWhenNothingToShow(t *testing.T) {
	m := chromeTestModel(t, 100, 34)
	if got := latencySummaryRow(m.latencySnapshot(), 94); got != "" {
		t.Errorf("空闲态底部给了行：%q", stripANSI(got))
	}
}

func TestApplyRestoredMemory_LatencySeededWithTimeline(t *testing.T) {
	m := restoreTestModel(t)
	msgs := []memory.ChatMessage{
		{Type: memory.MessageTypeHuman, Content: "go", Timestamp: time.Now()},
	}
	for i, d := range []float64{1.2, 8.9, 0.4} {
		id := string(rune('a' + i))
		msgs = append(msgs,
			restoreAssistant("", restoreCall("c"+id, "read_file", `{"target_file":"f"}`)),
			restoreToolResult("c"+id, "body", map[string]interface{}{"duration_seconds": d}),
		)
	}
	msgs = append(msgs,
		restoreAssistant("", restoreCall("c9", "run_bash", `{"command":"ls"}`)),
		restoreToolResult("c9", "ok", map[string]interface{}{"duration_seconds": 21.0}),
		restoreAssistant("", restoreCall("c10", "list_dir", `{"path":"."}`)),
		restoreToolResult("c10", "ok", nil),
	)

	applyRestoredMemory(m, restoreMemory(msgs...), "task-lat", "/repo", "Resumed")

	var timed int
	for _, e := range m.timelineEntries {
		if e.Duration > 0 {
			timed++
		}
		for _, sub := range e.SubEntries {
			if sub.Duration > 0 {
				timed++
			}
		}
	}
	if timed == 0 {
		t.Fatal("恢复的时间线一条时长都没有 —— 夹具失效，下面的断言会是空跑")
	}
	if len(m.latency.samples) != timed {
		t.Errorf("窗口 = %d 条样本, want %d（时间线里有 %d 条带时长）",
			len(m.latency.samples), timed, timed)
	}

	s := m.latency.snapshot(time.Now())
	if s.count != timed {
		t.Errorf("签名里的分母 n = %d, want %d", s.count, timed)
	}

	if len(s.board) == 0 {
		t.Fatalf("具名榜是空的，而窗口里有 %d 条样本：%+v", len(s.samples), s.samples)
	}
	if s.board[0].label != "run_bash" {
		t.Errorf("榜首 = %q, want run_bash（21s 那条）", s.board[0].label)
	}

	if !m.latency.taskStart.IsZero() {
		t.Errorf("恢复路径不该盖任务起点：%v", m.latency.taskStart)
	}
	if got := latencyTotalText(s.total); got != "—" {
		t.Errorf("恢复会话的 total = %q, want —", got)
	}
}
