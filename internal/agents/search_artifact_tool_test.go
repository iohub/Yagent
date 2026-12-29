package agents

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"yagent/internal/agents/director"
	"yagent/internal/artifact"
	"yagent/internal/config"
	"yagent/internal/toolspec"
)

// 本文件守 search_artifact（Phase 2）：字面量/大小写/中文匹配、context_lines 的
// 0/2/夹到 5、相邻命中上下文去重、200 命中上限、id 限定 vs 全 project 扫描、
// 无命中文案、错误文本、与 read_artifact 的坐标对齐、[artifact] search_max_tokens
// 的 token 预算截断，以及 schema 注册与六个 Agent 面的可见性。

// searchArtifactEnv 建一份隔离 artifact root（t.Setenv 只设一次，供多份 artifact 共享）
// 并返回保存函数。与 saveTestArtifact 的区别：后者的每次调用都会换新 root。
func searchArtifactEnv(t *testing.T) func(fullText string) string {
	t.Helper()
	t.Setenv("YAGENT_ARTIFACT_ROOT", t.TempDir())
	pid := director.ComputeProjectID(currentProjectPath())
	save := func(fullText string) string {
		ref, err := artifact.DefaultStore().Save(pid, "coding", "search test", "", fullText)
		if err != nil {
			t.Fatalf("artifact Save failed: %v", err)
		}
		return ref.ID
	}
	return save
}

// callSearchArtifact 直接调用 handler（同包，绕过 Adapter.Call 的 JSON 层）。
func callSearchArtifact(t *testing.T, params map[string]interface{}) string {
	t.Helper()
	out, err := executeSearchArtifact(context.Background(), params)
	if err != nil {
		t.Fatalf("executeSearchArtifact returned error: %v", err)
	}
	s, ok := out.(string)
	if !ok {
		t.Fatalf("executeSearchArtifact returned %T, want string", out)
	}
	return s
}

// withSearchMaxTokens 临时设置 [artifact] search_max_tokens（0 = 关闭搜索预算），
// 测试结束原样恢复两个键。presence 两个键都置真：显式 0 不能被默认值覆盖。
func withSearchMaxTokens(t *testing.T, tokens int) {
	t.Helper()
	prev := config.GlobalArtifact()
	t.Cleanup(func() {
		config.SetGlobalArtifact(prev, config.ArtifactPresence{Section: true, ReadMaxTokens: true, SearchMaxTokens: true})
	})
	cfg := prev
	cfg.SearchMaxTokens = tokens
	config.SetGlobalArtifact(cfg, config.ArtifactPresence{Section: true, ReadMaxTokens: true, SearchMaxTokens: true})
}

// searchFixtureLines 生成 n 行 "line i"，并把第 needleLine（1-based）行替换成 needle。
func searchFixtureLines(n, needleLine int, needle string) string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d", i+1)
	}
	if needleLine >= 1 && needleLine <= n {
		lines[needleLine-1] = needle
	}
	return strings.Join(lines, "\n")
}

// TestSearchArtifactLiteralCaseInsensitiveAndChinese 字面量匹配：ASCII 大小写不敏感、
// 中文（非 ASCII）能命中、不是正则。
func TestSearchArtifactLiteralCaseInsensitiveAndChinese(t *testing.T) {
	save := searchArtifactEnv(t)
	id := save("Alpha Beta\n第二行 中文关键词 here\ngamma alpha")

	out := callSearchArtifact(t, map[string]interface{}{"query": "alpha"})
	wantHeader := fmt.Sprintf("artifact %s | matches: 2 | showing 1-2", id)
	if !strings.Contains(out, wantHeader) {
		t.Errorf("header mismatch, want %q in:\n%s", wantHeader, out)
	}
	if !strings.Contains(out, "> L1: Alpha Beta") {
		t.Errorf("L1 (case-insensitive) match missing:\n%s", out)
	}
	if !strings.Contains(out, "> L3: gamma alpha") {
		t.Errorf("L3 match missing:\n%s", out)
	}
	if !strings.Contains(out, "  L2: 第二行 中文关键词 here") {
		t.Errorf("context line L2 missing:\n%s", out)
	}
	footer := fmt.Sprintf("继续: read_artifact(id=%q, start_line=1)", id)
	if !strings.Contains(out, footer) {
		t.Errorf("read_artifact continuation hint missing, want %q in:\n%s", footer, out)
	}

	// 中文（多字节）字面量。
	out = callSearchArtifact(t, map[string]interface{}{"query": "中文关键词"})
	if !strings.Contains(out, "> L2: 第二行 中文关键词 here") || !strings.Contains(out, "matches: 1") {
		t.Errorf("Chinese literal match missing:\n%s", out)
	}

	// 字面量而不是正则：a.*a 在正文里没有字面出现 → no matches。
	out = callSearchArtifact(t, map[string]interface{}{"query": "a.*a"})
	if !strings.Contains(out, "no matches") {
		t.Errorf("query must be literal (not a regex), got:\n%s", out)
	}
}

