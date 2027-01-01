package agents

//

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"yagent/internal/agents/activity"
	"yagent/internal/llm"
	"yagent/internal/memory"
	"yagent/internal/pause"
	"yagent/internal/thinklink"
	"yagent/internal/tools"
)

func abortedReader(t *testing.T, ctx context.Context, engine llm.Engine, adapters []*tools.Adapter) (memory.RolloutInfo, error) {
	t.Helper()
	w, err := memory.NewRolloutWriter("stopkind-agent", "task-stopkind", "stopkind-test")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}
	path := w.FilePath()
	ctx = memory.WithRolloutWriter(ctx, w)

	runErr := func() error {
		_, e := RunAgentLoop(ctx, ExecutorConfig{
			SystemPrompt: "You are a test agent.",
			UserInput:    "do the thing",
			Surface:      tools.NewSurfaceFromAdapters("test-agent", adapters...),
			LLM:          engine,
			MaxSteps:     2,
			StopOnFinish: true,
			AgentName:    "stopkind-agent",
		})
		return e
	}()
	if runErr == nil {
		t.Errorf("RunAgentLoop returned no error, but this fixture is built to fail")
	}
	if cerr := w.Close(); cerr != nil {
		t.Fatalf("close rollout: %v", cerr)
	}

	_, info, rerr := memory.ReadRolloutMemory(path, memory.DefaultRolloutReadOptions())
	return info, rerr
}

func TestRunAgentLoop_UserCancelReportsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	info, err := abortedReader(t, ctx, newHangEngine("mock"), nil)
	if err != nil {
		t.Fatalf("ReadRolloutMemory: %v", err)
	}
	if !info.Aborted {
		t.Fatalf("Aborted = false, want true (info=%+v)", info)
	}
	if info.StopReason != StopKindCancelled {
		t.Errorf("StopReason = %q, want %q", info.StopReason, StopKindCancelled)
	}
	if info.StopReason == StopKindLLMError {
		t.Error("取消被误报成 llm_error：classifyStop 没有回头看 ctx")
	}
}

func TestRunAgentLoop_IdleTimeoutReportsIdleTimeout(t *testing.T) {
	base, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()

	toolCtx, cancelTool := activity.WithIdleTimeout(base, activity.Options{
		IdleTimeout:   20 * time.Millisecond,
		CheckInterval: 2 * time.Millisecond,
	})
	defer cancelTool()

	info, err := abortedReader(t, toolCtx, newHangEngine("mock"), nil)
	if err != nil {
		t.Fatalf("ReadRolloutMemory: %v", err)
	}
	if info.StopReason != StopKindIdleTimeout {
		t.Errorf("StopReason = %q, want %q (cause 通道没被优先采用)", info.StopReason, StopKindIdleTimeout)
	}
	if !strings.Contains(info.AbortReason, "no activity for") {
		t.Errorf("AbortReason = %q, want the IdleTimeoutError text", info.AbortReason)
	}
}

func TestRunAgentLoop_TotalTimeoutReportsTotalTimeout(t *testing.T) {
	base, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()

	toolCtx, cancelTool := activity.WithIdleTimeout(base, activity.Options{
		IdleTimeout: time.Hour,

		TotalTimeout:  20 * time.Millisecond,
		CheckInterval: 2 * time.Millisecond,
	})
	defer cancelTool()

	info, err := abortedReader(t, toolCtx, newHangEngine("mock"), nil)
	if err != nil {
		t.Fatalf("ReadRolloutMemory: %v", err)
	}
	if info.StopReason != StopKindTotalTimeout {
		t.Errorf("StopReason = %q, want %q (info=%+v)", info.StopReason, StopKindTotalTimeout, info)
	}
}

func TestRunAgentLoop_RealLLMFailureIsNotCancellable(t *testing.T) {
	failing := &mockLLM{responses: []*llm.Response{}}

	info, err := abortedReader(t, context.Background(), failing, nil)
	if err != nil {
		t.Fatalf("ReadRolloutMemory: %v", err)
	}
	if info.StopReason != StopKindLLMError {
		t.Errorf("StopReason = %q, want %q", info.StopReason, StopKindLLMError)
	}
}

