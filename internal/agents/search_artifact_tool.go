package agents

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"yagent/internal/agents/director"
	"yagent/internal/artifact"
	"yagent/internal/config"
)

// This file implements the `search_artifact` tool: literal search over artifact bodies.
//
// Motivation: `search_by_regex` is visible only to Director/Repo/Coding/DevOps (it relies on the
// repo-side rg executor), so Chat and Browser have no content search; artifacts (delegate results,
// the spilled full text of oversized tool output) are exactly what they most need to read back.
// `search_artifact` uses only artifact.Store's streaming API (List + WalkBody), available on all six agent surfaces (Available = d.HasBoard()).
//
// Line numbers align with `read_artifact`: the emitted numbers are the same 1-based numbering
// (both come from WalkBody), so a match line can be followed up directly with
// `read_artifact(id=..., start_line=...)`.
//
// Errors are always returned as friendly text (so the model can self-correct), never a Go error — same contract as `read_artifact`.

const (
	// searchArtifactMatchCap is the per-call match cap (aligned with the tools-level maxGrepMatches: 200).
	// Scanning stops at the cap and a trailing hint says that more matches exist.
	searchArtifactMatchCap = 200
	// searchArtifactDefaultContextLines is the default number of context lines shown around a match.
	searchArtifactDefaultContextLines = 2
	// searchArtifactMaxContextLines is the upper bound for context_lines (clamped; negatives count as 0).
	searchArtifactMaxContextLines = 5
	// searchArtifactMaxLineRunes caps the runes shown per line: an over-long line (tool output is often one
	// huge JSON line) is cut to the first N runes with a truncation note, else one line would eat the whole budget.
	searchArtifactMaxLineRunes = 500
)

// searchArtifactLine is one line to display (a match line or a context line).
type searchArtifactLine struct {
	lineNo int
	match  bool
	text   string
}

// searchArtifactBlock is the match block of one artifact (rendered as one text section).
type searchArtifactBlock struct {
	id    string
	total int // total number of matches in this artifact
	lines []searchArtifactLine
}

// searchArtifactTrace collects the telemetry fields of one search_artifact call.
// **Rule: log only the query, counts, booleans and timings — not one character of a match line**
// (those lines are the artifact body being searched).
type searchArtifactTrace struct {
	query        string // truncated to searchArtifactQueryLogRunes runes
	id           string // non-empty only when a single artifact is pinned
	scannedArts  int
	scannedLines int
	matches      int
	truncated    bool // hit the match cap or the token budget
	budgetTrunc  bool
	err          string // non-empty = the call failed; the value is a short reason code
}

// searchArtifactQueryLogRunes is the max runes of a query in the log; longer ones are cut with an ellipsis.
// 80 runes show what was searched without letting a long model-supplied string blow up the log line.
const searchArtifactQueryLogRunes = 80

// truncateSearchArtifactQuery trims the query to the log budget (never splitting multi-byte characters).
func truncateSearchArtifactQuery(q string) string {
	runes := []rune(q)
	if len(runes) <= searchArtifactQueryLogRunes {
		return q
	}
	return string(runes[:searchArtifactQueryLogRunes]) + "…"
}

