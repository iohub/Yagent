package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/rivo/uniseg"

	"yagent/internal/thinklink"
)

// Palette matches the dashboard design language: lavender accent + indigo rounded border + dim labels / bright values.
var (
	tlAccent    = lipgloss.Color("141") // ◆ icon, selected row rail, field labels
	tlBorderFg  = lipgloss.Color("62")  // detail panel rounded border
	tlTitleFg   = lipgloss.Color("250") // title near-white
	tlHairFg    = lipgloss.Color("238") // hairline separator
	tlDimFg     = lipgloss.Color("241") // secondary information
	tlRailFg    = lipgloss.Color("236") // unselected row rail
	tlUserChip  = lipgloss.Color("75")  // USER chip background (soft blue)
	tlPlanChip  = lipgloss.Color("214") // PLAN chip background (warm gold)
	tlChipFg    = lipgloss.Color("16")  // chip foreground (near black)
	tlPreviewFg = lipgloss.Color("246") // unselected row preview
	tlSelPrevFg = lipgloss.Color("252") // selected row preview

	tlGoalFg    = lipgloss.Color("252") // GOAL value: bright white, the most prominent
	tlFieldFg   = lipgloss.Color("246") // STEP/REASON values
	tlDoneFg    = lipgloss.Color("114") // completed item ✓ (soft green)
	tlCurrentFg = lipgloss.Color("141") // in-progress item ▸ (lavender accent)
	tlPendingFg = lipgloss.Color("238") // pending item ○ (dim)
	tlDoneText  = lipgloss.Color("240") // completed item text (de-emphasized)
)

var (
	thinklinkTitleStyle  = lipgloss.NewStyle().Bold(true).Foreground(tlTitleFg)
	thinklinkDimStyle    = lipgloss.NewStyle().Foreground(tlDimFg)
	thinklinkHairStyle   = lipgloss.NewStyle().Foreground(tlHairFg)
	thinklinkBorderStyle = lipgloss.NewStyle().Foreground(tlBorderFg)
	// thinklinkNoticeStyle is the bottom bar line in fullscreen explaining "why that key did nothing": warm gold (same as the PLAN chip),
	// kept distinct from dim keycaps — a notice is not decoration, it is the answer to the key the user just pressed.
	thinklinkNoticeStyle = lipgloss.NewStyle().Bold(true).Foreground(tlPlanChip)

	tlFieldLabelStyle = lipgloss.NewStyle().Bold(true).Foreground(tlAccent)
	tlGoalValueStyle  = lipgloss.NewStyle().Foreground(tlGoalFg)
	tlFieldValueStyle = lipgloss.NewStyle().Foreground(tlFieldFg)
	tlDoneGlyphStyle  = lipgloss.NewStyle().Bold(true).Foreground(tlDoneFg)
	tlCurGlyphStyle   = lipgloss.NewStyle().Bold(true).Foreground(tlCurrentFg)
	tlPendGlyphStyle  = lipgloss.NewStyle().Foreground(tlPendingFg)
	tlDoneTextStyle   = lipgloss.NewStyle().Foreground(tlDoneText)
	tlCurTextStyle    = lipgloss.NewStyle().Bold(true).Foreground(tlSelPrevFg)
	tlPendTextStyle   = lipgloss.NewStyle().Foreground(tlPreviewFg)
)

// thinklinkLabelGutter is the alignment slot width for field labels in the structured detail ("REASON" 6 + 2 spaces).
const thinklinkLabelGutter = 8

func thinklinkChip(kind string, selected bool) string {
	label, bg := "PLAN", tlPlanChip
	if kind == "user_input" {
		label, bg = "USER", tlUserChip
	}
	style := lipgloss.NewStyle().
		Background(bg).
		Foreground(tlChipFg).
		Bold(true)
	if selected {
		style = style.Underline(true)
	}
	return style.Render(label)
}

