package director

import (
	"context"
	"sync"
	"time"

	"yagent/internal/compression"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/thinklink"
)

// EventPublisher 是 planner 需要的最小面。刻意**不含** ForDelegation：
// Director 每任务只有一个，自己的流不会与自己混；它的 tool_call_* 事件本来就带 tool_call_id。
// 需要绑定委派坐标的是子 Agent 那一侧（见 agents.EventBus.ForDelegation）。
type EventPublisher interface {
	Publish(event string, payload interface{}, source string) error
	PublishWithMetadata(event string, payload interface{}, source string, metadata map[string]interface{}) error
}

type ThinklinkStore interface {
	compression.ThinkLinkStore
	AddUserInput(content string, step int) (thinklink.Entry, bool)
	AddThoughtPlan(content string, step int) (thinklink.Entry, bool)
}

type ToolRunner interface {
	Specs() []llm.ToolDef
	// Call 执行一次工具调用。callID 是这次调用的 tool_call_id（模型给的那个），
	// 委派类工具用它把父子 rollout 钉在一起（docs/pause-resume-design.md §5.1）。
	// 显式加参数而不是塞进 ctx：接口漂移在编译期就炸，而 ctx 里悄悄传东西的后果是
	// 恢复侧拿到空 delegation_id、把一份本来能救回来的会话判成不可重放。
	Call(ctx context.Context, name string, argsJSON string, callID string) (string, error)
}

// PromptInput 是门面层构造本轮 system prompt 时拿到的判据（注入什么由门面层决定）。
// 曾经这里有 FirstConversation / ForceProjectContext 两个字段，唯一消费者是门面层"要不要
// 注入工作区根知识文件"的守卫；那条注入已整体删除，所以两个字段一并删除（留下无消费者的
// 字段 = 下一个改的人以为它还有用）。
type PromptInput struct {
	Input string
}

type PromptBuilder func(ctx context.Context, in PromptInput) (string, error)

type RunState struct {
	Step                  int
	MaxSteps              int
	HasDelegated          bool
	NonDelegationPrompts  int
	DelegationAttempts    int
	PendingSubAgentMemory *memory.SubAgentMemory

	mu sync.Mutex
}

func (s *RunState) RecordDelegation(ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.DelegationAttempts++
	if ok {
		s.HasDelegated = true
	}
}

// DelegationAttemptsUsed 是"本轮已真正发起的委派次数"的加锁读。
//
// 为什么要有这个方法而不是直接读字段：只读委派（delegate_repo / delegate_chat）会被
// toolbatch 排进并行段，两个 worker 同时走进 executor 闭包时，一边在 RecordDelegation
// 里写、另一边在这里读，裸读就是 data race。写侧本来就有锁（RecordDelegation），
// 缺的只是读侧这一份。
func (s *RunState) DelegationAttemptsUsed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.DelegationAttempts
}

func (s *RunState) SetPendingSubAgentMemory(m *memory.SubAgentMemory) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.PendingSubAgentMemory = m
}

