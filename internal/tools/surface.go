package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"

	"yagent/internal/config"
	"yagent/internal/llm"
	"yagent/internal/telemetry"
	"yagent/internal/toolspec"
)

// Surface is an Agent's tool surface for one run:
//   - resolves the tools the profile should have and builds their adapters (replacing 5 lookupToolFunc switches);
//   - holds deferred schema state: a Cold tool appears in the catalog as name+Brief only,
//     and gets its full parameter declaration after the model calls load_tool (or we teach it once as a fallback);
//   - materialize is append-only and never revokes, so the tool list does not flicker.
//
// Defs() must be re-read on every step: that is what makes deferred work, and it also removes
// the old limitation that "a Custom Agent registered in this turn only becomes visible next turn".
type Surface struct {
	mu sync.Mutex

	profile  toolspec.Profile
	deps     *toolspec.Deps
	opts     SurfaceOptions
	adapters map[string]*Adapter
	tiers    map[string]toolspec.Frequency
	// advertised is the cached full declaration list; invalidated after materialize/Add.
	advertised []llm.ToolDef
	catalog    string
	// materialized records the Cold tools whose full schema has been fetched.
	materialized map[string]bool
	skipped      []toolspec.SkippedTool
	// ptcCatalog is the spec catalog "allowed to be called back from PTC scripts" (Callers contains CallerProgrammatic),
	// the single source of the manifest. It only records eligibility; visibility (whether a cold tool was fetched) is decided in PTCManifest.
	ptcCatalog map[string]toolspec.PTCatalogEntry
}

// SurfaceOptions controls deferred behaviour. With Deferred=false every tool carries its full declaration,
// which reverts this refactor to the historic behaviour and is the switch left for troubleshooting.
type SurfaceOptions struct {
	Deferred     bool
	BudgetTokens int
}

// NewSurface builds the tool surface from the profile and dependencies. Missing deps capabilities do not error:
// the affected tools are skipped and recorded in Skipped(), which the assembly self-check prints.
func NewSurface(profile toolspec.Profile, deps *toolspec.Deps, opts SurfaceOptions) *Surface {
	if deps == nil {
		deps = &toolspec.Deps{AgentName: profile.Agent}
	}
	s := &Surface{
		profile:      profile,
		deps:         deps,
		opts:         opts,
		adapters:     make(map[string]*Adapter),
		tiers:        make(map[string]toolspec.Frequency),
		materialized: make(map[string]bool),
		ptcCatalog:   make(map[string]toolspec.PTCatalogEntry),
	}
	// The deferred switch belongs to Surface: the two fields a caller (or a test probe) pre-fills must not
	// be treated as "already on", otherwise opts.Deferred=false would not turn it off cleanly.
	if opts.Deferred {
		// The executor of load_tool is Surface itself; it must be attached before Match,
		// otherwise its Available check excludes itself.
		deps.LoadTool = s.executeLoadTool
		deps.DeferSchemas = true
	} else {
		deps.LoadTool = nil
		deps.DeferSchemas = false
	}
	// The PTC port is Surface itself too (same shape as deps.LoadTool): it must be attached before rebuild(),
	// otherwise the Available checks of the six ptc_* tools (ptcAvailable looks at whether d.PTC is nil) all say no.
	// With [tools.ptc] off it is explicitly set to nil — a pre-filled port must not enable PTC by itself.
	if config.GlobalPTC().Enabled {
		deps.PTC = s
	} else {
		deps.PTC = nil
	}
	s.rebuild()
	// Funnel stage one (metrics only, no assembly change): only after assembly can we tell whether PTC was disabled / unavailable /
	// exposed — off, on but preconditions unmet, or the model really sees ptc_run: the three cases explain "low adoption"
	// completely differently, and the metric cannot distinguish them unless split.
	telemetry.RecordPTCSurface(s.ptcStage(), profile.Agent)
	return s
}

// ptcStage normalizes where this assembly sits in the PTC funnel into one of three stages:
//   - disabled:    [tools.ptc].enabled = false (the previous step set deps.PTC to nil, so all six tools are rejected);
//   - unavailable: enabled but a precondition is unmet (python3 not on PATH / script root unusable), so all six tools
//     went to Skipped() together;
//   - exposed:     enabled and ptc_run really is on the tool surface.
//
// Reads only s.adapters: NewSurface calls it at construction time, so there are no concurrent readers; no need
// to copy Names() (allocating + sorting) just for one count.
func (s *Surface) ptcStage() string {
	if !config.GlobalPTC().Enabled {
		return telemetry.PTCStageDisabled
	}
	if _, ok := s.adapters["ptc_run"]; ok {
		return telemetry.PTCStageExposed
	}
	return telemetry.PTCStageUnavailable
}

