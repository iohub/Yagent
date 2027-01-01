package tui

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"sync"

	"yagent/internal/app"
	"yagent/internal/config"
	"yagent/internal/datamanager"
	"yagent/internal/http"
	"yagent/internal/messaging"
	"yagent/internal/models"
	"yagent/internal/tui/common"
	"yagent/internal/tui/components"
	"yagent/internal/tui/layout"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/compat"
)

var langManager *LanguageManager

// glamourCacheKey is keyed by (wrap width, body): markdown rendering depends heavily on the wrap width, and the
// dashboard appearing or disappearing changes the body column width, so a body hash alone would treat a stale width as a hit.
func glamourCacheKey(content string, width int) string {
	if len(content) == 0 {
		return ""
	}
	h := sha256.Sum256([]byte(content))
	return fmt.Sprintf("%d|%s", width, hex.EncodeToString(h[:8]))
}

func (m *model) getGlamourCached(content string, width int) (string, bool) {
	key := glamourCacheKey(content, width)
	m.glamourCacheMu.Lock()
	defer m.glamourCacheMu.Unlock()
	if r, ok := m.glamourCache[key]; ok {
		return r, true
	}
	return "", false
}

func (m *model) putGlamourCached(content, rendered string, width int) {
	key := glamourCacheKey(content, width)
	if key == "" || rendered == "" {
		return
	}
	m.glamourCacheMu.Lock()
	defer m.glamourCacheMu.Unlock()

	if _, ok := m.glamourCache[key]; ok {
		m.glamourCache[key] = rendered
		return
	}

	m.glamourCache[key] = rendered
	m.glamourLRU = append(m.glamourLRU, key)

	for len(m.glamourLRU) > m.glamourCacheCap {
		oldest := m.glamourLRU[0]
		m.glamourLRU = m.glamourLRU[1:]
		delete(m.glamourCache, oldest)
	}
}

var (
	bannerPadStyle = lipgloss.NewStyle().Padding(0, 1)

	welcomePanelStyle = lipgloss.NewStyle().Padding(1, 2)
	welcomeSubStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	welcomeDimStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("62")).Bold(true)

	errorStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("167")).Bold(true)

	logAIResStyle         = lipgloss.NewStyle().Foreground(lipgloss.Color("252"))
	userPrefixStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("214")).Bold(true)
	userMsgBoxBorderStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("240"))
	userMsgBoxTextStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("222"))
	logToolStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("228"))
	logStatusStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("36"))
	logErrorLogStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("167"))
	logSeparatorStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))

	toolRunningStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("228"))
	toolDoneStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("114"))
	toolErrorStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("167"))

	llmCallStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("141"))
	llmCallEndStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("111"))
)

var (
	airlineColorNormalBg = compat.AdaptiveColor{Light: lipgloss.Color("24"), Dark: lipgloss.Color("24")}
	airlineColorNormalFg = compat.AdaptiveColor{Light: lipgloss.Color("15"), Dark: lipgloss.Color("15")}
	airlineColorRunBg    = compat.AdaptiveColor{Light: lipgloss.Color("70"), Dark: lipgloss.Color("76")}
	airlineColorRunFg    = compat.AdaptiveColor{Light: lipgloss.Color("15"), Dark: lipgloss.Color("15")}

	// The INSERT segment shares the input panel's border colour, so the visual cue is consistent top and bottom when the mode switches.
	airlineColorInsertBg = compat.AdaptiveColor{Light: lipgloss.Color("62"), Dark: lipgloss.Color("62")}
	airlineColorInsertFg = compat.AdaptiveColor{Light: lipgloss.Color("15"), Dark: lipgloss.Color("15")}

	airlineColorSearchBg = compat.AdaptiveColor{Light: lipgloss.Color("24"), Dark: lipgloss.Color("24")}
	airlineColorSearchFg = compat.AdaptiveColor{Light: lipgloss.Color("75"), Dark: lipgloss.Color("117")}

	airlineColorInfoBg    = compat.AdaptiveColor{Light: lipgloss.Color("235"), Dark: lipgloss.Color("236")}
	airlineColorInfoFg    = compat.AdaptiveColor{Light: lipgloss.Color("252"), Dark: lipgloss.Color("250")}
	airlineColorInfoAltBg = compat.AdaptiveColor{Light: lipgloss.Color("237"), Dark: lipgloss.Color("238")}
	airlineColorInfoAltFg = compat.AdaptiveColor{Light: lipgloss.Color("252"), Dark: lipgloss.Color("250")}

	airlineColorAccentBg = compat.AdaptiveColor{Light: lipgloss.Color("166"), Dark: lipgloss.Color("166")}
	airlineColorAccentFg = compat.AdaptiveColor{Light: lipgloss.Color("15"), Dark: lipgloss.Color("15")}

	airlineColorCancelBg = compat.AdaptiveColor{Light: lipgloss.Color("214"), Dark: lipgloss.Color("208")}
	airlineColorCancelFg = compat.AdaptiveColor{Light: lipgloss.Color("0"), Dark: lipgloss.Color("0")}
)

