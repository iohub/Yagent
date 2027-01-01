package tui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"
)

// 回归闸门：dashboard 显示在右侧时，agent 消息面板的正文不许在 dashboard 左边缘被截断。
//
// 根因（修前）：rebuildContentCache 拿 m.viewport.Width()（含 Style 的 Padding(0,1)，比内宽大 2 列）
// 当渲染预算，各渲染器据此排出宽过内宽的行；viewport 在 SoftWrap=false 下用
// ansi.Cut(line, 0, Width()-frameSize) 硬切，切口正好落在 dashboard 左边框前两列 ——
// 用户看到的就是"dashboard 遮挡了消息内容"。
//
// 本文件钉四件事（真实路径：事件进 Update → logEntries → rebuildContentCache → renderSingleEntry
// → 排版块 → 行索引 → viewport.SetContent(窗口) → viewport.View() → joinColumns(正文, 滚动条, dashboard)）：
//  1) 每条 contentParts 的每一行显示宽度 ≤ 正文内宽（viewport.Width()-2），且它就是按当前内宽
//     渲染出来的（不是旧宽度留下的陈旧成品）；
//  2) View() 每行 ≤ termWidth，正文区块每行 == termWidth（三列拼接后严格铺满）；
//  3) 喂给 viewport 的窗口文本一行都没被 ansi.Cut 切掉（可见内容 == 窗口内容）；
//  4) dashboard 出现/消失（taskRunning、token usage 变化）之后，glamour 的折行宽度跟着内宽走。

const (
	reproLongURL = "https://example.com/very/long/path/segment/that/has/no/break/chance?" +
		"token=abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	reproCJK = "这是一段没有空格的中文长文本用来测试宽字符折行是否会撑破正文面板的列宽限制并遮挡右侧仪表盘区域"
	// reproTailWord 是 markdown 正文的收尾词：它必须原样出现在渲染结果里 ——
	// 只断言"行宽不超内宽"会被"截断到合规"骗过去，这个标记用来抓内容丢失。
	reproTailWord = "TAILWORD9F3A"
)

type overlapScenario struct {
	name string
	feed func(m *model) *model
	// marker 是该场景渲染后必须还看得见的收尾标记（空 = 不检查）。
	marker string
}

func reproDiffText() string {
	long := strings.Repeat("x", 130)
	return strings.Join([]string{
		"--- a/internal/tui/tui_view.go",
		"+++ b/internal/tui/tui_view.go",
		"@@ -1,4 +1,4 @@",
		"-" + long,
		"+" + long + "Y",
		" 上下文一行" + reproTailWord,
	}, "\n")
}

