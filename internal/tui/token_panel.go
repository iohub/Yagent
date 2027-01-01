package tui

import (
	"fmt"
	"image/color"
	"sort"
	"strings"

	"charm.land/lipgloss/v2"
)

// The single source of truth and layout layer for the token panel.
//
// Three surfaces — the sidebar dashboard, the footer panel and the collapsed footer — all
// go through buildTokenPanel; numbers are computed once in tokenSnapshot and the layout
// layer never touches model counters — the root cause of one "In" meaning two different things.

// Column grid: dot+name+gap+run+arrow+total+gap are fixed; the rest goes to the ⊕ CACHE column.
const (
	tokenColDot   = 2
	tokenColName  = 9
	tokenColGap   = 1
	tokenColRun   = 7
	tokenColArrow = 3
	tokenColTotal = 7
	tokenColCache = 16
	// tokenColsLeft = dot+name+gap+run+arrow+total+gap; at inner=46 the remainder is the base 16 columns.
	tokenColsLeft = tokenColDot + tokenColName + tokenColGap + tokenColRun + tokenColArrow + tokenColTotal + tokenColGap
)

// Width steps: below a threshold details are dropped step by step, above it they are added back. inner=46 (the fixed sidebar) lands in the middle tier.
const (
	tokenNoBarBelow = 40 // below this width the meter carries no progress bar
	tokenHeaderFrom = 46 // from this width on show the column header
	// tokenFlowFrom: from this width on agents flow horizontally in 46-wide segments.
	// Same threshold as the header — the sidebar (inner always 46) is the origin of this geometry,
	// and going wider only packs more segments instead of leaving a gap between TOTAL and ⊕.
	tokenFlowFrom       = 46
	tokenMeterCells     = 10
	tokenMeterCellsMid  = 16
	tokenMeterCellsWide = 20
	// Thresholds for the meter cell count (independent of the flow-layout thresholds above)
	tokenMeterCellsMidFrom  = 60
	tokenMeterCellsWideFrom = 90
)

// Height degradation tiers (each tier drops one fixed row; row count is the budget unit).
const (
	tokenTierFull          = 0 // full
	tokenTierNoHeader      = 1 // no column header
	tokenTierNoSep         = 2 // no separator before the agent block
	tokenTierCacheInline   = 3 // no ⊕ meter; hit rate inlined into the Σ row
	tokenTierAgentsSummary = 4 // all agents folded into one "┈ +N agents" line
	tokenTierNoSep1        = 5 // no separator after the title: 3 rows minimum (title / Σ / ⛁)
	tokenTierLast          = tokenTierNoSep1
)

var (
	tokenLabelStyle  = lipgloss.NewStyle().Foreground(dashLabelFg)
	tokenInStyle     = lipgloss.NewStyle().Foreground(dashInFg).Bold(true)
	tokenOutStyle    = lipgloss.NewStyle().Foreground(dashOutFg).Bold(true)
	tokenSigmaStyle  = lipgloss.NewStyle().Foreground(dashTitleFg).Bold(true)
	tokenTotalStyle  = lipgloss.NewStyle().Foreground(dashTitleFg).Bold(true)
	tokenRunStyle    = lipgloss.NewStyle().Foreground(dashInFg).Bold(true)
	tokenAccentStyle = lipgloss.NewStyle().Foreground(dashAccent)
	tokenSepStyle    = lipgloss.NewStyle().Foreground(dashSepFg)
	tokenMoreStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("243")).Italic(true)
	tokenHeaderStyle = lipgloss.NewStyle().Foreground(dashLabelFg).Bold(true)
)

