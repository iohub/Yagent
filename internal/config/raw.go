// This file is the config "raw decoding layer": it decodes TOML into a set of intermediate structs mirroring the
// final schema one to one, which normalizeConfig then maps into a full *Config (defaults included).
//
// Why this layer exists: Config is the runtime object read by six Agents, the TUI and the LLM engine, and its
// exported fields carry historical baggage (names and types cannot change) while the TOML surface has to evolve
// on its own. With the two layers apart, decisions like "true by default" or "an explicit 0 has meaning" need only
// be expressed once with a pointer here (nil = the key was not written) instead of unexported presence booleans on Config.
package config

import (
	"log/slog"
	"sort"
	"strings"
	"time"
)

// rawConfig mirrors the top-level sections of the final TOML schema; a nil section means that section was not written at all.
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

// rawTelemetry corresponds to [telemetry]: currently only content (the OTel trace body reporting level
// off | ref | full). A pointer distinguishes "this key was not written" from "written with a value" - not
// written falls back to the telemetry package's env rule (YAGENT_TELEMETRY_CONTENT), written must override the env.
type rawTelemetry struct {
	Content *string `toml:"content"`
}

// rawLLM corresponds to the merged [llm] (the old [global.llm] + [llm] + the root-level task_timeout).
type rawLLM struct {
	UseProvider         string                 `toml:"use_provider"`
	Timeout             time.Duration          `toml:"timeout"`
	MaxRetries          int                    `toml:"max_retries"`
	MaxInFlightRequests *int                   `toml:"max_in_flight_requests"` // an explicit 0 = no limit
	StreamIdleTimeout   time.Duration          `toml:"stream_idle_timeout"`
	TaskTimeout         time.Duration          `toml:"task_timeout"`
	Providers           map[string]rawProvider `toml:"providers"`
	Agents              map[string]string      `toml:"agents"`
	Tools               map[string]string      `toml:"tools"`
	Routing             *RoutingConfig         `toml:"routing"`
	CodeSeek            *rawCodeSeek           `toml:"codeseek"`
}

// rawProvider corresponds to [llm.providers.<name>]. context_window has been removed (the context window comes from the model catalog).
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

// rawCodeSeek corresponds to [llm.codeseek] and keeps only binary_path.
type rawCodeSeek struct {
	BinaryPath string `toml:"binary_path"`
}

// rawAgent corresponds to [agent].
type rawAgent struct {
	YoloMode                 string         `toml:"yolo_mode"` // off | workspace | full
	Lang                     string         `toml:"lang"`
	ToolResultMaxTokens      *int           `toml:"tool_result_max_tokens"` // an explicit 0 = no write-side budget
	MaxParallelReadOnlyTools int            `toml:"max_parallel_readonly_tools"`
	MaxParallelDelegations   int            `toml:"max_parallel_delegations"`
	DelegateTotalTimeout     time.Duration  `toml:"delegate_total_timeout"`
	MetaRetryCount           int            `toml:"meta_retry_count"`
	MaxSteps                 map[string]int `toml:"max_steps"`
}

// rawTools corresponds to [tools]: the deferred / ptc / sandbox subsections.
type rawTools struct {
	Deferred *rawDeferredTools `toml:"deferred"`
	PTC      *rawPTC           `toml:"ptc"`
	Sandbox  *rawSandbox       `toml:"sandbox"`
}

type rawDeferredTools struct {
	Enable       *bool `toml:"enable"` // true by default (the old key was the inverse, disable)
	BudgetTokens int   `toml:"budget_tokens"`
}

type rawPTC struct {
	Enable *bool  `toml:"enable"` // the old key was enabled
	Python string `toml:"python"`
}

// rawSandbox corresponds to [tools.sandbox] (docs/sandbox-implementation-design.md §7.1).
// enabled is a pointer: the field zero value is false while the default is true, so only a pointer can tell
// "not written" from "explicitly turned off"; network has default == zero value false, so it stays a plain bool.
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

// rawCompression corresponds to [compression]: level is off | soft | full (default full); the two numeric keys,
// when absent or <= 0, mean "use the code default" (the threshold is resolved by compression.ResolveThresholdInfo
// from the model catalog window, the keep amount falls back to compression.DefaultToolResultKeepTokens), so a
// pointer expresses "was it written" - these are not the same section as the like-named keys in [enhanced_commander] before schema v2.
type rawCompression struct {
	Level                       string `toml:"level"`
	ContextCompressionThreshold *int   `toml:"context_compression_threshold"`
	ToolResultKeepTokens        *int   `toml:"tool_result_keep_tokens"`
}

// rawBrowser corresponds to [browser]. The other old keys (cdp_timeout / idle_ttl / max_chrome ...) have been
// removed; DefaultBrowserConfig fills in the defaults.
type rawBrowser struct {
	Enable         *bool    `toml:"enable"` // the old key was enabled
	BinaryPath     string   `toml:"binary_path"`
	ChromePath     string   `toml:"chrome_path"`
	Mode           string   `toml:"mode"`
	CDPURL         string   `toml:"cdp_url"`
	DialogPolicy   string   `toml:"dialog_policy"`
	AllowedDomains []string `toml:"allowed_domains"`
	DeniedDomains  []string `toml:"denied_domains"`
}

// rawMCP corresponds to [mcp] (the fields of [[mcp.servers]] are unchanged and decode straight into MCPServerConfig).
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
	IndexMaxNotes *int `toml:"index_max_notes"` // an explicit 0 = turn off index injection
}

type rawResume struct {
	Enable *bool `toml:"enable"`
}

