package toolspec

import (
	"strings"
	"testing"
)

func TestInlineSchemaBeatsStaticLookup(t *testing.T) {
	dynamic := &Spec{
		Name: "mcp__probe__echo",
		Inline: &Schema{
			Name:        "mcp__probe__echo",
			Description: "Echo the arguments back.",
			Parameters:  map[string]interface{}{"type": "object", "properties": map[string]interface{}{"text": map[string]interface{}{"type": "string"}}},
		},
	}
	if got := dynamic.Description(nil); got != "Echo the arguments back." {
		t.Errorf("Description() = %q, want Inline 的文案（外部工具不在 schemas.json 里）", got)
	}
	params := dynamic.Parameters()
	if params == nil {
		t.Fatal("Parameters() = nil, want Inline.Parameters")
	}
	if _, ok := params["properties"]; !ok {
		t.Errorf("Parameters() = %v, want Inline 里那份带 properties 的声明", params)
	}

	static := &Spec{Name: "read_file"}
	wantSchema, ok := GetSchema("read_file")
	if !ok {
		t.Fatal("read_file 不在 schemas.json 里，夹具失效")
	}
	if got := static.Description(nil); got != wantSchema.Description {
		t.Errorf("静态 Description() 漂移：got %q, want schemas.json 原文", got)
	}
	if static.Parameters() == nil {
		t.Error("静态 Parameters() = nil, want schemas.json 的 parameters")
	}

	withHook := *dynamic
	withHook.Describe = func(*Deps) string { return "降级后的说明" }
	if got := withHook.Description(nil); got != "降级后的说明" {
		t.Errorf("Description() = %q, want Describe 钩子的文案", got)
	}

	bare := &Spec{Name: "no_such_tool_anywhere"}
	if got := bare.Description(nil); got != bare.Name || strings.TrimSpace(got) == "" {
		t.Errorf("Description() = %q, want 回落工具名 %q", got, bare.Name)
	}
	if bare.Parameters() != nil {
		t.Errorf("Parameters() = %v, want nil（没有声明就是没有）", bare.Parameters())
	}
}

func TestReadArtifactSchemaDeclaresStartCol(t *testing.T) {
	sc, ok := GetSchema("read_artifact")
	if !ok {
		t.Fatal("schemas.json 里没有 read_artifact")
	}
	for _, name := range []string{"id", "start_line", "start_col", "max_lines"} {
		if !sc.HasProperty(name) {
			t.Errorf("read_artifact 参数表缺 %s", name)
		}
	}
	if req := sc.Required(); len(req) != 1 || req[0] != "id" {
		t.Errorf("read_artifact required = %v, want [id]（start_col 必须是可选的）", req)
	}
	props, ok := sc.Parameters["properties"].(map[string]interface{})
	if !ok {
		t.Fatalf("read_artifact parameters.properties 形态不对: %T", sc.Parameters["properties"])
	}
	colProp, ok := props["start_col"].(map[string]interface{})
	if !ok {
		t.Fatalf("start_col 不是对象: %T", props["start_col"])
	}
	if got, _ := colProp["type"].(string); got != "integer" {
		t.Errorf("start_col.type = %q, want integer", got)
	}
	for _, other := range []string{"read_file", "read_note", "search_by_regex"} {
		if s, ok := GetSchema(other); ok && s.HasProperty("start_col") {
			t.Errorf("%s 不该有 start_col（这次只补 read_artifact）", other)
		}
	}
}
