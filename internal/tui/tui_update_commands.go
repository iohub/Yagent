package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"yagent/internal/compression"
	"yagent/internal/config"
	"yagent/internal/http"
	"yagent/internal/llm"
	"yagent/internal/pause"
	"yagent/internal/telemetry"
	"yagent/internal/tui/components"

	tea "charm.land/bubbletea/v2"
)

// matchSlashCommand reports whether cmd is `name` itself or `name args...` and returns the rest: only an exact match or one followed by a space counts (`/plasmafoo` falls back to search).
func matchSlashCommand(cmd, name string) ([]string, bool) {
	if cmd == name {
		return nil, true
	}
	if !strings.HasPrefix(cmd, name+" ") {
		return nil, false
	}
	return strings.Fields(cmd[len(name):]), true
}

// processCommand runs the ":" command line, or drives a "/" search; bare text without a prefix is treated as a command.
func (m *model) processCommand(cmd string) tea.Cmd {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return nil
	}

	//   "/" search: real highlight + jump, n/N cycle through the matches (see tui_search.go)
	if strings.HasPrefix(cmd, "/") {
		if cmd == "/resume" || cmd == "/rs" {
			return m.resumeFromCmdline()
		}
		// The pause gate must be listed explicitly (else /pause becomes a search for "pause"): /pause and /continue stop and resume on the same ctx, unlike /resume which swaps ctx.
		if cmd == "/pause" {
			return m.pauseActiveTask()
		}
		if cmd == "/continue" || cmd == "/unpause" {
			return m.continueActiveTask()
		}
		// The info panel must be listed explicitly too, else /skills searches for the string "skills".
		if cmd == "/skills" {
			return m.showSkillsDialog()
		}
		if cmd == "/mcp" {
			return m.showMCPDialog()
		}
		// Also must be listed explicitly (else it searches for the string); only an exact first token matches, `/plasmafoo` keeps falling back to search.
		if args, ok := matchSlashCommand(cmd, "/plasma"); ok {
			return m.plasmaCommand(args)
		}
		if args, ok := matchSlashCommand(cmd, "/proposals"); ok {
			return m.proposalsCommand(args)
		}
		// Profile switching: must also be listed, `:profile` and `/profile` lead to the same entry point.
		if args, ok := matchSlashCommand(cmd, "/profile"); ok {
			return m.profileCommand(args)
		}
		// Typing `/name args` runs the skill directly: only an exact first-token skill name takes this path, otherwise it searches as usual.
		if name, args := splitSlashSkill(cmd); name != "" {
			if registry := m.assistant.Skills(); registry != nil {
				if _, ok := registry.Get(name); ok {
					return m.runSkill(name, args)
				}
			}
		}
		m.runSearch(strings.TrimPrefix(cmd, "/"))
		return nil
	}

	// Commands with arguments must match before the switch: the switch only knows full command names, so `:profile create work` would hit default and be Unknown command.
	name := strings.TrimPrefix(cmd, ":")

	if args, ok := matchSlashCommand(name, "profile"); ok {
		return m.profileCommand(args)
	}

	switch name {
	case "q", "quit":
		d := components.NewQuitConfirmDialogForQuit(components.Language(m.currentLang))
		d.SetBounds(m.termWidth, m.termHeight)
		m.dialogStack.Push(d)

	case "q!", "quit!":
		// force quit, skipping confirmation (vim convention)
		m.saveAndFlushTaskMemory()
		m.quitting = true
		m.cleanupDebounceTimer()
		return tea.Quit

	case "h", "help":
		return m.toggleHelpDialog()

	case "mode":
		mode := "NORMAL"
		if !m.commandMode {
			mode = "INSERT"
		}
		m.logEntries = append(m.logEntries, logEntry{
			timestamp: time.Now(),
			eventType: "status",
			content:   fmt.Sprintf("Current mode: %s | Task running: %v | Buffer: %q", mode, m.taskRunning, m.commandBuffer),
		})
		m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])

	case "language":
		m.toggleLanguage()

	case "route", "routing":
		return m.showRoutingDialog()

	case "model", "m":
		return m.showModelSelectionDialog()

	case "timeout":
		return m.showTimeoutDialog()

	case "clear":
		m.clearCurrentSession()

	case "nohl", "noh":
		m.clearSearch()

	case "hist", "history":
		return m.historyFromCmdline()

	case "resume", "rs":
		return m.resumeFromCmdline()

	case "setup":
		return m.enterSetupMode()

	case "skills":
		return m.showSkillsDialog()

	case "mcp":
		return m.showMCPDialog()

	case "pause":
		return m.pauseActiveTask()

	case "continue", "unpause":
		return m.continueActiveTask()

	default:
		m.setInfoMsg(fmt.Sprintf(trText("UnknownCommand"), name))
	}
	return nil
}