func enterThinklinkMode(m *model) tea.Cmd {
	m.thinklinkMode = true
	if n := len(thinklinkVisibleEntries(m)); n > 0 {
		m.thinklinkCursor = n - 1
	} else {
		m.thinklinkCursor = 0
	}
	m.thinklinkDetailActive = false
	m.thinklinkNotice = ""
	initThinklinkViewport(m)
	syncThinklinkDetail(m)
	m.invalidateFooterCache()
	return nil
}

func exitThinklinkMode(m *model) {
	m.thinklinkMode = false
	m.thinklinkCursor = 0
	m.thinklinkVP = nil
	m.thinklinkDetailActive = false
	m.thinklinkAgentFilter = ""
	m.thinklinkNotice = ""
	m.invalidateFooterCache()
}

// An empty Agent name comes from a legacy rollout restored by /resume — they only show up in the "all" view.
func thinklinkAgentOptions(entries []ThinklinkEntry) []string {
	var out []string
	for _, e := range entries {
		if e.Agent == "" {
			continue
		}
		seen := false
		for _, a := range out {
			if a == e.Agent {
				seen = true
				break
			}
		}
		if !seen {
			out = append(out, e.Agent)
		}
	}
	return out
}

// thinklinkVisibleEntries are the entries under the current filter; both the cursor and the list are based on this.
func thinklinkVisibleEntries(m *model) []ThinklinkEntry {
	if m.thinklinkAgentFilter == "" {
		return m.thinklinkEntries
	}
	out := make([]ThinklinkEntry, 0, len(m.thinklinkEntries))
	for _, e := range m.thinklinkEntries {
		if e.Agent == m.thinklinkAgentFilter {
			out = append(out, e)
		}
	}
	return out
}

// cycleThinklinkAgentFilter cycles All -> each Agent and moves the cursor to the last entry of the new list.
func cycleThinklinkAgentFilter(m *model) {
	opts := thinklinkAgentOptions(m.thinklinkEntries)
	if len(opts) == 0 {
		return
	}
	if m.thinklinkAgentFilter == "" {
		m.thinklinkAgentFilter = opts[0]
	} else {
		next := ""
		for i, a := range opts {
			if a == m.thinklinkAgentFilter && i+1 < len(opts) {
				next = opts[i+1]
				break
			}
		}
		m.thinklinkAgentFilter = next // after the last Agent comes back to All
	}
	m.thinklinkDetailActive = false
	initThinklinkViewport(m)
	m.thinklinkCursor = len(thinklinkVisibleEntries(m)) - 1
	syncThinklinkDetail(m)
	m.invalidateFooterCache()
}

// thinklinkDetailHeight computes the detail area height (about 40% of terminal height, clamped to [3, termHeight-6]).
func thinklinkDetailHeight(m *model) int {
	h := m.termHeight * 2 / 5
	if h < 3 {
		h = 3
	}
	if maxH := m.termHeight - 6; h > maxH {
		h = maxH
	}
	if h < 1 {
		h = 1
	}
	return h
}

// thinklinkDetailWidth: detail panel content width = terminal width - border (2) - padding (2).
func thinklinkDetailWidth(m *model) int {
	w := m.termWidth - 4
	if w < 10 {
		w = 10
	}
	return w
}

func initThinklinkViewport(m *model) {
	vp := viewport.New()
	vp.SetWidth(thinklinkDetailWidth(m))
	vp.SetHeight(thinklinkDetailHeight(m))
	m.thinklinkVP = &vp
}

func syncThinklinkDetail(m *model) {
	clampThinklinkCursor(m)
	if m.thinklinkVP == nil {
		return
	}
	visible := thinklinkVisibleEntries(m)
	entry := ThinklinkEntry{}
	if m.thinklinkCursor >= 0 && m.thinklinkCursor < len(visible) {
		entry = visible[m.thinklinkCursor]
	}
	content := thinklinkDetailContent(entry, thinklinkDetailWidth(m))
	m.thinklinkVP.SetContent(content)
	m.thinklinkVP.GotoTop()
}

