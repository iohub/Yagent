package tui

import (
	"context"
	"syscall"
	"testing"
	"time"

	"yagent/internal/http"
	"yagent/internal/shutdown"
)

func TestSupersededTaskReleasesOldContext(t *testing.T) {
	m := chromeTestModel(t, 120, 40)

	oldCtx, oldCancel := context.WithCancel(context.Background())
	t.Cleanup(oldCancel)

	m.currentTask = &http.Task{
		ID:         "t1",
		Status:     "running",
		Context:    oldCtx,
		CancelFunc: oldCancel,
	}
	m.taskRunning = true
	m.taskCancelled = true

	updated, _ := m.Update(taskCompleteMsg{taskID: "t1"})
	m = updated.(*model)

	if oldCtx.Err() == nil {
		t.Error("被换掉的旧 ctx 还活着 —— CancelFunc 被直接覆盖了，这份 ctx 永远不会释放")
	}
	if m.currentTask == nil {
		t.Fatal("currentTask 被清空了，want 换成一份新 ctx")
	}
	if m.currentTask.Context == oldCtx {
		t.Error("没有换上新的 ctx")
	}
	if m.currentTask.Context.Err() != nil {
		t.Errorf("新 ctx 一上来就是死的：%v", m.currentTask.Context.Err())
	}
}

func TestCancelledTaskReplacementStaysUnderShutdownRoot(t *testing.T) {
	_, stopSignals := shutdown.Install(shutdown.Config{})
	t.Cleanup(stopSignals)

	m := chromeTestModel(t, 120, 40)
	oldCtx, oldCancel := context.WithCancel(shutdown.Root())
	t.Cleanup(oldCancel)
	m.currentTask = &http.Task{
		ID:         "t2",
		Status:     "running",
		Context:    oldCtx,
		CancelFunc: oldCancel,
	}
	m.taskRunning = true
	m.taskCancelled = true

	updated, _ := m.Update(taskCompleteMsg{taskID: "t2"})
	m = updated.(*model)
	replacement := m.currentTask.Context

	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatalf("发 SIGTERM 失败: %v", err)
	}
	select {
	case <-replacement.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("取消后重建的任务 ctx 不随信号结束：它没挂在 shutdown.Root() 上")
	}
}

func TestQuitCancelsTasksAcrossAllTabs(t *testing.T) {
	m := chromeTestModel(t, 120, 40)

	activeCtx, activeCancel := context.WithCancel(context.Background())
	defer activeCancel()
	m.currentTask = &http.Task{ID: "active", Status: "running", Context: activeCtx, CancelFunc: activeCancel}

	otherCtx, otherCancel := context.WithCancel(context.Background())
	defer otherCancel()
	m.sessionTabs = append(m.sessionTabs, &sessionTab{
		id: 99,
		currentTask: &http.Task{
			ID:         "other",
			Status:     "running",
			Context:    otherCtx,
			CancelFunc: otherCancel,
		},
	})

	m.cancelRunningTasksOnQuit()

	if activeCtx.Err() == nil {
		t.Error("活动 tab 的任务没被取消：FlushAll / yagent.Close 会跑在一个还在写的循环上")
	}
	if otherCtx.Err() == nil {
		t.Error("后台 tab 的任务没被取消：切走之后它就只存在于 tab 里")
	}
}