// historyFromCmdline opens the history view; refused while a task is running.
func (m *model) historyFromCmdline() tea.Cmd {
	if m.taskRunning {
		m.setInfoMsg(langManager.GetText("TabCannotWhileRunning"))
		return nil
	}
	if !m.commandMode {
		m.enterNormalMode()
	}
	return enterHistoryMode(m)
}

// resumeFromCmdline opens the resume view; refused while a task is running.
func (m *model) resumeFromCmdline() tea.Cmd {
	if m.taskRunning {
		m.setInfoMsg(langManager.GetText("TabCannotWhileRunning"))
		return nil
	}
	if !m.commandMode {
		m.enterNormalMode()
	}
	return enterResumeMode(m)
}

// pauseActiveTask engages the current task's pause gate (layer A): unlike Esc it does not cancel the ctx — execution
// stops at the next step boundary and continues in place after /continue (hence the "next boundary" wording).
func (m *model) pauseActiveTask() tea.Cmd {
	gate := m.activeGate()
	if gate == nil {
		m.setInfoMsg("No running task to pause")
		return nil
	}
	if gate.Paused() {
		m.setInfoMsg("Task is already paused — /continue to resume")
		return nil
	}
	gate.Pause("/pause")
	m.markTaskPaused()
	m.appendStatusLine("⏸ Pausing — the run stops at the next step boundary. /continue to resume.")
	return nil
}

// continueActiveTask releases the gate; a task cancelled while paused cannot be rescued in this process (cross-process resume is layer B in P2).
func (m *model) continueActiveTask() tea.Cmd {
	gate := m.activeGate()
	if gate == nil {
		m.setInfoMsg("No task to continue")
		return nil
	}
	if !gate.Paused() {
		m.setInfoMsg("Task is not paused")
		return nil
	}
	gate.Resume()
	m.markTaskResumed()
	m.appendStatusLine("▶ Resumed from the step boundary.")
	return nil
}

// activeGate returns the current task's gate; nil can also mean "this task's ctx carries no gate" — both must be refused rather than pretending it paused.
func (m *model) activeGate() *pause.Gate {
	if m.currentTask == nil || !m.taskRunning {
		return nil
	}
	return m.currentTask.Gate()
}

// appendStatusLine writes a status line and makes the footer recompute (the pause marker in the status bar depends on this).
func (m *model) appendStatusLine(text string) {
	m.logEntries = append(m.logEntries, logEntry{
		timestamp: time.Now(),
		eventType: "status",
		content:   text,
	})
	m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
	m.invalidateFooterCache()
}

// markTaskPaused / markTaskResumed only touch the status string and timestamp: the gate stopping produces no task_complete, so handleTaskCompleteMsg must never be used (it would replace the whole ctx the gate hangs on).
func (m *model) markTaskPaused() {
	if m.currentTask != nil {
		m.currentTask.Status = http.TaskStatusPaused
		m.currentTask.UpdatedAt = time.Now()
	}
}

func (m *model) markTaskResumed() {
	if m.currentTask != nil {
		m.currentTask.Status = http.TaskStatusRunning
		m.currentTask.UpdatedAt = time.Now()
	}
}

// timeoutTarget is the sentinel Target for the "LLM call timeout" row of the model settings panel (see the AgentSelectDialog branch in tui_update_keys.go).
const timeoutTarget = "timeout"

// compressionTarget is the sentinel Target for the "compression threshold" row of the model settings panel (same; selecting it opens the compression dialog).
const compressionTarget = "compression"

// telemetryContentTarget is the sentinel Target for the "trace body reporting level" row of the model settings panel (same;
// selecting it opens the content level dialog, not the provider picker).
const telemetryContentTarget = "telemetry_content"

