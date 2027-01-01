package sandbox

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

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

	bad := defaultSandboxCfg()
	bad.ExtraReadPaths = []string{"~/definitely-missing-dir"}
	setSandboxConfigForTest(t, bad)
	if _, err := PolicyForWorkspace(ws); err == nil {
		t.Fatal("extra_read_paths 里不存在的路径必须报错")
	} else if !strings.Contains(err.Error(), "extra_read_paths") {
		t.Errorf("error 文案要点名 [tools.sandbox] extra_read_paths，got %v", err)
	}
}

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

	if _, err := PolicyForPTC(ws, "", workDir, ""); err == nil {
		t.Error("pythonPath 为空必须报错")
	}
	if _, err := PolicyForPTC(ws, pythonPath, "", ""); err == nil {
		t.Error("workDir 为空必须报错")
	}
}
