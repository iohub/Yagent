package activity

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"
)

func eventually(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return cond()
}

func TestIdleTimeoutNoHeartbeat(t *testing.T) {
	ctx, cancel := WithIdleTimeout(context.Background(), Options{
		IdleTimeout:   50 * time.Millisecond,
		CheckInterval: 10 * time.Millisecond,
	})
	defer cancel()

	select {
	case <-ctx.Done():
		cause := context.Cause(ctx)
		var idleErr *IdleTimeoutError
		if !errors.As(cause, &idleErr) {
			t.Fatalf("cause = %v (%T), want *IdleTimeoutError", cause, cause)
		}
		if idleErr.Threshold != 50*time.Millisecond {
			t.Errorf("Threshold = %v, want 50ms", idleErr.Threshold)
		}
		if idleErr.IdleFor < 50*time.Millisecond || idleErr.IdleFor > 300*time.Millisecond {
			t.Errorf("IdleFor = %v, want ≈ threshold (50ms) + at most a few ticks", idleErr.IdleFor)
		}
		if idleErr.LastActivityKind != "start" {
			t.Errorf("LastActivityKind = %q, want %q", idleErr.LastActivityKind, "start")
		}
		if idleErr.LastActivityAgo != idleErr.IdleFor {
			t.Errorf("LastActivityAgo = %v, want == IdleFor %v", idleErr.LastActivityAgo, idleErr.IdleFor)
		}
		if idleErr.TotalElapsed < idleErr.IdleFor {
			t.Errorf("TotalElapsed = %v, want >= IdleFor %v", idleErr.TotalElapsed, idleErr.IdleFor)
		}
		if idleErr.Error() == "" {
			t.Error("Error() message empty")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ctx not cancelled within 2s without heartbeat")
	}
}

func TestHeartbeatKeepsAliveThenTimesOutAfterStop(t *testing.T) {
	const idleTimeout = 50 * time.Millisecond
	ctx, cancel := WithIdleTimeout(context.Background(), Options{
		IdleTimeout:   idleTimeout,
		CheckInterval: 10 * time.Millisecond,
	})
	defer cancel()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(30 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				Heartbeat(ctx, "hb")
			}
		}
	}()

	time.Sleep(5 * idleTimeout)
	select {
	case <-ctx.Done():
		t.Fatalf("ctx cancelled while heartbeating: %v", context.Cause(ctx))
	default:
	}

	close(stop)
	wg.Wait()
	time.Sleep(idleTimeout + 2*10*time.Millisecond + 30*time.Millisecond)
	select {
	case <-ctx.Done():
		cause := context.Cause(ctx)
		var idleErr *IdleTimeoutError
		if !errors.As(cause, &idleErr) {
			t.Fatalf("cause = %v (%T), want *IdleTimeoutError", cause, cause)
		}
		if idleErr.IdleFor < idleTimeout {
			t.Errorf("IdleFor = %v, want >= %v", idleErr.IdleFor, idleTimeout)
		}
		if idleErr.LastActivityKind != "hb" {
			t.Errorf("LastActivityKind = %q, want %q", idleErr.LastActivityKind, "hb")
		}
	default:
		t.Fatal("ctx not cancelled after heartbeat stopped")
	}
}

func TestTotalTimeoutTriggers(t *testing.T) {
	ctx, cancel := WithIdleTimeout(context.Background(), Options{
		IdleTimeout: time.Second,

		TotalTimeout:  100 * time.Millisecond,
		CheckInterval: 10 * time.Millisecond,
	})
	defer cancel()

	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for ctx.Err() == nil {
			<-ticker.C
			Heartbeat(ctx, "hb:llm:done")
		}
	}()

	select {
	case <-ctx.Done():
		cause := context.Cause(ctx)
		var totalErr *TotalTimeoutError
		if !errors.As(cause, &totalErr) {
			t.Fatalf("cause = %v (%T), want *TotalTimeoutError", cause, cause)
		}
		if totalErr.Limit != 100*time.Millisecond {
			t.Errorf("Limit = %v, want 100ms", totalErr.Limit)
		}
		if totalErr.TotalElapsed < 100*time.Millisecond {
			t.Errorf("TotalElapsed = %v, want >= 100ms", totalErr.TotalElapsed)
		}
		if totalErr.LastActivityKind != "hb:llm:done" {
			t.Errorf("LastActivityKind = %q, want heartbeat label", totalErr.LastActivityKind)
		}
		if totalErr.Error() == "" {
			t.Error("Error() message empty")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ctx not cancelled within 2s (TotalTimeout=100ms)")
	}
}