// NewSurfaceFromAdapters builds a tool surface holding only the given adapters: no registry lookup, no deferred
// handling (zero opts => hidden() is always false => Lookup is always StateReady).
//
// It exists not for convenience but to **keep tests from carrying a second carrier**: once the execution loop
// asks Surface "does this tool exist, is it read-only, what is its declaration", tests must express "which tools
// this Agent has" through Surface too. Before C3 tests stuffed ExecutorConfig.Adapters while production only
// filled Surface, so the parallel predicate scanned a list that was always empty in production — tests green, parallelism never happened (design R1).
func NewSurfaceFromAdapters(agentDisplay string, adapters ...*Adapter) *Surface {
	s := &Surface{
		profile:      toolspec.Profile{Agent: agentDisplay},
		deps:         &toolspec.Deps{AgentName: agentDisplay},
		adapters:     make(map[string]*Adapter, len(adapters)),
		tiers:        make(map[string]toolspec.Frequency, len(adapters)),
		materialized: make(map[string]bool),
	}
	for _, ad := range adapters {
		if ad == nil || ad.Name() == "" {
			continue
		}
		s.adapters[ad.Name()] = ad
		s.tiers[ad.Name()] = toolspec.Hot
	}
	s.invalidate()
	return s
}

// rebuild resolves the profile → evaluates availability → builds adapters → computes tiers and the catalog.
// Every rejected tool is recorded in Skipped() with a reason; nothing is dropped silently.
func (s *Surface) rebuild() {
	specs := toolspec.MatchAll(s.profile, s.deps)
	ordered := make([]string, 0, len(specs))
	for _, spec := range specs {
		if ok, reason := spec.AvailableFor(s.deps); !ok {
			s.skipped = append(s.skipped, toolspec.SkippedTool{Name: spec.Name, Reason: reason})
			continue
		}
		fn, err := spec.Build(s.deps)
		if err != nil {
			s.skipped = append(s.skipped, toolspec.SkippedTool{Name: spec.Name, Reason: err.Error()})
			continue
		}
		ad := NewAdapter(spec.Name, spec.Description(s.deps), fn).
			WithSchema(spec.Parameters()).
			WithReadOnly(spec.IsReadOnly()).
			WithBrief(spec.Brief)
		s.adapters[spec.Name] = ad
		s.tiers[spec.Name] = s.profile.Tier(spec)
		s.recordPTC(spec)
		ordered = append(ordered, spec.Name)
	}

	// External tools (MCP) go through a second channel: not in the global registry, filtered by the profile matrix and appended.
	// The profile is the only expression of "who gets external capabilities" — without this filter, chat / browser would also see
	// third-party tools, and the matrix in §4.5 is exactly what that review produced.
	for _, spec := range s.deps.ExternalSpecs {
		if spec == nil {
			continue
		}
		if !spec.Effect.Has(s.profile.Grant) || spec.Effect.Has(s.profile.Deny) {
			continue
		}
		if s.adapters[spec.Name] != nil {
			s.skipped = append(s.skipped, toolspec.SkippedTool{Name: spec.Name, Reason: "与静态工具同名，静态优先"})
			continue
		}
		if ok, reason := spec.AvailableFor(s.deps); !ok {
			s.skipped = append(s.skipped, toolspec.SkippedTool{Name: spec.Name, Reason: reason})
			continue
		}
		fn, err := spec.Build(s.deps)
		if err != nil {
			s.skipped = append(s.skipped, toolspec.SkippedTool{Name: spec.Name, Reason: err.Error()})
			continue
		}
		ad := NewAdapter(spec.Name, spec.Description(s.deps), fn).
			WithSchema(spec.Parameters()).
			WithReadOnly(spec.IsReadOnly()).
			WithBrief(spec.Brief)
		s.adapters[spec.Name] = ad
		s.tiers[spec.Name] = spec.Frequency
		s.recordPTC(spec)
		ordered = append(ordered, spec.Name)
	}
	// A guard is attached centrally: three appenders used to each remember to call it, and one miss produced
	// a tool without the workspace boundary check. After centralizing construction that hole is gone.
	SetGuardOnAdapters(adaptersFor(s.adapters, ordered), guardOf(s.deps))
	s.applyBudget(ordered)
	s.invalidate()
}

