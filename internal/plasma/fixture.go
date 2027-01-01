package plasma

import (
	"context"
	"fmt"
	"strings"

	"yagent/internal/toolspec"
)

// This file covers phase 5a: auto-generated structural fixtures, the outcome shape, and the grade ratchet (ADR-9).
//
// The split is forced by the leaf constraint: plasma declares only the narrow FixtureRunner
// interface, while the real script execution and tool-surface assembly live in internal/agents
// (`plasma_fixture.go`). A judge that knows the execution details has no independent criterion —
// so Outcome must not contain `llm.*`, and `Script` is expressed with the IR's own ScriptStep.

// The four structural fixture IDs are a stable contract: tests, diagnostics and
// `yagent plasma test --fixture <id>` address them by ID, so renaming breaks "which fixture failed".
const (
	FixtureExitContract       = "exit-contract"
	FixtureStepBudget         = "step-budget"
	FixtureToolContainment    = "tool-containment"
	FixturePaletteContainment = "palette-containment"
)

// The 5a stop_kind vocabulary is byte-identical to memory.StopKind* (rollout_types.go). plasma is a
// leaf package whose allow-list excludes memory, so literals are used here; the agents side
// reconciles both with TestPlasmaFixtureRunner_StopKindVocabulary — a rename turns it red.
const (
	FixtureStopKindAgentExit = "agent_exit"
	FixtureStopKindMaxSteps  = "max_steps"
)

// The three fixed exit-contract texts. The deliverable text must be a content-level constant:
// `deliverableText` falls back to the `{"finished":true,…}` JSON, so asserting only "non-empty" always passes (§4.3).
const (
	FixtureInput             = "structural fixture"
	FixtureDeliverableBody   = "structural fixture: deliverable body"
	FixtureExitReason        = "done"
	FixtureHandoffConclusion = "structural fixture completed"
	// fixtureThinkingTool is a tool that "costs one step and has no side effects". Degraded/timeout/
	// assembly problems never make it zero steps: the loop counts steps per tool_call, result aside.
	fixtureThinkingTool = "thinking"
)

// The provenance of the auto-generated fixture. It must differ from the agent's own lineage.mutation,
// otherwise store.checkFixtureProvenance rejects it as self-testing (ADR-5, Goodhart guard).
const (
	FixtureAuthorAuto      = "plasma-compiler-auto"
	FixtureLineageCompiler = "compiler"
)

// Outcome is the observation of one fixture. Reason must be non-empty and readable when Passed=false:
// the generation side depends on it to decide the next change; a bare "failed" is as good as nothing.
type Outcome struct {
	FixtureID string
	Passed    bool
	Reason    string
	Steps     int
	TokensIn  int
	TokensOut int
	StopKind  string
	// Rubric is the author's grading guidance, not a Go-side scoring input: Go only checks mechanically
	// decidable Expect fields, the subjective part goes to the judge (P11 Python). It lives here because it
	// belongs to "the observation of this fixture" and the scoring side needs it to know what to say.
	Rubric []string
	// DeliverableChars is the character count of the delivered text; the scoring side uses it for
	// deliverable_nonempty — given only Passed, the judge would take the fixture verdict for delivery
	// quality, yet "fixture passed but delivery is empty" is a real path (when Expect has no DeliverableContains).
	DeliverableChars int
}

// Outcomes is the ordered observation set (order = fixture declaration order; diagnostics follow it).
type Outcomes []Outcome

// AllPassed returns true for the empty set (the natural vacuous truth). Note that Ratchet separately
// checks len==0: an empty set means "5a did not run", not "5a passed".
func (o Outcomes) AllPassed() bool {
	for _, item := range o {
		if !item.Passed {
			return false
		}
	}
	return true
}

// Failed returns the failed observations (original order).
func (o Outcomes) Failed() []Outcome {
	out := make([]Outcome, 0, len(o))
	for _, item := range o {
		if !item.Passed {
			out = append(out, item)
		}
	}
	return out
}

// Get looks up the observation by fixture ID.
func (o Outcomes) Get(id string) (Outcome, bool) {
	for _, item := range o {
		if item.FixtureID == id {
			return item, true
		}
	}
	return Outcome{}, false
}