// formatToken abbreviates a token count into the string shown in the panel.
// The m tier keeps 2 decimals: Σ and in often differ by a few percent, and 1 decimal would print both the same.
func formatToken(n int64) string {
	switch {
	case n >= 1000000:
		return fmt.Sprintf("%.2fm", float64(n)/1000000)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

// padLeft pads on the left (right alignment); the input may already be styled.
func padLeft(s string, width int) string {
	if n := width - lipgloss.Width(s); n > 0 {
		return strings.Repeat(" ", n) + s
	}
	return s
}

// padRight pads on the right (left alignment to a fixed column width).
func padRight(s string, width int) string {
	if n := width - lipgloss.Width(s); n > 0 {
		return s + strings.Repeat(" ", n)
	}
	return s
}

func padCenter(s string, width int) string {
	n := width - lipgloss.Width(s)
	if n <= 0 {
		return s
	}
	left := n / 2
	return strings.Repeat(" ", left) + s + strings.Repeat(" ", n-left)
}

// truncateCells truncates by display width — byte or rune counting would mis-measure CJK agent names.
func truncateCells(s string, width int) string {
	if width <= 0 || lipgloss.Width(s) <= width {
		return s
	}
	var out strings.Builder
	used := 0
	for _, r := range s {
		cw := lipgloss.Width(string(r))
		if used+cw > width-1 {
			break
		}
		out.WriteRune(r)
		used += cw
	}
	return out.String() + "…"
}

// normalizedInput returns the provider-normalized total input: OpenAI's prompt_tokens already
// includes cached tokens while Anthropic's input_tokens does not; only TotalInputTokens agrees on both paths.
// A zero total means upstream did not report it (estimate path / old rollout); fall back to summing the three.
func normalizedInput(total, prompt, cacheRead, cacheNew int64) int64 {
	if total > 0 {
		return total
	}
	return prompt + cacheRead + cacheNew
}

// cacheHitRatio returns the hit ratio (0..1). ok=false means there is no cache activity to show.
func cacheHitRatio(cacheRead, cacheNew, totalIn int64) (float64, bool) {
	if totalIn <= 0 || (cacheRead <= 0 && cacheNew <= 0) {
		return 0, false
	}
	return float64(cacheRead) / float64(totalIn), true
}

func ratioPct(ratio float64) string {
	if ratio > 1 {
		ratio = 1
	}
	if ratio < 0 {
		ratio = 0
	}
	return fmt.Sprintf("%.0f%%", ratio*100)
}

// agentTokens is the two-level view of a single agent: current run usage and session totals.
type agentTokens struct {
	name      string
	runIn     int64
	runOut    int64
	totalIn   int64
	totalOut  int64
	cacheRead int64
	cacheNew  int64
}

func (a agentTokens) run() int64   { return a.runIn + a.runOut }
func (a agentTokens) total() int64 { return a.totalIn + a.totalOut }

// tokenSnapshot is the renderer's only input.
type tokenSnapshot struct {
	totalIn   int64
	totalOut  int64
	cacheRead int64
	cacheNew  int64
	ctxTokens int64
	ctxWindow int
	agents    []agentTokens // sorted by TOTAL descending (ties by name), keeping render and cache keys stable
	active    agentTokens   // the active agent's entry; an empty name means there is no active agent
}

func (s tokenSnapshot) hasUsage() bool { return s.totalIn+s.totalOut > 0 }

// signature flattens every number in the snapshot into one string, used as the sidebar render cache key.
// Relies on agents being stably sorted — map iteration order would otherwise change the key every time.
func (s tokenSnapshot) signature() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d/%d/%d/%d", s.totalIn, s.totalOut, s.cacheRead, s.cacheNew)
	for _, a := range s.agents {
		fmt.Fprintf(&b, " %s=%d/%d/%d/%d/%d/%d", a.name,
			a.runIn, a.runOut, a.totalIn, a.totalOut, a.cacheRead, a.cacheNew)
	}
	return b.String()
}

// tokenSnapshot assembles the render input from the model's counters.
func (m *model) tokenSnapshot() tokenSnapshot {
	snap := tokenSnapshot{
		totalIn:   normalizedInput(m.totalInputTokens, m.inputTokens, m.cacheReadInputTokens, m.cacheCreationInputTokens),
		totalOut:  m.outputTokens,
		cacheRead: m.cacheReadInputTokens,
		cacheNew:  m.cacheCreationInputTokens,
		ctxWindow: m.contextWindow,
	}
	if rt := m.runTokensPerAgent[m.runAgent]; rt != nil {
		snap.ctxTokens = rt.ContextTokens
	}
	for name, au := range m.tokenUsagePerAgent {
		at := agentTokens{
			name:      name,
			totalIn:   normalizedInput(au.TotalInputTokens, au.InputTokens, au.CacheReadInputTokens, au.CacheCreationInputTokens),
			totalOut:  au.OutputTokens,
			cacheRead: au.CacheReadInputTokens,
			cacheNew:  au.CacheCreationInputTokens,
		}
		if rt := m.runTokensPerAgent[name]; rt != nil {
			at.runIn = normalizedInput(rt.TotalInputTokens, rt.InputTokens, rt.CacheReadInputTokens, rt.CacheCreationInputTokens)
			at.runOut = rt.OutputTokens
		}
		if at.total() == 0 && at.run() == 0 {
			continue
		}
		snap.agents = append(snap.agents, at)
		if name == m.runAgent {
			snap.active = at
		}
	}
	sort.Slice(snap.agents, func(i, j int) bool {
		if ti, tj := snap.agents[i].total(), snap.agents[j].total(); ti != tj {
			return ti > tj
		}
		return snap.agents[i].name < snap.agents[j].name
	})
	return snap
}

// ── Current run usage accessors ──

func (m *model) runTokens(agent string) *AgentRunTokens {
	if m.runTokensPerAgent == nil {
		m.runTokensPerAgent = make(map[string]*AgentRunTokens)
	}
	if agent == "" {
		agent = "Unknown"
	}
	rt, ok := m.runTokensPerAgent[agent]
	if !ok {
		rt = &AgentRunTokens{AgentName: agent}
		m.runTokensPerAgent[agent] = rt
	}
	return rt
}

// currentRun is the ⛁ row's data source: the active agent's current run usage.
func (m *model) currentRun() *AgentRunTokens { return m.runTokens(m.runAgent) }

// setRun replaces an agent's current run usage and makes it the active run.
func (m *model) setRun(rt AgentRunTokens) {
	if rt.AgentName == "" {
		rt.AgentName = "Unknown"
	}
	copied := rt
	m.runTokens(rt.AgentName)
	*m.runTokensPerAgent[rt.AgentName] = copied
	m.runAgent = rt.AgentName
}

// resetRunTokens clears the RUN column on every user submit; Σ and per-agent TOTAL are unaffected.
func (m *model) resetRunTokens() {
	m.runTokensPerAgent = make(map[string]*AgentRunTokens)
	m.runAgent = ""
	// A new turn starts: the pending steering count of the previous turn is discarded.
	m.pendingSteerCount = 0
	m.invalidateFooterCache()
}

// setContextTokens is the only writer of ContextTokens.
//
// Overwrites (does not accumulate) the agent's context usage: ContextTokens means "the input size
// of the most recent call" and must reflect a compaction at once. Also samples a point for the ⧉ sparkline.
func (m *model) setContextTokens(agentName string, contextTokens int64) {
	rt := m.runTokens(agentName)
	m.runAgent = rt.AgentName
	rt.ContextTokens = contextTokens
	m.compress.sampleContext(contextTokens)
	m.invalidateFooterCache()
}

// ── Layout ──

type tokenPanelSpec struct {
	innerWidth  int
	maxRows     int    // 0 = unlimited height
	keycapKey   string // keycap key ("alt+d"); both fields empty = no keycap
	keycapLabel string // keycap label text
	collapsed   bool
	// banded only applies to collapsed: the row is filled with dashSectionBg (the collapsed dashboard band).
	// The zero value false stays byte-identical to the historic collapsed line and uses the outer dashKeycap.
	banded bool
}

// keycapText renders the two keycap texts: the section row sits inside the band (band=true),
// while the collapsed and plain hint rows sit outside. One shared source, so colors cannot drift.
func (s tokenPanelSpec) keycapText(band bool) string {
	if s.keycapKey == "" && s.keycapLabel == "" {
		return ""
	}
	if band {
		return dashBandKeycap(s.keycapKey, s.keycapLabel)
	}
	return dashKeycap(s.keycapKey, s.keycapLabel)
}

// buildTokenPanel returns the token section rows (no border), each at most spec.innerWidth wide.
// Returns nil when there is no usage, so the caller can skip the section.
func buildTokenPanel(snap tokenSnapshot, spec tokenPanelSpec) []string {
	if spec.innerWidth <= 0 || !snap.hasUsage() {
		return nil
	}
	if spec.collapsed {
		return []string{collapsedTokenLine(snap, spec)}
	}
	for tier := tokenTierFull; ; tier++ {
		rows := renderTokenTier(snap, spec, tier)
		if spec.maxRows <= 0 || len(rows) <= spec.maxRows || tier >= tokenTierLast {
			return rows
		}
	}
}

// Meter cell count grows with panel width: 40–59 → 10 cells, 60–89 → 16, ≥90 → 20.
// The sidebar is always inner=46, so the approved S1 mock lands on the 10-cell tier.
func tokenMeterCellsFor(inner int) int {
	switch {
	case inner < tokenNoBarBelow:
		return 0
	case inner >= tokenMeterCellsWideFrom:
		return tokenMeterCellsWide
	case inner >= tokenMeterCellsMidFrom:
		return tokenMeterCellsMid
	default:
		return tokenMeterCells
	}
}

func tokenSep(inner int) string {
	return tokenSepStyle.Render(strings.Repeat("─", inner))
}

func meterColorStyle(c color.Color) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(c).Bold(true)
}

