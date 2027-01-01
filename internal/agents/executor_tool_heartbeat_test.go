package agents

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"yagent/internal/agents/activity"
	"yagent/internal/llm"
	"yagent/internal/supervise"
	"yagent/internal/tools"
)

func restoreToolHeartbeatInterval(t *testing.T, d time.Duration) {
	t.Helper()
	old := toolHeartbeatInterval
	toolHeartbeatInterval = d
	t.Cleanup(func() { toolHeartbeatInterval = old })
}

func TestRunToolCallKeepsIdleWatchdogAlive(t *testing.T) {
	restoreToolHeartbeatInterval(t, 10*time.Millisecond)

	const (
		idleTimeout  = 300 * time.Millisecond
		toolDuration = 900 * time.Millisecond
	)

	slow := tools.NewAdapter("deepthinking", "slow cognitive tool",
		func(ctx context.Context, _ map[string]interface{}) (interface{}, error) {
			select {
			case <-time.After(toolDuration):
				return "analysis", nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})

	grp, base := supervise.New(context.Background(), "test/tool-heartbeat")
	ctx, cancel := activity.WithIdleTimeout(base, activity.Options{
		IdleTimeout:   idleTimeout,
		CheckInterval: 10 * time.Millisecond,
	})

	cfg := &ExecutorConfig{
		Surface:   tools.NewSurfaceFromAdapters("test-agent", slow),
		AgentName: "heartbeat-test",
	}
	call := llm.ToolCall{
		ID:       "call_heartbeat",
		Type:     "function",
		Function: llm.FunctionCall{Name: "deepthinking", Arguments: "{}"},
	}

	start := time.Now()
	res, found, err := runToolCall(ctx, cfg, call)
	elapsed := time.Since(start)

	if !found {
		t.Fatal("工具没被 Surface 解析出来，用例没跑到被测分支")
	}
	if err != nil {
		t.Fatalf("工具执行 %v 后被空闲看门狗打断：%v（工具其实只跑了 %v，心跳没续上 idle）",
			elapsed, err, toolDuration)
	}
	if elapsed < toolDuration {
		t.Errorf("耗时 %v < %v：工具被提前放行，断言失去意义", elapsed, toolDuration)
	}
	if !strings.Contains(res, "analysis") {
		t.Errorf("res = %q, want 含 analysis", res)
	}

	cancel()
	if leaked := grp.Drain(time.Second); len(leaked) > 0 {
		t.Errorf("残留 goroutine：%v（工具返回后心跳必须已经退出）", supervise.LeaseNames(leaked))
	}
}

func TestRunToolCallWithHeartbeatDisabledIsNotKeptAlive(t *testing.T) {
	restoreToolHeartbeatInterval(t, 0)

	const idleTimeout = 120 * time.Millisecond

	started := make(chan struct{})
	blocking := tools.NewAdapter("deepthinking", "blocking cognitive tool",
		func(ctx context.Context, _ map[string]interface{}) (interface{}, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		})

	grp, base := supervise.New(context.Background(), "test/tool-heartbeat-off")
	ctx, cancel := activity.WithIdleTimeout(base, activity.Options{
		IdleTimeout:   idleTimeout,
		CheckInterval: 5 * time.Millisecond,
	})
	defer cancel()

	cfg := &ExecutorConfig{
		Surface:   tools.NewSurfaceFromAdapters("test-agent", blocking),
		AgentName: "heartbeat-off-test",
	}
	call := llm.ToolCall{
		ID:       "call_no_heartbeat",
		Type:     "function",
		Function: llm.FunctionCall{Name: "deepthinking", Arguments: "{}"},
	}

	type result struct {
		res   string
		found bool
		err   error
	}
	done := make(chan result, 1)
	go func() {
		res, found, err := runToolCall(ctx, cfg, call)
		done <- result{res: res, found: found, err: err}
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("工具没被调用，用例没跑到被测分支")
	}

	for _, lease := range grp.Pending() {
		if strings.HasPrefix(lease.Name, "agents/tool-heartbeat") {
			t.Fatalf("间隔 0 时不该起心跳 goroutine，此刻还在跑：%s", lease)
		}
	}

	var got result
	select {
	case got = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("runToolCall 没返回：间隔 0 的 noop stop 必须可调用且立即返回")
	}

	if !got.found {
		t.Fatal("工具没被 Surface 解析出来，用例没跑到被测分支")
	}
	if got.err == nil {
		t.Fatalf("心跳关闭后工具仍被保活：err=nil, res=%q（空闲看门狗本该在 %v 处取消它）",
			got.res, idleTimeout)
	}
	var idleErr *activity.IdleTimeoutError
	if cause := context.Cause(ctx); !errors.As(cause, &idleErr) {
		t.Errorf("ctx 取消原因 = %v, want *activity.IdleTimeoutError（被保活会是别的原因或永不取消）", cause)
	}
	if fails := grp.Failures(); len(fails) != 0 {
		t.Errorf("出现了被 recover 的 panic：%v（间隔 0 必须在起 goroutine 之前返回 noop）", fails)
	}

	cancel()
	if leaked := grp.Drain(time.Second); len(leaked) > 0 {
		t.Errorf("残留 goroutine：%v", supervise.LeaseNames(leaked))
	}
}