type rawBlueprint struct {
	Enable     *bool    `toml:"enable"`
	InjectInto []string `toml:"inject_into"` // nil = not written; [] = inject nowhere
}

type rawPlasma struct {
	Enable       *bool  `toml:"enable"`
	Python       string `toml:"python"`
	Store        string `toml:"store"`
	EvolveEnable bool   `toml:"evolve_enable"`
}

type rawGitCheckpoint struct {
	Enable            *bool  `toml:"enable"` // the old key was enabled
	AgentBranchPrefix string `toml:"agent_branch_prefix"`
	AutoMergeOnExit   bool   `toml:"auto_merge_on_exit"`
}

// Presence checks: "was this key written" = the pointer is non-nil; "does this section exist" = the section struct is non-nil.
// The XxxPresence values passed to SetGlobalXxx all come from these small helpers; call sites do not repeat nil checks.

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

// sandboxEnabledSet has to cross three pointer layers (rawConfig -> rawTools -> rawSandbox),
// so it hangs off rawConfig (the other presence checks are single-level and live on their own raw section).
// A nil layer at any depth means "the key never appeared" -> false, and SetGlobalSandbox falls back to the default true.
func (rc *rawConfig) sandboxEnabledSet() bool {
	if rc == nil || rc.Tools == nil || rc.Tools.Sandbox == nil {
		return false
	}
	return ptrSet(rc.Tools.Sandbox.Enabled)
}

// normalizeConfig maps the raw layer into a full *Config (all defaults included).
//
// Semantic contract:
// - a key with a non-nil pointer takes the user's value (even when it is false or 0); a nil pointer takes the guaranteed default.
// - a missing section == none of that section's keys were written (equivalent to the old implementation's "whole table defaults" branch).
// - a removed key has nowhere to be written here and can only take its default.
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

	// The starting point is DefaultLLMConfig: the removed resilience keys (step_retries / circuit_breaker_* /
	// first_byte_timeout / retry_attempt_timeout) only have their defaults from now on.
	// enable_fallback is also a removed key, but "take the default" is not enough for it: see the derivation after the providers loop below.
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
	// fallback_max_retries has been removed from TOML: the old default was "not written (0) -> follow max_retries",
	// and the 0 -> MaxRetries rule in validate() only applies when the value is 0, so it is filled in explicitly here.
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

	// enable_fallback has been removed from TOML (schema v2 migration: having fallback_providers makes it effective):
	// the field stays on Config because consumers (llm.Client's getOrCreateEngine) still use it as the master switch,
	// so it is derived here from "some provider has a non-empty fallback chain" - otherwise the field would have only
	// defaults.go's false as a source and fallback_providers would be configured for nothing.
	cfg.LLM.EnableFallback = anyFallbackProviders(providers)

	// [llm.agents]: agent name -> provider name (the old [agents.llm.<agent>] named tables).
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

	// [llm.tools]: tool name -> provider name (the old [tools.llm.<tool>] named tables).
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

// anyFallbackProviders reports whether any provider has a non-empty fallback chain - the only source of
// LLMConfig.EnableFallback (the TOML key [llm] enable_fallback has been removed).
// Whether the names in the chain exist is not checked here: NewFallbackEngine skips unknown providers itself,
// so the question here is only "was one configured".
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

	// tool_result_max_tokens' 0 has meaning (no write-side budget), so the default is decided by the pointer.
	cfg.Agent.ToolResultMaxTokens = DefaultToolResultMaxTokens
	if sec.ToolResultMaxTokens != nil {
		cfg.Agent.ToolResultMaxTokens = *sec.ToolResultMaxTokens
	}

	cfg.Agent.MaxParallelReadOnlyTools = sec.MaxParallelReadOnlyTools
	cfg.Agent.MaxParallelDelegations = sec.MaxParallelDelegations
	cfg.Agent.DelegateTotalTimeout = sec.DelegateTotalTimeout
	cfg.Agent.MetaRetryCount = sec.MetaRetryCount

	cfg.Agent.YoloMode, cfg.Agent.FullYoloMode = parseYoloMode(sec.YoloMode)

	// [agent.max_steps]: an agent that does not write it takes the matching value from DefaultMaxSteps.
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

// parseYoloMode folds the [agent] yolo_mode enum into two booleans:
// off -> (false,false); workspace -> (true,false); full -> (true,true). An unrecognised value is treated as off with a warning.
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
	// sandbox starts from the whole-table default: a missing section or key takes the default (especially enabled=true, since the zero value false would silently switch the sandbox off). Profile / MinTier enum
	// normalisation and warnings happen only in SetGlobalSandbox, or the two would drift.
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
			// network's default and zero value are both false, so writing false means the same as not writing it - taken directly.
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

// normalizeCompression folds the whole [compression] section into EnhancedCommanderConfig:
// level -> two booleans; the two numeric keys (context_compression_threshold / tool_result_keep_tokens) are passed
// through as-is, where <= 0 means the same as not written (0 = use the code default, resolved in internal/compression).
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
	// Marks that "level has been folded": only a zero-valued EnhancedCommanderConfig that never went through this
	// function is treated as the default full by ContextCompressionEnabled() (see compressionLevelDefined in config.go).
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
		// nil = this key was not written -> the default three places; an explicit [] = the user really wants all injection off.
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

// normalizeTelemetry normalises [telemetry]: content accepts only off | ref | full (trimmed + lower-cased);
// an invalid value is treated as "not written" (set to "", and the telemetry package falls back to env / default off) -
// a typo in the level must not quietly switch traces to full and write every message body into the trace file.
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

// sortedKeys gives map iteration a definite order (warnings and test output stay predictable).
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
