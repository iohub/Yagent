package tui

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"yagent/internal/memory"

	"charm.land/lipgloss/v2"
)

func stopIndexFixture(t *testing.T) (*model, []memory.RolloutSessionInfo) {
	t.Helper()
	testLang(t)
	base := time.Now()
	items := []memory.RolloutSessionInfo{
		{Path: "/r/main.jsonl", TaskID: "T1", AgentName: "director", Model: "qwen3-coder",
			ProjectID: "7f3a2b", Preview: "重构 resume 界面", StartedAt: base, ModTime: base},
		{Path: "/r/main_coding.jsonl", TaskID: "T1", AgentName: "coding", Model: "deepseek-v3",
			ProjectID: "7f3a2b", Preview: "改列宽分配", StartedAt: base.Add(time.Minute), ModTime: base.Add(time.Minute)},
		{Path: "/r/old.jsonl", AgentName: "director", Model: "gpt-4.1",
			Preview: "已经跑完的那个任务", StartedAt: base.Add(-time.Hour), ModTime: base.Add(-time.Hour)},
	}
	m := newTestModel()
	return m, items
}

func TestResumeRowKeepsGroupedByStateThenByRecency(t *testing.T) {
	m, items := stopIndexFixture(t)
	m.resumeStops = resumeStopIndex{
		"/r/main.jsonl":        {Found: true, Finished: true},
		"/r/main_coding.jsonl": {Found: true, Aborted: true, StopReason: memory.StopKindPaused},
		"/r/old.jsonl":         {},
	}
	m.resumeGroups = sortResumeGroupsByState(buildResumeGroups(items), m.resumeStops)
	m.resumeExpanded = map[string]bool{}
	m.rebuildResumeRows()

	if len(m.resumeRows) != 2 {
		t.Fatalf("rows = %d, want 2（T1 一组 + old 一组）", len(m.resumeRows))
	}
	if got := m.resumeRows[0].item.Path; got != "/r/main.jsonl" {
		t.Errorf("first group = %s, want /r/main.jsonl（groupRank 必须看成员，不能只看主会话）", got)
	}
}

func TestResumeMetaCarriesCountsAndFitsTheRail(t *testing.T) {
	m, items := stopIndexFixture(t)
	m.resumeGroups = buildResumeGroups(items)
	m.resumeExpanded = map[string]bool{}
	m.resumeStops = resumeStopIndex{
		"/r/main.jsonl": {Found: true, Aborted: true, StopReason: memory.StopKindCancelled},
	}

	for _, w := range []int{44, 60, 80, 104, 160} {
		m.termWidth, m.termHeight = w, 20
		panelW, inner, _ := m.resumeLayout()
		rail := renderPanelTop(m.resumeLabel(inner), m.resumeMeta(inner), panelW, lipgloss.Color("141"))
		if got := lipgloss.Width(rail); got != panelW {
			t.Errorf("W=%d 顶栏宽 = %d, want 精确等于 panelW %d\n%q", w, got, panelW, stripANSI(rail))
		}
		if !strings.Contains(stripANSI(rail), "1/2") {
			t.Errorf("W=%d 顶栏丢了可续计数（应当有 1 组可续 / 共 2 组）：%q", w, stripANSI(rail))
		}
	}
}

func TestResumeMetaCountsTasksNotRows(t *testing.T) {
	m, items := stopIndexFixture(t)
	m.resumeStops = resumeStopIndex{
		"/r/main.jsonl":        {Found: true, Aborted: true, StopReason: memory.StopKindCancelled},
		"/r/main_coding.jsonl": {Found: true, Aborted: true, StopReason: memory.StopKindPaused},
	}
	m.resumeExpanded = map[string]bool{}
	for _, g := range buildResumeGroups(items) {
		m.resumeExpanded[g.key] = true

	}
	m.resumeGroups = buildResumeGroups(items)
	m.rebuildResumeRows()
	if len(m.resumeRows) <= len(m.resumeGroups) {
		t.Fatalf("夹具没展开出额外行（rows=%d groups=%d），测不到这个区分", len(m.resumeRows), len(m.resumeGroups))
	}

	m.termWidth, m.termHeight = 100, 20
	_, inner, _ := m.resumeLayout()
	meta := m.resumeMeta(inner)
	want := strconv.Itoa(resumableGroups(m.resumeStops, m.resumeGroups)) + "/" +
		strconv.Itoa(len(m.resumeGroups))
	if !strings.Contains(meta, want) {
		t.Errorf("meta = %q, want 按组计数 %q（不是按行）", meta, want)
	}
}
