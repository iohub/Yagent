package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"yagent/internal/config"
	"yagent/internal/ptc"
	"yagent/internal/telemetry"
	"yagent/internal/toolspec"
)

// The six ptc_* tools (docs/ptc-design.md §5). Declared in specs_ptc.go.
//
// Division of labour: this file does only three things - read arguments safely, bind the host-side inputs
// (manifest / budget / project path), and turn results and expected failures into JSON the model can read.
// Directory hardening, the check cache and the subprocess protocol all live in internal/ptc and are not reimplemented here.

// ptcTools is the per-call context shared by the six tools. It only holds a deps pointer and does NOT cache the
// manifest or the budget: Surface's visible set changes (cold tools get materialized, delegate_* is added at runtime),
// and caching a manifest would leave ptc.pyi and the check cache hash a round behind; config.GlobalPTC() may also
// be changed at runtime by SetGlobalPTC (the main path in tests). Both are read per call.
type ptcTools struct {
	deps *toolspec.Deps
}

func newPTCTools(d *toolspec.Deps) (*ptcTools, error) {
	if err := require(d.PTC, "PTC"); err != nil {
		return nil, err
	}
	return &ptcTools{deps: d}, nil
}

// manifest turns the currently visible programmatic tool set into a PTC manifest (with the normalisation hash).
func (t *ptcTools) manifest() ptc.Manifest {
	return ptc.BuildManifest(t.deps.PTC.PTCManifest())
}

// ptcLimits maps [tools.ptc] to ptc.Limits. Zero-value fallbacks are already applied in config.SetGlobalPTC
// (the defaults in both places must match item by item: config.DefaultPTCConfig and ptc.DefaultLimits).
func ptcLimits() ptc.Limits {
	c := config.GlobalPTC()
	return ptc.Limits{
		Timeout:          c.Timeout,
		MaxScriptBytes:   c.MaxScriptBytes,
		MaxLines:         c.MaxLines,
		MaxToolCalls:     c.MaxToolCalls,
		MaxEmitBytes:     c.MaxEmitBytes,
		MaxResultBytes:   c.MaxResultBytes,
		MaxDiagnostics:   c.MaxDiagnostics,
		MaxDiagBytes:     c.MaxDiagBytes,
		MaxCheckFailures: c.MaxCheckFailures,
		MemoryLimitMB:    c.MemoryLimitMB,
		Python:           c.Python,
	}
}

// Call instrumentation

// traced wraps the six tools with instrumentation: at the end of a call one yagent.ptc.tool_calls_total is recorded.
//
// It wraps Build's return value rather than putting a defer in each method: one line covers all six, and missing
// one would mean "that call never reached the metrics" - a gap invisible in the data (the tool just looks unused).
// Only the return value is inspected, not out / err themselves - instrumentation never changes tool behaviour.
// Labels are the tool name and the outcome only: script name / script text / arguments / paths never become labels (low cardinality).
func (t *ptcTools) traced(tool string, fn toolspec.ToolFunc) toolspec.ToolFunc {
	return func(ctx context.Context, params map[string]interface{}) (interface{}, error) {
		out, err := fn(ctx, params)
		telemetry.RecordPTCToolCall(tool, ptcOutcome(out, err))
		return out, err
	}
}

// ptcOutcome decides whether a ptc_* call succeeded:
// - a Go error (runner cannot start / disk failure) -> error;
// - the result is {ok:false, error:{...}} (an expected failure or Invalid arguments) -> error;
// - otherwise -> ok. ptc_help / ptc_read have no ok field in their success shape, so a missing field is success: they do
// not talk about "did the write happen", only about "did it error".
func ptcOutcome(out interface{}, err error) string {
	if err != nil {
		return telemetry.PTCOutcomeError
	}
	if m, ok := out.(map[string]interface{}); ok {
		if ok2, has := m["ok"].(bool); has && !ok2 {
			return telemetry.PTCOutcomeError
		}
	}
	return telemetry.PTCOutcomeOK
}

