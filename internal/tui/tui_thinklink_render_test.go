package tui

import (
	"strings"
	"testing"

	"yagent/internal/thinklink"

	"charm.land/lipgloss/v2"
)

const structuredBlock = `goal: Analyze request and delegate coding
step: Repo-Agent returned the auth module map
reason: Need Coding-Agent to patch the token validator
plan:
- [x] Gather context via Repo-Agent
- [>] Delegate patch to Coding-Agent
- [ ] Verify with go build`

var thinklinkRenderMarkers = []string{"GOAL", "REASON", "PLAN", "✓", "▸", "○", "1/3"}

func TestThinklinkDetailLines_Structured(t *testing.T) {
	entry := ThinklinkEntry{Kind: "thought_plan", Content: structuredBlock}
	lines := thinklinkDetailLines(entry, 60)
	joined := strings.Join(lines, "\n")

	for _, want := range append(append([]string{}, thinklinkRenderMarkers...), "STEP") {
		if !strings.Contains(joined, want) {
			t.Errorf("detail render missing %q\n%s", want, joined)
		}
	}
	if !strings.Contains(joined, "Analyze request and delegate coding") {
		t.Errorf("goal value missing\n%s", joined)
	}
}

func TestThinklinkDetailLines_WidthBound(t *testing.T) {
	for _, innerW := range []int{20, 40, 60, 100} {
		entry := ThinklinkEntry{Kind: "thought_plan", Content: structuredBlock}
		for i, l := range thinklinkDetailLines(entry, innerW) {
			if w := lipgloss.Width(l); w > innerW {
				t.Errorf("innerW=%d line %d width=%d > %d: %q", innerW, i, w, innerW, l)
			}
		}
	}
}

func TestThinklinkDetailLines_WrapsLongValues(t *testing.T) {
	long := "goal: " + strings.Repeat("word ", 30) + "\nreason: short why\nplan:\n- [>] only item"
	entry := ThinklinkEntry{Kind: "thought_plan", Content: long}
	lines := thinklinkDetailLines(entry, 40)
	if len(lines) < 4 {
		t.Fatalf("expected long goal to wrap into multiple lines, got %d", len(lines))
	}
	gutter := strings.Repeat(" ", thinklinkLabelGutter)
	if !strings.HasPrefix(lines[1], gutter) {
		t.Errorf("continuation line not aligned to gutter: %q", lines[1])
	}
}

func TestThinklinkDetailLines_LegacyFallback(t *testing.T) {
	legacy := "## Thought & Plan\n### Thought Process\nI will read the file first."
	entry := ThinklinkEntry{Kind: "thought_plan", Content: legacy}
	joined := strings.Join(thinklinkDetailLines(entry, 60), "\n")
	if !strings.Contains(joined, "I will read the file first.") {
		t.Errorf("legacy content lost in fallback render:\n%s", joined)
	}
	if strings.Contains(joined, "GOAL") {
		t.Errorf("legacy content should not render as structured:\n%s", joined)
	}
}

func TestThinklinkListPreview_CurrentItem(t *testing.T) {
	entry := ThinklinkEntry{Kind: "thought_plan", Content: structuredBlock}
	if got := thinklinkListPreview(entry); got != "Delegate patch to Coding-Agent" {
		t.Errorf("preview = %q, want the in-progress plan item", got)
	}
}

func TestThinklinkListPreview_GoalFallback(t *testing.T) {
	entry := ThinklinkEntry{Kind: "thought_plan", Content: "goal: ship it\nreason: because\nplan:\n- [x] done"}
	if got := thinklinkListPreview(entry); got != "ship it" {
		t.Errorf("preview = %q, want goal", got)
	}
}

const mainPageMessage = "<thought>\n" +
	"goal: Analyze request and delegate coding\n" +
	"step: Repo-Agent returned the auth module map\n" +
	"reason: Need Coding-Agent to patch the token validator\n" +
	"plan:\n" +
	"- [x] Gather context via Repo-Agent\n" +
	"- [>] Delegate patch to Coding-Agent\n" +
	"- [ ] Verify with go build\n" +
	"</thought>\n\n" +
	"Answer: the validator is patched, verifying now."

func panelContentRows(rendered string) []string {
	var rows []string
	for _, line := range strings.Split(rendered, "\n") {
		runes := []rune(line)
		if len(runes) < 4 || runes[0] != '│' || runes[len(runes)-1] != '│' {
			continue
		}
		rows = append(rows, strings.TrimRight(string(runes[2:len(runes)-2]), " "))
	}
	return rows
}

