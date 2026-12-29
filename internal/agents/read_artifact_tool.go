package agents

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"yagent/internal/agents/director"
	"yagent/internal/artifact"
	"yagent/internal/config"
	"yagent/internal/tokenutil"
)

// 本文件实现"委派返回物分级"第三批次：read_artifact 工具。
// 委派结果超预算被截断落盘为 artifact 后，Director 通过 [Sub-Agent Result]
// 头部的 artifact: 字段拿到 ID，需要细节时按 ID 分页回读全文。
// 错误一律以友好文本返回给 LLM（便于自我纠正），不返回 Go error。
//
// 读路径是流式的：LoadMeta（只读 front-matter 拿 id/agent/line_count）+ WalkBody
// （逐行回调、早停即停），不再把整份正文 Load 进内存、也不再 strings.Split 出
// 百万级行切片。
//
// 分页预算两条路（[artifact] read_max_tokens）：
//   - >0（默认 2000）：token 预算。两阶段 —— ① 用 artifact.EstTokens 的 rune 启发式
//     廉价收集候选（候选体积封顶在 readArtifactMaxCandidateBytes）；② 只对候选整体调
//     tokenutil.EstimateTokens 精确校准，超预算就在行边界上二分砍行（不切断多字节字符）。
//     tokenutil 降级（IsFallback：len/4 对中文约 4 倍低估）时不信任这个估算，改按
//     read_max_tokens 个 rune 的保守上限截断。
//   - ==0：kill switch，退回旧的三个 rune 常量（24000 rune / 单行 4000 rune / 2000 行）。
//
// 两种模式都保留的既有行为：start_line / start_col 的 1-based 坐标与续读提示、
// 「首行始终输出」的防不进展保证、超长单行 4000 rune 截断、末页不输出 [more:...]。

const (
	// readArtifactHardMaxLines 单次返回的行数硬上限：显式 max_lines 会被钳到它；
	// 旧 rune 模式（read_max_tokens=0）不传 max_lines 时也用它兜底。
	// token 模式不传 max_lines 时不设行上限 —— 读多少行只由 token 预算决定。
	readArtifactHardMaxLines = 2000
	// readArtifactMaxReturnRunes 旧 rune 预算（read_max_tokens=0 的回归路径）。
	// 含行号前缀与截断标注；超长单行已有 readArtifactMaxLineRunes 兜底。
	readArtifactMaxReturnRunes = 24000
	// readArtifactMaxLineRunes 单行展示的 rune 上限（超出截断并标注续读坐标）。
	// 两种分页模式共用：token 预算只决定「读多少行」，单行自身的窗口仍是 4000 rune。
	readArtifactMaxLineRunes = 4000
	// readArtifactMaxCandidateBytes 两阶段分页第一阶段候选集的字节硬顶。
	// 为什么要顶：候选整体要送进 tiktoken（第二阶段），用户把 read_max_tokens 调得很大时
	// 没有这一层，候选会长到几十万字节。默认 2000 token 下廉价估算先停（候选 ≤ ~8KB），
	// 碰不到它。
	readArtifactMaxCandidateBytes = 64 * 1024
)

// artifactFallbackProbe 报告 tokenutil 是否已降级为 len/4 估算（并顺带触发编码器的
// 一次性初始化 —— EstimateTokens 的 sync.Once 在它内部，不调就永远看不到 IsFallback）。
// 提成变量是为了让测试能把「保守分支」的整条 handler 路径跑到。
var artifactFallbackProbe = func() bool {
	_ = tokenutil.EstimateTokens("x")
	return tokenutil.IsFallback()
}

// readArtifactTrace 汇总一次 read_artifact 调用的埋点字段。
// **纪律：只记 ID / 计数 / 布尔 / 耗时，正文一个字都不进日志**（正文本就是可能几十万字符的
// 工具输出，写进日志等于把 artifact 落盘的理由又抵消一遍）。
type readArtifactTrace struct {
	id        string
	agent     string
	total     int    // artifact 总行数（0 = 还没读到元数据）
	lines     int    // 本次实际返回的行数
	truncated bool   // 还有没返回的行（预算 / max_lines 截断，末页为 false）
	legacy    bool   // 走的是 read_max_tokens=0 的旧 rune 预算路径
	budget    int    // 生效的 token 预算（legacy 路径为 0）
	err       string // 非空 = 本次没取回正文；值是短原因码，不是错误全文
}

