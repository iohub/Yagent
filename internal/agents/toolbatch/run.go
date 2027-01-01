package toolbatch

import (
	"context"
	"log/slog"
	"runtime/debug"
	"sync"

	"yagent/internal/supervise"
)

// Hooks is a pair of scheduling callbacks, differing only in "when" and "on which thread":
//
//   - OnCommit   ordered: exactly once per element, from the parent thread, in seg.Indices order
//     (tool messages must pair 1:1 with tool_calls order, so order cannot be decided by completion time).
//   - OnItemDone immediate: exactly once per element, called on that element's own goroutine right after it
//     finishes, with no ordering guarantee and not waiting for siblings — the upper layer uses it to emit a "done" event at once.
//
// For the same element OnItemDone precedes OnCommit (the ready signal is set between them). A panic is folded by
// guardedExec into the zero value of T and both callbacks still fire, so OnItemDone is NOT a success signal;
// callers that must distinguish success should recover and format inside their own exec closure (see planner_delegate).
//
// Both fields may be nil: a nil OnCommit means "execute only, no commit"; a nil OnItemDone
// means "no immediate notification needed".
type Hooks[T any] struct {
	OnCommit   func(i int, res T)
	OnItemDone func(i int, res T)
}

// Run is the short form of RunWithHooks without immediate notification (equivalent to setting only OnCommit).
// Semantics, ordering and panic defense are all inherited; the implementation exists only in RunWithHooks.
func Run[T any](ctx context.Context, seg Segment, parallel int,
	exec func(ctx context.Context, i int) T,
	onCommit func(i int, res T)) {
	RunWithHooks(ctx, seg, parallel, exec, Hooks[T]{OnCommit: onCommit})
}

