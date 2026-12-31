package components

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func TestTelemetryContentDialog_CursorStartsOnCurrent(t *testing.T) {
	cases := map[string]int{"off": 0, "ref": 1, "full": 2, " FULL ": 2, "": 0, "bogus": 0}
	for current, want := range cases {
		if d := NewTelemetryContentDialog(current); d.cursor != want {
			t.Errorf("current=%q → cursor = %d, want %d", current, d.cursor, want)
		}
	}
}

func TestTelemetryContentDialog_EnterSelectsTemporarily(t *testing.T) {
	d := NewTelemetryContentDialog("off")
	d.Update(tea.KeyPressMsg{Code: tea.KeyDown}) // off → ref
	d.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if d.Selected != "ref" || d.Persist {
		t.Errorf("Enter → Selected=%q Persist=%v, want ref/false", d.Selected, d.Persist)
	}
}

func TestTelemetryContentDialog_SpaceSelectsAndPersists(t *testing.T) {
	d := NewTelemetryContentDialog("ref")
	d.Update(tea.KeyPressMsg{Code: ' '})
	if d.Selected != "ref" || !d.Persist {
		t.Errorf("Space → Selected=%q Persist=%v, want ref/true", d.Selected, d.Persist)
	}
	// "space" 写法与单空格等价。
	d2 := NewTelemetryContentDialog("full")
	d2.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if d2.Selected != "full" || !d2.Persist {
		t.Errorf("Space(full) → Selected=%q Persist=%v, want full/true", d2.Selected, d2.Persist)
	}
}

func TestTelemetryContentDialog_EscCancels(t *testing.T) {
	d := NewTelemetryContentDialog("off")
	d.Update(tea.KeyPressMsg{Code: ' '}) // 先选中，再取消
	d.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if d.Selected != "" || d.Persist {
		t.Errorf("Esc → Selected=%q Persist=%v, want empty/false", d.Selected, d.Persist)
	}
	for _, k := range []rune{'q', 'Q'} {
		d2 := NewTelemetryContentDialog("off")
		d2.Update(tea.KeyPressMsg{Code: k})
		if d2.Selected != "" || d2.Persist {
			t.Errorf("%q → Selected=%q Persist=%v, want empty/false", k, d2.Selected, d2.Persist)
		}
	}
}

func TestTelemetryContentDialog_UpdownCycle(t *testing.T) {
	d := NewTelemetryContentDialog("off")      // cursor=0
	d.Update(tea.KeyPressMsg{Code: tea.KeyUp}) // 0 → 2（循环）
	if d.cursor != 2 {
		t.Errorf("after up cursor = %d, want 2", d.cursor)
	}
	d.Update(tea.KeyPressMsg{Code: 'j'}) // 2 → 0
	if d.cursor != 0 {
		t.Errorf("after j cursor = %d, want 0", d.cursor)
	}
	d.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if d.cursor != 1 {
		t.Errorf("after down cursor = %d, want 1", d.cursor)
	}
	d.Update(tea.KeyPressMsg{Code: 'k'})
	if d.cursor != 0 {
		t.Errorf("after k cursor = %d, want 0", d.cursor)
	}
	d.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if d.cursor != 1 {
		t.Errorf("after tab cursor = %d, want 1", d.cursor)
	}
}

func TestTelemetryContentDialog_NumberJump(t *testing.T) {
	d := NewTelemetryContentDialog("off")
	d.Update(tea.KeyPressMsg{Code: '3'})
	if d.cursor != 2 {
		t.Errorf("digit 3 → cursor = %d, want 2", d.cursor)
	}
	// 数字键只移游标，不确认。
	if d.Selected != "" {
		t.Errorf("digit 3 → Selected = %q, want empty", d.Selected)
	}
	// 越界数字不改变游标。
	d.Update(tea.KeyPressMsg{Code: '9'})
	if d.cursor != 2 {
		t.Errorf("digit 9 (out of range) → cursor = %d, want 2 (unchanged)", d.cursor)
	}
}

func TestTelemetryContentDialog_SizeGuard(t *testing.T) {
	d := NewTelemetryContentDialog("off")
	d.SetBounds(39, 30)
	if out := d.View(); out != "" {
		t.Errorf("width 39: expected empty view (guard <40), got content")
	}
	d.SetBounds(120, 7)
	if out := d.View(); out != "" {
		t.Errorf("height 7: expected empty view (guard <8), got content")
	}
	d.SetBounds(120, 30)
	out := stripANSICodes(d.View())
	for _, want := range []string{"Telemetry Trace Content", "CURRENT: off", "off", "ref", "full", "✓ CURRENT"} {
		if !strings.Contains(out, want) {
			t.Errorf("view missing %q\n%s", want, out)
		}
	}
}

// TestTelemetryContentDialog_MovementIgnoredAfterSelection：选中后移动游标不影响已选值。
func TestTelemetryContentDialog_MovementIgnoredAfterSelection(t *testing.T) {
	d := NewTelemetryContentDialog("ref")
	d.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	d.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if d.Selected != "ref" {
		t.Errorf("Selected = %q, want ref (unchanged after cursor move)", d.Selected)
	}
}

// TestTelemetryContentDialog_WidthMatrix 多种宽度下折行/截断不超过宽度预算。
func TestTelemetryContentDialog_WidthMatrix(t *testing.T) {
	for _, w := range []int{40, 60, 80, 100, 120, 200} {
		d := NewTelemetryContentDialog("full")
		d.SetBounds(w, 24)
		for _, line := range strings.Split(stripANSICodes(d.View()), "\n") {
			if lw := lipgloss.Width(line); lw > w {
				t.Errorf("(w=%d) line exceeds width: %d cells: %q", w, lw, line)
			}
		}
	}
}
