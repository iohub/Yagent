//go:build darwin

package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

// goldenPolicy 用**不存在**的绝对路径构造策略：golden 比对不能依赖本机磁盘状态，
// 否则 EvalSymlinks 会把 /tmp 解析成 /private/tmp，期望值随环境漂移。
// FSRead 里刻意放 Workspace —— 它必须出现在 file-read* 但不出现在 file-map-executable。
func goldenPolicy() Policy {
	return Policy{
		Profile:   ProfileWorkspaceWrite,
		Workspace: "/yagent-golden/ws",
		FSRead:    []string{"/yagent-golden/read-b", "/yagent-golden/read-a", "/yagent-golden/ws"},
		FSWrite:   []string{"/yagent-golden/write-a", "/yagent-golden/ws"},
		Deny:      []string{"/yagent-golden/deny-a"},
	}
}

// wantGoldenProfile 是 compileSBPL 的原样输出。任何一段顺序、措辞或路径变化都会让它失败 ——
// 这份字节稳定性是探针与两端对齐表的前提（顺序即语义：last-match-wins）。
const wantGoldenProfile = `(version 1)
(deny default (with message "yagent-sandbox"))
(allow process-exec)
(allow process-fork)
(allow signal (target same-sandbox))
(allow process-info* (target same-sandbox))
(allow file-read-metadata)
(allow sysctl-read)
(allow mach-lookup (global-name "com.apple.system.logger"))
(allow iokit-open (iokit-user-client-class "RootDomainUserClient"))
(allow ipc-posix-shm)
(allow ipc-posix-sem)
(allow pseudo-tty)
(allow file-ioctl (literal "/dev/null") (literal "/dev/zero") (literal "/dev/tty") (literal "/dev/fd"))
; ---- 只读（FSRead）----
(allow file-read* (subpath "/yagent-golden/read-a") (subpath "/yagent-golden/read-b") (subpath "/yagent-golden/ws") (literal "/dev/null") (literal "/dev/zero") (literal "/dev/tty") (literal "/dev/fd"))
(allow file-map-executable (subpath "/yagent-golden/read-a") (subpath "/yagent-golden/read-b"))
; ---- 可写（FSWrite）----
(allow file-write* (subpath "/yagent-golden/write-a") (subpath "/yagent-golden/ws"))
; ---- 末尾 deny（last-match-wins）：必须最后 ----
(deny file-write* (subpath "/yagent-golden/deny-a"))
`

func TestSeatbeltProfileGolden(t *testing.T) {
	pol := goldenPolicy()
	if err := pol.Normalize(); err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	profile, err := compileSBPL(pol)
	if err != nil {
		t.Fatalf("compileSBPL: %v", err)
	}
	if profile != wantGoldenProfile {
		t.Errorf("SBPL 与 golden 不一致\n--- got ---\n%s\n--- want ---\n%s", profile, wantGoldenProfile)
	}
}

// SBPL 是 last-match-wins：deny 块必须排在最后一个 (allow file-write* 之后并且是最后一段，
// 否则 workspace 里恰好存在的 .ssh / .yagent 子目录会被 (allow file-write* <workspace>) 放行。
func TestSeatbeltProfileDenyLastMatchWins(t *testing.T) {
	pol := goldenPolicy()
	if err := pol.Normalize(); err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	profile, err := compileSBPL(pol)
	if err != nil {
		t.Fatalf("compileSBPL: %v", err)
	}

	allowIdx := strings.LastIndex(profile, "(allow file-write*")
	denyIdx := strings.Index(profile, "(deny file-write*")
	if allowIdx < 0 || denyIdx < 0 {
		t.Fatalf("profile 里必须同时有 (allow file-write* 与 (deny file-write*：\n%s", profile)
	}
	if denyIdx < allowIdx {
		t.Errorf("(deny file-write* 出现在 (allow file-write* 之前，last-match-wins 下 deny 会失效:\n%s", profile)
	}
	if tail := profile[denyIdx:]; strings.Contains(tail, "(allow") {
		t.Errorf("deny 之后不允许再有任何 allow（deny 必须是最后一段）:\n%s", tail)
	}
}