// compressionThresholdLabel renders [compression] context_compression_threshold as the panel summary:
// <=0 = not written in the file (or written <=0) = resolved automatically from the model catalog window.
func compressionThresholdLabel(v int) string {
	if v <= 0 {
		return "auto"
	}
	return strconv.Itoa(v)
}

// compressionKeepLabel is the same for tool_result_keep_tokens (<=0 = the code default of 200).
func compressionKeepLabel(v int) string {
	if v <= 0 {
		return "default"
	}
	return strconv.Itoa(v)
}

// readCompressionRaw reads the raw TOML values of the two [compression] keys (0 = not written).
//
// The raw file must be read rather than client.Config: validate backfills an unwritten tool_result_keep_tokens
// to 200, so the validated struct cannot tell "the user wrote 200" from "the user wrote nothing" — the first should show 200, the second default.
func readCompressionRaw(path string) (threshold, keepTokens int) {
	if path == "" {
		return 0, 0
	}
	raw, err := config.DecodeRaw(path)
	if err != nil {
		return 0, 0
	}
	comp := subMap(raw, "compression")
	if comp == nil {
		return 0, 0
	}
	return intAt(comp["context_compression_threshold"]), intAt(comp["tool_result_keep_tokens"])
}

// showModelSelectionDialog opens an interactive agent → provider selection dialog
func (m *model) showModelSelectionDialog() tea.Cmd {
	// The model can be switched while a task runs: it changes the Client's runtime override, so an in-flight call is unaffected.
	if m.taskRunning {
		m.logEntries = append(m.logEntries, logEntry{
			timestamp: time.Now(),
			eventType: "status",
			content:   "Task running: the in-flight call keeps its model; the Director uses the new one at its next step, sub-agents at their next delegation.",
		})
		m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
	}

	validAgents := []string{"director", "coding", "repo", "chat", "meta", "devops", "browser"}
	client := m.assistant.GetClient()
	// The context window of the provider currently in effect for each target, resolved the same way as the model picker (config first, catalog fallback).
	ctxWindow := func(prov string) int {
		if client == nil {
			return 0
		}
		return contextWindowFromCfg(client.Config, prov)
	}

	entries := make([]components.ConfigEntry, 0, len(validAgents)+3)
	entries = append(entries, components.ConfigEntry{
		Target:   "global",
		Group:    components.TargetGroupGlobal,
		Provider: m.currentProvider,
		Model:    m.currentModel,
		Context:  ctxWindow(m.currentProvider),
	})
	for _, agent := range validAgents {
		prov, modelName := m.assistant.GetAgentProvider(agent)
		entries = append(entries, components.ConfigEntry{
			Target:   agent,
			Group:    components.TargetGroupAgents,
			Provider: prov,
			Model:    modelName,
			Context:  ctxWindow(prov),
		})
	}
	if client != nil {
		for _, tool := range []string{"deepthinking", "design"} {
			prov, modelName := m.assistant.GetToolProviderInfo(tool)
			entries = append(entries, components.ConfigEntry{
				Target:   tool,
				Group:    components.TargetGroupTools,
				Provider: prov,
				Model:    modelName,
				Context:  ctxWindow(prov),
			})
		}
	}
	// Selecting the timeout row opens the timeout dialog rather than the provider picker (see handleDialogStackKey); the current value is shown in the model column.
	entries = append(entries, components.ConfigEntry{
		Target: timeoutTarget,
		Group:  components.TargetGroupSettings,
		Model:  config.FormatLLMTimeout(m.llmEffectiveTimeout()),
	})
	// Appended at the end (do not insert before the agents): tui_model_switch_test.go relies on validAgents following global.
	// Values come from raw TOML: unset shows auto / default rather than the 200 validate would backfill.
	threshold, keepTokens := 0, 0
	if client != nil {
		threshold, keepTokens = readCompressionRaw(client.ConfigPath)
	}
	entries = append(entries, components.ConfigEntry{
		Target: compressionTarget,
		Group:  components.TargetGroupSettings,
		Model:  compressionThresholdLabel(threshold) + " / " + compressionKeepLabel(keepTokens),
	})
	// Settings item: OTel trace body reporting level (three states off / ref / full). The model column shows the
	// in-process value currently in effect (runtime override wins; see the precedence note on telemetry.ContentModeValue).
	entries = append(entries, components.ConfigEntry{
		Target: telemetryContentTarget,
		Group:  components.TargetGroupSettings,
		Model:  telemetry.ContentModeValue().String(),
	})
	dialog := components.NewAgentSelectDialog(entries)
	dialog.SetBounds(m.termWidth, m.termHeight)
	m.dialogStack.Push(dialog)
	return nil
}

