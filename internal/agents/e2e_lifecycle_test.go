package agents

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"yagent/internal/blackboard"
	"yagent/internal/llm"
)

type hangEngine struct {
	modelName string
	entered   chan struct{}
	once      sync.Once
	exited    atomic.Int64
	err       error
}

func newHangEngine(name string) *hangEngine {
	return &hangEngine{modelName: name, entered: make(chan struct{})}
}

func (e *hangEngine) GenerateContent(ctx context.Context, _ []llm.Message, _ []llm.ToolDef, _ *llm.CallOptions) (*llm.Response, error) {
	e.once.Do(func() { close(e.entered) })
	defer e.exited.Add(1)
	<-ctx.Done()
	if e.err != nil {
		return nil, e.err
	}
	return nil, ctx.Err()
}

func (e *hangEngine) Model() string         { return e.modelName }
func (e *hangEngine) CloseIdleConnections() {}

func stuckDelegationDirector(t *testing.T, workDir string, stuck llm.Engine) (*DirectorAgent, *agentScriptedEngine) {
	t.Helper()

	engine := newScripted(map[string][]scriptStep{
		"director": {
			toolCallStep("delegate_repo", map[string]interface{}{"task": "STUCK-TASK"}),
		},
	})
	director := newFullChainDirector(t, workDir, engine)
	director.RepoAgent.LLM = stuck
	return director, engine
}

func TestE2E_DelegateIdleTimeoutAbortsAndLeavesANote(t *testing.T) {
	workDir := t.TempDir()
	if err := writeFile(t, workDir, "main.go", "package main\n"); err != nil {
		t.Fatalf("write: %v", err)
	}

	stuck := newHangEngine("stuck-repo")
	director, engine := stuckDelegationDirector(t, workDir, stuck)

	const sessionID = "e2e-session-timeout"
	director.SetBoardScope(sessionID, "e2e-task-timeout")
	director.delegateIdleTimeout = 40 * time.Millisecond
	director.delegateTotalTimeout = 0

	done := make(chan error, 1)
	go func() {
		_, err := director.Run(context.Background(), "让 Repo 卡住")
		done <- err
	}()

	select {
	case <-stuck.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("子 Agent 没有进入 LLM 调用，用例前提不成立")
	}

	select {
	case err := <-done:
		t.Logf("Run 返回 err=%v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("委派超时后 Director.Run 没有返回（idle 闸门没起作用）")
	}

	deadline := time.Now().Add(2 * time.Second)
	for stuck.exited.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if stuck.exited.Load() == 0 {
		t.Fatal("子 Agent 的 LLM 调用没有被超时解栈（goroutine 泄漏）")
	}

	text := callTextContaining(t, engine, "timed out")
	if !strings.Contains(text, "timed out (idle)") {
		t.Errorf("委派错误没标明是 idle 超时: %s", truncateForFailure(text))
	}

	notes, err := blackboard.ListNotes(blackboard.SanitizeBoardID(sessionID), "repo_agent", 10)
	if err != nil {
		t.Fatalf("ListNotes: %v", err)
	}
	if len(notes) == 0 {
		t.Fatal("超时失败的委派没留下便签：下一轮同类任务会从头再卡一遍")
	}
	if notes[0].Status != blackboard.StatusError {
		t.Errorf("便签 status = %q, want %q", notes[0].Status, blackboard.StatusError)
	}
}

func TestE2E_UserCancelReleasesDelegation(t *testing.T) {
	workDir := t.TempDir()
	stuck := newHangEngine("stuck-repo")
	director, _ := stuckDelegationDirector(t, workDir, stuck)
	director.SetBoardScope("e2e-session-cancel", "e2e-task-cancel")
	director.delegateIdleTimeout = 30 * time.Second

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := director.Run(ctx, "跑到一半用户取消")
		done <- err
	}()

	select {
	case <-stuck.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("子 Agent 没有进入 LLM 调用，用例前提不成立")
	}

	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Error("父 ctx 已取消，Director.Run 却报告成功")
		}
		if !errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "cancel") {
			t.Errorf("err = %v, want 一路带出 context.Canceled，否则上层分不清失败与被取消", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("取消后 Director.Run 没有返回")
	}

	deadline := time.Now().Add(2 * time.Second)
	for stuck.exited.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if stuck.exited.Load() == 0 {
		t.Fatal("取消没有传进子 Agent 的 LLM 调用（在飞的调用无人可解栈）")
	}
}

func TestE2E_DelegateTotalTimeoutAlsoFires(t *testing.T) {
	workDir := t.TempDir()

	slow := &slowEngine{delay: 200 * time.Millisecond}
	engine := newScripted(map[string][]scriptStep{
		"director": {toolCallStep("delegate_repo", map[string]interface{}{"task": "SLOW-TASK"})},
	})
	director := newFullChainDirector(t, workDir, engine)
	director.RepoAgent.LLM = slow
	director.SetBoardScope("e2e-session-total", "e2e-task-total")
	director.delegateIdleTimeout = 30 * time.Second

	director.delegateTotalTimeout = 700 * time.Millisecond

	done := make(chan error, 1)
	go func() {
		_, err := director.Run(context.Background(), "让它慢慢跑")
		done <- err
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("total 超时没有收口（子 Agent 一直有活动时总预算被绕过）")
	}

	calls := slow.callCount.Load()
	if calls < 2 {
		t.Errorf("子 Agent 只跑了 %d 轮, want 它确实在连着跑（否则 total 分支没被走到）", calls)
	}
	if calls >= 10 {
		t.Errorf("子 Agent 跑满了 MaxSteps(10)（%d 轮），说明 total 超时没有收口，而是让它自然结束", calls)
	}
	text := callTextContaining(t, engine, "timed out")
	if !strings.Contains(text, "timed out (total)") {
		t.Errorf("委派错误没标明是 total 超时: %s", truncateForFailure(text))
	}
}

type slowEngine struct {
	delay     time.Duration
	callCount atomic.Int64
}

func (e *slowEngine) GenerateContent(ctx context.Context, _ []llm.Message, _ []llm.ToolDef, _ *llm.CallOptions) (*llm.Response, error) {
	e.callCount.Add(1)
	select {
	case <-time.After(e.delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return makeToolCallResponse("search_by_regex", `{"query":"go"}`), nil
}

func (e *slowEngine) Model() string         { return "slow-mock" }
func (e *slowEngine) CloseIdleConnections() {}
