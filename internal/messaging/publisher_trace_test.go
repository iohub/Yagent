package messaging

//

import (
	"context"
	"sync"
	"testing"
)

type traceCaptureConsumer struct {
	mu  sync.Mutex
	got []*Event
}

func (c *traceCaptureConsumer) ID() string         { return "trace-capture" }
func (c *traceCaptureConsumer) Types() []EventType { return nil }
func (c *traceCaptureConsumer) Consume(_ context.Context, e *Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, e)
	return nil
}

func (c *traceCaptureConsumer) snapshot() []*Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*Event(nil), c.got...)
}

func TestPublisher_SetTraceIDStampsEveryEvent(t *testing.T) {
	d := NewMessageDispatcher(64)
	defer d.Shutdown()
	c := &traceCaptureConsumer{}
	d.Subscribe(c)

	p := NewMessagePublisher(d)
	p.SetTraceID("trace-abc123")
	if err := p.Publish("info", "hi", "director"); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if err := p.PublishWithMetadata("tool_call_result", "ok", "director", map[string]interface{}{"step": 1}); err != nil {
		t.Fatalf("PublishWithMetadata: %v", err)
	}

	waitFor(t, "两条事件都被投递", func() bool { return len(c.snapshot()) == 2 })
	for i, e := range c.snapshot() {
		if e.TraceID != "trace-abc123" {
			t.Errorf("事件[%d] (%s) TraceID = %q, want trace-abc123", i, e.Type, e.TraceID)
		}
	}
}

func TestPublisher_DelegationViewInheritsTraceID(t *testing.T) {
	d := NewMessageDispatcher(64)
	defer d.Shutdown()
	c := &traceCaptureConsumer{}
	d.Subscribe(c)

	p := NewMessagePublisher(d)
	view := p.ForDelegation("deleg-1")
	p.SetTraceID("trace-shared")

	if err := view.Publish("info", "from child", "coding"); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	waitFor(t, "委派视图的事件被投递", func() bool { return len(c.snapshot()) == 1 })
	ev := c.snapshot()[0]
	if ev.TraceID != "trace-shared" {
		t.Errorf("委派视图 TraceID = %q, want trace-shared", ev.TraceID)
	}
	if ev.DelegationID != "deleg-1" {
		t.Errorf("DelegationID = %q, want deleg-1（委派坐标不能因为 trace 改动而丢）", ev.DelegationID)
	}
}

func TestPublisher_UnboundTraceIDStaysEmpty(t *testing.T) {
	d := NewMessageDispatcher(64)
	defer d.Shutdown()
	c := &traceCaptureConsumer{}
	d.Subscribe(c)

	p := NewMessagePublisher(d)
	if err := p.Publish("info", "no trace", "director"); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	waitFor(t, "事件被投递", func() bool { return len(c.snapshot()) == 1 })
	if got := c.snapshot()[0].TraceID; got != "" {
		t.Errorf("未绑定时 TraceID = %q, want 空串", got)
	}

	p.SetTraceID("trace-keep")
	p.SetTraceID("")
	if err := p.Publish("info", "still traced", "director"); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	waitFor(t, "第二条事件被投递", func() bool { return len(c.snapshot()) == 2 })
	if got := c.snapshot()[1].TraceID; got != "trace-keep" {
		t.Errorf("空串把已绑的 trace 擦了：%q", got)
	}
}