func clampThinklinkCursor(m *model) {
	n := len(thinklinkVisibleEntries(m))
	if m.thinklinkCursor >= n {
		m.thinklinkCursor = n - 1
	}
	if m.thinklinkCursor < 0 {
		m.thinklinkCursor = 0
	}
}

func truncateThinklinkRunes(s string, max int) string {
	// The "runes" in the name is legacy: truncation has always been by display column width (see truncateToDisplayWidth);
	// truncating by rune count breaks column width on CJK / emoji.
	return truncateToDisplayWidth(s, max)
}

// Skip the "Thought & Plan" title line (every plan block starts with it, zero preview value); fall back to it only when everything is title.
func firstThinklinkLine(s string) string {
	fallback := ""
	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		clean := strings.TrimLeft(trimmed, "#>*- \t")
		if strings.EqualFold(clean, "Thought & Plan") {
			if fallback == "" {
				fallback = clean
			}
			continue
		}
		return clean
	}
	if fallback != "" {
		return fallback
	}
	return "(empty)"
}

// Word-wrap, hard-cut overlong words; an empty string returns a one-element empty slice so the caller always has a row to render.
// Measurement is by display columns (one CJK char = two columns), not rune count — a CJK line wrapped by runes overflows
// twice the column width and tears open the thought panel's rounded border.
func wrapWords(s string, width int) []string {
	if width < 4 {
		width = 4
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		words := strings.Fields(para)
		if len(words) == 0 {
			out = append(out, "")
			continue
		}
		cur := ""
		curW := 0
		for _, w := range words {
			for cellWidth(w) > width { // hard-cut an overlong word
				head, tail := cutCells(w, width)
				if cur != "" {
					out = append(out, cur)
					cur, curW = "", 0
				}
				out = append(out, head)
				w = tail
			}
			ww := cellWidth(w)
			switch {
			case cur == "":
				cur, curW = w, ww
			case curW+1+ww <= width:
				cur += " " + w
				curW += 1 + ww
			default:
				out = append(out, cur)
				cur, curW = w, ww
			}
		}
		if cur != "" {
			out = append(out, cur)
		}
	}
	if len(out) == 0 {
		out = []string{""}
	}
	return out
}

func cellWidth(s string) int { return uniseg.StringWidth(s) }

// cutCells cuts a word at display column width, returning the two halves; the cut always lands on a grapheme
// cluster boundary (combining marks and emoji must not be split in the middle). The overflowing cluster goes to tail — it is "does not fit", not "drop it".
func cutCells(s string, width int) (head, tail string) {
	if width <= 0 {
		return "", s
	}
	used := 0
	gr := uniseg.NewGraphemes(s)
	for gr.Next() {
		w := uniseg.StringWidth(gr.Str())
		if used+w > width {
			start, _ := gr.Positions()
			return s[:start], s[start:]
		}
		used += w
	}
	return s, ""
}

func thinklinkDetailContent(entry ThinklinkEntry, innerW int) string {
	return strings.Join(thinklinkDetailLines(entry, innerW), "\n")
}

// User input and unstructured (legacy markdown) content use plain word wrapping; structured thought blocks use field rendering.
func thinklinkDetailLines(entry ThinklinkEntry, innerW int) []string {
	if innerW < 10 {
		innerW = 10
	}
	if entry.Kind == "user_input" {
		return renderRawDetailLines(entry.Content, innerW, lipgloss.NewStyle().Foreground(tlSelPrevFg))
	}
	tp := thinklink.ParseThoughtPlan(entry.Content)
	if tp.Empty() {
		return renderRawDetailLines(entry.Content, innerW, tlFieldValueStyle)
	}
	return renderThoughtPlanLines(tp, innerW)
}

