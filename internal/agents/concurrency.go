package agents

import (
	"context"
	"fmt"
	"time"

	"yagent/internal/config"
)

// 这一文件是"并发放量"的判据集中地（docs/structured-concurrency-design.md §8.2/§10）。
//
// 两条闸门各自属于一个**循环**，不是进程：
//   - 只读工具批：一次 RunAgentLoop / 一次 planner 回合里能同时跑几个只读工具；
//   - 委派池：一次 Director 运行里能同时跑几个子 Agent。
// 分成 per-Run 而不是进程级，是为了让"嵌套委派"不可能自己等自己 ——
// Repo→delegate_devops 用的是 Repo 那一轮的池子，与 Director 的池子无关，
// 所以不存在"父占着一格、子在同一格里排队"的死锁形状。

const (
	// DefaultMaxParallelDelegations 是没配置时一次 Director 运行里的并发委派上限。
	DefaultMaxParallelDelegations = 2
	// MaxMaxParallelDelegations 是钳位上限：每个子 Agent 都要引擎、便签写盘与
	// 一整条 LLM 循环，放开到十几个只会把 429 和内存一起招来。
	MaxMaxParallelDelegations = 8
)

// NormalizeMaxParallelDelegations 与只读工具那套用的是同一套约定：
// 1 = 严格串行；≤0 = 没配（取默认）；>8 钳到 8。
// 急停开关与只读批共用同一个判据（YAGENT_CONCURRENCY=0 → 1）。
func NormalizeMaxParallelDelegations(n int) int {
	if !config.ConcurrencyEnabled() {
		return 1
	}
	switch {
	case n == 1:
		return 1
	case n <= 0:
		return DefaultMaxParallelDelegations
	case n > MaxMaxParallelDelegations:
		return MaxMaxParallelDelegations
	default:
		return n
	}
}

// newDelegatePool 按并行度建池。串行用 size-1 的通道表达（不是"没有池"），
// 所以 n 至少为 1；没配的值先经 NormalizeMaxParallelDelegations 折成默认。
func newDelegatePool(n int) chan struct{} {
	if n < 1 {
		n = 1
	}
	return make(chan struct{}, n)
}

// acquireDelegateSlot 占一格并返回释放函数。
//
// ctx 已结束时**不排队、也不做释放接收** —— 与 toolbatch.Run 里那段注释同一个理由：
// 从未取得的一格若去 `<-pool`，会与其他释放方的接收互相吃掉，把整批卡在
// WaitGroup 上。取不到格子时由调用方产出一条错误 tool 结果，配对不变量照守。
//
// 排队上限（delegate_queue_timeout）到了就返回 *delegateQueueTimeoutError：它只让
// **这一次排队中的调用**失败回模型，绝不取消已经在跑的委派 —— 后者继续跑完、结果仍可用。
// 无限排队是它要修的病：池子满时模型与界面都只看到"卡住"，没有一行字说明在等什么。
//
// onWait 在等待期间每 delegateQueueHeartbeatInterval 被调一次（已等待时长），供调用方
// 发布 status_update(phase=delegate_queue) 心跳；nil = 不发。整段等待只用 ticker 的
// channel，不起 goroutine —— 少一条要在每条退出路径上收尾的生命周期。
func acquireDelegateSlot(ctx context.Context, pool chan struct{}, waitLimit time.Duration, onWait func(waited time.Duration)) (func(), error) {
	if pool == nil {
		return func() {}, nil
	}
	// 已取消的 ctx 不许再去占格子：占到了也得立刻还，中间那一步还可能真的把工具跑起来。
	// 旧实现靠 select 的两支随机选（同一条 ctx 取消 + 有空格子时行为不确定）。
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// 快路径：有空格子就不建任何计时器（绝大多数委派走这里）。
	select {
	case pool <- struct{}{}:
		return func() { <-pool }, nil
	default:
	}

	limit := NormalizeDelegateQueueTimeout(waitLimit)
	start := time.Now()
	deadline := time.NewTimer(limit)
	defer deadline.Stop()

	var tick <-chan time.Time
	if onWait != nil && delegateQueueHeartbeatInterval > 0 {
		ticker := time.NewTicker(delegateQueueHeartbeatInterval)
		defer ticker.Stop()
		tick = ticker.C
	}

	for {
		select {
		case pool <- struct{}{}:
			return func() { <-pool }, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, &delegateQueueTimeoutError{
				waited:   time.Since(start),
				parallel: cap(pool),
			}
		case <-tick:
			onWait(time.Since(start))
		}
	}
}

// DefaultDelegateQueueTimeout 是 delegate_queue_timeout 没配时的排队上限。
// 10 分钟与 [llm] timeout 的默认值同量级：一次正常委派本来就可能跑这么久，
// 排队等它的时间不该比它自己更短，否则并发一满就必然失败。
const DefaultDelegateQueueTimeout = 10 * time.Minute

// delegateQueueHeartbeatInterval 是排队心跳（status_update phase=delegate_queue）的间隔。
// 写成 var 只为让测试把它调小（否则一条用例要等 30 秒）；≤0 = 关闭心跳。
var delegateQueueHeartbeatInterval = 30 * time.Second

// NormalizeDelegateQueueTimeout 是排队上限的唯一归一化点：≤0（没配 / 配置侧钳过的负数）
// 折叠成 DefaultDelegateQueueTimeout。与 NormalizeMaxExitPayloadBytes 同一套约定 ——
// 判据写在函数内部而不是调用点，调用点有一堆，漏一处就是"那一处的队列无限等"。
// 注意与 delegate_total_timeout 的 0 语义不同：那边 0 = 不限，这边 0 = 取默认。
func NormalizeDelegateQueueTimeout(d time.Duration) time.Duration {
	if d <= 0 {
		return DefaultDelegateQueueTimeout
	}
	return d
}

// delegateQueueTimeoutError 是"排队等槽超时"的可读错误：它经 toolErr 通道变成一条
// `Error: ...` 的 tool 结果回给模型，所以文案必须自带下一步动作。
//
// 旧的结尾是 "retry later or lower parallelism"，那是一个循环的入口：模型没有去重，
// 看到"重试"就原样再发一次同一个委派，于是池子一满就变成"每一发都跑到超时"，现场确有此形态。
// 现在改成"这次没起子 Agent，用已有结果推进"——"lower parallelism" 对模型也不是可执行动作
// （那是 [agent] max_parallel_delegations，得人改配置）。
type delegateQueueTimeoutError struct {
	waited   time.Duration
	parallel int
}

func (e *delegateQueueTimeoutError) Error() string {
	return fmt.Sprintf(
		"delegate queue timeout: waited %s for a free delegation slot (max_parallel_delegations=%d); "+
			"this call was NOT executed and no sub-agent was started. "+
			"Continue with the results you already have (finish with plain text or agent_exit), "+
			"or delegate a different agent only if you can make progress without the result of this one.",
		e.waited.Round(time.Millisecond), e.parallel)
}

// Waited 是这次排队的实际等待时长（诊断用；文案里的数字与它同源）。
func (e *delegateQueueTimeoutError) Waited() time.Duration { return e.waited }
