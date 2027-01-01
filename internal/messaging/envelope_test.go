package messaging

import (
	"context"
	"sync"
	"testing"
	"time"
)

type collectConsumer struct {
	id    string
	mu    sync.Mutex
	got   []*Event
	block chan struct{}
}

func (c *collectConsumer) Consume(_ context.Context, e *Event) error {
	if c.block != nil {
		<-c.block
	}
	c.mu.Lock()
	c.got = append(c.got, e)
	c.mu.Unlock()
	return nil
}
func (c *collectConsumer) Types() []EventType { return nil }
func (c *collectConsumer) ID() string         { return c.id }

func (c *collectConsumer) snapshot() []*Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*Event(nil), c.got...)
}

func TestDispatcherStampsMonotonicSeq(t *testing.T) {
	d := NewDispatcher(DefaultDispatcherOptions())
	consumer := &collectConsumer{id: "collector"}
	d.Subscribe(consumer)

	const n = 200
	for i := 0; i < n; i++ {
		if err := d.Publish(&Event{Type: EventType("ai_chunk"), Source: "coding"}); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}
	if err := waitForLen(t, consumer, n); err != nil {
		t.Fatalf("%v", err)
	}
	d.Shutdown()

	got := consumer.snapshot()
	for i, e := range got {
		if e.Seq != int64(i+1) {
			t.Fatalf("第 %d 条事件的 Seq = %d, want %d —— 序号不连续就无法判断少了哪条", i, e.Seq, i+1)
		}
	}
}

func TestForDelegationSharesDispatcherWithParent(t *testing.T) {
	first := NewDispatcher(DefaultDispatcherOptions())
	second := NewDispatcher(DefaultDispatcherOptions())

	pub := NewMessagePublisher(first)
	bound := pub.ForDelegation("call_7")

	colA := &collectConsumer{id: "a"}
	first.Subscribe(colA)
	colB := &collectConsumer{id: "b"}
	second.Subscribe(colB)

	if err := bound.Publish("ai_chunk", "x", "coding"); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if err := waitForLen(t, colA, 1); err != nil {
		t.Fatalf("绑定视图没发到当前 dispatcher: %v", err)
	}
	if e := colA.snapshot()[0]; e.DelegationID != "call_7" {
		t.Errorf("DelegationID = %q, want call_7", e.DelegationID)
	}

	pub.SetDispatcher(second)
	if err := bound.PublishWithMetadata("ai_response", "y", "coding", map[string]interface{}{"k": 1}); err != nil {
		t.Fatalf("publish after swap: %v", err)
	}
	if err := waitForLen(t, colB, 1); err != nil {
		t.Fatalf("换 dispatcher 后绑定视图仍发往旧的（事件会静默消失）: %v", err)
	}
	if e := colB.snapshot()[0]; e.DelegationID != "call_7" {
		t.Errorf("换手后 DelegationID 丢了：%q, want call_7", e.DelegationID)
	}
	if e := colB.snapshot()[0]; e.Seq != 1 {
		t.Errorf("新 dispatcher 的 Seq = %d, want 1", e.Seq)
	}

	first.Shutdown()
	second.Shutdown()
}

func TestForDelegationEmptyIsIdentity(t *testing.T) {
	pub := NewMessagePublisher(NewDispatcher(DefaultDispatcherOptions()))
	if pub.ForDelegation("") != pub {
		t.Error("空坐标不该产生新视图")
	}
}

func TestDroppedCountsOverflow(t *testing.T) {
	d := NewDispatcher(DispatcherOptions{BufferSize: 1, MaxRetries: 3})
	blocked := &collectConsumer{id: "slow", block: make(chan struct{})}
	d.Subscribe(blocked)

	for i := 0; i < 20; i++ {
		_ = d.Publish(&Event{Type: EventType("ai_chunk"), Source: "coding"})
	}
	time.Sleep(50 * time.Millisecond)

	if got := d.Dropped(); got == 0 {
		t.Error("Dropped() = 0, want >0 —— 队列只有 1 格，20 条不可能全收下")
	}
	close(blocked.block)
	d.Shutdown()

	if got := d.Dropped(); got <= 0 {
		t.Errorf("Shutdown 之后 Dropped() = %d", got)
	}
}

func waitForLen(t *testing.T, c *collectConsumer, want int) error {
	t.Helper()
	for i := 0; i < 400; i++ {
		if len(c.snapshot()) >= want {
			return nil
		}
		time.Sleep(5 * time.Millisecond)
	}
	return context.DeadlineExceeded
}
