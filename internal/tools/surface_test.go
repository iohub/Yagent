package tools_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"yagent/internal/tools"
	"yagent/internal/toolspec"
)

func codingDeps() *toolspec.Deps {
	deps := toolspec.ProfileCoding.ProbeDeps()
	deps.AgentName = "coding"
	return deps
}

func deferredSurface(t *testing.T, budget int) *tools.Surface {
	t.Helper()
	return tools.NewSurface(toolspec.ProfileCoding, codingDeps(), tools.SurfaceOptions{
		Deferred:     true,
		BudgetTokens: budget,
	})
}

func TestSurface_DefersColdTools(t *testing.T) {
	s := deferredSurface(t, 0)

	if s.Tier("print_dir_tree") != toolspec.Cold {
		t.Fatal("fixture moved: print_dir_tree 不再是 Cold 档")
	}
	if hasDef(t, s, "print_dir_tree") {
		t.Error("Cold 工具不应出现在完整声明里")
	}
	if !strings.Contains(s.Catalog(), "print_dir_tree") {
		t.Error("冷工具必须出现在 deferred 目录里")
	}
	if !hasDef(t, s, "load_tool") {
		t.Error("有未取回的冷工具时，load_tool 必须在场")
	}

	out, err := s.Materialize([]string{"print_dir_tree"})
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if !strings.Contains(out, `"print_dir_tree"`) || !strings.Contains(out, "dir_path") {
		t.Errorf("Materialize 应返回完整 schema，得到：%s", out)
	}
	if !hasDef(t, s, "print_dir_tree") {
		t.Error("取回后应进入完整声明")
	}
	if strings.Contains(s.Catalog(), "print_dir_tree") {
		t.Error("取回后不该继续留在目录里")
	}
}

func TestSurface_DropsLoadToolWhenCatalogEmptied(t *testing.T) {
	s := deferredSurface(t, 0)
	var cold []string
	for _, name := range s.Names() {
		if s.Tier(name) == toolspec.Cold {
			cold = append(cold, name)
		}
	}
	if len(cold) == 0 {
		t.Fatal("fixture has no cold tools")
	}
	if _, err := s.Materialize(cold); err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if hasDef(t, s, "load_tool") {
		t.Error("没有待取回的冷工具时不应再发 load_tool")
	}
	if got := s.Catalog(); got != "" {
		t.Errorf("目录应为空，得到：%q", got)
	}
}

func TestSurface_LookupStates(t *testing.T) {
	s := deferredSurface(t, 0)

	if _, state := s.Lookup("read_file"); state != tools.StateReady {
		t.Errorf("read_file state = %v, want Ready", state)
	}
	if _, state := s.Lookup("deepthinking"); state != tools.StateColdKnown {
		t.Errorf("冷工具 state = %v, want ColdKnown", state)
	}
	if _, state := s.Lookup("print_dir_tree"); state != tools.StateColdKnown {
		t.Errorf("print_dir_tree（Coding 的冷工具）state = %v, want ColdKnown", state)
	}
	if _, state := s.Lookup("totally_made_up"); state != tools.StateUnknown {
		t.Errorf("未注册名字 state = %v, want Unknown", state)
	}
	if _, err := s.Materialize([]string{"deepthinking"}); err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if _, state := s.Lookup("deepthinking"); state != tools.StateReady {
		t.Errorf("取回后 state = %v, want Ready", state)
	}
}

func TestSurface_DeferredDisabledIsLegacyBehavior(t *testing.T) {
	s := tools.NewSurface(toolspec.ProfileCoding, codingDeps(), tools.SurfaceOptions{})
	for _, name := range s.Names() {
		if !hasDef(t, s, name) {
			t.Errorf("%s 缺完整声明（deferred 已关闭）", name)
		}
	}
	if hasDef(t, s, "load_tool") {
		t.Error("deferred 关闭时不应有 load_tool")
	}
	if got := s.Catalog(); got != "" {
		t.Errorf("deferred 关闭时目录应为空，得到 %q", got)
	}
	if _, err := s.Materialize([]string{"design"}); err == nil {
		t.Error("deferred 关闭时 Materialize 应报错，避免静默无效")
	}
}

func TestSurface_MaterializeIsAppendOnly(t *testing.T) {
	s := deferredSurface(t, 0)
	if _, err := s.Materialize([]string{"design"}); err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	second, err := s.Materialize([]string{"design"})
	if err != nil {
		t.Fatalf("re-Materialize: %v", err)
	}
	if !strings.Contains(second, "Already available") {
		t.Errorf("重复取回应提示已在场：%s", second)
	}
	if !hasDef(t, s, "design") {
		t.Error("design 必须继续留在完整声明里")
	}
}

