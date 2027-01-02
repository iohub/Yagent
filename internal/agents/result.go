package agents

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"yagent/internal/agents/director"
	"yagent/internal/artifact"
	"yagent/internal/blackboard"
	"yagent/internal/config"
	"yagent/internal/llm"
)

// This file implements the "delegation return value tiering" infrastructure (second batch wiring complete):
//   - FinalizeResult / FinalizeResultFull: unified constructors, full results persisted as artifacts,
//     generating tiered summaries;
//   - FormatForDirector: unified format text injected into Director context (single source of format).
//
// Text field semantics (finalized in second batch): complete text output, for programmatic consumption
// (output parsing, RepoSummary, error messages); LLM context always goes through FormatForDirector (reads
// Summary/ArtifactRef), does not depend on Text.

// projectPathProvider returns the current project path (provided by DirectorAgent.env.ProjectPath).
// computeProjectID() is a DirectorAgent private method (director.go), package-level functions can't access it,
// so we use package-level provider injection: next batch wiring will have DirectorAgent call SetProjectPathProvider
// to inject; when not injected returns empty string (director.ComputeProjectID("") == "default").
var (
	projectPathMu   sync.RWMutex
	projectPathFunc func() string
)

// SetProjectPathProvider injects project path provider (concurrent-safe; nil ignored).
// Called by DirectorAgent constructor: SetProjectPathProvider(directorAgent.env.ProjectPath).
func SetProjectPathProvider(fn func() string) {
	projectPathMu.Lock()
	defer projectPathMu.Unlock()
	projectPathFunc = fn
}

// currentProjectPath returns the current project path (empty string when not injected).
func currentProjectPath() string {
	projectPathMu.RLock()
	defer projectPathMu.RUnlock()
	if projectPathFunc == nil {
		return ""
	}
	return projectPathFunc()
}

// deliverableText returns the actual deliverable text for this delegation.
//
// For agents ending with agent_exit (Coding/Browser/DevOps/Chat all set StopOnFinish),
// ExecutorResult.Text is the small JSON segment returned by ExecuteAgentExit,
// the real analysis is scattered in the last assistant message. Without retrieving it,
// notes and artifacts would only have a single reason — the next Agent would have to redelegate to get back the existing conclusion.
func deliverableText(exec ExecutorResult) string {
	if !isAgentExitResult(exec.Text) {
		return exec.Text
	}
	for i := len(exec.History) - 1; i >= 0; i-- {
		m := exec.History[i]
		if m.Role == llm.RoleAssistant && strings.TrimSpace(m.Content) != "" {
			return m.Content
		}
	}
	return exec.Text
}

// isAgentExitResult recognizes ExecuteAgentExit's return shape ({"finished":true,"reason":"..."}).
// Criteria must be narrow: ordinary deliverable text happening to be a JSON segment is not rare, misjudgment would swap summary for irrelevant content.
func isAgentExitResult(text string) bool {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "{") {
		return false
	}
	var probe map[string]interface{}
	if err := json.Unmarshal([]byte(trimmed), &probe); err != nil {
		return false
	}
	finished, ok := probe["finished"].(bool)
	if !ok || !finished {
		return false
	}
	_, hasReason := probe["reason"]
	return hasReason
}

// collectHandoff extracts structured handoff from agent_exit's return value.
//
// Return value JSON shape is {"finished":true,"reason":"...","handoff":{...}}, same structure as tool params,
// so parser can directly consume it — collection point is therefore only here, executor doesn't need to know Handoff.
// Non-agent_exit endings (plain text reply, step exhaustion) return nil: rather not structured than fabricate a fake conclusion.
func collectHandoff(exec ExecutorResult, full string) *blackboard.Handoff {
	if !isAgentExitResult(exec.Text) {
		return nil
	}
	h := blackboard.ParseHandoff([]byte(exec.Text), reasonFromExitJSON(exec.Text), full)
	return &h
}

func reasonFromExitJSON(text string) string {
	var probe struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(text)), &probe); err != nil {
		return ""
	}
	return probe.Reason
}

// FinalizeResult unified constructor: full results persisted as artifact, generating tiered summaries.
// On Save failure falls back to full-text summary (info integrity first, never silently drop content, no error returned, no delegation blocking).
// FinalizeResult tiers execution results (summary / artifact / deliverable full text), and stamps
// ADR-13 execution metrics at the **only place**. Metrics use wrapper not individual return literal assignments: FinalizeResult has four
// return branches, missing one means "some paths have Steps always 0 and no error" — exactly the shape ADR-13 compensation control prevents.
func FinalizeResult(agentName, task string, exec ExecutorResult) AgentResult {
	r := finalizeResult(agentName, task, exec)
	r.Steps, r.Usage, r.StopKind = exec.Steps, exec.Usage, exec.StopKind
	r.MaxLLMCallMS = exec.MaxLLMCallMS
	return r
}

