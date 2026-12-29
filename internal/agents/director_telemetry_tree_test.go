package agents

// director_telemetry_tree_test.go — 设计文档 §10 P0 第 5 条点名的「端到端 span 树断言」：
// 用 internal/llm/scripted 的可编程引擎跑一局 Director → delegate_repo → 子 Agent，
// 再把 jsonl 里的**全部** span 读回来，按「一棵树」而不是「几个点」来断言。
//
// 与 director_telemetry_chain_test.go 的分工：那条用例用手写 mock 队列钉相邻两跳的父子链
// （root → delegate_repo → invoke_agent repo → list_dir）；这条用例钉整棵树的**完整性与
// 计数**：root 恰好 1 个、chat ≥ 2、execute_tool ≥ 1、子 invoke_agent ≥ 1、无孤儿 span、
// span_id 唯一、全树同一条 trace_id、并行批的兄弟 span 同父。
//
// 为什么必须套 llm.NewTracingEngine：chat span 的唯一来源就是它（§7 埋点 #2）。夹具把引擎
// 直接交给 Director 时不会经过生产装配 wrapEngine，所以这里显式套上同一个装饰器 ——
// 断言的对象是「生产装饰链下 span 树长什么样」，不是「夹具自己伸手造几个 span」。
//
// 不写 t.Parallel()：遥测是进程级单例，Init 会替换全局 store，并行用例会互相打桩。
// 默认 off 由 main_test.go 的 TestMain 设置（YAGENT_TELEMETRY=off），这里用
// telemetry.Init 的显式字段打开它 —— 显式字段优先于环境变量。

import (
	"context"
	"strings"
	"testing"
	"time"

	"yagent/internal/llm"
	"yagent/internal/telemetry"
	"yagent/internal/telemetry/genai"
)

// treeSpanKinds 是 telemetry.SpanKind 的全集小写名（jsonl 里 kind 字段的合法取值）。
var treeSpanKinds = map[string]bool{
	"internal": true, "client": true, "server": true, "producer": true, "consumer": true,
}

