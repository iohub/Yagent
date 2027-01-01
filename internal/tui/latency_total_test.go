package tui

import (
	"testing"
	"time"

	"yagent/internal/http"
)

func TestLatencyMarkTaskStartedResetsPerTask(t *testing.T) {
	m := newTestModel()
	first := time.Now().Add(-time.Hour)
	m.latency.taskStart = first
	m.latency.endedAt = first.Add(90 * time.Second)
	m.latency.paused = 30 * time.Second

	m.markTaskStarted()

	if m.latency.taskStart.Equal(first) {
		t.Error("第二次提交没有重算起点 —— 两次任务之间的空闲会被算进工作量")
	}
	if !m.latency.endedAt.IsZero() {
		t.Errorf("结束后仍留着上一次的定格时刻：endedAt=%v", m.latency.endedAt)
	}
	if m.latency.paused != 0 {
		t.Errorf("上一任务的暂停累计没有清零：%v", m.latency.paused)
	}
	if !m.taskStarted {
		t.Error("markTaskStarted 没有置起 taskStarted（输入框边框色依赖它）")
	}
	if got := m.latency.elapsed(time.Now()); got > time.Second {
		t.Errorf("刚起点的 total = %v, want ≈0", got)
	}
}

func TestLatencyPauseDoesNotAdvanceTotal(t *testing.T) {
	m := newTestModel()
	task := gatedTask(http.TaskStatusRunning)
	m.currentTask = task
	m.taskRunning = true
	base := time.Now()
	m.latency.taskStart = base

	m.accountPause(base)
	if !m.latency.pauseStart.IsZero() || m.latency.paused != 0 {
		t.Errorf("未暂停却被记账：pauseStart=%v paused=%v", m.latency.pauseStart, m.latency.paused)
	}

	task.Gate().Pause("test")
	m.accountPause(base)
	if m.latency.paused != 0 || !m.latency.pauseStart.IsZero() {
		t.Errorf("PAUSING 被当成了暂停：paused=%v pauseStart=%v", m.latency.paused, m.latency.pauseStart)
	}

	parked := parkOnGate(task.Gate())
	waitFor(t, "循环停在闸门上", func() bool { return task.Gate().Blocked() })

	m.accountPause(base.Add(10 * time.Second))
	if got := m.latency.elapsed(base.Add(30 * time.Second)); got != 10*time.Second {
		t.Errorf("停着 20 秒后 total = %v, want 10s（只该算停住之前那 10 秒）", got)
	}

	task.Gate().Resume()
	select {
	case err := <-parked:
		if err != nil {
			t.Errorf("放开闸门后 Wait 返回错误：%v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("闸门没放开")
	}
	m.accountPause(base.Add(30 * time.Second))
	if m.latency.paused != 20*time.Second {
		t.Errorf("暂停累计 = %v, want 20s", m.latency.paused)
	}
	if !m.latency.pauseStart.IsZero() {
		t.Errorf("恢复后还留着开区间：%v", m.latency.pauseStart)
	}
	if got := m.latency.elapsed(base.Add(40 * time.Second)); got != 20*time.Second {
		t.Errorf("恢复后再跑 10 秒，total = %v, want 20s", got)
	}
}

func TestLatencyTickAccountsForPause(t *testing.T) {
	m := newTestModel()
	task := gatedTask(http.TaskStatusRunning)
	m.currentTask = task
	m.taskRunning = true
	m.latency.taskStart = time.Now().Add(-time.Minute)

	task.Gate().Pause("test")
	parked := parkOnGate(task.Gate())
	waitFor(t, "循环停在闸门上", func() bool { return task.Gate().Blocked() })

	m.Update(tickMsg{})
	if m.latency.pauseStart.IsZero() {
		t.Error("tick 没有结算暂停状态（accountPause 没接进 handleTickMsg，或接在早退之后）")
	}

	task.Gate().Resume()
	<-parked
}

func TestLatencyTotalFreezesOnTaskComplete(t *testing.T) {
	m := chromeTestModel(t, 140, 40)
	m.taskRunning = true
	m.latency.taskStart = time.Now().Add(-30 * time.Second)

	if _, cmd := m.Update(taskCompleteMsg{taskID: "t", result: "done"}); cmd != nil {
		t.Logf("taskCompleteMsg 返回了 cmd（非预期但不致命），继续断言定格")
	}
	if m.latency.endedAt.IsZero() {
		t.Fatal("收尾没有把 total 定格（freezeTotal 没接进 handleTaskCompleteMsg）")
	}
	first := m.latency.elapsed(time.Now().Add(time.Hour))
	second := m.latency.elapsed(time.Now().Add(2 * time.Hour))
	if first != second {
		t.Errorf("定格之后还在增长：%v → %v", first, second)
	}
	if first < 29*time.Second || first > 2*time.Minute {
		t.Errorf("定格的 total = %v, want ≈30s", first)
	}
}

func TestLatencyClearSessionDropsTotal(t *testing.T) {
	m := chromeTestModel(t, 140, 40)
	testLang(t)
	m.initSessionTabs()
	m.latency.taskStart = time.Now()
	m.latency.observe(latencySample{id: "r", label: "read_file", dur: time.Second,
		ts: time.Now(), agent: "Coding"})

	m.clearCurrentSession()

	if !m.latency.taskStart.IsZero() {
		t.Error("清空会话后 total 还在从旧起点计时")
	}
	if len(m.latency.samples) != 0 {
		t.Errorf("清空会话后窗口还有 %d 条样本", len(m.latency.samples))
	}
}
