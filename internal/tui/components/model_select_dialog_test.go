package components

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func testModelOptions(n int) []ModelOption {
	base := []ModelOption{
		{Provider: "autodl_glm53flash", Model: "GLM-5.3-flash", Context: 516000},
		{Provider: "autodl_dsv41_flash", Model: "DeepSeek-V4.1-Flash", Context: 516000},
		{Provider: "localai", Model: "Qwen3.8-27B-GSQ-RCO", Context: 126000},
		{Provider: "qn_dsv4_flash", Model: "deepseek/deepseek-v4-flash", Context: 1000000},
		{Provider: "qn_glm51", Model: "z-ai/glm-5.1", Context: 200000},
		{Provider: "siliconflow_ds4_flash", Model: "deepseek-ai/DeepSeek-V4-Flash", Context: 1000000},
		{Provider: "siliconflow_dsv32", Model: "deepseek-ai/DeepSeek-V3.2", Context: 128000},
		{Provider: "siliconflow_qwen35a3b", Model: "Qwen/Qwen3.5-35B-A3B", Context: 216000},
		{Provider: "private_endpoint", Model: "my-custom-llm-v2", Context: 0},
	}
	if n <= len(base) {
		return base[:n]
	}
	opts := append([]ModelOption{}, base...)
	for i := len(base); i < n; i++ {
		opts = append(opts, ModelOption{Provider: "extra_provider_" + string(rune('a'+i-len(base))), Model: "extra-model", Context: 32768})
	}
	return opts
}

func TestModelSelectDialog_ShowsContextSize(t *testing.T) {
	d := NewModelSelectDialog(testModelOptions(9), "")
	d.SetBounds(120, 30)
	out := stripANSICodes(d.View())

	for _, want := range []string{"CONTEXT", "516.0k", "1.0m", "200.0k", "128.0k", "216.0k", "126.0k"} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered dialog missing %q\n%s", want, out)
		}
	}
	privateRow := lineContaining(out, "my-custom-llm-v2")
	if strings.Count(privateRow, "-") < 4 {
		t.Errorf("unknown context should render as \"-\", got %q", privateRow)
	}
	if strings.Contains(out, "ACTIVE") {
		t.Errorf("no active provider configured, badge should be absent\n%s", out)
	}
}

func TestModelSelectDialog_InitialCursorOnActive(t *testing.T) {
	d := NewModelSelectDialog(testModelOptions(9), "qn_glm51")
	if d.cursor != 4 {
		t.Errorf("cursor = %d, want 4 (qn_glm51 的下标)", d.cursor)
	}
	d.SetBounds(120, 30)
	if !strings.Contains(stripANSICodes(d.View()), "✓ ACTIVE") {
		t.Error("active provider should carry the ACTIVE badge")
	}

	if got := NewModelSelectDialog(testModelOptions(9), "nope").cursor; got != 0 {
		t.Errorf("cursor for unknown provider = %d, want 0", got)
	}
}