// showRoutingDialog opens the model auto-routing dialog: switches auto/fixed and lists the three auto-mode tiers with their ai_score.
func (m *model) showRoutingDialog() tea.Cmd {
	if m.assistant == nil {
		m.setInfoMsg("Routing unavailable: assistant not initialized")
		return nil
	}
	snap := m.assistant.GetRouteSnapshot()
	info := components.RoutingInfo{
		Enabled: snap.Enabled,
		Mode:    snap.Mode,
		Reason:  snap.Reason,
	}
	// Tiers are listed in the display order high intelligence → cost-effective → fast.
	for _, want := range []string{"high", "balanced", "fast"} {
		for _, t := range snap.Tiers {
			if t.Tier.String() == want {
				info.Tiers = append(info.Tiers, components.RoutingTierView{
					Label:    strings.ToUpper(want),
					Provider: t.Provider,
					Model:    t.Model,
					Score:    t.Score,
				})
			}
		}
	}
	d := components.NewRoutingDialog(info)
	d.SetBounds(m.termWidth, m.termHeight)
	m.dialogStack.Push(d)
	return nil
}

// llmTimeoutPresets are the preset options of the timeout dialog (all within the 30s..24h validation range).
var llmTimeoutPresets = []components.TimeoutOption{
	{Value: "1m", Desc: "Fast"},
	{Value: "2m", Desc: "Short"},
	{Value: "5m", Desc: "Conservative"},
	{Value: "10m", Desc: "Default"},
	{Value: "15m", Desc: "Extended"},
	{Value: "30m", Desc: "Long"},
	{Value: "1h", Desc: "Very long"},
	{Value: "2h", Desc: "Maximum"},
}

// llmEffectiveTimeout returns the LLM call timeout in effect: global runtime value → in-memory config → default DefaultLLMCallTimeout.
func (m *model) llmEffectiveTimeout() time.Duration {
	current := config.GlobalLLMTimeout()
	if current <= 0 && m.assistant != nil {
		if client := m.assistant.GetClient(); client != nil && client.Config != nil {
			current = client.Config.LLM.Timeout
		}
	}
	if current <= 0 {
		current = config.DefaultLLMCallTimeout
	}
	return current
}

// showTimeoutDialog opens the LLM call timeout dialog: the current value at the top, Enter applies at runtime only, Space applies and persists.
func (m *model) showTimeoutDialog() tea.Cmd {
	if m.assistant == nil {
		m.setInfoMsg("Timeout settings unavailable: assistant not initialized")
		return nil
	}
	current := m.llmEffectiveTimeout()
	currentLabel := config.FormatLLMTimeout(current)

	// Cursor position: jump straight to a preset when the current value matches one (compared by duration so CurrentRaw and the option Value agree), else insert a "Current" row at the top.
	options := make([]components.TimeoutOption, 0, len(llmTimeoutPresets)+1)
	currentRaw := ""
	for _, o := range llmTimeoutPresets {
		if currentRaw == "" {
			if pd, err := time.ParseDuration(o.Value); err == nil && pd == current {
				currentRaw = o.Value
			}
		}
		options = append(options, o)
	}
	if currentRaw == "" {
		options = append([]components.TimeoutOption{{Value: currentLabel, Desc: "Current"}}, options...)
		currentRaw = currentLabel
	}

	d := components.NewLLMTimeoutDialog(components.TimeoutInfo{
		CurrentLabel: currentLabel,
		CurrentRaw:   currentRaw,
		Options:      options,
	})
	d.SetBounds(m.termWidth, m.termHeight)
	m.dialogStack.Push(d)
	return nil
}

