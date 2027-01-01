package config

import (
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"yagent/internal/telemetry"
)

type ProviderConfig struct {
	Model         string  `toml:"model"`
	Temperature   float64 `toml:"temperature"`
	MaxTokens     int     `toml:"max_tokens"`
	ContextWindow int     `toml:"context_window"`
	APIBaseURL    string  `toml:"api_base_url"`
	APIKey        string  `toml:"api_key"`
	// Alternative to a plaintext api_key (shared multi-machine config / keeping secrets out of git); the expansion happens in exactly one place, validate(), see ApplyAPIKeyEnv.
	APIKeyEnv string `toml:"api_key_env,omitempty"`

	ReasoningEffort string `toml:"reasoning_effort,omitempty"`

	ApiFormat string `toml:"api_format,omitempty"`

	FallbackProviders []FallbackProvider `toml:"fallback_providers,omitempty"`
}

func (p *ProviderConfig) IsAnthropic() bool {
	return strings.EqualFold(p.ApiFormat, "anthropic")
}

// The expansion happens only here, so both engines and NewClient read the same field; a missing variable returns an error, and whether that is fatal is decided by validate per the effective provider.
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

// UnmarshalTOML is the single decode entry point for both spellings of fallback_providers:
//
//	fallback_providers = ["deepseek_v4_pro"]                          # short form: bare string
//	fallback_providers = [{ provider = "deepseek_v4_pro", weight = 10 }] # long form: inline table
//
// In toml.Decoder, Unmarshaler takes precedence over encoding.TextUnmarshaler, so the short
// string form also lands here (data is a string) and reuses UnmarshalText directly; the short
// form is parsed in that one place only. Without this method the long form fails to decode:
// "TOML value has type map[string]any; destination has type primitive (string-like)"
// (TextUnmarshaler got applied to the inline table).
func (fp *FallbackProvider) UnmarshalTOML(v any) error {
	switch x := v.(type) {
	case string:
		return fp.UnmarshalText([]byte(x))
	case map[string]any:
		*fp = FallbackProvider{}
		for key, raw := range x {
			switch strings.ToLower(strings.TrimSpace(key)) {
			case "provider":
				name, ok := raw.(string)
				if !ok {
					return fmt.Errorf("fallback_providers 表项的 provider 必须是字符串，实际是 %T", raw)
				}
				fp.Provider = strings.TrimSpace(name)
			case "weight":
				w, ok := fallbackWeight(raw)
				if !ok {
					return fmt.Errorf("fallback_providers 表项的 weight 必须是整数，实际是 %v (%T)", raw, raw)
				}
				fp.Weight = w
			default:
				return fmt.Errorf("fallback_providers 表项只认 provider / weight，多出了 %q", key)
			}
		}
		if fp.Provider == "" {
			return fmt.Errorf("fallback_providers 表项缺少 provider（%v）", x)
		}
		return nil
	default:
		return fmt.Errorf("fallback_providers 只支持字符串或 { provider, weight } 表，实际是 %T", v)
	}
}