func TestSurface_MaterializeUnknownNames(t *testing.T) {
	s := deferredSurface(t, 0)
	out, err := s.Materialize([]string{"nope"})
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if !strings.Contains(out, "Unknown: nope") {
		t.Errorf("应列出未知名字：%s", out)
	}
	if !strings.Contains(out, "Deferred tools available to load:") {
		t.Errorf("应回吐可加载清单：%s", out)
	}
}

func TestSurface_BudgetDemotesWarmOnly(t *testing.T) {
	before := tools.NewSurface(toolspec.ProfileCoding, codingDeps(), tools.SurfaceOptions{Deferred: true})
	warm := map[string]bool{}
	for _, name := range before.Names() {
		if before.Tier(name) == toolspec.Warm {
			warm[name] = true
		}
	}
	if len(warm) == 0 {
		t.Fatal("ProfileCoding 里没有 Warm 工具：本测试失去意义，请更新 fixture 或删除它")
	}

	after := deferredSurface(t, 1)

	demoted := 0
	for name := range warm {
		switch after.Tier(name) {
		case toolspec.Cold:
			demoted++
		case toolspec.Hot:
			t.Errorf("%s 从 Warm 被提到 Hot，不该发生", name)
		}
	}
	if demoted == 0 {
		t.Errorf("预算=1 时没有任何 Warm 工具被降级（Warm 共 %d 个）", len(warm))
	}

	for _, name := range after.Names() {
		if before.Tier(name) != toolspec.Hot && after.Tier(name) == toolspec.Hot {
			t.Errorf("%s 从 %v 被提到 Hot，不该发生", name, before.Tier(name))
		}
	}
	for _, name := range []string{"agent_exit", "ask_user_for_help", "load_tool", "run_bash"} {
		if after.Tier(name) != toolspec.Hot {
			t.Errorf("%s 被降级成 %v：收尾/写操作工具不能依赖额外一次往返", name, after.Tier(name))
		}
	}
}

func TestSurface_SkipsUnboundTools(t *testing.T) {
	deps := codingDeps()
	deps.Design = nil
	deps.Repo = nil
	s := tools.NewSurface(toolspec.ProfileCoding, deps, tools.SurfaceOptions{Deferred: true})

	skipped := map[string]string{}
	for _, item := range s.Skipped() {
		skipped[item.Name] = item.Reason
	}
	for _, name := range []string{"design", "semantic_search", "query_call_graph"} {
		if _, ok := skipped[name]; !ok {
			t.Errorf("%s 应被跳过（执行器未绑定）", name)
		}
	}
	for _, name := range s.Names() {
		if reason, bad := skipped[name]; bad {
			t.Errorf("%s 同时出现在工具面和跳过清单里（原因 %q）", name, reason)
		}
	}
	if reason := skipped["semantic_search"]; !strings.Contains(reason, "codeseek") {
		t.Errorf("跳过原因应说明缺什么，得到 %q", reason)
	}
	if _, state := s.Lookup("semantic_search"); state != tools.StateUnknown {
		t.Errorf("未装配的工具 state = %v, want Unknown", state)
	}
}

func TestSurface_FullYoloRemovesAskUser(t *testing.T) {
	deps := codingDeps()
	deps.FullYolo = true
	s := tools.NewSurface(toolspec.ProfileCoding, deps, tools.SurfaceOptions{Deferred: true})
	for _, name := range s.Names() {
		if name == "ask_user_for_help" {
			t.Fatal("FULL-YOLO 下不应注册 ask_user_for_help")
		}
	}
}

func TestSurface_AddIsVisibleNextStep(t *testing.T) {
	s := deferredSurface(t, 0)
	spec := &toolspec.Spec{
		Name:      "delegate_security_auditor",
		Effect:    toolspec.EffectDelegate,
		Frequency: toolspec.Hot,
		Mutates:   true,
		Build: func(*toolspec.Deps) (toolspec.ToolFunc, error) {
			return func(context.Context, map[string]interface{}) (interface{}, error) { return "done", nil }, nil
		},
	}
	if got := s.Add(spec); len(got) != 0 {
		t.Fatalf("Add 返回跳过项：%v", got)
	}
	if !hasDef(t, s, "delegate_security_auditor") {
		t.Error("追加的工具应立刻进入声明")
	}
	ad, state := s.Lookup("delegate_security_auditor")
	if state != tools.StateReady || ad == nil {
		t.Errorf("追加的工具应可执行，得到 state=%v ad=%v", state, ad != nil)
	}
	dup := s.Add(spec)
	if len(dup) != 1 || dup[0].Name != spec.Name {
		t.Errorf("重复 Add 应记录 1 个跳过项，得到 %v", dup)
	}
}

