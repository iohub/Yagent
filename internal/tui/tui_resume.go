package tui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"yagent/internal/app"
	"yagent/internal/compression"
	"yagent/internal/http"
	"yagent/internal/memory"
	"yagent/internal/tui/components"

	tea "charm.land/bubbletea/v2"
)

type resumeSessionsMsg struct {
	items []memory.RolloutSessionInfo
	// stops is the termination fact indexed by rollout path (from the tail read). Missing means "unknown",
	// not "cannot resume" — the rendering side must draw the two differently.
	stops resumeStopIndex
	err   error
}

type rolloutRestoreMsg struct {
	mem       *memory.ConversationMemory
	info      memory.RolloutInfo
	err       error
	path      string
	agentName string
}

type resumeGroup struct {
	key     string
	head    memory.RolloutSessionInfo
	members []memory.RolloutSessionInfo
}

type resumeRow struct {
	groupIdx int
	isHead   bool
	item     memory.RolloutSessionInfo
}

func resumeGroupKey(item memory.RolloutSessionInfo) string {
	if item.TaskID != "" {
		return "task:" + item.TaskID
	}
	return "file:" + item.Path
}

func isMainRolloutFile(item memory.RolloutSessionInfo) bool {
	return item.AgentName == "" || item.AgentName == "director"
}

func buildResumeGroups(items []memory.RolloutSessionInfo) []resumeGroup {
	groups := make([]resumeGroup, 0, len(items))
	idxByKey := make(map[string]int, len(items))
	for _, it := range items {
		key := resumeGroupKey(it)
		gi, ok := idxByKey[key]
		if !ok {
			groups = append(groups, resumeGroup{key: key, head: it})
			idxByKey[key] = len(groups) - 1
			continue
		}
		g := &groups[gi]
		if !isMainRolloutFile(g.head) && isMainRolloutFile(it) {
			old := g.head
			g.head = it
			g.members = append(g.members, old)
		} else {
			g.members = append(g.members, it)
		}
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].head.ModTime.Equal(groups[j].head.ModTime) {
			return groups[i].key < groups[j].key
		}
		return groups[i].head.ModTime.After(groups[j].head.ModTime)
	})
	return groups
}

func (m *model) rebuildResumeRows() {
	rows := make([]resumeRow, 0, len(m.resumeGroups))
	for gi, g := range m.resumeGroups {
		rows = append(rows, resumeRow{groupIdx: gi, isHead: true, item: g.head})
		if m.resumeExpanded[g.key] {
			for _, it := range g.members {
				rows = append(rows, resumeRow{groupIdx: gi, isHead: false, item: it})
			}
		}
	}
	m.resumeRows = rows
}

func resumeUpdate(msg tea.Msg, m *model) (*model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		return resumeHandleKey(msg, m)

	case resumeSessionsMsg:
		m.resumeLoading = false
		m.resumeCursor = 0
		m.resumeErr = ""
		if msg.err != nil {
			m.resumeErr = fmt.Sprintf("List rollout sessions: %v", msg.err)
		}
		if len(msg.items) == 0 && msg.err == nil {
			m.setInfoMsg("No rollout sessions found")
		}
		m.resumeStops = msg.stops
		if m.resumeStops == nil {
			m.resumeStops = resumeStopIndex{}
		}
		groups := sortResumeGroupsByState(buildResumeGroups(msg.items), m.resumeStops)
		m.resumeGroups = groups
		m.resumeExpanded = make(map[string]bool, len(groups))
		m.rebuildResumeRows()
		return m, nil

	case rolloutRestoreMsg:
		m.resumeLoading = false
		if msg.err != nil {
			m.resumeErr = fmt.Sprintf("Restore session: %v", msg.err)
			return m, nil
		}
		if msg.mem == nil || msg.mem.Size() == 0 {
			m.resumeErr = "No messages in this session"
			return m, nil
		}
		restoreFromRollout(m, msg.mem, msg.info, msg.path, msg.agentName)
		exitResumeMode(m)
		return m, nil

	case tea.WindowSizeMsg:
		m.termWidth = msg.Width
		m.termHeight = msg.Height
		return m, nil

	case taskEventMsg:
		// same as historyUpdate: the resume selector does not own the event stream, so dropping it loses messages.
		_, cmd := m.handleTaskEventMsg(msg)
		return m, cmd

	case taskCompleteMsg:
		_, cmd := m.handleTaskCompleteMsg(msg)
		return m, cmd

	default:
		return m, nil
	}
}