// applyLLMTimeout applies the timeout in three steps and logs it: runtime global value (atomic) → in-memory config sync (llm.Client guards it with mu) → persist to config.toml when persist=true.
func (m *model) applyLLMTimeout(d time.Duration, persist bool) {
	logStatus := func(kind, content string) {
		m.logEntries = append(m.logEntries, logEntry{
			timestamp: time.Now(),
			eventType: kind,
			content:   content,
		})
		m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
	}
	var client *llm.Client
	if m.assistant != nil {
		client = m.assistant.GetClient()
	}

	// 1) Runtime effect: the global value (single write point, atomic keeps it concurrency-safe) + in-memory config sync
	if client != nil {
		if err := client.SetLLMTimeout(d); err != nil {
			// fallback: keep the global runtime value in effect even if the in-memory config update fails
			config.SetGlobalLLMTimeout(d)
			logStatus("error", fmt.Sprintf("Applied timeout %s to runtime globals only: %v", config.FormatLLMTimeout(d), err))
			return
		}
	} else {
		config.SetGlobalLLMTimeout(d)
	}

	// 2) persist=false: runtime only (e.g. the dialog's Enter), config.toml is not written
	if !persist {
		logStatus("status", fmt.Sprintf("LLM call timeout set to %s (runtime only)", config.FormatLLMTimeout(d)))
		return
	}

	if client != nil {
		if err := client.PersistLLMTimeout(d); err != nil {
			logStatus("status", fmt.Sprintf("LLM call timeout set to %s (runtime only — not persisted: %v)", config.FormatLLMTimeout(d), err))
			return
		}
		logStatus("status", fmt.Sprintf("LLM call timeout set to %s (persisted to config.toml)", config.FormatLLMTimeout(d)))
		return
	}
	logStatus("status", fmt.Sprintf("LLM call timeout set to %s (runtime only — LLM client not available)", config.FormatLLMTimeout(d)))
}

// showTelemetryContentDialog opens the trace body level dialog: the cursor lands on the current value,
// Enter applies at runtime only, Space applies and persists to [telemetry] content in config.toml.
func (m *model) showTelemetryContentDialog() tea.Cmd {
	d := components.NewTelemetryContentDialog(telemetry.ContentModeValue().String())
	d.SetBounds(m.termWidth, m.termHeight)
	m.dialogStack.Push(d)
	return nil
}

// applyTelemetryContent applies the content level and logs it: (1) takes effect at runtime (the telemetry package's atomic override,
// consulted on every call via ContentModeValue(), so it is immediate) → (2) written back to config.toml when persist=true.
func (m *model) applyTelemetryContent(mode string, persist bool) {
	logStatus := func(kind, content string) {
		m.logEntries = append(m.logEntries, logEntry{
			timestamp: time.Now(),
			eventType: kind,
			content:   content,
		})
		m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
	}
	var client *llm.Client
	if m.assistant != nil {
		client = m.assistant.GetClient()
	}

	// 1) Runtime effect: independent of the client (the telemetry package is a global singleton); the client only does the in-memory config step.
	if client != nil {
		if err := client.SetTelemetryContent(mode); err != nil {
			logStatus("error", fmt.Sprintf("Telemetry content mode not applied: %v", err))
			return
		}
	} else if mm, ok := telemetry.ParseContentMode(mode); ok {
		telemetry.SetContentMode(mm)
	} else {
		logStatus("error", fmt.Sprintf("Telemetry content mode not applied: invalid mode %q", mode))
		return
	}

	// 2) persist=false: runtime only (e.g. the dialog's Enter), config.toml is not written
	if !persist {
		logStatus("status", fmt.Sprintf("Telemetry trace content set to %s (runtime only)", mode))
		return
	}

	if client != nil {
		if err := client.PersistTelemetryContent(mode); err != nil {
			logStatus("status", fmt.Sprintf("Telemetry trace content set to %s (runtime only — not persisted: %v)", mode, err))
			return
		}
		logStatus("status", fmt.Sprintf("Telemetry trace content set to %s (persisted to config.toml)", mode))
		return
	}
	logStatus("status", fmt.Sprintf("Telemetry trace content set to %s (runtime only — LLM client not available)", mode))
}