func renderRawDetailLines(content string, innerW int, style lipgloss.Style) []string {
	wrapped := wrapWords(strings.TrimSpace(content), innerW)
	out := make([]string, 0, len(wrapped))
	for _, l := range wrapped {
		if l == "" {
			out = append(out, "")
			continue
		}
		out = append(out, style.Render(l))
	}
	return out
}

func renderThoughtPlanLines(tp thinklink.ThoughtPlan, innerW int) []string {
	var out []string
	out = append(out, renderFieldLines("GOAL", tp.Goal, innerW, tlGoalValueStyle)...)
	out = append(out, renderFieldLines("STEP", tp.Step, innerW, tlFieldValueStyle)...)
	out = append(out, renderFieldLines("REASON", tp.Reason, innerW, tlFieldValueStyle)...)

	if len(tp.Plan) > 0 {
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, renderPlanHeader(tp.Plan, innerW))
		for _, item := range tp.Plan {
			out = append(out, renderPlanItemLines(item, innerW)...)
		}
	}
	if len(out) == 0 {
		out = []string{""}
	}
	return out
}

// Values word-wrap and continuation lines align after the label slot; an empty value returns nil (takes no line).
func renderFieldLines(label, value string, innerW int, valStyle lipgloss.Style) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	textW := innerW - thinklinkLabelGutter
	if textW < 8 {
		textW = 8
	}
	wrapped := wrapWords(value, textW)
	out := make([]string, 0, len(wrapped))
	pad := thinklinkLabelGutter - len(label)
	if pad < 1 {
		pad = 1
	}
	labelPart := tlFieldLabelStyle.Render(label) + strings.Repeat(" ", pad)
	gutter := strings.Repeat(" ", thinklinkLabelGutter)
	for i, l := range wrapped {
		if i == 0 {
			out = append(out, labelPart+valStyle.Render(l))
			continue
		}
		out = append(out, gutter+valStyle.Render(l))
	}
	return out
}

func renderPlanHeader(items []thinklink.PlanItem, innerW int) string {
	done := 0
	for _, it := range items {
		if it.Status == thinklink.PlanDone {
			done++
		}
	}
	left := tlFieldLabelStyle.Render("PLAN")
	right := thinklinkDimStyle.Render(fmt.Sprintf("%d/%d ", done, len(items)))
	fill := innerW - lipgloss.Width(left) - lipgloss.Width(right)
	if fill < 1 {
		fill = 1
	}
	return left + strings.Repeat(" ", fill) + right
}

func renderPlanItemLines(item thinklink.PlanItem, innerW int) []string {
	switch item.Status {
	case thinklink.PlanDone:
		return renderPlanItem("✓", tlDoneGlyphStyle, item.Text, tlDoneTextStyle, innerW)
	case thinklink.PlanCurrent:
		return renderPlanItem("▸", tlCurGlyphStyle, item.Text, tlCurTextStyle, innerW)
	default:
		return renderPlanItem("○", tlPendGlyphStyle, item.Text, tlPendTextStyle, innerW)
	}
}

// renderPlanItem lays out one plan item: 2-space indent + icon (1) + space (1) = a 4-column prefix, text takes the rest.
func renderPlanItem(mark string, glyphStyle lipgloss.Style, text string, textStyle lipgloss.Style, innerW int) []string {
	const indent = "  "
	prefix := indent + glyphStyle.Render(mark) + " "
	contPrefix := indent + "  " + " " // aligns with the text start (icon width 1 + space 1)
	textW := innerW - 4
	if textW < 8 {
		textW = 8
	}
	wrapped := wrapWords(strings.TrimSpace(text), textW)
	out := make([]string, 0, len(wrapped))
	for i, l := range wrapped {
		if i == 0 {
			out = append(out, prefix+textStyle.Render(l))
			continue
		}
		out = append(out, contPrefix+textStyle.Render(l))
	}
	return out
}

