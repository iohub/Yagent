// agent.go — ACP Agent implementation (the 12 methods of acpsdk.Agent).
//
// Only the capabilities advertised in Initialize: session creation, prompt, cancel, and prompt
// content blocks with embeddedContext. Every other method (session/load, list, delete, close,
// resume, set_mode, set_config_option, logout) is method-not-found — advertising what we cannot
// do is worse than not advertising: the client would call it per the capability table and get a failure it cannot explain.
package acp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	acpsdk "github.com/coder/acp-go-sdk"

	"yagent/internal/http"
	"yagent/internal/supervise"
)

// agentVersion is the version string Initialize reports to the client. The repo has no version
// variable: globalctx's Version/BuildTime/GitCommit are ldflags-injected and the fields do not
// exist (see the globalctx section of internal/AGENTS.md), so a static value is used here.
const agentVersion = "0.1.0"

// unknownSessionCode is the "no such session" error code (-32002 is the "resource not found"
// slot in the JSON-RPC server reserved range). data carries sessionId: with several sessions open, the message alone does not say which one.
const unknownSessionCode = -32002

var _ acpsdk.Agent = (*Agent)(nil)

// Agent implements acpsdk.Agent. It also owns the session table and the three concurrency gates.
type Agent struct {
	runner Runner

	mu       sync.Mutex
	conn     *acpsdk.AgentSideConnection
	sessions map[acpsdk.SessionId]*Session

	// sendMu serializes all outbound session/update writes. The SDK Connection has its own write
	// lock (writeMu); this layer is our own ordering guarantee that updates for one session do not interleave.
	//
	// RequestPermission is NOT held under this lock: it blocks until the user clicks in the IDE, and
	// using it as a lock would freeze streaming output for the whole session.
	sendMu sync.Mutex

	// turnToken is the process-wide turn mutex (capacity 1; a channel rather than a sync.Mutex so waiting can yield to ctx).
	//
	// Why turns must be serialized: yagent.IntegrateMessaging swaps the single global dispatcher
	// reference (app.Yagent.dispatcher and the one on globalCtx.Publisher). Two sessions running a
	// turn at the same time would deliver session A's events to session B's dispatcher — the symptom
	// is "the answer landed in someone else's conversation", with no error raised.
	turnToken chan struct{}

	// planCapable is clientCapabilities.plan as declared by the client in Initialize (non-nil
	// = it accepts the two UNSTABLE variants plan_update / plan_removed).
	//
	// atomic rather than mu: Initialize's read loop writes it, while the session/update send path on
	// the dispatcher consumer goroutine reads it — forcing that path to take Agent.mu is not worth it.
	planCapable atomic.Bool
}

func NewAgent(runner Runner) *Agent {
	return &Agent{
		runner:    runner,
		sessions:  make(map[acpsdk.SessionId]*Session),
		turnToken: make(chan struct{}, 1),
	}
}

// SetConnection stores the built connection back on the Agent (the SDK exposes no AgentConnAware
// type, so we backfill it after NewAgentSideConnection returns).
func (a *Agent) SetConnection(conn *acpsdk.AgentSideConnection) {
	a.mu.Lock()
	a.conn = conn
	a.mu.Unlock()
}

func (a *Agent) connection() *acpsdk.AgentSideConnection {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.conn
}

func (a *Agent) session(id acpsdk.SessionId) *Session {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessions[id]
}

// clientPlanCapable reports whether this client accepts plan_update / plan_removed.
// nil-safe: a Session constructed bare in tests may have no Agent.
func (a *Agent) clientPlanCapable() bool {
	if a == nil {
		return false
	}
	return a.planCapable.Load()
}

// sessionUpdate is the single exit for every session/update (sendMu guards only this spot).
func (a *Agent) sessionUpdate(s *Session, update acpsdk.SessionUpdate) error {
	conn := a.connection()
	if conn == nil {
		return nil
	}
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	return conn.SessionUpdate(context.Background(), acpsdk.SessionNotification{
		SessionId: s.id,
		Update:    update,
	})
}

