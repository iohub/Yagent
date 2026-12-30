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

// PTC（Programmatic Tool Calling）的端到端链路：工具面 → executor 循环 → ptc_* 工具 →
// internal/ptc → ptc_runner.py 子进程 → 工具回调 → emit → 回到上下文。
//
// 这条链最容易的失效形状不是"报错"，而是**中间结果漏进上下文**：脚本里的 30 次 read_file
// 一旦按普通工具回执进 messages，PTC 的 token 收益就归零了，而功能看起来完全正常。
// 所以下面的核心断言不是"没崩"，而是"最后一次 LLM 调用的 RoleTool 里 read_file 恰好 0 条"。
//
// 两个纪律：
//   - 这些用例改 config 全局态（SetGlobalPTC），一律不 t.Parallel —— Go 会先跑完所有
//     串行用例再跑并行用例，所以非并行用例之间不会互相看到对方的全局配置；
//   - 跳过条件（没有 python3 / 找不到 runner）写在 helper 里，不在 Test 函数体第一层裸 skip。

// ptcToolNames 是六个 ptc_* 工具名（断言按集合比，顺序无关）。
var ptcToolNames = []string{"ptc_check", "ptc_edit", "ptc_help", "ptc_read", "ptc_run", "ptc_write"}

// usePTCConfig 在用例期间改写全局 PTC 配置，并在 t.Cleanup 还原。
// config.GlobalPTC 是进程级共享状态：漏还原会让后面的用例（工具面 golden、Skipped 断言）
// 看到一个"莫名开着 PTC"的世界。
func usePTCConfig(t *testing.T, enabled, requireAuth bool) {
	t.Helper()
	old := config.GlobalPTC()
	t.Cleanup(func() { config.SetGlobalPTC(old, config.PTCPresence{RequireAuth: true}) })
	config.SetGlobalPTC(
		config.PTCConfig{Enabled: enabled, RequireAuth: requireAuth},
		config.PTCPresence{RequireAuth: true},
	)
}

// requirePtcRuntime 确认这台机器能真的跑 PTC（python3 在 PATH 上 + runner 文件在）。
// go test 的 cwd 是包目录，ptc.RunnerPath() 会自己回落 ../../dist/bin/ptc_runner.py。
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

// ptcTestSurface 按画像构造真实工具面：只装配 Files 这一个端口，其余端口为 nil →
// 对应工具进 Skipped，而六个 ptc_* 需要的 deps.PTC 由 NewSurface 自己挂上（Surface 即 PTCPort）。
func ptcTestSurface(t *testing.T, profile toolspec.Profile, workDir string) *tools.Surface {
	t.Helper()
	deps := &toolspec.Deps{
		AgentName:   profile.Agent,
		ProjectPath: workDir,
		Files:       tools.NewFileOperationsTool(workDir),
	}
	return tools.NewSurface(profile, deps, tools.SurfaceOptions{})
}

// cleanupPtcScript 删掉 /tmp/ptc 下**本用例**（按 workDir 算出的 projectID）的脚本目录。
// 只删 ptc.Resolve 指向的那一个目录，不碰真实 /tmp/ptc 里的其它项目。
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

// surfaceHas 判断工具面上是否有该名字的适配器。
func surfaceHas(s *tools.Surface, name string) bool {
	for _, n := range s.Names() {
		if n == name {
			return true
		}
	}
	return false
}

// ptcReceipts 按顺序取出 messages 里某个工具的全部 RoleTool 回执（解码成 JSON 对象）。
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

// lastReceipt 取 messages 里该工具最近的一条回执（Step 之间传 sha256 用）。
func lastReceipt(t *testing.T, messages []llm.Message, toolName string) map[string]interface{} {
	t.Helper()
	all := ptcReceipts(t, messages, toolName)
	if len(all) == 0 {
		t.Fatalf("messages 里没有 %s 的回执：%s", toolName, dumpContents(messages))
	}
	return all[len(all)-1]
}

// diagKinds 取回执 diagnostics 里的全部诊断 kind（未识别形状直接忽略，由调用方断言非空）。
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

// emittedObject 取 ptc_run 回执里 emitted[0] 这个对象。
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

// jsonNum 读一个 JSON 数字（encoding/json 解出来一律是 float64）。
func jsonNum(obj map[string]interface{}, key string) float64 {
	v, _ := obj[key].(float64)
	return v
}

// ptcE2EBadScript 是首版脚本：probe 里读了 read_file 返回中不存在的字段 warnings
// （read_file 的 output schema 没有这个字段），因此 ptc_check 必然给出 UnknownResultField。
// 它同时做两次 read_file（首窗 + 续窗），所以一次 ptc_run 就有 2 次工具回调 ——
// stats.tool_calls 才数得出"脚本内部真的调了多次工具"。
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

// ptcEditFind / ptcEditReplace 是 ptc_edit 的修正：把未知字段换成真实存在的 total_lines。
const (
	ptcEditFind    = `"total": rest["warnings"]`
	ptcEditReplace = `"total": rest["total_lines"]`
)

// ptcGoodScript 是 ptcE2EBadScript 修好后的版本。用一次 Replace 派生而不是再抄一份源码：
// 两份脚本一旦漂移，"ptc_edit 真的把它修好了"这条断言就变成自说自话。
var ptcGoodScript = func() string {
	out := strings.Replace(ptcE2EBadScript, ptcEditFind, ptcEditReplace, 1)
	if out == ptcE2EBadScript {
		panic("ptc_e2e_test 夹具失配：ptcE2EBadScript 里找不到 " + ptcEditFind)
	}
	return out
}()

