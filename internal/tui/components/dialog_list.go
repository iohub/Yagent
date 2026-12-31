package components

import (
	"yagent/internal/tui/common"
)

// 列表型对话框（ModelSelectDialog / AgentSelectDialog）共用的排版原语：
// 尺寸、行数预算、滚动窗口、列宽分配与文本截断。集中在一处可保证两个对话框
// 版式一致，也避免"提示文字换行撑破高度"这类溢出问题只修一半。

const (
	// dialogMaxWidth 对话框最大宽度，窄终端时由 View 收缩。
	dialogMaxWidth = 88
	// dialogMaxListRows 列表最多显示的行数，避免长列表占满整屏。
	dialogMaxListRows = 15
	// dialogQuickKeys 数字键直选覆盖的条目数（1-9）。
	dialogQuickKeys = 9
	// dialogListChrome 除列表外占用的行数：边框 2 + 内边距 2 + 标题上边距 1
	// + 标题 1 + 空行 2 + 表头 1 + 提示 1。
	dialogListChrome = 10
	// contextHeader 上下文列的表头，同时作为该列的最小宽度。
	contextHeader = "CONTEXT"
)

// dialogWidths 由终端宽度推出对话框宽度与内容宽度。
// 实现已上提到 common.PanelWidths（引导向导要用同一套推导，不能有两份）；
// 内容宽度下限 30：再窄就无法保证 provider/model 两列还能区分彼此。
func dialogWidths(termWidth int) (dialogWidth, innerWidth int) {
	return common.PanelWidths(dialogMaxWidth, 30, termWidth)
}

// listBudget 返回列表可占用的行数，以及是否渲染上下滚动指示行。
// 见 common.ListBudget：终端高度扣除固定行后受 dialogMaxListRows 限制，
// 需要滚动且扣掉指示行后仍有余量时预留 2 行，否则放弃指示行 —— 保证对话框
// 永远不会高出终端。
func listBudget(height, needed int) (rows int, showMore bool) {
	return common.ListBudget(dialogListChrome, dialogMaxListRows, height, needed)
}

// listBudgetFill 是"按终端剩余高度铺满列表"的预算：不设行数上限（maxRows<=0），
// 终端够高时条目全部展示、不出现 "N more"；真的放不下时才让出 2 行给 ↑/↓ 指示行。
//
// 与 listBudget 的分工：dialogMaxListRows 那套上限是给条目数固定的短列表准备的
// （ModelSelect / ProfileSelect / info 面板），多出来的条目要点着滚动看；
// 而"设置项"这类会随配置增长的面板必须让终端高度说了算，否则就是"屏幕够高却展示不全"。
// chrome 由调用方按自己的固定行数给出（不再借用 dialogListChrome）。
func listBudgetFill(chrome, height, needed int) (rows int, showMore bool) {
	return common.ListBudget(chrome, 0, height, needed)
}

// windowRange 返回可见区间的 [start, end)，focus 所在行尽量居中。见 common.WindowRange。
func windowRange(n, focus, rows int) (start, end int) {
	return common.WindowRange(n, focus, rows)
}

// dialogHint 是单标签列表类对话框的按键提示。
//
// **顺序就是优先级**：common.HintBar 宽度不够时从尾部整段丢弃，所以退出通道写在第一段。
// 这里原来是一条手写的"逐词缩短"梯子（"… · Esc cancel" → "↑/↓ move · Enter select · Esc"
// → "↑/↓ · Enter · Esc"），Esc 活着纯靠作者记得把它留在最后 —— 加一段提示就可能
// 正好把它挤掉。梯子连同它的两个副本一起删了（模型选择、超时预设各有一份）。
func dialogHint(innerWidth int, multi bool) string {
	hints := "esc cancel · ⏎ select · j/k ↑/↓ move"
	if multi {
		hints = "esc cancel · ⏎ select · 1-9 jump · j/k ↑/↓ move"
	}
	return common.HintBar(hints, innerWidth)
}

// moreLine 渲染 "↑ N more" / "↓ N more" 滚动指示行。见 common.MoreLine。
func moreLine(n int, up bool, innerWidth int, c common.ColorTokens) string {
	return common.MoreLine(n, up, innerWidth, c)
}

// allocateColumns 在总宽 avail 内分配 provider / model 两列。见 common.AllocateColumns。
func allocateColumns(avail, provNatural, modelNatural int) (int, int) {
	return common.AllocateColumns(avail, provNatural, modelNatural)
}

// contextLabel 返回上下文窗口的紧凑文本，未知时为 "-"。见 common.ContextLabel。
func contextLabel(n int) string {
	return common.ContextLabel(n)
}

// padLeft 左侧补空格至显示宽度 w。见 common.PadLeft。
func padLeft(s string, w int) string {
	return common.PadLeft(s, w)
}

// ellipsize 按显示宽度截断 s 并右侧补空格，使结果宽度恰为 w。见 common.Ellipsize。
func ellipsize(s string, w int) string {
	return common.Ellipsize(s, w)
}
