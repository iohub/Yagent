package tui

import (
	"strings"
	"testing"

	"yagent/internal/config"
	"yagent/internal/plasma"
	"yagent/internal/tui/components"
)

//

func isolatePlasmaHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	store := config.PlasmaStoreDir()
	if !strings.HasPrefix(store, home) {
		t.Fatalf("store 根 %q 不在临时 HOME（%s）下，用例会写到真实目录", store, home)
	}
	return store
}

func seedPlasmaAgent(t *testing.T, name string, grade plasma.Grade, runs int, diags []plasma.Diagnostic) string {
	t.Helper()
	store := plasma.NewStore(config.PlasmaStoreDir())
	b := &plasma.Bundle{SchemaVersion: plasma.SchemaVersion, Name: name}
	report := &plasma.Report{
		Grade:       grade,
		Diagnostics: diags,
		Outcomes: plasma.Outcomes{
			{FixtureID: "structural.exit", Passed: true, Steps: 2},
			{FixtureID: "structural.step_budget", Passed: false, Steps: 9, Reason: "步数预算未生效"},
		},
	}
	hash, err := store.Put(b, report)
	if err != nil {
		t.Fatalf("Put(%s): %v", name, err)
	}
	for i := 0; i < runs; i++ {
		if err := store.RecordRun(name, hash, true); err != nil {
			t.Fatalf("RecordRun: %v", err)
		}
	}
	return hash
}

func topTextPanel(t *testing.T, m *model, id string) *components.TextPanel {
	t.Helper()
	if m.dialogStack.Len() != 1 {
		t.Fatalf("面板层数 = %d, want 1", m.dialogStack.Len())
	}
	top := m.dialogStack.Top()
	if top.ID() != id {
		t.Fatalf("栈顶面板 = %q, want %q", top.ID(), id)
	}
	panel, ok := top.(*components.TextPanel)
	if !ok {
		t.Fatalf("栈顶不是文本面板：%T", top)
	}
	return panel
}

func panelContains(lines []string, want string) bool {
	for _, line := range lines {
		if strings.Contains(line, want) {
			return true
		}
	}
	return false
}

func TestPlasmaCommandListEmptyStore(t *testing.T) {
	isolatePlasmaHome(t)
	m := chromeTestModel(t, 120, 40)

	m.processCommand("/plasma list")

	panel := topTextPanel(t, m, plasmaPanelID)
	if !panelContains(panel.Lines(), "尚无 plasma agent") {
		t.Errorf("空 store 的面板 = %v，want 含「尚无 plasma agent」", panel.Lines())
	}
	if m.infoMsg != "" {
		t.Errorf("空 store 报了错：infoMsg = %q", m.infoMsg)
	}
}

func TestPlasmaCommandHelpAndUnknown(t *testing.T) {
	isolatePlasmaHome(t)
	pinLang(t, LangChinese)
	m := chromeTestModel(t, 120, 40)

	m.processCommand("/plasma")
	panel := topTextPanel(t, m, plasmaPanelID)
	for _, want := range []string{"/plasma list", "/plasma explain", "/plasma promote"} {
		if !panelContains(panel.Lines(), want) {
			t.Errorf("帮助里没有 %q：%v", want, panel.Lines())
		}
	}
	m.dialogStack.Pop()

	m.processCommand("/plasma bogus")
	if m.dialogStack.Len() != 0 {
		t.Error("未知子命令开了面板")
	}
	if !strings.Contains(m.infoMsg, "未知子命令") {
		t.Errorf("infoMsg = %q，want 可读提示", m.infoMsg)
	}

	m.processCommand("/plasma explain")
	if !strings.Contains(m.infoMsg, "用法") {
		t.Errorf("缺参数 infoMsg = %q，want 用法提示", m.infoMsg)
	}
}

