package agents

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"yagent/internal/agents/activity"
	director "yagent/internal/agents/director"
	"yagent/internal/artifact"
	"yagent/internal/blackboard"
	"yagent/internal/compression"
	"yagent/internal/config"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/pause"
	"yagent/internal/plasma"
	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
	"yagent/internal/thinklink"
	"yagent/internal/tokenutil"
	"yagent/internal/tools"
)

//go:embed director.prompt.md
var directorPrompt string

type CustomAgent = director.CustomAgent

type DirectorAgent struct {
	BaseAgent
	RepoAgent    *RepoAgent
	CodingAgent  *CodingAgent
	ChatAgent    *ChatAgent
	DevOpsAgent  *DevOpsAgent
	BrowserAgent *BrowserAgent
	promptFmt    PromptFormatter
	env          Env
	files        FileToolSet
	search       SearchToolSet
	sys          SysToolSet
	edit         EditToolSet
	flow         FlowToolSet
	thinker      Thinker
	microAgent   MicroAgentRunner
	deepThinker  DeepThinker
	guard        *tools.WorkspaceGuard
	repo         RepoToolSet
	repoCtx      RepoContextStore

	surface *tools.Surface

	materializedAcrossTurns map[string]bool
	disabledAgents          map[string]bool
	maxSteps                int
	metaRetryCount          int
	metaHandler             *director.MetaAgentHandler
	adapter                 *DirectorAdapter
	llmClient               *llm.Client

	// plasmaGen is the **only** generation entry point for generative Agents (ADR-14/15). nil = unavailable:
	// delegate_meta stays out of the tool surface and the reason goes to Surface.Skipped. Director knows nothing about spawner/
	// workdir/--fix — it only asks for "a bundle that compiles, or a readable failure reason".
	plasmaGen plasmaGenerator
	// plasmaWhy is the degradation reason decided at assembly time (shown to the model and the log when the generator is nil).
	plasmaWhy string
	// plasmaStore is the artifact store (nil => config.PlasmaStoreDir()). Tests must be able to point at a temp dir,
	// otherwise a single unit test would write a bundle into the user's home.
	plasmaStore *plasma.Store
	// plasmaRunner is the executor for the 5a structural fixture (nil => a zero PlasmaFixtureRunner).
	plasmaRunner plasma.FixtureRunner
	// execConfigs holds LinkPlan.Config (key = CustomAgent.Name).
	// Why not add a field to CustomAgent: that is a pure data type of the director subpackage, and adding a
	// plasma view would make the "orchestration core" aware of assembly parameters; execution parameters belong to the facade.
	execConfigs map[string]plasma.ExecutorConfigView
	execMu      sync.RWMutex

	// plasmaAgents are the coordinates registered at load/generation time (hash/grade/approval state/effective tool surface).
	// It is the **only** source of the `bundle_hash`/`grade` telemetry and of the upgrade gate. nil = no Agent installed yet.
	plasmaAgents map[string]plasmaAgentInfo
	plasmaMu     sync.RWMutex
	// plasmaMaxLoadedAgents is the load budget (0 = read [plasma] max_loaded_agents).
	plasmaMaxLoadedAgents int
	// userConfirm is the user confirmation channel for upgrade approval (nil = not wired => privileged Agents are never allowed).
	userConfirm UserConfirmer

	blueprint *BlueprintView

	external External

	currentMemory *memory.ConversationMemory
	compressor    *compression.ContextCompressor

	llmTimeout time.Duration

	delegateIdleTimeout  time.Duration
	delegateTotalTimeout time.Duration

	// onDelegationMetrics is the telemetry seam (ADR-6; P4 provides the mechanism, P9 wires it from app). nil = off.
	// Its write point is the outcome gathering in directorToolRunner.Call — the single common exit of the three delegation branches.
	onDelegationMetrics func(DelegationMetrics)

	maxParallelReadOnlyTools int

	// maxExitPayloadBytes is the byte cap for the raw agent_exit arguments (always > 0 after normalization):
	// normalization happens once at construction; the planner and the custom agent path read the same value.
	maxExitPayloadBytes int

	// toolResultMaxTokens is the write-side token budget for a single tool result ([agent] tool_result_max_tokens).
	// Unlike the field above, **0 is meaningful (no limit)**, so it is not normalized here: the default 4000 is
	// already applied by config validate() based on key presence, and folding it again would make "explicitly off" impossible.
	toolResultMaxTokens int

	// maxDelegationsPerTurn caps how many delegate_* calls can really be started in one turn
	// ([agent] max_delegations_per_turn). Same convention as toolResultMaxTokens: **0 is meaningful
	// ** (no limit), so it is not normalized here — the default is 0 and equals the old behaviour. Negative values are
	// already rejected in config validate() and never reach runtime.
	maxDelegationsPerTurn int

	maxParallelDelegations int

	// delegateQueueTimeout is the queue cap for one delegate_* call on a concurrency slot (always > 0 after normalization):
	// a timeout only fails that one queued call back to the model; running delegations are unaffected.
	delegateQueueTimeout time.Duration

	EnhancedCommanderCfg config.EnhancedCommanderConfig
	thinkLink            *thinklink.Store
	taskID               string
	resumedTask          bool

	pendingResumption *DelegationStop
	boardID           string
}

func (a *DirectorAgent) skillCatalog() string {
	if s := skillCatalogFor("director", a.external.Skills); s != "" {
		return "\n\n" + s
	}
	return ""
}

func (a *DirectorAgent) mcpStatusLine() string {
	if a.external.Status == nil || !config.MCPEnabled() || !config.GlobalMCP().StatusLine {
		return ""
	}
	line := strings.TrimSpace(a.external.Status())
	if line == "" {
		return ""
	}
	return "\n\n## MCP servers\n" + line
}