var (
	// The mode segment and the right segment are built on the fly by airlineSegment / chip (colours come from
	// airlineModeSegment in tui_view.go); only the styles the filler area needs are kept here.
	airlineFillerStyle = lipgloss.NewStyle().
		Background(airlineColorInfoBg).
		Foreground(airlineColorInfoFg)
)

type aiChunkBuffer struct {
	content   string
	count     int
	lastFlush time.Time
}

type logEntry struct {
	timestamp        time.Time
	eventType        string
	from             string
	content          string
	prefix           string
	toolName         string
	toolCallID       string
	isToolRunning    bool
	executionSummary string
	resultBrief      string
	diffText         string
	renderedCache    map[int]string

	toolEntry *ToolEntry

	isVerbose bool

	streamContent string
	streaming     bool
	finalized     bool
	agentName     string

	// Thought panel memoisation for streaming entries: streamPanelSrc is the block source behind the panels already
	// drawn, streamPanels the rendered panels, streamPanelW the width they were rendered at.
	streamPanels   []string
	streamPanelSrc []string
	streamPanelW   int
}

func (e *logEntry) getCachedRender(width int) (string, bool) {
	if e.renderedCache == nil {
		return "", false
	}
	cached, ok := e.renderedCache[width]
	return cached, ok
}

func (e *logEntry) setCachedRender(content string, width int) {
	if e.renderedCache == nil {
		e.renderedCache = make(map[int]string)
	}
	e.renderedCache[width] = content
}

func (e *logEntry) clearRenderCache() {
	e.renderedCache = nil
}

type tickMsg struct{}

type taskEventMsg struct {
	event *messaging.MessageEvent
}

type taskCompleteMsg struct {
	taskID string
	result string
	err    error
}

type publisherReadyMsg struct {
	publisher *messaging.MessagePublisher
}

type tuiEventConsumer struct {
	ch chan *messaging.MessageEvent
}

func (c *tuiEventConsumer) Consume(event *messaging.MessageEvent) error {
	select {
	case c.ch <- event:
	default:
		slog.Warn("TUI 事件通道已满，丢弃事件", "component", "tui-model", "event_type", event.Type, "event_from", event.From)
	}
	return nil
}

type AgentTokenUsage struct {
	AgentName                string
	InputTokens              int64
	OutputTokens             int64
	CacheCreationInputTokens int64
	CacheReadInputTokens     int64
	TotalInputTokens         int64
}

type AgentRunTokens struct {
	AgentName                string
	InputTokens              int64
	OutputTokens             int64
	CacheReadInputTokens     int64
	CacheCreationInputTokens int64
	TotalInputTokens         int64
	ContextTokens            int64
}

func (m *model) setEntryContent(i int, content string) {
	if i < 0 || i >= len(m.contentParts) {
		return
	}
	m.contentParts[i] = content
	m.bodyInvalidate(i)
}

