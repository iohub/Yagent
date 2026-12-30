package app

import (
	"context"
	"embed"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"yagent/internal/agents"
	"yagent/internal/artifact"
	"yagent/internal/blackboard"
	"yagent/internal/blueprint"
	"yagent/internal/browserctl"
	"yagent/internal/config"
	"yagent/internal/embedbin"
	"yagent/internal/globalctx"
	"yagent/internal/llm"
	"yagent/internal/mcp"
	"yagent/internal/memory"
	"yagent/internal/messaging"
	"yagent/internal/plasma"
	"yagent/internal/skills"
	"yagent/internal/supervise"
	"yagent/internal/telemetry"
	"yagent/internal/tools"
	"yagent/internal/toolspec"
)

type Yagent struct {
	engine   llm.Engine
	engineMu sync.RWMutex

	client               *llm.Client
	config               *config.Config
	director             *agents.DirectorAgent
	dispatcher           *messaging.MessageDispatcher
	mu                   sync.Mutex
	userResponseChannels map[string]chan string
	logger               *slog.Logger

	globalCtx      *globalctx.GlobalCtx
	DisabledAgents string
	YoloMode       bool
	FullYoloMode   bool
	ForceQuit      bool

	browserMgr *browserctl.Manager

	mcpMgr     *mcp.Manager
	mcpConfigs map[string]mcp.ServerConfig

	specMu          sync.RWMutex
	externalSpecs   []*toolspec.Spec
	externalAccount tools.ExternalAccount

	skills       *skills.Registry
	skillAccount skills.LoadAccount

	blueprint *blueprintRuntime

	embeddedBinFS embed.FS

	initOnce sync.Once
}

func NewYagent(client *llm.Client) (*Yagent, error) {
	ca := &Yagent{
		userResponseChannels: make(map[string]chan string),
		logger:               slog.Default().With("component", "coding_assistant"),
		engine:               client.DefaultEngine(),
		client:               client,
		config:               client.Config,
	}
	return ca, nil
}

func (ca *Yagent) setEngine(e llm.Engine) {
	ca.engineMu.Lock()
	ca.engine = e
	ca.engineMu.Unlock()
}

func (ca *Yagent) defaultEngine() llm.Engine {
	ca.engineMu.RLock()
	defer ca.engineMu.RUnlock()
	return ca.engine
}

func (ca *Yagent) SetEmbeddedBinaries(fs embed.FS) {
	ca.embeddedBinFS = fs
}

func (ca *Yagent) CloseIdleConnections() {
	if e := ca.defaultEngine(); e != nil {
		e.CloseIdleConnections()
	}
}

func checkRegistry(validate func() []string, logger *slog.Logger) {
	if problems := validate(); len(problems) > 0 {
		logger.Error("tool registry self-check failed", "count", len(problems), "problems", problems)
	}
}

// aiChunkStreamHandler 构造"把工具自己那次 LLM 调用的正文流发到 ai_chunk 事件总线"的
// StreamHandler：deepthinking / design / micro_agent 三处共用，三者的现有行为（事件类型、
// 载荷键、agent 名与 From 名）逐字相同，差异只有工具名。
//
// publisher 为 nil（未装配总线）时返回 nil：工具据此不设置 StreamHandler，退回非流式调用，
// 与抽取前"if publisher != nil 才赋值"的结果一致。
//
// TUI 侧不需要任何改动：ai_chunk 以 event.From 建流式条目，该工具的 tool_call_result
// 会经 finalizeStreamingEntryForTool(name) 收尾（internal/tui/tui_update_tasks.go）。
func aiChunkStreamHandler(publisher *messaging.MessagePublisher, name string) llm.StreamHandler {
	if publisher == nil {
		return nil
	}
	return func(ctx context.Context, chunk []byte) error {
		if len(chunk) > 0 {
			publisher.Publish("ai_chunk", map[string]interface{}{
				"content": string(chunk),
				"agent":   name,
			}, name)
		}
		return nil
	}
}

