package datamanager

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"yagent/internal/memory"
)

func TestFlushAllReleasesManagerLockBeforeIO(t *testing.T) {
	dm := newTestDataManager(t)
	shrinkDebounce(t, time.Hour)

	for _, id := range []string{"slow-task", "other-task"} {
		mem := memory.NewConversationMemory(32)
		mem.AddHumanMessage("payload for " + id)
		if err := dm.SaveTaskMemory(id, mem); err != nil {
			t.Fatalf("save %s: %v", id, err)
		}
	}

	var once sync.Once
	entered := make(chan struct{})
	release := make(chan struct{})
	prevHook := flushHook
	flushHook = func(path string) {
		if strings.HasSuffix(path, "slow-task.jsonl") {
			once.Do(func() { close(entered) })
			<-release
		}
	}
	t.Cleanup(func() {
		flushHook = prevHook
		once.Do(func() { close(release) })
	})

	flushAllDone := make(chan error, 1)
	go func() { flushAllDone <- dm.FlushAll() }()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("FlushAll 没走到那条慢写 —— 钩子或路径判据漂了，本用例没有钉住任何东西")
	}

	probe := make(chan error, 1)
	go func() {
		mem := memory.NewConversationMemory(32)
		mem.AddHumanMessage("third task arrives mid-flush")
		probe <- dm.SaveTaskMemory("third-task", mem)
	}()
	select {
	case err := <-probe:
		if err != nil {
			t.Fatalf("SaveTaskMemory(third-task): %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("FlushAll 把 dm.mu 压在 IO 底下 —— 别的任务连登记都进不来")
	}

	close(release)
	select {
	case err := <-flushAllDone:
		if err != nil {
			t.Errorf("FlushAll: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("放行之后 FlushAll 没有收尾")
	}

	for _, id := range []string{"slow-task", "other-task"} {
		if got := flushedLines(t, filepath.Join(dm.dataDir, id+".jsonl")); got < 1 {
			t.Errorf("%s 落盘 %d 行, want ≥1", id, got)
		}
	}
}

func TestFlushAllKeepsGoingAfterFirstFailure(t *testing.T) {
	dm := newTestDataManager(t)
	shrinkDebounce(t, time.Hour)

	for _, id := range []string{"broken-task", "healthy-task"} {
		mem := memory.NewConversationMemory(32)
		mem.AddHumanMessage("payload for " + id)
		if err := dm.SaveTaskMemory(id, mem); err != nil {
			t.Fatalf("save %s: %v", id, err)
		}
	}
	broken := filepath.Join(dm.dataDir, "broken-task.jsonl")
	if err := os.Mkdir(broken, 0o755); err != nil {
		t.Fatalf("mkdir to occupy the path: %v", err)
	}

	err := dm.FlushAll()
	if err == nil {
		t.Error("坏任务刷盘失败而 FlushAll 回报 nil")
	}
	if got := flushedLines(t, filepath.Join(dm.dataDir, "healthy-task.jsonl")); got < 1 {
		t.Errorf("healthy-task 落盘 %d 行, want ≥1 —— 第一条失败把剩下的也一起放弃了", got)
	}
}

func flushedLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatalf("read %s: %v", path, err)
	}
	return strings.Count(strings.TrimRight(string(data), "\n"), "\n") + 1
}