func TestE2E_ScriptedTelemetrySpanTree(t *testing.T) {
	dir := t.TempDir()
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: dir}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	workDir := t.TempDir()
	if err := writeFile(t, workDir, "main.go", "package main\n\nfunc main() {}\n"); err != nil {
		t.Fatalf("write main.go: %v", err)
	}

	// 剧本（scripted 按 Agent 身份分派，不看全局调用序号）：
	//   director：委派 repo 一次，然后纯文本收尾；
	//   repo：一轮里发两个只读工具（并行批的兄弟），再用 agent_exit 收尾
	//         （ProfileRepo.RequiresExit —— repo.prompt.md 的交付契约挂在 agent_exit 上）。
	engine := newScripted(map[string][]scriptStep{
		"director": {
			toolCallStep("delegate_repo", map[string]interface{}{"task": "分析项目结构"}),
			fixed(textResponse("分析完成")),
		},
		"repo": {
			treeTwoReadOnlyCallsStep(),
			fixed(exitWithHandoff("项目结构分析完成", "根目录只有 main.go", [2]string{"只有 main.go", "main.go:1"})),
		},
	})

	// chat span 走 TracingEngine（与生产 wrapEngine 同层：Tracing 贴真实调用层）。
	traced := llm.NewTracingEngine(engine, "scripted")
	director := newFullChainDirector(t, workDir, traced)
	director.SetBoardScope("e2e-session-telemetry-tree", "e2e-task-telemetry-tree")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := director.Run(ctx, "请分析项目结构"); err != nil {
		t.Fatalf("director.Run: %v", err)
	}
	// 读文件之前必须先把缓冲 flush 干净（Shutdown 幂等，Cleanup 里那次是兜底）。
	if err := telemetry.Shutdown(context.Background()); err != nil {
		t.Fatalf("telemetry.Shutdown: %v", err)
	}

	spans := treeSpans(t, readExecutorTelemetryLines(t, dir))
	if len(spans) == 0 {
		t.Fatal("遥测落盘了但一条 span 都没有 —— 埋点或落盘没生效")
	}

	// ── root：恰好 1 个、parent_id 为空、name 是 director 的 invoke_agent ──────────
	root := treeRoot(t, spans)
	rootID, _ := root["span_id"].(string)
	rootTrace, _ := root["trace_id"].(string)
	if rootID == "" {
		t.Fatalf("root span 没有 span_id: %v", root)
	}
	if rootTrace == "" {
		t.Fatal("root span 没有 trace_id")
	}
	if root["parent_id"] != "" {
		t.Errorf("root.parent_id = %v, want 空（根 span 不得挂到别人下面）", root["parent_id"])
	}
	if got, want := root["name"], genai.SpanNameInvokeAgent("director"); got != want {
		t.Errorf("root.name = %v, want %v", got, want)
	}

	// ── 全树不变量：span_id 唯一、name 非空、kind 合法、同一个 trace_id ──────────
	byID := make(map[string]map[string]any, len(spans))
	for i, sp := range spans {
		id, _ := sp["span_id"].(string)
		if id == "" {
			t.Errorf("第 %d 个 span（%v）没有 span_id", i, sp["name"])
			continue
		}
		if _, dup := byID[id]; dup {
			t.Errorf("span_id 重复：%s（name=%v）—— 父子关系将无法唯一确定", id, sp["name"])
			continue
		}
		byID[id] = sp
		if name, _ := sp["name"].(string); strings.TrimSpace(name) == "" {
			t.Errorf("span %s 的 name 为空", id)
		}
		if kind, _ := sp["kind"].(string); !treeSpanKinds[kind] {
			t.Errorf("span %s（%v）的 kind = %q 不在合法集合里", id, sp["name"], kind)
		}
		if got, _ := sp["trace_id"].(string); got != rootTrace {
			t.Errorf("span %s（%v）的 trace_id = %q, want %q（一次 task 一条 trace）",
				id, sp["name"], got, rootTrace)
		}
	}

	// ── 无孤儿 span：除 root 外每个 span 的 parent_id 都必须在本次集合里 ──────────
	orphans := 0
	for _, sp := range spans {
		pid, _ := sp["parent_id"].(string)
		if pid == "" {
			if sid, _ := sp["span_id"].(string); sid != rootID {
				orphans++
				t.Errorf("span %v（%s）既不是 root 也没有 parent_id —— 孤儿 span", sp["name"], sid)
			}
			continue
		}
		if _, ok := byID[pid]; !ok {
			orphans++
			t.Errorf("span %v 的 parent_id = %q 不在本次 span 集合里 —— 孤儿 span", sp["name"], pid)
		}
	}

	// ── 计数类断言（§10 P0 第 5 条）：chat ≥ 2、execute_tool ≥ 1、子 invoke_agent ≥ 1 ──
	var chats, tools int
	var subAgents []map[string]any
	for _, sp := range spans {
		switch treeOperation(sp) {
		case genai.OperationChat:
			chats++
			treeAssertChatShape(t, sp)
		case genai.OperationExecuteTool:
			tools++
			treeAssertExecuteToolShape(t, sp)
		case genai.OperationInvokeAgent:
			if id, _ := sp["span_id"].(string); id == rootID {
				continue
			}
			subAgents = append(subAgents, sp)
		}
	}
	if chats < 2 {
		t.Errorf("chat span = %d, want ≥ 2（Director 一次 + 子 Agent 至少一次）；已落 span：%s",
			chats, treeSpanNames(spans))
	}
	if tools < 1 {
		t.Errorf("execute_tool span = %d, want ≥ 1（委派本身也是一次工具调用）；已落 span：%s",
			tools, treeSpanNames(spans))
	}
	if len(subAgents) == 0 {
		t.Fatalf("没有任何子 invoke_agent span；已落 span：%s", treeSpanNames(spans))
	}

	// ── 子 invoke_agent：不是 director、不冒充 root、父必须是某个 execute_tool ──────
	for _, sub := range subAgents {
		attrs := treeAttrs(sub)
		name, _ := attrs[genai.AttrAgentName].(string)
		if name == "" {
			t.Errorf("子 invoke_agent（%v）缺 %s", sub["name"], genai.AttrAgentName)
		}
		if name == "director" {
			t.Errorf("子 invoke_agent 的 %s = director（一条 task 只有根 span 才是 director）", genai.AttrAgentName)
		}
		if _, has := attrs[genai.AttrAgentInvocationRoot]; has {
			t.Errorf("子 invoke_agent（%s）不该写 %s —— root 只置 true 且只有根 span 置",
				name, genai.AttrAgentInvocationRoot)
		}
		if got, want := sub["name"], genai.SpanNameInvokeAgent(name); got != want {
			t.Errorf("子 invoke_agent 的 name = %v, want %v", got, want)
		}
		if kind, _ := sub["kind"].(string); kind != "internal" {
			t.Errorf("子 invoke_agent（%s）的 kind = %v, want internal", name, kind)
		}

		pid, _ := sub["parent_id"].(string)
		parent, ok := byID[pid]
		if !ok {
			// 上面「无孤儿」已经报过；这里不重复刷屏，但也不能当没发生。
			continue
		}
		if got := treeOperation(parent); got != genai.OperationExecuteTool {
			t.Errorf("子 invoke_agent（%s）的父 span %v 的 %s = %q, want %q（委派是同进程同步调用，真子节点）",
				name, parent["name"], genai.AttrOperationName, got, genai.OperationExecuteTool)
			continue
		}
		if tool, _ := treeAttrs(parent)[genai.AttrToolName].(string); tool != "delegate_repo" {
			t.Errorf("子 invoke_agent（%s）的父 execute_tool 是 %q, want delegate_repo", name, tool)
		}
	}

	// ── chat 的两处来源：Director 根 span 下至少一次、子 Agent span 下至少一次 ─────
	// 「chat ≥ 2」本身分不清"两个都在 Director 上"，这条把它钉死。
	var rootChats, subChats int
	for _, sp := range spans {
		if treeOperation(sp) != genai.OperationChat {
			continue
		}
		pid, _ := sp["parent_id"].(string)
		if pid == rootID {
			rootChats++
		}
		for _, sub := range subAgents {
			if pid == sub["span_id"] {
				subChats++
			}
		}
	}
	if rootChats == 0 {
		t.Errorf("Director 根 span 下没有 chat span（%s 应当挂一次 LLM 调用）", rootID)
	}
	if subChats == 0 {
		t.Error("子 invoke_agent span 下没有 chat span（子 Agent 的 LLM 调用没挂到它自己那棵子树上）")
	}

	// ── 并行批的兄弟 span：同一步里两个只读工具的 execute_tool 必须同父 ────────────
	// 设计文档 §6 要点 3：toolbatch.RunWithHooks 把父 ctx 传给每个元素，元素各自 Start
	// → 天然兄弟，不需要任何额外 bookkeeping。这里就钉这件事：有 ≥2 个 execute_tool 共享
	// 同一个 parent（等于子 invoke_agent 的 span_id）。
	//
	// 注：并行段的并发度由 YAGENT_CONCURRENCY（默认开）与 MaxParallelReadOnlyTools 决定，
	// 关掉并发时走串行快路径 —— 但两条路径的父 ctx 都是同一个 invoke_agent，所以这条断言
	// 在两种路径下都必须成立；它钉的是父子关系，不是"真的并发跑过"。
	groups := map[string][]string{}
	for _, sp := range spans {
		if treeOperation(sp) != genai.OperationExecuteTool {
			continue
		}
		pid, _ := sp["parent_id"].(string)
		id, _ := sp["span_id"].(string)
		groups[pid] = append(groups[pid], id)
	}
	siblings := 0
	for _, ids := range groups {
		if len(ids) > 1 {
			siblings = len(ids)
			break
		}
	}
	if siblings < 2 {
		t.Errorf("没有任何两个 execute_tool span 共享父 span（并行批的兄弟关系没体现出来）；分组：%v；已落 span：%s",
			groups, treeSpanNames(spans))
	}

	if orphans > 0 {
		t.Logf("（本次共 %d 个 span，其中 %d 个是孤儿）", len(spans), orphans)
	}
	t.Logf("span 树：%s", treeSpanNames(spans))
}

