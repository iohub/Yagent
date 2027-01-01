// First-run onboarding (docs/config-trim-onboarding-design.md §6).
//
// Why it exists: the template ships a use_provider and a full block with api_key = "your-key", and validation only
// checks for emptiness, so a fresh machine has "a valid config and the TUI starts normally" until the first submitted
// task fails in the LLM call - and that error only goes to ~/.yagent/logs, invisible in the terminal.
//
// The wizard itself does not depend on Yagent/Dispatcher/MCP: it only reads and writes the config file text and,
// optionally, makes one minimal LLM request. So it still runs when the config is too broken to load - exactly when it is needed most.
package tui

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"yagent/internal/config"
	"yagent/internal/llm"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
)

// setupStep is one screen of the wizard. The order is the enum order: welcome -> provider -> default tier -> first-run items -> summary.
type setupStep int

const (
	stepWelcome setupStep = iota
	stepProviders
	stepProviderForm
	stepProbe
	stepDefault
	stepFirstRun
	stepSummary
)

func (s setupStep) title() string {
	switch s {
	case stepWelcome:
		return "WELCOME"
	case stepProviders:
		return "PROVIDERS"
	case stepProviderForm:
		return "PROVIDER"
	case stepProbe:
		return "CONNECTIVITY"
	case stepDefault:
		return "DEFAULT PROVIDER"
	case stepFirstRun:
		return "FIRST-RUN CHOICES"
	case stepSummary:
		return "REVIEW & WRITE"
	}
	return "SETUP"
}

// pendingOp is one pending change to write. Only enter on the summary screen really writes the file,
// so giving up before that means the config file was never touched, byte for byte.
type pendingOp struct {
	kind     string // write | delete | default | firstrun
	provider config.ProviderDraft
	firstRun config.FirstRunDraft
	name     string
	note     string
}

// providerRow is the editable view of one provider block in the config file.
type providerRow struct {
	draft config.ProviderDraft
	refs  []string // who references it (use_provider / fallback_providers)
}

// setupSnapshot is the state the wizard read. It always decodes the raw TOML rather than LoadFromFile:
// "wanting to delete a broken provider" happens exactly when the config no longer loads.
type setupSnapshot struct {
	useProvider string
	providers   []providerRow
	lang        string
	yolo        bool
	fullYolo    bool
	routingMode string
	// browserEnabled nil means the key was never written in [browser] (the default follows DefaultBrowserConfig's true).
	browserEnabled *bool
	llmTimeout     time.Duration
}

// The key source is a two-state line (see the formRows comment in setup_keys.go). A constant rather than a bool:
// all three consumers (load / collect / toggle) need to say which one it is.
const (
	keyFromLiteral = iota
	keyFromEnv
)

// setupWizard is a state machine drivable by two hosts: a standalone program (broken config start, `yagent setup`)
// and fullscreen mode inside the main TUI (/setup). The public surface is only Init/Update/View/SetSize/Done/Saved.
type setupWizard struct {
	path   string
	reason config.SetupReason
	detail string

	step   setupStep
	note   string // the last successful result
	errMsg string // the text of the last failure, shown verbatim without pretty-printing

	snap setupSnapshot

	cursor   int
	fieldIdx int
	inputs   []textarea.Model
	editing  string // the provider name being edited ("" = add a new one)
	keyMode  int    // keyFromLiteral | keyFromEnv, see row 3 of formRows
	// ctxAutoValue remembers the last value filled in from the catalog. It may only be filled in again while
	// still equal to that, so a hand-typed context_window is never overwritten by the catalog (§3.2).
	ctxAutoValue int
	optionalOpen bool // whether the optional area is expanded
	presetOpen   bool // the endpoint preset sub-mode inside the form screen (not a separate screen)
	probing      bool
	probeText    string
	probeLatency time.Duration
	probeStart   time.Time
	probeDone    time.Time
	spinFrame    int
	// probeTarget / probeModel is the live "what is this probe hitting": the probe screen shows it while waiting
	// rather than guessing after the result comes back - that is the one thing that proves the screen is not faking work.
	probeTarget string
	probeModel  string
	// probeErr and probeText are stored separately: mixed into one field, the failure text would be painted green as "the model's answer".
	probeErr string

	// firstRunIdx is the chosen index for each of the 5 first-run items, see firstRunRows in setupRender.
	firstRunIdx [5]int

	// summaryTop is the scroll offset of the summary screen: there is no "select one op" there (all write or none),
	// so j/k only moves the view, not the state.
	summaryTop int

	ops []pendingOp
	// writtenCount is maintained by applyOps: it is not a transaction, and on failure "how many were already written" is the only fact that lets the user recover.
	writtenCount int

	width, height int
	done          bool
	saved         bool
	// standalone is set true by RunSetup: a standalone host must turn done into tea.Quit, otherwise q / ctrl+c only
	// changes the state and the program sits on the last screen. Inside the main TUI it is false -
	// leaving the wizard returns the keyboard, it does not exit yagent.
	standalone bool
}

