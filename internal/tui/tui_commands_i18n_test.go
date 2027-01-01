package tui

import (
	"strings"
	"testing"
)

// 第二批 i18n 闸门：命令响应与帮助（`:profile` / `/plasma` / `/proposals` + 命令分发与技能）。
//
// 第一批只覆盖了斜杠补全面板（见 tui_completion_i18n_test.go）。这一批把"命令的响应文案
// 与帮助块"从硬编码中文搬进 i18n.go 的目录 —— 英文是默认语言，写死中文的后果是英文界面
// 里整块帮助与所有报错都是中文。这里的两个测试分别钉住：
//  1) 每个新键在 langMap 的**每一档**语言下都有非空译文（缺一条就会在界面上渲染出
//     [Missing translation: …]，不能等到有人截图才发现）；
//  2) 帮助块与响应确实跟着当前语言走，而不是还留着第二份写死的字面量。

// commandI18nKeys 是本批新增的全部键，**手工列清单**而不是反射扫 translations：
// 目录里有些字段在某档语言下是合法空串（例如 TaskDescPlaceholder），一刀切的反射断言
// 会在那些无关字段上误报。键名沿用第一批"按命令分组"的口径。
var commandI18nKeys = []string{
	// 命令分发与 `/name` 技能执行（tui_update_commands.go）
	"UnknownCommand",
	"SkillNotEnabled",
	"SkillNotFound",
	"SkillRunning",
	// `:profile` / `/profile`（tui_profile.go）
	"ProfileListFailed",
	"ProfileNoneAvailable",
	"ProfileInvalidName",
	"ProfileResolveFailed",
	"ProfileNotFound",
	"ProfileStatFailed",
	"ProfileSaveFailed",
	"ProfileSwitchedBack",
	"ProfileSwitched",
	// `/plasma`（tui_plasma.go）
	"PlasmaHelp",
	"PlasmaUsageExplain",
	"PlasmaUsagePromote",
	"PlasmaUnknownSubcommand",
	"PlasmaNoSuchAgent",
	"PlasmaLoadFailed",
	"PlasmaLoadFailedNoWrap",
	"PlasmaPromoteBlocked",
	"PlasmaPromoteAllowed",
	"PlasmaNoReport",
	"PlasmaReportUnreadable",
	"PlasmaEscalationNo",
	"PlasmaEscalationRequired",
	"PlasmaReportGradeLine",
	"PlasmaDiagnosticsHeading",
	"PlasmaNoDiagnostics",
	"PlasmaNoOutcomes",
	"PlasmaOutcomeCounts",
	"PlasmaFailedFixturesHeading",
	"PlasmaFixtureRenderFailed",
	"PlasmaPromoteFailed",
	"PlasmaIndexUpdateFailed",
	"PlasmaPromoteRenderFailed",
	// `/proposals`（tui_proposals.go）
	"ProposalsHelp",
	"ProposalsUsageShow",
	"ProposalsUsageDecide",
	"ProposalsUnknownSubcommand",
	"ProposalsEmptyList",
	"ProposalsEmptyHint",
	"ProposalsDirLabel",
	"ProposalsUnreadable",
	"ProposalsNoPending",
	"ProposalsDecidedSummary",
	"ProposalsBrokenHeading",
	"ProposalsFooter",
	"ProposalsEmptyProposal",
	"ProposalsPromptPathLine",
	"ProposalsEditableFields",
	"ProposalsRationaleHeading",
	"ProposalsEvidenceHeading",
	"ProposalsDiffHeading",
	"ProposalsNoDiff",
	"ProposalsDecideFooter",
	"ProposalsApproved",
	"ProposalsRejected",
	"ProposalsDecidedStatusLine",
	"ProposalsNotFound",
	"ProposalsFailed",
}

// TestCommandI18nKeysResolveInEveryLanguage 本批每个键在每一档语言下都必须有非空译文。
// 语言清单直接从 langMap 取 —— 以后加第三档语言不用改这里，缺译文会自己红。
func TestCommandI18nKeysResolveInEveryLanguage(t *testing.T) {
	if len(langMap) < 2 {
		t.Fatalf("langMap 只有 %d 档语言，中英两档都该在", len(langMap))
	}
	seen := make(map[string]bool, len(commandI18nKeys))
	for _, key := range commandI18nKeys {
		if key == "" {
			t.Error("清单里有一个空键名")
		}
		if seen[key] {
			t.Errorf("键 %q 在清单里出现两次 —— 一条译文写错会连带错两处", key)
		}
		seen[key] = true
	}
	for lang := range langMap {
		lm := NewLanguageManager()
		lm.SetLanguage(lang)
		for _, key := range commandI18nKeys {
			if got := lm.GetText(key); got == "" || strings.HasPrefix(got, "[Missing translation:") {
				t.Errorf("lang=%s key=%s 没有译文：%q", lang, key, got)
			}
		}
	}
}

