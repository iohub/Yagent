package tui

import (
	"fmt"
	"image/color"
	"strings"
	"time"

	"yagent/internal/tui/common"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

const (
	powerlineRightSep = "\ue0b0"
	powerlineLeftSep  = "\ue0b2"
)

var (
	scrollbarThumbStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("62"))
	scrollbarTrackStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("236"))
)

// bodyLayout 是正文那几列的唯一口径：View 与所有会改写 viewport 尺寸的路径（resize、切标签页）都必须从这里取值。
type bodyLayout struct {
	height       int
	dashWidth    int
	scrollbarCol int
	contentWidth int
	totalLines   int
}

// computeBodyLayout 收 totalLines 而不是读 m.viewport：每个标签页各有一份内容，溢不溢出只有它自己知道。
func (m *model) computeBodyLayout(totalLines int) bodyLayout {
	l := bodyLayout{
		height:     m.termHeight - m.computeFooterHeight() - tabBarHeight,
		dashWidth:  m.dashboardWidth(),
		totalLines: totalLines,
	}
	// 下限来自整屏预算：ASK 面板借位时正文下限降到 1（见 ask_budget.go）；写死 3 会让整屏超出 termHeight。
	if floor := m.askBodyFloor(); l.height < floor {
		l.height = floor
	}
	if totalLines > l.height {
		l.scrollbarCol = 1
	}
	l.contentWidth = m.termWidth - l.scrollbarCol - l.dashWidth
	return l
}

func makeRightSep(prevBg, nextBg color.Color) string {
	return lipgloss.NewStyle().
		Foreground(prevBg).
		Background(nextBg).
		Render(powerlineRightSep)
}

func makeRightSepToEnd(prevBg color.Color) string {
	return lipgloss.NewStyle().
		Foreground(prevBg).
		Render(powerlineRightSep)
}

func makeLeftSep(leftBg, rightBg color.Color) string {
	return lipgloss.NewStyle().
		Foreground(rightBg).
		Background(leftBg).
		Render(powerlineLeftSep)
}