// TestSearchArtifactContextLines context_lines 的 0 / 默认 2 / 超上限夹到 5 / 负值按 0，
// 以及 JSON 形态（float64）的入参。
func TestSearchArtifactContextLines(t *testing.T) {
	save := searchArtifactEnv(t)
	save(searchFixtureLines(20, 10, "the NEEDLE is here"))

	// 0：只有命中行，不带任何上下文。
	out := callSearchArtifact(t, map[string]interface{}{"query": "needle", "context_lines": 0})
	if !strings.Contains(out, "> L10: the NEEDLE is here") {
		t.Errorf("hit line missing:\n%s", out)
	}
	for _, absent := range []string{"L9:", "L11:"} {
		if strings.Contains(out, absent) {
			t.Errorf("context_lines=0 must not show %s:\n%s", absent, out)
		}
	}

	// 省略：默认 2 —— 前后各 2 行。
	out = callSearchArtifact(t, map[string]interface{}{"query": "needle"})
	for _, want := range []string{"  L8: line 8", "  L9: line 9", "> L10: the NEEDLE is here", "  L11: line 11", "  L12: line 12"} {
		if !strings.Contains(out, want) {
			t.Errorf("default context=2 missing %q:\n%s", want, out)
		}
	}
	for _, absent := range []string{"L7:", "L13:"} {
		if strings.Contains(out, absent) {
			t.Errorf("default context=2 leaked %s:\n%s", absent, out)
		}
	}

	// 超过上限：99 夹到 5。
	out = callSearchArtifact(t, map[string]interface{}{"query": "needle", "context_lines": 99})
	for _, want := range []string{"  L5: line 5", "  L15: line 15"} {
		if !strings.Contains(out, want) {
			t.Errorf("clamped context=5 missing %q:\n%s", want, out)
		}
	}
	for _, absent := range []string{"L4:", "L16:"} {
		if strings.Contains(out, absent) {
			t.Errorf("context=99 must clamp to 5, leaked %s:\n%s", absent, out)
		}
	}

	// 负值按 0。
	out = callSearchArtifact(t, map[string]interface{}{"query": "needle", "context_lines": -3})
	for _, absent := range []string{"L9:", "L11:"} {
		if strings.Contains(out, absent) {
			t.Errorf("negative context_lines must be treated as 0, leaked %s:\n%s", absent, out)
		}
	}

	// JSON 反序列化的 float64 形态也要走通（1 行上下文）。
	out = callSearchArtifact(t, map[string]interface{}{"query": "needle", "context_lines": float64(1)})
	for _, want := range []string{"  L9: line 9", "  L11: line 11"} {
		if !strings.Contains(out, want) {
			t.Errorf("float64 context_lines=1 missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "L8:") {
		t.Errorf("float64 context_lines=1 leaked L8:\n%s", out)
	}
}

// TestSearchArtifactContextDedup 相邻命中的上下文窗口重叠时，同一行只输出一次。
func TestSearchArtifactContextDedup(t *testing.T) {
	save := searchArtifactEnv(t)
	lines := make([]string, 10)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d", i+1)
	}
	lines[3] = "match at 4"
	lines[5] = "match at 6"
	save(strings.Join(lines, "\n"))

	out := callSearchArtifact(t, map[string]interface{}{"query": "match at", "context_lines": 2})
	// 两个命中窗口重叠在 L5（L4 的后文 / L6 的前文）：必须去重成一行。
	for _, ln := range []string{"L2:", "L3:", "L4:", "L5:", "L6:", "L7:", "L8:"} {
		if got := strings.Count(out, ln); got != 1 {
			t.Errorf("%s appears %d times, want exactly 1 (dedupe):\n%s", ln, got, out)
		}
	}
	if !strings.Contains(out, "> L4: match at 4") || !strings.Contains(out, "> L6: match at 6") {
		t.Errorf("both hits must be marked as matches:\n%s", out)
	}
	if !strings.Contains(out, "  L5: line 5") {
		t.Errorf("shared context L5 must be rendered as context:\n%s", out)
	}
	if !strings.Contains(out, "matches: 2 | showing 1-2") {
		t.Errorf("header should claim 2 matches:\n%s", out)
	}
}

// TestSearchArtifactMatchCap 命中上限 200：达到上限即停并给可操作的截断提示。
func TestSearchArtifactMatchCap(t *testing.T) {
	save := searchArtifactEnv(t)
	withSearchMaxTokens(t, 0) // 关闭 token 预算，专测 200 命中上限

	lines := make([]string, 250)
	for i := range lines {
		lines[i] = fmt.Sprintf("hit %d", i+1)
	}
	save(strings.Join(lines, "\n"))

	out := callSearchArtifact(t, map[string]interface{}{"query": "hit", "context_lines": 0})
	if got := strings.Count(out, "> L"); got != 200 {
		t.Errorf("matched lines = %d, want 200 (cap):\n%s", got, out)
	}
	if !strings.Contains(out, "[more matches not shown") {
		t.Errorf("cap truncation hint missing:\n%s", out)
	}
	if !strings.Contains(out, "narrow query or pass id=") {
		t.Errorf("cap hint must tell the model how to narrow:\n%s", out)
	}
}

// TestSearchArtifactMatchCapExactNoHint 恰好 200 个命中（没有更多）时不误报截断提示。
func TestSearchArtifactMatchCapExactNoHint(t *testing.T) {
	save := searchArtifactEnv(t)
	withSearchMaxTokens(t, 0)

	lines := make([]string, 200)
	for i := range lines {
		lines[i] = fmt.Sprintf("hit %d", i+1)
	}
	save(strings.Join(lines, "\n"))

	out := callSearchArtifact(t, map[string]interface{}{"query": "hit", "context_lines": 0})
	if got := strings.Count(out, "> L"); got != 200 {
		t.Errorf("matched lines = %d, want 200", got)
	}
	if strings.Contains(out, "more matches not shown") {
		t.Errorf("no more matches exist; must not claim truncation:\n%s", out)
	}
}

// TestSearchArtifactIDScopeAndMultiBlocks 全 project 扫描（每份一个块）vs id 限定；
// 每块块尾各给一条 read_artifact 接力提示。
func TestSearchArtifactIDScopeAndMultiBlocks(t *testing.T) {
	save := searchArtifactEnv(t)
	idA := save("alpha\nneedle in A\ngamma")
	idB := save("beta\nneedle in B")

	out := callSearchArtifact(t, map[string]interface{}{"query": "needle"})
	if !strings.Contains(out, "artifact "+idA+" |") || !strings.Contains(out, "artifact "+idB+" |") {
		t.Errorf("expected one block per artifact:\n%s", out)
	}
	if got := strings.Count(out, `继续: read_artifact(id="`); got != 2 {
		t.Errorf("continuation hints = %d, want 2 (one per block):\n%s", got, out)
	}

	// id 限定：只扫这一份。
	out = callSearchArtifact(t, map[string]interface{}{"query": "needle", "id": idA})
	if !strings.Contains(out, "artifact "+idA+" |") {
		t.Errorf("id-scoped search missing block for %s:\n%s", idA, out)
	}
	if strings.Contains(out, idB) {
		t.Errorf("id-scoped search must not touch other artifacts:\n%s", out)
	}

	// id 限定 + 无命中：报 no matches 且 searched 1 artifacts。
	out = callSearchArtifact(t, map[string]interface{}{"query": "not-there-at-all", "id": idA})
	if !strings.Contains(out, "no matches") || !strings.Contains(out, "searched 1 artifacts") {
		t.Errorf("id-scoped no-match text wrong:\n%s", out)
	}
}

// TestSearchArtifactNoMatches 无命中的可操作文案（含扫描规模）。
func TestSearchArtifactNoMatches(t *testing.T) {
	save := searchArtifactEnv(t)
	save("line one\nline two\nline three")

	out := callSearchArtifact(t, map[string]interface{}{"query": "zzz"})
	want := `no matches for "zzz" (searched 1 artifacts, 3 lines)`
	if !strings.Contains(out, want) {
		t.Errorf("no-match text = %q, want it to contain %q", out, want)
	}
}

// TestSearchArtifactNoMatchesEmptyProject 项目里一份 artifact 都没有：不报错，报 0/0。
func TestSearchArtifactNoMatchesEmptyProject(t *testing.T) {
	searchArtifactEnv(t)
	out := callSearchArtifact(t, map[string]interface{}{"query": "zzz"})
	want := `no matches for "zzz" (searched 0 artifacts, 0 lines)`
	if !strings.Contains(out, want) {
		t.Errorf("empty-project no-match text = %q, want it to contain %q", out, want)
	}
}

// TestSearchArtifactErrors 错误也以文本返回（模型可自纠）：query 空 / id 非法 / id 不存在。
func TestSearchArtifactErrors(t *testing.T) {
	save := searchArtifactEnv(t)
	id := save("hello world")

	for _, params := range []map[string]interface{}{
		{},
		{"query": ""},
		{"query": "   \t "},
	} {
		out := callSearchArtifact(t, params)
		if !strings.Contains(out, "query is required") {
			t.Errorf("params %v: got %q, want query-required text", params, out)
		}
	}

	out := callSearchArtifact(t, map[string]interface{}{"query": "hello", "id": "../etc/passwd"})
	if !strings.Contains(out, "invalid artifact id: ../etc/passwd") {
		t.Errorf("invalid id text missing:\n%s", out)
	}

	missing := "20260101-000000-deadbeef"
	out = callSearchArtifact(t, map[string]interface{}{"query": "hello", "id": missing})
	if !strings.Contains(out, "artifact not found: "+missing) {
		t.Errorf("not-found text missing:\n%s", out)
	}

	// 合法 id + 有命中则正常返回（证明上面的错误没有误伤正常路径）。
	out = callSearchArtifact(t, map[string]interface{}{"query": "hello", "id": id})
	if !strings.Contains(out, "> L1: hello world") {
		t.Errorf("valid id search failed:\n%s", out)
	}
}

// TestSearchArtifactCoordinatesAlignWithReadArtifact 坐标对齐：search 给出的行号
// 直接传给 read_artifact(start_line=...) 时，返回的第一行正文就是命中行。
func TestSearchArtifactCoordinatesAlignWithReadArtifact(t *testing.T) {
	withReadMaxTokens(t, 2000) // read_artifact 跑在 token 分页档（默认档）
	save := searchArtifactEnv(t)
	id := save(searchFixtureLines(30, 17, "the needle is here"))

	out := callSearchArtifact(t, map[string]interface{}{"query": "needle", "context_lines": 0})
	m := regexp.MustCompile(`(?m)^> L(\d+): the needle is here$`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no match line in search output:\n%s", out)
	}
	lineNo, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatalf("parse line number %q: %v", m[1], err)
	}
	if lineNo != 17 {
		t.Errorf("reported hit line = %d, want 17", lineNo)
	}

	page := callReadArtifact(t, map[string]interface{}{"id": id, "start_line": lineNo})
	lines := strings.Split(page, "\n")
	if len(lines) < 2 {
		t.Fatalf("read_artifact page has no body:\n%s", page)
	}
	// lines[0] 是头部展示行，lines[1] 是第一行正文（行号右对齐宽度 = len("30") = 2）。
	if got, want := lines[1], "17: the needle is here"; got != want {
		t.Errorf("first read_artifact body line = %q, want %q (search line number must match read_artifact coordinates)", got, want)
	}
}

