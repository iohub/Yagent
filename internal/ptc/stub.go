package ptc

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"yagent/internal/toolspec"
)

// pyIdentRe 是 Python 标识符的近似正则（参数名/字段名能安全写进 .pyi 的前提）。
var pyIdentRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// pyKeywords 是写进签名会变语法错误的 Python 关键字。
var pyKeywords = map[string]bool{
	"False": true, "None": true, "True": true, "and": true, "as": true, "assert": true,
	"async": true, "await": true, "break": true, "class": true, "continue": true,
	"def": true, "del": true, "elif": true, "else": true, "except": true, "finally": true,
	"for": true, "from": true, "global": true, "if": true, "import": true, "in": true,
	"is": true, "lambda": true, "nonlocal": true, "not": true, "or": true, "pass": true,
	"raise": true, "return": true, "try": true, "while": true, "with": true, "yield": true,
}

// RenderStub 从 manifest 渲染 ptc.pyi（§9）：每个工具一个 TypedDict 返回类型 +
// 一条强制关键字参数的函数签名。存根与静态校验器同源（同一个 manifest），不存在两套说法。
func RenderStub(m Manifest) string {
	var body strings.Builder

	body.WriteString("\ndef emit(value: object) -> None: ...\n")
	body.WriteString("def log(msg: str) -> None: ...\n\n")
	body.WriteString("ARGS: dict[str, Any]\n\n")
	body.WriteString("class ToolError(Exception): ...\n")

	for _, e := range m.Entries {
		body.WriteString("\n")
		renderStubTool(&body, e)
	}

	imports := "from typing import Any, TypedDict"
	if strings.Contains(body.String(), "Literal[") {
		imports = "from typing import Any, Literal, TypedDict"
	}
	var out strings.Builder
	out.WriteString("# ptc.pyi — PTC 脚本类型存根（宿主从 manifest 自动生成，勿手工编辑）\n")
	out.WriteString(imports + "\n")
	out.WriteString(body.String())
	return out.String()
}

// renderStubTool 渲染一个工具：结果 TypedDict + 函数签名。
func renderStubTool(b *strings.Builder, e toolspec.PTCatalogEntry) {
	resultType := resultTypeName(e.Name)

	if desc := firstLine(e.Description); desc != "" {
		fmt.Fprintf(b, "# %s: %s\n", e.Name, desc)
	}
	fmt.Fprintf(b, "class %s(TypedDict, total=False):\n", resultType)
	outProps := schemaProperties(e.Output)
	if len(outProps) == 0 {
		b.WriteString("    pass\n")
	} else {
		for _, key := range sortedPropKeys(outProps) {
			if !pyIdentRe.MatchString(key) || pyKeywords[key] {
				continue
			}
			fmt.Fprintf(b, "    %s: %s\n", key, stubType(outProps[key]))
		}
	}
	b.WriteString("\n")

	params := schemaProperties(e.Parameters)
	required := schemaRequired(e.Parameters)
	var parts []string
	for _, key := range sortedPropKeys(params) {
		if !pyIdentRe.MatchString(key) || pyKeywords[key] {
			continue
		}
		typ := stubType(params[key])
		if required[key] {
			parts = append(parts, key+": "+typ) // 必填参数无默认值
		} else {
			parts = append(parts, key+": "+typ+" = ...")
		}
	}
	if len(parts) == 0 {
		fmt.Fprintf(b, "def %s() -> %s: ...\n", e.Name, resultType)
		return
	}
	// 强制关键字参数（*）：runner 侧的工具函数只接受关键字调用（§7.2）。
	fmt.Fprintf(b, "def %s(*, %s) -> %s: ...\n", e.Name, strings.Join(parts, ", "), resultType)
}

// resultTypeName 把工具名转成 TypedDict 类名：read_file → ReadFileResult。
func resultTypeName(name string) string {
	var b strings.Builder
	for _, part := range strings.Split(name, "_") {
		if part == "" {
			continue
		}
		r := []rune(part)
		r[0] = unicode.ToUpper(r[0])
		b.WriteString(string(r))
	}
	if b.Len() == 0 {
		b.WriteString("Tool")
	}
	b.WriteString("Result")
	return b.String()
}

// schemaProperties 取 JSON Schema 的 properties（object → 每个字段一段 schema）。
func schemaProperties(schema map[string]interface{}) map[string]map[string]interface{} {
	out := map[string]map[string]interface{}{}
	if schema == nil {
		return out
	}
	raw, ok := schema["properties"].(map[string]interface{})
	if !ok {
		return out
	}
	for k, v := range raw {
		if item, ok := v.(map[string]interface{}); ok {
			out[k] = item
		} else {
			out[k] = map[string]interface{}{}
		}
	}
	return out
}

// schemaRequired 取 JSON Schema 的 required 名单（[]interface{} 与 []string 都认）。
func schemaRequired(schema map[string]interface{}) map[string]bool {
	out := map[string]bool{}
	if schema == nil {
		return out
	}
	switch list := schema["required"].(type) {
	case []interface{}:
		for _, v := range list {
			if s, ok := v.(string); ok {
				out[s] = true
			}
		}
	case []string:
		for _, s := range list {
			out[s] = true
		}
	}
	return out
}

func sortedPropKeys(props map[string]map[string]interface{}) []string {
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// stubType 把一段 JSON Schema 映射成 Python 类型标注：enum 用 Literal 保住取值集合，
// 其余按 type 映射（string→str / integer→int / number→float / boolean→bool /
// array→list[Any] / object→dict[str, Any]）；未知一律 Any。
func stubType(schema map[string]interface{}) string {
	if schema == nil {
		return "Any"
	}
	if lit := enumLiteral(schema); lit != "" {
		return lit
	}
	t, _ := schema["type"].(string)
	if t == "" {
		if list, ok := schema["type"].([]interface{}); ok {
			for _, v := range list {
				if s, ok := v.(string); ok && s != "null" {
					t = s
					break
				}
			}
		}
	}
	switch t {
	case "string":
		return "str"
	case "integer":
		return "int"
	case "number":
		return "float"
	case "boolean":
		return "bool"
	case "array":
		return "list[Any]"
	case "object":
		return "dict[str, Any]"
	}
	return "Any"
}

// enumLiteral 把 enum 渲成 Literal[...]；没有 enum 或值不可序列化时返回 ""。
func enumLiteral(schema map[string]interface{}) string {
	var values []interface{}
	switch list := schema["enum"].(type) {
	case []interface{}:
		values = list
	case []string:
		values = make([]interface{}, 0, len(list))
		for _, s := range list {
			values = append(values, s)
		}
	}
	if len(values) == 0 {
		return ""
	}
	parts := make([]string, 0, len(values))
	for _, v := range values {
		b, err := json.Marshal(v)
		if err != nil {
			return ""
		}
		parts = append(parts, string(b))
	}
	return "Literal[" + strings.Join(parts, ", ") + "]"
}

// firstLine 取描述的首行（存根里只放一行注释，别把长描述搬进去）。
func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) > 100 {
		s = string(runes[:100]) + "…"
	}
	return s
}
