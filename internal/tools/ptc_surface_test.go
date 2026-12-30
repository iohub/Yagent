package tools_test

import (
	"context"
	"strings"
	"testing"

	"yagent/internal/tools"
	"yagent/internal/toolspec"
)

// TestPTCManifest_OnlyProgrammaticReadyTools 钉住 PTC manifest 的两条边界（docs/ptc-design.md §5）：
//
//	只收 Callers 含 CallerProgrammatic 的工具 —— 写工具、ptc_* 自身（CallerDirect）一律不许进；
//	只收 hidden(name)==false（= StateReady）的条目 —— deferred 下还没取回 schema 的冷工具，
//	脚本连参数都看不到，不许出现在 manifest 里；取回之后才进。
func TestPTCManifest_OnlyProgrammaticReadyTools(t *testing.T) {
	s := deferredSurface(t, 0)

	byName := manifestNames(s)
	for _, name := range []string{"read_file", "list_dir", "search_by_regex"} {
		if !byName[name] {
			t.Errorf("%s 声明了 CallerProgrammatic 且此刻可见，应进 PTC manifest", name)
		}
	}
	// 写工具、shell、ptc_* 自身（CallerDirect）都不允许被脚本回调。
	for _, name := range []string{"create_file", "run_bash", "ptc_help", "ptc_run"} {
		if byName[name] {
			t.Errorf("%s 没声明 CallerProgrammatic，不该进 PTC manifest", name)
		}
	}
	// Fixture 前提：print_dir_tree 在 ProfileCoding 里是 Cold 档。
	if s.Tier("print_dir_tree") != toolspec.Cold {
		t.Fatalf("fixture moved: print_dir_tree tier = %v, want Cold", s.Tier("print_dir_tree"))
	}
	if byName["print_dir_tree"] {
		t.Error("冷工具 print_dir_tree 尚未取回 schema，不该出现在 PTC manifest 里")
	}

	if _, err := s.Materialize([]string{"print_dir_tree"}); err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if !manifestNames(s)["print_dir_tree"] {
		t.Error("取回后 print_dir_tree 应进入 PTC manifest")
	}

	// 每条条目都要带齐脚本生成能用的四件事实，且 output 必须是 object（工具对生成代码的统一形状）。
	for _, e := range s.PTCManifest() {
		if e.Name == "" || e.Description == "" || len(e.Parameters) == 0 || len(e.Output) == 0 {
			t.Errorf("%s 的 manifest 条目缺字段: %+v", e.Name, e)
			continue
		}
		if e.Output["type"] != "object" {
			t.Errorf("%s 的 output.type = %v, want object", e.Name, e.Output["type"])
		}
	}
}

// TestPTCCall_RejectsNonProgrammaticAndCold 钉住 PTCCall 的入口拒绝：
//   - 非 programmatic（写工具 / ptc_* 自身 / 未知名字）一律拒；
//   - 尚未 materialize 的冷工具同样拒 —— 脚本无权把冷工具"变热"（PTCCall 不做 Materialize）。
func TestPTCCall_RejectsNonProgrammaticAndCold(t *testing.T) {
	s := deferredSurface(t, 0)
	ctx := context.Background()

	cases := []struct {
		name string
		args string
	}{
		{"create_file", `{"target_file":"x","content":"y"}`},
		{"run_bash", `{"command":"echo hi"}`},
		// ptc_* 自身是 CallerDirect：脚本不能递归调 ptc_run。
		{"ptc_help", `{}`},
		{"totally_made_up", `{}`},
		// 冷工具未 Materialize：Lookup 是 StateColdKnown，不是 StateReady。
		{"print_dir_tree", `{}`},
	}
	for _, tc := range cases {
		out, err := s.PTCCall(ctx, tc.name, tc.args)
		if err == nil {
			t.Errorf("PTCCall(%s) = %v, want error", tc.name, out)
			continue
		}
		if !strings.Contains(err.Error(), "不允许被 PTC 脚本调用") {
			t.Errorf("PTCCall(%s) error = %q, want 含「不允许被 PTC 脚本调用」", tc.name, err.Error())
		}
	}
}