func (ca *Yagent) Init(engine llm.Engine, workDir string) {
	ca.setEngine(engine)

	ca.initOnce.Do(func() {
		checkRegistry(toolspec.Validate, slog.Default())

		if blackboard.Enabled() {
			cfg := config.GlobalBlackboard()
			if _, _, err := blackboard.GC(blackboard.GCOptions{
				TTL:              cfg.TTL,
				MaxNotesPerBoard: cfg.MaxNotesPerBoard,
			}, nil); err != nil {
				slog.Warn("blackboard: gc failed", "error", err)
			}
		}

		// artifact 磁盘清理：与写侧共用同一个 kill switch（YAGENT_ARTIFACT_DISABLE=1 整包关闭，
		// 关掉时既不写也不删）。同步跑、失败只告警：清理是"顺手做的事"，绝不能挡住启动。
		// 根目录走 artifact.DefaultStore()（与写侧同源，YAGENT_ARTIFACT_ROOT 一致生效）；
		// 两个阈值默认都是 0 = 一件都不删，打开删除是用户的显式选择。
		if !artifact.Disabled() {
			acfg := config.GlobalArtifact()
			if _, err := artifact.GC(artifact.GCOptions{
				TTL:                acfg.TTL,
				MaxFilesPerProject: acfg.MaxFilesPerProject,
			}); err != nil {
				slog.Warn("artifact: gc failed", "error", err)
			}
		}

		if config.SkillsEnabled() {
			dirs := skillDirs(workDir)
			registry, account := skills.Load(dirs)
			cfg := config.GlobalSkills()
			registry.SetOptions(skills.Options{
				LineChars:     cfg.CatalogLineChars,
				BodyMaxTokens: cfg.BodyMaxTokens,
			})
			ca.skills = registry
			ca.skillAccount = account
			slog.Info("skills loaded", "line", account.String(), "dirs", strings.Join(dirs, ", "))
		}

		publisher := messaging.NewMessagePublisher(ca.dispatcher)

		userConfirmMgr := tools.NewUserConfirmManager()

		microAgentEngine := engine
		if ca.client != nil {
			microAgentEngine = ca.client.GetToolEngine("micro_agent")
		}

		deepthinkingEngine := engine
		if ca.client != nil {
			if r := ca.client.GetRouter(); r.Enabled() {
				if hi := r.EngineFor(llm.TierHigh); hi != nil {
					deepthinkingEngine = hi
				} else {
					deepthinkingEngine = ca.client.GetToolEngine("deepthinking")
				}
			} else {
				deepthinkingEngine = ca.client.GetToolEngine("deepthinking")
			}
		}

		designEngine := engine
		if ca.client != nil {
			designEngine = ca.client.GetToolEngine("design")
		}

		// 认知类工具的单次 LLM 预算在工具侧按名字取，解析器注入一次即可：工具每次 Execute
		// 都重新调用它，但"重新调用"不等于"重新读配置"——三种键的生效时机不同，说错一句就是
		// §11 坑 25 的"配置项存在但不生效"式误导：
		//   · 显式 [tools.llm.<slot>].timeout：读的是本进程启动时解析出的 ca.config 快照，
		//     改它必须重启进程（本仓没有配置热载，见 docs/config-guide.md §1.3）；
		//   · 全局 [llm].timeout（TUI :timeout → llm.Client.SetLLMTimeout → config.SetGlobalLLMTimeout）：
		//     对**没有显式 per-tool timeout** 的槽位立即生效 —— 回落分支每次现取 GlobalLLMTimeout()；
		//   · 显式配过的槽位不吃回落，所以改全局值对它无效（override 优先）。
		// ca.config 为 nil 时 CogToolTimeout 是 nil-receiver 安全的（回落 DefaultCogToolTimeout）。
		tools.CogToolBudget = ca.config.CogToolTimeout

		binDir := ""
		// 提取失败必须留下可见账：内嵌的 plasma.pyz 就在这里落地，而
		// "plasma 不可用"的原因要能进 Surface.Skipped（ADR-15 明写不许只 Debug）。
		var binExtractErr error
		if ca.config != nil {
			if dir, err := embedbin.ExtractBinaries(ca.embeddedBinFS, "dist/bin"); err != nil {
				binExtractErr = err
				slog.Warn("plasma: 内嵌二进制提取失败；tools 会回落到 PATH 查找，plasma.pyz 将不可用",
					"category", "plasma-bin", "error", err)
			} else {
				binDir = dir
			}
		}

		codeseekBinaryPath := ""

		if ca.config != nil && ca.config.CodeSeek.BinaryPath != "" {
			codeseekBinaryPath = ca.config.CodeSeek.BinaryPath
			slog.Info("Using configured CodeSeek binary path", "path", codeseekBinaryPath)
		} else if binDir != "" {
			candidatePath := filepath.Join(binDir, "codeseek")
			if _, statErr := os.Stat(candidatePath); statErr == nil {
				codeseekBinaryPath = candidatePath
				slog.Info("Auto-extracted embedded CodeSeek binary", "path", codeseekBinaryPath)
			} else {
				slog.Debug("Embedded codeseek binary not found in extracted files, CodeSeek MCP will not be available")
			}
		}

		var codeSeekMCP *mcp.MCPClient
		ca.mcpConfigs = ca.mcpServerConfigs(codeseekBinaryPath, workDir)
		if config.MCPEnabled() && len(ca.mcpConfigs) > 0 {
			mcpCfg := config.GlobalMCP()
			cfgs := make([]mcp.ServerConfig, 0, len(ca.mcpConfigs))
			for _, cfg := range ca.mcpConfigs {
				cfgs = append(cfgs, cfg)
			}
			sort.Slice(cfgs, func(i, j int) bool { return cfgs[i].Name < cfgs[j].Name })

			mgr := mcp.NewManager(cfgs, mcp.ManagerOptions{
				StartupTimeout:   mcpCfg.StartupTimeout,
				ReconnectBackoff: mcpCfg.ReconnectBackoff,
				MaxReconnects:    mcpCfg.MaxReconnects,
				StatusMaxLines:   mcpCfg.StatusMaxLines,
				OnToolsChanged:   ca.rebuildExternalSpecs,
				OnStatusChange:   ca.publishMCPStatus,
			})
			ca.mcpMgr = mgr
			if err := mgr.Start(context.Background()); err != nil {
				slog.Warn("Failed to start MCP manager", "error", err)
			}
			codeSeekMCP = mgr.Client("codeseek")
			ca.rebuildExternalSpecs()
			slog.Info("mcp starting", "servers", len(cfgs), "lines", mgr.StatusLines())
		}

		gctx := globalctx.GlobalCtx{
			SpeakLang:   ca.config.Agent.SpeakLang,
			ProjectPath: workDir,
			OS:          runtime.GOOS,
			Arch:        runtime.GOARCH,
			Publisher:   publisher,

			FileOps:        tools.NewFileOperationsTool(workDir),
			SearchOps:      tools.NewSearchOperationsTool(workDir),
			SysOps:         tools.NewSystemOperationsTool(workDir),
			ReplaceTool:    tools.NewReplaceBlockTool(workDir),
			ThinkingTool:   tools.NewThinkingTool(),
			MicroAgentTool: tools.NewMicroAgentTool(microAgentEngine),
			FlowOps:        tools.NewFlowControlTool(workDir),
			RepoOps:        tools.NewRepoOperationsTool(codeSeekMCP, workDir, 0),
			UserConfirmMgr: userConfirmMgr,
			DeepThinkingTool: func() *tools.DeepThinkingTool {
				dt := tools.NewDeepThinkingTool(deepthinkingEngine)
				dt.StreamHandler = aiChunkStreamHandler(publisher, "deepthinking")
				return dt
			}(),

			DesignTool: func() *tools.DesignTool {
				design := tools.NewDesignTool(designEngine)
				design.StreamHandler = aiChunkStreamHandler(publisher, "design")
				return design
			}(),

			CodeSeekMCP: codeSeekMCP,

			GitCheckpointCfg: &ca.config.GitCheckpoint,

			EnhancedCommander: ca.config.EnhancedCommander,
		}
		ca.globalCtx = &gctx

		// micro_agent 自己那次 LLM 调用也走流式：与 deepthinking / design 共用同一个
		// ai_chunk 处理器工厂（该字段只在装配期注入一次，Execute 里只读）。
		// publisher 为 nil（未装配总线）时拿到 nil，工具退回非流式调用。
		gctx.MicroAgentTool.StreamHandler = aiChunkStreamHandler(publisher, "micro_agent")

		userConfirmMgr.SetPublisher(publisher)
		gctx.FlowOps.UserConfirmMgr = userConfirmMgr

		guard := tools.NewWorkspaceGuard(workDir, userConfirmMgr)
		gctx.Guard = guard
		if ca.dispatcher != nil {
			ca.dispatcher.RegisterConsumer(userConfirmMgr)
		}

		isFullYolo := ca.FullYoloMode || (ca.config != nil && ca.config.Agent.FullYoloMode)
		gctx.FullYoloMode = isFullYolo

		isYolo := ca.YoloMode || (ca.config != nil && ca.config.Agent.YoloMode) || isFullYolo

		if isYolo {
			guard.SetYoloMode(true)
			slog.Info("🚀 YOLO mode enabled — all authorization checks bypassed")
		}
		if isFullYolo {
			slog.Info("🔥 FULL-YOLO mode enabled — autonomous decision-making, ask_user_for_help removed")
		}
		defaultSteps := config.DefaultMaxSteps
		repoMaxSteps := defaultSteps.Repo
		codingMaxSteps := defaultSteps.Coding
		chatMaxSteps := defaultSteps.Chat
		devopsMaxSteps := defaultSteps.DevOps
		browserMaxSteps := defaultSteps.Browser
		directorMaxSteps := defaultSteps.Director

		if ca.config != nil {
			if ca.config.Agent.RepoMaxSteps > 0 {
				repoMaxSteps = ca.config.Agent.RepoMaxSteps
			}
			if ca.config.Agent.CodingMaxSteps > 0 {
				codingMaxSteps = ca.config.Agent.CodingMaxSteps
			}
			if ca.config.Agent.ChatMaxSteps > 0 {
				chatMaxSteps = ca.config.Agent.ChatMaxSteps
			}
			if ca.config.Agent.DevOpsMaxSteps > 0 {
				devopsMaxSteps = ca.config.Agent.DevOpsMaxSteps
			}
			if ca.config.Agent.BrowserMaxSteps > 0 {
				browserMaxSteps = ca.config.Agent.BrowserMaxSteps
			}
			if ca.config.Agent.DirectorMaxSteps > 0 {
				directorMaxSteps = ca.config.Agent.DirectorMaxSteps
			}
		}
		metaRetryCount := defaultSteps.MetaRetry
		if ca.config != nil && ca.config.Agent.MetaRetryCount > 0 {
			metaRetryCount = ca.config.Agent.MetaRetryCount
		}

		disabledAgents := parseDisabledAgents(ca.DisabledAgents)

		directorEngine := ca.agentEngine("director", engine)
		repoEngine := ca.agentEngine("repo", engine)
		codingEngine := ca.agentEngine("coding", engine)
		chatEngine := ca.agentEngine("chat", engine)
		metaEngine := ca.agentEngine("meta", engine)
		devopsEngine := ca.agentEngine("devops", engine)
		browserEngine := ca.agentEngine("browser", engine)

		repoCtx := globalctx.NewRepoContextStore()
		env := globalctx.NewEnvView(&gctx)

		browserMgr := browserctl.NewManager(browserctl.FromAppConfig(ca.config.Browser))
		if ok, reason := browserMgr.Probe(); ok {
			slog.Info("Browser-Agent 就绪（browser-control 可用）")
		} else {
			slog.Warn("Browser-Agent 不可用，delegate_browser 描述已降级", "reason", reason)
		}
		browserMgr.ReapStale(context.Background())
		browserMgr.CleanupExpiredWorkspaces()
		ca.browserMgr = browserMgr

		stepRetries := 0
		if ca.config != nil {
			stepRetries = ca.config.LLM.StepRetries
		}

		ca.blueprint = ca.buildBlueprint()

		repoAgent := agents.NewRepoAgent(agents.RepoAgentParams{
			Formatter:            &gctx,
			Publisher:            publisher,
			Env:                  env,
			Files:                gctx.FileOps,
			Search:               gctx.SearchOps,
			RepoOps:              gctx.RepoOps,
			Flow:                 gctx.FlowOps,
			DeepThinker:          gctx.DeepThinkingTool,
			Guard:                guard,
			EnhancedCommanderCfg: ca.config.EnhancedCommander,
			Blueprint:            ca.blueprint.viewFor("repo"),
			External:             agents.ExternalFrom(ca),
			LLM:                  repoEngine,
			MaxSteps:             repoMaxSteps,
			StepRetries:          stepRetries,
			MaxExitPayloadBytes:  ca.config.Agent.MaxExitPayloadBytes,
			ToolResultMaxTokens:  ca.config.Agent.ToolResultMaxTokens,
		})

		chatAgent := agents.NewChatAgent(agents.ChatAgentParams{
			Formatter:           &gctx,
			Publisher:           publisher,
			Env:                 env,
			Flow:                gctx.FlowOps,
			Thinker:             gctx.ThinkingTool,
			DeepThinker:         gctx.DeepThinkingTool,
			MicroAgent:          gctx.MicroAgentTool,
			Guard:               guard,
			LLM:                 chatEngine,
			MaxSteps:            chatMaxSteps,
			StepRetries:         stepRetries,
			MaxExitPayloadBytes: ca.config.Agent.MaxExitPayloadBytes,
			ToolResultMaxTokens: ca.config.Agent.ToolResultMaxTokens,
			Blueprint:           ca.blueprint.viewFor("chat"),
			External:            agents.ExternalFrom(ca),
		})
		// 生成式 Agent：可用则装配 trampoline（流式走父进程 publisher），不可用则记下原因。
		// P10 之后 plasma.pyz 内嵌在 dist/bin 并解到 ~/.yagent/bin，所以不可用只剩三种：
		// [plasma] enable=false、解释器不可用、pyz 没落地（含提取失败，见上面的 Warn）。
		gcPlasmaWorkdirs(ca.config)
		plasmaGen, plasmaWhy := buildPlasmaGenerator(ca.config, publisher, metaEngine, binExtractErr)
		if plasmaGen == nil {
			slog.Info("plasma: 生成器降级", "reason", plasmaWhy)
		}
		devopsAgent := agents.NewDevOpsAgent(agents.DevOpsAgentParams{
			Formatter:            &gctx,
			Publisher:            publisher,
			Env:                  env,
			Files:                gctx.FileOps,
			Search:               gctx.SearchOps,
			Sys:                  gctx.SysOps,
			Flow:                 gctx.FlowOps,
			Thinker:              gctx.ThinkingTool,
			MicroAgent:           gctx.MicroAgentTool,
			Guard:                guard,
			EnhancedCommanderCfg: ca.config.EnhancedCommander,
			LLM:                  devopsEngine,
			MaxSteps:             devopsMaxSteps,
			StepRetries:          stepRetries,
			MaxExitPayloadBytes:  ca.config.Agent.MaxExitPayloadBytes,
			ToolResultMaxTokens:  ca.config.Agent.ToolResultMaxTokens,
			Blueprint:            ca.blueprint.viewFor("devops"),
			External:             agents.ExternalFrom(ca),
		})
		repoAgent.SetDevOpsAgent(devopsAgent)
		browserAgent := agents.NewBrowserAgent(agents.BrowserAgentParams{
			Formatter:            &gctx,
			Publisher:            publisher,
			Env:                  env,
			Flow:                 gctx.FlowOps,
			Guard:                guard,
			Browser:              browserMgr,
			BrowserCfg:           ca.config.Browser,
			EnhancedCommanderCfg: ca.config.EnhancedCommander,
			LLM:                  browserEngine,
			MaxSteps:             browserMaxSteps,
			StepRetries:          stepRetries,
			MaxExitPayloadBytes:  ca.config.Agent.MaxExitPayloadBytes,
			ToolResultMaxTokens:  ca.config.Agent.ToolResultMaxTokens,
			Blueprint:            ca.blueprint.viewFor("browser"),
			External:             agents.ExternalFrom(ca),
		})

		codingAgent := agents.NewCodingAgent(agents.CodingAgentParams{
			Formatter:            &gctx,
			Publisher:            publisher,
			Env:                  env,
			Files:                gctx.FileOps,
			Search:               gctx.SearchOps,
			Sys:                  gctx.SysOps,
			Edit:                 gctx.ReplaceTool,
			RepoOps:              gctx.RepoOps,
			Flow:                 gctx.FlowOps,
			Thinker:              gctx.ThinkingTool,
			DeepThinker:          gctx.DeepThinkingTool,
			Designer:             gctx.DesignTool,
			MicroAgent:           gctx.MicroAgentTool,
			Guard:                guard,
			RepoCtx:              repoCtx,
			GitCheckpointCfg:     &ca.config.GitCheckpoint,
			EnhancedCommanderCfg: ca.config.EnhancedCommander,
			Blueprint:            ca.blueprint.viewFor("coding"),
			External:             agents.ExternalFrom(ca),
			LLM:                  codingEngine,
			MaxSteps:             codingMaxSteps,
			StepRetries:          stepRetries,
			MaxExitPayloadBytes:  ca.config.Agent.MaxExitPayloadBytes,
			ToolResultMaxTokens:  ca.config.Agent.ToolResultMaxTokens,
			Browser:              browserAgent,
		})

		ca.director = agents.NewDirectorAgent(agents.DirectorAgentParams{
			Formatter:         &gctx,
			Publisher:         publisher,
			Env:               env,
			Files:             gctx.FileOps,
			Search:            gctx.SearchOps,
			Sys:               gctx.SysOps,
			Edit:              gctx.ReplaceTool,
			Flow:              gctx.FlowOps,
			Thinker:           gctx.ThinkingTool,
			MicroAgent:        gctx.MicroAgentTool,
			DeepThinker:       gctx.DeepThinkingTool,
			Repo:              gctx.RepoOps,
			Guard:             guard,
			RepoCtx:           repoCtx,
			LLM:               directorEngine,
			RepoAgent:         repoAgent,
			CodingAgent:       codingAgent,
			ChatAgent:         chatAgent,
			DevOpsAgent:       devopsAgent,
			BrowserAgent:      browserAgent,
			PlasmaGenerator:   plasmaGen,
			PlasmaUnavailable: plasmaWhy,
			// 加载期（§6.5）从**装配层给的**仓库读：store 是显式参数而不是现场回落到
			// config.PlasmaStoreDir()，否则单测会把开发机 home 里的 Agent 装进来。
			PlasmaStore:           plasma.NewStore(config.PlasmaStoreDir()),
			PlasmaMaxLoadedAgents: ca.config.Plasma.MaxLoadedAgents,
			// 升级批准回路（§6.6）：复用 app 已在用的用户确认通道，不另造一套确认机制。
			UserConfirm:    gctx.UserConfirmMgr,
			MaxSteps:       directorMaxSteps,
			DisabledAgents: disabledAgents,
			MetaRetryCount: metaRetryCount,
			Config:         *ca.config,
			LLMClient:      ca.client,
			Blueprint:      ca.blueprint.viewFor("director"),
			External:       agents.ExternalFrom(ca),
		})

		// 遥测账本（ADR-6）：写入点已经固定在 directorToolRunner.Call 的 outcome 汇聚处，
		// 这里只装出口。plasma 关闭时不装 —— 没有生成式 Agent 就没有可评分的样本，
		// 而"装了但永远写空记录"会让 `yagent plasma list` 的统计栏看起来像有数据。
		if config.PlasmaEnabled() {
			ca.director.SetDelegationMetricsHook(agents.PlasmaTelemetrySink(config.PlasmaStoreDir()))
		}

		codingAgent.SetBoardWriter(ca.director)
	})
}

