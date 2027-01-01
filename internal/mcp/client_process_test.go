package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const fakeServerEnv = "YAGENT_TEST_FAKE_MCP_SERVER"

func TestMain(m *testing.M) {
	if os.Getenv(fakeServerEnv) != "" {
		runFakeMCPServer()
		return
	}
	os.Exit(m.Run())
}

type fakeRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func writeLine(w *bufio.Writer, payload any) {
	data, _ := json.Marshal(payload)
	_, _ = w.Write(data)
	_ = w.WriteByte('\n')
	_ = w.Flush()
}

func runFakeMCPServer() {
	mode := os.Getenv(fakeServerEnv)
	out := bufio.NewWriterSize(os.Stdout, 1<<20)
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<25)

	var pending []fakeRequest

	listCalls := 0
	initCalls := 0

	for in.Scan() {
		line := in.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		var req fakeRequest
		if err := json.Unmarshal(line, &req); err != nil {
			fmt.Fprintf(os.Stderr, "MALFORMED_FRAME %d bytes: %v\n", len(line), err)
			continue
		}

		switch req.Method {
		case "initialize":
			initCalls++
			switch mode {
			case "no-initialize":
				continue

			case "slow-initialize":
				time.Sleep(700 * time.Millisecond)
			case "initialize-drops":
				if drops, _ := strconv.Atoi(os.Getenv(fakeServerEnv + "_INIT_DROPS")); initCalls <= drops {
					continue
				}
			case "initialize-late":
				if initCalls == 1 {
					delay := 250 * time.Millisecond
					if ms, err := strconv.Atoi(os.Getenv(fakeServerEnv + "_INIT_DELAY_MS")); err == nil && ms > 0 {
						delay = time.Duration(ms) * time.Millisecond
					}
					time.Sleep(delay)
				}
			case "initialize-error":
				writeLine(out, JSONRPCResponse{
					JSONRPC: "2.0", ID: req.ID,
					Error: &JSONRPCError{Code: -32600, Message: "initialize rejected by fake server"},
				})
				continue
			case "initialize-die":
				os.Exit(0)

			}
			writeLine(out, JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: mustMarshal(InitializeResult{
					ProtocolVersion: "2024-11-05",
					ServerInfo:      ServerInfo{Name: "fake-codeseek", Version: "test"},
					Instructions:    "Fake server: use these tools politely.",
				}),
			})
		case "notifications/initialized", "no_reply":
		case "shutdown":
			writeLine(out, JSONRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: mustMarshal(map[string]any{"ok": true})})
			os.Exit(0)
		case "tools/list":
			var p ListToolsParams
			_ = json.Unmarshal(req.Params, &p)
			listCalls++
			writeFakeToolsList(out, mode, p.Cursor, listCalls, req.ID)
		case "tools/call":
			var p ToolCallParams
			_ = json.Unmarshal(req.Params, &p)
			switch mode {
			case "junk-first":
				_, _ = out.WriteString("this is not json\n")
				writeLine(out, JSONRPCNotification{JSONRPC: "2.0", Method: "notifications/message", Params: mustMarshal(map[string]any{"msg": "hi"})})
				writeLine(out, JSONRPCResponse{JSONRPC: "2.0", ID: 999999, Result: mustMarshal(map[string]any{"orphan": true})})
				_ = out.Flush()
			case "reverse":
				pending = append(pending, req)
				if len(pending) < 2 {
					continue

				}
				for i := len(pending) - 1; i >= 0; i-- {
					writeToolResult(out, pending[i])
				}
				pending = pending[:0]
				continue
			case "slow":
				time.Sleep(300 * time.Millisecond)
			case "hang":
				continue
			case "die-on-call":
				if p.Name == "die" {
					os.Exit(0)

				}
			}
			writeToolResult(out, req)
		default:
			writeLine(out, JSONRPCResponse{
				JSONRPC: "2.0", ID: req.ID,
				Error: &JSONRPCError{Code: -32601, Message: "method not found: " + req.Method},
			})
		}
	}
}

func writeToolResult(out *bufio.Writer, req fakeRequest) {
	var p ToolCallParams
	_ = json.Unmarshal(req.Params, &p)
	payload, _ := p.Arguments["payload"].(string)
	tag := os.Getenv(fakeServerEnv + "_TAG")
	text := fmt.Sprintf("%s:%s", p.Name, payload)
	if tag != "" {
		text = tag + ":" + text
	}
	writeLine(out, JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: mustMarshal(ToolCallResult{
			Content: []ToolContent{{Type: "text", Text: text}},
		}),
	})
}

