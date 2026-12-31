// 本文件是配置的「raw 解码层」：把 TOML 解成一组与最终 schema 一一对应的中间结构，
// 再由 normalizeConfig 映射满 *Config（含全部默认值）。
//
// 为什么要有这一层：Config 是要被六个 Agent、TUI、LLM 引擎读的运行时对象，它的导出字段
// 带着历史包袱（名字/类型不能改），而 TOML 面需要能独立演进。两层分开之后，
// 「缺省为真」「显式 0 有语义」这类判定只需要在这一层用指针表达一次
// （nil = 没写这个键），不必再散落成 Config 上的非导出 presence 布尔字段。
package config

import (
	"log/slog"
	"sort"
	"strings"
	"time"
)

// rawConfig 与最终 TOML schema 的顶层段一一对应；某段为 nil 表示那个段整体没写。
type rawConfig struct {
	LLM           *rawLLM           `toml:"llm"`
	Agent         *rawAgent         `toml:"agent"`
	Tools         *rawTools         `toml:"tools"`
	Compression   *rawCompression   `toml:"compression"`
	Browser       *rawBrowser       `toml:"browser"`
	MCP           *rawMCP           `toml:"mcp"`
	Skills        *rawSkills        `toml:"skills"`
	Blackboard    *rawBlackboard    `toml:"blackboard"`
	Resume        *rawResume        `toml:"resume"`
	Blueprint     *rawBlueprint     `toml:"blueprint"`
	Plasma        *rawPlasma        `toml:"plasma"`
	GitCheckpoint *rawGitCheckpoint `toml:"git_checkpoint"`
	TUI           *TUIConfig        `toml:"tui"`
	Telemetry     *rawTelemetry     `toml:"telemetry"`
}

// rawTelemetry 对应 [telemetry]：目前只有 content（OTel trace 的消息体上报档位
// off | ref | full）。用指针区分「这个键没写」与「写了值」—— 没写要落回
// telemetry 包的 env 口径（YAGENT_TELEMETRY_CONTENT），写了就得盖过 env。
type rawTelemetry struct {
	Content *string `toml:"content"`
}

// rawLLM 对应合并后的 [llm]（原 [global.llm] + [llm] + 根级 task_timeout）。
type rawLLM struct {
	UseProvider         string                 `toml:"use_provider"`
	Timeout             time.Duration          `toml:"timeout"`
	MaxRetries          int                    `toml:"max_retries"`
	MaxInFlightRequests *int                   `toml:"max_in_flight_requests"` // 显式 0 = 不限
	StreamIdleTimeout   time.Duration          `toml:"stream_idle_timeout"`
	TaskTimeout         time.Duration          `toml:"task_timeout"`
	Providers           map[string]rawProvider `toml:"providers"`
	Agents              map[string]string      `toml:"agents"`
	Tools               map[string]string      `toml:"tools"`
	Routing             *RoutingConfig         `toml:"routing"`
	CodeSeek            *rawCodeSeek           `toml:"codeseek"`
}

// rawProvider 对应 [llm.providers.<name>]。context_window 已删除（上下文窗口由模型目录解析）。
type rawProvider struct {
	Model             string             `toml:"model"`
	APIBaseURL        string             `toml:"api_base_url"`
	APIKey            string             `toml:"api_key"`
	APIKeyEnv         string             `toml:"api_key_env"`
	Temperature       float64            `toml:"temperature"`
	MaxTokens         int                `toml:"max_tokens"`
	ReasoningEffort   string             `toml:"reasoning_effort"`
	ApiFormat         string             `toml:"api_format"`
	FallbackProviders []FallbackProvider `toml:"fallback_providers"`
}

// rawCodeSeek 对应 [llm.codeseek]，只保留 binary_path。
type rawCodeSeek struct {
	BinaryPath string `toml:"binary_path"`
}