func TestSurface_ConcurrentMaterializeAndDefs(t *testing.T) {
	s := deferredSurface(t, 0)
	cold := []string{"design", "deepthinking", "print_dir_tree", "query_call_graph", "query_code_skeleton"}

	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%3 == 0 {
				_, _ = s.Materialize([]string{cold[i%len(cold)]})
				return
			}
			defs := s.Defs()
			for _, d := range defs {
				if d.Function.Name == "" {
					t.Error("空工具名进入声明")
				}
			}
			_ = s.Catalog()
		}(i)
	}
	wg.Wait()
}

func TestSurface_RestoreMaterialized(t *testing.T) {
	s := deferredSurface(t, 0)
	if hasDef(t, s, "design") {
		t.Fatal("fixture: design 初始应为冷")
	}
	s.RestoreMaterialized([]string{"design", "not_a_tool"})
	if !hasDef(t, s, "design") {
		t.Error("恢复后 design 应进入完整声明")
	}
	if got := s.Materialized(); len(got) != 1 || got[0] != "design" {
		t.Errorf("Materialized() = %v, want [design]", got)
	}
}

func hasDef(t *testing.T, s *tools.Surface, name string) bool {
	t.Helper()
	for _, d := range s.Defs() {
		if d.Function.Name == name {
			return true
		}
	}
	return false
}

func noopToolFunc(_ context.Context, _ map[string]interface{}) (interface{}, error) {
	return "ok", nil
}

func TestSurfaceFromAdapters_ReportsWhatTheLoopAsks(t *testing.T) {
	ro := tools.NewAdapter("ro_search", "只读搜索", noopToolFunc).WithReadOnly(true)
	rw := tools.NewAdapter("write_file", "可写", noopToolFunc)
	ghost := tools.NewAdapter("", "空名", noopToolFunc)

	s := tools.NewSurfaceFromAdapters("test-agent", ro, rw, nil, ghost)

	ad, state := s.Lookup("ro_search")
	if state != tools.StateReady {
		t.Errorf("ro_search state = %v, want Ready（未开 deferred 时不该有冷工具）", state)
	}
	if ad == nil || !ad.IsReadOnly() {
		t.Error("ro_search 的只读属性丢了 —— 并行准入就靠这一个回答")
	}
	ad, state = s.Lookup("write_file")
	if state != tools.StateReady {
		t.Errorf("write_file state = %v, want Ready", state)
	}
	if ad == nil || ad.IsReadOnly() {
		t.Error("write_file 被报成只读 —— 那它会被放进并行批次")
	}
	if _, state := s.Lookup("totally_made_up"); state != tools.StateUnknown {
		t.Errorf("未注入的名字 state = %v, want Unknown", state)
	}

	if got := s.Adapters(); len(got) != 2 {
		t.Errorf("适配器数 = %d, want 2 —— nil 与空名不该变成幽灵条目", len(got))
	}
	defs := s.Defs()
	if len(defs) != 2 {
		t.Fatalf("声明数 = %d, want 2", len(defs))
	}
	if defs[0].Function.Name != "ro_search" || defs[1].Function.Name != "write_file" {
		t.Errorf("声明顺序 = [%s %s], want 按名排序",
			defs[0].Function.Name, defs[1].Function.Name)
	}
	for _, d := range defs {
		if d.Function.Name == "load_tool" {
			t.Error("没有冷工具却声明了 load_tool")
		}
	}
	if c := s.Catalog(); c != "" {
		t.Errorf("未开 deferred 不该有目录，got %q", c)
	}
	if names := s.Names(); len(names) != 2 {
		t.Errorf("Names() = %v, want 2 个", names)
	}
}

func TestSurfaceFromAdapters_EmptyIsUsable(t *testing.T) {
	s := tools.NewSurfaceFromAdapters("chat", nil)
	if len(s.Defs()) != 0 {
		t.Errorf("Defs() = %v, want 空", s.Defs())
	}
	if _, state := s.Lookup("anything"); state != tools.StateUnknown {
		t.Errorf("空面上 Lookup = %v, want Unknown", state)
	}
	if len(s.Skipped()) != 0 {
		t.Errorf("手工装配不该凭空报落选: %v", s.Skipped())
	}
}
