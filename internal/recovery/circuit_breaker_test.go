package recovery

import (
	"sync"
	"testing"
	"time"
)

//

func TestCircuitBreaker_InitialStateAllows(t *testing.T) {
	cb := NewCircuitBreaker(5, 30*time.Second)
	if !cb.Allow() {
		t.Error("Allow() = false on a fresh breaker, want true")
	}
	if got := cb.State(); got != "closed" {
		t.Errorf("State() = %q, want closed", got)
	}
}

func TestCircuitBreaker_OpensExactlyAtThreshold(t *testing.T) {
	cb := NewCircuitBreaker(3, 30*time.Second)

	for i := 1; i < 3; i++ {
		cb.Failure()
		if got := cb.State(); got != "closed" {
			t.Fatalf("after %d failures State() = %q, want closed", i, got)
		}
		if !cb.Allow() {
			t.Fatalf("after %d failures Allow() = false, want true", i)
		}
	}

	cb.Failure()

	if got := cb.State(); got != "open" {
		t.Fatalf("after %d failures State() = %q, want open", 3, got)
	}
	if cb.Allow() {
		t.Error("Allow() = true while open before resetTimeout, want false")
	}
}

func TestCircuitBreaker_StaysOpenUntilResetTimeoutElapses(t *testing.T) {
	const reset = 30 * time.Second
	cb := NewCircuitBreaker(1, reset)
	cb.Failure()

	cb.SetLastFailure(time.Now().Add(-reset + time.Millisecond))
	if cb.Allow() {
		t.Error("Allow() = true just before resetTimeout, want false")
	}
	if got := cb.State(); got != "open" {
		t.Errorf("State() = %q just before resetTimeout, want open", got)
	}

	cb.SetLastFailure(time.Now().Add(-reset - time.Millisecond))
	if !cb.Allow() {
		t.Error("Allow() = false after resetTimeout, want true (trial request)")
	}
	if got := cb.State(); got != "half-open" {
		t.Errorf("State() after resetTimeout = %q, want half-open", got)
	}
}

func TestCircuitBreaker_OpenTransitionsToHalfOpenOnce(t *testing.T) {
	cb := NewCircuitBreaker(1, 10*time.Millisecond)
	cb.Failure()
	cb.SetLastFailure(time.Now().Add(-time.Second))

	if !cb.Allow() {
		t.Fatal("first Allow() after timeout = false, want true")
	}
	if got := cb.State(); got != "half-open" {
		t.Fatalf("State() = %q, want half-open", got)
	}
	if cb.Allow() {
		t.Error("second Allow() in half-open = true, want false —— 试探权已经有人拿了")
	}
	if got := cb.State(); got != "half-open" {
		t.Errorf("State() after a second Allow() = %q, want half-open（不得反复重新试探）", got)
	}
}

func TestCircuitBreaker_HalfOpenTrialSuccessCloses(t *testing.T) {
	cb := NewCircuitBreaker(3, 30*time.Second)
	cb.Failure()
	cb.Failure()
	cb.Failure()
	cb.SetLastFailure(time.Now().Add(-60 * time.Second))
	cb.Allow()

	cb.Success()
	if got := cb.State(); got != "closed" {
		t.Fatalf("State() = %q after half-open success, want closed", got)
	}
	cb.Failure()
	cb.Failure()
	if got := cb.State(); got != "closed" {
		t.Errorf("State() = %q after 2 failures on a freshly closed breaker (threshold 3), want closed", got)
	}
	cb.Failure()
	if got := cb.State(); got != "open" {
		t.Errorf("State() = %q after a full new run of failures, want open", got)
	}
}

func TestCircuitBreaker_HalfOpenTrialFailureReopens(t *testing.T) {
	cb := NewCircuitBreaker(1, 30*time.Second)
	cb.Failure()
	cb.SetLastFailure(time.Now().Add(-60 * time.Second))
	cb.Allow()
	if got := cb.State(); got != "half-open" {
		t.Fatalf("State() = %q before the trial, want half-open", got)
	}

	cb.Failure()
	if got := cb.State(); got != "open" {
		t.Fatalf("State() = %q after half-open trial failed, want open", got)
	}
	if cb.Allow() {
		t.Error("Allow() = true right after re-opening, want false")
	}
}

func TestCircuitBreaker_SuccessWhileOpenCloses(t *testing.T) {
	cb := NewCircuitBreaker(2, 30*time.Second)
	cb.Failure()
	cb.Failure()
	if got := cb.State(); got != "open" {
		t.Fatalf("State() = %q, want open", got)
	}

	cb.Success()
	if got := cb.State(); got != "closed" {
		t.Errorf("State() = %q after Success() while open, want closed", got)
	}
	if !cb.Allow() {
		t.Error("Allow() = false after recovery, want true")
	}
}

