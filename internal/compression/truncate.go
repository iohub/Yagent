package compression

import (
	"fmt"

	"yagent/internal/llm"
	"yagent/internal/tokenutil"
)

// TruncateToTokenBudget cuts text content to at most keepTokens tokens.
// Strategy: a coarse estimate first (keepTokens*4 characters), then binary-search / step down to fit the token budget exactly.
// Guaranteed not to panic: every length computation is bounds-checked.
func TruncateToTokenBudget(content string, keepTokens int) string {
	if keepTokens <= 0 {
		return "[truncated: 内容已截断]"
	}
	// Estimated target character count: a coarse cut at keepTokens*4 characters as the upper bound
	candidateLen := keepTokens * 4
	if len(content) <= candidateLen {
		// the content is not that big; just estimate whether it really exceeds the budget
		if tokenutil.EstimateTokens(content) <= keepTokens {
			return content
		}
	} else {
		content = content[:candidateLen]
	}
	// binary search for the longest prefix whose token count is <= keepTokens
	lo, hi := 0, len(content)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if tokenutil.EstimateTokens(content[:mid]) <= keepTokens {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	// fallback: lo may be 0 (not even one token fits), in which case keep a few characters and mark it
	if lo == 0 {
		if len(content) > 0 {
			return content[:min(10, len(content))] + "\n\n[truncated: 内容已截断，原始约 1 tokens, 保留 " + fmt.Sprintf("%d", keepTokens) + " tokens]"
		}
		return content
	}
	return content[:lo]
}

// msgTokens estimates the tokens of one message: the content + reasoning that gets fed back to the provider +
// the assistant's tool-call arguments. Per-message and whole-list share this one measure (EstimateMessagesTokens
// is just its sum), and incremental accounting after truncation relies on it too.
func msgTokens(msg *llm.Message) int {
	total := tokenutil.EstimateTokens(msg.Content)
	total += tokenutil.EstimateTokens(msg.Reasoning)
	if msg.Role == llm.RoleAssistant {
		for _, tc := range msg.ToolCalls {
			total += tokenutil.EstimateTokens(tc.Function.Arguments)
		}
	}
	return total
}

// truncationNote is the fixed truncation marker text: the model needs it to know the body was cut,
// not that "this is all the file has". Production and the test baseline share this one copy, so a copy change cannot make the equivalence test fail spuriously.
func truncationNote(originalTokens, keepTokens int) string {
	return fmt.Sprintf("\n\n[truncated: 内容已截断，原始 %d tokens, 保留 %d tokens]", originalTokens, keepTokens)
}

// Prefix is "the part the provider already counted for us": Tokens comes from the previous response's
// Usage.TotalInputTokens (normalized across providers — OpenAI's prompt_tokens already includes cache,
// Anthropic's input_tokens does not), and Len is how many messages that number covers.
//
// Using it instead of a full local estimate has two reasons: the local estimate never counts tool declarations
// (each agent really sends 1.8k–5k tokens per step), and it would scan the whole list with tiktoken twice per step.
type Prefix struct {
	Tokens int64 // 0 = no usable measurement
	Len    int   // that measurement covers the first Len messages
	// LastInput is the TotalInputTokens reported by the provider's most recent successful response. It differs from Tokens in lifetime:
	// even when a later step's gateway reports no usage (Tokens/Len zeroed, falling back to the local estimate) or the
	// message list shrinks so usable becomes false, LastInput is not cleared — it is reset only by an explicit Prefix{} after compaction rewrote the list.
	// It acts as a floor for the decision: the local estimate (especially when tiktoken degrades to len/4) systematically underestimates,
	// so with it, "the provider already reported over-threshold" cannot be let through by a low local estimate.
	LastInput int64
}

// usable reports whether this incremental measurement still applies to the current message list (it only affects how Total is computed;
// the decision also applies Effective's LastInput floor — both use this one condition so they cannot drift apart).
func (p Prefix) usable(messages []llm.Message) bool {
	return p.Tokens > 0 && p.Len > 0 && p.Len <= len(messages)
}

// Total returns the prompt token count for this request: the measurement as a base + a local estimate of the messages added since.
// The "since" is the point: using only Tokens would miss this step's new tool results (one read_file can add tens
// of thousands of tokens), delaying the trigger by a step and in the extreme hitting the window.
//
// Without a usable measurement (no usage reported, no step run yet, or the list was rewritten shorter by compaction), fall back to a full
// local estimate — byte for byte the behaviour before Prefix existed.
//
// The bias is always upward (trigger earlier): the sent list is rewritten by NormalizeMessages, Director's copy also carries
// the note index, the provider's number includes tool declarations, and the tokenizers differ.
// So this number is only for the one decision "over threshold or not", never as an exact budget — stats always use the local measure.
func (p Prefix) Total(messages []llm.Message) int {
	if !p.usable(messages) {
		return EstimateMessagesTokens(messages)
	}
	return int(p.Tokens) + EstimateMessagesTokens(messages[p.Len:])
}

// Effective is the single number deciding "over threshold": the larger of the incremental Total and the provider's last measured LastInput.
// Total's own semantics are unchanged (it is still the estimate of this message list, used by stats and the TUI panel);
// the floor applies only at the decision layer — LastInput may exceed the current list (list rewritten shorter, or the step with no usage).
func (p Prefix) Effective(messages []llm.Message) int {
	total := p.Total(messages)
	if floor := int(p.LastInput); floor > total {
		return floor
	}
	return total
}

// OverThreshold is the single implementation of the trigger decision: strictly greater than (equal does not trigger).
// All four decision points in the two loops go through here; do not copy `EstimateMessagesTokens(...) > threshold`
// — a copy shows up as "the sub-agent and Director trigger at different times".
func OverThreshold(messages []llm.Message, prefix Prefix, threshold int) bool {
	return prefix.Effective(messages) > threshold
}

// Diag is a diagnostic snapshot of one compaction / measurement decision, written to the rollout for later forensics.
type Diag struct {
	PrefixTokens    int64   // provider's last measured input tokens
	EstimatedTokens int     // local estimate of the whole message list
	Bias            float64 // provider measured / local estimate; 0 when either side is <=0
}

// Diagnose takes a diagnostic snapshot of the current measurement basis.
//   - PrefixTokens: the previous step's measurement wins (Tokens), with the LastInput floor when it is unusable;
//   - EstimatedTokens: the local estimate of the whole message list;
//   - Bias: provider measured / local estimate, 0 when either is <=0 ("no comparable numbers").
//
// ⚠️ It scans the whole list with tiktoken: call it only where a decision or accounting really happens (compaction sites, token_count),
// not unconditionally at the top of every step's loop. When the estimate is already at hand (e.g. *_stats.OriginalTokens), use DiagFor.
func Diagnose(p Prefix, messages []llm.Message) Diag {
	return DiagFor(p, EstimateMessagesTokens(messages))
}

// DiagFor means the same as Diagnose but takes the already computed local estimate directly —
// the three compaction tiers each hold OriginalTokens, so no extra full tiktoken scan is needed for the diagnostic.
func DiagFor(p Prefix, estimated int) Diag {
	prefixTokens := p.Tokens
	if prefixTokens <= 0 {
		prefixTokens = p.LastInput
	}
	d := Diag{PrefixTokens: prefixTokens, EstimatedTokens: estimated}
	if estimated > 0 && prefixTokens > 0 {
		d.Bias = float64(prefixTokens) / float64(estimated)
	}
	return d
}

// Refresh advances the measurement basis from one call's result; both loops (and their retry paths) share this one rule:
//
//   - call failed → keep as is: the retry sends the same messages, and the old base only errs high (trigger earlier);
//   - succeeded but the gateway reported no usage (or 0) → the incremental measurement is invalidated (Tokens/Len zeroed, back to the
//     full local estimate), but LastInput is kept: it is the scale the provider last measured, and the floor must not vanish
//     because this one call reported no usage;
//   - succeeded with usage → sentLen becomes the new boundary, LastInput refreshed too. sentLen must be the number of outer messages sent this time, taken before appending the assistant reply and tool results.
func (p Prefix) Refresh(resp *llm.Response, callErr error, sentLen int) Prefix {
	if callErr != nil {
		return p
	}
	if resp == nil || resp.Usage == nil || resp.Usage.TotalInputTokens <= 0 {
		return Prefix{LastInput: p.LastInput}
	}
	return Prefix{Tokens: resp.Usage.TotalInputTokens, Len: sentLen, LastInput: resp.Usage.TotalInputTokens}
}

// EstimateMessagesTokens walks the message list and accumulates each message's token estimate.
// For assistant messages it also counts ToolCalls[].Function.Arguments, not just Content.
// Reasoning is counted too: thinking/reasoning_content is fed back to the provider verbatim, and missing it would trigger compaction too late.
func EstimateMessagesTokens(messages []llm.Message) int {
	total := 0
	for i := range messages {
		total += msgTokens(&messages[i])
	}
	return total
}