func (ca *Yagent) IntegrateMessaging(dispatcher *messaging.MessageDispatcher) {
	ca.dispatcher = dispatcher
	if ca.globalCtx != nil && ca.globalCtx.Publisher != nil {
		ca.globalCtx.Publisher.SetDispatcher(dispatcher)
	}
	if ca.globalCtx != nil && ca.globalCtx.UserConfirmMgr != nil {
		dispatcher.RegisterConsumer(ca.globalCtx.UserConfirmMgr)
	}
}

type TaskRequest struct {
	ctx                   context.Context
	taskID                string
	projectDir            string
	taskDesc              string
	memory                *memory.ConversationMemory
	wsCallback            func(string, string)
	publisher             *messaging.MessagePublisher
	userMessage           string
	sessionID             string
	resumed               bool
	resumedDelegationPath string
}

func NewTaskRequest(ctx context.Context, taskID string) *TaskRequest {
	return &TaskRequest{
		ctx:    ctx,
		taskID: taskID,
	}
}

func (r *TaskRequest) WithProjectDir(dir string) *TaskRequest {
	r.projectDir = dir
	return r
}

func (r *TaskRequest) WithTaskDesc(desc string) *TaskRequest {
	r.taskDesc = desc
	return r
}

func (r *TaskRequest) WithMemory(mem *memory.ConversationMemory) *TaskRequest {
	r.memory = mem
	return r
}

