package acp

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"

	"yagent/internal/messaging"
	"yagent/internal/supervise"
)

// —— 测试替身 ——

// testClient 是 ACP Client 侧的替身：记录收到的 session/update，并按编排回
// session/request_permission。其余 Client 方法本适配器一个都不调，返回零值即可。
type testClient struct {
	mu           sync.Mutex
	updates      []acpsdk.SessionUpdate
	permissions  []acpsdk.RequestPermissionRequest
	permissionFn func(acpsdk.RequestPermissionRequest) acpsdk.RequestPermissionResponse
}

var _ acpsdk.Client = (*testClient)(nil)

func (c *testClient) SessionUpdate(_ context.Context, params acpsdk.SessionNotification) error {
	c.mu.Lock()
	c.updates = append(c.updates, params.Update)
	c.mu.Unlock()
	return nil
}

func (c *testClient) RequestPermission(_ context.Context, params acpsdk.RequestPermissionRequest) (acpsdk.RequestPermissionResponse, error) {
	c.mu.Lock()
	c.permissions = append(c.permissions, params)
	fn := c.permissionFn
	c.mu.Unlock()
	if fn != nil {
		return fn(params), nil
	}
	return acpsdk.RequestPermissionResponse{Outcome: acpsdk.NewRequestPermissionOutcomeCancelled()}, nil
}

func (c *testClient) CompleteElicitation(context.Context, acpsdk.CompleteElicitationNotification) error {
	return nil
}

func (c *testClient) CreateElicitation(context.Context, acpsdk.CreateElicitationRequest) (acpsdk.CreateElicitationResponse, error) {
	return acpsdk.CreateElicitationResponse{}, nil
}

func (c *testClient) ReadTextFile(context.Context, acpsdk.ReadTextFileRequest) (acpsdk.ReadTextFileResponse, error) {
	return acpsdk.ReadTextFileResponse{}, nil
}

func (c *testClient) WriteTextFile(context.Context, acpsdk.WriteTextFileRequest) (acpsdk.WriteTextFileResponse, error) {
	return acpsdk.WriteTextFileResponse{}, nil
}

func (c *testClient) CreateTerminal(context.Context, acpsdk.CreateTerminalRequest) (acpsdk.CreateTerminalResponse, error) {
	return acpsdk.CreateTerminalResponse{}, nil
}

func (c *testClient) KillTerminal(context.Context, acpsdk.KillTerminalRequest) (acpsdk.KillTerminalResponse, error) {
	return acpsdk.KillTerminalResponse{}, nil
}

func (c *testClient) TerminalOutput(context.Context, acpsdk.TerminalOutputRequest) (acpsdk.TerminalOutputResponse, error) {
	return acpsdk.TerminalOutputResponse{}, nil
}

func (c *testClient) ReleaseTerminal(context.Context, acpsdk.ReleaseTerminalRequest) (acpsdk.ReleaseTerminalResponse, error) {
	return acpsdk.ReleaseTerminalResponse{}, nil
}

func (c *testClient) WaitForTerminalExit(context.Context, acpsdk.WaitForTerminalExitRequest) (acpsdk.WaitForTerminalExitResponse, error) {
	return acpsdk.WaitForTerminalExitResponse{}, nil
}

func (c *testClient) updateKinds() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.updates))
	for _, u := range c.updates {
		out = append(out, updateKind(u))
	}
	return out
}

func (c *testClient) lastUpdates() []acpsdk.SessionUpdate {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]acpsdk.SessionUpdate(nil), c.updates...)
}

func (c *testClient) permissionRequests() []acpsdk.RequestPermissionRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]acpsdk.RequestPermissionRequest(nil), c.permissions...)
}

// joinMessageTexts 把一串更新里 agent_message_chunk 的正文按到达顺序拼起来 ——
// 流式正文是一段段发的，整轮长什么样只有拼起来才看得出来。
func joinMessageTexts(updates []acpsdk.SessionUpdate) string {
	var b strings.Builder
	for _, u := range updates {
		if u.AgentMessageChunk != nil && u.AgentMessageChunk.Content.Text != nil {
			b.WriteString(u.AgentMessageChunk.Content.Text.Text)
		}
	}
	return b.String()
}

