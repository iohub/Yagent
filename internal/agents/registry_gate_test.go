package agents

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"yagent/internal/plasma"
	"yagent/internal/tools"
	"yagent/internal/toolspec"
)

//

func TestRegistryMatchesSchemas(t *testing.T) {
	if err := toolspec.SchemasError(); err != nil {
		t.Fatalf("schemas.json 解析失败：%v", err)
	}
	problems := toolspec.Validate()
	if len(problems) == 0 {
		return
	}
	t.Fatalf("注册表自检失败（%d 项）：\n%s", len(problems), strings.Join(problems, "\n"))
}

func TestBuiltinProfilesValidate(t *testing.T) {
	for _, p := range toolspec.BuiltinProfiles() {
		for _, problem := range toolspec.ValidateProfile(p) {
			t.Errorf("profile %q: %s", p.Agent, problem)
		}
	}
}

// go test ./internal/agents -run TestAgentSurfacesGolden -update
var goldenUpdate = flag.Bool("update", false, "rewrite the golden surface file")

func TestAgentSurfacesGolden(t *testing.T) {
	got := renderSurfaces()
	path := filepath.Join("testdata", "tool_surfaces.golden")

	if *goldenUpdate {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatalf("mkdir testdata: %v", err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatalf("write golden: %v", err)
		}
		t.Skipf("golden rewritten at %s", path)
	}

	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (%s): %v — 首次生成用 -update", path, err)
	}
	if string(want) != got {
		t.Errorf("工具面与 golden 基线不一致。确认这是 docs/tool-registry-design.md §9 签过字的变更后，用 -update 重写基线。\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func renderSurfaces() string {
	var b strings.Builder
	b.WriteString("# 各 Agent 的工具面（由 toolspec 画像解析得出，-update 重写）\n")
	b.WriteString("# tier: hot|warm|cold  ro: 可并发  auth: 需用户授权  serial: 必须串行\n")
	for _, p := range toolspec.BuiltinProfiles() {
		deps := p.ProbeDeps()
		specs := toolspec.Match(p, deps)
		sort.Slice(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })

		fmt.Fprintf(&b, "\n[%s] %d tools  %s\n", p.Agent, len(specs), p.EffectSummary())
		for _, s := range specs {
			flags := []string{}
			if s.IsReadOnly() {
				flags = append(flags, "ro")
			}
			if s.Serial {
				flags = append(flags, "serial")
			}
			if s.NeedsAuth {
				flags = append(flags, "auth")
			}
			if s.BlocksOnUser {
				flags = append(flags, "blocks")
			}
			fmt.Fprintf(&b, "  %-24s tier=%-4s %s\n",
				s.Name, p.Tier(s).String(), strings.Join(flags, ","))
		}
	}
	return b.String()
}

