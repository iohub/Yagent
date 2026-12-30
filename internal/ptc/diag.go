package ptc

import (
	"encoding/json"
	"sort"
)

// Issue 是一条 PTC 诊断（与 runner 的 issues[] 逐字段对齐，§8）。
type Issue struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Line    int    `json:"line"`
	Col     int    `json:"col"`
	Hint    string `json:"hint"`
}

// Diagnostics 是预算之内的一组诊断 + 被截掉的条数。
type Diagnostics struct {
	Issues []Issue `json:"issues"`
	Elided int     `json:"elided,omitempty"`
}

// BudgetIssues 按 line（再按 col）稳定排序后截断：条数上限 maxCount、字节上限 maxBytes
// （按 json.Marshal 后的字节数估算，与 runner 的 truncate_issues 同一口径）。
// 超出的条目计入 Elided。maxCount/maxBytes <= 0 表示不限。
func BudgetIssues(issues []Issue, maxCount, maxBytes int) Diagnostics {
	if len(issues) == 0 {
		return Diagnostics{}
	}
	sorted := make([]Issue, len(issues))
	copy(sorted, issues)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Line != sorted[j].Line {
			return sorted[i].Line < sorted[j].Line
		}
		return sorted[i].Col < sorted[j].Col
	})

	d := Diagnostics{}
	used := 0
	for _, it := range sorted {
		if maxCount > 0 && len(d.Issues) >= maxCount {
			d.Elided++
			continue
		}
		size := len(marshalIssue(it))
		// 第一条无论如何保留：maxBytes 比单条诊断还小时也不该给出「0 条诊断」。
		if maxBytes > 0 && len(d.Issues) > 0 && used+size > maxBytes {
			d.Elided++
			continue
		}
		d.Issues = append(d.Issues, it)
		used += size
	}
	return d
}

func marshalIssue(it Issue) []byte {
	b, err := json.Marshal(it)
	if err != nil {
		return nil
	}
	return b
}
