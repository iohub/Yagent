package tui

// tui_telemetry_settings_test.go — alt+m 模型设置面板里的 telemetry_content 行
// （[telemetry] content：OTel trace 消息体上报档位 off | ref | full）。
//
// 这一行的风险集中在两点：
//   - 面板上显示的是**进程内当前生效值**（运行期 override 优先），不是文件里的原始值；
//   - 选中它必须早 return 弹 TelemetryContentDialog，别掉进 provider 选择器；
//     Enter = 仅运行时不落盘，Space = 应用并写回 config.toml 的 [telemetry] content。

import (
	"os"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"yagent/internal/config"
	"yagent/internal/telemetry"
	"yagent/internal/tui/components"
)

// telemetryTestModel 复用 compressionTestModel 的最小可加载 config.toml 夹具
// （同一个 package，只是多传一段 [telemetry]）。
func telemetryTestModel(t *testing.T, telemetrySection string) (*model, string) {
	t.Helper()
	t.Cleanup(telemetry.ResetContentMode)
	m, path := compressionTestModel(t, telemetrySection)
	return m, path
}

// openTelemetryContentDialog 走真实路径打开内容档位对话框：:model 面板 → G 跳到最后一行 → Enter。
func openTelemetryContentDialog(t *testing.T, m *model) *components.TelemetryContentDialog {
	t.Helper()
	if cmd := m.processCommand(":model"); cmd != nil {
		t.Fatalf(":model 返回了 cmd %v，期望 nil", cmd)
	}
	if _, ok := m.dialogStack.Top().(*components.AgentSelectDialog); !ok {
		t.Fatalf(":model 没打开目标选择器，栈顶 = %T", m.dialogStack.Top())
	}
	// 位置耦合：telemetry_content 行追加在 settings 组末尾（见 showModelSelectionDialog）。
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

// 面板上的 model 列显示进程内当前生效档位。
func TestAltMPanelTelemetryRowShowsEffectiveMode(t *testing.T) {
	m, _ := telemetryTestModel(t, "")
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "off")
	telemetry.SetContentMode(telemetry.ContentRef)

	m.processCommand(":model")
	// 列表窗口只有 10 行，settings 组在最后 → 先 G 跳到末行再读视图。
	m.handleDialogStackKey(tea.KeyPressMsg{Code: 'G', Text: "G"})
	out := m.dialogStack.Top().View()
	if !strings.Contains(out, "ref") {
		t.Errorf("面板 model 列应显示当前生效档位 ref:\n%s", out)
	}
}

// 选中该行必须弹出 TelemetryContentDialog（早 return，不能掉进 provider 选择器）。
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

// Enter = 仅运行期生效，一个字节都不落盘。
func TestTelemetryContentDialogEnterIsRuntimeOnly(t *testing.T) {
	m, path := telemetryTestModel(t, "")
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "off")
	telemetry.ResetContentMode()
	before, _ := os.ReadFile(path)

	openTelemetryContentDialog(t, m)
	// 游标初始落在当前值（off）上，按 3 直选 full，再 Enter。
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

// Space = 应用并写盘：新建 [telemetry] 段并写 content，运行期同样立刻生效。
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
	// 读回验证：下次启动加载出来的就是刚写的档位，且运行期 override 同源。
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

// Esc 取消：对话框收起，文件一个字节都不动，运行期档位也不变。
func TestTelemetryContentDialogEscLeavesEverythingUntouched(t *testing.T) {
	m, path := telemetryTestModel(t, "")
	t.Setenv("YAGENT_TELEMETRY_CONTENT", "off")
	telemetry.ResetContentMode()
	before, _ := os.ReadFile(path)

	openTelemetryContentDialog(t, m)
	m.handleDialogStackKey(tea.KeyPressMsg{Code: '3', Text: "3"}) // 移到 full（只是移游标）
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