// rawAgent 对应 [agent]。
type rawAgent struct {
	YoloMode                 string         `toml:"yolo_mode"` // off | workspace | full
	Lang                     string         `toml:"lang"`
	ToolResultMaxTokens      *int           `toml:"tool_result_max_tokens"` // 显式 0 = 不做写入侧预算
	MaxParallelReadOnlyTools int            `toml:"max_parallel_readonly_tools"`
	MaxParallelDelegations   int            `toml:"max_parallel_delegations"`
	DelegateTotalTimeout     time.Duration  `toml:"delegate_total_timeout"`
	MetaRetryCount           int            `toml:"meta_retry_count"`
	MaxSteps                 map[string]int `toml:"max_steps"`
}

// rawTools 对应 [tools]：deferred / ptc / sandbox 三个子段。
type rawTools struct {
	Deferred *rawDeferredTools `toml:"deferred"`
	PTC      *rawPTC           `toml:"ptc"`
	Sandbox  *rawSandbox       `toml:"sandbox"`
}

type rawDeferredTools struct {
	Enable       *bool `toml:"enable"` // 缺省为 true（旧键是反义的 disable）
	BudgetTokens int   `toml:"budget_tokens"`
}

type rawPTC struct {
	Enable *bool  `toml:"enable"` // 旧键是 enabled
	Python string `toml:"python"`
}

// rawSandbox 对应 [tools.sandbox]（docs/sandbox-implementation-design.md §7.1）。
// enabled 用指针：字段零值是 false 而缺省是 true，只有指针能区分"没写"与"显式关掉"；
// network 的零值与缺省同为 false（写 false 与不写同义），所以仍是普通 bool。
type rawSandbox struct {
	Enabled         *bool    `toml:"enabled"`
	Profile         string   `toml:"profile"`
	Network         bool     `toml:"network"`
	MinTier         string   `toml:"min_tier"`
	ExtraReadPaths  []string `toml:"extra_read_paths"`
	ExtraWritePaths []string `toml:"extra_write_paths"`
	DenyPaths       []string `toml:"deny_paths"`
	EnvPassthrough  []string `toml:"env_passthrough"`
}

// rawCompression 对应 [compression]：level 是 off | soft | full（缺省 full）；
// 两个数值键没写或写了 <=0 = 「取代码默认」（阈值由 compression.ResolveThresholdInfo 按模型
// 目录窗口解析，截断保留量由 compression.DefaultToolResultKeepTokens 兜底），所以用指针表达
// 「写过没有」，与 schema v2 之前 [enhanced_commander] 里的同名键不是同一段。
type rawCompression struct {
	Level                       string `toml:"level"`
	ContextCompressionThreshold *int   `toml:"context_compression_threshold"`
	ToolResultKeepTokens        *int   `toml:"tool_result_keep_tokens"`
}

// rawBrowser 对应 [browser]。其余旧键（cdp_timeout / idle_ttl / max_chrome …）已删除，
// 由 DefaultBrowserConfig 填默认值。
type rawBrowser struct {
	Enable         *bool    `toml:"enable"` // 旧键是 enabled
	BinaryPath     string   `toml:"binary_path"`
	ChromePath     string   `toml:"chrome_path"`
	Mode           string   `toml:"mode"`
	CDPURL         string   `toml:"cdp_url"`
	DialogPolicy   string   `toml:"dialog_policy"`
	AllowedDomains []string `toml:"allowed_domains"`
	DeniedDomains  []string `toml:"denied_domains"`
}

// rawMCP 对应 [mcp]（[[mcp.servers]] 的字段一字未改，直接解进 MCPServerConfig）。
type rawMCP struct {
	Enable            *bool             `toml:"enable"`
	StatusLine        *bool             `toml:"status_line"`
	MaxToolsPerServer int               `toml:"max_tools_per_server"`
	Servers           []MCPServerConfig `toml:"servers"`
}

type rawSkills struct {
	Enable *bool    `toml:"enable"`
	Dirs   []string `toml:"dirs"`
}

type rawBlackboard struct {
	IndexMaxNotes *int `toml:"index_max_notes"` // 显式 0 = 关掉索引注入
}

type rawResume struct {
	Enable *bool `toml:"enable"`
}

type rawBlueprint struct {
	Enable     *bool    `toml:"enable"`
	InjectInto []string `toml:"inject_into"` // nil = 没写；[] = 一处都不注入
}

