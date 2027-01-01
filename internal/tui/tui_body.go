package tui

import (
	"sort"
	"strings"
)

// ─────────────────────────────────────────────────────────────────────────────
// Body virtualization
//
// bubbles' viewport.SetContent is O(all lines) work: re-splitting every line and re-scanning the max line width
// (viewport.maxLineWidth). The transcript only grows, so here the whole body becomes an addressable
// line index — entry -> layout block -> line-count prefix sums; the scroll cursor is an absolute line number
// owned by the model, and the viewport degrades into a renderer that lays out just the window rows.
//
// The index must be exact to the line. The old contentPartLinePrefix just summed raw entry line counts (it ignored
// skipped verbose/empty entries, inserted agent separator rows, and rows lost when thinking merges into a continuation),
// which was fine for roughly bounding an animation re-render but misaligned the whole screen when slicing.
// ─────────────────────────────────────────────────────────────────────────────

// bodyBlock is one log entry's contribution to the body: an optional agent separator/badge line plus the text.
// text is usually contentParts[i] (Go strings only share the backing array, no copy); only when thinking
// continues onto a continuation line is it a separately rendered string.
type bodyBlock struct {
	head  string
	text  string
	lines int
}

// bodyEmitState is the state that must be carried in order while laying out entries: which entry was last visible.
type bodyEmitState struct {
	lastAgent string
}

// bodyIndex is all the virtualization state. It is saved/restored whole per session tab — each tab has its own scroll
// position and line index, so it must not be copied field-by-field elsewhere. clone copies only three slices (block
// texts are strings whose backing array is shared), which is the cost of a tab switch.
//
// scrolledUp is written in reverse: "follow the tail" must be the zero value. The log view defaults to the bottom, and a new
// model, a cleared session and a restored tab all start from the zero value — with followTail=true, any place that
// forgets to set it shows up as "streaming output stays at the top and the UI looks dead".
type bodyIndex struct {
	top         int             // top is the absolute line number of the first visible window row
	scrolledUp  bool            // scrolledUp is true once the user scrolled up: new content no longer drags the view
	version     int             // index version: bumped when content or header changes, used to skip unchanged renders
	validFrom   int             // [0, validFrom) layout blocks are fresh
	header      string          // header text (banner + tagline + cwd); both line counting and extraction use this one
	headerLines int             // header line count
	indexWidth  int             // viewport width the index was laid out for (separator and continuation lines depend on width)
	blocks      []bodyBlock     // each entry's contribution text and line count
	states      []bodyEmitState // the ordered state after laying out that entry
	prefix      []int           // line-count prefix sums, prefix[0] = header line count

	builtBlocks    int // number of entries covered at the last index build: any change means hit scanning and the window redo
	renderedTop    int // the window last actually fed to the viewport
	renderedHeight int
	renderedVer    int
}

func (b bodyIndex) clone() bodyIndex {
	out := b
	out.blocks = append([]bodyBlock(nil), b.blocks...)
	out.states = append([]bodyEmitState(nil), b.states...)
	out.prefix = append([]int(nil), b.prefix...)
	return out
}

// forget invalidates the index but keeps the cursor: clearing a session and restoring from history both go through it,
// and the remaining top is clamped back into range by the next ensure.
func (b *bodyIndex) forget() {
	b.validFrom = 0
	b.builtBlocks = -1
	b.version++
	b.renderedVer = -1
}

func countBodyLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

// bodyInvalidate invalidates the layout blocks and prefix sums from entry `from` onward. Any operation that changes an
// entry's contribution text, or may change how the next entry merges, must call it.
func (m *model) bodyInvalidate(from int) {
	if from < 0 {
		from = 0
	}
	if from >= m.body.validFrom {
		return
	}
	m.body.validFrom = from
	m.body.version++
}