// Preview source priority: user_input takes the first non-empty line; structured prefers the in-progress item, then GOAL; fallback is the first non-empty line.
func thinklinkListPreview(entry ThinklinkEntry) string {
	if entry.Kind == "user_input" {
		return firstThinklinkLine(entry.Content)
	}
	tp := thinklink.ParseThoughtPlan(entry.Content)
	if !tp.Empty() {
		for _, it := range tp.Plan {
			if it.Status == thinklink.PlanCurrent && strings.TrimSpace(it.Text) != "" {
				return it.Text
			}
		}
		if strings.TrimSpace(tp.Goal) != "" {
			return tp.Goal
		}
	}
	return firstThinklinkLine(entry.Content)
}

// Ordered by importance: the narrower the terminal, the earlier trailing keycaps are dropped; the whole line must stay within terminal width (wrapping adds a line and pushes down the detail panel start).
var thinklinkHintCells = [][2]string{
	{"↑/↓", "select"},
	{"enter", "scroll detail"},
	{"g", "top"},
	{"f", "filter agent"},
	{"b", "fork"},
	{"esc/q", "close"},
}

func thinklinkHintLine(width int) string {
	var sb strings.Builder
	sb.WriteString(" ")
	used := 1
	for _, c := range thinklinkHintCells {
		cell := dashKeycap(c[0], c[1])
		w := lipgloss.Width(cell)
		if used+w > width {
			break
		}
		sb.WriteString(cell)
		used += w
	}
	return thinklinkDimStyle.Render(sb.String())
}

// thinklinkFooterLine is the bottom bar line: show the notice if there is one (why b did nothing, why reading the fork failed),
// otherwise the keycaps. Both share one line, so the line budget in renderThinklinkFullscreenView (that -5) does not change —
// one extra line means one extra screen line, and in AltScreen what gets clipped is the detail panel's bottom edge.
func thinklinkFooterLine(m *model, width int) string {
	if m.thinklinkNotice == "" {
		return thinklinkHintLine(width)
	}
	text := " ⚠ " + m.thinklinkNotice
	if width > 0 && cellWidth(text) > width {
		head, _ := cutCells(text, width)
		text = head
	}
	return thinklinkNoticeStyle.Render(text)
}

func thinklinkHeader(m *model, width int) string {
	diamond := lipgloss.NewStyle().Foreground(tlAccent).Bold(true).Render("◆ ")
	title := thinklinkTitleStyle.Render("Thinklink")
	sub := "  user inputs & thought plans"
	if m.thinklinkAgentFilter != "" {
		sub += " · " + m.thinklinkAgentFilter
	}
	left := diamond + title + thinklinkDimStyle.Render(sub)

	visible := len(thinklinkVisibleEntries(m))
	countText := fmt.Sprintf("%d", visible)
	if m.thinklinkAgentFilter != "" {
		countText = fmt.Sprintf("%d/%d", visible, len(m.thinklinkEntries))
	}
	count := lipgloss.NewStyle().Bold(true).Foreground(tlTitleFg).Render(countText)
	right := count + thinklinkDimStyle.Render(" entries ")

	fill := width - lipgloss.Width(right)
	if fill < lipgloss.Width(left) {
		fill = lipgloss.Width(left)
	}
	line := lipgloss.NewStyle().Width(fill).Render(left) + right
	if lipgloss.Width(line) > width {
		line = lipgloss.NewStyle().MaxWidth(width).Render(line)
	}
	return line
}