type rawPlasma struct {
	Enable       *bool  `toml:"enable"`
	Python       string `toml:"python"`
	Store        string `toml:"store"`
	EvolveEnable bool   `toml:"evolve_enable"`
}

type rawGitCheckpoint struct {
	Enable            *bool  `toml:"enable"` // 旧键是 enabled
	AgentBranchPrefix string `toml:"agent_branch_prefix"`
	AutoMergeOnExit   bool   `toml:"auto_merge_on_exit"`
}

// ── presence 判定：「这个键写了没有」= 指针非 nil；「这个段存在没有」= 段结构体非 nil。
// 传给 SetGlobalXxx 的 XxxPresence 一律由这几个小函数取值，不在调用点重复写 nil 判断。

func ptrSet[T any](p *T) bool { return p != nil }

func (r *rawMCP) enableSet() bool     { return r != nil && ptrSet(r.Enable) }
func (r *rawMCP) statusLineSet() bool { return r != nil && ptrSet(r.StatusLine) }

func (r *rawSkills) enableSet() bool { return r != nil && ptrSet(r.Enable) }

func (r *rawResume) enableSet() bool { return r != nil && ptrSet(r.Enable) }

func (r *rawBlueprint) enableSet() bool     { return r != nil && ptrSet(r.Enable) }
func (r *rawBlueprint) injectIntoSet() bool { return r != nil && r.InjectInto != nil }

func (r *rawPlasma) enableSet() bool { return r != nil && ptrSet(r.Enable) }

func (r *rawBlackboard) indexMaxNotesSet() bool { return r != nil && ptrSet(r.IndexMaxNotes) }

func (r *rawLLM) maxInFlightSet() bool { return r != nil && ptrSet(r.MaxInFlightRequests) }

func (r *rawAgent) toolResultMaxTokensSet() bool { return r != nil && ptrSet(r.ToolResultMaxTokens) }

// sandboxEnabledSet 要穿过 rawConfig → rawTools → rawSandbox 三层指针，
// 因此挂在 rawConfig 上（其他 presence 判定都是单层，方法直接挂在各自的 raw 段上）。
// 任一层为 nil 都是"键没出现过"→ false，由 SetGlobalSandbox 回落到缺省 true。
func (rc *rawConfig) sandboxEnabledSet() bool {
	if rc == nil || rc.Tools == nil || rc.Tools.Sandbox == nil {
		return false
	}
	return ptrSet(rc.Tools.Sandbox.Enabled)
}

// normalizeConfig 把 raw 层映射成完整的 *Config（含所有默认值）。
//
// 语义契约：
//   - 指针非 nil 的键采用用户值（哪怕它是 false 或 0）；指针 nil 的键取程序保证默认值。
//   - 段缺失 == 该段所有键都没写（与旧实现「整表缺省」那一支等价）。
//   - 被删掉的键在这里无处可写，只能取默认值。
func normalizeConfig(rc *rawConfig) *Config {
	cfg := &Config{}

	normalizeLLM(cfg, rc)
	normalizeAgent(cfg, rc)
	normalizeTools(cfg, rc)
	normalizeCompression(cfg, rc)
	normalizeBrowser(cfg, rc)
	normalizeMCP(cfg, rc)
	normalizeSkills(cfg, rc)
	normalizeBlackboard(cfg, rc)
	normalizeResume(cfg, rc)
	normalizeBlueprint(cfg, rc)
	normalizePlasma(cfg, rc)
	normalizeGitCheckpoint(cfg, rc)
	normalizeTelemetry(cfg, rc)

	cfg.Artifact = DefaultArtifactConfig()
	if rc.TUI != nil {
		cfg.TUI = *rc.TUI
	}
	return cfg
}

