//go:build darwin

package ptc

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const ptcSandboxSmokeScript = `from ptc import emit


def main() -> None:
    emit({"sum": sum(range(10))})
`

func TestPTCSandboxApplies(t *testing.T) {
	testRoot(t)
	requireRunner(t)

	writeRaw(t, "sandbox_smoke", ptcSandboxSmokeScript)
	res, err := RunScript(context.Background(), testProject, "sandbox_smoke", "main", nil,
		testManifest(), &fakePort{}, DefaultLimits())
	if err != nil {
		t.Fatalf("沙箱下 RunScript 返回宿主级错误：%v（error 文案里的 [tools.sandbox] 提示是否指向了没放行的路径？）", err)
	}
	if !res.OK {
		t.Fatalf("沙箱下 runner 没能跑完：%+v（error=%+v，diagnostics=%+v）", res, res.Error, res.Diagnostics)
	}
	if len(res.Emitted) != 1 {
		t.Fatalf("emit 数 = %d，期望 1：%v", len(res.Emitted), res.Emitted)
	}
	emitted, _ := res.Emitted[0].(map[string]interface{})
	if sum, _ := emitted["sum"].(float64); sum != 45 {
		t.Errorf("emit 的值 = %v，期望 sum=45 —— 脚本没真的跑起来", res.Emitted[0])
	}
}

func TestPTCSandboxDeniesWriteOutsideWorkDir(t *testing.T) {
	testRoot(t)
	requireRunner(t)

	p, err := Resolve(testProject, "sandbox_probe")
	if err != nil {
		t.Fatalf("Resolve：%v", err)
	}
	home := os.Getenv("HOME")
	if home == "" {
		t.Fatalf("HOME 为空：无法构造 $HOME 越界写探针")
	}
	stamp := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	homeProbe := filepath.Join(home, "yagent-ptc-escape-"+stamp+".txt")
	t.Cleanup(func() { _ = os.Remove(homeProbe) })

	dir := t.TempDir()
	report := filepath.Join(p.Dir, "sandbox-report-"+stamp+".txt")
	fake := filepath.Join(dir, "fake_python.sh")
	body := fmt.Sprintf(`#!/bin/sh
{ if echo x > %q; then echo "home=ok"; else echo "home=denied"; fi
  if echo data > %q; then echo "workdir=ok"; else echo "workdir=denied"; fi
} > %q 2>&1
exit 1
`, homeProbe, report+".tmp", report)
	if err := os.WriteFile(fake, []byte(body), 0o700); err != nil {
		t.Fatalf("写假 python：%v", err)
	}

	lim := DefaultLimits()
	lim.Python = fake
	sess, err := startSession(context.Background(), testProject, lim, "--run")
	if err != nil {
		t.Fatalf("沙箱下 startSession 失败：%v", err)
	}
	t.Cleanup(sess.Close)

	_ = sess.stdin.Close()
	_ = sess.wait()

	data, readErr := os.ReadFile(report)
	if readErr != nil {
		t.Fatalf("读不到沙箱内的报告文件 %s：%v（exit=%d, stderr=%q）",
			report, readErr, exitCodeOf(sess.cmd), sess.stderr.String())
	}
	got := string(data)
	if !strings.Contains(got, "home=denied") {
		t.Errorf("$HOME 下的写没有被拒：报告=%q", got)
	}
	if !strings.Contains(got, "workdir=ok") {
		t.Errorf("PTC 工作目录不可写：报告=%q —— FSWrite 少放了 workDir", got)
	}
	if _, statErr := os.Stat(homeProbe); statErr == nil {
		t.Fatalf("$HOME 下的探针文件被建出来了（%s）：PTC spawn 没接沙箱", homeProbe)
	}
}
