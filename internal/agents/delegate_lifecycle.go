package agents

import (
	"context"
	"sync"
	"time"

	"yagent/internal/config"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/supervise"
)

// 这一文件是「委派拿到并发槽之后」的可观测性（P1-B）：生命周期事件
// （delegate_started / delegate_finished）与执行期心跳（status_update
// phase=delegate_running）。
//
// 在此之前，排队期有 delegate_queue 心跳（concurrency.go），而拿到槽位之后到子 Agent
// 自己发出第一条 model_info 之间**一条事件都没有**：现场那次 725 秒 rollout 空档就是
// 这么来的 —— 事后取证时只能靠"什么都没有"猜它是卡死了还是在正常干活。
//
// payload 形状不在这里写（唯一出处在 internal/llm/delegate_lifecycle.go）：发布侧与
// 消费侧各抄一份键名，改一边另一边就静默失效。

// delegateRunningHeartbeatInterval 是执行期心跳（status_update phase=delegate_running）
// 的间隔。与排队心跳 delegateQueueHeartbeatInterval 同值 30s：两段是同一条时间线上的
// 相邻段，间隔不同只会让"多久没动才算卡"这件事有两套答案。
// 写成 var 只为让测试把它调小（否则一条用例要等 30 秒）；≤0 = 关闭心跳。
var delegateRunningHeartbeatInterval = 30 * time.Second

// startDelegateRunningHeartbeat 在执行期每 interval 发一条
// status_update(phase=delegate_running)。返回的函数停掉它并**等那条 goroutine 真的退出**
// （调用方直接 defer；多次调用幂等）。
//
// 停不下来比不发更糟：泄漏的 ticker 会在委派结束之后继续往事件流里灌 delegate_running，
// 时间线上那一行就永远不结束。所以停止走 once + done 通道，且 stop（带 <-done）返回之后
// 保证不再发；panic 展开路径同样经 defer 走到 stop（见 directorToolRunner.Call）。
func startDelegateRunningHeartbeat(ctx context.Context, pub EventBus, agent, tool string, interval time.Duration) func() {
	noop := func() {}
	// 两个守卫都必须写在起 goroutine 之前：pub == nil 是降级装配/测试，interval ≤ 0 是
	// 明确的"关掉心跳"语义（与 startToolHeartbeat 同一套约定），而 time.NewTicker 对
	// 非正间隔直接 panic。
	if pub == nil || interval <= 0 {
		return noop
	}
	start := time.Now()
	stopped := make(chan struct{})
	done := make(chan struct{})
	var once sync.Once
	supervise.From(ctx).Go("agents/delegate-heartbeat", func(context.Context) {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stopped:
				return
			case <-ticker.C:
				// Publisher 是线程安全的（MessagePublisher → MessageDispatcher：seq 原子、
				// 广播用 RLock 快照），并行工具批本来就同时在发；这里多一条心跳 goroutine
				// 不引入新的并发前提。
				_ = pub.Publish(llm.StatusUpdateEventType,
					llm.DelegateRunningStatusPayload(agent, tool, time.Since(start)), "director")
			}
		}
	})
	return func() {
		once.Do(func() { close(stopped) })
		<-done
	}
}

// resolveDelegateTotalTimeout 是 [agent] delegate_total_timeout 从**配置面到运行值**的
// 唯一解析点（三态，与 internal/config 的 validate 一一对应）：
//
//	<0  → 显式禁用总上限：折成 0（activity.WithIdleTimeout 只在 TotalTimeout>0 时才装
//	      总预算，0 就是"不限"）。负数这个哨兵只活在配置面上，运行侧不认它。
//	>0  → 用配置值。
//	==0 → 没配：回填 config.DefaultDelegateTotalTimeout（20m）。不能是"不限"——执行期有
//	      activity 心跳，idle 看门狗会被一直续期、永不触发，不设总上限的话一个不收尾的
//	      子 Agent 能无限占着一格并发槽。
func resolveDelegateTotalTimeout(configured time.Duration) time.Duration {
	switch {
	case configured < 0:
		return 0
	case configured > 0:
		return configured
	default:
		return config.DefaultDelegateTotalTimeout
	}
}

// emitDelegateStarted 发 delegate_started（+ rollout event_msg）。
func (r *directorToolRunner) emitDelegateStarted(target, tool, callID string, argsBytes int) {
	r.emitDelegateLifecycleEvent(llm.DelegateStartedEventType,
		llm.DelegateStartedPayload(target, tool, callID, argsBytes))
}

// emitDelegateFinished 发 delegate_finished（+ rollout event_msg）。
func (r *directorToolRunner) emitDelegateFinished(target, tool, callID string, elapsed time.Duration, resultBytes int, outcome, stopKind string) {
	r.emitDelegateLifecycleEvent(llm.DelegateFinishedEventType,
		llm.DelegateFinishedPayload(target, tool, callID, elapsed, resultBytes, outcome, stopKind))
}

// emitDelegateLifecycleEvent 是委派生命周期事件的唯一出口：一条事件总线消息 + 一条
// rollout event_msg。
//
// 为什么 rollout 也要写：事件流是"当下看得见"，rollout 文件是"事后查得到"，这两件事
// 在这次现场里失败的正是后者 —— 725 秒的窗口里文件是真空白。写的是同一份 payload，
// 不另立键名。心跳不落盘：30s 一条会把 rollout 的行数灌满，起止两条已经把那段窗口
// 框出来了。
func (r *directorToolRunner) emitDelegateLifecycleEvent(evType string, payload map[string]interface{}) {
	if a := r.agent; a != nil && a.Publisher != nil {
		_ = a.Publisher.Publish(evType, payload, "director")
	}
	if r.rollout != nil && r.rollout.Enabled() {
		_ = r.rollout.WriteEventMsg(memory.EventMsg{Type: evType, Info: payload})
	}
}
