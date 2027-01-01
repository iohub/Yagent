package agents

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"yagent/internal/config"
	"yagent/internal/plasma"
	"yagent/internal/tools"
)

//
//

const plasmaSpecReadOnly = `{
  "thinking": "需要只读审计能力",
  "agent_name": "Security Auditor",
  "agent_design": "You are a security auditor. Use read_file and search_by_regex to inspect code, then call agent_exit with reason and a handoff conclusion.",
  "tools_used": ["read_file", "search_by_regex"],
  "task_for_agent": "审计 internal/foo 的注入风险"
}`

type fakePlasmaGenerator struct {
	bundle *plasma.Bundle
	report *plasma.Report
	err    error

	calls    int
	lastTask string
	lastNote string
}

func (g *fakePlasmaGenerator) Generate(_ context.Context, task, contextNote string) (*TrampolineResult, error) {
	g.calls++
	g.lastTask, g.lastNote = task, contextNote
	if g.err != nil {
		return nil, g.err
	}
	return &TrampolineResult{Bundle: g.bundle, Report: g.report}, nil
}

type fakeFixtureRunner struct {
	failID string
	reason string
}

func (r fakeFixtureRunner) RunStructural(_ context.Context, _ *plasma.LinkPlan, f plasma.Fixture) (plasma.Outcome, error) {
	if r.failID != "" && r.failID == f.ID {
		return plasma.Outcome{FixtureID: f.ID, Reason: r.reason}, nil
	}
	return plasma.Outcome{FixtureID: f.ID, Passed: true}, nil
}

func (r fakeFixtureRunner) RunBehavioral(_ context.Context, _ *plasma.LinkPlan, f plasma.Fixture) (plasma.Outcome, error) {
	return plasma.Outcome{FixtureID: f.ID, Passed: true}, nil
}

func mustElaborate(t *testing.T, spec string) *plasma.Bundle {
	t.Helper()
	b, err := plasma.Elaborate([]byte(spec), plasma.DefaultDefaults())
	if err != nil {
		t.Fatalf("Elaborate: %v", err)
	}
	return b
}

func newPlasmaDirector(t *testing.T, gen PlasmaGenerator, runner plasma.FixtureRunner) *DirectorAgent {
	t.Helper()
	gctx := newTestGlobalCtx(t.TempDir())
	a := newDirectorAgentForTest(gctx, &mockEngine{}, nil, nil, nil, gen, nil, nil, 10, nil, 3, config.Config{}, nil)
	a.plasmaStore = plasma.NewStore(t.TempDir())
	a.plasmaRunner = runner
	return a
}

func delegateAdapter(t *testing.T, a *DirectorAgent, name string) *tools.Adapter {
	t.Helper()
	for _, ad := range a.surface.Adapters() {
		if ad.Name() == name {
			return ad
		}
	}
	t.Fatalf("工具面上没有 %s（现有：%v）", name, a.surface.Names())
	return nil
}

func callDelegateMeta(t *testing.T, ad *tools.Adapter, payload string) (string, error) {
	t.Helper()
	raw, err := ad.Call(context.Background(), payload)
	if err != nil {
		return "", err
	}
	var out string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("结果不是字符串：%v（原文 %s）", err, raw)
	}
	return out, nil
}

func TestDelegateMeta_RegistersAndRunsGeneratedAgent(t *testing.T) {
	gen := &fakePlasmaGenerator{bundle: mustElaborate(t, plasmaSpecReadOnly)}
	director := newPlasmaDirector(t, gen, fakeFixtureRunner{})
	before := len(director.surface.Adapters())

	ad := delegateAdapter(t, director, "delegate_meta")
	out, err := callDelegateMeta(t, ad, `{"task":"审计 internal/foo 的注入风险"}`)
	if err != nil {
		t.Fatalf("delegate_meta 失败：%v", err)
	}

	if gen.calls != 1 {
		t.Errorf("Generate 调用次数 = %d，want 1", gen.calls)
	}
	if gen.lastTask != "审计 internal/foo 的注入风险" {
		t.Errorf("交给生成器的 task = %q", gen.lastTask)
	}

	ca, ok := director.metaHandler.Get("delegate_security_auditor")
	if !ok {
		t.Fatal("生成的 Agent 没有注册成 delegate_security_auditor")
	}
	if ca.DisplayName != "Security Auditor" {
		t.Errorf("DisplayName = %q", ca.DisplayName)
	}
	if _, found := director.executorConfigFor("security_auditor"); !found {
		t.Error("执行参数没有登记：runCustomAgent 会回落历史硬编码（MaxSteps=15 硬写）")
	}
	if got := len(director.surface.Adapters()); got != before+1 {
		t.Errorf("工具面适配器数量 = %d，want %d（注册后本回合就可见）", got, before+1)
	}
	delegateAdapter(t, director, "delegate_security_auditor")

	if entries := director.plasmaStore.List(); len(entries) == 0 {
		t.Error("产物没有落盘：重启后这个 Agent 会凭空消失")
	}
	for _, want := range []string{"delegate_security_auditor", "Grade: provisional", "Hash:"} {
		if !strings.Contains(out, want) {
			t.Errorf("结果文案缺 %q：\n%s", want, out)
		}
	}
}