// writePtcFixture 在 workDir 里放三份被脚本读的文件。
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

// TestPtcEndToEndIteration 是 PTC 的主闭环（docs/ptc-design.md §16）：
//
//	ptc_write(坏版) → ptc_check(UnknownResultField) → ptc_edit(修正) →
//	ptc_run(entry=probe) → ptc_run(默认 main) → 纯文本收尾
//
// 全程走真实工具面、真实 ptc_* 工具实现、真实 ptc_runner.py 子进程、真实 read_file
// （脚本回调的工具就是 FileOperationsTool，读的是 workDir 里的真实文件）；只有两处是替身：
// LLM 用 scripted 引擎按步回放，WorkspaceGuard 故意留空（deps.Guard=nil → ptc_run 不问授权，
// 授权那条链单独由 TestPtcRunRequiresAuth 覆盖）。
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
			// 1) 首版脚本：故意带一个 read_file 不存在的返回字段
			toolCallStep("ptc_write", map[string]interface{}{
				"name": scriptName,
				"code": ptcE2EBadScript,
			}),
			// 2) 静态校验必须报 UnknownResultField（这条不跑脚本）
			toolCallStep("ptc_check", map[string]interface{}{"name": scriptName}),
			// 3) 拿上一步 ptc_write 的 sha256 做乐观锁，改掉那个字段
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
			// 4) 跑 probe（带 ARGS，两次 read_file）
			toolCallStep("ptc_run", map[string]interface{}{
				"name":  scriptName,
				"entry": "probe",
				"args":  map[string]interface{}{"target": "alpha.txt"},
			}),
			// 5) 跑默认入口 main（循环读两个文件后聚合）
			toolCallStep("ptc_run", map[string]interface{}{"name": scriptName}),
			// 6) 收尾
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

	// ── 回执逐条检查 ───────────────────────────────────────────────────────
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

	// probe：alpha.txt 共 6 行，首窗 2 行 + 续窗 4 行。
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

	// main：读 FILES 里的两个文件后聚合。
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

	// ── token 收益的核心断言 ───────────────────────────────────────────────
	// 脚本内部读了两轮文件（probe 2 次 + main 2 次 = 4 次 read_file），但上下文里
	// 只能有 ptc_* 自己的回执：中间工具结果一个字节都不许进 messages。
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

// TestPtcRunRequiresAuth 钉住 ptc_run 的授权闸门（§3 D8）：
// 默认 require_auth=true → 要授权且理由里点出脚本名；其余五个 ptc_* 一律不问；
// 会话内允许一次之后同一工具不再问，但别的危险工具仍然要问（session 允许是按工具名的）；
// require_auth=false → 整体放行。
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

	// 只有 ptc_run 声明了 NeedsAuth；其余五个不许把模型拖进授权框。
	for _, name := range []string{"ptc_help", "ptc_read", "ptc_check", "ptc_write", "ptc_edit"} {
		if need, reason := h.guard.Check(name, params); need {
			t.Errorf("%s 不该要求授权（reason=%q）", name, reason)
		}
	}

	// 会话内允许一次：走真实 RequestAuth → 真 dispatcher → responder 答 allow_session。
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
	// session 允许是按工具名的，不能顺带放行别的危险工具。
	if need, _ := h.guard.Check("run_bash", map[string]interface{}{
		"command": "rm -rf /tmp/whatever", "is_dangerous": true,
	}); !need {
		t.Error("放行 ptc_run 之后 run_bash 也不问了：session 允许越界了")
	}

	// require_auth=false：用户显式关掉了这道闸，新建的 guard 也不该再问。
	usePTCConfig(t, true, false)
	fresh := tools.NewWorkspaceGuard(workDir, tools.NewUserConfirmManager())
	if need, reason := fresh.Check("ptc_run", params); need {
		t.Errorf("require_auth=false 时 ptc_run 不该要求授权（reason=%q）", reason)
	}
}

// TestPtcSurfaceDropsToolsWhenDisabled 钉住六个 ptc_* 的准入判据（§13）：
// PTC 关闭时它们连工具面都不上，而且 Skipped 里留下"为什么没有"；
// 打开后（且解释器/脚本根齐备）六个一起回到工具面上。
func TestPtcSurfaceDropsToolsWhenDisabled(t *testing.T) {
	workDir := t.TempDir()

	// 关闭态：不依赖 python3，任何环境都必须成立。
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

	// 打开态：需要 python3 + 可用的脚本根。
	requirePtcRuntime(t)
	usePTCConfig(t, true, true)
	on := ptcTestSurface(t, toolspec.ProfileCoding, workDir)
	for _, name := range ptcToolNames {
		if !surfaceHas(on, name) {
			t.Errorf("PTC 打开后 %s 应在工具面上（skipped=%v）", name, on.Skipped())
		}
	}
}

// TestPtcDirectorGetsAndRunsPtc 验证「PTC 是给所有 Agent 的能力」：
// Director 的画像里也有 EffectPtc，所以它的工具面上有六个 ptc_*；并且用生产那条
// directorToolRunner 真的写一份脚本再跑它 —— 回执形状与 executor 那条路一致。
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

// TestPtcDirectorLoopKeepsScriptCallsOutOfContext 是 Director 侧的全链路：Director 循环
// 里调一次 ptc_run，脚本内部读了两个文件，而回到模型上下文的只有那 1 条 ptc_run 回执。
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