// executeReadArtifact read_artifact 工具 handler。
//
// 埋点：整条路径的唯一出口是 return，所以用 defer 汇聚一条 slog.Debug ——
// 成功/失败、artifact id、实际返回行数、是否被预算截断、耗时。走 Debug 是因为它是每次
// 工具调用一条的常规事件，Info 会按步刷屏。失败时 error 字段只有原因码（不含正文）。
func executeReadArtifact(ctx context.Context, params map[string]interface{}) (interface{}, error) {
	start := time.Now()
	trace := readArtifactTrace{}
	defer func() {
		attrs := []any{
			"artifact_id", trace.id,
			"ok", trace.err == "",
			"lines_returned", trace.lines,
			"total_lines", trace.total,
			"truncated", trace.truncated,
			"legacy_rune_budget", trace.legacy,
			"budget_tokens", trace.budget,
			"duration_ms", time.Since(start).Milliseconds(),
		}
		if trace.agent != "" {
			attrs = append(attrs, "agent", trace.agent)
		}
		if trace.err != "" {
			attrs = append(attrs, "error", trace.err)
		}
		slog.Debug("read_artifact", attrs...)
	}()

	// 1. 参数解析与校验。
	id, _ := params["id"].(string)
	id = strings.TrimSpace(id)
	trace.id = id
	if id == "" {
		trace.err = "invalid_id"
		return readArtifactErrorText("invalid artifact id: (empty)"), nil
	}

	startLine := intParam(params, "start_line", 1)
	if startLine < 1 {
		startLine = 1
	}
	// start_col 是长单行的续读坐标（1-based rune 偏移），只作用于本页第一行（start_line）。
	// 为什么需要它：工具结果多为一行 JSON（list_dir 的 {"count":..,"files":[..]} 正是一行），
	// 写入侧预算闸门截断后给的引用里写着"全文见 artifact"，而 read_artifact 原本把超长单行
	// 钉死在前 readArtifactMaxLineRunes 个 rune 上 —— 尾部永远读不到，那句承诺就落空。
	startCol := intParam(params, "start_col", 1)
	if startCol < 1 {
		startCol = 1
	}
	// 判断是否显式提供了 max_lines（区分未提供与显式提供 0 或负数）
	maxLinesProvided := false
	explicitMaxLines := 0
	if v, ok := params["max_lines"]; ok {
		maxLinesProvided = true
		switch val := v.(type) {
		case float64:
			explicitMaxLines = int(val)
		case int:
			explicitMaxLines = val
		}
	}

	// 2. projectID：与 FinalizeResult 落盘时的计算方式同源（同一 projectPathProvider）。
	projectID := director.ComputeProjectID(currentProjectPath())
	store := artifact.DefaultStore()

	// 3. 只读元数据（front-matter），不把整份正文 Load 进内存；Agent 等字段填头部展示行。
	meta, err := store.LoadMeta(projectID, id)
	if err != nil {
		trace.err = "load_meta_failed"
		return readArtifactLoadError(id, err), nil
	}
	trace.agent = meta.Agent
	total := meta.LineCount
	if total <= 0 {
		// front-matter 缺 line_count（残缺/手写文件）：回退统计，口径与 strings.Split 一致
		// （空文本算 1 行、尾随换行多算一个末尾空行）。
		if total, err = store.TotalLines(projectID, id); err != nil {
			trace.err = "total_lines_failed"
			return readArtifactLoadError(id, err), nil
		}
	}
	trace.total = total

	if startLine > total {
		// start_line 越界：空正文 + 友好提示，不 panic。
		trace.err = "start_line_out_of_range"
		var b strings.Builder
		fmt.Fprintf(&b, "artifact %s | agent: %s | %d lines | showing nothing\n", meta.ID, meta.Agent, total)
		fmt.Fprintf(&b, "start_line=%d exceeds total lines (%d). Retry with a start_line between 1 and %d.",
			startLine, total, total)
		return b.String(), nil
	}

	// 4. 分页预算：[artifact] read_max_tokens（默认 2000）；0 = 退回旧 rune 行为。
	budget, legacy, err := resolveReadArtifactBudget(config.GlobalArtifact().ReadMaxTokens)
	if err != nil {
		trace.err = "bad_budget"
		return readArtifactErrorText("read_artifact failed: " + err.Error()), nil
	}
	trace.budget, trace.legacy = budget, legacy

	// 显式 max_lines 是额外的行数上限（与 token 预算取更小者），钳到 [1, 2000]；
	// 未提供或无效值时：legacy 模式沿用「剩余行数封顶 2000」，token 模式不设行上限。
	lineCap := 0
	if maxLinesProvided && explicitMaxLines >= 1 {
		lineCap = explicitMaxLines
		if lineCap > readArtifactHardMaxLines {
			lineCap = readArtifactHardMaxLines
		}
	} else if legacy {
		lineCap = readArtifactHardMaxLines
	}

	// 行号宽度按总行数右对齐（read_file 风格）。
	width := len(strconv.Itoa(total))

	// 第二阶段的度量：正常是 tiktoken token 数；降级后改按 rune 数。
	var measure func(string) int
	if !legacy {
		measure = artifactPageMeasure(artifactFallbackProbe())
	}

	// 5. 流式逐行收集候选（WalkBody：回调返回 false 早停，剩余正文不会被读进内存）。
	var (
		rendered     []string
		cheapEst     int // 第一阶段的 rune 启发式估算（token 口径）
		candBytes    int
		runesUsed    int // 旧 rune 预算的累计（read_max_tokens=0 路径）
		cancelErr    error
		colExceeded  bool
		colN, colLen int
		// 首行的原始 rune 与起始列：首行自身超预算时要按更窄的窗口重渲染。
		firstLineRunes []rune
		firstLineCol   = startCol
	)
	walkErr := store.WalkBody(projectID, id, func(lineNo int, line string) bool {
		// ctx 取消：每行都查，长 artifact 翻页时不必把整份扫完。
		if err := ctx.Err(); err != nil {
			cancelErr = err
			return false
		}
		if lineNo < startLine {
			return true
		}
		if lineCap > 0 && lineNo-startLine >= lineCap {
			return false
		}
		lineRunes := []rune(line)
		// start_col 只认本页第一行：翻页靠 start_line，续读长行靠 start_col。
		col := 1
		if lineNo == startLine {
			col = startCol
			if col > 1 && col > len(lineRunes) {
				// 越界给可操作提示，不静默返回空正文。
				// 注意只在 col>1 时判：空行的 len 是 0，col==1 是它的正常起点。
				colExceeded, colN, colLen = true, lineNo, len(lineRunes)
				return false
			}
		}
		out := renderArtifactLine(lineNo, width, lineRunes, col, readArtifactMaxLineRunes)
		if legacy {
			// 旧 rune 预算：第一行始终输出，后续行超预算即停（与改造前逐字同义）。
			lineOutRunes := len([]rune(out))
			if runesUsed > 0 && runesUsed+lineOutRunes > readArtifactMaxReturnRunes {
				return false
			}
			rendered = append(rendered, out)
			runesUsed += lineOutRunes
			return true
		}
		// 第一阶段（廉价定位）：rune 启发式累计，候选体积封顶。
		est := artifact.EstTokens(out)
		if len(rendered) == 0 {
			// 首行始终收集（防不进展保证），即便它自己就超预算 —— 第二阶段会再收缩它。
			rendered = append(rendered, out)
			firstLineRunes = lineRunes
			cheapEst += est
			candBytes += len(out)
			return true
		}
		if cheapEst+est > budget || candBytes+len(out) > readArtifactMaxCandidateBytes {
			return false
		}
		rendered = append(rendered, out)
		cheapEst += est
		candBytes += len(out)
		return true
	})
	switch {
	case walkErr != nil:
		trace.err = "walk_failed"
		return readArtifactLoadError(id, walkErr), nil
	case cancelErr != nil:
		// 取消是调用方的事，不是 artifact 的事：handler 契约仍然不返回 Go error，但写清
		// 原因，模型不会把取消误当成分页失败而在同一坐标上原地重试。
		trace.err = "canceled"
		return readArtifactErrorText(fmt.Sprintf("read_artifact canceled: %v", cancelErr)), nil
	case colExceeded:
		trace.err = "start_col_out_of_range"
		var b strings.Builder
		fmt.Fprintf(&b, "artifact %s | agent: %s | %d lines | showing nothing\n", meta.ID, meta.Agent, total)
		fmt.Fprintf(&b, "start_col=%d exceeds line %d length (%d runes). Retry with start_col between 1 and %d.",
			startCol, colN, colLen, colLen)
		return b.String(), nil
	case len(rendered) == 0:
		// front-matter 的 line_count 与实际正文对不上（手改/残缺文件）：正文里根本没有这一行。
		// 不静默返回空正文（showing 1-0），给与越界同形的可操作提示。
		trace.err = "empty_page"
		var b strings.Builder
		fmt.Fprintf(&b, "artifact %s | agent: %s | %d lines | showing nothing\n", meta.ID, meta.Agent, total)
		fmt.Fprintf(&b, "start_line=%d exceeds total lines (%d). Retry with a start_line between 1 and %d.",
			startLine, total, total)
		return b.String(), nil
	}

	// 6. 第二阶段（精确校准）：只对候选整体调一次度量；超预算就在行边界上二分砍行。
	// 行边界二分不会切断多字节字符（compression 的字节域二分不适用于这里）。
	if !legacy {
		k := fitRenderedLines(measure, rendered, budget)
		rendered = rendered[:k]
		if k == 1 && measure(rendered[0]) > budget {
			// 首行自身超预算：按 rune 窗口收缩它，至少 1 个 rune（坐标必然前进）。
			rendered[0] = shrinkArtifactFirstLine(startLine, width, firstLineRunes, firstLineCol, measure, budget)
		}
	}

	// 7. 拼装：头部 + 正文 + 尾部（末页不输出 [more:...]）。
	actualEnd := startLine + len(rendered) - 1
	var b strings.Builder
	fmt.Fprintf(&b, "artifact %s | agent: %s | %d lines | showing %d-%d\n",
		meta.ID, meta.Agent, total, startLine, actualEnd)
	for _, lineOut := range rendered {
		fmt.Fprint(&b, lineOut)
	}
	if remaining := total - actualEnd; remaining > 0 {
		fmt.Fprintf(&b, "[more: %d lines left; continue with start_line=%d]", remaining, actualEnd+1)
	}
	// 埋点收尾：实际返回行数 + 是否还有剩余（预算/max_lines 截断都表现在这里）。
	trace.lines = len(rendered)
	trace.truncated = actualEnd < total
	return b.String(), nil
}

