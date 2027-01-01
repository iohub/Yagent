package tools_test

// ptc_telemetry_surface_test.go — PTC 漏斗埋点的工具面侧验证（走公开 API，不碰内部实现）。
//
// 三个问题各自被钉住：
//   - 装配期：ptc_stage 三档（disabled / unavailable / exposed）真的各记一次 —— 三档对
//     "采纳率低"的解释完全不同（没开 / 开了但跑不起来 / 模型看得到），混在一起就没法归因；
//   - 调用期：六个 ptc_* 各记一次（ptc_tool 维度），ok 与 error 两个分支都覆盖；
//   - 校验与执行：静态校验没过记 check_failures_total + 首个诊断 kind；成功的 ptc_run 记
//     run_tool_calls / run_emit_bytes 两个直方图（这两条要真跑 ptc_runner.py，跑不了就跳过）。
//
// 纪律：这些用例改 config 的进程级单例（SetGlobalPTC）与遥测单例（telemetry.Init），
// 一律不 t.Parallel；跳过条件写在 helper 里，不在 Test 函数体第一层裸 skip。

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"testing"

	"yagent/internal/config"
	"yagent/internal/ptc"
	"yagent/internal/telemetry"
	"yagent/internal/tools"
	"yagent/internal/toolspec"
)

// initPTCTelemetry 把遥测指到临时目录（本地模式落 jsonl）。
func initPTCTelemetry(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })
	return dir
}

// flushPTCMetrics 关掉遥测（把缓冲 flush 落盘）并取出全部 metric 载荷。
func flushPTCMetrics(t *testing.T, dir string) []map[string]any {
	t.Helper()
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("telemetry.Shutdown: %v", err)
	}
	lines, err := telemetry.ReadTraceLines(dir)
	if err != nil {
		t.Fatalf("读 trace 落盘: %v", err)
	}
	var out []map[string]any
	for _, ln := range lines {
		if ln["type"] != "metric" {
			continue
		}
		if m, ok := ln["metric"].(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// ptcRowsByName 按指标名筛选 metric 载荷。
func ptcRowsByName(m metrics, name string) []map[string]any {
	var out []map[string]any
	for _, row := range m {
		if row["name"] == name {
			out = append(out, row)
		}
	}
	return out
}

// metrics 只是 []map[string]any 的别名：让 helper 的签名读起来不糊。
type metrics = []map[string]any

// ptcLabelsOf 取一行 metric 的标签（没标签时返回空 map，断言里按空值比对即可）。
func ptcLabelsOf(row map[string]any) map[string]any {
	l, _ := row["labels"].(map[string]any)
	if l == nil {
		return map[string]any{}
	}
	return l
}

// usePTCConfig 在用例期间改写全局 PTC 配置，t.Cleanup 原样还原（进程级单例）。
func usePTCConfig(t *testing.T, cfg config.PTCConfig) {
	t.Helper()
	old := config.GlobalPTC()
	t.Cleanup(func() { config.SetGlobalPTC(old, config.PTCPresence{RequireAuth: true}) })
	config.SetGlobalPTC(cfg, config.PTCPresence{RequireAuth: true})
}

// ptcSurfaceReady 报告这台机器能不能把 PTC 真的装配到 exposed 档：
// python3 在 PATH 上 + 脚本根通过逐级加固校验（与 ptcAvailable 的两个判据同源）。
func ptcSurfaceReady(t *testing.T) bool {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		return false
	}
	return ptc.Available() == nil
}

// requirePtcRunner 要求这台机器能真的跑 ptc_runner.py；跑不了就跳过（那不是埋点的问题）。
func requirePtcRunner(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skipf("跳过：PATH 上没有 python3（%v）", err)
	}
	if err := ptc.Available(); err != nil {
		t.Skipf("跳过：PTC 脚本根不可用（%v）", err)
	}
	if _, err := os.Stat(ptc.RunnerPath()); err != nil {
		t.Skipf("跳过：找不到 PTC 执行器 %s（%v）", ptc.RunnerPath(), err)
	}
}

