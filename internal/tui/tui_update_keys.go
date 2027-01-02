package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"yagent/internal/tui/components"

	tea "charm.land/bubbletea/v2"
)

func isModelTargetTool(target string) bool {
	return target == "deepthinking" || target == "design"
}

func (m *model) handleKeyMsg(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// Hint line is one-shot: any keystroke yields to this operation's own result
	// (including new setInfoMsg), no timer needed to guarantee it won't linger at bottom.
	if m.infoMsg != "" {
		m.infoMsg = ""
		m.invalidateFooterCache()
	}

	if m.dialogStack != nil && m.dialogStack.Len() > 0 {
		if model, cmd, handled := m.handleDialogStackKey(msg); handled {
			return model, cmd
		}
	}
	// Ask panel takes priority over edit/normal mode: when focus is on option list it consumes all keys (otherwise typing "hello"
	// would mis-trigger direct-select or leak into input box leaving an unintended answer draft).
	// ctrl+c / ctrl+z not claimed in table, still fall through to global quit and suspend below.
	if handled, cmd := m.handleAskKey(msg.String()); handled {
		return m, cmd
	}
	if m.commandMode {
		return m.handleCommandModeKey(msg)
	}
	return m.handleEditModeKey(msg)
}

func (m *model) handleDialogStackKey(msg tea.KeyMsg) (tea.Model, tea.Cmd, bool) {
	top := m.dialogStack.Top()
	if top == nil {
		return m, nil, false
	}

	key := msg.String()

	if key == "ctrl+c" {
		m.saveAndFlushTaskMemory()
		m.quitting = true
		return m, tea.Quit, true
	}

	switch d := top.(type) {
	case *components.QuitConfirmDialog:
		_, cmd := d.Update(msg)
		if cmd != nil {
			return m, cmd, true
		}

		switch key {
		case "enter", "y", "Y":
			if d.GetConfirmed() {
				if d.ID() == "quit_confirm" || d.ID() == "quit_confirm_dialog" {
					m.saveAndFlushTaskMemory()
					m.quitting = true
					m.cleanupDebounceTimer()
					return m, tea.Quit, true
				}
				if d.ID() == "delete_history_confirm" {
					taskID := m.pendingDeleteTaskID
					m.pendingDeleteTaskID = ""
					m.dialogStack.Pop()
					return m, confirmDeleteHistoryEntryByID(m, taskID), true
				}
				if m.currentTask != nil && m.currentTask.CancelFunc != nil {
					m.taskCancelled = true
					m.taskRunning = false
					m.currentAgent = ""
					m.currentTask.CancelFunc()
					if m.assistant != nil {
						m.assistant.CloseIdleConnections()
					}
					m.logEntries = append(m.logEntries, logEntry{
						timestamp: time.Now(),
						eventType: "status",
						content:   "Task cancelled by user",
					})
					m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
					m.invalidateFooterCache()
					m.cachedStatusBar = m.renderAirlineStatusBar()
				}
			}
			m.dialogStack.Pop()
			return m, nil, true
		case "esc", "n", "N":
			d.SetConfirmed(false)
			d.SelectedIndex = 0
			m.dialogStack.Pop()
			return m, nil, true
		}
		return m, nil, true

	case *components.ResumeDialog:
		_, cmd := d.Update(msg)
		if cmd != nil {
			return m, cmd, true
		}

		switch key {
		case "enter", "y", "Y":
			confirmed := d.GetConfirmed()
			choice := d.Choice()
			m.dialogStack.Pop()
			if !confirmed || m.currentTask == nil || m.taskRunning {
				return m, nil, true
			}
			// Chose "resume from <agent> step <n>": this round lets the stopped delegation finish,
			// instead of sending task description back to Director to rethink. Resume itself doesn't call model,
			// so picking this option has deterministic cost (§6.3).
			// Other tier (resume from Director) must clear this signpost — leaving it,
			// next follow-up would think user still "resume from sub-agent", submitting same replay result again.
			if choice != components.ResumeChoiceAgent {
				m.resumedDelegationPath = ""
			}
			return m, m.submitFollowUp(buildResumeContinuationPrompt(d)), true
		case "esc", "n", "N":
			d.SetConfirmed(false)
			m.dialogStack.Pop()
			return m, nil, true
		}
		return m, nil, true

	case *components.AgentSelectDialog:
		_, cmd := d.Update(msg)
		if cmd != nil {
			return m, cmd, true
		}
		if d.Selected != "" {
			target := d.Selected
			// Setting: LLM call timeout. After target selector opens timeout dialog, not provider selector.
			if target == timeoutTarget {
				m.dialogStack.Pop()
				return m, m.showTimeoutDialog(), true
			}
			// Setting: compression threshold ([compression] two keys). Same — must early return, don't fall into provider selector.
			if target == compressionTarget {
				m.dialogStack.Pop()
				return m, m.showCompressionDialog(), true
			}
			// Setting: OTel trace body reporting tier ([telemetry] content). Same — must early return.
			if target == telemetryContentTarget {
				m.dialogStack.Pop()
				return m, m.showTelemetryContentDialog(), true
			}
			if target == "global" {
				m.pendingModelTarget = ""
			} else {
				m.pendingModelTarget = target
			}
			m.dialogStack.Pop()
			var currentProv string
			switch {
			case target == "global":
				currentProv = m.currentProvider
			case isModelTargetTool(target):
				currentProv, _ = m.assistant.GetToolProviderInfo(target)
			default:
				currentProv, _ = m.assistant.GetAgentProvider(target)
			}
			clientCfg := m.assistant.GetClient().Config
			providers := clientCfg.GetProviderNames()
			options := make([]components.ModelOption, 0, len(providers))
			for _, p := range providers {
				opt := components.ModelOption{Provider: p, Context: contextWindowFromCfg(clientCfg, p)}
				if provCfg, err := clientCfg.GetProvider(p); err == nil {
					opt.Model = provCfg.Model
				}
				options = append(options, opt)
			}
			providerDialog := components.NewModelSelectDialog(options, currentProv)
			providerDialog.SetBounds(m.termWidth, m.termHeight)
			m.dialogStack.Push(providerDialog)
			return m, nil, true
		}
		switch key {
		case "enter", " ", "esc", "q", "Q":
			d.Selected = ""
			m.dialogStack.Pop()
			return m, nil, true
		}
		return m, nil, true

	case *components.ModelSelectDialog:
		_, cmd := d.Update(msg)
		if cmd != nil {
			return m, cmd, true
		}
		if d.Selected != "" {
			persist := d.Persist
			providers := m.assistant.GetClient().Config.GetProviderNames()
			found := false
			for _, p := range providers {
				if p == d.Selected {
					found = true
					break
				}
			}
			if !found {
				m.logEntries = append(m.logEntries, logEntry{
					timestamp: time.Now(),
					eventType: "status",
					content:   fmt.Sprintf("Unknown provider: %s", d.Selected),
				})
				m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
				m.dialogStack.Pop()
				return m, nil, true
			}
			target := m.pendingModelTarget
			m.pendingModelTarget = ""
			switch {
			case isModelTargetTool(target):
				if err := m.assistant.SetToolProvider(target, d.Selected); err != nil {
					m.logEntries = append(m.logEntries, logEntry{
						timestamp: time.Now(),
						eventType: "error",
						content:   fmt.Sprintf("Failed to set tool provider: %v", err),
					})
					m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
				} else {
					_, modelName := m.assistant.GetToolProviderInfo(target)
					m.logEntries = append(m.logEntries, logEntry{
						timestamp: time.Now(),
						eventType: "status",
						content:   fmt.Sprintf("Set tool '%s' provider to: %s (model: %s)", target, d.Selected, modelName),
					})
					m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
				}
			case target != "":
				if err := m.assistant.SetAgentProvider(target, d.Selected); err != nil {
					m.logEntries = append(m.logEntries, logEntry{
						timestamp: time.Now(),
						eventType: "error",
						content:   fmt.Sprintf("Failed to set agent provider: %v", err),
					})
					m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
				} else {
					_, modelName := m.assistant.GetAgentProvider(target)
					m.logEntries = append(m.logEntries, logEntry{
						timestamp: time.Now(),
						eventType: "status",
						content:   fmt.Sprintf("Set agent '%s' provider to: %s (model: %s)", target, d.Selected, modelName),
					})
					m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
				}
			default:
				if err := m.assistant.SwitchProvider(d.Selected); err != nil {
					m.logEntries = append(m.logEntries, logEntry{
						timestamp: time.Now(),
						eventType: "error",
						content:   fmt.Sprintf("Failed to switch provider: %v", err),
					})
					m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
				} else {
					// Get actual effective engine, not config's default provider: SwitchProvider only swaps
					// Client.Engine, doesn't touch config, so GetCurrentProviderInfo would report old model.
					modelName := ""
					if eng := m.assistant.GetClient().DefaultEngine(); eng != nil {
						modelName = eng.Model()
					}
					m.currentProvider = d.Selected
					m.currentModel = modelName
					m.refreshContextWindow()
					m.invalidateFooterCache()
					m.logEntries = append(m.logEntries, logEntry{
						timestamp: time.Now(),
						eventType: "status",
						content:   fmt.Sprintf("Switched global provider to: %s (model: %s)", d.Selected, modelName),
					})
					m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
				}
			}
			if persist {
				kind, name := "global", ""
				switch {
				case isModelTargetTool(target):
					kind, name = "tool", target
				case target != "":
					kind, name = "agent", target
				}
				if err := m.assistant.GetClient().PersistProviderChoice(kind, name, d.Selected); err != nil {
					m.logEntries = append(m.logEntries, logEntry{
						timestamp: time.Now(),
						eventType: "error",
						content:   fmt.Sprintf("Failed to save provider to config file: %v", err),
					})
					m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
				} else {
					m.logEntries = append(m.logEntries, logEntry{
						timestamp: time.Now(),
						eventType: "status",
						content:   fmt.Sprintf("Saved provider '%s' to config file", d.Selected),
					})
					m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
				}
			}
			m.dialogStack.Pop()
			return m, nil, true
		}
		switch key {
		case "enter", " ", "esc", "q", "Q":
			d.Selected = ""
			m.dialogStack.Pop()
			return m, nil, true
		}
		return m, nil, true

	case *components.ProfileSelectDialog:
		// Same shape as ModelSelectDialog: let component consume keys first, see if it yields confirmation.
		_, cmd := d.Update(msg)
		if cmd != nil {
			return m, cmd, true
		}
		if d.Confirmed && d.Selected != "" {
			selected := d.Selected
			m.dialogStack.Pop()
			// Pop first then persist: applyProfileSelection writes one pref file + one infoMsg,
			// if it panics (shouldn't), stack shouldn't retain an already-used dialog.
			m.applyProfileSelection(selected)
			return m, nil, true
		}
		switch key {
		case "enter", "esc", "q", "Q":
			// Reaching here means list was empty on enter (Confirmed not set), or user cancelled.
			// esc/q/Q already cleared Selected in Update, this just handles pop.
			d.Selected = ""
			m.dialogStack.Pop()
			return m, nil, true
		}
		return m, nil, true

	case *components.RoutingDialog:
		_, cmd := d.Update(msg)
		if cmd != nil {
			return m, cmd, true
		}
		if d.Selected != "" {
			mode := d.Selected
			persist := d.Persist
			logStatus := func(kind, content string) {
				m.logEntries = append(m.logEntries, logEntry{timestamp: time.Now(), eventType: kind, content: content})
				m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
			}
			if err := m.assistant.SetRoutingMode(mode); err != nil {
				logStatus("error", fmt.Sprintf("Failed to switch routing mode: %v", err))
			} else {
				snap := m.assistant.GetRouteSnapshot()
				m.autoRouting = snap.Enabled
				line := "Routing mode set to " + strings.ToUpper(mode)
				switch {
				case snap.Enabled:
					// Tiers index: 0=fast, 1=balanced, 2=high
					line += fmt.Sprintf(" — high: %s (%.1f) · balanced: %s (%.1f) · fast: %s (%.1f)",
						snap.Tiers[2].Model, snap.Tiers[2].Score,
						snap.Tiers[1].Model, snap.Tiers[1].Score,
						snap.Tiers[0].Model, snap.Tiers[0].Score)
				case snap.Reason != "":
					line += " — auto unavailable: " + snap.Reason
				}
				logStatus("status", line)
				if persist {
					if err := m.assistant.PersistRoutingMode(mode); err != nil {
						logStatus("error", fmt.Sprintf("Failed to save routing mode to config: %v", err))
					} else {
						logStatus("status", fmt.Sprintf("Saved routing mode '%s' to config file", mode))
					}
				}
				m.invalidateFooterCache()
			}
			m.dialogStack.Pop()
			return m, nil, true
		}
		switch key {
		case "esc", "q", "Q":
			d.Selected = ""
			m.dialogStack.Pop()
			return m, nil, true
		}
		return m, nil, true

	case *components.LLMTimeoutDialog:
		_, cmd := d.Update(msg)
		if cmd != nil {
			return m, cmd, true
		}
		// Non-empty Selected = user confirmed preset: apply (Space persists) then close.
		if d.Selected != "" {
			dur, err := time.ParseDuration(d.Selected)
			if err == nil {
				m.applyLLMTimeout(dur, d.Persist)
			}
			m.dialogStack.Pop()
			return m, nil, true
		}
		switch key {
		case "esc", "q", "Q":
			d.Selected = ""
			m.dialogStack.Pop()
			return m, nil, true
		}
		return m, nil, true

	case *components.CompressionDialog:
		_, cmd := d.Update(msg)
		if cmd != nil {
			return m, cmd, true
		}
		// Saved = user pressed Enter: write back config.toml (effective next start) then close.
		if d.Saved {
			m.applyCompression(d.Threshold, d.KeepTokens)
			m.dialogStack.Pop()
			return m, nil, true
		}
		switch key {
		case "esc", "q", "Q":
			m.dialogStack.Pop()
			return m, nil, true
		}
		return m, nil, true

	case *components.TelemetryContentDialog:
		_, cmd := d.Update(msg)
		if cmd != nil {
			return m, cmd, true
		}
		// Non-empty Selected = user confirmed tier: apply (Space persists) then close.
		if d.Selected != "" {
			m.applyTelemetryContent(d.Selected, d.Persist)
			m.dialogStack.Pop()
			return m, nil, true
		}
		switch key {
		case "esc", "q", "Q":
			d.Selected = ""
			m.dialogStack.Pop()
			return m, nil, true
		}
		return m, nil, true

	case *components.HelpDialog:
		switch key {
		case "esc", "i", "I", "ctrl+h":
			m.dialogStack.Pop()
			return m, nil, true
		}
		return m, nil, true

	case *components.TaskCompleteDialog:
		switch key {
		case "enter", " ", "esc":
			m.dialogStack.Pop()
			return m, nil, true
		}
		return m, nil, true
	}

	// Info panels (/skills, /mcp) claimed by interface, no more cases added to type switch above:
	// Missing a case doesn't cause compile error, but "panel can enter but not exit" (Esc along with scroll keys
	// both leak to edit mode, overlay still pressed on screen). Panels are modal read-only, so every key belongs to them.
	if panel, ok := top.(components.InfoPanel); ok {
		if panel.HandleInfoKey(msg) {
			m.dialogStack.Pop()
		}
		return m, nil, true
	}

	return m, nil, false
}

