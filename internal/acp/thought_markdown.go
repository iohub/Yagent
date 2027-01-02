// thought_markdown.go - renders <thought>...</thought> blocks from model output as markdown blockquotes.
//
// Why this layer exists: the Director / Coding / Browser prompts force the model to emit a structured
// `<thought>` block before a tool call (the format contract is in internal/thinklink/thoughtplan.go). The TUI
// has a dedicated thinklink panel that splits the block into fields, but ACP only has a plain text channel
// (agent_message_chunk) - forwarding it verbatim puts a pile of bare tags in the IDE. So ACP translates the tags
// into markdown at its own exit: the non-streaming full text goes through FormatThoughtsInText, streaming chunks through thoughtStreamFilter (tags span chunk boundaries).
package acp

import (
	"regexp"
	"strings"

	"yagent/internal/thinklink"
)

// thoughtBlockRe has the same semantics as thinklink's internal thoughtBlockRe (case-insensitive, multiline, non-greedy).
// That one is not exported, so a copy is kept here: the regex is one line and not worth adding an export to thinklink.
var thoughtBlockRe = regexp.MustCompile(`(?is)` +
	regexp.QuoteMeta(thinklink.ThoughtOpenTag) + `(.*?)` + regexp.QuoteMeta(thinklink.ThoughtCloseTag))

// blankRunRe collapses runs of blank lines left after a replacement (same measure as thinklink.blankRunRe).
var blankRunRe = regexp.MustCompile(`\n{3,}`)

// Lower-case form of the tag: the streaming filter searches with it case-insensitively.
var (
	thoughtOpenLower  = strings.ToLower(thinklink.ThoughtOpenTag)
	thoughtCloseLower = strings.ToLower(thinklink.ThoughtCloseTag)
)

// RenderThoughtMarkdown renders the body of a <thought> block (without the delimiters) as a markdown blockquote.
//
// When structured fields parse it emits a key/value plus checkbox list; when not a single field is recognised it
// falls back to a plain quote - however free-form the thinking, the reader must see at once that this is thinking, not the answer.
// The result has no leading or trailing blank lines; empty input returns "" (callers skip the update on that, so no empty chunk sets streamed).
func RenderThoughtMarkdown(inner string) string {
	trimmed := strings.TrimSpace(inner)
	if trimmed == "" {
		return ""
	}
	tp := thinklink.ParseThoughtPlan(trimmed)
	if tp.Empty() {
		return quoteBlock(trimmed)
	}

	lines := []string{"> **ThinkLink**"}
	fields := make([]string, 0, 3)
	if v := strings.TrimSpace(tp.Goal); v != "" {
		fields = append(fields, "> **Goal:** "+v)
	}
	if v := strings.TrimSpace(tp.Step); v != "" {
		fields = append(fields, "> **Step:** "+v)
	}
	if v := strings.TrimSpace(tp.Reason); v != "" {
		fields = append(fields, "> **Reason:** "+v)
	}
	if len(fields) > 0 {
		lines = append(lines, ">")
		lines = append(lines, fields...)
	}
	if len(tp.Plan) > 0 {
		lines = append(lines, ">")
		for _, item := range tp.Plan {
			text := strings.TrimSpace(item.Text)
			var line string
			switch item.Status {
			case thinklink.PlanDone:
				line = "> - [x] " + text
			case thinklink.PlanCurrent:
				// An in-progress entry is marked with a bold label and an arrow: one glance tells you where the IDE is stuck.
				// Empty text is neither bolded nor given an arrow: "**** ⟵ in progress" is empty bold and the arrow points at
				// nothing, so it degrades to a normal to-do line (like PlanDone with empty text, with no trailing space).
				if text == "" {
					line = "> - [ ]"
				} else {
					line = "> - [ ] **" + text + "** ⟵ 进行中"
				}
			default:
				line = "> - [ ] " + text
			}
			lines = append(lines, strings.TrimRight(line, " "))
		}
	}
	return strings.Join(lines, "\n")
}