func normalizeLLM(cfg *Config, rc *rawConfig) {
	sec := rc.LLM
	if sec == nil {
		sec = &rawLLM{}
	}

	// 起点是 DefaultLLMConfig：被删掉的韧性键（step_retries / circuit_breaker_* /
	// first_byte_timeout / retry_attempt_timeout）从此只有默认值。
	// enable_fallback 同属被删的键，但它不是"取默认值"就能完事的：见下方 providers 循环后的推导。
	cfg.LLM = *DefaultLLMConfig()
	if sec.Timeout != 0 {
		cfg.LLM.Timeout = sec.Timeout
	}
	if sec.MaxRetries > 0 {
		cfg.LLM.MaxRetries = sec.MaxRetries
	}
	if sec.MaxInFlightRequests != nil {
		cfg.LLM.MaxInFlightRequests = *sec.MaxInFlightRequests
	}
	if sec.StreamIdleTimeout != 0 {
		cfg.LLM.StreamIdleTimeout = sec.StreamIdleTimeout
	}
	// fallback_max_retries 已从 TOML 删除：旧默认是"未写（0）→ 跟随 max_retries"，
	// validate() 里那条 0 → MaxRetries 的规则只在值为 0 时才生效，所以这里显式补上。
	cfg.LLM.FallbackMaxRetries = cfg.LLM.MaxRetries
	cfg.TaskTimeout = sec.TaskTimeout

	providers := make(map[string]ProviderConfig, len(sec.Providers))
	for name, rp := range sec.Providers {
		providers[name] = ProviderConfig{
			Model:             rp.Model,
			Temperature:       rp.Temperature,
			MaxTokens:         rp.MaxTokens,
			APIBaseURL:        rp.APIBaseURL,
			APIKey:            rp.APIKey,
			APIKeyEnv:         rp.APIKeyEnv,
			ReasoningEffort:   rp.ReasoningEffort,
			ApiFormat:         rp.ApiFormat,
			FallbackProviders: rp.FallbackProviders,
		}
	}
	cfg.Global.LLM = &GlobalLLMConfig{UseProvider: sec.UseProvider, Providers: providers}

	// enable_fallback 已从 TOML 删除（schema v2 迁移说明：有 fallback_providers 即生效）：
	// 字段留在 Config 上是因为消费方（llm.Client 的 getOrCreateEngine）仍以它做总闸门，
	// 所以这里由「任一 provider 配了非空兜底链」推导出它 —— 否则该字段只有 defaults.go
	// 的 false 一个来源，fallback_providers 会白配。
	cfg.LLM.EnableFallback = anyFallbackProviders(providers)

	// [llm.agents]：agent 名 → provider 名（原 [agents.llm.<agent>] 的 7 个具名表）。
	for _, name := range sortedKeys(sec.Agents) {
		override := &AgentLLMOverride{UseProvider: strings.TrimSpace(sec.Agents[name])}
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "director":
			cfg.Agents.LLM.Director = override
		case "coding":
			cfg.Agents.LLM.Coding = override
		case "repo":
			cfg.Agents.LLM.Repo = override
		case "chat":
			cfg.Agents.LLM.Chat = override
		case "meta":
			cfg.Agents.LLM.Meta = override
		case "devops":
			cfg.Agents.LLM.DevOps = override
		case "browser":
			cfg.Agents.LLM.Browser = override
		default:
			slog.Warn("[llm.agents] 里有不认识的 agent 名，已忽略",
				"agent", name,
				"expected", "director / coding / repo / chat / meta / devops / browser")
		}
	}

	// [llm.tools]：工具名 → provider 名（原 [tools.llm.<tool>] 的 4 个具名表）。
	for _, name := range sortedKeys(sec.Tools) {
		override := &ToolLLMOverride{UseProvider: strings.TrimSpace(sec.Tools[name])}
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "thinking":
			cfg.Tools.LLM.Thinking = override
		case "deepthinking":
			cfg.Tools.LLM.DeepThinking = override
		case "design":
			cfg.Tools.LLM.Design = override
		case "micro_agent":
			cfg.Tools.LLM.MicroAgent = override
		default:
			slog.Warn("[llm.tools] 里有不认识的工具名，已忽略",
				"tool", name,
				"expected", "thinking / deepthinking / design / micro_agent")
		}
	}

	if sec.Routing != nil {
		cfg.Routing = *sec.Routing
	}
	if sec.CodeSeek != nil {
		cfg.CodeSeek.BinaryPath = sec.CodeSeek.BinaryPath
	}
}

