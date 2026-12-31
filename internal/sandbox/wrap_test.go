package sandbox

import (
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"yagent/internal/config"
)

// defaultSandboxCfg 拿到包外 config 的缺省值，方便用例只改自己关心的那个键。
func defaultSandboxCfg() config.SandboxConfig {
	return config.DefaultSandboxConfig()
}

// setSandboxConfigForTest 写全局 [tools.sandbox] 并在用例结束时还原缺省。
// 配置与探针缓存都是进程级状态，所以本包测试一律不 t.Parallel。
func setSandboxConfigForTest(t *testing.T, c config.SandboxConfig) {
	t.Helper()
	config.SetGlobalSandbox(c, config.SandboxPresence{Enabled: true})
	t.Cleanup(func() {
		config.SetGlobalSandbox(config.DefaultSandboxConfig(), config.SandboxPresence{Enabled: true})
	})
}

// 探针报 TierNone 且 min_tier 缺省（os）时必须 fail-closed：返回带探针原因与
// [tools.sandbox] min_tier 逃生门提示的 error，且不去动 cmd.Path/Args。
func TestWrapFailsClosedWhenProbeFails(t *testing.T) {
	setSandboxConfigForTest(t, defaultSandboxCfg())
	restore := setProbeForTest(func() ProbeResult {
		return ProbeResult{Tier: TierNone, Reason: "探针坏了：exit 134"}
	})
	defer restore()

	cmd := exec.Command("bash", "-c", "true")
	beforePath := cmd.Path
	beforeArgs := append([]string(nil), cmd.Args...)

	err := Wrap(cmd, Policy{Profile: ProfileWorkspaceWrite, Workspace: t.TempDir()})
	if err == nil {
		t.Fatal("探针 TierNone 时必须 fail-closed 返回 error，不能静默降级执行")
	}
	if !strings.Contains(err.Error(), "探针坏了：exit 134") {
		t.Errorf("error 文案丢了探针原因: %v", err)
	}
	if !strings.Contains(err.Error(), "[tools.sandbox]") || !strings.Contains(err.Error(), "min_tier") {
		t.Errorf("error 文案必须指到 [tools.sandbox] min_tier 逃生门: %v", err)
	}
	if cmd.Path != beforePath {
		t.Errorf("失败时不该改写 cmd.Path: got %q want %q", cmd.Path, beforePath)
	}
	if !reflect.DeepEqual(cmd.Args, beforeArgs) {
		t.Errorf("失败时不该改写 cmd.Args: got %v want %v", cmd.Args, beforeArgs)
	}
}

// min_tier = "none" 是唯一的显式降级闸门：不包进程（Path/Args 原样），但 env 仍要清洗。
func TestWrapMinTierNoneSkipsSandbox(t *testing.T) {
	cfg := defaultSandboxCfg()
	cfg.MinTier = config.SandboxMinTierNone
	setSandboxConfigForTest(t, cfg)

	cmd := exec.Command("bash", "-c", "true")
	cmd.Env = []string{"PATH=/usr/bin", "OPENAI_API_KEY=sk-nope"}
	beforePath := cmd.Path

	if err := Wrap(cmd, Policy{Workspace: t.TempDir()}); err != nil {
		t.Fatalf("min_tier=none 不该返回 error: %v", err)
	}
	if cmd.Path != beforePath {
		t.Errorf("min_tier=none 时不包进程，cmd.Path 不该变: got %q want %q", cmd.Path, beforePath)
	}
	if env := strings.Join(cmd.Env, "\n"); strings.Contains(env, "OPENAI_API_KEY") {
		t.Errorf("env 清洗独立于沙箱开关，密钥不该留下: %v", cmd.Env)
	}
}

// enabled = false 时只做 env 清洗：进程不包，但 API key 照样不能泄给 bash -c。
func TestWrapDisabledOnlyScrubsEnv(t *testing.T) {
	cfg := defaultSandboxCfg()
	cfg.Enabled = false
	setSandboxConfigForTest(t, cfg)

	cmd := exec.Command("bash", "-c", "true")
	cmd.Env = []string{"PATH=/usr/bin", "HOME=/tmp/home", "YAGENT_TEST_SECRET=hunter2"}
	beforePath := cmd.Path
	beforeArgs := append([]string(nil), cmd.Args...)

	if err := Wrap(cmd, Policy{Workspace: t.TempDir()}); err != nil {
		t.Fatalf("enabled=false 不该返回 error: %v", err)
	}
	if cmd.Path != beforePath || !reflect.DeepEqual(cmd.Args, beforeArgs) {
		t.Errorf("enabled=false 时不包进程: Path=%q Args=%v", cmd.Path, cmd.Args)
	}
	env := strings.Join(cmd.Env, "\n")
	if strings.Contains(env, "YAGENT_TEST_SECRET") {
		t.Errorf("enabled=false 仍必须清洗 env: %v", cmd.Env)
	}
	if !strings.Contains(env, "PATH=/usr/bin") || !strings.Contains(env, "HOME=/tmp/home") {
		t.Errorf("白名单变量必须留下: %v", cmd.Env)
	}
}

