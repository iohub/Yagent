package tui

// tui_compression_settings_test.go — alt+m 模型设置面板里的 compression 行（[compression] 两个数值旋钮）。
//
// 这一行的全部风险集中在"值从哪读"和"空输入写什么"两点：
//   - 值必须读**原始 TOML**：validate 会把未写的 tool_result_keep_tokens 回填成 200，
//     读校验后的结构体分不出"用户写了 200"与"用户没写"；
//   - 空输入 = 删键（取代码默认），文件里永远不该留下 "= 0" 这一行。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"yagent/internal/app"
	"yagent/internal/config"
	"yagent/internal/llm"
	"yagent/internal/tui/components"
)

// compressionTestModel 造一个带真实 config.toml 的模型：ConfigPath 必须非空，
// 否则原始 TOML 读取与落盘都无从谈起。
func compressionTestModel(t *testing.T, compressionSection string) (*model, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	body := "[llm]\nuse_provider = \"beta\"\n\n" +
		"[llm.providers.beta]\nmodel = \"beta-model\"\napi_base_url = \"http://127.0.0.1:1/v1\"\napi_key = \"k\"\napi_format = \"openai\"\n\n" +
		compressionSection
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg := &config.Config{Global: config.TopLevelConfig{LLM: &config.GlobalLLMConfig{
		UseProvider: "beta",
		Providers: map[string]config.ProviderConfig{
			"alpha": {Model: "alpha-model", APIBaseURL: "http://127.0.0.1:1/v1", APIKey: "k"},
			"beta":  {Model: "beta-model", APIBaseURL: "http://127.0.0.1:1/v1", APIKey: "k"},
		},
	}}}
	assistant, err := app.NewYagent(&llm.Client{Config: cfg, ConfigPath: path})
	if err != nil {
		t.Fatalf("NewYagent: %v", err)
	}
	m := chromeTestModel(t, 120, 40)
	m.assistant = assistant
	return m, path
}

// openCompressionDialog 走真实路径打开压缩对话框：alt+m 面板 → G 跳到末行 → k 上移一格 → Enter。
func openCompressionDialog(t *testing.T, m *model) *components.CompressionDialog {
	t.Helper()
	if cmd := m.processCommand(":model"); cmd != nil {
		t.Fatalf(":model 返回了 cmd %v，期望 nil", cmd)
	}
	if _, ok := m.dialogStack.Top().(*components.AgentSelectDialog); !ok {
		t.Fatalf(":model 没打开目标选择器，栈顶 = %T", m.dialogStack.Top())
	}
	// 位置耦合：settings 组三行按 timeout / compression / telemetry_content 追加在末尾
	// （见 showModelSelectionDialog），所以 G 只能到 telemetry_content 行，compression 是倒数第二行。
	if _, _, handled := m.handleDialogStackKey(tea.KeyPressMsg{Code: 'G', Text: "G"}); !handled {
		t.Fatal("目标选择器的 G 没被对话框层消费")
	}
	if _, _, handled := m.handleDialogStackKey(tea.KeyPressMsg{Code: 'k', Text: "k"}); !handled {
		t.Fatal("目标选择器的 k 没被对话框层消费")
	}
	if _, _, handled := m.handleDialogStackKey(pressEnter()); !handled {
		t.Fatal("目标选择器的 Enter 没被对话框层消费")
	}
	d, ok := m.dialogStack.Top().(*components.CompressionDialog)
	if !ok {
		t.Fatalf("选中 compression 行没有弹出压缩对话框，栈顶 = %T", m.dialogStack.Top())
	}
	return d
}

// 面板上的摘要必须读原始 TOML：文件里写了的显示数值，没写的显示 auto / default
// （而不是 validate 回填出来的 200）。
func TestAltMPanelCompressionRowShowsRawValues(t *testing.T) {
	m, _ := compressionTestModel(t, "[compression]\nlevel = \"full\"\ncontext_compression_threshold = 300000\ntool_result_keep_tokens = 500\n")
	m.processCommand(":model")
	// 列表窗口只有 10 行，settings 组在最后 → 先 G 跳到末行再读视图（否则读到的是"↓ 3 more"）。
	m.handleDialogStackKey(tea.KeyPressMsg{Code: 'G', Text: "G"})
	out := m.dialogStack.Top().View()
	if !strings.Contains(out, "300000 / 500") {
		t.Errorf("面板没能把文件里的两个数显示出来（期望 model 列含 \"300000 / 500\"）:\n%s", out)
	}

	// 文件里一个键都没写 → auto / default。
	m2, _ := compressionTestModel(t, "[compression]\nlevel = \"full\"\n")
	m2.processCommand(":model")
	m2.handleDialogStackKey(tea.KeyPressMsg{Code: 'G', Text: "G"})
	out2 := m2.dialogStack.Top().View()
	if !strings.Contains(out2, "auto / default") {
		t.Errorf("未设时 model 列应显示 \"auto / default\":\n%s", out2)
	}
}