func fillBar(ratio float64, cells int) string {
	if ratio > 1 {
		ratio = 1
	}
	if ratio < 0 {
		ratio = 0
	}
	filled := int(ratio*float64(cells) + 0.5)
	if filled > cells {
		filled = cells
	}
	return strings.Repeat("▰", filled) + strings.Repeat("▱", cells-filled)
}

// contextBarColor keeps the original ⛁ usage gradient: <60% green, 60–85% yellow, >85% red.
func contextBarColor(pct float64) color.Color {
	switch {
	case pct > 85:
		return lipgloss.Color("203")
	case pct >= 60:
		return lipgloss.Color("214")
	default:
		return lipgloss.Color("79")
	}
}

// meterLine assembles a meter: "<glyph> <bar> <pct> …right-aligned detail…"; cells<=0 drops the bar.
// The left part is identical for ⊕ and ⛁, so bar start and pct line up naturally.
// The detail is right-aligned to inner, so the result is always inner wide and must be used whole;
// use meterInline to fit a one-line summary.
func meterLine(glyph string, ratio float64, detail string, inner, cells int, meterColor color.Color) string {
	left := meterInline(glyph, ratio, "", cells, meterColor)
	if detail == "" {
		return left
	}
	if lipgloss.Width(left)+1+lipgloss.Width(detail) > inner {
		return left
	}
	return padRight(left, inner-lipgloss.Width(detail)) + detail
}

