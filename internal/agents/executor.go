package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"yagent/internal/agents/activity"
	"yagent/internal/agents/exitpolicy"
	"yagent/internal/agents/toolbatch"
	"yagent/internal/agents/toolresult"
	"yagent/internal/compression"
	"yagent/internal/config"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/messaging"
	"yagent/internal/pause"
	"yagent/internal/steering"
	"yagent/internal/supervise"
	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
	"yagent/internal/tokenutil"
	"yagent/internal/tools"
	"yagent/internal/toolspec"
)

type ExecutorConfig struct {
	SystemPrompt  string
	UserInput     string
	Surface       *tools.Surface
	LLM           llm.Engine
	MaxSteps      int
	Publisher     EventBus
	AgentName     string
	StopOnFinish  bool
	LLMTimeout    time.Duration
	StepRetries   int
	SystemAsHuman bool
	RepoContext   string
	SkillCatalog  string
	OnToolResult  func(toolName string, result string)

	OnAgentStart func(ctx context.Context) error

	OnAgentExit func(ctx context.Context, agentErr error) error

	NoActionRetryLimit int

	NoActionReminder string

	UltimateThinkLink compression.ThinkLinkJournal
	Compression       compression.Options

	MaxParallelReadOnlyTools int

	// MaxExitPayloadBytes is the byte cap for the raw agent_exit arguments (see exit_payload.go).
	// 0 = unset (NormalizeMaxExitPayloadBytes folds it to the default 32 KiB), not "checks off".
	MaxExitPayloadBytes int

	// ToolResultMaxTokens is the token budget for a single tool result before it enters messages / history / rollout
	// ([agent] tool_result_max_tokens, see toolresult.DefaultMaxTokens for the default).
	// Opposite normalization from the field above: **0 = no limit** (skips the gate, keeps the old behaviour),
	// so no Normalize here — folding it to the default would make "explicitly off" impossible.
	ToolResultMaxTokens int
}

func DefaultExecutorConfig() ExecutorConfig {
	return ExecutorConfig{
		MaxParallelReadOnlyTools: DefaultMaxParallelReadOnlyTools,
		MaxExitPayloadBytes:      DefaultMaxExitPayloadBytes,
		Compression:              compression.DefaultOptions(),
		ToolResultMaxTokens:      toolresult.DefaultMaxTokens,
	}
}

type ExecutorResult struct {
	Text    string
	History []llm.Message

	// The three below are the ADR-13 execution metrics: for telemetry/scoring and observability only, not a deliverable.
	// Steps is the number of completed steps; Usage sums every LLM call of this run; StopKind reuses the
	// memory.StopKind* vocabulary (rollout_types.go) rather than inventing a new one.
	Steps    int
	Usage    llm.TokenUsage
	StopKind string

	// MaxLLMCallMS is the longest single LLM call within this Run (milliseconds). It answers "is this delegation
	// stuck on one slow call" — Steps and Usage cannot tell (one 8-minute call and eight 1-minute
	// calls look identical in total). Flows into the telemetry ledger via AgentResult → DelegationMetrics.
	MaxLLMCallMS int64
}

const DefaultMaxParallelReadOnlyTools = 4

const MaxMaxParallelReadOnlyTools = 8

var defaultToolTimeout = 180 * time.Second

// toolHeartbeatInterval is the activity heartbeat interval while a tool executes. A var only so tests
// can shrink it (otherwise a case would wait 30 seconds); <= 0 = heartbeats off, see the guard in startToolHeartbeat.
var toolHeartbeatInterval = 30 * time.Second

var stepRetryBackoffBase = time.Second

// startToolHeartbeat reports an activity heartbeat periodically during tool execution; the returned func stops it
// and waits for that goroutine to exit (the caller simply defers it).
//
// Why it is needed: a cognitive tool call produces no step at all, while the delegate idle watchdog
// only looks at "is there a heartbeat" — with a 30-minute budget the tool gets killed at the 15-minute idle threshold,
// which shows up as "the model is still generating but the task says it is stuck".
// The heartbeat must go on the **parent ctx**: toolCtx is cancelled around the tool return, so beating on it renews nothing.
func startToolHeartbeat(ctx context.Context, toolName string) (stop func()) {
	// An interval <= 0 means an explicit "heartbeat off", not a config error: callers may legitimately opt out
	//   (short tools need no idle renewal), and treating it as an error would force a magic positive number. The guard must sit before
	//   the goroutine starts: time.NewTicker panics on a non-positive interval, and this goroutine is started via supervise,
	//   so the panic would be recovered into an ERR — showing up as "the heartbeat silently vanished and long tools get killed",
	//   with no return value and no log to distinguish it from "heartbeat not configured".
	noop := func() {}
	if toolHeartbeatInterval <= 0 {
		return noop
	}
	stopped := make(chan struct{})
	done := make(chan struct{})
	var once sync.Once
	supervise.From(ctx).Go("agents/tool-heartbeat", func(context.Context) {
		defer close(done)
		ticker := time.NewTicker(toolHeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stopped:
				return
			case <-ticker.C:
				activity.Heartbeat(ctx, "tool:running:"+toolName)
			}
		}
	})
	return func() {
		once.Do(func() { close(stopped) })
		<-done
	}
}

func isSerialTool(name string) bool { return toolspec.IsSerial(name) }

func NormalizeMaxParallelReadOnlyTools(n int) int {
	if !config.ConcurrencyEnabled() {
		return 1
	}
	switch {
	case n == 1:
		return 1
	case n <= 0:
		return DefaultMaxParallelReadOnlyTools
	case n > MaxMaxParallelReadOnlyTools:
		return MaxMaxParallelReadOnlyTools
	default:
		return n
	}
}

