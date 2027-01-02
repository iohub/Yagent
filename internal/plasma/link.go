package plasma

import (
	"context"
	"fmt"
	"sort"
	"time"

	"yagent/internal/toolspec"
)

// CustomAgentView / ExecutorConfigView are pure data on the plasma side: they don't know the agents package,
// the agents side converts them into director.CustomAgent and agents.ExecutorConfig.
// This division is the inevitable result of the leaf constraint, and the landing point of "plasma decides which tools, agents decides how to assemble".
type CustomAgentView struct {
	Name         string
	DisplayName  string
	SystemPrompt string
	Tools        []string
	Description  string
}

type ExecutorConfigView struct {
	MaxSteps                 int
	StopOnFinish             bool
	LLMTimeout               time.Duration
	Tier                     string
	CompressionEnable        bool
	KeepToolResultTokens     int
	MaxParallelReadOnlyTools int
}

// LinkPlan is the load-time product: the compiler verifies the bundle into a plan that "can be assembled directly".
type LinkPlan struct {
	Agent   CustomAgentView
	Profile toolspec.Profile
	Config  ExecutorConfigView
	Hash    string
	Grade   Grade
	// EscalationRequired means "this bundle uses capabilities outside PlasmaPalette" (ADR-4 escalation gate).
	// When true and EscalationApproved is false: those capability tools are **not in** Agent.Tools
	// (stage 2 already rejected them per the unapproved cap), and grade is pinned to provisional -- first delegation must ask the user.
	EscalationRequired bool
	// EscalationApproved is read at load time from `{name}/{hash}/meta.json` (recorded by hash).
	// It is the sole criterion for "can this assembly emit the over-capability tools", the bundle itself doesn't know it (writing it would change the hash).
	EscalationApproved bool
}

// Link re-runs stages 1-4 against the **live registry**, then produces the assembly plan.
//
// Why load-time re-runs instead of trusting the store's report: the registry the bundle was persisted against may have changed
// (tool renames/deletes/capability adjustments). The hash only guarantees "file not modified", not "its dependencies still exist".
// Load-time is the final gate against disk tampering and registry drift.
func (c *Compiler) Link(b *Bundle, hash string) (*LinkPlan, error) {
	r := c.Compile(context.Background(), b) // stages 1-4 are pure computation, no ctx read
	return c.planFrom(b, hash, r, false)
}

// LoadLink is the **load-time** verification entry: only runs stages 1–3 (§6.1 "load-time does not run stage 4").
//
// Two differences from Link, both load-time specific:
//   - Stage set: skips stage 4 (token counting) and structural fixture completion (the latter would modify bundle bytes);
//   - Tolerates the "rejected only due to over-capability" case: when `errorsOnlyEscalation` is true, still produces a plan,
//     just without those over-capability tools in `Agent.Tools`, grade pinned to provisional. See function for rationale.
//
// Plan construction is the same as Link (planFrom) — the consequence of two paths each assembling one is
// "the agent assembled at compile-time and the agent assembled at load-time are not the same tool surface",
// and that only gets exposed when a tool disappears on one side.
func (c *Compiler) LoadLink(b *Bundle, hash string) (*LinkPlan, error) {
	r := c.loadReport(b)
	return c.planFrom(b, hash, r, true)
}

// planFrom projects a verification report into an assembly plan. The **only** common exit for Link and LoadLink.
//
// allowEscalationOnly=true is load-time semantics: over-capability errors don't block assembly,
// because the escalation gate (P9b) needs "Agent already registered" as a prerequisite to ask the user — no registration means no first delegation,
// which means never reaching approval. The truly over-capability tools are still not in the tool surface (stage 2 already rejected).
func (c *Compiler) planFrom(b *Bundle, hash string, r *Report, allowEscalationOnly bool) (*LinkPlan, error) {
	if b == nil {
		return nil, fmt.Errorf("nil bundle")
	}
	if r.HasErrors() {
		if !allowEscalationOnly || !r.errorsOnlyEscalation() {
			return nil, fmt.Errorf("link %s@%s failed:\n%s", b.Name, hash, r.Text())
		}
	}
	selected, _, _ := toolspec.MatchNames(b.Tools, c.effective(), nil)
	tools := make([]string, 0, len(selected))
	for _, s := range selected {
		tools = append(tools, s.Name)
	}
	// Profile.Names uses the **parsed** list, not the raw b.Tools:
	//   - MatchNames has already deduplicated, removed over-capability items, and auto-appended agent_exit (the only such rule);
	//   - Surface's by-name channel (toolspec.matchByNames) **only recognizes the list, doesn't add the exit tool**,
	//     using the raw list would produce an Agent that can't exit, just burns to max_steps.
	// Palette/Grant also land here: `VerifyStructural`'s palette-containment must use the same effective criterion as
	// stage 3's typecheck, otherwise fixtures become a second capability math.
	profile := toolspec.Profile{
		Agent:        b.Name,
		Grant:        c.effective(),
		Palette:      c.effective(),
		Names:        append([]string(nil), tools...),
		RequiresExit: true,
	}
	grade := r.Grade
	if grade == "" && r.EscalationRequired {
		// The load-time tolerated category: report has no grade (has error), but after escalation gate takes over it's still
		// "manually invocable, not auto-delegatable" provisional.
		grade = GradeProvisional
	}
	if r.EscalationRequired && grade != "" && grade != GradeProvisional {
		grade = GradeProvisional // escalation requires fixture evidence, can't get high grade just from report
	}
	return &LinkPlan{
		Agent: CustomAgentView{
			Name:         b.Name,
			DisplayName:  b.DisplayName,
			SystemPrompt: b.Prompt.System,
			Tools:        tools,
			Description:  fmt.Sprintf("Plasma agent %s", b.DisplayName),
		},
		Profile: profile,
		Config: ExecutorConfigView{
			MaxSteps:                 b.Runtime.MaxSteps,
			StopOnFinish:             b.Runtime.StopOnFinish,
			LLMTimeout:               b.Runtime.LLMTimeout,
			Tier:                     b.Runtime.Tier,
			CompressionEnable:        b.Runtime.Compression.Enable,
			KeepToolResultTokens:     b.Runtime.Compression.KeepToolResultTokens,
			MaxParallelReadOnlyTools: b.Runtime.MaxParallelReadOnlyTools,
		},
		Hash:               hash,
		Grade:              grade,
		EscalationRequired: r.EscalationRequired,
		EscalationApproved: c.EscalationApproved != 0,
	}, nil
}

