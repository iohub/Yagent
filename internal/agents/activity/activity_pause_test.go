package activity

//

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestIdleTimeoutFrozenWhilePaused(t *testing.T) {
	const idleTimeout = 50 * time.Millisecond
	ctx, cancel := WithIdleTimeout(context.Background(), Options{
		IdleTimeout:   idleTimeout,
		CheckInterval: 5 * time.Millisecond,
	})
	defer cancel()

	Pause(ctx)
	time.Sleep(3 * idleTimeout)
	if ctx.Err() != nil {
		t.Fatalf("paused run was killed by idle timeout: cause = %v", context.Cause(ctx))
	}

	Resume(ctx)
	time.Sleep(idleTimeout / 2)
	if ctx.Err() != nil {
		t.Fatalf("idle clock kept the paused span: cause = %v", context.Cause(ctx))
	}

	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("resumed run never timed out (freeze never released)")
	}
	var idleErr *IdleTimeoutError
	cause := context.Cause(ctx)
	if !errors.As(cause, &idleErr) {
		t.Fatalf("cause = %v (%T), want *IdleTimeoutError", cause, cause)
	}
	if idleErr.IdleFor > 2*idleTimeout {
		t.Errorf("IdleFor = %v, want <= %v (paused span leaked into the report)",
			idleErr.IdleFor, 2*idleTimeout)
	}
}

func TestTotalTimeoutExcludesPaused(t *testing.T) {
	const totalTimeout = 60 * time.Millisecond
	ctx, cancel := WithIdleTimeout(context.Background(), Options{
		IdleTimeout: 5 * time.Second,

		TotalTimeout:  totalTimeout,
		CheckInterval: 5 * time.Millisecond,
	})
	defer cancel()

	stopHB := make(chan struct{})
	defer close(stopHB)
	go func() {
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopHB:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				Heartbeat(ctx, "hb")
			}
		}
	}()

	Pause(ctx)
	time.Sleep(8 * totalTimeout)
	if ctx.Err() != nil {
		t.Fatalf("paused run was killed by total timeout: cause = %v", context.Cause(ctx))
	}

	Resume(ctx)
	time.Sleep(totalTimeout / 2)
	if ctx.Err() != nil {
		t.Fatalf("total clock kept the paused span: cause = %v", context.Cause(ctx))
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("resumed run never hit the total limit")
	}
	var totalErr *TotalTimeoutError
	cause := context.Cause(ctx)
	if !errors.As(cause, &totalErr) {
		t.Fatalf("cause = %v (%T), want *TotalTimeoutError", cause, cause)
	}
	if totalErr.TotalElapsed > 4*totalTimeout {
		t.Errorf("TotalElapsed = %v, want <= %v (paused span leaked into the report)",
			totalErr.TotalElapsed, 4*totalTimeout)
	}
}

func TestPauseFreezesWholeNestedChain(t *testing.T) {
	const idleTimeout = 60 * time.Millisecond
	outerCtx, outerCancel := WithIdleTimeout(context.Background(), Options{
		IdleTimeout:   idleTimeout,
		CheckInterval: 5 * time.Millisecond,
	})
	defer outerCancel()
	innerCtx, innerCancel := WithIdleTimeout(outerCtx, Options{
		IdleTimeout:   idleTimeout,
		CheckInterval: 5 * time.Millisecond,
	})
	defer innerCancel()

	Pause(innerCtx)
	time.Sleep(3 * idleTimeout)
	if outerCtx.Err() != nil {
		t.Fatalf("outer ctx cancelled while inner paused: cause = %v", context.Cause(outerCtx))
	}
	if innerCtx.Err() != nil {
		t.Fatalf("inner ctx cancelled while paused: cause = %v", context.Cause(innerCtx))
	}

	Resume(innerCtx)
	if !eventually(t, 2*time.Second, func() bool { return innerCtx.Err() != nil }) {
		t.Fatal("inner ctx never timed out after resume (freeze leaked)")
	}
	if !eventually(t, 2*time.Second, func() bool { return outerCtx.Err() != nil }) {
		t.Fatal("outer ctx never timed out after resume (chain freeze broken)")
	}
	for name, ctx := range map[string]context.Context{"inner": innerCtx, "outer": outerCtx} {
		var idleErr *IdleTimeoutError
		if cause := context.Cause(ctx); !errors.As(cause, &idleErr) {
			t.Errorf("%s cause = %v (%T), want *IdleTimeoutError", name, cause, cause)
		}
	}
}

func TestResumeWithoutPauseDoesNotRenewIdle(t *testing.T) {
	const idleTimeout = 50 * time.Millisecond
	ctx, cancel := WithIdleTimeout(context.Background(), Options{
		IdleTimeout:   idleTimeout,
		CheckInterval: 5 * time.Millisecond,
	})
	defer cancel()

	Resume(ctx)
	Resume(ctx)

	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("idle timeout never fired although nothing ever paused")
	}
}

func TestPauseNoSinkNoop(t *testing.T) {
	cctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	Pause(cctx)
	Resume(cctx)
	Pause(context.Background())
	Resume(context.Background())
	if err := cctx.Err(); err != nil {
		t.Errorf("ctx with no activity sink must stay alive, got Err()=%v", err)
	}
}
