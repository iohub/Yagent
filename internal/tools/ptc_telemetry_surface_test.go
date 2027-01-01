package tools_test

//
//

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

func initPTCTelemetry(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })
	return dir
}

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

func ptcRowsByName(m metrics, name string) []map[string]any {
	var out []map[string]any
	for _, row := range m {
		if row["name"] == name {
			out = append(out, row)
		}
	}
	return out
}

type metrics = []map[string]any

func ptcLabelsOf(row map[string]any) map[string]any {
	l, _ := row["labels"].(map[string]any)
	if l == nil {
		return map[string]any{}
	}
	return l
}

func usePTCConfig(t *testing.T, cfg config.PTCConfig) {
	t.Helper()
	old := config.GlobalPTC()
	t.Cleanup(func() { config.SetGlobalPTC(old, config.PTCPresence{RequireAuth: true}) })
	config.SetGlobalPTC(cfg, config.PTCPresence{RequireAuth: true})
}

func ptcSurfaceReady(t *testing.T) bool {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		return false
	}
	return ptc.Available() == nil
}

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

func TestPTCSurfaceStageMetric(t *testing.T) {
	cases := []struct {
		name       string
		cfg        config.PTCConfig
		wantStage  string
		wantInName bool

		needsRun bool
	}{
		{
			name:      "disabled",
			cfg:       config.PTCConfig{Enabled: false},
			wantStage: telemetry.PTCStageDisabled,
			needsRun:  false,
		},
		{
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

	writeRes := call("ptc_write", map[string]interface{}{"name": scriptName, "code": badScript})
	if writeRes["ok"] != true {
		t.Fatalf("ptc_write 应落盘成功（校验失败不影响落盘）：%v", writeRes)
	}
	checkRes := call("ptc_check", map[string]interface{}{"name": scriptName})
	if checkRes["ok"] != false {
		t.Fatalf("坏脚本的 ptc_check 应 ok=false：%v", checkRes)
	}
	call("ptc_write", map[string]interface{}{"name": scriptName, "code": goodScript, "overwrite": true})
	runRes := call("ptc_run", map[string]interface{}{"name": scriptName})
	if runRes["ok"] != true {
		t.Fatalf("好脚本的 ptc_run 应 ok=true：%v", runRes)
	}

	if got := telemetry.DroppedLabels(); got != droppedBefore {
		t.Errorf("PTC 指标把标签丢了：DroppedLabels() %d → %d", droppedBefore, got)
	}

	all := flushPTCMetrics(t, dir)

	failures := ptcRowsByName(all, telemetry.MetricPTCCheckFailuresTotal)
	if len(failures) != 2 {
		t.Fatalf("%s 行数 = %d, want 2（ptc_write 的校验段 + ptc_check 各一次）", telemetry.MetricPTCCheckFailuresTotal, len(failures))
	}
	for i, row := range failures {
		if k := ptcLabelsOf(row)[telemetry.LabelPTCDiagKind]; k != "UnknownTool" {
			t.Errorf("第 %d 条 ptc_diag_kind = %v, want UnknownTool", i, k)
		}
	}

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

func TestPTCAuthMetric(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	dir := initPTCTelemetry(t)
	droppedBefore := telemetry.DroppedLabels()
	params := map[string]interface{}{"name": "some_script_name"}

	usePTCConfig(t, config.PTCConfig{RequireAuth: true})
	guard := tools.NewWorkspaceGuard(t.TempDir(), tools.NewUserConfirmManager())
	if needsAuth, reason := guard.Check("ptc_run", params); !needsAuth || reason == "" {
		t.Fatalf("require_auth=true 时 ptc_run 应要求授权，得到 (%v, %q)", needsAuth, reason)
	}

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
	for i, row := range rows {
		if l := ptcLabelsOf(row); len(l) != 1 {
			t.Errorf("第 %d 条的标签应只有 ptc_outcome 一维，得到 %v", i, l)
		}
	}
}
