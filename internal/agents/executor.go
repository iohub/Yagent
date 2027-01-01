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

	// MaxExitPayloadBytes 是 agent_exit 原始参数的字节上限（见 exit_payload.go）。
	// 0 = 没配（由 NormalizeMaxExitPayloadBytes 折成默认 32 KiB），不是"关掉检查"。
	MaxExitPayloadBytes int

	// ToolResultMaxTokens 是单条工具结果进入 messages / history / rollout 前的 token 预算
	// （[agent] tool_result_max_tokens，默认见 toolresult.DefaultMaxTokens）。
	// 与上面那个字段的归一化方向相反：**0 = 不限制**（跳过闸门，保持旧行为），
	// 所以这里不做 Normalize —— 折成默认值会让"显式关掉"变成关不掉。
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

	// 以下三项是 ADR-13 的执行指标：只给遥测/评分与可观测性用，不进交付物。
	// Steps 是已完成步数；Usage 是本轮所有 LLM 调用的累加；StopKind 复用
	// memory.StopKind* 词表（rollout_types.go），不另造一套。
	Steps    int
	Usage    llm.TokenUsage
	StopKind string

	// MaxLLMCallMS 是本次 Run 内单次 LLM 调用的最大耗时（毫秒）。它回答"这次委派是不是
	// 卡在某个慢调用上"——Steps 与 Usage 都看不出这一点（一次 8 分钟的调用与八次 1 分钟
	// 的调用在总量上完全同形）。经 AgentResult → DelegationMetrics 进遥测账本。
	MaxLLMCallMS int64
}

const DefaultMaxParallelReadOnlyTools = 4

const MaxMaxParallelReadOnlyTools = 8

var defaultToolTimeout = 180 * time.Second

// toolHeartbeatInterval 是工具执行期间的 activity 心跳间隔。写成 var 只为让测试
// 把它调小（否则一条用例要等 30 秒）；<= 0 = 关闭心跳，语义见 startToolHeartbeat 的守卫。
var toolHeartbeatInterval = 30 * time.Second

var stepRetryBackoffBase = time.Second