// dangerousTools + pathParamNames / toolTruncationPriority / isInteractiveUserTool /
func TestDerivedMetadataMatchesLegacyTables(t *testing.T) {
	legacyNeedsAuth := []string{"create_file", "search_replace_in_file", "delete_file", "rename_file", "run_bash", "browser_eval", "ptc_run"}
	legacyPathParams := map[string][]string{
		"create_file":            {"target_file"},
		"search_replace_in_file": {"file_path"},
		"delete_file":            {"target_file", "file_paths"},
		"rename_file":            {"file_path", "rename_file_path"},
	}
	legacyInteractive := []string{"ask_user_for_help"}
	legacyCompactDisplay := []string{"read_file", "delete_file", "rename_file", "list_dir", "print_dir_tree", "search_by_regex", "semantic_search"}
	legacyTruncFirst := []string{
		"create_file", "search_replace_in_file", "read_file", "run_bash",
		"semantic_search", "query_code_skeleton", "query_code_snippet",
		"print_dir_tree", "search_by_regex", "query_call_graph",
		"find_function_callee", "find_function_caller",
		"browser_snapshot", "browser_inspect", "browser_eval", "browser_status",
	}
	legacyTruncProtected := []string{"deepthinking", "design"}
	legacyReadOnly := []string{"read_file", "list_dir", "print_dir_tree", "search_by_regex",
		"semantic_search", "query_code_skeleton", "query_code_snippet",
		"delegate_repo", "delegate_chat"}
	signedReadOnlyAdditions := map[string]bool{
		"find_function_callee": true, "find_function_caller": true, "query_call_graph": true,
		"read_note": true, "read_artifact": true,
		"search_artifact": true,
		"thinking":        true, "micro_agent": true, "deepthinking": true, "design": true,
		"read_blueprint": true,
		"use_skill":      true,
		"ptc_help":       true, "ptc_read": true, "ptc_check": true,
	}

	for _, name := range legacyNeedsAuth {
		if !toolspec.NeedsAuth(name) {
			t.Errorf("%s: 历史需要授权，派生结果不需要", name)
		}
	}
	for _, name := range toolspec.Names() {
		if toolspec.NeedsAuth(name) && !contains(legacyNeedsAuth, name) {
			t.Errorf("%s: 派生出新的高温授权工具，历史里没有", name)
		}
	}

	for name, legacy := range legacyPathParams {
		got := toolspec.PathParams(name)
		for _, p := range got {
			if !contains(legacy, p) {
				t.Errorf("%s: PathParams 多出历史没有的 %q", name, p)
			}
			schema, ok := toolspec.GetSchema(name)
			if !ok || !schema.HasProperty(p) {
				t.Errorf("%s: PathParams %q 在 schemas.json 里不存在", name, p)
			}
		}
	}

	for _, name := range legacyInteractive {
		if !toolspec.IsInteractive(name) {
			t.Errorf("%s: 历史豁免超时，派生结果不豁免", name)
		}
	}
	for _, name := range toolspec.Names() {
		if toolspec.IsInteractive(name) && !contains(legacyInteractive, name) {
			t.Errorf("%s: 新工具被豁免 180s 超时，需要显式评审", name)
		}
	}

	newTools := map[string]bool{
		"load_tool": true, "list_notes": true,
		"ptc_help": true, "ptc_write": true, "ptc_edit": true,
		"ptc_read": true, "ptc_check": true, "ptc_run": true,
	}

	for _, name := range legacyCompactDisplay {
		if !toolspec.IsCompactDisplay(name) {
			t.Errorf("%s: 历史上 TUI 不展开正文，派生结果会展开", name)
		}
	}
	for _, name := range toolspec.Names() {
		if toolspec.IsCompactDisplay(name) && !contains(legacyCompactDisplay, name) && !newTools[name] {
			t.Errorf("%s: TUI 正文折叠范围扩大，历史里没有", name)
		}
	}

	for _, name := range legacyTruncFirst {
		if got := toolspec.TruncationPriority(name); got != 0 {
			t.Errorf("%s: 截断优先级 = %d, 历史为 0（最先截断）", name, got)
		}
	}
	for _, name := range legacyTruncProtected {
		if got := toolspec.TruncationPriority(name); got != -1 {
			t.Errorf("%s: 截断优先级 = %d, 历史为 -1（受保护）", name, got)
		}
	}
	if got := toolspec.TruncationPriority("some_unregistered_tool"); got != 1 {
		t.Errorf("未注册名字的截断优先级 = %d, 历史 default 分支为 1", got)
	}

	for _, name := range legacyReadOnly {
		if !toolspec.IsReadOnly(name) {
			t.Errorf("%s: 历史可并发，派生结果不可并发（回归）", name)
		}
	}
	for _, name := range toolspec.Names() {
		if toolspec.IsReadOnly(name) && !contains(legacyReadOnly, name) && !signedReadOnlyAdditions[name] && !newTools[name] {
			t.Errorf("%s: 新增可并发工具未在 §9.7 签字", name)
		}
	}
	for _, name := range []string{"agent_exit", "delegate_meta", "browser_open", "browser_tabs", "browser_eval"} {
		if !toolspec.IsSerial(name) {
			t.Errorf("%s: 历史 nonParallelToolNames 里有它，派生结果必须仍串行", name)
		}
	}
}

