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

// computeFooterHeight 返回 viewport 以下所有区块的总行数，必须与 View() 的 footer 拼接逐行对应。
func (m *model) computeFooterHeight() int {
	if m.footerHeightValid {
		return m.cachedFooterHeight
	}

	height := 0

	// 时间线浮层紧贴视口最后一行之下：View() 里那个 "\n" 只是终止视口的最后一行，不产生空行。
	height += m.timelineFooterRows()

	// 日志与输入面板之间的空行
	height += 1
	// 正文之后的第一块：求助/授权面板（View 里拼在输入面板之前），加的是同一个字符串的高度。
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

	// 面板与状态栏之间的空行 + 状态栏本身
	height += 2

	m.cachedFooterHeight = height
	m.footerHeightValid = true
	return height
}

// timelineFooterRows 是正文与输入面板之间那块时间线浮层占的行数（0 = 不出现）。全仓只准这一处
// 算法：computeFooterHeight 加它、ask_budget 的固定段扣它；漏扣只在 <120 列时超出 termHeight。
func (m *model) timelineFooterRows() int {
	// 有待答求助时整块让位：两个表面抢同一份行数的话，被挤掉的是唯一能让 Agent 继续跑下去的那个。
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

// editorBlockHeight 是输入面板区块的行数（不含前后空行）：上下两条手绘边框 + 正文行。
func (m *model) editorBlockHeight() int {
	if m.commandMode {
		return m.cmdlineHeight()
	}
	h := 2 + m.computeInputHeight()
	if m.skillAutoComplete && len(m.skillSuggestions) > 0 {
		// 组头（按实际出现的组数算，只有一组时是 1 行）+ 每条建议一行 + 末尾一行操作提示。
		h += m.skillSuggestionHeaderCount() + len(m.skillSuggestions) + 1
	}
	return h
}

// tokenDashboardBlock 返回状态栏上方的 token 面板（含前置空行）；缓存分支也走同一条加空隙的路径。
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
	// 面板的行数就是它渲染出来的那一串的行数，所以缓存必须和 footer 一起作废。
	m.askBlockCache = ""
	m.askBlockValid = false
}

// viewportInnerWidth 是正文真正能排版到的列数：viewport 的 Style 是 Padding(0,1)（tui_model.go），
// 而 viewport 在 SoftWrap=false 下用 ansi.Cut(lines[i], 0, Width()-frameSize) 硬切，所以传给任何
// 渲染器的宽度预算都必须是这个内宽 —— 按外宽排的那一版恒多 2 列，切口正好落在 dashboard 左边框前。
func (m *model) viewportInnerWidth() int {
	w := m.viewport.Width() - m.viewport.Style.GetHorizontalFrameSize()
	if w < 0 {
		w = 0
	}
	return w
}

// glamourGutter 是 glamour 折行宽度相对正文内宽让出的列数：glamour 会再给列表/引用块加缩进，
// 折到满宽就会被 viewport 切掉尾部，留 4 列余量。
const glamourGutter = 4

// markdownRenderWidth 把正文内宽换算成 glamour 的折行宽度；返回值恒 ≤ innerWidth（窄屏连 gutter
// 都让不出时把整个内宽交给 glamour）。恒定口径是「折行宽度不许超过渲染预算」。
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

