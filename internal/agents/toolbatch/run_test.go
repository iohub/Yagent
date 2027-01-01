package toolbatch

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"yagent/internal/supervise"
)

func TestRun_ParallelExecution_ConcurrencyEvidence(t *testing.T) {
	var cur, maxCur atomic.Int64

	seg := Segment{Parallel: true, Indices: []int{0, 1, 2}}
	Run(context.Background(), seg, 4,
		func(ctx context.Context, i int) int {
			c := cur.Add(1)
			for {
				old := maxCur.Load()
				if c <= old || maxCur.CompareAndSwap(old, c) {
					break
				}
			}
			time.Sleep(50 * time.Millisecond)
			cur.Add(-1)
			return i
		},
		func(i int, res int) {},
	)

	if maxCur.Load() < 2 {
		t.Fatalf("expected max concurrency >= 2, got %d", maxCur.Load())
	}
}

func TestRun_OrderPreserved_OnCommit(t *testing.T) {
	seg := Segment{Parallel: true, Indices: []int{0, 1, 2, 3}}
	var mu sync.Mutex
	var commitOrder []int

	Run(context.Background(), seg, 4,
		func(ctx context.Context, i int) int {
			time.Sleep(time.Duration(4-i) * 30 * time.Millisecond)
			return i * 10
		},
		func(i int, res int) {
			mu.Lock()
			defer mu.Unlock()
			commitOrder = append(commitOrder, i)
			if res != i*10 {
				t.Errorf("result slot mismatch for %d: got %d", i, res)
			}
		},
	)

	want := []int{0, 1, 2, 3}
	mu.Lock()
	got := append([]int(nil), commitOrder...)
	mu.Unlock()
	if len(got) != len(want) {
		t.Fatalf("commit count = %d, want %d (%v)", len(got), len(want), got)
	}
	for k := range want {
		if got[k] != want[k] {
			t.Fatalf("commit order = %v, want %v", got, want)
		}
	}
}

func TestRun_PanicIsolation(t *testing.T) {
	seg := Segment{Parallel: true, Indices: []int{0, 1, 2}}
	var committed []int
	var mu sync.Mutex

	Run(context.Background(), seg, 4,
		func(ctx context.Context, i int) string {
			if i == 1 {
				panic("boom")
			}
			return "ok"
		},
		func(i int, res string) {
			mu.Lock()
			defer mu.Unlock()
			committed = append(committed, i)
			switch i {
			case 0, 2:
				if res != "ok" {
					t.Errorf("element %d: got %q, want \"ok\"", i, res)
				}
			case 1:
				if res != "" {
					t.Errorf("panicked element should commit zero value, got %q", res)
				}
			}
		},
	)

	mu.Lock()
	defer mu.Unlock()
	if len(committed) != 3 {
		t.Fatalf("all elements must commit, got %v", committed)
	}
}

func TestRun_CtxCancellation_AllElementsRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	seg := Segment{Parallel: true, Indices: []int{0, 1, 2, 3, 4, 5}}

	var execCalls, committed atomic.Int64

	Run(ctx, seg, 2,

		func(cctx context.Context, i int) int {
			execCalls.Add(1)
			if i == 0 {
				cancel()

			}
			time.Sleep(10 * time.Millisecond)
			return i
		},
		func(i int, res int) { committed.Add(1) },
	)

	if execCalls.Load() != 6 {
		t.Fatalf("all 6 elements must be executed (queued ones too), got %d", execCalls.Load())
	}
	if committed.Load() != 6 {
		t.Fatalf("all 6 elements must commit even after cancellation, got %d", committed.Load())
	}
}

