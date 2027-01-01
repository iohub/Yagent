package components

//
//
//

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func profileKeyMsg(key string) tea.KeyMsg {
	switch key {
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "end":
		return tea.KeyPressMsg{Code: tea.KeyEnd}
	default:
		r := []rune(key)
		return tea.KeyPressMsg{Code: r[0], Text: key}
	}
}

func profileOptionsForTest(names ...string) []ProfileOption {
	opts := make([]ProfileOption, 0, len(names))
	for i, name := range names {
		opts = append(opts, ProfileOption{
			Name:   name,
			Path:   "/home/u/.yagent/config/" + name + ".toml",
			Active: i == 0,
		})
	}
	return opts
}

func TestProfileSelectDialogDigitOutOfRange(t *testing.T) {
	t.Run("single row ignores every out of range digit", func(t *testing.T) {
		d := NewProfileSelectDialog(profileOptionsForTest("default"), LanguageEn)
		d.SetBounds(100, 30)

		for _, key := range []string{"5", "9", "2"} {
			d.Update(profileKeyMsg(key))
			if d.Confirmed || d.Selected != "" {
				t.Fatalf("key %q selected %q (confirmed=%v) on a 1-row list, want no-op",
					key, d.Selected, d.Confirmed)
			}
			if d.cursor != 0 {
				t.Errorf("key %q moved cursor to %d, want 0", key, d.cursor)
			}
		}
	})

	t.Run("in range digit confirms", func(t *testing.T) {
		d := NewProfileSelectDialog(profileOptionsForTest("default", "work"), LanguageEn)
		d.SetBounds(100, 30)

		d.Update(profileKeyMsg("3"))

		if d.Confirmed {
			t.Fatalf("key 3 confirmed %q on a 2-row list, want no-op", d.Selected)
		}

		d.Update(profileKeyMsg("2"))
		if !d.Confirmed || d.Selected != "work" {
			t.Errorf("Selected=%q Confirmed=%v after key 2, want work/true", d.Selected, d.Confirmed)
		}
	})
}

func TestProfileSelectDialogEmptyListIsSafe(t *testing.T) {
	d := NewProfileSelectDialog(nil, LanguageEn)
	d.SetBounds(100, 30)

	if out := d.View(); out != "" {
		t.Errorf("empty list rendered %d bytes, want the empty string:\n%s", len(out), out)
	}

	for _, key := range []string{"down", "up", "j", "k", "enter", "end", "G", "5"} {
		d.Update(profileKeyMsg(key))
		if d.cursor != 0 {
			t.Fatalf("key %q left cursor at %d on an empty list, want 0", key, d.cursor)
		}
		if d.Confirmed || d.Selected != "" {
			t.Fatalf("key %q confirmed %q on an empty list, want no-op", key, d.Selected)
		}
	}

	if _, cmd := d.Update(profileKeyMsg("enter")); cmd != nil {
		t.Errorf("enter on an empty list returned cmd %v, want nil", cmd)
	}
}

func TestProfileSelectDialogEscCancels(t *testing.T) {
	for _, key := range []string{"esc", "q", "Q"} {
		t.Run(key, func(t *testing.T) {
			d := NewProfileSelectDialog(profileOptionsForTest("default", "work"), LanguageEn)
			d.SetBounds(100, 30)

			d.Update(profileKeyMsg("enter"))

			if !d.Confirmed || d.Selected != "default" {
				t.Fatalf("precondition: Selected=%q Confirmed=%v, want default/true", d.Selected, d.Confirmed)
			}

			_, cmd := d.Update(profileKeyMsg(key))
			if cmd != nil {
				t.Errorf("%s returned cmd %v, want nil (只有 ctrl+c 才退出)", key, cmd)
			}
			if d.Confirmed {
				t.Errorf("%s left Confirmed=true, want false", key)
			}
			if d.Selected != "" {
				t.Errorf("%s left Selected=%q, want the empty string", key, d.Selected)
			}
		})
	}
}

