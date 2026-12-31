package components

import (
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"yagent/internal/tui/common"
)

// 目标分组标签，由调用方按语义填写，对话框统一大写展示。
const (
	TargetGroupGlobal   = "global"
	TargetGroupAgents   = "agents"
	TargetGroupTools    = "tools"
	TargetGroupSettings = "settings"
)

// ConfigEntry 是目标选择器中的一行：global / 某个 agent / 某个 tool，
// 连同它当前生效的 provider、模型与上下文窗口。
type ConfigEntry struct {
	Target   string // "global"、agent 名（如 "director"）或 tool 名（如 "deepthinking"/"design"）
	Group    string // 分组标签，见 TargetGroup*；相邻同组条目只渲染一次组标题
	Provider string // 当前生效的 provider，"" = 未能解析
	Model    string // 当前生效的模型名
	Context  int    // 上下文窗口（token），0 = 未知
}

// AgentSelectDialog 是"给哪个目标换模型"的选择列表：按分组展示各目标当前生效的
// provider/model/context，↑/↓（或 j/k）移动，数字键 1-9 直选，Enter 确认，Esc 取消。
// 条目与组标题超出可用高度时按游标滚动并显示被裁剪的行数。
type AgentSelectDialog struct {
	entries  []ConfigEntry
	cursor   int
	width    int
	height   int
	Selected string // 确认后为 entries[cursor].Target；取消时为 ""
}

const (
	// targetHeader 目标列的表头，同时作为该列的最小宽度。
	targetHeader = "TARGET"
	// providerHeader 与 modelHeader 分别是 provider / model 列的表头与最小宽度。
	providerHeader = "PROVIDER"
	modelHeader    = "MODEL"

	// agentSelectTitle 对话框标题（测试与 View 用同一份文案）。
	agentSelectTitle = "Select Target to Change Model"
	// agentSelectMaxWidth 面板宽度上限。比通用的 dialogMaxWidth=88 更舒展：
	// 游标 + 序号 + 四列要放得下更长的 model 名，宽终端不该把名字切成两半。
	agentSelectMaxWidth = 110
	// dialogFrameRows 对话框边框与内边距占的行数：RoundedBorder 上下各 1 +
	// DialogBorderStyle 的 Padding(1,2) 上下各 1。列表行数预算必须扣掉它。
	dialogFrameRows = 4
	// agentColumnMinWidth provider / model 两列的最小宽度，与 common.AllocateColumns
	// 的下限取同一值（再窄两列就分不出彼此）。
	agentColumnMinWidth = 6
)

// NewAgentSelectDialog 创建选择器，游标落在首行（global）。
func NewAgentSelectDialog(entries []ConfigEntry) *AgentSelectDialog {
	return &AgentSelectDialog{entries: entries}
}

// ID returns the unique identifier for this dialog.
func (d *AgentSelectDialog) ID() string { return "agent_select_dialog" }

// Type returns the dialog type.
func (d *AgentSelectDialog) Type() DialogType { return DialogModal }

// Init initializes the component. No setup needed.
func (d *AgentSelectDialog) Init() tea.Cmd { return nil }

// Update processes incoming messages and returns the updated component.
func (d *AgentSelectDialog) Update(msg tea.Msg) (Component, tea.Cmd) {
	keyMsg, ok := msg.(tea.KeyMsg)
	if !ok {
		return d, nil
	}

	switch key := keyMsg.String(); key {
	case "up", "k", "ctrl+p":
		d.move(-1)
	case "down", "j", "ctrl+n":
		d.move(1)
	case "pgup", "ctrl+u":
		d.move(-d.pageStep())
	case "pgdown", "ctrl+d":
		d.move(d.pageStep())
	case "home", "g":
		d.cursor = 0
	case "end", "G":
		d.cursor = len(d.entries) - 1
	case "enter", " ":
		d.confirm()
	case "esc", "q", "Q":
		d.Selected = "" // cancelled
	case "ctrl+c":
		return d, tea.Quit
	default:
		d.selectByDigit(key)
	}
	d.cursor = max(min(d.cursor, len(d.entries)-1), 0)
	return d, nil
}

// move 按 delta 移动游标，首尾相接。组标题不可聚焦，故直接按条目下标移动。
func (d *AgentSelectDialog) move(delta int) {
	n := len(d.entries)
	if n == 0 || delta == 0 {
		return
	}
	d.cursor = ((d.cursor+delta)%n + n) % n
}

// pageStep 翻页步长，取可见行数的一半。
func (d *AgentSelectDialog) pageStep() int {
	rows, _ := listBudgetFill(d.chromeRows(), d.height, len(d.buildRows()))
	return max(rows/2, 1)
}

