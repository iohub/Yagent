package messaging

import (
	"sync/atomic"
	"time"
)

// publisherCore 是"一次任务"共享的那一份：dispatcher 会在每个新任务被换一次
// （IntegrateMessaging），而 Publish 从各条 goroutine 上读它。
// 用 atomic.Pointer 而不是普通字段：换的是指针，读的永远是完整值。
type publisherCore struct {
	dispatcher atomic.Pointer[MessageDispatcher]
	// traceID 是一次 task 的 trace 坐标（遥测的 trace_id，#8）：挂在 core 上而不是视图上，
	// 因为它是 task 级、不是委派级 —— 同一个 core 的 ForDelegation 视图（子 Agent 循环）
	// 自动继承同一条 trace，不用每个视图再绑一次。
	traceID atomic.Pointer[string]
}

// MessagePublisher 消息发布者。
//
// 委派坐标不是逐个调用点传的，而是 ForDelegation 绑定一次、整条循环都带着：
// 并行委派下 Source（Agent 名）不再唯一，两个 Coding 同时输出会把两股流粘成一段文字，
// 而"忘了在一处传 delegation_id"的表现正是那种没人能解释的"界面少了字"。
// 绑定的视图与母体**共享同一个 core** —— 否则任务换了 dispatcher，
// 已经绑定的那份还发往旧的 dispatcher。
type MessagePublisher struct {
	core         *publisherCore
	delegationID string
}

// NewMessagePublisher 创建新的消息发布者
func NewMessagePublisher(dispatcher *MessageDispatcher) *MessagePublisher {
	core := &publisherCore{}
	if dispatcher != nil {
		core.dispatcher.Store(dispatcher)
	}
	return &MessagePublisher{core: core}
}

// SetDispatcher 更新内部 dispatcher 引用，用于在 Publisher 创建后切换 dispatcher。
// 所有 ForDelegation 出来的视图一起生效（共享 core）。
func (p *MessagePublisher) SetDispatcher(dispatcher *MessageDispatcher) {
	if p == nil || p.core == nil {
		return
	}
	p.core.dispatcher.Store(dispatcher)
}

// ForDelegation 返回一个绑定到某一次委派的发布者视图；delegationID 为空时返回自己。
func (p *MessagePublisher) ForDelegation(delegationID string) *MessagePublisher {
	if p == nil || delegationID == "" {
		return p
	}
	return &MessagePublisher{core: p.core, delegationID: delegationID}
}

// SetTraceID 记下这次 task 的 trace 坐标（调用方给 telemetry.TraceID(ctx)），
// 之后这个 publisher（含它 ForDelegation 出来的所有视图）发的事件都自动盖同一个 trace_id。
//
// 与委派坐标同一个理由：坐标不该由每个 publish 调用点各自记得传，漏一处就是一条
// 「断在中间」的 trace。空值直接忽略 —— 遥测 off / ctx 上没有 span 时 TraceID 返回空串，
// 那时候的"正确行为"是保持原样（可能早先已经绑过），不是把已有坐标擦掉。
//
// 不改既有签名：EventBus 窄接口还是两个 Publish 方法，绑定走能力断言
// （见 agents/director 的 Planner.Run），所以 5 个测试 mock 一行都不用改。
func (p *MessagePublisher) SetTraceID(traceID string) {
	if p == nil || p.core == nil || traceID == "" {
		return
	}
	p.core.traceID.Store(&traceID)
}

// Publish 发布消息（新接口，返回 error）
func (p *MessagePublisher) Publish(eventType string, content interface{}, from string) error {
	return p.publish(eventType, content, from, nil)
}

// PublishWithMetadata 发布带元数据的消息
func (p *MessagePublisher) PublishWithMetadata(eventType string, content interface{}, from string, metadata map[string]interface{}) error {
	return p.publish(eventType, content, from, metadata)
}

// publish 是所有对外的发布口的唯一落点：序号之外的两个坐标（delegation / trace）在这里
// 一起盖上，所以新增一种事件类型不可能"忘记带委派坐标"或"忘记带 trace"。
func (p *MessagePublisher) publish(eventType string, content interface{}, from string, metadata map[string]interface{}) error {
	if p == nil || p.core == nil {
		return nil
	}
	d := p.core.dispatcher.Load()
	if d == nil {
		return nil
	}
	// trace_id：遥测 off / 没绑过时为空串 —— Event.TraceID 的零值，与从前完全一致。
	var traceID string
	if tp := p.core.traceID.Load(); tp != nil {
		traceID = *tp
	}
	return d.Publish(&Event{
		Type:         EventType(eventType),
		Source:       from,
		Content:      content,
		Timestamp:    time.Now(),
		Metadata:     metadata,
		DelegationID: p.delegationID,
		TraceID:      traceID,
	})
}