// showCompressionDialog opens the dialog for the two numeric [compression] knobs: both fields are prefilled from the
// raw TOML (unset = empty box); Enter saves to config.toml, Esc cancels.
func (m *model) showCompressionDialog() tea.Cmd {
	if m.assistant == nil {
		m.setInfoMsg("Compression settings unavailable: assistant not initialized")
		return nil
	}
	threshold, keepTokens := 0, 0
	if client := m.assistant.GetClient(); client != nil {
		threshold, keepTokens = readCompressionRaw(client.ConfigPath)
	}
	d := components.NewCompressionDialog(components.CompressionInfo{
		Fields: []components.CompressionField{
			{
				Key:         "context_compression_threshold",
				Placeholder: strconv.Itoa(compression.DefaultContextCompressionThreshold),
				Hint:        "empty = auto from model window",
			},
			{
				Key:         "tool_result_keep_tokens",
				Placeholder: strconv.Itoa(compression.DefaultToolResultKeepTokens),
				Hint:        fmt.Sprintf("empty = code default (%d)", compression.DefaultToolResultKeepTokens),
			},
		},
		Threshold:  threshold,
		KeepTokens: keepTokens,
	})
	d.SetBounds(m.termWidth, m.termHeight)
	m.dialogStack.Push(d)
	return nil
}

// applyCompression writes both values back to config.toml (<=0 = delete the key = code default) and echoes the result.
//
// The compression options are read at assembly time (compressionOptionsFromConfig is called when director / each agent
// is built); there is no atomic runtime global like the timeout, so the only tier here is "save, effective next start" —
// an Enter "runtime only" tier would be a fake.
func (m *model) applyCompression(threshold, keepTokens int) {
	logStatus := func(kind, content string) {
		m.logEntries = append(m.logEntries, logEntry{
			timestamp: time.Now(),
			eventType: kind,
			content:   content,
		})
		m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
	}
	summary := compressionThresholdLabel(threshold) + " / " + compressionKeepLabel(keepTokens)
	var client *llm.Client
	if m.assistant != nil {
		client = m.assistant.GetClient()
	}
	if client == nil {
		logStatus("status", "Compression thresholds not saved — LLM client not available")
		return
	}
	if err := client.PersistCompression(threshold, keepTokens); err != nil {
		logStatus("error", fmt.Sprintf("Failed to save compression thresholds: %v", err))
		return
	}
	logStatus("status", fmt.Sprintf("Compression thresholds saved: %s (applies to the next session)", summary))
}

// showSkillsDialog lists the loaded skills (name / description / source / front-matter tier); SetBounds must be called before pushing (the dialog guard swallows WindowSizeMsg, and a missing call renders 0×0).
func (m *model) showSkillsDialog() tea.Cmd {
	var rows []components.SkillRow
	if registry := m.assistant.Skills(); registry != nil {
		for _, s := range registry.Skills() {
			rows = append(rows, components.SkillRow{
				Name:        s.Name,
				Description: s.Description,
				Source:      s.Source,
				FrontMatter: s.FrontMatter,
			})
		}
	}
	d := components.NewSkillsDialog(rows)
	d.SetBounds(m.termWidth, m.termHeight)
	m.dialogStack.Push(d)
	return nil
}

// showMCPDialog lists each server's status ledger (same source as the status line in the system prompt).
func (m *model) showMCPDialog() tea.Cmd {
	var rows []components.MCPServerRow
	for _, h := range m.assistant.MCPServers() {
		detail := h.Error
		if detail == "" {
			detail = firstLine(h.Instructions)
		}
		rows = append(rows, components.MCPServerRow{
			Name:    h.Name,
			State:   h.State.String(),
			Detail:  detail,
			Tools:   h.Tools,
			Curated: h.Curated,
		})
	}
	d := components.NewMCPDialog(rows, m.assistant.MCPStatusLines())
	d.SetBounds(m.termWidth, m.termHeight)
	m.dialogStack.Push(d)
	return nil
}

// runSkill pastes the skill body into the task submission: the user picked it explicitly, so they should not pay another use_skill round trip.
func (m *model) runSkill(name, args string) tea.Cmd {
	registry := m.assistant.Skills()
	if registry == nil {
		m.setInfoMsg(trText("SkillNotEnabled"))
		return nil
	}
	skill, ok := registry.Get(name)
	if !ok {
		m.setInfoMsg(fmt.Sprintf(trText("SkillNotFound"), name))
		return nil
	}
	body := skill.Body
	// The line below injects a prompt for the LLM (governed by [agent] lang), not TUI copy —
	// it is independent of the UI language and deliberately left alone this round.
	if strings.TrimSpace(args) != "" {
		body += "\n\n---\n用户上下文: " + args
	}
	m.setInfoMsg(fmt.Sprintf(trText("SkillRunning"), skill.Name))
	return m.submitTaskWithContent(body)
}

// firstLine takes the first line of a text (the MCP panel's detail column fits one line).
func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return line
}
