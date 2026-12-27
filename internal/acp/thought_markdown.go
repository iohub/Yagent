// thought_markdown.go — 把模型输出里的 <thought>...</thought> 块渲染成 markdown 引用块。
//
// 为什么要有这一层：Director / Coding / Browser 的 prompt 强制模型在工具调用前输出结构化
// `<thought>` 块（格式契约在 internal/thinklink/thoughtplan.go）。TUI 有专门的 thinklink
// 面板可以拆块字段化渲染，但 ACP 只有一条纯文本通道（agent_message_chunk）—— 原样转发
// 的结果是 IDE 里出现一堆裸标签。所以 ACP 在自己的出口处把标签"翻译"成 markdown：
// 非流式全文走 FormatThoughtsInText，流式 chunk 走 thoughtStreamFilter（标签会跨 chunk 边界）。
package acp

import (
	"regexp"
	"strings"

	"yagent/internal/thinklink"
)

// thoughtBlockRe 与 thinklink 内部的 thoughtBlockRe 同语义（忽略大小写、跨行、非贪婪）。
// 那边没导出，这里按导出常量复刻一份：正则只有一行，不值得为它给 thinklink 加导出面。
var thoughtBlockRe = regexp.MustCompile(`(?is)` +
	regexp.QuoteMeta(thinklink.ThoughtOpenTag) + `(.*?)` + regexp.QuoteMeta(thinklink.ThoughtCloseTag))

// blankRunRe 折叠替换后残留的连续空行（口径同 thinklink.blankRunRe）。
var blankRunRe = regexp.MustCompile(`\n{3,}`)

// 标签的小写形式：streaming 过滤按它做忽略大小写查找。
var (
	thoughtOpenLower  = strings.ToLower(thinklink.ThoughtOpenTag)
	thoughtCloseLower = strings.ToLower(thinklink.ThoughtCloseTag)
)

// RenderThoughtMarkdown 把 <thought> 块内文（不含定界标签）渲染成 markdown 引用块。
//
// 解析出结构化字段就按键值对 + 复选框列表输出；一个字段都认不出时兜底成普通引用块 ——
// 再自由的思考也要让人一眼看出"这是思考，不是回答"。返回串不带首尾空行；空输入返回空串
// （调用方据此决定不发这条更新，避免空 chunk 把 streamed 标记置真）。
func RenderThoughtMarkdown(inner string) string {
	trimmed := strings.TrimSpace(inner)
	if trimmed == "" {
		return ""
	}
	tp := thinklink.ParseThoughtPlan(trimmed)
	if tp.Empty() {
		return quoteBlock(trimmed)
	}

	lines := []string{"> **🧠 思考**"}
	fields := make([]string, 0, 3)
	if v := strings.TrimSpace(tp.Goal); v != "" {
		fields = append(fields, "> **Goal:** "+v)
	}
	if v := strings.TrimSpace(tp.Step); v != "" {
		fields = append(fields, "> **Step:** "+v)
	}
	if v := strings.TrimSpace(tp.Reason); v != "" {
		fields = append(fields, "> **Reason:** "+v)
	}
	if len(fields) > 0 {
		lines = append(lines, ">")
		lines = append(lines, fields...)
	}
	if len(tp.Plan) > 0 {
		lines = append(lines, ">")
		for _, item := range tp.Plan {
			text := strings.TrimSpace(item.Text)
			var line string
			switch item.Status {
			case thinklink.PlanDone:
				line = "> - [x] " + text
			case thinklink.PlanCurrent:
				// 进行中条目用粗体 + 箭头标出来：IDE 里扫一眼就知道现在卡在哪一步。
				// 空文本不加粗也不带箭头："**** ⟵ 进行中" 是空粗体，箭头也指不出东西，
				// 退成普通待办行（与 PlanDone 空文本同等对待，不留尾随空格）。
				if text == "" {
					line = "> - [ ]"
				} else {
					line = "> - [ ] **" + text + "** ⟵ 进行中"
				}
			default:
				line = "> - [ ] " + text
			}
			lines = append(lines, strings.TrimRight(line, " "))
		}
	}
	return strings.Join(lines, "\n")
}

