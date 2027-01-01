package artifact

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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

func TestListSkipsInvalidNamesAndDirs(t *testing.T) {
	s := mustDefaultStore(t)
	writeListFixture(t, s, "p", "20260101-000001-aaaaaaaa")

	dir := filepath.Join(s.root, "p")
	for _, name := range []string{"notes.txt", "readme.md", "20260101-000000-ZZZZZZZZ.json", "foo.json", "x.json.tmp"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("junk"), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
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
