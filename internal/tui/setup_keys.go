// 引导向导的按键分派、表单行规格与首启必答项（docs/setup-wizard-ui-design.md §3、§5）。
package tui

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"yagent/internal/compression"
	"yagent/internal/config"
	"yagent/internal/models"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
)

// formGroup 是表单的一区：分组必须与 queueProviderOp / config.WriteProvider 的校验同源
// （TestWizardRequiredGroupMatchesValidator），否则"必填"会和"保存时报错"漂移。
type formGroup int

const (
	groupRequired formGroup = iota
	groupOptional
)

// formRow 是表单的一行。temperature 刻意不在表单里：ProviderConfig.Temperature 是裸
// float64，"写了 0.0"与"没写"不可区分，而显式发 temperature:0 会把服务端采样顶成贪心解码；
// 文件里已有的值由 collectDraft 带过去。api_key 与 api_key_env 是一行两态（w.keyMode）：
// config.WriteProvider 本就按"env 非空就删 api_key、否则删 api_key_env"处理互斥。
type formRow struct {
	label       string
	key         string
	placeholder string
	hint        string
	numeric     bool
	secret      bool
	group       formGroup
}

var formRows = []formRow{
	{
		label: "name", key: "name", placeholder: "gateway", group: groupRequired,
		hint: "A-Z a-z 0-9 _ - · renaming later makes a second block",
	},
	{
		label: "api_base_url", key: "api_base_url", placeholder: "https://api.example.com/v1", group: groupRequired,
		hint: "any OpenAI-compatible endpoint · ctrl+p picks a known gateway",
	},
	{
		label: "api_key", key: "api_key", placeholder: "sk-...", secret: true, group: groupRequired,
		hint: "f2 keeps the secret in an env var instead",
	},
	{
		label: "model", key: "model", placeholder: "qwen3-coder-plus", group: groupRequired,
		hint: "catalog hits prefill context_window and feed the compression threshold",
	},
	{
		label: "api_format", key: "api_format", placeholder: "openai", group: groupOptional,
		hint: "openai | anthropic (native Messages + Extended Thinking)",
	},
	{
		label: "reasoning_effort", key: "reasoning_effort", placeholder: "high", group: groupOptional,
		hint: "low | medium | high | max · unrecognised = thinking off",
	},
	{
		label: "max_tokens", key: "max_tokens", placeholder: "8192", numeric: true, group: groupOptional,
		hint: "engine-level default · per-call override wins",
	},
	{
		label: "context_window", key: "context_window", placeholder: "1000000", numeric: true, group: groupOptional,
		hint: "TUI context bar only — the compression threshold comes from the catalog",
	},
}

func formRowIndexByKey(key string) int {
	for i, r := range formRows {
		if r.key == key {
			return i
		}
	}
	return -1
}

// visibleFormRows 返回当前可见的行号：折叠区的行不参与 tab 循环，焦点不可能停在看不见的输入框里。
func (w *setupWizard) visibleFormRows() []int {
	out := make([]int, 0, len(formRows))
	for i, r := range formRows {
		if r.group == groupOptional && !w.optionalOpen {
			continue
		}
		out = append(out, i)
	}
	return out
}

// lastVisibleRow 是"在这行按 enter = 存草稿"的唯一判据（硬编码 len(w.inputs)-1 在折叠区下会指错行）。
func (w *setupWizard) lastVisibleRow() int {
	v := w.visibleFormRows()
	if len(v) == 0 {
		return 0
	}
	return v[len(v)-1]
}

func (w *setupWizard) keyModeLabel() string {
	if w.keyMode == keyFromEnv {
		return "api_key_env"
	}
	return "api_key"
}

func (w *setupWizard) rowLabel(i int) string {
	if formRows[i].key == "api_key" {
		return w.keyModeLabel()
	}
	return formRows[i].label
}

// rowHint 是行右侧的实况提示：model 行由目录结果接管，key 行按模式换措辞。
func (w *setupWizard) rowHint(i int) string {
	r := formRows[i]
	switch {
	case r.key == "model":
		return w.catalogHint(w.inputAt("model").Value())
	case r.key == "api_key":
		if w.keyMode == keyFromEnv {
			return "name of the variable · startup names it if unset · f2 types the key instead"
		}
		return fmt.Sprintf("stays in %s (0600) · f2 keeps it in $ENV instead", configFileLabel(w.path))
	default:
		return r.hint
	}
}