// fallbackWeight normalizes the integer decoded from TOML to int. The toml library hands out
// int64; the int case is for maps built by hand in the program (tests / callers of the previous
// UnmarshalTOML).
func fallbackWeight(raw any) (int, bool) {
	switch w := raw.(type) {
	case int64:
		return int(w), true
	case int:
		return w, true
	default:
		return 0, false
	}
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
	// MetaRetryCount serves two meanings with the same number: Meta's "retry after invalid JSON" and plasma's "regenerate after a compile failure".
	MetaRetryCount int `toml:"meta_retry_count"`

	DelegateIdleTimeout time.Duration `toml:"delegate_idle_timeout" json:"delegate_idle_timeout" yaml:"delegate_idle_timeout"`

	// DelegateTotalTimeout is the total duration cap for one delegation (activity heartbeats
	// cannot renew it). Three states: 0/unset = DefaultDelegateTotalTimeout(20m); negative =
	// explicitly disabled (wait forever, validate warns); positive = use the configured value.
	// Execution sends a 30s heartbeat, so the idle watchdog keeps being renewed and this total
	// cap is the only gate that closes out a sub-agent that never finishes.
	DelegateTotalTimeout time.Duration `toml:"delegate_total_timeout" json:"delegate_total_timeout" yaml:"delegate_total_timeout"`

	// DelegateQueueTimeout is the queueing cap for one delegate_* call waiting on a concurrency
	// slot (default 10m, folded into agents.NormalizeDelegateQueueTimeout). 0/unset = default;
	// a negative value is clamped to 0 in validate(). It only governs "queueing for a slot":
	// a timeout fails just this call back to the model, while delegations already running
	// finish. Unlike delegate_total_timeout, 0 here does not mean "unlimited" -- unlimited
	// queueing is exactly the disease it cures.
	DelegateQueueTimeout time.Duration `toml:"delegate_queue_timeout" json:"delegate_queue_timeout" yaml:"delegate_queue_timeout"`

	MaxParallelReadOnlyTools int `toml:"max_parallel_readonly_tools" json:"max_parallel_readonly_tools" yaml:"max_parallel_readonly_tools"`

	// Same convention as max_parallel_readonly_tools: 1 = strictly serial, <=0 = unset (default 2), >8 is clamped to 8.
	MaxParallelDelegations int `toml:"max_parallel_delegations" json:"max_parallel_delegations" yaml:"max_parallel_delegations"`

	// MaxExitPayloadBytes is the byte cap for agent_exit's raw arguments (default 32768, folded
	// into agents.NormalizeMaxExitPayloadBytes). 0 = unset (default); a negative value is clamped
	// to 0 in validate(). There is no "turn it off" semantics: turning it off would make the
	// exit path the only channel left without a budget.
	MaxExitPayloadBytes int `toml:"max_exit_payload_bytes" json:"max_exit_payload_bytes" yaml:"max_exit_payload_bytes"`

	// ToolResultMaxTokens is the token budget for a single tool result entering messages /
	// rollout (default 4000, see DefaultToolResultMaxTokens). **0 = no limit** (falls back to
	// the old zero-gate behavior, an explicit escape hatch); a negative value is normalized to 0
	// in validate() with a warning. Whether the key was written is expressed by the raw-layer
	// pointer (rawAgent.ToolResultMaxTokens: nil = absent -> normalizeAgent fills in
	// DefaultToolResultMaxTokens, an explicit 0 is copied as 0), the same pitfall 26 as
	// max_in_flight_requests; what is read here is already the normalized effective value, so
	// there is no leftover existence ambiguity.
	ToolResultMaxTokens int `toml:"tool_result_max_tokens" json:"tool_result_max_tokens" yaml:"tool_result_max_tokens"`

	// MaxDelegationsPerTurn caps how many delegate_* calls a Director turn may **actually
	// launch**. **0 = no limit** (DefaultMaxDelegationsPerTurn, keeping the existing behavior:
	// a turn may delegate as often as it likes), so "key absent" and "explicit 0" mean the same
	// thing and no key-existence check is needed (unlike tool_result_max_tokens).
	// **A negative value returns an error directly in validate(), it is not clamped to 0** --
	// deliberately opposite to tool_result_max_tokens' "clamp negatives to 0"; the reason is
	// written in that section of validate: 0 also means "no limit" here, so clamping a typo to 0
	// would silently hand the user a total gate failure.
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
	// The seventh agent: [agents.llm.browser] used to be an undecoded key that was silently ignored, so Browser could only switch provider through agents.llm.use_provider or the global default.
	Browser *AgentLLMOverride `toml:"browser,omitempty"`
}

type ToolLLMOverride struct {
	UseProvider string `toml:"use_provider"`

	// Timeout is the budget for one LLM call of this tool; 0 = unset, falls back to CogToolTimeout.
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
	// PTC is the switch and budget for Programmatic Tool Calling (docs/ptc-design.md section 14).
	// It lives under [tools] rather than at top level: it is a property of the tool surface, in
	// the same family as [tools.deferred].
	PTC PTCConfig `toml:"ptc"`
	// Sandbox is the OS-level isolation config for run_bash / PTC
	// (docs/sandbox-implementation-design.md section 7.1). Also a tool-surface concern: it
	// constrains exactly the two code-execution surfaces [tools.deferred] and [tools.ptc].
	Sandbox SandboxConfig `toml:"sandbox"`
}

type LLMConfig struct {
	Timeout time.Duration `toml:"timeout" json:"timeout" yaml:"timeout"`

	MaxRetries int `toml:"max_retries" json:"max_retries" yaml:"max_retries"`

	StepRetries int `toml:"step_retries" json:"step_retries" yaml:"step_retries"`

	CircuitBreakerThreshold int `toml:"circuit_breaker_threshold" json:"circuit_breaker_threshold" yaml:"circuit_breaker_threshold"`

	CircuitBreakerResetTimeout time.Duration `toml:"circuit_breaker_reset_timeout" json:"circuit_breaker_reset_timeout" yaml:"circuit_breaker_reset_timeout"`

	// EnableFallback is the master gate for provider-level failover (llm.Client's
	// getOrCreateEngine reads it). **No toml tag**: the TOML key [llm] enable_fallback was
	// removed, and the value is derived by the raw layer from "does any provider have a
	// non-empty fallback_providers" (anyFallbackProviders in raw.go); keeping a toml tag would
	// only suggest it can still be configured from TOML.
	EnableFallback bool `json:"enable_fallback" yaml:"enable_fallback"`

	FallbackMaxRetries int `toml:"fallback_max_retries" json:"fallback_max_retries" yaml:"fallback_max_retries"`

	// Cap on provider calls in flight at once across the whole process (429 is a global provider property, not per engine). **Explicit 0 = unlimited**, yet "key absent" also parses to 0 -- the decision must look at key existence (section 11 pitfall 26).
	MaxInFlightRequests int `toml:"max_in_flight_requests" json:"max_in_flight_requests" yaml:"max_in_flight_requests"`

	// In-stream idle watchdog: abort the request after this long without any chunk / SSE event (<=0 or <1s falls back to the default). **Cannot be turned off** -- off means "a silently dropped connection blocks forever". Adjustable at runtime.
	StreamIdleTimeout time.Duration `toml:"stream_idle_timeout" json:"stream_idle_timeout" yaml:"stream_idle_timeout"`

	// First-byte (response header) timeout, applied to http.Transport.ResponseHeaderTimeout; <=0 or <1s falls back to the default. **Changing it needs a restart** (the Transport is built when the engine is constructed).
	FirstByteTimeout time.Duration `toml:"first_byte_timeout" json:"first_byte_timeout" yaml:"first_byte_timeout"`

	// Total wall-clock cap for a single attempt (outer safety net, the watchdog is the real workhorse): **0 = no limit**, negative/<1s is treated as 0; leave 0 for streaming (it would equally cut off healthy long streams).
	RetryAttemptTimeout time.Duration `toml:"retry_attempt_timeout" json:"retry_attempt_timeout" yaml:"retry_attempt_timeout"`
}