type DirectorAgentParams struct {
	Formatter   PromptFormatter
	Publisher   EventBus
	Env         Env
	Files       FileToolSet
	Search      SearchToolSet
	Sys         SysToolSet
	Edit        EditToolSet
	Flow        FlowToolSet
	Thinker     Thinker
	MicroAgent  MicroAgentRunner
	DeepThinker DeepThinker
	Repo        RepoToolSet
	Guard       *tools.WorkspaceGuard
	RepoCtx     RepoContextStore
	LLM         llm.Engine

	RepoAgent    *RepoAgent
	CodingAgent  *CodingAgent
	ChatAgent    *ChatAgent
	DevOpsAgent  *DevOpsAgent
	BrowserAgent *BrowserAgent

	// PlasmaGenerator is the generator (nil = unavailable, degrades). The type is narrowed to a single Generate:
	// the assembly layer passes *PlasmaTrampoline and tests pass a fake — neither needs a subprocess.
	PlasmaGenerator plasmaGenerator
	// PlasmaUnavailable is the degradation reason decided at assembly time (feeds Skipped and the error text when the generator is nil).
	PlasmaUnavailable string
	// PlasmaStore is the artifact store (nil => config.PlasmaStoreDir()).
	PlasmaStore *plasma.Store
	// PlasmaFixtureRunner is the 5a executor (nil => a zero PlasmaFixtureRunner, same shape as the CLI).
	PlasmaFixtureRunner plasma.FixtureRunner
	// PlasmaMaxLoadedAgents is the load budget (0 => read [plasma] max_loaded_agents).
	// The explicit parameter exists for the same reason as PlasmaStore: tests must pin "budget 1" without touching global config.
	PlasmaMaxLoadedAgents int
	// UserConfirm is the user confirmation channel for upgrade approval (nil => privileged Agents are never allowed, with a readable reason).
	UserConfirm UserConfirmer

	MaxSteps       int
	DisabledAgents map[string]bool
	MetaRetryCount int
	Config         config.Config
	LLMClient      *llm.Client

	Blueprint *BlueprintView

	External External
}

func NewDirectorAgent(p DirectorAgentParams) *DirectorAgent {
	adapterCfg := director.DefaultRecoveryConfig()
	adapterCfg.MaxRetries = p.MaxSteps
	adapterCfg.CircuitBreakerThreshold = p.Config.LLM.CircuitBreakerThreshold
	adapterCfg.CircuitBreakerResetTimeout = p.Config.LLM.CircuitBreakerResetTimeout
	adapterCfg.LLMRetries = p.Config.LLM.StepRetries

	// Effective LLM call timeout: global runtime value > [llm] timeout > program default — the same
	// precedence chain as currentLLMTimeout(), resolved once at construction and shared by llmTimeout and the delegate idle
	// derivation. The idle derivation must read this "effective value", not the raw p.Config.LLM.Timeout:
	// with [llm] timeout unset the raw value is 0 and DeriveDelegateIdleTimeout(0) takes the 5m fallback → 10m,
	// which equals the real 10m single-call budget, making the idle threshold meaningless (long reasoning gets killed).
	effectiveLLMTimeout := func() time.Duration {
		if t := config.GlobalLLMTimeout(); t > 0 {
			return t
		}
		if p.Config.LLM.Timeout > 0 {
			return p.Config.LLM.Timeout
		}
		return config.DefaultLLMCallTimeout
	}()

	self := &DirectorAgent{
		BaseAgent:    BaseAgent{LLM: p.LLM, Publisher: p.Publisher},
		RepoAgent:    p.RepoAgent,
		CodingAgent:  p.CodingAgent,
		ChatAgent:    p.ChatAgent,
		DevOpsAgent:  p.DevOpsAgent,
		BrowserAgent: p.BrowserAgent,
		plasmaGen:    p.PlasmaGenerator,
		plasmaWhy:    p.PlasmaUnavailable,
		plasmaStore:  p.PlasmaStore,
		plasmaRunner: p.PlasmaFixtureRunner,
		execConfigs:  make(map[string]plasma.ExecutorConfigView),
		plasmaAgents: make(map[string]plasmaAgentInfo),

		plasmaMaxLoadedAgents: p.PlasmaMaxLoadedAgents,
		userConfirm:           p.UserConfirm,
		promptFmt:             p.Formatter,
		env:                   p.Env,
		files:                 p.Files,
		search:                p.Search,
		sys:                   p.Sys,
		edit:                  p.Edit,
		flow:                  p.Flow,
		thinker:               p.Thinker,
		microAgent:            p.MicroAgent,
		deepThinker:           p.DeepThinker,
		guard:                 p.Guard,
		repoCtx:               p.RepoCtx,
		maxSteps:              p.MaxSteps,
		metaRetryCount:        p.MetaRetryCount,
		metaHandler:           director.NewMetaAgentHandler(),
		adapter:               NewDirectorAdapter(true, adapterCfg),
		llmClient:             p.LLMClient,
		blueprint:             p.Blueprint,
		external:              p.External,

		llmTimeout: effectiveLLMTimeout,

		delegateIdleTimeout: func() time.Duration {
			if p.Config.Agent.DelegateIdleTimeout > 0 {
				return p.Config.Agent.DelegateIdleTimeout
			}
			// The input is the runtime effective LLM timeout (not the raw config value): with the default [llm] timeout
			// it derives max(10m, 10m+5m) = 15m instead of the degraded 10m.
			return config.DeriveDelegateIdleTimeout(effectiveLLMTimeout)
		}(),
		// The three-state total cap (>0 uses the configured value / <0 explicitly disables, folded to 0 / ==0 fills in the 20m default) is
		// resolved in one place, resolveDelegateTotalTimeout, so the criteria are not scattered across construction.
		delegateTotalTimeout: resolveDelegateTotalTimeout(p.Config.Agent.DelegateTotalTimeout),

		maxParallelReadOnlyTools: NormalizeMaxParallelReadOnlyTools(p.Config.Agent.MaxParallelReadOnlyTools),

		maxExitPayloadBytes: NormalizeMaxExitPayloadBytes(p.Config.Agent.MaxExitPayloadBytes),

		toolResultMaxTokens: p.Config.Agent.ToolResultMaxTokens,

		maxDelegationsPerTurn: p.Config.Agent.MaxDelegationsPerTurn,

		maxParallelDelegations: NormalizeMaxParallelDelegations(p.Config.Agent.MaxParallelDelegations),

		delegateQueueTimeout: NormalizeDelegateQueueTimeout(p.Config.Agent.DelegateQueueTimeout),

		EnhancedCommanderCfg: p.Config.EnhancedCommander,

		thinkLink: thinklink.NewStore(0),
	}

	self.disabledAgents = p.DisabledAgents

	if self.boardID == "" {
		self.boardID = blackboard.GenerateAdhocID()
	}

	self.compressor = compression.NewContextCompressor(p.LLM, self.Name(), self.thinkLink)

	if self.env != nil {
		SetProjectPathProvider(self.env.ProjectPath)
	}

	self.rebuildSurface()
	// Load-time wiring (§6.5): store → metaHandler + tool surface. Must come **after** rebuildSurface —
	// registerCustomAgent appends to "the current Surface", and rebuildSurface replaces that whole thing.
	// Every later rebuildSurface re-attaches these specs from metaHandler (see rebuildSurface).
	self.loadPlasmaAgents(self.plasmaMaxLoadedAgents)

	defs := self.surface.Defs()
	names := make([]string, 0, len(defs))
	for _, td := range defs {
		names = append(names, td.Function.Name)
	}
	slog.Info("Director tool definitions initialized",
		"hash", tools.ComputeToolDefsHash(defs),
		"tool_count", len(defs),
		"tool_names", names)

	return self
}