func TestModelSelectDialog_ScrollWindowMath(t *testing.T) {
	const count = 20
	d := NewModelSelectDialog(testModelOptions(count), "")
	d.SetBounds(100, 16)

	rows, showMore := d.listRows()
	if rows >= count {
		t.Fatalf("listRows() = %d, want < %d so scrolling kicks in", rows, count)
	}
	if !showMore {
		t.Error("listRows() showMore = false, want true for a clipped list")
	}

	for i := 0; i < count-1; i++ {
		d.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	if d.cursor != count-1 {
		t.Fatalf("cursor = %d, want %d", d.cursor, count-1)
	}

	start, end := d.scrollWindow(rows)
	if start != count-rows {
		t.Errorf("scrollWindow start = %d, want %d", start, count-rows)
	}
	if end != count {
		t.Errorf("scrollWindow end = %d, want %d", end, count)
	}
}

func TestEllipsize(t *testing.T) {
	tests := []struct {
		in   string
		w    int
		want string
	}{
		{"abc", 6, "abc   "},
		{"abcdef", 6, "abcdef"},
		{"abcdefgh", 6, "abc…gh"},
		{"abc", 0, ""},
		{"", 3, "   "},
		{"siliconflow_ds4_flash", 15, "silicon…4_flash"},
		{"siliconflow_dsv32", 15, "silicon…w_dsv32"},
	}
	for _, tt := range tests {
		if got := ellipsize(tt.in, tt.w); got != tt.want {
			t.Errorf("ellipsize(%q, %d) = %q, want %q", tt.in, tt.w, got, tt.want)
		}
		if tt.w > 0 && lipgloss.Width(ellipsize(tt.in, tt.w)) != tt.w {
			t.Errorf("ellipsize(%q, %d) width = %d, want %d", tt.in, tt.w, lipgloss.Width(ellipsize(tt.in, tt.w)), tt.w)
		}
	}
}

func TestAllocateColumns(t *testing.T) {
	if p, m := allocateColumns(60, 20, 30); p != 20 || m != 30 {
		t.Errorf("allocateColumns(60,20,30) = %d,%d want 20,30", p, m)
	}
	p, m := allocateColumns(50, 80, 80)
	if p+m > 50 {
		t.Errorf("allocateColumns(50,80,80) = %d,%d exceeds 50", p, m)
	}
	if p < 6 || m < 6 {
		t.Errorf("allocateColumns(50,80,80) = %d,%d below the 6-cell floor", p, m)
	}
}

func TestModelSelectDialog_PersistFlag(t *testing.T) {
	newDialog := func() *ModelSelectDialog {
		d := NewModelSelectDialog(testModelOptions(9), "")
		d.SetBounds(120, 30)
		return d
	}

	t.Run("空格确认→Persist=true", func(t *testing.T) {
		d := newDialog()
		d.Update(tea.KeyPressMsg{Code: ' '})
		if d.Selected != "autodl_glm53flash" || !d.Persist {
			t.Errorf("space: Selected = %q, Persist = %v, want %q / true",
				d.Selected, d.Persist, "autodl_glm53flash")
		}
	})

	t.Run("Enter确认→Persist=false", func(t *testing.T) {
		d := newDialog()
		d.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if d.Selected != "autodl_glm53flash" || d.Persist {
			t.Errorf("enter: Selected = %q, Persist = %v, want %q / false",
				d.Selected, d.Persist, "autodl_glm53flash")
		}
	})

	t.Run("数字直选→Persist=false", func(t *testing.T) {
		d := newDialog()
		d.Update(tea.KeyPressMsg{Code: '5'})
		if d.Selected != "qn_glm51" || d.Persist {
			t.Errorf("digit: Selected = %q, Persist = %v, want %q / false",
				d.Selected, d.Persist, "qn_glm51")
		}
	})

	t.Run("Esc取消→Persist=false", func(t *testing.T) {
		d := newDialog()
		d.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		if d.Selected != "" || d.Persist {
			t.Errorf("esc: Selected = %q, Persist = %v, want \"\" / false", d.Selected, d.Persist)
		}
	})
}

var modelHintSegments = map[string]bool{
	"esc cancel": true, "⏎ select": true, "space save": true,
	"1-9 jump": true, "j/k ↑/↓ move": true, "esc": true,
}

func TestModelDialogHint(t *testing.T) {
	if multi := stripANSICodes(modelDialogHint(100, true)); !strings.Contains(multi, "1-9 jump") ||
		!strings.Contains(multi, "space save") || !strings.HasPrefix(multi, "esc") {
		t.Errorf("wide multi hint 缺段或顺序不对: %q", multi)
	}
	single := stripANSICodes(modelDialogHint(100, false))
	if strings.Contains(single, "1-9 jump") {
		t.Errorf("单 provider 时不该宣传数字键: %q", single)
	}
	if !strings.Contains(single, "space save") {
		t.Errorf("single hint missing Space save: %q", single)
	}
	for _, budget := range []int{8, 12, 20, 30, 44, 60, 100} {
		got := modelDialogHint(budget, true)
		if w := lipgloss.Width(got); w > budget {
			t.Errorf("budget=%d: 提示条宽 %d，超预算（旧梯子就是死在这）: %q", budget, w, stripANSICodes(got))
		}
		plain := stripANSICodes(got)
		if budget >= 11 && !strings.HasPrefix(plain, "esc") {
			t.Errorf("budget=%d: 第一段不再是 esc → %q", budget, plain)
		}
		for _, seg := range strings.Split(plain, " · ") {
			if !modelHintSegments[seg] {
				t.Errorf("budget=%d: 出现没有整段声明过的提示段 %q → %q", budget, seg, plain)
			}
		}
	}
}
