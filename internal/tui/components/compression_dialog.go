package components

import (
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"yagent/internal/tui/common"
)

// CompressionField 是压缩对话框里的一行（键名 / 空框占位 / 焦点行说明）。
type CompressionField struct {
	Key         string // 写回 config.toml [compression] 的键名，同时是界面标签
	Placeholder string // 未设时输入框里的灰色占位（代码默认值）
	Hint        string // 该行聚焦时的说明：空框到底等于什么
}

// CompressionInfo 是压缩对话框的只读初值快照（由 tui 层从**原始 TOML** 读出：
// validate 会把未写的 tool_result_keep_tokens 回填成 200，读校验后的结构体分不出
// "用户写了 200" 与 "没写"）。<=0 一律按"未设"处理，显示成空框而不是 0。
type CompressionInfo struct {
	Fields     []CompressionField // 顺序即行序（阈值在前，keep tokens 在后）
	Threshold  int                // 当前 [compression] context_compression_threshold
	KeepTokens int                // 当前 [compression] tool_result_keep_tokens
}

// CompressionDialog 让用户在两个 [compression] 数值旋钮之间切换并输入。
// j/k ↑/↓ tab 换行，数字填值，Enter 保存到 config.toml（压缩选项是装配期读取的，
// 没有"仅运行时"这一档，所以保存即下次启动生效），Esc 取消。
type CompressionDialog struct {
	info   CompressionInfo
	inputs []textarea.Model
	cursor int
	width  int
	height int

	// Saved 为真表示用户按了 Enter：Threshold / KeepTokens 是填写结果（<=0 = 删键取默认）。
	Saved      bool
	Threshold  int
	KeepTokens int
}

// NewCompressionDialog 创建对话框：两行输入框按现状预填（<=0 = 空框），焦点落在第一行。
func NewCompressionDialog(info CompressionInfo) *CompressionDialog {
	d := &CompressionDialog{info: info}
	d.ensureInputs()
	d.loadValues()
	return d
}

func (d *CompressionDialog) ID() string         { return "compression_dialog" }
func (d *CompressionDialog) Type() DialogType   { return DialogModal }
func (d *CompressionDialog) Init() tea.Cmd      { return nil }
func (d *CompressionDialog) IsFocused() bool    { return true }
func (d *CompressionDialog) Focus() tea.Cmd     { return nil }
func (d *CompressionDialog) Blur()              {}
func (d *CompressionDialog) IsVisible() bool    { return true }
func (d *CompressionDialog) SetVisible(bool)    {}
func (d *CompressionDialog) Bounds() (int, int) { return d.width, d.height }
func (d *CompressionDialog) SetBounds(w, h int) { d.width = w; d.height = h }

// fields 兜底：即便调用方没给 Fields 也固定两行，避免 View/Update 取下标越界。
func (d *CompressionDialog) fields() []CompressionField {
	if len(d.info.Fields) > 0 {
		return d.info.Fields
	}
	return []CompressionField{
		{Key: "context_compression_threshold"},
		{Key: "tool_result_keep_tokens"},
	}
}

func (d *CompressionDialog) ensureInputs() {
	n := len(d.fields())
	if len(d.inputs) == n {
		return
	}
	d.inputs = make([]textarea.Model, n)
	for i, f := range d.fields() {
		ta := textarea.New()
		ta.ShowLineNumbers = false
		ta.SetHeight(1)
		ta.SetWidth(d.fieldWidth())
		ta.CharLimit = 16 // 正整数上限远小于这个位数，只是防止无限输入
		ta.SetVirtualCursor(true)
		ta.Placeholder = f.Placeholder
		d.inputs[i] = ta
	}
	if d.cursor >= 0 && d.cursor < len(d.inputs) {
		d.inputs[d.cursor].Focus()
	}
}

// loadValues 把现状填进输入框：<=0 留空（留空 = 删键 = 取代码默认），不显示 0。
func (d *CompressionDialog) loadValues() {
	d.ensureInputs()
	values := []int{d.info.Threshold, d.info.KeepTokens}
	for i := range d.inputs {
		v := 0
		if i < len(values) {
			v = values[i]
		}
		d.inputs[i].SetValue(posIntString(v))
		d.inputs[i].Blur()
	}
	if d.cursor >= 0 && d.cursor < len(d.inputs) {
		d.inputs[d.cursor].Focus()
	}
}