// resumeHandleKey handles the selector's key presses.
//
// The cursor is an **absolute row number**; scrolling is centered by common.WindowRange at render time — there are
// no longer two coordinate systems ("offset + in-page cursor") (the old implementation used pageSize for keys and a
// clamped height for rendering, which silently swallowed rows on a short terminal; docs/resume-tui-redesign.md F5).
func resumeHandleKey(key tea.KeyMsg, m *model) (*model, tea.Cmd) {
	k := key.String()

	if k == "esc" || k == "q" || k == "ctrl+c" {
		exitResumeMode(m)
		return m, nil
	}

	if m.resumeLoading {
		return m, nil
	}

	rows, _, endIdx := m.resumeWindow()
	last := len(m.resumeRows) - 1

	switch k {
	case "j", "down":
		m.resumeCursor = min(m.resumeCursor+1, last)
		return m, nil

	case "k", "up":
		m.resumeCursor = max(m.resumeCursor-1, 0)
		return m, nil

	case " ", "space", "l", "right":
		if row := m.resumeRowAtCursor(); row != nil && row.isHead && len(m.resumeGroups[row.groupIdx].members) > 0 {
			g := m.resumeGroups[row.groupIdx]
			m.resumeExpanded[g.key] = !m.resumeExpanded[g.key]
			m.rebuildResumeRows()
			m.resumeClampCursor()
		}
		return m, nil

	case "h", "left":
		if row := m.resumeRowAtCursor(); row != nil {
			g := m.resumeGroups[row.groupIdx]
			if m.resumeExpanded[g.key] {
				m.resumeExpanded[g.key] = false
				m.rebuildResumeRows()
				m.resumeClampCursor()
			}
		}
		return m, nil

	case "pgdown", "pgdn", "pagedown", "ctrl+d", "ctrl+f":
		m.resumeCursor = min(m.resumeCursor+max(rows, 1), last)
		return m, nil

	case "pgup", "pageup", "ctrl+u", "ctrl+b":
		m.resumeCursor = max(m.resumeCursor-max(rows, 1), 0)
		return m, nil

	case "g":
		m.resumeCursor = 0
		return m, nil

	case "G":
		m.resumeCursor = last
		return m, nil

	case "H":
		_, start, _ := m.resumeWindow()
		m.resumeCursor = start
		return m, nil

	case "L":
		m.resumeCursor = max(endIdx-1, 0)
		return m, nil

	case "r":
		m.resumeLoading = true
		m.resumeErr = ""
		return m, loadResumeListCmd(m)

	case "enter":
		if len(m.resumeRows) == 0 || m.resumeLoading {
			return m, nil
		}
		row := m.resumeRowAtCursor()
		if row == nil {
			return m, nil
		}
		g := m.resumeGroups[row.groupIdx]
		if row.isHead && len(g.members) > 0 && !m.resumeExpanded[g.key] {
			m.resumeExpanded[g.key] = true
			m.rebuildResumeRows()
			m.resumeClampCursor()
			return m, nil
		}
		m.resumeLoading = true
		return m, loadRolloutCmd(m, row.item)
	}

	return m, nil
}

// resumeRowAtCursor is the current row under the absolute numbering — no "in-page cursor" indirection anymore.
func (m *model) resumeRowAtCursor() *resumeRow {
	if m.resumeCursor < 0 || m.resumeCursor >= len(m.resumeRows) {
		return nil
	}
	return &m.resumeRows[m.resumeCursor]
}

func loadResumeListCmd(m *model) tea.Cmd {
	return func() tea.Msg {
		items, err := memory.ListRolloutSessions(memory.RolloutRootDir(), 0)
		if err != nil {
			return resumeSessionsMsg{err: err}
		}
		// The tail read and the list are delivered in the same batch: two messages would render a screen of "no status" rows
		// first and then reflow everything — a second geometry jump, and geometric stability is what this redesign buys.
		return resumeSessionsMsg{items: items, stops: readResumeStopFacts(items)}
	}
}

func loadRolloutCmd(m *model, info memory.RolloutSessionInfo) tea.Cmd {
	return func() tea.Msg {
		opts := memory.DefaultRolloutReadOptions()
		if info.AgentName != "" && info.AgentName != "director" {
			opts.SubAgent = true
		}
		mem, rinfo, err := memory.ReadRolloutMemory(info.Path, opts)
		return rolloutRestoreMsg{
			mem:       mem,
			info:      rinfo,
			err:       err,
			path:      info.Path,
			agentName: info.AgentName,
		}
	}
}

