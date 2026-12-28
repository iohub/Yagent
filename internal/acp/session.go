// session.go — ACP 会话状态与"总线事件 → session/update"的映射。
//
// 映射逻辑除了 ai_chunk（有状态：要缓冲跨 chunk 的 <thought> 块，见 thought_markdown.go）
// 全是纯函数（eventToUpdate / toolKind / blocksToText / permissionOptions …）：
// 它们是"一条 yagent 事件在 IDE 里长什么样"的唯一判据，抽出来才能表驱动钉住
// （session_test.go / permission_test.go），而不是靠跑一整轮 agent 才验得到。
package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"unicode/utf8"

	acpsdk "github.com/coder/acp-go-sdk"

	"yagent/internal/memory"
	"yagent/internal/messaging"
)

// directorAgentName 是 Director 主循环发布 ai_chunk / thinking / ai_response 时用的 agent 名。
// 出处：internal/agents/director/planner_llm.go（thinking / ai_response 的 payload["agent"]
// 与 Source 都是 "director"）与 planner_steer_interrupt.go（ai_chunk 同理）。
// 子 Agent 的流（"Coding" / "Repo" …）在 ACP 里没有展示位，一并丢弃 —— 丢错方向是
// "IDE 里出现别人说的话"，所以这个判据只认一个常量。
const directorAgentName = "director"

// maxToolResultBytes 是 tool_call_result 进 ACP 的截断上限（约 4KB，不切断多字节字符）。
// IDE 侧渲染全文比 TUI 更贵，而摘要足够看清"这个工具回了什么"。
const maxToolResultBytes = 4096

// Session 是一个 ACP 会话。id / cwd / mem 在 NewSession 时定下；cancel / streamed / filter
// 是"这一轮"的（resetTurn 每轮清零）：cancel 是正在跑的那一轮的 task ctx cancel
// （Agent.Cancel 会调它），streamed 记本轮是否已经流式发过 agent_message_chunk（收尾决定
// 要不要补发 ai_response 的全文），filter 是把流式 <thought> 块渲染成 markdown 的状态机
// （标签会跨 chunk 边界，状态必须跨事件保留）。
//
// 与之相对，plan* 那几个字段是**会话级**的：计划跨步、跨轮演进，resetTurn 刻意不重置
// （理由见 resetTurn 里的注释）。
//
// filter 与 streamed 一样被两个 goroutine 碰（HandleEvent 在 dispatcher 消费 goroutine 上，
// FlushThoughts 在 Prompt 主 goroutine 上），所以一律在 mu 里动；plan 状态同样只在 mu 里动。
type Session struct {
	id    acpsdk.SessionId
	cwd   string
	mem   *memory.ConversationMemory
	agent *Agent

	mu       sync.Mutex
	cancel   context.CancelFunc
	streamed bool
	filter   thoughtStreamFilter

	// —— 计划（plan）状态：会话级，跨步跨轮演进，resetTurn 刻意不清（理由见那里）——
	//
	// planCapable：Initialize 里 client 是否声明了 clientCapabilities.plan（非 nil 即
	// 支持 plan_update / plan_removed 两个 UNSTABLE 变体）。false 时降级用稳定的
	// plan 变体（见 plan.go）。
	planCapable bool
	// planID：本会话固定的 plan 标识，同一 id 反复全量替换（见 plan.go 的 sessionPlanID）。
	planID string
	// planSent：本会话是否已经给客户端发过一份非空计划 —— plan_removed 的前置条件。
	planSent bool
	// planDigest：上一次发出的 entries 的摘要，用来跳过没变的计划：Director 每一步
	// 都会把同一份 <thought> 块重新发一遍。
	planDigest string
}

func newSession(id acpsdk.SessionId, cwd string, a *Agent) *Session {
	return &Session{
		id:          id,
		cwd:         cwd,
		mem:         memory.NewConversationMemory(300),
		agent:       a,
		planCapable: a.clientPlanCapable(), // 取 Initialize 协商出来的当前值（协议不保证它先到）
		planID:      sessionPlanID,
	}
}

// setPlanCapable 更新本会话的 plan 能力。Initialize 协商出结果之后由 Agent 传播过来：
// 协议没规定 Initialize 一定早于 session/new，晚到的能力也得让已有会话用上。
func (s *Session) setPlanCapable(v bool) {
	s.mu.Lock()
	s.planCapable = v
	s.mu.Unlock()
}