// confirm 确认当前游标处的目标。
func (d *AgentSelectDialog) confirm() {
	if d.cursor >= 0 && d.cursor < len(d.entries) {
		d.Selected = d.entries[d.cursor].Target
	}
}

// selectByDigit 处理数字键直选：按键数字与条目序号一致（仅前 9 项）。
func (d *AgentSelectDialog) selectByDigit(key string) {
	if len(key) != 1 || key[0] < '1' || key[0] > '9' {
		return
	}
	idx := int(key[0] - '1')
	if idx >= len(d.entries) || idx >= dialogQuickKeys {
		return
	}
	d.cursor = idx
	d.Selected = d.entries[idx].Target
}

// View renders the dialog with the shared list-dialog layout.
func (d *AgentSelectDialog) View() string {
	if d.width < 40 || d.height < 5 || len(d.entries) == 0 {
		return ""
	}

	c := common.DarkModeColors()
	borderStyle := common.DialogBorderStyle(c)
	titleStyle := common.SectionHeaderStyle(c)

	dialogWidth, innerWidth := agentDialogWidths(d.width)
	cols := agentColumnWidths(d.entries, innerWidth)

	// ── 固定块（chrome）与列表预算 ──
	// 固定行数不写成常量：由 top/bottom 两块的**渲染后高度**推导（见 chromeRows），
	// 往版式里加一行（例如表头下的分隔线）预算会自动跟着长，不会静默把列表顶出终端。
	top, bottom := d.fixedBlocks(titleStyle, cols, innerWidth, c)
	chrome := dialogFrameRows + blockHeight(top) + blockHeight(bottom)
	if d.height < chrome+1 {
		return "" // 连一行条目都放不下：宁可不渲染，也不越过终端高度
	}

	// ── 行序列与滚动窗口 ──
	// 组标题与条目同处一个序列里参与行数预算，否则标题行会把对话框顶出终端。
	// 预算不设行数上限（listBudgetFill）：终端够高就全部展示，设置项再多也不用滚。
	allRows := d.buildRows()
	rows, showMore := listBudgetFill(chrome, d.height, len(allRows))
	start, end := windowRange(len(allRows), d.focusRow(allRows), rows)
	// 窗口末尾若只剩一个分组标题（它下面的条目还在窗口外），把它一并收掉：
	// 孤零零的组标题既看不出下面有什么，又白占一行。
	for end > start+1 && allRows[end-1].header != "" {
		end--
	}

	// ── 列表 ──
	lines := make([]string, 0, rows+2)
	for _, r := range allRows[start:end] {
		if r.header != "" {
			lines = append(lines, groupHeaderLine(r.header, innerWidth, c))
			continue
		}
		lines = append(lines, d.renderRow(r.entry, cols, c))
	}
	if showMore && start > 0 {
		lines = append(lines, moreLine(start, true, innerWidth, c))
	}
	if showMore && end < len(allRows) {
		lines = append(lines, moreLine(len(allRows)-end, false, innerWidth, c))
	}

	dialogContent := lipgloss.JoinVertical(lipgloss.Left,
		strings.Join(top, "\n"),
		strings.Join(lines, "\n"),
		strings.Join(bottom, "\n"),
	)

	dialog := borderStyle.Width(dialogWidth).Render(dialogContent)

	return lipgloss.Place(d.width, d.height, lipgloss.Center, lipgloss.Center, dialog)
}

// agentDialogWidths 由终端宽度推出面板宽度与内容宽度。
// 与 dialogWidths 同一套推导（common.PanelWidths，不能有第二份），只是宽度上限
// 放宽到 agentSelectMaxWidth：四列 + 游标 + 序号在 88 格下会把 model 名切掉。
func agentDialogWidths(termWidth int) (dialogWidth, innerWidth int) {
	return common.PanelWidths(agentSelectMaxWidth, 30, termWidth)
}

// agentColumns 是游标 / 序号 + 四列右侧的宽度。列宽用全部条目（而非仅可见条目）
// 计算，滚动时列不会跳动。
type agentColumns struct {
	idx    int // 序号列：只有 1-9 可数字直选，故恒为 1 格
	target int
	prov   int
	model  int
	ctx    int
}

// rowWidth 是内容行的固定开销：游标 2 + 序号 + 空格 + 三处列间距 (2+2+1) + context。
func (cols agentColumns) rowWidth() int {
	return 2 + cols.idx + 1 + 2 + 2 + 1 + cols.ctx
}

