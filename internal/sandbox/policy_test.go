package sandbox

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// sortedCopy 让期望值不必手写成"看起来已排序"的顺序：排序规则只有 Normalize 一份，
// 测试里再抄一遍规则就等于抄错的风险。
func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func containsPath(list []string, want string) bool {
	for _, p := range list {
		if p == want {
			return true
		}
	}
	return false
}

// Normalize 的四件事一次钉住：~/ 与 ~ 展开到 $HOME、相对路径按 Workspace 解析、
// 去重排序（compileSBPL 的字节稳定性靠它）、空切片归一成 nil。
func TestPolicyNormalizeExpandsHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ws := filepath.Join(home, "proj")

	pol := Policy{
		Profile:   ProfileWorkspaceWrite,
		Workspace: ws,
		FSRead:    []string{"~/go", "docs", "/usr", "~/go", "docs", "~"},
		FSWrite:   []string{".", "~/build", "./"},
		Deny:      []string{"~/.ssh"},
	}
	if err := pol.Normalize(); err != nil {
		t.Fatalf("Normalize: %v", err)
	}

	wantRead := sortedCopy([]string{
		filepath.Join(home, "go"), "/usr", filepath.Join(ws, "docs"), home,
	})
	if !reflect.DeepEqual(pol.FSRead, wantRead) {
		t.Errorf("FSRead = %v, want %v（~/ 展开 + 相对路径按 Workspace + 去重排序）", pol.FSRead, wantRead)
	}
	wantWrite := sortedCopy([]string{ws, filepath.Join(home, "build")})
	if !reflect.DeepEqual(pol.FSWrite, wantWrite) {
		t.Errorf("FSWrite = %v, want %v（\".\" 与 \"./\" 都解析成 Workspace 并去重）", pol.FSWrite, wantWrite)
	}
	if want := []string{filepath.Join(home, ".ssh")}; !reflect.DeepEqual(pol.Deny, want) {
		t.Errorf("Deny = %v, want %v", pol.Deny, want)
	}

	empty := Policy{Workspace: ws}
	if err := empty.Normalize(); err != nil {
		t.Fatalf("Normalize（空切片）: %v", err)
	}
	if empty.FSRead != nil || empty.FSWrite != nil || empty.Deny != nil {
		t.Errorf("空切片必须归一成 nil，got %v / %v / %v", empty.FSRead, empty.FSWrite, empty.Deny)
	}
}

// 交集硬校验：Deny 与 FSRead / FSWrite 精确相等即报错（自相矛盾的策略两端行为还不一样：
// Seatbelt 上 deny 赢、Landlock 上 allow 赢），但父/子包含不算冲突 ——
// PTC 的 ~/.yagent/bin（读）与 ~/.yagent（deny）是合法且必要的组合。
func TestPolicyNormalizeRejectsDenyIntersect(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ws := filepath.Join(home, "proj")

	readClash := Policy{Workspace: ws, FSRead: []string{"~/.ssh"}, Deny: []string{"~/.ssh"}}
	err := readClash.Normalize()
	if err == nil {
		t.Fatal("FSRead 与 Deny 有同一路径时必须报错（不静默放宽）")
	}
	if !strings.Contains(err.Error(), filepath.Join(home, ".ssh")) {
		t.Errorf("error 文案要点名冲突路径，got %v", err)
	}
	if !strings.Contains(err.Error(), "deny_paths") || !strings.Contains(err.Error(), "extra_read_paths") {
		t.Errorf("error 文案要指到 [tools.sandbox] 的键名，got %v", err)
	}

	writeClash := Policy{Workspace: ws, FSWrite: []string{"~/.aws"}, Deny: []string{"~/.aws"}}
	err = writeClash.Normalize()
	if err == nil {
		t.Fatal("FSWrite 与 Deny 有同一路径时必须报错")
	}
	if !strings.Contains(err.Error(), "deny_paths") || !strings.Contains(err.Error(), "extra_write_paths") {
		t.Errorf("error 文案要指到 [tools.sandbox] 的键名，got %v", err)
	}

	// 父/子包含合法：PTC 只读 ~/.yagent/bin，而 ~/.yagent 整体在 Deny 里。
	nested := Policy{Workspace: ws, FSRead: []string{"~/.yagent/bin"}, Deny: []string{"~/.yagent"}}
	if err := nested.Normalize(); err != nil {
		t.Errorf("~/.yagent/bin 与 Deny ~/.yagent 是合法组合，不该报错: %v", err)
	}
}

func TestPolicyNormalizeRejectsEmptyWorkspace(t *testing.T) {
	pol := Policy{FSRead: []string{"/usr"}}
	if err := pol.Normalize(); err == nil {
		t.Fatal("Workspace 为空必须报错 —— 不知道该放行哪个目录，不猜")
	}
}

