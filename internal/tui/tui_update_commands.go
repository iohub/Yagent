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

// matchSlashCommand 判定 cmd 是否是 `name` 本体或 `name args...` 并返回剩余参数：只认完全相等或后跟空格（`/plasmafoo` 回落搜索）。
func matchSlashCommand(cmd, name string) ([]string, bool) {
	if cmd == name {
		return nil, true
	}
	if !strings.HasPrefix(cmd, name+" ") {
		return nil, false
	}
	return strings.Fields(cmd[len(name):]), true
}

// processCommand 执行 ":" 命令行内容，或驱动 "/" 搜索；无前缀的裸文本按命令处理。
func (m *model) processCommand(cmd string) tea.Cmd {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return nil
	}

	// "/" 搜索：真高亮 + 跳转，n/N 在命中之间循环（见 tui_search.go）
	if strings.HasPrefix(cmd, "/") {
		if cmd == "/resume" || cmd == "/rs" {
			return m.resumeFromCmdline()
		}
		// 暂停闸门必须显式列出（否则 /pause 变成搜 "pause"）：/pause 与 /continue 在同一棵 ctx 上停住再走，与 /resume 换 ctx 不同。
		if cmd == "/pause" {
			return m.pauseActiveTask()
		}
		if cmd == "/continue" || cmd == "/unpause" {
			return m.continueActiveTask()
		}
		// 信息面板同样必须显式列出，否则 /skills 是在搜字符串 "skills"。
		if cmd == "/skills" {
			return m.showSkillsDialog()
		}
		if cmd == "/mcp" {
			return m.showMCPDialog()
		}
		// 同样必须显式列出（否则是在搜字符串）；首个 token 精确命中才认，`/plasmafoo` 继续回落搜索。
		if args, ok := matchSlashCommand(cmd, "/plasma"); ok {
			return m.plasmaCommand(args)
		}
		if args, ok := matchSlashCommand(cmd, "/proposals"); ok {
			return m.proposalsCommand(args)
		}
		// 配置档切换：同样必须显式列出，`:profile` 与 `/profile` 指向同一个入口。
		if args, ok := matchSlashCommand(cmd, "/profile"); ok {
			return m.profileCommand(args)
		}
		// 手打 `/name args` 直接执行技能：首个 token 精确命中技能名才走这条路，否则照旧搜索。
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

	// 带参命令必须在 switch 之前匹配：switch 只认完整命令名，`:profile create work` 落到 default 就是 Unknown command。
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
		// 强制退出，跳过确认（vim 约定）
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

// historyFromCmdline 进入历史视图；任务运行中拒绝。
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

// resumeFromCmdline 进入恢复视图；任务运行中拒绝。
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

// pauseActiveTask 按下当前任务的暂停闸门（A 层）：与 Esc 不同，它不取消 ctx，执行在下一个 step 边界停住、
// /continue 之后原地往下跑（文案因此说"下一个边界"）。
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

// continueActiveTask 放开闸门；暂停中被取消的任务在本进程里救不回来（跨进程继续是 P2 的 B 层）。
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

// activeGate 取当前任务的闸门；返回 nil 也可能是"这个任务的 ctx 没带闸门"——两种都必须拒绝而不是假装停了。
func (m *model) activeGate() *pause.Gate {
	if m.currentTask == nil || !m.taskRunning {
		return nil
	}
	return m.currentTask.Gate()
}

// appendStatusLine 写一行状态提示并让 footer 重算（状态栏里的暂停标记就靠这一步）。
func (m *model) appendStatusLine(text string) {
	m.logEntries = append(m.logEntries, logEntry{
		timestamp: time.Now(),
		eventType: "status",
		content:   text,
	})
	m.appendLogEntry(&m.logEntries[len(m.logEntries)-1])
	m.invalidateFooterCache()
}

// markTaskPaused / markTaskResumed 只动状态字符串与时间戳：闸门停住不产生 task_complete，绝不能走 handleTaskCompleteMsg（那里会换掉整棵 ctx，闸门就挂在被换掉的那棵上）。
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

// timeoutTarget 是模型设置面板中"LLM 调用超时"行的哨兵 Target 值（见 tui_update_keys.go 的 AgentSelectDialog 分支）。
const timeoutTarget = "timeout"

// compressionTarget 是模型设置面板中"压缩阈值"行的哨兵 Target 值（同上，选中它弹压缩对话框）。
const compressionTarget = "compression"

// telemetryContentTarget 是模型设置面板中"trace 消息体上报档位"行的哨兵 Target 值（同上，
// 选中它弹内容档位对话框，而不是 provider 选择器）。
const telemetryContentTarget = "telemetry_content"

// compressionThresholdLabel 把 [compression] context_compression_threshold 渲染成面板上的摘要：
// <=0 = 文件里没写（或写了 <=0）= 按模型目录窗口自动解析。
func compressionThresholdLabel(v int) string {
	if v <= 0 {
		return "auto"
	}
	return strconv.Itoa(v)
}

// compressionKeepLabel 同上，对应 tool_result_keep_tokens（<=0 = 代码默认 200）。
func compressionKeepLabel(v int) string {
	if v <= 0 {
		return "default"
	}
	return strconv.Itoa(v)
}

// readCompressionRaw 读 [compression] 两键的**原始 TOML 值**（0 = 没写）。
//
// 必须读原始文件而不是 client.Config：validate 会把未写的 tool_result_keep_tokens 回填成 200，
// 读校验后的结构体分不出"用户写了 200"与"用户没写"—— 前者该在面板上显示 200，后者该显示 default。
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
	// 运行中也能换模型：改的是 Client 的运行时覆盖，正在飞的那次调用不受影响。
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
	// 每个目标当前生效 provider 的上下文窗口，与模型选择器同一套解析（配置优先，目录兜底）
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
	// 选中超时项打开超时对话框而非 provider 选择器（见 handleDialogStackKey），当前生效值显示在 model 列。
	entries = append(entries, components.ConfigEntry{
		Target: timeoutTarget,
		Group:  components.TargetGroupSettings,
		Model:  config.FormatLLMTimeout(m.llmEffectiveTimeout()),
	})
	// 追加在末尾（不要插到 agents 之前）：tui_model_switch_test.go 依赖 global 之后紧跟 validAgents。
	// 值读原始 TOML：未设显示 auto / default，而不是 validate 回填出来的 200。
	threshold, keepTokens := 0, 0
	if client != nil {
		threshold, keepTokens = readCompressionRaw(client.ConfigPath)
	}
	entries = append(entries, components.ConfigEntry{
		Target: compressionTarget,
		Group:  components.TargetGroupSettings,
		Model:  compressionThresholdLabel(threshold) + " / " + compressionKeepLabel(keepTokens),
	})
	// 设置项：OTel trace 消息体上报档位（三态 off / ref / full）。model 列显示**进程内**
	// 当前生效值（运行期 override 优先，见 telemetry.ContentModeValue 的优先级注释）。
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

// showRoutingDialog 打开模型自动路由对话框：切换 auto/fixed，并展示 auto 模式三档模型及其 ai_score。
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
	// 按 高智商 → 性价比 → 快速 的展示顺序取档位。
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

// llmTimeoutPresets 是超时对话框的预设选项（全部在 30s ~ 24h 校验范围内）。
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

// llmEffectiveTimeout 返回当前生效的 LLM 调用超时：全局运行时值 → 内存配置 → 默认值 DefaultLLMCallTimeout。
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

// showTimeoutDialog 打开 LLM 调用超时对话框：顶部展示当前生效值，Enter 仅运行时应用、Space 应用并持久化。
func (m *model) showTimeoutDialog() tea.Cmd {
	if m.assistant == nil {
		m.setInfoMsg("Timeout settings unavailable: assistant not initialized")
		return nil
	}
	current := m.llmEffectiveTimeout()
	currentLabel := config.FormatLLMTimeout(current)

	// 游标定位：当前值命中预设时直接定位（按 duration 值比较，保证 CurrentRaw 与选项 Value 一致），否则头部插入 "Current" 项。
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

// applyLLMTimeout 按三级动作应用超时并写日志：运行时全局值（atomic）→ 内存配置同步（llm.Client 以 mu 保护）→ persist=true 时持久化到 config.toml。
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

	// 1) 运行时生效：全局值（唯一写入口，atomic 保证并发安全）+ 内存配置同步
	if client != nil {
		if err := client.SetLLMTimeout(d); err != nil {
			// 兜底：内存配置更新失败时仍保证全局运行时值生效
			config.SetGlobalLLMTimeout(d)
			logStatus("error", fmt.Sprintf("Applied timeout %s to runtime globals only: %v", config.FormatLLMTimeout(d), err))
			return
		}
	} else {
		config.SetGlobalLLMTimeout(d)
	}

	// 2) persist=false：仅运行时生效（如对话框 Enter），不写 config.toml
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

// showTelemetryContentDialog 打开 trace 消息体上报档位对话框：游标落在当前生效值上，
// Enter 仅运行时应用、Space 应用并持久化到 config.toml 的 [telemetry] content。
func (m *model) showTelemetryContentDialog() tea.Cmd {
	d := components.NewTelemetryContentDialog(telemetry.ContentModeValue().String())
	d.SetBounds(m.termWidth, m.termHeight)
	m.dialogStack.Push(d)
	return nil
}

// applyTelemetryContent 应用内容档位并写日志：① 运行期生效（telemetry 包的原子 override，
// 写入点每次调用都查 ContentModeValue()，所以立刻生效）→ ② persist=true 时写回 config.toml。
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

	// 1) 运行时生效：不依赖 client（telemetry 包是全局单例），client 只负责内存配置那一步。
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

	// 2) persist=false：仅运行时生效（如对话框 Enter），不写 config.toml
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

// showCompressionDialog 打开 [compression] 两个数值旋钮的对话框：两格按**原始 TOML**现状预填
// （未设 = 空框），Enter 保存到 config.toml、Esc 取消。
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

// applyCompression 把两值写回 config.toml（<=0 = 删键 = 取代码默认）并回显。
//
// 压缩选项是**装配期读取**的（compressionOptionsFromConfig 在 director / 各 agent 构造时调用），
// 没有 timeout 那样的 atomic 运行时全局值，所以这里只有"保存、下次启动生效"这一档 ——
// 做一个 Enter 的"仅运行时"档只会是假生效。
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

// showSkillsDialog 列出已加载的技能（名称/描述/来源/front-matter 档）；入栈前必须 SetBounds（弹窗守卫吞 WindowSizeMsg，漏设则按 0×0 渲染）。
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

// showMCPDialog 列出每个 server 的状态账（与 system prompt 的状态行同源）。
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

// runSkill 把技能正文拼进任务提交：用户显式点了它，就不该再为它付一次 use_skill 往返。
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
	// 下面这行注入的是**给 LLM 的提示词**（受 [agent] lang 管），不是 TUI 文案 ——
	// 它跟界面语言无关，这一轮刻意不动。
	if strings.TrimSpace(args) != "" {
		body += "\n\n---\n用户上下文: " + args
	}
	m.setInfoMsg(fmt.Sprintf(trText("SkillRunning"), skill.Name))
	return m.submitTaskWithContent(body)
}

// firstLine 取一段文本的首行（MCP 面板的详情列只放得下一行）。
func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return line
}
