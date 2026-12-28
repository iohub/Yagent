package acp

import (
	"strings"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"

	"yagent/internal/messaging"
)

// updateKind 给一条 SessionUpdate 起个便于断言的名字（联合类型只能按成员判）。
func updateKind(u acpsdk.SessionUpdate) string {
	switch {
	case u.AgentMessageChunk != nil:
		return "agent_message_chunk"
	case u.AgentThoughtChunk != nil:
		return "agent_thought_chunk"
	case u.ToolCall != nil:
		return "tool_call"
	case u.ToolCallUpdate != nil:
		return "tool_call_update"
	case u.UserMessageChunk != nil:
		return "user_message_chunk"
	case u.Plan != nil:
		return "plan"
	case u.PlanUpdate != nil:
		return "plan_update"
	case u.PlanRemoved != nil:
		return "plan_removed"
	default:
		return "other"
	}
}

// updateText 取出一行正文（agent_message_chunk / agent_thought_chunk）。
func updateText(u acpsdk.SessionUpdate) string {
	switch {
	case u.AgentMessageChunk != nil && u.AgentMessageChunk.Content.Text != nil:
		return u.AgentMessageChunk.Content.Text.Text
	case u.AgentThoughtChunk != nil && u.AgentThoughtChunk.Content.Text != nil:
		return u.AgentThoughtChunk.Content.Text.Text
	default:
		return ""
	}
}

func chunkEvent(typ, agent, content string) *messaging.MessageEvent {
	return messaging.NewMessageEvent(typ, map[string]interface{}{
		"content": content,
		"agent":   agent,
	}, agent)
}

func TestEventToUpdateMapping(t *testing.T) {
	cases := []struct {
		name         string
		evt          *messaging.MessageEvent
		streamed     bool
		wantOK       bool
		wantKind     string
		wantText     string
		wantStreamed bool
	}{
		// ai_chunk 不再走 eventToUpdate：它要跨 chunk 缓冲 <thought> 块，是有状态处理，
		// 入口在 HandleEvent 的 handleChunk + thoughtStreamFilter；"子 Agent 的 chunk 丢弃"、
		// "空 chunk 丢弃"这两条判据原样搬到了那里，由 TestHandleEventChunkFilter 钉住。
		{
			name:   "director 的 thinking 转成 agent_thought_chunk 且不置流式标记",
			evt:    chunkEvent("thinking", "director", "想一下"),
			wantOK: true, wantKind: "agent_thought_chunk", wantText: "想一下",
		},
		{
			name:   "子 Agent 的 thinking 丢弃",
			evt:    chunkEvent("thinking", "Repo", "子 Agent 的思考"),
			wantOK: false,
		},
		{
			name:   "ai_response 在未流式时补发正文",
			evt:    messaging.NewMessageEvent("ai_response", "最终回答", directorAgentName),
			wantOK: true, wantKind: "agent_message_chunk", wantText: "最终回答", wantStreamed: true,
		},
		{
			name:   "ai_response 里的 <thought> 块先渲染成 markdown 再发",
			evt:    messaging.NewMessageEvent("ai_response", "前言<thought>goal: g</thought>后记", directorAgentName),
			wantOK: true, wantKind: "agent_message_chunk", wantStreamed: true,
			wantText: "前言\n\n" + RenderThoughtMarkdown("goal: g") + "\n\n后记",
		},
		{
			name:   "ai_response 只有空思考块时按空正文丢弃",
			evt:    messaging.NewMessageEvent("ai_response", "<thought>   </thought>", directorAgentName),
			wantOK: false,
		},
		{
			name:     "ai_response 在已流式时不重复发",
			evt:      messaging.NewMessageEvent("ai_response", "最终回答", directorAgentName),
			streamed: true, wantOK: false,
		},
		{
			name:   "非 director 的 ai_response 不发",
			evt:    messaging.NewMessageEvent("ai_response", "子 Agent 的回执", "Coding"),
			wantOK: false,
		},
		{
			name:   "无关事件忽略",
			evt:    messaging.NewMessageEvent("llm_call_start", map[string]interface{}{"model": "m"}, "director"),
			wantOK: false,
		},
		{
			name:   "nil 事件忽略",
			evt:    nil,
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			update, ok, marks := eventToUpdate(tc.evt, tc.streamed)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v，期望 %v", ok, tc.wantOK)
			}
			if !ok {
				if marks {
					t.Errorf("被丢弃的事件不该置流式标记")
				}
				return
			}
			if marks != tc.wantStreamed {
				t.Errorf("marksStreamed = %v，期望 %v", marks, tc.wantStreamed)
			}
			if got := updateKind(update); got != tc.wantKind {
				t.Fatalf("update kind = %q，期望 %q", got, tc.wantKind)
			}
			if tc.wantText != "" {
				if got := updateText(update); got != tc.wantText {
					t.Errorf("正文 = %q，期望 %q", got, tc.wantText)
				}
			}
		})
	}
}

