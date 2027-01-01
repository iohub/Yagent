package gitinfo

//

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var hex40 = regexp.MustCompile(`^[0-9a-f]{40}$`)

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("git binary not available: %v", err)
	}
}

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=yagent-test",
		"GIT_AUTHOR_EMAIL=yagent-test@example.invalid",
		"GIT_COMMITTER_NAME=yagent-test",
		"GIT_COMMITTER_EMAIL=yagent-test@example.invalid",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(stdout.String())
}

func emptyRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitRun(t, dir, "init", "--quiet")
	return dir
}

func repoWithCommit(t *testing.T) string {
	t.Helper()
	dir := emptyRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	gitRun(t, dir, "add", "main.go")
	gitRun(t, dir, "commit", "--quiet", "-m", "initial")
	return dir
}

func TestIsRepo(t *testing.T) {
	requireGit(t)

	if IsRepo("") {
		t.Error(`IsRepo("") = true, want false`)
	}
	if IsRepo(t.TempDir()) {
		t.Error("IsRepo(plain dir) = true, want false")
	}

	dir := repoWithCommit(t)
	if !IsRepo(dir) {
		t.Error("IsRepo(repo) = false, want true")
	}
	sub := filepath.Join(dir, "internal")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	if !IsRepo(sub) {
		t.Error("IsRepo(subdir of repo) = false, want true")
	}
}

func TestCollect_ReadsHeadBranchAndOrigin(t *testing.T) {
	requireGit(t)
	dir := repoWithCommit(t)

	info := Collect(context.Background(), dir)
	if !hex40.MatchString(info.SHA) {
		t.Errorf("SHA = %q, want 40 hex chars", info.SHA)
	}
	if info.SHA != gitRun(t, dir, "rev-parse", "HEAD") {
		t.Errorf("SHA = %q, want the actual HEAD", info.SHA)
	}
	if info.Branch == "" || info.Branch == "HEAD" {
		t.Errorf("Branch = %q, want a branch name (detached gives \"HEAD\")", info.Branch)
	}
	if info.OriginURL != "" {
		t.Errorf("OriginURL = %q, want empty for a repo without a remote", info.OriginURL)
	}

	const origin = "https://example.invalid/yagent-test.git"
	gitRun(t, dir, "remote", "add", "origin", origin)
	if got := Collect(context.Background(), dir).OriginURL; got != origin {
		t.Errorf("OriginURL after adding a remote = %q, want %q", got, origin)
	}
}

func TestCollect_SurvivesCancelledContext(t *testing.T) {
	requireGit(t)
	dir := repoWithCommit(t)
	want := gitRun(t, dir, "rev-parse", "HEAD")

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	info := Collect(cancelled, dir)
	if info.SHA != want {
		t.Errorf("SHA on a cancelled ctx = %q, want %q (WithoutCancel is load-bearing)", info.SHA, want)
	}

	dead, cancelDead := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelDead()
	start := time.Now()
	if got := Collect(dead, dir); got.SHA == "" {
		t.Errorf("SHA on an expired ctx = empty, want best-effort or empty-within-budget")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("Collect on an expired ctx took %s, must stay bounded", elapsed)
	}
}

func TestCollect_BestEffortShapes(t *testing.T) {
	requireGit(t)

	if got := Collect(context.Background(), t.TempDir()); !got.Empty() {
		t.Errorf("Collect(non-repo) = %+v, want zero Info", got)
	}
	if got := Collect(context.Background(), ""); !got.Empty() {
		t.Errorf(`Collect("") = %+v, want zero Info`, got)
	}

	info := Collect(context.Background(), emptyRepo(t))
	if info.SHA != "" {
		t.Errorf("SHA in a repo with no commit = %q, want empty", info.SHA)
	}
}

func TestInfoEmpty(t *testing.T) {
	if !(Info{}).Empty() {
		t.Error("Info{}.Empty() = false, want true")
	}
	for name, info := range map[string]Info{
		"sha only":    {SHA: "abc"},
		"branch only": {Branch: "main"},
		"origin only": {OriginURL: "https://example.invalid"},
	} {
		if info.Empty() {
			t.Errorf("%s: Empty() = true, want false (any field set means we learned something)", name)
		}
	}
}
