package tui

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
	"yagent/internal/llm"
	"yagent/internal/toolspec"

	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"
)

const (
	MaxContentWidth = 120
)

// skipBodyTools 的判据来自注册表的 Display=DisplayCompact 声明。
// 未注册的名字一律展开正文（与历史白名单行为一致）。
func skipBodyTool(name string) bool {
	return toolspec.IsCompactDisplay(name)
}

func RenderPending(name string, summary string, anim *Anim) string {
	icon := IconPending
	toolName := RenderToolName(DisplayToolName(name))

	var parts []string
	parts = append(parts, icon, toolName)

	if summary != "" {
		parts = append(parts, " ", ParamMain.Render(summary))
	}

	parts = append(parts, " ", anim.Render())

	return strings.Join(parts, "")
}

func RenderHeader(status ToolStatus, name string, params string, errBrief string) string {
	icon := ToolIcon(status, false)
	toolName := RenderToolName(DisplayToolName(name))

	var parts []string
	parts = append(parts, icon, toolName)

	if params != "" {
		parts = append(parts, " ", ParamMain.Render(params))
	}

	if status == ToolStatusError && errBrief != "" {
		parts = append(parts, " ", ErrorMessage.Render("— "+errBrief))
	}

	return strings.Join(parts, "")
}

func RenderEarlyState(status ToolStatus, name string, params string) (string, bool) {
	switch status {
	case ToolStatusCanceled:
		icon := IconCanceled
		toolName := RenderToolName(DisplayToolName(name))
		line := fmt.Sprintf("%s %s", icon, toolName)
		if params != "" {
			line += " " + ParamMain.Render(params)
		}
		line += " " + StateCanceled.Render("Canceled.")
		return line, true
	case ToolStatusPending:
		icon := IconPending
		toolName := RenderToolName(DisplayToolName(name))
		line := fmt.Sprintf("%s %s", icon, toolName)
		if params != "" {
			line += " " + ParamMain.Render(params)
		}
		line += " " + StateWaiting.Render("Waiting for tool response...")
		return line, true
	default:
		return "", false
	}
}

func RenderToolLine(entry *ToolEntry, anim *Anim, width int) string {
	params := entry.Call.Summary
	if params == "" {
		params = formatToolParams(entry.Call.Name, entry.Call.Arguments)
	}

	if early, ok := RenderEarlyState(entry.Status, entry.Call.Name, params); ok {
		return early
	}

	var errBrief string
	if entry.Status == ToolStatusError && entry.Result != nil {
		errBrief = formatErrorBrief(entry.Result.Content)
	}

	header := RenderHeader(entry.Status, entry.Call.Name, params, errBrief)

	if entry.Status == ToolStatusRunning {
		return header
	}

	if skipBodyTool(entry.Call.Name) && entry.Status == ToolStatusSuccess {
		if entry.Call.Name == "read_file" || entry.Call.Name == "search_by_regex" || entry.Call.Name == "semantic_search" {
			return header
		}
		return addToolCallBorders(header, width)
	}

	if entry.Result != nil && entry.Result.Content != "" {
		body := RenderResultBody(entry.Call.Name, entry.Result.Content, width)
		if body != "" {
			return addToolCallBorders(header, width) + "\n" + body
		}
	}

	return addToolCallBorders(header, width)
}

func addToolCallBorders(header string, width int) string {
	topBorder := ToolCallBorderTop.Render(makeBorderLine('─', width))
	bottomBorder := ToolCallBorderBottom.Render(makeBorderLine('─', width))
	return topBorder + "\n" + header + "\n" + bottomBorder
}

func RenderResultBody(toolName string, content string, width int) string {
	bodyWidth := width - 4
	if bodyWidth > MaxContentWidth {
		bodyWidth = MaxContentWidth
	}
	if bodyWidth < 30 {
		bodyWidth = 30
	}

	if decodedStr := tryDecodeJSONString(content); decodedStr != "" {
		return RenderResultBody(toolName, decodedStr, bodyWidth)
	}

	if isJSON(content) {
		if formatted := tryFormatCodebaseResult(content, bodyWidth); formatted != "" {
			return formatted
		}
		if diff := extractDiffField(content); diff != "" {
			return RenderDiffContent(diff, bodyWidth)
		}
		if output := extractOutputField(content); output != "" {
			return renderPlainContent(output, bodyWidth)
		}
		if strings.Contains(content, `"output"`) {
			return ""
		}
		pretty, err := jsonPrettyPrint(content)
		if err == nil {
			if looksLikeMarkdown(pretty) {
				return renderMarkdownContent(pretty, bodyWidth)
			}
			return renderCodeLines(pretty, "result.json", bodyWidth)
		}
	}

	if isUnifiedDiff(content) {
		return RenderDiffContent(content, bodyWidth)
	}

	if looksLikeMarkdown(content) {
		return renderMarkdownContent(content, bodyWidth)
	}

	return renderPlainContent(content, bodyWidth)
}