func writeFakeToolsList(out *bufio.Writer, mode, cursor string, calls, id int) {
	readOnly := true
	notReadOnly := false
	alpha := DiscoveredTool{
		Name:        "alpha",
		Description: "Alpha tool.",
		InputSchema: map[string]interface{}{"type": "object"},
		Annotations: &ToolAnnotations{ReadOnlyHint: &readOnly},
	}
	beta := DiscoveredTool{
		Name:        "beta",
		Description: "Beta tool.",
		InputSchema: map[string]interface{}{"type": "object"},
		Annotations: &ToolAnnotations{ReadOnlyHint: &notReadOnly},
	}
	gamma := DiscoveredTool{
		Name:        "gamma",
		Description: "Gamma tool with no annotations at all.",
		InputSchema: map[string]interface{}{"type": "object"},
	}

	write := func(result ListToolsResult) {
		writeLine(out, JSONRPCResponse{JSONRPC: "2.0", ID: id, Result: mustMarshal(result)})
	}

	switch mode {
	case "tools-list-paged":
		if cursor == "" {
			write(ListToolsResult{Tools: []DiscoveredTool{alpha}, NextCursor: "page-2"})
		} else {
			write(ListToolsResult{Tools: []DiscoveredTool{beta}})
		}
	case "tools-list-endless":
		write(ListToolsResult{Tools: []DiscoveredTool{alpha}, NextCursor: "always-more"})
	case "empty-list":
		write(ListToolsResult{Tools: nil})
	case "list-changed":
		if calls == 1 {
			write(ListToolsResult{Tools: []DiscoveredTool{alpha}})
			writeLine(out, JSONRPCNotification{JSONRPC: "2.0", Method: "notifications/tools/list_changed"})
		} else {
			write(ListToolsResult{Tools: []DiscoveredTool{alpha, beta}})
		}
	case "slow-list":
		time.Sleep(500 * time.Millisecond)
		write(ListToolsResult{Tools: []DiscoveredTool{alpha, beta, gamma}})
	default:
		write(ListToolsResult{Tools: []DiscoveredTool{alpha, beta, gamma}})
	}
}

func startFakeClient(t *testing.T, mode string) *MCPClient {
	t.Helper()
	c := NewMCPClient(MCPClientConfig{BinaryPath: os.Args[0], RequestTimeout: 2 * time.Second})
	startFakeClientWithEnv(t, c, mode)

	t.Cleanup(func() { c.ForceShutdown() })

	if err := c.WaitForReady(context.Background()); err != nil {
		t.Fatalf("假 MCP 服务器初始化失败: %v", err)
	}
	if !c.IsReady() {
		t.Fatal("IsReady() = false 而 WaitForReady 已返回 nil")
	}
	return c
}

func startFakeClientWithEnv(t *testing.T, c *MCPClient, mode string) {
	t.Helper()
	cmd := exec.Command(c.cfg.BinaryPath)
	cmd.Env = append(os.Environ(), fakeServerEnv+"="+mode)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start fake server: %v", err)
	}

	c.mu.Lock()
	c.cmd = cmd
	c.stdin = stdin
	c.out = bufio.NewReaderSize(stdout, 1<<20)
	c.mu.Unlock()
	c.alive.Store(true)

	go c.readLoop()
	if err := c.performInitialize(context.Background()); err != nil {
		t.Fatalf("performInitialize: %v", err)
	}
	c.markReady(nil)
}

func callTool(t *testing.T, c *MCPClient, name, payload string) string {
	t.Helper()
	res, err := c.CallTool(context.Background(), name, map[string]interface{}{"payload": payload})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", name, err)
	}
	if len(res.Content) != 1 {
		t.Fatalf("content = %+v, want 一块文本", res.Content)
	}
	return res.Content[0].Text
}