// configFileLabel 是"该写哪个文件"的展示名：profile 化之后硬编码 "config.toml" 会骗人，
// 这里只放文件名（完整路径在欢迎屏展示过）。
func configFileLabel(path string) string {
	if path == "" {
		return "config.toml"
	}
	return filepath.Base(path)
}

func (w *setupWizard) ensureInputs() {
	if len(w.inputs) == len(formRows) {
		return
	}
	w.inputs = make([]textarea.Model, len(formRows))
	for i := range w.inputs {
		w.inputs[i] = w.newFieldTextarea(formRows[i].placeholder)
	}
}

// newFieldTextarea 复刻 newTaskInput 的视觉令牌（见 applyTextareaTokens）。
func (w *setupWizard) newFieldTextarea(placeholder string) textarea.Model {
	ta := textarea.New()
	ta.ShowLineNumbers = false
	ta.SetHeight(1)
	ta.SetWidth(w.fieldWidth())
	ta.CharLimit = 512
	ta.SetVirtualCursor(true)
	ta.Placeholder = placeholder
	applyTextareaTokens(&ta)
	return ta
}

func (w *setupWizard) inputAt(key string) textarea.Model {
	i := formRowIndexByKey(key)
	if i < 0 || i >= len(w.inputs) {
		return textarea.Model{}
	}
	return w.inputs[i]
}

func (w *setupWizard) setInputValue(key, value string) {
	if i := formRowIndexByKey(key); i >= 0 && i < len(w.inputs) {
		w.inputs[i].SetValue(value)
	}
}

func (w *setupWizard) loadDraftIntoInputs(d config.ProviderDraft) {
	w.ensureInputs()
	if d.APIKeyEnv != "" {
		w.keyMode = keyFromEnv
	} else {
		w.keyMode = keyFromLiteral
	}
	secret := d.APIKey
	if w.keyMode == keyFromEnv {
		secret = d.APIKeyEnv
	}
	values := map[string]string{
		"name": d.Name, "api_base_url": d.APIBaseURL, "api_key": secret, "model": d.Model,
		"api_format": d.APIFormat, "reasoning_effort": d.ReasoningEffort,
		"max_tokens": posIntString(d.MaxTokens), "context_window": posIntString(d.ContextWindow),
	}
	for key, v := range values {
		w.setInputValue(key, v)
	}
	for i := range w.inputs {
		w.inputs[i].SetWidth(w.fieldWidth())
		w.inputs[i].Blur()
	}
	w.ctxAutoValue = 0
	if cw := models.ContextWindow(d.Model); cw > 0 && posIntString(d.ContextWindow) == strconv.Itoa(cw) {
		// 文件里那个值就是目录给的，没人手输过 —— 允许继续由目录接管。
		w.ctxAutoValue = cw
	}
	// 折叠不是状态，但编辑一个已有可选字段的 provider 时得看得见它们。
	w.optionalOpen = d.APIFormat != "" || d.ReasoningEffort != "" || d.MaxTokens > 0 || d.ContextWindow > 0
	w.fieldIdx = 0
	w.errMsg = ""
	w.note = ""
	if d.APIKey != "" && d.APIKeyEnv != "" {
		// 旧文件两种来源都填了：$ENV 在 validate() 里覆盖 APIKey，保存时明文那行会被删掉 —— 提前说明免得像丢数据。
		w.note = "both api_key and api_key_env were set; $ENV wins, the literal key is dropped on save"
	}
}

func posIntString(n int) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf("%d", n)
}

// collectDraft 从控件收回草稿：数字留空或非法 = 0 = 不写这一行（与"0 一律按没配"一致）。
func (w *setupWizard) collectDraft() config.ProviderDraft {
	secret := strings.TrimSpace(w.inputAt("api_key").Value())
	d := config.ProviderDraft{
		Name:            strings.TrimSpace(w.inputAt("name").Value()),
		APIBaseURL:      strings.TrimSpace(w.inputAt("api_base_url").Value()),
		Model:           strings.TrimSpace(w.inputAt("model").Value()),
		APIFormat:       strings.ToLower(strings.TrimSpace(w.inputAt("api_format").Value())),
		ReasoningEffort: strings.ToLower(strings.TrimSpace(w.inputAt("reasoning_effort").Value())),
		MaxTokens:       atoiOrZero(w.inputAt("max_tokens").Value()),
		ContextWindow:   atoiOrZero(w.inputAt("context_window").Value()),
	}
	if w.keyMode == keyFromEnv {
		d.APIKeyEnv = secret
	} else {
		d.APIKey = secret
	}
	if existing, ok := w.existingDraft(d.Name); ok {
		d.Temperature = existing.Temperature
	}
	return d
}

