package tui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"
)

// 诊断用：复现"dashboard 显示在右侧时遮挡 agent 消息面板内容"。
//
// 与 TestBodyWidthIsOneSource 的差别是正文来源：那条测试塞的是纯文本（SetContent 400 个 x），
// 这里走的是生产真实路径 —— 事件进 Update → logEntries → rebuildContentCache → renderSingleEntry
// → 排版块 → 行索引 → viewport.SetContent(窗口) → viewport.View() → joinColumns(正文, 滚动条, dashboard)。
//
// 断言两条：
//  1) View() 的每一行都不超过 termWidth（超了就说明终端会折行：右侧 dashboard 被挤走/正文看起来被"吃掉"）；
//  2) m.cachedViewportView 每行宽度恰好等于 m.viewport.Width()（拼接的前提）。
//
// 本文件只做诊断，不改生产代码。

const (
	reproLongURL = "https://example.com/very/long/path/segment/that/has/no/break/chance?" +
		"token=abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	reproCJK = "这是一段没有空格的中文长文本用来测试宽字符折行是否会撑破正文面板的列宽限制并遮挡右侧仪表盘区域"
)

type overlapScenario struct {
	name string
	feed func(m *model) *model
}

func reproDiffText() string {
	long := strings.Repeat("x", 130)
	return strings.Join([]string{
		"--- a/internal/tui/tui_view.go",
		"+++ b/internal/tui/tui_view.go",
		"@@ -1,4 +1,4 @@",
		"-" + long,
		"+" + long + "Y",
		" 上下文一行",
	}, "\n")
}

// dashboardOverlapScenarios 覆盖各种"真实条目类型"。
func dashboardOverlapScenarios() []overlapScenario {
	return []overlapScenario{
		{
			name: "ai_stream_markdown",
			feed: func(m *model) *model {
				body := strings.Join([]string{
					"## 结论",
					"",
					"| 列 | 值 |",
					"| --- | --- |",
					"| " + reproLongURL + " | 1 |",
					"",
					"```go",
					"func long() string { return \"" + reproLongURL + "\" }",
					"```",
				}, "\n")
				m = feedEvent(m, buildEvent("ai_stream_start", "director", ""))
				m = feedEvent(m, buildEvent("ai_chunk", "director", body))
				m = feedEvent(m, buildEvent("ai_stream_end", "director", nil))
				return m
			},
		},
		{
			name: "ai_response_markdown_code_and_long_url",
			feed: func(m *model) *model {
				body := strings.Join([]string{
					"### 工具输出",
					"",
					reproLongURL,
					"",
					"```",
					reproLongURL + reproLongURL,
					"```",
				}, "\n")
				return feedEvent(m, buildEvent("ai_response", "director", body))
			},
		},
		{
			name: "ai_response_cjk_no_space",
			feed: func(m *model) *model {
				return feedEvent(m, buildEvent("ai_response", "director", strings.Repeat(reproCJK, 3)))
			},
		},
		{
			name: "ai_response_emoji",
			feed: func(m *model) *model {
				return feedEvent(m, buildEvent("ai_response", "director",
					strings.Repeat("💭 ✅ ⚠️ 🚀 ", 20)+reproLongURL))
			},
		},
		{
			name: "tool_run_bash_long_unbreakable_output",
			feed: func(m *model) *model {
				m = feedEvent(m, buildEvent("tool_call_start", "CodingAgent", map[string]interface{}{
					"tool_name":    "run_bash",
					"tool_call_id": "call-bash-1",
					"arguments":    `{"command":"echo hi","explanation":"x"}`,
				}))
				out := strings.Join([]string{
					reproLongURL,
					strings.Repeat("z", 300),
					"输出一行\t制表符\t在这里",
				}, "\n")
				encoded, _ := json.Marshal(out)
				return feedEvent(m, buildEvent("tool_call_result", "CodingAgent", map[string]interface{}{
					"tool_name":    "run_bash",
					"tool_call_id": "call-bash-1",
					"result":       string(encoded),
				}))
			},
		},
		{
			name: "tool_diff_edit_file",
			feed: func(m *model) *model {
				m = feedEvent(m, buildEvent("tool_call_start", "CodingAgent", map[string]interface{}{
					"tool_name":    "edit_file",
					"tool_call_id": "call-diff-1",
					"arguments":    `{"path":"internal/tui/tui_view.go","old_string":"a","new_string":"b"}`,
				}))
				encoded, _ := json.Marshal(map[string]interface{}{"diff": reproDiffText()})
				return feedEvent(m, buildEvent("tool_call_result", "CodingAgent", map[string]interface{}{
					"tool_name":    "edit_file",
					"tool_call_id": "call-diff-1",
					"result":       string(encoded),
				}))
			},
		},
		{
			// renderDiff 硬编码 100 宽的那条路只在 entry.toolEntry == nil 时可达：
			// 实时路径与恢复路径都会带上 toolEntry（tui_update_tasks.go:988 / tui_resume.go:851），
			// 于是先被 renderToolEntry(截到 width-4) 截住。这里按 renderDiff 的形态直接摆条目，
			// 把这条"死路"的实际宽度也量出来。
			name: "diff_renderDiff_hardcoded_100_no_tool_entry",
			feed: func(m *model) *model {
				seedBodyEntries(m, logEntry{
					eventType: "tool_call_result",
					from:      "CodingAgent",
					toolName:  "edit_file",
					diffText:  reproDiffText(),
				})
				return m
			},
		},
		{
			name: "thinking_long",
			feed: func(m *model) *model {
				return feedEvent(m, buildEvent("thinking", "director", strings.Repeat(reproCJK, 4)+reproLongURL))
			},
		},
		{
			name: "user_message_long",
			feed: func(m *model) *model {
				return feedEvent(m, buildEvent("user_message", "", strings.Repeat(reproCJK, 4)+reproLongURL))
			},
		},
	}
}