func runToolCall(ctx context.Context, cfg *ExecutorConfig, tc llm.ToolCall) (toolResult string, claimed bool, retErr error) {
	// execute_tool span (design doc §7 #3): created at the entry and covering every exit (no adapter, cold tool,
	// agent_exit over limit, real execution). ctx is swapped for the span-carrying one — every cancelCtx / toolCtx below
	// derives from it, so ad.Call gets trace coordinates; each element of a parallel batch gets its own sibling span (§6 point 3).
	//
	// startTime is hoisted to the entry (originally after adapter resolution): the span's start/stop and logToolCall's timing must
	// share a source; two rulers on the same code will drift. The difference is only resolveAdapter + one Publish.
	startTime := time.Now()
	ctx, span := genai.StartExecuteTool(ctx, tc.Function.Name)
	defer span.End()
	// Named returns so this layer covers every exit (early return and the execErr path included); with telemetry off
	// genai/telemetry are no-ops and the span is nil (*Span methods are nil-receiver safe).
	toolAgent := executorAgentName(cfg.AgentName)
	defer func() {
		genai.RecordExecuteToolDuration(tc.Function.Name, time.Since(startTime).Seconds())
		genai.IncToolCalls(toolAgent)
		if retErr != nil {
			span.SetError(retErr)
		}
		// Opt-in tool call content (design doc §9; only recorded at the full content level, off by default):
		// It lives in this defer because runToolCall has several exits and toolResult is a named return —
		// only here is the final result known. span.End() runs after it (defers are LIFO), so the attributes land.
		genai.AttachToolCall(span, genai.ToolCallContent{
			ID:        tc.ID,
			Arguments: tc.Function.Arguments,
			Result:    toolResult,
		})
	}()

	activity.Heartbeat(ctx, "tool:start:"+tc.Function.Name)

	if cfg.Publisher != nil {
		cfg.Publisher.Publish("tool_call_start", map[string]interface{}{
			"tool_name":    tc.Function.Name,
			"arguments":    tc.Function.Arguments,
			"tool_call_id": tc.ID,
		}, cfg.AgentName)
	}

	ad, found := resolveAdapter(cfg, tc.Function.Name)
	if !found {
		return "", false, nil
	}
	if isColdUnloaded(cfg, tc.Function.Name) {
		return teachColdTool(cfg, tc.Function.Name), true, nil
	}

	if strings.HasPrefix(tc.Function.Name, "delegate_") {
		agentName := strings.TrimPrefix(tc.Function.Name, "delegate_")
		LogDelegateCall(tc.Function.Name, agentName, tc.Function.Arguments)
	}

	// The raw agent_exit arguments are checked **before execution**: over the limit the tool is not even called (saving exactly the path
	// that would write the whole body into a note / artifact / rollout), and the actionable error text goes back to the model
	// through the existing error channel below. execErr != nil also stops exitpolicy from claiming this exit (a failed agent_exit
	// is not task completion), so the model sees the error next turn and moves the body back to an assistant message itself.
	if err := CheckExitPayload(tc.Function.Name, tc.Function.Arguments, cfg.MaxExitPayloadBytes); err != nil {
		toolResult := fmt.Sprintf("Error: %v", err)
		logToolCall(tc.Function.Name, cfg.AgentName, tc.Function.Arguments, toolResult, err, startTime)
		activity.Heartbeat(ctx, "tool:done:"+tc.Function.Name)
		return toolResult, true, err
	}

	cancelCtx, cancelCtxCancel := context.WithCancel(ctx)
	toolCtx := cancelCtx
	toolCancel := cancelCtxCancel
	if !isInteractiveUserTool(tc.Function.Name) {
		toolCtx, toolCancel = context.WithTimeout(cancelCtx, defaultToolTimeout)
	}
	// Renew activity idle during tool execution: deepthinking/design budgets can be 30 minutes,
	// with no LLM step heartbeat in that time, and the delegate idle watchdog would judge "waiting for the model" as "stuck".
	stopHeartbeat := startToolHeartbeat(ctx, tc.Function.Name)
	defer stopHeartbeat()
	toolResult, execErr := ad.Call(toolCtx, tc.Function.Arguments)
	cancelCtxCancel()
	toolCancel()
	if execErr != nil {
		if errors.Is(execErr, context.DeadlineExceeded) {
			toolResult = fmt.Sprintf("Error: tool execution timed out after %d seconds", int(defaultToolTimeout/time.Second))
		} else {
			toolResult = fmt.Sprintf("Error: %v", execErr)
		}
	}
	logToolCall(tc.Function.Name, cfg.AgentName, tc.Function.Arguments, toolResult, execErr, startTime)
	activity.Heartbeat(ctx, "tool:done:"+tc.Function.Name)
	return toolResult, true, execErr
}

func toolCallIsParallelizable(surface *tools.Surface, name string) bool {
	if isInteractiveUserTool(name) || isSerialTool(name) {
		return false
	}
	if surface == nil {
		return false
	}
	ad, state := surface.Lookup(name)
	if state == tools.StateUnknown || ad == nil {
		return false
	}
	return ad.IsReadOnly()
}

func resolveAdapter(cfg *ExecutorConfig, name string) (*tools.Adapter, bool) {
	if cfg.Surface == nil {
		return nil, false
	}
	ad, state := cfg.Surface.Lookup(name)
	if state == tools.StateUnknown || ad == nil {
		return nil, false
	}
	return ad, true
}

func isColdUnloaded(cfg *ExecutorConfig, name string) bool {
	if cfg.Surface == nil {
		return false
	}
	_, state := cfg.Surface.Lookup(name)
	return state == tools.StateColdKnown
}

func teachColdTool(cfg *ExecutorConfig, name string) string {
	schema, err := cfg.Surface.Materialize([]string{name})
	if err != nil {
		return fmt.Sprintf("Error: cannot load schema for %s: %v", name, err)
	}
	return fmt.Sprintf("Error: schema for %s was not loaded. Full schema:\n%s\nRetry the call now with these parameters.", name, schema)
}

// executorAgentName normalizes ExecutorConfig.AgentName into genai's low-cardinality agent name enum.
//
// A built-in sub-agent's cfg.AgentName is a display name (Name() returns "Coding-Agent" / "Repo-Agent" …),
// while the genai whitelist takes the delegation target name ("coding" / "repo" / …, same source as delegateTargets()):
// sending it straight to SanitizeAgentName would classify every built-in sub-agent as "custom", and tool-call counts
// could no longer tell who did the work. Normalization ("strip suffix + lowercase" → whitelist fallback) is pushed down to genai.NormalizeAgentName —
// internal/llm's agentNameOf goes through the same entry, so the two cannot drift by having separate implementations.
func executorAgentName(raw string) string {
	name, _ := genai.NormalizeAgentName(raw)
	return name
}