// fakeRunner 是 Runner 的替身：只做测试编排，不碰 LLM。
type fakeRunner struct {
	fn func(ctx context.Context, s *Session, text string) (string, error)
}

func (r fakeRunner) Run(ctx context.Context, s *Session, text string) (string, error) {
	return r.fn(ctx, s, text)
}

type consumerFunc func(*messaging.MessageEvent) error

func (f consumerFunc) Consume(evt *messaging.MessageEvent) error { return f(evt) }

// testHarness 经 net.Pipe 把真实的两端接起来（agent 端与 client 端各执一端）。
type testHarness struct {
	client *testClient
	conn   *acpsdk.ClientSideConnection
	agent  *Agent
}

func newTestHarness(t *testing.T, runner Runner) *testHarness {
	t.Helper()
	agent := NewAgent(runner)
	agentSide, clientSide := net.Pipe()
	agentConn := acpsdk.NewAgentSideConnection(agent, agentSide, agentSide)
	agent.SetConnection(agentConn)
	client := &testClient{}
	clientConn := acpsdk.NewClientSideConnection(client, clientSide, clientSide)
	t.Cleanup(func() {
		_ = agentSide.Close()
		_ = clientSide.Close()
		select {
		case <-agentConn.Done():
		case <-time.After(2 * time.Second):
		}
	})
	return &testHarness{client: client, conn: clientConn, agent: agent}
}

// newSessionOverProtocol 走完整协议建一个会话（NewSession 的 cwd 必须是绝对路径）。
func (h *testHarness) newSessionOverProtocol(t *testing.T, ctx context.Context) acpsdk.SessionId {
	t.Helper()
	resp, err := h.conn.NewSession(ctx, acpsdk.NewSessionRequest{
		Cwd:        t.TempDir(),
		McpServers: []acpsdk.McpServer{},
	})
	if err != nil {
		t.Fatalf("NewSession 失败: %v", err)
	}
	if resp.SessionId == "" {
		t.Fatalf("NewSession 返回了空 sessionId")
	}
	return resp.SessionId
}

func requestErrorCode(err error) int {
	var reqErr *acpsdk.RequestError
	if errors.As(err, &reqErr) {
		return reqErr.Code
	}
	return 0
}

// —— 用例 A：Initialize → NewSession → Prompt ——

