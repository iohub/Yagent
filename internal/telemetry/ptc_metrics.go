package telemetry

// ptc_metrics.go — PTC（Programmatic Tool Calling）漏斗埋点。
//
// PTC 的六个工具（ptc_help / ptc_write / ptc_edit / ptc_read / ptc_check / ptc_run）此前
// 没有任何专属指标，于是"采纳率低"到底是因为 PTC 根本没开（[tools.ptc].enabled 缺省 false，
// 还要 python3 在 PATH 上 + 脚本根可用）还是因为模型不会用，完全无法度量。这几个指标把漏斗
// 的每一档各自拆开：
//
//	yagent.ptc.surface_total        装配期：这次装配的 PTC 位置（disabled / unavailable / exposed）
//	yagent.ptc.tool_calls_total     调用期：六个 ptc_* 各被调了几次、成没成（ok / error）
//	yagent.ptc.check_failures_total 静态校验没过几次 + 首个诊断的 kind
//	yagent.ptc.auth_total           ptc_run 授权判据的结论（required / not_required）
//	yagent.ptc.run_tool_calls       ptc_run 成功那次的脚本内工具回调次数
//	yagent.ptc.run_emit_bytes       ptc_run 成功那次的 emit 载荷字节数
//
// 低基数纪律（设计文档 §8）：所有标签值都来自本文件的受控枚举，压不进枚举的一律归一
// （ptc_stage → unknown / ptc_profile → custom / ptc_tool → other / ptc_diag_kind → other）。
// **脚本名、脚本正文、路径、入参一个都不许进标签** —— 它们全部来自模型，落进指标就是无界基数。
//
// 标签键必须在本文件的 init 里注册进白名单（照 internal/telemetry/genai/pin.go 的既有做法），
// 否则 filterLabels 会把它们静默丢掉并计入 DroppedLabels()。
// 本文件只用同包的 RegisterLabelKeys / AddCounter / RecordHistogram，不新增任何依赖。

import "strings"

const (
	// MetricPTCSurfaceTotal 是漏斗第一档：每次工具面装配记一次（见 tools.NewSurface）。
	MetricPTCSurfaceTotal = "yagent.ptc.surface_total"
	// MetricPTCToolCallsTotal 是六个 ptc_* 工具各自的调用次数（标签 ptc_tool + ptc_outcome）。
	MetricPTCToolCallsTotal = "yagent.ptc.tool_calls_total"
	// MetricPTCCheckFailuresTotal 是静态检查返回 ok=false 的次数（标签 ptc_diag_kind）。
	MetricPTCCheckFailuresTotal = "yagent.ptc.check_failures_total"
	// MetricPTCAuthTotal 是 ptc_run 授权判据的结论（标签 ptc_outcome）。
	MetricPTCAuthTotal = "yagent.ptc.auth_total"
	// MetricPTCRunToolCalls / MetricPTCRunEmitBytes 是 ptc_run 成功那一次的两个直方图观测量：
	// "脚本里回调了几次工具"与"emit 载荷多大"。它们就是"PTC 到底省了多少往返"的直接度量。
	MetricPTCRunToolCalls = "yagent.ptc.run_tool_calls"
	MetricPTCRunEmitBytes = "yagent.ptc.run_emit_bytes"
)

// PTC 指标的标签键（白名单见 init）。
const (
	LabelPTCStage    = "ptc_stage"
	LabelPTCProfile  = "ptc_profile"
	LabelPTCTool     = "ptc_tool"
	LabelPTCOutcome  = "ptc_outcome"
	LabelPTCDiagKind = "ptc_diag_kind"
)

// ptc_stage 的三个取值：工具面装配时 PTC 在哪一档。
const (
	// PTCStageDisabled：[tools.ptc].enabled = false，六个 ptc_* 根本不在工具面上。
	PTCStageDisabled = "disabled"
	// PTCStageUnavailable：enabled 了，但前置条件不满足（python3 不在 PATH / 脚本根不可用），
	// 六个工具一起进了 Surface.Skipped()。
	PTCStageUnavailable = "unavailable"
	// PTCStageExposed：enabled 且 ptc_run 真的在工具面上（模型看得到它）。
	PTCStageExposed = "exposed"
)

// ptc_outcome 的取值。两个指标共用这一个键，值域按指标分：
//   - tool_calls_total 用 ok / error；
//   - auth_total 用 required / not_required。
//
// auth_total 为什么不叫 granted / denied：判据（WorkspaceGuard.checkPtc）并不做放行或拒绝的
// 决定，它只回答"这次调用要不要用户授权"；用户真实的 allow / deny 发生在随后的 RequestAuth
// 里。把"要求授权"记成 denied 会让指标说谎（用户可能接着放行），所以记成 required —— 与
// not_required（[tools.ptc].require_auth=false 的显式直通）成对，直接读得出"闸门拦下了多少次"。
const (
	PTCOutcomeOK          = "ok"
	PTCOutcomeError       = "error"
	PTCOutcomeRequired    = "required"
	PTCOutcomeNotRequired = "not_required"
)

func init() {
	RegisterLabelKeys(LabelPTCStage, LabelPTCProfile, LabelPTCTool, LabelPTCOutcome, LabelPTCDiagKind)
}

// ---------- 受控枚举的归一（任何不认得的输入都落到一个固定值，绝不让它原样进标签） ----------

var ptcStageValues = map[string]struct{}{
	PTCStageDisabled:    {},
	PTCStageUnavailable: {},
	PTCStageExposed:     {},
}