func (r *TaskRequest) WithWSCallback(cb func(string, string)) *TaskRequest {
	r.wsCallback = cb
	return r
}

func (r *TaskRequest) WithMessagePublisher(p *messaging.MessagePublisher) *TaskRequest {
	r.publisher = p
	return r
}

func (r *TaskRequest) WithUserMessage(msg string) *TaskRequest {
	r.userMessage = msg
	return r
}

func (r *TaskRequest) WithResumed(resumed bool) *TaskRequest {
	r.resumed = resumed
	return r
}

func (r *TaskRequest) WithResumedDelegation(directorRolloutPath string) *TaskRequest {
	r.resumedDelegationPath = directorRolloutPath
	return r
}

func resolveResumption(req *TaskRequest) *agents.DelegationStop {
	if req.resumedDelegationPath == "" {
		return nil
	}
	stops, err := agents.ScanDelegationStops(memory.RolloutRootDir())
	if err != nil {
		slog.Warn("resume: failed to scan delegation stops", "error", err)
		return nil
	}
	for _, s := range stops {
		if s.DirectorRolloutPath == req.resumedDelegationPath {
			return &s
		}
	}
	slog.Warn("resume: no stopped delegation found in this session", "rollout", req.resumedDelegationPath)
	return nil
}

func (r *TaskRequest) WithSessionID(sessionID string) *TaskRequest {
	r.sessionID = sessionID
	return r
}