// anyFallbackProviders 报告是否有任一 provider 配了非空兜底链 —— 这是
// LLMConfig.EnableFallback 唯一的来源（TOML 键 [llm] enable_fallback 已删除）。
// 兜底链里的名字是否存在不在这里判：NewFallbackEngine 自己跳过不存在的 provider，
// 这里只看"配没配"。
func anyFallbackProviders(providers map[string]ProviderConfig) bool {
	for _, p := range providers {
		if len(p.FallbackProviders) > 0 {
			return true
		}
	}
	return false
}

func normalizeAgent(cfg *Config, rc *rawConfig) {
	sec := rc.Agent
	if sec == nil {
		sec = &rawAgent{}
	}

	cfg.Agent.SpeakLang = sec.Lang

	// tool_result_max_tokens 的 0 有语义（不做写入侧预算），所以缺省值由指针决定。
	cfg.Agent.ToolResultMaxTokens = DefaultToolResultMaxTokens
	if sec.ToolResultMaxTokens != nil {
		cfg.Agent.ToolResultMaxTokens = *sec.ToolResultMaxTokens
	}

	cfg.Agent.MaxParallelReadOnlyTools = sec.MaxParallelReadOnlyTools
	cfg.Agent.MaxParallelDelegations = sec.MaxParallelDelegations
	cfg.Agent.DelegateTotalTimeout = sec.DelegateTotalTimeout
	cfg.Agent.MetaRetryCount = sec.MetaRetryCount

	cfg.Agent.YoloMode, cfg.Agent.FullYoloMode = parseYoloMode(sec.YoloMode)

	// [agent.max_steps]：未写的 agent 取 DefaultMaxSteps 的对应值。
	cfg.Agent.DirectorMaxSteps = maxStepsOrDefault(sec.MaxSteps, "director", DefaultMaxSteps.Director)
	cfg.Agent.CodingMaxSteps = maxStepsOrDefault(sec.MaxSteps, "coding", DefaultMaxSteps.Coding)
	cfg.Agent.RepoMaxSteps = maxStepsOrDefault(sec.MaxSteps, "repo", DefaultMaxSteps.Repo)
	cfg.Agent.ChatMaxSteps = maxStepsOrDefault(sec.MaxSteps, "chat", DefaultMaxSteps.Chat)
	cfg.Agent.DevOpsMaxSteps = maxStepsOrDefault(sec.MaxSteps, "devops", DefaultMaxSteps.DevOps)
	cfg.Agent.BrowserMaxSteps = maxStepsOrDefault(sec.MaxSteps, "browser", DefaultMaxSteps.Browser)
	for _, name := range sortedKeys(sec.MaxSteps) {
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "director", "coding", "repo", "chat", "devops", "browser":
		default:
			slog.Warn("[agent.max_steps] 里有不认识的 agent 名，已忽略",
				"agent", name,
				"expected", "director / coding / repo / chat / devops / browser")
		}
	}
}

func maxStepsOrDefault(steps map[string]int, agent string, def int) int {
	for name, v := range steps {
		if strings.EqualFold(strings.TrimSpace(name), agent) {
			if v <= 0 {
				return def
			}
			return v
		}
	}
	return def
}

// parseYoloMode 把 [agent] yolo_mode 枚举折成两个布尔：
// off → (false,false)；workspace → (true,false)；full → (true,true)。认不出来的值按 off 并告警。
func parseYoloMode(v string) (yolo, full bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "off":
		return false, false
	case "workspace":
		return true, false
	case "full":
		return true, true
	default:
		slog.Warn("[agent] yolo_mode 取值不认识，按 off 处理",
			"value", v, "expected", "off / workspace / full")
		return false, false
	}
}

