package components

import (
	"strconv"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"image/color"
	"yagent/internal/tui/common"
)

// testConfigEntries 取自真实形态：global + 7 个 agent + deepthinking 工具，
// provider/model 长短不一，并混入一个未解析出 provider 的目标。
func testConfigEntries(n int) []ConfigEntry {
	base := []ConfigEntry{
		{Target: "global", Group: TargetGroupGlobal, Provider: "autodl_glm53flash", Model: "GLM-5.3-flash", Context: 516000},
		{Target: "director", Group: TargetGroupAgents, Provider: "autodl_glm53flash", Model: "GLM-5.3-flash", Context: 516000},
		{Target: "coding", Group: TargetGroupAgents, Provider: "siliconflow_ds4_flash", Model: "deepseek-ai/DeepSeek-V4-Flash", Context: 1000000},
		{Target: "repo", Group: TargetGroupAgents, Provider: "siliconflow_dsv32", Model: "deepseek-ai/DeepSeek-V3.2", Context: 128000},
		{Target: "chat", Group: TargetGroupAgents, Provider: "qn_glm51", Model: "z-ai/glm-5.1", Context: 200000},
		{Target: "meta", Group: TargetGroupAgents, Provider: "", Model: "", Context: 0},
		{Target: "devops", Group: TargetGroupAgents, Provider: "localai", Model: "Qwen3.8-27B-GSQ-RCO", Context: 126000},
		{Target: "browser", Group: TargetGroupAgents, Provider: "private_endpoint", Model: "my-custom-llm-v2", Context: 0},
		{Target: "deepthinking", Group: TargetGroupTools, Provider: "xiaomi", Model: "mimo-v2-flash", Context: 262144},
		{Target: "design", Group: TargetGroupTools, Provider: "xiaomi", Model: "mimo-v2-flash", Context: 262144},
	}
	if n <= len(base) {
		return base[:n]
	}
	entries := append([]ConfigEntry{}, base...)
	for i := len(base); i < n; i++ {
		entries = append(entries, ConfigEntry{
			Target:   "custom_agent_" + strconv.Itoa(i),
			Group:    TargetGroupAgents,
			Provider: "extra_provider",
			Model:    "extra-model",
			Context:  32768,
		})
	}
	return entries
}

// TestAgentSelectDialog_ShowsGroupsAndContext 组标题、上下文列与占位符都应正确渲染。
func TestAgentSelectDialog_ShowsGroupsAndContext(t *testing.T) {
	d := NewAgentSelectDialog(testConfigEntries(9))
	d.SetBounds(120, 30)
	out := stripANSICodes(d.View())

	for _, want := range []string{
		"Select Target to Change Model",
		"TARGET", "PROVIDER", "MODEL", "CONTEXT",
		"GLOBAL", "AGENTS", "TOOLS",
		"516.0k", "1.0m", "128.0k", "200.0k", "126.0k", "262.1k",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered dialog missing %q\n%s", want, out)
		}
	}
	// 未解析出 provider/model 或上下文未知的目标显示占位符，保证列对齐
	metaRow := lineContaining(out, "meta")
	if strings.Count(metaRow, "-") < 3 {
		t.Errorf("unset provider/model/context should render as \"-\", got %q", metaRow)
	}
}

// lineContaining 返回渲染结果中第一个包含 s 的行。
func lineContaining(out, s string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, s) {
			return line
		}
	}
	return ""
}

// TestAgentSelectDialog_FocusedRowKeepsTargetName 焦点行与非焦点行的目标名必须一致，
// 旧实现焦点行会把目标名换成 provider，移动游标时首列内容会跳变。
func TestAgentSelectDialog_FocusedRowKeepsTargetName(t *testing.T) {
	d := NewAgentSelectDialog(testConfigEntries(9))
	d.SetBounds(120, 30)

	before := stripANSICodes(d.View())
	d.Update(tea.KeyPressMsg{Code: 'j'})
	after := stripANSICodes(d.View())

	for _, target := range []string{"global", "director", "coding", "repo", "chat", "meta", "devops", "browser", "deepthinking"} {
		if strings.Count(before, target) != strings.Count(after, target) {
			t.Errorf("target %q occurrence changed after moving the cursor: %d → %d\n%s",
				target, strings.Count(before, target), strings.Count(after, target), after)
		}
	}
}