func RunAgentLoop(ctx context.Context, cfg ExecutorConfig) (result ExecutorResult, retErr error) {
	if id := memory.DelegationIDFrom(ctx); id != "" && cfg.Publisher != nil {
		if scoped, ok := cfg.Publisher.(interface {
			ForDelegation(string) *messaging.MessagePublisher
		}); ok {
			cfg.Publisher = scoped.ForDelegation(id)
		}
	}

	cfg.LLM = llm.ResolveTierEngine(ctx, cfg.LLM)

	// The agent_exit payload limit is normalized once here, covering every assembly point (including plasma custom
	// agents that never wired this up): 0 folds to the default 32 KiB rather than meaning "unlimited". Hard constraint 18 says
	// "no central default, missing wiring silently loses a behaviour" — exactly the direction this normalization guards against.
	cfg.MaxExitPayloadBytes = NormalizeMaxExitPayloadBytes(cfg.MaxExitPayloadBytes)

	if cfg.Publisher != nil {
		cfg.Publisher.Publish("model_info", map[string]interface{}{
			"model": cfg.LLM.Model(),
			"agent": cfg.AgentName,
		}, cfg.AgentName)
	}

	_ = InitToolLogger()

	systemRole := llm.RoleSystem
	if cfg.SystemAsHuman {
		systemRole = llm.RoleUser
	}

	systemPrompt := cfg.SystemPrompt
	if cfg.RepoContext != "" {
		systemPrompt += "\n\n" + cfg.RepoContext
	}
	if cfg.Surface != nil {
		if catalog := cfg.Surface.Catalog(); catalog != "" {
			systemPrompt += "\n\n" + catalog
		}
	}
	if cfg.SkillCatalog != "" {
		systemPrompt += "\n\n" + cfg.SkillCatalog
	}
	// PTC guidance section: the last one, appended only when "the profile can use it" and "ptc_run really is on the tool surface"
	//   (criteria in ptc_prompt.go). When it returns "", not a character is added — in a world with PTC disabled / no python3
	//   the system prompt must stay byte-identical to before, otherwise "turning PTC off" would silently change all prompt behaviour.
	if ptc := ptcGuidanceSection(cfg.AgentName, cfg.Surface); ptc != "" {
		systemPrompt += "\n\n" + ptc
	}
	systemMsg := llm.Message{
		Role:    systemRole,
		Content: systemPrompt,
	}
	userMsg := llm.Message{
		Role:    llm.RoleUser,
		Content: cfg.UserInput,
	}

	messages := []llm.Message{systemMsg, userMsg}
	history := make([]llm.Message, 0)
	history = append(history, systemMsg, userMsg)

	startStep := 0
	if rs := resumeStateFrom(ctx); rs != nil && len(rs.Messages) > 0 {
		messages = append([]llm.Message(nil), rs.Messages...)
		history = append([]llm.Message(nil), rs.Messages...)
		startStep = rs.StartStep
		if cfg.Surface != nil && len(rs.Materialized) > 0 {
			cfg.Surface.RestoreMaterialized(rs.Materialized)
		}
		if seeder, ok := cfg.UltimateThinkLink.(ThinklinkSeeder); ok {
			SeedThinkLink(seeder, rs.ThinkLink)
		}
	}

	llmTimeout := cfg.LLMTimeout
	if llmTimeout <= 0 {
		if t := config.GlobalLLMTimeout(); t > 0 {
			llmTimeout = t
		} else {
			llmTimeout = config.DefaultLLMCallTimeout
		}
	}

	defsForStep := func() []llm.ToolDef {
		if cfg.Surface == nil {
			return nil
		}
		return cfg.Surface.Defs()
	}

	opts := &llm.CallOptions{AgentName: cfg.AgentName}

	if cfg.OnAgentStart != nil {
		if err := cfg.OnAgentStart(ctx); err != nil {
			return ExecutorResult{}, fmt.Errorf("OnAgentStart hook failed: %w", err)
		}
	}

	if rw := memory.GetRolloutWriter(ctx); rw != nil && rw.Enabled() {
		if !rw.SessionMetaWritten() {
			cwd, _ := os.Getwd()
			rw.WriteSessionMeta(memory.SessionMeta{
				ID:          rw.SessionID(),
				SessionID:   rw.SessionID(),
				Cwd:         cwd,
				Originator:  "yagent",
				Source:      "cli",
				HistoryMode: "standard",
			})
		}

		turnID := rw.NextTurn()
		cwd, _ := os.Getwd()
		executorModel := ""
		if cfg.LLM != nil {
			executorModel = cfg.LLM.Model()
		}
		rw.WriteTurnContext(memory.TurnContext{
			TurnID:            turnID,
			Cwd:               cwd,
			Model:             executorModel,
			Effort:            "medium",
			CollaborationMode: "single",
		})

		rw.WriteEventMsg(memory.EventMsg{
			Type: "task_started",
		})
	}

	var agentErr error
	stepNumber := startStep
	// totalUsage accumulates across steps; the ADR-13 telemetry wants "how much did this delegation spend in total".
	var totalUsage llm.TokenUsage
	// maxLLMCallMS records the slowest LLM call of this run (milliseconds). Written back via defer on the named return:
	// the loop has three ExecutorResult literal returns, and assigning at each point would surely miss one (a miss leaves
	// max_llm_call_ms at 0 on that exit path with no error).
	var maxLLMCallMS int64
	defer func() { result.MaxLLMCallMS = maxLLMCallMS }()
	stopKind := newStopKindTracker(ctx)
	defer func() {
		r := recover()
		if r != nil {
			agentErr = fmt.Errorf("agent panic: %v", r)
			stopKind.record(StopKindPanic, agentErr)
		}
		if cfg.OnAgentExit != nil {
			if exitErr := cfg.OnAgentExit(ctx, agentErr); exitErr != nil {
				slog.Warn("OnAgentExit hook failed", "agent", cfg.AgentName, "error", exitErr)
			}
		}
		if rw := memory.GetRolloutWriter(ctx); rw != nil && rw.Enabled() {
			termErr := agentErr
			if termErr == nil {
				termErr = retErr
			}
			rs := memory.RunState{
				Steps:      stepNumber,
				MaxSteps:   cfg.MaxSteps,
				StopReason: stopKind.kindOf(),
			}
			if termErr != nil {
				rw.WriteRunAborted(stopKind.reasonText(termErr.Error()), rs)
				writeExecutorCheckpoint(ctx, rw, cfg, stopKind.kindOf(), stepNumber)
			} else {
				rw.WriteRunComplete(rs)
			}
		}
		if r != nil && cfg.OnAgentExit == nil {
			panic(r)
		}
	}()

	noActionCount := 0

	writeRollout := func(msg llm.Message) {
		writer := memory.GetRolloutWriter(ctx)
		if writer == nil || !writer.Enabled() {
			return
		}
		msgID := writer.NextMessageID()
		items := memory.LLMMessageToResponseItems(msg, msgID)
		for _, item := range items {
			if err := writer.WriteResponseItem(item); err != nil {
				log.Printf("rollout write error: %v", err)
			}
		}
	}

	if resumeStateFrom(ctx) == nil {
		writeRollout(systemMsg)
		writeRollout(userMsg)
	}

	// Live steering: the cursor starts from the mailbox's current value (messages from before this run are not "new instructions").
	// Injection only touches messages/history/rollout synchronously, not stopKind or the termination bookkeeping,
	// and not ConversationMemory (executor has no memory). Injection points are in executor_steer.go.
	steer := newAgentSteering(ctx, &cfg, &messages, &history, writeRollout)

	// opts.StreamHandler is not assigned here: it must carry **this call's** steering cursor snapshot,
	// so each step installs it via steer.streamHandler() before calling the LLM (see the attempt loop below).
	// It is assigned unconditionally (not only when cfg.Publisher is non-nil) — the interrupt check looks at the mailbox, not event publishing.

	maxParallel := NormalizeMaxParallelReadOnlyTools(cfg.MaxParallelReadOnlyTools)

	var measured compression.Prefix

	for i := startStep; i < cfg.MaxSteps; i++ {
		// Step-level information is carried by span events instead of a span per turn (design doc §6 point 1 + §7 #5).
		// If ctx was passed in by delegateTo, this event hangs on the child invoke_agent span.
		if s := telemetry.From(ctx); s != nil {
			s.AddEvent("step", map[string]any{"step": i})
		}
		if perr := pause.From(ctx).Wait(ctx); perr != nil {
			stopKind.record("", perr)
			return ExecutorResult{}, perr
		}

		stepNumber++
		// Steering instructions that arrived during the last step enter the context here: after the pause gate and before this LLM
		// call (the same shape as the Director's step-boundary injection, and the gate stays in this single place).
		steer.inject(stepNumber)
		activity.Heartbeat(ctx, fmt.Sprintf("step:%d", stepNumber))
		slog.DebugContext(ctx, "AgentExecutor calling LLM", "agent", cfg.AgentName, "step", i)

		maxRetries := cfg.StepRetries
		var resp *llm.Response
		var err error
		// steerInterrupted marks "this step's generation was interrupted by steering": after leaving the retry loop it must
		// go back to the top of the outer loop (inject + re-call) rather than the err != nil termination exit.
		var steerInterrupted bool

		for attempt := 0; attempt <= maxRetries; attempt++ {
			if attempt > 0 {
				wait := stepRetryBackoffBase * time.Duration(1<<(attempt-1))
				if wait > 30*time.Second {
					wait = 30 * time.Second
				}
				slog.WarnContext(ctx, "AgentExecutor retrying LLM call", "agent", cfg.AgentName, "step", i, "attempt", attempt, "wait", wait)
				select {
				case <-ctx.Done():
					stopKind.record("", ctx.Err())
					return ExecutorResult{}, ctx.Err()
				case <-time.After(wait):
				}
				activity.Heartbeat(ctx, fmt.Sprintf("llm:retry:%d", attempt))
			}

			if cfg.Publisher != nil {
				cfg.Publisher.Publish("llm_call_start", map[string]interface{}{
					"model": cfg.LLM.Model(),
					"agent": cfg.AgentName,
				}, cfg.AgentName)
			}

			llmStartTime := time.Now()

			messages = llm.NormalizeMessages(messages)

			if cfg.Compression.Enabled {
				var modelName string
				if cfg.LLM != nil {
					modelName = cfg.LLM.Model()
				}
				// Two-level soft/hard thresholds (one resolution point shared with the Director): the first rule tier sees soft,
				// the second/third tiers emergency/ultimate see hard.
				info := compression.ResolveThresholdInfo(modelName, cfg.Compression.Threshold)
				soft, hard := info.Soft, info.Hard
				// A provider usage snapshot for diagnostics: a value copy, since tiers two/three invalidate measured; the snapshot must
				// be taken before any tier acts.
				prefixAtEntry := measured
				// The local estimate is also taken "before acting": the first tier truncates in place (rewriting messages elements),
				// so scanning everything again when tier two fires would only measure the shortened list. Lazily evaluated — nothing is computed
				// when no compression happens; once tier one really truncates, stats.OriginalTokens is the pre-action number.
				estAtEntry := -1
				entryEstimate := func() int {
					if estAtEntry < 0 {
						estAtEntry = compression.EstimateMessagesTokens(messages)
					}
					return estAtEntry
				}
				compactionPayload := func(kind, summary string, before, after, saved, threshold int) memory.CompactedPayload {
					d := compression.DiagFor(prefixAtEntry, entryEstimate())
					return memory.CompactedPayload{
						Summary:         summary,
						TokensBefore:    before,
						TokensAfter:     after,
						Kind:            kind,
						SavedTokens:     saved,
						Reason:          memory.CompactionReasonThreshold,
						Threshold:       threshold,
						Model:           modelName,
						ContextWindow:   info.Window,
						PrefixTokens:    d.PrefixTokens,
						EstimatedTokens: d.EstimatedTokens,
						Bias:            d.Bias,
					}
				}
				keepTokens := cfg.Compression.KeepTokens
				if keepTokens <= 0 {
					keepTokens = compression.DefaultToolResultKeepTokens
				}
				var compStats *compression.ContextCompressionStats
				messages, compStats = compression.TruncateToolResultsToBudget(messages, measured, soft, keepTokens)
				if compStats != nil && compStats.TruncatedCount > 0 {
					estAtEntry = compStats.OriginalTokens // tier one already rewrote messages in place: pin the pre-action estimate
				}
				if compStats != nil && compStats.TruncatedCount > 0 && cfg.Publisher != nil {
					truncatedTools := make([]map[string]interface{}, len(compStats.TruncatedTools))
					for ti, tool := range compStats.TruncatedTools {
						truncatedTools[ti] = map[string]interface{}{
							"tool_name":       tool.ToolName,
							"original_tokens": tool.OriginalTokens,
							"kept_tokens":     tool.KeptTokens,
							"omitted_tokens":  tool.OmittedTokens,
						}
					}
					cfg.Publisher.Publish("context_compressed", map[string]interface{}{
						"original_tokens":   compStats.OriginalTokens,
						"compressed_tokens": compStats.CompressedTokens,
						"saved_tokens":      compStats.SavedTokens,
						"saved_percent":     compStats.SavedPercent,
						"truncated_count":   compStats.TruncatedCount,
						"truncated_tools":   truncatedTools,
					}, cfg.AgentName)
					slog.Debug("context compression applied",
						"agent", cfg.AgentName,
						"original_tokens", compStats.OriginalTokens,
						"compressed_tokens", compStats.CompressedTokens,
						"saved_tokens", compStats.SavedTokens,
						"saved_percent", compStats.SavedPercent,
						"truncated_count", compStats.TruncatedCount)
					if rw := memory.GetRolloutWriter(ctx); rw != nil && rw.Enabled() {
						_ = rw.WriteCompacted(compactionPayload(memory.CompactionKindRule, fmt.Sprintf(
							"tool-result truncation: %d results compacted, saved %d tokens (%d → %d)",
							compStats.TruncatedCount, compStats.SavedTokens,
							compStats.OriginalTokens, compStats.CompressedTokens),
							compStats.OriginalTokens, compStats.CompressedTokens, compStats.SavedTokens, soft))
					}
				}

				if compression.OverThreshold(messages, measured, hard) {
					entryEstimate() // pin the estimate before rewriting (when tier one did not truncate the list is still the entry copy)
					activity.Heartbeat(ctx, "compress:emergency")
					newMessages, emergencyStats := compression.EmergencyCompressMessages(ctx, messages, cfg.UserInput, hard, cfg.LLM, cfg.AgentName, compression.DefaultEmergencyCompressKeepLastN)
					messages = newMessages
					measured = compression.Prefix{}
					history = make([]llm.Message, len(messages))
					copy(history, messages)
					if emergencyStats != nil && cfg.Publisher != nil {
						cfg.Publisher.Publish("context_emergency_compressed", map[string]interface{}{
							"original_tokens":   emergencyStats.OriginalTokens,
							"compressed_tokens": emergencyStats.CompressedTokens,
							"saved_tokens":      emergencyStats.SavedTokens,
							"extracted_blocks":  emergencyStats.ExtractedBlocks,
							"summarized_blocks": emergencyStats.SummarizedBlocks,
							"kept_blocks":       emergencyStats.KeptBlocks,
							"summarized_by_llm": emergencyStats.SummarizedByLLM,
						}, cfg.AgentName)
					}
					slog.Warn("emergency context compression applied",
						"agent", cfg.AgentName,
						"original_tokens", emergencyStats.OriginalTokens,
						"compressed_tokens", emergencyStats.CompressedTokens,
						"extracted_blocks", emergencyStats.ExtractedBlocks,
						"kept_blocks", emergencyStats.KeptBlocks,
						"summarized_by_llm", emergencyStats.SummarizedByLLM)
					if rw := memory.GetRolloutWriter(ctx); rw != nil && rw.Enabled() {
						_ = rw.WriteCompacted(compactionPayload(memory.CompactionKindEmergency, fmt.Sprintf(
							"emergency compression: %d blocks extracted, %d summarized, %d kept, saved %d tokens (%d → %d)",
							emergencyStats.ExtractedBlocks, emergencyStats.SummarizedBlocks,
							emergencyStats.KeptBlocks, emergencyStats.SavedTokens,
							emergencyStats.OriginalTokens, emergencyStats.CompressedTokens),
							emergencyStats.OriginalTokens, emergencyStats.CompressedTokens, emergencyStats.SavedTokens, hard))
					}
					if compression.OverThreshold(messages, measured, hard) && cfg.Compression.UltimateEnabled && cfg.UltimateThinkLink != nil {
						entryEstimate() // same as above: when tier two did not fire the list is still the entry copy
						ultCompressor := compression.NewContextCompressor(cfg.LLM, cfg.AgentName, cfg.UltimateThinkLink)
						newMessages, ultStats := ultCompressor.ApplyUltimate(messages, hard, nil)
						messages = newMessages
						measured = compression.Prefix{}
						history = make([]llm.Message, len(messages))
						copy(history, messages)
						if ultStats != nil && cfg.Publisher != nil {
							cfg.Publisher.Publish("context_ultimate_compressed", map[string]interface{}{
								"original_tokens":   ultStats.OriginalTokens,
								"compressed_tokens": ultStats.CompressedTokens,
								"saved_tokens":      ultStats.SavedTokens,
								"total_plans":       ultStats.TotalPlans,
								"kept_plans":        ultStats.KeptPlans,
								"user_inputs":       ultStats.UserInputs,
								"truncated":         ultStats.Truncated,
							}, cfg.AgentName)
						}
						slog.Warn("ultimate context compression applied",
							"agent", cfg.AgentName,
							"original_tokens", ultStats.OriginalTokens,
							"compressed_tokens", ultStats.CompressedTokens,
							"saved_tokens", ultStats.SavedTokens,
							"threshold", hard,
							"total_plans", ultStats.TotalPlans,
							"kept_plans", ultStats.KeptPlans,
							"user_inputs", ultStats.UserInputs,
							"truncated", ultStats.Truncated)
						if rw := memory.GetRolloutWriter(ctx); rw != nil && rw.Enabled() {
							_ = rw.WriteCompacted(compactionPayload(memory.CompactionKindUltimate, fmt.Sprintf(
								"ultimate compression: context rebuilt from %d user inputs + %d/%d Thought & Plan blocks, saved %d tokens (%d → %d)",
								ultStats.UserInputs, ultStats.KeptPlans, ultStats.TotalPlans,
								ultStats.SavedTokens, ultStats.OriginalTokens, ultStats.CompressedTokens),
								ultStats.OriginalTokens, ultStats.CompressedTokens, ultStats.SavedTokens, hard))
						}
					}
				}
			}

			if cfg.Publisher != nil {
				cfg.Publisher.Publish("ai_stream_start", map[string]interface{}{
					"agent": cfg.AgentName,
				}, cfg.AgentName)
			}

			activity.Heartbeat(ctx, "llm:start")

			// The streaming callback carries the steering cursor snapshot of **this call** (the callback runs in the engine's read loop,
			// the cursor only advances in the outer loop). The interrupt check lives inside it: a new mailbox instruction →
			// steering.ErrInterrupt (see streamHandler in executor_steer.go).
			opts.StreamHandler = steer.streamHandler()

			llmCtx, llmCancel := context.WithTimeout(ctx, llmTimeout)
			// defer in the closure: the progress goroutine must be stopped even when the engine panics (stop is idempotent).
			resp, err = func() (*llm.Response, error) {
				stopToolArgs := startToolArgsProgress(ctx, opts, cfg.Publisher, cfg.AgentName)
				defer stopToolArgs()
				return cfg.LLM.GenerateContent(llmCtx, messages, defsForStep(), opts)
			}()
			llmCancel()

			measured = measured.Refresh(resp, err, len(messages))

			activity.Heartbeat(ctx, "llm:done")

			// The user injected a steering instruction mid-generation (StreamHandler returned steering.ErrInterrupt):
			// abandon this generation. No retry (this is policy, not a failure), no stopKind, no checkpoint
			//   (an interrupt is not a termination, hard constraint 12); emit ai_stream_discard so the TUI drops the half entry +
			//   llm_call_end closes that line, then break out of the retry loop and continue the outer loop at the top —
			//   there steer.inject puts the instruction into messages and calls the LLM again.
			if errors.Is(err, steering.ErrInterrupt) {
				steerInterrupted = true
				publishSteerInterrupt(&cfg, cfg.LLM.Model(), time.Since(llmStartTime).Seconds())
				break
			}

			if cfg.Publisher != nil {
				metadata := map[string]interface{}{
					"agent": cfg.AgentName,
				}
				if err == nil && resp != nil && resp.Usage != nil {
					metadata["usage"] = map[string]interface{}{
						"prompt_tokens":               resp.Usage.PromptTokens,
						"completion_tokens":           resp.Usage.CompletionTokens,
						"total_tokens":                resp.Usage.TotalTokens,
						"cache_creation_input_tokens": resp.Usage.CacheCreationInputTokens,
						"cache_read_input_tokens":     resp.Usage.CacheReadInputTokens,
						"total_input_tokens":          resp.Usage.TotalInputTokens,
					}
				}
				cfg.Publisher.PublishWithMetadata("ai_stream_end", "", cfg.AgentName, metadata)
			}

			llmElapsed := time.Since(llmStartTime)
			llmDuration := llmElapsed.Seconds()
			// The slowest call of this run goes into ExecutorResult (the telemetry ledger's max_llm_call_ms),
			// and one past the threshold also logs a slog.Warn — a single slow call is only
			// a float field in llm_call_end, and nobody looks back at it after the task finished.
			if ms := llmElapsed.Milliseconds(); ms > maxLLMCallMS {
				maxLLMCallMS = ms
			}
			llm.WarnSlowLLMCall(cfg.AgentName, cfg.LLM.Model(), llmElapsed, resp, err)

			if err == nil && cfg.Publisher != nil {
				if c, cErr := resp.FirstChoice(); cErr == nil && c.Reasoning != "" {
					cfg.Publisher.Publish("thinking", map[string]interface{}{
						"content": c.Reasoning,
						"model":   cfg.LLM.Model(),
						"agent":   cfg.AgentName,
					}, cfg.AgentName)
				}
			}

			if cfg.Publisher != nil {
				metadata := map[string]interface{}{
					"model":            cfg.LLM.Model(),
					"agent":            cfg.AgentName,
					"duration_seconds": llmDuration,
				}
				if err != nil {
					metadata["error"] = err.Error()
				}
				cfg.Publisher.PublishWithMetadata("llm_call_end", "", cfg.AgentName, metadata)
			}

			if err == nil {
				break
			}
			slog.Warn("AgentExecutor LLM error, will retry", "agent", cfg.AgentName, "error", err, "step", i, "attempt", attempt)
			llm.LogLLMError("AgentExecutor LLM error, will retry",
				"agent", cfg.AgentName, "error", err, "step", i, "attempt", attempt,
			)
		}

		if steerInterrupted {
			// Back to the top of the outer loop: pause gate → stepNumber++ → steer.inject (puts the steering
			// instruction into messages/history) → call the LLM again. noActionCount does not advance — this is not
			// a model "plain text wrap-up" and should not eat the no-action retry quota.
			continue
		}

		if err != nil {
			slog.ErrorContext(ctx, "AgentExecutor LLM error after all retries", "agent", cfg.AgentName, "error", err, "step", i)
			llm.LogLLMError("AgentExecutor LLM error after all retries",
				"agent", cfg.AgentName, "error", err, "step", i,
			)
			stopKind.record("", err)
			return ExecutorResult{}, err
		}

		choice, choiceErr := resp.FirstChoice()
		if choiceErr != nil {
			slog.Error("AgentExecutor LLM response unusable", "agent", cfg.AgentName, "error", choiceErr, "step", i)
			llm.LogLLMError("AgentExecutor LLM response unusable",
				"agent", cfg.AgentName, "error", choiceErr, "step", i,
			)
			stopKind.record("", choiceErr)
			return ExecutorResult{}, choiceErr
		}

		var promptTokens, completionTokens, totalTokens, cacheCreationTokens, cacheReadTokens int64
		if resp.Usage != nil {
			promptTokens = resp.Usage.PromptTokens
			completionTokens = resp.Usage.CompletionTokens
			totalTokens = resp.Usage.TotalTokens
			cacheCreationTokens = resp.Usage.CacheCreationInputTokens
			cacheReadTokens = resp.Usage.CacheReadInputTokens
		} else {
			estPrompt := 0
			for _, msg := range messages {
				estPrompt += tokenutil.EstimateTokens(msg.Content)
			}
			estCompletion := tokenutil.EstimateTokens(choice.Content)
			promptTokens = int64(estPrompt)
			completionTokens = int64(estCompletion)
			totalTokens = promptTokens + completionTokens
		}

		// Accumulate across steps: telemetry wants "how much did this delegation spend in total", not what the last step spent.
		totalUsage.PromptTokens += promptTokens
		totalUsage.CompletionTokens += completionTokens
		totalUsage.TotalTokens += totalTokens
		totalUsage.CacheCreationInputTokens += cacheCreationTokens
		totalUsage.CacheReadInputTokens += cacheReadTokens
		if resp.Usage != nil {
			totalUsage.TotalInputTokens += resp.Usage.TotalInputTokens
		}

		if rw := memory.GetRolloutWriter(ctx); rw != nil && rw.Enabled() {
			if writeErr := rw.WriteTokenCountWithDiag(promptTokens, completionTokens, totalTokens, cacheCreationTokens, cacheReadTokens, tokenCountDiagFor(measured, messages, resp)); writeErr != nil {
				slog.Warn("Rollout: failed to write token_count", "error", writeErr)
			}
		}

		assistantMsg := choice.AssistantMessage()

		if cfg.Publisher != nil {
			metadata := map[string]interface{}{}
			if resp.Usage != nil {
				metadata["usage"] = map[string]interface{}{
					"prompt_tokens":               int(resp.Usage.PromptTokens),
					"completion_tokens":           int(resp.Usage.CompletionTokens),
					"total_tokens":                int(resp.Usage.TotalTokens),
					"cache_creation_input_tokens": int(resp.Usage.CacheCreationInputTokens),
					"cache_read_input_tokens":     int(resp.Usage.CacheReadInputTokens),
					"total_input_tokens":          int(resp.Usage.TotalInputTokens),
				}
			} else {
				metadata["usage"] = map[string]interface{}{
					"prompt_tokens":     int(promptTokens),
					"completion_tokens": int(completionTokens),
					"total_tokens":      int(totalTokens),
					"estimated":         true,
				}
			}
			cfg.Publisher.PublishWithMetadata("ai_response", assistantMsg.Content, cfg.AgentName, metadata)
		}

		messages = append(messages, assistantMsg)
		history = append(history, assistantMsg)

		if cfg.UltimateThinkLink != nil {
			for _, block := range compression.ExtractThoughtAndPlanBlocks(assistantMsg.Content) {
				if entry, added := cfg.UltimateThinkLink.AddThoughtPlan(block, i); added {
					if cfg.Publisher != nil {
						_ = cfg.Publisher.Publish("thinklink_entry", map[string]interface{}{
							"id":        entry.ID,
							"kind":      entry.Kind.String(),
							"agent":     cfg.AgentName,
							"content":   entry.Content,
							"timestamp": entry.Timestamp.Format(time.RFC3339Nano),
							"step":      entry.Step,
						}, cfg.AgentName)
					}
					if rw := memory.GetRolloutWriter(ctx); rw != nil && rw.Enabled() {
						_ = rw.WriteEventMsg(memory.EventMsg{
							Type:       "thinklink_entry",
							Kind:       entry.Kind.String(),
							Text:       entry.Content,
							StepNumber: entry.Step,
						})
					}
				}
			}
		}

		writeRollout(assistantMsg)

		if len(choice.ToolCalls) == 0 {
			// The user just spoke while it was running: inject steering first and re-ask the model, then consider wrapping up.
			// Without this a plain-text wrap-up would swallow the steering instruction (same as the Director's injection
			//     before the finish decision). The cursor already advanced, so the next time inject returns 0 and does not block again.
			if steer.inject(stepNumber) > 0 {
				continue
			}
			if cfg.NoActionRetryLimit > 0 && noActionCount < cfg.NoActionRetryLimit {
				noActionCount++
				slog.Warn("LLM returned text-only response, retrying", "agent", cfg.AgentName, "step", i, "no_action_count", noActionCount)

				reminderContent := cfg.NoActionReminder
				if reminderContent == "" {
					reminderContent = "SYSTEM REMINDER: You just ended your response without calling any tools, which immediately terminates your run and leaves the task unexecuted. This is unacceptable.\n\n" +
						"You must immediately invoke a tool to execute the next step of your plan (explore/edit/run/verify); a `<thought>` block alone does not constitute action.\n\n" +
						"Only call `agent_exit` when the task is truly complete or you are genuinely unable to proceed.\n\n" +
						"Do not repeat your plan; take immediate action."
				}

				reminderMsg := llm.Message{
					Role:    llm.RoleUser,
					Content: reminderContent,
				}
				messages = append(messages, reminderMsg)
				history = append(history, reminderMsg)
				writeRollout(reminderMsg)
				continue
			}
			stopKind.record(StopKindPlainTextReply, nil)
			return ExecutorResult{Text: assistantMsg.Content, History: history,
				Steps: stepNumber, Usage: totalUsage, StopKind: StopKindPlainTextReply}, nil
		}

		toolCalls := choice.ToolCalls
		isParallelizable := func(i int) bool {
			return toolCallIsParallelizable(cfg.Surface, toolCalls[i].Function.Name)
		}
		plan := toolbatch.Plan(len(toolCalls), isParallelizable)

		// Write-side budget gate: runs once before commit, and the output goes to messages / history / rollout and the
		// tool_call_result event together — cutting only messages while writing the original into rollout would split replay from reality.
		// Both execution paths (serial execOneToolCall and the parallel closure) call it: the parallel branch Publish-es the result
		//   before commit (commit only records in order on the parent thread), so a gate only installed in commitToolCall would
		//   leave the event with the full 422KB body.
		toolBudget := newToolResultGate(&cfg)
		gateToolResult := func(tc llm.ToolCall, toolResult string) string {
			return toolBudget.Apply(tc.Function.Name, tc.ID, toolResult).Text
		}

		commitToolCall := func(tc llm.ToolCall, toolResult string, publishResultEvent bool) {
			toolResult += choice.ToolCallNote(tc)

			if cfg.OnToolResult != nil {
				cfg.OnToolResult(tc.Function.Name, toolResult)
			}

			if publishResultEvent && cfg.Publisher != nil {
				cfg.Publisher.Publish("tool_call_result", map[string]interface{}{
					"tool_name":    tc.Function.Name,
					"result":       toolResult,
					"tool_call_id": tc.ID,
				}, cfg.AgentName)
			}

			messages = append(messages, llm.Message{
				Role:       llm.RoleTool,
				Content:    toolResult,
				ToolCallID: tc.ID,
				ToolName:   tc.Function.Name,
			})
			toolMsg := llm.Message{
				Role:       llm.RoleTool,
				Content:    toolResult,
				ToolCallID: tc.ID,
				ToolName:   tc.Function.Name,
			}
			history = append(history, toolMsg)

			writeRollout(toolMsg)
		}

		execOneToolCall := func(idx int) *ExecutorResult {
			tc := toolCalls[idx]
			toolResult, found, execErr := runToolCall(ctx, &cfg, tc)
			if !found {
				toolResult = fmt.Sprintf("Tool %s not found", tc.Function.Name)
			}

			toolResult = gateToolResult(tc, toolResult)
			commitToolCall(tc, toolResult, true)

			if exitpolicy.TerminateOnAgentExit(cfg.StopOnFinish, tc.Function.Name, execErr != nil) {
				return &ExecutorResult{Text: toolResult, History: history,
					Steps: stepNumber, Usage: totalUsage, StopKind: StopKindAgentExit}
			}
			return nil
		}

		for _, seg := range plan {
			if !seg.Parallel {
				if res := execOneToolCall(seg.Indices[0]); res != nil {
					stopKind.record(StopKindAgentExit, nil)
					return *res, nil
				}
				continue
			}

			toolbatch.RunWithHooks(ctx, seg, maxParallel,
				func(callCtx context.Context, i int) (toolResult string) {
					tc := toolCalls[i]
					defer func() {
						if r := recover(); r != nil {
							slog.Error("tool call panicked in parallel read-only batch",
								"agent", cfg.AgentName, "tool", tc.Function.Name,
								"tool_call_id", tc.ID, "panic", r,
								"stack", string(debug.Stack()))
							toolResult = fmt.Sprintf("Error: panic: %v", r)
						}
					}()
					res, found, _ := runToolCall(callCtx, &cfg, tc)
					if !found {
						res = fmt.Sprintf("Tool %s not found", tc.Function.Name)
					}
					// The gate runs before Publish: this event is the tool card body on the TUI / protocol side,
					// and sending the original would push 422KB into the event channel too (the OnCommit segment already gets the truncated version).
					res = gateToolResult(tc, res)
					if cfg.Publisher != nil {
						cfg.Publisher.Publish("tool_call_result", map[string]interface{}{
							"tool_name":    tc.Function.Name,
							"result":       res,
							"tool_call_id": tc.ID,
						}, cfg.AgentName)
					}
					return res
				},
				// OnCommit commits in order (original index order, parent thread single-threaded); OnItemDone stays nil —
				// this batch is only wired in Hooks form, and a per-item "element done" event is P1-B work.
				toolbatch.Hooks[string]{
					OnCommit: func(i int, res string) {
						commitToolCall(toolCalls[i], res, false)
					},
				},
			)
		}

		if rw := memory.GetRolloutWriter(ctx); rw != nil && rw.Enabled() && len(choice.ToolCalls) > 0 {
			rw.WriteEventMsg(memory.StepInfoToEventMsg(stepNumber, choice.ToolCalls[0].Function.Name, nil, true))
		}
	}

	exhausted := fmt.Errorf("%s exceeded max steps (%d)", cfg.AgentName, cfg.MaxSteps)
	stopKind.record(StopKindMaxSteps, exhausted)
	return ExecutorResult{}, exhausted
}

