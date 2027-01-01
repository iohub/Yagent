package agents

// resume_delegation.go — execution side of tier B (checkpoint replay) and tier C (handoff fallback).
//
// A "continue" action degrades in order of availability (§1):
//   A process still alive and parked at the gate -> release it directly (internal/pause)
//   B process gone / different machine -> find the child Agent rollout by delegation_id, rebuild messages and replay
//   C replay not feasible -> synthesize a factual report back to the Director, which delegates again
//
// All three tiers share the same checkpoint, the same delegation_id and the same entry point.
//
// C is not a rare fallback: on another machine git HEAD inevitably changes after the user pulls (§6.4 criterion 5),
// so criterion 5 defaults to warn rather than block. Degradation must be explicit — every item goes into the result header so
// the Director and the user know this is not an exact replay (AGENTS.md §11's top disease is failing silently).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"yagent/internal/blackboard"
	"yagent/internal/compression"
	"yagent/internal/config"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/tokenutil"
)

// DelegationStop is where a turn stopped on a delegation.
type DelegationStop struct {
	DirectorRolloutPath string
	ChildRolloutPath    string // empty = no child Agent rollout found (criterion 1)
	DelegationID        string
	ToolName            string
	AgentName           string
	OriginalArgs        string // replay must reuse the arguments verbatim: regenerating them is a different task
	Step                int
	MaxSteps            int
	StopKind            string
	// Replayable / Reasons are the criteria verdict. Reasons must be shown — saying "cannot continue"
	// without saying why leaves the user guessing, which is another form of silence.
	Replayable bool
	Reasons    []string
}

// ScanDelegationStops scans a rollout directory for stops at a delegation that have a matching child Agent file.
//
// Order follows ListRolloutSessions (mtime newest first), so the first entry is the most recent.
func ScanDelegationStops(root string) ([]DelegationStop, error) {
	sessions, err := memory.ListRolloutSessions(root, 0)
	if err != nil {
		return nil, fmt.Errorf("resume: list rollout dir %s: %w", root, err)
	}

	// Index child Agent files by delegation_id first: one Director session may map to several
	// same-role child files (an Agent delegated many times in one task), so only the id can pair them.
	children := map[string]string{}
	for _, s := range sessions {
		if s.DelegationID != "" {
			children[s.DelegationID] = s.Path
		}
	}

	var stops []DelegationStop
	for _, s := range sessions {
		if s.AgentName != "" {
			continue // only look at the Director file (child Agent files have a non-empty AgentName)
		}
		replay, err := memory.ReadRolloutForReplay(s.Path, memory.ReplayOptions{})
		if err != nil && replay == nil {
			continue
		}
		dangling, ok := replay.LastDangling()
		if !ok || !strings.HasPrefix(dangling.Name, "delegate_") {
			continue // not stopped at a delegation: either a normal end or stopped at another tool
		}
		stop := DelegationStop{
			DirectorRolloutPath: s.Path,
			DelegationID:        dangling.ID,
			ToolName:            dangling.Name,
			AgentName:           strings.TrimPrefix(dangling.Name, "delegate_"),
			OriginalArgs:        replay.DanglingCallArgs(dangling.ID),
			StopKind:            replay.CheckpointKind(),
		}
		if child, found := children[dangling.ID]; found {
			stop.ChildRolloutPath = child
			if cr, cerr := memory.ReadRolloutForReplay(child, memory.ReplayOptions{}); cerr == nil && cr.Checkpoint != nil {
				stop.Step = cr.Checkpoint.Step
				stop.MaxSteps = cr.Checkpoint.MaxSteps
				stop.StopKind = cr.Checkpoint.StopKind
			}
		}
		stop.Replayable, stop.Reasons = assessReplay(stop)
		stops = append(stops, stop)
	}
	return stops, nil
}