// applyBudget downgrades Warm tools to Cold, largest declaration first, when the per-step declaration budget is exceeded.
// Only Warm is touched: Hot is an explicit choice, Cold is already in the catalog, and Validate() blocks control-flow tools from degrading.
func (s *Surface) applyBudget(ordered []string) {
	if !s.opts.Deferred || s.opts.BudgetTokens <= 0 {
		return
	}
	for {
		if s.opts.BudgetTokens-s.estimatedTokens(ordered) >= 0 {
			return
		}
		candidate := s.warmestLargest(ordered)
		if candidate == "" {
			return // never touch Hot however tight the budget: degrading control flow or meta tools would leave the model unable to finish
		}
		s.tiers[candidate] = toolspec.Cold
	}
}

// warmestLargest returns the name of the Warm tool with the largest declaration; empty string when there is nothing to pick.
func (s *Surface) warmestLargest(ordered []string) string {
	best, bestSize := "", -1
	for _, name := range ordered {
		if s.tiers[name] != toolspec.Warm {
			continue
		}
		if size := s.declarationSize(name); size > bestSize {
			best, bestSize = name, size
		}
	}
	return best
}

// declarationSize is the byte size of the tool's full declaration.
func (s *Surface) declarationSize(name string) int {
	ad, ok := s.adapters[name]
	if !ok {
		return 0
	}
	data, err := json.Marshal(ad.ToToolDef())
	if err != nil {
		return 0
	}
	return len(data)
}

// estimatedTokens estimates the total declaration size that will be sent.
// Byte count is used instead of tiktoken: the number only decides the downgrade order and is computed every step,
// so the tokenizer CPU cost is not worth it; the error does not change "who degrades first".
func (s *Surface) estimatedTokens(ordered []string) int {
	total := 0
	for _, name := range ordered {
		if s.tiers[name] == toolspec.Cold && !s.materialized[name] {
			total += len(name) + len(catalogBrief(s.adapters[name], name)) + 8 // one line in the catalog
			continue
		}
		total += s.declarationSize(name) / 4
	}
	return total
}

func (s *Surface) invalidate() {
	s.advertised = nil
	s.catalog = ""
}

// Defs returns the full tool declarations sent to the model this step (sorted by name, keeping the provider prefix stable).
func (s *Surface) Defs() []llm.ToolDef {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.advertised != nil {
		return s.advertised
	}

	defs := make([]llm.ToolDef, 0, len(s.adapters))
	for name, ad := range s.adapters {
		if s.hidden(name) {
			continue
		}
		defs = append(defs, ad.ToToolDef())
	}
	// With no cold tool pending, load_tool is just noise.
	if _, pending := s.pendingCatalog(); !pending {
		defs = dropToolByName(defs, "load_tool")
	}
	SortToolDefs(defs)
	s.advertised = defs
	return defs
}

// Catalog is the cold tool directory injected into the system prompt; empty string when there are no cold tools.
func (s *Surface) Catalog() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.catalog != "" {
		return s.catalog
	}
	lines, ok := s.catalogLines()
	if !ok {
		s.catalog = ""
		return ""
	}
	s.catalog = strings.Join(lines, "\n")
	return s.catalog
}

// catalogLines generates the catalog body. The catalog exists only when there are cold tools, and then load_tool must be present.
func (s *Surface) catalogLines() ([]string, bool) {
	names, pending := s.pendingCatalog()
	if !pending {
		return nil, false
	}
	lines := []string{
		"## Deferred tools",
		"You currently see only their name and one-line summary. Call `load_tool` with the names you need to fetch their full parameter schema, then call them. Batch several names into one call.",
	}
	for _, name := range names {
		lines = append(lines, "- "+name+": "+catalogBrief(s.adapters[name], name))
	}
	return lines, true
}

