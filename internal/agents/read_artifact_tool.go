package agents

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"yagent/internal/agents/director"
	"yagent/internal/artifact"
	"yagent/internal/config"
	"yagent/internal/tokenutil"
)

// This file implements the third batch of "delegation return value grading": the read_artifact tool.
// After a delegation result exceeds the budget it is truncated and written to disk as an artifact; Director gets the ID
// from the artifact: field of the [Sub-Agent Result] header and pages the full text back by ID when detail is needed.
// Errors are always returned to the LLM as friendly text (so it can self-correct), never as a Go error.
//
// The read path is streaming: LoadMeta (reads only the front-matter for id/agent/line_count) + WalkBody
// (per-line callback, stops early on demand) — the whole body is no longer Loaded into memory nor strings.Split
// into a million-line slice.
//
// Two paging budgets ([artifact] read_max_tokens):
//   - >0 (default 2000): a token budget. Two phases — ① cheaply collect candidates from the artifact.EstTokens rune heuristic
//      (candidate volume capped at readArtifactMaxCandidateBytes); ② calibrate only the whole candidate set with
//      tokenutil.EstimateTokens and, if over budget, binary-chop lines at line boundaries (never splitting multibyte characters).
//      When tokenutil is degraded (IsFallback: len/4 underestimates CJK by about 4x) that estimate is not trusted, and
//      the cut is the conservative upper bound of read_max_tokens runes instead.
//   - ==0: a kill switch, falling back to the old three rune constants (24000 runes / 4000 per line / 2000 lines).
//
// Behaviour kept in both modes: 1-based start_line / start_col coordinates and continuation hints,
// the "first line always emitted" guarantee against no-progress, 4000-rune clipping of overlong lines, and no [more:...] on the last page.

const (
	// readArtifactHardMaxLines is the hard cap on lines per call: an explicit max_lines is clamped to it;
	// the legacy rune mode (read_max_tokens=0) also falls back to it when max_lines is not given.
	// In token mode, no max_lines means no line cap — the token budget alone decides how many lines to read.
	readArtifactHardMaxLines = 2000
	// readArtifactMaxReturnRunes is the old rune budget (the regression path for read_max_tokens=0).
	// Includes the line-number prefix and truncation markers; overlong single lines already have readArtifactMaxLineRunes.
	readArtifactMaxReturnRunes = 24000
	// readArtifactMaxLineRunes is the rune cap for one displayed line (clipped with continuation coordinates).
	// Shared by both paging modes: the token budget only decides how many lines, while one line still gets a 4000-rune window.
	readArtifactMaxLineRunes = 4000
	// readArtifactMaxCandidateBytes is the hard byte cap for phase-one candidates of the two-phase paging.
	// Why cap it: the whole candidate set is sent to tiktoken (phase two), and when the user sets read_max_tokens high
	// there would be nothing to stop it growing to hundreds of kilobytes. At the default 2000 tokens the cheap estimate stops first
	//   (candidate <= ~8KB), so it never reaches the cap.
	readArtifactMaxCandidateBytes = 64 * 1024
)

// artifactFallbackProbe reports whether tokenutil degraded to len/4 estimation (and triggers the encoder's
// one-time initialization — its sync.Once lives inside EstimateTokens, without which IsFallback is never visible).
// It is a variable so a test can drive the whole handler path through the conservative branch.
var artifactFallbackProbe = func() bool {
	_ = tokenutil.EstimateTokens("x")
	return tokenutil.IsFallback()
}

// readArtifactTrace gathers the instrumentation fields of one read_artifact call.
// **Discipline: record only IDs / counts / booleans / timings; not one character of the body goes to the log** (the body is
// already a tool result that can be hundreds of thousands of characters; logging it would undo the reason the artifact was written).
type readArtifactTrace struct {
	id        string
	agent     string
	total     int    // total lines in the artifact (0 = metadata not read yet)
	lines     int    // lines actually returned this time
	truncated bool   // lines left unreturned (budget / max_lines cut; false on the last page)
	legacy    bool   // true when the old rune-budget path (read_max_tokens=0) was used
	budget    int    // effective token budget (0 on the legacy path)
	err       string // non-empty = no body was returned; a short reason code, not the full error
}

