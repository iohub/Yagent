package mcp

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"
)

// 握手重试的全部判据都在这个文件里。三件事各自一条闸门：
//   1. 超时值得重试 —— codeseek 对重复 initialize 幂等（实测第二次返回逐字节相同
//      的 result、不重置索引），所以同一条连接上重发是安全的；
//   2. 进程死了不重试 —— 那是 Manager 的 reconnectLoop 的活儿（它才该付重启与重新
//      索引的代价），客户端自己重试只会把"进程不在"伪装成"索引构建中"；
//   3. 协议级错误不重试 —— 重发一百次也是同一个答案。

// shortInitializeBackoff 把真实退避压到测试尺度（2s/4s 会让每条用例多等 6s）。
// 包级 var 是仓库约定好的 seam：重连/重试类测试不许 sleep 真实退避（根 AGENTS.md §8.3）。
func shortInitializeBackoff(t *testing.T, d time.Duration) {
	t.Helper()
	prev := initializeRetryBackoffBase
	initializeRetryBackoffBase = d
	t.Cleanup(func() { initializeRetryBackoffBase = prev })
}

// startHandshakeClient 走**真实的 Start 路径**（后台 initialize + 重试），
// 而不是 startFakeClientWithEnv 的手动接线：被测的正是那条后台握手。
func startHandshakeClient(t *testing.T, mode string, readyTimeout time.Duration, extraEnv map[string]string, handler *collectHandler) *MCPClient {
	t.Helper()
	env := map[string]string{fakeServerEnv: mode}
	for k, v := range extraEnv {
		env[k] = v
	}
	c := NewMCPClient(MCPClientConfig{
		BinaryPath:     os.Args[0],
		Env:            env,
		RequestTimeout: 2 * time.Second,
		ReadyTimeout:   readyTimeout,
	})
	if handler != nil {
		// 要在 Start 之前换掉 logger：重试的 WARN 是在后台 goroutine 里打的。
		c.logger = slog.New(handler)
	}
	if err := c.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(c.ForceShutdown)
	return c
}

func TestMCPClient_HandshakeRetriesOnTimeout(t *testing.T) {
	shortInitializeBackoff(t, 20*time.Millisecond)
	h := &collectHandler{}
	// 前两次 initialize 不回包（服务端丢弃），第三次正常应答。
	c := startHandshakeClient(t, "initialize-drops", 120*time.Millisecond,
		map[string]string{fakeServerEnv + "_INIT_DROPS": "2"}, h)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.WaitForReady(ctx); err != nil {
		t.Fatalf("WaitForReady = %v, want 第三次尝试成功（两次超时不该把健康进程判死）", err)
	}
	if !c.IsReady() {
		t.Error("IsReady() = false 而 WaitForReady 已返回 nil")
	}
	if got := callTool(t, c, "codeseek_search", "q1"); got != "codeseek_search:q1" {
		t.Errorf("重试成功后的调用 = %q, want 正常回显", got)
	}
	if !strings.Contains(h.joined(), "retrying") {
		t.Errorf("重试没有留下 WARN 日志（下次没人能从日志看出是慢启动）: %s", h.joined())
	}
}

func TestMCPClient_HandshakeGivesUpAfterAllAttempts(t *testing.T) {
	shortInitializeBackoff(t, 10*time.Millisecond)
	h := &collectHandler{}
	// 服务端永不回 initialize：每次尝试都吃满 ReadyTimeout 的预算。
	const perAttempt = 60 * time.Millisecond
	c := startHandshakeClient(t, "no-initialize", perAttempt, nil, h)

	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := c.WaitForReady(ctx)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("全部尝试都超时，WaitForReady 却成功返回")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want errors.Is(context.DeadlineExceeded)（超时类失败要可识别）", err)
	}
	if min := maxInitializeAttempts * perAttempt; elapsed < min {
		t.Errorf("耗时 %v, want ≥ %v（%d 次尝试各自吃满一次预算）", elapsed, min, maxInitializeAttempts)
	}
	// 上界只用来抓"退避没走 seam、真等了 2s/4s"：子进程启动在 -race 下本身就有几百毫秒。
	if elapsed > 3*time.Second {
		t.Errorf("耗时 %v, want 退避走 seam（10ms/20ms），不是真实的 2s/4s", elapsed)
	}
	if !c.IsAlive() {
		t.Error("进程一直活着，重试用尽后不该被杀（一次慢索引会被变成 N 次）")
	}
	if c.InitError() == nil {
		t.Error("InitError() = nil，want 最后一次握手的失败原因")
	}
	if got := strings.Count(h.joined(), "retrying"); got != maxInitializeAttempts-1 {
		t.Errorf("重试日志 %d 条, want %d 条（每次重试都要在日志里看得见）", got, maxInitializeAttempts-1)
	}
}

func TestMCPClient_HandshakeNoRetryWhenProcessDies(t *testing.T) {
	shortInitializeBackoff(t, 300*time.Millisecond)
	h := &collectHandler{}
	// 收到 initialize 就退出：进程死了没有任何重试的意义。
	c := startHandshakeClient(t, "initialize-die", 5*time.Second, nil, h)

	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := c.WaitForReady(ctx)
	if err == nil {
		t.Fatal("进程在握手途中退出，WaitForReady 却成功返回")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want 说明进程消失，而不是一个握手超时（后者会掩盖真因）", err)
	}
	// 不断言绝对耗时：`-race` 下 TSan 在进程退出时固定 sleep 1s（atexit_sleep_ms），
	// 那段既不属于握手也不属于重试。判据是"有没有重试"，而重试必然先打一条 WARN。
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("耗时 %v, want 一次尝试之内有结论", elapsed)
	}
	if c.IsAlive() {
		t.Error("子进程已退出，IsAlive() 仍为 true")
	}
	if strings.Contains(h.joined(), "retrying") {
		t.Errorf("进程已死却仍打了重试日志: %s", h.joined())
	}
}