func (m *model) handleTabShortcut(key string) (bool, tea.Cmd) {
	switch key {
	case "ctrl+t":
		if m.taskRunning {
			m.setInfoMsg(langManager.GetText("TabCannotWhileRunning"))
			return true, nil
		}
		if len(m.sessionTabs) >= m.maxTabs {
			m.setInfoMsg(langManager.GetText("TabMaxReached"))
			return true, nil
		}
		return true, m.newSessionTabAction()
	case "alt+[":
		if m.taskRunning {
			m.setInfoMsg(langManager.GetText("TabCannotWhileRunning"))
			return true, nil
		}
		if m.activeSessionIdx > 0 {
			m.switchSessionTab(m.activeSessionIdx - 1)
		}
		return true, nil
	case "alt+]":
		if m.taskRunning {
			m.setInfoMsg(langManager.GetText("TabCannotWhileRunning"))
			return true, nil
		}
		if m.activeSessionIdx < len(m.sessionTabs)-1 {
			m.switchSessionTab(m.activeSessionIdx + 1)
		}
		return true, nil
	case "alt+c":
		if m.taskRunning {
			m.setInfoMsg(langManager.GetText("TabCannotWhileRunning"))
			return true, nil
		}
		m.clearCurrentSession()
		return true, nil
	case "alt+w":
		if m.taskRunning {
			m.setInfoMsg(langManager.GetText("TabCannotWhileRunning"))
			return true, nil
		}
		if len(m.sessionTabs) <= 1 {
			m.setInfoMsg(langManager.GetText("TabCloseLastBlocked"))
			return true, nil
		}
		m.closeCurrentSessionTab()
		return true, nil
	}
	if strings.HasPrefix(key, "alt+") {
		numStr := strings.TrimPrefix(key, "alt+")
		if n, err := strconv.Atoi(numStr); err == nil && n >= 1 && n <= 9 {
			if m.taskRunning {
				m.setInfoMsg(langManager.GetText("TabCannotWhileRunning"))
			} else {
				idx := n - 1
				if idx < len(m.sessionTabs) {
					m.switchSessionTab(idx)
				}
			}
			return true, nil
		}
	}
	return false, nil
}