func (m *model) View() tea.View {
	if m.quitting {
		return tea.View{AltScreen: true}
	}

	if m.termWidth <= 0 || m.termHeight <= 0 {
		return tea.View{AltScreen: true}
	}

	if m.setupActive && m.wizard != nil {
		return m.setupView()
	}

	if m.timelineFullscreenMode {
		return renderTimelineFullscreenView(m)
	}

	if m.thinklinkMode {
		return renderThinklinkFullscreenView(m)
	}

	// 求助全文阅读器排在对话框之前：它展开时就算有别的面板在栈上，用户看的也是这一层。
	if m.askReaderMode {
		return renderAskReaderView(m)
	}

	if m.dialogStack != nil && m.dialogStack.Len() > 0 {
		overlay := m.dialogStack.Overlay(m.termWidth, m.termHeight)
		if overlay != "" {
			return tea.View{AltScreen: true, Content: overlay}
		}
	}

	if m.historyMode {
		return renderHistoryView(m)
	}

	if m.resumeMode {
		return renderResumeView(m)
	}

	var b strings.Builder

	body := m.computeBodyLayout(m.bodyTotalLines())
	vpHeight := body.height
	if m.viewport.Height() != vpHeight {
		heightWasAtBottom := m.bodyAtBottom()
		m.viewport.SetHeight(vpHeight)
		// 行高变了，能滚到的最后一行也变了：贴着底的要重新贴回去。
		if heightWasAtBottom {
			m.bodyGotoBottom()
		} else {
			m.bodySync()
		}
		m.viewportViewValid = false
	}

	// 宽度只在这里定一次：其他路径算错了由这里纠正，纠正之后必须让正文缓存作废。
	if m.viewport.Width() != body.contentWidth {
		m.viewport.SetWidth(body.contentWidth)
		m.bodySync()
		m.viewportViewValid = false
	}

	if m.hasDirtyEntries() || body.contentWidth != m.prevViewportWidth ||
		len(m.contentParts) != len(m.logEntries) {
		structural := body.contentWidth != m.prevViewportWidth ||
			len(m.contentParts) != len(m.logEntries)
		// bubbletea 每条消息都会调 View，一次 flush 就标一次脏：不挡掉的话重排次数等于 flush 次数（按 chunk 数触发）。
		if !structural && m.streamDirtyHeld() {
			// viewportDirty 保持为真：tick（100ms）会再来问一次
		} else {
			m.rebuildContentCache()
			m.viewportViewValid = false
			m.lastViewportRepaint = time.Now()
		}
	}

	if !m.viewportViewValid {
		m.syncSearchMatches()
		m.cachedViewportView = m.viewport.View()
		m.viewportViewValid = true
	}

	if body.dashWidth > 0 {
		_ = m.renderDashboard(body.dashWidth, vpHeight)
	}

	b.WriteString(m.dimBehindAsk(m.renderTabBar()))
	b.WriteString("\n")

	if body.scrollbarCol == 0 && body.dashWidth == 0 {
		b.WriteString(m.dimBehindAsk(m.cachedViewportView))
	} else {
		var scrollbar, dashboard string
		if body.scrollbarCol > 0 {
			scrollbar = common.Scrollbar(scrollbarThumbStyle, scrollbarTrackStyle,
				vpHeight, body.totalLines, vpHeight, m.body.top)
		}
		if body.dashWidth > 0 {
			dashboard = m.dashboardCache
		}
		b.WriteString(m.dimBehindAsk(joinColumns(m.cachedViewportView, scrollbar, dashboard)))
	}

	// 时间与行数只由 timelineFooterRows 一处口径决定，两处各写一遍就是整屏溢出的来源。
	if m.timelineFooterRows() > 0 {
		b.WriteString("\n")
		b.WriteString(m.dimBehindAsk(m.renderTimelinePanel(m.termWidth)))
	}

	// footer 由若干区块纵向拼接，块间恰好一个 "\n"；computeFooterHeight 按同样顺序累加行数，两处必须一致。
	var blocks []string
	// ASK/AUTH 面板排在输入面板之前：求助期间输入框就是它的答题区（ANSWER），面板在上、答题在下。
	askAt := -1
	if blk := m.askPanelBlock(); blk != "" {
		askAt = len(blocks)
		blocks = append(blocks, blk)
	}
	if m.commandMode {
		blocks = append(blocks, m.renderCmdlinePanel())
	} else {
		blocks = append(blocks, m.renderEditorPanel())
		if s := m.renderSkillSuggestions(); s != "" {
			blocks = append(blocks, s)
		}
	}
	if s := m.renderKeywordSuggestions(); s != "" {
		blocks = append(blocks, s)
	}
	if m.errMsg != "" {
		blocks = append(blocks,
			lipgloss.NewStyle().MarginLeft(2).Render(errorStyle.Render("✖ "+m.errMsg)))
	}
	if s := m.renderInfoLine(); s != "" {
		blocks = append(blocks, s)
	}
	if dash := m.tokenDashboardBlock(); dash != "" {
		blocks = append(blocks, dash)
	}
	// 压暗的是"背景"，待答面板与紧贴其下的答题区是前景 —— 判据只看位置，不加排除表。
	if askAt >= 0 {
		for i := range blocks {
			if i == askAt || i == askAt+1 {
				continue
			}
			blocks[i] = m.dimBehindAsk(blocks[i])
		}
	}

	statusBar := m.cachedStatusBar
	if !m.statusBarValid {
		statusBar = m.renderAirlineStatusBar()
	}

	// 视口文本与 blocks 都不以换行结尾，"空行"因此来自 "\n\n"；computeFooterHeight 按 空行/blocks/空行/状态栏 四段算。
	b.WriteString("\n\n")
	b.WriteString(strings.Join(blocks, "\n"))
	b.WriteString("\n\n")
	b.WriteString(m.dimBehindAsk(statusBar))

	return tea.View{AltScreen: true, Content: b.String()}
}

