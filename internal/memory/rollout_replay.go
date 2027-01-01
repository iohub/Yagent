package memory

// rollout_replay.go — rebuilds a rollout into a message sequence that can be fed straight back to the model.
//
// Why not reuse ReadRolloutMemory: that one serves TUI display and Director memory; it drops system
// messages, compresses Reasoning into an optional summary, truncates tool output to 20000 runes, caps at
// 2000 entries, and marks all messages IsSubAgent when opts.SubAgent is set — which is exactly what the planner filters out
// when building LLM messages. The replay criterion is "the model sees the same world as before the pause";
// any of the above breaks that criterion, and breaks it silently.
//
// So this is an independent read side: restore llm.Message one by one, keep Reasoning and full tool output,
// and write anything that could not be fully restored into Degraded — the resume side and the UI both read it; never degrade silently.
//
// The message restoration rules are dual to the write rules of LLMMessageToResponseItems (change one, change the other;
// pinned by the round-trip cases in rollout_replay_test.go):
//   - message(role=system|user)          -> same-role message
//   - reasoning                          -> attached to the next assistant message's Reasoning
//   - function_call right after message(role=assistant) -> merged into the same assistant message
//   - function_call_output               -> role=tool (Output is the {"output":...} envelope)
//   - compacted                          -> drop all earlier messages, keep only the summary (exactly what the model saw then)

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"yagent/internal/llm"
)

// ErrReplayTooLarge means the rebuilt context exceeds the token budget given by the caller.
// This is not a read failure: replaying would immediately trigger compaction and lose its purpose —
// the caller degrades to a handoff report on it (docs/pause-resume-design.md §6.4 criterion 4).
var ErrReplayTooLarge = errors.New("rollout replay: rebuilt context exceeds token budget")

// ReplayThinkLinkEntry is memory's own T&P entry shape.
// Not thinklink.Entry: that would make memory depend back on internal/thinklink;
// agents does one mechanical conversion instead, keeping the dependency graph unchanged.
type ReplayThinkLinkEntry struct {
	Kind    string // thinklink Kind string (user_input / thought_plan)
	Content string
	Step    int
}

// openCall is a call that was issued but whose result has not arrived yet.
type openCall struct {
	id   string
	name string
	args string
}

// Replay is the rebuilt result of one rollout.
type Replay struct {
	Messages        []llm.Message
	Step            int // replay start point (number of completed steps)
	Materialized    []string
	ThinkLink       []ReplayThinkLinkEntry
	Digest          string
	Checkpoint      *AgentCheckpoint // nil when absent from the file (crash / legacy file)
	DelegationID    string
	ParentSessionID string
	AgentName       string
	Model           string
	// Dangling holds calls that started but never got a result, in file order. The resume side uses it for two
	// answers: which delegation the Director file stopped at, and whether the child Agent's last step finished.
	Dangling  []DanglingToolCall
	EstTokens int
	Degraded  []string

	danglingArgs map[string]string
}

// ReplayOptions are the limits for rebuilding; the zero value means unlimited.
type ReplayOptions struct {
	MaxMessages    int
	TokenBudget    int
	EstimateTokens func(string) int
}

// DanglingCallArgs returns the original arguments JSON of a dangling call (empty when not found).
// Replaying a delegation must reuse its args verbatim — regenerating them is a different task,
// which is exactly the doorway to "looks resumed, actually doing something else".
func (r *Replay) DanglingCallArgs(callID string) string {
	if r == nil || r.danglingArgs == nil {
		return ""
	}
	return r.danglingArgs[callID]
}

// LastDangling returns the last dangling call; ok=false when none.
// In the Director file it is the answer to "which delegation it stopped at".
func (r *Replay) LastDangling() (DanglingToolCall, bool) {
	if len(r.Dangling) == 0 {
		return DanglingToolCall{}, false
	}
	return r.Dangling[len(r.Dangling)-1], true
}

