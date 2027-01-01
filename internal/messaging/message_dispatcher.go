// Package messaging - MessageDispatcher, the message dispatcher. Global conventions:
// - Concurrent read-only: the same *Event (and the derived *MessageEvent) can be dispatched to several consumers
//   at once; consumers must only read, never modify fields.
// - Ordinary events drop when full: non-blocking send, a full queue drops and counts (drop log <= 1 line/second).
// - Critical events (the user interaction loop: user_help_needed / user_help_response) are never dropped: they take
//   a separate bypass (mutex + slice FIFO, cap 4096, drop-oldest with an error log) so the publisher never blocks.
// - Ordering: FIFO within one consumer and one class (ordinary or critical); nothing across classes or consumers.
// Unlike the old implementation bufferSize is now a per-consumer queue capacity; the channel is never closed
// (a concurrent send would panic) - only stop and an atomic flag are, and the consumer goroutine drains at shutdown.
package messaging

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"yagent/internal/supervise"
	"yagent/internal/telemetry/genai"
)

const (
	// criticalBypassLimit is the per-consumer defensive cap of the critical bypass; beyond it, drop-oldest.
	criticalBypassLimit = 4096
	// dropWarnInterval is the rate limit for the ordinary-event drop warning (<= 1 line/second per consumer).
	dropWarnInterval = time.Second
)

// criticalEventTypes are the critical event types (the user interaction loop) that take the bypass and are never dropped.
var criticalEventTypes = map[EventType]struct{}{
	EventType("user_help_needed"):   {},
	EventType("user_help_response"): {},
}

func isCriticalEvent(t EventType) bool {
	_, ok := criticalEventTypes[t]
	return ok
}

// DispatcherOptions is the dispatcher configuration.
type DispatcherOptions struct {
	BufferSize int // per-consumer event queue capacity (default 1000)
	MaxRetries int // default value Publish fills into event.MaxRetries (default 3)
}

// DefaultDispatcherOptions returns the default configuration.
func DefaultDispatcherOptions() DispatcherOptions {
	return DispatcherOptions{
		BufferSize: 1000,
		MaxRetries: 3,
	}
}

// dispatcherEntry is the dispatch unit of one consumer: filter set + its own event queue + the critical bypass.
type dispatcherEntry struct {
	id string

	// One of two: the new Consumer or the legacy MessageConsumer (adapted via toMessageEvent).
	consumer Consumer
	legacy   MessageConsumer

	types map[EventType]struct{} // nil/empty = subscribe to all event types

	ch     chan *Event // ordinary event queue (capacity = bufferSize, drops when full)
	critMu sync.Mutex
	crit   []*Event      // critical event bypass (FIFO, never dropped)
	wake   chan struct{} // capacity 1, the bypass wake signal

	stop     chan struct{}
	dropped  atomic.Int64 // cumulative number of ordinary events dropped
	lastWarn atomic.Int64 // UnixNano of the last drop warning (for rate limiting)
}

func (e *dispatcherEntry) match(t EventType) bool {
	if len(e.types) == 0 { // Types() nil/empty = subscribe to all event types
		return true
	}
	_, ok := e.types[t]
	return ok
}