// resolveReadArtifactBudget 把 [artifact] read_max_tokens 解释成 (token 预算, 是否旧 rune 模式)。
//   - 0  → 旧 rune 行为（kill switch）
//   - >0 → token 预算
//   - <0 → 错误：连一个 rune 都容不下的预算，显式报错，绝不静默返回空正文
func resolveReadArtifactBudget(readMaxTokens int) (budget int, legacy bool, err error) {
	switch {
	case readMaxTokens == 0:
		return 0, true, nil
	case readMaxTokens < 0:
		return 0, false, fmt.Errorf(
			"token budget too small (read_max_tokens=%d) to fit a single rune; set read_max_tokens >= 1, or 0 for the legacy rune budget",
			readMaxTokens)
	default:
		return readMaxTokens, false, nil
	}
}

// artifactPageMeasure 决定 token 分页第二阶段的度量口径：
//   - 正常：tokenutil.EstimateTokens（tiktoken cl100k_base 的 token 数）；
//   - 降级（tokenutil.IsFallback）：不信任 len/4 估算（对中文约 4 倍低估），改按 rune 计数 ——
//     预算的数值直接当 rune 上限用（read_max_tokens 个 rune），是保守方向。
func artifactPageMeasure(fallback bool) func(string) int {
	if fallback {
		return utf8.RuneCountInString
	}
	return tokenutil.EstimateTokens
}