// handleCommandModeKey handles NORMAL (vim normal mode) keys, dispatching in three layers:
// command line input → global shortcuts → movement/jump actions.
func (m *model) handleCommandModeKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := translateKey(m.cmdKeyMap, msg.String())

	// When command line active, keys go to command line first. At this point commandBuffer always starts with ":" or "/"
	// — only these two prefixes open command line, other printable chars no longer silently absorbed into buffer
	// (old implementation accumulated into buffer on any typing in normal mode).
	if m.commandBuffer != "" {
		if model, cmd, handled := m.handleCmdlineKey(key, msg); handled {
			return model, cmd
		}
	}

	if handled, cmd := m.handleTabShortcut(key); handled {
		return m, cmd
	}
	if handled, cmd := m.handleNormalGlobalKey(key); handled {
		return m, cmd
	}

	// Numeric prefix: "10j" scroll down 10 lines, "5G" jump to line 5.
	if len(key) == 1 && key[0] >= '0' && key[0] <= '9' {
		if key[0] == '0' && m.pendingCount == "" {
			return m, nil // Leading 0 is neither a count nor has horizontal scroll semantics here, ignore directly
		}
		m.pendingCount += key
		return m, nil
	}

	count := m.takeCount()

	// Two-key actions
	if m.lastKey != "" {
		combo := m.lastKey + key
		m.lastKey = ""
		if combo == "gg" {
			m.bodyGotoTop()
			m.updateViewportCache()
			m.invalidateFooterCache()
			return m, nil
		}
	}

	switch key {
	case "j", "down":
		m.bodyScrollBy(count)
	case "k", "up":
		m.bodyScrollBy(-count)
	case "f", "ctrl+f":
		m.bodyPageBy(1)
	case "b", "ctrl+b":
		m.bodyPageBy(-1)
	case "u", "ctrl+u":
		m.bodyHalfPageBy(-1)
	case "d", "ctrl+d":
		m.bodyHalfPageBy(1)
	case "G":
		if count > 1 {
			m.bodyScrollTo(count - 1)
		} else {
			m.bodyGotoBottom()
		}
	case "g":
		m.lastKey = key
		return m, nil

	case "n":
		m.searchStep(1)
		return m, nil
	case "N":
		m.searchStep(-1)
		return m, nil

	case "i", "a", "ctrl+e":
		return m, m.enterInsertMode()

	case ":", "/":
		m.commandBuffer = key
		m.resetCmdRecall()
		m.invalidateFooterCache()
		return m, nil

	case "enter":
		// Empty command line + enter: back to edit mode, like pressing enter in vim to continue input.
		return m, m.enterInsertMode()

	case "esc":
		return m, m.normalEscape()

	default:
		// Body viewport no longer consumes keys itself: scroll cursor is body.top (absolute line number),
		// letting it scroll those few lines in window would misalign with index. Scroll wheel handled in handleMouseMsg.
		return m, nil
	}

	m.updateViewportCache()
	m.invalidateFooterCache()
	return m, nil
}

