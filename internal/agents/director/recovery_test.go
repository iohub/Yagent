package director

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRecoveryHandler_IsOpenQueryIsTheTrialRequest(t *testing.T) {
	rh := NewRecoveryHandler(RecoveryConfig{
		MaxRetries:                 3,
		CircuitBreakerThreshold:    2,
		CircuitBreakerResetTimeout: 20 * time.Millisecond,
	})

	rh.RecordLLMFailure()
	rh.RecordLLMFailure()
	if !rh.IsCircuitBreakerOpen() {
		t.Fatal("IsCircuitBreakerOpen() = false right after hitting the threshold, want true")
	}

	deadline := time.Now().Add(200 * time.Millisecond)
	granted := false
	for time.Now().Before(deadline) {
		if !rh.IsCircuitBreakerOpen() {
			granted = true
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !granted {
		t.Error("IsCircuitBreakerOpen() stayed true past resetTimeout, want false (trial allowed)")
	}
	if !rh.IsCircuitBreakerOpen() {
		t.Error("第二次查询又拿到一次试探权 —— 单探针失效，惊群回来了")
	}
	rh.RecordLLMSuccess()
	if rh.IsCircuitBreakerOpen() {
		t.Error("IsCircuitBreakerOpen() = true after a successful trial, want false")
	}
}

func TestRecoveryHandler_BreakerDisabledAtThresholdZero(t *testing.T) {
	rh := NewRecoveryHandler(RecoveryConfig{MaxRetries: 3, CircuitBreakerThreshold: 0})
	if rh.breaker != nil {
		t.Error("breaker was constructed with threshold 0, want nil (disabled)")
	}

	for i := 0; i < 50; i++ {
		rh.RecordLLMFailure()
	}
	if rh.IsCircuitBreakerOpen() {
		t.Error("IsCircuitBreakerOpen() = true with threshold 0, want false (disabled)")
	}
	neg := NewRecoveryHandler(RecoveryConfig{MaxRetries: 3, CircuitBreakerThreshold: -1})
	if neg.breaker != nil {
		t.Error("breaker was constructed with a negative threshold, want nil")
	}
	for i := 0; i < 5; i++ {
		neg.RecordLLMFailure()
	}
	if neg.IsCircuitBreakerOpen() {
		t.Error("IsCircuitBreakerOpen() = true with a negative threshold, want false")
	}
	on := NewRecoveryHandler(RecoveryConfig{
		MaxRetries:                 3,
		CircuitBreakerThreshold:    1,
		CircuitBreakerResetTimeout: 30 * time.Second,
	})
	if on.breaker == nil {
		t.Fatal("breaker is nil with threshold 1, want a constructed breaker")
	}
	on.RecordLLMFailure()
	if !on.IsCircuitBreakerOpen() {
		t.Error("IsCircuitBreakerOpen() = false after reaching threshold 1, want true")
	}
}

func TestRecoveryHandler_FailureStatsNotResetBySuccess(t *testing.T) {
	rh := NewRecoveryHandler(DefaultRecoveryConfig())
	if !rh.LastLLMFailureTime().IsZero() {
		t.Error("LastLLMFailureTime() should be zero before any failure")
	}

	rh.RecordLLMFailureStats()
	rh.RecordLLMFailureStats()
	rh.RecordLLMSuccess()

	if got := rh.ConsecutiveLLMFailures(); got != 2 {
		t.Errorf("ConsecutiveLLMFailures() = %d after 2 failures + 1 success, want 2", got)
	}
	if rh.LastLLMFailureTime().IsZero() {
		t.Error("LastLLMFailureTime() = zero after RecordLLMFailureStats(), want a timestamp")
	}
}

func TestRecoveryHandler_LLMFailureTracking(t *testing.T) {
	cfg := RecoveryConfig{
		MaxRetries:                 3,
		CircuitBreakerThreshold:    3,
		CircuitBreakerResetTimeout: 30 * time.Second,
	}
	rh := NewRecoveryHandler(cfg)

	if rh.IsCircuitBreakerOpen() {
		t.Error("circuit breaker should not be open initially")
	}

	rh.RecordLLMFailure()
	rh.RecordLLMFailure()
	if rh.IsCircuitBreakerOpen() {
		t.Error("circuit breaker should not be open after 2 failures")
	}

	rh.RecordLLMFailure()
	if !rh.IsCircuitBreakerOpen() {
		t.Error("circuit breaker should be open after 3 failures")
	}

	rh.RecordLLMSuccess()
	if rh.IsCircuitBreakerOpen() {
		t.Error("circuit breaker should recover after success")
	}
}

func TestRecoveryHandler_StepFailureTracking(t *testing.T) {
	cfg := DefaultRecoveryConfig()
	cfg.MaxRetries = 2
	rh := NewRecoveryHandler(cfg)

	if rh.RecordStepFailure("step_1") {
		t.Error("first failure should not exceed max retries")
	}
	if rh.RecordStepFailure("step_1") {
		t.Error("second failure should not exceed max retries")
	}
	if !rh.RecordStepFailure("step_1") {
		t.Error("third failure should exceed max retries (2)")
	}

	// Different step should not be affected
	if rh.RecordStepFailure("step_2") {
		t.Error("first failure of step_2 should not exceed max retries")
	}

	// Record success should clear failures
	rh.RecordStepSuccess("step_1")
	if rh.RecordStepFailure("step_1") {
		t.Error("after success, first failure should not exceed max retries")
	}
}

func TestRetryWithBackoff_EventualSuccess(t *testing.T) {
	attempts := 0
	err := RetryWithBackoff(context.Background(), 1, func(attempt int) error {
		attempts++
		if attempt < 1 {
			return errors.New("transient error")
		}
		return nil
	})
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if attempts != 2 {
		t.Errorf("attempts = %d, want 2", attempts)
	}
}

func TestRetryWithBackoff_AllFail(t *testing.T) {
	attempts := 0
	err := RetryWithBackoff(context.Background(), 1, func(attempt int) error {
		attempts++
		return errors.New("persistent error")
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "persistent error") {
		t.Errorf("err = %v, want the last attempt's error", err)
	}
	if attempts != 2 { // 0, 1 = 2 attempts total (maxRetries=1)
		t.Errorf("attempts = %d, want 2", attempts)
	}
}

func TestIsLLMFailureTransient(t *testing.T) {
	tests := []struct {
		err    error
		expect bool
	}{
		{errors.New("timeout error"), true},
		{errors.New("rate limit exceeded"), true},
		{errors.New("too many requests"), true},
		{errors.New("temporarily unavailable"), true},
		{errors.New("server error"), true},
		{errors.New("connection reset by peer"), true},
		{errors.New("deadline exceeded"), true},
		{errors.New("invalid API key"), false},
		{errors.New("bad request"), false},
		{nil, false},
	}

	for _, tc := range tests {
		got := IsLLMFailureTransient(tc.err)
		if got != tc.expect {
			t.Errorf("IsLLMFailureTransient(%v) = %v, want %v", tc.err, got, tc.expect)
		}
	}
}

func TestGetFailureStats(t *testing.T) {
	rh := NewRecoveryHandler(DefaultRecoveryConfig())

	rh.RecordStepFailure("step_a")
	rh.RecordStepFailure("step_a")
	rh.RecordStepFailure("step_b")

	stats := rh.GetFailureStats()
	if stats["step_a"] != 2 {
		t.Errorf("stats[step_a] = %d, want 2", stats["step_a"])
	}
	if stats["step_b"] != 1 {
		t.Errorf("stats[step_b] = %d, want 1", stats["step_b"])
	}
}

func TestRecoveryHandler_ResetClearsBothCounters(t *testing.T) {
	cfg := DefaultRecoveryConfig()
	cfg.MaxRetries = 1
	rh := NewRecoveryHandler(cfg)

	rh.RecordStepFailure("step_a")
	if !rh.RecordStepFailure("step_a") {
		t.Fatal("step_a should have exceeded MaxRetries=1 before Reset()")
	}
	for i := 0; i < cfg.CircuitBreakerThreshold; i++ {
		rh.RecordLLMFailure()
	}
	if !rh.IsCircuitBreakerOpen() {
		t.Fatal("breaker should be open before Reset()")
	}

	rh.Reset()

	if rh.IsCircuitBreakerOpen() {
		t.Error("IsCircuitBreakerOpen() = true after Reset(), want false")
	}
	if rh.RecordStepFailure("step_a") {
		t.Error("RecordStepFailure after Reset() should start from 1, not carry over")
	}
	if got := rh.GetFailureStats()["step_a"]; got != 1 {
		t.Errorf("GetFailureStats()[step_a] = %d after Reset()+1 failure, want 1", got)
	}
}