func (a *DirectorAgent) routeCtx(ctx context.Context, agentName, task string) context.Context {
	if a.llmClient == nil {
		return ctx
	}
	r := a.llmClient.GetRouter()
	if !r.Enabled() {
		return ctx
	}

	if a.llmClient.HasAgentOverride(agentName) {
		return ctx
	}
	baseline := r.BaselineOf(agentName)
	tier := r.Classify(ctx, task, baseline)
	ctx = llm.WithTier(ctx, tier)
	if a.Publisher != nil {
		a.Publisher.Publish("model_routed", map[string]interface{}{
			"agent":    agentName,
			"tier":     tier.String(),
			"model":    r.ModelFor(tier),
			"score":    r.ScoreFor(tier),
			"baseline": baseline.String(),
		}, a.Name())
	}
	return ctx
}

func (a *DirectorAgent) Name() string {
	return "Director"
}

func (a *DirectorAgent) routingEngine(agentName string) llm.Engine {
	if a.llmClient == nil {
		return nil
	}
	return llm.NewRoutingEngine(a.llmClient, agentName)
}

func (a *DirectorAgent) refreshSubAgentEngines() {
	if a.RepoAgent != nil {
		if e := a.routingEngine("repo"); e != nil {
			a.RepoAgent.LLM = e
		}
	}
	if a.CodingAgent != nil {
		if e := a.routingEngine("coding"); e != nil {
			a.CodingAgent.LLM = e
		}
	}
	if a.ChatAgent != nil {
		if e := a.routingEngine("chat"); e != nil {
			a.ChatAgent.LLM = e
		}
	}
	if a.DevOpsAgent != nil {
		if e := a.routingEngine("devops"); e != nil {
			a.DevOpsAgent.LLM = e
		}
	}
	if a.BrowserAgent != nil {
		if e := a.routingEngine("browser"); e != nil {
			a.BrowserAgent.LLM = e
		}
	}
}

func (a *DirectorAgent) currentLLMTimeout() time.Duration {
	if t := config.GlobalLLMTimeout(); t > 0 {
		return t
	}
	if a.llmTimeout > 0 {
		return a.llmTimeout
	}
	return config.DefaultLLMCallTimeout
}

func (a *DirectorAgent) executeCustomAgent(ctx context.Context, ca *CustomAgent, surface *tools.Surface, task string) (string, error) {
	systemPrompt := a.promptFmt.FormatPrompt(ca.SystemPrompt)

	cfg := DefaultExecutorConfig()
	cfg.MaxParallelReadOnlyTools = a.maxParallelReadOnlyTools
	cfg.MaxExitPayloadBytes = a.maxExitPayloadBytes
	cfg.ToolResultMaxTokens = a.toolResultMaxTokens
	cfg.SystemPrompt = systemPrompt
	cfg.UserInput = task
	cfg.Surface = surface
	cfg.LLM = a.LLM
	cfg.Publisher = a.Publisher
	cfg.AgentName = ca.DisplayName
	// Execution parameters come from bundle.runtime (LinkPlan.Config), no longer hard-coded: a fixed MaxSteps=15 would make
	// the step-budget fixture pass forever and make "plasma decides the runtime" an empty promise.
	//
	// With no plan (an Agent from the old registerCustomAgent path) the **whole set falls back** to the historic values
	// rather than applying a zero view: view.StopOnFinish defaults to false, so applying it would stop agent_exit from
	// terminating the loop (case: TestCustomAgentDelegateTool_FinishTerminates goes from 1 LLM call to 2).
	planCfg, fromPlan := a.executorConfigFor(ca.Name)
	if fromPlan {
		applyExecutorConfig(&cfg, planCfg, a.currentLLMTimeout())
	} else {
		slog.Warn("custom agent 没有 plasma 装配计划，回落历史执行参数",
			"agent", ca.Name, "max_steps", defaultCustomAgentMaxSteps, "stop_on_finish", true)
		cfg.MaxSteps = defaultCustomAgentMaxSteps
		cfg.StopOnFinish = true
		cfg.LLMTimeout = a.currentLLMTimeout()
	}

	if rolloutWriter := a.createRolloutWriter(ctx, ca.DisplayName, task); rolloutWriter != nil {
		defer rolloutWriter.Close()
		ctx = memory.WithRolloutWriter(ctx, rolloutWriter)
	}

	result, err := RunAgentLoop(ctx, cfg)
	if err != nil {
		return "", err
	}

	agentResult := FinalizeResultFull(ca.DisplayName, task, result)
	// The executor of the custom branch is ca.Name (the plasma snake name, matching the delegate_ suffix):
	// telemetry groups by this name, and deriving it from the tool name would book delegate_meta's first run under "meta".
	recordDelegationOutcomeFor(ctx, ca.Name, agentResult)

	noteRef := a.writeDelegateNote(ca.Name, "delegate_"+ca.Name, task, agentResult, nil)
	recordDelegationNoteRef(ctx, noteRef)
	return result.Text, nil
}

