package tui

import (
	"strings"
	"testing"
)

// 斜杠补全面板的 i18n 闸门。
//
// 面板的组标题（"◆ Commands"/"◇ Skills"）与底部提示条（"Esc close ⏎ select Tab switch"）
// 过去是硬编码中文，英文界面（默认语言）下整个面板都是中文。这里的三个测试分别钉住：
// 1) 面板文案跟着当前语言走，而不是跟着某一份写死的字面量；
// 2) slashBuiltins 用到的每个 i18n 键在**每一档**语言下都有译文（缺一条就渲染出
//    [Missing translation: …]，不能等到有人截图才发现）；
// 3) trText 的 nil 安全兜底 —— 包级渲染路径在单测里可能压根没走 InitLangManager。

// pinLang 把全局语言钉到 lang 并在 t.Cleanup 还原。testLang 只能钉英文（本包宽度类
// 断言的基准），这里要覆盖中文那一档，所以单独开一个带参数的版本；初始化路径仍然是
// 生产的 InitLangManager 一条。
func pinLang(t *testing.T, lang Language) {
	t.Helper()
	InitLangManager()
	prev := langManager.currentLang
	langManager.SetLanguage(lang)
	t.Cleanup(func() { langManager.SetLanguage(prev) })
}

// TestCompletionPanel_LabelsFollowLanguage 两种语言下渲染出的组标题、提示条与命令说明
// 必须分别是那一档的文案，且不许漏进另一档的字面量。
func TestCompletionPanel_LabelsFollowLanguage(t *testing.T) {
	cases := []struct {
		lang        Language
		cmdLabel    string
		skillLabel  string
		hintBar     string
		resumeDesc  string
		historyDesc string
		// 另一档语言的文案：同一个面板里绝不该同时出现两种语言。
		forbidden []string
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

			// 命令行走**生产路径**（slashBuiltins 的 descKey → trText），而不是手搓夹具：
			// 这样键写错、漏译文都会在面板上直接显形。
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

// TestSlashCompletionI18nKeysResolveInEveryLanguage slashBuiltins 用到的每个键、两组组标题、
// 三条提示，在 langMap 里的每一档语言下都必须有非空译文。键清单直接从生产代码取
// （slashBuiltins + 三个固定键），语言清单直接从 langMap 取 —— 新增一档语言不用改这里。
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

// TestTrTextIsNilSafeWithoutLangManager trText 必须自己兜住 nil 的 langManager：
// skillCompletionItems / completionGroupHeader 是包级函数，单测可以不经 InitLangManager
// 就调到它们（见 slash_skill_test.go），而 langManager.GetText 是值接收者、nil 上解引用会 panic。
func TestTrTextIsNilSafeWithoutLangManager(t *testing.T) {
	prev := langManager
	langManager = nil
	t.Cleanup(func() { langManager = prev })

	// 没初始化时退回默认语言（英文，与 NewLanguageManager 同取向）。
	if got, want := trText("SlashCmdDescHistory"), "Browse task history"; got != want {
		t.Errorf("trText(SlashCmdDescHistory) = %q, want %q", got, want)
	}
	// 缺键语义与 GetText 一致：不许静默变成空串。
	if got, want := trText("NoSuchKey"), "[Missing translation: NoSuchKey]"; got != want {
		t.Errorf("缺键 = %q, want %q", got, want)
	}

	// 顺带钉住生产调用点：nil langManager 下不 panic，且拿到的是英文那档。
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