// TestSearchArtifactTokenBudgetTruncates [artifact] search_max_tokens 的预算保护：
// 超预算截断并给出「缩小 query / 指定 id / 减小 context_lines」的指引；
// 显式 0 = 关闭预算（只受 200 命中上限保护）。
func TestSearchArtifactTokenBudgetTruncates(t *testing.T) {
	save := searchArtifactEnv(t)
	lines := make([]string, 80)
	for i := range lines {
		lines[i] = fmt.Sprintf("needle occurrence %d with some payload text to make lines longer", i+1)
	}
	save(strings.Join(lines, "\n"))

	withSearchMaxTokens(t, 120)
	out := callSearchArtifact(t, map[string]interface{}{"query": "needle"})
	if !strings.Contains(out, "[truncated:") {
		t.Errorf("budget truncation marker missing:\n%s", out)
	}
	if !strings.Contains(out, "search_max_tokens") {
		t.Errorf("truncation must name the search_max_tokens budget:\n%s", out)
	}
	for _, hint := range []string{"narrow query", "pass id=", "lower context_lines"} {
		if !strings.Contains(out, hint) {
			t.Errorf("truncation hint missing %q:\n%s", hint, out)
		}
	}
	if got := strings.Count(out, "> L"); got >= 80 {
		t.Errorf("matched lines = %d, want fewer than 80 (budget must truncate)", got)
	}
	if runes := len([]rune(out)); runes > 4000 {
		t.Errorf("truncated output too large: %d runes", runes)
	}

	// 显式 0：关闭预算 → 不截断、80 条命中全出。
	withSearchMaxTokens(t, 0)
	out = callSearchArtifact(t, map[string]interface{}{"query": "needle"})
	if strings.Contains(out, "[truncated:") {
		t.Errorf("search_max_tokens=0 must disable the budget:\n%s", out)
	}
	if got := strings.Count(out, "> L"); got != 80 {
		t.Errorf("budget-disabled matched lines = %d, want 80", got)
	}
}

