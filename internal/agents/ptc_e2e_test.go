package agents

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	directorpkg "yagent/internal/agents/director"
	"yagent/internal/config"
	"yagent/internal/llm"
	"yagent/internal/ptc"
	"yagent/internal/tools"
	"yagent/internal/toolspec"
)

//
//

var ptcToolNames = []string{"ptc_check", "ptc_edit", "ptc_help", "ptc_read", "ptc_run", "ptc_write"}

func usePTCConfig(t *testing.T, enabled, requireAuth bool) {
	t.Helper()
	old := config.GlobalPTC()
	t.Cleanup(func() { config.SetGlobalPTC(old, config.PTCPresence{RequireAuth: true}) })
	config.SetGlobalPTC(
		config.PTCConfig{Enabled: enabled, RequireAuth: requireAuth},
		config.PTCPresence{RequireAuth: true},
	)
}

func requirePtcRuntime(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skipf("跳过：PATH 上没有 python3（%v）", err)
	}
	runner := ptc.RunnerPath()
	if _, err := os.Stat(runner); err != nil {
		t.Skipf("跳过：找不到 PTC 执行器 %s（%v）", runner, err)
	}
}

func ptcTestSurface(t *testing.T, profile toolspec.Profile, workDir string) *tools.Surface {
	t.Helper()
	deps := &toolspec.Deps{
		AgentName:   profile.Agent,
		ProjectPath: workDir,
		Files:       tools.NewFileOperationsTool(workDir),
	}
	return tools.NewSurface(profile, deps, tools.SurfaceOptions{})
}

func cleanupPtcScript(t *testing.T, workDir, name string) {
	t.Cleanup(func() {
		p, err := ptc.Resolve(workDir, name)
		if err != nil {
			t.Logf("清理 PTC 脚本目录失败（Resolve）：%v", err)
			return
		}
		if err := os.RemoveAll(p.Dir); err != nil {
			t.Logf("清理 PTC 脚本目录失败（%s）：%v", p.Dir, err)
		}
	})
}

func surfaceHas(s *tools.Surface, name string) bool {
	for _, n := range s.Names() {
		if n == name {
			return true
		}
	}
	return false
}

func ptcReceipts(t *testing.T, messages []llm.Message, toolName string) []map[string]interface{} {
	t.Helper()
	var out []map[string]interface{}
	for _, m := range messages {
		if m.Role != llm.RoleTool || m.ToolName != toolName {
			continue
		}
		var obj map[string]interface{}
		if err := json.Unmarshal([]byte(m.Content), &obj); err != nil {
			t.Fatalf("%s 的回执不是 JSON 对象：%v\n%s", toolName, err, truncateForFailure(m.Content))
		}
		out = append(out, obj)
	}
	return out
}

func lastReceipt(t *testing.T, messages []llm.Message, toolName string) map[string]interface{} {
	t.Helper()
	all := ptcReceipts(t, messages, toolName)
	if len(all) == 0 {
		t.Fatalf("messages 里没有 %s 的回执：%s", toolName, dumpContents(messages))
	}
	return all[len(all)-1]
}

func diagKinds(raw interface{}) []string {
	items, _ := raw.([]interface{})
	var kinds []string
	for _, it := range items {
		obj, ok := it.(map[string]interface{})
		if !ok {
			continue
		}
		if k, _ := obj["kind"].(string); k != "" {
			kinds = append(kinds, k)
		}
	}
	return kinds
}

func emittedObject(t *testing.T, rec map[string]interface{}) map[string]interface{} {
	t.Helper()
	emitted, _ := rec["emitted"].([]interface{})
	if len(emitted) == 0 {
		t.Fatalf("ptc_run 回执没有 emitted：%v", rec)
	}
	obj, ok := emitted[0].(map[string]interface{})
	if !ok {
		t.Fatalf("emitted[0] 不是对象：%T", emitted[0])
	}
	return obj
}

func jsonNum(obj map[string]interface{}, key string) float64 {
	v, _ := obj[key].(float64)
	return v
}