// executeSearchArtifact is the search_artifact tool handler.
//
// Telemetry: the only exit is return, so a defer emits one slog.Debug — query (truncated),
// artifacts scanned, lines scanned, matches, truncation flags and duration. Debug level: one line per tool call,
// since Info would spam per step; the log carries no body text.
func executeSearchArtifact(ctx context.Context, params map[string]interface{}) (interface{}, error) {
	start := time.Now()
	var trace searchArtifactTrace
	defer func() {
		attrs := []any{
			"query", trace.query,
			"ok", trace.err == "",
			"artifacts_scanned", trace.scannedArts,
			"lines_scanned", trace.scannedLines,
			"matches", trace.matches,
			"truncated", trace.truncated,
			"budget_truncated", trace.budgetTrunc,
			"duration_ms", time.Since(start).Milliseconds(),
		}
		if trace.id != "" {
			attrs = append(attrs, "artifact_id", trace.id)
		}
		if trace.err != "" {
			attrs = append(attrs, "error", trace.err)
		}
		slog.Debug("search_artifact", attrs...)
	}()

	// 1. Parse and validate the parameters. query is a literal (no tokenizing, no regex); only trimmed to test emptiness.
	query := strings.TrimSpace(stringParam(params, "query"))
	trace.query = truncateSearchArtifactQuery(query)
	if query == "" {
		trace.err = "empty_query"
		return searchArtifactErrorText("query is required: search_artifact needs a non-empty literal string"), nil
	}
	contextLines := intParam(params, "context_lines", searchArtifactDefaultContextLines)
	if contextLines < 0 {
		contextLines = 0
	}
	if contextLines > searchArtifactMaxContextLines {
		contextLines = searchArtifactMaxContextLines
	}
	id := strings.TrimSpace(stringParam(params, "id"))
	trace.id = id

	// 2. projectID has the same source as read_artifact / FinalizeResult; the store re-reads
	//    YAGENT_ARTIFACT_ROOT on every call (DefaultStore), so tests can isolate it with t.Setenv.
	projectID := director.ComputeProjectID(currentProjectPath())
	store := artifact.DefaultStore()

	// 3. What to scan: with an id, only that artifact (LoadMeta also does the id allow-list and
	//    existence check, reusing read_artifact's error wording); otherwise List returns all artifacts (newest first).
	var metas []artifact.Artifact
	if id != "" {
		meta, err := store.LoadMeta(projectID, id)
		if err != nil {
			trace.err = "load_meta_failed"
			return readArtifactLoadError(id, err), nil
		}
		meta.FullText = ""
		metas = append(metas, meta)
	} else {
		list, err := store.List(projectID)
		if err != nil {
			trace.err = "list_failed"
			return searchArtifactErrorText(fmt.Sprintf("search_artifact failed: %v", err)), nil
		}
		metas = list
	}

	needle := strings.ToLower(query)
	var (
		blocks       []searchArtifactBlock
		scannedArts  int
		scannedLines int
		totalMatches int
		moreMatches  bool // a new match was found after the 200 cap was reached
		capHitID     string
		cancelErr    error
	)

	// 4. Stream every artifact (newest first); within an artifact, lines ascend by line number.
	for _, meta := range metas {
		if moreMatches || cancelErr != nil {
			break
		}
		scannedArts++
		blk := searchArtifactBlock{id: meta.ID}
		seen := map[int]bool{}     // line number -> already in blk.lines (dedupe)
		idxByLine := map[int]int{} // line number -> index in blk.lines (upgrade to match in place)
		var recent []searchArtifactLine
		pending := 0

		walkErr := store.WalkBody(projectID, meta.ID, func(lineNo int, line string) bool {
			// ctx cancellation: checked on every line, so a long scan across artifacts need not read the remainder.
			if err := ctx.Err(); err != nil {
				cancelErr = err
				return false
			}
			scannedLines++
			if strings.Contains(strings.ToLower(line), needle) {
				if totalMatches >= searchArtifactMatchCap {
					// At the match cap: only probe whether more matches exist, to decide the truncation hint.
					moreMatches = true
					capHitID = meta.ID
					return false
				}
				// Match: first append the leading lines (the recent ring window), then this line.
				for _, r := range recent {
					if !seen[r.lineNo] {
						seen[r.lineNo] = true
						idxByLine[r.lineNo] = len(blk.lines)
						blk.lines = append(blk.lines, searchArtifactLine{lineNo: r.lineNo, text: r.text})
					}
				}
				recent = nil
				if idx, ok := idxByLine[lineNo]; ok {
					// This line already appeared as trailing context of an earlier match: upgrade it in place to a
					// match line — each line is emitted only once (dedupe).
					blk.lines[idx].match = true
				} else {
					seen[lineNo] = true
					idxByLine[lineNo] = len(blk.lines)
					blk.lines = append(blk.lines, searchArtifactLine{lineNo: lineNo, match: true, text: line})
				}
				blk.total++
				totalMatches++
				pending = contextLines
				if totalMatches >= searchArtifactMatchCap {
					capHitID = meta.ID
				}
				return true
			}
			// Non-match line: the contextLines lines after a match are shown as trailing context;
			// the rest enter the recent ring window and become leading context of the next match.
			if pending > 0 {
				if !seen[lineNo] {
					seen[lineNo] = true
					blk.lines = append(blk.lines, searchArtifactLine{lineNo: lineNo, text: line})
				}
				pending--
				return true
			}
			if contextLines > 0 {
				recent = append(recent, searchArtifactLine{lineNo: lineNo, text: line})
				if len(recent) > contextLines {
					recent = recent[len(recent)-contextLines:]
				}
			}
			return true
		})
		if walkErr != nil {
			// Reading one artifact failed (corrupt file / mid-stream I/O error): skip it rather than fail the call.
			totalMatches -= blk.total
			continue
		}
		if blk.total > 0 {
			sort.Slice(blk.lines, func(i, j int) bool { return blk.lines[i].lineNo < blk.lines[j].lineNo })
			blocks = append(blocks, blk)
		}
	}

	if cancelErr != nil {
		trace.err = "canceled"
		trace.scannedArts, trace.scannedLines, trace.matches = scannedArts, scannedLines, totalMatches
		return searchArtifactErrorText(fmt.Sprintf("search_artifact canceled: %v", cancelErr)), nil
	}
	// Record the scan results in the trace first: hits count as success (ok=true), "0 matches" is a result too.
	trace.scannedArts, trace.scannedLines, trace.matches = scannedArts, scannedLines, totalMatches
	trace.truncated = moreMatches
	if totalMatches == 0 {
		return fmt.Sprintf("no matches for %q (searched %d artifacts, %d lines)", query, scannedArts, scannedLines), nil
	}

	// 5. Render + token budget ([artifact] search_max_tokens).
	//    0 = no budget (only the 200-match cap protects);
	//    positive = token budget for the whole response (headers/footers included; when tokenutil degrades it counts
	//    runes, the same measure as read_artifact's artifactPageMeasure).
	budget := config.GlobalArtifact().SearchMaxTokens
	measure := artifactPageMeasure(artifactFallbackProbe())

	var (
		out             strings.Builder
		used            int
		budgetTruncated bool
		truncatedID     string
		emitted         bool
	)
	for _, blk := range blocks {
		lines := make([]string, len(blk.lines))
		for i, ln := range blk.lines {
			lines[i] = renderSearchArtifactLine(ln, searchArtifactMaxLineRunes)
		}
		headerFor := func(shown int) string {
			return fmt.Sprintf("artifact %s | matches: %d | showing 1-%d\n", blk.id, blk.total, shown)
		}
		footer := fmt.Sprintf("继续: read_artifact(id=\"%s\", start_line=%d)\n", blk.id, blk.lines[0].lineNo)
		// header cost is measured as "all matches shown" (a few characters more, deliberately conservative).
		headerCost := measure(headerFor(blk.total))
		footerCost := measure(footer)

		fitted := 0
		for i, s := range lines {
			c := measure(s)
			if budget > 0 && used+headerCost+footerCost+c > budget {
				budgetTruncated = true
				truncatedID = blk.id
				break
			}
			used += c
			fitted = i + 1
		}
		if fitted == 0 {
			budgetTruncated = true
			truncatedID = blk.id
			if emitted {
				break // budget exhausted: no further blocks are emitted
			}
			// First block always makes progress: even if the first line overruns the budget, emit up to the first
			// match line (same as read_artifact's first-line-always rule, else the model gets an empty body).
			fitted = 1
			for i, ln := range blk.lines {
				if ln.match {
					fitted = i + 1
					break
				}
			}
			for i := 0; i < fitted; i++ {
				used += measure(lines[i])
			}
		}
		shown := 0
		for i := 0; i < fitted; i++ {
			if blk.lines[i].match {
				shown++
			}
		}
		out.WriteString(headerFor(shown))
		for i := 0; i < fitted; i++ {
			out.WriteString(lines[i])
		}
		out.WriteString(footer)
		out.WriteString("\n")
		used += headerCost + footerCost
		emitted = true
		if fitted < len(lines) {
			break // this block was cut by the budget, no further blocks are attempted
		}
	}

	// 6. Trailing hints: match-cap and token-budget truncation both carry an actionable next step.
	if moreMatches {
		fmt.Fprintf(&out, "[more matches not shown: reached the %d-match cap; narrow query or pass id=%s]\n",
			searchArtifactMatchCap, capHitID)
	}
	if budgetTruncated {
		idHint := truncatedID
		if idHint == "" {
			idHint = blocks[0].id
		}
		fmt.Fprintf(&out, "[truncated: search output hit the [artifact] search_max_tokens budget (%d tokens); narrow query, pass id=%s, or lower context_lines]\n",
			budget, idHint)
	}
	// Trace wrap-up: both truncations (match cap / token budget) count as truncated; the budget one is flagged separately.
	trace.truncated = moreMatches || budgetTruncated
	trace.budgetTrunc = budgetTruncated
	return out.String(), nil
}

// renderSearchArtifactLine renders one line: a match line as `> L120: ...`, a context line as `  L121: ...`.
// Line numbers are 1-based, the same coordinate as read_artifact's start_line (both come from WalkBody).
func renderSearchArtifactLine(ln searchArtifactLine, maxRunes int) string {
	prefix := "  "
	if ln.match {
		prefix = "> "
	}
	return fmt.Sprintf("%sL%d: %s\n", prefix, ln.lineNo, truncateSearchArtifactText(ln.text, maxRunes))
}

// truncateSearchArtifactText cuts a line to maxRunes runes (never splitting multi-byte characters) and
// notes the original rune count so the model can read that line closely with read_artifact.
func truncateSearchArtifactText(text string, maxRunes int) string {
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	return string(runes[:maxRunes]) + fmt.Sprintf(" ... [line truncated, %d runes total]", len(runes))
}

// searchArtifactErrorText is the shared error format: explanation + self-correction hint.
func searchArtifactErrorText(msg string) string {
	return msg + "\n请检查参数后重试：query 是非空字面量字符串；id 取自委派结果头部或 list_notes 的 artifact ids。"
}