// executeReadArtifact is the read_artifact tool handler.
//
// Instrumentation: every path exits through a return, so one defer gathers a single slog.Debug —
// success/failure, artifact id, lines actually returned, whether the budget cut it, elapsed time. Debug because it is a
// routine per-tool-call event, and Info would flood every step. On failure error holds only a reason code (no body).
func executeReadArtifact(ctx context.Context, params map[string]interface{}) (interface{}, error) {
	start := time.Now()
	trace := readArtifactTrace{}
	defer func() {
		attrs := []any{
			"artifact_id", trace.id,
			"ok", trace.err == "",
			"lines_returned", trace.lines,
			"total_lines", trace.total,
			"truncated", trace.truncated,
			"legacy_rune_budget", trace.legacy,
			"budget_tokens", trace.budget,
			"duration_ms", time.Since(start).Milliseconds(),
		}
		if trace.agent != "" {
			attrs = append(attrs, "agent", trace.agent)
		}
		if trace.err != "" {
			attrs = append(attrs, "error", trace.err)
		}
		slog.Debug("read_artifact", attrs...)
	}()

	// 1. Argument parsing and validation.
	id, _ := params["id"].(string)
	id = strings.TrimSpace(id)
	trace.id = id
	if id == "" {
		trace.err = "invalid_id"
		return readArtifactErrorText("invalid artifact id: (empty)"), nil
	}

	startLine := intParam(params, "start_line", 1)
	if startLine < 1 {
		startLine = 1
	}
	// start_col is the continuation coordinate for a long line (1-based rune offset), applying only to this page's first line (start_line).
	// Why it is needed: tool results are mostly one line of JSON (list_dir's {"count":..,"files":[..]} is exactly one line), and the
	// reference given after the write-side budget gate truncates says "full text in artifact", yet read_artifact used to pin an
	// overlong single line to the first readArtifactMaxLineRunes runes — the tail was never readable and that promise fell flat.
	startCol := intParam(params, "start_col", 1)
	if startCol < 1 {
		startCol = 1
	}
	// Check whether max_lines was explicitly provided (distinguishing absent from an explicit 0 or negative value)
	maxLinesProvided := false
	explicitMaxLines := 0
	if v, ok := params["max_lines"]; ok {
		maxLinesProvided = true
		switch val := v.(type) {
		case float64:
			explicitMaxLines = int(val)
		case int:
			explicitMaxLines = val
		}
	}

	// 2. projectID: computed the same way as when FinalizeResult writes to disk (same projectPathProvider).
	projectID := director.ComputeProjectID(currentProjectPath())
	store := artifact.DefaultStore()

	// 3. Read only the metadata (front-matter), without Loading the whole body; Agent and friends fill the header line.
	meta, err := store.LoadMeta(projectID, id)
	if err != nil {
		trace.err = "load_meta_failed"
		return readArtifactLoadError(id, err), nil
	}
	trace.agent = meta.Agent
	total := meta.LineCount
	if total <= 0 {
		// front-matter is missing line_count (partial/hand-written file): fall back to counting, with the same semantics as strings.Split
		// (empty text counts as 1 line, a trailing newline adds one more empty line at the end).
		if total, err = store.TotalLines(projectID, id); err != nil {
			trace.err = "total_lines_failed"
			return readArtifactLoadError(id, err), nil
		}
	}
	trace.total = total

	if startLine > total {
		// start_line out of range: empty body plus a friendly hint, no panic.
		trace.err = "start_line_out_of_range"
		var b strings.Builder
		fmt.Fprintf(&b, "artifact %s | agent: %s | %d lines | showing nothing\n", meta.ID, meta.Agent, total)
		fmt.Fprintf(&b, "start_line=%d exceeds total lines (%d). Retry with a start_line between 1 and %d.",
			startLine, total, total)
		return b.String(), nil
	}

	// 4. Paging budget: [artifact] read_max_tokens (default 2000); 0 = the old rune behaviour.
	budget, legacy, err := resolveReadArtifactBudget(config.GlobalArtifact().ReadMaxTokens)
	if err != nil {
		trace.err = "bad_budget"
		return readArtifactErrorText("read_artifact failed: " + err.Error()), nil
	}
	trace.budget, trace.legacy = budget, legacy

	// An explicit max_lines is an extra line cap (the smaller of it and the token budget), clamped to [1, 2000];
	// when absent or invalid: legacy mode caps at 2000 remaining lines, token mode sets no line cap.
	lineCap := 0
	if maxLinesProvided && explicitMaxLines >= 1 {
		lineCap = explicitMaxLines
		if lineCap > readArtifactHardMaxLines {
			lineCap = readArtifactHardMaxLines
		}
	} else if legacy {
		lineCap = readArtifactHardMaxLines
	}

	// Line number width is right-aligned to the total line count (read_file style).
	width := len(strconv.Itoa(total))

	// The phase-two measure: normally a tiktoken token count; after degrading, a rune count.
	var measure func(string) int
	if !legacy {
		measure = artifactPageMeasure(artifactFallbackProbe())
	}

	// 5. Stream lines into candidates (WalkBody: returning false from the callback stops early, the rest is never read into memory).
	var (
		rendered     []string
		cheapEst     int // phase-one rune heuristic estimate (token scale)
		candBytes    int
		runesUsed    int // accumulated old rune budget (the read_max_tokens=0 path)
		cancelErr    error
		colExceeded  bool
		colN, colLen int
		// the first line's raw runes and starting column: an over-budget first line is re-rendered in a narrower window.
		firstLineRunes []rune
		firstLineCol   = startCol
	)
	walkErr := store.WalkBody(projectID, id, func(lineNo int, line string) bool {
		// ctx cancellation: checked on every line, so paging a large artifact need not scan it all.
		if err := ctx.Err(); err != nil {
			cancelErr = err
			return false
		}
		if lineNo < startLine {
			return true
		}
		if lineCap > 0 && lineNo-startLine >= lineCap {
			return false
		}
		lineRunes := []rune(line)
		// start_col applies only to this page's first line: paging uses start_line, continuing a long line uses start_col.
		col := 1
		if lineNo == startLine {
			col = startCol
			if col > 1 && col > len(lineRunes) {
				// Out of range gives an actionable hint instead of silently returning an empty body.
				// Note it is checked only when col>1: an empty line has len 0, and col==1 is its normal starting point.
				colExceeded, colN, colLen = true, lineNo, len(lineRunes)
				return false
			}
		}
		out := renderArtifactLine(lineNo, width, lineRunes, col, readArtifactMaxLineRunes)
		if legacy {
			// Old rune budget: the first line is always emitted, following lines stop at the budget (byte-identical to before the refactor).
			lineOutRunes := len([]rune(out))
			if runesUsed > 0 && runesUsed+lineOutRunes > readArtifactMaxReturnRunes {
				return false
			}
			rendered = append(rendered, out)
			runesUsed += lineOutRunes
			return true
		}
		// Phase one (cheap positioning): accumulate the rune heuristic, capping the candidate volume.
		est := artifact.EstTokens(out)
		if len(rendered) == 0 {
			// Always collect the first line (no-progress guarantee) even if it is over budget by itself — phase two shrinks it.
			rendered = append(rendered, out)
			firstLineRunes = lineRunes
			cheapEst += est
			candBytes += len(out)
			return true
		}
		if cheapEst+est > budget || candBytes+len(out) > readArtifactMaxCandidateBytes {
			return false
		}
		rendered = append(rendered, out)
		cheapEst += est
		candBytes += len(out)
		return true
	})
	switch {
	case walkErr != nil:
		trace.err = "walk_failed"
		return readArtifactLoadError(id, walkErr), nil
	case cancelErr != nil:
		// Cancellation is the caller's business, not the artifact's: the handler contract still returns no Go error, but the reason
		// is spelled out so the model does not mistake a cancel for a paging failure and retry at the same coordinates.
		trace.err = "canceled"
		return readArtifactErrorText(fmt.Sprintf("read_artifact canceled: %v", cancelErr)), nil
	case colExceeded:
		trace.err = "start_col_out_of_range"
		var b strings.Builder
		fmt.Fprintf(&b, "artifact %s | agent: %s | %d lines | showing nothing\n", meta.ID, meta.Agent, total)
		fmt.Fprintf(&b, "start_col=%d exceeds line %d length (%d runes). Retry with start_col between 1 and %d.",
			startCol, colN, colLen, colLen)
		return b.String(), nil
	case len(rendered) == 0:
		// front-matter line_count does not match the real body (edited or partial file): the body simply has no such line.
		// Do not silently return an empty body (showing 1-0); give the same actionable hint as out of range.
		trace.err = "empty_page"
		var b strings.Builder
		fmt.Fprintf(&b, "artifact %s | agent: %s | %d lines | showing nothing\n", meta.ID, meta.Agent, total)
		fmt.Fprintf(&b, "start_line=%d exceeds total lines (%d). Retry with a start_line between 1 and %d.",
			startLine, total, total)
		return b.String(), nil
	}

	// 6. Phase two (precise calibration): measure the candidate set once as a whole; over budget → binary-chop at line boundaries.
	// Line-boundary bisection never splits multibyte characters (compression's byte-domain bisection does not apply here).
	if !legacy {
		k := fitRenderedLines(measure, rendered, budget)
		rendered = rendered[:k]
		if k == 1 && measure(rendered[0]) > budget {
			// The first line is over budget by itself: shrink it by rune window, at least 1 rune (coordinates always advance).
			rendered[0] = shrinkArtifactFirstLine(startLine, width, firstLineRunes, firstLineCol, measure, budget)
		}
	}

	// 7. Assemble: header + body + tail (no [more:...] on the last page).
	actualEnd := startLine + len(rendered) - 1
	var b strings.Builder
	fmt.Fprintf(&b, "artifact %s | agent: %s | %d lines | showing %d-%d\n",
		meta.ID, meta.Agent, total, startLine, actualEnd)
	for _, lineOut := range rendered {
		fmt.Fprint(&b, lineOut)
	}
	if remaining := total - actualEnd; remaining > 0 {
		fmt.Fprintf(&b, "[more: %d lines left; continue with start_line=%d]", remaining, actualEnd+1)
	}
	// Instrumentation tail: lines actually returned + whether anything remains (both budget and max_lines cuts show up here).
	trace.lines = len(rendered)
	trace.truncated = actualEnd < total
	return b.String(), nil
}

