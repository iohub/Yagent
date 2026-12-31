package tui

import (
	"strings"

	"yagent/internal/tui/components"

	tea "charm.land/bubbletea/v2"
)

// keepListening 覆盖层模式（全屏 timeline / thinklink、历史、恢复选择器）消费掉一条
// 事件后补回监听：listenForEvents 是一次性 cmd，本轮不接替，通道里后续到达的事件就
// 再没人读，退出覆盖层后主界面永远停在旧内容上（少掉的几条只能等历史恢复）。
//
// 只补"事件被消费"这一种：按键、resize 都不动用那个 pending cmd，给它们补会让
// 监听者按按键次数线性堆积成一堆阻塞的 goroutine。
func (m *model) keepListening(cmd tea.Cmd, msg tea.Msg) tea.Cmd {
	if cmd != nil || !m.taskRunning {
		return cmd
	}
	if _, ok := msg.(taskEventMsg); ok {
		return listenForEvents(m.eventCh)
	}
	return cmd
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// Ctrl+Z: suspend the program (SIGTSTP) and return to the shell.
	// Intercepted globally — before all mode guards (dialog/timeline/history) —
	// so suspension works from any UI state.
	if keyMsg, ok := msg.(tea.KeyMsg); ok && keyMsg.String() == "ctrl+z" {
		return m, tea.Suspend
	}

	// fork 的前缀读结果在任何守卫之前落地（thinklink 全屏那条路由除外：它自己接这一条，
	// 因为要先退出全屏再开新 tab，见 thinklinkFullscreenUpdate）。它会撞上弹窗、timeline /
	// 求助 / 历史 / resume 覆盖层或引导向导 —— 被那些守卫的 default 吞掉，表现都一样：
	// forkPending 一挂永不清（此后每次 b 都只报"已经在进行中"），那一次 fork 无声消失。
	if fm, ok := msg.(forkRolloutMsg); ok && !m.thinklinkMode {
		m.handleForkRolloutMsg(fm)
		return m, nil
	}

	// 引导向导独占键盘（/setup、首次启动、配置坏掉时）。放在弹窗守卫之前：
	// 它是全屏模式而不是对话框，叠加优先级要与 timeline/thinklink 一致。
	if m.setupActive {
		return m.updateSetupMode(msg)
	}

	// Global popup guard: when any overlay is shown, only allow KeyMsg through.
	// taskEventMsg is allowed through so the listenForEvents chain stays alive;
	// its handler drops the event when dialogs are open but reschedules the chain.
	// tickMsg is intercepted here and the tick is re-scheduled (not processed)
	// so animations keep running without touching the hidden viewport.
	// Other non-KeyMsg events (MouseMsg, publisherReadyMsg, etc.) also keep both
	// chains alive when the task is running, to prevent permanent TUI freeze.
	// WindowSizeMsg is the exception: it goes to handleWindowSizeMsg so the open
	// dialogs get re-bounded (see the case below).
	if m.dialogStack != nil && m.dialogStack.Len() > 0 {
		if _, ok := msg.(tea.KeyMsg); !ok {
			switch msg := msg.(type) {
			case taskEventMsg:
				// Let through — the handler's defensive check keeps chains alive
			case taskCompleteMsg:
				// taskRunning 唯一的清零点：弹窗期间吞掉它，界面就永久卡在"运行中"
				// （最终答案也不会落地）。与 timeline/history/thinklink 全屏同样透传给 handler。
				return m.handleTaskCompleteMsg(msg)
			case tea.WindowSizeMsg:
				// 终端 resize 不能像其它非按键消息那样丢在 default 里：
				// ① 栈内对话框的 bounds 是入栈前的快照，handleWindowSizeMsg 里会
				//    按新尺寸广播（DialogStack.SetBounds），不广播则高度预算/列宽
				//    停在旧终端上 —— 变小溢出/截断、变大留空档，得重开面板才生效；
				// ② termWidth/termHeight 也要落地，否则 Overlay 还在旧尺寸里居中，
				//    面板关掉后主界面也继续按旧尺寸画（下一帧 View 纠正不了整屏）。
				mod, cmd := m.handleWindowSizeMsg(msg)
				if m.taskRunning {
					return mod, tea.Batch(cmd, listenForEvents(m.eventCh))
				}
				return mod, cmd
			case tickMsg:
				// Keep ticking for animation, but don't touch the viewport
				if m.taskRunning {
					return m, m.armTick()
				}
				m.stopTick()
				return m, nil
			case startupRecentsMsg:
				// 启动屏的异步取数：就地落地并发起重排，不占用任何事件链
				// （它不推进 taskRunning，也不影响对话框，放行无副作用）。
				return m.handleStartupRecentsMsg(msg)
			default:
				// MouseMsg, publisherReadyMsg, etc. (WindowSizeMsg has its own case)
				if m.taskRunning {
					return m, tea.Batch(listenForEvents(m.eventCh), m.ensureTick())
				}
				return m, nil
			}
		}
	}

	// ====== DialogStack: takes priority even over history mode ======
	if m.dialogStack != nil && m.dialogStack.Len() > 0 {
		topDialog := m.dialogStack.Top()
		if topDialog != nil {
			// Skip KeyMsg — key handling is delegated to the type switch
			// in the fifth-level KeyMsg branch to avoid double Update calls.
			if _, isKeyMsg := msg.(tea.KeyMsg); !isKeyMsg {
				// taskEventMsg must pass through to the handler below to keep the
				// listenForEvents chain alive and allow new dialogs to be opened.
				if _, isTaskEvent := msg.(taskEventMsg); !isTaskEvent {
					newComp, cmd := topDialog.Update(msg)
					if newComp != nil {
						m.dialogStack.ReplaceTop(newComp.(components.Dialog))
					}
					if cmd != nil {
						// Always keep the event chain alive alongside dialog cmd
						return m, tea.Batch(cmd, listenForEvents(m.eventCh))
					}
				}
			}
		}
	}

	// 全屏 timeline 模式：拦截所有消息，委托给全屏处理器
	if m.timelineFullscreenMode {
		mod, cmd := timelineFullscreenUpdate(msg, m)
		return mod, m.keepListening(cmd, msg)
	}

	// Thinklink 全屏模式：拦截所有消息
	if m.thinklinkMode {
		mod, cmd := thinklinkFullscreenUpdate(msg, m)
		return mod, m.keepListening(cmd, msg)
	}

	// 求助全文阅读器（ctrl+o）：拦截所有消息，与上面两个覆盖层同族。
	if m.askReaderMode {
		mod, cmd := askReaderUpdate(msg, m)
		return mod, m.keepListening(cmd, msg)
	}

	// History mode: intercept all messages and delegate to history handler.
	// Skip when a dialog is active so dialog confirmations (e.g. delete_history_confirm)
	// can be processed by the DialogStack key handler below.
	if m.historyMode && (m.dialogStack == nil || m.dialogStack.Len() == 0) {
		mod, cmd := historyUpdate(msg, m)
		return mod, m.keepListening(cmd, msg)
	}

	// Resume mode: intercept all messages and delegate to resume handler.
	// Skip when a dialog is active (same guard as history mode above).
	if m.resumeMode && (m.dialogStack == nil || m.dialogStack.Len() == 0) {
		mod, cmd := resumeUpdate(msg, m)
		return mod, m.keepListening(cmd, msg)
	}

	switch msg := msg.(type) {
	case tickMsg:
		return m.handleTickMsg(msg)
	case tea.WindowSizeMsg:
		return m.handleWindowSizeMsg(msg)
	case publisherReadyMsg:
		return m.handlePublisherReadyMsg(msg)
	case tea.MouseMsg:
		return m.handleMouseMsg(msg)
	case tea.KeyMsg:
		return m.handleKeyMsg(msg)
	case tea.ResumeMsg:
		return m, nil
	case autocompleteMsg:
		return m.handleAutocompleteMsg(msg)
	case taskEventMsg:
		return m.handleTaskEventMsg(msg)
	case taskCompleteMsg:
		return m.handleTaskCompleteMsg(msg)
	case startupRecentsMsg:
		// 启动屏右卡的异步取数（Init 里发起）。不在弹窗守卫里放行的话，
		// 恰好在弹窗打开时返回就会被 default 吞掉，右卡永远停在空态。
		return m.handleStartupRecentsMsg(msg)
	}

	// Handle fzf file selection
	if msg, ok := msg.(fzfFileSelectedMsg); ok {
		if msg.path != "" {
			currentVal := m.input.Value()
			// Find the last @ and insert the file path after it
			lastAt := strings.LastIndex(currentVal, "@")
			if lastAt >= 0 {
				newVal := currentVal[:lastAt+1] + msg.path + " " + currentVal[lastAt+1:]
				m.input.SetValue(newVal)
			}
		}
		return m, nil
	}

	// Handle text input
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.invalidateFooterCache()
	return m, cmd
}