func finalizeResult(agentName, task string, exec ExecutorResult) AgentResult {
	mem := ConvertLLMHistoryToMemory(exec.History)
	full := deliverableText(exec)
	handoff := collectHandoff(exec, full)
	// Blueprint submission and its evidence: collection point same as handoff (executor doesn't know blueprint, tool layer only echoes params).
	// When no submission, returns nil, so evidence-side History scan never happens.
	blueprintItems, evidenceFiles := collectBlueprintSubmission(exec)

	// kill-switch or no text at all: fall back to old behavior, no persistence.
	if artifact.Disabled() || full == "" {
		return AgentResult{
			Text:          exec.Text,
			Summary:       exec.Text,
			Deliverable:   full,
			Memory:        mem,
			Handoff:       handoff,
			Blueprint:     blueprintItems,
			EvidenceFiles: evidenceFiles,
		}
	}

	// Within budget: full text is summary, zero behavior change, no persistence.
	if artifact.EstTokens(full) <= artifact.DefaultBudgetTokens {
		return AgentResult{
			Text:          exec.Text,
			Summary:       full,
			Deliverable:   full,
			Memory:        mem,
			Handoff:       handoff,
			Blueprint:     blueprintItems,
			EvidenceFiles: evidenceFiles,
		}
	}

	// Over budget: first persist **full deliverable text** to get Ref (pre-refactor stored exec.Text,
	// for agent_exit-ending agents that's just a small exit JSON).
	projectID := director.ComputeProjectID(currentProjectPath())
	store := artifact.DefaultStore()
	// kind only stamps source label, doesn't change any write semantics (Save failure still goes down the "fallback to full-text summary" path).
	ref, err := store.SaveWithKind(projectID, agentName, task, "", full, artifact.KindDelegateResult)
	if err != nil {
		// Save failed: fallback to full-text summary, don't block delegation.
		return AgentResult{
			Text:          exec.Text,
			Summary:       full,
			Deliverable:   full,
			Memory:        mem,
			Handoff:       handoff,
			Blueprint:     blueprintItems,
			EvidenceFiles: evidenceFiles,
		}
	}

	// With compliant handoff, summary is it — conclusion is a field, no longer relying on "prefix happens to have answer".
	// Otherwise fall back verbatim to Reduce prefix, worst case equals pre-refactor.
	summary := ""
	if handoff != nil && handoff.Degraded == "" {
		summary = handoff.Render(config.GlobalBlackboard().SummaryMaxRunes)
	}
	if summary == "" {
		summary, _ = artifact.Reduce(full, ref.ID, artifact.DefaultBudgetTokens)
	}
	// Write summary back into artifact (Load -> Summary -> overwrite same path).
	// Failure only affects artifact internal summary metadata integrity, doesn't affect return value, doesn't block delegation.
	_ = store.UpdateSummary(projectID, ref.ID, summary)

	// Text keeps pre-refactor shape (summary when over budget), Full variant then overwrites with exec.Text;
	// downstream needing full deliverable (note body) reads Deliverable.
	return AgentResult{
		Text:          summary,
		Summary:       summary,
		Deliverable:   full,
		ArtifactRef:   &ref,
		Memory:        mem,
		Handoff:       handoff,
		Blueprint:     blueprintItems,
		EvidenceFiles: evidenceFiles,
	}
}

// FinalizeResultFull is the Full variant of FinalizeResult: Text is always exec.Text complete output,
// for programmatic consumption chains depending on complete output (output parsing, RepoSummary, etc.);
// Summary/ArtifactRef tiering logic identical to FinalizeResult (LLM context still uses tiered summary).
func FinalizeResultFull(agentName, task string, exec ExecutorResult) AgentResult {
	r := FinalizeResult(agentName, task, exec)
	r.Text = exec.Text
	return r
}

// FormatForDirector generates the unified format text injected into Director context (two consumption points share, single source of format).
//   - When noteRef is empty and unresolvedCount is 0, output byte-level identical to old format;
//   - When noteRef non-empty, header line appends "note: {noteRef}";
//   - When unresolvedCount > 0, header line appends "| unresolved refs: N";
//   - With ArtifactRef: header + artifact metadata + summary + read_artifact retrieval hint.
func FormatForDirector(toolName string, r AgentResult, noteRef string, unresolvedCount int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Sub-Agent Result: %s]", toolName)
	if noteRef != "" {
		fmt.Fprintf(&b, " note: %s", noteRef)
	}
	if unresolvedCount > 0 {
		fmt.Fprintf(&b, " | unresolved refs: %d", unresolvedCount)
	}
	b.WriteByte('\n')
	if r.ArtifactRef == nil {
		b.WriteString(r.Summary)
		appendBlueprintAccount(&b, r)
		return b.String()
	}
	fmt.Fprintf(&b, "artifact: %s (%d chars total)\n", r.ArtifactRef.ID, r.ArtifactRef.CharCount)
	// TrimRight: Summary may have trailing newline (Reduce marker ends with \n),
	// uniformly remove then append single blank line, ensuring format determinism, no extra blank lines: Summary may have trailing newline (Reduce marker ends with \n),

	b.WriteString(strings.TrimRight(r.Summary, "\n"))
	b.WriteString("\n\n")
	fmt.Fprintf(&b, "[Output truncated to fit context. Full result stored as artifact %s. Call read_artifact(id=\"%s\") if you need details beyond the summary above.]",
		r.ArtifactRef.ID, r.ArtifactRef.ID)
	appendBlueprintAccount(&b, r)
	return b.String()
}

// appendBlueprintAccount appends the Repo blueprint account for this round after the deliverable.
// It must be **outside the return value body**: the body is the deliverable (read by notes, artifacts, compression),
// whereas this line is "did the write channel succeed", only useful for Director's decision, not content for anyone.
func appendBlueprintAccount(b *strings.Builder, r AgentResult) {
	if r.BlueprintAccount == "" {
		return
	}
	b.WriteString("\n\n[blueprint] ")
	b.WriteString(r.BlueprintAccount)
}