// toggleKeyMode 换密钥来源并把已打的字搬过去，用户不该为了改来源重打一遍 key。
func (w *setupWizard) toggleKeyMode() {
	row := formRowIndexByKey("api_key")
	if row < 0 || row >= len(w.inputs) {
		return
	}
	value := w.inputs[row].Value()
	if w.keyMode == keyFromEnv {
		w.keyMode = keyFromLiteral
	} else {
		w.keyMode = keyFromEnv
	}
	w.errMsg = ""
	if value == "" {
		return
	}
	if w.keyMode == keyFromEnv {
		// 明文 key 里挑不出变量名：只有全大写下划线才当变量名搬过去，否则清空让用户自己写。
		if !looksLikeEnvName(value) {
			w.inputs[row].SetValue("")
			w.note = "switched to $ENV: type the variable name, not the key itself"
			return
		}
	}
	w.inputs[row].SetValue(value)
}

func looksLikeEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9' && i > 0:
		case r == '_':
		default:
			return false
		}
	}
	return true
}

// applyCatalogPrefill 用内嵌目录回填 context_window：只在行为空或仍等于上次自动填的值时写，手输过的数绝不覆盖。
func (w *setupWizard) applyCatalogPrefill() {
	i := formRowIndexByKey("context_window")
	if i < 0 || i >= len(w.inputs) {
		return
	}
	cw := models.ContextWindow(strings.TrimSpace(w.inputAt("model").Value()))
	previous := w.inputs[i].Value()
	if w.ctxAutoValue > 0 && previous != strconv.Itoa(w.ctxAutoValue) {
		w.ctxAutoValue = 0 // 有人手输过，这一行从此归用户
	}
	if previous != "" && w.ctxAutoValue == 0 {
		return
	}
	if cw <= 0 {
		return
	}
	w.inputs[i].SetValue(strconv.Itoa(cw))
	w.ctxAutoValue = cw
}

func (w *setupWizard) existingDraft(name string) (config.ProviderDraft, bool) {
	if pending, ok := w.pendingFor(name); ok {
		return pending, true
	}
	for _, row := range w.snap.providers {
		if row.draft.Name == name {
			return row.draft, true
		}
	}
	return config.ProviderDraft{}, false
}

func atoiOrZero(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	var n int
	if _, err := fmt.Sscanf(s, "%d", &n); err != nil || n < 0 {
		return 0
	}
	return n
}

// setField 把焦点移到某行（唯一的焦点入口，保证隐藏行永远拿不到焦点）。
func (w *setupWizard) setField(idx int) {
	if idx < 0 || idx >= len(w.inputs) {
		return
	}
	if !w.rowIsVisible(idx) {
		return
	}
	if w.fieldIdx >= 0 && w.fieldIdx < len(w.inputs) {
		w.inputs[w.fieldIdx].Blur()
	}
	w.fieldIdx = idx
}

func (w *setupWizard) rowIsVisible(idx int) bool {
	for _, i := range w.visibleFormRows() {
		if i == idx {
			return true
		}
	}
	return false
}

func (w *setupWizard) focusField() tea.Cmd {
	if w.fieldIdx < 0 || w.fieldIdx >= len(w.inputs) {
		return nil
	}
	w.inputs[w.fieldIdx].Focus()
	return textarea.Blink
}

func (w *setupWizard) moveField(delta int) (tea.Model, tea.Cmd) {
	visible := w.visibleFormRows()
	if len(visible) == 0 {
		return w, nil
	}
	at := len(visible) - 1
	for i, v := range visible {
		if v == w.fieldIdx {
			at = i
			break
		}
	}
	w.setField(visible[(at+delta+len(visible))%len(visible)])
	return w, w.focusField()
}