// pendingCatalog returns the names of cold tools whose schema has not been fetched yet (sorted).
func (s *Surface) pendingCatalog() ([]string, bool) {
	if !s.opts.Deferred {
		return nil, false
	}
	var names []string
	for name, tier := range s.tiers {
		if tier != toolspec.Cold || s.materialized[name] {
			continue
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, false
	}
	sort.Strings(names)
	return names, true
}

// hidden reports whether the tool should currently be absent from the full declarations.
// With deferred off nothing is hidden — the switch must be able to revert the historic behaviour entirely.
func (s *Surface) hidden(name string) bool {
	if !s.opts.Deferred {
		return false
	}
	if name == "load_tool" {
		_, pending := s.pendingCatalog()
		return !pending
	}
	return s.tiers[name] == toolspec.Cold && !s.materialized[name]
}

// ToolState is the three-state result of Lookup.
type ToolState int

const (
	// StateReady: full declaration present, executes normally.
	StateReady ToolState = iota
	// StateColdKnown: in the registry, but the model has not fetched the schema yet.
	StateColdKnown
	// StateUnknown: this Agent does not have this tool at all.
	StateUnknown
)

// Lookup returns the adapter and visibility state by name. The execution loop decides "run / teach first / not found" from it.
func (s *Surface) Lookup(name string) (*Adapter, ToolState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ad, ok := s.adapters[name]
	if !ok {
		return nil, StateUnknown
	}
	if s.hidden(name) {
		return ad, StateColdKnown
	}
	return ad, StateReady
}

// Materialize fetches the full schema of the given cold tools and makes them part of the full declarations from the next step.
// The text returned to the model contains each tool's name/description/parameters.
func (s *Surface) Materialize(names []string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.opts.Deferred {
		return "", fmt.Errorf("deferred schema 未启用（[tools.deferred] enabled=false）")
	}
	if len(names) == 0 {
		return "", fmt.Errorf("names 不能为空")
	}
	if len(names) > maxLoadToolNames {
		names = names[:maxLoadToolNames]
	}

	var loaded []string
	var unknown []string
	var notDeferred []string
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		ad, ok := s.adapters[name]
		if !ok {
			unknown = append(unknown, name)
			continue
		}
		if !s.hidden(name) {
			// Already in the full declarations (not Cold, or already fetched): do not register again, just answer with a hint.
			notDeferred = append(notDeferred, name)
			continue
		}
		s.materialized[name] = true
		s.invalidate()
		loaded = append(loaded, schemaText(ad, name))
	}

	var b strings.Builder
	for _, l := range loaded {
		b.WriteString(l)
		b.WriteString("\n")
	}
	if len(loaded) > 0 {
		b.WriteString("Now call the tool with these parameters.\n")
	}
	if len(notDeferred) > 0 {
		fmt.Fprintf(&b, "Already available (no need to load): %s\n", strings.Join(notDeferred, ", "))
	}
	if len(unknown) > 0 {
		fmt.Fprintf(&b, "Unknown: %s\n", strings.Join(unknown, ", "))
		if pending, ok := s.pendingCatalog(); ok {
			fmt.Fprintf(&b, "Deferred tools available to load: %s\n", strings.Join(pending, ", "))
		} else {
			b.WriteString("No deferred tools remain in this run.\n")
		}
	}
	if len(loaded) == 0 && len(notDeferred) == 0 && len(unknown) == 0 {
		return "", fmt.Errorf("names 里没有可加载的工具")
	}
	return b.String(), nil
}

func (s *Surface) executeLoadTool(_ context.Context, params map[string]interface{}) (interface{}, error) {
	names := stringSliceParam(params, "names")
	if len(names) == 0 {
		return nil, fmt.Errorf("load_tool requires a non-empty 'names' array")
	}
	return s.Materialize(names)
}

// Add appends a spec registered at runtime (the Meta-designed Custom Agent's delegate_<name>).
// It is executable immediately after being appended, and because Defs() is recomputed every step, visible to the model on the next step of the same turn.
func (s *Surface) Add(specs ...*toolspec.Spec) []toolspec.SkippedTool {
	s.mu.Lock()
	defer s.mu.Unlock()

	var skipped []toolspec.SkippedTool
	added := make([]*Adapter, 0, len(specs))
	for _, spec := range specs {
		if spec == nil {
			continue
		}
		if s.adapters[spec.Name] != nil {
			// A duplicate append would silently swap the executor (the old adapter may still be referenced by an in-flight step).
			// Today only the Meta registration path can get here, and a same-name Custom Agent is already
			// rejected by metaHandler.Register, so this is defensive: record and ignore.
			skipped = append(skipped, toolspec.SkippedTool{Name: spec.Name, Reason: "同名工具已存在，忽略重复注册"})
			continue
		}
		if ok, reason := spec.AvailableFor(s.deps); !ok {
			skipped = append(skipped, toolspec.SkippedTool{Name: spec.Name, Reason: reason})
			continue
		}
		fn, err := spec.Build(s.deps)
		if err != nil {
			skipped = append(skipped, toolspec.SkippedTool{Name: spec.Name, Reason: err.Error()})
			continue
		}
		ad := NewAdapter(spec.Name, spec.Description(s.deps), fn).
			WithSchema(spec.Parameters()).
			WithReadOnly(spec.IsReadOnly()).
			WithBrief(spec.Brief)
		s.adapters[spec.Name] = ad
		s.tiers[spec.Name] = spec.Frequency
		s.recordPTC(spec)
		added = append(added, ad)
	}
	if len(added) > 0 {
		SetGuardOnAdapters(added, guardOf(s.deps))
		s.invalidate()
	}
	return skipped
}

