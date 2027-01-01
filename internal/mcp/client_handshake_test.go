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

func shortInitializeBackoff(t *testing.T, d time.Duration) {
	t.Helper()
	prev := initializeRetryBackoffBase
	initializeRetryBackoffBase = d
	t.Cleanup(func() { initializeRetryBackoffBase = prev })
}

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

func TestMCPClient_HandshakeDiscardsLateInitializeResponse(t *testing.T) {
	shortInitializeBackoff(t, 250*time.Millisecond)
	h := &collectHandler{}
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

func TestHandshakeBudgetCoversAllRetries(t *testing.T) {
	shortInitializeBackoff(t, 2*time.Second)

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