func TestMCPClient_InitializeAndCallTool(t *testing.T) {
	c := startFakeClient(t, "plain")

	if got := callTool(t, c, "codeseek_search", "q1"); got != "codeseek_search:q1" {
		t.Errorf("结果 = %q, want 工具名与入参回显", got)
	}

	if got := callTool(t, c, "codeseek_callees", "q2"); got != "codeseek_callees:q2" {
		t.Errorf("第二次 = %q, want 各自的回显", got)
	}
	if !c.IsAlive() {
		t.Error("IsAlive() = false，正常调用之后应当仍然存活")
	}
}

func TestMCPClient_WireFormat(t *testing.T) {
	c := startFakeClient(t, "plain")
	callTool(t, c, "codeseek_skeleton", "p")

	req := JSONRPCRequest{JSONRPC: "2.0", ID: 7, Method: "tools/call", Params: mustMarshal(ToolCallParams{
		Name: "codeseek_snippet", Arguments: map[string]interface{}{"qualified_name": "Foo.Bar"},
	})}
	var back map[string]any
	if err := json.Unmarshal(mustMarshal(req), &back); err != nil {
		t.Fatalf("请求不可序列化: %v", err)
	}
	if back["jsonrpc"] != "2.0" || back["method"] != "tools/call" {
		t.Errorf("线上格式 = %v, want jsonrpc=2.0 method=tools/call", back)
	}
	params, _ := back["params"].(map[string]any)
	if params["name"] != "codeseek_snippet" {
		t.Errorf("params = %v, want name 为 MCP 侧工具名", params)
	}
	args, _ := params["arguments"].(map[string]any)
	if args["qualified_name"] != "Foo.Bar" {
		t.Errorf("arguments = %v, want 原样透传 yagent 侧参数", args)
	}
	if id, _ := back["id"].(float64); id != 7 {
		t.Errorf("id = %v, want 数字 7（配对的键）", back["id"])
	}
}

func TestMCPClient_RPCErrorSurfaces(t *testing.T) {
	c := startFakeClient(t, "plain")
	_, err := c.doRequest(context.Background(), JSONRPCRequest{JSONRPC: "2.0", ID: int(c.nextID.Add(1)), Method: "resources/list"})
	if err == nil {
		t.Fatal("假服务器返回了 error 响应，客户端却报成功")
	}
	if !strings.Contains(err.Error(), "-32601") || !strings.Contains(err.Error(), "method not found") {
		t.Errorf("err = %v, want 带上 code 与 provider 的 message", err)
	}
}

func TestMCPClient_OutOfOrderResponsesPairCorrectly(t *testing.T) {
	c := startFakeClient(t, "reverse")

	var wg sync.WaitGroup
	got := make([]string, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			res, err := c.CallTool(ctx, fmt.Sprintf("tool%d", i), map[string]interface{}{"payload": fmt.Sprintf("p%d", i)})
			if err != nil {
				t.Errorf("CallTool %d: %v", i, err)
				return
			}
			got[i] = res.Content[0].Text
		}(i)
	}
	wg.Wait()

	if got[0] != "tool0:p0" || got[1] != "tool1:p1" {
		t.Errorf("结果 = %q，want 各自配回自己的调用（乱序即串台）", got)
	}
}

func TestMCPClient_ToleratesJunkAndNotifications(t *testing.T) {
	c := startFakeClient(t, "junk-first")

	for i := 0; i < 3; i++ {
		if got := callTool(t, c, "codeseek_callers", fmt.Sprintf("n%d", i)); got != fmt.Sprintf("codeseek_callers:n%d", i) {
			t.Errorf("第 %d 次 = %q, want 正常回显", i+1, got)
		}
	}
	if !c.IsAlive() {
		t.Error("噪声行让 readLoop 退出了")
	}
}

func TestMCPClient_ConcurrentLargeCallsStayFramed(t *testing.T) {
	c := startFakeClient(t, "plain")

	const n = 40
	big := strings.Repeat("payload-", 512)

	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, errs[i] = c.CallTool(ctx, fmt.Sprintf("t%d", i), map[string]interface{}{"payload": fmt.Sprintf("%s#%d", big, i)})
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("并发调用 %d 失败: %v（帧交错会让两条请求一起烂掉）", i, err)
		}
	}
}