func enterResumeMode(m *model) tea.Cmd {
	m.historyMode = false
	m.timelineFullscreenMode = false
	m.thinklinkMode = false

	m.resumeMode = true
	m.resumeGroups = nil
	m.resumeRows = nil
	m.resumeExpanded = nil
	m.resumeStops = nil
	m.resumeCursor = 0
	m.resumeLoading = true
	m.resumeErr = ""
	m.lastKey = ""
	m.resumeRoot = memory.RolloutRootDir()

	return loadResumeListCmd(m)
}

func exitResumeMode(m *model) {
	m.resumeMode = false
	m.resumeGroups = nil
	m.resumeRows = nil
	m.resumeExpanded = nil
	m.resumeCursor = 0
	m.resumeLoading = false
	m.resumeErr = ""
	m.resumeRoot = ""
	m.resumeStops = nil
	m.lastKey = ""
}

func restoreFromRollout(m *model, mem *memory.ConversationMemory, info memory.RolloutInfo, path, agentName string) {
	if mem == nil || mem.Size() == 0 {
		m.resumeErr = "No messages in this session"
		return
	}
	taskID := rolloutFirstNonEmptyStr(info.TaskID, info.SessionID)
	if taskID == "" {
		taskID = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}

	projectDir := info.CWD
	if projectDir == "" {
		projectDir = m.projectDir
	}

	infoMsg := applyRestoredMemory(m, mem, taskID, projectDir, "Resumed")
	// Take over this session's original note board. Without this step the restored task gets a freshly generated
	// sessionID, so all previous conclusions become invisible and everything already investigated must be redone.
	m.adoptRestoredBoard(info.BoardID, taskID)

	applyRolloutRunState(m, info, agentName)

	if len(info.ThinklinkEntries) > 0 {
		restored := make([]ThinklinkEntry, 0, len(info.ThinklinkEntries))
		for i, e := range info.ThinklinkEntries {
			restored = append(restored, ThinklinkEntry{
				ID:      fmt.Sprintf("restored-tl-%d", i),
				Kind:    e.Kind,
				Content: e.Content,
				Step:    e.Step,
				// the index is the item's physical ordinal in the rollout (the read side appends them to ThinklinkEntries in file order);
				// the b key uses it as the cut point of the prefix read, so the boundary falls on the same event.
				RolloutOrdinal: i,
			})
		}
		m.thinklinkEntries = restored
	}
	// One of the sources for this session's fork cut point. Only a tab restored by /.resume has it — applyRestoredMemory
	// clears it when wiping (a :hist-loaded session and a brand-new session therefore have no rollout source; :hist's fork uses
	// the snapshot entry's MemCut, and a brand-new session has no node to cut, so the b key refuses with a hint; see tui_thinklink_fork.go).
	m.rolloutSourcePath = path

	if state := info.FinishState(); state == memory.FinishInterrupted {
		if task, ok := m.taskManager.GetTask(taskID); ok {
			task.Status = http.TaskStatusFailed
			task.Result = restoredInterruptSummary(info)
		}
		infoMsg += " · " + restoredInterruptSummary(info)
		pushResumeDialog(m, info, path, agentName)
	}

	infoMsg += fmt.Sprintf(" (%d messages, %d tool calls)", info.Messages, info.ToolCalls)
	var notes []string
	if info.SkippedReasoning > 0 {
		notes = append(notes, fmt.Sprintf("%d reasoning entries skipped", info.SkippedReasoning))
	}
	if info.SkippedBadLines > 0 {
		notes = append(notes, fmt.Sprintf("%d bad lines skipped", info.SkippedBadLines))
	}
	if info.SkippedSystemMessages > 0 {
		notes = append(notes, fmt.Sprintf("%d system prompt skipped", info.SkippedSystemMessages))
	}
	if len(info.DanglingToolCalls) > 0 {
		notes = append(notes, fmt.Sprintf("%d dangling tool calls", len(info.DanglingToolCalls)))
	} else if info.SyntheticOutputs > 0 {
		notes = append(notes, fmt.Sprintf("%d synthetic tool outputs", info.SyntheticOutputs))
	}
	if info.DroppedOrphanOutputs > 0 {
		notes = append(notes, fmt.Sprintf("%d orphan outputs dropped", info.DroppedOrphanOutputs))
	}
	// Two outputs for one call_id means that delegation was interrupted and later resumed to completion.
	// Say so explicitly, otherwise the user thinks the restore also brought back the previous round's failure.
	if info.SupersededOutputs > 0 {
		notes = append(notes, fmt.Sprintf("%d tool outputs superseded by a resumed call", info.SupersededOutputs))
	}
	if len(notes) > 0 {
		infoMsg += " · " + strings.Join(notes, ", ")
	}
	m.setInfoMsg(infoMsg)
}

