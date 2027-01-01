package agents

//
//

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yagent/internal/agents/activity"
)

func gitCLI(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(stdout.String())
}

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("git binary not available: %v", err)
	}
}

func newGitCheckpointRepo(t *testing.T) (string, string) {
	t.Helper()
	requireGit(t)
	dir := t.TempDir()
	gitCLI(t, dir, "init", "--quiet")
	gitCLI(t, dir, "config", "user.email", "yagent-test@example.invalid")
	gitCLI(t, dir, "config", "user.name", "yagent test")

	seed := filepath.Join(dir, "seed.txt")
	if err := os.WriteFile(seed, []byte("seed\n"), 0o644); err != nil {
		t.Fatalf("write seed: %v", err)
	}
	gitCLI(t, dir, "add", "seed.txt")
	gitCLI(t, dir, "commit", "--quiet", "-m", "initial")
	branch := gitCLI(t, dir, "rev-parse", "--abbrev-ref", "HEAD")
	if branch == "HEAD" {
		t.Fatal("detached HEAD in a fresh repo; fixture broken")
	}
	return dir, branch
}

func startCodingSession(t *testing.T, dir string, cfg GitCheckpointConfig) *GitCheckpointManager {
	t.Helper()
	g := NewGitCheckpointManager(cfg, dir, "add a feature", func(context.Context, string, string) (string, error) {
		return "feat: stubbed squash message", nil
	})
	if err := g.OnAgentStart(context.Background()); err != nil {
		t.Fatalf("OnAgentStart: %v", err)
	}
	if g.session.AgentBranch == "" {
		t.Fatal("OnAgentStart did not record an agent branch")
	}
	return g
}

func touch(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func readState(t *testing.T, dir string) SessionState {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, ".git", "yagent_session.json"))
	if err != nil {
		t.Fatalf("state file missing: %v", err)
	}
	var s SessionState
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	return s
}

func commitsAhead(t *testing.T, dir, userBranch, agentBranch string) int {
	t.Helper()
	out := gitCLI(t, dir, "rev-list", "--count", userBranch+".."+agentBranch)
	var n int
	if _, err := fmt.Sscanf(out, "%d", &n); err != nil {
		t.Fatalf("parse rev-list count %q: %v", out, err)
	}
	return n
}

func TestOnAgentExit_CancelledContextStillPreservesWork(t *testing.T) {
	cfg := DefaultGitCheckpointConfig()
	dir, userBranch := newGitCheckpointRepo(t)
	g := startCodingSession(t, dir, cfg)
	agentBranch := g.session.AgentBranch

	touch(t, dir, "checkpointed.go", "package p\n")
	if _, err := g.CreateManualCheckpoint(context.Background(), "mid-task"); err != nil {
		t.Fatalf("CreateManualCheckpoint: %v", err)
	}
	touch(t, dir, "work_in_progress.go", "package p\n")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := g.OnAgentExit(ctx, nil); err != nil {
		t.Fatalf("OnAgentExit on a cancelled ctx returned an error: %v", err)
	}

	state := readState(t, dir)
	if state.Completed {
		t.Error("Completed = true after an interrupted run — 这正是本次要修的谎报")
	}
	if !state.Interrupted {
		t.Error("Interrupted = false, want true")
	}
	if state.AgentBranch != agentBranch {
		t.Errorf("AgentBranch = %q, want %q", state.AgentBranch, agentBranch)
	}

	subject := gitCLI(t, dir, "log", "-1", "--format=%s", agentBranch)
	if !strings.Contains(subject, "interrupted") {
		t.Errorf("agent branch HEAD subject = %q, want it to say the run was interrupted", subject)
	}
	if !strings.Contains(gitCLI(t, dir, "show", "--name-only", "--format=", "HEAD"), "work_in_progress.go") {
		t.Error("the interrupted commit does not contain the work in progress")
	}

	if tags := gitCLI(t, dir, "tag", "-l"); tags == "" {
		t.Error("checkpoint tags were cleaned up on the interrupted path")
	}

	if got := gitCLI(t, dir, "rev-parse", userBranch); got == "" {
		t.Fatal("user branch disappeared")
	}
	if n := commitsAhead(t, dir, userBranch, userBranch); n != 0 {
		t.Errorf("user branch moved ahead of itself: %d", n)
	}
}

