package agents

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"yagent/internal/agents/director"
	"yagent/internal/artifact"
	"yagent/internal/config"
)

// 本文件实现 search_artifact 工具：在 artifact 正文里做字面量搜索。
//
// 动机：search_by_regex 只对 Director/Repo/Coding/DevOps 可见（依赖 Repo 侧 rg
// 执行器），Chat / Browser 没有内容搜索能力；而 artifact（委派结果、超预算工具
// 输出的落盘全文）恰恰是它们最需要回读的东西。search_artifact 只用 artifact.Store
// 的流式接口（List + WalkBody），六个 Agent 面都拿得到（Available = d.HasBoard()）。
//
// 与 read_artifact 的坐标对齐：输出的行号与 read_artifact 的 start_line 是同一套
// 1-based 行号（都来自 WalkBody），模型拿到命中行号可以直接
// read_artifact(id=..., start_line=...) 接力细读。
//
// 错误一律以友好文本返回（便于模型自纠），不返回 Go error —— 与 read_artifact 同约。

const (
	// searchArtifactMatchCap 单次返回的命中条数上限（与 tools 层 maxGrepMatches 对齐：200）。
	// 触顶即停并在尾部给出「还有更多」的可操作提示。
	searchArtifactMatchCap = 200
	// searchArtifactDefaultContextLines 命中前后默认展示的上下文行数。
	searchArtifactDefaultContextLines = 2
	// searchArtifactMaxContextLines context_lines 的上限（超出夹到它，负值按 0）。
	searchArtifactMaxContextLines = 5
	// searchArtifactMaxLineRunes 单行展示的 rune 上限：超长单行（工具结果常常是一行
	// 巨型 JSON）只取前 N rune 并注明截断，否则一行就够把整个预算吃光。
	searchArtifactMaxLineRunes = 500
)

// searchArtifactLine 一条要展示的行（命中行或上下文行）。
type searchArtifactLine struct {
	lineNo int
	match  bool
	text   string
}

// searchArtifactBlock 单个 artifact 的命中块（按块渲染成一段文本）。
type searchArtifactBlock struct {
	id    string
	total int // 该 artifact 内的命中总数
	lines []searchArtifactLine
}

// searchArtifactTrace 汇总一次 search_artifact 调用的埋点字段。
// **纪律：只记检索词、计数、布尔与耗时 —— 命中行的正文一个字都不进日志**
// （那些行就是被搜的 artifact 正文本身）。
type searchArtifactTrace struct {
	query        string // 已截到 searchArtifactQueryLogRunes 个 rune
	id           string // 限定了单份 artifact 时才非空
	scannedArts  int
	scannedLines int
	matches      int
	truncated    bool // 命中上限或 token 预算截断
	budgetTrunc  bool
	err          string // 非空 = 本次调用失败；值是短原因码
}

// searchArtifactQueryLogRunes 是检索词进日志的最长 rune 数：超过就截断加省略号。
// 80 rune 够看清"搜了什么"，又不至于让一条日志被模型贴进来的长串撑爆。
const searchArtifactQueryLogRunes = 80

// truncateSearchArtifactQuery 把检索词裁到日志预算内（不切断多字节字符）。
func truncateSearchArtifactQuery(q string) string {
	runes := []rune(q)
	if len(runes) <= searchArtifactQueryLogRunes {
		return q
	}
	return string(runes[:searchArtifactQueryLogRunes]) + "…"
}

