// session.go - ACP session state and the "bus event -> session/update" mapping.
//
// Aside from ai_chunk (stateful: it buffers <thought> blocks across chunks, see thought_markdown.go)
// the mapping is pure (eventToUpdate / toolKind / blocksToText / permissionOptions ...):
// they are the single source of truth for what a yagent event looks like in the IDE, extracted so
// table-driven tests can pin them (session_test.go / permission_test.go) without running a full agent turn.
package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"unicode/utf8"

	acpsdk "github.com/coder/acp-go-sdk"

	"yagent/internal/memory"
	"yagent/internal/messaging"
)

// directorAgentName is the agent name the Director main loop uses when publishing ai_chunk / thinking / ai_response.
// Source: internal/agents/director/planner_llm.go (payload["agent"] and Source for thinking / ai_response
// are both "director") and planner_steer_interrupt.go (the same for ai_chunk).
// Sub-Agent streams ("Coding" / "Repo" ...) have no place in ACP and are dropped: the wrong direction
// would be "someone else's words showing up in the IDE", so the check accepts exactly one constant.
const directorAgentName = "director"

// maxToolResultBytes is the truncation limit for tool_call_result into ACP (about 4KB, never splitting a multi-byte character).
// Rendering the full text is more expensive on the IDE side than in the TUI, and a summary shows enough of "what did this tool return".
const maxToolResultBytes = 4096

// Session is one ACP session. id / cwd / mem are fixed at NewSession; cancel / streamed / filter
// belong to the current turn (resetTurn clears them each turn): cancel cancels the running turn's task ctx
// (Agent.Cancel calls it), streamed records whether this turn already streamed agent_message_chunk (the
// finalizer uses it to decide whether to resend the whole ai_response), and filter is the state machine
// that renders streaming <thought> blocks as markdown (tags span chunk boundaries, so state must persist).
//
// By contrast the plan* fields are session-level: a plan evolves across steps and turns, and resetTurn
// deliberately does not reset them (see the comment in resetTurn).
//
// filter, like streamed, is touched by two goroutines (HandleEvent on the dispatcher consumer goroutine,
// FlushThoughts on the Prompt goroutine), so both always run under mu; plan state is also mu-only.
type Session struct {
	id    acpsdk.SessionId
	cwd   string
	mem   *memory.ConversationMemory
	agent *Agent

	mu       sync.Mutex
	cancel   context.CancelFunc
	streamed bool
	filter   thoughtStreamFilter

	// Plan state: session-level, evolving across steps and turns, deliberately not cleared by resetTurn.
	//
	// planCapable: whether the client declared clientCapabilities.plan in Initialize (non-nil means
	// the UNSTABLE plan_update / plan_removed variants are supported). When false it falls back to the
	// stable plan variant (see plan.go).
	planCapable bool
	// planID: the fixed plan identifier for this session; the same id is replaced wholesale repeatedly (see sessionPlanID in plan.go).
	planID string
	// planSent: whether this session has already sent a non-empty plan to the client - a precondition for plan_removed.
	planSent bool
	// planDigest: a digest of the last sent entries, used to skip an unchanged plan: the Director
	// resends the same <thought> block on every step.
	planDigest string
}

func newSession(id acpsdk.SessionId, cwd string, a *Agent) *Session {
	return &Session{
		id:          id,
		cwd:         cwd,
		mem:         memory.NewConversationMemory(300),
		agent:       a,
		planCapable: a.clientPlanCapable(), // the current value negotiated by Initialize (the protocol does not guarantee it arrives first)
		planID:      sessionPlanID,
	}
}

// setPlanCapable updates this session's plan capability. The Agent propagates it once Initialize has
// negotiated: the protocol does not require Initialize to precede session/new, so a late capability is applied to existing sessions.
func (s *Session) setPlanCapable(v bool) {
	s.mu.Lock()
	s.planCapable = v
	s.mu.Unlock()
}

// ID / Cwd are the session coordinates readable by Runner implementations (including external packages).
func (s *Session) ID() acpsdk.SessionId { return s.id }
func (s *Session) Cwd() string          { return s.cwd }

func (s *Session) setCancel(cancel context.CancelFunc) {
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()
}

