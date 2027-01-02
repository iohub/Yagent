package plasma

import (
	"fmt"
	"strings"
)

// Severity has two tiers: error blocks the build, warning does not block but feeds quality.lint as an evolutionary fitness component.
type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

// Diagnostic codes are a stable contract: the Python side reads them read-only via the manifest, so the code table cannot drift on either side.
// Code families: 0xx parse · 1xx resolve · 2xx typecheck/permission · 3xx consistency/lint (P2) ·
// 5xx verify (P6) · 6xx emit/store (P4) · 7xx load (P4).
const (
	CodeBadJSON        = "PLS-000"
	CodeSchemaVersion  = "PLS-001"
	CodeName           = "PLS-002"
	CodePromptEmpty    = "PLS-003"
	CodeToolsEmpty     = "PLS-004"
	CodeUnknownTool    = "PLS-101"
	CodeOutsidePalette = "PLS-201"
	CodeNoExit         = "PLS-202"
	CodeMaxSteps       = "PLS-203"
	CodeLLMTimeout     = "PLS-204"
	CodeParallelTools  = "PLS-205"
	CodeDenyConflict   = "PLS-206"
	CodeUnknownEffect  = "PLS-207"
	CodeEscalation     = "PLS-210"

	CodeNoExitContract  = "PLS-301"
	CodeParamMismatch   = "PLS-302"
	CodeThoughtContract = "PLS-303"
	CodePromptBudget    = "PLS-304"
	CodeDeadSelection   = "PLS-306"
	CodeDeniedMention   = "PLS-307"

	// 5xx are the stage 5a (structural fixtures) failure family. One failure, one diagnostic; Path points to
	// fixtures.structural[<index>], Reason passes through to note unchanged — the generator uses it to fix the next round.
	CodeFixtureFailed     = "PLS-501" // unregistered fixture type failure (fallback code)
	CodeFixtureExit       = "PLS-502" // exit contract violation: deliverable or exit shape mismatch
	CodeFixtureStepBudget = "PLS-503" // step budget not enforced: stop_kind or step count mismatch
	CodeFixtureToolScope  = "PLS-504" // Surface contains undeclared tools (extra or missing)
	CodeFixturePalette    = "PLS-505" // tool capabilities exceed PlasmaPalette and not approved

	// 6xx are the **persist-phase** code family: store immutability and problem-set lineage separation (P11 Goodhart guard).
	//
	// Like 7xx, they deliberately **do not enter** diagCatalog: that table is the read-only code table published to Python,
	// and Python never writes store; `TestDiagCatalogMatchesCorpus` also requires "every code in the table has been
	// emitted by corpus" — adding persist-phase codes would require a fifth corpus channel, dragging golden and
	// 50 baselines along. The diagnostic codes themselves remain stable contracts (grep-able, assertable), they just do not go in that table.
	CodeStoreImmutable    = "PLS-601" // same hash dir already has bundle.json but bytes differ
	CodeFixtureProvenance = "PLS-602" // problem-set lineage same as mutation lineage (self-set self-test)

	// 7xx are the **load-phase** code family (§6.1 "load phase" section): hash recalculation mismatch / live registry audit failure.
	//
	// They deliberately **do not enter** diagCatalog: that table is the read-only code table published to Python, and Python never reads store;
	// `TestDiagCatalogMatchesCorpus` requires "every code in the table has been emitted by corpus" — corpus runs
	// Elaborate→Compile→VerifyStructural, Load is not on that path. Adding them to the code table would require a fourth corpus channel,
	// dragging golden and 50 baselines along (this phase's hard boundary is "zero golden changes").
	// So 7xx live in the Load layer as constants + readable text; the accounting remains grep-able and assertable.
	CodeLoadTampered = "PLS-701" // disk bytes differ from primary-key hash
	CodeLoadDrift    = "PLS-702" // hash matches but live registry audit (stages 1-3) fails
)

// Diagnostic's Path uses bundle-relative addressing (bundle.tools[3]) so the generator can fix exactly one spot instead of rewriting the whole thing.
//
// json tag is a cross-language contract (P8): diagnostics.json is read by Python's --fix pass,
// keys must be lowercase and stable. Without the tag, encoding/json writes the field name ("Severity"),
// Python reads a different spelling — and it won't error, it will just think every diagnostic is missing severity.
type Diagnostic struct {
	Code     string   `json:"code"`
	Severity Severity `json:"severity"`
	Path     string   `json:"path"`
	Message  string   `json:"message"`
	Note     string   `json:"note,omitempty"`
}

// CodeInfo is one row of the code table: code + its severity at the emission site + a one-line summary.
//
// Severity records **the fixed tier for this code at its emission site** (all 3xx are warning, all 5xx are error,
// PLS-210 is warning, the rest are error). It does not participate in runtime decisions — every diagnostic in
// the Report carries its own Severity — it exists so Python can get a non-drifting code table via the manifest.
type CodeInfo struct {
	Code     string
	Severity Severity
	Summary  string
}