func TestProfileSelectDialogLongNameFitsNarrowTerminal(t *testing.T) {
	longName := strings.Repeat("a", 63)
	opts := []ProfileOption{
		{Name: longName, Path: "/home/u/.yagent/config/" + longName + ".toml", Active: true},
		{Name: "work", Path: "/home/u/.yagent/config/work.toml"},
	}

	for _, width := range []int{40, 60, 100, 200} {
		d := NewProfileSelectDialog(opts, LanguageEn)
		d.SetBounds(width, 30)

		out := stripANSICodes(d.View())
		if out == "" {
			t.Fatalf("width=%d: rendered nothing, want a dialog", width)
		}
		for _, line := range strings.Split(out, "\n") {
			if got := lipgloss.Width(line); got > width {
				t.Fatalf("width=%d: a line is %d cells wide, want <= %d:\n%s", width, got, width, line)
			}
		}
		if !strings.Contains(out, "…") {
			t.Errorf("width=%d: long name was not ellipsized:\n%s", width, out)
		}
		if !strings.Contains(out, "work") {
			t.Errorf("width=%d: the short row disappeared:\n%s", width, out)
		}
	}
}

func TestProfileSelectDialogUnsetBoundsRendersNothing(t *testing.T) {
	d := NewProfileSelectDialog(profileOptionsForTest("default"), LanguageEn)
	if out := d.View(); out != "" {
		t.Errorf("View() before SetBounds = %d bytes, want the empty string", len(out))
	}
	if w, h := d.Bounds(); w != 0 || h != 0 {
		t.Errorf("Bounds() = (%d,%d), want (0,0) before SetBounds", w, h)
	}

	d.SetBounds(39, 30)
	if out := d.View(); out != "" {
		t.Errorf("width=39 rendered %d bytes, want nothing (guard is width<40)", len(out))
	}
	d.SetBounds(40, 4)
	if out := d.View(); out != "" {
		t.Errorf("height=4 rendered %d bytes, want nothing (guard is height<5)", len(out))
	}
	d.SetBounds(40, 5)
	if out := d.View(); out == "" {
		t.Error("width=40 height=5 rendered nothing, want the minimal dialog")
	}
}

func TestProfileSelectDialogCursorStartsOnActiveRow(t *testing.T) {
	opts := []ProfileOption{
		{Name: "default", Path: "/h/config.toml"},
		{Name: "work", Path: "/h/work.toml", Active: true},
		{Name: "infra", Path: "/h/infra.toml"},
	}
	if d := NewProfileSelectDialog(opts, LanguageEn); d.cursor != 1 {
		t.Errorf("cursor = %d, want 1 (the active row)", d.cursor)
	}

	noActive := []ProfileOption{
		{Name: "default", Path: "/h/config.toml"},
		{Name: "work", Path: "/h/work.toml"},
	}
	if d := NewProfileSelectDialog(noActive, LanguageEn); d.cursor != 0 {
		t.Errorf("cursor = %d with no active row, want 0", d.cursor)
	}
}

const profileLongPath = "/Users/someverylongusername/Library/Preferences/yagent/config/config.toml"

func profileLineContaining(rendered, sub string) (string, bool) {
	for _, line := range strings.Split(rendered, "\n") {
		if strings.Contains(line, sub) {
			return line, true
		}
	}
	return "", false
}

func TestProfileSelectDialogNotCreatedNoteIsNeverEllipsized(t *testing.T) {
	opts := []ProfileOption{
		{Name: "default", Path: profileLongPath, Active: true, NotCreated: true},
		{Name: "work", Path: "/home/u/.yagent/config/work.toml"},
	}

	for _, width := range []int{40, 60, 88, 200} {
		d := NewProfileSelectDialog(opts, LanguageEn)
		d.SetBounds(width, 20)

		out := stripANSICodes(d.View())
		if out == "" {
			t.Fatalf("width=%d: rendered nothing, want a dialog", width)
		}
		for _, line := range strings.Split(out, "\n") {
			if got := lipgloss.Width(line); got > width {
				t.Fatalf("width=%d: a line is %d cells wide, want <= %d:\n%s", width, got, width, line)
			}
		}

		noteLine, ok := profileLineContaining(out, "not created yet")
		if !ok {
			t.Fatalf("width=%d: 完整的 \"not created yet\" 不在渲染结果里（标注又被切了）:\n%s", width, out)
		}
		if strings.Contains(noteLine, "…") {
			t.Errorf("width=%d: 标注行被省略了，want 完整标注:\n%s", width, noteLine)
		}

		switch {
		case width >= 60:
			if !strings.Contains(noteLine, "not created yet — run yagent setup") {
				t.Errorf("width=%d: 标注不完整，want \"not created yet — run yagent setup\":\n%s", width, noteLine)
			}
		default:
			if strings.Contains(out, "run yagent setup") {
				t.Errorf("width=%d: 后半句放不下时应整段丢弃，而不是显示一部分:\n%s", width, out)
			}
		}
	}
}