// Initialize negotiates protocol v1 only: a client asking for 1 gets 1, and any other version
// also gets 1 ("the latest we support"); the client decides per protocol whether to disconnect.
//
// The only client capability read is clientCapabilities.plan: non-nil means the client accepts plan_update /
// plan_removed (both still UNSTABLE); omitted or null means only the stable plan variant.
// The result is recorded on the Agent (new sessions take their initial value from it) and propagated
// immediately to existing sessions — the protocol does not require Initialize to precede session/new.
func (a *Agent) Initialize(_ context.Context, params acpsdk.InitializeRequest) (acpsdk.InitializeResponse, error) {
	planCapable := params.ClientCapabilities.Plan != nil
	a.planCapable.Store(planCapable)
	// Copy the session list under a.mu and call setPlanCapable after releasing it: the opposite
	// nesting (a.mu -> s.mu) would make the lock order ambiguous, so the two locks are kept apart.
	a.mu.Lock()
	sessions := make([]*Session, 0, len(a.sessions))
	for _, s := range a.sessions {
		sessions = append(sessions, s)
	}
	a.mu.Unlock()
	for _, s := range sessions {
		s.setPlanCapable(planCapable)
	}
	return acpsdk.InitializeResponse{
		ProtocolVersion: acpsdk.ProtocolVersion(acpsdk.ProtocolVersionNumber),
		AgentInfo: &acpsdk.Implementation{
			Name:    "yagent",
			Title:   acpsdk.Ptr("Yagent"),
			Version: agentVersion,
		},
		AgentCapabilities: acpsdk.AgentCapabilities{
			// No /resume or /load session replay: history lives in yagent's memory/rollout,
			// not under ACP's session/load semantics.
			LoadSession: false,
			// Only embeddedContext (resource blocks) is advertised. image / audio are not: there is no
			// multimodal channel internally, so advertising them would put base64 into plain-text messages.
			PromptCapabilities: acpsdk.PromptCapabilities{EmbeddedContext: true},
		},
		AuthMethods: []acpsdk.AuthMethod{},
	}, nil
}

// Authenticate is a no-op: AuthMethods is empty, so there is no auth method to choose.
func (a *Agent) Authenticate(_ context.Context, _ acpsdk.AuthenticateRequest) (acpsdk.AuthenticateResponse, error) {
	return acpsdk.AuthenticateResponse{}, nil
}

// NewSession creates a session. cwd must be an absolute path (the protocol requires it, and it becomes the session's project directory).
func (a *Agent) NewSession(_ context.Context, params acpsdk.NewSessionRequest) (acpsdk.NewSessionResponse, error) {
	if params.Cwd == "" || !filepath.IsAbs(params.Cwd) {
		return acpsdk.NewSessionResponse{}, acpsdk.NewInvalidParams(map[string]interface{}{
			"cwd":   params.Cwd,
			"error": "cwd must be an absolute path",
		})
	}
	id, err := newSessionID()
	if err != nil {
		return acpsdk.NewSessionResponse{}, err
	}
	s := newSession(id, params.Cwd, a)
	a.mu.Lock()
	a.sessions[id] = s
	a.mu.Unlock()
	// modes / configOptions are not advertised: there are no session modes and no tunable config options.
	return acpsdk.NewSessionResponse{SessionId: id}, nil
}

// newSessionID makes sess_<32 hex>. Random rather than sequential: a client may reuse the same session record across processes.
func newSessionID() (acpsdk.SessionId, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("acp: 生成会话 id 失败: %w", err)
	}
	return acpsdk.SessionId("sess_" + hex.EncodeToString(buf)), nil
}