func extractDiffField(jsonStr string) string {
	if !strings.Contains(jsonStr, `"diff"`) {
		return ""
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(jsonStr), &parsed); err != nil {
		return ""
	}
	if diff, ok := parsed["diff"].(string); ok && diff != "" {
		return diff
	}
	return ""
}

func extractOutputField(jsonStr string) string {
	if !strings.Contains(jsonStr, `"output"`) {
		return ""
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(jsonStr), &parsed); err != nil {
		return ""
	}
	if output, ok := parsed["output"].(string); ok && output != "" {
		return output
	}
	return ""
}

func tryDecodeJSONString(content string) string {
	trimmed := strings.TrimSpace(content)
	if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		var decoded string
		if err := json.Unmarshal([]byte(trimmed), &decoded); err == nil {
			return decoded
		}
	}
	return ""
}

func tryFormatCodebaseResult(content string, width int) string {
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(content), &parsed); err != nil {
		return ""
	}

	if funcInfo, ok := parsed["function"].(map[string]interface{}); ok {
		if _, hasName := funcInfo["function_name"]; hasName {
			if callees, ok := parsed["callees"].([]interface{}); ok && len(callees) > 0 {
				return formatFunctionRelationResults(funcInfo, "callee", callees, width)
			}
			if callers, ok := parsed["callers"].([]interface{}); ok && len(callers) > 0 {
				return formatFunctionRelationResults(funcInfo, "caller", callers, width)
			}
		}
	}

	data, hasData := parsed["data"].(map[string]interface{})
	if !hasData {
		return ""
	}

	if resultsRaw, ok := data["results"]; ok {
		if results, ok := resultsRaw.([]interface{}); ok && len(results) > 0 {
			if first, ok := results[0].(map[string]interface{}); ok {
				if _, hasPath := first["file_path"]; hasPath {
					return formatSemanticSearchResults(results, width)
				}
			}
		}
	}

	if snippet, ok := data["code_snippet"].(string); ok && snippet != "" {
		filepath, _ := data["filepath"].(string)
		funcName, _ := data["function_name"].(string)
		lineStart, _ := data["line_start"].(float64)
		lineEnd, _ := data["line_end"].(float64)
		language, _ := data["language"].(string)
		return formatCodeSnippetResult(filepath, funcName, snippet, int(lineStart), int(lineEnd), language, width)
	}

	if skelsRaw, ok := data["skeletons"]; ok {
		if skels, ok := skelsRaw.([]interface{}); ok && len(skels) > 0 {
			return formatCodeSkeletonResults(skels, width)
		}
	}

	return ""
}

func formatSemanticSearchResults(results []interface{}, width int) string {
	if len(results) == 0 {
		return ContentLine.Render("  (no results)")
	}

	idxStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("243")).Faint(true)
	fileStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Bold(true)
	scoreStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	codeStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("252"))
	symbolStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Faint(true)

	var lines []string
	for i, r := range results {
		item, ok := r.(map[string]interface{})
		if !ok {
			continue
		}

		var headerParts []string
		num := idxStyle.Render(fmt.Sprintf("#%d", i+1))

		filePath := ""
		if fp, ok := item["file_path"].(string); ok {
			filePath = fp
		}
		maxPathLen := width - 25
		if maxPathLen < 20 {
			maxPathLen = 20
		}
		if len(filePath) > maxPathLen {
			filePath = "..." + filePath[len(filePath)-maxPathLen+3:]
		}
		filePart := fileStyle.Render(filePath)
		headerParts = append(headerParts, num, " ", filePart)

		if score, ok := item["final_score"].(float64); ok {
			headerParts = append(headerParts, "  ", scoreStyle.Render(fmt.Sprintf("(score: %.3f)", score)))
		}

		if sym, ok := item["symbol_name"].(string); ok && sym != "" && !strings.HasPrefix(sym, "anon-") {
			headerParts = append(headerParts, "  ", symbolStyle.Render(sym))
		}

		lines = append(lines, strings.Join(headerParts, ""))

		if cb, ok := item["code_block"].(string); ok && cb != "" {
			firstLine := strings.SplitN(cb, "\n", 2)[0]
			firstLine = strings.TrimSpace(firstLine)
			maxCodeLen := width - 6
			if maxCodeLen < 30 {
				maxCodeLen = 30
			}
			if len(firstLine) > maxCodeLen {
				firstLine = firstLine[:maxCodeLen-1] + "…"
			}
			lines = append(lines, "  "+codeStyle.Render("  "+firstLine))
		}
	}

	return strings.Join(lines, "\n")
}