// boxHeight 返回渲染结果中对话框方框（╭ … ╰）占的行数。
// 用方框自己量，而不是相信预算里的常量 —— 这正是"预算与实际拼装漂移"该被抓到的地方。
func boxHeight(t *testing.T, view string) int {
	t.Helper()
	top, bottom := -1, -1
	for i, line := range strings.Split(stripANSICodes(view), "\n") {
		if top < 0 && strings.Contains(line, "╭") {
			top = i
		}
		if strings.Contains(line, "╰") {
			bottom = i
		}
	}
	if top < 0 || bottom < top {
		t.Fatalf("渲染结果里找不到对话框方框:\n%s", stripANSICodes(view))
	}
	return bottom - top + 1
}

// TestAgentSelectDialog_TallTerminalShowsEveryRow 终端够高时，条目必须**全部**展示且
// 不出现 "N more" 指示行 —— 用户反馈"设置项变多后展示不全"，病根是对话框列表被
// dialogMaxListRows=15 这个与终端高度无关的上限封顶：16 项起就要滚，屏幕明明够高。
func TestAgentSelectDialog_TallTerminalShowsEveryRow(t *testing.T) {
	entries := testConfigEntries(11) // 11 条目 + 4 个组标题 = 15 行，恰好撞旧上限的墙
	d := NewAgentSelectDialog(entries)
	d.SetBounds(120, 60)

	view := d.View()
	out := stripANSICodes(view)
	if strings.Contains(out, "more") {
		t.Errorf("高终端下不该出现滚动指示行:\n%s", out)
	}
	for _, e := range entries {
		if !strings.Contains(out, e.Target) {
			t.Errorf("条目 %q 没有展示出来:\n%s", e.Target, out)
		}
	}
	for _, want := range []string{"GLOBAL", "AGENTS", "TOOLS"} {
		if !strings.Contains(out, want) {
			t.Errorf("分组标题 %q 缺失:\n%s", want, out)
		}
	}
	if got := lipgloss.Height(view); got > 60 {
		t.Errorf("渲染高度 %d 超过终端高度 60", got)
	}
}

// TestAgentSelectDialog_ListBudgetMatchesRenderedChrome 预算里的 chrome 必须与 View
// 实际拼出来的固定行数逐行相等：少算一行就会溢出终端，多算一行就会白扣一行可见行。
func TestAgentSelectDialog_ListBudgetMatchesRenderedChrome(t *testing.T) {
	const rowsNeeded = 15 // testConfigEntries(11) → 11 条目 + 4 组标题
	d := NewAgentSelectDialog(testConfigEntries(11))

	d.SetBounds(120, 60)
	chrome := d.chromeRows()
	if got, want := boxHeight(t, d.View()), chrome+rowsNeeded; got != want {
		t.Errorf("方框高 %d，chrome(%d) + 15 行 = %d —— 预算与 View 的固定拼装不一致", got, chrome, want)
	}

	// 刚好 chrome+15 行的高度：一行都不许多，也不许出现 more。
	exact := chrome + rowsNeeded
	d.SetBounds(120, exact)
	out, view := stripANSICodes(d.View()), d.View()
	if strings.Contains(out, "more") {
		t.Errorf("高度 %d = chrome %d + 15 行时不该滚动:\n%s", exact, chrome, out)
	}
	if got := lipgloss.Height(view); got > exact {
		t.Errorf("高度 %d 下渲染出了 %d 行", exact, got)
	}

	// 少给一行就必须滚动，且仍然不溢出。
	d.SetBounds(120, exact-1)
	out, view = stripANSICodes(d.View()), d.View()
	if !strings.Contains(out, "more") {
		t.Errorf("高度 %d 时放不下 15 行，却没有任何滚动指示:\n%s", exact-1, out)
	}
	if got := lipgloss.Height(view); got > exact-1 {
		t.Errorf("高度 %d 下渲染出了 %d 行", exact-1, got)
	}
}