func TestDelegateMeta_DuplicateRegistrationPrevented(t *testing.T) {
	gen := &fakePlasmaGenerator{bundle: mustElaborate(t, plasmaSpecReadOnly)}
	director := newPlasmaDirector(t, gen, fakeFixtureRunner{})
	ad := delegateAdapter(t, director, "delegate_meta")

	if _, err := callDelegateMeta(t, ad, `{"task":"第一次"}`); err != nil {
		t.Fatalf("第一次调用失败：%v", err)
	}
	adapters, registered := len(director.surface.Adapters()), director.metaHandler.Len()

	out, err := callDelegateMeta(t, ad, `{"task":"第二次"}`)
	if err != nil {
		t.Fatalf("第二次调用失败：%v", err)
	}
	if got := len(director.surface.Adapters()); got != adapters {
		t.Errorf("重复注册改了工具面：%d → %d", adapters, got)
	}
	if director.metaHandler.Len() != registered {
		t.Errorf("重复注册改了注册表：%d → %d", registered, director.metaHandler.Len())
	}
	if !strings.Contains(out, "已注册") {
		t.Errorf("第二次调用应说明复用现有 Agent：\n%s", out)
	}
}

func TestDelegateMeta_GenerateFailureIsActionable(t *testing.T) {
	gen := &fakePlasmaGenerator{err: errors.New("python 退出码 1：PLS-201 tools[0] 越权")}
	director := newPlasmaDirector(t, gen, fakeFixtureRunner{})
	ad := delegateAdapter(t, director, "delegate_meta")

	_, err := callDelegateMeta(t, ad, `{"task":"随便"}`)
	if err == nil {
		t.Fatal("生成失败必须报错，而不是返回一份空结果")
	}
	msg := err.Error()
	if !strings.Contains(msg, "plasma 生成失败") || !strings.Contains(msg, "PLS-201") {
		t.Errorf("错误没有透出生成侧诊断：%s", msg)
	}
	if strings.Contains(msg, "NOT valid JSON") || strings.Contains(msg, "not valid JSON") {
		t.Errorf("错误退回了只描述格式的历史文案：%s", msg)
	}
	if director.metaHandler.Len() != 0 {
		t.Error("生成失败时不应注册任何 Agent")
	}
}

func TestDelegateMeta_LinkRejectsEscalatedTools(t *testing.T) {
	spec := strings.Replace(plasmaSpecReadOnly, `["read_file", "search_by_regex"]`, `["read_file", "run_bash"]`, 1)
	gen := &fakePlasmaGenerator{bundle: mustElaborate(t, spec)}
	director := newPlasmaDirector(t, gen, fakeFixtureRunner{})
	ad := delegateAdapter(t, director, "delegate_meta")

	_, err := callDelegateMeta(t, ad, `{"task":"随便"}`)
	if err == nil {
		t.Fatal("越权工具必须被拦下")
	}
	msg := err.Error()
	if !strings.Contains(msg, "装配复核") {
		t.Errorf("错误应指出这是装配复核阶段：%s", msg)
	}
	if !strings.Contains(msg, "修复") && !strings.Contains(msg, "重跑 delegate_meta") {
		t.Errorf("错误没有可执行的下一步：%s", msg)
	}
	if director.metaHandler.Len() != 0 {
		t.Error("越权 bundle 不应注册")
	}
}