// cancelTurn cancels only the running turn; with nothing running it is a no-op (Agent.Cancel may also arrive while waiting for the lock).
func (s *Session) cancelTurn() {
	s.mu.Lock()
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Session) resetTurn() {
	s.mu.Lock()
	s.streamed = false
	s.filter.Reset() // Half-written tags or buffered blocks from the previous turn must not pollute the new one.
	// The plan state (planCapable / planID / planSent / planDigest) is deliberately NOT reset here:
	// a task evolves across steps and turns (the Director keeps pushing the same plan when the user follows up),
	// and clearing it each turn would resend the same plan as a new one (a flicker in the IDE), while the
	// plan_removed precondition would also break. planID is one per session anyway - the id only changes at newSession.
	s.mu.Unlock()
}

func (s *Session) markStreamed() {
	s.mu.Lock()
	s.streamed = true
	s.mu.Unlock()
}

func (s *Session) streamedThisTurn() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.streamed
}

// Consume lets a Session be used directly as a dispatcher's (legacy) consumer.
func (s *Session) Consume(evt *messaging.MessageEvent) error {
	s.HandleEvent(evt)
	return nil
}

// HandleEvent maps one bus event to 0..N ACP session updates and publishes them.
// It runs on the dispatcher's consumer goroutine: it must not block or re-enter the dispatcher (Publish would deadlock).
//
// ai_chunk does not go through eventToUpdate: it is a stateful stream (<thought> blocks span chunk
// boundaries) and must be fed to thoughtStreamFilter first (see thought_markdown.go), so it is branched separately.
//
// thinklink_entry likewise is not a pure function: plan deduplication and the plan_removed decision depend
// on session-level state (what was sent, which variant the client supports); the entry point is handleThinklinkEntry (see plan.go).
func (s *Session) HandleEvent(evt *messaging.MessageEvent) {
	if evt != nil && string(evt.Type) == "ai_chunk" {
		s.handleChunk(evt)
		return
	}
	if evt != nil && string(evt.Type) == "thinklink_entry" {
		s.handleThinklinkEntry(evt)
		return
	}
	update, ok, marksStreamed := eventToUpdate(evt, s.streamedThisTurn())
	if !ok {
		return
	}
	if marksStreamed {
		s.markStreamed()
	}
	if err := s.agent.sessionUpdate(s, update); err != nil {
		slog.Warn("acp: session/update 发送失败", "session", string(s.id), "error", err)
	}
}

// handleChunk is the entry point for the director's streamed body. Sub-Agent chunks are always dropped (ACP has no
// place for them - the wrong direction would put someone else's words in the IDE), and empty chunks are dropped too
// (an empty chunk sets streamed, and then the non-streaming engine's only body could never be filled in): the check is kept as-is.
//
// The body is fed to the filter and emitted segment by segment: text outside a block streams out at once, a <thought> block is rendered as markdown when it closes.
func (s *Session) handleChunk(evt *messaging.MessageEvent) {
	content, agent, _ := contentAndAgent(evt.Content)
	if agent != directorAgentName || content == "" {
		return
	}
	s.mu.Lock()
	segs := s.filter.Feed(content)
	s.mu.Unlock()
	s.sendMessageSegments(segs)
}

// FlushThoughts flushes what is left in the streaming filter: when the model omits </thought> the block body
// stays in the buffer, and without a flush the whole thinking segment of this turn is lost. Called from Prompt at the end (after runner.Run returns).
func (s *Session) FlushThoughts() {
	s.mu.Lock()
	segs := s.filter.Flush()
	s.mu.Unlock()
	s.sendMessageSegments(segs)
}

// sendMessageSegments emits agent_message_chunk segment by segment (no IO under the lock: Feed/Flush release it as soon as they have the segment).
// The streamed flag is set only if at least one segment was really sent - setting it when everything is buffered (block not closed) would swallow the final resend.
func (s *Session) sendMessageSegments(segs []string) {
	sent := false
	for _, seg := range segs {
		if seg == "" {
			continue
		}
		if err := s.agent.sessionUpdate(s, acpsdk.UpdateAgentMessageText(seg)); err != nil {
			slog.Warn("acp: session/update 发送失败", "session", string(s.id), "error", err)
			continue
		}
		sent = true
	}
	if sent {
		s.markStreamed()
	}
}

