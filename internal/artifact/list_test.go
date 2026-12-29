package artifact

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeListFixture 用指定 ID 直接落一份 v2 artifact（write 内部走正常序列化 +
// 原子写，只是跳过 Save 的随机 ID 生成，让排序断言可确定）。
func writeListFixture(t *testing.T, s *Store, projectID, id string) {
	t.Helper()
	if err := s.write(projectID, Artifact{
		ID:        id,
		Agent:     "coding",
		Task:      "task for " + id,
		Summary:   "summary " + id,
		FullText:  "line1\nline2",
		CreatedAt: "2026-01-01T00:00:00Z",
	}); err != nil {
		t.Fatalf("write %s: %v", id, err)
	}
}

// TestListReturnsEmptyForMissingDir 不存在的项目目录：空切片、非 error。
func TestListReturnsEmptyForMissingDir(t *testing.T) {
	s := mustDefaultStore(t)
	got, err := s.List("no_such_project")
	if err != nil {
		t.Fatalf("List on missing dir returned error: %v", err)
	}
	if got == nil {
		t.Error("List on missing dir = nil, want empty non-nil slice")
	}
	if len(got) != 0 {
		t.Errorf("List on missing dir = %d entries, want 0", len(got))
	}
}

// TestListOrderDescendingAndMetaOnly 多文件按时间倒序（ID 字典序倒序），
// 且返回的是元数据（FullText 恒为空）。
func TestListOrderDescendingAndMetaOnly(t *testing.T) {
	s := mustDefaultStore(t)
	writeListFixture(t, s, "p", "20260101-000001-aaaaaaaa")
	writeListFixture(t, s, "p", "20260102-000002-bbbbbbbb")
	writeListFixture(t, s, "p", "20260101-120000-cccccccc")

	got, err := s.List("p")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	want := []string{
		"20260102-000002-bbbbbbbb",
		"20260101-120000-cccccccc",
		"20260101-000001-aaaaaaaa",
	}
	if len(got) != len(want) {
		t.Fatalf("List = %d entries, want %d", len(got), len(want))
	}
	for i, id := range want {
		if got[i].ID != id {
			t.Errorf("got[%d].ID = %q, want %q", i, got[i].ID, id)
		}
		if got[i].FullText != "" {
			t.Errorf("got[%d].FullText non-empty: List must return metadata only", i)
		}
		if got[i].Agent != "coding" {
			t.Errorf("got[%d].Agent = %q, want coding", i, got[i].Agent)
		}
		if got[i].Task != "task for "+id {
			t.Errorf("got[%d].Task = %q, want task for %s", i, got[i].Task, id)
		}
		if got[i].LineCount != 2 {
			t.Errorf("got[%d].LineCount = %d, want 2 (from front-matter)", i, got[i].LineCount)
		}
	}
}

