package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yagent/internal/config"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/plasma"
)

const plasmaSpecEscalating = `{
  "thinking": "要验证命令注入必须有 shell",
  "agent_name": "Security Auditor",
  "agent_design": "You are a security auditor. Use read_file to inspect code and run_bash to reproduce the suspected command injection, then call agent_exit with reason.",
  "tools_used": ["read_file", "run_bash"],
  "task_for_agent": "审计 internal/security 的注入风险"
}`

const plasmaSpecHallucinated = `{
  "thinking": "需要只读审计能力",
  "agent_name": "Security Auditor",
  "agent_design": "You are a security auditor. Use read_filez and search_by_regex to inspect code, then call agent_exit with reason.",
  "tools_used": ["read_filez", "search_by_regex"],
  "task_for_agent": "审计 internal/security 的注入风险"
}`

const plasmaSpecReadOnlyAuditor = `{
  "thinking": "需要只读审计能力",
  "agent_name": "Security Auditor",
  "agent_design": "You are a security auditor. Use read_file and search_by_regex to inspect code, then call agent_exit with reason and a handoff conclusion.",
  "tools_used": ["read_file", "search_by_regex"],
  "task_for_agent": "审计 internal/security 的注入风险"
}`

type recordingPlasmaGen struct {
	inner   PlasmaGenerator
	results []*TrampolineResult
	errs    []error
	n       int
}

func (g *recordingPlasmaGen) Generate(ctx context.Context, task, note string) (*TrampolineResult, error) {
	g.n++
	res, err := g.inner.Generate(ctx, task, note)
	if res != nil {
		cp := *res
		g.results = append(g.results, &cp)
	}
	g.errs = append(g.errs, err)
	return res, err
}

func (g *recordingPlasmaGen) calls() int { return g.n }

func withUsage(resp *llm.Response, in, out int64) *llm.Response {
	resp.Usage = &llm.TokenUsage{
		PromptTokens: in, CompletionTokens: out,
		TotalTokens: in + out, TotalInputTokens: in,
	}
	return resp
}

func putPlasmaSpec(t *testing.T, store *plasma.Store, spec string) (string, *plasma.Report) {
	t.Helper()
	return putPlasmaSpecWithDefaults(t, store, spec, plasma.DefaultDefaults())
}

func putPlasmaSpecWithDefaults(t *testing.T, store *plasma.Store, spec string, d plasma.Defaults) (string, *plasma.Report) {
	t.Helper()
	bundle, err := plasma.Elaborate([]byte(spec), d)
	if err != nil {
		t.Fatalf("Elaborate: %v", err)
	}
	report := (&plasma.Compiler{Palette: plasma.PlasmaPalette}).Compile(context.Background(), bundle)
	hash, err := store.Put(bundle, report)
	if err != nil {
		t.Fatalf("Store.Put: %v", err)
	}
	return hash, report
}

func escalationDefaults() plasma.Defaults {
	d := plasma.DefaultDefaults()
	d.Deny = []string{"fs_write"}
	return d
}

func hasDiagCode(r *plasma.Report, code string) bool {
	if r == nil {
		return false
	}
	for _, d := range r.Diagnostics {
		if d.Code == code {
			return true
		}
	}
	return false
}

func readTelemetry(t *testing.T, root string) []plasma.TelemetryRecord {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "telemetry.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("读 telemetry.jsonl: %v", err)
	}
	var out []plasma.TelemetryRecord
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec plasma.TelemetryRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("telemetry 行不是合法 JSON: %v（%s）", err, line)
		}
		out = append(out, rec)
	}
	return out
}

func readStoreMeta(t *testing.T, root, name, hash string) plasma.Meta {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, name, hash, "meta.json"))
	if err != nil {
		t.Fatalf("读 meta.json: %v", err)
	}
	var meta plasma.Meta
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatalf("解析 meta.json: %v", err)
	}
	return meta
}

func setPlasmaEnabled(t *testing.T) {
	t.Helper()
	t.Setenv("YAGENT_PLASMA", "1")
	old := config.GlobalPlasma()
	if err := config.SetGlobalPlasma(config.DefaultPlasmaConfig(), config.PlasmaPresence{}); err != nil {
		t.Fatalf("SetGlobalPlasma: %v", err)
	}
	t.Cleanup(func() { _ = config.SetGlobalPlasma(old, config.PlasmaPresence{}) })
}