const ptcE2EBadScript = `from ptc import emit, read_file

FILES = ["alpha.txt", "beta.txt"]


def probe() -> None:
    head = read_file(target_file=ARGS["target"], max_lines=2)
    rest = read_file(target_file=ARGS["target"], start_line=3, max_lines=10)
    emit({"target": ARGS["target"], "head_lines": head["lines"], "rest_lines": rest["lines"], "total": rest["warnings"]})


def main() -> None:
    out = []
    for name in FILES:
        r = read_file(target_file=name, max_lines=20)
        out.append({"file": name, "lines": r["lines"], "total": r["total_lines"]})
    emit({"files": out})
`

const (
	ptcEditFind    = `"total": rest["warnings"]`
	ptcEditReplace = `"total": rest["total_lines"]`
)

var ptcGoodScript = func() string {
	out := strings.Replace(ptcE2EBadScript, ptcEditFind, ptcEditReplace, 1)
	if out == ptcE2EBadScript {
		panic("ptc_e2e_test 夹具失配：ptcE2EBadScript 里找不到 " + ptcEditFind)
	}
	return out
}()

func writePtcFixture(t *testing.T, workDir string) {
	t.Helper()
	files := map[string]string{
		"alpha.txt": "alpha-1\nalpha-2\nalpha-3\nalpha-4\nalpha-5\nalpha-6\n",
		"beta.txt":  "beta-1\nbeta-2\nbeta-3\n",
		"gamma.txt": "gamma-1\n",
	}
	for name, content := range files {
		if err := writeFile(t, workDir, name, content); err != nil {
			t.Fatalf("写夹具 %s：%v", name, err)
		}
	}
}