// TestAgentSelectDialog_ShortTerminalScrollsWithoutOverflow 矮终端仍要滚动且绝不溢出；
// 连一行条目都放不下的高度（chrome 已经占满）宁可不渲染，也不越过终端高度。
func TestAgentSelectDialog_ShortTerminalScrollsWithoutOverflow(t *testing.T) {
	entries := testConfigEntries(20) // 23 行

	for _, h := range []int{16, 20, 24, 30} {
		d := NewAgentSelectDialog(entries)
		d.SetBounds(100, h)
		view := d.View()
		out := stripANSICodes(view)
		if !strings.Contains(out, "more") {
			t.Errorf("height=%d: 23 行放不下，却没有滚动指示行:\n%s", h, out)
		}
		if got := lipgloss.Height(view); got > h {
			t.Errorf("height=%d: 渲染高度 %d 越过终端高度", h, got)
		}
		if got := lipgloss.Width(view); got > 100 {
			t.Errorf("height=%d: 渲染宽度 %d 越过终端宽度", h, got)
		}
	}

	d := NewAgentSelectDialog(entries)
	chrome := d.chromeRows()
	for _, h := range []int{5, 8, chrome} {
		d.SetBounds(100, h)
		if got := d.View(); got != "" {
			t.Errorf("height=%d（chrome=%d）: 一行条目都放不下时应返回空串，得到 %d 行",
				h, chrome, lipgloss.Height(got))
		}
	}
}

// TestAgentSelectDialog_FocusedRowHasFullRowHighlight 选中行必须整行铺底色 + 加粗，
// 而不是只把前景色换亮 —— 长列表里当前选中哪一行要一眼看得出来。
// 底色片段从样式渲染结果里取：调色板改了测试不会假失败。
func TestAgentSelectDialog_FocusedRowHasFullRowHighlight(t *testing.T) {
	c := common.DarkModeColors()
	highlightSGR := bgTokenOf(t, c.SurfaceHover)

	d := NewAgentSelectDialog(testConfigEntries(9))
	d.SetBounds(120, 30)

	focusedLine := func() string {
		for _, line := range strings.Split(d.View(), "\n") {
			if strings.Contains(line, "▶") {
				return line
			}
		}
		t.Fatal("找不到带 ▶ 游标的行")
		return ""
	}
	otherLine := func(sub string) string {
		for _, line := range strings.Split(d.View(), "\n") {
			if strings.Contains(line, sub) && !strings.Contains(line, "▶") {
				return line
			}
		}
		t.Fatalf("找不到含 %q 的非焦点行", sub)
		return ""
	}

	if line := focusedLine(); !strings.Contains(line, highlightSGR) {
		t.Errorf("焦点行没有整行底色 %q:\n%q", highlightSGR, line)
	}
	if line := otherLine("director"); strings.Contains(line, highlightSGR) {
		t.Errorf("非焦点行不该带焦点底色:\n%q", line)
	}
	if line := focusedLine(); !strings.Contains(line, "1;") {
		t.Errorf("焦点行的目标名应当加粗:\n%q", line)
	}

	// 游标下移一行，底色跟着走。
	d.Update(tea.KeyPressMsg{Code: 'j'})
	if line := otherLine("global"); strings.Contains(line, highlightSGR) {
		t.Errorf("游标移走后 global 行仍带底色:\n%q", line)
	}
	if line := focusedLine(); !strings.Contains(line, "director") || !strings.Contains(line, highlightSGR) {
		t.Errorf("游标下移后 director 行应整行高亮:\n%q", line)
	}
}

// bgTokenOf 返回把某个颜色当背景色渲染进终端时出现的 SGR 片段（如 "48;5;240"）。
// 断言"这一行铺了这个底色"用它，而不是把 256 色号抄进测试：调色板改了也不会假失败。
func bgTokenOf(t *testing.T, bg color.Color) string {
	t.Helper()
	rendered := lipgloss.NewStyle().Background(bg).Render("x")
	i := strings.Index(rendered, "x")
	if i <= 0 {
		t.Fatalf("样式渲染结果里没有找到样本字符: %q", rendered)
	}
	// 前缀形如 ESQ [ 48;5;240 m：只留参数部分。
	return strings.Trim(strings.TrimPrefix(rendered[:i], "\x1b["), "m")
}