func TestMCPClient_HandshakeNoRetryOnRPCError(t *testing.T) {
	shortInitializeBackoff(t, 300*time.Millisecond)
	h := &collectHandler{}
	// 协议级错误（服务端明确拒绝 initialize）：重发一百次也是同一个答案。
	c := startHandshakeClient(t, "initialize-error", 5*time.Second, nil, h)

	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := c.WaitForReady(ctx)
	if err == nil {
		t.Fatal("initialize 收到 JSON-RPC 错误，WaitForReady 却成功返回")
	}
	if !strings.Contains(err.Error(), "-32600") {
		t.Errorf("err = %v, want 带上 JSON-RPC 错误码（协议级错误要原样上报）", err)
	}
	if elapsed := time.Since(start); elapsed >= 300*time.Millisecond {
		t.Errorf("耗时 %v, want 不重试", elapsed)
	}
	if !c.IsAlive() {
		t.Error("协议级错误不该杀进程：它可能只是这一个 server 的实现问题")
	}
	if strings.Contains(h.joined(), "retrying") {
		t.Errorf("协议级错误仍被重试了: %s", h.joined())
	}
}

// 第一次握手的应答迟到（超过 ReadyTimeout 才到）：第二次尝试必须成功，
// 而那条迟到响应只能被 readLoop 当"未知 id"丢弃 —— 它要是被错配给正在飞的
// 第二次握手，调用方就会把一个 initialize 的结果当成 tool call 的结果。
func TestMCPClient_HandshakeDiscardsLateInitializeResponse(t *testing.T) {
	shortInitializeBackoff(t, 250*time.Millisecond)
	h := &collectHandler{}
	// 时间窗：第一次握手 200ms 超时 → 退避 250ms → 第二次握手在 450ms 发出。
	// 服务端对第一条请求等到 450ms 才应答，于是那条响应落在"第二次握手还在飞"的窗口里。
	c := startHandshakeClient(t, "initialize-late", 200*time.Millisecond,
		map[string]string{fakeServerEnv + "_INIT_DELAY_MS": "450"}, h)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.WaitForReady(ctx); err != nil {
		t.Fatalf("WaitForReady = %v, want 迟到响应之后的第二次握手成功", err)
	}
	if !waitFor(2*time.Second, func() bool { return strings.Contains(h.joined(), "unknown request ID") }) {
		t.Errorf("迟到响应没有被当作未知 id 丢弃: %s", h.joined())
	}
	if got := callTool(t, c, "codeseek_search", "after-late"); got != "codeseek_search:after-late" {
		t.Errorf("迟到响应之后的调用 = %q, want 各自配回自己的 id", got)
	}
}

// 预算推导是 Manager 等待上界的唯一来源：算错了要么等太短（重试期间放弃，
// 状态永久停在 starting），要么等太久（一次死握手挂住整条发现 goroutine）。
func TestHandshakeBudgetCoversAllRetries(t *testing.T) {
	shortInitializeBackoff(t, 2*time.Second) // 显式钉住缺省退避，别受其它用例的 seam 影响
	const perAttempt = 10 * time.Second
	want := time.Duration(maxInitializeAttempts)*perAttempt + 2*time.Second + 4*time.Second + handshakeBudgetMargin

	if got := handshakeBudget(perAttempt); got != want {
		t.Errorf("handshakeBudget(%v) = %v, want %v", perAttempt, got, want)
	}
	c := NewMCPClient(MCPClientConfig{BinaryPath: "/nope", ReadyTimeout: perAttempt})
	if got := c.HandshakeBudget(); got != want {
		t.Errorf("HandshakeBudget() = %v, want %v（要按自己的 ReadyTimeout 算）", got, want)
	}
	if got := NewMCPClient(MCPClientConfig{BinaryPath: "/nope"}).HandshakeBudget(); got < defaultMCPReadyTimeout {
		t.Errorf("缺省 HandshakeBudget = %v, want ≥ 单次预算 %v", got, defaultMCPReadyTimeout)
	}
}

// initialize 的预算与普通请求必须分开兜底，且兜底只在 NewMCPClient 一处。
func TestNewMCPClientDefaultsReadyTimeout(t *testing.T) {
	c := NewMCPClient(MCPClientConfig{BinaryPath: "/nope"})
	if c.cfg.ReadyTimeout != defaultMCPReadyTimeout {
		t.Errorf("cfg.ReadyTimeout = %v, want 兜底 %v", c.cfg.ReadyTimeout, defaultMCPReadyTimeout)
	}
	if c.cfg.RequestTimeout != defaultMCPRequestTimeout {
		t.Errorf("cfg.RequestTimeout = %v, want 兜底 %v（两条预算各自独立）", c.cfg.RequestTimeout, defaultMCPRequestTimeout)
	}
	if got := NewMCPClient(MCPClientConfig{BinaryPath: "/nope", ReadyTimeout: 250 * time.Millisecond}); got.cfg.ReadyTimeout != 250*time.Millisecond {
		t.Errorf("调用方给了 250ms 却被改成 %v, want 保持 250ms", got.cfg.ReadyTimeout)
	}
}
