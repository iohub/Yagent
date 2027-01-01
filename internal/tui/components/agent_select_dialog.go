package components

import (
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"yagent/internal/tui/common"
)

// Target group label, filled in by the caller by meaning; the dialog shows it upper-case.
const (
	TargetGroupGlobal   = "global"
	TargetGroupAgents   = "agents"
	TargetGroupTools    = "tools"
	TargetGroupSettings = "settings"
)

// ConfigEntry is one row of the target selector: global / one agent / one tool,
// together with its currently effective provider, model and context window.
type ConfigEntry struct {
	Target   string // "global", an agent name (e.g. "director") or a tool name (e.g. "deepthinking"/"design")
	Group    string // group label, see TargetGroup*; adjacent rows in the same group render the heading once
	Provider string // currently effective provider, "" = could not be resolved
	Model    string // currently effective model name
	Context  int    // context window in tokens, 0 = unknown
}

// AgentSelectDialog is the "which target gets a new model" list: it shows each target's effective
// provider/model/context grouped together; arrows (or j/k) move, digits 1-9 select directly, Enter confirms, Esc cancels.
// When entries plus group headings exceed the available height it scrolls with the cursor and shows the clipped row count.
type AgentSelectDialog struct {
	entries  []ConfigEntry
	cursor   int
	width    int
	height   int
	Selected string // After confirming it is entries[cursor].Target; on cancel it is ""
}

const (
	// targetHeader is the header of the target column, and also its minimum width.
	targetHeader = "TARGET"
	// providerHeader and modelHeader are the headers and minimum widths of the provider / model columns.
	providerHeader = "PROVIDER"
	modelHeader    = "MODEL"

	// agentSelectTitle is the dialog title (tests and View use the same text).
	agentSelectTitle = "Select Target to Change Model"
	// agentSelectMaxWidth is the panel width limit. Roomier than the generic dialogMaxWidth=88:
	// cursor + index + four columns must fit longer model names, so a wide terminal should not cut a name in half.
	agentSelectMaxWidth = 110
	// dialogFrameRows is the number of rows taken by the dialog border and padding: RoundedBorder has 1 top and
	// 1 bottom, DialogBorderStyle's Padding(1,2) has 1 top and 1 bottom. The list row budget must deduct it.
	dialogFrameRows = 4
	// agentColumnMinWidth is the minimum width of the provider / model columns, the same lower bound as
	// common.AllocateColumns (any narrower and the two columns are indistinguishable).
	agentColumnMinWidth = 6
)

// NewAgentSelectDialog creates the selector with the cursor on the first row (global).
func NewAgentSelectDialog(entries []ConfigEntry) *AgentSelectDialog {
	return &AgentSelectDialog{entries: entries}
}

// ID returns the unique identifier for this dialog.
func (d *AgentSelectDialog) ID() string { return "agent_select_dialog" }

// Type returns the dialog type.
func (d *AgentSelectDialog) Type() DialogType { return DialogModal }

// Init initializes the component. No setup needed.
func (d *AgentSelectDialog) Init() tea.Cmd { return nil }

// Update processes incoming messages and returns the updated component.
func (d *AgentSelectDialog) Update(msg tea.Msg) (Component, tea.Cmd) {
	keyMsg, ok := msg.(tea.KeyMsg)
	if !ok {
		return d, nil
	}

	switch key := keyMsg.String(); key {
	case "up", "k", "ctrl+p":
		d.move(-1)
	case "down", "j", "ctrl+n":
		d.move(1)
	case "pgup", "ctrl+u":
		d.move(-d.pageStep())
	case "pgdown", "ctrl+d":
		d.move(d.pageStep())
	case "home", "g":
		d.cursor = 0
	case "end", "G":
		d.cursor = len(d.entries) - 1
	case "enter", " ":
		d.confirm()
	case "esc", "q", "Q":
		d.Selected = "" // the dialog was cancelled
	case "ctrl+c":
		return d, tea.Quit
	default:
		d.selectByDigit(key)
	}
	d.cursor = max(min(d.cursor, len(d.entries)-1), 0)
	return d, nil
}

// move shifts the cursor by delta, wrapping at both ends. Group headings are not focusable, so it moves by entry index.
func (d *AgentSelectDialog) move(delta int) {
	n := len(d.entries)
	if n == 0 || delta == 0 {
		return
	}
	d.cursor = ((d.cursor+delta)%n + n) % n
}

// pageStep is the page step: half the number of visible rows.
func (d *AgentSelectDialog) pageStep() int {
	rows, _ := listBudgetFill(d.chromeRows(), d.height, len(d.buildRows()))
	return max(rows/2, 1)
}