type ResumableDelegation struct {
	AgentName  string
	ToolName   string
	Step       int
	MaxSteps   int
	Replayable bool
	Reasons    []string
}

func (ca *Yagent) ResumableDelegation(directorRolloutPath string) *ResumableDelegation {
	if directorRolloutPath == "" {
		return nil
	}
	stops, err := agents.ScanDelegationStops(memory.RolloutRootDir())
	if err != nil {
		slog.Warn("resume: failed to scan delegation stops", "error", err)
		return nil
	}
	for _, s := range stops {
		if s.DirectorRolloutPath == directorRolloutPath {
			return &ResumableDelegation{
				AgentName: s.AgentName, ToolName: s.ToolName, Step: s.Step, MaxSteps: s.MaxSteps,
				Replayable: s.Replayable, Reasons: s.Reasons,
			}
		}
	}
	return nil
}

func (ca *Yagent) applyResumption(req *TaskRequest) {
	stop := resolveResumption(req)
	ca.director.SetPendingResumptionOpt(stop)
}

func (ca *Yagent) ProcessCodingTaskWithCallback(req *TaskRequest) (string, error) {
	ca.Init(ca.defaultEngine(), req.projectDir)
	ca.director.SetBoardScope(req.sessionID, req.taskID)
	ca.director.SetResumedTask(req.resumed)
	ca.applyResumption(req)
	// 把 session_id 放进任务 ctx：trace 落盘按 <session_id>.jsonl 分文件（TUI 传 tab 级
	// uuid，ACP 传会话 id）。sessionID 为空（HTTP 等无会话路径）时 WithSessionID 是 no-op，
	// trace 回退为按日期命名。
	ctx := telemetry.WithSessionID(req.ctx, req.sessionID)
	res, err := ca.director.Run(memory.WithConversationMemory(ctx, req.memory), req.taskDesc)
	return res.Text, err
}