// recordPTCCheckFailure records one yagent.ptc.check_failures_total when a static check fails;
// the label is the kind of the first diagnostic (telemetry normalises it into a controlled enum, unknown kinds become other).
// "Failed with no diagnostic at all" is an abnormal shape, so kind is an empty string (also other) - not recording
// because no kind is available would drop exactly the failure most worth seeing.
func recordPTCCheckFailure(d ptc.Diagnostics) {
	kind := ""
	if len(d.Issues) > 0 {
		kind = d.Issues[0].Kind
	}
	telemetry.RecordPTCCheckFailure(kind)
}

// recordPTCRunStats records two observations for a successful ptc_run: the number of tool callbacks in the script and the emitted payload size.
// The emit size is the JSON length of emitted (RunResult has no such field, and emitted is the payload fed back to the
// model, so it is the most meaningful thing to measure; it is bounded by MaxEmitBytes, so the marshal cost is acceptable).
// Recorded only on success: on failure ToolCalls is "a count that did not finish" and would drag the histogram towards 0.
func recordPTCRunStats(res ptc.RunResult) {
	emitBytes := 0
	if data, err := json.Marshal(res.Emitted); err == nil {
		emitBytes = len(data)
	}
	telemetry.RecordPTCRunStats(res.Stats.ToolCalls, emitBytes)
}

// The six tools

// ptcHelpGuide is the guide prepended to the stub when ptc_help has no topic (the model's only self-service entry point).
//
// Three rules:
//  1. only "when to use / when not to / where to look", no argument docs - they are already in ptc_help's own
//     schema and the six tool descriptions, and repeating them would cost tokens on every request;
//  2. the same thresholds as the conditional section in the system prompt (internal/agents/ptc_guidance.md, injected
//     only for the coding/repo profiles) (>= 3 identical read calls, 4000 token truncation) and the same "not callable
//     from a script" list, but shorter and more about "what to look up / how"; the wording agrees with that section;
//  3. the stub itself (ptc.RenderStub) stays clean and copyable: the guide is a separate field, never spliced into the stub body.
//
// JSON serialisation sorts by key, so "guide" naturally precedes "stub": the model reads the guide before the stub.
const ptcHelpGuide = `PTC in one screen: the script's own tool calls never enter your context — only the value you pass to emit(value) comes back.
Use PTC when: the same read-only call would repeat 3+ times; the work aggregates across many files; or one direct
result would hit the 4000-token tool-result truncation and you only need a summary.
Do NOT use PTC when: one or two calls settle the question; or the work needs a tool a script cannot call —
anything that writes (create_file, search_replace_in_file, rename_file, delete_file), run_bash, browser_*,
delegate_*, use_skill, agent_exit. Scripts reach read-only evidence tools only.
Look anything up here: topic="<tool name>" → that tool's input/output schema; topic="scripts" → the scripts that already exist.
The stub below is what the script may import: call emit(value), read ARGS, catch ToolError.`

// help implements ptc_help: no argument -> the guide + the ptc.pyi stub + the callable tool names;
// topic=<tool name> -> that tool's input/output schema; topic="scripts" -> the list of existing scripts
// (read from disk live, §4.4).
func (t *ptcTools) help(_ context.Context, params map[string]interface{}) (interface{}, error) {
	m := t.manifest()
	topic, _ := ptcStringParam(params, "topic")
	topic = strings.TrimSpace(topic)

	switch topic {
	case "":
		names := m.Names()
		if names == nil {
			// An empty manifest must still be [], not null: the model reads JSON, and null would be treated as a string.
			names = []string{}
		}
		// Three fields: guide is the decision information (see ptcHelpGuide), stub is the type stub to copy, tools are
		// the names really callable in this project right now (the stub and these come from the same manifest, so they cannot contradict each other).
		return map[string]interface{}{
			"guide": ptcHelpGuide,
			"stub":  ptc.RenderStub(m),
			"tools": names,
		}, nil
	case "scripts":
		list, err := ptc.ListScripts(t.deps.ProjectPath)
		if err != nil {
			return ptcErrorResult(err)
		}
		if list == nil {
			list = []ptc.ScriptInfo{}
		}
		return map[string]interface{}{"scripts": list}, nil
	}

	if e, ok := m.Entry(topic); ok {
		return map[string]interface{}{
			"name":        e.Name,
			"description": e.Description,
			"parameters":  e.Parameters,
			"output":      e.Output,
		}, nil
	}
	return ptcInvalid("未知 topic: "+topic, "可用 topic: scripts 或工具名（不带 topic 则返回 ptc.pyi 存根）"), nil
}