// noteDegraded records one "could not fully restore" fact.
func (r *Replay) noteDegraded(what string) {
	r.Degraded = append(r.Degraded, what)
}

// CheckpointKind returns how this session stopped; empty when there is no checkpoint (the caller must treat
// "empty" as "unknown", not as "ended normally").
func (r *Replay) CheckpointKind() string {
	if r == nil || r.Checkpoint == nil {
		return ""
	}
	return r.Checkpoint.StopKind
}

// CheckpointWorkspace returns the workspace facts in the checkpoint; nil when there is no checkpoint.
func (r *Replay) CheckpointWorkspace() *WorkspaceState {
	if r == nil || r.Checkpoint == nil {
		return nil
	}
	ws := r.Checkpoint.Workspace
	return &ws
}

// ReadRolloutForReplay rebuilds one rollout.
//
// When over budget it returns BOTH the rebuilt Replay and ErrReplayTooLarge: the caller needs the same
// facts to build the degraded report; returning only error would mean reading the file again (and it may change meanwhile).
func ReadRolloutForReplay(path string, opts ReplayOptions) (*Replay, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("rollout replay: open %s: %w", path, err)
	}
	defer f.Close()

	r := &Replay{danglingArgs: map[string]string{}}
	scanner := bufio.NewScanner(f)
	// Same line buffer tier as ReadRolloutMemory: one tool output is one line, and a multi-hundred-KB screenshot or
	// long diff exceeds bufio's default 64KB, showing up as a fake "this rollout is unreadable" corruption.
	scanner.Buffer(make([]byte, 1024*1024), 16*1024*1024)

	var pendingReasoning string
	var open []openCall
	// callNames: call_id -> tool name. function_call_output carries no name, so it can only come from
	// the paired function_call (see applyResponseItem).
	callNames := map[string]string{}

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		var env rawEnvelope
		if err := json.Unmarshal(line, &env); err != nil {
			r.noteDegraded("unparsable line skipped")
			continue
		}

		switch env.Type {
		case "session_meta":
			var meta SessionMeta
			if err := json.Unmarshal(env.Payload, &meta); err == nil {
				r.DelegationID = meta.DelegationID
				r.ParentSessionID = meta.ParentSessionID
			}
		case "turn_context":
			var tc TurnContext
			if err := json.Unmarshal(env.Payload, &tc); err == nil && tc.Model != "" {
				r.Model = tc.Model
			}
		case "response_item":
			var item ResponseItem
			if err := json.Unmarshal(env.Payload, &item); err != nil {
				r.noteDegraded("unparsable response_item skipped")
				continue
			}
			r.applyResponseItem(&pendingReasoning, &open, callNames, item)
		case "event_msg":
			var ev EventMsg
			if err := json.Unmarshal(env.Payload, &ev); err == nil && ev.Type == "thinklink_entry" {
				r.ThinkLink = append(r.ThinkLink, ReplayThinkLinkEntry{
					Kind: ev.Kind, Content: ev.Text, Step: ev.StepNumber,
				})
			}
		case "compacted":
			var cp CompactedPayload
			if err := json.Unmarshal(env.Payload, &cp); err == nil {
				kept := make([]llm.Message, 0, 2)
				if len(r.Messages) > 0 && r.Messages[0].Role == llm.RoleSystem {
					kept = append(kept, r.Messages[0])
				}
				kept = append(kept, llm.Message{Role: llm.RoleUser, Content: cp.Summary})
				r.Messages = kept
				r.clearOpenCalls(&open)
				pendingReasoning = ""
				r.noteDegraded("history rebuilt from a compacted record; exact pre-stop messages are not reconstructible")
			}
		case RecordAgentCheckpoint:
			var cp AgentCheckpoint
			if err := json.Unmarshal(env.Payload, &cp); err == nil {
				// The last one wins: a session can pause and resume multiple rounds, each writing one.
				c := cp
				r.Checkpoint = &c
			}
		}

		if opts.MaxMessages > 0 && len(r.Messages) >= opts.MaxMessages {
			r.noteDegraded(fmt.Sprintf("message cap %d reached", opts.MaxMessages))
			break
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("rollout replay: scan %s: %w", path, err)
	}

	for _, oc := range open {
		r.Dangling = append(r.Dangling, DanglingToolCall{ID: oc.id, Name: oc.name})
		r.danglingArgs[oc.id] = oc.args
	}

	if r.AgentName == "" {
		stem := strings.TrimSuffix(filepath.Base(path), rolloutFileExt)
		_, r.AgentName = parseRolloutFilename(stem)
	}

	r.Digest = DigestMessages(r.Messages)
	r.Materialized = materializedFrom(r.Messages)

	if r.Checkpoint == nil {
		r.Step = derivedStepFromMessages(r.Messages)
		r.noteDegraded("checkpoint missing (crash or pre-checkpoint rollout): step derived from message count")
	} else {
		r.Step = r.Checkpoint.Step
	}

	if opts.TokenBudget > 0 && opts.EstimateTokens != nil {
		total := 0
		for _, m := range r.Messages {
			total += opts.EstimateTokens(m.Content) + opts.EstimateTokens(m.Reasoning)
		}
		r.EstTokens = total
		if total > opts.TokenBudget {
			return r, fmt.Errorf("%w: %d tokens over budget %d", ErrReplayTooLarge, total, opts.TokenBudget)
		}
	}
	return r, nil
}