// ID / Cwd 是 Runner 实现方（含外部包）读得到的会话坐标。
func (s *Session) ID() acpsdk.SessionId { return s.id }
func (s *Session) Cwd() string          { return s.cwd }

func (s *Session) setCancel(cancel context.CancelFunc) {
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()
}

// cancelTurn 只取消正在跑的这一轮；没有在跑就是 no-op（Agent.Cancel 在等待锁期间也可能到）。
func (s *Session) cancelTurn() {
	s.mu.Lock()
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Session) resetTurn() {
	s.mu.Lock()
	s.streamed = false
	s.filter.Reset() // 上一轮的半截标签/块内缓冲不能污染新一轮
	// 计划状态（planCapable / planID / planSent / planDigest）刻意**不**在这里重置：
	// 一份任务是跨步、跨轮演进的（用户追问时 Director 还会接着同一份 plan 往下推），
	// 每轮清零会让同一份计划被当成新计划重发一遍（IDE 里闪一下），plan_removed 的
	// 前置条件也会失效。planID 更是整个会话一份 —— 换 id 只在 newSession 时发生。
	s.mu.Unlock()
}

func (s *Session) markStreamed() {
	s.mu.Lock()
	s.streamed = true
	s.mu.Unlock()
}

func (s *Session) streamedThisTurn() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.streamed
}

// Consume 让 Session 直接当 dispatcher 的（旧版）消费者用。
func (s *Session) Consume(evt *messaging.MessageEvent) error {
	s.HandleEvent(evt)
	return nil
}

// HandleEvent 把一条总线事件映射成 0..N 条 ACP session 更新并发出去。
// 它跑在 dispatcher 的消费 goroutine 上：不阻塞、不重入 dispatcher（Publish 会死锁）。
//
// ai_chunk 不走 eventToUpdate：它是有状态流（<thought> 块会跨 chunk 边界），必须先喂
// thoughtStreamFilter 再决定发什么（见 thought_markdown.go），所以单独分流。
//
// thinklink_entry 同理不进纯函数：计划要去重、要判断该不该发 plan_removed，判据依赖
// 会话级状态（发过什么、client 支持哪种变体），入口是 handleThinklinkEntry（见 plan.go）。
func (s *Session) HandleEvent(evt *messaging.MessageEvent) {
	if evt != nil && string(evt.Type) == "ai_chunk" {
		s.handleChunk(evt)
		return
	}
	if evt != nil && string(evt.Type) == "thinklink_entry" {
		s.handleThinklinkEntry(evt)
		return
	}
	update, ok, marksStreamed := eventToUpdate(evt, s.streamedThisTurn())
	if !ok {
		return
	}
	if marksStreamed {
		s.markStreamed()
	}
	if err := s.agent.sessionUpdate(s, update); err != nil {
		slog.Warn("acp: session/update 发送失败", "session", string(s.id), "error", err)
	}
}

// handleChunk 是 director 流式正文的入口。子 Agent 的 chunk 一律丢弃（ACP 没有它们的
// 展示位 —— 丢错方向就是 IDE 里出现别人说的话），空 chunk 也丢（发了空 chunk 会置
// streamed，非流式引擎那一轮唯一的正文就再也补不出来）：判据与 eventToUpdate 原样保留。
//
// 正文喂给 filter 后逐段发出：块外正文立即流出去，<thought> 块在闭合时整段渲染成 markdown。
func (s *Session) handleChunk(evt *messaging.MessageEvent) {
	content, agent, _ := contentAndAgent(evt.Content)
	if agent != directorAgentName || content == "" {
		return
	}
	s.mu.Lock()
	segs := s.filter.Feed(content)
	s.mu.Unlock()
	s.sendMessageSegments(segs)
}

// FlushThoughts 冲刷流式过滤器的残留：模型漏写 </thought> 时块内正文全在缓冲里，
// 不冲出来这一轮思考就整段丢了。收尾在 Prompt 里调（runner.Run 返回之后）。
func (s *Session) FlushThoughts() {
	s.mu.Lock()
	segs := s.filter.Flush()
	s.mu.Unlock()
	s.sendMessageSegments(segs)
}

// sendMessageSegments 逐段发 agent_message_chunk（锁内不碰 IO：Feed/Flush 拿到段就放锁）。
// 至少有一段真发出去才置流式标记 —— 全被缓冲（块还没闭合）时置了会吞掉收尾补发。
func (s *Session) sendMessageSegments(segs []string) {
	sent := false
	for _, seg := range segs {
		if seg == "" {
			continue
		}
		if err := s.agent.sessionUpdate(s, acpsdk.UpdateAgentMessageText(seg)); err != nil {
			slog.Warn("acp: session/update 发送失败", "session", string(s.id), "error", err)
			continue
		}
		sent = true
	}
	if sent {
		s.markStreamed()
	}
}

