package tui

//

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"yagent/internal/app"
	"yagent/internal/config"
	"yagent/internal/llm"
	"yagent/internal/tui/components"
)

func pickerTestModel(t *testing.T) *model {
	t.Helper()
	cfg := &config.Config{Global: config.TopLevelConfig{LLM: &config.GlobalLLMConfig{
		UseProvider: "beta",
		Providers: map[string]config.ProviderConfig{
			"alpha": {Model: "alpha-model", APIBaseURL: "http://127.0.0.1:1/v1", APIKey: "k"},
			"beta":  {Model: "beta-model", APIBaseURL: "http://127.0.0.1:1/v1", APIKey: "k"},
		},
	}}}
	assistant, err := app.NewYagent(&llm.Client{Config: cfg})
	if err != nil {
		t.Fatalf("NewYagent: %v", err)
	}
	m := newTestModel()
	m.assistant = assistant
	return m
}

func hasStatusLine(m *model, substr string) bool {
	for _, le := range m.logEntries {
		if le.eventType == "status" && strings.Contains(le.content, substr) {
			return true
		}
	}
	return false
}

func pressEnter() tea.KeyMsg { return tea.KeyPressMsg{Code: tea.KeyEnter} }

func TestModelDialogOpensWhileTaskRunning(t *testing.T) {
	running := pickerTestModel(t)
	running.taskRunning = true
	if cmd := running.processCommand(":model"); cmd != nil {
		t.Errorf(":model 返回了 cmd %v，期望 nil（它只弹窗，不发起异步动作）", cmd)
	}
	if _, ok := running.dialogStack.Top().(*components.AgentSelectDialog); !ok {
		t.Fatalf("运行中 :model 没有打开目标选择器，栈顶 = %T", running.dialogStack.Top())
	}
	if !hasStatusLine(running, "Task running") {
		t.Error("运行中打开选择器没有说明生效时机")
	}

	idle := pickerTestModel(t)
	if cmd := idle.processCommand(":model"); cmd != nil {
		t.Errorf("空闲时 :model 返回了 cmd %v", cmd)
	}
	if _, ok := idle.dialogStack.Top().(*components.AgentSelectDialog); !ok {
		t.Fatalf("空闲时 :model 没有打开选择器，栈顶 = %T", idle.dialogStack.Top())
	}
	if hasStatusLine(idle, "Task running") {
		t.Error("空闲时也播运行中的提示，这条文案就变成噪音了")
	}
}

func TestGlobalProviderSwitchWhileTaskRunning(t *testing.T) {
	m := pickerTestModel(t)
	m.taskRunning = true
	m.processCommand(":model")

	if _, ok := m.dialogStack.Top().(*components.AgentSelectDialog); !ok {
		t.Fatalf("第一层不是目标选择器: %T", m.dialogStack.Top())
	}
	if _, _, handled := m.handleDialogStackKey(pressEnter()); !handled {
		t.Fatal("目标选择器的 Enter 没被对话框层消费")
	}
	if _, ok := m.dialogStack.Top().(*components.ModelSelectDialog); !ok {
		t.Fatalf("选完目标没有打开 provider 选择器，栈顶 = %T", m.dialogStack.Top())
	}
	if _, _, handled := m.handleDialogStackKey(pressEnter()); !handled {
		t.Fatal("provider 选择器的 Enter 没被对话框层消费")
	}

	if m.currentProvider != "alpha" {
		t.Errorf("currentProvider = %q, want alpha", m.currentProvider)
	}
	if m.currentModel != "alpha-model" {
		t.Errorf("currentModel = %q, want alpha-model", m.currentModel)
	}
	if eng := m.assistant.GetClient().DefaultEngine(); eng == nil || eng.Model() != "alpha-model" {
		t.Errorf("DefaultEngine() = %v, want the alpha-model engine", eng)
	}
	if m.dialogStack.Len() != 0 {
		t.Errorf("确认后对话框没有收起，剩余 %d 层", m.dialogStack.Len())
	}
	if !hasStatusLine(m, "Switched global provider to: alpha") {
		t.Error("切换成功但没有回显结果")
	}
}

func TestAgentProviderOverrideWhileTaskRunning(t *testing.T) {
	m := pickerTestModel(t)
	m.taskRunning = true
	m.processCommand(":model")

	if _, _, handled := m.handleDialogStackKey(tea.KeyPressMsg{Code: 'j', Text: "j"}); !handled {
		t.Fatal("目标选择器的 j 没被对话框层消费")
	}
	if _, _, handled := m.handleDialogStackKey(pressEnter()); !handled {
		t.Fatal("目标选择器的 Enter 没被对话框层消费")
	}
	if got := m.pendingModelTarget; got != "director" {
		t.Fatalf("选中的目标是 %q, want director（条目顺序变了，这条测试要跟着改）", got)
	}
	if _, ok := m.dialogStack.Top().(*components.ModelSelectDialog); !ok {
		t.Fatalf("没有打开 provider 选择器，栈顶 = %T", m.dialogStack.Top())
	}
	if _, _, handled := m.handleDialogStackKey(tea.KeyPressMsg{Code: '1', Text: "1"}); !handled {
		t.Fatal("provider 选择器的数字键没被对话框层消费")
	}

	prov, modelName := m.assistant.GetAgentProvider("director")
	if prov != "alpha" || modelName != "alpha-model" {
		t.Errorf("GetAgentProvider(director) = %q/%q, want alpha/alpha-model", prov, modelName)
	}
	if m.currentProvider != "" {
		t.Errorf("按 agent 覆盖把全局 provider 也改了: %q", m.currentProvider)
	}
	if !hasStatusLine(m, "Set agent 'director' provider to: alpha") {
		t.Error("切换成功但没有回显结果")
	}
}

func TestTaskCompleteMsgNotSwallowedBehindDialog(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	dialog := components.NewAgentSelectDialog(nil)
	dialog.SetBounds(m.termWidth, m.termHeight)
	m.dialogStack.Push(dialog)

	updated, _ := m.Update(taskCompleteMsg{taskID: "t1", result: "done"})
	m = updated.(*model)

	if m.taskRunning {
		t.Fatal("弹窗期间 taskCompleteMsg 被丢弃，taskRunning 卡在 true")
	}
	if got := m.dialogStack.Top().ID(); got != "task_complete" {
		t.Errorf("完成提示没有压在选择器之上，栈顶 = %q", got)
	}
	if m.dialogStack.Len() != 2 {
		t.Errorf("对话框层数 = %d, want 2（选择器仍在，完成提示在其上）", m.dialogStack.Len())
	}
}