type PlannerConfig struct {
	LLM        LLMClient
	Publisher  EventPublisher
	Journal    ThinklinkStore
	Rollout    *memory.RolloutWriter
	Tools      ToolRunner
	Prompts    PromptBuilder
	Compressor *compression.ContextCompressor
	MaxSteps   int
	LLMTimeout time.Duration

	Recovery           *RecoveryHandler
	Metrics            *MetricsCollector
	NormalizeMessages  func([]llm.Message) []llm.Message
	EstimateTokensFn   func(string) int
	ConvertToolCallsFn func([]llm.ToolCall) []memory.ToolCallData
	// Compression 是压缩选项的唯一载体（internal/compression.Options）：与子 Agent 侧
	// ExecutorConfig.Compression 同一类型、同一装配函数，不再有第二套异名同义的字段。
	// 第三档还需要 Journal（重建原料，依赖注入）非 nil，两个条件缺一不可。
	Compression compression.Options
	ToolTimeout time.Duration

	MaxParallelReadOnlyTools int
	IsParallelizableTool     func(name string) bool

	// MaxExitPayloadBytes 是 agent_exit 原始参数的字节上限（0 = 不检查）：门面层
	// 归一化后注入（NewDirectorAgent 读 [agent] max_exit_payload_bytes）。
	MaxExitPayloadBytes int

	// ToolResultMaxTokens 是单条工具结果进入 messages / memory / rollout 前的 token 预算
	// （[agent] tool_result_max_tokens，门面层原样注入）。**0 = 不限制**：这里不做归一化，
	// 缺省 4000 由 config 的 validate() 按"键是否存在"决定 —— 再折一次会让显式关掉关不掉。
	ToolResultMaxTokens int

	// MaxDelegationsPerTurn 是一个 turn 里能**真正发起**的 delegate_* 次数上限
	// （[agent] max_delegations_per_turn，门面层原样注入）。**0/负数 = 不限制**（旧行为）：
	// 负数在 config 的 validate() 里就被拒收（报错），所以运行期不会见到负值，这里只按
	// "≤0 = 不限" 兜底。判据与拦截位置在 planner_delegation_budget.go / planner_delegate.go。
	MaxDelegationsPerTurn int

	// ProjectID 是写入侧闸门落 artifact 的主键，必须与 read_artifact 读取时同源
	// （门面层注入 director.ComputeProjectID(项目路径)）。空串落 "default" 目录。
	ProjectID string

	// BoardID 是本次任务的便签板；空串表示便签板不可用
	// （YAGENT_BLACKBOARD=0，或 Director 还没装配 board）。见 board_index.go 的不变量。
	BoardID string

	// ConfigPath 是本次运行实际加载的配置文件路径（可见时；llm.Client.ConfigPath 是运行期唯一
	// 真相）。只用于会话启动的配置快照取证，空串表示不可见。
	ConfigPath string
	// CompressionExplicitlyDisabled 记录 [enhanced_commander] enable_context_compression 是否被
	// **显式**写成 false（与"缺省启用"分开记，见 config.EnhancedCommanderConfig）。
	CompressionExplicitlyDisabled bool
}

// Resumption 是"这一轮不是新任务，而是把上一次停在委派里的活儿接着做完"的凭据。
//
// 由门面层（internal/agents）负责把它凑齐并重跑那次委派 —— 委派机器只在门面层有，
// planner 手上只有 Tools.Call。这里带的是**结果**，planner 只负责把它按 §4.3 的
// 收尾语义落进 memory 与 rollout。
//
// 恢复决策完全在代码里（D7）：模型只看到"那次委派成功返回了"，不需要理解暂停/恢复
// 这个概念。让模型来决定要不要恢复，结果是同样的停点有时重做、有时接着跑。
type Resumption struct {
	// DelegationID 是父 Director 那条 `delegate_*` 的 tool_call_id，
	// 也是这条结果要挂回去的 call_id。
	DelegationID string
	ToolName     string // "delegate_coding"
	AgentName    string // "coding"
	RolloutPath  string // 子 Agent 那份 rollout
	// Result 是重放（或降级报告）的成品文本，planner 原样提交。
	Result string
	// Degraded 非空表示这次没有精确重放，交回去的是一份交接报告。
	// 它必须一路显示到 UI —— 静默降级是本仓库最难查的那类问题。
	Degraded []string
}

type PlanInput struct {
	Input  string
	Mem    *memory.ConversationMemory
	TaskID string
	// Resumed 由门面层（TUI/app 的续跑管线）置位。**本包现在不读它**：它唯一的消费者是
	// PromptInput.ForceProjectContext（续跑首轮强制重注入工作区根知识文件），那条注入已删除。
	// 留着是为了不把旗子一路拔进 app/tui/http 的续跑装配（超出本次改动范围）；
	// 要给"续跑"再加行为，从这里接，别另起一面旗。
	Resumed bool
	// PendingResumption 在进 LLM 循环**之前**处理，所以恢复本身不花 token、且确定。
	PendingResumption *Resumption
}

type PlanResult struct {
	Text       string
	Steps      int
	StopReason string
}

type Planner struct {
	cfg   PlannerConfig
	state *RunState
}

func NewPlanner(cfg PlannerConfig, state *RunState) *Planner {
	return &Planner{cfg: cfg, state: state}
}

var _ ThinklinkStore = (*thinklink.Store)(nil)