func TestInitializeNewSessionPrompt(t *testing.T) {
	runner := fakeRunner{fn: func(_ context.Context, s *Session, text string) (string, error) {
		switch text {
		case "stream":
			// director 的两段正文 + 一段思考 + 一次工具调用；外加一段子 Agent 的流（必须被丢）。
			s.HandleEvent(messaging.NewMessageEvent("ai_chunk", map[string]interface{}{
				"content": "你好，", "agent": "director",
			}, "director"))
			s.HandleEvent(messaging.NewMessageEvent("ai_chunk", map[string]interface{}{
				"content": "世界", "agent": "director",
			}, "director"))
			s.HandleEvent(messaging.NewMessageEvent("thinking", map[string]interface{}{
				"content": "先读文件", "model": "test-model", "agent": "director",
			}, "director"))
			s.HandleEvent(messaging.NewMessageEvent("tool_call_start", map[string]interface{}{
				"tool_name": "read_file", "arguments": `{"path":"a.go"}`, "tool_call_id": "call_1",
			}, "director"))
			s.HandleEvent(messaging.NewMessageEvent("tool_call_result", map[string]interface{}{
				"tool_name": "read_file", "result": "package main", "tool_call_id": "call_1",
			}, "director"))
			s.HandleEvent(messaging.NewMessageEvent("ai_chunk", map[string]interface{}{
				"content": "子 Agent 的正文", "agent": "Coding",
			}, "Coding"))
			return "", nil
		case "plain":
			// 非流式引擎：只有一条 ai_response，正文得从返回值补发。
			return "非流式回答", nil
		}
		return "", nil
	}}
	h := newTestHarness(t, runner)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	init, err := h.conn.Initialize(ctx, acpsdk.InitializeRequest{ProtocolVersion: 1})
	if err != nil {
		t.Fatalf("Initialize 失败: %v", err)
	}
	if init.ProtocolVersion != 1 {
		t.Errorf("protocolVersion = %d，期望 1", init.ProtocolVersion)
	}
	if init.AgentInfo == nil || init.AgentInfo.Name != "yagent" {
		t.Errorf("agentInfo = %+v，期望 name=yagent", init.AgentInfo)
	}
	if init.AgentInfo != nil && init.AgentInfo.Title == nil {
		t.Errorf("agentInfo.title 缺失")
	}
	if init.AuthMethods == nil {
		t.Errorf("authMethods 必须是空数组而不是 null")
	}
	if init.AgentCapabilities.LoadSession {
		t.Errorf("loadSession 不该被广告（我们没有 session/load）")
	}
	if !init.AgentCapabilities.PromptCapabilities.EmbeddedContext {
		t.Errorf("embeddedContext 应当被广告（resource 块）")
	}
	if init.AgentCapabilities.PromptCapabilities.Image || init.AgentCapabilities.PromptCapabilities.Audio {
		t.Errorf("image/audio 不该被广告：%+v", init.AgentCapabilities.PromptCapabilities)
	}

	// 相对路径 cwd 必须被拒（-32602 invalid params）
	if _, err := h.conn.NewSession(ctx, acpsdk.NewSessionRequest{
		Cwd:        "relative/path",
		McpServers: []acpsdk.McpServer{},
	}); err == nil {
		t.Fatalf("相对路径 cwd 应当被拒绝")
	} else if code := requestErrorCode(err); code != -32602 {
		t.Errorf("相对路径 cwd 的错误码 = %d，期望 -32602", code)
	}

	sid := h.newSessionOverProtocol(t, ctx)

	// 流式那一轮：五条更新，子 Agent 的那条不在里面
	resp, err := h.conn.Prompt(ctx, acpsdk.PromptRequest{
		SessionId: sid,
		Prompt:    []acpsdk.ContentBlock{acpsdk.TextBlock("stream")},
	})
	if err != nil {
		t.Fatalf("Prompt 失败: %v", err)
	}
	if resp.StopReason != acpsdk.StopReasonEndTurn {
		t.Errorf("stopReason = %q，期望 end_turn", resp.StopReason)
	}
	wantKinds := []string{
		"agent_message_chunk", "agent_message_chunk", "agent_thought_chunk",
		"tool_call", "tool_call_update",
	}
	gotKinds := h.client.updateKinds()
	if len(gotKinds) != len(wantKinds) {
		t.Fatalf("更新序列 = %v，期望 %v", gotKinds, wantKinds)
	}
	for i := range wantKinds {
		if gotKinds[i] != wantKinds[i] {
			t.Errorf("第 %d 条更新 = %q，期望 %q", i, gotKinds[i], wantKinds[i])
		}
	}
	updates := h.client.lastUpdates()
	if got := updateText(updates[0]); got != "你好，" {
		t.Errorf("第一条正文 = %q，期望 你好，", got)
	}
	if got := updateText(updates[1]); got != "世界" {
		t.Errorf("第二条正文 = %q，期望 世界", got)
	}
	if got := updateText(updates[2]); got != "先读文件" {
		t.Errorf("思考正文 = %q，期望 先读文件", got)
	}
	if updates[3].ToolCall == nil || updates[3].ToolCall.Kind != acpsdk.ToolKindRead {
		t.Errorf("工具调用更新 = %+v，期望 read 类", updates[3].ToolCall)
	}

	// 非流式那一轮：没有 ai_chunk，收尾要补一条 agent_message_chunk
	resp, err = h.conn.Prompt(ctx, acpsdk.PromptRequest{
		SessionId: sid,
		Prompt:    []acpsdk.ContentBlock{acpsdk.TextBlock("plain")},
	})
	if err != nil {
		t.Fatalf("非流式 Prompt 失败: %v", err)
	}
	if resp.StopReason != acpsdk.StopReasonEndTurn {
		t.Errorf("stopReason = %q，期望 end_turn", resp.StopReason)
	}
	all := h.client.lastUpdates()
	if len(all) != len(wantKinds)+1 {
		t.Fatalf("两轮更新数 = %d，期望 %d", len(all), len(wantKinds)+1)
	}
	last := all[len(all)-1]
	if updateKind(last) != "agent_message_chunk" {
		t.Errorf("收尾更新类型 = %q，期望 agent_message_chunk", updateKind(last))
	}
	if got := updateText(last); got != "非流式回答" {
		t.Errorf("收尾正文 = %q，期望 非流式回答", got)
	}
}

