package tui

import (
	"strings"
	"testing"
)

//

func pinLang(t *testing.T, lang Language) {
	t.Helper()
	InitLangManager()
	prev := langManager.currentLang
	langManager.SetLanguage(lang)
	t.Cleanup(func() { langManager.SetLanguage(prev) })
}

func TestCompletionPanel_LabelsFollowLanguage(t *testing.T) {
	cases := []struct {
		lang        Language
		cmdLabel    string
		skillLabel  string
		hintBar     string
		resumeDesc  string
		historyDesc string
		forbidden   []string
	}{
		{
			lang:        LangEnglish,
			cmdLabel:    "◆ Commands",
			skillLabel:  "◇ Skills",
			hintBar:     "Esc close   ⏎ select   Tab switch",
			resumeDesc:  "Resume a session",
			historyDesc: "Browse task history",
			forbidden:   []string{"◆ 命令", "◇ 技能", "恢复会话", "浏览历史任务", "Esc 关闭"},
		},
		{
			lang:        LangChinese,
			cmdLabel:    "◆ 命令",
			skillLabel:  "◇ 技能",
			hintBar:     "Esc 关闭   ⏎ 选择   Tab 切换",
			resumeDesc:  "恢复会话",
			historyDesc: "浏览历史任务",
			forbidden:   []string{"◆ Commands", "◇ Skills", "Resume a session", "Browse task history", "Esc close"},
		},
	}

	for _, tc := range cases {
		t.Run(string(tc.lang), func(t *testing.T) {
			pinLang(t, tc.lang)

			items := skillCompletionItems(nil, "", nil)
			items = append(items, panelSkillFixtures...)
			m := panelTestModel(t, 80, items...)

			panel := stripANSI(m.renderSkillSuggestions())
			lines := completionPanelLines(panel)
			if len(lines) == 0 {
				t.Fatal("补全面板没渲染出来")
			}
			if got := strings.TrimRight(lines[len(lines)-1], " "); got != tc.hintBar {
				t.Errorf("提示行 = %q, want %q", got, tc.hintBar)
			}
			for _, want := range []string{tc.cmdLabel, tc.skillLabel, tc.resumeDesc, tc.historyDesc} {
				if !strings.Contains(panel, want) {
					t.Errorf("面板里没有 %q\n%s", want, panel)
				}
			}
			for _, unwanted := range tc.forbidden {
				if strings.Contains(panel, unwanted) {
					t.Errorf("面板里不该出现另一档语言的 %q\n%s", unwanted, panel)
				}
			}
		})
	}
}

func TestSlashCompletionI18nKeysResolveInEveryLanguage(t *testing.T) {
	keys := make([]string, 0, len(slashBuiltins)+5)
	seen := map[string]bool{}
	for _, b := range slashBuiltins {
		if b.descKey == "" {
			t.Errorf("内置命令 %q 没有 descKey，说明会被渲染成空串", b.name)
			continue
		}
		if seen[b.descKey] {
			t.Errorf("内置命令 %q 与其他命令共用 descKey %q —— 一条译文写错会连带错两行", b.name, b.descKey)
		}
		seen[b.descKey] = true
		keys = append(keys, b.descKey)
	}
	keys = append(keys,
		"CompletionGroupCmdLabel",
		"CompletionGroupSkillLabel",
		"CompletionHintClose",
		"CompletionHintSelect",
		"CompletionHintSwitch",
	)

	if len(langMap) < 2 {
		t.Fatalf("langMap 只有 %d 档语言，中英两档都该在", len(langMap))
	}
	for lang := range langMap {
		lm := NewLanguageManager()
		lm.SetLanguage(lang)
		for _, key := range keys {
			if got := lm.GetText(key); got == "" || strings.HasPrefix(got, "[Missing translation:") {
				t.Errorf("lang=%s key=%s 没有译文：%q", lang, key, got)
			}
		}
	}
}

func TestTrTextIsNilSafeWithoutLangManager(t *testing.T) {
	prev := langManager
	langManager = nil
	t.Cleanup(func() { langManager = prev })

	if got, want := trText("SlashCmdDescHistory"), "Browse task history"; got != want {
		t.Errorf("trText(SlashCmdDescHistory) = %q, want %q", got, want)
	}
	if got, want := trText("NoSuchKey"), "[Missing translation: NoSuchKey]"; got != want {
		t.Errorf("缺键 = %q, want %q", got, want)
	}

	items := skillCompletionItems(nil, "hist", nil)
	if len(items) != 1 {
		t.Fatalf("query=hist 得到 %d 条，want 1（只有 history）", len(items))
	}
	if items[0].desc != "Browse task history" {
		t.Errorf("history 的 desc = %q, want %q", items[0].desc, "Browse task history")
	}
	if got := stripANSI(completionGroupHeader(completionCmd, 40)); !strings.Contains(got, "◆ Commands") {
		t.Errorf("组头 = %q, want 含 %q", got, "◆ Commands")
	}
}