// eventToUpdate is pure: one bus event -> one ACP session update.
//
// - ok=false: this event should not be forwarded (sub-Agent streams, unrelated types, missing key fields, empty body).
// - marksStreamed=true: this update is an agent body (this turn has already streamed, so the full text is not resent at the end).
//
// ai_chunk is not here: it has to buffer <thought> blocks across chunks, which is stateful; see handleChunk and
// thoughtStreamFilter in HandleEvent. Keeping this function pure is what allows session_test.go to pin the mapping with a table.
//
// An empty body is deliberately dropped instead of sending an empty chunk: an empty chunk would set streamed, and then
// the only body of a non-streaming engine turn could never be filled in.
func eventToUpdate(evt *messaging.MessageEvent, streamed bool) (update acpsdk.SessionUpdate, ok bool, marksStreamed bool) {
	if evt == nil {
		return acpsdk.SessionUpdate{}, false, false
	}
	switch string(evt.Type) {
	case "thinking":
		content, agent, _ := contentAndAgent(evt.Content)
		if agent != directorAgentName || content == "" {
			return acpsdk.SessionUpdate{}, false, false
		}
		return acpsdk.UpdateAgentThoughtText(content), true, false

	case "tool_call_start":
		m := contentMap(evt.Content)
		id := stringField(m, "tool_call_id")
		if id == "" {
			return acpsdk.SessionUpdate{}, false, false
		}
		name := stringField(m, "tool_name")
		title := name
		if title == "" {
			title = "tool"
		}
		opts := []acpsdk.ToolCallStartOpt{
			acpsdk.WithStartKind(toolKind(name)),
			acpsdk.WithStartStatus(acpsdk.ToolCallStatusInProgress),
		}
		if name != "" {
			opts = append(opts, acpsdk.WithStartName(name))
		}
		if args := stringField(m, "arguments"); args != "" {
			opts = append(opts, acpsdk.WithStartRawInput(rawJSONOrString(args)))
		}
		return acpsdk.StartToolCall(acpsdk.ToolCallId(id), title, opts...), true, false

	case "tool_call_result":
		m := contentMap(evt.Content)
		id := stringField(m, "tool_call_id")
		if id == "" {
			return acpsdk.SessionUpdate{}, false, false
		}
		text := truncateBytes(stringField(m, "result"), maxToolResultBytes)
		return acpsdk.UpdateToolCall(acpsdk.ToolCallId(id),
			acpsdk.WithUpdateStatus(acpsdk.ToolCallStatusCompleted),
			acpsdk.WithUpdateContent([]acpsdk.ToolCallContent{
				acpsdk.ToolContent(acpsdk.TextBlock(text)),
			}),
		), true, false

	case "ai_response":
		// This line is added only when "this turn has not streamed a body yet": a streaming engine's ai_chunk has already
		// sent the full text, and sending ai_response again shows the answer twice in the IDE. Receipts whose Source is not the director are not sent.
		if streamed || evt.Source != directorAgentName {
			return acpsdk.SessionUpdate{}, false, false
		}
		text, _ := evt.Content.(string)
		if text == "" {
			return acpsdk.SessionUpdate{}, false, false
		}
		// The non-streaming full text may also carry <thought> blocks: render them as markdown before sending, otherwise the IDE
		// shows bare tags. When only empty blocks are present formatted is empty, so it is dropped as an empty body (same reason as above).
		formatted := FormatThoughtsInText(text)
		if formatted == "" {
			return acpsdk.SessionUpdate{}, false, false
		}
		return acpsdk.UpdateAgentMessageText(formatted), true, true
	}
	return acpsdk.SessionUpdate{}, false, false
}