type RoutingConfig struct {
	// Mode is "auto" (default; empty means auto) or "fixed" (routing off, using each provider's own config).
	Mode string `toml:"mode"`
	// Baselines overrides each agent's role baseline tier; keys are agent names, values are "fast"|"balanced"|"high".
	Baselines map[string]string `toml:"baselines"`
}

// IsAuto reports whether automatic routing is enabled (an empty Mode is treated as auto).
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

	// Artifact is the read_artifact paging budget (tokens); read_max_tokens=0 = fall back to the old rune behavior.
	Artifact ArtifactConfig `toml:"artifact"`

	// Resume is the budget and switch for "stop / continue" (checkpoint replay).
	Resume ResumeConfig `toml:"resume"`

	// Blueprint is the switch and budget for the repository blueprint (directory-level navigation + prose submitted by Repo).
	Blueprint BlueprintConfig `toml:"blueprint"`

	// MCP is the config surface for generic MCP servers (including the built-in codeseek).
	MCP MCPConfig `toml:"mcp"`

	// Skills is the user skill directory and the injection budget.
	Skills SkillsConfig `toml:"skills"`

	// Plasma is the switch and budget for the generative Agent compiler (docs/plasma-architecture.md section 7.4).
	Plasma PlasmaConfig `toml:"plasma"`

	EnhancedCommander EnhancedCommanderConfig `toml:"enhanced_commander" json:"enhanced_commander"`

	TUI TUIConfig `toml:"tui"`

	// Telemetry is the message-body reporting level for OTel traces ([telemetry] content).
	Telemetry TelemetryConfig `toml:"telemetry"`
}

// TelemetryConfig maps to the [telemetry] section.
// Content's valid values are "off" | "ref" | "full"; "" = not written in the file (or an invalid
// value was written), in which case it falls back to the env YAGENT_TELEMETRY_CONTENT, then off.
type TelemetryConfig struct {
	Content string `toml:"content"`
}

// Note: the 12 unexported presence fields on Config (*SectionDefined / *KeyDefined) were deleted
// together with the raw decode layer (raw.go) -- "was this key written" is now expressed only by
// pointers in raw, and the value itself is already normalized in normalizeConfig, so reading a
// field afterwards is unambiguous.