// Skipped is the readable reason for "this bundle was not loaded". Never skip silently:
// an Agent disappearing from the tool surface with no one knowing why is indistinguishable from it never existing (gotcha 43).
//
// Hash is included too: the same name in store may have multiple hashes, just saying the name makes it impossible to judge
// what went wrong with "the one the current pointer points to".
type Skipped struct {
	Name   string
	Hash   string
	Reason string
}

// Loaded is a successfully loaded item.
type Loaded struct {
	Plan *LinkPlan
	Meta Meta
}

// LoadAll loads all Agents from store in name lexicographic order.
//
// Lexicographic order isn't aesthetic: agents-side customAgentPromptSection is now appended at the end of system prompt
// (after blueprint/skills/mcp), putting it at the end only preserves the prefix cache of preceding segments — this segment's **own**
// order once jittered, cache after modified lines is invalidated line by line.
// max <= 0 uses DefaultMaxLoadedAgents; over budget truncates by grade->score->name and returns omitted count,
// caller must write out the omission (silently one less Agent = model thinks it doesn't have this capability).
func LoadAll(s *Store, c *Compiler, max int) (loaded []Loaded, skipped []Skipped, omitted int) {
	if max <= 0 {
		max = DefaultMaxLoadedAgents
	}
	entries := s.List()
	// List is already sorted by name; sorting by grade->score here would be wrong (breaks lexicographic order).
	// Budget truncation is "high value first", but **maintaining lexicographic order of selected items** is guaranteed by List's starting point.
	ordered := rankForBudget(entries)
	picked := ordered
	if len(picked) > max {
		omitted = len(picked) - max
		picked = picked[:max]
	}
	// Restore lexicographic presentation: budget only decides "which to keep", not "what order to show the model".
	keep := map[string]bool{}
	for _, e := range picked {
		keep[e.Name] = true
	}
	for _, e := range entries { // entries already sorted by name
		if !keep[e.Name] {
			continue
		}
		b, meta, err := s.Load(e.Name, e.Hash)
		if err != nil {
			skipped = append(skipped, Skipped{Name: e.Name, Hash: e.Hash, Reason: err.Error()})
			continue
		}
		// Approval is **injected per hash**: if LoadAll uses a shared Compiler, A's approval would leak to B.
		// Clone first then modify, to keep the caller's Compiler preserving the "user-given cap" semantics
		// (it might be the instance with --approve in CLI).
		cc := *c
		if meta != nil && meta.EscalationApproved {
			cc.EscalationApproved = EscalationEffects(b, cc.Palette)
		} else {
			cc.EscalationApproved = 0
		}
		plan, err := cc.LoadLink(b, e.Hash)
		if err != nil {
			// PLS-702: hash matches but live registry verification fails (tool renamed/deleted/capability changed).
			// Separate from PLS-701 (disk tampered) because remediation is completely different: one is reinstall/rollback,
			// the other is fix registry or regenerate. Error text already names the specific tool.
			skipped = append(skipped, Skipped{
				Name: e.Name, Hash: e.Hash,
				Reason: fmt.Sprintf("%s load-time verification failed (tool renamed/deleted?): %v", CodeLoadDrift, err),
			})
			continue
		}
		loaded = append(loaded, Loaded{Plan: plan, Meta: *meta})
	}
	return loaded, skipped, omitted
}

// DefaultMaxLoadedAgents is the load budget fallback value (configurable override).
const DefaultMaxLoadedAgents = 12

func gradeRank(g Grade) int {
	switch g {
	case GradePromoted:
		return 0
	case GradeVerified:
		return 1
	default:
		return 2
	}
}

// rankForBudget selects the "keep within budget first" set by grade->score->name.
// Result only used to decide which to keep; presentation order still returns to lexicographic.
func rankForBudget(entries []Entry) []Entry {
	out := append([]Entry(nil), entries...)
	sort.SliceStable(out, func(i, j int) bool {
		gi, gj := gradeRank(out[i].Meta.Grade), gradeRank(out[j].Meta.Grade)
		if gi != gj {
			return gi < gj
		}
		if out[i].Meta.Score != out[j].Meta.Score {
			return out[i].Meta.Score > out[j].Meta.Score
		}
		return out[i].Name < out[j].Name
	})
	return out
}