func formatCodeSnippetResult(filepath, funcName, snippet string, lineStart, lineEnd int, language string, width int) string {
	fileStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Bold(true)
	funcStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("214")).Bold(true)
	langStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Faint(true)
	locStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("243")).Faint(true)
	codeLineStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("252"))

	var lines []string

	headerParts := []string{
		fileStyle.Render(filepath),
		"  ",
		funcStyle.Render(funcName),
	}
	if language != "" {
		headerParts = append(headerParts, "  ", langStyle.Render(language))
	}
	if lineStart > 0 {
		lineRange := fmt.Sprintf("L%d-%d", lineStart, lineEnd)
		headerParts = append(headerParts, "  ", locStyle.Render(lineRange))
	}
	lines = append(lines, strings.Join(headerParts, ""))

	codeLines := strings.Split(snippet, "\n")
	for _, cl := range codeLines {
		truncated := truncateLine(cl, width-2)
		lines = append(lines, "  "+codeLineStyle.Render(truncated))
	}

	return strings.Join(lines, "\n")
}

func formatFunctionRelationResults(funcInfo map[string]interface{}, relationType string, relations []interface{}, width int) string {
	fileStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Bold(true)
	funcStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("214")).Bold(true)
	langStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Faint(true)
	locStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("243")).Faint(true)
	relStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Bold(true)
	arrowStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Faint(true)

	var lines []string

	filepath, _ := funcInfo["file_path"].(string)
	funcName, _ := funcInfo["function_name"].(string)
	language, _ := funcInfo["language"].(string)
	lineStart, _ := funcInfo["line_start"].(float64)
	lineEnd, _ := funcInfo["line_end"].(float64)

	headerParts := []string{
		fileStyle.Render(filepath),
		"  ",
		funcStyle.Render(funcName),
	}
	if language != "" {
		headerParts = append(headerParts, "  ", langStyle.Render(language))
	}
	if int(lineStart) > 0 {
		lineRange := fmt.Sprintf("L%d-%d", int(lineStart), int(lineEnd))
		headerParts = append(headerParts, "  ", locStyle.Render(lineRange))
	}
	lines = append(lines, strings.Join(headerParts, ""))

	var arrow string
	if relationType == "callee" {
		arrow = "→"
	} else {
		arrow = "←"
	}

	for _, rel := range relations {
		item, ok := rel.(map[string]interface{})
		if !ok {
			continue
		}

		relFilepath, _ := item["file_path"].(string)
		relFuncName, _ := item["function_name"].(string)

		var relParts []string
		relParts = append(relParts, "  ", arrowStyle.Render(arrow), " ")

		relPath := relFilepath
		if len(relPath) > 40 {
			relPath = relPath[len(relPath)-38:]
		}
		colonIdx := strings.Index(relPath, ":")
		if colonIdx > 0 {
			filePart := relPath[:colonIdx]
			linePart := relPath[colonIdx+1:]
			relParts = append(relParts,
				fileStyle.Render(filePart),
				arrowStyle.Render(":"+linePart),
				"  ",
			)
		} else {
			relParts = append(relParts, fileStyle.Render(relPath), "  ")
		}

		funcDisplay := relFuncName
		if itemSig, ok := item["signature"].(string); ok && itemSig != "" {
			funcDisplay = itemSig
		}
		if funcDisplay != "" && !strings.Contains(funcDisplay, "(") {
			funcDisplay += "()"
		}
		relParts = append(relParts, relStyle.Render(funcDisplay))

		lines = append(lines, strings.Join(relParts, ""))
	}

	return strings.Join(lines, "\n")
}

func formatCodeSkeletonResults(skels []interface{}, width int) string {
	if len(skels) == 0 {
		return ContentLine.Render("  (no skeletons)")
	}

	idxStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("243")).Faint(true)
	fileStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("39")).Bold(true)
	langStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Faint(true)
	codeStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("252"))

	var lines []string
	for i, s := range skels {
		item, ok := s.(map[string]interface{})
		if !ok {
			continue
		}

		num := idxStyle.Render(fmt.Sprintf("#%d", i+1))
		filepath, _ := item["filepath"].(string)
		language, _ := item["language"].(string)

		maxPathLen := width - 20
		if maxPathLen < 20 {
			maxPathLen = 20
		}
		if len(filepath) > maxPathLen {
			filepath = "..." + filepath[len(filepath)-maxPathLen+3:]
		}

		headerParts := []string{num, " ", fileStyle.Render(filepath)}
		if language != "" {
			headerParts = append(headerParts, "  ", langStyle.Render(language))
		}
		lines = append(lines, strings.Join(headerParts, ""))

		if st, ok := item["skeleton_text"].(string); ok && st != "" {
			firstLine := strings.SplitN(st, "\n", 2)[0]
			firstLine = strings.TrimSpace(firstLine)
			maxCodeLen := width - 6
			if maxCodeLen < 30 {
				maxCodeLen = 30
			}
			if len(firstLine) > maxCodeLen {
				firstLine = firstLine[:maxCodeLen-1] + "…"
			}
			lines = append(lines, "  "+codeStyle.Render("  "+firstLine))
		}
	}

	return strings.Join(lines, "\n")
}