// Materialized returns the tool names whose schema was fetched (sorted), for rollout persistence.
func (s *Surface) Materialized() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.materialized))
	for name, on := range s.materialized {
		if on {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// RestoreMaterialized restores the previous fetch record on /resume so a resumed run does not pay for load_tool again.
func (s *Surface) RestoreMaterialized(names []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, name := range names {
		if _, ok := s.adapters[name]; ok && !s.materialized[name] {
			s.materialized[name] = true
			changed = true
		}
	}
	if changed {
		s.invalidate()
	}
}

// Skipped returns the tools not registered because a dependency was missing, with the reason.
func (s *Surface) Skipped() []toolspec.SkippedTool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]toolspec.SkippedTool(nil), s.skipped...)
}

// Adapters returns all built adapters (sorted by name), for tests and catalog display alignment.
func (s *Surface) Adapters() []*Adapter {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := make([]string, 0, len(s.adapters))
	for name := range s.adapters {
		names = append(names, name)
	}
	sort.Strings(names)
	return adaptersFor(s.adapters, names)
}

// Names returns every tool name on the surface (sorted), used by golden tests.
func (s *Surface) Names() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.adapters))
	for name := range s.adapters {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Tier reports the actual frequency tier of a tool at the current setting. With deferred off everything is Hot —
// tiers are a deferred concept, and with it off there is no "cold tool".
func (s *Surface) Tier(name string) toolspec.Frequency {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.opts.Deferred {
		return toolspec.Hot
	}
	return s.tiers[name]
}

func adaptersFor(m map[string]*Adapter, names []string) []*Adapter {
	out := make([]*Adapter, 0, len(names))
	for _, n := range names {
		if ad, ok := m[n]; ok {
			out = append(out, ad)
		}
	}
	return out
}

func guardOf(deps *toolspec.Deps) *WorkspaceGuard {
	g, ok := deps.Guard.(*WorkspaceGuard)
	if !ok {
		return nil
	}
	return g
}

func dropToolByName(defs []llm.ToolDef, name string) []llm.ToolDef {
	out := defs[:0]
	for _, d := range defs {
		if d.Function.Name == name {
			continue
		}
		out = append(out, d)
	}
	return out
}

// maxLoadToolNames matches maxItems for load_tool in schemas.json.
const maxLoadToolNames = 8

func schemaText(ad *Adapter, name string) string {
	payload := map[string]interface{}{
		"name":        name,
		"description": ad.Description(),
		"parameters":  ad.schema,
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return name + ": schema unavailable: " + err.Error()
	}
	return string(data)
}

// catalogBrief is the one-line blurb for a cold tool in the catalog. Precedence:
// the adapter's own Brief > the static registry Brief > the first sentence of the description.
//
// Why the adapter comes first: toolspec.Brief(name) looks at the static registry, and
// dynamic tools (external MCP) are not there — if the order were reversed Spec.Brief would be useless for them and
// the catalog would show a truncated English description.
func catalogBrief(ad *Adapter, name string) string {
	if ad != nil {
		if b := ad.Brief(); b != "" {
			return b
		}
	}
	if b := toolspec.Brief(name); b != "" {
		return b
	}
	if ad == nil {
		return name
	}
	return truncateRunes(toolspec.FirstSentence(ad.Description()), 60)
}

// ---------- PTC port (toolspec.PTCPort) ----------

// recordPTC registers the specs "allowed to be called back from PTC scripts" in ptcCatalog — the single source of the manifest.
// The caller must already hold the lock (rebuild runs at construction, Add holds the lock throughout).
//
// Only those with Programmatic() true are kept: a direct-only tool should not even have an entry, otherwise PTCCall would
// have to re-check eligibility on a wider map, and one missed check would let a script call run_bash. Output takes Inline.Output
// first (dynamic specs carry it), otherwise falls back to output in schemas.json (static specs).
func (s *Surface) recordPTC(spec *toolspec.Spec) {
	if !spec.Programmatic() {
		return
	}
	out := ptcOutputSchema(spec)
	if len(out) == 0 {
		// Validate already guarantees a programmatic tool has an output; this is a second check to keep
		// entries "without an output declaration" out of the manifest — scripts would otherwise guess field names from an empty schema.
		return
	}
	if s.ptcCatalog == nil {
		s.ptcCatalog = make(map[string]toolspec.PTCatalogEntry)
	}
	s.ptcCatalog[spec.Name] = toolspec.PTCatalogEntry{
		Name:        spec.Name,
		Description: spec.Description(s.deps),
		Parameters:  spec.Parameters(),
		Output:      out,
	}
}

func ptcOutputSchema(spec *toolspec.Spec) map[string]interface{} {
	if spec.Inline != nil && len(spec.Inline.Output) > 0 {
		return spec.Inline.Output
	}
	out, _ := toolspec.GetOutputSchema(spec.Name)
	return out
}

// PTCManifest returns the tool declarations currently allowed to be called from PTC scripts (sorted by name).
//
// Only entries with hidden(name)==false (= StateReady) are kept: putting a cold tool in the manifest before its schema
// is fetched would let scripts call a tool whose arguments they do not know; and a PTC script may not make a cold tool "hot"
// itself (that is the model's direct load_tool call, and PTCCall does not Materialize either).
func (s *Surface) PTCManifest() []toolspec.PTCatalogEntry {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]toolspec.PTCatalogEntry, 0, len(s.ptcCatalog))
	for name, entry := range s.ptcCatalog {
		if _, ok := s.adapters[name]; !ok {
			continue
		}
		if s.hidden(name) {
			continue
		}
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// PTCCall calls by name a tool that scripts are allowed to call back.
//
// Four gates, all required:
//  1. Lookup → must be StateReady: unknown tools and cold tools whose schema is not fetched are rejected;
//  2. an entry in ptcCatalog: a runtime re-check of Programmatic eligibility (profiles and external specs can change);
//  3. a second argument check: required present, unknown keys rejected, basic types matching the schema — scripts are generated, and
//     "a misspelled field silently ignored" yields a wrong conclusion reached with default values;
//  4. Adapter.Call: guard.Check / RequestAuth → fn → json.Marshal.
//
// The return is the tool result itself; plain string results are wrapped as {"text": ...} (the object
// convention of toolspec.Schema.Output) — all tools look the same to generated code, with no guessing whether the result is a dict.
func (s *Surface) PTCCall(ctx context.Context, name, argsJSON string) (interface{}, error) {
	ad, state := s.Lookup(name)
	if state != StateReady || ad == nil {
		return nil, fmt.Errorf("工具 %s 不允许被 PTC 脚本调用（此刻不在工具面上）", name)
	}
	entry, ok := s.ptcEntry(name)
	if !ok {
		return nil, fmt.Errorf("工具 %s 不允许被 PTC 脚本调用（未声明 CallerProgrammatic）", name)
	}
	args, err := decodePTCArgs(argsJSON, entry.Parameters)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	payload, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("%s: 参数无法序列化: %w", name, err)
	}
	raw, err := ad.Call(ctx, string(payload))
	if err != nil {
		return nil, err
	}
	var result interface{}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		return nil, fmt.Errorf("%s: 工具结果不是合法 JSON: %w", name, err)
	}
	if str, ok := result.(string); ok {
		return map[string]interface{}{"text": str}, nil
	}
	return result, nil
}