// assessReplay covers the §6.4 criteria that can be judged without actually running
// the replay. Criterion 8 (LLM error during replay) can only be judged live in resumeDelegation.
func assessReplay(stop DelegationStop) (bool, []string) {
	var reasons []string
	if stop.ChildRolloutPath == "" {
		// Criterion 1: no child file carries this delegation_id. Legacy rollouts (written before this change)
		// and a ~/.yagent that was not synced both land here.
		reasons = append(reasons, "1: no sub-agent rollout carries this delegation_id")
	}
	if stop.AgentName == "browser" {
		// Criterion 6 outside the §6.4 eight (D8): page, scroll position, JS context and CDP session are not serializable,
		// and [browser] idle_ttl defaults to 15m and reclaims the session. Forcing it would yield
		// "looks restored, but the page is long gone".
		reasons = append(reasons, "6: browser delegation state is not serializable (design D8)")
	}
	if stop.StopKind == StopKindMaxSteps {
		reasons = append(reasons, "7: the run exhausted its max steps; replaying it would do the same")
	}
	switch stop.StopKind {
	case StopKindIdleTimeout, StopKindTotalTimeout:
		// Not one of the §6.4 eight, but just as fatal: the timed-out step may already have recorded a failure in the rollout,
		// so replaying verbatim would repeat side effects. Better to hand back a report and let the Director decide again.
		reasons = append(reasons, "extra: stopped on a timeout; the interrupted step may already be recorded in the rollout")
	}
	if len(reasons) > 0 {
		return false, reasons
	}

	replay, err := memory.ReadRolloutForReplay(stop.ChildRolloutPath, memory.ReplayOptions{})
	if err != nil {
		return false, []string{"2: the sub-agent rollout could not be re-read: " + err.Error()}
	}
	if replay.Checkpoint == nil {
		return false, []string{"2: no agent_checkpoint in the sub-agent rollout (written before this feature, or crashed mid-run)"}
	}
	if replay.Checkpoint.Digest != replay.Digest {
		return false, []string{fmt.Sprintf("2: digest mismatch (stored %q, rebuilt %q) — the rollout was truncated or edited",
			replay.Checkpoint.Digest, replay.Digest)}
	}
	if replay.Checkpoint.MessageCount != len(replay.Messages) {
		return false, []string{fmt.Sprintf("3: checkpoint expected %d messages, rebuild produced %d",
			replay.Checkpoint.MessageCount, len(replay.Messages))}
	}

	rc := config.GlobalResume()
	budget := replayTokenBudget(rc, replay.Model)
	if budget > 0 {
		est := tokenutil.EstimateTokens
		total := 0
		for _, m := range replay.Messages {
			total += est(m.Content) + est(m.Reasoning)
		}
		if total > budget {
			// Criterion 4: compaction triggers immediately, so replay is pointless — a short report is more useful.
			return false, []string{fmt.Sprintf("4: rebuilt context is %d tokens, over the %d budget", total, budget)}
		}
	}

	ws := replay.Checkpoint.Workspace
	if ws.GitSHA == "" {
		// "no sha recorded" and "sha changed" are different things: the former means there is no criterion (e.g. --prompt mode
		// in a non-repo directory), the latter means the workspace moved. Treating the former as the latter would
		// reject replay for every session without a git identity.
		return true, []string{"5: no git identity recorded in the checkpoint; workspace check skipped"}
	}
	if head, herr := currentGitSHA(); herr == nil && !memory.WorkspaceMatchesHead(ws, head) {
		if rc.DegradeOnWorkspaceChange == config.DegradeWorkspaceBlock {
			return false, []string{fmt.Sprintf("5: workspace moved %s → %s and [resume].degrade_on_workspace_change = \"block\"",
				ws.GitSHA, head)}
		}
		// warn: on another machine this almost always hits (HEAD changes after the user pulls).
		// Defaulting to block would break tier B in its main scenario, so the default is "explain the degradation + replay anyway".
		return true, []string{fmt.Sprintf("5: workspace moved %s → %s; replaying anyway ([resume] policy = warn)",
			ws.GitSHA, head)}
	}
	return true, nil
}

// replayTokenBudget decides whether the replayed context still fits the model.
// Explicit config wins; otherwise the model catalog's compaction threshold — beyond it the first step is rewritten by compaction,
// and the point of replay (the model sees the same world as before the pause) is lost immediately.
func replayTokenBudget(rc config.ResumeConfig, model string) int {
	if rc.ReplayTokenBudget > 0 {
		return rc.ReplayTokenBudget
	}
	return compression.ResolveThreshold(model, 0)
}