func rolloutFirstNonEmptyStr(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

func pushResumeDialog(m *model, info memory.RolloutInfo, rolloutPath, agentName string) {
	if info.FinishState() != memory.FinishInterrupted {
		return
	}
	if m.taskRunning || m.dialogStack == nil || !m.dialogStack.IsEmpty() {
		return
	}
	reason := rolloutFirstNonEmptyStr(info.StopReason, info.AbortReason)
	if reason == "" {
		reason = "unknown"
	}
	var stepInfo string
	if step := info.BestStep(); step > 0 {
		if info.MaxSteps > 0 {
			stepInfo = fmt.Sprintf("step %d/%d", step, info.MaxSteps)
		} else {
			stepInfo = fmt.Sprintf("step %d", step)
		}
	}
	d := components.NewResumeDialog(
		"resume_confirm",
		reason,
		stepInfo,
		unfinishedPlanItems(m.thinklinkEntries),
		danglingToolNames(info.DanglingToolCalls),
		components.Language(m.currentLang),
	)
	// One more option: "continue from coding step 37" (path B/C) rather than only restarting from Director.
	// Only the main session's rollout can talk about "which delegation it stopped at"; a sub-agent's file is not an entry point.
	m.resumedDelegationPath = ""
	if agentName == "" && m.assistant != nil {
		if stop := m.assistant.ResumableDelegation(rolloutPath); stop != nil {
			d.SetAgentOption(resumeAgentOptionLabel(components.Language(m.currentLang), stop))
			m.resumedDelegationPath = rolloutPath
		}
	}

	d.SetBounds(m.termWidth, m.termHeight)
	m.dialogStack.Push(d)
}

// resumeAgentOptionLabel builds "continue from <agent> step <n>".
// When it cannot be replayed, say so too (path C: hand the last real deliverable back to Director for a new delegation),
// rather than quietly hiding the option — a user who clicks "continue" and sees a redo from scratch needs an explanation most.
func resumeAgentOptionLabel(lang components.Language, stop *app.ResumableDelegation) string {
	step := ""
	if stop.MaxSteps > 0 {
		step = fmt.Sprintf(" %d/%d", stop.Step, stop.MaxSteps)
	} else if stop.Step > 0 {
		step = fmt.Sprintf(" %d", stop.Step)
	}
	label := ""
	if lang == components.LanguageZh {
		label = "从 " + stop.AgentName + step + " 继续"
		if !stop.Replayable {
			label += "（交接）"
		}
		return label
	}
	label = "Resume " + stop.AgentName + step
	if !stop.Replayable {
		label += " (handoff)"
	}
	return label
}

func unfinishedPlanItems(entries []ThinklinkEntry) []string {
	const (
		maxItems     = 5
		maxItemRunes = 60
	)
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Kind != "thought_plan" {
			continue
		}
		var items []string
		for _, line := range strings.Split(entries[i].Content, "\n") {
			trimmed := strings.TrimSpace(line)
			if !strings.Contains(trimmed, "[ ]") && !strings.Contains(trimmed, "[>]") {
				continue
			}
			trimmed = strings.TrimPrefix(trimmed, "* ")
			if r := []rune(trimmed); len(r) > maxItemRunes {
				trimmed = string(r[:maxItemRunes]) + "…"
			}
			items = append(items, trimmed)
			if len(items) >= maxItems {
				break
			}
		}
		return items
	}
	return nil
}

func danglingToolNames(calls []memory.DanglingToolCall) []string {
	seen := make(map[string]bool)
	var names []string
	for _, c := range calls {
		if c.Name == "" || seen[c.Name] {
			continue
		}
		seen[c.Name] = true
		names = append(names, c.Name)
	}
	return names
}