// meterInline is the non-stretched meter fragment reused by meterLine (collapsed rows now use
// their own collapsedCtxCandidates chain instead).
func meterInline(glyph string, ratio float64, detail string, cells int, meterColor color.Color) string {
	left := tokenAccentStyle.Render(glyph) + " "
	if cells > 0 {
		left += meterColorStyle(meterColor).Render(fillBar(ratio, cells)) + " "
	}
	left += meterColorStyle(meterColor).Render(ratioPct(ratio))
	if detail == "" {
		return left
	}
	return left + " " + detail
}

func tokenTitleRow(spec tokenPanelSpec, inner int) string {
	return dashSectionRow("◆", "Tokens", "", spec.keycapText(true), inner)
}

// tokenSigmaRow is the hero row: Σ total on the left, in/out detail right-aligned; the hit rate takes over when short.
func tokenSigmaRow(snap tokenSnapshot, inner int, withDetail bool, inlineRate float64, inlineCache bool) string {
	left := tokenLabelStyle.Render("Σ ") + tokenSigmaStyle.Render(formatToken(snap.totalIn+snap.totalOut))
	detail := ""
	if withDetail {
		sep := " · "
		if inner < tokenNoBarBelow {
			sep = "·"
		}
		detail = tokenLabelStyle.Render("in ") + tokenInStyle.Render(formatToken(snap.totalIn)) +
			tokenLabelStyle.Render(sep+"out ") + tokenOutStyle.Render(formatToken(snap.totalOut))
	}
	if inlineCache {
		detail += tokenAccentStyle.Render("  ⊕" + ratioPct(inlineRate))
	}
	if detail == "" || lipgloss.Width(left)+1+lipgloss.Width(detail) > inner {
		return left
	}
	return padRight(left, inner-lipgloss.Width(detail)) + detail
}

func tokenCacheMeterRow(snap tokenSnapshot, inner, cells int) string {
	ratio, ok := cacheHitRatio(snap.cacheRead, snap.cacheNew, snap.totalIn)
	if !ok {
		return ""
	}
	detail := tokenLabelStyle.Render("hit ") + tokenAccentStyle.Render(formatToken(snap.cacheRead))
	if snap.cacheNew > 0 {
		detail += tokenLabelStyle.Render(" · new ") + tokenAccentStyle.Render(formatToken(snap.cacheNew))
	}
	return meterLine("⊕", ratio, detail, inner, cells, lipgloss.Color("141"))
}

func tokenCtxMeterRow(snap tokenSnapshot, inner, cells int) string {
	ratio, detail, barColor, ok := ctxMeterParts(snap)
	if !ok {
		return ""
	}
	return meterLine("⛁", ratio, detail, inner, cells, barColor)
}

// ctxMeterParts splits out the parts of the ⛁ row, shared by the full and collapsed rows.
func ctxMeterParts(snap tokenSnapshot) (ratio float64, detail string, barColor color.Color, ok bool) {
	if snap.ctxTokens <= 0 {
		return 0, "", nil, false
	}
	if snap.ctxWindow > 0 {
		ratio = float64(snap.ctxTokens) / float64(snap.ctxWindow)
	}
	detail = tokenLabelStyle.Render(formatToken(snap.ctxTokens))
	if snap.ctxWindow > 0 {
		detail += tokenLabelStyle.Render(" / ") + tokenLabelStyle.Render(formatToken(int64(snap.ctxWindow)))
	}
	return ratio, detail, contextBarColor(ratio * 100), true
}