func TestRunAgentLoop_SuccessExitsClaimTheirOwnKind(t *testing.T) {
	t.Run("plain_text", func(t *testing.T) {
		w, err := memory.NewRolloutWriter("ok-agent", "task-ok-plain", "stopkind-test")
		if err != nil || !w.Enabled() {
			t.Skipf("rollout writer unavailable: %v", err)
		}
		ctx := memory.WithRolloutWriter(context.Background(), w)
		if _, rerr := RunAgentLoop(ctx, ExecutorConfig{
			SystemPrompt: "sp", UserInput: "ui", LLM: &mockLLM{responses: []*llm.Response{newTextResponse("all done")}},
			MaxSteps: 3, StopOnFinish: true, AgentName: "ok-agent",
		}); rerr != nil {
			t.Fatalf("RunAgentLoop: %v", rerr)
		}
		path := w.FilePath()
		w.Close()

		_, info, rerr := memory.ReadRolloutMemory(path, memory.DefaultRolloutReadOptions())
		if rerr != nil {
			t.Fatalf("ReadRolloutMemory: %v", rerr)
		}
		if info.StopReason != StopKindPlainTextReply {
			t.Errorf("StopReason = %q, want %q", info.StopReason, StopKindPlainTextReply)
		}
		if !info.Finished {
			t.Error("Finished = false, want true (散文收尾不该被当成中断)")
		}
	})

	t.Run("agent_exit", func(t *testing.T) {
		w, err := memory.NewRolloutWriter("exit-agent", "task-ok-exit", "stopkind-test")
		if err != nil || !w.Enabled() {
			t.Skipf("rollout writer unavailable: %v", err)
		}
		ctx := memory.WithRolloutWriter(context.Background(), w)
		exit := tools.NewAdapter("agent_exit", "finish", func(context.Context, map[string]interface{}) (interface{}, error) {
			return `{"finished":true,"reason":"done"}`, nil
		})
		script := &mockLLM{responses: []*llm.Response{
			newToolResponse(makeCall("t1", "agent_exit")),
			newTextResponse("should never be reached"),
		}}
		if _, rerr := RunAgentLoop(ctx, ExecutorConfig{
			SystemPrompt: "sp", UserInput: "ui", Surface: tools.NewSurfaceFromAdapters("test-agent", exit), LLM: script,
			MaxSteps: 3, StopOnFinish: true, AgentName: "exit-agent",
		}); rerr != nil {
			t.Fatalf("RunAgentLoop: %v", rerr)
		}
		path := w.FilePath()
		w.Close()

		_, info, rerr := memory.ReadRolloutMemory(path, memory.DefaultRolloutReadOptions())
		if rerr != nil {
			t.Fatalf("ReadRolloutMemory: %v", rerr)
		}
		if info.StopReason != StopKindAgentExit {
			t.Errorf("StopReason = %q, want %q", info.StopReason, StopKindAgentExit)
		}
		if script.callCount != 1 {
			t.Errorf("LLM called %d times, want 1: agent_exit 没有真的收尾（见 AGENTS.md 坑 16）", script.callCount)
		}
	})
}