// Update 驱动状态机：宿主送来 KeyMsg / WindowSizeMsg / PasteMsg / Focus / Blur；向导不消费事件总线。
func (w *setupWizard) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		w.width, w.height = msg.Width, msg.Height
		w.ensureInputs()
		for i := range w.inputs {
			w.inputs[i].SetWidth(w.fieldWidth())
		}
		w.ensureCompInputs()
		for i := range w.compInputs {
			w.compInputs[i].SetWidth(w.compFieldWidth())
		}
		return w, nil

	case probeResultMsg:
		w.probing = false
		w.errMsg = ""
		w.probeDone = time.Now()
		w.probeLatency = msg.latency
		if msg.err != nil {
			// provider 的原话逐字显示：状态码与文案就是用户接下来要去搜的东西。
			w.probeErr = msg.err.Error()
			w.probeText = ""
			w.note = ""
		} else {
			w.probeErr = ""
			w.probeText = msg.text
		}
		return w, nil

	case probeTickMsg:
		// 探测期间每 120ms 走一帧。结果一到就停：空转的 spinner 比没有 spinner 更像卡死。
		if !w.probing {
			return w, nil
		}
		w.spinFrame++
		return w, tickProbe()

	case tea.KeyMsg:
		m, cmd := w.handleKey(msg)
		// done 只是状态机里的"我要走了"，退出是宿主的决定：独立跑时必须翻成 tea.Quit
		// （否则程序永远停在最后一屏），嵌在主 TUI 时不能翻（会把整个 yagent 一起退掉）。
		if w.done && w.standalone {
			return m, tea.Quit
		}
		return m, cmd
	}

	// 表单屏要把粘贴/鼠标/焦点转给当前字段的 textarea，其它屏忽略。
	if w.step == stepProviderForm && !w.presetOpen {
		switch msg.(type) {
		case tea.MouseMsg, tea.FocusMsg, tea.BlurMsg, tea.PasteMsg:
			if w.fieldIdx < 0 || w.fieldIdx >= len(w.inputs) {
				return w, nil
			}
			var cmd tea.Cmd
			w.inputs[w.fieldIdx], cmd = w.inputs[w.fieldIdx].Update(msg)
			return w, cmd
		}
	}
	if w.step == stepCompression {
		switch msg.(type) {
		case tea.MouseMsg, tea.FocusMsg, tea.BlurMsg:
			if w.cursor < 0 || w.cursor >= len(w.compInputs) {
				return w, nil
			}
			var cmd tea.Cmd
			w.compInputs[w.cursor], cmd = w.compInputs[w.cursor].Update(msg)
			return w, cmd
		}
	}
	return w, nil
}

func (w *setupWizard) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	if w.step == stepProviderForm {
		return w.handleFormKey(msg, key)
	}

	switch key {
	case "ctrl+c", "q":
		w.done = true
		return w, nil
	case "esc":
		if w.step == stepSummary {
			// 摘要屏的 Esc 回上一屏；放弃整轮填写请用 q —— 别让一次误按丢掉所有输入。
			w.step = stepFirstRun
			return w, nil
		}
		w.done = true
		return w, nil
	}

	switch w.step {
	case stepWelcome:
		switch key {
		case "enter":
			w.step = stepProviders
		case "a":
			// "直接加一家 provider"是最常见的来意（只认 enter 会让人以为界面没反应）。
			w.step = stepProviders
			return w.handleProvidersKey("a")
		}
		return w, nil
	case stepProviders:
		return w.handleProvidersKey(key)
	case stepProbe:
		return w.handleProbeKey(key)
	case stepDefault:
		return w.handleDefaultKey(key)
	case stepCompression:
		return w.handleCompressionKey(msg, key)
	case stepFirstRun:
		return w.handleFirstRunKey(key)
	case stepSummary:
		return w.handleSummaryKey(key)
	}
	return w, nil
}

// handleSummaryKey：enter 落盘，j/k/g/G 只滚动视图 —— 摘要屏没有"选中某条 op"这回事。
func (w *setupWizard) handleSummaryKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "enter":
		total := len(w.ops)
		if err := w.applyOps(); err != nil {
			// applyOps 不是事务：失败前已落盘的几条要报出来（AGENTS §11 坑 28）。
			w.errMsg = fmt.Sprintf("%s — %d of %d changes already written", err, w.writtenCount, total)
			return w, nil
		}
		w.saved = true
		w.note = fmt.Sprintf("wrote %d change(s) to %s", total, w.path)
		w.ops = nil
		w.done = true
		return w, nil
	case "down", "j":
		w.summaryTop++
		return w, nil
	case "up", "k":
		if w.summaryTop > 0 {
			w.summaryTop--
		}
		return w, nil
	case "g":
		w.summaryTop = 0
		return w, nil
	case "G":
		w.summaryTop = len(w.ops)
		return w, nil
	}
	return w, nil
}

