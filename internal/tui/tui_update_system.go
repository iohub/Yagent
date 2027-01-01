package tui

import (
	"time"

	"yagent/internal/tui/components"

	tea "charm.land/bubbletea/v2"
)

// ─────────────────────────────────────────────────────────────────────────────
// tick 链唯一性守卫
//
// 不变量：任一时刻，一个 model 上最多只应有一条活跃的 tick 链。否则每 100ms
// 会收到 N 个 tickMsg，动画按"被调用次数"而非真实时间推进（表现为"忽快"）
// 并浪费大量 CPU。
//   · 会再产生 tickMsg 的地方     → armTick()
//   · tickMsg 处理器决定不再续期处  → stopTick()
//   · 非 tick 消息想补链的地方      → ensureTick()
// ─────────────────────────────────────────────────────────────────────────────

// armTick 续期 tick 链：仅由处理 tickMsg 的分支调用，保证链继续。
func (m *model) armTick() tea.Cmd {
	m.tickStarted = true
	return tickCmd()
}

// stopTick 标记 tick 链已结束：处理 tickMsg 却不再续期时调用。
func (m *model) stopTick() {
	m.tickStarted = false
}

// ensureTick 幂等补链：非 tick 消息想让动画继续时调用；已有链在跑时返回 nil。
func (m *model) ensureTick() tea.Cmd {
	if m.tickStarted {
		return nil
	}
	return m.armTick()
}

// ─────────────────────────────────────────────────────────────────────────────
// handleTickMsg — 原 Update case tickMsg 提取
// ─────────────────────────────────────────────────────────────────────────────

func (m *model) handleTickMsg(msg tickMsg) (tea.Model, tea.Cmd) {
	// 暂停结算要在早退之前：闸门按下时 taskRunning 仍为真，tick 不会停，
	// 而 total 必须在这一拍就被扣住（根 AGENTS.md §11 坑 17：暂停不是取消）。
	m.accountPause(time.Now())

	// 流式节流缓冲的超时检查只有 tick 能驱动（chunk 自己到得勤，流一停就没了），
	// 放在 idle 早退之前：落地后 viewportDirty 变 true，本轮自然会把尾巴渲染出来。
	m.flushStreamBuffers(aiChunkFlushInterval)

	// Stop tick early when idle: avoids unnecessary View() calls that cause flicker
	// hasDirtyEntries 也要问：流式追加的重排可能被合并窗口推迟，tick 一停就没人再触发它。
	if !m.activeAnim && !m.taskRunning && !m.viewportDirty && !m.hasDirtyEntries() {
		m.stopTick()
		return m, nil
	}

	animChanged := m.anim.Tick()

	if m.taskRunning {
		// 状态栏里的 elapsed 是秒级文本：整秒一变就作废缓存，否则 animChanged=false 的
		// 那一拍会原样返回上一秒的字符串。
		if sec := int(m.latency.elapsed(time.Now()).Seconds()); sec != m.statusBarElapsedSec {
			m.statusBarElapsedSec = sec
			m.statusBarValid = false
		}
	}

	if m.activeAnim || m.taskRunning {
		// Only rebuild status bar cache when animation actually changed
		// or when taskRunning first becomes true (status bar shows RUN mode)
		if animChanged || !m.statusBarValid {
			m.cachedStatusBar = m.renderAirlineStatusBar()
			m.statusBarValid = true
		}

		// Only update viewport content if animation changed and there are
		// visible animated entries. Skip the expensive re-render + SetContent
		// when the progress bar position didn't move.
		if m.activeAnim && animChanged {
			visStart, visEnd := m.visibleEntryIndices()
			hasVisibleAnim := false

			// Invalidate cache only for visible running entries
			for i := visStart; i <= visEnd && i < len(m.logEntries); i++ {
				entry := &m.logEntries[i]
				if entry.toolEntry != nil && entry.toolEntry.Status == ToolStatusRunning {
					entry.clearRenderCache()
					hasVisibleAnim = true
				} else if entry.eventType == "llm_call_start" && entry.isToolRunning {
					entry.clearRenderCache()
					hasVisibleAnim = true
				}
			}

			if hasVisibleAnim {
				// Re-render only the visible animated entries
				width := m.viewportInnerWidth()
				for i := visStart; i <= visEnd && i < len(m.logEntries); i++ {
					entry := &m.logEntries[i]
					if (entry.toolEntry != nil && entry.toolEntry.Status == ToolStatusRunning) ||
						(entry.eventType == "llm_call_start" && entry.isToolRunning) {
						m.setEntryContent(i, m.renderSingleEntry(entry, width))
					}
				}
				// setEntryContent 已经把行索引标脏，这里只落地可见区间
				m.bodySync()
				m.updateViewportCache()
			}
		}
	}
	// 修复：任何状态下都处理 viewportDirty（不再依赖 activeAnim/taskRunning），
	// 确保任务结束（taskRunning=false）后最后一次内容更新也能触发 rebuildViewportScrollLock
	// 自动滚动到底部，避免最后一条 agent 消息尾部在视口之外（渲染不全）。
	if m.viewportDirty && !m.activeAnim {
		m.rebuildViewportScrollLock()
		m.viewportDirty = false
	}

	return m, m.armTick()
}