func TestMCPClient_CallTimeoutLeavesClientUsable(t *testing.T) {
	c := startFakeClient(t, "plain")

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	_, err := c.doRequest(ctx, JSONRPCRequest{JSONRPC: "2.0", ID: 424242, Method: "no_reply"})
	if err == nil {
		t.Fatal("服务器不回应时 doRequest 却成功返回")
	}
	if !errors.Is(err, context.DeadlineExceeded) && !strings.Contains(err.Error(), "timed out") {
		t.Errorf("err = %v, want 说明超时/取消", err)
	}

	c.mu.Lock()
	_, stuck := c.requests[424242]
	c.mu.Unlock()
	if stuck {
		t.Error("超时之后 requests map 里仍留着那条在飞请求")
	}

	if got := callTool(t, c, "after-timeout", "x"); got != "after-timeout:x" {
		t.Errorf("超时后的新调用 = %q", got)
	}
}

func TestCallToolHonoursRequestTimeout(t *testing.T) {
	c := NewMCPClient(MCPClientConfig{BinaryPath: os.Args[0]})
	startFakeClientWithEnv(t, c, "hang")
	defer c.ForceShutdown()
	c.cfg.RequestTimeout = 150 * time.Millisecond

	errCh := make(chan error, 1)
	start := time.Now()
	go func() {
		_, err := c.CallTool(context.Background(), "codeseek_search", map[string]interface{}{"payload": "x"})
		errCh <- err
	}()
	var err error
	select {
	case err = <-errCh:
	case <-time.After(5 * time.Second):
		t.Fatal("CallTool 在 5s 内没有返回 —— 请求自己的 deadline 没生效，而调用方没给 deadline")
	}
	if err == nil {
		t.Fatal("服务器永不回包时 CallTool 却成功了")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want errors.Is(context.DeadlineExceeded) —— 该由请求自己的 deadline 判死", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("耗时 %v, want 在 150ms 那一侧结束（调用方没给 deadline）", elapsed)
	}
}

func TestCallToolKeepsCallerDeadline(t *testing.T) {
	c := NewMCPClient(MCPClientConfig{BinaryPath: os.Args[0]})
	startFakeClientWithEnv(t, c, "hang")
	defer c.ForceShutdown()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.CallTool(ctx, "codeseek_search", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want 调用方的 deadline 判死", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("耗时 %v, want 在调用方的 100ms 一侧结束，而不是等客户端默认的 30s —— 说明请求的 deadline 顶掉了调用方的 ctx", elapsed)
	}
}

func TestIsAliveStaysRaceFreeWhileShutdownReapsChild(t *testing.T) {
	c := startFakeClient(t, "plain")

	done := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				_ = c.IsAlive()
			}
		}()
	}

	c.ForceShutdown()
	close(done)
	wg.Wait()

	if c.IsAlive() {
		t.Error("ForceShutdown 之后 IsAlive() = true")
	}
}

