package messaging

import (
	"context"
	"sync"
	"testing"
	"time"
)

type recConsumer struct {
	id    string
	types []EventType
	mu    sync.Mutex
	got   []*Event
}

func (r *recConsumer) ID() string { return r.id }

func (r *recConsumer) Types() []EventType { return r.types }

func (r *recConsumer) Consume(_ context.Context, e *Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, e)
	return nil
}

func (r *recConsumer) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.got)
}

func (r *recConsumer) snapshot() []*Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := make([]*Event, len(r.got))
	copy(cp, r.got)
	return cp
}

type gateConsumer struct {
	id   string
	gate chan struct{}
	mu   sync.Mutex
	got  []*Event
}

func (g *gateConsumer) ID() string { return g.id }

func (g *gateConsumer) Types() []EventType { return nil }

func (g *gateConsumer) Consume(_ context.Context, e *Event) error {
	<-g.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	g.got = append(g.got, e)
	return nil
}

func (g *gateConsumer) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.got)
}

func newEvt(t EventType, content any) *Event {
	return &Event{Type: t, Content: content, Timestamp: time.Now()}
}

func waitFor(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for: %s", desc)
}

func TestDispatcherFilterRouting(t *testing.T) {
	d := NewMessageDispatcher(64)
	defer d.Shutdown()

	a := &recConsumer{id: "A", types: []EventType{EventType("tool_call")}}
	b := &recConsumer{id: "B"}
	d.Subscribe(a)
	d.Subscribe(b)

	_ = d.Publish(newEvt(EventType("tool_call"), "tc-1"))
	_ = d.Publish(newEvt(EventType("info"), "in-1"))

	waitFor(t, "A to receive 1 event", func() bool { return a.count() == 1 })
	waitFor(t, "B to receive 2 events", func() bool { return b.count() == 2 })

	if ae := a.snapshot()[0]; ae.Type != EventType("tool_call") {
		t.Fatalf("consumer A: want only tool_call, got %s", ae.Type)
	}
}

func TestDispatcherPerConsumerOrder(t *testing.T) {
	d := NewMessageDispatcher(128)
	defer d.Shutdown()

	c := &recConsumer{id: "all"}
	d.Subscribe(c)

	for i := 0; i < 50; i++ {
		_ = d.Publish(newEvt(EventType("task_progress"), i))
	}

	waitFor(t, "consumer to receive 50 events", func() bool { return c.count() == 50 })

	for i, e := range c.snapshot() {
		if v, ok := e.Content.(int); !ok || v != i {
			t.Fatalf("order broken at index %d: got content %#v", i, e.Content)
		}
	}
}

func TestDispatcherOverflowDropsWithoutBlocking(t *testing.T) {
	d := NewMessageDispatcher(1)

	c := &gateConsumer{id: "blocked", gate: make(chan struct{})}
	d.Subscribe(c)

	start := time.Now()
	for i := 0; i < 1000; i++ {
		_ = d.Publish(newEvt(EventType("info"), i))
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("publishing 1000 events must not block, took %v", elapsed)
	}

	close(c.gate)
	waitFor(t, "blocked consumer to start delivering", func() bool { return c.count() > 0 })
	d.Shutdown()

	got := c.count()
	if got >= 1000 {
		t.Fatalf("delivered %d of 1000 with a queue of 1 — 丢弃路径没有被覆盖", got)
	}
	if got == 0 {
		t.Fatal("delivered nothing; the already-queued events must still arrive")
	}
}

func TestDispatcherCriticalBypassFIFO(t *testing.T) {
	d := NewMessageDispatcher(1)
	defer d.Shutdown()

	c := &recConsumer{id: "crit"}
	d.Subscribe(c)

	for i := 0; i < 500; i++ {
		_ = d.Publish(newEvt(EventType("user_help_response"), i))
	}

	deadline := time.After(5 * time.Second)
	for c.count() < 500 {
		select {
		case <-deadline:
			t.Fatalf("timeout: got %d/500 critical events", c.count())
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}

	got := c.snapshot()
	if len(got) != 500 {
		t.Fatalf("want exactly 500 critical events, got %d", len(got))
	}
	for i, e := range got {
		if v, ok := e.Content.(int); !ok || v != i {
			t.Fatalf("critical order broken at index %d: got %#v", i, e.Content)
		}
	}
}

func TestDispatcherShutdownIdempotentDrain(t *testing.T) {
	d := NewMessageDispatcher(64)
	c := &recConsumer{id: "drain"}
	d.Subscribe(c)

	for i := 0; i < 10; i++ {
		_ = d.Publish(newEvt(EventType("info"), i))
	}

	d.Shutdown()

	d.Shutdown()

	if got := c.count(); got != 10 {
		t.Fatalf("after drain: want all 10 events delivered, got %d", got)
	}

	_ = d.Publish(newEvt(EventType("info"), "after-shutdown"))
	if got := c.count(); got != 10 {
		t.Fatalf("publish after shutdown must be dropped, got %d events", got)
	}
}