// 选中 compression 行必须弹出 CompressionDialog（早 return，不能掉进 provider 选择器）。
func TestAltMPanelCompressionRowOpensDialog(t *testing.T) {
	m, _ := compressionTestModel(t, "[compression]\nlevel = \"full\"\n")
	openCompressionDialog(t, m)
	if m.pendingModelTarget != "" {
		t.Errorf("pendingModelTarget = %q, want 空（压缩行不该走 provider 选择器那条路）", m.pendingModelTarget)
	}
	if m.dialogStack.Len() != 1 {
		t.Errorf("对话框层数 = %d, want 1（选择器已出栈，只剩压缩对话框）", m.dialogStack.Len())
	}
}

// Enter 落盘：两个键必须出现在 [compression] 段，且 Esc 之前一个字节都不动。
func TestCompressionDialogEnterWritesIntoCompressionSection(t *testing.T) {
	m, path := compressionTestModel(t, "[compression]\nlevel = \"full\"\n")
	before, _ := os.ReadFile(path)
	openCompressionDialog(t, m)

	for _, r := range "250000" {
		m.handleDialogStackKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m.handleDialogStackKey(tea.KeyPressMsg{Code: 'j', Text: "j"})
	for _, r := range "300" {
		m.handleDialogStackKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Error("Enter 之前就改了文件")
	}

	m.handleDialogStackKey(pressEnter())
	if m.dialogStack.Len() != 0 {
		t.Errorf("保存后对话框没有收起，剩余 %d 层", m.dialogStack.Len())
	}
	body := string(mustReadFile(t, path))
	if strings.Contains(body, "[enhanced_commander]") {
		t.Errorf("写回了已删除的 [enhanced_commander] 段：\n%s", body)
	}
	seg := body[strings.Index(body, "[compression]"):]
	for _, want := range []string{
		"context_compression_threshold = 250000",
		"tool_result_keep_tokens = 300",
	} {
		if !strings.Contains(seg, want) {
			t.Errorf("[compression] 段里缺 %q：\n%s", want, seg)
		}
	}
	if !hasStatusLine(m, "Compression thresholds saved") {
		t.Error("保存成功却没有回显")
	}
	// 读回验证：下次启动加载出来的值就是刚写的那两个。
	cfg, err := config.LoadFromFile(path)
	if err != nil {
		t.Fatalf("写出的文件加载不了: %v\n%s", err, body)
	}
	if cfg.EnhancedCommander.ContextCompressionThreshold != 250000 {
		t.Errorf("ContextCompressionThreshold = %d, want 250000", cfg.EnhancedCommander.ContextCompressionThreshold)
	}
	if cfg.EnhancedCommander.ToolResultKeepTokens != 300 {
		t.Errorf("ToolResultKeepTokens = %d, want 300", cfg.EnhancedCommander.ToolResultKeepTokens)
	}
}

// 留空（或填 0）= 删键：文件里必须没有那两行，更不能留下一行 "= 0"。
func TestCompressionDialogEmptyRemovesKeys(t *testing.T) {
	m, path := compressionTestModel(t, "[compression]\nlevel = \"full\"\ncontext_compression_threshold = 300000\ntool_result_keep_tokens = 500\n")
	openCompressionDialog(t, m)

	// 两格按现状预填：清空 → 再切到第二格清空。
	for i := 0; i < len("300000"); i++ {
		m.handleDialogStackKey(tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	m.handleDialogStackKey(tea.KeyPressMsg{Code: 'j', Text: "j"})
	for i := 0; i < len("500"); i++ {
		m.handleDialogStackKey(tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	m.handleDialogStackKey(pressEnter())

	body := string(mustReadFile(t, path))
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "context_compression_threshold") || strings.HasPrefix(trimmed, "tool_result_keep_tokens") {
			t.Errorf("留空却留下了这一行：%q", trimmed)
		}
	}
	cfg, err := config.LoadFromFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.EnhancedCommander.ContextCompressionThreshold != 0 {
		t.Errorf("ContextCompressionThreshold = %d, want 0（取代码默认）", cfg.EnhancedCommander.ContextCompressionThreshold)
	}
	if cfg.EnhancedCommander.ToolResultKeepTokens != 200 {
		t.Errorf("ToolResultKeepTokens = %d, want 200（validate 回填）", cfg.EnhancedCommander.ToolResultKeepTokens)
	}
}

// Esc 取消：对话框收起，文件一个字节都不动。
func TestCompressionDialogEscLeavesFileUntouched(t *testing.T) {
	m, path := compressionTestModel(t, "[compression]\nlevel = \"full\"\n")
	before, _ := os.ReadFile(path)
	openCompressionDialog(t, m)

	for _, r := range "999" {
		m.handleDialogStackKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if _, _, handled := m.handleDialogStackKey(tea.KeyPressMsg{Code: tea.KeyEscape}); !handled {
		t.Fatal("压缩对话框的 Esc 没被对话框层消费")
	}
	if m.dialogStack.Len() != 0 {
		t.Errorf("Esc 之后对话框没有收起，剩余 %d 层", m.dialogStack.Len())
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Error("Esc 取消却改了配置文件")
	}
}