func (s *Surface) ptcEntry(name string) (toolspec.PTCatalogEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.ptcCatalog[name]
	return e, ok
}

// decodePTCArgs decodes and validates the argument object sent by the script, returning a normalized map.
//
// json.Decoder + UseNumber keeps numbers as json.Number without a float64 round trip
// (large integers lose precision in float64, and a parameter like start_line turning into 1.0000000000000002
// would be rejected by the type check). Required present, unknown keys rejected, basic types matching the schema.
func decodePTCArgs(argsJSON string, schema map[string]interface{}) (map[string]interface{}, error) {
	trimmed := strings.TrimSpace(argsJSON)
	if trimmed == "" {
		trimmed = "{}"
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var raw interface{}
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("参数不是合法 JSON: %v", err)
	}
	if dec.More() {
		return nil, fmt.Errorf("参数不是单个 JSON 对象（后面还有多余内容）")
	}
	obj, ok := raw.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("参数必须是 JSON 对象，收到 %T", raw)
	}

	props, _ := schema["properties"].(map[string]interface{})
	for _, req := range schemaRequired(schema) {
		if _, present := obj[req]; !present {
			return nil, fmt.Errorf("缺少必填参数 %s（可用：%s）", req, ptcArgNames(props))
		}
	}
	for key, val := range obj {
		prop, known := props[key]
		if !known {
			return nil, fmt.Errorf("未知参数 %s（可用：%s）", key, ptcArgNames(props))
		}
		if err := checkPTCArgType(key, val, prop); err != nil {
			return nil, err
		}
	}
	return obj, nil
}