func TestToolCallEvents(t *testing.T) {
	start := messaging.NewMessageEvent("tool_call_start", map[string]interface{}{
		"tool_name":    "read_file",
		"arguments":    `{"path":"a.go"}`,
		"tool_call_id": "call_1",
	}, "director")
	update, ok, marks := eventToUpdate(start, false)
	if !ok {
		t.Fatalf("tool_call_start 应当映射成一条更新")
	}
	if marks {
		t.Errorf("工具调用不是正文，不该置流式标记")
	}
	tc := update.ToolCall
	if tc == nil {
		t.Fatalf("update kind = %q，期望 tool_call", updateKind(update))
	}
	if tc.ToolCallId != "call_1" {
		t.Errorf("toolCallId = %q，期望 call_1", tc.ToolCallId)
	}
	if tc.Title != "read_file" {
		t.Errorf("title = %q，期望 read_file", tc.Title)
	}
	if tc.Kind != acpsdk.ToolKindRead {
		t.Errorf("kind = %q，期望 read", tc.Kind)
	}
	if tc.Status != acpsdk.ToolCallStatusInProgress {
		t.Errorf("status = %q，期望 in_progress", tc.Status)
	}
	if tc.Name == nil || *tc.Name != "read_file" {
		t.Errorf("name = %v，期望 read_file", tc.Name)
	}
	if got := string(tc.RawInput); got != `{"path":"a.go"}` {
		t.Errorf("rawInput = %q，期望原样的 JSON 对象", got)
	}

	// tool_call_result：完成态 + 正文内容
	result := messaging.NewMessageEvent("tool_call_result", map[string]interface{}{
		"tool_name":    "read_file",
		"result":       "package main",
		"tool_call_id": "call_1",
	}, "director")
	update, ok, _ = eventToUpdate(result, false)
	if !ok || update.ToolCallUpdate == nil {
		t.Fatalf("tool_call_result 应当映射成 tool_call_update")
	}
	tu := update.ToolCallUpdate
	if tu.ToolCallId != "call_1" {
		t.Errorf("toolCallId = %q，期望 call_1", tu.ToolCallId)
	}
	if status, _ := tu.Status.Value(); status != acpsdk.ToolCallStatusCompleted {
		t.Errorf("status = %q，期望 completed", status)
	}
	content, _ := tu.Content.Value()
	if len(content) != 1 || content[0].Content == nil || content[0].Content.Content.Text == nil {
		t.Fatalf("content 应当是一条文本块，实际 %+v", content)
	}
	if got := content[0].Content.Content.Text.Text; got != "package main" {
		t.Errorf("结果正文 = %q，期望 package main", got)
	}

	// 缺 tool_call_id 的两条事件都丢弃（没有 id 就没法把 start 与 result 对上）
	for _, typ := range []string{"tool_call_start", "tool_call_result"} {
		evt := messaging.NewMessageEvent(typ, map[string]interface{}{
			"tool_name": "read_file", "result": "x", "arguments": "{}",
		}, "director")
		if _, ok, _ := eventToUpdate(evt, false); ok {
			t.Errorf("%s 缺 tool_call_id 时应当丢弃", typ)
		}
	}
}

func TestToolCallResultTruncated(t *testing.T) {
	big := strings.Repeat("x", maxToolResultBytes+100)
	evt := messaging.NewMessageEvent("tool_call_result", map[string]interface{}{
		"tool_name":    "run_bash",
		"result":       big,
		"tool_call_id": "call_big",
	}, "Coding")
	update, ok, _ := eventToUpdate(evt, false)
	if !ok || update.ToolCallUpdate == nil {
		t.Fatalf("超长结果也应当发出来（截断而不是丢弃）")
	}
	content, _ := update.ToolCallUpdate.Content.Value()
	if len(content) != 1 || content[0].Content == nil || content[0].Content.Content.Text == nil {
		t.Fatalf("content 应当是一条文本块")
	}
	got := content[0].Content.Content.Text.Text
	if len(got) > maxToolResultBytes+64 {
		t.Errorf("截断后长度 %d 超出上限（%d + 提示行）", len(got), maxToolResultBytes)
	}
	if !strings.Contains(got, "[truncated]") {
		t.Errorf("截断必须留下可见说明，实际 %q", got[len(got)-40:])
	}
}