func TestOnAgentExit_InterruptedByPanicNeverMergesIntoUserBranch(t *testing.T) {
	cfg := DefaultGitCheckpointConfig()
	cfg.AutoMergeOnExit = true

	dir, userBranch := newGitCheckpointRepo(t)
	before := gitCLI(t, dir, "rev-parse", userBranch)

	g := startCodingSession(t, dir, cfg)
	touch(t, dir, "half_done.go", "package p\n")

	panicked := context.Background()
	if err := g.OnAgentExit(panicked, errors.New("agent panic: boom")); err != nil {
		t.Fatalf("OnAgentExit: %v", err)
	}

	if after := gitCLI(t, dir, "rev-parse", userBranch); after != before {
		t.Errorf("user branch moved from %s to %s — 半途而废的 run 被合并进了用户的分支", before, after)
	}
	if strings.Contains(gitCLI(t, dir, "ls-tree", "-r", "--name-only", userBranch), "half_done.go") {
		t.Error("the unfinished file landed on the user branch")
	}
	state := readState(t, dir)
	if state.Completed || !state.Interrupted {
		t.Errorf("state = completed:%v interrupted:%v, want the panic recorded as an interruption",
			state.Completed, state.Interrupted)
	}
	if !strings.Contains(state.StopReason, "panic") {
		t.Errorf("StopReason = %q, want it to name the panic", state.StopReason)
	}
}

func TestOnAgentExit_InterruptedKeepsStepHistory(t *testing.T) {
	cfg := DefaultGitCheckpointConfig()
	dir, userBranch := newGitCheckpointRepo(t)
	g := startCodingSession(t, dir, cfg)

	touch(t, dir, "a.txt", "step one\n")
	if _, err := g.CreateManualCheckpoint(context.Background(), "step one"); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	touch(t, dir, "unfinished.txt", "still working\n")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := g.OnAgentExit(ctx, nil); err != nil {
		t.Fatalf("OnAgentExit: %v", err)
	}

	subjects := gitCLI(t, dir, "log", "--format=%s", g.session.AgentBranch)
	if !strings.Contains(subjects, "checkpoint: manual — step one") {
		t.Errorf("the mid-task checkpoint commit is gone; history = %q", subjects)
	}
	if !strings.Contains(subjects, "interrupted") {
		t.Errorf("the interrupted commit is missing; history = %q", subjects)
	}
	if n := commitsAhead(t, dir, userBranch, g.session.AgentBranch); n < 2 {
		t.Errorf("agent branch is %d commits ahead, want >= 2 (squash 会把它压成 1)", n)
	}
}

func TestOnAgentExit_InterruptedNeverCommitsWhenHeadIsNotOnAgentBranch(t *testing.T) {
	cfg := DefaultGitCheckpointConfig()
	dir, userBranch := newGitCheckpointRepo(t)
	g := startCodingSession(t, dir, cfg)
	before := gitCLI(t, dir, "rev-parse", userBranch)

	gitCLI(t, dir, "checkout", "--quiet", userBranch)
	touch(t, dir, "not_mine.go", "package p\n")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := g.OnAgentExit(ctx, nil); err != nil {
		t.Fatalf("OnAgentExit: %v", err)
	}

	if after := gitCLI(t, dir, "rev-parse", userBranch); after != before {
		t.Errorf("user branch advanced: %s -> %s", before, after)
	}
	if out := gitCLI(t, dir, "status", "--porcelain"); !strings.Contains(out, "not_mine.go") {
		t.Errorf("the user's uncommitted file was consumed; status = %q", out)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "yagent_session.json")); err != nil {
		t.Errorf("state file missing after an interruption: %v", err)
	}
}

