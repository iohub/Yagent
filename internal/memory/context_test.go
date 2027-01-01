package memory

import (
	"context"
	"testing"
)

func TestWithConversationMemory_NilMem_ReturnsOriginalCtx(t *testing.T) {
	ctx := context.Background()

	got := WithConversationMemory(ctx, nil)
	if got != ctx {
		t.Fatal("expected the original ctx unchanged when mem is nil, got a new context")
	}

	if _, ok := GetConversationMemory(got); ok {
		t.Fatal("expected ok=false when no memory was injected")
	}
	if mem, _ := GetConversationMemory(got); mem != nil {
		t.Fatalf("expected nil memory, got %+v", mem)
	}
}

func TestWithConversationMemory_NoInterferenceWithRolloutWriter(t *testing.T) {
	ctx := context.Background()
	mem := NewConversationMemory(100)
	rw := &RolloutWriter{enabled: true}

	combined := WithConversationMemory(WithRolloutWriter(ctx, rw), mem)

	gotMem, ok := GetConversationMemory(combined)
	if !ok || gotMem != mem {
		t.Fatalf("expected the injected ConversationMemory, got ok=%v mem=%+v", ok, gotMem)
	}
	gotRW := GetRolloutWriter(combined)
	if gotRW != rw {
		t.Fatalf("expected the injected RolloutWriter, got %+v", gotRW)
	}

	memOnly := WithConversationMemory(ctx, mem)
	if _, ok := GetConversationMemory(memOnly); !ok {
		t.Fatal("expected ok=true for injected memory")
	}
	if GetRolloutWriter(memOnly) != nil {
		t.Fatal("expected nil RolloutWriter when only memory was injected")
	}

	rwOnly := WithRolloutWriter(ctx, rw)
	if _, ok := GetConversationMemory(rwOnly); ok {
		t.Fatal("expected ok=false when only a RolloutWriter was injected")
	}
	if GetRolloutWriter(rwOnly) != rw {
		t.Fatal("expected the injected RolloutWriter")
	}
}
