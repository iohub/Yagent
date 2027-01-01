package tui

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"yagent/internal/messaging"
	"yagent/internal/thinklink"
	"yagent/internal/toolspec"

	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/rivo/uniseg"
)

// computeFooterHeight returns the total number of rows below the viewport; it must match the footer assembly in View() line by line.
func (m *model) computeFooterHeight() int {
	if m.footerHeightValid {
		return m.cachedFooterHeight
	}

	height := 0

	// The timeline overlay sits right below the last viewport line: the "\n" in View() only terminates that line and adds no blank row.
	height += m.timelineFooterRows()

	// blank row between the log and the input panel
	height += 1
	// The first block after the body: the help/authorization panel (View assembles it before the input panel), so the same string's height is added.
	height += m.askPanelHeight()
	height += m.editorBlockHeight()

	if m.errMsg != "" {
		height++
	}
	if m.infoMsg != "" {
		height++
	}
	if dash := m.tokenDashboardBlock(); dash != "" {
		height += lipgloss.Height(dash)
	}

	// blank row between the panel and the status bar + the status bar itself
	height += 2

	m.cachedFooterHeight = height
	m.footerHeightValid = true
	return height
}

// timelineFooterRows is the number of rows the timeline overlay between the body and the input panel takes (0 = absent). This must be
// the only place computing it: computeFooterHeight adds it and ask_budget's fixed section deducts it; missing it only overflows termHeight below 120 columns.
func (m *model) timelineFooterRows() int {
	// When a help request is pending the whole overlay yields: if the two surfaces competed for the same rows, the one thing that keeps the Agent running would be squeezed out.
	if m.pendingAsk() != nil {
		return 0
	}
	if m.dashboardVisible() || (!m.taskRunning && len(m.timelineEntries) == 0) {
		return 0
	}
	tl := m.renderTimelinePanel(m.termWidth)
	if tl == "" {
		return 0
	}
	return lipgloss.Height(tl)
}

// editorBlockHeight is the row count of the input panel block (without the blank rows around it): two hand-drawn borders plus the text rows.
func (m *model) editorBlockHeight() int {
	if m.commandMode {
		return m.cmdlineHeight()
	}
	h := 2 + m.computeInputHeight()
	if m.skillAutoComplete && len(m.skillSuggestions) > 0 {
		// group heading (one per group present, so 1 row when there is only one group) + one row per suggestion + a final hint row.
		h += m.skillSuggestionHeaderCount() + len(m.skillSuggestions) + 1
	}
	return h
}

// tokenDashboardBlock returns the token panel above the status bar (with its leading blank row); the cached branch goes through the same gap path.
func (m *model) tokenDashboardBlock() string {
	if m.dashboardVisible() {
		return ""
	}
	if !m.tokenDashboardValid {
		m.cachedTokenDashboard = m.renderFooterTokenPanel()
		m.tokenDashboardValid = true
	}
	if m.cachedTokenDashboard == "" {
		return ""
	}
	return "\n" + m.cachedTokenDashboard
}

func (m *model) updateViewportCache() {
	m.syncSearchMatches()
	m.cachedViewportView = m.viewport.View()
	m.viewportViewValid = true
}

func (m *model) invalidateFooterCache() {
	m.footerHeightValid = false
	m.cachedStatusBar = ""
	m.statusBarValid = false
	m.cachedTokenDashboard = ""
	m.tokenDashboardValid = false
	m.dashboardCache = ""
	m.dashboardCacheKey = ""
	// The panel's height is the height of the string it renders, so the cache must be invalidated together with the footer.
	m.askBlockCache = ""
	m.askBlockValid = false
}

// viewportInnerWidth is the number of columns the body can really be laid out in: the viewport Style is Padding(0,1) (tui_model.go),
// and with SoftWrap=false the viewport hard-cuts with ansi.Cut(lines[i], 0, Width()-frameSize), so any width budget given
// to a renderer must be this inner width - laying out to the outer width is always 2 columns too wide and the cut lands right before the dashboard's left border.
func (m *model) viewportInnerWidth() int {
	w := m.viewport.Width() - m.viewport.Style.GetHorizontalFrameSize()
	if w < 0 {
		w = 0
	}
	return w
}

// glamourGutter is the number of columns glamour's wrap width gives up inside the inner width: glamour indents lists and quotes
// further, so a full-width wrap would have its tail cut by the viewport; 4 columns of headroom are left.
const glamourGutter = 4

// markdownRenderWidth converts the inner width into glamour's wrap width; the result is always <= innerWidth (when a narrow
// screen cannot afford the gutter at all, the whole inner width goes to glamour). The invariant is "wrap width never exceeds the rendering budget".
func markdownRenderWidth(innerWidth int) int {
	w := innerWidth - glamourGutter
	if w < 16 {
		w = innerWidth
	}
	if w < 1 {
		w = 1
	}
	return w
}

// syncGlamourWidth keeps m.glamourRenderer in step with the current inner width. The dashboard appearing or disappearing and the
// scrollbar column appearing or disappearing change the inner width without sending a WindowSizeMsg, so refreshing only in
func (m *model) syncGlamourWidth(inner int) {
	w := markdownRenderWidth(inner)
	if m.glamourWidth == w {
		return // Width unchanged (or already tried and no renderer is available): do nothing
	}
	m.glamourWidth = w
	m.glamourRenderer = m.getGlamourRenderer(w)
}

func (m *model) getGlamourRenderer(width int) *glamour.TermRenderer {
	if width <= 0 {
		width = 80
	}
	if m.glamourRenderers == nil {
		m.glamourRenderers = make(map[int]*glamour.TermRenderer)
	}
	if r, ok := m.glamourRenderers[width]; ok {
		return r
	}
	glamourStyle := "dark"
	if !m.useDarkStyle {
		glamourStyle = "light"
	}
	r, err := glamour.NewTermRenderer(
		glamour.WithStandardStyle(glamourStyle),
		glamour.WithWordWrap(width),
	)
	if err != nil {
		r, _ = glamour.NewTermRenderer(
			glamour.WithStandardStyle(glamourStyle),
			glamour.WithWordWrap(80),
		)
	}
	m.glamourRenderers[width] = r
	return r
}