// TestListSkipsInvalidNamesAndDirs 非法文件名、目录（哪怕长得像 artifact）一律跳过。
func TestListSkipsInvalidNamesAndDirs(t *testing.T) {
	s := mustDefaultStore(t)
	writeListFixture(t, s, "p", "20260101-000001-aaaaaaaa")

	dir := filepath.Join(s.root, "p")
	for _, name := range []string{"notes.txt", "readme.md", "20260101-000000-ZZZZZZZZ.json", "foo.json", "x.json.tmp"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("junk"), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	// 名字形态合法但它是目录：不能当 artifact 读。
	if err := os.Mkdir(filepath.Join(dir, "20260102-000000-dddddddd.json"), 0o700); err != nil {
		t.Fatalf("mkdir decoy: %v", err)
	}

	got, err := s.List("p")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 1 || got[0].ID != "20260101-000001-aaaaaaaa" {
		t.Errorf("List = %+v, want only the one valid artifact", got)
	}
}

// TestListSkipsSymlink symlink 文件不跟随、不计入结果（哪怕指向合法 artifact）。
func TestListSkipsSymlink(t *testing.T) {
	s := mustDefaultStore(t)
	writeListFixture(t, s, "p", "20260101-000001-aaaaaaaa")

	dir := filepath.Join(s.root, "p")
	link := filepath.Join(dir, "20260101-000002-bbbbbbbb.json")
	if err := os.Symlink(filepath.Join(dir, "20260101-000001-aaaaaaaa.json"), link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	got, err := s.List("p")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 1 || got[0].ID != "20260101-000001-aaaaaaaa" {
		t.Errorf("List = %+v, want only the regular artifact (symlink skipped)", got)
	}
}

// TestListSkipsBrokenFile 单个坏文件（内容不是合法 artifact）被跳过，不影响其它条目。
func TestListSkipsBrokenFile(t *testing.T) {
	s := mustDefaultStore(t)
	writeListFixture(t, s, "p", "20260101-000001-aaaaaaaa")
	writeListFixture(t, s, "p", "20260103-000003-cccccccc")

	dir := filepath.Join(s.root, "p")
	broken := filepath.Join(dir, "20260102-000002-dddddddd.json")
	if err := os.WriteFile(broken, []byte("---\nnot json\n---\nbody"), 0o600); err != nil {
		t.Fatalf("write broken: %v", err)
	}

	got, err := s.List("p")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("List = %d entries, want 2 (broken file skipped)", len(got))
	}
	if got[0].ID != "20260103-000003-cccccccc" || got[1].ID != "20260101-000001-aaaaaaaa" {
		t.Errorf("List IDs = %s, %s; want desc order of the two healthy ones", got[0].ID, got[1].ID)
	}
}

// TestListInvalidProjectIDRejected projectID 白名单：穿越形态被拒（不是静默空列表）。
func TestListInvalidProjectIDRejected(t *testing.T) {
	s := mustDefaultStore(t)
	for _, pid := range []string{"../evil", "a/b", "a b", "p\x00"} {
		if _, err := s.List(pid); err == nil {
			t.Errorf("List(%q) = nil error, want invalid project id error", pid)
		} else if !strings.Contains(err.Error(), "invalid project id") {
			t.Errorf("List(%q) error = %v, want 'invalid project id'", pid, err)
		}
	}
}

// TestListProjectDirSymlinkRejected 项目目录本身是 symlink 时拒绝枚举（与读路径同一取向）。
func TestListProjectDirSymlinkRejected(t *testing.T) {
	s := mustDefaultStore(t)
	realDir := filepath.Join(t.TempDir(), "real")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink(realDir, filepath.Join(s.root, "p")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := s.List("p"); err == nil {
		t.Error("List on a symlinked project dir = nil error, want refusal")
	} else if !strings.Contains(err.Error(), "symlink") {
		t.Errorf("List error = %v, want symlink refusal", err)
	}
}

// TestListAfterSave 端到端：Save 落盘的两份都能被 List 枚举到，且顺序为新的在前
// （ID 时间戳秒级精度，两份若同秒由 hex 排序；这里只断言集合与 FullText 为空）。
func TestListAfterSave(t *testing.T) {
	s := mustDefaultStore(t)
	var ids []string
	for i := 0; i < 2; i++ {
		ref, err := s.Save("p", "coding", fmt.Sprintf("task %d", i), "sum", "body\nline")
		if err != nil {
			t.Fatalf("Save: %v", err)
		}
		ids = append(ids, ref.ID)
	}
	got, err := s.List("p")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("List = %d entries, want 2", len(got))
	}
	seen := map[string]bool{}
	for _, a := range got {
		seen[a.ID] = true
		if a.FullText != "" {
			t.Errorf("artifact %s: List returned non-empty FullText", a.ID)
		}
	}
	for _, id := range ids {
		if !seen[id] {
			t.Errorf("saved artifact %s missing from List", id)
		}
	}
}
