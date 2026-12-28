package agents

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"yagent/internal/agents/director"
	"yagent/internal/llm"
	"yagent/internal/tools"
)

// 委派槽排队：池子满时 delegate_* 调用要么等到格子，要么在 delegate_queue_timeout 到点时
// 带着一条可执行的错误回模型（此前是无限等，界面与模型都只看到"卡住"）。
// 等待期间每 delegateQueueHeartbeatInterval 发一条 status_update(phase=delegate_queue)，
// 时间线那一行据此显示「等待委派槽 Ns」。
//
// 全部用例都把心跳间隔调到毫秒级（delegateQueueHeartbeatInterval 是 var 就是为了这个），
// 不靠 time.Sleep 等真实超时；"格子何时让出来"用 onWait 回调在等待循环里触发，确定性。

func shrinkDelegateQueueHeartbeat(t *testing.T, d time.Duration) {
	t.Helper()
	old := delegateQueueHeartbeatInterval
	delegateQueueHeartbeatInterval = d
	t.Cleanup(func() { delegateQueueHeartbeatInterval = old })
}

func TestNormalizeDelegateQueueTimeout(t *testing.T) {
	cases := []struct {
		name string
		in   time.Duration
		want time.Duration
	}{
		{"没配 → 默认", 0, DefaultDelegateQueueTimeout},
		{"负数（配置侧钳过）→ 默认", -time.Minute, DefaultDelegateQueueTimeout},
		{"配了就用配的", 3 * time.Minute, 3 * time.Minute},
	}
	for _, tc := range cases {
		if got := NormalizeDelegateQueueTimeout(tc.in); got != tc.want {
			t.Errorf("%s: NormalizeDelegateQueueTimeout(%v) = %v, want %v", tc.name, tc.in, got, tc.want)
		}
	}
	if DefaultDelegateQueueTimeout != 10*time.Minute {
		t.Errorf("默认排队上限 = %v, want 10m（与 [llm] timeout 默认值同量级）", DefaultDelegateQueueTimeout)
	}
}

// 池子占满 + 超时：错误文案必须自带下一步动作，且**不能**动别人占着的格子。
// 文案同时不许出现诱导重发的措辞 —— 旧的结尾 "retry later or lower parallelism" 会让模型
// 原样重发同一发委派（它没有去重），池子一满就变成"每一发都跑到超时"的循环。
func TestAcquireDelegateSlot_TimeoutReturnsReadableError(t *testing.T) {
	pool := make(chan struct{}, 1)
	pool <- struct{}{} // 有人在跑

	release, err := acquireDelegateSlot(context.Background(), pool, 20*time.Millisecond, nil)
	if err == nil {
		t.Fatal("池子满且超时了还拿到了格子")
	}
	if release != nil {
		t.Error("超时不该返回释放函数（释放一个从未取得的格子会吃掉别人的）")
	}
	// 有用的诊断信息一个都不能丢：等多久 + 槽位上限；外加"这次没起子 Agent"。
	for _, want := range []string{
		"delegate queue timeout",
		"waited ",
		"max_parallel_delegations=1",
		"no sub-agent was started",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误文案缺 %q：%q", want, err.Error())
		}
	}
	lower := strings.ToLower(err.Error())
	for _, banned := range []string{"retry", "try again", "later", "lower parallelism"} {
		if strings.Contains(lower, banned) {
			t.Errorf("错误文案含诱导重发的措辞 %q：%q", banned, err.Error())
		}
	}
	var qe *delegateQueueTimeoutError
	if !errors.As(err, &qe) {
		t.Fatalf("错误类型 = %T, want *delegateQueueTimeoutError", err)
	}
	if qe.Waited() < 20*time.Millisecond {
		t.Errorf("Waited() = %v, want ≥ 20ms（没等满上限就放弃了）", qe.Waited())
	}
	// 超时只让排队者失败：正在跑的那一发继续占着格子。
	select {
	case <-pool:
	default:
		t.Fatal("排队超时把别人占着的格子吃掉了")
	}
}