// TestSearchArtifactSchemaRegistered schemas.json 是 schema 的单一事实来源：
// search_artifact 的 description/parameters 必须在那里登记（query 必填，三个参数齐全）。
func TestSearchArtifactSchemaRegistered(t *testing.T) {
	sc, ok := toolspec.GetSchema("search_artifact")
	if !ok {
		t.Fatal("schemas.json 里没有 search_artifact")
	}
	for _, name := range []string{"query", "id", "context_lines"} {
		if !sc.HasProperty(name) {
			t.Errorf("search_artifact 参数表缺 %s", name)
		}
	}
	if req := sc.Required(); len(req) != 1 || req[0] != "query" {
		t.Errorf("search_artifact required = %v, want [query]", req)
	}
	props, ok := sc.Parameters["properties"].(map[string]interface{})
	if !ok {
		t.Fatalf("search_artifact parameters.properties 形态不对: %T", sc.Parameters["properties"])
	}
	wantTypes := map[string]string{"query": "string", "id": "string", "context_lines": "integer"}
	for name, want := range wantTypes {
		prop, ok := props[name].(map[string]interface{})
		if !ok {
			t.Fatalf("%s 不是对象: %T", name, props[name])
		}
		if got, _ := prop["type"].(string); got != want {
			t.Errorf("%s.type = %q, want %q", name, got, want)
		}
	}
	if strings.TrimSpace(sc.Description) == "" {
		t.Error("search_artifact description 为空")
	}
	// 第 51 个工具：description 保持短小（别把常驻 prompt 撑爆）。
	if len(sc.Description) > 600 {
		t.Errorf("search_artifact description 太长（%d chars）：工具描述会进 prompt，请精简", len(sc.Description))
	}
}