func RenderDiffContent(diffText string, maxWidth int) string {
	lines := strings.Split(diffText, "\n")
	var styledLines []string
	for _, line := range lines {
		if isDiffHeaderLine(line) {
			continue
		}
		styled := styleDiffLine(line, maxWidth)
		styled = Body.Render(styled)
		styledLines = append(styledLines, styled)
	}
	return strings.Join(styledLines, "\n")
}

func styleDiffLine(line string, maxWidth int) string {
	truncated := truncateLine(line, maxWidth)
	switch {
	case strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ "):
		return DiffHeader.Render(truncated)
	case strings.HasPrefix(line, "@@"):
		return DiffHunk.Render(truncated)
	case strings.HasPrefix(line, "+"):
		return DiffAdd.Render(truncated)
	case strings.HasPrefix(line, "-"):
		return DiffDel.Render(truncated)
	case strings.HasPrefix(line, `\`):
		return DiffNoNewline.Render(truncated)
	default:
		return DiffCtx.Render(truncated)
	}
}

func renderPlainContent(content string, width int) string {
	lines := strings.Split(content, "\n")
	var rendered []string
	for _, line := range lines {
		truncated := truncateLine(line, width-1)
		rendered = append(rendered, ContentLine.Render(truncated))
	}
	return strings.Join(rendered, "\n")
}

func renderCodeLines(content string, filename string, width int) string {
	lines := strings.Split(content, "\n")
	numWidth := len(fmt.Sprintf("%d", len(lines)))
	if numWidth < 2 {
		numWidth = 2
	}
	codeWidth := width - numWidth - 2
	if codeWidth < 20 {
		codeWidth = 20
	}
	numStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("243")).Faint(true)
	codeLineStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("252"))
	var rendered []string
	for i, line := range lines {
		num := numStyle.Render(fmt.Sprintf("%*d", numWidth, i+1))
		code := codeLineStyle.Render(truncateLine(line, codeWidth))
		rendered = append(rendered, " "+num+"  "+code)
	}
	return strings.Join(rendered, "\n")
}

var (
	glamourRendererCache sync.Map
)

func renderMarkdownContent(content string, width int) string {
	if width <= 0 {
		width = 80
	}

	if cached, ok := glamourRendererCache.Load(width); ok {
		if r, ok := cached.(*glamour.TermRenderer); ok {
			rendered, err := r.Render(content)
			if err == nil {
				return rendered
			}
		}
	}

	r, err := glamour.NewTermRenderer(
		glamour.WithStandardStyle("dark"),
		glamour.WithWordWrap(width),
	)
	if err != nil {
		r, _ = glamour.NewTermRenderer(
			glamour.WithStandardStyle("dark"),
			glamour.WithWordWrap(80),
		)
	}
	if r == nil {
		return renderCodeLines(content, "result.md", width)
	}

	glamourRendererCache.Store(width, r)

	rendered, err := r.Render(content)
	if err != nil {
		return renderCodeLines(content, "result.md", width)
	}
	return rendered
}

func makeBorderLine(char rune, width int) string {
	runes := make([]rune, width)
	for i := range runes {
		runes[i] = char
	}
	return string(runes)
}

func isJSON(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) == 0 {
		return false
	}
	if s[0] == '{' || s[0] == '[' {
		var v interface{}
		return json.Unmarshal([]byte(s), &v) == nil
	}
	return false
}

func isDiffHeaderLine(line string) bool {
	return strings.HasPrefix(line, "--- a/") || strings.HasPrefix(line, "+++ b/") ||
		strings.HasPrefix(line, "--- /") || strings.HasPrefix(line, "+++ /")
}

func isUnifiedDiff(s string) bool {
	return strings.Contains(s, "--- a/") && strings.Contains(s, "+++ b/") ||
		strings.Contains(s, "--- /") && strings.Contains(s, "+++ /") ||
		strings.Contains(s, "diff --git ")
}

func looksLikeMarkdown(s string) bool {
	indicators := []string{"# ", "## ", "**", "```", "- ", "1. ", "> ", "---", "***"}
	for _, ind := range indicators {
		if strings.Contains(s, ind) {
			return true
		}
	}
	return false
}

func jsonPrettyPrint(jsonStr string) (string, error) {
	var v interface{}
	if err := json.Unmarshal([]byte(jsonStr), &v); err != nil {
		return "", err
	}
	pretty, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", err
	}
	return string(pretty), nil
}

func formatToolParams(toolName string, argsJSON string) string {
	var args map[string]interface{}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return ""
	}
	switch toolName {
	case "read_file", "edit_file", "search_replace_in_file", "create_file", "delete_file":
		if fp, ok := args["file_path"].(string); ok && fp != "" {
			return fp
		}
		if fp, ok := args["target_file"].(string); ok && fp != "" {
			return fp
		}
	case "run_bash":
		if cmd, ok := args["command"].(string); ok && cmd != "" {
			if len(cmd) > 60 {
				return cmd[:57] + "..."
			}
			return cmd
		}
	case "semantic_search":
		if query, ok := args["query"].(string); ok && query != "" {
			if len(query) > 40 {
				return query[:37] + "..."
			}
			return query
		}
	case "search_by_regex", "grep_search":
		if pattern, ok := args["query"].(string); ok && pattern != "" {
			if len(pattern) > 40 {
				return pattern[:37] + "..."
			}
			return pattern
		}
		if pattern, ok := args["pattern"].(string); ok && pattern != "" {
			if len(pattern) > 40 {
				return pattern[:37] + "..."
			}
			return pattern
		}
	case "list_dir", "print_dir_tree":
		if path, ok := args["dir_path"].(string); ok && path != "" {
			return path
		}
		if path, ok := args["absolute_path"].(string); ok && path != "" {
			return path
		}
	case "rename_file":
		from, _ := args["file_path"].(string)
		to, _ := args["rename_file_path"].(string)
		if from != "" && to != "" {
			return from + " → " + to
		}
	case "file_search":
		if q, ok := args["query"].(string); ok && q != "" {
			return q
		}
	case "find_function_callee", "find_function_caller":
		if fn, ok := args["function_name"].(string); ok && fn != "" {
			if len(fn) > 40 {
				return fn[:37] + "..."
			}
			return fn
		}
	}
	if strings.HasPrefix(toolName, "delegate_") {
		if task, ok := args["task"].(string); ok && task != "" {
			if len(task) > 60 {
				return task[:57] + "..."
			}
			return task
		}
	}
	return ""
}