// currentGitSHA reads the current workspace HEAD. When it cannot (not a repo) it returns err so the caller skips
// criterion 5 rather than treating "unknown" as "unchanged".
func currentGitSHA() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	ws := memory.CollectWorkspace(context.Background(), cwd)
	if ws.GitSHA == "" {
		return "", errors.New("no git identity for the current workspace")
	}
	return ws.GitSHA, nil
}

// resumeDelegation performs one replay (tier B), falling back to a handoff report (tier C) on failure.
//
// The returned text is the tool result handed back to the Director; degraded is the fact of degradation,
// which the caller shows on the board note and in the UI.
func (a *DirectorAgent) resumeDelegation(ctx context.Context, stop DelegationStop) (string, []string) {
	replayable, reasons := assessReplay(stop)
	if !replayable {
		return a.degradedHandoff(stop, reasons)
	}

	opts := memory.ReplayOptions{MaxMessages: config.GlobalResume().MaxReplayMessages}
	replay, err := memory.ReadRolloutForReplay(stop.ChildRolloutPath, opts)
	if err != nil {
		// ErrReplayTooLarge still yields the rebuilt content: the report needs it.
		return a.degradedHandoff(stop, append(reasons, "4: "+err.Error()))
	}

	target := stop.AgentName
	params := map[string]interface{}{}
	if stop.OriginalArgs != "" {
		if uerr := json.Unmarshal([]byte(stop.OriginalArgs), &params); uerr != nil {
			return a.degradedHandoff(stop, []string{"8: the original delegation arguments could not be re-read: " + uerr.Error()})
		}
	}
	task, _ := params["task"].(string)

	// Replay ctx: delegation_id lets the child file be linked back, ResumeState is the execution-state seam,
	// and the new writer produces a second _{agent}.jsonl chained to the first by delegation_id.
	runCtx := memory.WithDelegationID(ctx, stop.DelegationID)
	runCtx = WithResumeState(runCtx, &ResumeState{
		Messages:     replay.Messages,
		StartStep:    replay.Step,
		Materialized: replay.Materialized,
		ThinkLink:    replay.ThinkLink,
		DelegationID: stop.DelegationID,
		Digest:       replay.Digest,
	})
	if rw := a.createRolloutWriter(runCtx, target, task); rw != nil {
		defer rw.Close()
		runCtx = memory.WithRolloutWriter(runCtx, rw)
	}

	result, rerr := a.delegateTo(runCtx, target, params)
	if rerr != nil {
		// Criterion 8: the replay itself failed (provider changed, model retired, arguments invalid in the new workspace).
		// Reporting the raw error would turn a failed recovery into a "delegation failure" and the Director would redo everything — hand back a report.
		return a.degradedHandoff(stop, []string{"8: replay failed: " + rerr.Error()})
	}

	text := stringifyResult(result)
	var degraded []string
	degraded = append(degraded, reasons...)
	if len(replay.Degraded) > 0 {
		degraded = append(degraded, replay.Degraded...)
	}
	if len(degraded) > 0 {
		text = degradedHeader(degraded) + "\n" + text
	}
	a.writeResumedNote(stop, text, degraded)
	return text, degraded
}

// writeResumedNote lands the resumed delivery on the board.
//
// Why it is required: after this result goes back to the Director its body enters memory and may be
// rewritten by compaction; "what was delivered last time" is the only fact later delegations can re-check.
// Degradation reasons especially must be recorded — without the degraded marker on the note, the next delegation would build on this report as if it were exact.
func (a *DirectorAgent) writeResumedNote(stop DelegationStop, body string, degraded []string) string {
	if !blackboardEnabled() || a.boardID == "" {
		return ""
	}
	status := blackboard.StatusOK
	if len(degraded) > 0 {
		status = blackboard.StatusDegraded
	}
	handoff := blackboard.Handoff{
		Conclusion: firstLine(body),
		Status:     status,
	}
	if len(degraded) > 0 {
		handoff.Degraded = strings.Join(degraded, "; ")
	}
	noteRef, err := blackboard.WriteNote(blackboard.NoteInput{
		BoardID: a.boardID,
		Agent:   stop.AgentName + "_agent",
		Tool:    stop.ToolName,
		Task:    argString(stop.OriginalArgs, "task"),
		Summary: handoff.Conclusion,
		Body:    body,
		Status:  status,
		Handoff: handoff,
	})
	if err != nil {
		slog.Warn("resume: failed to write the handoff note", "delegation", stop.DelegationID, "error", err)
		return ""
	}
	slog.Debug("resume: note written", "delegation", stop.DelegationID, "noteRef", noteRef, "status", status)
	return noteRef
}

