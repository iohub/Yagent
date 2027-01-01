// Package toolresult is the single implementation of the write-side budget gate for tool results.
//
// Each of the two LLM loops has one place where tool results are committed (the child Agent's executor.go commitToolCall and the
// Director's planner_delegate.go commitPlannerToolCall). After commit the same text is consumed in four places: messages,
// ConversationMemory, Publish events and rollout. Previously both only checked for zero length — a list_dir returning
// 6439 files (422,512 bytes) went into messages verbatim, and the Director's next input_tokens jumped from 12,577 to
// 194,121, then hovered at 194K–237K for twelve turns.
//
// The gate runs once before commit and its output is the committed text: truncating only messages while writing the full
// text to the rollout would split replay from reality (the same session would look different on disk), so there is deliberately no "half truncate" entry.
//
// When over budget, persist the full text first and then truncate: the artifact ref in the truncated text must point at something real;
// the reverse order gives an unredeemable promise. When persisting fails, do NOT truncate (keep the full text) — output that is both truncated and unrecoverable is silent information loss.
//
// Dependency constraint: only artifact / compression / tokenutil / toolspec, and do NOT import internal/agents
// (the Director subpackage must be able to import this package, see scripts/check_no_agents_import.sh).
package toolresult

import (
	"fmt"
	"log/slog"

	"yagent/internal/artifact"
	"yagent/internal/compression"
	"yagent/internal/tokenutil"
	"yagent/internal/toolspec"
)

// DefaultMaxTokens is the default for [agent] tool_result_max_tokens.
// It must match config.DefaultToolResultMaxTokens (pinned by an aggregate test, same approach as exit_payload.go):
// this is only a usable default for construction points without config (DefaultExecutorConfig), not a second source of truth.
const DefaultMaxTokens = 4000

// Store is the minimal persistence surface the gate needs: *artifact.Store satisfies it and tests can inject a fake.
type Store interface {
	Save(projectID, agent, task, summary, fullText string) (artifact.Ref, error)
}

// kindStore is an optional extension of Store: *artifact.Store has SaveWithKind, which stamps
// kind=artifact.KindToolOutput on save (for future source-based cleanup). Making it an optional interface rather than
// adding it to Store keeps fakes that only implement Save from having to change — without the capability it falls back to Save.
type kindStore interface {
	SaveWithKind(projectID, agent, task, summary, fullText, kind string) (artifact.Ref, error)
}

// saveToolOutput uses the kind-aware entry point; falls back to Save when the injected Store lacks it.
func saveToolOutput(st Store, projectID, agent, task, summary, fullText string) (artifact.Ref, error) {
	if ks, ok := st.(kindStore); ok {
		return ks.SaveWithKind(projectID, agent, task, summary, fullText, artifact.KindToolOutput)
	}
	return st.Save(projectID, agent, task, summary, fullText)
}

// Gate is the budget gate for one tool result.
//
// MaxTokens <= 0 = gate closed (skip the whole check, keep the old behaviour): this is the meaning of
// [agent] tool_result_max_tokens = 0, and the zero value of a construction point not wired up yet — opposite to
// MaxExitPayloadBytes, where 0 collapses to a default; here 0 explicitly means "no limit".
type Gate struct {
	MaxTokens int
	// Agent goes into the artifact metadata: browsing the artifact directory later should show whose output this is.
	Agent string
	// ProjectID must have the same origin as read_artifact uses (director.ComputeProjectID(project path)) —
	// otherwise the reference cannot be fetched back on the Director side.
	ProjectID string
	// Store nil or artifact.Disabled() true = storage unavailable: still truncate, but only attach a retry hint.
	Store Store
	// PtcHint says whether this truncation should also carry the ptc_run suggestion line. Zero value false = not a word added
	// (existing behaviour byte-identical); the construction point sets it from "profile in {coding,repo} and the current tool surface really has
	// ptc_run" (one source of the criterion: agents.ptcGuidanceApplies, same gate as the PTC guidance section of the system prompt). This package does not guess: it has no profile and should not know the PTC switch.
	PtcHint bool
}

// Result is the gate output. Text is what should be committed (to messages / memory / Publish / rollout).
type Result struct {
	Text           string
	Truncated      bool
	ArtifactID     string
	OriginalTokens int
	KeptTokens     int
}