// resizeViewport aligns the viewport size to computeBodyLayout (there used to be a second formula that deducted neither the scrollbar column nor the tab bar).
func (m *model) resizeViewport() {
	l := m.computeBodyLayout(m.bodyTotalLines())
	m.viewport.SetWidth(l.contentWidth)
	m.viewport.SetHeight(l.height)

	if m.termWidth > 0 && l.contentWidth > 0 {
		m.syncGlamourWidth(m.viewportInnerWidth())
	}
	m.updateViewportCache()
}

func (m *model) invalidateRenderedCache() {
	for i := range m.logEntries {
		m.logEntries[i].clearRenderCache()
	}
	m.glamourRenderers = nil
	m.glamourWidth = 0
	m.markAllEntriesDirty()
}

func (m *model) buildViewportContent() {
	if m.termWidth <= 0 || m.termHeight <= 0 {
		return
	}
	m.rebuildContentCache()
	m.bodyGotoBottom()
	m.updateViewportCache()
}

// rebuildViewportScrollLock re-lays out the body and stays pinned to the bottom if it was pinned before (otherwise new content pushes the last entry out of view).
func (m *model) rebuildViewportScrollLock() {
	if m.termWidth <= 0 || m.termHeight <= 0 {
		return
	}
	wasAtBottom := m.bodyAtBottom()
	m.rebuildContentCache()
	if wasAtBottom {
		m.bodyGotoBottom()
	} else {
		m.bodySync()
	}
	m.updateViewportCache()
}

// streamRepaintInterval is how long streamed appends may coalesce before the body is re-laid out; it must be shorter than the tick period (100ms).
const streamRepaintInterval = 80 * time.Millisecond

// streamDirtyHeld reports whether the current dirty state is "only a streaming entry had text appended" and the coalescing window has not expired (only that kind of dirty state may be deferred).
func (m *model) streamDirtyHeld() bool {
	if time.Since(m.lastViewportRepaint) >= streamRepaintInterval {
		return false
	}
	if m.needFullRebuild || len(m.dirtyEntryIndices) == 0 {
		return false
	}
	for idx := range m.dirtyEntryIndices {
		if idx < 0 || idx >= len(m.logEntries) {
			return false
		}
		le := &m.logEntries[idx]
		if le.eventType != "ai_stream" || !le.streaming {
			return false
		}
	}
	return true
}

// rebuildContentCache re-lays out only the changed entries and then stores the line index and window (no longer joining the whole transcript).
func (m *model) rebuildContentCache() {
	if m.termWidth <= 0 || m.termHeight <= 0 {
		return
	}

	// The rendering budget must be the inner width (viewport.Width() minus the Style's Padding(0,1)): the viewport only gives that many
	// columns, so output laid out to the outer width is hard-cut at the far right by ansi.Cut.
	currentWidth := m.viewportInnerWidth()
	widthChanged := currentWidth != m.prevViewportWidth

	// firstChanged is "from which entry must the text be laid out again"; the body index is rebuilt incrementally from it.
	firstChanged := len(m.contentParts)
	renderAll := func() {
		m.contentParts = make([]string, len(m.logEntries))
		for i := range m.logEntries {
			entry := &m.logEntries[i]
			m.contentParts[i] = m.renderSingleEntry(entry, currentWidth)
		}
		firstChanged = 0
	}

	if widthChanged {
		for i := range m.logEntries {
			m.logEntries[i].clearRenderCache()
		}
		renderAll()
		m.prevViewportWidth = currentWidth
		m.needFullRebuild = false
		for k := range m.dirtyEntryIndices {
			delete(m.dirtyEntryIndices, k)
		}
		m.bodyRepaint(0)
		return
	}

	contentChanged := false

	// The branch order must not be swapped: align the contentParts length first, then handle the dirty index (the dirty index writes
	// into this derived cache, so the length has to be trustworthy first); when contentParts is longer than the entries, the whole
	// thing must be laid out again, because the extra tail is left over from another batch of entries. Guard: TestRebuildContentCache_AppendedDirtyEntryAlignsFirst.
	if m.needFullRebuild || len(m.contentParts) > len(m.logEntries) {
		renderAll()
		m.needFullRebuild = false
		for k := range m.dirtyEntryIndices {
			delete(m.dirtyEntryIndices, k)
		}
		contentChanged = true
	} else {
		if len(m.contentParts) < len(m.logEntries) {
			oldLen := len(m.contentParts)
			newParts := make([]string, len(m.logEntries))
			copy(newParts, m.contentParts)
			for i := oldLen; i < len(m.logEntries); i++ {
				entry := &m.logEntries[i]
				newParts[i] = m.renderSingleEntry(entry, currentWidth)
			}
			m.contentParts = newParts
			firstChanged = min(firstChanged, oldLen)
			contentChanged = true
		}

		if len(m.dirtyEntryIndices) > 0 {
			for idx := range m.dirtyEntryIndices {
				if idx < 0 || idx >= len(m.logEntries) {
					// The index points at an entry that no longer exists (dirty state left by another batch): keeping it would stop the tick forever, so it is dropped.
					delete(m.dirtyEntryIndices, idx)
					continue
				}
				if idx >= len(m.contentParts) {
					// After the length is aligned this cannot be reached; if it ever is, leave it to the next tick - deleting it would leave stale text that is never re-laid out.
					continue
				}
				entry := &m.logEntries[idx]
				entry.clearRenderCache()
				m.contentParts[idx] = m.renderSingleEntry(entry, currentWidth)
				firstChanged = min(firstChanged, idx)
				contentChanged = true
				delete(m.dirtyEntryIndices, idx)
			}
		}
	}

	if contentChanged {
		m.bodyRepaint(firstChanged)
	}
}