func TestPtcEndToEndIteration(t *testing.T) {
	requirePtcRuntime(t)
	const scriptName = "inventory"

	workDir := t.TempDir()
	writePtcFixture(t, workDir)
	usePTCConfig(t, true, true)
	cleanupPtcScript(t, workDir, scriptName)

	surface := ptcTestSurface(t, toolspec.ProfileCoding, workDir)
	if !surfaceHas(surface, "ptc_run") {
		t.Fatalf("ProfileCoding 的工具面上没有 ptc_run（skipped=%v）", surface.Skipped())
	}
	if !surfaceHas(surface, "read_file") {
		t.Fatalf("ProfileCoding 的工具面上没有 read_file（skipped=%v）", surface.Skipped())
	}

	engine := newScripted(map[string][]scriptStep{
		"coding": {
			toolCallStep("ptc_write", map[string]interface{}{
				"name": scriptName,
				"code": ptcE2EBadScript,
			}),
			toolCallStep("ptc_check", map[string]interface{}{"name": scriptName}),
			func(messages []llm.Message, _ []llm.ToolDef) *llm.Response {
				sha, _ := lastReceipt(t, messages, "ptc_write")["sha256"].(string)
				if sha == "" {
					t.Fatalf("ptc_write 的回执里没有 sha256：%s", dumpContents(messages))
				}
				return makeToolCallResponse("ptc_edit", toolCallJSON(map[string]interface{}{
					"name":        scriptName,
					"base_sha256": sha,
					"edits": []interface{}{map[string]interface{}{
						"find":    ptcEditFind,
						"replace": ptcEditReplace,
					}},
				}))
			},
			toolCallStep("ptc_run", map[string]interface{}{
				"name":  scriptName,
				"entry": "probe",
				"args":  map[string]interface{}{"target": "alpha.txt"},
			}),
			toolCallStep("ptc_run", map[string]interface{}{"name": scriptName}),
			fixed(textResponse("PTC 完成")),
		},
	})

	res, err := RunAgentLoop(context.Background(), ExecutorConfig{
		SystemPrompt: "你是 Coding-Agent，用 PTC 脚本清点工作区里的文件。",
		UserInput:    "用一个 PTC 脚本清点工作区里的文件，并把结果汇总给我。",
		Surface:      surface,
		LLM:          engine,
		MaxSteps:     10,
		AgentName:    "Coding-Agent",
	})
	if err != nil {
		t.Fatalf("RunAgentLoop：%v", err)
	}

	calls := engine.CallsFor("coding")
	if len(calls) < 6 {
		t.Fatalf("LLM 调用次数 = %d, want >= 6（六步闭环每步都要问一次模型）", len(calls))
	}
	last := calls[len(calls)-1].Messages

	wrote := ptcReceipts(t, last, "ptc_write")
	if len(wrote) != 1 {
		t.Fatalf("ptc_write 回执 = %d 条, want 1", len(wrote))
	}
	if ok, _ := wrote[0]["ok"].(bool); !ok {
		t.Fatalf("ptc_write 回执 ok != true：%v", wrote[0])
	}
	writeSHA, _ := wrote[0]["sha256"].(string)
	if len(writeSHA) != 64 {
		t.Errorf("ptc_write 回执的 sha256 = %q, want 64 位十六进制", writeSHA)
	}

	checked := ptcReceipts(t, last, "ptc_check")
	if len(checked) != 1 {
		t.Fatalf("ptc_check 回执 = %d 条, want 1", len(checked))
	}
	if ok, _ := checked[0]["ok"].(bool); ok {
		t.Errorf("坏版脚本的 ptc_check 不该 ok：%v", checked[0])
	}
	kinds := diagKinds(checked[0]["diagnostics"])
	foundUnknown := false
	for _, k := range kinds {
		if k == "UnknownResultField" {
			foundUnknown = true
		}
	}
	if !foundUnknown {
		t.Errorf("ptc_check 的诊断 = %v, want 含 UnknownResultField", kinds)
	}

	edited := ptcReceipts(t, last, "ptc_edit")
	if len(edited) != 1 {
		t.Fatalf("ptc_edit 回执 = %d 条, want 1", len(edited))
	}
	if ok, _ := edited[0]["ok"].(bool); !ok {
		t.Fatalf("ptc_edit 回执 ok != true：%v", edited[0])
	}
	if jsonNum(edited[0], "applied") != 1 {
		t.Errorf("ptc_edit applied = %v, want 1", edited[0]["applied"])
	}
	if editSHA, _ := edited[0]["sha256"].(string); editSHA == "" || editSHA == writeSHA {
		t.Errorf("修正后的 sha256 = %q，应当与写入时的 %q 不同", editSHA, writeSHA)
	}

	runs := ptcReceipts(t, last, "ptc_run")
	if len(runs) != 2 {
		t.Fatalf("ptc_run 回执 = %d 条, want 2", len(runs))
	}
	probeRun, mainRun := runs[0], runs[1]
	for i, rec := range []map[string]interface{}{probeRun, mainRun} {
		if ok, _ := rec["ok"].(bool); !ok {
			t.Fatalf("第 %d 次 ptc_run 回执 ok != true：%v", i+1, rec)
		}
		stats, _ := rec["stats"].(map[string]interface{})
		if got := jsonNum(stats, "tool_calls"); got < 2 {
			t.Errorf("第 %d 次 ptc_run 的 stats.tool_calls = %v, want >= 2（脚本内部真的调了多次 read_file）",
				i+1, got)
		}
	}

	probeOut := emittedObject(t, probeRun)
	if probeOut["target"] != "alpha.txt" {
		t.Errorf("probe 回执的 target = %v, want alpha.txt", probeOut["target"])
	}
	if got := jsonNum(probeOut, "head_lines"); got != 2 {
		t.Errorf("probe.head_lines = %v, want 2", got)
	}
	if got := jsonNum(probeOut, "rest_lines"); got != 4 {
		t.Errorf("probe.rest_lines = %v, want 4", got)
	}
	if got := jsonNum(probeOut, "total"); got != 6 {
		t.Errorf("probe.total = %v, want 6（修正后的字段来自 read_file 的 total_lines）", got)
	}

	mainOut := emittedObject(t, mainRun)
	files, _ := mainOut["files"].([]interface{})
	if len(files) != 2 {
		t.Fatalf("main 回执的 files = %v, want 2 条", mainOut["files"])
	}
	wantLines := []float64{6, 3}
	for i, raw := range files {
		item, ok := raw.(map[string]interface{})
		if !ok {
			t.Fatalf("files[%d] 不是对象：%T", i, raw)
		}
		if got := jsonNum(item, "lines"); got != wantLines[i] {
			t.Errorf("files[%d].lines = %v, want %v", i, got, wantLines[i])
		}
	}

	if got := len(ptcReceipts(t, last, "read_file")); got != 0 {
		t.Errorf("最后一次 LLM 调用的上下文里有 %d 条 read_file 回执, want 0（PTC 的收益就是这些不进上下文）", got)
	}
	if got := len(runs); got != 2 {
		t.Errorf("上下文里的 ptc_run 回执 = %d 条, want 2", got)
	}
	for _, m := range last {
		if m.Role != llm.RoleTool {
			continue
		}
		if !strings.HasPrefix(m.ToolName, "ptc_") {
			t.Errorf("上下文里混进了非 PTC 工具回执： %s", m.ToolName)
		}
	}

	if res.Text != "PTC 完成" {
		t.Errorf("收尾文本 = %q, want %q", res.Text, "PTC 完成")
	}
}