// posIntString 把 <=0 渲染成空串：文件里"没写"与"写了 0"同义，界面上不能显示 0
// （那会承诺一次永远不会发生的写入）。
func posIntString(n int) string {
	if n <= 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// atoiOrZero 收回输入：空或非数字 = 0 = 删键取默认。
func atoiOrZero(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func (d *CompressionDialog) blurAll() {
	for i := range d.inputs {
		d.inputs[i].Blur()
	}
}

func (d *CompressionDialog) move(delta int) (Component, tea.Cmd) {
	d.ensureInputs()
	n := len(d.inputs)
	if n == 0 {
		return d, nil
	}
	d.blurAll()
	d.cursor = (d.cursor + delta + n) % n
	d.inputs[d.cursor].Focus()
	return d, textarea.Blink
}

func (d *CompressionDialog) Update(msg tea.Msg) (Component, tea.Cmd) {
	keyMsg, ok := msg.(tea.KeyMsg)
	if !ok {
		// 粘贴/鼠标/焦点照旧交给当前输入框（否则粘一串数字进不去）。
		switch msg.(type) {
		case tea.PasteMsg, tea.MouseMsg, tea.FocusMsg, tea.BlurMsg:
			d.ensureInputs()
			if d.cursor < 0 || d.cursor >= len(d.inputs) {
				return d, nil
			}
			var cmd tea.Cmd
			d.inputs[d.cursor], cmd = d.inputs[d.cursor].Update(msg)
			return d, cmd
		}
		return d, nil
	}

	key := keyMsg.String()
	switch key {
	case "esc", "q", "Q":
		d.Saved = false
		return d, nil
	case "ctrl+c":
		return d, tea.Quit
	case "up", "k":
		return d.move(-1)
	case "down", "j", "tab":
		return d.move(1)
	case "enter":
		d.ensureInputs()
		d.blurAll()
		d.Threshold = atoiOrZero(d.inputs[0].Value())
		if len(d.inputs) > 1 {
			d.KeepTokens = atoiOrZero(d.inputs[1].Value())
		}
		d.Saved = true
		return d, nil
	case "backspace", "delete", "left", "right", "home", "end", "ctrl+u", "ctrl+a", "ctrl+e":
		// 编辑键照常进输入框：0-9 过滤不能把退格也拦掉（打错一位就只剩放弃）。
	default:
		for _, r := range key {
			if r < '0' || r > '9' {
				return d, nil
			}
		}
	}
	d.ensureInputs()
	if d.cursor < 0 || d.cursor >= len(d.inputs) {
		return d, nil
	}
	var cmd tea.Cmd
	d.inputs[d.cursor], cmd = d.inputs[d.cursor].Update(keyMsg)
	return d, cmd
}

// labelWidth / fieldWidth 给出行内两列宽度：标签最长 29 列（context_compression_threshold），
// 窄终端下先压标签再压输入框，两者都不低于下限。
func (d *CompressionDialog) labelWidth() int {
	_, inner := dialogWidths(d.width)
	return clampInt(inner-2-2-1-12, 12, 29)
}

func (d *CompressionDialog) fieldWidth() int {
	_, inner := dialogWidths(d.width)
	return clampInt(inner-2-2-d.labelWidth()-1, 8, 20)
}

func clampInt(v, lo, hi int) int {
	if hi < lo {
		hi = lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// clipText 右侧截断并补 "…"：提示语的前缀有意义，中省略（ellipsize）会把它变成噪音。
func clipText(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= w {
		return s
	}
	used, end := 0, 0
	for i, r := range s {
		rw := lipgloss.Width(string(r))
		if used+rw > w-1 {
			break
		}
		used += rw
		end = i + len(string(r))
	}
	return s[:end] + "…"
}

func (d *CompressionDialog) View() string {
	if d.width < 40 || d.height < 12 {
		return ""
	}
	d.ensureInputs()

	c := common.DarkModeColors()
	borderStyle := common.DialogBorderStyle(c)
	titleStyle := common.SectionHeaderStyle(c)
	cursorStyle := common.CursorIndicatorStyle(c)

	dialogWidth, innerWidth := dialogWidths(d.width)
	labelW := d.labelWidth()
	fieldW := d.fieldWidth()

	sub := lipgloss.NewStyle().Foreground(c.TextMuted).Italic(true).
		Render(clipText("applies to the next session · empty = code default", innerWidth))

	lines := []string{sub, ""}
	for i, f := range d.fields() {
		active := i == d.cursor
		marker := "  "
		if active {
			marker = cursorStyle.Render("▶ ")
		}
		labelStyle := lipgloss.NewStyle().Foreground(c.TextMuted)
		if active {
			labelStyle = lipgloss.NewStyle().Foreground(c.TextPrimary).Bold(true)
		}
		d.inputs[i].SetWidth(fieldW)
		lines = append(lines, "  "+marker+labelStyle.Render(ellipsize(f.Key, labelW))+" "+d.inputs[i].View())
		if !active || f.Hint == "" {
			continue
		}
		// 焦点行的说明：这格的"留空"到底等于什么，只在用户手里这格上说一次。
		indent := strings.Repeat(" ", 2+2+labelW+1)
		lines = append(lines, indent+lipgloss.NewStyle().Foreground(c.TextMuted).Italic(true).
			Render(clipText(f.Hint, max(innerWidth-lipgloss.Width(indent), 8))))
	}

	content := lipgloss.JoinVertical(lipgloss.Left,
		titleStyle.Render("Compression Thresholds"),
		"",
		strings.Join(lines, "\n"),
		"",
		compressionDialogHint(innerWidth),
	)
	dialog := borderStyle.Width(dialogWidth).Render(content)
	return lipgloss.Place(d.width, d.height, lipgloss.Center, lipgloss.Center, dialog)
}

// compressionDialogHint 是压缩对话框的按键提示。esc 第一段（common.HintBar 宽度不够时
// 从尾部整段丢弃）；**不写 space save** —— 见 select_dialog_contract_test.go 的
// runSelectDialogHintContract：提示写了 space 保存，space 就必须真的可观察。
// 提成函数是为了让契约测试能直接调**同一个来源**，而不是在测试里再抄一遍字面量。
func compressionDialogHint(innerWidth int) string {
	return common.HintBar("esc cancel · ⏎ save · j/k ↑/↓ row", innerWidth)
}