// TestSearchArtifactAvailableOnEveryAgentSurface 六个内建 Agent 面的判据都是
// d.HasBoard()（与 read_artifact / read_note 同族）：有板即有、无板即无；
// 且 ResultBudgetExempt 声明在 Spec 上（自己用 search_max_tokens 守预算）。
func TestSearchArtifactAvailableOnEveryAgentSurface(t *testing.T) {
	profiles := toolspec.BuiltinProfiles()
	if len(profiles) < 6 {
		t.Fatalf("BuiltinProfiles() = %d, want the six built-in agents", len(profiles))
	}
	for _, p := range profiles {
		found := false
		for _, s := range toolspec.Match(p, p.ProbeDeps()) {
			if s.Name == "search_artifact" {
				found = true
				if s.Effect != toolspec.EffectContext {
					t.Errorf("profile %q: search_artifact Effect = %v, want EffectContext", p.Agent, s.Effect.Names())
				}
			}
		}
		if !found {
			t.Errorf("profile %q 的工具面缺 search_artifact", p.Agent)
		}
	}
	// 无便签板（BoardID 为空）时与 read_artifact 一样不可用。
	deps := toolspec.ProfileChat.ProbeDeps()
	deps.BoardID = ""
	for _, s := range toolspec.Match(toolspec.ProfileChat, deps) {
		if s.Name == "search_artifact" {
			t.Error("BoardID 为空时 search_artifact 不该出现在工具面上")
		}
	}
	if !toolspec.ResultBudgetExempt("search_artifact") {
		t.Error("search_artifact 必须声明 ResultBudgetExempt（预算由 search_max_tokens 自己守）")
	}
}