func TestToolKindMapping(t *testing.T) {
	cases := []struct {
		tool string
		want acpsdk.ToolKind
	}{
		{"read_file", acpsdk.ToolKindRead},
		{"list_dir", acpsdk.ToolKindRead},
		{"print_dir_tree", acpsdk.ToolKindRead},
		{"search_by_regex", acpsdk.ToolKindSearch},
		{"semantic_search", acpsdk.ToolKindSearch},
		{"query_code_skeleton", acpsdk.ToolKindSearch},
		{"query_code_snippet", acpsdk.ToolKindSearch},
		{"find_function_callee", acpsdk.ToolKindSearch},
		{"find_function_caller", acpsdk.ToolKindSearch},
		{"query_call_graph", acpsdk.ToolKindSearch},
		{"list_notes", acpsdk.ToolKindSearch},
		{"read_note", acpsdk.ToolKindSearch},
		{"read_artifact", acpsdk.ToolKindSearch},
		{"read_blueprint", acpsdk.ToolKindSearch},
		{"load_tool", acpsdk.ToolKindSearch},
		{"create_file", acpsdk.ToolKindEdit},
		{"search_replace_in_file", acpsdk.ToolKindEdit},
		{"delete_file", acpsdk.ToolKindDelete},
		{"rename_file", acpsdk.ToolKindMove},
		{"run_bash", acpsdk.ToolKindExecute},
		{"thinking", acpsdk.ToolKindThink},
		{"micro_agent", acpsdk.ToolKindThink},
		{"deepthinking", acpsdk.ToolKindThink},
		{"design", acpsdk.ToolKindThink},
		{"browser_navigate", acpsdk.ToolKindFetch},
		{"browser_click", acpsdk.ToolKindFetch},
		{"delegate_coding", acpsdk.ToolKindOther},
		{"ask_user_for_help", acpsdk.ToolKindOther},
		{"agent_exit", acpsdk.ToolKindOther},
		{"", acpsdk.ToolKindOther},
	}
	for _, tc := range cases {
		if got := toolKind(tc.tool); got != tc.want {
			t.Errorf("toolKind(%q) = %q，期望 %q", tc.tool, got, tc.want)
		}
	}
}

func TestBlocksToText(t *testing.T) {
	cases := []struct {
		name   string
		blocks []acpsdk.ContentBlock
		want   string
	}{
		{
			name:   "纯文本原样",
			blocks: []acpsdk.ContentBlock{acpsdk.TextBlock("修一下这个 bug")},
			want:   "修一下这个 bug",
		},
		{
			name: "多块用空行拼",
			blocks: []acpsdk.ContentBlock{
				acpsdk.TextBlock("第一段"),
				acpsdk.TextBlock("第二段"),
			},
			want: "第一段\n\n第二段",
		},
		{
			name: "resource 带文件名头",
			blocks: []acpsdk.ContentBlock{acpsdk.ResourceBlock(acpsdk.EmbeddedResourceResource{
				TextResourceContents: &acpsdk.TextResourceContents{
					Uri:  "file:///repo/main.go",
					Text: "package main",
				},
			})},
			want: "[main.go]\npackage main",
		},
		{
			name: "resource_link 提名字与 uri",
			blocks: []acpsdk.ContentBlock{
				acpsdk.ResourceLinkBlock("main.go", "file:///repo/main.go"),
			},
			want: "[main.go](file:///repo/main.go)",
		},
		{
			name: "image 与 audio 忽略",
			blocks: []acpsdk.ContentBlock{
				acpsdk.ImageBlock("aGVsbG8=", "image/png"),
				acpsdk.TextBlock("看图"),
				acpsdk.AudioBlock("aGVsbG8=", "audio/wav"),
			},
			want: "看图",
		},
		{
			name:   "空块列表得到空串",
			blocks: nil,
			want:   "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := blocksToText(tc.blocks); got != tc.want {
				t.Errorf("blocksToText = %q，期望 %q", got, tc.want)
			}
		})
	}
}

// syncUpdates 用一次 Initialize 往返当屏障：客户端收到响应之前会先处理完此前已入队的
// session/update 通知（SDK 的 notificationWatermark），这样紧跟其后断言 updates 才稳定 ——
// 通知是异步入队分发的，agent 侧写完返回时客户端回调可能还没跑。
func syncUpdates(t *testing.T, h *testHarness) {
	t.Helper()
	if _, err := h.conn.Initialize(t.Context(), acpsdk.InitializeRequest{ProtocolVersion: 1}); err != nil {
		t.Fatalf("用 Initialize 当屏障失败: %v", err)
	}
}