// applyResponseItem folds one response_item into the message sequence being rebuilt.
func (r *Replay) applyResponseItem(pendingReasoning *string, open *[]openCall, callNames map[string]string, item ResponseItem) {
	switch item.Type {
	case "reasoning":
		*pendingReasoning = rolloutExtractText(item.Summary, "summary_text")

	case "message":
		content := rolloutExtractText(item.Content, textTypeForRole(item.Role))
		switch item.Role {
		case "assistant":
			r.Messages = append(r.Messages, llm.Message{
				Role:      llm.RoleAssistant,
				Content:   content,
				Reasoning: *pendingReasoning,
			})
			*pendingReasoning = ""
		case "system":
			r.Messages = append(r.Messages, llm.Message{Role: llm.RoleSystem, Content: content})
		case "user":
			r.Messages = append(r.Messages, llm.Message{Role: llm.RoleUser, Content: content})
		default:
			r.Messages = append(r.Messages, llm.Message{Role: llm.Role(item.Role), Content: content})
		}

	case "function_call":
		idx := len(r.Messages) - 1
		// Only merge when the previous message is an assistant and it has no output yet; otherwise this is a
		// new assistant turn (when the file is truncated or the write order deviates, better to add one —
		// dropping the call would erase a tool call from the model's world).
		if idx < 0 || r.Messages[idx].Role != llm.RoleAssistant || r.toolOutputArrived(idx) {
			r.Messages = append(r.Messages, llm.Message{Role: llm.RoleAssistant})
			idx = len(r.Messages) - 1
			r.noteDegraded("function_call without a preceding assistant message")
		}
		r.Messages[idx].ToolCalls = append(r.Messages[idx].ToolCalls, llm.ToolCall{
			ID:       item.CallID,
			Type:     "function",
			Function: llm.FunctionCall{Name: item.Name, Arguments: item.Arguments},
		})
		*open = append(*open, openCall{id: item.CallID, name: item.Name, args: item.Arguments})
		if item.Name != "" {
			callNames[item.CallID] = item.Name
		}

	case "function_call_output":
		*open = removeOpenCall(*open, item.CallID)
		text, ok := unwrapToolOutput(item.Output)
		if !ok {
			text = item.Output
			r.noteDegraded("tool output envelope unparsable for call " + item.CallID)
		}
		// function_call_output does not carry the tool name on disk (the writer has only call_id + output envelope),
		// so the name comes from the paired function_call. Without that, "which tool produced this" in reports
		// and compaction would be empty — another silent loss of "it runs but the information is gone".
		name := item.Name
		if name == "" {
			name = callNames[item.CallID]
		}
		r.Messages = append(r.Messages, llm.Message{
			Role:       llm.RoleTool,
			Content:    text,
			ToolCallID: item.CallID,
			ToolName:   name,
		})
	}
}