// fitRenderedLines 在行边界上二分，返回预算内可保留的最大行数（至少 1：首行始终输出）。
// measure 随行数单调不减（token 估算与 rune 计数都满足），二分因此成立。
// 连第一行自身都超预算时返回 1 —— 首行保证优先于预算，由调用方收缩首行窗口。
func fitRenderedLines(measure func(string) int, lines []string, budget int) int {
	if len(lines) == 0 {
		return 0
	}
	if measure(strings.Join(lines, "")) <= budget {
		return len(lines)
	}
	if measure(lines[0]) > budget {
		return 1
	}
	lo, hi := 1, len(lines)-1 // lines[:1] 在预算内，lines[:len] 不在
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if measure(strings.Join(lines[:mid], "")) <= budget {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
}

// shrinkArtifactFirstLine 在首行自身超预算时，按 rune 窗口二分把它收缩到预算内；
// 至少展示 1 个 rune（连 1 个 rune 都装不下时仍然输出它 —— 首行保证优先于预算，
// 坐标必须前进，否则模型会卡在同一坐标上打转）。没有可展示 rune（空行）时原样返回。
func shrinkArtifactFirstLine(n, width int, lineRunes []rune, col int, measure func(string) int, budget int) string {
	remaining := len(lineRunes) - (col - 1)
	if remaining < 1 {
		return renderArtifactLine(n, width, lineRunes, col, readArtifactMaxLineRunes)
	}
	hi := remaining
	if hi > readArtifactMaxLineRunes {
		hi = readArtifactMaxLineRunes
	}
	best := 1
	for lo := 1; lo <= hi; {
		mid := (lo + hi) / 2
		if measure(renderArtifactLine(n, width, lineRunes, col, mid)) <= budget {
			best = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return renderArtifactLine(n, width, lineRunes, col, best)
}

// renderArtifactLine 渲染一行（行号前缀 + 截断标注 + 续读提示，结尾 '\n'）。
//
//	n: 1-based 行号；width: 行号右对齐宽度
//	lineRunes: 整行 rune（不含 '\n'）
//	col: 1-based 起始 rune 列（只有本页第一行可能 >1）
//	displayRunes: 本行最多展示的 rune 数（正常恒为 readArtifactMaxLineRunes；首行预算不足时更小）
//
// 输出形态与老实现逐字一致：
//
//	正常行          "%*d: <line>\n"
//	超长行（col=1） "%*d: <前 N rune> ... [line %d truncated, %d runes total] [continue with start_line=%d start_col=%d]\n"
//	续读行（col>1） "%*d: <第 col..N rune> ... [line %d runes %d-%d of %d] [continue with start_line=%d start_col=%d]\n"
func renderArtifactLine(n, width int, lineRunes []rune, col, displayRunes int) string {
	from := col - 1
	if from < 0 {
		from = 0
	}
	if from > len(lineRunes) {
		from = len(lineRunes)
	}
	to := from + displayRunes
	if to > len(lineRunes) {
		to = len(lineRunes)
	}
	truncated := to < len(lineRunes)
	if col <= 1 && !truncated {
		return fmt.Sprintf("%*d: %s\n", width, n, string(lineRunes))
	}
	var b strings.Builder
	if col <= 1 {
		fmt.Fprintf(&b, "%*d: %s ... [line %d truncated, %d runes total]",
			width, n, string(lineRunes[:to]), n, len(lineRunes))
	} else {
		fmt.Fprintf(&b, "%*d: %s ... [line %d runes %d-%d of %d]",
			width, n, string(lineRunes[from:to]), n, from+1, to, len(lineRunes))
	}
	if truncated {
		fmt.Fprintf(&b, " [continue with start_line=%d start_col=%d]", n, to+1)
	}
	b.WriteString("\n")
	return b.String()
}

// readArtifactLoadError 把 LoadMeta / TotalLines / WalkBody 的错误映射成既有错误文本
// （模型可自纠），措辞与改造前逐字一致。
func readArtifactLoadError(id string, err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "invalid artifact id"):
		// artifact 包 ID 白名单校验失败（含路径穿越尝试）。
		return readArtifactErrorText("invalid artifact id: " + id)
	case errors.Is(err, fs.ErrNotExist):
		// artifact 包用 %w 包装 os.Open 错误，errors.Is 可穿透检测 not-found。
		return readArtifactErrorText("artifact not found: " + id)
	default:
		return readArtifactErrorText(fmt.Sprintf("read_artifact failed: %v", err))
	}
}

// intParam 从 params 取整型参数：LLM 经 JSON 调用时数字反序列化为 float64；
// 兼容 int 直传（程序化调用路径），其余类型回退默认值。
func intParam(params map[string]interface{}, key string, def int) int {
	switch v := params[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	default:
		return def
	}
}

// readArtifactErrorText 错误文本统一格式：错误说明 + 自我纠正提示。
func readArtifactErrorText(msg string) string {
	return msg + "\n请核对委派结果头部中的 artifact id（[Sub-Agent Result] 头部的 artifact: 字段）。"
}
