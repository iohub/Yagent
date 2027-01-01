package tui

import (
	"testing"
	"time"

	"yagent/internal/http"
	"yagent/internal/protocol"
)

//

func submitTestModel(t *testing.T) *model {
	t.Helper()
	m := chromeTestModel(t, 100, 30)
	m.projectDir = t.TempDir()
	m.taskManager = http.NewTaskManager(nil, time.Minute)
	return m
}

func lastUserMessage(m *model) string {
	out := ""
	for _, e := range m.logEntries {
		if e.eventType == "user_message" {
			out = e.content
		}
	}
	return out
}

func TestSubmit_ClearsInput(t *testing.T) {
	for _, tc := range []struct {
		name     string
		followUp bool
	}{
		{name: "首任务"},
		{name: "追问", followUp: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := submitTestModel(t)
			if tc.followUp {
				m.currentTask = &http.Task{ID: "t1", ProjectDir: m.projectDir}
			}
			m.input.SetValue("  把这条改完  ")

			if cmd := m.submitFromEditor(); cmd == nil {
				t.Fatal("submitFromEditor 没有返回任何 cmd，任务没提交")
			}
			if m.input.Value() != "" {
				t.Errorf("提交后输入框还剩 %q", m.input.Value())
			}
			if got := lastUserMessage(m); got != "把这条改完" {
				t.Errorf("transcript 里的任务正文 = %q, want %q", got, "把这条改完")
			}
			if !m.taskRunning {
				t.Error("任务没有进入运行态")
			}
		})
	}
}

func TestSubmit_FailedValidationKeepsText(t *testing.T) {
	m := submitTestModel(t)
	m.input.SetValue("   ")
	if cmd := m.submitFromEditor(); cmd != nil {
		t.Error("空任务不该提交")
	}
	if m.taskRunning {
		t.Error("空任务把运行态点亮了")
	}
	if m.input.Value() != "   " {
		t.Errorf("校验失败后输入框被改了: %q", m.input.Value())
	}
}

func TestTaskComplete_KeepsTypedDraft(t *testing.T) {
	m := submitTestModel(t)
	m.taskRunning = true
	m.input.SetValue("下一条准备发的草稿")

	if _, cmd := m.Update(taskCompleteMsg{taskID: "t1", result: "done"}); cmd != nil {
		t.Logf("taskCompleteMsg 返回了 cmd（非预期但不致命），继续断言草稿")
	}
	if m.input.Value() != "下一条准备发的草稿" {
		t.Errorf("收尾把草稿抹了: %q", m.input.Value())
	}
}

func TestAskAnswer_KeepsSubmitOutOfWork(t *testing.T) {
	for _, tc := range []struct {
		name, draft, want string
	}{
		{name: "提交后没再打字", draft: "", want: ""},
		{name: "提交后又起草了下一条", draft: "下一条草稿", want: "下一条草稿"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, rec := askTestModel(t, 100, 30)
			m.projectDir = t.TempDir()
			m.taskManager = http.NewTaskManager(nil, time.Minute)

			m.taskRunning = false
			m.input.SetValue("把这条改完")
			if cmd := m.submitFromEditor(); cmd == nil {
				t.Fatal("提交没有产出 cmd")
			}
			if tc.draft != "" {
				m.input.SetValue(tc.draft)
			}

			feedHelpAsk(m, "贴出报错原文", "", nil, protocol.InteractionInput)
			m.input.SetValue("Traceback: line 42")
			m.sendAskAnswer(m.input.Value())
			if got, _ := rec.next(t)["response"].(string); got != "Traceback: line 42" {
				t.Errorf("总线上的回答 = %q", got)
			}
			if m.input.Value() != tc.want {
				t.Errorf("答完之后输入框 = %q, want %q", m.input.Value(), tc.want)
			}
		})
	}
}