// executeSearchArtifact search_artifact 工具 handler。
//
// 埋点：唯一出口是 return，故用 defer 汇聚一条 slog.Debug —— query（截断后）、
// 扫描 artifact 数、扫描行数、命中数、是否截断、耗时。Debug 级别：每次工具调用一条，
// Info 会按步刷屏；日志里没有正文。
func executeSearchArtifact(ctx context.Context, params map[string]interface{}) (interface{}, error) {
	start := time.Now()
	var trace searchArtifactTrace
	defer func() {
		attrs := []any{
			"query", trace.query,
			"ok", trace.err == "",
			"artifacts_scanned", trace.scannedArts,
			"lines_scanned", trace.scannedLines,
			"matches", trace.matches,
			"truncated", trace.truncated,
			"budget_truncated", trace.budgetTrunc,
			"duration_ms", time.Since(start).Milliseconds(),
		}
		if trace.id != "" {
			attrs = append(attrs, "artifact_id", trace.id)
		}
		if trace.err != "" {
			attrs = append(attrs, "error", trace.err)
		}
		slog.Debug("search_artifact", attrs...)
	}()

	// 1. 参数解析与校验。query 是字面量（不分词、不正则），只裁首尾空白判空。
	query := strings.TrimSpace(stringParam(params, "query"))
	trace.query = truncateSearchArtifactQuery(query)
	if query == "" {
		trace.err = "empty_query"
		return searchArtifactErrorText("query is required: search_artifact needs a non-empty literal string"), nil
	}
	contextLines := intParam(params, "context_lines", searchArtifactDefaultContextLines)
	if contextLines < 0 {
		contextLines = 0
	}
	if contextLines > searchArtifactMaxContextLines {
		contextLines = searchArtifactMaxContextLines
	}
	id := strings.TrimSpace(stringParam(params, "id"))
	trace.id = id

	// 2. projectID 与 read_artifact / FinalizeResult 同源；store 每次重读
	//    YAGENT_ARTIFACT_ROOT（DefaultStore），测试可 t.Setenv 隔离。
	projectID := director.ComputeProjectID(currentProjectPath())
	store := artifact.DefaultStore()

	// 3. 待扫描集合：指定 id 时只扫这一份（LoadMeta 同时完成 id 白名单与存在性校验，
	//    错误映射复用 read_artifact 的措辞）；否则 List 出项目全部 artifact（新→旧）。
	var metas []artifact.Artifact
	if id != "" {
		meta, err := store.LoadMeta(projectID, id)
		if err != nil {
			trace.err = "load_meta_failed"
			return readArtifactLoadError(id, err), nil
		}
		meta.FullText = ""
		metas = append(metas, meta)
	} else {
		list, err := store.List(projectID)
		if err != nil {
			trace.err = "list_failed"
			return searchArtifactErrorText(fmt.Sprintf("search_artifact failed: %v", err)), nil
		}
		metas = list
	}

	needle := strings.ToLower(query)
	var (
		blocks       []searchArtifactBlock
		scannedArts  int
		scannedLines int
		totalMatches int
		moreMatches  bool // 触到 200 上限后仍发现新命中
		capHitID     string
		cancelErr    error
	)

	// 4. 逐 artifact（时间倒序）流式扫描；每个 artifact 内按行号升序。
	for _, meta := range metas {
		if moreMatches || cancelErr != nil {
			break
		}
		scannedArts++
		blk := searchArtifactBlock{id: meta.ID}
		seen := map[int]bool{}     // 行号 → 已进 blk.lines（去重）
		idxByLine := map[int]int{} // 行号 → blk.lines 下标（原地升级命中标记）
		var recent []searchArtifactLine
		pending := 0

		walkErr := store.WalkBody(projectID, meta.ID, func(lineNo int, line string) bool {
			// ctx 取消：每行都查，跨全部 artifact 的长扫描不必把剩余内容读完。
			if err := ctx.Err(); err != nil {
				cancelErr = err
				return false
			}
			scannedLines++
			if strings.Contains(strings.ToLower(line), needle) {
				if totalMatches >= searchArtifactMatchCap {
					// 已到命中上限：只探测「还有没有更多」，用于决定截断提示。
					moreMatches = true
					capHitID = meta.ID
					return false
				}
				// 命中：先把前文（recent 环形窗口）补进展示集合，再落本行。
				for _, r := range recent {
					if !seen[r.lineNo] {
						seen[r.lineNo] = true
						idxByLine[r.lineNo] = len(blk.lines)
						blk.lines = append(blk.lines, searchArtifactLine{lineNo: r.lineNo, text: r.text})
					}
				}
				recent = nil
				if idx, ok := idxByLine[lineNo]; ok {
					// 本行之前已作为别的命中的后文上下文出现过：原地升级成命中行，
					// 同一行只输出一次（去重）。
					blk.lines[idx].match = true
				} else {
					seen[lineNo] = true
					idxByLine[lineNo] = len(blk.lines)
					blk.lines = append(blk.lines, searchArtifactLine{lineNo: lineNo, match: true, text: line})
				}
				blk.total++
				totalMatches++
				pending = contextLines
				if totalMatches >= searchArtifactMatchCap {
					capHitID = meta.ID
				}
				return true
			}
			// 非命中行：命中之后的 contextLines 行作为后文上下文展示；
			// 其余行进 recent 环形窗口，等下一个命中来时充当它的前文。
			if pending > 0 {
				if !seen[lineNo] {
					seen[lineNo] = true
					blk.lines = append(blk.lines, searchArtifactLine{lineNo: lineNo, text: line})
				}
				pending--
				return true
			}
			if contextLines > 0 {
				recent = append(recent, searchArtifactLine{lineNo: lineNo, text: line})
				if len(recent) > contextLines {
					recent = recent[len(recent)-contextLines:]
				}
			}
			return true
		})
		if walkErr != nil {
			// 单个 artifact 读失败（坏文件 / 中途 I/O 错误）：跳过它，不整体失败。
			totalMatches -= blk.total
			continue
		}
		if blk.total > 0 {
			sort.Slice(blk.lines, func(i, j int) bool { return blk.lines[i].lineNo < blk.lines[j].lineNo })
			blocks = append(blocks, blk)
		}
	}

	if cancelErr != nil {
		trace.err = "canceled"
		trace.scannedArts, trace.scannedLines, trace.matches = scannedArts, scannedLines, totalMatches
		return searchArtifactErrorText(fmt.Sprintf("search_artifact canceled: %v", cancelErr)), nil
	}
	// 扫描阶段的落点先记进埋点：命中的算成功（ok=true），"0 命中"也是一种结果。
	trace.scannedArts, trace.scannedLines, trace.matches = scannedArts, scannedLines, totalMatches
	trace.truncated = moreMatches
	if totalMatches == 0 {
		return fmt.Sprintf("no matches for %q (searched %d artifacts, %d lines)", query, scannedArts, scannedLines), nil
	}

	// 5. 渲染 + token 预算（[artifact] search_max_tokens）。
	//    0 = 关闭预算（只受 200 命中上限保护）；
	//    正数 = 整份返回的 token 预算（含块头/块尾提示；tokenutil 降级时按 rune 计数，
	//    与 read_artifact 的 artifactPageMeasure 同一套口径）。
	budget := config.GlobalArtifact().SearchMaxTokens
	measure := artifactPageMeasure(artifactFallbackProbe())

	var (
		out             strings.Builder
		used            int
		budgetTruncated bool
		truncatedID     string
		emitted         bool
	)
	for _, blk := range blocks {
		lines := make([]string, len(blk.lines))
		for i, ln := range blk.lines {
			lines[i] = renderSearchArtifactLine(ln, searchArtifactMaxLineRunes)
		}
		headerFor := func(shown int) string {
			return fmt.Sprintf("artifact %s | matches: %d | showing 1-%d\n", blk.id, blk.total, shown)
		}
		footer := fmt.Sprintf("继续: read_artifact(id=\"%s\", start_line=%d)\n", blk.id, blk.lines[0].lineNo)
		// header 开销按「展示全部命中」算（数字长度差几个字符，偏保守）。
		headerCost := measure(headerFor(blk.total))
		footerCost := measure(footer)

		fitted := 0
		for i, s := range lines {
			c := measure(s)
			if budget > 0 && used+headerCost+footerCost+c > budget {
				budgetTruncated = true
				truncatedID = blk.id
				break
			}
			used += c
			fitted = i + 1
		}
		if fitted == 0 {
			budgetTruncated = true
			truncatedID = blk.id
			if emitted {
				break // 预算耗尽：后面的块不再输出
			}
			// 首块保证进展：即便第一行就超预算也至少输出到第一条命中行
			// （同 read_artifact 的「首行始终输出」——否则模型拿到空正文无从下手）。
			fitted = 1
			for i, ln := range blk.lines {
				if ln.match {
					fitted = i + 1
					break
				}
			}
			for i := 0; i < fitted; i++ {
				used += measure(lines[i])
			}
		}
		shown := 0
		for i := 0; i < fitted; i++ {
			if blk.lines[i].match {
				shown++
			}
		}
		out.WriteString(headerFor(shown))
		for i := 0; i < fitted; i++ {
			out.WriteString(lines[i])
		}
		out.WriteString(footer)
		out.WriteString("\n")
		used += headerCost + footerCost
		emitted = true
		if fitted < len(lines) {
			break // 本块被预算截断，后续块不再尝试
		}
	}

	// 6. 尾部提示：命中上限 / token 预算截断，都带可操作的下一步指引。
	if moreMatches {
		fmt.Fprintf(&out, "[more matches not shown: reached the %d-match cap; narrow query or pass id=%s]\n",
			searchArtifactMatchCap, capHitID)
	}
	if budgetTruncated {
		idHint := truncatedID
		if idHint == "" {
			idHint = blocks[0].id
		}
		fmt.Fprintf(&out, "[truncated: search output hit the [artifact] search_max_tokens budget (%d tokens); narrow query, pass id=%s, or lower context_lines]\n",
			budget, idHint)
	}
	// 埋点收尾：两种截断（命中上限 / token 预算）都算 truncated，预算那一种再单独标出来。
	trace.truncated = moreMatches || budgetTruncated
	trace.budgetTrunc = budgetTruncated
	return out.String(), nil
}

// renderSearchArtifactLine 渲染一行：命中行 `> L120: ...`，上下文行 `  L121: ...`。
// 行号是 1-based、与 read_artifact 的 start_line 同一坐标（都来自 WalkBody）。
func renderSearchArtifactLine(ln searchArtifactLine, maxRunes int) string {
	prefix := "  "
	if ln.match {
		prefix = "> "
	}
	return fmt.Sprintf("%sL%d: %s\n", prefix, ln.lineNo, truncateSearchArtifactText(ln.text, maxRunes))
}

// truncateSearchArtifactText 把单行截到 maxRunes 个 rune（不切断多字节字符），
// 截断时注明原始 rune 数，提示模型用 read_artifact 细读该行。
func truncateSearchArtifactText(text string, maxRunes int) string {
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	return string(runes[:maxRunes]) + fmt.Sprintf(" ... [line truncated, %d runes total]", len(runes))
}

// searchArtifactErrorText 错误文本统一格式：错误说明 + 自我纠正提示。
func searchArtifactErrorText(msg string) string {
	return msg + "\n请检查参数后重试：query 是非空字面量字符串；id 取自委派结果头部或 list_notes 的 artifact ids。"
}