func tokenColHeader(cacheCol int) string {
	return padRight("", tokenColDot) +
		padRight(tokenHeaderStyle.Render("AGENT"), tokenColName) + " " +
		padLeft(tokenHeaderStyle.Render("RUN"), tokenColRun) +
		padCenter(tokenSepStyle.Render("▸"), tokenColArrow) +
		padLeft(tokenHeaderStyle.Render("TOTAL"), tokenColTotal) + " " +
		padLeft(tokenHeaderStyle.Render("⊕ CACHE"), cacheCol)
}

// tokenAgentRow renders one agent row: run RUN ▸ cumulative TOTAL, with the agent's hit rate on the right.
// Cache detail (hit/new) appears once on the ⛁/⊕ meter; agent rows show only the percentage.
func tokenAgentRow(a agentTokens, cacheCol int) string {
	name := padRight(dashNameStyle(a.name).Render(truncateCells(a.name, tokenColName)), tokenColName)
	run := padLeft(tokenRunStyle.Render(formatToken(a.run())), tokenColRun)
	total := padLeft(tokenTotalStyle.Render(formatToken(a.total())), tokenColTotal)

	head := dashDot(a.name) + " " + name + " " + run + padCenter(tokenSepStyle.Render("▸"), tokenColArrow) + total
	ratio, ok := cacheHitRatio(a.cacheRead, a.cacheNew, a.totalIn)
	if !ok {
		return head
	}
	return head + " " + padLeft(tokenAccentStyle.Render("⊕"+ratioPct(ratio)), cacheCol)
}

func dashNameStyle(agent string) lipgloss.Style {
	return lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(AgentColor(agent)))
}

// renderTokenTier renders one degradation tier; the higher the tier, the fewer fixed rows.
func renderTokenTier(snap tokenSnapshot, spec tokenPanelSpec, tier int) []string {
	inner := spec.innerWidth
	cells := tokenMeterCellsFor(inner)
	cacheRate, cacheOK := cacheHitRatio(snap.cacheRead, snap.cacheNew, snap.totalIn)
	inlineCache := tier >= tokenTierCacheInline && cacheOK

	var rows []string
	rows = append(rows, tokenTitleRow(spec, inner))
	if tier < tokenTierNoSep1 {
		rows = append(rows, tokenSep(inner))
	}
	rows = append(rows, tokenSigmaRow(snap, inner, tier < tokenTierLast, cacheRate, inlineCache))
	if cacheOK && !inlineCache {
		rows = append(rows, tokenCacheMeterRow(snap, inner, cells))
	}
	if ctx := tokenCtxMeterRow(snap, inner, cells); ctx != "" {
		rows = append(rows, ctx)
	}
	return append(rows, tokenAgentBlock(snap, spec, tier, inner, len(rows))...)
}

// agentFlowPerRow is how many agent segments fit per row in the wide layout
// (segment width = grid + base cache column, 2 columns between segments).
func agentFlowPerRow(inner int) int {
	n := inner / (tokenColsLeft + tokenColCache + 2)
	if n < 1 {
		return 1
	}
	return n
}