// takeCount extracts and clears numeric prefix, defaults to 1 when no prefix.
func (m *model) takeCount() int {
	if m.pendingCount == "" {
		return 1
	}
	n, err := strconv.Atoi(m.pendingCount)
	m.pendingCount = ""
	if err != nil || n < 1 {
		return 1
	}
	return n
}

// handleNormalGlobalKey handles shortcuts available in any NORMAL state.
func (m *model) handleNormalGlobalKey(key string) (bool, tea.Cmd) {
	switch key {
	case "ctrl+c":
		d := components.NewQuitConfirmDialogForQuit(components.Language(m.currentLang))
		d.SetBounds(m.termWidth, m.termHeight)
		m.dialogStack.Push(d)
		return true, nil

	case "alt+d":
		m.toggleDashboard()
		return true, nil

	case "alt+m":
		return true, m.showModelSelectionDialog()

	case "alt+r":
		return true, m.showRoutingDialog()

	case "alt+h":
		m.toggleThinkDetail()
		return true, nil

	case "ctrl+l":
		m.toggleTimelineFullscreen()
		return true, nil

	case "ctrl+g":
		if !m.thinklinkMode {
			return true, enterThinklinkMode(m)
		}
		exitThinklinkMode(m)
		return true, nil

	case "?":
		return true, m.toggleHelpDialog()
	}
	return false, nil
}