func (ca *Yagent) ProcessConversation(req *TaskRequest) (string, error) {
	ca.Init(ca.defaultEngine(), req.projectDir)
	ca.director.SetBoardScope(req.sessionID, req.taskID)
	ca.director.SetResumedTask(req.resumed)
	ca.applyResumption(req)
	ctx := telemetry.WithSessionID(req.ctx, req.sessionID)
	res, err := ca.director.Run(memory.WithConversationMemory(ctx, req.memory), req.userMessage)
	return res.Text, err
}

func (ca *Yagent) SwitchProvider(providerName string) error {
	if ca.client == nil {
		return fmt.Errorf("LLM client not available")
	}
	if err := ca.client.SwitchProvider(providerName); err != nil {
		return err
	}
	ca.setEngine(ca.client.DefaultEngine())
	return nil
}

func (ca *Yagent) GetClient() *llm.Client {
	return ca.client
}

func (ca *Yagent) SetRoutingMode(mode string) error {
	if ca.client == nil {
		return fmt.Errorf("LLM client not available")
	}
	return ca.client.SetRoutingMode(mode)
}

func (ca *Yagent) PersistRoutingMode(mode string) error {
	if ca.client == nil {
		return fmt.Errorf("LLM client not available")
	}
	return ca.client.PersistRoutingMode(mode)
}

