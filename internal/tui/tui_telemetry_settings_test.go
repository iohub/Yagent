package tui

//

import (
	"os"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"yagent/internal/config"
	"yagent/internal/telemetry"
	"yagent/internal/tui/components"
)

func telemetryTestModel(t *testing.T, telemetrySection string) (*model, string) {
	t.Helper()
	t.Cleanup(telemetry.ResetContentMode)
	m, path := compressionTestModel(t, telemetrySection)
	return m, path
}

func openTelemetryContentDialog(t *testing.T, m *model) *components.TelemetryContentDialog {
	t.Helper()
	if cmd := m.processCommand(":model"); cmd != nil {
		t.Fatalf(":model 返回了 cmd %v，期望 nil", cmd)
	}
	if _, ok := m.dialogStack.Top().(*components.AgentSelectDialog); !ok {
		t.Fatalf(":model 没打开目标选择器，栈顶 = %T", m.dialogStack.Top())
	}
	if _, _, handled := m.handleDialogStackKey(tea.KeyPressMsg{Code: 'G', Text: "G"}); !handled {
		t.Fatal("目标选择器的 G 没被对话框层消费")
	}
	if _, _, handled := m.handleDialogStackKey(pressEnter()); !handled {
		t.Fatal("目标选择器的 Enter 没被对话框层消费")
	}
	d, ok := m.dialogStack.Top().(*components.TelemetryContentDialog)
	if !ok {
		t.Fatalf("选中 telemetry_content 行没有弹出内容档位对话框，栈顶 = %T", m.dialogStack.Top())
	}
	return d
}

func TestAltMPanelTelemetryRowShowsEffectiveMode(t *testing.T) {
	m, _ := telemetryTestModel(t, "")
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "off")
	telemetry.SetContentMode(telemetry.ContentRef)

	m.processCommand(":model")
	m.handleDialogStackKey(tea.KeyPressMsg{Code: 'G', Text: "G"})
	out := m.dialogStack.Top().View()
	if !strings.Contains(out, "ref") {
		t.Errorf("面板 model 列应显示当前生效档位 ref:\n%s", out)
	}
}

func TestAltMPanelTelemetryRowOpensDialog(t *testing.T) {
	m, _ := telemetryTestModel(t, "")
	openTelemetryContentDialog(t, m)
	if m.pendingModelTarget != "" {
		t.Errorf("pendingModelTarget = %q, want 空（内容档位行不该走 provider 选择器那条路）", m.pendingModelTarget)
	}
	if m.dialogStack.Len() != 1 {
		t.Errorf("对话框层数 = %d, want 1（选择器已出栈，只剩档位对话框）", m.dialogStack.Len())
	}
}

func TestTelemetryContentDialogEnterIsRuntimeOnly(t *testing.T) {
	m, path := telemetryTestModel(t, "")
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "off")
	telemetry.ResetContentMode()
	before, _ := os.ReadFile(path)

	openTelemetryContentDialog(t, m)
	m.handleDialogStackKey(tea.KeyPressMsg{Code: '3', Text: "3"})
	m.handleDialogStackKey(pressEnter())

	if got := telemetry.ContentModeValue(); got != telemetry.ContentFull {
		t.Errorf("Enter 后 ContentModeValue() = %v, want full（运行期立即生效）", got)
	}
	if m.dialogStack.Len() != 0 {
		t.Errorf("确认后对话框没有收起，剩余 %d 层", m.dialogStack.Len())
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Errorf("Enter（仅运行时）却改了配置文件:\n%s", string(after))
	}
	if !hasStatusLine(m, "Telemetry trace content set to full (runtime only)") {
		t.Error("运行期应用成功却没有回显")
	}
}

func TestTelemetryContentDialogSpacePersists(t *testing.T) {
	m, path := telemetryTestModel(t, "")
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "off")
	telemetry.ResetContentMode()

	openTelemetryContentDialog(t, m)
	m.handleDialogStackKey(tea.KeyPressMsg{Code: '2', Text: "2"}) // ref
	m.handleDialogStackKey(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})

	if got := telemetry.ContentModeValue(); got != telemetry.ContentRef {
		t.Errorf("Space 后 ContentModeValue() = %v, want ref", got)
	}
	if m.dialogStack.Len() != 0 {
		t.Errorf("确认后对话框没有收起，剩余 %d 层", m.dialogStack.Len())
	}
	body := string(mustReadFile(t, path))
	if !strings.Contains(body, "[telemetry]") || !strings.Contains(body, `content = "ref"`) {
		t.Errorf("没有把 content 写进 [telemetry] 段:\n%s", body)
	}
	if !hasStatusLine(m, "Telemetry trace content set to ref (persisted to config.toml)") {
		t.Error("保存成功却没有回显")
	}
	cfg, err := config.LoadFromFile(path)
	if err != nil {
		t.Fatalf("写出的文件加载不了: %v\n%s", err, body)
	}
	if cfg.Telemetry.Content != "ref" {
		t.Errorf("Telemetry.Content = %q, want ref", cfg.Telemetry.Content)
	}
	if got := telemetry.ContentModeValue(); got != telemetry.ContentRef {
		t.Errorf("LoadFromFile 后 ContentModeValue() = %v, want ref", got)
	}
}

func TestTelemetryContentDialogEscLeavesEverythingUntouched(t *testing.T) {
	m, path := telemetryTestModel(t, "")
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "off")
	telemetry.ResetContentMode()
	before, _ := os.ReadFile(path)

	openTelemetryContentDialog(t, m)
	m.handleDialogStackKey(tea.KeyPressMsg{Code: '3', Text: "3"})

	if _, _, handled := m.handleDialogStackKey(tea.KeyPressMsg{Code: tea.KeyEscape}); !handled {
		t.Fatal("档位对话框的 Esc 没被对话框层消费")
	}
	if m.dialogStack.Len() != 0 {
		t.Errorf("Esc 之后对话框没有收起，剩余 %d 层", m.dialogStack.Len())
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Error("Esc 取消却改了配置文件")
	}
	if got := telemetry.ContentModeValue(); got != telemetry.ContentOff {
		t.Errorf("Esc 取消后 ContentModeValue() = %v, want off（运行期档位不该变）", got)
	}
}