func formatErrorBrief(result string) string {
	errMsg := strings.TrimPrefix(result, "Error: ")
	errMsg = strings.TrimSpace(errMsg)
	if len(errMsg) > 50 {
		return errMsg[:47] + "..."
	}
	return errMsg
}

func truncateLine(line string, maxWidth int) string {
	if maxWidth <= 0 {
		return line
	}
	runes := []rune(line)
	if len(runes) <= maxWidth {
		return line
	}
	return string(runes[:maxWidth-1]) + "…"
}

const maxAgentTagLen = 12

func RenderAgentTag(agent string) string {
	if agent == "" {
		return ""
	}
	name := agent
	if len(name) > maxAgentTagLen {
		name = name[:maxAgentTagLen-1] + "…"
	}
	return lipgloss.NewStyle().
		Foreground(lipgloss.Color(AgentColor(agent))).
		Bold(true).
		Render(name)
}

func RenderAgentBadge(agent string) string {
	if agent == "" {
		return ""
	}
	return lipgloss.NewStyle().
		Foreground(lipgloss.Color(AgentColor(agent))).
		Bold(true).
		PaddingLeft(2).
		Render("◈ " + agent)
}

func RenderAgentSeparator(agent string, width int) string {
	if agent == "" || width <= 0 {
		return ""
	}

	color := lipgloss.Color(AgentColor(agent))
	name := lipgloss.NewStyle().
		Foreground(color).
		Bold(true).
		Render(agent)

	lineStyle := lipgloss.NewStyle().
		Foreground(color).
		Faint(true)

	prefix := lineStyle.Render("── ")
	suffix := lineStyle.Render(" ──")
	nameLen := lipgloss.Width(name)
	prefixLen := lipgloss.Width(prefix)
	suffixLen := lipgloss.Width(suffix)

	dashes := width - prefixLen - nameLen - suffixLen
	if dashes < 0 {
		dashes = 0
	}
	middle := lineStyle.Render(strings.Repeat("─", dashes))

	return prefix + name + middle + suffix
}

// timelineStatusColor 是时间线"状态色"的唯一来源：树列状态图标与全屏瀑布条共用，
// 避免两份同形色表各自漂移。Running 黄 228、Success 绿 114、Error 红 167、
// Pending 灰 243、Canceled 灰 245；未知一律回落 243。
func timelineStatusColor(status ToolStatus) string {
	switch status {
	case ToolStatusRunning:
		return "228"
	case ToolStatusSuccess:
		return "114"
	case ToolStatusError:
		return "167"
	case ToolStatusPending:
		return "243"
	case ToolStatusCanceled:
		return "245"
	default:
		return "243"
	}
}

// timelineKindColor 是"种类色"的唯一来源：LLM 调用 75（与 ◇ 同色）、
// 上下文事件/思考 141（与 ⊛ / 💭 同色）；工具类返回 ""（用状态色）。
func timelineKindColor(kind TimelineKind) string {
	switch kind {
	case TimelineKindLLMCall:
		return "75"
	case TimelineKindContextEvent:
		return "141"
	case TimelineKindThinking:
		return "141"
	default:
		return ""
	}
}