// confirm confirms the target at the current cursor.
func (d *AgentSelectDialog) confirm() {
	if d.cursor >= 0 && d.cursor < len(d.entries) {
		d.Selected = d.entries[d.cursor].Target
	}
}

// selectByDigit handles direct digit selection: the key matches the entry's index (first 9 items only).
func (d *AgentSelectDialog) selectByDigit(key string) {
	if len(key) != 1 || key[0] < '1' || key[0] > '9' {
		return
	}
	idx := int(key[0] - '1')
	if idx >= len(d.entries) || idx >= dialogQuickKeys {
		return
	}
	d.cursor = idx
	d.Selected = d.entries[idx].Target
}

// View renders the dialog with the shared list-dialog layout.
func (d *AgentSelectDialog) View() string {
	if d.width < 40 || d.height < 5 || len(d.entries) == 0 {
		return ""
	}

	c := common.DarkModeColors()
	borderStyle := common.DialogBorderStyle(c)
	titleStyle := common.SectionHeaderStyle(c)

	dialogWidth, innerWidth := agentDialogWidths(d.width)
	cols := agentColumnWidths(d.entries, innerWidth)

	// Fixed blocks (chrome) and the list budget
	// The fixed row count is not a constant: it is derived from the rendered height of the top and bottom
	// blocks (see chromeRows), so adding a line to the layout (e.g. a rule under the header) grows the budget with it.
	top, bottom := d.fixedBlocks(titleStyle, cols, innerWidth, c)
	chrome := dialogFrameRows + blockHeight(top) + blockHeight(bottom)
	if d.height < chrome+1 {
		return "" // Not even one entry row fits: render nothing rather than overflowing the terminal height
	}

	// Row sequence and scroll window
	// Group headings and entries share one sequence in the row budget, otherwise the headings push the dialog off the terminal.
	// The budget has no row cap (listBudgetFill): on a tall terminal everything is shown, however many settings there are.
	allRows := d.buildRows()
	rows, showMore := listBudgetFill(chrome, d.height, len(allRows))
	start, end := windowRange(len(allRows), d.focusRow(allRows), rows)
	// If only a group heading is left at the end of the window (its entries are still outside), drop it too:
	// a lone heading neither shows what follows nor earns its line.
	for end > start+1 && allRows[end-1].header != "" {
		end--
	}

	// The list
	lines := make([]string, 0, rows+2)
	for _, r := range allRows[start:end] {
		if r.header != "" {
			lines = append(lines, groupHeaderLine(r.header, innerWidth, c))
			continue
		}
		lines = append(lines, d.renderRow(r.entry, cols, c))
	}
	if showMore && start > 0 {
		lines = append(lines, moreLine(start, true, innerWidth, c))
	}
	if showMore && end < len(allRows) {
		lines = append(lines, moreLine(len(allRows)-end, false, innerWidth, c))
	}

	dialogContent := lipgloss.JoinVertical(lipgloss.Left,
		strings.Join(top, "\n"),
		strings.Join(lines, "\n"),
		strings.Join(bottom, "\n"),
	)

	dialog := borderStyle.Width(dialogWidth).Render(dialogContent)

	return lipgloss.Place(d.width, d.height, lipgloss.Center, lipgloss.Center, dialog)
}

// agentDialogWidths derives the panel width and the content width from the terminal width.
// The same derivation as dialogWidths (common.PanelWidths - there must not be a second copy), only the
// width limit is relaxed to agentSelectMaxWidth: four columns plus cursor and index would cut the model name at 88 cells.
func agentDialogWidths(termWidth int) (dialogWidth, innerWidth int) {
	return common.PanelWidths(agentSelectMaxWidth, 30, termWidth)
}

// agentColumns is the widths of the cursor / index plus the four columns. Widths are computed from all
// entries (not just the visible ones) so the columns do not jump while scrolling.
type agentColumns struct {
	idx    int // Index column: only 1-9 can be selected by digit, so it is always one cell
	target int
	prov   int
	model  int
	ctx    int
}

// rowWidth is the fixed overhead of a content row: cursor 2 + index + space + three column gaps (2+2+1) + context.
func (cols agentColumns) rowWidth() int {
	return 2 + cols.idx + 1 + 2 + 2 + 1 + cols.ctx
}