// With body virtualisation, "entry -> text" is the job of the layout block in tui_body.go; only the single-entry rendering entry point remains here.

// rendersMarkdownBody is the single check for "which sources' bodies are rendered as Markdown" (toolspec's Display decides whether to expand).
func rendersMarkdownBody(name string) bool {
	switch name {
	case "design", "deepthinking":
		return true
	}
	return false
}

// renderSingleEntry renders one log entry. width is the inner width (viewport.Width() minus the Style's horizontal border), the
// same budget rebuildContentCache passes to the renderers below.
//
// The exit clips once (clipToWidth): no renderer's column arithmetic may push the body past the dashboard's left border - with
// SoftWrap=false the viewport hard-cuts with ansi.Cut exactly 2 columns before the dashboard.
func (m *model) renderSingleEntry(entry *logEntry, width int) string {
	return clipToWidth(m.renderEntryBody(entry, width), width)
}

func (m *model) renderEntryBody(entry *logEntry, width int) string {
	if entry.toolEntry != nil && entry.toolEntry.Status == ToolStatusRunning {
		return renderToolEntryWithAnim(*entry, width, m.anim)
	}

	if entry.eventType == "llm_call_start" && entry.isToolRunning {
		return renderLLMCallWithAnim(*entry, width, m.anim)
	}

	if entry.eventType == "ai_stream" {
		if entry.streaming {
			// While streaming there is no cache and no styling: the body gets appended on every frame.
			return renderStreamEntry(entry, width)
		}
		// A finalised streaming entry enters the render cache like any other entry: its content no longer changes.
		if cached, ok := entry.getCachedRender(width); ok {
			return cached
		}
		// The stream a tool publishes itself (design / deepthinking only send ai_chunk) gets markdown styling for the first time at this point.
		src := entry.from
		if src == "" {
			src = entry.agentName
		}
		if rendersMarkdownBody(src) {
			body := entry.streamContent
			if body == "" {
				body = entry.content
			}
			if rendered, ok := m.renderAssistantContent(body, width); ok {
				entry.setCachedRender(rendered, width)
				return rendered
			}
			// Markdown rendering failed: show the body as-is rather than render the whole message blank.
		}
		rendered := renderStreamEntry(entry, width)
		entry.setCachedRender(rendered, width)
		return rendered
	}

	if cached, ok := entry.getCachedRender(width); ok {
		return cached
	}

	if entry.toolEntry != nil {
		if rendersMarkdownBody(entry.toolEntry.Call.Name) &&
			entry.toolEntry.Status == ToolStatusSuccess &&
			entry.toolEntry.Result != nil &&
			entry.toolEntry.Result.Content != "" &&
			m.glamourRenderer != nil {
			mdWidth := markdownRenderWidth(width)
			if cached, ok := m.getGlamourCached(entry.toolEntry.Result.Content, mdWidth); ok {
				entry.setCachedRender(cached, width)
				return cached
			}
			rendered := m.renderDeepThinkingEntry(entry, width)
			m.putGlamourCached(entry.toolEntry.Result.Content, rendered, mdWidth)
			entry.setCachedRender(rendered, width)
			return rendered
		}
		rendered := renderToolEntry(*entry, width)
		entry.setCachedRender(rendered, width)
		return rendered
	}

	if entry.diffText != "" {
		rendered := renderDiff(entry, width)
		entry.setCachedRender(rendered, width)
		return rendered
	}

	if entry.eventType == "ai_response" {
		if rendered, ok := m.renderAssistantContent(entry.content, width); ok {
			entry.setCachedRender(rendered, width)
			return rendered
		}
	}

	if entry.eventType == "user_message" {
		rendered := renderUserMessageBox(entry.content, width)
		entry.setCachedRender(rendered, width)
		return rendered
	}

	if entry.eventType == "thinking" {
		rendered := m.renderThinkingBlock(entry, width)
		entry.setCachedRender(rendered, width)
		return rendered
	}

	formatted := formatLogEntry(*entry, width)
	entry.setCachedRender(formatted, width)
	return formatted
}

// thinklinkPanelGutter is the number of columns the thought panel on the main page gives up inside viewport.Width(): padding(2) + 2 columns of slack.
const thinklinkPanelGutter = 4

// renderStreamEntry renders a streaming entry: closed <thought> blocks become panels and the unclosed tail stays raw. Panels are
// memoised per block, and the output is byte-identical to rendering all blocks at once (TestTUI_StreamPanelsMatchOneShot).
//
// The raw tail is hard-wrapped by display width (wrapToDisplayWidth): streamed bodies carry no markdown, so a long URL or
// code line would be wider than the body panel with its right half invisible (it used to be cut off by the viewport's ansi.Cut).
func renderStreamEntry(entry *logEntry, width int) string {
	content := entry.streamContent
	if entry.streaming && content != "" {
		content += "▌"
	}
	blocks, rest := thinklink.SplitThoughtBlocks(content)
	if len(blocks) == 0 {
		return wrapToDisplayWidth(content, width)
	}

	panelW := width - thinklinkPanelGutter
	if entry.streamPanelW != panelW || !sameThoughtBlockPrefix(entry.streamPanelSrc, blocks) {
		// The whole thing is redrawn when the width changes, and likewise when the block sequence is rewritten (content replaced rather than appended).
		entry.streamPanels, entry.streamPanelSrc, entry.streamPanelW = nil, nil, panelW
	}
	for _, block := range blocks[len(entry.streamPanels):] {
		entry.streamPanels = append(entry.streamPanels, renderThinklinkPanel(block, panelW))
		entry.streamPanelSrc = append(entry.streamPanelSrc, block)
	}
	return joinThinklinkPanels(strings.Join(entry.streamPanels, "\n"), wrapToDisplayWidth(rest, width))
}