// treeTwoReadOnlyCallsStep 让子 Agent 在**一步**里发两个只读工具调用 —— 并行批（toolbatch）
// 的典型形态：两个 execute_tool span 应当挂成兄弟。两个工具都是 profile 允许的真工具
// （list_dir / read_file），且都不写任何东西。
func treeTwoReadOnlyCallsStep() scriptStep {
	return func([]llm.Message, []llm.ToolDef) *llm.Response {
		return &llm.Response{Choices: []llm.Choice{{
			ToolCalls: []llm.ToolCall{
				{ID: "call_tree_list_dir", Type: "function", Function: llm.FunctionCall{
					Name:      "list_dir",
					Arguments: `{"dir_path": ".", "max_depth": 2}`,
				}},
				{ID: "call_tree_read_file", Type: "function", Function: llm.FunctionCall{
					Name:      "read_file",
					Arguments: `{"target_file": "main.go"}`,
				}},
			},
		}}}
	}
}

// treeSpans 从 jsonl 行里摘出全部 span 载荷（顺序 = 落盘顺序 = span 结束顺序）。
func treeSpans(t *testing.T, lines []map[string]any) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range lines {
		if l["type"] != "span" {
			continue
		}
		sp, ok := l["span"].(map[string]any)
		if !ok {
			t.Fatalf("span 行缺 span 载荷: %v", l)
		}
		out = append(out, sp)
	}
	return out
}