func TestMainPage_ThoughtPanelMatchesFullscreenDetail(t *testing.T) {
	const width = 100
	m := newTestModel()
	e := logEntry{eventType: "ai_response", from: "director", content: mainPageMessage}
	rendered := stripANSI(m.renderSingleEntry(&e, width))

	blocks, _ := thinklink.SplitThoughtBlocks(mainPageMessage)
	if len(blocks) != 1 {
		t.Fatalf("fixture should carry one thought block, got %d", len(blocks))
	}
	want := thinklinkDetailLines(
		ThinklinkEntry{Kind: "thought_plan", Content: blocks[0]}, width-thinklinkPanelGutter-4)
	for i, l := range want {
		want[i] = strings.TrimRight(stripANSI(l), " ")
	}
	got := panelContentRows(rendered)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("panel body differs from fullscreen detail\nmain: %q\ndetail: %q", got, want)
	}

	for _, want := range append(append([]string{}, thinklinkRenderMarkers...), "◆ THOUGHT") {
		if !strings.Contains(rendered, want) {
			t.Errorf("panel missing %q:\n%s", want, rendered)
		}
	}
	for _, forbidden := range []string{"<thought>", "</thought>", "goal: Analyze"} {
		if strings.Contains(rendered, forbidden) {
			t.Errorf("panel leaked raw block text %q:\n%s", forbidden, rendered)
		}
	}
	if !strings.Contains(rendered, "the validator is patched") {
		t.Errorf("answer text lost next to the panel:\n%s", rendered)
	}
}

func TestMainPage_ThoughtPanelWidthMatrix(t *testing.T) {
	for _, width := range []int{30, 40, 50, 60, 80, 100, 120, 160, 200, 240} {
		m := newTestModel()
		m.viewport.SetWidth(width)
		m.glamourRenderer = m.getGlamourRenderer(width - 6)
		e := logEntry{eventType: "ai_response", from: "director", content: mainPageMessage}
		for i, line := range strings.Split(m.renderSingleEntry(&e, width), "\n") {
			if w := lipgloss.Width(line); w > width-2 {
				t.Fatalf("width=%d line %d: %d > %d: %q", width, i, w, width-2, stripANSI(line))
			}
		}
	}
}

func TestMainPage_PlainResponseKeepsMarkdownPath(t *testing.T) {
	m := newTestModel()
	e := logEntry{eventType: "ai_response", from: "director", content: "**plain** answer, no thinking"}
	rendered := stripANSI(m.renderSingleEntry(&e, 100))
	if strings.Contains(rendered, "THOUGHT") || strings.Contains(rendered, "╭") {
		t.Errorf("plain answer got a thought panel:\n%s", rendered)
	}
	if !strings.Contains(rendered, "plain") {
		t.Errorf("plain answer lost:\n%s", rendered)
	}
}

func TestMainPage_StreamedBlockRendersOnceClosed(t *testing.T) {
	m := newTestModel()
	const width = 100
	open := logEntry{eventType: "ai_stream", from: "director", streaming: true,
		streamContent: "<thought>\ngoal: g\nreason: r\n"}
	if out := stripANSI(m.renderSingleEntry(&open, width)); strings.Contains(out, "THOUGHT") {
		t.Errorf("unterminated block should stay raw:\n%s", out)
	}

	closed := logEntry{eventType: "ai_stream", from: "director", streaming: true,
		streamContent: "<thought>\ngoal: g\nreason: r\n</thought>\n\nhalf an answer"}
	out := stripANSI(m.renderSingleEntry(&closed, width))
	if !strings.Contains(out, "◆ THOUGHT") || !strings.Contains(out, "GOAL") {
		t.Errorf("closed block should render as a panel:\n%s", out)
	}
	if strings.Contains(out, "goal: g") {
		t.Errorf("closed block leaked the raw thought text:\n%s", out)
	}
	if !strings.Contains(out, "half an answer▌") {
		t.Errorf("stream cursor should stay at the tail:\n%s", out)
	}
}

func TestMainPage_MultipleBlocksStackPanels(t *testing.T) {
	m := newTestModel()
	e := logEntry{eventType: "ai_response", from: "director",
		content: "<thought>\ngoal: a\nreason: b\n</thought>\nmid\n" +
			"<thought>\ngoal: c\nreason: d\n</thought>\ntail"}
	rendered := stripANSI(m.renderSingleEntry(&e, 100))
	if n := strings.Count(rendered, "◆ THOUGHT"); n != 2 {
		t.Errorf("want 2 panels, got %d:\n%s", n, rendered)
	}
	if !strings.Contains(rendered, "mid") || !strings.Contains(rendered, "tail") {
		t.Errorf("prose lost between panels:\n%s", rendered)
	}
}
