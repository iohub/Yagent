package toolspec

import (
	"context"
	"errors"
)

// ToolFunc 是工具执行器签名。与 internal/tools 的 Adapter 共用同一形状。
type ToolFunc func(ctx context.Context, params map[string]interface{}) (interface{}, error)

// 本文件声明工具执行器需要的窄依赖（ports）。方法名与 internal/agents/ports.go
// 里的同名接口一致，因此 agents 侧只需改成类型别名，具体实现无需适配器。
// 之所以在 toolspec 里重新声明而不是 import agents：本包是 leaf，
// 且执行器工厂必须能被 tools 与 agents 两侧共用。

// FileToolSet 文件操作工具集。由 *tools.FileOperationsTool 天然实现。
type FileToolSet interface {
	ExecuteReadFile(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteListDir(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecutePrintDirTree(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteCreateFile(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteDeleteFile(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteRenameFile(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// SearchToolSet 全文检索。由 *tools.SearchOperationsTool 天然实现。
type SearchToolSet interface {
	ExecuteGrepSearch(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// SysToolSet Shell 执行。由 *tools.SystemOperationsTool 天然实现。
type SysToolSet interface {
	ExecuteRunBash(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// EditToolSet 按块替换。由 *tools.ReplaceBlockTool 天然实现。
type EditToolSet interface {
	ExecuteReplaceBlock(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// RepoOps codeseek 桥接的仓库理解与调用图工具。由 *tools.RepoOperationsTool 天然实现。
type RepoOps interface {
	ExecuteSemanticSearch(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteQueryCodeSkeleton(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteQueryCodeSnippet(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteFindFunctionCallees(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteFindFunctionCallers(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteCallGraph(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// FlowToolSet 流程控制。由 *tools.FlowControlTool 天然实现。
type FlowToolSet interface {
	ExecuteAgentExit(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteAskUserForHelp(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// Thinker 认知反思工具。由 *tools.ThinkingTool 天然实现（签名与其余工具不同，
// 它吃序列化后的整段输入，因此这里保留 Call 而不是 Execute）。
type Thinker interface {
	Call(ctx context.Context, input string) (string, error)
}

// DeepThinker 深度分析。由 *tools.DeepThinkingTool 天然实现。
type DeepThinker interface {
	Execute(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// Designer 编码前设计。由 *tools.DesignTool 天然实现。
type Designer interface {
	Execute(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// MicroAgentRunner 隔离子 LLM 推理。由 *tools.MicroAgentTool 天然实现。
type MicroAgentRunner interface {
	Execute(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// Guard 工作区边界与危险操作授权。由 *tools.WorkspaceGuard 天然实现。
// 只有 Check/RequestAuth 被 Adapter 用到，其余方法不暴露给工具层。
type Guard interface {
	Check(toolName string, params map[string]interface{}) (bool, string)
	RequestAuth(ctx context.Context, toolName, reason string) error
}

// BrowserResolver 按工具名取回浏览器工具的执行器。
// 由 *tools.BrowserOperationsTool 实现：argv 组装/渲染仍在 tools 侧，
// 而 name/schema/能力标签在注册表侧，两侧靠 Validate() 对账。
type BrowserResolver interface {
	ToolFunc(name string) (ToolFunc, bool)
	Available() (ok bool, reason string)
}

// PlasmaResolver 报告生成式 Agent 生成器（plasma，ADR-15）此刻是否可用。
//
// 为什么是端口而不是直接查配置：判据要读 `[plasma]` 配置、解释器与 zipapp 文件，
// 三者都不在本包的依赖白名单里；而 `delegate_meta` 的**可用性**必须由本包的
// Available 决定（golden 与 Surface 走同一句判定）。生产实现由 agents 侧注入，
// 探针实现返回"已装配"——与 BrowserResolver 同一取向：缺依赖即降级，且必须带原因。
type PlasmaResolver interface {
	Available() (ok bool, reason string)
}

// DelegateFunc 是委派工具的统一步骤。target 是目标 Agent 名（"repo"/"coding"/
// "security_auditor" 等），由 Director 的实现负责解析 context_refs、写便签、
// 路由档位与超预算落盘。
type DelegateFunc func(ctx context.Context, target string, params map[string]interface{}) (interface{}, error)

// SkillSource 是 Agent 侧对技能注册表的全部需求。由 *skills.Registry 天然实现。
//
// 只有两个方法：目录（进 system prompt 的稳定前缀）与正文（use_skill 按需取回）。
// 列表/来源/账目留在 registry 自己那边 —— Agent 不需要知道"这个技能从哪个目录来"
// 之外的任何东西。
type SkillSource interface {
	// Catalog 渲染目录块（含标题、每行 name: description、截断标记）。
	// maxTokens <= 0 表示不限预算。没有技能时返回空串，调用方不注入空标题。
	Catalog(maxTokens int) string
	// Body 取回一个技能的正文（已按 offset/limit 分页）。
	// 名字不存在时返回 ErrSkillNotFound，调用方据此回吐可用名单。
	Body(name string, offset, limit int) (SkillBody, error)
}

// ErrSkillNotFound 表示技能名不在注册表里。
// 执行器用它区分"查无此技能"（回吐可用名单，让模型自我纠正）与真正的读取失败。
var ErrSkillNotFound = errors.New("skill not found")

// SkillBody 是一次 use_skill 取回的全部事实。
// AllowedTools 是**咨询性**的：只回吐给模型看，不改工具面、不做强制（设计稿 §6.5）。
type SkillBody struct {
	Name         string
	Source       string // "project" | "user" | "extra:<dir>"
	Path         string
	Description  string
	AllowedTools []string
	Arguments    []string
	Text         string // 已按 offset/limit 分页的正文（不含 front-matter）
	Truncated    bool
	NextOffset   int
}

// PTCatalogEntry 是 PTC manifest 里的一条工具声明：模型写脚本时能看到的全部事实。
// Output 必须是可解析的 JSON Schema object（由 Validate 的 programmatic 资格
// 校验钉住），否则脚本里的 r["字段"] 只能靠猜。
type PTCatalogEntry struct {
	Name        string
	Description string
	Parameters  map[string]interface{}
	Output      map[string]interface{}
}

// PTCPort 是程序化调用（PTC）对当前工具面的两个需求：枚举"允许被脚本调用"的
// manifest，与按名调用一个工具。由 *tools.Surface 自己实现并注入（deps.PTC = s，
// 与 deps.LoadTool 同一个形状），因此调用方不依赖 tools 包。
type PTCPort interface {
	// PTCManifest 返回 Callers 含 CallerProgrammatic 且当前可用的工具声明。
	PTCManifest() []PTCatalogEntry
	// PTCCall 按名调用一个工具，argsJSON 是脚本传来的参数对象。
	// 返回的是工具结果本身（字符串结果的 {"text": ...} 包装约定见 Schema.Output）。
	PTCCall(ctx context.Context, name string, argsJSON string) (interface{}, error)
}

// Deps 是一次工具装配需要的全部依赖。由 internal/tools.BuildDeps 构造，
// 每个 Agent 在 Run 期填上自己的身份与可用范围。字段为 nil 表示该能力缺失，
// 对应的 Spec 会经 Available() 判定为不可用并跳过（跳过原因记进 Surface.Skipped）。
type Deps struct {
	// 身份与环境
	AgentName   string
	ProjectPath string
	FullYolo    bool
	BoardID     string // "" → EffectContext 类工具不可用

	// 工具实现
	Files    FileToolSet
	Search   SearchToolSet
	Sys      SysToolSet
	Edit     EditToolSet
	Repo     RepoOps
	Flow     FlowToolSet
	Thinker  Thinker
	Micro    MicroAgentRunner
	Deep     DeepThinker
	Design   Designer
	Browser  BrowserResolver
	Guard    Guard
	Delegate DelegateFunc

	// Plasma 是生成器可用性端口。nil = 未装配：delegate_meta 不进工具面，
	// 原因写进 Surface.Skipped（ADR-15：降级必须可见，不许只在 Debug 日志里）。
	Plasma PlasmaResolver

	// Blueprint 是 read_blueprint 的执行器。它**恒非 nil**：
	// 没有蓝图时工具要返回"为什么没有 + 怎么修"，而不是从工具面上静默消失（设计稿 §8）。
	Blueprint ToolFunc

	// ExternalSpecs 是运行期发现的外部工具规格（MCP）。静态注册表之外的一条通道：
	// 它们不进 schemas.json、不进 golden、不进 Meta 的工具池 —— 否则
	// "静态注册表只读"与"Custom Agent 拿不到 Director 没有的能力"两条不变量都会破。
	ExternalSpecs []*Spec

	// Skills 是技能读通道。nil = 没有技能：use_skill 仍须在场并解释为什么没有
	// （与 Blueprint 同一条决定），而不是从工具面消失。
	Skills SkillSource

	// Checkpoint 三个执行器；nil 表示当前仓库/配置不支持 git 快照
	CheckpointList     ToolFunc
	CheckpointCreate   ToolFunc
	CheckpointRollback ToolFunc

	// LoadTool 是 deferred schema 的取回入口，由 Surface 自己提供。
	LoadTool ToolFunc
	// PTC 是程序化调用端口，同样由 Surface 自己提供（deps.PTC = s）。
	// nil = 未装配：没有可被 PTC 脚本回调的工具面。
	PTC PTCPort
	// DeferSchemas 由 NewSurface 在 deferred 开启时置真。
	// load_tool 的可用性判据用它而不是 LoadTool != nil：探针 Deps 会预填 LoadTool，
	// 用后者的话"关掉 deferred"就退不干净（load_tool 仍会注册）。
	DeferSchemas bool

	// Disabled 是被 -d/--disable-agents 关掉的子 Agent 集合，键为 target 名。
	Disabled map[string]bool

	// ResolveTarget 判定某个委派 target 当前是否存在（内建 Agent 或已注册的
	// Custom Agent）。nil 表示只有内建 Agent。
	ResolveTarget func(target string) bool
}

// IsDisabled 报告 target 是否被 -d/--disable-agents 显式关闭。
func (d *Deps) IsDisabled(target string) bool {
	if d == nil || d.Disabled == nil {
		return false
	}
	return d.Disabled[target]
}

// HasBoard 报告当前委派是否有 blackboard 便签板。
func (d *Deps) HasBoard() bool { return d != nil && d.BoardID != "" }

// ProbeDeps 返回"能力齐备"的探针 Deps：所有依赖都已装配、没有 Agent 被禁用。
// 供 golden 测试与静态校验使用 —— 它把 Available 的运行期变量固定下来，
// 于是画像的能力数学可以被钉成一个可评审的文件。
func (p Profile) ProbeDeps() *Deps { return p.testDeps() }