// eventToUpdate 是纯函数：一条总线事件 → 一条 ACP session 更新。
//
//   - ok=false：这条事件不该转发（子 Agent 的流、无关类型、缺关键字段、空正文）。
//   - marksStreamed=true：这条更新是一条 agent 正文（本轮已经流式发过，收尾不再补发全文）。
//
// ai_chunk 不在这里：它要跨 chunk 缓冲 <thought> 块，是有状态处理，入口在 HandleEvent 的
// handleChunk + thoughtStreamFilter。这个函数保持纯，才好在 session_test.go 里表驱动钉住映射。
//
// 空正文刻意丢弃而不是发一条空 chunk：发空 chunk 会把 streamed 置真，于是非流式引擎
// 那一轮的唯一一条正文再也补不出来。
func eventToUpdate(evt *messaging.MessageEvent, streamed bool) (update acpsdk.SessionUpdate, ok bool, marksStreamed bool) {
	if evt == nil {
		return acpsdk.SessionUpdate{}, false, false
	}
	switch string(evt.Type) {
	case "thinking":
		content, agent, _ := contentAndAgent(evt.Content)
		if agent != directorAgentName || content == "" {
			return acpsdk.SessionUpdate{}, false, false
		}
		return acpsdk.UpdateAgentThoughtText(content), true, false

	case "tool_call_start":
		m := contentMap(evt.Content)
		id := stringField(m, "tool_call_id")
		if id == "" {
			return acpsdk.SessionUpdate{}, false, false
		}
		name := stringField(m, "tool_name")
		title := name
		if title == "" {
			title = "tool"
		}
		opts := []acpsdk.ToolCallStartOpt{
			acpsdk.WithStartKind(toolKind(name)),
			acpsdk.WithStartStatus(acpsdk.ToolCallStatusInProgress),
		}
		if name != "" {
			opts = append(opts, acpsdk.WithStartName(name))
		}
		if args := stringField(m, "arguments"); args != "" {
			opts = append(opts, acpsdk.WithStartRawInput(rawJSONOrString(args)))
		}
		return acpsdk.StartToolCall(acpsdk.ToolCallId(id), title, opts...), true, false

	case "tool_call_result":
		m := contentMap(evt.Content)
		id := stringField(m, "tool_call_id")
		if id == "" {
			return acpsdk.SessionUpdate{}, false, false
		}
		text := truncateBytes(stringField(m, "result"), maxToolResultBytes)
		return acpsdk.UpdateToolCall(acpsdk.ToolCallId(id),
			acpsdk.WithUpdateStatus(acpsdk.ToolCallStatusCompleted),
			acpsdk.WithUpdateContent([]acpsdk.ToolCallContent{
				acpsdk.ToolContent(acpsdk.TextBlock(text)),
			}),
		), true, false

	case "ai_response":
		// 只有"这一轮还没流过正文"时才补这一条：流式引擎的 ai_chunk 已经把全文发完了，
		// 再发一遍 ai_response 就是 IDE 里看到两遍回答。Source 不是 director 的回执不发。
		if streamed || evt.Source != directorAgentName {
			return acpsdk.SessionUpdate{}, false, false
		}
		text, _ := evt.Content.(string)
		if text == "" {
			return acpsdk.SessionUpdate{}, false, false
		}
		// 非流式全文里同样可能带 <thought> 块：先渲染成 markdown 再发，否则 IDE 里
		// 就是一堆裸标签。只含空块时 formatted 为空，同样按空正文丢弃（理由同上）。
		formatted := FormatThoughtsInText(text)
		if formatted == "" {
			return acpsdk.SessionUpdate{}, false, false
		}
		return acpsdk.UpdateAgentMessageText(formatted), true, true
	}
	return acpsdk.SessionUpdate{}, false, false
}