func thinklinkFullscreenUpdate(msg tea.Msg, m *model) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		// Any key press first clears the previous notice: a notice is "the answer to the last key" and must not stick around.
		// If it still does not hold this time, the branch below writes a new one.
		m.thinklinkNotice = ""
		switch msg.String() {
		case "esc", "q":
			exitThinklinkMode(m)
			return m, nil
		case "up", "k":
			if m.thinklinkDetailActive && m.thinklinkVP != nil {
				m.thinklinkVP.ScrollUp(1)
			} else if m.thinklinkCursor > 0 {
				m.thinklinkCursor--
				syncThinklinkDetail(m)
			}
			return m, nil
		case "down", "j":
			if m.thinklinkDetailActive && m.thinklinkVP != nil {
				m.thinklinkVP.ScrollDown(1)
			} else if m.thinklinkCursor < len(thinklinkVisibleEntries(m))-1 {
				m.thinklinkCursor++
				syncThinklinkDetail(m)
			}
			return m, nil
		case "enter":
			m.thinklinkDetailActive = !m.thinklinkDetailActive
			return m, nil
		case "f":
			// Director/Coding/Browser blocks are interleaved within one delegation and Browser alone can contribute hundreds per round; without filtering it is basically unreadable.
			cycleThinklinkAgentFilter(m)
			return m, nil
		case "b":
			// fork: open a new session with the cursor's entry as the cut point. When preconditions fail, startThinklinkFork only writes one
			// thinklinkNotice (rendered in the bottom bar) with cmd nil — same as other local keys, it does not touch the listen chain.
			return m, m.startThinklinkFork()
		case "g":
			if m.thinklinkDetailActive && m.thinklinkVP != nil {
				m.thinklinkVP.GotoTop()
			} else {
				m.thinklinkCursor = 0
				syncThinklinkDetail(m)
			}
			return m, nil
		}
	case tea.WindowSizeMsg:
		m.termWidth = msg.Width
		m.termHeight = msg.Height
		initThinklinkViewport(m)
		syncThinklinkDetail(m)
		m.invalidateFooterCache()
		return m, nil
	case forkRolloutMsg:
		// The prefix came back: exit fullscreen first (the new tab's body must not sit under fullscreen), then hand over to the shared handler.
		// No listen chain top-up here: this msg does not "consume an event"; the pending listenForEvents is still on the chain,
		// and adding one would make two goroutines race for the same channel.
		exitThinklinkMode(m)
		m.handleForkRolloutMsg(msg)
		return m, nil
	case taskEventMsg:
		// Must forward: the handler has its own guard and relinks listenForEvents (one-shot cmd, no replay queue); dropping the event would permanently stall the main UI after leaving fullscreen.
		return m.handleTaskEventMsg(msg)
	case taskCompleteMsg:
		// taskCompleteMsg is the only place taskRunning is cleared; dropping it during fullscreen leaves the UI stuck in "running" forever; exit fullscreen first, then forward so the completion/error dialog is visible.
		exitThinklinkMode(m)
		return m.handleTaskCompleteMsg(msg)
	case tickMsg:
		// Only relink the tick chain, never call handleTickMsg: it directly manipulates the main UI viewport hidden under fullscreen, which corrupts the display.
		if m.taskRunning {
			return m, m.armTick()
		}
		m.stopTick()
		return m, nil
	}
	// The fallback branch matches the main Update dialog policy: while a task runs, relink both event and tick chains, otherwise the main UI never refreshes after leaving fullscreen.
	if m.taskRunning {
		return m, tea.Batch(listenForEvents(m.eventCh), m.ensureTick())
	}
	return m, nil
}

