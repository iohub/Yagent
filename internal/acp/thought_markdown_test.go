package acp

import (
	"strings"
	"testing"
)

func TestRenderThoughtMarkdown(t *testing.T) {
	cases := []struct {
		name  string
		inner string
		want  string
	}{
		{
			name: "完整结构化块",
			inner: "goal: 修复 ACP 泄漏\nstep: 已定位 session.go\nreason: ACP 只有纯文本通道\n" +
				"plan:\n- [x] 读代码\n- [>] 写渲染器\n- [ ] 跑测试",
			want: "> **🧠 思考**\n" +
				">\n" +
				"> **Goal:** 修复 ACP 泄漏\n" +
				"> **Step:** 已定位 session.go\n" +
				"> **Reason:** ACP 只有纯文本通道\n" +
				">\n" +
				"> - [x] 读代码\n" +
				"> - [ ] **写渲染器** ⟵ 进行中\n" +
				"> - [ ] 跑测试",
		},
		{
			name:  "部分字段缺失（只有 goal 与计划）",
			inner: "goal: 只填了 goal\nplan:\n- [ ] 待办",
			want: "> **🧠 思考**\n" +
				">\n" +
				"> **Goal:** 只填了 goal\n" +
				">\n" +
				"> - [ ] 待办",
		},
		{
			name:  "没有计划段时省略它（连同前面的空引用行）",
			inner: "goal: 只有目标",
			want:  "> **🧠 思考**\n>\n> **Goal:** 只有目标",
		},
		{
			name:  "只有计划段、没有三个字段",
			inner: "plan:\n- [>] 当前\n- [x] 完成",
			want: "> **🧠 思考**\n" +
				">\n" +
				"> - [ ] **当前** ⟵ 进行中\n" +
				"> - [x] 完成",
		},
		{
			name:  "别名 key 与续行（沿用 thinklink 的宽容解析）",
			inner: "Current Goal: 目标一\n目标一的续行\nReasoning: 理由",
			want: "> **🧠 思考**\n" +
				">\n" +
				"> **Goal:** 目标一 目标一的续行\n" +
				"> **Reason:** 理由",
		},
		{
			name:  "计划条目空文本不留尾随空格",
			inner: "goal: g\nplan:\n- [x]",
			want:  "> **🧠 思考**\n>\n> **Goal:** g\n>\n> - [x]",
		},
		{
			name:  "进行中条目空文本不加粗也不带箭头",
			inner: "goal: g\nplan:\n- [>]",
			want:  "> **🧠 思考**\n>\n> **Goal:** g\n>\n> - [ ]",
		},
		{
			name:  "进行中空文本与其它状态混排时不破坏列表",
			inner: "plan:\n- [x] 完成\n- [>]\n- [ ] 待办",
			want: "> **🧠 思考**\n" +
				">\n" +
				"> - [x] 完成\n" +
				"> - [ ]\n" +
				"> - [ ] 待办",
		},
		{
			name:  "无结构化字段时兜底成普通引用块",
			inner: "随便想了想\n\n还是没想明白\n最后一行",
			want:  "> 随便想了想\n>\n> 还是没想明白\n> 最后一行",
		},
		{
			name:  "兜底引用块容忍 CRLF",
			inner: "自由思考\r\n第二行",
			want:  "> 自由思考\n> 第二行",
		},
		{
			name:  "空输入返回空串",
			inner: "",
			want:  "",
		},
		{
			name:  "纯空白输入返回空串",
			inner: " \n\t \n",
			want:  "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RenderThoughtMarkdown(tc.inner); got != tc.want {
				t.Errorf("RenderThoughtMarkdown = %q，期望 %q", got, tc.want)
			}
		})
	}
}