// Prompt runs one turn. The order is fixed; the reason for each step is in the comments below.
func (a *Agent) Prompt(ctx context.Context, params acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
	// 1. Session: check existence before taking the turn lock. When the connection ctx is already
	//    cancelled (e.g. stdin hits EOF immediately), turnToken and ctx.Done() are ready at the same
	//    time and Go's select picks at random — an unknown session would probabilistically return
	//    stopReason=cancelled instead of -32002. Validating session/content before the turn lock makes -32002 deterministic.
	s := a.session(params.SessionId)
	if s == nil {
		return acpsdk.PromptResponse{}, acpsdk.NewRequestError(unknownSessionCode,
			"session not found", map[string]interface{}{"sessionId": string(params.SessionId)})
	}

	// 2. Content blocks -> one user message
	text := blocksToText(params.Prompt)
	if strings.TrimSpace(text) == "" {
		return acpsdk.PromptResponse{}, acpsdk.NewInvalidParams(map[string]interface{}{
			"error": "prompt has no usable content block (text / resource / resource_link)",
		})
	}

	// 3. Process-wide turn mutex (see turnToken). Cancelled while waiting still yields cancelled, not an error.
	select {
	case a.turnToken <- struct{}{}:
		defer func() { <-a.turnToken }()
	case <-ctx.Done():
		return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonCancelled}, nil
	}

	// 4. Task ctx: the single assembly point http.NewTaskContext (same as TUI/HTTP). The pause gate, steering
	//    mailbox, supervise domain and shutdown root are all attached here; a hand-rolled context.WithCancel would miss the whole set.
	//    The root is shutdown.Root(): one SIGINT/SIGTERM cancels every in-flight turn.
	taskCtx, cancel := http.NewTaskContext(0)
	defer cancel()

	// 5. Store cancel for Agent.Cancel and link the SDK Prompt ctx cancellation to it — when
	//    session/cancel arrives, the SDK cancels the ctx it handed to Prompt (registerPrompt in
	//    agent_gen.go); that is the only signal able to interrupt a running yagent turn.
	//
	//    The watcher lives in the SDK ctx's domain (the Root), not the task domain: its lifetime is the whole
	//    turn, while the runner drains the task domain at the end — in the task domain every Drain would wait its full 5s.
	s.setCancel(cancel)
	defer s.setCancel(nil)
	supervise.From(ctx).Go("acp/turn-watch", func(context.Context) {
		select {
		case <-ctx.Done():
			cancel()
		case <-taskCtx.Done():
		}
	})

	// 6. Reset per-turn state and run
	s.resetTurn()
	result, err := a.runner.Run(taskCtx, s, text)

	// 7. Cancellation is not an error: the protocol defines it as a normal stopReason=cancelled response.
	//    The cancel path deliberately does not flush: leftovers belong to the interrupted turn and must not be pushed to the IDE.
	if taskCtx.Err() != nil || ctx.Err() != nil {
		return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonCancelled}, nil
	}
	if err != nil {
		return acpsdk.PromptResponse{}, err
	}
	// 8. Flush the streaming filter: when the model omits </thought>, the block text sits in the filter
	//    buffer and would be lost; whatever is flushed also counts as "text streamed this turn" (decides step 9).
	s.FlushThoughts()

	// 9. Non-streaming engines (those without ai_chunk) must also deliver their text. The text goes through
	//    FormatThoughtsInText too: <thought> blocks must not reach the IDE as bare tags.
	if result != "" && !s.streamedThisTurn() {
		if formatted := FormatThoughtsInText(result); formatted != "" {
			if sendErr := a.sessionUpdate(s, acpsdk.UpdateAgentMessageText(formatted)); sendErr != nil {
				slog.Warn("acp: 收尾 session/update 失败", "session", string(s.id), "error", sendErr)
			} else {
				s.markStreamed()
			}
		}
	}
	return acpsdk.PromptResponse{StopReason: acpsdk.StopReasonEndTurn}, nil
}

// Cancel is the session/cancel notification. The SDK has already cancelled that turn's Prompt ctx
// (cancelPrompt in the handler); calling the stored cancel again is an idempotent fallback: either
// one stops the turn, and Cancel itself never blocks (it runs on the read loop's serial queue).
func (a *Agent) Cancel(_ context.Context, params acpsdk.CancelNotification) error {
	if s := a.session(params.SessionId); s != nil {
		s.cancelTurn()
	}
	return nil
}

// Unadvertised optional methods: all return method-not-found.

func (a *Agent) Logout(_ context.Context, _ acpsdk.LogoutRequest) (acpsdk.LogoutResponse, error) {
	return acpsdk.LogoutResponse{}, acpsdk.NewMethodNotFound(acpsdk.AgentMethodLogout)
}

func (a *Agent) CloseSession(_ context.Context, _ acpsdk.CloseSessionRequest) (acpsdk.CloseSessionResponse, error) {
	return acpsdk.CloseSessionResponse{}, acpsdk.NewMethodNotFound(acpsdk.AgentMethodSessionClose)
}

func (a *Agent) DeleteSession(_ context.Context, _ acpsdk.DeleteSessionRequest) (acpsdk.DeleteSessionResponse, error) {
	return acpsdk.DeleteSessionResponse{}, acpsdk.NewMethodNotFound(acpsdk.AgentMethodSessionDelete)
}

func (a *Agent) ListSessions(_ context.Context, _ acpsdk.ListSessionsRequest) (acpsdk.ListSessionsResponse, error) {
	return acpsdk.ListSessionsResponse{}, acpsdk.NewMethodNotFound(acpsdk.AgentMethodSessionList)
}

func (a *Agent) ResumeSession(_ context.Context, _ acpsdk.ResumeSessionRequest) (acpsdk.ResumeSessionResponse, error) {
	return acpsdk.ResumeSessionResponse{}, acpsdk.NewMethodNotFound(acpsdk.AgentMethodSessionResume)
}

func (a *Agent) SetSessionConfigOption(_ context.Context, _ acpsdk.SetSessionConfigOptionRequest) (acpsdk.SetSessionConfigOptionResponse, error) {
	return acpsdk.SetSessionConfigOptionResponse{}, acpsdk.NewMethodNotFound(acpsdk.AgentMethodSessionSetConfigOption)
}

func (a *Agent) SetSessionMode(_ context.Context, _ acpsdk.SetSessionModeRequest) (acpsdk.SetSessionModeResponse, error) {
	return acpsdk.SetSessionModeResponse{}, acpsdk.NewMethodNotFound(acpsdk.AgentMethodSessionSetMode)
}