const reproTailMarker = "TAILMARKER-OVERLAP-9F3A"

// reproFillerCount 是撑溢出用的填充条目数；载荷条目从它之后开始。
const reproFillerCount = 60

// seedRealisticFill 用真实排版条目把正文撑到溢出（bodyTotalLines > 视图高度），
// 这样 computeBodyLayout 才会给出 scrollbarCol=1，正文列宽 = termWidth - 1 - 50。
// 只有溢出时才是"正文 + 滚动条 + dashboard"三列并存的几何。
func seedRealisticFill(m *model, n int) {
	entries := make([]logEntry, 0, n)
	for i := 0; i < n; i++ {
		entries = append(entries, logEntry{
			eventType: "ai_response",
			from:      "director",
			content:   "填充条目 " + itoa(i) + "\n第二行：这是一段普通长度的正文，用来把历史撑过视口高度",
		})
	}
	seedBodyEntries(m, entries...)
}

// withProductionGlamour 把 glamour 渲染器换成生产口径（tui_model.go:648 用 termWidth-10 做折行）。
func withProductionGlamour(m *model, termW int) {
	gr, err := glamour.NewTermRenderer(
		glamour.WithStandardStyle("dark"),
		glamour.WithWordWrap(termW-10),
	)
	if err != nil {
		return
	}
	m.glamourRenderer = gr
	m.glamourCache = make(map[string]string)
	m.glamourLRU = nil
	for i := range m.logEntries {
		m.logEntries[i].clearRenderCache()
	}
	m.bodyInvalidate(0)
}

// reproLineWidths 返回每行宽度，以及超宽行的明细。
func reproAudit(t *testing.T, label string, view string, termW int, m *model) int {
	t.Helper()
	over := 0
	for i, line := range strings.Split(view, "\n") {
		w := lipgloss.Width(line)
		if w > termW {
			over++
			plain := stripANSI(line)
			runes := []rune(plain)
			if len(runes) > 120 {
				runes = runes[:120]
			}
			t.Errorf("%s: View 第 %d 行宽 %d > termWidth %d（超出 %d 列）\n  前120rune: %q",
				label, i, w, termW, w-termW, string(runes))
		}
	}
	return over
}