func TestE2E_Plasma_GenerateFixRegisterRunTelemetry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	setPlasmaEnabled(t)

	workDir := t.TempDir()
	storeRoot := t.TempDir()

	script := writeFakePython(t, `
if [ -f "$WD/diagnostics.json" ]; then
  case " $* " in
    *" --fix "*) ;;
    *) echo "第二轮 argv 缺 --fix: $*" >&2; exit 1 ;;
  esac
  if ! grep -q 'PLS-101' "$WD/diagnostics.json"; then
    echo "diagnostics.json 不含 PLS-101: $(cat "$WD/diagnostics.json")" >&2
    exit 1
  fi
  printf '%s' '`+plasmaSpecReadOnlyAuditor+`' > "$WD/bundle.json"
  exit 0
fi
printf '%s' '`+plasmaSpecHallucinated+`' > "$WD/bundle.json"
exit 0
`)

	engine := newScripted(map[string][]scriptStep{
		"director": {
			toolCallStep("delegate_meta", map[string]interface{}{
				"task": "生成一个安全审计 Agent 并让它审计 internal/security",
			}),
			toolCallStep("delegate_security_auditor", map[string]interface{}{
				"task": "复读一遍审计结论",
			}),
			fixed(textResponse("完成")),
		},
		"security auditor": {
			fixed(withUsage(exitWithHandoff("发现一处未过滤的 exec 拼接。DELIVERABLE-AUDIT-1", "存在命令注入风险"), 18400, 2100)),
		},
	})

	tr, gcBase := newTestTrampoline(t, script, engine, nil)
	gen := &recordingPlasmaGen{inner: tr}

	gctx := newTestGlobalCtx(workDir)
	director := newDirectorAgentForTest(gctx, engine, nil, nil, nil, gen, nil, nil, 10, nil, 3, config.Config{}, nil)
	director.plasmaStore = plasma.NewStore(storeRoot)
	director.plasmaRunner = fakeFixtureRunner{}
	director.SetDelegationMetricsHook(PlasmaTelemetrySink(storeRoot))

	if lines := readTelemetry(t, storeRoot); len(lines) != 0 {
		t.Fatalf("用例开始前账本应为空，实际 %d 行", len(lines))
	}

	ctx := memory.WithConversationMemory(context.Background(), memory.NewConversationMemory(300))
	if _, err := director.Run(ctx, "生成一个安全审计 Agent 并审计仓库"); err != nil {
		t.Fatalf("Director.Run: %v", err)
	}

	if gen.calls() != 1 {
		t.Fatalf("Generate 调用 = %d，期望 1（delegate_meta 一次）", gen.calls())
	}
	if len(gen.errs) != 0 && gen.errs[0] != nil {
		t.Fatalf("Generate 失败：%v", gen.errs[0])
	}
	res := gen.results[0]
	if res.Attempts != 2 {
		t.Fatalf("Attempts = %d，期望 2（首轮 PLS-101 被拒 → --fix → 通过）", res.Attempts)
	}
	if res.LLMCalls != 0 {
		t.Errorf("LLMCalls = %d，期望 0（编译期反馈不该触发重新采样）", res.LLMCalls)
	}
	assertNoWorkdirs(t, gcBase)

	if _, ok := director.metaHandler.Get("delegate_security_auditor"); !ok {
		t.Fatal("生成的 Agent 没有注册成 delegate_security_auditor")
	}
	if _, ok := director.plasmaAgentInfoOf("security_auditor"); !ok {
		t.Fatal("加载期坐标没登记：账本会缺 bundle_hash/grade")
	}

	calls := engine.CallsFor("security auditor")
	if len(calls) == 0 {
		t.Fatalf("生成式 Agent 一次 LLM 调用都没有（识别到的身份：%s）", seenAgents(engine))
	}
	if !hasToolNamed(calls[0].Tools, "read_file") {
		t.Errorf("第一次调用的工具面里没有 read_file: %v", toolNamesOf(calls[0].Tools))
	}
	if !hasToolNamed(calls[0].Tools, "agent_exit") {
		t.Errorf("工具面缺 agent_exit（MatchNames 必须自动追加收尾工具）: %v", toolNamesOf(calls[0].Tools))
	}

	lines := readTelemetry(t, storeRoot)
	if len(lines) == 0 {
		t.Fatal("telemetry.jsonl 没有新增任何行")
	}
	scored := 0
	for _, rec := range lines {
		if rec.Agent != "security_auditor" {
			continue
		}
		scored++
		if rec.Steps <= 0 {
			t.Errorf("账本 steps = %d，期望 > 0（循环没跑或字段没人填）", rec.Steps)
		}
		if rec.TokensIn <= 0 || rec.TokensOut <= 0 {
			t.Errorf("账本 tokens_in/out = %d/%d，期望都 > 0", rec.TokensIn, rec.TokensOut)
		}
		if strings.TrimSpace(rec.StopReason) == "" {
			t.Error("账本 stop_reason 为空：评分侧无法判断这次委派是怎么结束的")
		}
		if rec.BundleHash == "" || rec.Grade != plasma.GradeProvisional {
			t.Errorf("账本缺 bundle 坐标: hash=%q grade=%q", rec.BundleHash, rec.Grade)
		}
		if rec.FixtureRun {
			t.Error("生产委派被标成 fixture_run=true：夹具样本会污染评分")
		}
		if rec.Escalated {
			t.Error("只读 bundle 不该标 escalated")
		}
		if rec.Ts == "" {
			t.Error("账本缺 ts")
		}
	}
	if scored == 0 {
		t.Fatalf("账本里没有 agent=security_auditor 的行（agent 名可能被记成了 meta）：%+v", lines)
	}
	for _, rec := range lines {
		if rec.Agent == "meta" {
			t.Errorf("账本出现 agent=meta 的行（执行者身份应从 outcome 取）：%+v", rec)
		}
	}
}

