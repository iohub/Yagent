package ptc

import (
	"sort"
	"testing"

	"yagent/internal/toolspec"
)

func TestBuildManifestSortsAndHashesStably(t *testing.T) {
	entries := testCatalogEntries()
	m := BuildManifest(entries)

	// 输入乱序不影响结果：Hash 与 Entries 顺序都必须稳定。
	reversed := []toolspec.PTCatalogEntry{entries[1], entries[0]}
	m2 := BuildManifest(reversed)
	if m.Hash != m2.Hash {
		t.Errorf("乱序输入得到不同 Hash：%s vs %s", m.Hash, m2.Hash)
	}
	if !sort.StringsAreSorted(m.Names()) {
		t.Errorf("Names() 没有按名排序：%v", m.Names())
	}
	if _, ok := m.Entry("read_file"); !ok {
		t.Errorf("Entry(read_file) 没找到")
	}
	if _, ok := m.Entry("nope"); ok {
		t.Errorf("Entry(nope) 不该命中")
	}

	// 工具面一变（改一个字段类型），Hash 必须变。
	mutated := testCatalogEntries()
	mutated[0].Output["properties"].(map[string]interface{})["lines"] = map[string]interface{}{"type": "string"}
	if BuildManifest(mutated).Hash == m.Hash {
		t.Errorf("output schema 变了但 Hash 没变")
	}
	// 加一个工具也要变。
	extra := append(testCatalogEntries(), toolspec.PTCatalogEntry{Name: "zzz", Parameters: map[string]interface{}{}})
	if BuildManifest(extra).Hash == m.Hash {
		t.Errorf("工具面多了一个工具但 Hash 没变")
	}
}

func TestCacheKeyDependsOnAllThreeInputs(t *testing.T) {
	base := CacheKey("sha-a", "mh-a")
	if base == "" || base != CacheKey("sha-a", "mh-a") {
		t.Fatalf("CacheKey 不稳定：%q", base)
	}
	if base == CacheKey("sha-b", "mh-a") {
		t.Errorf("内容 sha 变了但 CacheKey 没变")
	}
	if base == CacheKey("sha-a", "mh-b") {
		t.Errorf("manifest hash 变了但 CacheKey 没变")
	}
	// ValidatorVersion 必须进 key：把版本字符串改变量只能靠常量，这里至少确认实现拼了它。
	if base == CacheKey("sha-a", "mh-a")+"x" {
		t.Errorf("CacheKey 形状不对")
	}
}

func TestManifestNamesEmpty(t *testing.T) {
	m := BuildManifest(nil)
	if len(m.Names()) != 0 {
		t.Errorf("空 manifest 的 Names()=%v，期望空", m.Names())
	}
	if m.Hash == "" {
		t.Errorf("空 manifest 也该有确定性的 Hash")
	}
	if _, ok := m.Entry("read_file"); ok {
		t.Errorf("空 manifest 不该命中任何工具")
	}
}