// ─────────────────────────────────────────────────────────────────────────────
// handleWindowSizeMsg — 原 Update case tea.WindowSizeMsg 提取
// ─────────────────────────────────────────────────────────────────────────────

func (m *model) handleWindowSizeMsg(msg tea.WindowSizeMsg) (tea.Model, tea.Cmd) {
	m.termWidth = msg.Width
	m.termHeight = msg.Height
	// 打开中的对话框也要按新尺寸重算：它们的 bounds 是入栈前的快照，不广播的话
	// 高度预算/列宽停在旧终端上（变小溢出、变大留空档，必须重开面板才生效）。
	// 弹窗守卫（tui_update.go）把面板打开期间的 WindowSizeMsg 也送到这里，
	// 所以"面板开着改终端大小"同样立即生效。
	if m.dialogStack != nil {
		m.dialogStack.SetBounds(msg.Width, msg.Height)
	}
	// 先作废 footer 缓存再算视口尺寸：行高是从 footer 反推的，拿旧终端的缓存算
	// 会得到另一个行数，View 随即纠正宽度、整段正文白渲染一遍。
	m.invalidateFooterCache()
	m.input.SetWidth(m.computeFieldWidth())
	m.resizeViewport()
	m.invalidateRenderedCache()
	m.viewportDirty = true
	m.rebuildViewportScrollLock()
	// 始终启动/重启 tick 循环（空闲时 tick 会自动停止）
	if m.layoutEngine != nil {
		m.layoutEngine.Resize(msg.Width, msg.Height)
	}

	// 更新所有 sessionTab 的 viewport 尺寸（后台标签页没有自己的 dashboard 状态，
	// 只能按当前口径算；切过去时 View 会再校正一次宽度）
	for _, tab := range m.sessionTabs {
		l := m.computeBodyLayout(tab.viewport.TotalLineCount())
		tab.viewport.SetWidth(l.contentWidth)
		tab.viewport.SetHeight(l.height)
		tab.needFullRebuild = true
	}

	return m, m.ensureTick()
}

// ─────────────────────────────────────────────────────────────────────────────
// handlePublisherReadyMsg — 原 Update case publisherReadyMsg 提取
// ─────────────────────────────────────────────────────────────────────────────

func (m *model) handlePublisherReadyMsg(msg publisherReadyMsg) (tea.Model, tea.Cmd) {
	m.publisher = msg.publisher
	return m, nil
}

// ─────────────────────────────────────────────────────────────────────────────
// mouseWheelLines 是滚轮一格的行数（与 bubbles viewport 的默认值一致）。
const mouseWheelLines = 3

// handleMouseMsg — 原 Update case tea.MouseMsg 提取
// ─────────────────────────────────────────────────────────────────────────────

func (m *model) handleMouseMsg(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if m.mouseHandler != nil {
		action, x, y := m.mouseHandler.Detect(msg)
		switch action {
		case components.MouseScrollUp:
			m.bodyScrollBy(-mouseWheelLines)
			m.updateViewportCache()
			m.invalidateFooterCache()
		case components.MouseScrollDown:
			m.bodyScrollBy(mouseWheelLines)
			m.updateViewportCache()
			m.invalidateFooterCache()
		case components.MouseClick:
			// 单击：检测是否点击了弹窗按钮
			m.handleMouseClick(x, y)
		case components.MouseDoubleClick:
			// 双击：选词（暂时占位）
			_ = x
			_ = y
		case components.MouseTripleClick:
			// 三击：选行（暂时占位）
			_ = x
			_ = y
		case components.MouseDragStart:
			// 拖拽开始（暂时占位）
		case components.MouseDragMove:
			// 拖拽移动（暂时占位）
		case components.MouseDragEnd:
			// 拖拽结束（暂时占位）
		}
	}
	return m, nil
}

// handleMouseClick 处理鼠标点击事件
func (m *model) handleMouseClick(x, y int) {
	// 检查是否点击了弹窗中的按钮
	// 简化实现：记录点击位置，等待后续扩展
	_ = x
	_ = y
}