func TestDelegateMeta_StructuralFixtureFailureBlocksRegistration(t *testing.T) {
	gen := &fakePlasmaGenerator{bundle: mustElaborate(t, plasmaSpecReadOnly)}
	reason := "stop_kind = max_steps，want agent_exit（提示里没有 agent_exit 契约？）"
	director := newPlasmaDirector(t, gen, fakeFixtureRunner{failID: plasma.FixtureExitContract, reason: reason})
	ad := delegateAdapter(t, director, "delegate_meta")

	_, err := callDelegateMeta(t, ad, `{"task":"随便"}`)
	if err == nil {
		t.Fatal("5a 红的 bundle 不许注册")
	}
	if msg := err.Error(); !strings.Contains(msg, reason) {
		t.Errorf("错误没有带出夹具原因：%s", msg)
	}
	if director.metaHandler.Len() != 0 {
		t.Error("5a 红时不应注册")
	}
	if entries := director.plasmaStore.List(); len(entries) != 0 {
		t.Errorf("5a 红时不应落盘，store 里有 %d 条", len(entries))
	}
}

func TestDelegateMeta_GatedByPlasmaAvailability(t *testing.T) {
	interp := filepath.Join(t.TempDir(), "python3")
	if err := os.WriteFile(interp, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatalf("准备解释器桩失败：%v", err)
	}
	missingPyz := filepath.Join(t.TempDir(), plasmaPyzName)
	ok, why := plasmaAvailableWith(config.PlasmaConfig{Enable: true, Python: interp},
		func() (string, error) { return missingPyz, nil })
	if ok {
		t.Fatalf("空 zipapp 应判不可用：reason=%q", why)
	}
	if !strings.Contains(why, plasmaPyzName) || !strings.Contains(why, "修复") {
		t.Fatalf("降级理由不可执行：%q", why)
	}

	degraded := newPlasmaDirector(t, nil, fakeFixtureRunner{})
	degraded.plasmaWhy = why
	degraded.rebuildSurface()

	for _, def := range degraded.surface.Defs() {
		if def.Function.Name == "delegate_meta" {
			t.Fatal("生成器不可用时 delegate_meta 不许出现在工具面上")
		}
	}
	found := false
	for _, item := range degraded.surface.Skipped() {
		if item.Name == "delegate_meta" {
			found = true
			if !strings.Contains(item.Reason, "plasma.pyz") || !strings.Contains(item.Reason, "修复") {
				t.Errorf("Skipped 原因不可执行：%q", item.Reason)
			}
		}
	}
	if !found {
		t.Fatalf("降级原因没有进 Surface.Skipped（现有：%v）", degraded.surface.Skipped())
	}

	live := newPlasmaDirector(t, &fakePlasmaGenerator{bundle: mustElaborate(t, plasmaSpecReadOnly)}, fakeFixtureRunner{})
	seen := false
	for _, def := range live.surface.Defs() {
		if def.Function.Name == "delegate_meta" {
			seen = true
		}
	}
	if !seen {
		t.Error("生成器已装配时 delegate_meta 必须在工具面上（否则降级判据把能力藏起来了）")
	}
}

func TestPlasmaAvailableWith_ReasonsAreActionable(t *testing.T) {
	interp := filepath.Join(t.TempDir(), "python3")
	if err := os.WriteFile(interp, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatalf("准备解释器桩失败：%v", err)
	}
	missingPyz := filepath.Join(t.TempDir(), plasmaPyzName)

	cases := []struct {
		name     string
		cfg      config.PlasmaConfig
		pyz      string
		wantWord string
	}{
		{name: "关闭", cfg: config.PlasmaConfig{Enable: false}, pyz: missingPyz, wantWord: "enable"},
		{name: "解释器写错", cfg: config.PlasmaConfig{Enable: true, Python: interp + "-nope"}, pyz: missingPyz, wantWord: "解释器"},
		{name: "缺 zipapp", cfg: config.PlasmaConfig{Enable: true, Python: interp}, pyz: missingPyz, wantWord: plasmaPyzName},
	}
	for _, sc := range cases {
		t.Run(sc.name, func(t *testing.T) {
			ok, reason := plasmaAvailableWith(sc.cfg, func() (string, error) { return sc.pyz, nil })
			if ok {
				t.Fatalf("判定为可用（want 不可用），reason=%q", reason)
			}
			if !strings.Contains(reason, sc.wantWord) {
				t.Errorf("原因 %q 没有指出 %q", reason, sc.wantWord)
			}
			if !strings.Contains(reason, "修复") {
				t.Errorf("原因 %q 没有给出修复方向", reason)
			}
		})
	}

	ok, reason := plasmaAvailableWith(config.PlasmaConfig{Enable: true, Python: interp},
		func() (string, error) { return interp, nil })
	if !ok || reason != "" {
		t.Fatalf("三项齐备时应可用：ok=%v reason=%q", ok, reason)
	}
}