func contains(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func TestProfilesOnlyReferenceRegisteredTools(t *testing.T) {
	registered := map[string]bool{}
	for _, name := range toolspec.Names() {
		registered[name] = true
	}
	for _, p := range toolspec.BuiltinProfiles() {
		for _, name := range append(append([]string(nil), p.Promote...), p.Demote...) {
			if !registered[name] {
				t.Errorf("profile %q 调档了未注册的工具 %q", p.Agent, name)
			}
		}
	}
}

func TestCustomPaletteStaysInsideDirector(t *testing.T) {
	deps := toolspec.ProfileDirector.ProbeDeps()
	wanted := []string{"read_file", "run_bash", "create_file", "deepthinking", "delegate_coding", "不存在的工具"}

	selected, unknown, rejected := toolspec.MatchNames(wanted, toolspec.ProfileDirector.Palette, deps)

	got := map[string]bool{}
	for _, s := range selected {
		got[s.Name] = true
		if !s.Effect.Has(toolspec.ProfileDirector.Palette) {
			t.Errorf("%s 的能力 %v 不在 Director 的 Palette 里", s.Name, s.Effect.Names())
		}
	}
	want := []string{"agent_exit", "create_file", "deepthinking", "read_file", "run_bash"}
	if len(got) != len(want) {
		t.Errorf("selected = %v, want %v", got, want)
	}
	for _, name := range want {
		if !got[name] {
			t.Errorf("missing %s", name)
		}
	}
	if got["delegate_coding"] {
		t.Error("Custom Agent 拿到了 delegate_coding：会形成委派环")
	}
	if len(unknown) != 1 || unknown[0] != "不存在的工具" {
		t.Errorf("unknown = %v, want [不存在的工具]", unknown)
	}
	if len(rejected) != 1 || rejected[0] != "delegate_coding" {
		t.Errorf("rejected = %v, want [delegate_coding]", rejected)
	}
}

func TestPlasmaToolPoolMatchesPalette(t *testing.T) {
	manifest := (&plasma.Compiler{Palette: plasma.PlasmaPalette}).Manifest()
	pool := make(map[string]bool, len(manifest.Tools))
	for _, tool := range manifest.Tools {
		pool[tool.Name] = true
	}
	if len(pool) == 0 {
		t.Fatal("manifest 里一个工具都没有，生成器无从选工具")
	}

	palette := plasma.PlasmaPalette
	for _, s := range toolspec.Specs() {
		granted := s.Effect.Has(palette)
		if granted && !pool[s.Name] {
			t.Errorf("%s 在 PlasmaPalette 内却没进 manifest 工具池（广告与准入又将不一致）", s.Name)
		}
		if !granted && pool[s.Name] {
			t.Errorf("%s 不在 PlasmaPalette 内却出现在 manifest 工具池（广告了发不出去）", s.Name)
		}
	}

	for _, name := range []string{"run_bash", "create_file"} {
		if pool[name] {
			t.Errorf("%s 出现在 manifest 里：生成式 Agent 默认只读", name)
		}
		selected, _, rejected := toolspec.MatchNames([]string{name}, palette, nil)
		for _, s := range selected {
			if s.Name == name {
				t.Errorf("%s 被 PlasmaPalette 放行了：生成式 Agent 默认只读", name)
			}
		}
		if len(rejected) != 1 || rejected[0] != name {
			t.Errorf("%s 应进 rejected，得到 %v", name, rejected)
		}
	}
	if !pool["load_tool"] {
		t.Error("load_tool 不在工具池里，Cold 工具将无法取回")
	}

	seedPath := filepath.Join("..", "..", "plasma", "prompts", "generate_seed.md")
	raw, err := os.ReadFile(seedPath)
	if err != nil {
		t.Fatalf("读不到生成策略种子 %s：%v（P9a 的迁移产物，不许丢）", seedPath, err)
	}
	seed := string(raw)
	if !strings.Contains(seed, "{{TOOL_POOL_TABLE}}") {
		t.Error("种子丢了 {{TOOL_POOL_TABLE}} 占位符，Python 侧将拿不到工具池")
	}
	for _, s := range toolspec.Specs() {
		if strings.Contains(seed, "| `"+s.Name+"` |") {
			t.Errorf("%s 被硬编码进种子的表格里：工具池只能由 manifest 派生", s.Name)
		}
	}
}

func TestMaterializedCarriesAcrossDirectorTurns(t *testing.T) {
	agent := newTestDirectorAgent(t, t.TempDir())

	first := agent.rebuildSurface()
	cold := ""
	for _, name := range first.Names() {
		if first.Tier(name) == toolspec.Cold && name != "load_tool" {
			cold = name
			break
		}
	}
	if cold == "" {
		t.Skip("Director 画像下没有冷工具，档位表改了的话这条测试需要跟着调整")
	}
	if _, err := first.Materialize([]string{cold}); err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	agent.carryOverMaterialized()

	second := agent.rebuildSurface()
	if second.Tier(cold) != toolspec.Cold {
		t.Fatalf("档位不该被 carry-over 改掉，得到 %v", second.Tier(cold))
	}
	if _, state := second.Lookup(cold); state != tools.StateReady {
		t.Errorf("跨轮后 %s 应已可见，state=%v", cold, state)
	}
}

func TestStaticRegistryNeverCarriesExternalTools(t *testing.T) {
	for _, name := range toolspec.Names() {
		if strings.HasPrefix(name, "mcp__") {
			t.Errorf("%s: 外部工具出现在静态注册表里（应走 Deps.ExternalSpecs）", name)
		}
	}
}

func TestProgrammaticSurfaceIsExactlyTheFirstBatch(t *testing.T) {
	want := map[string]bool{
		"read_file": true, "list_dir": true, "print_dir_tree": true, "search_by_regex": true,
		"read_note": true, "read_artifact": true, "list_notes": true, "semantic_search": true,
	}
	var got []string
	for _, s := range toolspec.Specs() {
		if !s.Programmatic() {
			continue
		}
		got = append(got, s.Name)
		if !want[s.Name] {
			t.Errorf("%s 声明了 CallerProgrammatic，但它不在首批名单里 —— 扩面要改设计稿", s.Name)
		}
		if s.Mutates || s.Serial || s.NeedsAuth {
			t.Errorf("%s: 可被 PTC 回调的工具必须只读且不需授权（Mutates=%v Serial=%v NeedsAuth=%v）",
				s.Name, s.Mutates, s.Serial, s.NeedsAuth)
		}
		out, ok := toolspec.GetOutputSchema(s.Name)
		if !ok {
			t.Errorf("%s: 没有 output 声明", s.Name)
			continue
		}
		if out["type"] != "object" {
			t.Errorf("%s: output.type = %v, want object", s.Name, out["type"])
		}
	}
	sort.Strings(got)
	if len(got) != len(want) {
		t.Errorf("可被 PTC 回调的工具 = %v（%d 个）, want %d 个", got, len(got), len(want))
	}
	for name := range want {
		s, ok := toolspec.Get(name)
		if !ok {
			t.Errorf("%s 未注册", name)
			continue
		}
		if !s.Programmatic() {
			t.Errorf("%s: Callers=%v, want 含 CallerProgrammatic", name, s.Callers)
		}
	}
}