// push delivers an event: critical events take the bypass (append under the lock + non-blocking wake, never dropped),
// ordinary events are sent non-blocking (drop when full + atomic counter + rate-limited warn). No path blocks; re-entrant safe.
func (e *dispatcherEntry) push(event *Event) {
	if isCriticalEvent(event.Type) {
		e.critMu.Lock()
		if len(e.crit) >= criticalBypassLimit {
			oldest := e.crit[0]
			copy(e.crit, e.crit[1:])
			e.crit[len(e.crit)-1] = nil
			e.crit = e.crit[:len(e.crit)-1]
			slog.Error("MessageDispatcher: critical bypass overflow, drop-oldest",
				"consumer", e.id, "dropped_event_id", oldest.ID, "limit", criticalBypassLimit)
		}
		e.crit = append(e.crit, event)
		e.critMu.Unlock()
		select { // Non-blocking wake; signals may coalesce, drain uses the crit content as the truth
		case e.wake <- struct{}{}:
		default:
		}
		return
	}
	select {
	case e.ch <- event:
	default:
		total := e.dropped.Add(1)
		// The metric has the same source as dropped (design §8 #13): dropping when full is deliberate behaviour, and Dropped()
		// can only be asked once - only a counter that can accumulate shows the trend.
		genai.IncEventBusDropped(1)
		now := time.Now().UnixNano()
		for { // CAS rate limit: at most 1 drop warning per consumer per second
			last := e.lastWarn.Load()
			if now-last < int64(dropWarnInterval) {
				break
			}
			if e.lastWarn.CompareAndSwap(last, now) {
				slog.Warn("MessageDispatcher: consumer queue full, event dropped",
					"consumer", e.id, "event_type", string(event.Type),
					"event_seq", event.Seq, "dropped_total", total)
				break
			}
		}
	}
}

// MessageDispatcher is the core dispatcher class.
type MessageDispatcher struct {
	mu      sync.RWMutex
	entries []*dispatcherEntry

	stopped           atomic.Bool // Shutdown flag; once set, Publish drops and registration is refused
	perConsumerBuf    int         // per-consumer event queue capacity (= bufferSize)
	defaultMaxRetries int

	// seq is this dispatcher's event sequence source. A sequence makes "what was dropped" an answerable question for
	// the first time: a consumer seeing 7 -> 9 knows one is missing, instead of leaving "the UI lost a few characters".
	seq atomic.Int64

	shutdownOnce sync.Once
	// grp owns each consumer's entryLoop. It replaces the bare WaitGroup: a WaitGroup can only answer
	// "how many are left", not "which one", and the one that hangs is often a UI consumer.
	grp *supervise.Group
}

// NewMessageDispatcher creates a dispatcher with the default configuration (the backwards-compatible old interface).
// bufferSize = the per-consumer event queue capacity (different semantics from the old shared main channel).
func NewMessageDispatcher(bufferSize int) *MessageDispatcher {
	opts := DefaultDispatcherOptions()
	opts.BufferSize = bufferSize
	return NewDispatcher(opts)
}

// NewDefaultMessageDispatcher builds a dispatcher with DefaultDispatcherOptions.
//
// It exists because of an ugly fact: six call sites all hand-wrote NewMessageDispatcher(100), so "default 1000"
// never took effect - a number scattered over six places nobody could see, and after parallel delegation the
// doubled ai_chunk traffic was dropped hardest right there. Changing the capacity now has one place.
func NewDefaultMessageDispatcher() *MessageDispatcher {
	return NewDispatcher(DefaultDispatcherOptions())
}

// NewDispatcher creates a dispatcher with a full configuration (the new interface).
func NewDispatcher(opts DispatcherOptions) *MessageDispatcher {
	if opts.BufferSize <= 0 {
		opts.BufferSize = 1000
	}
	if opts.MaxRetries <= 0 {
		opts.MaxRetries = 3
	}
	grp, _ := supervise.New(context.Background(), "messaging")
	return &MessageDispatcher{
		perConsumerBuf:    opts.BufferSize,
		defaultMaxRetries: opts.MaxRetries,
		grp:               grp,
	}
}

// Dropped returns how many events were dropped in total (summed over all consumers).
// After parallel delegation the volume of ai_chunk grows severalfold, and dropping when full is DELIBERATE behaviour,
// so it must be askable - there is no other clue between a silent drop and "the UI lost characters".
func (d *MessageDispatcher) Dropped() int64 {
	var total int64
	d.mu.RLock()
	entries := make([]*dispatcherEntry, len(d.entries))
	copy(entries, d.entries)
	d.mu.RUnlock()
	for _, e := range entries {
		total += e.dropped.Load()
	}
	return total
}