// agentColumnWidths computes the column widths.
//
// Allocation policy: MODEL is the main clue for recognising a target, so it takes its natural width first;
// PROVIDER takes what is left (truncated with ellipsize, which keeps both ends readable); TARGET is capped
// at a quarter of the available width - target names are short (global / director / deepthinking) and any extra is stolen from model.
func agentColumnWidths(entries []ConfigEntry, innerWidth int) agentColumns {
	cols := agentColumns{
		idx:    1,
		ctx:    lipgloss.Width(contextHeader),
		target: lipgloss.Width(targetHeader),
	}
	provNatural, modelNatural := lipgloss.Width(providerHeader), lipgloss.Width(modelHeader)
	for _, e := range entries {
		cols.ctx = max(cols.ctx, lipgloss.Width(contextLabel(e.Context)))
		cols.target = max(cols.target, lipgloss.Width(e.Target))
		provNatural = max(provNatural, lipgloss.Width(unsetLabel(e.Provider)))
		modelNatural = max(modelNatural, lipgloss.Width(unsetLabel(e.Model)))
	}

	flex := max(innerWidth-cols.rowWidth(), 2)
	cols.target = min(cols.target, max(flex/4, 1))
	rest := max(flex-cols.target, 2)

	// MODEL gets its space first, but PROVIDER is left at least agentColumnMinWidth cells.
	cols.model = min(modelNatural, max(rest-agentColumnMinWidth, 1))
	cols.prov = rest - cols.model
	if cols.prov < agentColumnMinWidth {
		if rest >= 2*agentColumnMinWidth {
			cols.prov = agentColumnMinWidth
		} else {
			cols.prov = max(rest/2, 1) // Too narrow: split the two columns evenly, matching the degradation of common.AllocateColumns
		}
		cols.model = max(rest-cols.prov, 1)
	}
	return cols
}

// fixedBlocks returns the fixed rows above and below the list (one element per row, in render order).
// View and chromeRows both go through it, so the fixed row count has a single source.
func (d *AgentSelectDialog) fixedBlocks(
	titleStyle lipgloss.Style, cols agentColumns, innerWidth int, c common.ColorTokens,
) (top, bottom []string) {
	top = []string{
		titleStyle.Render(agentSelectTitle),
		"",
		columnsHeader(cols, c),
		ruleLine(innerWidth, c), // light rule between the header and the content
	}
	bottom = []string{
		"",
		dialogHint(innerWidth, len(d.entries) > 1),
	}
	return top, bottom
}

// chromeRows returns the fixed rows outside the list: border + padding + the block above + the block below.
// It assembles them with the same fixedBlocks as View, so the two cannot drift.
func (d *AgentSelectDialog) chromeRows() int {
	c := common.DarkModeColors()
	_, innerWidth := agentDialogWidths(d.width)
	cols := agentColumnWidths(d.entries, innerWidth)
	top, bottom := d.fixedBlocks(common.SectionHeaderStyle(c), cols, innerWidth, c)
	return dialogFrameRows + blockHeight(top) + blockHeight(bottom)
}

// blockHeight returns the rendered height of several joined lines.
// An empty block counts as 0 rows (lipgloss.Height counts an empty string as one, which would over-deduct).
func blockHeight(rows []string) int {
	if len(rows) == 0 {
		return 0
	}
	return lipgloss.Height(strings.Join(rows, "\n"))
}

// columnsHeader renders the header: blank cursor/index cells plus the four column names, sharing the column widths and gaps of a content row.
func columnsHeader(cols agentColumns, c common.ColorTokens) string {
	style := lipgloss.NewStyle().Foreground(c.TextMuted)
	return strings.Repeat(" ", 2+cols.idx+1) +
		style.Render(ellipsize(targetHeader, cols.target)) + "  " +
		style.Render(ellipsize(providerHeader, cols.prov)) + "  " +
		style.Render(ellipsize(modelHeader, cols.model)) + " " +
		style.Render(padLeft(contextHeader, cols.ctx))
}

// ruleLine renders a rule spanning the content width (under the header).
func ruleLine(innerWidth int, c common.ColorTokens) string {
	return lipgloss.NewStyle().Foreground(c.Border).Render(strings.Repeat("─", max(innerWidth, 1)))
}

// agentRow is one row of the list: either a group heading or an entry.
type agentRow struct {
	header string // non-empty means a group heading row, in which case entry is meaningless
	entry  int    // when header is empty this is the index into d.entries
}

// buildRows splits the entries by Group into a flat sequence of "group heading + entries".
// Only in one sequence can headings and entries share the row budget and the scroll window.
func (d *AgentSelectDialog) buildRows() []agentRow {
	rows := make([]agentRow, 0, len(d.entries)+3)
	for i, e := range d.entries {
		if (i == 0 || d.entries[i-1].Group != e.Group) && e.Group != "" {
			rows = append(rows, agentRow{header: e.Group})
		}
		rows = append(rows, agentRow{entry: i})
	}
	return rows
}