func (w *setupWizard) handleFormKey(msg tea.KeyMsg, key string) (tea.Model, tea.Cmd) {
	if w.presetOpen {
		return w.handlePresetKey(key)
	}
	switch key {
	case "esc":
		w.step = stepProviders
		return w, nil
	case "ctrl+s":
		w.queueProviderOp()
		return w, nil
	case "tab":
		return w.moveField(1)
	case "shift+tab", "backtab":
		return w.moveField(-1)
	case "enter":
		if w.fieldIdx == w.lastVisibleRow() {
			w.queueProviderOp()
			return w, nil
		}
		return w.moveField(1)
	case "ctrl+o":
		// 模态键一律带修饰符：裸字母要先进 textarea，否则填 URL 时会撬开预设列表。
		return w.toggleOptional()
	case "ctrl+p":
		w.presetOpen = true
		w.cursor = 0
		w.errMsg = ""
		return w, nil
	case "f2":
		w.toggleKeyMode()
		return w, w.focusField()
	}

	// 名称不可改：改名等于另一个块，会把旧块留在文件里冒充生效配置。
	if formRows[w.fieldIdx].key == "name" && w.editing != "" {
		return w, nil
	}

	// 数字字段里字母直接忽略，免得 "8k" 这种写法静默变成 0。
	if formRows[w.fieldIdx].numeric {
		for _, r := range key {
			if r < '0' || r > '9' {
				return w, nil
			}
		}
	}
	var cmd tea.Cmd
	w.inputs[w.fieldIdx], cmd = w.inputs[w.fieldIdx].Update(msg)
	if formRows[w.fieldIdx].key == "model" {
		w.applyCatalogPrefill()
	}
	return w, cmd
}

func (w *setupWizard) toggleOptional() (tea.Model, tea.Cmd) {
	w.optionalOpen = !w.optionalOpen
	if !w.rowIsVisible(w.fieldIdx) {
		w.setField(w.lastVisibleRow())
	}
	return w, w.focusField()
}

// handlePresetKey 是表单屏内的预设选择子模式（不是新的一屏），esc 与任何非列表键只是关掉它。
func (w *setupWizard) handlePresetKey(key string) (tea.Model, tea.Cmd) {
	n := len(endpointPresets)
	switch key {
	case "esc", "p":
		w.presetOpen = false
		return w, w.focusField()
	case "down", "j":
		w.cursor = (w.cursor + 1) % n
	case "up", "k":
		w.cursor = (w.cursor - 1 + n) % n
	case "enter":
		w.applyPreset(endpointPresets[w.cursor])
		return w, w.focusField()
	default:
		if idx, ok := digitIndex(key, n); ok {
			w.cursor = idx
			w.applyPreset(endpointPresets[idx])
			return w, w.focusField()
		}
		w.presetOpen = false
		return w, w.focusField()
	}
	return w, w.focusField()
}

func digitIndex(key string, n int) (int, bool) {
	if len(key) != 1 || key[0] < '1' || key[0] > '9' {
		return 0, false
	}
	i := int(key[0] - '1')
	if i >= n {
		return 0, false
	}
	return i, true
}

