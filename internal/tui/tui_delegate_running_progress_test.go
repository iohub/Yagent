package tui

import (
	"strings"
	"testing"
	"time"

	"yagent/internal/llm"
	"yagent/internal/messaging"
)

func delegateStartedEvent(agent, tool, delegationID string) *messaging.MessageEvent {
	return buildEvent(llm.DelegateStartedEventType, "director",
		llm.DelegateStartedPayload(agent, tool, delegationID, 128))
}

func delegateFinishedEvent(agent, tool, delegationID string, duration time.Duration) *messaging.MessageEvent {
	return buildEvent(llm.DelegateFinishedEventType, "director",
		llm.DelegateFinishedPayload(agent, tool, delegationID, duration, 2048, llm.DelegateOutcomeSuccess, llm.DelegateStopKindUnknown))
}

func TestDelegateRunningStatusProgress(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	m.addTimelineEntry(runningDelegateEntry("delegate_devops"))

	beforeLogs := len(m.logEntries)
	_, cmd := m.Update(taskEventMsg{event: buildEvent(llm.StatusUpdateEventType, "director",
		llm.DelegateRunningStatusPayload("devops", "delegate_devops", 252*time.Second))})
	if cmd == nil {
		t.Error("delegate_running 心跳处理后必须重新挂上监听器")
	}
	if len(m.logEntries) != beforeLogs {
		t.Errorf("delegate_running 心跳落了日志行：%d → %d", beforeLogs, len(m.logEntries))
	}
	te := m.timelineEntries[0]
	if te.ProgressPhase != llm.DelegateRunningProgressPhase {
		t.Errorf("ProgressPhase = %q, want %q", te.ProgressPhase, llm.DelegateRunningProgressPhase)
	}
	if te.ProgressAgent != "devops" {
		t.Errorf("ProgressAgent = %q, want devops", te.ProgressAgent)
	}
	if m.timelineCacheKey != "" {
		t.Error("timelineCacheKey 没清空：时间线面板会继续吃旧缓存")
	}

	plain := stripANSI(renderTimelineRow(te, 120, false, nil))
	for _, want := range []string{"委派执行中", "agent=devops", "tool=delegate_devops", "已运行", "4m12s"} {
		if !strings.Contains(plain, want) {
			t.Errorf("委派执行中行缺 %q：%q", want, plain)
		}
	}

	m.Update(taskEventMsg{event: buildEvent(llm.StatusUpdateEventType, "director",
		llm.DelegateRunningStatusPayload("devops", "delegate_devops", 282*time.Second))})
	if len(m.timelineEntries) != 1 {
		t.Errorf("心跳新增了 timeline 条目：%d", len(m.timelineEntries))
	}
	if len(m.logEntries) != beforeLogs {
		t.Errorf("第二条心跳落了日志行：%d → %d", beforeLogs, len(m.logEntries))
	}
	if plain := stripANSI(renderTimelineRow(m.timelineEntries[0], 120, false, nil)); !strings.Contains(plain, "4m42s") {
		t.Errorf("第二条心跳没刷新已运行时间（want 4m42s）：%q", plain)
	}
}