func normalizeTools(cfg *Config, rc *rawConfig) {
	deferred := DefaultDeferredToolsConfig()
	ptc := DefaultPTCConfig()
	// sandbox 从整表缺省起步：段/键没写就取缺省（尤其 enabled=true，零值 false 会静默关掉沙箱）。
	// Profile / MinTier 的枚举归一化与告警只在 SetGlobalSandbox 一处做，两个口径会漂。
	sandbox := DefaultSandboxConfig()
	if rc.Tools != nil {
		if d := rc.Tools.Deferred; d != nil {
			if d.Enable != nil {
				deferred.Disable = !*d.Enable
			}
			if d.BudgetTokens != 0 {
				deferred.BudgetTokens = d.BudgetTokens
			}
		}
		if p := rc.Tools.PTC; p != nil {
			if p.Enable != nil {
				ptc.Enabled = *p.Enable
			}
			if p.Python != "" {
				ptc.Python = p.Python
			}
		}
		if s := rc.Tools.Sandbox; s != nil {
			if s.Enabled != nil {
				sandbox.Enabled = *s.Enabled
			}
			if s.Profile != "" {
				sandbox.Profile = s.Profile
			}
			// network 缺省与零值同为 false，写 false 与不写同义，直接取。
			sandbox.Network = s.Network
			if s.MinTier != "" {
				sandbox.MinTier = s.MinTier
			}
			if len(s.ExtraReadPaths) > 0 {
				sandbox.ExtraReadPaths = s.ExtraReadPaths
			}
			if len(s.ExtraWritePaths) > 0 {
				sandbox.ExtraWritePaths = s.ExtraWritePaths
			}
			if len(s.DenyPaths) > 0 {
				sandbox.DenyPaths = s.DenyPaths
			}
			if len(s.EnvPassthrough) > 0 {
				sandbox.EnvPassthrough = s.EnvPassthrough
			}
		}
	}
	cfg.Tools.Deferred = deferred
	cfg.Tools.PTC = ptc
	cfg.Tools.Sandbox = sandbox
}

// normalizeCompression 把 [compression] 整段折成 EnhancedCommanderConfig：
// level → 两个布尔；两个数值键（context_compression_threshold / tool_result_keep_tokens）在这里
// 就地透传，写了 <=0 与没写同义（保持 0 = 取代码默认，由 internal/compression 兜底解析）。
func normalizeCompression(cfg *Config, rc *rawConfig) {
	level := strings.ToLower(strings.TrimSpace(compressionLevel(rc)))
	ec := EnhancedCommanderConfig{}
	switch level {
	case "off":
		// (false, false)
	case "soft":
		ec.EnableContextCompression = true
	case "", "full":
		ec.EnableContextCompression = true
		ec.EnableUltimateCompression = true
	default:
		slog.Warn("[compression] level 取值不认识，按 full 处理",
			"value", level, "expected", "off / soft / full")
		ec.EnableContextCompression = true
		ec.EnableUltimateCompression = true
	}
	if rc != nil && rc.Compression != nil {
		if c := rc.Compression.ContextCompressionThreshold; c != nil && *c > 0 {
			ec.ContextCompressionThreshold = *c
		}
		if k := rc.Compression.ToolResultKeepTokens; k != nil && *k > 0 {
			ec.ToolResultKeepTokens = *k
		}
	}
	// 标记「level 已折算过」：没经过本函数的零值 EnhancedCommanderConfig 才会被
	// ContextCompressionEnabled() 当成缺省 full（见 config.go 的 compressionLevelDefined）。
	ec.compressionLevelDefined = true
	cfg.EnhancedCommander = ec
}

func compressionLevel(rc *rawConfig) string {
	if rc == nil || rc.Compression == nil {
		return ""
	}
	return rc.Compression.Level
}

func normalizeBrowser(cfg *Config, rc *rawConfig) {
	b := DefaultBrowserConfig()
	if r := rc.Browser; r != nil {
		if r.Enable != nil {
			b.Enabled = *r.Enable
		}
		if r.BinaryPath != "" {
			b.BinaryPath = r.BinaryPath
		}
		if r.ChromePath != "" {
			b.ChromePath = r.ChromePath
		}
		if r.Mode != "" {
			b.Mode = r.Mode
		}
		if r.CDPURL != "" {
			b.CDPURL = r.CDPURL
		}
		if r.DialogPolicy != "" {
			b.DialogPolicy = r.DialogPolicy
		}
		if r.AllowedDomains != nil {
			b.AllowedDomains = r.AllowedDomains
		}
		if r.DeniedDomains != nil {
			b.DeniedDomains = r.DeniedDomains
		}
	}
	cfg.Browser = b
}

