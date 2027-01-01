package components

//

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func agentDialog(lang Language) *ResumeDialog {
	d := NewResumeDialog("resume_confirm", "cancelled", "step 37/150", nil, []string{"delegate_coding"}, lang)
	d.SetAgentOption("Resume coding step 37/150")
	d.SetBounds(90, 30)
	return d
}

func TestResumeDialogWithoutAgentOptionKeepsTwoChoices(t *testing.T) {
	d := NewResumeDialog("resume_confirm", "cancelled", "", nil, nil, LanguageEn)
	if got := len(d.options()); got != 2 {
		t.Fatalf("options = %d, want 2（没有落点时必须退回原样）", got)
	}
	d.SelectedIndex = 0
	d.Update(keyPress("enter"))
	if !d.GetConfirmed() || d.Choice() != ResumeChoiceDirector {
		t.Errorf("confirmed=%v choice=%v, want true / director", d.GetConfirmed(), d.Choice())
	}
}

func TestResumeDialogAgentOptionCyclesAllThree(t *testing.T) {
	d := agentDialog(LanguageEn)
	if got := len(d.options()); got != 3 {
		t.Fatalf("options = %d, want 3", got)
	}

	seen := map[ResumeChoice]bool{}
	for i := 0; i < 3; i++ {
		seen[d.Choice()] = true
		d.Update(keyPress("tab"))
	}
	for _, want := range []ResumeChoice{ResumeChoiceAgent, ResumeChoiceDirector, ResumeChoiceBrowse} {
		if !seen[want] {
			t.Errorf("Tab 循环里没有经过 choice %d", want)
		}
	}
	if d.SelectedIndex != 0 {
		t.Errorf("SelectedIndex = %d after a full cycle, want 0", d.SelectedIndex)
	}
}

func TestResumeDialogConfirmedMeaningPerChoice(t *testing.T) {
	cases := []struct {
		name        string
		index       int
		wantConfirm bool
		wantChoice  ResumeChoice
	}{
		{"agent", 0, true, ResumeChoiceAgent},
		{"director", 1, true, ResumeChoiceDirector},
		{"browse", 2, false, ResumeChoiceBrowse},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := agentDialog(LanguageEn)
			d.SelectedIndex = tc.index
			d.Update(keyPress("enter"))
			if d.GetConfirmed() != tc.wantConfirm {
				t.Errorf("Confirmed = %v, want %v", d.GetConfirmed(), tc.wantConfirm)
			}
			if d.Choice() != tc.wantChoice {
				t.Errorf("Choice = %d, want %d", d.Choice(), tc.wantChoice)
			}
		})
	}
}

func TestResumeDialogShortcuts(t *testing.T) {
	d := agentDialog(LanguageEn)
	d.SelectedIndex = 1
	d.Update(keyPress("y"))
	if !d.GetConfirmed() || d.Choice() != ResumeChoiceAgent {
		t.Errorf("y 应当走第一档（从子 Agent 继续），得到 confirmed=%v choice=%d", d.GetConfirmed(), d.Choice())
	}

	d2 := agentDialog(LanguageEn)
	d2.SelectedIndex = 0
	d2.Update(keyPress("esc"))
	if d2.GetConfirmed() || d2.Choice() != ResumeChoiceBrowse {
		t.Errorf("esc 应当是仅浏览，得到 confirmed=%v choice=%d", d2.GetConfirmed(), d2.Choice())
	}
}

func TestResumeDialogChoiceOutOfRangeIsBrowse(t *testing.T) {
	d := agentDialog(LanguageEn)
	for _, idx := range []int{-1, 3, 99} {
		d.SelectedIndex = idx
		if got := d.Choice(); got != ResumeChoiceBrowse {
			t.Errorf("SelectedIndex = %d → choice %d, want browse", idx, got)
		}
	}
}

func TestResumeDialogRendersAllThreeAtNarrowWidths(t *testing.T) {
	for _, width := range []int{48, 60, 72, 120} {
		d := agentDialog(LanguageEn)
		d.SetBounds(width, 20)
		view := d.View()
		for _, want := range []string{"Resume coding step 37/150", "Resume", "Browse"} {
			if !strings.Contains(view, want) {
				t.Errorf("width=%d 的渲染里找不到 %q:\n%s", width, want, view)
			}
		}
	}
}

func TestResumeDialogRendersChineseOption(t *testing.T) {
	d := NewResumeDialog("resume_confirm", "cancelled", "step 37/150", nil, nil, LanguageZh)
	d.SetAgentOption("从 coding step 37/150 继续")
	d.SetBounds(80, 24)
	view := d.View()
	if !strings.Contains(view, "从 coding step 37/150 继续") {
		t.Errorf("中文标签没渲染出来：\n%s", view)
	}
}

var _ tea.Msg = keyPress("enter")