func TestDelegateFinishedClearsRunningStatus(t *testing.T) {
	m := chromeTestModel(t, 120, 40)
	m.taskRunning = true
	first := runningDelegateEntry("delegate_devops")
	first.ID = "call_devops_1"
	second := runningDelegateEntry("delegate_devops")
	second.ID = "call_devops_2"
	m.addTimelineEntry(first)
	m.addTimelineEntry(second)

	beforeLogs := len(m.logEntries)
	m.Update(taskEventMsg{event: delegateStartedEvent("devops", "delegate_devops", "call_devops_1")})
	if got := first.ProgressPhase; got != llm.DelegateRunningProgressPhase {
		t.Fatalf("delegate_started 后 ProgressPhase = %q, want %q", got, llm.DelegateRunningProgressPhase)
	}
	if plain := stripANSI(renderTimelineRow(first, 120, false, nil)); !strings.Contains(plain, "委派执行中") {
		t.Fatalf("delegate_started 后行里没有执行中文案：%q", plain)
	}
	m.Update(taskEventMsg{event: buildEvent(llm.StatusUpdateEventType, "director",
		llm.DelegateRunningStatusPayload("devops", "delegate_devops", 10*time.Second))})
	if got := second.ProgressPhase; got != llm.DelegateRunningProgressPhase {
		t.Fatalf("第二条 ProgressPhase = %q, want %q", got, llm.DelegateRunningProgressPhase)
	}

	m.Update(taskEventMsg{event: delegateFinishedEvent("devops", "delegate_devops", "call_devops_1", 4*time.Minute)})

	if got := first.ProgressPhase; got != "" {
		t.Errorf("delegate_finished 后第一条 ProgressPhase = %q, want 空", got)
	}
	if got := first.ProgressAgent; got != "" {
		t.Errorf("delegate_finished 后第一条 ProgressAgent = %q, want 空", got)
	}
	if !first.ProgressSince.IsZero() {
		t.Errorf("delegate_finished 后第一条 ProgressSince 未清零：%v", first.ProgressSince)
	}
	if plain := stripANSI(renderTimelineRow(first, 120, false, nil)); strings.Contains(plain, "委派执行中") {
		t.Errorf("delegate_finished 后仍在显示执行中文案：%q", plain)
	}
	if got := second.ProgressPhase; got != llm.DelegateRunningProgressPhase {
		t.Errorf("另一个并行的同名委派被误清：ProgressPhase = %q, want %q", got, llm.DelegateRunningProgressPhase)
	}
	if len(m.logEntries) != beforeLogs {
		t.Errorf("委派生命周期事件落了日志行：%d → %d", beforeLogs, len(m.logEntries))
	}
	if m.timelineCacheKey != "" {
		t.Error("timelineCacheKey 没清空：时间线面板会继续吃旧缓存")
	}
}

func TestDelegateLifecycleEventsSubscribed(t *testing.T) {
	var _ messaging.MessageConsumer = (*tuiEventConsumer)(nil)

	d := messaging.NewDefaultMessageDispatcher()
	defer d.Shutdown()

	ch := make(chan *messaging.MessageEvent, 8)
	d.RegisterConsumer(&tuiEventConsumer{ch: ch})

	want := []struct {
		typ     string
		content interface{}
	}{
		{llm.DelegateStartedEventType, llm.DelegateStartedPayload("devops", "delegate_devops", "call_1", 64)},
		{llm.DelegateFinishedEventType, llm.DelegateFinishedPayload("devops", "delegate_devops", "call_1", 2*time.Second, 128, llm.DelegateOutcomeSuccess, llm.DelegateStopKindUnknown)},
	}
	for _, w := range want {
		if err := d.Publish(&messaging.Event{
			Type:      messaging.EventType(w.typ),
			Source:    "director",
			Content:   w.content,
			Timestamp: time.Now(),
		}); err != nil {
			t.Fatalf("Publish(%s) 失败：%v", w.typ, err)
		}
	}

	deadline := time.After(3 * time.Second)
	for _, w := range want {
		select {
		case ev := <-ch:
			if string(ev.Type) != w.typ {
				t.Fatalf("收到事件 %q，want %q（TUI 订阅不是全收？）", ev.Type, w.typ)
			}
			m, ok := ev.Content.(map[string]interface{})
			if !ok {
				t.Fatalf("%s 的 Content 不是 map：%T", w.typ, ev.Content)
			}
			if got := stringFromEventMap(m, "delegation_id"); got != "call_1" {
				t.Errorf("%s payload delegation_id = %q, want call_1", w.typ, got)
			}
		case <-deadline:
			t.Fatalf("3s 内没收到 %s：TUI 订阅把它过滤掉了", w.typ)
		}
	}
}
