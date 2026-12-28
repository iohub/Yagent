package toolbatch

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"yagent/internal/supervise"
)

// TestRun_ParallelExecution_ConcurrencyEvidence 并发实证:
// 3 个只读工具各 sleep 50ms,并行组内应出现 ≥2 的重叠(实际并发 >1)。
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

// TestRun_OrderPreserved_OnCommit join 后按原索引序 commit,
// 即使完成顺序故意错乱(前面的元素完成得最晚)。
func TestRun_OrderPreserved_OnCommit(t *testing.T) {
	seg := Segment{Parallel: true, Indices: []int{0, 1, 2, 3}}
	var mu sync.Mutex
	var commitOrder []int

	Run(context.Background(), seg, 4,
		func(ctx context.Context, i int) int {
			// 反向 sleep:i=0 睡最久,i=3 最快 → 完成顺序故意错乱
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

// TestRun_PanicIsolation 组内一个元素 panic 不影响兄弟:全部照常 commit,
// panic 槽位落到 T 零值;WaitGroup 正常 join(不死锁、不崩溃)。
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

// TestRun_CtxCancellation_AllElementsRun 父 ctx 取消后,信号量排队中
// 尚未启动的调用也要照常启动(以已取消 ctx),每个元素都 exec+commit
// (与串行现状一致:每个 tool_call 必有对应产物)。
func TestRun_CtxCancellation_AllElementsRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	seg := Segment{Parallel: true, Indices: []int{0, 1, 2, 3, 4, 5}}

	var execCalls, committed atomic.Int64

	Run(ctx, seg, 2, // 限流 2:后半部分必然在取消后排队
		func(cctx context.Context, i int) int {
			execCalls.Add(1)
			if i == 0 {
				cancel() // 首元素启动后立即取消父 ctx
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

// TestRun_Throttle_MaxConcurrency 限流:6 个只读工具、并行度 2 →
// 实际最大并发必须 == 2(不超过信号量容量)。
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

// TestRun_ParallelOne_KillSwitch 并行度 1 = kill-switch:严格串行,
// 最大并发精确为 1,执行序 = 原索引序。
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

// TestRun_SerialSegment 快路径:非并行段逐元素同步 exec+commit。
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

// TestRun_GroupSizeOne_FastPath 组大小 1(即使 Parallel=true)走无 goroutine 快路径。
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

// TestRun_WaitGroupIntegrity 并发压力:反复 Run 确认 WaitGroup/信号量无泄漏死锁。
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

// TestRun_ExecUsesCallersContextNotDomainContext 钉住迁移时踩过的一个静默 bug：
// 域的 ctx 是它**创建时刻**抓的那份祖先 ctx，看不见这里再派生出来的超时/取消/值
// （取消只往下传）。若 exec 收到的是域 ctx 而不是传入的 ctx，症状不是崩溃，
// 而是"用户取消了、工具还在跑"，以及 per-call 的 deadline 凭空消失。
func TestRun_ExecUsesCallersContextNotDomainContext(t *testing.T) {
	type markerKey struct{}

	_, domainCtx := supervise.New(context.Background(), "task")
	// 传入的 ctx 是域 ctx 的后代，带一个只有它才有的标记。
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

// TestParallelCommitWithoutWaitingForSlowSibling 钉住 P1-A 的核心语义：
// 并行段的 commit 门是"每个元素自己那一格就绪信号"，不再是整组的 WaitGroup join ——
// slot0 一算完就立刻 commit，即使 slot1 还在跑（现场事故：快的 delegate_repo 被慢的
// delegate_devops 扣住，rollout 数分钟零新行）。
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
			// OnCommit 在父线程（=本测试 goroutine）上跑，所以这里可以直接 t.Errorf。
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

// TestParallelItemDoneNotifiedImmediately 完成回调（OnItemDone）对快元素先到、慢元素后到，
// 且不被慢兄弟阻塞：快元素的回调必须在慢元素 exec 还在飞的时候就发生（而不是等 join）。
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

// TestParallelOrderKeptWhenLaterItemFinishesFirst 后序元素先完成时：它的完成回调先到，
// 但 commit 仍按原索引序等前序 —— tool 消息必须与 tool_calls 顺序配对。
func TestParallelOrderKeptWhenLaterItemFinishesFirst(t *testing.T) {
	const slowDur = 300 * time.Millisecond

	seg := Segment{Parallel: true, Indices: []int{0, 1}}

	var mu sync.Mutex
	var notifyOrder, commitOrder []int

	RunWithHooks(context.Background(), seg, 4,
		func(ctx context.Context, i int) int {
			if i == 0 {
				time.Sleep(slowDur) // slot0 慢、slot1 快：完成顺序与索引序相反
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

// TestOnItemDoneAlsoFiredOnSerialFastPath 串行快路径（非并行段 / 单元素 / 并行度 1）也照发
// OnItemDone，且先于 OnCommit —— 否则落在串行段的元素（如串行工具 / kill-switch 开启时
// 全仓只有串行）会让上层的"元素已完成"事件凭空少一条。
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