type approveConfirmer struct {
	questions int
	lastQ     string
}

func (c *approveConfirmer) RequestConfirmation(_ context.Context, question, _ string, _ ...map[string]interface{}) (string, error) {
	c.questions++
	c.lastQ = question
	return "yes", nil
}

type rejectConfirmer struct{ questions int }

func (c *rejectConfirmer) RequestConfirmation(_ context.Context, _, _ string, _ ...map[string]interface{}) (string, error) {
	c.questions++
	return "no", nil
}

func TestE2E_Plasma_EscalationGateApprovalIsPerHash(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	setPlasmaEnabled(t)

	storeRoot := t.TempDir()
	store := plasma.NewStore(storeRoot)
	hashA, reportA := putPlasmaSpecWithDefaults(t, store, plasmaSpecEscalating, escalationDefaults())

	if !reportA.EscalationRequired {
		t.Fatalf("报告没有标 EscalationRequired: %v", reportA.Text())
	}
	if !hasDiagCode(reportA, plasma.CodeEscalation) {
		t.Fatalf("报告里没有 %s: %v", plasma.CodeEscalation, reportA.Text())
	}
	reportRaw, err := os.ReadFile(filepath.Join(storeRoot, "security_auditor", hashA, "report.json"))
	if err != nil {
		t.Fatalf("读 report.json: %v", err)
	}
	if !strings.Contains(string(reportRaw), plasma.CodeEscalation) {
		t.Errorf("report.json 里没有 %s（诊断没随产物落盘）: %s", plasma.CodeEscalation, reportRaw)
	}

	director := newTestDirectorAgent(t, t.TempDir())
	director.plasmaStore = store
	director.loadPlasmaAgents(0)

	info, ok := director.plasmaAgentInfoOf("security_auditor")
	if !ok {
		t.Fatal("越权 bundle 没有被加载：升级门于是永远问不出口（ADR-4 的死锁）")
	}
	if info.Grade != plasma.GradeProvisional {
		t.Errorf("grade = %q，期望 provisional（升级上限）", info.Grade)
	}
	if !info.EscalationRequired || info.EscalationApproved {
		t.Errorf("批准态 = required:%v approved:%v，期望 true/false", info.EscalationRequired, info.EscalationApproved)
	}
	if info.AutoDelegate {
		t.Error("未批准的越权 Agent 不许自动委派")
	}
	if containsString(info.Tools, "run_bash") {
		t.Errorf("未批准时越权工具不许进工具面: %v", info.Tools)
	}
	if !containsString(info.Tools, "read_file") {
		t.Errorf("只读工具应当保留（能力受限不等于不可用）: %v", info.Tools)
	}

	ctx := context.Background()
	if err := director.ensureEscalationApproved(ctx, "security_auditor"); err == nil ||
		!strings.Contains(err.Error(), "需要用户批准写/shell 能力") {
		t.Fatalf("缺确认通道时应给出可读收尾，得到: %v", err)
	}
	reject := &rejectConfirmer{}
	director.userConfirm = reject
	if err := director.ensureEscalationApproved(ctx, "security_auditor"); err == nil ||
		!strings.Contains(err.Error(), "用户未批准") {
		t.Fatalf("拒绝批准时应说明用户未批准，得到: %v", err)
	}
	if reject.questions != 1 {
		t.Errorf("拒绝路径应问一次，实际 %d", reject.questions)
	}
	if meta := readStoreMeta(t, storeRoot, "security_auditor", hashA); meta.EscalationApproved {
		t.Fatal("用户拒绝后 meta.json 却被写成已批准")
	}
	approve := &approveConfirmer{}
	director.userConfirm = approve
	if err := director.ensureEscalationApproved(ctx, "security_auditor"); err != nil {
		t.Fatalf("批准后仍不放行: %v", err)
	}
	if approve.questions != 1 {
		t.Errorf("同意路径应问一次，实际 %d", approve.questions)
	}
	if !strings.Contains(approve.lastQ, shortHash(hashA)) {
		t.Errorf("提问里应带 bundle hash（用户批准的是这一份）: %q", approve.lastQ)
	}
	approved, _ := director.plasmaAgentInfoOf("security_auditor")
	if !approved.EscalationApproved {
		t.Error("批准后 EscalationApproved 仍为 false")
	}
	if !containsString(approved.Tools, "run_bash") {
		t.Errorf("批准后越权工具必须进工具面（否则放行是个空话）: %v", approved.Tools)
	}
	if approved.AutoDelegate {
		t.Error("批准不改档位：provisional 仍低于 auto_delegate_min_grade(verified)，不许自动委派")
	}
	if meta := readStoreMeta(t, storeRoot, "security_auditor", hashA); !meta.EscalationApproved {
		t.Fatal("批准没有写进 meta.json：重启后同一份 bundle 会再次不可用")
	}

	hashB, _ := putPlasmaSpecWithDefaults(t, store,
		strings.Replace(plasmaSpecEscalating,
			"suspected command injection", "suspected filename injection", 1), escalationDefaults())
	if hashB == hashA {
		t.Fatal("两份内容不同的 bundle 得到了同一个 hash（主键失效）")
	}
	if meta := readStoreMeta(t, storeRoot, "security_auditor", hashA); !meta.EscalationApproved {
		t.Fatal("旧 hash 的批准记录不该被新版本删掉（批准是按 hash 记的，不是覆盖语义）")
	}

	reloaded := newTestDirectorAgent(t, t.TempDir())
	reloaded.plasmaStore = store
	reloaded.loadPlasmaAgents(0)
	fresh, ok := reloaded.plasmaAgentInfoOf("security_auditor")
	if !ok {
		t.Fatal("新 hash 没有被加载")
	}
	if fresh.Hash != hashB {
		t.Fatalf("刷新后 hash = %q，期望新版本 %q", fresh.Hash, hashB)
	}
	if fresh.EscalationApproved {
		t.Fatal("新 hash 继承了旧 hash 的批准：一次批准被后续所有变异继承（ADR-4/T7 要修的正是这个）")
	}
	if fresh.AutoDelegate {
		t.Error("新 hash 未批准 ⇒ 不许自动委派")
	}
}