func TestPlasmaCommandExplainShowsDiagnostics(t *testing.T) {
	isolatePlasmaHome(t)
	pinLang(t, LangChinese)
	seedPlasmaAgent(t, "auditor", plasma.GradeVerified, 2, []plasma.Diagnostic{{
		Code: plasma.CodeFixtureExit, Severity: plasma.SeverityError,
		Path: "fixtures.structural[0]", Message: "exit 契约违反", Note: "交付为空",
	}})
	m := chromeTestModel(t, 120, 40)

	m.processCommand("/plasma explain auditor")

	panel := topTextPanel(t, m, plasmaPanelID)
	lines := panel.Lines()
	if !panelContains(lines, plasma.CodeFixtureExit) {
		t.Errorf("面板里没有诊断码 %s：%v", plasma.CodeFixtureExit, lines)
	}
	if !panelContains(lines, "reason: 步数预算未生效") {
		t.Errorf("面板里没有失败夹具的原因：%v", lines)
	}
	if !panelContains(lines, "失败 1 条") {
		t.Errorf("面板里没有失败计数：%v", lines)
	}
}

func TestPlasmaCommandExplainWithoutReport(t *testing.T) {
	isolatePlasmaHome(t)
	pinLang(t, LangChinese)
	store := plasma.NewStore(config.PlasmaStoreDir())
	b := &plasma.Bundle{SchemaVersion: plasma.SchemaVersion, Name: "bare"}
	if _, err := store.Put(b, nil); err != nil {
		t.Fatalf("Put: %v", err)
	}
	m := chromeTestModel(t, 120, 40)

	m.processCommand("/plasma explain bare")

	if !panelContains(topTextPanel(t, m, plasmaPanelID).Lines(), "report.json: 无") {
		t.Error("缺 report.json 时没有如实说明")
	}
}

func TestPlasmaCommandPromoteRefusesWithoutRuns(t *testing.T) {
	isolatePlasmaHome(t)
	hash := seedPlasmaAgent(t, "coding", plasma.GradeVerified, 0, nil)
	m := chromeTestModel(t, 120, 40)

	m.processCommand("/plasma promote coding")

	line := ""
	for _, e := range m.logEntries {
		if strings.Contains(e.content, "未升档") {
			line = e.content
		}
	}
	if line == "" {
		t.Fatalf("没有留下未升档的账目：%+v", m.logEntries)
	}
	if !strings.Contains(line, "runs 不足") {
		t.Errorf("未升档的账目 = %q，want 含「runs 不足」", line)
	}
	_, meta, err := plasma.NewStore(config.PlasmaStoreDir()).Load("coding", hash)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if meta.Grade != plasma.GradeVerified {
		t.Errorf("被拒的 promote 改了 grade：%q", meta.Grade)
	}
	if current, _ := plasma.NewStore(config.PlasmaStoreDir()).Current("coding"); current != hash {
		t.Errorf("被拒的 promote 动了 index：%q, want %q", current, hash)
	}
}

func TestPlasmaCommandPromoteSucceeds(t *testing.T) {
	isolatePlasmaHome(t)
	seedPlasmaAgent(t, "coding", plasma.GradeVerified, 5, nil)
	m := chromeTestModel(t, 120, 40)

	m.processCommand("/plasma promote coding")

	_, meta, err := plasma.NewStore(config.PlasmaStoreDir()).Load("coding", func() string {
		h, _ := plasma.NewStore(config.PlasmaStoreDir()).Current("coding")
		return h
	}())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if meta.Grade != plasma.GradePromoted {
		t.Errorf("升档后 grade = %q, want promoted", meta.Grade)
	}
}

func TestPlasmaCommandDoesNotEatSearch(t *testing.T) {
	isolatePlasmaHome(t)
	m := chromeTestModel(t, 120, 40)

	m.processCommand("/plasmafoo bar")

	if m.dialogStack.Len() != 0 {
		t.Error("/plasmafoo 开了 plasma 面板（命令匹配写宽了）")
	}
	if !strings.Contains(m.searchPattern, "plasmafoo") {
		t.Errorf("searchPattern = %q, want 回落成搜索", m.searchPattern)
	}
}
