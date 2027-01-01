package components

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func compressionInfo(threshold, keepTokens int) CompressionInfo {
	return CompressionInfo{
		Fields: []CompressionField{
			{Key: "context_compression_threshold", Placeholder: "256000", Hint: "empty = auto from model window"},
			{Key: "tool_result_keep_tokens", Placeholder: "200", Hint: "empty = code default (200)"},
		},
		Threshold:  threshold,
		KeepTokens: keepTokens,
	}
}

func keyRune(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Text: string(r)} }

func TestCompressionDialog_PrefillsFromCurrentValues(t *testing.T) {
	d := NewCompressionDialog(compressionInfo(0, 500))
	if got := d.inputs[0].Value(); got != "" {
		t.Errorf("未设的阈值格 = %q, want 空框", got)
	}
	if got := d.inputs[1].Value(); got != "500" {
		t.Errorf("keep tokens 格 = %q, want 500", got)
	}

	d2 := NewCompressionDialog(compressionInfo(300000, 0))
	if got := d2.inputs[0].Value(); got != "300000" {
		t.Errorf("阈值格 = %q, want 300000", got)
	}
	if got := d2.inputs[1].Value(); got != "" {
		t.Errorf("未设的 keep tokens 格 = %q, want 空框", got)
	}
}

func TestCompressionDialog_FiltersNonDigitsKeepsEditing(t *testing.T) {
	d := NewCompressionDialog(compressionInfo(0, 0))
	for _, r := range "2x5" {

		d.Update(keyRune(r))
	}
	if got := d.inputs[0].Value(); got != "25" {
		t.Errorf("输入框 = %q, want 过滤掉字母后的 \"25\"", got)
	}
	d.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if got := d.inputs[0].Value(); got != "2" {
		t.Errorf("退格后 = %q, want \"2\"（过滤把编辑键一起拦掉了）", got)
	}
}

func TestCompressionDialog_RowNavigation(t *testing.T) {
	d := NewCompressionDialog(compressionInfo(0, 0))
	d.Update(keyRune('j'))
	if d.cursor != 1 {
		t.Fatalf("j 之后游标 = %d, want 1", d.cursor)
	}
	for _, r := range "500" {
		d.Update(keyRune(r))
	}
	if got := d.inputs[1].Value(); got != "500" {
		t.Errorf("第二格 = %q, want 500（j/k 换行后焦点没跟过去）", got)
	}
	d.Update(keyRune('k'))
	if d.cursor != 0 {
		t.Errorf("k 之后游标 = %d, want 0", d.cursor)
	}
	d.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if d.cursor != 1 {
		t.Errorf("tab 之后游标 = %d, want 1", d.cursor)
	}
	d.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if d.cursor != 0 {
		t.Errorf("末行 down 应绕回首行，游标 = %d", d.cursor)
	}
}

func TestCompressionDialog_EnterSavesBothValues(t *testing.T) {
	d := NewCompressionDialog(compressionInfo(0, 0))
	for _, r := range "300000" {
		d.Update(keyRune(r))
	}
	d.Update(keyRune('j'))
	for _, r := range "500" {
		d.Update(keyRune(r))
	}
	d.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !d.Saved {
		t.Fatal("enter 之后 Saved 仍为 false")
	}
	if d.Threshold != 300000 || d.KeepTokens != 500 {
		t.Errorf("Threshold/KeepTokens = %d/%d, want 300000/500", d.Threshold, d.KeepTokens)
	}

	empty := NewCompressionDialog(compressionInfo(0, 0))
	empty.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !empty.Saved || empty.Threshold != 0 || empty.KeepTokens != 0 {
		t.Errorf("空输入 enter → Saved=%v %d/%d, want true 0/0", empty.Saved, empty.Threshold, empty.KeepTokens)
	}
}

func TestCompressionDialog_EscCancels(t *testing.T) {
	d := NewCompressionDialog(compressionInfo(1000, 500))
	d.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !d.Saved {
		t.Fatal("enter 之后 Saved 应为 true")
	}
	d.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if d.Saved {
		t.Error("Esc 之后 Saved 仍为 true —— 取消被当成了保存")
	}
	for _, r := range []rune{'q', 'Q'} {
		d2 := NewCompressionDialog(compressionInfo(0, 0))
		for _, ch := range "12" {
			d2.Update(keyRune(ch))
		}
		d2.Update(keyRune(r))
		if d2.Saved {
			t.Errorf("%q 之后 Saved = true, want false", r)
		}
	}
}

func TestCompressionDialog_EmptyInputNoPanic(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("空配置下 panic: %v", r)
		}
	}()
	d := NewCompressionDialog(CompressionInfo{})
	for _, k := range []tea.KeyPressMsg{
		{Code: tea.KeyDown}, {Code: tea.KeyUp},
		{Code: 'j'}, {Code: '7'}, {Code: tea.KeyBackspace}, {Code: tea.KeyTab},
		{Code: tea.KeyEnter},
	} {
		d.Update(k)
	}
	if out := d.View(); out != "" {
		t.Errorf("未 SetBounds 的 View = %q, want 空串", out)
	}
	if !d.Saved {
		t.Error("enter 没置 Saved")
	}
	if d.Threshold != 0 || d.KeepTokens != 0 {
		t.Errorf("空 Fields 下取值 = %d/%d, want 0/0", d.Threshold, d.KeepTokens)
	}
}

func TestCompressionDialog_SizeGuard(t *testing.T) {
	d := NewCompressionDialog(compressionInfo(0, 500))
	d.SetBounds(39, 30)
	if out := d.View(); out != "" {
		t.Error("width 39: 期望空视图（守卫 <40），实际有内容")
	}
	d.SetBounds(120, 11)
	if out := d.View(); out != "" {
		t.Error("height 11: 期望空视图（守卫 <12），实际有内容")
	}
	d.SetBounds(120, 30)
	out := stripANSICodes(d.View())
	for _, want := range []string{"Compression Thresholds", "context_compression_threshold", "tool_result_keep_tokens", "next session", "500"} {
		if !strings.Contains(out, want) {
			t.Errorf("view 缺 %q\n%s", want, out)
		}
	}
	firstRow := ""
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "context_compression_threshold") {
			firstRow = line
			break
		}
	}
	if strings.Contains(firstRow, " = 0") {
		t.Errorf("未设的阈值格把 0 画出来了: %q", firstRow)
	}
}

func TestCompressionDialog_WidthMatrix(t *testing.T) {
	for _, w := range []int{40, 48, 60, 80, 100, 120, 200} {
		for _, vals := range [][2]int{{0, 0}, {300000, 500}, {256000, 200}} {
			d := NewCompressionDialog(compressionInfo(vals[0], vals[1]))
			d.SetBounds(w, 24)
			out := d.View()
			if out == "" {
				t.Fatalf("(w=%d) 视图为空", w)
			}
			for _, line := range strings.Split(stripANSICodes(out), "\n") {
				if lw := lipgloss.Width(line); lw > w {
					t.Errorf("(w=%d) 行宽 %d 越界: %q", w, lw, line)
				}
			}
			if h := lipgloss.Height(out); h > 24 {
				t.Errorf("(w=%d) 高度 %d 越界（终端 24 行）", w, h)
			}
		}
	}
}