func renderThinklinkFullscreenView(m *model) tea.View {
	width, height := m.termWidth, m.termHeight
	var b strings.Builder

	b.WriteString(thinklinkHeader(m, width) + "\n")
	b.WriteString(thinklinkHairStyle.Render(strings.Repeat("─", width)) + "\n")

	visible := thinklinkVisibleEntries(m)
	if len(visible) == 0 {
		emptyText := "◇  No thinklink entries yet"
		if m.thinklinkAgentFilter != "" {
			emptyText = "◇  No entries from " + m.thinklinkAgentFilter
		}
		emptyMsg := lipgloss.NewStyle().Foreground(tlDimFg).Italic(true).Render(emptyText)
		pad := (width - lipgloss.Width(emptyMsg)) / 2
		if pad < 0 {
			pad = 0
		}
		midRows := height - 3 // title 1 + hairline 1 + notice 1
		top := midRows / 2
		if top < 0 {
			top = 0
		}
		for i := 0; i < top; i++ {
			b.WriteString("\n")
		}
		b.WriteString(strings.Repeat(" ", pad) + emptyMsg + "\n")
		for i := top + 1; i < midRows; i++ {
			b.WriteString("\n")
		}
		b.WriteString(thinklinkFooterLine(m, width))
		return tea.View{AltScreen: true, Content: b.String()}
	}

	clampThinklinkCursor(m)
	detailH := thinklinkDetailHeight(m)
	// title 1 + hairline 1 + detail panel (detailH+2) + notice 1
	listH := height - 5 - detailH
	if listH < 1 {
		listH = 1
	}

	n := len(visible)
	start := 0
	if n > listH {
		start = m.thinklinkCursor - listH + 1
		if start < 0 {
			start = 0
		}
		if start > n-listH {
			start = n - listH
		}
	}
	end := start + listH
	if end > n {
		end = n
	}
	for i := start; i < end; i++ {
		b.WriteString(renderThinklinkListLine(m, visible[i], i, width) + "\n")
	}
	for i := end - start; i < listH; i++ {
		b.WriteString("\n") // pad with a newline when the list is short to keep the detail area position stable
	}

	entry := visible[m.thinklinkCursor]
	for _, l := range renderThinklinkDetailPanel(m, entry, width, detailH) {
		b.WriteString(l + "\n")
	}

	b.WriteString(thinklinkFooterLine(m, width))

	return tea.View{AltScreen: true, Content: b.String()}
}

func thinklinkPanelTop(title, meta string, width int) string {
	label := lipgloss.NewStyle().Foreground(tlAccent).Bold(true).Render(" ◆ ") +
		lipgloss.NewStyle().Bold(true).Foreground(tlTitleFg).Render(title)
	// meta now carries the Agent name; on narrow terminals it must yield first, otherwise the long rule collapses and the whole line overflows.
	if meta != "" {
		room := width - 3 - lipgloss.Width(label) - 4
		if room < 1 {
			meta = ""
		} else {
			meta = truncateThinklinkRunes(meta, room)
		}
	}
	if meta != "" {
		label += lipgloss.NewStyle().Foreground(tlDimFg).Render(" · " + meta + " ")
	} else {
		label += " " // leave a space even without a subtitle so the title does not touch the long rule
	}
	fill := width - 3 - lipgloss.Width(label)
	if fill < 0 {
		fill = 0
	}
	return thinklinkBorderStyle.Render("╭─") + label +
		thinklinkBorderStyle.Render(strings.Repeat("─", fill)+"╮")
}

func thinklinkPanelRows(inner []string, innerW int) []string {
	rows := make([]string, 0, len(inner))
	padStyle := lipgloss.NewStyle().Width(innerW)
	for _, l := range inner {
		if lipgloss.Width(l) > innerW {
			l = lipgloss.NewStyle().MaxWidth(innerW).Render(l)
		}
		rows = append(rows, thinklinkBorderStyle.Render("│ ")+
			padStyle.Render(l)+thinklinkBorderStyle.Render(" │"))
	}
	return rows
}

func thinklinkPanelBottom(width int) string {
	return thinklinkBorderStyle.Render("╰" + strings.Repeat("─", width-2) + "╯")
}

