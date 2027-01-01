package pause

//

import (
	"context"
	"errors"
	"strings"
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
		time.Sleep(2 * time.Millisecond)
	}
	return cond()
}

func blockedCount(g *Gate) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.waiters
}

func TestWaitPassesThroughWhenNotPaused(t *testing.T) {
	g := NewGate()
	done := make(chan error, 1)
	go func() { done <- g.Wait(context.Background()) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Wait() = %v, want nil", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Wait blocked although nothing was paused")
	}
	if g.Blocked() {
		t.Error("Blocked() = true after a pass-through Wait")
	}
}

func TestNilGateIsNoop(t *testing.T) {
	var g *Gate
	if err := g.Wait(context.Background()); err != nil {
		t.Errorf("nil gate Wait() = %v, want nil", err)
	}
	g.Pause("x")

	g.Resume()
	if g.Paused() || g.Blocked() || g.Reason() != "" {
		t.Error("nil gate reports state")
	}
}

func TestFromContextRoundTrip(t *testing.T) {
	g := NewGate()
	if From(context.Background()) != nil {
		t.Error("From() on a ctx with no gate must be nil")
	}
	ctx := WithGate(context.Background(), g)
	if got := From(ctx); got != g {
		t.Errorf("From() = %p, want %p", got, g)
	}
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	if got := From(child); got != g {
		t.Errorf("From() on a derived ctx = %p, want the same gate %p", got, g)
	}
	if From(nil) != nil {
		t.Error("From(nil) must be nil, not a panic")
	}
}

func TestBlocksUntilResume(t *testing.T) {
	g := NewGate()
	g.Pause("/pause")
	if !g.Paused() {
		t.Fatal("Paused() = false right after Pause")
	}
	if g.Reason() != "/pause" {
		t.Errorf("Reason() = %q, want \"/pause\"", g.Reason())
	}

	done := make(chan error, 1)
	go func() { done <- g.Wait(context.Background()) }()
	if !eventually(t, time.Second, func() bool { return blockedCount(g) == 1 }) {
		t.Fatalf("waiter never registered: Blocked()=%v waiters=%d", g.Blocked(), blockedCount(g))
	}
	if !g.Blocked() {
		t.Error("Blocked() = false while a loop is parked on the gate")
	}

	select {
	case err := <-done:
		t.Fatalf("Wait() returned %v while paused", err)
	case <-time.After(50 * time.Millisecond):
	}

	g.Resume()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Wait() after Resume = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Resume never woke the parked loop")
	}
	if g.Paused() || g.Blocked() {
		t.Errorf("after Resume: Paused()=%v Blocked()=%v, want both false", g.Paused(), g.Blocked())
	}
}

func TestRepeatedPauseResumeCycles(t *testing.T) {
	g := NewGate()
	for i := 0; i < 3; i++ {
		g.Pause("cycle")
		done := make(chan error, 1)
		go func() { done <- g.Wait(context.Background()) }()
		if !eventually(t, time.Second, func() bool { return blockedCount(g) == 1 }) {
			t.Fatalf("cycle %d never parked", i)
		}
		g.Resume()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("cycle %d: Wait() = %v, want nil", i, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("cycle %d: Resume never woke the loop", i)
		}
	}
}

func TestResumeBeforeWaiterArrives(t *testing.T) {
	g := NewGate()
	g.Pause("x")
	g.Resume()

	done := make(chan error, 1)
	go func() { done <- g.Wait(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Wait() = %v, want nil", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("a Resume that landed before the waiter never took effect")
	}
}

func TestResumeWakesEveryParkedLoop(t *testing.T) {
	g := NewGate()
	g.Pause("user /pause")

	const n = 3
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		go func() { errs <- g.Wait(context.Background()) }()
	}
	if !eventually(t, time.Second, func() bool { return blockedCount(g) == n }) {
		t.Fatalf("only %d/%d loops registered on the gate", blockedCount(g), n)
	}

	g.Resume()
	for i := 0; i < n; i++ {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatalf("waiter %d: Wait() = %v, want nil", i, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("only %d of %d loops woke on Resume", i, n)
		}
	}
	if blockedCount(g) != 0 {
		t.Errorf("waiters = %d after everyone woke, want 0 (leaked count)", blockedCount(g))
	}
}

func TestAbandonedPauseKeepsCancelSemantics(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	g := NewGate()
	g.Pause("/pause")

	done := make(chan error, 1)
	go func() { done <- g.Wait(ctx) }()
	if !eventually(t, time.Second, func() bool { return blockedCount(g) == 1 }) {
		t.Fatal("loop never parked on the gate")
	}
	cancel()

	var err error
	select {
	case err = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("cancelling a parked run never returned from Wait")
	}

	var abandoned *AbandonedError
	if !errors.As(err, &abandoned) {
		t.Fatalf("Wait() = %v (%T), want *AbandonedError", err, err)
	}
	if abandoned.Reason != "/pause" {
		t.Errorf("Reason = %q, want \"/pause\"", abandoned.Reason)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("errors.Is(err, context.Canceled) = false for %q — cancel propagation would silently break", err)
	}
	if !errors.Is(err, ctx.Err()) {
		t.Errorf("errors.Is(err, ctx.Err()) = false for %q", err)
	}
	if !strings.Contains(err.Error(), "context canceled") {
		t.Errorf("Error() = %q, want it to carry the underlying cause", err.Error())
	}
	if blockedCount(g) != 0 {
		t.Errorf("waiters = %d after abandonment, want 0", blockedCount(g))
	}
}

func TestAbandonedCarriesCustomCause(t *testing.T) {
	boom := errors.New("no activity for 1m")
	ctx, cancelCause := context.WithCancelCause(context.Background())
	g := NewGate()
	g.Pause("/pause")

	done := make(chan error, 1)
	go func() { done <- g.Wait(ctx) }()
	if !eventually(t, time.Second, func() bool { return blockedCount(g) == 1 }) {
		t.Fatal("loop never parked on the gate")
	}
	cancelCause(boom)

	var err error
	select {
	case err = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("cancelling with a cause never returned from Wait")
	}
	if !errors.Is(err, boom) {
		t.Errorf("errors.Is(err, boom) = false for %q", err)
	}
	var abandoned *AbandonedError
	if !errors.As(err, &abandoned) {
		t.Fatalf("Wait() = %v (%T), want *AbandonedError", err, err)
	}
	if abandoned.Cause != boom {
		t.Errorf("Cause = %v, want the injected cause", abandoned.Cause)
	}
}

func TestPauseResumeAreIdempotent(t *testing.T) {
	g := NewGate()
	g.Pause("first")
	g.Pause("second")
	if got := g.Reason(); got != "first" {
		t.Errorf("Reason() = %q after a second Pause, want \"first\"", got)
	}

	done := make(chan error, 1)
	go func() { done <- g.Wait(context.Background()) }()
	if !eventually(t, time.Second, func() bool { return blockedCount(g) == 1 }) {
		t.Fatal("loop never parked")
	}
	g.Resume()
	g.Resume()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Wait() = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("double Resume stranded the parked loop")
	}
	if blockedCount(g) != 0 {
		t.Errorf("waiters = %d, want 0", blockedCount(g))
	}
}