func TestOnAgentExit_WithoutAnAgentBranchReportsFailure(t *testing.T) {
	cfg := DefaultGitCheckpointConfig()
	dir, userBranch := newGitCheckpointRepo(t)
	before := gitCLI(t, dir, "rev-parse", userBranch)

	g := NewGitCheckpointManager(cfg, dir, "task", nil)
	touch(t, dir, "dirty.txt", "x\n")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := g.OnAgentExit(ctx, nil)
	if err == nil {
		t.Fatal("OnAgentExit reported success without ever having an agent branch")
	}
	if after := gitCLI(t, dir, "rev-parse", userBranch); after != before {
		t.Errorf("user branch advanced even though no agent branch existed: %s -> %s", before, after)
	}
}

func TestOnAgentExit_CompletedRunStillCleansUp(t *testing.T) {
	cfg := DefaultGitCheckpointConfig()
	dir, userBranch := newGitCheckpointRepo(t)
	g := startCodingSession(t, dir, cfg)

	touch(t, dir, "done_a.txt", "a\n")
	if _, err := g.CreateManualCheckpoint(context.Background(), "a"); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	touch(t, dir, "done_b.txt", "b\n")

	if err := g.OnAgentExit(context.Background(), nil); err != nil {
		t.Fatalf("OnAgentExit: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, ".git", "yagent_session.json")); err == nil {
		t.Error("session state survived a clean completion")
	}
	if n := commitsAhead(t, dir, userBranch, g.session.AgentBranch); n != 1 {
		t.Errorf("agent branch is %d commits ahead, want 1 after squashing", n)
	}
	if out := gitCLI(t, dir, "rev-parse", userBranch); out == "" {
		t.Error("user branch vanished")
	}
}

func TestOnAgentExit_DoubleCallIsIdempotent(t *testing.T) {
	cfg := DefaultGitCheckpointConfig()
	dir, _ := newGitCheckpointRepo(t)
	g := startCodingSession(t, dir, cfg)
	touch(t, dir, "x.txt", "x\n")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := g.OnAgentExit(ctx, nil); err != nil {
		t.Fatalf("first OnAgentExit: %v", err)
	}
	head := gitCLI(t, dir, "rev-parse", g.session.AgentBranch)
	if err := g.OnAgentExit(ctx, nil); err != nil {
		t.Fatalf("second OnAgentExit: %v", err)
	}
	if after := gitCLI(t, dir, "rev-parse", g.session.AgentBranch); after != head {
		t.Errorf("second call advanced the branch: %s -> %s", head, after)
	}
}

func TestExitReason(t *testing.T) {
	canceled, cancelCanceled := context.WithCancel(context.Background())
	cancelCanceled()
	defer cancelCanceled()

	idleCause := &activity.IdleTimeoutError{IdleFor: time.Minute, Threshold: time.Minute}
	causeCtx, cancelCause := context.WithCancelCause(context.Background())
	defer cancelCause(nil)
	cancelCause(idleCause)

	cases := []struct {
		name    string
		ctx     context.Context
		agent   error
		wantHas string
	}{
		{"活 ctx 无错误", context.Background(), nil, ""},

		{"agent 错误优先", canceled, errors.New("agent panic: boom"), "panic"},
		{"裸取消", canceled, nil, "context canceled"},
		{"cause 比裸取消更有信息量", causeCtx, nil, "no activity for"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := exitReason(tc.ctx, tc.agent)
			if tc.wantHas == "" {
				if got != "" {
					t.Errorf("exitReason = %q, want empty", got)
				}
				return
			}
			if !strings.Contains(got, tc.wantHas) {
				t.Errorf("exitReason = %q, want it to contain %q", got, tc.wantHas)
			}
		})
	}
}

func TestExitCleanupBudgetIsBounded(t *testing.T) {
	if exitCleanupBudget <= 0 || exitCleanupBudget > 10*time.Minute {
		t.Errorf("exitCleanupBudget = %s, want a bounded but generous value", exitCleanupBudget)
	}
}