// ptcProfileValues 是画像键的受控枚举：toolspec 的六个内建画像键 + custom / unknown。
// Custom Agent 的画像名由 plasma 生成（模型产物），直接进标签就是无界基数。
var ptcProfileValues = map[string]struct{}{
	"director": {}, "coding": {}, "repo": {}, "chat": {}, "devops": {}, "browser": {},
	"custom": {}, "unknown": {},
}

// ptcToolValues 是六个 ptc_* 工具名。ptc_tool 只允许这六个值：脚本名长得也很像这些工具名
// （inventory / probe 之类），不设枚举的话"哪次调用记错了维度"会静默变成基数爆炸。
var ptcToolValues = map[string]struct{}{
	"ptc_help": {}, "ptc_write": {}, "ptc_edit": {}, "ptc_read": {}, "ptc_check": {}, "ptc_run": {},
}

var ptcOutcomeValues = map[string]struct{}{
	PTCOutcomeOK: {}, PTCOutcomeError: {}, PTCOutcomeRequired: {}, PTCOutcomeNotRequired: {},
}

// ptcDiagKinds 是静态检查诊断 kind 的受控枚举（dist/bin/ptc_runner.py 的 _issue(...) 全集，
// 加上 internal/ptc 的软提示 Hint）。runner 以后新增 kind 会先落到 other —— 那是有意为之：
// 指标要的是"最常撞哪类错"的分档，不是逐条诊断的索引；unknown 一旦出现就是升级枚举的信号。
var ptcDiagKinds = map[string]struct{}{
	"Syntax": {}, "Structure": {}, "UnknownTool": {}, "BadArgument": {}, "TypeMismatch": {},
	"UnknownResultField": {}, "ForbiddenImport": {}, "ForbiddenName": {}, "ForbiddenDunder": {},
	"MissingAnnotation": {}, "TooLarge": {}, "Warning": {}, "Hint": {},
}

// ptcOther 是所有"不在枚举里"的归一值。
const ptcOther = "other"

// PTCProfileLabel 把画像名归一成低基数枚举：内建六键原样，空串 → unknown，其余 → custom。
func PTCProfileLabel(profile string) string {
	key := strings.ToLower(strings.TrimSpace(profile))
	if _, ok := ptcProfileValues[key]; ok {
		return key
	}
	if key == "" {
		return "unknown"
	}
	return "custom"
}

// PTCDiagKindLabel 把诊断 kind 归一成受控枚举；空串或不在枚举里 → other。
func PTCDiagKindLabel(kind string) string {
	k := strings.TrimSpace(kind)
	if _, ok := ptcDiagKinds[k]; ok {
		return k
	}
	return ptcOther
}

func ptcStageLabel(stage string) string {
	if _, ok := ptcStageValues[stage]; ok {
		return stage
	}
	return "unknown"
}

func ptcToolLabel(tool string) string {
	if _, ok := ptcToolValues[tool]; ok {
		return tool
	}
	return ptcOther
}

func ptcOutcomeLabel(outcome string) string {
	if _, ok := ptcOutcomeValues[outcome]; ok {
		return outcome
	}
	return ptcOther
}

// ---------- 埋点入口（全部 panic-safe，且不改变任何调用方的返回值） ----------

// RecordPTCSurface 在工具面装配收尾处记一次（每个 NewSurface 一次）。
// stage 取 PTCStage* 之一，profile 是画像键（已归一到低基数枚举）。
func RecordPTCSurface(stage, profile string) {
	defer func() { _ = recover() }()
	AddCounter(MetricPTCSurfaceTotal, 1, map[string]string{
		LabelPTCStage:   ptcStageLabel(stage),
		LabelPTCProfile: PTCProfileLabel(profile),
	})
}

// RecordPTCToolCall 给一次 ptc_* 工具调用记 1（outcome 取 ok / error）。
func RecordPTCToolCall(tool, outcome string) {
	defer func() { _ = recover() }()
	AddCounter(MetricPTCToolCallsTotal, 1, map[string]string{
		LabelPTCTool:    ptcToolLabel(tool),
		LabelPTCOutcome: ptcOutcomeLabel(outcome),
	})
}

// RecordPTCCheckFailure 给一次"静态检查没过"记 1，标签是首个诊断的 kind（已归一）。
func RecordPTCCheckFailure(diagKind string) {
	defer func() { _ = recover() }()
	AddCounter(MetricPTCCheckFailuresTotal, 1, map[string]string{
		LabelPTCDiagKind: PTCDiagKindLabel(diagKind),
	})
}

// RecordPTCAuth 给一次 ptc_run 授权判据的结论记 1（required / not_required）。
func RecordPTCAuth(outcome string) {
	defer func() { _ = recover() }()
	AddCounter(MetricPTCAuthTotal, 1, map[string]string{
		LabelPTCOutcome: ptcOutcomeLabel(outcome),
	})
}

// RecordPTCRunStats 给一次成功的 ptc_run 记两个直方图观测量：脚本内工具回调次数与 emit 字节数。
// 两个观测量都不带标签（没有"脚本名"这种维度 —— 那是模型产物）；负数按 0 记，不做截断口径漂移。
func RecordPTCRunStats(toolCalls, emitBytes int) {
	defer func() { _ = recover() }()
	if toolCalls < 0 {
		toolCalls = 0
	}
	if emitBytes < 0 {
		emitBytes = 0
	}
	RecordHistogram(MetricPTCRunToolCalls, float64(toolCalls), nil)
	RecordHistogram(MetricPTCRunEmitBytes, float64(emitBytes), nil)
}
