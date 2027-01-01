package tui

import (
	"strings"
	"testing"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func seedOverflowBody(m *model) {
	text := strings.TrimSuffix(strings.Repeat(strings.Repeat("x", 400)+"\n", 120), "\n")
	m.viewport.SetContent(text)
	m.updateViewportCache()
}

func runningWithDashboard(m *model) {
	m.taskRunning = true
	m.dashboardCollapsed = false
	m.inputTokens = 500000
	m.outputTokens = 120000
}

func TestBodyWidthIsOneSource(t *testing.T) {
	sizes := []struct{ w, h int }{{120, 40}, {140, 45}, {160, 50}, {200, 60}}
	paths := []struct {
		name string
		run  func(*model)
	}{
		{"resizeViewport", func(m *model) { m.resizeViewport() }},
		{"tab-switch", func(m *model) {
			m.initSessionTabs()
			m.newSessionTabAction()
			m.switchSessionTab(0)
		}},
		{"WindowSizeMsg", func(m *model) {
			m.handleWindowSizeMsg(tea.WindowSizeMsg{Width: m.termWidth, Height: m.termHeight})
		}},
	}

	for _, sz := range sizes {
		for _, p := range paths {
			m := chromeTestModel(t, sz.w, sz.h)
			runningWithDashboard(m)
			seedLog(m, strings.Repeat("log line\n", 200))
			m.View()
			seedOverflowBody(m)

			p.run(m)
			afterSetter := m.viewport.Width()

			content := m.View().Content
			settled := m.viewport.Width()
			if afterSetter != settled {
				t.Errorf("%s path w=%d h=%d: View corrected viewport width %d → %d, 宽度口径不止一处",
					p.name, sz.w, sz.h, afterSetter, settled)
			}
			for i, line := range strings.Split(m.cachedViewportView, "\n") {
				if got := lipgloss.Width(line); got != settled {
					t.Errorf("%s path w=%d h=%d cached body line %d: viewport 交付宽度 %d, 实际 %d\n%q",
						p.name, sz.w, sz.h, i, settled, got, stripANSI(line))
					break
				}
			}

			lines := strings.Split(content, "\n")
			vpHeight := sz.h - m.computeFooterHeight() - tabBarHeight
			if vpHeight < 3 {
				vpHeight = 3
			}
			if len(lines) != sz.h {
				t.Errorf("%s path w=%d h=%d: view has %d lines, want %d\n----\n%s----",
					p.name, sz.w, sz.h, len(lines), sz.h, truncateForTest(stripANSI(content)))
				continue
			}
			for i := tabBarHeight; i < tabBarHeight+vpHeight; i++ {
				if got := lipgloss.Width(lines[i]); got != sz.w {
					t.Errorf("%s path w=%d h=%d composed row %d: width=%d, want %d\n%q",
						p.name, sz.w, sz.h, i, got, sz.w, stripANSI(lines[i]))
				}
			}
		}
	}
}

func TestViewportViewPadsEveryLine(t *testing.T) {
	for _, w := range []int{39, 64, 89, 140} {
		vp := viewport.New(viewport.WithWidth(w), viewport.WithHeight(5))
		vp.SetContent(strings.Repeat("x", 300) + "\nshort")
		lines := strings.Split(vp.View(), "\n")
		if len(lines) != 5 {
			t.Fatalf("width %d: viewport returned %d lines, want 5", w, len(lines))
		}
		for i, line := range lines {
			if got := lipgloss.Width(line); got != w {
				t.Errorf("width %d line %d: width=%d, want %d\n%q", w, i, got, w, line)
			}
		}
	}
}