// TestPTCCall_RejectsBadArguments 钉住参数二次校验：required 齐全、未知键拒绝、基本类型匹配。
// 脚本是生成出来的——"拼错一个字段名被静默忽略"只会换来一个拿默认值跑出来的错误结论。
func TestPTCCall_RejectsBadArguments(t *testing.T) {
	s := deferredSurface(t, 0)
	ctx := context.Background()

	cases := []struct {
		name    string
		args    string
		wantSub string
	}{
		{"read_file", `{}`, "缺少必填参数 target_file"},
		{"read_file", `{"target_file":"x","bogus":1}`, "未知参数 bogus"},
		{"read_file", `{"target_file":5}`, "必须是字符串"},
		{"read_file", `{"target_file":"x","start_line":"two"}`, "必须是整数"},
		{"read_file", `not json`, "参数不是合法 JSON"},
		{"read_file", `["x"]`, "参数必须是 JSON 对象"},
	}
	for _, tc := range cases {
		out, err := s.PTCCall(ctx, tc.name, tc.args)
		if err == nil {
			t.Errorf("PTCCall(%s, %s) = %v, want error", tc.name, tc.args, out)
			continue
		}
		if !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("PTCCall(%s, %s) error = %q, want 含 %q", tc.name, tc.args, err.Error(), tc.wantSub)
		}
	}
}

// TestPTCCall_WrapsPlainStringResultAsTextObject 钉住输出归一化：工具返回纯文本时，
// 宿主包成 {"text": ...}（toolspec.Schema.Output 的 object 约定，见 schemas.go 注释）。
func TestPTCCall_WrapsPlainStringResultAsTextObject(t *testing.T) {
	s := deferredSurface(t, 0)

	// 探针工具：唯一目的是返回一段纯字符串（tools 包自带的 CallerAll 工具都返回 object）。
	spec := &toolspec.Spec{
		Name:      "ptc_text_probe",
		Brief:     "纯文本结果探针",
		Effect:    toolspec.EffectContext,
		Frequency: toolspec.Hot,
		Callers:   toolspec.CallerAll,
		Inline: &toolspec.Schema{
			Name:        "ptc_text_probe",
			Description: "返回一段纯文本（PTC 包装用例）",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"q": map[string]interface{}{"type": "string"},
				},
				"required": []interface{}{"q"},
			},
			Output: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"text": map[string]interface{}{"type": "string"},
				},
			},
		},
		Build: func(*toolspec.Deps) (toolspec.ToolFunc, error) {
			return func(context.Context, map[string]interface{}) (interface{}, error) {
				return "plain text", nil
			}, nil
		},
	}
	if skipped := s.Add(spec); len(skipped) != 0 {
		t.Fatalf("Add(ptc_text_probe): %v", skipped)
	}
	if _, ok := lookupEntry(s, "ptc_text_probe"); !ok {
		t.Fatal("Add 的 programmatic 工具应登记进 PTC 目录")
	}

	out, err := s.PTCCall(context.Background(), "ptc_text_probe", `{"q":"hi"}`)
	if err != nil {
		t.Fatalf("PTCCall: %v", err)
	}
	m, ok := out.(map[string]interface{})
	if !ok {
		t.Fatalf("PTCCall 结果类型 = %T, want map（纯字符串必须包成 {\"text\": ...}）", out)
	}
	if m["text"] != "plain text" {
		t.Errorf("PTCCall(...)[\"text\"] = %v, want %q", m["text"], "plain text")
	}
}

func manifestNames(s *tools.Surface) map[string]bool {
	names := map[string]bool{}
	for _, e := range s.PTCManifest() {
		names[e.Name] = true
	}
	return names
}

func lookupEntry(s *tools.Surface, name string) (toolspec.PTCatalogEntry, bool) {
	for _, e := range s.PTCManifest() {
		if e.Name == name {
			return e, true
		}
	}
	return toolspec.PTCatalogEntry{}, false
}