func (w *setupWizard) handleProvidersKey(key string) (tea.Model, tea.Cmd) {
	rows := w.effectiveProviders()
	move := func(delta int) {
		if len(rows) == 0 {
			return
		}
		w.cursor = (w.cursor + delta + len(rows)) % len(rows)
	}
	switch key {
	case "up", "k":
		move(-1)
		return w, nil
	case "down", "j":
		move(1)
		return w, nil
	case "a":
		w.editing = ""
		w.step = stepProviderForm
		w.loadDraftIntoInputs(config.ProviderDraft{})
		return w, w.focusField()
	case "e", "enter":
		if len(rows) == 0 {
			w.errMsg = "no provider yet — press a to add one"
			return w, nil
		}
		d := w.rowAt(rows).draft
		w.editing = d.Name
		w.step = stepProviderForm
		if pending, ok := w.pendingFor(d.Name); ok {
			d = pending
		}
		w.loadDraftIntoInputs(d)
		return w, w.focusField()
	case "d", "x":
		if len(rows) == 0 {
			return w, nil
		}
		w.queueDeleteOp(w.rowAt(rows).draft.Name)
		return w, nil
	case "s":
		if len(rows) == 0 {
			return w, nil
		}
		w.queueDefaultOp(w.rowAt(rows).draft.Name)
		return w, nil
	case "t":
		if len(rows) == 0 {
			return w, nil
		}
		d := w.rowAt(rows).draft
		if pending, ok := w.pendingFor(d.Name); ok {
			d = pending
		}
		w.step = stepProbe
		return w, w.startProbeCmd(d)
	case "c":
		if len(rows) == 0 {
			w.errMsg = "add at least one provider first"
			return w, nil
		}
		w.errMsg = ""
		w.step = stepDefault
		return w, nil
	default:
		if idx, ok := digitIndex(key, len(rows)); ok {
			w.cursor = idx
			w.step = stepProviderForm
			d := rows[idx].draft
			if pending, ok := w.pendingFor(d.Name); ok {
				d = pending
			}
			w.editing = d.Name
			w.loadDraftIntoInputs(d)
			return w, w.focusField()
		}
	}
	return w, nil
}

func (w *setupWizard) handleProbeKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "p":
		rows := w.effectiveProviders()
		return w, w.startProbeCmd(w.rowAt(rows).draft)
	case "enter":
		w.step = stepProviderForm
		return w, w.focusField()
	default:
		w.step = stepProviders
		return w, nil
	}
}

func (w *setupWizard) handleDefaultKey(key string) (tea.Model, tea.Cmd) {
	rows := w.effectiveProviders()
	switch key {
	case "up", "k":
		if w.cursor > 0 {
			w.cursor--
		}
	case "down", "j":
		if w.cursor < len(rows)-1 {
			w.cursor++
		}
	case "enter", "c":
		if len(rows) == 0 {
			w.errMsg = "no provider to default to"
			break
		}
		w.queueDefaultOp(w.rowAt(rows).draft.Name)
		w.errMsg = ""
		return w.enterCompressionStep()
	default:
		if idx, ok := digitIndex(key, len(rows)); ok {
			w.cursor = idx
			w.queueDefaultOp(rows[idx].draft.Name)
			return w.enterCompressionStep()
		}
	}
	return w, nil
}

// ── 压缩阈值（[compression] 的两个数值键） ──

// compRow 是压缩设置屏的一行。整数输入复用 provider 表单那一套（单行 textarea + 只放行
// 0-9 的字符过滤 + posIntString/atoiOrZero），写回目标是 [compression] 段。
type compRow struct {
	key         string
	label       string
	placeholder string
	hint        string
}

// 两行的语义与 internal/compression 的兜底一致：留空 = 文件里不写这个键 = 取代码默认
// （阈值由 ResolveThresholdInfo 按模型目录窗口解析，截断保留量 200）。
var compRows = []compRow{
	{
		key:         "context_compression_threshold",
		label:       "context_compression_threshold",
		placeholder: strconv.Itoa(compression.DefaultContextCompressionThreshold),
		hint:        "empty = auto from model window (compression.ResolveThresholds)",
	},
	{
		key:         "tool_result_keep_tokens",
		label:       "tool_result_keep_tokens",
		placeholder: strconv.Itoa(compression.DefaultToolResultKeepTokens),
		hint:        fmt.Sprintf("empty = code default (%d)", compression.DefaultToolResultKeepTokens),
	},
}

// compressionDraft 是压缩设置屏提交出去的两个取值；<=0 表示"不写这个键"。
type compressionDraft struct {
	threshold  int
	keepTokens int
}

func (w *setupWizard) ensureCompInputs() {
	if len(w.compInputs) == len(compRows) {
		return
	}
	w.compInputs = make([]textarea.Model, len(compRows))
	for i, r := range compRows {
		w.compInputs[i] = w.newFieldTextarea(r.placeholder)
	}
}

