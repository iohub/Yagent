package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yagent/internal/blueprint"
	"yagent/internal/config"
	"yagent/internal/globalctx"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/messaging"
	"yagent/internal/toolspec"
)

//
//

type testBlueprintSource struct {
	root     string
	snap     *blueprint.Snapshot
	requests int
}

func (s *testBlueprintSource) Request() { s.requests++ }
func (s *testBlueprintSource) Snapshot() *blueprint.Snapshot {
	return s.snap
}
func (s *testBlueprintSource) Root() string { return s.root }

func blueprintProject(t *testing.T) (workDir string, snap *blueprint.Snapshot) {
	t.Helper()
	workDir = t.TempDir()
	mk := func(rel, body string) {
		full := filepath.Join(workDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatalf("夹具目录失败: %v", err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatalf("夹具写入失败: %v", err)
		}
	}
	mk("go.mod", "module example.com/x\n\ngo 1.25\n")
	mk("internal/a/a.go", "package a\n\nfunc Alpha() string { return \"alpha\" }\n")
	for i := 0; i < 41; i++ {
		mk("internal/a/fill"+pad2(i)+".go", "package a\n")
	}
	mk("internal/b/b.go", "package b\n\nimport \"example.com/x/internal/a\"\n\nvar _ = a.Alpha\n")

	snap, err := blueprint.Scan(workDir, blueprint.DefaultOptions())
	if err != nil {
		t.Fatalf("夹具扫描失败: %v", err)
	}
	for _, want := range []string{"internal/a", "internal/b"} {
		if _, ok := snap.DerivedModuleSet()[want]; !ok {
			t.Fatalf("夹具没把 %q 扫成独立一片: leaves=%d", want, len(snap.Leaves))
		}
	}
	return workDir, snap
}

func pad2(i int) string {
	return fmt.Sprintf("%02d", i)
}

func newBlueprintRepoAgent(t *testing.T, workDir string, engine llm.Engine, view *BlueprintView) *RepoAgent {
	t.Helper()
	gctx := newTestGlobalCtx(workDir)
	gctx.FullYoloMode = true
	publisher := messaging.NewMessagePublisher(nil)
	gctx.Publisher = publisher

	return NewRepoAgent(RepoAgentParams{
		Formatter:            gctx,
		Publisher:            publisher,
		Env:                  globalctx.NewEnvView(gctx),
		Files:                gctx.FileOps,
		Search:               gctx.SearchOps,
		RepoOps:              gctx.RepoOps,
		Flow:                 gctx.FlowOps,
		DeepThinker:          gctx.DeepThinkingTool,
		Guard:                gctx.Guard,
		LLM:                  engine,
		MaxSteps:             8,
		EnhancedCommanderCfg: config.EnhancedCommanderConfig{},
		Blueprint:            view,
	})
}

func exitWithBlueprint(text string, items []map[string]interface{}) *llm.Response {
	args, err := json.Marshal(map[string]interface{}{
		"reason":    "分析完成",
		"handoff":   map[string]interface{}{"conclusion": "done", "status": "ok"},
		"blueprint": items,
	})
	if err != nil {
		panic(err)
	}
	return &llm.Response{Choices: []llm.Choice{{
		Content: text,
		ToolCalls: []llm.ToolCall{{
			ID:       "call_exit",
			Type:     "function",
			Function: llm.FunctionCall{Name: "agent_exit", Arguments: string(args)},
		}},
	}}}
}

func TestE2ERepoRunWritesBlueprintFile(t *testing.T) {
	workDir, snap := blueprintProject(t)
	storeRoot := filepath.Join(t.TempDir(), "blueprint")
	src := &testBlueprintSource{root: storeRoot, snap: snap}
	view := NewBlueprintView(src, "repo", true, 4000, 1500, nil)

	engine := newScripted(map[string][]scriptStep{"repo": {
		toolCallStep("read_file", map[string]interface{}{"target_file": "internal/a/a.go"}),
		fixed(exitWithBlueprint("internal/a 是这套夹具的算法片。", []map[string]interface{}{
			{
				"section": "modules",
				"module":  "internal/a",
				"field":   "purpose",
				"claim":   "放夹具算法：入口在 a.go，导出 Alpha/Beta/Gamma 三个常量",
				"where":   "internal/a/a.go:3",
			},
		})),
	}})

	agent := newBlueprintRepoAgent(t, workDir, engine, view)
	res, err := agent.Run(memory.WithDelegationID(context.Background(), "call_delegate_repo_1"), "看看 internal/a 是干什么的")
	if err != nil {
		t.Fatalf("委派失败: %v", err)
	}

	if len(res.Blueprint) != 1 || res.Blueprint[0].Module != "internal/a" {
		t.Errorf("提交没被采集进 AgentResult: %+v", res.Blueprint)
	}
	if strings.Join(res.EvidenceFiles, ",") != "internal/a/a.go" {
		t.Errorf("证据集不对: %v, 要只有一条 internal/a/a.go", res.EvidenceFiles)
	}
	if !strings.Contains(res.BlueprintAccount, "写入 1 条") || strings.Contains(res.BlueprintAccount, "拒收") {
		t.Errorf("落地账目不对: %q", res.BlueprintAccount)
	}

	data, err := os.ReadFile(blueprint.DocPath(storeRoot))
	if err != nil {
		t.Fatalf("blueprint.md 没落盘（整条链路的终点）: %v", err)
	}
	body := string(data)
	for _, want := range []string{
		"导出 Alpha/Beta/Gamma 三个常量", "## Modules/internal/a", "field:purpose",
		"src:repo_agent@call_del",

		`"module_fingerprints"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("文档里少了 %q:\n%s", want, body)
		}
	}
	if src.requests == 0 {
		t.Errorf("注入侧一次都没请求重派生（每轮重派生的判据没被执行）")
	}
}

func TestE2ERepoRunDoesNotWriteUnreadModule(t *testing.T) {
	workDir, snap := blueprintProject(t)
	storeRoot := filepath.Join(t.TempDir(), "blueprint")
	src := &testBlueprintSource{root: storeRoot, snap: snap}
	view := NewBlueprintView(src, "repo", true, 4000, 1500, nil)

	engine := newScripted(map[string][]scriptStep{"repo": {
		toolCallStep("read_file", map[string]interface{}{"target_file": "internal/b/b.go"}),
		fixed(exitWithBlueprint("关于 internal/a 的臆测。", []map[string]interface{}{
			{
				"section": "modules", "module": "internal/a", "field": "purpose",
				"claim": "a claim about a module this run never opened", "where": "internal/a/a.go",
			},
		})),
	}})

	agent := newBlueprintRepoAgent(t, workDir, engine, view)
	res, err := agent.Run(context.Background(), "看看 internal/b")
	if err != nil {
		t.Fatalf("钩子把错误传给了委派（I11）: %v", err)
	}
	if _, err := os.Stat(blueprint.DocPath(storeRoot)); err == nil {
		data, _ := os.ReadFile(blueprint.DocPath(storeRoot))
		t.Errorf("没读过的片被写进了文档:\n%s", data)
	}
	if !strings.Contains(res.BlueprintAccount, "outside-evidence-set") {
		t.Errorf("拒收原因没回到对话里: %q", res.BlueprintAccount)
	}
	if !strings.Contains(res.BlueprintAccount, "写入 0 条") {
		t.Errorf("账目没说明一条都没落地: %q", res.BlueprintAccount)
	}
}

func TestBlueprintResidentNeverEntersMemory(t *testing.T) {
	workDir, snap := blueprintProject(t)
	storeRoot := filepath.Join(t.TempDir(), "blueprint")
	view := NewBlueprintView(&testBlueprintSource{root: storeRoot, snap: snap}, "repo", true, 4000, 1500, nil)

	block := view.Resident()
	if !strings.Contains(block, "Repository Blueprint") {
		t.Fatalf("常驻块没渲染出来: %q", block)
	}
	marker := ""
	for _, line := range strings.Split(block, "\n") {
		if strings.TrimSpace(line) != "" {
			marker = line
			break
		}
	}
	if len(marker) < 10 {
		t.Fatalf("标记太短，测不出任何东西: %q", marker)
	}

	engine := newScripted(map[string][]scriptStep{"repo": {
		fixed(textResponse("调查完成。")),
	}})
	agent := newBlueprintRepoAgent(t, workDir, engine, view)
	res, err := agent.Run(context.Background(), "这个仓库有什么")
	if err != nil {
		t.Fatalf("委派失败: %v", err)
	}
	call := lastCallFor(t, engine, "repo")
	if !strings.Contains(messagesText(call.Messages), marker) {
		t.Errorf("常驻骨架没进这次 LLM 调用的 system prompt:\n%s", truncateForFailure(messagesText(call.Messages)))
	}
	hits := 0
	for _, m := range res.Memory {
		if strings.Contains(m.Content, marker) {
			hits++
		}
	}
	if hits != 1 {
		t.Errorf("蓝图块在记忆里出现了 %d 次, 要 1 次（只该在 system prompt 那一条）", hits)
	}
}

func TestBlueprintInjectIntoGatesResidentOnly(t *testing.T) {
	_, snap := blueprintProject(t)
	src := &testBlueprintSource{root: filepath.Join(t.TempDir(), "blueprint"), snap: snap}

	off := NewBlueprintView(src, "repo", false, 4000, 1500, nil)
	if got := off.Resident(); got != "" {
		t.Errorf("inject_into 之外的站点还是渲染了常驻块: %q", got)
	}

	fn := blueprintExecutor(off)
	if fn == nil {
		t.Fatalf("blueprintExecutor 返回了 nil")
	}
	out, err := fn(context.Background(), map[string]interface{}{"section": "modules"})
	if err != nil {
		t.Fatalf("read_blueprint 报错: %v", err)
	}
	text, _ := out.(string)
	if !strings.Contains(text, "internal/a") {
		t.Errorf("关掉注入后读通道也读不到骨架了:\n%s", text)
	}
}

func TestReadBlueprintDegradesInsteadOfVanishing(t *testing.T) {
	deps := &toolspec.Deps{Blueprint: blueprintExecutor(nil)}
	spec, ok := toolspec.Get("read_blueprint")
	if !ok || spec == nil {
		t.Fatalf("read_blueprint 没注册进注册表")
	}
	avail, reason := spec.Available(deps)
	if !avail {
		t.Errorf("没有蓝图时工具被摘掉了: %s", reason)
	}
	out, err := deps.Blueprint(context.Background(), map[string]interface{}{})
	if err != nil {
		t.Fatalf("降级回执不该报错: %v", err)
	}
	text, _ := out.(string)
	for _, want := range []string{"not available", "YAGENT_BLUEPRINT", "semantic_search"} {
		if !strings.Contains(text, want) {
			t.Errorf("降级回执少了 %q:\n%s", want, text)
		}
	}
}

func TestE2EPlainTextRepoRunIsNudgedIntoSubmitting(t *testing.T) {
	workDir, snap := blueprintProject(t)
	storeRoot := filepath.Join(t.TempDir(), "blueprint")
	view := NewBlueprintView(&testBlueprintSource{root: storeRoot, snap: snap}, "repo", true, 4000, 1500, nil)

	engine := newScripted(map[string][]scriptStep{"repo": {
		fixed(textResponse("internal/a 是这套夹具的算法片，调查完成。")),
		toolCallStep("read_file", map[string]interface{}{"target_file": "internal/a/a.go"}),
		fixed(exitWithBlueprint("补交结论。", []map[string]interface{}{
			{"section": "modules", "module": "internal/a", "field": "purpose",
				"claim": "holds the fixture algorithms", "where": "internal/a/a.go:3"},
		})),
	}})
	agent := newBlueprintRepoAgent(t, workDir, engine, view)

	if _, err := agent.Run(context.Background(), "看看 internal/a 是干什么的"); err != nil {
		t.Fatalf("委派失败: %v", err)
	}
	data, err := os.ReadFile(blueprint.DocPath(storeRoot))
	if err != nil {
		t.Fatalf("提醒没有把这次 run 推向 agent_exit，蓝图没落盘: %v", err)
	}
	if !strings.Contains(string(data), "holds the fixture algorithms") {
		t.Errorf("落盘了但内容不对:\n%s", data)
	}
	if len(engine.CallsFor("repo")) < 2 {
		t.Fatalf("Repo 只被调用 %d 次，提醒分支根本没进", len(engine.CallsFor("repo")))
	}
	second := messagesText(engine.CallsFor("repo")[1].Messages)
	if !strings.Contains(second, "Call `agent_exit` now") {
		t.Errorf("第二次调用里没有收尾契约的提醒:\n%s", truncateForFailure(second))
	}
	if strings.Contains(second, "explore/edit/run/verify") {
		t.Errorf("Repo 收到的是通用那条\"再去执行一轮\"提醒 —— 它的报告本来就是交付物")
	}
}

func TestE2ERepoStillRefusingToExitKeepsItsReport(t *testing.T) {
	workDir, snap := blueprintProject(t)
	storeRoot := filepath.Join(t.TempDir(), "blueprint")
	view := NewBlueprintView(&testBlueprintSource{root: storeRoot, snap: snap}, "repo", true, 4000, 1500, nil)

	engine := newScripted(map[string][]scriptStep{"repo": {
		fixed(textResponse("第一版报告：internal/a 负责夹具算法。")),
		fixed(textResponse("第二版报告，仍然不收尾。")),
	}})
	agent := newBlueprintRepoAgent(t, workDir, engine, view)
	res, err := agent.Run(context.Background(), "看看 internal/a")
	if err != nil {
		t.Fatalf("提醒之后模型仍不收尾，不该把委派变成错误: %v", err)
	}
	if !strings.Contains(res.Deliverable, "报告") {
		t.Errorf("交付物丢了: %q", truncateForFailure(res.Deliverable))
	}
	if _, err := os.Stat(blueprint.DocPath(storeRoot)); err == nil {
		t.Errorf("没有任何提交却写出了文档")
	}
	if n := len(engine.CallsFor("repo")); n != 2 {
		t.Errorf("Repo 被调了 %d 次, 要 2 次（提醒一次，然后接受它的选择）", n)
	}
}
