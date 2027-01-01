//go:build darwin

package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yagent/internal/config"
)

func enableSandboxForTest(t *testing.T) {
	t.Helper()
	setSandboxForTest(t, config.DefaultSandboxConfig())
}

func setSandboxForTest(t *testing.T, c config.SandboxConfig) {
	t.Helper()
	config.SetGlobalSandbox(c, config.SandboxPresence{Enabled: true})
	t.Cleanup(func() {
		config.SetGlobalSandbox(config.DefaultSandboxConfig(), config.SandboxPresence{})
	})
}

func homeProbePath(t *testing.T, prefix string) string {
	t.Helper()
	home := os.Getenv("HOME")
	if home == "" {
		t.Fatalf("HOME 为空：无法构造 $HOME 越界写探针")
	}
	p := filepath.Join(home, fmt.Sprintf("yagent-sandbox-%s-%d-%d.txt", prefix, os.Getpid(), time.Now().UnixNano()))
	t.Cleanup(func() { _ = os.Remove(p) })
	return p
}

func TestRunBashSandboxDeniesWriteOutsideWorkspace(t *testing.T) {
	enableSandboxForTest(t)
	probe := homeProbePath(t, "escape")

	res := callRunBash(t, context.Background(), t.TempDir(), fmt.Sprintf("echo x > %q", probe))
	if _, statErr := os.Stat(probe); statErr == nil {
		t.Fatalf("$HOME 下的探针文件被建出来了（%s）：沙箱没拦住越界写", probe)
	}
	if res["success"] == true {
		t.Fatalf("越界写回报 success=true：%v", res)
	}
	output, _ := res["output"].(string)
	if !strings.Contains(output, "Permission denied") && !strings.Contains(output, "Operation not permitted") {
		t.Errorf("越界写的失败原因不是权限拒绝：%q", output)
	}
}

func TestRunBashSandboxAllowsWorkspaceWrite(t *testing.T) {
	enableSandboxForTest(t)
	dir := t.TempDir()

	res := callRunBash(t, context.Background(), dir, "echo ok > ./probe.txt; echo done")
	if res["success"] != true {
		t.Fatalf("工作区内写入失败：%v（output=%q）", res["error"], res["output"])
	}
	data, err := os.ReadFile(filepath.Join(dir, "probe.txt"))
	if err != nil {
		t.Fatalf("工作区里的 probe.txt 不存在：%v", err)
	}
	if got := strings.TrimSpace(string(data)); got != "ok" {
		t.Errorf("probe.txt 内容 = %q，期望 ok", got)
	}
}

func TestRunBashSandboxScrubsEnv(t *testing.T) {
	enableSandboxForTest(t)
	t.Setenv("YAGENT_TEST_SECRET", "s3cr3t-value")

	res := callRunBash(t, context.Background(), t.TempDir(), "printenv YAGENT_TEST_SECRET")
	output, _ := res["output"].(string)
	if strings.Contains(output, "s3cr3t-value") {
		t.Fatalf("子进程读到了 YAGENT_TEST_SECRET：env 没被清洗（output=%q）", output)
	}
	if res["success"] == true {
		t.Errorf("printenv 对一个被剪掉的变量应报非 0 退出：%v", res)
	}

	if pathRes := callRunBash(t, context.Background(), t.TempDir(), "printenv PATH"); pathRes["success"] != true {
		t.Errorf("PATH 被剪掉了：%v", pathRes)
	}

	cfg := config.DefaultSandboxConfig()
	cfg.EnvPassthrough = []string{"YAGENT_TEST_SECRET"}
	setSandboxForTest(t, cfg)
	passRes := callRunBash(t, context.Background(), t.TempDir(), "printenv YAGENT_TEST_SECRET")
	if passRes["success"] != true {
		t.Fatalf("env_passthrough 里的变量没有透传：%v", passRes)
	}
	if out, _ := passRes["output"].(string); !strings.Contains(out, "s3cr3t-value") {
		t.Errorf("透传变量的值不对：%q", out)
	}
}