func TestRunAgentLoop_ThinklinkEntriesLandInRollout(t *testing.T) {
	w, err := memory.NewRolloutWriter("thinklink-agent", "task-thinklink", "thinklink-test")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}
	ctx := memory.WithRolloutWriter(context.Background(), w)

	block := "<thought>\n" +
		"goal: pin the thinklink journal\n" +
		"step: read the executor loop\n" +
		"reason: write the entries to rollout so a resume can rebuild them\n" +
		"plan:\n" +
		"- [x] read executor.go\n" +
		"- [>] add the rollout write\n" +
		"- [ ] run the suite\n" +
		"</thought>"
	store := thinklink.NewStore(0)
	publisher := &spyPublisher{}
	script := &mockLLM{responses: []*llm.Response{
		{Choices: []llm.Choice{{
			Content:   block,
			ToolCalls: []llm.ToolCall{makeCall("t1", "noop_tool")},
		}}},
		newTextResponse("done"),
	}}
	noop := tools.NewAdapter("noop_tool", "noop", func(context.Context, map[string]interface{}) (interface{}, error) {
		return "ok", nil
	})

	if _, rerr := RunAgentLoop(ctx, ExecutorConfig{
		SystemPrompt: "You are a test agent.", UserInput: "journal my reasoning",
		Surface: tools.NewSurfaceFromAdapters("test-agent", noop), LLM: script, MaxSteps: 4,
		StopOnFinish: true, AgentName: "thinklink-agent", Publisher: publisher,
		UltimateThinkLink: store,
	}); rerr != nil {
		t.Fatalf("RunAgentLoop: %v", rerr)
	}
	path := w.FilePath()
	w.Close()

	_, info, rerr := memory.ReadRolloutMemory(path, memory.DefaultRolloutReadOptions())
	if rerr != nil {
		t.Fatalf("ReadRolloutMemory: %v", rerr)
	}
	if len(info.ThinklinkEntries) != 1 {
		t.Fatalf("ThinklinkEntries = %d, want exactly 1: %+v", len(info.ThinklinkEntries), info.ThinklinkEntries)
	}
	got := info.ThinklinkEntries[0]
	if !strings.Contains(got.Content, "pin the thinklink journal") {
		t.Errorf("entry content lost the goal line: %q", got.Content)
	}
	if got.Step != 0 {
		t.Errorf("entry step = %d, want 0 (第一个 step 的下标)", got.Step)
	}

	entries := store.Snapshot()
	if len(entries) != 1 {
		t.Errorf("in-process thinklink store has %d entries, want 1", len(entries))
	}

	published := 0
	for _, e := range publisher.snapshot() {
		if e.evType == "thinklink_entry" {
			published++
		}
	}
	if published != 1 {
		t.Errorf("thinklink_entry published %d times, want 1", published)
	}
}

func TestRunAgentLoop_ThinklinkWriteIsSkippedWithoutWriter(t *testing.T) {
	store := thinklink.NewStore(0)
	script := &mockLLM{responses: []*llm.Response{newTextResponse("<thought>\ngoal: g\nstep: s\nreason: r\nplan:\n- [x] a\n</thought>")}}
	res, err := RunAgentLoop(context.Background(), ExecutorConfig{
		SystemPrompt: "sp", UserInput: "ui", LLM: script, MaxSteps: 2,
		AgentName: "no-writer-agent", UltimateThinkLink: store,
	})
	if err != nil {
		t.Fatalf("RunAgentLoop: %v", err)
	}
	if res.Text == "" {
		t.Error("empty result text")
	}
	if len(store.Snapshot()) != 1 {
		t.Errorf("store entries = %d, want 1", len(store.Snapshot()))
	}
}

func TestStopKindTracker_DefaultsToUnaccounted(t *testing.T) {
	tracker := newStopKindTracker(context.Background())
	if got := tracker.kindOf(); got != StopKindUnaccounted {
		t.Errorf("kindOf() = %q, want %q", got, StopKindUnaccounted)
	}
}

