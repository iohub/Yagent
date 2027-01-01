package agents

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"yagent/internal/globalctx"
	"yagent/internal/llm"
	"yagent/internal/messaging"
	"yagent/internal/tools"
)

//
//	Adapter.Call → WorkspaceGuard.Check/RequestAuth → UserConfirmManager
//
//

type authHarness struct {
	dispatcher *messaging.MessageDispatcher
	publisher  *messaging.MessagePublisher
	confirm    *tools.UserConfirmManager
	guard      *tools.WorkspaceGuard
	requests   *capturedRequests
	gctx       *globalctx.GlobalCtx
	mock       *fullChainMockLLM
}

type capturedRequests struct {
	mu        sync.Mutex
	seen      []map[string]interface{}
	hook      func(content map[string]interface{}) string
	respondAs func(content map[string]interface{}) string
}

func (c *capturedRequests) record(content map[string]interface{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = append(c.seen, content)
}

func (c *capturedRequests) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.seen)
}

func (c *capturedRequests) all() []map[string]interface{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]map[string]interface{}(nil), c.seen...)
}

func (c *capturedRequests) replyFor(content map[string]interface{}) string {
	c.mu.Lock()
	hook := c.hook
	c.mu.Unlock()
	if hook == nil {
		return ""
	}
	return hook(content)
}

func (c *capturedRequests) idFor(content map[string]interface{}) string {
	c.mu.Lock()
	fn := c.respondAs
	c.mu.Unlock()
	if fn == nil {
		return ""
	}
	return fn(content)
}

type responder struct {
	pub  *messaging.MessagePublisher
	reqs *capturedRequests
}

func (r *responder) ID() string { return "test-responder" }

func (r *responder) Types() []messaging.EventType {
	return []messaging.EventType{messaging.EventType("user_help_needed")}
}

func (r *responder) Consume(_ context.Context, ev *messaging.Event) error {
	content, ok := ev.Content.(map[string]interface{})
	if !ok {
		return nil
	}
	r.reqs.record(content)
	reply := r.reqs.replyFor(content)
	if reply == "" {
		return nil

	}
	id, _ := content["request_id"].(string)
	if override := r.reqs.idFor(content); override != "" {
		id = override
	}
	return r.pub.Publish("user_help_response", map[string]interface{}{
		"request_id": id,
		"response":   reply,
	}, "test-user")
}

func newAuthHarness(t *testing.T, workDir string) *authHarness {
	t.Helper()

	dispatcher := messaging.NewMessageDispatcher(256)
	publisher := messaging.NewMessagePublisher(dispatcher)
	confirm := tools.NewUserConfirmManager()

	gctx := newTestGlobalCtx(workDir)
	gctx.Publisher = publisher

	confirm.SetPublisher(publisher)
	gctx.FlowOps.UserConfirmMgr = confirm

	guard := tools.NewWorkspaceGuard(workDir, confirm)
	gctx.Guard = guard

	dispatcher.RegisterConsumer(confirm)

	reqs := &capturedRequests{}
	dispatcher.Subscribe(&responder{pub: publisher, reqs: reqs})

	t.Cleanup(dispatcher.Shutdown)

	return &authHarness{
		dispatcher: dispatcher,
		publisher:  publisher,
		confirm:    confirm,
		guard:      guard,
		requests:   reqs,
		gctx:       gctx,
	}
}

func (h *authHarness) autoAnswer(reply string) {
	h.requests.mu.Lock()
	defer h.requests.mu.Unlock()
	h.requests.hook = func(map[string]interface{}) string { return reply }
}

func (h *authHarness) codingWithResponses(responses ...*llm.Response) *CodingAgent {
	mock := &fullChainMockLLM{responses: responses}
	mock.SetDefaultOnExhaust(makeTextThenExitResponse("脚本耗尽，安全收尾"))
	h.mock = mock

	g := h.gctx
	return NewCodingAgent(CodingAgentParams{
		Formatter:   g,
		Publisher:   h.publisher,
		Env:         globalctx.NewEnvView(g),
		Files:       g.FileOps,
		Search:      g.SearchOps,
		Sys:         g.SysOps,
		Edit:        g.ReplaceTool,
		RepoOps:     g.RepoOps,
		Flow:        g.FlowOps,
		Thinker:     g.ThinkingTool,
		DeepThinker: g.DeepThinkingTool,
		Designer:    g.DesignTool,
		MicroAgent:  g.MicroAgentTool,
		Guard:       h.guard,
		RepoCtx:     globalctx.NewRepoContextStore(),
		LLM:         mock,
		MaxSteps:    6,
	})
}

func (h *authHarness) callMessages(t *testing.T, n int) []llm.Message {
	t.Helper()
	if h.mock == nil {
		t.Fatal("harness 还没构造过 CodingAgent")
	}
	h.mock.mu.Lock()
	defer h.mock.mu.Unlock()
	if n > len(h.mock.callLog) {
		t.Fatalf("只发生了 %d 次 LLM 调用，取不到第 %d 次的消息", len(h.mock.callLog), n)
	}
	return h.mock.callLog[n-1].Messages
}