// write implements ptc_write: creates a script (when overwrite=false an existing one is refused, with a hint to use ptc_edit instead).
func (t *ptcTools) write(_ context.Context, params map[string]interface{}) (interface{}, error) {
	name, ok := ptcStringParam(params, "name")
	if !ok || strings.TrimSpace(name) == "" {
		return ptcInvalid("缺少必填参数 name", "脚本名：^[a-z0-9_]{1,40}$（例：inventory）"), nil
	}
	code, ok := ptcStringParam(params, "code")
	if !ok || code == "" {
		return ptcInvalid("缺少必填参数 code", "code 是脚本正文；已存在的脚本要改内容请用 ptc_edit"), nil
	}
	overwrite, _ := params["overwrite"].(bool)

	res, err := ptc.WriteScript(t.deps.ProjectPath, name, code, overwrite, ptcLimits(), t.manifest())
	if err != nil {
		return ptcErrorResult(err)
	}
	// Saved successfully but the static check failed: this failure goes into check_failures_total (the write itself is still ok).
	if !res.Check.OK {
		recordPTCCheckFailure(res.Check.Diagnostics)
	}
	return map[string]interface{}{
		"ok":     res.OK,
		"name":   res.Name,
		"path":   res.Path,
		"sha256": res.SHA256,
		"lines":  res.Lines,
		"check":  ptcCheckShape(res.Check),
	}, nil
}

// edit implements ptc_edit: base_sha256 is an optimistic lock (editing against an old sha would edit the wrong place),
// and the whole batch of find/replace either applies or changes nothing (§6).
func (t *ptcTools) edit(_ context.Context, params map[string]interface{}) (interface{}, error) {
	name, ok := ptcStringParam(params, "name")
	if !ok || strings.TrimSpace(name) == "" {
		return ptcInvalid("缺少必填参数 name", "脚本名：^[a-z0-9_]{1,40}$"), nil
	}
	baseSHA, ok := ptcStringParam(params, "base_sha256")
	if !ok || strings.TrimSpace(baseSHA) == "" {
		return ptcInvalid("缺少必填参数 base_sha256", "先 ptc_read 取当前 sha256 —— 它防的是拿着旧版本的内容改错地方"), nil
	}
	edits, problem := ptcEditsParam(params)
	if problem != "" {
		return ptcInvalid(problem, `edits 形如 [{"find": "...", "replace": "..."}]，每条 find 必须在脚本里唯一命中`), nil
	}

	res, err := ptc.EditScript(t.deps.ProjectPath, name, baseSHA, edits, ptcLimits(), t.manifest())
	if err != nil {
		return ptcErrorResult(err)
	}
	// The edit applied (applied has taken effect) but the result still fails the check: this failure goes into check_failures_total.
	if !res.Check.OK {
		recordPTCCheckFailure(res.Check.Diagnostics)
	}
	return map[string]interface{}{
		"ok":      res.OK,
		"applied": res.Applied,
		"diff":    res.Diff,
		"sha256":  res.SHA256,
		"lines":   res.Lines,
		"check":   ptcCheckShape(res.Check),
	}, nil
}

// read implements ptc_read: numbered lines (`<n>\t<line>`) plus the sha256 for the next ptc_edit.
func (t *ptcTools) read(_ context.Context, params map[string]interface{}) (interface{}, error) {
	name, ok := ptcStringParam(params, "name")
	if !ok || strings.TrimSpace(name) == "" {
		return ptcInvalid("缺少必填参数 name", "脚本名：^[a-z0-9_]{1,40}$"), nil
	}
	start, _, problem := ptcIntParam(params, "start_line")
	if problem != "" {
		return ptcInvalid(problem, "start_line 是 1 起始的行号（整数，省略即 1）"), nil
	}
	maxLines, _, problem := ptcIntParam(params, "max_lines")
	if problem != "" {
		return ptcInvalid(problem, "max_lines 是整数（省略或 0 = 读到尾）"), nil
	}

	res, err := ptc.ReadScript(t.deps.ProjectPath, name, start, maxLines)
	if err != nil {
		return ptcErrorResult(err)
	}
	return map[string]interface{}{
		"content":     res.Content,
		"sha256":      res.SHA256,
		"total_lines": res.TotalLines,
		"start_line":  res.StartLine,
		"end_line":    res.EndLine,
		"truncated":   res.Truncated,
	}, nil
}