// tokenAgentBlock lays out agent rows three ways: flow (wide) / single column (medium) / truncated (narrow).
// fixedRows is what the caller already emitted: the budget must include it or the last tier overflows.
//
// Order matters: first check that at least one agent row fits, and only then emit separator and header —
// the other way round would draw a header with nothing below it.
func tokenAgentBlock(snap tokenSnapshot, spec tokenPanelSpec, tier, inner, fixedRows int) []string {
	if len(snap.agents) == 0 {
		return nil
	}
	flow := inner >= tokenFlowFrom

	wantSep := tier < tokenTierNoSep
	wantHeader := tier < tokenTierNoHeader && inner >= tokenHeaderFrom
	summary := tier >= tokenTierAgentsSummary // last height tier: all agents folded into one line
	if summary {
		wantHeader = false
	}

	limit := len(snap.agents)
	more := false
	if spec.maxRows > 0 {
		budget := spec.maxRows - fixedRows
		if budget <= 0 {
			return nil
		}
		// Reserve room for separator and header first; if no content row is left, give them up (header, then separator)
		overhead := 0
		if wantSep {
			overhead++
		}
		if wantHeader {
			overhead++
		}
		for budget-overhead < 1 {
			if wantHeader {
				wantHeader = false
			} else if wantSep {
				wantSep = false
			} else {
				return nil
			}
			overhead = 0
			if wantSep {
				overhead++
			}
			if wantHeader {
				overhead++
			}
		}
		room := budget - overhead
		if summary {
			// The summary is one row: drop the separator when "separator+summary" no longer fits
			if room < 1 {
				return nil
			}
			if wantSep && room < 2 {
				wantSep = false
			}
			limit = 0
		} else if room < limit {
			if room >= 2 {
				limit = room - 1
				more = true
			} else {
				limit = 0
			}
			if limit == 0 {
				summary = true
				wantHeader = false
			}
		}
	}

	var rows []string
	if wantSep {
		rows = append(rows, tokenSep(inner))
	}
	if wantHeader {
		if flow {
			// Flow tier: repeat the header per segment so it aligns with each RUN/TOTAL/⊕ below
			seg := padRight(tokenColHeader(tokenColCache), tokenColsLeft+tokenColCache)
			rows = append(rows, strings.TrimRight(strings.Repeat(seg, agentFlowPerRow(inner)), " "))
		} else {
			rows = append(rows, tokenColHeader(inner-tokenColsLeft))
		}
	}

	if summary {
		return append(rows, tokenAgentsSummary(snap, len(snap.agents)))
	}

	switch {
	case flow:
		rows = append(rows, flowAgentSegments(snap.agents[:limit], inner)...)
	case inner >= tokenNoBarBelow:
		for _, a := range snap.agents[:limit] {
			rows = append(rows, tokenAgentRow(a, inner-tokenColsLeft))
		}
	default:
		for _, a := range snap.agents[:limit] {
			rows = append(rows, tokenMoreStyle.Render(truncateCells(plainAgentSegment(a), inner)))
		}
	}

	if more {
		rows = append(rows, tokenMoreStyle.Render(fmt.Sprintf("┈ +%d more", len(snap.agents)-limit)))
	}
	return rows
}

// plainAgentSegment is the unstyled text shared by the narrow tier and the collapsed row.
func plainAgentSegment(a agentTokens) string {
	seg := "● " + a.name + " " + formatToken(a.run()) + "▸" + formatToken(a.total())
	if ratio, ok := cacheHitRatio(a.cacheRead, a.cacheNew, a.totalIn); ok {
		seg += " ⊕" + ratioPct(ratio)
	}
	return seg
}

// flowAgentSegments flows agents across a wide panel: each segment keeps the 46-column grid, 2 columns apart.
func flowAgentSegments(agents []agentTokens, inner int) []string {
	segWidth := tokenColsLeft + tokenColCache
	perRow := agentFlowPerRow(inner)
	var rows []string
	for i := 0; i < len(agents); i += perRow {
		end := i + perRow
		if end > len(agents) {
			end = len(agents)
		}
		segs := make([]string, 0, end-i)
		for _, a := range agents[i:end] {
			segs = append(segs, padRight(tokenAgentRow(a, tokenColCache), segWidth))
		}
		rows = append(rows, strings.TrimRight(strings.Join(segs, "  "), " "))
	}
	return rows
}

// tokenAgentsSummary is the last height tier: one line with the agent count and the overall hit rate.
func tokenAgentsSummary(snap tokenSnapshot, count int) string {
	line := fmt.Sprintf("┈ +%d agents", count)
	if ratio, ok := cacheHitRatio(snap.cacheRead, snap.cacheNew, snap.totalIn); ok {
		line += " · ⊕" + ratioPct(ratio)
	}
	return tokenMoreStyle.Render(line)
}

// collapsedLineStyles is the style set for collapsed rows (C0→C4 chain): the outer style (old single line)
// and the banded style (the collapsed dashboard band) share the chain and text, differing only in color.
//
// pad fills between and after segments: every band cell must carry dashSectionBg, otherwise the
// \x1b[m emitted at the end of each nested style resets the background and breaks the band (tui_dashboard.go:36-41).
type collapsedLineStyles struct {
	name  func(string) lipgloss.Style // agent name (per-agent color outside, bold near-white inside)
	dim   lipgloss.Style              // labels / plain numbers / parentheses
	sigma lipgloss.Style              // the Σ value
	glyph lipgloss.Style              // ⛁
	sep   lipgloss.Style              // the "  ·  " between segments
	meter func(color.Color) lipgloss.Style
	pad   func(int) string
}