// joinColumns 按行把若干列左右拼接：每列都已由自己的渲染器补齐到列宽（见 TestViewportViewPadsEveryLine），
// 再套一次 Width() 会把铺满列宽的行再折一道。比最长列短的列，缺的行留空。
func joinColumns(columns ...string) string {
	split := make([][]string, 0, len(columns))
	rows := 0
	for _, col := range columns {
		if col == "" {
			continue
		}
		lines := strings.Split(col, "\n")
		split = append(split, lines)
		rows = max(rows, len(lines))
	}
	joined := make([]string, rows)
	for _, lines := range split {
		for i, line := range lines {
			joined[i] += line
		}
	}
	return strings.Join(joined, "\n")
}

// renderSkillSuggestions 渲染斜杠补全面板（分组版）：内置命令在前、技能在后，空组连组头一起不渲染；
// 行数 = 组头数 + 条目数 + 1，组头数走 m.skillSuggestionHeaderCount()（editorBlockHeight 同源）。
func (m *model) renderSkillSuggestions() string {
	if !m.skillAutoComplete || len(m.skillSuggestions) == 0 {
		return ""
	}

	groups := skillCompletionGroups(m.skillSuggestions)
	band := m.completionBandWidth()

	lines := make([]string, 0, len(m.skillSuggestions)+len(groups)+1)
	for _, group := range groups {
		lines = append(lines, completionGroupHeader(group.kind, band))
		nameCol := completionGroupNameCol(group.rows, band)
		for _, row := range group.rows {
			lines = append(lines, completionItemRow(row, nameCol, band, row.index == m.skillSuggestionIdx))
		}
	}
	lines = append(lines, completionHintBar(band))

	return strings.Join(lines, "\n")
}

// renderKeywordSuggestions 渲染关键词补全行（单行，横向排布）。
func (m *model) renderKeywordSuggestions() string {
	if !m.keywordAutoComplete || len(m.keywordSuggestions) == 0 {
		return ""
	}
	parts := make([]string, 0, len(m.keywordSuggestions))
	for i, suggestion := range m.keywordSuggestions {
		if i == m.keywordSuggestionIdx {
			parts = append(parts, m.keywordHighlightStyle.Render(suggestion))
		} else {
			parts = append(parts, m.keywordSuggestionStyle.Render(suggestion))
		}
	}
	return strings.Join(parts, "  ")
}

func (m *model) renderTimelinePanel(width int) string {
	hasRunning := false
	for _, e := range m.timelineEntries {
		if e.Status == ToolStatusRunning {
			hasRunning = true
			break
		}
	}

	var lastID string
	if len(m.timelineEntries) > 0 {
		lastID = m.timelineEntries[len(m.timelineEntries)-1].ID
	}
	key := fmt.Sprintf("%d|%s|%d", len(m.timelineEntries), lastID, width)

	if !hasRunning && key == m.timelineCacheKey && m.timelineCache != "" {
		return m.timelineCache
	}

	// 进度动画已由底部 airline 的 spinner 段表达，此折叠浮层不再重复渲染（与 dashboard 面板一致）。
	// 窄屏浮层只留一条最近活动（RenderTimelineNarrow）：它的每一行都是从正文里扣出来的，
	// 宽屏侧栏那 3 条 + 2 行脊柱的形态在这里太贵。宽屏走 tui_dashboard.go 的 RenderTimeline。
	content := RenderTimelineNarrow(m.timelineEntries, true, width-4, nil)
	if content == "" {
		return ""
	}

	lines := strings.Split(content, "\n")
	if len(lines) > 1 {
		content = strings.Join(lines[1:], "\n")
	} else {
		return ""
	}

	hint := timelineHintStyle.Render(" ctrl+l " + langManager.GetText("TimelineDetailHint") + " ")

	panelContent := content + "\n" + hint

	panelWidth := width - 2
	if panelWidth < 30 {
		panelWidth = 30
	}
	rendered := timelinePanelStyle.Width(panelWidth).Render(panelContent)

	m.timelineCache = rendered
	m.timelineCacheKey = key
	return m.timelineCache
}