// env_passthrough 里的名字从 os.Environ() 抄回；白名单外的秘密一个都不留；
// 基集顺序不变（同一份 env 每次清洗结果一致）。
func TestScrubEnvKeepsWhitelistAndPassthrough(t *testing.T) {
	t.Setenv("YAGENT_TEST_PASS", "from-os")

	base := []string{
		"PATH=/usr/bin",
		"HOME=/home/me",
		"LANG=en_US.UTF-8",
		"TERM=xterm-256color",
		"TMPDIR=/tmp/t",
		"LC_ALL=en_US.UTF-8",
		"OPENAI_API_KEY=sk-should-not-leak",
		"YAGENT_TEST_SECRET=hunter2",
	}
	out := scrubEnv(base, []string{" YAGENT_TEST_PASS ", "", "PATH", "YAGENT_TEST_MISSING"})
	joined := strings.Join(out, "\n")

	for _, want := range []string{
		"PATH=/usr/bin", "HOME=/home/me", "LANG=en_US.UTF-8",
		"TERM=xterm-256color", "TMPDIR=/tmp/t", "LC_ALL=en_US.UTF-8",
		"YAGENT_TEST_PASS=from-os",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("清洗后缺 %q: %v", want, out)
		}
	}
	for _, bad := range []string{"OPENAI_API_KEY", "YAGENT_TEST_SECRET", "YAGENT_TEST_MISSING"} {
		if strings.Contains(joined, bad) {
			t.Errorf("清洗后不该还有 %q: %v", bad, out)
		}
	}
	if len(out) == 0 || out[0] != "PATH=/usr/bin" {
		t.Errorf("基集顺序必须保持（PATH 应仍在首位）: %v", out)
	}
}

// 策略本身不合法（这里故意给空 Workspace）也要以 error 的形式回到调用方，
// 不能带着一份"不知道放行哪儿"的策略去起进程。
func TestWrapRejectsInvalidPolicy(t *testing.T) {
	setSandboxConfigForTest(t, defaultSandboxCfg())
	restore := setProbeForTest(func() ProbeResult { return ProbeResult{Tier: TierOS} })
	defer restore()

	cmd := exec.Command("bash", "-c", "true")
	err := Wrap(cmd, Policy{Profile: ProfileWorkspaceWrite})
	if err == nil {
		t.Fatal("Workspace 为空的策略必须被 Wrap 拒绝")
	}
	if !strings.Contains(err.Error(), "[tools.sandbox]") {
		t.Errorf("error 文案必须保留 [tools.sandbox] 提示: %v", err)
	}
}

// 探针结果进程内只算一次（sync.Once + atomic.Value 缓存）：每条 run_bash 都 fork
// 一次 sandbox-exec 是浪费。
func TestProbeCachesResult(t *testing.T) {
	calls := 0
	restore := setProbeForTest(func() ProbeResult {
		calls++
		return ProbeResult{Tier: TierOS}
	})
	defer restore()

	if got := Probe(); got.Tier != TierOS {
		t.Fatalf("第一次 Probe() = %+v, want TierOS", got)
	}
	if got := Probe(); got.Tier != TierOS {
		t.Fatalf("第二次 Probe() = %+v, want 缓存里的 TierOS", got)
	}
	if calls != 1 {
		t.Errorf("探针被调用 %d 次，want 1（结果必须缓存）", calls)
	}
}

// 空 Reason 也要能拼出可读的 error（否则用户只看到 "sandbox unavailable: "）。
func TestProbeReasonFallsBack(t *testing.T) {
	if got := probeReason(ProbeResult{Tier: TierNone}); !strings.Contains(got, "none") {
		t.Errorf("空 Reason 时应回落到带 tier 的说明，got %q", got)
	}
	if got := probeReason(ProbeResult{Tier: TierNone, Reason: "有原因"}); got != "有原因" {
		t.Errorf("有 Reason 时应原样返回，got %q", got)
	}
}