var (
	collapsedPlainStyles = collapsedLineStyles{
		name:  dashNameStyle,
		dim:   tokenLabelStyle,
		sigma: tokenSigmaStyle,
		glyph: tokenAccentStyle,
		sep:   tokenSepStyle,
		meter: meterColorStyle,
		pad: func(n int) string {
			if n <= 0 {
				return ""
			}
			return strings.Repeat(" ", n)
		},
	}
	collapsedBandStyles = collapsedLineStyles{
		name:  func(string) lipgloss.Style { return dashBandName },
		dim:   dashBandDim,
		sigma: dashBandName,
		glyph: dashBandGlyph,
		sep:   dashBandDim,
		meter: func(c color.Color) lipgloss.Style { return dashBand(meterColorStyle(c)) },
		pad: func(n int) string {
			if n <= 0 {
				return ""
			}
			return dashBandFill.Render(strings.Repeat(" ", n))
		},
	}
)

// collapsedStylesFor returns the collapsed-row style set: banded uses the banded set, the zero value the outer one.
func collapsedStylesFor(banded bool) collapsedLineStyles {
	if banded {
		return collapsedBandStyles
	}
	return collapsedPlainStyles
}

// collapsedTokenLine is the single-line summary when the dashboard is collapsed: it keeps the active
// agent's ⛁ context and the all-agent Σ total, joined by "  ·  " (spec.banded picks the style set).
//
// All numbers come from tokenSnapshot (computed once there; the layout never touches model
// counters): the ctx part appears only when ctxTokens>0 (i.e. ctxMeterParts ok); ctxWindow>0
// adds the denominator, bar and percentage — without a window only the number is shown.
//
// When too narrow it degrades richest-to-simplest and takes the first candidate that fits avail (row = ctx + sep + total):
//
//	C0: [Name] ⛁ 12.3k/128k ▰▰▰▱▱▱▱▱▱▱ 15%  ·  Σ 45.6k
//	C1: [Name] ⛁ 12.3k/128k 15%  ·  Σ 45.6k   (drop the progress bar)
//	C2: [Name] ⛁ 12.3k/128k  ·  Σ 45.6k       (drop the percentage)
//	C3: [Name] ⛁ 12.3k  ·  Σ 45.6k            (drop the denominator, bar and pct too)
//	C4: ⛁ 12.3k  ·  Σ 45.6k                   (drop the agent name, last resort)
//
// If nothing fits, take the simplest candidate and let the final truncation handle it. The keycap width
// is reserved before choosing, so the row still fits inner; with no ctx the body is the total only.
//
// spec.banded only swaps the style set (see collapsedLineStyles) and pads the tail to exactly inner wide
// — the band must span the whole row, and one missing cell is a visible crack.
func collapsedTokenLine(snap tokenSnapshot, spec tokenPanelSpec) string {
	inner := spec.innerWidth
	st := collapsedStylesFor(spec.banded)
	total := st.dim.Render("Σ ") + st.sigma.Render(formatToken(snap.totalIn+snap.totalOut))

	keycap := spec.keycapText(spec.banded)
	avail := inner
	if keycap != "" && lipgloss.Width(keycap)+1 < inner {
		avail = inner - lipgloss.Width(keycap) - 1
	}

	line := total
	if ratio, _, barColor, ok := ctxMeterParts(snap); ok {
		sep := st.sep.Render("  ·  ")
		cands := collapsedCtxCandidates(snap, ratio, barColor, st)
		// Start with the simplest as fallback, then try richer tiers — the first that fits avail wins.
		line = cands[len(cands)-1] + sep + total
		for _, c := range cands {
			if row := c + sep + total; lipgloss.Width(row) <= avail {
				line = row
				break
			}
		}
	}

	if keycap != "" && lipgloss.Width(line)+1+lipgloss.Width(keycap) <= inner {
		line += st.pad(inner-lipgloss.Width(keycap)-lipgloss.Width(line)) + keycap
	}
	if spec.banded {
		// Banded: clamp to display width first (truncation may leave it one short), then pad to exactly inner.
		if lipgloss.Width(line) > inner {
			line = lipgloss.NewStyle().MaxWidth(inner).Render(line)
		}
		return line + st.pad(inner-lipgloss.Width(line))
	}
	return truncateCells(line, inner)
}