// TestPTCSurfaceStageMetric 钉住漏斗第一档：一次装配记一次，三档各归各位。
//
// exposed 档断言依赖本机能跑 PTC（python3 + 脚本根）；跑不起来时只跳过那一档 ——
// disabled / unavailable 两档的判据不依赖运行时，任何机器都该断言。
func TestPTCSurfaceStageMetric(t *testing.T) {
	cases := []struct {
		name       string
		cfg        config.PTCConfig
		wantStage  string
		wantInName bool // 该档下 ptc_run 是否应在工具面上
		needsRun   bool
	}{
		{
			name:      "disabled",
			cfg:       config.PTCConfig{Enabled: false},
			wantStage: telemetry.PTCStageDisabled,
			needsRun:  false,
		},
		{
			// 用必然不存在的解释器名制造"enabled 但前置条件不满足"，与真机有没有 python3 无关。
			name:      "unavailable",
			cfg:       config.PTCConfig{Enabled: true, Python: "yagent-no-such-python-xyz"},
			wantStage: telemetry.PTCStageUnavailable,
			needsRun:  false,
		},
		{
			name:       "exposed",
			cfg:        config.PTCConfig{Enabled: true, Python: "python3"},
			wantStage:  telemetry.PTCStageExposed,
			wantInName: true,
			needsRun:   true,
		},
	}

	for _, tc := range cases {
		if tc.needsRun && !ptcSurfaceReady(t) {
			t.Logf("跳过 exposed 档断言：这台机器上没有可用的 python3 / PTC 脚本根")
			continue
		}
		usePTCConfig(t, tc.cfg)

		// 一次装配独占一次遥测窗口：读回来的 surface_total 只可能来自这一次 NewSurface。
		dir := initPTCTelemetry(t)
		s := tools.NewSurface(toolspec.ProfileCoding, codingDeps(), tools.SurfaceOptions{})
		rows := ptcRowsByName(flushPTCMetrics(t, dir), telemetry.MetricPTCSurfaceTotal)
		if len(rows) != 1 {
			t.Errorf("%s 档：一次装配应记 1 条 %s，得到 %d", tc.name, telemetry.MetricPTCSurfaceTotal, len(rows))
			continue
		}
		labels := ptcLabelsOf(rows[0])
		if labels[telemetry.LabelPTCStage] != tc.wantStage {
			t.Errorf("%s 档：ptc_stage = %v, want %q", tc.name, labels[telemetry.LabelPTCStage], tc.wantStage)
		}
		if labels[telemetry.LabelPTCProfile] != "coding" {
			t.Errorf("%s 档：ptc_profile = %v, want coding", tc.name, labels[telemetry.LabelPTCProfile])
		}
		if rows[0]["value"] != float64(1) {
			t.Errorf("%s 档：surface_total delta = %v, want 1", tc.name, rows[0]["value"])
		}

		// 指标必须与事实一致：exposed 档下 ptc_run 真的在工具面上。
		inNames := false
		for _, n := range s.Names() {
			if n == "ptc_run" {
				inNames = true
			}
		}
		if inNames != tc.wantInName {
			t.Errorf("%s 档：ptc_run 在工具面上 = %v, want %v（skipped=%v）",
				tc.name, inNames, tc.wantInName, s.Skipped())
		}
	}
}

