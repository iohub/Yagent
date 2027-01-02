// Package exitpolicy is the single decision point for "should this tool call terminate the loop".
//
// Why it exists: two loops previously each had a copy of the same-shaped decision — sub-agent side
// `cfg.StopOnFinish && tc.Function.Name == "agent_exit" && execErr == nil`
// (internal/agents/executor.go), Director side
// `tc.Function.Name == "agent_exit" && !out.failed`
// (internal/agents/director/planner_run.go). The two forms differed (`execErr == nil` vs
// `!out.failed`), one included execution success/failure while the other initially did not, so
// "change one forget the other" was inevitable. The drift did not surface as an error but as
// **a failed agent_exit execution being misclaimed as task completion** (silent delivery loss).
// This is the same lesion as root AGENTS.md §11 gotcha 33 / internal/agents/AGENTS.md hard constraint 1:
// two copy-pasted implementations will always diverge, so the criterion must exist in exactly one place.
// The gate is `TestTerminationDecisionIsNotInlinedInLoops` (internal/agents/termination_gate_test.go),
// which directly scans both loops' source and fails if the decision is inlined back.
//
// What is NOT in this package (three boundaries, all deliberate):
//  1. **The vocabulary is not here.** "Why did this turn end?" (sub-agent's classifyStop, Director's
//     StopKindOf) remains two copy-pasted implementations, aligned by TestStopKindClassifiersAgree —
//     forced by the layer guard (director must not import internal/agents); merging would introduce
//     a circular dependency, see internal/agents/AGENTS.md gotcha 18. This package only answers
//     "should it stop", not "why does it stop".
//  2. **Post-hoc judgment by result shape is not here.** agents/result.go's isAgentExitResult,
//     blueprint_commit.go, blueprint_evidence.go, resume.go's isSuccessKind all examine the
//     returned JSON shape (`finished:true` + `reason` key) to decide "did this run finish, which
//     segment is the deliverable" — this is post-hoc analysis, not flow control. Bringing them in
//     would let "flow criterion" and "content criterion" pollute each other.
//  3. **Parameter shape is not here.** execFailed is a bool, not an error: the sub-agent side holds
//     an error (runToolCall's third return value), the Director side only has a bool
//     (plannerToolOutcome.failed, panic collapsed to true by recover). A bool lets both sides
//     express the same semantic "did this execution fail" with a single `!= nil` normalization at
//     the call site, avoiding a sentinel error for one parameter.
//     Both sides' semantics are already consistent: **unregistered tools** return nil error on both
//     sides (executor's found=false, Director runner's "Tool x not found" + nil error), so "name
//     matches but tool not registered" counts as "execution did not fail" on both sides — this
//     batch does not change that; to change it, write a test first.
//
// The sole literal source is toolspec.ExitToolName: this package no longer writes "agent_exit" itself;
// tool registration (internal/tools/specs_flow.go) and the criterion comparison use the same constant.
package exitpolicy

import "yagent/internal/toolspec"

// TerminateOnAgentExit decides whether a tool call should terminate the loop.
// When stopOnFinish is false it never terminates (sub-agent can disable via ExecutorConfig.StopOnFinish).
// execFailed indicates whether this tool execution failed: a failed receipt goes back to the model,
// the loop continues, and the existing MaxSteps acts as the fallback.
func TerminateOnAgentExit(stopOnFinish bool, toolName string, execFailed bool) bool {
	return stopOnFinish && Terminate(toolName, execFailed)
}

// Terminate is the stopOnFinish-always-true equivalent, for callers without that switch (Director).
func Terminate(toolName string, execFailed bool) bool {
	return toolName == toolspec.ExitToolName && !execFailed
}