// toolOutputArrived reports whether a tool output has appeared after index idx — if so that
// assistant turn is closed and later function_calls belong to a new message.
func (r *Replay) toolOutputArrived(idx int) bool {
	// Messages only has the four roles message/user/assistant/tool, so if the message right after an assistant is
	// another assistant, the former is closed (tool output would be inserted in between with role tool).
	// A simple reliable criterion: idx has ToolCalls and the next one is not tool => closed.
	if idx+1 >= len(r.Messages) {
		return false
	}
	return len(r.Messages[idx].ToolCalls) > 0 && r.Messages[idx+1].Role != llm.RoleTool
}

// clearOpenCalls clears in-flight calls after compaction: compaction rewrites the message history and
// those calls no longer exist; keeping them would fake a "stopped at some tool" dangling state.
func (r *Replay) clearOpenCalls(open *[]openCall) { *open = nil }

func removeOpenCall(open []openCall, id string) []openCall {
	out := open[:0]
	for _, oc := range open {
		if oc.id != id {
			out = append(out, oc)
		}
	}
	return out
}

func textTypeForRole(role string) string {
	if role == "assistant" {
		return "output_text"
	}
	return "input_text"
}

// unwrapToolOutput unwraps the function_call_output envelope (LLMMessageToResponseItems
// wraps {"output":...,"metadata":...} around it).
func unwrapToolOutput(raw string) (string, bool) {
	if raw == "" {
		return "", true
	}
	var obj struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return "", false
	}
	return obj.Output, true
}

// materializedFrom derives which cold tools have been fetched (§5.3: derivable state, not in the checkpoint).
// The criterion is a load_tool call AND its output is not an error — a tool only called but never
// successfully fetched is still deferred in the catalog, so after resume the model cannot see its schema and replay must not assume it.
func materializedFrom(msgs []llm.Message) []string {
	var names []string
	seen := map[string]bool{}
	outputs := map[string]string{}
	for _, m := range msgs {
		if m.Role == llm.RoleTool {
			outputs[m.ToolCallID] = m.Content
		}
	}
	for _, m := range msgs {
		for _, tc := range m.ToolCalls {
			if tc.Function.Name != "load_tool" {
				continue
			}
			out, ok := outputs[tc.ID]
			if !ok || strings.HasPrefix(out, "Error:") {
				continue
			}
			for _, name := range loadToolNames(tc.Function.Arguments) {
				if !seen[name] {
					seen[name] = true
					names = append(names, name)
				}
			}
		}
	}
	return names
}

// loadToolNames takes the names array from load_tool arguments. Returns nil on parse failure —
// missing one cold tool just makes the model load it again, while guessing a name could enable a tool that was not enabled.
func loadToolNames(argsJSON string) []string {
	if strings.TrimSpace(argsJSON) == "" {
		return nil
	}
	var args struct {
		Names []string `json:"names"`
		Name  string   `json:"name"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return nil
	}
	if len(args.Names) > 0 {
		return args.Names
	}
	if args.Name != "" {
		return []string{args.Name}
	}
	return nil
}

// derivedStepFromMessages derives the step from the assistant message count when there is no checkpoint (crash or legacy file).
// This is a lower bound: one assistant turn may only have issued tool calls without counting a step, or a step may issue several.
// Using it as the start point replays one step at worst and never skips a step.
func derivedStepFromMessages(msgs []llm.Message) int {
	n := 0
	for _, m := range msgs {
		if m.Role == llm.RoleAssistant {
			n++
		}
	}
	return n
}