type model struct {
	com *common.Common

	assistant   *app.Yagent
	taskManager *http.TaskManager
	dataManager *datamanager.DataManager

	input textarea.Model

	logEntries      []logEntry
	viewport        viewport.Model
	glamourRenderer *glamour.TermRenderer
	useDarkStyle    bool

	taskRunning   bool
	taskStarted   bool
	taskCancelled bool
	currentTask   *http.Task
	// sessionID decides which blackboard this session uses: several tasks in one tab share the notes, and only
	// switching tabs (restoreSessionTab) or clearing the session (clearCurrentSession) brings a new one.
	sessionID          string
	resumedFromRollout bool
	// resumedDelegationPath is the pointer handed to app for "continue from the sub-Agent's step": the rollout of the
	// Director that was just resumed. One-shot, born and gone with resumedFromRollout.
	resumedDelegationPath string
	eventCh               chan *messaging.MessageEvent

	termWidth   int
	termHeight  int
	quitting    bool
	errMsg      string
	infoMsg     string
	currentLang Language
	projectDir  string

	publisher   *messaging.MessagePublisher
	publisherCh chan *messaging.MessagePublisher

	commandMode   bool
	commandBuffer string
	lastKey       string

	// cmdHistory keeps the command lines already executed (including the original ":" / "/" prefixes).
	// cmdRecalling == false means no history navigation is in progress; cmdDraft then holds the partial command typed before it began.
	cmdHistory   []string
	cmdRecalling bool
	cmdRecallIdx int
	cmdDraft     string

	// NORMAL mode numeric prefix: typing "10" then j scrolls down 10 lines.
	pendingCount string

	// An empty searchPattern means no search is active. searchLines holds the line numbers of the matches in the
	// viewport content (ascending), searchLineAt is the reverse lookup (line -> match index).
	// searchCursor is the index of the current match.
	searchPattern   string
	searchLines     []int
	searchLineAt    map[int]int
	searchCursor    int
	searchContentFP int

	timelineEntries  []*TimelineEntry
	timelineExpanded bool
	timelineCache    string
	timelineCacheKey string

	skillAutoComplete  bool
	skillSuggestions   []completionItem
	skillSuggestionIdx int
	// skillCollisionWarned makes "a skill collides with a built-in command" warn only once (completion is rebuilt on every keystroke).
	skillCollisionWarned map[string]bool

	toolCallEntries map[string]*ToolEntry

	llmCallActiveEntries map[string]int

	aiStreamActiveEntries    map[string]int
	aiStreamCompletedEntries map[string]int

	aiChunkBuffers map[string]*aiChunkBuffer

	currentModel string

	currentAgent string

	currentProvider    string
	contextWindow      int
	pendingModelTarget string

	// autoRouting reflects whether automatic routing is in effect, for the AUTO segment in the status bar.
	autoRouting bool

	inputTokens              int64
	outputTokens             int64
	cacheCreationInputTokens int64
	cacheReadInputTokens     int64
	totalInputTokens         int64

	tokenUsagePerAgent map[string]*AgentTokenUsage

	dashboardCollapsed bool

	// runTokensPerAgent is the usage of each agent in this run (since the last submit); the dashboard's RUN column
	// depends on it. runAgent points at the currently active agent (the ⛁ row shows its ContextTokens).
	// m.currentAgent cannot be used as the pointer - it is only assigned while taskRunning.
	runTokensPerAgent map[string]*AgentRunTokens
	runAgent          string

	// compress is the cumulative effect of this task's context compressions, for the ⧉ segment in the dashboard.
	// It shares the lifecycle of Σ (session cumulative) and is not affected by resetRunTokens.
	compress compressStats

	// latency is the ledger for the ⧗ LATENCY segment: recent event durations, per-round delegation aggregates, overall wall clock.
	// It also has the session lifecycle (not the run) and must be stored and restored with the tab as a whole.
	latency latencyStats

	anim       *Anim
	activeAnim bool

	historyMode     bool
	historyItems    []datamanager.TaskHistoryItem
	historyCursor   int
	historyPage     int
	historyPageSize int
	historyLoading  bool
	historyStyles   *historyStyles

	resumeMode     bool
	resumeGroups   []resumeGroup
	resumeStops    resumeStopIndex // path -> terminal fact; absent = unknown, not "cannot resume"
	resumeRows     []resumeRow
	resumeExpanded map[string]bool
	resumeCursor   int
	resumeLoading  bool
	resumeErr      string
	resumeRoot     string

	// The onboarding wizard (/setup). While setupActive the wizard owns the keyboard, see setup_embed.go.
	setupActive bool
	wizard      *setupWizard

	pendingDeleteTaskID string

	dialogStack  *components.DialogStack
	layoutEngine *layout.LayoutEngine
	mouseHandler *components.ClickDetector

	pendingAutocomplete bool
	debounceTimer       *time.Timer
	snapshotText        string
	snapshotCursor      int

	autocompleteCache map[autocompleteCacheKey]*AutocompleteResult

	cachedTokenDashboard string
	tokenDashboardValid  bool
	cachedStatusBar      string
	statusBarValid       bool
	// pendingSteerCount is the number of steering requests "delivered but no injection receipt seen yet" (shown in the
	// right segment of the status bar). postSteer increments it, a steer_injected decrements it (floor 0). It is an
	// APPROXIMATION, not the mailbox's exact pending count: the TUI cannot see the executor's cursor, and one instruction
	// may be injected once by the Director and once by a sub-Agent (each holds its own cursor) - an extra receipt only makes it reach zero sooner, never negative.
	pendingSteerCount int

	// statusBarElapsedSec is the whole-second elapsed value shown in the last status bar: when the second changes the cache is
	// invalidated, otherwise that cell stays on the previous second while the animation frame is unchanged (animChanged=false).
	statusBarElapsedSec int

	dashboardCache    string
	dashboardCacheKey string

	tickStarted   bool
	viewportDirty bool

	glamourRenderers map[int]*glamour.TermRenderer
	// glamourWidth is the wrap width of m.glamourRenderer: the body column width changes with the dashboard and the
	// scrollbar column (not only on a WindowSizeMsg), so the renderer must be rebuilt when the two disagree.
	glamourWidth int

	cachedFooterHeight int
	footerHeightValid  bool

	glamourCache    map[string]string
	glamourLRU      []string
	glamourCacheMu  sync.Mutex
	glamourCacheCap int

	cachedViewportView string
	viewportViewValid  bool

	// The moment the body was last really re-laid out; the coalescing window for streamed appends is measured from it (see streamRepaintInterval).
	lastViewportRepaint time.Time

	// The fixed header at the top of the transcript: the input is only width / line height / cwd, so recomputing the banner gradient on every re-layout would be wasted work.
	welcomeCache    string
	welcomeCacheKey string

	// startupRecents is the data source for the "◷ recent sessions" card at the right of the blank start screen; fetched
	// once at startup (the Init cmd). It is a different thing from m.historyItems: that belongs to history browsing mode
	// and enterHistoryMode clears it. The entries are a unified projection of two ledgers (rollout / tasks) and
	// startupRecentsSource remembers which one - the card's hint must switch with it (rollout -> /resume, tasks -> :hist),
	// otherwise the card points at an entry that lists a different set of sessions (rollout and tasks are independent ledgers).
	startupRecents       []startupRecentItem
	startupRecentsSource startupRecentsSource

	contentParts      []string
	dirtyEntryIndices map[int]struct{}
	needFullRebuild   bool
	prevViewportWidth int

	// Body virtualisation: the viewport only gets the lines in the visible range, and the scroll cursor is an absolute line number (see tui_body.go).
	body bodyIndex

	timelineFullscreenMode   bool
	timelineFullscreenCursor int
	timelineDetailVP         *viewport.Model
	timelineFullscreenFocus  string
	timelineDetailOffsets    []int
	// timelineTreeRows is the tree row sequence derived from m.timelineEntries while fullscreen is on (buildTimelineTreeRows).
	// timelineFullscreenCursor is a "visible tree row index", not a flat entry index; rendering, cursor and detail lookups all use it.
	timelineTreeRows []timelineTreeRow

	thinklinkMode         bool
	thinklinkEntries      []ThinklinkEntry
	thinklinkCursor       int
	thinklinkVP           *viewport.Model
	thinklinkDetailActive bool
	// An empty thinklinkAgentFilter means no filter; when non-empty only that Agent's entries are shown (`f` cycles).
	thinklinkAgentFilter string
	// thinklinkNotice is one notice on the bottom bar of the fullscreen view (why the b key fork was refused, etc.).
	// A separate field rather than m.infoMsg: the fullscreen view draws no footer, so writing it there would be invisible until the user quits.
	thinklinkNotice string

	// rolloutSourcePath is the physical path of this tab's rollout: the b key fork re-reads the prefix from it.
	// Only a session restored by /resume has a value (see restoreFromRollout); :hist loads and new sessions leave it empty.
	// An empty string does not mean forking is impossible: a :hist session is cut at the snapshot entry's
	// MemCut (message boundary), see the two cut sources in tui_thinklink_fork.go startThinklinkFork.
	rolloutSourcePath string
	// forkPending flags that "the prefix-reading cmd is still in flight": repeated b presses must not start two forks at once.
	forkPending bool

	// thinkDetailOpen is the global flag for collapsing thinking entries (alt+h): false = one line per thinking entry
	// (💭 ×N │ first paragraph preview), true = numbered wrapped paragraphs. Thought panels do NOT take part in this flag.
	// See docs/thinking-collapse-design.md §2-§3 for the rule and where it is applied.
	thinkDetailOpen bool

	// The ask panel family (docs/ask-panel-redesign.md). askQueue holds pending help requests,
	// askActiveIndex is the one currently shown; -1 = empty queue.
	// A help request no longer enters the dialogStack - it is part of the footer and the transcript stays visible.
	askQueue       []*pendingAsk
	askActiveIndex int
	// askReaderMode is the overlay of the ctrl+o fullscreen reader; same family as timeline / thinklink.
	askReaderMode bool
	askReaderVP   *viewport.Model
	askReaderCur  int
	// askBlockCache is the rendered lines of the panel; the row count is counted from it (see the header of ask_panel.go).
	askBlockCache string
	askBlockValid bool
	// askBlockSec is the "seconds waited" written on the cached panel: when the seconds change it must be redrawn,
	// but only at the moment the whole second ticks, not every frame.
	askBlockSec int

	editKeyMap map[string]string

	cmdKeyMap map[string]string

	sessionTabs      []*sessionTab
	activeSessionIdx int
	nextTabID        int
	maxTabs          int
}

