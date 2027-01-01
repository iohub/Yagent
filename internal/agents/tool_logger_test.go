package agents

import (
	"os"
	"testing"
)

func currentToolLogFile() *os.File {
	toolLoggerMu.Lock()
	defer toolLoggerMu.Unlock()
	return toolLogFile
}

func assertFileClosed(t *testing.T, f *os.File) {
	t.Helper()
	if f == nil {
		t.Fatal("没有拿到上一个句柄（InitToolLogger 没打开文件）")
	}
	if _, err := f.Stat(); err == nil {
		t.Error("旧句柄仍然可用：InitToolLogger 覆盖 toolLogFile 前没有 Close")
	}
}

func TestInitToolLogger_ClosesPreviousHandle(t *testing.T) {
	if err := InitToolLogger(); err != nil {
		t.Fatalf("InitToolLogger: %v", err)
	}
	first := currentToolLogFile()
	if first == nil {
		t.Fatal("InitToolLogger 之后 toolLogFile 为 nil（文件没打开，后面无从断言泄漏）")
	}

	if err := InitToolLogger(); err != nil {
		t.Fatalf("second InitToolLogger: %v", err)
	}
	second := currentToolLogFile()
	if second == nil {
		t.Fatal("第二次 InitToolLogger 之后 toolLogFile 为 nil")
	}
	if second == first {
		t.Error("第二次 InitToolLogger 复用了同一个句柄对象（预期是重新打开）")
	}
	assertFileClosed(t, first)
	if _, err := second.Stat(); err != nil {
		t.Errorf("新句柄不可用：%v", err)
	}
}

func TestInitToolLogger_RepeatedCallsLeakNoHandles(t *testing.T) {
	if err := InitToolLogger(); err != nil {
		t.Fatalf("InitToolLogger: %v", err)
	}
	prev := currentToolLogFile()

	const rounds = 20
	for i := 0; i < rounds; i++ {
		if err := InitToolLogger(); err != nil {
			t.Fatalf("InitToolLogger #%d: %v", i+1, err)
		}
		cur := currentToolLogFile()
		if cur == nil {
			t.Fatalf("第 %d 次 InitToolLogger 之后 toolLogFile 为 nil", i+1)
		}
		assertFileClosed(t, prev)
		prev = cur
	}
	if _, err := prev.Stat(); err != nil {
		t.Errorf("最后一次打开的句柄不可用：%v", err)
	}
}
