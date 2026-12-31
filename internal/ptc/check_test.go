package ptc

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// validScript 是一份能过 L0–L5 的最小脚本：入口 main() -> None 且调用了 emit。
const validScript = "def main() -> None:\n    emit({\"ok\": True})\n"

func TestDefaultLimitsMatchDesign(t *testing.T) {
	d := DefaultLimits()
	if d.Timeout != 60*time.Second {
		t.Errorf("Timeout=%v，期望 60s", d.Timeout)
	}
	if d.MaxScriptBytes != 24576 || d.MaxLines != 800 || d.MaxToolCalls != 32 {
		t.Errorf("脚本/调用预算不对：%+v", d)
	}
	if d.MaxEmitBytes != 16384 || d.MaxResultBytes != 262144 {
		t.Errorf("emit/结果预算不对：%+v", d)
	}
	if d.MaxDiagnostics != 20 || d.MaxDiagBytes != 4096 || d.MaxCheckFailures != 5 {
		t.Errorf("诊断预算不对：%+v", d)
	}
	if d.MemoryLimitMB != 0 || d.Python != "python3" {
		t.Errorf("内存上限/Python 不对：%+v", d)
	}
}

// TestCheckSourceValidScript 是真实 runner 的冒烟：合法脚本 check_ok（无诊断、无 error）。
func TestCheckSourceValidScript(t *testing.T) {
	requireRunner(t)
	diag, err := CheckSource(context.Background(), testProject, "inventory", validScript, testManifest(), DefaultLimits())
	if err != nil {
		t.Fatalf("CheckSource 合法脚本报错：%v", err)
	}
	if len(diag.Issues) != 0 {
		t.Fatalf("合法脚本不该有诊断：%+v", diag.Issues)
	}
}

// TestCheckSourceForbiddenImport 是真实 runner 的冒烟：import os → ForbiddenImport 诊断
// （诊断是正常结果，走 Diagnostics 而不是 error）。
func TestCheckSourceForbiddenImport(t *testing.T) {
	requireRunner(t)
	src := "import os\n\n\ndef main() -> None:\n    emit({\"ok\": True})\n"
	diag, err := CheckSource(context.Background(), testProject, "inventory", src, testManifest(), DefaultLimits())
	if err != nil {
		t.Fatalf("CheckSource 报错（校验失败应走 Diagnostics）：%v", err)
	}
	found := false
	for _, it := range diag.Issues {
		if it.Kind == "ForbiddenImport" {
			found = true
			if it.Line != 1 {
				t.Errorf("ForbiddenImport 应在第 1 行，得到 %d", it.Line)
			}
			if it.Hint == "" {
				t.Errorf("ForbiddenImport 应带 hint：%+v", it)
			}
		}
	}
	if !found {
		t.Fatalf("没有 ForbiddenImport 诊断：%+v", diag.Issues)
	}
}

// TestCheckSourceUnknownToolIsDiagnostic 校验 manifest 准入在静态这一层也生效：
// 调一个不在 manifest 里的工具 → UnknownTool 诊断。
func TestCheckSourceUnknownToolIsDiagnostic(t *testing.T) {
	requireRunner(t)
	src := "def main() -> None:\n    run_bash(command=\"ls\")\n    emit({\"ok\": True})\n"
	diag, err := CheckSource(context.Background(), testProject, "inventory", src, testManifest(), DefaultLimits())
	if err != nil {
		t.Fatalf("CheckSource 报错：%v", err)
	}
	found := false
	for _, it := range diag.Issues {
		if it.Kind == "UnknownTool" {
			found = true
		}
	}
	if !found {
		t.Fatalf("没有 UnknownTool 诊断：%+v", diag.Issues)
	}
}

// TestCheckSourceRunnerMissing 缺 runner 文件时是宿主级错误 RunnerMissing，不是诊断。
func TestCheckSourceRunnerMissing(t *testing.T) {
	requirePython(t)
	old := runnerPathOverride
	runnerPathOverride = filepath.Join(t.TempDir(), "no-such-ptc_runner.py")
	t.Cleanup(func() { runnerPathOverride = old })

	_, err := CheckSource(context.Background(), testProject, "inventory", validScript, testManifest(), DefaultLimits())
	if CodeOf(err) != CodeRunnerMissing {
		t.Fatalf("期望 RunnerMissing，得到 %v", err)
	}
}

// TestCheckSourceTimeout 用一个「假 python」（只睡不读帧）触发超时：
// 期望 LimitExceeded，且进程组被 SIGKILL（不等它自己睡完）。
func TestCheckSourceTimeout(t *testing.T) {
	dir := t.TempDir()
	runner := filepath.Join(dir, "fake_runner.py")
	if err := os.WriteFile(runner, []byte("# 占位 runner：startSession 只校验它存在\n"), 0o600); err != nil {
		t.Fatalf("写假 runner：%v", err)
	}
	py := filepath.Join(dir, "fake_python.sh")
	if err := os.WriteFile(py, []byte("#!/bin/sh\nsleep 5\n"), 0o700); err != nil {
		t.Fatalf("写假 python：%v", err)
	}
	old := runnerPathOverride
	runnerPathOverride = runner
	t.Cleanup(func() { runnerPathOverride = old })

	lim := DefaultLimits()
	lim.Python = py
	lim.Timeout = 300 * time.Millisecond

	start := time.Now()
	_, err := CheckSource(context.Background(), testProject, "inventory", validScript, testManifest(), lim)
	elapsed := time.Since(start)
	if CodeOf(err) != CodeLimitExceeded {
		t.Fatalf("期望 LimitExceeded，得到 %v", err)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("超时没有杀掉子进程组：耗时 %v", elapsed)
	}
}

func TestTailBufferKeepsTail(t *testing.T) {
	b := newTailBuffer(5)
	if n, err := b.Write([]byte("abc")); n != 3 || err != nil {
		t.Fatalf("Write 返回值不对：%d %v", n, err)
	}
	if _, err := b.Write([]byte("defgh")); err != nil {
		t.Fatalf("Write：%v", err)
	}
	if got := b.String(); got != "defgh" {
		t.Errorf("tail 应为最后 5 字节 defgh，得到 %q", got)
	}
	// 单次写入就超过上限：只留尾巴，且 Write 仍报「全部消费」。
	b2 := newTailBuffer(3)
	if n, err := b2.Write([]byte("0123456789")); n != 10 || err != nil {
		t.Fatalf("Write 应报全部消费：%d %v", n, err)
	}
	if got := b2.String(); got != "789" {
		t.Errorf("tail 应为 789，得到 %q", got)
	}
	// 上限 0 表示丢弃一切，但不报错。
	b3 := newTailBuffer(0)
	if n, err := b3.Write([]byte("xyz")); n != 3 || err != nil {
		t.Fatalf("max=0 时 Write 应静默消费：%d %v", n, err)
	}
	if b3.String() != "" {
		t.Errorf("max=0 应丢弃全部，得到 %q", b3.String())
	}
}