// degradedHandoff synthesizes the §7.2 report and writes a status=degraded note.
//
// The note ref goes back into the report body: the Director's prompt tells it to put the note ref into the next
// delegation's context_refs so the new Agent can read the full text directly; recording the ref only in the log
// would make this report a one-off text of this handoff and the next Agent would have to re-investigate.
func (a *DirectorAgent) degradedHandoff(stop DelegationStop, reasons []string) (string, []string) {
	text := degradedReport(stop, reasons)
	noteRef := a.writeResumedNote(stop, text, reasons)
	if noteRef != "" {
		text = strings.Replace(text, "delegation: "+stop.DelegationID+"\n",
			"delegation: "+stop.DelegationID+"\nnote: "+noteRef+"\n", 1)
	}
	return text, reasons
}

// degradedReport is that handoff report. It does NOT call an LLM:
// when pausing there may be no provider available at all, and having a model summarize "where we got to" adds
// uncertainty — every item in the report must be a fact dug out of the ledger (rollout).
func degradedReport(stop DelegationStop, reasons []string) string {
	child, err := memory.ReadRolloutForReplay(stop.ChildRolloutPath, memory.ReplayOptions{})
	if err != nil {
		// Cannot even read the child file: only the Director's dangling record can speak.
		// err may be "over budget" (rebuilt content is still usable), so child is not necessarily nil.
		if child == nil {
			child = &memory.Replay{}
		}
		reasons = append(reasons, "1: sub-agent rollout could not be re-read: "+err.Error())
	}

	var b strings.Builder
	b.WriteString("[Delegation Resumed as Handoff — 精确重放不可用]\n")
	b.WriteString("delegation: " + stop.DelegationID + "\n")
	b.WriteString("degradation:\n")
	for _, r := range reasons {
		b.WriteString("  - " + r + "\n")
	}
	fmt.Fprintf(&b, "agent: %s   stopped_at: step %d/%d   stop_kind: %s\n",
		stop.AgentName, child.Step, stop.MaxSteps, stop.StopKind)
	if ws := child.CheckpointWorkspace(); ws != nil {
		fmt.Fprintf(&b, "workspace: git %s (%s), dirty=%v\n", shortSHA(ws.GitSHA), ws.GitBranch, ws.Dirty)
		if ws.StatusError != "" {
			fmt.Fprintf(&b, "workspace probe: unknown (%s)\n", ws.StatusError)
		}
	}

	b.WriteString("\n## Completed (verified from the rollout ledger)\n")
	completed := completedLines(child)
	if len(completed) == 0 {
		b.WriteString("- (nothing recorded as completed)\n")
	}
	for _, line := range completed {
		b.WriteString("- " + line + "\n")
	}

	b.WriteString("\n## In flight (side-effect state unknown)\n")
	if len(child.Dangling) == 0 {
		b.WriteString("- (none)\n")
	}
	for _, d := range child.Dangling {
		fmt.Fprintf(&b, "- %s (call_id %s) — its result was never recorded\n", d.Name, d.ID)
	}

	b.WriteString("\n## Remaining plan (verbatim from the last thought block)\n")
	plans := openPlanLines(child)
	if len(plans) == 0 {
		b.WriteString("- (no thought block was recorded)\n")
	}
	for _, p := range plans {
		b.WriteString("- " + p + "\n")
	}

	b.WriteString("\n## Suggested next delegation task\n")
	b.WriteString(suggestedTask(stop, child, plans) + "\n")

	slog.Warn("resume: degraded to handoff", "delegation", stop.DelegationID, "agent", stop.AgentName, "reasons", reasons)
	return strings.TrimRight(b.String(), "\n") + "\n"
}