func (m *model) renderAirlineStatusBar() string {
	width := m.termWidth
	if width <= 0 {
		width = 80
	}

	modeSeg, modeBg := m.airlineModeSegment()

	leftPart := modeSeg + makeRightSep(modeBg, airlineColorInfoBg)
	rightSegs := m.airlineRightSegments()

	// 右段组放不下时从组头逐个丢弃（丢低优先级的搜索/滚动信息，保留模型名与 spinner）。
	rightPart, rightW := renderAirlineRight(width-lipgloss.Width(leftPart)-2, rightSegs)

	endSep := ""
	if rightPart == "" {
		endSep = makeRightSepToEnd(airlineColorInfoBg)
	}
	fillerW := width - lipgloss.Width(leftPart) - rightW - lipgloss.Width(endSep)
	if fillerW < 0 {
		fillerW = 0
	}
	// 中段是纯色填充带：底部栏不写快捷键说明（挂在 tab 行与面板底边框上），这里只留模式与运行时信息。
	fillerPart := airlineFillerStyle.Width(fillerW).Render("")

	return leftPart + fillerPart + endSep + rightPart
}

// airlineModeSegment 返回状态栏最左的模式段与背景色：commandMode 是 vim 的 NORMAL，能打字时是 INSERT。
func (m *model) airlineModeSegment() (string, color.Color) {
	chip := func(bg, fg color.Color) lipgloss.Style {
		return lipgloss.NewStyle().Background(bg).Foreground(fg).Bold(true).Padding(0, 1)
	}

	switch {
	case m.commandMode:
		return chip(airlineColorNormalBg, airlineColorNormalFg).Render("NORMAL"),
			airlineColorNormalBg

	case m.taskCancelled:
		return chip(airlineColorCancelBg, airlineColorCancelFg).Render("● CANCELLED"),
			airlineColorCancelBg

	case m.taskRunning:
		// padding 必须加在渐变外层：ApplyBoldForegroundGrad 逐字着色，带 Padding 的样式会让每个字符各自缩进。
		grad := common.ApplyBoldForegroundGrad(
			lipgloss.NewStyle().Background(airlineColorRunBg),
			"● RUN",
			common.DefaultGradFrom,
			common.DefaultGradTo,
		)
		return lipgloss.NewStyle().Background(airlineColorRunBg).Padding(0, 1).Render(grad),
			airlineColorRunBg

	default:
		return chip(airlineColorInsertBg, airlineColorInsertFg).Render("INSERT"),
			airlineColorInsertBg
	}
}

// airlineSegment 是状态栏右对齐组里的一个色块。
type airlineSegment struct {
	bg, fg color.Color
	bold   bool
	text   string
}

func (s airlineSegment) render() string {
	st := lipgloss.NewStyle().Background(s.bg).Foreground(s.fg).Padding(0, 1)
	if s.bold {
		st = st.Bold(true)
	}
	return st.Render(s.text)
}

// airlineRightSegments 按优先级从低到高收集右段（放不下时从头部丢弃）：搜索命中 → 滚动位置 → 路由模式 → 模型 → 当前 agent → spinner。
func (m *model) airlineRightSegments() []airlineSegment {
	var segs []airlineSegment

	if label := m.searchLabel(); label != "" {
		segs = append(segs, airlineSegment{
			bg: airlineColorSearchBg, fg: airlineColorSearchFg, bold: true, text: label,
		})
	}

	if ruler := m.viewportRuler(); ruler != "" {
		segs = append(segs, airlineSegment{
			bg: airlineColorInfoAltBg, fg: airlineColorInfoAltFg, text: ruler,
		})
	}

	if m.autoRouting {
		segs = append(segs, airlineSegment{
			bg: airlineColorRunBg, fg: airlineColorRunFg, bold: true,
			text: "⚡ AUTO",
		})
	}

	if model := m.airlineModelLabel(); model != "" {
		segs = append(segs, airlineSegment{
			bg: airlineColorAccentBg, fg: airlineColorAccentFg, text: model,
		})
	}

	if m.taskRunning {
		if m.currentAgent != "" {
			segs = append(segs, airlineSegment{
				bg: airlineColorInfoAltBg, fg: airlineColorInfoAltFg, text: m.currentAgent,
			})
		}
		// 任务已跑多久。只在这一段里出现：空闲态显示它既没信息量又占宽度，
		// 而"卡住了吗"正是运行时唯一想知道的事。
		if elapsed := m.latency.elapsed(time.Now()); elapsed >= time.Second {
			segs = append(segs, airlineSegment{
				bg: airlineColorInfoBg, fg: airlineColorInfoFg, text: formatTimelineDuration(elapsed),
			})
		}
		// 已投递、还没看到注入回执的 steering（postSteer +1 / steer_injected -1）：
		// 它是运行期唯一能回答"我说的话生效了没有"的地方，排在 spinner 之前、耗时之后。
		if n := m.pendingSteerCount; n > 0 {
			segs = append(segs, airlineSegment{
				bg: airlineColorRunBg, fg: airlineColorRunFg, bold: true,
				text: fmt.Sprintf("⇢ STEER %d", n),
			})
		}
		// 暂停时 spinner 是假的"还在干活"：换成暂停标记并区分"正在停"与"已停住"（在飞的工具最长要等 defaultToolTimeout(180s) 才到 step 边界）。
		if label := m.airlinePauseLabel(); label != "" {
			segs = append(segs, airlineSegment{
				bg: airlineColorRunBg, fg: airlineColorRunFg, bold: true, text: label,
			})
		} else {
			segs = append(segs, airlineSegment{
				bg: airlineColorInfoBg, fg: airlineColorInfoFg, text: m.anim.Render(),
			})
		}
	}

	return segs
}