func TestCircuitBreaker_SuccessClearsConsecutiveCount(t *testing.T) {
	cb := NewCircuitBreaker(3, 30*time.Second)
	cb.Failure()
	cb.Failure()
	cb.Success()

	cb.Failure()
	cb.Failure()
	if got := cb.State(); got != "closed" {
		t.Errorf("State() = %q after 2 failures following a success, want closed", got)
	}
	cb.Failure()
	if got := cb.State(); got != "open" {
		t.Errorf("State() = %q after 3 fresh failures, want open", got)
	}
}

func TestCircuitBreaker_ResetClearsStateAndFailures(t *testing.T) {
	cb := NewCircuitBreaker(3, 30*time.Second)
	cb.Failure()
	cb.Failure()
	cb.Failure()
	if got := cb.State(); got != "open" {
		t.Fatalf("State() = %q before Reset(), want open", got)
	}

	cb.Reset()
	if got := cb.State(); got != "closed" {
		t.Fatalf("State() = %q after Reset(), want closed", got)
	}
	if !cb.Allow() {
		t.Error("Allow() = false after Reset(), want true")
	}
	cb.Failure()
	if got := cb.State(); got != "closed" {
		t.Errorf("State() = %q after Reset() + 1 failure with threshold 3, want closed", got)
	}
}

func TestCircuitBreaker_HalfOpenAdmitsExactlyOneProbe(t *testing.T) {
	cb := NewCircuitBreaker(1, 30*time.Second)
	cb.Failure()
	cb.SetLastFailure(time.Now().Add(-60 * time.Second))

	if !cb.Allow() {
		t.Fatal("第一个调用者该拿到试探权")
	}
	for i := 1; i < 8; i++ {
		if cb.Allow() {
			t.Fatalf("第 %d 个调用者也通过了 half-open 闸门 —— 惊群回来了", i+1)
		}
	}
	if got := cb.State(); got != "half-open" {
		t.Errorf("State() = %q, want half-open", got)
	}

	cb.Success()
	if !cb.Allow() {
		t.Error("试探成功后仍拒绝，want Allow() = true")
	}
	if got := cb.State(); got != "closed" {
		t.Errorf("State() = %q, want closed", got)
	}
}

func TestCircuitBreaker_HalfOpenTrialFailureReopensAndRejects(t *testing.T) {
	cb := NewCircuitBreaker(1, 30*time.Second)
	cb.Failure()
	cb.SetLastFailure(time.Now().Add(-60 * time.Second))

	if !cb.Allow() {
		t.Fatal("第一个调用者该拿到试探权")
	}
	cb.Failure()
	if got := cb.State(); got != "open" {
		t.Errorf("State() = %q, want open", got)
	}
	if cb.Allow() {
		t.Error("刚重开的熔断又放行了")
	}
}

func TestCircuitBreaker_StuckProbeExpires(t *testing.T) {
	cb := NewCircuitBreaker(1, 20*time.Millisecond)
	cb.Failure()
	cb.SetLastFailure(time.Now().Add(-time.Hour))

	if !cb.Allow() {
		t.Fatal("第一个调用者该拿到试探权")
	}
	if cb.Allow() {
		t.Fatal("探针还在飞时第二个调用者不该通过")
	}
	time.Sleep(40 * time.Millisecond)
	if !cb.Allow() {
		t.Error("探针超时未回报后仍拒绝所有调用 —— 熔断锁死，恢复的机会没了")
	}
	if got := cb.State(); got != "half-open" {
		t.Errorf("State() = %q, want half-open", got)
	}
}

func TestCircuitBreaker_ConcurrentCallsKeepStateCoherent(t *testing.T) {
	cb := NewCircuitBreaker(4, time.Hour)

	const workers = 16
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				switch (i + j) % 3 {
				case 0:
					cb.Failure()
				case 1:
					cb.Success()
				case 2:
					cb.Allow()
				}
				_ = cb.State()
			}
		}(i)
	}
	wg.Wait()

	switch got := cb.State(); got {
	case "closed", "open", "half-open":
	default:
		t.Errorf("State() = %q after concurrent churn, want one of closed/open/half-open", got)
	}
	if got := cb.State(); got == "half-open" {
		t.Errorf("State() = half-open with resetTimeout=1h, unreachable: nothing waited an hour")
	}
}