func TestPtcRunRequiresAuth(t *testing.T) {
	workDir := t.TempDir()
	usePTCConfig(t, true, true)

	h := newAuthHarness(t, workDir)
	params := map[string]interface{}{"name": "inventory"}

	need, reason := h.guard.Check("ptc_run", params)
	if !need {
		t.Error("require_auth=true 时 ptc_run 必须要求授权")
	}
	if strings.TrimSpace(reason) == "" {
		t.Error("授权理由为空：用户看不到自己在批准什么")
	} else if !strings.Contains(reason, "inventory") {
		t.Errorf("授权理由没点出脚本名：%q", reason)
	}

	for _, name := range []string{"ptc_help", "ptc_read", "ptc_check", "ptc_write", "ptc_edit"} {
		if need, reason := h.guard.Check(name, params); need {
			t.Errorf("%s 不该要求授权（reason=%q）", name, reason)
		}
	}

	h.autoAnswer("allow_session")
	if err := h.guard.RequestAuth(context.Background(), "ptc_run", reason); err != nil {
		t.Fatalf("RequestAuth：%v", err)
	}
	if got := h.requests.count(); got != 1 {
		t.Errorf("授权请求 = %d 条, want 1", got)
	}
	if need, reason := h.guard.Check("ptc_run", params); need {
		t.Errorf("allow_session 之后 ptc_run 仍在要授权（reason=%q）", reason)
	}
	if need, _ := h.guard.Check("run_bash", map[string]interface{}{
		"command": "rm -rf /tmp/whatever", "is_dangerous": true,
	}); !need {
		t.Error("放行 ptc_run 之后 run_bash 也不问了：session 允许越界了")
	}

	usePTCConfig(t, true, false)
	fresh := tools.NewWorkspaceGuard(workDir, tools.NewUserConfirmManager())
	if need, reason := fresh.Check("ptc_run", params); need {
		t.Errorf("require_auth=false 时 ptc_run 不该要求授权（reason=%q）", reason)
	}
}

func TestPtcSurfaceDropsToolsWhenDisabled(t *testing.T) {
	workDir := t.TempDir()

	usePTCConfig(t, false, true)
	off := ptcTestSurface(t, toolspec.ProfileCoding, workDir)
	for _, name := range off.Names() {
		if strings.HasPrefix(name, "ptc_") {
			t.Errorf("PTC 关闭时 %s 仍在工具面上", name)
		}
	}
	skipped := map[string]string{}
	for _, it := range off.Skipped() {
		skipped[it.Name] = it.Reason
	}
	for _, name := range ptcToolNames {
		reason, ok := skipped[name]
		if !ok {
			t.Errorf("PTC 关闭时 %s 应出现在 Skipped 里（不然模型只会看到一个真空缺）", name)
			continue
		}
		if !strings.Contains(reason, "PTC") {
			t.Errorf("%s 的跳过原因没提到 PTC：%q", name, reason)
		}
	}

	requirePtcRuntime(t)
	usePTCConfig(t, true, true)
	on := ptcTestSurface(t, toolspec.ProfileCoding, workDir)
	for _, name := range ptcToolNames {
		if !surfaceHas(on, name) {
			t.Errorf("PTC 打开后 %s 应在工具面上（skipped=%v）", name, on.Skipped())
		}
	}
}