// WarnDropped reports at shutdown "how many events the UI lost".
//
// Dropping when full is deliberate (a producer must never be held up by a stuck UI), but it must be KNOWABLE:
// a dropped ai_chunk shows as a truncated answer with no trace at all. Parallel delegation makes it more likely,
// so it is asked once at the end of every task.
func (d *MessageDispatcher) WarnDropped(scope string) {
	if d == nil {
		return
	}
	if n := d.Dropped(); n > 0 {
		slog.Warn("事件队列满载，已经丢了这些事件（正文不会补发）",
			"scope", scope, "dropped", n, "consumer_queue_capacity", d.perConsumerBuf)
	}
}

// Publish publishes an event. No path blocks; after Shutdown it drops and warns, returning nil without panicking.
// The normal path always returns nil (an error only happens when the event is nil).
func (d *MessageDispatcher) Publish(event *Event) error {
	if event == nil {
		return fmt.Errorf("cannot publish nil event")
	}
	if event.ID == "" {
		event.ID = fmt.Sprintf("evt-%d", time.Now().UnixNano())
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now()
	}
	if event.Priority == 0 {
		event.Priority = PriorityNormal
	}
	if event.MaxRetries <= 0 {
		event.MaxRetries = d.defaultMaxRetries
	}
	// The sequence is stamped before dispatching to any consumer: the same *Event is broadcast concurrently to several
	// consumers (see the "concurrent read-only" package comment), so this is the last time it is written.
	if event.Seq == 0 {
		event.Seq = d.seq.Add(1)
	}
	if d.stopped.Load() {
		slog.Warn("MessageDispatcher: publish after shutdown, event dropped",
			"event_id", event.ID, "event_type", string(event.Type))
		return nil
	}
	d.mu.RLock() // Release the lock right after the snapshot: a re-entrant Publish inside Consume will not deadlock
	entries := make([]*dispatcherEntry, len(d.entries))
	copy(entries, d.entries)
	d.mu.RUnlock()
	for _, e := range entries {
		if e.match(event.Type) {
			e.push(event)
		}
	}
	return nil
}

// RegisterConsumer registers a consumer (legacy interface, backwards compatible): broadcast, receives all event types.
func (d *MessageDispatcher) RegisterConsumer(consumer MessageConsumer) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped.Load() {
		slog.Warn("MessageDispatcher: RegisterConsumer after shutdown, ignored",
			"consumer", fmt.Sprintf("%T", consumer))
		return
	}
	e := &dispatcherEntry{
		id:     fmt.Sprintf("legacy:%T", consumer),
		legacy: consumer,
		ch:     make(chan *Event, d.perConsumerBuf),
		wake:   make(chan struct{}, 1),
		stop:   make(chan struct{}),
	}
	d.entries = append(d.entries, e)
	d.grp.Go("consumer:"+e.id, func(context.Context) { d.entryLoop(e) })
}

// Subscribe registers a new-style Consumer (Types() nil/empty = subscribe to all event types).
func (d *MessageDispatcher) Subscribe(consumer Consumer) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped.Load() {
		slog.Warn("MessageDispatcher: Subscribe after shutdown, ignored", "consumer", consumer.ID())
		return
	}
	var types map[EventType]struct{}
	if ts := consumer.Types(); len(ts) > 0 {
		types = make(map[EventType]struct{}, len(ts))
		for _, t := range ts {
			types[t] = struct{}{}
		}
	}
	e := &dispatcherEntry{
		id:       consumer.ID(),
		consumer: consumer,
		types:    types,
		ch:       make(chan *Event, d.perConsumerBuf),
		wake:     make(chan struct{}, 1),
		stop:     make(chan struct{}),
	}
	d.entries = append(d.entries, e)
	d.grp.Go("consumer:"+e.id, func(context.Context) { d.entryLoop(e) })
}

// PublishCompat is the legacy interface (void return): it calls Publish and ignores the result.
func (d *MessageDispatcher) PublishCompat(event *Event) {
	_ = d.Publish(event)
}