// Returns a slice of exactly detailH+2 lines, each with display width `width`.
func renderThinklinkDetailPanel(m *model, entry ThinklinkEntry, width, detailH int) []string {
	innerW := width - 4 // border (2) + padding (2)
	if innerW < 1 {
		innerW = 1
	}

	detailLabel := fmt.Sprintf("TP-%02d", m.thinklinkCursor+1)
	if entry.Kind == "user_input" {
		detailLabel = "USER INPUT"
	}
	scrollMode := "static"
	if m.thinklinkDetailActive {
		scrollMode = "scroll"
	}
	// Without filtering the list mixes blocks from all Agents; the Agent name is only pointed out in the detail title.
	meta := detailLabel
	if entry.Agent != "" {
		meta += " · " + entry.Agent
	}
	top := thinklinkPanelTop("DETAIL", meta+" · "+scrollMode, width)

	var inner []string
	if m.thinklinkDetailActive && m.thinklinkVP != nil {
		inner = strings.Split(m.thinklinkVP.View(), "\n")
	} else {
		lines := thinklinkDetailLines(entry, innerW)
		if len(lines) > detailH {
			lines = lines[:detailH]
			if len(lines) > 0 {
				last := lines[len(lines)-1]
				suffix := thinklinkDimStyle.Render(" …more (enter to scroll)")
				room := innerW - lipgloss.Width(last) - lipgloss.Width(suffix)
				if room < 0 {
					last = lipgloss.NewStyle().MaxWidth(innerW - lipgloss.Width(suffix)).Render(last)
				}
				lines[len(lines)-1] = last + suffix
			}
		}
		inner = lines
	}
	if len(inner) > detailH {
		inner = inner[:detailH]
	}
	for len(inner) < detailH {
		inner = append(inner, "")
	}

	lines := make([]string, 0, detailH+2)
	lines = append(lines, top)
	lines = append(lines, thinklinkPanelRows(inner, innerW)...)
	lines = append(lines, thinklinkPanelBottom(width))
	return lines
}

func renderThinklinkListLine(m *model, e ThinklinkEntry, pos, width int) string {
	selected := pos == m.thinklinkCursor

	rail := lipgloss.NewStyle().Foreground(tlRailFg).Render("│")
	if selected {
		rail = lipgloss.NewStyle().Foreground(tlAccent).Bold(true).Render("▌")
	}

	idxStr := fmt.Sprintf("%02d", pos+1)
	idxStyle := lipgloss.NewStyle().Foreground(tlDimFg)
	if selected {
		idxStyle = lipgloss.NewStyle().Bold(true).Foreground(tlTitleFg)
	}

	// time + step (step is fixed at 7 columns so the preview start roughly aligns)
	timeStyle := lipgloss.NewStyle().Foreground(tlDimFg)
	if selected {
		timeStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	}
	stepStr := "  —    "
	if e.Step > 0 {
		stepStr = fmt.Sprintf("%-7s", fmt.Sprintf("step %d", e.Step))
	}

	// preview available width = width - plain prefix rail(1)+sp(1)+idx(2)+sp(2)+chip(4)+sp(2)+time(8)+sp(2)+step(7)+sp(2)
	plainPrefixLen := 1 + 1 + 2 + 2 + 4 + 2 + 8 + 2 + 7 + 2
	avail := width - plainPrefixLen - 1
	if avail < 0 {
		avail = 0
	}
	preview := truncateThinklinkRunes(thinklinkListPreview(e), avail)
	prevStyle := lipgloss.NewStyle().Foreground(tlPreviewFg)
	if selected {
		prevStyle = lipgloss.NewStyle().Foreground(tlSelPrevFg)
	}

	var sb strings.Builder
	sb.WriteString(rail)
	sb.WriteString(" ")
	sb.WriteString(idxStyle.Render(idxStr))
	sb.WriteString("  ")
	sb.WriteString(thinklinkChip(e.Kind, selected))
	sb.WriteString("  ")
	sb.WriteString(timeStyle.Render(e.Timestamp.Format("15:04:05")))
	sb.WriteString("  ")
	sb.WriteString(timeStyle.Render(stepStr))
	sb.WriteString("  ")
	sb.WriteString(prevStyle.Render(preview))

	line := sb.String()
	if lipgloss.Width(line) > width {
		line = lipgloss.NewStyle().MaxWidth(width).Render(line)
	}
	return line
}