// treeRoot 返回唯一的根 span（attrs 里 genai.AttrAgentInvocationRoot == true）。
// 0 个或多个都当场失败 —— 「恰好 1 个」本身就是 §10 P0 第 5 条的一条断言。
func treeRoot(t *testing.T, spans []map[string]any) map[string]any {
	t.Helper()
	var roots []map[string]any
	for _, sp := range spans {
		if v, _ := treeAttrs(sp)[genai.AttrAgentInvocationRoot].(bool); v {
			roots = append(roots, sp)
		}
	}
	if len(roots) != 1 {
		t.Fatalf("root span（%s=true）应恰好 1 个，实际 %d 个；已落 span：%s",
			genai.AttrAgentInvocationRoot, len(roots), treeSpanNames(spans))
	}
	return roots[0]
}

// treeAttrs 取 span 的 attrs（可能缺失：返回空 map，调用方不用先判空）。
func treeAttrs(sp map[string]any) map[string]any {
	if a, ok := sp["attrs"].(map[string]any); ok && a != nil {
		return a
	}
	return map[string]any{}
}

// treeOperation 取 genai.AttrOperationName（缺失返回 ""）。
func treeOperation(sp map[string]any) string {
	s, _ := treeAttrs(sp)[genai.AttrOperationName].(string)
	return s
}

// treeAssertChatShape 钉 chat span 的形状：kind=client、有 request.model、name 是
// "chat <model>"。名字与属性对不上是"改名只改了一半"的典型症状。
func treeAssertChatShape(t *testing.T, sp map[string]any) {
	t.Helper()
	attrs := treeAttrs(sp)
	if kind, _ := sp["kind"].(string); kind != "client" {
		t.Errorf("chat span（%v）的 kind = %v, want client", sp["name"], kind)
	}
	model, _ := attrs[genai.AttrRequestModel].(string)
	if model == "" {
		t.Errorf("chat span（%v）缺 %s —— chat 一律填真实模型名", sp["name"], genai.AttrRequestModel)
		return
	}
	if got, want := sp["name"], genai.SpanNameChat(model); got != want {
		t.Errorf("chat span name = %v, want %v（%s）", got, want, genai.AttrRequestModel)
	}
}

// treeAssertExecuteToolShape 钉 execute_tool span 的形状：kind=internal、有 tool.name、
// name 是 "execute_tool <tool>"。
func treeAssertExecuteToolShape(t *testing.T, sp map[string]any) {
	t.Helper()
	attrs := treeAttrs(sp)
	if kind, _ := sp["kind"].(string); kind != "internal" {
		t.Errorf("execute_tool span（%v）的 kind = %v, want internal", sp["name"], kind)
	}
	tool, _ := attrs[genai.AttrToolName].(string)
	if tool == "" {
		t.Errorf("execute_tool span（%v）缺 %s", sp["name"], genai.AttrToolName)
		return
	}
	if got, want := sp["name"], genai.SpanNameExecuteTool(tool); got != want {
		t.Errorf("execute_tool span name = %v, want %v", got, want)
	}
}

// treeSpanNames 把整棵树的 span 拼成一行，供失败现场用（name[kind] parent→id）。
func treeSpanNames(spans []map[string]any) string {
	var b strings.Builder
	for _, sp := range spans {
		str := func(v any) string {
			s, _ := v.(string)
			return s
		}
		b.WriteString("\n  ")
		b.WriteString(str(sp["name"]))
		b.WriteString(" [")
		b.WriteString(str(sp["kind"]))
		b.WriteString("] parent=")
		b.WriteString(str(sp["parent_id"]))
		b.WriteString(" id=")
		b.WriteString(str(sp["span_id"]))
		b.WriteString(" trace=")
		b.WriteString(str(sp["trace_id"]))
	}
	return b.String()
}
