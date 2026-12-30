package config

import (
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

type ProviderConfig struct {
	Model         string  `toml:"model"`
	Temperature   float64 `toml:"temperature"`
	MaxTokens     int     `toml:"max_tokens"`
	ContextWindow int     `toml:"context_window"`
	APIBaseURL    string  `toml:"api_base_url"`
	APIKey        string  `toml:"api_key"`
	// 替代明文 api_key（多机共用配置 / 不想让密钥进 git）；展开只发生在 validate() 一处，见 ApplyAPIKeyEnv。
	APIKeyEnv string `toml:"api_key_env,omitempty"`

	ReasoningEffort string `toml:"reasoning_effort,omitempty"`

	ApiFormat string `toml:"api_format,omitempty"`

	FallbackProviders []FallbackProvider `toml:"fallback_providers,omitempty"`
}

func (p *ProviderConfig) IsAnthropic() bool {
	return strings.EqualFold(p.ApiFormat, "anthropic")
}

// 展开只在这一处，两个引擎与 NewClient 读的都是同一个字段；变量没设返回错误，是否致命由 validate 按生效 provider 定。
func (p *ProviderConfig) ApplyAPIKeyEnv() error {
	if p.APIKeyEnv == "" {
		return nil
	}
	v := os.Getenv(p.APIKeyEnv)
	if v == "" {
		return fmt.Errorf("api_key_env=%s is not set in the environment", p.APIKeyEnv)
	}
	p.APIKey = v
	return nil
}

func (p *ProviderConfig) GetSortedFallbackProviders(allProviders map[string]ProviderConfig) []FallbackProvider {
	if len(p.FallbackProviders) == 0 {
		return nil
	}
	sorted := make([]FallbackProvider, 0, len(p.FallbackProviders))
	hasWeight := false
	for _, fp := range p.FallbackProviders {
		if _, exists := allProviders[fp.Provider]; !exists {
			continue
		}
		if fp.Weight != 0 {
			hasWeight = true
		}
		sorted = append(sorted, fp)
	}
	if hasWeight {
		sort.SliceStable(sorted, func(i, j int) bool {
			return sorted[i].Weight > sorted[j].Weight
		})
	}
	return sorted
}

type FallbackProvider struct {
	Provider string `toml:"provider"`
	Weight   int    `toml:"weight"`
}

func (fp *FallbackProvider) UnmarshalText(text []byte) error {
	fp.Provider = string(text)
	fp.Weight = 0
	return nil
}

type AgentConfig struct {
	YoloMode         bool `toml:"yolo_mode"`
	FullYoloMode     bool `toml:"full_yolo_mode"`
	DirectorMaxSteps int  `toml:"director_max_steps"`
	CodingMaxSteps   int  `toml:"coding_max_steps"`
	ChatMaxSteps     int  `toml:"chat_max_steps"`
	RepoMaxSteps     int  `toml:"repo_max_steps"`
	DevOpsMaxSteps   int  `toml:"devops_max_steps"`
	BrowserMaxSteps  int  `toml:"browser_max_steps"`
	// MetaRetryCount 两层含义共用同一个数字：Meta 的「非法 JSON 后重试」与 plasma 的「编译失败后重生成」。
	MetaRetryCount int `toml:"meta_retry_count"`

	DelegateIdleTimeout time.Duration `toml:"delegate_idle_timeout" json:"delegate_idle_timeout" yaml:"delegate_idle_timeout"`

	// DelegateTotalTimeout 是一次委派的总时长上限（不可被 activity 心跳续期）。
	// 三态：0/未配 = 取 DefaultDelegateTotalTimeout(20m)；负值 = 显式禁用（无限等待，validate 告警）；
	// 正数 = 用配置值。执行期有 30s 心跳，idle 看门狗会被一直续期，所以总上限是唯一能收口
	// "永不收尾的子 Agent" 的闸门。
	DelegateTotalTimeout time.Duration `toml:"delegate_total_timeout" json:"delegate_total_timeout" yaml:"delegate_total_timeout"`

	// DelegateQueueTimeout 是一次 delegate_* 调用在并发槽上的排队上限（默认 10m，折叠在
	// agents.NormalizeDelegateQueueTimeout 里）。0/未配 = 取默认；负数在 validate() 里钳成 0。
	// 它只管"排队等槽"：超时只让这一次调用失败回模型，已经在跑的委派继续跑完。
	// 与 delegate_total_timeout 不同，0 在这里不是"不限"—— 无限排队正是它要修的病。
	DelegateQueueTimeout time.Duration `toml:"delegate_queue_timeout" json:"delegate_queue_timeout" yaml:"delegate_queue_timeout"`

	MaxParallelReadOnlyTools int `toml:"max_parallel_readonly_tools" json:"max_parallel_readonly_tools" yaml:"max_parallel_readonly_tools"`

	// 与 max_parallel_readonly_tools 同一套约定：1 = 严格串行，≤0 = 没配（取默认 2），>8 钳到 8。
	MaxParallelDelegations int `toml:"max_parallel_delegations" json:"max_parallel_delegations" yaml:"max_parallel_delegations"`

	// MaxExitPayloadBytes 是 agent_exit 原始参数的字节上限（默认 32768，折叠在
	// agents.NormalizeMaxExitPayloadBytes 里）。0 = 没配（取默认）；负数在 validate() 里钳成 0。
	// 没有"关掉"的语义：关掉等于让收尾重新成为唯一没有预算的通道。
	MaxExitPayloadBytes int `toml:"max_exit_payload_bytes" json:"max_exit_payload_bytes" yaml:"max_exit_payload_bytes"`

	// ToolResultMaxTokens 是单条工具结果进入 messages / rollout 的 token 预算（默认 4000，
	// 见 DefaultToolResultMaxTokens）。**0 = 不限制**（回退零闸门的旧行为，是显式的逃生口）；
	// 负数在 validate() 里归一成 0 并告警。缺省判定看键的存在性（"没写"也是 0，与
	// max_in_flight_requests 同一个坑 26），所以存在性记在 Config.toolResultMaxTokensKeyDefined。
	ToolResultMaxTokens int `toml:"tool_result_max_tokens" json:"tool_result_max_tokens" yaml:"tool_result_max_tokens"`

	// MaxDelegationsPerTurn 是一个 Director turn 里能**真正发起**的 delegate_* 次数上限。
	// **0 = 不限制**（DefaultMaxDelegationsPerTurn，保持既有行为：一个 turn 想委派多少次都行），
	// 所以"没写这个键"与"显式写 0"同义，不需要键存在性判定（与 tool_result_max_tokens 不同）。
	// **负数在 validate() 里直接返回 error，不钳成 0** —— 与 tool_result_max_tokens 的"负数
	// 钳 0"刻意相反，理由写在 validate 的那一段里：0 在这里同样表示"不限制"，把笔误钳成 0
	// 等于把一次静默的"闸门整体失效"发给用户。
	MaxDelegationsPerTurn int `toml:"max_delegations_per_turn" json:"max_delegations_per_turn" yaml:"max_delegations_per_turn"`

	SpeakLang string `toml:"lang"`
}

type GitCheckpointConfig struct {
	Enabled               bool   `toml:"enabled"`
	SquashOnExit          bool   `toml:"squash_on_exit"`
	GenerateCommitMessage bool   `toml:"generate_commit_message"`
	AgentBranchPrefix     string `toml:"agent_branch_prefix"`
	CheckpointTagPrefix   string `toml:"checkpoint_tag_prefix"`
	StashDirtyWorktree    bool   `toml:"stash_dirty_worktree"`
	CleanupAgentBranch    bool   `toml:"cleanup_agent_branch"`
	CleanupCheckpointTags bool   `toml:"cleanup_checkpoint_tags"`
	AutoMergeOnExit       bool   `toml:"auto_merge_on_exit"`
}

type GlobalLLMConfig struct {
	UseProvider string                    `toml:"use_provider"`
	Providers   map[string]ProviderConfig `toml:"providers"`
}

type AgentLLMOverride struct {
	UseProvider string `toml:"use_provider"`
}

type AgentsLLMConfig struct {
	UseProvider string            `toml:"use_provider"`
	Director    *AgentLLMOverride `toml:"director,omitempty"`
	Coding      *AgentLLMOverride `toml:"coding,omitempty"`
	Repo        *AgentLLMOverride `toml:"repo,omitempty"`
	Chat        *AgentLLMOverride `toml:"chat,omitempty"`
	Meta        *AgentLLMOverride `toml:"meta,omitempty"`
	DevOps      *AgentLLMOverride `toml:"devops,omitempty"`
	// 第七个 Agent：以前 [agents.llm.browser] 是 undecoded 键、被静默忽略，Browser 只能靠 agents.llm.use_provider 或全局默认换 provider。
	Browser *AgentLLMOverride `toml:"browser,omitempty"`
}

type ToolLLMOverride struct {
	UseProvider string `toml:"use_provider"`

	// Timeout 是本工具一次 LLM 调用的预算；0 = 没配，由 CogToolTimeout 回落。
	Timeout time.Duration `toml:"timeout"`
}

type ToolsLLMConfig struct {
	UseProvider  string           `toml:"use_provider"`
	MicroAgent   *ToolLLMOverride `toml:"micro_agent,omitempty"`
	Thinking     *ToolLLMOverride `toml:"thinking,omitempty"`
	DeepThinking *ToolLLMOverride `toml:"deepthinking,omitempty"`
	Design       *ToolLLMOverride `toml:"design,omitempty"`
}

type TopLevelConfig struct {
	LLM *GlobalLLMConfig `toml:"llm"`
}

type AgentsConfig struct {
	LLM AgentsLLMConfig `toml:"llm"`
}

type ToolsConfig struct {
	LLM      ToolsLLMConfig      `toml:"llm"`
	Deferred DeferredToolsConfig `toml:"deferred"`
	// PTC 是程序化工具调用（docs/ptc-design.md §14）的开关与预算。
	// 放在 [tools] 下面而不是顶层：它是工具面的属性，与 [tools.deferred] 同族。
	PTC PTCConfig `toml:"ptc"`
}

type LLMConfig struct {
	Timeout time.Duration `toml:"timeout" json:"timeout" yaml:"timeout"`

	MaxRetries int `toml:"max_retries" json:"max_retries" yaml:"max_retries"`

	StepRetries int `toml:"step_retries" json:"step_retries" yaml:"step_retries"`

	CircuitBreakerThreshold int `toml:"circuit_breaker_threshold" json:"circuit_breaker_threshold" yaml:"circuit_breaker_threshold"`

	CircuitBreakerResetTimeout time.Duration `toml:"circuit_breaker_reset_timeout" json:"circuit_breaker_reset_timeout" yaml:"circuit_breaker_reset_timeout"`

	EnableFallback bool `toml:"enable_fallback" json:"enable_fallback" yaml:"enable_fallback"`

	FallbackMaxRetries int `toml:"fallback_max_retries" json:"fallback_max_retries" yaml:"fallback_max_retries"`

	// 全进程同时在飞的 provider 调用上限（429 是 provider 的全局属性，不是某个引擎的）。**显式写 0 = 不限**，而"没写这个键"解析出来也是 0 —— 判定必须看键的存在性（§11 坑 26）。
	MaxInFlightRequests int `toml:"max_in_flight_requests" json:"max_in_flight_requests" yaml:"max_in_flight_requests"`

	// 流内空闲看门狗：超过这么久没有任何 chunk / SSE 事件就中止请求（<=0 或 <1s 按默认）。**不能关** —— 关掉即"连接被静默丢弃后永久阻塞"。运行期可改。
	StreamIdleTimeout time.Duration `toml:"stream_idle_timeout" json:"stream_idle_timeout" yaml:"stream_idle_timeout"`

	// 首字节（响应头）超时，落在 http.Transport.ResponseHeaderTimeout 上；<=0 或 <1s 按默认。**改它要重启**（Transport 在引擎构造期建）。
	FirstByteTimeout time.Duration `toml:"first_byte_timeout" json:"first_byte_timeout" yaml:"first_byte_timeout"`

	// 单次尝试的总墙钟上限（外层兜底，看门狗是主力）：**0 = 不限制**，负值/<1s 按 0 处理；流式请留 0（它同样会砍掉健康的长流）。
	RetryAttemptTimeout time.Duration `toml:"retry_attempt_timeout" json:"retry_attempt_timeout" yaml:"retry_attempt_timeout"`
}

type RoutingConfig struct {
	// Mode 为 "auto"（默认，空值等同 auto）或 "fixed"（关闭路由，沿用各 provider 配置）。
	Mode string `toml:"mode"`
	// Baselines 覆盖各 agent 的角色基线档位，键为 agent 名，值为 "fast"|"balanced"|"high"。
	Baselines map[string]string `toml:"baselines"`
}

// IsAuto 报告是否启用自动路由（空 Mode 默认按 auto 处理）。
func (r RoutingConfig) IsAuto() bool {
	return !strings.EqualFold(strings.TrimSpace(r.Mode), "fixed")
}

type Config struct {
	Global      TopLevelConfig `toml:"global"`
	Agents      AgentsConfig   `toml:"agents"`
	Tools       ToolsConfig    `toml:"tools"`
	Agent       AgentConfig    `toml:"agent"`
	LLM         LLMConfig      `toml:"llm" json:"llm" yaml:"llm"`
	Routing     RoutingConfig  `toml:"routing"`
	TaskTimeout time.Duration  `toml:"task_timeout" json:"task_timeout" yaml:"task_timeout"`

	GitCheckpoint GitCheckpointConfig `toml:"git_checkpoint"`

	CodeSeek CodeSeekConfig `toml:"codeseek"`

	Browser BrowserConfig `toml:"browser"`

	Blackboard BlackboardConfig `toml:"blackboard"`

	// Artifact 是 read_artifact 分页预算（token）；read_max_tokens=0 = 退回旧 rune 行为。
	Artifact ArtifactConfig `toml:"artifact"`

	// Resume 是"停止/继续"（检查点重放）的预算与开关。
	Resume ResumeConfig `toml:"resume"`

	// Blueprint 是仓库蓝图（目录级导航 + Repo 提交的散文）的开关与预算。
	Blueprint BlueprintConfig `toml:"blueprint"`

	// MCP 是通用 MCP server（含内建 codeseek）的配置面。
	MCP MCPConfig `toml:"mcp"`

	// Skills 是用户技能目录与注入预算。
	Skills SkillsConfig `toml:"skills"`

	// Plasma 是生成式 Agent 编译器（docs/plasma-architecture.md §7.4）的开关与预算。
	Plasma PlasmaConfig `toml:"plasma"`

	EnhancedCommander EnhancedCommanderConfig `toml:"enhanced_commander" json:"enhanced_commander"`

	TUI TUIConfig `toml:"tui"`

	// presence 标记（由 LoadFromFile 写入）：这些键"缺省为真"或"显式 0 有语义"，判定必须看键 / 段的存在性而不是零值（坑 13/26）。
	browserSectionDefined         bool
	blackboardSectionDefined      bool
	artifactSectionDefined        bool
	resumeSectionDefined          bool
	blueprintSectionDefined       bool
	mcpSectionDefined             bool
	skillsSectionDefined          bool
	plasmaSectionDefined          bool
	gitCheckpointSectionDefined   bool
	ultimateCompressionKeyDefined bool
	inFlightKeyDefined            bool
	toolResultMaxTokensKeyDefined bool
}

// 已删除的 TOML 路径 → 该改写什么（空串 = 功能已不存在），判据是解码器的 Undecoded()；键名一律小写，且只登记**会出现的最长路径**——父表本身不进 Undecoded()，子键靠向上归并落到父表这一行。
var removedKeyHints = map[string]string{
	"app.enable_streaming":                       "两个引擎恒走流式，这个键从来没有读者",
	"keywords.default_path":                      "词典路径固定为 ~/.yagent/keywords.txt 与 <project>/.yagent/keywords.txt",
	"keywords.hot_reload":                        "热加载代码已移除",
	"keywords.dict":                              "词典名单一路径硬编码，自定义条目没有读者",
	"keywords.disable_completion":                "关键词补全功能已整体删除，补全只剩斜杠 / 技能补全；写了 true 也不会再关掉什么",
	"agent.meta_max_steps":                       "Meta 是一次 LLM 调用，没有 step 循环；只有 meta_retry_count 有意义",
	"enhanced_commander.enable":                  "压缩只需 enable_context_compression 一个键（以前要两个布尔同时为真）",
	"enhanced_commander.max_delegation_depth":    "委派深度不由配置决定",
	"git_checkpoint.auto_checkpoint":             "检查点由 git_checkpoint_create 工具在里程碑处创建",
	"git_checkpoint.checkpoint_interval":         "自动检查点的钩子已删除",
	"git_checkpoint.max_checkpoints":             "没有裁剪标签或分支的代码读它",
	"tools.deferred.hot":                         "调档只走 toolspec 画像的 Promote/Demote",
	"tools.deferred.cold":                        "调档只走 toolspec 画像的 Promote/Demote",
	"browser.enable_skills":                      "站点 playbook 注入未实现",
	"codeseek.knowledge":                         "知识注入/整理机制已整体删除，仓库级知识只走 blueprint",
	"tui.keybindings.command.toggle_token_panel": "已并入 alt+d：仪表盘折叠时底部 token 面板直接以单行最小化呈现",
}

var removedProviderKeyHints = map[string]string{
	"aws_region":     "本仓库没有 Bedrock 专用客户端：请把 api_base_url + api_key 指向 OpenAI-compatible 端点",
	"aws_profile":    "没有读者",
	"model_provider": "没有读者",
}

// 命中父表（如整段删掉的 [codeseek.knowledge]）时其子键不再重复报；单独可调用是为了让测试能真的断言"这条键被点名了"——只写进 slog 就没有测试能让它失败。
func removedKeyReports(md toml.MetaData) []string {
	reported := make(map[string]bool)
	var lines []string
	for _, key := range md.Undecoded() {
		lower := make([]string, len(key))
		for i, s := range key {
			lower[i] = strings.ToLower(s)
		}
		var hint string
		var path string
		var ok bool
		if len(lower) >= 5 && lower[0] == "global" && lower[1] == "llm" && lower[2] == "providers" {
			hint, ok = removedProviderKeyHints[lower[4]]
			path = "global.llm.providers." + key[3] + "." + lower[4]
		} else {
			for i := len(lower); i > 0; i-- {
				cand := strings.Join(lower[:i], ".")
				if reported[cand] {
					break
				}
				if h, hit := removedKeyHints[cand]; hit {
					hint, path, ok = h, cand, true
					break
				}
			}
		}
		if !ok || reported[path] {
			continue
		}
		reported[path] = true
		if hint == "" {
			hint = "没有读者，已删除"
		}
		lines = append(lines, path+" → "+hint)
	}
	sort.Strings(lines)
	return lines
}

func warnRemovedKeys(md toml.MetaData) {
	lines := removedKeyReports(md)
	if len(lines) == 0 {
		return
	}
	slog.Warn("配置里存在已删除的键，它们不再有任何作用",
		"removed_keys", strings.Join(lines, "; "),
		"hint", "首启用 `yagent setup` 或 TUI 里的 /setup；手写请看 docs/config-guide.md")
}

func staleKeysIn(md toml.MetaData, section string) []string {
	var out []string
	for _, key := range md.Undecoded() {
		if len(key) > 0 && key[0] == section {
			out = append(out, strings.Join(key, "."))
		}
	}
	return out
}

func staleBrowserKeys(md toml.MetaData) []string {
	var out []string
	for _, key := range md.Undecoded() {
		if len(key) > 0 && key[0] == "browser" {
			out = append(out, strings.Join(key, "."))
		}
	}
	return out
}

// 判断某个表里是否至少有一个**被当前 schema 认识**的键：只剩失效键的段落等同于没写过，那种情况按整表缺省处理，否则某个 bool 的零值会把新能力静默关掉（[browser] enabled 踩过）。
func sectionHasDecodedKey(md toml.MetaData, section string) bool {
	undecoded := make(map[string]bool)
	for _, key := range md.Undecoded() {
		undecoded[strings.Join(key, ".")] = true
	}
	for _, key := range md.Keys() {
		if len(key) > 1 && key[0] == section && !undecoded[strings.Join(key, ".")] {
			return true
		}
	}
	return false
}

func browserSectionConfigured(md toml.MetaData) bool {
	return sectionHasDecodedKey(md, "browser")
}

func (c *Config) GetProvider(name string) (*ProviderConfig, error) {
	if name == "" {
		return nil, fmt.Errorf("empty provider name")
	}
	if c.Global.LLM == nil {
		return nil, fmt.Errorf("provider '%s' not found in configuration", name)
	}
	provider, exists := c.Global.LLM.Providers[name]
	if !exists {
		return nil, fmt.Errorf("provider '%s' not found in configuration", name)
	}
	return &provider, nil
}

func (c *Config) resolveAgentProvider(agentName string) string {
	if override := c.getAgentOverride(agentName); override != nil && override.UseProvider != "" {
		return override.UseProvider
	}
	if c.Agents.LLM.UseProvider != "" {
		return c.Agents.LLM.UseProvider
	}
	return ""
}

func (c *Config) getAgentOverride(agentName string) *AgentLLMOverride {
	switch strings.ToLower(agentName) {
	case "conductor-agent", "director-agent", "director":
		return c.Agents.LLM.Director
	case "coding-agent", "coding":
		return c.Agents.LLM.Coding
	case "repo-agent", "repo":
		return c.Agents.LLM.Repo
	case "chat-agent", "chat":
		return c.Agents.LLM.Chat
	case "meta-agent", "meta":
		return c.Agents.LLM.Meta
	case "devops-agent", "devops":
		return c.Agents.LLM.DevOps
	case "browser-agent", "browser":
		return c.Agents.LLM.Browser
	default:
		return nil
	}
}

func (c *Config) resolveToolProvider(toolName string) string {
	if override := c.getToolOverride(toolName); override != nil && override.UseProvider != "" {
		return override.UseProvider
	}
	if c.Tools.LLM.UseProvider != "" {
		return c.Tools.LLM.UseProvider
	}
	return ""
}

func (c *Config) getToolOverride(toolName string) *ToolLLMOverride {
	switch strings.ToLower(toolName) {
	case "micro_agent":
		return c.Tools.LLM.MicroAgent
	case "thinking":
		return c.Tools.LLM.Thinking
	case "deepthinking":
		return c.Tools.LLM.DeepThinking
	case "design":
		return c.Tools.LLM.Design
	default:
		return nil
	}
}

func (c *Config) ResolveProvider(agentName, toolName string) (*ProviderConfig, error) {
	if toolName != "" {
		if name := c.resolveToolProvider(toolName); name != "" {
			return c.GetProvider(name)
		}
	}

	if agentName != "" {
		if name := c.resolveAgentProvider(agentName); name != "" {
			return c.GetProvider(name)
		}
	}

	if c.Global.LLM != nil && c.Global.LLM.UseProvider != "" {
		return c.GetProvider(c.Global.LLM.UseProvider)
	}

	return nil, fmt.Errorf("no LLM provider configured")
}

func (c *Config) GetProviderNames() []string {
	if c.Global.LLM == nil {
		return []string{}
	}
	names := make([]string, 0, len(c.Global.LLM.Providers))
	for name := range c.Global.LLM.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func LoadConfig(path string) (*Config, error) {
	return LoadFromFile(path)
}

func LoadFromFile(path string) (*Config, error) {
	cfg := &Config{}
	md, err := toml.DecodeFile(path, cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to decode config file: %w", err)
	}
	warnRemovedKeys(md)
	cfg.gitCheckpointSectionDefined = sectionHasDecodedKey(md, "git_checkpoint")
	cfg.ultimateCompressionKeyDefined = md.IsDefined("enhanced_commander", "enable_ultimate_compression")
	cfg.EnhancedCommander.contextCompressionKeyDefined = md.IsDefined("enhanced_commander", "enable_context_compression")
	cfg.inFlightKeyDefined = md.IsDefined("llm", "max_in_flight_requests")
	cfg.toolResultMaxTokensKeyDefined = md.IsDefined("agent", "tool_result_max_tokens")
	// 没有 [browser] 段（或只剩旧栈失效键）时按"整表缺省"填默认值：enabled 零值是 false，靠它判断等于把新能力静默关掉。
	cfg.browserSectionDefined = browserSectionConfigured(md)
	if stale := staleBrowserKeys(md); len(stale) > 0 {
		slog.Warn("[browser] 段存在已失效的键，将被忽略；请按新的 [browser] 配置改写",
			"stale_keys", strings.Join(stale, ", "),
			"hint", "headless→mode，browser_path→chrome_path，新栈还需 binary_path 指向 browser-control")
	}
	// [blackboard] 有三个键允许显式取 0 且各有语义（关索引注入 / 不裁剪索引行 / 不清理），"没写这一段"同样是 0：判定看键的存在性。
	cfg.blackboardSectionDefined = sectionHasDecodedKey(md, "blackboard")
	if stale := staleKeysIn(md, "blackboard"); len(stale) > 0 {
		slog.Warn("[blackboard] 段存在不认识的键，将被忽略",
			"stale_keys", strings.Join(stale, ", "),
			"hint", blackboardKeyHint)
	}
	SetGlobalBlackboard(cfg.Blackboard, BlackboardPresence{
		Section:        cfg.blackboardSectionDefined,
		IndexMaxNotes:  md.IsDefined("blackboard", "index_max_notes"),
		IndexLineChars: md.IsDefined("blackboard", "index_line_chars"),
		TTL:            md.IsDefined("blackboard", "ttl"),
	})
	// [artifact] read_max_tokens 的 0 有语义（退回旧 rune 分页），"没写这个键"解析出来同样是 0：
	// 判定看键的存在性（与 [blackboard] 同一套 presence 纪律）。
	cfg.artifactSectionDefined = sectionHasDecodedKey(md, "artifact")
	if stale := staleKeysIn(md, "artifact"); len(stale) > 0 {
		slog.Warn("[artifact] 段存在不认识的键，将被忽略",
			"stale_keys", strings.Join(stale, ", "),
			"hint", artifactKeyHint)
	}
	SetGlobalArtifact(cfg.Artifact, ArtifactPresence{
		Section:         cfg.artifactSectionDefined,
		ReadMaxTokens:   md.IsDefined("artifact", "read_max_tokens"),
		SearchMaxTokens: md.IsDefined("artifact", "search_max_tokens"),
	})
	cfg.resumeSectionDefined = sectionHasDecodedKey(md, "resume")
	if stale := staleKeysIn(md, "resume"); len(stale) > 0 {
		slog.Warn("[resume] 段存在不认识的键，将被忽略",
			"stale_keys", strings.Join(stale, ", "),
			"hint", resumeKeyHint)
	}
	SetGlobalResume(cfg.Resume, ResumePresence{
		Section:            cfg.resumeSectionDefined,
		MaxReplayMessages:  md.IsDefined("resume", "max_replay_messages"),
		DegradeOnWorkspace: md.IsDefined("resume", "degrade_on_workspace_change"),
	})
	cfg.blueprintSectionDefined = sectionHasDecodedKey(md, "blueprint")
	if stale := staleKeysIn(md, "blueprint"); len(stale) > 0 {
		slog.Warn("[blueprint] 段存在不认识的键，将被忽略",
			"stale_keys", strings.Join(stale, ", "),
			"hint", blueprintKeyHint)
	}
	SetGlobalBlueprint(cfg.Blueprint, BlueprintPresence{
		Section:    cfg.blueprintSectionDefined,
		Enable:     md.IsDefined("blueprint", "enable"),
		InjectInto: md.IsDefined("blueprint", "inject_into"),
	})
	cfg.mcpSectionDefined = sectionHasDecodedKey(md, "mcp")
	if stale := staleKeysIn(md, "mcp"); len(stale) > 0 {
		slog.Warn("[mcp] 段存在不认识的键，将被忽略",
			"stale_keys", strings.Join(stale, ", "),
			"hint", mcpKeyHint)
	}
	SetGlobalMCP(cfg.MCP, MCPPresence{
		Section:    cfg.mcpSectionDefined,
		Enable:     md.IsDefined("mcp", "enable"),
		StatusLine: md.IsDefined("mcp", "status_line"),
	})
	cfg.skillsSectionDefined = sectionHasDecodedKey(md, "skills")
	if stale := staleKeysIn(md, "skills"); len(stale) > 0 {
		slog.Warn("[skills] 段存在不认识的键，将被忽略",
			"stale_keys", strings.Join(stale, ", "),
			"hint", skillsKeyHint)
	}
	SetGlobalSkills(cfg.Skills, SkillsPresence{
		Section:    cfg.skillsSectionDefined,
		Enable:     md.IsDefined("skills", "enable"),
		InjectInto: md.IsDefined("skills", "inject_into"),
	})
	cfg.plasmaSectionDefined = sectionHasDecodedKey(md, "plasma")
	if stale := staleKeysIn(md, "plasma"); len(stale) > 0 {
		slog.Warn("[plasma] 段存在不认识的键，将被忽略",
			"stale_keys", strings.Join(stale, ", "),
			"hint", plasmaKeyHint)
	}
	// 归一化会拒收非法时长与非法 grade：错误必须传出去，否则拼错的 auto_delegate_min_grade 会静默变成默认档。
	if err := SetGlobalPlasma(cfg.Plasma, PlasmaPresence{
		Section:          cfg.plasmaSectionDefined,
		Enable:           md.IsDefined("plasma", "enable"),
		CatalogLineChars: md.IsDefined("plasma", "catalog_line_chars"),
		WorkdirTTL:       md.IsDefined("plasma", "workdir_ttl"),
		StoreTTL:         md.IsDefined("plasma", "store_ttl"),
	}); err != nil {
		return nil, fmt.Errorf("config validation failed: %w", err)
	}
	// [tools.ptc] 必须在**这里**灌：deferred 那份配置只在 internal/llm 的加载路径里
	// SetGlobalDeferredTools，schematic/工具面装配（internal/tools 的 NewSurface 与
	// WorkspaceGuard）并不经过 llm，只靠那条路径会让 enabled 恒为 false。
	// 唯一需要 presence 的键是 require_auth（缺省 true，零值 false 分不出"没写"）。
	SetGlobalPTC(cfg.Tools.PTC, PTCPresence{
		RequireAuth: md.IsDefined("tools", "ptc", "require_auth"),
	})
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("config validation failed: %w", err)
	}
	return cfg, nil
}

func (c *Config) resolveEffectiveProviderName() string {
	if c.Tools.LLM.UseProvider != "" {
		return c.Tools.LLM.UseProvider
	}
	if c.Agents.LLM.UseProvider != "" {
		return c.Agents.LLM.UseProvider
	}
	if c.Global.LLM != nil && c.Global.LLM.UseProvider != "" {
		return c.Global.LLM.UseProvider
	}
	return ""
}

func (c *Config) validate() error {
	effectiveProvider := c.resolveEffectiveProviderName()
	if effectiveProvider == "" {
		return fmt.Errorf("'use_provider' must be specified (in global.llm, agents.llm, or tools.llm)")
	}

	if c.Global.LLM == nil || len(c.Global.LLM.Providers) == 0 {
		return fmt.Errorf("no providers configured in LLM section")
	}

	// MCP server 的名字要进工具名前缀（mcp__<name>__<tool>），拼错一个字符的后果是"工具名对不上"而不是报错，所以在这里拒收、不能等到装配期。
	if err := validateMCPServers(c.MCP); err != nil {
		return err
	}

	// api_key_env 在唯一一处展开成 APIKey，之后无需区分来源；生效 provider 缺变量 = 启动失败（点名变量名），其它 provider 只告警。
	providerNames := make([]string, 0, len(c.Global.LLM.Providers))
	for name := range c.Global.LLM.Providers {
		providerNames = append(providerNames, name)
	}
	sort.Strings(providerNames)
	for _, name := range providerNames {
		p := c.Global.LLM.Providers[name]
		if err := p.ApplyAPIKeyEnv(); err != nil {
			if name == effectiveProvider {
				return fmt.Errorf("provider '%s': %w", name, err)
			}
			slog.Warn("provider 引用了未设置的环境变量，用到它时才会失败",
				"provider", name, "error", err)
			continue
		}
		// map 的值是拷贝，展开结果必须写回去，否则后面的 GetProvider 拿到的还是空 key。
		c.Global.LLM.Providers[name] = p
	}

	activeProvider, err := c.GetProvider(effectiveProvider)
	if err != nil {
		return err
	}

	if activeProvider.Model == "" {
		return fmt.Errorf("model must be specified for provider '%s'", effectiveProvider)
	}

	// api_key/api_base_url 对所有 provider 一视同仁（无 Bedrock 豁免，§11 坑 14）；这里绝不能提前 return —— 下面是缺省值归一化，提前返回会让 max steps、[browser] 缺省、TUI 键位全停在零值。
	if activeProvider.APIKey == "" {
		return fmt.Errorf("api_key must be specified for provider '%s' (or point api_key_env at an environment variable) — every provider needs a base_url + key; there is no Bedrock-specific client here", effectiveProvider)
	}

	if activeProvider.APIBaseURL == "" {
		return fmt.Errorf("api_base_url must be specified for provider '%s'", effectiveProvider)
	}

	defaultSteps := DefaultMaxSteps
	if c.Agent.DirectorMaxSteps == 0 {
		c.Agent.DirectorMaxSteps = defaultSteps.Director
	}
	if c.Agent.CodingMaxSteps == 0 {
		c.Agent.CodingMaxSteps = defaultSteps.Coding
	}
	if c.Agent.RepoMaxSteps == 0 {
		c.Agent.RepoMaxSteps = defaultSteps.Repo
	}
	if c.Agent.ChatMaxSteps == 0 {
		c.Agent.ChatMaxSteps = defaultSteps.Chat
	}
	if c.Agent.DevOpsMaxSteps == 0 {
		c.Agent.DevOpsMaxSteps = defaultSteps.DevOps
	}
	if c.Agent.BrowserMaxSteps == 0 {
		c.Agent.BrowserMaxSteps = defaultSteps.Browser
	}
	if c.Agent.MetaRetryCount == 0 {
		c.Agent.MetaRetryCount = defaultSteps.MetaRetry
	}

	if c.Agent.DelegateIdleTimeout < 0 {
		c.Agent.DelegateIdleTimeout = 0
	}
	// delegate_total_timeout 三态：0/未配 → 回填 DefaultDelegateTotalTimeout(20m)；
	// 负值 → **显式禁用总上限**（原样保留，运行侧 agents.NewDirectorAgent 折成 0 = 不限）；
	// 正数 → 用配置值。
	//
	// 负值不许再钳成 0（P1-B 之前是钳 0 的）：0 现在有"取默认 20m"的语义，钳成 0 既会
	// 静默给"我要无限等"的人加上一个 20m 上限，也让"没配"与"显式禁用"再也分不开。
	switch {
	case c.Agent.DelegateTotalTimeout < 0:
		slog.Warn("delegate_total_timeout 为负：显式禁用委派总上限（委派将无限等待，只剩空闲看门狗兜底）",
			"delegate_total_timeout", c.Agent.DelegateTotalTimeout,
			"hint", "删掉该键取默认 20m，或写一个正数（如 \"30m\"）")
	case c.Agent.DelegateTotalTimeout == 0:
		c.Agent.DelegateTotalTimeout = DefaultDelegateTotalTimeout
	}
	// delegate_queue_timeout 的 0 有语义（取默认 10m，见 agents.NormalizeDelegateQueueTimeout），
	// 负数没有：按"没配"处理并留一条 warn，别让它变成一个当场到期的排队上限。
	if c.Agent.DelegateQueueTimeout < 0 {
		slog.Warn("delegate_queue_timeout 为负，按未配置处理（取默认 10m）",
			"delegate_queue_timeout", c.Agent.DelegateQueueTimeout)
		c.Agent.DelegateQueueTimeout = 0
	}
	// agent_exit 载荷上限：负数按"没配"处理（0 由 agents.NormalizeMaxExitPayloadBytes 折成默认 32 KiB）。
	// 不做向上钳制：32 KiB 是默认值而不是安全上限，调大是显式选择。
	if c.Agent.MaxExitPayloadBytes < 0 {
		slog.Warn("max_exit_payload_bytes 为负，按未配置处理（取默认 32768）",
			"max_exit_payload_bytes", c.Agent.MaxExitPayloadBytes)
		c.Agent.MaxExitPayloadBytes = 0
	}
	// tool_result_max_tokens 的 0 有语义（不限制），"没写这个键"解析出来同样是 0 —— 缺省判定看
	// 键的存在性而不是零值（与 max_in_flight_requests 同一个坑 26）；负数没有语义，归一成 0 并告警。
	if c.Agent.ToolResultMaxTokens < 0 {
		slog.Warn("tool_result_max_tokens 为负，按 0（不限制）处理",
			"tool_result_max_tokens", c.Agent.ToolResultMaxTokens,
			"hint", "删掉该键取默认 4000，或显式写 0 表示不做写入侧预算")
		c.Agent.ToolResultMaxTokens = 0
	} else if !c.toolResultMaxTokensKeyDefined {
		c.Agent.ToolResultMaxTokens = DefaultToolResultMaxTokens
	}
	// max_delegations_per_turn 的负数**拒收**（返回 error），与紧邻的 tool_result_max_tokens
	// 的"负数钳成 0 并告警"刻意不同，不是漏了归一化：
	//   - 两个键的 0 都表示"不限制"，但 tool_result_max_tokens 还有 DefaultToolResultMaxTokens(4000)
	//     这个"程序保证默认值"兜底，钳成 0 只是退回一个显式存在的旧行为；
	//   - max_delegations_per_turn 是**唯一**能收口"一个 turn 无限委派"的预算，没有任何默认
	//     闸门（默认就是 0 = 不限）。把 -1 静默钳成 0，等于把一次配置笔误变成"限额整体失效"
	//     且不留任何信号 —— 那正是这个键要消灭的形态（现场一个 turn 委派了 13 次）。
	// 报错要求用户在"删掉键（=不限）"与"写正数"之间做一次显式选择。
	if c.Agent.MaxDelegationsPerTurn < 0 {
		return fmt.Errorf("[agent] max_delegations_per_turn must be >= 0 (0 = unlimited, i.e. the old behaviour), got %d",
			c.Agent.MaxDelegationsPerTurn)
	}
	if c.Agent.DelegateIdleTimeout > 0 && c.LLM.Timeout > 0 && c.Agent.DelegateIdleTimeout <= c.LLM.Timeout {
		slog.Warn("delegate_idle_timeout 不大于 LLM 调用超时，存在正常长推理被误杀的风险，建议 ≥ max(10m, llm_timeout+5m)",
			"delegate_idle_timeout", c.Agent.DelegateIdleTimeout,
			"llm_timeout", c.LLM.Timeout,
		)
	}
	// 总上限小于派生 idle 时告警（只告警不改值：把用户写的数悄悄改掉，事后没人说得清
	// 生效的到底是哪一个）。注意上面刚回填的默认 20m 也走这条判据：默认 llm timeout 10m
	// → 派生 idle 15m < 20m 不告警；一旦 [llm] timeout > 15m（派生 idle > 20m）就会告警，
	// 那时确实该由用户显式把 delegate_total_timeout 调大 —— 提示里已经带了两个数。
	if c.Agent.DelegateTotalTimeout > 0 {
		idleThreshold := c.Agent.DelegateIdleTimeout
		if idleThreshold == 0 {
			idleThreshold = DeriveDelegateIdleTimeout(c.LLM.Timeout)
		}
		if c.Agent.DelegateTotalTimeout < idleThreshold {
			slog.Warn("delegate_total_timeout 小于 delegate_idle_timeout，总上限将先于空闲阈值触发",
				"delegate_total_timeout", c.Agent.DelegateTotalTimeout,
				"delegate_idle_timeout", c.Agent.DelegateIdleTimeout,
			)
		}
	}
	// [tools.llm.<slot>.timeout] 的负时长按"没配"处理（会让 ctx 当场过期）；归一化与看门狗告警只做在真正消费该字段的 cogToolSlots 上（CogToolTimeout 是唯一解析点）。
	for _, slot := range cogToolSlots {
		if override := c.getToolOverride(slot); override != nil && override.Timeout < 0 {
			slog.Warn("[tools.llm] 的 timeout 为负，按未配置处理", "tool", slot, "timeout", override.Timeout)
			override.Timeout = 0
		}
	}
	// thinking / micro_agent 也接受 timeout 键但不读它（预算来自外层 ctx）：设了就是静默无效，点名说出来。
	if override := c.Tools.LLM.Thinking; override != nil && override.Timeout != 0 {
		slog.Warn("[tools.llm.thinking].timeout 无效：thinking 不发起 LLM 调用", "timeout", override.Timeout)
	}
	if override := c.Tools.LLM.MicroAgent; override != nil && override.Timeout != 0 {
		slog.Warn("[tools.llm.micro_agent].timeout 无效：该槽位不读超时字段，预算来自调用方 ctx", "timeout", override.Timeout)
	}
	if c.Agent.DelegateIdleTimeout > 0 {
		for _, slot := range cogToolSlots {
			override := c.getToolOverride(slot)
			if override == nil || override.Timeout <= c.Agent.DelegateIdleTimeout {
				continue
			}
			// 执行期有 activity 心跳所以 idle 不会判死，真正先到的是不可续期的 delegate_total_timeout。
			slog.Warn("认知工具的 LLM 预算大于 delegate_idle_timeout：idle 看门狗已被心跳续期，但 delegate_total_timeout 不会被续期，委派可能在工具跑完前被总上限杀掉",
				"tool", slot, "timeout", override.Timeout,
				"delegate_idle_timeout", c.Agent.DelegateIdleTimeout,
				"delegate_total_timeout", c.Agent.DelegateTotalTimeout,
				"hint", "raise [agent] delegate_total_timeout or lower [tools.llm."+slot+"].timeout")
		}
	}

	if !ConcurrencyEnabled() {
		slog.Warn("并发已被急停开关关掉：只读工具批与委派都按串行跑",
			"kill_switch", "YAGENT_CONCURRENCY=0",
			"hint", "unset it to get parallel tool batches and concurrent delegations back")
	}

	llmDefaults := DefaultLLMConfig()
	if c.LLM.MaxRetries == 0 {
		c.LLM.MaxRetries = llmDefaults.MaxRetries
	}
	// max_in_flight_requests 的 0 有语义（"不限"）而"没写这个键"解析出来也是 0，所以缺省判定看键的存在性而不是零值（坑 26）；负数没有语义，按"没写"处理。
	if !c.inFlightKeyDefined || c.LLM.MaxInFlightRequests < 0 {
		c.LLM.MaxInFlightRequests = llmDefaults.MaxInFlightRequests
	}
	if c.LLM.CircuitBreakerResetTimeout == 0 && c.LLM.CircuitBreakerThreshold > 0 {
		c.LLM.CircuitBreakerResetTimeout = 60 * time.Second
	}
	if c.LLM.FallbackMaxRetries == 0 {
		c.LLM.FallbackMaxRetries = c.LLM.MaxRetries
	}
	c.normalizeStreamTimeouts(*llmDefaults)

	if c.EnhancedCommander.ToolResultKeepTokens == 0 {
		c.EnhancedCommander.ToolResultKeepTokens = 200
	}
	// enable_ultimate_compression 的缺省语义是"开"而 Go 零值是 false，所以只能靠键的存在性区分：没写 → 开，显式 false → 真关（以前"见 false 就写回 true"让这个键关不掉）。
	if !c.ultimateCompressionKeyDefined {
		c.EnhancedCommander.EnableUltimateCompression = true
	}
	// enable_context_compression 同样是"缺省为开"：没写 → 写回生效值 true（保证事后读字段的路径口径一致）；
	// 显式 false → 留 false 并说清楚后果，别让"压缩为什么没生效"变成事后猜谜。
	if !c.EnhancedCommander.contextCompressionKeyDefined {
		c.EnhancedCommander.EnableContextCompression = true
	} else if !c.EnhancedCommander.EnableContextCompression {
		slog.Warn("主动上下文压缩已禁用，仅保留超限兜底",
			"key", "enhanced_commander.enable_context_compression",
			"hint", "删掉该键或设为 true 即恢复缺省启用")
	}

	if !c.browserSectionDefined {
		c.Browser = DefaultBrowserConfig()
	} else {
		c.Browser.applyDefaults()
	}
	if c.Browser.CDPTimeout < MinBrowserCDPTimeout {
		slog.Warn("browser.cdp_timeout 低于保底下限，将按下限生效（需覆盖最长 wait 60s）",
			"configured", c.Browser.CDPTimeout, "floor", MinBrowserCDPTimeout)
		c.Browser.CDPTimeout = MinBrowserCDPTimeout
	}
	if c.Browser.CommandTimeout <= c.Browser.CDPTimeout {
		slog.Warn("browser.command_timeout 不大于 cdp_timeout，会被抬高到 cdp_timeout+10s（否则外层判不到上游超时）",
			"configured", c.Browser.CommandTimeout, "cdp_timeout", c.Browser.CDPTimeout)
		c.Browser.CommandTimeout = c.Browser.CDPTimeout + 10*time.Second
	}

	// 整段没写过 → 全量默认；写过任一键 → 只兜两个前缀（空的 agent_branch_prefix 会拼出 "/<session>" 这种坏分支名），bool 一律尊重用户的零值（以前"前缀为空就整段换默认值"会把 enabled = false 顶回 true）。
	if !c.gitCheckpointSectionDefined {
		c.GitCheckpoint = DefaultGitCheckpointConfig()
	} else {
		gitCfgDefaults := DefaultGitCheckpointConfig()
		if c.GitCheckpoint.AgentBranchPrefix == "" {
			c.GitCheckpoint.AgentBranchPrefix = gitCfgDefaults.AgentBranchPrefix
		}
		if c.GitCheckpoint.CheckpointTagPrefix == "" {
			c.GitCheckpoint.CheckpointTagPrefix = gitCfgDefaults.CheckpointTagPrefix
		}
	}

	if c.TUI.Keybindings.Edit.SubmitTask == "" {
		c.TUI.Keybindings.Edit.SubmitTask = "alt+s"
	}
	if c.TUI.Keybindings.Edit.CommandMode == "" {
		c.TUI.Keybindings.Edit.CommandMode = "ctrl+e"
	}
	if c.TUI.Keybindings.Edit.ToggleHelp == "" {
		c.TUI.Keybindings.Edit.ToggleHelp = "ctrl+h"
	}
	if c.TUI.Keybindings.Edit.ToggleTimeline == "" {
		c.TUI.Keybindings.Edit.ToggleTimeline = "ctrl+l"
	}
	if c.TUI.Keybindings.Edit.PageDown == "" {
		c.TUI.Keybindings.Edit.PageDown = "ctrl+f"
	}
	if c.TUI.Keybindings.Edit.PageUp == "" {
		c.TUI.Keybindings.Edit.PageUp = "ctrl+b"
	}
	if c.TUI.Keybindings.Edit.Quit == "" {
		c.TUI.Keybindings.Edit.Quit = "ctrl+c"
	}
	if c.TUI.Keybindings.Edit.SwitchModel == "" {
		c.TUI.Keybindings.Edit.SwitchModel = "alt+m"
	}
	if c.TUI.Keybindings.Edit.ToggleDashboard == "" {
		c.TUI.Keybindings.Edit.ToggleDashboard = "alt+d"
	}
	if c.TUI.Keybindings.Edit.NewTab == "" {
		c.TUI.Keybindings.Edit.NewTab = "ctrl+t"
	}
	if c.TUI.Keybindings.Edit.PrevTab == "" {
		c.TUI.Keybindings.Edit.PrevTab = "alt+["
	}
	if c.TUI.Keybindings.Edit.NextTab == "" {
		c.TUI.Keybindings.Edit.NextTab = "alt+]"
	}
	if c.TUI.Keybindings.Edit.ClearSession == "" {
		c.TUI.Keybindings.Edit.ClearSession = "alt+c"
	}
	if c.TUI.Keybindings.Edit.CloseTab == "" {
		c.TUI.Keybindings.Edit.CloseTab = "alt+w"
	}
	for i := 1; i <= 9; i++ {
		var ptr *string
		switch i {
		case 1:
			ptr = &c.TUI.Keybindings.Edit.Tab1
		case 2:
			ptr = &c.TUI.Keybindings.Edit.Tab2
		case 3:
			ptr = &c.TUI.Keybindings.Edit.Tab3
		case 4:
			ptr = &c.TUI.Keybindings.Edit.Tab4
		case 5:
			ptr = &c.TUI.Keybindings.Edit.Tab5
		case 6:
			ptr = &c.TUI.Keybindings.Edit.Tab6
		case 7:
			ptr = &c.TUI.Keybindings.Edit.Tab7
		case 8:
			ptr = &c.TUI.Keybindings.Edit.Tab8
		case 9:
			ptr = &c.TUI.Keybindings.Edit.Tab9
		}
		if *ptr == "" {
			*ptr = fmt.Sprintf("alt+%d", i)
		}
	}

	if c.TUI.Keybindings.Command.ScrollDown == "" {
		c.TUI.Keybindings.Command.ScrollDown = "j"
	}
	if c.TUI.Keybindings.Command.ScrollUp == "" {
		c.TUI.Keybindings.Command.ScrollUp = "k"
	}
	if c.TUI.Keybindings.Command.PageDown == "" {
		c.TUI.Keybindings.Command.PageDown = "f"
	}
	if c.TUI.Keybindings.Command.PageUp == "" {
		c.TUI.Keybindings.Command.PageUp = "b"
	}
	if c.TUI.Keybindings.Command.EditMode == "" {
		c.TUI.Keybindings.Command.EditMode = "i"
	}
	if c.TUI.Keybindings.Command.CmdToggleHelp == "" {
		c.TUI.Keybindings.Command.CmdToggleHelp = "?"
	}
	if c.TUI.Keybindings.Command.SwitchModel == "" {
		c.TUI.Keybindings.Command.SwitchModel = "alt+m"
	}
	if c.TUI.Keybindings.Command.ToggleDashboard == "" {
		c.TUI.Keybindings.Command.ToggleDashboard = "alt+d"
	}
	if c.TUI.Keybindings.Command.Quit == "" {
		c.TUI.Keybindings.Command.Quit = "ctrl+c"
	}

	return nil
}

type EnhancedCommanderConfig struct {
	// Enable 已删：压缩曾经要 enable && enable_context_compression 同时为真，而模板把两个都写成 false —— 只留这个描述性的键。
	//
	// EnableContextCompression 缺省为**开**：Go 零值 false 分不出"没写这个键"与"显式 false"，
	// 所以存在性记在 contextCompressionKeyDefined（LoadFromFile 从解码元数据写入），
	// 读取一律走 ContextCompressionEnabled()（别直接读字段 —— 字段本身分不出这两者）。
	// validate() 会把缺省值写回字段本身，保证事后读字段的路径（plasma 默认值等）口径一致。
	EnableContextCompression bool `toml:"enable_context_compression" json:"enable_context_compression"`

	// contextCompressionKeyDefined 记录 TOML 里是否写过 enable_context_compression。
	// 未导出：它不是一个可配置项，只是存在性标记（BurntSushi/toml 忽略未导出字段）。
	contextCompressionKeyDefined bool

	ContextCompressionThreshold int `toml:"context_compression_threshold" json:"context_compression_threshold"`

	ToolResultKeepTokens int `toml:"tool_result_keep_tokens" json:"tool_result_keep_tokens"`

	EnableUltimateCompression bool `toml:"enable_ultimate_compression" json:"enable_ultimate_compression"`

	UltimateCompressionKeepPlans int `toml:"ultimate_compression_keep_plans" json:"ultimate_compression_keep_plans"`
}

// ContextCompressionEnabled 是主动上下文压缩总开关的**唯一**读取口径：
// 没写 enable_context_compression → true（缺省启用）；显式 false → false。
func (e EnhancedCommanderConfig) ContextCompressionEnabled() bool {
	if !e.contextCompressionKeyDefined {
		return true
	}
	return e.EnableContextCompression
}

// ContextCompressionExplicitlyDisabled 报告配置里是否**显式**写了
// enable_context_compression = false（诊断用：把"用户主动关掉"与"缺省启用"分开记）。
func (e EnhancedCommanderConfig) ContextCompressionExplicitlyDisabled() bool {
	return e.contextCompressionKeyDefined && !e.EnableContextCompression
}

type CodeSeekConfig struct {
	BinaryPath     string   `toml:"binary_path"`
	MCPArgs        []string `toml:"mcp_args"`
	RequestTimeout int      `toml:"request_timeout"`
	// ReadyTimeout 是**单次** initialize 握手的预算（秒，≤0 → mcp 包 120s 兜底）：冷启动建索引要几分钟，用请求上限 request_timeout 去等会把健康的 server 判成握手失败。
	ReadyTimeout int `toml:"ready_timeout"`
}

// 上游内部 CDP 超时必须覆盖最长 wait（browser_wait 上限 60s），外层单次调用超时又要比它更大，否则抢在内层之前把进程杀掉，模型只看到"命令超时"。
const (
	MinBrowserCDPTimeout     = 65 * time.Second
	MinBrowserCommandTimeout = 75 * time.Second
)

// Go 侧不直接讲 CDP：所有浏览器动作都是 exec 一次外部 browser-control CLI 子命令。
type BrowserConfig struct {
	Enabled bool `toml:"enabled"`

	// BinaryPath 为空时按 ~/.yagent/bin/browser-control → $PATH 依次查找。
	BinaryPath string `toml:"binary_path"`
	// ChromePath 透传给 BROWSER_CONTROL_CHROME；为空则由 CLI 自动探测 Chrome/Chromium。
	ChromePath string `toml:"chrome_path"`

	// Mode: headless | headful | attach。attach 表示只连 CDPURL，不启动浏览器。
	Mode string `toml:"mode"`
	// CDPURL 是 attach 模式要连的端点，如 http://127.0.0.1:9222。
	CDPURL string `toml:"cdp_url"`
	// 自启端口起点，递增找空闲；刻意避开 9222/9223：上游在没有任何 CDP 环境变量时会硬扫这两个端口，会串到别的浏览器实例上。
	CDPPortBase int `toml:"cdp_port_base"`

	CDPTimeout     time.Duration `toml:"cdp_timeout"`     // → BROWSER_CONTROL_TIMEOUT（上游默认仅 15s）
	CommandTimeout time.Duration `toml:"command_timeout"` // 单次 CLI 调用上限

	IdleTTL   time.Duration `toml:"idle_ttl"`   // 空闲超过它就关掉我们自己启动的 Chrome
	MaxChrome int           `toml:"max_chrome"` // 进程内 Chrome 实例上限

	WorkspaceRoot string        `toml:"workspace_root"` // 空 → ~/.yagent/data/browser
	WorkspaceTTL  time.Duration `toml:"workspace_ttl"`  // 过期工作区清理

	MaxOutputBytes int    `toml:"max_output_bytes"`
	DialogPolicy   string `toml:"dialog_policy"` // accept | dismiss | ask

	AllowedDomains []string `toml:"allowed_domains"`
	DeniedDomains  []string `toml:"denied_domains"`

	ProfileDir string `toml:"profile_dir"`
}

func (b *BrowserConfig) applyDefaults() {
	d := DefaultBrowserConfig()
	if b.Mode == "" {
		b.Mode = d.Mode
	}
	if b.CDPPortBase <= 0 {
		b.CDPPortBase = d.CDPPortBase
	}
	if b.CDPTimeout <= 0 {
		b.CDPTimeout = d.CDPTimeout
	}
	if b.CommandTimeout <= 0 {
		b.CommandTimeout = d.CommandTimeout
	}
	if b.IdleTTL <= 0 {
		b.IdleTTL = d.IdleTTL
	}
	if b.MaxChrome <= 0 {
		b.MaxChrome = d.MaxChrome
	}
	if b.WorkspaceTTL <= 0 {
		b.WorkspaceTTL = d.WorkspaceTTL
	}
	if b.MaxOutputBytes <= 0 {
		b.MaxOutputBytes = d.MaxOutputBytes
	}
	if b.DialogPolicy == "" {
		b.DialogPolicy = d.DialogPolicy
	}
	if b.DeniedDomains == nil {
		b.DeniedDomains = d.DeniedDomains
	}
}

// [browser] 整表缺省时的取值；cdp_timeout/command_timeout 取的是执行层保底下限（65s/75s），因为上游 CDP 超时必须覆盖最长 wait（60s），而外层判定要比内层晚。
func DefaultBrowserConfig() BrowserConfig {
	return BrowserConfig{
		Enabled:        true,
		Mode:           "headless",
		CDPPortBase:    9333,
		CDPTimeout:     MinBrowserCDPTimeout,
		CommandTimeout: MinBrowserCommandTimeout,
		IdleTTL:        15 * time.Minute,
		MaxChrome:      1,
		WorkspaceTTL:   72 * time.Hour,
		MaxOutputBytes: 24000,
		DialogPolicy:   "accept",
		DeniedDomains: []string{
			"*.local", "localhost", "127.0.0.1", "::1",
			"192.168.0.0/16", "10.0.0.0/8", "172.16.0.0/12", "169.254.0.0/16",
		},
	}
}

type TUIConfig struct {
	Keybindings KeybindingsConfig `toml:"keybindings"`
}

type KeybindingsConfig struct {
	Edit    EditKeybindings    `toml:"edit"`
	Command CommandKeybindings `toml:"command"`
}

type EditKeybindings struct {
	SubmitTask      string `toml:"submit_task"`
	CommandMode     string `toml:"command_mode"`
	ToggleHelp      string `toml:"toggle_help"`
	ToggleTimeline  string `toml:"toggle_timeline"`
	PageDown        string `toml:"page_down"`
	PageUp          string `toml:"page_up"`
	Quit            string `toml:"quit"`
	SwitchModel     string `toml:"switch_model"`
	ToggleDashboard string `toml:"toggle_dashboard"`
	NewTab          string `toml:"new_tab"`
	PrevTab         string `toml:"prev_tab"`
	NextTab         string `toml:"next_tab"`
	ClearSession    string `toml:"clear_session"`
	CloseTab        string `toml:"close_tab"`
	Tab1            string `toml:"tab_1"`
	Tab2            string `toml:"tab_2"`
	Tab3            string `toml:"tab_3"`
	Tab4            string `toml:"tab_4"`
	Tab5            string `toml:"tab_5"`
	Tab6            string `toml:"tab_6"`
	Tab7            string `toml:"tab_7"`
	Tab8            string `toml:"tab_8"`
	Tab9            string `toml:"tab_9"`
}

type CommandKeybindings struct {
	ScrollDown      string `toml:"scroll_down"`
	ScrollUp        string `toml:"scroll_up"`
	PageDown        string `toml:"page_down"`
	PageUp          string `toml:"page_up"`
	EditMode        string `toml:"edit_mode"`
	CmdToggleHelp   string `toml:"toggle_help"`
	SwitchModel     string `toml:"switch_model"`
	ToggleDashboard string `toml:"toggle_dashboard"`
	Quit            string `toml:"quit"`
}
