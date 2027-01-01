package tui

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"yagent/internal/config"
	"yagent/internal/messaging"
	"yagent/internal/models"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func pressKey(r rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: r, Text: string(r)}
}

func pressSpecial(code rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: code} }

func pressCtrl(r rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: r, Mod: tea.ModCtrl}
}

func pressF2() tea.KeyPressMsg { return tea.KeyPressMsg{Code: tea.KeyF2} }

func setupConfigWith(t *testing.T, mutate func(string) string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if _, err := config.EnsureConfigExists(path); err != nil {
		t.Fatalf("EnsureConfigExists: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	body := string(data)
	if mutate != nil {
		body = mutate(body)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	return path
}

func newWizardAt(t *testing.T, path string) *setupWizard {
	t.Helper()
	w := newSetupWizard(path, config.SetupPlaceholderKey, "provider \"aliyun\" still has api_key = \"your-key\"")
	w.width, w.height = 100, 40
	w.Init()
	return w
}

func typeText(t *testing.T, w *setupWizard, s string) {
	t.Helper()
	for _, r := range s {
		w.Update(pressKey(r))
	}
}

func tabToNext(t *testing.T, w *setupWizard) {
	t.Helper()
	w.Update(pressSpecial(tea.KeyTab))
}

func enterKey(t *testing.T, w *setupWizard) {
	t.Helper()
	w.Update(pressSpecial(tea.KeyEnter))
}

func inputOf(w *setupWizard, key string) string {
	return w.inputAt(key).Value()
}

func fillRequired(t *testing.T, w *setupWizard, name, url, secret, model string) {
	t.Helper()
	typeText(t, w, name)
	tabToNext(t, w)
	typeText(t, w, url)
	tabToNext(t, w)
	typeText(t, w, secret)
	tabToNext(t, w)
	typeText(t, w, model)
}

func openForm(t *testing.T, w *setupWizard) {
	t.Helper()
	enterKey(t, w) // welcome → providers
	w.Update(pressKey('a'))
	if w.step != stepProviderForm {
		t.Fatalf("step = %v, want providerForm（errMsg=%q）", w.step, w.errMsg)
	}
}

func TestKeyHelpersMatchWizardVocabulary(t *testing.T) {
	cases := map[tea.KeyPressMsg]string{
		pressKey('a'):              "a",
		pressSpecial(tea.KeyEnter): "enter",
		pressSpecial(tea.KeyTab):   "tab",
		pressSpecial(tea.KeyDown):  "down",
		pressSpecial(tea.KeyF2):    "f2",
		pressCtrl('s'):             "ctrl+s",
	}
	for msg, want := range cases {
		if got := msg.String(); got != want {
			t.Errorf("按键字符串 = %q, want %q", got, want)
		}
	}
}

func TestWizardHappyPathWritesUsableConfig(t *testing.T) {
	path := setupConfigWith(t, nil)
	w := newWizardAt(t, path)

	openForm(t, w)
	fillRequired(t, w, "gateway", "https://gateway.example/v1", "sk-real-secret", "gpt-test")
	w.Update(pressCtrl('s'))
	if w.errMsg != "" {
		t.Fatalf("保存草稿报错: %q", w.errMsg)
	}
	if w.step != stepProviders {
		t.Fatalf("step = %v, want providers", w.step)
	}

	w.Update(pressKey('c'))
	if w.step != stepDefault {
		t.Fatalf("step = %v, want default", w.step)
	}
	w.Update(pressSpecial(tea.KeyDown))
	enterKey(t, w)
	if w.step != stepFirstRun {
		t.Fatalf("step = %v, want firstRun（errMsg=%q）", w.step, w.errMsg)
	}

	w.Update(pressSpecial(tea.KeyRight))
	w.Update(pressSpecial(tea.KeyRight))
	w.Update(pressKey('c'))
	if w.step != stepSummary {
		t.Fatalf("step = %v, want summary", w.step)
	}

	enterKey(t, w)
	if !w.Done() || !w.Saved() {
		t.Fatalf("Done=%v Saved=%v, want true/true（errMsg=%q）", w.Done(), w.Saved(), w.errMsg)
	}

	cfg, err := config.LoadFromFile(path)
	if err != nil {
		data, _ := os.ReadFile(path)
		t.Fatalf("引导写出的文件加载不了: %v\n---\n%s", err, data)
	}
	if cfg.Global.LLM.UseProvider != "gateway" {
		t.Errorf("use_provider = %q, want gateway", cfg.Global.LLM.UseProvider)
	}
	prov, ok := cfg.Global.LLM.Providers["gateway"]
	if !ok {
		t.Fatalf("gateway 块没写进去")
	}
	if prov.Model != "gpt-test" || prov.APIKey != "sk-real-secret" || prov.APIBaseURL != "https://gateway.example/v1" {
		t.Errorf("gateway 块内容不对: %+v", prov)
	}
	if cfg.Agent.SpeakLang != "English" {
		t.Errorf("lang = %q, want English", cfg.Agent.SpeakLang)
	}
	data, _ := os.ReadFile(path)
	for _, comment := range []string{
		"# Yagent configuration",
		"# Any OpenAI-compatible endpoint works",
		"# Autonomy: off | workspace | full.",
	} {
		if !strings.Contains(string(data), comment) {
			t.Errorf("模板注释 %q 被写回动作弄丢了：\n%s", comment, data)
		}
	}
}

func TestWizardDiscardsUntilSummary(t *testing.T) {
	path := setupConfigWith(t, nil)
	before, _ := os.ReadFile(path)
	w := newWizardAt(t, path)

	openForm(t, w)
	typeText(t, w, "ghost")
	w.Update(pressSpecial(tea.KeyEscape))

	if w.step != stepProviders {
		t.Fatalf("step = %v, want providers", w.step)
	}
	w.Update(pressKey('q'))

	if !w.Done() || w.Saved() {
		t.Fatalf("Done=%v Saved=%v, want true/false", w.Done(), w.Saved())
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Error("未落盘的引导改动了配置文件")
	}
}

func TestWizardRefusesToDeleteReferencedProvider(t *testing.T) {
	path := setupConfigWith(t, nil)
	w := newWizardAt(t, path)
	enterKey(t, w)

	rows := w.effectiveProviders()
	if rows[0].draft.Name != "aliyun" {
		t.Fatalf("夹具的第一行 = %q, want aliyun", rows[0].draft.Name)
	}
	w.Update(pressKey('d'))
	if !strings.Contains(w.errMsg, "still referenced by: llm.use_provider") {
		t.Errorf("errMsg = %q, want 点名引用位置", w.errMsg)
	}
	for _, op := range w.ops {
		if op.kind == "delete" && op.name == "aliyun" {
			t.Error("被拒绝的删除仍然排进了队列")
		}
	}
}

func TestWizardFormFieldFiltersNonDigits(t *testing.T) {
	path := setupConfigWith(t, nil)
	w := newWizardAt(t, path)
	openForm(t, w)

	w.Update(pressCtrl('o'))
	if got := len(w.visibleFormRows()); got != len(formRows) {
		t.Fatalf("展开后可见行 = %d, want %d", got, len(formRows))
	}
	maxIdx := formRowIndexByKey("max_tokens")
	if !formRows[maxIdx].numeric {
		t.Fatalf("夹具依赖 max_tokens 是数字字段，实际 %+v", formRows[maxIdx])
	}
	for w.fieldIdx != maxIdx {
		before := w.fieldIdx
		tabToNext(t, w)
		if w.fieldIdx == before {
			t.Fatal("tab 到不了 max_tokens 行 —— 可见行推导有错")
		}
	}
	typeText(t, w, "8k32")
	if got := inputOf(w, "max_tokens"); got != "832" {
		t.Errorf("max_tokens 输入框 = %q, want 过滤掉字母后的 \"832\"", got)
	}
}

func TestWizardBlocksRename(t *testing.T) {
	path := setupConfigWith(t, nil)
	w := newWizardAt(t, path)
	enterKey(t, w)
	w.Update(pressKey('e'))
	if w.editing != "aliyun" {
		t.Fatalf("editing = %q, want aliyun", w.editing)
	}
	typeText(t, w, "x")
	if got := inputOf(w, "name"); got != "aliyun" {
		t.Errorf("名称行被改成了 %q", got)
	}
}

func TestWizardOpensOnUnreadableConfig(t *testing.T) {
	path := setupConfigWith(t, func(s string) string {
		return "this is not valid toml = = =\n"
	})
	w := newSetupWizard(path, config.SetupBroken, "config validation failed: api_key must be specified")
	w.width, w.height = 100, 40

	if len(w.snap.providers) != 0 {
		t.Errorf("坏配置却解出了 %d 个 provider", len(w.snap.providers))
	}
	enterKey(t, w)
	if w.step != stepProviders {
		t.Fatalf("step = %v, want providers（errMsg=%q）", w.step, w.errMsg)
	}
	view := w.View().Content
	if !strings.Contains(view, "No provider yet") {
		t.Errorf("空列表屏没给出下一步指引：\n%s", view)
	}
}

func TestWizardMasksKeySources(t *testing.T) {
	env := config.ProviderDraft{Name: "a", APIKeyEnv: "DASHSCOPE_API_KEY"}
	if got := maskKey(env); got != "$DASHSCOPE_API_KEY" {
		t.Errorf("env 形态显示成 %q", got)
	}
	literal := config.ProviderDraft{Name: "b", APIKey: "sk-1234567890abcd"}
	if got := maskKey(literal); !strings.HasPrefix(got, "sk-") || strings.Contains(got, "1234567890ab") {
		t.Errorf("明文密钥没被遮起来: %q", got)
	}
	cases := []struct {
		d    config.ProviderDraft
		want string
	}{
		{config.ProviderDraft{Name: "c", APIKey: "your-key"}, "fix key"},
		{config.ProviderDraft{Name: "d"}, "no key"},
		{config.ProviderDraft{Name: "e", APIKey: "sk-real"}, ""},
		{config.ProviderDraft{Name: "f", APIKeyEnv: "X"}, ""},
	}
	for _, tc := range cases {
		if got := providerIssue(tc.d); got != tc.want {
			t.Errorf("providerIssue(%+v) = %q, want %q", tc.d, got, tc.want)
		}
	}
}

func TestWizardFirstRunDraftMapping(t *testing.T) {
	path := setupConfigWith(t, nil)
	w := newWizardAt(t, path)
	w.step = stepFirstRun

	d := w.firstRunDraft()
	if d.Lang != "" || d.YoloMode || d.FullYoloMode {
		t.Errorf("默认首选项 = %+v, want 语言不注入 + 不自动放行", d)
	}
	if d.RoutingMode != "auto" || !d.BrowserEnabled || d.LLMTimeout != 10*time.Minute {
		t.Errorf("默认首选项 = %+v, want auto / enabled / 10m", d)
	}

	w.cursor = 1
	w.cycleField(1)
	if d := w.firstRunDraft(); !d.YoloMode || d.FullYoloMode {
		t.Errorf("autonomy 第二档 = %+v, want 只开 yolo", d)
	}
	w.cycleField(1)
	if d := w.firstRunDraft(); !d.YoloMode || !d.FullYoloMode {
		t.Errorf("autonomy 第三档 = %+v, want full yolo", d)
	}

	w.cursor = 3
	w.cycleField(1)
	if d := w.firstRunDraft(); d.BrowserEnabled {
		t.Errorf("browser 行切换后仍为 enabled: %+v", d)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func TestWizardRailCompletionComesFromLedger(t *testing.T) {
	path := setupConfigWith(t, nil)
	w := newWizardAt(t, path)

	if !w.stageDone(0) || !w.stageDone(1) {
		t.Errorf("welcome 屏上账本已有 provider 与默认档，轨道却显示未完成：[0]=%v [1]=%v",
			w.stageDone(0), w.stageDone(1))
	}

	enterKey(t, w)
	if !w.stageDone(0) {
		t.Error("文件里已有 provider，轨道的 PROVIDER 段却显示未完成")
	}
	broken := setupConfigWith(t, func(string) string { return "use_provider = \"x\"\n" })
	w0 := newWizardAt(t, broken)
	enterKey(t, w0)
	if len(w0.effectiveProviders()) != 0 {
		t.Fatalf("夹具本该没有 provider，实际 %d 家", len(w0.effectiveProviders()))
	}
	if w0.stageDone(0) {
		t.Error("零 provider 却显示 PROVIDER 段完成 —— 判据又变回游标了")
	}

	w.Update(pressKey('s'))
	if w.currentDefault() != "aliyun" {
		t.Fatalf("currentDefault = %q, want aliyun", w.currentDefault())
	}
	if w.step != stepProviders || w.stage() != 0 {
		t.Errorf("s 不该换屏：step=%v stage=%d", w.step, w.stage())
	}
	if !w.stageDone(1) {
		t.Error("默认档已排队，DEFAULT 段却仍显示未完成")
	}

	w2 := newWizardAt(t, path)
	enterKey(t, w2)
	w2.ops = append(w2.ops, pendingOp{kind: "default", name: "gone"})
	if w2.stageDone(1) {
		t.Error("默认档指向一个不存在的 provider，DEFAULT 段仍显示完成")
	}
}

func TestWizardHiddenFieldsNeverHoldFocus(t *testing.T) {
	path := setupConfigWith(t, nil)
	w := newWizardAt(t, path)
	openForm(t, w)

	visible := map[int]bool{}
	for _, i := range w.visibleFormRows() {
		visible[i] = true
	}
	if got := len(visible); got != 4 {
		t.Fatalf("折叠态可见行 = %d, want 4", got)
	}
	for i := 0; i < len(formRows)*3; i++ {
		tabToNext(t, w)
		if !visible[w.fieldIdx] {
			t.Fatalf("折叠态把焦点移到了隐藏行 %d（可见集合 %v）", w.fieldIdx, visible)
		}
	}

	w.Update(pressCtrl('o'))
	maxIdx := formRowIndexByKey("max_tokens")
	for w.fieldIdx != maxIdx {
		before := w.fieldIdx
		tabToNext(t, w)
		if w.fieldIdx == before {
			t.Fatal("展开后到不了 max_tokens 行")
		}
	}
	w.Update(pressCtrl('o'))
	if w.fieldIdx == maxIdx {
		t.Error("折叠后焦点还停在被隐藏的行上")
	}
	if !w.rowIsVisible(w.fieldIdx) {
		t.Errorf("折叠后焦点落在不可见行 %d", w.fieldIdx)
	}
}

func TestWizardRequiredGroupMatchesValidator(t *testing.T) {
	path := setupConfigWith(t, nil)
	w := newWizardAt(t, path)
	openForm(t, w)
	fillRequired(t, w, "gateway", "https://gateway.example/v1", "sk-real", "gpt-test")

	save := func() {
		w.step = stepProviderForm
		w.Update(pressCtrl('s'))
	}
	save()
	if w.errMsg != "" {
		t.Fatalf("必填全填却被拒: %q", w.errMsg)
	}
	d, ok := w.pendingFor("gateway")
	if !ok {
		t.Fatal("没有排出 gateway 这条写操作")
	}
	other := filepath.Join(t.TempDir(), "c.toml")
	if err := os.WriteFile(other, []byte("[llm]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteProvider(other, d); err != nil {
		t.Errorf("表单认为填完了，config.WriteProvider 却拒收: %v", err)
	}

	full := map[string]string{
		"name": "gateway", "api_base_url": "https://gateway.example/v1",
		"api_key": "sk-real", "model": "gpt-test",
	}
	for _, key := range []string{"name", "api_base_url", "api_key", "model"} {
		w.setField(formRowIndexByKey(key))
		w.inputs[w.fieldIdx].SetValue("")
		save()
		if w.errMsg == "" {
			t.Errorf("%s 清空后表单没有报错 —— 必填区少了一格", key)
		}
		w.setField(formRowIndexByKey(key))
		w.inputs[w.fieldIdx].SetValue(full[key])
		save()
		if w.errMsg != "" {
			t.Fatalf("填回 %s 后仍被拒: %q", key, w.errMsg)
		}
	}
}

func TestWizardEnterSavesAtEachGroupEnd(t *testing.T) {
	for _, open := range []bool{false, true} {
		path := setupConfigWith(t, nil)
		w := newWizardAt(t, path)
		openForm(t, w)
		if open {
			w.Update(pressCtrl('o'))
		}
		fillRequired(t, w, "gateway", "https://gateway.example/v1", "sk-real", "gpt-test")

		if open {
			for w.fieldIdx != w.lastVisibleRow() {
				tabToNext(t, w)
			}
			if got := formRows[w.fieldIdx].key; got != "context_window" {
				t.Fatalf("展开态末格 = %q, want context_window", got)
			}
		} else if got := formRows[w.fieldIdx].key; got != "model" {
			t.Fatalf("折叠态末格 = %q, want model", got)
		}
		enterKey(t, w)
		if w.step != stepProviders || w.errMsg != "" {
			t.Errorf("open=%v 末格 enter 没存下草稿：step=%v errMsg=%q", open, w.step, w.errMsg)
		}
		if _, ok := w.pendingFor("gateway"); !ok {
			t.Errorf("open=%v 时队列里没有 gateway", open)
		}
	}
}

func TestWizardPresetsOnlyFillEmptyFields(t *testing.T) {
	path := setupConfigWith(t, nil)
	w := newWizardAt(t, path)
	openForm(t, w)

	w.Update(pressCtrl('p'))
	if !w.presetOpen {
		t.Fatal("p 没打开预设选择")
	}
	w.Update(pressSpecial(tea.KeyEnter))
	if w.presetOpen {
		t.Error("enter 应用预设后预设列表还开着")
	}
	if inputOf(w, "api_base_url") == "" || inputOf(w, "model") == "" {
		t.Errorf("空字段没被预设填上: url=%q model=%q", inputOf(w, "api_base_url"), inputOf(w, "model"))
	}
	if inputOf(w, "name") != "" || inputOf(w, "api_key") != "" {
		t.Error("预设填了它不该碰的行（name / key）")
	}

	w.setInputValue("api_base_url", "https://mine.example/v1")
	w.Update(pressCtrl('p'))
	w.Update(pressKey('2'))

	if got := inputOf(w, "api_base_url"); got != "https://mine.example/v1" {
		t.Errorf("预设覆盖了手输的 base_url: %q", got)
	}
	w.Update(pressCtrl('p'))
	w.Update(pressKey('z'))
	if w.presetOpen {
		t.Error("预设子模式没被非列表键关掉")
	}
}

func TestWizardCatalogPrefillDoesNotOverwriteTypedValue(t *testing.T) {
	const modelID = "qwen3-coder-plus"
	loadTestCatalog(t, `{"dashscope/qwen3-coder-plus": {"limit": {"context": 1000000}}}`)
	cw := models.ContextWindow(modelID)
	if cw <= 0 {
		t.Fatalf("夹具模型 %q 不在目录里，这条测试没有被测分支", modelID)
	}

	path := setupConfigWith(t, nil)
	w := newWizardAt(t, path)
	openForm(t, w)
	fillRequired(t, w, "gateway", "https://gateway.example/v1", "sk-real", modelID)

	if got := inputOf(w, "context_window"); got != strconv.Itoa(cw) {
		t.Errorf("context_window = %q, want 目录值 %d", got, cw)
	}
	if w.ctxAutoValue != cw {
		t.Errorf("ctxAutoValue = %d, want %d（否则下一次回填会覆盖用户输入）", w.ctxAutoValue, cw)
	}

	w.Update(pressCtrl('o'))
	ctxIdx := formRowIndexByKey("context_window")
	for w.fieldIdx != ctxIdx {
		before := w.fieldIdx
		tabToNext(t, w)
		if w.fieldIdx == before {
			t.Fatal("到不了 context_window 行")
		}
	}
	w.inputs[ctxIdx].SetValue("")
	typeText(t, w, "123")
	w.setField(formRowIndexByKey("model"))
	typeText(t, w, " ")

	if got := inputOf(w, "context_window"); got != "123" {
		t.Errorf("手输的 context_window 被目录覆盖了: 期望 \"123\"，实际 %q", got)
	}
}

func TestWizardKeySourceToggle(t *testing.T) {
	path := setupConfigWith(t, nil)
	w := newWizardAt(t, path)
	openForm(t, w)
	typeText(t, w, "gateway")
	tabToNext(t, w)
	typeText(t, w, "https://gateway.example/v1")
	tabToNext(t, w)
	if got := formRows[w.fieldIdx].key; got != "api_key" {
		t.Fatalf("第三格应是 api_key，实际 %q", got)
	}
	if got := w.rowLabel(w.fieldIdx); got != "api_key" {
		t.Errorf("行标签 = %q, want api_key", got)
	}

	typeText(t, w, "sk-real-secret")
	w.Update(pressF2())
	if w.keyMode != keyFromEnv {
		t.Fatal("f2 没切到 env 模式")
	}
	if got := w.rowLabel(w.fieldIdx); got != "api_key_env" {
		t.Errorf("行标签 = %q, want api_key_env", got)
	}
	if inputOf(w, "api_key") != "" {
		t.Errorf("切到 env 后还留着明文串: %q", inputOf(w, "api_key"))
	}
	if w.note == "" {
		t.Error("清空了用户输入却没说明")
	}
	typeText(t, w, "GATEWAY_KEY")
	if d := w.collectDraft(); d.APIKey != "" || d.APIKeyEnv != "GATEWAY_KEY" {
		t.Errorf("collectDraft = %+v, want 只有 api_key_env", d)
	}

	w.Update(pressF2())
	if d := w.collectDraft(); d.APIKey != "GATEWAY_KEY" || d.APIKeyEnv != "" {
		t.Errorf("切回明文后 draft = %+v", d)
	}
}

func TestWizardSummaryLinesCarryTheirNote(t *testing.T) {
	path := setupConfigWith(t, nil)
	w := newWizardAt(t, path)
	openForm(t, w)
	fillRequired(t, w, "gateway", "https://gateway.example/v1", "sk-real", "gpt-test")
	w.Update(pressCtrl('s'))
	w.Update(pressKey('c'))
	w.Update(pressSpecial(tea.KeyDown))
	enterKey(t, w)
	w.Update(pressKey('c'))

	w.Update(pressKey('c'))

	if w.step != stepSummary {
		t.Fatalf("step = %v, want summary", w.step)
	}
	if len(w.ops) == 0 {
		t.Fatal("夹具没排出任何 op")
	}

	c := setupPaletteColors()
	var rendered strings.Builder
	for _, l := range w.summaryLines(c) {
		rendered.WriteString(l.render(c, cardInner(90)) + "\n")
	}
	for _, op := range w.ops {
		if !strings.Contains(rendered.String(), op.note) {
			t.Errorf("摘要里没有 %q 这条 note:\n%s", op.note, rendered.String())
		}
	}
	if n := strings.Count(rendered.String(), "write first-run choices"); n != 1 {
		t.Errorf("firstrun 的 note 出现 %d 次, want 1:\n%s", n, rendered.String())
	}
}

func TestWizardSummaryTellsUnsetLangStays(t *testing.T) {
	path := setupConfigWith(t, func(s string) string {
		return s + "\n[agent]\nlang = \"Chinese\"\n"
	})
	w := newWizardAt(t, path)
	if w.snap.lang != "Chinese" {
		t.Fatalf("夹具没造出 lang=Chinese：snap.lang = %q", w.snap.lang)
	}
	w.step = stepFirstRun
	w.cursor = 0
	w.cycleField(-1)

	d := w.firstRunDraft()
	if d.Lang != "" {
		t.Fatalf("夹具应造出 Lang=\"\"，实际 %q", d.Lang)
	}
	w.ops = append(w.ops, pendingOp{kind: "firstrun", firstRun: d, note: "write first-run choices"})

	var joined string
	for _, l := range w.summaryLines(setupPaletteColors()) {
		joined += l.what + " " + l.detail + "\n"
	}
	if !strings.Contains(joined, "stays") || !strings.Contains(joined, "Chinese") {
		t.Errorf("lang 空值被显示成了一次改写:\n%s", joined)
	}
	if strings.Contains(joined, "Chinese → (no instruction)") {
		t.Error("摘要承诺了一次不会发生的改写")
	}
}

func TestWizardRenderWidthMatrix(t *testing.T) {
	widths := []int{40, 50, 60, 72, 80, 100, 120, 160, 200, 240}
	heights := []int{18, 24, 40}
	steps := []setupStep{stepWelcome, stepProviders, stepProviderForm, stepProbe, stepDefault, stepFirstRun, stepSummary}

	for _, width := range widths {
		for _, height := range heights {
			for _, step := range steps {
				for _, subMode := range []string{"", "optional", "preset"} {
					if step != stepProviderForm && subMode != "" {
						continue
					}
					path := setupConfigWith(t, nil)
					w := newWizardAt(t, path)
					w.width, w.height = width, height
					w.step = step
					w.errMsg = "a fairly long validation message that must not push the frame past the terminal edge: " +
						strings.Repeat("detail ", 12)
					w.note = "wrote 3 change(s)"
					w.probeErr = "HTTP 401: invalid api key " + strings.Repeat("x", 120)
					for i := 0; i < 8; i++ {
						w.ops = append(w.ops, pendingOp{kind: "default", name: "p" + strconv.Itoa(i),
							note: `use_provider = "p` + strconv.Itoa(i) + `"`})
					}
					if step == stepProviderForm {
						w.optionalOpen = subMode == "optional"
						w.presetOpen = subMode == "preset"
					}
					if _, cmd := w.Update(tea.WindowSizeMsg{Width: width, Height: height}); cmd != nil {
						t.Fatalf("width=%d height=%d step=%v: WindowSizeMsg 不该产出 cmd", width, height, step)
					}
					view := w.View().Content
					lines := strings.Split(view, "\n")
					if len(lines) > height {
						t.Fatalf("width=%d height=%d step=%v/%s 溢出高度：%d 行 > %d",
							width, height, step, subMode, len(lines), height)
					}
					for i, line := range lines {
						if lw := lipgloss.Width(line); lw > width {
							t.Fatalf("width=%d height=%d step=%v/%s 第 %d 行越界（%d 列）: %q",
								width, height, step, subMode, i, lw, line)
						}
					}
				}
			}
		}
	}
}

func TestWizardNarrowTerminal(t *testing.T) {
	path := setupConfigWith(t, nil)
	for _, tc := range [][2]int{{20, 40}, {100, 6}} {
		w := newWizardAt(t, path)
		w.width, w.height = tc[0], tc[1]
		view := w.View().Content
		if !strings.Contains(view, "yagent setup: needs at least") {
			t.Errorf("尺寸 %dx%d 没给出人话提示: %q", tc[0], tc[1], view)
		}
		if strings.Contains(view, "╭") {
			t.Errorf("尺寸 %dx%d 还是画了个破碎的面板", tc[0], tc[1])
		}
	}
}

func TestWizardHintsAreNotDecoration(t *testing.T) {
	cases := []struct {
		step setupStep
		prep func(t *testing.T, w *setupWizard)
	}{
		{stepWelcome, func(t *testing.T, w *setupWizard) {}},
		{stepProviders, func(t *testing.T, w *setupWizard) {}},
		{stepProviderForm, func(t *testing.T, w *setupWizard) {}},
		{stepProbe, func(t *testing.T, w *setupWizard) {
			w.probeText = "ok"
			w.probeLatency = 12 * time.Millisecond
			w.probeTarget = "https://api.example.com/v1"
			w.probeModel = "some-model"
		}},
		{stepDefault, func(t *testing.T, w *setupWizard) {}},
		{stepFirstRun, func(t *testing.T, w *setupWizard) {}},
		{stepSummary, func(t *testing.T, w *setupWizard) {
			w.ops = append(w.ops, pendingOp{kind: "default", name: "aliyun", note: `use_provider = "aliyun"`})
			w.ops = append(w.ops, pendingOp{kind: "write",
				provider: config.ProviderDraft{Name: "broken"}, note: "write [llm.providers.broken]"})
		}},
	}

	for _, tc := range cases {
		path := setupConfigWith(t, nil)
		hint := func() string {
			w := newWizardAt(t, path)
			w.step = tc.step
			tc.prep(t, w)
			return w.hints()
		}()
		for _, key := range hintKeys(hint) {
			w := newWizardAt(t, path)
			w.step = tc.step
			tc.prep(t, w)
			before := wizardState(w)

			msg, ok := keyToMsg(key)
			if !ok {
				t.Errorf("%v: 提示里的键 %q 造不出按键消息", tc.step, key)
				continue
			}
			w.Update(msg)
			if wizardState(w) == before {
				t.Errorf("%v: 底栏写着 %q，按下却什么都没改（键帽成了装饰）", tc.step, key)
			}
		}
	}
}

func hintKeys(hints string) []string {
	var out []string
	for _, item := range strings.Split(hints, " · ") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		key, _, _ := strings.Cut(item, " ")
		if strings.ContainsAny(key, "/-") {
			continue
		}
		out = append(out, key)
	}
	return out
}

func keyToMsg(key string) (tea.Msg, bool) {
	switch key {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}, true
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}, true
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}, true
	case "f2":
		return pressF2(), true
	}
	if letter, ok := strings.CutPrefix(key, "ctrl+"); ok && len(letter) == 1 {
		return pressCtrl(rune(letter[0])), true
	}
	if len(key) == 1 {
		return pressKey(rune(key[0])), true
	}
	return nil, false
}

func loadTestCatalog(t *testing.T, content string) {
	t.Helper()
	fsys := fstest.MapFS{models.CatalogPath: &fstest.MapFile{Data: []byte(content)}}
	if err := models.Load(fsys); err != nil {
		t.Fatalf("models.Load() error = %v", err)
	}
	t.Cleanup(func() { _ = models.Load(fstest.MapFS{models.CatalogPath: &fstest.MapFile{Data: []byte("{}")}}) })
}

func wizardState(w *setupWizard) string {
	var b strings.Builder
	b.WriteString(strconv.Itoa(int(w.step)))
	b.WriteString(strconv.FormatBool(w.done))
	b.WriteString(strconv.FormatBool(w.saved))
	b.WriteString(strconv.FormatBool(w.probing))
	b.WriteString(strconv.FormatBool(w.presetOpen))
	b.WriteString(strconv.FormatBool(w.optionalOpen))
	b.WriteString(w.errMsg + "|" + w.note + "|" + w.probeErr + "|" + w.probeText)
	b.WriteString(strconv.Itoa(w.cursor) + strconv.Itoa(w.fieldIdx) + strconv.Itoa(w.keyMode))
	b.WriteString(strconv.Itoa(w.summaryTop) + strconv.Itoa(len(w.ops)))
	for _, op := range w.ops {
		b.WriteString(op.kind + op.name)
	}
	for _, in := range w.inputs {
		b.WriteString(in.Value())
	}
	return b.String()
}

func TestProbeSpinnerTicksWhileProbing(t *testing.T) {
	path := setupConfigWith(t, nil)
	w := newWizardAt(t, path)
	enterKey(t, w)
	rows := w.effectiveProviders()

	w.step = stepProbe
	if cmd := w.startProbeCmd(config.ProviderDraft{}); cmd != nil {
		t.Error("校验失败却产出了 cmd —— 这一屏没有往返可等")
	}
	if w.probing {
		t.Fatal("校验失败的探测仍被标成进行中")
	}

	cmd := w.startProbeCmd(rows[0].draft)
	if cmd == nil {
		t.Fatal("startProbeCmd 没产出 cmd（探测请求或 tick 断了）")
	}
	if !w.probing {
		t.Fatal("probing 没被置真")
	}
	_, tickCmd := w.Update(probeTickMsg{})
	if tickCmd == nil {
		t.Error("探测中的 tick 没有续上 —— 界面会停在同一帧")
	}
	frame := w.spinFrame
	if frame == 0 {
		t.Error("一个 tick 都没推进")
	}
	w.Update(probeResultMsg{text: "ok", latency: 12 * time.Millisecond})
	if w.probing {
		t.Fatal("结果已到，probing 还是 true")
	}
	if _, cmd := w.Update(probeTickMsg{}); cmd != nil {
		t.Error("探测结束后还在发 tick —— spinner 空转")
	}
	if w.spinFrame != frame {
		t.Errorf("结束后的 tick 仍在推进帧号（%d → %d）", frame, w.spinFrame)
	}
}

func TestProbeAdviceOnlyForKnownFailures(t *testing.T) {
	cases := []struct {
		errText string
		want    string
	}{
		{"HTTP 401 Unauthorized: invalid api key", "key"},
		{"HTTP 404: Not Found", "base_url"},
		{"context deadline exceeded", "time"},
		{"dial tcp: lookup api.x: no such host", "host"},
	}
	for _, tc := range cases {
		if got := probeAdvice(tc.errText); !strings.Contains(got, tc.want) {
			t.Errorf("probeAdvice(%q) = %q, 期望包含 %q", tc.errText, got, tc.want)
		}
	}
	if got := probeAdvice("something unprecedented happened"); got != "" {
		t.Errorf("认不出来的错误给出了建议: %q", got)
	}

	path := setupConfigWith(t, nil)
	w := newWizardAt(t, path)
	w.step = stepProbe
	w.probeErr = "HTTP 401: invalid api key"
	if view := w.View().Content; !strings.Contains(view, "HTTP 401: invalid api key") {
		t.Errorf("探测失败原文被改写了:\n%s", view)
	}
	if got := probeHost("https://api.example.com/v1?token=secret123"); got != "api.example.com" {
		t.Errorf("probeHost = %q, want api.example.com", got)
	}
}

func TestSetupRefusedWhileTaskRunning(t *testing.T) {
	m := newTestModel()
	m.taskRunning = true
	if cmd := m.enterSetupMode(); cmd != nil {
		t.Error("任务运行中 enterSetupMode 应当直接拒绝")
	}
	if m.setupActive {
		t.Error("被拒绝的 /setup 仍然进入了向导模式")
	}
}

func TestSetupModePassesTaskCompleteThrough(t *testing.T) {
	m := chromeTestModel(t, 100, 30)
	path := setupConfigWith(t, nil)
	w := newWizardAt(t, path)
	m.wizard = w
	m.setupActive = true
	m.taskRunning = true

	_, _ = m.Update(taskCompleteMsg{})
	if m.taskRunning {
		t.Fatal("向导吞掉了 taskCompleteMsg，taskRunning 没被清零")
	}
	if !m.setupActive {
		t.Error("一条完成消息把向导关了：它应当只负责清零，不改变键盘所有权")
	}
}

func cmdPtr(c tea.Cmd) uintptr {
	if c == nil {
		return 0
	}
	return reflect.ValueOf(c).Pointer()
}

func TestStandaloneWizardQuitsTheProgram(t *testing.T) {
	path := setupConfigWith(t, nil)

	for _, tc := range []struct {
		name string
		msg  tea.KeyPressMsg
	}{
		{"q", pressKey('q')},
		{"ctrl+c", pressCtrl('c')},
		{"esc", pressSpecial(tea.KeyEscape)},
	} {
		w := newWizardAt(t, path)
		w.standalone = true
		_, cmd := w.Update(tc.msg)
		if cmd == nil {
			t.Fatalf("%s: 独立向导没产出 cmd —— 程序不会退出", tc.name)
		}
		if cmdPtr(cmd) != cmdPtr(tea.Quit) {
			t.Errorf("%s: 独立向导产出的不是 tea.Quit（%v）", tc.name, cmdPtr(cmd))
		}
		if !w.Done() {
			t.Errorf("%s: 没置 done，RunSetup 的 saved 判定拿不到终态", tc.name)
		}
	}

	w := newWizardAt(t, path)
	w.standalone = true
	openForm(t, w)
	fillRequired(t, w, "gateway", "https://gateway.example/v1", "sk-real", "gpt-test")
	w.Update(pressCtrl('s'))
	w.Update(pressKey('c'))
	enterKey(t, w)
	w.Update(pressKey('c'))

	w.Update(pressKey('c'))

	_, cmd := w.Update(pressSpecial(tea.KeyEnter))
	if cmdPtr(cmd) != cmdPtr(tea.Quit) {
		t.Errorf("落盘后没产出 tea.Quit —— 摘要屏会卡住进程: %v", cmdPtr(cmd))
	}
	if !w.Saved() {
		t.Error("夹具这条路本该已落盘")
	}
}

func TestEmbeddedWizardNeverQuitsTheHost(t *testing.T) {
	path := setupConfigWith(t, nil)
	m := newTestModel()
	if m.eventCh == nil {
		m.eventCh = make(chan *messaging.MessageEvent, 1)
	}
	w := newWizardAt(t, path)
	m.wizard = w
	m.setupActive = true

	_, cmd := m.Update(pressKey('q'))
	if cmd != nil && cmdPtr(cmd) == cmdPtr(tea.Quit) {
		t.Fatal("嵌入式向导把 q 翻成了 tea.Quit —— 那会退掉整个 yagent")
	}
	if m.setupActive {
		t.Error("向导结束后还占着键盘")
	}
}

func TestWizardWelcomeAcceptsAdd(t *testing.T) {
	path := setupConfigWith(t, nil)
	w := newWizardAt(t, path)
	if !strings.Contains(w.hints(), "a add provider") {
		t.Errorf("欢迎屏没把 a 列进底栏: %q", w.hints())
	}
	w.Update(pressKey('a'))
	if w.step != stepProviderForm {
		t.Errorf("welcome 上按 a 之后 step = %v, want providerForm", w.step)
	}
	if w.editing != "" {
		t.Errorf("从欢迎屏直接加的那条应是新块，editing = %q", w.editing)
	}
}

func TestRunSetupProgramActuallyExits(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
	}{
		{"q", "q"},
		{"ctrl+c", "\x03"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := setupConfigWith(t, nil)
			w := newSetupWizard(path, config.SetupPlaceholderKey, "")
			w.standalone = true
			w.width, w.height = 80, 24

			p := tea.NewProgram(w,
				tea.WithInput(strings.NewReader(tc.input)),
				tea.WithOutput(io.Discard),
				tea.WithoutRenderer())
			type result struct {
				model tea.Model
				err   error
			}
			done := make(chan result, 1)
			go func() {
				m, err := p.Run()
				done <- result{m, err}
			}()
			select {
			case res := <-done:
				if res.err != nil {
					t.Fatalf("Run 报错: %v", res.err)
				}
				final, ok := res.model.(*setupWizard)
				if !ok {
					t.Fatalf("终态不是向导: %T", res.model)
				}
				if !final.Done() {
					t.Errorf("%s 之后程序退出了，但 done 仍是 false", tc.name)
				}
				if final.Saved() {
					t.Errorf("%s 不该落盘", tc.name)
				}
			case <-time.After(5 * time.Second):
				p.Kill()
				t.Fatalf("按 %s 之后程序没退出（这就是用户报的洞）", tc.name)
			}
		})
	}
}

func TestSetupExitReArmsEventListener(t *testing.T) {
	m := newTestModel()
	if m.eventCh == nil {
		m.eventCh = make(chan *messaging.MessageEvent, 1)
	}
	path := setupConfigWith(t, nil)
	w := newWizardAt(t, path)
	m.wizard = w
	m.setupActive = true
	w.done = true

	_, cmd := m.Update(pressKey('q'))
	if cmd == nil {
		t.Fatal("退出向导时没有产出 cmd —— 事件流会永久断掉")
	}
	if m.setupActive {
		t.Error("向导结束后还占着键盘")
	}
}