func (w *setupWizard) Done() bool  { return w.done }
func (w *setupWizard) Saved() bool { return w.saved }

// newSetupWizard reads the current state and lands on the welcome screen.
func newSetupWizard(path string, reason config.SetupReason, detail string) *setupWizard {
	w := &setupWizard{
		path:    path,
		reason:  reason,
		detail:  detail,
		step:    stepWelcome,
		editing: "",
	}
	w.snap = readSetupSnapshot(path)
	w.initFirstRunIdx()
	w.ensureInputs()
	return w
}

// readSetupSnapshot decodes the fields the wizard shows. Anything it cannot decode stays at the zero value -
// this is read-only display, and validate() is still responsible for the legitimacy verdict on the next start.
func readSetupSnapshot(path string) setupSnapshot {
	snap := setupSnapshot{routingMode: "auto", llmTimeout: config.DefaultLLMCallTimeout}
	raw, err := config.DecodeRaw(path)
	if err != nil {
		return snap
	}

	// The [llm] section: use_provider / providers / timeout / routing all live under it
	// ([llm.providers.<name>] and [llm.routing] mode are its sub-tables).
	llm := subMap(raw, "llm")
	snap.useProvider, _ = llm["use_provider"].(string)
	if provs, ok := llm["providers"].(map[string]any); ok {
		names := make([]string, 0, len(provs))
		for n := range provs {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			entry, ok := provs[n].(map[string]any)
			if !ok {
				continue
			}
			snap.providers = append(snap.providers, providerRow{
				draft: draftFromEntry(n, entry),
				refs:  config.ProviderRefs(raw, n),
			})
		}
	}
	if r, ok := llm["routing"].(map[string]any); ok {
		if m, ok := r["mode"].(string); ok && m != "" {
			snap.routingMode = m
		}
	}
	if s, ok := llm["timeout"].(string); ok {
		if d, err := time.ParseDuration(s); err == nil {
			snap.llmTimeout = d
		}
	}

	if a, ok := raw["agent"].(map[string]any); ok {
		snap.lang, _ = a["lang"].(string)
		// yolo_mode is an enum (off | workspace | full) that the onboarding page still shows in three tiers;
		// folding it into two booleans is only for reuse of the page: full implies workspace + full.
		mode, _ := a["yolo_mode"].(string)
		switch strings.ToLower(strings.TrimSpace(mode)) {
		case "full":
			snap.yolo, snap.fullYolo = true, true
		case "workspace":
			snap.yolo = true
		}
	}
	if b, ok := raw["browser"].(map[string]any); ok {
		if e, ok := b["enable"].(bool); ok {
			snap.browserEnabled = &e
		}
	}
	return snap
}

// subMap drills down a key path layer by layer; a non-map layer returns nil.
func subMap(m map[string]any, keys ...string) map[string]any {
	var cur any = m
	for _, k := range keys {
		next, ok := cur.(map[string]any)[k]
		if !ok {
			return nil
		}
		cur = next
	}
	out, _ := cur.(map[string]any)
	return out
}

func draftFromEntry(name string, entry map[string]any) config.ProviderDraft {
	d := config.ProviderDraft{Name: name}
	d.Model, _ = entry["model"].(string)
	d.APIBaseURL, _ = entry["api_base_url"].(string)
	d.APIKey, _ = entry["api_key"].(string)
	d.APIKeyEnv, _ = entry["api_key_env"].(string)
	d.APIFormat, _ = entry["api_format"].(string)
	d.ReasoningEffort, _ = entry["reasoning_effort"].(string)
	d.MaxTokens = intAt(entry["max_tokens"])
	d.ContextWindow = intAt(entry["context_window"])
	if f, ok := entry["temperature"].(int64); ok {
		d.Temperature = float64(f)
	}
	if f, ok := entry["temperature"].(float64); ok {
		d.Temperature = f
	}
	return d
}

func intAt(v any) int {
	n, _ := v.(int64) // BurntSushi decodes TOML integers as int64
	return int(n)
}

