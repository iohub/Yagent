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

// 本包是自研的 stdio JSON-RPC 2.0 客户端，对着 codeseek 子进程说话：请求/响应配不上对时，
// 某个检索工具会"永远转圈"或把 A 的结果交给 B。假服务器 = 重新执行测试二进制（TestMain 认环境变量）。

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

	var pending []fakeRequest // 供 reverse 模式攒批
	listCalls := 0
	initCalls := 0

	for in.Scan() {
		line := in.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		var req fakeRequest
		if err := json.Unmarshal(line, &req); err != nil {
			// 帧被写坏了（并发写交错的典型症状）：把证据留在 stderr。
			fmt.Fprintf(os.Stderr, "MALFORMED_FRAME %d bytes: %v\n", len(line), err)
			continue
		}

		switch req.Method {
		case "initialize":
			initCalls++
			switch mode {
			case "no-initialize":
				continue // 永远不回 initialize：用来钉"慢启动不该被判死并重开"
			case "slow-initialize":
				// 像 codeseek 冷启动那样慢：Start 若同步等发现，这条就会把测试拖过阈值
				time.Sleep(700 * time.Millisecond)
			case "initialize-drops":
				// 前 N 次不回包（N 来自 <env>_INIT_DROPS），第 N+1 次正常：客户端必须在同一条连接上重试成功。
				if drops, _ := strconv.Atoi(os.Getenv(fakeServerEnv + "_INIT_DROPS")); initCalls <= drops {
					continue
				}
			case "initialize-late":
				// 第一次握手迟到应答（客户端早已超时）：那条响应只能被当作未知 id 丢弃。延迟走
				// 环境变量，让用例自己摆到"第一次已超时、第二次还在等"的窗口里，而不是赌绝对耗时。
				if initCalls == 1 {
					delay := 250 * time.Millisecond
					if ms, err := strconv.Atoi(os.Getenv(fakeServerEnv + "_INIT_DELAY_MS")); err == nil && ms > 0 {
						delay = time.Duration(ms) * time.Millisecond
					}
					time.Sleep(delay)
				}
			case "initialize-error":
				// JSON-RPC 级错误：重发一百次也是同一个答案，客户端不该重试。
				writeLine(out, JSONRPCResponse{
					JSONRPC: "2.0", ID: req.ID,
					Error: &JSONRPCError{Code: -32600, Message: "initialize rejected by fake server"},
				})
				continue
			case "initialize-die":
				os.Exit(0) // 进程在握手途中消失：只剩 Manager 的重连路径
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
			// 通知与"故意不回"都没有响应：前者是协议规定，后者用来测超时路径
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
				// 干扰行：非法 JSON、通知、无人认领的响应 ID —— 客户端必须全部跳过。
				_, _ = out.WriteString("this is not json\n")
				writeLine(out, JSONRPCNotification{JSONRPC: "2.0", Method: "notifications/message", Params: mustMarshal(map[string]any{"msg": "hi"})})
				writeLine(out, JSONRPCResponse{JSONRPC: "2.0", ID: 999999, Result: mustMarshal(map[string]any{"orphan": true})})
				_ = out.Flush()
			case "reverse":
				pending = append(pending, req)
				if len(pending) < 2 {
					continue // 攒够两条再倒序回，制造确定性的乱序
				}
				for i := len(pending) - 1; i >= 0; i-- {
					writeToolResult(out, pending[i])
				}
				pending = pending[:0]
				continue
			case "slow":
				time.Sleep(300 * time.Millisecond)
			case "hang":
				// 收到请求但永不回包：用来测**每条请求自己的 deadline**。
				continue
			case "die-on-call":
				if p.Name == "die" {
					os.Exit(0) // 不给响应直接消失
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

// writeToolResult 用这条请求自己的 name/payload 回显：乱序模式下两条攒在一起回复，
// 若用"最后一条的上下文"回显就测不出串台。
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

// writeFakeToolsList 覆盖 tools/list 的几种形状。readOnly 指针三态：true 只读、
// false 有副作用、nil 没声明（按写处理）。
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
	// 用环境变量而不是命令行 flag 选模式：测试二进制会拒绝未知 -flag。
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

// 协议形状：jsonrpc 版本、method、params 里的 name/arguments —— codeseek 侧只认这三个字段。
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

// 响应乱序到达必须仍按 ID 配回各自的调用方 —— 配错的后果是把一个工具的检索结果喂给另一个工具。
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

// 并发只读工具（toolbatch 会同时发多个检索请求）：大请求交错会让双方都超时。
func TestMCPClient_ConcurrentLargeCallsStayFramed(t *testing.T) {
	c := startFakeClient(t, "plain")

	const n = 40
	big := strings.Repeat("payload-", 512) // ~4KB，远超 PIPE_BUF 的一半量级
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

	// 超时后在飞表必须被清掉（defer delete），否则 ID 会一直被占用。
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

// 每条请求自己的 deadline：工具线程拿的是没有 deadline 的任务 ctx，而子进程可能就是不回包
// （索引重建中卡住、或崩溃后挂在管道上）—— 没有这一层那条 goroutine 永远转圈。
func TestCallToolHonoursRequestTimeout(t *testing.T) {
	c := NewMCPClient(MCPClientConfig{BinaryPath: os.Args[0]})
	startFakeClientWithEnv(t, c, "hang")
	defer c.ForceShutdown()
	// 上限压短只为了让用例跑得快 —— 判据是"会返回"，不是"等多久"。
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
		// 走到这里就是 per-request deadline 不见了：调用方没给 deadline，这条请求会永远转圈。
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

// 调用方给得更短时听调用方的。守的是把 deadline 做成 `context.WithTimeout(Background(), timeout)`
// 的写错 —— 那会整条丢掉调用方的取消链（AGENTS.md §11 坑 17 同族）。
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

// IsAlive 的读侧只能碰原子位：旧实现读 `cmd.ProcessState`，而那个字段由 cmd.Wait() 在
// Shutdown/ForceShutdown 收尾里写 —— 读侧与收尾竞速会拿到「非空但还没填完」的值。
// 这里 8 条线程从 ForceShutdown 之前一直查到它返回，覆盖整个收尾窗口。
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

// 子进程中途消失时，在飞调用必须被解栈（返回错误而非永久挂起），且客户端从此报告"不存活"。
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

// 索引构建期间（initialize 还没完成）调用工具必须回落 ErrIndexBuilding + 替代方案提示 ——
// Agent 靠它决定换工具还是重试。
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

	// 进程不存活时是另一种错误，不能被误报成"索引构建中"（那会让 Agent 白等）。
	dead := NewMCPClient(MCPClientConfig{BinaryPath: os.Args[0]})
	if _, err := dead.CallTool(context.Background(), "codeseek_search", nil); err == nil ||
		errors.Is(err, ErrIndexBuilding) {
		t.Errorf("未启动的客户端 err = %v, want 非 ErrIndexBuilding 的明确错误", err)
	}
}

func TestMCPClient_ShutdownIsIdempotent(t *testing.T) {
	c := startFakeClient(t, "plain")

	c.Shutdown() // 正常收尾：发 shutdown 请求 → 等进程退出
	c.Shutdown() // 第二次必须直接返回，不得重复 kill/wait

	if c.IsAlive() {
		t.Error("Shutdown 之后 IsAlive() 仍为 true")
	}
	// InitError 只描述初始化那次尝试：启动成功过就恒为 nil，Shutdown 不能事后改写它。
	if err := c.InitError(); err != nil {
		t.Errorf("InitError() = %v, want nil（初始化当时是成功的）", err)
	}

	c.ForceShutdown()
}

func TestMCPClient_ForceShutdownKillsSubprocess(t *testing.T) {
	c := startFakeClient(t, "plain")
	pid := c.cmd.Process.Pid

	c.ForceShutdown()
	c.ForceShutdown() // 幂等

	// 唯一的强不变量：进程已被 Wait 收尸（ProcessState 非空），否则留下孤儿 codeseek 与索引锁；
	// 不断言死法 —— stdin 先关闭时子进程可能已经自己退出 0，Kill() 只是空跑。
	if ps := c.cmd.ProcessState; ps == nil {
		t.Errorf("pid %d 的 ProcessState = nil, want 已被 Wait 收尸（否则留下孤儿 codeseek）", pid)
	}
	if c.IsAlive() {
		t.Error("ForceShutdown 之后 IsAlive() = true")
	}
}

func TestNewMCPClientDefaults(t *testing.T) {
	c := NewMCPClient(MCPClientConfig{BinaryPath: "/nope"})
	// 配置模板承诺 "request_timeout ≤0 → 30"，兜底兑现点只在构造函数里（AGENTS.md §11 坑 25）。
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
	// mustMarshal 的 panic 是刻意的：JSON-RPC 参数无法序列化时不能发半条消息出去。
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

// collectHandler 收集 slog 记录，用来断言"stderr 有没有按行拆"。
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
