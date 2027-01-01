package agents

//

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/pause"
	"yagent/internal/tools"
)

func runStopped(t *testing.T, script map[string][]scriptStep) *memory.RolloutWriter {
	t.Helper()
	w, err := memory.NewRolloutWriter("coding", "task-replay-"+t.Name(), "replay-test")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}

	g := pause.NewGate()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ctx = pause.WithGate(ctx, g)
	ctx = memory.WithRolloutWriter(ctx, w)

	blocker := newStepBlockingAdapter(t)
	done := make(chan error, 1)
	go func() {
		_, rerr := RunAgentLoop(ctx, ExecutorConfig{
			SystemPrompt: codingSystemPrompt,
			UserInput:    "do the thing then stop",
			Surface:      tools.NewSurfaceFromAdapters("test-agent", blocker.ad),
			LLM:          newScripted(script),
			MaxSteps:     5,
			AgentName:    "coding",
		})
		done <- rerr
	}()

	<-blocker.started

	g.Pause("/pause")

	close(blocker.release)

	waitUntil(t, "loop parked at the gate", func() bool { return g.Blocked() })
	cancel()

	if rerr := <-done; rerr == nil {
		t.Fatal("被丢弃的暂停应当返回错误")
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	return w
}

func TestResumeReplaysExactMessages(t *testing.T) {
	first := makeToolCallResponse("slow_tool", `{}`)
	first.Choices[0].Reasoning = "thinking: I should call the slow tool first"

	w := runStopped(t, map[string][]scriptStep{
		"coding": {fixed(first)},
	})

	replay, err := memory.ReadRolloutForReplay(w.FilePath(), memory.ReplayOptions{})
	if err != nil {
		t.Fatalf("ReadRolloutForReplay: %v", err)
	}
	if len(replay.Messages) == 0 {
		t.Fatalf("重建出 0 条消息（文件：%s）", w.FilePath())
	}
	if replay.Checkpoint == nil {
		t.Fatal("停止路径必须留下一条 agent_checkpoint")
	}
	if replay.Checkpoint.StopKind != StopKindPaused {
		t.Errorf("checkpoint.StopKind = %q, want %q", replay.Checkpoint.StopKind, StopKindPaused)
	}
	if replay.Checkpoint.Digest != replay.Digest {
		t.Errorf("检查点指纹 %q 与重放重算的 %q 不符 —— 每一次恢复都会被自己的校验判成损坏",
			replay.Checkpoint.Digest, replay.Digest)
	}
	if replay.Checkpoint.MessageCount != len(replay.Messages) {
		t.Errorf("checkpoint.MessageCount = %d, rebuilt %d", replay.Checkpoint.MessageCount, len(replay.Messages))
	}

	engine := newScripted(map[string][]scriptStep{"coding": {fixed(textResponse("all done"))}})
	w2, err := memory.NewRolloutWriter("coding", "task-replay2-"+t.Name(), "replay-test")
	if err != nil || !w2.Enabled() {
		t.Skipf("second writer unavailable: %v", err)
	}
	defer w2.Close()

	ctx := memory.WithRolloutWriter(context.Background(), w2)
	ctx = WithResumeState(ctx, &ResumeState{
		Messages:  replay.Messages,
		StartStep: replay.Step,
	})
	if _, rerr := RunAgentLoop(ctx, ExecutorConfig{
		SystemPrompt: codingSystemPrompt,
		UserInput:    "do the thing then stop",
		Surface:      tools.NewSurfaceFromAdapters("test-agent", tools.NewAdapter("noop_tool", "noop", func(context.Context, map[string]interface{}) (interface{}, error) { return "ok", nil })),
		LLM:          engine,
		MaxSteps:     6,
		AgentName:    "coding",
	}); rerr != nil {
		t.Fatalf("重放运行失败：%v", rerr)
	}

	calls := engine.CallsFor("coding")
	if len(calls) != 1 {
		t.Fatalf("重放期间模型被调用 %d 次, want 1", len(calls))
	}
	got := calls[0].Messages
	if len(got) != len(replay.Messages) {
		t.Fatalf("重放第一步发送 %d 条消息, want %d（暂停前的条数）", len(got), len(replay.Messages))
	}
	for i, want := range replay.Messages {
		have := got[i]
		if have.Role != want.Role || have.Content != want.Content {
			t.Errorf("消息 %d = (%s,%q), want (%s,%q)", i, have.Role, truncateForFailure(have.Content), want.Role, truncateForFailure(want.Content))
		}
		if have.Reasoning != want.Reasoning {
			t.Errorf("消息 %d 的 Reasoning 丢了或变了：have=%q want=%q（thinking 会回灌 provider，这是模型实际看到的世界）",
				i, truncateForFailure(have.Reasoning), truncateForFailure(want.Reasoning))
		}
		if len(have.ToolCalls) != len(want.ToolCalls) {
			t.Errorf("消息 %d 的 tool_calls = %d, want %d", i, len(have.ToolCalls), len(want.ToolCalls))
		}
	}

	if replay.Step < 1 {
		t.Errorf("重放起点 Step = %d, want >= 1（第一轮做完了一步）", replay.Step)
	}
	r2, err := memory.ReadRolloutForReplay(w2.FilePath(), memory.ReplayOptions{})
	if err != nil {
		t.Fatalf("replay second file: %v", err)
	}
	if n := countRole(r2.Messages, llm.RoleSystem); n != 0 {
		t.Errorf("重放文件里写了 %d 条 system 消息, want 0（它们已经在原文件里了）", n)
	}
	if ferr := w2.Flush(context.Background()); ferr != nil {
		t.Fatalf("flush second rollout: %v", ferr)
	}
	_, info2, ierr := memory.ReadRolloutMemory(w2.FilePath(), memory.DefaultRolloutReadOptions())
	if ierr != nil {
		t.Fatalf("read second rollout info: %v", ierr)
	}
	if info2.BestStep() <= replay.Step {
		t.Errorf("第二轮的 step 游标 = %d, want 大于第一轮的 %d", info2.BestStep(), replay.Step)
	}
}