// TestCommandHelpBlocksFollowLanguage 两块帮助（`/plasma` 与 `/proposals help`）必须整块
// 跟着当前语言走：整块是一个 i18n 键，所以"只翻了一半"这种表现会当场显形。
func TestCommandHelpBlocksFollowLanguage(t *testing.T) {
	cases := []struct {
		name    string
		cmd     string
		panelID string
		zhWant  string
		enWant  string
	}{
		{
			name:    "plasma",
			cmd:     "/plasma",
			panelID: plasmaPanelID,
			zhWant:  "说明：promote 的判据是 plasma.CanPromote",
			enWant:  "Note: promote is gated by plasma.CanPromote",
		},
		{
			name:    "proposals",
			cmd:     "/proposals help",
			panelID: proposalsPanelID,
			zhWant:  "列出待审批的提案（status=pending）",
			enWant:  "list the proposals awaiting review (status=pending)",
		},
	}

	for _, tc := range cases {
		for _, lang := range []struct {
			lang     Language
			want     string
			forbids  string
			langName string
		}{
			{lang: LangChinese, want: tc.zhWant, forbids: tc.enWant, langName: "zh"},
			{lang: LangEnglish, want: tc.enWant, forbids: tc.zhWant, langName: "en"},
		} {
			t.Run(tc.name+"/"+lang.langName, func(t *testing.T) {
				pinLang(t, lang.lang)
				m := chromeTestModel(t, 120, 40)

				m.processCommand(tc.cmd)

				lines := topTextPanel(t, m, tc.panelID).Lines()
				if !panelContains(lines, lang.want) {
					t.Errorf("帮助里没有 %q：%v", lang.want, lines)
				}
				if panelContains(lines, lang.forbids) {
					t.Errorf("帮助里漏进了另一档语言的 %q：%v", lang.forbids, lines)
				}
			})
		}
	}
}

// TestCommandResponsesFollowLanguage 命令响应（未知命令 / 未知子命令 / 用法提示）必须
// 跟着当前语言走。这些响应只写 infoMsg，不落盘，所以不需要隔离 HOME。
func TestCommandResponsesFollowLanguage(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
		zh   string
		en   string
	}{
		{name: "unknown command", cmd: ":nosuchcmd", zh: "未知命令：nosuchcmd", en: "Unknown command: nosuchcmd"},
		{name: "plasma unknown subcommand", cmd: "/plasma bogus", zh: "未知子命令", en: "Unknown subcommand"},
		{name: "plasma explain usage", cmd: "/plasma explain", zh: "用法：/plasma explain", en: "Usage: /plasma explain"},
		{name: "plasma promote usage", cmd: "/plasma promote", zh: "用法：/plasma promote", en: "Usage: /plasma promote"},
		{name: "proposals unknown subcommand", cmd: "/proposals bogus", zh: "未知子命令", en: "Unknown subcommand"},
		{name: "proposals show usage", cmd: "/proposals show", zh: "用法：/proposals show", en: "Usage: /proposals show"},
		{name: "proposals approve usage", cmd: "/proposals approve", zh: "用法：/proposals approve", en: "Usage: /proposals approve"},
	}

	for _, tc := range cases {
		for _, lang := range []struct {
			lang     Language
			want     string
			langName string
		}{
			{lang: LangChinese, want: tc.zh, langName: "zh"},
			{lang: LangEnglish, want: tc.en, langName: "en"},
		} {
			t.Run(tc.name+"/"+lang.langName, func(t *testing.T) {
				pinLang(t, lang.lang)
				m := chromeTestModel(t, 120, 40)

				m.processCommand(tc.cmd)

				if !strings.Contains(m.infoMsg, lang.want) {
					t.Errorf("infoMsg = %q，want 含 %q", m.infoMsg, lang.want)
				}
			})
		}
	}
}
