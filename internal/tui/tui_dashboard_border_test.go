package tui

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

var ansiRe = regexp.MustCompile(`\x1b\[([0-9;]*)m`)

func stripANSI(s string) string {
	return ansiRe.ReplaceAllString(s, "")
}

func stripANSILines(rows []string) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = stripANSI(r)
	}
	return out
}

func testLang(t *testing.T) {
	t.Helper()
	InitLangManager()
	prev := langManager.currentLang
	langManager.SetLanguage(LangEnglish)
	t.Cleanup(func() { langManager.SetLanguage(prev) })
}

func initLangManager() { InitLangManager() }

func dashboardAgentUsage(name string, in, out, cached, created int64) *AgentTokenUsage {
	return &AgentTokenUsage{
		AgentName:                name,
		InputTokens:              in,
		OutputTokens:             out,
		CacheReadInputTokens:     cached,
		CacheCreationInputTokens: created,
	}
}

func TestDashboardBorder_ExactGeometry(t *testing.T) {
	const width = dashboardPanelWidth // 46

	cases := []struct {
		name               string
		height             int
		build              func() *model
		noBlankPaddingLine bool
	}{
		{
			name:   "running",
			height: 30,
			build: func() *model {
				return &model{
					termWidth:                140,
					termHeight:               40,
					taskRunning:              true,
					inputTokens:              1234000,
					outputTokens:             567000,
					cacheReadInputTokens:     100000,
					cacheCreationInputTokens: 50000,
					tokenUsagePerAgent: map[string]*AgentTokenUsage{
						"Director": dashboardAgentUsage("Director", 500000, 200000, 50000, 20000),
						"Coder":    dashboardAgentUsage("Coder", 300000, 150000, 30000, 10000),
					},
					timelineEntries:    []*TimelineEntry{},
					dashboardCollapsed: false,
				}
			},
		},
		{
			name:   "idle",
			height: 30,
			build: func() *model {
				return &model{
					termWidth:                140,
					termHeight:               40,
					taskRunning:              false,
					inputTokens:              100,
					outputTokens:             50,
					cacheReadInputTokens:     0,
					cacheCreationInputTokens: 0,
					tokenUsagePerAgent:       map[string]*AgentTokenUsage{},
					timelineEntries:          []*TimelineEntry{},
					dashboardCollapsed:       false,
				}
			},
			noBlankPaddingLine: true,
		},
		{
			name:   "overflow",
			height: 15,
			build: func() *model {
				agents := make(map[string]*AgentTokenUsage, 20)
				for i := 0; i < 20; i++ {
					name := fmt.Sprintf("Agent%d", i)
					agents[name] = dashboardAgentUsage(name,
						int64(1000+i*100), int64(500+i*50), int64(100+i*10), int64(50+i*5))
				}
				return &model{
					termWidth:                140,
					termHeight:               40,
					taskRunning:              true,
					inputTokens:              1234000,
					outputTokens:             567000,
					cacheReadInputTokens:     100000,
					cacheCreationInputTokens: 50000,
					tokenUsagePerAgent:       agents,
					timelineEntries:          []*TimelineEntry{},
					dashboardCollapsed:       false,
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testLang(t)
			m := tc.build()

			result := m.renderDashboard(width, tc.height)
			lines := strings.Split(result, "\n")
			if len(lines) != tc.height {
				t.Fatalf("期望 %d 行，实际 %d 行\n----\n%s----", tc.height, len(lines), stripANSI(result))
			}

			if first := stripANSI(lines[0]); !strings.HasPrefix(first, "╭") || !strings.HasSuffix(first, "╮") {
				t.Errorf("首行应是顶边框 ╭…╮，实际 %q", first)
			}
			if last := stripANSI(lines[tc.height-1]); !strings.HasPrefix(last, "╰") || !strings.HasSuffix(last, "╯") {
				t.Errorf("末行应是底边框 ╰…╯，实际 %q", last)
			}

			for i, line := range lines {
				if w := lipgloss.Width(line); w != width {
					t.Errorf("line %d: 期望宽度 %d，实际 %d（content=%q）", i, width, w, stripANSI(line))
				}
				s := stripANSI(line)
				runes := []rune(s)
				if len(runes) == 0 {
					t.Fatalf("line %d: 空行", i)
				}
				if first := string(runes[0]); first != "│" && first != "╭" && first != "╰" {
					t.Errorf("line %d: 期望左边框字符，实际 %q", i, first)
				}
				if l := string(runes[len(runes)-1]); l != "│" && l != "╮" && l != "╯" {
					t.Errorf("line %d: 期望右边框字符，实际 %q", i, l)
				}
				if tc.noBlankPaddingLine && strings.TrimSpace(s) == "" {
					t.Errorf("line %d: 期望带边框的补白行，实际整行空格", i)
				}
			}
		})
	}
}
