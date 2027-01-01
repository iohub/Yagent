package tui

import (
	"strings"
	"testing"
)

//

var commandI18nKeys = []string{
	"UnknownCommand",
	"SkillNotEnabled",
	"SkillNotFound",
	"SkillRunning",
	"ProfileListFailed",
	"ProfileNoneAvailable",
	"ProfileInvalidName",
	"ProfileResolveFailed",
	"ProfileNotFound",
	"ProfileStatFailed",
	"ProfileSaveFailed",
	"ProfileSwitchedBack",
	"ProfileSwitched",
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
