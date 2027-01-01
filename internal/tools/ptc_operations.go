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

// ptc_* 六个工具的实现（docs/ptc-design.md §5）。声明在 specs_ptc.go。
//
// 分工：本文件只做三件事——参数安全取值、把宿主侧输入（manifest / 预算 / 项目路径）
// 绑好、把结果与可预期失败翻成模型能读的 JSON。目录加固、校验缓存、子进程协议全在
// internal/ptc，这里一处都不重复实现。

// ptcTools 是六个工具共用的一次调用上下文。它只持有 deps 指针，**不缓存** manifest
// 与预算：Surface 的可见集是会变的（冷工具被 materialize、运行期 Add 的 delegate_*），
// 缓存一份 manifest 会让 ptc.pyi 与校验缓存哈希停在上一轮；config.GlobalPTC() 也可能
// 被 SetGlobalPTC 在运行期改（测试里的主路径）。两者都按调用现取。
type ptcTools struct {
	deps *toolspec.Deps
}

func newPTCTools(d *toolspec.Deps) (*ptcTools, error) {
	if err := require(d.PTC, "PTC"); err != nil {
		return nil, err
	}
	return &ptcTools{deps: d}, nil
}

// manifest 把当前可见的 programmatic 工具集翻成 PTC manifest（含规范化哈希）。
func (t *ptcTools) manifest() ptc.Manifest {
	return ptc.BuildManifest(t.deps.PTC.PTCManifest())
}

// ptcLimits 把 [tools.ptc] 映射成 ptc.Limits。零值回落已在 config.SetGlobalPTC 里做过
// （两处缺省值必须逐项对齐：config.DefaultPTCConfig 与 ptc.DefaultLimits）。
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

// ---------- 调用埋点 ----------

// traced 给六个工具包一层埋点：调用结束按结果记一次 yagent.ptc.tool_calls_total。
//
// 包在 Build 的返回值上而不是逐个方法里写 defer：六个工具共用一行，漏一个的后果是
// "那次调用根本没进指标"，而这种缺失在数据里看不出来（只会显得那个工具没人用）。
// 只读返回值判成败，不碰 out / err 本身 —— 埋点绝不改变工具行为。
// 标签只有工具名与结果两维：脚本名 / 脚本正文 / 入参 / 路径一律不进标签（低基数纪律）。
func (t *ptcTools) traced(tool string, fn toolspec.ToolFunc) toolspec.ToolFunc {
	return func(ctx context.Context, params map[string]interface{}) (interface{}, error) {
		out, err := fn(ctx, params)
		telemetry.RecordPTCToolCall(tool, ptcOutcome(out, err))
		return out, err
	}
}

// ptcOutcome 判定一次 ptc_* 调用的成败：
//   - 返回 Go error（runner 起不来 / 磁盘故障）→ error；
//   - 结果是 {ok:false, error:{...}}（可预期的失败或参数 Invalid）→ error；
//   - 其余 → ok。ptc_help / ptc_read 的成功形状里没有 ok 字段，缺字段即成功 —— 它们不谈
//     "写没写成"，只有"没出错"这一层。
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

// recordPTCCheckFailure 在静态检查没过时记一次 yagent.ptc.check_failures_total，
// 标签是首个诊断的 kind（telemetry 侧归一成受控枚举，不在枚举里的落 other）。
// "没过却一条诊断也没有"是异常形状，kind 传空串（同样落 other）—— 不能因为拿不到 kind
// 就不记，那样恰恰把最该看见的那种失败丢掉。
func recordPTCCheckFailure(d ptc.Diagnostics) {
	kind := ""
	if len(d.Issues) > 0 {
		kind = d.Issues[0].Kind
	}
	telemetry.RecordPTCCheckFailure(kind)
}

// recordPTCRunStats 给一次成功的 ptc_run 记两个观测量：脚本内工具回调次数与 emit 载荷字节数。
// emit 字节数取 emitted 的 JSON 长度（RunResult 没有这个字段，而 emitted 正是回灌给模型的
// 那个载荷，量它最有意义；它受 MaxEmitBytes 约束，这点 marshal 开销可以接受）。
// 只在成功时记：失败那次的 ToolCalls 是"没跑完的计数"，混进直方图会把分布拉向 0。
func recordPTCRunStats(res ptc.RunResult) {
	emitBytes := 0
	if data, err := json.Marshal(res.Emitted); err == nil {
		emitBytes = len(data)
	}
	telemetry.RecordPTCRunStats(res.Stats.ToolCalls, emitBytes)
}

// ---------- 六个工具 ----------