func buildResumeContinuationPrompt(d *components.ResumeDialog) string {
	var b strings.Builder
	b.WriteString("The conversation above was restored from a breakpoint and interrupted before completion.")
	b.WriteString("\nInterrupt reason: " + d.Reason)
	if d.StepInfo != "" {
		b.WriteString(" (" + d.StepInfo + ")")
	}
	if len(d.PlanItems) > 0 {
		b.WriteString("\nUnfinished plan items:")
		for _, item := range d.PlanItems {
			b.WriteString("\n  - " + item)
		}
	}
	if len(d.DanglingTools) > 0 {
		b.WriteString("\nDangling tool calls with unknown results: " + strings.Join(d.DanglingTools, ", ") +
			". Verify their actual effects before relying on them.")
	}
	b.WriteString("\nContinue this task from where it stopped. First verify what has already been done, " +
		"then complete the remaining work. Do not repeat work that is already done.")
	return b.String()
}

func restoredInterruptSummary(info memory.RolloutInfo) string {
	reason := rolloutFirstNonEmptyStr(info.StopReason, info.AbortReason)
	if reason == "" {
		reason = "no terminal event recorded"
	}
	step := info.BestStep()
	switch {
	case step > 0 && info.MaxSteps > 0:
		return fmt.Sprintf("interrupted at step %d/%d (%s)", step, info.MaxSteps, reason)
	case step > 0:
		return fmt.Sprintf("interrupted at step %d (%s)", step, reason)
	default:
		return fmt.Sprintf("interrupted (%s)", reason)
	}
}

// adoptRestoredBoard makes a restored session take over its original note board.
//
// boardID wins (the board_id recorded in the rollout); older rollouts without that field fall back to taskID —
// which was the rule before the board scope upgrade, so old sessions can still read the notes of their day.
func (m *model) adoptRestoredBoard(boardID, taskID string) {
	if boardID != "" {
		m.sessionID = boardID
		return
	}
	m.sessionID = taskID
}