// completedLines extracts completed facts from successful tool output + the last assistant text.
// The criterion is the ledger, not the model's memory: only a call with an actual output counts as done.
func completedLines(r *memory.Replay) []string {
	var out []string
	answered := false
	for _, m := range r.Messages {
		switch m.Role {
		case llm.RoleTool:
			if m.ToolName == "" {
				continue
			}
			if strings.HasPrefix(m.Content, "Error:") {
				continue
			}
			out = append(out, m.ToolName+": "+firstLine(m.Content))
			answered = true
		case llm.RoleAssistant:
			if txt := strings.TrimSpace(m.Content); txt != "" {
				// Only the first line: the assistant text is often the <thought> block itself, and copying it whole into
				// "completed" would list unfinished items as done — exactly the misleading report this is meant to avoid.
				out = append(out, "assistant: "+firstLine(txt))
				answered = true
			}
		}
	}
	if len(out) > 6 {
		out = out[len(out)-6:]
	}
	if !answered {
		return nil
	}
	return out
}

// openPlanLines takes the open items ([ ] and [>]) from the last T&P block, copied verbatim.
// Rewriting them would lose the model's own wording, and "carry on from there" needs exactly that sentence.
//
// Two sources, in order of reliability: thinklink events (child Agents persist them after P0.4),
// then extracting <thought> blocks from assistant text — the latter lets legacy rollouts and
// the few child Agents without a thinklink store (repo/chat/devops) produce this report too.
func openPlanLines(r *memory.Replay) []string {
	last := ""
	for _, e := range r.ThinkLink {
		if strings.Contains(e.Kind, "thought") {
			last = e.Content
		}
	}
	if last == "" {
		for _, m := range r.Messages {
			if m.Role != llm.RoleAssistant {
				continue
			}
			if blocks := compression.ExtractThoughtAndPlanBlocks(m.Content); len(blocks) > 0 {
				last = blocks[len(blocks)-1]
			}
		}
	}
	if last == "" {
		return nil
	}
	var out []string
	for _, line := range strings.Split(last, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "- [ ]") || strings.HasPrefix(t, "- [>]") ||
			strings.HasPrefix(t, "[ ]") || strings.HasPrefix(t, "[>]") {
			out = append(out, t)
		}
	}
	return out
}

func suggestedTask(stop DelegationStop, r *memory.Replay, plans []string) string {
	var b strings.Builder
	if task := argString(stop.OriginalArgs, "task"); task != "" {
		fmt.Fprintf(&b, "Continue the delegated task %q. ", truncRunes(task, 200))
	} else {
		b.WriteString("Continue the previously delegated task. ")
	}
	b.WriteString("Do NOT redo what is listed as completed; ")
	if len(plans) > 0 {
		b.WriteString("start from the first open plan item.")
	} else if last := lastAssistant(r); last != "" {
		fmt.Fprintf(&b, "the previous run's last message was: %s", truncRunes(last, 200))
	} else {
		b.WriteString("re-verify the workspace state before writing.")
	}
	return b.String()
}

func lastAssistant(r *memory.Replay) string {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		if r.Messages[i].Role == llm.RoleAssistant && strings.TrimSpace(r.Messages[i].Content) != "" {
			return r.Messages[i].Content
		}
	}
	return ""
}

func degradedHeader(degraded []string) string {
	var b strings.Builder
	b.WriteString("[Resumed from checkpoint — degraded in places]\n")
	for _, d := range degraded {
		b.WriteString("! " + d + "\n")
	}
	return b.String()
}

func argString(argsJSON, key string) string {
	if strings.TrimSpace(argsJSON) == "" {
		return ""
	}
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(argsJSON), &m); err != nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return truncRunes(strings.TrimSpace(s[:i]), 160)
	}
	return truncRunes(strings.TrimSpace(s), 160)
}

func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func shortSHA(sha string) string {
	if len(sha) <= 8 {
		return sha
	}
	return sha[:8]
}

func stringifyResult(result interface{}) string {
	switch v := result.(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprintf("%v", v)
		}
		return string(b)
	}
}

// replayStopKind is a convenience accessor for the stop reason on memory.Replay (empty without a checkpoint).