func TestNoTotalTimeoutWhenZero(t *testing.T) {
	ctx, cancel := WithIdleTimeout(context.Background(), Options{
		IdleTimeout: time.Second,

		TotalTimeout: 0,

		CheckInterval: 10 * time.Millisecond,
	})
	defer cancel()

	go func() {
		ticker := time.NewTicker(15 * time.Millisecond)
		defer ticker.Stop()
		for ctx.Err() == nil {
			<-ticker.C
			Heartbeat(ctx, "hb")
		}
	}()

	time.Sleep(150 * time.Millisecond)
	select {
	case <-ctx.Done():
		t.Fatalf("ctx cancelled with TotalTimeout=0: %v", context.Cause(ctx))
	default:
	}
}

func TestMonitorGoroutineExitsOnCancel(t *testing.T) {
	runtime.GC()
	time.Sleep(50 * time.Millisecond)
	baseline := runtime.NumGoroutine()

	const n = 100
	cancels := make([]context.CancelFunc, n)
	for i := 0; i < n; i++ {
		_, c := WithIdleTimeout(context.Background(), Options{
			IdleTimeout: time.Hour,

			CheckInterval: 10 * time.Millisecond,
		})
		cancels[i] = c
	}
	for _, c := range cancels {
		c()
	}
	if !eventually(t, 2*time.Second, func() bool {
		return runtime.NumGoroutine() <= baseline+10
	}) {
		t.Fatalf("goroutine leak on cancel path: baseline=%d, now=%d", baseline, runtime.NumGoroutine())
	}
}

func TestMonitorGoroutineExitsOnIdleTrigger(t *testing.T) {
	runtime.GC()
	time.Sleep(50 * time.Millisecond)
	baseline := runtime.NumGoroutine()

	const n = 100
	for i := 0; i < n; i++ {
		_, _ = WithIdleTimeout(context.Background(), Options{
			IdleTimeout: 30 * time.Millisecond,

			CheckInterval: 10 * time.Millisecond,
		})
	}
	if !eventually(t, 3*time.Second, func() bool {
		return runtime.NumGoroutine() <= baseline+10
	}) {
		t.Fatalf("goroutine leak on idle-trigger path: baseline=%d, now=%d", baseline, runtime.NumGoroutine())
	}
}

func TestHeartbeatAfterCancelNoPanic(t *testing.T) {
	ctx, cancel := WithIdleTimeout(context.Background(), Options{
		IdleTimeout:   50 * time.Millisecond,
		CheckInterval: 10 * time.Millisecond,
	})
	cancel()

	Heartbeat(ctx, "late")
	Heartbeat(ctx, "late-again")

	select {
	case <-ctx.Done():
	default:
		t.Fatal("Heartbeat after cancel must not un-cancel the context")
	}
	if err := ctx.Err(); err != context.Canceled {
		t.Errorf("ctx.Err() = %v, want context.Canceled", err)
	}
}