// dashboardOverlapScenarios 覆盖各种"真实条目类型"。
func dashboardOverlapScenarios() []overlapScenario {
	return []overlapScenario{
		{
			name:   "ai_stream_markdown",
			marker: reproTailWord,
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
					"",
					reproTailWord,
				}, "\n")
				m = feedEvent(m, buildEvent("ai_stream_start", "director", ""))
				m = feedEvent(m, buildEvent("ai_chunk", "director", body))
				m = feedEvent(m, buildEvent("ai_stream_end", "director", nil))
				return m
			},
		},
		{
			// 流式还没结束：走 renderStreamEntry 的 streaming 分支（不套 markdown，原样吐字）。
			name:   "ai_stream_live_streaming_long_url",
			marker: reproTailWord,
			feed: func(m *model) *model {
				m = feedEvent(m, buildEvent("ai_stream_start", "director", ""))
				m = feedEvent(m, buildEvent("ai_chunk", "director",
					"流式正文："+reproLongURL+strings.Repeat(reproCJK, 2)+reproTailWord+"\n"))
				return m
			},
		},
		{
			name:   "ai_response_markdown_code_and_long_url",
			marker: reproTailWord,
			feed: func(m *model) *model {
				body := strings.Join([]string{
					"### 工具输出",
					"",
					reproLongURL,
					"",
					"```",
					reproLongURL + reproLongURL,
					"```",
					"",
					reproTailWord,
				}, "\n")
				return feedEvent(m, buildEvent("ai_response", "director", body))
			},
		},
		{
			name:   "ai_response_cjk_no_space",
			marker: reproTailWord + "。",
			feed: func(m *model) *model {
				return feedEvent(m, buildEvent("ai_response", "director",
					strings.Repeat(reproCJK, 3)+reproTailWord+"。"))
			},
		},
		{
			name:   "ai_response_emoji",
			marker: reproTailWord,
			feed: func(m *model) *model {
				return feedEvent(m, buildEvent("ai_response", "director",
					strings.Repeat("💭 ✅ ⚠️ 🚀 ", 20)+reproTailWord))
			},
		},
		{
			name:   "tool_run_bash_long_unbreakable_output",
			marker: "z",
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
			name:   "tool_diff_edit_file",
			marker: reproTailWord,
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
			// renderDiff 那条路只在 entry.toolEntry == nil 时可达（实时/恢复路径都带 toolEntry）。
			// 修前它把 RenderDiffContent 硬编码成 100 列，与本条目的内宽无关。
			name:   "diff_renderDiff_no_tool_entry",
			marker: reproTailWord,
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
			name:   "thinking_long",
			marker: "",
			feed: func(m *model) *model {
				return feedEvent(m, buildEvent("thinking", "director", strings.Repeat(reproCJK, 4)+reproLongURL))
			},
		},
		{
			name:   "user_message_long",
			marker: reproTailWord,
			feed: func(m *model) *model {
				return feedEvent(m, buildEvent("user_message", "", strings.Repeat(reproCJK, 4)+reproTailWord))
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

// staleGlamour 摆一个"按 termWidth-10 折行"的陈旧 glamour 渲染器（修前 tui_model.go 的建法）。
// dashboard 出现后正文内宽只剩 69，这个宽度没人会去纠正 —— 正是 markdown 那条超宽来源。
func staleGlamour(m *model, termW int) {
	gr, err := glamour.NewTermRenderer(
		glamour.WithStandardStyle("dark"),
		glamour.WithWordWrap(termW-10),
	)
	if err != nil {
		return
	}
	m.glamourRenderer = gr
	m.glamourWidth = termW - 10 // 假装它当初就是为这个宽度建的
	m.glamourCache = make(map[string]string)
	m.glamourLRU = nil
	for i := range m.logEntries {
		m.logEntries[i].clearRenderCache()
	}
	m.bodyInvalidate(0)
}

func auditViewWidths(t *testing.T, label, view string, termW, vpHeight int) {
	t.Helper()
	rows := strings.Split(view, "\n")
	for i, line := range rows {
		w := lipgloss.Width(line)
		if w > termW {
			t.Errorf("%s: View 第 %d 行宽 %d > termWidth %d（超出 %d 列）\n  前120rune: %q",
				label, i, w, termW, w-termW, trimPreview(stripANSI(line)))
			continue
		}
		// 正文区块（tab 栏之后那 vpHeight 行）由「viewport + 滚动条 + dashboard」拼成，必须严格铺满。
		if i >= 1 && i <= vpHeight && w != termW {
			t.Errorf("%s: 正文第 %d 行宽 %d != termWidth %d\n  前120rune: %q",
				label, i-1, w, termW, trimPreview(stripANSI(line)))
		}
	}
}

func auditViewportViewPadded(t *testing.T, label string, m *model) {
	t.Helper()
	w := m.viewport.Width()
	for i, line := range strings.Split(m.cachedViewportView, "\n") {
		if got := lipgloss.Width(line); got != w {
			t.Errorf("%s: cachedViewportView 第 %d 行宽 %d != viewport.Width()=%d\n  前120rune: %q",
				label, i, got, w, trimPreview(stripANSI(line)))
		}
	}
}

// auditContentPartsWithinInner 断言每个条目的渲染结果都没越内宽，并且就是按当前内宽渲染的。
func auditContentPartsWithinInner(t *testing.T, label string, m *model) {
	t.Helper()
	inner := m.viewportInnerWidth()
	if want := m.viewport.Width() - m.viewport.Style.GetHorizontalFrameSize(); inner != want {
		t.Fatalf("%s: viewportInnerWidth()=%d，但 viewport.Width()-frame=%d", label, inner, want)
	}
	for i := range m.logEntries {
		part := ""
		if i < len(m.contentParts) {
			part = m.contentParts[i]
		}
		for j, line := range strings.Split(part, "\n") {
			if w := lipgloss.Width(line); w > inner {
				e := &m.logEntries[i]
				t.Errorf("%s: 条目[%d] eventType=%q tool=%q 第 %d 行宽 %d > 正文内宽 %d（超出 %d 列）\n  前120rune: %q",
					label, i, e.eventType, e.toolName, j, w, inner, w-inner, trimPreview(stripANSI(line)))
				break
			}
		}
		if i < reproFillerCount {
			continue // 填充条目只需守住列宽，不查缓存一致性
		}
		// 渲染缓存必须与"按当前内宽现渲染"逐字相同：不一致说明 contentParts 还是旧宽度留下的成品
		// （那种成品会被出口裁剪成合规宽度，看着"没超宽"，实际内容已被砍掉一截）。
		if want := m.renderSingleEntry(&m.logEntries[i], inner); part != want {
			t.Errorf("%s: 条目[%d] eventType=%q 的 contentParts 不是按当前内宽 %d 渲染的（缓存陈旧）\n---- got ----\n%q\n---- want ----\n%q",
				label, i, m.logEntries[i].eventType, inner, trimPreview(stripANSI(part)), trimPreview(stripANSI(want)))
		}
	}
}

// auditNoViewportCut 断言喂给 viewport 的窗口一行都没被 ansi.Cut 切掉：
// viewport 每行的形态是"1 列左内边距 + 内容（裁到内宽、右侧补空格）"，
// 所以去掉那一列内边距与补齐用的右空格之后，可见内容必须与窗口原文逐字一致。
func auditNoViewportCut(t *testing.T, label string, m *model) {
	t.Helper()
	body := m.computeBodyLayout(m.bodyTotalLines())
	window := strings.Split(m.bodyText(m.body.top, body.height), "\n")
	visible := strings.Split(m.cachedViewportView, "\n")
	for i, ln := range window {
		if i >= len(visible) {
			t.Errorf("%s: cachedViewportView 只有 %d 行，窗口有 %d 行", label, len(visible), len(window))
			break
		}
		want := strings.TrimRight(stripANSI(ln), " ")
		got := strings.TrimRight(stripANSI(visible[i]), " ")
		// 去掉 viewport 自己加的 1 列左内边距（Padding(0,1)）。
		got = strings.TrimPrefix(got, " ")
		if got != want {
			t.Errorf("%s: 窗口第 %d 行被 viewport 截断/改写\n---- 窗口 ----\n%q\n---- 可见 ----\n%q",
				label, i, trimPreview(want), trimPreview(got))
		}
	}
}

func auditGlamourTracksInner(t *testing.T, label string, m *model) {
	t.Helper()
	inner := m.viewportInnerWidth()
	if m.glamourRenderer == nil {
		t.Fatalf("%s: glamour 渲染器不见了", label)
	}
	if want := markdownRenderWidth(inner); m.glamourWidth != want {
		t.Errorf("%s: glamour 折行宽度 %d 未跟上正文内宽 %d（want %d）", label, m.glamourWidth, inner, want)
	}
	if m.glamourWidth > inner {
		t.Errorf("%s: glamour 折行宽度 %d > 正文内宽 %d", label, m.glamourWidth, inner)
	}
}

// compactWhitespace 去掉全部空白（换行、空格）：折行会把收尾标记拆到两行上，
// 想断言"内容还在"就得先把折行还原。
func compactWhitespace(s string) string { return strings.Join(strings.Fields(s), "") }

func trimPreview(s string) string {
	runes := []rune(s)
	if len(runes) > 120 {
		runes = runes[:120]
	}
	return string(runes)
}

// TestDashboardOverlapRepro 主闸门：dashboard + 滚动条同时在场时，
// 9 类条目的渲染结果都不许超过正文内宽，View() 也不许顶出 termWidth。
func TestDashboardOverlapRepro(t *testing.T) {
	scenarios := dashboardOverlapScenarios()
	if len(scenarios) < 9 {
		t.Fatalf("场景被人删了？只有 %d 类条目，闸门要求至少 9 类", len(scenarios))
	}

	for _, termW := range []int{120, 140} {
		termH := 40
		for _, stale := range []bool{false, true} {
			for _, sc := range scenarios {
				label := fmt.Sprintf("w=%d h=%d glamour=%s/%s", termW, termH, glmName(stale), sc.name)
				t.Run(label, func(t *testing.T) {
					m := chromeTestModel(t, termW, termH)
					runningWithDashboard(m)
					seedRealisticFill(m, reproFillerCount) // 撑出滚动条列：正文列宽 = termWidth - 1 - 50
					if stale {
						staleGlamour(m, termW)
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
					if body.scrollbarCol == 0 {
						t.Fatalf("%s: 夹具失效，正文没有溢出（撑不出滚动条列）", label)
					}

					auditContentPartsWithinInner(t, label, m)
					auditViewWidths(t, label, view, termW, body.height)
					auditViewportViewPadded(t, label, m)
					auditNoViewportCut(t, label, m)
					auditGlamourTracksInner(t, label, m)

					// 内容完整性：收尾标记必须还在渲染结果里（抓"裁剪到合规但内容丢了"）。
					if sc.marker != "" {
						// 折行会在标记中间断行（markdown / 硬折行都会），所以比对前把空白全部去掉。
						payload := compactWhitespace(stripANSI(strings.Join(m.contentParts[reproFillerCount:], "\n")))
						if !strings.Contains(payload, compactWhitespace(sc.marker)) {
							runes := []rune(payload)
							tail := runes
							if len(tail) > 200 {
								tail = tail[len(tail)-200:]
							}
							t.Errorf("%s: 载荷条目的收尾标记 %q 不见了（内容被截断）\n  渲染结果共 %d rune，末尾 200 rune:\n%s",
								label, sc.marker, len(runes), string(tail))
						}
					}
					if !strings.Contains(stripANSI(m.cachedViewportView), reproTailMarker) {
						t.Errorf("%s: 贴底后缓存视图里看不到尾标记 %q —— 正文被顶出视口",
							label, reproTailMarker)
					}
				})
			}
		}
	}
}

func glmName(stale bool) string {
	if stale {
		return "stale(termW-10)"
	}
	return "synced"
}

// TestDashboardOverlap_DashboardToggleSyncsMarkdown 钉住"dashboard 出现/消失不触发 WindowSizeMsg"
// 这条路径：正文列宽变了，glamour 折行宽度与渲染缓存必须跟着重算，markdown 不许再被切。
func TestDashboardOverlap_DashboardToggleSyncsMarkdown(t *testing.T) {
	const termW, termH = 140, 45

	m := chromeTestModel(t, termW, termH)
	m.dashboardCollapsed = false
	m.taskRunning = false // dashboard 此时不可见：无任务、无用量、无 timeline
	seedRealisticFill(m, reproFillerCount)

	body := strings.Join([]string{
		"### 一段会被重新折行的 markdown",
		"",
		strings.Repeat("这是一段很长的中文正文用来验证列宽变化后 markdown 会重新折行。", 6),
		"",
		reproLongURL,
		"",
		reproTailWord,
	}, "\n")
	m = feedEvent(m, buildEvent("ai_response", "director", body))
	m.bodyGotoBottom()

	t.Run("no_dashboard", func(t *testing.T) {
		m.View()
		if m.dashboardVisible() {
			t.Fatalf("夹具失效：此时 dashboard 应该不可见（width=%d）", m.dashboardWidth())
		}
		auditContentPartsWithinInner(t, "no_dashboard", m)
		auditViewWidths(t, "no_dashboard", m.View().Content, termW, m.computeBodyLayout(m.bodyTotalLines()).height)
		auditNoViewportCut(t, "no_dashboard", m)
		auditGlamourTracksInner(t, "no_dashboard", m)
	})
	wideGlamour := m.glamourWidth
	wideInner := m.viewportInnerWidth()

	t.Run("dashboard_appears", func(t *testing.T) {
		runningWithDashboard(m) // taskRunning=false→true + token usage：内宽立即变小，不发 WindowSizeMsg
		m.viewportViewValid = false
		m.invalidateFooterCache()
		m.bodyGotoBottom()

		m.View()
		if m.dashboardWidth() != dashboardPanelWidth {
			t.Fatalf("夹具失效：dashboard 应可见（dashboardWidth=%d）", m.dashboardWidth())
		}
		inner := m.viewportInnerWidth()
		if inner >= wideInner {
			t.Fatalf("夹具失效：dashboard 出现后正文内宽应变窄（%d → %d）", wideInner, inner)
		}

		auditContentPartsWithinInner(t, "dashboard_appears", m)
		auditViewWidths(t, "dashboard_appears", m.View().Content, termW, m.computeBodyLayout(m.bodyTotalLines()).height)
		auditViewportViewPadded(t, "dashboard_appears", m)
		auditNoViewportCut(t, "dashboard_appears", m)
		auditGlamourTracksInner(t, "dashboard_appears", m)
		if m.glamourWidth == wideGlamour {
			t.Errorf("dashboard 出现后 glamour 仍停在旧折行宽度 %d（内宽已从 %d 变到 %d）",
				wideGlamour, wideInner, inner)
		}
		payload := stripANSI(strings.Join(m.contentParts[reproFillerCount:], "\n"))
		if !strings.Contains(payload, reproTailWord) {
			t.Errorf("dashboard 出现后 markdown 收尾标记 %q 不见了（内容被截断）", reproTailWord)
		}
	})

	t.Run("dashboard_collapses", func(t *testing.T) {
		m.dashboardCollapsed = true
		m.invalidateFooterCache()
		m.viewportViewValid = false
		m.bodyGotoBottom()

		m.View()
		if m.dashboardWidth() != 0 {
			t.Fatalf("夹具失效：dashboard 应已收起（dashboardWidth=%d）", m.dashboardWidth())
		}
		auditContentPartsWithinInner(t, "dashboard_collapses", m)
		auditViewWidths(t, "dashboard_collapses", m.View().Content, termW, m.computeBodyLayout(m.bodyTotalLines()).height)
		auditNoViewportCut(t, "dashboard_collapses", m)
		auditGlamourTracksInner(t, "dashboard_collapses", m)
		if m.glamourWidth != wideGlamour && m.glamourWidth == markdownRenderWidth(m.viewportInnerWidth()) {
			t.Logf("glamour 折行宽度回到 %d（内宽 %d）", m.glamourWidth, m.viewportInnerWidth())
		}
	})
}