func TestFormatThoughtsInText(t *testing.T) {
	block := func(inner string) string { return RenderThoughtMarkdown(inner) }

	cases := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "无块时原文不变（连连续空行都不动）",
			content: "纯正文，没有思考块\n\n\n保留三连换行",
			want:    "纯正文，没有思考块\n\n\n保留三连换行",
		},
		{
			name:    "单块与前后紧邻正文自动补空行",
			content: "前言<thought>goal: g\nreason: r</thought>后记",
			want:    "前言\n\n" + block("goal: g\nreason: r") + "\n\n后记",
		},
		{
			name:    "多块按出现顺序保序",
			content: "A<thought>goal: 第一</thought>B<thought>goal: 第二</thought>C",
			want: "A\n\n" + block("goal: 第一") + "\n\nB\n\n" +
				block("goal: 第二") + "\n\nC",
		},
		{
			name:    "块两侧的连续空行折叠成一个空行",
			content: "前文\n\n\n<thought>goal: g</thought>\n\n\n后文",
			want:    "前文\n\n" + block("goal: g") + "\n\n后文",
		},
		{
			name:    "块外正文自己的三连换行被折叠",
			content: "第一段\n\n\n\n第二段<thought>goal: g</thought>",
			want:    "第一段\n\n第二段\n\n" + block("goal: g"),
		},
		{
			name:    "大小写标签与跨行块都识别",
			content: "A<THOUGHT>\ngoal: 大写\n</Thought>B",
			want:    "A\n\n" + block("goal: 大写") + "\n\nB",
		},
		{
			name:    "空块丢弃且不把两侧正文拆开",
			content: "a<thought>   </thought>b",
			want:    "ab",
		},
		{
			name:    "只有块时输出就是渲染结果",
			content: "<thought>goal: g</thought>",
			want:    block("goal: g"),
		},
		{
			name:    "尾部未闭合块按块宽容渲染到文本末尾",
			content: "前言<thought>goal: 漏了闭合",
			want:    "前言\n\n" + block("goal: 漏了闭合"),
		},
		{
			name:    "只有未闭合块时输出就是渲染结果",
			content: "<thought>goal: 漏了闭合",
			want:    block("goal: 漏了闭合"),
		},
		{
			name:    "尾部未闭合块的大小写标签也识别",
			content: "A<THOUGHT>goal: 大写未闭合",
			want:    "A\n\n" + block("goal: 大写未闭合"),
		},
		{
			name:    "已闭合块之后再有未闭合块：保序且都渲染",
			content: "<thought>goal: 一</thought>B<thought>goal: 二",
			want:    block("goal: 一") + "\n\nB\n\n" + block("goal: 二"),
		},
		{
			name:    "尾部开标签内文为空时按空块丢弃",
			content: "正文<thought>",
			want:    "正文",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatThoughtsInText(tc.content); got != tc.want {
				t.Errorf("FormatThoughtsInText = %q，期望 %q", got, tc.want)
			}
		})
	}
}

func TestThoughtStreamFilter(t *testing.T) {
	block := func(inner string) string { return RenderThoughtMarkdown(inner) }

	cases := []struct {
		name   string
		chunks []string
		want   string // Feed 各段 + Flush 各段按序拼接后的全文
	}{
		{
			name:   "无标签原样透传",
			chunks: []string{"你", "好", "，", "世界"},
			want:   "你好，世界",
		},
		{
			name:   "开标签被 chunk 边界切开",
			chunks: []string{"前言<tho", "ught>goal: 目标", "</thought>后记"},
			want:   "前言\n\n" + block("goal: 目标") + "\n\n后记",
		},
		{
			name:   "闭合标签被 chunk 边界切开",
			chunks: []string{"<thought>goal: 目标</thou", "ght>正文"},
			want:   block("goal: 目标") + "\n\n正文",
		},
		{
			name:   "一个 chunk 里多个块按序输出",
			chunks: []string{"A<thought>goal: 一</thought>B<thought>goal: 二</thought>C"},
			want: "A\n\n" + block("goal: 一") + "\n\nB\n\n" +
				block("goal: 二") + "\n\nC",
		},
		{
			name:   "块前已有空行时不重复补",
			chunks: []string{"前言\n\n", "<thought>goal: g</thought>", "\n\n后记"},
			want:   "前言\n\n" + block("goal: g") + "\n\n后记",
		},
		{
			name:   "未闭合块由 Flush 渲染",
			chunks: []string{"<thought>goal: 漏了闭合标签"},
			want:   block("goal: 漏了闭合标签"),
		},
		{
			name:   "未闭合块尾部的半截闭合标签由 Flush 剥掉",
			chunks: []string{"<thought>goal: g</thou"},
			want:   block("goal: g"),
		},
		{
			name:   "未闭合块尾部重复的半截闭合标签都剥掉",
			chunks: []string{"<thought>goal: g</thou</thou"},
			want:   block("goal: g"),
		},
		{
			name:   "未闭合块只有半截闭合标签时 Flush 不发空段",
			chunks: []string{"<thought></thou"},
			want:   "",
		},
		{
			name:   "半截标签前缀由 Flush 原样吐出",
			chunks: []string{"正文<tho"},
			want:   "正文<tho",
		},
		{
			name:   "空块不打断前后正文",
			chunks: []string{"a<thought></thought>b"},
			want:   "ab",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &thoughtStreamFilter{}
			var b strings.Builder
			for _, c := range tc.chunks {
				for _, seg := range f.Feed(c) {
					b.WriteString(seg)
				}
			}
			for _, seg := range f.Flush() {
				b.WriteString(seg)
			}
			if got := b.String(); got != tc.want {
				t.Errorf("流式输出 = %q，期望 %q", got, tc.want)
			}
		})
	}
}