func applyRestoredMemory(m *model, mem *memory.ConversationMemory, taskID, projectDir, sourceLabel string) string {
	m.logEntries = nil
	// The body layout state is invalidated wholesale. contentParts / dirtyEntryIndices / body indexes are built for the
	// **previous session**'s entries: clearing only logEntries leaves "entries shorter than the render cache", and the next
	// layout pass (View correcting the viewport width) indexes logEntries by the cached length — restoring a shorter
	// history crashes exactly that way. Same as clearCurrentSession; buildViewportContent at the end re-lays out everything
	// from an empty cache, so nothing needs rendering here.
	m.contentParts = nil
	m.dirtyEntryIndices = make(map[int]struct{})
	m.needFullRebuild = true
	m.prevViewportWidth = -1 // force one full relayout due to "width changed", do not reuse the previous session's render cache
	m.body = bodyIndex{}     // a restored session starts in "follow the tail" (the zero-value semantics of scrolledUp, see tui_body.go)
	m.body.forget()
	m.timelineEntries = nil
	m.timelineCache = ""
	m.timelineCacheKey = ""
	m.thinklinkEntries = nil
	m.thinklinkAgentFilter = ""
	// Clearing also revokes the rollout cut point: the newly loaded session has no rollout path of its own yet,
	// keeping the previous session's path would prefix-read the wrong file (restoreFromRollout writes it back at the end).
	// Note this only revokes "cut by line": the entries rebuilt below carry their own MemCut, so a :hist-loaded session can still fork by memory cut.
	m.rolloutSourcePath = ""
	if m.toolCallEntries == nil {
		m.toolCallEntries = make(map[string]*ToolEntry)
	} else {
		clear(m.toolCallEntries)
	}
	resetTokenState(m)

	// One snapshot, shared by several traversals: below, &msgs[i] is stored into a map,
	// and several Snapshot calls would yield different slices, misaligning pointers and iteration.
	msgs := mem.Snapshot()

	toolResults := make(map[string]*memory.ChatMessage)
	for i := range msgs {
		msg := &msgs[i]
		if msg.Type != memory.MessageTypeTool || msg.ToolCallID == nil {
			continue
		}
		if _, dup := toolResults[*msg.ToolCallID]; !dup {
			toolResults[*msg.ToolCallID] = msg
		}
	}
	consumed := make(map[string]bool, len(toolResults))

	appendEntry := func(e logEntry) {
		e.isVerbose = isVerboseEventType(e.eventType)
		m.logEntries = append(m.logEntries, e)
	}

	lastGroupID := ""
	assistantTurn := 0
	for i := range msgs {
		msg := &msgs[i]

		if msg.IsSubAgent && msg.GroupID != "" && msg.GroupID != lastGroupID {
			appendEntry(logEntry{
				eventType: "sub_agent_header",
				from:      "System",
				content:   "── Sub-Agent ──",
			})
			lastGroupID = msg.GroupID
		} else if !msg.IsSubAgent {
			lastGroupID = ""
		}

		var prefix, from string
		if msg.IsSubAgent {
			prefix = "  │ "
			from = "Sub-Agent"
		}

		switch msg.Type {
		case memory.MessageTypeHuman:
			if !msg.IsSubAgent {
				from = "You"
			}
			appendEntry(logEntry{
				timestamp: msg.Timestamp,
				eventType: "user_message",
				from:      from,
				content:   msg.Content,
				prefix:    prefix,
			})
			m.thinklinkEntries = append(m.thinklinkEntries, ThinklinkEntry{
				ID:        fmt.Sprintf("restored-input-%d", len(m.thinklinkEntries)),
				Kind:      "user_input",
				Content:   msg.Content,
				Timestamp: msg.Timestamp,
				// Entries rebuilt from message blocks have no rollout ordinal (cannot cut by line) but can cut by memory snapshot:
				// this user input counts as part of the context itself (cut = that message index + 1), matching the real write order
				// (thinklink_entry before the human response_item), i.e. the semantics of "including this user input".
				RolloutOrdinal: -1,
				MemCut:         i + 1,
			})

		case memory.MessageTypeAssistant:
			if !msg.IsSubAgent {
				from = "Assistant"
			}
			assistantTurn++
			if msg.Content != "" {
				appendEntry(logEntry{
					timestamp: msg.Timestamp,
					eventType: "ai_response",
					from:      from,
					content:   msg.Content,
					prefix:    prefix,
					agentName: from,
				})
			}
			for _, block := range compression.ExtractThoughtAndPlanBlocks(msg.Content) {
				m.thinklinkEntries = append(m.thinklinkEntries, ThinklinkEntry{
					ID:        fmt.Sprintf("restored-plan-%d", len(m.thinklinkEntries)),
					Kind:      "thought_plan",
					Content:   block,
					Timestamp: msg.Timestamp,
					Step:      assistantTurn,
					// Same as user_input: no rollout ordinal, but it can cut by memory snapshot — excluding this assistant
					// message itself (cut = that message index), matching the on-disk order (thinklink_entry
					// before the assistant response_item of the same step).
					RolloutOrdinal: -1,
					MemCut:         i,
				})
			}
			for _, tc := range msg.ToolCalls {
				appendRestoredToolCall(m, appendEntry, tc, msg, toolResults, consumed, prefix, from)
			}

		case memory.MessageTypeTool:
			if msg.ToolCallID != nil && consumed[*msg.ToolCallID] {
				continue
			}
			if !msg.IsSubAgent {
				from = "Tool"
			}
			appendRestoredStandaloneResult(m, appendEntry, msg, prefix, from)

		case memory.MessageTypeSystem:
			continue

		default:
			if !msg.IsSubAgent {
				from = "Unknown"
			}
			appendEntry(logEntry{
				timestamp: msg.Timestamp,
				eventType: string(msg.Type),
				from:      from,
				content:   msg.Content,
				prefix:    prefix,
			})
		}
	}

	title := taskID
	for _, msg := range msgs {
		if msg.Type == memory.MessageTypeHuman {
			r := []rune(msg.Content)
			if len(r) > 40 {
				title = string(r[:40]) + "…"
			} else {
				title = msg.Content
			}
			break
		}
	}

	// The task ctx always carries a gate: a restored session can be paused by /pause in its first round.
	ctx, cancel := http.NewTaskContext(0)
	m.taskManager.AddTask(&http.Task{
		ID:         taskID,
		Status:     "finished",
		Result:     fmt.Sprintf("Session restored: %d messages", len(msgs)),
		ProjectDir: projectDir,
		Memory:     mem,
		Context:    ctx,
		CancelFunc: cancel,
	})

	if task, ok := m.taskManager.GetTask(taskID); ok {
		m.currentTask = task
	}

	m.resumedFromRollout = true

	m.buildViewportContent()

	return fmt.Sprintf("%s session: %s", sourceLabel, title)
}