// applyExecutorConfig applies plasma's runtime view onto ExecutorConfig.
//
// Three guards; missing any of them turns "the config was read but had no effect" into a silent bug:
//   - MaxSteps <=0 → fall back to 15: 0 would stop the loop at once (an empty field from the generator means the Agent does nothing);
//   - LLMTimeout <=0 → use the global timeout the caller passed: 0 counts as "no timeout" and decouples from [llm] timeout;
//   - found=false (a CustomAgent on the old path) → keep the whole historic set and warn,
//     **never** silently use zero values — that is exactly what the two guards above prevent.
func applyExecutorConfig(cfg *ExecutorConfig, view plasma.ExecutorConfigView, fallbackTimeout time.Duration) {
	if view.MaxSteps <= 0 {
		view.MaxSteps = defaultCustomAgentMaxSteps
	}
	if view.LLMTimeout <= 0 {
		view.LLMTimeout = fallbackTimeout
	}
	cfg.MaxSteps = view.MaxSteps
	cfg.StopOnFinish = view.StopOnFinish
	cfg.LLMTimeout = view.LLMTimeout
	if view.MaxParallelReadOnlyTools > 0 {
		cfg.MaxParallelReadOnlyTools = NormalizeMaxParallelReadOnlyTools(view.MaxParallelReadOnlyTools)
	}
	// Only the two knobs the bundle declares are overwritten: the other compression.Options fields (Threshold/
	// UltimateEnabled…) come from DefaultExecutorConfig, and replacing the whole struct would zero them.
	cfg.Compression.Enabled = view.CompressionEnable
	if view.KeepToolResultTokens > 0 {
		cfg.Compression.KeepTokens = view.KeepToolResultTokens
	}
}

// defaultCustomAgentMaxSteps is the fallback step count when there is "no plan", equal to the historic hard-coded value.
// It now only serves the old path (CustomAgent before P9a) and is not a tunable.
const defaultCustomAgentMaxSteps = 15

func (a *DirectorAgent) injectSubAgentMemory(result AgentResult, toolCallID string, toolName string) {
	if a.currentMemory == nil {
		return
	}

	if result.Text != "" {
		metadata := map[string]interface{}{
			"type":      "sub_agent_summary",
			"tool":      toolName,
			"msg_count": len(result.Memory),
		}
		if result.ArtifactRef != nil {
			metadata["artifact_id"] = result.ArtifactRef.ID
		}
		summaryMsg := memory.ChatMessage{
			Type:       memory.MessageTypeAssistant,
			Content:    FormatForDirector(toolName, result, "", 0),
			Timestamp:  time.Now(),
			GroupID:    fmt.Sprintf("%s_summary_%d", toolName, time.Now().UnixNano()),
			ParentID:   toolCallID,
			IsSubAgent: true,
			Metadata:   metadata,
		}

		a.currentMemory.Append(summaryMsg)
	}

}

func (a *DirectorAgent) SetBoardScope(sessionID, taskID string) {
	a.taskID = taskID
	switch {
	case sessionID != "":
		a.boardID = blackboard.SanitizeBoardID(sessionID)
	case taskID != "":
		a.boardID = blackboard.SanitizeBoardID(taskID)
	}
}

func (a *DirectorAgent) SetResumedTask(resumed bool) {
	a.resumedTask = resumed
}

func (a *DirectorAgent) SetPendingResumptionOpt(stop *DelegationStop) {
	a.pendingResumption = stop
}

func (a *DirectorAgent) createRolloutWriter(ctx context.Context, agentName, task string) *memory.RolloutWriter {
	projectID := a.computeProjectID()

	writer, err := memory.NewRolloutWriter(agentName, a.taskID, projectID)
	if err != nil {
		slog.Warn("Rollout: failed to create writer, continuing without rollout logging",
			"agent", agentName,
			"error", err,
		)
		return nil
	}

	writer.SetBoardID(a.boardID)
	writer.SetDelegation(memory.DelegationIDFrom(ctx), memory.RolloutSessionIDFrom(ctx))
	// trace coordinates (design doc §7 #9): only this point holds ctx, so the same convention as the board/delegation —
	// bind once, WriteSessionMeta fills the rest. With telemetry off / no span, TraceID returns "", SetTraceID ignores it,
	// so the omitempty field is not written to SessionMeta (byte-identical to before).
	writer.SetTraceID(telemetry.TraceID(ctx))

	slog.Debug("Rollout: writer created for delegate agent",
		"agent", agentName,
		"file", writer.FilePath(),
	)

	return writer
}

func (a *DirectorAgent) computeProjectID() string {
	return director.ComputeProjectID(a.env.ProjectPath())
}

type delegationOutcome struct {
	result AgentResult
	// agent is the Agent name that **really executes this delegation** (plasma snake name, matching the tool name suffix).
	// Only the custom branch sets it: the executor of `delegate_meta` is the Agent it just generated, not "meta" —
	// deriving it from the tool name would book one security_auditor's steps/tokens under "meta", while scoring
	// groups by that name (ADR-6). Empty string = derive from the tool name (built-in delegation).
	agent string
	// noteRef is the note reference written by this delegation (empty when the blackboard is off). It travels with the outcome
	// instead of a Director field: under parallel delegation that field would mix up entries (same reason as result).
	noteRef string
	has     bool
}

type delegationOutcomeKey struct{}

func withDelegationOutcome(ctx context.Context) (context.Context, *delegationOutcome) {
	o := &delegationOutcome{}
	return context.WithValue(ctx, delegationOutcomeKey{}, o), o
}

func recordDelegationOutcome(ctx context.Context, result AgentResult) {
	o, ok := ctx.Value(delegationOutcomeKey{}).(*delegationOutcome)
	if !ok || o == nil {
		return
	}
	o.result, o.has = result, true
}

// recordDelegationOutcomeFor is the custom-branch version: it also records the **executor** name.
//
// Why it cannot be skipped: when `delegate_meta`'s ad.Call returns, outcome.result is the result of the Agent it just
// generated and ran. Deriving the agent from the tool name would record "meta", so the ledger would show
// "meta ran 1 step and spent N tokens" — yet meta has no LLM loop (it only drives the generator).
func recordDelegationOutcomeFor(ctx context.Context, agent string, result AgentResult) {
	o, ok := ctx.Value(delegationOutcomeKey{}).(*delegationOutcome)
	if !ok || o == nil {
		return
	}
	o.result, o.agent, o.has = result, agent, true
}

// recordDelegationNoteRef records the note reference (called after writeDelegateNote).
// A separate function from result because the note is written after the result is taken, and "result ready, note not written" is a valid state.
func recordDelegationNoteRef(ctx context.Context, ref string) {
	o, ok := ctx.Value(delegationOutcomeKey{}).(*delegationOutcome)
	if !ok || o == nil {
		return
	}
	o.noteRef = ref
}