// reproViewportAudit 断言 cachedViewportView 每行宽度 == viewport.Width()。
func reproViewportAudit(t *testing.T, label string, m *model) int {
	t.Helper()
	w := m.viewport.Width()
	over := 0
	for i, line := range strings.Split(m.cachedViewportView, "\n") {
		if got := lipgloss.Width(line); got != w {
			over++
			plain := stripANSI(line)
			runes := []rune(plain)
			if len(runes) > 120 {
				runes = runes[:120]
			}
			t.Errorf("%s: cachedViewportView 第 %d 行宽 %d != viewport.Width()=%d\n  前120rune: %q",
				label, i, got, w, string(runes))
		}
	}
	return over
}

// TestDashboardOverlapRepro 主闸门：真实条目路径下，View() 每一行都不许超过 termWidth。
func TestDashboardOverlapRepro(t *testing.T) {
	for _, termW := range []int{120, 140} {
		termH := 40
		for _, prodGlamour := range []bool{false, true} {
			for _, sc := range dashboardOverlapScenarios() {
				label := fmt.Sprintf("w=%d h=%d glamour=%s/%s", termW, termH, glmName(prodGlamour), sc.name)
				t.Run(label, func(t *testing.T) {
					m := chromeTestModel(t, termW, termH)
					runningWithDashboard(m)
					seedRealisticFill(m, reproFillerCount) // 撑出滚动条列：正文列宽 = termWidth - 1 - 50
					if prodGlamour {
						withProductionGlamour(m, termW)
					}
					m = sc.feed(m)
					seedBodyEntries(m, logEntry{eventType: "ai_response", from: "director", content: reproTailMarker})
					m.bodyGotoBottom()

					m.View()
					m.bodyGotoBottom()
					view := m.View().Content

					if got := len(m.logEntries); got == 0 {
						t.Fatalf("%s: 夹具失效，事件没有产生任何 logEntry", label)
					}
					if m.dashboardWidth() != dashboardPanelWidth {
						t.Fatalf("%s: dashboard 未可见（dashboardWidth=%d）", label, m.dashboardWidth())
					}
					body := m.computeBodyLayout(m.bodyTotalLines())
					t.Logf("%s: 几何 contentWidth=%d scrollbarCol=%d dashWidth=%d vpHeight=%d 正文总行=%d",
						label, body.contentWidth, body.scrollbarCol, body.dashWidth, body.height, body.totalLines)

					reproAudit(t, label, view, termW, m)
					reproViewportAudit(t, label, m)

					// 诊断明细：载荷条目渲染出来的最大行宽（同类型只报一条），用来定位"哪种条目超宽"。
					vpW := m.viewport.Width()
					seen := map[string]bool{}
					for i := range m.logEntries {
						if i < reproFillerCount {
							continue // 填充条目（glamour 固定 80 宽）会淹没日志
						}
						e := &m.logEntries[i]
						key := e.eventType + "|" + e.toolName
						if seen[key] {
							continue
						}
						seen[key] = true
						rendered := m.renderSingleEntry(e, vpW)
						maxW, maxLine := 0, ""
						for _, ln := range strings.Split(rendered, "\n") {
							if w := lipgloss.Width(ln); w > maxW {
								maxW, maxLine = w, ln
							}
						}
						if maxW > vpW {
							plain := []rune(stripANSI(maxLine))
							if len(plain) > 120 {
								plain = plain[:120]
							}
							t.Logf("%s: 条目[%d] eventType=%q tool=%q 渲染最大行宽 %d > viewport.Width()=%d\n  前120rune: %q",
								label, i, e.eventType, e.toolName, maxW, vpW, string(plain))
						}
					}

					// 诊断明细 2：喂给 viewport 的窗口里有多少行比内部可用宽还宽 —— viewport
					// 在 SoftWrap=false 时会用 ansi.Cut 把这些行**硬截断**在 (Width()-2) 列。
					window := m.bodyText(m.body.top, body.height)
					innerW := vpW - 2 // viewport Style = Padding(0,1)
					wide := 0
					for _, ln := range strings.Split(window, "\n") {
						if lipgloss.Width(ln) > innerW {
							wide++
						}
					}
					if wide > 0 {
						t.Logf("%s: 窗口 %d 行中有 %d 行宽于 viewport 内宽 %d（会被 ansi.Cut 硬截断）",
							label, body.height, wide, innerW)
					}
					vpLines := strings.Split(m.cachedViewportView, "\n")
					t.Logf("%s: cachedViewportView 行数=%d（vpHeight=%d），dashboardCache 行数=%d",
						label, len(vpLines), body.height, len(strings.Split(m.dashboardCache, "\n")))
					if !strings.Contains(stripANSI(m.cachedViewportView), reproTailMarker) {
						t.Logf("%s: 贴底后缓存视图里看不到尾标记 %q —— 正文被顶出视口",
							label, reproTailMarker)
					}

					// dashboard 自身列宽
					if dw := m.dashboardWidth(); dw > 0 && m.dashboardCache != "" {
						for i, ln := range strings.Split(m.dashboardCache, "\n") {
							if w := lipgloss.Width(ln); w != dw {
								t.Logf("%s: dashboardCache 第 %d 行宽 %d != dashboardWidth=%d", label, i, w, dw)
								break
							}
						}
					}
					t.Logf("%s: View 行数=%d（want %d）", label, len(strings.Split(view, "\n")), termH)
				})
			}
		}
	}
}