// schemaRequired takes parameters.required (empty when missing).
func schemaRequired(schema map[string]interface{}) []string {
	raw, ok := schema["required"].([]interface{})
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func ptcArgNames(props map[string]interface{}) string {
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "（无）"
	}
	return strings.Join(names, ", ")
}

// "Basic type match": string / integer / number / boolean /
// array / object. It does not dig into items or nested required — that is the callee's job; here we only catch
// obviously wrong types (a string where a number is expected, an array where an object is expected).
func checkPTCArgType(key string, val, prop interface{}) error {
	spec, ok := prop.(map[string]interface{})
	if !ok {
		return nil // no object shape in the schema: do not guess
	}
	want, _ := spec["type"].(string)
	if want == "" {
		return nil
	}
	if val == nil {
		return fmt.Errorf("参数 %s 不能是 null", key)
	}
	switch want {
	case "string":
		if _, ok := val.(string); !ok {
			return fmt.Errorf("参数 %s 必须是字符串，收到 %T", key, val)
		}
	case "boolean":
		if _, ok := val.(bool); !ok {
			return fmt.Errorf("参数 %s 必须是布尔值，收到 %T", key, val)
		}
	case "integer":
		if !isIntegralPTCArg(val) {
			return fmt.Errorf("参数 %s 必须是整数，收到 %v", key, val)
		}
	case "number":
		switch val.(type) {
		case json.Number, int, int64, float64:
		default:
			return fmt.Errorf("参数 %s 必须是数字，收到 %T", key, val)
		}
	case "array":
		if _, ok := val.([]interface{}); !ok {
			return fmt.Errorf("参数 %s 必须是数组，收到 %T", key, val)
		}
	case "object":
		if _, ok := val.(map[string]interface{}); !ok {
			return fmt.Errorf("参数 %s 必须是对象，收到 %T", key, val)
		}
	}
	return nil
}

func isIntegralPTCArg(val interface{}) bool {
	switch n := val.(type) {
	case int, int64:
		return true
	case json.Number:
		_, err := n.Int64()
		return err == nil
	case float64:
		return n == math.Trunc(n)
	}
	return false
}

func stringSliceParam(params map[string]interface{}, key string) []string {
	raw, ok := params[key].([]interface{})
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

// loadToolSpec declares the fetch entry point itself. It must be Hot and non-degradable,
// otherwise the model would have to fetch the schema just to learn "how to fetch a schema".
func init() {
	toolspec.MustRegister(toolspec.Spec{
		Name:      "load_tool",
		Effect:    toolspec.EffectToolLoad,
		Frequency: toolspec.Hot,
		Serial:    true,
		Trunc:     toolspec.TruncProtected,
		Brief:     "取回 deferred 工具的完整参数声明",
		Display:   toolspec.DisplayCompact,
		Available: func(d *toolspec.Deps) (bool, string) {
			if !d.DeferSchemas || d.LoadTool == nil {
				return false, "deferred schema 未启用（[tools.deferred] enabled=false）"
			}
			return true, ""
		},
		Build: func(d *toolspec.Deps) (toolspec.ToolFunc, error) {
			if d.LoadTool == nil {
				return nil, fmt.Errorf("load_tool 未绑定")
			}
			return d.LoadTool, nil
		},
	})
}
