package tui

// tui_dialog_resize_test.go — 面板打开期间终端 resize 的接线。
//
// 背景：对话框的 width/height 只在入栈前 SetBounds 快照一次（组件自己不问终端
// 尺寸），而弹窗守卫会把非按键消息吞掉 —— 于是 resize 发生后面板高度预算/列宽
// 仍按旧终端算：终端变小会溢出/截断，变大会白留空档，必须重开面板才生效。
// 修法是 DialogStack.SetBounds 广播 + 守卫把 WindowSizeMsg 送到 handleWindowSizeMsg。

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"yagent/internal/tui/components"
)

// resizeTestEntries 十行目标（global + 7 agent + 2 tool），多到高终端能全展示、
// 矮终端必须裁剪 —— 否则"高度预算跟着 resize 收紧"无从断言。
func resizeTestEntries() []components.ConfigEntry {
	return []components.ConfigEntry{
		{Target: "global", Group: components.TargetGroupGlobal, Provider: "autodl_glm53flash", Model: "GLM-5.3-flash", Context: 516000},
		{Target: "director", Group: components.TargetGroupAgents, Provider: "autodl_glm53flash", Model: "GLM-5.3-flash", Context: 516000},
		{Target: "coding", Group: components.TargetGroupAgents, Provider: "siliconflow_ds4_flash", Model: "deepseek-ai/DeepSeek-V4-Flash", Context: 1000000},
		{Target: "repo", Group: components.TargetGroupAgents, Provider: "siliconflow_dsv32", Model: "deepseek-ai/DeepSeek-V3.2", Context: 128000},
		{Target: "chat", Group: components.TargetGroupAgents, Provider: "qn_glm51", Model: "z-ai/glm-5.1", Context: 200000},
		{Target: "meta", Group: components.TargetGroupAgents, Provider: "", Model: "", Context: 0},
		{Target: "devops", Group: components.TargetGroupAgents, Provider: "localai", Model: "Qwen3.8-27B-GSQ-RCO", Context: 126000},
		{Target: "browser", Group: components.TargetGroupAgents, Provider: "private_endpoint", Model: "my-custom-llm-v2", Context: 0},
		{Target: "deepthinking", Group: components.TargetGroupTools, Provider: "xiaomi", Model: "mimo-v2-flash", Context: 262144},
		{Target: "design", Group: components.TargetGroupTools, Provider: "xiaomi", Model: "mimo-v2-flash", Context: 262144},
	}
}

// TestWindowSizeMsgReboundsOpenDialog 面板开着收到 WindowSizeMsg：bounds 立刻换成
// 新终端尺寸，渲染高度收进新高度，被裁掉的条目不再出现；再放大则重新全展示。
func TestWindowSizeMsgReboundsOpenDialog(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	d := components.NewAgentSelectDialog(resizeTestEntries())
	d.SetBounds(m.termWidth, m.termHeight)
	m.dialogStack.Push(d)

	before := stripANSI(m.View().Content)
	if h := len(strings.Split(before, "\n")); h != 40 {
		t.Fatalf("resize 前 View 行数 = %d, want 40", h)
	}
	if !strings.Contains(before, "design") {
		t.Fatalf("40 行的终端应展示全部条目（含最后一个 design）\n%s", before)
	}

	updated, _ := m.Update(tea.WindowSizeMsg{Width: 84, Height: 14})
	m = updated.(*model)

	if m.termWidth != 84 || m.termHeight != 14 {
		t.Errorf("termWidth/termHeight = %d/%d, want 84/14", m.termWidth, m.termHeight)
	}
	if w, h := d.Bounds(); w != 84 || h != 14 {
		t.Errorf("对话框 Bounds() = (%d,%d), want (84,14)（resize 没有广播到栈内）", w, h)
	}

	small := stripANSI(m.View().Content)
	lines := strings.Split(small, "\n")
	if len(lines) != 14 {
		t.Errorf("resize 变小后 View 行数 = %d, want 14（高度预算还停在旧终端上？）", len(lines))
	}
	for i, line := range lines {
		if got := lipgloss.Width(line); got > 84 {
			t.Errorf("变小后第 %d 行宽 %d 越过了新终端宽度 84\n%s", i, got, line)
		}
	}
	if strings.Contains(small, "design") {
		t.Errorf("14 行高下最后一条不该还展示着\n%s", small)
	}
	if !strings.Contains(small, "Select Target to Change Model") {
		t.Error("变小后标题丢失，面板被整体裁掉")
	}

	// 再放大：空间该重新被用起来，被裁掉的条目回来。
	updated, _ = m.Update(tea.WindowSizeMsg{Width: 140, Height: 46})
	m = updated.(*model)
	if w, h := d.Bounds(); w != 140 || h != 46 {
		t.Errorf("放大后 Bounds() = (%d,%d), want (140,46)", w, h)
	}
	big := stripANSI(m.View().Content)
	if h := len(strings.Split(big, "\n")); h != 46 {
		t.Errorf("放大后 View 行数 = %d, want 46", h)
	}
	if !strings.Contains(big, "design") {
		t.Errorf("放大后应重新展示全部条目\n%s", big)
	}
}

// TestWindowSizeMsgReboundsWholeStack 栈里不止一层时每一层都要拿到新尺寸
// （两层都还开着，底下那层回到栈顶时不能还按旧终端画）。
func TestWindowSizeMsgReboundsWholeStack(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	bottom := components.NewQuitConfirmDialogForQuit(components.LanguageEn)
	bottom.SetBounds(m.termWidth, m.termHeight)
	top := components.NewAgentSelectDialog(resizeTestEntries())
	top.SetBounds(m.termWidth, m.termHeight)
	m.dialogStack.Push(bottom)
	m.dialogStack.Push(top)

	updated, _ := m.Update(tea.WindowSizeMsg{Width: 90, Height: 20})
	m = updated.(*model)

	for _, d := range []components.Dialog{bottom, top} {
		if w, h := d.Bounds(); w != 90 || h != 20 {
			t.Errorf("%s: Bounds() = (%d,%d), want (90,20)", d.ID(), w, h)
		}
	}
	if m.dialogStack.Len() != 2 {
		t.Errorf("resize 不该改动栈深，剩余 %d 层", m.dialogStack.Len())
	}
}

// TestWindowSizeMsgReboundsOpenDialogWhileTaskRunning 任务跑着的时候同样要生效，
// 且事件链不能断（弹窗守卫那条分支原本只续 listenForEvents/ensureTick）。
func TestWindowSizeMsgReboundsOpenDialogWhileTaskRunning(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	d := components.NewAgentSelectDialog(resizeTestEntries())
	d.SetBounds(m.termWidth, m.termHeight)
	m.dialogStack.Push(d)

	updated, cmd := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(*model)

	if w, h := d.Bounds(); w != 100 || h != 30 {
		t.Errorf("运行中 resize 后 Bounds() = (%d,%d), want (100,30)", w, h)
	}
	if cmd == nil {
		t.Error("运行中 resize 没有续期任何 cmd，事件链会断")
	}
}