// Apply decides whether a tool result is over budget; if so it persists the full text, truncates, and appends the ref line.
// Within budget (or gate closed, or the tool is protected) it returns the input as is, Text byte-identical to the input.
func (g Gate) Apply(toolName, callID, result string) Result {
	if g.MaxTokens <= 0 || result == "" || skipTool(toolName) {
		return Result{Text: result}
	}
	// Token count cannot exceed byte count (each cl100k token covers at least one byte, the fallback estimate is len/4),
	// so if the length is within budget there is no need to run tiktoken — most tool calls take this fast path.
	if len(result) <= g.MaxTokens {
		return Result{Text: result}
	}
	original := tokenutil.EstimateTokens(result)
	if original <= g.MaxTokens {
		return Result{Text: result}
	}

	// Persist first to get the ID, then truncate: the ID in the ref line must point at a really existing full text.
	id := ""
	if g.Store != nil && !artifact.Disabled() {
		ref, err := saveToolOutput(
			g.Store,
			g.ProjectID, g.Agent,
			fmt.Sprintf("tool output: %s (call_id=%s)", toolName, callID),
			fmt.Sprintf("工具输出全文（%s，原始 %d tokens）", toolName, original),
			result,
		)
		if err != nil {
			// When persisting fails, rather not truncate: output that is truncated with no way back is silent information loss.
			slog.Warn("工具结果超出预算但 artifact 落盘失败，保留全文",
				"tool", toolName, "call_id", callID,
				"tokens", original, "budget_tokens", g.MaxTokens, "error", err)
			return Result{Text: result, OriginalTokens: original, KeptTokens: original}
		}
		id = ref.ID
	}

	// The ref line itself consumes budget: compute it first, then decide how much body to keep, so the committed total really fits the budget.
	note := TruncationNote(id, original, g.MaxTokens)
	if g.PtcHint && toolspec.Programmatic(toolName) {
		// The truncation point itself is the evidence: the model is fighting a read-only tool that "cannot be fetched in one go". So only
		// one sentence is added, and both conditions must hold — the tool is callable from a script (Spec.Callers;
		// run_bash / write tools / delegate_* are never hinted: suggesting something impossible is worse than saying nothing),
		// and PtcHint (profile in {coding,repo} and the tool surface really has ptc_run).
		// It is appended after note and counted before keep, so it cannot push the committed text over budget.
		note += PtcHintLine
	}
	keep := g.MaxTokens - tokenutil.EstimateTokens(note)
	if keep < 1 {
		// Budget too small to fit the marker: the body yields, the ref line must stay (the model needs it to fetch the full text or use narrower arguments).
		keep = 1
	}
	truncated := compression.TruncateToTokenBudget(result, keep)
	slog.Warn("工具结果超出预算，已截断",
		"tool", toolName, "call_id", callID,
		"original_tokens", original, "budget_tokens", g.MaxTokens, "artifact_id", id)
	return Result{
		Text:           truncated + note,
		Truncated:      true,
		ArtifactID:     id,
		OriginalTokens: original,
		KeptTokens:     tokenutil.EstimateTokens(truncated),
	}
}

// skipTool reports which tools bypass the gate; criteria all come from existing declarations, no new list here:
//   - agent_exit returns a structured handoff payload (finished / reason / handoff) that downstream parses as JSON
//     (isAgentExitResult -> close-out classification and handoff collection) — truncating would turn a successful close-out into
//     "not an agent_exit result"; it has its own [agent] max_exit_payload_bytes input budget.
//   - TruncProtected is the compaction layer's promise of "never truncate" (non-refetchable analysis output such as
//     deepthinking / design / load_tool). Truncating first on the write side would break that promise earlier.
//   - ResultBudgetExempt is the declaration of paginated readers like read_artifact / read_note (registered in
//     specs.go's registerContextSpecs): they have their own per-call cap (2000 lines /
//     24000 runes / 4000 runes per line, see read_artifact_tool.go) and are the only way to fetch full text.
//     Truncating again would only give the model "another artifact id pointing at a truncated copy" — fetch in a loop and
//     never see it all, while the "fetch with read_artifact" line in the truncated text becomes empty words (the E2E round-trip case
//     TestE2E_Handoff_OversizedResultRoundTripsThroughArtifact pins exactly this chain).
func skipTool(name string) bool {
	return name == "agent_exit" ||
		toolspec.TruncationPriority(name) == -1 ||
		toolspec.ResultBudgetExempt(name)
}

// TruncationNote is the ref line appended at the end of the truncated body: it tells the model the body was cut and where to fetch it.
// Empty artifactID means storage is unavailable — then give an actionable retry hint instead of only saying "truncated".
// Exported so assertions on the wording (tests, TUI diagnostics) share one copy with production.
func TruncationNote(artifactID string, originalTokens, budgetTokens int) string {
	if artifactID != "" {
		return fmt.Sprintf("\n[工具输出已截断：原始 %d tokens 超出预算 %d tokens；全文见 artifact: %s（read_artifact(id=%q) 取回，或用更窄的参数重试）]",
			originalTokens, budgetTokens, artifactID, artifactID)
	}
	return fmt.Sprintf("\n[工具输出已截断：原始 %d tokens 超出预算 %d tokens；artifact 存储不可用，请改用更窄的参数重试（read_file 指定 start_line/max_lines、list_dir 换更窄的 dir_path、search_by_regex 收窄 query 或 search_directory）]",
		originalTokens, budgetTokens)
}

// PtcHintLine is the one line of PTC advice at the end of the truncation marker, appended only when Gate.PtcHint is true and the tool
// is callable from a script (criterion and budget accounting both in Apply). Exported so assertions share one copy with production
// — same reason as TruncationNote.
//
// Threshold and wording match internal/agents/ptc_guidance.md and ptc_help's guide ("3+ similar read-only
// calls", "4000 token truncation"): this is already after the first truncation, so it says "if 2+ more are needed".
// It only points the direction and does not teach how to write a script — that is the job of the guidance section and ptc_help; this line
// only points the model at another path in the moment it is stuck on truncation.
const PtcHintLine = "\n[同类只读调用若还要 ≥2 次，改用 ptc_run 一次聚合：脚本内回调的结果不进上下文]"
