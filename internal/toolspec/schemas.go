package toolspec

import (
	_ "embed"
	"encoding/json"
	"sort"
	"sync"
)

// schemas.json 是 description + parameters 的单一事实来源。
// 它从 internal/agents/tools.json 搬来（D1）：注册表启动即与 Spec 集合双向对账，
// "声明了但没人实现"和"实现了但没声明"都不再可能静默存在。
//
//go:embed schemas.json
var schemasJSON []byte

// Schema 是一条工具声明里属于模型接口的部分。
type Schema struct {
	Name        string
	Description string
	Parameters  map[string]interface{}
	// Output 是工具结果的 JSON Schema（schemas.json 的 "output" 键）。
	// 只有声明了 CallerProgrammatic 的工具必填（Validate 会强制它可解析为
	// JSON Schema object）。它同时是 PTC 静态校验 r["字段"] 与 ptc.pyi 存根渲染
	// 的唯一依据 —— 两处读同一份声明，不存在第二套说法。
	//
	// 约定：返回**纯文本**的工具（read_note / list_notes / read_artifact）声明成
	// {"type":"object","properties":{"text":{"type":"string"}}}：宿主把非 object
	// 的结果包一层 {"text": ...} 再交给 PTC 脚本，于是所有工具对生成代码的模型
	// 都是同一种形状（否则"读出来的到底是不是 dict"要靠猜）。
	Output map[string]interface{} `json:"output"`
}

// HasProperty 报告 parameters.properties 里是否存在该参数名。
func (s Schema) HasProperty(name string) bool {
	props, ok := s.Parameters["properties"].(map[string]interface{})
	if !ok {
		return false
	}
	_, ok = props[name]
	return ok
}

// Required 返回 parameters.required 列表（缺失时为空）。
func (s Schema) Required() []string {
	raw, ok := s.Parameters["required"].([]interface{})
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if str, ok := v.(string); ok {
			out = append(out, str)
		}
	}
	return out
}

var (
	schemaOnce sync.Once
	schemaMap  map[string]Schema
	schemaErr  error
)

// errBlankName / errDuplicateName 是 schemas.json 自身的结构错误。
// 声明文件坏掉时必须响，而不是让某个 Agent 安静地少一个工具。
var (
	errBlankName = jsonError("schemas.json: 存在 name 为空的条目")
)

type jsonError string

func (e jsonError) Error() string { return string(e) }

type duplicateNameError struct{ name string }

func (e duplicateNameError) Error() string {
	return "schemas.json: 工具名重复出现：" + e.name
}

func errDuplicateName(name string) error { return duplicateNameError{name: name} }

// loadSchemas 解析嵌入的 schemas.json。解析失败时返回错误而不是 panic：
// 调用方（Validate / 装配自检）会把它升级成启动失败或测试失败。
func loadSchemas() (map[string]Schema, error) {
	schemaOnce.Do(func() {
		var entries []Schema
		if err := json.Unmarshal(schemasJSON, &entries); err != nil {
			schemaErr = err
			return
		}
		schemaMap = make(map[string]Schema, len(entries))
		for _, e := range entries {
			if e.Name == "" {
				schemaErr = errBlankName
				return
			}
			if _, dup := schemaMap[e.Name]; dup {
				schemaErr = errDuplicateName(e.Name)
				return
			}
			schemaMap[e.Name] = e
		}
	})
	return schemaMap, schemaErr
}

// GetSchema 按名查找声明。
func GetSchema(name string) (Schema, bool) {
	m, err := loadSchemas()
	if err != nil || m == nil {
		return Schema{}, false
	}
	s, ok := m[name]
	return s, ok
}

// SchemaNames 返回 schemas.json 里的全部名字（排序后）。
func SchemaNames() []string {
	m, err := loadSchemas()
	if err != nil || m == nil {
		return nil
	}
	out := make([]string, 0, len(m))
	for name := range m {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// SchemasError 暴露解析错误，供启动自检与测试断言。
func SchemasError() error {
	_, err := loadSchemas()
	return err
}

// GetOutputSchema 返回工具声明的输出 JSON Schema（schemas.json 的 "output"）。
// ok=false 表示这条声明没有 output（或工具不在 schemas.json 里）。
func GetOutputSchema(name string) (map[string]interface{}, bool) {
	s, ok := GetSchema(name)
	if !ok || s.Output == nil {
		return nil, false
	}
	return s.Output, true
}

// jsonSchemaObject 报告 m 是否是一份可用的 JSON Schema object 声明：
// type=object，且 properties 非空 —— 空 properties 等于告诉生成代码的模型
// "返回的是个你打不开的 dict"，与没声明同样没用。
func jsonSchemaObject(m map[string]interface{}) bool {
	if m == nil {
		return false
	}
	if t, ok := m["type"].(string); !ok || t != "object" {
		return false
	}
	props, ok := m["properties"].(map[string]interface{})
	return ok && len(props) > 0
}

// Description 返回模型可见描述：Spec.Describe 优先（能力降级等动态文案），
// 其次是动态规格自带的 Inline（外部 MCP 工具不在 schemas.json 里），
// 最后才是 schemas.json 的静态文案。
func (s *Spec) Description(deps *Deps) string {
	if s.Describe != nil {
		if d := s.Describe(deps); d != "" {
			return d
		}
	}
	if s.Inline != nil && s.Inline.Description != "" {
		return s.Inline.Description
	}
	if sc, ok := GetSchema(s.Name); ok {
		return sc.Description
	}
	return s.Name
}

// Parameters 返回模型可见的参数 schema。动态规格自带 Inline 时以它为准；
// 都缺失时返回 nil（工具会声称无参数）—— Validate / ValidateDynamic 会把这种情况报成问题。
func (s *Spec) Parameters() map[string]interface{} {
	if s.Inline != nil && s.Inline.Parameters != nil {
		return s.Inline.Parameters
	}
	if sc, ok := GetSchema(s.Name); ok {
		return sc.Parameters
	}
	return nil
}
