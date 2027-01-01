package components

import (
	"strings"
	"testing"
)

func TestDialogStackSetBoundsPropagates(t *testing.T) {
	stack := NewDialogStack()
	dialogs := []Dialog{
		NewAgentSelectDialog(testConfigEntries(10)),
		NewModelSelectDialog(nil, ""),
		NewProfileSelectDialog(nil, LanguageEn),
		NewLLMTimeoutDialog(TimeoutInfo{}),
		NewSkillsDialog(nil),
		NewQuitConfirmDialogForQuit(LanguageEn),
	}
	for _, d := range dialogs {
		stack.Push(d)
	}

	for _, sz := range []struct{ w, h int }{{96, 26}, {52, 14}, {200, 60}} {
		stack.SetBounds(sz.w, sz.h)
		for _, d := range dialogs {
			if w, h := d.Bounds(); w != sz.w || h != sz.h {
				t.Errorf("%s: Bounds() = (%d,%d), want (%d,%d)", d.ID(), w, h, sz.w, sz.h)
			}
		}
	}
}

func TestDialogStackSetBoundsIgnoresNil(t *testing.T) {
	stack := NewDialogStack()
	stack.Push(nil)
	d := NewAgentSelectDialog(testConfigEntries(3))
	stack.Push(d)

	stack.SetBounds(70, 20)

	if w, h := d.Bounds(); w != 70 || h != 20 {
		t.Errorf("Bounds() = (%d,%d), want (70,20)", w, h)
	}
}

func TestAgentSelectDialogShrinksAfterSetBounds(t *testing.T) {
	d := NewAgentSelectDialog(testConfigEntries(10))

	d.SetBounds(120, 40)
	tall := stripANSICodes(d.View())
	if !strings.Contains(tall, "design") {
		t.Fatalf("40 行高下应展示全部条目（含最后一个 design）\n%s", tall)
	}

	d.SetBounds(84, 14)
	short := d.View()
	if h := len(strings.Split(short, "\n")); h != 14 {
		t.Errorf("render height = %d, want 14 (不能越过终端高度)", h)
	}
	out := stripANSICodes(short)
	if strings.Contains(out, "design") {
		t.Errorf("14 行高下最后一条不该还展示着（高度预算没跟着 resize 收紧）\n%s", out)
	}
	if !strings.Contains(out, "Select Target to Change Model") {
		t.Errorf("标题丢失，View 可能被整体裁掉\n%s", out)
	}
}