// syncGlamourWidth 让 m.glamourRenderer 跟着当前正文内宽走。dashboard 出现/消失、滚动条列
// 出现/消失都会改内宽而不发 WindowSizeMsg，只在 resizeViewport 里刷新会让 glamour 停在旧宽度上。
func (m *model) syncGlamourWidth(inner int) {
	w := markdownRenderWidth(inner)
	if m.glamourWidth == w {
		return // 宽度没变（或已试过且拿不到渲染器）：不动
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

// resizeViewport 把 viewport 尺寸对齐到 computeBodyLayout（原先另有一套公式，不扣滚动条列也不扣 tab 栏）。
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

// rebuildViewportScrollLock 重排正文；原本贴底就继续贴底（否则新内容会把最后一条推出视野）。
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

// streamRepaintInterval 是流式追加能合并多久再重排一次正文；必须小于 tick 周期（100ms）。
const streamRepaintInterval = 80 * time.Millisecond

// streamDirtyHeld 报告当前的脏是不是"只有流式条目被追加了文本"且合并窗口还没到点（只有那种脏可推迟）。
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

// rebuildContentCache 只重排"变过的条目"的正文文本，然后把行索引与窗口落地（不再拼整段 transcript）。
func (m *model) rebuildContentCache() {
	if m.termWidth <= 0 || m.termHeight <= 0 {
		return
	}

	// 渲染预算必须是正文内宽（viewport.Width() 减 Style 的 Padding(0,1)）：viewport 只会给
	// 内宽这么多列，按外宽排的成品会被 ansi.Cut 硬切在最右边。
	currentWidth := m.viewportInnerWidth()
	widthChanged := currentWidth != m.prevViewportWidth

	// firstChanged 是"从哪一条起需要重新排版"，正文索引按它做增量重建。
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

	// 分支顺序不许调换：**先对齐 contentParts 长度、再处理脏下标**（脏下标写的就是这份派生缓存，
	// 长度必须先行可信）；contentParts 比条目还长时只能整段重排，多出来那截是另一批条目的残留。
	// 守卫：TestRebuildContentCache_AppendedDirtyEntryAlignsFirst。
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
					// 下标指向一条已经不存在的条目（另一批条目留下的脏）：留着会让 tick 永远不肯停，只能丢。
					delete(m.dirtyEntryIndices, idx)
					continue
				}
				if idx >= len(m.contentParts) {
					// 长度对齐之后不该到这里；真到了就留给下一拍 —— delete 掉等于留下永不重排的陈旧正文。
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

// 正文虚拟化之后，"条目 → 文本"由 tui_body.go 的排版块负责，这里只留渲染单条目的入口。

// rendersMarkdownBody 是"哪个来源的正文要按 Markdown 排版"的唯一判据（toolspec 的 Display 管的是要不要展开）。
func rendersMarkdownBody(name string) bool {
	switch name {
	case "design", "deepthinking":
		return true
	}
	return false
}

// renderSingleEntry 渲染单条日志。width 是**正文内宽**（viewport.Width() - Style 横向边框），
// 与 rebuildContentCache 传给下面各渲染器的预算同一口径。
//
// 出口统一裁一刀（clipToWidth）：任何渲染器算错列宽都不许把正文顶到 dashboard 左边框外 ——
// viewport 在 SoftWrap=false 下会用 ansi.Cut 硬切，切口正好落在 dashboard 前 2 列。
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
			// 流式中不缓存、也不套样式：正文每帧都在追加。
			return renderStreamEntry(entry, width)
		}
		// 定稿的流式条目和普通条目一样进渲染缓存：它的内容不会再变。
		if cached, ok := entry.getCachedRender(width); ok {
			return cached
		}
		// 工具自己发出去的那段流（design / deepthinking 只有 ai_chunk）在定稿这一刻才第一次套上 markdown。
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
			// markdown 渲染失败：宁可原样显示正文，也不能把整条消息渲成空白。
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

// thinklinkPanelGutter 主页面 thought 面板相对 viewport.Width() 让出的列数：padding(2) + 2 列留白。
const thinklinkPanelGutter = 4

// renderStreamEntry 渲染流式条目：已闭合的 <thought> 块渲染成面板，未闭合的尾巴保持原文。面板按块
// memo，输出与一次性渲染全部块逐字相同（TestTUI_StreamPanelsMatchOneShot）。
//
// 原文尾巴按显示列宽硬折行（wrapToDisplayWidth）：流式正文不套 markdown，长 URL / 长代码行按原样
// 吐出来会宽过整个正文面板，右半截看不见（过去被 viewport 的 ansi.Cut 直接切掉）。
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
		// 宽度变了整段重画；块序列被改写（内容被替换而不是追加）同理。
		entry.streamPanels, entry.streamPanelSrc, entry.streamPanelW = nil, nil, panelW
	}
	for _, block := range blocks[len(entry.streamPanels):] {
		entry.streamPanels = append(entry.streamPanels, renderThinklinkPanel(block, panelW))
		entry.streamPanelSrc = append(entry.streamPanelSrc, block)
	}
	return joinThinklinkPanels(strings.Join(entry.streamPanels, "\n"), wrapToDisplayWidth(rest, width))
}