// startToolHeartbeat 在工具执行期间周期性上报 activity 心跳，返回的函数停掉心跳
// 并等那条 goroutine 退出（调用方直接 defer）。
//
// 为什么需要它：一次认知类工具调用期间不产生任何 step，而 delegate 的空闲看门狗
// 只看"有没有心跳"——预算是 30 分钟时，工具会在 15 分钟的 idle 阈值处被杀掉，
// 表现是"模型明明还在生成，任务却说卡住了"。
// 心跳必须打在**父 ctx** 上：toolCtx 会在工具返回前后被取消，打在它上面等于什么都没续。
func startToolHeartbeat(ctx context.Context, toolName string) (stop func()) {
	// 间隔 <= 0 = 明确的"关掉心跳"语义，不是配置错误：调用方本来就可以选择不心跳
	// （短工具不需要续 idle），把它当错误只会逼调用方传一个魔法正数。守卫必须写在起
	// goroutine 之前：time.NewTicker 对非正间隔直接 panic，而这条 goroutine 经 supervise
	// 启动、panic 会被 recover 成一条 ERR —— 表现是"心跳静默消失、看门狗退回长工具被杀"，
	// 没有返回值、没有日志能让人把它和"没配心跳"区分开。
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
	// execute_tool span（设计文档 §7 #3）：入口就起，覆盖全部出口（解析不到 adapter、冷工具、
	// agent_exit 超限、真执行）。ctx 换成带 span 的那一份 —— 下面的 cancelCtx / toolCtx 全部
	// 由它派生，ad.Call 因此拿到 trace 坐标；并行批里每个元素各自一个兄弟 span（§6 要点 3）。
	//
	// startTime 提到入口（原本在 adapter 解析之后）：span 的起止与 logToolCall 的计时必须
	// 同源，两把尺子量同一段代码迟早对不上账。差值只是 resolveAdapter + 一次 Publish。
	startTime := time.Now()
	ctx, span := genai.StartExecuteTool(ctx, tc.Function.Name)
	defer span.End()
	// 命名返回值是为了这一层能覆盖所有出口（含早退与 execErr 那条）；遥测 off 时
	// genai/telemetry 全是 no-op、span 为 nil（*Span 方法 nil-receiver 安全）。
	toolAgent := executorAgentName(cfg.AgentName)
	defer func() {
		genai.RecordExecuteToolDuration(tc.Function.Name, time.Since(startTime).Seconds())
		genai.IncToolCalls(toolAgent)
		if retErr != nil {
			span.SetError(retErr)
		}
		// Opt-In 工具调用内容（设计文档 §9；只有内容档位 full 才落，默认 off）：
		// 放进这个 defer 是因为 runToolCall 有多个出口，而 toolResult 是命名返回值 ——
		// 到这里才知道最终结果。span.End() 在它之后才跑（defer 是 LIFO），属性落得进去。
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

	// agent_exit 的原始参数在**执行之前**卡一道：超限时连工具都不调（省下的正是那条把整份
	// 正文写进便签 / artifact / rollout 的路径），可执行的错误文本走下面的既有错误通道交回
	// 模型。execErr != nil 同时让 exitpolicy 不认领这次收尾（失败的那次 agent_exit 不算
	// 任务完成），模型下一轮看得见错误并自己把正文挪回 assistant 消息。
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
	// 工具执行期间续 activity 的 idle：deepthinking/design 的预算可以有 30 分钟，
	// 而这段时间没有任何 LLM step 心跳，delegate 的空闲看门狗会把"在等模型"判成"卡住了"。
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

// executorAgentName 把 ExecutorConfig.AgentName 归一化成 genai 的 agent 名低基数枚举。
//
// 内建子 Agent 的 cfg.AgentName 是展示名（Name() 返回 "Coding-Agent" / "Repo-Agent" …），
// 而 genai 白名单收的是委派目标名（"coding" / "repo" / …，与 delegateTargets() 同源）：
// 直接送 SanitizeAgentName 会把所有内建子 Agent 都归成 "custom"，工具调用数就分不出谁在
// 干活。归一化（"去后缀 + 小写" → 白名单兜底）已下沉到 genai.NormalizeAgentName ——
// internal/llm 的 agentNameOf 走的是同一个入口，两处不会再各自实现一份而漂移。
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

	// agent_exit 的载荷上限在这里归一化一次，覆盖所有装配点（含没接这根线的 plasma
	// custom agent）：0 折叠成默认 32 KiB，而不是"无上限"。硬约束 18 说的是"没有中心默认、
	// 漏接就静默少一套行为"——那正是这条归一化要挡的方向。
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
	// PTC 指导段：最后一节，且只在「画像用得上」+「工具面上真的有 ptc_run」时追加
	// （判据见 ptc_prompt.go）。返回 "" 时一字不加 —— 禁用 PTC / 缺 python3 的世界里
	// system prompt 必须与改动前逐字节相同，否则「关掉 PTC」会悄悄改掉全部 prompt 行为。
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
	// totalUsage 跨步累加；ADR-13 的遥测要"这次委派一共花了多少"。
	var totalUsage llm.TokenUsage
	// maxLLMCallMS 记本轮最慢的那一次 LLM 调用（毫秒）。写回用 defer 挂命名返回值：
	// 循环里有三处 ExecutorResult 字面量 return，逐个赋值必漏一处（漏了就是"那条
	// 收尾路径的 max_llm_call_ms 恒 0 且不报错"）。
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

	// 实时 steering：游标用邮箱当前值打底（本轮开始之前的历史消息不是"新指令"）。
	// 注入只同步 messages/history/rollout 三处，不碰 stopKind 与终止记账，
	// 也不进 ConversationMemory（executor 没有 memory）。注入点见 executor_steer.go。
	steer := newAgentSteering(ctx, &cfg, &messages, &history, writeRollout)

	// opts.StreamHandler 不在这里赋值：它必须带上**这一次调用**的 steering 游标快照，
	// 所以每一步在调 LLM 之前用 steer.streamHandler() 装一次（见下面的 attempt 循环）。
	// 它无条件赋值（不只是 cfg.Publisher 非 nil 时）—— 中断判据看的是邮箱，不是事件发布。

	maxParallel := NormalizeMaxParallelReadOnlyTools(cfg.MaxParallelReadOnlyTools)

	var measured compression.Prefix

	for i := startStep; i < cfg.MaxSteps; i++ {
		// step 级信息用 span event 承载，不为每轮开 span（设计文档 §6 要点 1 + §7 #5）。
		// ctx 若是 delegateTo 传进来的，这个 event 就挂在子 invoke_agent span 上。
		if s := telemetry.From(ctx); s != nil {
			s.AddEvent("step", map[string]any{"step": i})
		}
		if perr := pause.From(ctx).Wait(ctx); perr != nil {
			stopKind.record("", perr)
			return ExecutorResult{}, perr
		}

		stepNumber++
		// 上一个 step 期间到达的转向指令在这里进上下文：暂停闸门之后、这一次 LLM
		// 调用之前（与 Director 的 step 边界注入同形，闸门仍只在这一处）。
		steer.inject(stepNumber)
		activity.Heartbeat(ctx, fmt.Sprintf("step:%d", stepNumber))
		slog.DebugContext(ctx, "AgentExecutor calling LLM", "agent", cfg.AgentName, "step", i)

		maxRetries := cfg.StepRetries
		var resp *llm.Response
		var err error
		// steerInterrupted 标记"这一步的这次生成被转向打断"：跳出重试循环之后要
		// 回到外层顶部（注入 + 重调），而不是走 err != nil 那条终止出口。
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
				// 软/硬两级阈值（与 Director 共用同一个解析点）：第一档规则截断看 soft，
				// 第二/三档 emergency/ultimate 看 hard。
				info := compression.ResolveThresholdInfo(modelName, cfg.Compression.Threshold)
				soft, hard := info.Soft, info.Hard
				// 诊断用的 provider 计量快照：值拷贝，第二/三档会把 measured 作废，快照必须
				// 取在任何一档动手之前。
				prefixAtEntry := measured
				// 本地估算也取"动手前"的值：第一档是就地截断（改写 messages 的元素），
				// 第二档触发时再扫全量只会量到被截短的列表。惰性求值 —— 没有压缩发生时
				// 一次都不算；第一档一旦真的截断，stats.OriginalTokens 就是动手前的数。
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
					estAtEntry = compStats.OriginalTokens // 第一档已就地改写 messages：钉住动手前的估算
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
					entryEstimate() // 重写前钉住估算（第一档没截断时列表仍是入口那一份）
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
						entryEstimate() // 同上：第二档没触发时列表还是入口那一份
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

			// 流式回调带的是**这一次调用**的 steering 游标快照（回调在引擎的读循环里
			// 被调，游标只在外层循环里推进）。中断判据在它里面：邮箱有新指令 →
			// steering.ErrInterrupt（见 executor_steer.go 的 streamHandler）。
			opts.StreamHandler = steer.streamHandler()

			llmCtx, llmCancel := context.WithTimeout(ctx, llmTimeout)
			// 闭包里 defer：engine panic 时也要把进度 goroutine 停掉（stop 是幂等的）。
			resp, err = func() (*llm.Response, error) {
				stopToolArgs := startToolArgsProgress(ctx, opts, cfg.Publisher, cfg.AgentName)
				defer stopToolArgs()
				return cfg.LLM.GenerateContent(llmCtx, messages, defsForStep(), opts)
			}()
			llmCancel()

			measured = measured.Refresh(resp, err, len(messages))

			activity.Heartbeat(ctx, "llm:done")

			// 用户在生成途中插了转向指令（StreamHandler 返回 steering.ErrInterrupt）：
			// 放弃本次生成。不重试（这是政策不是故障）、不记 stopKind、不写 checkpoint
			// （中断不是终止，硬约束 12）；发 ai_stream_discard 让 TUI 丢掉半截条目 +
			// llm_call_end 收掉那行，然后 break 出重试循环、continue 外层回到顶部 ——
			// 那里 steer.inject 会把指令注入 messages 并重新调 LLM。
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
			// 本轮最慢的一次调用进 ExecutorResult（遥测账本的 max_llm_call_ms），
			// 越过阈值的另打一条 slog.Warn —— 单次慢调用在 llm_call_end 里只是
			// 一个浮点数字段，没有人在任务跑完之后回头看它。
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
			// 回到外层循环顶部：pause 闸门 → stepNumber++ → steer.inject（把转向指令
			// 放进 messages/history）→ 重新调 LLM。noActionCount 不推进 —— 这不是
			// 模型的一次"纯文本收尾"，不该吃掉无动作重试配额。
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

		// 跨步累加：遥测要的是"这次委派一共花了多少"，不是最后一步花了多少。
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
			// 用户在运行中刚说了话：先把 steering 注入、重问一次模型，再考虑收尾。
			// 不这么做的话一次纯文本收尾就把转向指令吞掉了（同 director 侧在收尾判定
			// 之前的注入）。游标已推进，下一次走到这里时 inject 返回 0，不会再挡。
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

		// 写入侧预算闸门：提交之前跑一次，产物同时进 messages / history / rollout 与
		// tool_call_result 事件 —— 只截 messages 却把原文写进 rollout 会让回放与现场分成两份。
		// 两条执行路径（串行 execOneToolCall 与并行闭包）都调它：并行那一支在 commit 之前就
		// Publish 了结果（commit 只在父线程按序落账），闸门只装在 commitToolCall 里的话
		// 事件里仍是 422KB 的原文。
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
					// 闸门在 Publish 之前：这条事件是 TUI / 协议侧的 tool 卡片正文，
					// 发原文等于把 422KB 也塞进事件通道（OnCommit 那段拿到的已是截断版）。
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
				// OnCommit 有序提交（原索引序、父线程单线程）；OnItemDone 留 nil ——
				// 本批只接线到 Hooks 形态，即时"元素已完成"事件是 P1-B 的事。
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