// TestAgentSelectDialog_GroupHeaderBandsAndIndexColumn 分组标题要自成一条视觉带
// （淡底 + 左侧色条 + 大写 + 填满分隔线），序号列只在 1-9 可直选范围内显示数字。
func TestAgentSelectDialog_GroupHeaderBandsAndIndexColumn(t *testing.T) {
	c := common.DarkModeColors()
	bandSGR := bgTokenOf(t, c.SurfaceRaised)

	d := NewAgentSelectDialog(testConfigEntries(11))
	d.SetBounds(120, 60)
	view := d.View()
	out := stripANSICodes(view)

	for _, want := range []string{"▌ GLOBAL", "▌ AGENTS", "▌ TOOLS"} {
		if !strings.Contains(out, want) {
			t.Errorf("分组标题行缺少 %q:\n%s", want, out)
		}
	}
	// 分组标题行是整行淡底色带。
	found := false
	for _, line := range strings.Split(view, "\n") {
		if strings.Contains(stripANSICodes(line), "▌ AGENTS") {
			found = true
			if !strings.Contains(line, bandSGR) {
				t.Errorf("分组标题行没有底色带 %q:\n%q", bandSGR, line)
			}
		}
	}
	if !found {
		t.Fatal("渲染结果里没有 AGENTS 分组标题行")
	}

	// 序号列：第 9 个条目（index 8）仍显示 "9"，第 11 个（index 10）留白。
	if got := indexColumnOf(t, out, "deepthinking"); got != "9" {
		t.Errorf("第 9 个条目（可数字直选）的序号列应是 9，得到 %q", got)
	}
	if got := indexColumnOf(t, out, "custom_agent_10"); got != "" {
		t.Errorf("第 11 个条目超出数字直选范围，序号列应留白，得到 %q", got)
	}
}

// indexColumnOf 取出某个条目所在行的序号列文本（布局是 游标 2 格 + 序号 1 格 + 空格）。
func indexColumnOf(t *testing.T, out, target string) string {
	t.Helper()
	line := lineContaining(out, target)
	i := strings.Index(line, target)
	if i < 4 {
		t.Fatalf("渲染结果里找不到 %q 的序号列: %q", target, line)
	}
	return strings.TrimSpace(line[i-2 : i-1])
}

// TestAgentSelectDialog_WindowEndsOnContentRow 滚动窗口的末行不能落在一个分组标题上：
// 它下面的条目还在窗口外，留着它既浪费一行又看不出下面有什么。
func TestAgentSelectDialog_WindowEndsOnContentRow(t *testing.T) {
	for _, size := range [][2]int{{100, 24}, {100, 20}, {80, 18}, {60, 16}} {
		d := NewAgentSelectDialog(testConfigEntries(11))
		d.SetBounds(size[0], size[1])
		lines := strings.Split(stripANSICodes(d.View()), "\n")
		for i, line := range lines {
			if !strings.Contains(line, "more") {
				continue
			}
			if i > 0 && strings.Contains(lines[i-1], "▌") {
				t.Errorf("size=%dx%d: 滚动指示行上面悬着一个分组标题:\n%s",
					size[0], size[1], strings.Join(lines, "\n"))
			}
			break
		}
	}
}

// TestAgentSelectDialog_WidthAndColumnPriority 宽度上限比通用对话框更舒展（110 而非 88），
// 窄终端仍能收缩；列宽分配上 MODEL 优先拿满自然宽度，PROVIDER 先让位。
func TestAgentSelectDialog_WidthAndColumnPriority(t *testing.T) {
	for _, tc := range []struct {
		termWidth, wantPanel, wantInner int
	}{
		{240, 110, 104}, // 宽终端被 agentSelectMaxWidth 顶住
		{120, 110, 104},
		{60, 56, 50},
		{40, 36, 30}, // 窄终端收缩到 common.PanelWidths 的下限
	} {
		panel, inner := agentDialogWidths(tc.termWidth)
		if panel != tc.wantPanel || inner != tc.wantInner {
			t.Errorf("agentDialogWidths(%d) = (%d, %d), want (%d, %d)",
				tc.termWidth, panel, inner, tc.wantPanel, tc.wantInner)
		}
	}

	// 窄终端：MODEL 列宽于 PROVIDER，且两列都不低于最小列宽（不塌陷）。
	entries := testConfigEntries(9)
	cols := agentColumnWidths(entries, 50)
	if cols.model <= cols.prov {
		t.Errorf("MODEL 列应优先拿到宽度：model=%d prov=%d", cols.model, cols.prov)
	}
	if cols.prov < agentColumnMinWidth {
		t.Errorf("PROVIDER 列塌陷：prov=%d < %d", cols.prov, agentColumnMinWidth)
	}
	if got := cols.rowWidth() + cols.target + cols.prov + cols.model; got != 50 {
		t.Errorf("列宽之和 %d 应恰好等于内容宽 50", got)
	}

	// 宽终端：model 名不再被截断。
	d := NewAgentSelectDialog(entries)
	d.SetBounds(120, 30)
	if out := stripANSICodes(d.View()); !strings.Contains(out, "deepseek-ai/DeepSeek-V4-Flash") {
		t.Errorf("宽终端下 model 名不该被截断:\n%s", out)
	}
}