// Shutdown shuts down gracefully (idempotent): set the flag -> close all stops -> wait for the goroutines to drain and exit.
func (d *MessageDispatcher) Shutdown() {
	d.shutdownOnce.Do(func() {
		d.mu.Lock()
		d.stopped.Store(true)
		for _, e := range d.entries {
			close(e.stop) // The event channel is never closed (a concurrent send would panic)
		}
		d.mu.Unlock()
		// It used to be d.wg.Wait() - one stuck consumer hung the exit without saying where it was stuck.
		// Now it waits within a budget and reports the name: the exit path would rather leave the fact "a UI consumer did not drain".
		if leaked := d.grp.Drain(30 * time.Second); len(leaked) > 0 {
			slog.Warn("MessageDispatcher.Shutdown 仍有消费者在跑", "leases", supervise.LeaseNames(leaked))
		}
	})
}

// entryLoop is the per-consumer goroutine: drain the critical bypass first, then wait in a select.
func (d *MessageDispatcher) entryLoop(e *dispatcherEntry) {
	for {
		d.drainCritical(e) // critical events first (wake may hold a leftover signal, drain is idempotent)
		select {
		case event := <-e.ch:
			d.deliver(e, event)
		case <-e.wake: // a critical event has arrived, go back to the top of the loop to drain the bypass
		case <-e.stop:
			d.drainRemaining(e)
			return
		}
	}
}

// drainCritical takes the bypass in a batch and delivers item by item outside the lock (so a re-entrant Publish cannot deadlock).
func (d *MessageDispatcher) drainCritical(e *dispatcherEntry) {
	for {
		batch := d.takeCriticalBatch(e)
		if len(batch) == 0 {
			return
		}
		for _, event := range batch {
			d.deliver(e, event)
		}
	}
}

func (d *MessageDispatcher) takeCriticalBatch(e *dispatcherEntry) []*Event {
	e.critMu.Lock()
	batch := e.crit
	e.crit = nil
	e.critMu.Unlock()
	return batch
}

// drainRemaining finishes after close: it drains the ordinary queue and the critical bypass, then returns. A push
// still in flight at the instant stop closes is a tiny leftover window, acceptable shutdown semantics: no panic, no blocking.
func (d *MessageDispatcher) drainRemaining(e *dispatcherEntry) {
	for {
		for {
			select {
			case event := <-e.ch:
				d.deliver(e, event)
				continue
			default:
			}
			break
		}
		batch := d.takeCriticalBatch(e)
		for _, event := range batch {
			d.deliver(e, event)
		}
		if len(batch) == 0 {
			return
		}
	}
}

// deliver delivers an event synchronously; recover keeps a single panic from killing the goroutine and leaving the consumer silent forever.
// No retry; timeouts are the consumer's own business.
func (d *MessageDispatcher) deliver(e *dispatcherEntry, event *Event) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("MessageDispatcher: consumer panic recovered",
				"consumer", e.id, "event_id", event.ID, "event_type", string(event.Type), "panic", r)
		}
	}()
	if e.legacy != nil {
		if err := e.legacy.Consume(toMessageEvent(event)); err != nil {
			slog.Warn("MessageDispatcher: legacy consumer error",
				"consumer", e.id, "event_id", event.ID, "err", err)
		}
		return
	}
	if err := e.consumer.Consume(context.Background(), event); err != nil {
		slog.Warn("MessageDispatcher: consumer error",
			"consumer", e.id, "event_id", event.ID, "err", err)
	}
}

// toMessageEvent adapts *Event to the legacy *MessageEvent (field mapping copied from the old version).
func toMessageEvent(event *Event) *MessageEvent {
	return &MessageEvent{
		Type:      event.Type,
		From:      event.Source,
		Content:   event.Content,
		Timestamp: event.Timestamp,
		Metadata:  event.Metadata,
	}
}