// toolKindByName is the tool_name -> ACP ToolKind table (every value is what the IDE uses to pick an icon / UI).
// Names outside the table are always other; the only prefix rule is browser_* -> fetch.
var toolKindByName = map[string]acpsdk.ToolKind{
	// File reading
	"read_file":      acpsdk.ToolKindRead,
	"list_dir":       acpsdk.ToolKindRead,
	"print_dir_tree": acpsdk.ToolKindRead,
	// Search and knowledge queries
	"search_by_regex":      acpsdk.ToolKindSearch,
	"semantic_search":      acpsdk.ToolKindSearch,
	"query_code_skeleton":  acpsdk.ToolKindSearch,
	"query_code_snippet":   acpsdk.ToolKindSearch,
	"find_function_callee": acpsdk.ToolKindSearch,
	"find_function_caller": acpsdk.ToolKindSearch,
	"query_call_graph":     acpsdk.ToolKindSearch,
	"list_notes":           acpsdk.ToolKindSearch,
	"read_note":            acpsdk.ToolKindSearch,
	"read_artifact":        acpsdk.ToolKindSearch,
	"read_blueprint":       acpsdk.ToolKindSearch,
	"load_tool":            acpsdk.ToolKindSearch,
	// Writing
	"create_file":            acpsdk.ToolKindEdit,
	"search_replace_in_file": acpsdk.ToolKindEdit,
	"delete_file":            acpsdk.ToolKindDelete,
	"rename_file":            acpsdk.ToolKindMove,
	// Commands
	"run_bash": acpsdk.ToolKindExecute,
	// Thinking tools
	"thinking":     acpsdk.ToolKindThink,
	"micro_agent":  acpsdk.ToolKindThink,
	"deepthinking": acpsdk.ToolKindThink,
	"design":       acpsdk.ToolKindThink,
}

func toolKind(name string) acpsdk.ToolKind {
	if k, ok := toolKindByName[name]; ok {
		return k
	}
	if strings.HasPrefix(name, "browser_") {
		return acpsdk.ToolKindFetch
	}
	return acpsdk.ToolKindOther
}

// blocksToText joins the ACP prompt content blocks into one user message.
//
// text is used verbatim; a resource's text body gets a "filename (uri)" header line; resource_link only mentions uri/name;
// image / audio are ignored - Initialize deliberately does not advertise those capabilities (there is no
// multimodal channel inside), and base64 should not enter the context even if a client sends it.
func blocksToText(blocks []acpsdk.ContentBlock) string {
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		switch {
		case b.Text != nil:
			if b.Text.Text != "" {
				parts = append(parts, b.Text.Text)
			}
		case b.Resource != nil:
			trc := b.Resource.Resource.TextResourceContents
			if trc == nil {
				continue // binary blob: no readable text body
			}
			parts = append(parts, fmt.Sprintf("[%s]\n%s", resourceLabel(trc.Uri), trc.Text))
		case b.ResourceLink != nil:
			name, uri := b.ResourceLink.Name, b.ResourceLink.Uri
			switch {
			case name != "" && uri != "":
				parts = append(parts, fmt.Sprintf("[%s](%s)", name, uri))
			case uri != "":
				parts = append(parts, uri)
			case name != "":
				parts = append(parts, name)
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

// resourceLabel is the "filename" in the embedded-resource header line: the last segment of the uri, or the whole uri when that fails.
func resourceLabel(uri string) string {
	if uri == "" {
		return "resource"
	}
	if i := strings.LastIndex(uri, "/"); i >= 0 && i+1 < len(uri) {
		return uri[i+1:]
	}
	return uri
}

// contentAndAgent reads the ai_chunk / thinking payload: both are map{content, agent}
// (thinking also has model, which is not needed here).
func contentAndAgent(v interface{}) (content, agent string, ok bool) {
	m := contentMap(v)
	if m == nil {
		return "", "", false
	}
	return stringField(m, "content"), stringField(m, "agent"), true
}

func contentMap(v interface{}) map[string]interface{} {
	switch m := v.(type) {
	case map[string]interface{}:
		return m
	case map[string]string:
		out := make(map[string]interface{}, len(m))
		for k, val := range m {
			out[k] = val
		}
		return out
	default:
		return nil
	}
}

func stringField(m map[string]interface{}, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

// rawJSONOrString keeps rawInput in the shape "the arguments the model gave are a JSON object": valid JSON goes in
// unchanged (json.RawMessage skips json.Marshal string escaping), otherwise it degrades to a string, so the arguments are never lost.
func rawJSONOrString(args string) interface{} {
	trimmed := strings.TrimSpace(args)
	if trimmed == "" {
		return nil
	}
	if json.Valid([]byte(trimmed)) {
		return json.RawMessage(trimmed)
	}
	return args
}

// truncateBytes cuts s to at most max bytes without splitting a multi-byte character, and appends a visible note when it truncates.
func truncateBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "\n… [truncated]"
}