// TestHandleEventChunkFilter 钉住 ai_chunk 在 HandleEvent 里的分流与流式出口：
// 只认 director 的 chunk、空 chunk 丢弃、<thought> 块跨 chunk 缓冲到闭合才渲染成
// markdown（原始标签一个字节都不许漏给客户端）。
func TestHandleEventChunkFilter(t *testing.T) {
	h := newTestHarness(t, fakeRunner{}) // 本用例只喂事件、不跑 Prompt，Runner 不会被动用
	s := newSession("sess_chunk", t.TempDir(), h.agent)
	s.resetTurn()

	// 子 Agent 的 chunk 丢弃：不进过滤器、不发更新、不置流式标记
	s.HandleEvent(chunkEvent("ai_chunk", "Coding", "<thought>goal: 子 Agent 的块"))
	if s.streamedThisTurn() {
		t.Errorf("子 Agent 的 chunk 不该置流式标记")
	}
	syncUpdates(t, h)
	if n := len(h.client.lastUpdates()); n != 0 {
		t.Fatalf("子 Agent 的 chunk 不该发出更新，实际 %d 条", n)
	}

	// director 的 <thought> 块跨 chunk：闭合前全在缓冲里，一个字节都不发
	s.HandleEvent(chunkEvent("ai_chunk", directorAgentName, "<thought>goal: 目标"))
	if s.streamedThisTurn() {
		t.Errorf("全被缓冲时不该置流式标记（置了会吞掉收尾补发）")
	}
	syncUpdates(t, h)
	if n := len(h.client.lastUpdates()); n != 0 {
		t.Fatalf("未闭合的 <thought> 块不该发更新（否则半截标签就泄漏了），实际 %d 条", n)
	}

	// 闭合标签 + 正文：块渲染成引用块，正文原样跟上（块后补空行）
	s.HandleEvent(chunkEvent("ai_chunk", directorAgentName, "</thought>正文"))
	syncUpdates(t, h)
	updates := h.client.lastUpdates()
	if len(updates) != 2 {
		t.Fatalf("闭合后应当发出两段（渲染块 + 正文），实际 %d 条", len(updates))
	}
	wantBlock := RenderThoughtMarkdown("goal: 目标")
	if got := updateText(updates[0]); got != wantBlock {
		t.Errorf("渲染块 = %q，期望 %q", got, wantBlock)
	}
	if got := updateText(updates[1]); got != "\n\n正文" {
		t.Errorf("块后正文 = %q，期望以空行开头", got)
	}
	for _, u := range updates {
		if txt := updateText(u); strings.Contains(txt, "<thought>") || strings.Contains(txt, "</thought>") {
			t.Errorf("原始标签泄漏到客户端：%q", txt)
		}
	}
	if !s.streamedThisTurn() {
		t.Errorf("发出过正文后应当置流式标记")
	}

	// 新一轮：空 chunk 与空思考块都丢弃（发了空 chunk 会置流式标记，收尾那条唯一正文就补不出来）
	s.resetTurn()
	s.HandleEvent(chunkEvent("ai_chunk", directorAgentName, ""))
	s.HandleEvent(chunkEvent("ai_chunk", directorAgentName, "<thought>   </thought>"))
	if s.streamedThisTurn() {
		t.Errorf("空 chunk / 空思考块不该置流式标记")
	}
	syncUpdates(t, h)
	if got := len(h.client.lastUpdates()); got != len(updates) {
		t.Errorf("空 chunk / 空思考块不该发出更新，多出 %d 条", got-len(updates))
	}
}

func TestTruncateBytesKeepsUTF8Intact(t *testing.T) {
	// 每个汉字 3 字节：截到 4 字节时必须退到第一个完整字符之后，不能切出半个字。
	s := "中文字符"
	got := truncateBytes(s, 4)
	if !strings.HasPrefix(got, "中") {
		t.Fatalf("截断后前缀 = %q，期望保留完整的第一个汉字", got)
	}
	if strings.Contains(got, "\ufffd") {
		t.Errorf("截断切出了半个字符：%q", got)
	}
	if !strings.Contains(got, "[truncated]") {
		t.Errorf("截断要有可见说明，实际 %q", got)
	}
	if short := truncateBytes("ok", 10); short != "ok" {
		t.Errorf("未超限时原样返回，实际 %q", short)
	}
}