// airlinePauseLabel 只在闸门按下时给文案；未暂停返回空串（该段整条不出现）。
func (m *model) airlinePauseLabel() string {
	gate := m.currentTask.Gate()
	if gate == nil || !gate.Paused() {
		return ""
	}
	if gate.Blocked() {
		return "⏸ PAUSED"
	}
	return "⏸ PAUSING"
}

// viewportRuler 是 vim ruler 式的滚动位置指示：贴边时直接说 TOP/BOT，避免内容不足一屏时恒为 0% 的误导。
func (m *model) viewportRuler() string {
	total := m.bodyTotalLines()
	if total == 0 {
		return ""
	}
	switch {
	case m.bodyAtTop():
		return "TOP"
	case m.bodyAtBottom():
		return "BOT"
	default:
		return fmt.Sprintf("%d%%", int(m.bodyScrollPercent()*100))
	}
}

func (m *model) airlineModelLabel() string {
	switch {
	case m.currentProvider != "" && m.currentModel != "":
		return m.currentProvider + "/" + m.currentModel
	case m.currentModel != "":
		return m.currentModel
	default:
		return m.currentProvider
	}
}

// renderAirlineRight 渲染右对齐 segment 组（含 ◀ 衔接符），从组头丢弃放不下的项；全部放不下时返回 ("", 0)。
func renderAirlineRight(maxWidth int, segs []airlineSegment) (string, int) {
	for len(segs) > 0 {
		w := airlineRightWidth(segs)
		if w <= maxWidth {
			return buildAirlineRight(segs), w
		}
		segs = segs[1:]
	}
	return "", 0
}

func airlineRightWidth(segs []airlineSegment) int {
	total := 1 // 与填充区衔接的 ◀
	for i, s := range segs {
		total += lipgloss.Width(s.render())
		if i < len(segs)-1 {
			total++ // 段与段之间的 ◀
		}
	}
	return total
}

func buildAirlineRight(segs []airlineSegment) string {
	var b strings.Builder
	b.WriteString(makeLeftSep(airlineColorInfoBg, segs[0].bg))
	for i, s := range segs {
		b.WriteString(s.render())
		if i < len(segs)-1 {
			b.WriteString(makeLeftSep(s.bg, segs[i+1].bg))
		}
	}
	return b.String()
}