type autocompleteCacheKey struct {
	word     string
	hasSlash bool
}

type AutocompleteResult struct {
	skillSuggestions   []completionItem
	skillSuggestionIdx int
}

func (m *model) markEntryDirty(idx int) {
	if m.dirtyEntryIndices == nil {
		m.dirtyEntryIndices = make(map[int]struct{})
	}
	m.dirtyEntryIndices[idx] = struct{}{}
}

func (m *model) markAllEntriesDirty() {
	m.needFullRebuild = true
	for k := range m.dirtyEntryIndices {
		delete(m.dirtyEntryIndices, k)
	}
}

func (m *model) hasDirtyEntries() bool {
	return m.needFullRebuild || len(m.dirtyEntryIndices) > 0
}

func contextWindowFromCfg(cfg *config.Config, providerName string) int {
	if cfg == nil || providerName == "" {
		return 0
	}
	pc, ok := cfg.Global.LLM.Providers[providerName]
	if !ok {
		return 0
	}
	if pc.ContextWindow > 0 {
		return pc.ContextWindow
	}
	return models.ContextWindow(pc.Model)
}

func (m *model) refreshContextWindow() {
	m.contextWindow = 0
	if m.assistant == nil {
		return
	}
	client := m.assistant.GetClient()
	if client == nil {
		return
	}
	m.contextWindow = contextWindowFromCfg(client.Config, m.currentProvider)
}