func (a *DirectorAgent) applyEnhancedCommander(
	agentType string,
	task string,
	result AgentResult,
	err error,
	noteRef string,
	unresolvedCount int,
) (string, error) {
	if err != nil {
		return "", err
	}

	return FormatForDirector(agentType, result, noteRef, unresolvedCount), nil
}

func blackboardEnabled() bool {
	return blackboard.Enabled()
}

func parseContextRefs(raw interface{}) []string {
	arr, ok := raw.([]interface{})
	if !ok {
		return nil
	}
	refs := make([]string, 0, len(arr))
	for _, v := range arr {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			refs = append(refs, s)
		}
	}
	return refs
}

func (a *DirectorAgent) writeDelegateNote(agentName, toolName, task string, result AgentResult, runErr error) string {
	if !blackboardEnabled() || a.boardID == "" {
		return ""
	}

	var abandoned *pause.AbandonedError
	if errors.As(runErr, &abandoned) {
		return ""
	}
	status := blackboard.StatusOK
	if runErr != nil {
		status = blackboard.StatusError
	}
	var artifactIDs []string
	if result.ArtifactRef != nil {
		artifactIDs = []string{result.ArtifactRef.ID}
	}

	body := result.Deliverable
	if body == "" {
		body = result.Text
	}
	if result.BlueprintAccount != "" {
		body = strings.TrimRight(body, "\n") + "\n\n> [blueprint] " + result.BlueprintAccount + "\n"
	}
	handoff := result.Handoff
	if handoff == nil {
		handoff = &blackboard.Handoff{Conclusion: result.Summary, Status: status}
	} else if handoff.Status == "" {
		copied := *handoff
		handoff = &copied
		handoff.Status = status
	}
	noteRef, err := blackboard.WriteNote(blackboard.NoteInput{
		BoardID:     a.boardID,
		Agent:       agentName,
		Tool:        toolName,
		Task:        task,
		Summary:     handoff.Conclusion,
		Body:        body,
		ArtifactIDs: artifactIDs,
		Status:      status,
		Handoff:     *handoff,
	})
	if err != nil {
		slog.Warn("blackboard: failed to write note", "agent", agentName, "error", err)
		return ""
	}
	slog.Debug("blackboard: note written", "agent", agentName, "noteRef", noteRef, "boardID", a.boardID,
		"body_chars", utf8.RuneCountInString(body), "degraded", handoff.Degraded)
	return noteRef
}

func (a *DirectorAgent) BoardID() string {
	if !blackboardEnabled() {
		return ""
	}
	return a.boardID
}

func (a *DirectorAgent) boardIDForPlanner() string {
	return a.BoardID()
}

func (a *DirectorAgent) indexOpts() blackboard.IndexOptions {
	c := config.GlobalBlackboard()
	return blackboard.IndexOptionsFromConfig(c.IndexMaxNotes, c.IndexLineChars)
}

func (a *DirectorAgent) resolveOpts() blackboard.ResolveOptions {
	c := config.GlobalBlackboard()
	return blackboard.ResolveOptions{
		SummaryRunes: c.SummaryMaxRunes,
	}
}

func (a *DirectorAgent) WriteDelegateNote(agentName, toolName, task string, result AgentResult, runErr error) string {
	return a.writeDelegateNote(agentName, toolName, task, result, runErr)
}

func (a *DirectorAgent) PackDelegateTask(task string, params map[string]interface{}, targetAgent string) (string, int) {
	return a.packDelegateTask(task, params, targetAgent)
}

func (a *DirectorAgent) packDelegateTask(task string, params map[string]interface{}, targetAgent string) (packedTask string, unresolvedCount int) {
	bp := a.blueprint.ProseForTask(task)

	md := ""
	// The only injection criterion for local docs is targetAgent (moduleDocsExcludedTarget in module_docs.go, called only here).
	if a.env != nil && !moduleDocsExcludedTarget(targetAgent) {
		md = LocalDocsForTask(a.env.ProjectPath(), task)
	}

	if !blackboardEnabled() {
		return bp + md + task, 0
	}

	idx, _, err := blackboard.BuildIndex(a.boardID, a.indexOpts())
	if err != nil {
		slog.Debug("blackboard: index build failed", "board", a.boardID, "error", err)
	}

	refs := parseContextRefs(params["context_refs"])
	var packText string
	if len(refs) > 0 {
		pack := blackboard.ResolveRefs(a.boardID, refs, a.artifactInfo, a.resolveOpts())
		unresolvedCount = len(pack.Unresolved)
		packText = pack.Text()
		if packText == "" && unresolvedCount == 0 {
			slog.Debug("blackboard: refs resolved to an empty pack", "board", a.boardID, "refs", len(refs))
		}
	}

	if idx == "" && packText == "" {
		return bp + md + task, unresolvedCount
	}

	var b strings.Builder
	b.WriteString(bp)
	b.WriteString(md)
	if idx != "" {
		b.WriteString(idx)
		b.WriteString("\n\n")
	}
	if packText != "" {
		b.WriteString(packText)
		b.WriteString("\n---\n")
	}
	b.WriteString(task)

	slog.Debug("blackboard: delegate task packed", "board", a.boardID,
		"index", idx != "", "refs", len(refs), "unresolved", unresolvedCount,
		"chars", utf8.RuneCountInString(b.String()))
	return b.String(), unresolvedCount
}

func (a *DirectorAgent) artifactInfo(id string) (string, int, bool) {
	// LoadMeta: only Summary/CharCount are needed to render context_refs, so the whole body need not be decoded into memory.
	art, err := artifact.DefaultStore().LoadMeta(a.computeProjectID(), id)
	if err != nil {
		return "", 0, false
	}
	return art.Summary, art.CharCount, true
}

func convertToolCalls(tcs []llm.ToolCall) []memory.ToolCallData {
	var res []memory.ToolCallData
	for _, tc := range tcs {
		res = append(res, memory.ToolCallData{
			ID:   tc.ID,
			Type: tc.Type,
			Function: memory.ToolCallFunction{
				Name:      tc.Function.Name,
				Arguments: json.RawMessage(tc.Function.Arguments),
			},
		})
	}
	return res
}