func TestPtcDirectorGetsAndRunsPtc(t *testing.T) {
	requirePtcRuntime(t)
	const scriptName = "director_inventory"

	workDir := t.TempDir()
	writePtcFixture(t, workDir)
	usePTCConfig(t, true, true)
	cleanupPtcScript(t, workDir, scriptName)

	director := newFullChainDirector(t, workDir, &fullChainMockLLM{})
	surface := director.surfaceOrDefault()
	for _, name := range ptcToolNames {
		if !surfaceHas(surface, name) {
			t.Errorf("Director 的工具面上没有 %s（skipped=%v）", name, surface.Skipped())
		}
	}

	runner := newDirectorToolRunner(director, &directorpkg.RunState{MaxSteps: 10})
	ctx := context.Background()

	out, err := runner.Call(ctx, "ptc_write", toolCallJSON(map[string]interface{}{
		"name": scriptName,
		"code": ptcGoodScript,
	}), "call_ptc_write")
	if err != nil {
		t.Fatalf("director ptc_write：%v", err)
	}
	var wrote map[string]interface{}
	if err := json.Unmarshal([]byte(out), &wrote); err != nil {
		t.Fatalf("ptc_write 回执不是 JSON：%v\n%s", err, truncateForFailure(out))
	}
	if ok, _ := wrote["ok"].(bool); !ok {
		t.Fatalf("director 的 ptc_write 回执 ok != true：%s", truncateForFailure(out))
	}

	out, err = runner.Call(ctx, "ptc_run", toolCallJSON(map[string]interface{}{
		"name": scriptName,
	}), "call_ptc_run")
	if err != nil {
		t.Fatalf("director ptc_run：%v", err)
	}
	var ran map[string]interface{}
	if err := json.Unmarshal([]byte(out), &ran); err != nil {
		t.Fatalf("ptc_run 回执不是 JSON：%v\n%s", err, truncateForFailure(out))
	}
	if ok, _ := ran["ok"].(bool); !ok {
		t.Fatalf("director 的 ptc_run 回执 ok != true：%s", truncateForFailure(out))
	}
	stats, _ := ran["stats"].(map[string]interface{})
	if got := jsonNum(stats, "tool_calls"); got < 2 {
		t.Errorf("director 跑出来的 stats.tool_calls = %v, want >= 2", got)
	}
	mainOut := emittedObject(t, ran)
	files, _ := mainOut["files"].([]interface{})
	if len(files) != 2 {
		t.Errorf("director 那次 ptc_run 的 files = %v, want 2 条", mainOut["files"])
	}
}

func TestPtcDirectorLoopKeepsScriptCallsOutOfContext(t *testing.T) {
	requirePtcRuntime(t)
	const scriptName = "director_loop"

	workDir := t.TempDir()
	writePtcFixture(t, workDir)
	usePTCConfig(t, true, true)
	cleanupPtcScript(t, workDir, scriptName)

	mock := &fullChainMockLLM{
		responses: []*llm.Response{
			makeToolCallResponse("ptc_write", toolCallJSON(map[string]interface{}{
				"name": scriptName,
				"code": ptcGoodScript,
			})),
			makeToolCallResponse("ptc_run", toolCallJSON(map[string]interface{}{
				"name": scriptName,
			})),
			makeTextThenExitResponse("PTC 完成"),
		},
	}

	director := newFullChainDirector(t, workDir, mock)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if _, err := director.Run(ctx, "用 PTC 脚本清点工作区里的文件"); err != nil {
		t.Fatalf("director.Run：%v", err)
	}
	if got := mock.CallCount(); got != 3 {
		t.Fatalf("Director 的 LLM 调用次数 = %d, want 3", got)
	}

	last := mock.callLog[len(mock.callLog)-1].Messages
	runs := ptcReceipts(t, last, "ptc_run")
	if len(runs) != 1 {
		t.Fatalf("Director 上下文里的 ptc_run 回执 = %d 条, want 1", len(runs))
	}
	if ok, _ := runs[0]["ok"].(bool); !ok {
		t.Fatalf("Director 的 ptc_run 回执 ok != true：%v", runs[0])
	}
	if got := len(ptcReceipts(t, last, "read_file")); got != 0 {
		t.Errorf("Director 上下文里有 %d 条 read_file 回执, want 0", got)
	}
	stats, _ := runs[0]["stats"].(map[string]interface{})
	if got := jsonNum(stats, "tool_calls"); got < 2 {
		t.Errorf("stats.tool_calls = %v, want >= 2", got)
	}
}