func TestRun_Throttle_MaxConcurrency(t *testing.T) {
	var cur, maxCur atomic.Int64
	seg := Segment{Parallel: true, Indices: []int{0, 1, 2, 3, 4, 5}}

	Run(context.Background(), seg, 2,
		func(ctx context.Context, i int) int {
			c := cur.Add(1)
			for {
				old := maxCur.Load()
				if c <= old || maxCur.CompareAndSwap(old, c) {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
			cur.Add(-1)
			return i
		},
		func(i, res int) {},
	)

	if m := maxCur.Load(); m != 2 {
		t.Fatalf("expected max concurrency exactly 2 (throttled), got %d", m)
	}
}

func TestRun_ParallelOne_KillSwitch(t *testing.T) {
	var cur, maxCur atomic.Int64
	var mu sync.Mutex
	var execOrder []int
	seg := Segment{Parallel: true, Indices: []int{0, 1, 2}}

	Run(context.Background(), seg, 1,
		func(ctx context.Context, i int) int {
			c := cur.Add(1)
			for {
				old := maxCur.Load()
				if c <= old || maxCur.CompareAndSwap(old, c) {
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
			mu.Lock()
			execOrder = append(execOrder, i)
			mu.Unlock()
			cur.Add(-1)
			return i
		},
		func(i, res int) {},
	)

	if m := maxCur.Load(); m != 1 {
		t.Fatalf("max concurrency must be exactly 1 under kill-switch, got %d", m)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(execOrder) != 3 || execOrder[0] != 0 || execOrder[1] != 1 || execOrder[2] != 2 {
		t.Fatalf("serial exec order expected [0 1 2], got %v", execOrder)
	}
}

func TestRun_SerialSegment(t *testing.T) {
	seg := Segment{Parallel: false, Indices: []int{7}}
	var order []string

	Run(context.Background(), seg, 4,
		func(ctx context.Context, i int) string {
			if i != 7 {
				t.Fatalf("unexpected index %d", i)
			}
			return "serial"
		},
		func(i int, res string) { order = append(order, res) },
	)

	if len(order) != 1 || order[0] != "serial" {
		t.Fatalf("serial segment commit mismatch: %v", order)
	}
}

func TestRun_GroupSizeOne_FastPath(t *testing.T) {
	seg := Segment{Parallel: true, Indices: []int{5}}
	done := make(chan struct{})

	Run(context.Background(), seg, 4,
		func(ctx context.Context, i int) string { return "fast" },
		func(i int, res string) {
			if i != 5 || res != "fast" {
				t.Fatalf("unexpected commit (%d,%q)", i, res)
			}
			close(done)
		},
	)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("fast path did not run")
	}
}

func TestRun_WaitGroupIntegrity(t *testing.T) {
	for round := 0; round < 20; round++ {
		seg := Segment{Parallel: true, Indices: []int{0, 1, 2, 3}}
		var execCalls atomic.Int64
		Run(context.Background(), seg, 3,
			func(ctx context.Context, i int) int {
				execCalls.Add(1)
				return i
			},
			func(i int, res int) {},
		)
		if n := execCalls.Load(); n != 4 {
			t.Fatalf("round %d: exec must be invoked exactly 4 times, got %d", round, n)
		}
	}
}

func TestRun_ExecUsesCallersContextNotDomainContext(t *testing.T) {
	type markerKey struct{}

	_, domainCtx := supervise.New(context.Background(), "task")
	callCtx := context.WithValue(domainCtx, markerKey{}, "from-caller")

	seg := Segment{Parallel: true, Indices: []int{0, 1}}
	var mu sync.Mutex
	seen := map[int]string{}

	Run(callCtx, seg, 2,
		func(ctx context.Context, i int) string {
			mu.Lock()
			seen[i], _ = ctx.Value(markerKey{}).(string)
			mu.Unlock()
			return "ok"
		},
		func(i int, res string) {})

	if len(seen) != 2 {
		t.Fatalf("exec 收到 %d 个元素, want 2", len(seen))
	}
	for i := 0; i < 2; i++ {
		if seen[i] != "from-caller" {
			t.Errorf("元素 %d 的 exec 收到的 ctx 标记 = %q, want from-caller —— "+
				"说明用的是域 ctx，传入 ctx 上派生的取消与 deadline 会一起丢掉", i, seen[i])
		}
	}
}

func TestParallelCommitWithoutWaitingForSlowSibling(t *testing.T) {
	const slowDur = 300 * time.Millisecond

	seg := Segment{Parallel: true, Indices: []int{0, 1}}
	var slot1ExecReturned atomic.Bool

	var mu sync.Mutex
	var commitOrder []int
	var slot1ExecEnd time.Time
	commitAt := map[int]time.Time{}

	RunWithHooks(context.Background(), seg, 4,
		func(ctx context.Context, i int) int {
			if i == 0 {
				return 0
			}
			time.Sleep(slowDur)
			mu.Lock()
			slot1ExecEnd = time.Now()
			mu.Unlock()
			slot1ExecReturned.Store(true)
			return 1
		},
		Hooks[int]{
			OnCommit: func(i int, res int) {
				if i == 0 && slot1ExecReturned.Load() {
					t.Errorf("commit(0) 发生在 slot1 exec 返回之后 —— 又被慢兄弟挡住了")
				}
				mu.Lock()
				commitOrder = append(commitOrder, i)
				commitAt[i] = time.Now()
				mu.Unlock()
				if res != i {
					t.Errorf("commit(%d) 拿到 res=%d, want %d", i, res, i)
				}
			},
		})

	mu.Lock()
	defer mu.Unlock()
	if len(commitOrder) != 2 || commitOrder[0] != 0 || commitOrder[1] != 1 {
		t.Fatalf("onCommit 顺序 = %v, want [0 1]", commitOrder)
	}
	if !commitAt[0].Before(slot1ExecEnd) {
		t.Fatalf("commit(0) 时刻 %v 不早于 slot1 exec 返回时刻 %v —— slot0 被慢兄弟扣住了",
			commitAt[0], slot1ExecEnd)
	}
}

func TestParallelItemDoneNotifiedImmediately(t *testing.T) {
	const slowDur = 300 * time.Millisecond

	seg := Segment{Parallel: true, Indices: []int{0, 1}}
	var slot1ExecReturned atomic.Bool

	var mu sync.Mutex
	var notifyOrder []int
	var notifyCount = map[int]int{}

	RunWithHooks(context.Background(), seg, 4,
		func(ctx context.Context, i int) int {
			if i == 0 {
				return i
			}
			time.Sleep(slowDur)
			slot1ExecReturned.Store(true)
			return i
		},
		Hooks[int]{
			OnItemDone: func(i int, res int) {
				if i == 0 && slot1ExecReturned.Load() {
					t.Errorf("OnItemDone(0) 在 slot1 exec 返回之后才发生 —— 通知被慢兄弟阻塞了")
				}
				mu.Lock()
				notifyOrder = append(notifyOrder, i)
				notifyCount[i]++
				mu.Unlock()
			},
		})

	mu.Lock()
	defer mu.Unlock()
	if len(notifyOrder) != 2 || notifyOrder[0] != 0 || notifyOrder[1] != 1 {
		t.Fatalf("OnItemDone 到达顺序 = %v, want [0 1]（快元素先到、慢元素后到）", notifyOrder)
	}
	for i := 0; i < 2; i++ {
		if notifyCount[i] != 1 {
			t.Fatalf("元素 %d 的 OnItemDone 被调用 %d 次, want 恰好 1 次", i, notifyCount[i])
		}
	}
}

func TestParallelOrderKeptWhenLaterItemFinishesFirst(t *testing.T) {
	const slowDur = 300 * time.Millisecond

	seg := Segment{Parallel: true, Indices: []int{0, 1}}

	var mu sync.Mutex
	var notifyOrder, commitOrder []int

	RunWithHooks(context.Background(), seg, 4,
		func(ctx context.Context, i int) int {
			if i == 0 {
				time.Sleep(slowDur)

			}
			return i * 10
		},
		Hooks[int]{
			OnItemDone: func(i int, res int) {
				mu.Lock()
				notifyOrder = append(notifyOrder, i)
				mu.Unlock()
			},
			OnCommit: func(i int, res int) {
				mu.Lock()
				commitOrder = append(commitOrder, i)
				mu.Unlock()
				if res != i*10 {
					t.Errorf("commit(%d) 拿到 res=%d, want %d", i, res, i*10)
				}
			},
		})

	mu.Lock()
	defer mu.Unlock()
	if len(notifyOrder) != 2 || notifyOrder[0] != 1 || notifyOrder[1] != 0 {
		t.Fatalf("OnItemDone 到达顺序 = %v, want [1 0]（后序元素先完成）", notifyOrder)
	}
	if len(commitOrder) != 2 || commitOrder[0] != 0 || commitOrder[1] != 1 {
		t.Fatalf("onCommit 顺序 = %v, want [0 1]（提交顺序必须保持原索引序）", commitOrder)
	}
}

func TestOnItemDoneAlsoFiredOnSerialFastPath(t *testing.T) {
	segs := []struct {
		name     string
		seg      Segment
		parallel int
	}{
		{"serial-segment", Segment{Parallel: false, Indices: []int{3}}, 4},
		{"group-size-one", Segment{Parallel: true, Indices: []int{3}}, 4},
		{"kill-switch-parallel-1", Segment{Parallel: true, Indices: []int{3, 4}}, 1},
	}

	for _, tc := range segs {
		t.Run(tc.name, func(t *testing.T) {
			var order []string
			RunWithHooks(context.Background(), tc.seg, tc.parallel,
				func(ctx context.Context, i int) int { return i },
				Hooks[int]{
					OnItemDone: func(i int, res int) { order = append(order, "done") },
					OnCommit:   func(i int, res int) { order = append(order, "commit") },
				})

			want := 2 * len(tc.seg.Indices)
			if len(order) != want {
				t.Fatalf("回调次数 = %d, want %d (%v)", len(order), want, order)
			}
			for k := 0; k < len(tc.seg.Indices); k++ {
				if order[2*k] != "done" || order[2*k+1] != "commit" {
					t.Fatalf("第 %d 个元素的回调序 = %v, want done→commit", k, order[2*k:2*k+2])
				}
			}
		})
	}
}