// [tools.sandbox] 的显式配置怎么叠到缺省策略上：read-only 归零 FSWrite、
// 三组路径都追加、显式路径的存在性必须校验（拼错要报错而不是静默忽略）。
func TestPolicyForWorkspaceAppliesConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ws := t.TempDir()
	extra := filepath.Join(ws, "extra-read")
	if err := os.MkdirAll(extra, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	cfg := defaultSandboxCfg()
	cfg.ExtraReadPaths = []string{"extra-read"}
	cfg.Network = true
	setSandboxConfigForTest(t, cfg)

	pol, err := PolicyForWorkspace(ws)
	if err != nil {
		t.Fatalf("PolicyForWorkspace: %v", err)
	}
	if !containsPath(pol.FSRead, extra) {
		t.Errorf("extra_read_paths 的相对路径应按 Workspace 解析后进 FSRead（want %s）: %v", extra, pol.FSRead)
	}
	if !containsPath(pol.FSWrite, ws) {
		t.Errorf("workspace-write 下工作区必须可写: %v", pol.FSWrite)
	}
	if !pol.Network {
		t.Error("Network 应跟随 [tools.sandbox] network = true")
	}

	// read-only：FSWrite 归零（工作区也写不了）。
	ro := defaultSandboxCfg()
	ro.Profile = ProfileReadOnly
	setSandboxConfigForTest(t, ro)
	pol, err = PolicyForWorkspace(ws)
	if err != nil {
		t.Fatalf("PolicyForWorkspace（read-only）: %v", err)
	}
	if len(pol.FSWrite) != 0 {
		t.Errorf("read-only 下 FSWrite 必须为空，got %v", pol.FSWrite)
	}
	if pol.Profile != ProfileReadOnly {
		t.Errorf("Profile = %q, want %q", pol.Profile, ProfileReadOnly)
	}

	// 显式写的路径不存在 → 报错并点名键名（用户以为自己放行了某处，实际什么都没放行）。
	bad := defaultSandboxCfg()
	bad.ExtraReadPaths = []string{"~/definitely-missing-dir"}
	setSandboxConfigForTest(t, bad)
	if _, err := PolicyForWorkspace(ws); err == nil {
		t.Fatal("extra_read_paths 里不存在的路径必须报错")
	} else if !strings.Contains(err.Error(), "extra_read_paths") {
		t.Errorf("error 文案要点名 [tools.sandbox] extra_read_paths，got %v", err)
	}
}

// PTC 的写集是专用的：只有 workDir 与 os.TempDir()，不再含工作区与工具链缓存；
// 读集补齐 python 前缀、workDir、上两级 rootDir 与 ~/.yagent/bin，且刻意不含
// ~/.yagent/config（API key 在那里）。
func TestPolicyForPTCUsesDedicatedWriteSet(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ws := t.TempDir()
	setSandboxConfigForTest(t, defaultSandboxCfg())

	root := filepath.Join(t.TempDir(), "ptc")
	workDir := filepath.Join(root, "u501", "proj-1")
	pyBin := filepath.Join(t.TempDir(), "pyenv", "bin")
	yagentBin := filepath.Join(home, ".yagent", "bin")
	yagentCfg := filepath.Join(home, ".yagent", "config")
	for _, dir := range []string{workDir, pyBin, yagentBin, yagentCfg} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	pythonPath := filepath.Join(pyBin, "python3")

	pol, err := PolicyForPTC(ws, pythonPath, workDir, "")
	if err != nil {
		t.Fatalf("PolicyForPTC: %v", err)
	}
	// os.TempDir() 在 darwin 上常带尾斜杠（$TMPDIR），Normalize 会 Clean 掉它。
	wantWrite := sortedCopy([]string{workDir, filepath.Clean(os.TempDir())})
	if !reflect.DeepEqual(pol.FSWrite, wantWrite) {
		t.Errorf("PTC FSWrite = %v, want %v（只有 workDir 与 os.TempDir()）", pol.FSWrite, wantWrite)
	}
	for _, want := range []string{pyBin, workDir, root, yagentBin, ws} {
		if !containsPath(pol.FSRead, want) {
			t.Errorf("PTC FSRead 缺 %s: %v", want, pol.FSRead)
		}
	}
	if containsPath(pol.FSRead, yagentCfg) {
		t.Errorf("PTC FSRead 不能含 ~/.yagent/config（API key 在那里）: %v", pol.FSRead)
	}
	if !containsPath(pol.Deny, filepath.Join(home, ".yagent")) {
		t.Errorf("缺省敏感集里的 ~/.yagent 应进 Deny（只 deny 写，读靠不在白名单）: %v", pol.Deny)
	}

	// 给了 runnerPath 就按它放行：生产是 ~/.yagent/bin，go test 回落到仓库的 dist/bin ——
	// 放错目录的后果是 python 打不开 runner（"can't open file … Operation not permitted"）。
	runnerDir := filepath.Join(t.TempDir(), "dist", "bin")
	if err := os.MkdirAll(runnerDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", runnerDir, err)
	}
	withRunner, err := PolicyForPTC(ws, pythonPath, workDir, filepath.Join(runnerDir, "ptc_runner.py"))
	if err != nil {
		t.Fatalf("PolicyForPTC(runnerPath): %v", err)
	}
	if !containsPath(withRunner.FSRead, runnerDir) {
		t.Errorf("给了 runnerPath 却没把它的目录放进 FSRead: %v", withRunner.FSRead)
	}

	// 缺参数不猜：pythonPath / workDir 是 PTC 写集与读集的来源。
	if _, err := PolicyForPTC(ws, "", workDir, ""); err == nil {
		t.Error("pythonPath 为空必须报错")
	}
	if _, err := PolicyForPTC(ws, pythonPath, "", ""); err == nil {
		t.Error("workDir 为空必须报错")
	}
}
