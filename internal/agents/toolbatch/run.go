package toolbatch

import (
	"context"
	"log/slog"
	"runtime/debug"
	"sync"

	"yagent/internal/supervise"
)

// Hooks 是一段调度上的两个回调，区别只在"何时"与"哪个线程"：
//
//   - OnCommit   有序：每个元素恰好一次，父线程单线程、按 seg.Indices 原索引序
//     （tool 消息必须与 tool_calls 顺序一一配对，所以顺序不能由完成时刻决定）。
//   - OnItemDone 即时：每个元素恰好一次，元素一算完就在**该元素自己的 goroutine**
//     上调用，不保证顺序、也不等兄弟元素 —— 上层用它立刻发"某元素已完成"的事件。
//
// 同一元素上 OnItemDone 先于 OnCommit（就绪信号在两者之间置位）。panic 被
// guardedExec 折成 T 零值后两个回调照常触发，所以 OnItemDone **不是**成功信号；
// 需要区分成败的调用方应在自己的 exec 闭包里 recover 并格式化（见 planner_delegate）。
//
// 两个字段都可为 nil：nil 的 OnCommit 表示"只执行不提交"，nil 的 OnItemDone
// 表示"不需要即时通知"。
type Hooks[T any] struct {
	OnCommit   func(i int, res T)
	OnItemDone func(i int, res T)
}

// Run 是 RunWithHooks 的无即时通知简写（等价于只填 OnCommit）。
// 语义、时序、panic 防守全部继承，实现只在 RunWithHooks 一处。
func Run[T any](ctx context.Context, seg Segment, parallel int,
	exec func(ctx context.Context, i int) T,
	onCommit func(i int, res T)) {
	RunWithHooks(ctx, seg, parallel, exec, Hooks[T]{OnCommit: onCommit})
}

