package components

import (
	"regexp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func stripANSICodes(s string) string { return ansiRE.ReplaceAllString(s, "") }

type selectProbe struct {
	key      func(rune)
	cursor   func() int
	selected func() string

	items int

	labelAt func(i int) string

	digit rune

	small    func() *selectProbe
	badDigit rune

	hint func(innerWidth int) string

	persisted func() bool

	hasEndKeys bool

	hasTabKey bool

	digitSelects bool
}

func runSelectDialogKeyContract(t *testing.T, name string, build func() *selectProbe) {
	t.Helper()

	t.Run("j_k_与方向键移动", func(t *testing.T) {
		n := build()
		n.key('j')
		if got := n.cursor(); got != 1 {
			t.Errorf("%s: after j cursor = %d, want 1", name, got)
		}
		n.key(tea.KeyDown)
		if got := n.cursor(); got != 2 {
			t.Errorf("%s: after down cursor = %d, want 2", name, got)
		}
		n.key('k')
		if got := n.cursor(); got != 1 {
			t.Errorf("%s: after k cursor = %d, want 1", name, got)
		}
		n.key(tea.KeyUp)
		if got := n.cursor(); got != 0 {
			t.Errorf("%s: after up cursor = %d, want 0", name, got)
		}
	})

	t.Run("首尾相接", func(t *testing.T) {
		n := build()
		n.key('k')

		if got := n.cursor(); got != n.items-1 {
			t.Errorf("%s: wrap up cursor = %d, want %d", name, got, n.items-1)
		}
		n.key('j')

		if got := n.cursor(); got != 0 {
			t.Errorf("%s: wrap down cursor = %d, want 0", name, got)
		}
	})

	if probe := build(); probe.hasEndKeys {
		t.Run("g_G跳转首尾", func(t *testing.T) {
			n := build()
			n.key('G')
			if got := n.cursor(); got != n.items-1 {
				t.Errorf("%s: G cursor = %d, want %d", name, got, n.items-1)
			}
			n.key('g')
			if got := n.cursor(); got != 0 {
				t.Errorf("%s: g cursor = %d, want 0", name, got)
			}
		})
	} else {
		t.Run("不支持的g_G不动游标", func(t *testing.T) {
			n := build()
			n.key('G')
			n.key('g')
			if got := n.cursor(); got != 0 {
				t.Errorf("%s: unsupported g/G moved cursor to %d, want 0", name, got)
			}
		})
	}

	if probe := build(); probe.hasTabKey {
		t.Run("tab向下循环", func(t *testing.T) {
			n := build()
			n.key(tea.KeyTab)
			if got := n.cursor(); got != 1 {
				t.Errorf("%s: after tab cursor = %d, want 1", name, got)
			}
		})
	}

	t.Run("方向键与Enter确认", func(t *testing.T) {
		n := build()
		n.key(tea.KeyDown)
		n.key(tea.KeyEnter)
		if got := n.selected(); got != n.labelAt(1) {
			t.Errorf("%s: down+Enter Selected = %q, want %q", name, got, n.labelAt(1))
		}
	})

	t.Run("数字键直选", func(t *testing.T) {
		n := build()
		n.key(n.digit)
		want := int(n.digit - '1')
		if got := n.cursor(); got != want {
			t.Errorf("%s: digit %c cursor = %d, want %d", name, n.digit, got, want)
		}
		if n.digitSelects {
			if got := n.selected(); got != n.labelAt(want) {
				t.Errorf("%s: digit %c Selected = %q, want %q", name, n.digit, got, n.labelAt(want))
			}
		}
	})

	t.Run("越界数字键忽略", func(t *testing.T) {
		n := build()
		if n.small != nil {
			n = n.small()
		}
		start := n.cursor()
		n.key(n.badDigit)
		if got := n.cursor(); got != start {
			t.Errorf("%s: out-of-range digit %c moved cursor %d → %d", name, n.badDigit, start, got)
		}
		if n.digitSelects && n.selected() != "" {
			t.Errorf("%s: out-of-range digit must not select, Selected = %q", name, n.selected())
		}
	})

	t.Run("Esc取消", func(t *testing.T) {
		n := build()
		n.key(n.digit)
		n.key(tea.KeyEscape)
		if got := n.selected(); got != "" {
			t.Errorf("%s: after Esc Selected = %q, want empty", name, got)
		}
	})
}

type listDialog interface {
	SetBounds(w, h int)
	View() string
	Update(tea.Msg) (Component, tea.Cmd)
}

func runListDialogRenderContract(t *testing.T, name string,
	newList func(count int) listDialog, label func(count, i int) string) {
	t.Helper()

	t.Run("FitsTerminal", func(t *testing.T) {
		for _, count := range []int{1, 3, 9, 15, 20, 24, 40} {
			for _, size := range [][2]int{{120, 40}, {120, 30}, {100, 24}, {80, 20}, {60, 16}, {44, 12}} {
				w, h := size[0], size[1]
				d := newList(count)
				d.SetBounds(w, h)
				out := d.View()
				if out == "" {
					continue

				}
				if got := lipgloss.Height(out); got > h {
					t.Errorf("%s entries=%d size=%dx%d: rendered height %d exceeds terminal height %d", name, count, w, h, got, h)
				}
				if got := lipgloss.Width(out); got > w {
					t.Errorf("%s entries=%d size=%dx%d: rendered width %d exceeds terminal width %d", name, count, w, h, got, w)
				}
			}
		}
	})

	t.Run("滚动到末行可见", func(t *testing.T) {
		const count = 24
		d := newList(count)
		d.SetBounds(100, 16)
		for i := 0; i < count-1; i++ {
			d.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		}
		out := stripANSICodes(d.View())
		if out == "" {
			t.Fatalf("%s: view empty at 100x16", name)
		}
		if want := label(count, count-1); !strings.Contains(out, want) {
			t.Errorf("%s: cursor row %q not visible after scrolling to the end\n%s", name, want, out)
		}
		if !strings.Contains(out, "more") {
			t.Errorf("%s: expected a scroll indicator\n%s", name, out)
		}
	})

	t.Run("单条目无滚动提示", func(t *testing.T) {
		d := newList(1)
		d.SetBounds(100, 24)
		out := stripANSICodes(d.View())
		if out == "" {
			t.Fatalf("%s: single-entry view empty at 100x24", name)
		}
		if !strings.Contains(out, label(1, 0)) {
			t.Errorf("%s: single entry should still render its name %q\n%s", name, label(1, 0), out)
		}
		if strings.Contains(out, "more") {
			t.Errorf("%s: single entry should not render a scroll indicator\n%s", name, out)
		}
		if strings.Contains(out, "1-9 jump") {
			t.Errorf("%s: single entry should not advertise number-key jump\n%s", name, out)
		}
	})

	t.Run("空列表与小终端", func(t *testing.T) {
		d := newList(0)
		if got := d.View(); got != "" {
			t.Errorf("%s: empty list before SetBounds = %q, want \"\"", name, got)
		}
		d.SetBounds(120, 30)
		if got := d.View(); got != "" {
			t.Errorf("%s: empty list = %q, want \"\"", name, got)
		}
		d.Update(tea.KeyPressMsg{Code: 'j'})
		d.Update(tea.KeyPressMsg{Code: 'G'})

		small := newList(3)
		small.SetBounds(20, 30)
		if got := small.View(); got != "" {
			t.Errorf("%s: narrow terminal = %q, want \"\"", name, got)
		}
	})
}

func TestSelectDialogs_KeyContract(t *testing.T) {
	agentTargets := []string{"global", "director", "coding", "repo", "chat", "meta", "devops", "browser", "deepthinking"}
	modelProviders := []string{
		"autodl_glm53flash", "autodl_dsv41_flash", "localai", "qn_dsv4_flash", "qn_glm51",
		"siliconflow_ds4_flash", "siliconflow_dsv32", "siliconflow_qwen35a3b", "private_endpoint",
	}
	timeoutValues := []string{"1m", "5m", "10m", "30m"}

	var agentProbe func(entries []ConfigEntry, labels []string, digit rune) *selectProbe
	agentProbe = func(entries []ConfigEntry, labels []string, digit rune) *selectProbe {
		d := NewAgentSelectDialog(entries)
		d.SetBounds(120, 30)
		p := &selectProbe{
			key:          func(r rune) { d.Update(tea.KeyPressMsg{Code: r}) },
			cursor:       func() int { return d.cursor },
			selected:     func() string { return d.Selected },
			items:        len(labels),
			labelAt:      func(i int) string { return labels[i] },
			digit:        digit,
			badDigit:     '7',
			hasEndKeys:   true,
			digitSelects: true,
			hint:         func(w int) string { return dialogHint(w, true) },
		}
		if digit == '9' {
			p.small = func() *selectProbe { return agentProbe(testConfigEntries(3), nil, 0) }
		}
		return p
	}
	var modelProbe func(opts []ModelOption, labels []string, digit rune) *selectProbe
	modelProbe = func(opts []ModelOption, labels []string, digit rune) *selectProbe {
		d := NewModelSelectDialog(opts, "")
		d.SetBounds(120, 30)
		p := &selectProbe{
			key:          func(r rune) { d.Update(tea.KeyPressMsg{Code: r}) },
			cursor:       func() int { return d.cursor },
			selected:     func() string { return d.Selected },
			items:        len(labels),
			labelAt:      func(i int) string { return labels[i] },
			digit:        digit,
			badDigit:     '7',
			hasEndKeys:   true,
			digitSelects: true,
			hint:         func(w int) string { return modelDialogHint(w, true) },
			persisted:    func() bool { return d.Persist },
		}
		if digit == '5' {
			p.small = func() *selectProbe { return modelProbe(testModelOptions(3), nil, 0) }
		}
		return p
	}
	timeoutProbe := func() *selectProbe {
		d := NewLLMTimeoutDialog(timeoutInfo())
		d.cursor = 0

		return &selectProbe{
			key:      func(r rune) { d.Update(tea.KeyPressMsg{Code: r}) },
			cursor:   func() int { return d.cursor },
			selected: func() string { return d.Selected },
			items:    len(timeoutValues),
			labelAt:  func(i int) string { return timeoutValues[i] },
			digit:    '3',

			badDigit:  '9',
			hasTabKey: true,
			hint:      timeoutDialogHint,
			persisted: func() bool { return d.Persist },
		}
	}

	t.Run("AgentSelectDialog", func(t *testing.T) {
		runSelectDialogKeyContract(t, "agent", func() *selectProbe {
			return agentProbe(testConfigEntries(9), agentTargets, '9')
		})
		runSelectDialogHintContract(t, "agent", func() *selectProbe {
			return agentProbe(testConfigEntries(9), agentTargets, '9')
		})
	})
	t.Run("ModelSelectDialog", func(t *testing.T) {
		runSelectDialogKeyContract(t, "model", func() *selectProbe {
			return modelProbe(testModelOptions(9), modelProviders, '5')
		})
		runSelectDialogHintContract(t, "model", func() *selectProbe {
			return modelProbe(testModelOptions(9), modelProviders, '5')
		})
	})
	t.Run("LLMTimeoutDialog", func(t *testing.T) {
		runSelectDialogKeyContract(t, "timeout", timeoutProbe)
		runSelectDialogHintContract(t, "timeout", timeoutProbe)
	})
	t.Run("CompressionDialogHint", func(t *testing.T) {
		runSelectDialogHintContract(t, "compression", func() *selectProbe {
			return &selectProbe{hint: compressionDialogHint}
		})
	})
}

func TestListDialogs_RenderContract(t *testing.T) {
	t.Run("AgentSelectDialog", func(t *testing.T) {
		runListDialogRenderContract(t, "agent",
			func(count int) listDialog {
				return NewAgentSelectDialog(testConfigEntries(count))
			},
			func(count, i int) string { return testConfigEntries(count)[i].Target })
	})
	t.Run("ModelSelectDialog", func(t *testing.T) {
		runListDialogRenderContract(t, "model",
			func(count int) listDialog {
				return NewModelSelectDialog(testModelOptions(count), "")
			},
			func(count, i int) string { return testModelOptions(count)[i].Provider })
	})
}

func runSelectDialogHintContract(t *testing.T, name string, build func() *selectProbe) {
	t.Helper()
	probe := build()
	if probe.hint == nil {
		t.Fatalf("%s: 没有接进提示条契约（hint 为空）", name)
	}
	for _, budget := range []int{20, 24, 30, 40, 44, 60, 80, 100, 120} {
		got := probe.hint(budget)
		plain := stripANSICodes(got)
		if plain == "" {
			continue
		}
		if w := lipgloss.Width(got); w > budget {
			t.Errorf("%s budget=%d: 提示条宽 %d 超预算：%q", name, budget, w, plain)
		}
		segs := strings.Split(plain, " · ")
		if !strings.HasPrefix(segs[0], "esc") {
			t.Errorf("%s budget=%d: 第一段不是退出键：%q", name, budget, plain)
		}
		for _, seg := range segs {
			if seg == "" {
				t.Errorf("%s budget=%d: 出现空段（半截分隔符）：%q", name, budget, plain)
			}
			if r := strings.TrimSpace(seg); strings.HasSuffix(r, " ") || strings.HasPrefix(r, " ") {
				t.Errorf("%s budget=%d: 段内有悬空空白：%q", name, budget, seg)
			}
		}
	}
	if probe.persisted != nil {
		full := stripANSICodes(probe.hint(200))
		if strings.Contains(full, "space") {
			n := build()
			n.key(' ')
			if !n.persisted() {
				t.Errorf("%s: 提示写着 space save，按下去 Persist 却没变", name)
			}
			n2 := build()
			n2.key(tea.KeyEnter)
			if n2.persisted() {
				t.Errorf("%s: Enter 不该顺手持久化（space 才是保存到配置）", name)
			}
		}
	}
}