// 缺省无网络：Network=false 时 profile 里连 "network-" 字样都不该出现（(deny default) 之下即全拒）；
// 只有显式 network = true 才追加三种 allow。
func TestSeatbeltProfileNetworkAbsentByDefault(t *testing.T) {
	pol := goldenPolicy()
	if err := pol.Normalize(); err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if pol.Network {
		t.Fatal("goldenPolicy 的 Network 应为 false（缺省不授予任何网络）")
	}
	profile, err := compileSBPL(pol)
	if err != nil {
		t.Fatalf("compileSBPL: %v", err)
	}
	if strings.Contains(profile, "network-") {
		t.Errorf("Network=false 时 profile 不该出现 any network- 规则:\n%s", profile)
	}

	pol.Network = true
	profile, err = compileSBPL(pol)
	if err != nil {
		t.Fatalf("compileSBPL（network=true）: %v", err)
	}
	for _, want := range []string{"(allow network-outbound)", "(allow network-inbound)", "(allow network-bind)"} {
		if !strings.Contains(profile, want) {
			t.Errorf("Network=true 时缺 %s:\n%s", want, profile)
		}
	}
	// 加了网络段之后 deny 仍然是最后一段（顺序不变）。
	if tail := profile[strings.Index(profile, "(deny file-write*"):]; strings.Contains(tail, "(allow") {
		t.Errorf("网络段不该插到 deny 之后:\n%s", tail)
	}
}