// TestPTCToolCallMetric 钉住调用期计数：六个 ptc_* 各记一次，ok 与 error 两个分支都覆盖。
//
// 成功只走 ptc_help（纯 Go 生成 stub，不起子进程）；失败各走一次"缺必填参数"——
// 关键是两条分支都被记到，且标签只有 ptc_tool / ptc_outcome 两维（脚本名、入参绝不进标签）。
func TestPTCToolCallMetric(t *testing.T) {
	if !ptcSurfaceReady(t) {
		t.Skip("跳过：这台机器上没有可用的 python3 / PTC 脚本根，六个 ptc_* 装不上工具面")
	}
	usePTCConfig(t, config.PTCConfig{Enabled: true, Python: "python3"})

	dir := initPTCTelemetry(t)
	droppedBefore := telemetry.DroppedLabels()

	s := tools.NewSurface(toolspec.ProfileCoding, codingDeps(), tools.SurfaceOptions{})
	ctx := context.Background()

	calls := []struct {
		tool    string
		args    string
		wantOut string
	}{
		{"ptc_help", `{}`, telemetry.PTCOutcomeOK},
		{"ptc_help", `{"topic":"no_such_topic"}`, telemetry.PTCOutcomeError},
		{"ptc_read", `{}`, telemetry.PTCOutcomeError},
		{"ptc_write", `{}`, telemetry.PTCOutcomeError},
		{"ptc_edit", `{}`, telemetry.PTCOutcomeError},
		{"ptc_check", `{}`, telemetry.PTCOutcomeError},
		{"ptc_run", `{}`, telemetry.PTCOutcomeError},
	}
	for _, c := range calls {
		ad, state := s.Lookup(c.tool)
		if state != tools.StateReady || ad == nil {
			t.Fatalf("%s 不在工具面上（state=%v, skipped=%v）", c.tool, state, s.Skipped())
		}
		// 埋点不得新增失败路径：这些调用各自都该回到"参数问题"的结果里，而不是 panic/报错。
		if _, err := ad.Call(ctx, c.args); err != nil {
			t.Fatalf("%s.Call 返回 Go error：%v", c.tool, err)
		}
	}

	if got := telemetry.DroppedLabels(); got != droppedBefore {
		t.Errorf("PTC 调用指标把标签丢了：DroppedLabels() %d → %d", droppedBefore, got)
	}

	rows := ptcRowsByName(flushPTCMetrics(t, dir), telemetry.MetricPTCToolCallsTotal)
	if len(rows) != len(calls) {
		t.Fatalf("%s 行数 = %d, want %d（每次 ptc_* 调用各记一次）", telemetry.MetricPTCToolCallsTotal, len(rows), len(calls))
	}
	for i, row := range rows {
		labels := ptcLabelsOf(row)
		if labels[telemetry.LabelPTCTool] != calls[i].tool || labels[telemetry.LabelPTCOutcome] != calls[i].wantOut {
			t.Errorf("第 %d 条标签 = %v, want ptc_tool=%s ptc_outcome=%s",
				i, labels, calls[i].tool, calls[i].wantOut)
		}
		if row["value"] != float64(1) {
			t.Errorf("第 %d 条 delta = %v, want 1", i, row["value"])
		}
	}
}