func appendRestoredToolCall(
	m *model,
	appendEntry func(logEntry),
	tc memory.ToolCallData,
	host *memory.ChatMessage,
	toolResults map[string]*memory.ChatMessage,
	consumed map[string]bool,
	prefix, from string,
) {
	args := string(tc.Function.Arguments)
	summary := extractToolSummary(tc.Function.Name, args)

	entry := logEntry{
		timestamp:        host.Timestamp,
		eventType:        "tool_call_start",
		from:             from,
		prefix:           prefix,
		toolName:         tc.Function.Name,
		toolCallID:       tc.ID,
		content:          args,
		executionSummary: summary,
	}

	te := NewToolEntry(ToolCallInfo{
		ID:        tc.ID,
		Name:      tc.Function.Name,
		Arguments: args,
		Summary:   summary,
	})
	te.Timestamp = host.Timestamp

	status := ToolStatusSuccess
	isError := false
	var duration time.Duration

	if res := toolResults[tc.ID]; res != nil {
		consumed[tc.ID] = true
		isError = strings.HasPrefix(res.Content, "Error:")
		entry.timestamp = res.Timestamp
		entry.content = res.Content
		entry.resultBrief = extractResultBrief(tc.Function.Name, res.Content)
		entry.diffText = extractDiffFromResult(res.Content)
		duration = restoredToolDuration(res.Metadata)

		te.SetResult(ToolResultInfo{
			ToolCallID: tc.ID,
			Name:       tc.Function.Name,
			Content:    res.Content,
			IsError:    isError,
		})
		switch {
		case isSyntheticToolOutput(res):
			te.SetCanceled()
			status = ToolStatusCanceled
			isError = false
		case isError:
			status = ToolStatusError
		}
	} else {
		te.SetCanceled()
		status = ToolStatusCanceled
	}

	entry.toolEntry = te
	appendEntry(entry)

	appendRestoredTimeline(m, tc.ID, tc.Function.Name, summary,
		entry.timestamp, status, isError, duration, from)
}

func appendRestoredStandaloneResult(m *model, appendEntry func(logEntry), msg *memory.ChatMessage, prefix, from string) {
	callID := ""
	if msg.ToolCallID != nil {
		callID = *msg.ToolCallID
	}
	isError := strings.HasPrefix(msg.Content, "Error:")
	entry := logEntry{
		timestamp:   msg.Timestamp,
		eventType:   "tool_call_result",
		from:        from,
		prefix:      prefix,
		toolCallID:  callID,
		content:     msg.Content,
		resultBrief: extractResultBrief("", msg.Content),
		diffText:    extractDiffFromResult(msg.Content),
	}
	te := NewToolEntry(ToolCallInfo{ID: callID, Summary: extractToolSummary("", "")})
	te.Timestamp = msg.Timestamp
	te.SetResult(ToolResultInfo{
		ToolCallID: callID,
		Content:    msg.Content,
		IsError:    isError,
	})
	if isSyntheticToolOutput(msg) {
		te.SetCanceled()
	}
	entry.toolEntry = te
	appendEntry(entry)
}

// appendRestoredTimeline is the append entry on the restore side, the same shape as the live addTimelineEntry.
//
// DelegationID is always empty: the restore reads Director's own layer of memory, and sub-agent calls are in a **different**
// rollout file, not in this one. So a restored session has leaf durations but no turn attribution —
// the latency panel therefore decides whether a delegation counts as a nested container by "did I see sub-events of that delegation in the window"
// rather than by tool name (see isNestedRun in latency_panel.go).
func appendRestoredTimeline(m *model, id, name, detail string, ts time.Time,
	status ToolStatus, isError bool, duration time.Duration, agent string) {
	// A restored session must also feed the latency ledger: rebuilding only the timeline without recording here would leave the ⧗ section
	// permanently idle in a session whose "timeline has 30 entries" — the old disease of test and production using different carriers (root AGENTS.md §11 pitfall 33).
	if duration > 0 {
		m.recordLatency(latencySample{
			id:         id,
			label:      DisplayToolName(name),
			dur:        duration,
			ts:         ts,
			agent:      agent,
			isDelegate: isDelegationTool(name),
		})
	}
	if n := len(m.timelineEntries); n > 0 {
		last := m.timelineEntries[n-1]
		if last.Kind == TimelineKindTool && last.Name == name &&
			last.Agent == agent && IsMergeableTool(name) {
			last.SubEntries = append(last.SubEntries, &TimelineEntry{
				ID:        id,
				Kind:      TimelineKindTool,
				Timestamp: ts,
				Status:    status,
				Name:      name,
				Detail:    detail,
				Duration:  duration,
				IsError:   isError,
				Agent:     agent,
			})
			m.timelineCacheKey = ""
			return
		}
	}
	m.addTimelineEntry(&TimelineEntry{
		ID:        id,
		Kind:      TimelineKindTool,
		Timestamp: ts,
		Status:    status,
		Name:      name,
		Detail:    detail,
		Duration:  duration,
		IsError:   isError,
		Agent:     agent,
	})
}

