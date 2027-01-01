package tui

//

import (
	"context"
	"testing"
	"time"

	"yagent/internal/http"
	"yagent/internal/supervise"
)

func TestStopTaskBackgroundStopsMembersBeforeDraining(t *testing.T) {
	ctx, cancel := http.NewTaskContext(0)
	defer cancel()
	task := &http.Task{ID: "order", Context: ctx}

	stop := make(chan struct{})
	ticker := time.NewTicker(time.Hour)
	exited := make(chan struct{})

	supervise.From(ctx).Go("tui/periodic-save", func(context.Context) {
		<-stop
		close(exited)
	})

	start := time.Now()
	stopTaskBackground(task, stop, ticker)
	elapsed := time.Since(start)

	select {
	case <-exited:
	default:
		t.Error("收尾没有把周期保存的成员停下来")
	}
	if elapsed > 500*time.Millisecond {
		t.Errorf("收尾花了 %v，want <500ms —— drain 跑在 close(stop) 之前了，"+
			"于是每次任务结束都白等一整个 Drain 预算", elapsed)
	}
}

func TestEachTaskGetsItsOwnDomain(t *testing.T) {
	ctxA, cancelA := http.NewTaskContext(0)
	defer cancelA()
	ctxB, cancelB := http.NewTaskContext(0)
	defer cancelB()

	block := make(chan struct{})
	supervise.From(ctxA).Go("tui/periodic-save", func(context.Context) { <-block })

	leaked := supervise.From(ctxB).Drain(50 * time.Millisecond)
	if len(leaked) != 0 {
		t.Errorf("B 的收尾看见了 A 的成员: %v", leaked)
	}
	close(block)
	if leaked := supervise.From(ctxA).Drain(2 * time.Second); len(leaked) != 0 {
		t.Errorf("A 的收尾没等到自己的成员: %v", leaked)
	}
}