// handleCmdlineKey handles keys inside command line. Cursor fixed at end — deliberate minimal impl:
// command line only carries short commands and search strings, multi-line text editing left to edit panel itself.
func (m *model) handleCmdlineKey(key string, msg tea.KeyMsg) (tea.Model, tea.Cmd, bool) {
	switch key {
	case "enter":
		text := m.commandBuffer
		m.commandBuffer = ""
		m.pendingCount = ""
		m.resetCmdRecall()
		m.pushCmdHistory(text)
		m.invalidateFooterCache()
		return m, m.processCommand(text), true

	case "esc":
		m.commandBuffer = ""
		m.pendingCount = ""
		m.resetCmdRecall()
		m.invalidateFooterCache()
		return m, nil, true

	case "backspace", "ctrl+h":
		// Backspace by rune: deleting by byte with Chinese in command would cut half a character.
		r := []rune(m.commandBuffer)
		if len(r) > 1 {
			m.commandBuffer = string(r[:len(r)-1])
		} else {
			m.commandBuffer = "" // Only prefix left, one more backspace closes command line
		}
		m.resetCmdRecall()
		m.invalidateFooterCache()
		return m, nil, true

	case "ctrl+u":
		m.commandBuffer = m.commandBuffer[:1] // Keep only ":" or "/"
		m.resetCmdRecall()
		m.invalidateFooterCache()
		return m, nil, true

	case "up", "ctrl+p":
		m.recallCmdHistory(-1)
		return m, nil, true

	case "down", "ctrl+n":
		m.recallCmdHistory(1)
		return m, nil, true
	}

	if txt := msg.Key().Text; txt != "" {
		m.commandBuffer += txt
		m.resetCmdRecall()
		m.invalidateFooterCache()
		return m, nil, true
	}
	return m, nil, false
}

