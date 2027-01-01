package tui

import (
	"log/slog"
	"strings"

	"yagent/internal/skills"
	"yagent/internal/tui/common"

	"charm.land/lipgloss/v2"
)

// completionKind distinguishes "built-in command" from "skill": today both live in one []string and are told apart
// by a hardcoded special case in the display layer, which silently swallows a skill when the names collide.
type completionKind string

const (
	completionCmd   completionKind = "cmd"
	completionSkill completionKind = "skill"
)

// completionItem is one row of the slash completion list.
type completionItem struct {
	name string
	kind completionKind
	desc string
}

// slashBuiltins are the built-in commands recognised after the `/` prefix (the display order is this order).
// They must match the application commands one by one: the slash prefix defaults to search, so a command missing here becomes a string search.
//
// The second column is an i18n key rather than literal text: the completion panel follows the TUI's current
// language (English is the default; older versions hardcoded Chinese here, so the whole panel was Chinese in
// the English UI). The key is resolved by trText in skillCompletionItems; a missing catalogue entry renders as [Missing translation: ...].
var slashBuiltins = []struct {
	name    string
	descKey string
}{
	{"history", "SlashCmdDescHistory"},
	{"resume", "SlashCmdDescResume"},
	{"rs", "SlashCmdDescRs"},
	{"pause", "SlashCmdDescPause"},
	{"continue", "SlashCmdDescContinue"},
	{"skills", "SlashCmdDescSkills"},
	{"mcp", "SlashCmdDescMcp"},
	{"plasma", "SlashCmdDescPlasma"},
	{"proposals", "SlashCmdDescProposals"},
	{"profile", "SlashCmdDescProfile"},
}

// skillCompletionItems assembles the slash completion list: built-in commands first, skills after.
// On a name collision the built-in command wins (the same stance as the rule for keys grabbed by the TUI, root AGENTS.md §11 pitfall 29),
// and it warns only once - completion is rebuilt on every keystroke, so warning every time would flood the screen.
func skillCompletionItems(registry *skills.Registry, query string, warned map[string]bool) []completionItem {
	items := make([]completionItem, 0, len(slashBuiltins)+8)
	builtins := make(map[string]bool, len(slashBuiltins))
	for _, b := range slashBuiltins {
		builtins[b.name] = true
		if hasPrefixIgnoreCase(b.name, query) {
			items = append(items, completionItem{name: b.name, kind: completionCmd, desc: trText(b.descKey)})
		}
	}
	if registry == nil {
		return items
	}

	for _, name := range registry.List() {
		if !hasPrefixIgnoreCase(name, query) {
			continue
		}
		if builtins[name] {
			if warned != nil && !warned[name] {
				warned[name] = true
				slog.Warn("skills: 技能名与内置命令撞名，补全里保留内置命令",
					"component", "tui", "name", name)
			}
			continue
		}
		desc := ""
		if skill, ok := registry.Get(name); ok {
			desc = skill.Description
		}
		items = append(items, completionItem{name: name, kind: completionSkill, desc: desc})
	}
	return items
}

// selectedCompletionItem returns the highlighted row (ok=false when out of range or closed).
func (m *model) selectedCompletionItem() (completionItem, bool) {
	if !m.skillAutoComplete || len(m.skillSuggestions) == 0 {
		return completionItem{}, false
	}
	if m.skillSuggestionIdx < 0 || m.skillSuggestionIdx >= len(m.skillSuggestions) {
		return completionItem{}, false
	}
	return m.skillSuggestions[m.skillSuggestionIdx], true
}

// splitSlashSkill splits `/name rest of args` into (name, args).
// Only the first token, matching a skill name exactly, is recognised (see processCommand): skill names are kebab-case
// while search terms usually are not, so a false positive is far less likely than a miss.
func splitSlashSkill(cmd string) (name, args string) {
	rest := strings.TrimPrefix(strings.TrimSpace(cmd), "/")
	name, args, _ = strings.Cut(rest, " ")
	name = strings.TrimSpace(name)
	return name, strings.TrimSpace(args)
}

// Completion panel grouping and geometry
//
// The panel's row count is shared by renderSkillSuggestions (draws) and editorBlockHeight (counts) through the same
// grouping rule. The footer's block order must match computeFooterHeight block by block (AGENTS.md hard constraint 3);
// two separate calculations mean one row off and the whole screen jitters.

// completionIndent is the left indent of a completion row: the input panel's text starts at column 4 (borders
// plus padding, one each), and the panel sits under the input box, so a different indent would poke out to the left.
const completionIndent = 4

const (
	// completionCursorWidth is the width of the cursor column: "▶" when selected, a space otherwise, so the column
	// count never changes and the name column does not shift with the highlighted row.
	completionCursorWidth = 2
	// completionNameGap is the fixed gap between the name column and the description column.
	completionNameGap = 1
	// completionMinBand is the content area floor: any narrower and "cursor column + a one-character name" no longer fits.
	// The same stance as minField in computeFieldWidth - a terminal that size cannot even hold the input panel;
	// this only guarantees no negative width and no panic.
	completionMinBand = 3
	// completionFallbackWidth is the fallback width before termWidth is ready, the same measure as computeFieldWidth
	// and renderAirlineStatusBar (80).
	completionFallbackWidth = 80
)