// agentColumnWidths 计算各列宽度。
//
// 分配取向：MODEL 是用户认目标的主要线索，先按自然宽度拿满；PROVIDER 吃余量
// （名字长时截断，ellipsize 保首尾仍可辨）；TARGET 上限取可用宽度的四分之一 ——
// 目标名都很短（global / director / deepthinking），多占的宽度是从 model 那儿偷的。
func agentColumnWidths(entries []ConfigEntry, innerWidth int) agentColumns {
	cols := agentColumns{
		idx:    1,
		ctx:    lipgloss.Width(contextHeader),
		target: lipgloss.Width(targetHeader),
	}
	provNatural, modelNatural := lipgloss.Width(providerHeader), lipgloss.Width(modelHeader)
	for _, e := range entries {
		cols.ctx = max(cols.ctx, lipgloss.Width(contextLabel(e.Context)))
		cols.target = max(cols.target, lipgloss.Width(e.Target))
		provNatural = max(provNatural, lipgloss.Width(unsetLabel(e.Provider)))
		modelNatural = max(modelNatural, lipgloss.Width(unsetLabel(e.Model)))
	}

	flex := max(innerWidth-cols.rowWidth(), 2)
	cols.target = min(cols.target, max(flex/4, 1))
	rest := max(flex-cols.target, 2)

	// MODEL 先要空间，但给 PROVIDER 留至少 agentColumnMinWidth 格。
	cols.model = min(modelNatural, max(rest-agentColumnMinWidth, 1))
	cols.prov = rest - cols.model
	if cols.prov < agentColumnMinWidth {
		if rest >= 2*agentColumnMinWidth {
			cols.prov = agentColumnMinWidth
		} else {
			cols.prov = max(rest/2, 1) // 太窄：两列平分，与 common.AllocateColumns 的退化一致
		}
		cols.model = max(rest-cols.prov, 1)
	}
	return cols
}

// fixedBlocks 返回列表中**上方**与**下方**的固定行（各一行一个元素，顺序即渲染顺序）。
// View 与 chromeRows 都走这里，固定行数只有一份来源。
func (d *AgentSelectDialog) fixedBlocks(
	titleStyle lipgloss.Style, cols agentColumns, innerWidth int, c common.ColorTokens,
) (top, bottom []string) {
	top = []string{
		titleStyle.Render(agentSelectTitle),
		"",
		columnsHeader(cols, c),
		ruleLine(innerWidth, c), // 表头与内容之间的淡色分隔线
	}
	bottom = []string{
		"",
		dialogHint(innerWidth, len(d.entries) > 1),
	}
	return top, bottom
}

// chromeRows 返回除列表外的固定行数：边框 + 内边距 + 上方块 + 下方块。
// 与 View 用同一套 fixedBlocks 拼装，两边不会漂移。
func (d *AgentSelectDialog) chromeRows() int {
	c := common.DarkModeColors()
	_, innerWidth := agentDialogWidths(d.width)
	cols := agentColumnWidths(d.entries, innerWidth)
	top, bottom := d.fixedBlocks(common.SectionHeaderStyle(c), cols, innerWidth, c)
	return dialogFrameRows + blockHeight(top) + blockHeight(bottom)
}

// blockHeight 返回若干行拼起来的渲染高度。
// 空块算 0 行（lipgloss.Height 会把空串算成 1 行，直接用会把预算多扣一行）。
func blockHeight(rows []string) int {
	if len(rows) == 0 {
		return 0
	}
	return lipgloss.Height(strings.Join(rows, "\n"))
}

// columnsHeader 渲染表头：游标/序号留白 + 四列列名，与内容行共用同一套列宽与间距。
func columnsHeader(cols agentColumns, c common.ColorTokens) string {
	style := lipgloss.NewStyle().Foreground(c.TextMuted)
	return strings.Repeat(" ", 2+cols.idx+1) +
		style.Render(ellipsize(targetHeader, cols.target)) + "  " +
		style.Render(ellipsize(providerHeader, cols.prov)) + "  " +
		style.Render(ellipsize(modelHeader, cols.model)) + " " +
		style.Render(padLeft(contextHeader, cols.ctx))
}

// ruleLine 渲染拉满内容宽度的淡色分隔线（表头之下）。
func ruleLine(innerWidth int, c common.ColorTokens) string {
	return lipgloss.NewStyle().Foreground(c.Border).Render(strings.Repeat("─", max(innerWidth, 1)))
}

// agentRow 是列表中的一行：分组标题，或一个条目。
type agentRow struct {
	header string // 非空表示分组标题行，此时 entry 无意义
	entry  int    // header 为空时为 d.entries 的下标
}

// buildRows 把条目按 Group 变化切分成"组标题 + 条目"的扁平行序列。
// 组标题与条目同处一个序列，才能一起参与行数预算与滚动窗口计算。
func (d *AgentSelectDialog) buildRows() []agentRow {
	rows := make([]agentRow, 0, len(d.entries)+3)
	for i, e := range d.entries {
		if (i == 0 || d.entries[i-1].Group != e.Group) && e.Group != "" {
			rows = append(rows, agentRow{header: e.Group})
		}
		rows = append(rows, agentRow{entry: i})
	}
	return rows
}