// quoteBlock 是兜底渲染：给原文每一行加 "> "，空行只留 ">" —— markdown 里空行不加 ">"
// 会把引用块截成两段。
func quoteBlock(inner string) string {
	raw := strings.Split(strings.ReplaceAll(inner, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		if strings.TrimSpace(line) == "" {
			out = append(out, ">")
			continue
		}
		out = append(out, "> "+line)
	}
	return strings.Join(out, "\n")
}

// thoughtTextBlock 是 FormatThoughtsInText 里一个待渲染的块：start/end 是含定界标签的
// 整块区间（尾部未闭合块的 end 是 len(content)），inner 是标签内的正文。
type thoughtTextBlock struct {
	start, end int
	inner      string
}

// FormatThoughtsInText 把整段正文里的 <thought>...</thought> 块按出现顺序替换成渲染后的
// markdown 引用块，块之外的正文原样保留。非流式引擎（没有 ai_chunk 的那种）靠它把全文交出去。
//
// 尾部未闭合的 <thought>（模型漏写 </thought>）也按块宽容渲染到文本末尾 —— 与流式
// thoughtStreamFilter.Flush 的兜底同一个口径，否则非流式路径会把裸标签原样吐给 IDE。
//
// 无块时返回原文（连空行都不动）：没写思考块的普通回答不该被这一层改写。
func FormatThoughtsInText(content string) string {
	blocks := make([]thoughtTextBlock, 0, 4)
	for _, mm := range thoughtBlockRe.FindAllStringSubmatchIndex(content, -1) {
		// mm[0]:mm[1] 是含标签的整块，mm[2]:mm[3] 是标签内的正文。
		blocks = append(blocks, thoughtTextBlock{start: mm[0], end: mm[1], inner: content[mm[2]:mm[3]]})
	}
	// 未闭合块：正则是"开标签 → 最早闭标签"的非贪婪配对，所以没配上的开标签只可能出现在
	// 最后一个完整块之后。取游标后的**第一个**开标签（而不是最后一个）当块首 —— 与流式
	// filter 的"块内只找闭标签"一致：进了块，后续的开标签只是块内文，不是新块。
	tail := 0
	if n := len(blocks); n > 0 {
		tail = blocks[n-1].end
	}
	if i := indexFoldASCII(content[tail:], thoughtOpenLower); i >= 0 {
		open := tail + i
		blocks = append(blocks, thoughtTextBlock{
			start: open,
			end:   len(content),
			// 尾部半截闭标签同流式 Flush 口径剥掉：两条路径对同一段文本必须给出同一渲染。
			inner: trimPartialCloseTag(content[open+len(thinklink.ThoughtOpenTag):]),
		})
	}
	if len(blocks) == 0 {
		return content
	}

	parts := make([]string, 0, len(blocks)*2+1)
	var outside strings.Builder // 块外正文先攒着：空块 <thought></thought> 不该把两侧正文拆开加空行
	flushOutside := func() {
		if s := strings.Trim(outside.String(), "\n"); strings.TrimSpace(s) != "" {
			parts = append(parts, s)
		}
		outside.Reset()
	}
	cursor := 0
	for _, b := range blocks {
		outside.WriteString(content[cursor:b.start])
		if rendered := RenderThoughtMarkdown(b.inner); rendered != "" {
			flushOutside()
			parts = append(parts, rendered)
		}
		cursor = b.end
	}
	outside.WriteString(content[cursor:])
	flushOutside()
	return blankRunRe.ReplaceAllString(strings.Join(parts, "\n\n"), "\n\n")
}

// thoughtStreamFilter 是流式出口上的有状态过滤器。
//
// 为什么要它：ai_chunk 逐块到达，定界标签随时会被 chunk 边界切开（"<tho" + "ught>"），
// 对单条 chunk 直接做正则替换只在标签完整落在一个 chunk 里时才成立 —— 否则半截标签
// 原样漏给客户端，块内文还会被切成几段各自渲染。
//
// 三条规则：
//   - 块外正文立即输出，只把"可能是 <thought> 前缀"的尾部留在缓冲里
//   - 块内全部缓冲，见到 </thought> 才整段渲染输出（跨 chunk 也成立：整体重扫缓冲）
//   - Flush 兜底：模型忘了写 </thought> 也要把缓冲渲染出来，不能整段丢
//
// 非并发安全：由 Session.mu 串行化（HandleEvent 在 dispatcher goroutine，Flush 在
// Prompt goroutine，两边都可能碰它）。
type thoughtStreamFilter struct {
	inBlock bool
	buf     string // 块内：已缓冲的块内文；块外：可能构成 <thought> 前缀的尾部
	outTail string // 已发出内容的最后两个字节：决定块前/块后要补几个换行
	// afterBlock 记"刚发完一个渲染块"：下一段正文前要先补空行，否则 markdown 里
	// 引用块与正文会粘在同一段（IDE 的渲染器按 markdown 规则切段）。
	afterBlock bool
}

// Feed 吃掉一段流式正文，返回这一步就能立即发出去的有序文本段。
// 块内未闭合时返回空 —— 内容留在缓冲里等 </thought>，绝不能提前漏出去。
func (f *thoughtStreamFilter) Feed(chunk string) []string {
	f.buf += chunk
	var out []string
	for f.buf != "" {
		if f.inBlock {
			i := indexFoldASCII(f.buf, thoughtCloseLower)
			if i < 0 {
				break // 闭合标签可能被 chunk 边界切开：整段继续缓冲
			}
			inner := f.buf[:i]
			f.buf = f.buf[i+len(thinklink.ThoughtCloseTag):]
			f.inBlock = false
			f.emitBlock(&out, inner)
			continue
		}
		if i := indexFoldASCII(f.buf, thoughtOpenLower); i >= 0 {
			text := f.buf[:i]
			f.buf = f.buf[i+len(thinklink.ThoughtOpenTag):]
			f.inBlock = true
			f.emitText(&out, text)
			continue
		}
		// 没有完整开标签：把可能是前缀的尾部留住，其余立即发出。
		keep := partialTagSuffixLen(f.buf, thoughtOpenLower)
		text := f.buf[:len(f.buf)-keep]
		f.buf = f.buf[len(f.buf)-keep:]
		f.emitText(&out, text)
		break
	}
	return out
}

// Flush 在流结束时冲刷残留：块没闭合（模型漏写 </thought>）就宽容地按块渲染 —— 先剥掉
// 尾部半截闭合标签（流正好断在 "</thou" 上，它不是块内正文）；只剩半截开标签前缀（"<tho"）
// 则原样吐出 —— 宁可多几个字符，也不能吞掉模型写过的正文。冲刷后清空全部状态，
// 下一轮不必再靠 Reset 兜底。
func (f *thoughtStreamFilter) Flush() []string {
	var out []string
	inBlock, buf := f.inBlock, f.buf
	f.inBlock, f.buf = false, ""
	if inBlock {
		// 尾部可能残留被流截断的闭标签：不剥的话 ParseThoughtPlan 会把它当续行拼进最后
		// 一个字段（空块时还被 quoteBlock 原样渲染），破坏"半截标签绝不出现在输出里"的
		// 不变量。
		f.emitBlock(&out, trimPartialCloseTag(buf))
	} else if buf != "" {
		f.emitText(&out, buf)
	}
	f.Reset()
	return out
}

// Reset 清空全部状态（每轮开头 resetTurn 时调）：上一轮的半截缓冲绝不能污染下一轮。
func (f *thoughtStreamFilter) Reset() {
	f.inBlock = false
	f.buf = ""
	f.outTail = ""
	f.afterBlock = false
}

// emitBlock 把闭合（或 Flush 时未闭合）的块内文渲染成引用块段，段前按已有输出补空行。
// 空块渲染不出东西：不发空段、也不把 afterBlock 置真（否则会凭空多出空行）。
func (f *thoughtStreamFilter) emitBlock(out *[]string, inner string) {
	rendered := RenderThoughtMarkdown(inner)
	if rendered == "" {
		return
	}
	seg := f.newlinesUntilBlank() + rendered
	*out = append(*out, seg)
	f.noteEmitted(seg)
	f.afterBlock = true
}

// emitText 输出一段块外正文。刚发完渲染块时先补空行（正文自己的前导换行折进这记空行里）；
// 其余情况原样透传 —— 流式正文的增量不该被改写。
func (f *thoughtStreamFilter) emitText(out *[]string, text string) {
	if text == "" {
		return
	}
	if f.afterBlock {
		text = strings.TrimLeft(text, "\n")
		if text == "" {
			return // 这段只有换行：等真正有正文时再补空行，避免尾部悬挂空行
		}
		text = f.newlinesUntilBlank() + text
		f.afterBlock = false
	}
	*out = append(*out, text)
	f.noteEmitted(text)
}

// newlinesUntilBlank 按已发出内容的结尾补换行，直到形成空行（\n\n）。
// 没发过任何东西就不补；已经以空行结尾也不补（避免越积越多）。
func (f *thoughtStreamFilter) newlinesUntilBlank() string {
	switch {
	case f.outTail == "":
		return ""
	case strings.HasSuffix(f.outTail, "\n\n"):
		return ""
	case strings.HasSuffix(f.outTail, "\n"):
		return "\n"
	default:
		return "\n\n"
	}
}

// noteEmitted 记住已发出内容的最后两个字节（够判"是不是以换行/空行结尾"）。
func (f *thoughtStreamFilter) noteEmitted(seg string) {
	tail := f.outTail + seg
	if len(tail) > 2 {
		tail = tail[len(tail)-2:]
	}
	f.outTail = tail
}

// indexFoldASCII 在 s 里找 tag（忽略大小写）的字节下标，找不到返回 -1。
// 不用 strings.ToLower 整串小写：个别非 ASCII 字符的小写映射会改变字节长度（如 'İ'），
// 拿那串的下标去切原串会切错位。
func indexFoldASCII(s, tag string) int {
	n := len(tag)
	for i := 0; i+n <= len(s); i++ {
		if strings.EqualFold(s[i:i+n], tag) {
			return i
		}
	}
	return -1
}

// partialTagSuffixLen 返回 s 的结尾有多长是 tag 的前缀（忽略大小写）——
// 被 chunk 边界切开的标签就靠它留在缓冲里。tag 必须已小写化。
func partialTagSuffixLen(s, tag string) int {
	max := len(tag) - 1 // 整标签匹配归 indexFoldASCII 管，这里只找"半截"
	if max > len(s) {
		max = len(s)
	}
	for l := max; l > 0; l-- {
		if strings.EqualFold(s[len(s)-l:], tag[:l]) {
			return l
		}
	}
	return 0
}

// trimPartialCloseTag 去掉 buf 尾部的半截闭合标签（"</thou"）：未闭合块（流式 Flush 与
// 非流式 FormatThoughtsInText 的尾部块）共用 —— 被截断的标签不是块内正文，不剥会被
// ParseThoughtPlan 当续行拼进最后一个字段（空块时还被 quoteBlock 原样渲染）。
// 循环剥：重复出现的半截标签（"</thou</thou"）也要剥干净。
func trimPartialCloseTag(buf string) string {
	for {
		n := partialTagSuffixLen(buf, thoughtCloseLower)
		if n == 0 {
			return buf
		}
		buf = buf[:len(buf)-n]
	}
}