// RunWithHooks schedules a Segment and reports each element to the two callbacks (semantics in Hooks):
//
//   - serial segment (Parallel=false), a single-element parallel segment, or parallelism <= 1:
//     take the goroutine-free serial fast path — per element SyncExec + OnItemDone + OnCommit,
//     identical in behaviour and event order to a plain for loop in the caller;
//   - multi-element parallel segment: run concurrently within the group (channel semaphore caps it at `parallel`); each goroutine writes only
//     its own result slot (preallocated []T, lock-free), fires OnItemDone immediately when done, then closes its own
//     ready[slot]; the parent thread waits ready[slot] in seg.Indices (original index) order and calls
//     OnCommit — an earlier element commits as soon as it is done.
//
// Why the WaitGroup join is no longer the commit gate (the previous version): join is one gate shared by the whole
// group, and the slowest sibling held back every finished element — a fast element paired with a minutes-long
// delegate_* had its tool message, rollout and tool_call_result all wait for the slow sibling before landing,
// which looked like a rollout with no new lines and a frozen UI. Now the commit order is still deterministic
// (original index order, single parent thread, the callback thread-safety assumption unchanged), but waiting is split
// into one signal per element: a slow sibling blocks only itself.
//
// ctx propagation: exec receives the incoming parent ctx; one element's failure/cancel does not affect siblings,
// and there is no shared cancel between elements (per-call ctx is derived by the caller inside the exec closure).
// Cancelling the parent ctx propagates to all in-flight tools; calls still queued on the semaphore also start as usual
// (invoking exec with the cancelled ctx) and commit normally — ensuring "every element has its artifact".
//
// Panic defense (a deliberate change from pure serial behaviour): a panic in exec is recovered inside the goroutine
// and the stack logged via slog, turning into a failure of that element (zero value of T) with siblings unaffected.
// If the business layer must show the panic message, it should recover with a named return in its own exec closure and
// format it (two lines of defense: this layer prevents a process crash, the business layer owns the user-visible text).
//
// maxParallel <= 0 is treated as 1; =1 means strictly serial (kill-switch semantics; event order
// is identical to the serial era).
func RunWithHooks[T any](ctx context.Context, seg Segment, parallel int,
	exec func(ctx context.Context, i int) T,
	hooks Hooks[T]) {

	if len(seg.Indices) == 0 {
		return
	}
	if parallel < 1 {
		parallel = 1
	}

	// Serial fast path: non-parallel segment (in-place elements), group size 1, parallelism 1 (kill-switch).
	// No goroutines; per element exec + notify + commit, event order identical to element-by-element serial.
	// Notification still fires: the upper layer (e.g. the delegation-done event) should not lose one because an element landed in a serial segment.
	if !seg.Parallel || len(seg.Indices) == 1 || parallel == 1 {
		for _, i := range seg.Indices {
			res := guardedExec(ctx, i, exec)
			if hooks.OnItemDone != nil {
				hooks.OnItemDone(i, res)
			}
			if hooks.OnCommit != nil {
				hooks.OnCommit(i, res)
			}
		}
		return
	}

	// Concurrent path: result slots preallocated, each goroutine writes only its own index (lock-free).
	results := make([]T, len(seg.Indices))
	// ready[slot] is the commit gate of this version: it closes once the element's exec result and OnItemDone are both done.
	// The parent thread waits on it in ascending slot order — the gate went from "one for the group" to "one cell per element".
	ready := make([]chan struct{}, len(seg.Indices))
	for slot := range ready {
		ready[slot] = make(chan struct{})
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, parallel)

	// The WaitGroup is kept and not handed to supervise.Drain: every slot of this batch must really be computed before commit,
	// while Drain has a budget — exhausting it would commit zero-value results into the conversation (disguising a timeout as an empty tool result).
	// The domain only does two things here: give each element a name that shows up in the exit report, and one layer of recover.
	// In this version wg is no longer the commit gate (ready[slot] is); it is only an end-of-function safeguard —
	// by then every slot has been consumed, so Wait merely confirms that all goroutines have exited.
	grp := supervise.From(ctx)
	// Execution must use the incoming ctx, not the domain ctx: the domain is the ancestor ctx captured at creation
	// and cannot see timeouts/cancels derived here (cancel only propagates down). Misusing the domain ctx does not crash,
	// it shows up as "the user cancelled but the tool keeps running" — which is why a unit test pins this.
	batchCtx := ctx

	for slot, i := range seg.Indices {
		wg.Add(1)
		grp.Go("toolbatch/item", func(context.Context) {
			defer wg.Done()
			// The ready signal is deferred: if OnItemDone panics (supervise.Go recovers and records it), failing to
			// close would leave the parent thread blocked forever on <-ready[slot] — a hang is worse than one missed notification.
			defer close(ready[slot])
			// The semaphore is acquired before the per-call ctx is created (frozen design).
			// When the parent ctx is already cancelled, do not block on the semaphore and do NOT release (the acquired
			// flag ensures a goroutine that never acquired does not do `<-sem`, otherwise it would race with other
			// releasers and the WaitGroup could never reach Done, deadlocking):
			// start the call with the cancelled ctx instead, let the business exec produce an error result and commit as usual
			// — same as the serial behaviour (every tool_call gets a tool message),
			// just already cancelled and failing immediately.
			acquired := false
			select {
			case sem <- struct{}{}:
				acquired = true
			case <-batchCtx.Done():
			}
			if acquired {
				defer func() { <-sem }()
			}
			res := guardedExec(batchCtx, i, exec)
			results[slot] = res

			// Notify on completion: no waiting for siblings, no ordering, on the element's own goroutine.
			// Deliberately placed before close(ready[slot]) — for the same element OnItemDone
			// always precedes OnCommit, so the upper layer need not race-guard "notification vs. commit".
			if hooks.OnItemDone != nil {
				hooks.OnItemDone(i, res)
			}
		})
	}

	// Ordered cursor commit (single parent thread): wait for each element in original index order and commit as soon as
	// the earlier one is done, no longer blocked by a slow sibling. A later element that finishes first has already sent its
	// OnItemDone (non-blocking); its commit still waits for earlier elements — the tool message/tool_calls pairing must hold.
	for slot, i := range seg.Indices {
		<-ready[slot]
		if hooks.OnCommit != nil {
			hooks.OnCommit(i, results[slot])
		}
	}

	// End-of-function safeguard: every slot is ready and committed by now, so Wait will not really block.
	wg.Wait()
}

// guardedExec runs one element with a panic-recover fallback.
// The normal path adds only one defer; on panic it returns the zero value of T and logs the stack,
// guaranteeing: (1) the goroutine does not crash the process; (2) the WaitGroup count reaches Done;
// (3) siblings keep executing and committing.
func guardedExec[T any](ctx context.Context, i int, exec func(context.Context, int) T) (res T) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("toolbatch: recovered panic in parallel tool execution",
				"item_index", i, "panic", r, "stack", string(debug.Stack()))
			var zero T
			res = zero
		}
	}()
	return exec(ctx, i)
}