// toolKindByName 是 tool_name → ACP ToolKind 的表（每个值都是 IDE 选图标/UI 的依据）。
// 表外的名字一律 other；唯一的前缀规则是 browser_* → fetch。
var toolKindByName = map[string]acpsdk.ToolKind{
	// 文件读
	"read_file":      acpsdk.ToolKindRead,
	"list_dir":       acpsdk.ToolKindRead,
	"print_dir_tree": acpsdk.ToolKindRead,
	// 搜索与知识查询
	"search_by_regex":      acpsdk.ToolKindSearch,
	"semantic_search":      acpsdk.ToolKindSearch,
	"query_code_skeleton":  acpsdk.ToolKindSearch,
	"query_code_snippet":   acpsdk.ToolKindSearch,
	"find_function_callee": acpsdk.ToolKindSearch,
	"find_function_caller": acpsdk.ToolKindSearch,
	"query_call_graph":     acpsdk.ToolKindSearch,
	"list_notes":           acpsdk.ToolKindSearch,
	"read_note":            acpsdk.ToolKindSearch,
	"read_artifact":        acpsdk.ToolKindSearch,
	"read_blueprint":       acpsdk.ToolKindSearch,
	"load_tool":            acpsdk.ToolKindSearch,
	// 写
	"create_file":            acpsdk.ToolKindEdit,
	"search_replace_in_file": acpsdk.ToolKindEdit,
	"delete_file":            acpsdk.ToolKindDelete,
	"rename_file":            acpsdk.ToolKindMove,
	// 命令
	"run_bash": acpsdk.ToolKindExecute,
	// 思考类工具
	"thinking":     acpsdk.ToolKindThink,
	"micro_agent":  acpsdk.ToolKindThink,
	"deepthinking": acpsdk.ToolKindThink,
	"design":       acpsdk.ToolKindThink,
}

func toolKind(name string) acpsdk.ToolKind {
	if k, ok := toolKindByName[name]; ok {
		return k
	}
	if strings.HasPrefix(name, "browser_") {
		return acpsdk.ToolKindFetch
	}
	return acpsdk.ToolKindOther
}

// blocksToText 把 ACP prompt 的内容块拼成一条用户消息。
//
// text 原样；resource 的文本体加一行"文件名 (uri)"头；resource_link 只提一句 uri/name；
// image / audio 忽略 —— Initialize 刻意不广告这两种能力（内部没有多模态通道），
// 客户端发了也不该把 base64 塞进上下文。
func blocksToText(blocks []acpsdk.ContentBlock) string {
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		switch {
		case b.Text != nil:
			if b.Text.Text != "" {
				parts = append(parts, b.Text.Text)
			}
		case b.Resource != nil:
			trc := b.Resource.Resource.TextResourceContents
			if trc == nil {
				continue // 二进制 blob：没有可读的文本体
			}
			parts = append(parts, fmt.Sprintf("[%s]\n%s", resourceLabel(trc.Uri), trc.Text))
		case b.ResourceLink != nil:
			name, uri := b.ResourceLink.Name, b.ResourceLink.Uri
			switch {
			case name != "" && uri != "":
				parts = append(parts, fmt.Sprintf("[%s](%s)", name, uri))
			case uri != "":
				parts = append(parts, uri)
			case name != "":
				parts = append(parts, name)
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

// resourceLabel 是嵌入资源那一行头里的"文件名"：uri 的最后一段，取不到就退回整个 uri。
func resourceLabel(uri string) string {
	if uri == "" {
		return "resource"
	}
	if i := strings.LastIndex(uri, "/"); i >= 0 && i+1 < len(uri) {
		return uri[i+1:]
	}
	return uri
}

// contentAndAgent 读 ai_chunk / thinking 的 payload：两者都是 map{content, agent}
// （thinking 另有 model，这里不关心）。
func contentAndAgent(v interface{}) (content, agent string, ok bool) {
	m := contentMap(v)
	if m == nil {
		return "", "", false
	}
	return stringField(m, "content"), stringField(m, "agent"), true
}

func contentMap(v interface{}) map[string]interface{} {
	switch m := v.(type) {
	case map[string]interface{}:
		return m
	case map[string]string:
		out := make(map[string]interface{}, len(m))
		for k, val := range m {
			out[k] = val
		}
		return out
	default:
		return nil
	}
}

func stringField(m map[string]interface{}, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

// rawJSONOrString 让 rawInput 保持"模型给的参数就是 JSON 对象"的形状：合法 JSON 原样进去
// （json.RawMessage 不经 json.Marshal 的字符串转义），否则退成字符串，总之不丢参数。
func rawJSONOrString(args string) interface{} {
	trimmed := strings.TrimSpace(args)
	if trimmed == "" {
		return nil
	}
	if json.Valid([]byte(trimmed)) {
		return json.RawMessage(trimmed)
	}
	return args
}

// truncateBytes 把 s 截到不超过 max 字节，且不切断多字节字符；截断时补一行可见说明。
func truncateBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "\n… [truncated]"
}
