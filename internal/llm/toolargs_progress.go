package llm

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"yagent/internal/supervise"
)

// ToolArgsProgress 把 CallOptions.OnToolArgsDelta 的字节增量聚成一个可查询的计数器。
//
// 它解决的病：模型生成一条超长工具参数（agent_exit 的整份正文等）时 StreamHandler
// 一片正文都收不到，界面上长时间毫无动静，看起来与卡死一样。
//
// Add 的签名与 OnToolArgsDelta 同形，可以直接当回调挂上去。
type ToolArgsProgress struct {
	total atomic.Int64
}

// Add 累加一片新增字节（<= 0 的分片忽略）。它跑在读流的 goroutine 上，只做一次原子加。
func (p *ToolArgsProgress) Add(_ int, deltaBytes int) {
	if p != nil && deltaBytes > 0 {
		p.total.Add(int64(deltaBytes))
	}
}

// Bytes 返回累计字节数。
func (p *ToolArgsProgress) Bytes() int64 {
	if p == nil {
		return 0
	}
	return p.total.Load()
}

// ToolArgsProgressEventType 是工具参数进度上报用的事件名 —— 复用既有的 status_update，
// 不新造协议类型（它此前全仓无发布者）。发布侧与 TUI 的消费分支共用这一个常量；
// 事件名本身与其它 status_update 共用一个词（StatusUpdateEventType，见
// delegate_queue_progress.go），按 payload 里的 phase 区分。
const ToolArgsProgressEventType = StatusUpdateEventType

// ToolArgsProgressPhase 是 status_update payload 里区分"工具参数进度"与其它 status_update
// 的判据：只有 phase 等于它的那条才落进度，其余一律忽略。
const ToolArgsProgressPhase = "tool_args"

// StartToolArgsProgress 起一条每 interval 上报一次的 goroutine：每次 tick 只要累计字节
// 大于 0 就调 report(累计字节, 从调用起的耗时)。
//
// report == nil 或 interval <= 0 时不起 goroutine（返回空 stop）：没有收件人就没有上报的
// 意义，而 time.NewTicker 对非正间隔直接 panic。
//
// stop 幂等，并**等那条 goroutine 退出**——调用方直接 defer 或紧跟 GenerateContent 调用。
// 间隔写成参数而不是常量：测试要能把它调小，否则一条用例就得等满 2 秒。
func StartToolArgsProgress(ctx context.Context, interval time.Duration, report func(bytes int64, elapsed time.Duration)) (*ToolArgsProgress, func()) {
	p := &ToolArgsProgress{}
	if report == nil || interval <= 0 {
		return p, func() {}
	}
	start := time.Now()
	stopped := make(chan struct{})
	done := make(chan struct{})
	var once sync.Once
	supervise.From(ctx).Go("llm/toolargs-progress", func(ctx context.Context) {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stopped:
				return
			// ctx 取消也要退：调用方在 panic / 提前 return 的那条路上不会走到 stop，
			// 没有这一支那条 goroutine 会一直发到任务结束。
			case <-ctx.Done():
				return
			case <-ticker.C:
				if n := p.total.Load(); n > 0 {
					report(n, time.Since(start))
				}
			}
		}
	})
	return p, func() {
		once.Do(func() { close(stopped) })
		<-done
	}
}

// StartToolArgsStatusUpdate 是 StartToolArgsProgress 的"直接把进度 publish 出去"版本，
// 参数生成期间每 interval 发一条 status_update：
//
//	{"phase":"tool_args","bytes":<累计字节>,"elapsed_ms":<耗时>,"agent":<Agent 名>}
//
// payload 形状只在这里写一份：父 Agent 与 Director 两处各抄一份必然漂走。
// publish 为 nil 或 opts 为 nil 时不做任何事并返回空 stop（Director 侧的 Publisher 可以是 nil）。
//
// 返回值是幂等的 stop：停掉 goroutine，并把 opts.OnToolArgsDelta 摘回 nil —— opts 在多步
// 之间复用，留着它会让下一步的回调写进一个已经没人读的计数器。
func StartToolArgsStatusUpdate(ctx context.Context, opts *CallOptions, interval time.Duration, agentName string, publish func(payload map[string]interface{})) func() {
	if opts == nil || publish == nil {
		return func() {}
	}
	progress, stop := StartToolArgsProgress(ctx, interval, func(bytes int64, elapsed time.Duration) {
		publish(map[string]interface{}{
			"phase":      ToolArgsProgressPhase,
			"bytes":      bytes,
			"elapsed_ms": elapsed.Milliseconds(),
			"agent":      agentName,
		})
	})
	opts.OnToolArgsDelta = progress.Add
	return func() {
		stop()
		opts.OnToolArgsDelta = nil
	}
}