// ptcHelpGuide 是 ptc_help 无 topic 时附在存根之前的引导语（模型唯一的自助入口）。
//
// 三条纪律：
//   - 只放"什么时候用 / 什么时候不用 / 去哪查"，不放参数说明 —— 参数已经写在 ptc_help
//     自己的 schema 与六段工具描述里，再重复一遍等于每次请求多付一遍 token；
//   - 与 system prompt 里的条件注入段（internal/agents/ptc_guidance.md，只对
//     coding/repo 画像注入）讲同一套阈值（≥3 次同种只读调用、4000 token 截断）与同一份
//     "脚本调不到"清单，但更短、更偏"查什么 / 怎么查"。两处措辞一致不矛盾；
//   - 存根本体（ptc.RenderStub）保持干净可复制：引导语走独立字段，不拼进 stub 正文。
//     JSON 序列化按 key 排序，"guide" 天然排在 "stub" 之前，模型先读引导再读存根。
const ptcHelpGuide = `PTC in one screen: the script's own tool calls never enter your context — only the value you pass to emit(value) comes back.
Use PTC when: the same read-only call would repeat 3+ times; the work aggregates across many files; or one direct
result would hit the 4000-token tool-result truncation and you only need a summary.
Do NOT use PTC when: one or two calls settle the question; or the work needs a tool a script cannot call —
anything that writes (create_file, search_replace_in_file, rename_file, delete_file), run_bash, browser_*,
delegate_*, use_skill, agent_exit. Scripts reach read-only evidence tools only.
Look anything up here: topic="<tool name>" → that tool's input/output schema; topic="scripts" → the scripts that already exist.
The stub below is what the script may import: call emit(value), read ARGS, catch ToolError.`

// help 实现 ptc_help：无参 → guide 引导语 + ptc.pyi 存根 + 可回调工具名；
// topic=<工具名> → 该工具的 input/output schema；topic="scripts" → 现有脚本列表
// （实时读盘，§4.4）。
func (t *ptcTools) help(_ context.Context, params map[string]interface{}) (interface{}, error) {
	m := t.manifest()
	topic, _ := ptcStringParam(params, "topic")
	topic = strings.TrimSpace(topic)

	switch topic {
	case "":
		names := m.Names()
		if names == nil {
			// manifest 为空时也要给 []，不是 null：模型读的是 JSON，null 会被它当字符串处理。
			names = []string{}
		}
		// 三个字段：guide 是决策信息（见 ptcHelpGuide），stub 是照抄用的类型存根，
		// tools 是本项目此刻真正可回调的名字（存根与它是同一份 manifest，不会互相说谎）。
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

// write 实现 ptc_write：创建脚本（overwrite=false 时已存在即拒绝并引导改用 ptc_edit）。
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
	// 落盘成功但静态校验没过：这次的失败要进 check_failures_total（write 本身仍算 ok）。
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

// edit 实现 ptc_edit：base_sha256 是乐观锁（拿旧 sha 改 = 改错地方），
// 整批 find/replace 要么全成要么全不动（§6）。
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
	// 改是改成了（applied 已生效）但改完仍然过不了校验：这一次失败要进 check_failures_total。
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

// read 实现 ptc_read：行号化正文（`<n>\t<line>`）+ 供下一次 ptc_edit 的 sha256。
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

// check 实现 ptc_check：只校验不执行。缓存命中时不会重新起 runner。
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

// run 实现 ptc_run：校验（缓存命中跳过）→ 子进程执行 → emit 结果。
// 返回形状直接是 RunResult 的 JSON 形状（§5），diagnostics 只在真失败时出现。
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
	// run_stats 只在成功时记：失败那次的 stats 是"没跑完的计数"。
	if res.OK {
		recordPTCRunStats(res)
	}
	return out, nil
}

// ---------- 结果形状 ----------

// ptcCheckShape 把校验结果摊成 §5 约定的 {ok, diagnostics, elided}：
// 诊断数组用 []Issue（nil 归一成空数组，模型不该看到 null），elided 提到同一层。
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

// ---------- 错误约定 ----------

// ptcErrorResult 把 *ptc.Error（可预期的失败：名字非法 / 文件已存在 / find 匹配不唯一 /
// 校验不过…）翻成模型能读的结构化 JSON 并吞掉 Go error —— 这类失败要的是"看 hint
// 改脚本"，不是一条工具执行异常。其它 error（runner 起不来、磁盘故障）仍走 error 通道。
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

// ptcInvalid 是工具层自己判出来的参数错误（与 ptc.Error 的 Invalid 同码同形）。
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

// ---------- 参数安全取值 ----------
//
// 工具入参来自 JSON（Adapter.Call 解成 map[string]interface{}）：数字是 float64、
// 数组是 []interface{}、对象是 map[string]interface{}；而 Go 侧测试会直传 int/bool。
// 这里两种都认，取值失败一律给出可读原因而不是 panic 或静默用零值。

// ptcStringParam 取字符串参数；缺失、nil 或类型不对都返回 ("", false)。
func ptcStringParam(params map[string]interface{}, key string) (string, bool) {
	v, ok := params[key]
	if !ok || v == nil {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

// ptcIntParam 取整型参数：缺失 → (0, false, "")；存在但不是整数 → (0, false, 原因)。
// 返回三元组是为了让"没写"（用缺省）与"写错了"（报 Invalid）走两条路 —— 把
// "start_line": "3" 这种脏值静默当缺省，模型会以为它读的是第 3 行。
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

// ptcMapParam 取对象参数：缺失或 nil → 空对象 + true（args 是可选的）；
// 存在但不是对象 → false（由调用方报 Invalid）。
func ptcMapParam(params map[string]interface{}, key string) (map[string]interface{}, bool) {
	v, ok := params[key]
	if !ok || v == nil {
		return map[string]interface{}{}, true
	}
	m, ok := v.(map[string]interface{})
	return m, ok
}

// ptcEditsParam 把 edits 数组翻成 []ptc.Edit；元素必须是 {find, replace} 且两个字段都是
// 字符串。返回的 problem 非空时由调用方包成 Invalid 结果。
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