// RunWithHooks 按给定 Segment 调度执行，并把每个元素送回两个回调（语义见 Hooks）：
//
//   - 串行段（Parallel=false）或单元素并行段或并行度 ≤1：
//     走无 goroutine 的串行快路径 —— 逐元素 SyncExec + OnItemDone + OnCommit，
//     与"调用方自己 for 循环串行执行"的行为与事件顺序完全一致；
//   - 多元素并行段：组内并发执行（channel 信号量限流 parallel），每 goroutine 只写
//     自己的结果槽（预分配 []T，免锁），算完**立刻**触发 OnItemDone，然后关闭自己的
//     就绪信号 ready[slot]；父线程按 seg.Indices（=原索引序）逐个等 ready[slot] 并
//     OnCommit —— 前序元素一完成就立刻提交。
//
// 为什么不再拿 WaitGroup join 当提交门（上一版的语义）：join 是一把整组共享的门，
// 组里最慢的那个兄弟会把所有已完成的元素一起扣住 —— 一个快元素配一个数分钟的
// delegate_*，快元素的 tool 消息、rollout 与 tool_call_result 全都要等慢元素返回
// 才落账，现场表现是 rollout 长时间零新行、界面一片静止。现在提交顺序仍确定
// （原索引序、父线程单线程、回调方的线程安全前提不变），但等待被拆成每个元素
// 各自的一格信号：慢兄弟只挡它自己。
//
// ctx 传播：exec 收到的即传入的父 ctx；单个元素的失败/取消不影响兄弟元素，
// 不做元素间共享 cancel（元素 per-call ctx 由调用方在 exec 闭包内自行派生）。
// 父 ctx 取消时传播到所有在飞工具；信号量排队中尚未启动的调用也会照常启动
// （以已取消 ctx 调用 exec）并正常走 commit —— 保证"每个元素必有对应产物"。
//
// panic 防守（相对纯串行行为的有意变化）：exec 的 panic 在 goroutine 内被
// recover 并 slog 记录堆栈，转化为该元素的失败（T 零值），兄弟元素不受影响。
// 业务侧如需展示 panic 文案，应在自身 exec 闭包内用具名返回值 recover 并
// 格式化（两道防线：本层兜底防进程崩溃，业务层负责用户可见格式）。
//
// maxParallel ≤0 视为并行度 1；=1 时严格串行（kill-switch 语义，事件顺序
// 与串行时代完全一致）。
func RunWithHooks[T any](ctx context.Context, seg Segment, parallel int,
	exec func(ctx context.Context, i int) T,
	hooks Hooks[T]) {

	if len(seg.Indices) == 0 {
		return
	}
	if parallel < 1 {
		parallel = 1
	}

	// 串行快路径：非并行段（原位元素）、组大小 1、并行度 1（kill-switch）。
	// 无 goroutine，逐元素 exec + 通知 + commit，事件顺序与逐元素串行完全一致。
	// 通知照发：上层（如委派完成事件）不该因为元素落在串行段就少收一条。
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

	// 并发路径：结果槽预分配，每 goroutine 只写自己下标（免锁）。
	results := make([]T, len(seg.Indices))
	// ready[slot] 是本版的提交门：该元素的 exec 结果与 OnItemDone 都已完成才关闭。
	// 父线程按 slot 升序逐个等它 —— 门从"整组一把"细化成"每个元素一格"。
	ready := make([]chan struct{}, len(seg.Indices))
	for slot := range ready {
		ready[slot] = make(chan struct{})
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, parallel)

	// WaitGroup 留着、不交给 supervise.Drain：这一批的每个槽位都必须真的算完才能 commit，
	// 而 Drain 是有预算的 —— 预算用尽就会把零值结果提交进对话（把"超时"伪装成"工具返回空"）。
	// 域在这里只负责两件事：给每条元素一个出现在退出报告里的名字，和一层 recover 兜底。
	// 本版里 wg 已经**不是**提交门（门是 ready[slot]），只作末尾的收尾保险 ——
	// 走到那里时所有槽位都已被消费完，Wait 只是一句"goroutine 都退干净了"的确认。
	grp := supervise.From(ctx)
	// 执行用的必须是**传入的** ctx，而不是域的 ctx：域是创建时刻抓的那份祖先 ctx，
	// 看不到这里派生出来的超时/取消（取消只往下传）。误用域 ctx 的表现不是崩溃，
	// 是"用户取消了，工具还在跑" —— 所以单测专门钉这一条。
	batchCtx := ctx

	for slot, i := range seg.Indices {
		wg.Add(1)
		grp.Go("toolbatch/item", func(context.Context) {
			defer wg.Done()
			// 就绪信号挂 defer：OnItemDone 若 panic（supervise.Go 会 recover 并记账），
			// 不 close 就会让父线程永久卡在 <-ready[slot] 上 —— 卡死比少一条通知严重。
			defer close(ready[slot])
			// 信号量在 per-call ctx 创建之前获取（设计定稿）。
			// 父 ctx 已取消时不阻塞等待信号量，也【不】执行释放（acquired
			// 标志保证从未获取的 goroutine 不做 `<-sem` 接收，否则会与其他
			// 释放方的接收竞争、令 WaitGroup 永久无法 Done 而死锁）：
			// 直接以已取消 ctx 启动调用，由业务 exec 产出错误结果并照常
			// commit —— 与串行现状一致（每个 tool_call 都有对应 tool 消息），
			// 只是本就取消、立即失败。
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

			// 完成即通知：不等兄弟、不要求顺序、在元素自己的 goroutine 上。
			// 放在 close(ready[slot]) 之前是有意的 —— 同一元素上 OnItemDone
			// 一定先于 OnCommit，上层不用为"通知和落账谁先"做竞态防守。
			if hooks.OnItemDone != nil {
				hooks.OnItemDone(i, res)
			}
		})
	}

	// 有序游标提交（父线程单线程）：按原索引序逐个等就绪，前序一完成就立刻提交，
	// 不再被慢兄弟挡住。后序元素若先完成，它的 OnItemDone 已经发出（不阻塞），
	// 只是 commit 仍按序等前面的元素 —— tool 消息与 tool_calls 的顺序配对不能破。
	for slot, i := range seg.Indices {
		<-ready[slot]
		if hooks.OnCommit != nil {
			hooks.OnCommit(i, results[slot])
		}
	}

	// 收尾保险：此时全部槽位已就绪并已提交，Wait 不会有实质等待。
	wg.Wait()
}

// guardedExec 单元素执行 + panic 兜底 recover。
// 正常路径零开销差异（一次 defer）；panic 路径返回 T 零值并记录堆栈，
// 保证：① goroutine 不崩溃整个进程；② WaitGroup 计数正常 Done；
// ③ 兄弟元素照常执行与 commit。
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