func TestMCPClient_ProcessDeathReleasesPendingCalls(t *testing.T) {
	c := startFakeClient(t, "die-on-call")

	_, err := c.CallTool(context.Background(), "die", nil)
	if err == nil {
		t.Fatal("服务器在收到该请求后立刻退出，CallTool 却成功了")
	}
	if !strings.Contains(err.Error(), "response channel closed") && !strings.Contains(err.Error(), "tool call failed") {
		t.Errorf("err = %v, want 说明管道/响应通道已断", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for c.IsAlive() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if c.IsAlive() {
		t.Error("子进程已退出，IsAlive() 仍然报告存活")
	}

	if _, err := c.CallTool(context.Background(), "anything", nil); err == nil {
		t.Error("客户端已死却仍然接受调用")
	}
}

func TestCallToolBeforeReadyIsIndexBuilding(t *testing.T) {
	c := startFakeClient(t, "plain")
	c.initialized.Store(false)

	_, err := c.CallTool(context.Background(), "codeseek_search", nil)
	if !errors.Is(err, ErrIndexBuilding) {
		t.Fatalf("err = %v, want ErrIndexBuilding（包装链不能断，调用方按 errors.Is 判定）", err)
	}
	if !strings.Contains(err.Error(), IndexBuildingMessage) {
		t.Errorf("err = %v, want 带上可执行的替代方案文案", err)
	}
	if !strings.Contains(err.Error(), "read_file") {
		t.Errorf("提示里没有点名可用的文件工具: %v", err)
	}

	dead := NewMCPClient(MCPClientConfig{BinaryPath: os.Args[0]})
	if _, err := dead.CallTool(context.Background(), "codeseek_search", nil); err == nil ||
		errors.Is(err, ErrIndexBuilding) {
		t.Errorf("未启动的客户端 err = %v, want 非 ErrIndexBuilding 的明确错误", err)
	}
}

func TestMCPClient_ShutdownIsIdempotent(t *testing.T) {
	c := startFakeClient(t, "plain")

	c.Shutdown()

	c.Shutdown()

	if c.IsAlive() {
		t.Error("Shutdown 之后 IsAlive() 仍为 true")
	}
	if err := c.InitError(); err != nil {
		t.Errorf("InitError() = %v, want nil（初始化当时是成功的）", err)
	}

	c.ForceShutdown()
}

func TestMCPClient_ForceShutdownKillsSubprocess(t *testing.T) {
	c := startFakeClient(t, "plain")
	pid := c.cmd.Process.Pid

	c.ForceShutdown()
	c.ForceShutdown()

	if ps := c.cmd.ProcessState; ps == nil {
		t.Errorf("pid %d 的 ProcessState = nil, want 已被 Wait 收尸（否则留下孤儿 codeseek）", pid)
	}
	if c.IsAlive() {
		t.Error("ForceShutdown 之后 IsAlive() = true")
	}
}

func TestNewMCPClientDefaults(t *testing.T) {
	c := NewMCPClient(MCPClientConfig{BinaryPath: "/nope"})
	if c.cfg.RequestTimeout != defaultMCPRequestTimeout {
		t.Errorf("cfg.RequestTimeout = %v, want 兜底 %v", c.cfg.RequestTimeout, defaultMCPRequestTimeout)
	}
	if got := NewMCPClient(MCPClientConfig{BinaryPath: "/nope", RequestTimeout: 250 * time.Millisecond}); got.cfg.RequestTimeout != 250*time.Millisecond {
		t.Errorf("调用方给了 250ms 却被改成 %v, want 保持 250ms", got.cfg.RequestTimeout)
	}
	if c.IsReady() {
		t.Error("新建客户端 IsReady() = true")
	}
	if c.IsAlive() {
		t.Error("新建客户端 IsAlive() = true")
	}
	if err := c.InitError(); err != nil {
		t.Errorf("还没尝试初始化就报 InitError: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := c.WaitForReady(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("WaitForReady = %v, want 超时", err)
	}
}

func TestMustMarshalPanicsOnUnmarshalable(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Error("mustMarshal(不可序列化值) 没有 panic")
		}
	}()
	mustMarshal(map[string]any{"bad": func() {}})
}

func TestCaptureWriterSplitsStderrLines(t *testing.T) {
	h := &collectHandler{}
	c := NewMCPClient(MCPClientConfig{BinaryPath: "/nope"})
	c.logger = slog.New(h)

	w := &captureWriter{logger: c.logger}
	n, err := w.Write([]byte("第一行\n第二行\n\n"))
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if n != len("第一行\n第二行\n\n") {
		t.Errorf("写入 %d 字节, want 全部（少报会让 io.Copy 认为出错）", n)
	}
	if got := strings.Count(h.joined(), "MCP server stderr"); got != 2 {
		t.Errorf("stderr 被记成 %d 条, want 按行拆成 2 条（空行不该也占一条）", got)
	}
}

func TestBytesLines(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"a", []string{"a"}},
		{"a\nb", []string{"a", "b"}},
		{"a\nb\n", []string{"a", "b"}},
		{"\n\n", nil},
		{"a\n\nb", []string{"a", "b"}},
	}
	for _, tc := range cases {
		got := bytesLines([]byte(tc.in))
		if len(got) != len(tc.want) {
			t.Errorf("bytesLines(%q) = %q, want %q", tc.in, got, tc.want)
			continue
		}
		for i := range got {
			if string(got[i]) != tc.want[i] {
				t.Errorf("bytesLines(%q)[%d] = %q, want %q", tc.in, i, got[i], tc.want[i])
			}
		}
	}
}

type collectHandler struct {
	mu   sync.Mutex
	msgs []string
}

func (h *collectHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *collectHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.msgs = append(h.msgs, r.Message)
	return nil
}

func (h *collectHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *collectHandler) WithGroup(string) slog.Handler      { return h }

func (h *collectHandler) joined() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.msgs, "\n")
}