func (m *model) resetCmdRecall() {
	m.cmdRecalling = false
	m.cmdRecallIdx = 0
	m.cmdDraft = ""
}

// pushCmdHistory records executed command lines, consecutive duplicates kept once, excess drops oldest.
func (m *model) pushCmdHistory(cmd string) {
	if cmd == "" || (len(m.cmdHistory) > 0 && m.cmdHistory[len(m.cmdHistory)-1] == cmd) {
		return
	}
	m.cmdHistory = append(m.cmdHistory, cmd)
	const cmdHistoryMax = 50
	if len(m.cmdHistory) > cmdHistoryMax {
		m.cmdHistory = m.cmdHistory[len(m.cmdHistory)-cmdHistoryMax:]
	}
}

// recallCmdHistory navigates command history, dir=-1 older, +1 newer;
// after reaching newest, restores half-typed command from before navigation started.
func (m *model) recallCmdHistory(dir int) {
	if len(m.cmdHistory) == 0 {
		return
	}
	if !m.cmdRecalling {
		m.cmdRecalling = true
		m.cmdRecallIdx = len(m.cmdHistory) // Next slot is "newest then back"
		m.cmdDraft = m.commandBuffer
	}
	m.cmdRecallIdx += dir

	switch {
	case m.cmdRecallIdx >= len(m.cmdHistory):
		m.cmdRecallIdx = len(m.cmdHistory)
		m.commandBuffer = m.cmdDraft
	case m.cmdRecallIdx < 0:
		m.cmdRecallIdx = 0
		m.commandBuffer = m.cmdHistory[0]
	default:
		m.commandBuffer = m.cmdHistory[m.cmdRecallIdx]
	}
	m.invalidateFooterCache()
}