// newTaskInput builds the task input box (textarea) with the full visual state styling.
// A separate function so rendering tests can use exactly the same input box as production.
func newTaskInput(preloadedTaskContent string) textarea.Model {
	ti := textarea.New()

	ti.Placeholder = langManager.GetText("TaskDescPlaceholder")
	ti.Focus()
	ti.CharLimit = 0
	ti.SetWidth(60)
	ti.SetHeight(3)
	ti.ShowLineNumbers = false
	ti.SetVirtualCursor(true)

	applyTextareaTokens(&ti)

	if preloadedTaskContent != "" {
		ti.SetValue(preloadedTaskContent)
	}
	return ti
}

// applyTextareaTokens is the single answer for "what the input box looks like": the main input and the onboarding
// wizard's form fields share the same token set (docs/setup-wizard-ui-design.md §3.5). Two copies would leave the
// config form - the user's first impression of this project - plainer than the chat box.
func applyTextareaTokens(ti *textarea.Model) {
	textStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("252"))

	// The input area is a "field" darker than the panel background, and the line holding the cursor is raised one
	// step, so the current line is obvious while editing several lines.
	editBaseStyle := lipgloss.NewStyle().Background(lipgloss.Color("235"))

	focusedStyle := textarea.StyleState{
		Base:        editBaseStyle,
		Text:        textStyle,
		Prompt:      lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Bold(true).Background(lipgloss.Color("235")),
		CursorLine:  lipgloss.NewStyle().Background(lipgloss.Color("236")),
		Placeholder: lipgloss.NewStyle().Foreground(lipgloss.Color("243")).Background(lipgloss.Color("235")).Italic(true),
	}

	blurredStyle := textarea.StyleState{
		Base:        editBaseStyle,
		Text:        lipgloss.NewStyle().Foreground(lipgloss.Color("245")),
		Prompt:      lipgloss.NewStyle().Foreground(lipgloss.Color("240")).Background(lipgloss.Color("235")),
		CursorLine:  lipgloss.NewStyle().Background(lipgloss.Color("235")),
		Placeholder: lipgloss.NewStyle().Foreground(lipgloss.Color("240")).Background(lipgloss.Color("235")).Italic(true),
	}

	ti.SetStyles(textarea.Styles{
		Focused: focusedStyle,
		Blurred: blurredStyle,
		Cursor: textarea.CursorStyle{
			Color:      lipgloss.Color("39"),
			Shape:      tea.CursorBar,
			Blink:      true,
			BlinkSpeed: 400 * time.Millisecond,
		},
	})

	ti.SetPromptFunc(2, func(info textarea.PromptInfo) string {
		if info.LineNumber == 0 {
			return "❯ "
		}
		return "  "
	})
}