var _ Agent = (*DirectorAgent)(nil)

var _ = director.NewPlanner

func (a *DirectorAgent) Run(ctx context.Context, input string) (AgentResult, error) {
	mem, _ := memory.GetConversationMemory(ctx)

	text, err := a.run(ctx, input, mem)

	var memHistory []memory.ChatMessage
	if mem != nil {
		memHistory = mem.GetMessages()
	}
	return AgentResult{Text: text, Memory: memHistory}, err
}

func toSubAgentMemory(result *AgentResult) *memory.SubAgentMemory {
	if result == nil {
		return nil
	}
	return &memory.SubAgentMemory{Text: result.Text, Memory: result.Memory}
}

var directorToolTimeout = 120 * time.Second

type directorToolRunner struct {
	agent *DirectorAgent
	state *director.RunState

	delegateSem chan struct{}

	// rollout is the Director's rollout writer for this turn (nil = disk logging off or a test).
	// It is only used to also write an event_msg for delegation lifecycle events: the event stream is "visible now", rollout is
	// "findable later", and the latter is what failed in the field (725 seconds with no new lines while waiting). A field not a parameter:
	// a dozen tests call newDirectorToolRunner(a, state) directly, and a new required parameter would rewrite them all.
	rollout *memory.RolloutWriter
}

func newDirectorToolRunner(a *DirectorAgent, state *director.RunState) *directorToolRunner {
	return &directorToolRunner{
		agent:       a,
		state:       state,
		delegateSem: newDelegatePool(NormalizeMaxParallelDelegations(a.maxParallelDelegations)),
	}
}

func (r *directorToolRunner) Specs() []llm.ToolDef {
	return r.agent.surfaceOrDefault().Defs()
}

func (r *directorToolRunner) Call(ctx context.Context, name string, argsJSON string, callID string) (out string, retErr error) {
	// execute_tool span (design doc §7 #4): every Director-side tool call goes through this single entry point,
	// delegate_* included — which naturally forms the execute_tool delegate_coding → invoke_agent coding
	// parent/child chain (the child span starts in delegateTo; the parent ctx is the span-carrying ctx passed down here).
	//
	// ctx is swapped for the span-carrying one at the entry: every cancelCtx / toolCtx below (queue wait, the delegate
	// activity timeout branch, the plain tool timeout branch) derives from it. Named returns + defer cover
	// every exit — this function has several returns (early return with no error, queue timeout, three timeout kinds, success)
	// and setting SetError at each point would surely miss one; with telemetry off the span is nil and *Span methods are nil-receiver safe.
	toolStart := time.Now()
	ctx, span := genai.StartExecuteTool(ctx, name)
	defer span.End()
	defer func() {
		genai.RecordExecuteToolDuration(name, time.Since(toolStart).Seconds())
		genai.IncToolCalls("director")
		if retErr != nil {
			span.SetError(retErr)
		}
		// Opt-in tool call content (design doc §9; only recorded at the full content level, off by default):
		// same shape as runToolCall in executor.go — the arguments are in scope and the result is the named return out,
		// so it lives in this defer that covers every exit, before span.End() (defers are LIFO).
		genai.AttachToolCall(span, genai.ToolCallContent{
			ID:        callID,
			Arguments: argsJSON,
			Result:    out,
		})
	}()

	a := r.agent

	ad, state := a.resolveTool(name)
	if state == tools.StateUnknown || ad == nil {
		return fmt.Sprintf("Tool %s not found", name), nil
	}

	if state == tools.StateColdKnown {
		schema, _ := a.surfaceOrDefault().Materialize([]string{name})
		return fmt.Sprintf("Error: schema for %s was not loaded. Full schema:\n%s\nRetry the call now with these parameters.", name, schema), nil
	}

	if strings.HasPrefix(ad.Name(), "delegate_") {
		agentName := strings.TrimPrefix(ad.Name(), "delegate_")
		LogDelegateCall(ad.Name(), agentName, argsJSON)
	}

	toolTimeout := directorToolTimeout
	isDelegate := strings.HasPrefix(name, "delegate_")

	if isDelegate {
		// Reaching the queue limit fails only this call (qErr becomes an
		// "Error: delegate queue timeout: ..." tool result back to the model via the planner err channel) — running
		// delegations are not cancelled; they finish and their results remain usable.
		// While queued, a status_update heartbeat is sent every delegateQueueHeartbeatInterval so the timeline row
		// can show "waiting for a slot" progress (before, a full pool was completely silent and looked stuck).
		target := strings.TrimPrefix(ad.Name(), "delegate_")
		release, qErr := acquireDelegateSlot(ctx, r.delegateSem, a.delegateQueueTimeout, func(waited time.Duration) {
			if a.Publisher == nil {
				return
			}
			_ = a.Publisher.Publish(llm.StatusUpdateEventType,
				llm.DelegateQueueStatusPayload(target, ad.Name(), waited), "director")
		})
		if qErr != nil {
			return "", qErr
		}
		defer release()
	}
	cancelCtx, cancelCtxCancel := context.WithCancel(ctx)

	cancelCtx, outcome := withDelegationOutcome(cancelCtx)
	toolCtx := cancelCtx
	toolCancel := cancelCtxCancel
	switch {
	case isInteractiveUserTool(name):
	case isDelegate:

		cancelCtx = memory.WithDelegationID(cancelCtx, callID)
		toolCtx, toolCancel = activity.WithIdleTimeout(cancelCtx, activity.Options{
			IdleTimeout:  a.delegateIdleTimeout,
			TotalTimeout: a.delegateTotalTimeout,
		})
	default:
		toolCtx, toolCancel = context.WithTimeout(cancelCtx, toolTimeout)
	}

	// Delegation lifecycle (P1-B): the stretch between getting a slot and the sub-agent's first model_info is
	// completely silent (that is where the 725-second rollout gap came from). Three things are added here:
	// delegate_started (it really started), a status_update(phase=delegate_running) every 30s,
	// and delegate_finished on success/error/cancel/panic.
	//
	// The position is "after getting the slot, before ad.Call": a queue failure (qErr already returned) should not report started,
	// the queue phase is still covered by the delegate_queue heartbeat — the two join end to end, so the UI never goes blank between waiting and running.
	var (
		delegateStart  time.Time
		delegateTarget string
		delegateResult string
		delegateErr    error
	)
	if isDelegate {
		delegateTarget = strings.TrimPrefix(ad.Name(), "delegate_")
		delegateStart = time.Now()
		r.emitDelegateStarted(delegateTarget, ad.Name(), callID, len(argsJSON))
		// stop blocks until the heartbeat goroutine really exits and is idempotent: defer it so the panic unwinding path reaches it too.
		stopDelegateHeartbeat := startDelegateRunningHeartbeat(ctx, a.Publisher, delegateTarget, ad.Name(), delegateRunningHeartbeatInterval)
		defer stopDelegateHeartbeat()
		// The closing event goes through defer: normal return, error return and panic unwinding must each have exactly one
		// delegate_finished, otherwise that timeline row stays "running" forever.
		// LIFO order = send finished → stop heartbeat → release slot (release registered first): a waiter will not
		// see the slot free before we have sent finished.
		defer func() {
			rec := recover()
			kind := llm.DelegateOutcomeSuccess
			// stop_kind only takes the value the outcome really carries; write unknown when it is missing,
			// never guess (the StopKind enum is the built-in sub-agent vocabulary, see memory.StopKind*).
			stopKind := llm.DelegateStopKindUnknown
			if outcome != nil && outcome.has && outcome.result.StopKind != "" {
				stopKind = outcome.result.StopKind
			}
			switch {
			case rec != nil:
				kind = llm.DelegateOutcomePanic
			case delegateErr != nil:
				kind = llm.DelegateOutcomeError
				if ctx.Err() != nil || errors.Is(delegateErr, context.Canceled) {
					kind = llm.DelegateOutcomeCancelled
				}
			}
			r.emitDelegateFinished(delegateTarget, ad.Name(), callID,
				time.Since(delegateStart), len(delegateResult), kind, stopKind)
			if rec != nil {
				panic(rec)
			}
		}()
	}
	toolResult, err := ad.Call(toolCtx, argsJSON)
	delegateResult, delegateErr = toolResult, err
	cancelCtxCancel()
	toolCancel()

	if outcome != nil && outcome.has {
		a.injectSubAgentMemory(outcome.result, callID, name)
		r.state.SetPendingSubAgentMemory(toSubAgentMemory(&outcome.result))
		a.emitDelegationMetrics(name, callID, outcome.noteRef, outcome.agent, err, outcome.result)
	}

	if strings.HasPrefix(ad.Name(), "delegate_") {
		r.state.RecordDelegation(err == nil)
	}

	if err != nil {
		cause := context.Cause(toolCtx)
		var idleErr *activity.IdleTimeoutError
		var totalErr *activity.TotalTimeoutError
		switch {
		case errors.As(cause, &idleErr):
			return "", fmt.Errorf("tool execution timed out (idle): %w", idleErr)
		case errors.As(cause, &totalErr):
			return "", fmt.Errorf("tool execution timed out (total): %w", totalErr)
		case errors.Is(err, context.DeadlineExceeded):
			return "", fmt.Errorf("tool execution timed out after %d seconds", int(toolTimeout.Seconds()))
		}
		return "", err
	} else if ad.Name() == "delegate_repo" {
		if psm := r.state.PendingSubAgentMemory; psm != nil {
			a.repoCtx.Set(psm.Text)
		} else {
			var summary string
			if uerr := json.Unmarshal([]byte(toolResult), &summary); uerr == nil {
				a.repoCtx.Set(summary)
			} else {
				a.repoCtx.Set(toolResult)
			}
		}
	}
	return toolResult, nil
}