func timelineNodeForStatus(e *TimelineEntry, status ToolStatus) string {
	// 既有顺序：先判 Kind（种类节点不看状态），再按 status 取状态图标。
	if e.Kind == TimelineKindLLMCall {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(timelineKindColor(e.Kind))).Bold(true).Render("◇")
	}
	if e.Kind == TimelineKindThinking {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(timelineKindColor(e.Kind))).Bold(true).Render("💭")
	}
	if e.Kind == TimelineKindContextEvent {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(timelineKindColor(e.Kind))).Bold(true).Render("⊛")
	}
	switch status {
	case ToolStatusRunning:
		return lipgloss.NewStyle().Foreground(lipgloss.Color(timelineStatusColor(status))).Bold(true).Render("●")
	case ToolStatusSuccess:
		return lipgloss.NewStyle().Foreground(lipgloss.Color(timelineStatusColor(status))).Bold(true).Render("●")
	case ToolStatusError:
		return lipgloss.NewStyle().Foreground(lipgloss.Color(timelineStatusColor(status))).Bold(true).Render("●")
	case ToolStatusPending:
		return lipgloss.NewStyle().Foreground(lipgloss.Color(timelineStatusColor(status))).Bold(true).Render("○")
	case ToolStatusCanceled:
		return lipgloss.NewStyle().Foreground(lipgloss.Color(timelineStatusColor(status))).Bold(true).Render("●")
	default:
		return lipgloss.NewStyle().Foreground(lipgloss.Color(timelineStatusColor(status))).Bold(true).Render("○")
	}
}

func formatTimelineDuration(d time.Duration) string {
	if d == 0 {
		return ""
	}
	if d < time.Millisecond {
		return fmt.Sprintf("%dµs", d.Microseconds())
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return fmt.Sprintf("%.1fm", d.Minutes())
}

// formatTimelineProgress 是 running 条目上的进度注记，三种 phase 共用这条渲染通道：
//   - phase=delegate_queue：委派在等并发槽，形如「等待委派槽 12.3s」；
//   - phase=delegate_running：委派已拿到槽位、子 Agent 在跑，形如
//     「委派执行中 agent=devops tool=delegate_devops 已运行 4m12s」；
//   - 有字节计数（ProgressBytes > 0）：模型正在生成长参数，形如「生成参数 128KB · 12.3s」。
//
// 耗时一律取**渲染期**时间（time.Since）而不是事件里带的 waited_ms / running_ms：
// 刷新由 renderTimelinePanel 的 hasRunning 短路 + 100ms tick 免费驱动，不必为秒数另发
// 事件。两条委派支的起算点不同 —— 排队从工具行开始（e.Timestamp），在跑从拿到并发槽
// （e.ProgressSince）起算，否则排队等了 5 分钟会把执行时长算成 5 分钟。
func formatTimelineProgress(e *TimelineEntry) string {
	if e == nil {
		return ""
	}
	elapsed := formatTimelineDuration(time.Since(e.Timestamp))
	if e.ProgressPhase == llm.DelegateQueueProgressPhase {
		if elapsed == "" {
			return "等待委派槽"
		}
		return "等待委派槽 " + elapsed
	}
	if e.ProgressPhase == llm.DelegateRunningProgressPhase {
		return formatDelegateRunningProgress(e)
	}
	if e.ProgressBytes <= 0 {
		return ""
	}
	text := "生成参数 " + formatByteSize(e.ProgressBytes)
	if elapsed != "" {
		text += " · " + elapsed
	}
	return text
}

// formatDelegateRunningProgress 拼「委派执行中」那一行注记：agent / tool 来自 payload
// （委派行的 Agent 恒为 director，看不出派给了谁），已运行时间从 ProgressSince 起算。
// 缺 agent / tool / 起算点时对应那一段省略，而不是拼出「agent= tool= 已运行 0s」。
func formatDelegateRunningProgress(e *TimelineEntry) string {
	text := "委派执行中"
	if e.ProgressAgent != "" {
		text += " agent=" + e.ProgressAgent
	}
	if e.Name != "" {
		text += " tool=" + e.Name
	}
	if !e.ProgressSince.IsZero() {
		text += " 已运行 " + formatDelegateRunningDuration(time.Since(e.ProgressSince))
	}
	return text
}

// formatDelegateRunningDuration 是「委派执行中」的耗时文案（4m12s 这种读法）。
// 不复用 formatTimelineDuration：那一支按 1 位小数分钟（4.2m）输出，用于工具耗时的
// 紧凑列；执行中的委派要的是秒级读法 —— 现场那次 725 秒的空档正是靠「已运行」这个数
// 看出来它到底停了多久。
func formatDelegateRunningDuration(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	if d < time.Second {
		return formatTimelineDuration(d)
	}
	total := int(d / time.Second)
	if total < 60 {
		return fmt.Sprintf("%ds", total)
	}
	minutes, seconds := total/60, total%60
	if seconds == 0 {
		return fmt.Sprintf("%dm", minutes)
	}
	return fmt.Sprintf("%dm%ds", minutes, seconds)
}

// formatByteSize 把字节数压成人类可读的一档：B / KB / MB。
func formatByteSize(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%dB", n)
	case n < 1024*1024:
		return fmt.Sprintf("%dKB", n/1024)
	default:
		return fmt.Sprintf("%.1fMB", float64(n)/(1024*1024))
	}
}