// bodyEnsureIndex fills the layout blocks and prefix sums up to the current entry count. Only entries after validFrom are
// re-laid out, so streaming one extra line costs O(1) rather than O(history).
func (m *model) bodyEnsureIndex() {
	b := &m.body
	// logEntries is the only authority for the entry count. contentParts is just its derived render cache; the two slices may
	// temporarily differ in length (a shorter history was restored, or a new entry's text is not rendered yet) — using the cache
	// length as the bound, once the index is invalidated (clearing a session, restoring history and View correcting the
	// viewport width all go through validFrom=0) would walk past m.logEntries[i] and crash the whole screen when a short session is restored.
	n := len(m.logEntries)

	b.blocks = growBodySlice(b.blocks, n)
	b.states = growBodySlice(b.states, n)
	b.prefix = growBodySlice(b.prefix, n+1)

	// The index's covered entry count does not match reality: more means appends (only fill the new ones),
	// fewer means the history was swapped wholesale (session cleared, tab switched) — in that case the old prefix
	// sums belong to another set of entries and everything must be laid out from scratch.
	if n != b.builtBlocks {
		if n < b.builtBlocks {
			b.validFrom = 0
		}
		b.builtBlocks = n
		b.version++
	}

	// The header depends on width, cwd and "is there any log", and "same line count, different content"
	// (switching project with the same layout width) is entirely possible — so compare the whole text, not just the line count.
	head := m.renderWelcomePanel()
	if head != b.header || m.viewport.Width() != b.indexWidth {
		b.header = head
		b.headerLines = countBodyLines(head)
		b.indexWidth = m.viewport.Width()
		b.validFrom = 0
		b.version++
	}
	b.prefix[0] = b.headerLines
	if n != b.builtBlocks {
		b.builtBlocks = n
		b.version++
	}

	for i := min(b.validFrom, n); i < n; i++ {
		state := bodyEmitState{}
		if i > 0 {
			state = b.states[i-1]
		}
		b.blocks[i] = m.bodyBlockFor(&state, i)
		b.states[i] = state
		b.prefix[i+1] = b.prefix[i] + b.blocks[i].lines
	}
	b.validFrom = n
}

// growBodySlice resizes the slice to n while keeping existing content: a bare make would zero out blocks
// already laid out, and validFrom only says "how far we got", not that the array was replaced.
func growBodySlice[T any](s []T, n int) []T {
	if len(s) >= n {
		return s[:n]
	}
	return append(s, make([]T, n-len(s))...)
}

// bodyBlockFor lays out entry i's contribution text and advances the ordered state. It is also the single entry point
// for line counting and text extraction — the two must be strictly isomorphic or window slicing misaligns.
//
// m.logEntries is the only authority for the entry count; m.contentParts is just its render cache: the two slices may
// temporarily differ in length (shorter history restored, or a new entry not yet passed through rebuildContentCache), so
// logEntries must win here and both sides must be bounds-clamped — layout runs on the View call chain, and one out-of-range is a full-screen panic.
// An entry whose cache has not caught up counts as 0 lines; when rebuildContentCache fills the tail,
// bodyRepaint(firstChanged) re-lays out that range.
func (m *model) bodyBlockFor(state *bodyEmitState, i int) bodyBlock {
	if i < 0 || i >= len(m.logEntries) {
		return bodyBlock{}
	}
	entry := &m.logEntries[i]
	if entry.isVerbose {
		return bodyBlock{}
	}
	part := ""
	if i < len(m.contentParts) {
		part = m.contentParts[i]
	}
	if strings.TrimSpace(part) == "" {
		return bodyBlock{}
	}

	block := bodyBlock{}
	if entry.from != "" && entry.from != state.lastAgent {
		if entry.eventType == "ai_response" {
			// The separator is rendered inside the viewport's Padding(0,1), so it must use the inner width:
			// rendering at the outer width is always 2 columns too wide and stretches the whole body (see viewportInnerWidth).
			block.head = RenderAgentSeparator(entry.from, m.viewportInnerWidth())
		} else {
			block.head = RenderAgentBadge(entry.from)
		}
		state.lastAgent = entry.from
	}

	block.text = part
	block.lines = countBodyLines(block.head) + countBodyLines(block.text)
	return block
}

// bodyTotalLines is the line count of the whole body (including the header).
func (m *model) bodyTotalLines() int {
	m.bodyEnsureIndex()
	return m.body.prefix[len(m.body.prefix)-1]
}

// bodyHeight is the number of visible body lines. The viewport height is set by View's bodyLayout; this is just a fallback.
func (m *model) bodyHeight() int {
	if h := m.viewport.Height(); h > 0 {
		return h
	}
	return 1
}

func (m *model) bodyMaxTop() int {
	return max(m.bodyTotalLines()-m.bodyHeight(), 0)
}

// bodySync feeds the visible interval to the viewport. If the window did not change (cursor, index version and height
// all unchanged) it does nothing; the viewport's own cursor stays 0 and scrolling happens only on body.top — both scrolling would misalign.
func (m *model) bodySync() {
	b := &m.body
	height := m.bodyHeight()
	maxTop := m.bodyMaxTop()

	if !b.scrolledUp || b.top > maxTop {
		b.top = maxTop
		b.scrolledUp = false
	}
	if b.top < 0 {
		b.top = 0
	}

	if b.renderedTop == b.top && b.renderedHeight == height && b.renderedVer == b.version {
		return
	}
	m.viewport.SetContent(m.bodyText(b.top, height))
	m.viewport.SetYOffset(0)
	b.renderedTop, b.renderedHeight, b.renderedVer = b.top, height, b.version
}