func (a *DirectorAgent) run(ctx context.Context, input string, mem *memory.ConversationMemory) (string, error) {
	resumedTask := a.resumedTask
	a.resumedTask = false

	pending := a.pendingResumption
	a.pendingResumption = nil

	a.rebuildSurface()

	a.currentMemory = mem
	defer func() { a.currentMemory = nil }()

	if a.llmClient != nil {
		a.LLM = a.routingEngine("director")
		a.refreshSubAgentEngines()
	}

	state := &director.RunState{
		MaxSteps:              a.maxSteps,
		HasDelegated:          false,
		NonDelegationPrompts:  0,
		DelegationAttempts:    0,
		PendingSubAgentMemory: nil,
	}

	prompts := func(ctx context.Context, in director.PromptInput) (string, error) {
		// Concatenation order = stable → volatile. The prefix cache invalidates per section, so the most volatile section must come last:
		// customAgentPromptSection changes as soon as one plasma Agent is registered or loaded, and
		// placing it in the middle would invalidate the blueprint / skills / mcp caches together.
		systemPrompt := a.promptFmt.FormatPrompt(directorPrompt)
		if a.surface != nil {
			if catalog := a.surface.Catalog(); catalog != "" {
				systemPrompt += "\n\n" + catalog
			}
		}

		systemPrompt += a.blueprint.Resident()

		systemPrompt += a.skillCatalog()
		systemPrompt += a.mcpStatusLine()
		systemPrompt += a.customAgentPromptSection()
		return systemPrompt, nil
	}

	var directorRolloutWriter *memory.RolloutWriter
	if rw := a.createRolloutWriter(ctx, "director", input); rw != nil {
		directorRolloutWriter = rw

		ctx = memory.WithRolloutSessionID(ctx, rw.SessionID())
		defer func() {
			if directorRolloutWriter != nil {
				directorRolloutWriter.Close()
			}
		}()
	}

	toolRunner := newDirectorToolRunner(a, state)
	// The rollout channel is only used to leave an event_msg for delegation lifecycle events (P1-B); nil = disk logging off.
	toolRunner.rollout = directorRolloutWriter

	var recovery *director.RecoveryHandler
	var metrics *director.MetricsCollector
	if a.adapter != nil {
		recovery = a.adapter.recovery
		metrics = a.adapter.metrics
	}

	cfg := director.PlannerConfig{
		LLM:                a.LLM,
		Publisher:          a.Publisher,
		Journal:            a.thinkLink,
		Rollout:            directorRolloutWriter,
		Tools:              toolRunner,
		Prompts:            prompts,
		Compressor:         a.compressor,
		MaxSteps:           a.maxSteps,
		LLMTimeout:         a.currentLLMTimeout(),
		Recovery:           recovery,
		Metrics:            metrics,
		NormalizeMessages:  validateAndRepairToolCallPairs,
		EstimateTokensFn:   tokenutil.EstimateTokens,
		ConvertToolCallsFn: convertToolCalls,
		Compression:        compressionOptionsFromConfig(a.EnhancedCommanderCfg),
		ToolTimeout:        120 * time.Second,

		MaxParallelReadOnlyTools: a.maxParallelReadOnlyTools,
		IsParallelizableTool:     a.isToolParallelizable,
		MaxExitPayloadBytes:      a.maxExitPayloadBytes,
		ToolResultMaxTokens:      a.toolResultMaxTokens,
		MaxDelegationsPerTurn:    a.maxDelegationsPerTurn,
		ProjectID:                a.plannerProjectID(),
		BoardID:                  a.boardIDForPlanner(),

		// For forensic evidence of the session-start config snapshot (not used in any decision): config path visibility is not guaranteed,
		// and "explicitly disabling compression" must be recorded separately from "enabled by default".
		ConfigPath:                    a.loadedConfigPath(),
		CompressionExplicitlyDisabled: a.EnhancedCommanderCfg.ContextCompressionExplicitlyDisabled(),
	}

	planner := director.NewPlanner(cfg, state)

	var resumption *director.Resumption
	if pending != nil && config.ResumeEnabled() {
		resultText, degraded := a.resumeDelegation(ctx, *pending)
		resumption = &director.Resumption{
			DelegationID: pending.DelegationID,
			ToolName:     pending.ToolName,
			AgentName:    pending.AgentName,
			RolloutPath:  pending.ChildRolloutPath,
			Result:       resultText,
			Degraded:     degraded,
		}
	}

	result, err := planner.Run(ctx, director.PlanInput{
		Input:             input,
		Mem:               mem,
		TaskID:            a.taskID,
		Resumed:           resumedTask,
		PendingResumption: resumption,
	})
	a.carryOverMaterialized()
	return result.Text, err
}