// sameThoughtBlockPrefix checks that the blocks behind the already drawn panels are still the same (streamed bodies normally only append).
func sameThoughtBlockPrefix(done, blocks []string) bool {
	if len(done) > len(blocks) {
		return false
	}
	for i, block := range done {
		if blocks[i] != block {
			return false
		}
	}
	return true
}

// renderAssistantContent renders an assistant body: thought blocks become panels before the body, the rest goes through markdown.
func (m *model) renderAssistantContent(content string, width int) (string, bool) {
	blocks, body := thinklink.SplitThoughtBlocks(content)
	hasBlocks := len(blocks) > 0
	if !hasBlocks {
		body = content
	}

	rendered, ok := m.renderMarkdownBody(body, width)
	if !ok && !hasBlocks {
		return "", false
	}
	if !hasBlocks {
		return rendered, true
	}
	panels := renderThinklinkPanels(blocks, width-thinklinkPanelGutter)
	return joinThinklinkPanels(panels, rendered), true
}

// renderMarkdownBody renders the body with the thought blocks removed; when glamour is unavailable or fails it returns the raw text with ok=false.
// The wrap width is computed from width (the inner width) on the fly and follows the current column width: the dashboard and the
// scrollbar column change the inner width without a WindowSizeMsg, so the renderer and the cache key must both carry the width, or a stale width would fill new columns.
func (m *model) renderMarkdownBody(body string, width int) (string, bool) {
	if body == "" {
		return "", true
	}
	m.syncGlamourWidth(width)
	if m.glamourRenderer == nil {
		return body, false
	}
	if cached, ok := m.getGlamourCached(body, m.glamourWidth); ok {
		return cached, true
	}
	rendered, err := m.glamourRenderer.Render(body)
	if err != nil {
		return body, false
	}
	m.putGlamourCached(body, rendered, m.glamourWidth)
	return rendered, true
}

// renderThinklinkPanels renders each thought block as a rounded panel; the panel form does NOT take part in the alt+h collapse (docs/thinking-collapse-design.md §2).
func renderThinklinkPanels(blocks []string, panelW int) string {
	panels := make([]string, 0, len(blocks))
	for _, block := range blocks {
		panels = append(panels, renderThinklinkPanel(block, panelW))
	}
	return strings.Join(panels, "\n")
}

// renderThinklinkPanel is the panel of one closed block - panels do not depend on each other, so a streaming entry can draw only the new one.
func renderThinklinkPanel(block string, panelW int) string {
	innerW := panelW - 4 // border (2) + padding (2)
	if innerW < 10 {
		innerW, panelW = 10, 14
	}
	lines := thinklinkDetailLines(ThinklinkEntry{Kind: "thought_plan", Content: block}, innerW)
	rows := []string{thinklinkPanelTop("THOUGHT", "", panelW)}
	rows = append(rows, thinklinkPanelRows(lines, innerW)...)
	rows = append(rows, thinklinkPanelBottom(panelW))
	return strings.Join(rows, "\n")
}

func joinThinklinkPanels(panels, body string) string {
	body = strings.TrimRight(body, "\n")
	switch {
	case panels == "":
		return body
	case body == "":
		return panels
	default:
		return panels + "\n" + body
	}
}

// Clipping and wrapping by display width
//
// The repo has exactly one ruler: display width (uniseg.StringWidth, see cellWidth). Counting runes treats a CJK or emoji
// character as one column while the laid-out row is really two columns wide - the viewport cannot hold it and ansi.Cut drops it.

// clipToWidth clips each rendered line to within width, with ANSI sequences closed by ansi.Truncate (colours never end up
// as a half escape). A string that already fits is returned unchanged, not a single byte touched.
func clipToWidth(s string, width int) string {
	if width <= 0 || s == "" {
		return s
	}
	lines := strings.Split(s, "\n")
	changed := false
	for i, ln := range lines {
		if lipgloss.Width(ln) > width {
			lines[i] = ansi.Truncate(ln, width, "")
			changed = true
		}
	}
	if !changed {
		return s
	}
	return strings.Join(lines, "\n")
}

// splitByDisplayWidth splits a string into segments by display width, each <= width, cutting on grapheme cluster boundaries.
// When one character is wider than width (CJK at width=1) at least one cluster is consumed, so the loop terminates.
func splitByDisplayWidth(s string, width int) []string {
	if width < 1 {
		width = 1
	}
	var out []string
	for s != "" {
		if cellWidth(s) <= width {
			return append(out, s)
		}
		head, tail := cutCells(s, width)
		if head == "" {
			g := uniseg.NewGraphemes(s)
			if !g.Next() {
				return append(out, s)
			}
			_, end := g.Positions()
			head, tail = s[:end], s[end:]
		}
		out = append(out, head)
		s = tail
	}
	return out
}

// wrapToDisplayWidth hard-wraps by display width: each line is cut to <= width. Blank lines, indentation and tabs are kept,
// no word folding - code and URLs in a streamed body must not be reflowed. For unstyled text only.
func wrapToDisplayWidth(s string, width int) string {
	if width <= 0 || s == "" {
		return s
	}
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if line == "" {
			out = append(out, "")
			continue
		}
		out = append(out, splitByDisplayWidth(line, width)...)
	}
	return strings.Join(out, "\n")
}

// thinkRailGutter is the index plus rail column width of an expanded thinking block: "  1 │ " and "    │ " are both 6 columns.
const thinkRailGutter = 6

// renderThinkingBlock renders a thinking entry: one line when collapsed, numbered wrapped paragraphs when expanded, decided by m.thinkDetailOpen.
// width is already the inner width (the renderSingleEntry measure), so 2 is NOT subtracted again - the viewport's Padding(0,1)
// is already deducted in viewportInnerWidth, and deducting it twice would lose two columns for nothing.
func (m *model) renderThinkingBlock(entry *logEntry, width int) string {
	inner := width
	if inner < 20 {
		inner = 20
	}
	if m.thinkDetailOpen {
		return renderThinkingExpanded(entry.content, inner)
	}
	return renderThinkingCollapsed(entry.content, inner)
}