// check implements ptc_check: validate only, do not run. A cache hit starts no runner again.
func (t *ptcTools) check(ctx context.Context, params map[string]interface{}) (interface{}, error) {
	name, ok := ptcStringParam(params, "name")
	if !ok || strings.TrimSpace(name) == "" {
		return ptcInvalid("缺少必填参数 name", "脚本名：^[a-z0-9_]{1,40}$"), nil
	}

	res, err := ptc.CheckScript(ctx, t.deps.ProjectPath, name, t.manifest(), ptcLimits())
	if err != nil {
		return ptcErrorResult(err)
	}
	if !res.OK {
		recordPTCCheckFailure(res.Diagnostics)
	}
	return map[string]interface{}{
		"ok":          res.OK,
		"sha256":      res.SHA256,
		"diagnostics": ptcIssues(res.Diagnostics),
		"elided":      res.Diagnostics.Elided,
	}, nil
}

// run implements ptc_run: check (skipped on a cache hit) -> run in a subprocess -> emit the result.
// The return shape is RunResult's JSON shape (§5); diagnostics appears only on a real failure.
func (t *ptcTools) run(ctx context.Context, params map[string]interface{}) (interface{}, error) {
	name, ok := ptcStringParam(params, "name")
	if !ok || strings.TrimSpace(name) == "" {
		return ptcInvalid("缺少必填参数 name", "脚本名：^[a-z0-9_]{1,40}$"), nil
	}
	entry, ok := ptcStringParam(params, "entry")
	if !ok || strings.TrimSpace(entry) == "" {
		entry = "main"
	}
	args, ok := ptcMapParam(params, "args")
	if !ok {
		return ptcInvalid("args 必须是对象", `args 形如 {"sku": "SKU-1"}，脚本里用 ARGS["sku"] 读`), nil
	}

	res, err := ptc.RunScript(ctx, t.deps.ProjectPath, name, entry, args, t.manifest(), t.deps.PTC, ptcLimits())
	if err != nil {
		return ptcErrorResult(err)
	}
	emitted := res.Emitted
	if emitted == nil {
		emitted = []interface{}{}
	}
	out := map[string]interface{}{
		"ok":        res.OK,
		"emitted":   emitted,
		"stats":     res.Stats,
		"truncated": res.Truncated,
	}
	if len(res.Diagnostics.Issues) > 0 || res.Diagnostics.Elided > 0 {
		out["diagnostics"] = res.Diagnostics
	}
	if res.Error != nil {
		out["error"] = res.Error
	}
	// run_stats is recorded only on success: on failure the stats are "a count that did not finish".
	if res.OK {
		recordPTCRunStats(res)
	}
	return out, nil
}

// Result shapes

// ptcCheckShape flattens a check result into the §5-shaped {ok, diagnostics, elided}:
// the diagnostics array is []Issue (nil normalised to an empty array - the model should not see null), and elided is lifted to the same level.
func ptcCheckShape(c ptc.CheckResult) map[string]interface{} {
	return map[string]interface{}{
		"ok":          c.OK,
		"diagnostics": ptcIssues(c.Diagnostics),
		"elided":      c.Diagnostics.Elided,
	}
}

func ptcIssues(d ptc.Diagnostics) []ptc.Issue {
	if d.Issues == nil {
		return []ptc.Issue{}
	}
	return d.Issues
}

// Error conventions

// ptcErrorResult turns a *ptc.Error (expected failures: illegal name / file exists / find matches more than
// once / check failed ...) into structured JSON the model can read, swallowing the Go error - these want "read the hint
// and fix the script", not a tool execution exception. Other errors (runner cannot start, disk failure) still go through the error channel.
func ptcErrorResult(err error) (interface{}, error) {
	var pe *ptc.Error
	if errors.As(err, &pe) {
		return map[string]interface{}{
			"ok":    false,
			"error": ptcErrorBody(pe.Code, pe.Message, pe.Hint, pe.Lines),
		}, nil
	}
	return nil, err
}