// normalEscape is layered Esc exit in NORMAL mode:
// first cancel numeric prefix, then clear search highlight, only then task cancel confirmation.
func (m *model) normalEscape() tea.Cmd {
	m.lastKey = ""
	if m.pendingCount != "" {
		m.pendingCount = ""
		m.invalidateFooterCache()
		return nil
	}
	if m.searchPattern != "" {
		m.clearSearch()
		return nil
	}
	if m.taskRunning && m.currentTask != nil && m.currentTask.CancelFunc != nil {
		d := components.NewQuitConfirmDialogForCancel(components.Language(m.currentLang))
		d.SetBounds(m.termWidth, m.termHeight)
		m.dialogStack.Push(d)
	}
	return nil
}

// enterInsertMode returns to edit (INSERT) mode. Allowed during run too: submit already intercepted
// by alt+s side, if blocked here too, Esc into NORMAL would lock itself out.
func (m *model) enterInsertMode() tea.Cmd {
	m.commandMode = false
	m.commandBuffer = ""
	m.lastKey = ""
	m.pendingCount = ""
	m.resetCmdRecall()
	m.invalidateFooterCache()
	return nil
}

// enterNormalMode returns from edit mode to NORMAL mode (Esc in edit mode).
func (m *model) enterNormalMode() {
	m.commandMode = true
	m.commandBuffer = ""
	m.lastKey = ""
	m.pendingCount = ""
	m.resetCmdRecall()
	m.invalidateFooterCache()
}

// toggleTimelineFullscreen opens/closes timeline fullscreen view.
func (m *model) toggleTimelineFullscreen() {
	if m.timelineFullscreenMode {
		m.ExitTimelineFullscreen()
	} else {
		m.timelineFullscreenMode = true
		m.timelineFullscreenFocus = "list"
		rebuildTimelineTreeRows(m)
		if len(m.timelineTreeRows) > 0 {
			m.timelineFullscreenCursor = len(m.timelineTreeRows) - 1
		} else {
			m.timelineFullscreenCursor = 0
		}
		initTimelineDetailViewport(m)
	}
	m.timelineExpanded = false
	m.timelineCacheKey = ""
	m.invalidateFooterCache()
}

// toggleHelpDialog opens help dialog; if already open, closes it ("?", ":help", ctrl+h shared).
func (m *model) toggleHelpDialog() tea.Cmd {
	if m.dialogStack == nil {
		m.dialogStack = components.NewDialogStack()
	}
	if top := m.dialogStack.Top(); top != nil && top.ID() == "help_dialog" {
		m.dialogStack.CloseDialog("help_dialog")
		return nil
	}
	d := components.NewHelpDialog(components.Language(m.currentLang))
	if m.com != nil && m.com.Config != nil {
		if overrides := buildHelpKeyOverrides(&m.com.Config.TUI.Keybindings); len(overrides) > 0 {
			d.SetAltKeybindings(overrides)
		}
	}
	d.SetBounds(m.termWidth, m.termHeight)
	m.dialogStack.Push(d)
	return nil
}