// enterCompressionStep 把默认档屏的确认接进压缩设置屏：现状先读进两个输入框
// （文件里没写 = 空框），游标回到第 0 行并把焦点交给它。
func (w *setupWizard) enterCompressionStep() (tea.Model, tea.Cmd) {
	w.step = stepCompression
	w.cursor = 0
	w.errMsg = ""
	w.note = ""
	w.ensureCompInputs()
	w.loadCompIntoInputs()
	return w, w.focusComp()
}

func (w *setupWizard) loadCompIntoInputs() {
	values := []string{posIntString(w.snap.compThreshold), posIntString(w.snap.compKeepTokens)}
	for i, v := range values {
		w.compInputs[i].SetValue(v)
		w.compInputs[i].SetWidth(w.compFieldWidth())
		w.compInputs[i].Blur()
	}
}

func (w *setupWizard) blurComp() {
	for i := range w.compInputs {
		w.compInputs[i].Blur()
	}
}

func (w *setupWizard) focusComp() tea.Cmd {
	if w.cursor < 0 || w.cursor >= len(w.compInputs) {
		return nil
	}
	w.compInputs[w.cursor].Focus()
	return textarea.Blink
}

func (w *setupWizard) moveComp(delta int) (tea.Model, tea.Cmd) {
	n := len(w.compInputs)
	if n == 0 {
		return w, nil
	}
	w.blurComp()
	w.cursor = (w.cursor + delta + n) % n
	return w, w.focusComp()
}

// compDraft 从两个输入框收回取值：留空或非法 = 0 = 不写这个键（取代码默认）。
func (w *setupWizard) compDraft() compressionDraft {
	w.ensureCompInputs()
	return compressionDraft{
		threshold:  atoiOrZero(w.compInputs[0].Value()),
		keepTokens: atoiOrZero(w.compInputs[1].Value()),
	}
}

// commitCompression 排队写盘并走向首启屏。摘要屏全量确认之前一个字节都不会落盘。
func (w *setupWizard) commitCompression() (tea.Model, tea.Cmd) {
	w.blurComp()
	w.dropOpsOfKind("compression")
	w.ops = append(w.ops, pendingOp{
		kind: "compression",
		comp: w.compDraft(),
		note: "write [compression] thresholds",
	})
	w.step = stepFirstRun
	w.cursor = 0
	return w, nil
}

func (w *setupWizard) handleCompressionKey(msg tea.KeyMsg, key string) (tea.Model, tea.Cmd) {
	switch key {
	case "up", "k":
		return w.moveComp(-1)
	case "down", "j", "tab":
		return w.moveComp(1)
	case "c":
		return w.commitCompression()
	case "enter":
		if w.cursor == len(compRows)-1 {
			return w.commitCompression()
		}
		return w.moveComp(1)
	case "backspace", "delete", "left", "right", "home", "end", "ctrl+u":
		// 编辑键照常进 textarea：0-9 过滤不能把退格也拦掉（打错一位就只剩放弃这一屏）。
	default:
		for _, r := range key {
			if r < '0' || r > '9' {
				return w, nil
			}
		}
	}
	if w.cursor < 0 || w.cursor >= len(w.compInputs) {
		return w, nil
	}
	var cmd tea.Cmd
	w.compInputs[w.cursor], cmd = w.compInputs[w.cursor].Update(msg)
	return w, cmd
}

// 首启必答项（决策记录 D3）：第一次用就必须决定、手写 TOML 时最容易漏的五项；每行是离散取值，左右键循环。
var firstRunValueSets = [5][]string{
	{"(no instruction)", "Chinese", "English"},
	{"ask for approval", "yolo (-y)", "full yolo (-Y)"},
	{"auto", "fixed"},
	{"enabled", "disabled"},
	{"5m", "10m", "15m", "30m"},
}

var firstRunLabels = [5]string{"language", "autonomy", "routing", "browser", "llm timeout"}

// initFirstRunIdx 把文件现状还原成 5 个下标：向导显示的是"你现在是什么"，不是模板建议。
func (w *setupWizard) initFirstRunIdx() {
	w.firstRunIdx[0] = langIndex(w.snap.lang)
	w.firstRunIdx[1] = autonomyIndex(w.snap.yolo, w.snap.fullYolo)
	w.firstRunIdx[2] = boolIndex(w.snap.routingMode == "fixed")
	w.firstRunIdx[3] = browserIndex(w.snap.browserEnabled)
	w.firstRunIdx[4] = timeoutIndex(w.snap.llmTimeout)
}