func normalizeMCP(cfg *Config, rc *rawConfig) {
	m := DefaultMCPConfig()
	if r := rc.MCP; r != nil {
		if r.Enable != nil {
			m.Enable = *r.Enable
		}
		if r.StatusLine != nil {
			m.StatusLine = *r.StatusLine
		}
		if r.MaxToolsPerServer > 0 {
			m.MaxToolsPerServer = r.MaxToolsPerServer
		}
		m.Servers = r.Servers
	}
	cfg.MCP = m
}

func normalizeSkills(cfg *Config, rc *rawConfig) {
	s := DefaultSkillsConfig()
	if r := rc.Skills; r != nil {
		if r.Enable != nil {
			s.Enable = *r.Enable
		}
		s.Dirs = r.Dirs
	}
	cfg.Skills = s
}

func normalizeBlackboard(cfg *Config, rc *rawConfig) {
	b := DefaultBlackboardConfig()
	if r := rc.Blackboard; r != nil && r.IndexMaxNotes != nil {
		b.IndexMaxNotes = *r.IndexMaxNotes
	}
	cfg.Blackboard = b
}

func normalizeResume(cfg *Config, rc *rawConfig) {
	r := DefaultResumeConfig()
	if s := rc.Resume; s != nil && s.Enable != nil {
		r.Enable = *s.Enable
	}
	cfg.Resume = r
}

func normalizeBlueprint(cfg *Config, rc *rawConfig) {
	b := DefaultBlueprintConfig()
	if r := rc.Blueprint; r != nil {
		if r.Enable != nil {
			b.Enable = *r.Enable
		}
		// nil = 没写这个键 → 默认三处；显式 [] = 用户就是要关掉全部注入。
		if r.InjectInto != nil {
			b.InjectInto = r.InjectInto
		}
	}
	cfg.Blueprint = b
}

func normalizePlasma(cfg *Config, rc *rawConfig) {
	p := DefaultPlasmaConfig()
	if r := rc.Plasma; r != nil {
		if r.Enable != nil {
			p.Enable = *r.Enable
		}
		if strings.TrimSpace(r.Python) != "" {
			p.Python = strings.TrimSpace(r.Python)
		}
		if strings.TrimSpace(r.Store) != "" {
			p.Store = strings.TrimSpace(r.Store)
		}
		p.EvolveEnable = r.EvolveEnable
	}
	cfg.Plasma = p
}

func normalizeGitCheckpoint(cfg *Config, rc *rawConfig) {
	g := DefaultGitCheckpointConfig()
	if r := rc.GitCheckpoint; r != nil {
		if r.Enable != nil {
			g.Enabled = *r.Enable
		}
		if strings.TrimSpace(r.AgentBranchPrefix) != "" {
			g.AgentBranchPrefix = strings.TrimSpace(r.AgentBranchPrefix)
		}
		g.AutoMergeOnExit = r.AutoMergeOnExit
	}
	cfg.GitCheckpoint = g
}

// normalizeTelemetry 归一化 [telemetry]：content 只认 off | ref | full（trim + 小写），
// 非法值按「没写」处理（置 ""，由 telemetry 包回落到 env / 默认 off）——
// 拼错一个档位不该把 trace 悄悄切成 full，那会把消息体全量写进 trace 文件。
func normalizeTelemetry(cfg *Config, rc *rawConfig) {
	t := TelemetryConfig{}
	if rc != nil && rc.Telemetry != nil && rc.Telemetry.Content != nil {
		v := strings.ToLower(strings.TrimSpace(*rc.Telemetry.Content))
		switch v {
		case "off", "ref", "full":
			t.Content = v
		default:
			slog.Warn("[telemetry] content 取值不认识，按未设置处理",
				"value", *rc.Telemetry.Content, "expected", "off / ref / full")
		}
	}
	cfg.Telemetry = t
}

// sortedKeys 让 map 迭代有确定顺序（告警与测试输出可预期）。
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