// renderWelcomePanel 是 transcript 顶部的固定头部（banner + tagline + cwd），按 key 缓存（不缓存就要把
// banner 的逐字渐变与面板排版重算一遍）。
func (m *model) renderWelcomePanel() string {
	empty := len(m.logEntries) == 0

	// 已有日志时 key 只看字段宽度与 cwd；空白启动屏还要行高（垂直居中）与最近会话指纹
	// （回到空态时宽/高/cwd 没变但右卡该换新列表）。行高不在头部分支算：computeFooterHeight 会走 token 面板与 langManager。
	key := fmt.Sprintf("header|%d|%s", m.computeFieldWidth(), m.projectDir)
	if empty {
		width, height := m.startupScreenSize()
		key = fmt.Sprintf("startup|%d|%d|%s|%s", width, height, m.projectDir, m.startupRecentsFingerprint())
	}
	if m.welcomeCacheKey == key {
		return m.welcomeCache
	}

	out := m.renderWelcomePanelLayout()
	if empty {
		width, height := m.startupScreenSize()
		out = m.renderCenteredStartupScreen(width, height)
	}
	m.welcomeCacheKey, m.welcomeCache = key, out
	return out
}

// startupScreenSize 是空白启动屏的画布：宽度兜底 80 列，行高至少 8 行才放得下 banner。
// 行高必须与 computeBodyLayout 同源：少减 tabBarHeight 会让启动屏比 viewport 高一行，空会话也"溢出"出滚动条列（每行满宽，被逐行折行）。
func (m *model) startupScreenSize() (width, height int) {
	width = m.termWidth
	if width <= 0 {
		width = 80
	}
	height = m.termHeight - m.computeFooterHeight() - tabBarHeight
	if height < 8 {
		height = 8
	}
	return width, height
}

func (m *model) renderWelcomePanelLayout() string {
	// cwd 的 ~ 缩写与启动屏共用一份（startupDisplayPath），避免两处各写一遍后漂移。
	cwdLine := welcomeSubStyle.Render(startupDisplayPath(m.projectDir))

	banner := renderBanner()
	var left strings.Builder
	left.WriteString(banner)
	left.WriteString("\n\n")

	leftContent := left.String()

	var right strings.Builder
	tagline := common.ApplyGrad("─── A Repository-Aware, Self-Evolving Agent")
	right.WriteString(tagline)
	right.WriteString("\n")

	panelWidth := m.computeFieldWidth() + 4
	innerWidth := panelWidth - 4
	leftWidth := max(lipgloss.Width(banner), 38)
	narrowThreshold := max(65, leftWidth+23)
	if innerWidth < narrowThreshold {
		boxInner := leftContent + "\n\n" + welcomeDimStyle.Render(strings.Repeat("─", 38)) + "\n\n" + right.String()
		boxInner += "\n\n" + cwdLine
		return welcomePanelStyle.Width(innerWidth).Render(boxInner)
	}
	rightWidth := innerWidth - leftWidth - 3
	if rightWidth < 20 {
		rightWidth = 20
	}

	separator := welcomeDimStyle.Render(" │ ")

	leftStyled := lipgloss.NewStyle().Width(leftWidth).Render(leftContent)
	rightStyled := lipgloss.NewStyle().Width(rightWidth).Render(right.String())

	inner := lipgloss.JoinHorizontal(lipgloss.Top, leftStyled, separator, rightStyled)
	inner += "\n\n" + cwdLine
	return welcomePanelStyle.Width(innerWidth).Render(inner)
}

// bannerASCIILines 是 banner 的唯一数据源：渐变版给正常宽度，未上色版给窄终端（避免截在 ANSI 序列中间）。
func bannerASCIILines() []string {
	return []string{
		"██  ██   ▄████▄  ▄▄▄▄ ▄▄▄▄▄ ▄▄  ▄▄ ▄▄▄▄▄▄",
		" ▀██▀    ██▄▄██ ██ ▄▄ ██▄▄  ███▄██   ██",
		"  ██     ██  ██ ▀███▀ ██▄▄▄ ██ ▀██   ██",
	}
}

func renderBanner() string {
	gradFrom := common.DefaultGradFrom
	gradTo := common.DefaultGradTo

	var rendered []string
	for _, line := range bannerASCIILines() {
		gradLine := common.ApplyBoldForegroundGrad(
			lipgloss.NewStyle(),
			line,
			gradFrom,
			gradTo,
		)
		rendered = append(rendered, gradLine)
	}
	return bannerPadStyle.Render(lipgloss.JoinVertical(lipgloss.Left, rendered...))
}
