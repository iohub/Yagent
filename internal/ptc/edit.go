package ptc

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/aymanbagabas/go-udiff"
)

// Edit 是一次「唯一命中」的 find/replace（§6）。
type Edit struct {
	Find    string `json:"find"`
	Replace string `json:"replace"`
}

// EditOutcome 是整批编辑的结果。Content 只在全部成功时回填（整批原子）。
type EditOutcome struct {
	Applied int
	Diff    string
	Content string
	Lines   int
}

// maxDiffBytes 是回执 diff 的硬上限（§6 / §12：diff 截断 4 KiB）。
const maxDiffBytes = 4096

// ApplyEdits 按序应用 edits：后一个 find 看到前一个的结果（所以两条 edit 可以接力改同一处）。
// 每个 find 必须恰好命中 1 次：0 次 → NoMatch（Hint 带最近似行号）；>1 次 → AmbiguousMatch
// （Lines 列出全部命中行号，Hint 提示补 3–5 行上下文）。
//
// 整批原子：任何一条失败都不返回内容（调用方也就不会落盘）。
func ApplyEdits(src string, edits []Edit) (EditOutcome, error) {
	original := src
	cur := src
	applied := 0

	for i, e := range edits {
		if e.Find == "" {
			return EditOutcome{}, &Error{
				Code:    CodeInvalid,
				Message: fmt.Sprintf("第 %d 条 edit 的 find 为空", i+1),
				Hint:    "find 必须是一段逐字匹配的原文（不能是空字符串）；replace 可以为空（= 删除）",
			}
		}
		positions := allIndexes(cur, e.Find)
		switch len(positions) {
		case 0:
			line := nearestLine(cur, e.Find)
			return EditOutcome{}, &Error{
				Code:    CodeNoMatch,
				Message: fmt.Sprintf("第 %d 条 edit 的 find 在脚本里没有命中", i+1),
				Hint:    fmt.Sprintf("find 必须逐字匹配（含缩进与空行）；最相近的是第 %d 行：「%s」", line, excerpt(lineText(cur, line))),
			}
		case 1:
			// 唯一命中，继续
		default:
			lines := make([]int, 0, len(positions))
			for _, pos := range positions {
				lines = append(lines, lineOfOffset(cur, pos))
			}
			return EditOutcome{}, &Error{
				Code:    CodeAmbiguousMatch,
				Message: fmt.Sprintf("第 %d 条 edit 的 find 命中了 %d 处（必须恰好 1 处）", i+1, len(positions)),
				Hint:    "给 find 补上 3–5 行上下文（含相邻行与缩进）让它唯一命中",
				Lines:   lines,
			}
		}
		pos := positions[0]
		cur = cur[:pos] + e.Replace + cur[pos+len(e.Find):]
		applied++
	}

	diff := udiff.Unified("a/script.py", "b/script.py", original, cur)
	diff = truncateDiff(diff, maxDiffBytes)
	return EditOutcome{Applied: applied, Diff: diff, Content: cur, Lines: countLines(cur)}, nil
}

// countLines 数行数：`a\nb` 是 2 行，空串是 0 行（与 runner 的 L5 口径一致）。
func countLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

// splitLines 按行切开（与 countLines 同口径：末尾换行不产生空行）。
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

// allIndexes 返回 sub 在 s 里的全部（不重叠）起始字节偏移。
func allIndexes(s, sub string) []int {
	if sub == "" {
		return nil
	}
	var out []int
	for off := 0; off+len(sub) <= len(s); {
		i := strings.Index(s[off:], sub)
		if i < 0 {
			break
		}
		out = append(out, off+i)
		off += i + len(sub)
	}
	return out
}

// lineOfOffset 把字节偏移折算成 1 起行号。
func lineOfOffset(s string, off int) int {
	if off > len(s) {
		off = len(s)
	}
	return 1 + strings.Count(s[:off], "\n")
}

// lineText 取第 line 行（1 起）；越界返回 ""。
func lineText(s string, line int) string {
	lines := strings.Split(s, "\n")
	if line < 1 || line > len(lines) {
		return ""
	}
	return strings.TrimSpace(lines[line-1])
}

// excerpt 把一行截到 ~80 个字符，供 hint 引用。
func excerpt(s string) string {
	r := []rune(strings.TrimSpace(s))
	const max = 80
	if len(r) > max {
		return string(r[:max]) + "…"
	}
	return string(r)
}

// nearestLine 找与 find 最相似的源码行号（NoMatch 的 hint 用）。
// 打分 = 1 - 编辑距离/较长串长度；对 find 的每一行与源码每一行取全局最大。
func nearestLine(src, find string) int {
	lines := strings.Split(src, "\n")
	findLines := strings.Split(strings.TrimSpace(find), "\n")

	best, bestScore := 0, -1.0
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		for _, fraw := range findLines {
			fl := strings.TrimSpace(fraw)
			if fl == "" {
				continue
			}
			// 剪枝：长度差已经大于当前最优的「不相似度」时不可能更好。
			la, lb := utf8.RuneCountInString(line), utf8.RuneCountInString(fl)
			longer := la
			if lb > longer {
				longer = lb
			}
			diffLen := la - lb
			if diffLen < 0 {
				diffLen = -diffLen
			}
			if bestScore >= 0 && float64(diffLen)/float64(longer) > 1-bestScore {
				continue
			}
			score := similarity(fl, line)
			if score > bestScore {
				bestScore, best = score, i+1
			}
		}
	}
	if best == 0 {
		return 1
	}
	return best
}

// similarity = 1 - levenshtein/maxLen（0..1）。
func similarity(a, b string) float64 {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 || len(rb) == 0 {
		return 0
	}
	longer := len(ra)
	if len(rb) > longer {
		longer = len(rb)
	}
	return 1 - float64(levenshtein(ra, rb))/float64(longer)
}

// levenshtein 是经典 DP 编辑距离（行内小串，够用）。
func levenshtein(a, b []rune) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			m := cur[j-1] + 1
			if v := prev[j] + 1; v < m {
				m = v
			}
			if v := prev[j-1] + cost; v < m {
				m = v
			}
			cur[j] = m
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// truncateDiff 把 diff 截到 max 字节以内：按行回退，避免切在多字节字符中间。
func truncateDiff(diff string, max int) string {
	if len(diff) <= max {
		return diff
	}
	const marker = "\n… (diff truncated)"
	cut := max - len(marker)
	if cut < 0 {
		cut = max
	}
	if i := strings.LastIndexByte(diff[:cut], '\n'); i > 0 {
		cut = i
	}
	for cut > 0 && !utf8.RuneStart(diff[cut]) {
		cut--
	}
	return diff[:cut] + marker
}
