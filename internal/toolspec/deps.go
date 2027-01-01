package toolspec

import (
	"context"
	"errors"
)

// ToolFunc is the tool executor signature, the same shape as internal/tools' Adapter.
type ToolFunc func(ctx context.Context, params map[string]interface{}) (interface{}, error)

// This file declares the narrow dependencies (ports) the tool executors need. The method names match the
// interfaces of the same name in internal/agents/ports.go, so the agents side only needs a type alias and no adapter.
// They are redeclared here rather than importing agents because this package is a leaf, and the executor
// factories must be shared by both the tools and the agents side.

// FileToolSet is the file operation tool set, naturally implemented by *tools.FileOperationsTool.
type FileToolSet interface {
	ExecuteReadFile(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteListDir(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecutePrintDirTree(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteCreateFile(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteDeleteFile(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteRenameFile(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// SearchToolSet is full-text search, naturally implemented by *tools.SearchOperationsTool.
type SearchToolSet interface {
	ExecuteGrepSearch(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// SysToolSet is shell execution, naturally implemented by *tools.SystemOperationsTool.
type SysToolSet interface {
	ExecuteRunBash(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// EditToolSet is block replacement, naturally implemented by *tools.ReplaceBlockTool.
type EditToolSet interface {
	ExecuteReplaceBlock(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// RepoOps is the codeseek-bridged repository understanding and call graph tools, naturally implemented by *tools.RepoOperationsTool.
type RepoOps interface {
	ExecuteSemanticSearch(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteQueryCodeSkeleton(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteQueryCodeSnippet(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteFindFunctionCallees(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteFindFunctionCallers(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteCallGraph(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// FlowToolSet is flow control, naturally implemented by *tools.FlowControlTool.
type FlowToolSet interface {
	ExecuteAgentExit(ctx context.Context, params map[string]interface{}) (interface{}, error)
	ExecuteAskUserForHelp(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// Thinker is the cognitive reflection tool, naturally implemented by *tools.ThinkingTool (its signature differs
// from the other tools: it takes the whole serialized input, hence Call rather than Execute).
type Thinker interface {
	Call(ctx context.Context, input string) (string, error)
}

// DeepThinker is deep analysis, naturally implemented by *tools.DeepThinkingTool.
type DeepThinker interface {
	Execute(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// Designer is pre-coding design, naturally implemented by *tools.DesignTool.
type Designer interface {
	Execute(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// MicroAgentRunner is isolated sub-LLM inference, naturally implemented by *tools.MicroAgentTool.
type MicroAgentRunner interface {
	Execute(ctx context.Context, params map[string]interface{}) (interface{}, error)
}

// Guard covers workspace boundaries and dangerous-operation authorization, naturally implemented by *tools.WorkspaceGuard.
// Only Check/RequestAuth are used by Adapter; the other methods are not exposed to the tool layer.
type Guard interface {
	Check(toolName string, params map[string]interface{}) (bool, string)
	RequestAuth(ctx context.Context, toolName, reason string) error
}

// BrowserResolver resolves the executor of a browser tool by name.
// Implemented by *tools.BrowserOperationsTool: argv assembly and rendering stay in tools while
// name/schema/capability tags live in the registry; the two sides reconcile via Validate().
type BrowserResolver interface {
	ToolFunc(name string) (ToolFunc, bool)
	Available() (ok bool, reason string)
}

// PlasmaResolver reports whether the generative Agent generator (plasma, ADR-15) is available right now.
//
// Why a port rather than reading the config directly: the answer depends on the `[plasma]` config, an
// interpreter and a zipapp file, none of which are in this package's dependency whitelist; yet the
// availability of `delegate_meta` must be decided here (golden and Surface share the check). The production
// implementation is injected by agents; the probe reports "assembled", as with BrowserResolver: degrade with a reason.
type PlasmaResolver interface {
	Available() (ok bool, reason string)
}

// DelegateFunc is the common step of a delegation tool. target is the target Agent name ("repo"/"coding"/
// "security_auditor" ...); the Director implementation resolves context_refs, writes notes, routes the tier and
// spills over-budget output to disk.
type DelegateFunc func(ctx context.Context, target string, params map[string]interface{}) (interface{}, error)

// SkillSource is everything the Agent side needs from the skill registry, naturally implemented by *skills.Registry.
//
// Only two methods: the catalog (the stable prefix of the system prompt) and the body (fetched on demand by use_skill).
// Listings, sources and bookkeeping stay in the registry - the Agent needs to know nothing beyond
// "which directory did this skill come from".
type SkillSource interface {
	// Catalog renders the catalog block (title, one name: description per line, truncation marker).
	// maxTokens <= 0 means no budget limit. With no skills it returns an empty string so callers do not inject an empty heading.
	Catalog(maxTokens int) string
	// Body fetches one skill's body (already paged by offset/limit).
	// When the name does not exist it returns ErrSkillNotFound so the caller can return the available list.
	Body(name string, offset, limit int) (SkillBody, error)
}

// ErrSkillNotFound means the skill name is not in the registry.
// The executor uses it to tell "no such skill" (return the available list so the model can correct itself) from a real read failure.
var ErrSkillNotFound = errors.New("skill not found")

// SkillBody is everything one use_skill fetch returns.
// AllowedTools is advisory: it is only returned to the model, never enforced or used to change the tool surface (design §6.5).
type SkillBody struct {
	Name         string
	Source       string // "project" | "user" | "extra:<dir>"
	Path         string
	Description  string
	AllowedTools []string
	Arguments    []string
	Text         string // the body already paged by offset/limit (without the front-matter)
	Truncated    bool
	NextOffset   int
}

// PTCatalogEntry is one tool declaration in the PTC manifest: everything the model sees when writing a script.
// Output must be a parseable JSON Schema object (pinned by the programmatic eligibility check in Validate),
// otherwise r["field"] in a script could only be guessed.
type PTCatalogEntry struct {
	Name        string
	Description string
	Parameters  map[string]interface{}
	Output      map[string]interface{}
}

// PTCPort is what programmatic tool calling (PTC) needs from the current tool surface: the manifest of tools
// that may be called from a script, and calling a tool by name. Implemented and injected by *tools.Surface itself
// (deps.PTC = s, the same shape as deps.LoadTool), so callers do not depend on the tools package.
type PTCPort interface {
	// PTCManifest returns the declarations of tools that carry CallerProgrammatic in Callers and are currently available.
	PTCManifest() []PTCatalogEntry
	// PTCCall calls a tool by name; argsJSON is the argument object the script passed.
	// The result is the tool result itself (the {"text": ...} wrapper for string results is described in Schema.Output).
	PTCCall(ctx context.Context, name string, argsJSON string) (interface{}, error)
}

// Deps is everything one tool assembly needs. Built by internal/tools.BuildDeps; each Agent fills in its own
// identity and available scope at Run time. A nil field means the capability is missing: the corresponding Spec is
// judged unavailable by Available() and skipped (the reason is recorded in Surface.Skipped).
type Deps struct {
	// Identity and environment
	AgentName   string
	ProjectPath string
	FullYolo    bool
	BoardID     string // "" -> EffectContext class tools are unavailable

	// Tool implementations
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

	// Plasma is the generator availability port. nil = not assembled: delegate_meta stays off the tool surface and
	// the reason goes into Surface.Skipped (ADR-15: degradation must be visible, not only in a debug log).
	Plasma PlasmaResolver

	// Blueprint is the executor for read_blueprint. It is always non-nil: with no blueprint the tool must return
	// "why there is none + how to fix it" rather than vanish silently from the tool surface (design §8).
	Blueprint ToolFunc

	// ExternalSpecs are tool specs discovered at runtime (MCP). A channel beyond the static registry: they do not
	// enter schemas.json, the golden files or Meta's tool pool - otherwise the invariants "the static registry is
	// read-only" and "a Custom Agent gets no capability the Director lacks" would both break.
	ExternalSpecs []*Spec

	// Skills is the skill read channel. nil = no skills: use_skill must still be present and explain why there are
	// none (the same decision as Blueprint), rather than disappear from the tool surface.
	Skills SkillSource

	// Checkpoint: three executors; nil means this repository/configuration does not support git snapshots.
	CheckpointList     ToolFunc
	CheckpointCreate   ToolFunc
	CheckpointRollback ToolFunc

	// LoadTool is the retrieval entry point for deferred schemas, provided by Surface itself.
	LoadTool ToolFunc
	// PTC is the programmatic calling port, also provided by Surface itself (deps.PTC = s).
	// nil = not assembled: no tool surface can be called back from a PTC script.
	PTC PTCPort
	// DeferSchemas is set to true by NewSurface when deferred mode is on.
	// The availability check for load_tool uses it rather than LoadTool != nil: a probe Deps pre-fills
	// LoadTool, so the latter would not cleanly turn "deferred off" back (load_tool would still be registered).
	DeferSchemas bool

	// Disabled is the set of sub-Agents turned off by -d/--disable-agents, keyed by target name.
	Disabled map[string]bool

	// ResolveTarget reports whether a delegation target currently exists (a built-in Agent or a registered
	// Custom Agent). nil means only the built-in Agents.
	ResolveTarget func(target string) bool
}

// IsDisabled reports whether target was explicitly turned off by -d/--disable-agents.
func (d *Deps) IsDisabled(target string) bool {
	if d == nil || d.Disabled == nil {
		return false
	}
	return d.Disabled[target]
}

// HasBoard reports whether this delegation has a blackboard.
func (d *Deps) HasBoard() bool { return d != nil && d.BoardID != "" }

// ProbeDeps returns a probe Deps with every capability assembled and no Agent disabled.
// Used by golden tests and static checks - it pins the runtime variables of Available, so the
// capability arithmetic of a profile can be pinned into a reviewable file.
func (p Profile) ProbeDeps() *Deps { return p.testDeps() }
