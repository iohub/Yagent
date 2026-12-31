package components

import (
	"strings"
	"testing"
)

// TestDialogStackSetBoundsPropagates 终端 resize 时栈内每一层都要拿到新尺寸。
//
// 背景：对话框的 width/height 只在入栈前 SetBounds 快照一次，组件自己不会去问
// 终端尺寸；弹窗打开期间 resize 若没有广播，高度预算/列宽就停在旧终端上
// （变小溢出、变大留空档），必须重开面板才生效。
func TestDialogStackSetBoundsPropagates(t *testing.T) {
	stack := NewDialogStack()
	// 覆盖各类对话框：列表型（自算高度预算）、小对话框（只做宽度推导）、
	// info 类（走 infoDialogBase 的实现）。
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

// TestDialogStackSetBoundsIgnoresNil 栈里混进 nil 层不该 panic（守卫里判过 nil，
// 但广播是新增路径，自己也要挡住）。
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

// TestAgentSelectDialogShrinksAfterSetBounds resize 变小后渲染高度必须收进新高度，
// 且不再展示被裁掉的条目 —— 这是"重新 SetBounds 后 View 自然自适应"的落点。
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
