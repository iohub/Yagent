package components

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"yagent/internal/tui/common"
)

// TelemetryContentOption 是 OTel trace 消息体上报档位的一个可选值。
type TelemetryContentOption struct {
	Value string // off | ref | full（与 telemetry.ParseContentMode 的写法一致）
	Desc  string // 说明
}

// telemetryContentOptions 是三态的固定选项表（TUI 侧只读：档位的语义在
// internal/telemetry 的 ContentMode 注释里，这里给用户看的是同一件事的人话版）。
var telemetryContentOptions = []TelemetryContentOption{
	{Value: "off", Desc: "不上报消息体（默认，trace 最小）"},
	{Value: "ref", Desc: "正文存 artifact，trace 仅写引用 URI"},
	{Value: "full", Desc: "完整正文写入 trace（文件较大）"},
}

// TelemetryContentDialog 让用户查看/切换 trace 消息体上报档位。
// ↑/↓ 或 j/k 移动（1-3 直选），Enter 临时应用（仅运行时），Space 应用并写入配置，
// Esc 取消 —— 按键约定与 LLMTimeoutDialog 完全一致。
type TelemetryContentDialog struct {
	current  string // 当前生效档位（"" = 未知，不画 CURRENT 徽标）
	cursor   int    // telemetryContentOptions 下标
	width    int
	height   int
	Selected string // 确认后为所选 Value；取消时为 ""
	Persist  bool   // Space 确认为 true（写入 config.toml）
}

// NewTelemetryContentDialog 创建对话框，游标初始落在 current 对应的选项上（找不到则 0）。
func NewTelemetryContentDialog(current string) *TelemetryContentDialog {
	cur := strings.ToLower(strings.TrimSpace(current))
	cursor := 0
	for i, o := range telemetryContentOptions {
		if o.Value == cur {
			cursor = i
			break
		}
	}
	return &TelemetryContentDialog{current: cur, cursor: cursor}
}

func (d *TelemetryContentDialog) ID() string         { return "telemetry_content_dialog" }
func (d *TelemetryContentDialog) Type() DialogType   { return DialogModal }
func (d *TelemetryContentDialog) Init() tea.Cmd      { return nil }
func (d *TelemetryContentDialog) IsFocused() bool    { return true }
func (d *TelemetryContentDialog) Focus() tea.Cmd     { return nil }
func (d *TelemetryContentDialog) Blur()              {}
func (d *TelemetryContentDialog) IsVisible() bool    { return true }
func (d *TelemetryContentDialog) SetVisible(bool)    {}
func (d *TelemetryContentDialog) Bounds() (int, int) { return d.width, d.height }
func (d *TelemetryContentDialog) SetBounds(w, h int) { d.width = w; d.height = h }

func (d *TelemetryContentDialog) Update(msg tea.Msg) (Component, tea.Cmd) {
	keyMsg, ok := msg.(tea.KeyMsg)
	if !ok {
		return d, nil
	}
	key := keyMsg.String()

	// 空选项：只响应取消/退出，避免取模除零。
	if len(telemetryContentOptions) == 0 {
		switch key {
		case "esc", "q", "Q":
			d.Selected = ""
			d.Persist = false
		case "ctrl+c":
			return d, tea.Quit
		}
		return d, nil
	}

	switch key {
	case "up", "k", "ctrl+p":
		d.cursor = (d.cursor + len(telemetryContentOptions) - 1) % len(telemetryContentOptions)
	case "down", "j", "ctrl+n", "tab":
		d.cursor = (d.cursor + 1) % len(telemetryContentOptions)
	case "1", "2", "3", "4", "5", "6", "7", "8", "9":
		// 数字键只移游标（与 LLMTimeoutDialog 一致）：Enter/Space 才是确认动作。
		if idx := int(key[0] - '1'); idx < len(telemetryContentOptions) {
			d.cursor = idx
		}
	case "enter":
		d.Selected = telemetryContentOptions[d.cursor].Value
		d.Persist = false
	case " ", "space":
		d.Selected = telemetryContentOptions[d.cursor].Value
		d.Persist = true
	case "esc", "q", "Q":
		d.Selected = ""
		d.Persist = false
	case "ctrl+c":
		return d, tea.Quit
	}
	return d, nil
}

func (d *TelemetryContentDialog) View() string {
	if d.width < 40 || d.height < 8 {
		return ""
	}

	c := common.DarkModeColors()
	borderStyle := common.DialogBorderStyle(c)
	titleStyle := common.SectionHeaderStyle(c)
	cursorStyle := common.CursorIndicatorStyle(c)

	dialogWidth, innerWidth := dialogWidths(d.width)

	// ── 档位列表 ──
	header := lipgloss.NewStyle().Foreground(c.TextMuted).Bold(true).Render("CONTENT MODE")
	currentLabel := d.current
	if currentLabel == "" {
		currentLabel = "unknown"
	}
	currentLine := lipgloss.NewStyle().Foreground(c.Success).Bold(true).
		Render("CURRENT: " + currentLabel)

	valueW := 0
	for _, o := range telemetryContentOptions {
		if w := lipgloss.Width(o.Value); w > valueW {
			valueW = w
		}
	}
	badgeText := "✓ CURRENT"
	badgeW := lipgloss.Width(common.BadgeStyle(c, c.Success).Render(badgeText)) + 1

	lines := []string{header, currentLine, ""}
	for i, o := range telemetryContentOptions {
		focused := i == d.cursor
		active := o.Value == d.current

		marker := "  "
		if focused {
			marker = cursorStyle.Render("▶ ")
		}
		labelColor := c.TextSecondary
		switch {
		case active:
			labelColor = c.Success
		case focused:
			labelColor = c.TextPrimary
		}
		label := lipgloss.NewStyle().Foreground(labelColor).Bold(focused || active).
			Render(fmt.Sprintf("%-*s", valueW, o.Value))
		// 描述预算：内宽 − 游标(2) − 值列(valueW) − 间隔(1) − 徽标（仅当前项）。
		descBudget := innerWidth - 2 - valueW - 1
		if active {
			descBudget -= badgeW
		}
		desc := lipgloss.NewStyle().Foreground(c.TextMuted).Render(ellipsize(o.Desc, max(descBudget, 4)))
		row := marker + label + " " + desc
		if active {
			row += " " + common.BadgeStyle(c, c.Success).Render(badgeText)
		}
		lines = append(lines, row)
	}

	hint := telemetryContentDialogHint(innerWidth)

	content := lipgloss.JoinVertical(lipgloss.Left,
		titleStyle.Render("Telemetry Trace Content"),
		"",
		strings.Join(lines, "\n"),
		"",
		hint,
	)
	dialog := borderStyle.Width(dialogWidth).Render(content)
	return lipgloss.Place(d.width, d.height, lipgloss.Center, lipgloss.Center, dialog)
}

// telemetryContentDialogHint 是内容档位对话框的按键提示（与 timeoutDialogHint 同一套
// 约定：esc 第一位，View 与测试共用这一个来源）。
func telemetryContentDialogHint(innerWidth int) string {
	return common.HintBar("esc cancel · ⏎ apply · space save · tab next · j/k ↑/↓ move", innerWidth)
}
