package memory

//
//

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"yagent/internal/llm"
)

func isolateHomeForRolloutTest(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("git binary not available: %v", err)
	}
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

func testRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	gitIn(t, dir, "init", "--quiet")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	gitIn(t, dir, "add", "main.go")
	gitIn(t, dir, "commit", "--quiet", "-m", "initial")
	gitIn(t, dir, "remote", "add", "origin", "https://example.invalid/pause-resume.git")
	return dir, gitIn(t, dir, "rev-parse", "HEAD")
}

func TestWriteSessionMeta_BackfillsGitIdentity(t *testing.T) {
	isolateHomeForRolloutTest(t)
	repo, sha := testRepo(t)

	w, err := NewRolloutWriter("coding", "task-git-backfill", "git-backfill-proj")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}
	if err := w.WriteSessionMeta(SessionMeta{
		ID:        w.SessionID(),
		SessionID: w.SessionID(),
		Cwd:       repo,
	}); err != nil {
		t.Fatalf("WriteSessionMeta: %v", err)
	}
	items := LLMMessageToResponseItems(llm.Message{Role: llm.RoleUser, Content: "resume me"}, w.NextMessageID())
	for _, item := range items {
		if werr := w.WriteResponseItem(item); werr != nil {
			t.Fatalf("WriteResponseItem: %v", werr)
		}
	}
	path := w.FilePath()
	if cerr := w.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read rollout: %v", err)
	}
	var env RolloutEnvelope
	if err := json.Unmarshal([]byte(firstLine(t, string(raw))), &env); err != nil {
		t.Fatalf("unmarshal first envelope: %v", err)
	}
	if env.Type != "session_meta" {
		t.Fatalf("first envelope type = %q, want session_meta", env.Type)
	}
	payload, _ := json.Marshal(env.Payload)
	var back SessionMeta
	if err := json.Unmarshal(payload, &back); err != nil {
		t.Fatalf("re-decode payload: %v", err)
	}
	if back.Git.SHA != sha {
		t.Errorf("written git.sha = %q, want %q", back.Git.SHA, sha)
	}
	if back.Git.Branch == "" || back.Git.Branch == "HEAD" {
		t.Errorf("written git.branch = %q, want a branch name", back.Git.Branch)
	}
	if back.Git.OriginURL == "" {
		t.Errorf("written git.origin_url = empty, want the remote (cross-machine resume keys on it)")
	}

	_, info, err := ReadRolloutMemory(path, DefaultRolloutReadOptions())
	if err != nil {
		t.Fatalf("ReadRolloutMemory: %v", err)
	}
	if info.GitSHA != sha {
		t.Errorf("RolloutInfo.GitSHA = %q, want %q", info.GitSHA, sha)
	}
	if info.GitBranch == "" {
		t.Error("RolloutInfo.GitBranch = empty, want the branch back")
	}
	if info.GitOrigin == "" {
		t.Error("RolloutInfo.GitOrigin = empty, want the origin back")
	}
}

func TestWriteSessionMeta_KeepsExplicitGit(t *testing.T) {
	isolateHomeForRolloutTest(t)
	repo, _ := testRepo(t)

	w, err := NewRolloutWriter("coding", "task-git-explicit", "git-explicit-proj")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}
	defer w.Close()

	want := GitInfo{SHA: "deadbeef", Branch: "detached-probe", OriginURL: "ssh://explicit"}
	if err := w.WriteSessionMeta(SessionMeta{Cwd: repo, Git: want}); err != nil {
		t.Fatalf("WriteSessionMeta: %v", err)
	}
	if err := w.Flush(context.Background()); err != nil {
		t.Fatalf("flush: %v", err)
	}
	raw, err := os.ReadFile(w.FilePath())
	if err != nil {
		t.Fatalf("read rollout: %v", err)
	}
	var env RolloutEnvelope
	if err := json.Unmarshal([]byte(firstLine(t, string(raw))), &env); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	payload, _ := json.Marshal(env.Payload)
	var back SessionMeta
	if err := json.Unmarshal(payload, &back); err != nil {
		t.Fatalf("re-decode payload: %v", err)
	}
	if back.Git != want {
		t.Errorf("git = %+v, want the caller's %+v unchanged", back.Git, want)
	}
}

func TestWriteSessionMeta_NonRepoCwdStaysEmpty(t *testing.T) {
	isolateHomeForRolloutTest(t)

	w, err := NewRolloutWriter("coding", "task-git-nonrepo", "git-nonrepo-proj")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}
	defer w.Close()

	if err := w.WriteSessionMeta(SessionMeta{Cwd: t.TempDir()}); err != nil {
		t.Fatalf("WriteSessionMeta on a non-repo cwd returned an error: %v", err)
	}
	if err := w.Flush(context.Background()); err != nil {
		t.Fatalf("flush: %v", err)
	}
	raw, err := os.ReadFile(w.FilePath())
	if err != nil {
		t.Fatalf("read rollout: %v", err)
	}
	var env RolloutEnvelope
	if err := json.Unmarshal([]byte(firstLine(t, string(raw))), &env); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	payload, _ := json.Marshal(env.Payload)
	var back SessionMeta
	if err := json.Unmarshal(payload, &back); err != nil {
		t.Fatalf("re-decode payload: %v", err)
	}
	if !back.Git.Empty() {
		t.Errorf("git = %+v for a non-repo cwd, want every field omitted", back.Git)
	}
}

func TestWriteSessionMeta_MissingCwdProbesNothing(t *testing.T) {
	isolateHomeForRolloutTest(t)

	w, err := NewRolloutWriter("coding", "task-git-nocwd", "git-nocwd-proj")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}
	defer w.Close()

	if err := w.WriteSessionMeta(SessionMeta{}); err != nil {
		t.Fatalf("WriteSessionMeta: %v", err)
	}
	if _, info, _ := ReadRolloutMemory(w.FilePath(), DefaultRolloutReadOptions()); info.GitSHA != "" {
		t.Errorf("GitSHA = %q with no cwd in the meta, want empty (probed the wrong directory)", info.GitSHA)
	}
}

func firstLine(t *testing.T, content string) string {
	t.Helper()
	for _, line := range strings.Split(content, "\n") {
		if strings.TrimSpace(line) != "" {
			return line
		}
	}
	t.Fatalf("rollout file has no non-empty line: %q", content)
	return ""
}