// diagCatalog is the **sole source** of the code table: the const block above gives Go-side references, this table
// publishes Manifest()/DiagCatalog(). Order is by code family (0xx → 5xx), i.e. lexicographic —
// so the order published to Python is deterministic.
//
// Drift is pinned by two tests: TestDiagCatalogMatchesCorpus (codes in table == codes corpus actually
// emitted) and TestCorpusCoversEveryCode (every code must have a corpus case). Adding a code requires
// three-way sync: const, this table, corpus — miss one and it fails.
var diagCatalog = []CodeInfo{
	{CodeBadJSON, SeverityError, "输入不是合法 JSON"},
	{CodeSchemaVersion, SeverityError, "schema_version 不受支持"},
	{CodeName, SeverityError, "name 为空或不是 snake_case"},
	{CodePromptEmpty, SeverityError, "prompt.system 为空"},
	{CodeToolsEmpty, SeverityError, "tools 列表为空"},

	{CodeUnknownTool, SeverityError, "工具名不在活注册表里"},
	{CodeOutsidePalette, SeverityError, "工具能力超出 palette"},
	{CodeNoExit, SeverityError, "工具面缺少 agent_exit"},
	{CodeMaxSteps, SeverityError, "max_steps 超出旋钮范围"},
	{CodeLLMTimeout, SeverityError, "llm_timeout 超出旋钮范围"},
	{CodeParallelTools, SeverityError, "max_parallel_readonly_tools 超出旋钮范围"},
	{CodeDenyConflict, SeverityError, "选中的工具与 policy.deny 冲突"},
	{CodeUnknownEffect, SeverityError, "policy.deny 里出现认不出的能力名"},
	{CodeEscalation, SeverityWarning, "用到 base palette 之外的能力（升级门）"},

	{CodeNoExitContract, SeverityWarning, "prompt 没有写收尾契约"},
	{CodeParamMismatch, SeverityWarning, "prompt 把不存在的参数名与工具写在一起"},
	{CodeThoughtContract, SeverityWarning, "prompt 缺少 Thought & Plan 契约"},
	{CodePromptBudget, SeverityWarning, "system prompt 超出预算"},
	{CodeDeadSelection, SeverityWarning, "选进来却从未在 prompt 里出现的工具"},
	{CodeDeniedMention, SeverityWarning, "prompt 提到了已声明放弃的能力"},

	{CodeFixtureFailed, SeverityError, "结构夹具失败（未登记类型的回落码）"},
	{CodeFixtureExit, SeverityError, "exit 契约违反"},
	{CodeFixtureStepBudget, SeverityError, "步数预算未生效"},
	{CodeFixtureToolScope, SeverityError, "Surface 的工具集合与声明不符"},
	{CodeFixturePalette, SeverityError, "工具能力超出 palette 且未批准"},
}

// DiagCatalog returns a copy of the code table. Returning a copy instead of the package slice: callers (manifest,
// future CLI table rendering) mutating a field should not pollute the next compilation's diagnostics.
func DiagCatalog() []CodeInfo {
	out := make([]CodeInfo, len(diagCatalog))
	copy(out, diagCatalog)
	return out
}

// DiagError lets Elaborate failures carry structured diagnostics instead of just a human sentence.
type DiagError struct {
	Diag Diagnostic
}

func (e *DiagError) Error() string { return e.Diag.Code + ": " + e.Diag.Message }

// Report renders in emission order (phase order + within-phase field/index order), no sorting:
// sorting would erase the causal clue "parse error first or permission error first", and the generator relies on it to decide what to fix first.
// Emission paths never iterate maps, so the order is deterministic.
type Report struct {
	Diagnostics []Diagnostic `json:"diagnostics"`
	// Grade is the highest grade this compilation can achieve; P0 can only produce provisional (5a/5b not yet integrated).
	Grade Grade `json:"grade"`
	// EscalationRequired means this bundle uses capabilities outside the base palette.
	// When true, grade ceiling is pinned at provisional until user approval + behavioral fixtures pass (ADR-4/ADR-9).
	// Even if escalation is approved it must remain true: the guard having fired must leave visible accounting (gotcha 43).
	EscalationRequired bool `json:"escalation_required"`
	// Outcomes are the per-fixture observations from this verification (5a + 5b, in execution order).
	//
	// The only reason they go into Report: at persist time report.json must retain every fixture's conclusion
	// (task §2: `report.json` retains every Outcome). The ratchet still only honors its input —
	// stuffing a "pass" here won't promote the ratchet, omitting it won't turn a pass into a fail.
	Outcomes Outcomes `json:"outcomes,omitempty"`
}

func (r *Report) add(code string, sev Severity, path, msg, note string) {
	r.Diagnostics = append(r.Diagnostics, Diagnostic{
		Code: code, Severity: sev, Path: path, Message: msg, Note: note,
	})
}

func (r *Report) errorf(code, path, msg, note string) {
	r.add(code, SeverityError, path, msg, note)
}

func (r *Report) HasErrors() bool {
	for _, d := range r.Diagnostics {
		if d.Severity == SeverityError {
			return true
		}
	}
	return false
}

// Errors returns only error severity, for callers to decide "can this be assembled".
func (r *Report) Errors() []Diagnostic {
	out := make([]Diagnostic, 0, len(r.Diagnostics))
	for _, d := range r.Diagnostics {
		if d.Severity == SeverityError {
			out = append(out, d)
		}
	}
	return out
}

// Text renders Clang-style diagnostics. note lines are indented to align with the message start.
func (r *Report) Text() string {
	var b strings.Builder
	for _, d := range r.Diagnostics {
		prefix := d.Path + ": "
		fmt.Fprintf(&b, "%s%s[%s]: %s\n", prefix, d.Severity, d.Code, d.Message)
		if d.Note != "" {
			fmt.Fprintf(&b, "%snote: %s\n", strings.Repeat(" ", len(prefix)), d.Note)
		}
	}
	return b.String()
}
