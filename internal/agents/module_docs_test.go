package agents

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeModuleDocTree(t *testing.T, root string, sizes map[string]int) {
	t.Helper()
	for dir, size := range sizes {
		full := filepath.Join(root, filepath.FromSlash(dir))
		if err := os.MkdirAll(full, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		body := fmt.Sprintf("# local doc for %s\n%s\n", dir, strings.Repeat("x", size))
		if err := os.WriteFile(filepath.Join(full, "AGENTS.md"), []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", dir, err)
		}
	}
}

func TestLocalDocsForTask_MatchesClosedSet(t *testing.T) {
	root := t.TempDir()
	writeModuleDocTree(t, root, map[string]int{
		"internal/agents": 10,
		"internal/tools":  10,
	})

	got := LocalDocsForTask(root, "改 internal/agents/executor.go 里的并发谓词")
	if !strings.Contains(got, "### internal/agents/AGENTS.md") {
		t.Fatalf("nearest doc missing:\n%s", got)
	}
	if strings.Contains(got, "internal/tools") {
		t.Errorf("unmentioned dir leaked into the prefix:\n%s", got)
	}
	if out := LocalDocsForTask(root, "改 internal/blueprint/nope/thing.go 里的东西"); out != "" {
		t.Errorf("path-shaped guess produced output:\n%s", out)
	}
	if out := LocalDocsForTask(root, ""); out != "" || LocalDocsForTask("", "任意任务") != "" {
		t.Error("empty root or task must yield nothing")
	}
}

func TestLocalDocsForTask_NearestWinsAndNeverCarriesRoot(t *testing.T) {
	root := t.TempDir()
	const rootMarker = "ROOT-DOC-MUST-NOT-APPEAR"
	writeModuleDocTree(t, root, map[string]int{
		".":                         10,
		"internal":                  10,
		"internal/agents":           10,
		"internal/agents/director":  10,
		"internal/agents/toolbatch": 10,
	})
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"),
		[]byte("# root\n"+rootMarker+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := LocalDocsForTask(root, "看 internal/agents/director/planner_run.go 的停点判定")
	if strings.Contains(got, rootMarker) {
		t.Errorf("workspace-root AGENTS.md must never be re-injected:\n%s", got)
	}
	want := []string{"internal/agents/director", "internal/agents", "internal"}
	for i, dir := range want {
		head := "### " + dir + "/AGENTS.md"
		if !strings.Contains(got, head) {
			t.Fatalf("missing %s in:\n%s", head, got)
		}
		if strings.Count(got, "### ") != len(want) {
			t.Fatalf("expected exactly %d docs (cap is %d), got %d:\n%s",
				len(want), moduleDocsMaxFiles, strings.Count(got, "### "), got)
		}
		if i > 0 && strings.Index(got, head) < strings.Index(got, "### "+want[i-1]+"/AGENTS.md") {
			t.Errorf("order must be deepest-first; %s came before %s", dir, want[i-1])
		}
	}
	a := LocalDocsForTask(root, "对比 internal/agents/toolbatch 与 internal/agents 的 ctx 传法")
	b := LocalDocsForTask(root, "对比 internal/agents 与 internal/agents/toolbatch 的 ctx 传法")
	if a == "" || a != b {
		t.Errorf("output must be order-of-appearance independent (prefix cache), a==b: %v", a == b)
	}
}

func TestLocalDocsForTask_BudgetTruncationIsVisible(t *testing.T) {
	root := t.TempDir()
	big := moduleDocsMaxBytes
	writeModuleDocTree(t, root, map[string]int{
		"internal":                 big,
		"internal/agents":          big,
		"internal/agents/director": big,
		"internal/tools":           big,
	})
	task := "同时改 internal/agents/director/planner_run.go、internal/agents/executor.go、internal/tools/adapter.go"
	got := LocalDocsForTask(root, task)

	if !strings.Contains(got, "### internal/agents/director/AGENTS.md") {
		t.Fatalf("first doc missing:\n%.200s", got)
	}
	if !strings.Contains(got, "(truncated)") || !strings.Contains(got, "omitted") {
		t.Errorf("over-budget must be visible, got:\n%.400s", got)
	}
	body := got[strings.Index(got, "### "):]
	if len(body) > moduleDocsMaxBytes+512 {
		t.Errorf("injected body %d bytes exceeds budget %d", len(body), moduleDocsMaxBytes)
	}
	if n := strings.Count(got, "### "); n > moduleDocsMaxFiles {
		t.Errorf("doc count %d over cap %d", n, moduleDocsMaxFiles)
	}
}

func TestLocalDocsForTask_RejectsPathEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeModuleDocTree(t, outside, map[string]int{"leak": 10})

	if got := LocalDocsForTask(root, "读 ../leak/AGENTS.md 和 ../../etc/AGENTS.md"); got != "" {
		t.Errorf("relative escape must yield nothing:\n%s", got)
	}
	if got := LocalDocsForTask(root, outside+"/leak/thing.go"); got != "" {
		t.Errorf("absolute path outside the workspace must yield nothing:\n%s", got)
	}
	resolved := outside
	if r, err := filepath.EvalSymlinks(outside); err == nil {
		resolved = r
	}
	if got := LocalDocsForTask(resolved, resolved+"/leak/thing.go"); !strings.Contains(got, "### leak/AGENTS.md") {
		t.Errorf("absolute path inside the workspace should match:\n%s", got)
	}
}

func TestLocalDocsForTask_SkipsSymlinkOutsideWorkspace(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeModuleDocTree(t, outside, map[string]int{"secret": 10})
	secret, err := os.ReadFile(filepath.Join(outside, "secret/AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "internal/agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret/AGENTS.md"),
		filepath.Join(root, "internal/agents/AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	got := LocalDocsForTask(root, "改 internal/agents/executor.go")
	if strings.Contains(got, string(secret[:min(len(secret), 16)])) {
		t.Errorf("a doc symlinked out of the workspace must not be injected:\n%s", got)
	}
	if strings.Contains(got, "### ") {
		t.Errorf("no doc should have been injected at all:\n%s", got)
	}
}

func TestLocalDocsForTask_NeverCachesBody(t *testing.T) {
	root := t.TempDir()
	writeModuleDocTree(t, root, map[string]int{"internal/agents": 10})
	task := "改 internal/agents/executor.go"

	first := LocalDocsForTask(root, task)
	if !strings.Contains(first, "local doc for internal/agents") {
		t.Fatalf("first read missing body:\n%s", first)
	}
	if err := os.WriteFile(filepath.Join(root, "internal/agents/AGENTS.md"),
		[]byte("EDITED-ON-DISK"), 0o644); err != nil {
		t.Fatal(err)
	}
	if second := LocalDocsForTask(root, task); !strings.Contains(second, "EDITED-ON-DISK") {
		t.Errorf("body must be read fresh each delegation:\n%s", second)
	}
}

func TestPackDelegateTask_CarriesModuleDocs(t *testing.T) {
	workDir := t.TempDir()
	writeModuleDocTree(t, workDir, map[string]int{"internal/compression": 10})
	d := newTestDirectorAgent(t, workDir)

	packed, _ := d.PackDelegateTask("把 internal/compression/truncate.go 的判定改成严格大于", map[string]interface{}{}, "coding")
	if !strings.Contains(packed, moduleDocsTitle) ||
		!strings.Contains(packed, "### internal/compression/AGENTS.md") {
		t.Fatalf("delegate task must carry the module doc, got:\n%s", packed)
	}
	task := "把 internal/compression/truncate.go 的判定改成严格大于"
	if !strings.HasSuffix(strings.TrimRight(packed, "\n"), task) {
		t.Errorf("original task must stay last:\n%s", packed)
	}
	if bare, _ := d.PackDelegateTask("随便问一句没有路径的话", map[string]interface{}{}, "coding"); bare != "随便问一句没有路径的话" {
		t.Errorf("task without any path-shaped token must stay unchanged, got:\n%s", bare)
	}
}

func TestPackDelegateTask_BrowserTargetCarriesNoModuleDocs(t *testing.T) {
	workDir := t.TempDir()
	writeModuleDocTree(t, workDir, map[string]int{"internal/compression": 10})
	d := newTestDirectorAgent(t, workDir)

	const task = "把 internal/compression/truncate.go 的判定改成严格大于"

	browserPacked, _ := d.PackDelegateTask(task, map[string]interface{}{}, "browser")
	if strings.Contains(browserPacked, moduleDocsTitle) ||
		strings.Contains(browserPacked, "### internal/compression/AGENTS.md") {
		t.Errorf("browser target must not receive module docs, got:\n%s", browserPacked)
	}
	if !strings.HasSuffix(strings.TrimRight(browserPacked, "\n"), task) {
		t.Errorf("browser-packed task must still end with the original task, got:\n%s", browserPacked)
	}

	codingPacked, _ := d.PackDelegateTask(task, map[string]interface{}{}, "coding")
	if !strings.Contains(codingPacked, moduleDocsTitle) {
		t.Fatalf("同一个任务给非 browser 目标必须带局部文档（否则上面那组断言是空的）:\n%s", codingPacked)
	}
}
