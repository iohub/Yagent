package http

//

import (
	"context"
	"testing"
	"time"

	"yagent/internal/pause"
	"yagent/internal/steering"
	"yagent/internal/supervise"
)

func newPauseTask(tm *TaskManager, id, status string, withGate bool) *Task {
	ctx := context.Background()
	if withGate {
		ctx, _ = NewTaskContext(0)
	}
	task := &Task{
		ID:        id,
		Status:    status,
		Context:   ctx,
		UpdatedAt: time.Now(),
	}
	tm.AddTask(task)
	return task
}

func TestTaskContextCarriesSuperviseDomain(t *testing.T) {
	ctxA, cancelA := NewTaskContext(0)
	defer cancelA()
	ctxB, cancelB := NewTaskContext(0)
	defer cancelB()

	ga, gb := supervise.From(ctxA), supervise.From(ctxB)
	if ga == nil || ga == supervise.Root() {
		t.Fatalf("任务 ctx 必须自带并发域，实际拿到 %v", ga)
	}
	if ga == gb {
		t.Error("两条任务共用了同一条并发域")
	}

	done := make(chan struct{})
	ga.Go("http/periodic-save", func(context.Context) { <-done })
	leaked := ga.Drain(50 * time.Millisecond)
	if len(leaked) != 1 || leaked[0].Name != "http/periodic-save" {
		t.Errorf("Drain = %v, want 一条名为 http/periodic-save 的泄漏", leaked)
	}
	close(done)
	if leaked := ga.Drain(2 * time.Second); len(leaked) != 0 {
		t.Errorf("成员退出后 Drain 仍报泄漏: %v", leaked)
	}
	if leaked := gb.Drain(time.Second); len(leaked) != 0 {
		t.Errorf("B 域不该看见 A 的成员: %v", leaked)
	}
}

func TestTaskContextCarriesGate(t *testing.T) {
	ctx, cancel := NewTaskContext(0)
	defer cancel()

	gate := pause.From(ctx)
	if gate == nil {
		t.Fatal("NewTaskContext 返回的 ctx 上没有闸门")
	}
	task := &Task{ID: "t", Context: ctx}
	if task.Gate() != gate {
		t.Errorf("Task.Gate() = %p, want the same gate %p that is on the ctx", task.Gate(), gate)
	}

	task.Gate().Pause("/pause")
	if !gate.Paused() {
		t.Error("从 Task 按下的 Pause 没有反映到 ctx 上的闸门")
	}

	bare := &Task{ID: "bare", Context: context.Background()}
	if bare.Gate() != nil {
		t.Error("没有闸门的 ctx 必须读出 nil")
	}
	var nilTask *Task
	if nilTask.Gate() != nil {
		t.Error("nil Task 的 Gate() 必须返回 nil 而不是 panic")
	}
}

func TestTaskContextCarriesMailbox(t *testing.T) {
	ctx, cancel := NewTaskContext(0)
	defer cancel()

	mb := steering.From(ctx)
	if mb == nil {
		t.Fatal("NewTaskContext 返回的 ctx 上没有 steering 邮箱")
	}

	task := &Task{ID: "steer", Context: ctx}
	posted, err := steering.From(task.Context).Post("别改代码，只做只读分析", "http")
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	if posted.Seq != 1 {
		t.Errorf("第一条 steering 的 Seq = %d, 要 1", posted.Seq)
	}
	got := mb.Since(0)
	if len(got) != 1 || got[0].Text != "别改代码，只做只读分析" || got[0].Source != "http" {
		t.Fatalf("Since(0) = %+v, 要一条 http 来源的 steering", got)
	}
	if n := mb.Pending(0); n != 1 {
		t.Errorf("Pending(0) = %d, 要 1", n)
	}

	if steering.From(context.Background()) != nil {
		t.Error("没有邮箱的 ctx 必须读出 nil")
	}
}

func TestPauseTaskRefusesWhatItCannotDo(t *testing.T) {
	tm := NewTaskManager(nil, 0)

	if tm.PauseTask("ghost") {
		t.Error("PauseTask 对不存在的任务返回 true")
	}
	if tm.ContinueTask("ghost") {
		t.Error("ContinueTask 对不存在的任务返回 true")
	}

	noGate := newPauseTask(tm, "no-gate", TaskStatusRunning, false)
	if tm.PauseTask(noGate.ID) {
		t.Error("PauseTask 接受了没有闸门的任务")
	}
	if noGate.Status != TaskStatusRunning {
		t.Errorf("被拒绝的暂停把状态改成了 %q", noGate.Status)
	}
	if tm.ContinueTask(noGate.ID) {
		t.Error("ContinueTask 接受了没有闸门的任务")
	}

	done := newPauseTask(tm, "done", TaskStatusFinished, true)
	if tm.PauseTask(done.ID) {
		t.Error("PauseTask 接受了已结束的任务")
	}
	if tm.ContinueTask(done.ID) {
		t.Error("ContinueTask 接受了已结束的任务")
	}

	running := newPauseTask(tm, "running", TaskStatusRunning, true)
	if tm.ContinueTask(running.ID) {
		t.Error("ContinueTask 把没暂停过的任务报成了已继续")
	}
}

func TestPauseContinueRoundTrip(t *testing.T) {
	tm := NewTaskManager(nil, 0)
	task := newPauseTask(tm, "round-trip", TaskStatusRunning, true)
	gate := task.Gate()

	if !tm.PauseTask(task.ID) {
		t.Fatal("PauseTask 拒绝了一个运行中、带闸门的任务")
	}
	if task.Status != TaskStatusPaused {
		t.Errorf("Status = %q, want %q", task.Status, TaskStatusPaused)
	}
	if !gate.Paused() {
		t.Error("状态说已暂停，但 ctx 上的闸门没被按下")
	}
	if gate.Blocked() {
		t.Error("Blocked() 在按下瞬间就为真，UI 会显示已停住而实际上没有")
	}

	if !tm.PauseTask(task.ID) {
		t.Error("重复 PauseTask 返回 false")
	}
	if task.Status != TaskStatusPaused {
		t.Errorf("重复暂停后 Status = %q", task.Status)
	}

	if !tm.ContinueTask(task.ID) {
		t.Fatal("ContinueTask 拒绝了一个已暂停的任务")
	}
	if task.Status != TaskStatusRunning {
		t.Errorf("Status = %q, want %q", task.Status, TaskStatusRunning)
	}
	if gate.Paused() {
		t.Error("状态说在跑，但闸门还按着")
	}
	if tm.ContinueTask(task.ID) {
		t.Error("重复 ContinueTask 返回 true")
	}
}

func TestContinueRefusesCancelledWhilePaused(t *testing.T) {
	tm := NewTaskManager(nil, 0)
	task := newPauseTask(tm, "abandoned", TaskStatusRunning, true)
	gate := task.Gate()

	if !tm.PauseTask(task.ID) {
		t.Fatal("PauseTask 被拒绝")
	}

	tm.CancelTask(task.ID)
	if !gate.Paused() {
		t.Fatal("夹具失效：取消应当不碰闸门")
	}
	if tm.ContinueTask(task.ID) {
		t.Error("对已取消的任务返回已继续")
	}
	if task.Status != TaskStatusCancelled {
		t.Errorf("被拒绝的继续把状态改成了 %q", task.Status)
	}
}