// 折叠视图的条数名额。宽屏（dashboard 侧栏 Activity 段、全屏视图）留 3 条，
// 窄屏底部的时间线浮层只留 1 条 —— 浮层的行数是从正文里扣出来的，窄终端要的是
// "此刻在干什么"这一条，而不是一段活动流水。两条入口共用 selectCollapsedEntries
// 的"运行中优先、否则取最近"语义，区别只在名额。
const (
	defaultCollapsedCount = 3
	narrowCollapsedCount  = 1
)

// RenderTimeline 渲染时间线块（宽屏语义）：expanded=false 时按 defaultCollapsedCount 折叠。
func RenderTimeline(entries []*TimelineEntry, expanded bool, showDetail bool, width int, anim *Anim) string {
	return renderTimelineCore(entries, expanded, showDetail, width, anim, defaultCollapsedCount)
}

// RenderTimelineNarrow 是窄屏时间线浮层（侧栏不可见时的 renderTimelinePanel）的入口：
// 始终折叠，且只留一条最近活动。浮层高度由 timelineFooterRows 按实际渲染行数算，
// 少两条活动 + 两行脊柱就等于给正文腾回 4 行（窄屏正文本来就最窄）。
func RenderTimelineNarrow(entries []*TimelineEntry, showDetail bool, width int, anim *Anim) string {
	return renderTimelineCore(entries, false, showDetail, width, anim, narrowCollapsedCount)
}

// renderTimelineCore 是两条入口的唯一实现：collapsedCount 只在 expanded=false 时生效，
// 挑选仍走 selectCollapsedEntries（不许另写一份挑选逻辑）。
func renderTimelineCore(entries []*TimelineEntry, expanded bool, showDetail bool, width int, anim *Anim, collapsedCount int) string {
	const maxTimelineEntries = 20
	if width < 30 {
		width = 30
	}

	var visible []*TimelineEntry
	if len(entries) == 0 {
		line := lipgloss.NewStyle().Foreground(lipgloss.Color("243")).Render("○ idle")
		return addTimelineTopBorder(line, width)
	}

	if expanded {
		start := 0
		if len(entries) > maxTimelineEntries {
			start = len(entries) - maxTimelineEntries
		}
		visible = entries[start:]
	} else {
		visible = selectCollapsedEntries(entries, collapsedCount)
	}

	var lines []string
	for i, e := range visible {
		isLast := i == len(visible)-1
		lines = append(lines, renderTimelineRow(e, width, showDetail, anim))

		// git-log 式的脊柱：折叠视图也把事件串起来，节点之间的关系一眼可读。
		if !isLast {
			lines = append(lines, timelineConnector())
		}
	}

	content := strings.Join(lines, "\n")
	return addTimelineTopBorder(content, width)
}

var (
	timelineLineStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	timelineBorderStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("237"))
	timelineNameStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("252")).Bold(true)
	timelineDetailStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	timelineDurationStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	timelineRunningStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("228"))
)

func addTimelineTopBorder(content string, width int) string {
	border := timelineBorderStyle.Render(strings.Repeat("─", width))
	return border + "\n" + content
}

// timelineConnector 是节点之间的脊柱行。面板截断内容时用它辨认并丢弃
// 末尾那条没有下文的下划线。
func timelineConnector() string {
	return " " + timelineLineStyle.Render("│")
}