func isSyntheticToolOutput(msg *memory.ChatMessage) bool {
	if msg == nil || msg.Metadata == nil {
		return false
	}
	synthetic, _ := msg.Metadata["synthetic"].(bool)
	return synthetic
}

func restoredToolDuration(md map[string]interface{}) time.Duration {
	seconds, _ := md["duration_seconds"].(float64)
	if seconds <= 0 {
		return 0
	}
	return time.Duration(seconds * float64(time.Second))
}

func resetTokenState(m *model) {
	m.inputTokens = 0
	m.outputTokens = 0
	m.cacheReadInputTokens = 0
	m.cacheCreationInputTokens = 0
	m.totalInputTokens = 0
	m.runTokensPerAgent = make(map[string]*AgentRunTokens)
	m.runAgent = ""
	m.compress = compressStats{}
	m.latency = latencyStats{}
	for k := range m.tokenUsagePerAgent {
		delete(m.tokenUsagePerAgent, k)
	}
}

// applyRolloutCompressions rebuilds the accumulated ⧉ section stats from the rollout's compacted records.
// When an old rollout has no kind/saved_tokens, the reader already normalized them via the Summary prefix and before-after.
// The cut list and ctx samples are not persisted (§8.4), so those two lines are simply not rendered after restore.
//
// Zero it first: this is a rebuild, not a merge, so being called twice in the restore flow must not double the stats.
func applyRolloutCompressions(m *model, info memory.RolloutInfo) {
	m.compress = compressStats{}
	m.latency = latencyStats{}
	for _, rec := range info.Compressions {
		idx, ok := compressTierByKind(rec.Kind)
		if !ok {
			continue
		}
		m.compress.addTier(idx, rec.Saved, rec.TokensBefore)
	}
	m.invalidateFooterCache()
}

func applyRolloutRunState(m *model, info memory.RolloutInfo, agentName string) {
	if agentName == "" {
		agentName = "director"
	}

	m.inputTokens = info.Tokens.Input
	m.outputTokens = info.Tokens.Output
	m.cacheReadInputTokens = info.Tokens.CachedInput
	m.totalInputTokens = info.Tokens.Input + info.Tokens.CachedInput

	usage := AgentTokenUsage{
		AgentName:            agentName,
		InputTokens:          info.Tokens.Input,
		OutputTokens:         info.Tokens.Output,
		CacheReadInputTokens: info.Tokens.CachedInput,
		TotalInputTokens:     m.totalInputTokens,
	}
	// The RUN column is not restored (this round's semantics start at 0), but the ContextTokens the ⛁ row depends on must follow the rollout's last value.
	m.setRun(AgentRunTokens{
		AgentName:     agentName,
		ContextTokens: info.Tokens.LastContextTokens,
	})
	if m.tokenUsagePerAgent == nil {
		m.tokenUsagePerAgent = make(map[string]*AgentTokenUsage)
	}
	m.tokenUsagePerAgent[agentName] = &usage

	applyRolloutCompressions(m, info)

	m.currentAgent = agentName
	if info.Model != "" {
		m.currentModel = info.Model
		m.refreshContextWindow()
	}
	// This is the input-border flag for "the UI has entered a state that has run tasks", not the start of a new execution —
	// so do **not** switch to markTaskStarted(): we did not time the restored session,
	// and leaving total as — on the ⧗ section header is more honest than inventing a number.
	m.taskStarted = true

	m.invalidateFooterCache()
}

func shrinkPath(p string, maxRunes int) string {
	r := []rune(p)
	if len(r) <= maxRunes {
		return p
	}
	if maxRunes < 2 {
		return string(r[:maxRunes])
	}
	return "…" + string(r[len(r)-maxRunes+1:])
}

func formatResumeBytes(size int64) string {
	const unit = 1024
	if size < unit {
		return fmt.Sprintf("%d B", size)
	}
	div, exp := int64(unit), 0
	for n := size / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(size)/float64(div), "KMGTPE"[exp])
}
