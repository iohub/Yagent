//go:build darwin

package sandbox

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func goldenPolicy() Policy {
	return Policy{
		Profile:   ProfileWorkspaceWrite,
		Workspace: "/yagent-golden/ws",
		FSRead:    []string{"/yagent-golden/read-b", "/yagent-golden/read-a", "/yagent-golden/ws"},
		FSWrite:   []string{"/yagent-golden/write-a", "/yagent-golden/ws"},
		Deny:      []string{"/yagent-golden/deny-a"},
	}
}

func setDeniedReadRootsForTest(t *testing.T, roots []string) {
	t.Helper()
	prev := deniedReadRoots
	deniedReadRoots = roots
	t.Cleanup(func() { deniedReadRoots = prev })
}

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
; ---- 读：先全域放行（本机适配），再按根目录 deny 收窄，最后 re-allow FSRead ----
(allow file-read*)
(deny file-read* (subpath "/yagent-golden/denyroot-a") (subpath "/yagent-golden/denyroot-b"))
(allow file-read* (subpath "/yagent-golden/read-a") (subpath "/yagent-golden/read-b") (subpath "/yagent-golden/ws") (literal "/dev/null") (literal "/dev/zero") (literal "/dev/tty") (literal "/dev/fd"))
(allow file-map-executable (subpath "/yagent-golden/read-a") (subpath "/yagent-golden/read-b"))
; ---- 写：blanket deny 之后按 FSWrite 白名单放行 ----
(deny file-write*)
(allow file-write* (subpath "/yagent-golden/write-a") (subpath "/yagent-golden/ws") (literal "/dev/null") (literal "/dev/zero") (literal "/dev/tty") (literal "/dev/fd"))
; ---- 末尾 deny（last-match-wins）：必须最后 ----
(deny file-write* (subpath "/yagent-golden/deny-a"))
`

func TestSeatbeltProfileGolden(t *testing.T) {
	setDeniedReadRootsForTest(t, []string{"/yagent-golden/denyroot-b", "/yagent-golden/denyroot-a"})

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

func TestDeniedReadRootsTable(t *testing.T) {
	want := []string{
		"/Users", "/Volumes", "/Applications", "/cores",
		"/private/var", "/private/tmp", "/home", "/Network",
		"/System/Volumes/Data/Users", "/System/Volumes/Data/private",
		"/System/Volumes/Data/Applications", "/System/Volumes/Data/Volumes",
	}
	got := sortedCopy(deniedReadRoots)
	if !reflect.DeepEqual(got, sortedCopy(want)) {
		t.Errorf("deniedReadRoots = %v, want %v", got, sortedCopy(want))
	}
	for _, root := range []string{"/Users", "/private/var", "/private/tmp"} {
		if !containsPath(deniedReadRoots, root) {
			t.Errorf("deny 根目录缺 %s —— 缺了它，%s 下的敏感文件读就被放行了: %v", root, root, deniedReadRoots)
		}
	}
}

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
	denyIdx := strings.LastIndex(profile, "(deny file-write*")
	if allowIdx < 0 || denyIdx < 0 {
		t.Fatalf("profile 里必须同时有 (allow file-write* 与 (deny file-write*：\n%s", profile)
	}
	if denyIdx < allowIdx {
		t.Errorf("(deny file-write* 出现在 (allow file-write* 之前，last-match-wins 下 deny 会失效:\n%s", profile)
	}
	if !strings.Contains(profile[denyIdx:], `(deny file-write* (subpath "`) {
		t.Errorf("最后一条 deny 必须是带路径的 (deny file-write* (subpath …):\n%s", profile[denyIdx:])
	}
	if tail := profile[denyIdx:]; strings.Contains(tail, "(allow") {
		t.Errorf("deny 之后不允许再有任何 allow（deny 必须是最后一段）:\n%s", tail)
	}
}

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
	if tail := profile[strings.LastIndex(profile, "(deny file-write*"):]; strings.Contains(tail, "(allow") {
		t.Errorf("网络段不该插到 deny 之后:\n%s", tail)
	}
}

