package agents

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"

	"yagent/internal/agents/director"
	"yagent/internal/artifact"
)

// 本文件实现"委派返回物分级"第三批次：read_artifact 工具。
// 委派结果超预算被截断落盘为 artifact 后，Director 通过 [Sub-Agent Result]
// 头部的 artifact: 字段拿到 ID，需要细节时按 ID 分页回读全文。
// 错误一律以友好文本返回给 LLM（便于自我纠正），不返回 Go error。

const (
	// readArtifactHardMaxLines 单次返回的行数硬上限（超出钳制到该值）。
	readArtifactHardMaxLines = 2000
	// readArtifactMaxReturnRunes 单次返回的总 rune 数预算（含行号前缀与截断标注）。
	// 超出预算提前截断，防止单次返回爆量；超长单行已有 readArtifactMaxLineRunes 兜底。
	// 该预算 > readArtifactMaxLineRunes，保证至少能输出 1 行。
	readArtifactMaxReturnRunes = 24000
	// readArtifactMaxLineRunes 单行展示的 rune 上限（超出截断并标注）。
	readArtifactMaxLineRunes = 4000
)

// executeReadArtifact read_artifact 工具 handler。
func executeReadArtifact(ctx context.Context, params map[string]interface{}) (interface{}, error) {
	// 1. 参数解析与校验。
	id, _ := params["id"].(string)
	id = strings.TrimSpace(id)
	if id == "" {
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
	var v interface{}
	if v, maxLinesProvided = params["max_lines"]; maxLinesProvided {
		switch val := v.(type) {
		case float64:
			explicitMaxLines = int(val)
		case int:
			explicitMaxLines = val
		}
	}

	// 2. projectID：与 FinalizeResult 落盘时的计算方式同源（同一 projectPathProvider）。
	projectID := director.ComputeProjectID(currentProjectPath())

	// 3. Load（而非 LoadFullText）：需 Agent 等元信息填充头部展示行。
	art, err := artifact.DefaultStore().Load(projectID, id)
	if err != nil {
		msg := err.Error()
		switch {
		case strings.Contains(msg, "invalid artifact id"):
			// artifact 包 ID 白名单校验失败（含路径穿越尝试）。
			return readArtifactErrorText("invalid artifact id: " + id), nil
		case errors.Is(err, fs.ErrNotExist):
			// Load 用 %w 包装 os.ReadFile 错误，errors.Is 可穿透检测 not-found。
			return readArtifactErrorText("artifact not found: " + id), nil
		default:
			return readArtifactErrorText(fmt.Sprintf("read_artifact failed: %v", err)), nil
		}
	}

	// 4. 按 \n 切行（保留行结构）+ 应用 start_line/max_lines 分页。
	lines := strings.Split(art.FullText, "\n")
	total := len(lines)

	if startLine > total {
		// start_line 越界：空正文 + 友好提示，不 panic。
		var b strings.Builder
		fmt.Fprintf(&b, "artifact %s | agent: %s | %d lines | showing nothing\n", art.ID, art.Agent, total)
		fmt.Fprintf(&b, "start_line=%d exceeds total lines (%d). Retry with a start_line between 1 and %d.",
			startLine, total, total)
		return b.String(), nil
	}

	// 计算 maxLines：未提供时动态计算，显式提供时适用钳制
	maxLines := 0
	if !maxLinesProvided || explicitMaxLines < 1 {
		// 未提供或无效值：动态计算，尽量一次读完，但不超过硬上限
		remaining := total - startLine + 1
		if remaining > readArtifactHardMaxLines {
			maxLines = readArtifactHardMaxLines
		} else {
			maxLines = remaining
		}
	} else {
		// 显式提供：钳制到 [1, readArtifactHardMaxLines]
		if explicitMaxLines > readArtifactHardMaxLines {
			maxLines = readArtifactHardMaxLines
		} else {
			maxLines = explicitMaxLines
		}
	}

	end := startLine - 1 + maxLines
	if end > total {
		end = total
	}

	// 行号宽度按总行数右对齐（read_file 风格）。
	width := len(strconv.Itoa(total))

	// 逐行构建，应用 rune 预算控制
	var lineOutputs []string
	runesConsumed := 0
	actualEnd := startLine - 1 // 实际输出的最后一行（1-based）

	for i, line := range lines[startLine-1 : end] {
		n := startLine + i
		lineRunes := []rune(line)
		// start_col 只认本页第一行：翻页靠 start_line，续读长行靠 start_col。
		col := 1
		if i == 0 {
			col = startCol
		}
		if col > 1 && col > len(lineRunes) {
			// 越界给可操作提示，不静默返回空正文。
			// 注意只在 col>1 时判：空行的 len 是 0，col==1 是它的正常起点。
			var b strings.Builder
			fmt.Fprintf(&b, "artifact %s | agent: %s | %d lines | showing nothing\n", art.ID, art.Agent, total)
			fmt.Fprintf(&b, "start_col=%d exceeds line %d length (%d runes). Retry with start_col between 1 and %d.",
				col, n, len(lineRunes), len(lineRunes))
			return b.String(), nil
		}
		var lineOut string

		if col == 1 && len(lineRunes) <= readArtifactMaxLineRunes {
			lineOut = fmt.Sprintf("%*d: %s\n", width, n, line)
		} else {
			// 长单行兜底：一次最多展示 readArtifactMaxLineRunes rune（从 start_col 起），
			// 后面还有没展示的就把下一页坐标写进输出 —— 模型照着 start_col 续读就能拿全
			// 一行几万 rune 的 JSON 工具输出（没有这一条，尾部永远读不到）。
			from := col - 1
			to := from + readArtifactMaxLineRunes
			if to > len(lineRunes) {
				to = len(lineRunes)
			}
			if col == 1 {
				lineOut = fmt.Sprintf("%*d: %s ... [line %d truncated, %d runes total]",
					width, n, string(lineRunes[from:to]), n, len(lineRunes))
			} else {
				lineOut = fmt.Sprintf("%*d: %s ... [line %d runes %d-%d of %d]",
					width, n, string(lineRunes[from:to]), n, from+1, to, len(lineRunes))
			}
			if to < len(lineRunes) {
				lineOut += fmt.Sprintf(" [continue with start_line=%d start_col=%d]", n, to+1)
			}
			lineOut += "\n"
		}

		lineOutRunes := len([]rune(lineOut))
		// 判断是否超出预算（第一行始终输出，后续行判断）
		if runesConsumed > 0 && runesConsumed+lineOutRunes > readArtifactMaxReturnRunes {
			// 即将超出预算，停止输出
			break
		}

		lineOutputs = append(lineOutputs, lineOut)
		runesConsumed += lineOutRunes
		actualEnd = n
	}

	// 构建最终输出
	var b strings.Builder
	header := fmt.Sprintf("artifact %s | agent: %s | %d lines | showing %d-%d\n", art.ID, art.Agent, total, startLine, actualEnd)
	fmt.Fprint(&b, header)
	for _, lineOut := range lineOutputs {
		fmt.Fprint(&b, lineOut)
	}

	if remaining := total - actualEnd; remaining > 0 {
		fmt.Fprintf(&b, "[more: %d lines left; continue with start_line=%d]", remaining, actualEnd+1)
	}
	return b.String(), nil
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