func (m *model) handleEditModeKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	editKeyStr := translateKey(m.editKeyMap, msg.String())
	if handled, cmd := m.handleTabShortcut(editKeyStr); handled {
		return m, cmd
	}
	switch editKeyStr {
	case "ctrl+c":
		d := components.NewQuitConfirmDialogForQuit(components.Language(m.currentLang))
		d.SetBounds(m.termWidth, m.termHeight)
		m.dialogStack.Push(d)
		return m, nil

	case "esc":
		if m.skillAutoComplete {
			m.skillAutoComplete = false
			m.skillSuggestions = nil
			m.skillSuggestionIdx = 0
			return m, nil
		}
		if m.taskRunning {
			if m.currentTask != nil && m.currentTask.CancelFunc != nil {
				d := components.NewQuitConfirmDialogForCancel(components.Language(m.currentLang))
				d.SetBounds(m.termWidth, m.termHeight)
				m.dialogStack.Push(d)
			}
			return m, nil
		}
		// Idle Esc returns to NORMAL mode, vim-consistent — this is the main entry path
		// to normal mode; previously only ctrl+e existed, Esc users could never enter.
		m.enterNormalMode()
		return m, nil

	case "ctrl+e":
		m.enterNormalMode()
		return m, nil

	case "ctrl+h":
		return m, m.toggleHelpDialog()

	case "alt+s", "ctrl+s":
		return m, m.submitFromEditor()

	case "alt+m":
		return m, m.showModelSelectionDialog()

	case "alt+r":
		if m.taskRunning {
			return m, nil
		}
		return m, m.showRoutingDialog()

	case "alt+d":
		m.toggleDashboard()
		return m, nil

	case "ctrl+l":
		m.toggleTimelineFullscreen()
		return m, nil

	case "ctrl+f":
		m.bodyPageBy(1)
		m.updateViewportCache()
		m.invalidateFooterCache()
		return m, nil

	case "ctrl+b":
		m.bodyPageBy(-1)
		m.updateViewportCache()
		m.invalidateFooterCache()
		return m, nil

	case "tab":
		if m.skillAutoComplete && len(m.skillSuggestions) > 0 {
			m.skillSuggestionIdx = (m.skillSuggestionIdx + 1) % len(m.skillSuggestions)
			return m, nil
		}
		var inputCmd tea.Cmd
		m.input, inputCmd = m.input.Update(msg)
		return m, inputCmd

	case "enter":
		if item, ok := m.selectedCompletionItem(); ok {
			// Cleanup always clears completion state first: every branch below leaves completion UI.
			m.skillAutoComplete = false
			m.skillSuggestions = nil
			m.skillSuggestionIdx = 0

			switch item.kind {
			case completionCmd:
				switch item.name {
				case "history":
					if m.taskRunning {
						m.setInfoMsg("Cannot browse history while a task is running")
						return m, nil
					}
					m.input.SetValue("")
					m.invalidateFooterCache()
					return m, enterHistoryMode(m)
				case "resume", "rs":
					if m.taskRunning {
						m.setInfoMsg("Cannot resume sessions while a task is running")
						return m, nil
					}
					m.input.SetValue("")
					m.invalidateFooterCache()
					return m, enterResumeMode(m)
				default:
					m.input.SetValue("")
					m.invalidateFooterCache()
					return m, m.processCommand(item.name)
				}
			case completionSkill:
				args := strings.TrimSpace(m.input.Value())
				m.input.SetValue("")
				m.invalidateFooterCache()
				return m, m.runSkill(item.name, args)
			}
		}
		var inputCmd tea.Cmd
		m.input, inputCmd = m.input.Update(msg)
		m.invalidateFooterCache()
		return m, tea.Batch(inputCmd, m.scheduleAutocomplete())

	case "/":
		var inputCmd tea.Cmd
		m.input, inputCmd = m.input.Update(msg)
		return m, tea.Batch(inputCmd, m.scheduleAutocomplete())

	case "@":
		var inputCmd tea.Cmd
		m.input, inputCmd = m.input.Update(msg)
		return m, tea.Batch(
			inputCmd,
			runFzfCmd(m.projectDir),
		)

	case "up", "down":
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		m.invalidateFooterCache()
		return m, cmd

	default:
		var inputCmd tea.Cmd
		m.input, inputCmd = m.input.Update(msg)
		m.invalidateFooterCache()
		return m, tea.Batch(inputCmd, m.scheduleAutocomplete())
	}
}