// Colours come from common's semantic tokens (AGENTS.md §15: one dark palette in the whole repo), with the
// exception of lavender 141: it has no counterpart in ColorTokens, and 141 is already in the "title/emphasis"
// family in this package (active tab, thinklink, LLM call).
var (
	completionTokens = common.DarkModeColors()

	completionIndentStyle = lipgloss.NewStyle().PaddingLeft(completionIndent)

	// Each group gets its own glyph and one shade of blue: the old [cmd]/[skill] badges pasted the same unstyled
	// label on 6 of 7 rows, which carried no information at all.
	completionGroupCmdStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("141")).Bold(true)
	completionGroupSkillStyle = lipgloss.NewStyle().Foreground(completionTokens.PrimaryBright).Bold(true)
	completionGroupRuleStyle  = lipgloss.NewStyle().Foreground(completionTokens.SurfaceRaised)

	completionCursorStyle = lipgloss.NewStyle().Foreground(completionTokens.Accent).Bold(true)
	completionNameStyle   = lipgloss.NewStyle().Foreground(completionTokens.TextSecondary)
	completionDescStyle   = lipgloss.NewStyle().Foreground(completionTokens.TextMuted)

	// The selected row fills the whole row with background 236, so the description column must go from 244 to 252:
	// 244 on 236 is only 3.3:1, below this repo's floor of "text on a band >= 4.5:1" (see TestCategoryRows_OnBandTextIsReadable).
	completionNameSelStyle = lipgloss.NewStyle().Foreground(completionTokens.Primary).Bold(true)
	completionDescSelStyle = lipgloss.NewStyle().Foreground(completionTokens.TextPrimary)
	completionSelRowStyle  = lipgloss.NewStyle().Background(completionTokens.Surface)
)

// completionRow is one entry row, carrying its index in m.skillSuggestions:
// m.skillSuggestionIdx is a GLOBAL index (Tab cycles modulo it, see tui_update_keys.go), and grouping only
// changes the presentation order, never what "selected" means.
type completionRow struct {
	index int
	item  completionItem
}

// completionGroup is one group in the panel (built-in commands or skills).
type completionGroup struct {
	kind completionKind
	rows []completionRow
}

// skillCompletionGroups splits the completion list into two groups by kind, commands first and skills after; an
// EMPTY GROUP DOES NOT APPEAR - typing `/h` and leaving only history must not conjure an empty skill heading
// (`CompletionGroupSkillLabel`, "◇ Skills" in the English UI).
// Within a group the original order of m.skillSuggestions is kept (the data layer already puts commands first).
func skillCompletionGroups(items []completionItem) []completionGroup {
	var cmdRows, skillRows []completionRow
	for i, item := range items {
		if item.kind == completionSkill {
			skillRows = append(skillRows, completionRow{index: i, item: item})
			continue
		}
		cmdRows = append(cmdRows, completionRow{index: i, item: item})
	}

	groups := make([]completionGroup, 0, 2)
	if len(cmdRows) > 0 {
		groups = append(groups, completionGroup{kind: completionCmd, rows: cmdRows})
	}
	if len(skillRows) > 0 {
		groups = append(groups, completionGroup{kind: completionSkill, rows: skillRows})
	}
	return groups
}

// skillSuggestionHeaderCount is the single measure of "how many heading rows this render emits":
// a non-empty command group counts one row, a non-empty skill group another. renderSkillSuggestions and
// editorBlockHeight must both go through it - hardcoding +2 here overcounts by a row when a narrow query leaves only one group.
func (m *model) skillSuggestionHeaderCount() int {
	if !m.skillAutoComplete || len(m.skillSuggestions) == 0 {
		return 0
	}
	return len(skillCompletionGroups(m.skillSuggestions))
}

// completionBandWidth is the content width of a completion row without the indent: the group heading's rule
// fills it, and the selected row's full-width background (indent + content area) is derived from it too.
func (m *model) completionBandWidth() int {
	width := m.termWidth
	if width <= 0 {
		width = completionFallbackWidth
	}
	band := width - completionIndent
	if band < completionMinBand {
		band = completionMinBand
	}
	return band
}

