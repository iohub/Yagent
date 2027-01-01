package tools

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"yagent/internal/messaging"
	"yagent/internal/protocol"
)

// ---------------------------------------------------------------------------
// ---------------------------------------------------------------------------

func TestUserConfirmManager_PublisherNotSet(t *testing.T) {
	m := NewUserConfirmManager()
	ctx := context.Background()

	_, err := m.RequestConfirmation(ctx, "test question", "allow,deny")
	if err == nil {
		t.Fatal("expected error when publisher is not set")
	}
	if !strings.Contains(err.Error(), "publisher not set") {
		t.Errorf("expected 'publisher not set' error, got: %v", err)
	}

	_, err = m.RequestUserHelp(ctx, &protocol.UserHelpNeededData{Question: "test"})
	if err == nil {
		t.Fatal("expected error when publisher is not set for RequestUserHelp")
	}
	if !strings.Contains(err.Error(), "publisher not set") {
		t.Errorf("expected 'publisher not set' error, got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// ---------------------------------------------------------------------------

func createMockPublisher(t *testing.T) *messaging.MessagePublisher {
	t.Helper()
	dispatcher := messaging.NewMessageDispatcher(1)
	return messaging.NewMessagePublisher(dispatcher)
}

// ---------------------------------------------------------------------------
// ---------------------------------------------------------------------------

func TestUserConfirmManager_ContextCancelled(t *testing.T) {
	publisher := createMockPublisher(t)
	m := NewUserConfirmManager()
	m.SetPublisher(publisher)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := m.RequestConfirmation(ctx, "test question", "allow,deny")
	if err == nil {
		t.Fatal("expected error when context is cancelled")
	}
	if !strings.Contains(err.Error(), "cancelled") && !strings.Contains(err.Error(), "canceled") {
		t.Errorf("expected 'cancelled' error, got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// ---------------------------------------------------------------------------

func TestUserConfirmManager_RequestUserHelp_ContextCancelled(t *testing.T) {
	publisher := createMockPublisher(t)
	m := NewUserConfirmManager()
	m.SetPublisher(publisher)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := m.RequestUserHelp(ctx, &protocol.UserHelpNeededData{
		Question:        "test question",
		InteractionType: protocol.InteractionConfirm,
	})
	if err == nil {
		t.Fatal("expected error when context is cancelled")
	}
	if !strings.Contains(err.Error(), "cancelled") && !strings.Contains(err.Error(), "canceled") {
		t.Errorf("expected 'cancelled' error, got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// ---------------------------------------------------------------------------

func TestUserConfirmManager_ContextTimeout(t *testing.T) {
	publisher := createMockPublisher(t)
	m := NewUserConfirmManager()
	m.SetPublisher(publisher)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := m.RequestConfirmation(ctx, "test question", "allow,deny")
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected error when context times out")
	}

	if elapsed > 1*time.Second {
		t.Errorf("context timeout test took too long: %v", elapsed)
	}

	if !strings.Contains(err.Error(), "cancelled") &&
		!strings.Contains(err.Error(), "canceled") &&
		!strings.Contains(err.Error(), "timeout") &&
		!strings.Contains(err.Error(), "context deadline exceeded") {
		t.Errorf("expected timeout/cancel error, got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// ---------------------------------------------------------------------------

func TestUserConfirmManager_RequestUserHelp_ContextTimeout(t *testing.T) {
	publisher := createMockPublisher(t)
	m := NewUserConfirmManager()
	m.SetPublisher(publisher)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := m.RequestUserHelp(ctx, &protocol.UserHelpNeededData{
		Question:        "test question",
		InteractionType: protocol.InteractionConfirm,
	})
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected error when context times out")
	}

	if elapsed > 1*time.Second {
		t.Errorf("context timeout test took too long: %v", elapsed)
	}

	if !strings.Contains(err.Error(), "cancelled") &&
		!strings.Contains(err.Error(), "canceled") &&
		!strings.Contains(err.Error(), "timeout") &&
		!strings.Contains(err.Error(), "context deadline exceeded") {
		t.Errorf("expected timeout/cancel error, got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// ---------------------------------------------------------------------------

func TestUserConfirmManager_ConsumeDeliversResponse(t *testing.T) {
	m := NewUserConfirmManager()

	err := m.Consume(&messaging.MessageEvent{
		Type: "some_other_event",
		Content: map[string]interface{}{
			"response": "should not be delivered",
		},
	})
	if err != nil {
		t.Errorf("unexpected error for unrelated event: %v", err)
	}

	err = m.Consume(&messaging.MessageEvent{
		Type: "user_help_response",
		Content: map[string]interface{}{
			"response":   "",
			"request_id": "any-id",
		},
	})
	if err != nil {
		t.Errorf("unexpected error for empty response: %v", err)
	}
}

// ---------------------------------------------------------------------------
// ---------------------------------------------------------------------------

func TestUserConfirmManager_ConcurrentRequests(t *testing.T) {
	publisher := createMockPublisher(t)
	m := NewUserConfirmManager()
	m.SetPublisher(publisher)

	const n = 5
	ctx := context.Background()
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()

	var wg sync.WaitGroup
	results := make([]string, n)
	errs := make([]error, n)
	mu := sync.Mutex{}

	for i := 0; i < n; i++ {
		wg.Add(1)
		idx := i
		go func() {
			defer wg.Done()
			r, e := m.RequestConfirmation(ctx, fmt.Sprintf("Question %d", idx), "yes,no")
			mu.Lock()
			results[idx] = r
			errs[idx] = e
			mu.Unlock()
		}()
	}

	wg.Wait()

	for i := 0; i < n; i++ {
		if errs[i] == nil {
			t.Errorf("request %d: expected error, got nil", i)
		}
	}
}

// ---------------------------------------------------------------------------
// ---------------------------------------------------------------------------

func TestUserConfirmManager_Consume_NoResponse(t *testing.T) {
	m := NewUserConfirmManager()

	err := m.Consume(&messaging.MessageEvent{
		Type:    "user_help_response",
		Content: map[string]interface{}{},
	})
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}

	err = m.Consume(&messaging.MessageEvent{
		Type: "user_help_response",
		Content: map[string]interface{}{
			"response": "",
		},
	})
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}

	err = m.Consume(&messaging.MessageEvent{
		Type:    "user_help_response",
		Content: "not a map",
	})
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

// ---------------------------------------------------------------------------
// ---------------------------------------------------------------------------

func TestUserConfirmManager_Consume_ExtractsRequestID(t *testing.T) {
	m := NewUserConfirmManager()

	err := m.Consume(&messaging.MessageEvent{
		Type: "user_help_response",
		Content: map[string]interface{}{
			"response": "approved",
		},
		Metadata: map[string]interface{}{
			"request_id": "test-request-123",
		},
	})
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}

	err = m.Consume(&messaging.MessageEvent{
		Type: "user_help_response",
		Content: map[string]interface{}{
			"response":   "denied",
			"request_id": "test-request-456",
		},
	})
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

// ---------------------------------------------------------------------------
// ---------------------------------------------------------------------------

func TestUserConfirmManager_RequestUserHelp_AutoRequestID(t *testing.T) {
	publisher := createMockPublisher(t)
	m := NewUserConfirmManager()
	m.SetPublisher(publisher)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	data := &protocol.UserHelpNeededData{
		Question:        "Test",
		InteractionType: protocol.InteractionConfirm,
		RequestID:       "",
	}

	_, err := m.RequestUserHelp(ctx, data)
	if err == nil {
		t.Fatal("expected error due to context timeout")
	}

	if data.RequestID == "" {
		t.Error("expected RequestID to be auto-assigned")
	}
}
