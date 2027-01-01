package tui

//

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"yagent/internal/tui/components"
)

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