func TestProfileSelectDialogNotCreatedNoteOwnsItsLine(t *testing.T) {
	opts := []ProfileOption{{Name: "default", Path: profileLongPath, Active: true, NotCreated: true}}
	d := NewProfileSelectDialog(opts, LanguageEn)
	d.SetBounds(88, 20)

	out := stripANSICodes(d.View())
	lines := strings.Split(out, "\n")
	pathIdx, noteIdx := -1, -1
	for i, line := range lines {
		if pathIdx < 0 && strings.Contains(line, "/Users/") {
			pathIdx = i
		}
		if noteIdx < 0 && strings.Contains(line, "not created yet") {
			noteIdx = i
		}
	}
	if pathIdx < 0 {
		t.Fatalf("路径列不见了:\n%s", out)
	}
	if noteIdx < 0 {
		t.Fatalf("标注不见了:\n%s", out)
	}
	if noteIdx != pathIdx+1 {
		t.Fatalf("标注应在档位行的下一行（path 行 %d，标注行 %d）:\n%s", pathIdx, noteIdx, out)
	}

	if idx := strings.Index(lines[noteIdx], "not created yet"); idx > 0 {
		if prefix := strings.TrimLeft(lines[noteIdx][:idx], " │"); prefix != "" {
			t.Errorf("标注行前面还有别的内容 %q，want 只有边框与缩进:\n%s", prefix, lines[noteIdx])
		}
	}

	if !strings.Contains(lines[pathIdx], "…") {
		t.Errorf("超长路径没有被省略（省略失效了）:\n%s", lines[pathIdx])
	}
}

func TestProfileSelectDialogNotCreatedNoteFitsHeightBudget(t *testing.T) {
	opts := make([]ProfileOption, 0, 6)
	for i := 0; i < 6; i++ {
		opts = append(opts, ProfileOption{Name: fmt.Sprintf("p%d", i), Path: "/h/p.toml"})
	}
	opts[0].NotCreated = true

	for height := 12; height <= 26; height++ {
		d := NewProfileSelectDialog(opts, LanguageEn)
		d.SetBounds(88, height)
		out := stripANSICodes(d.View())
		if !strings.Contains(out, "not created yet") {
			t.Fatalf("height=%d: 标注没渲染出来，这条闸门就成了摆设:\n%s", height, out)
		}
		if got := lipgloss.Height(out); got > height {
			t.Fatalf("height=%d: 渲染 %d 行，比终端高 —— 标注行没进高度预算:\n%s", height, got, out)
		}
	}

	for i := range opts {
		opts[i].NotCreated = false
	}
	d := NewProfileSelectDialog(opts, LanguageEn)
	d.SetBounds(88, 16)
	if out := stripANSICodes(d.View()); lipgloss.Height(out) > 16 {
		t.Fatalf("对照组（无标注）在 16 行终端里渲染 %d 行:\n%s", lipgloss.Height(out), out)
	}
}

func TestProfileSelectDialogNotCreatedNoteFollowsLanguage(t *testing.T) {
	opts := []ProfileOption{{Name: "default", Path: "/h/config.toml", Active: true, NotCreated: true}}

	for _, tc := range []struct {
		lang Language
		want string
	}{
		{LanguageEn, "not created yet — run yagent setup"},
		{LanguageZh, "尚未创建 — 运行 yagent setup"},
	} {
		d := NewProfileSelectDialog(opts, tc.lang)
		d.SetBounds(88, 20)
		if out := stripANSICodes(d.View()); !strings.Contains(out, tc.want) {
			t.Errorf("lang=%v: 缺完整标注 %q:\n%s", tc.lang, tc.want, out)
		}
	}
}