// effectiveProviders is what the list screen shows: current file state plus queued additions, edits and deletions.
func (w *setupWizard) effectiveProviders() []providerRow {
	out := append([]providerRow{}, w.snap.providers...)
	for _, op := range w.ops {
		switch op.kind {
		case "write":
			replaced := false
			for i := range out {
				if out[i].draft.Name == op.provider.Name {
					out[i].draft = op.provider
					replaced = true
					break
				}
			}
			if !replaced {
				out = append(out, providerRow{draft: op.provider})
			}
		case "delete":
			for i := range out {
				if out[i].draft.Name == op.name {
					out = append(out[:i], out[i+1:]...)
					break
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].draft.Name < out[j].draft.Name })
	return out
}

// rowAt returns the row under the cursor; an empty list yields a zero-value row.
func (w *setupWizard) rowAt(rows []providerRow) providerRow {
	if len(rows) == 0 {
		return providerRow{}
	}
	if w.cursor >= len(rows) {
		w.cursor = len(rows) - 1
	}
	return rows[w.cursor]
}

// pendingFor finds the queued write for a provider (editing again resumes the same op).
func (w *setupWizard) pendingFor(name string) (config.ProviderDraft, bool) {
	for _, op := range w.ops {
		if op.kind == "write" && op.provider.Name == name {
			return op.provider, true
		}
	}
	return config.ProviderDraft{}, false
}

func (w *setupWizard) dropOpsFor(name string) {
	kept := w.ops[:0]
	for _, op := range w.ops {
		if (op.kind == "write" && op.provider.Name == name) || (op.kind == "delete" && op.name == name) {
			continue
		}
		kept = append(kept, op)
	}
	w.ops = kept
}

func (w *setupWizard) dropOpsOfKind(kind string) {
	kept := w.ops[:0]
	for _, op := range w.ops {
		if op.kind == kind {
			continue
		}
		kept = append(kept, op)
	}
	w.ops = kept
}

// queueProviderOp validates and queues the draft from the form.
// Only local checks here (legal name / has a model / has a key source / has a base_url); "does this endpoint accept
// this key" is the probe screen's job - the validator does not use the network, and the probe does not pretend to validate.
//
// base_url was not checked before: config.WriteProvider only requires "base_url and the key source are not both empty",
// while validate() requires every provider to have a base_url (config.go:592). So a key with no URL passed through to
// disk and the next start failed to load - exactly the reason this wizard exists.
func (w *setupWizard) queueProviderOp() {
	d := w.collectDraft()
	if err := config.IsValidProviderName(d.Name); err != nil {
		w.errMsg = strings.TrimPrefix(err.Error(), "config: ")
		return
	}
	if d.APIBaseURL == "" {
		w.errMsg = "api_base_url is required (startup validates it for every provider)"
		return
	}
	if d.Model == "" {
		w.errMsg = "model is required"
		return
	}
	if d.APIKey == "" && d.APIKeyEnv == "" {
		w.errMsg = "either api_key or api_key_env is required"
		return
	}
	w.errMsg = ""
	w.note = ""
	if d.APIKeyEnv != "" {
		if v, ok := os.LookupEnv(d.APIKeyEnv); !ok || v == "" {
			// Not blocked: someone who writes .env and restarts is on their way. The probe will fail honestly and name that variable.
			w.note = fmt.Sprintf("note: $%s is not set in this shell", d.APIKeyEnv)
		}
	}
	w.dropOpsFor(d.Name)
	w.ops = append(w.ops, pendingOp{
		kind:     "write",
		provider: d,
		note:     fmt.Sprintf("write [llm.providers.%s]", d.Name),
	})
	w.editing = d.Name
	w.step = stepProviders
}

// queueDeleteOp queues a delete. When it is still referenced it refuses and shows the reference sites - make the user
// fix the references first rather than write a file that fails to load next start.
func (w *setupWizard) queueDeleteOp(name string) {
	if refs := w.referencesTo(name); len(refs) > 0 {
		w.errMsg = fmt.Sprintf("%s is still referenced by: %s", name, strings.Join(refs, ", "))
		return
	}
	w.dropOpsFor(name)
	w.ops = append(w.ops, pendingOp{kind: "delete", name: name, note: "delete [llm.providers." + name + "]"})
	w.errMsg = ""
	if w.editing == name {
		w.editing = ""
	}
}

// queueDefaultOp queues "make this provider the default". The list screen's s and the default tier screen's enter
// share this implementation: if the two each wrote their own op, the reference scan (referencesTo) would have to know two shapes.
func (w *setupWizard) queueDefaultOp(name string) {
	w.dropOpsOfKind("default")
	w.ops = append(w.ops, pendingOp{
		kind: "default", name: name, note: `use_provider = "` + name + `"`,
	})
}

// referencesTo recomputes references on the CURRENT view: queued default changes count too,
// otherwise deleting a provider just made default would pass all the way to disk before failing.
func (w *setupWizard) referencesTo(name string) []string {
	def := w.snap.useProvider
	for _, op := range w.ops {
		if op.kind == "default" {
			def = op.name
		}
		if op.kind == "firstrun" && op.firstRun.UseProvider != "" {
			def = op.firstRun.UseProvider
		}
	}
	if def == name {
		return []string{"llm.use_provider"}
	}
	for _, row := range w.effectiveProviders() {
		for _, r := range row.refs {
			if strings.HasPrefix(r, "llm.providers."+name+".") {
				return []string{r}
			}
		}
	}
	return nil
}

// applyOps writes the file op by op in queue order, stopping at the first failure.
// It is not a transaction: earlier ops are already on disk, so the error must say "which note failed" and
// "how many were written" for the user to fix the rest. Pretending "nothing happened" would be a lie.
func (w *setupWizard) applyOps() error {
	w.writtenCount = 0
	for _, op := range w.ops {
		var err error
		switch op.kind {
		case "write":
			err = config.WriteProvider(w.path, op.provider)
		case "delete":
			err = config.DeleteProvider(w.path, op.name)
		case "default":
			err = config.PersistUseProvider(w.path, "llm", op.name)
		case "firstrun":
			err = config.WriteFirstRun(w.path, op.firstRun)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", op.note, err)
		}
		w.writtenCount++
	}
	return nil
}

// probeResultMsg is the result of one connectivity probe. Both the latency and the text must come from a real
// round trip, otherwise this screen hands the user false assurance.
type probeResultMsg struct {
	text    string
	latency time.Duration
	err     error
}

// probeTimeout being much shorter than [llm] timeout is deliberate: the probe only asks "does this endpoint accept
// this key", not that the model finish thinking about the question.
const probeTimeout = 30 * time.Second

// probeTickMsg drives the spinner cell: the timing and frame table are the wizard's own, with no shared animation package (decision DD).
type probeTickMsg struct{}

// probeTickInterval is the timing seam: tests shorten it rather than sleeping for a frame.
var probeTickInterval = 120 * time.Millisecond

func tickProbe() tea.Cmd {
	return tea.Tick(probeTickInterval, func(time.Time) tea.Msg { return probeTickMsg{} })
}

// startProbeCmd sends one minimal request (no tools, a tiny max_tokens) and attaches the spinner tick.
func (w *setupWizard) startProbeCmd(d config.ProviderDraft) tea.Cmd {
	w.probing = false
	w.probeText = ""
	w.probeErr = ""
	w.probeLatency = 0
	w.note = ""
	w.errMsg = ""
	if d.Model == "" || (d.APIKey == "" && d.APIKeyEnv == "") {
		w.errMsg = "cannot probe: model and a key are both required"
		return nil
	}
	w.probing = true
	w.spinFrame = 0
	w.probeStart = time.Now()
	w.probeTarget = d.APIBaseURL
	w.probeModel = d.Model
	probe := func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		defer cancel()
		start := time.Now()
		provider := &config.ProviderConfig{
			Model:           d.Model,
			APIBaseURL:      d.APIBaseURL,
			APIKey:          d.APIKey,
			ApiFormat:       d.APIFormat,
			ReasoningEffort: d.ReasoningEffort,
			MaxTokens:       16,
		}
		engine := llm.NewEngine(provider, config.LLMConfig{Timeout: probeTimeout, MaxRetries: 0})
		resp, err := engine.GenerateContent(ctx,
			[]llm.Message{{Role: llm.RoleUser, Content: "Reply with exactly: ok"}},
			nil,
			&llm.CallOptions{MaxTokens: 16},
		)
		if err != nil {
			return probeResultMsg{err: err, latency: time.Since(start)}
		}
		choice, choiceErr := resp.FirstChoice()
		if choiceErr != nil {
			return probeResultMsg{err: choiceErr, latency: time.Since(start)}
		}
		return probeResultMsg{text: strings.TrimSpace(choice.Content), latency: time.Since(start)}
	}
	return tea.Batch(probe, tickProbe())
}

// probeHost puts only scheme+host on screen: a URL carrying a token should not be laid out in full in the terminal,
// and the path says nothing about "does this endpoint accept this key".
func probeHost(baseURL string) string {
	s := strings.TrimSpace(baseURL)
	if s == "" {
		return "(no base_url)"
	}
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	return s
}

func (w *setupWizard) Init() tea.Cmd { return nil }
