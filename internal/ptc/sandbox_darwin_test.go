//go:build darwin

// PTC spawn 的沙箱集成闸门（docs/sandbox-implementation-design.md §7.3 / §9）。
//
// 带 darwin 标签的理由与 internal/tools 那份一样：断言靠本机真的 /usr/bin/sandbox-exec
// 生效，Linux 侧现在是 mock 探针（恒 TierNone → fail-closed），跑到 Wrap 就红。
//
// 不 t.Parallel：testRoot 改包内 var rootDir，沙箱配置是进程级全局。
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

// ptcSandboxSmokeScript 只做纯计算（ptc 脚本用不了 open / import os —— FORBIDDEN_BUILTINS
// 与 FORBIDDEN_MODULES 把它们禁掉了），用来证明"真实 runner 在沙箱策略下能跑完一次"。
const ptcSandboxSmokeScript = `from ptc import emit


def main() -> None:
    emit({"sum": sum(range(10))})
`

// TestPTCSandboxApplies 钉住沙箱策略与真实 runner 的兼容性：
//   - python 前缀（stdlib）与 runner 本体必须在 FSRead 里，否则沙箱里第一个 import 就挂；
//   - workDir（<rootDir>/u<euid>/<projectID>）必须在 FSWrite 里，否则 state.json 写不回去；
//   - 校验（--check）与执行（--run）两次 spawn 走的是同一个接缝，两条都要过。
//
// 脚本自己写不了文件（静态护栏禁 open / os），所以"越界写被拒"由下面的假 python 用例
// 从 shell 侧证 —— 这一条证的是"策略没把正常路径挡掉"。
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

// TestPTCSandboxDeniesWriteOutsideWorkDir 从 shell 侧钉住边界：用一个"假 python"
// （check_test.go 的 TestCheckSourceTimeout 也是这个手法）在沙箱里跑两件事 ——
// 写 $HOME 必须被拒、写 PTC 工作目录必须成功 —— 再把结果落到工作目录里的报告文件。
//
// 为什么不用真实 runner：ptc 脚本的静态护栏禁掉 open 与 os，脚本根本发不出"写文件"
// 这个动作，那条断言永远不会失败（= 假闸门）。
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
	t.Cleanup(sess.Close) // 兜底：中途 Fatal 也不把假 python 留在进程表里
	// 假 python 不读协议帧：关掉 stdin 让它自己退；等它退完再看报告 ——
	// 不等就 Close（内含 kill）等于把还没写完报告的进程打死。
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