// focusRow 返回游标条目在行序列中的位置，用于滚动时让它保持可见。
func (d *AgentSelectDialog) focusRow(rows []agentRow) int {
	for i, r := range rows {
		if r.header == "" && r.entry == d.cursor {
			return i
		}
	}
	return 0
}

// renderRow 渲染单行：游标 + 序号 + 目标 + provider + model + context。
//
// 焦点行整行铺 SurfaceHover 底色并整体加粗（还有 ▶ 游标），不再只是换个前景色 ——
// 长列表里"当前选中哪一行"必须一眼可见。底色落在**每一段**上：lipgloss 里外层底色
// 会被内层样式的 reset 打断，指望包一层是行不通的。
func (d *AgentSelectDialog) renderRow(index int, cols agentColumns, c common.ColorTokens) string {
	e := d.entries[index]
	focused := index == d.cursor

	// pad 承载整行底色；非焦点行留空样式（跟随对话框 Surface）。
	pad := lipgloss.NewStyle()
	if focused {
		pad = pad.Background(c.SurfaceHover)
	}
	marker, markerStyle := "  ", pad
	targetColor, detailColor, ctxColor := c.TextSecondary, c.TextMuted, c.TextMuted
	if focused {
		marker = "▶ "
		markerStyle = common.CursorIndicatorStyle(c).Background(c.SurfaceHover)
		targetColor, detailColor, ctxColor = c.TextPrimary, c.TextSecondary, c.PrimaryBright
	}

	return markerStyle.Render(marker) +
		pad.Foreground(c.TextMuted).Render(padLeft(quickKeyLabel(index), cols.idx)) + pad.Render(" ") +
		pad.Foreground(targetColor).Bold(focused).Render(ellipsize(e.Target, cols.target)) + pad.Render("  ") +
		pad.Foreground(detailColor).Render(ellipsize(unsetLabel(e.Provider), cols.prov)) + pad.Render("  ") +
		pad.Foreground(detailColor).Render(ellipsize(unsetLabel(e.Model), cols.model)) + pad.Render(" ") +
		pad.Foreground(ctxColor).Render(padLeft(contextLabel(e.Context), cols.ctx))
}

// quickKeyLabel 返回序号列文本：只有 1-9 可数字直选（与 selectByDigit 的
// dialogQuickKeys 同一边界），更靠后的条目留白 —— 显示 "12" 却没有那个按键
// 只会让人以为按得动。
func quickKeyLabel(index int) string {
	if index < 0 || index >= dialogQuickKeys {
		return ""
	}
	return strconv.Itoa(index + 1)
}

// groupHeaderLine 渲染分组标题：整行淡底色条 + 左侧色条 + 大写组名 + 填满分隔线。
//
// 底色铺满内容宽度（而不是只在文字下），分组行与内容行之间就有了明确的视觉断层，
// 却一行都不多占 —— 行数预算紧张时不用为了"呼吸感"浪费空行。
// 从内容区左边缘起排（不缩进到 TARGET 列），否则会被读成该列的一个取值。
func groupHeaderLine(label string, innerWidth int, c common.ColorTokens) string {
	text := "▌ " + strings.ToUpper(label)
	if rule := innerWidth - lipgloss.Width(text) - 1; rule > 0 {
		text += " " + strings.Repeat("─", rule)
	}
	style := lipgloss.NewStyle().
		Foreground(c.Primary).
		Background(c.SurfaceRaised).
		Bold(true)
	// ellipsize 负责补齐到内容宽（底色跟着铺满）与极端窄宽下的截断。
	return style.Render(ellipsize(text, innerWidth))
}

// unsetLabel 把未解析出的 provider/model 显示为占位符，保证列不塌成空白。
func unsetLabel(s string) string {
	if s == "" || s == "unknown" {
		return "-"
	}
	return s
}

// IsFocused reports whether this dialog has keyboard focus.
func (d *AgentSelectDialog) IsFocused() bool { return true }

// Focus sets the component as focused.
func (d *AgentSelectDialog) Focus() tea.Cmd { return nil }

// Blur removes focus from this component.
func (d *AgentSelectDialog) Blur() {}

// SetBounds sets the component's dimensions.
func (d *AgentSelectDialog) SetBounds(w, h int) { d.width = w; d.height = h }

// Bounds returns the component's current width and height.
func (d *AgentSelectDialog) Bounds() (int, int) { return d.width, d.height }

// IsVisible reports whether this component is currently visible.
func (d *AgentSelectDialog) IsVisible() bool { return true }

// SetVisible sets the visibility of this component.
func (d *AgentSelectDialog) SetVisible(bool) {}