func (ca *Yagent) GetRouteSnapshot() llm.RouteSnapshot {
	if ca.client == nil {
		return llm.RouteSnapshot{Mode: "fixed", Reason: "LLM client not available"}
	}
	return ca.client.GetRouter().Snapshot()
}

func (ca *Yagent) agentEngine(agentName string, fallback llm.Engine) llm.Engine {
	if ca.client == nil {
		return fallback
	}
	return llm.NewRoutingEngine(ca.client, agentName)
}

func (ca *Yagent) SetAgentProvider(agentName, providerName string) error {
	if ca.client == nil {
		return fmt.Errorf("LLM client not available")
	}
	return ca.client.SetAgentProvider(agentName, providerName)
}

func (ca *Yagent) GetAgentProvider(agentName string) (string, string) {
	if ca.client == nil {
		return "", ""
	}
	return ca.client.GetAgentProvider(agentName)
}

func (ca *Yagent) GetAllAgentOverrides() map[string]string {
	if ca.client == nil {
		return nil
	}
	return ca.client.GetAllAgentOverrides()
}

func (ca *Yagent) SetToolProvider(toolName, providerName string) error {
	if ca.client == nil {
		return fmt.Errorf("LLM client not available")
	}
	if err := ca.client.SetToolProvider(toolName, providerName); err != nil {
		return err
	}
	if toolName == "deepthinking" && ca.globalCtx != nil && ca.globalCtx.DeepThinkingTool != nil {
		e := ca.client.GetToolEngine("deepthinking")
		ca.globalCtx.DeepThinkingTool.SetEngine(e)
		slog.Info("Hot-swapped deepthinking tool engine",
			"provider", providerName,
			"model", e.Model())
	}
	if toolName == "design" && ca.globalCtx != nil && ca.globalCtx.DesignTool != nil {
		e := ca.client.GetToolEngine("design")
		ca.globalCtx.DesignTool.SetEngine(e)
		slog.Info("Hot-swapped design tool engine",
			"provider", providerName,
			"model", e.Model())
	}
	return nil
}