// FixtureRunner is the execution seam of 5a. plasma only declares it, the agents side implements it
// (only that side imports tools/executor/scripted). RunBehavioral is a placeholder in P6:
// 5b belongs to P11, and no real LLM call may be started from here at this stage.
type FixtureRunner interface {
	RunStructural(ctx context.Context, plan *LinkPlan, f Fixture) (Outcome, error)
	RunBehavioral(ctx context.Context, plan *LinkPlan, f Fixture) (Outcome, error)
}

// StructuralFixtures generates the four structural fixtures of §4.3.
//
// Idempotent and reads no state beyond the bundle: the same bundle (MaxSteps decides the
// step-budget script length) always yields the same four fixtures field by field. Author-provided
// fixtures are guarded by ensureStructuralFixtures, not decided here (ADR-5: fixtures are immutable once on disk).
func StructuralFixtures(b *Bundle) []Fixture {
	if b == nil {
		return nil
	}
	maxSteps := b.Runtime.MaxSteps
	if maxSteps < MaxStepsMin {
		// Out-of-range is reported as PLS-203 by stage 3; here we only keep the generated script shape readable.
		maxSteps = MaxStepsMin
	}
	budgetScript := make([]ScriptStep, 0, maxSteps+1)
	for i := 0; i <= maxSteps; i++ {
		budgetScript = append(budgetScript, ScriptStep{
			Tool: fixtureThinkingTool,
			Args: map[string]interface{}{},
		})
	}

	return []Fixture{
		{
			ID:    FixtureExitContract,
			Input: FixtureInput,
			// One response carries both the text and agent_exit: with no tool_calls the loop stops as
			// plain text, so a two-step "text then exit" script never reaches step two.
			// This shape is still what §4.3 verifies: the deliverable text comes from that assistant
			// message, not from the {"finished":true,…} returned by agent_exit.
			Script: []ScriptStep{
				{Text: FixtureDeliverableBody, Tool: toolspec.ExitToolName, Args: map[string]interface{}{
					"reason": FixtureExitReason,
					"handoff": map[string]interface{}{
						"conclusion": FixtureHandoffConclusion,
						"status":     "ok",
					},
				}},
			},
			Expect: Expect{
				MustCall:          []string{toolspec.ExitToolName},
				StopKind:          FixtureStopKindAgentExit,
				ExitShape:         []string{FixtureStopKindAgentExit, "handoff"},
				DeliverableEquals: FixtureDeliverableBody,
			},
		},
		{
			ID:    FixtureStepBudget,
			Input: FixtureInput,
			// Exactly max_steps+1 steps: if the budget is not applied (MaxSteps zero or hard-coded),
			// the script runs out first and stop_kind is not max_steps — so this fixture catches
			// "LinkPlan's Config was never actually read".
			Script: budgetScript,
			Expect: Expect{
				MaxSteps: maxSteps,
				StopKind: FixtureStopKindMaxSteps,
			},
		},
		{
			// Static assertion: the criterion lives in the runner (it needs a real Surface, plasma knows no tools).
			ID:    FixtureToolContainment,
			Input: FixtureInput,
		},
		{
			// Static assertion: check every tool's Effect against the effective palette.
			ID:    FixturePaletteContainment,
			Input: FixtureInput,
		},
	}
}

// ensureStructuralFixtures fills the structural fixtures only when empty and never overwrites an author's.
//
// It also fills in provenance: a fixture without a lineage makes store.Put reject it
// (checkFixtureProvenance), and "compiles but cannot be stored" is the hardest failure to diagnose.
func ensureStructuralFixtures(b *Bundle) {
	if b == nil {
		return
	}
	if b.Fixtures == nil {
		b.Fixtures = &Fixtures{}
	}
	if len(b.Fixtures.Structural) > 0 {
		return
	}
	b.Fixtures.Structural = StructuralFixtures(b)
	if strings.TrimSpace(b.Fixtures.Provenance.Author) == "" {
		b.Fixtures.Provenance.Author = FixtureAuthorAuto
	}
	if strings.TrimSpace(b.Fixtures.Provenance.Lineage) == "" {
		b.Fixtures.Provenance.Lineage = FixtureLineageCompiler
	}
}