// Removed TOML path -> what to write instead (empty string = the feature no longer exists),
// detected via the decoder's Undecoded(); keys are always lowercase, and only the **longest path
// that will appear** is registered -- the parent table itself never shows up in Undecoded(), so
// child keys are folded upward onto the parent row.
//
// After schema v2 ([llm] merge / [compression] / mass budget-key removal), removed keys fall
// into two kinds:
//   - wholly moved or deleted parent tables (global / agents / routing / codeseek / artifact /
//     enhanced_commander / tools.llm) register only the parent row, and child keys hit it by
//     upward folding;
//   - keys removed from sections that still exist: when there are too many, register the parent
//     (the hint lists "only these keys are left"); renamed keys and keys with a replacement
//     spelling get their own entry so the longest-prefix hit yields an actionable suggestion.
var removedKeyHints = map[string]string{
	"app.enable_streaming":                       "两个引擎恒走流式，这个键从来没有读者",
	"keywords.default_path":                      "词典路径固定为 ~/.yagent/keywords.txt 与 <project>/.yagent/keywords.txt",
	"keywords.hot_reload":                        "热加载代码已移除",
	"keywords.dict":                              "词典名单一路径硬编码，自定义条目没有读者",
	"keywords.disable_completion":                "关键词补全功能已整体删除，补全只剩斜杠 / 技能补全；写了 true 也不会再关掉什么",
	"agent.meta_max_steps":                       "Meta 是一次 LLM 调用，没有 step 循环；只有 meta_retry_count 有意义",
	"enhanced_commander.max_delegation_depth":    "委派深度不由配置决定",
	"git_checkpoint.auto_checkpoint":             "检查点由 git_checkpoint_create 工具在里程碑处创建",
	"git_checkpoint.checkpoint_interval":         "自动检查点的钩子已删除",
	"git_checkpoint.max_checkpoints":             "没有裁剪标签或分支的代码读它",
	"tools.deferred.hot":                         "调档只走 toolspec 画像的 Promote/Demote",
	"tools.deferred.cold":                        "调档只走 toolspec 画像的 Promote/Demote",
	"browser.enable_skills":                      "站点 playbook 注入未实现",
	"codeseek.knowledge":                         "知识注入/整理机制已整体删除，仓库级知识只走 blueprint",
	"tui.keybindings.command.toggle_token_panel": "已并入 alt+d：仪表盘折叠时底部 token 面板直接以单行最小化呈现",

	// -- Whole-section moves / whole-section removals ----------------------------------
	"global":             "provider 配置移到 [llm]（use_provider / timeout / …）与 [llm.providers.<name>]",
	"agents":             "[agents.llm.<agent>] 改为 [llm.agents] 的 map：director = \"provider\"",
	"tools.llm":          "改为 [llm.tools] 的 map：deepthinking = \"provider\"（timeout 键已删除）",
	"routing":            "路由配置移到 [llm.routing]（mode / baselines）",
	"codeseek":           "移到 [llm.codeseek]，只保留 binary_path 一个键",
	"artifact":           "[artifact] 整节已删除：read_artifact / search_artifact 的预算固定取代码默认值",
	"task_timeout":       "移到 [llm] 的 task_timeout",
	"enhanced_commander": "改写成 [compression] level = \"off\" | \"soft\" | \"full\"",

	// -- Resilience keys removed from [llm] --------------------------------------------
	"llm":                               "use_provider / timeout / max_retries / max_in_flight_requests / stream_idle_timeout / task_timeout / providers / agents / tools / routing / codeseek",
	"llm.step_retries":                  "已删除：重试策略只剩 max_retries",
	"llm.circuit_breaker_threshold":     "已删除：熔断器整体移除",
	"llm.circuit_breaker_reset_timeout": "已删除：熔断器整体移除",
	"llm.enable_fallback":               "已删除：有没有兜底由 provider 的 fallback_providers 决定",
	"llm.fallback_max_retries":          "已删除：兜底沿用 max_retries",
	"llm.first_byte_timeout":            "已删除：首字节超时固定为 60s",
	"llm.retry_attempt_timeout":         "已删除：单次尝试只受总预算约束",
	"llm.providers":                     "[llm.providers.<name>] 只认 model / api_base_url / api_key / api_key_env / temperature / max_tokens / reasoning_effort / api_format / fallback_providers",
	"llm.codeseek":                      "[llm.codeseek] 只剩 binary_path（mcp_args / request_timeout / ready_timeout 已删除，固定取代码默认值）",

	// -- Keys removed from [agent] -----------------------------------------------------
	"agent.full_yolo_mode":           "yolo_mode 改为枚举：off | workspace | full",
	"agent.director_max_steps":       "改写成 [agent.max_steps] director = 100",
	"agent.coding_max_steps":         "改写成 [agent.max_steps] coding = 150",
	"agent.repo_max_steps":           "改写成 [agent.max_steps] repo = 50",
	"agent.chat_max_steps":           "改写成 [agent.max_steps] chat = 50",
	"agent.devops_max_steps":         "改写成 [agent.max_steps] devops = 50",
	"agent.browser_max_steps":        "改写成 [agent.max_steps] browser = 200",
	"agent.delegate_idle_timeout":    "已删除：由 [llm].timeout 派生 max(10m, timeout+5m)",
	"agent.delegate_queue_timeout":   "已删除：排队上限固定为 10m",
	"agent.max_exit_payload_bytes":   "已删除：退出载荷上限固定取代码默认值",
	"agent.max_delegations_per_turn": "已删除：一个 turn 内的 delegate_* 次数不再设闸门",

	// -- Renames / inversions ----------------------------------------------------------
	"tools.deferred.disable": "改名 enable（反向）：enable = true 就是以前的 disable = false（缺省 true）",
	"tools.ptc.enabled":      "改名 enable",
	"browser.enabled":        "改名 enable",
	"git_checkpoint.enabled": "改名 enable",

	// -- Sections that survive but lost most of their keys: register the parent only, and let the hint name "which keys are left" --
	"tools.deferred": "只剩 enable（旧键 disable 的反义）与 budget_tokens",
	"tools.ptc":      "只剩 enable（旧键 enabled）与 python；其余键已删除，固定取代码默认值",
	"browser":        "只剩 enable（旧键 enabled）/ binary_path / chrome_path / mode / cdp_url / dialog_policy / allowed_domains / denied_domains；其余键已删除",
	"blackboard":     "只剩 index_max_notes；index_line_chars / summary_max_runes / ttl / max_notes_per_board 已删除，固定取代码默认值",
	"resume":         "只剩 enable；replay_token_budget / max_replay_messages / degrade_on_workspace_change / checkpoint_workspace 已删除，固定取代码默认值",
	"blueprint":      "只剩 enable / inject_into；index_max_tokens / prose_budget_tokens / export_path 已删除，固定取代码默认值",
	"skills":         "只剩 enable / dirs；inject_into / catalog_max_tokens / catalog_line_chars / body_max_tokens 已删除，固定取代码默认值",
	"plasma":         "只剩 enable / python / store / evolve_enable；其余键已删除，固定取代码默认值",
	"mcp":            "只剩 enable / status_line / max_tools_per_server 与 [[mcp.servers]]；startup_timeout / reconnect_backoff / max_reconnects / status_max_lines 已删除",
	"git_checkpoint": "只剩 enable（旧键 enabled）/ agent_branch_prefix / auto_merge_on_exit；其余键已删除，固定取代码默认值",
	"compression":    "只剩 level = \"off\" | \"soft\" | \"full\" 与 context_compression_threshold / tool_result_keep_tokens（两者 0 或留空 = 取代码默认）",
}

