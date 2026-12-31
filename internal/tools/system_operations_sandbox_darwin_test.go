//go:build darwin

// run_bash 的沙箱集成闸门（docs/sandbox-implementation-design.md §9）。
//
// 文件带 darwin 标签的理由：断言靠本机真的 /usr/bin/sandbox-exec 生效（越界写被拒、网络被拒）。
// Linux 后端目前是 mock（internal/sandbox/linux_mock.go 的探针恒 TierNone → fail-closed），
// 同一份断言在那边只会在 Wrap 就红，测不到任何东西。
//
// 两条纪律：全局沙箱配置是进程级的（config.SetGlobalSandbox）→ 本文件用例一律不 t.Parallel；
// 管配置一律走 enableSandboxForTest / setSandboxForTest（t.Cleanup 还原缺省）。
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

// enableSandboxForTest 把全局沙箱配置设成缺省画像（enabled=true / workspace-write /
// network=false / min_tier=os），并在 t.Cleanup 还原缺省 —— 不改的话后面的用例会继承
// 本用例的配置（进程级状态）。
func enableSandboxForTest(t *testing.T) {
	t.Helper()
	setSandboxForTest(t, config.DefaultSandboxConfig())
}

// setSandboxForTest 写入一份配置（Enabled 按传入值生效 —— 缺省 true 这个字段只有
// presence 能表达"我明确要 false"）。
func setSandboxForTest(t *testing.T, c config.SandboxConfig) {
	t.Helper()
	config.SetGlobalSandbox(c, config.SandboxPresence{Enabled: true})
	t.Cleanup(func() {
		config.SetGlobalSandbox(config.DefaultSandboxConfig(), config.SandboxPresence{})
	})
}

// homeProbePath 在 $HOME 根下造一个唯一名字的探针路径，并挂兜底清理：
// 沙箱没拦住时那个文件是真会被建出来的，用例失败也得把它收走。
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

// TestRunBashSandboxDeniesWriteOutsideWorkspace 钉住缺省沙箱的第一件事：
// 工作区之外（$HOME 根）的写必须被内核拒绝，文件一个字节都不许落地。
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
	// 文案断言：拒绝必须来自内核，不是"命令写错了"。两条都是 sandbox-exec 的 EPERM 话术。
	output, _ := res["output"].(string)
	if !strings.Contains(output, "Permission denied") && !strings.Contains(output, "Operation not permitted") {
		t.Errorf("越界写的失败原因不是权限拒绝：%q", output)
	}
}

// TestRunBashSandboxAllowsWorkspaceWrite 是上一条的反面：工作区（t.TempDir()）仍可写，
// 沙箱不能把正常开发动作一起关掉。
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

// TestRunBashSandboxScrubsEnv 钉住 env 清洗：run_bash 从来不设 cmd.Env，
// 于是子进程继承 yagent 全环境（含 API key）—— Wrap 的白名单把它剪掉。
// 第二段是 env_passthrough 的值敏感闸门：写进名字，那个变量就必须真的回来。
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

	// 定位变量还在：清洗是白名单而不是"什么都不给"。
	if pathRes := callRunBash(t, context.Background(), t.TempDir(), "printenv PATH"); pathRes["success"] != true {
		t.Errorf("PATH 被剪掉了：%v", pathRes)
	}

	// 显式透传：名字写进 env_passthrough 就必须回来。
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

// TestRunBashSandboxDeniesNetworkDefault 钉住 network=false 的缺省：
// 拿不到正常响应 —— 请求必须在沙箱里失败，而不是"能用只是慢一点"。
//
// 本机裸跑 curl 是能拿到 200 的（用例的前提，否则这条断言测不到沙箱），所以失败原因
// 必须落在网络层：`deny network*` 下 DNS 先被拒（实测 "Could not resolve host"），
// 把它写进断言，免得"curl 不在 PATH"这类环境问题让用例白白变绿。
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

// TestRunBashSandboxBackgroundSandboxApplies 钉住后台分支：is_background=true 走的是
// exec.Command（不是 CommandContext），它同样是模型能执行任意命令的面，沙箱必须一样盖住。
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

	// 等后台命令自己跑到"写 sentinel"那一步：探针写在它之前，sentinel 出现 =
	// 越界写那一步已经发生过了（拿它当同步点，不做无条件 sleep 后断言）。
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

// TestRunBashSandboxFailClosedResultShape 钉住失败的形状：策略装配不出来时必须
// fail-closed（不执行），而且模型看到的是工具结果（Go error 为 nil）且文案指得到
// [tools.sandbox] 这个键。
func TestRunBashSandboxFailClosedResultShape(t *testing.T) {
	dir := t.TempDir()
	cfg := config.DefaultSandboxConfig()
	// 与 FSWrite 里的 workspace 交叠 → 策略自相矛盾，PolicyForWorkspace 必须报错。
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

// TestRunBashSandboxDisabledSkipsPolicyAssembly 是上一条的反面闸门，钉住
// sandbox.Engaged() 那道预判：沙箱关掉之后，[tools.sandbox] 里写坏的路径不该让
// run_bash 整个不可用（否则"关掉沙箱"这个逃生门要配着改配置才能用）。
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