// completionGroupHeader renders a group heading `◆ Commands ─────...`. The rule takes the remaining width; on a
// narrow screen where the rule does not fit only the title is kept (better no rule than strings.Repeat with a
// negative width), and when even the title does not fit it is truncated by display width - a heading wrapping onto two rows would make the footer miscount and the screen jitter.
//
// The group title comes from the i18n catalogue ("◆ Commands"/"◇ Skills" in English), so the rule width must be
// recomputed from the title rendered in the CURRENT language - a hardcoded Chinese width would be several cells off in English.
func completionGroupHeader(kind completionKind, band int) string {
	var style lipgloss.Style
	var label string
	switch kind {
	case completionSkill:
		style, label = completionGroupSkillStyle, trText("CompletionGroupSkillLabel")
	default:
		style, label = completionGroupCmdStyle, trText("CompletionGroupCmdLabel")
	}

	head := style.Render(truncateCells(label, band))
	if dashes := band - lipgloss.Width(head) - 1; dashes > 0 {
		head += " " + completionGroupRuleStyle.Render(strings.Repeat(panelEdgeH, dashes))
	}
	return completionIndentStyle.Render(head)
}

// completionGroupNameCol is the group's name column width = the longest name in the group (by display width, CJK
// counting two columns), but it never squeezes the cursor column; the floor of 1 keeps truncateCells from receiving 0 (which it treats as "no truncation").
func completionGroupNameCol(rows []completionRow, band int) int {
	longest := 0
	for _, row := range rows {
		if w := lipgloss.Width(row.item.name); w > longest {
			longest = w
		}
	}
	if limit := band - completionCursorWidth; longest > limit {
		longest = limit
	}
	if longest < 1 {
		longest = 1
	}
	return longest
}

// completionItemRow renders one entry row: [2-column cursor][padded name][1 space][description].
// Truncation always happens BEFORE colouring: cutting an ANSI string by columns would count the escape bytes as width.
func completionItemRow(row completionRow, nameCol, band int, selected bool) string {
	name := truncateCells(row.item.name, nameCol)

	// The description column's budget is content area - cursor column - name column - gap. When it does not fit the
	// description is not written at all, and the space is dropped too (a trailing space would be painted as an empty block on the selected row).
	descCol := band - completionCursorWidth - nameCol - completionNameGap
	desc := ""
	if row.item.desc != "" && descCol > 0 {
		desc = truncateCells(row.item.desc, descCol)
	}

	// A name only needs padding when there is a description column: with none, the padding is just trailing space.
	nameCell := name
	if desc != "" {
		nameCell = padRight(name, nameCol)
	}

	nameStyle, descStyle := completionNameStyle, completionDescStyle
	if selected {
		nameStyle, descStyle = completionNameSelStyle, completionDescSelStyle
	}

	if !selected {
		// The cursor column is two cells (two spaces), the same width as the selected row's "▶" plus gap: with an equal
		// column count the name column does not shift with the highlighted row.
		body := strings.Repeat(" ", completionCursorWidth) + nameStyle.Render(nameCell)
		if desc != "" {
			body += " " + descStyle.Render(desc)
		}
		return completionIndentStyle.Render(body)
	}

	// The selected row paints the background SEGMENT BY SEGMENT rather than once on the outside: every inner lipgloss
	// segment ends with \x1b[m, which turns the background off too, so the bare spaces between cursor and name would
	// leave a gap (the same pitfall as the sidebar band, see bandGaps in the test).
	// The width is also fixed here: whole row = indent + content area, and one cell more would wrap and break the footer row count.
	used := completionCursorWidth + lipgloss.Width(nameCell)
	if desc != "" {
		used += completionNameGap + lipgloss.Width(desc)
	}

	pieces := []string{
		completionSelRowStyle.Render(strings.Repeat(" ", completionIndent)),
		completionSelRowStyle.Render(completionCursorStyle.Render("▶")),
		completionSelRowStyle.Render(" "),
		completionSelRowStyle.Render(nameStyle.Render(nameCell)),
	}
	if desc != "" {
		pieces = append(pieces,
			completionSelRowStyle.Render(" "),
			completionSelRowStyle.Render(descStyle.Render(desc)),
		)
	}
	// The indent segment has already been emitted (4 cells), so `used` counts the content area only and the padding is content area - used.
	if fill := band - used; fill > 0 {
		pieces = append(pieces, completionSelRowStyle.Render(strings.Repeat(" ", fill)))
	}
	return strings.Join(pieces, "")
}

// completionHintItemsLocalized are the operating hints at the bottom of the panel. ORDER IS PRIORITY: when the
// hint bar does not fit, segments are dropped from the tail, so "how to close this screen" must come first (the old
// order put it last and dropped exactly the least affordable one on a narrow terminal).
//
// The text follows the current language, so it is fetched per render rather than cached in a package variable -
// a cache would stay in the old language after switching. There are always exactly three elements: the row-count contract is unaffected.
func completionHintItemsLocalized() []string {
	return []string{
		trText("CompletionHintClose"),
		trText("CompletionHintSelect"),
		trText("CompletionHintSwitch"),
	}
}

// completionHintBar renders the hint row. When the width is insufficient, segments are dropped from the tail (the
// same stance as renderHintBar): one hint fewer is just less information, while wrapping onto two rows would make the footer row count disagree with computeFooterHeight.
func completionHintBar(band int) string {
	return common.HintBarItems(completionHintItemsLocalized(), "   ", band)
}