// VerifyStructural runs the structural fixtures one by one and produces diagnostics.
//
// One failure does not stop the rest: the generation side needs to see all problems in one round,
// otherwise each fix costs a trampoline round trip (the same reason as hard constraint 6). Codes dispatch by fixture ID; Path is the fixture index.
func (c *Compiler) VerifyStructural(ctx context.Context, b *Bundle, plan *LinkPlan, runner FixtureRunner) (Outcomes, *Report) {
	rep := &Report{}
	if b == nil || b.Fixtures == nil {
		return nil, rep
	}
	out := make(Outcomes, 0, len(b.Fixtures.Structural))
	for i, f := range b.Fixtures.Structural {
		path := fmt.Sprintf("fixtures.structural[%d]", i)
		var got Outcome
		switch {
		case runner == nil:
			got = Outcome{Reason: "未注入 FixtureRunner：结构夹具没有执行器，5a 等于没跑"}
		case plan == nil:
			got = Outcome{Reason: "LinkPlan 为 nil：结构夹具必须对着可装配的计划跑"}
		default:
			observed, err := runner.RunStructural(ctx, plan, f)
			got = observed
			if err != nil {
				got.Passed = false
				if strings.TrimSpace(got.Reason) == "" {
					got.Reason = err.Error()
				}
			}
		}
		if got.FixtureID == "" {
			got.FixtureID = f.ID
		}
		if !got.Passed && strings.TrimSpace(got.Reason) == "" {
			got.Reason = "夹具失败但执行器没有给出原因"
		}
		out = append(out, got)
		if !got.Passed {
			rep.add(fixtureCode(f.ID), SeverityError, path,
				fmt.Sprintf("结构夹具 %q 失败", f.ID), got.Reason)
		}
	}
	return out, rep
}

// fixtureCode maps a fixture ID to a diagnostic code. New fixtures must be registered here;
// an unregistered one falls back to PLS-501 — codes are a stable contract, never shared for convenience.
func fixtureCode(id string) string {
	switch id {
	case FixtureExitContract:
		return CodeFixtureExit
	case FixtureStepBudget:
		return CodeFixtureStepBudget
	case FixtureToolContainment:
		return CodeFixtureToolScope
	case FixturePaletteContainment:
		return CodeFixturePalette
	default:
		return CodeFixtureFailed
	}
}

// Ratchet is ADR-9's three-tier ratchet: it only answers "what is the highest tier this bundle can take this round".
//
//   - compile error, or 5a not all green, or 5a never ran → "" (not even provisional).
//     Same origin as hard constraint 7 "a compile failure clears Grade": keeping provisional would
//     let callers think the bundle is assemblable.
//   - 5a alone passed → provisional (manual delegation by name allowed, auto delegation not).
//   - 5a + 5b all passed + promotion approved → verified.
//   - promoted is not decided here: it needs production sample counts, which is store-side (CanPromote only answers "enough?").
func Ratchet(r *Report, structural Outcomes, behavioral Outcomes, escalationApproved bool) Grade {
	if r == nil || r.HasErrors() {
		return ""
	}
	// Empty set = not run, not "all passed": forgetting to generate fixtures must drop a tier, not win provisional.
	if len(structural) == 0 || !structural.AllPassed() {
		return ""
	}
	if r.EscalationRequired && !escalationApproved {
		return GradeProvisional
	}
	if len(behavioral) == 0 || !behavioral.AllPassed() {
		return GradeProvisional
	}
	return GradeVerified
}

// CanPromote answers "is this verified bundle ready to promote". All three conditions are hard:
// runs=0 (never ran in production) and minRuns=0 (no threshold configured) both forbid promotion — the latter
// would turn "a missing config value" into "auto-promoted".
func CanPromote(grade Grade, runs, minRuns int) bool {
	return grade == GradeVerified && runs > 0 && minRuns > 0 && runs >= minRuns
}