// 路径转义：\ 与 " 必须转义，控制字符（含换行）直接报错 —— 那说明输入被污染了，
// 拼进 profile 等于让外部输入改写策略本身。
func TestEscapeSBPL(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{`/plain/path`, `/plain/path`},
		{`/with"quote`, `/with\"quote`},
		{`/with\backslash`, `/with\\backslash`},
	}
	for _, tc := range cases {
		got, err := escapeSBPL(tc.in)
		if err != nil {
			t.Errorf("escapeSBPL(%q) 报错: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("escapeSBPL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	for _, bad := range []string{"/new\nline", "/tab\there", "/cr\rhere", "/del\x7fhere", "/ctl\x01here"} {
		if _, err := escapeSBPL(bad); err == nil {
			t.Errorf("escapeSBPL(%q) 应报错（控制字符不得进 SBPL）", bad)
		}
	}
}

// 含控制字符的路径必须让整份 profile 编译失败，而不是被转义进 SBPL。
func TestCompileSBPLRejectsControlChars(t *testing.T) {
	pol := goldenPolicy()
	pol.FSWrite = append(pol.FSWrite, "/yagent-golden/bad\npath")
	if _, err := compileSBPL(pol); err == nil {
		t.Fatal("FSWrite 含换行的路径必须让 compileSBPL 报错")
	}
}

// Wrap 在 darwin 上的完整形状：Path 换成绝对路径的 sandbox-exec、Args 变成
// [-p <SBPL> -- <原绝对 argv>]，env 按白名单清洗（passthrough 点名的名字抄回）。
// 这条断言只有在真的是 seatbelt 后端时才成立，所以落在本文件而不是 wrap_test.go。
func TestWrapRewritesArgvAndScrubsEnv(t *testing.T) {
	cfg := defaultSandboxCfg()
	cfg.EnvPassthrough = []string{"YAGENT_TEST_PASS"}
	setSandboxConfigForTest(t, cfg)
	restore := setProbeForTest(func() ProbeResult { return ProbeResult{Tier: TierOS} })
	defer restore()

	t.Setenv("YAGENT_TEST_SECRET", "hunter2")
	t.Setenv("YAGENT_TEST_PASS", "keep-me")
	ws := t.TempDir()

	// 策略按真实链路构造（缺省表 + [tools.sandbox]）：Wrap 拿到的是完整 Policy，
	// 空 FSRead 的 Policy 不是调用方的用法。
	pol, err := PolicyForWorkspace(ws)
	if err != nil {
		t.Fatalf("PolicyForWorkspace: %v", err)
	}

	cmd := exec.Command("bash", "-c", "true")
	origPath := cmd.Path
	cmd.Env = append(os.Environ(), "EXTRA_SECRET=nope")

	if err := Wrap(cmd, pol); err != nil {
		t.Fatalf("Wrap: %v", err)
	}
	if cmd.Path != sandboxExecPath {
		t.Errorf("cmd.Path = %q, want %q（绝对路径，防 PATH 注入）", cmd.Path, sandboxExecPath)
	}
	if len(cmd.Args) != 7 {
		t.Fatalf("cmd.Args = %v, want 7 项 [sandbox-exec -p <profile> -- <origPath> -c true]", cmd.Args)
	}
	if cmd.Args[0] != sandboxExecPath || cmd.Args[1] != "-p" || cmd.Args[3] != "--" {
		t.Errorf("argv 前缀不对: %v", cmd.Args[:4])
	}
	if !strings.HasPrefix(cmd.Args[2], "(version 1)") {
		t.Errorf("Args[2] 应是 SBPL profile: %q", cmd.Args[2])
	}
	if !strings.Contains(cmd.Args[2], ws) {
		t.Errorf("profile 里没带上 workspace（%s）的 subpath —— 策略没生效:\n%s", ws, cmd.Args[2])
	}
	if cmd.Args[4] != origPath {
		t.Errorf("argv 的命令应为原绝对路径 %q, got %q", origPath, cmd.Args[4])
	}
	if !reflect.DeepEqual(cmd.Args[5:], []string{"-c", "true"}) {
		t.Errorf("原 args[1:] 必须原样接在后面，got %v", cmd.Args[5:])
	}

	env := strings.Join(cmd.Env, "\n")
	if strings.Contains(env, "YAGENT_TEST_SECRET") || strings.Contains(env, "EXTRA_SECRET") {
		t.Errorf("白名单外的变量（含秘密）必须被剔除: %v", cmd.Env)
	}
	if !strings.Contains(env, "YAGENT_TEST_PASS=keep-me") {
		t.Errorf("env_passthrough 点名的变量必须抄回: %v", cmd.Env)
	}
	if !strings.Contains(env, "PATH=") || !strings.Contains(env, "HOME=") {
		t.Errorf("定位变量 PATH / HOME 必须保留: %v", cmd.Env)
	}
}

// 真实探针在本机的结论只能是 TierOS 或 TierNone（不能 panic，也不能返回 Tier 之外的值）；
// 这条用例不钉"必须是 TierOS"—— 探针失败是被支持的运行状态（fail-closed + min_tier=none）。
func TestPlatformProbeIsWellFormed(t *testing.T) {
	res := platformProbe()
	if res.Tier != TierOS && res.Tier != TierNone {
		t.Errorf("platformProbe().Tier = %q, want os 或 none", res.Tier)
	}
	if res.Tier == TierNone && strings.TrimSpace(res.Reason) == "" {
		t.Error("TierNone 时必须给出 Reason（error 文案全靠它指导用户改 [tools.sandbox]）")
	}
}

// 探针退出码的翻译就是逃生门指引：71（嵌套沙箱）与 134（窄 profile 回归）必须各自
// 给出认得出来的文案，134 必须指到 [tools.sandbox] min_tier = "none"。
func TestSeatbeltProbeFailureClassification(t *testing.T) {
	nested := probeFailure(71, "", errors.New("exit status 71"))
	if nested.Tier != TierNone || !strings.Contains(nested.Reason, "嵌套沙箱") {
		t.Errorf("exit 71 应识别为嵌套沙箱: %+v", nested)
	}
	regression := probeFailure(134, "", errors.New("signal: abort trap"))
	if regression.Tier != TierNone {
		t.Errorf("exit 134 必须是 TierNone: %+v", regression)
	}
	if !strings.Contains(regression.Reason, "134") || !strings.Contains(regression.Reason, "min_tier") {
		t.Errorf("exit 134 的文案要点到 134 与 min_tier 逃生门: %+v", regression)
	}
	other := probeFailure(42, "boom first line\nsecond line\n", errors.New("exit status 42"))
	if other.Tier != TierNone || !strings.Contains(other.Reason, "42") || !strings.Contains(other.Reason, "boom first line") {
		t.Errorf("其它退出码要带 exit code 与 stderr 首行摘要: %+v", other)
	}
	startup := probeFailure(-1, "", errors.New("exec: not found"))
	if startup.Tier != TierNone || !strings.Contains(startup.Reason, "启动失败") {
		t.Errorf("没有退出码说明是启动失败: %+v", startup)
	}
}

// 被信号终止的进程 ExitCode() 返回 -1，必须换算成 128+signum 才能命中 134 分支。
func TestExitCodeOfMapsSignalToShellCode(t *testing.T) {
	err := exec.Command("bash", "-c", "kill -ABRT $$").Run()
	if err == nil {
		t.Fatal("kill -ABRT 的命令应当以非零状态结束")
	}
	if got := exitCodeOf(err); got != 134 {
		t.Errorf("exitCodeOf(SIGABRT) = %d, want 134（128+6）", got)
	}
	err = exec.Command("bash", "-c", "exit 71").Run()
	if got := exitCodeOf(err); got != 71 {
		t.Errorf("exitCodeOf(exit 71) = %d, want 71", got)
	}
	if got := exitCodeOf(errors.New("不是 ExitError")); got != -1 {
		t.Errorf("exitCodeOf(非 ExitError) = %d, want -1", got)
	}
}