// quoteBlock is the fallback rendering: prefix every line with "> ", with blank lines getting just ">" - a blank
// line without ">" splits the quote block in two in markdown.
func quoteBlock(inner string) string {
	raw := strings.Split(strings.ReplaceAll(inner, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		if strings.TrimSpace(line) == "" {
			out = append(out, ">")
			continue
		}
		out = append(out, "> "+line)
	}
	return strings.Join(out, "\n")
}

// thoughtTextBlock is one block waiting to be rendered in FormatThoughtsInText: start/end cover the whole block
// including the delimiters (the end of an unclosed tail block is len(content)), inner is the body inside the tags.
type thoughtTextBlock struct {
	start, end int
	inner      string
}

// FormatThoughtsInText replaces the <thought>...</thought> blocks in the whole text, in order, with rendered
// markdown blockquotes, leaving the text outside the blocks unchanged. Non-streaming engines (the ones without ai_chunk) use it.
//
// A trailing unclosed <thought> (the model forgot </thought>) is also tolerated and rendered to the end of the
// text - the same rule as thoughtStreamFilter.Flush, otherwise the non-streaming path would emit bare tags to the IDE.
//
// With no blocks it returns the text unchanged (not even blank lines): an ordinary answer without a thought block must not be rewritten by this layer.
func FormatThoughtsInText(content string) string {
	blocks := make([]thoughtTextBlock, 0, 4)
	for _, mm := range thoughtBlockRe.FindAllStringSubmatchIndex(content, -1) {
		// mm[0]:mm[1] is the whole block including tags, mm[2]:mm[3] is the body inside them.
		blocks = append(blocks, thoughtTextBlock{start: mm[0], end: mm[1], inner: content[mm[2]:mm[3]]})
	}
	// Unclosed block: the regex pairs "open tag -> earliest close tag" non-greedily, so an unmatched open tag can only
	// appear after the last complete block. Take the first open tag after the cursor (not the last) as the block start -
	// consistent with the streaming filter's "only look for a close tag inside a block": once inside, later open tags are body text, not new blocks.
	tail := 0
	if n := len(blocks); n > 0 {
		tail = blocks[n-1].end
	}
	if i := indexFoldASCII(content[tail:], thoughtOpenLower); i >= 0 {
		open := tail + i
		blocks = append(blocks, thoughtTextBlock{
			start: open,
			end:   len(content),
			// A trailing half close tag is stripped as in the streaming Flush: both paths must render the same text the same way.
			inner: trimPartialCloseTag(content[open+len(thinklink.ThoughtOpenTag):]),
		})
	}
	if len(blocks) == 0 {
		return content
	}

	parts := make([]string, 0, len(blocks)*2+1)
	var outside strings.Builder // Text outside a block is accumulated: an empty block <thought></thought> must not split the surrounding text with blank lines.
	flushOutside := func() {
		if s := strings.Trim(outside.String(), "\n"); strings.TrimSpace(s) != "" {
			parts = append(parts, s)
		}
		outside.Reset()
	}
	cursor := 0
	for _, b := range blocks {
		outside.WriteString(content[cursor:b.start])
		if rendered := RenderThoughtMarkdown(b.inner); rendered != "" {
			flushOutside()
			parts = append(parts, rendered)
		}
		cursor = b.end
	}
	outside.WriteString(content[cursor:])
	flushOutside()
	return blankRunRe.ReplaceAllString(strings.Join(parts, "\n\n"), "\n\n")
}

// thoughtStreamFilter is the stateful filter at the streaming exit.
//
// Why: ai_chunk arrives chunk by chunk, so delimiters can be split across a boundary ("<tho" + "ught>"). Running the
// regex replacement on a single chunk only works when the tag falls entirely inside it - otherwise a half tag leaks
// to the client and the block body gets rendered in several pieces.
//
// Three rules:
// - text outside a block is emitted at once, buffering only a tail that may be a <thought> prefix
// - everything inside a block is buffered and rendered only when </thought> appears (works across chunks: rescan the buffer)
// - Flush is the fallback: if the model forgot </thought>, the buffer must still be rendered rather than lost
//
// Not concurrency-safe: Session.mu serialises it (HandleEvent runs on the dispatcher goroutine, Flush on the
// Prompt goroutine, and both can touch it).
type thoughtStreamFilter struct {
	inBlock bool
	buf     string // inside a block: the buffered body; outside: a tail that may be a <thought> prefix
	outTail string // the last two bytes of what has been emitted: decides how many newlines to add before/after a block
	// afterBlock records "a rendered block was just emitted": a blank line must precede the next text, otherwise
	// the blockquote and the text stick together in markdown (IDE renderers split paragraphs by markdown rules).
	afterBlock bool
}

// Feed consumes one piece of streamed text and returns the ordered segments that can be emitted right away.
// When the block is unclosed it returns nothing - the content stays buffered waiting for </thought> and must never leak early.
func (f *thoughtStreamFilter) Feed(chunk string) []string {
	f.buf += chunk
	var out []string
	for f.buf != "" {
		if f.inBlock {
			i := indexFoldASCII(f.buf, thoughtCloseLower)
			if i < 0 {
				break // A close tag may be split across a chunk boundary: keep buffering the whole thing
			}
			inner := f.buf[:i]
			f.buf = f.buf[i+len(thinklink.ThoughtCloseTag):]
			f.inBlock = false
			f.emitBlock(&out, inner)
			continue
		}
		if i := indexFoldASCII(f.buf, thoughtOpenLower); i >= 0 {
			text := f.buf[:i]
			f.buf = f.buf[i+len(thinklink.ThoughtOpenTag):]
			f.inBlock = true
			f.emitText(&out, text)
			continue
		}
		// No complete open tag: keep the tail that may be a prefix and emit the rest at once.
		keep := partialTagSuffixLen(f.buf, thoughtOpenLower)
		text := f.buf[:len(f.buf)-keep]
		f.buf = f.buf[len(f.buf)-keep:]
		f.emitText(&out, text)
		break
	}
	return out
}

// Flush drains what is left at end of stream: when the block is unclosed (the model forgot </thought>) it is
// tolerated and rendered as a block - first stripping a trailing half close tag (the stream broke right on
// "<thou", which is not body text); if only a half open tag prefix ("<tho") remains it is emitted as-is - a few
// extra characters are better than swallowing text the model wrote. After the flush all state is cleared.
func (f *thoughtStreamFilter) Flush() []string {
	var out []string
	inBlock, buf := f.inBlock, f.buf
	f.inBlock, f.buf = false, ""
	if inBlock {
		// A trailing partial close tag may remain: without stripping it ParseThoughtPlan would take it as a
		// continuation line appended to the last field (and quoteBlock would render it verbatim for an empty block),
		// breaking the invariant "a half tag never appears in the output".
		f.emitBlock(&out, trimPartialCloseTag(buf))
	} else if buf != "" {
		f.emitText(&out, buf)
	}
	f.Reset()
	return out
}

// Reset clears all state (called from resetTurn at the start of each turn): a half buffer from the previous turn must never pollute the next.
func (f *thoughtStreamFilter) Reset() {
	f.inBlock = false
	f.buf = ""
	f.outTail = ""
	f.afterBlock = false
}

// emitBlock renders the body of a closed (or, at Flush, unclosed) block as a quote segment, adding blank lines before it as the output requires.
// An empty block renders nothing: no empty segment, and afterBlock is not set (otherwise blank lines would appear from nowhere).
func (f *thoughtStreamFilter) emitBlock(out *[]string, inner string) {
	rendered := RenderThoughtMarkdown(inner)
	if rendered == "" {
		return
	}
	seg := f.newlinesUntilBlank() + rendered
	*out = append(*out, seg)
	f.noteEmitted(seg)
	f.afterBlock = true
}

// emitText emits a piece of text outside a block. Right after a rendered block a blank line is added first (the text's own
// leading newline folds into that blank line); otherwise it is passed through unchanged - the increments of a streamed body must not be rewritten.
func (f *thoughtStreamFilter) emitText(out *[]string, text string) {
	if text == "" {
		return
	}
	if f.afterBlock {
		text = strings.TrimLeft(text, "\n")
		if text == "" {
			return // This piece is only newlines: defer the blank line until there is real text, to avoid a trailing dangling blank line.
		}
		text = f.newlinesUntilBlank() + text
		f.afterBlock = false
	}
	*out = append(*out, text)
	f.noteEmitted(text)
}

// newlinesUntilBlank adds newlines after the emitted output until a blank line (\n\n) forms.
// Nothing emitted yet means no padding; already ending in a blank line means no padding either (so it cannot accumulate).
func (f *thoughtStreamFilter) newlinesUntilBlank() string {
	switch {
	case f.outTail == "":
		return ""
	case strings.HasSuffix(f.outTail, "\n\n"):
		return ""
	case strings.HasSuffix(f.outTail, "\n"):
		return "\n"
	default:
		return "\n\n"
	}
}

// noteEmitted remembers the last two bytes of the emitted output (enough to tell "ends in a newline / blank line").
func (f *thoughtStreamFilter) noteEmitted(seg string) {
	tail := f.outTail + seg
	if len(tail) > 2 {
		tail = tail[len(tail)-2:]
	}
	f.outTail = tail
}

// indexFoldASCII finds the byte index of tag in s (case-insensitive), returning -1 when absent.
// strings.ToLower over the whole string is not used: the lower-casing of a few non-ASCII characters changes byte
// length (e.g. 'İ'), so an index from that string would cut the original at the wrong place.
func indexFoldASCII(s, tag string) int {
	n := len(tag)
	for i := 0; i+n <= len(s); i++ {
		if strings.EqualFold(s[i:i+n], tag) {
			return i
		}
	}
	return -1
}

// partialTagSuffixLen returns how much of the end of s is a prefix of tag (case-insensitive) -
// this is what keeps a tag split by a chunk boundary in the buffer. tag must already be lower-case.
func partialTagSuffixLen(s, tag string) int {
	max := len(tag) - 1 // Whole-tag matching belongs to indexFoldASCII; this only looks for a partial one.
	if max > len(s) {
		max = len(s)
	}
	for l := max; l > 0; l-- {
		if strings.EqualFold(s[len(s)-l:], tag[:l]) {
			return l
		}
	}
	return 0
}

// trimPartialCloseTag removes a trailing half close tag ("<thou") from buf: shared by unclosed blocks (streaming Flush
// and the tail block of non-streaming FormatThoughtsInText) - a truncated tag is not body text, and if not stripped
// ParseThoughtPlan would append it to the last field as a continuation line (and quoteBlock would render it verbatim for an empty block).
// Strips in a loop: a repeated half tag ("<thou<thou") must be cleaned up too.
func trimPartialCloseTag(buf string) string {
	for {
		n := partialTagSuffixLen(buf, thoughtCloseLower)
		if n == 0 {
			return buf
		}
		buf = buf[:len(buf)-n]
	}
}