func initialModel(preloadedTaskContent string, ca *app.Yagent, tm *http.TaskManager, dm *datamanager.DataManager, useDarkStyle bool, cfg *config.Config, termWidth, termHeight int) *model {
	ti := newTaskInput(preloadedTaskContent)

	projectDir, _ := os.Getwd()

	vp := viewport.New(viewport.WithWidth(termWidth), viewport.WithHeight(termHeight))
	vp.Style = lipgloss.NewStyle().Padding(0, 1)

	glamourStyle := "dark"
	if !useDarkStyle {
		glamourStyle = "light"
	}
	glamourRenderer, err := glamour.NewTermRenderer(
		glamour.WithStandardStyle(glamourStyle),
		glamour.WithWordWrap(termWidth-10),
	)
	if err != nil {
		glamourRenderer = nil
	}

	ds := components.NewDialogStack()
	le := layout.NewLayoutEngine()
	md := components.NewClickDetector()

	initProvider := ""
	initModel := ""
	initAutoRouting := false
	if ca != nil && ca.GetClient() != nil {
		prov, model := ca.GetClient().GetCurrentProviderInfo()
		initProvider = prov
		initModel = model
		initAutoRouting = ca.GetRouteSnapshot().Enabled
	}

	styles := common.NewStyles()
	com := common.NewCommon(styles, cfg, ca, projectDir, useDarkStyle)

	// For the key table see tui_keymap.go - a custom key REPLACES the default key rather than adding an alias.
	editKeyMap, _ := buildKeyMap(editKeyBindings(cfg))
	cmdKeyMap, _ := buildKeyMap(commandKeyBindings(cfg))

	m := &model{
		com: com,

		assistant:                ca,
		taskManager:              tm,
		dataManager:              dm,
		input:                    ti,
		projectDir:               projectDir,
		currentLang:              langManager.currentLang,
		eventCh:                  make(chan *messaging.MessageEvent, 1000),
		logEntries:               make([]logEntry, 0),
		llmCallActiveEntries:     make(map[string]int),
		viewport:                 vp,
		aiStreamActiveEntries:    make(map[string]int),
		aiStreamCompletedEntries: make(map[string]int),
		aiChunkBuffers:           make(map[string]*aiChunkBuffer),
		glamourRenderer:          glamourRenderer,
		useDarkStyle:             useDarkStyle,
		toolCallEntries:          make(map[string]*ToolEntry),
		anim:                     NewAnim(10),
		tokenUsagePerAgent:       make(map[string]*AgentTokenUsage),
		runTokensPerAgent:        make(map[string]*AgentRunTokens),

		dialogStack:  ds,
		layoutEngine: le,
		mouseHandler: md,

		currentProvider: initProvider,
		currentModel:    initModel,
		contextWindow:   contextWindowFromCfg(cfg, initProvider),
		autoRouting:     initAutoRouting,

		autocompleteCache: make(map[autocompleteCacheKey]*AutocompleteResult),

		tickStarted:   false,
		viewportDirty: false,

		timelineEntries:         make([]*TimelineEntry, 0),
		timelineExpanded:        false,
		timelineFullscreenFocus: "list",
		timelineDetailOffsets:   []int{},

		glamourCache:    make(map[string]string),
		glamourLRU:      make([]string, 0, 32),
		glamourCacheCap: 32,

		contentParts:      make([]string, 0),
		dirtyEntryIndices: make(map[int]struct{}),
		needFullRebuild:   true,
		prevViewportWidth: 0,

		termWidth:  termWidth,
		termHeight: termHeight,

		editKeyMap: editKeyMap,
		cmdKeyMap:  cmdKeyMap,

		maxTabs: 10,
	}
	m.bindViewportHooks()
	m.initSessionTabs()
	return m
}