// focusRow returns the position of the cursor's entry in the row sequence, so scrolling can keep it visible.
func (d *AgentSelectDialog) focusRow(rows []agentRow) int {
	for i, r := range rows {
		if r.header == "" && r.entry == d.cursor {
			return i
		}
	}
	return 0
}

// renderRow renders one row: cursor + index + target + provider + model + context.
//
// A focused row gets the SurfaceHover background across the whole row and is bolded (plus the arrow cursor), rather than
// just a different foreground colour - in a long list "which row is selected" must be visible at a glance. The
// background goes on every segment: in lipgloss an outer background is broken by an inner style's reset, so wrapping is not enough.
func (d *AgentSelectDialog) renderRow(index int, cols agentColumns, c common.ColorTokens) string {
	e := d.entries[index]
	focused := index == d.cursor

	// pad carries the whole-row background; a non-focused row gets an empty style (following the dialog's Surface).
	pad := lipgloss.NewStyle()
	if focused {
		pad = pad.Background(c.SurfaceHover)
	}
	marker, markerStyle := "  ", pad
	targetColor, detailColor, ctxColor := c.TextSecondary, c.TextMuted, c.TextMuted
	if focused {
		marker = "▶ "
		markerStyle = common.CursorIndicatorStyle(c).Background(c.SurfaceHover)
		targetColor, detailColor, ctxColor = c.TextPrimary, c.TextSecondary, c.PrimaryBright
	}

	return markerStyle.Render(marker) +
		pad.Foreground(c.TextMuted).Render(padLeft(quickKeyLabel(index), cols.idx)) + pad.Render(" ") +
		pad.Foreground(targetColor).Bold(focused).Render(ellipsize(e.Target, cols.target)) + pad.Render("  ") +
		pad.Foreground(detailColor).Render(ellipsize(unsetLabel(e.Provider), cols.prov)) + pad.Render("  ") +
		pad.Foreground(detailColor).Render(ellipsize(unsetLabel(e.Model), cols.model)) + pad.Render(" ") +
		pad.Foreground(ctxColor).Render(padLeft(contextLabel(e.Context), cols.ctx))
}

// quickKeyLabel returns the index column text: only 1-9 can be selected by digit (the same bound as
// dialogQuickKeys in selectByDigit), later entries stay blank - showing "12" when no such key
// exists would only make people think it can be pressed.
func quickKeyLabel(index int) string {
	if index < 0 || index >= dialogQuickKeys {
		return ""
	}
	return strconv.Itoa(index + 1)
}

// groupHeaderLine renders a group heading: a full-width tinted bar + a colour strip on the left + the upper-case group name + a filler.
//
// The background fills the content width (not just behind the text), so group rows and content rows are clearly
// separated without costing an extra line - no empty row is spent on "breathing room" when the budget is tight.
// It starts at the left edge of the content area (not indented to the TARGET column), or it would read as a value of that column.
func groupHeaderLine(label string, innerWidth int, c common.ColorTokens) string {
	text := "▌ " + strings.ToUpper(label)
	if rule := innerWidth - lipgloss.Width(text) - 1; rule > 0 {
		text += " " + strings.Repeat("─", rule)
	}
	style := lipgloss.NewStyle().
		Foreground(c.Primary).
		Background(c.SurfaceRaised).
		Bold(true)
	// ellipsize pads to the content width (so the background fills) and truncates at extremely narrow widths.
	return style.Render(ellipsize(text, innerWidth))
}

// unsetLabel shows an unresolved provider/model as a placeholder, so the column never collapses to blank.
func unsetLabel(s string) string {
	if s == "" || s == "unknown" {
		return "-"
	}
	return s
}

// IsFocused reports whether this dialog has keyboard focus.
func (d *AgentSelectDialog) IsFocused() bool { return true }

// Focus sets the component as focused.
func (d *AgentSelectDialog) Focus() tea.Cmd { return nil }

// Blur removes focus from this component.
func (d *AgentSelectDialog) Blur() {}

// SetBounds sets the component's dimensions.
func (d *AgentSelectDialog) SetBounds(w, h int) { d.width = w; d.height = h }

// Bounds returns the component's current width and height.
func (d *AgentSelectDialog) Bounds() (int, int) { return d.width, d.height }

// IsVisible reports whether this component is currently visible.
func (d *AgentSelectDialog) IsVisible() bool { return true }

// SetVisible sets the visibility of this component.
func (d *AgentSelectDialog) SetVisible(bool) {}