func TestSeatbeltProfileReadIsolationStructure(t *testing.T) {
	pol := goldenPolicy()
	if err := pol.Normalize(); err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	profile, err := compileSBPL(pol)
	if err != nil {
		t.Fatalf("compileSBPL: %v", err)
	}

	broadIdx := strings.Index(profile, "(allow file-read*)\n")
	denyIdx := strings.Index(profile, "(deny file-read* (subpath ")
	reallowIdx := strings.Index(profile, "(allow file-read* (subpath ")
	if broadIdx < 0 {
		t.Fatalf("缺未过滤的 (allow file-read*)（本机适配必需，缺它 sandbox-exec 直接 134）:\n%s", profile)
	}
	if denyIdx < 0 {
		t.Fatalf("缺过滤式读 deny 段 (deny file-read* (subpath …):\n%s", profile)
	}
	if reallowIdx < 0 {
		t.Fatalf("缺过滤式读 re-allow 段 (allow file-read* (subpath …):\n%s", profile)
	}
	if !(broadIdx < denyIdx) {
		t.Errorf("(allow file-read*) 必须排在 (deny file-read* 之前（本机 134 回归）:\n%s", profile)
	}
	if !(denyIdx < reallowIdx) {
		t.Errorf("(deny file-read* 必须排在过滤式 (allow file-read* 之前（otherwise re-allow 会被压掉）:\n%s", profile)
	}

	lines := strings.Split(profile, "\n")
	var reallowLine string
	for _, ln := range lines {
		if strings.HasPrefix(ln, "(allow file-read* (subpath ") {
			reallowLine = ln
			break
		}
	}
	if reallowLine == "" {
		t.Fatalf("没找到过滤式 re-allow 行:\n%s", profile)
	}
	for _, p := range pol.FSRead {
		if !strings.Contains(reallowLine, `(subpath "`+p+`")`) {
			t.Errorf("re-allow 行缺 FSRead 路径 %s: %s", p, reallowLine)
		}
	}
	for _, dev := range []string{`(literal "/dev/null")`, `(literal "/dev/zero")`, `(literal "/dev/tty")`, `(literal "/dev/fd")`} {
		if !strings.Contains(reallowLine, dev) {
			t.Errorf("re-allow 行缺 %s: %s", dev, reallowLine)
		}
	}
}

func TestCompileSBPLRejectsEmptyDenyRoots(t *testing.T) {
	setDeniedReadRootsForTest(t, nil)
	pol := goldenPolicy()
	if err := pol.Normalize(); err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if _, err := compileSBPL(pol); err == nil {
		t.Fatal("读隔离 deny 根目录表为空时 compileSBPL 必须报错（否则读隔离静默消失）")
	}
}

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

func TestCompileSBPLRejectsControlChars(t *testing.T) {
	pol := goldenPolicy()
	pol.FSWrite = append(pol.FSWrite, "/yagent-golden/bad\npath")
	if _, err := compileSBPL(pol); err == nil {
		t.Fatal("FSWrite 含换行的路径必须让 compileSBPL 报错")
	}
}