func glmName(prod bool) string {
	if prod {
		return "prod(termW-10)"
	}
	return "test(80)"
}

// TestDashboardOverlap_CutEvidence 记录"面板内容看起来被 dashboard 吃掉"的真正机制：
// renderSingleEntry 用比 viewport 内宽更大的预算渲染（glamour 用 termWidth-10 或 80、
// renderDiff 硬编码 100、user_message 盒子不折行、折叠态 thinking 按 rune 截断），
// 这些行进 viewport 后在 SoftWrap=false 路径被 ansi.Cut 硬切到 (viewport.Width()-2) 列 ——
// 切口正好落在 dashboard 左边框前 2 列，视觉上就是"字被右侧 dashboard 盖掉了"。
//
// 这条用例只记录证据，不做硬断言（断言在 TestDashboardOverlapRepro 里）。
func TestDashboardOverlap_CutEvidence(t *testing.T) {
	termH := 40
	for _, termW := range []int{120, 140} {
		for _, sc := range dashboardOverlapScenarios() {
			label := fmt.Sprintf("w=%d/%s", termW, sc.name)
			t.Run(label, func(t *testing.T) {
				m := chromeTestModel(t, termW, termH)
				runningWithDashboard(m)
				withProductionGlamour(m, termW)
				seedRealisticFill(m, reproFillerCount)
				m = sc.feed(m)
				m.bodyGotoBottom()
				m.View()
				m.bodyGotoBottom()
				m.View()

				vpW := m.viewport.Width()
				innerW := vpW - 2
				for i := reproFillerCount; i < len(m.logEntries); i++ {
					e := &m.logEntries[i]
					rendered := m.renderSingleEntry(e, vpW)
					maxW, maxLine := 0, ""
					for _, ln := range strings.Split(rendered, "\n") {
						if w := lipgloss.Width(ln); w > maxW {
							maxW, maxLine = w, ln
						}
					}
					if maxW <= innerW {
						t.Logf("%s: 条目[%d] eventType=%q tool=%q diffLen=%d 渲染行宽=%d ≤ 内宽 %d（未被切）",
							label, i, e.eventType, e.toolName, len(e.diffText), maxW, innerW)
						continue
					}
					plain := stripANSI(maxLine)
					visible := []rune(plain)
					if len(visible) > 110 {
						visible = visible[:110]
					}
					t.Logf("%s: 条目[%d] eventType=%q tool=%q 渲染行宽=%d，viewport 内宽=%d，被切掉 %d 列（切口列 %d = dashboard 左边框前 %d 列）\n  可见部分: %q",
						label, i, e.eventType, e.toolName, maxW, innerW, maxW-innerW,
						innerW, vpW-innerW, string(visible))
					break
				}
			})
		}
	}
}