func TestPromptUnknownSession(t *testing.T) {
	h := newTestHarness(t, fakeRunner{fn: func(context.Context, *Session, string) (string, error) {
		return "", nil
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_, err := h.conn.Prompt(ctx, acpsdk.PromptRequest{
		SessionId: "sess_does_not_exist",
		Prompt:    []acpsdk.ContentBlock{acpsdk.TextBlock("hi")},
	})
	if err == nil {
		t.Fatalf("未知会话应当报错")
	}
	if code := requestErrorCode(err); code != unknownSessionCode {
		t.Errorf("未知会话的错误码 = %d，期望 %d", code, unknownSessionCode)
	}
}

// TestPromptUnknownSessionDeterministicWhenCtxCanceled 钉住 Prompt 的入口顺序：
// session/内容校验在取 turn 锁之前，所以连接已取消（例如 stdin 立即 EOF 让连接 ctx
// 先被取消）时，未知会话也必须每次都返回 -32002，而不是 select 随机选到 ctx.Done()
// 分支的 stopReason=cancelled。重复多次是为了让"随机选"的旧实现稳定暴露。
func TestPromptUnknownSessionDeterministicWhenCtxCanceled(t *testing.T) {
	agent := NewAgent(fakeRunner{fn: func(context.Context, *Session, string) (string, error) {
		return "", nil
	}})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	for i := 0; i < 20; i++ {
		_, err := agent.Prompt(ctx, acpsdk.PromptRequest{
			SessionId: "sess_missing",
			Prompt:    []acpsdk.ContentBlock{acpsdk.TextBlock("hi")},
		})
		if err == nil {
			t.Fatalf("第 %d 次：ctx 已取消时未知会话仍应返回 -32002，实际返回 nil（cancelled 响应）", i)
		}
		if code := requestErrorCode(err); code != unknownSessionCode {
			t.Fatalf("第 %d 次：错误码 = %d，期望 %d（-32002）", i, code, unknownSessionCode)
		}
	}
}

// —— 用例 B：取消 ——

func TestPromptCancelStopsTurn(t *testing.T) {
	started := make(chan struct{})
	runner := fakeRunner{fn: func(ctx context.Context, _ *Session, _ string) (string, error) {
		close(started)
		<-ctx.Done() // 任务 ctx 被取消才算停住：验的是"SDK ctx → 任务 ctx"那条联动
		return "", ctx.Err()
	}}
	h := newTestHarness(t, runner)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sid := h.newSessionOverProtocol(t, ctx)

	type promptResult struct {
		resp acpsdk.PromptResponse
		err  error
	}
	done := make(chan promptResult, 1)
	go func() {
		resp, err := h.conn.Prompt(ctx, acpsdk.PromptRequest{
			SessionId: sid,
			Prompt:    []acpsdk.ContentBlock{acpsdk.TextBlock("跑很久")},
		})
		done <- promptResult{resp: resp, err: err}
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("Prompt 没有在 5 秒内进入 runner")
	}

	if err := h.conn.Cancel(ctx, acpsdk.CancelNotification{SessionId: sid}); err != nil {
		t.Fatalf("发送 session/cancel 失败: %v", err)
	}

	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("被取消的 Prompt 不该返回错误: %v", r.err)
		}
		if r.resp.StopReason != acpsdk.StopReasonCancelled {
			t.Errorf("stopReason = %q，期望 cancelled", r.resp.StopReason)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("取消后 Prompt 没有返回")
	}
}

// TestPromptRendersThoughtBlocksAsMarkdown 钉住"IDE 里不出现裸 <thought> 标签"：
// 流式（标签跨 chunk 边界 + 模型漏写闭合标签）与非流式全文都渲染成 markdown 引用块。
func TestPromptRendersThoughtBlocksAsMarkdown(t *testing.T) {
	runner := fakeRunner{fn: func(_ context.Context, s *Session, text string) (string, error) {
		switch text {
		case "stream":
			// 开标签被切成两半，块内文同理：半截标签绝不能漏给客户端
			s.HandleEvent(chunkEvent("ai_chunk", directorAgentName, "<tho"))
			s.HandleEvent(chunkEvent("ai_chunk", directorAgentName, "ught>goal: 流式目标\nreason: 流式理由\n</thought>"))
			s.HandleEvent(chunkEvent("ai_chunk", directorAgentName, "正文回答"))
			return "", nil
		case "unclosed":
			// 模型忘了写 </thought>：收尾 flush 必须把缓冲渲染出来，不能整段丢
			s.HandleEvent(chunkEvent("ai_chunk", directorAgentName, "<thought>goal: 漏了闭合"))
			return "", nil
		case "plain":
			// 非流式引擎：整段全文从 Prompt 的收尾补发路径出去
			return "前言\n<thought>goal: 非流式目标\nreason: 非流式理由</thought>\n后记", nil
		}
		return "", nil
	}}
	h := newTestHarness(t, runner)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sid := h.newSessionOverProtocol(t, ctx)

	prompt := func(text string) []acpsdk.SessionUpdate {
		t.Helper()
		before := len(h.client.lastUpdates())
		resp, err := h.conn.Prompt(ctx, acpsdk.PromptRequest{
			SessionId: sid,
			Prompt:    []acpsdk.ContentBlock{acpsdk.TextBlock(text)},
		})
		if err != nil {
			t.Fatalf("Prompt(%q) 失败: %v", text, err)
		}
		if resp.StopReason != acpsdk.StopReasonEndTurn {
			t.Errorf("Prompt(%q) stopReason = %q，期望 end_turn", text, resp.StopReason)
		}
		return h.client.lastUpdates()[before:]
	}

	// 流式：拼起来看整轮正文，原始标签一个不许剩
	streamUpdates := prompt("stream")
	got := joinMessageTexts(streamUpdates)
	want := "> **🧠 思考**\n>\n> **Goal:** 流式目标\n> **Reason:** 流式理由\n\n正文回答"
	if got != want {
		t.Errorf("流式正文 = %q，期望 %q", got, want)
	}
	if len(streamUpdates) != 2 {
		t.Errorf("流式应当发出两段（渲染块 + 正文），实际 %d 段", len(streamUpdates))
	}
	if strings.Contains(got, "<thought") || strings.Contains(got, "</thought") {
		t.Errorf("流式正文泄漏了原始 thought 标签：%q", got)
	}

	// 漏写闭合标签：收尾 flush 渲染残留块
	got = joinMessageTexts(prompt("unclosed"))
	wantUnclosed := "> **🧠 思考**\n>\n> **Goal:** 漏了闭合"
	if got != wantUnclosed {
		t.Errorf("未闭合块的冲刷结果 = %q，期望 %q", got, wantUnclosed)
	}

	// 非流式：收尾补发的全文里同样不能有裸标签
	got = joinMessageTexts(prompt("plain"))
	wantPlain := "前言\n\n> **🧠 思考**\n>\n> **Goal:** 非流式目标\n> **Reason:** 非流式理由\n\n后记"
	if got != wantPlain {
		t.Errorf("非流式正文 = %q，期望 %q", got, wantPlain)
	}
}

// —— 用例 C：权限回路（user_help_needed → request_permission → user_help_response）——

func TestPermissionRoundTrip(t *testing.T) {
	h := newTestHarness(t, fakeRunner{fn: func(context.Context, *Session, string) (string, error) {
		return "", nil
	}})
	sess := newSession("sess_perm", t.TempDir(), h.agent)
	h.agent.mu.Lock()
	h.agent.sessions[sess.id] = sess
	h.agent.mu.Unlock()

	base, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()
	grp, taskCtx := supervise.New(base, "task")
	defer grp.Drain(2 * time.Second)

	dispatcher := messaging.NewDefaultMessageDispatcher()
	defer dispatcher.Shutdown()
	publisher := messaging.NewMessagePublisher(dispatcher)
	responses := make(chan map[string]interface{}, 4)
	dispatcher.RegisterConsumer(consumerFunc(func(evt *messaging.MessageEvent) error {
		if string(evt.Type) != "user_help_response" {
			return nil
		}
		if m := contentMap(evt.Content); m != nil {
			responses <- m
		}
		return nil
	}))

	h.client.permissionFn = func(acpsdk.RequestPermissionRequest) acpsdk.RequestPermissionResponse {
		return acpsdk.RequestPermissionResponse{
			Outcome: acpsdk.NewRequestPermissionOutcomeSelected("allow_session"),
		}
	}

	pc := newPermissionConsumer(sess, publisher, taskCtx)
	if err := pc.Consume(messaging.NewMessageEvent("user_help_needed", map[string]interface{}{
		"question":   "⚠️ 授权请求 — 工具 `run_bash`",
		"tool_name":  "run_bash",
		"reason":     "命令在工作区外",
		"request_id": "req-allow",
	}, "Agent")); err != nil {
		t.Fatalf("Consume 不该返回错误: %v", err)
	}

	select {
	case got := <-responses:
		if resp := stringField(got, "response"); resp != "allow_session" {
			t.Errorf("回投 response = %q，期望 allow_session", resp)
		}
		if cancelled, _ := got["cancelled"].(bool); cancelled {
			t.Errorf("选完之后 cancelled 不该是 true")
		}
		if id := stringField(got, "request_id"); id != "req-allow" {
			t.Errorf("回投 request_id = %q，期望 req-allow", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("权限回路没有在 5 秒内回投 user_help_response")
	}

	reqs := h.client.permissionRequests()
	if len(reqs) != 1 {
		t.Fatalf("应当发出一次 request_permission，实际 %d 次", len(reqs))
	}
	req := reqs[0]
	if req.SessionId != sess.id {
		t.Errorf("sessionId = %q，期望 %q", req.SessionId, sess.id)
	}
	if len(req.Options) != 3 {
		t.Fatalf("授权流应当有三档选项，实际 %d 档：%+v", len(req.Options), req.Options)
	}
	if req.Options[0].OptionId != "allow" || req.Options[1].OptionId != "allow_session" || req.Options[2].OptionId != "reject" {
		t.Errorf("选项 id 序列 = %v,%v,%v", req.Options[0].OptionId, req.Options[1].OptionId, req.Options[2].OptionId)
	}
	if title, ok := req.ToolCall.Title.Value(); !ok || title == "" {
		t.Errorf("request_permission 必须带标题（问题原文），实际 %q", title)
	}

	// input 流问不出来：不发 request_permission，直接回 cancelled 防挂死
	if err := pc.Consume(messaging.NewMessageEvent("user_help_needed", map[string]interface{}{
		"question":         "你的名字是？",
		"interaction_type": "input",
		"request_id":       "req-input",
	}, "Agent")); err != nil {
		t.Fatalf("Consume 不该返回错误: %v", err)
	}
	select {
	case got := <-responses:
		if cancelled, _ := got["cancelled"].(bool); !cancelled {
			t.Errorf("input 流应当直接回 cancelled，实际 %+v", got)
		}
		if id := stringField(got, "request_id"); id != "req-input" {
			t.Errorf("回投 request_id = %q，期望 req-input", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("input 流没有在 5 秒内回投 cancelled")
	}
	if n := len(h.client.permissionRequests()); n != 1 {
		t.Errorf("input 流不该再发 request_permission，实际共 %d 次", n)
	}
}