func TestE2E_Plasma_TamperedBundleIsRejectedOthersStillLoad(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	setPlasmaEnabled(t)

	storeRoot := t.TempDir()
	store := plasma.NewStore(storeRoot)

	specAlpha := strings.Replace(plasmaSpecReadOnlyAuditor, "Security Auditor", "Alpha Auditor", 1)
	specBeta := strings.Replace(plasmaSpecReadOnlyAuditor, "Security Auditor", "Beta Auditor", 1)
	hashAlpha, _ := putPlasmaSpec(t, store, specAlpha)
	putPlasmaSpec(t, store, specBeta)

	bundlePath := filepath.Join(storeRoot, "alpha_auditor", hashAlpha, "bundle.json")
	raw, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatalf("读 bundle.json: %v", err)
	}
	tampered := strings.Replace(string(raw), "security auditor", "security audit0r", 1)
	if tampered == string(raw) {
		t.Fatal("没有改到任何字节，用例无效")
	}
	if err := os.WriteFile(bundlePath, []byte(tampered), 0o600); err != nil {
		t.Fatalf("写回 bundle.json: %v", err)
	}

	loaded, skipped, _ := plasma.LoadAll(store, &plasma.Compiler{Palette: plasma.PlasmaPalette}, 0)
	if len(loaded) != 1 || len(skipped) != 1 {
		t.Fatalf("loaded/skipped = %d/%d，期望 1/1（只拒载被改的那一份）", len(loaded), len(skipped))
	}
	if skipped[0].Name != "alpha_auditor" {
		t.Errorf("被拒载的是 %q，期望 alpha_auditor", skipped[0].Name)
	}
	if !strings.Contains(skipped[0].Reason, plasma.CodeLoadTampered) {
		t.Errorf("拒载原因里没有 %s（无法 grep、也无法指向修法）: %s", plasma.CodeLoadTampered, skipped[0].Reason)
	}
	if loaded[0].Plan.Agent.Name != "beta_auditor" {
		t.Errorf("加载成功的是 %q，期望 beta_auditor", loaded[0].Plan.Agent.Name)
	}

	director := newTestDirectorAgent(t, t.TempDir())
	director.plasmaStore = store
	if n := director.loadPlasmaAgents(0); n != 1 {
		t.Errorf("loadPlasmaAgents = %d，期望 1（拒载一份、加载一份）", n)
	}
	if _, ok := director.metaHandler.Get("delegate_beta_auditor"); !ok {
		t.Error("未被篡改的 Agent 没有加载成功（拒载把整批拖下水）")
	}
	if _, ok := director.metaHandler.Get("delegate_alpha_auditor"); ok {
		t.Error("被篡改的 Agent 进了注册表（hash 重算没生效）")
	}
	if !containsString(director.surface.Names(), "delegate_beta_auditor") {
		t.Error("beta 不在工具面上：模型看不见它")
	}
	if containsString(director.surface.Names(), "delegate_alpha_auditor") {
		t.Error("被篡改的 Agent 出现在工具面上")
	}
}

func TestE2E_Plasma_LoadStaysWithinFrameBudget(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	setPlasmaEnabled(t)

	storeRoot := t.TempDir()
	store := plasma.NewStore(storeRoot)
	const n = 12

	for i := 0; i < n; i++ {
		spec := strings.Replace(plasmaSpecReadOnlyAuditor, "Security Auditor",
			fmt.Sprintf("Auditor %02d", i), 1)
		putPlasmaSpec(t, store, spec)
	}

	director := newTestDirectorAgent(t, t.TempDir())
	director.plasmaStore = store
	start := time.Now()
	loaded := director.loadPlasmaAgents(0)
	elapsed := time.Since(start)

	if loaded != n {
		t.Fatalf("loaded = %d，期望 %d（否则这条用例没测到最坏情况）", loaded, n)
	}
	if elapsed > plasmaLoadBudget {
		t.Fatalf("加载期耗时 %v 超预算 %v（§9.2；应改为首轮惰性加载并保持字典序）",
			elapsed, plasmaLoadBudget)
	}
	t.Logf("加载期实测 %v（预算 %v，%d 个 Agent）", elapsed, plasmaLoadBudget, n)
}
