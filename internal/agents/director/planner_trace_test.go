package director

//

import (
	"context"
	"sync"
	"testing"
	"time"

	"yagent/internal/memory"
	"yagent/internal/messaging"
	"yagent/internal/telemetry"
)

type traceEventSink struct {
	mu   sync.Mutex
	seen []*messaging.Event
}

func (c *traceEventSink) ID() string                   { return "planner-trace-sink" }
func (c *traceEventSink) Types() []messaging.EventType { return nil }
func (c *traceEventSink) Consume(_ context.Context, e *messaging.Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = append(c.seen, e)
	return nil
}

func (c *traceEventSink) snapshot() []*messaging.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*messaging.Event(nil), c.seen...)
}

func TestPlannerRunStampsTaskTraceIDOnPublisher(t *testing.T) {
	if err := telemetry.Init(telemetry.Config{Mode: "local", Dir: t.TempDir()}); err != nil {
		t.Fatalf("telemetry.Init: %v", err)
	}
	defer func() { _ = telemetry.Shutdown(context.Background()) }()

	d := messaging.NewMessageDispatcher(64)
	defer d.Shutdown()
	sink := &traceEventSink{}
	d.Subscribe(sink)
	pub := messaging.NewMessagePublisher(d)

	eng := &fakePlannerLLM{steps: []fakeLLMStep{
		{resp: toolCallResp("call-exit", "agent_exit", `{"reason":"done"}`)},
	}}
	p := newTestPlanner(5, newState(false), eng, &fakePlannerTools{}, pub, nil)

	if _, err := p.Run(context.Background(), PlanInput{
		Input: "TRACE_TASK",
		Mem:   memory.NewConversationMemory(300),
	}); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && len(sink.snapshot()) == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	events := sink.snapshot()
	if len(events) == 0 {
		t.Fatal("主循环一条事件都没发出来")
	}

	traced := map[string]int{}
	unstamped := 0
	for _, e := range events {
		if e.TraceID == "" {
			unstamped++
			continue
		}
		traced[e.TraceID]++
	}
	if unstamped > 0 {
		t.Errorf("有 %d/%d 条事件没带 trace_id（publish 落点应统一盖章）", unstamped, len(events))
	}
	if len(traced) != 1 {
		t.Fatalf("事件覆盖了 %d 条 trace（want 1）：%v", len(traced), traced)
	}
	for id := range traced {
		if len(id) != 32 {
			t.Errorf("trace_id = %q（want 32 位 hex，来自 telemetry 的 span）", id)
		}
	}
}
