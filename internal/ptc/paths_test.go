package ptc

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestValidateNameRejectsBadNames(t *testing.T) {
	bad := []string{
		"../evil", "a/b", "..", "ptc", strings.Repeat("a", 41),
		"with space", "", "ABC", "a-b", "a.b", "a" + "\n", "脚本",
	}
	for _, name := range bad {
		if err := ValidateName(name); CodeOf(err) != CodeInvalidName {
			t.Errorf("ValidateName(%q) = %v，期望 InvalidName", name, err)
		}
	}
	good := []string{"inventory", "a", "a_b1", "x9", strings.Repeat("a", 40)}
	for _, name := range good {
		if err := ValidateName(name); err != nil {
			t.Errorf("ValidateName(%q) = %v，期望通过", name, err)
		}
	}
}

func TestResolveCreatesHardenedTree(t *testing.T) {
	root := testRoot(t)
	p, err := Resolve(testProject, "inventory")
	if err != nil {
		t.Fatalf("Resolve：%v", err)
	}
	if !strings.HasPrefix(p.Dir, root) {
		t.Fatalf("Dir=%s 不在 root=%s 之下（麻烦：测试可能写到真实 /tmp/ptc）", p.Dir, root)
	}
	if filepath.Base(p.Script) != "inventory.py" || filepath.Dir(p.Script) != p.Dir {
		t.Errorf("Script=%s，期望 %s/inventory.py", p.Script, p.Dir)
	}
	if p.State != p.Script+".state.json" {
		t.Errorf("State=%s，期望 %s.state.json", p.State, p.Script)
	}
	if filepath.Base(p.Lock) != ".lock" || filepath.Base(p.Stub) != "ptc.pyi" {
		t.Errorf("Lock/Stub 路径不对：%s %s", p.Lock, p.Stub)
	}
	if p.RealDir == "" {
		t.Errorf("RealDir 应当非空")
	}
	// 逐级目录都必须是 0700 的真实目录。
	for _, dir := range []string{
		root,
		filepath.Join(root, "u"+strconv.Itoa(os.Geteuid())),
		p.Dir,
	} {
		st, statErr := os.Lstat(dir)
		if statErr != nil {
			t.Fatalf("Lstat %s：%v", dir, statErr)
		}
		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			t.Errorf("%s 不是真实目录", dir)
		}
		if st.Mode().Perm() != 0o700 {
			t.Errorf("%s 权限=%04o，期望 0700", dir, st.Mode().Perm())
		}
	}
}

func TestResolveRejectsSymlinkedRoot(t *testing.T) {
	root := testRoot(t)
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		t.Fatalf("建父目录：%v", err)
	}
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatalf("建目标目录：%v", err)
	}
	if err := os.Symlink(target, root); err != nil {
		t.Fatalf("造 symlink：%v", err)
	}
	if _, err := Resolve(testProject, "inventory"); CodeOf(err) != CodeUnsafeRoot {
		t.Errorf("root 是 symlink 时 Resolve 应报 UnsafeRoot，得到 %v", err)
	}
}

func TestResolveRejectsSymlinkedLevel(t *testing.T) {
	root := testRoot(t)
	uidDir := filepath.Join(root, "u"+strconv.Itoa(os.Geteuid()))
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("建 root：%v", err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatalf("chmod root：%v", err)
	}
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatalf("建目标目录：%v", err)
	}
	if err := os.Symlink(target, uidDir); err != nil {
		t.Fatalf("造 symlink：%v", err)
	}
	if _, err := Resolve(testProject, "inventory"); CodeOf(err) != CodeUnsafeRoot {
		t.Errorf("u<euid> 是 symlink 时应报 UnsafeRoot，得到 %v", err)
	}
}

func TestResolveRejectsWidePermDir(t *testing.T) {
	testRoot(t)
	p, err := Resolve(testProject, "inventory")
	if err != nil {
		t.Fatalf("首次 Resolve：%v", err)
	}
	if chErr := os.Chmod(p.Dir, 0o777); chErr != nil {
		t.Fatalf("chmod 0777：%v", chErr)
	}
	if _, err := Resolve(testProject, "inventory"); CodeOf(err) != CodeUnsafeRoot {
		t.Errorf("目录 0777 时应报 UnsafeRoot，得到 %v", err)
	}
}

func TestResolveRejectsRegularFileAtLevel(t *testing.T) {
	root := testRoot(t)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("建 root：%v", err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatalf("chmod root：%v", err)
	}
	third := filepath.Join(root, "u"+strconv.Itoa(os.Geteuid()))
	if err := os.WriteFile(third, []byte("not a dir"), 0o600); err != nil {
		t.Fatalf("写普通文件占位：%v", err)
	}
	if _, err := Resolve(testProject, "inventory"); CodeOf(err) != CodeUnsafeRoot {
		t.Errorf("该级是普通文件时应报 UnsafeRoot，得到 %v", err)
	}
}