// plannerProjectID is the key the planner's write-side gate uses for tool-output artifacts, same source as
// read_artifact (computeProjectID → director.ComputeProjectID(env.ProjectPath)). When env is missing
// (some tests build a DirectorAgent directly) it falls back to an empty string → ComputeProjectID("") == "default",
// which still matches the directory computed by the read side when nothing is injected.
func (a *DirectorAgent) plannerProjectID() string {
	if a.env == nil {
		return ""
	}
	return a.computeProjectID()
}

// loadedConfigPath is the config file path actually loaded in this run. The only runtime truth is llm.Client.ConfigPath
// (written by main at startup); when the client is missing (some tests build a DirectorAgent directly) it returns "" to mean not visible.
func (a *DirectorAgent) loadedConfigPath() string {
	if a.llmClient != nil {
		return a.llmClient.ConfigPath
	}
	return ""
}

func (a *DirectorAgent) resolveTool(name string) (*tools.Adapter, tools.ToolState) {
	if a.surface == nil {
		return nil, tools.StateUnknown
	}
	return a.surface.Lookup(name)
}

func (a *DirectorAgent) isToolParallelizable(name string) bool {
	return toolCallIsParallelizable(a.surface, name)
}

func (a *DirectorAgent) applyEmergencyCompression(ctx context.Context, messages []llm.Message, threshold int) ([]llm.Message, *compression.EmergencyCompressionStats) {
	return a.compressor.ApplyEmergency(ctx, messages, threshold, a.currentMemory)
}

type UltimateCompressionStats = compression.UltimateCompressionStats

func (a *DirectorAgent) applyUltimateCompression(messages []llm.Message, threshold int) ([]llm.Message, *UltimateCompressionStats) {
	return a.compressor.ApplyUltimate(messages, threshold, a.currentMemory)
}

func validateAndRepairToolCallPairs(messages []llm.Message) []llm.Message {
	result := make([]llm.Message, 0, len(messages))

	for i := 0; i < len(messages); i++ {
		msg := messages[i]

		if msg.Role == llm.RoleAssistant && len(msg.ToolCalls) > 0 {
			expectedIDs := make(map[string]bool, len(msg.ToolCalls))
			for _, tc := range msg.ToolCalls {
				expectedIDs[tc.ID] = true
			}

			matchedResponses := make(map[string]llm.Message)
			j := i + 1
			for j < len(messages) {
				next := messages[j]
				if next.Role == llm.RoleTool && next.ToolCallID != "" {
					if expectedIDs[next.ToolCallID] {
						matchedResponses[next.ToolCallID] = next
					}
					j++
				} else if next.Role == llm.RoleAssistant {
					break
				} else {
					break
				}
			}

			allResponsesPresent := len(matchedResponses) == len(msg.ToolCalls)

			if allResponsesPresent {
				result = append(result, msg)
				for _, tc := range msg.ToolCalls {
					if resp, ok := matchedResponses[tc.ID]; ok {
						result = append(result, resp)
					}
				}
			} else {
				missingIDs := make([]string, 0)
				for _, tc := range msg.ToolCalls {
					if _, ok := matchedResponses[tc.ID]; !ok {
						missingIDs = append(missingIDs, tc.ID)
					}
				}
				slog.Warn("Removing incomplete tool_call group due to context compression",
					"expected", len(msg.ToolCalls),
					"found", len(matchedResponses),
					"missing_ids", missingIDs,
				)
				if msg.Content != "" {
					preserved := msg
					preserved.ToolCalls = nil
					result = append(result, preserved)
				}
			}

			i = j - 1
			continue
		}

		if msg.Role == llm.RoleTool && msg.ToolCallID != "" {
			hasMatchingAssistant := false
			for k := len(result) - 1; k >= 0; k-- {
				if result[k].Role == llm.RoleAssistant && len(result[k].ToolCalls) > 0 {
					for _, tc := range result[k].ToolCalls {
						if tc.ID == msg.ToolCallID {
							hasMatchingAssistant = true
							break
						}
					}
					break
				}
				if result[k].Role == llm.RoleUser || result[k].Role == llm.RoleAssistant {
					break
				}
			}
			if !hasMatchingAssistant {
				slog.Warn("Removing orphan tool message (no matching assistant)",
					"tool_call_id", msg.ToolCallID,
				)
				continue
			}
		}

		result = append(result, msg)
	}

	result = llm.MergeConsecutiveAssistants(result)

	return result
}
