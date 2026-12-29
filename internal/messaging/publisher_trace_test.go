package messaging

// publisher_trace_test.go — 设计文档 §7 #8 的闸门：Event.TraceID 不再是一个死字段。
//
// 坐标统一在 publish 这一个落点盖章（与 delegation_id 同处），所以这里钉三件事：
//   ① SetTraceID 之后，任何 Publish 口发出去的事件都带同一个 trace_id；
//   ② ForDelegation 出来的视图（子 Agent 循环用的那份）继承同一个 core 的 trace
//      —— trace 是 task 级、不是委派级；
//   ③ 没绑过（遥测 off）时 TraceID 保持零值，事件与改动前逐字节一致。

import (
	"context"
	"sync"
	"testing"
)

// traceCaptureConsumer 记下收到的每一条事件（Types 为 nil 时订阅全部）。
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
	// 两个发布口必须一致（PublishWithMetadata 也是同一个落点）。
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

// trace 是 task 级的：ForDelegation 视图共享同一个 core，所以绑定要"穿透"到所有视图。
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

// 遥测 off（TraceID 返回空串）时一切照旧：不盖章、不擦掉已绑的值。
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

	// 空值不覆盖已有值：先绑一次，再传空串，事件仍带着原 trace。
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