func (m *model) Init() tea.Cmd {
	// listenForEvents is a one-shot cmd, installed only here; fetching the start screen's recent sessions is a
	// separate cmd unrelated to the event chain (it returns startupRecentsMsg, not taskEventMsg).
	return tea.Batch(
		listenForEvents(m.eventCh),
		loadStartupRecentsCmd(m),
	)
}

func tickCmd() tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(t time.Time) tea.Msg {
		return tickMsg{}
	})
}

func (m *model) toggleLanguage() {
	if m.currentLang == LangEnglish {
		langManager.SetLanguage(LangChinese)
		m.currentLang = LangChinese
	} else {
		langManager.SetLanguage(LangEnglish)
		m.currentLang = LangEnglish
	}
	m.input.Placeholder = langManager.GetText("TaskDescPlaceholder")
}

func formatKeyDisplayName(key string) string {
	if key == "" {
		return ""
	}
	parts := strings.Split(key, "+")
	if len(parts) == 1 {
		return key
	}
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, "+")
}

func buildHelpKeyOverrides(kb *config.KeybindingsConfig) map[string]string {
	overrides := make(map[string]string)

	if kb.Edit.CommandMode != "ctrl+e" {
		overrides["Ctrl+E"] = formatKeyDisplayName(kb.Edit.CommandMode)
	}
	if kb.Edit.ToggleHelp != "ctrl+h" {
		overrides["Ctrl+H"] = formatKeyDisplayName(kb.Edit.ToggleHelp)
	}
	if kb.Edit.ToggleTimeline != "ctrl+l" {
		overrides["Ctrl+L"] = formatKeyDisplayName(kb.Edit.ToggleTimeline)
	}
	if kb.Edit.PageDown != "ctrl+f" {
		overrides["Ctrl+F"] = formatKeyDisplayName(kb.Edit.PageDown)
	}
	if kb.Edit.PageUp != "ctrl+b" {
		overrides["Ctrl+B"] = formatKeyDisplayName(kb.Edit.PageUp)
	}
	if kb.Edit.Quit != "ctrl+c" {
		overrides["Ctrl+C"] = formatKeyDisplayName(kb.Edit.Quit)
	}
	if kb.Edit.SubmitTask != "alt+s" {
		overrides["Alt+S"] = formatKeyDisplayName(kb.Edit.SubmitTask)
	}
	if kb.Edit.SwitchModel != "alt+m" {
		overrides["Alt+M"] = formatKeyDisplayName(kb.Edit.SwitchModel)
	}
	if kb.Edit.ToggleDashboard != "alt+d" {
		overrides["Alt+D"] = formatKeyDisplayName(kb.Edit.ToggleDashboard)
	}

	if kb.Command.ScrollDown != "j" {
		overrides["j"] = formatKeyDisplayName(kb.Command.ScrollDown)
	}
	if kb.Command.ScrollUp != "k" {
		overrides["k"] = formatKeyDisplayName(kb.Command.ScrollUp)
	}
	if kb.Command.PageDown != "f" {
		overrides["f"] = formatKeyDisplayName(kb.Command.PageDown)
	}
	if kb.Command.PageUp != "b" {
		overrides["b"] = formatKeyDisplayName(kb.Command.PageUp)
	}
	if kb.Command.EditMode != "i" {
		overrides["i"] = formatKeyDisplayName(kb.Command.EditMode)
	}
	if kb.Command.CmdToggleHelp != "?" {
		overrides["?"] = formatKeyDisplayName(kb.Command.CmdToggleHelp)
	}
	if kb.Command.SwitchModel != "alt+m" {
		overrides["Alt+M"] = formatKeyDisplayName(kb.Command.SwitchModel)
	}
	if kb.Command.ToggleDashboard != "alt+d" {
		overrides["Alt+D"] = formatKeyDisplayName(kb.Command.ToggleDashboard)
	}
	if kb.Command.Quit != "ctrl+c" {
		// Fallback only: when Edit.Quit is customised, the Ctrl+C display follows the edit-mode key name
		if _, ok := overrides["Ctrl+C"]; !ok {
			overrides["Ctrl+C"] = formatKeyDisplayName(kb.Command.Quit)
		}
	}

	if kb.Edit.NewTab != "ctrl+t" {
		overrides["Ctrl+T"] = formatKeyDisplayName(kb.Edit.NewTab)
	}
	if kb.Edit.PrevTab != "alt+[" {
		overrides["Alt+["] = formatKeyDisplayName(kb.Edit.PrevTab)
	}
	if kb.Edit.NextTab != "alt+]" {
		overrides["Alt+]"] = formatKeyDisplayName(kb.Edit.NextTab)
	}
	if kb.Edit.ClearSession != "alt+c" {
		overrides["Alt+C"] = formatKeyDisplayName(kb.Edit.ClearSession)
	}
	if kb.Edit.CloseTab != "alt+w" {
		overrides["Alt+W"] = formatKeyDisplayName(kb.Edit.CloseTab)
	}
	for i := 1; i <= 9; i++ {
		key := fmt.Sprintf("Alt+%d", i)
		var cfgVal string
		switch i {
		case 1:
			cfgVal = kb.Edit.Tab1
		case 2:
			cfgVal = kb.Edit.Tab2
		case 3:
			cfgVal = kb.Edit.Tab3
		case 4:
			cfgVal = kb.Edit.Tab4
		case 5:
			cfgVal = kb.Edit.Tab5
		case 6:
			cfgVal = kb.Edit.Tab6
		case 7:
			cfgVal = kb.Edit.Tab7
		case 8:
			cfgVal = kb.Edit.Tab8
		case 9:
			cfgVal = kb.Edit.Tab9
		}
		if cfgVal != fmt.Sprintf("alt+%d", i) {
			overrides[key] = formatKeyDisplayName(cfgVal)
		}
	}

	return overrides
}