func renderTimelineRow(e *TimelineEntry, width int, showDetail bool, anim *Anim) string {
	effectiveStatus := e.EffectiveStatus()
	node := timelineNodeForStatus(e, effectiveStatus)

	nameStr := e.Name
	if displayName := DisplayToolName(e.Name); displayName != e.Name {
		nameStr = displayName
	}

	if e.MergedCount() > 1 {
		nameStr = fmt.Sprintf("%s ×%d", nameStr, e.MergedCount())
	}

	nameStyle := timelineNameStyle
	var name string
	if effectiveStatus == ToolStatusRunning {
		name = timelineRunningStyle.Render(nameStr)
	} else if e.IsError || effectiveStatus == ToolStatusError {
		name = lipgloss.NewStyle().Foreground(lipgloss.Color("167")).Render(nameStr)
	} else {
		name = nameStyle.Render(nameStr)
	}

	// 运行中只由节点亮色（可选进度条）表达：过去没有 anim 时会补一个
	// "running" 文字，在窄面板里既抢宽度又与高亮的工具名重复。
	var animStr string
	if anim != nil && effectiveStatus == ToolStatusRunning {
		animStr = " " + anim.Render()
	}

	var durStr string
	if e.Duration > 0 {
		dur := formatTimelineDuration(e.Duration)
		durStr = " " + timelineDurationStyle.Render(dur)
	}

	leftPart := fmt.Sprintf(" %s %s", node, name)
	leftPart += animStr
	// 生成长工具参数期间 StreamHandler 一片正文都收不到，节点只是亮着：这一行文字是
	// 那个窗口里唯一的进度。
	if effectiveStatus == ToolStatusRunning {
		if progress := formatTimelineProgress(e); progress != "" {
			leftPart += " " + timelineDurationStyle.Render("· "+progress)
		}
	}
	if showDetail && e.Detail != "" {
		detailMax := 40
		detail := e.Detail
		if len(detail) > detailMax {
			detail = detail[:detailMax-1] + "…"
		}
		leftPart += " " + timelineDetailStyle.Render("· "+detail)
	}

	rightPart := durStr
	leftWidth := lipgloss.Width(leftPart)
	rightWidth := lipgloss.Width(rightPart)
	padding := width - leftWidth - rightWidth - 2
	if padding < 1 {
		padding = 1
	}

	return leftPart + strings.Repeat(" ", padding) + rightPart
}

func selectCollapsedEntries(entries []*TimelineEntry, maxCount int) []*TimelineEntry {
	n := len(entries)
	if n == 0 {
		return nil
	}
	if n <= maxCount {
		return entries
	}

	selected := make([]bool, n)
	count := 0

	for i := n - 1; i >= 0 && count < maxCount; i-- {
		if entries[i].Kind == TimelineKindTool && entries[i].Status == ToolStatusRunning && !selected[i] {
			selected[i] = true
			count++
		}
	}

	for i := n - 1; i >= 0 && count < maxCount; i-- {
		if !selected[i] {
			selected[i] = true
			count++
		}
	}

	result := make([]*TimelineEntry, 0, count)
	for i := 0; i < n; i++ {
		if selected[i] {
			result = append(result, entries[i])
		}
	}

	return result
}

func renderTimelineRowWithCursor(e *TimelineEntry, width int, anim *Anim, isCursor bool) string {
	effectiveStatus := e.EffectiveStatus()
	node := timelineNodeForStatus(e, effectiveStatus)

	nameStr := e.Name
	if displayName := DisplayToolName(e.Name); displayName != e.Name {
		nameStr = displayName
	}

	if e.MergedCount() > 1 {
		nameStr = fmt.Sprintf("%s ×%d", nameStr, e.MergedCount())
	}

	nameStyle := timelineNameStyle
	var name string
	if effectiveStatus == ToolStatusRunning {
		name = timelineRunningStyle.Render(nameStr)
	} else if e.IsError || effectiveStatus == ToolStatusError {
		name = lipgloss.NewStyle().Foreground(lipgloss.Color("167")).Render(nameStr)
	} else {
		name = nameStyle.Render(nameStr)
	}

	// 运行中只由节点亮色（可选进度条）表达：过去没有 anim 时会补一个
	// "running" 文字，在窄面板里既抢宽度又与高亮的工具名重复。
	var animStr string
	if anim != nil && effectiveStatus == ToolStatusRunning {
		animStr = " " + anim.Render()
	}

	var durStr string
	if e.Duration > 0 {
		dur := formatTimelineDuration(e.Duration)
		durStr = " " + timelineDurationStyle.Render(dur)
	}

	leftPart := fmt.Sprintf(" %s %s", node, name)
	leftPart += animStr
	if effectiveStatus == ToolStatusRunning {
		if progress := formatTimelineProgress(e); progress != "" {
			leftPart += " " + timelineDurationStyle.Render("· "+progress)
		}
	}

	rightPart := durStr
	leftWidth := lipgloss.Width(leftPart)
	rightWidth := lipgloss.Width(rightPart)
	padding := width - leftWidth - rightWidth - 4
	if padding < 1 {
		padding = 1
	}

	content := leftPart + strings.Repeat(" ", padding) + rightPart

	var cursorStr string
	if isCursor {
		cursorStr = "▸ "
	} else {
		cursorStr = "  "
	}

	line := cursorStr + content

	if isCursor {
		line = lipgloss.NewStyle().
			Background(lipgloss.Color("236")).
			Foreground(lipgloss.Color("255")).
			Width(width).
			Render(line)
	}

	return line
}