// resolveReadArtifactBudget interprets [artifact] read_max_tokens as (token budget, is legacy rune mode).
//   - 0  -> old rune behaviour (kill switch)
//   - >0 -> token budget
//   - <0 -> an error: a budget that cannot fit a single rune is reported explicitly, never silently returning an empty body
func resolveReadArtifactBudget(readMaxTokens int) (budget int, legacy bool, err error) {
	switch {
	case readMaxTokens == 0:
		return 0, true, nil
	case readMaxTokens < 0:
		return 0, false, fmt.Errorf(
			"token budget too small (read_max_tokens=%d) to fit a single rune; set read_max_tokens >= 1, or 0 for the legacy rune budget",
			readMaxTokens)
	default:
		return readMaxTokens, false, nil
	}
}

// artifactPageMeasure decides the measure for phase two of token paging:
//   - normal: tokenutil.EstimateTokens (tiktoken cl100k_base token count);
//   - degraded (tokenutil.IsFallback): len/4 is not trusted (underestimates CJK by about 4x), so runes are counted instead —
//     the budget number is used directly as a rune cap (read_max_tokens runes), which is the conservative direction.
func artifactPageMeasure(fallback bool) func(string) int {
	if fallback {
		return utf8.RuneCountInString
	}
	return tokenutil.EstimateTokens
}