// ptcInvalid is an argument error judged by the tool layer itself (same code and shape as ptc.Error's Invalid).
func ptcInvalid(message, hint string) map[string]interface{} {
	return map[string]interface{}{
		"ok":    false,
		"error": ptcErrorBody(ptc.CodeInvalid, message, hint, nil),
	}
}

func ptcErrorBody(code, message, hint string, lines []int) map[string]interface{} {
	return map[string]interface{}{
		"code":    code,
		"message": message,
		"hint":    hint,
		"lines":   lines,
	}
}

// Reading arguments safely
//
// Tool arguments come from JSON (Adapter.Call decodes to map[string]interface{}): numbers are float64,
// arrays are []interface{}, objects are map[string]interface{}; Go-side tests pass int/bool directly.
// Both are accepted here, and a failed read always gives a readable reason rather than panicking or silently using a zero value.

// ptcStringParam reads a string argument; missing, nil or the wrong type all return ("", false).
func ptcStringParam(params map[string]interface{}, key string) (string, bool) {
	v, ok := params[key]
	if !ok || v == nil {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

// ptcIntParam reads an integer argument: missing -> (0, false, ""); present but not an integer -> (0, false, reason).
// The triple exists so "not given" (use the default) and "given wrong" (report Invalid) take two different paths - silently
// treating a dirty value like "start_line": "3" as absent would let the model think it read line 3.
func ptcIntParam(params map[string]interface{}, key string) (int, bool, string) {
	v, ok := params[key]
	if !ok || v == nil {
		return 0, false, ""
	}
	switch n := v.(type) {
	case int:
		return n, true, ""
	case int64:
		return int(n), true, ""
	case float64:
		if math.Trunc(n) != n || math.IsInf(n, 0) || math.IsNaN(n) {
			return 0, false, fmt.Sprintf("参数 %s 必须是整数（收到 %v）", key, n)
		}
		return int(n), true, ""
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return 0, false, fmt.Sprintf("参数 %s 必须是整数（收到 %s）", key, n.String())
		}
		return int(i), true, ""
	}
	return 0, false, fmt.Sprintf("参数 %s 必须是整数（收到 %T）", key, v)
}

// ptcMapParam reads an object argument: missing or nil -> empty object + true (args is optional);
// present but not an object -> false (the caller reports Invalid).
func ptcMapParam(params map[string]interface{}, key string) (map[string]interface{}, bool) {
	v, ok := params[key]
	if !ok || v == nil {
		return map[string]interface{}{}, true
	}
	m, ok := v.(map[string]interface{})
	return m, ok
}

// ptcEditsParam turns the edits array into []ptc.Edit; each element must be {find, replace} with both fields
// strings. A non-empty problem in the result is wrapped into an Invalid result by the caller.
func ptcEditsParam(params map[string]interface{}) ([]ptc.Edit, string) {
	raw, ok := params["edits"]
	if !ok || raw == nil {
		return nil, `缺少必填参数 edits（数组，元素形如 {"find": "...", "replace": "..."}）`
	}
	arr, ok := raw.([]interface{})
	if !ok {
		return nil, fmt.Sprintf("edits 必须是数组（收到 %T）", raw)
	}
	if len(arr) == 0 {
		return nil, "edits 不能为空数组"
	}
	out := make([]ptc.Edit, 0, len(arr))
	for i, item := range arr {
		obj, ok := item.(map[string]interface{})
		if !ok {
			return nil, fmt.Sprintf("edits[%d] 必须是对象（收到 %T）", i, item)
		}
		find, ok := obj["find"].(string)
		if !ok {
			return nil, fmt.Sprintf("edits[%d].find 必须是字符串", i)
		}
		replace, ok := obj["replace"].(string)
		if !ok {
			return nil, fmt.Sprintf("edits[%d].replace 必须是字符串", i)
		}
		out = append(out, ptc.Edit{Find: find, Replace: replace})
	}
	return out, ""
}