func (h *authHarness) toolEcho(t *testing.T, toolName string) string {
	t.Helper()
	msgs := h.callMessages(t, h.mock.CallCount())
	last := ""
	for _, m := range msgs {
		if m.Role == llm.RoleTool && m.ToolName == toolName {
			last = m.Content
		}
	}
	if last == "" {
		t.Fatalf("第 %d 次调用的消息里没有 %s 的回执（消息：%s）",
			h.mock.CallCount(), toolName, dumpContents(msgs))
	}
	return last
}

func dumpContents(msgs []llm.Message) string {
	parts := make([]string, 0, len(msgs))
	for _, m := range msgs {
		c := m.Content
		if len([]rune(c)) > 160 {
			c = string([]rune(c)[:160]) + "…"
		}
		parts = append(parts, string(m.Role)+":"+c)
	}
	return strings.Join(parts, " | ")
}

func toolCallJSON(v map[string]interface{}) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func waitUntil(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("超时等待：%s", desc)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestE2E_AuthorizationApproveExecutesTool(t *testing.T) {
	workDir := t.TempDir()
	outside := filepath.Join(filepath.Dir(workDir), "outside-approved.txt")
	defer func() { _ = os.Remove(outside) }()

	h := newAuthHarness(t, workDir)
	h.autoAnswer("allow")

	coding := h.codingWithResponses(
		makeToolCallResponse("create_file", toolCallJSON(map[string]interface{}{
			"target_file": outside,
			"content":     "created after approval",
		})),
		makeTextThenExitResponse("done"),
	)

	if _, err := coding.Run(context.Background(), "写一个工作区外的文件"); err != nil {
		t.Fatalf("Coding.Run: %v", err)
	}

	if got := h.requests.count(); got != 1 {
		t.Fatalf("授权请求 = %d 条, want 1（越界写盘必须问）", got)
	}
	req := h.requests.all()[0]
	if req["tool_name"] != "create_file" {
		t.Errorf("tool_name = %v, want create_file", req["tool_name"])
	}
	if id, _ := req["request_id"].(string); id == "" {
		t.Error("request_id 为空, want 非空（配对的键）")
	}
	if reason, _ := req["reason"].(string); !strings.Contains(reason, "工作空间外部") {
		t.Errorf("reason = %q, want 说明越界", reason)
	}

	data, err := os.ReadFile(outside)
	if err != nil {
		t.Fatalf("批准后文件应当存在: %v", err)
	}
	if string(data) != "created after approval" {
		t.Errorf("写入内容 = %q, want created after approval", data)
	}

	echo := h.toolEcho(t, "create_file")
	if strings.Contains(echo, "Error:") {
		t.Errorf("批准后工具却报错: %s", echo)
	}
	if !strings.Contains(echo, filepath.Base(outside)) {
		t.Errorf("工具回执没点名写到的文件: %s", echo)
	}
}

func TestE2E_AuthorizationDenyIsFedBackToModel(t *testing.T) {
	workDir := t.TempDir()
	outside := filepath.Join(filepath.Dir(workDir), "outside-denied.txt")
	defer func() { _ = os.Remove(outside) }()

	h := newAuthHarness(t, workDir)
	h.autoAnswer("deny")

	coding := h.codingWithResponses(
		makeToolCallResponse("create_file", toolCallJSON(map[string]interface{}{
			"target_file": outside,
			"content":     "should never exist",
		})),
		makeTextThenExitResponse("用户拒绝，停止"),
	)

	if _, err := coding.Run(context.Background(), "写工作区外的文件"); err != nil {
		t.Fatalf("Coding.Run: %v", err)
	}

	if got := h.requests.count(); got != 1 {
		t.Fatalf("授权请求 = %d 条, want 1", got)
	}
	if fileExists(outside) {
		t.Error("用户已拒绝，文件仍然被写出去了")
	}
	echo := h.toolEcho(t, "create_file")
	if !strings.Contains(echo, "用户拒绝了操作") {
		t.Errorf("模型没看到拒绝原因: %s", echo)
	}
}

func TestE2E_AuthorizationAllowSessionStopsAsking(t *testing.T) {
	workDir := t.TempDir()
	a := filepath.Join(filepath.Dir(workDir), "sess-1.txt")
	b := filepath.Join(filepath.Dir(workDir), "sess-2.txt")
	defer func() { _ = os.Remove(a); _ = os.Remove(b) }()

	h := newAuthHarness(t, workDir)
	h.autoAnswer("allow_session")

	coding := h.codingWithResponses(
		makeToolCallResponse("create_file", toolCallJSON(map[string]interface{}{"target_file": a, "content": "1"})),
		makeToolCallResponse("create_file", toolCallJSON(map[string]interface{}{"target_file": b, "content": "2"})),
		makeTextThenExitResponse("done"),
	)

	if _, err := coding.Run(context.Background(), "写两个越界文件"); err != nil {
		t.Fatalf("Coding.Run: %v", err)
	}
	if got := h.requests.count(); got != 1 {
		t.Errorf("授权请求 = %d 条, want 1（allow_session 之后同工具不该再问）", got)
	}
	for _, p := range []string{a, b} {
		if !fileExists(p) {
			t.Errorf("%s 应当被写出", p)
		}
	}
}

func TestE2E_AuthorizationInWorkspaceNeedsNoPrompt(t *testing.T) {
	workDir := t.TempDir()
	h := newAuthHarness(t, workDir)
	h.autoAnswer("deny")

	inside := filepath.Join(workDir, "inside.txt")
	coding := h.codingWithResponses(
		makeToolCallResponse("create_file", toolCallJSON(map[string]interface{}{"target_file": inside, "content": "ok"})),
		makeTextThenExitResponse("done"),
	)

	if _, err := coding.Run(context.Background(), "在工作区里写文件"); err != nil {
		t.Fatalf("Coding.Run: %v", err)
	}
	if got := h.requests.count(); got != 0 {
		t.Errorf("工作区内写盘触发了 %d 次授权请求, want 0", got)
	}
	if !fileExists(inside) {
		t.Error("工作区内的文件没被写出")
	}
}

func TestE2E_AuthorizationIgnoresMismatchedRequestID(t *testing.T) {
	workDir := t.TempDir()
	outside := filepath.Join(filepath.Dir(workDir), "mismatched.txt")
	defer func() { _ = os.Remove(outside) }()

	h := newAuthHarness(t, workDir)
	var mu sync.Mutex
	realID := ""
	h.requests.mu.Lock()
	h.requests.hook = func(map[string]interface{}) string { return "allow" }
	h.requests.respondAs = func(content map[string]interface{}) string {
		id, _ := content["request_id"].(string)
		mu.Lock()
		realID = id
		mu.Unlock()
		return "not-the-right-id"
	}
	h.requests.mu.Unlock()

	coding := h.codingWithResponses(
		makeToolCallResponse("create_file", toolCallJSON(map[string]interface{}{"target_file": outside, "content": "x"})),
		makeTextThenExitResponse("done"),
	)

	done := make(chan error, 1)
	go func() {
		_, err := coding.Run(context.Background(), "越界写盘")
		done <- err
	}()

	waitUntil(t, "授权请求发出", func() bool { return h.requests.count() >= 1 })

	time.Sleep(150 * time.Millisecond)
	if fileExists(outside) {
		t.Fatal("错配 request_id 的答复放行了工具执行")
	}

	mu.Lock()
	id := realID
	mu.Unlock()
	if id == "" {
		t.Fatal("没抓到真实 request_id")
	}
	if err := h.publisher.Publish("user_help_response", map[string]interface{}{
		"request_id": id, "response": "allow",
	}, "test-user"); err != nil {
		t.Fatalf("publish response: %v", err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("补上正确 id 的答复后任务应当跑完: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("正确 request_id 的答复到达后仍在等待（配对失败）")
	}
	if !fileExists(outside) {
		t.Errorf("放行后文件未写出；工具回执 = %s", h.toolEcho(t, "create_file"))
	}
}

func TestE2E_AuthorizationCancelReleasesBlockedTool(t *testing.T) {
	workDir := t.TempDir()
	outside := filepath.Join(filepath.Dir(workDir), "never-approved.txt")
	defer func() { _ = os.Remove(outside) }()

	h := newAuthHarness(t, workDir)
	h.requests.mu.Lock()
	h.requests.hook = func(map[string]interface{}) string { return "" }

	h.requests.mu.Unlock()

	coding := h.codingWithResponses(
		makeToolCallResponse("create_file", toolCallJSON(map[string]interface{}{"target_file": outside, "content": "x"})),
		makeTextThenExitResponse("不该走到这里"),
	)

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := coding.Run(ctx, "越界写盘，用户不答")
		errCh <- err
	}()

	waitUntil(t, "授权请求发出", func() bool { return h.requests.count() >= 1 })
	cancel()

	select {
	case <-errCh:
	case <-time.After(5 * time.Second):
		t.Fatal("取消后 RunAgentLoop 仍卡在授权等待中")
	}
	if fileExists(outside) {
		t.Error("取消的授权请求最终却放行了写盘")
	}
}

func TestE2E_AuthorizationRunBashDangerous(t *testing.T) {
	workDir := t.TempDir()
	h := newAuthHarness(t, workDir)
	h.autoAnswer("allow")

	coding := h.codingWithResponses(
		makeToolCallResponse("run_bash", toolCallJSON(map[string]interface{}{
			"command":      "echo hi",
			"is_dangerous": true,
		})),
		makeTextThenExitResponse("done"),
	)

	if _, err := coding.Run(context.Background(), "跑一条被标记危险的命令"); err != nil {
		t.Fatalf("Coding.Run: %v", err)
	}
	if got := h.requests.count(); got != 1 {
		t.Fatalf("危险命令的授权请求 = %d 条, want 1", got)
	}
	if req := h.requests.all()[0]; req["tool_name"] != "run_bash" {
		t.Errorf("tool_name = %v, want run_bash", req["tool_name"])
	}
	if echo := h.toolEcho(t, "run_bash"); !strings.Contains(echo, "hi") {
		t.Errorf("run_bash 的输出没有回灌给模型: %s", echo)
	}
}