// bodyRepaint is the single entry for "content changed, re-render the window": invalidate range -> re-layout -> refresh the body cache.
func (m *model) bodyRepaint(from int) {
	m.bodyInvalidate(from)
	m.bodySync()
	m.updateViewportCache()
}

// Scroll operations: all in terms of absolute line numbers

func (m *model) bodyScrollTo(line int) {
	m.bodyEnsureIndex()
	maxTop := m.bodyMaxTop()
	m.body.top = min(max(line, 0), maxTop)
	m.body.scrolledUp = m.body.top < maxTop
	m.bodySync()
}

func (m *model) bodyScrollBy(delta int) { m.bodyScrollTo(m.body.top + delta) }

func (m *model) bodyGotoTop()    { m.bodyScrollTo(0) }
func (m *model) bodyGotoBottom() { m.bodyScrollTo(m.bodyMaxTop()) }

func (m *model) bodyPageBy(sign int)     { m.bodyScrollBy(sign * m.bodyHeight()) }
func (m *model) bodyHalfPageBy(sign int) { m.bodyScrollBy(sign * max(m.bodyHeight()/2, 1)) }

func (m *model) bodyAtTop() bool { return m.body.top <= 0 }

func (m *model) bodyAtBottom() bool {
	m.bodyEnsureIndex()
	return m.body.top >= m.bodyMaxTop()
}

func (m *model) bodyScrollPercent() float64 {
	span := m.bodyTotalLines() - m.bodyHeight()
	if span <= 0 {
		return 0
	}
	return float64(m.body.top) / float64(span)
}

// visibleEntryIndices bounds the entry range intersecting the visible window; the animation branch re-renders only that range.
func (m *model) visibleEntryIndices() (start, end int) {
	m.bodyEnsureIndex()
	b := &m.body
	n := len(b.blocks)
	if n == 0 {
		return 0, -1
	}
	viewEnd := b.top + m.bodyHeight()

	start = sort.Search(n, func(i int) bool { return b.prefix[i+1] > b.top })
	end = sort.Search(n, func(i int) bool { return b.prefix[i] >= viewEnd }) - 1

	if start > end || start >= n {
		return 0, -1
	}
	return start, min(end, n-1)
}

// Text extraction

// bodyText returns the text of the absolute line range [start, start+count); it only touches the lines the window needs,
// history outside the window is neither copied nor concatenated.
func (m *model) bodyText(start, count int) string {
	if count <= 0 {
		return ""
	}
	m.bodyEnsureIndex()
	b := &m.body
	end := min(start+count, m.bodyTotalLines())
	if start < 0 {
		start = 0
	}
	if end <= start {
		return ""
	}

	var out strings.Builder
	wrote := false
	// put writes the intersection of the absolute line range covered by text, [cursor, cursor+lines), with [start, end).
	// The separator is decided by "already wrote" rather than out being non-empty — an empty line is still a line and exists in the body.
	put := func(text string, cursor, lines int) {
		lo, hi := max(start, cursor), min(end, cursor+lines)
		if lo >= hi {
			return
		}
		if wrote {
			out.WriteString("\n")
		}
		out.WriteString(sliceBodyLines(text, lo-cursor, hi-lo))
		wrote = true
	}

	pos := 0
	if headLines := b.headerLines; headLines > 0 {
		put(b.header, pos, headLines)
		pos += headLines
	}

	i := sort.Search(len(b.blocks), func(i int) bool { return b.prefix[i+1] > start })
	if i > 0 {
		pos = b.prefix[i]
	}
	for ; i < len(b.blocks) && pos < end; i++ {
		block := &b.blocks[i]
		for _, piece := range [2]string{block.head, block.text} {
			lines := countBodyLines(piece)
			if lines == 0 {
				continue
			}
			put(piece, pos, lines)
			pos += lines
		}
	}
	return out.String()
}

// sliceBodyLines returns count lines of s starting at line from (without trailing newlines).
// Both ends only move a cursor over the original string without copying line by line; fewer than count lines yields up to the end.
func sliceBodyLines(s string, from, count int) string {
	if from < 0 || count <= 0 {
		return ""
	}
	pos := 0
	for i := 0; i < from; i++ {
		nl := strings.IndexByte(s[pos:], '\n')
		if nl < 0 {
			return ""
		}
		pos += nl + 1
	}
	start := pos
	// Walk to the start of the range's last line, then stop at its newline (the last line has none when it is the string end).
	for i := from; i < from+count-1; i++ {
		nl := strings.IndexByte(s[pos:], '\n')
		if nl < 0 {
			return s[start:]
		}
		pos += nl + 1
	}
	end := len(s)
	if nl := strings.IndexByte(s[pos:], '\n'); nl >= 0 {
		end = pos + nl
	}
	return s[start:end]
}