// 等待期间心跳按间隔回调，且报出来的已等待时长单调递增。
func TestAcquireDelegateSlot_HeartbeatDuringWait(t *testing.T) {
	shrinkDelegateQueueHeartbeat(t, 5*time.Millisecond)

	pool := make(chan struct{}, 1)
	pool <- struct{}{}

	var mu sync.Mutex
	var waits []time.Duration
	_, err := acquireDelegateSlot(context.Background(), pool, 40*time.Millisecond, func(waited time.Duration) {
		mu.Lock()
		waits = append(waits, waited)
		mu.Unlock()
	})
	if err == nil {
		t.Fatal("池子一直满着却拿到了格子")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(waits) == 0 {
		t.Fatal("等待期间一次心跳都没发（界面在整段排队里完全静默）")
	}
	for i := 1; i < len(waits); i++ {
		if waits[i] < waits[i-1] {
			t.Errorf("心跳里的已等待时长不是递增的: %v", waits)
		}
	}
}

// 格子让出来之后排队者必须真的拿到它（超时是上限，不是"到了就失败"）。
// "何时让出来"由 onWait 回调在等待循环内触发 —— 不引 goroutine，也就没有时序抖动。
func TestAcquireDelegateSlot_SucceedsWhenSlotFrees(t *testing.T) {
	shrinkDelegateQueueHeartbeat(t, 2*time.Millisecond)

	pool := make(chan struct{}, 1)
	pool <- struct{}{} // 有人在跑

	var once sync.Once
	release, err := acquireDelegateSlot(context.Background(), pool, 5*time.Second, func(time.Duration) {
		once.Do(func() { <-pool }) // 模拟"正在跑的那一发结束、把格子让出来"
	})
	if err != nil {
		t.Fatalf("格子让出来了却还是失败: %v", err)
	}
	if release == nil {
		t.Fatal("拿到格子却没有释放函数")
	}
	if got := len(pool); got != 1 {
		t.Fatalf("拿到格子后池子里的令牌数 = %d, want 1", got)
	}
	release()
	if got := len(pool); got != 0 {
		t.Fatalf("释放后池子里的令牌数 = %d, want 0（释放函数没把格子还回去）", got)
	}
}

// ctx 已取消时立刻返回 ctx 的错误，不做无谓等待。
func TestAcquireDelegateSlot_ContextCancelReturnsCtxErr(t *testing.T) {
	pool := make(chan struct{}, 1)
	pool <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := acquireDelegateSlot(ctx, pool, time.Second, nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// recordingPublisher 记下 (事件名, payload, from)：心跳的 from 与 payload 键名都要能被断言。
type recordingPublisher struct {
	mu     sync.Mutex
	events []recordedEvent
}

type recordedEvent struct {
	evType  string
	content map[string]interface{}
	from    string
}

func (p *recordingPublisher) Publish(evType string, content interface{}, from string) error {
	m, _ := content.(map[string]interface{})
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, recordedEvent{evType: evType, content: m, from: from})
	return nil
}

func (p *recordingPublisher) PublishWithMetadata(evType string, content interface{}, from string, _ map[string]interface{}) error {
	return p.Publish(evType, content, from)
}

func (p *recordingPublisher) byType(evType string) []recordedEvent {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []recordedEvent
	for _, e := range p.events {
		if e.evType == evType {
			out = append(out, e)
		}
	}
	return out
}

// Director 侧的排队路径：池子满时 delegate_* 调用在排队期间发 status_update(phase=delegate_queue)，
// 超时后把可读错误交回（planner 会把它折成一条 `Error: ...` 的 tool 结果给模型）。
func TestDirectorDelegateCall_QueueHeartbeatAndTimeout(t *testing.T) {
	shrinkDelegateQueueHeartbeat(t, 3*time.Millisecond)

	adapter := tools.NewAdapter("delegate_alpha", "mock delegate", func(context.Context, map[string]interface{}) (interface{}, error) {
		t.Error("池子满时不该执行到工具本体")
		return "ok", nil
	}).WithReadOnly(true)

	pub := &recordingPublisher{}
	agent := &DirectorAgent{
		BaseAgent:                BaseAgent{Publisher: pub},
		surface:                  tools.NewSurfaceFromAdapters("test-agent", adapter),
		maxParallelReadOnlyTools: NormalizeMaxParallelReadOnlyTools(4),
		maxParallelDelegations:   1,
		delegateQueueTimeout:     30 * time.Millisecond,
	}
	runner := newDirectorToolRunner(agent, &director.RunState{MaxSteps: 2})
	runner.delegateSem <- struct{}{} // 占满这一轮的委派池（等价于"已有一发在跑"）
	defer func() { <-runner.delegateSem }()

	_, err := runner.Call(context.Background(), "delegate_alpha", `{}`, "call_del_1")
	if err == nil {
		t.Fatal("池子满 + 排队超时，Call 却成功了")
	}
	if !strings.Contains(err.Error(), "delegate queue timeout") {
		t.Errorf("错误文案 = %q, want 含 delegate queue timeout", err.Error())
	}

	statuses := pub.byType(llm.StatusUpdateEventType)
	if len(statuses) == 0 {
		t.Fatal("排队期间没发过 status_update（时间线上那一行会一直是死的 running）")
	}
	ev := statuses[0]
	if ev.from != "director" {
		t.Errorf("from = %q, want director", ev.from)
	}
	if ev.content["phase"] != llm.DelegateQueueProgressPhase {
		t.Errorf("phase = %v, want %q", ev.content["phase"], llm.DelegateQueueProgressPhase)
	}
	if ev.content["agent"] != "alpha" {
		t.Errorf("agent = %v, want alpha（目标 Agent 名，去掉 delegate_ 前缀）", ev.content["agent"])
	}
	if ev.content["tool"] != "delegate_alpha" {
		t.Errorf("tool = %v, want delegate_alpha", ev.content["tool"])
	}
	if _, ok := ev.content["waited_ms"].(int64); !ok {
		t.Errorf("waited_ms 类型 = %T, want int64", ev.content["waited_ms"])
	}
}