func ConvertLLMHistoryToMemory(history []llm.Message) []memory.ChatMessage {
	result := make([]memory.ChatMessage, 0, len(history))
	for _, msg := range history {
		cm := memory.ChatMessage{
			IsSubAgent: true,
		}
		switch msg.Role {
		case llm.RoleSystem:
			cm.Type = memory.MessageTypeSystem
		case llm.RoleUser:
			cm.Type = memory.MessageTypeHuman
		case llm.RoleAssistant:
			cm.Type = memory.MessageTypeAssistant
			for _, tc := range msg.ToolCalls {
				cm.ToolCalls = append(cm.ToolCalls, memory.ToolCallData{
					ID:   tc.ID,
					Type: tc.Type,
					Function: memory.ToolCallFunction{
						Name:      tc.Function.Name,
						Arguments: json.RawMessage(tc.Function.Arguments),
					},
				})
			}
		case llm.RoleTool:
			cm.Type = memory.MessageTypeTool
			cm.ToolCallID = &msg.ToolCallID
		}
		cm.Content = msg.Content
		result = append(result, cm)
	}
	return result
}

func logToolCall(toolName, agentName, args string, result string, err error, startTime time.Time) {
	argsJSON := args
	if data, err := json.MarshalIndent(json.RawMessage(args), "", "  "); err == nil {
		argsJSON = string(data)
	}

	_ = InitToolLogger()

	duration := time.Since(startTime)

	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	LogToolCall(toolName, agentName, argsJSON, result, errMsg, duration)
}