// fitRenderedLines binary-searches on line boundaries and returns the largest line count within budget (at least 1: the first line is always emitted).
// measure is monotone non-decreasing in the line count (both token estimate and rune count are), so bisection holds.
// Returns 1 when even the first line alone is over budget — the first-line guarantee outranks the budget and the caller shrinks the first-line window.
func fitRenderedLines(measure func(string) int, lines []string, budget int) int {
	if len(lines) == 0 {
		return 0
	}
	if measure(strings.Join(lines, "")) <= budget {
		return len(lines)
	}
	if measure(lines[0]) > budget {
		return 1
	}
	lo, hi := 1, len(lines)-1 // lines[:1] is within budget, lines[:len] is not
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if measure(strings.Join(lines[:mid], "")) <= budget {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
}

// shrinkArtifactFirstLine binary-searches a rune window to bring an over-budget first line within budget;
// at least 1 rune is shown (even if one rune does not fit it is still emitted — the first-line guarantee outranks the budget,
// and the coordinate must advance or the model would loop on the same coordinate). An empty line is returned unchanged.
func shrinkArtifactFirstLine(n, width int, lineRunes []rune, col int, measure func(string) int, budget int) string {
	remaining := len(lineRunes) - (col - 1)
	if remaining < 1 {
		return renderArtifactLine(n, width, lineRunes, col, readArtifactMaxLineRunes)
	}
	hi := remaining
	if hi > readArtifactMaxLineRunes {
		hi = readArtifactMaxLineRunes
	}
	best := 1
	for lo := 1; lo <= hi; {
		mid := (lo + hi) / 2
		if measure(renderArtifactLine(n, width, lineRunes, col, mid)) <= budget {
			best = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return renderArtifactLine(n, width, lineRunes, col, best)
}

// renderArtifactLine renders one line (line-number prefix + truncation marker + continuation hint, ending with '\n').
//
//	n: 1-based line number; width: right-align width of the line number
//	lineRunes: the full line's runes (no '\n')
//	col: 1-based starting rune column (only this page's first line may be >1)
//	displayRunes: the most runes to display for this line (normally always readArtifactMaxLineRunes; smaller when the first line is over budget)
//
// Output shape is byte-identical to the old implementation:
//
//	normal line     "%*d: <line>\n"
//	overlong (col=1) "%*d: <first N runes> ... [line %d truncated, %d runes total] [continue with start_line=%d start_col=%d]\n"
//	continued (col>1) "%*d: <runes col..N> ... [line %d runes %d-%d of %d] [continue with start_line=%d start_col=%d]\n"
func renderArtifactLine(n, width int, lineRunes []rune, col, displayRunes int) string {
	from := col - 1
	if from < 0 {
		from = 0
	}
	if from > len(lineRunes) {
		from = len(lineRunes)
	}
	to := from + displayRunes
	if to > len(lineRunes) {
		to = len(lineRunes)
	}
	truncated := to < len(lineRunes)
	if col <= 1 && !truncated {
		return fmt.Sprintf("%*d: %s\n", width, n, string(lineRunes))
	}
	var b strings.Builder
	if col <= 1 {
		fmt.Fprintf(&b, "%*d: %s ... [line %d truncated, %d runes total]",
			width, n, string(lineRunes[:to]), n, len(lineRunes))
	} else {
		fmt.Fprintf(&b, "%*d: %s ... [line %d runes %d-%d of %d]",
			width, n, string(lineRunes[from:to]), n, from+1, to, len(lineRunes))
	}
	if truncated {
		fmt.Fprintf(&b, " [continue with start_line=%d start_col=%d]", n, to+1)
	}
	b.WriteString("\n")
	return b.String()
}

// readArtifactLoadError maps LoadMeta / TotalLines / WalkBody errors to the existing error text
// (the model can self-correct); the wording is byte-identical to before the refactor.
func readArtifactLoadError(id string, err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "invalid artifact id"):
		// artifact package ID whitelist check failed (including path traversal attempts).
		return readArtifactErrorText("invalid artifact id: " + id)
	case errors.Is(err, fs.ErrNotExist):
		// The artifact package wraps the os.Open error with %w, so errors.Is can see through to not-found.
		return readArtifactErrorText("artifact not found: " + id)
	default:
		return readArtifactErrorText(fmt.Sprintf("read_artifact failed: %v", err))
	}
}

// intParam reads an int parameter from params: when the LLM calls over JSON numbers decode as float64;
// an int passed directly (programmatic call path) is also accepted, other types fall back to the default.
func intParam(params map[string]interface{}, key string, def int) int {
	switch v := params[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	default:
		return def
	}
}

// readArtifactErrorText: the unified error text format: explanation + self-correction hint.
func readArtifactErrorText(msg string) string {
	return msg + "\n请核对委派结果头部中的 artifact id（[Sub-Agent Result] 头部的 artifact: 字段）。"
}