func TestCancelWritesUsableCheckpoint(t *testing.T) {
	w, err := memory.NewRolloutWriter("coding", "task-cancel-"+t.Name(), "cancel-test")
	if err != nil || !w.Enabled() {
		t.Skipf("writer unavailable: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ctx = memory.WithRolloutWriter(ctx, w)

	noop := tools.NewAdapter("noop_tool", "noop", func(context.Context, map[string]interface{}) (interface{}, error) {
		cancel()

		return "ok", nil
	})
	first := makeToolCallResponse("noop_tool", `{}`)
	engine := newScripted(map[string][]scriptStep{"coding": {fixed(first), fixed(textResponse("never reached"))}})

	_, rerr := RunAgentLoop(ctx, ExecutorConfig{
		SystemPrompt: codingSystemPrompt,
		UserInput:    "cancel me mid-run",
		Surface:      tools.NewSurfaceFromAdapters("test-agent", noop),
		LLM:          engine,
		MaxSteps:     4,
		AgentName:    "coding",
	})
	if rerr == nil {
		t.Fatal("取消之后 RunAgentLoop 应当返回错误")
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	replay, err := memory.ReadRolloutForReplay(w.FilePath(), memory.ReplayOptions{})
	if err != nil {
		t.Fatalf("重放读侧读不了刚取消的会话：%v", err)
	}
	if replay.Checkpoint == nil {
		t.Fatal("硬取消没有落检查点 —— 这条会话从此捞不回来")
	}
	if replay.Checkpoint.StopKind != StopKindCancelled {
		t.Errorf("StopKind = %q, want %q", replay.Checkpoint.StopKind, StopKindCancelled)
	}
	if replay.Checkpoint.Digest != replay.Digest {
		t.Errorf("指纹不符：stored=%q recomputed=%q", replay.Checkpoint.Digest, replay.Digest)
	}
	if replay.DelegationID != "" {
		t.Errorf("DelegationID = %q, want 空（这条运行不是被委派起来的）", replay.DelegationID)
	}
}

func TestDelegationIDLandsInChildRollout(t *testing.T) {
	w, err := memory.NewRolloutWriter("coding", "task-deleg-"+t.Name(), "deleg-test")
	if err != nil || !w.Enabled() {
		t.Skipf("writer unavailable: %v", err)
	}
	w.SetDelegation("call_delegate_42", "sess_parent_7")
	cwd, _ := os.Getwd()
	if err := w.WriteSessionMeta(memory.SessionMeta{ID: w.SessionID(), SessionID: w.SessionID(), Cwd: cwd}); err != nil {
		t.Fatalf("write meta: %v", err)
	}
	items := memory.LLMMessageToResponseItems(llm.Message{Role: llm.RoleUser, Content: "delegate me"}, w.NextMessageID())
	for _, item := range items {
		if err := w.WriteResponseItem(item); err != nil {
			t.Fatalf("write item: %v", err)
		}
	}
	if err := w.WriteRunAborted("cancelled", memory.RunState{Steps: 2, MaxSteps: 5, StopReason: StopKindCancelled}); err != nil {
		t.Fatalf("abort: %v", err)
	}
	path := w.FilePath()
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	replay, err := memory.ReadRolloutForReplay(path, memory.ReplayOptions{})
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if replay.DelegationID != "call_delegate_42" || replay.ParentSessionID != "sess_parent_7" {
		t.Errorf("坐标没落到盘上：deleg=%q parent=%q", replay.DelegationID, replay.ParentSessionID)
	}

	sessions, err := memory.ListRolloutSessions(filepath.Dir(path), 0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var found bool
	for _, s := range sessions {
		if s.Path == path {
			found = true
			if s.DelegationID != "call_delegate_42" {
				t.Errorf("清单里的 DelegationID = %q, want call_delegate_42", s.DelegationID)
			}
		}
	}
	if !found {
		t.Errorf("清单没扫到这份文件：%+v", sessions)
	}
}

func countRole(msgs []llm.Message, role llm.Role) int {
	n := 0
	for _, m := range msgs {
		if m.Role == role {
			n++
		}
	}
	return n
}