var firstRunDescriptions = [5]string{
	"language the model writes answers and <thought> bodies in",
	"workspace-external paths still ask; the top tier removes every prompt",
	"pick fast / balanced / high per task difficulty",
	"Browser-Agent — needs the browser-control CLI and a Chrome",
	"ceiling of one LLM call; compression and retries live under it",
}

func (w *setupWizard) firstRunCurrents() [5]string {
	browser := "enabled"
	if w.snap.browserEnabled != nil && !*w.snap.browserEnabled {
		browser = "disabled"
	}
	lang := firstRunValueSets[0][langIndex(w.snap.lang)]
	return [5]string{
		lang,
		firstRunValueSets[1][autonomyIndex(w.snap.yolo, w.snap.fullYolo)],
		firstRunValueSets[2][boolIndex(w.snap.routingMode == "fixed")],
		browser,
		firstRunValueSets[4][timeoutIndex(w.snap.llmTimeout)],
	}
}

func langIndex(s string) int {
	switch strings.ToLower(s) {
	case "":
		return 0
	case "chinese", "中文":
		return 1
	default:
		return 2
	}
}

func autonomyIndex(yolo, fullYolo bool) int {
	switch {
	case fullYolo:
		return 2
	case yolo:
		return 1
	default:
		return 0
	}
}

func boolIndex(b bool) int {
	if b {
		return 1
	}
	return 0
}

// browserIndex 把"段里没写过"当 enabled=true（DefaultBrowserConfig 的缺省）。
func browserIndex(p *bool) int {
	if p == nil {
		return 0
	}
	return boolIndex(!*p)
}

func timeoutIndex(d time.Duration) int {
	best, bestDiff := 1, time.Hour
	for i, s := range firstRunValueSets[4] {
		v, err := time.ParseDuration(s)
		if err != nil {
			continue
		}
		diff := d - v
		if diff < 0 {
			diff = -diff
		}
		if diff < bestDiff {
			best, bestDiff = i, diff
		}
	}
	return best
}

func (w *setupWizard) firstRunDuration() time.Duration {
	d, err := time.ParseDuration(firstRunValueSets[4][w.firstRunIdx[4]])
	if err != nil {
		return config.DefaultLLMCallTimeout
	}
	return d
}

func (w *setupWizard) handleFirstRunKey(key string) (tea.Model, tea.Cmd) {
	last := len(firstRunLabels) - 1
	switch key {
	case "up", "k":
		w.cursor = (w.cursor - 1 + len(firstRunLabels)) % len(firstRunLabels)
	case "down", "j":
		w.cursor = (w.cursor + 1) % len(firstRunLabels)
	case "left", "h":
		w.cycleField(-1)
	case "right", "l", "space", "enter":
		if key == "enter" && w.cursor == last {
			return w.commitFirstRun()
		}
		w.cycleField(1)
	case "c":
		return w.commitFirstRun()
	}
	return w, nil
}

func (w *setupWizard) cycleField(delta int) {
	set := firstRunValueSets[w.cursor]
	if len(set) == 0 {
		return
	}
	w.firstRunIdx[w.cursor] = (w.firstRunIdx[w.cursor] + delta + len(set)) % len(set)
}

func (w *setupWizard) commitFirstRun() (tea.Model, tea.Cmd) {
	w.dropOpsOfKind("firstrun")
	w.ops = append(w.ops, pendingOp{
		kind:     "firstrun",
		firstRun: w.firstRunDraft(),
		note:     "write first-run choices",
	})
	w.step = stepSummary
	w.summaryTop = 0
	return w, nil
}

// firstRunDraft 把 5 行选择还原成写盘用的结构。UseProvider 留空：默认档是上一屏单独一条 op 干的事。
func (w *setupWizard) firstRunDraft() config.FirstRunDraft {
	d := config.FirstRunDraft{
		RoutingMode:    firstRunValueSets[2][w.firstRunIdx[2]],
		LLMTimeout:     w.firstRunDuration(),
		BrowserEnabled: w.firstRunIdx[3] == 0,
	}
	if i := w.firstRunIdx[0]; i != 0 {
		d.Lang = firstRunValueSets[0][i]
	}
	switch w.firstRunIdx[1] {
	case 1:
		d.YoloMode = true
	case 2:
		d.YoloMode = true
		d.FullYoloMode = true
	}
	return d
}