func TestNestedChainHeartbeatRenewsOuter(t *testing.T) {
	const idleTimeout = 200 * time.Millisecond
	outerCtx, outerCancel := WithIdleTimeout(context.Background(), Options{
		IdleTimeout:   idleTimeout,
		CheckInterval: 10 * time.Millisecond,
	})
	defer outerCancel()
	innerCtx, innerCancel := WithIdleTimeout(outerCtx, Options{
		IdleTimeout:   idleTimeout,
		CheckInterval: 10 * time.Millisecond,
	})
	defer innerCancel()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(30 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-innerCtx.Done():
				return
			case <-ticker.C:
				Heartbeat(innerCtx, "inner-hb")

			}
		}
	}()

	time.Sleep(3 * idleTimeout)
	select {
	case <-outerCtx.Done():
		t.Fatalf("outer ctx cancelled while inner heartbeating: %v", context.Cause(outerCtx))
	default:
	}
	select {
	case <-innerCtx.Done():
		t.Fatalf("inner ctx cancelled while heartbeating: %v", context.Cause(innerCtx))
	default:
	}

	close(stop)
	wg.Wait()
	if !eventually(t, 2*time.Second, func() bool { return innerCtx.Err() != nil }) {
		t.Fatal("inner ctx not cancelled after heartbeat stopped")
	}
	var innerErr *IdleTimeoutError
	if cause := context.Cause(innerCtx); !errors.As(cause, &innerErr) {
		t.Fatalf("inner cause = %v (%T), want *IdleTimeoutError", cause, cause)
	}
	if !eventually(t, 2*time.Second, func() bool { return outerCtx.Err() != nil }) {
		t.Fatal("outer ctx not cancelled after heartbeat stopped (chain renewal broken)")
	}
	var outerErr *IdleTimeoutError
	if cause := context.Cause(outerCtx); !errors.As(cause, &outerErr) {
		t.Fatalf("outer cause = %v (%T), want *IdleTimeoutError", cause, cause)
	}
}

func TestHeartbeatNoSinkNoop(t *testing.T) {
	Heartbeat(context.Background(), "no-sink")

	cctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	Heartbeat(cctx, "no-sink-with-cancel")

	if err := cctx.Err(); err != nil {
		t.Errorf("ctx with no activity sink must stay alive, got Err()=%v", err)
	}
}

func TestConcurrentHeartbeatNoRace(t *testing.T) {
	ctx, cancel := WithIdleTimeout(context.Background(), Options{
		IdleTimeout:   2 * time.Second,
		CheckInterval: 10 * time.Millisecond,
	})
	defer cancel()

	var wg sync.WaitGroup
	const workers = 8
	const perWorker = 500
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				Heartbeat(ctx, fmt.Sprintf("worker:%d:step:%d", id, j))
			}
		}(i)
	}
	wg.Wait()
	select {
	case <-ctx.Done():
		t.Fatalf("ctx cancelled unexpectedly: %v", context.Cause(ctx))
	default:
	}
}

func TestPanicOnInvalidIdleTimeout(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic on IdleTimeout <= 0")
		}
	}()
	_, _ = WithIdleTimeout(context.Background(), Options{IdleTimeout: 0})
}

func TestErrorMessages(t *testing.T) {
	e := &IdleTimeoutError{
		IdleFor:          10*time.Minute + 3*time.Second,
		Threshold:        10 * time.Minute,
		TotalElapsed:     27*time.Minute + 40*time.Second,
		LastActivityKind: "tool:start:apply_patch",
		LastActivityAgo:  10*time.Minute + 3*time.Second,
	}
	want := "no activity for 10m3s (idle threshold 10m0s); last activity: tool 'apply_patch' started 10m3s ago; total elapsed 27m40s"
	if got := e.Error(); got != want {
		t.Errorf("IdleTimeoutError.Error() =\n  %q\nwant\n  %q", got, want)
	}

	te := &TotalTimeoutError{
		Limit:            time.Hour,
		TotalElapsed:     time.Hour + time.Second,
		LastActivityKind: "llm done",
		LastActivityAgo:  12 * time.Second,
	}
	wantTe := "total limit 1h0m0s exceeded; last activity: llm done 12s ago; total elapsed 1h0m1s"
	if got := te.Error(); got != wantTe {
		t.Errorf("TotalTimeoutError.Error() =\n  %q\nwant\n  %q", got, wantTe)
	}
}