// collapsedCtxCandidates lists the collapsed row's ctx candidates richest-to-simplest:
// drop the bar, then the percentage, then the denominator, and finally the agent name (C0→C4).
// Reads only tokenSnapshot fields; with ctxWindow<=0 only the short, bar/pct-free tiers exist.
// Inter-segment blanks go through st.pad too: inside the band even blanks must be banded.
func collapsedCtxCandidates(snap tokenSnapshot, ratio float64, barColor color.Color, st collapsedLineStyles) []string {
	name := ""
	if snap.active.name != "" {
		name = st.dim.Render("[") +
			st.name(snap.active.name).Render(snap.active.name) +
			st.dim.Render("]") + st.pad(1)
	}
	glyph := st.glyph.Render("⛁") + st.pad(1)
	short := glyph + st.dim.Render(formatToken(snap.ctxTokens))
	core := short
	if snap.ctxWindow > 0 {
		core += st.dim.Render("/") + st.dim.Render(formatToken(int64(snap.ctxWindow)))
	}

	var cands []string
	if snap.ctxWindow > 0 {
		bar := st.meter(barColor).Render(fillBar(ratio, tokenMeterCells))
		pct := st.meter(barColor).Render(ratioPct(ratio))
		cands = append(cands,
			name+core+st.pad(1)+bar+st.pad(1)+pct, // C0: full
			name+core+st.pad(1)+pct,               // C1: drop the bar
			name+core,                             // C2: drop the percentage
		)
	}
	cands = append(cands, name+short) // C3: drop the denominator (and bar/pct)
	if name != "" {
		cands = append(cands, short) // C4: drop the agent name, last resort
	}
	return cands
}

// footerInnerWidth is the footer panel's content width: Width(termWidth-2) minus 2 border and 2 padding.
func (m *model) footerInnerWidth() int { return m.termWidth - 6 }

// renderCollapsedTokenBand is the full-width single-line band shown when the dashboard is collapsed (alt+d):
//
//	◆ [director] ⛁ 128.4k/200.0k ▰▰▰▰▰▰▱▱▱▱ 64%  ·  Σ 2.41m              alt+d expand
//
// Collapsing gives vertical space back to the body, and the two border lines of the rounded box
// (top + bottom + 1 content row = 3 rows) are pure decoration — so the collapsed form keeps one row
// filled with dashSectionBg plus one padding column each side; the total width stays termWidth.
// The leading "◆ " shares its glyph with the sidebar "◆ Tokens" (dashBandGlyph), marking it as the
// collapsed dashboard form; the body still goes through buildTokenPanel(collapsed+banded).
// Only one row, so computeFooterHeight still counts it via lipgloss.Height with no new branch.
func (m *model) renderCollapsedTokenBand(snap tokenSnapshot) string {
	glyph := dashBandGlyph.Render("◆ ")
	inner := m.termWidth - 2 - lipgloss.Width(glyph) // -2: one banded padding column on each side
	if inner <= 0 {
		return ""
	}
	rows := buildTokenPanel(snap, tokenPanelSpec{
		innerWidth:  inner,
		keycapKey:   "alt+d",
		keycapLabel: langManager.GetText("DashboardExpandHint"),
		collapsed:   true,
		banded:      true,
	})
	if len(rows) == 0 {
		return ""
	}
	// rows[0] is padded by banded to exactly inner, so the band is always termWidth cells.
	return dashBandFill.Render(" ") + glyph + rows[0] + dashBandFill.Render(" ")
}

// renderFooterTokenPanel renders the footer token panel above the status bar — used only when the sidebar is hidden,
// sharing buildTokenPanel with the sidebar so Σ / RUN / ⊕ / ⛁ cannot diverge.
func (m *model) renderFooterTokenPanel() string {
	snap := m.tokenSnapshot()
	inner := m.footerInnerWidth()
	if !snap.hasUsage() || inner <= 0 {
		return ""
	}
	// Collapsed: the sidebar is hidden, leaving one full-width band (no rounded box).
	if m.dashboardCollapsed {
		return m.renderCollapsedTokenBand(snap)
	}
	rows := buildTokenPanel(snap, tokenPanelSpec{
		innerWidth:  inner,
		keycapKey:   "alt+d",
		keycapLabel: langManager.GetText("DashboardCollapseHint"),
	})
	if len(rows) == 0 {
		return ""
	}
	// ⧉ compaction summary is one row inside the same panel (no extra border, no leading blank line):
	// lipgloss.Height grows by itself, so computeFooterHeight needs no new branch.
	if summary := compressSummaryRow(m.compressSnapshot(), inner); summary != "" {
		rows = append(rows, summary)
	}
	// Same for the ⧗ row: same panel, no extra border, no leading blank line, so lipgloss.Height
	// grows by itself and computeFooterHeight needs no new branch.
	if summary := latencySummaryRow(m.latencySnapshot(), inner); summary != "" {
		rows = append(rows, summary)
	}
	return lipgloss.NewStyle().
		BorderStyle(lipgloss.RoundedBorder()).
		BorderForeground(dashBorderFg).
		Padding(0, 1).
		Width(m.termWidth - 2).
		Render(strings.Join(rows, "\n"))
}