func (ca *Yagent) GetToolProvider(toolName string) (string, string, bool) {
	if ca.client == nil {
		return "", "", false
	}
	return ca.client.GetToolProvider(toolName)
}

func (ca *Yagent) GetToolProviderInfo(toolName string) (string, string) {
	if ca.client == nil {
		return "", ""
	}
	return ca.client.GetToolProviderInfo(toolName)
}

func parseDisabledAgents(s string) map[string]bool {
	result := make(map[string]bool)
	if s == "" {
		return result
	}
	for _, name := range strings.Split(s, ",") {
		name = strings.TrimSpace(name)
		if name != "" {
			result[name] = true
		}
	}
	return result
}

func (ca *Yagent) Close() {
	ca.blueprint.stop()
	if ca.browserMgr != nil {
		if err := ca.browserMgr.Close(context.Background()); err != nil {
			slog.Warn("停止浏览器失败", "error", err)
		}
	}
	if ca.mcpMgr != nil {
		if ca.ForceQuit {
			slog.Info("Force quitting MCP manager...")
			ca.mcpMgr.ForceClose()
		} else {
			slog.Info("Shutting down MCP manager...")
			ca.mcpMgr.Close()
		}
	}

	// 遥测的落盘 goroutine 是一条具名受管成员（telemetry/store.go 的 start 走 supervise.Root()，
	// 全仓硬禁裸 goroutine），所以退出前必须先给它发停止信号：Shutdown 会排空队列、flush 缓冲、
	// 关掉 jsonl 文件。少了这一步，下面的 Drain 会为它白等满 3s 再报一条"退出时仍有 goroutine
	// 在跑"的假泄漏 —— 遥测是观测设施，不该让进程退出变慢或看起来有泄漏。
	// 幂等且 panic-safe；遥测 off 或从未初始化时是 no-op。
	// 限时 5s（对齐 telemetry/config.go 的 shutdownStore 先例）：otlp 模式下 exporter 还要
	// 排空已入队的远程批次，远端不响应时绝不能把进程退出拖悬挂（超时即弃并计 export_dropped）。
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = telemetry.Shutdown(shutdownCtx)

	if leaked := supervise.Root().Drain(3 * time.Second); len(leaked) > 0 {
		slog.Warn("退出时仍有 goroutine 在跑", "count", len(leaked), "leases", supervise.LeaseNames(leaked))
	}
}

func (ca *Yagent) resolveBlueprintRoot() (string, error) {
	if !config.BlueprintEnabled() {
		return "", nil
	}
	return blueprint.Prepare(ca.globalCtx.ProjectPath)
}