var removedProviderKeyHints = map[string]string{
	"aws_region":     "本仓库没有 Bedrock 专用客户端：请把 api_base_url + api_key 指向 OpenAI-compatible 端点",
	"aws_profile":    "没有读者",
	"model_provider": "没有读者",
	"context_window": "已删除：上下文窗口由模型目录（models catalog）解析，不再按 provider 配置",
}

// When a parent table is hit (e.g. the wholly removed [codeseek.knowledge]) its child keys are no longer reported; it is separately callable so tests can actually assert "this key was named" -- writing only to slog would leave nothing for a test to fail on.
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
		// Provider-table keys have their own table: outside [global.llm.providers.<name>.<key>]
		// (old path) and [llm.providers.<name>.<key>] (new path) there is no other layer, so a
		// miss falls back to the generic prefix table.
		switch {
		case len(lower) >= 4 && lower[0] == "llm" && lower[1] == "providers":
			hint, ok = removedProviderKeyHints[lower[3]]
			path = strings.Join(key[:len(key)-1], ".") + "." + lower[3]
		case len(lower) >= 5 && lower[0] == "global" && lower[1] == "llm" && lower[2] == "providers":
			hint, ok = removedProviderKeyHints[lower[4]]
			path = strings.Join(key[:len(key)-1], ".") + "." + lower[4]
		}
		if !ok {
			hint, path, ok = "", "", false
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
	raw := &rawConfig{}
	md, err := toml.DecodeFile(path, raw)
	if err != nil {
		return nil, fmt.Errorf("failed to decode config file: %w", err)
	}
	warnRemovedKeys(md)

	// Decode -> normalize into a complete *Config (all defaults are filled in at this step, so
	// reads afterwards never need to ask "was this key written").
	cfg := normalizeConfig(raw)

	// The global singletons and the config object must share one source: consumers (deep in the
	// execution loop, the TUI, the assembly layer) read the SetGlobalXxx calls below instead of
	// threading Config through as a parameter. Section / key existence is always computed from
	// the raw structs and their pointers (nil = not written); types and signatures stay as they are.
	SetGlobalBlackboard(cfg.Blackboard, BlackboardPresence{
		Section:       raw.Blackboard != nil,
		IndexMaxNotes: raw.Blackboard.indexMaxNotesSet(),
	})
	// The whole [artifact] section was removed: it always uses the table default (the budget is fixed to DefaultArtifactConfig).
	SetGlobalArtifact(cfg.Artifact, ArtifactPresence{})
	SetGlobalResume(cfg.Resume, ResumePresence{
		Section: raw.Resume != nil,
	})
	SetGlobalBlueprint(cfg.Blueprint, BlueprintPresence{
		Section:    raw.Blueprint != nil,
		Enable:     raw.Blueprint.enableSet(),
		InjectInto: raw.Blueprint.injectIntoSet(),
	})
	SetGlobalMCP(cfg.MCP, MCPPresence{
		Section:    raw.MCP != nil,
		Enable:     raw.MCP.enableSet(),
		StatusLine: raw.MCP.statusLineSet(),
	})
	SetGlobalSkills(cfg.Skills, SkillsPresence{
		Section: raw.Skills != nil,
		Enable:  raw.Skills.enableSet(),
	})
	// Normalization rejects invalid durations and invalid grades: the error must be propagated, otherwise a misspelled auto_delegate_min_grade would silently become the default tier.
	if err := SetGlobalPlasma(cfg.Plasma, PlasmaPresence{
		Section: raw.Plasma != nil,
		Enable:  raw.Plasma.enableSet(),
	}); err != nil {
		return nil, fmt.Errorf("config validation failed: %w", err)
	}
	// [tools.ptc] must be loaded **here**: the schematic / tool-surface assembly (NewSurface and
	// WorkspaceGuard in internal/tools) does not go through internal/llm's loading path, and that
	// path alone would leave enabled permanently false.
	SetGlobalPTC(cfg.Tools.PTC, PTCPresence{})
	// [tools.sandbox] likewise must be loaded **here**: the spawns from run_bash and PTC both
	// happen in the assembly layer, which does not go through internal/llm's loading path; that
	// path alone would leave enabled permanently false (the global default). presence is computed
	// from the raw layer's three-level pointers: only an explicitly written enabled is honored.
	SetGlobalSandbox(cfg.Tools.Sandbox, SandboxPresence{Enabled: raw.sandboxEnabledSet()})
	SetGlobalDeferredTools(cfg.Tools.Deferred)
	// The three timeout knobs are loaded here too, once: LoadFromFile is the common entry point
	// of every loading path (CLI / TUI / HTTP), and the values are already normalized to positive
	// numbers in normalize (SetGlobal* rejects non-positive values).
	SetGlobalLLMTimeout(cfg.LLM.Timeout)
	SetGlobalStreamIdleTimeout(cfg.LLM.StreamIdleTimeout)
	SetGlobalFirstByteTimeout(cfg.LLM.FirstByteTimeout)
	// [telemetry] content: the message-body reporting level for traces. An explicit valid value
	// -> overrides the env YAGENT_TELEMETRY_CONTENT; absent (or invalid, normalize has set "")
	// -> clear the override and fall back to env / the off default. Only the runtime override
	// atomic may be used, never rebuilding state with telemetry.Init (that flushes and stops the
	// old store/exporter).
	if m, ok := telemetry.ParseContentMode(cfg.Telemetry.Content); ok {
		telemetry.SetContentMode(m)
	} else {
		telemetry.ResetContentMode()
	}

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
		return fmt.Errorf("'use_provider' must be specified in [llm]")
	}

	if c.Global.LLM == nil || len(c.Global.LLM.Providers) == 0 {
		return fmt.Errorf("no providers configured in LLM section")
	}

	// An MCP server's name goes into the tool name prefix (mcp__<name>__<tool>); a one-character typo yields "the tool name does not match" rather than an error, so reject it here and not at assembly time.
	if err := validateMCPServers(c.MCP); err != nil {
		return err
	}

	// api_key_env is expanded into APIKey in exactly one place, after which the source no longer matters; a missing variable on the effective provider = startup failure (naming the variable), on other providers it only warns.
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
		// Map values are copies, so the expanded result must be written back; otherwise GetProvider later still sees an empty key.
		c.Global.LLM.Providers[name] = p
	}

	activeProvider, err := c.GetProvider(effectiveProvider)
	if err != nil {
		return err
	}

	if activeProvider.Model == "" {
		return fmt.Errorf("model must be specified for provider '%s'", effectiveProvider)
	}

	// api_key/api_base_url are treated the same for every provider (no Bedrock exemption, section 11 pitfall 14); never return early here -- default normalization follows, and an early return would leave max steps, [browser] defaults and the TUI keybindings stuck at zero values.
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
	// delegate_total_timeout has three states: 0/unset -> fill in DefaultDelegateTotalTimeout(20m);
	// negative -> **explicitly disable the total cap** (kept as is; agents.NewDirectorAgent folds
	// it to 0 = no limit); positive -> use the configured value.
	//
	// A negative value must not be clamped to 0 any more (it was before P1-B): 0 now means "use
	// the 20m default", so clamping would silently put a 20m cap on someone asking to wait
	// forever and would also make "unset" and "explicitly disabled" indistinguishable.
	switch {
	case c.Agent.DelegateTotalTimeout < 0:
		slog.Warn("delegate_total_timeout 为负：显式禁用委派总上限（委派将无限等待，只剩空闲看门狗兜底）",
			"delegate_total_timeout", c.Agent.DelegateTotalTimeout,
			"hint", "删掉该键取默认 20m，或写一个正数（如 \"30m\"）")
	case c.Agent.DelegateTotalTimeout == 0:
		c.Agent.DelegateTotalTimeout = DefaultDelegateTotalTimeout
	}
	// delegate_queue_timeout's 0 has meaning (use the 10m default, see
	// agents.NormalizeDelegateQueueTimeout); a negative value has none: treat it as "unset" with
	// a warning, lest it turn into a queue cap that expires immediately.
	if c.Agent.DelegateQueueTimeout < 0 {
		slog.Warn("delegate_queue_timeout 为负，按未配置处理（取默认 10m）",
			"delegate_queue_timeout", c.Agent.DelegateQueueTimeout)
		c.Agent.DelegateQueueTimeout = 0
	}
	// agent_exit payload cap: a negative value is treated as "unset" (0 is folded to the 32 KiB
	// default by agents.NormalizeMaxExitPayloadBytes). No upper clamp: 32 KiB is a default, not a
	// safety limit, and raising it is an explicit choice.
	if c.Agent.MaxExitPayloadBytes < 0 {
		slog.Warn("max_exit_payload_bytes 为负，按未配置处理（取默认 32768）",
			"max_exit_payload_bytes", c.Agent.MaxExitPayloadBytes)
		c.Agent.MaxExitPayloadBytes = 0
	}
	// tool_result_max_tokens' 0 has meaning (no limit), and the 4000 default is already filled in
	// by normalizeConfig ("key absent" = raw pointer nil -> DefaultToolResultMaxTokens), so only
	// dirty-value clamping is left here.
	if c.Agent.ToolResultMaxTokens < 0 {
		slog.Warn("tool_result_max_tokens 为负，按 0（不限制）处理",
			"tool_result_max_tokens", c.Agent.ToolResultMaxTokens,
			"hint", "删掉该键取默认 4000，或显式写 0 表示不做写入侧预算")
		c.Agent.ToolResultMaxTokens = 0
	}
	// max_delegations_per_turn **rejects** a negative value (returns an error), deliberately
	// unlike the neighboring tool_result_max_tokens' "clamp negatives to 0 and warn"; this is not a
	// missing normalization:
	//   - both keys' 0 means "no limit", but tool_result_max_tokens still has
	//     DefaultToolResultMaxTokens(4000) as a code-guaranteed default, so clamping to 0 only
	//     falls back to an existing, explicit behavior;
	//   - max_delegations_per_turn is the **only** budget that closes out "unlimited delegation in
	//     one turn" and has no default gate at all (the default is 0 = no limit). Silently
	//     clamping -1 to 0 turns one config typo into a total gate failure with no signal at all
	//     -- exactly the shape this key exists to eliminate (a live incident delegated 13 times in
	//     one turn).
	// The error asks the user to make an explicit choice between "delete the key (= no limit)"
	// and "write a positive number".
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
	// Warn when the total cap is smaller than the derived idle timeout (warn only, never change
	// the value: silently rewriting a user's number makes it impossible to tell afterwards which
	// one took effect). Note the 20m default just filled in above goes through this same rule: the
	// default llm timeout of 10m -> derived idle 15m < 20m, no warning; once [llm] timeout > 15m
	// (derived idle > 20m) it warns, and then the user really should raise delegate_total_timeout
	// explicitly -- the message already carries both numbers.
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
	// A negative [tools.llm.<slot>.timeout] is treated as "unset" (it would expire the ctx on the spot); normalization and the watchdog warning happen only in cogToolSlots, the actual consumer of the field (CogToolTimeout is the single parse point).
	for _, slot := range cogToolSlots {
		if override := c.getToolOverride(slot); override != nil && override.Timeout < 0 {
			slog.Warn("[tools.llm] 的 timeout 为负，按未配置处理", "tool", slot, "timeout", override.Timeout)
			override.Timeout = 0
		}
	}
	// thinking / micro_agent also accept a timeout key but never read it (the budget comes from the outer ctx): setting it is silently ineffective, so name it explicitly.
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
			// Execution sends activity heartbeats so idle will not kill it; what actually arrives first is the non-renewable delegate_total_timeout.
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
	// max_in_flight_requests' 0 has meaning ("unlimited") and the default 8 is already filled in
	// by normalizeConfig ("key absent" = raw pointer nil); a negative value has no meaning, so
	// treat it as absent.
	if c.LLM.MaxInFlightRequests < 0 {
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
	// The two compression switches have already been folded into booleans by [compression] level
	// in normalizeConfig (default full = both on), so only an observability warning remains here
	// -- do not let "why did compression not take effect" become a guessing game afterwards.
	if !c.EnhancedCommander.EnableContextCompression {
		slog.Warn("主动上下文压缩已禁用（[compression] level = \"off\"），仅保留超限兜底",
			"key", "compression.level",
			"hint", "改成 soft 或 full 即恢复")
	}

	c.Browser.applyDefaults()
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

	// The section defaults are already filled in by normalizeConfig and booleans always respect
	// the user's zero value; only the two prefixes are covered here (an empty agent_branch_prefix
	// would produce a broken branch name like "/<session>").
	gitCfgDefaults := DefaultGitCheckpointConfig()
	if c.GitCheckpoint.AgentBranchPrefix == "" {
		c.GitCheckpoint.AgentBranchPrefix = gitCfgDefaults.AgentBranchPrefix
	}
	if c.GitCheckpoint.CheckpointTagPrefix == "" {
		c.GitCheckpoint.CheckpointTagPrefix = gitCfgDefaults.CheckpointTagPrefix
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
	// Mirrors the new schema's [compression] level (off | soft | full, default full):
	//   full  -> (EnableContextCompression=true,  EnableUltimateCompression=true)
	//   soft  -> (true,  false)
	//   off   -> (false, false)
	// Both booleans are folded by normalizeConfig, so reading the field reads the effective value
	// and no existence marker is needed any more.
	EnableContextCompression bool `toml:"enable_context_compression" json:"enable_context_compression"`

	// The two keys below live in the [compression] section (same section as level, decoded in
	// place by the raw layer; 0 or absent = "use the code default"): at 0 the threshold is
	// resolved by compression.ResolveThresholdInfo from the model catalog window, and
	// ToolResultKeepTokens is backfilled with 200 by validate. Both are set in the compression row
	// of the alt+m model settings panel (blank = delete the key = use the code default; takes
	// effect on the next start after saving).
	ContextCompressionThreshold int `toml:"context_compression_threshold" json:"context_compression_threshold"`

	ToolResultKeepTokens int `toml:"tool_result_keep_tokens" json:"tool_result_keep_tokens"`

	// EnableUltimateCompression is the third tier (ultimate compression) switch; it keeps no
	// count cap and by default retains every Thought & Plan block (over budget, ApplyUltimate's
	// loop guard trims them down).
	EnableUltimateCompression bool `toml:"enable_ultimate_compression" json:"enable_ultimate_compression"`

	// compressionLevelDefined records whether [compression] level has already been folded into the
	// two booleans above by normalizeCompression. Unexported: it is not a configurable item, just an
	// existence marker (BurntSushi/toml ignores unexported fields).
	//
	// Why it is still needed: the false zero value cannot tell "the whole [compression] section is
	// absent (default full)" from `level = "off"`. Paths that never went through LoadFromFile
	// (assembly points that construct EnhancedCommanderConfig directly, test fixtures) only have
	// the zero value and must be read as the full default -- the same semantics as
	// enable_context_compression defaulting to on before the refactor.
	compressionLevelDefined bool
}

// ContextCompressionEnabled is the **single** read path for the proactive context compression
// master switch: a normalized config reads the boolean folded from [compression] level; an
// unnormalized zero value (compressionLevelDefined=false) is read as the default level = "full"
// -> enabled.
func (e EnhancedCommanderConfig) ContextCompressionEnabled() bool {
	if !e.compressionLevelDefined {
		return true
	}
	return e.EnableContextCompression
}

// ContextCompressionExplicitlyDisabled reports whether the config turned proactive compression
// off (for diagnostics: to record "the user turned it off" separately from "enabled by default").
func (e EnhancedCommanderConfig) ContextCompressionExplicitlyDisabled() bool {
	return e.compressionLevelDefined && !e.EnableContextCompression
}

type CodeSeekConfig struct {
	BinaryPath     string   `toml:"binary_path"`
	MCPArgs        []string `toml:"mcp_args"`
	RequestTimeout int      `toml:"request_timeout"`
	// ReadyTimeout is the budget for the **single** initialize handshake (seconds, <=0 -> the mcp package falls back to 120s): building the index on a cold start takes minutes, and waiting with the request cap request_timeout would declare a healthy server a handshake failure.
	ReadyTimeout int `toml:"ready_timeout"`
}

// The upstream internal CDP timeout must cover the longest wait (browser_wait caps at 60s), and the outer single-call timeout must be larger still; otherwise it kills the process before the inner one fires and the model only sees "command timed out".
const (
	MinBrowserCDPTimeout     = 65 * time.Second
	MinBrowserCommandTimeout = 75 * time.Second
)

// The Go side does not speak CDP directly: every browser action execs one external browser-control CLI subcommand.
type BrowserConfig struct {
	Enabled bool `toml:"enabled"`

	// When BinaryPath is empty, look it up as ~/.yagent/bin/browser-control, then $PATH.
	BinaryPath string `toml:"binary_path"`
	// ChromePath is passed through as BROWSER_CONTROL_CHROME; when empty the CLI auto-detects Chrome/Chromium.
	ChromePath string `toml:"chrome_path"`

	// Mode: headless | headful | attach. attach means connecting to CDPURL only, without starting a browser.
	Mode string `toml:"mode"`
	// CDPURL is the endpoint attach mode connects to, e.g. http://127.0.0.1:9222.
	CDPURL string `toml:"cdp_url"`
	// Starting port for self-started instances, incremented to find a free one; deliberately avoids 9222/9223: with no CDP env var set, upstream hard-scans those two ports and would cross over to another browser instance.
	CDPPortBase int `toml:"cdp_port_base"`

	CDPTimeout     time.Duration `toml:"cdp_timeout"`     // -> BROWSER_CONTROL_TIMEOUT (upstream defaults to only 15s)
	CommandTimeout time.Duration `toml:"command_timeout"` // cap for a single CLI call

	IdleTTL   time.Duration `toml:"idle_ttl"`   // shut down the Chrome we started once idle for this long
	MaxChrome int           `toml:"max_chrome"` // cap on in-process Chrome instances

	WorkspaceRoot string        `toml:"workspace_root"` // empty -> ~/.yagent/data/browser
	WorkspaceTTL  time.Duration `toml:"workspace_ttl"`  // stale workspace cleanup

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

// Values used when the whole [browser] table is absent; cdp_timeout/command_timeout take the execution layer's floor (65s/75s), because the upstream CDP timeout must cover the longest wait (60s) and the outer decision has to come later than the inner one.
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