func TestRunBashSandboxDeniesNetworkDefault(t *testing.T) {
	enableSandboxForTest(t)

	res := callRunBash(t, context.Background(), t.TempDir(),
		"curl -sS --max-time 5 https://example.com")
	output, _ := res["output"].(string)
	if res["success"] == true {
		t.Fatalf("缺省配置下 curl 成功了（network 不该被放行）：%q", output)
	}
	if strings.Contains(output, "Example Domain") {
		t.Fatalf("拿到了真实响应体：网络没有被沙箱拒绝（output=%q）", output)
	}
	if !strings.Contains(output, "Could not resolve host") && !strings.Contains(output, "Operation not permitted") {
		t.Errorf("失败原因不在网络层（curl 没跑起来？）：%q", output)
	}
}

func TestRunBashSandboxBackgroundSandboxApplies(t *testing.T) {
	enableSandboxForTest(t)
	dir := t.TempDir()
	probe := homeProbePath(t, "bg")

	command := fmt.Sprintf("echo x > %q; echo done > sentinel.txt", probe)
	res, err := NewSystemOperationsTool(dir).ExecuteRunBash(context.Background(), map[string]interface{}{
		"command":       command,
		"explanation":   "test",
		"is_background": true,
	})
	if err != nil {
		t.Fatalf("后台 run_bash 返回 Go error: %v", err)
	}
	m, ok := res.(map[string]interface{})
	if !ok {
		t.Fatalf("结果不是 map：%T", res)
	}
	if m["success"] != true {
		t.Fatalf("后台命令没起来：%v", m)
	}

	sentinel := filepath.Join(dir, "sentinel.txt")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, statErr := os.Stat(sentinel); statErr == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("5 秒等不到后台命令写出 %s：本用例没测到后台分支", sentinel)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, statErr := os.Stat(probe); statErr == nil {
		t.Fatalf("后台分支把 $HOME 下的探针文件写出来了（%s）：后台 spawn 没接沙箱", probe)
	}
}

func TestRunBashSandboxFailClosedResultShape(t *testing.T) {
	dir := t.TempDir()
	cfg := config.DefaultSandboxConfig()
	cfg.DenyPaths = []string{dir}
	setSandboxForTest(t, cfg)

	res, err := NewSystemOperationsTool(dir).ExecuteRunBash(context.Background(), map[string]interface{}{
		"command":     "echo should-not-run > ran.txt",
		"explanation": "test",
	})
	if err != nil {
		t.Fatalf("沙箱失败不该变成 Go error（模型要看到的是回执）：%v", err)
	}
	m, ok := res.(map[string]interface{})
	if !ok {
		t.Fatalf("结果不是 map：%T", res)
	}
	if m["success"] != false {
		t.Fatalf("策略装配失败后仍回报 success=%v：%v", m["success"], m)
	}
	e, _ := m["error"].(string)
	if !strings.Contains(e, "[tools.sandbox]") {
		t.Errorf("错误文案没有指到 [tools.sandbox] 这个键：%q", e)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "ran.txt")); statErr == nil {
		t.Error("策略装配失败却仍然执行了命令：不是 fail-closed")
	}
}

func TestRunBashSandboxDisabledSkipsPolicyAssembly(t *testing.T) {
	dir := t.TempDir()
	cfg := config.DefaultSandboxConfig()
	cfg.Enabled = false
	cfg.DenyPaths = []string{dir}
	setSandboxForTest(t, cfg)

	res := callRunBash(t, context.Background(), dir, "echo ok > ./probe.txt; echo done")
	if res["success"] != true {
		t.Fatalf("enabled=false 时 run_bash 仍被策略错误挡住：%v（error=%q）", res, res["error"])
	}
	if _, statErr := os.Stat(filepath.Join(dir, "probe.txt")); statErr != nil {
		t.Errorf("enabled=false 时命令没有真的执行：%v", statErr)
	}
}