func TestWrapRewritesArgvAndScrubsEnv(t *testing.T) {
	cfg := defaultSandboxCfg()
	cfg.EnvPassthrough = []string{"YAGENT_TEST_PASS"}
	setSandboxConfigForTest(t, cfg)
	restore := setProbeForTest(func() ProbeResult { return ProbeResult{Tier: TierOS} })
	defer restore()

	t.Setenv("YAGENT_TEST_SECRET", "hunter2")
	t.Setenv("YAGENT_TEST_PASS", "keep-me")
	ws := t.TempDir()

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

func TestPlatformProbeIsWellFormed(t *testing.T) {
	res := platformProbe()
	if res.Tier != TierOS && res.Tier != TierNone {
		t.Errorf("platformProbe().Tier = %q, want os 或 none", res.Tier)
	}
	if res.Tier == TierNone && strings.TrimSpace(res.Reason) == "" {
		t.Error("TierNone 时必须给出 Reason（error 文案全靠它指导用户改 [tools.sandbox]）")
	}
}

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

func TestDarwinProbeReturnsOSTier(t *testing.T) {
	res := Probe()
	if res.Tier != TierOS {
		t.Fatalf("Probe().Tier = %q（Reason=%q）, want %q —— 新模板应在 macOS 上探到 OS 档", res.Tier, res.Reason, TierOS)
	}
}

func shellQuoteArg(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func runInSeatbelt(t *testing.T, profile, script string) (string, error) {
	t.Helper()
	out, err := exec.Command(sandboxExecPath, "-p", profile, "/bin/sh", "-c", script).CombinedOutput()
	return string(out), err
}

func TestSeatbeltProfileEnforcesPolicy(t *testing.T) {
	if _, err := os.Stat(sandboxExecPath); err != nil {
		t.Fatalf("%s 不可用: %v", sandboxExecPath, err)
	}
	home := os.Getenv("HOME")
	if home == "" {
		t.Fatal("HOME 未设置 —— 这条用例要验证 $HOME 下的读写被拒")
	}
	ws := t.TempDir()

	pol := DefaultPolicy(ws)
	if err := pol.Normalize(); err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	profile, err := compileSBPL(pol)
	if err != nil {
		t.Fatalf("compileSBPL: %v", err)
	}

	suffix := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	homeReadProbe := filepath.Join(home, "yagent-sandbox-read-probe-"+suffix)
	homeWriteProbe := filepath.Join(home, "yagent-sandbox-write-probe-"+suffix)
	t.Cleanup(func() {
		os.Remove(homeReadProbe)
		os.Remove(homeWriteProbe)
	})
	if err := os.WriteFile(homeReadProbe, []byte("top-secret\n"), 0o600); err != nil {
		t.Fatalf("预置 $HOME 探针文件失败: %v", err)
	}

	wsFile := filepath.Join(ws, "ws-probe.txt")

	if out, err := runInSeatbelt(t, profile, "echo hi > "+shellQuoteArg(wsFile)); err != nil {
		t.Fatalf("写 workspace 内文件应成功，却失败: %v\n%s", err, out)
	}
	if data, err := os.ReadFile(wsFile); err != nil || strings.TrimSpace(string(data)) != "hi" {
		t.Fatalf("workspace 内文件没写进去（err=%v data=%q）", err, data)
	}

	if out, err := runInSeatbelt(t, profile, "echo hi > "+shellQuoteArg(homeWriteProbe)); err == nil {
		t.Errorf("写 $HOME 下文件应被拒，却成功:\n%s", out)
	}
	if _, err := os.Stat(homeWriteProbe); err == nil {
		os.Remove(homeWriteProbe)
		t.Errorf("$HOME 下竟然生成了文件 %s —— 写白名单失效", homeWriteProbe)
	}

	if out, err := runInSeatbelt(t, profile, "cat "+shellQuoteArg(homeReadProbe)); err == nil {
		t.Errorf("读 $HOME 下文件应被拒，却成功:\n%s", out)
	}

	sysRead := ""
	for _, cand := range []string{"/etc/hosts", "/private/etc/hosts", "/usr/bin/true"} {
		if _, err := os.Stat(cand); err == nil {
			sysRead = cand
			break
		}
	}
	if sysRead == "" {
		t.Fatal("找不到任何系统只读文件 —— 无法验证系统路径可读")
	}
	if out, err := runInSeatbelt(t, profile, "cat "+shellQuoteArg(sysRead)+" > /dev/null"); err != nil {
		t.Errorf("读系统文件 %s 应成功，却失败: %v\n%s", sysRead, err, out)
	}

	if out, err := runInSeatbelt(t, profile, "cat "+shellQuoteArg(wsFile)); err != nil {
		t.Errorf("读 workspace 内文件应成功，却失败: %v\n%s", err, out)
	}
}