// sameThoughtBlockPrefix 校验已画的面板对应的那批块还是同一批（流式正文正常只追加）。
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

// renderAssistantContent 渲染 assistant 正文：thought 块渲染成面板排在正文之前，其余走 markdown。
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

// renderMarkdownBody 渲染去掉 thought 块之后的正文；glamour 不可用或失败时返回原文与 ok=false。
// 折行宽度由 width（正文内宽）现算，**跟着当前列宽走**：dashboard / 滚动条列出现消失都会改内宽
// 而不发 WindowSizeMsg，渲染器与缓存键都必须带上宽度，否则会拿旧宽度的成品去填新宽度的列。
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

// renderThinklinkPanels 把 thought 块逐个渲染成圆角面板；面板形态**不参与** alt+h 折叠（docs/thinking-collapse-design.md §2）。
func renderThinklinkPanels(blocks []string, panelW int) string {
	panels := make([]string, 0, len(blocks))
	for _, block := range blocks {
		panels = append(panels, renderThinklinkPanel(block, panelW))
	}
	return strings.Join(panels, "\n")
}

// renderThinklinkPanel 是单个已闭合块的面板 —— 面板之间互不依赖，流式条目可以只画新增的那个。
func renderThinklinkPanel(block string, panelW int) string {
	innerW := panelW - 4 // 边框(2) + 内边距(2)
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

// ── 显示列宽口径的裁剪与折行 ────────────────────────────────────────────────
//
// 全仓只有一把尺子：显示列宽（uniseg.StringWidth，见 cellWidth）。rune 计数在 CJK / emoji 上
// 会把 1 个字符当 1 列，排出来的行实际宽两列 —— viewport 兜不住，只能被 ansi.Cut 切掉。

// clipToWidth 把渲染结果逐行裁到 width 以内，ANSI 序列由 ansi.Truncate 负责闭合（不会把颜色
// 截成半截转义）。本来就合规的串原样返回，一个字节都不动。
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

// splitByDisplayWidth 按显示列宽把一个串切成若干段，每段 ≤ width，切点落在 grapheme 簇边界上。
// 单个字符就比 width 宽（CJK 遇 width=1）时至少吃掉一个簇，保证循环终止。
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

// wrapToDisplayWidth 按显示列宽硬折行：每一行切到 ≤ width。空行、缩进、制表符原样保留，
// 不做词折叠 —— 流式正文里的代码与 URL 不能被重排。只用于无样式文本。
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

// thinkRailGutter 展开态思考块的编号+导轨列宽："  1 │ " 与 "    │ " 都是 6 列。
const thinkRailGutter = 6

// renderThinkingBlock 渲染 thinking 条目：折叠态一行、展开态逐段编号折行，形态由 m.thinkDetailOpen 决定。
// width 已是正文内宽（renderSingleEntry 的口径），这里**不再减 2** —— viewport 的 Padding(0,1)
// 已经在 viewportInnerWidth 里扣过了，重复扣会让内容平白少两列。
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
	// 截断按显示列宽：CJK / emoji 一个字占 2 列，按 rune 数截会把行撑到两倍宽。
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

// toggleThinkDetail 切换 thinking 条目的折叠（alt+h）；两种形态行数不同，全部渲染缓存要作废。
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
	// 收尾工具名走 toolspec 的单一来源（其余分支是纯展示用的名字，注册表里没有对应常量）。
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
			// 一个词自己就超宽（无空格长串中文、URL）：按显示列宽硬切成几段，
			// 否则整词塞进一行，盒子右边框会被顶到正文面板外。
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

	// 宽度用传入的正文内宽：写死 100 列会在窄屏上把每一行都顶出正文面板。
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