// TestPTCCheckFailureAndRunStatsMetric 钉住校验与执行两档（要真跑 ptc_runner.py）：
//   - ptc_check 没过 → yagent.ptc.check_failures_total +1，标签是首个诊断的 kind；
//   - 成功的 ptc_run → yagent.ptc.run_tool_calls / yagent.ptc.run_emit_bytes 各一行，
//     值分别来自 Stats.ToolCalls 与 emit 载荷的 JSON 长度。
//
// 脚本用最小夹具：坏脚本 import ptc 里不存在的成员（kind = UnknownTool），
// 好脚本只 emit 一个对象（0 次工具回调，emit 载荷非空）。
func TestPTCCheckFailureAndRunStatsMetric(t *testing.T) {
	requirePtcRunner(t)
	usePTCConfig(t, config.PTCConfig{Enabled: true, Python: "python3"})

	const scriptName = "yagent_metrics_probe"
	deps := codingDeps()
	deps.ProjectPath = t.TempDir()
	t.Cleanup(func() {
		p, err := ptc.Resolve(deps.ProjectPath, scriptName)
		if err != nil {
			return
		}
		_ = os.RemoveAll(p.Dir)
	})

	dir := initPTCTelemetry(t)
	droppedBefore := telemetry.DroppedLabels()

	s := tools.NewSurface(toolspec.ProfileCoding, deps, tools.SurfaceOptions{})
	ctx := context.Background()

	badScript := "from ptc import emit, definitely_not_a_tool\n\n\ndef main() -> None:\n    emit({\"n\": 1})\n"
	goodScript := "from ptc import emit\n\n\ndef main() -> None:\n    emit({\"n\": 1})\n"

	// call 按参数表调用一个 ptc_* 工具，把回执解成 JSON 对象（回执形状一律是对象）。
	call := func(tool string, params map[string]interface{}) map[string]interface{} {
		t.Helper()
		ad, state := s.Lookup(tool)
		if state != tools.StateReady || ad == nil {
			t.Fatalf("%s 不在工具面上（state=%v, skipped=%v）", tool, state, s.Skipped())
		}
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatalf("序列化 %s 的入参失败：%v", tool, err)
		}
		out, err := ad.Call(ctx, string(raw))
		if err != nil {
			t.Fatalf("%s 返回 Go error：%v", tool, err)
		}
		var obj map[string]interface{}
		if err := json.Unmarshal([]byte(out), &obj); err != nil {
			t.Fatalf("%s 的回执不是 JSON 对象：%v\n%s", tool, err, out)
		}
		return obj
	}

	// 1) 写坏脚本（落盘成功，但静态校验必然报 UnknownTool）。
	writeRes := call("ptc_write", map[string]interface{}{"name": scriptName, "code": badScript})
	if writeRes["ok"] != true {
		t.Fatalf("ptc_write 应落盘成功（校验失败不影响落盘）：%v", writeRes)
	}
	// 2) 显式校验一次：这次要记进 check_failures_total，kind 取首个诊断。
	checkRes := call("ptc_check", map[string]interface{}{"name": scriptName})
	if checkRes["ok"] != false {
		t.Fatalf("坏脚本的 ptc_check 应 ok=false：%v", checkRes)
	}
	// 3) 覆盖成好脚本，再跑：成功的 run 记两个直方图。
	call("ptc_write", map[string]interface{}{"name": scriptName, "code": goodScript, "overwrite": true})
	runRes := call("ptc_run", map[string]interface{}{"name": scriptName})
	if runRes["ok"] != true {
		t.Fatalf("好脚本的 ptc_run 应 ok=true：%v", runRes)
	}

	if got := telemetry.DroppedLabels(); got != droppedBefore {
		t.Errorf("PTC 指标把标签丢了：DroppedLabels() %d → %d", droppedBefore, got)
	}

	all := flushPTCMetrics(t, dir)

	// check_failures_total：写坏脚本那次 + 显式 ptc_check 那次，共 2 条，kind 都是 UnknownTool。
	failures := ptcRowsByName(all, telemetry.MetricPTCCheckFailuresTotal)
	if len(failures) != 2 {
		t.Fatalf("%s 行数 = %d, want 2（ptc_write 的校验段 + ptc_check 各一次）", telemetry.MetricPTCCheckFailuresTotal, len(failures))
	}
	for i, row := range failures {
		if k := ptcLabelsOf(row)[telemetry.LabelPTCDiagKind]; k != "UnknownTool" {
			t.Errorf("第 %d 条 ptc_diag_kind = %v, want UnknownTool", i, k)
		}
	}

	// run 的两个直方图：各 1 条；回调次数来自 Stats.ToolCalls（0 次），emit 字节数为正。
	toolCalls := ptcRowsByName(all, telemetry.MetricPTCRunToolCalls)
	emitBytes := ptcRowsByName(all, telemetry.MetricPTCRunEmitBytes)
	if len(toolCalls) != 1 || len(emitBytes) != 1 {
		t.Fatalf("run 直方图条数不对：tool_calls=%d emit_bytes=%d, want 1/1", len(toolCalls), len(emitBytes))
	}
	if toolCalls[0]["value"] != float64(0) {
		t.Errorf("%s = %v, want 0（好脚本没回调任何工具）", telemetry.MetricPTCRunToolCalls, toolCalls[0]["value"])
	}
	v, _ := emitBytes[0]["value"].(float64)
	if v <= 0 {
		t.Errorf("%s = %v, want > 0（emit 载荷非空）", telemetry.MetricPTCRunEmitBytes, v)
	}
	if toolCalls[0]["kind"] != "histogram" || emitBytes[0]["kind"] != "histogram" {
		t.Errorf("run 两个观测量必须是 histogram，得到 %v / %v", toolCalls[0]["kind"], emitBytes[0]["kind"])
	}
}

