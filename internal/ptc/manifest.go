package ptc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"

	"yagent/internal/toolspec"
)

// ValidatorVersion 进 cache_key：校验器口径一变（护栏名单、L 层规则）就 bump 它，
// 让所有旧 state.json 的校验缓存自动失效（§8）。
//
// 缓存里存的是**逐字的诊断**（State.Diagnostics，含 hint），所以诊断文案的改动同样算
// "口径变了"：不 bump 的话，改版前校验过的坏脚本会一直拿到旧 hint（模型反复读到的是
// 上一版的建议），而这恰恰是这次改 hint 想治的痛点。v1 → v2：UnknownResultField 的
// hint 从"字段名清单"变成"字段名: 类型 + ptc_help 指路"。
const ValidatorVersion = "2"

// Manifest 是某次调用里「允许被脚本调用」的工具集合 + 它的规范化哈希。
// Entries 恒按 Name 排序（BuildManifest 的唯一产物形状）。
type Manifest struct {
	Entries []toolspec.PTCatalogEntry
	Hash    string
}

// BuildManifest 按 Name 排序并计算 Hash。
//
// 哈希口径 = sha256(规范化 JSON: name + description + parameters + output)：工具面一变
// （冷工具被 materialize、MCP 工具上线、schema 改字段）哈希就变 → 校验缓存自动失效（§8）。
// 规范化靠「固定字段顺序的 struct + encoding/json 对 map 键排序」保证同面同字节。
func BuildManifest(entries []toolspec.PTCatalogEntry) Manifest {
	sorted := make([]toolspec.PTCatalogEntry, len(entries))
	copy(sorted, entries)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	h := sha256.New()
	for _, e := range sorted {
		payload := struct {
			Name        string                 `json:"name"`
			Description string                 `json:"description,omitempty"`
			Parameters  map[string]interface{} `json:"parameters,omitempty"`
			Output      map[string]interface{} `json:"output,omitempty"`
		}{e.Name, e.Description, e.Parameters, e.Output}
		b, err := json.Marshal(payload)
		if err != nil {
			// schema 里混进不可序列化的值（理论上不会）：退化成只哈希名字，
			// 至少「工具面变了」这件事仍然可检测。
			b = []byte(e.Name)
		}
		h.Write(b)
		h.Write([]byte{'\n'})
	}
	return Manifest{Entries: sorted, Hash: hex.EncodeToString(h.Sum(nil))}
}

// Entry 按名取一条工具声明（Entries 已按名排序，可二分）。
func (m Manifest) Entry(name string) (toolspec.PTCatalogEntry, bool) {
	i := sort.Search(len(m.Entries), func(i int) bool { return m.Entries[i].Name >= name })
	if i < len(m.Entries) && m.Entries[i].Name == name {
		return m.Entries[i], true
	}
	return toolspec.PTCatalogEntry{}, false
}

// Names 返回按名排序的全部工具名（ptc_help 与诊断提示用）。
func (m Manifest) Names() []string {
	out := make([]string, 0, len(m.Entries))
	for _, e := range m.Entries {
		out = append(out, e.Name)
	}
	return out
}

// CacheKey = sha256(contentSHA ‖ manifestHash ‖ ValidatorVersion)（§8）。
// 三个输入任何一个变了都必须重新校验：文件被改、工具面变了、校验口径变了。
func CacheKey(contentSHA, manifestHash string) string {
	sum := sha256.Sum256([]byte(contentSHA + "|" + manifestHash + "|" + ValidatorVersion))
	return hex.EncodeToString(sum[:])
}