// TestThoughtStreamFilterHoldsTagPrefix 钉住"半截标签绝不漏给客户端"：
// 开标签前缀被切开时留住缓冲、块内闭合标签被切开时不提前渲染。
func TestThoughtStreamFilterHoldsTagPrefix(t *testing.T) {
	f := &thoughtStreamFilter{}

	// 开标签前缀被切开：半截标签留在缓冲，前面的正文立即发出
	if segs := f.Feed("hello<tho"); len(segs) != 1 || segs[0] != "hello" {
		t.Fatalf("应当只发出 hello 并留住半截标签，实际 %q", segs)
	}
	// 块内内容不能泄漏
	if segs := f.Feed("ught>goal: g"); len(segs) != 0 {
		t.Fatalf("块未闭合时不该输出任何段，实际 %q", segs)
	}
	// 闭合标签前缀跨 chunk：未补齐前不触发渲染
	if segs := f.Feed("</thou"); len(segs) != 0 {
		t.Fatalf("半截闭合标签不该触发渲染，实际 %q", segs)
	}
	// 闭合后整块渲染，段前按已有输出补一个空行
	want := "\n\n" + RenderThoughtMarkdown("goal: g")
	if segs := f.Feed("ght>"); len(segs) != 1 || segs[0] != want {
		t.Fatalf("闭合后应当渲染整块，实际 %q，期望 %q", segs, want)
	}
	for _, seg := range append(f.Flush(), "") {
		if strings.Contains(seg, "<thought") || strings.Contains(seg, "</thought") {
			t.Errorf("原始标签泄漏：%q", seg)
		}
	}
}

// TestThoughtStreamFilterByteByByte 逐字节喂一整套"正文 + 跨行结构化块 + 正文"：
// 流式拼接结果必须与非流式的 FormatThoughtsInText 完全一致，且任何一段都不含半截标签。
func TestThoughtStreamFilterByteByByte(t *testing.T) {
	full := "开场白<thought>goal: 逐字节\nstep: 第二步\nplan:\n- [x] 完成\n- [>] 进行</thought>收尾"

	f := &thoughtStreamFilter{}
	var b strings.Builder
	for i := 0; i < len(full); i++ {
		for _, seg := range f.Feed(full[i : i+1]) {
			if strings.Contains(seg, "<thought") || strings.Contains(seg, "</thought") {
				t.Fatalf("第 %d 字节处的输出泄漏了原始标签：%q", i, seg)
			}
			b.WriteString(seg)
		}
	}
	for _, seg := range f.Flush() {
		b.WriteString(seg)
	}

	want := FormatThoughtsInText(full)
	if got := b.String(); got != want {
		t.Errorf("逐字节流式输出 = %q，期望与非流式一致：%q", got, want)
	}
}

// TestThoughtStreamFilterByteByByteUnclosed 未闭合块（含尾部被截断的半截闭合标签）：
// 流式 Flush 的宽容渲染必须与非流式 FormatThoughtsInText 的尾部未闭合块同一口径。
func TestThoughtStreamFilterByteByByteUnclosed(t *testing.T) {
	full := "开场白<thought>goal: 未闭合\nstep: 尾巴断在</thou"

	f := &thoughtStreamFilter{}
	var b strings.Builder
	for i := 0; i < len(full); i++ {
		for _, seg := range f.Feed(full[i : i+1]) {
			b.WriteString(seg)
		}
	}
	for _, seg := range f.Flush() {
		b.WriteString(seg)
	}

	want := FormatThoughtsInText(full)
	if strings.Contains(want, "</thou") {
		t.Fatalf("非流式渲染泄漏了半截闭合标签：%q", want)
	}
	if got := b.String(); got != want {
		t.Errorf("逐字节流式输出 = %q，期望与非流式一致：%q", got, want)
	}
}

func TestThoughtStreamFilterFlushAndReset(t *testing.T) {
	f := &thoughtStreamFilter{}

	// 块内闭合前一个字节都不发
	if segs := f.Feed("<thought>goal: 没写完"); len(segs) != 0 {
		t.Fatalf("块未闭合时不该输出任何段，实际 %q", segs)
	}
	segs := f.Flush()
	if len(segs) != 1 || segs[0] != RenderThoughtMarkdown("goal: 没写完") {
		t.Fatalf("Flush 应当渲染未闭合的块，实际 %q", segs)
	}
	if again := f.Flush(); len(again) != 0 {
		t.Errorf("Flush 后状态应清空，实际再吐出 %q", again)
	}

	// Reset：上一轮的块内缓冲不能污染下一轮
	f.Feed("<thought>goal: 上一轮没闭合")
	f.Reset()
	if segs := f.Feed("新一轮正文"); len(segs) != 1 || segs[0] != "新一轮正文" {
		t.Errorf("Reset 后应当按全新状态透传正文，实际 %q", segs)
	}
}