// TestPTCAuthMetric 钉住 ptc_run 授权判据的两个结论各记一次（WorkspaceGuard.checkPtc）：
//
//	require_auth = true  → ptc_outcome = required（判据拦下，必须用户确认才能执行）
//	require_auth = false → ptc_outcome = not_required（闸门显式关闭，直通）
//
// 判据只看配置与工具名，所以这两个分支不需要跑 python3（不依赖 PTC 运行时）。
func TestPTCAuthMetric(t *testing.T) {
	// loadProjectAuth 读 $HOME/.yagent/settings.json：开发机上若本项目已永久授权，Check 会
	// 一直放行、判据根本走不到，用例就退化成恒真。换到临时目录。
	t.Setenv("HOME", t.TempDir())

	dir := initPTCTelemetry(t)
	droppedBefore := telemetry.DroppedLabels()
	params := map[string]interface{}{"name": "some_script_name"}

	// 1) require_auth 缺省 true：判据拦下。
	usePTCConfig(t, config.PTCConfig{RequireAuth: true})
	guard := tools.NewWorkspaceGuard(t.TempDir(), tools.NewUserConfirmManager())
	if needsAuth, reason := guard.Check("ptc_run", params); !needsAuth || reason == "" {
		t.Fatalf("require_auth=true 时 ptc_run 应要求授权，得到 (%v, %q)", needsAuth, reason)
	}

	// 2) 显式 require_auth=false：闸门关闭，直通（presence 位必须为真）。
	usePTCConfig(t, config.PTCConfig{RequireAuth: false})
	fresh := tools.NewWorkspaceGuard(t.TempDir(), tools.NewUserConfirmManager())
	if needsAuth, reason := fresh.Check("ptc_run", params); needsAuth || reason != "" {
		t.Fatalf("require_auth=false 时 ptc_run 应直通，得到 (%v, %q)", needsAuth, reason)
	}

	if got := telemetry.DroppedLabels(); got != droppedBefore {
		t.Errorf("PTC 授权指标把标签丢了：DroppedLabels() %d → %d", droppedBefore, got)
	}

	rows := ptcRowsByName(flushPTCMetrics(t, dir), telemetry.MetricPTCAuthTotal)
	if len(rows) != 2 {
		t.Fatalf("%s 行数 = %d, want 2（两个分支各一次）", telemetry.MetricPTCAuthTotal, len(rows))
	}
	if o := ptcLabelsOf(rows[0])[telemetry.LabelPTCOutcome]; o != telemetry.PTCOutcomeRequired {
		t.Errorf("第一分支 ptc_outcome = %v, want %s", o, telemetry.PTCOutcomeRequired)
	}
	if o := ptcLabelsOf(rows[1])[telemetry.LabelPTCOutcome]; o != telemetry.PTCOutcomeNotRequired {
		t.Errorf("第二分支 ptc_outcome = %v, want %s", o, telemetry.PTCOutcomeNotRequired)
	}
	// 脚本名绝不能进标签（它是模型给的 ptc_run 参数）。
	for i, row := range rows {
		if l := ptcLabelsOf(row); len(l) != 1 {
			t.Errorf("第 %d 条的标签应只有 ptc_outcome 一维，得到 %v", i, l)
		}
	}
}