func thinkingParagraphs(content string) []string {
	var out []string
	for _, p := range strings.Split(content, "\n") {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func renderThinkingCollapsed(content string, inner int) string {
	paras := thinkingParagraphs(content)
	if len(paras) == 0 {
		return ""
	}
	head := thinkIconStyle.String() +
		thinklinkDimStyle.Render(fmt.Sprintf("×%d", len(paras))) +
		thinklinkHairStyle.Render(" │ ")
	room := inner - lipgloss.Width(head)
	if room < 8 {
		room = 8
	}
	// Truncation is by display width: a CJK character or emoji takes 2 columns, so truncating by rune count would make the row twice as wide.
	return head + thinkTextStyle.Render(truncateToDisplayWidth(paras[0], room))
}

func renderThinkingExpanded(content string, inner int) string {
	paras := thinkingParagraphs(content)
	if len(paras) == 0 {
		return ""
	}
	textW := inner - thinkRailGutter
	if textW < 8 {
		textW = 8
	}
	var out []string
	for i, p := range paras {
		first := thinklinkHairStyle.Render(fmt.Sprintf("%3d │ ", i+1))
		cont := thinklinkHairStyle.Render("    │ ")
		for j, line := range wrapWords(p, textW) {
			if j == 0 {
				out = append(out, first+thinkTextStyle.Render(line))
				continue
			}
			out = append(out, cont+thinkTextStyle.Render(line))
		}
	}
	return strings.Join(out, "\n")
}

// toggleThinkDetail toggles the collapse of thinking entries (alt+h); the two forms have different row counts, so the whole render cache is invalidated.
func (m *model) toggleThinkDetail() {
	m.thinkDetailOpen = !m.thinkDetailOpen
	for i := range m.logEntries {
		m.logEntries[i].clearRenderCache()
	}
	m.needFullRebuild = true
	m.rebuildViewportScrollLock()
}

func (m *model) renderDeepThinkingEntry(entry *logEntry, maxWidth int) string {
	toolEntry := entry.toolEntry
	params := toolEntry.Call.Summary
	if params == "" {
		params = formatToolParams(toolEntry.Call.Name, toolEntry.Call.Arguments)
	}

	header := RenderHeader(toolEntry.Status, toolEntry.Call.Name, params, "")

	mdContent := decodeIfJSONString(toolEntry.Result.Content)
	renderedBody, err := m.getGlamourRenderer(markdownRenderWidth(maxWidth)).Render(mdContent)
	if err != nil {
		return renderToolEntry(*entry, maxWidth)
	}

	return addToolCallBorders(header, maxWidth) + "\n" + renderedBody
}

func (m *model) appendLogEntry(entry *logEntry) {
	m.viewportDirty = true
	oldLen := len(m.contentParts)
	m.contentParts = append(m.contentParts, m.renderSingleEntry(entry, m.viewportInnerWidth()))
	m.bodyRepaint(oldLen)
}

func extractToolSummary(toolName string, argsJSON string) string {
	var args map[string]interface{}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return ""
	}
	switch toolName {
	case "read_file", "edit_file", "search_replace_in_file", "create_file", "delete_file":
		if fp, ok := args["target_file"].(string); ok && fp != "" {
			return fp
		}
		if fp, ok := args["file_path"].(string); ok && fp != "" {
			return fp
		}
		if fp, ok := args["path"].(string); ok && fp != "" {
			return fp
		}
	case "run_bash":
		if cmd, ok := args["command"].(string); ok && cmd != "" {
			if len(cmd) > 80 {
				return cmd[:77] + "..."
			}
			return cmd
		}
	case "search_by_regex", "grep_search":
		if pattern, ok := args["pattern"].(string); ok && pattern != "" {
			if len(pattern) > 60 {
				return pattern[:57] + "..."
			}
			return pattern
		}
	case "list_dir", "print_dir_tree":
		if path, ok := args["path"].(string); ok && path != "" {
			return path
		}
		if dir, ok := args["directory"].(string); ok && dir != "" {
			return dir
		}
	case "rename_file":
		from, _ := args["from"].(string)
		to, _ := args["to"].(string)
		if from != "" && to != "" {
			return from + " → " + to
		}
	// The finalizer tool name comes from toolspec's single source (the other branches are display-only names with no matching registry constant).
	case "thinking", toolspec.ExitToolName:
		if reason, ok := args["reason"].(string); ok && reason != "" {
			return reason
		}
	case "find_function_callee", "find_function_caller":
		if fn, ok := args["function_name"].(string); ok && fn != "" {
			return fn
		}
	}
	if strings.HasPrefix(toolName, "delegate_") {
		if task, ok := args["task"].(string); ok && task != "" {
			if len(task) > 60 {
				return task[:57] + "..."
			}
			return task
		}
	}
	return ""
}

func extractResultBrief(toolName string, result string) string {
	if strings.HasPrefix(result, "Error:") {
		errMsg := strings.TrimPrefix(result, "Error: ")
		if len(errMsg) > 50 {
			return errMsg[:47] + "..."
		}
		return errMsg
	}
	switch toolName {
	case "read_file":
		lines := strings.Count(result, "\n")
		if lines > 0 {
			return fmt.Sprintf("%d lines", lines)
		}
		return fmt.Sprintf("%d bytes", len(result))
	case "list_dir", "print_dir_tree":
		return ""
	case "run_bash":
		var r struct {
			Output string `json:"output"`
		}
		if err := json.Unmarshal([]byte(result), &r); err == nil {
			if r.Output == "" {
				return ""
			}
			trimmed := strings.TrimSpace(r.Output)
			if len(trimmed) > 60 {
				return trimmed[:57] + "..."
			}
			return trimmed
		}
		trimmed := strings.TrimSpace(result)
		if len(trimmed) > 60 {
			return trimmed[:57] + "..."
		}
		return trimmed
	case "search_by_regex", "grep_search":
		lines := strings.Count(result, "\n")
		return fmt.Sprintf("%d matches", lines)
	case "find_function_callee":
		var r struct {
			Callees []interface{} `json:"callees"`
		}
		if err := json.Unmarshal([]byte(result), &r); err == nil {
			return fmt.Sprintf("%d callees", len(r.Callees))
		}
		return ""
	case "find_function_caller":
		var r struct {
			Callers []interface{} `json:"callers"`
		}
		if err := json.Unmarshal([]byte(result), &r); err == nil {
			return fmt.Sprintf("%d callers", len(r.Callers))
		}
		return ""
	default:
		if strings.HasPrefix(toolName, "delegate_") {
			return ""
		}
		return ""
	}
}

func isVerboseEventType(eventType string) bool {
	switch eventType {
	case "tool_call_start", "tool_call_result",
		"llm_call_start", "llm_call_end",
		"commit_context_loaded", "context_compressed", "context_ultimate_compressed",
		"model_info", "thinking":
		return true
	}
	return false
}

func isEditFileTool(toolName string) bool {
	return toolName == "search_replace_in_file"
}

func formatEventAsEntry(event *messaging.MessageEvent) logEntry {
	entry := logEntry{
		timestamp: event.Timestamp,
		eventType: string(event.Type),
		from:      event.From,
	}

	switch event.Type {
	case "ai_stream_start", "ai_chunk", "ai_stream_end", "ai_stream_discard":
		return entry
	}

	switch event.Type {
	case "ai_response":
		if s, ok := event.Content.(string); ok {
			entry.content = s
		} else {
			entry.content = fmt.Sprintf("%v", event.Content)
		}
	case "tool_call_start":
		if m, ok := event.Content.(map[string]interface{}); ok {
			if name, ok := m["tool_name"].(string); ok {
				entry.toolName = name
			}
			if id, ok := m["tool_call_id"].(string); ok {
				entry.toolCallID = id
			}
			if args, ok := m["arguments"].(string); ok {
				entry.content = args
				entry.executionSummary = extractToolSummary(entry.toolName, args)
				entry.toolEntry = NewToolEntry(ToolCallInfo{
					ID:        entry.toolCallID,
					Name:      entry.toolName,
					Arguments: args,
					Summary:   entry.executionSummary,
				})
			}
		}
		entry.isToolRunning = true
		if entry.content == "" {
			entry.content = fmt.Sprintf("%v", event.Content)
		}
		if entry.toolEntry == nil {
			entry.toolEntry = NewToolEntry(ToolCallInfo{
				ID:   entry.toolCallID,
				Name: entry.toolName,
			})
		}
	case "tool_call_result":
		if m, ok := event.Content.(map[string]interface{}); ok {
			if name, ok := m["tool_name"].(string); ok {
				entry.toolName = name
			}
			if id, ok := m["tool_call_id"].(string); ok {
				entry.toolCallID = id
			}
			if result, ok := m["result"].(string); ok {
				entry.content = result
				entry.resultBrief = extractResultBrief(entry.toolName, result)
				entry.diffText = extractDiffFromResult(result)
			}
		}
		entry.isToolRunning = false
		if entry.content == "" {
			entry.content = fmt.Sprintf("%v", event.Content)
		}
		isErr := strings.HasPrefix(entry.content, "Error:")
		entry.toolEntry = NewToolEntry(ToolCallInfo{
			ID:      entry.toolCallID,
			Name:    entry.toolName,
			Summary: extractToolSummary(entry.toolName, ""),
		})
		if isErr {
			entry.toolEntry.SetResult(ToolResultInfo{
				ToolCallID: entry.toolCallID,
				Name:       entry.toolName,
				Content:    entry.content,
				IsError:    true,
			})
		} else {
			entry.toolEntry.SetResult(ToolResultInfo{
				ToolCallID: entry.toolCallID,
				Name:       entry.toolName,
				Content:    entry.content,
				IsError:    false,
			})
		}
	case "user_help_needed":
		if s, ok := event.Content.(string); ok {
			entry.content = "HELP: " + s
		} else {
			entry.content = fmt.Sprintf("HELP: %v", event.Content)
		}
	case "commit_context_loaded":
		if m, ok := event.Content.(map[string]interface{}); ok {
			if summaries, ok := m["summaries"].([]interface{}); ok && len(summaries) > 0 {
				var parts []string
				maxShow := len(summaries)
				if maxShow > 3 {
					maxShow = 3
				}
				for i := 0; i < maxShow; i++ {
					sum, ok := summaries[i].(map[string]interface{})
					if !ok {
						continue
					}
					hash := ""
					if h, ok := sum["hash"].(string); ok {
						hash = h[:8]
					}
					req := ""
					if r, ok := sum["requirement"].(string); ok {
						req = r
					}
					if hash != "" && req != "" {
						parts = append(parts, fmt.Sprintf("[%s] %s", hash, req))
					} else if hash != "" {
						parts = append(parts, fmt.Sprintf("[%s]", hash))
					}
				}
				if len(parts) > 0 {
					entry.content = fmt.Sprintf("📦 Commit Knowledge (%d total): %s", len(summaries), strings.Join(parts, " | "))
				} else {
					entry.content = fmt.Sprintf("📦 Loaded %d relevant commit(s)", len(summaries))
				}
			} else {
				if count, ok := m["count"].(float64); ok {
					entry.content = fmt.Sprintf("📦 Loaded %d relevant commit(s)", int(count))
				}
			}
		}
		if entry.content == "" {
			entry.content = fmt.Sprintf("%v", event.Content)
		}
	case "context_compressed", "context_ultimate_compressed":
		if m, ok := event.Content.(map[string]interface{}); ok {
			origTokens := 0
			if v, ok := m["original_tokens"].(int); ok {
				origTokens = v
			} else if v, ok := m["original_tokens"].(float64); ok {
				origTokens = int(v)
			}
			compTokens := 0
			if v, ok := m["compressed_tokens"].(int); ok {
				compTokens = v
			} else if v, ok := m["compressed_tokens"].(float64); ok {
				compTokens = int(v)
			}
			savedPercent := 0.0
			if v, ok := m["saved_percent"].(float64); ok {
				savedPercent = v
			}
			if event.Type == "context_ultimate_compressed" {
				totalPlans := 0
				if v, ok := m["total_plans"].(int); ok {
					totalPlans = v
				} else if v, ok := m["total_plans"].(float64); ok {
					totalPlans = int(v)
				}
				keptPlans := 0
				if v, ok := m["kept_plans"].(int); ok {
					keptPlans = v
				} else if v, ok := m["kept_plans"].(float64); ok {
					keptPlans = int(v)
				}
				userInputs := 0
				if v, ok := m["user_inputs"].(int); ok {
					userInputs = v
				} else if v, ok := m["user_inputs"].(float64); ok {
					userInputs = int(v)
				}
				truncated, _ := m["truncated"].(bool)
				entry.content = fmt.Sprintf("⚡ Ultimate compression: %d → %d tokens, kept %d/%d plans, user_inputs=%d, truncated=%v",
					origTokens, compTokens, keptPlans, totalPlans, userInputs, truncated)
			} else {
				entry.content = fmt.Sprintf("🧠 Context compressed: %d → %d tokens (%.1f%%)", origTokens, compTokens, savedPercent)
			}
		}
		if entry.content == "" {
			entry.content = fmt.Sprintf("%v", event.Content)
		}
	case "llm_call_start":
		if m, ok := event.Content.(map[string]interface{}); ok {
			modelName, _ := m["model"].(string)
			entry.content = fmt.Sprintf("[%s]", modelName)
		} else {
			entry.content = fmt.Sprintf("%v", event.Content)
		}
	case "llm_call_end":
		if durationRaw, ok := event.Metadata["duration_seconds"]; ok {
			var duration float64
			switch v := durationRaw.(type) {
			case float64:
				duration = v
			case int:
				duration = float64(v)
			}

			modelName, _ := event.Metadata["model"].(string)
			if modelName == "" {
				if m, ok := event.Content.(map[string]interface{}); ok {
					modelName, _ = m["model"].(string)
				}
			}

			hasError := false
			if errStr, ok := event.Metadata["error"]; ok && errStr != "" {
				hasError = true
			}

			if hasError {
				entry.content = fmt.Sprintf("✗ [%s] · %.2fs", modelName, duration)
			} else {
				entry.content = fmt.Sprintf("✓ [%s] · %.2fs", modelName, duration)
			}
		} else {
			entry.content = "✓ LLM call completed"
		}
	default:
		if s, ok := event.Content.(string); ok {
			entry.content = s
		} else {
			entry.content = fmt.Sprintf("%v", event.Content)
		}
	}

	entry.isVerbose = isVerboseEventType(string(event.Type))

	if entry.isVerbose && entry.eventType == "tool_call_start" && entry.toolEntry != nil {
		if isEditFileTool(entry.toolEntry.Call.Name) {
			entry.isVerbose = false
		}
	}

	return entry
}

func formatLogEntry(entry logEntry, maxWidth int) string {
	var prefix string
	var contentStyle lipgloss.Style

	switch entry.eventType {
	case "sub_agent_header":
		separator := strings.Repeat("─", maxWidth-2)
		return logSeparatorStyle.Render(" " + separator + " ")

	case "ai_response":
		if entry.from != "" {
			prefix = RenderAgentTag(entry.from) + " "
		} else {
			prefix = "AI  "
		}
		contentStyle = logAIResStyle
	case "user_message":
		return renderUserMessageBox(entry.content, maxWidth)
	case "tool_call_start":
		if entry.toolEntry != nil {
			return renderToolEntry(entry, maxWidth)
		}
		if entry.toolName != "" {
			prefix = "🔘 " + RenderToolName(DisplayToolName(entry.toolName))
		} else {
			prefix = "🔘 TOOL"
		}
		contentStyle = toolRunningStyle
	case "tool_call_result":
		if entry.toolEntry != nil {
			return renderToolEntry(entry, maxWidth)
		}
		if strings.HasPrefix(entry.content, "Error:") {
			if entry.toolName != "" {
				prefix = "❌ " + RenderToolName(DisplayToolName(entry.toolName))
			} else {
				prefix = "❌ RESULT"
			}
			contentStyle = toolErrorStyle
		} else {
			if entry.toolName != "" {
				prefix = "✅ " + RenderToolName(DisplayToolName(entry.toolName))
			} else {
				prefix = "✅ RESULT"
			}
			contentStyle = toolDoneStyle
		}
	case "llm_call_start":
		prefix = ""
		contentStyle = llmCallStyle
	case "llm_call_end":
		prefix = ""
		contentStyle = llmCallEndStyle
	case "error":
		prefix = "✖ ERROR"
		contentStyle = logErrorLogStyle
	case "user_help_needed":
		prefix = "? HELP"
		contentStyle = logToolStyle
	case "context_compressed":
		prefix = ""
		contentStyle = logStatusStyle
	default:
		prefix = "● " + entry.eventType
		contentStyle = logStatusStyle
	}

	var displayContent string
	if entry.executionSummary != "" {
		displayContent = entry.executionSummary
		if entry.resultBrief != "" {
			displayContent += " · " + entry.resultBrief
		}
	} else {
		displayContent = strings.ReplaceAll(entry.content, "\n", " ")
	}

	if entry.prefix != "" {
		displayContent = entry.prefix + displayContent
	}

	contentWidth := maxWidth - 10
	if contentWidth < 20 {
		contentWidth = 20
	}
	if lipgloss.Width(displayContent) > contentWidth {
		runes := []rune(displayContent)
		if len(runes) > contentWidth-3 {
			displayContent = string(runes[:contentWidth-3]) + "..."
		}
	}

	return prefix + " " + contentStyle.Render(displayContent)
}

func renderUserMessageBox(content string, maxWidth int) string {
	boxWidth := maxWidth - 4
	if boxWidth < 20 {
		wrapped := wrapText(content, boxWidth)
		wrappedLines := strings.Split(wrapped, "\n")
		var lines []string
		lines = append(lines, userPrefixStyle.Render("You:")+" "+wrappedLines[0])
		for i := 1; i < len(wrappedLines); i++ {
			lines = append(lines, "     "+wrappedLines[i])
		}
		return strings.Join(lines, "\n")
	}

	innerWidth := boxWidth - 2
	if innerWidth < 4 {
		innerWidth = 4
	}
	textWidth := innerWidth - 2

	var msgLines []string
	for _, para := range strings.Split(content, "\n") {
		if para == "" {
			msgLines = append(msgLines, "")
		} else {
			wrapped := wrapText(para, textWidth)
			msgLines = append(msgLines, strings.Split(wrapped, "\n")...)
		}
	}
	if len(msgLines) == 0 {
		msgLines = []string{""}
	}

	label := " You "
	labelWidth := lipgloss.Width(label)
	dashCount := boxWidth - labelWidth - 3
	if dashCount < 0 {
		dashCount = 0
	}
	topLine := userMsgBoxBorderStyle.Render("┌─") +
		userPrefixStyle.Render(label) +
		userMsgBoxBorderStyle.Render(strings.Repeat("─", dashCount)+"┐")

	var interior []string
	for _, line := range msgLines {
		lineWidth := lipgloss.Width(line)
		padding := textWidth - lineWidth
		if padding < 0 {
			padding = 0
		}
		interiorLine := userMsgBoxBorderStyle.Render("│") +
			userMsgBoxTextStyle.Render(" "+line+strings.Repeat(" ", padding)+" ") +
			userMsgBoxBorderStyle.Render("│")
		interior = append(interior, interiorLine)
	}

	bottomLine := userMsgBoxBorderStyle.Render("└" + strings.Repeat("─", boxWidth-2) + "┘")

	return topLine + "\n" + strings.Join(interior, "\n") + "\n" + bottomLine
}

func wrapText(text string, maxWidth int) string {
	if maxWidth <= 0 {
		return text
	}
	lines := strings.Split(text, "\n")
	var result []string
	for _, line := range lines {
		if line == "" {
			result = append(result, "")
			continue
		}
		words := strings.Fields(line)
		if len(words) == 0 {
			result = append(result, "")
			continue
		}
		var current string
		var currentWidth int
		for _, word := range words {
			// A single word is wider than the line (a long run of CJK with no spaces, a URL): hard-cut it by display width into several
			// segments, otherwise the whole word goes on one row and pushes the box's right border outside the body panel.
			pieces := splitByDisplayWidth(word, maxWidth)
			for k, piece := range pieces {
				if k > 0 {
					result = append(result, current)
					current, currentWidth = "", 0
				}
				w := lipgloss.Width(piece)
				switch {
				case current == "":
					current, currentWidth = piece, w
				case currentWidth+1+w <= maxWidth:
					current += " " + piece
					currentWidth += 1 + w
				default:
					result = append(result, current)
					current, currentWidth = piece, w
				}
			}
		}
		if current != "" {
			result = append(result, current)
		}
	}
	return strings.Join(result, "\n")
}

func renderToolEntry(entry logEntry, maxWidth int) string {
	if entry.toolEntry == nil {
		return formatLogEntry(entry, maxWidth)
	}

	contentWidth := maxWidth - 4
	if contentWidth < 30 {
		contentWidth = 30
	}
	full := RenderToolLine(entry.toolEntry, nil, contentWidth)

	header, body, hasBody := splitToolRendered(full)
	if !hasBody {
		return full
	}
	return header + "\n" + body
}

func splitToolRendered(full string) (header, body string, hasBody bool) {
	lines := strings.SplitN(full, "\n", 4)
	if len(lines) <= 3 {
		return full, "", false
	}
	header = strings.Join(lines[:3], "\n")
	body = lines[3]
	return header, body, true
}
func renderToolEntryWithAnim(entry logEntry, maxWidth int, anim *Anim) string {
	if entry.toolEntry == nil {
		return formatLogEntry(entry, maxWidth)
	}
	params := entry.toolEntry.Call.Summary
	if params == "" {
		params = entry.executionSummary
	}
	return RenderPending(entry.toolEntry.Call.Name, params, anim)
}

func extractDiffFromResult(result string) string {
	if !strings.Contains(result, `"diff"`) {
		return ""
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(result), &parsed); err != nil {
		return ""
	}
	if diff, ok := parsed["diff"].(string); ok && diff != "" {
		return diff
	}
	return ""
}

func renderDiff(entry *logEntry, width int) string {
	var prefix string
	icon := IconSuccess
	if entry.isToolRunning {
		icon = IconPending
	}
	prefix = icon + " " + RenderToolName(DisplayToolName(entry.toolName))
	if entry.executionSummary != "" {
		prefix += " " + ParamMain.Render("· "+entry.executionSummary)
	}

	// The width uses the passed inner width: a hardcoded 100 columns would push every line out of the body panel on a narrow screen.
	diffContent := RenderDiffContent(entry.diffText, width)
	return prefix + "\n" + diffContent
}

func decodeIfJSONString(s string) string {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		var decoded string
		if err := json.Unmarshal([]byte(trimmed), &decoded); err == nil {
			return decoded
		}
	}
	return s
}

func renderLLMCallWithAnim(entry logEntry, maxWidth int, anim *Anim) string {
	icon := IconPending
	content := strings.ReplaceAll(entry.content, "\n", " ")
	contentWidth := maxWidth - 20
	if contentWidth < 20 {
		contentWidth = 20
	}
	if lipgloss.Width(content) > contentWidth {
		runes := []rune(content)
		if len(runes) > contentWidth-3 {
			content = string(runes[:contentWidth-3]) + "..."
		}
	}
	return icon + " " + llmCallStyle.Render(content) + " " + anim.Render()
}