func TestStopKindTracker_FailureBeatsSuccessAndFirstFailureWins(t *testing.T) {
	t.Run("failure overrides a success", func(t *testing.T) {
		tracker := newStopKindTracker(context.Background())
		tracker.record(StopKindPlainTextReply, nil)
		tracker.record(StopKindPanic, fmt.Errorf("boom"))
		if got := tracker.kindOf(); got != StopKindPanic {
			t.Errorf("kindOf() = %q, want %q", got, StopKindPanic)
		}
	})

	t.Run("first failure wins", func(t *testing.T) {
		tracker := newStopKindTracker(context.Background())
		tracker.record(StopKindCancelled, context.Canceled)
		tracker.record(StopKindLLMError, fmt.Errorf("500"))
		if got := tracker.kindOf(); got != StopKindCancelled {
			t.Errorf("kindOf() = %q, want %q (首因)", got, StopKindCancelled)
		}
	})

	t.Run("success does not override a failure", func(t *testing.T) {
		tracker := newStopKindTracker(context.Background())
		tracker.record(StopKindPanic, fmt.Errorf("boom"))
		tracker.record(StopKindAgentExit, nil)
		if got := tracker.kindOf(); got != StopKindPanic {
			t.Errorf("kindOf() = %q, want %q", got, StopKindPanic)
		}
	})

	t.Run("empty kind with no signal records nothing", func(t *testing.T) {
		tracker := newStopKindTracker(context.Background())
		tracker.record("", nil)
		if got := tracker.kindOf(); got != StopKindUnaccounted {
			t.Errorf("kindOf() = %q, want %q", got, StopKindUnaccounted)
		}
	})
}

func TestRunAgentLoop_AbandonedPauseReportsPaused(t *testing.T) {
	g := pause.NewGate()
	g.Pause("/pause")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = pause.WithGate(ctx, g)

	go func() {
		for i := 0; i < 1500; i++ {
			if g.Blocked() {
				cancel()
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
		cancel()

	}()

	info, err := abortedReader(t, ctx, newHangEngine("mock"), nil)
	if err != nil {
		t.Fatalf("ReadRolloutMemory: %v", err)
	}
	if !g.Blocked() && !info.Aborted {
		t.Fatal("夹具失效：循环从没停在闸门上，这一轮走的是别的出口")
	}
	if info.StopReason != StopKindPaused {
		t.Errorf("StopReason = %q, want %q（AbandonedError 被 Unwrap 成裸取消了）",
			info.StopReason, StopKindPaused)
	}
	if !strings.Contains(info.AbortReason, "paused run abandoned") {
		t.Errorf("AbortReason = %q, want it to say the pause was abandoned", info.AbortReason)
	}
}

func TestRunAgentLoop_ReleasedPauseLeavesNoAbort(t *testing.T) {
	g := pause.NewGate()
	g.Pause("/pause")
	ctx := pause.WithGate(context.Background(), g)

	w, err := memory.NewRolloutWriter("pause-agent", "task-pause-agent", "pause-release")
	if err != nil || !w.Enabled() {
		t.Skipf("rollout writer unavailable: %v", err)
	}
	path := w.FilePath()
	ctx = memory.WithRolloutWriter(ctx, w)

	script := &mockLLM{responses: []*llm.Response{newTextResponse("done")}}
	done := make(chan error, 1)
	go func() {
		_, rerr := RunAgentLoop(ctx, ExecutorConfig{
			SystemPrompt: "You are a test agent.",
			UserInput:    "park once then finish",
			LLM:          script,
			MaxSteps:     3,
			AgentName:    "pause-agent",
		})
		done <- rerr
	}()

	deadline := time.Now().Add(3 * time.Second)
	for !g.Blocked() && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if !g.Blocked() {
		t.Fatal("夹具失效：循环没有在第一个 step 边界上停住")
	}
	g.Resume()
	if rerr := <-done; rerr != nil {
		t.Fatalf("恢复后 RunAgentLoop 返回错误：%v", rerr)
	}
	if cerr := w.Close(); cerr != nil {
		t.Fatalf("close rollout: %v", cerr)
	}

	_, info, rerr := memory.ReadRolloutMemory(path, memory.DefaultRolloutReadOptions())
	if rerr != nil {
		t.Fatalf("ReadRolloutMemory: %v", rerr)
	}
	if info.Aborted {
		t.Errorf("Aborted = true（一次被放开的暂停被记成了中断）：%+v", info)
	}
	if info.StopReason != StopKindPlainTextReply {
		t.Errorf("StopReason = %q, want %q", info.StopReason, StopKindPlainTextReply)
	}
}