func TestOpenNoFollowRejectsSymlinkAndHardlink(t *testing.T) {
	testRoot(t)
	p := writeRaw(t, "inventory", "x = 1\n")

	f, err := openNoFollow(p.Script)
	if err != nil {
		t.Fatalf("正常文件应能打开：%v", err)
	}
	_ = f.Close()

	// 硬链接：Nlink 变 2 → 拒。
	link := filepath.Join(p.Dir, "inventory_link.py")
	if linkErr := os.Link(p.Script, link); linkErr != nil {
		t.Fatalf("造硬链接：%v", linkErr)
	}
	if _, err := openNoFollow(p.Script); CodeOf(err) != CodeUnsafeFile {
		t.Errorf("硬链接文件应报 UnsafeFile，得到 %v", err)
	}
	_ = os.Remove(link)

	// symlink 指向敏感文件 → 拒。
	symlink := filepath.Join(p.Dir, "sneaky.py")
	if symErr := os.Symlink(p.Script, symlink); symErr != nil {
		t.Fatalf("造 symlink：%v", symErr)
	}
	if _, err := openNoFollow(symlink); CodeOf(err) != CodeUnsafeFile {
		t.Errorf("symlink 应报 UnsafeFile，得到 %v", err)
	}
}

func TestReadScriptSourceMissingHasHint(t *testing.T) {
	testRoot(t)
	p, err := Resolve(testProject, "gone")
	if err != nil {
		t.Fatalf("Resolve：%v", err)
	}
	_, _, readErr := readScriptSource(p)
	if CodeOf(readErr) != CodeScriptMissing {
		t.Fatalf("缺脚本应报 ScriptMissing，得到 %v", readErr)
	}
	var pe *Error
	if !errors.As(readErr, &pe) || !strings.Contains(pe.Hint, "recreate with ptc_write") {
		t.Errorf("ScriptMissing 的 Hint 应含 \"recreate with ptc_write\"，得到 %+v", readErr)
	}
}

func TestWriteFileAtomicCreates0600AndOverwrites(t *testing.T) {
	testRoot(t)
	p, err := Resolve(testProject, "inventory")
	if err != nil {
		t.Fatalf("Resolve：%v", err)
	}
	if err := writeFileAtomic(p.Script, []byte("a = 1\n"), 0o600); err != nil {
		t.Fatalf("首次写：%v", err)
	}
	st, statErr := os.Lstat(p.Script)
	if statErr != nil {
		t.Fatalf("Lstat：%v", statErr)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("权限=%04o，期望 0600", st.Mode().Perm())
	}
	if err := writeFileAtomic(p.Script, []byte("b = 2\n"), 0o600); err != nil {
		t.Fatalf("覆盖写：%v", err)
	}
	got, err := os.ReadFile(p.Script)
	if err != nil || string(got) != "b = 2\n" {
		t.Errorf("覆盖后内容=%q err=%v", got, err)
	}
	// 临时文件不应残留。
	entries, _ := os.ReadDir(p.Dir)
	for _, ent := range entries {
		if strings.Contains(ent.Name(), ".ptctmp") {
			t.Errorf("残留临时文件 %s", ent.Name())
		}
	}
}

func TestWriteFileAtomicRejectsSymlinkTarget(t *testing.T) {
	testRoot(t)
	p, err := Resolve(testProject, "inventory")
	if err != nil {
		t.Fatalf("Resolve：%v", err)
	}
	victim := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(victim, []byte("original"), 0o600); err != nil {
		t.Fatalf("写受害者文件：%v", err)
	}
	if err := os.Symlink(victim, p.Script); err != nil {
		t.Fatalf("造 symlink：%v", err)
	}
	if err := writeFileAtomic(p.Script, []byte("pwned"), 0o600); CodeOf(err) != CodeUnsafeFile {
		t.Errorf("目标是 symlink 时应报 UnsafeFile，得到 %v", err)
	}
	got, _ := os.ReadFile(victim)
	if string(got) != "original" {
		t.Errorf("受害者文件被改写为 %q", got)
	}
}

func TestLockIsExclusive(t *testing.T) {
	testRoot(t)
	p, err := Resolve(testProject, "inventory")
	if err != nil {
		t.Fatalf("Resolve：%v", err)
	}
	unlock1, err := Lock(p.Dir)
	if err != nil {
		t.Fatalf("首次 Lock：%v", err)
	}
	acquired := make(chan struct{}, 1)
	go func() {
		unlock2, lockErr := Lock(p.Dir)
		if lockErr != nil {
			return
		}
		acquired <- struct{}{}
		unlock2()
	}()
	select {
	case <-acquired:
		t.Fatal("第二次 Lock 在第一次 unlock 之前就拿到了锁")
	case <-time.After(150 * time.Millisecond):
	}
	unlock1()
	select {
	case <-acquired:
	case <-time.After(3 * time.Second):
		t.Fatal("unlock 之后第二次 Lock 没拿到锁")
	}
}
